package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

var _ net.Error = timeoutErr{}

// One place decides what kind of failure an error is: injected failures of every stage land in their class.
func TestClassifyErr(t *testing.T) {
	testHome(t)
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		name          string
		err           error
		class, reason string
	}{
		{"GitHub 502", &APIError{502, "Bad Gateway"}, classTransient, "server"},
		{"GitHub timeout", fmt.Errorf("posting: %w", timeoutErr{}), classTransient, "timeout"},
		{"GitHub secondary rate limit", &APIError{403, "You have exceeded a secondary rate limit"}, classLimit, "github_limit"},
		{"GitHub 429", &APIError{429, "slow down"}, classLimit, "github_limit"},
		{"GitHub 401", &APIError{401, "Bad credentials"}, classPermanent, "auth"},
		{"GitHub 403", &APIError{403, "Resource not accessible by integration"}, classPermanent, "permission"},
		{"GitHub 404", &APIError{404, "Not Found"}, classPermanent, "gone"},
		{"model overloaded", &ModelError{Class: "transient", Msg: "HTTP 529: Overloaded", Provider: provAnthropic}, classTransient, "overloaded"},
		{"Ollama not running", &ModelError{Class: "transient", Msg: "dial tcp 127.0.0.1:11434: connect: connection refused", Provider: provOllama}, classTransient, "unreachable"},
		{"model timeout", &ModelError{Class: "timeout", Msg: "timed out after 10m"}, classTransient, "timeout"},
		{"usage limit", &ModelError{Class: "usage_limit", Msg: "429", Provider: provAnthropic, Until: reset}, classLimit, "model_limit"},
		{"garbage output", &ModelError{Class: "structured_retries", Msg: "the answer didn't match the schema twice"}, classPermanent, "bad_output"},
		{"bad key", &ModelError{Class: "auth", Msg: "invalid x-api-key"}, classPermanent, "auth"},
		{"database dropped", fmt.Errorf("saving: %w", &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}), classTransient, "database"},
		{"database conn closed", errors.New("conn closed"), classTransient, "database"},
		{"disk full", fmt.Errorf("writing: %w", syscall.ENOSPC), classTransient, "disk_full"},
		{"git fetch", errors.New("git fetch origin: exit status 128: fatal: unable to access 'https://github.com/a/b/': Could not resolve host: github.com"), classTransient, "git"},
		{"connection reset", fmt.Errorf("reading: %w", syscall.ECONNRESET), classTransient, "network"},
		{"deadline", context.DeadlineExceeded, classTransient, "timeout"},
		{"closed PR", prClosedErr{"merged"}, classPermanent, "closed"},
		{"closed at the door", codeErr{409, "acme/api#7 is closed: prism reviews only open pull requests"}, classPermanent, "closed"},
		{"indexing", codeErr{409, "acme/api is being indexed right now: prism reviews it once its code graph is built. Try again in a few minutes."}, classTransient, "busy"},
		{"no model", &ModelError{Class: "other", Msg: "no model is chosen for OpenAI: pick one in Settings → Model provider"}, classPermanent, "config"},
		{"nothing to review", errors.New("nothing to review: the diff is empty after ignoring x"), classPermanent, "outcome"},
		{"unknown", errors.New("something odd"), classPermanent, "failed"},
	} {
		f := classifyErr(tc.err)
		if f.Class != tc.class || f.Reason != tc.reason {
			t.Errorf("%s: %s/%s, want %s/%s", tc.name, f.Class, f.Reason, tc.class, tc.reason)
		}
		if failText[f.Reason].class != f.Class || (!f.quiet() && failText[f.Reason].msg == "") {
			t.Errorf("%s: no plain message for %q", tc.name, f.Reason)
		}
	}
	if f := classifyErr(&ModelError{Class: "usage_limit", Provider: provAnthropic, Until: reset}); f.Scope != "model:"+provAnthropic || !f.Until.Equal(reset) {
		t.Errorf("usage limit: scope %q until %v", f.Scope, f.Until)
	}
	if f := classifyErr(nil); f.Class != "" {
		t.Error("no error is no failure")
	}
}

// The policy: limits pause until they lift (unknown: 5, 10, 20, 40 minutes, then hourly), transient failures back off
// from 30 seconds to an hour with jitter and need attention after 24 hours (still retried hourly), permanent ones
// stop.
func TestRecoveryPolicy(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	lim := failure{Class: classLimit, Reason: "model_limit", Scope: "model:x"}
	for i, want := range []time.Duration{5, 10, 20, 40, 60, 60} {
		if st, at := lim.next(i+1, now, now); st != "paused" || at.Sub(now) != want*time.Minute {
			t.Errorf("limit attempt %d: %s %v", i+1, st, at.Sub(now))
		}
	}
	lim.Until = now.Add(3 * time.Hour)
	if st, at := lim.next(1, now, now); st != "paused" || !at.Equal(lim.Until) {
		t.Errorf("a known reset: %s %v", st, at)
	}
	if st, at := (failure{Class: classLimit, Reason: "budget", Scope: "budget"}).next(1, now, now); st != "paused" || !at.IsZero() {
		t.Errorf("budget: %s %v", st, at)
	}
	tr := failure{Class: classTransient, Reason: "server"}
	for i, base := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute} {
		st, at := tr.next(i+1, now, now)
		if d := at.Sub(now); st != "retrying" || d < base || d > base+base/4 {
			t.Errorf("transient attempt %d: %s %v", i+1, st, d)
		}
	}
	if _, at := tr.next(20, now, now); at.Sub(now) < time.Hour || at.Sub(now) > time.Hour+15*time.Minute {
		t.Errorf("the backoff passed an hour: %v", at.Sub(now))
	}
	if st, at := tr.next(30, now.Add(-25*time.Hour), now); st != "needs_attention" || at.IsZero() {
		t.Errorf("a day of transient failures: %s %v (it needs attention and is still retried)", st, at)
	}
	if st, at := (failure{Class: classPermanent, Reason: "auth"}).next(1, now, now); st != "needs_attention" || !at.IsZero() {
		t.Errorf("permanent: %s %v", st, at)
	}
	if backoff(0, time.Second, time.Minute) != time.Second || backoff(3, time.Second, time.Minute) != 8*time.Second || backoff(100, time.Second, time.Minute) != time.Minute {
		t.Error("backoff")
	}
}

// Pauses: an unknown end grows one step per pause (parallel failures while it is in force don't stack), a known end
// replaces a guess, a success lifts a model pause only when the run started after it, and a paused model is never
// asked (the review queue waits instead).
func TestPauses(t *testing.T) {
	testHome(t)
	start := time.Now().Truncate(time.Second)
	clock := stubPollClock(t, start)
	u1 := setPause("model:x", time.Time{}, "x limit")
	if u := setPause("model:x", time.Time{}, "x limit"); u1.Sub(start) != 5*time.Minute || !u.Equal(u1) {
		t.Fatalf("unknown ends: %v, then %v (a failure in flight added a step)", u1.Sub(start), u.Sub(start))
	}
	clock.set(u1)
	if u2 := setPause("model:x", time.Time{}, "x limit"); u2.Sub(u1) != 10*time.Minute {
		t.Fatalf("the next pause didn't grow: %v", u2.Sub(u1))
	}
	known := u1.Add(2 * time.Minute)
	if got := setPause("model:x", known, "x limit"); !got.Equal(known) {
		t.Fatalf("a known end didn't replace the guess: %v", got)
	}
	if !strings.Contains(configText("pauses"), "model:x") {
		t.Fatal("a model pause isn't kept in the database")
	}
	clock.set(u1.Add(3 * time.Minute))
	if until, _ := pausedFor("model:x"); !until.IsZero() {
		t.Fatal("still paused after the reset")
	}
	before := clock.now
	clock.set(before.Add(time.Second))
	noteModelRun("y", clock.now, &ModelError{Class: "usage_limit", Msg: "429", Provider: "y"})
	if until, _ := pausedFor("model:y"); until.IsZero() {
		t.Fatal("a usage limit didn't pause the provider")
	}
	noteModelRun("y", before, nil) // a run in flight when the limit hit gets through: the pause stays
	if until, _ := pausedFor("model:y"); until.IsZero() {
		t.Fatal("a run started before the limit lifted the pause")
	}
	noteModelRun("y", clock.now, nil)
	if until, _ := pausedFor("model:y"); !until.IsZero() {
		t.Fatal("a success didn't lift the pause")
	}
}

// A review that hits the usage limit pauses at its checkpoint (not failed): GitHub reads "Paused…" without amounts,
// waiting reviews stay queued, and at the reset prism resumes it once, carrying its attempts on.
func TestReviewPausesAtUsageLimit(t *testing.T) {
	testHome(t)
	start := time.Now().Truncate(time.Minute)
	clock := stubPollClock(t, start)
	reset := start.Add(90 * time.Minute)
	rv := &Review{ID: "acme-api-7-a", Status: "error", Error: "Claude usage limit reached: 5-hour limit", CreatedAt: start.Format(time.RFC3339), StartedAt: start.Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 7, HeadSHA: "h1"}, Trigger: &Trigger{Source: "github"}}
	putReview(t, rv)
	reviewEnded(rv, &ModelError{Class: "usage_limit", Msg: "5-hour limit, $3.20 spent", Provider: activeProvider(), Until: reset}, false)
	rv.save()
	if rc := rv.Recovery; rc == nil || rc.State != "paused" || rc.Reason != "model_limit" || rc.Until != reset.UTC().Format(time.RFC3339) {
		t.Fatalf("recovery: %+v", rv.Recovery)
	}
	w, _ := getWork("review:" + rv.ID)
	if w.Status != "paused" || w.NextAt == nil || !w.NextAt.Equal(reset) {
		t.Fatalf("work: %+v", w)
	}
	body := renderSticky(rv, start)
	if !strings.Contains(body, "Paused: the model's usage limit is reached; prism continues automatically at "+reset.UTC().Format("15:04 UTC")) || strings.Contains(body, "$") {
		t.Fatalf("sticky: %s", body)
	}
	if st := triggerStatus(rv); st.Status != "running" || !strings.Contains(st.Error, "Paused") {
		t.Fatalf("the Action would fail a paused review: %+v", st)
	}
	// a review waiting for its turn waits for the reset instead of "Not started"
	if why, until := (&Review{Trigger: &Trigger{Source: "github"}}).pausedAtTurn(); why == "" || !until.Equal(reset) {
		t.Fatalf("at its turn: %q %v", why, until)
	}

	var resumed []string
	old := resumeLaunch
	t.Cleanup(func() { resumeLaunch = old })
	resumeLaunch = func(base *Review, _ *Trigger) (*Review, error) {
		resumed = append(resumed, base.ID)
		nr := &Review{ID: base.ID + "-r", Status: "running", CreatedAt: clock.now.Format(time.RFC3339), PR: base.PR, base: base}
		putReview(t, nr)
		reviewQueued(nr)
		base.mu.Lock()
		base.ResumedBy = nr.ID
		base.mu.Unlock()
		return nr, nil
	}
	recoveryTick(start.Add(time.Hour))
	if len(resumed) != 0 {
		t.Fatal("resumed before the reset")
	}
	clock.set(reset.Add(time.Second))
	recoveryTick(reset.Add(time.Second))
	recoveryTick(reset.Add(2 * time.Second))
	if len(resumed) != 1 || resumed[0] != rv.ID {
		t.Fatalf("resumed %v, want once", resumed)
	}
	if w, _ := getWork("review:" + rv.ID); w.Status != "done" {
		t.Fatalf("the paused review's work: %s", w.Status)
	}
	if w, _ := getWork("review:" + rv.ID + "-r"); w.Attempts != 1 || w.Status != "queued" {
		t.Fatalf("the resume didn't carry the attempts: %+v", w)
	}
	if getReview(rv.ID).Recovery != nil {
		t.Fatal("the resumed review still says it is paused")
	}
	if st := triggerStatus(rv); st.Status != "superseded" || st.ReplacedBy != rv.ID+"-r" {
		t.Fatalf("the Action doesn't follow the resume: %+v", st)
	}
}

// A paused model keeps a review waiting in the queue (it says until when), and it runs once the pause lifts.
func TestReviewWaitsInQueueWhilePaused(t *testing.T) {
	testHome(t)
	setPause("model:"+activeProvider(), time.Now().Add(300*time.Millisecond), "Claude usage limit reached")
	rv := &Review{ID: "acme-api-8-w", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 8}, Trigger: &Trigger{Source: "github"}}
	putReview(t, rv)
	t0 := time.Now()
	err := rv.run(context.Background()) // after the wait it goes on to GitHub, which isn't there in tests
	if time.Since(t0) < 250*time.Millisecond || err == nil || strings.HasPrefix(err.Error(), notStartedPrefix) {
		t.Fatalf("it didn't wait in the queue: %v after %v", err, time.Since(t0))
	}
	waited := false
	for _, e := range rv.events {
		waited = waited || strings.HasPrefix(e.Message, "Waiting: Claude usage limit reached; continues at")
	}
	if !waited || rv.StartedAt == "" {
		t.Fatalf("events %+v", rv.events)
	}
}

// Over the budget a waiting review pauses (no end known); raising the budget continues it.
func TestBudgetRaiseContinuesPaused(t *testing.T) {
	testHome(t)
	updateSettings(func(s *Settings) { s.MonthlyBudget = 1 })
	recordSpend(5, 10, 10)
	rv := &Review{ID: "acme-api-9-b", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 9}, Trigger: &Trigger{Source: "github"}}
	putReview(t, rv)
	err := rv.run(context.Background())
	rv.Status, rv.Error = "error", err.Error()
	reviewEnded(rv, err, false)
	if rc := rv.Recovery; rc == nil || rc.State != "paused" || rc.Reason != "budget" {
		t.Fatalf("over budget: %v %+v", err, rv.Recovery)
	}
	if p := publicRecovery(rv.Recovery); !strings.Contains(p, "budget") || strings.Contains(p, "$") {
		t.Fatalf("public: %q", p)
	}
	var resumed int
	old := resumeLaunch
	t.Cleanup(func() { resumeLaunch = old })
	resumeLaunch = func(base *Review, _ *Trigger) (*Review, error) {
		resumed++
		nr := &Review{ID: base.ID + "-r", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: base.PR}
		putReview(t, nr)
		return nr, nil
	}
	recoveryTick(time.Now())
	if resumed != 0 {
		t.Fatal("continued over the budget")
	}
	updateSettings(func(s *Settings) { s.MonthlyBudget = 100 })
	recoveryTick(time.Now())
	if resumed != 1 {
		t.Fatalf("raising the budget didn't continue it: %d", resumed)
	}
}

// Every kind of work goes through one runner: a transient failure (the database dropping) is retried with backoff,
// a success clears it, a permanent failure waits for a person's Retry, and Dismiss ends it.
func TestWorkRunnerRetries(t *testing.T) {
	testHome(t)
	start := time.Now().Truncate(time.Second)
	stubPollClock(t, start)
	var calls int
	errs := []error{&pgconn.PgError{Code: "57P01", Message: "terminating connection"}, nil, &APIError{401, "Bad credentials"}, nil}
	workers["test"] = func(Work) error { calls++; return errs[calls-1] }
	t.Cleanup(func() { delete(workers, "test") })
	w, f := workFailed("test", "a", "A test job", errors.New("dial tcp: connection refused"))
	if f.Class != classTransient || w.Status != "retrying" || w.Attempts != 1 || w.NextAt == nil {
		t.Fatalf("first failure: %+v", w)
	}
	if recoveryTick(start) != 0 {
		t.Fatal("retried before its time")
	}
	recoveryTick(w.NextAt.Add(time.Second)) // the database drops during the retry
	if w, _ = getWork("test:a"); w.Status != "retrying" || w.Attempts != 2 || w.Reason != "database" {
		t.Fatalf("second failure: %+v", w)
	}
	recoveryTick(w.NextAt.Add(time.Second))
	if w, _ = getWork("test:a"); w.Status != "done" || w.Attempts != 0 {
		t.Fatalf("after the success: %+v", w)
	}
	workFailed("test", "a", "", errors.New("weird"))
	if err := runWorkNow(t, "test:a"); err != nil {
		t.Fatal(err)
	}
	if w, _ = getWork("test:a"); w.Status != "needs_attention" || w.NextAt != nil || w.Reason != "auth" || w.Fix == "" {
		t.Fatalf("a permanent failure: %+v", w)
	}
	recoveryTick(start.Add(48 * time.Hour))
	if calls != 3 {
		t.Fatalf("a permanent failure was retried by itself: %d calls", calls)
	}
	if err := runWorkNow(t, "test:a"); err != nil || calls != 4 {
		t.Fatalf("Retry: %v, %d calls", err, calls)
	}
	if w, _ = getWork("test:a"); w.Status != "done" {
		t.Fatalf("after Retry: %+v", w)
	}
}

// A retry that doesn't run (polling paused by GitHub's limit) leaves its row waiting again, never "running" with
// nobody to end it (hidden from Problems and counted as a crash at the next start).
func TestSkippedRetryWaitsAgain(t *testing.T) {
	testHome(t)
	stubPollClock(t, time.Now().Truncate(time.Second))
	s, _ := testSched(t, time.Now(), &Job{ID: "poll", Title: "Poll", Kind: kindInterval, Every: 10 * time.Minute, Polls: true,
		Run: func() (RunOut, error) { return RunOut{}, nil }})
	s.load()
	old := sched
	sched = s
	t.Cleanup(func() { sched = old })
	workFailed("job", "poll", "Poll", &APIError{429, "slow down"})
	setPause("github", pollClock().Add(time.Hour), "test")
	t.Cleanup(func() { clearPause("github") })
	if err := runWorkNow(t, "job:poll"); err != nil {
		t.Fatal(err)
	}
	s.wg.Wait()
	if w, _ := getWork("job:poll"); w.Status != "retrying" || w.NextAt == nil {
		t.Fatalf("the skipped retry left %+v", w)
	}
}

// Resume now lifts the model's pause: the admin says the limit is gone, so the work runs instead of waiting out
// prism's guess.
func TestResumeNowLiftsThePause(t *testing.T) {
	testHome(t)
	setPause("model:"+activeProvider(), time.Now().Add(time.Hour), "Claude usage limit reached")
	ran := make(chan struct{}, 1)
	workers["test"] = func(Work) error {
		if until, _ := modelPaused(); !until.IsZero() {
			return errors.New("still paused")
		}
		ran <- struct{}{}
		return nil
	}
	t.Cleanup(func() { delete(workers, "test") })
	dbExec(`INSERT INTO work (id, kind, target, status, class, reason, next_at) VALUES ('test:p', 'test', 'p', 'paused', 'limit', 'model_limit', now() + interval '1 hour')`)
	if err := retryWork("test:p"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("Resume now didn't run the work under the pause")
	}
	waitUntil(t, "the work to end", func() bool { w, _ := getWork("test:p"); return w.Status == "done" })
}

// A person's Post of a review whose automatic post failed for good ends that failure: it leaves Problems.
func TestManualPostEndsTheFailedPost(t *testing.T) {
	hookEnv(t)
	old := postReview
	t.Cleanup(func() { postReview = old })
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) {
		return "https://github.com/acme/api/pull/31#pullrequestreview-1", nil
	}
	rv := &Review{ID: "acme-api-31-m", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 31, HeadSHA: "h"}}
	putReview(t, rv)
	if w, _ := workFailed("post", rv.ID, reviewTitle(rv), &APIError{403, "Resource not accessible by integration"}); w.Status != "needs_attention" {
		t.Fatalf("the failed post: %+v", w)
	}
	if _, err := submitReview(rv, "COMMENT", "Looks fine", map[string]string{}, false); err != nil {
		t.Fatal(err)
	}
	if w, _ := getWork("post:" + rv.ID); w.Status != "done" {
		t.Fatalf("still in Problems after the person's post: %+v", w)
	}
}

// runWorkNow is the Retry button, waited for.
func runWorkNow(t *testing.T, id string) error {
	t.Helper()
	w, ok := getWork(id)
	if !ok {
		return fmt.Errorf("no work %s", id)
	}
	if err := dbExec(`UPDATE work SET status = 'retrying', next_at = now() WHERE id = $1`, id); err != nil {
		return err
	}
	w.Status = "retrying"
	runWork(w)
	return nil
}

// At start, work that was running when prism stopped is retried; work that was running at two stops in a row (a
// crash loop) needs a person instead.
func TestRecoverAtStartCrashLoop(t *testing.T) {
	testHome(t)
	dbExec(`INSERT INTO work (id, kind, target, status, crashes) VALUES ('job:a', 'job', 'a', 'running', 0), ('job:b', 'job', 'b', 'running', 1)`)
	recoverAtStart()
	if w, _ := getWork("job:a"); w.Status != "retrying" || w.Reason != "crash" || w.Crashes != 1 {
		t.Fatalf("one stop: %+v", w)
	}
	if w, _ := getWork("job:b"); w.Status != "needs_attention" || w.Reason != "crash_loop" || w.NextAt != nil {
		t.Fatalf("two stops: %+v", w)
	}
}

// A post cut off by two stops in a row needs a person, and its review says so (the page then shows needs attention,
// not "Posting"); one stop is retried, and the review says that too.
func TestRecoverAtStartPostCrashShowsOnTheReview(t *testing.T) {
	testHome(t)
	mk := func(id string) *Review {
		rv := &Review{ID: id, Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 24, HeadSHA: "h"}}
		putReview(t, rv)
		return rv
	}
	loop, once := mk("acme-api-24-a"), mk("acme-api-25-a")
	dbExec(`INSERT INTO work (id, kind, target, status, crashes) VALUES ($1, 'post', $2, 'running', 1), ($3, 'post', $4, 'running', 0)`,
		"post:"+loop.ID, loop.ID, "post:"+once.ID, once.ID)
	recoverAtStart()
	if rc := getReview(loop.ID).Recovery; rc == nil || rc.State != "needs_attention" || rc.Reason != "crash_loop" || rc.Fix == "" {
		t.Fatalf("crash loop: the review shows %+v", rc)
	}
	if rc := getReview(once.ID).Recovery; rc == nil || rc.State != "retrying" || rc.Reason != "crash" {
		t.Fatalf("one stop: the review shows %+v", rc)
	}
	var doc string
	dbScan(`SELECT doc::text FROM reviews WHERE id = $1`, []any{loop.ID}, &doc)
	if !strings.Contains(doc, "crash_loop") {
		t.Fatalf("not saved: %s", doc)
	}
	postEnded(getReview(loop.ID), nil) // the Retry posted it
	if rc := getReview(loop.ID).Recovery; rc != nil {
		t.Fatalf("after the post: %+v", rc)
	}
}

// Posting: a GitHub blip (502, a timeout, a secondary rate limit) is retried by the outbox, not handed to a person;
// a 401 or 404 is; and however many tries it takes, GitHub gets the review once.
func TestPostRetriedExactlyOnce(t *testing.T) {
	hookEnv(t)
	start := time.Now().Truncate(time.Second)
	clock := stubPollClock(t, start)
	var posted []string
	var fail []error
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	onPR := map[string]string{}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return nil, onPR, nil }
	postReview = func(_ *GH, _ PRInfo, _, _, body string, _ []map[string]any) (string, error) {
		if len(fail) > 0 {
			err := fail[0]
			fail = fail[1:]
			return "", err
		}
		posted = append(posted, body)
		return "https://github.com/acme/api/pull/3#review", nil
	}
	mk := func(id string) *Review {
		rv := &Review{ID: id, Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 3, HeadSHA: "h"}, SummaryBody: "Summary",
			Findings: []*Finding{{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1}}}
		putReview(t, rv)
		return rv
	}
	rv := mk("acme-api-3-p")
	fail = []error{&APIError{502, "Bad Gateway"}, fmt.Errorf("posting: %w", timeoutErr{}), &APIError{403, "You have exceeded a secondary rate limit"}}
	autoPost(rv)
	if rv.Submitted != nil || rv.PostError != "" || rv.Manual || rv.Recovery == nil || rv.Recovery.State != "retrying" {
		t.Fatalf("a 502 went to a person: %+v %q %+v", rv.Submitted, rv.PostError, rv.Recovery)
	}
	for i := 0; i < 3 && rv.Submitted == nil; i++ {
		w, _ := getWork("post:" + rv.ID)
		if w.NextAt == nil {
			t.Fatalf("no next try: %+v", w)
		}
		clock.set(w.NextAt.Add(time.Second))
		recoveryTick(w.NextAt.Add(time.Second))
	}
	if rv.Submitted == nil || len(posted) != 1 || !strings.Contains(posted[0], reviewMarker(rv.ID)) {
		t.Fatalf("after the retries: %+v, %d posts", rv.Submitted, len(posted))
	}
	if w, _ := getWork("post:" + rv.ID); w.Status != "done" {
		t.Fatalf("outbox: %+v", w)
	}
	recoveryTick(clock.now.Add(24 * time.Hour))
	if len(posted) != 1 {
		t.Fatal("posted twice")
	}

	for _, e := range []error{&APIError{401, "Bad credentials"}, &APIError{404, "Not Found"}} {
		rv := mk(fmt.Sprintf("acme-api-3-%d", e.(*APIError).Status))
		fail = []error{e}
		autoPost(rv)
		w, _ := getWork("post:" + rv.ID)
		if rv.Submitted != nil || rv.PostError == "" || w.Status != "needs_attention" {
			t.Fatalf("%v: not handed to a person: %q %+v", e, rv.PostError, w)
		}
	}
}

// A crash mid-post: the review landed on GitHub but prism stopped before recording it. At start the outbox reads
// prism's marker on the pull request and records the post instead of posting again.
func TestCrashMidPostReconciles(t *testing.T) {
	hookEnv(t)
	var posts int
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) { posts++; return "u", nil }
	rv := &Review{ID: "acme-api-4-c", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 4, HeadSHA: "h"}, SummaryBody: "S",
		Findings: []*Finding{{ID: "f1", Fingerprint: "cccccccccccc", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1}}}
	putReview(t, rv)
	postBegin(rv, postIntent{Head: "h", Findings: []string{"cccccccccccc"}, Summary: true}) // then prism stopped
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) {
		return map[string]bool{"cccccccccccc": true}, map[string]string{"review:" + rv.ID: "https://github.com/acme/api/pull/4#pullrequestreview-9"}, nil
	}
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	recoverAtStart()
	if r := getReview(rv.ID); r.Manual {
		t.Fatal("a post the outbox owns was handed to a person")
	}
	recoveryTick(time.Now().Add(time.Minute))
	r := getReview(rv.ID)
	if posts != 0 || r.Submitted == nil || r.Submitted.URL != "https://github.com/acme/api/pull/4#pullrequestreview-9" {
		t.Fatalf("reconcile: %d posts, %+v", posts, r.Submitted)
	}
	if o := r.Findings[0].Outcome; o != "posted" { // the watcher follows its thread
		t.Fatalf("a landed comment isn't labelled posted: %q", o)
	}
}

// The "nothing new" note carries the outbox's marker: a retry after its answer was lost finds it on the pull request,
// settles the review with it, and doesn't post a second note.
func TestNothingNewNoteLandsOnce(t *testing.T) {
	hookEnv(t)
	var posts int
	var body string
	old := postReview
	t.Cleanup(func() { postReview = old })
	rv := &Review{ID: "acme-api-5-n", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 5, HeadSHA: "h"}}
	putReview(t, rv)
	postReview = func(_ *GH, _ PRInfo, _, _, b string, _ []map[string]any) (string, error) {
		posts++
		body = b
		return "", &APIError{502, "Bad Gateway"} // GitHub took it, the answer was lost
	}
	if _, err := postNothingNew(rv, "no new comments"); err == nil || posts != 1 {
		t.Fatalf("first note: %v, %d posts", err, posts)
	}
	// the pull request as GitHub keeps it
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/reviews") && r.URL.Query().Get("page") == "1" {
			json.NewEncoder(w).Encode([]map[string]any{{"id": 7, "body": fitReviewBody(body), "user": map[string]string{"login": "prism"},
				"html_url": "https://github.com/acme/api/pull/5#pullrequestreview-7", "submitted_at": "2026-01-01T00:00:00Z"}})
			return
		}
		w.Write([]byte("[]"))
	}))
	oldBase, oldLogin := ghAPIBase, prismLogin
	t.Cleanup(func() { srv.Close(); ghAPIBase, prismLogin = oldBase, oldLogin; etags.reset(); resetRate() })
	ghAPIBase, prismLogin = srv.URL+"/", func() string { return "" }
	etags.reset()
	resetRate()
	on, said, err := prismMarkers(&GH{token: "t"}, "acme", "api", 5)
	if err != nil || !postLanded(rv, on, said, "", nil, true) || posts != 1 {
		t.Fatalf("the note's marker wasn't found: %v %v", err, said)
	}
	if s := getReview(rv.ID).Submitted; s == nil || s.None == "" || s.URL != "https://github.com/acme/api/pull/5#pullrequestreview-7" {
		t.Fatalf("not settled as a nothing-new post: %+v", s)
	}
}

// Webhook deliveries are stored before they are processed: a redelivery (even after a restart) is ignored by its id,
// and one a crash cut off is processed again at start.
func TestWebhookDeliveriesDurable(t *testing.T) {
	h, secret, launched := hookEnv(t)
	body := `{"action":"synchronize","repository":{"full_name":"acme/api"},"sender":{"login":"dev"},"pull_request":{"number":7,"draft":false,"state":"open"}}`
	hdr := map[string]string{"X-GitHub-Event": "pull_request", "X-GitHub-Delivery": "dlv-1", "X-Hub-Signature-256": sign(secret, body)}
	if w := do(t, h, "POST", "/hooks/github", body, hdr); w.Code != 202 || len(*launched) != 1 {
		t.Fatalf("first delivery: %d %s", w.Code, w.Body)
	}
	if w, _ := getWork("webhook:dlv-1"); w.Status != "done" || string(w.body) != "{}" {
		t.Fatalf("processed delivery: %+v %s", w, w.body)
	}
	seen.reset() // a restart: memory forgets
	if w := do(t, h, "POST", "/hooks/github", body, hdr); !strings.Contains(w.Body.String(), "already handled") || len(*launched) != 1 {
		t.Fatalf("redelivery after a restart: %s (%d launches)", w.Body, len(*launched))
	}
	// a delivery stored, then prism stopped before processing it
	b, _ := json.Marshal(map[string]string{"event": "pull_request", "payload": strings.Replace(body, `"number":7`, `"number":8`, 1)})
	dbExec(`INSERT INTO work (id, kind, target, status, body) VALUES ('webhook:dlv-2', 'webhook', 'dlv-2', 'running', $1)`, b)
	recoverAtStart()
	recoveryTick(time.Now().Add(time.Minute))
	if len(*launched) != 2 || !strings.HasSuffix((*launched)[1].URL, "/pull/8") {
		t.Fatalf("the cut-off delivery wasn't processed again: %+v", *launched)
	}
	if w, _ := getWork("webhook:dlv-2"); w.Status != "done" {
		t.Fatalf("reprocessed delivery: %+v", w)
	}
}

// The Problems page lists what needs attention first, and Retry and Dismiss work; the banner counts them.
func TestProblemsAPI(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	workFailed("job", "watch", "Pull request watcher", &APIError{401, "Bad credentials"})
	workFailed("job", "dream", "Nightly dreaming", errors.New("connection reset by peer"))
	w := do(t, h, "GET", "/api/problems", "", tok)
	var out struct{ Items []Work }
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || len(out.Items) != 2 || out.Items[0].Status != "needs_attention" || out.Items[0].Message == "" || out.Items[0].Link != "#/schedules?job=watch" {
		t.Fatalf("problems: %d %s", w.Code, w.Body)
	}
	if b := problemsBrief(true); b["attention"] != 1 || b["waiting"] != 1 {
		t.Fatalf("brief: %v", b)
	}
	if w := do(t, h, "POST", "/api/problems/job:watch/dismiss", "", tok); w.Code != 200 {
		t.Fatalf("dismiss: %d %s", w.Code, w.Body)
	}
	if w, _ := getWork("job:watch"); w.Status != "done" {
		t.Fatalf("dismissed: %+v", w)
	}
	if w := do(t, h, "POST", "/api/problems/job:nope/retry", "", tok); w.Code != 404 {
		t.Fatalf("retry of nothing: %d", w.Code)
	}
}

// A decision written after the fact (a review posted on GitHub) that the database refuses isn't lost: it becomes
// decisions work, and the runner writes it once the database takes it.
func TestRecordDecisionsKeepsAFailedWrite(t *testing.T) {
	testHome(t)
	if err := dbExec(`ALTER TABLE decisions RENAME TO decisions_off`); err != nil {
		t.Fatal(err)
	}
	d := Decision{At: time.Now().Format(time.RFC3339), Repo: "acme/api", ReviewID: "acme-api-21-x", Fingerprint: "fp1", Category: "bug", Outcome: "posted"}
	recordDecisions("acme/api", d)
	var id, status string
	if err := dbScan(`SELECT id, status FROM work WHERE kind = 'decisions'`, nil, &id, &status); err != nil || status != "retrying" {
		t.Fatalf("no decisions work kept: %v %q", err, status)
	}
	if err := dbExec(`ALTER TABLE decisions_off RENAME TO decisions`); err != nil {
		t.Fatal(err)
	}
	recoveryTick(time.Now())
	ds := loadDecisions("acme/api", time.Time{})
	if len(ds) != 1 || ds[0].ReviewID != d.ReviewID || ds[0].Outcome != "posted" {
		t.Fatalf("decisions after the retry: %+v", ds)
	}
	if w, _ := getWork(id); w.Status != "done" {
		t.Fatalf("work %s: %s", id, w.Status)
	}
	recoveryTick(time.Now())
	if n := len(loadDecisions("acme/api", time.Time{})); n != 1 {
		t.Fatalf("written %d times", n)
	}
}

// High usage with no known reset (or a reading whose reset has passed) is a warning, not a limit: an automatic review
// waits alone and looks again, and the provider isn't paused for everyone else.
func TestHighUsageDoesntPauseTheProvider(t *testing.T) {
	testHome(t)
	old := lastRL.Load()
	t.Cleanup(func() { lastRL.Store(old); clearPause("model:" + activeProvider()) })
	updateSettings(func(s *Settings) { s.Provider = ProviderCfg{Name: provClaudeCode} })
	for _, rl := range []*RateLimit{{FiveHour: 0.85}, {FiveHour: 0.95, ResetsAt: time.Now().Add(-time.Hour).Unix()}} {
		lastRL.Store(rl)
		rv := &Review{ID: fmt.Sprintf("acme-api-9-hu%d", rl.ResetsAt), Status: "running", CreatedAt: time.Now().Format(time.RFC3339),
			PR: PRInfo{Owner: "acme", Repo: "api", Number: 9}, Trigger: &Trigger{Source: "github"}}
		putReview(t, rv)
		if rl.ResetsAt != 0 { // that window has reset: nothing holds the review at its turn
			if why, _ := rv.pausedAtTurn(); why != "" {
				t.Fatalf("a past reading held the review: %q", why)
			}
			continue
		}
		err := rv.run(context.Background())
		reviewEnded(rv, err, false)
		if u, _ := pausedFor("model:" + activeProvider()); !u.IsZero() {
			t.Fatalf("high usage paused the provider until %v (%v)", u, err)
		}
		w, _ := getWork("review:" + rv.ID)
		if w.Status != "paused" || w.Reason != "model_limit" || w.NextAt == nil || !w.NextAt.After(time.Now()) {
			t.Fatalf("the review itself doesn't wait: %v %+v", err, w)
		}
	}
}

// Resume now on a pause itself (a chat or dreaming set it, no work row to retry) lifts it, and the work waiting on it
// is due at once instead of at the guessed end.
func TestResumeAPause(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	scope := "model:" + activeProvider()
	t.Cleanup(func() { clearPause(scope) })
	until := setPause(scope, time.Now().Add(time.Hour), "Claude usage limit reached")
	workFailed("job", "dream acme/api#tidy", "Dreaming", pauseErr{reason: "model_limit", why: "paused", until: until})
	var out struct {
		Pauses []struct{ Label, Scope string }
	}
	w := do(t, h, "GET", "/api/problems", "", tok)
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Pauses) != 1 || out.Pauses[0].Scope != scope {
		t.Fatalf("pauses: %s", w.Body)
	}
	if w := do(t, h, "POST", "/api/problems/pauses/"+scope+"/clear", "", tok); w.Code != 200 {
		t.Fatalf("resume: %d %s", w.Code, w.Body)
	}
	if u, _ := pausedFor(scope); !u.IsZero() {
		t.Fatal("the pause stayed")
	}
	if wk, _ := getWork("job:dream acme/api#tidy"); wk.NextAt == nil || wk.NextAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("the paused work still waits for the guessed end: %+v", wk)
	}
}

// A Bypass while prism's post waits for the outbox's retry is refused: GitHub may have the comment already (it took
// the review, then answered 502), and a discard would leave it there unanswered while prism records a dismissal.
func TestBypassRefusedWhilePostIsRetried(t *testing.T) {
	testHome(t)
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return nil, nil, nil }
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) {
		return "", &APIError{502, "Bad Gateway"}
	}
	f := &Finding{ID: "f1", Fingerprint: "bbbbbbbbbbbb", Status: "verified", Selected: true, InDiff: true, Path: "a.js", Line: 1, Severity: "low", Category: "style", Title: "t", Body: "b"}
	rv := storeReview(t, f)
	autoPost(rv)
	if rv.Recovery == nil || rv.Submitted != nil {
		t.Fatalf("the post isn't being retried: %+v", rv.Recovery)
	}
	_, _, _, _, err := bypassFinding(rv, "f1", "wrong", "", "alice", false)
	var ce codeErr
	if !errors.As(err, &ce) || ce.code != 409 || f.Bypassed != nil || f.Outcome != "" {
		t.Fatalf("bypass during the retry: %v %+v %q", err, f.Bypassed, f.Outcome)
	}
}

// A same-change Post whose answer was lost (GitHub took the comment, then answered 502) is found by its marker and
// recorded, not posted again; and a Bypass while it posts is refused instead of being overwritten.
func TestSameChangePostIsExactlyOnce(t *testing.T) {
	testHome(t)
	oldPost, oldOn, oldMeta := askComment, postedOnPR, ghRepoMeta
	t.Cleanup(func() {
		askComment, postedOnPR, ghRepoMeta = oldPost, oldOn, oldMeta
		repoMetas.Range(func(k, _ any) bool { repoMetas.Delete(k); return true })
	})
	ghRepoMeta = func(string, string) (repoMeta, error) { return repoMeta{}, nil }
	said := map[string]string{}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return nil, said, nil }
	var bodies []string
	askComment = func(_, _ string, _ int, body string) (int64, string, error) {
		bodies = append(bodies, body)
		if m := sameIDMarker.FindStringSubmatch(body); m != nil {
			said["same:"+m[1]] = "https://example.test/c/9"
		}
		return 0, "", &APIError{502, "Bad Gateway"}
	}
	s := &SameChange{ID: "s1", Kind: "bug", Repo: "acme/web", Path: "x.go", Line: 3, Title: "Same change in acme/web", Body: "b", Fingerprint: "cccccccccccc"}
	rv := storeReview(t)
	rv.SameChange = []*SameChange{s}
	url, err := postSameChange(rv, "s1", "")
	if err != nil || url != "https://example.test/c/9" || s.Outcome != "posted" || len(bodies) != 1 || !strings.Contains(bodies[0], summaryMarker) {
		t.Fatalf("lost answer: %v %q %q %d", err, url, s.Outcome, len(bodies))
	}
	// the claim a Post holds: a Bypass waits for it
	s.Outcome = ""
	sameBusy.Store(samePostKey(rv.PR, s.Fingerprint), true)
	err = bypassSameChange(rv, "s1", false, &FindingNote{By: "ana", Reason: "prism is wrong"}, "")
	sameBusy.Delete(samePostKey(rv.PR, s.Fingerprint))
	var ce codeErr
	if !errors.As(err, &ce) || ce.code != 409 || s.Outcome != "" {
		t.Fatalf("bypass during a post: %v %q", err, s.Outcome)
	}
	// pressed again with the comment there: recorded, nothing posted
	if _, err := postSameChange(rv, "s1", ""); err != nil || len(bodies) != 1 || s.Outcome != "posted" {
		t.Fatalf("posted again: %v %d", err, len(bodies))
	}
}

// A review the workers can't read (a failed query, a broken row) is a failure to retry, never "gone": the post
// outbox keeps its row instead of marking it done, and the review and conversation retries say so too.
func TestRetryWorkersDontTakeAReadFailureForGone(t *testing.T) {
	testHome(t)
	if err := dbExec(`INSERT INTO reviews (id, repo, number, status, created_at, card, doc) VALUES ('broken-1', 'acme/api', 1, 'done', now(), '{}', '[]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := getReviewErr("broken-1"); err == nil {
		t.Fatal("a row that can't be read is no error")
	}
	if r, err := getReviewErr("no-such-review"); r != nil || err != nil {
		t.Fatalf("a review that isn't there: %v %v", r, err)
	}
	if err := retryPost(Work{ID: "post|broken-1", Target: "broken-1"}); err == nil || err == errLater {
		t.Fatalf("retryPost: %v", err)
	}
	if err := retryReview(Work{Target: "broken-1"}); err == nil {
		t.Fatal("retryReview took it for gone")
	}
	if err := retryThread(Work{Target: "broken-1 0123456789ab reply"}); err == nil {
		t.Fatal("retryThread took it for gone")
	}
	if err := retrySticky(Work{Target: "broken-1"}); err == nil {
		t.Fatal("retrySticky took it for gone")
	}
	// the database is gone: the description re-check is retried, not ended as "no review"
	good := pool()
	down, _ := pgxpool.New(context.Background(), testDB)
	down.Close()
	dbPool.Store(down)
	err := prDescRecheck(prDescWork{Owner: "acme", Name: "api", Num: 1, Title: "t", Body: "b"})
	dbPool.Store(good)
	if err == nil {
		t.Fatal("prDescRecheck took a failed read for no review")
	}
}

// Deliveries GitHub couldn't make while prism was down are asked for again from the app's delivery log: one that never
// succeeded and that prism never stored, at its newest attempt; not one that succeeded, one prism stored (its own
// failure is retried from the work table), or one older than the last read.
func TestRecoverMissedDeliveries(t *testing.T) {
	testHome(t)
	f := newFakeGitHubApp(t)
	if err := updateSettings(func(s *Settings) { s.GitHubApp = GitHubAppCfg{ID: 4242, ClientID: "Iv1.abc123", PEM: f.pem} }); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	var mu sync.Mutex
	var redelivered []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/")
		switch {
		case r.Method == "GET" && p == "app/hook/deliveries" && r.URL.Query().Get("cursor") == "":
			w.Header().Set("Link", fmt.Sprintf(`<%s/app/hook/deliveries?per_page=100&cursor=p2>; rel="next"`, srv.URL))
			fmt.Fprintf(w, `[{"id":9,"guid":"g-missed","delivered_at":%q,"status_code":502},{"id":8,"guid":"g-ok","delivered_at":%q,"status_code":200},
				{"id":7,"guid":"g-ok","delivered_at":%q,"status_code":0},{"id":6,"guid":"g-stored","delivered_at":%q,"status_code":503}]`,
				at(time.Minute), at(2*time.Minute), at(3*time.Minute), at(4*time.Minute))
		case r.Method == "GET" && p == "app/hook/deliveries":
			w.Header().Set("Link", fmt.Sprintf(`<%s/app/hook/deliveries?per_page=100&cursor=p3>; rel="next"`, srv.URL))
			fmt.Fprintf(w, `[{"id":5,"guid":"g-missed","delivered_at":%q,"status_code":0},{"id":4,"guid":"g-older","delivered_at":%q,"status_code":0}]`,
				at(5*time.Minute), at(4*24*time.Hour))
		case r.Method == "POST" && strings.HasSuffix(p, "/attempts"):
			redelivered = append(redelivered, p)
			w.WriteHeader(202)
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(404)
			fmt.Fprintf(w, `{"message":"unexpected %s %s"}`, r.Method, p)
		}
	}))
	t.Cleanup(srv.Close)
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })

	if n, err := recoverDeliveries(); err != nil || n != 0 || len(redelivered) != 0 {
		t.Fatalf("without a live webhook nothing is asked for: %d %v %v", n, err, redelivered)
	}
	if err := dbExec(`INSERT INTO webhook_seen (repo, last_at) VALUES ('acme/api', now())`); err != nil {
		t.Fatal(err)
	}
	deliveryArrived("g-stored", "issue_comment", []byte(`{}`))
	n, err := recoverDeliveries()
	if err != nil || n != 1 || len(redelivered) != 1 || redelivered[0] != "app/hook/deliveries/9/attempts" {
		t.Fatalf("redelivered %d (%v): %v", n, err, redelivered)
	}
	var last time.Time
	if !getConfig("hook_recovered_at", &last) || last.IsZero() {
		t.Error("the read is remembered, so the next one starts there")
	}
}

// A review left running by a stop that the start can't read is never taken for gone: it is work the runner retries
// (shown in Problems), and once it reads, it is marked interrupted and resumed like the others.
func TestRecoverUnreadableRunningReview(t *testing.T) {
	testHome(t)
	rv := &Review{ID: "acme-api-9-zombie", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 9}, Trigger: &Trigger{Source: "github"}}
	putReview(t, rv)
	store.Lock()
	delete(store.m, rv.ID) // a new process: nothing in memory
	store.Unlock()
	if err := dbExec(`UPDATE reviews SET doc = jsonb_set(doc, '{findings}', '"not a list"') WHERE id = $1`, rv.ID); err != nil {
		t.Fatal(err)
	}
	var resumed []string
	old := resumeLaunch
	t.Cleanup(func() { resumeLaunch = old })
	resumeLaunch = func(base *Review, _ *Trigger) (*Review, error) {
		resumed = append(resumed, base.ID)
		return &Review{ID: base.ID + "-r"}, nil
	}
	recoverAtStart()
	w, ok := getWork(workID("review", rv.ID))
	if !ok || w.Status == "done" || len(resumed) != 0 {
		t.Fatalf("an unreadable running review was skipped: %v %+v, resumed %v", ok, w, resumed)
	}
	if err := dbExec(`UPDATE reviews SET doc = jsonb_set(doc, '{findings}', '[]') WHERE id = $1`, rv.ID); err != nil {
		t.Fatal(err)
	}
	runWork(w)
	if len(resumed) != 1 || resumed[0] != rv.ID {
		t.Fatalf("not resumed once readable: %v", resumed)
	}
	if r := getReview(rv.ID); r.Status != "error" || !strings.Contains(r.Error, "interrupted") {
		t.Fatalf("still running with nothing running it: %s %q", r.Status, r.Error)
	}
}
