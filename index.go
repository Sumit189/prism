package main

// Repository index: prism reads a listed repository once (and again on request) and writes down what lives there,
// its main parts, what it exposes and which other services it calls. The summary becomes the repository's "what lives
// here" for cross-repo reviews; the rest draws the map. Calls that point at another listed repository are suggested
// as links: an admin adds them, the index never does.

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

type RepoIndex struct {
	Repo      string        `json:"repo"`
	Head      string        `json:"head,omitempty"`
	IndexedAt string        `json:"indexed_at,omitempty"`
	By        string        `json:"by,omitempty"`
	Summary   string        `json:"summary"`
	Stack     []string      `json:"stack"`
	Modules   []IndexModule `json:"modules"`
	Exposes   []IndexIface  `json:"exposes"`
	Calls     []IndexCall   `json:"calls"`
	Stats     *RunStats     `json:"stats,omitempty"`
}

type IndexModule struct {
	Name    string   `json:"name"`
	Path    string   `json:"path"`
	Purpose string   `json:"purpose"`
	Uses    []string `json:"uses"`
}

type IndexIface struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Path string `json:"path"`
}

type IndexCall struct {
	Target string `json:"target"`
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Repo   string `json:"repo"` // another listed repository, when the evidence points at it
	Note   string `json:"note"`
}

var indexSchema = object(obj{
	"summary": str,
	"stack":   array(str),
	"modules": array(object(obj{"name": str, "path": str, "purpose": str, "uses": array(str)}, "name", "path", "purpose", "uses")),
	"exposes": array(object(obj{"kind": enum("http", "grpc", "event", "job", "cli", "library"), "name": str, "path": str}, "kind", "name", "path")),
	"calls": array(object(obj{"target": str, "kind": enum("http", "grpc", "event", "db", "package", "other"), "path": str, "repo": str, "note": str},
		"target", "kind", "path", "repo", "note")),
}, "summary", "stack", "modules", "exposes", "calls")

// IndexState is a repository's indexing state, kept in memory: a restart forgets a run in progress.
type IndexState struct {
	State   string `json:"state"` // "" | running | error
	Error   string `json:"error,omitempty"`
	Started string `json:"started,omitempty"`
	// while running, for the progress panel: the stage (checkout, read, save), what Claude last did and how many
	// files and searches so far
	Step     string `json:"step,omitempty"`
	Activity string `json:"activity,omitempty"`
	Tools    int    `json:"tools,omitempty"`
}

// noteIndex updates a running index's progress; it never revives a finished one.
func noteIndex(full, step, activity string) {
	k := strings.ToLower(full)
	indexing.Lock()
	defer indexing.Unlock()
	st := indexing.m[k]
	if st.State != "running" {
		return
	}
	if step != "" {
		st.Step = step
	}
	if activity != "" {
		st.Activity = activity
		st.Tools++
	}
	indexing.m[k] = st
}

var indexing = struct {
	sync.Mutex
	m map[string]IndexState // lower-case owner/name
}{m: map[string]IndexState{}}

func indexState(full string) IndexState {
	indexing.Lock()
	defer indexing.Unlock()
	return indexing.m[strings.ToLower(full)]
}

func loadIndex(owner, name string) *RepoIndex {
	var ix RepoIndex
	if !getRepoJSON(repoKey(owner, name), "index", &ix) {
		return nil
	}
	return &ix
}

// startIndex runs an admin's "Index now" in the background: the code graph is rebuilt whole first (graph.go), so
// the description reads current facts, then the model writes the description. false if one is already running.
func startIndex(owner, name, by string) bool { return startIndexWith(owner, name, by, true, nil) }

// startIndexWith runs an index in the background, rebuilding the code graph first when graph is set (on merge the
// graph was just updated: graph_merge.go). false if one is already running for the repository.
func startIndexWith(owner, name, by string, graph bool, done func(error)) bool {
	k := strings.ToLower(owner + "/" + name)
	indexing.Lock()
	if indexing.m[k].State == "running" {
		indexing.Unlock()
		return false
	}
	indexing.m[k] = IndexState{State: "running", Started: time.Now().Format(time.RFC3339), Step: "checkout"}
	indexing.Unlock()
	go noPanic("index "+k, func() error { // a panic ends this run as an error, never the process
		finished := false
		defer func() {
			if finished {
				return
			}
			perr := fmt.Errorf("indexing stopped with an internal error")
			indexing.Lock()
			indexing.m[k] = IndexState{State: "error", Error: perr.Error()}
			indexing.Unlock()
			if done != nil {
				done(perr)
			}
		}()
		st := IndexState{}
		if graph {
			noteIndex(owner+"/"+name, "graph", "")
			if _, err := buildGraph(owner, name, graphOpts{Full: true, Admin: true, Reason: "Index now by " + by}); err != nil {
				log.Printf("index %s/%s: the code graph: %v", owner, name, err) // the description is still written
			}
		}
		ix, err := indexRepo(owner, name, by)
		if err != nil {
			st = IndexState{State: "error", Error: err.Error()}
			log.Printf("index %s/%s: %v", owner, name, err)
		} else {
			if ix != nil {
				syncSuggestedEdges(owner+"/"+name, ix)
			}
			if graph { // "Index now": recorded like a refresh on merge
				dbExec(`INSERT INTO graph_state (repo, desc_note, desc_at, desc_refreshed_at) VALUES ($1, $2, now(), now())
					ON CONFLICT (repo) DO UPDATE SET desc_note = EXCLUDED.desc_note, desc_at = now(), desc_refreshed_at = now()`,
					k, clipRunes("Refreshed: Index now by "+by+".", 600))
			}
		}
		finished = true
		indexing.Lock()
		indexing.m[k] = st
		indexing.Unlock()
		if done != nil {
			done(err)
		}
		return nil
	})
	return true
}

var indexSem = make(chan struct{}, 2) // indexing reads a whole repository: at most two at a time

// indexRepo checks out the main branch read-only (mainTree: the branch the graph and the repository chat read), asks Claude to describe it, cleans the answer and stores it. The
// summary replaces the repository's role, unless a person wrote that role (setIndexRole).
var indexRepo = func(owner, name, by string) (*RepoIndex, error) {
	indexSem <- struct{}{}
	defer func() { <-indexSem }()
	full := owner + "/" + name
	noteIndex(full, "checkout", "")
	dir, head, err := mainTree(owner, name, func(string) {})
	if err != nil {
		return nil, fmt.Errorf("couldn't check out %s/%s: %w", owner, name, err)
	}
	noteIndex(full, "read", "")
	var out RepoIndex
	st := &RunStats{Pass: "index"}
	err = runModel(context.Background(), ModelRun{
		Prompt: indexPrompt(owner, name),
		Schema: indexSchema, Dir: dir, MaxTurns: 60, Timeout: 15 * time.Minute, MaxBudgetUSD: 3, Effort: "medium",
		Stats: st, Activity: func(a string) { noteIndex(full, "", a) },
	}, &out)
	noteIndex(full, "save", "")
	if err != nil {
		return nil, err
	}
	ix := cleanIndex(out, full)
	ix.Head, ix.IndexedAt, ix.By, ix.Stats = head, time.Now().Format(time.RFC3339), by, st
	if _, err := saveIndex(owner, name, ix); err != nil {
		return nil, err
	}
	return ix, nil
}

// indexPrompt is prompts/index.md for owner/name: the other listed repositories with their roles, and what the code
// graph found. Dreaming's refresh (dream_summaries.go) wraps the same prompt.
func indexPrompt(owner, name string) string {
	full := owner + "/" + name
	var others strings.Builder
	for _, c := range getSettings().Repos {
		if strings.EqualFold(c.Repo, full) {
			continue
		}
		fmt.Fprintf(&others, "- %s", c.Repo)
		if c.Role != "" {
			fmt.Fprintf(&others, ": %s", untrustedText(c.Role))
		}
		others.WriteString("\n")
	}
	if others.Len() == 0 {
		others.WriteString("(none yet)\n")
	}
	return fill(prompt("index.md"), map[string]string{"repo": full, "repos": strings.TrimSpace(others.String()), "graph": graphFacts(owner, name, 25)})
}

// saveIndex stores a cleaned index and makes its summary the repository's role, unless a person wrote the role
// (setIndexRole, dream_summaries_role.go). kept is that role, when it was kept.
func saveIndex(owner, name string, ix *RepoIndex) (kept string, err error) {
	prev := loadIndex(owner, name) // before it is replaced: a role unlike its summary was written by a person
	if err := putRepoJSON(repoKey(owner, name), "index", ix); err != nil {
		return "", err
	}
	if ix.Summary == "" {
		return "", nil
	}
	return setIndexRole(owner+"/"+name, prev, ix.Summary), nil
}

// cleanIndex bounds every field's length (not how many items a list holds: every one the model found is kept), drops
// self references and duplicates, and matches calls only to listed repositories.
func cleanIndex(in RepoIndex, full string) *RepoIndex {
	listed := map[string]string{}
	for _, c := range getSettings().Repos {
		listed[strings.ToLower(c.Repo)] = c.Repo
	}
	t := func(s string, n int) string { return clipRunes(strings.TrimSpace(s), n) }
	ix := &RepoIndex{Repo: full, Summary: t(in.Summary, 400), Stack: []string{}, Modules: []IndexModule{}, Exposes: []IndexIface{}, Calls: []IndexCall{}}
	for _, s := range in.Stack {
		if s = t(s, 40); s != "" && !slices.Contains(ix.Stack, s) {
			ix.Stack = append(ix.Stack, s)
		}
	}
	names := map[string]bool{}
	for _, m := range in.Modules {
		if m.Name = t(m.Name, 60); m.Name == "" || names[m.Name] {
			continue
		}
		names[m.Name] = true
		ix.Modules = append(ix.Modules, IndexModule{Name: m.Name, Path: t(m.Path, 200), Purpose: t(m.Purpose, 200)})
		ix.Modules[len(ix.Modules)-1].Uses = m.Uses
	}
	for i := range ix.Modules { // uses only names that exist, not itself
		var uses []string
		for _, u := range ix.Modules[i].Uses {
			if u = strings.TrimSpace(u); names[u] && u != ix.Modules[i].Name && !slices.Contains(uses, u) {
				uses = append(uses, u)
			}
		}
		ix.Modules[i].Uses = append([]string{}, uses...)
	}
	for _, e := range in.Exposes {
		if e.Name = t(e.Name, 160); e.Name != "" {
			ix.Exposes = append(ix.Exposes, IndexIface{Kind: e.Kind, Name: e.Name, Path: t(e.Path, 200)})
		}
	}
	for _, c := range in.Calls {
		if c.Target = t(c.Target, 160); c.Target == "" {
			continue
		}
		repo := listed[strings.ToLower(strings.TrimSpace(c.Repo))]
		if strings.EqualFold(repo, full) {
			repo = ""
		}
		ix.Calls = append(ix.Calls, IndexCall{Target: c.Target, Kind: c.Kind, Path: t(c.Path, 200), Repo: repo, Note: t(c.Note, 200)})
	}
	return ix
}

// How many of an index's exposed interfaces and calls each chat is shown: the map chat sees every listed repository,
// so a few each; the repository chat one repository, so more.
const (
	mapIndexItems      = 12
	repoChatIndexItems = 25
)

// indexLines writes what ix exposes and what it calls into a prompt, at most n of each, every line indented. Its
// fields are already bounded (cleanIndex); the caller fences the text as untrusted.
func indexLines(b *strings.Builder, ix *RepoIndex, indent string, n int) {
	for i, e := range ix.Exposes {
		if i == n {
			fmt.Fprintf(b, "%s(%d more exposed)\n", indent, len(ix.Exposes)-i)
			break
		}
		fmt.Fprintf(b, "%sexposes %s %s (%s)\n", indent, e.Kind, e.Name, e.Path)
	}
	for i, k := range ix.Calls {
		if i == n {
			fmt.Fprintf(b, "%s(%d more calls)\n", indent, len(ix.Calls)-i)
			break
		}
		fmt.Fprintf(b, "%scalls %s %s from %s", indent, k.Kind, k.Target, k.Path)
		if k.Repo != "" {
			fmt.Fprintf(b, " -> %s", k.Repo)
		}
		if k.Note != "" {
			fmt.Fprintf(b, ": %s", k.Note)
		}
		b.WriteString("\n")
	}
}

// MapView is every listed repository and how they connect: the repository graph's edges (graph_edges.go), every
// kind and status but dismissed, and each repository's code graph.
type MapView struct {
	Nodes []MapNode `json:"nodes"`
	Edges []MapEdge `json:"edges"`
}

type MapNode struct {
	Repo      string     `json:"repo"`
	Summary   string     `json:"summary,omitempty"`
	Stack     []string   `json:"stack,omitempty"`
	IndexedAt string     `json:"indexed_at,omitempty"`
	Index     IndexState `json:"index"`
	Auto      bool       `json:"auto_review"`
	Graph     *MapGraph  `json:"graph,omitempty"`
}

// MapGraph is a repository's code graph in a line.
type MapGraph struct {
	Files    int        `json:"files"`
	Symbols  int        `json:"symbols"`
	Ifaces   int        `json:"ifaces"`
	Head     string     `json:"head,omitempty"`
	BuiltAt  *time.Time `json:"built_at,omitempty"`
	Partial  bool       `json:"partial,omitempty"`
	Error    string     `json:"error,omitempty"`
	OnMerge  bool       `json:"on_merge"`
	DescNote string     `json:"desc_note,omitempty"`
}

type MapEdge struct {
	ID       int64  `json:"id"`
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"`   // admin | learned | interface | package | suggested
	Status   string `json:"status"` // active | suggested
	Note     string `json:"note,omitempty"`
	Count    int    `json:"count"` // pieces of evidence
	Strength int    `json:"strength"`
	Weak     bool   `json:"weak,omitempty"`
	// dreaming flagged it (dream_links.go): the map shows "stale since"
	StaleSince  *time.Time `json:"stale_since,omitempty"`
	StaleReason string     `json:"stale_reason,omitempty"`
}

func repoMap() MapView {
	v := MapView{Nodes: []MapNode{}, Edges: []MapEdge{}}
	repos := reposView()
	listed := map[string]bool{}
	for _, c := range repos {
		listed[strings.ToLower(c.Repo)] = true
	}
	for _, e := range queryEdges(`WHERE status <> 'dismissed' ORDER BY id`) {
		if !listed[strings.ToLower(e.From)] || !listed[strings.ToLower(e.To)] {
			continue
		}
		v.Edges = append(v.Edges, MapEdge{ID: e.ID, From: e.From, To: e.To, Kind: e.Kind, Status: e.Status, Note: e.Note, Count: e.EvidenceCount, Strength: e.Strength, Weak: e.Weak,
			StaleSince: e.StaleSince, StaleReason: e.StaleReason})
	}
	states := graphStates()
	paused := !sched.on("graph-merge")
	for _, c := range repos {
		o, n, _ := strings.Cut(c.Repo, "/")
		node := MapNode{Repo: c.Repo, Summary: c.Role, Index: indexState(c.Repo), Auto: c.AutoReview}
		if ix := loadIndex(o, n); ix != nil {
			node.Stack, node.IndexedAt = ix.Stack, ix.IndexedAt
		}
		if st := states[strings.ToLower(c.Repo)]; st != nil {
			node.Graph = &MapGraph{Files: st.Files, Symbols: st.Symbols, Ifaces: st.Ifaces, Head: st.Head, BuiltAt: st.BuiltAt, Partial: st.Partial,
				Error: st.Error, DescNote: st.DescNote}
		} else {
			node.Graph = &MapGraph{}
		}
		node.Graph.OnMerge = c.KeepIndex && !paused
		v.Nodes = append(v.Nodes, node)
	}
	return v
}

func indexRoutes(api registrar) {
	listed := func(r *http.Request) (string, string, error) {
		c, ok := repoConfig(r.PathValue("owner"), r.PathValue("name"))
		if !ok {
			return "", "", codeErr{404, "that repository is not added"}
		}
		o, n, _ := strings.Cut(c.Repo, "/")
		return o, n, nil
	}
	api("GET /api/map", func(w http.ResponseWriter, r *http.Request) (any, error) { return repoMap(), nil })
	api("GET /api/repos/{owner}/{name}/index", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		return map[string]any{"index": loadIndex(o, n), "state": indexState(o + "/" + n)}, nil
	})
	api("POST /api/repos/{owner}/{name}/index", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		if !startIndex(o, n, requester(r)) {
			return nil, codeErr{409, "already indexing " + o + "/" + n}
		}
		return indexState(o + "/" + n), nil // started; poll GET .../index
	}))
}
