package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// linksEnv: acme/api and acme/web listed, both with a fresh code graph; web subscribes to a topic api publishes.
func linksEnv(t *testing.T) (http.Handler, map[string]string) {
	t.Helper()
	hh, _, _ := hookEnv(t)
	updateSettings(func(s *Settings) { s.Repos = append(s.Repos, RepoCfg{Repo: "acme/web"}) })
	for _, q := range []string{
		`INSERT INTO graph_state (repo, head, built_at) VALUES ('acme/api', 'aaaa1111', now()), ('acme/web', 'bbbb2222', now())`,
		`INSERT INTO code_ifaces (repo, kind, key, path, line) VALUES ('acme/api', 'topic_pub', 'user.created', 'events/pub.go', 4),
			('acme/web', 'topic_sub', 'user.created', 'src/sub.ts', 9)`,
	} {
		if err := dbExec(q); err != nil {
			t.Fatal(err)
		}
	}
	old := runModel // the links check never calls a model
	t.Cleanup(func() { runModel = old })
	runModel = func(context.Context, ModelRun, any) error { t.Error("the links check called a model"); return nil }
	return hh, map[string]string{"X-Token": "tok"}
}

func edgeID(t *testing.T, sql string, args ...any) int64 {
	t.Helper()
	var id int64
	if err := dbScan(sql+` RETURNING id`, args, &id); err != nil {
		t.Fatal(err)
	}
	return id
}

func flagOf(t *testing.T, repo string, id int64) EdgeFlag {
	t.Helper()
	for _, f := range edgeFlags(repo) {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("edge %d is gone", id)
	return EdgeFlag{}
}

func runLinks(t *testing.T, trigger string, dry bool) *dreamCtx {
	t.Helper()
	dc := newDreamCtx("acme", "api", dreamPasses["links"], dreamRun{Trigger: trigger, Dry: dry})
	f := dc.Pass.Run
	if trigger == "merge" {
		dc.goOnly = true
		f = dc.Pass.OnMerge
	}
	if err := f(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	return dc
}

// An interface edge whose code no longer meets is flagged (a night counted only at night), reviews read it last with
// a warning, and it clears when the code meets again. A dry run and a graph that isn't fresh change nothing.
func TestDreamLinksInterfaceStale(t *testing.T) {
	linksEnv(t)
	// acme/other subscribes to another of api's topics
	updateSettings(func(s *Settings) { s.Repos = append(s.Repos, RepoCfg{Repo: "acme/other"}) })
	dbExec(`INSERT INTO graph_state (repo, head, built_at) VALUES ('acme/other', 'cccc3333', now())`)
	dbExec(`INSERT INTO code_ifaces (repo, kind, key, path, line) VALUES ('acme/api', 'topic_pub', 'order.paid', 'events/pub.go', 8),
		('acme/other', 'topic_sub', 'order.paid', 'sub.py', 3)`)
	id := edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status, note) VALUES ('acme/web', 'acme/api', 'interface', 'active', 'subscribes to user.created')`)
	other := edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/other', 'acme/api', 'interface', 'active')`)
	if dc := runLinks(t, "nightly", false); dc.Section.Counts["flagged"] != 0 || dc.Section.Counts["checked"] != 2 {
		t.Fatalf("matching code flagged: %+v", dc.Section)
	}
	strengths := func() { // web outranks other, unless it is stale
		dbExec(`UPDATE repo_edges SET strength = CASE WHEN id = $1 THEN 99 ELSE 1 END, updated_at = now()`, id)
	}
	strengths()
	if rel := relatedOf("acme", "api"); len(rel) != 2 || rel[0].Repo != "acme/web" {
		t.Fatalf("related: %+v", rel)
	}
	// web's publisher is gone
	dbExec(`DELETE FROM code_ifaces WHERE repo = 'acme/api' AND key = 'user.created'`)
	if dc := runLinks(t, "nightly", true); dc.Section.Counts["flagged"] != 1 || flagOf(t, "acme/api", id).StaleSince != nil {
		t.Fatalf("a dry run flagged: %+v %+v", dc.Section, flagOf(t, "acme/api", id))
	}
	dc := runLinks(t, "nightly", false)
	f := flagOf(t, "acme/api", id)
	if f.StaleNights != 1 || f.StaleSince == nil || !strings.Contains(f.StaleReason, "no longer finds this coupling") || dc.Section.Counts["flagged"] != 1 {
		t.Fatalf("flag: %+v, section %+v", f, dc.Section)
	}
	it := dc.Section.Items[len(dc.Section.Items)-1]
	if it.Kind != "flagged" || len(it.Proof) != 2 || !strings.Contains(it.Proof[0], "aaaa1111") {
		t.Fatalf("item: %+v", it)
	}
	runLinks(t, "merge", false) // a merge flags without counting a night
	if f := flagOf(t, "acme/api", id); f.StaleNights != 1 {
		t.Fatalf("a merge counted a night: %+v", f)
	}
	if e, _ := edgeByID(id); e.Status != "active" || e.Kind != "interface" || flagOf(t, "acme/api", other).StaleSince != nil {
		t.Fatalf("the link was changed: %+v", e)
	}
	// reviews read it last, and the prompt says since when it wasn't found
	strengths()
	rel := relatedOf("acme", "api")
	if len(rel) != 2 || rel[1].Repo != "acme/web" || rel[1].StaleSince == nil || rel[0].StaleSince != nil {
		t.Fatalf("stale last: %+v", rel)
	}
	if p := renderRelated("acme/api", rel); !strings.Contains(p, "prism has not found this coupling in code since "+rel[1].StaleSince.Format("2006-01-02")+"; check before relying on it") {
		t.Fatalf("prompt:\n%s", p)
	}
	if m := repoMap(); !strings.Contains(fmt.Sprint(m.Edges), "no longer finds") {
		t.Fatalf("map: %+v", m.Edges)
	}
	// a graph that isn't fresh: unknown, the flag stays as it is
	dbExec(`UPDATE graph_state SET partial = true WHERE repo = 'acme/web'`)
	dbExec(`INSERT INTO code_ifaces (repo, kind, key, path, line) VALUES ('acme/api', 'topic_pub', 'user.created', 'events/pub.go', 4)`)
	if dc := runLinks(t, "nightly", false); dc.Section.Counts["unknown"] != 1 || flagOf(t, "acme/api", id).StaleNights != 1 {
		t.Fatalf("unknown: %+v %+v", dc.Section.Counts, flagOf(t, "acme/api", id))
	}
	// fresh again, and the code meets: cleared
	dbExec(`UPDATE graph_state SET partial = false`)
	if dc := runLinks(t, "nightly", false); dc.Section.Counts["cleared"] != 1 {
		t.Fatalf("not cleared: %+v", dc.Section)
	}
	if f := flagOf(t, "acme/api", id); f.StaleNights != 0 || f.StaleSince != nil {
		t.Fatalf("flag left: %+v", f)
	}
}

// A link to a repository no longer listed is flagged and left out of reviews; GitHub is asked its name at most once
// a week, and a rename or a repository GitHub can't find becomes an admin proposal, applied only when kept.
func TestDreamLinksRenamedAndRemoved(t *testing.T) {
	h, tok := linksEnv(t)
	renamed := edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status, note) VALUES ('acme/api', 'acme/old', 'admin', 'active', 'keep the schema in sync')`)
	gone := edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/gone', 'acme/api', 'learned', 'active')`)
	lib := edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/api', 'acme/lib', 'admin', 'active')`) // an admin may link a repository not listed
	asked := map[string]int{}
	old := ghRepoName
	t.Cleanup(func() { ghRepoName = old })
	ghRepoName = func(o, n string) (string, error) {
		asked[o+"/"+n]++
		switch n {
		case "old":
			return "acme/new", nil
		case "gone":
			return "", &APIError{404, "Not Found"}
		}
		return o + "/" + n, nil
	}
	if rel := relatedOf("acme", "api"); len(rel) != 2 || rel[0].Repo != "acme/lib" || rel[1].Repo != "acme/old" {
		t.Fatalf("a learned link to a repository no longer listed is read across: %+v", rel)
	}
	updateSettings(func(s *Settings) { s.Dream.RepoBudgetUSD = 0.01 }) // no model: a tiny budget stops nothing
	res := runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["links"]}}, dreamRun{Trigger: "nightly", Night: "2026-12-20"})
	sec := loadDreamLast("acme/api").Sections["links"]
	if res.ran != 1 || sec == nil || sec.Counts["flagged"] != 2 || sec.Counts["checked"] != 3 || sec.Error != "" || sec.CostUSD != 0 || sec.Carried != "" {
		t.Fatalf("section: %+v", sec)
	}
	if f := flagOf(t, "acme/api", renamed); !strings.Contains(f.StaleReason, "now acme/new") {
		t.Fatalf("renamed: %+v", f)
	}
	if f := flagOf(t, "acme/api", gone); !strings.Contains(f.StaleReason, "no longer listed in prism; GitHub can't find acme/gone") {
		t.Fatalf("gone: %+v", f)
	}
	if f := flagOf(t, "acme/api", lib); f.StaleSince != nil || asked["acme/lib"] != 1 {
		t.Fatalf("an admin's link to a repository not listed was flagged: %+v", f)
	}
	ms := loadLearnChat("acme", "api")
	if len(ms) != 1 || ms[0].Proposal == nil || len(ms[0].Proposal.Changes) != 2 {
		t.Fatalf("proposals: %+v", ms)
	}
	ops := map[string]int{}
	for i, c := range ms[0].Proposal.Changes {
		ops[c.Op] = i
	}
	// the next night within a week: GitHub isn't asked again, and nothing is asked twice
	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["links"]}}, dreamRun{Trigger: "nightly", Night: "2026-12-21"})
	if asked["acme/old"] != 1 || asked["acme/gone"] != 1 || asked["acme/lib"] != 1 || len(loadLearnChat("acme", "api")[0].Proposal.Changes) != 2 {
		t.Fatalf("asked %v, proposals %+v", asked, loadLearnChat("acme", "api")[0].Proposal.Changes)
	}
	if f := flagOf(t, "acme/api", renamed); f.StaleNights != 2 {
		t.Fatalf("nights: %+v", f)
	}
	// the admin keeps the repoint: the link now names the new repository, its flag cleared
	id := ms[0].ID
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+id, fmt.Sprintf(`{"action":"apply","changes":[{"i":%d}]}`, ops["repoint"]), tok); w.Code != 200 {
		t.Fatalf("keep repoint: %d %s", w.Code, w.Body)
	}
	if e, ok := edgeByID(renamed); !ok || e.To != "acme/new" || e.From != "acme/api" || e.StaleSince != nil || e.Note != "keep the schema in sync" {
		t.Fatalf("repointed: %+v", e)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+id, fmt.Sprintf(`{"action":"apply","changes":[{"i":%d}]}`, ops["unlink"]), tok); w.Code != 200 {
		t.Fatalf("keep unlink: %d %s", w.Code, w.Body)
	}
	if _, ok := edgeByID(gone); ok {
		t.Fatal("the admin's unlink was not applied")
	}
}

// A learned link with nothing in 180 days to show the repositories still depend on each other is flagged and
// proposed for removal; a verified cross-repo finding or a paired pull request keeps it. links_seen loses pull
// requests merged more than 180 days ago.
func TestDreamLinksLearned(t *testing.T) {
	linksEnv(t)
	dbExec(`DELETE FROM code_ifaces`) // no interface match
	old := time.Now().Add(-200 * 24 * time.Hour)
	id := edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status, created_at) VALUES ('acme/api', 'acme/web', 'learned', 'active', $1)`, old)
	young := edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/web', 'acme/api', 'learned', 'active')`)
	dc := runLinks(t, "nightly", false)
	q := dc.Queued()["acme/api"]
	if len(q) != 1 || q[0].Op != "unlink" || q[0].Data["edge"] != fmt.Sprint(id) || !strings.HasPrefix(q[0].Key, "links:unlink:") {
		t.Fatalf("queued: %+v", q)
	}
	if f := flagOf(t, "acme/api", id); f.StaleSince == nil || flagOf(t, "acme/api", young).StaleSince != nil {
		t.Fatalf("flags: %+v", edgeFlags("acme/api"))
	}
	if e, ok := edgeByID(id); !ok || e.Status != "active" {
		t.Fatal("a learned link was removed without an admin")
	}
	// the evidence couldn't be read (a failed or timed-out query): not "nothing found", so nothing more is flagged or
	// proposed
	oldEv := learnedEvidence
	learnedEvidence = func(string, string, time.Time, map[[3]string][]EdgeEvidence) (string, error) {
		return "", errors.New("canceling statement due to statement timeout")
	}
	nights := flagOf(t, "acme/api", id).StaleNights
	dc = runLinks(t, "nightly", false)
	learnedEvidence = oldEv
	if len(dc.Queued()) != 0 || dc.Section.Counts["unknown"] != 1 || flagOf(t, "acme/api", id).StaleNights != nights {
		t.Fatalf("a failed query counted as no evidence: %+v %+v", dc.Section, dc.Queued())
	}
	// a verified finding of a review of a PR merged into main crossed into web: kept, flag cleared
	review := func(id, repo string, num int, doc string, merged time.Time) {
		t.Helper()
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO reviews (id, repo, number, status, created_at, card, doc, repo_name, title) VALUES ($1, lower($2), $3, 'done', now(), '{}', $4, $2, 'x')`, []any{id, repo, num, doc}},
			{`INSERT INTO pull_requests (repo, number, merged_at, settled_at, into_main) VALUES (lower($1), $2, $3, $3, true)`, []any{repo, num, merged}},
		} {
			if err := dbExec(q.sql, q.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	review("r1", "acme/api", 4, `{"findings":[{"status":"refuted","repo":"acme/web"},{"status":"verified","flow":{"source":{"path":"a"},"hops":[{"repo":"Acme/Web"}],"sink":{"path":"b"}}}]}`, time.Now().Add(-24*time.Hour))
	if ev, _ := learnedEvidence("acme/api", "acme/web", time.Now().Add(-linkWindow), nil); !strings.Contains(ev, "acme/api#4") {
		t.Fatalf("finding evidence: %q", ev)
	}
	if dc := runLinks(t, "nightly", false); dc.Section.Counts["cleared"] != 1 || len(dc.Queued()) != 0 {
		t.Fatalf("kept: %+v %+v", dc.Section, dc.Queued())
	}
	// an old finding, or one in an unmerged PR, doesn't count; a paired pull request does
	dbExec(`UPDATE pull_requests SET merged_at = $1, settled_at = $1`, old)
	if ev, _ := learnedEvidence("acme/api", "acme/web", time.Now().Add(-linkWindow), nil); ev != "" {
		t.Fatalf("old evidence counted: %q", ev)
	}
	review("r2", "acme/api", 5, `{"pr":{"head_ref":"feat/signup-v2"}}`, time.Now().Add(-3*24*time.Hour))
	review("r3", "acme/web", 6, `{"pr":{"head_ref":"feat/signup-v2"}}`, time.Now().Add(-24*time.Hour))
	if ev, _ := learnedEvidence("acme/api", "acme/web", time.Now().Add(-linkWindow), nil); !strings.Contains(ev, "paired pull requests acme/api#5 and acme/web#6") {
		t.Fatalf("paired evidence: %q", ev)
	}
	review("r4", "acme/web", 7, `{"pr":{"head_ref":"other"}}`, time.Now().Add(-30*24*time.Hour)) // 4 weeks apart from #5: no pair
	dbExec(`DELETE FROM reviews WHERE id = 'r3'`)
	if ev, _ := learnedEvidence("acme/api", "acme/web", time.Now().Add(-linkWindow), nil); ev != "" {
		t.Fatalf("unpaired counted: %q", ev)
	}
	// links_seen: a pull request merged more than 180 days ago no longer counts
	putConfig("links_seen", linkSeen{PRs: map[string][]string{"acme/api|acme/web": {"acme/api#4", "acme/api#5", "acme/api#99"}, "acme/x|acme/y": {"acme/x#1"}}})
	dc = runLinks(t, "nightly", false)
	var seen linkSeen
	getConfig("links_seen", &seen)
	if got := fmt.Sprint(seen.PRs); got != "map[acme/api|acme/web:[acme/api#5 acme/api#99] acme/x|acme/y:[acme/x#1]]" || dc.Section.Counts["evidence dropped"] != 1 {
		t.Fatalf("links_seen: %s, %+v", got, dc.Section.Counts)
	}
}

// The checks Go makes before applying what an admin kept: the link must still be the one asked about.
func TestDreamLinksApplyChecks(t *testing.T) {
	linksEnv(t)
	id := edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/api', 'acme/old', 'admin', 'active')`)
	dup := edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/api', 'acme/dup', 'admin', 'active')`)
	edgeID(t, `INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/api', 'acme/web', 'admin', 'active')`)
	for _, c := range []struct {
		data map[string]string
		want string
	}{
		{map[string]string{"edge": "x"}, "names no link"},
		{map[string]string{"edge": "999999"}, "gone"},
		{map[string]string{"edge": fmt.Sprint(id), "old": "acme/else", "new": "acme/new"}, "changed since"},
		{map[string]string{"edge": fmt.Sprint(id), "old": "acme/old", "new": "not a repo"}, "names no repository"},
		{map[string]string{"edge": fmt.Sprint(id), "old": "acme/old", "new": "acme/api"}, "itself"},
	} {
		if err := applyRepoint("acme", "api", RuleChange{Op: "repoint", Data: c.data}, "you"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%v: %v", c.data, err)
		}
	}
	if err := applyUnlink("acme", "api", RuleChange{Op: "unlink", Data: map[string]string{"edge": fmt.Sprint(id), "kind": "learned"}}, "you"); err == nil {
		t.Fatal("unlinked a link whose kind changed")
	}
	// a link of the same kind already joins the new pair: the old one is removed, not doubled
	if err := applyRepoint("acme", "api", RuleChange{Op: "repoint", Data: map[string]string{"edge": fmt.Sprint(dup), "old": "acme/dup", "new": "acme/web"}}, "you"); err != nil {
		t.Fatal(err)
	}
	if _, ok := edgeByID(dup); ok || len(edgesOf("acme/web")) != 1 {
		t.Fatalf("edges: %+v", edgesOf("acme/api"))
	}
	// an unlisted repository's own run changes nothing
	dc := newDreamCtx("acme", "nobody", dreamPasses["links"], dreamRun{Trigger: "nightly"})
	if err := dreamLinksRun(context.Background(), dc); err != nil || !strings.Contains(dc.Section.Summary, "Not listed") {
		t.Fatalf("unlisted: %v %+v", err, dc.Section)
	}
	b, _ := json.Marshal(linksOf("acme/api"))
	if strings.Contains(string(b), "stale_since") {
		t.Fatalf("links: %s", b)
	}
}
