package main

// The code graph: a lightweight, deterministic map of every listed repository's code, built without a model. For
// each file of the main branch it keeps the symbols defined (functions, methods, classes, types), the references
// made (calls and uses by name, imports resolved to files of the repository) and the interfaces exposed or
// consumed (HTTP routes and calls, gRPC, GraphQL, topics, tables, config keys, packages: graph_iface.go). Reviews
// read it to say who depends on a change (graph_query.go), repositories are linked by the interfaces their code
// shares (graph_edges.go), and the map and the chats query it.
//
// How it reads code: Go with go/parser (exact); every other language with lexical patterns over code whose comments
// and strings are blanked (graph_lex.go, graph_extract.go). Tree-sitter would be more precise, but it needs cgo or
// grammars compiled to WASM run under a WASM runtime, a few megabytes per language with no pure-Go distribution
// that is both maintained and pinned; prism ships as one static binary, so the patterns it is. What that costs:
// calls are matched to definitions by name (two functions called `run` share their callers), a method defined
// inside an unusual construct can be missed, and routes built at run time from variables can't be read. Interface
// keys are normalized (graph_iface.go) so a client and a server written in different languages meet.
//
// Building: the first build reads every file of the main branch (mainTree: the configured main branch, else the
// default branch), in the checkout cache, with the token-only git auth of every clone. Later builds read only the
// files `git diff --name-status` says changed between the commit the graph describes and the new head (a rename
// is a delete and an add; a deleted file's rows go), and re-resolve imports when files came or went. Limits keep it
// bounded: vendored and generated directories, minified, binary and files over 1 MB are skipped, as are files
// .gitignore names; at most PRISM_GRAPH_MAX_FILES files (20,000) and 256 MB are read, and a graph cut short says
// so (graph_state.partial). graphOnMerge (graph_merge.go) keeps it current.

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// graphVersion changes when the extractors change what they find: a graph built by another version is rebuilt whole.
const graphVersion = 1

const (
	defaultGraphMaxFiles = 20000
	graphMaxFileBytes    = 1 << 20
	graphMaxTotalBytes   = 256 << 20
)

func graphMaxFiles() int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("PRISM_GRAPH_MAX_FILES"))); err == nil && v > 0 {
		return v
	}
	return defaultGraphMaxFiles
}

// GraphState is a repository's graph_state row.
type GraphState struct {
	Repo            string     `json:"repo"`
	Head            string     `json:"head"`
	Branch          string     `json:"branch"`
	Version         int        `json:"-"`
	BuiltAt         *time.Time `json:"built_at"`
	Files           int        `json:"files"`
	Symbols         int        `json:"symbols"`
	Refs            int        `json:"refs"`
	Ifaces          int        `json:"ifaces"`
	DurationMS      int        `json:"duration_ms"`
	Mode            string     `json:"mode"` // full | incremental | unchanged
	Changed         int        `json:"changed"`
	Partial         bool       `json:"partial"`
	PartialNote     string     `json:"partial_note,omitempty"`
	Reason          string     `json:"reason,omitempty"`
	Error           string     `json:"error,omitempty"`
	ErrorAt         *time.Time `json:"error_at,omitempty"`
	DescNote        string     `json:"desc_note,omitempty"`
	DescAt          *time.Time `json:"desc_at,omitempty"`
	DescRefreshedAt *time.Time `json:"desc_refreshed_at,omitempty"`
}

const graphStateCols = `repo, head, branch, version, built_at, files, symbols, refs, ifaces, duration_ms, mode, changed, partial,
	partial_note, reason, error, error_at, desc_note, desc_at, desc_refreshed_at`

func scanGraphState(r pgx.Row) (*GraphState, error) {
	var s GraphState
	err := r.Scan(&s.Repo, &s.Head, &s.Branch, &s.Version, &s.BuiltAt, &s.Files, &s.Symbols, &s.Refs, &s.Ifaces, &s.DurationMS,
		&s.Mode, &s.Changed, &s.Partial, &s.PartialNote, &s.Reason, &s.Error, &s.ErrorAt, &s.DescNote, &s.DescAt, &s.DescRefreshedAt)
	return &s, err
}

// loadGraphState is the repository's row, nil when it has no graph yet (or the database can't say: logged).
func loadGraphState(repo string) *GraphState {
	s, err := graphStateOf(repo)
	if err != nil {
		log.Printf("graph state of %s: %v", repo, err)
	}
	return s
}

// graphStateOf is the repository's row, nil with no error when it has no graph yet; a database error is returned,
// for a review, which must not take "the database dropped" for "no graph" (it fails and is retried instead).
func graphStateOf(repo string) (*GraphState, error) {
	dbQueries.Add(1)
	ctx, cancel := dbCtx()
	defer cancel()
	s, err := scanGraphState(pool().QueryRow(ctx, `SELECT `+graphStateCols+` FROM graph_state WHERE repo = $1`, strings.ToLower(repo)))
	if err != nil {
		if noRows(err) {
			err = nil
		}
		return nil, err
	}
	return s, nil
}

// graphStates is every repository's row, by key.
func graphStates() map[string]*GraphState {
	out := map[string]*GraphState{}
	dbRows(`SELECT `+graphStateCols+` FROM graph_state`, nil, func(r pgx.Rows) error {
		if s, err := scanGraphState(r); err == nil {
			out[s.Repo] = s
		}
		return nil
	})
	return out
}

func graphError(repo string, err error) {
	if e := dbExec(`INSERT INTO graph_state (repo, error, error_at) VALUES ($1, $2, now())
		ON CONFLICT (repo) DO UPDATE SET error = EXCLUDED.error, error_at = now()`, strings.ToLower(repo), clipRunes(err.Error(), 500)); e != nil {
		log.Printf("graph state of %s: %v", repo, e)
	}
}

// ----- which files -----

var graphSkipDirs = set("node_modules", "vendor", "third_party", "third-party", "bower_components", "jspm_packages", "dist",
	"build", "out", "target", "coverage", ".next", ".nuxt", ".svelte-kit", ".output", "__pycache__", ".venv", "venv",
	"site-packages", ".tox", ".mypy_cache", ".pytest_cache", "Pods", "Carthage", ".gradle", ".idea", ".vscode", ".git",
	".yarn", ".pnpm-store", "testdata", "generated", "__generated__", "gen", ".terraform", "obj")

// graphSkipPath says why a path isn't read ("" to read it).
func graphSkipPath(p string) string {
	parts := strings.Split(p, "/")
	for _, d := range parts[:len(parts)-1] {
		if graphSkipDirs[d] {
			return "vendored or generated: " + d + "/"
		}
	}
	base := parts[len(parts)-1]
	switch {
	case strings.Contains(base, ".min.") || strings.HasSuffix(base, ".bundle.js") || strings.HasSuffix(base, ".pb.go") ||
		strings.HasSuffix(base, "_pb2.py") || strings.HasSuffix(base, "_pb2_grpc.py") || strings.HasSuffix(base, ".pb.ts") ||
		strings.HasSuffix(base, ".generated.ts") || strings.HasSuffix(base, ".g.cs") || strings.HasSuffix(base, ".d.ts"):
		return "generated or minified"
	case langOf(p) == "":
		return "not a language the graph reads"
	}
	return ""
}

// graphSkipContent says why a file's content isn't read ("" to read it): binary, generated, minified.
func graphSkipContent(p string, b []byte) string {
	head := b[:min(len(b), 8000)]
	if bytes.IndexByte(head, 0) >= 0 {
		return "binary"
	}
	if l := langOf(p); l != "proto" && l != "manifest" {
		h := head[:min(len(head), 2000)]
		if bytes.Contains(h, []byte("DO NOT EDIT")) && bytes.Contains(h, []byte("generated")) || bytes.Contains(h, []byte("@generated")) || bytes.Contains(h, []byte("<auto-generated")) {
			return "generated"
		}
	}
	if len(b) > 50<<10 {
		longest, lines := 0, bytes.Count(b, []byte("\n"))+1
		for _, l := range bytes.Split(b, []byte("\n")) {
			longest = max(longest, len(l))
		}
		if longest > 2000 && len(b)/lines > 300 {
			return "minified"
		}
	}
	return ""
}

// validText is s with any bytes that aren't UTF-8 replaced: text read from source files goes into Postgres text.
func validText(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

type treeFile struct {
	path string
	sha  string
}

// listTree is every regular file of the checkout at HEAD, with its blob, that the graph may read.
func listTree(dir string) ([]treeFile, error) {
	out, err := git(dir, "ls-tree", "-r", "-z", "--full-tree", "HEAD")
	if err != nil {
		return nil, err
	}
	ignored := map[string]bool{}
	if ig, err := git(dir, "ls-files", "-z", "-c", "-i", "--exclude-standard"); err == nil {
		for _, p := range strings.Split(ig, "\x00") {
			ignored[p] = true
		}
	}
	var fs []treeFile
	for _, rec := range strings.Split(out, "\x00") {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		f := strings.Fields(meta) // mode type sha
		// a path that isn't UTF-8 can't be stored in Postgres text: left out, or it fails the whole build each time
		if len(f) != 3 || f[1] != "blob" || (f[0] != "100644" && f[0] != "100755") || ignored[p] || !utf8.ValidString(p) || graphSkipPath(p) != "" {
			continue
		}
		fs = append(fs, treeFile{p, f[2]})
	}
	slices.SortFunc(fs, func(a, b treeFile) int { return strings.Compare(a.path, b.path) })
	return fs, nil
}

// ----- building -----

type graphOpts struct {
	Full   bool   // read every file, not only what changed
	Reason string // why it runs, recorded: "first build", "merge of #12", "push to main", "rebuilt by ann@x.com"
	Admin  bool   // an admin asked: the 300 MB checkout cap doesn't apply (the free-space floor does)
}

// GraphDelta is what a build changed, for deciding whether the model-written description is stale (graph_merge.go).
type GraphDelta struct {
	First          bool     `json:"first,omitempty"` // there was no graph before
	Changed        int      `json:"changed"`         // files read again or removed
	Total          int      `json:"total"`
	ModulesAdded   []string `json:"modules_added,omitempty"`
	ModulesRemoved []string `json:"modules_removed,omitempty"`
	IfacesAdded    []string `json:"ifaces_added,omitempty"`
	IfacesRemoved  []string `json:"ifaces_removed,omitempty"`
}

type graphResult struct {
	State GraphState
	Delta GraphDelta
}

// graphTree checks a repository's main branch out read-only; a variable so tests build from fixtures and never
// reach git's network.
var graphTree = mainTree

var graphSem = make(chan struct{}, 2) // builds read whole repositories: two at a time

var graphLocks sync.Map // repo key -> *sync.Mutex: one build per repository at a time

// buildGraph brings the repository's graph to its main branch's head.
func buildGraph(owner, name string, o graphOpts) (*graphResult, error) {
	full := owner + "/" + name
	key := repoKey(owner, name)
	m, _ := graphLocks.LoadOrStore(key, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	defer m.(*sync.Mutex).Unlock()
	graphSem <- struct{}{}
	defer func() { <-graphSem }()
	t0 := time.Now()
	noteGraph(key, "checkout")
	if !o.Admin {
		if why := checkoutRefusal(owner, name); why != "" {
			err := fmt.Errorf("not graphed automatically: %s (an admin can rebuild it from the repository's page)", why)
			graphError(key, err)
			return nil, err
		}
	} else if why := lowDisk(0); why != "" {
		err := fmt.Errorf("not checked out: %s", why)
		graphError(key, err)
		return nil, err
	}
	dir, head, err := graphTree(owner, name, func(string) {})
	if err != nil {
		err = fmt.Errorf("couldn't check out %s: %w", full, err)
		graphError(key, err)
		return nil, err
	}
	branch := configuredMainBranch(owner, name)
	if branch == "" {
		branch = cachedDefaultBranch(owner, name)
	}
	prev := loadGraphState(key)
	if prev != nil && !o.Full && prev.Head == head && prev.Version == graphVersion && prev.BuiltAt != nil {
		st := *prev
		st.Mode, st.Changed = "unchanged", 0
		if prev.Error != "" {
			dbExec(`UPDATE graph_state SET error = '', error_at = NULL WHERE repo = $1`, key)
			st.Error = ""
		}
		return &graphResult{State: st, Delta: GraphDelta{Total: prev.Files}}, nil
	}
	noteGraph(key, "read")
	files, err := listTree(dir)
	if err != nil {
		graphError(key, err)
		return nil, err
	}
	byPath := map[string]treeFile{}
	for _, f := range files {
		byPath[f.path] = f
	}
	// what to read: everything, or what changed since the commit the graph describes
	incremental := prev != nil && !o.Full && prev.Head != "" && prev.Version == graphVersion && prev.BuiltAt != nil
	var changed map[string]bool // paths whose rows go (changed, renamed away, deleted)
	if incremental {
		changed, err = changedPaths(dir, prev.Head, head)
		if err != nil {
			log.Printf("code graph %s: %v; reading every file", full, err)
			incremental = false
		} else if len(changed) > max(500, len(files)/2) {
			incremental = false // most of it changed: one full read is simpler
		}
	}
	before := graphSnapshot(key)
	var toRead []treeFile
	if incremental {
		for p := range changed {
			if f, ok := byPath[p]; ok {
				toRead = append(toRead, f)
			}
		}
		slices.SortFunc(toRead, func(a, b treeFile) int { return strings.Compare(a.path, b.path) })
	} else {
		toRead = files
	}
	// limits: at most graphMaxFiles files in the graph and graphMaxTotalBytes read
	partial, note := false, ""
	limit := graphMaxFiles()
	have := 0
	if incremental {
		have = len(before.paths)
		for p := range changed {
			if before.paths[p] {
				have--
			}
		}
	}
	if have+len(toRead) > limit {
		keep := max(0, limit-have)
		partial, note = true, fmt.Sprintf("read %d of %d files: the graph holds at most %d (PRISM_GRAPH_MAX_FILES)", have+keep, have+len(toRead), limit)
		toRead = toRead[:keep]
	}
	parsed, skippedBytes := readAndParse(dir, toRead)
	if skippedBytes {
		partial, note = true, strings.TrimPrefix(note+"; stopped at 256 MB of source", "; ")
	}
	if incremental && prev.Partial && !partial {
		partial, note = true, prev.PartialNote
	}
	noteGraph(key, "save")
	// the files the graph holds after this build, for resolving imports
	all := map[string]bool{}
	if incremental {
		for p := range before.paths {
			if !changed[p] {
				all[p] = true
			}
		}
	}
	for _, fg := range parsed {
		all[fg.Path] = true
	}
	ix := newFileIndex(all, goModules(key, parsed, changed, incremental))
	for _, fg := range parsed {
		ix.resolveImports(fg)
	}
	// re-resolve the imports of files not read again when files came or went
	var reresolve []refRow
	if incremental && fileSetChanged(before.paths, all) {
		reresolve = staleImports(key, ix, changed)
	}
	var drop []string
	if incremental {
		drop = sortedKeys(changed)
	}
	if err := writeGraph(key, parsed, incremental, drop, reresolve); err != nil {
		graphError(key, err)
		return nil, err
	}
	after := graphSnapshot(key)
	st := GraphState{Repo: key, Head: head, Branch: branch, Version: graphVersion, Mode: "full", Changed: len(parsed),
		Partial: partial, PartialNote: note, Reason: clipRunes(o.Reason, 200)}
	if incremental {
		st.Mode, st.Changed = "incremental", len(changed)
	}
	now := time.Now()
	st.BuiltAt = &now
	st.DurationMS = int(time.Since(t0) / time.Millisecond)
	if err := dbScan(`INSERT INTO graph_state (repo, head, branch, version, built_at, files, symbols, refs, ifaces, duration_ms, mode,
			changed, partial, partial_note, reason, error, error_at)
		SELECT $1, $2, $3, $4, $5, (SELECT count(*) FROM code_files WHERE repo = $1), (SELECT count(*) FROM code_symbols WHERE repo = $1),
			(SELECT count(*) FROM code_refs WHERE repo = $1), (SELECT count(*) FROM code_ifaces WHERE repo = $1), $6, $7, $8, $9, $10, $11, '', NULL
		ON CONFLICT (repo) DO UPDATE SET head = EXCLUDED.head, branch = EXCLUDED.branch, version = EXCLUDED.version,
			built_at = EXCLUDED.built_at, files = EXCLUDED.files, symbols = EXCLUDED.symbols, refs = EXCLUDED.refs,
			ifaces = EXCLUDED.ifaces, duration_ms = EXCLUDED.duration_ms, mode = EXCLUDED.mode, changed = EXCLUDED.changed,
			partial = EXCLUDED.partial, partial_note = EXCLUDED.partial_note, reason = EXCLUDED.reason, error = '', error_at = NULL
		RETURNING files, symbols, refs, ifaces`,
		[]any{key, head, branch, graphVersion, now, st.DurationMS, st.Mode, st.Changed, partial, note, st.Reason},
		&st.Files, &st.Symbols, &st.Refs, &st.Ifaces); err != nil {
		graphError(key, err)
		return nil, err
	}
	d := graphDelta(before, after)
	d.First = prev == nil || prev.BuiltAt == nil
	d.Changed, d.Total = st.Changed, st.Files
	if incremental { // what the description reads: files the graph holds or held, not a NOTES.md it never read
		read := map[string]bool{}
		for _, fg := range parsed {
			read[fg.Path] = true
		}
		d.Changed = 0
		for p := range changed {
			if before.paths[p] || read[p] {
				d.Changed++
			}
		}
	}
	log.Printf("code graph %s at %s: %s, %d files read (%d in the graph), %d symbols, %d interfaces in %s%s", full, shortSHA(head), st.Mode,
		len(parsed), st.Files, st.Symbols, st.Ifaces, time.Since(t0).Round(time.Millisecond), map[bool]string{true: " (partial: " + note + ")", false: ""}[partial])
	if err := matchEdgesFor(full); err != nil {
		log.Printf("code graph %s: matching interfaces: %v", full, err)
	}
	return &graphResult{State: st, Delta: d}, nil
}

// changedPaths are the paths whose rows change between two commits: added, modified and deleted files; a rename
// is its delete and its add (--no-renames: a blobless clone needn't fetch both sides to compare them). False when the old commit is gone (a force push, a pruned clone): then everything is read.
func changedPaths(dir, old, head string) (map[string]bool, error) {
	if _, err := git(dir, "cat-file", "-e", old+"^{commit}"); err != nil {
		return nil, fmt.Errorf("the last graphed commit %s is gone", shortSHA(old))
	}
	out, err := git(dir, "diff", "--name-status", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", old, head)
	if err != nil {
		return nil, err
	}
	ch := map[string]bool{}
	f := strings.Split(strings.TrimRight(out, "\x00"), "\x00")
	for i := 0; i < len(f); i++ {
		st := f[i]
		if st == "" {
			continue
		}
		if (st[0] == 'R' || st[0] == 'C') && i+2 < len(f) {
			if st[0] == 'R' {
				ch[f[i+1]] = true
			}
			ch[f[i+2]] = true
			i += 2
			continue
		}
		if i+1 < len(f) {
			ch[f[i+1]] = true
			i++
		}
	}
	for p := range ch { // listTree leaves these out: they have no rows
		if !utf8.ValidString(p) {
			delete(ch, p)
		}
	}
	return ch, nil
}

// readAndParse reads and extracts files side by side. true when the byte budget left files out.
func readAndParse(dir string, fs []treeFile) ([]*FileGraph, bool) {
	type res struct {
		fg  *FileGraph
		sha string
		n   int
	}
	out := make([]res, len(fs))
	var budget sync.Mutex
	used, over := int64(0), false
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < min(8, max(1, runtime.NumCPU())); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				f := fs[i]
				full := filepath.Join(dir, filepath.FromSlash(f.path))
				st, err := os.Lstat(full)
				if err != nil || !st.Mode().IsRegular() || st.Size() > graphMaxFileBytes {
					continue
				}
				budget.Lock()
				if used+st.Size() > graphMaxTotalBytes {
					over = true
					budget.Unlock()
					continue
				}
				used += st.Size()
				budget.Unlock()
				b, err := os.ReadFile(full)
				if err != nil || graphSkipContent(f.path, b) != "" {
					continue
				}
				func() { // an extractor's panic on an odd file skips that file, never the process
					defer func() {
						if p := recover(); p != nil {
							log.Printf("code graph: reading %s panicked: %v", f.path, p)
						}
					}()
					out[i] = res{extractFile(f.path, b), f.sha, len(b)}
				}()
			}
		}()
	}
	for i := range fs {
		next <- i
	}
	close(next)
	wg.Wait()
	var fgs []*FileGraph
	for _, r := range out {
		if r.fg != nil {
			r.fg.sha, r.fg.bytes = r.sha, r.n
			fgs = append(fgs, r.fg)
		}
	}
	return fgs, over
}

// graphSnap is what a repository's graph held, for the delta of a build.
type graphSnap struct {
	paths  map[string]bool
	ifaces map[string]bool // "kind key" of the interfaces that shape the map
}

// deltaKinds: the interfaces whose coming and going makes the description stale (not config, tables or dependencies).
var deltaKinds = []string{"http_route", "http_call", "grpc_service", "grpc_call", "graphql", "graphql_op", "topic_pub", "topic_sub", "package_pub"}

func graphSnapshot(key string) graphSnap {
	s := graphSnap{paths: map[string]bool{}, ifaces: map[string]bool{}}
	dbRows(`SELECT path FROM code_files WHERE repo = $1`, []any{key}, func(r pgx.Rows) error {
		var p string
		if r.Scan(&p) == nil {
			s.paths[p] = true
		}
		return nil
	})
	dbRows(`SELECT DISTINCT kind, key FROM code_ifaces WHERE repo = $1 AND kind = ANY($2)`, []any{key, deltaKinds}, func(r pgx.Rows) error {
		var k, v string
		if r.Scan(&k, &v) == nil {
			s.ifaces[k+" "+v] = true
		}
		return nil
	})
	return s
}

// moduleOf is the part of a repository a file belongs to: its top folder, or two levels under a folder that holds
// parts (src/, packages/, services/, internal/...). Files at the root belong to none.
func moduleOf(p string) string {
	parts := strings.Split(p, "/")
	if len(parts) < 2 {
		return ""
	}
	switch parts[0] {
	case "src", "lib", "pkg", "packages", "apps", "services", "internal", "cmd", "app", "modules", "libs", "components", "crates":
		if len(parts) >= 3 {
			return parts[0] + "/" + parts[1]
		}
	}
	return parts[0]
}

func graphDelta(before, after graphSnap) GraphDelta {
	mods := func(ps map[string]bool) map[string]bool {
		m := map[string]bool{}
		for p := range ps {
			if x := moduleOf(p); x != "" {
				m[x] = true
			}
		}
		return m
	}
	diff := func(a, b map[string]bool) []string { // in b, not in a
		var out []string
		for k := range b {
			if !a[k] {
				out = append(out, k)
			}
		}
		slices.Sort(out)
		return out
	}
	mb, ma := mods(before.paths), mods(after.paths)
	return GraphDelta{ModulesAdded: diff(mb, ma), ModulesRemoved: diff(ma, mb), IfacesAdded: diff(before.ifaces, after.ifaces), IfacesRemoved: diff(after.ifaces, before.ifaces)}
}

func fileSetChanged(before, after map[string]bool) bool {
	if len(before) != len(after) {
		return true
	}
	for p := range after {
		if !before[p] {
			return true
		}
	}
	return false
}

// ----- writing -----

type refRow struct {
	path, from, to, kind, spec string
	line                       int
	id                         int64 // the row's id (staleImports): its to_name is updated in place
}

// writeGraph replaces the rows of the files read (all of the repository's, on a full build) in one transaction.
func writeGraph(key string, parsed []*FileGraph, incremental bool, drop []string, reresolve []refRow) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	tx, err := pool().Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tables := []string{"code_files", "code_symbols", "code_refs", "code_ifaces"}
	if incremental {
		paths := append(slices.Clone(drop), func() []string {
			var ps []string
			for _, fg := range parsed {
				ps = append(ps, fg.Path)
			}
			return ps
		}()...)
		for _, t := range tables {
			if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE repo = $1 AND path = ANY($2)`, key, paths); err != nil {
				return err
			}
		}
		if len(reresolve) > 0 { // only the imports whose target changed, each updated in place
			ids, tos := make([]int64, len(reresolve)), make([]string, len(reresolve))
			for i, r := range reresolve {
				ids[i], tos[i] = r.id, clipRunes(validText(r.to), 300)
			}
			if _, err := tx.Exec(ctx, `UPDATE code_refs SET to_name = u.to_name FROM unnest($2::bigint[], $3::text[]) AS u(id, to_name)
				WHERE code_refs.repo = $1 AND code_refs.id = u.id`, key, ids, tos); err != nil {
				return err
			}
		}
	} else {
		for _, t := range tables {
			if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE repo = $1`, key); err != nil {
				return err
			}
		}
	}
	var files, syms, refs, ifaces [][]any
	now := time.Now()
	for _, fg := range parsed {
		files = append(files, []any{key, fg.Path, fg.Lang, fg.sha, fg.bytes, now})
		ids := symbolIDs(fg)
		idOf := func(i int) string {
			if i < 0 || i >= len(ids) {
				return ""
			}
			return ids[i]
		}
		for i, s := range fg.Syms {
			syms = append(syms, []any{key, ids[i], fg.Path, clipRunes(validText(s.Name), 200), s.Kind, s.Exported, s.Line, max(s.End, s.Line)})
		}
		for _, r := range append(slices.Clone(fg.Refs), fg.Imports...) {
			if r.Kind == "import" && r.To == "" && r.Spec == "" {
				continue
			}
			refs = append(refs, []any{key, fg.Path, r.Line, idOf(r.Sym), clipRunes(validText(r.To), 300), r.Kind, clipRunes(validText(r.Spec), 300)})
		}
		for _, x := range fg.Ifaces {
			ifaces = append(ifaces, []any{key, x.Kind, validText(x.Key), fg.Path, x.Line, idOf(x.Sym), clipRunes(validText(x.Detail), 120)})
		}
	}
	for _, c := range []struct {
		table string
		cols  []string
		rows  [][]any
	}{
		{"code_files", []string{"repo", "path", "lang", "sha", "bytes", "parsed_at"}, files},
		{"code_symbols", []string{"repo", "id", "path", "name", "kind", "exported", "line", "end_line"}, syms},
		{"code_refs", []string{"repo", "path", "line", "from_symbol", "to_name", "kind", "spec"}, refs},
		{"code_ifaces", []string{"repo", "kind", "key", "path", "line", "symbol", "detail"}, ifaces},
	} {
		if len(c.rows) == 0 {
			continue
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{c.table}, c.cols, pgx.CopyFromRows(c.rows)); err != nil {
			return fmt.Errorf("writing %s: %w", c.table, err)
		}
	}
	dbQueries.Add(1)
	return tx.Commit(ctx)
}

// symbolIDs names each symbol of a file "path#Name" or "path#Type.Method"; a name defined twice (overloads)
// gets "~2", "~3".
func symbolIDs(fg *FileGraph) []string {
	ids := make([]string, len(fg.Syms))
	seen := map[string]int{}
	for i, s := range fg.Syms {
		id := fg.Path + "#" + s.qual()
		seen[id]++
		if n := seen[id]; n > 1 {
			id += "~" + strconv.Itoa(n)
		}
		ids[i] = id
	}
	return ids
}

// ----- resolving imports -----

type fileIndex struct {
	files  map[string]bool
	dirs   map[string]bool
	suffix map[string][]string // the last two parts of a path ("prism/Foo.java") -> paths
	goMods [][2]string         // module path, its directory; longest first
}

func newFileIndex(files map[string]bool, goMods [][2]string) *fileIndex {
	ix := &fileIndex{files: files, dirs: map[string]bool{}, suffix: map[string][]string{}, goMods: goMods}
	for p := range files {
		for d := path.Dir(p); d != "." && d != "/" && !ix.dirs[d]; d = path.Dir(d) {
			ix.dirs[d] = true
		}
		parts := strings.Split(p, "/")
		k := parts[len(parts)-1]
		if len(parts) > 1 {
			k = parts[len(parts)-2] + "/" + k
		}
		ix.suffix[k] = append(ix.suffix[k], p)
	}
	slices.SortFunc(ix.goMods, func(a, b [2]string) int { return len(b[0]) - len(a[0]) })
	return ix
}

// goModules is every Go module of the repository (go.mod's module line) and its directory.
func goModules(key string, parsed []*FileGraph, changed map[string]bool, incremental bool) [][2]string {
	var out [][2]string
	seen := map[string]bool{}
	for _, fg := range parsed {
		if path.Base(fg.Path) == "go.mod" {
			for _, x := range fg.Ifaces {
				if x.Kind == "package_pub" {
					out = append(out, [2]string{strings.TrimPrefix(x.Key, "go:"), path.Dir(fg.Path)})
					seen[fg.Path] = true
				}
			}
		}
	}
	if incremental {
		dbRows(`SELECT key, path FROM code_ifaces WHERE repo = $1 AND kind = 'package_pub' AND key LIKE 'go:%'`, []any{key}, func(r pgx.Rows) error {
			var k, p string
			if r.Scan(&k, &p) == nil && !seen[p] && !changed[p] {
				out = append(out, [2]string{strings.TrimPrefix(k, "go:"), path.Dir(p)})
			}
			return nil
		})
	}
	return out
}

var (
	nodeBuiltins = set("fs", "path", "http", "https", "http2", "url", "crypto", "os", "util", "events", "stream", "child_process",
		"net", "zlib", "buffer", "assert", "querystring", "readline", "tls", "dns", "worker_threads", "cluster", "process",
		"timers", "module", "perf_hooks", "v8", "vm", "string_decoder", "dgram", "inspector", "async_hooks", "test", "fs/promises")
	pyStdlib = set("os", "sys", "re", "json", "typing", "collections", "itertools", "functools", "datetime", "time", "math",
		"random", "logging", "pathlib", "subprocess", "threading", "asyncio", "dataclasses", "enum", "abc", "io", "copy",
		"uuid", "hashlib", "hmac", "base64", "urllib", "http", "socket", "ssl", "email", "csv", "sqlite3", "pickle",
		"tempfile", "shutil", "glob", "fnmatch", "argparse", "contextlib", "inspect", "traceback", "warnings", "unittest",
		"string", "textwrap", "decimal", "fractions", "statistics", "operator", "heapq", "bisect", "queue", "struct",
		"zlib", "gzip", "zipfile", "tarfile", "configparser", "secrets", "signal", "platform", "getpass", "pprint",
		"types", "weakref", "gc", "importlib", "pkgutil", "concurrent", "multiprocessing", "xml", "html", "ast", "dis",
		"codecs", "locale", "gettext", "calendar", "zoneinfo", "ipaddress", "mimetypes", "smtplib", "uuid", "typing_extensions", "__future__")
	rubyStdlib = set("json", "set", "net/http", "uri", "yaml", "time", "date", "fileutils", "open3", "securerandom", "digest",
		"logger", "csv", "erb", "optparse", "pathname", "tempfile", "socket", "openssl", "base64", "benchmark", "English",
		"forwardable", "singleton", "ostruct", "stringio", "timeout", "bigdecimal", "pp", "zlib", "open-uri", "shellwords")
	rustStd = set("std", "core", "alloc", "crate", "self", "super")
)

// resolveImports fills in each import's file or directory in the repository, and records an import of an outside
// package as a package_import interface.
func (ix *fileIndex) resolveImports(fg *FileGraph) {
	var keep []GRef
	for _, im := range fg.Imports {
		to, ext := ix.resolve(fg.Lang, fg.Path, im.Spec)
		switch {
		case to != "":
			im.To = to
			keep = append(keep, im)
		case ext != "":
			if !slices.ContainsFunc(fg.Ifaces, func(x GIface) bool { return x.Kind == "package_import" && x.Key == ext }) {
				fg.Ifaces = append(fg.Ifaces, GIface{Kind: "package_import", Key: ext, Detail: "import", Line: im.Line, Sym: -1})
			}
		case !strings.HasPrefix(im.Spec, "?"):
			keep = append(keep, im) // unresolved: kept with its spec, so a file that appears later resolves it
		}
	}
	fg.Imports = keep
}

func (ix *fileIndex) first(cands ...string) string {
	for _, c := range cands {
		c = path.Clean(c)
		if ix.files[c] {
			return c
		}
	}
	return ""
}

// resolve finds what an import names: a file or directory of the repository, or an outside package's key.
func (ix *fileIndex) resolve(lang, from, spec string) (to, ext string) {
	dir := path.Dir(from)
	optional := strings.HasPrefix(spec, "?")
	spec = strings.TrimPrefix(spec, "?")
	switch {
	case strings.HasPrefix(spec, "go:"):
		p := strings.TrimPrefix(spec, "go:")
		for _, m := range ix.goMods {
			if p == m[0] || strings.HasPrefix(p, m[0]+"/") {
				d := path.Join(m[1], strings.TrimPrefix(strings.TrimPrefix(p, m[0]), "/"))
				if ix.dirs[d] || d == "." {
					return d, ""
				}
			}
		}
		if first, _, _ := strings.Cut(p, "/"); strings.Contains(first, ".") {
			return "", pkgKey("go", p)
		}
		return "", ""
	case strings.HasPrefix(spec, "proto:"):
		p := strings.TrimPrefix(spec, "proto:")
		if t := ix.first(p, path.Join(dir, p)); t != "" {
			return t, ""
		}
		return ix.bySuffix(p), ""
	}
	switch lang {
	case "javascript", "typescript":
		var bases []string
		switch {
		case strings.HasPrefix(spec, "."):
			bases = []string{path.Join(dir, spec)}
		case strings.HasPrefix(spec, "@/") || strings.HasPrefix(spec, "~/"):
			bases = []string{path.Join("src", spec[2:]), spec[2:]}
		case strings.HasPrefix(spec, "node:") || nodeBuiltins[spec]:
			return "", ""
		default:
			bases = []string{path.Join("src", spec)}
		}
		for _, b := range bases {
			cands := []string{b}
			if trim := strings.TrimSuffix(b, path.Ext(b)); path.Ext(b) == ".js" || path.Ext(b) == ".jsx" || path.Ext(b) == ".mjs" {
				cands = append(cands, trim+".ts", trim+".tsx", trim+".mts")
			}
			for _, e := range []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", "/index.ts", "/index.tsx", "/index.js", "/index.jsx"} {
				cands = append(cands, b+e)
			}
			if t := ix.first(cands...); t != "" {
				return t, ""
			}
		}
		if strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "@/") || strings.HasPrefix(spec, "~/") {
			return "", ""
		}
		parts := strings.Split(spec, "/")
		name := parts[0]
		if strings.HasPrefix(name, "@") && len(parts) > 1 {
			name += "/" + parts[1]
		}
		return "", pkgKey("npm", name)
	case "python":
		dots := len(spec) - len(strings.TrimLeft(spec, "."))
		rest := strings.ReplaceAll(strings.TrimLeft(spec, "."), ".", "/")
		var bases []string
		if dots > 0 {
			d := dir
			for k := 1; k < dots; k++ {
				d = path.Dir(d)
			}
			bases = []string{path.Join(d, rest)}
		} else {
			bases = []string{rest, path.Join("src", rest), path.Join(dir, rest)}
		}
		for _, b := range bases {
			if t := ix.first(b+".py", b+"/__init__.py"); t != "" {
				return t, ""
			}
			if ix.dirs[b] && b != "." && b != "" {
				return b, ""
			}
		}
		top, _, _ := strings.Cut(strings.TrimLeft(spec, "."), ".")
		if optional || dots > 0 || pyStdlib[top] || top == "" {
			return "", ""
		}
		return "", pkgKey("pypi", top)
	case "java", "kotlin":
		p := strings.ReplaceAll(spec, ".", "/")
		for _, try := range []string{p, path.Dir(p)} {
			for _, e := range []string{".java", ".kt"} {
				if t := ix.bySuffix(try + e); t != "" {
					return t, ""
				}
			}
		}
		return "", ""
	case "rust":
		if m, ok := strings.CutPrefix(spec, "mod:"); ok {
			stem := strings.TrimSuffix(path.Base(from), ".rs")
			base := dir
			if stem != "mod" && stem != "lib" && stem != "main" {
				base = path.Join(dir, stem)
			}
			return ix.first(path.Join(base, m+".rs"), path.Join(base, m, "mod.rs"), path.Join(dir, m+".rs"), path.Join(dir, m, "mod.rs")), ""
		}
		parts := strings.Split(strings.Trim(spec, ":"), "::")
		root := ""
		switch parts[0] {
		case "crate":
			root = "src"
			if i := strings.Index(from, "/src/"); i >= 0 {
				root = from[:i] + "/src"
			}
		case "self":
			root = dir
		case "super":
			root = path.Dir(dir)
		default:
			if rustStd[parts[0]] {
				return "", ""
			}
			return "", pkgKey("cargo", parts[0])
		}
		for n := len(parts); n > 1; n-- {
			p := path.Join(append([]string{root}, parts[1:n]...)...)
			if t := ix.first(p+".rs", p+"/mod.rs"); t != "" {
				return t, ""
			}
		}
		return "", ""
	case "php":
		if f, ok := strings.CutPrefix(spec, "file:"); ok {
			return ix.first(path.Join(dir, f), f), ""
		}
		p := strings.ReplaceAll(spec, `\`, "/") + ".php"
		low := p
		if i := strings.IndexByte(p, '/'); i > 0 {
			low = strings.ToLower(p[:i]) + p[i:]
		}
		if t := ix.first(p, low, path.Join("src", strings.SplitN(p, "/", 2)[min(1, strings.Count(p, "/"))])); t != "" {
			return t, ""
		}
		return ix.bySuffix(p), ""
	case "ruby":
		if f, ok := strings.CutPrefix(spec, "relative:"); ok {
			b := path.Join(dir, f)
			return ix.first(b, b+".rb"), ""
		}
		if t := ix.first(path.Join("lib", spec+".rb"), spec+".rb", path.Join("app", spec+".rb")); t != "" {
			return t, ""
		}
		if rubyStdlib[spec] {
			return "", ""
		}
		top, _, _ := strings.Cut(spec, "/")
		return "", pkgKey("gem", top)
	}
	return "", ""
}

// bySuffix is the one file whose path ends with p (two parts or more), or "".
func (ix *fileIndex) bySuffix(p string) string {
	parts := strings.Split(p, "/")
	k := parts[len(parts)-1]
	if len(parts) > 1 {
		k = parts[len(parts)-2] + "/" + k
	}
	var hit []string
	for _, c := range ix.suffix[k] {
		if c == p || strings.HasSuffix(c, "/"+p) {
			hit = append(hit, c)
		}
	}
	if len(hit) == 1 {
		return hit[0]
	}
	return ""
}

// staleImports re-resolves the imports of the files a build didn't read again (files came or went), and returns those
// whose target changed: only they are written (writeGraph), not every import of the repository. The read touches
// import rows only (code_refs_import).
func staleImports(key string, ix *fileIndex, changed map[string]bool) []refRow {
	var out []refRow
	dbRows(`SELECT r.id, r.path, r.line, r.from_symbol, r.to_name, r.spec, f.lang FROM code_refs r JOIN code_files f ON f.repo = r.repo AND f.path = r.path
		WHERE r.repo = $1 AND r.kind = 'import'`, []any{key}, func(r pgx.Rows) error {
		var x refRow
		var lang string
		if err := r.Scan(&x.id, &x.path, &x.line, &x.from, &x.to, &x.spec, &lang); err != nil {
			return err
		}
		if changed[x.path] {
			return nil
		}
		x.kind = "import"
		was := x.to
		x.to, _ = ix.resolve(lang, x.path, x.spec)
		if clipRunes(validText(x.to), 300) != was {
			out = append(out, x)
		}
		return nil
	})
	return out
}
