package main

// The "security" dreaming switch (Settings → Dreaming): Learn security helpers. Suggest the functions your code uses
// to clean input, and the risky calls to watch. You confirm each one.
//
// The review's taint catalog (taint.go buildCatalog) is built per review from the seed file and a little extraction
// over js, ts and py. This switch adds what a team's own code knows, for every language the code graph indexes:
// sanitizers (functions that clean or redact data), sinks (risky calls: a shell, raw SQL, a log, a third party) and
// data classes (fields that hold sensitive data), plus the facts dismissals proposed ("sanitized by X", "not
// sensitive", "intended": decisions.go proposalsFromDecision) on pull requests merged into the main branch.
//
// The model only suggests. Go checks every suggestion against the main branch's checkout: the file exists, the line
// says what the model quoted, a sanitizer is a function defined there (the code graph's symbols when the graph is at
// that commit, else the line itself), a risky call is called or defined there. What passes is stored as proposed
// (repo_docs "catalog_proposed") and asked about, one item each, in the learnings chat. Reviews read only what an
// admin kept (repo_docs "catalog", status confirmed), and an admin can take a kept fact back. A sanitizer, an allow
// or a "not sensitive" downgrade is marked security-sensitive: a wrong one makes reviews stop flagging real leaks.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

func init() {
	registerDreamPass(&dreamPass{Key: "security", Name: "Learn security helpers",
		Desc:  "Suggest the functions your code uses to clean input, and the risky calls to watch. You confirm each one.",
		Model: true, PerRepo: true, Run: dreamSecurityRun, Digest: dreamSecurityDigest})
	registerDreamApply("catalog", applyCatalogFact)
}

const (
	catalogProposedKind  = "catalog_proposed" // repo_docs: facts dreaming checked and asked about, not used by reviews
	catalogConfirmedKind = "catalog"          // repo_docs: facts an admin kept; reviews read these
	// secWarning goes with every fact that tells reviews to look away: a sanitizer, an allow, a "not sensitive".
	secWarning = "Security-sensitive: if this is wrong, reviews stop flagging real leaks that pass through it."
)

// secCatalog is one of the two documents: the facts, and (proposed only) the main-branch commit each language was
// last read at, so a night stopped by the money cap goes on with the languages it didn't reach.
type secCatalog struct {
	Facts   []Fact            `json:"facts"`
	Scanned map[string]string `json:"scanned,omitempty"`
}

var secCatalogMu sync.Mutex // one read-change-write of a repository's catalog documents at a time

func loadSecCatalog(repo, kind string) secCatalog {
	var c secCatalog
	getRepoJSON(repo, kind, &c)
	if c.Scanned == nil {
		c.Scanned = map[string]string{}
	}
	return c
}

func (c *secCatalog) find(id string) int {
	return slices.IndexFunc(c.Facts, func(f Fact) bool { return f.ID == id })
}

// confirmedCatalog is the facts an admin kept for the repository, for buildCatalog. Nothing proposed is ever here.
func confirmedCatalog(repo string) []Fact {
	if pool() == nil {
		return nil
	}
	var out []Fact
	for _, f := range loadSecCatalog(repo, catalogConfirmedKind).Facts {
		if f.Status == "confirmed" {
			f.Repo = repo
			f.ID = factID(repo, f.Kind, f.Name, f.Object)
			out = append(out, f)
		}
	}
	return out
}

// secSensitive: a fact that, when wrong, hides real problems rather than adding noise.
func secSensitive(f Fact) bool {
	return f.Kind == "sanitizer" || f.Kind == "allow" || (f.Kind == "data_class" && f.Name == "none")
}

// ---- the nightly part ----

// dreamSecurityDigest: the code graph's head and the decisions of merged pull requests that propose facts. A night
// with neither changed leaves the switch asleep. No graph: it runs every night (each language once per commit).
func dreamSecurityDigest(dc *dreamCtx) string {
	repo := repoKey(dc.Owner, dc.Name)
	var head string
	if dbScan(`SELECT head FROM graph_state WHERE repo = $1`, []any{repo}, &head) != nil || head == "" {
		return ""
	}
	var n, last int64
	dbScan(`SELECT count(*), COALESCE(max(d.id), 0) FROM decisions d JOIN pull_requests p ON p.repo = d.repo AND p.number = (d.body->>'pr')::int
		WHERE d.repo = $1 AND p.into_main AND jsonb_array_length(COALESCE(d.body->'proposed', '[]')) > 0`, []any{repo}, &n, &last)
	return sha(fmt.Sprintf("%s|%d|%d", head, n, last))
}

// secOut is the model's answer for one language.
type secOut struct {
	Summary string     `json:"summary"`
	Facts   []secClaim `json:"facts"`
}

// secClaim is one suggestion; Go checks it before it becomes a proposal.
type secClaim struct {
	Kind     string   `json:"kind"` // sanitizer | sink | data_class
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Line     int      `json:"line"`
	Code     string   `json:"code"`
	SinkKind string   `json:"sink_kind,omitempty"` // sink: what kind of risky call
	Covers   []string `json:"covers,omitempty"`    // sanitizer: the sink kinds it makes safe
	Class    string   `json:"class,omitempty"`     // data_class: SENSITIVE | PII | SECRET
	Why      string   `json:"why"`
}

var dreamSecuritySchema = object(obj{
	"summary": str,
	"facts": array(object(obj{
		"kind": enum("sanitizer", "sink", "data_class"),
		"name": str, "path": str, "line": integer, "code": str,
		"sink_kind": sinkKinds, "covers": array(sinkKinds), "class": enum("SENSITIVE", "PII", "SECRET"),
		"why": str,
	}, "kind", "name", "path", "line", "code", "why")),
}, "summary", "facts")

// dreamSecurityRun is the nightly part: the decisions' facts first (no model), then one model pass per language the
// code graph indexes, biggest first, each checked in Go, saved as proposed as it is found, and asked about.
func dreamSecurityRun(ctx context.Context, dc *dreamCtx) error {
	repo := repoKey(dc.Owner, dc.Name)
	tree, head, err := dc.Tree()
	if err != nil {
		dc.Say("No checkout of the main branch, so nothing could be checked: " + err.Error())
		return fmt.Errorf("no checkout of the main branch: %w", err)
	}
	v := newSecCheck(dc.Repo, tree, head, dc.Graph)
	thread := learnThread(dc.Owner, dc.Name)
	asked, decided := dreamKeys(thread), secDecided(thread)
	known := secKnown(repo, dc.Repo, tree)

	var found []Fact // checked tonight, not known yet
	offer := func(f Fact) {
		if !known[f.ID] && !decided[secKey(f)] && !slices.ContainsFunc(found, func(x Fact) bool { return x.ID == f.ID }) {
			found = append(found, f)
		}
	}
	scanned := map[string]string{}
	// save merges what was found into the proposed document as it happens, and drops what an admin decided (kept
	// facts are in the confirmed document by then).
	save := func() (secCatalog, error) {
		secCatalogMu.Lock()
		defer secCatalogMu.Unlock()
		cur := loadSecCatalog(repo, catalogProposedKind)
		cur.Facts = slices.DeleteFunc(cur.Facts, func(f Fact) bool { return decided[secKey(f)] })
		for _, f := range found {
			if cur.find(f.ID) < 0 {
				cur.Facts = append(cur.Facts, f)
			}
		}
		for l, h := range scanned {
			cur.Scanned[l] = h
		}
		if dc.Dry {
			return cur, nil
		}
		return cur, putRepoJSON(repo, catalogProposedKind, cur)
	}

	// 1. what dismissals on merged pull requests proposed
	checked := 0
	for _, d := range teamDecisions(dc.Owner, dc.Name, loadLearnableDecisions(dc.Repo, decisionsSince())) {
		for _, f := range d.Proposed {
			checked++
			if g, why := v.decisionFact(f, d); why != "" {
				dc.Refuse(fmt.Sprintf("%s %s (PR #%d)", f.Kind, clipRunes(f.Name, 80), d.PR), why)
			} else {
				offer(g)
			}
		}
	}
	prop, err := save()
	if err != nil {
		return err
	}

	// 2. the model, one language at a time; a language already read at this commit is skipped
	langs := secLangs(repo)
	var stop error
	read := 0
	for _, lang := range langs {
		if prop.Scanned[lang] == head {
			continue
		}
		out, err := secModel(ctx, dc, v, lang, prop.Facts)
		var broke errDreamMoney
		var paused errDreamPaused
		if errors.As(err, &broke) || errors.As(err, &paused) {
			stop = err // the rest of the languages carry over to the next night
			break
		}
		if err != nil {
			dc.Refuse("reading the "+cmp.Or(lang, "repository's")+" code", clipRunes(err.Error(), 300))
			stop = cmp.Or(stop, err)
			continue
		}
		read++
		for _, c := range out.Facts {
			checked++
			if f, why := v.claim(c); why != "" {
				dc.Refuse(c.Kind+" "+clipRunes(c.Name, 80), why)
			} else {
				offer(f)
			}
		}
		scanned[lang] = head
		if prop, err = save(); err != nil { // as it happens: a stop later keeps what this language found
			return err
		}
	}

	// 3. ask about every proposed fact never asked about, the ones that hide problems when wrong first
	var ask []Fact
	for _, f := range prop.Facts {
		if !asked[secKey(f)] {
			ask = append(ask, f)
		}
	}
	slices.SortStableFunc(ask, func(a, b Fact) int { return secRank(a) - secRank(b) })
	for _, f := range ask {
		dc.Propose(secProposal(f))
	}
	dc.Count("checked", checked)
	dc.Count("languages", read)
	dc.Count("proposed", len(ask))
	s := fmt.Sprintf("Checked %d %s against main@%s: asked about %d, refused %d. Read the code of %d %s",
		checked, plural(checked, "suggestion", "suggestions"), shortSHA(head), len(ask), len(dc.Section.Refused), read, plural(read, "language", "languages"))
	already := -read // languages read at this commit on an earlier run
	for _, l := range langs {
		if prop.Scanned[l] == head {
			already++
		}
	}
	if already > 0 {
		s += fmt.Sprintf(" (%d more read at this commit before)", already)
	}
	dc.Say(s + ". Reviews use a fact only after an admin keeps it.")
	return stop
}

// secRank orders proposals: what hides problems when wrong first, then risky calls, then data classes.
func secRank(f Fact) int {
	switch {
	case secSensitive(f):
		return 0
	case f.Kind == "sink":
		return 1
	}
	return 2
}

func secKey(f Fact) string { return "security:fact:" + f.ID }

// secDecided is every item of this switch an admin kept or discarded in the thread.
func secDecided(thread string) map[string]bool {
	out := map[string]bool{}
	dbRows(`SELECT c->>'key' FROM messages m, jsonb_array_elements(COALESCE(m.body->'proposal'->'changes', '[]')) c
		WHERE m.thread = $1 AND m.body->>'source' = 'dream' AND c->>'status' IN ('kept', 'discarded')`, []any{thread}, func(r pgx.Rows) error {
		var k *string
		if err := r.Scan(&k); err == nil && k != nil {
			out[*k] = true
		}
		return nil
	})
	return out
}

// secKnown is what needs no asking: facts already kept or taken back, and the seed files' (already confirmed).
func secKnown(key, listed, tree string) map[string]bool {
	out := map[string]bool{}
	for _, f := range loadSecCatalog(key, catalogConfirmedKind).Facts {
		out[f.ID] = true
	}
	seed, _ := readInTree(tree, seedPath)
	for _, f := range append(parseSeed(string(seed), listed), parseSeed(readFile(filepath.Join(dataDir(), "system", "system.md")), listed)...) {
		out[factID(listed, f.Kind, f.Name, f.Object)] = true
	}
	return out
}

// secLangs is every language the code graph has files in, the biggest first ("" when there is no graph: one pass
// over the whole checkout).
func secLangs(repo string) []string {
	var out []string
	dbRows(`SELECT lang FROM code_files WHERE repo = $1 AND lang <> 'manifest' GROUP BY lang ORDER BY count(*) DESC, lang`, []any{repo}, func(r pgx.Rows) error {
		var l string
		if err := r.Scan(&l); err == nil {
			out = append(out, l)
		}
		return nil
	})
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}

// secVocab are name parts that suggest a sanitizer or a risky call. They only pick hints for the model (every match,
// no cap); the model decides, Go checks.
var secVocab = set("redact", "mask", "scrub", "sanitize", "sanitise", "sanitizer", "anonymize", "anonymise", "pseudonymize",
	"hash", "encrypt", "escape", "encode", "quote", "strip", "clean", "purify", "bleach", "censor", "obfuscate", "validate",
	"allowlist", "whitelist", "safe", "exec", "eval", "spawn", "system", "shell", "command", "popen", "query", "raw", "execute",
	"sql", "render", "template", "html", "redirect", "deserialize", "unmarshal", "unpickle", "pickle", "log", "logger", "track",
	"capture", "publish", "upload", "webhook", "prompt")

// secCandidates is the hint file for one language: the graph's symbols whose name parts are in secVocab.
func secCandidates(repo, lang string) string {
	var b strings.Builder
	q := `SELECT s.name, s.kind, s.path, s.line FROM code_symbols s JOIN code_files f ON f.repo = s.repo AND f.path = s.path
		WHERE s.repo = $1 AND ($2 = '' OR f.lang = $2) ORDER BY s.path, s.line`
	dbRows(q, []any{repo, lang}, func(r pgx.Rows) error {
		var name, kind, path string
		var line int
		if err := r.Scan(&name, &kind, &path, &line); err != nil {
			return nil
		}
		if anyIn(segments(name), secVocab) {
			fmt.Fprintf(&b, "- %s %s at %s:%d\n", kind, name, path, line)
		}
		return nil
	})
	return b.String()
}

// secModel asks the model about one language, with the hints and what is already known in a scratch folder.
func secModel(ctx context.Context, dc *dreamCtx, v *secCheck, lang string, prop []Fact) (secOut, error) {
	var out secOut
	scratch, err := os.MkdirTemp("", "prism-dream-security-")
	if err != nil {
		return out, err
	}
	defer os.RemoveAll(scratch)
	repo := repoKey(dc.Owner, dc.Name)
	var cat strings.Builder
	for _, f := range append(loadSecCatalog(repo, catalogConfirmedKind).Facts, prop...) {
		fmt.Fprintf(&cat, "- %s %s %s (%s)\n", f.Kind, f.Name, f.Object, f.Status)
	}
	seed, _ := readInTree(v.tree, seedPath)
	for _, f := range parseSeed(string(seed), repo) {
		fmt.Fprintf(&cat, "- %s %s %s (seed)\n", f.Kind, f.Name, f.Object)
	}
	files := map[string]string{"candidates.md": orNone(secCandidates(repo, lang)), "catalog.md": orNone(untrustedText(cat.String()))}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(scratch, name), []byte(body), 0o600); err != nil {
			return out, err
		}
	}
	langName := "all the code"
	if lang != "" {
		langName = "the " + lang + " code"
	}
	run := ModelRun{Schema: dreamSecuritySchema, AddDirs: []string{scratch}, MaxTurns: 30, Timeout: 15 * time.Minute, Effort: "medium",
		Prompt: fill(prompt("dream_security.md"), map[string]string{"repo": dc.Repo, "lang": langName, "head": shortSHA(v.head), "scratch": scratch})}
	err = dc.Model(ctx, run, &out)
	return out, err
}

// ---- Go's checks ----

// secCheck checks suggestions against the main branch's checkout at head; the code graph's symbols are used only
// when the graph describes that same commit.
type secCheck struct {
	repo, key, tree string // repo as listed (facts name it), key as stored
	head            string
	graph           bool
	files           map[string][]string
}

func newSecCheck(repo, tree, head string, g dreamGraph) *secCheck {
	same := g.Head != "" && head != "" && (strings.HasPrefix(g.Head, head) || strings.HasPrefix(head, g.Head))
	return &secCheck{repo: repo, key: strings.ToLower(repo), tree: tree, head: head, graph: same && g.Error == "", files: map[string][]string{}}
}

func (v *secCheck) lines(path string) ([]string, bool) {
	if ls, ok := v.files[path]; ok {
		return ls, ls != nil
	}
	b, err := readInTree(v.tree, path)
	var ls []string
	if err == nil {
		ls = strings.Split(string(b), "\n")
	}
	v.files[path] = ls
	return ls, ls != nil
}

var (
	secNameRe  = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:(?:\.|::|->|#)[A-Za-z_$][\w$]*)*$`)
	secClasses = set("SENSITIVE", "PII", "SECRET")
	secSinks   = func() map[string]bool { return set(sinkKinds["enum"].([]string)...) }()
)

// lastPart is the function's own name: `utils.redact` → `redact`, `Logger::write` → `write`.
func lastPart(name string) string {
	i := strings.LastIndexAny(name, ".:>#")
	return name[i+1:]
}

func secWord(s, w string) bool {
	return regexp.MustCompile(`(^|[^\w$])` + regexp.QuoteMeta(w) + `([^\w$]|$)`).MatchString(s)
}

// secDefines: the line defines the function w, in any language prism indexes: func/def/function/fn/fun/sub, an
// assignment of a function or lambda, a method head (JS classes), or a typed method head (Java, C#, Kotlin, PHP).
func secDefines(text, w string) bool {
	q := regexp.QuoteMeta(w)
	if regexp.MustCompile(`(?:^|[^\w$])(?:func|def|function|fn|fun|sub)\s+(?:\([^)]*\)\s*)?(?:self\.|[\w$]+\.)?`+q+`\s*(?:[(<\[{:]|$|\s)`).MatchString(text) ||
		regexp.MustCompile(`(?:^|[^\w$.])`+q+`\s*(?::=|[:=])\s*(?:async\s*)?(?:function\b|func\b|\(|[\w$]+\s*=>|lambda\b|proc\b|->)`).MatchString(text) ||
		regexp.MustCompile(`^\s*(?:(?:static|async|get|set|private|public|protected)\s+)*`+q+`\s*\([^)]*\)\s*(?::\s*[^{]+)?\{`).MatchString(text) {
		return true
	}
	m := regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|static|final|override|async|virtual|abstract|suspend|open|synchronized|unsafe|extern)\s+)*([\w<>\[\],.?]+)\s+` + q + `\s*\(`).FindStringSubmatch(text)
	return m != nil && !secNotType[m[1]]
}

// secNotType: words before a call that make it a statement, not a method's return type ("return redact(x)").
var secNotType = set("return", "await", "new", "throw", "yield", "else", "case", "if", "not", "and", "or", "in", "echo",
	"print", "puts", "go", "defer", "do", "typeof", "void", "delete", "raise", "assert", "when", "is", "as")

// at finds the cited line: the quoted code near the line number (the model's numbers drift), else the line itself.
func (v *secCheck) at(path string, line int, code string) (int, string, string) {
	if strings.HasPrefix(path, "/") || strings.Contains("/"+path+"/", "/../") {
		return 0, "", "the path isn't inside the repository"
	}
	ls, ok := v.lines(path)
	if !ok {
		return 0, "", fmt.Sprintf("%s doesn't exist on main@%s", path, shortSHA(v.head))
	}
	if strings.TrimSpace(code) != "" {
		if n, ok := findLine(ls, code, line, 5); ok {
			return n, ls[n-1], ""
		}
		return 0, "", fmt.Sprintf("%s:%d doesn't hold the quoted code on main@%s", path, line, shortSHA(v.head))
	}
	if line < 1 || line > len(ls) {
		return 0, "", fmt.Sprintf("%s has no line %d on main@%s", path, line, shortSHA(v.head))
	}
	return line, ls[line-1], ""
}

// defines: the function w is defined at path:n on main, by the code graph (when it is at main's commit) or the line.
func (v *secCheck) defines(w, path string, n int, text string) bool {
	if v.graph {
		var k int
		dbScan(`SELECT count(*) FROM code_symbols WHERE repo = $1 AND name = $2 AND path = $3 AND line BETWEEN $4 AND $5`,
			[]any{v.key, w, path, n - 1, n + 1}, &k)
		if k > 0 {
			return true
		}
	}
	return secDefines(text, w)
}

// findDefinition looks for where the function w is defined on main: the code graph's symbols (checked against the
// file), else every line naming it in the checkout.
func (v *secCheck) findDefinition(w string) (string, int, bool) {
	if v.graph {
		var hit [][2]any
		dbRows(`SELECT path, line FROM code_symbols WHERE repo = $1 AND name = $2 ORDER BY path, line`, []any{v.key, w}, func(r pgx.Rows) error {
			var p string
			var l int
			if r.Scan(&p, &l) == nil {
				hit = append(hit, [2]any{p, l})
			}
			return nil
		})
		for _, h := range hit {
			p, l := h[0].(string), h[1].(int)
			if ls, ok := v.lines(p); ok && l >= 1 && l <= len(ls) && secWord(ls[l-1], w) {
				return p, l, true
			}
		}
	}
	out, _ := git(v.tree, "grep", "-n", "-z", "-I", "-w", "-F", w, "--", ".", ":(exclude)**/node_modules/**", ":(exclude)**/vendor/**", ":(exclude)**/*.min.js")
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if p, n, text, ok := splitGrepPlain(l); ok && secDefines(text, w) {
			return p, n, true
		}
	}
	return "", 0, false
}

// claim checks one model suggestion and turns it into a proposed fact, or says why not.
func (v *secCheck) claim(c secClaim) (Fact, string) {
	name := strings.TrimSpace(c.Name)
	if !secNameRe.MatchString(name) || len(name) > 120 {
		return Fact{}, "not a name in code"
	}
	w := lastPart(name)
	path := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(c.Path)), "./")
	n, text, why := v.at(path, c.Line, c.Code)
	if why != "" {
		return Fact{}, why
	}
	loc := fmt.Sprintf("%s:%d", path, n)
	if !secWord(text, w) {
		return Fact{}, fmt.Sprintf("%s doesn't mention %s", loc, w)
	}
	object := ""
	attrs := map[string]string{}
	switch c.Kind {
	case "sanitizer":
		if !v.defines(w, path, n, text) {
			return Fact{}, fmt.Sprintf("no function %s is defined at %s on main@%s", w, loc, shortSHA(v.head))
		}
		var covers []string
		for _, k := range c.Covers {
			if secSinks[k] && !slices.Contains(covers, k) {
				covers = append(covers, k)
			}
		}
		if len(covers) > 0 {
			attrs["covers"] = strings.Join(covers, ", ")
		}
	case "sink":
		if !secSinks[c.SinkKind] {
			return Fact{}, "unknown kind of risky call " + orDash(c.SinkKind)
		}
		call := regexp.MustCompile(`(^|[^\w$])` + regexp.QuoteMeta(w) + `\s*\(`)
		if !call.MatchString(text) && !v.defines(w, path, n, text) {
			return Fact{}, fmt.Sprintf("%s neither calls nor defines %s", loc, w)
		}
		object, attrs["sink_kind"] = c.SinkKind, c.SinkKind
	case "data_class":
		if !secClasses[c.Class] {
			return Fact{}, "unknown data class " + orDash(c.Class)
		}
		object = c.Class
	default:
		return Fact{}, "unknown kind " + orDash(c.Kind)
	}
	f := newFact(v.repo, c.Kind, name, object, "dream")
	f.Confidence, f.Status = 0.6, "proposed"
	f.Evidence = []Evidence{{Path: path, Line: n, Code: clipLine(text)}}
	if why := strings.TrimSpace(c.Why); why != "" {
		attrs["why"] = clipRunes(strings.Join(strings.Fields(why), " "), 300)
	}
	attrs["checked"] = "main@" + shortSHA(v.head)
	f.Attrs = attrs
	if secSensitive(f) {
		f.Attrs["warning"] = secWarning
	}
	return f, ""
}

// decisionFact checks a fact a dismissal proposed on a merged pull request: a sanitizer must be defined on main;
// a downgrade or an allow names no code, so the pull request is its proof (and it is security-sensitive).
func (v *secCheck) decisionFact(f Fact, d Decision) (Fact, string) {
	name, sink := f.Name, ""
	if f.Kind == "allow" { // "PII -> log", as proposalsFromDecision writes it: the seed file's form, which reviews match
		l, r, _ := strings.Cut(f.Name, "->")
		if name, sink = strings.TrimSpace(l), strings.TrimSpace(r); name == "" || !secSinks[sink] {
			return Fact{}, "the allow names no kind of risky call"
		}
	}
	g := newFact(v.repo, f.Kind, name, f.Object, "learned")
	g.Confidence, g.Status, g.Attrs = 0.5, "proposed", map[string]string{}
	for k, x := range f.Attrs {
		g.Attrs[k] = x
	}
	if sink != "" {
		g.Attrs["sink_kind"] = sink
	}
	g.Attrs["pr"] = fmt.Sprint(d.PR)
	switch f.Kind {
	case "sanitizer":
		w := lastPart(f.Name)
		if !secNameRe.MatchString(f.Name) {
			return Fact{}, "not a name in code"
		}
		p, n, ok := v.findDefinition(w)
		if !ok {
			return Fact{}, fmt.Sprintf("no function %s is defined on main@%s", w, shortSHA(v.head))
		}
		ls, _ := v.lines(p)
		g.Evidence = []Evidence{{Path: p, Line: n, Code: clipLine(ls[n-1])}}
		g.Attrs["checked"] = "main@" + shortSHA(v.head)
	case "allow", "data_class":
		g.Evidence = f.Evidence
	default:
		return Fact{}, "unknown kind " + orDash(f.Kind)
	}
	if secSensitive(g) {
		g.Attrs["warning"] = secWarning
	}
	return g, ""
}

// ---- asking an admin, and what keeping does ----

// secProposal is the learnings-chat item for a fact: what reviews would do with it, the proof, and the warning.
func secProposal(f Fact) RuleChange {
	var text string
	switch f.Kind {
	case "sanitizer":
		text = fmt.Sprintf("Treat `%s` as a sanitizer", f.Name)
		if c := f.Attrs["covers"]; c != "" {
			text += " for " + c
		}
		text += ": data that passes through it counts as cleaned."
	case "sink":
		text = fmt.Sprintf("Watch `%s` as a risky call (%s).", f.Name, f.Object)
	case "data_class":
		if f.Name == "none" {
			text = fmt.Sprintf("Don't treat this as %s data: %s.", f.Object, cmp.Or(f.Attrs["fields"], "the field the dismissal named"))
		} else {
			text = fmt.Sprintf("Treat the field `%s` as %s data.", f.Name, f.Object)
		}
	case "allow":
		where := "anywhere in the code"
		if f.Object != "" {
			where = "that go to " + f.Object
		}
		text = fmt.Sprintf("Allow %s data in %s calls %s.", f.Name, f.Attrs["sink_kind"], where)
	default:
		text = fmt.Sprintf("%s `%s` %s", f.Kind, f.Name, f.Object)
	}
	if secSensitive(f) {
		text += " " + secWarning
	}
	var proof []string
	for _, e := range f.Evidence {
		if e.Path != "" && e.Line > 0 {
			proof = append(proof, fmt.Sprintf("%s:%d", e.Path, e.Line))
		}
	}
	if pr := f.Attrs["pr"]; pr != "" {
		proof = append(proof, "PR #"+pr)
	}
	if c := f.Attrs["checked"]; c != "" {
		proof = append(proof, c)
	}
	why := cmp.Or(f.Attrs["why"], f.Attrs["note"], f.Attrs["reason"])
	if f.Source == "learned" {
		why = "A dismissal on a merged pull request said: " + clipRunes(why, 300)
	}
	b, _ := json.Marshal(f)
	return RuleChange{Op: "catalog", Key: "fact:" + f.ID, Text: text, Why: why, Category: "security", Proof: proof,
		Data: map[string]string{"fact": string(b), "text": text}}
}

// mainCheckout is a repository's main branch checked out (dreamTree), or why it couldn't be.
type mainCheckout struct {
	dir, head string
	err       error
}

// catalogMain checks out main for the confirm route when an item it keeps is a catalog fact with evidence lines
// (applyCatalogFact reads them there again), before the route takes the learnings chat's lock; nil when none is.
func catalogMain(owner, name string, p *RuleProposal, picks []dreamPick) *mainCheckout {
	for _, pk := range picks {
		if pk.Discard || pk.I < 0 || pk.I >= len(p.Changes) || p.Changes[pk.I].Op != "catalog" {
			continue
		}
		var f Fact
		if json.Unmarshal([]byte(p.Changes[pk.I].Data["fact"]), &f) == nil && factHasLines(f) {
			var m mainCheckout
			m.dir, m.head, m.err = dreamTree(owner, name)
			return &m
		}
	}
	return nil
}

func factHasLines(f Fact) bool {
	return slices.ContainsFunc(f.Evidence, func(e Evidence) bool { return e.Path != "" && e.Line > 0 })
}

// applyCatalogFact is keeping a catalog item: the fact moves to the confirmed document, where reviews read it. A
// reworded item keeps the admin's words as the fact's note.
func applyCatalogFact(owner, name string, c RuleChange, by string) error {
	var f Fact
	if err := json.Unmarshal([]byte(c.Data["fact"]), &f); err != nil || f.ID == "" || f.Kind == "" || f.Name == "" {
		return codeErr{400, "this item holds no catalog fact"}
	}
	repo := repoKey(owner, name)
	// The proposal was checked on the main branch when it was asked; the code may have moved or gone since. Kept, it
	// is trusted by every review: its evidence is checked again on main as it is now, and a helper that no longer
	// holds there is not kept. The confirm route checked main out before it took the chat lock (c.main).
	if factHasLines(f) {
		m := c.main
		if m == nil {
			m = &mainCheckout{}
			m.dir, m.head, m.err = dreamTree(owner, name)
		}
		tree, head, err := m.dir, m.head, m.err
		if err != nil {
			return codeErr{503, "couldn't read the main branch to check this again: " + err.Error() + "; try again"}
		}
		v := newSecCheck(repo, tree, head, dreamGraph{})
		for i, e := range f.Evidence {
			if e.Path == "" || e.Line <= 0 {
				continue
			}
			n, _, why := v.at(e.Path, e.Line, e.Code)
			if why != "" {
				return codeErr{409, "not kept: " + why + ", so prism can't trust it any more"}
			}
			f.Evidence[i].Line = n
		}
	}
	if f.Attrs == nil {
		f.Attrs = map[string]string{}
	}
	if t := strings.TrimSpace(c.Text); t != "" && t != c.Data["text"] {
		f.Attrs["note"] = t
	}
	f.Status, f.Confidence = "confirmed", 1
	f.Attrs["confirmed_by"], f.Attrs["confirmed_at"] = by, time.Now().Format(time.RFC3339)
	delete(f.Attrs, "removed_by")
	delete(f.Attrs, "removed_at")
	secCatalogMu.Lock()
	defer secCatalogMu.Unlock()
	conf := loadSecCatalog(repo, catalogConfirmedKind)
	if i := conf.find(f.ID); i >= 0 {
		conf.Facts[i] = f
	} else {
		conf.Facts = append(conf.Facts, f)
	}
	if err := putRepoJSON(repo, catalogConfirmedKind, conf); err != nil {
		return err
	}
	prop := loadSecCatalog(repo, catalogProposedKind)
	if i := prop.find(f.ID); i >= 0 {
		prop.Facts = slices.Delete(prop.Facts, i, i+1)
		return putRepoJSON(repo, catalogProposedKind, prop)
	}
	return nil
}

// removeCatalogFact takes a kept fact back: reviews stop using it at once. It stays in the document as removed, with
// who and when, so the history is there and it is never asked about again.
func removeCatalogFact(repo, id, by string) (Fact, error) {
	secCatalogMu.Lock()
	defer secCatalogMu.Unlock()
	conf := loadSecCatalog(repo, catalogConfirmedKind)
	i := conf.find(id)
	if i < 0 || conf.Facts[i].Status != "confirmed" {
		return Fact{}, codeErr{404, "no such kept fact"}
	}
	f := &conf.Facts[i]
	if f.Attrs == nil {
		f.Attrs = map[string]string{}
	}
	f.Status = "removed"
	f.Attrs["removed_by"], f.Attrs["removed_at"] = by, time.Now().Format(time.RFC3339)
	return *f, putRepoJSON(repo, catalogConfirmedKind, conf)
}

// dreamSecurityRoutes: the repository's learned catalog, and taking a kept fact back.
func dreamSecurityRoutes(api registrar) {
	api("GET /api/dream/{owner}/{repo}/catalog", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		repo := repoKey(o, n)
		prop, conf := loadSecCatalog(repo, catalogProposedKind), loadSecCatalog(repo, catalogConfirmedKind)
		return map[string]any{"proposed": orEmpty(prop.Facts), "confirmed": orEmpty(conf.Facts), "scanned": prop.Scanned}, nil
	})
	api("POST /api/dream/{owner}/{repo}/catalog/{id}/remove", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		f, err := removeCatalogFact(repoKey(o, n), r.PathValue("id"), requester(r))
		if err != nil {
			return nil, err
		}
		noteAudit(r, f.Kind+" "+f.Name)
		return f, nil
	}))
}

func orEmpty(fs []Fact) []Fact {
	if fs == nil {
		return []Fact{}
	}
	return fs
}
