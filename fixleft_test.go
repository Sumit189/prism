package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Apply in the learnings chat sends no rule text unless the admin edited it: the server uses the proposal's own text,
// so the request stays small (a firewall in front of prism refused the big one with a bare 403). An edit is still
// the admin's words, an empty edit is refused, a removal needs nothing, a rule that changed since is a 409, and an
// older page that still sends the full text keeps working.
func TestLearnChatApplySendsOnlyEdits(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	propose := func(cs ...RuleChange) string {
		t.Helper()
		m, err := appendLearnChat("acme", "api", LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Text: "Keep these?",
			Proposal: &RuleProposal{Status: "pending", From: "learnings chat", Changes: cs}})
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	apply := func(id, body string) int {
		t.Helper()
		return do(t, h, "POST", "/api/learnings/acme/api/chat/"+id, body, tok).Code
	}
	putRules("acme", "api", "- Old rule.\n- Vague rule.\n")
	// nobody edited the add: kept as stored
	id := propose(RuleChange{Op: "add", Text: "Check `rows.Err()` after every loop."}, RuleChange{Op: "edit", Old: "Vague rule.", Text: "A sharper rule."},
		RuleChange{Op: "remove", Old: "Old rule.", Why: "duplicate"})
	if c := apply(id, `{"action":"apply","changes":[{"i":0},{"i":1,"text":"An  edited\nrule."},{"i":2}]}`); c != 200 {
		t.Fatalf("apply: %d", c)
	}
	doc := rulesOf("acme", "api")
	if !strings.Contains(doc, "- Check `rows.Err()` after every loop.") || !strings.Contains(doc, "- An edited rule.") || strings.Contains(doc, "Old rule.") || strings.Contains(doc, "Vague") {
		t.Fatalf("rules:\n%s", doc)
	}
	if p := loadLearnChat("acme", "api")[0].Proposal; p.Status != "applied" || len(p.Kept) != 3 || p.Kept[1].Text != "An edited rule." {
		t.Fatalf("proposal: %+v", p)
	}
	// edited to nothing: refused, nothing changes
	id = propose(RuleChange{Op: "add", Text: "Another rule."})
	if c := apply(id, `{"action":"apply","changes":[{"i":0,"text":"   "}]}`); c != 400 || strings.Contains(rulesOf("acme", "api"), "Another rule.") {
		t.Fatalf("empty edit: %d", c)
	}
	// an older page sends the full text back: still works
	if c := apply(id, `{"action":"apply","changes":[{"i":0,"text":"Another rule."}]}`); c != 200 || !strings.Contains(rulesOf("acme", "api"), "- Another rule.") {
		t.Fatalf("full text: %d\n%s", c, rulesOf("acme", "api"))
	}
	// the rule changed since prism proposed: 409, as before
	id = propose(RuleChange{Op: "edit", Old: "Gone rule.", Text: "Whatever."})
	if c := apply(id, `{"action":"apply","changes":[{"i":0}]}`); c != 409 {
		t.Fatalf("stale: %d", c)
	}
}

// Nightly dreaming's per-item Keep: no text keeps the item as prism wrote it, text is the admin's rewording, and the
// kept item is versioned (Undo restores the rules from before it).
func TestDreamKeepWithoutText(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	putRules("acme", "api", "- First.\n")
	m, err := appendLearnChat("acme", "api", LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Text: "Dreaming", Source: "dream",
		Proposal: &RuleProposal{Status: "pending", From: "dreaming", PerItem: true, Changes: []RuleChange{{Op: "add", Text: "Use `db.tx`."}, {Op: "add", Text: "Prefer errors.Is."}}}})
	if err != nil {
		t.Fatal(err)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+m.ID, `{"action":"apply","changes":[{"i":0}]}`, tok); w.Code != 200 {
		t.Fatalf("keep: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(rulesOf("acme", "api"), "- Use `db.tx`.") {
		t.Fatalf("kept as written:\n%s", rulesOf("acme", "api"))
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+m.ID, `{"action":"apply","changes":[{"i":1,"text":"Prefer errors.Is over ==."}]}`, tok); w.Code != 200 {
		t.Fatalf("keep reworded: %d %s", w.Code, w.Body)
	}
	if r := rulesOf("acme", "api"); !strings.Contains(r, "- Prefer errors.Is over ==.") {
		t.Fatalf("reworded:\n%s", r)
	}
	if w := do(t, h, "POST", "/api/dream/acme/api/restore", "", tok); w.Code != 200 || strings.Contains(rulesOf("acme", "api"), "errors.Is") || !strings.Contains(rulesOf("acme", "api"), "db.tx") {
		t.Fatalf("undo: %d\n%s", w.Code, rulesOf("acme", "api"))
	}
}

// Every answer prism gives carries X-Prism-Server, so the page can tell its own refusals from a firewall's. A call
// with a startup token from an earlier start that a member's Google session answered says the token is stale.
func TestServerHeaderAndStaleToken(t *testing.T) {
	h := authServer(t)
	const member = "dev@prism.test"
	if err := updateSettings(func(s *Settings) {
		s.Google.ClientID, s.Google.ClientSecret = "cid", "csecret"
		s.Members = append(s.Members, Member{Email: member, Role: "member", Source: "invited"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := saveSession("sess-member", &Session{Email: member, Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	putRules("acme", "api", "- Old rule.\n")
	m, err := appendLearnChat("acme", "api", LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Text: "Keep this?",
		Proposal: &RuleProposal{Status: "pending", From: "learnings chat", Changes: []RuleChange{{Op: "add", Text: "A new rule."}}}})
	if err != nil {
		t.Fatal(err)
	}
	apply := `{"action":"apply","changes":[{"i":0}]}`
	stale := map[string]string{"X-Token": "token-from-an-earlier-start", "Cookie": sessionCookie + "=sess-member", "X-Prism": "1"}
	if w := do(t, h, "GET", "/api/learnings/acme/api/chat", "", stale); w.Code != 200 || w.Header().Get("X-Prism-Token") != "stale" || w.Header().Get("X-Prism-Server") != "1" {
		t.Fatalf("read with a dead token: %d %v", w.Code, w.Header())
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+m.ID, apply, stale); w.Code != 403 || w.Header().Get("X-Prism-Token") != "stale" || w.Header().Get("X-Prism-Server") != "1" {
		t.Fatalf("apply as the member: %d %s %v", w.Code, w.Body, w.Header())
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+m.ID, apply, map[string]string{"X-Token": "tok", "Cookie": sessionCookie + "=sess-member"}); w.Code != 200 || w.Header().Get("X-Prism-Token") != "" {
		t.Fatalf("live token: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/learnings/acme/api/chat", "", map[string]string{"Cookie": sessionCookie + "=sess-member"}); w.Code != 200 || w.Header().Get("X-Prism-Token") != "" {
		t.Fatalf("a session alone: %d %q", w.Code, w.Header().Get("X-Prism-Token"))
	}
	// turned away entirely (no token, no session) is still prism's own answer
	if w := do(t, h, "GET", "/api/me", "", nil); w.Header().Get("X-Prism-Server") != "1" {
		t.Fatalf("refusal without the header: %d", w.Code)
	}
}

// The page's api(): an error without X-Prism-Server says something in front of prism refused it; prism's own error
// keeps prism's message; a stale token is dropped and the page redrawn. The Apply buttons send only edits.
func TestUIRefusedBeforePrismAndApplyBody(t *testing.T) {
	js := readUI(t, "app.js")
	script := `let SIGNIN = false, dropped = '', redrawn = 0, toasts = [], token = 'old';
const TOKEN_READY = Promise.resolve(), progress = () => null, getToken = () => token, dropToken = (t) => { dropped = t; token = ''; };
const authFailed = () => false, showLogin = () => {}, toast = (m) => toasts.push(m), route = () => redrawn++;
const refreshMe = () => Promise.resolve({ admin: false, user: { email: 'dev@x' } });
const $ = (sel, el) => el.q[sel];
let next;
global.fetch = async () => next;
const res = (status, hd, body) => ({ status, ok: status < 300, headers: { get: (k) => hd[k] ?? null }, json: async () => body });
` + uiLines(t, js, "async function api(path,", "  } finally { end?.(); }") + "}\n" +
		uiLines(t, js, "const refusedBefore = (path, status) =>", "const refusedBefore = (path, status) =>") +
		uiLines(t, js, "function tokenStale(t) {", "    route();") + "  });\n}\n" +
		uiLines(t, js, "const foldWS = (t) =>", "  return t && foldWS") + "}\n" + `
const ok = (c, m) => { if (!c) { console.log(m); process.exit(1); } };
(async () => {
  next = res(403, {}, {});
  let e = await api('/api/learnings/acme/api/chat/5', { method: 'POST', body: {} }).catch((x) => x);
  ok(/Something in front of prism/.test(e.message) && /HTTP 403/.test(e.message) && /\/api\/learnings\/…/.test(e.message), 'firewall: ' + e.message);
  next = res(403, { 'X-Prism-Server': '1' }, { error: 'only an admin can change this' });
  e = await api('/api/x', { method: 'POST', body: {} }).catch((x) => x);
  ok(e.message === 'only an admin can change this', 'prism: ' + e.message);
  next = res(200, { 'X-Prism-Server': '1', 'X-Prism-Token': 'stale' }, { ok: true });
  await api('/api/x');
  await new Promise((r) => setTimeout(r, 0));
  ok(dropped === 'old' && redrawn === 1 && /dev@x/.test(toasts[0]), 'stale token: ' + dropped + ' ' + redrawn + ' ' + toasts);
  const p = { changes: [{ text: 'Keep  this rule.' }, { text: 'Second.' }, { op: 'remove' }] };
  const el = { q: { '[data-t="0"]': { value: 'Keep this rule.\n' }, '[data-t="1"]': { value: 'Second, edited.' } } };
  const a = keptChange(el, p, 0), b = keptChange(el, p, 1), c = keptChange(el, p, 2);
  ok(JSON.stringify(a) === '{"i":0}' && JSON.stringify(c) === '{"i":2}', 'unedited sends no text: ' + JSON.stringify([a, c]));
  ok(b.text === 'Second, edited.', 'edited sends text: ' + JSON.stringify(b));
})();
`
	runNode(t, script)
}

// GitHub's and OSV's pauses, and a GitHub limit nearly spent, survive a restart like the model's: what was in
// memory is gone, and loading from the database brings it back.
func TestGitHubAndOSVPausesSurviveRestart(t *testing.T) {
	testHome(t)
	resetRate()
	clearPause("osv")
	start := time.Now().Truncate(time.Second)
	stubPollClock(t, start)
	noteRate(403, http.Header{"Retry-After": []string{"120"}}, []byte(`{"message":"slow down"}`))
	osvPause("300")
	h := http.Header{}
	h.Set("X-RateLimit-Limit", "5000")
	h.Set("X-RateLimit-Remaining", "10")
	h.Set("X-RateLimit-Reset", fmt.Sprint(start.Add(time.Hour).Unix()))
	h.Set("X-RateLimit-Resource", "graphql")
	noteRate(200, h, nil)
	restart := func() {
		pauses.Lock()
		pauses.m = map[string]pause{}
		pauses.Unlock()
		ghRate.Lock()
		ghRate.by = map[string]rateState{}
		ghRate.Unlock()
		loadPauses()
	}
	restart()
	if p, until := pollPaused(); !p || !until.Equal(start.Add(time.Hour)) {
		t.Fatalf("GitHub polling after a restart: %v %v", p, until)
	}
	if u, _ := pausedFor("github"); !u.Equal(start.Add(2 * time.Minute)) {
		t.Fatalf("GitHub's pause after a restart: %v", u)
	}
	if u, _ := pausedFor("osv"); !u.Equal(start.Add(5 * time.Minute)) {
		t.Fatalf("OSV's pause after a restart: %v", u)
	}
	// lifted, and the limit back up: nothing comes back after the next restart
	clearPause("osv")
	clearPause("github")
	h.Set("X-RateLimit-Remaining", "4000")
	noteRate(200, h, nil)
	restart()
	if p, _ := pollPaused(); p {
		t.Fatal("still paused after the limit came back")
	}
	if u, _ := pausedFor("osv"); !u.IsZero() {
		t.Fatalf("OSV paused after it was lifted: %v", u)
	}
}

// A database error while a review reads the code graph or the team's decisions is an error, not "no graph" or "no
// history": the review fails and is retried (recovery.go) instead of posting without the learned calibration and
// the dismissed lessons. (The table is dropped here to make the read fail the way a dropped connection does.)
func TestReviewReadsFailOnDatabaseErrors(t *testing.T) {
	testHome(t)
	if st, err := graphStateOf("acme/api"); st != nil || err != nil {
		t.Fatalf("no graph yet: %v %v", st, err)
	}
	if err := dbExec(`DROP TABLE graph_state CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := dependents(context.Background(), "acme", "api", t.TempDir(), "", nil, true); err == nil {
		t.Fatal("dependents took a database error for no graph")
	}
	if err := dbExec(`DROP TABLE decisions CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := queryDecisions("acme/api", time.Time{}); err == nil {
		t.Fatal("queryDecisions hid a database error")
	}
	if ds := loadDecisions("acme/api", time.Time{}); len(ds) != 0 { // the other readers still log and carry on
		t.Fatalf("loadDecisions: %v", ds)
	}
}

// Tidy sees every evidence row: none is dropped for the prompt's size (the newest go inline, all in a file).
func TestTidyEvidenceKeepsEveryRow(t *testing.T) {
	var ds []Decision
	for i := range 300 {
		ds = append(ds, Decision{Outcome: "dismissed", Category: "style", Title: fmt.Sprint("finding ", i), Reason: "we don't do this here", PR: i + 1, Fingerprint: fmt.Sprintf("%012d", i), At: "2026-12-01T00:00:00Z"})
	}
	ev := gatherEvidence(nil, ds)
	if len(ev) != 300 || ev[0].ID != "E1" || ev[299].ID != "E300" {
		t.Fatalf("evidence: %d rows, %s..%s", len(ev), ev[0].ID, ev[len(ev)-1].ID)
	}
}

// A usage limit that stops the verifiers: the review page says how many verifier checks were kept and how many are
// left, not only the review pass's parts (a resumed review with no shards of its own says it too).
func TestPausedAtVerifierSaysWhatIsKept(t *testing.T) {
	hookEnv(t)
	fs := []*Finding{
		{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Category: "bug", Status: "uncertain", VerifierReason: usageLimitNote},
		{ID: "f2", Fingerprint: "bbbbbbbbbbbb", Category: "bug", Status: "verified"},
		{ID: "f3", Fingerprint: "cccccccccccc", Category: "security", Status: "refuted"},
		{ID: "f4", Fingerprint: "dddddddddddd", Category: "bug", Status: "verified"},
	}
	rv := &Review{ID: "acme-api-28-1", Status: "error", CreatedAt: "2026-12-01T00:00:00Z", PR: PRInfo{Owner: "acme", Repo: "api", Number: 28}, Findings: fs}
	putReview(t, rv)
	v := map[string][]Verdict{}
	for _, f := range fs[1:] {
		v[verdictKey(f)] = []Verdict{{Verdict: "confirmed"}}
	}
	b, _ := json.Marshal(v)
	rv.checkpoint("verdicts.json", b)
	reviewEnded(rv, &ModelError{Class: "usage_limit", Msg: "the verifiers stopped at the usage limit", Provider: activeProvider()}, false)
	rv.mu.Lock()
	rc := rv.Recovery
	rv.mu.Unlock()
	if rc == nil || !strings.Contains(rc.Done, "3 of 4 verifier checks kept") || !strings.Contains(rc.Done, "only the 1 left") {
		t.Fatalf("recovery: %+v", rc)
	}
}

// Resume now on a review paused at the usage limit tries the model at once: neither prism's pause nor the last usage
// reading (whose old reset would keep the resume waiting in the queue) holds it, so a limit still in force answers
// with the provider's new time.
func TestResumeNowTriesAtOnce(t *testing.T) {
	hookEnv(t)
	t.Cleanup(func() { lastRL.Store(nil) })
	reset := time.Now().Add(30 * time.Minute)
	lastRL.Store(&RateLimit{FiveHour: 0.99, ResetsAt: reset.Unix()})
	setPause("model:"+activeProvider(), reset, "usage limit reached")
	rv := &Review{ID: "acme-api-28-2", Status: "error", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 28}, Trigger: &Trigger{Source: "github"}}
	putReview(t, rv)
	reviewEnded(rv, &ModelError{Class: "usage_limit", Msg: "limit", Provider: activeProvider()}, false)
	if why, _ := (&Review{Trigger: &Trigger{Source: "github"}}).pausedAtTurn(); why == "" {
		t.Fatal("not paused before Resume now")
	}
	launched := make(chan string, 1)
	old := resumeLaunch
	t.Cleanup(func() { resumeLaunch = old })
	resumeLaunch = func(base *Review, _ *Trigger) (*Review, error) {
		why, _ := (&Review{Trigger: &Trigger{Source: "github"}}).pausedAtTurn()
		launched <- why
		return nil, errors.New("stop here")
	}
	if err := retryWork("review:" + rv.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case why := <-launched:
		if why != "" {
			t.Fatalf("the resume would wait: %q", why)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Resume now didn't start the resume")
	}
}

// Undo restores the version the page named, never a newer one saved since (a keep in the chat): that is a 409. Undoing
// a kept dreaming item marks it undone and frees its key, so a later night may ask about it again.
func TestUndoNamesItsVersion(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	putRules("acme", "api", "- Before the retire.\n")
	if _, err := changeRules("acme/api", ruleMeta{Source: srcDream + ":retire", Note: "Dreaming: Retire outdated learnings"},
		func(string) (string, error) { return "- Old rule.\n", nil }); err != nil {
		t.Fatal(err)
	}
	shown := ruleVersions("acme", "api")[0].ID
	m, err := appendLearnChat("acme", "api", LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Text: "Dreaming", Source: "dream",
		Proposal: &RuleProposal{Status: "pending", From: "dreaming", PerItem: true, Changes: []RuleChange{{Op: "add", Key: "habits:k1", Text: "Prefer errors.Is.", Status: "pending"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+m.ID, `{"action":"apply","changes":[{"i":0}]}`, tok); w.Code != 200 {
		t.Fatalf("keep: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/dream/acme/api/restore", fmt.Sprintf(`{"version":%d}`, shown), tok); w.Code != 409 || !strings.Contains(rulesOf("acme", "api"), "errors.Is") {
		t.Fatalf("undo of a version no longer the newest: %d %s", w.Code, w.Body)
	}
	newest := ruleVersions("acme", "api")[0]
	if !strings.HasPrefix(newest.Note, keptNote) {
		t.Fatalf("newest version: %+v", newest)
	}
	if w := do(t, h, "POST", "/api/dream/acme/api/restore", fmt.Sprintf(`{"version":%d}`, newest.ID), tok); w.Code != 200 || strings.Contains(rulesOf("acme", "api"), "errors.Is") {
		t.Fatalf("undo of the keep: %d %s\n%s", w.Code, w.Body, rulesOf("acme", "api"))
	}
	c := loadLearnChat("acme", "api")[0].Proposal.Changes[0]
	if c.Status != "undone" || dreamKeys(learnThread("acme", "api"))["habits:k1"] {
		t.Fatalf("after the undo: %+v", c)
	}
}

// A night that changes no rule leaves the rules byte for byte: a person's edited= and a source with spaces ("from
// dreaming over PRs 11,12") survive the parse and render, so no spurious version is saved and Undo stays on the last
// real change.
func TestLearningsKeepEditedAndSources(t *testing.T) {
	text := "# notes\n- Check rowCount. <!-- from https://x/pull/3 at=2026-12-01T00:00:00Z edited=2026-12-21T19:58:26+05:30 -->\n" +
		"- Use `db.tx`. <!-- from dreaming over PRs 11,12 fp=aaaaaaaaaaaa cat=bug at=2026-12-02T00:00:00Z origin=dream -->\n" +
		"- Two sources. <!-- from learnings chat; from repository chat, 2026-12-01 at=2026-12-03T00:00:00Z -->\n"
	d := parseLearnings(text)
	if got := d.render(d.items); got != text {
		t.Fatalf("round trip:\n%s\nwant:\n%s", got, text)
	}
	if s := d.items[1].Sources; len(s) != 1 || s[0] != "dreaming over PRs 11,12" {
		t.Fatalf("sources: %q", s)
	}
}

// A push that changes only a file the code graph never reads (NOTES.md) changes nothing the description reads: it
// is not counted toward the share of files changed, so no model call refreshes the description.
func TestDescriptionIgnoresFilesOutsideTheGraph(t *testing.T) {
	authServer(t)
	auth := newFixRepo(t, authFiles())
	useFixtures(t, map[string]*fixRepo{"acme/auth": auth})
	mustBuild(t, "acme/auth", graphOpts{Reason: "first build"})
	auth.commit(map[string]string{"NOTES.md": "# notes\n"})
	res := mustBuild(t, "acme/auth", graphOpts{Reason: "merge of #3"})
	if res.State.Mode != "incremental" || res.Delta.Changed != 0 {
		t.Fatalf("a notes-only push: %+v %+v", res.State, res.Delta)
	}
	if ok, why := descDecision(res.Delta, &RepoIndex{IndexedAt: time.Now().Format(time.RFC3339)}, nil, time.Now()); ok {
		t.Fatalf("refreshed: %s", why)
	}
}

// Leftovers of the audit, each with the case it was about:
//   - a review body over GitHub's size keeps the outbox's marker on its last line (a retry finds the post);
//   - a person's text posted as prism has no live @mention and no HTML comment, and a finding outside the diff
//     carries its summary marker in the body (a retry after a lost answer doesn't post it twice);
//   - a link to a model's path with ".." is not drawn (it would point at another repository);
//   - a same-change suggestion already set aside can't be bypassed twice.
func TestPostingLeftovers(t *testing.T) {
	hookEnv(t)
	big := strings.Repeat("x", 70000) + "\n" + reviewMarker("acme-api-1-1")
	if m := reviewIDMarker.FindStringSubmatch(fitReviewBody(big)); m == nil || m[1] != "acme-api-1-1" {
		t.Fatal("the outbox marker was cut off a long body")
	}
	byID := map[string]*Finding{
		"f1": {ID: "f1", Fingerprint: "aaaaaaaaaaaa", InDiff: true, Path: "a.go", Line: 3},
		"f2": {ID: "f2", Fingerprint: "bbbbbbbbbbbb", Path: "b.go", Line: 9},
	}
	body, cs, err := reviewComments(byID, map[string]string{"f1": "cc @acme/security and @alice <!-- hidden -->", "f2": "outside @bob"}, "Summary")
	if err != nil || len(cs) != 1 {
		t.Fatalf("comments: %v %v", cs, err)
	}
	c := cs[0]["body"].(string)
	if strings.Contains(c, "@alice") || strings.Contains(c, "@acme/security") || strings.Contains(c, "hidden") || !strings.Contains(c, "prism:fp=aaaaaaaaaaaa") {
		t.Fatalf("inline comment: %q", c)
	}
	if strings.Contains(body, "@bob") || !strings.Contains(body, "prism:sfp=bbbbbbbbbbbb:v") {
		t.Fatalf("body: %q", body)
	}
	if u := githubLine("acme/billing", "../../evil-org/lookalike/x.go", 3); u != "" {
		t.Fatalf("a dot-dot path linked: %s", u)
	}
	if u := githubLine("acme/billing", "pkg/x.go", 3); u != "https://github.com/acme/billing/blob/HEAD/pkg/x.go#L3" {
		t.Fatalf("a plain path: %s", u)
	}
	rv := &Review{ID: "acme-api-5-1", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 5},
		SameChange: []*SameChange{{ID: "s1", Fingerprint: "cccccccccccc", Outcome: "dismissed"}}}
	putReview(t, rv)
	if err := bypassSameChange(rv, "s1", true, &FindingNote{By: "a"}, ""); err == nil || !strings.Contains(err.Error(), "already set aside") {
		t.Fatalf("a second bypass: %v", err)
	}
}

// A link checked from both of its listed repositories counts one stale night a night, not two.
func TestLinkFlaggedOncePerNight(t *testing.T) {
	hookEnv(t)
	var id int64
	if err := dbScan(`INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/api', 'acme/web', 'interface', 'active') RETURNING id`, nil, &id); err != nil {
		t.Fatal(err)
	}
	nights := func() (n int) { dbScan(`SELECT stale_nights FROM repo_edges WHERE id = $1`, []any{id}, &n); return n }
	for _, repo := range []string{"api", "web"} {
		dc := newDreamCtx("acme", repo, dreamPasses["links"], dreamRun{Trigger: "nightly", Night: "2026-12-20"})
		if err := dc.FlagLink(id, "the route is gone"); err != nil {
			t.Fatal(err)
		}
	}
	if n := nights(); n != 1 {
		t.Fatalf("one night, both sides: %d stale nights", n)
	}
	dc := newDreamCtx("acme", "api", dreamPasses["links"], dreamRun{Trigger: "nightly", Night: "2026-12-21"})
	dc.FlagLink(id, "the route is gone")
	if n := nights(); n != 2 {
		t.Fatalf("the next night: %d stale nights", n)
	}
}

// A retried on-merge dreaming step of a repository removed since ends its work row, instead of leaving it "running"
// for restarts to count as crashes.
func TestDreamMergeRetryOfUnlistedRepoEnds(t *testing.T) {
	hookEnv(t)
	target := "dream acme/gone#merge"
	workFailed("job", target, "Dreaming on merge", &ModelError{Class: "transient", Msg: "http 502"})
	if err := dbExec(`UPDATE work SET status = 'running' WHERE id = $1`, workID("job", target)); err != nil {
		t.Fatal(err)
	}
	runDreamMergeParts("acme", "gone", "merge of #4", false)
	if w, _ := getWork(workID("job", target)); w.Status != "done" {
		t.Fatalf("the work row: %s", w.Status)
	}
}

// postMore's "an earlier press landed" check can't read the pull request's reviews: it claims none of the comments
// as this review's posts (never a second "posted" decision).
func TestLostOwnPostsFailsClosed(t *testing.T) {
	hookEnv(t)
	rv := &Review{ID: "acme-api-6-1", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 6}, Findings: []*Finding{{ID: "f1", Fingerprint: "aaaaaaaaaaaa"}}}
	cands := map[string]string{"f1": "text"}
	if err := dbExec(`ALTER TABLE reviews RENAME TO reviews_gone`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbExec(`ALTER TABLE reviews_gone RENAME TO reviews`) })
	lostOwnPosts(rv, cands)
	if len(cands) != 0 {
		t.Fatalf("claimed on a database error: %v", cands)
	}
}

// A Bypass reply whose answer GitHub lost (a timeout) is found in the thread: the person's second press doesn't post
// it again.
func TestBypassReplyLandedAfterTimeout(t *testing.T) {
	hookEnv(t)
	oldT, oldL := fetchThreads, prismLogin
	t.Cleanup(func() { fetchThreads, prismLogin = oldT, oldL })
	prismLogin = func() string { return "prism-bot[bot]" }
	body := replyBody("**Bypassed: Accepted risk.** fine here", "aaaaaaaaaaaa")
	th := ghThread{ID: "T1"}
	th.Comments.Nodes = []ghThreadComment{{DatabaseID: 7, Body: "Finding\n\n<!-- prism:fp=aaaaaaaaaaaa -->"}, {DatabaseID: 8, Body: body}}
	th.Comments.Nodes[0].Author.Login, th.Comments.Nodes[1].Author.Login = "prism-bot", "prism-bot"
	fetchThreads = func(string, string, int) (prThreads, error) {
		return prThreads{State: "OPEN", Threads: []ghThread{th}}, nil
	}
	pr := PRInfo{Owner: "acme", Repo: "api", Number: 7}
	if !replyLanded(pr, "aaaaaaaaaaaa", 7, body) {
		t.Fatal("the landed reply wasn't found")
	}
	if replyLanded(pr, "aaaaaaaaaaaa", 7, replyBody("**Bypassed: Not applicable.**", "aaaaaaaaaaaa")) {
		t.Fatal("another reply counted as this one")
	}
}
