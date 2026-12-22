package main

// How repositories are connected: a graph of the listed repositories whose edges carry evidence. An edge goes from
// the repository that depends to the one it depends on, and has a kind:
//   - admin: an admin linked them (Settings → Repositories, the Map, the map chat), with a note on what must stay in
//     sync;
//   - learned: verified findings of reviews crossed from one into the other on two pull requests merged into the
//     main branch (linklearn.go);
//   - interface: their code meets (matchEdgesFor, after every code graph build): an HTTP call in one and the route
//     it reaches in the other, a gRPC client and the service, a GraphQL operation and the schema field, a topic's
//     subscriber and its publisher, or a table one queries and the other defines (weak: two services can share a
//     table name and not a database);
//   - package: one imports a package the other publishes;
//   - suggested: the model-written index (index.go) says one calls the other.
//
// status is active (reviews read across it), suggested (an admin accepts or dismisses it) or dismissed (matching
// never brings it back). Admin and learned edges are active; interface and package edges come in suggested unless
// an admin turned on "Accept interface links automatically" for either repository (weak ones always wait). A
// review reads across every active edge both ways, strongest first (relatedOf). RepoCfg.Links, which held links before, is converted once at start (convertStoredLinks).

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RepoEdge is one row of repo_edges.
type RepoEdge struct {
	ID            int64          `json:"id"`
	From          string         `json:"from"`
	To            string         `json:"to"`
	Kind          string         `json:"kind"`   // admin | learned | interface | package | suggested
	Status        string         `json:"status"` // active | suggested | dismissed
	Note          string         `json:"note,omitempty"`
	Evidence      []EdgeEvidence `json:"evidence,omitempty"`
	EvidenceCount int            `json:"evidence_count"`
	Strength      int            `json:"strength"`
	Weak          bool           `json:"weak,omitempty"` // only weak evidence (shared table names)
	CreatedBy     string         `json:"created_by,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	// Contract: what passes between the two sides, for reviews to read with the link (storage.go, edge_rules beside it)
	Contract string `json:"contract,omitempty"`
	// dreaming's flag (the "links" switch, dream_links.go): since when prism no longer finds this link in code, and why
	StaleSince  *time.Time `json:"stale_since,omitempty"`
	StaleReason string     `json:"stale_reason,omitempty"`
}

// EdgeEvidence is one place the two repositories meet: "web: src/api/signup.ts:18 fetch POST /v1/signup → auth:
// routes/signup.go:42".
type EdgeEvidence struct {
	Kind       string `json:"kind"` // http | grpc | graphql | topic | table | package | index
	Key        string `json:"key"`
	From       string `json:"from,omitempty"` // path:line in the from repository
	FromSymbol string `json:"from_symbol,omitempty"`
	To         string `json:"to,omitempty"` // path:line in the to repository
	ToSymbol   string `json:"to_symbol,omitempty"`
	ToKey      string `json:"to_key,omitempty"` // the route's own spelling, when it differs from the call's
	Detail     string `json:"detail,omitempty"`
	Weak       bool   `json:"weak,omitempty"`
	strength   int
}

// RepoLink is a link as Settings → Repositories edits it: an admin or learned edge from the repository.
type RepoLink struct {
	Repo    string `json:"repo"`
	Note    string `json:"note,omitempty"`
	Learned bool   `json:"learned,omitempty"` // added by "keep learning", not by an admin
	// read-only: dreaming flagged it (dream_links.go); Settings shows "stale since"
	StaleSince  *time.Time `json:"stale_since,omitempty"`
	StaleReason string     `json:"stale_reason,omitempty"`
}

const (
	maxStoredLinks = 32 // admin and learned links one repository may hold
	maxEvidence    = 40 // evidence kept per edge (evidence_count has all of it)
)

const edgeCols = `id, from_repo, to_repo, kind, status, note, evidence, evidence_count, strength, created_by, created_at, updated_at, contract, stale_since, stale_reason`

func scanEdge(r pgx.Row) (RepoEdge, error) {
	var e RepoEdge
	var ev []byte
	err := r.Scan(&e.ID, &e.From, &e.To, &e.Kind, &e.Status, &e.Note, &ev, &e.EvidenceCount, &e.Strength, &e.CreatedBy, &e.CreatedAt, &e.UpdatedAt, &e.Contract, &e.StaleSince, &e.StaleReason)
	if err == nil {
		json.Unmarshal(ev, &e.Evidence)
		e.Weak = len(e.Evidence) > 0 && !slices.ContainsFunc(e.Evidence, func(x EdgeEvidence) bool { return !x.Weak })
	}
	return e, err
}

func queryEdges(where string, args ...any) []RepoEdge {
	out := []RepoEdge{}
	if err := dbRows(`SELECT `+edgeCols+` FROM repo_edges `+where, args, func(r pgx.Rows) error {
		e, err := scanEdge(r)
		if err == nil {
			out = append(out, e)
		}
		return err
	}); err != nil {
		log.Printf("repository edges: %v", err)
	}
	return out
}

func edgeByID(id int64) (RepoEdge, bool) {
	es := queryEdges(`WHERE id = $1`, id)
	if len(es) == 0 {
		return RepoEdge{}, false
	}
	return es[0], true
}

// ----- links: admin and learned edges -----

// linksOf is what Settings shows as the repository's links: its own admin and learned edges.
func linksOf(repo string) []RepoLink {
	out := []RepoLink{}
	for _, e := range queryEdges(`WHERE lower(from_repo) = $1 AND kind IN ('admin', 'learned') AND status = 'active' ORDER BY id`, strings.ToLower(repo)) {
		out = append(out, RepoLink{Repo: e.To, Note: e.Note, Learned: e.Kind == "learned", StaleSince: e.StaleSince, StaleReason: e.StaleReason})
	}
	return out
}

// linkOn finds the admin or learned edge between a and b, either way.
func linkOn(a, b string) (RepoEdge, bool) {
	es := queryEdges(`WHERE kind IN ('admin', 'learned') AND status = 'active' AND
		((lower(from_repo) = $1 AND lower(to_repo) = $2) OR (lower(from_repo) = $2 AND lower(to_repo) = $1)) ORDER BY lower(from_repo) <> $1, id`,
		strings.ToLower(a), strings.ToLower(b))
	if len(es) == 0 {
		return RepoEdge{}, false
	}
	return es[0], true
}

// pairLinked: an admin or learned edge joins a and b, either way.
func pairLinked(a, b string) bool { _, ok := linkOn(a, b); return ok }

// cleanLinks checks the links one repository (full) would hold: at most maxStoredLinks, each a repository GitHub
// knows (named as GitHub spells it), never full itself, no repository twice, notes trimmed to 500 runes. PUT
// /api/repos/{owner}/{name} and the map chat (mapchat.go) both save links through it.
func cleanLinks(full string, in []RepoLink) ([]RepoLink, error) {
	if len(in) > maxStoredLinks {
		return nil, codeErr{400, fmt.Sprintf("at most %d related repositories", maxStoredLinks)}
	}
	links := []RepoLink{}
	for _, l := range in {
		o, n, ok := parseRepoRef(l.Repo)
		if !ok {
			return nil, codeErr{400, fmt.Sprintf("%q is not a repository (owner/name)", l.Repo)}
		}
		if strings.EqualFold(o+"/"+n, full) {
			return nil, codeErr{400, "a repository can't be related to itself"}
		}
		canon, err := ghRepoName(o, n)
		if err != nil {
			return nil, codeErr{400, fmt.Sprintf("GitHub can't find %s/%s with prism's GitHub identity: %v", o, n, err)}
		}
		if strings.EqualFold(canon, full) {
			return nil, codeErr{400, "a repository can't be related to itself"}
		}
		if !slices.ContainsFunc(links, func(x RepoLink) bool { return strings.EqualFold(x.Repo, canon) }) {
			links = append(links, RepoLink{Repo: canon, Note: clipRunes(strings.TrimSpace(l.Note), 500), Learned: l.Learned})
		}
	}
	return links, nil
}

// setLinks makes the repository's admin and learned edges exactly links (already cleaned): new ones are added (a
// link marked learned stays learned only if it was), changed notes saved, missing ones removed.
func setLinks(full string, links []RepoLink, by string) error {
	ctx, cancel := dbCtx()
	defer cancel()
	tx, err := pool().Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	cur := map[string]RepoEdge{}
	rows, err := tx.Query(ctx, `SELECT `+edgeCols+` FROM repo_edges WHERE lower(from_repo) = $1 AND kind IN ('admin', 'learned') FOR UPDATE`, strings.ToLower(full))
	if err != nil {
		return err
	}
	for rows.Next() {
		if e, err := scanEdge(rows); err == nil {
			cur[strings.ToLower(e.To)] = e
		}
	}
	rows.Close()
	// every change of an existing link is backed up first (edge_versions), so Undo on the map or in Settings can put
	// it back, and audited with what it was
	backup := func(e RepoEdge, note string) error {
		_, err := tx.Exec(ctx, `INSERT INTO edge_versions (edge_id, body, note, actor) VALUES ($1, (SELECT to_jsonb(e) FROM repo_edges e WHERE e.id = $1), $2, $3)`, e.ID, note, by)
		return err
	}
	var changed []RepoEdge
	keep := map[int64]bool{}
	for _, l := range links {
		e, had := cur[strings.ToLower(l.Repo)]
		switch {
		case had:
			keep[e.ID] = true
			kind := e.Kind
			if !l.Learned {
				kind = "admin" // an admin saved it as theirs
			}
			if e.Note != l.Note || kind != e.Kind {
				if err := backup(e, "Changed in Settings by "+by); err != nil {
					return err
				}
				changed = append(changed, e)
				if _, err := tx.Exec(ctx, `UPDATE repo_edges SET note = $2, kind = $3, status = 'active', updated_at = now() WHERE id = $1`, e.ID, l.Note, kind); err != nil {
					return err
				}
			}
		default:
			if _, err := tx.Exec(ctx, `INSERT INTO repo_edges (from_repo, to_repo, kind, status, note, created_by) VALUES ($1, $2, 'admin', 'active', $3, $4)
				ON CONFLICT (lower(from_repo), lower(to_repo), kind) DO UPDATE SET note = EXCLUDED.note, status = 'active', updated_at = now()`,
				full, l.Repo, l.Note, by); err != nil {
				return err
			}
		}
	}
	var removed []RepoEdge
	for _, e := range cur {
		if !keep[e.ID] {
			if err := backup(e, "Removed by "+by); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM repo_edges WHERE id = $1`, e.ID); err != nil {
				return err
			}
			removed = append(removed, e)
		}
	}
	dbQueries.Add(1)
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, e := range removed {
		audit(by, "edge.remove", strconv.FormatInt(e.ID, 10), map[string]any{"from": e.From, "to": e.To, "kind": e.Kind, "note": e.Note})
	}
	for _, e := range changed {
		audit(by, "edge.change", strconv.FormatInt(e.ID, 10), map[string]any{"from": e.From, "to": e.To, "kind": e.Kind, "note_before": e.Note})
	}
	return nil
}

// addLearnedEdge links two repositories from what reviews kept finding (linklearn.go).
func addLearnedEdge(from, to, note string) error {
	return dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, note, created_by) VALUES ($1, $2, 'learned', 'active', $3, 'prism')
		ON CONFLICT (lower(from_repo), lower(to_repo), kind) DO UPDATE SET status = 'active', note = EXCLUDED.note, updated_at = now()`, from, to, note)
}

// ----- reading across edges -----

var edgeKindRank = map[string]int{"admin": 0, "learned": 1, "interface": 2, "package": 3, "suggested": 4}

// relatedOf lists the listed repositories linked to owner/name by active edges, in either direction, all of them
// (no count cap: what is read is bounded by the checkout's disk and size limits), strongest first: admin links first, then learned, then interface and package edges by strength, then the newest. A
// repository whose every edge dreaming flagged stale (dream_links.go) comes last and says since when. A learned,
// interface or package edge to a repository no longer listed is skipped (those join listed repositories only, and
// dreaming flags them); an admin's link may name any repository GitHub knows.
func relatedOf(owner, name string) []Related {
	full := owner + "/" + name
	type acc struct {
		r        Related
		rank     int
		strength int
		at       time.Time
		fresh    bool // an edge to it is not flagged stale
	}
	listed := map[string]bool{}
	for _, c := range getSettings().Repos {
		listed[strings.ToLower(c.Repo)] = true
	}
	by := map[string]*acc{}
	for _, e := range queryEdges(`WHERE status = 'active' AND (lower(from_repo) = $1 OR lower(to_repo) = $1)`, strings.ToLower(full)) {
		other := e.To
		if strings.EqualFold(e.To, full) {
			other = e.From
		}
		if strings.EqualFold(other, full) || e.Kind != "admin" && !listed[strings.ToLower(other)] {
			continue
		}
		k := strings.ToLower(other)
		a := by[k]
		if a == nil {
			a = &acc{r: Related{Repo: other}, rank: 99}
			by[k] = a
		}
		a.rank = min(a.rank, edgeKindRank[e.Kind])
		if e.StaleSince == nil {
			a.fresh = true
		} else if a.r.StaleSince == nil || e.StaleSince.Before(*a.r.StaleSince) {
			a.r.StaleSince = e.StaleSince
		}
		a.strength = max(a.strength, e.Strength)
		if e.UpdatedAt.After(a.at) {
			a.at = e.UpdatedAt
		}
		if n := strings.TrimSpace(e.Note); n != "" && !strings.Contains(a.r.Note, n) {
			a.r.Note = strings.TrimPrefix(a.r.Note+"; "+n, "; ")
		}
		if c := strings.TrimSpace(e.Contract); c != "" && !strings.Contains(a.r.Contract, c) {
			a.r.Contract = strings.TrimPrefix(a.r.Contract+"; "+c, "; ")
		}
	}
	all := make([]*acc, 0, len(by))
	for _, a := range by {
		all = append(all, a)
	}
	slices.SortFunc(all, func(a, b *acc) int {
		switch {
		case a.fresh != b.fresh:
			if a.fresh {
				return -1
			}
			return 1
		case a.rank != b.rank:
			return a.rank - b.rank
		case a.strength != b.strength:
			return b.strength - a.strength
		case !a.at.Equal(b.at):
			return b.at.Compare(a.at)
		}
		return strings.Compare(strings.ToLower(a.r.Repo), strings.ToLower(b.r.Repo))
	})
	out := []Related{}
	for _, a := range all {
		r := a.r
		if a.fresh {
			r.StaleSince = nil
		}
		if o, n, ok := strings.Cut(r.Repo, "/"); ok {
			if c, ok := repoConfig(o, n); ok {
				r.Repo, r.Role = c.Repo, c.Role
			}
		}
		out = append(out, r)
	}
	return withEdgeRules(full, out)
}

// ----- deciding on an edge -----

// acceptEdge makes a suggested edge active. A suggestion from the index becomes an admin link.
func acceptEdge(id int64, by string) (RepoEdge, error) {
	e, ok := edgeByID(id)
	if !ok {
		return e, codeErr{404, "no such edge"}
	}
	if e.Status == "active" {
		return e, codeErr{409, "this edge is already active"}
	}
	if e.Kind == "suggested" {
		if err := dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, note, evidence, evidence_count, created_by)
			VALUES ($1, $2, 'admin', 'active', $3, $4, $5, $6) ON CONFLICT (lower(from_repo), lower(to_repo), kind) DO UPDATE SET status = 'active', updated_at = now()`,
			e.From, e.To, e.Note, evidenceJSON(e.Evidence), e.EvidenceCount, by); err != nil {
			return e, err
		}
		if err := dbExec(`DELETE FROM repo_edges WHERE id = $1`, id); err != nil {
			return e, err
		}
		l, _ := linkOn(e.From, e.To)
		return l, nil
	}
	if err := dbExec(`UPDATE repo_edges SET status = 'active', created_by = CASE WHEN created_by IN ('', 'prism') THEN $2 ELSE created_by END, updated_at = now() WHERE id = $1`, id, by); err != nil {
		return e, err
	}
	e, _ = edgeByID(id)
	return e, nil
}

// dismissEdge says no to an interface, package or suggested edge: it stays, dismissed, so matching doesn't bring it
// back. Admin and learned links are removed instead (Settings, the map).
func dismissEdge(id int64) (RepoEdge, error) {
	e, ok := edgeByID(id)
	if !ok {
		return e, codeErr{404, "no such edge"}
	}
	if e.Kind == "admin" || e.Kind == "learned" {
		return e, codeErr{400, "remove a link instead: it was added by an admin or learned from reviews"}
	}
	if err := dbExec(`UPDATE repo_edges SET status = 'dismissed', updated_at = now() WHERE id = $1`, id); err != nil {
		return e, err
	}
	e.Status = "dismissed"
	return e, nil
}

func evidenceJSON(ev []EdgeEvidence) string {
	if ev == nil {
		ev = []EdgeEvidence{}
	}
	b, _ := json.Marshal(ev)
	return string(b)
}

// ----- matching interfaces -----

type ifaceRow struct {
	repo, kind, key, path, symbol, detail string
	line                                  int
}

func (r ifaceRow) at() string { return fmt.Sprintf("%s:%d", r.path, r.line) }

func symShort(id string) string {
	if _, s, ok := strings.Cut(id, "#"); ok {
		return s
	}
	return id
}

var matchKinds = []string{"http_route", "http_call", "grpc_service", "grpc_call", "graphql", "graphql_op", "topic_pub", "topic_sub", "table", "package_pub", "package_import"}

// loadIfaces reads the interfaces of the repositories (lower-case keys), at most 50,000 a repository.
func loadIfaces(repos []string, kinds []string) map[string][]ifaceRow {
	out := map[string][]ifaceRow{}
	dbRows(`SELECT repo, kind, key, path, line, symbol, detail FROM (
			SELECT *, row_number() OVER (PARTITION BY repo ORDER BY kind, key, path, line) AS n FROM code_ifaces WHERE repo = ANY($1) AND kind = ANY($2)
		) x WHERE n <= 50000`, []any{repos, kinds}, func(r pgx.Rows) error {
		var x ifaceRow
		if err := r.Scan(&x.repo, &x.kind, &x.key, &x.path, &x.line, &x.symbol, &x.detail); err != nil {
			return err
		}
		out[x.repo] = append(out[x.repo], x)
		return nil
	})
	return out
}

func lastSeg(k string) string {
	_, segs := splitHTTPKey(k)
	if len(segs) == 0 {
		return ""
	}
	return segs[len(segs)-1]
}

// grpcShort is a gRPC key's service name: "prism.auth.Auth/Login" -> "Auth".
func grpcShort(k string) string {
	k, _, _ = strings.Cut(k, "/")
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		k = k[i+1:]
	}
	return strings.ToLower(k)
}

func topicMatch(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.Contains(a, "{}") && !strings.Contains(b, "{}") {
		return false
	}
	sa, sb := strings.FieldsFunc(a, func(r rune) bool { return r == '.' || r == ':' || r == '/' }), strings.FieldsFunc(b, func(r rune) bool { return r == '.' || r == ':' || r == '/' })
	if len(sa) != len(sb) {
		return false
	}
	lit := false
	for i := range sa {
		if sa[i] != sb[i] && sa[i] != "{}" && sb[i] != "{}" {
			return false
		}
		lit = lit || sa[i] == sb[i] && sa[i] != "{}"
	}
	return lit
}

func pkgMatch(imp, pub string) bool {
	return imp == pub || strings.HasPrefix(pub, "go:") && strings.HasPrefix(imp, pub+"/")
}

// matchInterfaces finds where a (the consumer) meets b (the provider): each match is evidence of an a -> b edge,
// keyed "interface" or "package".
func matchInterfaces(a, b []ifaceRow) map[string][]EdgeEvidence {
	out := map[string][]EdgeEvidence{}
	routesByLast := map[string][]ifaceRow{}
	var bServices, bSchema, bPub, bPkgs, bTablesDef []ifaceRow
	aDefines := map[string]bool{}
	for _, x := range a {
		if x.kind == "table" && x.detail == "defines" {
			aDefines[x.key] = true
		}
	}
	for _, x := range b {
		switch x.kind {
		case "http_route":
			routesByLast[lastSeg(x.key)] = append(routesByLast[lastSeg(x.key)], x)
		case "grpc_service":
			bServices = append(bServices, x)
		case "graphql":
			bSchema = append(bSchema, x)
		case "topic_pub":
			bPub = append(bPub, x)
		case "package_pub":
			bPkgs = append(bPkgs, x)
		case "table":
			if x.detail == "defines" {
				bTablesDef = append(bTablesDef, x)
			}
		}
	}
	seen := map[string]bool{}
	add := func(kind string, ev EdgeEvidence) {
		k := ev.Kind + "|" + ev.Key + "|" + ev.ToKey
		if seen[k] {
			return
		}
		seen[k] = true
		out[kind] = append(out[kind], ev)
	}
	ev := func(kind string, from, to ifaceRow, strength int, detail string, weak bool) EdgeEvidence {
		e := EdgeEvidence{Kind: kind, Key: from.key, From: from.at(), FromSymbol: symShort(from.symbol), To: to.at(), ToSymbol: symShort(to.symbol), Detail: detail, Weak: weak, strength: strength}
		if to.key != from.key {
			e.ToKey = to.key
		}
		return e
	}
	for _, x := range a {
		switch x.kind {
		case "http_call":
			last := lastSeg(x.key)
			cands := routesByLast[last]
			if last == "{}" {
				for _, rs := range routesByLast {
					cands = append(cands, rs...)
				}
			} else {
				cands = append(slices.Clone(cands), routesByLast["{}"]...)
			}
			best, bestS := ifaceRow{}, 0
			for _, r := range cands {
				if s := httpMatch(x.key, r.key); s > bestS {
					best, bestS = r, s
				}
			}
			if bestS > 0 {
				d := strings.TrimSpace(x.detail)
				if bestS == 2 {
					d = strings.TrimSpace(d + " (path ends with the route)")
				}
				add("interface", ev("http", x, best, bestS, d, false))
			}
		case "grpc_call":
			for _, s := range bServices {
				if grpcShort(s.key) == grpcShort(x.key) {
					add("interface", ev("grpc", x, s, 3, "", false))
					break
				}
			}
		case "graphql_op":
			for _, s := range bSchema {
				if strings.EqualFold(s.key, x.key) {
					add("interface", ev("graphql", x, s, 3, x.detail, false))
					break
				}
			}
		case "topic_sub":
			for _, s := range bPub {
				if topicMatch(x.key, s.key) {
					add("interface", ev("topic", x, s, 3, "subscribes", false))
					break
				}
			}
		case "package_import":
			for _, s := range bPkgs {
				if pkgMatch(x.key, s.key) {
					add("package", ev("package", x, s, 3, "", false))
					break
				}
			}
		case "table":
			if x.detail != "uses" || aDefines[x.key] {
				continue
			}
			for _, s := range bTablesDef {
				if s.key == x.key {
					add("interface", ev("table", x, s, 1, "queries a table defined there", true))
					break
				}
			}
		}
	}
	return out
}

// sharedTables: tables both a and b define (two copies of one schema, or one database): weak evidence, kept only
// when they share at least two.
func sharedTables(a, b []ifaceRow) []EdgeEvidence {
	def := map[string]ifaceRow{}
	for _, x := range b {
		if x.kind == "table" && x.detail == "defines" {
			if _, ok := def[x.key]; !ok {
				def[x.key] = x
			}
		}
	}
	var out []EdgeEvidence
	seen := map[string]bool{}
	for _, x := range a {
		if y, ok := def[x.key]; ok && x.kind == "table" && x.detail == "defines" && !seen[x.key] {
			seen[x.key] = true
			out = append(out, EdgeEvidence{Kind: "table", Key: x.key, From: x.at(), To: y.at(), Detail: "both define it", Weak: true, strength: 1})
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// edgeNote writes what an interface or package edge's evidence says, in a line.
func edgeNote(ev []EdgeEvidence) string {
	groups := map[string][]string{}
	for _, e := range ev {
		if !slices.Contains(groups[e.Kind], e.Key) {
			groups[e.Kind] = append(groups[e.Kind], e.Key)
		}
	}
	verb := map[string]string{"http": "calls", "grpc": "uses gRPC", "graphql": "queries", "topic": "subscribes to", "package": "imports", "table": "shares tables"}
	var parts []string
	for _, k := range []string{"http", "grpc", "graphql", "topic", "package", "table"} {
		ks := groups[k]
		if len(ks) == 0 {
			continue
		}
		s := verb[k] + " " + strings.Join(ks[:min(3, len(ks))], ", ")
		if len(ks) > 3 {
			s += fmt.Sprintf(" (+%d more)", len(ks)-3)
		}
		if k == "table" {
			s += " (weak)"
		}
		parts = append(parts, s)
	}
	return clipRunes(strings.Join(parts, "; "), 500)
}

// autoEdges: an admin let interface edges of this repository go active without asking.
func autoEdges(repo string) bool {
	if o, n, ok := strings.Cut(repo, "/"); ok {
		c, listed := repoConfig(o, n)
		return listed && c.AutoEdges
	}
	return false
}

// matchEdgesFor matches the repository's interfaces with every other listed repository's, both ways, and brings
// its interface and package edges up to date: new matches are added (suggested, or active when either side auto-
// accepts and the evidence isn't only weak), evidence refreshed, suggestions that no longer match removed.
// Accepted and dismissed edges keep their status.
func matchEdgesFor(full string) error { _, err := matchEdges(full, true); return err }

// matchEdges is matchEdgesFor that also returns what matches now, by lower-case (from, to, kind); save false only
// says so (dreaming's links check in a dry run, dream_links.go). nil when the repository isn't listed.
func matchEdges(full string, save bool) (map[[3]string][]EdgeEvidence, error) {
	var names []string
	spell := map[string]string{}
	listed := false
	for _, c := range getSettings().Repos {
		k := strings.ToLower(c.Repo)
		names = append(names, k)
		spell[k] = c.Repo
		listed = listed || strings.EqualFold(c.Repo, full)
	}
	if !listed {
		return nil, nil
	}
	self := strings.ToLower(full)
	rows := loadIfaces(names, matchKinds)
	want := map[[3]string][]EdgeEvidence{} // from, to, kind
	for _, other := range names {
		if other == self {
			continue
		}
		for _, pair := range [][2]string{{self, other}, {other, self}} {
			for kind, ev := range matchInterfaces(rows[pair[0]], rows[pair[1]]) {
				k := [3]string{pair[0], pair[1], kind}
				want[k] = append(want[k], ev...)
			}
		}
		if ev := sharedTables(rows[self], rows[other]); len(ev) > 0 {
			a, b := self, other
			if b < a {
				a, b = b, a
				for i := range ev {
					ev[i].From, ev[i].To = ev[i].To, ev[i].From
				}
			}
			k := [3]string{a, b, "interface"}
			want[k] = append(want[k], ev...)
		}
	}
	if !save {
		return want, nil
	}
	existing := queryEdges(`WHERE kind IN ('interface', 'package') AND (lower(from_repo) = $1 OR lower(to_repo) = $1)`, self)
	for _, e := range existing {
		k := [3]string{strings.ToLower(e.From), strings.ToLower(e.To), e.Kind}
		if _, ok := want[k]; !ok && e.Status == "suggested" {
			if err := dbExec(`DELETE FROM repo_edges WHERE id = $1`, e.ID); err != nil {
				return nil, err
			}
		}
	}
	for k, ev := range want {
		slices.SortStableFunc(ev, func(a, b EdgeEvidence) int {
			if a.strength != b.strength {
				return b.strength - a.strength
			}
			return strings.Compare(a.Key, b.Key)
		})
		strength, weak := 0, true
		for _, e := range ev {
			strength += e.strength
			weak = weak && e.Weak
		}
		status := "suggested"
		if !weak && (autoEdges(spell[k[0]]) || autoEdges(spell[k[1]])) {
			status = "active"
		}
		kept := ev[:min(len(ev), maxEvidence)]
		if err := dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, note, evidence, evidence_count, strength, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'prism')
			ON CONFLICT (lower(from_repo), lower(to_repo), kind) DO UPDATE SET note = EXCLUDED.note, evidence = EXCLUDED.evidence,
				evidence_count = EXCLUDED.evidence_count, strength = EXCLUDED.strength, updated_at = now(),
				status = CASE WHEN repo_edges.status = 'suggested' AND EXCLUDED.status = 'active' THEN 'active' ELSE repo_edges.status END`,
			spell[k[0]], spell[k[1]], k[2], status, edgeNote(ev), evidenceJSON(kept), len(ev), strength); err != nil {
			return nil, err
		}
	}
	return want, nil
}

// syncSuggestedEdges records the calls the model-written index matched to another listed repository as suggested
// edges (index.go), unless the two are already linked. A dismissed one stays dismissed.
func syncSuggestedEdges(full string, ix *RepoIndex) {
	want := map[string][]EdgeEvidence{}
	notes := map[string]string{}
	spell := map[string]string{}
	for _, c := range ix.Calls {
		if c.Repo == "" || strings.EqualFold(c.Repo, full) {
			continue
		}
		k := strings.ToLower(c.Repo)
		spell[k] = c.Repo
		want[k] = append(want[k], EdgeEvidence{Kind: "index", Key: c.Target, From: c.Path, Detail: c.Kind + " call, from the model-written index"})
		if notes[k] == "" {
			notes[k] = c.Note
			if notes[k] == "" {
				notes[k] = c.Kind + " " + c.Target
			}
		}
	}
	for _, e := range queryEdges(`WHERE kind = 'suggested' AND status = 'suggested' AND lower(from_repo) = $1`, strings.ToLower(full)) {
		if _, ok := want[strings.ToLower(e.To)]; !ok {
			dbExec(`DELETE FROM repo_edges WHERE id = $1`, e.ID)
		}
	}
	for k, ev := range want {
		if pairLinked(full, spell[k]) {
			continue
		}
		if err := dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, note, evidence, evidence_count, strength, created_by)
			VALUES ($1, $2, 'suggested', 'suggested', $3, $4, $5, 1, 'prism')
			ON CONFLICT (lower(from_repo), lower(to_repo), kind) DO UPDATE SET note = EXCLUDED.note, evidence = EXCLUDED.evidence,
				evidence_count = EXCLUDED.evidence_count, updated_at = now()`,
			full, spell[k], clipRunes(notes[k], 500), evidenceJSON(ev[:min(len(ev), maxEvidence)]), len(ev)); err != nil {
			log.Printf("suggested edge %s -> %s: %v", full, spell[k], err)
		}
	}
}

// convertStoredLinks moves links that settings stored on each repository (before repo_edges) into admin and learned
// edges, once: the settings are saved without them afterwards.
func convertStoredLinks() {
	var b []byte
	if err := dbScan(`SELECT value FROM config WHERE key = 'settings'`, nil, &b); err != nil {
		return
	}
	var old struct {
		Repos []struct {
			Repo  string     `json:"repo"`
			Links []RepoLink `json:"links"`
		} `json:"repos"`
	}
	if json.Unmarshal(b, &old) != nil {
		return
	}
	n := 0
	for _, r := range old.Repos {
		for _, l := range r.Links {
			kind := "admin"
			if l.Learned {
				kind = "learned"
			}
			if err := dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, note, created_by) VALUES ($1, $2, $3, 'active', $4, 'settings')
				ON CONFLICT (lower(from_repo), lower(to_repo), kind) DO NOTHING`, r.Repo, l.Repo, kind, l.Note); err != nil {
				log.Printf("converting the links of %s: %v", r.Repo, err)
				return
			}
			n++
		}
	}
	if n == 0 {
		return
	}
	if err := updateSettings(func(*Settings) {}); err != nil { // saved again, without the links
		log.Printf("converting links: saving the settings: %v", err)
		return
	}
	log.Printf("moved %d repository links from the settings into the repository graph", n)
}

// ----- the API -----

func edgeRoutes(api registrar) {
	api("GET /api/edges", func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		where, args := `WHERE true`, []any{}
		if s := q.Get("status"); s != "" {
			args = append(args, s)
			where += fmt.Sprintf(" AND status = $%d", len(args))
		}
		if k := q.Get("kind"); k != "" {
			args = append(args, k)
			where += fmt.Sprintf(" AND kind = $%d", len(args))
		}
		if repo := q.Get("repo"); repo != "" {
			args = append(args, strings.ToLower(repo))
			where += fmt.Sprintf(" AND (lower(from_repo) = $%d OR lower(to_repo) = $%d)", len(args), len(args))
		}
		limit := pageLimit(r, 50)
		after, _ := strconv.ParseInt(q.Get("cursor"), 10, 64)
		args = append(args, after, limit+1)
		es := queryEdges(where+fmt.Sprintf(" AND id > $%d ORDER BY id LIMIT $%d", len(args)-1, len(args)), args...)
		next := ""
		if len(es) > limit {
			es = es[:limit]
			next = strconv.FormatInt(es[len(es)-1].ID, 10)
		}
		for i := range es { // the list carries counts; GET /api/edges/{id} has the evidence
			es[i].Evidence = es[i].Evidence[:min(len(es[i].Evidence), 3)]
		}
		return map[string]any{"edges": es, "next_cursor": next}, nil
	})
	edgeID := func(r *http.Request) (int64, error) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			return 0, codeErr{400, "bad edge id"}
		}
		return id, nil
	}
	api("GET /api/edges/{id}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := edgeID(r)
		if err != nil {
			return nil, err
		}
		e, ok := edgeByID(id)
		if !ok {
			return nil, codeErr{404, "no such edge"}
		}
		return e, nil
	})
	api("POST /api/edges/{id}/accept", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := edgeID(r)
		if err != nil {
			return nil, err
		}
		e, err := acceptEdge(id, requester(r))
		if err != nil {
			return nil, err
		}
		return map[string]any{"edge": e, "map": repoMap()}, nil
	}))
	api("POST /api/edges/{id}/dismiss", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := edgeID(r)
		if err != nil {
			return nil, err
		}
		e, err := dismissEdge(id)
		if err != nil {
			return nil, err
		}
		return map[string]any{"edge": e, "map": repoMap()}, nil
	}))
}
