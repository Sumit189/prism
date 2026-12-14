package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const testDiff = `diff --git a/a.js b/a.js
index 1..2 100644
--- a/a.js
+++ b/a.js
@@ -1,4 +1,5 @@
 const a = 1;
--- this removed line looks like a header
+++ this added line looks like a header
+const b = 2;
 const c = 3;
@@ -20,2 +21,3 @@ function f() {
 x();
+y();
 z();
diff --git a/gone.js b/gone.js
deleted file mode 100644
--- a/gone.js
+++ /dev/null
@@ -1 +0,0 @@
-bye
diff --git a/old name.js b/new name.js
similarity index 90%
rename from old name.js
rename to new name.js
diff --git "a/caf\303\251.js" "b/caf\303\251.js"
new file mode 100644
--- /dev/null
+++ "b/caf\303\251.js"
@@ -0,0 +1 @@
+hi
diff --git a/img.png b/img.png
Binary files a/img.png and b/img.png differ
`

func TestParseDiff(t *testing.T) {
	files := parseDiff(testDiff)
	var got []string
	for _, f := range files {
		got = append(got, f.Status+":"+f.Path)
	}
	want := []string{"modified:a.js", "deleted:gone.js", "renamed:new name.js", "added:café.js", "binary:img.png"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	a := files[0]
	if a.Additions != 3 || a.Deletions != 1 {
		t.Fatalf("a.js +%d -%d", a.Additions, a.Deletions)
	}
	if files[2].OldPath != "old name.js" {
		t.Fatalf("rename old path = %q", files[2].OldPath)
	}
	c := commentable(files)
	cases := []struct {
		line, start int
		ok          bool
	}{{4, 0, true}, {4, 1, true}, {21, 4, false}, {10, 0, false}, {2, 3, false}, {22, 21, true}}
	for _, tc := range cases {
		if got := canComment(c, "a.js", tc.line, tc.start); got != tc.ok {
			t.Errorf("canComment(a.js, %d, %d) = %v", tc.line, tc.start, got)
		}
	}
	if canComment(c, "gone.js", 1, 0) {
		t.Error("deleted file has no right side")
	}
}

// A PR's author sizes its diff: prism reads at most the cap, then stops git, rather than holding all of it in memory.
func TestDiffIsCapped(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
		if _, err := git(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "big.txt"), []byte(strings.Repeat("a line of generated text\n", 20000)), 0o644)
	git(dir, "add", ".")
	if _, err := git(dir, "commit", "-qm", "big"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitCapped(dir, 64<<10, "show", "--no-color", "HEAD"); !errors.Is(err, errTooLarge) {
		t.Fatalf("a diff over the cap: %v", err)
	}
	if out, err := gitCapped(dir, 4<<20, "show", "--no-color", "HEAD"); err != nil || !strings.Contains(out, "+a line of generated text") {
		t.Fatalf("a diff under the cap: %v", err)
	}
	if _, err := gitCapped(dir, 4<<20, "show", "no-such-ref"); err == nil || errors.Is(err, errTooLarge) {
		t.Fatalf("a failing git: %v", err)
	}
	t.Setenv("PRISM_MAX_DIFF_MB", "")
	t.Setenv("PRISM_MAX_PR_LINES", "")
	if maxDiffBytes() != defaultMaxDiffMB<<20 || maxPRLines() != defaultMaxPRLines {
		t.Fatal("defaults")
	}
	t.Setenv("PRISM_MAX_DIFF_MB", "2")
	t.Setenv("PRISM_MAX_PR_LINES", "500")
	if maxDiffBytes() != 2<<20 || maxPRLines() != 500 {
		t.Fatal("overrides")
	}
}

// GitHub's own count refuses a huge PR before anything is fetched into the shared clone.
func TestHugePRRefusedBeforeCheckout(t *testing.T) {
	testHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/api/pulls/9" {
			w.Write([]byte(`{"number":9,"additions":150000,"deletions":10,"changed_files":4,"base":{"ref":"main"},"head":{"ref":"x"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })
	r := &Review{ID: "huge", PR: PRInfo{Owner: "acme", Repo: "api", Number: 9}}
	err := r.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir(), "repos", "acme", "api")); err == nil {
		t.Fatal("the huge PR was fetched")
	}
}

// A review's checkout goes when the review ends, and ask reads the head checked out again; a PR head is never checked
// out when the disk would be left under the free-space floor.
func TestReviewTreeDroppedAndDiskFloor(t *testing.T) {
	testHome(t)
	oldF := freeDiskBytes
	t.Cleanup(func() { freeDiskBytes = oldF })
	freeDiskBytes = func(string) (uint64, error) { return 100 << 30, nil }
	repo := filepath.Join(dataDir(), "repos", "acme", "api")
	os.MkdirAll(repo, 0o755)
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
		git(repo, args...)
	}
	os.WriteFile(filepath.Join(repo, "a.js"), []byte("x\n"), 0o644)
	git(repo, "add", ".")
	git(repo, "commit", "-qm", "c")
	head, _ := git(repo, "rev-parse", "HEAD")
	head = strings.TrimSpace(head)
	rv := &Review{ID: "drop-1", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 3, HeadSHA: head}}
	os.MkdirAll(rv.dir(), 0o755)
	if _, err := git(repo, "worktree", "add", "--detach", "-f", rv.tree(), head); err != nil {
		t.Fatal(err)
	}
	rv.dropTree()
	if _, err := os.Stat(rv.tree()); err == nil {
		t.Fatal("the review's checkout was kept")
	}
	if wt, _ := git(repo, "worktree", "list"); strings.Contains(wt, rv.tree()) {
		t.Fatalf("worktree still registered: %s", wt)
	}
	dir, err := chatTree(rv) // what ask and chat read now
	if err != nil || !strings.Contains(dir, filepath.Join(dataDir(), "heads")) {
		t.Fatalf("chatTree: %q %v", dir, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.js")); err != nil {
		t.Fatal("the head wasn't checked out again")
	}

	freeDiskBytes = func(string) (uint64, error) { return 500 << 20, nil }
	if _, err := prHead("acme", "api", 3, strings.Repeat("b", 40)); err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Fatalf("prHead on a full disk: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"number":3,"additions":10,"deletions":1,"changed_files":1,"base":{"ref":"main"},"head":{"ref":"x"}}`))
	}))
	defer srv.Close()
	oldB := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = oldB })
	r := &Review{ID: "drop-2", PR: PRInfo{Owner: "acme", Repo: "api", Number: 3}}
	if err := r.run(context.Background()); err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Fatalf("review on a full disk: %v", err)
	}
	if _, err := os.Stat(r.tree()); err == nil {
		t.Fatal("checked out on a full disk")
	}
}
