package main

// Reading the code graph: the paged API queries, who consumes an interface across repositories, the "Who depends on
// this change" block of a review, and the graph blocks of the repository and map chats and of indexing.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ----- paged queries -----

type graphRef struct {
	Path       string `json:"path"`
	Line       int    `json:"line"`
	FromSymbol string `json:"from_symbol,omitempty"`
	To         string `json:"to"`
	Kind       string `json:"kind"`
}

type graphSymbol struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Exported bool   `json:"exported"`
	Line     int    `json:"line"`
	End      int    `json:"end_line"`
}

type graphIface struct {
	ID     int64  `json:"id"`
	Repo   string `json:"repo,omitempty"`
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Symbol string `json:"symbol,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func cursorID(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get("cursor"), 10, 64)
	return n
}

// graphIfacePage: GET …/graph/ifaces?kind=&q=&cursor=&limit=
func graphIfacePage(key string, r *http.Request) (any, error) {
	q := r.URL.Query()
	limit := pageLimit(r, 50)
	args := []any{key, cursorID(r)}
	where := `repo = $1 AND id > $2`
	if k := q.Get("kind"); k != "" {
		args = append(args, k)
		where += fmt.Sprintf(" AND kind = $%d", len(args))
	}
	if s := strings.TrimSpace(q.Get("q")); s != "" {
		args = append(args, "%"+likeEscape(strings.ToLower(s))+"%")
		where += fmt.Sprintf(" AND (key LIKE $%d OR lower(path) LIKE $%d)", len(args), len(args))
	}
	args = append(args, limit+1)
	out := []graphIface{}
	err := dbRows(`SELECT id, kind, key, path, line, symbol, detail FROM code_ifaces WHERE `+where+fmt.Sprintf(` ORDER BY id LIMIT $%d`, len(args)), args, func(r pgx.Rows) error {
		var x graphIface
		if err := r.Scan(&x.ID, &x.Kind, &x.Key, &x.Path, &x.Line, &x.Symbol, &x.Detail); err != nil {
			return err
		}
		out = append(out, x)
		return nil
	})
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = strconv.FormatInt(out[len(out)-1].ID, 10)
	}
	return map[string]any{"ifaces": out, "next_cursor": next}, err
}

// graphSymbolPage: GET …/graph/symbols?q=&cursor= (cursor is the last id seen; names match by prefix, case ignored)
func graphSymbolPage(key string, r *http.Request) (any, error) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := pageLimit(r, 50)
	out := []graphSymbol{}
	err := dbRows(`SELECT id, path, name, kind, exported, line, end_line FROM code_symbols WHERE repo = $1 AND id > $2
		AND ($3 = '' OR lower(name) LIKE $3) ORDER BY id LIMIT $4`,
		[]any{key, r.URL.Query().Get("cursor"), func() string {
			if q == "" {
				return ""
			}
			return likeEscape(strings.ToLower(q)) + "%"
		}(), limit + 1}, func(r pgx.Rows) error {
			var s graphSymbol
			if err := r.Scan(&s.ID, &s.Path, &s.Name, &s.Kind, &s.Exported, &s.Line, &s.End); err != nil {
				return err
			}
			out = append(out, s)
			return nil
		})
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[len(out)-1].ID
	}
	return map[string]any{"symbols": out, "next_cursor": next}, err
}

// graphCallerPage: GET …/graph/callers?name=&cursor= : the places that call name (matched by name: approximate).
func graphCallerPage(key string, r *http.Request) (any, error) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		return nil, codeErr{400, "name is required"}
	}
	limit := pageLimit(r, 50)
	type row struct {
		ID int64 `json:"id"`
		graphRef
	}
	out := []row{}
	err := dbRows(`SELECT id, path, line, from_symbol, to_name, kind FROM code_refs WHERE repo = $1 AND to_name = $2 AND kind = 'call' AND id > $3
		ORDER BY id LIMIT $4`, []any{key, name, cursorID(r), limit + 1}, func(r pgx.Rows) error {
		var x row
		if err := r.Scan(&x.ID, &x.Path, &x.Line, &x.FromSymbol, &x.To, &x.Kind); err != nil {
			return err
		}
		x.FromSymbol = symShort(x.FromSymbol)
		out = append(out, x)
		return nil
	})
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = strconv.FormatInt(out[len(out)-1].ID, 10)
	}
	return map[string]any{"callers": out, "next_cursor": next, "approximate": "calls are matched to definitions by name"}, err
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ----- across repositories -----

// counterKind: the kind on the other side of an interface. A provider's consumers, or a consumer's provider.
var counterKind = map[string]string{
	"http_route": "http_call", "grpc_service": "grpc_call", "graphql": "graphql_op", "topic_pub": "topic_sub", "package_pub": "package_import",
	"http_call": "http_route", "grpc_call": "grpc_service", "graphql_op": "graphql", "topic_sub": "topic_pub", "package_import": "package_pub",
}

// ifaceMeets: a (of kind) and b (of counterKind[kind]) are the two sides of one interface.
func ifaceMeets(kind, a, b string) bool {
	switch kind {
	case "http_route", "http_call":
		return httpMatch(a, b) > 0 || httpMatch(b, a) > 0
	case "grpc_service", "grpc_call":
		return grpcShort(a) == grpcShort(b)
	case "graphql", "graphql_op":
		return strings.EqualFold(a, b)
	case "topic_pub", "topic_sub":
		return topicMatch(a, b)
	case "package_pub":
		return pkgMatch(b, a)
	case "package_import":
		return pkgMatch(a, b)
	case "table":
		return a == b
	}
	return false
}

// counterparts finds the other side of an interface (kind, key) in the listed repositories allow lets through, at
// most n. Keys normalize like interface matching (graph_iface.go).
func counterparts(kind, key string, allow func(repo string) bool, n int) []graphIface {
	other := counterKind[kind]
	if kind == "table" {
		other = "table"
	}
	if other == "" {
		return nil
	}
	q := `SELECT id, repo, kind, key, path, line, symbol, detail FROM code_ifaces WHERE kind = $1`
	args := []any{other}
	switch kind {
	case "http_route", "http_call":
		if last := lastSeg(key); last != "" && last != "{}" {
			args = append(args, "%/"+likeEscape(last), "%/{}")
			q += ` AND (key LIKE $2 OR key LIKE $3)`
		}
	case "graphql", "graphql_op", "table":
		args = append(args, strings.ToLower(key))
		q += ` AND lower(key) = $2`
	case "grpc_service", "grpc_call":
		args = append(args, "%"+likeEscape(grpcShort(key))+"%")
		q += ` AND lower(key) LIKE $2`
	case "package_pub", "package_import":
		k := key
		if kind == "package_import" && strings.HasPrefix(k, "go:") {
			k, _, _ = strings.Cut(k, "/") // a Go module's packages are under its path
		}
		args = append(args, likeEscape(k)+"%")
		q += ` AND key LIKE $2`
	}
	q += ` ORDER BY repo, path, line LIMIT 5000`
	var out []graphIface
	dbRows(q, args, func(r pgx.Rows) error {
		var x graphIface
		if err := r.Scan(&x.ID, &x.Repo, &x.Kind, &x.Key, &x.Path, &x.Line, &x.Symbol, &x.Detail); err != nil {
			return err
		}
		if len(out) < n && (allow == nil || allow(x.Repo)) && ifaceMeets(kind, key, x.Key) {
			x.Symbol = symShort(x.Symbol)
			out = append(out, x)
		}
		return nil
	})
	return out
}

// listedSpelling is how settings spell each listed repository, by key.
func listedSpelling() map[string]string {
	m := map[string]string{}
	for _, c := range getSettings().Repos {
		m[strings.ToLower(c.Repo)] = c.Repo
	}
	return m
}

// whoConsumes is the API's view: the other side of (kind, key) in every listed repository.
func whoConsumes(kind, key string, allow func(string) bool, n int) []graphIface {
	if kind == "" {
		kind = "http_route"
	}
	if kind == "http_route" || kind == "http_call" {
		key = userHTTPKey(key)
	}
	spell := listedSpelling()
	out := counterparts(kind, key, func(repo string) bool {
		if _, ok := spell[repo]; !ok {
			return false
		}
		return allow == nil || allow(repo)
	}, n)
	for i := range out {
		out[i].Repo = spell[out[i].Repo]
	}
	if out == nil {
		out = []graphIface{}
	}
	return out
}

// userHTTPKey normalizes "POST /v1/users/:id" as an extractor would ("POST /v1/users/{}").
func userHTTPKey(s string) string {
	m, p, ok := strings.Cut(strings.TrimSpace(s), " ")
	if !ok {
		m, p = "", m
	}
	if k, ok := normHTTPKey(m, strings.TrimSpace(p)); ok {
		return k
	}
	return s
}

// ----- who depends on this change -----

const (
	depMaxFiles   = 60
	depMaxSymbols = 15
	depMaxIfaces  = 12
	depPer        = 6
	depInline     = 8000
	depMaxBytes   = 8 << 20 // PR files read for it in all, head and merge base: a review holds the review slot
)

// changedLines: the new-file lines a diff adds, and the base-file lines it removes.
func changedLines(f *DiffFile) (added, removed map[int]bool) {
	added, removed = map[int]bool{}, map[int]bool{}
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			switch l.T {
			case "+":
				added[l.N] = true
			case "-":
				removed[l.O] = true
			}
		}
	}
	return
}

func spans(lines map[int]bool, from, to int) bool {
	for l := from; l <= max(from, to); l++ {
		if lines[l] {
			return true
		}
	}
	return false
}

type depSym struct {
	file    string
	sym     GSym
	removed bool
	callees []string
}

type depIface struct {
	file    string
	x       GIface
	removed bool
}

// dependents writes the "Who depends on this change" block: for each symbol the PR changes, its callers and
// callees in this repository (from the code graph, matched by name) and, when exported, the files importing it; for
// each interface it changes, the code consuming it (or serving it) in this repository and in the other listed
// repositories. A public repository's review names no private repository's code (relatedForAudience's rule), and a
// repository GitHub won't say is public counts as private. Returns the inline block (bounded) and the full one.
func dependents(ctx context.Context, owner, name, tree, mergeBase string, files []*DiffFile, selfPrivate bool) (inline, full string) {
	self := repoKey(owner, name)
	st := loadGraphState(self)
	if st == nil || st.BuiltAt == nil {
		return "", ""
	}
	var syms []depSym
	var ifaces []depIface
	read := 0
	// readable: a file the build would read (not binary, generated or minified), within the bytes left (read)
	readable := func(p string, b []byte) bool {
		if len(b) > graphMaxFileBytes || graphSkipContent(p, b) != "" || read+len(b) > depMaxBytes {
			return false
		}
		read += len(b)
		return true
	}
	for i, f := range files {
		if i >= depMaxFiles || ctx.Err() != nil {
			break
		}
		if l := langOf(f.Path); l == "" || l == "manifest" {
			continue
		}
		added, removed := changedLines(f)
		var head, base *FileGraph
		if f.Status != "removed" && f.Status != "deleted" {
			if b, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(f.Path))); err == nil && readable(f.Path, b) {
				head = extractFile(f.Path, b)
			}
		}
		if mergeBase != "" && f.Status != "added" {
			op := f.Path
			if f.OldPath != "" {
				op = f.OldPath
			}
			if b, err := git(tree, "show", mergeBase+":"+op); err == nil && readable(op, []byte(b)) {
				base = extractFile(op, []byte(b))
			}
		}
		inHead, touched := map[string]bool{}, map[string]bool{} // touched: base symbols lines were removed from
		if base != nil {
			for _, s := range base.Syms {
				if spans(removed, s.Line, s.End) {
					touched[s.qual()] = true
				}
			}
		}
		if head != nil {
			for si, s := range head.Syms {
				inHead[s.qual()] = true
				if !spans(added, s.Line, s.End) && !touched[s.qual()] {
					continue
				}
				d := depSym{file: f.Path, sym: s}
				for _, r := range head.Refs {
					if r.Sym == si && r.Kind == "call" && !slices.Contains(d.callees, r.To) && len(d.callees) < 8 {
						d.callees = append(d.callees, r.To)
					}
				}
				syms = append(syms, d)
			}
			for _, x := range head.Ifaces {
				if counterKind[x.Kind] != "" && (added[x.Line] || x.Sym >= 0 && x.Sym < len(head.Syms) && added[head.Syms[x.Sym].Line]) {
					ifaces = append(ifaces, depIface{file: f.Path, x: x})
				}
			}
		}
		if base != nil {
			for _, s := range base.Syms {
				if !inHead[s.qual()] {
					syms = append(syms, depSym{file: f.Path, sym: s, removed: true})
				}
			}
			headKeys := map[string]bool{}
			if head != nil {
				for _, x := range head.Ifaces {
					headKeys[x.Kind+" "+x.Key] = true
				}
			}
			for _, x := range base.Ifaces {
				if counterKind[x.Kind] != "" && !headKeys[x.Kind+" "+x.Key] {
					ifaces = append(ifaces, depIface{file: f.Path, x: x, removed: true})
				}
			}
		}
	}
	// the most telling first: removed, then exported, then the rest; methods and functions before types
	slices.SortStableFunc(syms, func(a, b depSym) int {
		score := func(d depSym) int {
			s := 0
			if d.removed {
				s += 4
			}
			if d.sym.Exported {
				s += 2
			}
			if d.sym.Kind == "func" || d.sym.Kind == "method" {
				s++
			}
			return -s
		}
		return score(a) - score(b)
	})
	// audience: which other repositories this review may name
	spell := listedSpelling()
	allowed := map[string]bool{}
	allow := func(repo string) bool {
		if repo == self {
			return true
		}
		if _, ok := spell[repo]; !ok {
			return false
		}
		if v, ok := allowed[repo]; ok {
			return v
		}
		ok := selfPrivate
		if !ok {
			o, n, _ := strings.Cut(spell[repo], "/")
			m, err := repoMetaOf(o, n)
			ok = err == nil && !m.Private
		}
		allowed[repo] = ok
		return ok
	}
	var b strings.Builder
	left := 0
	dupe := map[string]bool{}
	nSyms := 0
	for _, d := range syms {
		k := d.file + "#" + d.sym.qual()
		if dupe[k] {
			continue
		}
		dupe[k] = true
		if nSyms == depMaxSymbols {
			left++
			continue
		}
		var callers []graphRef
		dbRows(`SELECT path, line, from_symbol, to_name, kind FROM code_refs WHERE repo = $1 AND to_name = $2 AND kind = 'call' AND path <> $3
			ORDER BY path, line LIMIT $4`, []any{self, d.sym.Name, d.file, depPer + 1}, func(r pgx.Rows) error {
			var x graphRef
			if err := r.Scan(&x.Path, &x.Line, &x.FromSymbol, &x.To, &x.Kind); err == nil {
				callers = append(callers, x)
			}
			return nil
		})
		var importers []graphRef
		if d.sym.Exported {
			dbRows(`SELECT path, line, from_symbol, to_name, kind FROM code_refs WHERE repo = $1 AND kind = 'import' AND (to_name = $2 OR to_name = $3)
				AND path <> $2 ORDER BY path, line LIMIT $4`, []any{self, d.file, path.Dir(d.file), depPer + 1}, func(r pgx.Rows) error {
				var x graphRef
				if err := r.Scan(&x.Path, &x.Line, &x.FromSymbol, &x.To, &x.Kind); err == nil {
					importers = append(importers, x)
				}
				return nil
			})
		}
		if len(callers) == 0 && len(importers) == 0 && !d.removed {
			continue // nothing in the graph depends on it
		}
		nSyms++
		what := "changed"
		if d.removed {
			what = "removed"
		}
		fmt.Fprintf(&b, "### %s `%s` (%s in %s:%d)\n", d.sym.Kind, d.sym.qual(), what, d.file, d.sym.Line)
		if len(callers) == 0 {
			b.WriteString("Callers: none found by name in this repository.\n")
		} else {
			b.WriteString("Callers (matched by name):\n")
			for i, c := range callers {
				if i == depPer {
					b.WriteString("- (more)\n")
					break
				}
				fmt.Fprintf(&b, "- %s:%d", c.Path, c.Line)
				if c.FromSymbol != "" {
					fmt.Fprintf(&b, " in %s", symShort(c.FromSymbol))
				}
				b.WriteString("\n")
			}
		}
		if len(importers) > 0 {
			b.WriteString("Imported by:\n")
			for i, c := range importers {
				if i == depPer {
					b.WriteString("- (more)\n")
					break
				}
				fmt.Fprintf(&b, "- %s:%d\n", c.Path, c.Line)
			}
		}
		if len(d.callees) > 0 {
			fmt.Fprintf(&b, "Calls: %s\n", strings.Join(d.callees, ", "))
		}
		b.WriteString("\n")
	}
	seenIf := map[string]bool{}
	nIf := 0
	for _, d := range ifaces {
		k := d.x.Kind + " " + d.x.Key
		if seenIf[k] {
			continue
		}
		seenIf[k] = true
		if nIf == depMaxIfaces {
			left++
			continue
		}
		hits := counterparts(d.x.Kind, d.x.Key, allow, depPer+1)
		if len(hits) == 0 {
			continue
		}
		nIf++
		what := "changed"
		if d.removed {
			what = "removed"
		}
		side := "Consumed by"
		if strings.HasSuffix(d.x.Kind, "_call") || d.x.Kind == "topic_sub" || d.x.Kind == "graphql_op" || d.x.Kind == "package_import" {
			side = "Served by"
		}
		fmt.Fprintf(&b, "### %s `%s` (%s in %s:%d)\n%s:\n", ifaceLabel(d.x.Kind), d.x.Key, what, d.file, d.x.Line, side)
		for i, h := range hits {
			if i == depPer {
				b.WriteString("- (more)\n")
				break
			}
			where := "this repository"
			if h.Repo != self {
				where = spell[h.Repo]
				if pairLinked(owner+"/"+name, spell[h.Repo]) || edgeActive(owner+"/"+name, spell[h.Repo]) {
					where += " (linked)"
				} else {
					where += " (not linked)"
				}
			}
			fmt.Fprintf(&b, "- %s: %s:%d", where, h.Path, h.Line)
			if h.Symbol != "" {
				fmt.Fprintf(&b, " in %s", h.Symbol)
			}
			if h.Key != d.x.Key {
				fmt.Fprintf(&b, " (%s)", h.Key)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return "", ""
	}
	note := fmt.Sprintf("From prism's code graph of the main branch at %s. Calls are matched by name, so a caller of a same-named function elsewhere can appear; check before relying on one.\n\n", shortSHA(st.Head))
	full = note + b.String()
	if left > 0 {
		full += fmt.Sprintf("(%d more changed symbols or interfaces not listed)\n", left)
	}
	inline = full
	if len(inline) > depInline {
		cut := strings.LastIndex(inline[:depInline], "\n### ")
		if cut < 0 {
			cut = depInline
		}
		inline = inline[:cut] + "\n(more in dependents.md)\n"
	}
	return inline, full
}

// edgeActive: an active edge of any kind joins a and b.
func edgeActive(a, b string) bool {
	var n int
	dbScan(`SELECT count(*) FROM repo_edges WHERE status = 'active' AND
		((lower(from_repo) = $1 AND lower(to_repo) = $2) OR (lower(from_repo) = $2 AND lower(to_repo) = $1))`, []any{strings.ToLower(a), strings.ToLower(b)}, &n)
	return n > 0
}

func ifaceLabel(kind string) string {
	return map[string]string{"http_route": "HTTP route", "http_call": "HTTP call", "grpc_service": "gRPC service", "grpc_call": "gRPC call",
		"graphql": "GraphQL field", "graphql_op": "GraphQL operation", "topic_pub": "published topic", "topic_sub": "subscribed topic",
		"package_pub": "published package", "package_import": "package import", "table": "table", "config": "config key"}[kind]
}

// ----- chats and indexing -----

// graphFacts is what the code graph knows of a repository, for the index prompt and the repository chat: its size,
// the interfaces it exposes and consumes, and the outside packages it imports most.
func graphFacts(owner, name string, n int) string {
	key := repoKey(owner, name)
	st := loadGraphState(key)
	if st == nil || st.BuiltAt == nil {
		return "(no code graph yet)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Code graph at %s: %d files, %d symbols, %d interfaces", shortSHA(st.Head), st.Files, st.Symbols, st.Ifaces)
	if st.Partial {
		fmt.Fprintf(&b, " (partial: %s)", st.PartialNote)
	}
	b.WriteString(".\n")
	for _, group := range []struct {
		label string
		kinds []string
	}{{"exposes", exposedKinds}, {"consumes", append(slices.Clone(consumedKinds[:4]), "table")}} {
		xs := topIfaces(key, group.kinds, n)
		for _, x := range xs {
			fmt.Fprintf(&b, "- %s %s %s (%s:%d", group.label, ifaceLabel(x.Kind), x.Key, x.Path, x.Line)
			if x.Count > 1 {
				fmt.Fprintf(&b, ", %d places", x.Count)
			}
			b.WriteString(")\n")
		}
	}
	var pk []string
	for _, x := range topIfaces(key, []string{"package_import"}, 15) {
		pk = append(pk, x.Key)
	}
	if len(pk) > 0 {
		fmt.Fprintf(&b, "- imports packages: %s\n", strings.Join(pk, ", "))
	}
	return strings.TrimSpace(b.String())
}

var wordTokRe = gWordRe

// repoGraphBlock is the repository chat's graph block: the facts, then for the identifiers the question names
// (functions, routes), where they are defined, who calls them and which repositories consume them.
func repoGraphBlock(owner, name, question string) string {
	key := repoKey(owner, name)
	facts := graphFacts(owner, name, 12)
	if strings.HasPrefix(facts, "(no code graph") {
		return facts
	}
	var b strings.Builder
	b.WriteString(facts + "\n")
	seen := map[string]bool{}
	n := 0
	for _, w := range wordTokRe.FindAllString(question, 40) {
		if len(w) < 4 || seen[w] || n >= 5 {
			continue
		}
		seen[w] = true
		var defs []graphSymbol
		dbRows(`SELECT id, path, name, kind, exported, line, end_line FROM code_symbols WHERE repo = $1 AND name = $2 ORDER BY path LIMIT 4`,
			[]any{key, w}, func(r pgx.Rows) error {
				var s graphSymbol
				if err := r.Scan(&s.ID, &s.Path, &s.Name, &s.Kind, &s.Exported, &s.Line, &s.End); err == nil {
					defs = append(defs, s)
				}
				return nil
			})
		if len(defs) == 0 {
			continue
		}
		n++
		for _, d := range defs {
			fmt.Fprintf(&b, "- %s `%s` defined at %s:%d\n", d.Kind, symShort(d.ID), d.Path, d.Line)
		}
		var callers []string
		dbRows(`SELECT path, line, from_symbol FROM code_refs WHERE repo = $1 AND to_name = $2 AND kind = 'call' ORDER BY path, line LIMIT 9`,
			[]any{key, w}, func(r pgx.Rows) error {
				var p, s string
				var l int
				if r.Scan(&p, &l, &s) == nil {
					c := fmt.Sprintf("%s:%d", p, l)
					if s != "" {
						c += " in " + symShort(s)
					}
					callers = append(callers, c)
				}
				return nil
			})
		if len(callers) > 0 {
			if len(callers) > 8 {
				callers = append(callers[:8], "more")
			}
			fmt.Fprintf(&b, "  called (by name) from: %s\n", strings.Join(callers, "; "))
		}
	}
	return strings.TrimSpace(b.String())
}

// mapGraphBlock is the map chat's graph block: each interface and package edge with a few pieces of evidence.
func mapGraphBlock() string {
	var b strings.Builder
	for _, e := range queryEdges(`WHERE kind IN ('interface', 'package') AND status <> 'dismissed' ORDER BY strength DESC, id LIMIT 40`) {
		fmt.Fprintf(&b, "- %s -> %s (%s, %s, %d places): %s\n", e.From, e.To, e.Kind, e.Status, e.EvidenceCount, e.Note)
		for i, x := range e.Evidence {
			if i == 3 {
				break
			}
			fmt.Fprintf(&b, "  %s %s at %s -> %s\n", x.Kind, x.Key, x.From, x.To)
		}
	}
	if b.Len() == 0 {
		return "(none: no two listed repositories' code meets yet, or they are not graphed)"
	}
	return strings.TrimSpace(b.String())
}
