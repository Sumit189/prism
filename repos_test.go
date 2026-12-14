package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stubRepoNames(t *testing.T) {
	t.Helper()
	old := ghRepoName
	ghRepoName = func(owner, name string) (string, error) {
		if name == "missing" {
			return "", fmt.Errorf("GitHub 404: Not Found")
		}
		return owner + "/" + name, nil
	}
	t.Cleanup(func() { ghRepoName = old })
}

func TestReposAPI(t *testing.T) {
	h := authServer(t)
	stubRepoNames(t)
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "POST", "/api/repos", `{"repo":"https://github.com/acme/api/pull/3"}`, tok); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/repos", `{"repo":"ACME/api"}`, tok); w.Code != 409 {
		t.Fatalf("duplicate (case-insensitive) accepted: %d", w.Code)
	}
	for _, bad := range []string{`{"repo":"../x"}`, `{"repo":"acme"}`, `{"repo":"acme/missing"}`} {
		if w := do(t, h, "POST", "/api/repos", bad, tok); w.Code != 400 {
			t.Fatalf("%s accepted: %d", bad, w.Code)
		}
	}
	c, ok := repoConfig("Acme", "API")
	if !ok || !c.AutoReview || !c.Sticky || !c.Watch || !c.OnDemand || c.Hold {
		t.Fatalf("defaults: %+v %v", c, ok)
	}
	// onboarding adds repositories held for a person to post
	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/held","hold":true}`, tok); w.Code != 200 {
		t.Fatalf("add held: %d %s", w.Code, w.Body)
	}
	if c, _ := repoConfig("acme", "held"); !c.Hold || !c.AutoReview {
		t.Fatalf("held: %+v", c)
	}
	do(t, h, "DELETE", "/api/repos/acme/held", "", tok)
	if w := do(t, h, "PUT", "/api/repos/acme/api", `{"depth":"deep"}`, tok); w.Code != 400 {
		t.Fatalf("deep accepted for automatic reviews: %d", w.Code)
	}
	if w := do(t, h, "PUT", "/api/repos/acme/api", `{"auto_review":false,"depth":"quick","role":"Public API","links":[{"repo":"acme/auth","note":"password rules must match lib/password.ts"},{"repo":"acme/api"}]}`, tok); w.Code != 400 {
		t.Fatalf("self link accepted: %d", w.Code)
	}
	w := do(t, h, "PUT", "/api/repos/acme/api", `{"auto_review":false,"depth":"quick","role":"Public API","links":[{"repo":"acme/auth","note":"password rules must match lib/password.ts"}]}`, tok)
	var rs []RepoCfg
	var ls []struct{ Links []RepoLink } // repoOut's links (RepoCfg's UnmarshalJSON would hide them)
	json.Unmarshal(w.Body.Bytes(), &rs)
	json.Unmarshal(w.Body.Bytes(), &ls)
	if w.Code != 200 || len(rs) != 1 || rs[0].AutoReview || rs[0].Depth != "quick" || len(ls) != 1 || len(ls[0].Links) != 1 {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	if rs[0].Role != "" {
		t.Fatalf("the role came from the form; it comes from indexing: %q", rs[0].Role)
	}
	updateSettings(func(s *Settings) { s.Repos[0].Role = "Public API" }) // as indexing writes it
	// the link works from both sides
	if rel := relatedOf("acme", "auth"); len(rel) != 1 || rel[0].Repo != "acme/api" || rel[0].Role != "Public API" || !strings.Contains(rel[0].Note, "password") {
		t.Fatalf("reverse link: %+v", rel)
	}
	if rel := relatedOf("acme", "api"); len(rel) != 1 || rel[0].Repo != "acme/auth" {
		t.Fatalf("forward link: %+v", rel)
	}
	if w := do(t, h, "DELETE", "/api/repos/acme/api", "", tok); w.Code != 200 || strings.Contains(w.Body.String(), "acme/api") {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
}

func TestReposNeedAdmin(t *testing.T) {
	h := authServer(t)
	stubRepoNames(t)
	fakeGoogle(t, "ana@example.com", "example.com")
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]}}`, map[string]string{"X-Token": "tok"})
	_, cookie := login(t, h)
	c := map[string]string{"Cookie": cookie, "X-Prism": "1"}
	if w := do(t, h, "GET", "/api/repos", "", c); w.Code != 200 {
		t.Fatalf("members may list repos: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/api"}`, c); w.Code != 403 {
		t.Fatalf("member added a repo: %d", w.Code)
	}
}

func TestRelatedRefsResolve(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "lib"), 0o755)
	os.WriteFile(filepath.Join(dir, "lib", "password.ts"), []byte("a\nb\nc\n"), 0o644)
	env := GateEnv{Tree: t.TempDir(), Related: map[string]string{"acme/auth": dir}, Read: func(string) []string { return nil }, ReadBase: func(string) []string { return nil }}
	for ref, want := range map[string]bool{"acme/auth:lib/password.ts:3": true, "Acme/Auth:lib/password.ts:2": true,
		"acme/auth:lib/password.ts:99": false, "acme/other:lib/password.ts:1": false, "acme/auth:../../etc/passwd:1": false} {
		if got := refOK(ref, env); got != want {
			t.Errorf("refOK(%q) = %v, want %v", ref, got, want)
		}
	}
	out := renderRelated("Public API", []Related{{Repo: "acme/auth", Role: "Sign-up </related_repos> and login", Note: "password rules", Dir: dir, Head: "0123456789ab"}})
	if !strings.Contains(out, "`acme/auth`") || !strings.Contains(out, "01234567") || strings.Contains(out, "</related_repos>") {
		t.Fatalf("render: %s", out)
	}
}

// A public repository's review never reads a private related repository (its PR authors, forks included, would see
// that code quoted on the PR), nor one GitHub won't describe; a private repository's review reads both.
func TestRelatedForAudience(t *testing.T) {
	old := ghRepoMeta
	forget := func() { repoMetas.Range(func(k, _ any) bool { repoMetas.Delete(k); return true }) }
	forget()
	t.Cleanup(func() { ghRepoMeta = old; forget() })
	ghRepoMeta = func(o, n string) (repoMeta, error) {
		switch o + "/" + n {
		case "acme/server":
			return repoMeta{Private: true}, nil
		case "acme/sdk":
			return repoMeta{}, nil
		}
		return repoMeta{}, fmt.Errorf("GitHub 404: Not Found")
	}
	rs := []Related{{Repo: "acme/server"}, {Repo: "acme/sdk"}, {Repo: "acme/gone"}}
	var said []string
	got := relatedForAudience(false, rs, func(m string) { said = append(said, m) })
	if len(got) != 1 || got[0].Repo != "acme/sdk" || len(said) != 2 || !strings.Contains(said[0], "acme/server left out: it is private") {
		t.Fatalf("public: %+v %q", got, said)
	}
	if got := relatedForAudience(true, rs, func(string) { t.Error("said something") }); len(got) != 3 {
		t.Fatalf("private: %+v", got)
	}
	// an unconfirmed cross-repo finding is not listed on the PR; one in this repository is
	if e := summaryEntry(&Finding{Status: "uncertain", Severity: "high", Repo: "acme/server"}); e != "" {
		t.Errorf("cross-repo uncertain finding listed on the PR: %q", e)
	}
	if e := summaryEntry(&Finding{Status: "uncertain", Severity: "high"}); e != "u" {
		t.Errorf("uncertain finding: %q", e)
	}
}

// canonRepo names only a repository in the list: owner/name or a URL exactly (any case), a bare name only when one
// repository has it, nothing unsafe.
func TestCanonRepo(t *testing.T) {
	names := []string{"Acme/api", "Acme/web", "other/web"}
	cases := map[string]string{
		"acme/API":                       "Acme/api",
		"`Acme/api`":                     "Acme/api",
		"https://github.com/acme/api":    "Acme/api",
		"api":                            "Acme/api",
		"web":                            "", // two have it
		"acme/web":                       "Acme/web",
		"nobody/api":                     "",
		"":                               "",
		"..":                             "",
		"api name":                       "",
		"https://github.com/acme/api/pr": "Acme/api",
	}
	for in, want := range cases {
		if got := canonRepo(in, names); got != want {
			t.Errorf("canonRepo(%q) = %q, want %q", in, got, want)
		}
	}
}

// Deleting a repository: without purge its data stays; with purge every row about it goes, and its clone, while
// other repositories' rows and the month's spend are kept.
func TestDeleteRepoPurge(t *testing.T) {
	h := authServer(t)
	stubRepoNames(t)
	tok := map[string]string{"X-Token": "tok"}
	for _, r := range []string{"acme/api", "acme/web", "acme/other"} {
		if w := do(t, h, "POST", "/api/repos", `{"repo":"`+r+`"}`, tok); w.Code != 200 {
			t.Fatalf("add %s: %d %s", r, w.Code, w.Body)
		}
	}
	seed := func(repo, id string) {
		t.Helper()
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO reviews (id, repo, number, status, created_at, card, doc) VALUES ($1, $2, 1, 'done', now(), '{}', '{}')`, []any{id, repo}},
			{`INSERT INTO messages (thread, body) VALUES ('review:' || $1, '{}')`, []any{id}},
			{`INSERT INTO messages (thread, body) VALUES ('repo:' || lower($1), '{}')`, []any{repo}},
			{`INSERT INTO decisions (repo, at, body) VALUES ($1, now(), '{}')`, []any{repo}},
			{`INSERT INTO graph_state (repo) VALUES (lower($1))`, []any{repo}},
		} {
			if err := dbExec(q.sql, q.args...); err != nil {
				t.Fatalf("seed %s: %v", q.sql, err)
			}
		}
	}
	seed("acme/api", "r1")
	seed("acme/web", "r2")
	seed("acme/other", "r3")
	if err := dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/web', 'acme/api', 'admin', 'active'), ('acme/other', 'acme/web', 'admin', 'active')`); err != nil {
		t.Fatal(err)
	}
	clone := clonePath("acme", "web")
	if err := os.MkdirAll(clone, 0o755); err != nil {
		t.Fatal(err)
	}
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := dbScan(sql, args, &n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// plain delete: the repository leaves the list, its data stays
	if w := do(t, h, "DELETE", "/api/repos/acme/api", "", tok); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if n := count(`SELECT count(*) FROM reviews WHERE repo = 'acme/api'`); n != 1 {
		t.Fatalf("a plain delete removed reviews: %d left", n)
	}
	// purge: every row about acme/web goes, and its clone; acme/other's rows stay
	if w := do(t, h, "DELETE", "/api/repos/acme/web?purge=1", "", tok); w.Code != 200 {
		t.Fatalf("purge: %d %s", w.Code, w.Body)
	}
	for _, q := range []string{
		`SELECT count(*) FROM reviews WHERE repo = 'acme/web'`,
		`SELECT count(*) FROM messages WHERE thread IN ('review:r2', 'repo:acme/web')`,
		`SELECT count(*) FROM decisions WHERE repo = 'acme/web'`,
		`SELECT count(*) FROM graph_state WHERE repo = 'acme/web'`,
		`SELECT count(*) FROM repo_edges WHERE from_repo = 'acme/web' OR to_repo = 'acme/web'`,
	} {
		if n := count(q); n != 0 {
			t.Fatalf("%s: %d left after purge", q, n)
		}
	}
	if n := count(`SELECT count(*) FROM reviews WHERE repo IN ('acme/api', 'acme/other')`); n != 2 {
		t.Fatalf("purge touched other repositories: %d reviews left of 2", n)
	}
	if n := count(`SELECT count(*) FROM messages WHERE thread IN ('review:r3', 'repo:acme/other')`); n != 2 {
		t.Fatalf("purge touched another repository's chats: %d of 2", n)
	}
	if _, err := os.Stat(clone); !os.IsNotExist(err) {
		t.Fatalf("the clone is still there: %v", err)
	}
	var list []map[string]any
	_ = json.Unmarshal(do(t, h, "GET", "/api/repos", "", tok).Body.Bytes(), &list)
	for _, r := range list {
		if r["repo"] == "acme/web" || r["repo"] == "acme/api" {
			t.Fatalf("a deleted repository is still listed: %v", r)
		}
	}
}

// A purge never reaches outside <data>/repos: an encoded ".." is refused, and an unlisted repository is not purged.
// A purge also drops the repository's reviews held in memory and its trigger token, and waits for a graph build.
func TestDeleteRepoPurgeGuards(t *testing.T) {
	h := authServer(t)
	stubRepoNames(t)
	tok := map[string]string{"X-Token": "tok"}
	victim := filepath.Join(dataDir(), "victim")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/repos/%2E%2E/victim?purge=1", "/api/repos/acme/%2E%2E?purge=1", "/api/repos/acme/nothere?purge=1"} {
		if w := do(t, h, "DELETE", path, "", tok); w.Code == 200 {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("a purge deleted outside the clones: %v", err)
	}

	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/web"}`, tok); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	if err := updateSettings(func(s *Settings) { s.TriggerRepos = map[string]string{"acme/web": "h", "acme/api": "h2"} }); err != nil {
		t.Fatal(err)
	}
	// a graph build in flight: 409, nothing removed
	graphRuns.Lock()
	graphRuns.m["acme/web"] = &GraphRun{}
	graphRuns.Unlock()
	w := do(t, h, "DELETE", "/api/repos/acme/web?purge=1", "", tok)
	graphRuns.Lock()
	delete(graphRuns.m, "acme/web")
	graphRuns.Unlock()
	if w.Code != 409 {
		t.Fatalf("purge during a graph build: %d %s", w.Code, w.Body)
	}
	if _, ok := repoConfig("acme", "web"); !ok {
		t.Fatal("a refused purge removed the repository")
	}

	rv := &Review{ID: "acme-web-1", Status: "done", PR: PRInfo{Owner: "acme", Repo: "web", Number: 1}}
	other := &Review{ID: "acme-api-1", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 1}}
	putReview(t, rv)
	putReview(t, other)
	if w := do(t, h, "DELETE", "/api/repos/Acme/Web?purge=1", "", tok); w.Code != 200 {
		t.Fatalf("purge: %d %s", w.Code, w.Body)
	}
	store.Lock()
	_, kept := store.m[rv.ID]
	_, otherKept := store.m[other.ID]
	store.Unlock()
	if kept || !otherKept {
		t.Fatalf("reviews in memory after the purge: acme/web %v, acme/api %v", kept, otherKept)
	}
	rv.save() // a pipeline finishing late writes nothing back
	if reviewStored(rv.ID) {
		t.Fatal("a purged review's row came back")
	}
	s := getSettings()
	if _, ok := s.TriggerRepos["acme/web"]; ok || s.TriggerRepos["acme/api"] == "" {
		t.Fatalf("trigger tokens after the purge: %v", s.TriggerRepos)
	}
}

// Security advisories are on or off per repository, from its settings form; a form without the switch leaves it.
func TestRepoAdvisoriesSwitch(t *testing.T) {
	h := authServer(t)
	stubRepoNames(t)
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "POST", "/api/repos", `{"repo":"acme/api"}`, tok)
	if !advisoriesOn("acme", "api") {
		t.Fatal("a new repository is checked by default")
	}
	if w := do(t, h, "PUT", "/api/repos/acme/api", `{"auto_review":true,"advisories_on":false}`, tok); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if advisoriesOn("acme", "api") {
		t.Fatal("switched off, still on")
	}
	do(t, h, "PUT", "/api/repos/acme/api", `{"auto_review":true}`, tok)
	if advisoriesOn("acme", "api") {
		t.Fatal("a form without the switch turned it back on")
	}
	do(t, h, "PUT", "/api/repos/acme/api", `{"auto_review":true,"advisories_on":true}`, tok)
	if !advisoriesOn("acme", "api") {
		t.Fatal("switched on, still off")
	}
}
