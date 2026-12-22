package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// explainEnv lists acme/api (routes) and acme/web (calls them), with fresh code graphs, stored merged diffs and
// stubbed checkouts. Nothing here reaches git, GitHub or a model.
func explainEnv(t *testing.T, diffs map[string]string) http.Handler {
	t.Helper()
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	for _, r := range []string{"acme/web", "acme/billing"} {
		if w := do(t, h, "POST", "/api/repos", `{"repo":"`+r+`"}`, tok); w.Code != 200 {
			t.Fatalf("add %s: %d %s", r, w.Code, w.Body)
		}
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO graph_state (repo, head, built_at) VALUES ('acme/api', 'aaa', now()), ('acme/web', 'bbb', now()), ('acme/billing', 'ccc', now())`, nil},
		{`INSERT INTO code_files (repo, path, lang, sha) VALUES ('acme/api', 'routes.go', 'go', 'x'), ('acme/web', 'src/client.ts', 'ts', 'y'), ('acme/web', 'src/items.ts', 'ts', 'z')`, nil},
		{`INSERT INTO code_ifaces (repo, kind, key, path, line, detail) VALUES
			('acme/api', 'http_route', 'POST /v1/orders', 'routes.go', 10, ''),
			('acme/web', 'http_call', 'POST /v1/orders', 'src/client.ts', 5, 'fetch'),
			('acme/web', 'http_call', 'GET /v1/items', 'src/items.ts', 3, 'fetch')`, nil},
		{`INSERT INTO code_symbols (repo, id, path, name, kind, line, end_line) VALUES
			('acme/api', 'routes.go#createOrder', 'routes.go', 'createOrder', 'func', 9, 15),
			('acme/web', 'src/client.ts#create', 'src/client.ts', 'create', 'func', 4, 8)`, nil},
	} {
		if err := dbExec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	oldD, oldT := explainPRDiff, dreamTree
	t.Cleanup(func() { explainPRDiff, dreamTree = oldD, oldT })
	explainPRDiff = func(repo string, num int) string { return diffs[strings.ToLower(repo)+"#"+strconv.Itoa(num)] }
	dreamTree = func(o, n string) (string, string, error) { return t.TempDir(), "abc1234", nil }
	return h
}

// stubExplainModel answers every pair with ops (as JSON), at cost each; it records the runs.
func stubExplainModel(t *testing.T, cost float64, ops string) *[]ModelRun {
	t.Helper()
	old := runModel
	t.Cleanup(func() { runModel = old })
	var mu sync.Mutex
	runs := &[]ModelRun{}
	runModel = func(_ context.Context, r ModelRun, out any) error {
		mu.Lock()
		*runs = append(*runs, r)
		mu.Unlock()
		r.Stats.CostUSD = cost
		return json.Unmarshal([]byte(`{"summary":"api serves orders to web.","ops":`+ops+`}`), out)
	}
	return runs
}

const apiOrdersDiff = `diff --git a/routes.go b/routes.go
--- a/routes.go
+++ b/routes.go
@@ -9,3 +9,3 @@
 func routes() {
-	r.Post("/v1/orders", old)
+	r.Post("/v1/orders", createOrder)
 }
`

const webClientDiff = `diff --git a/src/client.ts b/src/client.ts
--- a/src/client.ts
+++ b/src/client.ts
@@ -4,3 +4,3 @@
 export function create() {
-  return fetch("/v1/orders", {method: "POST", body: a})
+  return fetch("/v1/orders", {method: "POST", body: b})
 }
`

func merged(t *testing.T, repo string, num int, ago string) {
	t.Helper()
	if err := dbExec(`INSERT INTO pull_requests (repo, number, state, merged_at, into_main) VALUES ($1, $2, 'merged', now() - $3::interval, true)`, repo, num, ago); err != nil {
		t.Fatal(err)
	}
}

func explainSection(t *testing.T, repo string) *DreamSection {
	t.Helper()
	d := loadDreamLast(repo)
	if len(d.SinceNight) == 0 {
		t.Fatalf("no on-merge section for %s", repo)
	}
	return d.SinceNight[len(d.SinceNight)-1]
}

// A merge into acme/api that changed a route acme/web calls is recorded at once: acme/web must follow, on its page
// and in its next review. When acme/web merges a change to the call, the item is followed and the pair credited.
func TestExplainOnMergeMustFollow(t *testing.T) {
	h := explainEnv(t, map[string]string{"acme/api#12": apiOrdersDiff, "acme/web#40": webClientDiff})
	p := dreamPasses["explain"]
	testLinks(t, "acme/web", RepoLink{Repo: "acme/api"})
	runDreamPasses("acme", "api", []dreamStep{{p: p, onMerge: true}}, dreamRun{Trigger: "merge", By: "merge of #12", Merged: "acme/api"})
	fs := followsFor("acme/web")
	if len(fs) != 1 || fs[0].From != "acme/api" || fs[0].FromPR != 12 || fs[0].Status != "open" || len(fs[0].Keys) != 1 ||
		fs[0].Keys[0].Key != "POST /v1/orders" || fs[0].Keys[0].At != "routes.go:10" || fs[0].Keys[0].UseAt != "src/client.ts:5" {
		t.Fatalf("must follow: %+v", fs)
	}
	if s := explainSection(t, "acme/api"); s.Counts["must follow"] != 1 || len(s.Items) != 1 || !strings.Contains(s.Items[0].Text, "acme/web must follow #12") {
		t.Fatalf("api's section: %+v", s)
	}
	// the linked side lists it in its own report
	runDreamPasses("acme", "web", []dreamStep{{p: p, onMerge: true}}, dreamRun{Trigger: "merge", By: "merge of #12", Merged: "acme/api"})
	if s := explainSection(t, "acme/web"); s.Counts["must follow"] != 1 {
		t.Fatalf("web's section: %+v", s)
	}
	// the next review of a pull request in acme/web reads it
	if b := mustFollowBlock("acme", "web", true); !strings.Contains(b, "`acme/api` PR #12") || !strings.Contains(b, "`src/client.ts:5`") || !strings.Contains(b, "`POST /v1/orders`") {
		t.Fatalf("review block: %q", b)
	}
	// a public acme/web doesn't read a private acme/api's change
	oldM := ghRepoMeta
	t.Cleanup(func() { ghRepoMeta = oldM; repoMetas.Delete("acme/api") })
	repoMetas.Delete("acme/api")
	ghRepoMeta = func(o, n string) (repoMeta, error) { return repoMeta{Private: true}, nil }
	if b := mustFollowBlock("acme", "web", false); b != "" {
		t.Fatalf("private change in a public review: %q", b)
	}
	// the page shows it
	var v struct {
		Follow []explainFollow `json:"follow"`
	}
	if w := do(t, h, "GET", "/api/repos/acme/web/follows", "", map[string]string{"X-Token": "tok"}); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v.Follow) != 1 {
		t.Fatalf("page: %d %s", w.Code, w.Body)
	}
	// running the same merge again records nothing new
	runDreamPasses("acme", "api", []dreamStep{{p: p, onMerge: true}}, dreamRun{Trigger: "merge", By: "merge of #12", Merged: "acme/api"})
	if fs := cochangesWhere(`true`); len(fs) != 1 {
		t.Fatalf("recorded twice: %+v", fs)
	}
	// acme/web follows (the merge is not settled yet: the on-merge run still counts it)
	runDreamPasses("acme", "web", []dreamStep{{p: p, onMerge: true}}, dreamRun{Trigger: "merge", By: "merge of #40", Merged: "acme/web"})
	all := cochangesWhere(`true`)
	if len(all) != 1 || all[0].Status != "followed" || all[0].Kind != "pair" || all[0].ToPR != 40 || all[0].FollowedAt == nil {
		t.Fatalf("followed: %+v", all)
	}
	if b := mustFollowBlock("acme", "web", true); b != "" {
		t.Fatalf("a followed change is still in reviews: %q", b)
	}
}

// A change acme/web had already made (merged before acme/api's) counts as following it; a change elsewhere in the
// file doesn't.
func TestExplainFollowedFirst(t *testing.T) {
	other := strings.ReplaceAll(strings.ReplaceAll(webClientDiff, "@@ -4,3 +4,3 @@", "@@ -40,3 +40,3 @@"), "/v1/orders", "/v1/unrelated")
	explainEnv(t, map[string]string{"acme/api#12": apiOrdersDiff, "acme/web#39": other, "acme/web#40": webClientDiff})
	merged(t, "acme/web", 39, "3 days")
	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["explain"], onMerge: true}}, dreamRun{Trigger: "merge", By: "merge of #12", Merged: "acme/api"})
	if all := cochangesWhere(`true`); len(all) != 1 || all[0].Status != "open" {
		t.Fatalf("an unrelated change counted: %+v", all)
	}
	merged(t, "acme/web", 40, "2 days")
	dc := newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "merge", By: "merge of #12", Merged: "acme/api"})
	if err := explainScan(dc, 12); err != nil {
		t.Fatal(err)
	}
	if all := cochangesWhere(`true`); all[0].Status != "followed" || all[0].ToPR != 40 {
		t.Fatalf("followed first: %+v", all)
	}
}

// After 7 days without a follow an item is a one-sided change; reviews keep reading it only when the other side
// removed or renamed what this one uses, and it is resolved once this side no longer uses it.
func TestExplainOneSided(t *testing.T) {
	explainEnv(t, nil)
	ins := func(pr int, how string) {
		k, _ := json.Marshal([]followKey{{Kind: "http_route", Key: "GET /v1/items", Use: "GET /v1/items", UseAt: "src/items.ts:3", How: how}})
		if err := dbExec(`INSERT INTO edge_cochanges (kind, from_repo, from_pr, to_repo, keys, merged_at) VALUES ('dangling', 'acme/api', $1, 'acme/web', $2, now() - interval '8 days')`, pr, k); err != nil {
			t.Fatal(err)
		}
	}
	ins(5, "changed")
	ins(6, "removed")
	dry := newDreamCtx("acme", "web", dreamPasses["explain"], dreamRun{Trigger: "nightly", Dry: true})
	if err := explainScan(dry, 0); err != nil || dry.Section.Counts["one-sided"] != 2 {
		t.Fatalf("dry: %v %+v", err, dry.Section)
	}
	if fs := cochangesWhere(`status = 'open'`); len(fs) != 2 {
		t.Fatalf("a dry run changed rows: %+v", fs)
	}
	dc := newDreamCtx("acme", "web", dreamPasses["explain"], dreamRun{Trigger: "nightly"})
	if err := explainScan(dc, 0); err != nil {
		t.Fatal(err)
	}
	if fs := followsFor("acme/web"); len(fs) != 1 || fs[0].FromPR != 6 || fs[0].Status != "missed" {
		t.Fatalf("one-sided kept in reviews: %+v", fs)
	}
	dbExec(`DELETE FROM code_ifaces WHERE repo = 'acme/web' AND key = 'GET /v1/items'`)
	dc = newDreamCtx("acme", "web", dreamPasses["explain"], dreamRun{Trigger: "nightly"})
	if err := explainScan(dc, 0); err != nil {
		t.Fatal(err)
	}
	if fs := followsFor("acme/web"); len(fs) != 0 {
		t.Fatalf("not resolved: %+v", fs)
	}
}

// A route the merge removed (its graph no longer has it) while a consumer still calls it: the consumer must follow,
// as "removed or renamed". Only a fresh graph may say it is gone.
func TestExplainRemovedRoute(t *testing.T) {
	explainEnv(t, nil)
	ev := `[{"kind":"http","key":"GET /v1/items","from":"src/items.ts:3","to":"routes.go:20"}]`
	if err := dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, evidence, created_by) VALUES ('acme/web', 'acme/api', 'interface', 'active', $1, 'prism')`, ev); err != nil {
		t.Fatal(err)
	}
	diff := "diff --git a/routes.go b/routes.go\n--- a/routes.go\n+++ b/routes.go\n@@ -19,3 +19,2 @@\n x\n-\tr.Get(\"/v1/items\", items)\n y\n"
	by := followsOf("acme/api", parseDiff(diff), false)
	if ks := by["acme/web"]; len(ks) != 1 || ks[0].How != "removed" || ks[0].Use != "GET /v1/items" || ks[0].UseAt != "src/items.ts:3" {
		t.Fatalf("removed: %+v", by)
	}
	dbExec(`UPDATE graph_state SET partial = true WHERE repo = 'acme/api'`)
	if by := followsOf("acme/api", parseDiff(diff), false); len(by) != 0 {
		t.Fatalf("a partial graph said a route is gone: %+v", by)
	}
	dbExec(`UPDATE graph_state SET partial = false WHERE repo = 'acme/api'`)
	// read again later (the nightly scan, several merges in one run): only a diff that removed the route's line is
	// blamed, never an older one that touched the same file elsewhere (or added the route)
	if by := followsOf("acme/api", parseDiff(diff), true); len(by["acme/web"]) != 1 {
		t.Fatalf("strict, the diff that removed it: %+v", by)
	}
	other := "diff --git a/routes.go b/routes.go\n--- a/routes.go\n+++ b/routes.go\n@@ -4,2 +4,3 @@\n x\n+\tr.Get(\"/v1/other\", other)\n y\n"
	if by := followsOf("acme/api", parseDiff(other), true); len(by) != 0 {
		t.Fatalf("strict, an older diff of the same file blamed: %+v", by)
	}
	if by := followsOf("acme/api", parseDiff(other), false); len(by["acme/web"]) != 1 {
		t.Fatalf("the merge just built for, by file: %+v", by)
	}
}

// The nightly scan (or one run for several quick merges) rereads every merge of the last 14 days: a route gone today
// is blamed only on the merge that removed its line, not on older ones that touched the same file.
func TestExplainScanBlamesOnlyTheRemoval(t *testing.T) {
	rm := "diff --git a/routes.go b/routes.go\n--- a/routes.go\n+++ b/routes.go\n@@ -19,3 +19,2 @@\n x\n-\tr.Get(\"/v1/items\", items)\n y\n"
	older := "diff --git a/routes.go b/routes.go\n--- a/routes.go\n+++ b/routes.go\n@@ -4,2 +4,3 @@\n x\n+\tr.Get(\"/v1/other\", other)\n y\n"
	explainEnv(t, map[string]string{"acme/api#15": older, "acme/api#16": older, "acme/api#17": rm})
	ev := `[{"kind":"http","key":"GET /v1/items","from":"src/items.ts:3","to":"routes.go:20"}]`
	if err := dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, evidence, created_by) VALUES ('acme/web', 'acme/api', 'interface', 'active', $1, 'prism')`, ev); err != nil {
		t.Fatal(err)
	}
	merged(t, "acme/api", 15, "3 hours")
	merged(t, "acme/api", 16, "2 hours")
	merged(t, "acme/api", 17, "1 hour")
	dc := newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "nightly"})
	if err := explainScan(dc, 0); err != nil {
		t.Fatal(err)
	}
	if fs := followsFor("acme/web"); len(fs) != 1 || fs[0].FromPR != 17 {
		t.Fatalf("must follow: %+v", fs)
	}
}

// The nightly model pass: Go accepts what it can check (a contract note citing both sides, a cross-repo rule naming
// code), refuses the rest, and asks an admin about every link change: prism never changes a link by itself.
func TestExplainModelOps(t *testing.T) {
	h := explainEnv(t, nil)
	testLinks(t, "acme/web", RepoLink{Repo: "acme/api", Note: "orders"})
	var admin, iface, pkg int64
	dbScan(`SELECT id FROM repo_edges WHERE kind = 'admin'`, nil, &admin)
	dbExec(`UPDATE repo_edges SET stale_nights = 1, stale_reason = 'no call found' WHERE id = $1`, admin)
	if err := dbScan(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, created_by) VALUES ('acme/web', 'acme/api', 'interface', 'active', 'prism') RETURNING id`, nil, &iface); err != nil {
		t.Fatal(err)
	}
	if err := dbScan(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, created_by, stale_nights) VALUES ('acme/web', 'acme/api', 'package', 'active', 'prism', 3) RETURNING id`, nil, &pkg); err != nil {
		t.Fatal(err)
	}
	both := `[{"repo":"acme/api","path":"routes.go","line":10},{"repo":"acme/web","path":"src/client.ts","line":5}]`
	id := func(n int64) string { return strconv.FormatInt(n, 10) }
	ops := `[
		{"op":"CONFIRM_EDGE","edge_id":` + id(iface) + `,"contract":"` + "`POST /v1/orders` and `create` must agree on the body." + `","cites":` + both + `,"reason":"r"},
		{"op":"CONFIRM_EDGE","edge_id":` + id(iface) + `,"contract":"again","cites":` + both + `,"reason":"r"},
		{"op":"CONFIRM_EDGE","edge_id":` + id(admin) + `,"contract":"one side","cites":[{"repo":"acme/api","path":"routes.go","line":10}],"reason":"r"},
		{"op":"CONFIRM_EDGE","edge_id":99999,"contract":"x","cites":` + both + `,"reason":"r"},
		{"op":"CONFIRM_EDGE","edge_id":` + id(pkg) + `,"contract":"` + "`ghostFunc` must match" + `","cites":` + both + `,"reason":"r"},
		{"op":"STALE_EDGE","edge_id":` + id(iface) + `,"reason":"gone"},
		{"op":"STALE_EDGE","edge_id":` + id(pkg) + `,"reason":"the package moved"},
		{"op":"STALE_EDGE","edge_id":` + id(admin) + `,"reason":"web calls billing now"},
		{"op":"PROPOSE_EDGE","from":"acme/web","to":"acme/api","keys":["POST /v1/orders"],"reason":"r"},
		{"op":"CROSS_REPO_RULE","from":"acme/api","to":"acme/web","rule":"` + "Changing `POST /v1/orders` in acme/api needs `create` in acme/web updated." + `","cites":[{"repo":"acme/api","path":"routes.go","line":10}],"reason":"they change together"},
		{"op":"CROSS_REPO_RULE","from":"acme/api","to":"acme/web","rule":"Keep things in sync.","cites":[{"repo":"acme/api","path":"routes.go","line":10}],"reason":"r"},
		{"op":"CROSS_REPO_RULE","from":"acme/api","to":"acme/web","rule":"` + "`createOrder` needs `create`" + `","cites":[{"repo":"acme/billing","path":"x.go","line":1}],"reason":"r"},
		{"op":"CROSS_REPO_RULE","from":"acme/api","to":"acme/web","rule":"` + "`createOrder` must match `create`" + `","cites":[{"repo":"acme/api","path":"routes.go","line":99}],"reason":"r"},
		{"op":"KEEP","edge_id":` + id(admin) + `,"reason":"fine"}]`
	runs := stubExplainModel(t, 0.1, ops)
	dc := newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	if err := dreamPasses["explain"].Run(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	if len(*runs) != 1 || len((*runs)[0].AddDirs) != 1 || (*runs)[0].Tools != nil || !strings.Contains((*runs)[0].Prompt, "acme/web") || (*runs)[0].Stats.Pass != "dream:explain" {
		t.Fatalf("model runs: %+v", *runs)
	}
	var contract string
	dbScan(`SELECT contract FROM repo_edges WHERE id = $1`, []any{iface}, &contract)
	if contract != "" || len(edgeVersions(iface)) != 0 {
		t.Fatalf("a contract note written on its own: %q, versions %+v", contract, edgeVersions(iface))
	}
	for _, l := range []int64{pkg, admin} {
		if e, _ := edgeByID(l); e.Status != "active" || len(edgeVersions(l)) != 0 {
			t.Fatalf("a link changed on its own: %+v", e)
		}
	}
	var refused []string
	for _, r := range dc.Section.Refused {
		refused = append(refused, r.Why)
	}
	want := []string{"the same operation twice", "cites only one side", "no such link", "`ghostFunc`", "still find this link", "already linked", "names no code", "not one of the two", "no interface or symbol"}
	for _, w := range want {
		if !strings.Contains(strings.Join(refused, "\n"), w) {
			t.Errorf("not refused: %q in %q", w, refused)
		}
	}
	if len(refused) != len(want) {
		t.Errorf("refused %d: %q", len(refused), refused)
	}
	q := dc.Queued()["acme/api"]
	if len(q) != 4 || q[0].Op != "explain-contract" || q[0].Data["edge"] != id(iface) || !strings.Contains(q[0].Why, "interface link (link "+id(iface)+")") || q[1].Op != "explain-stale" || q[1].Key != "explain:stale:"+id(pkg) ||
		q[2].Key != "explain:stale:"+id(admin) || q[3].Op != "explain-rule" || q[3].Data["to"] != "acme/web" {
		t.Fatalf("asked: %+v", q)
	}
	if dc.Section.CostUSD != 0.1 || dc.Section.Counts["asked"] != 4 || dc.Section.Counts["confirmed"] != 1 {
		t.Fatalf("section: %+v", dc.Section)
	}
	// unchanged since: the model isn't asked again
	dc2 := newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "nightly"})
	if err := dreamPasses["explain"].Run(context.Background(), dc2); err != nil || len(*runs) != 1 || dc2.Section.Counts["unchanged"] != 1 {
		t.Fatalf("ran again: %v %d %+v", err, len(*runs), dc2.Section.Counts)
	}
	// an admin keeps the rule and the stale link: reviews read the rule; the link goes to suggested, and Undo brings it back
	for _, c := range q {
		if err := applyDreamChange("acme", "api", c, "nightly dreaming", "ann@x.com"); err != nil {
			t.Fatal(err)
		}
	}
	if e, _ := edgeByID(admin); e.Status != "suggested" {
		t.Fatalf("kept stale: %+v", e)
	}
	dbScan(`SELECT contract FROM repo_edges WHERE id = $1`, []any{iface}, &contract)
	if contract != "`POST /v1/orders` and `create` must agree on the body." || len(edgeVersions(iface)) != 1 {
		t.Fatalf("kept contract %q, versions %+v", contract, edgeVersions(iface))
	}
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "POST", "/api/edges/"+id(admin)+"/restore", "", tok); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	if e, _ := edgeByID(admin); e.Status != "active" || len(edgeVersions(admin)) != 0 {
		t.Fatalf("restored: %+v", e)
	}
	if w := do(t, h, "POST", "/api/edges/"+id(admin)+"/restore", "", tok); w.Code != 404 {
		t.Fatalf("nothing left to undo: %d", w.Code)
	}
	rel := relatedOf("acme", "web")
	if len(rel) != 1 || len(rel[0].Rules) != 1 || rel[0].Contract != contract {
		t.Fatalf("related: %+v", rel)
	}
	if s := renderRelated("", rel); !strings.Contains(s, "Cross-repo rule: acme/api → acme/web: Changing `POST /v1/orders`") || !strings.Contains(s, "checked by prism against both sides' code: `POST /v1/orders`") {
		t.Fatalf("prompt: %s", s)
	}
	var ex struct {
		Contract string   `json:"contract"`
		Rules    []string `json:"rules"`
	}
	if w := do(t, h, "GET", "/api/edges/"+id(iface)+"/explain", "", tok); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &ex) != nil || ex.Contract != contract || len(ex.Rules) != 1 {
		t.Fatalf("edge explain: %d %s", w.Code, w.Body)
	}
	// a rule like a kept one is not asked again
	dbExec(`UPDATE graph_state SET head = 'moved' WHERE repo = 'acme/web'`)
	dc3 := newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "nightly"})
	if err := dreamPasses["explain"].Run(context.Background(), dc3); err != nil || !strings.Contains(refusals(dc3), "already kept") {
		t.Fatalf("duplicate rule: %v %s", err, refusals(dc3))
	}
}

func refusals(dc *dreamCtx) string {
	var b strings.Builder
	for _, r := range dc.Section.Refused {
		b.WriteString(r.Why + "\n")
	}
	return b.String()
}

// Two repositories that changed together with no link: the model may propose one; the admin who keeps it makes an
// admin link, and Undo takes it away again.
func TestExplainProposeLink(t *testing.T) {
	explainEnv(t, nil)
	k, _ := json.Marshal([]followKey{{Kind: "http_route", Key: "POST /v1/orders", Use: "POST /v1/orders", UseAt: "src/client.ts:5", How: "changed"}})
	var co int64
	if err := dbScan(`INSERT INTO edge_cochanges (kind, from_repo, from_pr, to_repo, to_pr, keys, status) VALUES ('pair', 'acme/api', 12, 'acme/web', 40, $1, 'followed') RETURNING id`, []any{k}, &co); err != nil {
		t.Fatal(err)
	}
	c := strconv.FormatInt(co, 10)
	stubExplainModel(t, 0.05, `[
		{"op":"PROPOSE_EDGE","from":"acme/web","to":"acme/api","keys":["POST /v1/orders"],"cochange_ids":[`+c+`],"contract":"`+"web calls `POST /v1/orders`"+`","reason":"r"},
		{"op":"PROPOSE_EDGE","from":"acme/api","to":"acme/web","keys":["GET /v1/nothing"],"cochange_ids":[`+c+`],"reason":"r2"},
		{"op":"PROPOSE_EDGE","from":"acme/web","to":"acme/billing","keys":["POST /v1/orders"],"cochange_ids":[`+c+`],"reason":"r3"}]`)
	dc := newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "nightly"})
	if err := dreamPasses["explain"].Run(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	q := dc.Queued()["acme/web"]
	if len(q) != 1 || q[0].Op != "explain-link" || q[0].Data["from"] != "acme/web" || !strings.Contains(strings.Join(q[0].Proof, " "), "acme/api#12 + acme/web#40") {
		t.Fatalf("asked: %+v (refused %s)", dc.Queued(), refusals(dc))
	}
	if r := refusals(dc); !strings.Contains(r, "not an interface where these two repositories meet") || !strings.Contains(r, "between the two repositories") {
		t.Fatalf("refused: %s", r)
	}
	if err := applyDreamChange("acme", "web", q[0], "nightly dreaming", "ann@x.com"); err != nil {
		t.Fatal(err)
	}
	l, ok := linkOn("acme/web", "acme/api")
	if !ok || l.Kind != "admin" || l.Note != "web calls `POST /v1/orders`" {
		t.Fatalf("link: %+v %v", l, ok)
	}
	if err := applyDreamChange("acme", "web", q[0], "nightly dreaming", "ann@x.com"); err == nil {
		t.Fatal("kept twice")
	}
	if err := restoreEdge(l.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := linkOn("acme/web", "acme/api"); ok {
		t.Fatal("undo left the link")
	}
}

// The money caps: once the repository's budget is spent, the pairs left carry over (no mark saved for them) and the
// repository goes first next night. A dry run changes nothing and asks nobody.
func TestExplainMoneyAndDry(t *testing.T) {
	explainEnv(t, nil)
	testLinks(t, "acme/web", RepoLink{Repo: "acme/api"})
	testLinks(t, "acme/billing", RepoLink{Repo: "acme/api"})
	var iface int64
	dbScan(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, created_by, strength) VALUES ('acme/web', 'acme/api', 'interface', 'active', 'prism', 5) RETURNING id`, nil, &iface)
	both := `[{"repo":"acme/api","path":"routes.go","line":10},{"repo":"acme/web","path":"src/client.ts","line":5}]`
	runs := stubExplainModel(t, 0.1, `[{"op":"CONFIRM_EDGE","edge_id":`+strconv.FormatInt(iface, 10)+`,"contract":"`+"`POST /v1/orders` must match"+`","cites":`+both+`,"reason":"r"},
		{"op":"CROSS_REPO_RULE","from":"acme/api","to":"acme/web","rule":"`+"Changing `POST /v1/orders` needs `create`"+`","cites":`+both+`,"reason":"r"}]`)
	// dry: the model reads, nothing is written or asked
	dry := newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "admin", Dry: true})
	if err := dreamPasses["explain"].Run(context.Background(), dry); err != nil {
		t.Fatal(err)
	}
	var contract string
	dbScan(`SELECT contract FROM repo_edges WHERE id = $1`, []any{iface}, &contract)
	if contract != "" || len(edgeVersions(iface)) != 0 || len(dry.Queued()) != 0 || len(loadDreamState().Seen) != 0 || len(*runs) != 2 {
		t.Fatalf("dry run wrote: %q %v %v %d", contract, dry.Queued(), loadDreamState().Seen, len(*runs))
	}
	updateSettings(func(s *Settings) { s.Dream.RepoBudgetUSD = 0.1 })
	*runs = nil
	res := runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["explain"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	sec := loadDreamLast("acme/api").Sections["explain"]
	if len(*runs) != 1 || sec == nil || sec.Carried == "" || sec.Error != "" || res.ran != 1 {
		t.Fatalf("money: %d runs, %+v", len(*runs), sec)
	}
	st := loadDreamState()
	if len(st.Carry) != 1 || st.Carry[0] != "acme/api" || st.Seen[markKey("acme/api", "explain")] != "" {
		t.Fatalf("carry: %+v", st)
	}
	marks := 0
	for k := range st.Seen {
		if strings.Contains(k, "|") {
			marks++
		}
	}
	if marks != 1 {
		t.Fatalf("pair marks: %+v", st.Seen)
	}
	// the proposals of the pair that ran are posted with the run: its contract note and its rule
	if ms := loadLearnChat("acme", "api"); len(ms) != 1 || ms[0].Proposal == nil || len(ms[0].Proposal.Changes) != 2 ||
		ms[0].Proposal.Changes[0].Op != "explain-contract" || ms[0].Proposal.Changes[1].Op != "explain-rule" {
		t.Fatalf("posted: %+v", ms)
	}
	// the on-merge part never calls a model
	dc := newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "merge", By: "merge of #3"})
	dc.goOnly = true
	if err := dc.Model(context.Background(), ModelRun{}, nil); err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("model on merge: %v", err)
	}
}

// A pair whose other side can't be checked out isn't read by the model and isn't marked done: the switch's digest
// says "run again" until it is.
func TestExplainNoCheckout(t *testing.T) {
	explainEnv(t, nil)
	testLinks(t, "acme/web", RepoLink{Repo: "acme/api"})
	runs := stubExplainModel(t, 0.1, `[]`)
	dreamTree = func(o, n string) (string, string, error) {
		if n == "web" {
			return "", "", errors.New("acme/web is too large for an automatic checkout")
		}
		return t.TempDir(), "abc1234", nil
	}
	dc := newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "nightly"})
	if err := dreamPasses["explain"].Run(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	if len(*runs) != 0 || !strings.Contains(refusals(dc), "too large") || dreamExplainDigest(dc) != "" {
		t.Fatalf("no checkout: %d runs, %s, digest %q", len(*runs), refusals(dc), dreamExplainDigest(dc))
	}
	dreamTree = func(o, n string) (string, string, error) { return t.TempDir(), "abc1234", nil }
	dc = newDreamCtx("acme", "api", dreamPasses["explain"], dreamRun{Trigger: "nightly"})
	if err := dreamPasses["explain"].Run(context.Background(), dc); err != nil || len(*runs) != 1 || dreamExplainDigest(dc) == "" {
		t.Fatalf("then read: %v %d %q", err, len(*runs), dreamExplainDigest(dc))
	}
}

// Removing a link in Settings (or with the map's Remove link, which saves the same way) is backed up first and
// audited with what it was, so Undo puts it back; a changed note is backed up too.
func TestRemovedLinkIsUndoable(t *testing.T) {
	hookEnv(t)
	testLinks(t, "acme/api", RepoLink{Repo: "acme/worker", Note: "jobs"})
	es := queryEdges(`WHERE lower(from_repo) = 'acme/api'`)
	if len(es) != 1 {
		t.Fatalf("edges: %+v", es)
	}
	id := es[0].ID
	testLinks(t, "acme/api", RepoLink{Repo: "acme/worker", Note: "background jobs"})
	if err := setLinks("acme/api", []RepoLink{}, "admin@acme.test"); err != nil {
		t.Fatal(err)
	}
	if _, ok := edgeByID(id); ok {
		t.Fatal("not removed")
	}
	var n int
	dbScan(`SELECT count(*) FROM audit_log WHERE action = 'edge.remove' AND target = $1`, []any{strconv.FormatInt(id, 10)}, &n)
	if n != 1 {
		t.Fatalf("audit rows for the removal: %d", n)
	}
	if err := restoreEdge(id); err != nil {
		t.Fatal(err)
	}
	if e, ok := edgeByID(id); !ok || e.Note != "background jobs" || e.Status != "active" {
		t.Fatalf("after Undo: %+v %v", e, ok)
	}
	if err := restoreEdge(id); err != nil { // and the note change before it
		t.Fatal(err)
	}
	if e, _ := edgeByID(id); e.Note != "jobs" {
		t.Fatalf("after the second Undo: %+v", e)
	}
}
