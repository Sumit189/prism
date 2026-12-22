package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// fakeGoogle answers the token and userinfo endpoints and checks the PKCE verifier against the challenge.
func fakeGoogle(t *testing.T, email, hd string) { t.Helper(); fakeGoogleUser(t, email, hd, true) }

// fakeGoogleUser is fakeGoogle for an address Google may not have verified.
func fakeGoogleUser(t *testing.T, email, hd string, verified bool) {
	t.Helper()
	var challenge string
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			r.ParseForm()
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if r.Form.Get("code") != "good" || r.Form.Get("client_secret") != "sec" || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
				w.WriteHeader(400)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"access_token": "at"})
		case "/userinfo":
			if r.Header.Get("Authorization") != "Bearer at" {
				w.WriteHeader(401)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"email": email, "email_verified": verified, "name": "Ana", "hd": hd, "picture": fakePicture})
		}
	}))
	t.Cleanup(g.Close)
	oldA, oldT, oldU := googleAuthURL, googleTokenURL, googleUserinfoURL
	googleAuthURL, googleTokenURL, googleUserinfoURL = g.URL+"/auth", g.URL+"/token", g.URL+"/userinfo"
	t.Cleanup(func() { googleAuthURL, googleTokenURL, googleUserinfoURL = oldA, oldT, oldU })
	setChallenge = func(c string) { challenge = c }
}

var setChallenge = func(string) {}

// fakePicture is the profile photo fakeGoogle's userinfo returns.
var fakePicture = "https://lh3.googleusercontent.com/a/ana-photo=s96-c"

// authServer is an installed prism: it has an admin account (testAdmin), so the token link is past onboarding.
func authServer(t *testing.T) http.Handler {
	t.Helper()
	h := newInstallServer(t)
	seedAdmin(t)
	return h
}

const testAdmin = "owner@prism.test"

// seedAdmin adds the admin account an installed prism has.
func seedAdmin(t *testing.T) {
	t.Helper()
	if err := updateSettings(func(s *Settings) {
		if s.member(testAdmin) == nil {
			s.Members = append(s.Members, Member{Email: testAdmin, Role: "admin", Source: "invited"})
		}
	}); err != nil {
		t.Fatal(err)
	}
}

// newInstallServer is a prism on an empty database: no admin account yet, so onboarding comes first.
func newInstallServer(t *testing.T) http.Handler {
	t.Helper()
	testHome(t)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	os.Unsetenv("CLAUDE_CODE_OAUTH_TOKEN")
	loadSettings()
	signInFailures.Lock()
	clear(signInFailures.by) // the rows they count were in another test's database
	signInFailures.Unlock()
	authLimit.Lock()
	clear(authLimit.m) // every test signs in from the same address
	authLimit.Unlock()
	return routes("tok")
}

func do(t *testing.T, h http.Handler, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func login(t *testing.T, h http.Handler) (*httptest.ResponseRecorder, string) {
	t.Helper()
	w := do(t, h, "GET", "/auth/google/login", "", nil)
	if w.Code != 302 {
		t.Fatalf("login: %d", w.Code)
	}
	u, _ := url.Parse(w.Header().Get("Location"))
	setChallenge(u.Query().Get("code_challenge"))
	state := u.Query().Get("state")
	if w := do(t, h, "GET", "/auth/google/callback?code=good&state="+url.QueryEscape(state), "", nil); !strings.Contains(w.Header().Get("Location"), "login_error=expired") {
		t.Fatal("a callback without this browser's state cookie must fail")
	}
	cb := do(t, h, "GET", "/auth/google/callback?code=good&state="+url.QueryEscape(state), "", map[string]string{"Cookie": oauthCookieOf(t, w)})
	for _, c := range cb.Result().Cookies() {
		if c.Name == oauthCookie && (c.MaxAge >= 0 || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode) {
			t.Fatal("the callback must delete prism_oauth with the flags it was set with (HttpOnly, SameSite=Lax)")
		}
		if c.Name == sessionCookie && c.Value != "" {
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Fatal("session cookie must be HttpOnly and SameSite=Lax")
			}
			return cb, c.Name + "=" + c.Value
		}
	}
	return cb, ""
}

// oauthCookieOf is the prism_oauth cookie a login response set, as a Cookie header.
func oauthCookieOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == oauthCookie && c.Value != "" {
			if !c.HttpOnly || c.Path != "/auth/google/" {
				t.Fatal("the OAuth cookie must be HttpOnly and scoped to /auth/google/")
			}
			return c.Name + "=" + c.Value
		}
	}
	t.Fatal("login set no OAuth cookie")
	return ""
}

func TestSettingsNeverReturnSecrets(t *testing.T) {
	h := authServer(t)
	if w := do(t, h, "GET", "/api/settings", "", nil); w.Code != 403 {
		t.Fatalf("no token: %d", w.Code)
	}
	tok := map[string]string{"X-Token": "tok"}
	w := do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["Example.com, other.org"]},"admins":["Boss@Example.com"]}`, tok)
	if w.Code != 200 || strings.Contains(w.Body.String(), "sec\"") {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	w = do(t, h, "PUT", "/api/settings/claude-token", `{"token":"sk-ant-oat01-abcdefghijklmnopqrstuvwxyz"}`, tok)
	if w.Code != 200 || strings.Contains(w.Body.String(), "sk-ant") || os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") == "" {
		t.Fatalf("claude token: %d %s", w.Code, w.Body)
	}
	if w = do(t, h, "PUT", "/api/settings/claude-token", `{"token":"sk-ant-api03-abcdefghijklmnopqrstuvwxyz"}`, tok); w.Code != 400 || !strings.Contains(w.Body.String(), "ANTHROPIC_API_KEY") {
		t.Fatalf("an API key pasted as the subscription token: %d %s", w.Code, w.Body)
	}
	var v settingsView
	json.Unmarshal(do(t, h, "GET", "/api/settings", "", tok).Body.Bytes(), &v)
	if !v.Google.ClientSecretSet || v.Claude.Source != "settings" || strings.Join(v.Google.Domains, ",") != "example.com,other.org" || v.Admins[0] != "boss@example.com" {
		t.Fatalf("view: %+v", v)
	}
	// an empty secret keeps the saved one; removing the Claude token unsets it
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"","domains":["example.com"]}}`, tok)
	if getSettings().Google.ClientSecret != "sec" {
		t.Fatal("empty client_secret must keep the saved secret")
	}
	do(t, h, "PUT", "/api/settings/claude-token", `{"token":""}`, tok)
	if os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") != "" || claudeSource() != "cli" {
		t.Fatal("removing the token must unset it")
	}
	if w := do(t, h, "PUT", "/api/settings", `{"base_url":"javascript:alert(1)"}`, tok); w.Code != 400 {
		t.Fatalf("bad base url accepted: %d", w.Code)
	}
}

func TestGoogleSignIn(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "ana@example.com", "example.com")
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]},"admins":["boss@example.com"]}`, tok)

	if w := do(t, h, "GET", "/api/reviews", "", nil); w.Code != 401 || !strings.Contains(w.Body.String(), `"login":true`) {
		t.Fatalf("signed out: %d %s", w.Code, w.Body)
	}
	_, cookie := login(t, h)
	if cookie == "" {
		t.Fatal("no session cookie")
	}
	c := map[string]string{"Cookie": cookie}
	if w := do(t, h, "GET", "/api/reviews", "", c); w.Code != 200 {
		t.Fatalf("member read: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/settings", "", c); w.Code != 403 {
		t.Fatalf("member must not read settings: %d", w.Code)
	}
	if w := do(t, h, "PUT", "/api/learnings/o/r", `{"local":"x"}`, c); w.Code != 401 {
		t.Fatalf("cookie write without X-Prism must fail: %d", w.Code)
	}
	if b, _ := os.ReadFile(filepath.Join(dataDir(), "sessions.json")); strings.Contains(string(b), strings.TrimPrefix(cookie, sessionCookie+"=")) {
		t.Fatal("sessions.json must not hold the cookie value")
	}

	do(t, h, "PUT", "/api/settings", `{"admins":["ana@example.com"]}`, tok)
	if w := do(t, h, "GET", "/api/settings", "", c); w.Code != 200 {
		t.Fatalf("admin read: %d", w.Code)
	}
	// narrowing the domains ends existing sessions from other domains
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"","domains":["other.org"]}}`, tok)
	if w := do(t, h, "GET", "/api/reviews", "", c); w.Code != 401 {
		t.Fatalf("session from a removed domain still works: %d", w.Code)
	}
	w := do(t, h, "POST", "/auth/logout", "", map[string]string{"Cookie": cookie, "X-Prism": "1"})
	if w.Code != 200 {
		t.Fatalf("logout: %d", w.Code)
	}
	if cs := w.Result().Cookies(); len(cs) != 1 || cs[0].Name != sessionCookie || cs[0].MaxAge >= 0 || !cs[0].HttpOnly || cs[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("logout must delete the session cookie with its flags: %+v", cs)
	}
}

func TestGoogleSignInRejects(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "eve@gmail.com", "")
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]}}`, map[string]string{"X-Token": "tok"})
	w, cookie := login(t, h)
	if cookie != "" || !strings.Contains(w.Header().Get("Location"), "login_error=domain") {
		t.Fatalf("outside domain signed in: %s", w.Header().Get("Location"))
	}
	if w := do(t, h, "GET", "/auth/google/callback?code=good&state=forged", "", nil); !strings.Contains(w.Header().Get("Location"), "login_error=expired") {
		t.Fatalf("forged state: %s", w.Header().Get("Location"))
	}
}

func TestMembersOnboarding(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "zoe@gmail.com", "")
	tok := map[string]string{"X-Token": "tok"}
	// no domains and no members: nobody signs in (an empty list is not "any Google account")
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":[]}}`, tok)
	if _, cookie := login(t, h); cookie != "" {
		t.Fatal("an uninvited account signed in with no domains set")
	}
	if w := do(t, h, "POST", "/api/members", `{"emails":["Zoe@gmail.com, bad"],"role":"member"}`, tok); w.Code != 400 {
		t.Fatalf("bad email accepted: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/members", `{"emails":["Zoe@gmail.com"],"role":"member"}`, tok); w.Code != 200 || !strings.Contains(w.Body.String(), `"zoe@gmail.com"`) {
		t.Fatalf("invite: %d %s", w.Code, w.Body)
	}
	_, cookie := login(t, h)
	if cookie == "" {
		t.Fatal("invited member could not sign in")
	}
	c := map[string]string{"Cookie": cookie, "X-Prism": "1"}
	if w := do(t, h, "GET", "/api/members", "", c); w.Code != 403 {
		t.Fatalf("a member must not manage members: %d", w.Code)
	}
	if st := getSettings(); st.member("zoe@gmail.com") == nil || st.member("zoe@gmail.com").LastSignIn == "" {
		t.Fatalf("last sign-in not recorded: %+v", st.Members)
	}
	// blocking ends the session at once
	if w := do(t, h, "PUT", "/api/members/zoe@gmail.com", `{"role":"blocked"}`, tok); w.Code != 200 {
		t.Fatalf("block: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/reviews", "", c); w.Code != 401 {
		t.Fatalf("blocked member still in: %d", w.Code)
	}
	if _, cookie := login(t, h); cookie != "" {
		t.Fatal("blocked member signed in again")
	}
	if w := do(t, h, "DELETE", "/api/members/zoe@gmail.com", "", tok); w.Code != 200 || strings.Contains(w.Body.String(), "zoe@") {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
}

func TestLegacyAdminsMigrate(t *testing.T) {
	testHome(t)
	dbExec(`INSERT INTO config (key, value) VALUES ('settings', '{"admins":["Old@Example.com"]}')`)
	loadSettings()
	if !isAdmin("old@example.com") || len(getSettings().Admins) != 0 {
		t.Fatalf("legacy admins not migrated: %+v", getSettings())
	}
}

// Moving between pages doesn't re-read the summary of the reviews: route() reuses it while it is fresh, and the
// actions that change it (start, delete) mark it stale. No page loads the whole list: GET /api/reviews is only read
// a page at a time (with limit). The UI has no test runner, so this reads app.js.
func TestUIReusesReviewList(t *testing.T) {
	b, err := os.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	i := strings.Index(js, "\nfunction route() {")
	if i < 0 {
		t.Fatal("route() not found")
	}
	body := js[i : i+strings.Index(js[i:], "\n}\n")]
	if !strings.Contains(body, "Date.now() - SUM_AT > SUM_TTL) refreshSummary()") || strings.Contains(strings.ReplaceAll(body, "SUM_TTL) refreshSummary()", ""), "refreshSummary()") {
		t.Errorf("route() re-reads the summary on every navigation:\n%s", body)
	}
	for _, want := range []string{"method: 'DELETE' }); summaryStale();", "await startReviewReq(u, dep, confirming);\n      summaryStale();"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if strings.Contains(js, "api('/api/reviews')") || strings.Contains(js, "api(`/api/reviews`)") {
		t.Error("app.js reads the whole review list")
	}
}

// Avatars load only from GitHub's and Google's image hosts: a lookalike domain gets the placeholder. And the
// workspace-wide stats come from one /api/stats call, not a capped per-repository fan-out. This reads app.js.
func TestUIAvatarHostsAndAllStats(t *testing.T) {
	b, err := os.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	i := strings.Index(js, "\nconst avatar = ")
	if i < 0 {
		t.Fatal("avatar() not found")
	}
	line := js[i+1 : i+1+strings.Index(js[i+1:], "\n")]
	from, to := strings.Index(line, "(/"), strings.Index(line, "/.test(")
	if from < 0 || to < from {
		t.Fatalf("avatar() regex not found: %s", line)
	}
	re := regexp.MustCompile(line[from+2 : to])
	for url, want := range map[string]bool{
		"https://avatars.githubusercontent.com/u/1?v=4":    true,
		"https://githubusercontent.com/u/1":                true,
		"https://evilgithubusercontent.com/u/1":            false,
		"https://avatars.githubusercontent.com.evil.io/u/": false,
		"http://avatars.githubusercontent.com/u/1":         false,
	} {
		if re.MatchString(url) != want {
			t.Errorf("avatar host check on %s = %v, want %v", url, !want, want)
		}
	}
	if strings.Contains(js, "slice(0, 10).map(statsFor)") || strings.Contains(js, "slice(0, 10).forEach((k) => statsFor") || !strings.Contains(js, "api('/api/stats')") {
		t.Error("app.js should read every repository's stats from one /api/stats call")
	}
}

// Every /api route with its role. A route not in this table fails the test, so adding one means saying who may
// call it; every admin route answers 403 to a signed-in member before doing anything.
func TestAPIRouteRoles(t *testing.T) {
	admin := []string{
		"GET /api/settings", "PUT /api/settings", "PUT /api/setup", "GET /api/members", "POST /api/members",
		"PUT /api/members/{email}", "DELETE /api/members/{email}", "PUT /api/settings/claude-token", "PUT /api/settings/provider-key", "GET /api/setup/github",
		"POST /api/repos", "PUT /api/repos/{owner}/{name}", "GET /api/repos/{owner}/{name}/default-branch", "DELETE /api/repos/{owner}/{name}", "POST /api/repos/{owner}/{name}/index",
		"POST /api/learnings/{owner}/{repo}/chat/{id}", "POST /api/learnings/{owner}/{repo}/import", "PUT /api/learnings/{owner}/{repo}",
		"POST /api/learnings/{owner}/{repo}/asks/{id}", "POST /api/learned/{owner}/{repo}/{number}/undo", "POST /api/learnings/{owner}/{repo}/restore",
		"POST /api/learnings/{owner}/{repo}/chat/{id}/undo", "PUT /api/learnings/team/auto",
		"POST /api/map/chat", "POST /api/map/chat/{id}/apply", "POST /api/map/chat/{id}/dismiss", "POST /api/repos/{owner}/{name}/chat/{id}/rule", "POST /api/repos/{owner}/{name}/chat/{id}/rule/ignore",
		"GET /api/integrations", "POST /api/integrations/{kind}", "DELETE /api/integrations/{kind}", "GET /api/database",
		"PUT /api/integrations/slack", "DELETE /api/integrations/slack", "GET /api/integrations/slack", "GET /api/integrations/slack/channels",
		"PUT /api/integrations/slack/channel", "POST /api/integrations/slack/test",
		// the GitHub App: the convert step also needs the session that started it (TestGitHubAppStateCSRF)
		"GET /api/github-app", "POST /api/github-app/manifest", "POST /api/github-app/convert", "POST /api/github-app/refresh",
		"POST /api/github-app/webhook", "DELETE /api/github-app",
		"PUT /api/integrations/dream", "POST /api/dream/{owner}/{repo}", "POST /api/dream/{owner}/{repo}/apply",
		"POST /api/dream/{owner}/{repo}/discard", "POST /api/dream/{owner}/{repo}/restore", "POST /api/dream/{owner}/{repo}/catalog/{id}/remove",
		"GET /api/dream/settings", "PUT /api/dream/settings", "POST /api/dream/run", "POST /api/learnings/team/restore",
		"POST /api/setup/account", "POST /api/setup/database", // the token link only
		"GET /api/setup/claude", "GET /api/setup/model", "POST /api/setup/model", "GET /api/setup/github/repos",
		"POST /api/repos/{owner}/{name}/graph/rebuild", "POST /api/edges/{id}/accept", "POST /api/edges/{id}/dismiss", "POST /api/edges/{id}/restore",
		"POST /api/repos/{owner}/{name}/advisories/scan", "PUT /api/repos/{owner}/{name}/advisories/settings", "GET /api/advisories/settings", "PUT /api/advisories/settings",
		"PUT /api/schedules/{id}", "POST /api/schedules/{id}/run", "GET /api/schedules/{id}/preview",
		"GET /api/problems", "POST /api/problems/{id}/retry", "POST /api/problems/{id}/dismiss", "POST /api/problems/pauses/{scope}/clear",
		"POST /api/problems/{id}/remove", "POST /api/problems/{id}/keep",
		"GET /api/license",
		"GET /api/audit", "GET /api/audit.csv",
	}
	member := []string{ // any signed-in user (or the token link)
		"GET /api/me", "GET /api/usage", "GET /api/stats", "POST /api/preview", "GET /api/repos", "GET /api/repos/{owner}/{name}/index",
		"GET /api/map", "GET /api/map/chat", "GET /api/learnings", "GET /api/learnings/{owner}/{repo}",
		"GET /api/learnings/{owner}/{repo}/versions", "GET /api/learnings/team/versions", "GET /api/learnings/team/auto", "GET /api/learnings/{owner}/{repo}/chat", "POST /api/learnings/{owner}/{repo}/chat",
		"GET /api/dream/{owner}/{repo}", "GET /api/dream/{owner}/{repo}/catalog", "GET /api/learnings/{owner}/{repo}/asks", "GET /api/reviews/{id}/learned", "GET /api/learned/{owner}/{repo}/{number}", "POST /api/reviews", "GET /api/reviews", "GET /api/summary", "GET /api/reviews/{id}", "GET /api/reviews/{id}/events",
		"POST /api/reviews/{id}/stop", "POST /api/reviews/{id}/resume", "DELETE /api/reviews/{id}", "POST /api/reviews/{id}/submit",
		"POST /api/reviews/{id}/learn", "POST /api/reviews/{id}/more", "POST /api/reviews/{id}/watch", "POST /api/reviews/{id}/explain",
		"POST /api/reviews/{id}/same/{sid}",
		"POST /api/reviews/{id}/summary",  // Post summary, after a person deleted it (hook_prism_own.go)
		"POST /api/reviews/{id}/diagrams", // Post diagrams, the explainer's (hook_prism_own.go)
		"GET /api/reviews/{id}/chat", "POST /api/reviews/{id}/chat", "POST /api/reviews/{id}/chat/{msg}/apply", "POST /api/reviews/{id}/chat/{msg}/dismiss", "GET /api/repos/{owner}/{name}/chat", "POST /api/repos/{owner}/{name}/chat",
		"GET /api/repos/{owner}/{name}/graph", "GET /api/repos/{owner}/{name}/graph/ifaces", "GET /api/repos/{owner}/{name}/graph/symbols",
		"GET /api/repos/{owner}/{name}/graph/callers", "GET /api/graph/consumers", "GET /api/edges", "GET /api/edges/{id}", "GET /api/edges/{id}/explain", "GET /api/repos/{owner}/{name}/follows",
		"GET /api/repos/{owner}/{name}/advisories", "GET /api/advisories", "GET /api/schedules", "GET /api/schedules/{id}/runs",
		"GET /api/attention", "POST /api/attention/read",
	}
	got := map[string]handler{}
	apiRoutes(func(p string, h handler) {
		if _, dup := got[p]; dup {
			t.Errorf("registered twice: %s", p)
		}
		got[p] = h
	})
	want := map[string]bool{}
	for _, p := range admin {
		want[p] = true
	}
	for _, p := range member {
		want[p] = false
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("route %q is not in the table: add it to admin or member", p)
		}
	}
	for p, isAdmin := range want {
		h, ok := got[p]
		if !ok {
			t.Errorf("route %q is in the table but not registered", p)
			continue
		}
		if !isAdmin {
			continue
		}
		method, path, _ := strings.Cut(p, " ")
		r := withWho(httptest.NewRequest(method, path, strings.NewReader("{}")), &who{Email: "member@acme.com"})
		_, err := h(httptest.NewRecorder(), r)
		var ce codeErr
		if !errors.As(err, &ce) || ce.code != 403 {
			t.Errorf("%s: a member got %v, want 403", p, err)
		}
	}
}

// A personal Google account (no hd claim) that uses a company address is not a domain member; an invited one is.
func TestGoogleSignInNeedsWorkspaceForDomain(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "support@example.com", "")
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]}}`, tok)
	if w, cookie := login(t, h); cookie != "" || !strings.Contains(w.Header().Get("Location"), "login_error=domain") {
		t.Fatalf("a domain address without a Workspace (hd) signed in: %s", w.Header().Get("Location"))
	}
	if st := getSettings(); st.member("support@example.com") != nil {
		t.Fatal("a rejected sign-in must not be listed as a member")
	}
	fakeGoogle(t, "support@example.com", "other.org")
	if _, cookie := login(t, h); cookie != "" {
		t.Fatal("a domain address from another Workspace signed in")
	}
	do(t, h, "POST", "/api/members", `{"emails":["support@example.com"],"role":"member"}`, tok)
	fakeGoogle(t, "support@example.com", "")
	if _, cookie := login(t, h); cookie == "" {
		t.Fatal("an invited member without a Workspace could not sign in")
	}
}

// A domain member an admin promotes, unblocks or invites again no longer depends on the domain list, but still signs
// in with a Workspace account: a personal Google account with the company address stays out.
func TestPromotedDomainMemberNeedsWorkspace(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]}}`, tok)
	for _, grant := range []func(){
		func() { do(t, h, "PUT", "/api/members/bob@example.com", `{"role":"admin"}`, tok) },
		func() { do(t, h, "POST", "/api/members", `{"emails":["bob@example.com"],"role":"member"}`, tok) },
		func() {
			do(t, h, "PUT", "/api/members/bob@example.com", `{"role":"blocked"}`, tok)
			do(t, h, "PUT", "/api/members/bob@example.com", `{"role":"member"}`, tok)
		},
	} {
		do(t, h, "DELETE", "/api/members/bob@example.com", "", tok)
		fakeGoogle(t, "bob@example.com", "example.com")
		if _, cookie := login(t, h); cookie == "" {
			t.Fatal("a domain member could not sign in")
		}
		grant()
		st := getSettings()
		if m := st.member("bob@example.com"); m == nil || m.Source != "invited" || !m.Workspace {
			t.Fatalf("member after the grant: %+v", m)
		}
		fakeGoogle(t, "bob@example.com", "")
		if w, cookie := login(t, h); cookie != "" || !strings.Contains(w.Header().Get("Location"), "login_error=domain") {
			t.Fatalf("a personal account signed in as a promoted domain member: %s", w.Header().Get("Location"))
		}
		// still independent of the domain list
		updateSettings(func(s *Settings) { s.Google.Domains = nil })
		fakeGoogle(t, "bob@example.com", "example.com")
		if _, cookie := login(t, h); cookie == "" {
			t.Fatal("a promoted domain member lost access with the domain")
		}
		updateSettings(func(s *Settings) { s.Google.Domains = []string{"example.com"} })
	}
}

// Sign-ins in progress live in the browser's cookie, not in server memory: many logins leave nothing behind, any one
// of them still completes, and a cookie for another state (or with no verifier) is refused.
func TestGoogleLoginKeepsNoServerState(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "ana@example.com", "example.com")
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]}}`, map[string]string{"X-Token": "tok"})
	first := do(t, h, "GET", "/auth/google/login", "", nil)
	u, _ := url.Parse(first.Header().Get("Location"))
	state := u.Query().Get("state")
	// /auth/google/login and callbacks without this browser's state cost nothing, so they are never refused: a stranger
	// behind the same proxy address can't use them to lock everyone else out
	for range 200 {
		if w := do(t, h, "GET", "/auth/google/login", "", nil); w.Code == http.StatusTooManyRequests {
			t.Fatal("a login was rate limited: it calls nothing")
		}
		if w := do(t, h, "GET", "/auth/google/callback?code=x&state=forged", "", nil); w.Code == http.StatusTooManyRequests {
			t.Fatal("a callback without this browser's state was rate limited before its state was checked")
		}
	}
	other := do(t, h, "GET", "/auth/google/login", "", nil)
	for _, bad := range []string{oauthCookieOf(t, other), oauthCookie + "=" + state, oauthCookie + "=" + state + "."} {
		if w := do(t, h, "GET", "/auth/google/callback?code=good&state="+url.QueryEscape(state), "", map[string]string{"Cookie": bad}); !strings.Contains(w.Header().Get("Location"), "login_error=expired") {
			t.Fatalf("callback with cookie %q: %s", bad, w.Header().Get("Location"))
		}
	}
	setChallenge(u.Query().Get("code_challenge"))
	cb := do(t, h, "GET", "/auth/google/callback?code=good&state="+url.QueryEscape(state), "", map[string]string{"Cookie": oauthCookieOf(t, first)})
	signedIn := false
	for _, c := range cb.Result().Cookies() {
		signedIn = signedIn || (c.Name == sessionCookie && c.Value != "")
	}
	if !signedIn {
		t.Fatalf("the first of many logins did not complete: %s", cb.Header().Get("Location"))
	}
	// callbacks that would go on to Google are limited per address (authLimit)
	limited := 0
	for range authBurst + 20 {
		setChallenge(u.Query().Get("code_challenge"))
		if w := do(t, h, "GET", "/auth/google/callback?code=good&state="+url.QueryEscape(state), "", map[string]string{"Cookie": oauthCookieOf(t, first)}); w.Code == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited < 15 {
		t.Fatalf("%d callbacks at once from one address: %d refused", authBurst+20, limited)
	}
}

// Behind a trusted reverse proxy the sign-in limit and the audit log use the visitor's address from X-Forwarded-For;
// from anyone else the header is ignored.
func TestClientIPTrustedProxies(t *testing.T) {
	req := func(peer string, xff ...string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = peer + ":1234"
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return r
	}
	t.Setenv("PRISM_TRUSTED_PROXIES", "")
	if got := clientIP(req("10.0.0.5", "203.0.113.9")); got != "10.0.0.5" {
		t.Fatalf("no trusted proxies: %s", got)
	}
	t.Setenv("PRISM_TRUSTED_PROXIES", "10.0.0.0/8, 192.0.2.7,not-a-cidr")
	for _, c := range []struct {
		peer string
		xff  []string
		want string
	}{
		{"10.0.0.5", []string{"203.0.113.9"}, "203.0.113.9"},
		{"10.0.0.5", []string{"6.6.6.6, 203.0.113.9, 10.1.2.3"}, "203.0.113.9"}, // a forged left part is skipped
		{"10.0.0.5", []string{"6.6.6.6", "203.0.113.9, 192.0.2.7"}, "203.0.113.9"},
		{"10.0.0.5", []string{"10.9.9.9"}, "10.9.9.9"},        // all trusted: the left-most
		{"10.0.0.5", nil, "10.0.0.5"},                         // no header
		{"198.51.100.4", []string{"1.2.3.4"}, "198.51.100.4"}, // an untrusted peer can't choose its address
	} {
		if got := clientIP(req(c.peer, c.xff...)); got != c.want {
			t.Errorf("peer %s, X-Forwarded-For %q: %s, want %s", c.peer, c.xff, got, c.want)
		}
	}
}

// The deploy guide has its agent read the startup log through sed, which must hide the whole admin token whatever
// characters randomString gave it (the link is an admin's credential until the next restart).
func TestDeployGuideRedactsToken(t *testing.T) {
	if _, err := exec.LookPath("sed"); err != nil {
		t.Skip("no sed")
	}
	doc, err := os.ReadFile("deploy/production.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(doc), "sed 's/t=") {
		t.Error("the guide still has a redaction that doesn't take sed -E")
	}
	exprs := regexp.MustCompile(`sed -E '([^']+)'`).FindAllStringSubmatch(string(doc), -1)
	if len(exprs) < 3 {
		t.Fatalf("redactions in the guide: %d", len(exprs))
	}
	var lines []string
	for range 50 {
		tok := randomString(16)
		lines = append(lines, "prism v1 running at http://127.0.0.1:4517/?t="+tok, "  review at http://127.0.0.1:4517/?t="+tok+"#/reviews/abc")
	}
	for _, e := range exprs {
		cmd := exec.Command("sed", "-E", e[1])
		cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("sed -E %q: %v", e[1], err)
		}
		got := strings.Split(strings.TrimSpace(string(out)), "\n")
		for i, l := range lines {
			tok := strings.TrimPrefix(regexp.MustCompile(`t=[A-Za-z0-9_-]+`).FindString(l), "t=")
			if strings.Contains(got[i], tok) || !strings.Contains(got[i], "?t=REDACTED") {
				t.Errorf("sed -E %q left the token in %q", e[1], got[i])
			}
		}
	}
}

// Stored settings that can't be decoded stop prism at startup: running on an empty copy, the next settings change
// would store it over the real ones.
func TestLoadSettingsRefusesUndecodable(t *testing.T) {
	testHome(t)
	if err := loadSettings(); err != nil || len(getSettings().Members) != 0 {
		t.Fatalf("first run: %v", err)
	}
	updateSettings(func(s *Settings) { s.Members = []Member{{Email: "a@example.com"}} })
	dbExec(`UPDATE config SET value = '"not settings"' WHERE key = 'settings'`)
	if err := loadSettings(); err == nil || len(getSettings().Members) != 1 {
		t.Fatalf("undecodable settings loaded: %v %+v", err, getSettings())
	}
}

// The UI's sign-in screen (app.js showLogin) comes up when the server turns a caller away: a 401 or 403 whose body
// carries a boolean "login" (is Google sign-in on). A stale or missing token gets one with and without a database;
// an admin-only refusal carries none, so it never signs anyone out.
func TestTurnedAwaySaysWhetherGoogleIsOn(t *testing.T) {
	h := authServer(t)
	for _, hdr := range []map[string]string{nil, {"X-Token": "from-an-earlier-start"}} {
		w := do(t, h, "GET", "/api/me", "", hdr)
		if m := jsonOf(t, w); w.Code != 403 || m["login"] != false {
			t.Fatalf("Google off, token %q: %d %v", hdr["X-Token"], w.Code, m)
		}
	}
	fakeGoogle(t, "ana@example.com", "example.com")
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]}}`, map[string]string{"X-Token": "tok"})
	w := do(t, h, "GET", "/api/me", "", map[string]string{"X-Token": "from-an-earlier-start"})
	if m := jsonOf(t, w); w.Code != 401 || m["login"] != true {
		t.Fatalf("Google on, stale token: %d %v", w.Code, m)
	}
	_, cookie := login(t, h)
	w = do(t, h, "GET", "/api/settings", "", map[string]string{"Cookie": cookie})
	if _, has := jsonOf(t, w)["login"]; w.Code != 403 || has {
		t.Fatalf("a member's admin-only refusal must not look like a sign-out: %d %s", w.Code, w.Body)
	}

	withoutDatabase(t)
	w = do(t, newApp("tok"), "GET", "/api/me", "", map[string]string{"X-Token": "from-an-earlier-start"})
	if m := jsonOf(t, w); w.Code != 403 || m["login"] != false {
		t.Fatalf("no database, stale token: %d %v", w.Code, m)
	}
}

// The token link is kept for the browser (every tab, until prism restarts), not one tab; a rejected one is
// forgotten and the sign-in screen takes the page. The UI has no test runner, so this reads app.js.
func TestUIKeepsTheTokenLinkAcrossTabs(t *testing.T) {
	b, err := os.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{
		"const STORE = (() => { try { return localStorage; }",
		"const getToken = () => STORE?.getItem(TOKEN_KEY)",
		"if (authFailed(res, data)) { if (sent) dropToken(sent); showLogin(",
		"const sent = getToken();\n    const res = await fetch(path, { ...opts, headers: { 'X-Token': sent,", // read per call: another tab may have stored a newer one
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if strings.Contains(js, "sessionStorage.setItem('prism:t'") || strings.Contains(js, "sessionStorage.getItem('prism:t')") {
		t.Error("app.js keeps the token link per tab")
	}
	i := strings.Index(js, "\nfunction route() {\n")
	if i < 0 || !strings.HasPrefix(js[i+len("\nfunction route() {\n"):], "  if (SIGNIN) return;") {
		t.Error("route() must not load pages behind the sign-in screen")
	}
}

// The account created at first run gets its Google photo the first time it signs in with Google, and the token link
// shows it too; a photo that isn't Google's is never kept.
func TestOwnerGooglePicture(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "ana@example.com", "example.com")
	tok := map[string]string{"X-Token": "tok"}
	if err := updateSettings(func(s *Settings) { s.Owner = Owner{Email: "Ana@example.com", Name: "Ana"} }); err != nil {
		t.Fatal(err)
	}
	me := func() map[string]any {
		t.Helper()
		w := do(t, h, "GET", "/api/me", "", tok)
		var m map[string]any
		json.Unmarshal(w.Body.Bytes(), &m)
		u, _ := m["user"].(map[string]any)
		return u
	}
	if u := me(); u == nil || u["picture"] != "" {
		t.Fatalf("no photo before signing in with Google: %v", u)
	}
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]},"admins":["ana@example.com"]}`, tok)
	if _, cookie := login(t, h); cookie == "" {
		t.Fatal("no session cookie")
	}
	if got := getSettings().Owner.Picture; got != fakePicture {
		t.Fatalf("owner photo not remembered: %q", got)
	}
	if u := me(); u["picture"] != fakePicture || u["name"] != "Ana" {
		t.Fatalf("token link must show the owner's photo: %v", u)
	}

	// someone else's sign-in never changes the owner's photo, and a photo that isn't Google's is refused
	rememberOwnerPicture("eve@example.com", "https://lh3.googleusercontent.com/a/eve")
	rememberOwnerPicture("ana@example.com", "https://evil.example/ana.png")
	rememberOwnerPicture("ana@example.com", "javascript:alert(1)")
	if got := getSettings().Owner.Picture; got != fakePicture {
		t.Fatalf("owner photo changed by a bad update: %q", got)
	}
	for _, bad := range []string{"", "http://lh3.googleusercontent.com/a", "https://lh3.googleusercontent.com.evil.example/a", `https://lh3.googleusercontent.com/a"onerror=x`} {
		if googlePicture(bad) != "" {
			t.Fatalf("accepted %q", bad)
		}
	}
}

// Every response carries the browser protections; the CSP allows index.html's inline script by its hash and nothing
// else inline, and the page can't be framed.
func TestSecurityHeaders(t *testing.T) {
	h := authServer(t)
	b, err := fs.ReadFile(uiFiles(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	m := inlineScript.FindSubmatch(b)
	if m == nil {
		t.Fatal("index.html has no inline script to hash")
	}
	sum := sha256.Sum256(m[1])
	hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	check := func(name string, w *httptest.ResponseRecorder) {
		t.Helper()
		hd := w.Header()
		csp := hd.Get("Content-Security-Policy")
		if hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") != "same-origin" || hd.Get("X-Frame-Options") != "DENY" ||
			!strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "script-src 'self' "+hash+";") || strings.Contains(csp, "'unsafe-eval'") ||
			strings.Contains(csp, "script-src 'self' 'unsafe-inline'") || !strings.Contains(csp, "https://*.githubusercontent.com") {
			t.Errorf("%s: headers %v", name, hd)
		}
	}
	check("index", do(t, h, "GET", "/", "", nil))
	check("api", do(t, h, "GET", "/api/me", "", map[string]string{"X-Token": "tok"}))
	check("no database", func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		newApp("tok").bare.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		return w
	}())
}

// Changes made through the token link are recorded as the account created at first run, or "token link": never
// "you", which another admin reading History would take for themselves.
func TestRequesterNamesTheTokenLink(t *testing.T) {
	testHome(t)
	req := func(w *who) string { return requester(withWho(httptest.NewRequest("GET", "/", nil), w)) }
	if got := req(&who{Admin: true, ViaToken: true}); got != "token link" {
		t.Fatalf("token link without an owner: %q", got)
	}
	if err := updateSettings(func(s *Settings) { s.Owner.Email = "owner@acme.com" }); err != nil {
		t.Fatal(err)
	}
	if got := req(&who{Admin: true, ViaToken: true}); got != "owner@acme.com" {
		t.Fatalf("token link with an owner: %q", got)
	}
	// with Google sign-in on, the link may be someone else's (the startup log): History says what the audit log says
	if err := updateSettings(func(s *Settings) { s.Google.ClientID, s.Google.ClientSecret = "cid", "sec" }); err != nil {
		t.Fatal(err)
	}
	if got := req(&who{Admin: true, ViaToken: true}); got != "token link" {
		t.Fatalf("token link with Google sign-in on: %q", got)
	}
	if got := req(&who{Email: "bo@acme.com"}); got != "bo@acme.com" {
		t.Fatalf("a session: %q", got)
	}
}

// With Google sign-in off, a callback with a state and cookie of the caller's own choosing never reaches Google (it
// used to go on to the token endpoint and an audit write).
func TestCallbackRefusedWithoutSSO(t *testing.T) {
	h := authServer(t)
	w := do(t, h, "GET", "/auth/google/callback?state=a&code=x", "", map[string]string{"Cookie": oauthCookie + "=a.b"})
	if w.Code != 404 || len(auditFor(t, "signin.failure")) != 0 {
		t.Fatalf("callback with sign-in off: %d %s", w.Code, w.Header().Get("Location"))
	}
}

// A database that can't read the session is not "signed out": 503 without `login`, so the page keeps its state and
// tries again instead of showing the sign-in screen to everyone at once.
func TestSessionReadFailureIsNotSignedOut(t *testing.T) {
	h := authServer(t)
	if err := updateSettings(func(s *Settings) {
		s.Google.ClientID, s.Google.ClientSecret = "cid", "sec"
		s.Members = append(s.Members, Member{Email: "ana@example.com", Role: "member", Source: "invited"})
	}); err != nil {
		t.Fatal(err)
	}
	fakeGoogle(t, "ana@example.com", "example.com")
	_, cookie := login(t, h)
	if cookie == "" {
		t.Fatal("no session")
	}
	good := pool()
	down, _ := pgxpool.New(context.Background(), testDB)
	down.Close()
	dbPool.Store(down)
	w := do(t, h, "GET", "/api/me", "", map[string]string{"Cookie": cookie})
	dbPool.Store(good)
	if w.Code != 503 || strings.Contains(w.Body.String(), `"login"`) {
		t.Fatalf("session read failed: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/me", "", map[string]string{"Cookie": cookie}); w.Code != 200 {
		t.Fatalf("back again: %d %s", w.Code, w.Body)
	}
}
