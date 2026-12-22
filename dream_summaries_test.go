package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	sumOldHead = "aaaaaaa1111111111111111111111111111111111"
	sumNewHead = "bbbbbbb2222222222222222222222222222222222"
)

// summariesEnv: acme/api listed, described 10 days ago at sumOldHead (its role is that summary, as indexing writes
// it), a code graph at sumNewHead, a checkout of the main branch with api/server.go and web/, and a model stub that
// answers model (and records each run).
func summariesEnv(t *testing.T, model string) (*[]ModelRun, http.Handler) {
	t.Helper()
	h, _, _ := hookEnv(t)
	tree := t.TempDir()
	os.MkdirAll(filepath.Join(tree, "api"), 0o755)
	os.MkdirAll(filepath.Join(tree, "web"), 0o755)
	os.WriteFile(filepath.Join(tree, "api", "server.go"), []byte("package api\n"), 0o644)
	oldT, oldM := dreamTree, runModel
	t.Cleanup(func() { dreamTree, runModel = oldT, oldM })
	dreamTree = func(o, n string) (string, string, error) { return tree, sumNewHead, nil }
	var runs []ModelRun
	runModel = func(_ context.Context, r ModelRun, out any) error {
		runs = append(runs, r)
		r.Stats.CostUSD = 0.3
		return json.Unmarshal([]byte(model), out)
	}
	old := &RepoIndex{Repo: "acme/api", Head: sumOldHead, IndexedAt: time.Now().Add(-10 * 24 * time.Hour).Format(time.RFC3339), By: "ann",
		Summary: "Old summary.", Stack: []string{"Go"}, Modules: []IndexModule{{Name: "api", Path: "api", Purpose: "the HTTP API", Uses: []string{}}, {Name: "jobs", Path: "jobs", Purpose: "cron", Uses: []string{}}},
		Exposes: []IndexIface{}, Calls: []IndexCall{}}
	if err := putRepoJSON("acme/api", "index", old); err != nil {
		t.Fatal(err)
	}
	updateSettings(func(s *Settings) { s.Repos[0].Role = old.Summary })
	if err := dbExec(`INSERT INTO graph_state (repo, head, built_at, mode) VALUES ('acme/api', $1, now(), 'incremental')`, sumNewHead); err != nil {
		t.Fatal(err)
	}
	return &runs, h
}

const sumGood = `{"summary":"New summary.","stack":["Go"],
	"modules":[{"name":"api","path":"api/","purpose":"the HTTP API","uses":["ghost"]},{"name":"ghost","path":"nope/","purpose":"made up","uses":[]},{"name":"web","path":"web","purpose":"the site","uses":["api"]}],
	"exposes":[{"kind":"http","name":"POST /v1/signup","path":"api/server.go:12"},{"kind":"http","name":"GET /v1/x","path":"api/missing.go"}],
	"calls":[{"target":"billing","kind":"http","path":"../../etc/passwd","repo":"","note":""}]}`

func summariesNight(t *testing.T) *DreamSection {
	t.Helper()
	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["summaries"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	sec := loadDreamLast("acme/api").Sections["summaries"]
	if sec == nil {
		t.Fatal("no section")
	}
	return sec
}

// The age-only trigger: never a first index, only when the main branch moved past the description and it is old
// enough, at most once in 12 hours, never over the monthly budget.
func TestSummaryDue(t *testing.T) {
	hookEnv(t)
	now := time.Now()
	old, young := now.Add(-10*24*time.Hour).Format(time.RFC3339), now.Add(-2*24*time.Hour).Format(time.RFC3339)
	lately, longAgo := now.Add(-time.Hour), now.Add(-48*time.Hour)
	for _, c := range []struct {
		ix   *RepoIndex
		st   *GraphState
		due  bool
		want string
	}{
		{nil, &GraphState{Head: "b"}, false, "no description yet"},
		{&RepoIndex{Head: "a", IndexedAt: old}, nil, false, "no code graph"},
		{&RepoIndex{Head: "b", IndexedAt: old}, &GraphState{Head: "b"}, false, "Up to date"},
		{&RepoIndex{Head: "a", IndexedAt: young}, &GraphState{Head: "b"}, false, "only 2 days old"},
		{&RepoIndex{Head: "a", IndexedAt: old}, &GraphState{Head: "b", DescRefreshedAt: &lately}, false, "at most once in 12 hours"},
		{&RepoIndex{Head: "a", IndexedAt: old}, &GraphState{Head: "b", DescRefreshedAt: &longAgo}, true, "written 10 days ago"},
		{&RepoIndex{IndexedAt: old}, &GraphState{Head: "b"}, true, "moved from — to b"},
	} {
		due, why := summaryDue(c.ix, c.st, now)
		if due != c.due || !strings.Contains(why, c.want) {
			t.Errorf("%+v %+v: %v %q", c.ix, c.st, due, why)
		}
	}
	updateSettings(func(s *Settings) { s.MonthlyBudget = 0.01 })
	recordSpend(1, 0, 0)
	if due, why := summaryDue(&RepoIndex{Head: "a", IndexedAt: old}, &GraphState{Head: "b"}, now); due || !strings.Contains(why, "Not refreshed (") || !strings.Contains(why, "$0.01") {
		t.Fatalf("over budget: %v %q", due, why)
	}
	// the weekly full rebuild of a partial graph
	built, failed := now.Add(-time.Hour), now.Add(-time.Hour)
	week := now.Add(-8 * 24 * time.Hour).Format(time.RFC3339)
	for _, c := range []struct {
		st   *GraphState
		last string
		due  bool
	}{
		{&GraphState{Repo: "acme/api", BuiltAt: &built}, "", false},
		{&GraphState{Repo: "acme/api", BuiltAt: &built, Partial: true}, "", true},
		{&GraphState{Repo: "acme/api", BuiltAt: &built, Partial: true}, now.Add(-24 * time.Hour).Format(time.RFC3339), false},
		{&GraphState{Repo: "acme/api", BuiltAt: &built, Partial: true}, week, true},
		{&GraphState{Repo: "acme/api", BuiltAt: &built, Partial: true, ErrorAt: &failed}, week, false},
	} {
		if due, why := graphRebuildDue(c.st, c.last, now); due != c.due {
			t.Errorf("%+v %q: %v %q", c.st, c.last, due, why)
		}
	}
}

// A night with a stubbed model: the description is refreshed through dreaming's model call, Go drops what the model
// cited that isn't on the main branch, the role follows prism's summary, and the report says what and why, with cost.
func TestSummariesRefresh(t *testing.T) {
	runs, _ := summariesEnv(t, sumGood)
	sec := summariesNight(t)
	if len(*runs) != 1 {
		t.Fatalf("model runs: %d", len(*runs))
	}
	r := (*runs)[0]
	if r.Tools != nil || r.MaxBudgetUSD > 1.5 || r.Stats.Pass != "dream:summaries" || !strings.Contains(r.Prompt, "Old summary.") ||
		!strings.Contains(r.Prompt, "You are indexing the repository acme/api") || !strings.Contains(r.Prompt, "aaaaaaa") {
		t.Fatalf("run: tools %v, budget %v, pass %q\n%s", r.Tools, r.MaxBudgetUSD, r.Stats.Pass, r.Prompt)
	}
	ix := loadIndex("acme", "api")
	var mods []string
	for _, m := range ix.Modules {
		mods = append(mods, m.Name+":"+strings.Join(m.Uses, "+"))
	}
	if ix.Summary != "New summary." || ix.Head != sumNewHead || ix.By != "prism (dreaming)" || strings.Join(mods, ",") != "api:,web:api" ||
		len(ix.Exposes) != 1 || len(ix.Calls) != 0 || ix.Stats == nil || ix.Stats.CostUSD != 0.3 {
		t.Fatalf("index: %+v", ix)
	}
	if c, _ := repoConfig("acme", "api"); c.Role != "New summary." || c.RoleLocked {
		t.Fatalf("role: %+v", c)
	}
	if sec.Counts["refreshed"] != 1 || len(sec.Refused) != 3 || sec.CostUSD != 0.3 || sec.Error != "" || !strings.Contains(sec.Summary, "moved from aaaaaaa1 to bbbbbbb2") {
		t.Fatalf("section: %+v", sec)
	}
	kinds := map[string]int{}
	for _, it := range sec.Items {
		kinds[it.Kind]++
	}
	if kinds["refreshed"] != 1 || kinds["summary"] != 1 || kinds["added"] != 2 || kinds["removed"] != 1 || !strings.Contains(sec.Items[0].Text, "$0.30") {
		t.Fatalf("items: %+v", sec.Items)
	}
	st := loadGraphState("acme/api")
	if st.DescRefreshedAt == nil || !strings.Contains(st.DescNote, "Refreshed by dreaming") || indexState("acme/api").State != "" {
		t.Fatalf("graph state %+v, index state %+v", st, indexState("acme/api"))
	}
	// the next night nothing changed: skipped by its digest, no model
	if res := runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["summaries"]}}, dreamRun{Trigger: "nightly"}); res.ran != 0 || len(*runs) != 1 {
		t.Fatalf("ran again: %d, %d runs", res.ran, len(*runs))
	}
}

// Go refuses a description with no summary, or one none of whose paths exist: the old one stays whole.
func TestSummariesRefusesBadOutput(t *testing.T) {
	for name, model := range map[string]string{
		"empty":  `{"summary":"  ","stack":[],"modules":[],"exposes":[],"calls":[]}`,
		"unread": `{"summary":"Payments.","stack":[],"modules":[{"name":"pay","path":"pay/","purpose":"x","uses":[]}],"exposes":[{"kind":"http","name":"GET /x","path":"/etc/passwd"}],"calls":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			summariesEnv(t, model)
			sec := summariesNight(t)
			if ix := loadIndex("acme", "api"); ix.Summary != "Old summary." || ix.Head != sumOldHead {
				t.Fatalf("index changed: %+v", ix)
			}
			if c, _ := repoConfig("acme", "api"); c.Role != "Old summary." {
				t.Fatalf("role: %q", c.Role)
			}
			if sec.Counts["refreshed"] != 0 || len(sec.Refused) == 0 || !strings.Contains(sec.Summary, "Not refreshed") || sec.CostUSD != 0.3 {
				t.Fatalf("section: %+v", sec)
			}
		})
	}
	if pathInTree(t.TempDir(), "../x") || pathInTree(t.TempDir(), "a/../../x") || !pathInTree(t.TempDir(), "") {
		t.Fatal("paths outside the checkout")
	}
}

// The money caps: once tonight's dreaming budget is spent no model runs, nothing changes, and the repository
// carries over to the next night.
func TestSummariesMoneyCap(t *testing.T) {
	runs, _ := summariesEnv(t, sumGood)
	updateSettings(func(s *Settings) { s.Dream.NightBudgetUSD = 1 })
	addDreamSpend(1)
	sec := summariesNight(t)
	if len(*runs) != 0 || !strings.Contains(sec.Carried, "carries over") || loadIndex("acme", "api").Summary != "Old summary." || indexState("acme/api").State != "" {
		t.Fatalf("runs %d, section %+v", len(*runs), sec)
	}
	if st := loadDreamState(); len(st.Carry) != 1 || st.Seen["acme/api#summaries"] != "" {
		t.Fatalf("state: %+v", st)
	}
	// a dry run says what it would do and changes nothing
	updateSettings(func(s *Settings) { s.Dream.NightBudgetUSD = 100 })
	dc := newDreamCtx("acme", "api", dreamPasses["summaries"], dreamRun{Trigger: "admin", Dry: true})
	if err := dreamSummariesRun(context.Background(), dc); err != nil || len(*runs) != 0 || !strings.Contains(dc.Section.Summary, "Would refresh") {
		t.Fatalf("dry: %v %+v", err, dc.Section)
	}
	// an index already running for the repository is left alone
	indexing.Lock()
	indexing.m["acme/api"] = IndexState{State: "running"}
	indexing.Unlock()
	t.Cleanup(func() { indexing.Lock(); delete(indexing.m, "acme/api"); indexing.Unlock() })
	dc = newDreamCtx("acme", "api", dreamPasses["summaries"], dreamRun{Trigger: "admin"})
	if err := dreamSummariesRun(context.Background(), dc); err != nil || len(*runs) != 0 || !strings.Contains(dc.Section.Summary, "running already") {
		t.Fatalf("while indexing: %v %+v", err, dc.Section)
	}
}

// The role lock: a role a person wrote survives every index; dreaming asks an admin instead, and keeping prism's
// words unlocks it again.
func TestSummariesRoleLock(t *testing.T) {
	runs, h := summariesEnv(t, sumGood)
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "PUT", "/api/repos/acme/api", `{"keep_index":true,"role":"  Hand   written. "}`, tok); w.Code != 200 {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	if c, _ := repoConfig("acme", "api"); c.Role != "Hand written." || !c.RoleLocked {
		t.Fatalf("after a hand edit: %+v", c)
	}
	// the same text again, or no role at all, changes nothing
	do(t, h, "PUT", "/api/repos/acme/api", `{"keep_index":true,"role":"Hand written."}`, tok)
	do(t, h, "PUT", "/api/repos/acme/api", `{"keep_index":true}`, tok)
	if c, _ := repoConfig("acme", "api"); c.Role != "Hand written." || !c.RoleLocked {
		t.Fatalf("after saves without a change: %+v", c)
	}
	dc := newDreamCtx("acme", "api", dreamPasses["summaries"], dreamRun{Trigger: "nightly"})
	if err := dreamSummariesRun(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	if len(*runs) != 1 || !strings.Contains((*runs)[0].Prompt, "<role>\nHand written.\n</role>") {
		t.Fatalf("prompt: %+v", *runs)
	}
	if c, _ := repoConfig("acme", "api"); c.Role != "Hand written." || loadIndex("acme", "api").Summary != "New summary." {
		t.Fatalf("role %q, index %q", c.Role, loadIndex("acme", "api").Summary)
	}
	q := dc.Queued()["acme/api"]
	if len(q) != 1 || q[0].Op != "role" || q[0].Key != "summaries:role:"+sha("Hand written.") || q[0].Old != "Hand written." || q[0].Text != "New summary." {
		t.Fatalf("asked: %+v", q)
	}
	dc.props.post()
	ms := loadLearnChat("acme", "api")
	if len(ms) != 1 || ms[0].Proposal == nil || len(ms[0].Proposal.Changes) != 1 {
		t.Fatalf("messages: %+v", ms)
	}
	// kept as prism wrote it: the role is prism's again, and kept current from then on
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+ms[0].ID, `{"action":"apply","changes":[{"i":0}]}`, tok); w.Code != 200 {
		t.Fatalf("keep: %d %s", w.Code, w.Body)
	}
	if c, _ := repoConfig("acme", "api"); c.Role != "New summary." || c.RoleLocked {
		t.Fatalf("after keeping: %+v", c)
	}
	// a role that moved since prism asked is refused; reworded, it stays the admin's
	if err := applyRoleItem("acme", "api", RuleChange{Op: "role", Old: "Something else.", Text: "x"}, "ann"); err == nil {
		t.Fatal("applied over a role that changed")
	}
	if err := applyRoleItem("acme", "api", RuleChange{Op: "role", Old: "New summary.", Text: "Ours.", Data: map[string]string{"summary": "New summary."}}, "ann"); err != nil {
		t.Fatal(err)
	}
	if c, _ := repoConfig("acme", "api"); c.Role != "Ours." || !c.RoleLocked {
		t.Fatalf("reworded: %+v", c)
	}
	// cleared: prism's summary again, unlocked
	do(t, h, "PUT", "/api/repos/acme/api", `{"keep_index":true,"role":""}`, tok)
	if c, _ := repoConfig("acme", "api"); c.Role != "New summary." || c.RoleLocked {
		t.Fatalf("cleared: %+v", c)
	}
	// a role edited some other way (unlike the last index's summary) is noticed when an index is saved, and locked
	updateSettings(func(s *Settings) { s.Repos[0].Role = "Edited elsewhere." })
	if kept, err := saveIndex("acme", "api", &RepoIndex{Repo: "acme/api", Summary: "Newer."}); err != nil || kept != "Edited elsewhere." {
		t.Fatalf("kept %q, %v", kept, err)
	}
	if c, _ := repoConfig("acme", "api"); c.Role != "Edited elsewhere." || !c.RoleLocked {
		t.Fatalf("edited elsewhere: %+v", c)
	}
}

// Once a week, a code graph whose partial flag stuck is rebuilt whole; not again within the week.
func TestSummariesWeeklyRebuild(t *testing.T) {
	summariesEnv(t, sumGood)
	oldMeta := ghRepoMeta
	t.Cleanup(func() { ghRepoMeta = oldMeta })
	ghRepoMeta = func(string, string) (repoMeta, error) { return repoMeta{}, errors.New("test: no GitHub") }
	dbExec(`UPDATE graph_state SET partial = true, partial_note = 'read 10 of 20 files' WHERE repo = 'acme/api'`)
	putRepoJSON("acme/api", "index", &RepoIndex{Repo: "acme/api", Head: sumNewHead, IndexedAt: time.Now().Format(time.RFC3339), Summary: "Old summary."})
	dc := newDreamCtx("acme", "api", dreamPasses["summaries"], dreamRun{Trigger: "nightly"})
	if err := dreamSummariesRun(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	for i := 0; graphRunning("acme/api") != nil && i < 500; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if dc.Section.Counts["rebuilt"] != 1 || loadSummariesState("acme/api").FullAt == "" || !strings.Contains(dc.Section.Summary, "read 10 of 20 files") {
		t.Fatalf("section: %+v", dc.Section)
	}
	dbExec(`UPDATE graph_state SET partial = true, error = '', error_at = NULL WHERE repo = 'acme/api'`)
	dc = newDreamCtx("acme", "api", dreamPasses["summaries"], dreamRun{Trigger: "nightly"})
	dreamSummariesRun(context.Background(), dc)
	if dc.Section.Counts["rebuilt"] != 0 || !strings.Contains(dc.Section.Summary, "once a week") {
		t.Fatalf("again within the week: %+v", dc.Section)
	}
}
