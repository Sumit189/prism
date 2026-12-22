package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// testDatabase creates an empty database prism_onb_<pid>_<n> in the test server and drops it after the test.
func testDatabase(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("prism_onb_%d_%d", os.Getpid(), schemaSeq.Add(1))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, testDB)
	if err != nil {
		t.Fatalf("test database: %v", err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("creating %s: %v", name, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if c, err := pgx.Connect(ctx, testDB); err == nil {
			c.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			c.Close(ctx)
		}
	})
	u, _ := url.Parse(testDB)
	u.Path = "/" + name
	return u.String()
}

// withoutDatabase runs the test as a prism started with no database, and puts the test database back afterwards.
func withoutDatabase(t *testing.T) *atomic.Int32 {
	t.Helper()
	t.Setenv("PRISM_HOME", t.TempDir())
	old, oldWhere, oldVer, oldLoops := dbPool.Swap(nil), dbWhere.Load(), dbVersion.Load(), startLoops
	var loops atomic.Int32
	startLoops = func() { loops.Add(1) }
	t.Cleanup(func() {
		startLoops = oldLoops
		if p := dbPool.Swap(old); p != nil {
			p.Close()
		}
		dbWhere.Store(oldWhere)
		if oldVer != nil {
			dbVersion.Store(oldVer)
		}
		store.Lock()
		store.m = map[string]*Review{}
		store.Unlock()
		loadSettings()
	})
	return &loops
}

func jsonOf(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("not JSON (%d): %s", w.Code, w.Body)
	}
	return m
}

// Without a database prism serves the UI, /api/me and connecting a database (the token link only); every other
// API answers 503. A good address connects, is remembered (0600), and switches to every route; the startup work
// runs once even when two people connect at the same moment. Errors never echo the password.
func TestStartWithoutDatabase(t *testing.T) {
	loops := withoutDatabase(t)
	dsn := testDatabase(t)
	a := newApp("tok")
	tok := map[string]string{"X-Token": "tok"}

	if w := do(t, a, "GET", "/", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "app.js") {
		t.Fatalf("UI: %d", w.Code)
	}
	me := jsonOf(t, do(t, a, "GET", "/api/me", "", tok))
	if me["needs_database"] != true || me["database"] != false || me["admin"] != true || me["via_token"] != true {
		t.Fatalf("me: %v", me)
	}
	if w := do(t, a, "GET", "/api/me", "", nil); w.Code != 403 {
		t.Fatalf("me without the token: %d", w.Code)
	}
	for _, p := range [][2]string{{"GET", "/api/reviews"}, {"PUT", "/api/settings"}, {"POST", "/api/setup/account"}, {"POST", "/hooks/github"}, {"GET", "/auth/google/login"}} {
		w := do(t, a, p[0], p[1], `{}`, tok)
		if w.Code != 503 || jsonOf(t, w)["error"] != "prism has no database yet" {
			t.Fatalf("%s %s: %d %s", p[0], p[1], w.Code, w.Body)
		}
	}
	body := func(u string) string { b, _ := json.Marshal(map[string]string{"url": u}); return string(b) }
	if w := do(t, a, "POST", "/api/setup/database", body(dsn), nil); w.Code != 401 {
		t.Fatalf("connecting without the token: %d", w.Code)
	}
	if w := do(t, a, "POST", "/api/setup/database", body(dsn), map[string]string{"X-Token": "nope"}); w.Code != 401 {
		t.Fatalf("connecting with a wrong token: %d", w.Code)
	}
	wrong, _ := url.Parse(dsn)
	wrong.User = url.UserPassword(wrong.User.Username(), "Wr0ng-Secret-Pw")
	unreachable, _ := url.Parse(dsn)
	unreachable.User = url.UserPassword("prism", "Unreach-Secret-Pw")
	unreachable.Host = "127.0.0.1:1"
	for _, c := range []struct{ url, want, secret string }{
		{"mysql://u:My-Secret-Pw@db/x", "must start with postgres://", "My-Secret-Pw"},
		{"", "enter the database address", ""},
		{"postgres://u:Host-Secret-Pw@/x", "has no host", "Host-Secret-Pw"},
		{"postgres://u:Bad%zz-Secret@db/x", "doesn't parse", "Bad%zz-Secret"},
		{wrong.String(), "refused the user name or password", "Wr0ng-Secret-Pw"},
		{unreachable.String(), "can't reach a database at 127.0.0.1:1", "Unreach-Secret-Pw"},
	} {
		w := do(t, a, "POST", "/api/setup/database", body(c.url), tok)
		if w.Code != 400 || !strings.Contains(w.Body.String(), c.want) || (c.secret != "" && strings.Contains(w.Body.String(), c.secret)) {
			t.Fatalf("%s: %d %s", c.want, w.Code, w.Body)
		}
	}
	if loops.Load() != 0 || a.ready.Load() {
		t.Fatal("a failed connection started prism")
	}
	if _, err := os.Stat(databaseFile()); err == nil {
		t.Fatal("a failed connection was remembered")
	}

	// two connections at once: one connects, the other is told there is a database; the loops start once
	var wg sync.WaitGroup
	codes, outs := make([]int, 2), make([]*httptest.ResponseRecorder, 2)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outs[i] = do(t, a, "POST", "/api/setup/database", body(dsn), tok)
			codes[i] = outs[i].Code
		}()
	}
	wg.Wait()
	if codes[0]+codes[1] != 200+409 {
		t.Fatalf("concurrent connects: %v", codes)
	}
	// the answer says what it connected to: the server's version (onboarding shows "Postgres 17.5") and where
	ok := outs[0]
	if codes[1] == 200 {
		ok = outs[1]
	}
	if got := jsonOf(t, ok); !regexp.MustCompile(`^\d+(\.\d+)?$`).MatchString(fmt.Sprint(got["version"])) || got["storage"] != dbWhereText() {
		t.Fatalf("connect answer: %v", got)
	}
	if n := loops.Load(); n != 1 {
		t.Fatalf("background loops started %d times", n)
	}
	fi, err := os.Stat(databaseFile())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("database.json: %v %v", fi, err)
	}
	if databaseURL() != dsn {
		t.Fatal("the address was not remembered")
	}
	// now every route is served, from the new database
	me = jsonOf(t, do(t, a, "GET", "/api/me", "", tok))
	if me["database"] != true || me["needs_database"] != false || me["needs_account"] != true {
		t.Fatalf("me after connecting: %v", me)
	}
	if w := do(t, a, "GET", "/api/reviews", "", tok); w.Code != 200 {
		t.Fatalf("reviews after connecting: %d %s", w.Code, w.Body)
	}
	var n int
	if err := dbScan(`SELECT count(*) FROM config`, nil, &n); err != nil {
		t.Fatalf("tables in the new database: %v", err)
	}
	if w := do(t, a, "POST", "/api/setup/database", body(dsn), tok); w.Code != 409 {
		t.Fatalf("connecting again: %d", w.Code)
	}
	if loops.Load() != 1 {
		t.Fatal("loops started again")
	}
}

// The token link creates the first admin account; nobody else can, and not once an admin exists. Until then the
// token link's writes are refused (reads are not).
func TestCreateAccountFirst(t *testing.T) {
	h := newInstallServer(t)
	tok := map[string]string{"X-Token": "tok"}
	me := jsonOf(t, do(t, h, "GET", "/api/me", "", tok))
	if me["needs_account"] != true || me["user"] != nil || me["database"] != true {
		t.Fatalf("me before the account: %v", me)
	}
	// the gate: writes wait for the account, reads don't
	for _, p := range [][3]string{{"POST", "/api/members", `{"emails":["x@example.com"]}`}, {"PUT", "/api/settings", `{}`}, {"PUT", "/api/setup", `{"done":true}`},
		{"POST", "/api/reviews", `{"url":"acme/api#1"}`}} {
		w := do(t, h, p[0], p[1], p[2], tok)
		if w.Code != 409 || jsonOf(t, w)["error"] != "create the admin account first" {
			t.Fatalf("%s %s before the account: %d %s", p[0], p[1], w.Code, w.Body)
		}
	}
	if w := do(t, h, "GET", "/api/settings", "", tok); w.Code != 200 {
		t.Fatalf("reading settings before the account: %d", w.Code)
	}
	// only the token link
	if w := do(t, h, "POST", "/api/setup/account", `{"email":"ana@example.com"}`, nil); w.Code != 401 {
		t.Fatalf("no token: %d", w.Code)
	}
	if err := updateSettings(func(s *Settings) {
		s.Google.ClientID, s.Google.ClientSecret, s.Google.Domains = "cid", "sec", []string{"example.com"}
	}); err != nil {
		t.Fatal(err)
	}
	fakeGoogle(t, "bob@example.com", "example.com")
	_, cookie := login(t, h)
	if cookie == "" {
		t.Fatal("the domain member could not sign in")
	}
	if w := do(t, h, "POST", "/api/setup/account", `{"email":"bob@example.com"}`, map[string]string{"Cookie": cookie, "X-Prism": "1"}); w.Code != 403 {
		t.Fatalf("a Google member created the account: %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{"", "not-an-email", "Ana <ana@example.com>", "ana@localhost", "a b@example.com", "ana@example.com, raj@example.com"} {
		b, _ := json.Marshal(map[string]string{"email": bad})
		if w := do(t, h, "POST", "/api/setup/account", string(b), tok); w.Code != 400 {
			t.Fatalf("%q: %d %s", bad, w.Code, w.Body)
		}
	}
	w := do(t, h, "POST", "/api/setup/account", `{"name":"  Ana \n Lopez ","email":" Ana@Example.COM "}`, tok)
	if w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	s := getSettings()
	if m := s.member("ana@example.com"); m == nil || m.Role != "admin" || m.Source != "invited" {
		t.Fatalf("member: %+v", m)
	}
	if s.Owner != (Owner{Email: "ana@example.com", Name: "Ana Lopez"}) {
		t.Fatalf("owner: %+v", s.Owner)
	}
	if st := configText("settings"); !strings.Contains(st, `"owner"`) || !strings.Contains(st, `"Ana Lopez"`) {
		t.Fatalf("the owner is not stored: %s", configText("settings"))
	}
	me = jsonOf(t, do(t, h, "GET", "/api/me", "", tok))
	u, _ := me["user"].(map[string]any)
	if me["needs_account"] != false || me["via_token"] != true || u["email"] != "ana@example.com" || u["name"] != "Ana Lopez" {
		t.Fatalf("me after the account: %v", me)
	}
	// a Google session is still shown as itself
	me = jsonOf(t, do(t, h, "GET", "/api/me", "", map[string]string{"Cookie": cookie}))
	if u, _ := me["user"].(map[string]any); u["email"] != "bob@example.com" || me["via_token"] != false {
		t.Fatalf("the member's me: %v", me)
	}
	if w := do(t, h, "POST", "/api/setup/account", `{"email":"raj@example.com"}`, tok); w.Code != 409 {
		t.Fatalf("a second account: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/members", `{"emails":["raj@example.com"]}`, tok); w.Code != 200 {
		t.Fatalf("writing after the account: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/setup/database", `{"url":"postgres://u:p@h/x"}`, tok); w.Code != 409 {
		t.Fatalf("connecting a database when there is one: %d", w.Code)
	}
}

// An install that already has an admin sees no onboarding and no gate; the token link is not given anyone's name.
func TestExistingInstallUnaffected(t *testing.T) {
	h := newInstallServer(t)
	tok := map[string]string{"X-Token": "tok"}
	if err := updateSettings(func(s *Settings) {
		s.Members = append(s.Members, Member{Email: "boss@example.com", Role: "admin", Source: "invited"})
		s.SetupDone = time.Now().Format(time.RFC3339)
	}); err != nil {
		t.Fatal(err)
	}
	me := jsonOf(t, do(t, h, "GET", "/api/me", "", tok))
	if me["needs_account"] != false || me["needs_database"] != false || me["user"] != nil || me["setup_done"] != true {
		t.Fatalf("me: %v", me)
	}
	if w := do(t, h, "POST", "/api/members", `{"emails":["raj@example.com"]}`, tok); w.Code != 200 {
		t.Fatalf("write: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/setup/account", `{"email":"me@example.com"}`, tok); w.Code != 409 {
		t.Fatalf("account on an existing install: %d", w.Code)
	}
}

func TestNormalEmail(t *testing.T) {
	for in, want := range map[string]string{" Ana@Example.com ": "ana@example.com", "a.b+c@sub.example.co": "a.b+c@sub.example.co",
		"ana@": "", "@example.com": "", "ana@example": "", "ana@@example.com": "", "ana@example..com": "", "ana@.example.com": ""} {
		got, ok := normalEmail(in)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
}

// The repository picker reads every page of the installation's repositories (the endpoint has no sort, so the newest
// may come last), then sorts by push: a repository on the fourth page is still offered.
func TestAppReposReadsEveryPage(t *testing.T) {
	testHome(t)
	useTestApp(t, "prism-acme")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/installation/repositories" {
			w.WriteHeader(404)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		n := 100
		if page == 4 {
			n = 50
		}
		var rs []string
		for i := range n {
			pushed := "2026-01-01T00:00:00Z"
			if page == 4 && i == 0 {
				pushed = "2026-12-01T00:00:00Z" // last month's service, on the last page
			}
			rs = append(rs, fmt.Sprintf(`{"full_name":"acme/r%d-%d","pushed_at":%q}`, page, i, pushed))
		}
		fmt.Fprintf(w, `{"total_count":350,"repositories":[%s]}`, strings.Join(rs, ","))
	}))
	t.Cleanup(srv.Close)
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })
	rs, more, err := githubRepos()
	if err != nil || more || len(rs) != 350 || rs[0].Repo != "acme/r4-0" {
		t.Fatalf("repos: %d more=%v err=%v first=%+v", len(rs), more, err, rs[0])
	}
}
