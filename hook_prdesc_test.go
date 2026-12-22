package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// prdescEnv is a listed acme/api with a posted review of #9 whose title and description the findings were checked
// against, a stand-in GitHub for the replies, and a verifier that answers per finding from verdicts.
type prdescEnv struct {
	rv       *Review
	mu       sync.Mutex
	status   int               // what the stand-in GitHub answers
	got      []string          // its requests
	runs     map[string]int    // verifier runs per finding id
	verdicts map[string]string // finding id -> verdict
	stickies int
	sticky   string // the last summary comment
	send     func(event, body string) (int, string)
}

func (p *prdescEnv) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.got...)
}
func (p *prdescEnv) ran(id string) int { p.mu.Lock(); defer p.mu.Unlock(); return p.runs[id] }

func newPRDescEnv(t *testing.T) *prdescEnv {
	t.Helper()
	_, send := mentionEnvAs(t, "prism-bot[bot]")
	outsiderDescChecks.reset() // per pull request, and every test's is acme/api#9
	p := &prdescEnv{status: 200, runs: map[string]int{}, verdicts: map[string]string{"f1": "refuted", "f3": "confirmed"}, send: send}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.got = append(p.got, r.Method+" "+r.URL.Path+" "+string(b))
		st := p.status
		p.mu.Unlock()
		w.WriteHeader(st)
		fmt.Fprint(w, `{"id":900,"message":"x"}`)
	}))
	t.Cleanup(srv.Close)
	oldBase, oldDeb, oldHead, oldRun, oldSticky := ghAPIBase, editDebounce, prHead, runModel, upsertSticky
	t.Cleanup(func() {
		ghAPIBase, editDebounce, prHead, runModel, upsertSticky = oldBase, oldDeb, oldHead, oldRun, oldSticky
	})
	ghAPIBase, editDebounce = srv.URL+"/", 0
	prHead = func(string, string, int, string) (string, error) { return t.TempDir(), nil }
	runModel = func(_ context.Context, r ModelRun, out any) error {
		id := strings.TrimSuffix(r.Stats.FindingID, "-description")
		if !strings.Contains(r.Prompt, "<new_title>") {
			return fmt.Errorf("unexpected run: %s", r.Stats.FindingID)
		}
		p.mu.Lock()
		p.runs[id]++
		v := p.verdicts[id]
		p.mu.Unlock()
		*out.(*prDescVerdict) = prDescVerdict{Verdict: v, Reason: "the description no longer promises three retries (a.go:12)"}
		return nil
	}
	upsertSticky = func(_, _ string, _ int, body string) (string, error) {
		p.mu.Lock()
		p.stickies++
		p.sticky = body
		p.mu.Unlock()
		return "https://github.com/acme/api/pull/9#issuecomment-1", nil
	}
	p.rv = &Review{ID: "acme-api-9-desc", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), Trigger: &Trigger{Source: "github"},
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 9, Title: "Retry uploads", Body: "Retries the upload three times.\n\n- [ ] tests\n\nFixes #12",
			Base: "main", HeadSHA: "abc1234", Author: "alice"},
		Sticky: "https://github.com/acme/api/pull/9#issuecomment-1", Submitted: &Submitted{URL: "u", At: "t"},
		Stats: Stats{Verified: 2, Uncertain: 1}, Risk: "high",
		Findings: []*Finding{
			{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Path: "a.go", Line: 12, Severity: "medium", Category: "bug", Status: "verified", Outcome: "posted",
				Title: "Retries once, not three times as the PR description says", Body: "The loop runs once.", Thread: &ThreadInfo{Comment: 501}},
			{ID: "f2", Fingerprint: "bbbbbbbbbbbb", Path: "b.go", Line: 3, Severity: "high", Category: "bug", Status: "verified", Outcome: "posted",
				Title: "Nil map write", Body: "m is nil here."},
			{ID: "f3", Fingerprint: "cccccccccccc", Path: "c.go", Line: 7, Severity: "low", Category: "reliability", Status: "uncertain",
				Title: "No timeout", Body: "The linked issue asks for a timeout on each try."},
		}}
	putReview(t, p.rv)
	return p
}

// prEdited is a pull_request "edited" payload: the title and description now, and what they were.
func prEdited(t *testing.T, title, body, fromBody, sender, state string) ghHook {
	return hookOf(t, map[string]any{"action": "edited", "repository": map[string]any{"full_name": "acme/api"},
		"pull_request": map[string]any{"number": 9, "state": state, "title": title, "body": body, "user": map[string]any{"login": "alice", "type": "User"},
			"base": map[string]any{"ref": "main"}, "head": map[string]any{"sha": "abc1234"}},
		"changes": map[string]any{"body": map[string]any{"from": fromBody}}, "sender": map[string]any{"login": sender, "type": "User"}})
}

const newDesc = "Retries the upload once, then gives up.\n\nFixes #12"

// A meaningful edit re-checks only the findings that depend on the description: one that no longer applies is
// refuted, answered in its thread, and the summary comment follows; the others keep their verdicts. Delivered again,
// nothing more happens; a whitespace or checkbox edit is no change.
func TestPREditedRechecksDependentFindings(t *testing.T) {
	p := newPRDescEnv(t)
	code, msg := handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc, p.rv.PR.Body, "maintainer", "open"))
	if code != 202 || !strings.Contains(msg, "re-checks the findings") {
		t.Fatalf("edit: %d %s", code, msg)
	}
	if p.ran("f1") != 1 || p.ran("f3") != 1 || p.ran("f2") != 0 {
		t.Fatalf("verifier runs: %v", p.runs)
	}
	reqs := p.requests()
	if len(reqs) != 1 || !strings.HasPrefix(reqs[0], "POST /repos/acme/api/pulls/9/comments/501/replies") ||
		!strings.Contains(reqs[0], "no longer applies") || !strings.Contains(reqs[0], "prism:reply fp=aaaaaaaaaaaa") {
		t.Fatalf("GitHub requests: %q", reqs)
	}
	rv := getReview(p.rv.ID)
	rv.mu.Lock()
	f1, f2, f3 := rv.Findings[0], rv.Findings[1], rv.Findings[2]
	if f1.Status != "refuted" || !strings.Contains(f1.VerifierReason, "Re-checked after the title or description was edited") ||
		f2.Status != "verified" || f2.VerifierReason != "" || f3.Status != "uncertain" || !strings.Contains(f3.VerifierReason, "Re-checked") {
		t.Errorf("findings: %+v %+v %+v", f1, f2, f3)
	}
	if !rv.RiskBeforeEdit { // the page and the summary comment say the risk is from before the edit
		t.Error("the risk isn't noted as judged before the edit")
	}
	if rv.PR.Body != newDesc || rv.Stats.Verified != 1 || rv.Stats.Refuted != 1 || rv.Stats.Uncertain != 1 {
		t.Errorf("review: %q %+v", rv.PR.Body, rv.Stats)
	}
	if d := rv.PRChange.Desc; d == nil || d.State != "checked" || d.NoLonger != 1 || d.By != "maintainer" || d.Done["aaaaaaaaaaaa"] != "refuted" {
		t.Errorf("desc check: %+v", rv.PRChange.Desc)
	}
	rv.mu.Unlock()
	if p.stickies != 1 {
		t.Errorf("summary comment updated %d times", p.stickies)
	}
	if !strings.Contains(p.sticky, "**Risk: 🔴 High** at review time · 1 verified") { // judged against the old text
		t.Errorf("summary comment: %s", p.sticky)
	}
	if w, ok := getWork(workID("prdesc", "acme/api#9")); !ok || w.Status != "done" {
		t.Errorf("work: %+v", w)
	}
	// redelivered, and through the webhook with a new delivery id: acted on once
	handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc, "Retries the upload three times.", "maintainer", "open"))
	body := `{"action":"edited","repository":{"full_name":"acme/api"},"pull_request":{"number":9,"state":"open","title":"Retry uploads","body":` +
		fmt.Sprintf("%q", newDesc) + `,"user":{"login":"alice"},"base":{"ref":"main"}},"changes":{"body":{"from":"x"}},"sender":{"login":"maintainer","type":"User"}}`
	if _, msg := p.send("pull_request", body); !strings.Contains(msg, "only whitespace or checkboxes") {
		t.Errorf("redelivery: %s", msg)
	}
	// only whitespace and a ticked box
	if _, msg := handleGitHubEvent("pull_request", prEdited(t, "Retry uploads ", strings.ReplaceAll(newDesc, "\n\n", "\n \n"), newDesc, "maintainer", "open")); !strings.Contains(msg, "only whitespace") {
		t.Errorf("whitespace: %s", msg)
	}
	if p.ran("f1") != 1 || p.ran("f3") != 1 || len(p.requests()) != 1 {
		t.Fatalf("acted again: %v %q", p.runs, p.requests())
	}
	if descVersion("T", "- [ ] tests\nbody") != descVersion("T ", "- [x] tests\n\nbody") || descVersion("T", "a") == descVersion("T", "b") {
		t.Fatal("descVersion")
	}
}

// prism's own change, a bot, a person who neither wrote the pull request nor can push, and a closed pull request do
// nothing; the author without write access is heard.
func TestPREditedWhoAndWhen(t *testing.T) {
	p := newPRDescEnv(t)
	old := p.rv.PR.Body
	for _, tc := range []struct{ sender, state, want string }{
		{"prism-bot[bot]", "open", "prism's own change"},
		{"dependabot[bot]", "open", "is a bot"},
		{"stranger", "open", "no write access"},
		{"maintainer", "closed", "closed pull request"},
	} {
		if code, msg := handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc, old, tc.sender, tc.state)); code != 200 || !strings.Contains(msg, tc.want) {
			t.Errorf("%s/%s: %d %s", tc.sender, tc.state, code, msg)
		}
	}
	setPRState("acme", "api", 9, "merged", "main", time.Time{})
	if _, msg := handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc, old, "maintainer", "open")); !strings.Contains(msg, "closed pull request") {
		t.Errorf("merged (recorded): %s", msg)
	}
	if len(p.runs) != 0 || len(p.requests()) != 0 {
		t.Fatalf("acted: %v %q", p.runs, p.requests())
	}
	setPRState("acme", "api", 9, "open", "main", time.Time{})
	if code, msg := handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc, old, "alice", "open")); code != 202 || p.ran("f1") != 1 {
		t.Fatalf("the author: %d %s %v", code, msg, p.runs)
	}
	// the author can't push: the verifier's "no longer applies" is a suggestion for a writer, nothing is settled (no
	// status or count change, no reply in the thread, nothing for the commit status)
	rv := getReview(p.rv.ID)
	rv.mu.Lock()
	st, why, refuted := rv.Findings[0].Status, rv.Findings[0].VerifierReason, rv.Stats.Refuted
	rv.mu.Unlock()
	if st != "verified" || refuted != 0 || !strings.Contains(why, "suggests") || len(p.requests()) != 0 {
		t.Fatalf("a non-writer's edit settled a finding: %s %d %q %q", st, refuted, why, p.requests())
	}
	// editing again and again spends nothing more: the author who can't push is re-checked at most once an hour
	if code, msg := handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc+"\n\nAnd more.", newDesc, "alice", "open")); code != 200 || !strings.Contains(msg, "once an hour") || p.ran("f1") != 1 {
		t.Fatalf("the author again: %d %s %v", code, msg, p.runs)
	}
	// a writer's edit is never held back by it
	if code, msg := handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc+"\n\nFrom a writer.", newDesc, "maintainer", "open")); code != 202 {
		t.Fatalf("a writer after the author: %d %s", code, msg)
	}
}

// GitHub failing the reply is the work's failure: recovery.go retries it, and the retry finishes the re-check.
func TestPREditedGitHubFailureRetried(t *testing.T) {
	p := newPRDescEnv(t)
	p.status = 502
	handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc, p.rv.PR.Body, "maintainer", "open"))
	w, ok := getWork(workID("prdesc", "acme/api#9"))
	if !ok || w.Status != "retrying" || w.Reason != "server" || w.NextAt == nil {
		t.Fatalf("work: %+v", w)
	}
	rv := getReview(p.rv.ID)
	rv.mu.Lock()
	st, body := rv.Findings[0].Status, rv.PR.Body
	rv.mu.Unlock()
	if st != "verified" || body == newDesc {
		t.Fatalf("decided before the reply landed: %s %q", st, body)
	}
	p.status = 200
	if !runWork(w) {
		t.Fatal("not run")
	}
	if w := waitWorkStatus(t, w.ID, "done"); w.Status != "done" { // the retry runs in the background
		t.Fatalf("after the retry: %+v", w)
	}
	rv.mu.Lock()
	st, body = rv.Findings[0].Status, rv.PR.Body
	rv.mu.Unlock()
	if st != "refuted" || body != newDesc {
		t.Fatalf("after the retry: %s %q", st, body)
	}
	if reqs := p.requests(); len(reqs) != 2 || !strings.Contains(reqs[1], "/comments/501/replies") {
		t.Fatalf("requests: %q", reqs)
	}
}

// Over the monthly budget the re-check waits, says so on the review page only, and runs once the budget allows.
func TestPREditedOverBudgetWaits(t *testing.T) {
	p := newPRDescEnv(t)
	updateSettings(func(s *Settings) { s.MonthlyBudget = 1 })
	t.Cleanup(func() { updateSettings(func(s *Settings) { s.MonthlyBudget = 0 }) })
	recordSpend(2, 0, 0)
	if code, _ := handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc, p.rv.PR.Body, "maintainer", "open")); code != 202 {
		t.Fatalf("code %d", code)
	}
	if len(p.runs) != 0 || len(p.requests()) != 0 || p.stickies != 0 {
		t.Fatalf("spent or spoke: %v %q %d", p.runs, p.requests(), p.stickies)
	}
	w, ok := getWork(workID("prdesc", "acme/api#9"))
	if !ok || w.Status != "paused" || w.Reason != "budget" {
		t.Fatalf("work: %+v", w)
	}
	rv := getReview(p.rv.ID)
	rv.mu.Lock()
	d := rv.PRChange.Desc
	rv.mu.Unlock()
	if d == nil || d.State != "waiting" || !strings.Contains(d.Note, "monthly budget") {
		t.Fatalf("review page: %+v", d)
	}
	// delivered again while it waits: still one piece of work, nothing run
	handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc, "Retries the upload three times.\n\n- [ ] tests\n\nFixes #12", "maintainer", "open"))
	if len(p.runs) != 0 {
		t.Fatalf("ran while over budget: %v", p.runs)
	}
	updateSettings(func(s *Settings) { s.MonthlyBudget = 0 })
	recoveryTick(time.Now())
	waitWorkStatus(t, w.ID, "done") // the retry runs in the background
	if p.ran("f1") != 1 || len(p.requests()) != 1 {
		t.Fatalf("after the budget: %v %q", p.runs, p.requests())
	}
	rv.mu.Lock()
	d = rv.PRChange.Desc
	rv.mu.Unlock()
	if d.State != "checked" {
		t.Fatalf("after the budget: %+v", d)
	}
}

// A new base is recorded for learning from the merge, and the review page says the review was against the old one;
// changed back, the note goes.
func TestPRBaseEdited(t *testing.T) {
	p := newPRDescEnv(t)
	edit := func(to, from string) string {
		_, msg := handleGitHubEvent("pull_request", hookOf(t, map[string]any{"action": "edited", "repository": map[string]any{"full_name": "acme/api"},
			"pull_request": map[string]any{"number": 9, "state": "open", "title": "Retry uploads", "body": p.rv.PR.Body, "base": map[string]any{"ref": to}},
			"changes":      map[string]any{"base": map[string]any{"ref": map[string]any{"from": from}}}, "sender": map[string]any{"login": "maintainer", "type": "User"}}))
		return msg
	}
	if msg := edit("release", "main"); !strings.Contains(msg, "was against main") || !strings.Contains(msg, "Review again") {
		t.Fatalf("base edit: %s", msg)
	}
	var base string
	dbScan(`SELECT base_ref FROM pull_requests WHERE repo = 'acme/api' AND number = 9`, nil, &base)
	if base != "release" {
		t.Fatalf("recorded base %q", base)
	}
	rv := getReview(p.rv.ID)
	rv.mu.Lock()
	pc := *rv.PRChange
	rv.mu.Unlock()
	if pc.BaseFrom != "main" || pc.BaseTo != "release" || pc.BaseBy != "maintainer" {
		t.Fatalf("review page: %+v", pc)
	}
	edit("main", "release")
	rv.mu.Lock()
	pc = *rv.PRChange
	rv.mu.Unlock()
	if pc.BaseFrom != "" || pc.BaseTo != "" || len(p.runs) != 0 {
		t.Fatalf("changed back: %+v %v", pc, p.runs)
	}
}

// Converted to a draft, in a repository that skips drafts: an automatic review waiting for its turn, or paused at
// it, is stopped and its work row is done; one already started, and one a person asked for, go on. Marked ready, a
// review starts again.
func TestPRConvertedToDraft(t *testing.T) {
	_, _, launched := hookEnv(t)
	oldPR := fetchPR
	t.Cleanup(func() { fetchPR = oldPR })
	fetchPR = func(string, string, int) (*ghPR, error) { return &ghPR{State: "open"}, nil }
	cancelled := map[string]bool{}
	run := func(id, source, started string) *Review {
		rv := &Review{ID: id, Status: "running", StartedAt: started, Trigger: &Trigger{Source: source}, PR: PRInfo{Owner: "acme", Repo: "api", Number: 4}}
		rv.cancel = func() { cancelled[id] = true }
		putReview(t, rv)
		return rv
	}
	queued := run("q1", "github", "")
	run("s1", "github", time.Now().Format(time.RFC3339))
	run("c1", "comment", "")
	paused := &Review{ID: "p1", Status: "error", Error: notStartedPrefix + "budget", Trigger: &Trigger{Source: "github"},
		Recovery: &Recovery{State: "paused", Reason: "budget"}, PR: PRInfo{Owner: "acme", Repo: "api", Number: 4}}
	putReview(t, paused)
	workSet("review", "p1", "Review", "paused", nil)
	draft := hookOf(t, map[string]any{"action": "converted_to_draft", "repository": map[string]any{"full_name": "acme/api"},
		"pull_request": map[string]any{"number": 4, "state": "open", "draft": true}, "sender": map[string]any{"login": "alice"}})
	_, msg := handleGitHubEvent("pull_request", draft)
	if !strings.Contains(msg, "q1") || !strings.Contains(msg, "p1") || strings.Contains(msg, "s1") || strings.Contains(msg, "c1") {
		t.Fatalf("stopped: %s", msg)
	}
	if !cancelled["q1"] || cancelled["s1"] || cancelled["c1"] || queued.stopWhy != draftStopped {
		t.Fatalf("cancelled %v (%q)", cancelled, queued.stopWhy)
	}
	if w, _ := getWork(workID("review", "p1")); w.Status != "done" || !paused.Stopped || paused.Error != draftStopped || paused.Recovery != nil {
		t.Fatalf("paused review: %+v %+v", w, paused)
	}
	// delivered again: nothing more to stop
	queued.mu.Lock()
	queued.Status = "error"
	queued.mu.Unlock()
	if _, msg := handleGitHubEvent("pull_request", draft); !strings.Contains(msg, "no automatic review was waiting") {
		t.Fatalf("redelivery: %s", msg)
	}
	// ready again: it starts as before
	ready := hookOf(t, map[string]any{"action": "ready_for_review", "repository": map[string]any{"full_name": "acme/api"},
		"pull_request": map[string]any{"number": 4, "state": "open", "head": map[string]any{"sha": "def5678"}}, "sender": map[string]any{"login": "alice"}})
	if code, msg := handleGitHubEvent("pull_request", ready); code != 202 || len(*launched) != 1 {
		t.Fatalf("ready: %d %s", code, msg)
	}
	// a repository that reviews drafts cancels nothing
	updateSettings(func(s *Settings) {
		for i := range s.Repos {
			s.Repos[i].SkipDrafts = false
		}
	})
	run("q2", "github", "")
	if _, msg := handleGitHubEvent("pull_request", draft); !strings.Contains(msg, "drafts are reviewed") || cancelled["q2"] {
		t.Fatalf("drafts reviewed: %s", msg)
	}
}

// Closed without merging, then reopened: the state follows and the reopened pull request is reviewed as before.
func TestPRClosedThenReopened(t *testing.T) {
	_, _, launched := hookEnv(t)
	oldPR, oldW := fetchPR, watchHook
	t.Cleanup(func() { fetchPR, watchHook = oldPR, oldW })
	fetchPR = func(string, string, int) (*ghPR, error) { return &ghPR{State: "open"}, nil }
	watchHook = func(string, ghHook) string { return "watched" }
	ev := func(action, state string) (int, string) {
		return handleGitHubEvent("pull_request", hookOf(t, map[string]any{"action": action, "repository": map[string]any{"full_name": "acme/api"},
			"pull_request": map[string]any{"number": 5, "state": state, "head": map[string]any{"sha": "aaa1111"}, "base": map[string]any{"ref": "main"}}}))
	}
	ev("closed", "closed")
	prStateIs(t, "acme", "api", 5, "closed")
	if len(*launched) != 0 {
		t.Fatal("a closed pull request was reviewed")
	}
	if code, msg := ev("reopened", "open"); code != 202 || len(*launched) != 1 {
		t.Fatalf("reopened: %d %s", code, msg)
	}
	prStateIs(t, "acme", "api", 5, "open")
}

// Without a webhook, the watcher's pass notices the edit and it is handled exactly like a delivered one, once.
func TestPollPRChange(t *testing.T) {
	p := newPRDescEnv(t)
	oldT := fetchThreads
	t.Cleanup(func() { fetchThreads = oldT })
	fetchThreads = func(string, string, int) (prThreads, error) {
		return prThreads{State: "OPEN", HeadSHA: "abc1234", Base: "release", Title: "Retry uploads", Body: newDesc}, nil
	}
	if _, err := watchPR("acme", "api", 9); err != nil {
		t.Fatal(err)
	}
	// polling can't say who edited it: re-checked, but a "no longer applies" is only a suggestion for a writer
	if p.ran("f1") != 1 || len(p.requests()) != 0 {
		t.Fatalf("polled edit: %v %q", p.runs, p.requests())
	}
	rv := getReview(p.rv.ID)
	rv.mu.Lock()
	pc := *rv.PRChange
	rv.mu.Unlock()
	if pc.BaseTo != "release" || pc.Desc == nil || pc.Desc.State != "checked" || pc.Desc.By != "" {
		t.Fatalf("review page: %+v %+v", pc, pc.Desc)
	}
	if _, err := watchPR("acme", "api", 9); err != nil {
		t.Fatal(err)
	}
	if p.ran("f1") != 1 || len(p.requests()) != 0 {
		t.Fatalf("polled again: %v %q", p.runs, p.requests())
	}
}

// waitWorkStatus waits for a work row to reach status (a retry that runs in the background), and returns it.
func waitWorkStatus(t *testing.T, id, status string) Work {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		w, _ := getWork(id)
		if w.Status == status || time.Now().After(deadline) {
			return w
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A re-check retried in the background that only waits for a conversation slot is "queued", not running: a restart
// meanwhile makes it due again without counting a crash, so two restarts during a backlog are no crash loop.
func TestPRDescRetryWaitingForSlotIsNoCrash(t *testing.T) {
	p := newPRDescEnv(t)
	p.status = 502
	handleGitHubEvent("pull_request", prEdited(t, "Retry uploads", newDesc, p.rv.PR.Body, "maintainer", "open"))
	w, ok := getWork(workID("prdesc", "acme/api#9"))
	if !ok || w.Status != "retrying" {
		t.Fatalf("work: %+v", w)
	}
	p.status = 200
	n := convLimit()
	for range n { // every slot taken
		convAcquire()
	}
	released := false
	release := func() {
		if !released {
			released = true
			for range n {
				convRelease()
			}
		}
	}
	t.Cleanup(release)
	runWork(w)
	if w := waitWorkStatus(t, w.ID, "queued"); w.Status != "queued" {
		t.Fatalf("waiting for a slot: %+v", w)
	}
	for range 2 { // two restarts while it waits
		recoverAtStart()
		if w, _ := getWork(w.ID); w.Crashes != 0 || w.Status != "retrying" {
			t.Fatalf("a retry that never ran counted a crash: %+v", w)
		}
		dbExec(`UPDATE work SET status = 'queued' WHERE id = $1`, w.ID) // still waiting in this process
	}
	release()
	if w := waitWorkStatus(t, w.ID, "done"); w.Status != "done" {
		t.Fatalf("after the slot freed: %+v", w)
	}
}
