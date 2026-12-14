package main

// The code graph's extractors: one file in, its symbols, references and interfaces out (graph.go stores them and
// builds the repository's graph). Go is parsed exactly with go/parser (graph_go.go). Every other language is read by
// lexical patterns over lexSource's output, so comments and strings never match:
//   - symbols (functions, methods, classes, types, interfaces) with their line span: braces matched in the blanked
//     code (JS/TS, Java, Kotlin, Rust, C#, PHP), indentation (Python), or the matching `end` (Ruby);
//   - calls by name ("foo(" and ".foo("), each with the symbol it is in. A call is matched to a definition by its
//     name only, never by type, so two functions with one name share their callers: call edges are approximate;
//   - imports, resolved to files of the repository afterwards (resolveImports, graph.go);
//   - interfaces (graph_iface.go): HTTP routes and calls, gRPC, GraphQL, topics, tables, config keys, packages.

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// GSym is one symbol a file defines.
type GSym struct {
	Name     string
	Kind     string // func | method | class | struct | interface | type | enum | trait | module | service | message
	Parent   string // the class, struct or impl a method belongs to
	Exported bool
	Line     int
	End      int
}

func (s GSym) qual() string {
	if s.Parent != "" {
		return s.Parent + "." + s.Name
	}
	return s.Name
}

// GRef is one reference from a file: a call or use by name, made inside symbol Sym (-1: at file level).
type GRef struct {
	Kind string // call | uses | import
	To   string // the name called or used; for an import the file or directory it resolved to ("" when it didn't)
	Spec string // import: what the code wrote ("./api", "github.com/prism/lib", "app.models")
	Line int
	Sym  int
}

// GIface is one interface a file exposes or consumes (graph_iface.go has the kinds).
type GIface struct {
	Kind   string
	Key    string
	Detail string // e.g. the client (fetch, axios), "defines"/"uses" for a table, "method guessed"
	Line   int
	Sym    int
}

// FileGraph is everything one file contributes.
type FileGraph struct {
	Path    string
	Lang    string
	Syms    []GSym
	Refs    []GRef
	Ifaces  []GIface
	Imports []GRef // Kind "import", To filled in by resolveImports

	sha   string // the blob read, and its size (graph.go)
	bytes int
	seen  map[GIface]bool // what addIface added (Kind, Key and Line set): a lookup, not a scan of Ifaces per add
}

// enclosing is the innermost symbol whose span holds line, or -1.
func (fg *FileGraph) enclosing(line int) int {
	best := -1
	for i, s := range fg.Syms {
		if s.Line <= line && line <= s.End && (best < 0 || s.End-s.Line < fg.Syms[best].End-fg.Syms[best].Line) {
			best = i
		}
	}
	return best
}

func (fg *FileGraph) addIface(kind, key, detail string, line int) {
	if key == "" || len(key) > 300 {
		return
	}
	k := GIface{Kind: kind, Key: key, Line: line}
	if fg.seen == nil {
		fg.seen = map[GIface]bool{}
		for _, x := range fg.Ifaces {
			fg.seen[GIface{Kind: x.Kind, Key: x.Key, Line: x.Line}] = true
		}
	}
	if fg.seen[k] {
		return
	}
	fg.seen[k] = true
	fg.Ifaces = append(fg.Ifaces, GIface{Kind: kind, Key: key, Detail: detail, Line: line, Sym: fg.enclosing(line)})
}

// langOf names a file's language for the graph, "manifest" for a package manifest, or "" for a file it skips.
func langOf(p string) string {
	base := path.Base(p)
	switch {
	case base == "go.mod", base == "package.json", base == "pyproject.toml", base == "Cargo.toml", base == "pom.xml",
		base == "build.gradle", base == "build.gradle.kts", base == "Gemfile", base == "composer.json",
		strings.HasSuffix(base, ".gemspec"), strings.HasSuffix(base, ".csproj"),
		strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"):
		return "manifest"
	}
	switch strings.ToLower(path.Ext(base)) {
	case ".go":
		return "go"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".py":
		return "python"
	case ".java":
		return "java"
	case ".kt", ".kts":
		return "kotlin"
	case ".rb", ".rake":
		return "ruby"
	case ".rs":
		return "rust"
	case ".cs":
		return "csharp"
	case ".php":
		return "php"
	case ".proto":
		return "proto"
	case ".graphql", ".gql", ".graphqls":
		return "graphql"
	case ".sql":
		return "sql"
	case ".prisma":
		return "prisma"
	}
	return ""
}

// extractFile reads one file of the repository. It never fails: what it can't read it leaves out.
func extractFile(p string, src []byte) *FileGraph {
	fg := &FileGraph{Path: p, Lang: langOf(p)}
	switch fg.Lang {
	case "":
		return fg
	case "manifest":
		extractManifest(fg, src)
		return fg
	case "go":
		if extractGo(fg, src) {
			lx := lexSource(src, "go")
			lexIfaces(fg, lx, src)
			return fg
		}
		// a file go/parser refuses (a template, a syntax error) is read like the others
	}
	lx := lexSource(src, fg.Lang)
	switch fg.Lang {
	case "python":
		pySymbols(fg, lx)
	case "ruby":
		rubySymbols(fg, lx)
	case "proto":
		protoExtract(fg, lx)
	case "graphql":
		graphqlSchema(fg, lx, string(src))
	case "sql":
		sqlTables(fg, string(src), 1)
		return fg
	case "prisma":
		prismaExtract(fg, lx)
		return fg
	default:
		braceSymbols(fg, lx)
		if fg.Lang == "javascript" || fg.Lang == "typescript" {
			commonJSExports(fg, string(lx.code))
		}
	}
	if fg.Lang != "proto" && fg.Lang != "graphql" {
		lexCalls(fg, lx)
		lexImports(fg, lx)
	}
	lexIfaces(fg, lx, src)
	if len(fg.Refs) > maxRefsPerFile {
		fg.Refs = fg.Refs[:maxRefsPerFile]
	}
	annotated(fg, lx)
	return fg
}

var (
	cjsObjRe  = regexp.MustCompile(`\bmodule\.exports\s*=\s*\{([^{}]*)\}`)
	cjsNameRe = regexp.MustCompile(`\b(?:module\.)?exports\.([A-Za-z_$][\w$]*)\s*=|\bmodule\.exports\s*=\s*([A-Za-z_$][\w$]*)\s*;?\s*$`)
)

// commonJSExports marks the top-level symbols a CommonJS file exports (module.exports = { a, b: c }, exports.a = …).
func commonJSExports(fg *FileGraph, code string) {
	names := map[string]bool{}
	for _, m := range cjsObjRe.FindAllStringSubmatch(code, -1) {
		for _, part := range strings.Split(m[1], ",") {
			k, v, ok := strings.Cut(part, ":")
			if ok {
				k = v
			}
			if k = strings.TrimSpace(k); k != "" {
				names[k] = true
			}
		}
	}
	for _, line := range strings.Split(code, "\n") {
		for _, m := range cjsNameRe.FindAllStringSubmatch(line, -1) {
			names[m[1]], names[m[2]] = true, true
		}
	}
	for i, sym := range fg.Syms {
		if sym.Parent == "" && names[sym.Name] {
			fg.Syms[i].Exported = true
		}
	}
}

// annotated gives an interface found on an annotation, decorator or attribute line (@GetMapping, @app.get,
// [HttpPost]) to the function it decorates: the symbol starting within the next few lines.
func annotated(fg *FileGraph, lx *lexed) {
	for i, x := range fg.Ifaces {
		t := strings.TrimSpace(lx.lineText(x.Line))
		if !strings.HasPrefix(t, "@") && !strings.HasPrefix(t, "[") && !strings.HasPrefix(t, "#[") {
			continue
		}
		for j, s := range fg.Syms {
			if s.Line > x.Line && s.Line <= x.Line+4 && (x.Sym < 0 || s.Line > fg.Syms[x.Sym].Line) {
				fg.Ifaces[i].Sym = j
				break
			}
		}
	}
}

const maxRefsPerFile = 5000

// ----- symbols: brace languages -----

type symPat struct {
	re     *regexp.Regexp
	kind   string
	name   int // submatch with the name
	public func(m string) bool
	member bool // only inside a class, struct, impl or interface
}

var (
	reJSExport = func(m string) bool { return strings.Contains(m, "export") }
	rePublic   = func(m string) bool { return strings.Contains(m, "public") }
	symPats    = map[string][]symPat{
		"javascript": jsPats, "typescript": jsPats,
		"java": {
			{re: regexp.MustCompile(`(?m)^[ \t]*((?:public|private|protected|abstract|final|static|sealed|non-sealed|strictfp)\s+)*(class|interface|enum|record|@interface)\s+([A-Za-z_]\w*)`), kind: "class", name: 3, public: rePublic},
			{re: regexp.MustCompile(`(?m)^[ \t]*((?:public|private|protected|static|final|abstract|synchronized|native|default|strictfp)\s+)*(?:<[^>]+>\s+)?[\w<>\[\],.?]+(?:\s*<[^>]*>)?(?:\[\])*\s+([a-zA-Z_]\w*)\s*\([^;{}]*\)\s*(?:throws\s+[\w.,\s]+)?\{`), kind: "method", name: 2, public: rePublic, member: true},
			{re: regexp.MustCompile(`(?m)^[ \t]*((?:public|private|protected)\s+)([A-Z]\w*)\s*\([^;{}]*\)\s*(?:throws\s+[\w.,\s]+)?\{`), kind: "method", name: 2, public: rePublic, member: true},
		},
		"csharp": {
			{re: regexp.MustCompile(`(?m)^[ \t]*((?:public|private|protected|internal|abstract|sealed|static|partial|readonly|file|ref)\s+)*(class|interface|enum|struct|record)\s+([A-Za-z_]\w*)`), kind: "class", name: 3, public: rePublic},
			{re: regexp.MustCompile(`(?m)^[ \t]*((?:public|private|protected|internal|static|virtual|override|abstract|async|sealed|new|extern|unsafe|partial)\s+)+[\w<>\[\],.?]+(?:<[^>]*>)?\s+([A-Za-z_]\w*)\s*(?:<[^>]*>)?\([^;{}]*\)\s*(?:where[^{]+)?(?:\{|=>)`), kind: "method", name: 2, public: rePublic, member: true},
		},
		"kotlin": {
			{re: regexp.MustCompile(`(?m)^[ \t]*((?:public|private|protected|internal|abstract|final|open|sealed|data|enum|annotation|inner|value|inline|companion)\s+)*(class|interface|object)\s+([A-Za-z_]\w*)`), kind: "class", name: 3, public: func(m string) bool { return !strings.Contains(m, "private") && !strings.Contains(m, "internal") }},
			{re: regexp.MustCompile(`(?m)^[ \t]*((?:public|private|protected|internal|override|suspend|inline|open|abstract|operator|infix|tailrec|external|final)\s+)*fun\s+(?:<[^>]+>\s+)?(?:[\w.<>?]+\.)?([A-Za-z_]\w*)\s*\(`), kind: "func", name: 2, public: func(m string) bool { return !strings.Contains(m, "private") && !strings.Contains(m, "internal") }},
		},
		"rust": {
			{re: regexp.MustCompile(`(?m)^[ \t]*(pub(?:\([^)]*\))?\s+)?(?:default\s+)?(?:const\s+)?(?:async\s+)?(?:unsafe\s+)?(?:extern\s+"[^"]*"\s+)?fn\s+([A-Za-z_]\w*)`), kind: "func", name: 2, public: func(m string) bool { return strings.Contains(m, "pub") }},
			{re: regexp.MustCompile(`(?m)^[ \t]*(pub(?:\([^)]*\))?\s+)?(struct|enum|trait|union|mod|type)\s+([A-Za-z_]\w*)`), kind: "type", name: 3, public: func(m string) bool { return strings.Contains(m, "pub") }},
		},
		"php": {
			{re: regexp.MustCompile(`(?m)^[ \t]*((?:abstract|final|readonly)\s+)*(class|interface|trait|enum)\s+([A-Za-z_]\w*)`), kind: "class", name: 3, public: func(string) bool { return true }},
			{re: regexp.MustCompile(`(?m)^[ \t]*((?:public|private|protected|static|abstract|final)\s+)*function\s+&?([A-Za-z_]\w*)\s*\(`), kind: "func", name: 2, public: func(m string) bool { return !strings.Contains(m, "private") && !strings.Contains(m, "protected") }},
		},
	}
	jsPats = []symPat{
		{re: regexp.MustCompile(`(?m)^[ \t]*(export\s+)?(?:default\s+)?(?:async\s+)?function\s*\*?\s*([A-Za-z_$][\w$]*)`), kind: "func", name: 2, public: reJSExport},
		{re: regexp.MustCompile(`(?m)^[ \t]*(export\s+)?(?:default\s+)?(?:abstract\s+)?class\s+([A-Za-z_$][\w$]*)`), kind: "class", name: 2, public: reJSExport},
		{re: regexp.MustCompile(`(?m)^[ \t]*(export\s+)?(?:declare\s+)?interface\s+([A-Za-z_$][\w$]*)`), kind: "interface", name: 2, public: reJSExport},
		{re: regexp.MustCompile(`(?m)^[ \t]*(export\s+)?(?:declare\s+)?(?:const\s+)?enum\s+([A-Za-z_$][\w$]*)`), kind: "enum", name: 2, public: reJSExport},
		{re: regexp.MustCompile(`(?m)^[ \t]*(export\s+)?(?:declare\s+)?type\s+([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*=`), kind: "type", name: 2, public: reJSExport},
		{re: regexp.MustCompile(`(?m)^[ \t]*(export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=\n]+)?=\s*(?:async\s+)?(?:function\b|\([^()]*(?:\([^()]*\)[^()]*)*\)\s*(?::[^=\n{]+)?=>|[A-Za-z_$][\w$]*\s*=>)`), kind: "func", name: 2, public: reJSExport},
		{re: regexp.MustCompile(`(?m)^[ \t]+(?:(?:static|async|public|private|protected|readonly|override|get|set)\s+)*\*?([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\([^;{}]*\)\s*(?::\s*[^{;]+)?\{`), kind: "method", name: 1, member: true, public: func(m string) bool { return !strings.Contains(m, "private") }},
	}
)

var notName = set("if", "for", "while", "switch", "catch", "return", "function", "typeof", "new", "else", "do", "try",
	"finally", "throw", "await", "yield", "sizeof", "super", "this", "self", "elif", "except", "with", "lambda", "match",
	"loop", "unless", "until", "case", "when", "def", "class", "fn", "in", "not", "and", "or", "is", "import", "from",
	"require", "using", "synchronized", "foreach", "using", "lock", "fixed", "checked", "unchecked", "nameof", "default",
	"assert", "print", "delete", "void", "instanceof", "constructor", "var", "let", "const", "go", "defer", "select",
	"range", "make", "len", "cap", "append", "panic", "recover", "copy", "close", "func", "struct", "interface", "map",
	"chan", "type", "package", "of", "as", "then", "end", "begin", "rescue", "ensure", "elsif", "puts", "raise",
	"echo", "isset", "empty", "unset", "list", "array", "exit", "die", "when", "where", "async")

// notSymName: words a symbol pattern can catch that are never a definition's name.
var notSymName = set("if", "for", "while", "switch", "catch", "return", "function", "typeof", "else", "do", "try", "finally",
	"throw", "await", "yield", "elif", "except", "with", "lambda", "unless", "until", "case", "when", "def", "class", "fn",
	"in", "not", "and", "or", "is", "import", "from", "using", "foreach", "lock", "fixed", "checked", "unchecked", "nameof",
	"instanceof", "var", "let", "const", "func", "struct", "interface", "package", "as", "then", "end", "begin", "rescue",
	"ensure", "elsif", "sizeof", "super", "this", "self", "synchronized", "require", "where", "async")

// braceSymbols finds the symbols of a brace language and their spans: a symbol's body is the first { after its
// header, before the next declaration starts (a ; or => first: a declaration without a body, or an expression body).
func braceSymbols(fg *FileGraph, lx *lexed) {
	code := string(lx.code)
	type found struct {
		s          GSym
		start, end int // the match
		member     bool
	}
	var all []found
	for _, p := range symPats[fg.Lang] {
		for _, m := range p.re.FindAllStringSubmatchIndex(code, -1) {
			name := code[m[2*p.name]:m[2*p.name+1]]
			if notSymName[name] {
				continue
			}
			kind := p.kind
			if p.kind == "class" || p.kind == "type" {
				switch k := firstKeyword(code[m[0]:m[1]]); k {
				case "record", "object":
					kind = "class"
				case "union":
					kind = "struct"
				case "mod":
					kind = "module"
				case "":
				default:
					kind = k
				}
			}
			line := lx.lineAt(m[2*p.name])
			all = append(all, found{GSym{Name: name, Kind: kind, Exported: p.public != nil && p.public(code[m[0]:m[1]]), Line: line, End: line}, m[0], m[1], p.member})
		}
	}
	slices.SortStableFunc(all, func(a, b found) int { return a.start - b.start })
	for i := range all {
		f := &all[i]
		limit := len(code)
		for _, g := range all[i+1:] {
			if g.start > f.start {
				limit = g.start
				break
			}
		}
		from := f.end - 1
		if from >= limit {
			continue
		}
		win := code[from:limit]
		b := strings.IndexAny(win, "{;")
		if b < 0 || win[b] == ';' || strings.Contains(win[:b], "=>") && !strings.HasSuffix(code[f.start:f.end], "=>") {
			if e := strings.IndexAny(win, ";\n"); e >= 0 {
				f.s.End = max(f.s.Line, lx.lineAt(from+e))
			}
			continue
		}
		if c := lx.matchBrace(from + b); c > 0 {
			f.s.End = max(f.s.Line, lx.lineAt(c))
		}
	}
	// a member pattern counts only inside a container; the innermost container is its parent
	var syms []GSym
	container := func(line int) int {
		best := -1
		for i, s := range syms {
			if isContainer(s.Kind) && s.Line < line && line <= s.End && (best < 0 || s.Line > syms[best].Line) {
				best = i
			}
		}
		return best
	}
	seen := map[string]bool{}
	for _, f := range all {
		k := fmt.Sprint(f.s.Line, f.s.Name)
		if seen[k] {
			continue
		}
		c := container(f.s.Line)
		if f.member && c < 0 {
			continue // JS: an indented name(...) { outside a class is no method
		}
		if c >= 0 && !isContainer(f.s.Kind) {
			f.s.Parent = syms[c].Name
			if f.s.Kind == "func" {
				f.s.Kind = "method"
			}
			if fg.Lang == "php" {
				t := lx.lineText(f.s.Line)
				f.s.Exported = !strings.Contains(t, "private") && !strings.Contains(t, "protected")
			}
		}
		seen[k] = true
		syms = append(syms, f.s)
	}
	if fg.Lang == "rust" {
		rustImpls(lx, syms)
	}
	fg.Syms = append(fg.Syms, syms...)
}

func isContainer(kind string) bool {
	switch kind {
	case "class", "struct", "interface", "trait", "enum", "module", "impl":
		return true
	}
	return false
}

var gWordRe = regexp.MustCompile(`[A-Za-z_@]+`)

// firstKeyword is the first declaration keyword in a symbol's header ("class", "interface", "struct"...).
func firstKeyword(s string) string {
	for _, w := range gWordRe.FindAllString(s, -1) {
		switch w {
		case "class", "interface", "enum", "record", "struct", "trait", "object", "union", "mod", "type":
			return w
		case "@interface":
			return "interface"
		}
	}
	return ""
}

var rustImplRe = regexp.MustCompile(`(?m)^[ \t]*impl(?:<[^>{]*>)?\s+(?:[\w:<>, ]+\s+for\s+)?([A-Za-z_]\w*)`)

// rustImpls gives the functions inside an impl block their type as parent.
func rustImpls(lx *lexed, syms []GSym) {
	code := string(lx.code)
	for _, m := range rustImplRe.FindAllStringSubmatchIndex(code, -1) {
		open := strings.IndexByte(code[m[1]:], '{')
		if open < 0 {
			continue
		}
		c := lx.matchBrace(m[1] + open)
		if c < 0 {
			continue
		}
		a, b, name := lx.lineAt(m[0]), lx.lineAt(c), code[m[2]:m[3]]
		for i := range syms {
			if syms[i].Kind == "func" && syms[i].Line > a && syms[i].Line <= b && syms[i].Parent == "" {
				syms[i].Parent, syms[i].Kind = name, "method"
			}
		}
	}
}

// ----- symbols: Python and Ruby -----

var (
	pyDefRe   = regexp.MustCompile(`(?m)^([ \t]*)(?:async[ \t]+)?def[ \t]+([A-Za-z_]\w*)`)
	pyClassRe = regexp.MustCompile(`(?m)^([ \t]*)class[ \t]+([A-Za-z_]\w*)`)
)

// pySymbols: a def or class ends before the next non-blank line indented no deeper than it.
func pySymbols(fg *FileGraph, lx *lexed) {
	code := string(lx.code)
	lines := strings.Split(code, "\n")
	endOf := func(line, indent int) int {
		end := line
		for k := line; k < len(lines); k++ { // lines[k] is line k+1
			t := lines[k]
			if strings.TrimSpace(t) == "" {
				continue
			}
			if ind := len(t) - len(strings.TrimLeft(t, " \t")); ind <= indent {
				break
			}
			end = k + 1
		}
		return end
	}
	type d struct {
		s      GSym
		indent int
	}
	var ds []d
	for _, re := range []*regexp.Regexp{pyClassRe, pyDefRe} {
		for _, m := range re.FindAllStringSubmatchIndex(code, -1) {
			indent := m[3] - m[2]
			name := code[m[4]:m[5]]
			line := lx.lineAt(m[4])
			kind := "func"
			if re == pyClassRe {
				kind = "class"
			}
			ds = append(ds, d{GSym{Name: name, Kind: kind, Exported: !strings.HasPrefix(name, "_") || strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__"), Line: line, End: endOf(line, indent)}, indent})
		}
	}
	slices.SortFunc(ds, func(a, b d) int { return a.s.Line - b.s.Line })
	var open []int // the classes before this symbol that may still hold it, innermost last (not every symbol before)
	for i := range ds {
		for len(open) > 0 && ds[open[len(open)-1]].s.End < ds[i].s.Line {
			open = open[:len(open)-1]
		}
		for k := len(open) - 1; k >= 0; k-- {
			if j := open[k]; ds[j].indent < ds[i].indent && ds[j].s.Line < ds[i].s.Line && ds[i].s.Line <= ds[j].s.End {
				ds[i].s.Parent = ds[j].s.Name
				if ds[i].s.Kind == "func" {
					ds[i].s.Kind = "method"
				}
				break
			}
		}
		if ds[i].s.Kind == "class" {
			open = append(open, i)
		}
		fg.Syms = append(fg.Syms, ds[i].s)
	}
}

var (
	rbDefRe     = regexp.MustCompile(`(?m)^([ \t]*)def[ \t]+(self\.)?([A-Za-z_]\w*[?!=]?)`)
	rbClassRe   = regexp.MustCompile(`(?m)^([ \t]*)(class|module)[ \t]+([A-Z][\w:]*)`)
	rbPrivateRe = regexp.MustCompile(`(?m)^([ \t]*)(private|protected)[ \t]*$`)
)

// rubySymbols: a def, class or module ends at the first `end` indented as it is (Ruby is conventionally indented);
// a one-line def ends where it starts. Methods after a bare `private` are not public.
func rubySymbols(fg *FileGraph, lx *lexed) {
	code := string(lx.code)
	lines := strings.Split(code, "\n")
	ends := map[string][]int{} // indent -> the lines (0-based, in order) that are an `end` at that indent
	for k, l := range lines {
		t := strings.TrimLeft(l, " \t")
		if t == "end" || strings.HasPrefix(t, "end ") || strings.HasPrefix(t, "end\t") {
			in := l[:len(l)-len(t)]
			ends[in] = append(ends[in], k)
		}
	}
	endOf := func(line int, indent string) int {
		if strings.Contains(lines[line-1], " end") && strings.HasSuffix(strings.TrimSpace(lines[line-1]), "end") {
			return line
		}
		// the first `end` at this indent after the line (looked up, not scanned for: a file of defs without one
		// would cost defs x lines)
		e := ends[indent]
		if i := sort.SearchInts(e, line); i < len(e) {
			return e[i] + 1
		}
		return line
	}
	privFrom := map[int]int{} // indent length -> the first line a bare `private` is on at that indent
	for _, m := range rbPrivateRe.FindAllStringSubmatchIndex(code, -1) {
		if _, ok := privFrom[m[3]-m[2]]; !ok {
			privFrom[m[3]-m[2]] = lx.lineAt(m[0])
		}
	}
	var syms []GSym
	for _, m := range rbClassRe.FindAllStringSubmatchIndex(code, -1) {
		line := lx.lineAt(m[6])
		name := code[m[6]:m[7]]
		if i := strings.LastIndex(name, "::"); i >= 0 {
			name = name[i+2:]
		}
		syms = append(syms, GSym{Name: name, Kind: map[string]string{"class": "class", "module": "module"}[code[m[4]:m[5]]], Exported: true, Line: line, End: endOf(line, code[m[2]:m[3]])})
	}
	for _, m := range rbDefRe.FindAllStringSubmatchIndex(code, -1) {
		line := lx.lineAt(m[6])
		indent := code[m[2]:m[3]]
		p, ok := privFrom[len(indent)]
		pub := !ok || p >= line
		syms = append(syms, GSym{Name: code[m[6]:m[7]], Kind: "func", Exported: pub, Line: line, End: endOf(line, indent)})
	}
	slices.SortFunc(syms, func(a, b GSym) int { return a.Line - b.Line })
	var open []int // the containers before this symbol that may still hold it, innermost last
	for i := range syms {
		for len(open) > 0 && syms[open[len(open)-1]].End < syms[i].Line {
			open = open[:len(open)-1]
		}
		if syms[i].Kind == "func" {
			for k := len(open) - 1; k >= 0; k-- {
				if j := open[k]; syms[j].Line < syms[i].Line && syms[i].Line <= syms[j].End {
					syms[i].Parent, syms[i].Kind = syms[j].Name, "method"
					break
				}
			}
		} else if isContainer(syms[i].Kind) {
			open = append(open, i)
		}
	}
	fg.Syms = append(fg.Syms, syms...)
}

// ----- calls -----

var (
	gCallRe = regexp.MustCompile(`([.:>]?)\b([A-Za-z_$][\w$]*[?!]?)\s*(?:<[\w<>, .?\[\]]*>)?\s*\(`)
	newRe   = regexp.MustCompile(`\bnew\s+([A-Z][\w$]*)`)
)

// lexCalls records every call by name, in the symbol it is in. A definition's own name on its line is no call.
func lexCalls(fg *FileGraph, lx *lexed) {
	code := string(lx.code)
	defAt := map[int]map[string]bool{}
	for _, s := range fg.Syms {
		if defAt[s.Line] == nil {
			defAt[s.Line] = map[string]bool{}
		}
		defAt[s.Line][s.Name] = true
	}
	type k struct {
		sym  int
		name string
		line int
	}
	seen := map[k]bool{}
	for _, m := range gCallRe.FindAllStringSubmatchIndex(code, -1) {
		name := strings.TrimRight(code[m[4]:m[5]], "?!")
		if notName[name] || len(name) < 2 {
			continue
		}
		// a keyword-led declaration ("function foo(", "def foo(", "fn foo(") or a definition on its line
		line := lx.lineAt(m[4])
		if defAt[line][name] {
			continue
		}
		if m[2] > 0 && (code[m[2]-1] == '@' || code[m[2]-1] == '#' || code[m[2]-1] == '[') {
			continue // an annotation or attribute (@GetMapping(…), #[derive(…)]), not a call
		}
		before := strings.TrimRight(code[max(0, m[2]-12):m[2]], " \t")
		if strings.HasSuffix(before, "function") || strings.HasSuffix(before, "def") || strings.HasSuffix(before, "fn") || strings.HasSuffix(before, "fun") || strings.HasSuffix(before, "class") {
			continue
		}
		sym := fg.enclosing(line)
		if seen[k{sym, name, line}] {
			continue
		}
		seen[k{sym, name, line}] = true
		fg.Refs = append(fg.Refs, GRef{Kind: "call", To: name, Line: line, Sym: sym})
	}
	for _, m := range newRe.FindAllStringSubmatchIndex(code, -1) {
		line := lx.lineAt(m[2])
		fg.Refs = append(fg.Refs, GRef{Kind: "uses", To: code[m[2]:m[3]], Line: line, Sym: fg.enclosing(line)})
	}
}

// ----- imports -----

var (
	jsImportRes = []*regexp.Regexp{
		regexp.MustCompile(`\bfrom\s*$`), regexp.MustCompile(`\bimport\s*$`), regexp.MustCompile(`\brequire\s*\(\s*$`),
		regexp.MustCompile(`\bimport\s*\(\s*$`), regexp.MustCompile(`\bexport\s*\*\s*from\s*$`),
	}
	pyImportRe     = regexp.MustCompile(`(?m)^[ \t]*import[ \t]+([\w.]+(?:[ \t]+as[ \t]+\w+)?(?:[ \t]*,[ \t]*[\w.]+(?:[ \t]+as[ \t]+\w+)?)*)`)
	pyFromRe       = regexp.MustCompile(`(?m)^[ \t]*from[ \t]+(\.*[\w.]*)[ \t]+import[ \t]+\(?[ \t]*([\w, \t]*)`)
	javaImportRe   = regexp.MustCompile(`(?m)^[ \t]*import[ \t]+(?:static[ \t]+)?([\w.]+)(?:\.\*)?[ \t]*;?`)
	csUsingRe      = regexp.MustCompile(`(?m)^[ \t]*(?:global[ \t]+)?using[ \t]+(?:static[ \t]+)?([A-Z][\w.]*)[ \t]*;`)
	rustUseRe      = regexp.MustCompile(`(?m)^[ \t]*(?:pub(?:\([^)]*\))?[ \t]+)?use[ \t]+([\w:]+)`)
	rustModRe      = regexp.MustCompile(`(?m)^[ \t]*(?:pub(?:\([^)]*\))?[ \t]+)?mod[ \t]+(\w+)[ \t]*;`)
	phpUseRe       = regexp.MustCompile(`(?m)^[ \t]*use[ \t]+([A-Za-z_][\w\\]*)`)
	phpRequireRe   = regexp.MustCompile(`\b(?:require|include)(?:_once)?\s*\(?\s*$`)
	rubyRequireRes = regexp.MustCompile(`\brequire(_relative)?\s*\(?\s*$`)
)

// lexImports records what the file imports, as the code wrote it.
func lexImports(fg *FileGraph, lx *lexed) {
	code := string(lx.code)
	add := func(spec string, line int) {
		if spec = strings.TrimSpace(spec); spec != "" && len(spec) < 300 {
			fg.Imports = append(fg.Imports, GRef{Kind: "import", Spec: spec, Line: line, Sym: -1})
		}
	}
	// a literal-led import: the code before the string's quote ends with one of the patterns
	litImports := func(res []*regexp.Regexp, prefix string) {
		for off, v := range lx.lits {
			before := code[max(0, off-40):off]
			for _, re := range res {
				if loc := re.FindStringSubmatchIndex(before); loc != nil {
					p := prefix
					if len(loc) > 2 && loc[2] >= 0 {
						p = "relative:"
					}
					add(p+v, lx.lineAt(off))
					break
				}
			}
		}
	}
	switch fg.Lang {
	case "javascript", "typescript":
		litImports(jsImportRes, "")
	case "python":
		for _, m := range pyImportRe.FindAllStringSubmatchIndex(code, -1) {
			for _, part := range strings.Split(code[m[2]:m[3]], ",") {
				add(strings.Fields(part)[0], lx.lineAt(m[2]))
			}
		}
		for _, m := range pyFromRe.FindAllStringSubmatchIndex(code, -1) {
			mod := code[m[2]:m[3]]
			if strings.Trim(mod, ".") != "" {
				add(mod, lx.lineAt(m[2]))
			}
			// from pkg import a, b: a and b may be modules of pkg ("?": kept only when it resolves to a file)
			for _, n := range strings.Split(code[m[4]:m[5]], ",") {
				if f := strings.Fields(n); len(f) > 0 && f[0] != "*" {
					sep := "."
					if strings.HasSuffix(mod, ".") {
						sep = ""
					}
					add("?"+mod+sep+f[0], lx.lineAt(m[2]))
				}
			}
		}
	case "java", "kotlin":
		for _, m := range javaImportRe.FindAllStringSubmatchIndex(code, -1) {
			add(code[m[2]:m[3]], lx.lineAt(m[2]))
		}
	case "csharp":
		for _, m := range csUsingRe.FindAllStringSubmatchIndex(code, -1) {
			add(code[m[2]:m[3]], lx.lineAt(m[2]))
		}
	case "rust":
		for _, m := range rustUseRe.FindAllStringSubmatchIndex(code, -1) {
			add(code[m[2]:m[3]], lx.lineAt(m[2]))
		}
		for _, m := range rustModRe.FindAllStringSubmatchIndex(code, -1) {
			add("mod:"+code[m[2]:m[3]], lx.lineAt(m[2]))
		}
	case "php":
		for _, m := range phpUseRe.FindAllStringSubmatchIndex(code, -1) {
			add(code[m[2]:m[3]], lx.lineAt(m[2]))
		}
		litImports([]*regexp.Regexp{phpRequireRe}, "file:")
	case "ruby":
		litImports([]*regexp.Regexp{rubyRequireRes}, "")
	}
	slices.SortFunc(fg.Imports, func(a, b GRef) int {
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return strings.Compare(a.Spec, b.Spec)
	})
}

// ----- proto, GraphQL schema, Prisma -----

var (
	protoPkgRe     = regexp.MustCompile(`(?m)^\s*package\s+([\w.]+)\s*;`)
	protoServiceRe = regexp.MustCompile(`(?m)^\s*service\s+(\w+)\s*\{`)
	protoRPCRe     = regexp.MustCompile(`\brpc\s+(\w+)\s*\(`)
	protoMsgRe     = regexp.MustCompile(`(?m)^\s*(message|enum)\s+(\w+)\s*\{`)
	protoImportRe  = regexp.MustCompile(`(?m)^\s*import\s+(?:public\s+|weak\s+)?$`)
)

func protoExtract(fg *FileGraph, lx *lexed) {
	code := string(lx.code)
	pkg := ""
	if m := protoPkgRe.FindStringSubmatch(code); m != nil {
		pkg = m[1] + "."
	}
	for _, m := range protoMsgRe.FindAllStringSubmatchIndex(code, -1) {
		line := lx.lineAt(m[4])
		end := line
		if c := lx.matchBrace(m[1] - 1); c > 0 {
			end = lx.lineAt(c)
		}
		fg.Syms = append(fg.Syms, GSym{Name: code[m[4]:m[5]], Kind: map[string]string{"message": "message", "enum": "enum"}[code[m[2]:m[3]]], Exported: true, Line: line, End: end})
	}
	for _, m := range protoServiceRe.FindAllStringSubmatchIndex(code, -1) {
		name := code[m[2]:m[3]]
		line := lx.lineAt(m[2])
		c := lx.matchBrace(m[1] - 1)
		if c < 0 {
			c = len(code)
		}
		fg.Syms = append(fg.Syms, GSym{Name: name, Kind: "service", Exported: true, Line: line, End: lx.lineAt(c)})
		fg.addIface("grpc_service", pkg+name, "defined in .proto", line)
		body := code[m[1]:c]
		for _, r := range protoRPCRe.FindAllStringSubmatchIndex(body, -1) {
			rl := lx.lineAt(m[1] + r[2])
			fg.Syms = append(fg.Syms, GSym{Name: body[r[2]:r[3]], Kind: "method", Parent: name, Exported: true, Line: rl, End: rl})
			fg.addIface("grpc_service", pkg+name+"/"+body[r[2]:r[3]], "defined in .proto", rl)
		}
	}
	for off, v := range lx.lits {
		if protoImportRe.MatchString(code[max(0, off-30):off]) {
			fg.Imports = append(fg.Imports, GRef{Kind: "import", Spec: "proto:" + v, Line: lx.lineAt(off), Sym: -1})
		}
	}
}

var (
	gqlTypeRe  = regexp.MustCompile(`(?m)^\s*(?:extend\s+)?(type|interface|input|enum|union|scalar)\s+(\w+)`)
	gqlFieldRe = regexp.MustCompile(`(?m)^\s*(\w+)\s*[(:]`)
	gqlOpRe    = regexp.MustCompile(`\b(query|mutation|subscription)\b\s*(\w*)\s*(\([^)]*\))?\s*(?:@\w+(?:\([^)]*\))?\s*)*\{\s*(?:(\w+)\s*:\s*)?(\w+)`)
)

// graphqlSchema reads a .graphql file: the types it defines (and the root fields of Query, Mutation and Subscription
// as the API it serves), and the operations it holds (a client's queries).
func graphqlSchema(fg *FileGraph, lx *lexed, src string) {
	code := string(lx.code)
	for _, m := range gqlTypeRe.FindAllStringSubmatchIndex(code, -1) {
		kind, name := code[m[2]:m[3]], code[m[4]:m[5]]
		line := lx.lineAt(m[4])
		end := line
		open := strings.IndexByte(code[m[1]:], '{')
		nl := strings.IndexByte(code[m[1]:], '\n')
		if open >= 0 && (nl < 0 || open < nl+200) {
			if c := lx.matchBrace(m[1] + open); c > 0 {
				end = lx.lineAt(c)
				if name == "Query" || name == "Mutation" || name == "Subscription" {
					body := code[m[1]+open+1 : c]
					depth := 0
					for _, fm := range gqlFieldRe.FindAllStringSubmatchIndex(body, -1) {
						depth = strings.Count(body[:fm[0]], "(") - strings.Count(body[:fm[0]], ")")
						if depth == 0 {
							fg.addIface("graphql", name+"."+body[fm[2]:fm[3]], "schema", lx.lineAt(m[1]+open+1+fm[2]))
						}
					}
				}
			}
		}
		fg.Syms = append(fg.Syms, GSym{Name: name, Kind: map[string]string{"type": "type", "interface": "interface", "input": "type", "enum": "enum", "union": "type", "scalar": "type"}[kind], Exported: true, Line: line, End: end})
	}
	graphqlOps(fg, src, 1)
}

// graphqlOps finds the operations in GraphQL text (a .graphql file, or a gql`...` literal starting at line): each
// is consumed as the root field it asks for, "Query.users".
func graphqlOps(fg *FileGraph, text string, line int) {
	for _, m := range gqlOpRe.FindAllStringSubmatchIndex(text, -1) {
		root := map[string]string{"query": "Query", "mutation": "Mutation", "subscription": "Subscription"}[text[m[2]:m[3]]]
		fg.addIface("graphql_op", root+"."+text[m[10]:m[11]], strings.TrimSpace(text[m[4]:m[5]]), line+strings.Count(text[:m[0]], "\n"))
	}
}

var (
	prismaModelRe = regexp.MustCompile(`(?m)^\s*model\s+(\w+)\s*\{`)
	prismaMapRe   = regexp.MustCompile(`@@map\(\s*$`)
)

func prismaExtract(fg *FileGraph, lx *lexed) {
	code := string(lx.code)
	for _, m := range prismaModelRe.FindAllStringSubmatchIndex(code, -1) {
		name := code[m[2]:m[3]]
		line := lx.lineAt(m[2])
		c := lx.matchBrace(m[1] - 1)
		if c < 0 {
			continue
		}
		fg.Syms = append(fg.Syms, GSym{Name: name, Kind: "type", Exported: true, Line: line, End: lx.lineAt(c)})
		table := name
		for off, v := range lx.lits {
			if off > m[1] && off < c && prismaMapRe.MatchString(code[max(0, off-10):off]) {
				table = v
			}
		}
		fg.addIface("table", normTable(table), "defines", line)
	}
}
