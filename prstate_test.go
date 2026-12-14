package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// prStateIs reads the recorded state of a PR, for assertions.
func prStateIs(t *testing.T, owner, name string, num int, want string) prStateRow {
	t.Helper()
	got := loadPRState(owner, name, num)
	if got.State != want {
		t.Fatalf("%s/%s#%d state %q, want %q", owner, name, num, got.State, want)
	}
	return got
}

// stubPRStates answers fetchPRStates from states (by "owner/name#num", GraphQL's OPEN | CLOSED | MERGED; a missing
// key is a PR GitHub doesn't have) and records every request.
type prStateCalls struct {
	mu    sync.Mutex
	calls []string // "owner/name:1,2,3"
	err   error
}

func stubPRStates(t *testing.T, states map[string]string) *prStateCalls {
	t.Helper()
	c := &prStateCalls{}
	old := fetchPRStates
	t.Cleanup(func() { fetchPRStates = old })
	fetchPRStates = func(owner, name string, nums []int) (map[int]ghPRState, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		var ns []string
		for _, n := range nums {
			ns = append(ns, fmt.Sprint(n))
		}
		c.calls = append(c.calls, repoKey(owner, name)+":"+strings.Join(ns, ","))
		if c.err != nil {
			return nil, c.err
		}
		out := map[int]ghPRState{}
		at := time.Now().UTC().Format(time.RFC3339) // it closed just now
		for _, n := range nums {
			if s, ok := states[fmt.Sprintf("%s#%d", repoKey(owner, name), n)]; ok {
				out[n] = ghPRState{State: s, MergedAt: at, ClosedAt: at}
			}
		}
		return out, nil
	}
	return c
}

func (c *prStateCalls) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

// unposted is a finished review nobody posted, held for a person.
func unposted(id, owner, name string, num int, created time.Time) *Review {
	return &Review{ID: id, Status: "done", Manual: true, CreatedAt: created.Format(time.RFC3339), created: created,
		PR: PRInfo{Owner: owner, Repo: name, Number: num, HeadSHA: "h"}, SummaryBody: "Summary",
		Findings: []*Finding{{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1}}}
}

func running(id, owner, name string, num int, created time.Time) *Review {
	return &Review{ID: id, Status: "running", CreatedAt: created.Format(time.RFC3339), created: created, cancel: func() {},
		PR: PRInfo{Owner: owner, Repo: name, Number: num}}
}

// setPRState records open, merged and closed, keeps the first close time, and a reopen clears it.
func TestSetPRStateAndReopen(t *testing.T) {
	testHome(t)
	if prev, err := setPRState("Acme", "API", 4, "open", "", time.Time{}); err != nil || prev != "" {
		t.Fatalf("first record: %q %v", prev, err)
	}
	if r := prStateIs(t, "acme", "api", 4, "open"); r.At == nil || time.Since(r.Checked) > time.Minute {
		t.Fatalf("open: %+v", r)
	}
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if prev, _ := setPRState("acme", "api", 4, "closed", "", t1); prev != "open" {
		t.Fatalf("prev %q", prev)
	}
	if prev, _ := setPRState("acme", "api", 4, "closed", "", t1.Add(time.Hour)); prev != "closed" {
		t.Fatalf("prev %q", prev)
	}
	if r := prStateIs(t, "acme", "api", 4, "closed"); r.At == nil || !r.At.Equal(t1) {
		t.Fatalf("closed at %v, want the first close %v", r.At, t1)
	}
	if _, err := setPRState("acme", "api", 4, "open", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	var closedAt, mergedAt *time.Time
	dbScan(`SELECT closed_at, merged_at FROM pull_requests WHERE repo = 'acme/api' AND number = 4`, nil, &closedAt, &mergedAt)
	if closedAt != nil || mergedAt != nil {
		t.Fatalf("reopened kept its close: %v %v", closedAt, mergedAt)
	}
	setPRState("acme", "api", 4, "merged", "", t1)
	if r := prStateIs(t, "acme", "api", 4, "merged"); r.At == nil || !r.At.Equal(t1) {
		t.Fatalf("merged at %v", r.At)
	}
	if _, err := setPRState("acme", "api", 4, "draft", "", time.Time{}); err == nil {
		t.Fatal("an unknown state was recorded")
	}
	// learning from a merge claims the same row without touching the state
	claimMerged("acme", "api", 4)
	finishMerged("acme", "api", 4)
	prStateIs(t, "acme", "api", 4, "merged")
}

// The webhook records closed, merged and reopened for a PR whose only review was never posted, and a merge stops a
// review still running for it.
func TestWebhookPRStateForUnpostedReview(t *testing.T) {
	h, secret, _ := hookEnv(t)
	oldW, oldL := watchHook, learnFromMerged
	t.Cleanup(func() { watchHook, learnFromMerged = oldW, oldL })
	watched := 0
	watchHook = func(string, ghHook) string { watched++; return "watching" }
	learned := make(chan int, 4)
	learnFromMerged = func(o, n string, num int, base string) (int, error) { learned <- num; return 0, nil }
	now := time.Now()
	putReview(t, unposted("u7", "acme", "api", 7, now.Add(-time.Hour)))
	putReview(t, unposted("u8", "acme", "api", 8, now.Add(-time.Hour)))
	run7 := running("r7", "acme", "api", 7, now.Add(-10*time.Minute))
	later := running("r7b", "acme", "api", 7, now.Add(time.Hour)) // started well after the merge: on purpose
	other := running("r9", "acme", "api", 9, now.Add(-10*time.Minute))
	for _, r := range []*Review{run7, later, other} {
		putReview(t, r)
	}
	hook := func(action string, num int, merged bool) string {
		_, body := ghEvent(t, h, secret, "pull_request", fmt.Sprintf(`{"action":%q,"repository":{"full_name":"acme/api"},"sender":{"login":"dev"},
			"pull_request":{"number":%d,"state":%q,"merged":%v,"merged_at":%q,"closed_at":%q,"base":{"ref":"main"}}}`, action, num,
			map[bool]string{true: "closed", false: "open"}[action == "closed"], merged, map[bool]string{true: now.UTC().Format(time.RFC3339)}[merged], now.UTC().Format(time.RFC3339)))
		return body
	}
	hook("closed", 7, true)
	if r := prStateIs(t, "acme", "api", 7, "merged"); r.At == nil {
		t.Fatal("no merge time")
	}
	if !run7.stopReq || run7.stopWhy != "Stopped: the pull request was merged" {
		t.Fatalf("running review not stopped on merge: %v %q", run7.stopReq, run7.stopWhy)
	}
	if later.stopReq || other.stopReq {
		t.Fatal("stopped a review started after the merge, or one of another PR")
	}
	if select1(learned) != 7 || watched != 1 {
		t.Fatalf("the watcher and learning from the merge no longer run: watched %d", watched)
	}
	hook("closed", 8, false)
	prStateIs(t, "acme", "api", 8, "closed")
	hook("reopened", 8, false)
	prStateIs(t, "acme", "api", 8, "open")
	// a PR of an unlisted repository is recorded only when prism reviewed it
	putReview(t, unposted("x1", "other", "web", 3, now))
	ghEvent(t, h, secret, "pull_request", `{"action":"closed","repository":{"full_name":"other/web"},"pull_request":{"number":3,"merged":false}}`)
	ghEvent(t, h, secret, "pull_request", `{"action":"closed","repository":{"full_name":"other/web"},"pull_request":{"number":4,"merged":false}}`)
	prStateIs(t, "other", "web", 3, "closed")
	prStateIs(t, "other", "web", 4, "")
}

func select1(ch chan int) int {
	select {
	case n := <-ch:
		return n
	case <-time.After(5 * time.Second):
		return 0
	}
}

// The poll asks one GraphQL request per repository, only for PRs with a review not posted yet or still running,
// from the last 90 days, whose state isn't recorded merged or closed; what it learns stops it asking again.
func TestPollPRStates(t *testing.T) {
	testHome(t)
	now := time.Now()
	put := func(r *Review) *Review { putReview(t, r); return r }
	put(unposted("a1", "acme", "api", 1, now.Add(-time.Hour)))      // asked
	r2 := put(running("a2", "acme", "api", 2, now.Add(-time.Hour))) // asked: running
	posted := unposted("a3", "acme", "api", 3, now.Add(-time.Hour))
	posted.Submitted = &Submitted{URL: "u", At: now.Format(time.RFC3339)}
	put(posted)                                                    // posted: not asked
	put(unposted("a4", "acme", "api", 4, now.AddDate(0, 0, -100))) // too old
	put(unposted("a5", "acme", "api", 5, now))                     // recorded merged
	setPRState("acme", "api", 5, "merged", "", time.Time{})
	put(unposted("a6", "acme", "api", 6, now)) // recorded closed
	setPRState("acme", "api", 6, "closed", "", time.Time{})
	put(unposted("a7", "acme", "api", 7, now)) // recorded open: asked
	setPRState("acme", "api", 7, "open", "", time.Time{})
	replay := unposted("a8", "acme", "api", 8, now)
	replay.Replay = true
	put(replay) // an eval replay is never posted
	failed := unposted("a9", "acme", "api", 9, now)
	failed.Status = "error"
	put(failed)                                  // failed: nothing to post
	put(unposted("a10", "acme", "api", 10, now)) // deleted on GitHub
	put(unposted("a1b", "acme", "api", 1, now))  // a second review of #1: still one alias
	put(unposted("w1", "Other", "Web", 1, now))  // another repository: its own request
	calls := stubPRStates(t, map[string]string{"acme/api#1": "MERGED", "acme/api#2": "CLOSED", "acme/api#7": "OPEN", "other/web#1": "OPEN"})
	pollPRStates()
	if got := calls.list(); !slices.Equal(got, []string{"acme/api:1,2,7,10", "other/web:1"}) {
		t.Fatalf("requests: %q", got)
	}
	prStateIs(t, "acme", "api", 1, "merged")
	prStateIs(t, "acme", "api", 2, "closed")
	prStateIs(t, "acme", "api", 7, "open")
	prStateIs(t, "acme", "api", 10, "") // nothing recorded for a PR GitHub doesn't have
	if !r2.stopReq || r2.stopWhy != "Stopped: the pull request was closed" {
		t.Fatalf("the running review of a closed PR wasn't stopped: %v %q", r2.stopReq, r2.stopWhy)
	}
	// merged and closed ones aren't asked again
	pollPRStates()
	if got := calls.list()[2:]; !slices.Equal(got, []string{"acme/api:7,10", "other/web:1"}) {
		t.Fatalf("second poll: %q", got)
	}
	// nothing to ask: no request
	testHome(t)
	before := len(calls.list())
	pollPRStates()
	if len(calls.list()) != before {
		t.Fatal("an empty poll reached GitHub")
	}
}

// More than 50 PRs in a repository are asked in requests of 50.
func TestPollPRStatesChunks(t *testing.T) {
	testHome(t)
	now := time.Now()
	for i := 1; i <= 120; i++ {
		putReview(t, unposted(fmt.Sprintf("c%d", i), "acme", "api", i, now))
	}
	calls := stubPRStates(t, map[string]string{})
	pollPRStates()
	got := calls.list()
	if len(got) != 3 {
		t.Fatalf("%d requests, want 3", len(got))
	}
	for i, want := range []int{50, 50, 20} {
		if n := len(strings.Split(strings.TrimPrefix(got[i], "acme/api:"), ",")); n != want {
			t.Errorf("request %d asked %d PRs, want %d", i, n, want)
		}
	}
	if q := prStatesQuery([]int{12, 34}); !strings.Contains(q, "pr12:pullRequest(number:12){state mergedAt closedAt baseRefName}") || !strings.Contains(q, "pr34:pullRequest(number:34)") {
		t.Fatalf("query: %s", q)
	}
}

// Posting a review of a merged or closed PR is refused with a 409, by a person and by prism; when GitHub can't
// answer, the recorded state decides.
func TestPostRefusedOnClosedPR(t *testing.T) {
	h, _, _ := hookEnv(t)
	posts := 0
	old := postReview
	t.Cleanup(func() { postReview = old })
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) {
		posts++
		return "https://github.com/acme/api/pull/3#review", nil
	}
	calls := stubPRStates(t, map[string]string{"acme/api#3": "MERGED", "acme/api#4": "CLOSED", "acme/api#5": "OPEN"})
	tok := map[string]string{"X-Token": "tok"}
	submit := func(id string) (int, string) {
		w := do(t, h, "POST", "/api/reviews/"+id+"/submit", `{"event":"COMMENT","body":"sum","comments":[{"finding_id":"f1","body":"Boom"}]}`, tok)
		return w.Code, w.Body.String()
	}
	now := time.Now()
	putReview(t, unposted("p3", "acme", "api", 3, now))
	putReview(t, unposted("p4", "acme", "api", 4, now))
	putReview(t, unposted("p5", "acme", "api", 5, now))
	if code, body := submit("p3"); code != 409 || !strings.Contains(body, "merged") || posts != 0 {
		t.Fatalf("merged: %d %s (%d posts)", code, body, posts)
	}
	if code, body := submit("p4"); code != 409 || !strings.Contains(body, "the pull request was closed; reopen it to post") || posts != 0 {
		t.Fatalf("closed: %d %s", code, body)
	}
	prStateIs(t, "acme", "api", 4, "closed")
	if code, body := submit("p5"); code != 200 || posts != 1 {
		t.Fatalf("open: %d %s", code, body)
	}
	if len(calls.list()) != 3 {
		t.Fatalf("the state wasn't read before each post: %q", calls.list())
	}
	// GitHub down: what was recorded decides
	calls.err = fmt.Errorf("GitHub 502")
	putReview(t, unposted("p4b", "acme", "api", 4, now))
	if code, _ := submit("p4b"); code != 409 || posts != 1 {
		t.Fatalf("recorded closed, GitHub down: %d", code)
	}
	calls.err = nil
	// prism's own post: refused too, neither posted nor settled, held for a person
	auto := unposted("p3auto", "acme", "api", 3, now)
	auto.Manual = false
	putReview(t, auto)
	autoPost(auto)
	if posts != 1 || auto.Submitted != nil || !auto.Manual || !strings.Contains(auto.PostError, "merged before prism posted") {
		t.Fatalf("auto-post on a merged PR: posts %d, %+v %v %q", posts, auto.Submitted, auto.Manual, auto.PostError)
	}
	// reopened: the held review is postable again
	stubPRStates(t, map[string]string{"acme/api#4": "OPEN"})
	if code, body := submit("p4"); code != 200 || posts != 2 {
		t.Fatalf("after reopening: %d %s", code, body)
	}
	prStateIs(t, "acme", "api", 4, "open")
}

// A PR closed without merging leaves prism's open comments as they are: only a merge marks them ignored.
func TestClosedWithoutMergeNotIgnored(t *testing.T) {
	hookEnv(t)
	rv := &Review{ID: "cw1", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
		PR:       PRInfo{Owner: "acme", Repo: "api", Number: 6, HeadSHA: "aaa"},
		Findings: []*Finding{{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Path: "a.js", Line: 10, InDiff: true, Outcome: "posted", Category: "bug", Severity: "high", Title: "t"}}}
	putReview(t, rv)
	updateSettings(func(s *Settings) { s.Repos[0].Watch = true })
	oldF, oldL := fetchThreads, prismLogin
	t.Cleanup(func() { fetchThreads, prismLogin = oldF, oldL })
	prismLogin = func() string { return "prism-bot" }
	fetchThreads = func(string, string, int) (prThreads, error) {
		return prThreads{State: "CLOSED", HeadSHA: "aaa", Threads: []ghThread{thread("aaaaaaaaaaaa", false, false)}}, nil
	}
	if n, err := watchPR("acme", "api", 6); err != nil || n != 0 {
		t.Fatalf("closed: %d changes, %v", n, err)
	}
	if rv.Findings[0].Outcome != "posted" {
		t.Fatalf("closed without merging marked the comment %q", rv.Findings[0].Outcome)
	}
	prStateIs(t, "acme", "api", 6, "closed")
	if len(watchTargets()) != 0 {
		t.Fatal("a closed PR is still watched")
	}
}

// A mention on a merged or closed PR is still answered, but prism doesn't change its code.
func TestMentionOnClosedPR(t *testing.T) {
	hookEnv(t)
	st := stubMention(t)
	base := fetchPRContext
	fetchPRContext = func(o, n string, num int) (*prContext, error) {
		pc, err := base(o, n, num)
		pc.PR.State, pc.PR.Merged = "closed", true
		return pc, err
	}
	if err := runMention(convoMention()); err != nil {
		t.Fatal(err)
	}
	if len(st.convo) != 1 || !strings.Contains(st.convo[0], "It is used in") {
		t.Fatalf("a question on a merged PR wasn't answered: %q", st.convo)
	}
	old := mentionChange
	t.Cleanup(func() { mentionChange = old })
	mentionChange = func(mentionJob, *mentionCtx, mentionOut) string {
		t.Fatal("changed the code of a merged PR")
		return ""
	}
	st.answer = `{"intent":"change","reply":"I would add a nil check.","change_request":"Add a nil check"}`
	if err := runMention(convoMention()); err != nil {
		t.Fatal(err)
	}
	if len(st.convo) != 2 || !strings.Contains(st.convo[1], "This pull request was merged, so prism won't change its code.") {
		t.Fatalf("change on a merged PR: %q", st.convo)
	}
	prStateIs(t, "acme", "api", 9, "merged") // what was read is recorded
	// closed without merging, known only from what was recorded
	fetchPRContext = base
	setPRState("acme", "api", 9, "closed", "", time.Time{})
	if err := runMention(convoMention()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.convo[2], "This pull request is closed, so prism won't change its code. Reopen it and ask again.") {
		t.Fatalf("change on a closed PR: %q", st.convo[2])
	}
}

// "@prism-bot review" on a merged or closed PR replies that it is closed instead of starting a review.
func TestReviewCommandOnClosedPR(t *testing.T) {
	h, secret, launched := hookEnv(t)
	var posted []string
	old := postIssueComment
	t.Cleanup(func() { postIssueComment = old })
	postIssueComment = func(_, _ string, num int, body string) error {
		posted = append(posted, fmt.Sprintf("%d|%s", num, body))
		return nil
	}
	calls := stubPRStates(t, map[string]string{"acme/api#9": "MERGED"})
	comment := func(id int, state string) string {
		return fmt.Sprintf(`{"action":"created","repository":{"full_name":"acme/api"},"issue":{"number":9,"state":%q,"pull_request":{"url":"x"}},
			"comment":{"id":%d,"body":"@prism-bot review","html_url":"https://github.com/acme/api/pull/9#issuecomment-%d","user":{"login":"maintainer","type":"User"}}}`, state, id, id)
	}
	code, body := ghEvent(t, h, secret, "issue_comment", comment(1, "closed"))
	if code != 200 || !strings.Contains(body, "not started: the pull request is merged") || len(*launched) != 0 {
		t.Fatalf("merged: %d %s (%d launched)", code, body, len(*launched))
	}
	if len(posted) != 1 || !strings.HasPrefix(posted[0], "9|") || !strings.Contains(posted[0], "This pull request was merged, so prism won't review it.") ||
		!strings.Contains(posted[0], "prism:mention") {
		t.Fatalf("reply: %q", posted)
	}
	prStateIs(t, "acme", "api", 9, "merged")
	// known merged: GitHub isn't asked again
	n := len(calls.list())
	ghEvent(t, h, secret, "issue_comment", comment(2, "closed"))
	if len(calls.list()) != n || len(posted) != 2 {
		t.Fatalf("asked GitHub again for a PR known merged: %q", calls.list())
	}
	// closed, recorded; the payload without a state: the record decides
	setPRState("acme", "api", 9, "closed", "", time.Time{})
	if _, body := ghEvent(t, h, secret, "issue_comment", comment(3, "")); !strings.Contains(body, "the pull request is closed") || !strings.Contains(posted[2], "Reopen it and ask again") {
		t.Fatalf("closed: %s %q", body, posted)
	}
	// reopened: the payload says open, and the review starts
	if code, body := ghEvent(t, h, secret, "issue_comment", comment(4, "open")); code != 202 || len(*launched) != 1 {
		t.Fatalf("open: %d %s", code, body)
	}
	prStateIs(t, "acme", "api", 9, "open")
}

// Every review in the list carries its PR's state, from the same queries however many reviews there are (the page
// and the tab counts); the detail too.
func TestReviewListPRStateOneQuery(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	now := time.Now()
	list := func() ([]map[string]any, int64) {
		before := dbQueries.Load()
		w := do(t, h, "GET", "/api/reviews", "", tok)
		n := dbQueries.Load() - before
		var out struct{ Items []map[string]any }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}
		return out.Items, n
	}
	putReview(t, unposted("l1", "acme", "api", 1, now.Add(-time.Minute)))
	_, one := list()
	for i, st := range []string{"open", "merged", "closed", "", "merged"} {
		putReview(t, unposted(fmt.Sprintf("l%d", i+2), "acme", "api", i+2, now.Add(time.Duration(i)*time.Second)))
		if st != "" {
			setPRState("acme", "api", i+2, st, "", time.Time{})
		}
	}
	out, six := list()
	if one != six || six > 2 {
		t.Fatalf("queries: %d for one review, %d for six", one, six)
	}
	got := map[string]string{}
	for _, c := range out {
		got[c["id"].(string)] = c["pr_state"].(string)
		if _, ok := c["pr_state_at"]; !ok {
			t.Fatalf("no pr_state_at: %v", c)
		}
	}
	want := map[string]string{"l1": "", "l2": "open", "l3": "merged", "l4": "closed", "l5": "", "l6": "merged"}
	for id, s := range want {
		if got[id] != s {
			t.Errorf("%s: pr_state %q, want %q", id, got[id], s)
		}
	}
	var d map[string]any
	json.Unmarshal(do(t, h, "GET", "/api/reviews/l3", "", tok).Body.Bytes(), &d)
	if d["pr_state"] != "merged" || d["pr_state_at"] == nil || d["id"] != "l3" || d["findings"] == nil {
		t.Fatalf("detail: %v %v", d["pr_state"], d["pr_state_at"])
	}
	json.Unmarshal(do(t, h, "GET", "/api/reviews/l1", "", tok).Body.Bytes(), &d)
	if d["pr_state"] != "" || d["pr_state_at"] != nil {
		t.Fatalf("unknown state: %v %v", d["pr_state"], d["pr_state_at"])
	}
}

// Opening a review reads its PR's state again in the background when the record is older than two minutes; a fresh
// record or a merged PR is not asked about.
func TestReviewPageRefreshesPRState(t *testing.T) {
	h := authServer(t)
	old := prStateRefresh
	t.Cleanup(func() { prStateRefresh = old })
	prStateRefresh = refreshPRStateIfStale
	calls := stubPRStates(t, map[string]string{"acme/api#1": "CLOSED", "acme/api#2": "MERGED"})
	putReview(t, unposted("j1", "acme", "api", 1, time.Now()))
	putReview(t, running("j2", "acme", "api", 2, time.Now()))
	get := func(id string) { do(t, h, "GET", "/api/reviews/"+id, "", map[string]string{"X-Token": "tok"}) }
	wait := func(num int, want string) {
		t.Helper()
		for i := 0; i < 200 && loadPRState("acme", "api", num).State != want; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		for i := 0; i < 200; i++ { // and the read is done
			if _, busy := refreshing.Load(fmt.Sprintf("acme/api#%d", num)); !busy {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		prStateIs(t, "acme", "api", num, want)
	}
	get("j1")
	wait(1, "closed")
	get("j1") // checked just now
	if got := calls.list(); len(got) != 1 {
		t.Fatalf("a fresh state was read again: %q", got)
	}
	dbExec(`UPDATE pull_requests SET checked_at = now() - interval '3 minutes'`)
	get("j1")
	wait(1, "closed")
	if len(calls.list()) != 2 {
		t.Fatalf("a stale state wasn't read again: %q", calls.list())
	}
	// the running review of a PR found merged this way is stopped
	j2 := getReview("j2")
	get("j2")
	wait(2, "merged")
	if !j2.stopReq || j2.stopWhy != "Stopped: the pull request was merged" {
		t.Fatalf("running review on a merged PR: %v %q", j2.stopReq, j2.stopWhy)
	}
	dbExec(`UPDATE pull_requests SET checked_at = now() - interval '3 minutes'`)
	n := len(calls.list())
	get("j2") // merged can't reopen
	time.Sleep(50 * time.Millisecond)
	if len(calls.list()) != n {
		t.Fatal("asked again about a merged PR")
	}
}

// The reason a review stopped for its PR's merge is what it ends with, not "Stopped by you".
func TestStopWithReason(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Review{ID: "s", Status: "running", cancel: cancel}
	if err := r.stopWith("Stopped: the pull request was merged"); err != nil || ctx.Err() == nil {
		t.Fatalf("not stopped: %v", err)
	}
	r.stopWith("") // a person pressing Stop afterwards doesn't replace the reason
	if r.stopWhy != "Stopped: the pull request was merged" {
		t.Fatalf("reason %q", r.stopWhy)
	}
}
