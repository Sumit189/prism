package main

// The code graph's lexer (graph.go has the whole picture). Every language but Go is read by careful patterns, not a
// parser, and a pattern must never match inside a comment or a string: "fetch(" in a comment is no call, and a route
// in a docstring is no route. lexSource blanks comments and string contents (keeping every newline, so offsets and
// line numbers stay those of the file) and keeps each string's value by the offset of its opening quote. A pattern
// that ends at a string's opening quote reads that string's value with litAt.

import (
	"bytes"
	"sort"
)

// lexed is a file as the patterns see it.
type lexed struct {
	code  []byte         // the file, comments and string contents blanked, same length and lines
	lits  map[int]string // offset of a string literal's opening quote (or prefix) -> its value, escapes as written
	lines []int          // the offset each line starts at
	offs  []int          // the keys of lits, sorted (litOffs fills it on first use)
}

// litOffs is the string literals' offsets in order, so a lookup in a window of the file needn't read every literal.
func (lx *lexed) litOffs() []int {
	if lx.offs == nil {
		lx.offs = make([]int, 0, len(lx.lits))
		for off := range lx.lits {
			lx.offs = append(lx.offs, off)
		}
		sort.Ints(lx.offs)
	}
	return lx.offs
}

// lexSpec says what comments and strings look like in one language.
type lexSpec struct {
	line      []string // line comment openers
	block     bool     // /* ... */
	hashBlock bool     // ruby =begin ... =end
	quotes    string   // characters that open a string
	template  bool     // JS backtick strings with ${...}
	triple    bool     // """ ... """ (python, kotlin, java, c#) and ''' (python)
	rust      bool     // r#"..."# raw strings; 'a is a lifetime, not a char
	csharp    bool     // @"..." verbatim strings
	regex     bool     // JS /regex/ literals
	phpAttr   bool     // # is a comment, but #[ is an attribute
	sqlDash   bool     // -- comments
}

var lexSpecs = map[string]lexSpec{
	"go":         {line: []string{"//"}, block: true, quotes: "\"'`"},
	"javascript": {line: []string{"//"}, block: true, quotes: "\"'`", template: true, regex: true},
	"typescript": {line: []string{"//"}, block: true, quotes: "\"'`", template: true, regex: true},
	"java":       {line: []string{"//"}, block: true, quotes: "\"'", triple: true},
	"kotlin":     {line: []string{"//"}, block: true, quotes: "\"'", triple: true},
	"csharp":     {line: []string{"//"}, block: true, quotes: "\"'", triple: true, csharp: true},
	"rust":       {line: []string{"//"}, block: true, quotes: "\"'", rust: true},
	"php":        {line: []string{"//", "#"}, block: true, quotes: "\"'", phpAttr: true},
	"python":     {line: []string{"#"}, quotes: "\"'", triple: true},
	"ruby":       {line: []string{"#"}, hashBlock: true, quotes: "\"'`"},
	"proto":      {line: []string{"//"}, block: true, quotes: "\"'"},
	"graphql":    {line: []string{"#"}, quotes: "\"", triple: true},
	"sql":        {block: true, quotes: "'\"", sqlDash: true},
	"prisma":     {line: []string{"//"}, quotes: "\""},
}

func isIdent(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

// lexSource lexes src as lang (a language of lexSpecs; anything else is all code).
func lexSource(src []byte, lang string) *lexed {
	sp := lexSpecs[lang]
	code := bytes.Clone(src)
	lx := &lexed{code: code, lits: map[int]string{}}
	lx.lines = append(lx.lines, 0)
	for i, c := range src {
		if c == '\n' {
			lx.lines = append(lx.lines, i+1)
		}
	}
	blank := func(a, b int) {
		for k := max(a, 0); k < b && k < len(code); k++ {
			if code[k] != '\n' {
				code[k] = ' '
			}
		}
	}
	n := len(src)
	lastSig := byte(0) // the last non-space code character, for telling a JS regex from a division
	lastWord := ""
	i := 0
	for i < n {
		c := src[i]
		// comments
		if sp.block && c == '/' && i+1 < n && src[i+1] == '*' {
			end := bytes.Index(src[i+2:], []byte("*/"))
			e := n
			if end >= 0 {
				e = i + 2 + end + 2
			}
			blank(i, e)
			i = e
			continue
		}
		if sp.sqlDash && c == '-' && i+1 < n && src[i+1] == '-' {
			e := lineEnd(src, i)
			blank(i, e)
			i = e
			continue
		}
		if lc := lineComment(src, i, sp); lc {
			e := lineEnd(src, i)
			blank(i, e)
			i = e
			continue
		}
		if sp.hashBlock && c == '=' && (i == 0 || src[i-1] == '\n') && bytes.HasPrefix(src[i:], []byte("=begin")) {
			end := bytes.Index(src[i:], []byte("\n=end"))
			e := n
			if end >= 0 {
				e = lineEnd(src, i+end+1)
			}
			blank(i, e)
			i = e
			continue
		}
		// strings
		if sp.rust && c == 'r' && (i == 0 || !isIdent(src[i-1])) {
			j := i + 1
			for j < n && src[j] == '#' {
				j++
			}
			if j < n && src[j] == '"' {
				hashes := j - i - 1
				closer := append([]byte{'"'}, bytes.Repeat([]byte{'#'}, hashes)...)
				end := bytes.Index(src[j+1:], closer)
				e := n
				if end >= 0 {
					e = j + 1 + end
				}
				lx.lits[i] = string(src[j+1 : min(e, n)])
				blank(j+1, e)
				i = min(e+len(closer), n)
				lastSig = '"'
				continue
			}
		}
		if sp.csharp && (c == '@' || c == '$') && i+1 < n {
			j := i
			verbatim := false
			for j < n && (src[j] == '@' || src[j] == '$') && j-i < 2 {
				if src[j] == '@' {
					verbatim = true
				}
				j++
			}
			if j < n && src[j] == '"' && !(j+2 < n && src[j+1] == '"' && src[j+2] == '"') {
				e := j + 1
				for e < n {
					if src[e] == '"' {
						if verbatim && e+1 < n && src[e+1] == '"' {
							e += 2
							continue
						}
						break
					}
					if !verbatim && src[e] == '\\' {
						e += 2
						continue
					}
					e++
				}
				e = min(e, n)
				lx.lits[i] = string(src[j+1 : e])
				blank(j+1, e)
				i = min(e+1, n)
				lastSig = '"'
				continue
			}
		}
		if sp.regex && c == '/' && regexAllowed(lastSig, lastWord) {
			if e, ok := scanRegex(src, i); ok {
				blank(i+1, e-1)
				i = e
				lastSig = '/'
				continue
			}
		}
		if bytes.IndexByte([]byte(sp.quotes), c) >= 0 {
			if sp.rust && c == '\'' && !rustChar(src, i) { // a lifetime
				i++
				continue
			}
			if sp.triple && i+2 < n && src[i+1] == c && src[i+2] == c && (c == '"' || c == '\'') {
				closer := []byte{c, c, c}
				end := bytes.Index(src[i+3:], closer)
				e := n
				if end >= 0 {
					e = i + 3 + end
				}
				lx.lits[i] = string(src[i+3 : min(e, n)])
				blank(i+3, e)
				i = min(e+3, n)
				lastSig = c
				continue
			}
			e := scanString(src, i, sp.template && c == '`', lang == "go" && c == '`')
			lx.lits[i] = string(src[i+1 : max(i+1, e-1)])
			blank(i+1, e-1)
			i = e
			lastSig = c
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		if isIdent(c) {
			j := i
			for j < n && isIdent(src[j]) {
				j++
			}
			lastWord = string(src[i:j])
			lastSig = src[j-1]
			i = j
			continue
		}
		lastSig, lastWord = c, ""
		i++
	}
	return lx
}

// lineComment: a line comment starts at i.
func lineComment(src []byte, i int, sp lexSpec) bool {
	for _, p := range sp.line {
		if !bytes.HasPrefix(src[i:], []byte(p)) {
			continue
		}
		if p == "#" && sp.phpAttr && i+1 < len(src) && src[i+1] == '[' {
			return false
		}
		return true
	}
	return false
}

func lineEnd(src []byte, i int) int {
	if k := bytes.IndexByte(src[i:], '\n'); k >= 0 {
		return i + k
	}
	return len(src)
}

// scanString returns the offset just past the string opened at i. Backslashes escape, except in Go raw strings; a
// newline ends an unterminated one-line string (so one stray quote can't blank the rest of the file). A JS template
// runs to its closing backtick, past ${...} with its braces.
func scanString(src []byte, i int, template, raw bool) int {
	q := src[i]
	n := len(src)
	depth := 0
	for j := i + 1; j < n; j++ {
		c := src[j]
		switch {
		case !raw && c == '\\':
			j++
		case template && c == '$' && j+1 < n && src[j+1] == '{':
			depth++
			j++
		case template && depth > 0 && c == '}':
			depth--
		case c == q && depth == 0:
			return j + 1
		case c == '\n' && !template && !raw && q != '`':
			return j
		}
	}
	return n
}

// rustChar: the ' at i opens a char literal ('a', '\n', '\u{1F600}'), not a lifetime ('a).
func rustChar(src []byte, i int) bool {
	if i+1 < len(src) && src[i+1] == '\\' {
		return true
	}
	for k := i + 2; k < len(src) && k <= i+5; k++ {
		if src[k] == '\'' {
			return true
		}
		if src[k] == '\n' || src[k] == ' ' {
			return false
		}
	}
	return false
}

// regexAllowed: after this code, a / opens a regex literal rather than dividing.
func regexAllowed(last byte, word string) bool {
	switch word {
	case "return", "typeof", "case", "do", "else", "in", "of", "void", "yield", "await", "delete", "throw", "new":
		return true
	}
	if word != "" {
		return false
	}
	return last == 0 || bytes.IndexByte([]byte("(,=:[!&|?{};+-*%<>~^"), last) >= 0
}

// scanRegex returns the offset past the regex literal at i, when one is there (one line, closed).
func scanRegex(src []byte, i int) (int, bool) {
	if i+1 < len(src) && (src[i+1] == '/' || src[i+1] == '*') {
		return 0, false
	}
	class := false
	for j := i + 1; j < len(src); j++ {
		switch c := src[j]; {
		case c == '\n':
			return 0, false
		case c == '\\':
			j++
		case c == '[':
			class = true
		case c == ']':
			class = false
		case c == '/' && !class:
			j++
			for j < len(src) && isIdent(src[j]) { // flags
				j++
			}
			return j, true
		}
	}
	return 0, false
}

// lineAt is the 1-based line of offset off.
func (lx *lexed) lineAt(off int) int {
	return sort.Search(len(lx.lines), func(k int) bool { return lx.lines[k] > off })
}

// litAt is the string literal whose opening quote is at off or after it past blanks, if one is there.
func (lx *lexed) litAt(off int) (string, int, bool) {
	for off < len(lx.code) && (lx.code[off] == ' ' || lx.code[off] == '\t' || lx.code[off] == '\n' || lx.code[off] == '\r') {
		off++
	}
	if s, ok := lx.lits[off]; ok {
		return s, off, true
	}
	// a prefixed literal (f"...", r'...', b"...", @"...", $"...") is keyed at its prefix
	for k := off - 1; k >= 0 && k >= off-2; k-- {
		if s, ok := lx.lits[k]; ok {
			return s, k, true
		}
	}
	if off+2 < len(lx.code) {
		for k := off + 1; k <= off+2; k++ {
			if s, ok := lx.lits[k]; ok && isIdent(lx.code[off]) {
				return s, k, true
			}
		}
	}
	return "", 0, false
}

// matchBrace returns the offset of the brace closing the one at open (in lx.code, where strings and comments are
// blank), or -1.
func (lx *lexed) matchBrace(open int) int {
	depth := 0
	for k := open; k < len(lx.code); k++ {
		switch lx.code[k] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return -1
}

// lineText is line ln (1-based) of the lexed code.
func (lx *lexed) lineText(ln int) string {
	if ln < 1 || ln > len(lx.lines) {
		return ""
	}
	a := lx.lines[ln-1]
	b := len(lx.code)
	if ln < len(lx.lines) {
		b = lx.lines[ln] - 1
	}
	return string(lx.code[a:max(a, b)])
}
