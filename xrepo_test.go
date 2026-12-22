package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// xrepoEnv is a GateEnv over api.go in this repository and a checkout of acme/web with its signup client.
func xrepoEnv(t *testing.T) GateEnv {
	t.Helper()
	web := t.TempDir()
	os.MkdirAll(filepath.Join(web, "src"), 0o755)
	os.WriteFile(filepath.Join(web, "src", "signup.ts"), []byte("import x\n\nconst body = { user_name: name };\nfetch('/v1/signup', body);\n"), 0o644)
	env := testEnv(map[string][]string{"api.go": {"package api", "", "type Signup struct {", "\tUsername string `json:\"username\"`", "}"}},
		nil, map[string]map[int]bool{"api.go": {4: true}}, nil)
	env.Related = map[string]string{"acme/web": web}
	return env
}

const renamed = "\tUsername string `json:\"username\"`"

// A finding written with the older single "repo" (its counterpart as an "owner/name:path" evidence entry) loads as
// one affected repository with that counterpart; a stored finding with only "repo" still reads as one.
func TestCrossRepoBackCompat(t *testing.T) {
	env := xrepoEnv(t)
	raw := rawReview{Findings: []rawFinding{{Path: "api.go", Line: 4, Severity: "high", Category: "bug", Title: "Signup field renamed", Body: "b",
		Confidence: 0.9, Repo: "acme/web", Evidence: []Evidence{{Path: "api.go", Line: 4, Code: renamed}, {Path: "acme/web:src/signup.ts", Line: 3, Code: "const body = { user_name: name };"}}}}}
	fs := toFindings(raw, env.Tree, env)
	f := fs[0]
	if f.Repo != "acme/web" || f.InDiff || len(f.Repos) != 1 || f.Repos[0].Path != "src/signup.ts" || f.Repos[0].Line != 3 || f.Repos[0].Kind != "breaks" {
		t.Fatalf("legacy finding: %+v %+v", f, f.Repos)
	}
	if len(f.Evidence) != 1 || f.Evidence[0].Path != "api.go" {
		t.Fatalf("this side's evidence: %+v", f.Evidence)
	}
	var old Finding
	if err := json.Unmarshal([]byte(`{"id":"f1","path":"api.go","line":4,"status":"verified","title":"Drift","repo":"acme/web"}`), &old); err != nil {
		t.Fatal(err)
	}
	if cs := crossRepos(&old); len(cs) != 1 || cs[0].Repo != "acme/web" || cs[0].Kind != "breaks" {
		t.Fatalf("stored review: %+v", cs)
	}
	if body := renderBody(&Review{Findings: []*Finding{&old}}); !strings.Contains(body, "**`acme/web`**") || strings.Contains(body, "Outside the diff") {
		t.Fatalf("stored review's summary:\n%s", body)
	}
}

// Go checks both sides before a verifier runs: a counterpart not in a checkout of this review (another repository,
// or code that isn't there) is dropped, and with none left the finding is not verified. A verifier verifies one only
// with a ref into the other repository.
func TestCrossRepoGating(t *testing.T) {
	env := xrepoEnv(t)
	mk := func(title string, repos ...CrossRepo) rawFinding {
		return rawFinding{Path: "api.go", Line: 4, Severity: "high", Category: "bug", Title: title, Body: "b", Confidence: 0.9,
			Evidence: []Evidence{{Path: "api.go", Line: 4, Code: renamed}}, Repos: repos}
	}
	good := CrossRepo{Repo: "acme/web", Kind: "needs_change", Change: "Send username.", Path: "src/signup.ts", Line: 2, Code: "const body = { user_name: name };"}
	raw := rawReview{Findings: []rawFinding{
		mk("Both sides", good, CrossRepo{Repo: "acme/private", Kind: "breaks", Path: "a.go", Line: 1, Code: "x"}),
		mk("Unread repository", CrossRepo{Repo: "acme/private", Kind: "breaks", Path: "a.go", Line: 1, Code: "x"}),
		mk("Made-up counterpart", CrossRepo{Repo: "acme/web", Kind: "breaks", Path: "src/signup.ts", Line: 3, Code: "sendUsername()"}),
		{Path: "api.go", Line: 4, Severity: "high", Category: "bug", Title: "No code here", Body: "b", Confidence: 0.9, Repos: []CrossRepo{good}},
	}}
	yes := func(ref string) Check { return Check{"yes", ref} }
	other := Verdict{Checks: &Checks{yes("api.go:4"), yes("api.go:4"), yes("acme/web:src/signup.ts:3"), yes("api.go:4")}, Confidence: 0.9}
	fs, _ := postProcess(raw, map[string][]Verdict{fingerprint("api.go", "Both sides"): {other}}, env)
	by := map[string]*Finding{}
	for _, f := range fs {
		by[f.Title] = f
	}
	both := by["Both sides"]
	if both.Status != "verified" || both.InDiff || len(both.Repos) != 1 || both.Repos[0].Line != 3 || both.Repo != "acme/web" {
		t.Fatalf("both sides: %s %q %+v", both.Status, both.VerifierReason, both.Repos)
	}
	if strings.Contains(both.gateNote, "acme/private") || !strings.Contains(both.gateNote, "1 other counterparts") {
		t.Errorf("a repository the review didn't read is named to the verifier: %q", both.gateNote)
	}
	for _, title := range []string{"Unread repository", "Made-up counterpart", "No code here"} {
		if f := by[title]; f.Status != "skipped" || f.Repo == "" || f.InDiff {
			t.Errorf("%s: %s %q", title, f.Status, f.VerifierReason)
		}
	}
	// every check cites this repository only: not verified
	f := &Finding{Repo: "acme/web", Repos: []CrossRepo{good}, Severity: "high"}
	if st, _ := decide(f, Verdict{Checks: &Checks{yes("api.go:4"), yes("api.go:4"), yes("api.go:4"), yes("api.go:4")}}, env); st != "uncertain" {
		t.Fatalf("verified without the other side: %s", st)
	}
	if st, _ := decide(f, other, env); st != "verified" {
		t.Fatalf("with the other side: %s", st)
	}
}

// Heads-ups are kept only with code at their line in a checkout this review read, once each.
func TestHeadsUps(t *testing.T) {
	env := xrepoEnv(t)
	hs := checkHeadsUps([]HeadsUp{
		{Repo: "acme/web", Path: "acme/web:src/signup.ts", Line: 5, Code: "fetch('/v1/signup', body);", Note: "Posts to the changed route.", From: "api.go:4"},
		{Repo: "acme/web", Path: "src/signup.ts", Line: 4, Code: "fetch('/v1/signup', body);", Note: "Same place again."},
		{Repo: "acme/private", Path: "a.go", Line: 1, Code: "x", Note: "Never read: never named."},
		{Repo: "acme/web", Path: "src/signup.ts", Line: 1, Code: "not there", Note: "Made up."},
		{Repo: "acme/web", Path: "src/signup.ts", Line: 4, Code: "fetch('/v1/signup', body);"}, // no note
	}, env)
	if len(hs) != 1 || hs[0].Path != "src/signup.ts" || hs[0].Line != 4 || hs[0].From != "api.go:4" {
		t.Fatalf("heads-ups: %+v", hs)
	}
}

// The PR summary and the summary comment list Other repositories grouped by repository: what to change there, a link
// into its default branch, the finding it comes from (with its summary marker), and heads-ups marked as such.
func TestOtherReposRendering(t *testing.T) {
	stickyEnv(t, "")
	f := &Finding{ID: "f1", Path: "api.go", Line: 4, Severity: "high", Category: "bug", Title: "Signup field renamed", Status: "verified",
		Fingerprint: "abcdef012345", Repo: "acme/web", Repos: []CrossRepo{
			{Repo: "acme/web", Kind: "breaks", Change: "Read `username` in the signup form", Path: "src/sign up.ts", Line: 3},
			{Repo: "acme/mobile", Kind: "needs_change", Change: "Send username", Path: "app/signup.kt", Line: 9},
		}}
	unsure := &Finding{ID: "f2", Path: "api.go", Line: 4, Severity: "high", Title: "Unsure", Status: "uncertain", Repo: "acme/web",
		Repos: []CrossRepo{{Repo: "acme/web", Kind: "breaks", Path: "src/x.ts", Line: 1}}}
	r := &Review{ID: "acme-api-6", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 6}, Findings: []*Finding{f, unsure},
		HeadsUps: []HeadsUp{{Repo: "acme/admin", Path: "src/users.ts", Line: 7, Note: "Reads the signup payload", From: "api.go:4"}}}
	body := renderBody(r)
	for _, want := range []string{"<strong>Other repositories</strong> · 3 repositories", "**`acme/web`**", "**`acme/mobile`**", "**`acme/admin`**",
		"https://github.com/acme/web/blob/HEAD/src/sign%20up.ts#L3", "**Needs a matching change**", "**May affect** (a heads-up: no break found)",
		"from *Signup field renamed* (`api.go:4`)", "changed here: `api.go:4`"} {
		if !strings.Contains(body, want) {
			t.Errorf("summary misses %q:\n%s", want, body)
		}
	}
	if strings.Count(body, "prism:sfp=abcdef012345:v") != 1 || strings.Contains(body, "Outside the diff") || strings.Contains(body, "src/x.ts") {
		t.Errorf("one marker per finding, not under Outside the diff, unconfirmed ones stay in the app:\n%s", body)
	}
	if strings.Index(body, "acme/web") > strings.Index(body, "acme/mobile") || strings.Index(body, "acme/mobile") > strings.Index(body, "acme/admin") {
		t.Errorf("breaks first, then matching changes, then heads-ups:\n%s", body)
	}
	sticky := renderSticky(r, time.Unix(0, 0))
	if !strings.Contains(sticky, "Other repositories") || !strings.Contains(sticky, "`acme/web, acme/mobile` (other repositories)") {
		t.Errorf("sticky:\n%s", sticky)
	}
	// a long list collapses, and nothing is cut
	var many []CrossRepo
	for i := range 30 {
		many = append(many, CrossRepo{Repo: fmt.Sprintf("acme/r%02d", i), Kind: "breaks", Change: "x", Path: "a.go", Line: 1})
	}
	f.Repos = many
	long := renderBody(r)
	if !strings.Contains(long, "<details>\n<summary><strong>Other repositories</strong>") || !strings.Contains(long, "acme/r29") {
		t.Errorf("long list:\n%s", long)
	}
}

// Repositories the code graph found depending on the change are checked out for the review too, under the
// audience rule: a public repository's review never reads a private one, linked or not.
func TestGraphOnlyRepos(t *testing.T) {
	old, oldMeta := checkoutRelated, ghRepoMeta
	forget := func() { repoMetas.Range(func(k, _ any) bool { repoMetas.Delete(k); return true }) }
	forget()
	t.Cleanup(func() { checkoutRelated, ghRepoMeta = old, oldMeta; forget() })
	ghRepoMeta = func(o, n string) (repoMeta, error) { return repoMeta{Private: n == "secret"}, nil }
	var asked []Related
	checkoutRelated = func(rs []Related, _ func(string)) []Related {
		asked = append(asked, rs...)
		for i := range rs {
			rs[i].Dir = "/x/" + rs[i].Repo
		}
		return rs
	}
	authServer(t)
	have := []Related{{Repo: "acme/web"}}
	names := []string{"acme/web", "acme/api", "acme/secret", "acme/billing"}
	got := readGraphRepos("acme/api", false, names, have, func(string) {})
	if len(got) != 1 || got[0].Repo != "acme/billing" || !got[0].Graph || len(asked) != 1 {
		t.Fatalf("public review: %+v (asked %+v)", got, asked)
	}
	asked = nil
	if got := readGraphRepos("acme/api", true, names, have, func(string) {}); len(got) != 2 || !slices.ContainsFunc(got, func(r Related) bool { return r.Repo == "acme/secret" }) {
		t.Fatalf("private review: %+v", got)
	}
	if !strings.Contains(renderRelated("", got), "Not linked: prism's code graph found code here") {
		t.Errorf("render:\n%s", renderRelated("", got))
	}
}

// A link's contract and the pair's cross-repo rules reach the review with the link, either way.
func TestEdgeContractAndRules(t *testing.T) {
	authServer(t)
	stubRepoNames(t)
	testLinks(t, "acme/web", RepoLink{Repo: "acme/api", Note: "signup shape"})
	if err := dbExec(`UPDATE repo_edges SET contract = 'web posts {email, username} to POST /v1/signup' WHERE from_repo = 'acme/web'`); err != nil {
		t.Fatal(err)
	}
	if err := dbExec(`INSERT INTO edge_rules (from_repo, to_repo, rule, source) VALUES ('acme/api', 'acme/web', 'adding a required signup field needs it in the
		signup form', 'admin'), ('acme/other', 'acme/zzz', 'not about this pair', 'admin')`); err != nil {
		t.Fatal(err)
	}
	rs := relatedOf("acme", "api")
	if len(rs) != 1 || rs[0].Contract == "" || !slices.Equal(rs[0].Rules, []string{"acme/api → acme/web: adding a required signup field needs it in the signup form"}) {
		t.Fatalf("related: %+v", rs)
	}
	out := renderRelated("", rs)
	if !strings.Contains(out, "Contract, checked by prism against both sides' code: web posts") || !strings.Contains(out, "Cross-repo rule: acme/api → acme/web") || !strings.Contains(out, "Must stay in sync: signup shape") {
		t.Fatalf("render:\n%s", out)
	}
}

// Link learning counts every repository a verified finding reaches.
func TestLinkTargetsAllRepos(t *testing.T) {
	r := &Review{PR: PRInfo{Owner: "acme", Repo: "api"}, Findings: []*Finding{{Status: "verified", Repo: "acme/web",
		Repos: []CrossRepo{{Repo: "acme/web"}, {Repo: "acme/mobile"}}}}}
	if got := linkTargets(r); !slices.Equal(got, []string{"acme/mobile", "acme/web"}) {
		t.Fatalf("targets: %q", got)
	}
}

// Bypassing a cross-repo finding feeds decisions like any other, marked as crossing repositories.
func TestBypassCrossRepoDecision(t *testing.T) {
	testHome(t)
	f := &Finding{ID: "f1", Path: "api/a.go", Line: 3, Severity: "high", Category: "bug", Title: "Signup field renamed", Body: "b",
		Status: "verified", Fingerprint: "fpx", Repo: "acme/web", Repos: []CrossRepo{{Repo: "acme/web", Kind: "needs_change", Path: "src/a.ts", Line: 2}}}
	rv := storeReview(t, f)
	seedAdmin(t)
	h := routes("tok")
	if code, out := call(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", map[string]any{"finding_id": "f1", "kind": "accepted"}); code != 200 {
		t.Fatalf("bypass: %d %v", code, out)
	}
	ds := loadDecisions("o/r", time.Time{})
	if len(ds) != 1 || ds[0].Outcome != "accepted" || !ds[0].CrossRepo {
		t.Fatalf("decision: %+v", ds)
	}
}
