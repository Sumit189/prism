package main

// Same change suggested: a change this pull request makes that probably belongs in another listed repository too, one
// that doesn't depend on this one but has the same code. A bug fixed in a helper the other repository has a copy of; a
// dependency bumped here (a security fix above all) that it still pins at the old version; a check added to an
// endpoint whose twin there lacks it.
//
// Go finds them, without a model, in the read-only default-branch checkouts of the related repositories (related.go):
//   - code: the lines this pull request removes or changes, with the nearest meaningful line on each side, are
//     normalized (whitespace and comments gone, names that may be renamed numbered in order of appearance) and looked
//     for in files of the same language there; the function a change sits in is also matched whole, so a copied
//     helper is found even when the change is one line. Blank lines, imports and boilerplate (a lone brace, a bare
//     "return", Go's "if err != nil {") never anchor a match; any other one-line change counts.
//   - dependencies: a version this pull request bumps (a direct dependency, or any one whose old version had a known
//     advisory) that the other repository's manifests or lockfiles (advisory_deps.go) still have older.
//
// A model then reads each code match where it is and words it, or says the change doesn't apply there (kept, marked
// dropped, never shown as a suggestion). Model answers carry over to the next review of the pull request by
// fingerprint, so a push doesn't pay for them again; matches the money ran out for are listed unchecked and checked on
// the next run. They are ranked security fix, bug fix, dependency bump, other, and listed under "Other repositories" in
// the summary, the sticky comment and the review page: never inline, never counted as findings of this pull request.
//
// Privacy: only the related repositories the pull request's audience may read are checked out (relatedForAudience),
// so only those are searched; posting one checks that rule again. A person posts a suggestion (a comment in the pull
// request's conversation) or bypasses it, like a finding: both are decisions (category same-change), and one set aside
// is not suggested again.

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// SameChange is one suggestion: the change at PRPath:PRLine probably belongs at Repo's Path:Line too.
type SameChange struct {
	ID          string       `json:"id"`
	Kind        string       `json:"kind"`  // security | bug | dependency | other
	Match       string       `json:"match"` // how Go found it: function | lines | dependency
	Repo        string       `json:"repo"`  // the other repository, owner/name
	Head        string       `json:"head,omitempty"`
	Path        string       `json:"path"`
	Line        int          `json:"line"`
	EndLine     int          `json:"end_line,omitempty"`
	Code        string       `json:"code"`    // the matching lines there, as written
	CodeAt      int          `json:"code_at"` // the line Code starts at
	PRPath      string       `json:"pr_path"`
	PRLine      int          `json:"pr_line,omitempty"`
	Change      string       `json:"change,omitempty"` // this pull request's change, as a short diff
	Dep         *SameDep     `json:"dep,omitempty"`
	Title       string       `json:"title"`
	Body        string       `json:"body"`
	Checked     bool         `json:"checked,omitempty"` // a model read it there and said it applies; for a dependency, Go read the version
	Dropped     bool         `json:"dropped,omitempty"` // the model said it doesn't apply there (Why)
	Why         string       `json:"why,omitempty"`
	Fingerprint string       `json:"fingerprint"`
	Outcome     string       `json:"outcome,omitempty"` // posted | dismissed | accepted
	Bypassed    *FindingNote `json:"bypassed,omitempty"`
	PostedURL   string       `json:"posted_url,omitempty"`
}

// SameDep is a dependency bump the other repository hasn't made.
type SameDep struct {
	Eco    string `json:"ecosystem"`
	Name   string `json:"name"`
	From   string `json:"from"` // this pull request's old version
	To     string `json:"to"`
	Have   string `json:"have"` // the version the other repository has
	Approx bool   `json:"approx,omitempty"`
	Fixes  string `json:"fixes,omitempty"` // the advisory the old version had, when the bump fixes one
}

const sameCategory = "same-change" // the decisions' category

var sameKindRank = map[string]int{"security": 0, "bug": 1, "dependency": 2, "other": 3}

var sameKindLabel = map[string]string{"security": "Security fix", "bug": "Bug fix", "dependency": "Dependency bump", "other": "Same code"}

// ----- normalizing code -----

// sameLine is one line of a file as detection compares it: blank, comment-only, import and punctuation-only lines are
// left out. Tokens: \x01name a name that may be renamed, \x02 a literal, \x03name a fixed name (a call, a member, a
// declaration), anything else a keyword or punctuation.
type sameLine struct {
	n      int
	toks   []string
	anchor bool // meaningful enough to anchor a match: not boilerplate
}

// sameKeywords is the fallback for a language sameLangKeywords doesn't list. A word that is a keyword in one language
// is an ordinary name in another (`in`, `self`, `match`, `end`, `val` and `type` are common Go or JavaScript names), so
// each language family reads its own reserved words: a name that one keeps fixed can't be renamed in another.
var sameKeywords = set(
	// shared by most languages
	"if", "else", "for", "while", "do", "switch", "case", "default", "break", "continue", "return", "try", "catch", "finally",
	"throw", "new", "class", "interface", "enum", "struct", "public", "private", "protected", "static", "final", "const",
	"var", "let", "true", "false", "null", "nil", "None", "True", "False", "undefined", "this", "self", "Self", "super",
	"void", "async", "await", "yield", "in", "of", "is", "as", "not", "and", "or", "type", "import", "package", "export",
	"from", "extends", "implements", "abstract", "override", "readonly", "typeof", "instanceof", "delete",
	// Go
	"func", "go", "defer", "chan", "select", "range", "map", "fallthrough", "goto", "iota", "error", "string", "int",
	"int64", "int32", "uint", "uint64", "byte", "rune", "bool", "float64", "any",
	// Python, Ruby
	"def", "elif", "except", "raise", "pass", "lambda", "with", "assert", "global", "nonlocal", "del", "end", "begin",
	"rescue", "ensure", "unless", "elsif", "then", "module",
	// Rust, Kotlin, C#, Java, PHP
	"fn", "mut", "impl", "pub", "use", "mod", "match", "trait", "where", "loop", "move", "ref", "crate", "fun", "val",
	"when", "object", "using", "namespace", "function", "echo", "boolean", "double", "long", "char", "float", "short",
	"number", "unknown", "never")

// sameLangKeywords: each language family's reserved words (and, for Go, its predeclared types and constants), keyed
// as sameFamily names the family.
var sameLangKeywords = map[string]map[string]bool{
	"go": set("break", "case", "chan", "const", "continue", "default", "defer", "else", "fallthrough", "for", "func", "go",
		"goto", "if", "import", "interface", "map", "package", "range", "return", "select", "struct", "switch", "type", "var",
		"true", "false", "nil", "iota", "error", "string", "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16",
		"uint32", "uint64", "uintptr", "byte", "rune", "bool", "float32", "float64", "complex64", "complex128", "any"),
	"js": set("break", "case", "catch", "class", "const", "continue", "debugger", "default", "delete", "do", "else", "enum",
		"export", "extends", "false", "finally", "for", "function", "if", "import", "in", "instanceof", "new", "null", "return",
		"super", "switch", "this", "throw", "true", "try", "typeof", "var", "void", "while", "with", "yield", "let", "static",
		"async", "await", "of", "undefined", "implements", "interface", "package", "private", "protected", "public", "as",
		"from", "type", "readonly", "abstract", "override", "declare", "namespace", "keyof", "never", "unknown", "any",
		"number", "string", "boolean"),
	"python": set("False", "None", "True", "and", "as", "assert", "async", "await", "break", "class", "continue", "def",
		"del", "elif", "else", "except", "finally", "for", "from", "global", "if", "import", "in", "is", "lambda", "nonlocal",
		"not", "or", "pass", "raise", "return", "try", "while", "with", "yield", "self", "match", "case"),
	"ruby": set("BEGIN", "END", "alias", "and", "begin", "break", "case", "class", "def", "defined", "do", "else", "elsif",
		"end", "ensure", "false", "for", "if", "in", "module", "next", "nil", "not", "or", "redo", "rescue", "retry", "return",
		"self", "super", "then", "true", "undef", "unless", "until", "when", "while", "yield"),
	"rust": set("as", "async", "await", "break", "const", "continue", "crate", "dyn", "else", "enum", "extern", "false", "fn",
		"for", "if", "impl", "in", "let", "loop", "match", "mod", "move", "mut", "pub", "ref", "return", "self", "Self",
		"static", "struct", "super", "trait", "true", "type", "unsafe", "use", "where", "while"),
	"java": set("abstract", "assert", "boolean", "break", "byte", "case", "catch", "char", "class", "const", "continue",
		"default", "do", "double", "else", "enum", "extends", "final", "finally", "float", "for", "goto", "if", "implements",
		"import", "instanceof", "int", "interface", "long", "native", "new", "package", "private", "protected", "public",
		"return", "short", "static", "strictfp", "super", "switch", "synchronized", "this", "throw", "throws", "transient",
		"try", "void", "volatile", "while", "true", "false", "null", "var", "record", "yield"),
	"kotlin": set("as", "break", "class", "continue", "do", "else", "false", "for", "fun", "if", "in", "interface", "is",
		"null", "object", "package", "return", "super", "this", "throw", "true", "try", "typealias", "typeof", "val", "var",
		"when", "while", "catch", "finally", "import", "where", "abstract", "override", "private", "protected", "public",
		"internal", "open", "sealed", "companion", "const", "lateinit", "suspend", "inline", "enum"),
	"csharp": set("abstract", "as", "base", "bool", "break", "byte", "case", "catch", "char", "checked", "class", "const",
		"continue", "decimal", "default", "delegate", "do", "double", "else", "enum", "event", "explicit", "extern", "false",
		"finally", "fixed", "float", "for", "foreach", "goto", "if", "implicit", "in", "int", "interface", "internal", "is",
		"lock", "long", "namespace", "new", "null", "object", "operator", "out", "override", "params", "private", "protected",
		"public", "readonly", "ref", "return", "sbyte", "sealed", "short", "sizeof", "stackalloc", "static", "string", "struct",
		"switch", "this", "throw", "true", "try", "typeof", "uint", "ulong", "unchecked", "unsafe", "ushort", "using",
		"virtual", "void", "volatile", "while", "var", "async", "await"),
	"php": set("abstract", "and", "array", "as", "break", "callable", "case", "catch", "class", "clone", "const", "continue",
		"declare", "default", "do", "echo", "else", "elseif", "empty", "enddeclare", "endfor", "endforeach", "endif",
		"endswitch", "endwhile", "extends", "final", "finally", "fn", "for", "foreach", "function", "global", "goto", "if",
		"implements", "include", "instanceof", "insteadof", "interface", "isset", "list", "match", "namespace", "new", "or",
		"print", "private", "protected", "public", "readonly", "require", "return", "static", "switch", "throw", "trait", "try",
		"unset", "use", "var", "while", "xor", "yield", "true", "false", "null", "self", "parent"),
}

// sameFamily groups languages whose code is copied between each other.
func sameFamily(lang string) string {
	switch lang {
	case "javascript", "typescript":
		return "js"
	case "", "manifest":
		return ""
	}
	return lang
}

func isQuoteByte(c byte) bool { return c == '"' || c == '\'' || c == '`' }

// normalizeSource reads src as lang into sameLines, in order.
func normalizeSource(src []byte, lang string) []sameLine {
	lx := lexSource(src, lang)
	code := lx.code
	keywords := sameLangKeywords[sameFamily(lang)]
	if keywords == nil {
		keywords = sameKeywords
	}
	per := make([][]string, len(lx.lines))
	ln := 0
	add := func(off int, t string) {
		for ln+1 < len(lx.lines) && lx.lines[ln+1] <= off {
			ln++
		}
		per[ln] = append(per[ln], t)
	}
	prevByte := func(i int) (byte, int) { // the code byte before i on its line, past spaces
		for i--; i >= 0 && (code[i] == ' ' || code[i] == '\t'); i-- {
		}
		if i < 0 || code[i] == '\n' {
			return 0, i
		}
		return code[i], i
	}
	for i := 0; i < len(code); {
		c := code[i]
		if v, ok := lx.lits[i]; ok { // a string literal, its value kept: then past its prefix, quotes and blanked text
			add(i, "\x02"+v)
			j := i
			for j < len(code) && j-i < 3 && !isQuoteByte(code[j]) {
				j++
			}
			for j < len(code) && isQuoteByte(code[j]) {
				j++
			}
			for j < len(code) && (code[j] == ' ' || code[j] == '\t' || code[j] == '\n' || code[j] == '\r') {
				j++
			}
			for j < len(code) && (isQuoteByte(code[j]) || code[j] == '#') {
				j++
			}
			i = max(j, i+1)
			continue
		}
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c >= '0' && c <= '9':
			j := i
			for j < len(code) && (isIdent(code[j]) || code[j] == '.') {
				j++
			}
			add(i, "\x02"+string(code[i:j]))
			i = j
		case isIdent(c):
			j := i
			for j < len(code) && isIdent(code[j]) {
				j++
			}
			w := string(code[i:j])
			k := j
			for k < len(code) && (code[k] == ' ' || code[k] == '\t') {
				k++
			}
			pb, at := prevByte(i)
			member := pb == '.' || (pb == ':' && at > 0 && code[at-1] == ':') || (pb == '>' && at > 0 && code[at-1] == '-')
			switch {
			case keywords[w]:
				add(i, w)
			case member || (k < len(code) && code[k] == '('):
				add(i, "\x03"+w)
			default:
				add(i, "\x01"+w)
			}
			i = j
		default:
			add(i, string(c))
			i++
		}
	}
	var out []sameLine
	block := "" // inside a multi-line import: the token that ends it
	for i, toks := range per {
		if len(toks) == 0 {
			continue
		}
		if block != "" {
			if slices.Contains(toks, block) {
				block = ""
			}
			continue
		}
		if imp, until := importLine(toks); imp {
			block = until
			continue
		}
		words, anchor := false, false
		for _, t := range toks {
			switch {
			case t == "\x01err":
				words = true
			case t[0] == '\x01' || t[0] == '\x02' || t[0] == '\x03':
				words, anchor = true, true
			case isIdent(t[0]):
				words = true
			}
		}
		if words {
			out = append(out, sameLine{n: i + 1, toks: toks, anchor: anchor})
		}
	}
	return out
}

// importLine: the tokens are an import (or a package clause); until is the token that ends a multi-line one.
func importLine(toks []string) (bool, string) {
	lit := slices.ContainsFunc(toks, func(t string) bool { return t[0] == '\x02' })
	switch toks[0] {
	case "package":
		return true, ""
	case "import", "use":
		switch {
		case len(toks) > 1 && toks[1] == "(" && !slices.Contains(toks, ")"): // Go's import block
			return true, ")"
		case slices.Contains(toks, "{") && !slices.Contains(toks, "}"): // import {\n a,\n} from "x"; use a::{\n b,\n};
			return true, "}"
		}
		return true, ""
	case "mod": // Rust: mod x; (mod x { is code)
		return toks[len(toks)-1] == ";", ""
	case "using": // C#: using X; (using (...) is code)
		return !slices.Contains(toks, "("), ""
	case "from": // Python: from x import y
		return slices.Contains(toks, "import"), ""
	case "export": // export { a } from "x"
		return slices.Contains(toks, "from") && lit, ""
	case "\x01require", "\x03require", "\x01require_relative", "\x03require_relative": // Ruby, CommonJS
		return lit, ""
	}
	// const x = require("y")
	if i := slices.Index(toks, "\x03require"); i > 0 && lit {
		return true, ""
	}
	return false, ""
}

// sameCanon is lines as one string, the names that may be renamed numbered in order of first appearance: two runs of
// lines with the same canon are the same code, names aside, renamed consistently.
func sameCanon(lines [][]string) string {
	names := map[string]int{}
	var b strings.Builder
	for _, toks := range lines {
		for _, t := range toks {
			if t[0] == '\x01' {
				k, ok := names[t]
				if !ok {
					k = len(names)
					names[t] = k
				}
				fmt.Fprintf(&b, "\x01%d ", k)
				continue
			}
			b.WriteString(t)
			b.WriteByte(' ')
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// sameShape is one line with every name that may be renamed alike: the index a match starts from.
func sameShape(toks []string) string {
	var b strings.Builder
	for _, t := range toks {
		if t[0] == '\x01' {
			t = "\x01"
		}
		b.WriteString(t)
		b.WriteByte(' ')
	}
	return b.String()
}

func toksOf(ls []sameLine) [][]string {
	out := make([][]string, len(ls))
	for i, l := range ls {
		out[i] = l.toks
	}
	return out
}

// fnBody is a function's lines with its own name made anonymous, so a copy under another name matches.
func fnBody(ls []sameLine, decl int, name string) [][]string {
	out := toksOf(ls)
	for i, l := range ls {
		if l.n == decl {
			t := slices.Clone(l.toks)
			for k := range t {
				if t[k] == "\x03"+name || t[k] == "\x01"+name {
					t[k] = "\x03"
				}
			}
			out[i] = t
		}
	}
	return out
}

func sameHash(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// ----- this pull request's changes -----

// changeBlock is one run of removed and added lines of the pull request, and what to look for elsewhere.
type changeBlock struct {
	path, lang string
	prLine     int
	window     [][]string // the base side's lines: the nearest anchor before, the removed lines, the nearest anchor after
	remFrom    int        // the removed lines in window: [remFrom, remTo); empty for a pure addition
	remTo      int
	fnHash     string // the base side's enclosing function, normalized ("" when none)
	fnOff      int    // where window starts in that function
	change     string // the diff of the block, with the hunk's context around it
	key        string // canon of the block, for fingerprints
}

// prChangeBlocks reads each changed source file at the merge base and the head, and turns its hunks into blocks.
func prChangeBlocks(tree, mergeBase string, files []*DiffFile) []changeBlock {
	var out []changeBlock
	for _, f := range files {
		lang := langOf(f.Path)
		if sameFamily(lang) == "" || f.Status == "added" || f.Status == "deleted" || graphSkipPath(f.Path) != "" {
			continue
		}
		old := cmp.Or(f.OldPath, f.Path)
		baseSrc, err := gitTree(tree, "cat-file", "blob", mergeBase+":"+old)
		if err != nil || graphSkipContent(old, []byte(baseSrc)) != "" {
			continue
		}
		headSrc, _ := os.ReadFile(filepath.Join(tree, f.Path))
		base, head := normalizeSource([]byte(baseSrc), lang), normalizeSource(headSrc, lang)
		var fns []GSym
		for _, s := range extractFile(old, []byte(baseSrc)).Syms {
			if s.Kind == "func" || s.Kind == "method" {
				fns = append(fns, s)
			}
		}
		for _, h := range f.Hunks {
			out = append(out, hunkBlocks(f.Path, lang, h, base, head, fns)...)
		}
	}
	return out
}

func sameLineIndex(ls []sameLine) map[int]int {
	m := make(map[int]int, len(ls))
	for i, l := range ls {
		m[l.n] = i
	}
	return m
}

// hunkBlocks splits a hunk into its runs of changed lines.
func hunkBlocks(path, lang string, h Hunk, base, head []sameLine, fns []GSym) []changeBlock {
	bi, hi := sameLineIndex(base), sameLineIndex(head)
	var out []changeBlock
	lastO := 0
	if m := hunkRe.FindStringSubmatch(h.Header); m != nil {
		fmt.Sscan(m[1], &lastO)
		lastO--
	}
	for i := 0; i < len(h.Lines); {
		if h.Lines[i].T != "-" && h.Lines[i].T != "+" {
			if h.Lines[i].O > 0 {
				lastO = h.Lines[i].O
			}
			i++
			continue
		}
		j := i
		var rem, add []int // indexes into base and head of the block's lines that count
		prLine := 0
		for ; j < len(h.Lines) && (h.Lines[j].T == "-" || h.Lines[j].T == "+"); j++ {
			l := h.Lines[j]
			if l.T == "-" {
				if k, ok := bi[l.O]; ok {
					rem = append(rem, k)
				}
			} else {
				if prLine == 0 {
					prLine = l.N
				}
				if k, ok := hi[l.N]; ok {
					add = append(add, k)
				}
			}
		}
		ins := lastO // a pure addition goes after this base line
		for k := i; k < j; k++ {
			if h.Lines[k].T == "-" {
				lastO = h.Lines[k].O
			}
		}
		var remT, addT [][]string
		for _, k := range rem {
			remT = append(remT, base[k].toks)
		}
		for _, k := range add {
			addT = append(addT, head[k].toks)
		}
		if prLine == 0 && j < len(h.Lines) { // a removal: the line after it
			prLine = h.Lines[j].N
		}
		if b, ok := makeBlock(base, rem, ins, remT, addT, fns); ok {
			b.path, b.lang, b.prLine = path, lang, prLine
			b.change = blockDiff(h.Lines, i, j)
			out = append(out, b)
		}
		i = j
	}
	return out
}

// makeBlock finds the window to look for: the removed lines that count with the nearest anchor on each side (a pure
// addition, or a change whose removed lines are all punctuation, is anchored on both sides of where it goes).
func makeBlock(base []sameLine, rem []int, ins int, remT, addT [][]string, fns []GSym) (changeBlock, bool) {
	if len(remT) == 0 && len(addT) == 0 { // whitespace, comments or imports only
		return changeBlock{}, false
	}
	lo, hi := -1, -2
	if len(rem) > 0 {
		lo, hi = rem[0], rem[len(rem)-1]
	} else {
		lo = len(base)
		for k, l := range base {
			if l.n > ins {
				lo = k
				break
			}
		}
		hi = lo - 1
	}
	before, after := -1, len(base)
	for k := lo - 1; k >= 0; k-- {
		if base[k].anchor {
			before = k
			break
		}
	}
	for k := hi + 1; k < len(base); k++ {
		if base[k].anchor {
			after = k
			break
		}
	}
	if len(rem) == 0 && (before < 0 || after >= len(base)) { // nothing to say where it goes
		return changeBlock{}, false
	}
	from, to := max(before, 0), min(after, len(base)-1)
	if before < 0 {
		from = lo
	}
	if after >= len(base) {
		to = hi
	}
	if to < from {
		return changeBlock{}, false
	}
	b := changeBlock{window: toksOf(base[from : to+1]), remFrom: lo - from, remTo: hi + 1 - from}
	// the same window after the change: names count where they are, so "return lo" to "return hi" is a change
	changed := append(append(slices.Clone(b.window[:b.remFrom]), addT...), b.window[b.remTo:]...)
	if sameCanon(changed) == sameCanon(b.window) { // reformatted, or a name changed everywhere at once
		return changeBlock{}, false
	}
	b.key = sameCanon(b.window) + "\x00" + sameCanon(changed)
	// the enclosing function, matched whole elsewhere: the innermost one holding the change
	at := ins
	if len(rem) > 0 {
		at = base[lo].n
	}
	var fn *GSym
	for k := range fns {
		s := &fns[k]
		if s.Line <= at && at <= s.End && (fn == nil || s.End-s.Line < fn.End-fn.Line) {
			fn = s
		}
	}
	if fn != nil {
		fs, fe := -1, -1
		for k, l := range base {
			if l.n >= fn.Line && l.n <= fn.End {
				if fs < 0 {
					fs = k
				}
				fe = k
			}
		}
		if fs >= 0 && from >= fs && to <= fe {
			b.fnHash = sameHash(sameCanon(fnBody(base[fs:fe+1], fn.Line, fn.Name)))
			b.fnOff = from - fs
		}
	}
	return b, true
}

// blockDiff is lines [i, j) of a hunk with up to three lines of its context on each side.
func blockDiff(ls []DiffLine, i, j int) string {
	var b strings.Builder
	for k := max(0, i-3); k < min(len(ls), j+3); k++ {
		if k < i || k >= j {
			if ls[k].T == "-" || ls[k].T == "+" {
				continue
			}
		}
		t := ls[k].T
		if t == "" {
			t = " "
		}
		b.WriteString(t + ls[k].S + "\n")
	}
	return b.String()
}

// ----- the other repository's code -----

type sameFile struct {
	path  string
	lines []sameLine
	raw   []string
}

// sameIndex is one checkout's source files of the families the pull request changed.
type sameIndex struct {
	files  []sameFile
	shapes map[string][][2]int // a line's shape -> (file, line index)
	fns    map[string][][2]int // a function's normalized body -> (file, index of its first line)
}

func buildSameIndex(dir string, families map[string]bool) *sameIndex {
	ix := &sameIndex{shapes: map[string][][2]int{}, fns: map[string][][2]int{}}
	fs, err := listTree(dir)
	if err != nil {
		return ix
	}
	for _, tf := range fs {
		lang := langOf(tf.path)
		if !families[sameFamily(lang)] {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, tf.path))
		if err != nil || graphSkipContent(tf.path, src) != "" {
			continue
		}
		ls := normalizeSource(src, lang)
		if len(ls) == 0 {
			continue
		}
		fi := len(ix.files)
		ix.files = append(ix.files, sameFile{path: tf.path, lines: ls, raw: strings.Split(string(src), "\n")})
		for k, l := range ls {
			if l.anchor {
				s := sameShape(l.toks)
				ix.shapes[s] = append(ix.shapes[s], [2]int{fi, k})
			}
		}
		for _, s := range extractFile(tf.path, src).Syms {
			if s.Kind != "func" && s.Kind != "method" {
				continue
			}
			fs, fe := -1, -1
			for k, l := range ls {
				if l.n >= s.Line && l.n <= s.End {
					if fs < 0 {
						fs = k
					}
					fe = k
				}
			}
			if fs >= 0 {
				h := sameHash(sameCanon(fnBody(ls[fs:fe+1], s.Line, s.Name)))
				ix.fns[h] = append(ix.fns[h], [2]int{fi, fs})
			}
		}
	}
	return ix
}

// sameIndexes keeps the indexes of each related repository's checkout, by repository and language families. The
// checkout is per commit (rl.Dir names it), so an index holds until that repository's main branch moves: every
// review of every pull request reuses it instead of reading and parsing the whole repository again. A new checkout
// of a repository replaces its entries.
var sameIndexes = struct {
	sync.Mutex
	m map[string]sameIndexEntry // "<repo>|<families>"
}{m: map[string]sameIndexEntry{}}

type sameIndexEntry struct {
	dir string
	ix  *sameIndex // read only once built: reviews share it
}

func sameIndexFor(rl Related, families map[string]bool) *sameIndex {
	repo := strings.ToLower(rl.Repo)
	key := repo + "|" + strings.Join(slices.Sorted(maps.Keys(families)), ",")
	sameIndexes.Lock()
	e, ok := sameIndexes.m[key]
	sameIndexes.Unlock()
	if ok && e.dir == rl.Dir {
		return e.ix
	}
	ix := buildSameIndex(rl.Dir, families)
	sameIndexes.Lock()
	for k, old := range sameIndexes.m { // the repository's older checkouts: their indexes are no use now
		if strings.HasPrefix(k, repo+"|") && old.dir != rl.Dir {
			delete(sameIndexes.m, k)
		}
	}
	sameIndexes.m[key] = sameIndexEntry{rl.Dir, ix}
	sameIndexes.Unlock()
	return ix
}

// codeMatches finds the blocks in one related checkout.
func codeMatches(rl Related, blocks []changeBlock, ix *sameIndex) []*SameChange {
	var out []*SameChange
	seen := map[string]bool{}
	add := func(b changeBlock, fi, start int, how string) {
		f := ix.files[fi]
		w := f.lines[start : start+len(b.window)]
		spot := w
		if b.remTo > b.remFrom {
			spot = w[b.remFrom:b.remTo]
		}
		k := f.path + ":" + fmt.Sprint(spot[0].n)
		if seen[k] {
			return
		}
		seen[k] = true
		first, last := w[0].n, w[len(w)-1].n
		s := &SameChange{Kind: "other", Match: how, Repo: rl.Repo, Head: rl.Head, Path: f.path, Line: spot[0].n, CodeAt: first,
			Code: strings.Join(f.raw[first-1:min(last, len(f.raw))], "\n"), PRPath: b.path, PRLine: b.prLine, Change: b.change,
			Fingerprint: sameHash(rl.Repo + "|" + f.path + "|" + b.key)[:12]}
		if e := spot[len(spot)-1].n; e > s.Line {
			s.EndLine = e
		}
		what := "the same code"
		if how == "function" {
			what = "a copy of the function"
		}
		s.Title = fmt.Sprintf("Same change in %s", rl.Repo)
		s.Body = fmt.Sprintf("`%s` has %s this pull request changes in `%s`, at `%s:%d`: the change probably belongs there too.", rl.Repo, what, b.path, f.path, s.Line)
		out = append(out, s)
	}
	for _, b := range blocks {
		if b.fnHash != "" {
			for _, at := range ix.fns[b.fnHash] {
				if at[1]+b.fnOff+len(b.window) <= len(ix.files[at[0]].lines) {
					add(b, at[0], at[1]+b.fnOff, "function")
				}
			}
		}
		want := sameCanon(b.window)
		for _, at := range ix.shapes[sameShape(b.window[0])] {
			ls := ix.files[at[0]].lines
			if at[1]+len(b.window) <= len(ls) && sameCanon(toksOf(ls[at[1]:at[1]+len(b.window)])) == want {
				add(b, at[0], at[1], "lines")
			}
		}
	}
	return out
}

// ----- dependencies -----

// depBump is a dependency this pull request moves to a newer version.
type depBump struct {
	eco, name, from, to, fixes string
}

// prDepBumps: the direct dependencies this pull request bumps, and any whose old version had a known advisory.
func prDepBumps(tree, mergeBase string, adv *prAdvisories) []depBump {
	changes, all, err := prDepChanges(tree, mergeBase)
	if err != nil || len(changes) == 0 {
		return nil
	}
	private := privatePatterns()
	base, head := map[string][]Dep{}, map[string][]Dep{}
	for _, c := range changes {
		fp, _ := depFileParser(c.Path)
		if !fp.lock && manifestCovered(c.Path, fp.eco, all) {
			continue
		}
		if c.Base != nil {
			for _, d := range parseDepFile(c.Path, c.Base, private) {
				base[d.pkgID()] = append(base[d.pkgID()], d)
			}
		}
		if c.Head != nil {
			for _, d := range parseDepFile(c.Path, c.Head, private) {
				head[d.pkgID()] = append(head[d.pkgID()], d)
			}
		}
	}
	newest := func(ds []Dep) (Dep, bool) {
		best := ds[0]
		direct := false
		for _, d := range ds {
			direct = direct || d.Direct
			if cmpVersion(d.Version, best.Version) > 0 {
				best = d
			}
		}
		return best, direct
	}
	var out []depBump
	for _, id := range sortedKeys(head) {
		if len(base[id]) == 0 {
			continue // added, not bumped
		}
		h, direct := newest(head[id])
		b, _ := newest(base[id])
		if cmpVersion(h.Version, b.Version) <= 0 {
			continue
		}
		bump := depBump{eco: h.Eco, name: h.Name, from: b.Version, to: h.Version}
		if adv != nil && adv.view != nil {
			for _, f := range adv.view.Fixed {
				if f.Eco == h.Eco && f.Package == h.Name && f.From == b.Version {
					bump.fixes = cmp.Or(f.CVE, f.ID)
					break
				}
			}
		}
		if direct || bump.fixes != "" {
			out = append(out, bump)
		}
	}
	return out
}

// depMatches: the related checkout's dependency files that still have an older version of a bumped dependency.
func depMatches(rl Related, bumps []depBump) []*SameChange {
	ls, err := git(rl.Dir, "ls-files", "-z")
	if err != nil {
		return nil
	}
	var files []string
	for _, p := range strings.Split(ls, "\x00") {
		if _, ok := depFileParser(p); ok && !depSkipDir(p) {
			files = append(files, p)
		}
	}
	private := privatePatterns()
	var out []*SameChange
	for _, p := range files {
		fp, _ := depFileParser(p)
		if !fp.lock && manifestCovered(p, fp.eco, files) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(rl.Dir, p))
		if err != nil {
			continue
		}
		raw := strings.Split(string(src), "\n")
		seen := map[string]bool{}
		for _, d := range parseDepFile(p, src, private) {
			for _, b := range bumps {
				if d.Eco != b.eco || d.Name != b.name || cmpVersion(d.Version, b.to) >= 0 || seen[d.pkgID()+d.Version] {
					continue
				}
				seen[d.pkgID()+d.Version] = true
				s := &SameChange{Kind: "dependency", Match: "dependency", Repo: rl.Repo, Head: rl.Head, Path: p, Line: d.Line, CodeAt: d.Line,
					Dep: &SameDep{Eco: b.eco, Name: b.name, From: b.from, To: b.to, Have: d.Version, Approx: d.Approx, Fixes: b.fixes}, Checked: true,
					Fingerprint: sameHash(rl.Repo + "|" + p + "|" + d.pkgID() + "|" + b.to)[:12]}
				if d.Line > 0 && d.Line <= len(raw) {
					s.Code = strings.TrimRight(raw[d.Line-1], "\r")
				}
				have := "has " + d.Version
				if d.Approx {
					have = "allows " + d.Version
				}
				s.Title = fmt.Sprintf("Bump %s to %s in %s", b.name, b.to, rl.Repo)
				s.Body = fmt.Sprintf("This pull request moves `%s` from %s to %s. `%s` still %s in `%s`.", b.name, b.from, b.to, rl.Repo, have, p)
				if b.fixes != "" && cmpVersion(d.Version, b.from) <= 0 {
					s.Kind = "security"
					s.Body += fmt.Sprintf(" %s %s has %s, which the bump fixes; %s is no newer, so it is probably affected too.", b.name, b.from, b.fixes, d.Version)
				}
				out = append(out, s)
			}
		}
	}
	return out
}

// ----- in a review -----

// sameInput is what detection reads.
type sameInput struct {
	self, tree, mergeBase, ctxDir string
	num                           int
	files                         []*DiffFile
	related                       []Related // already only those the audience may read (relatedForAudience)
	adv                           *prAdvisories
	decided                       []Decision
	prev                          *Review // the review this one continues from: its suggestions' model answers carry over
	stale                         bool    // prev was made with other prompts or another model: only what people did carries
	preset                        Preset
}

// findSameChanges is Go's detection over every related checkout.
func findSameChanges(in sameInput) []*SameChange {
	var blocks []changeBlock
	families := map[string]bool{}
	if len(in.files) > 0 {
		blocks = prChangeBlocks(in.tree, in.mergeBase, in.files)
		for _, b := range blocks {
			families[sameFamily(b.lang)] = true
		}
	}
	bumps := prDepBumps(in.tree, in.mergeBase, in.adv)
	var out []*SameChange
	for _, rl := range in.related {
		if rl.Dir == "" || strings.EqualFold(rl.Repo, in.self) {
			continue
		}
		if len(blocks) > 0 {
			out = append(out, codeMatches(rl, blocks, sameIndexFor(rl, families))...)
		}
		if len(bumps) > 0 {
			out = append(out, depMatches(rl, bumps)...)
		}
	}
	return out
}

// startSameChange runs detection and the model's check beside the review pass; the function it returns waits for them.
func (r *Review) startSameChange(ctx context.Context, in sameInput) func() []*SameChange {
	if len(in.related) == 0 || r.pin != "" {
		return func() []*SameChange { return nil }
	}
	ch := make(chan []*SameChange, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				log.Printf("same-change check of %s panicked: %v", r.ID, p)
				ch <- nil
			}
		}()
		ss := findSameChanges(in)
		carrySame(ss, in)
		if len(ss) > 0 {
			r.emit(Event{Phase: "review", Message: fmt.Sprintf("Same change suggested in other repositories: %d places to check", len(ss))})
			r.checkSameChanges(ctx, ss, in)
		}
		ch <- rankSame(ss)
	}()
	return func() []*SameChange {
		select {
		case ss := <-ch:
			return ss
		case <-ctx.Done():
			return nil
		}
	}
}

// carrySame brings over what an earlier review of the pull request learned of each suggestion (the model's answer,
// what a person did), and what people decided on it in this repository: one set aside is not suggested again.
func carrySame(ss []*SameChange, in sameInput) {
	prev := map[string]SameChange{}
	if in.prev != nil {
		in.prev.mu.Lock()
		for _, s := range in.prev.SameChange {
			prev[s.Fingerprint] = *s
		}
		in.prev.mu.Unlock()
	}
	for _, s := range ss {
		if p, ok := prev[s.Fingerprint]; ok {
			if s.Dep == nil && (p.Checked || p.Dropped) && !in.stale {
				s.Kind, s.Title, s.Body, s.Checked, s.Dropped, s.Why = p.Kind, p.Title, p.Body, p.Checked, p.Dropped, p.Why
			}
			s.Outcome, s.Bypassed, s.PostedURL = p.Outcome, p.Bypassed, p.PostedURL
		}
		for _, d := range in.decided {
			if d.Category != sameCategory || d.Fingerprint != s.Fingerprint {
				continue
			}
			switch {
			case setAsideOutcome(d.Outcome):
				s.Outcome = d.Outcome
				if s.Bypassed == nil {
					s.Bypassed = &FindingNote{By: d.By, At: d.At, Reason: d.Reason}
				}
			case postedOutcome(d.Outcome) && d.PR == in.num && s.Outcome == "":
				s.Outcome = "posted"
			}
		}
	}
}

var sameSchema = object(obj{"suggestions": array(object(obj{
	"id": str, "applies": obj{"type": "boolean"}, "kind": enum("security", "bug", "other"), "title": str, "body": str, "reason": str,
}, "id", "applies", "kind", "title", "body", "reason"))}, "suggestions")

type sameAnswer struct {
	Suggestions []struct {
		ID      string `json:"id"`
		Applies bool   `json:"applies"`
		Kind    string `json:"kind"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		Reason  string `json:"reason"`
	} `json:"suggestions"`
}

// checkSameChanges asks the model, one run per repository, whether each code match it hasn't judged yet applies there.
// A run that fails (the budget, a time-out) leaves its matches unchecked; the next review asks again.
func (r *Review) checkSameChanges(ctx context.Context, ss []*SameChange, in sameInput) {
	byRepo := map[string][]*SameChange{}
	for _, s := range ss {
		if s.Dep == nil && !s.Checked && !s.Dropped && s.Outcome == "" {
			byRepo[s.Repo] = append(byRepo[s.Repo], s)
		}
	}
	dirs := map[string]string{}
	for _, rl := range in.related {
		dirs[rl.Repo] = rl.Dir
	}
	// one run per repository, at most three side by side (as the verifiers): a shared library with many dependents
	// must not start a model process for each at once. Each writes only its own places.
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for n, repo := range sortedKeys(byRepo) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r.checkSameRepo(ctx, n, repo, dirs[repo], byRepo[repo], in)
		}()
	}
	wg.Wait()
}

// checkSameRepo is one repository's model run.
func (r *Review) checkSameRepo(ctx context.Context, n int, repo, dir string, cs []*SameChange, in sameInput) {
	byID := map[string]*SameChange{}
	var b strings.Builder
	for i, s := range cs {
		id := fmt.Sprintf("c%d", i+1)
		byID[id] = s
		fmt.Fprintf(&b, "### %s\n\nThis pull request, `%s` (around line %d):\n\n%s\n`%s` has the same code at `%s:%d`:\n\n%s\n",
			id, s.PRPath, s.PRLine, strings.Join(fenced("diff", strings.TrimRight(s.Change, "\n")), "\n"), repo, s.Path, s.Line,
			strings.Join(fenced("", strings.TrimRight(hunkContext(readLines(filepath.Join(dir, s.Path)), s.Line, 12, nil), "\n")), "\n"))
	}
	vars := map[string]string{"repo": repo, "dir": dir, "self": in.self, "ctx": in.ctxDir, "candidates": b.String()}
	var out sameAnswer
	st := &RunStats{Pass: "samechange", Model: resolveModel(cmp.Or(in.preset.ReviewModel, mainModel()))}
	err := runModel(ctx, ModelRun{Prompt: fill(prompt("samechange.md"), vars), Schema: sameSchema, Dir: in.tree, AddDirs: []string{dir, in.ctxDir},
		Model: in.preset.ReviewModel, Effort: in.preset.VerifyEffort, MaxTurns: 10 + 5*len(cs), MaxBudgetUSD: in.preset.VerifyBudget * float64(len(cs)),
		Timeout: 10 * time.Minute, Log: filepath.Join(r.dir(), fmt.Sprintf("run-samechange-%d.jsonl", n+1)), Stats: st,
		Activity: func(a string) { r.emit(Event{Phase: "review", Agent: "same change", Activity: a}) }}, &out)
	r.addRun(st, err)
	if err != nil {
		r.emit(Event{Phase: "review", Message: fmt.Sprintf("Same-change check of %s didn't finish (%v): its places are listed unchecked", repo, err)})
		return
	}
	for _, a := range out.Suggestions {
		s := byID[a.ID]
		if s == nil {
			continue
		}
		s.Why = clipRunes(strings.TrimSpace(a.Reason), 1000)
		if !a.Applies {
			s.Dropped = true
			continue
		}
		s.Checked = true
		if _, ok := sameKindRank[a.Kind]; ok {
			s.Kind = a.Kind
		}
		if t := clipRunes(strings.TrimSpace(firstLine(a.Title)), 200); t != "" {
			s.Title = t
		}
		if t := clipRunes(strings.TrimSpace(a.Body), 2000); t != "" {
			s.Body = t
		}
	}
}

// readLines is a file's lines (nil when it can't be read).
func readLines(p string) []string {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	return strings.Split(string(b), "\n")
}

// rankSame orders suggestions security fix, bug fix, dependency bump, other; checked before unchecked; then by place.
// It numbers them s1, s2, ...
func rankSame(ss []*SameChange) []*SameChange {
	slices.SortStableFunc(ss, func(a, b *SameChange) int {
		return cmp.Or(cmp.Compare(sameKindRank[a.Kind], sameKindRank[b.Kind]), boolRank(a.Checked, b.Checked),
			strings.Compare(a.Repo, b.Repo), strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line))
	})
	for i, s := range ss {
		s.ID = fmt.Sprintf("s%d", i+1)
	}
	return ss
}

// ----- rendering -----

// sameShown is what a summary lists: not ruled out by the model, not set aside by a person. The caller holds r.mu.
func sameShown(r *Review) []*SameChange {
	var out []*SameChange
	for _, s := range r.SameChange {
		if !s.Dropped && !setAsideOutcome(s.Outcome) {
			out = append(out, s)
		}
	}
	return out
}

func (s *SameChange) where() string {
	if s.EndLine > s.Line {
		return fmt.Sprintf("%s:%d-%d", s.Path, s.Line, s.EndLine)
	}
	return fmt.Sprintf("%s:%d", s.Path, s.Line)
}

// sameChangeSummary is the "Same change suggested" list of the review summary's "Other repositories" section: each
// with where it is and its matching lines. The caller holds r.mu.
func sameChangeSummary(r *Review) []string {
	ss := sameShown(r)
	if len(ss) == 0 {
		return nil
	}
	L := []string{fmt.Sprintf("**Same change suggested** · %d", len(ss)), "",
		"These repositories don't depend on this one but have the same code, so the change probably belongs there too. Not counted as findings of this pull request."}
	for _, s := range ss {
		note := ""
		if !s.Checked {
			note = " (not checked by a model)"
		}
		L = append(L, "", safeText(fmt.Sprintf("- **%s** · `%s` `%s` · %s%s", sameKindLabel[s.Kind], s.Repo, s.where(), sentence(s.Title), note)),
			"  "+safeText(strings.ReplaceAll(strings.TrimSpace(s.Body), "\n", " ")))
		if strings.TrimSpace(s.Code) != "" {
			lang := langOf(s.Path)
			if lang == "manifest" {
				lang = ""
			}
			var code []string
			for _, l := range fenced(lang, strings.TrimRight(s.Code, "\n")) {
				code = append(code, "  "+strings.ReplaceAll(l, "\n", "\n  "))
			}
			L = append(L, "", safeText(strings.Join(code, "\n")))
		}
	}
	return L
}

// sameChangeSticky is the sticky comment's "Same change suggested" table. The caller holds r.mu.
func sameChangeSticky(r *Review) string {
	ss := sameShown(r)
	if len(ss) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Same change suggested** · %d\n\n| Kind | Where | Change |\n|---|---|---|\n", len(ss))
	for _, s := range ss {
		fmt.Fprintf(&b, "| %s | `%s` `%s` | %s |\n", sameKindLabel[s.Kind], mdCell(s.Repo, 80), mdCell(s.where(), 120), mdCell(s.Title, 120))
	}
	return b.String() + "\n"
}

// sameChangeComment is what "Post comment" puts in the pull request's conversation.
func sameChangeComment(s *SameChange) string {
	var L []string
	L = append(L, fmt.Sprintf("**Same change suggested in `%s`** · %s", s.Repo, sameKindLabel[s.Kind]), "", "**"+sentence(s.Title)+"**", "", strings.TrimSpace(s.Body))
	if strings.TrimSpace(s.Code) != "" {
		lang := langOf(s.Path)
		if lang == "manifest" {
			lang = ""
		}
		L = append(L, "", fmt.Sprintf("`%s`:", s.where()), "")
		L = append(L, fenced(lang, strings.TrimRight(s.Code, "\n"))...)
	}
	if s.PRPath != "" && s.Dep == nil {
		at := s.PRPath
		if s.PRLine > 0 {
			at += fmt.Sprintf(":%d", s.PRLine)
		}
		L = append(L, "", fmt.Sprintf("The change in this pull request: `%s`.", at))
	}
	return strings.Join(L, "\n")
}

// ----- posting and bypassing -----

// sameByID is the review's suggestion with that id, or nil. The caller holds rv.mu.
func sameByID(rv *Review, id string) *SameChange {
	for _, s := range rv.SameChange {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// sameDecision is a decision row for a suggestion. The caller holds rv.mu.
func sameDecision(rv *Review, s *SameChange, outcome string) Decision {
	sev := map[string]string{"security": "high", "bug": "medium"}[s.Kind]
	status := "uncertain"
	if s.Checked {
		status = "verified"
	}
	return Decision{At: time.Now().Format(time.RFC3339), Repo: rv.PR.Owner + "/" + rv.PR.Repo, PR: rv.PR.Number, ReviewID: rv.ID,
		HeadSHA: rv.PR.HeadSHA, FindingID: s.ID, Fingerprint: s.Fingerprint, Path: s.Repo + ":" + s.Path, Line: s.Line,
		Title: s.Title, Text: clipRunes(s.Body, 1000), Category: sameCategory, Severity: cmp.Or(sev, "low"), Status: status,
		Outcome: outcome, CrossRepo: true}
}

// sameVisible: other's code may be quoted on self's pull requests (relatedForAudience's rule, asked again now).
func sameVisible(self, other string) bool {
	o, n, _ := strings.Cut(self, "/")
	m, err := repoMetaOf(o, n)
	return len(relatedForAudience(err == nil && m.Private, []Related{{Repo: other}}, func(string) {})) == 1
}

// sameBusy holds the suggestions (by pull request and fingerprint) a person is posting right now: a second click, or a
// Bypass, waits for it. The review's own posting flag isn't borrowed: autoPost and Post read it as "this review is
// being posted".
var sameBusy sync.Map

func samePostKey(pr PRInfo, fp string) string {
	return strings.ToLower(fmt.Sprintf("%s/%s#%d/%s", pr.Owner, pr.Repo, pr.Number, fp))
}

// postSameChange posts one suggestion in the pull request's conversation (body: the text a person edited, or "")
// and records the decision. The comment carries the suggestion's marker, and the pull request is read before and
// after a failed post (commentLanded): GitHub never gets the same suggestion twice.
func postSameChange(rv *Review, id, body string) (string, error) {
	if why := reviewStale(rv); why != "" {
		return "", codeErr{409, "post from the newest review of this pull request: " + why}
	}
	rv.mu.Lock()
	s := sameByID(rv, id)
	switch {
	case s == nil:
		rv.mu.Unlock()
		return "", codeErr{400, "unknown suggestion " + id}
	case rv.Replay:
		rv.mu.Unlock()
		return "", codeErr{409, "an evaluation replay is never posted"}
	case s.Dropped:
		rv.mu.Unlock()
		return "", codeErr{400, "the model said this change doesn't apply there"}
	case setAsideOutcome(s.Outcome):
		rv.mu.Unlock()
		return "", codeErr{409, "this suggestion was bypassed"}
	case s.Outcome != "":
		rv.mu.Unlock()
		return "", codeErr{409, "this suggestion is already on the pull request"}
	}
	if strings.TrimSpace(body) == "" {
		body = sameChangeComment(s)
	}
	pr, other, fp := rv.PR, s.Repo, s.Fingerprint
	key := samePostKey(pr, fp)
	if _, busy := sameBusy.LoadOrStore(key, true); busy {
		rv.mu.Unlock()
		return "", codeErr{409, "this suggestion is being posted right now"}
	}
	rv.mu.Unlock()
	defer sameBusy.Delete(key)
	if !sameVisible(pr.Owner+"/"+pr.Repo, other) {
		return "", codeErr{403, other + " may be private and this repository is public: its code can't be quoted here"}
	}
	if err := checkPostable(pr.Owner, pr.Repo, pr.Number); err != nil {
		return "", err
	}
	url, landed, err := commentLanded(pr, "same:"+fp)
	if err != nil {
		return "", codeErr{502, "couldn't read the pull request's comments before posting: " + postWhy(err)}
	}
	if !landed {
		_, url, err = askComment(pr.Owner, pr.Repo, pr.Number, withMarker(withMarker(safeText(clipRunes(body, 60000)), sameMarker(fp)), summaryMarker))
		if err != nil {
			if url, landed, _ = commentLanded(pr, "same:"+fp); !landed { // GitHub may have taken it and lost the answer
				return "", err
			}
		}
	}
	rv.mu.Lock()
	if s = sameByID(rv, id); s == nil || s.Outcome != "" {
		rv.mu.Unlock()
		return url, nil
	}
	s.Outcome, s.PostedURL = "posted", url
	d := sameDecision(rv, s, "posted")
	rv.mu.Unlock()
	rv.save()
	recordDecisions(d.Repo, d)
	return url, nil
}

// bypassSameChange sets a suggestion aside: dismissed (prism is wrong) or accepted (right, but fine as it is there).
func bypassSameChange(rv *Review, id string, accepted bool, note *FindingNote, teach string) error {
	rv.mu.Lock()
	s := sameByID(rv, id)
	switch {
	case s == nil:
		rv.mu.Unlock()
		return codeErr{400, "unknown suggestion " + id}
	case s.Outcome != "" && !setAsideOutcome(s.Outcome):
		rv.mu.Unlock()
		return codeErr{409, "this suggestion is already on the pull request"}
	case setAsideOutcome(s.Outcome): // a double click or a second tab: one choice is one decision, not two
		rv.mu.Unlock()
		return codeErr{409, "this suggestion is already set aside"}
	}
	key := samePostKey(rv.PR, s.Fingerprint)
	if _, busy := sameBusy.LoadOrStore(key, true); busy { // being posted: the Post would overwrite this decision
		rv.mu.Unlock()
		return codeErr{409, "this suggestion is being posted right now; try again in a moment"}
	}
	defer sameBusy.Delete(key)
	s.Outcome = map[bool]string{true: "accepted", false: "dismissed"}[accepted]
	s.Bypassed = note
	d := sameDecision(rv, s, s.Outcome)
	d.Source, d.By, d.Reason = "bypass", note.By, strings.TrimSpace(teach)
	rv.mu.Unlock()
	rv.save()
	recordDecisions(d.Repo, d)
	return nil
}

func sameChangeRoutes(api registrar) {
	// action "post": a comment in the pull request's conversation; "bypass": set aside, with why (and an optional rule)
	api("POST /api/reviews/{id}/same/{sid}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Action string `json:"action"`
			Body   string `json:"body"`
			Kind   string `json:"kind"` // bypass: why, accepted | notours | na | wrong (bypassKinds, as a finding's Bypass)
			Note   string `json:"note"` // bypass, optional: the person's reason, and the repo's new rule
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		sid, me := r.PathValue("sid"), whoFrom(r)
		noteAudit(r, "", "pr", fmt.Sprintf("%s/%s#%d", rv.PR.Owner, rv.PR.Repo, rv.PR.Number), "suggestion", sid, "action", in.Action)
		switch in.Action {
		case "post":
			if !mayPost(me) {
				return nil, codeErr{403, "sign in to post a comment"}
			}
			url, err := postSameChange(rv, sid, in.Body)
			if err != nil {
				return nil, postErr("couldn't post the comment", err)
			}
			return map[string]string{"url": url}, nil
		case "bypass":
			// the same reasons as a finding's Bypass, and the server writes the label, the outcome and the rule: the page
			// sends only which reason and the note
			k, ok := bypassKinds[in.Kind]
			if !ok {
				return nil, codeErr{400, "choose why it is bypassed"}
			}
			by, note := cmp.Or(me.Name, auditActor(r)), bypassRule(in.Note)
			bp := &FindingNote{By: by, At: time.Now().Format(time.RFC3339), Reason: k.Label}
			if note != "" {
				bp.Reason += ": " + note
			}
			if err := bypassSameChange(rv, sid, k.Accept, bp, note); err != nil {
				return nil, err
			}
			out := map[string]any{"ok": true}
			if note == "" {
				return out, nil
			}
			rv.mu.Lock()
			sc := *sameByID(rv, sid)
			rv.mu.Unlock()
			rule := fmt.Sprintf("%s (re: the same change in %s %s)", note, sc.Repo, sc.Path)
			noteAudit(r, "", "rule", rule)
			if (sc.Kind == "security" || protectedNote(note)) && !me.Admin { // security is taught only through an admin, as a finding's Bypass
				proposeFromReply(rv.PR.Owner, rv.PR.Repo, rv.PR.Number, &Finding{Title: sc.Title, Category: "security", Fingerprint: sc.Fingerprint}, rule, by)
				out["learned"] = "proposal"
				return out, nil
			}
			out["learned"] = "rule"
			return out, addLearningAs(rv.PR.Owner, rv.PR.Repo, rule, rv.PR.URL, nil, ruleMeta{By: by, Source: srcBypass, PRs: []int{rv.PR.Number}, Note: "Bypass note on the same change"})
		}
		return nil, codeErr{400, `action must be "post" or "bypass"`}
	})
}
