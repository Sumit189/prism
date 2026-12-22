package main

// The "retire" dreaming switch (Settings → Dreaming): Retire outdated learnings. Find learnings about code that was
// deleted or renamed. prism retires its own and asks you about yours.
//
// Go does the finding, with no model. Each learning's anchors are what it names in backticks (a function, a type, a
// file or folder, a route, a topic or config key) plus the files of the findings that taught it. Go looks each one up
// in the code graph of the main branch (code_files, code_symbols, code_ifaces, code_refs) and calls the learning
//
//	grounded  every name it puts weight on is in the code
//	partial   some are, some are gone
//	missing   every one is gone
//	unknown   Go can't tell: the graph is partial, failed or missing, the checkout was refused, or the learning names
//	          only things prism never found in this code (a library name, a typo)
//	general   it names nothing in particular
//
// Only a name prism once found can be "gone": a name it never saw is unknown, never missing. Very short or very common
// names (`id`, `data`, `handler`) can't ground a learning on their own, and the files of the findings that taught it
// only help. For what is gone, git says what happened between the last head checked and this one: the commit that
// removed it (git log -S, git log --diff-filter=D) and what it became (a definition renamed in the same hunk, a file
// moved: git show -M).
//
// On merge the check is instant (Go only) and touches only what the merge could change: learnings that are new, not
// grounded, or whose anchor files changed. A learning a person wrote, or one about security or data, becomes a question
// for an admin at once (remove it, or follow the rename). At night, after bringing the graph up to the main branch,
// the same check counts a night for each missing learning, at most one per main-branch head; then, only when one of
// prism's own learnings needs judging, a model reads the main branch read-only and may say STALE (retire it) or
// REPOINT (follow a rename). Go accepts STALE only when its own lookup says missing, the graph is complete, the
// learning has been missing for the nights an admin set (at different heads), and the commit cited is one Go found
// removing it and is on the main branch; REPOINT only to a rename Go found, with a citation Go checked (the file
// exists, the line holds the quoted text, and the text names the new name). Changes go through ApplyRules (versioned,
// undoable); a person's learning is never changed here.
//
// State: repo_docs kind "dream_ground", one document per repository, written as each check ends: per learning its
// status, anchors (where each was found, that file's blob), missing since, nights missing, and what git found.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func init() {
	registerDreamPass(&dreamPass{Key: "retire", Name: "Retire outdated learnings",
		Desc:    "Find learnings about code that was deleted or renamed. prism retires its own and asks you about yours.",
		PerRepo: true, DefaultOn: true, Model: true, OnMerge: dreamRetireOnMerge, Run: dreamRetireRun, Digest: retireDigest})
}

// ---- what is stored: repo_docs "dream_ground" ----

type retireGround struct {
	Head  string                 `json:"head,omitempty"` // the graph head of the last complete check: git looks from here
	At    string                 `json:"at,omitempty"`
	Fresh bool                   `json:"fresh"`
	Why   string                 `json:"why,omitempty"`  // why the last check couldn't trust the code
	Seen  map[string]bool        `json:"seen,omitempty"` // anchors ever found here ("name:parseFoo"): only these can be gone
	Rules map[string]*retireRule `json:"rules"`          // by sha(learning text)
}

type retireRule struct {
	Text          string          `json:"text"`
	Status        string          `json:"status"` // grounded | partial | missing | unknown | general
	Anchors       []retireAnchor  `json:"anchors,omitempty"`
	Checked       string          `json:"checked,omitempty"` // when Go last looked the anchors up
	Head          string          `json:"head,omitempty"`    // at which graph head
	MissingSince  string          `json:"missing_since,omitempty"`
	NightsMissing int             `json:"nights_missing,omitempty"`
	NightHead     string          `json:"night_head,omitempty"` // the head of the last night counted: one night per head
	Removed       []retireRemoved `json:"removed,omitempty"`    // what git says removed a gone anchor
	Renames       []retireRename  `json:"renames,omitempty"`    // what a gone anchor became
}

type retireAnchor struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`             // name | path | route
	From   string `json:"from,omitempty"`   // "decision": the file a finding that taught the learning was on (it only helps)
	Weak   bool   `json:"weak,omitempty"`   // too short or too common to ground a learning on its own
	Found  bool   `json:"found"`            // in the code graph at Head
	Gone   bool   `json:"gone,omitempty"`   // not found, but prism found it before (or git shows it removed)
	Looked bool   `json:"looked,omitempty"` // git was already searched since the learning was written
	Where  string `json:"where,omitempty"`  // path:line where it is
	File   string `json:"file,omitempty"`   // that path, and its blob: an untouched file needs no second look
	SHA    string `json:"sha,omitempty"`
}

type retireRemoved struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
}

type retireRename struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Where  string `json:"where,omitempty"` // where the new name is at the head
	Commit string `json:"commit,omitempty"`
}

func loadRetireGround(repo string) *retireGround {
	g := &retireGround{}
	getRepoJSON(repo, "dream_ground", g)
	if g.Rules == nil {
		g.Rules = map[string]*retireRule{}
	}
	if g.Seen == nil {
		g.Seen = map[string]bool{}
	}
	return g
}

// retireDigest: the learnings, the graph's head and whether it can be trusted, the nights setting, and how many
// decisions taught them. A night with none of these changed has nothing new to find (and counts no night).
func retireDigest(dc *dreamCtx) string {
	g := graphFreshness(repoKey(dc.Owner, dc.Name))
	return sha(fmt.Sprint(rulesOf(dc.Owner, dc.Name), "\x00", g.Head, g.Fresh, dc.Cfg.RetireAfter(), countLearnableDecisions(dc.Repo)))
}

// ---- anchors ----

var (
	retireIdentRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:(?:\.|::|->|#)[A-Za-z_$][\w$]*)*$`)
	retireWordRe  = regexp.MustCompile(`[A-Za-z_$][\w$]*`)
	retireSHARe   = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

// retireFileExt: a backticked word ending in one of these is a file, not a name (`config.yaml`, `storage.go`).
var retireFileExt = set("go", "py", "js", "jsx", "ts", "tsx", "mjs", "cjs", "rb", "java", "kt", "kts", "swift", "rs", "c", "h", "cc",
	"cpp", "hpp", "cs", "php", "scala", "sql", "proto", "graphql", "gql", "yaml", "yml", "json", "toml", "ini", "md", "sh", "css",
	"scss", "html", "vue", "svelte", "tf", "lock", "mod", "gradle", "xml", "env")

// retireCommon: names too common to say anything about the code on their own (also every name under four letters).
var retireCommon = set("data", "name", "type", "value", "values", "string", "error", "errors", "config", "handler", "request",
	"response", "result", "context", "client", "server", "index", "main", "init", "test", "tests", "util", "utils", "helper",
	"helpers", "true", "false", "null", "none", "self", "this", "user", "users", "list", "item", "items", "model", "models",
	"file", "files", "path", "default", "options", "params", "args", "event", "events", "state", "props", "message", "logger",
	"service", "object", "array", "number", "boolean", "async", "await", "return", "struct", "class", "func", "function",
	"const", "import", "export", "module", "package", "query", "table", "body", "header", "headers", "token", "status", "input",
	"output", "count", "size", "time", "date", "text", "keys", "super", "void", "bytes", "length")

// retireLast is the name a dotted or qualified name ends in: `Store.Save` → Save, `pkg::run` → run.
func retireLast(n string) string {
	if i := strings.LastIndexAny(n, ".:>#"); i >= 0 {
		return n[i+1:]
	}
	return n
}

func retireWeak(n string) bool {
	last := retireLast(n)
	return len(last) < 4 || retireCommon[strings.ToLower(last)]
}

// retireRoute reads `POST /v1/signup` or `/v1/signup` as a route: its method ("" for any) and path.
func retireRoute(t string) (method, p string, ok bool) {
	m, rest, spaced := strings.Cut(t, " ")
	if !spaced {
		m, rest = "", t
	} else if !httpMethods[strings.ToUpper(m)] {
		return "", "", false
	}
	rest = strings.TrimSpace(rest)
	if !strings.HasPrefix(rest, "/") || len(rest) < 2 || strings.ContainsAny(rest, " \t") || !strings.ContainsFunc(rest, func(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }) {
		return "", "", false
	}
	return strings.ToUpper(m), rest, true
}

// retireAnchorsOf is what a learning stands on: its backticked names, paths and routes, then the files of the
// findings that taught it (taught: fingerprint → paths). Code fragments in backticks (`if err != nil`) are no anchor.
func retireAnchorsOf(it *Item, taught map[string][]string) []retireAnchor {
	var out []retireAnchor
	add := func(a retireAnchor) {
		if a.Name != "" && !slices.ContainsFunc(out, func(b retireAnchor) bool { return b.Kind == a.Kind && b.Name == a.Name }) {
			out = append(out, a)
		}
	}
	for _, t := range ticks(it.Text) {
		t = strings.TrimSuffix(strings.TrimSpace(t), "()")
		if _, _, ok := retireRoute(t); ok {
			add(retireAnchor{Name: t, Kind: "route"})
			continue
		}
		if !strings.ContainsAny(t, " \t\"'(){}[]<>=,;*?!|&") && (strings.Contains(t, "/") || retireFileExt[strings.TrimPrefix(path.Ext(t), ".")]) {
			p := strings.Trim(strings.TrimPrefix(t, "./"), "/")
			add(retireAnchor{Name: p, Kind: "path", Weak: !strings.Contains(p, "/") && retireWeak(strings.TrimSuffix(p, path.Ext(p)))})
			continue
		}
		if retireIdentRe.MatchString(t) {
			add(retireAnchor{Name: t, Kind: "name", Weak: retireWeak(t)})
		}
	}
	for _, fp := range it.FPs {
		for _, p := range taught[fp] {
			add(retireAnchor{Name: p, Kind: "path", From: "decision"})
		}
	}
	return out
}

// strong: the anchor may decide the learning's status (not weak, not a taught-on file).
func (a retireAnchor) strong() bool { return !a.Weak && a.From == "" }

func (a retireAnchor) seenKey() string { return a.Kind + ":" + a.Name }

// retireTaught is, per fingerprint, the files the findings of merged pull requests were on.
func retireTaught(repo string) map[string][]string {
	out := map[string][]string{}
	for _, d := range loadLearnableDecisions(repo, decisionsSince()) {
		if d.Fingerprint != "" && d.Path != "" {
			out[d.Fingerprint] = appendUniq(out[d.Fingerprint], d.Path)
		}
	}
	return out
}

// ---- looking anchors up in the code graph ----

func likeEsc(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// retireFind looks an anchor up in the main branch's code graph (repo is the graph's key): where it is and that
// file's blob. One witness is enough: the learning stays grounded while that file is untouched.
func retireFind(repo string, a retireAnchor) (where, file, blob string, ok bool) {
	var p string
	var line int
	scan := func(sql string, args ...any) bool {
		err := dbScan(sql, append([]any{repo}, args...), &p, &line, &blob)
		return err == nil
	}
	const files = ` LEFT JOIN code_files f ON f.repo = t.repo AND f.path = t.path WHERE t.repo = $1 AND `
	switch a.Kind {
	case "path":
		n := likeEsc(a.Name)
		ok = scan(`SELECT t.path, 0, t.sha FROM code_files t WHERE t.repo = $1 AND (t.path = $2 OR t.path LIKE $3 OR t.path LIKE $4 OR t.path LIKE $5)
			ORDER BY t.path = $2 DESC, length(t.path), t.path LIMIT 1`, a.Name, n+"/%", "%/"+n, "%/"+n+"/%")
	case "name":
		last := retireLast(a.Name)
		ok = scan(`SELECT t.path, t.line, COALESCE(f.sha, '') FROM code_symbols t`+files+`t.name = $2 ORDER BY t.path, t.line LIMIT 1`, last) ||
			scan(`SELECT t.path, t.line, COALESCE(f.sha, '') FROM code_ifaces t`+files+`t.key = $2 LIMIT 1`, a.Name) ||
			scan(`SELECT t.path, t.line, COALESCE(f.sha, '') FROM code_refs t`+files+`t.to_name = $2 LIMIT 1`, last)
	case "route":
		m, raw, _ := retireRoute(a.Name)
		key, good := normHTTPKey(cmp.Or(m, "ANY"), raw)
		if !good {
			return "", "", "", false
		}
		_, rp, _ := strings.Cut(key, " ")
		ok = scan(`SELECT t.path, t.line, COALESCE(f.sha, '') FROM code_ifaces t`+files+`t.kind IN ('http_route', 'http_call')
			AND split_part(t.key, ' ', 2) = $2 AND ($3 = '' OR split_part(t.key, ' ', 1) IN ($3, 'ANY')) LIMIT 1`, rp, m)
	}
	if !ok {
		return "", "", "", false
	}
	where = p
	if line > 0 {
		where = fmt.Sprintf("%s:%d", p, line)
	}
	return where, p, blob, true
}

// retireBlobs is the current blob of each path (a file gone from the graph is absent).
func retireBlobs(repo string, paths []string) map[string]string {
	out := map[string]string{}
	if len(paths) == 0 {
		return out
	}
	dbRows(`SELECT path, sha FROM code_files WHERE repo = $1 AND path = ANY($2)`, []any{repo, paths}, func(r pgx.Rows) error {
		var p, s string
		if err := r.Scan(&p, &s); err != nil {
			return err
		}
		out[p] = s
		return nil
	})
	return out
}

// retireStatus classifies a learning from its anchors (see the top of the file).
func retireStatus(as []retireAnchor) string {
	found, gone, never, soft := 0, 0, 0, false
	for _, a := range as {
		switch {
		case !a.strong():
			soft = soft || (a.Found && a.From != "")
		case a.Found:
			found++
		case a.Gone:
			gone++
		default:
			never++
		}
	}
	switch {
	case found > 0 && gone > 0:
		return "partial"
	case found > 0:
		return "grounded"
	case gone > 0:
		return "missing"
	case never > 0:
		return "unknown"
	case soft:
		return "grounded"
	}
	return "general"
}

// ---- git: what happened to a gone anchor ----

// retireGit is git for the trail of a gone anchor: bounded in time and in output (a commit's diff), so a huge commit
// or a slow fetch of blobs can't hold the night.
func retireGit(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := gitCmd(dir, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	stop := context.AfterFunc(ctx, func() { cmd.Process.Kill() })
	defer stop()
	limit := maxDiffBytes()
	b, _ := io.ReadAll(io.LimitReader(out, limit+1))
	if int64(len(b)) > limit {
		cmd.Process.Kill()
		cmd.Wait()
		return "", errTooLarge
	}
	if err := cmd.Wait(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", gitVerb(args), err, strings.TrimSpace(stderr.String()))
	}
	return string(b), nil
}

type retireHunk struct {
	file          string // the path after the change
	minus, plus   []string
	minusW, plusW map[string]bool
}

// retireHunks reads `git show -U0` into hunks.
func retireHunks(diff string) []*retireHunk {
	var hs []*retireHunk
	var cur *retireHunk
	file := ""
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "):
			file = strings.TrimPrefix(strings.TrimPrefix(l, "+++ "), "b/")
		case strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "diff --git"):
		case strings.HasPrefix(l, "@@"):
			cur = &retireHunk{file: file, minusW: map[string]bool{}, plusW: map[string]bool{}}
			hs = append(hs, cur)
		case cur != nil && strings.HasPrefix(l, "-"):
			cur.minus = append(cur.minus, l[1:])
			for _, w := range retireWordRe.FindAllString(l[1:], -1) {
				cur.minusW[w] = true
			}
		case cur != nil && strings.HasPrefix(l, "+"):
			cur.plus = append(cur.plus, l[1:])
			for _, w := range retireWordRe.FindAllString(l[1:], -1) {
				cur.plusW[w] = true
			}
		}
	}
	return hs
}

// retireTrail asks git what happened to a gone anchor in rng (a revision range, or --since and a head): the newest
// commit whose diff takes it away, and what it became there (a definition renamed in the same hunk that the graph
// has at the head, a file or folder moved). ok is false when git couldn't answer.
func retireTrail(ctx context.Context, dir, repo string, a retireAnchor, rng []string) (commit string, renames []retireRename, ok bool) {
	if a.Kind == "path" {
		spec := a.Name
		if !strings.Contains(spec, "/") {
			spec = ":(glob)**/" + spec
		}
		out, err := retireGit(ctx, dir, append(append([]string{"log", "--format=%H", "-M", "--diff-filter=DR", "-1"}, rng...), "--", spec, spec+"/**")...)
		if err != nil {
			return "", nil, false
		}
		commit = strings.TrimSpace(out)
		if commit == "" {
			return "", nil, true
		}
		moved, err := retireGit(ctx, dir, "show", "--format=", "-M", "--name-status", "--no-color", commit)
		if err != nil {
			return commit, nil, true
		}
		for _, l := range strings.Split(moved, "\n") {
			f := strings.Split(l, "\t")
			if len(f) != 3 || !strings.HasPrefix(f[0], "R") {
				continue
			}
			from, to := f[1], f[2]
			var target string
			switch {
			case from == a.Name || path.Base(from) == a.Name && !strings.Contains(a.Name, "/"):
				target = to
				if !strings.Contains(a.Name, "/") {
					target = path.Base(to)
				}
			case strings.HasPrefix(from, a.Name+"/") && strings.HasSuffix(to, from[len(a.Name):]):
				target = strings.TrimSuffix(to, from[len(a.Name):])
			}
			if target == "" || target == a.Name || slices.ContainsFunc(renames, func(r retireRename) bool { return r.To == target }) {
				continue
			}
			if where, _, _, found := retireFind(repo, retireAnchor{Name: target, Kind: "path"}); found {
				renames = append(renames, retireRename{From: a.Name, To: target, Where: where, Commit: commit})
			}
		}
		return commit, renames, true
	}
	needle := retireLast(a.Name)
	if a.Kind == "route" {
		_, needle, _ = retireRoute(a.Name)
	}
	out, err := retireGit(ctx, dir, append([]string{"log", "--format=%H", "-S" + needle}, rng...)...)
	if err != nil {
		return "", nil, false
	}
	for _, c := range strings.Fields(out) {
		diff, err := retireGit(ctx, dir, "show", "--format=", "-M", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", c)
		if err != nil {
			continue
		}
		removed := false
		for _, h := range retireHunks(diff) {
			has := func(lines []string, ws map[string]bool) bool {
				if a.Kind == "route" {
					return slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, needle) })
				}
				return ws[needle]
			}
			if !has(h.minus, h.minusW) || has(h.plus, h.plusW) {
				continue
			}
			removed = true
			if a.Kind != "name" {
				continue
			}
			for w := range h.plusW { // a name this hunk brought in that the graph defines at the head, in that file
				if h.minusW[w] || retireWeak(w) || slices.ContainsFunc(renames, func(r retireRename) bool { return r.To == w }) {
					continue
				}
				var p string
				var line int
				if dbScan(`SELECT path, line FROM code_symbols WHERE repo = $1 AND name = $2 AND path = $3 ORDER BY line LIMIT 1`, []any{repo, w, h.file}, &p, &line) == nil {
					renames = append(renames, retireRename{From: a.Name, To: w, Where: fmt.Sprintf("%s:%d", p, line), Commit: c})
				}
			}
		}
		if removed {
			slices.SortFunc(renames, func(x, y retireRename) int { return strings.Compare(x.To, y.To) })
			return c, renames, true
		}
	}
	return "", nil, true
}

// ---- one check ----

type retireRow struct {
	it      *Item
	r       *retireRule
	auto    bool // prism wrote it (origin merged or dream) and it isn't about security or data: prism may change it
	checked bool // looked up this time (not left as it was because nothing it stands on changed)
}

// retireAuto: a learning prism may retire or repoint itself.
func retireAuto(it *Item) bool {
	return (it.Origin == "merged" || it.Origin == "dream") && !slices.ContainsFunc(it.Cats, func(c string) bool { return protectedKind(c, "") }) &&
		!rewordedProtected(it) // reworded onto a protected topic (a person may have): an admin's
}

func retireGraphWhy(g dreamGraph) string {
	switch {
	case g.BuiltAt == nil:
		return "there is no code graph of the main branch yet"
	case g.Error != "":
		return "the last build of the code graph failed (" + clipRunes(g.Error, 160) + ")"
	case g.Partial:
		return "the code graph left files out"
	}
	return "the code graph isn't complete"
}

// retireCheck grounds every learning in the code (Go only) and saves the result. why is set when the code can't be
// trusted tonight: then every learning is unknown and nothing is decided.
func retireCheck(ctx context.Context, dc *dreamCtx) (rows []*retireRow, g *retireGround, dir, why string) {
	repo := repoKey(dc.Owner, dc.Name)
	items := parseLearnings(rulesOf(dc.Owner, dc.Name)).items
	prev := loadRetireGround(repo)
	now := time.Now().Format(time.RFC3339)
	head := dc.Graph.Head
	g = &retireGround{Head: prev.Head, At: now, Seen: prev.Seen, Rules: map[string]*retireRule{}}
	if !dc.Graph.Fresh {
		why = retireGraphWhy(dc.Graph)
	} else if d, _, err := dc.Tree(); err != nil {
		why = "the main branch couldn't be checked out (" + clipRunes(err.Error(), 160) + ")"
	} else {
		dir = d
	}
	taught := retireTaught(dc.Repo)
	var witnesses []string
	for _, r := range prev.Rules {
		for _, a := range r.Anchors {
			if a.Found && a.File != "" {
				witnesses = append(witnesses, a.File)
			}
		}
	}
	blobs := map[string]string{}
	if why == "" {
		blobs = retireBlobs(repo, witnesses)
	}
	var since []string // the range git searches for what removed a gone anchor: what landed since the last check
	if prev.Head != "" && prev.Head != head {
		since = []string{prev.Head + ".." + head}
	}
	for _, it := range items {
		old := prev.Rules[sha(it.Text)]
		anchors := retireAnchorsOf(it, taught)
		row := &retireRow{it: it, auto: retireAuto(it)}
		rows = append(rows, row)
		r := &retireRule{Text: it.Text}
		if old != nil {
			*r = *old
		}
		if why != "" { // nothing to trust: keep what was known, decide nothing
			if old == nil {
				r.Anchors = anchors
			}
			r.Status, row.r = "unknown", r
			continue
		}
		row.r = r
		if old != nil && (old.Status == "grounded" || old.Status == "general") && retireSameAnchors(old.Anchors, anchors) &&
			!slices.ContainsFunc(old.Anchors, func(a retireAnchor) bool { return a.Found && a.File != "" && blobs[a.File] != a.SHA }) {
			r.Head = head // nothing it stands on changed
			continue
		}
		row.checked = true
		for i := range anchors {
			a := &anchors[i]
			if old != nil {
				if j := slices.IndexFunc(old.Anchors, func(b retireAnchor) bool { return b.Kind == a.Kind && b.Name == a.Name }); j >= 0 {
					a.Looked = old.Anchors[j].Looked
				}
			}
			a.Where, a.File, a.SHA, a.Found = retireFind(repo, *a)
			if a.Found {
				g.Seen[a.seenKey()] = true
			}
			a.Gone = !a.Found && g.Seen[a.seenKey()]
			if !a.strong() || a.Found || dir == "" {
				continue
			}
			var rng []string
			switch {
			case a.Gone && slices.ContainsFunc(r.Removed, func(x retireRemoved) bool { return x.Name == a.Name }):
				continue
			case a.Gone && len(since) > 0:
				rng = since
			case !a.Looked && it.At != "" && head != "":
				// once: a name never found, or gone with no commit found yet. If git shows it removed since the
				// learning was written, it existed and is gone.
				rng = []string{"--since=" + it.At, head}
			default:
				continue
			}
			commit, renames, ok := retireTrail(ctx, dir, repo, *a, rng)
			if len(rng) == 2 {
				a.Looked = ok
			}
			if !a.Gone {
				if commit == "" {
					continue
				}
				a.Gone = true
				g.Seen[a.seenKey()] = true
			}
			if commit != "" {
				r.Removed = append(r.Removed, retireRemoved{Name: a.Name, Commit: commit})
			}
			for _, rn := range renames {
				if !slices.Contains(r.Renames, rn) {
					r.Renames = append(r.Renames, rn)
				}
			}
		}
		r.Anchors, r.Status, r.Checked, r.Head = anchors, retireStatus(anchors), now, head
	}
	// missing since, and the nights: one per main-branch head, counted only by the scheduled night
	for _, row := range rows {
		r := row.r
		switch r.Status {
		case "missing":
			if r.MissingSince == "" {
				r.MissingSince = now
			}
			if dc.Nightly() && r.NightHead != head {
				r.NightsMissing, r.NightHead = r.NightsMissing+1, head
			}
		case "unknown":
		default:
			r.MissingSince, r.NightsMissing, r.NightHead = "", 0, ""
		}
		if r.Status != "missing" && r.Status != "partial" && r.Status != "unknown" {
			r.Removed, r.Renames = nil, nil
		}
		g.Rules[sha(r.Text)] = r
	}
	// keep only what the learnings still name
	used := map[string]bool{}
	for _, r := range g.Rules {
		for _, a := range r.Anchors {
			used[a.seenKey()] = true
		}
	}
	for k := range g.Seen {
		if !used[k] {
			delete(g.Seen, k)
		}
	}
	if why == "" {
		g.Head, g.Fresh = head, true
	}
	g.Why = why
	if !dc.Dry {
		if err := putRepoJSON(repo, "dream_ground", g); err != nil {
			dc.Refuse("saving what prism found", err.Error())
		}
	}
	return rows, g, dir, why
}

func retireSameAnchors(a, b []retireAnchor) bool {
	return slices.EqualFunc(a, b, func(x, y retireAnchor) bool { return x.Kind == y.Kind && x.Name == y.Name })
}

// ---- reporting, and asking about learnings prism may not change ----

// retireProof is the proof chips for a learning: what is gone and since when, the commits that removed it, where a
// renamed name is now.
func retireProof(r *retireRule, head string) []string {
	var p []string
	if head != "" {
		p = append(p, "main@"+shortSHA(head))
	}
	for _, a := range r.Anchors {
		if a.Gone && a.strong() {
			p = append(p, "`"+a.Name+"` gone")
		}
	}
	if r.MissingSince != "" {
		since := r.MissingSince
		if t, err := time.Parse(time.RFC3339, since); err == nil {
			since = t.Format("2006-01-02")
		}
		p = append(p, "missing since "+since)
	}
	if r.NightsMissing > 0 {
		p = append(p, fmt.Sprintf("%d %s missing", r.NightsMissing, plural(r.NightsMissing, "night", "nights")))
	}
	for _, x := range r.Removed {
		p = appendUniq(p, "commit "+shortSHA(x.Commit))
	}
	for _, rn := range r.Renames {
		p = appendUniq(p, rn.Where)
	}
	return p
}

// retireRetext is the learning with one name swapped for another, as it was written in backticks.
func retireRetext(text, from, to string) string {
	return strings.NewReplacer("`"+from+"`", "`"+to+"`", "`"+from+"()`", "`"+to+"()`").Replace(text)
}

// retireReport fills the section from a check: the counts, an item for everything gone, partly gone or renamed, and
// for a learning prism may not change itself, a question for an admin (remove it, or follow the rename).
func retireReport(dc *dreamCtx, rows []*retireRow, head, why string) {
	counts := map[string]int{}
	checked := 0
	var asked map[string]bool
	for _, row := range rows {
		r := row.r
		counts[r.Status]++
		if row.checked {
			checked++
		}
		if why != "" {
			continue
		}
		proof := retireProof(r, head)
		switch {
		case r.Status == "unknown" && row.checked:
			var names []string
			for _, a := range r.Anchors {
				if a.strong() {
					names = append(names, "`"+a.Name+"`")
				}
			}
			dc.Note("not found", r.Text, "never found in the code: "+strings.Join(names, ", "))
		case r.Status != "missing" && r.Status != "partial":
		case row.auto || r.Status == "partial" && len(r.Renames) == 0:
			kind := "missing"
			if r.Status == "partial" {
				kind = "partly found"
			}
			if len(r.Renames) > 0 {
				kind = "renamed?"
			}
			dc.Note(kind, r.Text, proof...)
		default: // a person's learning, or one about security or data: an admin decides
			if asked == nil {
				asked = dreamKeys(learnThread(dc.Owner, dc.Name))
			}
			cat := ""
			if len(row.it.Cats) > 0 {
				cat = row.it.Cats[0]
			}
			var cs []RuleChange
			for _, rn := range r.Renames {
				if t := retireRetext(r.Text, rn.From, rn.To); t != r.Text {
					cs = append(cs, RuleChange{Op: "edit", Old: r.Text, Text: t, Category: cat, Key: "rename:" + sha(r.Text+"\x00"+rn.From+"\x00"+rn.To),
						Why:   fmt.Sprintf("`%s` is no longer in the code on main@%s; it looks renamed to `%s` (%s, %s).", rn.From, shortSHA(head), rn.To, rn.Where, "commit "+shortSHA(rn.Commit)),
						Proof: proof})
				}
			}
			if len(cs) == 0 && r.Status == "missing" {
				var gone []string
				for _, a := range r.Anchors {
					if a.Gone && a.strong() {
						gone = append(gone, "`"+a.Name+"`")
					}
				}
				cs = append(cs, RuleChange{Op: "remove", Old: r.Text, Category: cat, Key: "gone:" + sha(r.Text), Proof: proof,
					Why: fmt.Sprintf("What this learning names is gone from the code on main@%s (%s).", shortSHA(head), strings.Join(gone, ", "))})
			}
			for _, c := range cs {
				if asked[dc.Pass.Key+":"+c.Key] {
					dc.Count("asked before", 1)
					dc.Note(r.Status, r.Text, proof...)
					continue
				}
				dc.Count("asked", 1)
				dc.Propose(c)
			}
		}
	}
	dc.Count("learnings", len(rows))
	for _, s := range []string{"grounded", "partial", "missing", "unknown", "general"} {
		if counts[s] > 0 {
			dc.Count(s, counts[s])
		}
	}
	at := "the main branch"
	if head != "" {
		at = "main@" + shortSHA(head)
	}
	if why != "" {
		dc.Say(fmt.Sprintf("Didn't check %d %s against the code: %s. Every one counts as unknown, and nothing is retired.", len(rows), plural(len(rows), "learning", "learnings"), why))
		return
	}
	dc.Say(fmt.Sprintf("Checked %d %s against %s (%d looked up again, the rest stand on files that didn't change): %d found, %d partly found, %d missing, %d unknown, %d general.",
		len(rows), plural(len(rows), "learning", "learnings"), at, checked, counts["grounded"], counts["partial"], counts["missing"], counts["unknown"], counts["general"]))
}

// dreamRetireOnMerge is the instant part, run on every merge into the main branch (Go only, no model): the check, for
// what the merge could change, and the questions for an admin at once.
func dreamRetireOnMerge(ctx context.Context, dc *dreamCtx) error {
	rows, _, _, why := retireCheck(ctx, dc)
	retireReport(dc, rows, dc.Graph.Head, why)
	return nil
}

// ---- the night: the model judges prism's own learnings, Go checks what it says ----

var retireSchema = object(obj{
	"summary": str,
	"operations": array(object(obj{
		"op": enum("KEEP", "STALE", "REPOINT"), "id": str, "commit": str, "from": str, "to": str, "text": str,
		"path": str, "line": integer, "quote": str, "reason": str,
	}, "op", "id", "reason")),
}, "summary", "operations")

type retireOp struct {
	Op     string `json:"op"`
	ID     string `json:"id"`
	Commit string `json:"commit"`
	From   string `json:"from"`
	To     string `json:"to"`
	Text   string `json:"text"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Quote  string `json:"quote"`
	Reason string `json:"reason"`
}

// retireCite checks a citation in the checkout: the file is in it, and the line holds the quoted text.
func retireCite(dir, p string, line int, quote string) error {
	quote = strings.TrimSpace(quote)
	if quote == "" || line < 1 {
		return errors.New("no line and quote to check")
	}
	if !filepath.IsLocal(p) {
		return fmt.Errorf("%q is not a file in the repository", p)
	}
	full := filepath.Join(dir, p)
	if fi, err := os.Lstat(full); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("%s isn't on the main branch", p)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	if line > len(lines) || !strings.Contains(lines[line-1], quote) {
		return fmt.Errorf("%s:%d doesn't say %q", p, line, clipRunes(quote, 80))
	}
	return nil
}

// retireJudge checks one operation of the model against Go's own facts; it returns the change to make, or why not.
func retireJudge(ctx context.Context, dc *dreamCtx, dir, head string, r *retireRule, o retireOp) (*RuleChange, string) {
	reason := clipRunes(strings.Join(strings.Fields(o.Reason), " "), 300)
	switch o.Op {
	case "STALE":
		switch {
		case r.Status != "missing":
			return nil, "prism still finds what it names in the code (" + r.Status + ")"
		case !dc.Graph.Fresh:
			return nil, "the code graph isn't complete tonight"
		case r.NightsMissing < dc.Cfg.RetireAfter():
			return nil, fmt.Sprintf("missing %d of the %d nights needed", r.NightsMissing, dc.Cfg.RetireAfter())
		case !retireSHARe.MatchString(o.Commit):
			return nil, "no commit cited"
		}
		full, err := retireGit(ctx, dir, "rev-parse", "--verify", "-q", o.Commit+"^{commit}")
		full = strings.TrimSpace(full)
		if err != nil || full == "" {
			return nil, "commit " + o.Commit + " doesn't exist"
		}
		if !slices.ContainsFunc(r.Removed, func(x retireRemoved) bool { return x.Commit == full }) {
			return nil, "commit " + shortSHA(full) + " isn't one prism found removing it"
		}
		if _, err := retireGit(ctx, dir, "merge-base", "--is-ancestor", full, head); err != nil {
			return nil, "commit " + shortSHA(full) + " isn't on the main branch"
		}
		return &RuleChange{Op: "remove", Old: r.Text, Proof: append(retireProof(r, head), "commit "+shortSHA(full)),
			Why: fmt.Sprintf("What it names is no longer in the code on main@%s; removed in %s. %s", shortSHA(head), shortSHA(full), reason)}, ""
	case "REPOINT":
		i := slices.IndexFunc(r.Renames, func(x retireRename) bool { return x.From == o.From && x.To == o.To })
		if i < 0 {
			return nil, fmt.Sprintf("`%s` → `%s` isn't a rename prism found", o.From, o.To)
		}
		rn := r.Renames[i]
		kind := "name"
		if j := slices.IndexFunc(r.Anchors, func(a retireAnchor) bool { return a.Name == rn.From }); j >= 0 {
			kind = r.Anchors[j].Kind
		}
		text := strings.Join(strings.Fields(o.Text), " ")
		if _, _, _, ok := retireFind(repoKey(dc.Owner, dc.Name), retireAnchor{Name: rn.To, Kind: kind}); !ok {
			return nil, "`" + rn.To + "` isn't in the code graph"
		}
		switch {
		case text == "" || runes(text) > maxRuleRunes:
			return nil, "the new text is empty or too long"
		case !strings.Contains(text, "`"+rn.To):
			return nil, "the new text doesn't name `" + rn.To + "`"
		case strings.Contains(text, "`"+rn.From+"`") || strings.Contains(text, "`"+rn.From+"()`"):
			return nil, "the new text still names `" + rn.From + "`"
		case !strings.Contains(o.Quote, rn.To):
			return nil, "the citation doesn't show `" + rn.To + "`"
		}
		for _, t := range ticks(r.Text) {
			if t != rn.From && t != rn.From+"()" && !strings.Contains(text, t) {
				return nil, "the new text drops `" + t + "`"
			}
		}
		if err := retireCite(dir, o.Path, o.Line, o.Quote); err != nil {
			return nil, err.Error()
		}
		return &RuleChange{Op: "edit", Old: r.Text, Text: text, Proof: []string{fmt.Sprintf("%s:%d", o.Path, o.Line), "commit " + shortSHA(rn.Commit), "main@" + shortSHA(head)},
			Why: fmt.Sprintf("`%s` was renamed to `%s` (commit %s). %s", rn.From, rn.To, shortSHA(rn.Commit), reason)}, ""
	}
	return nil, "unknown operation " + o.Op
}

// dreamRetireRun is the nightly part: the graph brought up to the main branch, the check, the questions for an admin,
// then, when one of prism's own learnings is missing long enough or looks renamed, the model's judgement, checked.
func dreamRetireRun(ctx context.Context, dc *dreamCtx) error {
	if dc.Nightly() {
		dc.RefreshGraph(ctx)
	}
	rows, _, dir, why := retireCheck(ctx, dc)
	head := dc.Graph.Head
	retireReport(dc, rows, head, why)
	if why != "" {
		return nil
	}
	type cand struct {
		ID      string          `json:"id"`
		Text    string          `json:"text"`
		Status  string          `json:"status"`
		Gone    []string        `json:"gone"`
		Nights  int             `json:"nights_missing"`
		Removed []retireRemoved `json:"removed_in,omitempty"`
		Renames []retireRename  `json:"renamed_to,omitempty"`
	}
	var cands []cand
	byID := map[string]*retireRule{}
	for _, row := range rows {
		r := row.r
		stale := r.Status == "missing" && r.NightsMissing >= dc.Cfg.RetireAfter() && len(r.Removed) > 0
		if !row.auto || !stale && len(r.Renames) == 0 {
			continue
		}
		c := cand{ID: fmt.Sprintf("R%d", len(cands)+1), Text: r.Text, Status: r.Status, Nights: r.NightsMissing, Removed: r.Removed, Renames: r.Renames}
		for _, a := range r.Anchors {
			if a.Gone && a.strong() {
				c.Gone = append(c.Gone, a.Name)
			}
		}
		byID[c.ID] = r
		cands = append(cands, c)
	}
	if len(cands) == 0 {
		return nil
	}
	cb, _ := json.MarshalIndent(cands, "", " ")
	var out struct {
		Summary    string     `json:"summary"`
		Operations []retireOp `json:"operations"`
	}
	run := ModelRun{Schema: retireSchema, MaxTurns: 16, Timeout: 12 * time.Minute, Effort: "medium",
		Prompt: fill(prompt("dream_retire.md"), map[string]string{"repo": dc.Repo, "head": shortSHA(head), "nights": strconv.Itoa(dc.Cfg.RetireAfter()),
			"learnings": untrustedText(string(cb))})}
	if err := dc.Model(ctx, run, &out); err != nil {
		return err
	}
	var cs []RuleChange
	done := map[string]bool{}
	for _, o := range out.Operations {
		r := byID[o.ID]
		what := o.Op + " " + o.ID
		switch {
		case r == nil:
			dc.Refuse(what, "no such learning")
			continue
		case done[o.ID]:
			dc.Refuse(what, "a second operation on the same learning")
			continue
		}
		done[o.ID] = true
		if o.Op == "KEEP" {
			dc.Count("kept", 1)
			continue
		}
		c, no := retireJudge(ctx, dc, dir, head, r, o)
		if c == nil {
			dc.Refuse(o.Op+": "+clipRunes(r.Text, 120), no)
			continue
		}
		dc.Count(map[string]string{"remove": "retired", "edit": "repointed"}[c.Op], 1)
		cs = append(cs, *c)
	}
	if s := strings.TrimSpace(out.Summary); s != "" {
		dc.Say(dc.Section.Summary + " " + clipRunes(s, 600))
	}
	if len(cs) == 0 {
		return nil
	}
	return dc.ApplyRules(cs)
}
