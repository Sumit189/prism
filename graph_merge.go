package main

// Re-indexing on merge. When something lands on a listed repository's main branch, prism updates its code graph
// (always: it reads only the files that changed, and needs no model) and then decides whether the model-written
// description (index.go) is stale enough to refresh, so model usage goes only where the repository really changed.
//
// What counts as a merge into the main branch, reusing how prism already hears about pull requests:
//   - the webhook's pull_request "closed" with merged true into the main branch (hooks.go), and its "push" to the main
//     branch when the webhook sends push events (a direct push, or the merge commit itself);
//   - without a live webhook, the code graph's safety check (the "graph-check" job, every 15 minutes by default,
//     paused by the rate-limit guard: graphCheckPass): graphCheck compares the main branch's head (git ls-remote: no
//     REST request) with the commit the graph describes, and updates it when they differ. With a live webhook the same check runs as the 6-hourly sweep,
//     for deliveries GitHub never redelivered.
//
// The description is refreshed when the build found new or removed modules (top folders, or the parts under src/,
// packages/, services/...), new or removed interfaces (routes, calls, gRPC, GraphQL, topics, published packages),
// more than 50 files or a fifth of the repository changed, or when it is over 30 days old and anything changed; and
// at most once in 12 hours automatically, never over the monthly budget, never before an admin's first index.
// graph_state.desc_note records why it refreshed or why not. An admin's "Index now" always does both. Per
// repository: "Keep the index up to date on merge" (RepoCfg.KeepIndex, on by default); the "graph-merge" job's switch
// on the Schedules page pauses it for all.

import (
	"fmt"

	"github.com/jackc/pgx/v5"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	descRefreshFiles = 50
	descRefreshShare = 5 // a fifth of the files
	descMaxAge       = 30 * 24 * time.Hour
	descMinGap       = 12 * time.Hour
)

// ----- running builds -----

// GraphRun is a build in progress, for the repository page.
type GraphRun struct {
	Started string `json:"started"`
	Step    string `json:"step"` // checkout | read | save
	Reason  string `json:"reason"`
}

type graphJob struct {
	opts  graphOpts
	after []func(*graphResult, error)
}

var graphRuns = struct {
	sync.Mutex
	m       map[string]*GraphRun
	pending map[string]*graphJob                   // asked for while one ran: runs once after it, merged
	waiting map[string][]func(*graphResult, error) // run after the build running now, with no build of their own
}{m: map[string]*GraphRun{}, pending: map[string]*graphJob{}, waiting: map[string][]func(*graphResult, error){}}

// whenGraphBuilt runs f once the build running now for key ends; false (and f is dropped) when none runs.
func whenGraphBuilt(key string, f func(*graphResult, error)) bool {
	graphRuns.Lock()
	defer graphRuns.Unlock()
	if graphRuns.m[key] == nil {
		return false
	}
	graphRuns.waiting[key] = append(graphRuns.waiting[key], f)
	return true
}

func noteGraph(key, step string) {
	graphRuns.Lock()
	if r := graphRuns.m[key]; r != nil {
		r.Step = step
	}
	graphRuns.Unlock()
}

func graphRunning(key string) *GraphRun {
	graphRuns.Lock()
	defer graphRuns.Unlock()
	if r := graphRuns.m[key]; r != nil {
		c := *r
		return &c
	}
	return nil
}

// startGraph builds in the background. Asked again while one runs, it runs once more after it (a merge that lands
// mid-build is not lost), with the requests merged. false when it was queued behind a running one.
func startGraph(owner, name string, o graphOpts, after ...func(*graphResult, error)) bool {
	key := repoKey(owner, name)
	graphRuns.Lock()
	if graphRuns.m[key] != nil {
		p := graphRuns.pending[key]
		if p == nil {
			p = &graphJob{opts: o}
			graphRuns.pending[key] = p
		} else {
			p.opts.Full = p.opts.Full || o.Full
			p.opts.Admin = p.opts.Admin || o.Admin
			if !strings.Contains(p.opts.Reason, o.Reason) {
				p.opts.Reason = clipRunes(p.opts.Reason+"; "+o.Reason, 200)
			}
		}
		p.after = append(p.after, after...)
		graphRuns.Unlock()
		return false
	}
	graphRuns.m[key] = &GraphRun{Started: time.Now().Format(time.RFC3339), Step: "checkout", Reason: o.Reason}
	graphRuns.Unlock()
	go func() {
		job := &graphJob{opts: o, after: after}
		for job != nil {
			var res *graphResult
			var err error
			if perr := noPanic("code graph "+key, func() error { res, err = buildGraph(owner, name, job.opts); return nil }); perr != nil {
				res, err = nil, fmt.Errorf("the code graph build stopped with an internal error")
			}
			if err != nil {
				log.Printf("code graph %s/%s: %v", owner, name, err)
			}
			for _, f := range job.after {
				f(res, err)
			}
			graphRuns.Lock()
			waiting := graphRuns.waiting[key]
			delete(graphRuns.waiting, key)
			job = graphRuns.pending[key]
			delete(graphRuns.pending, key)
			if job == nil {
				delete(graphRuns.m, key)
			} else {
				graphRuns.m[key] = &GraphRun{Started: time.Now().Format(time.RFC3339), Step: "checkout", Reason: job.opts.Reason}
			}
			graphRuns.Unlock()
			for _, f := range waiting {
				f(res, err)
			}
		}
	}()
	return true
}

// ----- on merge -----

// keepsIndex: prism keeps this repository's graph and index up to date on merge.
func keepsIndex(owner, name string) bool {
	c, ok := repoConfig(owner, name)
	return ok && c.KeepIndex && sched.on("graph-merge")
}

// graphOnMerge is called when something landed on the repository's main branch: the graph is updated, and the
// description refreshed when the change is significant. A variable so tests see the calls without building.
var graphOnMerge = graphOnMergeReal

func graphOnMergeReal(owner, name, why string) {
	advisoryOnMerge(owner, name, why) // the main branch's dependencies against known advisories (advisory_main.go)
	if !keepsIndex(owner, name) {
		workDone("job", "graph-merge "+owner+"/"+name) // a retry of a repository no longer kept up to date: nothing to retry
		dreamOnMerge(owner, name, why)                 // dreaming's instant parts (dream_passes.go), on the graph as it is
		return
	}
	c, _ := repoConfig(owner, name)
	o, n, _ := strings.Cut(c.Repo, "/")
	h := sched.begin("graph-merge", why+" in "+c.Repo, c.Repo) // its run on the Schedules page
	startGraph(o, n, graphOpts{Reason: why}, func(res *graphResult, err error) {
		out := RunOut{Msg: c.Repo, Link: "#/repos/" + c.Repo}
		if err == nil && res != nil {
			refreshDescription(o, n, res)
			out.Msg = fmt.Sprintf("%s at %s: %s, %d %s changed", c.Repo, shortSHA(res.State.Head), orDash(res.State.Mode), res.Delta.Changed, plural(res.Delta.Changed, "file", "files"))
		}
		h.done(out, err)
		dreamOnMerge(o, n, why) // after the graph and its link matching: dreaming's instant parts (dream_passes.go)
	})
}

// graphSwept: when the safety check last checked each repository (its own sweep, as the watcher's).
var graphSwept = &sweeps{m: map[string]time.Time{}}

// graphCheckTargets are the repositories whose code graph is kept up to date on merge.
func graphCheckTargets() []RepoCfg {
	var out []RepoCfg
	if !sched.on("graph-merge") {
		return nil
	}
	for _, c := range getSettings().Repos {
		if c.KeepIndex && repoStopped(c) == "" { // not an archived or deleted one (hook_repo.go)
			out = append(out, c)
		}
	}
	return out
}

// graphCheckPass is the code graph's safety check (the "graph-check" job, every 15 minutes by default): each
// repository without a live webhook, and one with a live webhook every 6 hours (GitHub doesn't redeliver), is
// checked against its main branch's head (git ls-remote: no REST request).
func graphCheckPass() (RunOut, error) {
	if !sched.on("graph-merge") {
		return RunOut{}, skipped("the code graph on merge is paused (Schedules)")
	}
	now, n := pollClock(), 0
	for _, c := range graphCheckTargets() {
		o, nm := c.repoOwner(), c.repoName()
		key := repoKey(o, nm)
		if !graphSwept.due(key, webhookLive(o, nm), now) {
			continue
		}
		graphCheck(o, nm)
		graphSwept.mark(key, now)
		n++
	}
	return RunOut{Msg: fmt.Sprintf("Checked %d %s", n, plural(n, "repository", "repositories"))}, nil
}

// remoteHead is the commit the main branch's tip is at on GitHub (git ls-remote through the clone: no REST
// request). A variable so tests don't reach GitHub.
var remoteHead = func(owner, name, branch string) (string, error) {
	repo := clonePath(owner, name)
	ref := "HEAD"
	if branch != "" {
		ref = "refs/heads/" + branch
	}
	out, err := git(repo, "ls-remote", "origin", ref)
	if err != nil {
		return "", err
	}
	sha, _, _ := strings.Cut(strings.TrimSpace(out), "\t")
	return sha, nil
}

// graphCheck is the safety check of one repository (graphCheckPass): when the main branch moved past the graph (a merge whose
// webhook never came), or there is no graph yet, update it.
var graphCheck = graphCheckReal

func graphCheckReal(owner, name string) {
	if !keepsIndex(owner, name) || graphRunning(repoKey(owner, name)) != nil {
		return
	}
	if c, _ := repoConfig(owner, name); failedLately("job", "graph-merge "+c.Repo) {
		return // failed lately (too large, no access, a file it can't store): the recovery policy says when to try again
	}
	st := loadGraphState(repoKey(owner, name))
	if st != nil && st.BuiltAt != nil {
		head, err := remoteHead(owner, name, configuredMainBranch(owner, name))
		if err != nil || head == "" || head == st.Head {
			return // can't tell (no clone yet is "no graph yet" below), or up to date
		}
		graphOnMerge(owner, name, "main branch moved (watcher's check)")
		return
	}
	graphOnMerge(owner, name, "first build")
}

// descDecision says whether a build's change makes the model-written description stale, and why (or why not).
func descDecision(d GraphDelta, ix *RepoIndex, lastAuto *time.Time, now time.Time) (bool, string) {
	if ix == nil {
		return false, "Not refreshed: the repository has no description yet; an admin's first Index now writes it."
	}
	if d.Changed == 0 {
		return false, "Not refreshed: nothing changed."
	}
	var why []string
	list := func(xs []string) string {
		s := strings.Join(xs[:min(3, len(xs))], ", ")
		if len(xs) > 3 {
			s += fmt.Sprintf(" and %d more", len(xs)-3)
		}
		return s
	}
	if !d.First {
		if len(d.ModulesAdded) > 0 {
			why = append(why, "new modules: "+list(d.ModulesAdded))
		}
		if len(d.ModulesRemoved) > 0 {
			why = append(why, "removed modules: "+list(d.ModulesRemoved))
		}
		if len(d.IfacesAdded) > 0 {
			why = append(why, "new interfaces: "+list(d.IfacesAdded))
		}
		if len(d.IfacesRemoved) > 0 {
			why = append(why, "removed interfaces: "+list(d.IfacesRemoved))
		}
	}
	if d.Changed > descRefreshFiles || d.Total > 0 && d.Changed*descRefreshShare > d.Total {
		why = append(why, fmt.Sprintf("%d of %d files changed", d.Changed, d.Total))
	}
	if t, err := time.Parse(time.RFC3339, ix.IndexedAt); err == nil && now.Sub(t) > descMaxAge {
		why = append(why, fmt.Sprintf("the description is %d days old", int(now.Sub(t).Hours()/24)))
	}
	if len(why) == 0 {
		return false, fmt.Sprintf("Not refreshed: %d of %d files changed, with no new or removed modules or interfaces.", d.Changed, d.Total)
	}
	reason := strings.Join(why, "; ")
	if lastAuto != nil && now.Sub(*lastAuto) < descMinGap {
		return false, fmt.Sprintf("Not refreshed yet (%s): it was refreshed automatically %s ago; at most once in %d hours.", reason, now.Sub(*lastAuto).Round(time.Minute), int(descMinGap.Hours()))
	}
	if why := overBudget(); why != "" {
		return false, "Not refreshed (" + reason + "): " + why
	}
	return true, "Refreshed: " + reason + "."
}

// refreshDescription decides after a build on merge, records why, and refreshes the description when it is stale.
func refreshDescription(owner, name string, res *graphResult) {
	st := loadGraphState(repoKey(owner, name))
	var last *time.Time
	if st != nil {
		last = st.DescRefreshedAt
	}
	if res.State.Mode == "unchanged" {
		return
	}
	ok, why := descDecision(res.Delta, loadIndex(owner, name), last, time.Now())
	if !ok {
		descNote(owner, name, false, why)
		return
	}
	indexOnMerge(owner, name, strings.TrimSuffix(strings.TrimPrefix(why, "Refreshed: "), "."))
}

// descNote records why the description was or wasn't refreshed. desc_refreshed_at (the gap between automatic
// refreshes) is set only once the description was written.
func descNote(owner, name string, refreshed bool, s string) {
	key := repoKey(owner, name)
	q := `UPDATE graph_state SET desc_note = $2, desc_at = now() WHERE repo = $1`
	if refreshed {
		q = `UPDATE graph_state SET desc_note = $2, desc_at = now(), desc_refreshed_at = now() WHERE repo = $1`
	}
	if err := dbExec(q, key, clipRunes(s, 600)); err != nil {
		log.Printf("code graph %s: %v", key, err)
	}
	log.Printf("index %s/%s on merge: %s", owner, name, s)
}

// indexOnMerge refreshes the description for reason. Its end is recorded as the "index-merge" job's (recovery.go):
// a failure (a usage limit, a timeout) is retried by the recovery policy, after the reset for a limit, as dreaming
// is, instead of waiting for the next merge.
func indexOnMerge(owner, name, reason string) {
	descNote(owner, name, false, "Refreshing: "+reason+".")
	started := startIndexWith(owner, name, "prism (on merge)", false, func(err error) {
		jobEnded("index-merge", owner+"/"+name, err)
		if err != nil {
			descNote(owner, name, false, "Not refreshed ("+reason+"): the index failed: "+clipRunes(err.Error(), 300)+"; prism tries again by itself.")
			return
		}
		descNote(owner, name, true, "Refreshed: "+reason+".")
	})
	if !started {
		descNote(owner, name, false, "Not refreshed ("+reason+"): an index of this repository was already running.")
		jobEnded("index-merge", owner+"/"+name, skipped("an index of this repository was already running")) // a retry waits again
	}
}

// ----- the API -----

// graphView is a repository's code graph as the repository page and the map show it.
type graphView struct {
	State    *GraphState    `json:"state"`
	Running  *GraphRun      `json:"running,omitempty"`
	OnMerge  bool           `json:"on_merge"` // kept up to date on merge (the repository's setting and the global one)
	Exposed  []ifaceCount   `json:"exposed"`
	Consumed []ifaceCount   `json:"consumed"`
	Kinds    map[string]int `json:"kinds"`
}

type ifaceCount struct {
	Kind  string `json:"kind"`
	Key   string `json:"key"`
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Count int    `json:"count"`
}

var (
	exposedKinds  = []string{"http_route", "grpc_service", "graphql", "topic_pub", "package_pub"}
	consumedKinds = []string{"http_call", "grpc_call", "graphql_op", "topic_sub", "package_import"}
)

func topIfaces(key string, kinds []string, n int) []ifaceCount {
	out := []ifaceCount{}
	dbRows(`SELECT kind, key, min(path), min(line), count(*) FROM code_ifaces WHERE repo = $1 AND kind = ANY($2)
		GROUP BY kind, key ORDER BY array_position($2, kind), count(*) DESC, key LIMIT $3`, []any{key, kinds, n}, func(r pgx.Rows) error {
		var x ifaceCount
		if err := r.Scan(&x.Kind, &x.Key, &x.Path, &x.Line, &x.Count); err != nil {
			return err
		}
		out = append(out, x)
		return nil
	})
	return out
}

func graphViewOf(owner, name string) graphView {
	key := repoKey(owner, name)
	v := graphView{State: loadGraphState(key), Running: graphRunning(key), OnMerge: keepsIndex(owner, name), Kinds: map[string]int{}}
	v.Exposed, v.Consumed = topIfaces(key, exposedKinds, 40), topIfaces(key, consumedKinds, 40)
	dbRows(`SELECT kind, count(*) FROM code_ifaces WHERE repo = $1 GROUP BY kind`, []any{key}, func(r pgx.Rows) error {
		var k string
		var c int
		if err := r.Scan(&k, &c); err == nil {
			v.Kinds[k] = c
		}
		return nil
	})
	return v
}

func graphRoutes(api registrar) {
	listed := func(r *http.Request) (string, string, error) {
		if _, _, err := repoParams(r); err != nil {
			return "", "", err
		}
		c, ok := repoConfig(r.PathValue("owner"), r.PathValue("name"))
		if !ok {
			return "", "", codeErr{404, "that repository is not added"}
		}
		o, n, _ := strings.Cut(c.Repo, "/")
		return o, n, nil
	}
	api("GET /api/repos/{owner}/{name}/graph", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		return graphViewOf(o, n), nil
	})
	api("POST /api/repos/{owner}/{name}/graph/rebuild", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		startGraph(o, n, graphOpts{Full: true, Admin: true, Reason: "rebuilt by " + requester(r)})
		return graphViewOf(o, n), nil // started (or queued behind the one running); poll GET …/graph
	}))
	api("GET /api/repos/{owner}/{name}/graph/ifaces", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		return graphIfacePage(repoKey(o, n), r)
	})
	api("GET /api/repos/{owner}/{name}/graph/symbols", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		return graphSymbolPage(repoKey(o, n), r)
	})
	api("GET /api/repos/{owner}/{name}/graph/callers", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		return graphCallerPage(repoKey(o, n), r)
	})
	api("GET /api/graph/consumers", func(w http.ResponseWriter, r *http.Request) (any, error) {
		kind, key := r.URL.Query().Get("kind"), strings.TrimSpace(r.URL.Query().Get("key"))
		if key == "" {
			return nil, codeErr{400, "key is required, e.g. POST /v1/signup"}
		}
		return map[string]any{"matches": whoConsumes(kind, key, nil, 100)}, nil
	})
}
