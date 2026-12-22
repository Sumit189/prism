package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// auditFor is the audit rows with this action, newest first.
func auditFor(t *testing.T, action string) []auditRow {
	t.Helper()
	rows, err := auditRows(0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []auditRow
	for _, r := range rows {
		if r.Action == action {
			out = append(out, r)
		}
	}
	return out
}

func TestAuditActionsAreRoutes(t *testing.T) {
	got := map[string]bool{}
	apiRoutes(func(p string, h handler) { got[p] = true })
	for p := range auditActions {
		if !got[p] {
			t.Errorf("audited route %q is not registered", p)
		}
	}
	// every route that can change something is audited with a named action, or exempt with a reason
	for p := range got {
		_, named := auditActions[p]
		_, exempt := auditExempt[p]
		if !strings.HasPrefix(p, "GET ") && !named && !exempt {
			t.Errorf("route %q is neither in auditActions nor in auditExempt", p)
		}
		if named && exempt {
			t.Errorf("route %q is both audited and exempt", p)
		}
	}
	for p := range auditExempt {
		if !got[p] {
			t.Errorf("exempt route %q is not registered", p)
		}
	}
	if a, ok := auditActionOf("DELETE /api/things/{id}/part"); !ok || a != "things.part.delete" {
		t.Errorf("a route nobody named: %q %v", a, ok)
	}
	if _, ok := auditActionOf("GET /api/things"); ok {
		t.Error("a GET audited")
	}
}

// A settings change, a repository added, members added and changed: one row each, with who, what and which fields,
// never a secret.
func TestAuditRows(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	old := ghRepoName
	ghRepoName = func(o, n string) (string, error) { return "Acme/API", nil }
	t.Cleanup(func() { ghRepoName = old })

	if w := do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"google-secret-value"},"base_url":"https://prism.example.com"}`, tok); w.Code != 200 {
		t.Fatalf("settings: %d %s", w.Code, w.Body)
	}
	rows := auditFor(t, "settings.update")
	if len(rows) != 1 || rows[0].Actor != "token link" {
		t.Fatalf("settings rows: %+v", rows)
	}
	var d struct {
		Changed []string `json:"changed"`
	}
	json.Unmarshal(rows[0].Detail, &d)
	if !strings.Contains(strings.Join(d.Changed, ","), "google.client_secret") || !strings.Contains(strings.Join(d.Changed, ","), "base_url") {
		t.Fatalf("changed fields: %v", d.Changed)
	}

	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/api"}`, tok); w.Code != 200 {
		t.Fatalf("add repo: %d %s", w.Code, w.Body)
	}
	if r := auditFor(t, "repo.add"); len(r) != 1 || r[0].Target != "Acme/API" {
		t.Fatalf("repo.add: %+v", r)
	}
	if w := do(t, h, "PUT", "/api/repos/Acme/API", `{"auto_review":false}`, tok); w.Code != 200 {
		t.Fatalf("repo settings: %d %s", w.Code, w.Body)
	}
	if r := auditFor(t, "repo.settings"); len(r) != 1 || r[0].Target != "Acme/API" {
		t.Fatalf("repo.settings: %+v", r)
	}

	if w := do(t, h, "POST", "/api/members", `{"emails":["ana@acme.com"],"role":"member"}`, tok); w.Code != 200 {
		t.Fatalf("add member: %d %s", w.Code, w.Body)
	}
	if r := auditFor(t, "member.add"); len(r) != 1 || r[0].Target != "ana@acme.com" || !strings.Contains(string(r[0].Detail), `"member"`) {
		t.Fatalf("member.add: %+v", r)
	}
	if w := do(t, h, "PUT", "/api/members/ana@acme.com", `{"role":"admin"}`, tok); w.Code != 200 {
		t.Fatalf("change role: %d %s", w.Code, w.Body)
	}
	r := auditFor(t, "member.change")
	if len(r) != 1 || r[0].Target != "ana@acme.com" || !strings.Contains(string(r[0].Detail), `"was": "member"`) || !strings.Contains(string(r[0].Detail), `"role": "admin"`) {
		t.Fatalf("member.change: %+v %s", r, r[0].Detail)
	}

	// a refused call is not audited
	do(t, h, "PUT", "/api/members/nobody@acme.com", `{"role":"admin"}`, tok)
	if r := auditFor(t, "member.change"); len(r) != 1 {
		t.Fatalf("a failed call must not be audited: %d rows", len(r))
	}

	// secrets set through the API never reach the log
	if w := do(t, h, "PUT", "/api/settings/provider-key", `{"provider":"openai","key":"sk-openai-key-value"}`, tok); w.Code != 200 {
		t.Fatalf("provider key: %d %s", w.Code, w.Body)
	}
	t.Cleanup(func() { setProviderKey(provOpenAI, "") })
	do(t, h, "PUT", "/api/integrations/slack", `{"bot_token":"xoxb-good-token-123","signing_secret":"0123456789abcdef0123"}`, tok)
	all, _ := auditRows(0, 500)
	for _, x := range all {
		line := x.Actor + x.Target + string(x.Detail)
		for _, s := range []string{"google-secret-value", "sk-openai-key-value", "xoxb-good-token-123", "0123456789abcdef0123", "enc:v"} {
			if strings.Contains(line, s) {
				t.Errorf("audit row %s holds a secret: %s", x.Action, line)
			}
		}
	}

	// the API: newest first, paged; CSV export
	w := do(t, h, "GET", "/api/audit?limit=2", "", tok)
	var page struct {
		Entries []auditRow `json:"entries"`
		More    bool       `json:"more"`
	}
	if json.Unmarshal(w.Body.Bytes(), &page); w.Code != 200 || len(page.Entries) != 2 || !page.More || page.Entries[0].ID < page.Entries[1].ID {
		t.Fatalf("GET /api/audit: %d %s", w.Code, w.Body)
	}
	w2 := do(t, h, "GET", "/api/audit?limit=2&before="+strconv.FormatInt(page.Entries[1].ID, 10), "", tok)
	var page2 struct {
		Entries []auditRow `json:"entries"`
	}
	if json.Unmarshal(w2.Body.Bytes(), &page2); len(page2.Entries) == 0 || page2.Entries[0].ID >= page.Entries[1].ID {
		t.Fatalf("next page: %s", w2.Body)
	}
	csvW := do(t, h, "GET", "/api/audit.csv", "", tok)
	if csvW.Code != 200 || !strings.HasPrefix(csvW.Body.String(), "time,actor,action,target,detail\n") || !strings.Contains(csvW.Body.String(), "member.change") ||
		!strings.Contains(csvW.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("CSV: %d %q", csvW.Code, csvW.Body.String())
	}
}

// Only admins read the log.
func TestAuditAdminOnly(t *testing.T) {
	authServer(t)
	got := map[string]handler{}
	auditRoutes(func(p string, h handler) { got[p] = h })
	for _, p := range []string{"GET /api/audit", "GET /api/audit.csv"} {
		_, path, _ := strings.Cut(p, " ")
		_, err := got[p](httptest.NewRecorder(), withWho(httptest.NewRequest("GET", path, nil), &who{Email: "member@acme.com"}))
		if ce, ok := err.(codeErr); !ok || ce.code != 403 {
			t.Errorf("%s: a member got %v", p, err)
		}
	}
}

// Google sign-ins are audited, those turned away too.
func TestAuditSignIns(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "ana@example.com", "example.com")
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":[]}}`, tok)
	if _, cookie := login(t, h); cookie != "" {
		t.Fatal("an uninvited address signed in")
	}
	if r := auditFor(t, "signin.failure"); len(r) != 1 || r[0].Target != "ana@example.com" {
		t.Fatalf("signin.failure: %+v", r)
	}
	do(t, h, "POST", "/api/members", `{"emails":["ana@example.com"]}`, tok)
	if _, cookie := login(t, h); cookie == "" {
		t.Fatal("an invited member could not sign in")
	}
	if r := auditFor(t, "signin.success"); len(r) != 1 || r[0].Actor != "ana@example.com" {
		t.Fatalf("signin.success: %+v", r)
	}
}

func TestSettingsChangesNamesOnly(t *testing.T) {
	var a, b Settings
	b.Slack.BotToken = "xoxb-secret"
	b.Repos = []RepoCfg{{Repo: "acme/api"}}
	b.MonthlyBudget = 5
	got := strings.Join(settingsChanges(a, b), ",")
	if got != "monthly_budget,repos,slack.bot_token" {
		t.Fatalf("changes: %s", got)
	}
	if settingsChanges(b, b) != nil {
		t.Fatal("no change, no names")
	}
}

// auditDetail is a row's detail.
func auditDetail(t *testing.T, r auditRow) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(r.Detail, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// changedOf is a row's detail.changed.
func changedOf(t *testing.T, r auditRow) []string {
	t.Helper()
	var d struct {
		Changed []string `json:"changed"`
	}
	json.Unmarshal(r.Detail, &d)
	return d.Changed
}

// adminRequest is a request from the token link, as the api wrapper passes it to a handler.
func adminRequest(method, path string) *http.Request {
	return withWho(httptest.NewRequest(method, path, nil), &who{Admin: true, ViaToken: true})
}

// A row names only the settings changes of its own request: a write from elsewhere while the request runs (a sign-in
// listing a new member, a background job) is not on it, and is on no row.
func TestAuditOnlyOwnChanges(t *testing.T) {
	authServer(t)
	wrote, done := make(chan struct{}), make(chan struct{})
	go func() {
		<-wrote
		noteSignIn("ana@acme.com") // another goroutine: lists a domain member
		close(done)
	}()
	if _, err := runAudited("PUT /api/settings", adminRequest("PUT", "/api/settings"), func(r *http.Request) (any, error) {
		if err := updateSettings(func(s *Settings) { s.BaseURL = "https://a.example.com" }); err != nil {
			return nil, err
		}
		close(wrote)
		<-done // still running while the other write happens
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if s := getSettings(); s.member("ana@acme.com") == nil {
		t.Fatal("the other write happened")
	}
	rows := auditFor(t, "settings.update")
	if len(rows) != 1 || !slices.Equal(changedOf(t, rows[0]), []string{"base_url"}) {
		t.Fatalf("the row names another writer's change: %s", rows[0].Detail)
	}
	all, _ := auditRows(0, 500)
	if len(all) != 1 {
		t.Fatalf("a write outside an audited call is on no row: %+v", all)
	}
}

// A call that changed the settings and then failed is audited, with the error; one that failed before changing
// anything is not.
func TestAuditPartialFailure(t *testing.T) {
	authServer(t)
	call := func(h func(*http.Request) (any, error)) {
		if _, err := runAudited("POST /api/repos", adminRequest("POST", "/api/repos"), h); err == nil {
			t.Fatal("the call was supposed to fail")
		}
	}
	call(func(*http.Request) (any, error) { return nil, codeErr{400, "not a repository"} })
	if r := auditFor(t, "repo.add"); len(r) != 0 {
		t.Fatalf("a call that changed nothing and failed is not audited: %+v", r)
	}
	call(func(*http.Request) (any, error) {
		if err := updateSettings(func(s *Settings) { s.Repos = append(s.Repos, RepoCfg{Repo: "acme/api"}) }); err != nil {
			return nil, err
		}
		return nil, errors.New("saving the repository's links: connection refused")
	})
	r := auditFor(t, "repo.add")
	if len(r) != 1 {
		t.Fatalf("a saved change followed by an error is audited: %+v", r)
	}
	if d := auditDetail(t, r[0]); !strings.Contains(d["error"].(string), "connection refused") || !slices.Equal(changedOf(t, r[0]), []string{"repos"}) {
		t.Fatalf("detail: %s", r[0].Detail)
	}
}

// The CSV export pages through the whole log: nothing is cut off.
func TestAuditCSVPages(t *testing.T) {
	h := authServer(t)
	was := auditCSVPage
	auditCSVPage = 2
	t.Cleanup(func() { auditCSVPage = was })
	for range 5 {
		audit("owner@prism.test", "test.row", "x", nil)
	}
	w := do(t, h, "GET", "/api/audit.csv", "", map[string]string{"X-Token": "tok"})
	recs, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
	if err != nil || w.Code != 200 {
		t.Fatalf("CSV: %d %v", w.Code, err)
	}
	n := 0
	for _, rec := range recs[1:] {
		if rec[2] == "test.row" {
			n++
		}
		if rec[2] == "export.incomplete" {
			t.Fatalf("incomplete: %v", rec)
		}
	}
	if n != 5 {
		t.Fatalf("CSV rows: %d of 5\n%s", n, w.Body)
	}
}

// Without a license everyone who is let in signs in (licensing never limits accounts); someone not invited is told
// they're not allowed.
func TestSignInWithoutLicense(t *testing.T) {
	h := authServer(t)
	if err := updateSettings(func(s *Settings) {
		s.Google.ClientID, s.Google.ClientSecret = "cid", "sec"
		s.Members = append(s.Members, Member{Email: "ana@example.com", Role: "member", Source: "invited"})
	}); err != nil {
		t.Fatal(err)
	}
	fakeGoogle(t, "ana@example.com", "example.com")
	if _, cookie := login(t, h); cookie == "" {
		t.Fatal("an invited member without a license didn't sign in")
	}
	fakeGoogle(t, "bob@example.com", "example.com")
	if cb, _ := login(t, h); !strings.Contains(cb.Header().Get("Location"), "login_error=domain") {
		t.Fatalf("someone not invited: %s", cb.Header().Get("Location"))
	}
	r := auditFor(t, "signin.failure")
	if len(r) != 1 || auditDetail(t, r[0])["reason"] != "not allowed" {
		t.Fatalf("signin.failure: %+v", r)
	}
}

// Failed sign-ins: an address Google didn't verify is never the actor or the target; the client's address is
// recorded; the same failure (address, reason, account) within a minute is one row with a count.
func TestSignInFailuresCoalesced(t *testing.T) {
	h := authServer(t)
	if err := updateSettings(func(s *Settings) { s.Google.ClientID, s.Google.ClientSecret = "cid", "sec" }); err != nil {
		t.Fatal(err)
	}
	fakeGoogleUser(t, "owner@prism.test", "", false) // claims to be the admin
	login(t, h)
	r := auditFor(t, "signin.failure")
	if len(r) != 1 {
		t.Fatalf("rows: %+v", r)
	}
	d := auditDetail(t, r[0])
	if r[0].Actor != "unknown" || r[0].Target != "" || d["claimed_email"] != "owner@prism.test" || d["reason"] != "unverified" || d["ip"] != "192.0.2.1" {
		t.Fatalf("an unverified address: %+v %s", r[0], r[0].Detail)
	}
	fakeGoogle(t, "eve@example.com", "")
	for range 3 {
		login(t, h)
	}
	n := dbQueries.Load()
	login(t, h) // a repeat within the minute raises the count in memory: no write to its row
	if d := dbQueries.Load() - n; d > 3 {
		t.Errorf("a repeated failure wrote to the database %d times", d)
	}
	flushSignInFailures() // what the window's end (or the cleanup job) writes
	r = auditFor(t, "signin.failure")
	// the same failure from one address in a minute is one row; another person's (or another reason) from the same
	// address (a proxy's) is its own row, never hidden in the first one's count
	if len(r) != 2 || r[0].Actor != "eve@example.com" || auditDetail(t, r[0])["count"] != float64(4) || auditDetail(t, r[1])["count"] != float64(1) {
		t.Fatalf("four of eve's failures in a minute are one row, the unverified claim another: %d rows %s", len(r), r[0].Detail)
	}
	signInFailures.Lock()
	k := signInFailureKey("192.0.2.1", "not allowed", "eve@example.com")
	signInFailures.by[k].since = signInFailures.by[k].since.Add(-signInFailureWindow) // a minute later
	signInFailures.Unlock()
	login(t, h)
	r = auditFor(t, "signin.failure")
	if len(r) != 3 || r[0].Actor != "eve@example.com" || auditDetail(t, r[0])["count"] != float64(1) {
		t.Fatalf("a minute later, a new row: %+v", r)
	}
	if err := updateSettings(func(s *Settings) {
		s.Members = append(s.Members, Member{Email: "eve@example.com", Role: "member", Source: "invited"})
	}); err != nil {
		t.Fatal(err)
	}
	login(t, h)
	if s := auditFor(t, "signin.success"); len(s) != 1 || auditDetail(t, s[0])["ip"] != "192.0.2.1" {
		t.Fatalf("signin.success: %+v", s)
	}
}

// Admin actions that start work or change state are audited, among them a code graph rebuild.
func TestAuditGraphRebuild(t *testing.T) {
	if a := auditActions["POST /api/repos/{owner}/{name}/graph/rebuild"]; a != "repo.graph_rebuild" {
		t.Fatalf("graph rebuild is audited as %q", a)
	}
}
