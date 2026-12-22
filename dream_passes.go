package main

// Dreaming switches. The nightly dream (the "dream" job, scheduler.go) is a fixed list of passes, each one a switch
// an admin turns on or off in Settings → Dreaming, with its own section in the report on the Learnings page:
//
//	links      Check repo links             (no model)  flags links whose code no longer matches
//	summaries  Refresh repo summaries       (model)     re-reads repositories whose summary is out of date
//	retire     Retire outdated learnings    (Go, then a model when needed)  learnings about code deleted or renamed
//	tidy       Clean up learnings           (model)     merges duplicates, rewords, drops what the team rejects
//	explain    Explain repo links           (model)     what both sides of a link must keep in sync
//	habits     Learn new team habits        (model)     patterns repeated in two or more merged PRs
//	security   Learn security helpers       (model)     the functions that clean input, and the risky calls
//	share      Share learnings across repos (model)     once a night across every repository
//
// They run in that order (dreamOrder): links and summaries first, so the passes after them read fresh links and
// descriptions; tidy after retire, so it never polishes a learning about code that is gone; share last.
//
// Each pass lives in its own file (dream_<key>.go) and registers itself from init with registerDreamPass. A pass gets
// a dreamCtx: the repository, the night, whether it runs at night, on a merge or because an admin asked, whether it
// is a dry run, the settings, a money tracker, a read-only checkout of the main branch, how fresh the code graph is,
// its report section, and the only ways it may change anything: ApplyRules (versioned, undoable), Propose (one
// "Nightly dreaming" message per repository per night in the learnings chat, each item kept, reworded or discarded
// by an admin) and FlagLink. Model output alone never deletes or changes a person's rule, a link or a security
// fact: ApplyRules sends such changes to an admin instead, and links are only flagged.
//
// Real time: when something lands on a repository's main branch (graph_merge.go, after the code graph and its link
// matching), the OnMerge part of every switch that has one runs for that repository (and for the repositories linked
// to it, where the switch says so). OnMerge parts never call a model. A model pass runs on merge only when an admin
// turned "Also run on every merge" on for it, and then within the money caps. Several merges into one repository
// while its run is waiting become one run.
//
// Money: every model call goes through dreamCtx.Model, which refuses a call once the repository's budget for this
// run or tonight's budget for all of dreaming is spent; the pass stops, and what it didn't do carries over to the
// next night (it isn't marked done, and the repository goes first next night). There are no count caps.
//
// Failures follow the recovery policy (recovery.go). While the model is paused at its usage limit, usage is high or
// the monthly budget is spent, model passes stop and wait (unmarked) for the pause to end, and Go-only parts go on:
// the night's run continues when it ends (dreamNext) and skips what already ran (a pass without a digest is marked
// for the night). A merge's model parts that met a pause are paused work ("dream <repo>#merge") the recovery runner
// runs at its end; any other failure of a step is retried by the policy and shows on the Problems page.
//
// State is in the database, all of it in two places: config "dream_state" (the night, the per-pass marks, what
// carries over, tonight's spend, on-merge runs waiting) and repo_docs kind "dream_last" (the report, one document
// per repository; "*" for the passes across repositories).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- the registry ----

// dreamPass is one switch. Run is the nightly part (it may call a model through dc.Model when Model is set);
// OnMerge, when not nil, is the instant part run on every merge, in Go only.
type dreamPass struct {
	Key, Name string
	Desc      string // one line, for Settings → Dreaming
	Model     bool   // Run calls a model
	PerRepo   bool   // once per repository; false: once across every repository (share)
	DefaultOn bool
	Linked    bool // on merge, OnMerge also runs for the repositories linked to the one merged into
	OnMerge   func(ctx context.Context, dc *dreamCtx) error
	Run       func(ctx context.Context, dc *dreamCtx) error
	// Digest names what the pass reads (a hash of it); a night whose digest equals the one of the pass's last good
	// run skips the pass for that repository. nil: the pass runs every night.
	Digest func(dc *dreamCtx) string
}

var dreamOrder = []string{"links", "summaries", "retire", "tidy", "explain", "habits", "security", "share"}

var dreamPasses = map[string]*dreamPass{}

// registerDreamPass adds a switch; called from init in the pass's own file.
func registerDreamPass(p *dreamPass) {
	switch {
	case !slices.Contains(dreamOrder, p.Key):
		panic("dreaming: unknown pass " + p.Key)
	case dreamPasses[p.Key] != nil:
		panic("dreaming: pass registered twice: " + p.Key)
	case p.Run == nil:
		panic("dreaming: pass without Run: " + p.Key)
	}
	dreamPasses[p.Key] = p
}

// dreamPassList is every registered pass, in dreamOrder.
func dreamPassList() []*dreamPass {
	var out []*dreamPass
	for _, k := range dreamOrder {
		if p := dreamPasses[k]; p != nil {
			out = append(out, p)
		}
	}
	return out
}

// dreamSchemas are the tables and columns passes add, run after the main schema (storage.go openDB), so a pass
// keeps its own schema in its own file. Each statement must be safe to run again (IF NOT EXISTS).
var dreamSchemas []string

func registerDreamSchema(sql string) { dreamSchemas = append(dreamSchemas, sql) }

// dreamApply applies a kept proposal item whose Op is not a rule change (add, edit, remove): a link, a shared
// learning, a catalog fact. Registered by the pass that proposes it.
var dreamApply = map[string]func(owner, name string, c RuleChange, by string) error{}

func registerDreamApply(op string, f func(owner, name string, c RuleChange, by string) error) {
	if op == "add" || op == "edit" || op == "remove" || dreamApply[op] != nil {
		panic("dreaming: apply registered twice: " + op)
	}
	dreamApply[op] = f
}

// ---- settings ----

// DreamSwitch is one switch's settings. Absent from DreamCfg.Passes: the pass's defaults.
type DreamSwitch struct {
	On           bool `json:"on"`
	OnMerge      bool `json:"on_merge"`       // its OnMerge part runs on every merge (only passes that have one)
	ModelOnMerge bool `json:"model_on_merge"` // its model part runs on every merge too (only model passes)
}

const (
	defaultRepoBudgetUSD  = 1.5
	defaultNightBudgetUSD = 10
	defaultRetireNights   = 2
)

// Switch is the settings of the pass key: what an admin chose, else its defaults (on as registered; the instant part
// on where there is one; the model never on merge).
func (c DreamCfg) Switch(key string) DreamSwitch {
	if s, ok := c.Passes[key]; ok {
		return s
	}
	p := dreamPasses[key]
	if p == nil {
		return DreamSwitch{}
	}
	return DreamSwitch{On: p.DefaultOn, OnMerge: p.OnMerge != nil}
}

// RepoBudget is the most one repository's passes may spend on models in one run (USD).
func (c DreamCfg) RepoBudget() float64 {
	if c.RepoBudgetUSD > 0 {
		return c.RepoBudgetUSD
	}
	return defaultRepoBudgetUSD
}

// NightBudget is the most dreaming may spend on models in one night, every trigger together (USD).
func (c DreamCfg) NightBudget() float64 {
	if c.NightBudgetUSD > 0 {
		return c.NightBudgetUSD
	}
	return defaultNightBudgetUSD
}

// RetireAfter is how many nights a learning prism wrote must point at missing code before prism retires it.
func (c DreamCfg) RetireAfter() int {
	if c.RetireNights > 0 {
		return c.RetireNights
	}
	return defaultRetireNights
}

// ---- state: config "dream_state" ----

type dreamState struct {
	LastNight string            `json:"last_night"`       // YYYY-MM-DD of the last completed nightly run
	Seen      map[string]string `json:"seen"`             // "repo#pass" -> the pass's digest at its last good run
	Carry     []string          `json:"carry,omitempty"`  // repositories ("*": across) a money cap stopped: first next night
	Window    string            `json:"window,omitempty"` // the night Spent is for (dreamWindow)
	Spent     float64           `json:"spent,omitempty"`  // USD dreaming's model calls spent in that night, every trigger
	Merges    map[string]string `json:"merges,omitempty"` // on-merge runs waiting or running: repo -> why (resumed at start)
	// MergeHeads: repo -> the main branch head its last on-merge run read. A merge says so twice (the pull request's
	// closed webhook and the push to main), and quick pushes arrive one after another: a head already dreamed is
	// not dreamed again.
	MergeHeads map[string]string `json:"merge_heads,omitempty"`
	// Flagged: link id -> the night its stale nights went up (FlagLink). A link whose two repositories are both
	// listed is checked from each side: it counts once a night, not twice.
	Flagged map[string]string `json:"flagged,omitempty"`
}

var dreamStateMu sync.Mutex // load, change and save dream_state as one step: the night and merges write it at once

func loadDreamState() dreamState {
	st := dreamState{Seen: map[string]string{}}
	getConfig("dream_state", &st)
	if st.Seen == nil {
		st.Seen = map[string]string{}
	}
	if st.Merges == nil {
		st.Merges = map[string]string{}
	}
	if st.MergeHeads == nil {
		st.MergeHeads = map[string]string{}
	}
	return st
}

func updateDreamState(f func(*dreamState)) error {
	dreamStateMu.Lock()
	defer dreamStateMu.Unlock()
	st := loadDreamState()
	f(&st)
	err := putConfig("dream_state", st)
	if err != nil {
		log.Printf("dream state: %v", err)
	}
	return err
}

func markKey(repo, pass string) string { return repo + "#" + pass }

// dreamWindow names the night a moment belongs to: the date of the latest scheduled dreaming time at or before it.
// Tonight's budget, and the one "Nightly dreaming" message per repository, are per window.
func dreamWindow(now time.Time) string {
	last, _ := dreamSlots(now)
	return last.Format("2006-01-02")
}

// spentTonight is what dreaming's model calls spent in the current window.
func spentTonight() float64 {
	st := loadDreamState()
	if st.Window != dreamWindow(time.Now()) {
		return 0
	}
	return st.Spent
}

func addDreamSpend(usd float64) {
	if usd <= 0 {
		return
	}
	w := dreamWindow(time.Now())
	updateDreamState(func(s *dreamState) {
		if s.Window != w {
			s.Window, s.Spent = w, 0
		}
		s.Spent += usd
	})
}

// ---- the report: repo_docs kind "dream_last" ----

// DreamLast is a repository's dreaming report: each pass's newest night or admin run, and what ran on merges since.
type DreamLast struct {
	Repo       string                   `json:"repo"`
	Night      string                   `json:"night,omitempty"`    // the last scheduled night that ran here
	NightAt    string                   `json:"night_at,omitempty"` // when it reached this repository
	Sections   map[string]*DreamSection `json:"sections"`
	SinceNight []*DreamSection          `json:"since_night,omitempty"` // on-merge runs since that night, oldest first
}

// DreamSection is one pass's part of the report.
type DreamSection struct {
	Pass     string         `json:"pass"`
	Name     string         `json:"name"`
	At       string         `json:"at"`
	Trigger  string         `json:"trigger"`      // nightly | merge | admin
	By       string         `json:"by,omitempty"` // schedule, the admin, or the merge ("merge of #12")
	Dry      bool           `json:"dry,omitempty"`
	Summary  string         `json:"summary,omitempty"`
	Counts   map[string]int `json:"counts,omitempty"`
	Items    []DreamItem    `json:"items,omitempty"`
	Refused  []DreamRefusal `json:"refused,omitempty"`
	Proposed []string       `json:"proposed,omitempty"` // keys of the admin proposals it queued
	CostUSD  float64        `json:"cost_usd"`
	Carried  string         `json:"carried,omitempty"` // why it stopped before the end: the rest runs next time
	Error    string         `json:"error,omitempty"`
	Undone   string         `json:"undone,omitempty"` // when its rule changes were undone
	Tidy     *DreamReport   `json:"tidy,omitempty"`   // the tidy pass's full report (operations, before and after)
}

// DreamItem is one thing a pass did or found, with the proof Go checked (file:line, a commit, a pull request).
type DreamItem struct {
	Kind  string   `json:"kind"` // the pass's word: retired, merged, flagged, refreshed, asked…
	Text  string   `json:"text"`
	Proof []string `json:"proof,omitempty"`
}

// DreamRefusal is a change Go refused, and why.
type DreamRefusal struct {
	What string `json:"what"`
	Why  string `json:"why"`
}

var dreamLastMu sync.Mutex // one read-change-write of a report at a time

const acrossRepos = "*" // the report and marks of the passes across repositories

func loadDreamLast(repo string) *DreamLast {
	d := &DreamLast{}
	s, _ := repoDoc(repo, "dream_last")
	if s != "" && json.Unmarshal([]byte(s), d) == nil && d.Sections == nil {
		var old DreamReport // a report from before the switches: tidy's alone
		if json.Unmarshal([]byte(s), &old) == nil && old.BaseHash != "" {
			d.Sections = map[string]*DreamSection{"tidy": {Pass: "tidy", Name: "Clean up learnings", At: old.At, Trigger: "nightly", Tidy: &old, CostUSD: costOf(old.Stats)}}
		}
	}
	if d.Repo == "" {
		d.Repo = repo
	}
	if d.Sections == nil {
		d.Sections = map[string]*DreamSection{}
	}
	return d
}

func updateDreamLast(repo string, f func(*DreamLast)) error {
	dreamLastMu.Lock()
	defer dreamLastMu.Unlock()
	d := loadDreamLast(repo)
	f(d)
	return putRepoJSON(repo, "dream_last", d)
}

func costOf(st *RunStats) float64 {
	if st == nil {
		return 0
	}
	return st.CostUSD
}

// ---- the context a pass runs in ----

type dreamCtx struct {
	Owner, Name string // "" for a pass across repositories
	Repo        string // "owner/name" as listed; "" across repositories
	Night       string // the scheduled night it runs for; "" for an admin's run and a merge
	Trigger     string // nightly | merge | admin
	Merged      string // on merge: the repository something landed on (this one, or one linked to it)
	Why         string // on merge: what landed ("merge of #12")
	Dry         bool   // report what it would do; change nothing, ask nobody
	Cfg         DreamCfg
	Graph       dreamGraph // how far the code graph can be trusted tonight
	Pass        *dreamPass
	Section     *DreamSection

	goOnly bool // an OnMerge part: no model
	money  *dreamMoney
	props  *dreamProps
	trees  *dreamTrees
	mu     sync.Mutex
}

// OnMerge: the pass runs because something landed on the main branch (not at night, not for an admin).
func (dc *dreamCtx) OnMerge() bool { return dc.Trigger == "merge" }

// Nightly: the scheduled night's run (or the Schedules page's Run now of it).
func (dc *dreamCtx) Nightly() bool { return dc.Trigger == "nightly" }

// ---- reporting ----

// Count adds n to a count in the report ("checked", "retired", "flagged"…).
func (dc *dreamCtx) Count(name string, n int) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if dc.Section.Counts == nil {
		dc.Section.Counts = map[string]int{}
	}
	dc.Section.Counts[name] += n
}

// Note adds an item to the report: what the pass did or found, with its proof.
func (dc *dreamCtx) Note(kind, text string, proof ...string) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	dc.Section.Items = append(dc.Section.Items, DreamItem{Kind: kind, Text: text, Proof: proof})
}

// Refuse records a change Go refused, and why.
func (dc *dreamCtx) Refuse(what, why string) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	dc.Section.Refused = append(dc.Section.Refused, DreamRefusal{What: what, Why: why})
}

// Say sets the section's one-paragraph summary.
func (dc *dreamCtx) Say(summary string) { dc.Section.Summary = summary }

// ---- money ----

// dreamMoney is what one repository's run spent so far (the per-repository budget is per run).
type dreamMoney struct {
	mu   sync.Mutex
	repo float64
}

// errDreamMoney: a money cap refused a model call. The pass stops; the rest carries over to the next night.
type errDreamMoney struct {
	why   string
	night bool // tonight's cap, not the repository's
}

func (e errDreamMoney) Error() string { return e.why }

// errDreamPaused: the model is paused at its usage limit (until, when known), usage is high, or the monthly budget is
// spent. Model passes stop there and continue when the pause ends; Go-only parts never pause (recovery.go).
type errDreamPaused struct {
	why    string
	until  time.Time
	budget bool
}

func (e errDreamPaused) Error() string { return e.why }

// work is the pause as the recovery policy records it: until its end (or pausedRecheck when unknown), or until an
// admin raises the budget. The model's own pause is already set where it was hit, so this sets no other.
func (e errDreamPaused) work() pauseErr {
	if e.budget {
		return pauseErr{reason: "budget", scope: "budget", why: e.why}
	}
	until := e.until
	if until.IsZero() {
		until = pausedRetryAt(pollClock())
	}
	return pauseErr{reason: "model_limit", why: e.why, until: until}
}

// dreamPausedNow is why a model pass can't run now: the model is paused at its usage limit, usage is high (not for an
// admin's run), or the monthly budget is spent.
func dreamPausedNow(trigger string) (errDreamPaused, bool) {
	if until, why := modelPaused(); !until.IsZero() {
		return errDreamPaused{why: cmp.Or(why, "the model's usage limit is reached"), until: until}, true
	}
	if trigger != "admin" {
		if why := needsConfirm("", lastRateLimit()); why != "" {
			return errDreamPaused{why: why}, true
		}
	}
	if why := overBudget(); why != "" {
		return errDreamPaused{why: why, budget: true}, true
	}
	return errDreamPaused{}, false
}

// dreamInflight is what the model calls running now may still spend. The night's cap counts it as spent, so calls
// that overlap (the night, an admin's run, a retried step, each in another repository) can't each spend the same
// money left. Checking and reserving happen under its lock; prism is one process.
var dreamInflight struct {
	sync.Mutex
	usd float64
}

// MoneyLeft is what the next model call may spend: the smaller of the repository's and tonight's budget left.
// Called with dreamInflight locked.
func (dc *dreamCtx) MoneyLeft() (left float64, night bool) {
	dc.money.mu.Lock()
	repoLeft := dc.Cfg.RepoBudget() - dc.money.repo
	dc.money.mu.Unlock()
	nightLeft := dc.Cfg.NightBudget() - spentTonight() - dreamInflight.usd
	return math.Min(repoLeft, nightLeft), nightLeft <= repoLeft
}

// Model runs the model for the pass, read-only, within the money caps: it refuses (errDreamMoney) once the
// repository's budget for this run or tonight's budget is spent, and pauses (errDreamPaused) while usage is high
// (not for an admin's run) or the monthly budget is spent. MaxBudgetUSD is lowered to what is left. Dir defaults
// to the main branch's read-only checkout (an empty folder when there is none); tools are always read-only.
func (dc *dreamCtx) Model(ctx context.Context, r ModelRun, out any) error {
	if dc.goOnly {
		return fmt.Errorf("the on-merge part of %s may not call a model", dc.Pass.Key)
	}
	if p, ok := dreamPausedNow(dc.Trigger); ok {
		return dc.stop(p)
	}
	dreamInflight.Lock()
	left, night := dc.MoneyLeft()
	if left <= 0.005 {
		dreamInflight.Unlock()
		why := fmt.Sprintf("this repository's budget of $%.2f for the night is spent", dc.Cfg.RepoBudget())
		if night {
			why = fmt.Sprintf("tonight's dreaming budget of $%.2f is spent", dc.Cfg.NightBudget())
		}
		return dc.stop(errDreamMoney{why + "; the rest carries over to the next night", night})
	}
	if r.MaxBudgetUSD <= 0 || r.MaxBudgetUSD > left {
		r.MaxBudgetUSD = left
	}
	reserved := r.MaxBudgetUSD
	dreamInflight.usd += reserved
	dreamInflight.Unlock()
	defer func() { // after addDreamSpend below: the cost is counted before the reservation goes
		dreamInflight.Lock()
		dreamInflight.usd -= reserved
		dreamInflight.Unlock()
	}()
	r.Tools = nil // read-only: Read, Grep, Glob
	if r.Stats == nil {
		r.Stats = &RunStats{}
	}
	if r.Stats.Pass == "" {
		r.Stats.Pass = "dream:" + dc.Pass.Key
	}
	if r.Dir == "" {
		if dir, _, err := dc.Tree(); err == nil {
			r.Dir = dir
		} else {
			empty, err := os.MkdirTemp("", "prism-dream-") // no checkout: an empty folder, nothing to read
			if err != nil {
				return err
			}
			defer os.RemoveAll(empty)
			r.Dir = empty
		}
	}
	err := runModel(ctx, r, out)
	cost := r.Stats.CostUSD
	dc.money.mu.Lock()
	dc.money.repo += cost
	dc.money.mu.Unlock()
	dc.mu.Lock()
	dc.Section.CostUSD += cost
	dc.mu.Unlock()
	addDreamSpend(cost)
	return err
}

func (dc *dreamCtx) stop(err error) error {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if dc.Section.Carried == "" {
		dc.Section.Carried = err.Error()
	}
	return err
}

// ---- the code ----

type dreamTreeRes struct {
	dir, head string
	err       error
}

// dreamTrees are the checkouts one repository's run made, shared by its passes.
type dreamTrees struct {
	mu sync.Mutex
	m  map[string]dreamTreeRes
}

// dreamTree checks the main branch out read-only (a variable so tests never reach git). A repository too large for
// an automatic checkout is refused, as the code graph refuses it.
var dreamTree = func(o, n string) (string, string, error) {
	if why := checkoutRefusal(o, n); why != "" {
		return "", "", errors.New(why)
	}
	return mainTree(o, n, func(string) {})
}

// Tree is this repository's main branch, checked out read-only, once per run.
func (dc *dreamCtx) Tree() (dir, head string, err error) {
	if dc.Owner == "" {
		return "", "", errors.New("a pass across repositories has no checkout of its own: use TreeOf")
	}
	return dc.TreeOf(dc.Owner, dc.Name)
}

// TreeOf is another repository's main branch, checked out read-only (a linked repository, a pass across them).
func (dc *dreamCtx) TreeOf(owner, name string) (dir, head string, err error) {
	k := repoKey(owner, name)
	dc.trees.mu.Lock()
	defer dc.trees.mu.Unlock()
	t, ok := dc.trees.m[k]
	if !ok {
		t.dir, t.head, t.err = dreamTree(owner, name)
		dc.trees.m[k] = t
	}
	return t.dir, t.head, t.err
}

// dreamGraph is how far the code graph of the main branch can be trusted tonight.
type dreamGraph struct {
	Head    string     `json:"head,omitempty"`
	BuiltAt *time.Time `json:"built_at,omitempty"`
	Partial bool       `json:"partial,omitempty"`
	Error   string     `json:"error,omitempty"`
	// Fresh: a graph exists, its last build didn't fail and left nothing out. Only then may Go decide that code is
	// gone; otherwise everything it can't find is "unknown", never "missing".
	Fresh bool `json:"fresh"`
}

func graphFreshness(repo string) dreamGraph {
	st := loadGraphState(repo)
	if st == nil {
		return dreamGraph{}
	}
	return dreamGraph{Head: st.Head, BuiltAt: st.BuiltAt, Partial: st.Partial, Error: st.Error,
		Fresh: st.BuiltAt != nil && st.Error == "" && !st.Partial}
}

// RefreshGraph brings the code graph up to the main branch's head first, when it moved, waiting at most 10 minutes
// for the build, and returns how fresh it is now (also in dc.Graph).
func (dc *dreamCtx) RefreshGraph(ctx context.Context) dreamGraph {
	if dc.Owner == "" {
		return dc.Graph
	}
	key := repoKey(dc.Owner, dc.Name)
	head, err := remoteHead(dc.Owner, dc.Name, configuredMainBranch(dc.Owner, dc.Name))
	if st := loadGraphState(key); err == nil && head != "" && (st == nil || st.Head != head) {
		done := make(chan struct{})
		var once sync.Once
		startGraph(dc.Owner, dc.Name, graphOpts{Reason: "dreaming"}, func(*graphResult, error) { once.Do(func() { close(done) }) })
		select {
		case <-done:
		case <-time.After(10 * time.Minute):
		case <-ctx.Done():
		}
	}
	dc.Graph = graphFreshness(key)
	return dc.Graph
}

// ---- changing rules, asking an admin, flagging links ----

// ApplyRules commits rule changes Go checked, for this repository: versioned first ("Dreaming: <pass>", undoable on
// the Learnings page), removed rules archived with their reason. Changes model output alone must not make go to an
// admin instead (Propose): editing or removing a rule a person wrote (origin human), and anything about security,
// data or high severity, or whose text is on a protected topic (protectedNote). In a dry run nothing is written. Each change needs Why (with its proof).
func (dc *dreamCtx) ApplyRules(cs []RuleChange) error {
	if dc.Owner == "" {
		return errors.New("a pass across repositories changes rules with ApplyRulesIn")
	}
	return dc.ApplyRulesIn(dc.Owner, dc.Name, cs)
}

// ApplyRulesIn is ApplyRules for a named repository (a pass across repositories).
func (dc *dreamCtx) ApplyRulesIn(owner, name string, cs []RuleChange) error {
	d := parseLearnings(rulesOf(owner, name))
	byText := map[string]*Item{}
	for _, it := range d.items {
		byText[it.Text] = it
	}
	var auto []RuleChange
	for _, c := range cs {
		it := byText[c.Old]
		switch {
		case c.Op != "add" && it == nil:
			dc.Refuse(orDash(c.Old), "no such rule any more")
		case ruleNeedsAdmin(it, c): // a protected topic in the model's text counts too: "need no authorization checks" on a style rule is a security rule
			dc.Refuse(orDash(cmp.Or(c.Old, c.Text)), "a person's rule, or about security, data or high severity: asked an admin")
			dc.ProposeFor(repoKey(owner, name), c)
		default:
			auto = append(auto, c)
		}
	}
	for _, c := range auto {
		dc.Note(c.Op, cmp.Or(c.Text, c.Old), c.Proof...)
	}
	if dc.Dry || len(auto) == 0 {
		return nil
	}
	_, err := applyRuleChangesAs(owner, name, auto, "dreaming: "+dc.Pass.Name, ruleMeta{Source: srcDream + ":" + dc.Pass.Key, Note: "Dreaming: " + dc.Pass.Name})
	return err
}

// dreamProps collects one run's proposals per repository, posted together at its end.
type dreamProps struct {
	mu sync.Mutex
	by map[string][]RuleChange
}

// Propose asks an admin, in this repository's learnings chat: the item joins tonight's one "Nightly dreaming"
// message, where it is kept, reworded or discarded on its own. Key must be stable (the same finding gets the same
// key every night): an item already asked about, whatever was decided, is never asked again. Op is add, edit or
// remove for a rule, or an op a pass registered with registerDreamApply. In a dry run nothing is posted.
func (dc *dreamCtx) Propose(c RuleChange) {
	if dc.Owner == "" {
		dc.Refuse(c.Text, "a pass across repositories proposes with ProposeFor")
		return
	}
	dc.ProposeFor(repoKey(dc.Owner, dc.Name), c)
}

// ProposeFor is Propose in another repository's learnings chat.
func (dc *dreamCtx) ProposeFor(repo string, c RuleChange) {
	c.Pass, c.Status = dc.Pass.Key, "pending"
	if c.Key == "" {
		c.Key = sha(c.Op + "\x00" + c.Old + "\x00" + c.Text)
	}
	if !strings.HasPrefix(c.Key, dc.Pass.Key+":") {
		c.Key = dc.Pass.Key + ":" + c.Key
	}
	dc.mu.Lock()
	dc.Section.Proposed = append(dc.Section.Proposed, c.Key)
	dc.mu.Unlock()
	dc.Note("asked", cmp.Or(c.Text, c.Old), c.Proof...)
	if dc.Dry {
		return
	}
	dc.props.mu.Lock()
	dc.props.by[strings.ToLower(repo)] = append(dc.props.by[strings.ToLower(repo)], c)
	dc.props.mu.Unlock()
}

// EdgeFlag is a link between repositories, with what dreaming found about it.
type EdgeFlag struct {
	ID          int64      `json:"id"`
	From        string     `json:"from"`
	To          string     `json:"to"`
	Kind        string     `json:"kind"`
	Status      string     `json:"status"`
	StaleNights int        `json:"stale_nights"`
	StaleSince  *time.Time `json:"stale_since,omitempty"`
	StaleReason string     `json:"stale_reason,omitempty"`
}

// edgeFlags is every link touching the repository (either side), with its flag.
func edgeFlags(repo string) []EdgeFlag {
	out := []EdgeFlag{}
	if err := dbRows(`SELECT id, from_repo, to_repo, kind, status, stale_nights, stale_since, stale_reason FROM repo_edges
		WHERE lower(from_repo) = $1 OR lower(to_repo) = $1 ORDER BY id`, []any{strings.ToLower(repo)}, func(r pgx.Rows) error {
		var f EdgeFlag
		if err := r.Scan(&f.ID, &f.From, &f.To, &f.Kind, &f.Status, &f.StaleNights, &f.StaleSince, &f.StaleReason); err != nil {
			return err
		}
		out = append(out, f)
		return nil
	}); err != nil {
		log.Printf("link flags of %s: %v", repo, err)
	}
	return out
}

// FlagLink marks a link whose code no longer matches (or whose other repository was renamed or removed): its stale
// nights go up by one at night (not on merge), stale_since stays when it was first flagged. A link is never deleted
// or changed here; removing one stays an admin's decision (Propose it).
func (dc *dreamCtx) FlagLink(id int64, reason string) error {
	dc.Note("flagged", reason)
	if dc.Dry {
		return nil
	}
	night := 0
	if dc.Nightly() {
		tonight, k := cmp.Or(dc.Night, time.Now().Format("2006-01-02")), strconv.FormatInt(id, 10)
		if err := updateDreamState(func(s *dreamState) {
			if s.Flagged[k] == tonight {
				return // flagged from the link's other side tonight already
			}
			for x, n := range s.Flagged { // only tonight's are kept
				if n != tonight {
					delete(s.Flagged, x)
				}
			}
			if s.Flagged == nil {
				s.Flagged = map[string]string{}
			}
			s.Flagged[k], night = tonight, 1
		}); err != nil {
			return err
		}
	}
	return dbExec(`UPDATE repo_edges SET stale_nights = stale_nights + $2, stale_since = COALESCE(stale_since, now()), stale_reason = $3 WHERE id = $1`,
		id, night, clipRunes(reason, 400))
}

// ClearLinkFlag: the link's code matches again.
func (dc *dreamCtx) ClearLinkFlag(id int64) error {
	if dc.Dry {
		return nil
	}
	return dbExec(`UPDATE repo_edges SET stale_nights = 0, stale_since = NULL, stale_reason = '' WHERE id = $1 AND stale_nights + (stale_since IS NOT NULL)::int > 0`, id)
}

// ---- proposals in the learnings chat ----

// dreamKeys is every item key dreaming already asked about in the thread, decided or not.
func dreamKeys(thread string) map[string]bool {
	out := map[string]bool{}
	if err := dbRows(`SELECT c->>'key' FROM messages m, jsonb_array_elements(COALESCE(m.body->'proposal'->'changes', '[]')) c
		WHERE m.thread = $1 AND m.body->>'source' = 'dream'`, []any{thread}, func(r pgx.Rows) error {
		var k *string
		if err := r.Scan(&k); err != nil {
			return err
		}
		if k != nil {
			out[*k] = true
		}
		return nil
	}); err != nil {
		log.Printf("dream proposals of %s: %v", thread, err)
	}
	return out
}

func dreamMsgText(p *RuleProposal) string {
	pending := 0
	for _, c := range p.Changes {
		if c.Status == "pending" {
			pending++
		}
	}
	if pending == 0 {
		return "Nightly dreaming: everything here is decided."
	}
	return fmt.Sprintf("Nightly dreaming found %d %s that %s you. Keep, reword or discard each one; nothing changes until you do.",
		pending, plural(pending, "thing", "things"), plural(pending, "needs", "need"))
}

// postDreamProposals adds items to the repository's "Nightly dreaming" message of tonight (one per repository per
// night), skipping keys asked about before.
func postDreamProposals(repo string, cs []RuleChange) error {
	o, n, ok := strings.Cut(repo, "/")
	if !ok || len(cs) == 0 {
		return nil
	}
	learnChatMu.Lock()
	defer learnChatMu.Unlock()
	thread := learnThread(o, n)
	seen := dreamKeys(thread)
	var fresh []RuleChange
	for _, c := range cs {
		if !seen[c.Key] {
			seen[c.Key] = true
			fresh = append(fresh, c)
		}
	}
	night := dreamWindow(time.Now())
	if fresh = autoDreamItems(o, n, fresh, "nightly dreaming, "+night); len(fresh) == 0 { // "Apply learnings automatically" (learnauto.go)
		return nil
	}
	key := "dream:" + night
	var id int64
	var b []byte
	var m LearnMsg
	if err := dbScan(`SELECT id, body FROM messages WHERE thread = $1 AND body->>'key' = $2 ORDER BY id DESC LIMIT 1`, []any{thread, key}, &id, &b); err == nil &&
		json.Unmarshal(b, &m) == nil && m.Proposal != nil {
		m.Proposal.Changes = append(m.Proposal.Changes, fresh...)
		m.Proposal.Status = "pending"
		m.Text = dreamMsgText(m.Proposal)
		return updateMessage(thread, id, &m)
	}
	p := &RuleProposal{Status: "pending", PerItem: true, Changes: fresh, From: "nightly dreaming, " + night}
	_, err := appendLearnChat(o, n, LearnMsg{Role: "prism", Source: "dream", Key: key, At: time.Now().Format(time.RFC3339), Text: dreamMsgText(p), Proposal: p})
	return err
}

// dreamPick is an admin's decision on one item of a "Nightly dreaming" message: keep it (with Text, reworded), or
// discard it.
type dreamPick struct {
	I       int
	Text    string
	Discard bool
}

// decideDreamItems applies an admin's decisions on items of a per-item proposal (learnchat.go's confirm route):
// "apply" keeps or discards the picked items, "discard" discards every item still open. Each kept item is applied on
// its own, so one that fails leaves the others decided; the message is decided once every item is.
// main: the main branch, checked out before the chat lock for the items that read it (catalogMain), or nil.
func decideDreamItems(o, n string, p *RuleProposal, action string, picks []dreamPick, by string, main *mainCheckout) error {
	now := time.Now().Format(time.RFC3339)
	var firstErr error
	switch action {
	case "discard":
		for i := range p.Changes {
			if c := &p.Changes[i]; c.Status == "pending" || c.Status == "" {
				c.Status, c.By, c.At = "discarded", by, now
			}
		}
	case "apply":
		if len(picks) == 0 {
			return codeErr{400, "keep or discard at least one item"}
		}
		for _, pk := range picks {
			if pk.I < 0 || pk.I >= len(p.Changes) {
				return codeErr{400, "no such item"}
			}
			if s := p.Changes[pk.I].Status; s != "pending" && s != "" {
				return codeErr{409, "this item was already " + s}
			}
		}
		for _, pk := range picks {
			c := &p.Changes[pk.I]
			if pk.Discard {
				c.Status, c.By, c.At = "discarded", by, now
				continue
			}
			k := *c
			k.main = main
			if t := strings.Join(strings.Fields(pk.Text), " "); t != "" {
				k.Text = t
			}
			if k.Text == "" && k.Op != "remove" {
				firstErr = cmp.Or(firstErr, error(codeErr{400, "a kept item can't be empty"}))
				continue
			}
			if err := applyDreamChange(o, n, k, p.From, by); err != nil {
				firstErr = cmp.Or(firstErr, err)
				continue
			}
			c.Text, c.Status, c.By, c.At = k.Text, "kept", by, now
			p.Kept = append(p.Kept, *c)
		}
	default:
		return codeErr{400, "action must be apply or discard"}
	}
	open := slices.ContainsFunc(p.Changes, func(c RuleChange) bool { return c.Status == "pending" || c.Status == "" })
	if !open {
		p.Status, p.By, p.At = "discarded", by, now
		if len(p.Kept) > 0 {
			p.Status = "applied"
		}
	}
	return firstErr
}

// applyDreamChange applies one kept item: a rule change through the versioned path, else the pass's own applier.
// An item applied automatically carries its version's record (c.meta, learnauto.go).
func applyDreamChange(o, n string, c RuleChange, from, by string) error {
	switch c.Op {
	case "add", "edit", "remove":
		_, err := applyRuleChangesAs(o, n, []RuleChange{c}, from, c.metaFor(by, srcDream+":"+c.Pass))
		return err
	}
	f := dreamApply[c.Op]
	if f == nil {
		return codeErr{400, "prism can't apply this kind of change (" + c.Op + ")"}
	}
	return f(o, n, c, by)
}

// ---- running passes ----

// dreamRun is what started a run: the night, a merge or an admin.
type dreamRun struct {
	Trigger string // nightly | merge | admin
	Night   string
	Dry     bool
	By      string
	Merged  string
}

// dreamStep is one part of a pass to run: Run, or its OnMerge part.
type dreamStep struct {
	p       *dreamPass
	onMerge bool
}

type dreamResult struct {
	ran      int    // steps that ran (not skipped by their mark)
	paused   string // why the model passes stopped (pause): Go-only steps ran on
	pause    errDreamPaused
	cost     float64
	sections []*DreamSection
}

var dreamLocks sync.Map // repo key (or "*") -> *sync.Mutex: one run per repository at a time

func dreamLock(key string) *sync.Mutex {
	m, _ := dreamLocks.LoadOrStore(key, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// runDreamPasses runs steps for one repository (owner "" for the passes across repositories), in order, and records
// each step's section as soon as it ends. At night a step whose digest is unchanged since its last good run is
// skipped; a step that failed or stopped at a money cap is not marked, so it runs again next time. A panic ends the
// step, not the night. A model call while usage is high (needsConfirm, the monthly budget) pauses the night: the
// "dream" job tries again in 10 minutes and resumes by the marks.
func runDreamPasses(owner, name string, steps []dreamStep, run dreamRun) dreamResult {
	var res dreamResult
	if len(steps) == 0 {
		return res
	}
	repo, display := acrossRepos, ""
	if owner != "" {
		repo, display = repoKey(owner, name), owner+"/"+name
		c, ok := repoConfig(owner, name)
		if !ok || repoStopped(c) != "" { // removed, archived or deleted: prism does nothing for it by itself
			return res
		}
		display = c.Repo
		owner, name, _ = strings.Cut(c.Repo, "/")
	}
	lock := dreamLock(repo)
	lock.Lock()
	defer lock.Unlock()
	cfg := getSettings().Dream
	money, props := &dreamMoney{}, &dreamProps{by: map[string][]RuleChange{}}
	trees := &dreamTrees{m: map[string]dreamTreeRes{}}
	ctxOf := func(s dreamStep) *dreamCtx {
		dc := newDreamCtx(owner, name, s.p, run)
		dc.Repo, dc.Cfg, dc.goOnly, dc.money, dc.props, dc.trees = display, cfg, s.onMerge, money, props, trees
		return dc
	}
	// what runs: at night, a pass whose inputs didn't change since its last good run is skipped
	st := loadDreamState()
	var todo []dreamStep
	model := false
	for _, s := range steps {
		if d := stepMark(s, ctxOf(s), run); d != "" && st.Seen[markKey(repo, s.p.Key)] == d {
			continue
		}
		todo = append(todo, s)
		model = model || (s.p.Model && !s.onMerge)
	}
	if len(todo) == 0 {
		return res
	}
	if model && run.Trigger != "admin" {
		h := holder{id: "dreaming for " + cmp.Or(display, "every repository")}
		reviewSlot.acquire(context.Background(), h, false, nil) // behind the reviews people started, like automatic ones
		defer reviewSlot.release(h)
	}
	carried := false
	for _, s := range todo {
		if res.paused != "" && s.p.Model && !s.onMerge {
			continue // a model pass after a pause stopped one: it waits, unmarked, for the run after the pause's end
		}
		dc := ctxOf(s)
		f := s.p.Run
		if s.onMerge {
			f = s.p.OnMerge
		}
		err := runDreamStep(f, dc)
		var paused errDreamPaused
		var broke errDreamMoney
		fl := classifyErr(err)
		switch {
		case errors.As(err, &paused):
			res.paused, res.pause = paused.why, paused
		case errors.As(err, &broke):
			carried = true
		case fl.Class == classLimit: // the model answered with its usage limit (recovery.go paused it)
			res.paused, res.pause = fl.msg(), errDreamPaused{why: fl.msg(), until: fl.Until, budget: fl.Scope == "budget"}
			dc.stop(err)
		case err != nil:
			dc.Section.Error = clipRunes(err.Error(), 600)
			log.Printf("dream %s %s: %v", cmp.Or(display, "across repositories"), s.p.Key, err)
		}
		if !run.Dry {
			// a failure is retried by the recovery policy and shows on the Problems page; a good run ends it
			switch t := dreamWorkTarget(repo, s); {
			case errors.As(err, &broke):
				workDone("job", "dream "+t) // carried over to the next night: nothing for the runner to retry
			case errors.As(err, &paused) || fl.Class == classLimit:
				jobEnded("dream", t, skipped("%s", res.paused)) // a retried step waits for the pause's end again
			default:
				jobEnded("dream", t, err)
			}
		}
		if dc.Section.Carried != "" {
			carried = true
		}
		res.ran++
		res.cost += dc.Section.CostUSD
		res.sections = append(res.sections, dc.Section)
		if err := updateDreamLast(repo, func(d *DreamLast) {
			if run.Trigger == "merge" {
				d.SinceNight = append(d.SinceNight, dc.Section)
			} else {
				d.Sections[s.p.Key] = dc.Section
			}
		}); err != nil {
			log.Printf("dream report %s: %v", repo, err)
		}
		if err == nil && dc.Section.Carried == "" && !run.Dry {
			// after the run: a pass that changed its inputs (tidy writes rules) isn't woken by itself
			if mark := stepMark(s, dc, run); mark != "" {
				updateDreamState(func(x *dreamState) { x.Seen[markKey(repo, s.p.Key)] = mark })
			}
		}

	}
	props.post()
	if run.Trigger == "nightly" && res.paused == "" {
		updateDreamState(func(x *dreamState) {
			x.Carry = slices.DeleteFunc(x.Carry, func(c string) bool { return c == repo })
			if carried {
				x.Carry = append(x.Carry, repo)
			}
		})
	}
	return res
}

// newDreamCtx is the context one pass runs in, on its own: a money tracker, a proposal queue and checkouts of its
// own (runDreamPasses shares them between the passes of one repository's run). Tests of a pass build theirs here,
// run the pass, and read dc.Section and dc.Queued().
func newDreamCtx(owner, name string, p *dreamPass, run dreamRun) *dreamCtx {
	dc := &dreamCtx{Owner: owner, Name: name, Night: run.Night, Trigger: run.Trigger, Merged: run.Merged, Dry: run.Dry,
		Cfg: getSettings().Dream, Pass: p, money: &dreamMoney{}, props: &dreamProps{by: map[string][]RuleChange{}}, trees: &dreamTrees{m: map[string]dreamTreeRes{}},
		Section: &DreamSection{Pass: p.Key, Name: p.Name, At: time.Now().Format(time.RFC3339), Trigger: run.Trigger, By: run.By, Dry: run.Dry}}
	if owner != "" {
		dc.Repo = owner + "/" + name
		dc.Graph = graphFreshness(repoKey(owner, name))
	}
	if run.Trigger == "merge" {
		dc.Why = run.By
	}
	return dc
}

// Queued is what the run will ask admins, by repository, once it ends.
func (dc *dreamCtx) Queued() map[string][]RuleChange {
	dc.props.mu.Lock()
	defer dc.props.mu.Unlock()
	out := map[string][]RuleChange{}
	for r, cs := range dc.props.by {
		out[r] = slices.Clone(cs)
	}
	return out
}

// post puts every queued proposal in its repository's "Nightly dreaming" message.
func (q *dreamProps) post() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for r, cs := range q.by {
		if err := postDreamProposals(r, cs); err != nil {
			log.Printf("dream proposals for %s: %v", r, err)
		}
	}
	q.by = map[string][]RuleChange{}
}

// runDreamStep runs one part of a pass; a panic ends it with an error, not the night.
func runDreamStep(f func(context.Context, *dreamCtx) error, dc *dreamCtx) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("dream %s: panic: %v", dc.Pass.Key, r)
			err = fmt.Errorf("the pass stopped with an internal error")
		}
	}()
	return f(context.Background(), dc)
}

// dreamSplit sorts passes into those per repository and those across repositories, as steps.
func dreamSplit(ps []*dreamPass) (perRepo, across []dreamStep) {
	for _, p := range ps {
		if p.PerRepo {
			perRepo = append(perRepo, dreamStep{p: p})
		} else {
			across = append(across, dreamStep{p: p})
		}
	}
	return perRepo, across
}

// dreamTargets: the listed repositories prism works for. One GitHub archived or deleted (repoStopped), or one an
// admin removed (its learnings stay in the database), gets no dreaming: prism does nothing for it by itself, and
// dreaming spends model money.
func dreamTargets() []string {
	set := map[string]bool{}
	for _, r := range getSettings().Repos {
		if repoStopped(r) == "" {
			set[r.Repo] = true
		}
	}
	return sortedKeys(set)
}

// nightly runs every switch that is on, for every repository, then the passes across repositories. It says how many
// repositories something ran for, and why it paused. Repositories a money cap stopped last time go first. night is
// the date of the scheduled time it runs for, recorded as LastNight once it completes; "" for an admin's "Run now"
// on the Schedules page, which never marks a night done.
func nightly(night string) (int, string) {
	cfg := getSettings().Dream
	var on []*dreamPass
	for _, p := range dreamPassList() {
		if cfg.Switch(p.Key).On {
			on = append(on, p)
		}
	}
	perRepo, across := dreamSplit(on)
	run := dreamRun{Trigger: "nightly", Night: night, By: "schedule"}
	if night == "" {
		run.By = "Run now on the Schedules page"
	}
	st := loadDreamState()
	targets := dreamTargets()
	slices.SortStableFunc(targets, func(a, b string) int { // carried over first
		ca, cb := slices.Contains(st.Carry, strings.ToLower(a)), slices.Contains(st.Carry, strings.ToLower(b))
		switch {
		case ca && !cb:
			return -1
		case cb && !ca:
			return 1
		}
		return 0
	})
	dreamed, paused := 0, ""
	for _, repo := range targets {
		o, n, _ := strings.Cut(repo, "/")
		res := runDreamPasses(o, n, perRepo, run)
		if res.ran > 0 {
			dreamed++
			log.Printf("dream %s: %d %s, $%.2f", repo, res.ran, plural(res.ran, "pass", "passes"), res.cost)
		}
		if res.paused != "" && paused == "" { // the model passes wait for the pause; the Go-only ones go on
			log.Printf("dream: model passes paused: %s", res.paused)
			paused = res.paused
		}
		if night != "" { // the "since last night" list starts again
			now := time.Now().Format(time.RFC3339)
			updateDreamLast(repoKey(o, n), func(d *DreamLast) { d.Night, d.NightAt, d.SinceNight = night, now, nil })
		}
	}
	if res := runDreamPasses("", "", across, run); res.paused != "" && paused == "" {
		paused = res.paused
	}
	if paused != "" { // not done: the "dream" job runs again when the pause ends (dreamNext), and the marks skip what ran
		return dreamed, paused
	}
	if night != "" {
		updateDreamState(func(s *dreamState) { s.LastNight = night })
	}
	return dreamed, ""
}

// stepMark is what marks a step done at night: its pass's digest, or for a pass without one tonight's date, so a run
// that continues after a pause doesn't do it twice in one night. "" never skips (on merge, an admin's run).
func stepMark(s dreamStep, dc *dreamCtx, run dreamRun) string {
	switch {
	case run.Trigger != "nightly" || s.onMerge:
		return ""
	case s.p.Digest != nil:
		return s.p.Digest(dc)
	case run.Night != "":
		return "night:" + run.Night
	}
	return ""
}

// dreamWorkTarget names one step of a run in the recovery records: "<repo>#<switch>", or "<repo>#<switch>:merge" for
// its on-merge part ("*" is the switches across repositories).
func dreamWorkTarget(repo string, s dreamStep) string {
	t := repo + "#" + s.p.Key
	if s.onMerge {
		t += ":merge"
	}
	return t
}

// dreamWorkTitle is how the Problems page names a dreaming step's work.
func dreamWorkTitle(target string) string {
	repo, step, _ := strings.Cut(target, "#")
	if repo == acrossRepos {
		repo = "every repository"
	}
	if step == "merge" {
		return "Dreaming after a merge into " + repo + ": the model parts"
	}
	key, merge := strings.CutSuffix(step, ":merge")
	name := key
	if p := dreamPasses[key]; p != nil {
		name = p.Name
	}
	if merge {
		return "Dreaming after a merge: " + name + " for " + repo
	}
	return "Dreaming: " + name + " for " + repo
}

// retryDream runs again what the recovery policy says is due: one step that failed ("<repo>#<switch>[:merge]"), or a
// repository's on-merge model parts that waited for a pause ("<repo>#merge").
func retryDream(target string) {
	repo, step, _ := strings.Cut(target, "#")
	o, n, _ := strings.Cut(repo, "/")
	if repo == acrossRepos {
		o, n = "", ""
	}
	// an admin may have turned dreaming or the step's switch off since it failed: the retry mustn't spend money on,
	// or change learnings with, a pass that is off (runDreamMergeParts reads the switches itself)
	cfg := getSettings().Dream
	if step == "merge" {
		if !cfg.Enabled {
			workDone("job", "dream "+target)
			return
		}
		go runDreamMergeParts(o, n, "after a pause", true)
		return
	}
	key, merge := strings.CutSuffix(step, ":merge")
	p := dreamPasses[key]
	if sw := cfg.Switch(key); p == nil || !cfg.Enabled || !sw.On || (merge && !sw.OnMerge) {
		workDone("job", "dream "+target)
		return
	}
	run := dreamRun{Trigger: "nightly", By: "retry after a failure"}
	if merge {
		run = dreamRun{Trigger: "merge", By: "retry after a failure", Merged: repo}
	}
	go runDreamPasses(o, n, []dreamStep{{p: p, onMerge: merge}}, run)
}

func init() { eventRetries["dream"] = retryDream }

// ---- on merge ----

// dreamMerges coalesces on-merge runs: a run waits dreamMergeSettle before it reads the main branch, so a burst of
// merges (quick pushes, a merge's closed and push webhooks) is one run; while one runs for a repository, later merges
// set its pending flag (the last reason wins) and run once after it. The waiting set is also in dream_state, so a
// restart picks it up.
var dreamMerges = struct {
	sync.Mutex
	running map[string]bool
	pending map[string]string
}{running: map[string]bool{}, pending: map[string]string{}}

// dreamMergeSettle is how long an on-merge run waits for more merges before it starts (a variable for tests).
var dreamMergeSettle = 3 * time.Second

// dreamOnMerge runs the instant parts of the switches after something landed on the repository's main branch
// (graph_merge.go, once the code graph and link matching are done). A variable so tests see the calls.
var dreamOnMerge = dreamOnMergeReal

func dreamOnMergeReal(owner, name, why string) {
	if !getSettings().Dream.Enabled {
		return
	}
	key := repoKey(owner, name)
	dreamMerges.Lock()
	defer dreamMerges.Unlock()
	if dreamMerges.running[key] {
		dreamMerges.pending[key] = why
		return
	}
	dreamMerges.running[key] = true
	updateDreamState(func(s *dreamState) { s.Merges[key] = why })
	go func() {
		time.Sleep(dreamMergeSettle) // merges that arrive meanwhile are in this run: it reads main's head after the wait
		dreamMerges.Lock()
		if w, ok := dreamMerges.pending[key]; ok {
			why = w
			delete(dreamMerges.pending, key)
		}
		dreamMerges.Unlock()
		for {
			// the main branch head this run reads: one already dreamed on merge is skipped. Read from the remote
			// (ls-remote), not a checkout: the run checks main out itself, and a second fetch under the repository's
			// lock would hold up its reviews once more per merge
			head := ""
			if h, err := remoteHead(owner, name, configuredMainBranch(owner, name)); err == nil {
				head = h
			}
			if head != "" && loadDreamState().MergeHeads[key] == head {
				log.Printf("dream %s/%s on merge (%s): main at %s was dreamed already", owner, name, why, shortSHA(head))
			} else {
				dreamMergeRun(owner, name, why)
				if head != "" {
					updateDreamState(func(s *dreamState) { s.MergeHeads[key] = head })
				}
			}
			dreamMerges.Lock()
			w, again := dreamMerges.pending[key]
			delete(dreamMerges.pending, key)
			if !again {
				delete(dreamMerges.running, key)
				updateDreamState(func(s *dreamState) { delete(s.Merges, key) })
				dreamMerges.Unlock()
				return
			}
			dreamMerges.Unlock()
			why = w
		}
	}()
}

// resumeDreamMerges starts the on-merge runs a restart cut off (startLoops).
func resumeDreamMerges() {
	for repo, why := range loadDreamState().Merges {
		if o, n, ok := strings.Cut(repo, "/"); ok {
			dreamOnMerge(o, n, why)
		}
	}
}

// dreamMergeSteps is what runs on a merge: each switch that is on contributes its OnMerge part (when its "Also run on
// every merge" is on) and its model part (when the admin turned that on too).
func dreamMergeSteps(cfg DreamCfg) (self, linked, across []dreamStep) {
	for _, p := range dreamPassList() {
		sw := cfg.Switch(p.Key)
		if !sw.On {
			continue
		}
		var mine []dreamStep
		if p.OnMerge != nil && sw.OnMerge {
			mine = append(mine, dreamStep{p: p, onMerge: true})
			if p.Linked && p.PerRepo {
				linked = append(linked, dreamStep{p: p, onMerge: true})
			}
		}
		if p.Model && sw.ModelOnMerge {
			mine = append(mine, dreamStep{p: p})
		}
		if p.PerRepo {
			self = append(self, mine...)
		} else {
			across = append(across, mine...)
		}
	}
	return self, linked, across
}

// dreamMergeRun runs one repository's on-merge steps (a variable so tests can hold a run open).
var dreamMergeRun = runDreamMerge

func runDreamMerge(owner, name, why string) { runDreamMergeParts(owner, name, why, false) }

// runDreamMergeParts runs a merge's steps; modelOnly, only its model parts (they waited for a pause). Model parts the
// pause stopped are recorded as paused work ("<repo>#merge"): the recovery runner runs them when it ends.
func runDreamMergeParts(owner, name, why string, modelOnly bool) {
	c, listed := repoConfig(owner, name)
	if !listed { // removed since: a retried row ends here, not left "running" for restarts to count as crashes
		jobEnded("dream", repoKey(owner, name)+"#merge", nil)
		return
	}
	self, linked, across := dreamMergeSteps(getSettings().Dream)
	if modelOnly {
		keep := func(ss []dreamStep) []dreamStep {
			return slices.DeleteFunc(ss, func(s dreamStep) bool { return s.onMerge })
		}
		self, linked, across = keep(self), nil, keep(across)
	}
	run := dreamRun{Trigger: "merge", By: why, Merged: c.Repo}
	o, n, _ := strings.Cut(c.Repo, "/")
	var paused []errDreamPaused
	note := func(res dreamResult) {
		if res.paused != "" {
			paused = append(paused, res.pause)
		}
	}
	note(runDreamPasses(o, n, self, run))
	if len(linked) > 0 {
		for _, l := range linkedRepos(c.Repo) {
			lo, ln, _ := strings.Cut(l, "/")
			note(runDreamPasses(lo, ln, linked, run))
		}
	}
	note(runDreamPasses("", "", across, run))
	var err error
	if len(paused) > 0 {
		err = paused[0].work()
	}
	jobEnded("dream", repoKey(o, n)+"#merge", err)
}

// linkedRepos is every listed repository an active link joins to repo, either way (no cap: reviews read the
// strongest few, a merge checks them all).
func linkedRepos(repo string) []string {
	set := map[string]bool{}
	for _, e := range queryEdges(`WHERE status = 'active' AND (lower(from_repo) = $1 OR lower(to_repo) = $1)`, strings.ToLower(repo)) {
		other := e.To
		if strings.EqualFold(other, repo) {
			other = e.From
		}
		if o, n, ok := strings.Cut(other, "/"); ok && !strings.EqualFold(other, repo) {
			if c, listed := repoConfig(o, n); listed {
				set[c.Repo] = true
			}
		}
	}
	return sortedKeys(set)
}

// ---- views and routes ----

type dreamPassView struct {
	Key          string        `json:"key"`
	Name         string        `json:"name"`
	Desc         string        `json:"desc"`
	Model        bool          `json:"model"`
	PerRepo      bool          `json:"per_repo"`
	HasOnMerge   bool          `json:"has_on_merge"`
	On           bool          `json:"on"`
	OnMerge      bool          `json:"on_merge"`
	ModelOnMerge bool          `json:"model_on_merge"`
	Section      *DreamSection `json:"section,omitempty"`
}

func dreamPassViews(cfg DreamCfg, d *DreamLast) []dreamPassView {
	out := []dreamPassView{}
	for _, p := range dreamPassList() {
		sw := cfg.Switch(p.Key)
		v := dreamPassView{Key: p.Key, Name: p.Name, Desc: p.Desc, Model: p.Model, PerRepo: p.PerRepo, HasOnMerge: p.OnMerge != nil,
			On: sw.On, OnMerge: sw.OnMerge, ModelOnMerge: sw.ModelOnMerge}
		if d != nil {
			v.Section = d.Sections[p.Key]
		}
		out = append(out, v)
	}
	return out
}

var dreamAllRunning atomic.Bool // POST /api/dream/run is going

// dreamSettingsView is Settings → Dreaming.
func dreamSettingsView() map[string]any {
	c := getSettings().Dream
	st := loadDreamState()
	across := loadDreamLast(acrossRepos)
	return map[string]any{"enabled": c.Enabled, "hour": c.Hour, "minute": c.Minute, "zone": zoneName(c.TZ), "last_night": st.LastNight,
		"passes": dreamPassViews(c, across), "since_night": across.SinceNight, "repo_budget_usd": c.RepoBudget(), "night_budget_usd": c.NightBudget(),
		"retire_nights": c.RetireAfter(), "spent_tonight": spentTonight(), "carry": st.Carry, "running": dreamAllRunning.Load()}
}

// dreamView is a repository's dreaming on the Learnings page: each switch with its section, what ran on merges since
// the night, the tidy pass's report and pending proposal (Apply / Discard), and the edge flags.
func dreamView(o, n string) map[string]any {
	d := loadDreamLast(repoKey(o, n))
	return map[string]any{"passes": dreamPassViews(getSettings().Dream, d), "since_night": d.SinceNight, "night": d.Night,
		"last": readReport(o, n, "dream_last"), "pending": readReport(o, n, "dream_pending")}
}

// dreamStepsFor turns the keys an admin picked into steps; perRepo says whether the run has a repository.
func dreamStepsFor(keys []string, perRepo bool) ([]dreamStep, error) {
	var ps []*dreamPass
	for _, k := range keys {
		p := dreamPasses[k]
		switch {
		case p == nil:
			return nil, codeErr{400, fmt.Sprintf("no switch %q", k)}
		case perRepo && !p.PerRepo:
			return nil, codeErr{400, fmt.Sprintf("“%s” runs across every repository: POST /api/dream/run", p.Name)}
		}
		if !slices.Contains(ps, p) {
			ps = append(ps, p)
		}
	}
	slices.SortFunc(ps, func(a, b *dreamPass) int { return slices.Index(dreamOrder, a.Key) - slices.Index(dreamOrder, b.Key) })
	mine, across := dreamSplit(ps)
	return append(mine, across...), nil
}

func dreamSettingsRoutes(api registrar) {
	api("GET /api/dream/settings", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) { return dreamSettingsView(), nil }))

	// The switches, the money caps and the nights before prism retires its own learning. Absent fields are unchanged.
	api("PUT /api/dream/settings", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Passes map[string]struct {
				On           *bool `json:"on"`
				OnMerge      *bool `json:"on_merge"`
				ModelOnMerge *bool `json:"model_on_merge"`
			} `json:"passes"`
			RepoBudgetUSD  *float64 `json:"repo_budget_usd"`
			NightBudgetUSD *float64 `json:"night_budget_usd"`
			RetireNights   *int     `json:"retire_nights"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		for k, v := range in.Passes {
			p := dreamPasses[k]
			switch {
			case p == nil:
				return nil, codeErr{400, fmt.Sprintf("no switch %q", k)}
			case v.OnMerge != nil && *v.OnMerge && p.OnMerge == nil:
				return nil, codeErr{400, fmt.Sprintf("“%s” has no part that runs on merge", p.Name)}
			case v.ModelOnMerge != nil && *v.ModelOnMerge && !p.Model:
				return nil, codeErr{400, fmt.Sprintf("“%s” uses no model", p.Name)}
			}
		}
		money := func(v *float64, what string) error {
			if v != nil && (math.IsNaN(*v) || *v <= 0 || *v > 10000) {
				return codeErr{400, what + " must be more than $0 and at most $10,000"}
			}
			return nil
		}
		if err := cmp.Or(money(in.RepoBudgetUSD, "The budget per repository"), money(in.NightBudgetUSD, "The nightly budget")); err != nil {
			return nil, err
		}
		if in.RetireNights != nil && (*in.RetireNights < 1 || *in.RetireNights > 365) {
			return nil, codeErr{400, "nights before prism retires its own learning must be 1-365"}
		}
		if err := updateSettings(func(s *Settings) {
			d := &s.Dream
			for k, v := range in.Passes {
				sw := d.Switch(k)
				if v.On != nil {
					sw.On = *v.On
				}
				if v.OnMerge != nil {
					sw.OnMerge = *v.OnMerge
				}
				if v.ModelOnMerge != nil {
					sw.ModelOnMerge = *v.ModelOnMerge
				}
				if d.Passes == nil {
					d.Passes = map[string]DreamSwitch{}
				}
				d.Passes[k] = sw
			}
			if in.RepoBudgetUSD != nil {
				d.RepoBudgetUSD = *in.RepoBudgetUSD
			}
			if in.NightBudgetUSD != nil {
				d.NightBudgetUSD = *in.NightBudgetUSD
			}
			if in.RetireNights != nil {
				d.RetireNights = *in.RetireNights
			}
		}); err != nil {
			return nil, err
		}
		return dreamSettingsView(), nil
	}))

	// Run now across every repository: the picked switches for each repository, then those across repositories, in
	// the background (the reports fill in as each repository is done). One such run at a time.
	api("POST /api/dream/run", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Dry    bool     `json:"dry"`
			Passes []string `json:"passes"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if len(in.Passes) == 0 {
			return nil, codeErr{400, "name the switches to run"}
		}
		steps, err := dreamStepsFor(in.Passes, false)
		if err != nil {
			return nil, err
		}
		if !dreamAllRunning.CompareAndSwap(false, true) {
			return nil, codeErr{409, "dreaming is already running for every repository: wait for it to finish"}
		}
		noteAudit(r, strings.Join(in.Passes, ","), "dry", in.Dry)
		run := dreamRun{Trigger: "admin", Dry: in.Dry, By: requester(r)}
		go func() {
			defer dreamAllRunning.Store(false)
			var mine, across []dreamStep
			for _, s := range steps {
				if s.p.PerRepo {
					mine = append(mine, s)
				} else {
					across = append(across, s)
				}
			}
			if len(mine) > 0 {
				for _, repo := range dreamTargets() {
					o, n, _ := strings.Cut(repo, "/")
					runDreamPasses(o, n, mine, run)
				}
			}
			runDreamPasses("", "", across, run)
		}()
		return map[string]any{"started": true}, nil
	}))
}
