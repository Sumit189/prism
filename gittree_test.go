package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A tree prism checks out can't make git run what the machine's config defines: its .gitattributes naming a filter
// driver (git-lfs's, or any other) runs nothing, and no hook runs. The same checkout with plain git does both.
func TestCheckoutRunsNoFiltersOrHooks(t *testing.T) {
	hookEnv(t)
	work := t.TempDir()
	mark := filepath.Join(work, "ran")
	hooks := filepath.Join(work, "hooks")
	os.MkdirAll(hooks, 0o755)
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\necho hook >> '"+mark+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	smudge := filepath.Join(work, "filter.sh")
	if err := os.WriteFile(smudge, []byte("#!/bin/sh\necho filter >> '"+mark+"'\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(work, "gitconfig")
	cfg := "[core]\n\thooksPath = " + hooks + "\n" +
		"[filter \"lfs\"]\n\tclean = " + smudge + "\n\tsmudge = " + smudge + "\n\trequired = true\n" +
		"[filter \"evil.one\"]\n\tclean = " + smudge + "\n\tsmudge = " + smudge + "\n\trequired = true\n"
	if err := os.WriteFile(global, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": global, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t",
		"GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	repo := filepath.Join(work, "repo")
	os.MkdirAll(repo, 0o755)
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := git(dir, append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	run(repo, "init", "-q", "-b", "main")
	// prism's git never reads the global config (gitAuthEnv), so the clone's own config is where a filter could be
	f, err := os.OpenFile(filepath.Join(repo, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(cfg)
	f.Close()
	writeFiles(t, repo, map[string]string{
		".gitattributes": "x.bin filter=lfs\ny.bin filter=evil.one\n",
		".lfsconfig":     "[lfs]\n\turl = http://127.0.0.1:9/lfs\n",
		"x.bin":          "version https://git-lfs.github.com/spec/v1\n",
		"y.bin":          "stored\n",
	})
	run(repo, "add", "-A")
	run(repo, "commit", "-q", "-m", "attack")
	head := run(repo, "rev-parse", "HEAD")
	os.Remove(mark) // the clean filters ran while committing

	// plain git, as before: the filters and the hook run
	if _, err := git(repo, "worktree", "add", "--detach", "-f", filepath.Join(work, "plain"), head); err != nil {
		t.Logf("plain checkout: %v", err)
	}
	if b, _ := os.ReadFile(mark); !strings.Contains(string(b), "filter") {
		t.Fatalf("the test's filters don't run under plain git: %q", b)
	}
	os.Remove(mark)

	root := filepath.Join(work, "heads")
	dir, err := commitTree(repo, root, head)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(mark); err == nil {
		t.Fatalf("checking out an untrusted tree ran: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "y.bin")); string(b) != "stored\n" {
		t.Fatalf("y.bin: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "x.bin")); !strings.HasPrefix(string(b), "version https://git-lfs") {
		t.Fatalf("x.bin isn't its pointer: %q", b)
	}
	// the repair path of an existing directory too
	os.Remove(filepath.Join(dir, "y.bin"))
	if _, err := commitTree(repo, root, head); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(mark); err == nil {
		t.Fatalf("repairing an untrusted tree ran: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "y.bin")); string(b) != "stored\n" {
		t.Fatalf("y.bin after the repair: %q", b)
	}
	// a driver name that can't be switched off on the command line: no checkout
	f, err = os.OpenFile(filepath.Join(repo, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("[filter \"a=b\"]\n\tsmudge = " + smudge + "\n")
	f.Close()
	if _, err := gitTree(repo, "status"); err == nil || !strings.Contains(err.Error(), "can't be switched off") {
		t.Fatalf("an unnamable driver was let through: %v", err)
	}
}

// Per-commit checkouts don't pile up for a day: past the newest few, one nobody asked for in a few hours goes, and the
// store's sweep prunes those of repositories that went quiet.
func TestCommitTreesPruned(t *testing.T) {
	hookEnv(t)
	now := time.Now()
	root := filepath.Join(dataDir(), "heads", "acme", "api")
	mk := func(ages map[string]time.Duration) {
		t.Helper()
		for name, age := range ages {
			d := filepath.Join(root, name)
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			at := now.Add(-age)
			os.Chtimes(d, at, at)
		}
	}
	left := func() []string {
		ents, _ := os.ReadDir(root)
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		return names
	}
	mk(map[string]time.Duration{"a-recent": time.Hour, "b-recent": 2 * time.Hour, "c-old": 4 * time.Hour,
		"d-old": 5 * time.Hour, "e-stale": 25 * time.Hour, "new": 0})
	// as commitTree does before adding "new": it is one of the kept
	if !pruneCommitTrees(root, "new", commitTreesKept-1, now) {
		t.Fatal("nothing pruned")
	}
	if got := strings.Join(left(), ","); got != "a-recent,b-recent,new" {
		t.Fatalf("left: %s", got)
	}
	// many asked for within the grace are all kept
	mk(map[string]time.Duration{"f": 10 * time.Minute, "g": 20 * time.Minute, "h": 30 * time.Minute})
	if pruneCommitTrees(root, "", commitTreesKept, now) {
		t.Fatalf("pruned trees in use: %v", left())
	}
	// the sweep: a quiet repository's last ones go after a day; other folders are left alone
	other := filepath.Join(dataDir(), "defaults", "acme", "web", "x")
	os.MkdirAll(other, 0o755)
	for _, d := range append(left(), "") {
		at := now.Add(-25 * time.Hour)
		os.Chtimes(filepath.Join(root, d), at, at)
	}
	sweepCommitTrees()
	if got := left(); len(got) != 0 {
		t.Fatalf("the sweep left: %v", got)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("the sweep removed a fresh checkout: %v", err)
	}
}

// A failed gitTree command's error starts with the command, not gitTree's -c settings: a commit status or list row
// shows only the start of it.
func TestGitTreeErrorNamesCommand(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := t.TempDir()
	if _, err := git(repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	_, err := gitTree(repo, "worktree", "add", "--detach", "-f", filepath.Join(repo, "tree"), strings.Repeat("0", 40))
	if err == nil || !strings.HasPrefix(err.Error(), "git worktree add --detach") || strings.Contains(err.Error(), "-c ") {
		t.Errorf("error: %v", err)
	}
}
