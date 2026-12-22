package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGitHubApp is GitHub's side of the manifest flow and of an app's API.
type fakeGitHubApp struct {
	mu        sync.Mutex
	key       *rsa.PrivateKey
	pem       string
	mints     map[int64]int     // installation id -> tokens minted
	auth      map[string]string // path -> the Authorization header it last got
	codes     map[string]bool   // conversion codes still good
	perms     map[string]string // what GET /app says
	installs  string            // GET /app/installations
	hookPatch map[string]any
	exp       time.Duration  // how long minted tokens live
	gone      map[int64]bool // installations removed: minting a token for one is a 404
	hookFail  bool           // PATCH app/hook/config fails
}

var testAppKey struct {
	once sync.Once
	key  *rsa.PrivateKey
}

func newFakeGitHubApp(t *testing.T) *fakeGitHubApp {
	testAppKey.once.Do(func() { testAppKey.key, _ = rsa.GenerateKey(rand.Reader, 2048) })
	f := &fakeGitHubApp{key: testAppKey.key, mints: map[int64]int{}, auth: map[string]string{}, codes: map[string]bool{"good-code": true}, exp: time.Hour,
		perms:    map[string]string{"metadata": "read", "contents": "read", "pull_requests": "write", "issues": "write", "statuses": "write"},
		installs: `[{"id":11,"account":{"login":"acme","type":"Organization"},"repository_selection":"selected","permissions":{"metadata":"read"}},{"id":22,"account":{"login":"other","type":"User"},"repository_selection":"all"}]`}
	f.pem = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(f.key)}))
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	resetAppCaches()
	// the real App: installation tokens minted from the fake, not the suite's stand-in
	oldC, oldT := githubConnected, appTokenFor
	githubConnected, appTokenFor = appConnected, installTokenFor
	t.Cleanup(func() { ghAPIBase = old; srv.Close(); resetAppCaches(); githubConnected, appTokenFor = oldC, oldT })
	return f
}

func resetAppCaches() {
	instTokens.Lock()
	instTokens.m = map[string]instToken{}
	instTokens.Unlock()
	repoInstalls.Lock()
	repoInstalls.m = map[string]repoInstall{}
	repoInstalls.Unlock()
	lastInstallRefresh.Lock()
	lastInstallRefresh.at = time.Time{}
	lastInstallRefresh.Unlock()
	appStates.Lock()
	appStates.m = map[string]appStart{}
	appStates.Unlock()
	etags.reset()
}

func (f *fakeGitHubApp) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/")
	f.auth[p] = r.Header.Get("Authorization")
	jwtOK := func() bool { return f.checkJWT(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) == nil }
	switch {
	case r.Method == "POST" && strings.HasPrefix(p, "app-manifests/"):
		code := strings.TrimSuffix(strings.TrimPrefix(p, "app-manifests/"), "/conversions")
		if !f.codes[code] || r.Header.Get("Authorization") != "" {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		delete(f.codes, code)
		json.NewEncoder(w).Encode(map[string]any{"id": 4242, "slug": "prism-acme", "name": "prism-acme", "client_id": "Iv1.abc123", "client_secret": "client-secret-xyz",
			"webhook_secret": "app-hook-secret-123", "pem": f.pem, "html_url": "https://github.com/apps/prism-acme", "owner": map[string]any{"login": "acme", "type": "Organization"},
			"permissions": f.perms, "events": appEvents})
	case p == "users/prism-acme[bot]":
		json.NewEncoder(w).Encode(map[string]any{"login": "prism-acme[bot]", "id": 777, "avatar_url": "https://avatars.githubusercontent.com/in/4242?v=4", "type": "Bot"})
	case p == "app" && jwtOK():
		json.NewEncoder(w).Encode(map[string]any{"slug": "prism-acme", "name": "prism-acme", "html_url": "https://github.com/apps/prism-acme", "owner": map[string]any{"login": "acme", "type": "Organization"}, "permissions": f.perms, "events": appEvents})
	case p == "app/installations" && jwtOK():
		fmt.Fprint(w, f.installs)
	case p == "app/hook/deliveries" && jwtOK():
		fmt.Fprint(w, `[{"delivered_at":"2026-12-12T10:00:00Z","status_code":200,"event":"ping"}]`)
	case p == "app/hook/config" && r.Method == "PATCH" && jwtOK():
		if f.hookFail {
			w.WriteHeader(500)
			fmt.Fprint(w, `{"message":"boom"}`)
			return
		}
		json.NewDecoder(r.Body).Decode(&f.hookPatch)
		fmt.Fprint(w, `{}`)
	case strings.HasPrefix(p, "app/installations/") && strings.HasSuffix(p, "/access_tokens") && jwtOK():
		var id int64
		fmt.Sscanf(p, "app/installations/%d/access_tokens", &id)
		if f.gone[id] {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		f.mints[id]++
		json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs_inst%d_%d", id, f.mints[id]), "expires_at": appNow().Add(f.exp).UTC().Format(time.RFC3339)})
	case strings.HasPrefix(p, "repos/") && strings.HasSuffix(p, "/installation") && jwtOK():
		if strings.HasPrefix(p, "repos/third/") {
			fmt.Fprint(w, `{"id":33}`)
			return
		}
		w.WriteHeader(404)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	case p == "installation/repositories":
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_inst11_") {
			fmt.Fprint(w, `{"total_count":2,"repositories":[{"full_name":"acme/api","private":true,"pushed_at":"2026-12-01T00:00:00Z"},{"full_name":"acme/web","pushed_at":"2026-12-02T00:00:00Z"}]}`)
		} else {
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"other/tool","pushed_at":"2026-11-01T00:00:00Z"}]}`)
		}
	case strings.HasPrefix(p, "repos/"):
		fmt.Fprint(w, `[]`)
	default:
		w.WriteHeader(401)
		fmt.Fprintf(w, `{"message":"unexpected %s %s"}`, r.Method, p)
	}
}

// checkJWT verifies an app JWT as GitHub does: RS256 with the app's public key, iss, and a lifetime of at most 10
// minutes that covers now.
func (f *fakeGitHubApp) checkJWT(tok string) error {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return fmt.Errorf("not a JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return err
	}
	h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, h[:], sig); err != nil {
		return err
	}
	var hdr struct{ Alg, Typ string }
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	json.Unmarshal(hb, &hdr)
	var c struct {
		Iat, Exp int64
		Iss      string
	}
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	json.Unmarshal(cb, &c)
	now := appNow().Unix()
	switch {
	case hdr.Alg != "RS256":
		return fmt.Errorf("alg %s", hdr.Alg)
	case c.Iss != "Iv1.abc123":
		return fmt.Errorf("iss %s", c.Iss)
	case c.Iat > now || c.Exp <= now || c.Exp-c.Iat > 600:
		return fmt.Errorf("lifetime iat=%d exp=%d now=%d", c.Iat, c.Exp, now)
	}
	return nil
}

// appEnv is an installed prism that went through the manifest flow and the install: two installations.
func appEnv(t *testing.T) (http.Handler, *fakeGitHubApp) {
	t.Helper()
	h := authServer(t)
	f := newFakeGitHubApp(t)
	tok := map[string]string{"X-Token": "tok"}
	w := do(t, h, "POST", "/api/github-app/manifest", `{"org":"acme"}`, tok)
	var m struct{ Action, Manifest, State, Name string }
	if json.Unmarshal(w.Body.Bytes(), &m); w.Code != 200 || m.State == "" || !strings.HasPrefix(m.Action, "https://github.com/organizations/acme/settings/apps/new?state=") || m.Name != "prism-acme" {
		t.Fatalf("manifest: %d %s", w.Code, w.Body)
	}
	w = do(t, h, "POST", "/api/github-app/convert", fmt.Sprintf(`{"code":"good-code","state":%q}`, m.State), tok)
	if w.Code != 200 {
		t.Fatalf("convert: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/github-app/refresh", "", tok); w.Code != 200 {
		t.Fatalf("refresh: %d %s", w.Code, w.Body)
	}
	if !githubConnected() {
		t.Fatal("not connected after creating and installing the app")
	}
	return h, f
}

func TestGitHubAppManifest(t *testing.T) {
	for _, c := range []struct{ public, push, statuses bool }{{false, false, false}, {true, false, false}, {true, true, false}, {true, false, true}} {
		base := "http://127.0.0.1:4517"
		if c.public {
			base = "https://prism.example.com"
		}
		m := appManifest("prism-acme", base, c.public, c.push, c.statuses)
		b, _ := json.Marshal(m)
		var back struct {
			Name   string            `json:"name"`
			URL    string            `json:"url"`
			Public bool              `json:"public"`
			Perms  map[string]string `json:"default_permissions"`
			Events []string          `json:"default_events"`
			Hook   struct {
				URL    string `json:"url"`
				Active bool   `json:"active"`
			} `json:"hook_attributes"`
			Redirect string `json:"redirect_url"`
			Setup    string `json:"setup_url"`
		}
		json.Unmarshal(b, &back)
		for k := range back.Perms {
			if !slices.Contains([]string{"metadata", "contents", "pull_requests", "issues", "statuses"}, k) {
				t.Errorf("asks for %s", k)
			}
		}
		for _, bad := range []string{"administration", "workflows", "members", "organization_administration", "organization_hooks", "repository_hooks"} {
			if strings.Contains(string(b), `"`+bad+`"`) {
				t.Errorf("manifest mentions %s", bad)
			}
		}
		if want := map[bool]string{true: "write", false: "read"}[c.push]; back.Perms["contents"] != want || back.Perms["metadata"] != "read" || back.Perms["pull_requests"] != "write" || back.Perms["issues"] != "write" {
			t.Errorf("push=%v perms %v", c.push, back.Perms)
		}
		// commit statuses only when asked for: the "prism" status is optional
		if st, has := back.Perms["statuses"]; has != c.statuses || (has && st != "write") {
			t.Errorf("statuses=%v perms %v", c.statuses, back.Perms)
		}
		if back.Public || back.Hook.Active != c.public || back.Hook.URL != base+"/hooks/github" || back.Redirect != base+"/setup/github-app/callback" || back.Setup != base+"/setup/github-app/installed" {
			t.Errorf("public=%v: %s", c.public, b)
		}
		if (back.URL == base) != c.public {
			t.Errorf("homepage %s for public=%v", back.URL, c.public)
		}
		for _, e := range []string{"pull_request", "pull_request_review", "pull_request_review_comment", "issue_comment", "push"} {
			if !slices.Contains(back.Events, e) {
				t.Errorf("events lack %s", e)
			}
		}
	}
	if appNewURL("", "s1") != "https://github.com/settings/apps/new?state=s1" || appNewURL("acme", "s 2") != "https://github.com/organizations/acme/settings/apps/new?state=s+2" {
		t.Error("form URLs")
	}
}

func TestGitHubAppStateCSRF(t *testing.T) {
	h := authServer(t)
	newFakeGitHubApp(t)
	tok := map[string]string{"X-Token": "tok"}
	start := func() string {
		var m struct{ State string }
		json.Unmarshal(do(t, h, "POST", "/api/github-app/manifest", `{}`, tok).Body.Bytes(), &m)
		return m.State
	}
	conv := func(state string, hdr map[string]string) int {
		return do(t, h, "POST", "/api/github-app/convert", fmt.Sprintf(`{"code":"good-code","state":%q}`, state), hdr).Code
	}
	if c := conv("made-up-state", tok); c != 400 {
		t.Errorf("unknown state: %d", c)
	}
	// another session: the same request as a Google session of another admin
	st := start()
	r := httptest.NewRequest("POST", "/", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "someone-elses-session"})
	if _, err := takeAppState(withWho(r, &who{Admin: true, Email: "b@x"}), st); err == nil || !strings.Contains(err.Error(), "another session") {
		t.Errorf("another session's state taken: %v", err)
	}
	if c := conv(st, tok); c != 400 { // and it is gone now: single use
		t.Errorf("state reused after a refusal: %d", c)
	}
	// expired
	st = start()
	old := appNow
	appNow = func() time.Time { return time.Now().Add(31 * time.Minute) }
	c := conv(st, tok)
	appNow = old
	if c != 400 {
		t.Errorf("expired state: %d", c)
	}
	// good, then reused
	st = start()
	if c := conv(st, tok); c != 200 {
		t.Fatalf("good state: %d", c)
	}
	if c := conv(st, tok); c != 400 {
		t.Errorf("state reused: %d", c)
	}
	// a member can't start or finish it
	if w := do(t, h, "GET", "/setup/github-app/callback?code=abc123&state=st_1", "", nil); w.Code != 302 || w.Header().Get("Location") != "/#/settings?sec=github&ghapp_code=abc123&ghapp_state=st_1" {
		t.Errorf("callback: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := do(t, h, "GET", "/setup/github-app/callback?code=a%22b&state=x", "", nil); !strings.Contains(w.Header().Get("Location"), "ghapp_error") {
		t.Errorf("odd code passed on: %s", w.Header().Get("Location"))
	}
}

func TestGitHubAppConversionKeepsSecrets(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	h, f := appEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	a := getSettings().GitHubApp
	if a.ID != 4242 || a.Slug != "prism-acme" || a.ClientID != "Iv1.abc123" || a.PEM != f.pem || a.WebhookSecret != "app-hook-secret-123" || a.ClientSecret != "client-secret-xyz" || a.BotUserID != 777 {
		t.Fatalf("app kept: %+v", a)
	}
	if len(a.Installations) != 2 || a.Installations[0].Repos != 2 {
		t.Fatalf("installations: %+v", a.Installations)
	}
	for _, path := range []string{"/api/settings", "/api/github-app", "/api/me", "/api/setup/github", "/api/integrations"} {
		b := do(t, h, "GET", path, "", tok).Body.String()
		for _, secret := range []string{"PRIVATE KEY", "client-secret-xyz", "app-hook-secret-123", "ghs_inst"} {
			if strings.Contains(b, secret) {
				t.Errorf("%s shows %q", path, secret)
			}
		}
	}
	for _, secret := range []string{"PRIVATE KEY", "client-secret-xyz", "app-hook-secret-123", "ghs_inst"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log shows %q", secret)
		}
	}
	me := do(t, h, "GET", "/api/me", "", tok).Body.String()
	if !strings.Contains(me, `"login":"prism-acme[bot]"`) || !strings.Contains(me, `"github_ok":true`) || !strings.Contains(me, `"github_source":"app"`) || !strings.Contains(me, `"call_word":"@prism-acme"`) {
		t.Errorf("/api/me: %s", me)
	}
	v := do(t, h, "GET", "/api/github-app", "", tok).Body.String()
	if !strings.Contains(v, `"posts_as":"prism-acme[bot]"`) || !strings.Contains(v, `"repos":3`) || !strings.Contains(v, `"install_url":"https://github.com/apps/prism-acme/installations/new"`) {
		t.Errorf("view: %s", v)
	}
	// the code works once
	if w := do(t, h, "POST", "/api/github-app/manifest", `{}`, tok); w.Code == 200 {
		var m struct{ State string }
		json.Unmarshal(w.Body.Bytes(), &m)
		if w := do(t, h, "POST", "/api/github-app/convert", fmt.Sprintf(`{"code":"good-code","state":%q}`, m.State), tok); w.Code != 400 {
			t.Errorf("a used code: %d", w.Code)
		}
	}
}

func TestGitHubAppJWT(t *testing.T) {
	authServer(t)
	f := newFakeGitHubApp(t)
	if err := updateSettings(func(s *Settings) { s.GitHubApp = GitHubAppCfg{ID: 4242, ClientID: "Iv1.abc123", PEM: f.pem} }); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	old := appNow
	appNow = func() time.Time { return now }
	defer func() { appNow = old }()
	j, err := appJWT(getSettings().GitHubApp)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.checkJWT(j); err != nil {
		t.Fatalf("GitHub would refuse the JWT: %v", err)
	}
	var c map[string]any
	b, _ := base64.RawURLEncoding.DecodeString(strings.Split(j, ".")[1])
	json.Unmarshal(b, &c)
	if c["iat"].(float64) != float64(now.Unix()-60) || c["exp"].(float64) != float64(now.Unix()+540) || c["iss"] != "Iv1.abc123" {
		t.Errorf("claims %v", c)
	}
	if _, err := appJWT(GitHubAppCfg{PEM: "not a key"}); err == nil {
		t.Error("a bad key signed")
	}
}

// The App uninstalled and installed again has a new installation id: a token refused for the old one reads the
// installations again and is minted for the new one, without waiting for a restart.
func TestGitHubAppReinstalledRecovers(t *testing.T) {
	_, f := appEnv(t)
	resetAppCaches()
	if tok, err := installTokenFor("acme", "api"); err != nil || !strings.HasPrefix(tok, "ghs_inst11_") {
		t.Fatalf("first: %s %v", tok, err)
	}
	f.mu.Lock()
	f.gone = map[int64]bool{11: true}
	f.installs = `[{"id":55,"account":{"login":"acme","type":"Organization"},"repository_selection":"all"}]`
	f.mu.Unlock()
	instTokens.Lock()
	instTokens.m = map[string]instToken{} // the old token expired
	instTokens.Unlock()
	if tok, err := installTokenFor("acme", "api"); err != nil || !strings.HasPrefix(tok, "ghs_inst55_") {
		t.Fatalf("after reinstalling: %s %v", tok, err)
	}
}

func TestGitHubAppInstallationTokens(t *testing.T) {
	h, f := appEnv(t)
	_ = h
	t.Setenv("GH_TOKEN", "ghp_ambient_should_never_be_used")
	t.Setenv("GITHUB_TOKEN", "ghp_ambient_should_never_be_used")
	resetAppCaches()
	f.mu.Lock()
	f.mints, f.auth = map[int64]int{}, map[string]string{}
	f.mu.Unlock()
	base := time.Now()
	clock := base
	old := appNow
	appNow = func() time.Time { return clock }
	defer func() { appNow = old }()

	gh := newGH()
	if !gh.app || gh.token != "" {
		t.Fatalf("client: %+v", gh)
	}
	var out any
	if err := gh.do("GET", "repos/acme/api/pulls", nil, &out); err != nil {
		t.Fatal(err)
	}
	if err := gh.do("GET", "repos/other/tool/pulls", nil, &out); err != nil {
		t.Fatal(err)
	}
	if err := gh.do("GET", "repos/ACME/web/pulls", nil, &out); err != nil { // the owner in another case: the same installation
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.auth["repos/acme/api/pulls"] != "Bearer ghs_inst11_1" || f.auth["repos/other/tool/pulls"] != "Bearer ghs_inst22_1" || f.auth["repos/ACME/web/pulls"] != "Bearer ghs_inst11_1" {
		t.Errorf("tokens by owner: %v", f.auth)
	}
	if f.mints[11] != 1 || f.mints[22] != 1 {
		t.Errorf("minted %v: the token is cached", f.mints)
	}
	f.mu.Unlock()
	// a GraphQL query names its owner in $owner
	gh.graphql(`query{x}`, map[string]any{"owner": "other", "name": "tool"}, nil)
	f.mu.Lock()
	if f.auth["graphql"] != "Bearer ghs_inst22_1" {
		t.Errorf("graphql token %s", f.auth["graphql"])
	}
	f.mu.Unlock()
	// 56 minutes on: within 5 minutes of expiry, a new token
	clock = base.Add(56 * time.Minute)
	gh.do("GET", "repos/acme/api/pulls", nil, &out)
	f.mu.Lock()
	if f.mints[11] != 2 || f.auth["repos/acme/api/pulls"] != "Bearer ghs_inst11_2" {
		t.Errorf("not refreshed before expiry: %v %s", f.mints, f.auth["repos/acme/api/pulls"])
	}
	f.mu.Unlock()
	// a repository on an account the list doesn't know: GET /repos/{o}/{r}/installation
	if id, err := installationFor("third", "lib"); err != nil || id != 33 {
		t.Errorf("third/lib: %d %v", id, err)
	}
	if _, err := installationFor("nobody", "x"); err == nil || !strings.Contains(err.Error(), "installations/new") {
		t.Errorf("not installed: %v", err)
	}
	for p, a := range f.auth {
		if strings.Contains(a, "ambient") {
			t.Errorf("%s got the ambient token", p)
		}
	}
}

func TestGitHubAppGitAuth(t *testing.T) {
	appEnv(t)
	cmd := gitCmd(t.TempDir(), "ls-remote", "https://github.com/acme/api.git")
	env := strings.Join(cmd.Env, "\n")
	if strings.Contains(strings.Join(cmd.Args, " "), "ghs_") {
		t.Fatal("a token in git's arguments")
	}
	hdr := func(tok string) string {
		return "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
	}
	for _, want := range []string{"=http.https://github.com/acme.extraheader", "=http.https://github.com/other.extraheader", "=" + hdr("ghs_inst11_1"), "=" + hdr("ghs_inst22_1"), "GIT_CONFIG_GLOBAL=" + os.DevNull} {
		if !strings.Contains(env, want) {
			t.Errorf("git's environment lacks %q:\n%s", want, env)
		}
	}
	if strings.Contains(env, "http.https://github.com/.extraheader") {
		t.Error("one token for every repository")
	}
	// git itself picks the installation's token by the URL's account
	dir := t.TempDir()
	if _, err := git(dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	out, _ := git(dir, "config", "--get-urlmatch", "http.extraheader", "https://github.com/other/tool.git")
	if strings.TrimSpace(out) != hdr("ghs_inst22_1") {
		t.Errorf("git picks %q for other/tool", out)
	}
	cfg, _ := os.ReadFile(dir + "/.git/config")
	if strings.Contains(string(cfg), "extraheader") {
		t.Error("the token reached .git/config")
	}
}

func TestGitHubAppOwnComments(t *testing.T) {
	appEnv(t)
	me := prismLogin()
	if me != "prism-acme[bot]" || !botAccount(me) {
		t.Fatalf("me %q bot %v", me, botAccount(me))
	}
	for _, c := range []struct {
		login string
		want  bool
	}{{"prism-acme[bot]", true}, {"prism-acme", true}, {"PRISM-ACME[bot]", true}, {"alice", false}, {"prism-acme-bot", false}, {"dependabot[bot]", false}} {
		if got := isPrismComment(kindIssueComment, 0, c.login, "no marker here", me); got != c.want {
			t.Errorf("%s: %v", c.login, got)
		}
	}
	// "@prism-acme review" calls prism; the [bot] form is how GitHub names it, not how people write it
	if m := reviewCommand("@prism-acme review quick"); m == nil || m[1] != "quick" {
		t.Errorf("mention of the app: %v", m)
	}
	// a slug equal to its owner's login: the bare name could be the person, so only the [bot] form is prism
	if err := updateSettings(func(s *Settings) { s.GitHubApp.Slug, s.GitHubApp.Owner = "acme", "acme" }); err != nil {
		t.Fatal(err)
	}
	if sameLogin("acme", "acme[bot]") || !sameLogin("acme[bot]", "acme[bot]") {
		t.Error("slug equal to the owner")
	}
}

func TestGitHubAppWebhookSecret(t *testing.T) {
	h, _ := appEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "POST", "/api/repos", `{"repo":"acme/api"}`, tok)
	body := `{"zen":"hi","hook":{"type":"App"}}`
	if c, b := ghEvent(t, h, "app-hook-secret-123", "ping", body); c != 200 {
		t.Fatalf("app ping: %d %s", c, b)
	}
	if c, _ := ghEvent(t, h, "wrong-secret", "ping", body); c != 401 {
		t.Fatalf("wrong secret: %d", c)
	}
}

func TestGitHubAppRepos(t *testing.T) {
	h, f := appEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	w := do(t, h, "GET", "/api/setup/github/repos", "", tok)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "acme/api") || !strings.Contains(w.Body.String(), "other/tool") {
		t.Fatalf("repos from installations: %d %s", w.Code, w.Body)
	}
	// the permissions someone widened on GitHub show as warnings
	f.mu.Lock()
	f.perms["administration"], f.perms["contents"] = "write", "write"
	f.mu.Unlock()
	w = do(t, h, "POST", "/api/github-app/refresh", "", tok)
	if !strings.Contains(w.Body.String(), "administration: write (prism doesn't need it)") || !strings.Contains(w.Body.String(), "contents: write (prism asks for read)") {
		t.Errorf("widened permissions not flagged: %s", w.Body)
	}
	// turning the app's webhook on needs a public URL; then it sets the URL and a new secret through the JWT
	if w := do(t, h, "POST", "/api/github-app/webhook", "", tok); w.Code != 400 {
		t.Errorf("webhook without a public URL: %d", w.Code)
	}
	updateSettings(func(s *Settings) { s.BaseURL = "https://prism.example.com" })
	w = do(t, h, "POST", "/api/github-app/webhook", "", tok)
	f.mu.Lock()
	patch := f.hookPatch
	f.mu.Unlock()
	if w.Code != 200 || patch["url"] != "https://prism.example.com/hooks/github" || patch["secret"] != getSettings().GitHubApp.WebhookSecret || strings.Contains(w.Body.String(), getSettings().GitHubApp.WebhookSecret) {
		t.Errorf("webhook on: %d %v", w.Code, patch)
	}
	// GitHub refusing the new secret: the saved one stays the one GitHub signs with
	kept := getSettings().GitHubApp.WebhookSecret
	f.mu.Lock()
	f.hookFail = true
	f.mu.Unlock()
	if w := do(t, h, "POST", "/api/github-app/webhook", "", tok); w.Code != 502 || getSettings().GitHubApp.WebhookSecret != kept {
		t.Errorf("a refused webhook update changed the saved secret: %d", w.Code)
	}
	// forgetting the app: GitHub is not connected, and nothing calls prism
	if w := do(t, h, "DELETE", "/api/github-app", "", tok); w.Code != 200 || getSettings().GitHubApp.ID != 0 || githubConnected() || callWord() != "" {
		t.Errorf("forget: %d", w.Code)
	}
	if _, err := newGH().tokenFor("repos/acme/api/pulls", nil); !isNoGitHub(err) {
		t.Errorf("a token without the app: %v", err)
	}
}

// The "prism" commit status is optional: the creation form's tick puts it in the manifest, an App without it shows
// no Commit statuses and no warning, an App that has it isn't "wider than needed", and Check again picks up a
// permission the owner added on GitHub later.
func TestGitHubAppStatusesOptional(t *testing.T) {
	h := authServer(t)
	f := newFakeGitHubApp(t)
	tok := map[string]string{"X-Token": "tok"}
	manifest := func(body string) map[string]string {
		var m struct{ Manifest string }
		json.Unmarshal(do(t, h, "POST", "/api/github-app/manifest", body, tok).Body.Bytes(), &m)
		var back struct {
			Perms map[string]string `json:"default_permissions"`
		}
		json.Unmarshal([]byte(m.Manifest), &back)
		return back.Perms
	}
	if p := manifest(`{"org":"acme"}`); p["statuses"] != "" || p["pull_requests"] != "write" {
		t.Errorf("default: %v", p)
	}
	if p := manifest(`{"org":"acme","statuses":true}`); p["statuses"] != "write" {
		t.Errorf("ticked: %v", p)
	}
	// created without it
	f.mu.Lock()
	delete(f.perms, "statuses")
	f.mu.Unlock()
	var m struct{ State string }
	json.Unmarshal(do(t, h, "POST", "/api/github-app/manifest", `{"org":"acme"}`, tok).Body.Bytes(), &m)
	if w := do(t, h, "POST", "/api/github-app/convert", fmt.Sprintf(`{"code":"good-code","state":%q}`, m.State), tok); w.Code != 200 {
		t.Fatalf("convert: %d %s", w.Code, w.Body)
	}
	view := func() appView {
		var v appView
		json.Unmarshal(do(t, h, "GET", "/api/github-app", "", tok).Body.Bytes(), &v)
		return v
	}
	if v := view(); v.Statuses || v.Wanted["statuses"] != "" || len(v.Missing) != 0 || len(v.Wider) != 0 || getSettings().GitHubApp.Statuses {
		t.Errorf("without statuses: %+v", v)
	}
	// the owner adds it on GitHub, then Check again
	f.mu.Lock()
	f.perms["statuses"] = "write"
	f.mu.Unlock()
	if w := do(t, h, "POST", "/api/github-app/refresh", "", tok); w.Code != 200 {
		t.Fatalf("refresh: %d %s", w.Code, w.Body)
	}
	if v := view(); !v.Statuses || v.Wanted["statuses"] != "write" || len(v.Wider) != 0 || !appHasStatuses(getSettings().GitHubApp) {
		t.Errorf("after adding statuses: %+v", v)
	}
	if wider, missing := appPermNotes(map[string]string{"metadata": "read", "contents": "read", "pull_requests": "write", "issues": "write", "statuses": "write"}, false); len(wider) != 0 || len(missing) != 0 {
		t.Errorf("statuses counted as excess: %v %v", wider, missing)
	}
}

// GitHub refuses an app name an account or app already has, after the admin fills in its form. prism checks first:
// a name it picked itself is swapped for a free one, a name the admin typed comes back with a free suggestion.
func TestAppNameTaken(t *testing.T) {
	h := authServer(t)
	newFakeGitHubApp(t)
	taken := map[string]bool{"prism-acme": true, "prism-team": true}
	old := appNameTaken
	appNameTaken = func(name string) string {
		if taken[appSlug(name)] {
			return "the account @" + appSlug(name) + " has that name"
		}
		return ""
	}
	t.Cleanup(func() { appNameTaken = old })
	tok := map[string]string{"X-Token": "tok"}
	var m struct {
		Name, Suggestion, Error string
		NameTaken               bool `json:"name_taken"`
	}
	// picked by prism: prism-acme is taken, so the next free one is used
	w := do(t, h, "POST", "/api/github-app/manifest", `{"org":"acme"}`, tok)
	if json.Unmarshal(w.Body.Bytes(), &m); w.Code != 200 || m.Name != "prism-review-acme" {
		t.Fatalf("picked: %d %s", w.Code, w.Body)
	}
	// typed by the admin: refused with a reason and a free suggestion
	m = struct {
		Name, Suggestion, Error string
		NameTaken               bool `json:"name_taken"`
	}{}
	w = do(t, h, "POST", "/api/github-app/manifest", `{"name":"prism-team"}`, tok)
	if json.Unmarshal(w.Body.Bytes(), &m); w.Code != 409 || !m.NameTaken || m.Suggestion == "" || taken[appSlug(m.Suggestion)] || !strings.Contains(m.Error, "@prism-team") {
		t.Fatalf("typed: %d %s", w.Code, w.Body)
	}
	if got := appSlug("Prism Review.Acme"); got != "prism-review-acme" {
		t.Fatalf("slug: %q", got)
	}
}

// An organization may name its app after itself: prism-review's app called prism-review is not a clash.
func TestAppNamedAfterItsOrg(t *testing.T) {
	h := authServer(t)
	newFakeGitHubApp(t)
	old := appNameTaken
	appNameTaken = func(name string) string { return "the organization @" + appSlug(name) + " has that name" }
	t.Cleanup(func() { appNameTaken = old })
	w := do(t, h, "POST", "/api/github-app/manifest", `{"org":"prism-review","name":"prism-review"}`, map[string]string{"X-Token": "tok"})
	var m struct{ Name string }
	if json.Unmarshal(w.Body.Bytes(), &m); w.Code != 200 || m.Name != "prism-review" {
		t.Fatalf("own name: %d %s", w.Code, w.Body)
	}
}

// While GitHub fails, /api/me's read of prism's account is kept for a while: the pages polling it don't each make a
// new GitHub request; once GitHub answers again the answer is read anew.
func TestCachedSelfKeepsFailures(t *testing.T) {
	testHome(t)
	var mu sync.Mutex
	calls, fail := 0, true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if fail {
			w.WriteHeader(502)
			fmt.Fprint(w, `{"message":"bad gateway"}`)
			return
		}
		fmt.Fprint(w, `{"login":"prism-cache[bot]","id":9}`)
	}))
	t.Cleanup(srv.Close)
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })
	useTestApp(t, "prism-cache")
	var u struct{ Login string }
	for range 5 {
		if err := cachedSelf(&u); err == nil {
			t.Fatal("no failure")
		}
	}
	mu.Lock()
	n := calls
	mu.Unlock()
	if n == 0 || n > 3 { // one read, and the transport's own retries of a 502 at most
		t.Fatalf("GitHub was asked %d times for five pages", n)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	selfCache.Lock()
	selfCache.errAt = time.Now().Add(-selfFailKeep - time.Second) // the failure has aged out
	selfCache.Unlock()
	if err := cachedSelf(&u); err != nil || u.Login != "prism-cache[bot]" {
		t.Fatalf("after GitHub came back: %v %q", err, u.Login)
	}
}
