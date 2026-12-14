package main

// Security advisories in a review: known vulnerabilities (OSV.dev, advisory_osv.go) in the dependencies a pull request
// adds or upgrades to, raised as findings. Only when the diff touches a dependency file (a manifest or a lockfile,
// advisory_deps.go), only the package@version pairs that are new at the head are sent, and never for more than
// prAdvisoryWait: OSV not answering in time is a note in the review ("advisory check skipped"), never a failure.
//
// The findings are deterministic: they come from OSV, not from the model, so they skip the verifier (they are
// "verified" with the reason saying so) and follow every other rule of a finding: the same posting rules (held for a
// person when posting is manual), dismiss and teach, and one fingerprint per advisory and package, so a re-review
// carries what happened to it (posted, dismissed) instead of raising it again. A version the pull request moves away
// from that had an advisory the new version doesn't is a fix, which the summary says. Where the code graph says the
// package is imported, or, for Go, which vulnerable functions are called, the finding says so and ranks higher; a
// package nothing imports (a transitive dependency) ranks lower.
//
// The reviewer and verifier get a short note of these advisories (vars["advisories_note"], appended like the team's
// notes), so they cite an advisory instead of raising it again; a model finding that still repeats one is dropped.

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// prAdvisoryWait is the longest a review waits for OSV.dev.
var prAdvisoryWait = 10 * time.Second

// advisoriesOn: checking dependencies against OSV.dev is on for the repository: the global switch, and the
// repository's own when it is listed.
func advisoriesOn(owner, name string) bool {
	c, ok := repoConfig(owner, name)
	return !ok || !c.AdvisoriesOff
}

// AdvisoryHit is one advisory affecting one package of a repository: in a review (Finding.Advisory) or on the main
// branch (repo_advisories).
type AdvisoryHit struct {
	Advisory *Advisory `json:"advisory"`
	Eco      string    `json:"ecosystem"`
	Package  string    `json:"package"`
	Versions []string  `json:"versions"`
	Path     string    `json:"path"`
	Line     int       `json:"line,omitempty"`
	Direct   bool      `json:"direct,omitempty"`
	Approx   bool      `json:"approx,omitempty"`
	Was      []string  `json:"was,omitempty"`     // a review: the versions before the pull request, when it changed them
	WasHit   bool      `json:"was_hit,omitempty"` // and they were affected too
	Reach    *Reach    `json:"reach,omitempty"`   // what the code graph says about its use
	// a review: Go's standard library and toolchain fold every advisory of one version into one finding; the others
	More    []*Advisory `json:"more,omitempty"`
	anchors [][2]any    // review only: (path, line) places it could be commented on, best first
	ids     []string    // the advisory's id and aliases, for dedupe
}

func (h *AdvisoryHit) pkgID() string { return h.Eco + ":" + h.Package }

// AdvisoryCheck is what a review's advisory check did, for the review page and the summary.
type AdvisoryCheck struct {
	State   string        `json:"state"`          // checked | skipped
	Note    string        `json:"note,omitempty"` // why it was skipped
	Files   []string      `json:"files"`          // the dependency files the pull request changed
	Checked int           `json:"checked"`        // package versions sent to OSV.dev
	Private int           `json:"private,omitempty"`
	Found   int           `json:"found"`
	Fixed   []AdvisoryFix `json:"fixed,omitempty"`
}

// AdvisoryFix: a version the pull request moves away from had an advisory the new one doesn't.
type AdvisoryFix struct {
	CVE      string `json:"cve,omitempty"`
	ID       string `json:"id"`
	Summary  string `json:"summary"`
	Severity string `json:"severity"`
	Eco      string `json:"ecosystem"`
	Package  string `json:"package"`
	From     string `json:"from"`
	To       string `json:"to,omitempty"` // "" when the dependency was removed
	URL      string `json:"url"`
}

// prAdvisories is the check's result inside the pipeline.
type prAdvisories struct {
	view *AdvisoryCheck
	hits []*AdvisoryHit
}

func (p *prAdvisories) ran() bool { return p != nil && p.view != nil && p.view.State == "checked" }

// ----- the check -----

// depChange is one dependency file the pull request changed: its text at the merge base and at the head (nil when
// it isn't there).
type depChange struct {
	Path       string
	Base, Head []byte
}

// prDepChanges lists the dependency files a pull request changed, with both sides, and every dependency file at the
// head (for "a lockfile covers this manifest"). A variable so tests can hand it fixtures.
var prDepChanges = func(tree, mergeBase string) ([]depChange, []string, error) {
	out, err := gitTree(tree, "diff", "--name-only", "--no-renames", "--no-ext-diff", "--no-textconv", mergeBase, "HEAD")
	if err != nil {
		return nil, nil, err
	}
	var ch []depChange
	for _, p := range strings.Split(strings.TrimSpace(out), "\n") {
		if _, ok := depFileParser(p); !ok || depSkipDir(p) {
			continue
		}
		c := depChange{Path: p}
		if b, err := gitTree(tree, "cat-file", "blob", mergeBase+":"+p); err == nil {
			c.Base = []byte(b)
		}
		if b, err := gitTree(tree, "cat-file", "blob", "HEAD:"+p); err == nil {
			c.Head = []byte(b)
		}
		ch = append(ch, c)
	}
	if len(ch) == 0 {
		return nil, nil, nil
	}
	ls, err := gitTree(tree, "ls-files", "-z")
	if err != nil {
		return nil, nil, err
	}
	var all []string
	for _, p := range strings.Split(ls, "\x00") {
		if _, ok := depFileParser(p); ok && !depSkipDir(p) {
			all = append(all, p)
		}
	}
	return ch, all, nil
}

// startAdvisories starts the check beside the context build; the function it returns waits for it (nil: nothing to
// check, or checking is off).
func (r *Review) startAdvisories(ctx context.Context, owner, repo, tree, mergeBase string) func() *prAdvisories {
	if !advisoriesOn(owner, repo) || r.pin != "" {
		return func() *prAdvisories { return nil }
	}
	ch := make(chan *prAdvisories, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				log.Printf("advisory check of %s panicked: %v", r.ID, p)
				ch <- nil
			}
		}()
		changes, all, err := prDepChanges(tree, mergeBase)
		if err != nil || len(changes) == 0 {
			ch <- nil
			return
		}
		r.emit(Event{Phase: "fetch", Message: "Checking changed dependencies against known advisories (OSV.dev)"})
		cctx, cancel := context.WithTimeout(ctx, prAdvisoryWait)
		defer cancel()
		res := checkPRAdvisories(cctx, owner, repo, changes, all)
		if res != nil && res.view != nil {
			switch {
			case res.view.State == "skipped":
				r.emit(Event{Phase: "fetch", Message: "Advisory check skipped: " + res.view.Note})
			case res.view.Found > 0 || len(res.view.Fixed) > 0:
				r.emit(Event{Phase: "fetch", Message: fmt.Sprintf("Known advisories: %d in dependencies this PR adds or upgrades to, %d fixed by it", res.view.Found, len(res.view.Fixed))})
			}
		}
		ch <- res
	}()
	var got *prAdvisories
	done := false
	return func() *prAdvisories {
		if !done {
			// never past the check's own deadline (with a margin for reading and parsing the files), nor past a
			// stop: the review holds the review slot while it waits
			t := time.NewTimer(prAdvisoryWait + 5*time.Second)
			defer t.Stop()
			select {
			case got = <-ch:
			case <-t.C:
				got = &prAdvisories{view: &AdvisoryCheck{State: "skipped", Note: "the advisory check took too long", Files: []string{}}}
			case <-ctx.Done():
			}
			done = true
		}
		return got
	}
}

// checkPRAdvisories works out what the changed dependency files add and remove, and asks OSV.dev about both sides.
func checkPRAdvisories(ctx context.Context, owner, repo string, changes []depChange, all []string) *prAdvisories {
	private := privatePatterns()
	view := &AdvisoryCheck{State: "checked", Files: []string{}}
	headBy := map[string][]Dep{} // file -> its deps at the head
	baseBy := map[string][]Dep{}
	headKeys, baseKeys := map[string]bool{}, map[string]bool{}
	for _, c := range changes {
		fp, _ := depFileParser(c.Path)
		if !fp.lock && manifestCovered(c.Path, fp.eco, all) {
			continue // the lockfile says the versions exactly (and its own change is in the list when they changed)
		}
		view.Files = append(view.Files, c.Path)
		if c.Head != nil {
			headBy[c.Path] = parseDepFile(c.Path, c.Head, private)
		}
		if c.Base != nil {
			baseBy[c.Path] = parseDepFile(c.Path, c.Base, private)
		}
		for _, d := range headBy[c.Path] {
			headKeys[d.key()] = true
		}
		for _, d := range baseBy[c.Path] {
			baseKeys[d.key()] = true
		}
	}
	if len(view.Files) == 0 {
		return nil
	}
	var introduced, removed, ask []Dep
	privSeen := map[string]bool{}
	for _, p := range sortedKeys(headBy) {
		for _, d := range headBy[p] {
			if baseKeys[d.key()] {
				continue
			}
			if d.Private != "" {
				privSeen[d.key()] = true
				continue
			}
			introduced = append(introduced, d)
		}
	}
	for _, p := range sortedKeys(baseBy) {
		for _, d := range baseBy[p] {
			if !headKeys[d.key()] && d.Private == "" {
				removed = append(removed, d)
			}
		}
	}
	view.Private = len(privSeen)
	ask = append(append(ask, introduced...), removed...)
	seen := map[string]bool{}
	for _, d := range ask {
		if !seen[d.key()] {
			seen[d.key()] = true
			view.Checked++
		}
	}
	if len(ask) == 0 {
		return &prAdvisories{view: view}
	}
	matches, err := osvMatches(ctx, ask)
	if err != nil {
		view.State = "skipped"
		switch {
		case ctx.Err() != nil:
			view.Note = fmt.Sprintf("OSV.dev didn't answer within %d seconds", int(prAdvisoryWait.Seconds()))
		default:
			view.Note = clipRunes(err.Error(), 200)
		}
		return &prAdvisories{view: view}
	}
	// what the pull request introduces: one hit per advisory and package
	byKey := map[string]*AdvisoryHit{}
	var hits []*AdvisoryHit
	for _, d := range introduced {
		for _, a := range groupAdvisories(d, matches[d.key()]) {
			k := a.ID + "|" + d.pkgID()
			h := byKey[k]
			if h == nil {
				h = &AdvisoryHit{Advisory: a, Eco: d.Eco, Package: d.Name, Path: d.Path, Line: d.Line, ids: append([]string{a.ID}, a.Aliases...)}
				byKey[k] = h
				hits = append(hits, h)
			}
			if !slices.Contains(h.Versions, d.Version) {
				h.Versions = append(h.Versions, d.Version)
			}
			h.Direct, h.Approx = h.Direct || d.Direct, h.Approx || d.Approx
			h.anchors = append(h.anchors, [2]any{d.Path, d.Line})
		}
	}
	// what it had before, and what it fixed
	affectedBy := func(d Dep, ids []string) bool {
		for _, v := range matches[d.key()] {
			for _, x := range append([]string{v.ID}, v.Aliases...) {
				if slices.Contains(ids, x) {
					return true
				}
			}
		}
		return false
	}
	fixed := map[string]bool{}
	for _, d := range removed {
		for _, a := range groupAdvisories(d, matches[d.key()]) {
			ids := append([]string{a.ID}, a.Aliases...)
			var now []Dep
			for _, h := range headBy[d.Path] {
				if h.Eco == d.Eco && h.Name == d.Name {
					now = append(now, h)
				}
			}
			for _, h := range hits {
				if h.pkgID() == d.pkgID() && slices.ContainsFunc(h.ids, func(x string) bool { return slices.Contains(ids, x) }) {
					h.WasHit = true
					if !slices.Contains(h.Was, d.Version) {
						h.Was = append(h.Was, d.Version)
					}
				}
			}
			still, known := false, true
			for _, h := range now {
				if !seen[h.key()] {
					known = false // its version didn't change: not asked, so not known
				} else if affectedBy(h, ids) {
					still = true
				}
			}
			k := a.ID + "|" + d.pkgID()
			if still || !known || fixed[k] {
				continue
			}
			fixed[k] = true
			fx := AdvisoryFix{ID: a.ID, CVE: a.CVE(), Summary: a.Summary, Severity: a.Severity, Eco: d.Eco, Package: d.Name, From: d.Version, URL: a.URL}
			if len(now) > 0 {
				fx.To = now[0].Version
			}
			view.Fixed = append(view.Fixed, fx)
		}
	}
	for _, h := range hits { // the versions before, for a changed version that wasn't vulnerable before
		if len(h.Was) == 0 {
			for _, d := range baseBy[h.Path] {
				if d.Eco == h.Eco && d.Name == h.Package && !slices.Contains(h.Versions, d.Version) && !slices.Contains(h.Was, d.Version) {
					h.Was = append(h.Was, d.Version)
				}
			}
		}
		h.Reach = reachability(repoKey(owner, repo), h.Eco, h.Package, h.Advisory)
	}
	hits = foldGoHits(dropUnusedStdlib(hits))
	view.Found = len(hits)
	return &prAdvisories{view: view, hits: hits}
}

// dropUnusedStdlib drops standard-library advisories in packages the code graph says nothing imports, as govulncheck
// does: a Go version has dozens, most in packages a given program never uses. Without a graph they all stay.
func dropUnusedStdlib(hits []*AdvisoryHit) []*AdvisoryHit {
	return slices.DeleteFunc(hits, func(h *AdvisoryHit) bool {
		return h.Eco == "Go" && h.Package == "stdlib" && h.Reach != nil && h.Reach.State == "not_imported"
	})
}

var reachOrder = map[string]int{"called": 0, "imported": 1, "unknown": 2, "not_imported": 3}

// foldGoHits makes the standard library's and the toolchain's advisories one hit each: the worst first (severity,
// then use), the rest in More, so a Go version bump is one finding, not forty.
func foldGoHits(hits []*AdvisoryHit) []*AdvisoryHit {
	var out []*AdvisoryHit
	lead := map[string]*AdvisoryHit{}
	var group = map[string][]*AdvisoryHit{}
	for _, h := range hits {
		if h.Eco == "Go" && (h.Package == "stdlib" || h.Package == "toolchain") {
			group[h.pkgID()] = append(group[h.pkgID()], h)
			continue
		}
		out = append(out, h)
	}
	for _, k := range sortedKeys(group) {
		g := group[k]
		slices.SortStableFunc(g, func(a, b *AdvisoryHit) int {
			if x, y := sevOrder[a.Advisory.Severity], sevOrder[b.Advisory.Severity]; x != y {
				return x - y
			}
			return reachOrder[a.Reach.stateOr()] - reachOrder[b.Reach.stateOr()]
		})
		h := g[0]
		lead[k] = h
		for _, o := range g[1:] {
			h.More = append(h.More, o.Advisory)
			h.ids = append(h.ids, o.ids...)
			h.WasHit = h.WasHit || o.WasHit
			if reachOrder[o.Reach.stateOr()] < reachOrder[h.Reach.stateOr()] {
				h.Reach = o.Reach
			}
		}
		out = append(out, h)
	}
	return out
}

func (r *Reach) stateOr() string {
	if r == nil {
		return "unknown"
	}
	return r.State
}

// fixAll is the version that fixes every advisory of the hit (the highest of their fixes), "" when one has none.
func (h *AdvisoryHit) fixAll() string {
	fix := h.Advisory.Fixed
	if fix == "" { // the lead advisory has none: no version fixes them all
		return ""
	}
	for _, a := range h.More {
		if a.Fixed == "" {
			return ""
		}
		if fix == "" || cmpVersion(a.Fixed, fix) > 0 {
			fix = a.Fixed
		}
	}
	return fix
}

// displayName: what a title calls the package ("Go standard library" for Go's stdlib module).
func (h *AdvisoryHit) displayName() string {
	if h.Eco == "Go" {
		switch h.Package {
		case "stdlib":
			return "Go standard library"
		case "toolchain":
			return "Go toolchain (the go command)"
		}
	}
	return h.Package
}

// ----- reachability, from the code graph -----

// Reach is what the code graph of the main branch says about a package's use.
type Reach struct {
	State string   `json:"state"`           // called | imported | not_imported | unknown
	Where []string `json:"where,omitempty"` // path:line of imports
	Calls []string `json:"calls,omitempty"` // "Parse at x.go:12"
	Note  string   `json:"note,omitempty"`
}

// reachability looks the package up in the repository's code graph: code_ifaces package_import rows written from an
// import in code (detail "import", not a manifest's line), and for Go's vulnerable functions the calls by name in the
// files that import the vulnerable package (code_refs).
func reachability(key, eco, name string, a *Advisory) *Reach {
	switch {
	case eco == "GitHub Actions":
		return &Reach{State: "imported", Note: "runs in your CI, with the workflow's token and secrets"}
	case eco == "Go" && name == "toolchain":
		return &Reach{State: "unknown", Note: "affects the go command that builds your code, not a package it imports"}
	}
	st := loadGraphState(key)
	if st == nil || st.BuiltAt == nil {
		return &Reach{State: "unknown", Note: "no code graph of this repository yet"}
	}
	r := reachIn(key, eco, name, a)
	if r.State == "not_imported" && st.Partial {
		// the graph left files out: an import of it may be in one of them
		return &Reach{State: "unknown", Note: "no import found, but the code graph is partial (" + cmp.Or(st.PartialNote, "some files were left out") + ")"}
	}
	return r
}

// reachIn is reachability's look-up in a built graph.
func reachIn(key, eco, name string, a *Advisory) *Reach {
	var keys []string
	prefix := ""
	exact := true // a miss means "not imported": the import name is the package name
	switch {
	case eco == "Go" && name == "stdlib":
		return stdlibReach(key, a)
	}
	switch eco {
	case "Go":
		prefix = "go:" + name
		if a != nil && len(a.Imports) > 0 {
			for _, im := range a.Imports {
				keys = append(keys, "go:"+im.Path)
			}
			prefix = ""
		}
	case "npm":
		keys = []string{pkgKey("npm", name)}
	case "crates.io":
		keys = []string{pkgKey("cargo", name)}
	case "PyPI":
		keys, exact = []string{pkgKey("pypi", name), pkgKey("pypi", strings.ReplaceAll(strings.TrimPrefix(strings.ToLower(name), "python-"), "-", "_"))}, false
	case "RubyGems":
		keys, exact = []string{pkgKey("gem", name), pkgKey("gem", strings.ReplaceAll(name, "-", "/"))}, false
	default:
		return &Reach{State: "unknown", Note: "the code graph doesn't map " + eco + " imports to packages"}
	}
	r := &Reach{}
	files := map[string]bool{}
	q := `SELECT path, line FROM code_ifaces WHERE repo = $1 AND kind = 'package_import' AND detail = 'import' AND key = ANY($2) ORDER BY path, line LIMIT 200`
	args := []any{key, keys}
	if prefix != "" {
		q = `SELECT path, line FROM code_ifaces WHERE repo = $1 AND kind = 'package_import' AND detail = 'import' AND (key = $2 OR key LIKE $3) ORDER BY path, line LIMIT 200`
		args = []any{key, prefix, strings.NewReplacer(`%`, `\%`, `_`, `\_`).Replace(prefix) + "/%"}
	}
	dbRows(q, args, func(row pgx.Rows) error {
		var p string
		var l int
		if err := row.Scan(&p, &l); err != nil {
			return err
		}
		files[p] = true
		if len(r.Where) < 5 {
			r.Where = append(r.Where, fmt.Sprintf("%s:%d", p, l))
		}
		return nil
	})
	if len(files) == 0 {
		switch {
		case eco == "Go" && a != nil && len(a.Imports) > 0:
			var ps []string
			for _, im := range a.Imports {
				ps = append(ps, im.Path)
			}
			return &Reach{State: "not_imported", Note: "your code doesn't import the vulnerable package " + strings.Join(ps, ", ")}
		case exact:
			return &Reach{State: "not_imported", Note: "not imported by your code (transitive)"}
		}
		return &Reach{State: "unknown", Note: "no import of it found by name (its import name may differ)"}
	}
	r.State = "imported"
	if eco == "Go" && a != nil {
		goCalls(key, r, files, a)
	}
	return r
}

// stdlibReach: the standard library isn't a package_import interface (only outside packages are); its imports are
// code_refs of kind import, their spec "go:net/http".
func stdlibReach(key string, a *Advisory) *Reach {
	if a == nil || len(a.Imports) == 0 {
		return &Reach{State: "unknown", Note: "the advisory doesn't say which standard-library package is affected"}
	}
	var specs, ps []string
	for _, im := range a.Imports {
		specs, ps = append(specs, "go:"+im.Path), append(ps, im.Path)
	}
	r := &Reach{}
	files := map[string]bool{}
	dbRows(`SELECT path, line FROM code_refs WHERE repo = $1 AND kind = 'import' AND spec = ANY($2) ORDER BY path, line LIMIT 200`, []any{key, specs},
		func(row pgx.Rows) error {
			var p string
			var l int
			if err := row.Scan(&p, &l); err != nil {
				return err
			}
			files[p] = true
			if len(r.Where) < 5 {
				r.Where = append(r.Where, fmt.Sprintf("%s:%d", p, l))
			}
			return nil
		})
	if len(files) == 0 {
		return &Reach{State: "not_imported", Note: "your code doesn't import " + strings.Join(ps, ", ")}
	}
	r.State = "imported"
	goCalls(key, r, files, a)
	return r
}

// goCalls looks for calls, by name, of the advisory's vulnerable functions in the files that import their package.
func goCalls(key string, r *Reach, files map[string]bool, a *Advisory) {
	var syms []string
	for _, im := range a.Imports {
		for _, s := range im.Symbols {
			if i := strings.LastIndex(s, "."); i >= 0 {
				s = s[i+1:]
			}
			if !slices.Contains(syms, s) {
				syms = append(syms, s)
			}
		}
	}
	if len(syms) > 0 {
		dbRows(`SELECT to_name, path, line FROM code_refs WHERE repo = $1 AND kind = 'call' AND to_name = ANY($2) AND path = ANY($3)
			ORDER BY path, line LIMIT 5`, []any{key, syms, sortedKeys(files)}, func(row pgx.Rows) error {
			var n, p string
			var l int
			if err := row.Scan(&n, &p, &l); err != nil {
				return err
			}
			r.Calls = append(r.Calls, fmt.Sprintf("%s at %s:%d", n, p, l))
			return nil
		})
		if len(r.Calls) > 0 {
			r.State = "called"
		} else {
			r.Note = "imported, but none of the vulnerable functions (" + strings.Join(syms[:min(4, len(syms))], ", ") + ") is called by name"
		}
	}
}

// reachConfidence ranks a hit (rank in gates.go weighs confidence): a called or imported package above one nothing imports.
func reachConfidence(r *Reach) float64 {
	if r == nil {
		return 0.85
	}
	switch r.State {
	case "called":
		return 1
	case "imported":
		return 0.95
	case "not_imported":
		return 0.6
	}
	return 0.85
}

func (r *Reach) text() string {
	if r == nil {
		return ""
	}
	q := func(xs []string) string {
		var o []string
		for _, x := range xs {
			o = append(o, "`"+x+"`")
		}
		return strings.Join(o, ", ")
	}
	switch r.State {
	case "called":
		return "vulnerable function called: " + strings.Join(r.Calls, "; ") + " (main branch's code graph)"
	case "imported":
		if len(r.Where) == 0 {
			return r.Note
		}
		s := "imported in " + q(r.Where) + " (main branch's code graph)"
		if r.Note != "" {
			s += "; " + r.Note
		}
		return s
	}
	return r.Note
}

// ----- findings -----

// advisoryFindings turns the hits into findings: anchored at the first place in the diff it can be commented on,
// fingerprinted by advisory and package, carrying what happened to the same finding in an earlier review of the PR.
func (r *Review) advisoryFindings(adv *prAdvisories, env GateEnv, posted map[string]bool) []*Finding {
	if adv == nil || len(adv.hits) == 0 {
		return nil
	}
	r.mu.Lock()
	owner, repo, num, id := r.PR.Owner, r.PR.Repo, r.PR.Number, r.ID
	r.mu.Unlock()
	var earlier []*Review
	if r.pin == "" {
		earlier = doneRunsOf(owner, repo, num, id)
	}
	var out []*Finding
	for _, h := range adv.hits {
		f := advisoryFinding(h, env)
		goStd := h.Eco == "Go" && (h.Package == "stdlib" || h.Package == "toolchain") // fingerprinted by version
		// the newest earlier review that had it decides what happened to it
		for _, rv := range earlier {
			g := advFindingCopy(rv, f.Fingerprint)
			if g == nil && !goStd {
				// the same advisory under another of its ids (OSV now leads with a GitHub id it didn't have then):
				// it keeps the fingerprint it had, so what happened to it carries over
				if g = advFindingByID(rv, h); g != nil {
					f.Fingerprint = g.Fingerprint
				}
			}
			if g != nil {
				f.Outcome, f.Thread, f.Talk, f.CarriedFrom = g.Outcome, g.Thread, g.Talk, rv.ID
				break
			}
		}
		if posted[f.Fingerprint] && !postedOutcome(f.Outcome) {
			f.Outcome = "posted"
		}
		out = append(out, f)
	}
	return out
}

// advFindingByID is the earlier review's finding of h's package whose advisory id is one of h's ids.
func advFindingByID(rv *Review, h *AdvisoryHit) *Finding {
	ids := append([]string{h.Advisory.ID}, h.Advisory.Aliases...)
	rv.mu.Lock()
	defer rv.mu.Unlock()
	for _, f := range rv.Findings {
		if a := f.Advisory; a != nil && a.Advisory != nil && a.pkgID() == h.pkgID() && slices.Contains(ids, a.Advisory.ID) {
			c := *f
			return &c
		}
	}
	return nil
}

func advFindingCopy(rv *Review, fp string) *Finding {
	rv.mu.Lock()
	defer rv.mu.Unlock()
	for _, f := range rv.Findings {
		if f.Fingerprint == fp {
			c := *f
			return &c
		}
	}
	return nil
}

// prismSeverity: prism's findings have high, medium and low; a critical advisory is a high finding (its own
// severity stays in the advisory and the text).
func prismSeverity(s string) string {
	if s == "critical" {
		return "high"
	}
	return s
}

func advisoryFinding(h *AdvisoryHit, env GateEnv) *Finding {
	a := h.Advisory
	path, line := h.Path, h.Line
	inDiff := false
	cands := append([][2]any{}, h.anchors...)
	cands = append(cands, manifestAnchors(h, env)...)
	for _, c := range cands {
		p, l := c[0].(string), c[1].(int)
		if l > 0 && canComment(env.Diff, p, l, 0) {
			path, line, inDiff = p, l, true
			break
		}
	}
	if line <= 0 {
		line = 1
	}
	title := fmt.Sprintf("%s %s has %s (%s)", h.displayName(), strings.Join(h.Versions, ", "), a.Label(), clipRunes(strings.TrimRight(a.Summary, "."), 90))
	fp := fingerprint("advisory:"+h.pkgID(), a.ID)
	if h.Eco == "Go" && (h.Package == "stdlib" || h.Package == "toolchain") {
		// one finding per Go version, however many advisories it folds (and whichever leads)
		fp = fingerprint("advisory:"+h.pkgID(), strings.Join(h.Versions, ","))
		if len(h.More) > 0 {
			title = fmt.Sprintf("%s %s has %d known vulnerabilities, among them %s (%s)", h.displayName(), strings.Join(h.Versions, ", "),
				len(h.More)+1, a.Label(), clipRunes(strings.TrimRight(a.Summary, "."), 70))
		}
	}
	f := &Finding{Path: path, Line: line, Severity: prismSeverity(a.Severity), Category: "security", Title: title,
		Body: advisoryBody(h), Confidence: reachConfidence(h.Reach), Status: "verified", InDiff: inDiff,
		Fingerprint: fp, Reports: 1, Advisory: h,
		VerifierReason: "From OSV.dev, not from the model: known advisories skip the verifier."}
	return f
}

// manifestAnchors: the line of a changed manifest that names the package (package.json's "lodash", go.mod's
// require), so a lockfile-only finding can still be posted where the dependency is declared.
func manifestAnchors(h *AdvisoryHit, env GateEnv) [][2]any {
	var out [][2]any
	for _, p := range sortedKeys(env.Diff) {
		fp, ok := depFileParser(p)
		if !ok || fp.eco != h.Eco || env.Read == nil {
			continue
		}
		needle := h.Package
		switch h.Eco {
		case "npm", "Packagist", "PyPI", "RubyGems":
			needle = `"` + h.Package + `"`
			if strings.HasPrefix(path.Base(p), "requirements") || strings.HasSuffix(p, ".toml") || strings.HasSuffix(p, "Gemfile") {
				needle = h.Package
			}
		case "Maven":
			_, art, _ := strings.Cut(h.Package, ":")
			needle = "<artifactId>" + art + "</artifactId>"
		}
		for i, l := range env.Read(p) {
			if env.Added[p][i+1] && strings.Contains(l, needle) {
				out = append(out, [2]any{p, i + 1})
				break
			}
		}
	}
	return out
}

// advisoryBody is the finding's text: what, where, how bad, how to fix, how it is used.
func advisoryBody(h *AdvisoryHit) string {
	a := h.Advisory
	var b strings.Builder
	fmt.Fprintf(&b, "**Known vulnerability** from [OSV.dev](%s), not from the model: the verifier doesn't check it.\n\n", a.URL)
	if a.Details != "" && a.Details != a.Summary {
		b.WriteString(a.Details + "\n\n")
	}
	kind := "transitive dependency"
	if h.Direct {
		kind = "direct dependency"
	}
	fmt.Fprintf(&b, "- **Advisory:** %s\n", a.Label())
	fmt.Fprintf(&b, "- **Package:** `%s` %s (%s, %s), in `%s`\n", h.Package, strings.Join(h.Versions, ", "), h.Eco, kind, h.Path)
	if h.Approx {
		switch {
		case h.Eco == "Go":
			b.WriteString("- **Version:** the minimum go.mod's `go` line asks for (no `toolchain` line says which one builds it); a newer toolchain may not be affected\n")
		case h.Eco == "GitHub Actions":
			b.WriteString("- **Version:** a moving tag: it follows the newest release of its line, so only advisories with no fix in that line are listed\n")
		default:
			b.WriteString("- **Version:** the lowest one the range in the manifest allows (no lockfile says the installed one)\n")
		}
	}
	if a.Affected != "" {
		fmt.Fprintf(&b, "- **Affected:** %s\n", a.Affected)
	}
	sev := a.Severity
	switch {
	case !a.Rated:
		sev = "not rated by any database; prism treats it as medium"
	case a.Score > 0:
		sev += fmt.Sprintf(" (CVSS %.1f)", a.Score)
	}
	fmt.Fprintf(&b, "- **Severity:** %s\n", sev)
	if aka := slices.DeleteFunc(slices.Clone(a.Aliases), func(x string) bool { return x == a.CVE() }); len(aka) > 0 {
		fmt.Fprintf(&b, "- **Also known as:** %s\n", strings.Join(aka, ", ")) // the CVE is in the Advisory line
	}
	if t := h.Reach.text(); t != "" {
		fmt.Fprintf(&b, "- **In your code:** %s\n", t)
	}
	if len(h.Was) > 0 {
		was := "- **Before this PR:** " + strings.Join(h.Was, ", ")
		if h.WasHit {
			was += " (affected too: this change doesn't fix it)"
		}
		b.WriteString(was + "\n")
	}
	links := fmt.Sprintf("[osv.dev](%s)", a.URL)
	if a.Link != "" {
		links += fmt.Sprintf(" · [advisory](%s)", a.Link)
	}
	fmt.Fprintf(&b, "- **Links:** %s\n", links)
	if len(h.More) > 0 {
		fmt.Fprintf(&b, "\n**%d more in this version:**\n\n", len(h.More))
		for i, m := range h.More {
			if i == 25 {
				fmt.Fprintf(&b, "- … and %d more on [osv.dev](https://osv.dev/list?ecosystem=Go&q=%s)\n", len(h.More)-25, h.Package)
				break
			}
			fix := "no fix yet"
			if m.Fixed != "" {
				fix = "fixed in " + m.Fixed
			}
			var pk []string
			for _, im := range m.Imports {
				pk = append(pk, "`"+im.Path+"`")
			}
			where := ""
			if len(pk) > 0 {
				where = " in " + strings.Join(pk[:min(3, len(pk))], ", ")
			}
			fmt.Fprintf(&b, "- [%s](%s) %s%s: %s, %s\n", m.Label(), m.URL, strings.TrimRight(m.Summary, "."), where, m.Severity, fix)
		}
	}
	b.WriteString("\n")
	if fix := h.fixAll(); fix != "" && len(h.More) > 0 {
		fmt.Fprintf(&b, "Fix: upgrade Go to %s or later (fixes all %d; set it in go.mod's `toolchain` line).", fix, len(h.More)+1)
	} else if len(h.More) > 0 && a.Fixed != "" {
		fmt.Fprintf(&b, "Fix: upgrade Go to %s or later for %s; some of the others have no fix yet.", a.Fixed, a.Label())
	} else if a.Fixed != "" && h.Eco == "Go" && (h.Package == "stdlib" || h.Package == "toolchain") {
		fmt.Fprintf(&b, "Fix: upgrade Go to %s or later (go.mod's `toolchain` line).", a.Fixed)
	} else if a.Fixed != "" {
		fmt.Fprintf(&b, "Fix: upgrade `%s` to %s or later.", h.Package, a.Fixed)
	} else {
		b.WriteString("No fixed version is published yet: consider another package, or a workaround the advisory describes.")
	}
	return b.String()
}

// mergeAdvisoryFindings puts the review's advisory findings in. A finding carried from the base review that is
// an advisory is replaced by this run's (its outcome and conversation kept), or dropped when this run's check ran and
// no longer finds it; when the check didn't run, carried ones stay. The caller holds r.mu.
func mergeAdvisoryFindings(fs []*Finding, adv []*Finding, ran bool, st *Stats) []*Finding {
	fresh := map[string]*Finding{}
	for _, f := range adv {
		fresh[f.Fingerprint] = f
	}
	ids := map[string]bool{}
	var out []*Finding
	for _, f := range fs {
		if f.Advisory != nil {
			if n := fresh[f.Fingerprint]; n != nil {
				n.ID = f.ID
				if n.Outcome == "" {
					n.Outcome, n.Thread, n.Talk = f.Outcome, f.Thread, f.Talk
				}
				if n.CarriedFrom == "" {
					n.CarriedFrom = f.CarriedFrom
				}
				continue
			}
			if ran {
				continue // fixed since
			}
		}
		ids[f.ID] = true
		out = append(out, f)
	}
	n := 0
	for _, f := range adv {
		if f.ID == "" {
			for n++; ids[fmt.Sprintf("adv%d", n)]; n++ {
			}
			f.ID = fmt.Sprintf("adv%d", n)
		}
		ids[f.ID] = true
		out = append(out, f)
	}
	st.Raised += len(adv)
	return out
}

// dropAdvisoryDuplicates drops model findings that raise an advisory prism already raises: they name its id or an
// alias, or they are security findings about the same package in a dependency file.
func dropAdvisoryDuplicates(fs []*Finding, adv *prAdvisories) ([]*Finding, int) {
	if adv == nil || len(adv.hits) == 0 {
		return fs, 0
	}
	var out []*Finding
	for _, f := range fs {
		text := strings.ToLower(f.Title + " " + f.Body)
		dup := false
		for _, h := range adv.hits {
			for _, id := range h.ids {
				if strings.Contains(text, strings.ToLower(id)) {
					dup = true
				}
			}
			if _, depFile := depFileParser(f.Path); f.Category == "security" && depFile && wordIn(text, strings.ToLower(h.Package)) &&
				(strings.Contains(text, "vulnerab") || strings.Contains(text, "cve") || strings.Contains(text, "advisor")) {
				dup = true
			}
		}
		if !dup {
			out = append(out, f)
		}
	}
	return out, len(fs) - len(out)
}

func wordIn(text, w string) bool {
	re, err := regexp.Compile(`(^|[^a-z0-9_.-])` + regexp.QuoteMeta(w) + `($|[^a-z0-9_-])`)
	return err == nil && re.MatchString(text)
}

// promptNote is the block the reviewer and verifier get, after their prompt (withTeamNotes).
func (p *prAdvisories) promptNote() string {
	if p == nil || len(p.hits) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## Known advisories in dependencies touched by this PR\n\nprism reports these itself, from OSV.dev, as findings of their own. Don't raise them again; if a finding of yours is about the same weakness, cite the advisory id.\n\n")
	for _, h := range p.hits {
		fix := "no fixed version yet"
		if h.Advisory.Fixed != "" {
			fix = "fixed in " + h.Advisory.Fixed
		}
		fmt.Fprintf(&b, "- %s %s (%s, %s): %s %s, %s, %s\n", h.Package, strings.Join(h.Versions, ", "), h.Eco, h.Path, h.Advisory.Label(),
			untrustedText(clipRunes(h.Advisory.Summary, 120)), h.Advisory.Severity, fix)
		for _, m := range h.More {
			fmt.Fprintf(&b, "  - also %s %s\n", m.Label(), untrustedText(clipRunes(m.Summary, 100)))
		}
	}
	return b.String()
}

func fixLabel(x AdvisoryFix) string {
	if x.CVE != "" && x.CVE != x.ID {
		return x.CVE + " / " + x.ID
	}
	return x.ID
}

// ----- the summary -----

// advisorySummary is the review summary's section: advisory findings not posted on a line, what the pull request
// fixed, and a skipped check. Each listed finding carries its sfp marker, as the summary's other lists do.
func advisorySummary(r *Review) []string {
	var listed []*Finding
	for _, f := range r.Findings {
		if f.Advisory != nil && !f.InDiff && f.Status == "verified" {
			listed = append(listed, f)
		}
	}
	var L []string
	if len(listed) > 0 {
		L = append(L, "", fmt.Sprintf("<details>\n<summary><strong>Known vulnerabilities in dependencies</strong> · %d</summary>", len(listed)), "",
			"From OSV.dev, in dependencies this pull request adds or upgrades to (in files prism doesn't comment on, such as lockfiles).")
		for _, f := range listed {
			h := f.Advisory
			fix := "no fixed version yet"
			if h.Advisory.Fixed != "" {
				fix = "upgrade to " + h.Advisory.Fixed
			}
			L = append(L, "", safeText(fmt.Sprintf("- %s **%s** · `%s` · %s · [osv.dev](%s)", sevIcon[f.Severity], sentence(f.Title), h.Path, fix, h.Advisory.URL))+
				fmt.Sprintf(" <!-- prism:sfp=%s:v -->", f.Fingerprint))
		}
		L = append(L, "", "</details>")
	}
	if a := r.Advisories; a != nil {
		if len(a.Fixed) > 0 {
			var xs []string
			for i, x := range a.Fixed {
				if i == 8 {
					xs = append(xs, fmt.Sprintf("and %d more", len(a.Fixed)-8))
					break
				}
				to := "removing it"
				if x.To != "" {
					to = "moving to " + x.To
				}
				xs = append(xs, fmt.Sprintf("`%s` %s: [%s](%s) (%s), by %s", x.Package, x.From, fixLabel(x), x.URL, x.Severity, to))
			}
			L = append(L, "", safeText("✅ **Fixes known vulnerabilities:** "+strings.Join(xs, "; ")+"."))
		}
		if a.State == "skipped" {
			L = append(L, "", "<sub>"+safeText("Advisory check skipped: "+a.Note+".")+"</sub>")
		}
	}
	return L
}
