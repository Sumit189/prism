package main

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// hookEnv: an admin-configured prism with acme/api listed, a webhook secret, and launches captured, not run.
func hookEnv(t *testing.T) (http.Handler, string, *[]reviewOpts) {
	t.Helper()
	h := authServer(t)
	stubRepoNames(t)
	seen.reset() // delivery and comment ids are remembered for the process: start from none
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/api"}`, tok); w.Code != 200 {
		t.Fatalf("add repo: %d", w.Code)
	}
	useTestApp(t, "prism-bot") // the App's webhook: deliveries are signed with its secret
	got := &[]reviewOpts{}
	oldL, oldW, oldR, oldS := launchReview, canWrite, reactEyes, upsertSticky
	launchReview = func(o reviewOpts) (*Review, error) {
		*got = append(*got, o)
		owner, name, num, _ := parsePRRef(o.URL)
		rv := &Review{ID: fmt.Sprintf("rv%d", len(*got)), Status: "running", Trigger: o.Trigger, PR: PRInfo{Owner: owner, Repo: name, Number: num}, cancel: func() {}}
		putReview(t, rv)
		return rv, nil
	}
	canWrite = func(owner, name, login string) (bool, error) { return login == "maintainer", nil }
	reactEyes = func(string, string, bool, int64) {}
	upsertSticky = func(string, string, int, string) (string, error) { return "", nil }
	t.Cleanup(func() {
		launchReview, canWrite, reactEyes, upsertSticky = oldL, oldW, oldR, oldS
		store.Lock()
		store.m = map[string]*Review{}
		store.Unlock()
	})
	return h, testAppSecret, got
}

func sign(secret, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

var delivery int

func ghEvent(t *testing.T, h http.Handler, secret, event, body string) (int, string) {
	t.Helper()
	delivery++
	w := do(t, h, "POST", "/hooks/github", body, map[string]string{"X-GitHub-Event": event, "X-GitHub-Delivery": fmt.Sprint("d", delivery), "X-Hub-Signature-256": sign(secret, body)})
	return w.Code, w.Body.String()
}

func TestGitHubWebhook(t *testing.T) {
	h, secret, launched := hookEnv(t)
	pr := func(action, repo string, draft bool) string {
		return fmt.Sprintf(`{"action":%q,"repository":{"full_name":%q},"sender":{"login":"dev"},"pull_request":{"number":7,"draft":%v,"state":"open"}}`, action, repo, draft)
	}
	if w := do(t, h, "POST", "/hooks/github", pr("opened", "acme/api", false), map[string]string{"X-GitHub-Event": "pull_request", "X-Hub-Signature-256": sign("wrong", "x")}); w.Code != 401 {
		t.Fatalf("bad signature accepted: %d", w.Code)
	}
	if code, body := ghEvent(t, h, secret, "pull_request", pr("opened", "evil/repo", false)); code != 200 || !strings.Contains(body, "not enabled") || len(*launched) != 0 {
		t.Fatalf("unlisted repo: %d %s", code, body)
	}
	if code, body := ghEvent(t, h, secret, "pull_request", pr("opened", "acme/api", true)); !strings.Contains(body, "draft") || len(*launched) != 0 {
		t.Fatalf("draft: %d %s", code, body)
	}
	if code, body := ghEvent(t, h, secret, "pull_request", pr("labeled", "acme/api", false)); !strings.Contains(body, "ignored") || len(*launched) != 0 {
		t.Fatalf("labeled: %d %s", code, body)
	}
	code, body := ghEvent(t, h, secret, "pull_request", pr("synchronize", "ACME/API", false))
	if code != 202 || len(*launched) != 1 {
		t.Fatalf("push not reviewed: %d %s", code, body)
	}
	o := (*launched)[0]
	if o.Trigger == nil || o.Trigger.Source != "github" || o.Trigger.Event != "synchronize" || o.URL != "https://github.com/acme/api/pull/7" || o.Confirm {
		t.Fatalf("launch: %+v %+v", o, o.Trigger)
	}
	// the same delivery id is handled once
	b := pr("opened", "acme/api", false)
	hdr := map[string]string{"X-GitHub-Event": "pull_request", "X-GitHub-Delivery": "same", "X-Hub-Signature-256": sign(secret, b)}
	do(t, h, "POST", "/hooks/github", b, hdr)
	if w := do(t, h, "POST", "/hooks/github", b, hdr); !strings.Contains(w.Body.String(), "already handled") || len(*launched) != 2 {
		t.Fatalf("redelivery: %s (%d launches)", w.Body, len(*launched))
	}
	// a newer trigger replaces the triggered review still running for that PR
	if rv := getReview("rv1"); rv == nil || !rv.stopReq || rv.ReplacedBy != "rv2" || triggerStatus(rv).Status != "superseded" {
		t.Fatal("superseded triggered review was not stopped, or doesn't name its replacement")
	}
	if code, _ := ghEvent(t, h, secret, "ping", `{"zen":"hi"}`); code != 200 {
		t.Fatalf("ping: %d", code)
	}
}

func TestCommentCommand(t *testing.T) {
	h, secret, launched := hookEnv(t)
	id := 0
	commentID := func(n int, login, text string) string {
		return fmt.Sprintf(`{"action":"created","repository":{"full_name":"acme/api"},"issue":{"number":9,"pull_request":{"url":"x"}},"comment":{"id":%d,"body":%q,"author_association":"CONTRIBUTOR","user":{"login":%q,"type":"User"}}}`, n, text, login)
	}
	comment := func(login, text string) string { id++; return commentID(id, login, text) }
	if _, body := ghEvent(t, h, secret, "issue_comment", comment("stranger", "@prism-bot review")); !strings.Contains(body, "no write access") || len(*launched) != 0 {
		t.Fatalf("stranger: %s", body)
	}
	if _, body := ghEvent(t, h, secret, "issue_comment", comment("maintainer", "looks good")); !strings.Contains(body, "no command") {
		t.Fatalf("plain comment: %s", body)
	}
	if _, body := ghEvent(t, h, secret, "issue_comment", comment("maintainer", "@prism-bot deep review")); len(*launched) != 0 {
		t.Fatalf("garbled command started a review: %s", body)
	}
	if code, body := ghEvent(t, h, secret, "issue_comment", comment("maintainer", "Hey @Prism-Bot, review quick please")); code != 202 || len(*launched) != 1 || (*launched)[0].Depth != "quick" || (*launched)[0].Trigger.Source != "comment" {
		t.Fatalf("command: %d %s %+v", code, body, *launched)
	}
	// the same comment in another delivery (a second webhook, a redelivery with a new id) starts no second review
	if code, body := ghEvent(t, h, secret, "issue_comment", commentID(id, "maintainer", "Hey @Prism-Bot, review quick please")); code != 200 || !strings.Contains(body, "already handled") || len(*launched) != 1 {
		t.Fatalf("command delivered twice: %d %s (%d launches)", code, body, len(*launched))
	}
	if _, body := ghEvent(t, h, secret, "issue_comment", comment("maintainer", "@prism-bot review deep")); !strings.Contains(body, "deep reviews start only") || len(*launched) != 1 {
		t.Fatalf("deep from a comment: %s", body)
	}
}

// "@prism-bot review" needs write access by GitHub's permission API: an org member or collaborator whose comment says
// MEMBER or COLLABORATOR but who can only read or triage starts nothing.
func TestCommentCommandIgnoresAssociation(t *testing.T) {
	realCanWrite := canWrite
	h, secret, launched := hookEnv(t)
	canWrite = realCanWrite
	asked := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, _ := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/api/collaborators/"), "/permission")
		asked[login]++
		perm := map[string]string{"reader": `{"permission":"read","role_name":"read"}`, "triager": `{"permission":"read","role_name":"triage"}`,
			"maintainer": `{"permission":"write","role_name":"write"}`}[login]
		if perm == "" {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte(perm))
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })
	hook := func(id int, login, assoc string) string {
		return fmt.Sprintf(`{"action":"created","repository":{"full_name":"acme/api"},"issue":{"number":9,"pull_request":{"url":"x"}},"comment":{"id":%d,"body":"@prism-bot review","author_association":%q,"user":{"login":%q,"type":"User"}}}`, id, assoc, login)
	}
	for i, c := range [][2]string{{"reader", "MEMBER"}, {"triager", "COLLABORATOR"}, {"stranger", "OWNER"}} {
		if _, body := ghEvent(t, h, secret, "issue_comment", hook(500+i, c[0], c[1])); !strings.Contains(body, "no write access") || len(*launched) != 0 {
			t.Fatalf("%s (%s) started a review: %s", c[0], c[1], body)
		}
		if asked[c[0]] == 0 {
			t.Fatalf("%s (%s): GitHub's permission was never asked", c[0], c[1])
		}
	}
	if code, body := ghEvent(t, h, secret, "issue_comment", hook(510, "maintainer", "CONTRIBUTOR")); code != 202 || len(*launched) != 1 {
		t.Fatalf("a writer: %d %s", code, body)
	}
}

func TestActionTrigger(t *testing.T) {
	h, _, launched := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/api#3"}`, nil); w.Code != 401 {
		t.Fatalf("no token: %d", w.Code)
	}
	var gen struct {
		Secret string
	}
	json.Unmarshal(do(t, h, "POST", "/api/integrations/trigger-token", "", tok).Body.Bytes(), &gen)
	if !strings.HasPrefix(gen.Secret, "prt_") || strings.Contains(configText("settings"), gen.Secret) {
		t.Fatal("trigger token must be returned once and stored only as a hash")
	}
	auth := map[string]string{"Authorization": "Bearer " + gen.Secret}
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"other/repo#3"}`, auth); w.Code != 403 {
		t.Fatalf("unlisted repo: %d", w.Code)
	}
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/api#3","depth":"deep"}`, auth); w.Code != 400 {
		t.Fatalf("deep: %d", w.Code)
	}
	w := do(t, h, "POST", "/hooks/trigger", `{"pr":"https://github.com/acme/api/pull/3","event":"workflow_dispatch"}`, auth)
	var started struct{ ID string }
	json.Unmarshal(w.Body.Bytes(), &started)
	if w.Code != 202 || len(*launched) != 1 || started.ID == "" {
		t.Fatalf("trigger: %d %s", w.Code, w.Body)
	}
	rv := getReview(started.ID)
	rv.mu.Lock()
	rv.Status, rv.Risk = "done", "high"
	rv.Findings = []*Finding{{Status: "verified", Severity: "high"}, {Status: "verified", Severity: "low"}}
	rv.Stats.Verified = 2
	rv.mu.Unlock()
	var st triggerStatusOut
	w = do(t, h, "GET", "/hooks/trigger/"+started.ID, "", auth)
	json.Unmarshal(w.Body.Bytes(), &st)
	if w.Code != 200 || st.Status != "done" || st.VerifiedHigh != 1 || st.Verified != 2 {
		t.Fatalf("status: %d %s", w.Code, w.Body)
	}
	// pushed again: the high is found again but already commented on, so it is skipped, and still open for the gate
	rv.mu.Lock()
	rv.Findings = []*Finding{{Status: "skipped", VerifierReason: alreadyRaised, Severity: "high", Fingerprint: "ffffffffffff"}}
	rv.mu.Unlock()
	if st := triggerStatus(rv); st.VerifiedHigh != 1 {
		t.Fatalf("an already-raised high passed the Action's gate: %+v", st)
	}
	// a newer trigger replaced it before it finished: the Action follows the replacement, it doesn't pass
	rv.mu.Lock()
	rv.Status, rv.Stopped, rv.Error, rv.ReplacedBy = "error", true, "Stopped", "newer"
	rv.mu.Unlock()
	if st := triggerStatus(rv); st.Status != "superseded" || st.ReplacedBy != "newer" {
		t.Fatalf("a replaced review: %+v", st)
	}
	putReview(t, &Review{ID: "manual", Status: "done"})
	if w := do(t, h, "GET", "/hooks/trigger/manual", "", auth); w.Code != 404 {
		t.Fatalf("the trigger token read a review it did not start: %d", w.Code)
	}
	do(t, h, "DELETE", "/api/integrations/trigger-token", "", tok)
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/api#3"}`, auth); w.Code != 401 {
		t.Fatalf("revoked token still works: %d", w.Code)
	}
}

// A token made for one repository starts and reads reviews of that repository only: a writer of one repository can
// read its secrets, and must not reach the others through them.
func TestActionTriggerPerRepoToken(t *testing.T) {
	h, _, launched := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/web"}`, tok); w.Code != 200 {
		t.Fatalf("add repo: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/integrations/trigger-token?repo=evil/unlisted", "", tok); w.Code != 400 {
		t.Fatalf("a token for an unlisted repository: %d", w.Code)
	}
	var gen struct {
		Secret       string
		Integrations integrationsOut
	}
	json.Unmarshal(do(t, h, "POST", "/api/integrations/trigger-token?repo=acme/web", "", tok).Body.Bytes(), &gen)
	if !strings.HasPrefix(gen.Secret, "prt_") || gen.Integrations.TriggerSet || !slices.Equal(gen.Integrations.TriggerRepos, []string{"acme/web"}) {
		t.Fatalf("per-repository token: %+v", gen)
	}
	auth := map[string]string{"Authorization": "Bearer " + gen.Secret}
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/api#3"}`, auth); w.Code != 403 || len(*launched) != 0 {
		t.Fatalf("acme/web's token started a review of acme/api: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/web#4"}`, auth); w.Code != 202 || len(*launched) != 1 {
		t.Fatalf("its own repository: %d %s", w.Code, w.Body)
	}
	putReview(t, &Review{ID: "api-hook", Status: "done", Trigger: &Trigger{Source: "webhook"}, PR: PRInfo{Owner: "acme", Repo: "api", Number: 3}})
	putReview(t, &Review{ID: "web-hook", Status: "done", Trigger: &Trigger{Source: "comment"}, PR: PRInfo{Owner: "acme", Repo: "web", Number: 4}})
	if w := do(t, h, "GET", "/hooks/trigger/api-hook", "", auth); w.Code != 404 {
		t.Fatalf("acme/web's token read a review of acme/api: %d", w.Code)
	}
	if w := do(t, h, "GET", "/hooks/trigger/web-hook", "", auth); w.Code != 200 { // a replacement the Action follows
		t.Fatalf("its own repository's triggered review: %d", w.Code)
	}
	// revoking it leaves no token behind
	do(t, h, "DELETE", "/api/integrations/trigger-token?repo=acme/web", "", tok)
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/web#4"}`, auth); w.Code != 401 {
		t.Fatalf("revoked token still works: %d", w.Code)
	}
}

func TestStickyIsSafe(t *testing.T) {
	r := &Review{ID: "x", Status: "done", Risk: "high", Summary: "Breaks <script>alert(1)</script> sign-up for @everyone",
		PR: PRInfo{HeadSHA: "0123456789abcdef"}, Trigger: &Trigger{Source: "github"},
		Findings: []*Finding{{Status: "verified", Severity: "high", Title: "Ping @octocat | drop <b>table</b>", Path: "a.js", Line: 3}}}
	r.Stats.Verified = 1
	out := renderSticky(r, time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	for _, bad := range []string{"<script", "@everyone", "@octocat", "<b>", " | drop"} {
		if strings.Contains(out, bad) {
			t.Errorf("sticky contains %q:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, `\| drop`) || !strings.HasPrefix(out, stickyMarker) || !strings.Contains(out, "`a.js:3`") || !strings.Contains(out, "01234567") {
		t.Errorf("sticky:\n%s", out)
	}
	r.Status, r.Error = "error", "git fetch: exit 128: /Users/someone/.prism/repos/acme/api: permission denied"
	if out := renderSticky(r, time.Now()); strings.Contains(out, "/Users/") || !strings.Contains(out, "details are in prism") {
		t.Errorf("error leaks local details:\n%s", out)
	}
}

// Webhook bodies are read before their signature is checked: an unsigned, oversize or undeclared body is refused
// unread, the bytes held at once are bounded, a sender who stalls is cut off at the deadline and holds nothing that
// keeps a real delivery out. The server itself bounds slow headers.
func TestHookBodyBounded(t *testing.T) {
	h, secret, _ := hookEnv(t)
	signed := map[string]string{"X-GitHub-Event": "ping", "X-Hub-Signature-256": "sha256=00"}
	req := httptest.NewRequest("POST", "/hooks/github", strings.NewReader("{}"))
	req.Header.Set("X-Hub-Signature-256", "sha256=00")
	req.ContentLength = 26 << 20
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 413 {
		t.Fatalf("declared oversize body: %d", w.Code)
	}
	req = httptest.NewRequest("POST", "/hooks/github", strings.NewReader("{}"))
	req.Header.Set("X-Hub-Signature-256", "sha256=00")
	req.ContentLength = -1 // chunked: GitHub always says how long its body is
	w = httptest.NewRecorder()
	if h.ServeHTTP(w, req); w.Code != 411 {
		t.Fatalf("body of no declared length: %d", w.Code)
	}
	if code := do(t, h, "POST", "/hooks/github", "{}", map[string]string{"X-GitHub-Event": "ping"}).Code; code != 401 {
		t.Fatalf("unsigned body: %d", code)
	}
	// the bytes of bodies being read at once are bounded, not the connections; small bodies have their own budget
	oldB, oldS, oldC := hookBudget, hookSmallBudget, hookClientSmall
	hookBudget = 10
	if code := do(t, h, "POST", "/hooks/github", `{"zen":"more than ten bytes"}`, signed).Code; code == 503 {
		t.Fatal("large bodies' budget kept a small body out")
	}
	hookSmallBudget = 10
	code := do(t, h, "POST", "/hooks/github", `{"zen":"more than ten bytes"}`, signed).Code
	hookSmallBudget = oldS
	// one client address can't fill a budget alone
	hookClientSmall = 10
	code2 := do(t, h, "POST", "/hooks/github", `{"zen":"more than ten bytes"}`, signed).Code
	hookBudget, hookClientSmall = oldB, oldC
	if code != 503 || code2 != 503 || hookInFlight.Load() != 0 || hookSmallFlight.Load() != 0 || len(hookClients.m) != 0 {
		t.Fatalf("bodies over the byte budget: %d %d, %d+%d bytes still charged, %d clients", code, code2, hookInFlight.Load(), hookSmallFlight.Load(), len(hookClients.m))
	}

	old := hookReadTimeout
	hookReadTimeout = 300 * time.Millisecond
	t.Cleanup(func() { hookReadTimeout = old })
	srv := httptest.NewUnstartedServer(h)
	srv.Config = newServer(h)
	srv.Start()
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /hooks/github HTTP/1.1\r\nHost: x\r\nX-Hub-Signature-256: sha256=00\r\nContent-Length: 100000\r\n\r\n{\"zen\":")
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, " 400 ") {
		t.Fatalf("a stalled body wasn't cut off: %q %v", line, err)
	}
	// many senders stalling at once (headers sent, the body never) don't keep a signed delivery out
	hookReadTimeout = 5 * time.Second
	for range 16 {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "POST /hooks/github HTTP/1.1\r\nHost: x\r\nX-Hub-Signature-256: sha256=00\r\nContent-Length: 1000\r\n\r\n{")
	}
	time.Sleep(100 * time.Millisecond) // let the server start reading them
	body := `{"zen":"hi"}`
	hreq, _ := http.NewRequest("POST", srv.URL+"/hooks/github", strings.NewReader(body))
	hreq.Header.Set("X-GitHub-Event", "ping")
	hreq.Header.Set("X-GitHub-Delivery", "stalled-test")
	hreq.Header.Set("X-Hub-Signature-256", sign(secret, body))
	resp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("a signed delivery while others stall: %d", resp.StatusCode)
	}
	if s := newServer(h); s.ReadHeaderTimeout <= 0 || s.IdleTimeout <= 0 || s.WriteTimeout != 0 {
		t.Fatalf("server timeouts: %+v", s)
	}
}

// recent keeps the last max keys: a repeat isn't new and keeps its place, and the oldest goes first.
func TestRecentEvictsOldest(t *testing.T) {
	r := newRecent[string, int](2)
	if !r.put("a", 1) || !r.put("b", 2) || r.put("a", 3) {
		t.Fatal("put should report only new keys")
	}
	if v, ok := r.get("a"); !ok || v != 3 {
		t.Fatalf("a = %d, %v; want the value put last", v, ok)
	}
	r.put("c", 4) // a is still the oldest: it goes
	if _, ok := r.get("a"); ok {
		t.Fatal("a should be forgotten")
	}
	if _, ok := r.get("b"); !ok {
		t.Fatal("b should be kept")
	}
}

// A listed repository whose code graph was never built: the Action's review is refused with the reason, and the
// build starts; once the graph is there the same trigger starts a review.
func TestReviewNeedsIndex(t *testing.T) {
	h, _, launched := hookEnv(t)
	requireIndex = true
	t.Cleanup(func() { requireIndex = false })
	var builds []string
	old := startFirstGraph
	startFirstGraph = func(o, n string, g graphOpts, after ...func(*graphResult, error)) bool {
		builds = append(builds, o+"/"+n)
		return true
	}
	t.Cleanup(func() { startFirstGraph = old })
	tok := map[string]string{"X-Token": "tok"}
	var gen struct{ Secret string }
	json.Unmarshal(do(t, h, "POST", "/api/integrations/trigger-token", "", tok).Body.Bytes(), &gen)
	auth := map[string]string{"Authorization": "Bearer " + gen.Secret}
	w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/api#3"}`, auth)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "isn't indexed yet") || len(*launched) != 0 {
		t.Fatalf("not indexed: %d %s (launched %d)", w.Code, w.Body, len(*launched))
	}
	if len(builds) != 1 || builds[0] != "acme/api" {
		t.Fatalf("the first build wasn't started: %v", builds)
	}
	if err := dbExec(`INSERT INTO graph_state (repo, built_at) VALUES ('acme/api', now())`); err != nil {
		t.Fatal(err)
	}
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/api#3"}`, auth); w.Code != 202 || len(*launched) != 1 {
		t.Fatalf("indexed: %d %s", w.Code, w.Body)
	}
}

// A push's webhook that arrives while the first build already runs is reviewed once that build ends: it is not
// dropped, and no second build is asked for.
func TestReviewNeedsIndexWhileBuilding(t *testing.T) {
	hookEnv(t)
	requireIndex = true
	t.Cleanup(func() { requireIndex = false })
	builds := 0
	old := startFirstGraph
	startFirstGraph = func(string, string, graphOpts, ...func(*graphResult, error)) bool { builds++; return true }
	t.Cleanup(func() { startFirstGraph = old })
	graphRuns.Lock()
	graphRuns.m["acme/api"] = &GraphRun{}
	graphRuns.Unlock()
	t.Cleanup(func() {
		graphRuns.Lock()
		delete(graphRuns.m, "acme/api")
		delete(graphRuns.waiting, "acme/api")
		graphRuns.Unlock()
	})
	err := needsIndex(Trigger{Source: "github", Head: "abc"}, "acme", "api", 3, "")
	if err == nil || !strings.Contains(err.Error(), "being indexed") || builds != 0 {
		t.Fatalf("while building: %v (builds %d)", err, builds)
	}
	if err := needsIndex(Trigger{Source: "comment"}, "acme", "api", 4, ""); err == nil {
		t.Fatal("a comment's review while building was not refused")
	}
	graphRuns.Lock()
	n := len(graphRuns.waiting["acme/api"])
	graphRuns.Unlock()
	if n != 1 {
		t.Fatalf("%d reviews wait for the build, want the webhook's one", n)
	}
}

// Every new review passes the same checks, whoever starts it: the repository is one an admin added, it is indexed,
// and the pull request is still open (asked of GitHub; the recorded state when GitHub can't answer).
func TestReviewNeedsListedIndexedOpen(t *testing.T) {
	h, _, launched := hookEnv(t)
	requireIndex = true
	t.Cleanup(func() { requireIndex = false })
	oldG, oldF := startFirstGraph, fetchPR
	startFirstGraph = func(string, string, graphOpts, ...func(*graphResult, error)) bool { return true }
	t.Cleanup(func() { startFirstGraph, fetchPR = oldG, oldF })
	tok := map[string]string{"X-Token": "tok"}
	var gen struct{ Secret string }
	json.Unmarshal(do(t, h, "POST", "/api/integrations/trigger-token", "", tok).Body.Bytes(), &gen)
	action := map[string]string{"Authorization": "Bearer " + gen.Secret}

	if w := do(t, h, "POST", "/api/reviews", `{"url":"someone/else#1"}`, tok); w.Code != 403 || !strings.Contains(w.Body.String(), "isn't added to prism") {
		t.Fatalf("a repository no admin added: %d %s", w.Code, w.Body)
	}
	builds := 0
	startFirstGraph = func(string, string, graphOpts, ...func(*graphResult, error)) bool { builds++; return true }
	fetchPR = func(string, string, int) (*ghPR, error) { return &ghPR{State: "closed", Merged: true}, nil }
	if w := do(t, h, "POST", "/api/reviews", `{"url":"acme/api#3"}`, tok); w.Code != 409 || !strings.Contains(w.Body.String(), "is merged") || builds != 0 {
		t.Fatalf("merged and not indexed: refused as merged, no index build: %d %s (builds %d)", w.Code, w.Body, builds)
	}
	// GitHub has no such pull request: refused up front, never "Start anyway", no index build
	fetchPR = func(string, string, int) (*ghPR, error) { return nil, &APIError{404, "Not Found"} }
	if w := do(t, h, "POST", "/api/reviews", `{"url":"acme/api#999"}`, tok); w.Code != 404 || !strings.Contains(w.Body.String(), "doesn't exist") || strings.Contains(w.Body.String(), `"confirm"`) || builds != 0 {
		t.Fatalf("a pull request that doesn't exist: %d %s (builds %d)", w.Code, w.Body, builds)
	}
	fetchPR = func(string, string, int) (*ghPR, error) { return &ghPR{State: "open"}, nil }
	if w := do(t, h, "POST", "/api/reviews", `{"url":"acme/api#3"}`, tok); w.Code != 409 || !strings.Contains(w.Body.String(), "isn't indexed yet") || strings.Contains(w.Body.String(), `"confirm"`) || builds != 1 {
		t.Fatalf("not indexed: %d %s (builds %d)", w.Code, w.Body, builds)
	}
	if err := dbExec(`INSERT INTO graph_state (repo, built_at) VALUES ('acme/api', now())`); err != nil {
		t.Fatal(err)
	}
	// a deep review asks first: the only refusal the New review dialog may offer "Start anyway" for
	if w := do(t, h, "POST", "/api/reviews", `{"url":"acme/api#3","depth":"deep"}`, tok); w.Code != 409 || !strings.Contains(w.Body.String(), `"confirm":true`) {
		t.Fatalf("deep review without confirm: %d %s", w.Code, w.Body)
	}
	for _, c := range []struct {
		pr   ghPR
		want string
	}{{ghPR{State: "closed", Merged: true}, "acme/api#3 is merged"}, {ghPR{State: "closed"}, "acme/api#3 is closed"}} {
		pr := c.pr
		fetchPR = func(string, string, int) (*ghPR, error) { return &pr, nil }
		if w := do(t, h, "POST", "/api/reviews", `{"url":"acme/api#3"}`, tok); w.Code != 409 || !strings.Contains(w.Body.String(), c.want) {
			t.Fatalf("app, %s: %d %s", c.want, w.Code, w.Body)
		}
		if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/api#3"}`, action); w.Code != 409 || !strings.Contains(w.Body.String(), c.want) {
			t.Fatalf("Action, %s: %d %s", c.want, w.Code, w.Body)
		}
	}
	// GitHub can't answer: the state prism recorded decides.
	fetchPR = func(string, string, int) (*ghPR, error) { return nil, fmt.Errorf("github is down") }
	if _, err := setPRState("acme", "api", 3, "merged", "main", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if w := do(t, h, "POST", "/api/reviews", `{"url":"acme/api#3"}`, tok); w.Code != 409 || !strings.Contains(w.Body.String(), "is merged") {
		t.Fatalf("recorded as merged: %d %s", w.Code, w.Body)
	}
	if len(*launched) != 0 {
		t.Fatalf("a refused review was launched: %d", len(*launched))
	}
	// Open, listed and indexed: the Action's trigger starts it.
	fetchPR = func(string, string, int) (*ghPR, error) { return &ghPR{State: "open"}, nil }
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/api#4"}`, action); w.Code != 202 || len(*launched) != 1 {
		t.Fatalf("open: %d %s", w.Code, w.Body)
	}
}

// A typo in the Ollama address is refused as typed: normalizing falls back to the default, so it can't be the check.
func TestValidOllamaHost(t *testing.T) {
	for h, want := range map[string]bool{"": true, "127.0.0.1": true, "gpu-box:11434": true, "http://10.0.0.5:11434/": true,
		"not a host": false, "http://": false, "ftp://x:1": false, "http://u:p@h:1": false} {
		if got := validOllamaHost(h); got != want {
			t.Errorf("validOllamaHost(%q) = %v, want %v", h, got, want)
		}
	}
	if normalizeOllamaHost("not a host") != defaultOllamaHost {
		t.Error("an unusable host still falls back to the default at run time")
	}
}

// A late or out-of-order push event for a head the PR has moved past neither stops the review of the PR's head nor
// starts another of it; a head that merely differs (GitHub's API a moment behind its own webhook) still starts one.
func TestStaleHeadTriggerKeepsRunningReview(t *testing.T) {
	_, _, launched := hookEnv(t)
	oldF, oldB := fetchPR, headBehind
	t.Cleanup(func() { fetchPR, headBehind = oldF, oldB })
	fetchPR = func(string, string, int) (*ghPR, error) {
		pr := &ghPR{State: "open"}
		pr.Head.SHA = "bbbbbbb"
		return pr, nil
	}
	headBehind = func(_, _, base, head string) (bool, error) { return base == "aaaaaaa" && head == "bbbbbbb", nil }
	stopped := false
	running := &Review{ID: "rvB", Status: "running", PR: PRInfo{Owner: "acme", Repo: "api", Number: 7, HeadSHA: "bbbbbbb"},
		Trigger: &Trigger{Source: "github", Event: "synchronize", Head: "bbbbbbb", Depth: "standard"}, cancel: func() { stopped = true }}
	putReview(t, running)
	rv, err := triggerReview(Trigger{Source: "github", Event: "synchronize", Head: "aaaaaaa"}, "acme", "api", 7, "standard")
	if err != nil || rv != running || len(*launched) != 0 || stopped {
		t.Fatalf("a stale push event: %v, %v, %d launched, stopped %v", rv, err, len(*launched), stopped)
	}
	// finished: the stale event is answered as already reviewed, not reviewed again
	running.mu.Lock()
	running.Status = "done"
	running.mu.Unlock()
	running.save()
	if _, err := triggerReview(Trigger{Source: "github", Event: "synchronize", Head: "aaaaaaa"}, "acme", "api", 7, "standard"); !isAlreadyReviewed(err) || len(*launched) != 0 {
		t.Fatalf("a stale push event after the review finished: %v, %d launched", err, len(*launched))
	}
	// a newer head than GitHub's API reports yet: not stale, reviewed
	if _, err := triggerReview(Trigger{Source: "github", Event: "synchronize", Head: "ccccccc"}, "acme", "api", 7, "standard"); err != nil || len(*launched) != 1 {
		t.Fatalf("a head GitHub's API doesn't show yet: %v, %d launched", err, len(*launched))
	}
}

func isAlreadyReviewed(err error) bool { _, ok := err.(alreadyReviewed); return ok }
