package main

// The code graph's Go extractor: go/parser, so Go symbols, calls, imports, routes and HTTP calls are exact as
// written (names are still matched to definitions by name: no type checking, so a method call x.Run() counts
// for every Run).

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
)

var goBuiltins = set("append", "cap", "clear", "close", "complex", "copy", "delete", "imag", "len", "make", "max", "min",
	"new", "panic", "print", "println", "real", "recover", "string", "int", "int8", "int16", "int32", "int64", "uint",
	"uint8", "uint16", "uint32", "uint64", "uintptr", "float32", "float64", "byte", "rune", "bool", "error", "any")

var httpMethods = set("GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS")

// goRouteMethods: router methods that register a route with a path and a handler (chi, gin, echo, fiber, gorilla).
var goRouteMethods = map[string]string{
	"Get": "GET", "Post": "POST", "Put": "PUT", "Delete": "DELETE", "Patch": "PATCH", "Head": "HEAD", "Options": "OPTIONS",
	"GET": "GET", "POST": "POST", "PUT": "PUT", "DELETE": "DELETE", "PATCH": "PATCH", "HEAD": "HEAD", "OPTIONS": "OPTIONS",
	"Any": "ANY", "Handle": "ANY", "HandleFunc": "ANY", "Match": "ANY", "MethodFunc": "", "Method": "",
}

var goPatternRe = regexp.MustCompile(`^(GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\s+(\S*?)(/\S*)$`)

// extractGo parses a Go file; false when go/parser refuses it.
func extractGo(fg *FileGraph, src []byte) bool {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, fg.Path, src, parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	grpcFile := false
	for _, im := range f.Imports {
		spec, _ := strconv.Unquote(im.Path.Value)
		fg.Imports = append(fg.Imports, GRef{Kind: "import", Spec: "go:" + spec, Line: line(im.Pos()), Sym: -1})
		if strings.Contains(spec, "grpc") {
			grpcFile = true
		}
	}
	// symbols; a call belongs to the innermost symbol around its line
	recvName := func(fd *ast.FuncDecl) string {
		if fd.Recv == nil || len(fd.Recv.List) == 0 {
			return ""
		}
		t := fd.Recv.List[0].Type
		for {
			switch x := t.(type) {
			case *ast.StarExpr:
				t = x.X
				continue
			case *ast.IndexExpr:
				t = x.X
				continue
			case *ast.IndexListExpr:
				t = x.X
				continue
			case *ast.Ident:
				return x.Name
			}
			return ""
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			s := GSym{Name: d.Name.Name, Kind: "func", Exported: ast.IsExported(d.Name.Name), Line: line(d.Pos()), End: line(d.End())}
			if r := recvName(d); r != "" {
				s.Kind, s.Parent = "method", r
			}
			fg.Syms = append(fg.Syms, s)
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				switch sp := sp.(type) {
				case *ast.TypeSpec:
					kind := "type"
					switch sp.Type.(type) {
					case *ast.StructType:
						kind = "struct"
					case *ast.InterfaceType:
						kind = "interface"
					}
					fg.Syms = append(fg.Syms, GSym{Name: sp.Name.Name, Kind: kind, Exported: ast.IsExported(sp.Name.Name), Line: line(sp.Pos()), End: line(sp.End())})
				case *ast.ValueSpec:
					// var name = func(...) {...}: a function prism's tests (and many programs) swap out
					for i, n := range sp.Names {
						if i < len(sp.Values) {
							if fl, ok := sp.Values[i].(*ast.FuncLit); ok {
								fg.Syms = append(fg.Syms, GSym{Name: n.Name, Kind: "func", Exported: ast.IsExported(n.Name), Line: line(n.Pos()), End: line(fl.End())})
							}
						}
					}
				}
			}
		}
	}
	// route group prefixes: g := r.Group("/v1") (gin, echo), r.Route("/v1", func(r chi.Router) {...}) (chi)
	groups := map[string]string{}
	type span struct {
		a, b   token.Pos
		prefix string
	}
	var routeSpans []span
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == 1 && len(n.Rhs) == 1 {
				if id, ok := n.Lhs[0].(*ast.Ident); ok {
					if c, ok := n.Rhs[0].(*ast.CallExpr); ok {
						if sel, ok := c.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Group" || sel.Sel.Name == "PathPrefix" || sel.Sel.Name == "Subrouter") && len(c.Args) >= 1 {
							if p, ok := goLit(c.Args[0]); ok {
								base := ""
								if x, ok := sel.X.(*ast.Ident); ok {
									base = groups[x.Name]
								}
								groups[id.Name] = base + p
							}
						}
					}
				}
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Route" || sel.Sel.Name == "Mount") && len(n.Args) == 2 {
				if p, ok := goLit(n.Args[0]); ok {
					if fl, ok := n.Args[1].(*ast.FuncLit); ok {
						routeSpans = append(routeSpans, span{fl.Pos(), fl.End(), p})
					}
				}
			}
		}
		return true
	})
	prefixAt := func(pos token.Pos, recv ast.Expr) string {
		p := ""
		for _, s := range routeSpans {
			if s.a <= pos && pos < s.b {
				p += s.prefix
			}
		}
		if x, ok := recv.(*ast.Ident); ok {
			p += groups[x.Name]
		}
		return p
	}
	// gorilla: r.HandleFunc("/x", h).Methods("POST")
	methodsOf := map[*ast.CallExpr]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Methods" && len(c.Args) > 0 {
				if inner, ok := sel.X.(*ast.CallExpr); ok {
					if m, ok := goLit(c.Args[0]); ok {
						methodsOf[inner] = strings.ToUpper(m)
					}
				}
			}
		}
		return true
	})
	symAt := func(p token.Pos) int { return fg.enclosing(line(p)) }
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			if cl, ok := n.(*ast.CompositeLit); ok && cl.Type != nil {
				if name := goName(cl.Type); name != "" && !goBuiltins[name] {
					fg.Refs = append(fg.Refs, GRef{Kind: "uses", To: name, Line: line(cl.Pos()), Sym: symAt(cl.Pos())})
				}
			}
			return true
		}
		ln := line(c.Pos())
		name := goName(c.Fun)
		if name != "" && !goBuiltins[name] {
			fg.Refs = append(fg.Refs, GRef{Kind: "call", To: name, Line: ln, Sym: symAt(c.Pos())})
		}
		goIfaceCall(fg, c, ln, grpcFile, methodsOf[c], prefixAt)
		return true
	})
	return true
}

// goName is the name a call or type expression ends in: f, pkg.F, x.y.Method, T[int].
func goName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.IndexExpr:
		return goName(x.X)
	case *ast.IndexListExpr:
		return goName(x.X)
	case *ast.ParenExpr:
		return goName(x.X)
	}
	return ""
}

// goLit is a string literal's value.
func goLit(e ast.Expr) (string, bool) {
	if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
		s, err := strconv.Unquote(b.Value)
		return s, err == nil
	}
	return "", false
}

// goURL reads a URL expression: a literal, a concatenation (a non-literal part is a parameter, "{}"), or a
// fmt.Sprintf whose format is a literal (its verbs are parameters).
func goURL(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		return goLit(x)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		a, aok := goURL(x.X)
		b, bok := goURL(x.Y)
		if !aok && !bok {
			return "", false
		}
		if !aok {
			a = "{}"
		}
		if !bok {
			b = "{}"
		}
		return a + b, true
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Sprintf" || sel.Sel.Name == "Errorf") && len(x.Args) > 0 {
			return goLit(x.Args[0])
		}
	case *ast.ParenExpr:
		return goURL(x.X)
	}
	return "", false
}

// goMethod reads an HTTP method argument: "POST", http.MethodPost.
func goMethod(e ast.Expr) (string, bool) {
	if s, ok := goLit(e); ok && httpMethods[strings.ToUpper(s)] {
		return strings.ToUpper(s), true
	}
	if sel, ok := e.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "Method") {
		m := strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method"))
		return m, httpMethods[m]
	}
	return "", false
}

var goGRPCClientRe = regexp.MustCompile(`^New(\w+)Client$`)
var goGRPCServerRe = regexp.MustCompile(`^Register(\w+)Server$`)

// goIfaceCall reads one call for routes, HTTP calls and gRPC.
func goIfaceCall(fg *FileGraph, c *ast.CallExpr, ln int, grpcFile bool, methods string, prefixAt func(token.Pos, ast.Expr) string) {
	sel, isSel := c.Fun.(*ast.SelectorExpr)
	name := goName(c.Fun)
	// "METHOD /path" in one literal: a Go 1.22 ServeMux pattern, or a registrar like prism's own api("GET /api/x", h)
	if len(c.Args) >= 2 {
		if s, ok := goLit(c.Args[0]); ok {
			if m := goPatternRe.FindStringSubmatch(s); m != nil {
				p := ""
				if isSel {
					p = prefixAt(c.Pos(), sel.X)
				}
				addRoute(fg, m[1], p+m[3], "", ln)
				return
			}
		}
	}
	if isSel {
		recv := ""
		if x, ok := sel.X.(*ast.Ident); ok {
			recv = x.Name
		}
		// the standard client
		if recv == "http" {
			switch name {
			case "Get", "Head", "Post", "PostForm":
				if len(c.Args) > 0 {
					if u, ok := goURL(c.Args[0]); ok {
						addCall(fg, strings.ToUpper(strings.TrimSuffix(name, "Form")), u, "net/http", ln)
					}
				}
				return
			case "NewRequest", "NewRequestWithContext":
				i := 0
				if name == "NewRequestWithContext" {
					i = 1
				}
				if len(c.Args) > i+1 {
					m, _ := goMethod(c.Args[i])
					if u, ok := goURL(c.Args[i+1]); ok {
						addCall(fg, m, u, "net/http", ln)
					}
				}
				return
			}
		}
		// a router: r.Get("/x", h), r.HandleFunc("/x", h).Methods("POST"), e.GET("/x", h)
		if m, ok := goRouteMethods[name]; ok && len(c.Args) >= 2 {
			if s, ok := goLit(c.Args[0]); ok && strings.HasPrefix(s, "/") {
				if methods != "" {
					m = methods
				}
				if m == "" {
					m = "ANY"
				}
				addRoute(fg, m, prefixAt(c.Pos(), sel.X)+s, "", ln)
				return
			}
		}
		// a client's c.Get("https://…") with one argument
		if m, ok := goRouteMethods[name]; ok && m != "ANY" && m != "" && len(c.Args) == 1 {
			if u, ok := goURL(c.Args[0]); ok && looksURL(u) {
				addCall(fg, m, u, "client", ln)
				return
			}
		}
		if grpcFile {
			if m := goGRPCClientRe.FindStringSubmatch(name); m != nil {
				fg.addIface("grpc_call", m[1], "client", ln)
			}
			if m := goGRPCServerRe.FindStringSubmatch(name); m != nil {
				fg.addIface("grpc_service", m[1], "registered", ln)
			}
		}
	}
	// a client call that takes the method and then the URL: do("GET", url), client.Do(ctx, "POST", fmt.Sprintf(...))
	for i := 0; i+1 < len(c.Args) && i < 2; i++ {
		if m, ok := goMethod(c.Args[i]); ok {
			if u, ok := goURL(c.Args[i+1]); ok && (strings.Contains(u, "/") || looksURL(u)) {
				addCall(fg, m, u, name, ln)
			}
			return
		}
	}
}

// looksURL: an absolute URL or a path.
func looksURL(u string) bool {
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "/") || strings.HasPrefix(u, "{}/")
}

func addRoute(fg *FileGraph, method, path, detail string, line int) {
	if k, ok := normHTTPKey(method, path); ok {
		fg.addIface("http_route", k, detail, line)
	}
}

func addCall(fg *FileGraph, method, url, detail string, line int) {
	if method == "" {
		method = "ANY"
	}
	if k, ok := normHTTPKey(method, url); ok {
		fg.addIface("http_call", k, detail, line)
	}
}
