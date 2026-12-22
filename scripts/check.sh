#!/bin/sh
# The check loop (docs/architecture.md, "Checks").
#
#   scripts/check.sh quick [ref]   gofmt, go vet, node --check, and the tests of the files changed since ref
#                                  (default: where this branch left main), without -race
#   scripts/check.sh full          all of that, staticcheck, and every test with -race
#
# The tests need PRISM_TEST_DATABASE_URL (a Postgres they may create schemas in). They run as several processes at
# once (PRISM_CHECK_SHARDS, default half the CPUs): each process has its own memory and its own schemas, so tests that share
# prism's globals never meet. One compiled test binary serves every shard.
set -u
cd "$(dirname "$0")/.." || exit 2
mode=${1:-quick}
case $mode in quick | full) ;; *)
	echo "usage: scripts/check.sh quick [ref] | full" >&2
	exit 2
	;;
esac
start=$(date +%s)
fail=0
step() { printf '== %s (at %ss)\n' "$*" $(($(date +%s) - start)); }
bad() {
	printf 'FAILED: %s\n' "$*"
	fail=1
}

step gofmt
out=$(gofmt -l .)
[ -z "$out" ] || bad "gofmt would change: $out"
step go vet
go vet ./... || bad "go vet"
step node --check
node --check ui/app.js || bad "node --check ui/app.js"
if [ "$mode" = full ]; then
	step staticcheck
	go run honnef.co/go/tools/cmd/staticcheck@2026.2.2 ./... || bad staticcheck
fi

# tests_for prints the names of the tests that cover the changed files given on stdin, one per line, or "ALL".
# A Go file maps to the test files of its area: the name up to its first "_" or "." (dream_links.go -> dream*_test.go,
# hook_repo.go -> hook*_test.go, reviews_list.go -> reviews*_test.go). Another file (a prompt, the UI, a doc) maps to
# the Go files that name it, and so to their areas. The shared test setup, the schema, the server and the module
# files map to everything.
tests_for() {
	areas=""
	while read -r f; do
		case $f in
		main_test.go | testhelpers_test.go | storage.go | server.go | main.go | go.mod | go.sum) echo ALL && return ;;
		*/*.go) continue ;; # another package (examples...): go vet covers it
		*.go) areas="$areas $(basename "$f" .go)" ;;
		*)
			b=$(basename "$f")
			areas="$areas $(grep -lF -- "$b" ./*.go 2>/dev/null | sed -e 's#.*/##' -e 's/\.go$//' | tr '\n' ' ')"
			;;
		esac
	done
	for a in $areas; do
		f=$a
		a=${a%_test}
		a=${a%%_*}
		if ls ./"$a"*_test.go >/dev/null 2>&1; then
			ls ./"$a"*_test.go
			continue
		fi
		# no test file of its own name (reviewstore.go, learnversions.go, autopost.go...): the test files that call
		# one of its functions, or every test when none does, never none
		funcs=$(sed -n 's/^func \(([^)]*) \)\{0,1\}\([A-Za-z_][A-Za-z0-9_]*\).*/\2/p' "./$f.go" 2>/dev/null | sort -u | paste -sd '|' -)
		hits=""
		[ -n "$funcs" ] && hits=$(grep -lE "(^|[^A-Za-z0-9_.])($funcs)\(" ./*_test.go 2>/dev/null)
		if [ -n "$hits" ]; then
			echo "$hits"
		else
			echo ALL-FILES
		fi
	done | sort -u | while read -r tf; do
		if [ "$tf" = ALL-FILES ]; then
			echo ALL
			continue
		fi
		sed -n 's/^func \(Test[A-Za-z0-9_]*\)(t \*testing\.T).*/\1/p' "$tf"
	done | sort -u | awk '$0 == "ALL" { all = 1 } { l[NR] = $0 } END { if (all) print "ALL"; else for (i = 1; i <= NR; i++) print l[i] }'
}

# run_tests runs the named tests (stdin, one per line, or "ALL") from one binary in shards; $1 is "race" or "".
run_tests() {
	tmp=$(mktemp -d "${TMPDIR:-/tmp}/prism-check.XXXXXX")
	cat >"$tmp/names"
	if ! grep -q . "$tmp/names"; then
		echo "no tests cover the changed files"
		rm -rf "$tmp"
		return 0
	fi
	flags=""
	[ "$1" = race ] && flags=-race
	go test $flags -c -o "$tmp/prism.test" . || {
		bad "the tests don't build"
		rm -rf "$tmp"
		return
	}
	if [ "$(cat "$tmp/names")" = ALL ]; then
		PRISM_HOME="$tmp" "$tmp/prism.test" -test.list . | grep '^Test' >"$tmp/names"
	fi
	n=$(grep -c . "$tmp/names")
	cpus=$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)
	shards=${PRISM_CHECK_SHARDS:-$((cpus / 2 > 1 ? cpus / 2 : 2))} # half: other work (and Postgres) needs the rest
	[ "$shards" -gt $(((n + 19) / 20)) ] && shards=$(((n + 19) / 20)) # no shard for a handful of tests
	echo "$n tests in $shards processes${flags:+ with $flags}"
	i=0
	pids=""
	while [ $i -lt "$shards" ]; do
		# round robin over the list spreads each file's slow tests across the shards
		re=$(awk -v s="$shards" -v i=$i 'NR % s == i' "$tmp/names" | paste -sd '|' -)
		mkdir -p "$tmp/home$i"
		PRISM_HOME="$tmp/home$i" "$tmp/prism.test" -test.count=1 -test.timeout=20m -test.run "^($re)\$" >"$tmp/shard$i.log" 2>&1 &
		pids="$pids $!"
		i=$((i + 1))
	done
	i=0
	for p in $pids; do
		if ! wait "$p"; then
			bad "tests (shard $i):"
			grep -E '^(--- FAIL|panic:|FAIL|.*race detected)' "$tmp/shard$i.log" | head -40
			echo "  log: $tmp/shard$i.log"
			keep=1
		fi
		i=$((i + 1))
	done
	[ -n "${keep:-}" ] || rm -rf "$tmp"
}

if [ -z "${PRISM_TEST_DATABASE_URL:-}" ]; then
	bad "the tests need PRISM_TEST_DATABASE_URL, a Postgres they may create schemas in (scripts/test.sh starts one: postgres://prism:prism-test-only@127.0.0.1:55432/prism?sslmode=disable)"
elif [ "$mode" = full ]; then
	step tests -race
	run_tests race <<-EOF
		ALL
	EOF
else
	ref=${2:-$(git merge-base HEAD main 2>/dev/null || echo HEAD)}
	step "tests for the files changed since $ref"
	changed=$( (
		git diff --name-only "$ref" --
		git ls-files --others --exclude-standard
	) | sort -u)
	echo "$changed" | sed 's/^/  /'
	names=$(echo "$changed" | grep . | tests_for)
	# not through a pipe: run_tests must run in this shell, or a failure it records (bad) is lost and the check says ok
	run_tests "" <<-EOF
		$names
	EOF
fi
printf '== %s in %ss\n' "$([ $fail = 0 ] && echo ok || echo FAILED)" $(($(date +%s) - start))
exit $fail
