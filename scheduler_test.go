package main

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

// testSched is a scheduler of these jobs on a fake clock at sT0, over the test's own database.
func testSched(t *testing.T, sT0 time.Time, jobs ...*Job) (*scheduler, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: sT0}
	s := newScheduler(jobs...)
	s.now = clk.now
	return s, clk
}

// tickAt ticks at t and waits for what it started.
func tickAt(s *scheduler, clk *fakeClock, t time.Time) {
	clk.set(t)
	s.tick(t)
	s.wg.Wait()
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

var sT0 = time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

// A job never overlaps itself: a run still going isn't started again, and Run now refuses; one that overran its
// interval is followed at once by the next.
func TestSchedulerNoOverlap(t *testing.T) {
	testHome(t)
	release := make(chan struct{})
	var runs atomic.Int32
	j := &Job{ID: "slow", Title: "Slow", Kind: kindInterval, Every: 15 * time.Minute, MinEvery: 5 * time.Minute, MaxEvery: time.Hour, StartDelay: time.Minute,
		Run: func() (RunOut, error) { runs.Add(1); <-release; return RunOut{Msg: "done"}, nil }}
	s, clk := testSched(t, sT0, j)
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	s.tick(sT0.Add(59 * time.Second))
	if runs.Load() != 0 {
		t.Fatal("ran before its start delay")
	}
	clk.set(sT0.Add(time.Minute))
	s.tick(clk.now())
	waitUntil(t, "the first run", func() bool { return runs.Load() == 1 })
	clk.set(sT0.Add(20 * time.Minute)) // past its interval, still running
	s.tick(clk.now())
	if err := s.runNow("slow", "run by a@acme.com"); err == nil || err.(codeErr).code != 409 {
		t.Fatalf("run now while running: %v", err)
	}
	if v := s.view("slow"); v.Running == nil || v.Running.Outcome != "running" {
		t.Fatalf("view while running: %+v", v)
	}
	if runs.Load() != 1 {
		t.Fatal("started again while running")
	}
	close(release)
	s.wg.Wait()
	if v := s.view("slow"); v.Last == nil || v.Last.Outcome != "ok" || v.Last.Message != "done" || v.Last.By != "schedule" || v.Running != nil {
		t.Fatalf("after the run: %+v", v.Last)
	}
	if n := s.st["slow"].next; !n.Equal(sT0.Add(20 * time.Minute)) {
		t.Fatalf("an overrun is followed at once: next %v", n)
	}
	tickAt(s, clk, sT0.Add(20*time.Minute))
	if runs.Load() != 2 {
		t.Fatalf("the run after an overrun: %d", runs.Load())
	}
	if n := s.st["slow"].next; !n.Equal(sT0.Add(35 * time.Minute)) {
		t.Fatalf("next: %v", n)
	}
	// Run now: at once, and the interval counts from it
	clk.set(sT0.Add(25 * time.Minute))
	if err := s.runNow("slow", "run by a@acme.com"); err != nil {
		t.Fatal(err)
	}
	s.wg.Wait()
	if v := s.view("slow"); runs.Load() != 3 || v.Last.By != "run by a@acme.com" || !v.Next.Equal(sT0.Add(40*time.Minute)) {
		t.Fatalf("run now: %d %+v next %v", runs.Load(), v.Last, v.Next)
	}
	if err := s.runNow("nope", "x"); err == nil || err.(codeErr).code != 404 {
		t.Errorf("unknown job: %v", err)
	}
}

// Disabled jobs don't run; locked ones can't be disabled; event jobs have no Run now.
func TestSchedulerDisabled(t *testing.T) {
	testHome(t)
	var runs atomic.Int32
	count := func() (RunOut, error) { runs.Add(1); return RunOut{}, nil }
	s, clk := testSched(t, sT0,
		&Job{ID: "a", Title: "A", Kind: kindInterval, Every: 10 * time.Minute, MinEvery: 5 * time.Minute, MaxEvery: time.Hour, StartDelay: time.Minute, Run: count},
		&Job{ID: "locked", Title: "Locked", Kind: kindInterval, Every: 10 * time.Minute, MinEvery: 10 * time.Minute, MaxEvery: 10 * time.Minute, Locked: "it must run", Run: count},
		&Job{ID: "ev", Title: "Ev", Kind: kindEvent})
	s.load()
	if err := s.set("a", JobCfg{Enabled: false, Every: 10 * time.Minute}, false); err != nil {
		t.Fatal(err)
	}
	for m := 1; m <= 30; m++ {
		tickAt(s, clk, sT0.Add(time.Duration(m)*time.Minute))
	}
	if got := runs.Load(); got != 3 { // the locked one, at +10, +20, +30: the disabled one never
		t.Fatalf("runs: %d", got)
	}
	if v := s.view("a"); v.Enabled || v.Next != nil || v.Last != nil {
		t.Fatalf("disabled: %+v", v)
	}
	if err := s.set("locked", JobCfg{Enabled: false, Every: 10 * time.Minute}, false); err == nil || !strings.Contains(err.Error(), "it must run") {
		t.Errorf("a locked job turned off: %v", err)
	}
	if err := s.set("locked", JobCfg{Enabled: true, Every: 20 * time.Minute}, false); err == nil || !strings.Contains(err.Error(), "fixed") {
		t.Errorf("a fixed interval changed: %v", err)
	}
	if err := s.set("a", JobCfg{Enabled: true, Every: 2 * time.Minute}, false); err == nil || !strings.Contains(err.Error(), "5 to 60") {
		t.Errorf("below the bounds: %v", err)
	}
	if err := s.runNow("ev", "x"); err == nil {
		t.Error("run now of an event job")
	}
	// turned on again: it runs, its first run in this process being due
	if err := s.set("a", JobCfg{Enabled: true, Every: 10 * time.Minute}, false); err != nil {
		t.Fatal(err)
	}
	tickAt(s, clk, sT0.Add(31*time.Minute))
	if v := s.view("a"); v.Last == nil {
		t.Fatalf("turned on again: %+v", v)
	}
	// an event job off: on() says so, and its runs are only recorded when they happen
	s.set("ev", JobCfg{Enabled: false}, false)
	if s.on("ev") || !s.on("locked") {
		t.Error("on()")
	}
	s.record("ev", "merge of #3", func() (RunOut, error) { return RunOut{Msg: "o/r"}, errors.New("boom") })
	if v := s.view("ev"); v.Last == nil || v.Last.Outcome != "error" || v.Last.By != "merge of #3" || v.When != "On merge into main" {
		t.Errorf("event run: %+v", v)
	}
}

// A run missed while prism was down runs once at start (CatchUp), StartDelay after it; otherwise the next scheduled
// time. Settings and runs come back from the database.
func TestSchedulerOverdueAtStart(t *testing.T) {
	testHome(t)
	mk := func(catchUp bool) *Job {
		return &Job{ID: "scan", Title: "Scan", Kind: kindSchedule, Cron: "0 3 * * *", Presets: []string{"daily", "cron"}, MinGap: time.Hour,
			CatchUp: catchUp, StartDelay: 3 * time.Minute, Run: func() (RunOut, error) { return RunOut{}, nil }}
	}
	s, _ := testSched(t, sT0, mk(true))
	s.load()
	if err := s.set("scan", JobCfg{Enabled: true, Cron: "0 3 * * *", TZ: "UTC"}, false); err != nil {
		t.Fatal(err)
	}
	seed := func(start time.Time) {
		b, _ := jsonText([]JobRun{{Start: start, Outcome: "ok"}})
		if err := dbExec(`UPDATE schedules SET runs = $1 WHERE job = 'scan'`, b); err != nil {
			t.Fatal(err)
		}
	}
	// never ran: overdue
	s1, _ := testSched(t, sT0, mk(true))
	s1.load()
	if n := s1.st["scan"].next; !n.Equal(sT0.Add(3 * time.Minute)) {
		t.Fatalf("never ran: %v", n)
	}
	// last ran two days ago: the 03:00 runs since were missed
	seed(sT0.Add(-57 * time.Hour))
	s2, clk2 := testSched(t, sT0, mk(true))
	s2.load()
	if n := s2.st["scan"].next; !n.Equal(sT0.Add(3 * time.Minute)) {
		t.Fatalf("overdue: %v", n)
	}
	tickAt(s2, clk2, sT0.Add(3*time.Minute))
	if v := s2.view("scan"); v.Last == nil || v.Last.By != "start (overdue)" || !v.Next.Equal(time.Date(2026, 6, 11, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("after the catch-up: %+v next %v", v.Last, v.Next)
	}
	// ran at this morning's 03:00: nothing missed
	seed(time.Date(2026, 6, 10, 3, 0, 0, 0, time.UTC))
	s3, _ := testSched(t, sT0, mk(true))
	s3.load()
	if n := s3.st["scan"].next; !n.Equal(time.Date(2026, 6, 11, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("up to date: %v", n)
	}
	// without CatchUp, a missed run waits for its time
	seed(sT0.Add(-57 * time.Hour))
	s4, _ := testSched(t, sT0, mk(false))
	s4.load()
	if n := s4.st["scan"].next; !n.Equal(time.Date(2026, 6, 11, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("no catch-up: %v", n)
	}
}

// The last 20 runs are kept, newest first, and come back after a restart with the settings; a run prism stopped in
// the middle of is an error.
func TestSchedulerHistoryAndRestart(t *testing.T) {
	testHome(t)
	n := 0
	mk := func(block chan struct{}) *Job {
		return &Job{ID: "j", Title: "J", Kind: kindInterval, Every: 15 * time.Minute, MinEvery: 5 * time.Minute, MaxEvery: time.Hour, StartDelay: time.Minute,
			Run: func() (RunOut, error) {
				if block != nil {
					<-block
				}
				n++
				return RunOut{Msg: fmt.Sprintf("run %d", n)}, nil
			}}
	}
	s, clk := testSched(t, sT0, mk(nil))
	s.load()
	if err := s.set("j", JobCfg{Enabled: true, Every: 30 * time.Minute}, false); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 25; i++ {
		clk.set(sT0.Add(time.Duration(i) * time.Hour))
		if err := s.runNow("j", "run by a@acme.com"); err != nil {
			t.Fatal(err)
		}
		s.wg.Wait()
	}
	runs, _ := s.runsOf("j")
	if len(runs) != 20 || runs[0].Message != "run 25" || runs[19].Message != "run 6" {
		t.Fatalf("kept %d, newest %q, oldest %q", len(runs), runs[0].Message, runs[len(runs)-1].Message)
	}
	s2, _ := testSched(t, sT0.Add(30*time.Hour), mk(nil))
	if err := s2.load(); err != nil {
		t.Fatal(err)
	}
	runs2, _ := s2.runsOf("j")
	if len(runs2) != 20 || runs2[0].Message != "run 25" || !runs2[0].Start.Equal(sT0.Add(25*time.Hour)) {
		t.Fatalf("after a restart: %d %+v", len(runs2), runs2[0])
	}
	if v := s2.view("j"); v.Every != 30 || v.When != "Every 30 minutes" || !v.Custom || v.Default != "Every 15 minutes" {
		t.Fatalf("settings after a restart: %+v", v)
	}
	// stopped in the middle of a run
	block := make(chan struct{})
	s3, clk3 := testSched(t, sT0.Add(40*time.Hour), mk(block))
	s3.load()
	clk3.set(sT0.Add(41 * time.Hour))
	s3.runNow("j", "run by a@acme.com")
	waitUntil(t, "the running run to be saved", func() bool {
		var out string
		dbScan(`SELECT runs->0->>'outcome' FROM schedules WHERE job = 'j'`, nil, &out)
		return out == "running"
	})
	s4, _ := testSched(t, sT0.Add(42*time.Hour), mk(nil))
	s4.load()
	if v := s4.view("j"); v.Last == nil || v.Last.Outcome != "error" || !strings.Contains(v.Last.Message, "stopped") {
		t.Fatalf("a run cut short: %+v", v.Last)
	}
	close(block)
	s3.wg.Wait()
	// reset: back to the defaults
	if err := s4.set("j", JobCfg{}, true); err != nil {
		t.Fatal(err)
	}
	s5, _ := testSched(t, sT0, mk(nil))
	s5.load()
	if v := s5.view("j"); v.Every != 15 || v.Custom {
		t.Fatalf("after a reset: %+v", v)
	}
}

// A job that would spend model usage over the budget, or poll GitHub while the rate-limit guard pauses polling, is
// recorded as skipped instead of running.
func TestSchedulerSkips(t *testing.T) {
	testHome(t)
	var ran atomic.Int32
	run := func() (RunOut, error) { ran.Add(1); return RunOut{}, nil }
	s, clk := testSched(t, sT0,
		&Job{ID: "model", Title: "Model", Kind: kindInterval, Every: 10 * time.Minute, StartDelay: time.Minute, Budget: true, Run: run},
		&Job{ID: "poll", Title: "Poll", Kind: kindInterval, Every: 10 * time.Minute, StartDelay: time.Minute, Polls: true, Run: run},
		&Job{ID: "self", Title: "Self", Kind: kindInterval, Every: 10 * time.Minute, StartDelay: time.Minute, Run: func() (RunOut, error) { return RunOut{}, skipped("nothing to do") }},
		&Job{ID: "bad", Title: "Bad", Kind: kindInterval, Every: 10 * time.Minute, StartDelay: time.Minute, Run: func() (RunOut, error) { panic("oops") }})
	s.load()
	updateSettings(func(st *Settings) { st.MonthlyBudget = 1 })
	recordSpend(5, 10, 10)
	ghRate.Lock()
	old := ghRate.backoff
	ghRate.backoff = pollClock().Add(time.Hour)
	ghRate.Unlock()
	t.Cleanup(func() { ghRate.Lock(); ghRate.backoff = old; ghRate.Unlock() })
	tickAt(s, clk, sT0.Add(time.Minute))
	if ran.Load() != 0 {
		t.Fatal("ran while it should have been skipped")
	}
	for id, want := range map[string]string{"model": "budget", "poll": "rate limit", "self": "nothing to do"} {
		if v := s.view(id); v.Last == nil || v.Last.Outcome != "skipped" || !strings.Contains(v.Last.Message, want) {
			t.Errorf("%s: %+v", id, v.Last)
		}
	}
	if v := s.view("bad"); v.Last == nil || v.Last.Outcome != "error" || !strings.Contains(v.Last.Message, "panic: oops") {
		t.Errorf("a panic: %+v", v.Last)
	}
}

// The advisory scan's two switches: off on merge, a merge doesn't scan; its schedule is the one that runs.
func TestAdvisoryScheduleAndOnMerge(t *testing.T) {
	testHome(t)
	old := sched
	sched = newScheduler(defaultJobs()...)
	t.Cleanup(func() { sched = old })
	updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "o/r"}} })
	var checkouts atomic.Int32
	oldFiles := advisoryFiles
	advisoryFiles = func(string, string, bool) (string, map[string][]byte, error) {
		checkouts.Add(1)
		return "", nil, fmt.Errorf("test: no checkout")
	}
	t.Cleanup(func() { advisoryFiles = oldFiles })
	if err := sched.set("advisory-merge", JobCfg{Enabled: false}, false); err != nil {
		t.Fatal(err)
	}
	advisoryOnMergeReal("o", "r", "merge of #1")
	time.Sleep(50 * time.Millisecond)
	if checkouts.Load() != 0 || advisoryRunning("o/r") {
		t.Fatal("a merge scanned with the switch off")
	}
	sched.set("advisory-merge", JobCfg{Enabled: true}, false)
	advisoryOnMergeReal("o", "r", "merge of #2")
	waitUntil(t, "the merge's scan", func() bool { return checkouts.Load() == 1 && !advisoryRunning("o/r") })
	waitUntil(t, "its run recorded", func() bool { v := sched.view("advisory-merge"); return v.Last != nil })
	if v := sched.view("advisory-merge"); v.Last.Outcome != "error" || v.Last.By != "merge of #2 in o/r" || v.Last.Link != "#/repos/o/r" {
		t.Errorf("the merge's run: %+v", v.Last)
	}

	// the schedule: daily at 03:00 in Kolkata (21:30 UTC the day before), on a fake clock
	var scans atomic.Int32
	jobs := defaultJobs()
	for _, j := range jobs {
		j.Run = func() (RunOut, error) { return RunOut{}, nil } // only the scan runs here
		if j.ID == "advisory-scan" {
			j.Run = func() (RunOut, error) { scans.Add(1); return advisoryScheduled() }
		}
	}
	s, clk := testSched(t, sT0, jobs...)
	if err := s.set("advisory-scan", JobCfg{Enabled: true, Cron: "0 3 * * *", TZ: "Asia/Kolkata"}, false); err != nil {
		t.Fatal(err)
	}
	b, _ := jsonText([]JobRun{{Start: time.Date(2026, 6, 9, 21, 30, 0, 0, time.UTC), Outcome: "ok"}}) // this morning's, in Kolkata
	dbExec(`UPDATE schedules SET runs = $1 WHERE job = 'advisory-scan'`, b)
	s.load()
	want := time.Date(2026, 6, 10, 21, 30, 0, 0, time.UTC)
	if v := s.view("advisory-scan"); !v.Next.Equal(want) || v.When != "Daily at 03:00 (Asia/Kolkata)" {
		t.Fatalf("next %v, %q", v.Next, v.When)
	}
	tickAt(s, clk, want.Add(-time.Minute))
	if scans.Load() != 0 {
		t.Fatal("scanned early")
	}
	tickAt(s, clk, want)
	if v := s.view("advisory-scan"); scans.Load() != 1 || v.Last.By != "schedule" || !v.Next.Equal(want.Add(24*time.Hour)) || checkouts.Load() != 2 {
		t.Fatalf("at 03:00: %d scans, %+v next %v, checkouts %d", scans.Load(), v.Last, v.Next, checkouts.Load())
	}
	if v := s.view("advisory-scan"); v.Last.Outcome != "error" || !strings.Contains(v.Last.Message, "o/r") {
		t.Errorf("a failed repository says so: %+v", v.Last)
	}
}

// Every loop the scheduler replaced still runs at its old default cadence: the watcher, the safety check and the
// lesson questions a minute after start and every 15 minutes, @prism-bot every 5, cleanup every 10 (first after 10),
// the advisory scan 3 minutes after start when it never ran, and dreaming 10 minutes after start when tonight's run
// is due, then tomorrow.
func TestConvertedLoopsCadence(t *testing.T) {
	testHome(t)
	updateSettings(func(s *Settings) { s.Dream = DreamCfg{Enabled: true, Hour: 11, TZ: "UTC"} })
	var mu sync.Mutex
	at := map[string][]int{}
	jobs := defaultJobs()
	for _, j := range jobs {
		id := j.ID
		j.runBy = nil
		j.Run = func() (RunOut, error) {
			mu.Lock()
			at[id] = append(at[id], int(sched0Clock().Sub(sT0)/time.Minute))
			mu.Unlock()
			if id == "dream" {
				putConfig("dream_state", dreamState{LastNight: "2026-06-10"})
			}
			return RunOut{}, nil
		}
	}
	s, clk := testSched(t, sT0, jobs...)
	sched0Clock = clk.now
	t.Cleanup(func() { sched0Clock = time.Now })
	s.set("advisory-scan", JobCfg{Enabled: true, Cron: "0 3 * * *", TZ: "UTC"}, false)
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	for m := 0; m <= 65; m++ {
		tickAt(s, clk, sT0.Add(time.Duration(m)*time.Minute))
	}
	want := map[string]string{
		"watch": "1 16 31 46 61", "graph-check": "1 16 31 46 61", "asks": "1 16 31 46 61",
		"mentions": "1 6 11 16 21 26 31 36 41 46 51 56 61", "cleanup": "10 20 30 40 50 60",
		"advisory-scan": "3", "dream": "10",
	}
	for id, w := range want {
		if got := strings.Trim(fmt.Sprint(at[id]), "[]"); got != w {
			t.Errorf("%s ran at +%s minutes, want +%s", id, got, w)
		}
	}
	for _, id := range []string{"advisory-merge", "graph-merge", "learn-merged"} {
		if len(at[id]) != 0 {
			t.Errorf("event job %s ran on a clock", id)
		}
	}
	if v := s.view("dream"); !v.Next.Equal(time.Date(2026, 6, 11, 11, 0, 0, 0, time.UTC)) || v.When != "Daily at 11:00 (UTC)" {
		t.Errorf("dream next: %v %q", v.Next, v.When)
	}
	if v := s.view("advisory-scan"); !v.Next.Equal(time.Date(2026, 6, 11, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("advisory next: %v", v.Next)
	}
	if v := s.view("cleanup"); v.Locked == "" || !v.Enabled || v.Presets == nil || len(v.Presets) != 0 {
		t.Errorf("cleanup: %+v", v)
	}
}

// sched0Clock is the clock the cadence test's runs read.
var sched0Clock = time.Now

// Dreaming keeps its own rule: due from its time until tonight's run is done, tried again every 10 minutes while
// it is paused.
func TestDreamNext(t *testing.T) {
	testHome(t)
	updateSettings(func(s *Settings) { s.Dream = DreamCfg{Enabled: true, Hour: 2, Minute: 30, TZ: "Europe/Berlin"} })
	berlin, _ := time.LoadLocation("Europe/Berlin")
	st := &jobState{}
	morning := time.Date(2026, 6, 10, 1, 0, 0, 0, berlin)
	if n := dreamNext(morning, st); !n.Equal(time.Date(2026, 6, 10, 2, 30, 0, 0, berlin)) {
		t.Errorf("before its time: %v", n)
	}
	late := time.Date(2026, 6, 10, 9, 0, 0, 0, berlin)
	if n := dreamNext(late, st); !n.Equal(late) {
		t.Errorf("past its time, not run: %v", n)
	}
	end := late.Add(-time.Minute)
	st.runs = []JobRun{{Start: end, End: &end, Outcome: "skipped"}}
	if n := dreamNext(late, st); !n.Equal(end.Add(10 * time.Minute)) {
		t.Errorf("after a pause: %v", n)
	}
	putConfig("dream_state", dreamState{LastNight: "2026-06-10"})
	if n := dreamNext(late, st); !n.Equal(time.Date(2026, 6, 11, 2, 30, 0, 0, berlin)) {
		t.Errorf("done tonight: %v", n)
	}

	// a run paused at 23:50 is still due after midnight, tried every 10 minutes, until it completes the night
	updateSettings(func(s *Settings) { s.Dream.Hour, s.Dream.Minute = 23, 50 })
	putConfig("dream_state", dreamState{LastNight: "2026-06-09"})
	paused := time.Date(2026, 6, 10, 23, 50, 0, 0, berlin)
	pend := paused.Add(time.Minute)
	st.runs = []JobRun{{Start: paused, End: &pend, Outcome: "skipped", By: "schedule"}}
	after := time.Date(2026, 6, 11, 0, 5, 0, 0, berlin)
	if n := dreamNext(after, st); !n.Equal(after) {
		t.Errorf("paused across midnight: %v", n)
	}
	if last, _ := dreamSlots(after); last.Format("2006-01-02") != "2026-06-10" {
		t.Errorf("the night it runs for: %v", last)
	}
	// an admin's run after midnight neither counts as the night's attempt nor hides the scheduled one
	adm := time.Date(2026, 6, 11, 0, 1, 0, 0, berlin)
	st.runs = append([]JobRun{{Start: adm, End: &adm, Outcome: "ok", By: "ana@example.com"}}, st.runs...)
	if n := dreamNext(after, st); !n.Equal(adm.Add(10 * time.Minute)) {
		t.Errorf("paused, then run by an admin: %v", n)
	}
	putConfig("dream_state", dreamState{LastNight: "2026-06-10"})
	if n := dreamNext(after, st); !n.Equal(time.Date(2026, 6, 11, 23, 50, 0, 0, berlin)) {
		t.Errorf("the night completed after midnight: %v", n)
	}
	// a night the schedule never tried (prism was off) isn't caught up after midnight: the next is tonight's
	putConfig("dream_state", dreamState{LastNight: "2026-06-08"})
	st.runs = []JobRun{{Start: adm, End: &adm, Outcome: "ok", By: "ana@example.com"}}
	if n := dreamNext(after, st); !n.Equal(time.Date(2026, 6, 11, 23, 50, 0, 0, berlin)) {
		t.Errorf("not tried: %v", n)
	}

	updateSettings(func(s *Settings) { s.Dream.Enabled = false })
	if n := dreamNext(late, st); !n.IsZero() {
		t.Errorf("off: %v", n)
	}
}

func TestScheduleRoutes(t *testing.T) {
	testHome(t)
	old := sched
	sched = newScheduler(defaultJobs()...)
	sched.load()
	t.Cleanup(func() { sched = old })
	got := map[string]handler{}
	scheduleRoutes(func(p string, h handler) { got[p] = h })
	req := func(method, path, body string, admin bool) (any, error) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r = withWho(r, &who{Email: "a@acme.com", Admin: admin})
		pat, bare := method+" "+path, strings.Split(path, "?")[0]
		for p := range got {
			if strings.HasPrefix(p, method+" ") && routeMatch(strings.TrimPrefix(p, method+" "), bare, r) {
				pat = p
			}
		}
		return got[pat](httptest.NewRecorder(), r)
	}
	v, err := req("GET", "/api/schedules", "", false)
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	jobs := m["jobs"].([]*JobView)
	if m["admin"] != false || len(jobs) != 10 || jobs[0].ID != "advisory-scan" || m["server_zone"] == "" {
		t.Fatalf("GET: %+v", m)
	}
	if _, err := req("PUT", "/api/schedules/watch", `{"every":30}`, false); err == nil || err.(codeErr).code != 403 {
		t.Fatalf("a member changed a schedule: %v", err)
	}
	if _, err := req("POST", "/api/schedules/watch/run", `{}`, false); err == nil || err.(codeErr).code != 403 {
		t.Fatalf("a member ran a job: %v", err)
	}
	bad := map[string]string{
		"/api/schedules/watch":          `{"every":2}`,
		"/api/schedules/cleanup":        `{"enabled":false}`,
		"/api/schedules/advisory-scan":  `{"cron":"*/5 * * * *"}`,
		"/api/schedules/dream":          `{"cron":"0 3 * * 1"}`,
		"/api/schedules/advisory-merge": `{"cron":"0 3 * * *"}`,
		"/api/schedules/nope":           `{"enabled":true}`,
	}
	for path, body := range bad {
		if _, err := req("PUT", path, body, true); err == nil {
			t.Errorf("PUT %s %s: accepted", path, body)
		}
	}
	if _, err := req("PUT", "/api/schedules/advisory-scan", `{"cron":"0 4 * * *","tz":"Mars/Base"}`, true); err == nil || !strings.Contains(err.Error(), "time zone") {
		t.Errorf("a bad zone: %v", err)
	}
	v, err = req("PUT", "/api/schedules/advisory-scan", `{"cron":"30 4 * * MON","tz":"Europe/Berlin"}`, true)
	if jv := v.(*JobView); err != nil || jv.When != "Weekly on Monday at 04:30 (Europe/Berlin)" || len(jv.NextRuns) != 3 || !jv.Custom {
		t.Fatalf("weekly: %v %+v", err, v)
	}
	v, err = req("PUT", "/api/schedules/dream", `{"enabled":true,"cron":"15 2 * * *","tz":"Asia/Kolkata"}`, true)
	if d := getSettings().Dream; err != nil || !d.Enabled || d.Hour != 2 || d.Minute != 15 || d.TZ != "Asia/Kolkata" || v.(*JobView).When != "Daily at 02:15 (Asia/Kolkata)" {
		t.Fatalf("dream: %v %+v", err, d)
	}
	if _, err := req("PUT", "/api/schedules/graph-merge", `{"enabled":false}`, true); err != nil || sched.on("graph-merge") || keepsIndex("o", "r") {
		t.Fatalf("graph on merge paused: %v", err)
	}
	if v, err := req("PUT", "/api/schedules/watch", `{"every":30}`, true); err != nil || v.(*JobView).When != "Every 30 minutes" || sched.every("watch") != 30*time.Minute {
		t.Fatalf("watch: %v %+v", err, v)
	}
	if v, err := req("PUT", "/api/schedules/advisory-scan", `{"reset":true}`, true); err != nil || v.(*JobView).Cron != "0 3 * * *" || v.(*JobView).TZ != "" {
		t.Fatalf("reset: %v %+v", err, v)
	}
	if v, err := req("GET", "/api/schedules/advisory-scan/preview?cron=0+6+*+*+*&tz=UTC", "", true); err != nil || len(v.(map[string]any)["next_runs"].([]time.Time)) != 3 {
		t.Fatalf("preview: %v %+v", err, v)
	}
	if _, err := req("GET", "/api/schedules/advisory-scan/preview?cron=0+6+*+*", "", true); err == nil || !strings.Contains(err.Error(), "five fields") {
		t.Errorf("preview of a bad one: %v", err)
	}
	if _, err := req("POST", "/api/schedules/graph-merge/run", `{}`, true); err == nil {
		t.Error("ran an event job")
	}
	if v, err := req("GET", "/api/schedules/watch/runs", "", false); err != nil || v.(map[string]any)["runs"] == nil {
		t.Fatalf("runs: %v", err)
	}
	if _, err := req("GET", "/api/schedules/nope/runs", "", false); err == nil {
		t.Error("runs of nothing")
	}
}
