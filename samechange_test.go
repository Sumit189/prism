package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// sameRepo is a checkout of another repository: one commit of files.
func sameRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t",
		"GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	for p, s := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-q", "-m", "c"}} {
		if _, err := git(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const clampBase = `package util

// Clamp keeps v between lo and hi.
func Clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return lo
	}
	return v
}
`

// sameFixture is a pull request that fixes one line of a helper, and its diff.
func sameFixture(t *testing.T, base, head map[string]string) sameInput {
	t.Helper()
	tree, mb := fixtureRepo(t, base, head)
	diff := mustGit(t, tree, "diff", mb, "HEAD") + "\n"
	return sameInput{self: "acme/api", tree: tree, mergeBase: mb, files: parseDiff(diff), num: 7}
}

// A helper copied into another repository, renamed and recommented, is found from a one-line fix: whole (the
// function) and by its lines when the function differs elsewhere. A copy that has the fix already is not.
func TestSameChangeFindsCopiedHelper(t *testing.T) {
	testHome(t)
	in := sameFixture(t, map[string]string{"util/clamp.go": clampBase}, map[string]string{"util/clamp.go": strings.Replace(clampBase, "hi {\n\t\treturn lo", "hi {\n\t\treturn hi", 1)})
	y := sameRepo(t, map[string]string{
		// renamed names and function, other comments and spacing
		"pkg/limits/bound.go": "package limits\n\nimport \"fmt\"\n\n// bound: copied from util\nfunc Bound(x, min, max int) int {\n\tif x < min {\n\t\treturn min    // low\n\t}\n\tif   x > max {\n\t\treturn min\n\t}\n\treturn x\n}\n",
		// the function has one more line: only the lines around the change match
		"pkg/limits/fit.go": "package limits\n\nfunc Fit(a, b, c int) int {\n\tcount(a)\n\tif a > c {\n\t\treturn b\n\t}\n\treturn a\n}\n",
		// fixed already
		"pkg/limits/fixed.go": "package limits\n\nfunc Fixed(x, min, max int) int {\n\tif x < min {\n\t\treturn min\n\t}\n\tif x > max {\n\t\treturn max\n\t}\n\treturn x\n}\n",
	})
	in.related = []Related{{Repo: "acme/web", Dir: y, Head: "abc"}}
	got := rankSame(findSameChanges(in))
	byPath := map[string]*SameChange{}
	for _, s := range got {
		byPath[s.Path] = s
	}
	if len(got) != 2 {
		t.Fatalf("suggestions: %+v", got)
	}
	b := byPath["pkg/limits/bound.go"]
	if b == nil || b.Match != "function" || b.Line != 11 || b.CodeAt != 10 || !strings.Contains(b.Code, "return min\n\t}\n\treturn x") ||
		b.Repo != "acme/web" || b.PRPath != "util/clamp.go" || b.PRLine != 9 || !strings.Contains(b.Change, "-\t\treturn lo\n+\t\treturn hi") || b.Fingerprint == "" {
		t.Errorf("copied helper: %+v", b)
	}
	if f := byPath["pkg/limits/fit.go"]; f == nil || f.Match != "lines" || f.Line != 6 {
		t.Errorf("lines match: %+v", f)
	}
	if byPath["pkg/limits/fixed.go"] != nil {
		t.Error("a copy with the fix already is not suggested")
	}
	if got[0].ID != "s1" || got[1].ID != "s2" {
		t.Errorf("ids: %s %s", got[0].ID, got[1].ID)
	}
}

// Blank lines, comments, imports and boilerplate never count as a change or anchor a match; any other line does.
func TestSameChangeIgnoresBoilerplate(t *testing.T) {
	src := "package x\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\n// a comment\nfunc f() error {\n\tif err != nil {\n\t\treturn err\n\t}\n\n\tx := load(\"a\")\n\treturn nil\n}\n"
	ls := normalizeSource([]byte(src), "go")
	kept := map[int]bool{}
	for _, l := range ls {
		kept[l.n] = l.anchor
	}
	for n, anchor := range map[int]bool{9: true, 10: false, 11: false, 14: true, 15: false} {
		if a, ok := kept[n]; !ok || a != anchor {
			t.Errorf("line %d: kept %v, anchor %v (want anchor %v)", n, ok, a, anchor)
		}
	}
	for _, n := range []int{1, 2, 3, 4, 5, 6, 7, 8, 12, 13, 16} {
		if _, ok := kept[n]; ok {
			t.Errorf("line %d is kept", n)
		}
	}
	// a change of imports, comments and whitespace only: nothing to look for
	testHome(t)
	head := strings.Replace(strings.Replace(src, "\"os\"", "\"os\"\n\t\"strings\"", 1), "// a comment", "// another comment", 1)
	head = strings.Replace(head, "x := load(\"a\")", "x  :=  load( \"a\" )", 1)
	in := sameFixture(t, map[string]string{"x.go": src}, map[string]string{"x.go": head})
	if bs := prChangeBlocks(in.tree, in.mergeBase, in.files); len(bs) != 0 {
		t.Errorf("blocks: %+v", bs)
	}
	// a pure addition anchored only by boilerplate on one side still needs a real line on both sides
	js := "function g(a) {\n  const b = a.trim();\n  return b;\n}\n"
	if ls := normalizeSource([]byte(js), "javascript"); len(ls) != 3 || !ls[1].anchor {
		t.Errorf("js: %+v", ls)
	}
}

// A dependency this pull request bumps that another repository still has older is suggested; a security one when
// the old version had an advisory the bump fixes. A newer pin there is left alone.
func TestSameChangeOldDependencyPin(t *testing.T) {
	testHome(t)
	mod := func(v string) string {
		return "module example.com/api\n\ngo 1.22\n\nrequire (\n\tgithub.com/foo/bar " + v + "\n\tgithub.com/foo/baz v0.3.0\n)\n"
	}
	in := sameFixture(t, map[string]string{"go.mod": mod("v1.2.0")}, map[string]string{"go.mod": mod("v1.2.5")})
	y := sameRepo(t, map[string]string{"go.mod": "module example.com/web\n\ngo 1.22\n\nrequire github.com/foo/bar v1.2.0\n"})
	z := sameRepo(t, map[string]string{"go.mod": "module example.com/cli\n\ngo 1.22\n\nrequire github.com/foo/bar v1.3.0\n"})
	in.related = []Related{{Repo: "acme/web", Dir: y}, {Repo: "acme/cli", Dir: z}}
	got := findSameChanges(in)
	if len(got) != 1 {
		t.Fatalf("suggestions: %+v", got)
	}
	s := got[0]
	if s.Kind != "dependency" || s.Repo != "acme/web" || s.Path != "go.mod" || s.Line != 5 || s.Code != "require github.com/foo/bar v1.2.0" ||
		s.Dep == nil || s.Dep.Name != "github.com/foo/bar" || s.Dep.To == "" || s.Dep.Have != s.Dep.From || !s.Checked {
		t.Errorf("dependency: %+v %+v", s, s.Dep)
	}
	// the old version had an advisory the bump fixes: a security fix there too
	in.adv = &prAdvisories{view: &AdvisoryCheck{State: "checked", Fixed: []AdvisoryFix{{ID: "GO-2024-0001", Eco: s.Dep.Eco, Package: s.Dep.Name, From: s.Dep.From, To: s.Dep.To}}}}
	got = findSameChanges(in)
	if len(got) != 1 || got[0].Kind != "security" || got[0].Dep.Fixes != "GO-2024-0001" || !strings.Contains(got[0].Body, "GO-2024-0001") {
		t.Errorf("security: %+v", got)
	}
}

// A public repository's review never searches a private related repository (relatedForAudience leaves it out before
// it is checked out), and a suggestion is not posted once the other repository can't be shown on the pull request.
func TestSameChangePrivacy(t *testing.T) {
	testHome(t)
	old := ghRepoMeta
	forget := func() { repoMetas.Range(func(k, _ any) bool { repoMetas.Delete(k); return true }) }
	forget()
	private := map[string]bool{"acme/secret": true}
	t.Cleanup(func() { ghRepoMeta = old; forget() })
	ghRepoMeta = func(o, n string) (repoMeta, error) { return repoMeta{Private: private[o+"/"+n]}, nil }
	in := sameFixture(t, map[string]string{"util/clamp.go": clampBase}, map[string]string{"util/clamp.go": strings.Replace(clampBase, "hi {\n\t\treturn lo", "hi {\n\t\treturn hi", 1)})
	y := sameRepo(t, map[string]string{"clamp.go": clampBase})
	rel := []Related{{Repo: "acme/secret", Dir: y}, {Repo: "acme/open", Dir: y}}
	in.related = relatedForAudience(false, rel, func(string) {})
	got := findSameChanges(in)
	if len(got) != 1 || got[0].Repo != "acme/open" {
		t.Fatalf("public review: %+v", got)
	}
	in.related = relatedForAudience(true, rel, func(string) {})
	if got := findSameChanges(in); len(got) != 2 {
		t.Fatalf("private review: %+v", got)
	}
	// posting re-checks: the other repository went private since the review
	rv := &Review{ID: "acme-api-7-same", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 7, HeadSHA: "h"},
		SameChange: rankSame([]*SameChange{{Kind: "bug", Repo: "acme/open", Path: "clamp.go", Line: 9, Title: "t", Body: "b", Fingerprint: "f1"}})}
	putReview(t, rv)
	oldPost := askComment
	t.Cleanup(func() { askComment = oldPost })
	var posted []string
	askComment = func(_, _ string, _ int, body string) (int64, string, error) {
		posted = append(posted, body)
		return 1, "https://example.test/c/1", nil
	}
	private["acme/open"] = true
	forget()
	if _, err := postSameChange(rv, "s1", ""); err == nil || !strings.Contains(err.Error(), "private") || len(posted) != 0 {
		t.Fatalf("posted a private repository's code on a public pull request: %v %q", err, posted)
	}
}

// The summary and the sticky comment list suggestions under Other repositories, ranked, with where and the matching
// lines; never what the model ruled out or a person set aside, and never as findings.
func TestSameChangeRendering(t *testing.T) {
	ss := rankSame([]*SameChange{
		{Kind: "other", Repo: "acme/web", Path: "b.go", Line: 3, Title: "Same change in acme/web", Body: "copy", Code: "x := 1", Fingerprint: "a"},
		{Kind: "dependency", Repo: "acme/web", Path: "go.mod", Line: 5, Title: "Bump bar to 1.2.5 in acme/web", Body: "still 1.2.0", Code: "require bar v1.2.0", Checked: true, Fingerprint: "b"},
		{Kind: "security", Repo: "acme/cli", Path: "auth/check.go", Line: 10, EndLine: 12, Title: "Check the caller's role in deleteProject", Body: "missing check", Code: "func deleteProject() {\n\tdb.Delete()\n}", Checked: true, Fingerprint: "c"},
		{Kind: "bug", Repo: "acme/cli", Path: "c.go", Line: 1, Title: "Zz dropped one", Dropped: true, Fingerprint: "d"},
		{Kind: "bug", Repo: "acme/cli", Path: "d.go", Line: 1, Title: "Zz set aside one", Outcome: "dismissed", Fingerprint: "e"},
	})
	if ss[0].Kind != "security" || ss[1].Kind != "bug" || ss[3].Kind != "dependency" || ss[4].Kind != "other" {
		t.Errorf("ranking: %s %s %s %s %s", ss[0].Kind, ss[1].Kind, ss[2].Kind, ss[3].Kind, ss[4].Kind)
	}
	r := &Review{ID: "r", Status: "done", Risk: "low", Summary: "s", PR: PRInfo{Owner: "acme", Repo: "api", Number: 1, HeadSHA: "abcdef1"}, SameChange: ss}
	body := renderBody(r)
	for _, want := range []string{"<summary><strong>Other repositories</strong> · 2 repositories</summary>", "**Same change suggested** · 3", "**Security fix** · `acme/cli` `auth/check.go:10-12`",
		"Check the caller's role in deleteProject", "  ```go\n  func deleteProject() {\n  \tdb.Delete()\n  }\n  ```", "**Dependency bump**", "(not checked by a model)"} {
		if !strings.Contains(body, want) {
			t.Errorf("summary lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Zz ") {
		t.Errorf("summary lists what was ruled out or set aside:\n%s", body)
	}
	if strings.Index(body, "Security fix") > strings.Index(body, "Dependency bump") {
		t.Error("security first")
	}
	if !strings.Contains(body, "0 raised · 0 verified") {
		t.Errorf("suggestions counted as findings:\n%s", body)
	}
	sticky := renderSticky(r, time.Now())
	if !strings.Contains(sticky, "<strong>Other repositories</strong>") || !strings.Contains(sticky, "| Security fix | `acme/cli` `auth/check.go:10-12` | Check the caller's role in deleteProject |") ||
		strings.Contains(sticky, "Zz ") || !strings.Contains(sticky, "No verified issues.") {
		t.Errorf("sticky:\n%s", sticky)
	}
	if strings.Contains(renderBody(&Review{}), "Other repositories") {
		t.Error("no suggestions, no section")
	}
	c := sameChangeComment(ss[0])
	if !strings.Contains(c, "Same change suggested in `acme/cli`") || !strings.Contains(c, "`auth/check.go:10-12`") || strings.Contains(c, "GitHub") {
		t.Errorf("comment:\n%s", c)
	}
}

// The whole review: Go's match goes to the model, which words it or rules it out; what it said carries to the next
// review of the pull request without a model call; posting and bypassing are decisions, and one set aside isn't
// suggested again.
func TestReviewSuggestsSameChange(t *testing.T) {
	testHome(t)
	in := sameFixture(t, map[string]string{"util/clamp.go": clampBase, "util/other.go": "package util\n\nfunc Other(a int) int {\n\tlog(a)\n\treturn a + 1\n}\n"},
		map[string]string{"util/clamp.go": strings.Replace(clampBase, "hi {\n\t\treturn lo", "hi {\n\t\treturn hi", 1), "util/other.go": "package util\n\nfunc Other(a int) int {\n\tlog(a)\n\treturn a + 2\n}\n"})
	y := sameRepo(t, map[string]string{"limits.go": "package limits\n\nfunc Bound(x, min, max int) int {\n\tif x < min {\n\t\treturn min\n\t}\n\tif x > max {\n\t\treturn min\n\t}\n\treturn x\n}\n",
		"inc.go": "package limits\n\nfunc Inc(n int) int {\n\tlog(n)\n\treturn n + 1\n}\n"})
	head := mustGit(t, in.tree, "rev-parse", "HEAD")
	diff := mustGit(t, in.tree, "diff", in.mergeBase, "HEAD") + "\n"
	calls := 0
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(ctx context.Context, cr ModelRun, out any) error {
		switch o := out.(type) {
		case *rawReview:
			*o = rawReview{Summary: "Fixes Clamp."}
		case *sameAnswer:
			calls++
			if !strings.Contains(cr.Prompt, "acme/web") || !strings.Contains(cr.Prompt, "limits.go:8") || cr.AddDirs[0] != y || cr.Tools != nil {
				t.Errorf("same-change run: %+v\n%s", cr.AddDirs, cr.Prompt)
			}
			for _, id := range []string{"c1", "c2"} {
				a := struct {
					ID      string `json:"id"`
					Applies bool   `json:"applies"`
					Kind    string `json:"kind"`
					Title   string `json:"title"`
					Body    string `json:"body"`
					Reason  string `json:"reason"`
				}{ID: id, Reason: "read it"}
				if strings.Contains(cr.Prompt, "### "+id+"\n\nThis pull request, `util/clamp.go`") {
					a.Applies, a.Kind, a.Title, a.Body = true, "bug", "Return max when x is over it in Bound", "Bound returns min for a value over max."
				}
				o.Suggestions = append(o.Suggestions, a)
			}
		}
		return nil
	}
	run := func(id string, base *Review) *Review {
		r := &Review{ID: id, Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 7, HeadSHA: head}, base: base}
		putReview(t, r)
		pin := prInput{Tree: in.tree, BaseRef: "origin/main", MergeBase: in.mergeBase, DiffArgs: []string{in.mergeBase, "HEAD", "--", "."}, DiffText: diff,
			Related: []Related{{Repo: "acme/web", Dir: y, Head: "abc"}}}
		if err := r.review(context.Background(), pin); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := run("acme-api-7-s1", nil)
	if calls != 1 || len(r.SameChange) != 2 {
		t.Fatalf("calls %d, suggestions %+v", calls, r.SameChange)
	}
	s, out := r.SameChange[0], r.SameChange[1]
	if s.Kind != "bug" || !s.Checked || s.Path != "limits.go" || s.Line != 8 || s.Title != "Return max when x is over it in Bound" || s.ID != "s1" {
		t.Errorf("kept: %+v", s)
	}
	if !out.Dropped || out.Path != "inc.go" || out.Why != "read it" {
		t.Errorf("ruled out: %+v", out)
	}
	if !strings.Contains(r.SummaryBody, "Return max when x is over it in Bound") || strings.Contains(r.SummaryBody, "inc.go") || r.Stats.Raised != 0 || len(r.Findings) != 0 {
		t.Errorf("summary or findings:\n%s\n%+v", r.SummaryBody, r.Findings)
	}
	stored := getReview(r.ID)
	if stored == nil || len(stored.SameChange) != 2 {
		t.Fatal("not stored with the review")
	}

	// a person posts it: a comment in the conversation, and a decision
	oldPost := askComment
	t.Cleanup(func() { askComment = oldPost })
	var posted []string
	askComment = func(_, _ string, _ int, body string) (int64, string, error) {
		posted = append(posted, body)
		return 1, "https://example.test/c/1", nil
	}
	old2 := ghRepoMeta
	t.Cleanup(func() { ghRepoMeta = old2; repoMetas.Range(func(k, _ any) bool { repoMetas.Delete(k); return true }) })
	ghRepoMeta = func(string, string) (repoMeta, error) { return repoMeta{}, nil }
	url, err := postSameChange(r, "s1", "")
	if err != nil || url != "https://example.test/c/1" || len(posted) != 1 || !strings.Contains(posted[0], "Same change suggested in `acme/web`") ||
		!strings.Contains(posted[0], summaryMarker) || s.Outcome != "posted" {
		t.Fatalf("post: %v %q %+v", err, posted, s)
	}
	if _, err := postSameChange(r, "s1", ""); err == nil {
		t.Error("posted twice")
	}
	if _, err := postSameChange(r, "s2", ""); err == nil {
		t.Error("posted what the model ruled out")
	}

	// the next review of the pull request: the model's answers and the post carry over, no model call
	r2 := run("acme-api-7-s2", r)
	if calls != 1 || len(r2.SameChange) != 2 || r2.SameChange[0].Outcome != "posted" || !r2.SameChange[0].Checked || !r2.SameChange[1].Dropped {
		t.Fatalf("carried: calls %d %+v", calls, r2.SameChange)
	}

	// bypassed in a later review: a decision, and not suggested again (nor listed in the summary)
	r2.mu.Lock()
	r2.SameChange[0].Outcome = "" // as if it had not been posted, to bypass it
	r2.mu.Unlock()
	if err := bypassSameChange(r2, "s1", false, &FindingNote{By: "Ana", Reason: "prism is wrong"}, "Bound is meant to clamp low"); err != nil {
		t.Fatal(err)
	}
	var mine []Decision
	for _, d := range loadDecisions("acme/api", time.Now().Add(-time.Hour)) {
		if d.Category == sameCategory {
			mine = append(mine, d)
		}
	}
	if len(mine) != 2 || mine[0].Outcome != "posted" || mine[1].Outcome != "dismissed" || mine[1].By != "Ana" || mine[1].Path != "acme/web:limits.go" || !mine[1].CrossRepo {
		t.Fatalf("decisions: %+v", mine)
	}
	if strings.Contains(renderBody(r2), "Same change suggested") {
		t.Errorf("a bypassed suggestion is listed:\n%s", renderBody(r2))
	}
	fresh := []*SameChange{{Fingerprint: s.Fingerprint}, {Fingerprint: "other"}}
	carrySame(fresh, sameInput{num: 8, decided: recentDecisions("acme/api")})
	if fresh[0].Outcome != "dismissed" || fresh[0].Bypassed == nil || fresh[0].Bypassed.By != "Ana" || fresh[1].Outcome != "" {
		t.Errorf("a later pull request: %+v %+v", fresh[0], fresh[1])
	}
}

// Keywords are per language: `in` is an ordinary name in Go (renameable like `s`), and a keyword in JavaScript.
func TestSameKeywordsPerLanguage(t *testing.T) {
	shape := func(src, lang string) []string {
		var out []string
		for _, l := range normalizeSource([]byte(src), lang) {
			for _, tk := range l.toks {
				if strings.HasPrefix(tk, "\x01") {
					tk = "\x01"
				}
				out = append(out, tk)
			}
		}
		return out
	}
	a := shape("func MatchKey(in string) string { return strings.ToLower(in) }\n", "go")
	b := shape("func MatchKey(s string) string { return strings.ToLower(s) }\n", "go")
	if !slices.Equal(a, b) {
		t.Fatalf("go: %q vs %q", a, b)
	}
	if js := shape("for (const k in obj) {}\n", "javascript"); !slices.Contains(js, "in") {
		t.Fatalf("js: %q", js)
	}
}

// A related repository's index is built once per checkout (its directory names the commit) and reused by every review;
// a new checkout of it replaces the old index.
func TestSameIndexIsReused(t *testing.T) {
	files := map[string]string{"util/clamp.go": clampBase}
	dir1, dir2 := sameRepo(t, files), sameRepo(t, files)
	fams := map[string]bool{sameFamily("go"): true}
	a := sameIndexFor(Related{Repo: "Acme/Lib", Dir: dir1}, fams)
	if len(a.files) != 1 || sameIndexFor(Related{Repo: "acme/lib", Dir: dir1}, fams) != a {
		t.Fatalf("not reused: %d files", len(a.files))
	}
	if b := sameIndexFor(Related{Repo: "acme/lib", Dir: dir2}, fams); b == a || len(b.files) != 1 {
		t.Fatal("a new checkout reused the old index")
	}
	n := 0
	sameIndexes.Lock()
	for k := range sameIndexes.m {
		if strings.HasPrefix(k, "acme/lib|") {
			n++
		}
	}
	sameIndexes.Unlock()
	if n != 1 {
		t.Fatalf("%d indexes kept for one repository", n)
	}
}
