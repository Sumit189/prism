package main

// The code graph's interfaces: how code in one repository reaches another. Kinds (code_ifaces.kind):
//
//	http_route      a route it serves: "POST /v1/signup"
//	http_call       a request it makes: "POST /v1/signup" (ANY when the method can't be read)
//	grpc_service    a gRPC service it defines or serves: "prism.auth.Auth/Login", "Auth"
//	grpc_call       a gRPC client it makes: "Auth"
//	graphql         a root field its schema serves: "Query.users"
//	graphql_op      a root field an operation asks for: "Query.users"
//	topic_pub       a topic, queue or channel it publishes to: "orders.created"
//	topic_sub       one it consumes
//	table           a database table it defines ("defines") or queries ("uses")
//	config          an environment or config key it reads: "DATABASE_URL"
//	package_pub     the package it publishes: "npm:@prism/ui", "go:github.com/prism/lib", "pypi:prism-client"
//	package_import  a package it depends on, same spelling
//
// Every pattern runs on lexSource's code, so a route in a comment or a URL in a log message's prose doesn't count;
// the value comes from the string literal the pattern ends at. Paths are normalized so a call and a route meet:
// "/users/:id", "/users/{id}", "/users/<int:id>", "/users/[id]" and `/users/${id}` are all "/users/{}".

import (
	"cmp"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// isPrefixPair: two letters that prefix a string literal together (rb"…", Rb'…', $@"…").
func isPrefixPair(p string) bool {
	switch strings.ToLower(p) {
	case "rb", "br", "fr", "rf", "$@", "@$":
		return true
	}
	return false
}

// ----- HTTP keys -----

var (
	tmplParamRe = regexp.MustCompile(`\$\{[^{}]*(?:\{[^{}]*\}[^{}]*)*\}|#\{[^}]*\}|\{\{[^}]*\}\}|%[-+#0-9.]*[sdvqxf]`)
	djangoRe    = regexp.MustCompile(`\(\?P<\w+>[^)]*\)|\[\^/\]\+|\\d\+|\\w\+`)
)

// normHTTPKey makes "METHOD /path" from a method and a route or URL as written; false when it isn't a path.
func normHTTPKey(method, raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = tmplParamRe.ReplaceAllString(s, "{}")
	if strings.HasPrefix(s, "^") || strings.HasSuffix(s, "$") || strings.Contains(s, "(?P<") { // a Django re_path, roughly
		s = djangoRe.ReplaceAllString(strings.Trim(s, "^$"), "{}")
		if strings.ContainsAny(s, "^$()|*+?") {
			return "", false
		}
	}
	if i := strings.Index(s, "://"); i >= 0 {
		rest := s[i+3:]
		j := strings.IndexByte(rest, '/')
		if j < 0 {
			rest = "/"
		} else {
			rest = rest[j:]
		}
		s = rest
	}
	for strings.HasPrefix(s, "{") { // a base URL from a variable: {}/v1/x, {_base}/v1/x
		j := strings.IndexByte(s, '}')
		if j < 0 || strings.Contains(s[:j], "/") {
			break
		}
		s = s[j+1:]
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if s == "" || strings.ContainsAny(s, " \t\n\"'<>`\\") && !strings.Contains(s, "<") {
		if s == "" {
			s = "/"
		} else {
			return "", false
		}
	}
	var segs []string
	for _, seg := range strings.Split(s, "/") {
		switch {
		case seg == "" || seg == ".":
			continue
		case strings.HasPrefix(seg, ":") || seg == "*" || strings.HasPrefix(seg, "*") || strings.Contains(seg, "{") ||
			strings.HasPrefix(seg, "<") && strings.HasSuffix(seg, ">") || strings.HasPrefix(seg, "[") && strings.HasSuffix(seg, "]"):
			seg = "{}"
		case strings.ContainsAny(seg, " <>\"'`\\"):
			return "", false
		default:
			seg = strings.ToLower(seg)
		}
		segs = append(segs, seg)
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" || method == "ALL" || method == "*" || method == "MATCH" {
		method = "ANY"
	}
	if !httpMethods[method] && method != "ANY" {
		return "", false
	}
	p := "/" + strings.Join(segs, "/")
	if len(p) > 250 {
		return "", false
	}
	return method + " " + p, true
}

// splitHTTPKey is a key's method and path segments.
func splitHTTPKey(k string) (string, []string) {
	m, p, _ := strings.Cut(k, " ")
	var segs []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	return m, segs
}

// httpMatch says how well a call's key reaches a route's key: 3 the same path (a parameter matches any segment, and
// a call's parameter may stand for several segments, as a variable holding "owner/name" does), 2 the route is the
// end of the call's path (a base URL or a mount prefix in front; the route then has at least two segments, one of
// them literal), 0 no match. Methods must agree unless either is ANY. A path with no literal segment never matches.
func httpMatch(call, route string) int {
	cm, cs := splitHTTPKey(call)
	rm, rs := splitHTTPKey(route)
	if cm != rm && cm != "ANY" && rm != "ANY" {
		return 0
	}
	if !slices.ContainsFunc(rs, func(s string) bool { return s != "{}" }) || !slices.ContainsFunc(cs, func(s string) bool { return s != "{}" }) {
		return 0
	}
	if segsMatch(cs, rs) {
		return 3
	}
	lit := 0
	for _, s := range rs {
		if s != "{}" {
			lit++
		}
	}
	if len(rs) >= 2 && lit >= 1 && len(cs) > len(rs) {
		for k := 1; k < len(cs); k++ {
			if segsMatch(cs[k:], rs) {
				return 2
			}
		}
	}
	return 0
}

// segsMatch matches whole paths: a route's {} takes one segment; a call's {} takes one or more.
func segsMatch(cs, rs []string) bool {
	if len(cs) == 0 || len(rs) == 0 {
		return len(cs) == 0 && len(rs) == 0
	}
	if cs[0] == "{}" {
		for k := 1; k <= len(rs); k++ {
			if segsMatch(cs[1:], rs[k:]) {
				return true
			}
		}
		return false
	}
	return (rs[0] == "{}" || rs[0] == cs[0]) && segsMatch(cs[1:], rs[1:])
}

// ----- tables and topics -----

var sqlKeywords = set("select", "where", "set", "values", "from", "join", "into", "table", "if", "not", "exists", "only",
	"lateral", "unnest", "generate_series", "jsonb_to_recordset", "json_each", "jsonb_array_elements", "the", "a", "an",
	"each", "all", "any", "dual", "excluded", "new", "old", "returning", "on", "using", "as", "with", "recursive")

// normTable is a table name as matched: no schema, no quotes, lower case; "" when it isn't one.
func normTable(name string) string {
	name = strings.Trim(strings.TrimSpace(name), "`\"[]'")
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = strings.Trim(name[i+1:], "`\"[]")
	}
	name = strings.ToLower(name)
	if len(name) < 2 || len(name) > 63 || sqlKeywords[name] {
		return ""
	}
	for _, c := range name {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return ""
		}
	}
	return name
}

var (
	createTableRe = regexp.MustCompile(`(?i)\bcreate\s+(?:unlogged\s+|temp(?:orary)?\s+)?table\s+(?:if\s+not\s+exists\s+)?([\w."\x60\[\]]+)`)
	useTableRe    = regexp.MustCompile(`(?i)\b(?:from|join|into|update)\s+([\w."\x60\[\]]+)`)
	sqlishRe      = regexp.MustCompile(`(?i)^\s*(?:select|insert|update|delete|with|create|alter)\s|\b(?:SELECT\s.+\sFROM|INSERT\s+INTO|DELETE\s+FROM|UPDATE\s+\S+\s+SET|CREATE\s+TABLE)\b`)
)

// sqlTables reads SQL text (a .sql file, or a string literal at line) for the tables it creates and the ones it
// queries.
func sqlTables(fg *FileGraph, text string, line int) {
	for _, m := range createTableRe.FindAllStringSubmatchIndex(text, -1) {
		if t := normTable(text[m[2]:m[3]]); t != "" {
			fg.addIface("table", t, "defines", line+strings.Count(text[:m[0]], "\n"))
		}
	}
	for _, m := range useTableRe.FindAllStringSubmatchIndex(text, -1) {
		if t := normTable(text[m[2]:m[3]]); t != "" && !strings.HasPrefix(strings.ToLower(text[m[2]:m[3]]), "pg_") {
			fg.addIface("table", t, "uses", line+strings.Count(text[:m[0]], "\n"))
		}
	}
}

// ----- the lexical interface patterns -----

// litPat is a pattern that ends where a string literal starts; the literal is the interface's value.
type litPat struct {
	langs  string // space-separated languages, "" for all
	re     *regexp.Regexp
	kind   string
	method string // fixed method; "$1" the first submatch; "" read from the call (method: "POST")
	detail string
}

func (p litPat) for_(lang string) bool {
	return p.langs == "" || strings.Contains(" "+p.langs+" ", " "+lang+" ")
}

var (
	jsServerRe   = regexp.MustCompile(`^(express|fastify|koa|@koa/router|koa-router|hono|restify|@hapi/hapi|@nestjs/\w+|polka|h3)$`)
	methodOptRe  = regexp.MustCompile(`(?i)\bmethod\s*[:=]\s*$`)
	methodWordRe = regexp.MustCompile(`(?i)\b(?:RequestMethod|HttpMethod|Method)\.(GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\b`)
)

var routePats = []litPat{
	// Express, Fastify, Koa, Hono (server files only: see lexIfaces)
	{langs: "javascript typescript", re: regexp.MustCompile(`\b(?:app|router|server|fastify|route|routes|r|api\w*Router|\w+Router|\w+App)\.(get|post|put|delete|patch|all|head|options)\s*\(\s*$`), kind: "http_route", method: "$1", detail: "server"},
	// NestJS
	{langs: "javascript typescript", re: regexp.MustCompile(`@(Get|Post|Put|Delete|Patch|All|Head|Options)\s*\(\s*$`), kind: "http_route", method: "$1", detail: "nest"},
	// Flask, FastAPI, Starlette, Sanic, aiohttp decorators
	{langs: "python", re: regexp.MustCompile(`@\w+(?:\.\w+)*\.(route|get|post|put|delete|patch|head|options|api_route)\s*\(\s*$`), kind: "http_route", method: "$1", detail: "decorator"},
	{langs: "python", re: regexp.MustCompile(`(?:^|[^.\w])(?:re_)?path\s*\(\s*$`), kind: "http_route", method: "ANY", detail: "django"},
	// Spring, Micronaut; Retrofit is a client (see below); a @FeignClient file is a client too (lexIfaces)
	{langs: "java kotlin", re: regexp.MustCompile(`@(Get|Post|Put|Delete|Patch|Request)Mapping\s*\(\s*(?:(?:value|path)\s*=\s*)?\{?\s*$`), kind: "http_route", method: "$1", detail: "spring"},
	{langs: "java kotlin", re: regexp.MustCompile(`@Path\s*\(\s*(?:value\s*=\s*)?$`), kind: "http_route", method: "", detail: "jax-rs"},
	// Ktor routing
	{langs: "kotlin", re: regexp.MustCompile(`(?m)^\s*(get|post|put|delete|patch|head|options)\s*\(\s*$`), kind: "http_route", method: "$1", detail: "ktor"},
	// ASP.NET
	{langs: "csharp", re: regexp.MustCompile(`\[Http(Get|Post|Put|Delete|Patch|Head|Options)\s*\(\s*(?:template\s*:\s*)?$`), kind: "http_route", method: "$1", detail: "aspnet"},
	{langs: "csharp", re: regexp.MustCompile(`\.Map(Get|Post|Put|Delete|Patch)\s*\(\s*$`), kind: "http_route", method: "$1", detail: "minimal api"},
	// Laravel, Symfony
	{langs: "php", re: regexp.MustCompile(`Route::(get|post|put|delete|patch|any|options)\s*\(\s*$`), kind: "http_route", method: "$1", detail: "laravel"},
	{langs: "php", re: regexp.MustCompile(`#\[Route\s*\(\s*(?:path\s*:\s*)?$`), kind: "http_route", method: "", detail: "symfony"},
	// Sinatra, Grape, Rails routes
	{langs: "ruby", re: regexp.MustCompile(`(?m)^[ \t]*(get|post|put|patch|delete|match)[ \t(]+$`), kind: "http_route", method: "$1", detail: "ruby"},
	// actix-web, Rocket attributes; axum .route("/x", get(h))
	{langs: "rust", re: regexp.MustCompile(`#\[(get|post|put|delete|patch|head|options)\s*\(\s*$`), kind: "http_route", method: "$1", detail: "attribute"},
	{langs: "rust", re: regexp.MustCompile(`\.route\s*\(\s*$`), kind: "http_route", method: "", detail: "axum"},
}

var callPats = []litPat{
	{langs: "javascript typescript", re: regexp.MustCompile(`\bfetch\s*\(\s*$`), kind: "http_call", method: "", detail: "fetch"},
	{langs: "javascript typescript", re: regexp.MustCompile(`\b(?:axios|http|https|api|client|request|ky|got|superagent|\$http|this\.http|\w*[Cc]lient|\w*[Aa]pi|\w*[Hh]ttp)\.(get|post|put|delete|patch|head)\s*(?:<[^>()]*>)?\(\s*$`), kind: "http_call", method: "$1", detail: "client"},
	{langs: "javascript typescript", re: regexp.MustCompile(`\b(?:api|apiFetch|fetchJSON|fetchJson|getJSON|postJSON|request|useFetch|useSWR|\$fetch|ajax|http)\s*(?:<[^>()]*>)?\(\s*$`), kind: "http_call", method: "", detail: "client"},
	{langs: "python", re: regexp.MustCompile(`\b(?:requests|httpx|session|client|aiohttp|http|\w*_client|\w*session|self\.\w*(?:client|session))\.(get|post|put|delete|patch|head)\s*\(\s*$`), kind: "http_call", method: "$1", detail: "client"},
	{langs: "java kotlin", re: regexp.MustCompile(`\b\w*[Tt]emplate\.(get|post|put|delete|patch)(?:For\w+)?\s*\(\s*$`), kind: "http_call", method: "$1", detail: "RestTemplate"},
	{langs: "java kotlin", re: regexp.MustCompile(`\b\w*[Tt]emplate\.exchange\s*\(\s*$`), kind: "http_call", method: "", detail: "RestTemplate"},
	{langs: "java kotlin", re: regexp.MustCompile(`\.(get|post|put|delete|patch)\(\)\s*\.uri\s*\(\s*$`), kind: "http_call", method: "$1", detail: "WebClient"},
	{langs: "java kotlin", re: regexp.MustCompile(`@(GET|POST|PUT|DELETE|PATCH|HEAD)\s*\(\s*(?:value\s*=\s*)?$`), kind: "http_call", method: "$1", detail: "Retrofit"},
	{langs: "java kotlin", re: regexp.MustCompile(`\.url\s*\(\s*$`), kind: "http_call", method: "", detail: "OkHttp"},
	{langs: "kotlin", re: regexp.MustCompile(`\b\w*[Cc]lient\.(get|post|put|delete|patch)\s*\(\s*$`), kind: "http_call", method: "$1", detail: "Ktor client"},
	{langs: "csharp", re: regexp.MustCompile(`\.(Get|Post|Put|Delete|Patch)(?:Async|FromJsonAsync|AsJsonAsync|StringAsync|ByteArrayAsync|StreamAsync)\s*(?:<[^>()]*>)?\(\s*$`), kind: "http_call", method: "$1", detail: "HttpClient"},
	{langs: "csharp", re: regexp.MustCompile(`new\s+HttpRequestMessage\s*\(\s*HttpMethod\.(Get|Post|Put|Delete|Patch)\s*,\s*$`), kind: "http_call", method: "$1", detail: "HttpClient"},
	{langs: "php", re: regexp.MustCompile(`Http::(?:\w+\([^)]*\)->)*(get|post|put|delete|patch)\s*\(\s*$`), kind: "http_call", method: "$1", detail: "Http"},
	{langs: "php", re: regexp.MustCompile(`->(get|post|put|delete|patch)\s*\(\s*$`), kind: "http_call", method: "$1", detail: "client"},
	{langs: "ruby", re: regexp.MustCompile(`\b(?:HTTParty|Faraday|RestClient|Excon|Typhoeus|HTTP|conn|connection|client|http)\.(get|post|put|patch|delete)[ \t(]+$`), kind: "http_call", method: "$1", detail: "client"},
	{langs: "ruby", re: regexp.MustCompile(`Net::HTTP::(Get|Post|Put|Patch|Delete)\.new\s*\(\s*$`), kind: "http_call", method: "$1", detail: "Net::HTTP"},
	{langs: "ruby", re: regexp.MustCompile(`\bURI(?:\.parse)?\s*\(\s*$`), kind: "http_call", method: "", detail: "URI"},
	{langs: "rust", re: regexp.MustCompile(`\breqwest::(get)\s*\(\s*(?:&?format!\(\s*)?$`), kind: "http_call", method: "$1", detail: "reqwest"},
	{langs: "rust", re: regexp.MustCompile(`\.(get|post|put|delete|patch)\s*\(\s*(?:&?format!\(\s*)?$`), kind: "http_call", method: "$1", detail: "client"},
}

var topicPats = []litPat{
	{re: regexp.MustCompile(`\b(?:[Pp]ublish\w*|[Pp]roduce\w*|sendToQueue|basic_publish|[Ee]nqueue|PublishAsync|XAdd|xadd|rpush|lpush)\s*\(\s*(?:ctx\s*,\s*|context\.\w+\(\)\s*,\s*)?$`), kind: "topic_pub"},
	{re: regexp.MustCompile(`\b(?:[Ss]ubscribe\w*|QueueSubscribe\w*|consume|basic_consume|psubscribe|PSubscribe|XReadGroup|blpop|brpop)\s*\(\s*(?:ctx\s*,\s*|context\.\w+\(\)\s*,\s*)?(?:\[\s*)?$`), kind: "topic_sub"},
	{re: regexp.MustCompile(`\b(?:kafkaTemplate|producer|kafkaProducer|\w*[Pp]roducer)\.send\s*\(\s*(?:\{\s*topic\s*:\s*)?$`), kind: "topic_pub"},
	{re: regexp.MustCompile(`new\s+ProducerRecord\s*(?:<[^>]*>)?\s*\(\s*$`), kind: "topic_pub"},
	{re: regexp.MustCompile(`@(?:KafkaListener|RabbitListener|SqsListener|JmsListener)\s*\(\s*(?:topics|queues|value|destination)?\s*=?\s*\{?\s*$`), kind: "topic_sub"},
	{re: regexp.MustCompile(`\bKafkaConsumer\s*\(\s*$`), kind: "topic_sub"},
	{re: regexp.MustCompile(`\.subscribe\s*\(\s*\{\s*topics?\s*:\s*\[?\s*$`), kind: "topic_sub"},
}

var (
	topicFieldRe = regexp.MustCompile(`\b(?:Topic|topic|QueueName|queueName|queue_name|QueueUrl|queueUrl|queue_url|Subject|subject|Channel|channel)\s*[:=]\s*$`)
	topicPubCtx  = regexp.MustCompile(`(?i)producer|writer|publish|send|emit|produce`)
	topicSubCtx  = regexp.MustCompile(`(?i)consumer|reader|subscri|receive|listen|consume|poll`)
)

var tablePats = []litPat{
	{re: regexp.MustCompile(`\b(?:__tablename__|db_table|table_name|tableName|\$table)\s*[:=]\s*$`), kind: "table", detail: "defines"},
	{re: regexp.MustCompile(`@Table\s*\(\s*name\s*=\s*$`), kind: "table", detail: "defines"},
	{re: regexp.MustCompile(`@Entity\s*\(\s*(?:\{\s*name\s*:\s*)?$`), kind: "table", detail: "defines"},
	{re: regexp.MustCompile(`\[Table\s*\(\s*$`), kind: "table", detail: "defines"},
	{re: regexp.MustCompile(`\bTableName\(\)\s*string\s*\{\s*return\s*$`), kind: "table", detail: "defines"},
	{re: regexp.MustCompile(`\.define\s*\(\s*$`), langs: "javascript typescript", kind: "table", detail: "defines"},
	{re: regexp.MustCompile(`\.createTable\s*\(\s*$`), kind: "table", detail: "defines"},
	{re: regexp.MustCompile(`\b(?:knex|db|trx)\s*\(\s*$`), langs: "javascript typescript", kind: "table", detail: "uses"},
	{re: regexp.MustCompile(`\b(?:\.table|\.from|DB::table)\s*\(\s*$`), kind: "table", detail: "uses"},
}

var configPats = []litPat{
	{re: regexp.MustCompile(`\b(?:os\.Getenv|os\.LookupEnv|os\.getenv|os\.environ\.get|os\.environ\[|getenv|System\.getenv|Environment\.GetEnvironmentVariable|env::var|std::env::var|ENV\.fetch|ENV\[|env|\$_ENV\[|\$_SERVER\[|process\.env\[|viper\.Get\w*|config\.get|Deno\.env\.get)\s*\(?\s*$`), kind: "config"},
}

var (
	envDotRe     = regexp.MustCompile(`\b(?:process\.env|import\.meta\.env)\.([A-Z][A-Z0-9_]+)\b`)
	railsModelRe = regexp.MustCompile(`(?m)^\s*class\s+(\w+)\s*<\s*(?:ApplicationRecord|ActiveRecord::Base)\b`)
	controllerRe = regexp.MustCompile(`@Controller\s*\(\s*$`)
	nextRouteRe  = regexp.MustCompile(`(?m)^\s*export\s+(?:async\s+)?(?:function|const)\s+(GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\b`)
	grpcCallRes  = []*regexp.Regexp{
		regexp.MustCompile(`\b(\w+)Grpc(?:Kt)?\.new(?:Blocking|Future)?(?:Coroutine)?Stub\s*\(`),
		regexp.MustCompile(`\.(\w+)Stub\s*\(`),
		regexp.MustCompile(`new\s+(?:[\w.]+\.)?(\w+)Client\s*\(`),
		regexp.MustCompile(`\b(\w+)Client::(?:connect|new)\s*\(`),
	}
	grpcServiceRes = []*regexp.Regexp{
		regexp.MustCompile(`\b(\w+)Grpc(?:Kt)?\.\w*ImplBase\b`),
		regexp.MustCompile(`\badd_(\w+)Servicer_to_server\b`),
		regexp.MustCompile(`:\s*(?:[\w.]+\.)?(\w+)\.\w+Base\b`),
		regexp.MustCompile(`addService\s*\(\s*[\w.]*?\.?(\w+)\.service\b`),
		regexp.MustCompile(`\b(\w+)Server::new\s*\(`),
	}
	gqlTagRe = regexp.MustCompile(`(?:\bgql|\bgraphql)\s*\(?\s*$`)
	gqlOpLit = regexp.MustCompile(`^\s*(?:query|mutation|subscription)\b`)
	railsRes = regexp.MustCompile(`(?m)^([ \t]*)(resources?)[ \t]+:(\w+)`)
	railsNS  = regexp.MustCompile(`(?m)^([ \t]*)(?:namespace[ \t]+:(\w+)|scope[ \t]+(?:path:[ \t]*)?["']/?([\w/]+)["'])`)
)

// methodNear reads the method a call or route names in its arguments: `method: 'POST'` (fetch, axios), methods=["POST"]
// (Flask), RequestMethod.POST (Spring), HttpMethod.Post.
func methodNear(lx *lexed, from, to int) string {
	to = min(to, len(lx.code))
	code := string(lx.code[from:to])
	if m := methodWordRe.FindStringSubmatch(code); m != nil {
		return strings.ToUpper(m[1])
	}
	best := ""
	offs := lx.litOffs() // only the literals in (from, to): not every literal of the file for every call
	for i := sort.SearchInts(offs, from+1); i < len(offs) && offs[i] < to; i++ {
		off, v := offs[i], lx.lits[offs[i]]
		if methodOptRe.MatchString(string(lx.code[max(from, off-12):off])) && httpMethods[strings.ToUpper(v)] {
			return strings.ToUpper(v)
		}
		if strings.Contains(string(lx.code[max(from, off-20):off]), "methods") && httpMethods[strings.ToUpper(v)] && best == "" {
			best = strings.ToUpper(v)
		}
	}
	return best
}

// argEnd is where the call or annotation whose literal starts at off ends (its closing paren), bounded.
func argEnd(lx *lexed, off int) int {
	depth := 0
	for k := off; k < len(lx.code) && k < off+600; k++ {
		switch lx.code[k] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return k
			}
			depth--
		}
	}
	return min(off+600, len(lx.code))
}

// lexIfaces runs the interface patterns over one file.
func lexIfaces(fg *FileGraph, lx *lexed, src []byte) {
	code := string(lx.code)
	lang := fg.Lang
	// find calls each pattern's regex on the code before every string literal
	offs := make([]int, 0, len(lx.lits))
	for off := range lx.lits {
		offs = append(offs, off)
	}
	slices.Sort(offs)
	before := func(off int) string {
		// a prefixed literal (f"…", rb'…', @"…", $"…") is keyed at its quote: the pattern ends before the prefix
		for k := 0; k < 2 && off > 0 && (code[off-1] == 'f' || code[off-1] == 'r' || code[off-1] == 'b' || code[off-1] == 'F' ||
			code[off-1] == 'R' || code[off-1] == 'B' || code[off-1] == '@' || code[off-1] == '$') && (off < 2 || !isIdent(code[off-2]) || k == 0 && isPrefixPair(code[off-2:off])); k++ {
			off--
		}
		return code[max(0, off-120):off]
	}
	litStart := func(off int) int { // where the literal's quote is, past a prefix (f"…", r'…', @"…")
		for off < len(code) && isIdent(code[off]) || off < len(code) && (code[off] == '@' || code[off] == '$') {
			off++
		}
		return off
	}
	server := false
	if lang == "javascript" || lang == "typescript" {
		for _, im := range fg.Imports {
			if jsServerRe.MatchString(im.Spec) {
				server = true
			}
		}
		server = server || strings.Contains(code, "express()") || strings.Contains(code, "Router()")
	}
	feign := strings.Contains(code, "@FeignClient")
	grpcy := strings.Contains(strings.ToLower(string(src)), "grpc") || strings.Contains(string(src), "tonic")
	// a class- or file-level prefix: Spring @RequestMapping or JAX-RS @Path before the first class, NestJS
	// @Controller, ASP.NET [Route] before the class, FastAPI APIRouter(prefix=…), Flask Blueprint(url_prefix=…)
	prefix := ""
	firstClass := strings.Index(code, "class ")
	for _, off := range offs {
		b := before(off)
		switch {
		case (lang == "java" || lang == "kotlin") && (firstClass < 0 || off < firstClass) && javaPrefixRe.MatchString(b),
			lang == "csharp" && (firstClass < 0 || off < firstClass) && csRouteRe.MatchString(b),
			(lang == "javascript" || lang == "typescript") && controllerRe.MatchString(b),
			lang == "python" && pyPrefixRe.MatchString(b):
			if prefix == "" {
				prefix = "/" + strings.Trim(lx.lits[off], "/")
				if lang == "csharp" && strings.Contains(prefix, "[controller]") {
					ctl := ""
					if m := csControllerRe.FindStringSubmatch(code); m != nil {
						ctl = strings.ToLower(m[1])
					}
					prefix = strings.ReplaceAll(prefix, "[controller]", ctl)
				}
			}
		}
	}
	joinPrefix := func(p string) string {
		if prefix == "" || strings.HasPrefix(p, "http") {
			return p
		}
		return strings.TrimRight(prefix, "/") + "/" + strings.TrimLeft(p, "/")
	}
	run := func(pats []litPat, off int, b string) bool {
		for _, p := range pats {
			if !p.for_(lang) {
				continue
			}
			m := p.re.FindStringSubmatch(b)
			if m == nil {
				continue
			}
			v, line := lx.lits[off], lx.lineAt(off)
			end := argEnd(lx, litStart(off)+1)
			method := p.method
			if method == "$1" && len(m) > 1 {
				method = m[1]
			}
			kind := p.kind
			switch kind {
			case "http_route":
				if lang == "javascript" || lang == "typescript" {
					if p.detail == "server" && !server {
						continue // app.get("/x") in a browser file is a client's own helper, not a server
					}
				}
				if feign && (lang == "java" || lang == "kotlin") {
					kind = "http_call"
				}
				switch strings.ToLower(method) {
				case "request", "route", "api_route", "match", "":
					method = methodNear(lx, off, end)
				case "all", "any":
					method = "ANY"
				}
				if p.detail == "axum" {
					seg := strings.ToLower(string(lx.code[off:end]))
					found := false
					for _, mm := range axumMethodRe.FindAllStringSubmatch(seg, -1) {
						addRoute(fg, mm[1], v, "axum", line)
						found = true
					}
					if found {
						return true
					}
				}
				if p.detail == "ruby" && !strings.Contains(fg.Path, "routes") && !strings.Contains(string(lx.code[off:min(len(lx.code), end+20)]), "do") {
					continue // a Rails route file, or a Sinatra/Grape block
				}
				if lang == "ruby" && strings.Contains(fg.Path, "routes") {
					v = rubyPrefixAt(code, lx, off) + v
				}
				if lang == "python" && p.detail == "decorator" && method == "" {
					method = "GET"
				}
				if lang == "php" && p.detail == "laravel" && !strings.HasPrefix(v, "/") {
					v = "/" + v
				}
				if lang == "csharp" || lang == "java" || lang == "kotlin" || lang == "python" || lang == "javascript" || lang == "typescript" {
					if p.detail != "server" && p.detail != "ktor" {
						v = joinPrefix(v)
					}
				}
				if p.detail == "django" && !strings.Contains(code, "urlpatterns") {
					continue
				}
				if p.detail == "spring" && firstClass >= 0 && off < firstClass {
					continue // the class-level @RequestMapping is the prefix
				}
				if p.detail == "jax-rs" {
					if off < firstClass || firstClass < 0 {
						continue // the class-level @Path is the prefix
					}
					around := string(lx.code[max(0, off-120):min(len(lx.code), end+120)])
					if mm := jaxMethodRe.FindStringSubmatch(around); mm != nil {
						method = mm[1]
					} else {
						continue
					}
				}
				if kind == "http_call" {
					addCall(fg, method, v, "feign", line)
				} else if (strings.HasPrefix(v, "/") || lang == "csharp" || lang == "python" || lang == "java" || lang == "kotlin" || lang == "php" || lang == "ruby" || prefix != "") && !strings.Contains(v, "://") {
					addRoute(fg, method, v, p.detail, line)
				}
				return true
			case "http_call":
				if !strings.Contains(v, "/") || strings.ContainsAny(strings.TrimSpace(v), " \n") {
					continue
				}
				if (lang == "javascript" || lang == "typescript") && server && jsServerRecvRe.MatchString(b) {
					continue
				}
				if strings.HasPrefix(strings.TrimSpace(lx.lineText(line)), "@") && lang == "python" {
					continue
				}
				if p.detail == "client" && (lang == "php" || lang == "rust") && !looksURL(v) && !strings.HasPrefix(v, "{") {
					continue
				}
				if method == "" {
					method = methodNear(lx, off, end)
					if method == "" && p.detail == "fetch" {
						method = "GET"
					}
				}
				if p.detail == "RestTemplate" && strings.HasSuffix(b, "exchange(") || method == "" {
					if mm := methodWordRe.FindStringSubmatch(string(lx.code[off:end])); mm != nil {
						method = mm[1]
					}
				}
				addCall(fg, method, v, p.detail, line)
				return true
			case "topic_pub", "topic_sub":
				if t := normTopic(v); t != "" {
					fg.addIface(kind, t, "", line)
				}
				return true
			case "table":
				if t := normTable(v); t != "" {
					fg.addIface("table", t, p.detail, line)
				}
				return true
			case "config":
				if envKeyRe.MatchString(v) {
					fg.addIface("config", v, "", line)
				}
				return true
			}
		}
		return false
	}
	for _, off := range offs {
		b := before(off)
		v := lx.lits[off]
		if lang != "go" {
			if !run(routePats, off, b) {
				run(callPats, off, b)
			}
		}
		if !run(topicPats, off, b) && topicFieldRe.MatchString(b) {
			ctx := string(lx.code[max(0, off-300):min(len(lx.code), off+200)])
			pub, sub := topicPubCtx.MatchString(ctx), topicSubCtx.MatchString(ctx)
			if t := normTopic(v); t != "" && pub != sub {
				if strings.Contains(strings.ToLower(b), "queueurl") || strings.Contains(strings.ToLower(b), "queue_url") {
					t = normTopic(path.Base(v))
				}
				k := "topic_pub"
				if sub {
					k = "topic_sub"
				}
				fg.addIface(k, t, "", lx.lineAt(off))
			}
		}
		run(tablePats, off, b)
		run(configPats, off, b)
		if sqlishRe.MatchString(v) {
			sqlTables(fg, v, lx.lineAt(off))
		}
		if gqlTagRe.MatchString(b) || gqlOpLit.MatchString(v) && strings.Contains(v, "{") {
			graphqlOps(fg, v, lx.lineAt(off))
		}
	}
	for _, m := range envDotRe.FindAllStringSubmatchIndex(code, -1) {
		fg.addIface("config", code[m[2]:m[3]], "", lx.lineAt(m[2]))
	}
	if lang == "ruby" {
		for _, m := range railsModelRe.FindAllStringSubmatchIndex(code, -1) {
			if !strings.Contains(code, "self.table_name") {
				fg.addIface("table", railsTable(code[m[2]:m[3]]), "defines", lx.lineAt(m[2]))
			}
		}
		if strings.Contains(fg.Path, "routes") {
			for _, m := range railsRes.FindAllStringSubmatchIndex(code, -1) {
				res := code[m[6]:m[7]]
				base := rubyPrefixAt(code, lx, m[0]) + "/" + res
				line := lx.lineAt(m[0])
				addRoute(fg, "GET", base, "resources", line)
				if code[m[4]:m[5]] == "resources" {
					addRoute(fg, "POST", base, "resources", line)
					for _, mm := range []string{"GET", "PUT", "PATCH", "DELETE"} {
						addRoute(fg, mm, base+"/{}", "resources", line)
					}
				} else {
					for _, mm := range []string{"POST", "PUT", "PATCH", "DELETE"} {
						addRoute(fg, mm, base, "resource", line)
					}
				}
			}
		}
	}
	if (lang == "java" || lang == "kotlin") && !feign {
		// @PostMapping with no path (or an empty one): the class's prefix itself
		for _, m := range springBareRe.FindAllStringSubmatchIndex(code, -1) {
			if rest := strings.TrimLeft(code[m[1]:], " \t"); strings.HasPrefix(rest, "(") && !strings.HasPrefix(strings.TrimLeft(rest[1:], " \t"), ")") {
				continue // it has arguments: the literal pattern read it
			}
			if firstClass >= 0 && m[0] < firstClass {
				continue
			}
			addRoute(fg, code[m[2]:m[3]], cmp.Or(prefix, "/"), "spring", lx.lineAt(m[0]))
		}
	}
	if lang == "csharp" {
		for _, m := range csBareRe.FindAllStringSubmatchIndex(code, -1) { // [HttpPost]: the controller's route itself
			if firstClass < 0 || m[0] > firstClass {
				addRoute(fg, code[m[2]:m[3]], cmp.Or(prefix, "/"), "aspnet", lx.lineAt(m[0]))
			}
		}
	}
	if lang == "php" {
		for _, m := range phpResourceRe.FindAllStringIndex(code, -1) {
			if v, off, ok := lx.litAt(m[1]); ok {
				base, line := "/"+strings.Trim(v, "/"), lx.lineAt(off)
				for _, r := range [][2]string{{"GET", ""}, {"POST", ""}, {"GET", "/{}"}, {"PUT", "/{}"}, {"PATCH", "/{}"}, {"DELETE", "/{}"}} {
					addRoute(fg, r[0], base+r[1], "resource", line)
				}
			}
		}
	}
	// gRPC clients and servers outside Go (graph_go.go reads Go's)
	if grpcy && lang != "go" {
		for i, re := range grpcCallRes {
			if i == 1 && lang != "python" || i == 3 && lang != "rust" || i == 2 && (lang == "python" || lang == "rust") {
				continue
			}
			for _, m := range re.FindAllStringSubmatchIndex(code, -1) {
				if name := code[m[2]:m[3]]; name != "Http" && name != "Web" && name != "Redis" {
					fg.addIface("grpc_call", name, "client", lx.lineAt(m[2]))
				}
			}
		}
		for _, re := range grpcServiceRes {
			for _, m := range re.FindAllStringSubmatchIndex(code, -1) {
				fg.addIface("grpc_service", code[m[2]:m[3]], "implemented", lx.lineAt(m[2]))
			}
		}
	}
	nextRoutes(fg, code, lx)
}

var (
	envKeyRe       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]{1,80}$`)
	csBareRe       = regexp.MustCompile(`\[Http(Get|Post|Put|Delete|Patch)(?:\s*\(\s*\))?\s*[\],]`)
	springBareRe   = regexp.MustCompile(`@(Get|Post|Put|Delete|Patch)Mapping\b`)
	javaPrefixRe   = regexp.MustCompile(`@(?:RequestMapping|Path)\s*\(\s*(?:(?:value|path)\s*=\s*)?\{?\s*$`)
	csRouteRe      = regexp.MustCompile(`\[Route\s*\(\s*$`)
	pyPrefixRe     = regexp.MustCompile(`(?:APIRouter|Blueprint)\s*\([^()]*(?:prefix|url_prefix)\s*=\s*$`)
	csControllerRe = regexp.MustCompile(`class\s+(\w+?)Controller\b`)
	axumMethodRe   = regexp.MustCompile(`\b(get|post|put|delete|patch|head|options|any)\s*\(`)
	jaxMethodRe    = regexp.MustCompile(`@(GET|POST|PUT|DELETE|PATCH|HEAD)\b`)
	jsServerRecvRe = regexp.MustCompile(`\b(?:app|router|server|fastify|r)\.\w+\s*\(\s*$`)
	phpResourceRe  = regexp.MustCompile(`Route::(?:api)?[Rr]esource\s*\(`)
	pypiSepRe      = regexp.MustCompile(`[-_.]+`)
)

// normTopic is a topic, queue or channel name as matched: as written, trimmed; template parts are "{}". "" when it
// isn't one.
func normTopic(v string) string {
	v = strings.TrimSpace(tmplParamRe.ReplaceAllString(v, "{}"))
	if len(v) < 2 || len(v) > 200 || strings.ContainsAny(v, " \t\n\"'") || strings.Trim(v, "{}.-_:/*") == "" {
		return ""
	}
	return v
}

// railsTable is ActiveRecord's default table for a model class: User -> users, Category -> categories.
func railsTable(class string) string {
	var b strings.Builder
	for i, c := range class {
		if c >= 'A' && c <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			c += 'a' - 'A'
		}
		b.WriteRune(c)
	}
	s := b.String()
	switch {
	case strings.HasSuffix(s, "y") && !strings.HasSuffix(s, "ay") && !strings.HasSuffix(s, "ey") && !strings.HasSuffix(s, "oy"):
		return s[:len(s)-1] + "ies"
	case strings.HasSuffix(s, "s") || strings.HasSuffix(s, "x") || strings.HasSuffix(s, "ch") || strings.HasSuffix(s, "sh"):
		return s + "es"
	}
	return s + "s"
}

// rubyPrefixAt is the path a Rails route at off is nested under: the namespaces and scopes whose blocks hold it (by
// indentation).
func rubyPrefixAt(code string, lx *lexed, off int) string {
	line := lx.lineAt(off)
	ind := len(lx.lineText(line)) - len(strings.TrimLeft(lx.lineText(line), " \t"))
	var parts []string
	for _, m := range railsNS.FindAllStringSubmatchIndex(code[:off], -1) {
		nsInd := m[3] - m[2]
		if nsInd >= ind {
			continue
		}
		// still open: no `end` at its indentation between it and the route
		closed := false
		for l := lx.lineAt(m[0]) + 1; l < line; l++ {
			t := lx.lineText(l)
			if strings.TrimSpace(t) == "end" && len(t)-len(strings.TrimLeft(t, " \t")) == nsInd {
				closed = true
				break
			}
		}
		if closed {
			continue
		}
		name := ""
		if m[4] >= 0 {
			name = code[m[4]:m[5]]
		} else if m[6] >= 0 {
			name = code[m[6]:m[7]]
		}
		parts = append(parts, strings.Trim(name, "/"))
	}
	if len(parts) == 0 {
		return ""
	}
	return "/" + strings.Join(parts, "/")
}

// nextRoutes reads Next.js API routes from where the file is: pages/api/users/[id].ts serves /api/users/{} (any
// method), app/users/[id]/route.ts serves /users/{} for each method it exports (GET, POST...).
func nextRoutes(fg *FileGraph, code string, lx *lexed) {
	if fg.Lang != "javascript" && fg.Lang != "typescript" {
		return
	}
	p := strings.TrimSuffix(fg.Path, path.Ext(fg.Path))
	p = strings.TrimPrefix(p, "src/")
	clean := func(segs []string) string {
		var out []string
		for _, s := range segs {
			if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") || strings.HasPrefix(s, "@") {
				continue // a route group or a parallel route
			}
			out = append(out, s)
		}
		return "/" + strings.Join(out, "/")
	}
	switch {
	case strings.HasPrefix(p, "pages/api/"):
		segs := strings.Split(strings.TrimPrefix(p, "pages/"), "/")
		if segs[len(segs)-1] == "index" {
			segs = segs[:len(segs)-1]
		}
		addRoute(fg, "ANY", clean(segs), "next.js", 1)
	case (strings.HasPrefix(p, "app/") || strings.Contains(p, "/app/")) && path.Base(p) == "route":
		rel := p[strings.Index(p, "app/")+4:]
		segs := strings.Split(path.Dir(rel), "/")
		if path.Dir(rel) == "." {
			segs = nil
		}
		for _, m := range nextRouteRe.FindAllStringSubmatchIndex(code, -1) {
			addRoute(fg, code[m[2]:m[3]], clean(segs), "next.js", lx.lineAt(m[2]))
		}
	}
}

// ----- manifests: published and imported packages -----

var (
	goModRe       = regexp.MustCompile(`(?m)^module\s+(\S+)`)
	goRequireRe   = regexp.MustCompile(`(?m)^\s*(?:require\s+)?([\w.-]+\.[\w.-]+/\S+)\s+v\S+`)
	tomlSectionRe = regexp.MustCompile(`(?m)^\s*\[([^\]]+)\]\s*$`)
	tomlNameRe    = regexp.MustCompile(`(?m)^\s*name\s*=\s*["']([^"']+)["']`)
	tomlKeyRe     = regexp.MustCompile(`(?m)^\s*([A-Za-z0-9_.-]+)\s*=`)
	tomlDepListRe = regexp.MustCompile(`["']([A-Za-z0-9][A-Za-z0-9_.-]*)\s*(?:\[[^\]]*\])?\s*(?:[<>=!~;@ ]|["'])`)
	reqLineRe     = regexp.MustCompile(`(?m)^\s*([A-Za-z0-9][A-Za-z0-9_.-]*)`)
	pomDepRe      = regexp.MustCompile(`(?s)<dependency>\s*(.*?)</dependency>`)
	pomGroupRe    = regexp.MustCompile(`<groupId>\s*([^<\s]+)\s*</groupId>`)
	pomArtRe      = regexp.MustCompile(`<artifactId>\s*([^<\s]+)\s*</artifactId>`)
	gradleDepRe   = regexp.MustCompile(`(?m)\b(?:implementation|api|compileOnly|runtimeOnly|testImplementation|compile)\s*\(?\s*["']([\w.-]+):([\w.-]+)(?::[^"']*)?["']`)
	gemNameRe     = regexp.MustCompile(`\.name\s*=\s*["']([\w.-]+)["']`)
	gemDepRe      = regexp.MustCompile(`(?m)^\s*(?:gem|\w+\.add_(?:runtime_|development_)?dependency)\s*\(?\s*["']([\w.-]+)["']`)
	csprojIDRe    = regexp.MustCompile(`<(?:PackageId|AssemblyName)>\s*([\w.-]+)\s*</`)
	csprojRefRe   = regexp.MustCompile(`<PackageReference\s+Include\s*=\s*"([\w.-]+)"`)
)

// pkgKey spells a package the way every manifest and import is matched: "npm:@prism/ui", "pypi:prism-client".
func pkgKey(eco, name string) string {
	name = strings.TrimSpace(name)
	switch eco {
	case "pypi":
		name = strings.ToLower(pypiSepRe.ReplaceAllString(name, "-"))
	case "cargo":
		name = strings.ToLower(strings.ReplaceAll(name, "_", "-"))
	case "npm", "gem", "nuget", "composer":
		name = strings.ToLower(name)
	}
	if name == "" {
		return ""
	}
	return eco + ":" + name
}

func lineOf(text string, needle string) int {
	if i := strings.Index(text, needle); i >= 0 {
		return strings.Count(text[:i], "\n") + 1
	}
	return 1
}

// extractManifest reads a package manifest: the package it publishes and the ones it depends on.
func extractManifest(fg *FileGraph, src []byte) {
	text := string(src)
	base := path.Base(fg.Path)
	pub := func(k, needle string) {
		if k != "" {
			fg.addIface("package_pub", k, base, lineOf(text, needle))
		}
	}
	dep := func(k, needle string) {
		if k != "" {
			fg.addIface("package_import", k, base, lineOf(text, needle))
		}
	}
	switch {
	case base == "go.mod":
		if m := goModRe.FindStringSubmatch(text); m != nil {
			pub(pkgKey("go", m[1]), m[0])
		}
		for _, m := range goRequireRe.FindAllStringSubmatch(text, -1) {
			dep(pkgKey("go", m[1]), m[1])
		}
	case base == "package.json" || base == "composer.json":
		var pj struct {
			Name    string            `json:"name"`
			Deps    map[string]string `json:"dependencies"`
			Dev     map[string]string `json:"devDependencies"`
			Peer    map[string]string `json:"peerDependencies"`
			Require map[string]string `json:"require"`
			ReqDev  map[string]string `json:"require-dev"`
		}
		if json.Unmarshal(src, &pj) != nil {
			return
		}
		eco := "npm"
		if base == "composer.json" {
			eco = "composer"
		}
		pub(pkgKey(eco, pj.Name), `"name"`)
		var names []string
		for _, m := range []map[string]string{pj.Deps, pj.Dev, pj.Peer, pj.Require, pj.ReqDev} {
			for k := range m {
				if eco == "composer" && (k == "php" || strings.HasPrefix(k, "ext-")) {
					continue
				}
				names = append(names, k)
			}
		}
		slices.Sort(names)
		for _, k := range slices.Compact(names) {
			dep(pkgKey(eco, k), `"`+k+`"`)
		}
	case base == "pyproject.toml" || base == "Cargo.toml":
		eco := "pypi"
		if base == "Cargo.toml" {
			eco = "cargo"
		}
		secs := tomlSectionRe.FindAllStringSubmatchIndex(text, -1)
		for i, s := range secs {
			name := text[s[2]:s[3]]
			end := len(text)
			if i+1 < len(secs) {
				end = secs[i+1][0]
			}
			body := text[s[1]:end]
			switch {
			case name == "project" || name == "tool.poetry" || name == "package":
				if m := tomlNameRe.FindStringSubmatch(body); m != nil {
					pub(pkgKey(eco, m[1]), m[0])
				}
				if name == "project" {
					if i := strings.Index(body, "dependencies"); i >= 0 {
						if j := strings.Index(body[i:], "]"); j >= 0 {
							for _, m := range tomlDepListRe.FindAllStringSubmatch(body[i:i+j], -1) {
								dep(pkgKey(eco, m[1]), m[1])
							}
						}
					}
				}
			case strings.HasSuffix(name, "dependencies") && !strings.Contains(name, "dev"):
				for _, m := range tomlKeyRe.FindAllStringSubmatch(body, -1) {
					if m[1] != "python" {
						dep(pkgKey(eco, m[1]), m[0])
					}
				}
			}
		}
	case strings.HasPrefix(base, "requirements"):
		for _, m := range reqLineRe.FindAllStringSubmatch(text, -1) {
			dep(pkgKey("pypi", m[1]), m[0])
		}
	case base == "pom.xml":
		deps := pomDepRe.FindAllStringSubmatchIndex(text, -1)
		head := text
		if i := strings.Index(text, "<dependencies>"); i >= 0 {
			head = text[:i]
		}
		if i := strings.Index(head, "</parent>"); i >= 0 {
			head = head[i:]
		}
		g, a := pomGroupRe.FindStringSubmatch(head), pomArtRe.FindStringSubmatch(head)
		if a != nil {
			group := ""
			if g != nil {
				group = g[1]
			} else if pg := pomGroupRe.FindStringSubmatch(text); pg != nil {
				group = pg[1]
			}
			pub(pkgKey("maven", group+":"+a[1]), a[0])
		}
		for _, d := range deps {
			body := text[d[2]:d[3]]
			if g, a := pomGroupRe.FindStringSubmatch(body), pomArtRe.FindStringSubmatch(body); g != nil && a != nil {
				dep(pkgKey("maven", g[1]+":"+a[1]), a[0])
			}
		}
	case base == "build.gradle" || base == "build.gradle.kts":
		for _, m := range gradleDepRe.FindAllStringSubmatch(text, -1) {
			dep(pkgKey("maven", m[1]+":"+m[2]), m[0])
		}
	case strings.HasSuffix(base, ".gemspec") || base == "Gemfile":
		if m := gemNameRe.FindStringSubmatch(text); m != nil && base != "Gemfile" {
			pub(pkgKey("gem", m[1]), m[0])
		}
		for _, m := range gemDepRe.FindAllStringSubmatch(text, -1) {
			dep(pkgKey("gem", m[1]), m[0])
		}
	case strings.HasSuffix(base, ".csproj"):
		if m := csprojIDRe.FindStringSubmatch(text); m != nil {
			pub(pkgKey("nuget", m[1]), m[0])
		} else {
			pub(pkgKey("nuget", strings.TrimSuffix(base, ".csproj")), "<Project")
		}
		for _, m := range csprojRefRe.FindAllStringSubmatch(text, -1) {
			dep(pkgKey("nuget", m[1]), m[0])
		}
	}
}
