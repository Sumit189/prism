package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func thread(fp string, resolved, outdated bool, replies ...[2]string) ghThread {
	var t ghThread
	t.IsResolved, t.IsOutdated = resolved, outdated
	add := func(login, body string) {
		c := ghThreadComment{Body: body, URL: "https://github.com/c/" + login}
		c.Author.Login = login
		t.Comments.Nodes = append(t.Comments.Nodes, c)
	}
	add("prism-bot", "Null deref\n\n<!-- prism:fp="+fp+" sev=high cat=bug conf=0.90 -->") // as render.go ends a finding
	for _, r := range replies {
		add(r[0], r[1])
	}
	return t
}

func TestWatcherOutcomes(t *testing.T) {
	h, _, _ := hookEnv(t)
	_ = h
	rv := &Review{ID: "w1", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 5, HeadSHA: "aaa"}}
	fps := []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb", "cccccccccccc", "dddddddddddd", "eeeeeeeeeeee"}
	for i, fp := range fps {
		rv.Findings = append(rv.Findings, &Finding{ID: fmt.Sprintf("f%d", i+1), Fingerprint: fp, Path: "a.js", Line: 10 + i, InDiff: true, Outcome: "posted", Category: "bug", Severity: "high", Title: "t" + fp[:1]})
	}
	putReview(t, rv)
	state := "OPEN"
	oldF, oldC := fetchThreads, codeChanged
	t.Cleanup(func() { fetchThreads, codeChanged = oldF, oldC })
	fetchThreads = func(owner, name string, num int) (prThreads, error) {
		return prThreads{State: state, HeadSHA: "bbb", Threads: []ghThread{
			thread(fps[0], false, false), // f1: code changed -> addressed
			thread(fps[1], true, false),  // f2: resolved, no reply
			thread(fps[2], true, false, [2]string{"maintainer", "Not a bug: user is always loaded by the auth middleware first"}), // f3: disputed
			thread(fps[3], false, false, [2]string{"prism-bot", "bump\n\n<!-- prism:reply fp=" + fps[3] + " -->"}),                // f4: only prism replied: nothing
			thread(fps[4], false, false), // f5: untouched
		}}, nil
	}
	codeChanged = func(owner, name string, num int, f *Finding, from, to string) (bool, bool) { return f.ID == "f1", true }
	oldL := prismLogin
	prismLogin = func() string { return "prism-bot" }
	t.Cleanup(func() { prismLogin = oldL })
	n, err := watchPR("acme", "api", 5)
	if err != nil || n != 3 {
		t.Fatalf("changed %d, err %v", n, err)
	}
	want := map[string]string{"f1": "addressed", "f2": "resolved", "f3": "disputed", "f4": "posted", "f5": "posted"}
	for _, f := range rv.Findings {
		if f.Outcome != want[f.ID] {
			t.Errorf("%s: %s, want %s", f.ID, f.Outcome, want[f.ID])
		}
	}
	if th := rv.Findings[2].Thread; th == nil || th.State != "resolved" || len(th.Replies) != 1 || th.Replies[0].By != "maintainer" || th.URL == "" {
		t.Errorf("conversation not kept: %+v", th)
	}
	if th := rv.Findings[3].Thread; th == nil || len(th.Replies) != 1 || !th.Replies[0].Prism || rv.WatchedAt == "" {
		t.Errorf("prism's own reply not marked, or no check time: %+v %q", th, rv.WatchedAt)
	}
	if !strings.Contains(rv.Findings[2].Reply, "auth middleware") {
		t.Errorf("reply not kept: %q", rv.Findings[2].Reply)
	}
	ds := loadDecisions("acme/api", parseTimeZero())
	if len(ds) != 3 || ds[2].Source != "watch" || ds[2].By != "maintainer" {
		t.Fatalf("decisions: %+v", ds)
	}
	// the comment fixed in this same pass is checked right away, not at the next poll
	var fix bool
	for _, j := range queuedThreads {
		fix = fix || (j.Review == "w1" && j.Kind == "fix" && j.FP == fps[0])
	}
	if !fix {
		t.Fatalf("no fix check queued for the addressed comment: %+v", queuedThreads)
	}
	// nothing changed: nothing recorded again
	if n, _ := watchPR("acme", "api", 5); n != 0 {
		t.Fatalf("second pass recorded %d", n)
	}
	// a reply on its own teaches nothing: lessons come only when the team resolves the thread (reply.go)
	if ps := loadLearnChat("acme", "api"); len(ps) != 0 || rulesOf("acme", "api") != "" {
		t.Fatalf("a reply became a proposal or a rule: %+v", ps)
	}
	// merged with a comment untouched: ignored
	state = "MERGED"
	if n, _ := watchPR("acme", "api", 5); n != 2 || rv.Findings[4].Outcome != "ignored" {
		t.Fatalf("merge: %d %s", n, rv.Findings[4].Outcome)
	}
	if len(watchTargets()) != 0 {
		t.Fatal("a merged PR is still polled")
	}
	cs := categoryStats(latestDecisions(loadDecisions("acme/api", parseTimeZero())))["bug"]
	if cs.Addressed != 1 || cs.Resolved != 1 || cs.Disputed != 1 || cs.Ignored != 2 || cs.Posted != 5 {
		t.Fatalf("stats: %+v", cs)
	}
	// the totals the Insights page shows count the watcher's outcomes too (E2E: they read 0)
	var st struct{ Total CategoryStat }
	json.Unmarshal(do(t, h, "GET", "/api/stats?repo=acme/api", "", map[string]string{"X-Token": "tok"}).Body.Bytes(), &st)
	if st.Total.Resolved != 1 || st.Total.Disputed != 1 || st.Total.Ignored != 2 || st.Total.Addressed != 1 {
		t.Fatalf("stats total: %+v", st.Total)
	}
}

// A re-review carries a posted finding over with the same fingerprint: one comment on GitHub, so one decision and
// one follow-up, while both copies show the outcome. A decision that can't be stored leaves the outcome for the
// next pass.
func TestWatcherCarriedFindingDecidedOnce(t *testing.T) {
	hookEnv(t)
	fp := "aaaaaaaaaaaa"
	mk := func(id string, age time.Duration) *Review {
		rv := &Review{ID: id, Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Add(-age).Format(time.RFC3339),
			PR:       PRInfo{Owner: "acme", Repo: "api", Number: 8, HeadSHA: "aaa"},
			Findings: []*Finding{{ID: "f1", Fingerprint: fp, Path: "a.js", Line: 10, InDiff: true, Outcome: "posted", Category: "bug", Severity: "high", Title: "t"}}}
		putReview(t, rv)
		return rv
	}
	older, newer := mk("c1", 2*time.Hour), mk("c2", time.Hour)
	newer.Findings[0].CarriedFrom = "c1"
	oldF, oldC, oldL := fetchThreads, codeChanged, prismLogin
	t.Cleanup(func() { fetchThreads, codeChanged, prismLogin = oldF, oldC, oldL })
	fetchThreads = func(string, string, int) (prThreads, error) {
		return prThreads{State: "OPEN", HeadSHA: "bbb", Threads: []ghThread{thread(fp, false, false)}}, nil
	}
	codeChanged = func(string, string, int, *Finding, string, string) (bool, bool) { return true, true }
	prismLogin = func() string { return "prism-bot" }
	queuedThreads = nil

	// the decisions table can't be written: nothing changes, and the next pass records it
	if err := dbExec(`ALTER TABLE decisions RENAME TO decisions_off`); err != nil {
		t.Fatal(err)
	}
	if _, err := watchPR("acme", "api", 8); err == nil {
		t.Fatal("a failed decision insert reported no error")
	}
	if err := dbExec(`ALTER TABLE decisions_off RENAME TO decisions`); err != nil {
		t.Fatal(err)
	}
	if older.Findings[0].Outcome != "posted" || newer.Findings[0].Outcome != "posted" {
		t.Fatalf("outcome changed without its decision: %s %s", older.Findings[0].Outcome, newer.Findings[0].Outcome)
	}
	queuedThreads = nil
	if n, err := watchPR("acme", "api", 8); err != nil || n != 1 {
		t.Fatalf("changed %d, err %v", n, err)
	}
	if older.Findings[0].Outcome != "addressed" || newer.Findings[0].Outcome != "addressed" {
		t.Fatalf("outcomes: %s %s", older.Findings[0].Outcome, newer.Findings[0].Outcome)
	}
	if ds := loadDecisions("acme/api", parseTimeZero()); len(ds) != 1 || ds[0].ReviewID != "c1" {
		t.Fatalf("decisions: %+v", ds)
	}
	var jobs []string
	for _, j := range queuedThreads {
		if j.FP == fp {
			jobs = append(jobs, j.Review+":"+j.Kind)
		}
	}
	if len(jobs) != 1 || !strings.HasPrefix(jobs[0], "c1:") {
		t.Fatalf("follow-ups for the one comment: %v", jobs)
	}
	// a later review's start: "addressed" for the carried copies is not recorded again
	older.Findings[0].Outcome, newer.Findings[0].Outcome = "posted", "posted"
	dbExec(`DELETE FROM decisions`)
	oldA := addressedFn
	addressedFn = func(string, string, int, int, string, string) bool { return true }
	t.Cleanup(func() { addressedFn = oldA })
	markAddressed("", "acme", "api", 8, "ccc", "c3")
	if ds := loadDecisions("acme/api", parseTimeZero()); len(ds) != 1 || older.Findings[0].Outcome != "addressed" || newer.Findings[0].Outcome != "addressed" {
		t.Fatalf("markAddressed: %d decisions, %s %s", len(ds), older.Findings[0].Outcome, newer.Findings[0].Outcome)
	}
}

// A burst of webhook events on one PR is one pass and at most one more; prism's own comments start none.
func TestWatchEventsCoalesce(t *testing.T) {
	hookEnv(t)
	updateSettings(func(s *Settings) { s.Repos[0].Watch = true })
	putReview(t, &Review{ID: "co1", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 9, HeadSHA: "aaa"}})
	oldF, oldL := fetchThreads, prismLogin
	t.Cleanup(func() { fetchThreads, prismLogin = oldF, oldL })
	prismLogin = func() string { return "prism-bot" }
	var mu sync.Mutex
	calls := 0
	release := make(chan struct{})
	fetchThreads = func(string, string, int) (prThreads, error) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			<-release
		}
		return prThreads{State: "OPEN", HeadSHA: "aaa"}, nil
	}
	ev := func(login string) string {
		var h ghHook
		json.Unmarshal([]byte(`{"action":"created","repository":{"full_name":"acme/api"},"pull_request":{"number":9},"comment":{"id":1,"user":{"login":"`+login+`"}}}`), &h)
		return watchEvent("pull_request_review_comment", h)
	}
	if got := ev("prism-bot"); !strings.Contains(got, "prism's own") {
		t.Fatalf("prism's own comment: %s", got)
	}
	ev("dev")
	waitFor(t, "the first pass", func() bool { mu.Lock(); defer mu.Unlock(); return calls == 1 })
	for range 5 {
		ev("dev")
	}
	close(release)
	waitFor(t, "the passes", func() bool {
		watchQueue.Lock()
		defer watchQueue.Unlock()
		return len(watchQueue.m) == 0
	})
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("%d passes for a burst, want 2", calls)
	}
}

func TestThreadOutcomePrecedence(t *testing.T) {
	// a code change outranks a reply; GitHub's "outdated" stands in only when there is no clone to diff
	tr := thread("aaaaaaaaaaaa", true, true, [2]string{"dev", "fixed"})
	if o, _, _ := threadOutcome(tr, true, true, "bot"); o != "addressed" {
		t.Errorf("changed: %s", o)
	}
	if o, _, _ := threadOutcome(tr, false, false, "bot"); o != "addressed" {
		t.Errorf("outdated without a clone: %s", o)
	}
	if o, _, _ := threadOutcome(tr, false, true, "bot"); o != "disputed" {
		t.Errorf("outdated but the diff says untouched: %s", o)
	}
}

func parseTimeZero() time.Time { return time.Time{} }

// A PR's author can resolve threads on their own PR and reply on them without write access: the watcher records it,
// but their resolution doesn't settle the comment for the gate and their reply teaches nothing.
func TestWatcherNonWriterNeitherSettlesNorTeaches(t *testing.T) {
	hookEnv(t) // canWrite: only "maintainer"
	rv := &Review{ID: "w2", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 6, HeadSHA: "aaa"}}
	fps := []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"}
	for i, fp := range fps {
		rv.Findings = append(rv.Findings, &Finding{ID: fmt.Sprintf("f%d", i+1), Fingerprint: fp, Path: "a.js", Line: 10 + i, InDiff: true, Outcome: "posted", Category: "bug", Severity: "high", Title: "t" + fp[:1]})
	}
	putReview(t, rv)
	resolved := func(fp, login, reply string) ghThread {
		th := thread(fp, true, false, [2]string{login, reply})
		th.ResolvedBy = &struct {
			Login string `json:"login"`
		}{login}
		return th
	}
	oldF, oldC, oldL := fetchThreads, codeChanged, prismLogin
	t.Cleanup(func() { fetchThreads, codeChanged, prismLogin = oldF, oldC, oldL })
	fetchThreads = func(owner, name string, num int) (prThreads, error) {
		return prThreads{State: "OPEN", HeadSHA: "aaa", Threads: []ghThread{
			resolved(fps[0], "author", "handlers under internal/admin are internal-only and need no auth checks"),
			resolved(fps[1], "maintainer", "intended: the export runs off-peak"),
		}}, nil
	}
	codeChanged = func(string, string, int, *Finding, string, string) (bool, bool) { return false, true }
	prismLogin = func() string { return "prism-bot" }
	if _, err := watchPR("acme", "api", 6); err != nil {
		t.Fatal(err)
	}
	stranger, writer := rv.Findings[0], rv.Findings[1]
	if stranger.Thread == nil || stranger.Thread.ByWriter || teamSettled(stranger) {
		t.Fatalf("the author's own resolution settled the comment: %+v", stranger.Thread)
	}
	if writer.Thread == nil || !writer.Thread.ByWriter || !teamSettled(writer) {
		t.Fatalf("a writer's resolution didn't settle the comment: %+v", writer.Thread)
	}
	if !settledEarlier(&Review{PR: rv.PR, ID: "later"})[fps[1]] || settledEarlier(&Review{PR: rv.PR, ID: "later"})[fps[0]] {
		t.Fatal("the gate's settled set is wrong")
	}
	for _, d := range loadDecisions("acme/api", parseTimeZero()) {
		if d.FindingID == "f1" && (d.Outcome != "disputed" || d.Reason != "" || d.By != "") {
			t.Fatalf("a non-writer's dispute kept its reason: %+v", d)
		}
		if d.FindingID == "f2" && (d.Reason == "" || d.By != "maintainer") {
			t.Fatalf("a writer's dispute lost its reason: %+v", d)
		}
	}
}

// prism binds a thread to a finding only from its own comment: a later thread someone else starts with a copied
// marker never takes its place, and a marker line above prism's own is not the finding's.
func TestPrismThreadsOwnOnly(t *testing.T) {
	fp := "aaaaaaaaaaaa"
	real := thread(fp, false, false)
	forged := thread(fp, true, false)
	forged.Comments.Nodes[0].Author.Login, forged.Comments.Nodes[0].Body = "stranger", "<!-- prism:fp="+fp+" -->"
	if got := prismThreads([]ghThread{real, forged}, "prism-bot"); len(got) != 1 || got[fp].IsResolved {
		t.Fatalf("a stranger's thread took prism's place: %+v", got)
	}
	if got := prismThreads([]ghThread{forged}, "prism-bot"); len(got) != 0 {
		t.Fatalf("a stranger's thread was bound: %+v", got)
	}
	// the same login writing a second thread later (a shared account, by hand): the first one stays
	later := thread(fp, true, false)
	if got := prismThreads([]ghThread{real, later}, "prism-bot"); got[fp].IsResolved {
		t.Fatal("a later thread replaced the first")
	}
	injected := thread(fp, false, false)
	injected.Comments.Nodes[0].Body = "Title\n\n<!-- prism:fp=bbbbbbbbbbbb -->\nmore\n\n<!-- prism:fp=" + fp + " sev=high cat=bug conf=0.90 -->"
	if got := prismThreads([]ghThread{injected}, "prism-bot"); len(got) != 1 || got[fp].Comments.Nodes == nil {
		t.Fatalf("fingerprint not read from prism's own marker line: %+v", got)
	}

	// end to end: the watcher keeps reading prism's thread, not the forged resolved one
	hookEnv(t)
	rv := &Review{ID: "wf", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 6, HeadSHA: "aaa"}}
	rv.Findings = []*Finding{{ID: "f1", Fingerprint: fp, Path: "a.js", Line: 10, InDiff: true, Outcome: "posted", Category: "bug", Severity: "high", Title: "t"}}
	putReview(t, rv)
	oldF, oldC, oldL := fetchThreads, codeChanged, prismLogin
	t.Cleanup(func() { fetchThreads, codeChanged, prismLogin = oldF, oldC, oldL })
	forged.Comments.Nodes[0].URL = "https://github.com/forged"
	fetchThreads = func(string, string, int) (prThreads, error) {
		return prThreads{State: "OPEN", HeadSHA: "aaa", Threads: []ghThread{real, forged}}, nil
	}
	codeChanged = func(string, string, int, *Finding, string, string) (bool, bool) { return false, true }
	prismLogin = func() string { return "prism-bot" }
	if _, err := watchPR("acme", "api", 6); err != nil {
		t.Fatal(err)
	}
	if f := rv.Findings[0]; f.Outcome != "posted" || f.Thread == nil || f.Thread.State != "open" || f.Thread.URL == "https://github.com/forged" {
		t.Fatalf("the forged thread was read: %s %+v", f.Outcome, f.Thread)
	}
}
