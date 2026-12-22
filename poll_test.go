package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// pollTestClock stubs the polls' clock, sleep and jitter: the clock reads *now, sleeps are recorded, not slept.
type pollTestClock struct {
	mu     sync.Mutex
	now    time.Time
	slept  []time.Duration
	jitter float64
}

func (c *pollTestClock) set(t time.Time) { c.mu.Lock(); c.now = t; c.mu.Unlock() }

func (c *pollTestClock) sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.slept)
}

func stubPollClock(t *testing.T, start time.Time) *pollTestClock {
	t.Helper()
	c := &pollTestClock{now: start, jitter: 0.5}
	oldC, oldS, oldJ := pollClock, pollSleep, pollJitter
	pollClock = func() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
	pollSleep = func(d time.Duration) { c.mu.Lock(); c.slept = append(c.slept, d); c.mu.Unlock() }
	pollJitter = func() float64 { c.mu.Lock(); defer c.mu.Unlock(); return c.jitter }
	resetPolls()
	t.Cleanup(func() { pollClock, pollSleep, pollJitter = oldC, oldS, oldJ; resetPolls() })
	return c
}

// A delivery makes its repository's webhook live only once its signature checks out; an organization's ping counts
// for every repository of that organization; and liveness is written at most once a minute.
func TestWebhookLiveness(t *testing.T) {
	h, secret, _ := hookEnv(t)
	clock := stubPollClock(t, time.Now().Truncate(time.Second))
	pr := `{"action":"labeled","repository":{"full_name":"Acme/API"},"sender":{"login":"dev"},"pull_request":{"number":7,"state":"open"}}`

	// a bad signature records nothing
	if w := do(t, h, "POST", "/hooks/github", pr, map[string]string{"X-GitHub-Event": "pull_request", "X-GitHub-Delivery": "x1", "X-Hub-Signature-256": sign("wrong", pr)}); w.Code != 401 {
		t.Fatalf("bad signature: %d", w.Code)
	}
	if webhookLive("acme", "api") || !webhookLastAt("acme", "api").IsZero() {
		t.Fatal("an unsigned delivery made the webhook live")
	}
	// a signed one does, whatever the event (the name is lowercased)
	if code, _ := ghEvent(t, h, secret, "pull_request", pr); code != 200 {
		t.Fatalf("signed delivery: %d", code)
	}
	first := clock.now
	if got := webhookLastAt("acme", "api"); !got.Equal(first) || !webhookLive("acme", "api") {
		t.Fatalf("liveness after a signed delivery: %v", got)
	}
	// throttled: a delivery 30 seconds later writes nothing, one a minute later does
	clock.set(first.Add(30 * time.Second))
	ghEvent(t, h, secret, "pull_request", pr)
	if got := webhookLastAt("acme", "api"); !got.Equal(first) {
		t.Fatalf("written again within a minute: %v", got)
	}
	clock.set(first.Add(61 * time.Second))
	ghEvent(t, h, secret, "pull_request", pr)
	if got := webhookLastAt("acme", "api"); !got.Equal(first.Add(61 * time.Second)) {
		t.Fatalf("not written after a minute: %v", got)
	}
	// 24 hours without a delivery: not live any more
	clock.set(first.Add(61*time.Second + webhookLiveFor))
	if webhookLive("acme", "api") {
		t.Fatal("still live after 24 hours")
	}
	// an unlisted repository is never recorded
	ghEvent(t, h, secret, "pull_request", strings.Replace(pr, "Acme/API", "evil/repo", 1))
	if !webhookLastAt("evil", "repo").IsZero() {
		t.Fatal("an unlisted repository was recorded")
	}
	// a repository webhook's ping names its repository
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "POST", "/api/repos", `{"repo":"acme/web"}`, tok)
	do(t, h, "POST", "/api/repos", `{"repo":"other/svc"}`, tok)
	ghEvent(t, h, secret, "ping", `{"zen":"hi","hook":{"type":"Repository"},"repository":{"full_name":"other/svc"}}`)
	if !webhookLive("other", "svc") || webhookLive("acme", "web") {
		t.Fatal("a repository ping")
	}
	// an organization's ping names no repository: it counts for each listed repository of the organization
	ghEvent(t, h, secret, "ping", `{"zen":"hi","hook":{"type":"Organization"},"organization":{"login":"ACME"}}`)
	if !webhookLive("acme", "web") || !webhookLive("acme", "api") {
		t.Fatal("an organization's ping didn't count for its repositories")
	}
	// the repositories' view says so
	var rs []struct {
		Repo               string  `json:"repo"`
		WebhookLastAt      *string `json:"webhook_last_at"`
		WebhookLive        bool    `json:"webhook_live"`
		MentionPollMinutes int     `json:"mention_poll_minutes"`
	}
	json.Unmarshal(do(t, h, "GET", "/api/repos", "", tok).Body.Bytes(), &rs)
	for _, r := range rs {
		if !r.WebhookLive || r.WebhookLastAt == nil || r.MentionPollMinutes != 5 {
			t.Errorf("%s: live %v at %v every %d", r.Repo, r.WebhookLive, r.WebhookLastAt, r.MentionPollMinutes)
		}
	}
	// and an event from an organization's webhook for any repository keeps the organization live
	clock.set(clock.now.Add(2 * webhookLiveFor))
	body := strings.Replace(pr, "Acme/API", "acme/unlisted", 1)
	w := do(t, h, "POST", "/hooks/github", body, map[string]string{"X-GitHub-Event": "pull_request", "X-GitHub-Delivery": "org1",
		"X-GitHub-Hook-Installation-Target-Type": "organization", "X-Hub-Signature-256": sign(secret, body)})
	if w.Code != 200 || !webhookLive("acme", "web") || webhookLive("other", "svc") {
		t.Fatalf("an organization webhook's event: %d", w.Code)
	}
}

// The watcher's pass: a repository without a live webhook is polled every pass; one with a live webhook is swept
// once after start and then every 6 hours. Repositories are spread across the interval with jitter.
func TestWatchPassGatedByLiveness(t *testing.T) {
	testHome(t)
	start := time.Now().Truncate(time.Second)
	clock := stubPollClock(t, start)
	updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "acme/live", LearnMerged: true}, {Repo: "acme/quiet", LearnMerged: true}}
	})
	var mu sync.Mutex
	var asked []string
	old := recentlyMerged
	recentlyMerged = func(o, n, _ string) ([]mergedPR, error) {
		mu.Lock()
		asked = append(asked, o+"/"+n)
		mu.Unlock()
		return nil, nil
	}
	t.Cleanup(func() { recentlyMerged = old })
	pass := func() []string {
		mu.Lock()
		asked = nil
		mu.Unlock()
		watchPass()
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
	noteWebhook("acme/live")

	if got := pass(); !slices.Equal(got, []string{"acme/live", "acme/quiet"}) {
		t.Fatalf("first pass after start (the sweep): %v", got)
	}
	// spread across 15 minutes: two repositories, 7.5 minutes each, jitter 0.5 is no change
	if s := clock.sleeps(); len(s) != 2 || s[0] != watchEvery/2 || s[1] != watchEvery/2 {
		t.Fatalf("gaps: %v", s)
	}
	for _, after := range []time.Duration{15 * time.Minute, 3 * time.Hour, 5*time.Hour + 59*time.Minute} {
		clock.set(start.Add(after))
		noteWebhook("acme/live") // the webhook keeps delivering
		if got := pass(); !slices.Equal(got, []string{"acme/quiet"}) {
			t.Fatalf("pass at +%v: %v", after, got)
		}
	}
	clock.set(start.Add(6 * time.Hour))
	if got := pass(); !slices.Equal(got, []string{"acme/live", "acme/quiet"}) {
		t.Fatalf("the 6-hour sweep: %v", got)
	}
	clock.set(start.Add(6*time.Hour + 15*time.Minute))
	if got := pass(); !slices.Equal(got, []string{"acme/quiet"}) {
		t.Fatalf("after the sweep: %v", got)
	}
	// the webhook went quiet for a day: polled every pass again
	clock.set(start.Add(6*time.Hour + 15*time.Minute + webhookLiveFor))
	for i := 0; i < 2; i++ {
		clock.set(clock.now.Add(15 * time.Minute))
		if got := pass(); !slices.Equal(got, []string{"acme/live", "acme/quiet"}) {
			t.Fatalf("quiet webhook, pass %d: %v", i, got)
		}
	}
}

func TestStaggerGapsJitter(t *testing.T) {
	clock := stubPollClock(t, time.Now())
	for _, tc := range []struct {
		jitter float64
		want   time.Duration
	}{{0, 90 * time.Second}, {0.5, 100 * time.Second}, {1, 110 * time.Second}} {
		clock.jitter = tc.jitter
		gaps := staggerGaps(3, 300*time.Second)
		if len(gaps) != 3 {
			t.Fatalf("%d gaps", len(gaps))
		}
		for _, g := range gaps {
			if g != tc.want {
				t.Errorf("jitter %v: gap %v, want %v", tc.jitter, g, tc.want)
			}
		}
	}
	if len(staggerGaps(0, time.Minute)) != 0 {
		t.Error("gaps for no repositories")
	}
}

func TestMentionPollEveryEnv(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 5 * time.Minute, "x": 5 * time.Minute, "1": 2 * time.Minute, "0": 2 * time.Minute,
		"-3": 2 * time.Minute, "2": 2 * time.Minute, "10": 10 * time.Minute, "60": time.Hour, "240": time.Hour} {
		t.Setenv("PRISM_MENTION_POLL_MINUTES", v)
		if got := mentionPollEvery(); got != want {
			t.Errorf("PRISM_MENTION_POLL_MINUTES=%q: %v, want %v", v, got, want)
		}
	}
}

// The rate-limit guard: under 20% of the limit left, polling pauses until the reset; GitHub's Retry-After and
// secondary limits pause it too.
func TestRateGuardPausesPolling(t *testing.T) {
	testHome(t)
	start := time.Now().Truncate(time.Second)
	clock := stubPollClock(t, start)
	updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "acme/api", LearnMerged: true}} })
	n := 0
	old := recentlyMerged
	recentlyMerged = func(o, nm, _ string) ([]mergedPR, error) { n++; return nil, nil }
	t.Cleanup(func() { recentlyMerged = old })
	hdr := func(rem int, reset time.Time, res string) http.Header {
		h := http.Header{}
		h.Set("X-RateLimit-Limit", "5000")
		h.Set("X-RateLimit-Remaining", fmt.Sprint(rem))
		h.Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		h.Set("X-RateLimit-Resource", res)
		return h
	}
	noteRate(200, hdr(1001, start.Add(30*time.Minute), "core"), nil) // just over 20%
	if p, _ := pollPaused(); p {
		t.Fatal("paused with 20% left")
	}
	noteRate(200, hdr(999, start.Add(30*time.Minute), "graphql"), nil)
	if p, until := pollPaused(); !p || !until.Equal(start.Add(30*time.Minute)) {
		t.Fatalf("not paused under 20%%: %v %v", p, until)
	}
	watchPass()
	if n != 0 {
		t.Fatal("the pass polled while paused")
	}
	clock.set(start.Add(31 * time.Minute)) // after the reset
	watchPass()
	if n != 1 {
		t.Fatalf("the pass didn't resume after the reset: %d", n)
	}
	// Retry-After
	noteRate(403, http.Header{"Retry-After": []string{"120"}}, []byte(`{"message":"slow down"}`))
	if p, until := pollPaused(); !p || !until.Equal(clock.now.Add(2*time.Minute)) {
		t.Fatalf("Retry-After: %v %v", p, until)
	}
	clock.set(clock.now.Add(2 * time.Minute))
	if p, _ := pollPaused(); p {
		t.Fatal("still paused after Retry-After")
	}
	// a secondary limit without Retry-After backs off, doubling from one pause to the next (requests in flight that
	// hit it during the pause add no step)
	noteRate(403, http.Header{}, []byte(`{"message":"You have exceeded a secondary rate limit"}`))
	_, u1 := pollPaused()
	noteRate(403, http.Header{}, []byte(`{"message":"You have exceeded a secondary rate limit"}`))
	if _, again := pollPaused(); !u1.Equal(clock.now.Add(time.Minute)) || !again.Equal(u1) {
		t.Fatalf("backoff: %v, then %v during the pause", u1.Sub(clock.now), again.Sub(clock.now))
	}
	clock.set(u1)
	noteRate(403, http.Header{}, []byte(`{"message":"You have exceeded a secondary rate limit"}`))
	if _, u2 := pollPaused(); !u2.Equal(clock.now.Add(2 * time.Minute)) {
		t.Fatalf("the next pause: %v", u2.Sub(clock.now))
	}
	// a plain 403 (no permission) is no reason to stop
	resetRate()
	noteRate(403, http.Header{}, []byte(`{"message":"Resource not accessible by integration"}`))
	if p, _ := pollPaused(); p {
		t.Fatal("paused on a permission 403")
	}
}

// A conditional GET: GitHub's 304 is "no change", and the last answer is read again.
func TestGetCondNotModified(t *testing.T) {
	testHome(t)
	resetPolls()
	etags.reset()
	var mu sync.Mutex
	full, cond := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("If-None-Match") == `W/"v1"` {
			cond++
			w.WriteHeader(304)
			return
		}
		full++
		w.Header().Set("ETag", `W/"v1"`)
		fmt.Fprint(w, `[{"number":3,"updated_at":"2026-12-01T10:00:00Z"}]`)
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })
	changed, top, err := openPRActivity("acme", "api")
	if err != nil || !changed || top.Format(time.RFC3339) != "2026-12-01T10:00:00Z" {
		t.Fatalf("first: %v %v %v", changed, top, err)
	}
	changed, top, err = openPRActivity("acme", "api")
	if err != nil || changed || top.Format(time.RFC3339) != "2026-12-01T10:00:00Z" || full != 1 || cond != 1 {
		t.Fatalf("304: changed %v top %v err %v (%d full, %d conditional)", changed, top, err, full, cond)
	}
}

// fakePollGitHub is a GitHub for the @prism-bot poll: the open PR list (with ETags) and the GraphQL comments query.
type fakePollGitHub struct {
	mu      sync.Mutex
	prs     []map[string]any // GraphQL pullRequests nodes
	more    []map[string]any // a second page of them, when set
	top     time.Time        // updated_at of the open PR updated last
	lists   int              // REST list requests answered in full
	notMod  int              // answered 304
	graphql int
}

func (f *fakePollGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/repos/acme/api/pulls"):
		tag := fmt.Sprintf(`W/"%d"`, f.top.Unix())
		if r.Header.Get("If-None-Match") == tag {
			f.notMod++
			w.WriteHeader(304)
			return
		}
		f.lists++
		w.Header().Set("ETag", tag)
		fmt.Fprintf(w, `[{"number":9,"updated_at":%q}]`, f.top.UTC().Format(time.RFC3339))
	case r.Method == "POST" && r.URL.Path == "/graphql":
		f.graphql++
		var q struct {
			Variables struct {
				After string `json:"after"`
			} `json:"variables"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		nodes, page := f.prs, map[string]any{"hasNextPage": len(f.more) > 0, "endCursor": "p2"}
		if q.Variables.After == "p2" {
			nodes, page = f.more, map[string]any{"hasNextPage": false}
		}
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4990")
		w.Header().Set("X-RateLimit-Resource", "graphql")
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"rateLimit":  map[string]any{"limit": 5000, "remaining": 4990, "resetAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "cost": 7},
			"repository": map[string]any{"pullRequests": map[string]any{"nodes": nodes, "pageInfo": page}}}})
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), 500)
	}
}

func pollIssueComment(id int64, login, typ, body string, at time.Time) map[string]any {
	return map[string]any{"databaseId": id, "body": body, "url": fmt.Sprintf("https://github.com/acme/api/pull/9#issuecomment-%d", id),
		"createdAt": at.UTC().Format(time.RFC3339), "author": map[string]any{"login": login, "__typename": typ}}
}

func pollReviewComment(id int64, login, body string, at time.Time) map[string]any {
	c := pollIssueComment(id, login, "User", body, at)
	c["url"] = fmt.Sprintf("https://github.com/acme/api/pull/9#discussion_r%d", id)
	c["path"], c["line"], c["startLine"], c["diffHunk"], c["replyTo"] = "a.go", 12, 10, "@@ -8,5 +8,5 @@", map[string]any{"databaseId": 50}
	return c
}

// The @prism-bot poll for a repository without a webhook: one request per repository and tick, only comments after the
// cursor (persisted; the first look starts it at now), the webhook's own rules, one answer per comment across the
// webhook, the poll and a restart, and nothing at all for a repository whose webhook is live.
func TestMentionPoll(t *testing.T) {
	c, send := mentionEnv(t) // acme/api listed with on-demand on; prism posts as prism-bot; maintainer can write
	t0 := time.Now().Truncate(time.Second)
	clock := stubPollClock(t, t0)
	gh := &fakePollGitHub{top: t0.Add(-time.Hour)}
	srv := httptest.NewServer(http.HandlerFunc(gh.serve))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old; etags.reset() })
	etags.reset()
	cfg, _ := repoConfig("acme", "api")
	jobs := func() []int64 {
		c.mu.Lock()
		defer c.mu.Unlock()
		var ids []int64
		for _, j := range c.jobs {
			ids = append(ids, j.CommentID)
		}
		return ids
	}
	requests := func() int { gh.mu.Lock(); defer gh.mu.Unlock(); return gh.lists + gh.notMod + gh.graphql }

	// an old question is on the PR already
	gh.prs = []map[string]any{{"number": 9, "updatedAt": t0.Add(-time.Hour).UTC().Format(time.RFC3339),
		"comments": map[string]any{"nodes": []any{pollIssueComment(100, "maintainer", "User", "@prism-bot an old question", t0.Add(-time.Hour))}}}}

	// the first look asks nothing and starts the cursor at now
	if pollMentions(cfg) || requests() != 0 {
		t.Fatal("the first look reached GitHub")
	}
	if at, ok := mentionCursor("acme/api"); !ok || !at.Equal(t0) {
		t.Fatalf("cursor after the first look: %v %v", at, ok)
	}
	// nothing changed since: one request (the list), no comments read, the old question never answered
	clock.set(t0.Add(5 * time.Minute))
	pollMentions(cfg)
	if gh.lists != 1 || gh.graphql != 0 || len(jobs()) != 0 {
		t.Fatalf("no activity: %d lists, %d graphql, jobs %v", gh.lists, gh.graphql, jobs())
	}

	// new comments arrive
	at := t0.Add(6 * time.Minute)
	gh.mu.Lock()
	gh.top = at
	gh.prs = []map[string]any{{"number": 9, "updatedAt": at.UTC().Format(time.RFC3339),
		"comments": map[string]any{"nodes": []any{
			pollIssueComment(100, "maintainer", "User", "@prism-bot an old question", t0.Add(-time.Hour)),
			pollIssueComment(201, "maintainer", "User", "@prism-bot what does this change?", at),
			pollIssueComment(202, "stranger", "User", "@prism-bot answer me", at),
			pollIssueComment(203, "prism-bot", "User", "Type @prism-bot review to start one.\n\n<!-- prism:mention id=1 -->", at),
			pollIssueComment(204, "ci", "Bot", "@prism-bot lint", at),
			pollIssueComment(205, "maintainer", "User", "@prism-bot review quick", at),
			pollIssueComment(206, "maintainer", "User", "looks good", at),
		}},
		"reviewThreads": map[string]any{"nodes": []any{map[string]any{"diffSide": "RIGHT", "comments": map[string]any{"nodes": []any{
			pollReviewComment(301, "maintainer", "@prism-bot explain these lines", at)}}}}}}}
	gh.mu.Unlock()
	clock.set(t0.Add(10 * time.Minute))
	before := requests()
	pollMentions(cfg)
	if got := requests() - before; got != 2 || gh.graphql != 1 {
		t.Fatalf("a tick with activity sent %d requests (%d graphql), want the list and one GraphQL query", got, gh.graphql)
	}
	if got := jobs(); !slices.Equal(got, []int64{201, 301}) {
		t.Fatalf("questions answered: %v (want 201 and the thread's 301)", got)
	}
	c.mu.Lock()
	tj := c.jobs[1]
	c.mu.Unlock()
	if !tj.inThread() || tj.TopID != 50 || tj.Path != "a.go" || tj.Line != 12 || tj.Side != "RIGHT" || tj.By != "maintainer" || !strings.Contains(tj.URL, "discussion_r301") {
		t.Fatalf("thread job: %+v", tj)
	}
	if len(*c.reviews) != 1 || (*c.reviews)[0].Depth != "quick" || (*c.reviews)[0].Trigger.Source != "comment" {
		t.Fatalf("review command by poll: %+v", *c.reviews)
	}
	if at, _ := mentionCursor("acme/api"); !at.Equal(t0.Add(10*time.Minute - mentionOverlap)) {
		t.Fatalf("cursor after a read: %v", at)
	}

	// the next tick: nothing changed, GitHub answers 304 and nothing is read or answered again
	clock.set(t0.Add(15 * time.Minute))
	before = requests()
	pollMentions(cfg)
	if requests()-before != 1 || gh.notMod != 1 || len(jobs()) != 2 || len(*c.reviews) != 1 {
		t.Fatalf("an unchanged tick: %d requests, %d 304s, jobs %v", requests()-before, gh.notMod, jobs())
	}

	// a comment delivered by the webhook: the webhook is live, so the poll asks nothing
	code, body := send("issue_comment", issueCommentHook(207, "maintainer", "User", "@prism-bot and this?"))
	if code != 202 || len(jobs()) != 3 {
		t.Fatalf("webhook delivery: %d %s", code, body)
	}
	gh.mu.Lock()
	gh.top = t0.Add(16 * time.Minute)
	nodes := gh.prs[0]["comments"].(map[string]any)["nodes"].([]any)
	gh.prs[0]["comments"].(map[string]any)["nodes"] = append(nodes, pollIssueComment(207, "maintainer", "User", "@prism-bot and this?", t0.Add(16*time.Minute)))
	gh.prs[0]["updatedAt"] = t0.Add(16 * time.Minute).UTC().Format(time.RFC3339)
	gh.mu.Unlock()
	clock.set(t0.Add(20 * time.Minute))
	before = requests()
	if pollMentions(cfg) || requests() != before {
		t.Fatal("a repository with a live webhook was polled")
	}
	// the webhook goes quiet (24 hours); the poll, back on, sees the comment the webhook brought and doesn't answer it
	// again. The cursor followed the webhook, so the read starts where its deliveries did.
	clock.set(t0.Add(20*time.Minute + webhookLiveFor))
	pollMentions(cfg)
	if gh.graphql != 2 || !slices.Equal(jobs(), []int64{201, 301, 207}) {
		t.Fatalf("after the webhook went quiet: %d graphql, jobs %v", gh.graphql, jobs())
	}

	// a restart: memory is gone, the cursor and the answered comments are not
	seen.reset()
	mentionSeen.reset()
	etags.reset()
	resetPolls()
	if at, ok := mentionCursor("acme/api"); !ok || !at.After(t0) {
		t.Fatalf("cursor after a restart: %v %v", at, ok)
	}
	gh.mu.Lock()
	gh.top = clock.now.Add(-time.Minute)
	gh.prs[0]["updatedAt"] = gh.top.UTC().Format(time.RFC3339)
	gh.mu.Unlock()
	clock.set(t0.Add(25*time.Minute + webhookLiveFor))
	dbExec(`UPDATE mention_poll SET cursor_at = $1`, t0.Add(time.Minute)) // look back over everything since the start
	pollMentions(cfg)
	if !slices.Equal(jobs(), []int64{201, 301, 207}) || len(*c.reviews) != 1 {
		t.Fatalf("after a restart: jobs %v, %d reviews", jobs(), len(*c.reviews))
	}
	// and the webhook redelivering one is "already handled" after the restart too
	if _, body := send("issue_comment", issueCommentHook(201, "maintainer", "User", "@prism-bot what does this change?")); !strings.Contains(body, "already handled") {
		t.Fatalf("a redelivery after a restart: %s", body)
	}

	// more pull requests changed than one page holds: the next page is read too, not skipped by the cursor (the
	// webhook's redelivery above made it live again: a day later it is quiet)
	late := clock.now.Add(webhookLiveFor)
	gh.mu.Lock()
	gh.top = late
	gh.prs[0]["updatedAt"] = late.UTC().Format(time.RFC3339)
	gh.more = []map[string]any{{"number": 9, "updatedAt": late.Add(-time.Second).UTC().Format(time.RFC3339),
		"comments": map[string]any{"nodes": []any{pollIssueComment(208, "maintainer", "User", "@prism-bot on the second page?", late.Add(-time.Second))}}}}
	gh.mu.Unlock()
	clock.set(late.Add(5 * time.Minute))
	before = gh.graphql
	pollMentions(cfg)
	if gh.graphql-before != 2 || !slices.Contains(jobs(), 208) {
		t.Fatalf("a second page: %d graphql, jobs %v", gh.graphql-before, jobs())
	}
}

// A repository with on-demand off is never polled for @prism-bot; the pass spreads the polled ones across the interval.
func TestMentionPassStagger(t *testing.T) {
	testHome(t)
	clock := stubPollClock(t, time.Now().Truncate(time.Second))
	updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "acme/a", OnDemand: true}, {Repo: "acme/b", OnDemand: true}, {Repo: "acme/c"}, {Repo: "acme/live", OnDemand: true}}
	})
	noteWebhook("acme/live")
	var asked []string
	old := openPRActivity
	openPRActivity = func(o, n string) (bool, time.Time, error) {
		asked = append(asked, o+"/"+n)
		return false, time.Time{}, nil
	}
	t.Cleanup(func() { openPRActivity = old })
	mentionPass() // the first look at each starts its cursor
	if len(asked) != 0 {
		t.Fatalf("the first look asked: %v", asked)
	}
	clock.jitter = 0
	clock.set(clock.now.Add(5 * time.Minute))
	before := len(clock.sleeps())
	mentionPass()
	if !slices.Equal(asked, []string{"acme/a", "acme/b"}) {
		t.Fatalf("polled: %v", asked)
	}
	if s := clock.sleeps()[before:]; len(s) != 2 || s[0] != time.Duration(float64(5*time.Minute)/2*0.9) {
		t.Fatalf("gaps: %v", s)
	}
}

// The 30-day prune forgets handled comments, but never what must hold for as long as a pull request is open: a review
// command already handled, a comment a person edited, a summary a person edited.
func TestPruneHandledKeepsPermanentFacts(t *testing.T) {
	testHome(t)
	old := time.Now().AddDate(0, 0, -(handledKeepDays + 5))
	for _, k := range []string{"mention:acme/api:1", "review:acme/api:2"} {
		if err := dbExec(`INSERT INTO handled_comments (key, at) VALUES ($1, $2)`, k, old); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"issue_comment", "prism_edited", "summary_edited"} {
		if err := dbExec(`INSERT INTO hook_handled (kind, object, version, at) VALUES ($1, 'x', 'v', $2)`, kind, old); err != nil {
			t.Fatal(err)
		}
	}
	pruneHandled()
	var keys, kinds []string
	dbRows(`SELECT key FROM handled_comments ORDER BY key`, nil, func(r pgx.Rows) error {
		keys = append(keys, "")
		return r.Scan(&keys[len(keys)-1])
	})
	dbRows(`SELECT kind FROM hook_handled ORDER BY kind`, nil, func(r pgx.Rows) error {
		kinds = append(kinds, "")
		return r.Scan(&kinds[len(kinds)-1])
	})
	if strings.Join(keys, ",") != "review:acme/api:2" || strings.Join(kinds, ",") != "prism_edited,summary_edited" {
		t.Fatalf("after the prune: comments %v, events %v", keys, kinds)
	}
}

// A polled mention whose write access GitHub couldn't tell (503: not decided, nothing recorded) is read again on the
// next tick: the cursor stays before it and it isn't kept as seen.
func TestPolledMentionRetriedAfter503(t *testing.T) {
	c, _ := mentionEnv(t)
	t0 := time.Now().Truncate(time.Second)
	clock := stubPollClock(t, t0)
	gh := &fakePollGitHub{top: t0.Add(-time.Hour)}
	srv := httptest.NewServer(http.HandlerFunc(gh.serve))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old; etags.reset() })
	etags.reset()
	mentionRecheck.Delete("acme/api")
	cfg, _ := repoConfig("acme", "api")
	pollMentions(cfg) // the first look starts the cursor
	oldW := canWrite
	t.Cleanup(func() { canWrite = oldW })
	down := true
	canWrite = func(o, n, login string) (bool, error) {
		if down {
			return false, &APIError{Status: 502, Msg: "Bad Gateway"}
		}
		return login == "maintainer", nil
	}
	at := t0.Add(6 * time.Minute)
	gh.mu.Lock()
	gh.top = at
	gh.prs = []map[string]any{{"number": 9, "updatedAt": at.UTC().Format(time.RFC3339),
		"comments": map[string]any{"nodes": []any{pollIssueComment(401, "maintainer", "User", "@prism-bot what does this change?", at)}}}}
	gh.mu.Unlock()
	jobs := func() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.jobs) }
	clock.set(t0.Add(10 * time.Minute))
	pollMentions(cfg)
	if jobs() != 0 {
		t.Fatal("answered without knowing write access")
	}
	if cur, _ := mentionCursor("acme/api"); !cur.Before(at) {
		t.Fatalf("the cursor moved past the undecided comment: %v", cur)
	}
	down = false
	clock.set(t0.Add(15 * time.Minute)) // nothing changed on GitHub since: the recheck reads it all the same
	pollMentions(cfg)
	if jobs() != 1 {
		t.Fatalf("the comment wasn't handed on again: %d jobs", jobs())
	}
}

// A pull request with more review threads than the poll's query reads (prism posts one per finding): the rest are read
// from the REST lists, so a question in an older thread is still answered.
func TestMentionPollReadsPastTheQueryCaps(t *testing.T) {
	c, _ := mentionEnv(t)
	t0 := time.Now().Truncate(time.Second)
	clock := stubPollClock(t, t0)
	gh := &fakePollGitHub{top: t0.Add(-time.Hour)}
	srv := httptest.NewServer(http.HandlerFunc(gh.serve))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old; etags.reset() })
	etags.reset()
	mentionRecheck.Delete("acme/api")
	cfg, _ := repoConfig("acme", "api")
	pollMentions(cfg)
	at := t0.Add(6 * time.Minute)
	var asked []string
	oldRest := polledRest
	t.Cleanup(func() { polledRest = oldRest })
	polledRest = func(owner, name string, num int, lower time.Time, conv, threads, reviews bool) ([]polledItem, error) {
		asked = append(asked, fmt.Sprintf("%s/%s#%d conv=%v threads=%v reviews=%v", owner, name, num, conv, threads, reviews))
		var cm polledComment
		b, _ := json.Marshal(pollReviewComment(501, "maintainer", "@prism-bot is this really reachable?", at))
		json.Unmarshal(b, &cm)
		return []polledItem{{event: "pull_request_review_comment", c: cm, side: "RIGHT"}}, nil
	}
	gh.mu.Lock()
	gh.top = at
	gh.prs = []map[string]any{{"number": 9, "updatedAt": at.UTC().Format(time.RFC3339),
		"comments": map[string]any{"totalCount": 0, "nodes": []any{}},
		"reviewThreads": map[string]any{"totalCount": 25, "nodes": []any{map[string]any{"diffSide": "RIGHT",
			"comments": map[string]any{"totalCount": 1, "nodes": []any{pollReviewComment(301, "maintainer", "thanks", at)}}}}}}}
	gh.mu.Unlock()
	clock.set(t0.Add(10 * time.Minute))
	pollMentions(cfg)
	c.mu.Lock()
	n := len(c.jobs)
	var id int64
	if n > 0 {
		id = c.jobs[0].CommentID
	}
	c.mu.Unlock()
	if len(asked) != 1 || asked[0] != "acme/api#9 conv=false threads=true reviews=false" || n != 1 || id != 501 {
		t.Fatalf("REST reads %v, jobs %d (%d)", asked, n, id)
	}
}

// polledRest reads GitHub's REST lists into the poll's comments: a review comment with its thread, and a review body.
func TestPolledRestReadsLists(t *testing.T) {
	testHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/api/pulls/9/comments":
			fmt.Fprint(w, `[{"id":501,"body":"@prism-bot why?","html_url":"https://github.com/acme/api/pull/9#discussion_r501","created_at":"2026-12-01T10:00:00Z",
				"user":{"login":"maintainer","type":"User"},"path":"a.go","line":12,"start_line":null,"original_line":12,"diff_hunk":"@@","in_reply_to_id":50,"side":"RIGHT"}]`)
		case "/repos/acme/api/pulls/9/reviews":
			fmt.Fprint(w, `[{"id":601,"body":"@prism-bot and this?","html_url":"u","submitted_at":"2026-12-01T11:00:00Z","user":{"login":"ci","type":"Bot"}}]`)
		default:
			http.Error(w, "unexpected "+r.URL.String(), 500)
		}
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old; etags.reset() })
	items, err := polledRest("acme", "api", 9, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), false, true, true)
	if err != nil || len(items) != 2 {
		t.Fatalf("items %+v %v", items, err)
	}
	c, rv := items[0], items[1]
	if c.event != "pull_request_review_comment" || c.side != "RIGHT" || c.c.DatabaseID != 501 || c.c.Path != "a.go" || c.c.Line != 12 ||
		c.c.ReplyTo == nil || c.c.ReplyTo.DatabaseID != 50 || c.c.Author.Login != "maintainer" || c.c.CreatedAt.Hour() != 10 {
		t.Errorf("review comment: %+v", c)
	}
	if rv.event != "pull_request_review" || rv.c.DatabaseID != 601 || rv.c.Author.Typename != "Bot" || rv.c.CreatedAt.Hour() != 11 {
		t.Errorf("review: %+v", rv)
	}
}
