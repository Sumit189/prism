package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fixtureRepo builds a throwaway git repo: base files on main (also as origin/main), then head files on top.
// It returns the worktree and the merge-base SHA. Global git config is ignored so signing or hooks can't interfere.
func fixtureRepo(t *testing.T, base, head map[string]string) (string, string) {
	t.Helper()
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t",
		"GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		out, err := git(dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	write := func(files map[string]string) {
		for p, s := range files {
			full := filepath.Join(dir, p)
			os.MkdirAll(filepath.Dir(full), 0o755)
			if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	run("init", "-q", "-b", "main")
	write(base)
	run("add", "-A")
	run("commit", "-q", "-m", "base")
	mb := run("rev-parse", "HEAD")
	run("update-ref", "refs/remotes/origin/main", mb)
	write(head)
	run("add", "-A")
	run("commit", "-q", "-m", "head")
	return dir, mb
}

const fixtureDiff = `diff --git a/api/services/A.js b/api/services/A.js
--- a/api/services/A.js
+++ b/api/services/A.js
@@ -10,4 +10,5 @@ function f() {
 const a = 1;
-const b = 2;
+const b = 3;
+const c = 4;
 return a;
@@ -40,3 +41,0 @@
-gone1();
-gone2();
-gone3();
`

func TestAnnotateDiff(t *testing.T) {
	files := parseDiff(fixtureDiff)
	got, rest := annotateDiff(files, 100000)
	for _, want := range []string{"## api/services/A.js (modified, +2 -4)", "L10  const a = 1;", "O11- const b = 2;", "L11+ const b = 3;", "L12+ const c = 4;", "L13  return a;", "O40- gone1();"} {
		if !strings.Contains(got, want) {
			t.Errorf("annotated diff missing %q:\n%s", want, got)
		}
	}
	if len(rest) != 0 {
		t.Errorf("rest=%v", rest)
	}
	var gone []DiffLine
	for i := 1; i <= 13; i++ {
		gone = append(gone, DiffLine{T: "-", O: i, S: fmt.Sprintf("gone%d();", i)})
	}
	del := []*DiffFile{{Path: "d.js", Status: "deleted", Deletions: 13, Hunks: []Hunk{{Header: "@@ -1,13 +0,0 @@", Lines: gone}}}}
	if got, _ := annotateDiff(del, 100000); strings.Contains(got, "gone1()") || !strings.Contains(got, "@@ 13 lines removed at old line 1") {
		t.Errorf("a long delete-only hunk should collapse:\n%s", got)
	}
	two := append(files, &DiffFile{Path: "b.js", Status: "added", Additions: 1, Hunks: []Hunk{{Header: "@@ -0,0 +1 @@", Lines: []DiffLine{{T: "+", N: 1, S: strings.Repeat("x", 500)}}}}})
	if got, rest := annotateDiff(two, 900); len(rest) != 1 || rest[0] != "b.js" || !strings.Contains(got, "A.js") {
		t.Errorf("a file over half the budget should go to rest, got %v", rest)
	}
}

func TestApplyToMatch(t *testing.T) {
	for _, c := range []struct {
		glob string
		path string
		ok   bool
	}{
		{"**/*.js", "api/services/A.js", true}, {"**/*.js", "A.js", true}, {"**/*.js", "A.ts", false},
		{"api/models/**", "api/models/User.js", true}, {"api/models/**", "api/services/User.js", false},
		{"api/*.js", "api/x/y.js", false}, {"src/**/*.ts, api/**", "api/a.js", true},
	} {
		if got := applyToMatch(c.glob, []string{c.path}); got != c.ok {
			t.Errorf("applyToMatch(%q, %q) = %v", c.glob, c.path, got)
		}
	}
}

func TestAssembleInstructionsCapsOnLines(t *testing.T) {
	parts := []instrPart{{"A.md", "rule one\nrule two"}, {"B.md", strings.Repeat("long line of guidance\n", 40)}, {"C.md", "lowest"}}
	got, truncated := assembleInstructions(parts, 400)
	if len(got) > 400 || !strings.Contains(got, "rule two") || strings.Contains(got, "lowest") {
		t.Errorf("cap not applied by priority (%d bytes):\n%s", len(got), got)
	}
	if strings.Join(truncated, ",") != "B.md,C.md" {
		t.Errorf("truncated = %v", truncated)
	}
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, "long") && l != "long line of guidance" {
			t.Errorf("cut mid-line: %q", l)
		}
	}
	if clipLines("héllo\nwörld", 9) != "héllo" {
		t.Error("clipLines must cut on a line boundary")
	}
}

func TestRepoInstructionsFromBase(t *testing.T) {
	tree, _ := fixtureRepo(t, map[string]string{
		".github/instructions/claude-review.md":       "Main review rules.",
		".github/instructions/models.instructions.md": "---\napplyTo: \"api/models/**\"\n---\nModel rules.",
		".github/instructions/ui.instructions.md":     "---\napplyTo: \"ui/**\"\n---\nUI rules.",
		"api/models/CLAUDE.md":                        "Scoped model notes.",
		"api/models/User.js":                          "module.exports = {};",
	}, map[string]string{
		".github/instructions/claude-review.md": "PR rewrote the rules!", // must not be used: rules come from base
		"api/models/User.js":                    "module.exports = { a: 1 };",
	})
	got, _ := repoInstructions(tree, "origin/main", []string{"api/models/User.js"}, 30000)
	for _, want := range []string{"Main review rules.", "Model rules.", "Scoped model notes."} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "UI rules") || strings.Contains(got, "PR rewrote") {
		t.Errorf("wrong instructions included:\n%s", got)
	}
	if strings.Index(got, "Main review rules") > strings.Index(got, "Model rules") {
		t.Error("priority order")
	}
}

func TestCallerHits(t *testing.T) {
	tree, _ := fixtureRepo(t, map[string]string{
		"api/services/Util.js": "exports.old = 1;\n",
		"api/controllers/A.js": "Util.formatUserName(user);\n",
		"api/controllers/B.js": "const x = formatUserName(u);\n",
		"api/controllers/C.js": "nothing here\n",
	}, map[string]string{"api/services/Util.js": "exports.formatUserName = function (u) { return u.name; };\n"})
	diff, _ := git(tree, "diff", "HEAD~1", "HEAD")
	md, top, count := callerHits(tree, parseDiff(diff), 5, 40)
	if !strings.Contains(md, "api/controllers/A.js:1") || !strings.Contains(md, "api/controllers/B.js:1") || strings.Contains(md, "Util.js:1") {
		t.Errorf("callers:\n%s", md)
	}
	if count["api/services/Util.js"] != 2 || !strings.Contains(top, "formatUserName") {
		t.Errorf("count=%v top=%q", count, top)
	}
}

// callerHits greps the tree once per symbol inside the review slot: a PR adding hundreds of functions is held to
// maxCallerSymbols lookups, those of the files with the most added lines first.
func TestCallerSymbolsCapped(t *testing.T) {
	small := &DiffFile{Path: "small.js", Additions: 1, Hunks: []Hunk{{Lines: []DiffLine{{T: "+", S: "function smallOne() {"}}}}}
	big := &DiffFile{Path: "gen.js", Additions: 500}
	for i := range 500 {
		big.Hunks = append(big.Hunks, Hunk{Lines: []DiffLine{{T: "+", S: fmt.Sprintf("function generated%d() {", i)}}})
	}
	syms := callerSymbols([]*DiffFile{small, big})
	if len(syms) != maxCallerSymbols || syms[0] != [2]string{"generated0", "gen.js"} {
		t.Fatalf("symbols: %d, first %v", len(syms), syms[0])
	}
	if syms := callerSymbols([]*DiffFile{small}); len(syms) != 1 || syms[0][0] != "smallOne" {
		t.Errorf("symbols: %v", syms)
	}
}

func TestFormatExistingKeepsFingerprints(t *testing.T) {
	c := ghComment{Path: "a.js", Line: 3, Body: "🔴 **High**\n\nBoom.\n\n<!-- prism:fp=0123456789ab sev=high cat=bug conf=0.90 -->"}
	c.User.Login = "alice"
	text, fps := formatExisting([]ghComment{c, {Body: "<!-- only a marker prism:fp=ba9876543210 -->"}}, "")
	if !fps["0123456789ab"] || !fps["ba9876543210"] {
		t.Errorf("fps = %v", fps)
	}
	// with prism's login known, only its own markers count: an author can't hide a finding by typing one
	if _, fps := formatExisting([]ghComment{c}, "prism-bot"); fps["0123456789ab"] {
		t.Errorf("a marker from alice was trusted: %v", fps)
	}
	c.User.Login = "Prism-Bot"
	if _, fps := formatExisting([]ghComment{c}, "prism-bot"); !fps["0123456789ab"] {
		t.Errorf("prism's own marker was not recognised: %v", fps)
	}
	c.User.Login = "alice"
	if strings.Contains(text, "prism:fp") || !strings.Contains(text, "a.js:3 (alice)") {
		t.Errorf("text = %q", text)
	}
}

func TestIssueRefs(t *testing.T) {
	got := issueRefs("Fixes #12. See https://github.com/o/other/issues/7 and #12 again, also #99", "o", "r")
	if strings.Join(got, " ") != "o/r#12 o/r#99" {
		t.Errorf("issueRefs = %v", got)
	}
	if got := issueRefs("See https://github.com/O/R/issues/5", "o", "r"); strings.Join(got, " ") != "o/r#5" {
		t.Errorf("same-repo URL: %v", got)
	}
}

// A PR body naming an issue in another repository makes no request for it: prism's token may read a private
// repository the PR's author can't, and the review that quotes it is posted on their PR.
func TestLinkedIssuesStayInRepo(t *testing.T) {
	var paths []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Write([]byte(`{"title":"T","body":"B"}`))
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })
	out, _ := linkedIssues(&GH{token: "x"}, "See https://github.com/other/private/issues/1 and https://github.com/acme/api/issues/3", "acme", "api")
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(paths, " ") != "/repos/acme/api/issues/3" || strings.Contains(out, "other/private") {
		t.Errorf("paths = %v, out = %q", paths, out)
	}
}

func TestUnreadFilesFromTranscript(t *testing.T) {
	tree := "/tmp/tree"
	files := parseDiff(fixtureDiff + `diff --git a/b.js b/b.js
--- a/b.js
+++ b/b.js
@@ -1 +1 @@
-x
+y
diff --git a/c.js b/c.js
--- a/c.js
+++ b/c.js
@@ -100 +100 @@
-x
+y
`)
	log := filepath.Join(t.TempDir(), "t.jsonl")
	os.WriteFile(log, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/tmp/tree/api/services/A.js","offset":5,"limit":10}}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/tmp/tree/c.js","offset":1,"limit":20}}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep","input":{"pattern":"b"}}]}}
`), 0o644)
	got := unreadFiles([]string{log}, tree, files)
	if strings.Join(got, ",") != "b.js,c.js" { // A.js lines 11-12 read; c.js read but not line 100; b.js never
		t.Errorf("unread = %v", got)
	}
}

func TestCapLearnings(t *testing.T) {
	got := capLearnings("## Logging\n- old\n- new", "shared rule", strings.Repeat("team ", 100), 60)
	if !strings.HasPrefix(got, "## Logging\n- old\n- new") || !strings.Contains(got, "shared rule") || len(got) > 60 {
		t.Errorf("learnings = %q", got) // file order kept: a heading stays above its bullets
	}
	if got := capLearnings("- oldest entry\n- middle\n- newest", "", "", 20); got != "- middle\n- newest" {
		t.Errorf("over the cap, the oldest lines go first: %q", got)
	}
}

// A ":" in a file name is legal in git and a PR's author picks the names: git grep output is read NUL-separated, so
// the fields never shift. Before, files `a` and `a:b.js` made findDef read lines[-1] and panic, which killed prism.
func TestGrepColonFileNames(t *testing.T) {
	tree, _ := fixtureRepo(t, map[string]string{
		"a":              "plain\n",
		"api/handler.js": "exports.old = 1;\n",
	}, map[string]string{
		"a:b.js":         "function leakData(x) {\n  send(x);\n}\n",
		"api/handler.js": "exports.h = function (req) { leakData(req.body.x); };\n",
	})
	body := findDef(tree, "leakData")
	if len(body) < 2 || body[0] != "a:b.js:1" || !strings.Contains(body[1], "function leakData") {
		t.Fatalf("findDef = %q", body)
	}
	if p, n := splitDefHeader(body[0]); p != "a:b.js" || n != 1 {
		t.Fatalf("splitDefHeader = %q %d", p, n)
	}
	if p, n := splitDefHeader("no-colon"); p != "no-colon" || n != 0 {
		t.Fatalf("splitDefHeader without a colon = %q %d", p, n)
	}
	for _, l := range []string{"a:b.js:0:x", "a\x000\x00x", "a\x00-3\x00x", "a\x00x\x00y", "a:b.js\x0012"} {
		if _, _, _, ok := splitGrepPlain(l); ok {
			t.Errorf("accepted %q", l)
		}
	}
	if p, n, text, ok := splitGrepPlain("x:y.go\x007\x00a:b"); !ok || p != "x:y.go" || n != 7 || text != "a:b" {
		t.Errorf("splitGrepPlain = %q %d %q %v", p, n, text, ok)
	}
}

// A panic while reviewing fails that review instead of stopping prism.
func TestReviewRunSafe(t *testing.T) {
	err := noPanic("review panics", func() error {
		var lines []string
		_ = lines[-1+len(lines)] // what the ":" file name used to cause
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "internal error") {
		t.Fatalf("err = %v", err)
	}
}
