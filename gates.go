package main

// Everything between the review pass and the human is deterministic Go: merge, gates, the verdict rule and ranking.
// postProcess chains them so a saved raw review plus saved verdicts can be replayed without Claude.

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Verdict is one verifier's ruling on a finding, as the verifier returns it plus the fields prism sets.
type Verdict struct {
	Reason        string  `json:"reason"`
	Checks        *Checks `json:"checks,omitempty"`
	Verdict       string  `json:"verdict"`
	Confidence    float64 `json:"confidence"`
	SuggestionOK  *bool   `json:"suggestion_ok,omitempty"`
	CorrectedLine int     `json:"corrected_line,omitempty"`
	Severity      string  `json:"severity,omitempty"`
	Flow          *struct {
		BrokenAt    int    `json:"broken_at"`
		WrongEnd    string `json:"wrong_end"`
		CatalogNote string `json:"catalog_note"`
	} `json:"flow,omitempty"`
	Lens       string `json:"lens,omitempty"`        // set by prism
	Error      string `json:"error,omitempty"`       // set by prism when the verifier run failed
	ErrorClass string `json:"error_class,omitempty"` // usage_limit | max_turns | ...
}

type GateEnv struct {
	Tree      string
	Read      func(path string) []string // PR-head lines; nil when the file doesn't exist
	ReadBase  func(path string) []string // merge-base lines
	Diff      map[string]map[int]int     // commentable lines (canComment)
	Added     map[string]map[int]bool    // new-side lines this PR added
	Removed   map[string]map[int]bool    // old-side lines this PR removed
	Catalog   []Fact
	PostedFPs map[string]bool        // prism fp markers already on GitHub
	Previous  map[string]prevFinding // earlier prism runs of this PR
	KeepCats  map[string]bool        // noise categories the repo asked to keep
	Preset    Preset
	Priors    map[string]CategoryStat // per-category post rates from the user's decisions (slice 2)
	Dismissed []Decision              // the repo's past dismissals, for the similarity gate
	Related   map[string]string       // lowercased owner/name -> read-only checkout of a linked repository
}

func relatedDirsOf(env GateEnv) []string {
	var ds []string
	for _, k := range sortedKeys(env.Related) {
		ds = append(ds, env.Related[k])
	}
	return ds
}

func newGateEnv(tree, mergeBase string, files []*DiffFile, cat []Fact, p Preset) GateEnv {
	var mu sync.Mutex // verifiers call these concurrently
	head, baseCache := map[string][]string{}, map[string][]string{}
	env := GateEnv{Tree: tree, Diff: commentable(files), Added: map[string]map[int]bool{}, Removed: map[string]map[int]bool{}, Catalog: cat, Preset: p}
	env.Read = func(p string) []string {
		mu.Lock()
		defer mu.Unlock()
		if l, ok := head[p]; ok {
			return l
		}
		var l []string
		if b, err := readInTree(tree, p); err == nil { // paths come from the model and the PR: stay inside the tree
			l = strings.Split(string(b), "\n")
		}
		head[p] = l
		return l
	}
	env.ReadBase = func(p string) []string {
		mu.Lock()
		defer mu.Unlock()
		if l, ok := baseCache[p]; ok {
			return l
		}
		var l []string
		if mergeBase != "" && !strings.Contains(p, "..") {
			if s, err := git(tree, "show", mergeBase+":"+p); err == nil {
				l = strings.Split(s, "\n")
			}
		}
		baseCache[p] = l
		return l
	}
	for _, f := range files {
		env.Added[f.Path], env.Removed[f.Path] = map[int]bool{}, map[int]bool{}
		old := f.Path
		if f.OldPath != "" {
			old = f.OldPath
			env.Removed[old] = map[int]bool{}
		}
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				switch l.T {
				case "+":
					env.Added[f.Path][l.N] = true
				case "-":
					env.Removed[old][l.O] = true
				}
			}
		}
	}
	return env
}

// resolveInTree returns the full path of a worktree file after following symlinks, or an error when it leaves the
// worktree. A PR can add a symlink such as x.js -> ../../../claude-token; the resolved path must still be inside the
// tree, or the file's contents would reach a verifier prompt (and from there a posted comment).
func resolveInTree(tree, p string) (string, error) {
	root, err := filepath.EvalSymlinks(tree)
	if err != nil {
		return "", err
	}
	full, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(p)))
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(root, full); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path leaves the worktree")
	}
	return full, nil
}

// readInTree reads a worktree file without leaving the worktree (resolveInTree).
func readInTree(tree, p string) ([]byte, error) {
	full, err := resolveInTree(tree, p)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(full)
}

func toFindings(raw rawReview, tree string, env GateEnv) []*Finding {
	out := make([]*Finding, 0, len(raw.Findings))
	for i, f := range raw.Findings {
		path := normPath(tree, f.Path)
		start := f.StartLine
		if start >= f.Line {
			start = 0
		}
		ev := make([]Evidence, 0, len(f.Evidence))
		for _, e := range f.Evidence {
			e.Path = normPath(tree, e.Path)
			ev = append(ev, e)
		}
		repos := rawCrossRepos(f)
		ev = thisSideEvidence(ev, repos)
		nf := &Finding{ID: fmt.Sprintf("f%d", i+1), Path: path, Line: f.Line, StartLine: start, Severity: f.Severity, Category: f.Category,
			Title: f.Title, Body: f.Body, Suggestion: f.Suggestion, Confidence: f.Confidence, Status: "pending",
			Fingerprint: fingerprint(path, f.Title), Evidence: ev, Repos: repos, Flow: f.Flow, Reports: 1}
		if len(repos) > 0 {
			nf.Repo = repos[0].Repo
		}
		nf.InDiff = nf.Repo == "" && canComment(env.Diff, path, f.Line, start)
		if len(nf.Evidence) == 0 {
			nf.Evidence = nil
		}
		out = append(out, nf)
	}
	return out
}

// ---- [D] merge ----

var wordRe = regexp.MustCompile(`[a-z0-9_]+`)

func jaccard(a, b string) float64 {
	wa, wb := map[string]bool{}, map[string]bool{}
	for _, w := range wordRe.FindAllString(strings.ToLower(a), -1) {
		wa[w] = true
	}
	for _, w := range wordRe.FindAllString(strings.ToLower(b), -1) {
		wb[w] = true
	}
	inter := 0
	for w := range wa {
		if wb[w] {
			inter++
		}
	}
	if u := len(wa) + len(wb) - inter; u > 0 {
		return float64(inter) / float64(u)
	}
	return 0
}

// duplicate: same file and category, and the same fingerprint or ranges within ±3 lines with similar words.
// The category requirement stops "null user" and "user error" on adjacent lines from merging two different bugs.
func duplicate(a, b *Finding) bool {
	if a.Path != b.Path || a.Category != b.Category {
		return false
	}
	if a.Fingerprint == b.Fingerprint {
		return true
	}
	lo := func(f *Finding) int {
		if f.StartLine > 0 {
			return f.StartLine
		}
		return f.Line
	}
	near := lo(a) <= b.Line+3 && lo(b) <= a.Line+3
	return near && jaccard(a.Title+" "+a.Body, b.Title+" "+b.Body) >= 0.3
}

// mergeFindings folds duplicates into the first one seen. alias maps a merged-away ID to the survivor.
func mergeFindings(fs []*Finding) ([]*Finding, map[string]string) {
	alias := map[string]string{}
	var out []*Finding
	for _, f := range fs {
		var into *Finding
		for _, g := range out {
			if duplicate(g, f) {
				into = g
				break
			}
		}
		if into == nil {
			out = append(out, f)
			continue
		}
		alias[f.ID] = into.ID
		into.Reports++
		if sevRank[f.Severity] < sevRank[into.Severity] {
			into.Severity = f.Severity
		}
		into.Confidence = max(into.Confidence, f.Confidence)
		into.Evidence = append(into.Evidence, f.Evidence...)
		if into.Flow == nil {
			into.Flow = f.Flow
		}
		if into.Suggestion == "" && into.Line == f.Line && into.StartLine == f.StartLine { // it replaces exactly its own range
			into.Suggestion = f.Suggestion
		}
		if !strings.EqualFold(strings.TrimSpace(f.Title), strings.TrimSpace(into.Title)) {
			into.Body = strings.TrimSpace(into.Body) + "\n\nAlso reported as: " + f.Title
		}
	}
	if out == nil {
		out = []*Finding{}
	}
	return out, alias
}

// ---- [E] gates ----

var (
	testPath   = regexp.MustCompile(`(?i)(^|/)(test|tests|__tests__|spec|specs)/|\.(test|spec)\.[a-z]+$|_test\.(go|py)$`)
	securityEx = []struct {
		title    *regexp.Regexp // the finding is about it (a missing rate limit, not a bug in a rate limiter)
		body     *regexp.Regexp // or, below high and with no data flow shown, its harm is only guessed at or its fix is a wish
		concrete *regexp.Regexp // a failure it names: with a changed line and untrusted input, the verifier decides
		reason   string
	}{
		{regexp.MustCompile(`(?i)\bredos\b|catastrophic backtracking|regular expression denial`), nil, failureRe, "ReDoS"},
		{regexp.MustCompile(`(?i)denial[ -]of[ -]service|\bdos\b|resource exhaustion`),
			regexp.MustCompile(`(?i)\b(could|may|might|possibl[ey]|potential(ly)?|risks?)\b[^.\n]{0,80}(denial[ -]of[ -]service|\bdos\b|resource exhaustion)`),
			failureRe, "denial of service / resource exhaustion"},
		{regexp.MustCompile(`(?i)\b(no|missing|lacks?|lacking|without|add|needs?|unlimited)\b[^.\n]{0,60}rate[ -]?limit|rate[ -]?limit\w*[^.\n]{0,40}\b(missing|absent|needed)\b|^rate[ -]?limiting\b`),
			regexp.MustCompile(`(?im)(^\W*|[.:]\s+|\b(consider|should)\s+)(add|apply|enforce|implement|introduce|adding)\b[^.\n]{0,40}rate[ -]?limit`),
			regexp.MustCompile(`(?i)\b(bypass|evad|spoof|forg|circumvent|remov|disabl|no longer)[^.\n]{0,60}rate[ -]?limit|rate[ -]?limit[^.\n]{0,60}\b(bypass|evad|spoof|forg|circumvent|remov|disabl|no longer)`),
			"generic rate limiting"},
	}
	failureRe    = regexp.MustCompile(`(?i)\b(crash|panic|uncaught|unhandled|throws?\b|infinite (loop|recursion)|backtrack|quadratic|exponential)|\bO\(n|(block|stall)\w* the (event loop|process|server)`)
	untrustedRe  = regexp.MustCompile(`(?i)\b(attacker|untrusted|unauthenticated|malicious|crafted|remote client|(user|client|caller)[- ](controlled|supplied|provided)|request (header|body|param\w*|path|url)|req(uest)?\.(query|body|params|headers))`)
	openRedirect = regexp.MustCompile(`(?i)open redirect`)
	userTarget   = regexp.MustCompile(`(?i)user[- ]controlled|req\.(query|body|params)|query param|attacker`)
	keepCatRe    = regexp.MustCompile(`(?i)\b(report|flag|raise)\b[^\n]*?\b(tests?|conventions?|over-?engineering|maintainability)\b`)
	negationRe   = regexp.MustCompile(`(?i)\b(never|don't|do not|no need to|avoid|not)\b`)
	noiseCats    = set("tests", "convention", "overengineering", "maintainability")
)

// citesChange: the finding cites code this PR added or removed, or its anchor is on an added line (which counts even
// when the quotes are context lines).
func citesChange(f *Finding, env GateEnv) bool {
	if slices.ContainsFunc(f.Evidence, env.changedLine) {
		return true
	}
	for n := max(cmp.Or(f.StartLine, f.Line), 1); n <= f.Line; n++ {
		if env.Added[f.Path][n] {
			return true
		}
	}
	return false
}

// excluded is E2. The regex classes come from claude-code-security-review and apply to security findings only:
// an infinite loop in a single-threaded Node server is a real reliability bug, not "DoS". They stop hardening wishes
// and guesses, never a finding for a word it mentions in passing, nor one that shows a concrete failure untrusted
// input reaches through code this PR changed: the verifier judges those.
func excluded(f *Finding, env GateEnv) string {
	p := strings.ToLower(f.Path)
	switch {
	case strings.HasSuffix(p, ".md"):
		return "documentation file"
	case testPath.MatchString(f.Path) && f.Category != "tests":
		return "test file"
	case f.Category != "security":
		return ""
	}
	text := f.Title + " " + f.Body
	grounded := citesChange(f, env) && (f.Flow != nil && f.Flow.Family == "integrity" || untrustedRe.MatchString(text))
	for _, x := range securityEx {
		about := x.title.MatchString(f.Title) || x.body != nil && f.Severity != "high" && f.Flow == nil && x.body.MatchString(f.Body)
		if about && !(grounded && x.concrete.MatchString(text)) {
			return x.reason
		}
	}
	if openRedirect.MatchString(text) && !userTarget.MatchString(text) {
		return "open redirect without a user-controlled target"
	}
	return ""
}

// keptFromDecisions: the low-value kinds of finding a person posted against prism's judgement (one it didn't verify;
// prism posts only verified ones by itself). The team wants them in this repository, so they are verified and can be
// posted like any other. Only a post that still stands counts: posted, edited and posted, or fixed since. prism's own
// posts don't (they would keep the category kept by themselves), nor do comments prism conceded, a person bypassed,
// or that were resolved unfixed, disputed or merged untouched.
func keptFromDecisions(ds []Decision) map[string]bool {
	out := map[string]bool{}
	for _, d := range ds {
		person := d.Status != "verified" && (d.Outcome == "posted" || d.Outcome == "posted_edited" || d.Outcome == "addressed")
		if person && d.Severity == "low" && noiseCats[d.Category] {
			out[d.Category] = true
		}
	}
	return out
}

// keptCategories: a repo instruction or learning that asks to report a noise category turns E3 off for it.
func keptCategories(text string) map[string]bool {
	out := map[string]bool{}
	for pos := 0; pos < len(text); {
		m := keepCatRe.FindStringSubmatchIndex(text[pos:])
		if m == nil {
			break
		}
		for k := range m {
			m[k] += pos
		}
		// "Do not report convention issues" / "Never flag a test ..." forbid the category: they must not keep it.
		// Resume right after the verb, so "do not report naming; always flag missing tests" still keeps tests.
		from := strings.LastIndexAny(text[:m[0]], ".;!?\n") + 1
		if negationRe.MatchString(text[from:m[3]]) {
			pos = m[3]
			continue
		}
		pos = m[1]
		switch w := strings.ToLower(text[m[4]:m[5]]); {
		case strings.HasPrefix(w, "test"):
			out["tests"] = true
		case strings.HasPrefix(w, "convention"):
			out["convention"] = true
		case strings.HasPrefix(w, "over"):
			out["overengineering"] = true
		default:
			out["maintainability"] = true
		}
	}
	return out
}

func (env GateEnv) changedLine(ev Evidence) bool {
	if ev.Side == "base" {
		return env.Removed[ev.Path][ev.Line]
	}
	return env.Added[ev.Path][ev.Line]
}

// alreadyRaised: found again at this head, and prism's comment about it is already on the PR (still a problem).
const alreadyRaised = "Already raised on this PR by an earlier prism review."

// removedReason starts the reason of a finding found again whose comment was deleted on the PR; postedReason that of
// one prism posted whose comment is no longer there, before the poll recorded the deletion.
const removedReason, postedReason = "Removed on the pull request by ", "Already posted in review "

// raisedEarlier: f was skipped because prism raised it at an earlier head, whether or not its comment is still on the
// PR. A copy carried over keeps the reason, with a note after it.
func raisedEarlier(f *Finding) bool {
	return f.Status == "skipped" && (strings.HasPrefix(f.VerifierReason, alreadyRaised) || strings.HasPrefix(f.VerifierReason, removedReason) ||
		strings.HasPrefix(f.VerifierReason, postedReason))
}

// sameSpotLines is how far apart (in lines) a finding may be from an earlier one and still be taken for it.
const sameSpotLines = 3

// sameSpot: f, at this head, is the earlier finding p: the same category, and within sameSpotLines of p's line, or
// one of f's anchor lines reads as code p cited (the code moved since p's head). An earlier entry with no category
// (an old stored run) is matched on the spot alone.
func sameSpot(f *Finding, p prevFinding, env GateEnv) bool {
	if p.Category != "" && f.Category != p.Category {
		return false
	}
	if d := f.Line - p.Line; d >= -sameSpotLines && d <= sameSpotLines {
		return true
	}
	if len(p.Codes) == 0 || env.Read == nil {
		return false
	}
	lines := env.Read(f.Path)
	for l := max(1, cmp.Or(f.StartLine, f.Line)); l <= f.Line && l <= len(lines); l++ {
		if c := strings.TrimSpace(lines[l-1]); c != "" && slices.Contains(p.Codes, c) {
			return true
		}
	}
	return false
}

// gate runs [D]-against-history and E1-E7 in order (each one saves verifier calls) and returns what to verify,
// highest severity first, capped by the preset. Gated findings get a status and a reason, and are never dropped.
func gate(fs []*Finding, env GateEnv, st *Stats) []*Finding {
	stop := func(f *Finding, status, reason string) {
		f.Status, f.VerifierReason = status, reason
		st.Gated++
	}
	var verify []*Finding
	for _, f := range fs {
		if p, ok := env.Previous[f.Fingerprint]; env.PostedFPs[f.Fingerprint] && (!ok || sameSpot(f, p, env)) {
			stop(f, "skipped", alreadyRaised)
			continue
		}
		if p, ok := env.Previous[f.Fingerprint]; ok && p.Status == "removed" && (p.Removed == nil || p.Removed.Team || sameSpot(f, p, env)) {
			// a person deleted prism's comment for it: never posted again here. One the team didn't delete, found at
			// another spot, is verified first: the gate counts it only when it holds (keepRemoved marks it)
			stop(f, "skipped", fmt.Sprintf(removedReason+"%s (review %s).", p.Removed.who(), p.Review))
			f.Removed, f.Selected = p.Removed, false
			continue
		}
		// a fingerprint is a path and a title: the same title elsewhere in the file, or in another category, is a new
		// finding, verified like any other
		if p, ok := env.Previous[f.Fingerprint]; ok && (p.Status == "refuted" || p.Status == "posted" || setAsideOutcome(p.Status)) && sameSpot(f, p, env) {
			stop(f, "skipped", fmt.Sprintf("Already %s in review %s.", p.Status, p.Review))
			if setAsideOutcome(p.Status) { // a person set it aside: this copy carries their decision, so nothing offers or posts it
				f.Outcome, f.Bypassed, f.Selected = p.Status, p.Bypassed, false
			}
			continue
		}
		// E1: the cited file and code must exist (head, else the merge base for removed code). A cross-repo finding
		// shows both sides: its own lines here, and each counterpart in the other repository's checkout (xrepo.go).
		if f.Repo == "" {
			if env.Read(f.Path) == nil && env.ReadBase(f.Path) == nil {
				stop(f, "uncertain", "Cited file not found in the checkout.")
				continue
			}
			if len(f.Evidence) > 0 && !checkEvidence(f, env) {
				stop(f, "uncertain", "Cited code not found at the given lines: not verified.")
				continue
			}
		} else if why := checkCrossRepo(f, env); why != "" {
			stop(f, "skipped", why)
			continue
		}
		if why := excluded(f, env); why != "" { // E2
			stop(f, "skipped", "Excluded: "+why+".")
			continue
		}
		if f.Severity == "low" && noiseCats[f.Category] && !env.KeepCats[f.Category] { // E3
			stop(f, "skipped", "Low-value category (not verified).")
			continue
		}
		if n := similarDismissals(f, env.Dismissed); n >= 2 && !protectedLesson(f) { // saves verifier spend on repeat noise; security and data findings and high bugs are always verified (a member can't teach them away)
			stop(f, "skipped", fmt.Sprintf("Matches %d past dismissals in this repo (not verified).", n))
			continue
		}
		checkSuggestion(f, env) // E4
		changed := false
		if f.Flow != nil && f.Repo == "" { // E5
			c := checkFlow(env.Read, f.Flow, func(p string, n int) bool { return env.Added[p][n] }, env.Catalog)
			if c.Failures >= 2 {
				stop(f, "skipped", "Path evidence doesn't match the code: "+strings.Join(c.Notes, "; ")+".")
				continue
			}
			if c.Allowed != "" {
				stop(f, "skipped", "Allowed flow ("+c.Allowed+").")
				continue
			}
			f.gateNote = strings.Join(c.Notes, "\n")
			changed = c.Changed
		}
		changed = changed || citesChange(f, env)
		if f.Repo == "" && !changed && (f.Flow != nil || len(f.Evidence) > 0) { // E6
			f.Bucket = "pre_existing"
			if f.Severity == "high" {
				stop(f, "uncertain", "Pre-existing: nothing this PR changed is in the cited evidence. Kept for your call because it is high severity.")
			} else {
				stop(f, "skipped", "Pre-existing: not caused by this PR.")
			}
			continue
		}
		if f.Confidence < 0.3 || (f.Severity == "low" && f.Confidence < 0.6) { // E7
			f.Status, f.VerifierReason = "skipped", fmt.Sprintf("Not verified: confidence %.2f is below the bar.", f.Confidence)
			st.LowConfidence++
			continue
		}
		verify = append(verify, f)
	}
	sort.SliceStable(verify, func(i, j int) bool {
		if sevRank[verify[i].Severity] != sevRank[verify[j].Severity] {
			return sevRank[verify[i].Severity] < sevRank[verify[j].Severity]
		}
		return verify[i].Confidence > verify[j].Confidence
	})
	return verify
}

// checkEvidence is E1: each quoted line must be at its line or within ±5 (then re-anchored), on the head side or,
// for removed code, on the merge-base side. It moves the finding's anchor with its evidence.
func checkEvidence(f *Finding, env GateEnv) bool {
	matched := 0
	for i := range f.Evidence {
		ev := &f.Evidence[i]
		if n, ok := findLine(env.Read(ev.Path), ev.Code, ev.Line, 5); ok {
			if ev.Path == f.Path && ev.Line == f.Line && n != f.Line {
				d := n - f.Line
				f.Line += d
				if f.StartLine > 0 {
					f.StartLine += d
				}
				f.InDiff = f.Repo == "" && canComment(env.Diff, f.Path, f.Line, f.StartLine)
			}
			ev.Line, ev.Side = n, ""
			matched++
		} else if n, ok := findLine(env.ReadBase(ev.Path), ev.Code, ev.Line, 5); ok {
			ev.Line, ev.Side = n, "base"
			matched++
		}
	}
	return matched > 0
}

// checkSuggestion is E4: a suggestion that changes nothing or spans far more than the range is dropped.
func checkSuggestion(f *Finding, env GateEnv) {
	if f.Suggestion == "" {
		return
	}
	start := f.StartLine
	if start == 0 {
		start = f.Line
	}
	lines := env.Read(f.Path)
	if start >= 1 && f.Line <= len(lines) && squash(strings.Join(lines[start-1:f.Line], "\n")) == squash(f.Suggestion) {
		f.Suggestion = ""
		return
	}
	if strings.Count(strings.TrimSuffix(f.Suggestion, "\n"), "\n")+1 > f.Line-start+1+5 {
		f.Suggestion = ""
	}
}

// ---- [F] the verdict rule ----

// refOK: a check's ref must resolve to an existing path:line. A ref that doesn't resolve counts as "no".
func refOK(ref string, env GateEnv) bool {
	ref = strings.Trim(strings.TrimSpace(ref), "`")
	i := strings.LastIndexByte(ref, ':')
	if i <= 0 {
		return false
	}
	var n int
	if _, err := fmt.Sscan(strings.SplitN(ref[i+1:], "-", 2)[0], &n); err != nil || n < 1 {
		return false
	}
	// owner/name:path:line points into a linked repository's checkout (a cross-repo finding)
	if repo, p, ok := strings.Cut(ref[:i], ":"); ok {
		dir := env.Related[strings.ToLower(repo)]
		if dir == "" {
			return false
		}
		b, err := readInTree(dir, normPath(dir, p))
		return err == nil && n <= strings.Count(string(b), "\n")+1
	}
	lines := env.Read(normPath(env.Tree, ref[:i]))
	if lines == nil {
		lines = env.ReadBase(normPath(env.Tree, ref[:i]))
	}
	return n <= len(lines)
}

// addedRef: ref names only head-side lines this PR added (env.Added), so it can't show that code predates the PR. A
// ref into a file the head no longer has (read on the base side) or into a linked repository is not one.
func addedRef(ref string, env GateEnv) bool {
	ref = strings.Trim(strings.TrimSpace(ref), "`")
	i := strings.LastIndexByte(ref, ':')
	if i <= 0 || strings.Contains(ref[:i], ":") {
		return false
	}
	p := normPath(env.Tree, ref[:i])
	lines := env.Read(p)
	if lines == nil || env.Added[p] == nil {
		return false
	}
	a, b, _ := strings.Cut(ref[i+1:], "-")
	var lo, hi int
	if _, err := fmt.Sscan(a, &lo); err != nil || lo < 1 {
		return false
	}
	hi = lo
	if b != "" {
		if _, err := fmt.Sscan(b, &hi); err != nil || hi < lo {
			hi = lo
		}
	}
	for n := lo; n <= min(hi, len(lines)); n++ {
		if !env.Added[p][n] {
			return false
		}
	}
	return true
}

// checkRefs is the code in this repository a verifier's answers cite (Checks' path:line refs). A verdict rests on
// those lines as much as on the finding's own (a guard in another file the refutation named), so a change to any of
// them makes the verdict stale: touched and refsPaths count them. A linked repository's refs are left out.
func checkRefs(c *Checks) []Evidence {
	if c == nil {
		return nil
	}
	var out []Evidence
	for _, x := range []Check{c.Present, c.Introduced, c.Reachable, c.Impact} {
		ref := strings.Trim(strings.TrimSpace(x.Ref), "`")
		i := strings.LastIndexByte(ref, ':')
		if i <= 0 || strings.Contains(ref[:i], ":") {
			continue
		}
		var n int
		if _, err := fmt.Sscan(strings.SplitN(ref[i+1:], "-", 2)[0], &n); err != nil || n < 1 {
			continue
		}
		out = append(out, Evidence{Path: strings.TrimPrefix(ref[:i], "./"), Line: n})
	}
	return out
}

// decide turns one verdict into a status. Go, not the model, decides: present=no refutes; introduced=no is
// pre-existing; present, introduced and reachable all yes with resolving refs verifies; anything else is uncertain.
// So is an impact the verifier calls "unproven" (it rests on something outside the repository) without confirming the
// finding.
func decide(f *Finding, v Verdict, env GateEnv) (status, bucket string) {
	switch {
	case v.Error != "":
		return "uncertain", ""
	case v.Checks == nil && v.Verdict == "confirmed": // a v1 verdict (replay of an old review)
		return "verified", ""
	case v.Checks == nil && v.Verdict == "refuted":
		return "refuted", ""
	case v.Checks == nil:
		return "uncertain", ""
	}
	c := v.Checks
	yes := func(x Check) bool { return x.Answer == "yes" && refOK(x.Ref, env) }
	// A "no" counts only with a ref to the code that shows it: "couldn't find it" (turns ran out, wrong region of a
	// 7k-line file) must not refute a real finding, and refuted findings are hidden.
	no := func(x Check) bool { return x.Answer == "no" && refOK(x.Ref, env) }
	switch {
	case no(c.Present): // the model's own "refuted" without a ref that resolves is not enough: uncertain, for a person
		return "refuted", ""
	case no(c.Introduced) && !addedRef(c.Introduced.Ref, env): // a line this PR added can't show the code predates it
		if f.Severity == "high" {
			return "uncertain", "pre_existing"
		}
		return "skipped", "pre_existing"
	case yes(c.Present) && yes(c.Introduced) && yes(c.Reachable):
		if f.Repo != "" && !citesOtherSide(f, c) { // a cross-repo finding is verified only from code read on the other side
			return "uncertain", ""
		}
		if c.Impact.Answer == "unproven" && v.Verdict != "confirmed" {
			return "uncertain", ""
		}
		return "verified", ""
	}
	return "uncertain", ""
}

// applyVerdict applies one or two votes (the second, with the opposite lens, only for unsure high findings).
// Verified if either vote passes; "split vote:" marks disagreement. Repairs come from the deciding vote.
func applyVerdict(f *Finding, votes []Verdict, env GateEnv) {
	var ok []Verdict // a vote that errored (canceled, timed out, usage limit) is not an opinion
	for _, v := range votes {
		if v.Error == "" {
			ok = append(ok, v)
		}
	}
	if len(ok) > 0 {
		votes = ok
	}
	if len(votes) == 0 {
		return
	}
	pick, status, bucket := 0, "", ""
	statuses := make([]string, len(votes))
	for i, v := range votes {
		statuses[i], _ = decide(f, v, env)
	}
	for i, v := range votes {
		s, b := decide(f, v, env)
		if i == 0 || (s == "verified" && status != "verified") {
			pick, status, bucket = i, s, b
		}
	}
	v := votes[pick]
	if v.Error != "" {
		f.Status, f.VerifierReason = "uncertain", "Verifier failed: "+v.Error
		return
	}
	f.Status = status
	if bucket != "" {
		f.Bucket = bucket
	}
	if status == "verified" {
		f.Confidence = v.Confidence
	} else {
		f.Confidence = min(f.Confidence, v.Confidence)
	}
	reason := strings.TrimSpace(v.Reason)
	if bucket == "pre_existing" {
		reason = "Pre-existing: " + reason
	}
	if v.Flow != nil && (v.Flow.BrokenAt >= 0 || (v.Flow.WrongEnd != "" && v.Flow.WrongEnd != "none")) {
		reason += fmt.Sprintf("\n\nData flow: broken at step %d; wrong end: %s.", v.Flow.BrokenAt, v.Flow.WrongEnd)
		if v.Flow.CatalogNote != "" {
			reason += " Catalog: " + v.Flow.CatalogNote
		}
	}
	if len(votes) > 1 && statuses[0] != statuses[1] { // after the reason: the first line is what gets posted
		reason += fmt.Sprintf("\n\nSplit vote: %s (first: %s, second: %s).", status, statuses[0], statuses[1])
		if other := strings.TrimSpace(votes[1-pick].Reason); other != "" {
			reason += "\n\nOther vote: " + other
		}
	}
	f.VerifierReason = reason
	f.Checks = v.Checks
	if v.SuggestionOK != nil && !*v.SuggestionOK {
		f.Suggestion = "" // a wrong suggestion loses the suggestion, not the finding
	}
	// A small, in-file move only: a far jump could land in another hunk that nobody checked and preselect it there.
	// A line inside the finding's range is no move: the range covers it, and its suggestion replaces exactly that range.
	inside := f.StartLine > 0 && v.CorrectedLine >= f.StartLine && v.CorrectedLine <= f.Line
	if d := v.CorrectedLine - f.Line; v.CorrectedLine > 0 && !inside && d != 0 && d >= -20 && d <= 20 && v.CorrectedLine <= len(env.Read(f.Path)) {
		f.Line = v.CorrectedLine
		if f.StartLine > 0 {
			f.StartLine += d
		}
		f.InDiff = f.Repo == "" && canComment(env.Diff, f.Path, f.Line, f.StartLine)
	}
	if v.Severity != "" && sevRank[v.Severity] > sevRank[f.Severity] {
		f.Severity = v.Severity // downgrade only
	}
	if status == "verified" && v.Checks != nil && v.Checks.Impact.Answer == "no" {
		f.Severity = "low"
	}
}

// ---- [G] calibration ----

func rank(f *Finding, categoryPrior float64) float64 {
	sev := map[string]float64{"high": 3, "medium": 2, "low": 1}[f.Severity]
	v := map[string]float64{"verified": 1, "uncertain": 0.6}[f.Status]
	if v == 0 {
		v = 0.1
	}
	sugg := 1.0
	if f.Suggestion != "" && f.InDiff {
		sugg = 1.1
	}
	reports := max(f.Reports, 1)
	if categoryPrior == 0 {
		categoryPrior = 1
	}
	return sev * v * (0.5 + 0.5*f.Confidence) * (1 + 0.2*float64(reports-1)) * sugg * categoryPrior
}

// anchorInDiff puts a finding whose range GitHub refuses (it takes a range within one hunk only), but whose last line it
// accepts, on the part of the range that ends there. The suggestion goes: it replaces the whole range. It runs after the
// gates and the verifier, which judge the range the reviewer gave.
func anchorInDiff(fs []*Finding, diff map[string]map[int]int) {
	for _, f := range fs {
		if f.InDiff || f.Repo != "" || f.StartLine <= 0 || !canComment(diff, f.Path, f.Line, 0) {
			continue
		}
		start := f.Line
		for start > f.StartLine && canComment(diff, f.Path, f.Line, start-1) {
			start--
		}
		f.StartLine, f.Suggestion, f.InDiff = start, "", true
	}
}

// finalize ranks, sets the default selection (every verified finding in the diff that isn't pre-existing) and counts.
// priors come from the user's decisions: a category they rarely post is no longer preselected (except high
// security/bug/data), and one they usually post ranks higher.
func finalize(fs []*Finding, st *Stats, priors map[string]CategoryStat) {
	sort.SliceStable(fs, func(i, j int) bool {
		return rank(fs[i], priors[fs[i].Category].Prior) > rank(fs[j], priors[fs[j].Category].Prior)
	})
	st.Verified, st.Refuted, st.Uncertain = 0, 0, 0
	for _, f := range fs {
		switch f.Status {
		case "verified":
			st.Verified++
		case "refuted":
			st.Refuted++
		case "uncertain":
			st.Uncertain++
		}
		f.Selected = f.Status == "verified" && f.InDiff && f.Bucket != "pre_existing" &&
			(f.Checks == nil || f.Checks.Impact.Answer != "no") && // impact "no" = taste or a learning: keep it, don't preselect it ("unproven" is not a no)
			!postedOutcome(f.Outcome) && !setAsideOutcome(f.Outcome) // carried over from a review where it was posted or set aside
		if why := priors[f.Category].Demote; f.Selected && why != "" && !neverDemoted(f) {
			f.Selected = false
			f.VerifierReason = strings.TrimSpace(f.VerifierReason + "\n\nNot preselected: " + why + ".")
		}
		f.Comment = renderComment(f)
	}
}

// postProcess is the whole deterministic path for replay: merge, gates, saved verdicts, calibration.
// Findings that were never verified keep their gate status; a pending one without a saved verdict becomes uncertain.
func postProcess(raw rawReview, verdicts map[string][]Verdict, env GateEnv) ([]*Finding, Stats) {
	fs, _ := mergeFindings(toFindings(raw, env.Tree, env))
	st := Stats{Raised: len(raw.Findings), Merged: len(raw.Findings) - len(fs)}
	for _, f := range gate(fs, env, &st) {
		if v, ok := lookupVerdict(verdicts, f); ok {
			applyVerdict(f, v, env)
		} else {
			f.Status, f.VerifierReason = "uncertain", "No saved verdict."
		}
	}
	anchorInDiff(fs, env.Diff)
	finalize(fs, &st, env.Priors)
	return fs, st
}

// verdictKey keys saved verdicts by fingerprint and category: two findings with the same path and title but different
// categories stay apart (mergeFindings keeps them apart too). The GitHub fp marker stays the bare fingerprint.
func verdictKey(f *Finding) string { return f.Fingerprint + "|" + f.Category }

// lookupVerdict reads both key forms: verdicts.json files written before verdictKey are keyed by fingerprint.
func lookupVerdict(m map[string][]Verdict, f *Finding) ([]Verdict, bool) {
	if v, ok := m[verdictKey(f)]; ok {
		return v, true
	}
	v, ok := m[f.Fingerprint]
	return v, ok
}
