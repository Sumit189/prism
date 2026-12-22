package main

// Schedules: every background job prism runs, in one registry, so an admin sees and manages them in one place
// (the Schedules page, GET /api/schedules). A job is one of:
//   - schedule: at wall-clock times, a cron expression in a time zone (cron.go): the advisory scan, dreaming;
//   - interval: every N minutes, measured start to start as the loops before it were (a run that overruns its
//     interval is followed at once by the next, never overlapped): the watcher, the mention poll, lesson questions,
//     the code graph's safety check, cleanup;
//   - event: on merge into main (the webhook, or a poll that found the merge): the code graph and the advisory scan.
//
// One process, one loop (scheduler.start): it wakes for the earliest next run (at least every 30 seconds, so a laptop
// that slept catches up), and starts each job that is due in a goroutine of its own. A job never overlaps itself:
// one still running is not started again, and "Run now" refuses (409). Before a run, a job that needs GitHub is
// skipped while it isn't connected, one that polls it while the rate-limit guard pauses polling (recovery.go), and
// one that spends model usage over the monthly budget: the run is recorded as skipped, with why.
//
// At start: interval jobs first run StartDelay after it (a minute, as before); a schedule job with CatchUp (the
// advisory scan) whose last run is older than its latest scheduled time (prism was down then) runs once,
// StartDelay after start; dreaming keeps its own rule (dreamNext): tonight's run is due from its time until it has
// run, retried every 10 minutes while usage is high. A run that fails is retried by the recovery policy
// (recovery.go: jobEnded), and shows on the Problems page.
//
// Settings and the last 20 runs of each job are kept in the schedules table (NULL settings: the job's defaults).
// Jobs whose switch already lives in Settings (dreaming's time, the code graph's "on merge") read and write it
// there, so the two pages agree. Locked jobs can't be turned off; they say why.

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	kindSchedule = "schedule"
	kindInterval = "interval"
	kindEvent    = "event"
	jobRunsKept  = 20
	schedMaxWait = 30 * time.Second
)

// Job is one background job.
type Job struct {
	ID, Title, Desc    string
	Kind               string
	Every              time.Duration // interval: the default
	MinEvery, MaxEvery time.Duration // interval: what an admin may set; equal (or zero) when it is fixed
	Cron               string        // schedule: the default, in the server's time zone
	Presets            []string      // schedule: what the editor offers (hourly, daily, weekly, cron)
	MinGap             time.Duration // schedule: no two runs closer than this
	Locked             string        // it can't be turned off: why
	StartDelay         time.Duration // the first run after start waits at least this long
	CatchUp            bool          // schedule: a run missed while prism was down runs once at start
	GitHub             bool          // needs GitHub: skipped while it isn't connected
	Polls              bool          // polls GitHub: skipped while the rate-limit guard pauses polling
	Budget             bool          // spends model usage: skipped over the monthly budget
	NoRun              string        // why it has no "Run now" ("" offers it; event jobs never do)
	Run                func() (RunOut, error)
	Note               func() string // what keeps it from doing anything now, if anything (a switch elsewhere)

	load  func() JobCfg                              // settings kept in Settings instead of the table
	save  func(JobCfg) error                         // and written there
	next  func(now time.Time, s *jobState) time.Time // its own rule for the next run (dreaming)
	runBy func(by string) (RunOut, error)            // Run, told who started it (dreaming: only the schedule's run marks the night)
}

// JobCfg is a job's settings: on or off, and when.
type JobCfg struct {
	Enabled bool
	Every   time.Duration
	Cron    string
	TZ      string // "" is the server's zone
}

// RunOut is what a run says: a line, and where to look (a repository's page).
type RunOut struct {
	Msg, Link string
}

// skipErr: the run didn't run, and why (budget, GitHub, a switch that is off).
type skipErr struct{ why string }

func (e skipErr) Error() string { return e.why }

func skipped(format string, a ...any) error { return skipErr{fmt.Sprintf(format, a...)} }

// JobRun is one run, as the page and the table keep it.
type JobRun struct {
	Start      time.Time  `json:"start"`
	End        *time.Time `json:"end,omitempty"`
	Outcome    string     `json:"outcome"` // running | ok | error | skipped
	Message    string     `json:"message,omitempty"`
	Link       string     `json:"link,omitempty"`
	By         string     `json:"by,omitempty"` // schedule | start (overdue) | the admin who ran it | the merge
	DurationMS int64      `json:"duration_ms"`
}

type jobState struct {
	cfg       JobCfg // table-kept settings (jobs with load read theirs each time)
	runs      []JobRun
	running   *JobRun // a schedule or interval run in progress
	inflight  int     // event runs in progress
	next      time.Time
	overdue   bool      // next is the catch-up run at start
	lastStart time.Time // this process's last start of it: an interval counts from here
}

type scheduler struct {
	mu      sync.Mutex
	jobs    []*Job
	by      map[string]*Job
	st      map[string]*jobState
	now     func() time.Time
	started time.Time
	loaded  bool // state read from the database: runs and settings are written back
	wake    chan struct{}
	wg      sync.WaitGroup
}

func newScheduler(jobs ...*Job) *scheduler {
	s := &scheduler{by: map[string]*Job{}, st: map[string]*jobState{}, now: time.Now, wake: make(chan struct{}, 1)}
	for _, j := range jobs {
		s.jobs = append(s.jobs, j)
		s.by[j.ID] = j
		s.st[j.ID] = &jobState{cfg: j.defaults()}
	}
	return s
}

// sched is prism's scheduler; its jobs are registered in init (the jobs reach back to it, so not in its initializer).
var sched = newScheduler()

func init() {
	for _, j := range defaultJobs() {
		sched.jobs = append(sched.jobs, j)
		sched.by[j.ID] = j
		sched.st[j.ID] = &jobState{cfg: j.defaults()}
	}
}

func (j *Job) defaults() JobCfg {
	return JobCfg{Enabled: true, Every: j.Every, Cron: j.Cron}
}

// cfgOf is a job's settings now. Caller holds s.mu.
func (s *scheduler) cfgOf(j *Job) JobCfg {
	if j.load != nil {
		return j.load()
	}
	return s.st[j.ID].cfg
}

// on: the job is enabled (an event job runs on its event). Locked jobs always are.
func (s *scheduler) on(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.by[id]
	return j != nil && (j.Locked != "" || s.cfgOf(j).Enabled)
}

// every is an interval job's interval now; 0 when the scheduler hasn't started (callers fall back to their default).
func (s *scheduler) every(id string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.by[id]
	if j == nil || !s.loaded {
		return 0
	}
	return s.cfgOf(j).Every
}

// ---- start, and the loop ----

// load reads the jobs' settings and runs, and sets each one's first run. A run that was still going when prism
// stopped is recorded as an error.
func (s *scheduler) load() error {
	type row struct {
		enabled *bool
		every   *int
		cron    *string
		tz      string
		runs    []JobRun
	}
	rows := map[string]row{}
	err := dbRows(`SELECT job, enabled, every_min, cron, tz, runs FROM schedules`, nil, func(r pgx.Rows) error {
		var id string
		var x row
		if err := r.Scan(&id, &x.enabled, &x.every, &x.cron, &x.tz, &x.runs); err != nil {
			return err
		}
		rows[id] = x
		return nil
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started, s.loaded = s.now(), true
	for _, j := range s.jobs {
		st := s.st[j.ID]
		x, ok := rows[j.ID]
		if ok {
			st.runs = x.runs
			if len(st.runs) > 0 && st.runs[0].Outcome == "running" {
				st.runs[0].Outcome, st.runs[0].Message = "error", "prism stopped while it ran"
			}
			if x.enabled != nil {
				st.cfg.Enabled = *x.enabled
				if x.every != nil {
					st.cfg.Every = time.Duration(*x.every) * time.Minute
				}
				if x.cron != nil {
					st.cfg.Cron = *x.cron
				}
				st.cfg.TZ = x.tz
			}
		}
		st.next = s.firstRun(j, st)
	}
	return nil
}

// firstRun is a job's first run after start. Caller holds s.mu.
func (s *scheduler) firstRun(j *Job, st *jobState) time.Time {
	c := s.cfgOf(j)
	if j.Kind == kindEvent || (!c.Enabled && j.Locked == "") {
		return time.Time{}
	}
	early := s.started.Add(j.StartDelay)
	switch {
	case j.next != nil:
		if n := j.next(s.started, st); !n.IsZero() { // zero: not due at all (dreaming turned off)
			return latest(n, early)
		}
		return time.Time{}
	case j.Kind == kindInterval:
		if j.StartDelay == 0 {
			return s.started.Add(c.Every)
		}
		return early
	}
	spec, loc, err := c.parse()
	if err != nil {
		log.Printf("schedule %s: %v", j.ID, err)
		return time.Time{}
	}
	if j.CatchUp {
		last := time.Time{}
		if len(st.runs) > 0 {
			last = st.runs[0].Start
		}
		if n := spec.next(last, loc); last.IsZero() || !n.IsZero() && !n.After(s.started) {
			st.overdue = true
			return early // overdue: missed while prism was down (or never ran)
		}
	}
	return latest(spec.next(s.started, loc), early)
}

func latest(a, b time.Time) time.Time {
	if a.IsZero() || b.After(a) {
		return b
	}
	return a
}

// nextRun is when a job runs next, after a run (or a change of its settings) at now. Caller holds s.mu.
func (s *scheduler) nextRun(j *Job, st *jobState, now time.Time) time.Time {
	c := s.cfgOf(j)
	if j.Kind == kindEvent || (!c.Enabled && j.Locked == "") {
		return time.Time{}
	}
	switch {
	case j.next != nil:
		return j.next(now, st)
	case j.Kind == kindInterval:
		if st.lastStart.IsZero() { // not run yet in this process: its first run, or now when that was earlier
			return latest(s.firstRun(j, st), now)
		}
		return latest(st.lastStart.Add(c.Every), now)
	}
	spec, loc, err := c.parse()
	if err != nil {
		return time.Time{}
	}
	return spec.next(now, loc)
}

func (c JobCfg) parse() (*cronSpec, *time.Location, error) {
	spec, err := parseCron(c.Cron)
	if err != nil {
		return nil, nil, err
	}
	loc, err := zoneLoc(c.TZ)
	return spec, loc, err
}

// start loads the state and runs the loop. Started by startLoops; tests drive tick themselves.
func (s *scheduler) start() {
	if err := s.load(); err != nil {
		log.Printf("schedules: %v (the jobs run on their defaults)", err)
		s.mu.Lock()
		s.started = s.now()
		for _, j := range s.jobs {
			s.st[j.ID].next = s.firstRun(j, s.st[j.ID])
		}
		s.mu.Unlock()
	}
	go func() {
		for {
			wait := s.tick(s.now())
			select {
			case <-s.wake:
			case <-time.After(wait):
			}
		}
	}()
}

// poke wakes the loop: a run finished, or settings changed.
func (s *scheduler) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// tick starts every job that is due at now, and says how long the loop may sleep.
func (s *scheduler) tick(now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	wait := schedMaxWait
	for _, j := range s.jobs {
		st := s.st[j.ID]
		if j.Kind == kindEvent || st.running != nil || st.next.IsZero() {
			continue
		}
		if c := s.cfgOf(j); !c.Enabled && j.Locked == "" {
			st.next = time.Time{}
			continue
		}
		if now.Before(st.next) {
			wait = min(wait, st.next.Sub(now))
			continue
		}
		by := "schedule"
		if st.overdue {
			by = "start (overdue)"
		}
		s.dispatch(j, st, now, by)
	}
	return max(wait, time.Second)
}

// dispatch starts a run in its own goroutine. Caller holds s.mu.
func (s *scheduler) dispatch(j *Job, st *jobState, now time.Time, by string) *JobRun {
	run := &JobRun{Start: now, Outcome: "running", By: by}
	st.running, st.lastStart, st.overdue = run, now, false
	if j.Kind == kindInterval {
		st.next = now.Add(s.cfgOf(j).Every)
	} else {
		st.next = s.nextRun(j, st, now)
	}
	started := append([]JobRun{*run}, st.runs...)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.persistRuns(j.ID, started) // a run prism stops in the middle of is recorded (load)
		out, err := s.call(j, by)
		s.mu.Lock()
		end := s.now()
		s.finish(run, end, out, err)
		st.running = nil
		st.runs = keepRuns(append([]JobRun{*run}, st.runs...))
		st.next = s.nextRun(j, st, end)
		runs := slices.Clone(st.runs)
		s.mu.Unlock()
		s.persistRuns(j.ID, runs)
		if run.Outcome == "error" {
			log.Printf("%s: %s", j.Title, run.Message)
		}
		if s.loaded {
			jobEnded(j.ID, "", err) // a failure is retried by the recovery policy (recovery.go)
		}
		s.poke()
	}()
	return run
}

// call runs a job behind its checks; a panic is an error, not a crash.
func (s *scheduler) call(j *Job, by string) (out RunOut, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	if j.GitHub && githubOff() {
		return RunOut{}, skipped("GitHub isn't connected")
	}
	if j.Polls {
		if paused, until := pollPaused(); paused {
			return RunOut{}, skipped("GitHub rate limit: polling paused until %s", until.Format("15:04"))
		}
	}
	if j.Budget {
		if msg := overBudget(); msg != "" {
			return RunOut{}, skipped("budget: %s", msg)
		}
	}
	if j.runBy != nil {
		return j.runBy(by)
	}
	if j.Run == nil {
		return RunOut{}, nil
	}
	return j.Run()
}

func (s *scheduler) finish(run *JobRun, end time.Time, out RunOut, err error) {
	run.End, run.DurationMS, run.Link = &end, end.Sub(run.Start).Milliseconds(), out.Link
	var sk skipErr
	switch {
	case errors.As(err, &sk):
		run.Outcome, run.Message = "skipped", clipRunes(sk.why, 300)
	case err != nil:
		run.Outcome, run.Message = "error", clipRunes(err.Error(), 300)
	default:
		run.Outcome, run.Message = "ok", clipRunes(out.Msg, 300)
	}
}

func keepRuns(rs []JobRun) []JobRun {
	if len(rs) > jobRunsKept {
		rs = rs[:jobRunsKept]
	}
	return rs
}

// persistRuns writes a job's runs (newest first). Only once the state was read from the database.
func (s *scheduler) persistRuns(id string, runs []JobRun) {
	if !s.loaded || pool() == nil {
		return
	}
	b, err := jsonText(keepRuns(runs))
	if err == nil {
		err = dbExec(`INSERT INTO schedules (job, runs) VALUES ($1, $2) ON CONFLICT (job) DO UPDATE SET runs = EXCLUDED.runs`, id, b)
	}
	if err != nil {
		log.Printf("schedule %s: %v", id, err)
	}
}

// runNow starts a job at once, for an admin. It refuses one that is running, and event jobs.
func (s *scheduler) runNow(id, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.by[id]
	switch {
	case j == nil:
		return codeErr{404, "no such job"}
	case j.Kind == kindEvent:
		return codeErr{400, "it runs when something merges into main"}
	case j.NoRun != "":
		return codeErr{400, j.NoRun}
	case s.st[id].running != nil:
		return codeErr{409, "it is already running"}
	}
	s.dispatch(j, s.st[id], s.now(), by)
	return nil
}

// ---- event jobs ----

// runHandle is an event job's run in progress. target is what it works on ("owner/name", "owner/name#7"): a failed
// run is retried for it (recovery.go).
type runHandle struct {
	s      *scheduler
	id     string
	target string
	run    *JobRun
}

// begin records the start of an event job's run (nil for a job that isn't registered).
func (s *scheduler) begin(id, by, target string) *runHandle {
	if target != "" && id != "learn-merged" { // a retry of it waited "queued" until now (retryJob); learn-merged after its slot
		workRunning("job", id+" "+target)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st[id]
	if st == nil {
		return nil
	}
	st.inflight++
	return &runHandle{s: s, id: id, target: target, run: &JobRun{Start: s.now(), Outcome: "running", By: clipRunes(by, 200)}}
}

// done records its end.
func (h *runHandle) done(out RunOut, err error) {
	if h == nil {
		return
	}
	s := h.s
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st[h.id]
	s.finish(h.run, s.now(), out, err)
	st.inflight--
	st.runs = keepRuns(append([]JobRun{*h.run}, st.runs...))
	// written under the lock: two runs of an event job ending together write in the order they were recorded, so
	// the older history never lands last
	s.persistRuns(h.id, st.runs)
	if s.loaded {
		jobEnded(h.id, h.target, err)
	}
}

// drop forgets a run that turned out to be nothing.
func (h *runHandle) drop() {
	if h == nil {
		return
	}
	h.s.mu.Lock()
	h.s.st[h.id].inflight--
	h.s.mu.Unlock()
}

// record runs f as one run of an event job.
func (s *scheduler) record(id, by, target string, f func() (RunOut, error)) {
	h := s.begin(id, by, target)
	out, err := f()
	h.done(out, err)
}

// ---- settings ----

// validate checks settings an admin asks for against what the job allows.
func (j *Job) validate(c JobCfg) error {
	if !c.Enabled && j.Locked != "" {
		return codeErr{400, j.Title + " can't be turned off: " + j.Locked}
	}
	if _, err := zoneLoc(c.TZ); err != nil {
		return codeErr{400, err.Error()}
	}
	switch j.Kind {
	case kindInterval:
		if j.MinEvery == j.MaxEvery && c.Every != j.Every {
			return codeErr{400, "its interval is fixed"}
		}
		if j.MinEvery != j.MaxEvery && (c.Every < j.MinEvery || c.Every > j.MaxEvery) {
			return codeErr{400, fmt.Sprintf("every %d to %d minutes", int(j.MinEvery/time.Minute), int(j.MaxEvery/time.Minute))}
		}
	case kindSchedule:
		spec, loc, err := c.parse()
		if err != nil {
			return codeErr{400, err.Error()}
		}
		if p := cronPreset(spec); !slices.Contains(j.Presets, p) {
			return codeErr{400, fmt.Sprintf("%s runs %s only", j.Title, presetWords(j.Presets))}
		}
		if err := checkGap(spec, loc, j.MinGap, time.Now()); err != nil {
			return codeErr{400, err.Error()}
		}
	}
	return nil
}

// checkGap: the schedule runs at all, and its next runs are at least gap apart.
func checkGap(spec *cronSpec, loc *time.Location, gap time.Duration, now time.Time) error {
	ts := spec.nextN(now, loc, 24)
	if len(ts) == 0 {
		return fmt.Errorf("it never runs: no date matches %s", spec.src)
	}
	for i := 1; i < len(ts); i++ {
		if ts[i].Sub(ts[i-1]) < gap {
			return fmt.Errorf("it would run more often than every %s", strings.TrimSuffix(strings.TrimSuffix(gap.String(), "0s"), "0m"))
		}
	}
	return nil
}

// cronPreset says which editor preset a schedule is: hourly, daily, weekly or cron.
func cronPreset(c *cronSpec) string {
	m, h := cronOne(c.min, 0, 59), cronOne(c.hour, 0, 23)
	// the day of month written as *: "1-31" isn't, and with a weekday it would OR with it (every day, not weekly)
	anyDay := c.domStar && cronAll(c.dom, 1, 31) && cronAll(c.month, 1, 12)
	switch {
	case m >= 0 && cronAll(c.hour, 0, 23) && anyDay && cronAll(c.dow, 0, 6):
		return "hourly"
	case m >= 0 && h >= 0 && anyDay && cronAll(c.dow, 0, 6):
		return "daily"
	case m >= 0 && h >= 0 && anyDay && cronOne(c.dow, 0, 6) >= 0:
		return "weekly"
	}
	return "cron"
}

func presetWords(ps []string) string {
	w := map[string]string{"hourly": "hourly", "daily": "daily", "weekly": "weekly", "cron": "on a custom schedule"}
	var out []string
	for _, p := range ps {
		out = append(out, w[p])
	}
	return strings.Join(out, " or ")
}

// set changes a job's settings (reset: back to its defaults) and moves its next run.
func (s *scheduler) set(id string, c JobCfg, reset bool) error {
	s.mu.Lock()
	j := s.by[id]
	s.mu.Unlock()
	if j == nil {
		return codeErr{404, "no such job"}
	}
	if reset {
		c = j.defaults()
		if j.load != nil {
			c.Enabled = s.cfgOf(j).Enabled // a reset keeps a Settings-kept switch
		}
	}
	if err := j.validate(c); err != nil {
		return err
	}
	switch {
	case j.save != nil:
		if err := j.save(c); err != nil {
			return err
		}
	case reset:
		if err := dbExec(`INSERT INTO schedules (job) VALUES ($1) ON CONFLICT (job) DO UPDATE SET enabled = NULL, every_min = NULL, cron = NULL, tz = ''`, id); err != nil {
			return err
		}
	default:
		var every *int
		var cron *string
		if j.Kind == kindInterval {
			m := int(c.Every / time.Minute)
			every = &m
		}
		if j.Kind == kindSchedule {
			cron = &c.Cron
		}
		if err := dbExec(`INSERT INTO schedules (job, enabled, every_min, cron, tz) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (job) DO UPDATE SET enabled = EXCLUDED.enabled, every_min = EXCLUDED.every_min, cron = EXCLUDED.cron, tz = EXCLUDED.tz`,
			id, c.Enabled, every, cron, c.TZ); err != nil {
			return err
		}
	}
	s.mu.Lock()
	st := s.st[id]
	if j.save == nil {
		st.cfg = c
	}
	s.mu.Unlock()
	s.changed(id)
	return nil
}

// changed moves a job's next run after its settings changed (here, or where Settings keeps them).
func (s *scheduler) changed(id string) {
	s.mu.Lock()
	j, st := s.by[id], s.st[id]
	if j != nil && s.loaded && st.running == nil {
		st.next = s.nextRun(j, st, s.now())
	}
	s.mu.Unlock()
	s.poke()
}

// ---- the API ----

// JobView is a job as GET /api/schedules shows it.
type JobView struct {
	ID          string      `json:"id"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Kind        string      `json:"kind"`
	Enabled     bool        `json:"enabled"`
	Locked      string      `json:"locked,omitempty"`
	When        string      `json:"when"`
	Default     string      `json:"default"`
	Custom      bool        `json:"custom"`          // its schedule isn't the default
	Every       int         `json:"every,omitempty"` // minutes
	MinEvery    int         `json:"min_every,omitempty"`
	MaxEvery    int         `json:"max_every,omitempty"`
	Cron        string      `json:"cron,omitempty"`
	TZ          string      `json:"tz"`   // as saved: "" is the server's zone
	Zone        string      `json:"zone"` // the zone it runs in
	Presets     []string    `json:"presets"`
	Running     *JobRun     `json:"running,omitempty"`
	Inflight    int         `json:"inflight,omitempty"`
	Next        *time.Time  `json:"next,omitempty"`
	NextRuns    []time.Time `json:"next_runs,omitempty"`
	Last        *JobRun     `json:"last,omitempty"`
	Note        string      `json:"note,omitempty"`
	CanRun      bool        `json:"can_run"`
	NoRun       string      `json:"no_run,omitempty"`
}

func (s *scheduler) view(id string) *JobView {
	s.mu.Lock()
	j, st := s.by[id], s.st[id]
	if j == nil {
		s.mu.Unlock()
		return nil
	}
	c := s.cfgOf(j)
	v := &JobView{ID: j.ID, Title: j.Title, Description: j.Desc, Kind: j.Kind, Enabled: c.Enabled || j.Locked != "", Locked: j.Locked,
		TZ: c.TZ, Zone: zoneName(c.TZ), Presets: []string{}, Inflight: st.inflight, CanRun: j.Kind != kindEvent && j.NoRun == "", NoRun: j.NoRun}
	d := j.defaults()
	v.Custom = c.Every != d.Every || c.Cron != d.Cron || c.TZ != d.TZ // the schedule (not the switch) was changed
	if st.running != nil {
		r := *st.running
		v.Running = &r
	}
	if len(st.runs) > 0 {
		r := st.runs[0]
		v.Last = &r
	}
	if !st.next.IsZero() && v.Enabled {
		n := st.next
		v.Next = &n
	}
	s.mu.Unlock()
	if j.Kind == kindEvent && j.Locked == "" && !c.Enabled {
		v.Next = nil
	}
	switch j.Kind {
	case kindEvent:
		v.When, v.Default = "On merge into main", "On merge into main"
	case kindInterval:
		v.Every, v.When, v.Default = int(c.Every/time.Minute), describeEvery(c.Every), describeEvery(j.Every)
		if j.MinEvery != j.MaxEvery {
			v.MinEvery, v.MaxEvery, v.Presets = int(j.MinEvery/time.Minute), int(j.MaxEvery/time.Minute), []string{"every"}
		}
	case kindSchedule:
		v.Cron, v.Presets = c.Cron, j.Presets
		if spec, loc, err := c.parse(); err == nil {
			v.When = describeCron(spec, v.Zone)
			if v.Enabled {
				v.NextRuns = spec.nextN(time.Now(), loc, 3)
			}
		} else {
			v.When = "Invalid schedule: " + err.Error()
		}
		if spec, err := parseCron(j.Cron); err == nil {
			v.Default = describeCron(spec, zoneName(""))
		}
	}
	if j.Note != nil {
		v.Note = j.Note()
	}
	return v
}

func (s *scheduler) views() []*JobView {
	s.mu.Lock()
	ids := make([]string, 0, len(s.jobs))
	for _, j := range s.jobs {
		ids = append(ids, j.ID)
	}
	s.mu.Unlock()
	out := make([]*JobView, 0, len(ids))
	for _, id := range ids {
		out = append(out, s.view(id))
	}
	return out
}

func (s *scheduler) runsOf(id string) ([]JobRun, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st[id]
	if st == nil {
		return nil, false
	}
	out := []JobRun{}
	if st.running != nil {
		out = append(out, *st.running)
	}
	return append(out, st.runs...), true
}

func scheduleRoutes(api registrar) {
	job := func(r *http.Request) (*Job, error) {
		sched.mu.Lock()
		defer sched.mu.Unlock()
		j := sched.by[r.PathValue("id")]
		if j == nil {
			return nil, codeErr{404, "no such job"}
		}
		return j, nil
	}
	api("GET /api/schedules", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]any{"server_zone": zoneName(""), "now": time.Now(), "admin": whoFrom(r).Admin, "jobs": sched.views()}, nil
	})
	api("GET /api/schedules/{id}/runs", func(w http.ResponseWriter, r *http.Request) (any, error) {
		runs, ok := sched.runsOf(r.PathValue("id"))
		if !ok {
			return nil, codeErr{404, "no such job"}
		}
		return map[string]any{"runs": runs}, nil
	})
	// the editor's check: a schedule in words and its next runs, before it is saved
	api("GET /api/schedules/{id}/preview", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		j, err := job(r)
		if err != nil {
			return nil, err
		}
		q := r.URL.Query()
		c := JobCfg{Enabled: true, Cron: q.Get("cron"), TZ: q.Get("tz")}
		if j.Kind != kindSchedule {
			return nil, codeErr{400, "only scheduled jobs have a cron schedule"}
		}
		if err := j.validate(c); err != nil {
			return nil, err
		}
		spec, loc, _ := c.parse()
		return map[string]any{"when": describeCron(spec, zoneName(c.TZ)), "next_runs": spec.nextN(time.Now(), loc, 3), "zone": zoneName(c.TZ)}, nil
	}))
	api("PUT /api/schedules/{id}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		j, err := job(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Enabled *bool   `json:"enabled"`
			Every   *int    `json:"every"` // minutes
			Cron    *string `json:"cron"`
			TZ      *string `json:"tz"`
			Reset   bool    `json:"reset"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		sched.mu.Lock()
		c := sched.cfgOf(j)
		sched.mu.Unlock()
		if in.Enabled != nil {
			c.Enabled = *in.Enabled
		}
		if in.Every != nil {
			if j.Kind != kindInterval {
				return nil, codeErr{400, "only interval jobs run every N minutes"}
			}
			c.Every = time.Duration(*in.Every) * time.Minute
		}
		if in.Cron != nil {
			if j.Kind != kindSchedule {
				return nil, codeErr{400, "only scheduled jobs have a cron schedule"}
			}
			c.Cron = strings.Join(strings.Fields(*in.Cron), " ")
		}
		if in.TZ != nil {
			if j.Kind != kindSchedule {
				return nil, codeErr{400, "only scheduled jobs have a time zone"}
			}
			c.TZ = strings.TrimSpace(*in.TZ)
		}
		if err := sched.set(j.ID, c, in.Reset); err != nil {
			return nil, err
		}
		log.Printf("schedule %s changed by %s: %s", j.ID, orDash(whoFrom(r).Email), orDash(sched.view(j.ID).When))
		return sched.view(j.ID), nil
	}))
	api("POST /api/schedules/{id}/run", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		j, err := job(r)
		if err != nil {
			return nil, err
		}
		by := whoFrom(r).Email
		if by == "" {
			by = "an admin"
		}
		if err := sched.runNow(j.ID, "run by "+by); err != nil {
			return nil, err
		}
		return sched.view(j.ID), nil
	}))
}

// ---- the jobs ----

func defaultJobs() []*Job {
	daily := []string{"hourly", "daily", "weekly", "cron"}
	return []*Job{
		{ID: "advisory-scan", Title: "Security advisory scan", Kind: kindSchedule, Cron: "0 3 * * *", Presets: daily, MinGap: time.Hour,
			Desc:    "Checks every dependency of each listed repository's main branch against OSV.dev, so an advisory published today against a dependency that has been there for a year is caught.",
			CatchUp: true, StartDelay: 3 * time.Minute, GitHub: true, Run: advisoryScheduled},
		{ID: "advisory-merge", Title: "Security advisory scan on merge", Kind: kindEvent,
			Desc: "Scans the main branch's dependencies when something merges into it."},
		{ID: "graph-merge", Title: "Code graph on merge", Kind: kindEvent,
			Desc: "Updates the code graph when something merges into main, and the description when the change is significant, for repositories with “Keep the index up to date on merge”."},
		{ID: "graph-check", Title: "Code graph safety check", Kind: kindInterval, Every: watchEvery, MinEvery: 5 * time.Minute, MaxEvery: time.Hour,
			Desc:       "Compares each main branch's head with the commit its graph describes, for merges whose webhook never came. A repository with a live webhook is checked every 6 hours.",
			StartDelay: pollStartDelay, GitHub: true, Polls: true, Run: graphCheckPass},
		{ID: "watch", Title: "Pull request watcher", Kind: kindInterval, Every: watchEvery, MinEvery: 5 * time.Minute, MaxEvery: time.Hour,
			Desc:       "For repositories without a live webhook: pull requests that closed or merged, and what happened to prism's posted comments, spread across the interval. One with a live webhook gets a safety sweep every 6 hours, and deliveries GitHub couldn't make are asked for again.",
			StartDelay: pollStartDelay, GitHub: true, Polls: true, Run: watchJob},
		{ID: "mentions", Title: "Mentions without a webhook", Kind: kindInterval, Every: mentionEnvEvery(), MinEvery: minMentionEvery * time.Minute, MaxEvery: time.Hour,
			Desc:       "Answers mentions of prism’s GitHub App in pull request comments for repositories with on-demand reviews and no live webhook. A webhook answers at once.",
			StartDelay: pollStartDelay, GitHub: true, Polls: true, Run: mentionsJob},
		{ID: "asks", Title: "Lesson questions on GitHub", Kind: kindInterval, Every: watchEvery, MinEvery: 5 * time.Minute, MaxEvery: time.Hour,
			Desc:       "Reads the 👍 and 👎 on the questions prism asked about what it learned: in its replies on open pull requests, less often as they age, and on merged ones. At the merge it asks about lessons not asked about yet, and it hands unanswered ones to an admin when they time out.",
			StartDelay: pollStartDelay, GitHub: true, Run: askJob},
		{ID: "dream", Title: "Nightly dreaming", Kind: kindSchedule, Cron: "0 0 * * *", Presets: []string{"daily"}, Budget: true, StartDelay: pausedRecheck,
			Desc: "Runs the dreaming switches that are on (Settings → Dreaming) for each repository: cleaning up learnings, checking links, retiring outdated learnings and more. Passes with nothing new are skipped; it waits for running reviews, stops while model usage is high and tries again every 10 minutes until tonight's run is done. Money caps carry the rest over to the next night.",
			load: dreamJobCfg, save: saveDreamJobCfg, next: dreamNext, runBy: dreamJob},
		{ID: "cleanup", Title: "Cleanup", Kind: kindInterval, Every: 10 * time.Minute, MinEvery: 10 * time.Minute, MaxEvery: 10 * time.Minute, StartDelay: 10 * time.Minute,
			Desc:   "Removes the scratch folders and worktrees of reviews that are gone, commit trees no review uses, and handled-comment records older than 30 days. Keeps each listed repository's visibility on GitHub current, for the license page's usage count.",
			Locked: "prism needs it to keep its disk use in check", Run: cleanupJob},
		{ID: "learn-merged", Title: "Learning from merged pull requests", Kind: kindEvent,
			Desc:   "Reads a pull request merged into main once, and proposes rules from what its people said, in the learnings chat.",
			Locked: "on or off per repository: Settings → Repositories → “Learn from merged pull requests”"},
	}
}

// the advisory scan on a schedule: every listed repository with the check on
func advisoryScheduled() (RunOut, error) {
	n, failed := advisoryPassAll()
	out := RunOut{Msg: fmt.Sprintf("Scanned %d %s", n, plural(n, "repository", "repositories"))}
	if len(failed) > 0 {
		return out, fmt.Errorf("scanned %d; failed: %s", n-len(failed), strings.Join(failed, "; "))
	}
	return out, nil
}

func watchJob() (RunOut, error) {
	if !githubOff() {
		recoverDeliveriesDue() // deliveries GitHub couldn't make while prism was down (recovery.go)
	}
	n := watchPass()
	return RunOut{Msg: fmt.Sprintf("Checked %d %s", n, plural(n, "repository", "repositories"))}, nil
}

func mentionsJob() (RunOut, error) {
	n := mentionPass()
	if n == 0 {
		return RunOut{Msg: "No repository needs polling (webhooks are live, or on-demand is off)"}, nil
	}
	return RunOut{Msg: fmt.Sprintf("Polled %d %s", n, plural(n, "repository", "repositories"))}, nil
}

func askJob() (RunOut, error) {
	askPass()
	return RunOut{}, nil
}

func cleanupJob() (RunOut, error) {
	sweepStore()
	pruneHandled()
	pruneOSVQueries()
	pruneAudit()
	licensePass() // repositories' visibility, for counting usage (license.go)
	pruneWork()   // finished work older than 30 days (recovery.go)
	return RunOut{}, nil
}

// ---- dreaming: its time lives in Settings.Dream ----

func dreamJobCfg() JobCfg {
	d := getSettings().Dream
	return JobCfg{Enabled: d.Enabled, Cron: fmt.Sprintf("%d %d * * *", d.Minute, d.Hour), TZ: d.TZ}
}

func saveDreamJobCfg(c JobCfg) error {
	spec, err := parseCron(c.Cron)
	if err != nil {
		return err
	}
	return updateSettings(func(s *Settings) {
		// only the schedule: the switches and money caps (Settings → Dreaming) stay as they are
		s.Dream.Enabled, s.Dream.Hour, s.Dream.Minute, s.Dream.TZ = c.Enabled, cronOne(spec.hour, 0, 23), cronOne(spec.min, 0, 59), c.TZ
	})
}

// dreamSlots are the scheduled dreaming times around now, in the dream's zone: the latest at or before now
// (whose date names the night LastNight records), and the next one after it.
func dreamSlots(now time.Time) (last, next time.Time) {
	d := getSettings().Dream
	loc, err := zoneLoc(d.TZ)
	if err != nil {
		loc = time.Local
	}
	t := now.In(loc)
	at := func(day int) time.Time {
		x := t.AddDate(0, 0, day)
		return wallTime(x.Year(), x.Month(), x.Day(), d.Hour, d.Minute, loc)
	}
	if now.Before(at(0)) {
		return at(-1), at(0)
	}
	return at(0), at(1)
}

// scheduledBy: the run was started by the clock, not an admin's "Run now".
func scheduledBy(by string) bool { return by == "schedule" || by == "start (overdue)" }

// dreamNext keeps dreaming's rule: a night's run is due from its time until it has run; while it can't finish
// (usage high), it is tried again every 10 minutes, or when the model's pause ends (pausedRetryAt), past midnight too. Only a scheduled run completes a night: an
// admin's "Run now" doesn't.
func dreamNext(now time.Time, st *jobState) time.Time {
	c := dreamJobCfg()
	if !c.Enabled {
		return time.Time{}
	}
	last, next := dreamSlots(now)
	if loadDreamState().LastNight == last.Format("2006-01-02") {
		return next
	}
	if last.Format("2006-01-02") != now.In(last.Location()).Format("2006-01-02") {
		// before today's time, yesterday's run didn't finish: it is still due only when the schedule started it
		// (paused across midnight), never as a catch-up of a night prism was off or dreaming was off
		tried := false
		for _, r := range st.runs {
			if scheduledBy(r.By) {
				tried = !r.Start.Before(last)
				break
			}
		}
		if !tried {
			return next
		}
	}
	if len(st.runs) > 0 && st.runs[0].End != nil {
		return latest(now, pausedRetryAt(*st.runs[0].End))
	}
	return now
}

func dreamJob(by string) (RunOut, error) {
	night := "" // an admin's "Run now" never marks the night done: the scheduled run still comes
	if scheduledBy(by) {
		last, _ := dreamSlots(time.Now())
		night = last.Format("2006-01-02")
	}
	n, paused := nightly(night)
	if paused != "" {
		return RunOut{}, skipped("paused: %s", paused)
	}
	if n == 0 {
		return RunOut{Msg: "Nothing new to dream about"}, nil
	}
	return RunOut{Msg: fmt.Sprintf("Dreamed %d %s", n, plural(n, "repository", "repositories")), Link: "#/learnings"}, nil
}
