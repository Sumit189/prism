package main

// The "explain" dreaming switch (Settings → Dreaming): Explain repo links. Read both sides of each link, note what
// must stay in sync, and spot PRs that changed both.
//
// Two parts:
//
//   - On merge (Go only, dream_explain_follow.go): when a pull request merged into the main branch of A changed an
//     interface (a route, a topic, a gRPC service, a GraphQL field, a package, a table) that another listed
//     repository B uses, B "must follow": the item is stored at once (edge_cochanges, kind dangling), shown on B's
//     repository page and review page, and put in the next review of any pull request in B. When B merges a change
//     to the place that uses it within 7 days, the item is followed and the two pull requests are credited as a pair.
//     After 7 days without one it is a one-sided change.
//   - At night (the model): for each pair of linked repositories whose inputs changed (no count cap; the money caps
//     bound it and the rest carries over), both main branches are checked out read-only and the model returns
//     operations: CONFIRM_EDGE with a contract note (what both sides must keep in sync), STALE_EDGE, PROPOSE_EDGE and
//     CROSS_REPO_RULE ("changing X in A needs Y in B"). Go checks every operation against the code graph
//     (code_files, code_ifaces, code_symbols) and the citations before anything happens. Contract notes go to
//     repo_edges.contract; a link and a cross-repo rule are only ever proposed to an admin. Every change to a link
//     is saved in edge_versions first (Undo), and the only link prism changes on its own is one it made itself that
//     no code has matched for 3 nights or more: it goes back to suggested, never deleted.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func init() {
	registerDreamPass(&dreamPass{Key: "explain", Name: "Explain repo links",
		Desc:  "Read both sides of each link, note what must stay in sync, and spot PRs that changed both.",
		Model: true, PerRepo: true, Linked: true, OnMerge: dreamExplainOnMerge, Run: dreamExplainRun, Digest: dreamExplainDigest})
	// The contract column and edge_rules are also added in storage.go by the cross-repo work: the same names and
	// types, so either way works. edge_cochanges holds both the items a repository must follow (dangling, open,
	// then followed, missed or resolved) and the credited pairs; edge_versions is every link change's backup (Undo).
	// repo_edges.contract and edge_rules are in the main schema (storage.go); these two are the switch's own
	registerDreamSchema(`CREATE TABLE IF NOT EXISTS edge_cochanges (
  id          bigserial PRIMARY KEY,
  kind        text NOT NULL,
  from_repo   text NOT NULL,
  from_pr     integer NOT NULL,
  to_repo     text NOT NULL,
  to_pr       integer,
  keys        jsonb NOT NULL DEFAULT '[]',
  gap_hours   integer NOT NULL DEFAULT 0,
  at          timestamptz NOT NULL DEFAULT now(),
  status      text NOT NULL DEFAULT 'open',
  merged_at   timestamptz NOT NULL DEFAULT now(),
  followed_at timestamptz
);
CREATE UNIQUE INDEX IF NOT EXISTS edge_cochanges_one ON edge_cochanges (lower(from_repo), from_pr, lower(to_repo));
CREATE INDEX IF NOT EXISTS edge_cochanges_to ON edge_cochanges (lower(to_repo), status);
CREATE TABLE IF NOT EXISTS edge_versions (
  id      bigserial PRIMARY KEY,
  edge_id bigint NOT NULL,
  body    jsonb,
  note    text NOT NULL DEFAULT '',
  actor   text NOT NULL DEFAULT '',
  at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS edge_versions_edge ON edge_versions (edge_id, id);`)
	registerDreamApply("explain-stale", applyExplainStale)
	registerDreamApply("explain-contract", applyExplainContract)
	registerDreamApply("explain-link", applyExplainLink)
	registerDreamApply("explain-rule", applyExplainRule)
}

// dreamExplainOnMerge is the instant part, run on every merge into the main branch (Go only, no model): the merged
// repository records what its consumers must follow and checks what it followed; a linked repository lists what it
// must follow from the merge.
func dreamExplainOnMerge(ctx context.Context, dc *dreamCtx) error {
	if dc.Merged != "" && !strings.EqualFold(dc.Merged, dc.Repo) {
		return explainLinkedSide(dc)
	}
	return explainScan(dc, mergedPRNumber(dc.Why))
}

// dreamExplainRun is the nightly part: the same scan over the pull requests merged lately (a merge dreaming missed
// is caught here), then the model over every pair of linked repositories whose inputs changed.
func dreamExplainRun(ctx context.Context, dc *dreamCtx) error {
	if err := explainScan(dc, 0); err != nil {
		return err
	}
	return explainPairs(ctx, dc)
}

// dreamExplainDigest names what the nightly part reads: the pull requests merged lately, the items waiting, and each
// pair's inputs.
func dreamExplainDigest(dc *dreamCtx) string {
	var b strings.Builder
	var n, expiring int
	var last *time.Time
	dbScan(`SELECT count(*), max(merged_at) FROM pull_requests WHERE repo = $1 AND into_main AND merged_at >= now() - $2::interval`,
		[]any{repoKey(dc.Owner, dc.Name), explainScanDays}, &n, &last)
	dbScan(`SELECT count(*) FROM edge_cochanges WHERE status = 'open' AND merged_at < now() - $2::interval AND (lower(from_repo) = $1 OR lower(to_repo) = $1)`,
		[]any{repoKey(dc.Owner, dc.Name), explainFollowDays}, &expiring)
	fmt.Fprintf(&b, "%d|%v|%d", n, last, expiring)
	seen := loadDreamState().Seen
	for _, o := range explainPartners(dc.Repo) {
		m := explainPairMark(dc.Repo, o)
		if seen[markKey(pairKey(dc.Repo, o), "explain")] != m {
			return "" // a pair not done yet (no checkout last time, a money cap): run again tonight
		}
		b.WriteString("|" + m)
	}
	return sha(b.String())
}

// ---- the model over pairs ----

var dreamExplainSchema = object(obj{
	"summary": str,
	"ops": array(object(obj{
		"op":       enum("CONFIRM_EDGE", "STALE_EDGE", "PROPOSE_EDGE", "CROSS_REPO_RULE", "KEEP"),
		"edge_id":  integer,
		"contract": str, "reason": str, "rule": str, "from": str, "to": str,
		"keys":         array(str),
		"cochange_ids": array(integer),
		"cites":        array(object(obj{"repo": str, "path": str, "line": integer}, "repo", "path", "line")),
	}, "op", "reason")),
}, "summary", "ops")

type explainCite struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	Line int    `json:"line"`
}

func (c explainCite) String() string { return fmt.Sprintf("%s:%s:%d", c.Repo, c.Path, c.Line) }

// explainOp is one operation the model returned for a pair.
type explainOp struct {
	Op        string        `json:"op"`
	EdgeID    int64         `json:"edge_id"`
	Contract  string        `json:"contract"`
	Reason    string        `json:"reason"`
	Rule      string        `json:"rule"`
	From      string        `json:"from"`
	To        string        `json:"to"`
	Keys      []string      `json:"keys"`
	Cochanges []int64       `json:"cochange_ids"`
	Cites     []explainCite `json:"cites"`
}

// explainPartners is every listed repository the model looks at with repo: those an active link joins to it, and
// those a merged change asked to follow (or followed) without a link yet.
func explainPartners(repo string) []string {
	set := map[string]bool{}
	for _, r := range linkedRepos(repo) {
		set[r] = true
	}
	spell := listedSpelling()
	dbRows(`SELECT DISTINCT CASE WHEN lower(from_repo) = $1 THEN lower(to_repo) ELSE lower(from_repo) END FROM edge_cochanges
		WHERE lower(from_repo) = $1 OR lower(to_repo) = $1`, []any{strings.ToLower(repo)}, func(r pgx.Rows) error {
		var k string
		if err := r.Scan(&k); err != nil {
			return err
		}
		if s, ok := spell[k]; ok && k != strings.ToLower(repo) {
			set[s] = true
		}
		return nil
	})
	return sortedKeys(set)
}

// pairKey names a pair the same way from either side.
func pairKey(a, b string) string {
	a, b = strings.ToLower(a), strings.ToLower(b)
	if b < a {
		a, b = b, a
	}
	return a + "|" + b
}

// pairWhere matches rows of a table with from_repo/to_repo between a and b, either way ($1, $2 lower-case).
const pairWhere = `((lower(from_repo) = $1 AND lower(to_repo) = $2) OR (lower(from_repo) = $2 AND lower(to_repo) = $1))`

// explainPairMark is a hash of everything the model reads for a pair: both graphs' heads, the links between them
// (stale nights count up to 3 only, so a link stale for weeks doesn't wake the model every night), their contract
// notes, the merged changes and the cross-repo rules.
func explainPairMark(a, b string) string {
	la, lb := strings.ToLower(a), strings.ToLower(b)
	var s strings.Builder
	q := func(sql string) {
		dbRows(sql, []any{la, lb}, func(r pgx.Rows) error {
			v, err := r.Values()
			fmt.Fprintf(&s, "%v;", v)
			return err
		})
		s.WriteString("|")
	}
	q(`SELECT repo, head FROM graph_state WHERE repo IN ($1, $2) ORDER BY repo`)
	q(`SELECT id, kind, status, evidence_count, least(stale_nights, 3), contract FROM repo_edges WHERE ` + pairWhere + ` ORDER BY id`)
	q(`SELECT id, kind, status FROM edge_cochanges WHERE ` + pairWhere + ` ORDER BY id`)
	q(`SELECT rule FROM edge_rules WHERE ` + pairWhere + ` ORDER BY rule`)
	return sha(s.String())
}

// explainPairs runs the model over each pair whose inputs changed since its last good run, the pairs with stale
// links first, then those with changes to follow, then the strongest links. A money cap stops it: the pairs not done
// carry over (their marks aren't saved).
func explainPairs(ctx context.Context, dc *dreamCtx) error {
	type cand struct {
		other       string
		stale, open bool
		strength    int
	}
	st := loadDreamState()
	var todo []cand
	for _, o := range explainPartners(dc.Repo) {
		m := explainPairMark(dc.Repo, o)
		dc.Count("pairs", 1)
		if dc.Trigger != "admin" && st.Seen[markKey(pairKey(dc.Repo, o), "explain")] == m { // an admin's Run now reads every pair
			dc.Count("unchanged", 1)
			continue
		}
		c := cand{other: o}
		la, lb := strings.ToLower(dc.Repo), strings.ToLower(o)
		dbScan(`SELECT coalesce(bool_or(stale_nights > 0), false), coalesce(max(strength), 0) FROM repo_edges WHERE `+pairWhere, []any{la, lb}, &c.stale, &c.strength)
		dbScan(`SELECT EXISTS (SELECT 1 FROM edge_cochanges WHERE status IN ('open', 'missed') AND `+pairWhere+`)`, []any{la, lb}, &c.open)
		todo = append(todo, c)
	}
	slices.SortStableFunc(todo, func(x, y cand) int {
		switch {
		case x.stale != y.stale:
			return boolRank(x.stale, y.stale)
		case x.open != y.open:
			return boolRank(x.open, y.open)
		}
		return y.strength - x.strength
	})
	if len(todo) == 0 {
		if dc.Section.Summary == "" {
			dc.Say("No linked repository changed since the last run.")
		}
		return nil
	}
	dirA, _, errA := dc.Tree()
	for _, c := range todo {
		if err := ctx.Err(); err != nil {
			return err
		}
		bo, bn, _ := strings.Cut(c.other, "/")
		dirB, _, errB := dc.TreeOf(bo, bn)
		if err := cmp.Or(errA, errB); err != nil {
			dc.Refuse(dc.Repo+" and "+c.other, "no read-only checkout to read both sides: "+err.Error())
			continue
		}
		if err := explainPair(ctx, dc, c.other, dirA, dirB); err != nil {
			return err
		}
		if !dc.Dry {
			mark := explainPairMark(dc.Repo, c.other) // after: what the pass wrote itself doesn't wake it next night
			updateDreamState(func(s *dreamState) { s.Seen[markKey(pairKey(dc.Repo, c.other), "explain")] = mark })
		}
	}
	return nil
}

// boolRank orders true before false.
func boolRank(a, b bool) int {
	if a && !b {
		return -1
	}
	if b && !a {
		return 1
	}
	return 0
}

// pairEdge is a link between the two repositories of a pair, as the model sees it.
type pairEdge struct {
	ID          int64          `json:"id"`
	From        string         `json:"from"`
	To          string         `json:"to"`
	Kind        string         `json:"kind"`
	Status      string         `json:"status"`
	CreatedBy   string         `json:"created_by"`
	Note        string         `json:"note,omitempty"`
	Contract    string         `json:"contract,omitempty"`
	StaleNights int            `json:"stale_nights"`
	StaleReason string         `json:"stale_reason,omitempty"`
	Evidence    []EdgeEvidence `json:"evidence,omitempty"`
}

func pairEdges(a, b string) []pairEdge {
	var out []pairEdge
	dbRows(`SELECT id, from_repo, to_repo, kind, status, created_by, note, contract, stale_nights, stale_reason, evidence FROM repo_edges WHERE `+pairWhere+` ORDER BY id`,
		[]any{strings.ToLower(a), strings.ToLower(b)}, func(r pgx.Rows) error {
			var e pairEdge
			var ev []byte
			if err := r.Scan(&e.ID, &e.From, &e.To, &e.Kind, &e.Status, &e.CreatedBy, &e.Note, &e.Contract, &e.StaleNights, &e.StaleReason, &ev); err != nil {
				return err
			}
			json.Unmarshal(ev, &e.Evidence)
			out = append(out, e)
			return nil
		})
	return out
}

// explainPair asks the model about one pair and does what Go accepts of its answer.
func explainPair(ctx context.Context, dc *dreamCtx, other, dirA, dirB string) error {
	edges := pairEdges(dc.Repo, other)
	cos := cochangesWhere(pairWhere, strings.ToLower(dc.Repo), strings.ToLower(other))
	rules := edgeRulesOf(dc.Repo, other)
	j := func(v any) string { b, _ := json.MarshalIndent(v, "", " "); return untrustedText(string(b)) }
	run := ModelRun{Schema: dreamExplainSchema, Dir: dirA, AddDirs: []string{dirB}, MaxTurns: 16, Timeout: 10 * time.Minute, Effort: "medium"}
	run.Prompt = fill(prompt("dream_explain.md"), map[string]string{"a": dc.Repo, "b": other, "dir_b": dirB,
		"edges": j(edges), "cochanges": j(cos), "rules": j(rules)})
	var out struct {
		Summary string      `json:"summary"`
		Ops     []explainOp `json:"ops"`
	}
	if err := dc.Model(ctx, run, &out); err != nil {
		return err
	}
	dc.Count("explained", 1)
	if s := strings.TrimSpace(out.Summary); s != "" {
		dc.Note("read", clipRunes(dc.Repo+" and "+other+": "+s, 600))
	}
	x := &explainCheck{dc: dc, a: dc.Repo, b: other, edges: edges, cos: cos, rules: rules, seen: map[string]bool{}}
	for _, op := range out.Ops {
		if why := x.do(op); why != "" {
			dc.Refuse(op.Op+" "+clipRunes(cmp.Or(op.Contract, op.Rule, op.Reason), 200), why)
			dc.Count("refused", 1)
		}
	}
	return nil
}

// explainCheck holds one pair's inputs while Go checks the model's operations.
type explainCheck struct {
	dc    *dreamCtx
	a, b  string
	edges []pairEdge
	cos   []explainFollow
	rules []string
	seen  map[string]bool
}

func (x *explainCheck) edge(id int64) *pairEdge {
	for i := range x.edges {
		if x.edges[i].ID == id {
			return &x.edges[i]
		}
	}
	return nil
}

func (x *explainCheck) inPair(repo string) bool {
	return strings.EqualFold(repo, x.a) || strings.EqualFold(repo, x.b)
}

// cites checks every citation: a repository of the pair, a file the code graph has, a line an interface or a symbol
// of the graph covers. both: the citations must reach both sides.
func (x *explainCheck) cites(cs []explainCite, both bool) string {
	if len(cs) == 0 {
		return "no citation (repository, path and line) to check"
	}
	sides := map[string]bool{}
	for _, c := range cs {
		if !x.inPair(c.Repo) {
			return "cites " + c.Repo + ", which is not one of the two repositories"
		}
		if !citeInGraph(c) {
			return "cites " + c.String() + ", which the code graph has no interface or symbol at"
		}
		sides[strings.ToLower(c.Repo)] = true
	}
	if both && len(sides) < 2 {
		return "cites only one side of the link"
	}
	return ""
}

// names checks that every `name` in backticks is code of either repository: an interface key, a symbol or a path.
func (x *explainCheck) names(text string) string {
	for _, t := range ticks(text) {
		if !nameInGraph([]string{strings.ToLower(x.a), strings.ToLower(x.b)}, t) {
			return "names `" + t + "`, which neither repository's code graph has"
		}
	}
	return ""
}

func citeInGraph(c explainCite) bool {
	o, n, _ := strings.Cut(c.Repo, "/")
	var ok bool
	dbScan(`SELECT EXISTS (SELECT 1 FROM code_files WHERE repo = $1 AND path = $2) AND (
			EXISTS (SELECT 1 FROM code_ifaces WHERE repo = $1 AND path = $2 AND line = $3) OR
			EXISTS (SELECT 1 FROM code_symbols WHERE repo = $1 AND path = $2 AND $3 BETWEEN line AND greatest(line, end_line)))`,
		[]any{repoKey(o, n), strings.TrimPrefix(c.Path, "./"), c.Line}, &ok)
	return ok
}

func nameInGraph(repos []string, name string) bool {
	name = strings.TrimSuffix(strings.TrimSpace(name), "()")
	last := name
	if i := strings.LastIndexAny(name, ".:#"); i >= 0 && i < len(name)-1 {
		last = name[i+1:]
	}
	var ok bool
	dbScan(`SELECT EXISTS (SELECT 1 FROM code_ifaces WHERE repo = ANY($1) AND (lower(key) = lower($2) OR key = $3)) OR
		EXISTS (SELECT 1 FROM code_symbols WHERE repo = ANY($1) AND name IN ($2, $4)) OR
		EXISTS (SELECT 1 FROM code_files WHERE repo = ANY($1) AND (path = $2 OR path LIKE '%/' || $2))`,
		[]any{repos, name, userHTTPKey(name), last}, &ok)
	return ok
}

// do checks one operation and does it (or asks an admin); it returns why Go refused it, or "".
func (x *explainCheck) do(op explainOp) string {
	dc := x.dc
	id := op.Op + "|" + strconv.FormatInt(op.EdgeID, 10) + "|" + strings.ToLower(op.From+op.To)
	if op.Op == "CROSS_REPO_RULE" {
		id += "|" + sha(op.Rule)
	}
	if x.seen[id] {
		return "the same operation twice"
	}
	x.seen[id] = true
	switch op.Op {
	case "KEEP":
		return ""
	case "CONFIRM_EDGE":
		e := x.edge(op.EdgeID)
		note := clipRunes(strings.Join(strings.Fields(op.Contract), " "), 400)
		switch {
		case e == nil:
			return "no such link between these two repositories"
		case e.Status == "dismissed":
			return "an admin dismissed this link"
		case note == "":
			return "no contract note"
		}
		if why := cmp.Or(x.cites(op.Cites, true), x.names(note)); why != "" {
			return why
		}
		dc.Count("confirmed", 1)
		if note == e.Contract {
			return ""
		}
		// checked by Go, but a link changes only when an admin keeps it: every review of both repositories reads it
		dc.Propose(RuleChange{Op: "explain-contract", Key: "contract:" + strconv.FormatInt(e.ID, 10) + ":" + sha(note),
			// Old and the link's kind on the card: two links between the same repositories (an admin's and a
			// suggested one) must not read alike, and Keep must not hide the contract it replaces
			Text: note, Old: e.Contract, Why: fmt.Sprintf("What %s and %s must keep in sync on their %s link (link %d), checked against both sides' code.", e.From, e.To, e.Kind, e.ID),
			Proof: citeProof(op.Cites), Data: map[string]string{"edge": strconv.FormatInt(e.ID, 10), "old": e.Contract, "kind": e.Kind}})
		dc.Count("asked", 1)
		return ""
	case "STALE_EDGE":
		e := x.edge(op.EdgeID)
		switch {
		case e == nil:
			return "no such link between these two repositories"
		case e.Status != "active":
			return "the link is not active"
		case e.StaleNights < 1:
			return "prism's own checks still find this link in the code"
		}
		reason := clipRunes(strings.Join(strings.Fields(op.Reason), " "), 400)
		// even a link prism made itself is only flagged: an admin decides whether reviews stop reading across it
		dc.Propose(RuleChange{Op: "explain-stale", Key: "stale:" + strconv.FormatInt(e.ID, 10),
			Text:  fmt.Sprintf("Stop reading across the link %s → %s (it goes back to suggested; nothing is deleted).", e.From, e.To),
			Why:   reason + " " + cmp.Or(e.StaleReason, ""),
			Proof: append([]string{"link " + strconv.FormatInt(e.ID, 10)}, citeProof(op.Cites)...),
			Data:  map[string]string{"edge": strconv.FormatInt(e.ID, 10)}})
		dc.Count("asked", 1)
		return ""
	case "PROPOSE_EDGE":
		from, to := x.spell(op.From), x.spell(op.To)
		switch {
		case from == "" || to == "" || strings.EqualFold(from, to):
			return "a link must go between the two repositories"
		case slices.ContainsFunc(x.edges, func(e pairEdge) bool { return e.Status == "active" || e.Status == "dismissed" }):
			return "these repositories are already linked, or an admin dismissed the link"
		}
		ids := x.pairCochanges(op.Cochanges)
		if len(ids) == 0 {
			return "no merged change of these two repositories backs it"
		}
		if why := x.keysMeet(from, to, op.Keys); why != "" {
			return why
		}
		note := clipRunes(strings.Join(strings.Fields(cmp.Or(op.Contract, op.Reason)), " "), 400)
		if why := x.names(note); why != "" {
			return why
		}
		dc.ProposeFor(from, RuleChange{Op: "explain-link", Key: "link:" + strings.ToLower(from+"|"+to),
			Text: note, Why: fmt.Sprintf("Link %s to %s: they changed together (%s).", from, to, strings.Join(ids, ", ")),
			Proof: append(ids, citeProof(op.Cites)...), Data: map[string]string{"from": from, "to": to}})
		dc.Count("asked", 1)
		return ""
	case "CROSS_REPO_RULE":
		from, to := x.spell(op.From), x.spell(op.To)
		rule := clipRunes(strings.Join(strings.Fields(op.Rule), " "), maxRuleRunes)
		switch {
		case from == "" || to == "" || strings.EqualFold(from, to):
			return "a cross-repo rule goes from one repository of the pair to the other"
		case rule == "":
			return "no rule"
		case len(ticks(rule)) == 0:
			return "the rule names no code in backticks to check"
		}
		if why := cmp.Or(x.cites(op.Cites, false), x.names(rule)); why != "" {
			return why
		}
		for _, r := range x.rules {
			if jaccard(r, rule) >= 0.6 {
				return "the same as a cross-repo rule already kept"
			}
		}
		dc.ProposeFor(from, RuleChange{Op: "explain-rule", Key: "rule:" + sha(pairKey(from, to)+"\x00"+strings.ToLower(rule)),
			Text: rule, Why: clipRunes(op.Reason, 400), Category: "cross-repo",
			Proof: append(citeProof(op.Cites), x.pairCochanges(op.Cochanges)...), Data: map[string]string{"from": from, "to": to}})
		dc.Count("asked", 1)
		return ""
	}
	return "unknown operation"
}

func (x *explainCheck) spell(repo string) string {
	switch {
	case strings.EqualFold(repo, x.a):
		return x.a
	case strings.EqualFold(repo, x.b):
		return x.b
	}
	return ""
}

// pairCochanges keeps the ids that are merged changes of this pair, as proof ("A#12 + B#40").
func (x *explainCheck) pairCochanges(ids []int64) []string {
	var out []string
	for _, c := range x.cos {
		if slices.Contains(ids, c.ID) {
			p := fmt.Sprintf("%s#%d", c.From, c.FromPR)
			if c.ToPR > 0 {
				p += fmt.Sprintf(" + %s#%d", c.To, c.ToPR)
			}
			out = appendUniq(out, p)
		}
	}
	return out
}

// keysMeet: each key is an interface of one side whose counterpart is in the other.
func (x *explainCheck) keysMeet(from, to string, keys []string) string {
	if len(keys) == 0 {
		return "no interface key to check"
	}
	for _, k := range keys {
		met := false
		for _, side := range [][2]string{{from, to}, {to, from}} {
			other := strings.ToLower(side[1])
			dbRows(`SELECT kind, key FROM code_ifaces WHERE repo = $1 AND (key = $2 OR key = $3)`, []any{strings.ToLower(side[0]), k, userHTTPKey(k)}, func(r pgx.Rows) error {
				var kind, key string
				if err := r.Scan(&kind, &key); err != nil {
					return err
				}
				met = met || len(counterparts(kind, key, func(r string) bool { return r == other }, 1)) > 0
				return nil
			})
		}
		if !met {
			return "`" + k + "` is not an interface where these two repositories meet"
		}
	}
	return ""
}

func citeProof(cs []explainCite) []string {
	var out []string
	for _, c := range cs {
		out = appendUniq(out, c.String())
	}
	return out
}

// ---- links: versions, undo, and the changes an admin keeps ----

// saveEdgeVersion backs a link up before it changes (body NULL: it didn't exist yet).
func saveEdgeVersion(id int64, note, actor string) error {
	return dbExec(`INSERT INTO edge_versions (edge_id, body, note, actor) VALUES ($1, (SELECT to_jsonb(e) FROM repo_edges e WHERE e.id = $1), $2, $3)`, id, note, actor)
}

// downgradeEdge puts a link back to suggested (reviews stop reading across it; an admin can accept it again),
// backed up first. It is never deleted.
func downgradeEdge(id int64, note, actor string) error {
	if err := saveEdgeVersion(id, note, actor); err != nil {
		return err
	}
	if err := dbExec(`UPDATE repo_edges SET status = 'suggested', updated_at = now() WHERE id = $1`, id); err != nil {
		return err
	}
	audit(actor, "edge.downgrade", strconv.FormatInt(id, 10), map[string]any{"note": note})
	return nil
}

// restoreEdge undoes the newest saved change of a link: it puts the link back as it was (or removes the one a kept
// proposal created), and drops that version. Its route is audited (map.edge_restore).
func restoreEdge(id int64) error {
	var vid int64
	var body []byte
	if err := dbScan(`SELECT id, body FROM edge_versions WHERE edge_id = $1 ORDER BY id DESC LIMIT 1`, []any{id}, &vid, &body); err != nil {
		if noRows(err) {
			return codeErr{404, "nothing to undo for this link"}
		}
		return err
	}
	var err error
	_, exists := edgeByID(id)
	switch {
	case body == nil || string(body) == "null":
		err = dbExec(`DELETE FROM repo_edges WHERE id = $1`, id)
	case exists:
		err = dbExec(`UPDATE repo_edges e SET from_repo = r.from_repo, to_repo = r.to_repo, kind = r.kind, status = r.status, note = r.note,
			evidence = r.evidence, evidence_count = r.evidence_count, strength = r.strength, created_by = r.created_by,
			stale_nights = r.stale_nights, stale_since = r.stale_since, stale_reason = r.stale_reason, contract = r.contract, updated_at = now()
			FROM jsonb_populate_record(NULL::repo_edges, $2) r WHERE e.id = $1`, id, body)
	default:
		err = dbExec(`INSERT INTO repo_edges SELECT * FROM jsonb_populate_record(NULL::repo_edges, $1) ON CONFLICT DO NOTHING`, body)
	}
	if err != nil {
		return err
	}
	return dbExec(`DELETE FROM edge_versions WHERE id = $1`, vid)
}

func dataEdge(c RuleChange) (RepoEdge, error) {
	id, err := strconv.ParseInt(c.Data["edge"], 10, 64)
	if err != nil {
		return RepoEdge{}, codeErr{400, "no link named"}
	}
	e, ok := edgeByID(id)
	if !ok {
		return e, codeErr{404, "that link no longer exists"}
	}
	return e, nil
}

// applyExplainStale: an admin kept "stop reading across this link": it goes back to suggested.
func applyExplainStale(owner, name string, c RuleChange, by string) error {
	e, err := dataEdge(c)
	if err != nil {
		return err
	}
	if e.Status != "active" {
		return codeErr{409, "this link is no longer active"}
	}
	return downgradeEdge(e.ID, "Dreaming: kept by "+by, by)
}

// applyExplainContract: an admin kept a contract note (as prism wrote it or reworded): the link is backed up first,
// so Undo on the Map puts the old note back.
func applyExplainContract(owner, name string, c RuleChange, by string) error {
	e, err := dataEdge(c)
	if err != nil {
		return err
	}
	if e.Contract != c.Data["old"] {
		return codeErr{409, "the link's contract note changed since prism asked"}
	}
	note := clipRunes(strings.Join(strings.Fields(c.Text), " "), 400)
	if note == "" {
		return codeErr{400, "an empty contract note"}
	}
	if err := saveEdgeVersion(e.ID, "Dreaming: kept by "+by, by); err != nil {
		return err
	}
	return dbExec(`UPDATE repo_edges SET contract = $2, updated_at = now() WHERE id = $1`, e.ID, note)
}

// applyExplainLink: an admin kept a proposed link: it becomes an admin link with the note they kept.
func applyExplainLink(owner, name string, c RuleChange, by string) error {
	from, to := c.Data["from"], c.Data["to"]
	if from == "" || to == "" {
		return codeErr{400, "no repositories named"}
	}
	if e, ok := linkOn(from, to); ok && strings.EqualFold(e.From, from) {
		return codeErr{409, "these repositories are already linked"}
	}
	var id int64
	err := dbScan(`SELECT id FROM repo_edges WHERE lower(from_repo) = $1 AND lower(to_repo) = $2 AND kind = 'admin'`, []any{strings.ToLower(from), strings.ToLower(to)}, &id)
	switch {
	case err == nil:
		if err := saveEdgeVersion(id, "Dreaming: kept by "+by, by); err != nil {
			return err
		}
		err = dbExec(`UPDATE repo_edges SET status = 'active', note = $2, created_by = $3, updated_at = now() WHERE id = $1`, id, c.Text, by)
		if err != nil {
			return err
		}
	case noRows(err):
		if err := dbScan(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, note, created_by) VALUES ($1, $2, 'admin', 'active', $3, $4) RETURNING id`,
			[]any{from, to, c.Text, by}, &id); err != nil {
			return err
		}
		if err := saveEdgeVersion(id, "Dreaming: kept by "+by+" (new link)", by); err != nil {
			return err
		}
		// the backup of a new link is "it didn't exist": Undo removes it
		if err := dbExec(`UPDATE edge_versions SET body = NULL WHERE id = (SELECT max(id) FROM edge_versions WHERE edge_id = $1)`, id); err != nil {
			return err
		}
	default:
		return err
	}
	audit(by, "edge.link", from+" → "+to, map[string]any{"note": c.Text, "from": "dreaming"})
	return nil
}

// applyExplainRule: an admin kept a cross-repo rule: reviews of both repositories read it with the link.
func applyExplainRule(owner, name string, c RuleChange, by string) error {
	from, to := c.Data["from"], c.Data["to"]
	if from == "" || to == "" || strings.TrimSpace(c.Text) == "" {
		return codeErr{400, "a cross-repo rule needs both repositories and its text"}
	}
	if err := dbExec(`INSERT INTO edge_rules (from_repo, to_repo, rule, source) VALUES ($1, $2, $3, $4)`, from, to, c.Text, "dreaming, kept by "+by); err != nil {
		return err
	}
	audit(by, "edge.rule", from+" → "+to, map[string]any{"rule": c.Text})
	return nil
}

// edgeRulesOf is every cross-repo rule kept between a and b, either way.
func edgeRulesOf(a, b string) []string {
	out := []string{}
	dbRows(`SELECT rule FROM edge_rules WHERE `+pairWhere+` ORDER BY created_at, rule`, []any{strings.ToLower(a), strings.ToLower(b)}, func(r pgx.Rows) error {
		var s string
		err := r.Scan(&s)
		out = append(out, s)
		return err
	})
	return out
}
