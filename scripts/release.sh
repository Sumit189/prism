#!/usr/bin/env bash
# Builds self-contained prism binaries for Mac and Linux into dist/.
# Usage: scripts/release.sh [version]   (default: git describe --tags --always --dirty)
#        PRISM_LICENSEE="Example Corp" scripts/release.sh [version]   (a company's own package, see below)
#
# Output, per target:  dist/prism-<version>-<os>-<arch>/prism
#                      dist/prism-<version>-<os>-<arch>.tar.gz
#                      dist/prism-<version>-<os>-<arch>.sbom.json   (CycloneDX, from the module list Go embeds in the binary)
# plus dist/SHA256SUMS over the .tar.gz and .sbom.json files, a govulncheck report for every target
# (dist/govulncheck.txt; the release stops if a known vulnerability is reachable from prism's code on any of them),
# and, when PRISM_RELEASE_SIGNING_KEY names an SSH ed25519 private key, dist/SHA256SUMS.sig (verify:
# ssh-keygen -Y verify -f allowed_signers -I release@prismreview.dev -n prism-release -s SHA256SUMS.sig < SHA256SUMS).
# Needs Go, python3 (the SBOMs) and the network (govulncheck and its vulnerability database).
#
# A company's package: with PRISM_LICENSEE set to the organization's name, the binaries are built with
# -X main.licensee=<name> (no "Reviewed by prism" footer, no free-use reminder, no anonymous stats; Settings says who it
# is licensed to), and everything goes to dist/<slug>/ with the slug in every name, e.g.
# dist/example-corp/prism-1.0.0-example-corp-darwin-arm64.tar.gz, with that package's own SHA256SUMS (and .sig) and
# govulncheck.txt. The slug is the name in lower case, every run of other characters a dash.
# The UI, prompts and learnings are embedded (go:embed), and the build is pure Go (CGO_ENABLED=0),
# so each binary runs on its own. At run time it needs git on PATH, a model provider (the claude CLI on PATH, an
# Anthropic or OpenAI API key, or an Ollama host) and a Postgres (-db).
set -euo pipefail

# govulncheck, pinned: a release is checked by a known version of the tool (bump it on purpose)
govulncheck_pkg=golang.org/x/vuln/cmd/govulncheck@v1.11.0
targets="darwin/arm64 darwin/amd64 linux/amd64 linux/arm64"

# the signing key, as an absolute path: the script changes directory before it signs
signing_key=
if [ -n "${PRISM_RELEASE_SIGNING_KEY:-}" ]; then
	if [ ! -f "$PRISM_RELEASE_SIGNING_KEY" ]; then
		echo "PRISM_RELEASE_SIGNING_KEY: no such file: $PRISM_RELEASE_SIGNING_KEY" >&2
		exit 1
	fi
	signing_key=$(cd "$(dirname "$PRISM_RELEASE_SIGNING_KEY")" && pwd)/$(basename "$PRISM_RELEASE_SIGNING_KEY")
fi

# valid_licensee: the name goes into -ldflags in single quotes, so only these characters, on one line: no quotes,
# backslashes, newlines or other control characters (grep would check each line on its own and pass a second line
# that adds linker flags). Checked by bash itself, on the whole value.
valid_licensee() {
	local LC_ALL=C re='^[A-Za-z0-9 .,&()+_-]+$'
	[[ $1 != *[[:cntrl:]]* && $1 =~ $re ]]
}

# a company's package: who it is licensed to, and the slug its files are named with
licensee=${PRISM_LICENSEE:-}
slug=
if [ -n "$licensee" ]; then
	if ! valid_licensee "$licensee"; then
		echo "PRISM_LICENSEE: use letters, digits, spaces and . , & ( ) + _ - only, on one line" >&2
		exit 1
	fi
	slug=$(printf '%s' "$licensee" | tr '[:upper:]' '[:lower:]' | LC_ALL=C sed -E 's/[^a-z0-9]+/-/g; s/^-+//; s/-+$//')
	if [ -z "$slug" ]; then
		echo "PRISM_LICENSEE: the name needs at least one letter or digit" >&2
		exit 1
	fi
fi

cd "$(dirname "$0")/.."

version=${1:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
ldflags="-s -w -X main.version=$version"
out=dist
prefix=prism-$version
if [ -n "$slug" ]; then
	ldflags="$ldflags -X 'main.licensee=$licensee'"
	out=dist/$slug
	prefix=prism-$version-$slug
	echo "a company package, licensed to $licensee: $out/$prefix-*"
fi

mkdir -p "$out"
# never leave the signature of an earlier release next to this one's sums
rm -f "$out/SHA256SUMS" "$out/SHA256SUMS.sig"

# known vulnerabilities first, for every target (code behind build tags differs): no point building a release that
# ships one. The tool is built for this machine; GOOS/GOARCH only choose what it analyzes.
tools=$(mktemp -d)
trap 'rm -rf "$tools"' EXIT
echo "govulncheck ($govulncheck_pkg)"
GOOS="" GOARCH="" GOBIN="$tools" go install "$govulncheck_pkg"
: >"$out/govulncheck.txt"
for t in $targets; do
	echo "govulncheck $t"
	if ! { echo "== $t"; GOOS=${t%/*} GOARCH=${t#*/} "$tools/govulncheck" ./...; } >>"$out/govulncheck.txt" 2>&1; then
		cat "$out/govulncheck.txt"
		echo "govulncheck found a reachable vulnerability for $t (or failed): fix it before releasing" >&2
		exit 1
	fi
done

for t in $targets; do
	os=${t%/*}
	arch=${t#*/}
	name=$prefix-$os-$arch
	rm -rf "${out:?}/${name:?}" "$out/$name.tar.gz" "$out/$name.sbom.json"
	mkdir -p "$out/$name"
	echo "building $name"
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "$ldflags" -o "$out/$name/prism" .
	COPYFILE_DISABLE=1 tar -C "$out" -czf "$out/$name.tar.gz" "$name"
	go version -m "$out/$name/prism" | python3 scripts/sbom.py "$version" >"$out/$name.sbom.json"
	# an SBOM that lists nothing (go version -m read no module list) is not shipped
	if ! python3 -c 'import json, sys; sys.exit(0 if json.load(open(sys.argv[1])).get("components") else 1)' "$out/$name.sbom.json"; then
		echo "$out/$name.sbom.json lists no components" >&2
		exit 1
	fi
done

cd "$out"
sums=()
for t in $targets; do
	sums+=("$prefix-${t%/*}-${t#*/}.tar.gz" "$prefix-${t%/*}-${t#*/}.sbom.json")
done
if command -v sha256sum >/dev/null 2>&1; then
	sha256sum "${sums[@]}" >SHA256SUMS
else
	shasum -a 256 "${sums[@]}" >SHA256SUMS
fi
cat SHA256SUMS
if [ -n "$signing_key" ]; then
	ssh-keygen -Y sign -q -f "$signing_key" -n prism-release SHA256SUMS
	echo "signed SHA256SUMS -> SHA256SUMS.sig"
fi
