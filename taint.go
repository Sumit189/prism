package main

// Source-to-sink analysis: the catalog is built per review from a hand-edited seed file plus deterministic
// extraction on the base side (git grep at the merge base, so PR-head symbols never become facts).
// Nothing is persisted; the seed file is the override mechanism.

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Evidence points a fact or a finding at one line of code.
type Evidence struct {
	Repo string `json:"repo,omitempty"`
	Path string `json:"path"`
	Line int    `json:"line"`
	Code string `json:"code,omitempty"`
	Side string `json:"side,omitempty"` // "base" when the line exists only on the merge-base side (a removed guard)
}

type Fact struct {
	ID         string            `json:"id"`
	Repo       string            `json:"repo"`
	Kind       string            `json:"kind"` // data_class | sink | sanitizer | allow | source | route | service | note ...
	Name       string            `json:"name"`
	Object     string            `json:"object,omitempty"`
	Attrs      map[string]string `json:"attrs,omitempty"`
	Evidence   []Evidence        `json:"evidence,omitempty"`
	Source     string            `json:"source"` // seed | extracted
	Confidence float64           `json:"confidence"`
	Status     string            `json:"status"` // confirmed | proposed
}

func factID(repo, kind, name, object string) string {
	h := sha1.Sum([]byte(repo + "|" + kind + "|" + name + "|" + object))
	return hex.EncodeToString(h[:])[:12]
}

func newFact(repo, kind, name, object, source string) Fact {
	f := Fact{ID: factID(repo, kind, name, object), Repo: repo, Kind: kind, Name: name, Object: object, Attrs: map[string]string{}, Source: source}
	if source == "seed" {
		f.Confidence, f.Status = 1, "confirmed"
	} else {
		f.Confidence, f.Status = 0.8, "proposed"
	}
	return f
}

const seedPath = ".github/prism/system.md"

// parseSeed reads the markdown seed convention: "## <kind> <name>" starts a fact, "key: value" lines are attrs
// (several per line with "; "), list keys expand into one fact each, anything else is appended to attrs.note.
func parseSeed(md, repo string) []Fact {
	var out []Fact
	var cur *Fact
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}
	for _, line := range strings.Split(md, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "## ") {
			flush()
			kind, name, _ := strings.Cut(strings.TrimSpace(t[3:]), " ")
			name = strings.TrimSpace(name)
			f := newFact(repo, kind, name, "", "seed")
			if kind == "allow" { // "## allow SENSITIVE.payment -> internal_api env:BILLING_URL"
				label, rest, _ := strings.Cut(name, "->")
				sinkKind, target, _ := strings.Cut(strings.TrimSpace(rest), " ")
				f = newFact(repo, kind, strings.TrimSpace(label), strings.TrimSpace(target), "seed")
				f.Attrs["sink_kind"] = sinkKind
			}
			cur = &f
			continue
		}
		if cur == nil || t == "" {
			continue
		}
		kvs := strings.Split(t, "; ")
		isKV := true
		for _, kv := range kvs {
			k, _, ok := strings.Cut(kv, ":")
			if !ok || strings.ContainsAny(strings.TrimSpace(k), " \t") {
				isKV = false
			}
		}
		if !isKV {
			cur.Attrs["note"] = strings.TrimSpace(cur.Attrs["note"] + "\n" + t)
			continue
		}
		for _, kv := range kvs {
			k, v, _ := strings.Cut(kv, ":")
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			cur.Attrs[k] = v
			child := map[string]string{"fields": "data_class", "serves": "route"}[k]
			if child == "" {
				continue
			}
			for _, item := range strings.Split(v, ",") {
				if item = strings.TrimSpace(item); item != "" {
					f := newFact(repo, child, item, cur.Name, "seed")
					out = append(out, f)
				}
			}
		}
	}
	flush()
	return out
}

// ---- data classes ----

var camelSplit = regexp.MustCompile(`([a-z0-9])([A-Z])`)

func segments(ident string) []string {
	s := strings.ToLower(camelSplit.ReplaceAllString(ident, "${1}_${2}"))
	return strings.FieldsFunc(s, func(r rune) bool { return r == '_' || r == '-' || r == '.' || r == '$' })
}

var (
	sensitiveExact = set("ssn", "dob", "birthdate", "passport", "card", "cvv", "iban", "salary")
	piiExact       = set("email", "phone", "name", "nickname", "address")
	secretExact    = set("token", "tokens", "secret", "secrets", "password", "passwd", "authorization", "cookie", "cookies")
	stopSuffix     = set("name", "type", "id", "count", "length", "url", "key")
)

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// classify labels one field or request-field name by its camelCase/underscore segments, never by substring:
// `queueName`, `fileName` and `cardCount` are not sensitive.
func classify(ident string) string {
	seg := segments(ident)
	if len(seg) == 0 {
		return ""
	}
	joined := strings.Join(seg, "_")
	last := seg[len(seg)-1]
	switch {
	case strings.Contains(joined, "api_key") || strings.Contains(joined, "access_key") || anyIn(seg, secretExact):
		return "SECRET"
	case joined == "_id" || joined == "id" || joined == "user_id" || (len(seg) > 1 && last == "id"):
		return "ID"
	}
	if len(seg) > 1 && stopSuffix[last] {
		return ""
	}
	if anyIn(seg, sensitiveExact) {
		return "SENSITIVE"
	}
	if anyIn(seg, piiExact) {
		return "PII"
	}
	return ""
}

func anyIn(seg []string, m map[string]bool) bool {
	for _, s := range seg {
		if m[s] {
			return true
		}
	}
	return false
}

// ---- per-review catalog ----

var (
	sanitizerName = regexp.MustCompile(`(?i)(?:function\s+|\b)([\w$]*(?:redact|mask|scrub|saniti[sz]|anonymi[sz]|pseudonym|hash|encrypt|escape|strip|omit|formatstring)[\w$]*)\s*(?:[:=]\s*(?:async\s*)?(?:function\b|\()|\()`)
	modelField    = regexp.MustCompile(`^\s+['"]?([A-Za-z_][\w]*)['"]?\s*:\s*(?:\{|\[|['"]?(?:string|text|json|number|boolean|array|ref|integer|float|date|datetime|mediumtext|longtext|objectid)\b|String\b|Number\b|Boolean\b|Object\b|Array\b|Date\b|Schema\.Types|mongoose\.)`)
	freeText      = set("text", "data", "answers", "answer", "meta", "content", "body", "value", "response", "notes", "details")
	sinkDeps      = map[string]string{"@sentry/node": "error_tracker", "dd-trace": "metrics", "newrelic": "error_tracker", "mixpanel": "analytics",
		"amplitude": "analytics", "@amplitude/node": "analytics", "@segment/analytics-node": "analytics", "analytics-node": "analytics", "clevertap": "analytics",
		"firebase-admin": "analytics", "openai": "llm_prompt", "@anthropic-ai/sdk": "llm_prompt", "@google/generative-ai": "llm_prompt"}
)

// buildCatalog merges the seed files (base branch, then local) with extraction over the merge-base tree.
func buildCatalog(tree, baseRef, mergeBase, repo string) []Fact {
	seed, _ := git(tree, "show", baseRef+":"+seedPath)
	cat := parseSeed(seed, repo)
	cat = append(cat, parseSeed(string(readAdminFile("system/system.md")), "")...) // kept in the database too (storage.go)
	for _, f := range confirmedCatalog(repo) {                                     // what an admin kept from dreaming (dream_security.go), never what is only proposed
		if !slices.ContainsFunc(cat, func(x Fact) bool { return x.ID == f.ID }) {
			cat = append(cat, f)
		}
	}
	if mergeBase == "" {
		return cat
	}
	grep := func(re string, pathspec ...string) []string {
		out, _ := git(tree, append([]string{"grep", "-n", "-z", "-I", "-i", "-E", re, mergeBase, "--"}, pathspec...)...)
		return strings.Split(strings.TrimSpace(out), "\n")
	}
	seen := map[string]bool{}
	for _, f := range cat {
		seen[f.ID] = true
	}
	add := func(f Fact) {
		if !seen[f.ID] {
			seen[f.ID] = true
			cat = append(cat, f)
		}
	}
	code := []string{"*.js", "*.ts", "*.mjs", "*.cjs", "*.py", ":(exclude)**/node_modules/**", ":(exclude)**/*.min.js", ":(exclude)**/test/**", ":(exclude)**/tests/**"}
	for _, l := range grep(`(redact|mask|scrub|saniti[sz]|anonymi[sz]|pseudonym|hash|encrypt|escape|strip|omit|formatstring)[A-Za-z0-9_$]*[[:space:]]*([:=][[:space:]]*(async[[:space:]]*)?(function|\()|\()`, code...) {
		path, line, text, ok := splitGrep(l, mergeBase)
		if !ok || !strings.Contains(text, "function") && !strings.Contains(text, "=>") && !strings.Contains(text, "def ") {
			continue
		}
		if m := sanitizerName.FindStringSubmatch(text); m != nil {
			f := newFact(repo, "sanitizer", m[1], "", "extracted")
			f.Evidence = []Evidence{{Path: path, Line: line, Code: clipLine(text)}}
			add(f)
		}
	}
	// Model fields: Waterline/mongoose/pydantic-ish "name: {" or "name: 'string'" lines inside model folders.
	byFile := map[string][][2]string{}
	users := map[string]bool{}
	for _, l := range grep(`^[[:space:]]+['"]?[A-Za-z_][A-Za-z0-9_]*['"]?[[:space:]]*:`, "**/*models/**", "**/models.py", "**/*.model.*", "**/*schema*.js") {
		path, line, text, ok := splitGrep(l, mergeBase)
		if !ok {
			continue
		}
		m := modelField.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		if s := strings.ToLower(m[1]); s == "user" || s == "userid" || s == "user_id" || s == "owner" {
			users[path] = true
		}
		byFile[path] = append(byFile[path], [2]string{m[1], fmt.Sprintf("%d\x00%s", line, text)})
	}
	for path, fields := range byFile {
		for _, fl := range fields {
			label := classify(fl[0])
			if label == "" && users[path] && freeText[strings.ToLower(fl[0])] {
				label = "SENSITIVE" // free text a user wrote on a per-user model can hold anything personal
			}
			if label == "" || label == "ID" {
				continue
			}
			ln, text, _ := strings.Cut(fl[1], "\x00")
			var n int
			fmt.Sscan(ln, &n)
			f := newFact(repo, "data_class", fl[0], label, "extracted")
			f.Evidence = []Evidence{{Path: path, Line: n, Code: clipLine(text)}}
			add(f)
		}
	}
	if pkg, err := git(tree, "show", mergeBase+":package.json"); err == nil {
		for dep, kind := range sinkDeps {
			if strings.Contains(pkg, `"`+dep+`"`) {
				f := newFact(repo, "sink", dep, kind, "extracted")
				f.Attrs["sink_kind"] = kind
				f.Evidence = []Evidence{{Path: "package.json", Code: `"` + dep + `"`}}
				add(f)
			}
		}
	}
	return cat
}

// splitGrep parses "rev:path\x00line\x00text" from `git grep -n -z <rev>`.
func splitGrep(l, rev string) (path string, line int, text string, ok bool) {
	return splitGrepPlain(strings.TrimPrefix(l, rev+":"))
}

var secretLine = regexp.MustCompile(`AKIA[0-9A-Z]{12,}|-----BEGIN|(?i)password\s*[:=]\s*['"][^'"]+['"]`)

// clipLine keeps evidence to code, never data: at most 200 chars, secrets redacted.
func clipLine(s string) string {
	s = strings.TrimSpace(s)
	if secretLine.MatchString(s) {
		return "[redacted]"
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// labelFor returns the catalog data class of a field name. Bare identifiers (a local `text`) only match seeded,
// confirmed names; a member access (`chat.text`) also matches extracted model fields.
func labelFor(name string, cat []Fact, bare bool) string {
	for _, f := range cat {
		if f.Kind == "data_class" && f.Object != "" && (!bare || f.Status == "confirmed") && globName(f.Name, name) {
			return f.Object
		}
	}
	return ""
}

func globName(pat, name string) bool {
	pat = strings.TrimSpace(pat)
	if i := strings.LastIndexByte(pat, '.'); i >= 0 && !strings.HasSuffix(pat, "*") { // "Onboarding.answers" names a field
		pat = pat[i+1:]
	}
	if strings.HasSuffix(pat, "*") {
		return strings.HasPrefix(strings.ToLower(name), strings.ToLower(strings.TrimSuffix(pat, "*")))
	}
	return strings.EqualFold(pat, name)
}

// ---- leads ----

type Lead struct {
	Family     string     `json:"family"` // confidentiality | integrity
	Label      string     `json:"label"`
	SinkKind   string     `json:"sink_kind"`
	Source     Evidence   `json:"source"`
	Sink       Evidence   `json:"sink"`
	Via        []Evidence `json:"via,omitempty"`
	Sanitizers []string   `json:"sanitizers,omitempty"`
	Score      float64    `json:"score"`
	Question   string     `json:"question"`
}

type sinkPat struct {
	kind string
	re   *regexp.Regexp
}

var sinkPats = []sinkPat{
	{"log", regexp.MustCompile(`\b(?:sails\.log|console|logger|log|winston|logging)\.(?:error|warn|warning|info|debug|verbose|silly|log|trace|exception)\s*\(`)},
	{"log", regexp.MustCompile(`\bsails\.log\s*\(`)},
	{"error_tracker", regexp.MustCompile(`\b(?:Sentry\.capture\w*|newrelic\.noticeError|bugsnag\.notify|sentry_sdk\.capture\w*)\s*\(`)},
	{"analytics", regexp.MustCompile(`\b(?:mixpanel|amplitude|analytics|clevertap|segment)\.\w+\s*\(`)},
	{"llm_prompt", regexp.MustCompile(`\b(?:openai|anthropic)\.\w+|\.chat\.completions\.create\s*\(|\.messages\.create\s*\(|\bgenerateContent\s*\(|\b[\w$.]*(?:[Mm]emory|[Gg]en[Aa][Ii]|LLM|[Ll]lm|[Pp]rompt)[\w$]*\s*\(`)},
	{"cache", regexp.MustCompile(`\bredis\w*\.(?:set|hset|setex|lpush|rpush|hmset)\s*\(`)},
	{"queue", regexp.MustCompile(`\b(?:sendMessage|SendMessageCommand|publish)\s*\(`)},
	{"http", regexp.MustCompile(`\b(?:axios(?:\.\w+)?|request(?:\.(?:get|post|put|patch|delete))?|got(?:\.\w+)?|fetch|needle(?:\.\w+)?|requests\.\w+|httpx\.\w+)\s*\(`)},
	{"exec", regexp.MustCompile(`(?:^|[^.\w$])(?:execSync|exec|spawn|eval)\s*\(|child_process\.\w+\s*\(|new\s+Function\s*\(`)},
	{"nosql", regexp.MustCompile(`\$where|\.native\s*\(|\.query\s*\(`)},
	{"redirect", regexp.MustCompile(`\bres\.redirect\s*\(`)},
}

var (
	confWeight  = map[string]float64{"third_party": 3, "analytics": 3, "llm_prompt": 3, "log": 2.5, "error_tracker": 2.5, "cache": 1.5, "internal_api": 0.9, "queue": 0.9}
	integWeight = map[string]float64{"exec": 3, "nosql": 3, "llm_prompt": 3, "redirect": 2}
	labelWeight = map[string]float64{"SENSITIVE": 3, "SECRET": 3, "PII": 2, "ID": 0.5}
	// untrustedWeight: request input into a dangerous sink in the same function (conf 0.9) clears the inline floor of 3.
	untrustedWeight = 1.2
)

// matchSink finds the sink kind of a line, with the text of its arguments. An http call is internal when its
// target comes from config (an environment variable or the app's config object), else third-party. This is a
// line-level heuristic: it does not resolve which client or host a call goes to.
func matchSink(line string) (kind, args string) {
	for _, p := range sinkPats {
		if loc := p.re.FindStringIndex(line); loc != nil {
			kind, args = p.kind, line[loc[1]:]
			if kind == "http" {
				kind = "third_party"
				if strings.Contains(line, "process.env") || strings.Contains(line, "sails.config") || strings.Contains(line, "os.environ") {
					kind = "internal_api"
				}
			}
			return
		}
	}
	return "", ""
}

var (
	chainRe   = regexp.MustCompile(`[A-Za-z_$][\w$]*(?:(?:\?\.|\.)[A-Za-z_$][\w$]*|\[[^\]]*\])*`)
	assignRe  = regexp.MustCompile(`^\s*(?:const|let|var)?\s*([A-Za-z_$][\w$]*)\s*=[^=>]`)
	destructR = regexp.MustCompile(`^\s*(?:const|let|var)\s*\{([^}]*)\}\s*=\s*(.+)`)
	funcStart = regexp.MustCompile(`\bfunction\b|=>\s*\{|^\s*(?:async\s+)?[A-Za-z_$][\w$]*\s*\([^)]*\)\s*\{|exports\.[\w$]+\s*=|^\s*def\s`)
	callRe    = regexp.MustCompile(`([A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)*)\s*\(`)
	guardRe   = regexp.MustCompile(`\b(?:shouldLog\w*|logUserText\w*|redact\w*|mask\w*)\b\s*[:=]`)
	untrusted = regexp.MustCompile(`^(?:req|request)\.(?:body|query|params|headers|payload)\b`)
	bracketRe = regexp.MustCompile(`\[[^\]]*\]`)
)

type srcHit struct {
	label string // SENSITIVE | PII | SECRET | ID | UNTRUSTED
	trust bool   // from a request: integrity source too
	ev    Evidence
}

func normChain(c string) string {
	c = strings.ReplaceAll(c, "?.", ".")
	return bracketRe.ReplaceAllString(c, "")
}

// sourcesOn finds sensitive or untrusted values on one line: request fields, catalog data classes, never bare locals.
func sourcesOn(line string, cat []Fact) []srcHit {
	var out []srcHit
	for _, c := range chainRe.FindAllString(line, -1) {
		c = normChain(c)
		parts := strings.Split(c, ".")
		last := parts[len(parts)-1]
		if len(parts) == 2 && (parts[0] == "err" || parts[0] == "error" || parts[0] == "e") && last == "message" {
			continue
		}
		req := untrusted.MatchString(c)
		label := ""
		if !req || len(parts) > 2 { // `req.body` itself is a container, not a field named "body"
			label = labelFor(last, cat, len(parts) == 1)
		}
		if label == "" && req && len(parts) > 2 {
			label = classify(last)
		}
		if label == "" && req {
			label = "UNTRUSTED"
		}
		if label != "" {
			out = append(out, srcHit{label: label, trust: req})
		}
	}
	return out
}

// maxDefLookups caps the function definitions one taintLeads call looks up in the tree for forward tracing.
const maxDefLookups = 30

// taintLeads is the deterministic pre-pass: sensitive or untrusted values on changed lines that reach a sink in the
// same function, or one call away, plus every changed sanitizer or redaction guard. A hint, never a gate.
func taintLeads(files []*DiffFile, tree string, cat []Fact, maxLeads int) []Lead {
	var leads []Lead
	defs := map[string][]string{} // callee -> body lines (cached), for one-level forward tracing
	lookups := 0
	var sanitizers []string // sorted, so ties and the Sanitizers list come out the same on every run
	for _, f := range cat {
		if f.Kind == "sanitizer" {
			sanitizers = append(sanitizers, f.Name)
		}
	}
	sort.Strings(sanitizers)
	sanitizers = slices.Compact(sanitizers)
	add := func(src srcHit, sinkKind string, sink Evidence, via []Evidence, conf float64) {
		if src.label != "UNTRUSTED" {
			w := labelWeight[src.label] * confWeight[sinkKind] * conf
			if w > 0 && !allowed(cat, src.label, sinkKind, sink.Code) {
				leads = append(leads, Lead{Family: "confidentiality", Label: src.label, SinkKind: sinkKind, Source: src.ev, Sink: sink, Via: via, Score: w,
					Question: fmt.Sprintf("Does %s data reach this %s sink unredacted? Check every sanitizer against what it covers.", src.label, sinkKind)})
			}
		}
		if src.trust && integWeight[sinkKind] > 0 { // a confidentiality allow never suppresses integrity
			leads = append(leads, Lead{Family: "integrity", Label: "untrusted", SinkKind: sinkKind, Source: src.ev, Sink: sink, Via: via,
				Score: integWeight[sinkKind] * untrustedWeight * conf, Question: fmt.Sprintf("Can client-controlled input reach this %s sink unchecked?", sinkKind)})
		}
	}
	for _, df := range files {
		if df.Status == "deleted" || df.Status == "binary" {
			continue
		}
		for _, h := range df.Hunks {
			for _, name := range sanitizers {
				if strings.Contains(h.Header, name) && hunkChanges(h) {
					leads = append(leads, Lead{Family: "confidentiality", Label: "sanitizer", SinkKind: "any", Score: 3,
						Source: Evidence{Path: df.Path, Line: firstChanged(h), Code: name}, Sink: Evidence{Path: df.Path, Line: firstChanged(h)},
						Question: "The sanitizer " + name + " changed: what does it no longer cover?"})
				}
			}
			tainted := map[string]srcHit{}
			for _, l := range h.Lines {
				if guardRe.MatchString(l.S) && l.T != " " {
					ln := l.N
					if l.T == "-" {
						ln = l.O
					}
					leads = append(leads, Lead{Family: "confidentiality", Label: "sanitizer", SinkKind: "any", Score: 3,
						Source: Evidence{Path: df.Path, Line: ln, Code: clipLine(l.S)}, Sink: Evidence{Path: df.Path, Line: ln},
						Question: "A redaction or logging guard changed: does any sensitive value now reach a sink?"})
				}
				if l.T == "-" {
					continue
				}
				if funcStart.MatchString(l.S) {
					tainted = map[string]srcHit{}
				}
				ev := Evidence{Path: df.Path, Line: l.N, Code: clipLine(l.S)}
				srcs := sourcesOn(l.S, cat)
				for i := range srcs {
					srcs[i].ev = ev
				}
				changed := l.T == "+"
				var argHits []srcHit
				for _, c := range chainRe.FindAllString(l.S, -1) {
					if s, ok := tainted[strings.Split(normChain(c), ".")[0]]; ok {
						argHits = append(argHits, s)
					}
				}
				if m := destructR.FindStringSubmatch(l.S); m != nil {
					if rhs := sourcesOn(m[2], cat); len(rhs) > 0 {
						for _, n := range strings.Split(m[1], ",") {
							n = strings.TrimSpace(strings.SplitN(n, ":", 2)[0])
							lab := labelFor(n, cat, false)
							if lab == "" {
								lab = classify(n)
							}
							if lab == "" || lab == "ID" {
								lab = map[bool]string{true: "UNTRUSTED", false: ""}[rhs[0].trust]
							}
							if lab != "" {
								tainted[n] = srcHit{label: lab, trust: rhs[0].trust, ev: ev}
							}
						}
					}
				} else if m := assignRe.FindStringSubmatch(l.S); m != nil {
					if all := append(append([]srcHit{}, srcs...), argHits...); len(all) > 0 {
						tainted[m[1]] = best(all)
					}
				}
				kind, _ := matchSink(l.S)
				hits := append(append([]srcHit{}, srcs...), argHits...)
				if kind != "" {
					for _, s := range hits {
						if changed || s.ev.Line != 0 && lineChanged(h, s.ev.Line) {
							conf := 0.9
							if s.ev.Line == l.N {
								conf = 1
							}
							add(s, kind, ev, nil, conf)
						}
					}
					continue
				}
				if !changed || len(hits) == 0 {
					continue
				}
				// One level forward: a sensitive value passed into a function whose body reaches a sink (a field handed to a helper that logs it).
				for _, cm := range callRe.FindAllStringSubmatch(l.S, 4) {
					name := cm[1][strings.LastIndexByte(cm[1], '.')+1:]
					if len(name) < 4 || strings.Contains(" if for while switch return function catch require then push map filter forEach ", " "+name+" ") {
						continue
					}
					body, ok := defs[name]
					if !ok && lookups < maxDefLookups {
						lookups++
						body = findDef(tree, name)
						defs[name] = body
					}
					if len(body) < 2 {
						continue
					}
					defPath, defLine := splitDefHeader(body[0])
					for i, bl := range body[1:] {
						if k, _ := matchSink(bl); k != "" {
							add(best(hits), k, Evidence{Path: defPath, Line: defLine + i, Code: clipLine(bl)},
								[]Evidence{{Path: defPath, Line: defLine, Code: clipLine(body[1])}}, 0.7)
						}
					}
				}
			}
		}
	}
	// Dedup by family + source + sink, keep the strongest; then the top N.
	sort.SliceStable(leads, func(i, j int) bool { return leads[i].Score > leads[j].Score })
	seen := map[string]bool{}
	out := []Lead{}
	for _, l := range leads {
		k := fmt.Sprintf("%s|%s:%d|%s:%d", l.Family, l.Source.Path, l.Source.Line, l.Sink.Path, l.Sink.Line)
		if seen[k] {
			continue
		}
		seen[k] = true
		for _, name := range sanitizers {
			if strings.Contains(l.Sink.Code, name) || strings.Contains(l.Source.Code, name) {
				l.Sanitizers = append(l.Sanitizers, name)
			}
		}
		out = append(out, l)
		if len(out) == maxLeads {
			break
		}
	}
	return out
}

func best(hits []srcHit) srcHit {
	b := hits[0]
	for _, h := range hits[1:] {
		if labelWeight[h.label] > labelWeight[b.label] || (h.trust && !b.trust && labelWeight[h.label] == labelWeight[b.label]) {
			b = h
		}
	}
	return b
}

func hunkChanges(h Hunk) bool { return firstChanged(h) > 0 }

func firstChanged(h Hunk) int {
	for _, l := range h.Lines {
		if l.T == "+" {
			return l.N
		}
		if l.T == "-" {
			return max(l.O, 1)
		}
	}
	return 0
}

func lineChanged(h Hunk, n int) bool {
	for _, l := range h.Lines {
		if l.T == "+" && l.N == n {
			return true
		}
	}
	return false
}

// findDef returns "path:line" then the body lines of a JS/Python function definition, found with git grep in the
// worktree. Leads may use PR-head code; facts never do.
func findDef(tree, name string) []string {
	re := fmt.Sprintf(`(function[[:space:]]+%[1]s[[:space:]]*\(|(^|[^A-Za-z0-9_$])%[1]s[[:space:]]*[:=][[:space:]]*(async[[:space:]]*)?(function|\()|def[[:space:]]+%[1]s[[:space:]]*\()`, regexp.QuoteMeta(name))
	out, err := git(tree, "grep", "-n", "-z", "-I", "-E", "-m", "1", re, "--", "*.js", "*.ts", "*.py", ":(exclude)**/node_modules/**", ":(exclude)**/*.min.js")
	if err != nil {
		return nil
	}
	path, start, _, ok := splitGrepPlain(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
	if !ok {
		return nil
	}
	b, err := readInTree(tree, path) // a PR symlink must not pull a file from outside the tree into a prompt
	if err != nil {
		return nil
	}
	lines := strings.Split(string(b), "\n")
	if start > len(lines) {
		return nil
	}
	body := []string{fmt.Sprintf("%s:%d", path, start)}
	depth, opened := 0, false
	for i := start - 1; i < len(lines) && i < start+150; i++ {
		body = append(body, lines[i])
		depth += strings.Count(lines[i], "{") - strings.Count(lines[i], "}")
		if strings.Contains(lines[i], "{") {
			opened = true
		}
		if opened && depth <= 0 {
			break
		}
	}
	return body
}

func splitDefHeader(h string) (string, int) {
	i := strings.LastIndexByte(h, ':')
	if i < 0 {
		return h, 0
	}
	var n int
	fmt.Sscan(h[i+1:], &n)
	return h[:i], n
}

// allowed: a confirmed allow fact covers this label and sink kind (and target, when the fact names one).
func allowed(cat []Fact, label, sinkKind, code string) bool {
	return allowReason(cat, label, sinkKind, code) != ""
}

func allowReason(cat []Fact, label, sinkKind, code string) string {
	for _, f := range cat {
		if f.Kind != "allow" || f.Status != "confirmed" || f.Attrs["sink_kind"] != sinkKind {
			continue
		}
		if label != f.Name && !strings.HasPrefix(label, f.Name+".") { // a narrower allow never covers a broader label
			continue
		}
		if t := f.Object; t != "" {
			t = strings.TrimPrefix(t, "env:")
			if !strings.Contains(code, t) {
				continue
			}
		}
		r := f.Attrs["reason"]
		if r == "" {
			r = "allowed flow"
		}
		return fmt.Sprintf("%s -> %s %s: %s", f.Name, sinkKind, f.Object, r)
	}
	return ""
}

func renderLeads(leads []Lead, n int, minScore float64) string {
	var b strings.Builder
	shown := 0
	for i, l := range leads {
		if shown == n || l.Score < minScore {
			continue
		}
		shown++
		fmt.Fprintf(&b, "L%d [%s %s -> %s] score %.1f\n", i+1, l.Family, l.Label, l.SinkKind, l.Score)
		fmt.Fprintf(&b, "  source: %s:%d  `%s`\n", l.Source.Path, l.Source.Line, l.Source.Code)
		for _, v := range l.Via {
			fmt.Fprintf(&b, "  enters: %s:%d  `%s`\n", v.Path, v.Line, v.Code)
		}
		if l.Sink.Code != "" { // a changed-sanitizer lead has no sink line
			fmt.Fprintf(&b, "  sink: %s:%d  `%s`\n", l.Sink.Path, l.Sink.Line, l.Sink.Code)
		}
		if len(l.Sanitizers) > 0 {
			fmt.Fprintf(&b, "  known sanitizer on path: %s (check its coverage)\n", strings.Join(l.Sanitizers, ", "))
		}
		fmt.Fprintf(&b, "  question: %s\n", l.Question)
	}
	return b.String()
}

// renderCatalog renders the facts a reviewer needs: named in the diff first, then confirmed, then on changed paths.
// Data, not instructions. The inline block is small; ctx/catalog.md gets the full list.
func renderCatalog(cat []Fact, changed map[string]bool, diff string, maxBytes int) string {
	named := map[string]bool{} // identifiers on changed lines: a substring match over the whole diff matched "data" everywhere
	for _, l := range strings.Split(diff, "\n") {
		if (strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-")) && !strings.HasPrefix(l, "+++") && !strings.HasPrefix(l, "---") {
			for _, id := range identRe.FindAllString(l, -1) {
				named[id] = true
			}
		}
	}
	rank := func(f Fact) int {
		r := 0
		name := f.Name[strings.LastIndexByte(f.Name, '.')+1:]
		if !named[name] {
			r += 8
		}
		if f.Kind == "data_class" { // sanitizers, sinks and allows named in the diff are what the reviewer must check
			r += 4
		}
		if f.Status != "confirmed" {
			r += 2
		}
		if len(f.Evidence) == 0 || !changed[f.Evidence[0].Path] {
			r++
		}
		return r
	}
	keep := []Fact{}
	for _, f := range cat {
		switch f.Kind {
		case "data_class", "sink", "sanitizer", "allow", "source", "note", "service":
			keep = append(keep, f)
		}
	}
	sort.SliceStable(keep, func(i, j int) bool { return rank(keep[i]) < rank(keep[j]) })
	var b strings.Builder
	if len(keep) > 0 {
		b.WriteString("Facts are unconfirmed unless marked (confirmed).\n")
	}
	for i, f := range keep {
		line := fmt.Sprintf("- %s %s", f.Kind, f.Name)
		if f.Object != "" {
			line += " -> " + f.Object
		}
		if k := f.Attrs["sink_kind"]; k != "" && f.Kind == "allow" {
			line = fmt.Sprintf("- allow %s -> %s %s", f.Name, k, f.Object)
		}
		var attrs []string
		for _, k := range []string{"kind", "destination", "covers", "types", "fields", "summary", "reason", "note"} {
			if v := f.Attrs[k]; v != "" {
				attrs = append(attrs, k+": "+strings.ReplaceAll(clip(v, 300), "\n", " "))
			}
		}
		if len(attrs) > 0 {
			line += " (" + strings.Join(attrs, "; ") + ")"
		}
		if len(f.Evidence) > 0 && f.Evidence[0].Line > 0 {
			line += fmt.Sprintf(" at %s:%d", f.Evidence[0].Path, f.Evidence[0].Line)
		}
		if f.Status == "confirmed" {
			line += " (confirmed)"
		}
		if b.Len()+len(line) > maxBytes {
			fmt.Fprintf(&b, "- ... %d more in catalog.md\n", len(keep)-i)
			break
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

var identRe = regexp.MustCompile(`[A-Za-z_$][\w$]*`)

// ---- flow findings ----

type FlowStep struct {
	Label string `json:"label,omitempty"` // source only
	Kind  string `json:"kind,omitempty"`  // sink only
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Code  string `json:"code"`
	Note  string `json:"note,omitempty"`
	Repo  string `json:"repo,omitempty"`
}

type FlowSanitizer struct {
	Name   string `json:"name"`
	Path   string `json:"path,omitempty"`
	Line   int    `json:"line,omitempty"`
	Covers string `json:"covers"` // yes | no | partial
	Why    string `json:"why"`
}

type Flow struct {
	Family     string          `json:"family,omitempty"`
	Source     FlowStep        `json:"source"`
	Hops       []FlowStep      `json:"hops,omitempty"`
	Sink       FlowStep        `json:"sink"`
	Sanitizers []FlowSanitizer `json:"sanitizers,omitempty"`
	Unverified []string        `json:"unverified,omitempty"`
}

func (f *Flow) steps() []*FlowStep {
	out := []*FlowStep{&f.Source}
	for i := range f.Hops {
		out = append(out, &f.Hops[i])
	}
	return append(out, &f.Sink)
}

type FlowCheck struct {
	Failures int
	Notes    []string // for the verifier
	Changed  bool     // a step or a listed sanitizer is on a changed line
	Allowed  string   // a confirmed allow fact covers it
}

// checkFlow is the flow gate: every step's code must be at its line (±3, then re-anchored), at least one step must be
// on a changed line, and confirmed allow facts and sanitizer coverage are applied. read returns a file's lines.
func checkFlow(read func(path string) []string, f *Flow, changed func(path string, line int) bool, cat []Fact) FlowCheck {
	var c FlowCheck
	for i, s := range f.steps() {
		if s.Repo != "" {
			c.Notes = append(c.Notes, fmt.Sprintf("step %d is in %s, which is not mounted: unchecked", i, s.Repo))
			continue
		}
		if n, ok := findLine(read(s.Path), s.Code, s.Line, 3); ok {
			s.Line = n
		} else {
			c.Failures++
			c.Notes = append(c.Notes, fmt.Sprintf("step %d (%s:%d) not found in the code", i, s.Path, s.Line))
			continue
		}
		if changed(s.Path, s.Line) {
			c.Changed = true
		}
	}
	for _, s := range f.Sanitizers {
		if s.Path != "" && changed(s.Path, s.Line) {
			c.Changed = true
		}
		for _, fact := range cat {
			if fact.Kind == "sanitizer" && fact.Status == "confirmed" && fact.Name == s.Name && s.Covers == "no" &&
				strings.Contains(fact.Attrs["covers"], f.Sink.Kind) {
				c.Notes = append(c.Notes, fmt.Sprintf("the review says %s does not cover this path, but the catalog says it covers %s: check that claim", s.Name, fact.Attrs["covers"]))
			}
		}
	}
	if f.Family != "integrity" {
		c.Allowed = allowReason(cat, f.Source.Label, f.Sink.Kind, f.Sink.Code)
	}
	return c
}

// findLine finds code at line, else within ±slack, nearest first. Whitespace runs are ignored, and a quote of at
// least 12 characters may be part of the line (models often cite the meaningful part of a long line).
func findLine(lines []string, code string, line, slack int) (int, bool) {
	code = squash(code)
	if code == "" || len(lines) == 0 {
		return 0, false
	}
	for d := 0; d <= slack; d++ {
		for _, n := range []int{line - d, line + d} {
			if n < 1 || n > len(lines) {
				continue
			}
			if l := squash(lines[n-1]); l == code || (len(code) >= 12 && strings.Contains(l, code)) {
				return n, true
			}
		}
	}
	return 0, false
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }
