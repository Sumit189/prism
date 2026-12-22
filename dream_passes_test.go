package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// The eight switches are registered once each, in their fixed order, with the defaults Settings → Dreaming shows.
func TestDreamRegistry(t *testing.T) {
	var keys []string
	for _, p := range dreamPassList() {
		keys = append(keys, p.Key)
	}
	if strings.Join(keys, ",") != "links,summaries,retire,tidy,explain,habits,security,share" {
		t.Fatalf("passes: %v", keys)
	}
	var c DreamCfg
	for k, want := range map[string]DreamSwitch{
		"tidy": {On: true}, "retire": {On: true, OnMerge: true}, "summaries": {On: true}, "links": {On: true, OnMerge: true},
		"explain": {OnMerge: true}, "habits": {}, "security": {}, "share": {On: true, OnMerge: true},
	} {
		if got := c.Switch(k); got != want {
			t.Errorf("%s defaults: %+v, want %+v", k, got, want)
		}
	}
	for k, model := range map[string]bool{"links": false, "retire": true, "summaries": true, "tidy": true, "explain": true, "habits": true, "security": true, "share": true} {
		if dreamPasses[k].Model != model {
			t.Errorf("%s: model %v", k, dreamPasses[k].Model)
		}
	}
	if dreamPasses["share"].PerRepo || !dreamPasses["tidy"].PerRepo {
		t.Error("share runs across repositories, tidy per repository")
	}
	if c.RepoBudget() != 1.5 || c.NightBudget() != 10 || c.RetireAfter() != 2 {
		t.Errorf("money and nights: %v %v %v", c.RepoBudget(), c.NightBudget(), c.RetireAfter())
	}
	for _, p := range []*dreamPass{{Key: "nope", Run: tidyPass}, {Key: "tidy", Run: tidyPass}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("registering %s twice or unknown did not panic", p.Key)
				}
			}()
			registerDreamPass(p)
		}()
	}
}

// Settings → Dreaming: defaults, what the PUT refuses, and what it keeps.
func TestDreamSettingsRoutes(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	var v struct {
		Passes         []dreamPassView `json:"passes"`
		RepoBudgetUSD  float64         `json:"repo_budget_usd"`
		NightBudgetUSD float64         `json:"night_budget_usd"`
		RetireNights   int             `json:"retire_nights"`
	}
	w := do(t, h, "GET", "/api/dream/settings", "", tok)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v.Passes) != 8 || v.RepoBudgetUSD != 1.5 || v.NightBudgetUSD != 10 || v.RetireNights != 2 {
		t.Fatalf("defaults: %d %s", w.Code, w.Body)
	}
	if v.Passes[0].Key != "links" || !v.Passes[0].HasOnMerge || v.Passes[0].Name != "Check repo links" || v.Passes[4].On {
		t.Fatalf("passes: %+v", v.Passes)
	}
	for _, bad := range []string{
		`{"passes":{"nope":{"on":true}}}`,
		`{"passes":{"tidy":{"on_merge":true}}}`,        // tidy has no Go part on merge
		`{"passes":{"links":{"model_on_merge":true}}}`, // links uses no model
		`{"repo_budget_usd":0}`, `{"night_budget_usd":-1}`, `{"retire_nights":0}`,
	} {
		if w := do(t, h, "PUT", "/api/dream/settings", bad, tok); w.Code != 400 {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body)
		}
	}
	w = do(t, h, "PUT", "/api/dream/settings", `{"passes":{"habits":{"on":true},"tidy":{"model_on_merge":true},"links":{"on_merge":false}},"repo_budget_usd":2.5,"night_budget_usd":20,"retire_nights":3}`, tok)
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	c := getSettings().Dream
	if !c.Switch("habits").On || !c.Switch("tidy").ModelOnMerge || !c.Switch("tidy").On || c.Switch("links").OnMerge || !c.Switch("links").On ||
		c.RepoBudget() != 2.5 || c.NightBudget() != 20 || c.RetireAfter() != 3 || c.Switch("security").On {
		t.Fatalf("kept: %+v", c)
	}
	var n int
	dbScan(`SELECT count(*) FROM audit_log WHERE action = 'dream.settings'`, nil, &n)
	if n != 1 {
		t.Fatalf("audit rows: %d", n)
	}
}

// Model calls that overlap (the night, an admin's run, a retried step, in other repositories) can't each spend the
// same money left: what runs is reserved, so tonight's cap holds.
func TestDreamNightCapHoldsForOverlappingCalls(t *testing.T) {
	hookEnv(t)
	updateSettings(func(s *Settings) { s.Dream.RepoBudgetUSD, s.Dream.NightBudgetUSD = 100, 1 })
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(_ context.Context, r ModelRun, out any) error {
		time.Sleep(50 * time.Millisecond) // long enough for every other call to start meanwhile
		r.Stats.CostUSD = r.MaxBudgetUSD
		return nil
	}
	p := &dreamPass{Key: "habits", Name: "Learn new team habits", Model: true, PerRepo: true}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dc := newDreamCtx("acme", fmt.Sprintf("api%d", i), p, dreamRun{Trigger: "admin"})
			dc.Model(context.Background(), ModelRun{Prompt: "x"}, nil)
		}()
	}
	wg.Wait()
	if got := spentTonight(); got > 1.0001 {
		t.Fatalf("tonight's budget of $1 ended at $%.2f", got)
	}
}

// A model call is refused once the repository's budget for the run or tonight's budget is spent: the pass stops,
// isn't marked done, and the repository goes first next night.
func TestDreamMoneyCaps(t *testing.T) {
	hookEnv(t)
	updateSettings(func(s *Settings) { s.Dream.RepoBudgetUSD, s.Dream.NightBudgetUSD = 1, 5 })
	old := runModel
	t.Cleanup(func() { runModel = old })
	var budgets []float64
	runModel = func(_ context.Context, r ModelRun, out any) error {
		budgets = append(budgets, r.MaxBudgetUSD)
		if r.Tools != nil {
			t.Errorf("a dreaming model run got tools %v", r.Tools)
		}
		r.Stats.CostUSD = min(0.7, r.MaxBudgetUSD)
		return nil
	}
	calls := 0
	p := &dreamPass{Key: "habits", Name: "Learn new team habits", Model: true, PerRepo: true,
		Digest: func(*dreamCtx) string { return "same" },
		Run: func(ctx context.Context, dc *dreamCtx) error {
			for {
				calls++
				if err := dc.Model(ctx, ModelRun{Prompt: "x", MaxBudgetUSD: 3}, nil); err != nil {
					return err
				}
			}
		}}
	res := runDreamPasses("acme", "api", []dreamStep{{p: p}}, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	if calls != 3 || len(budgets) != 2 || budgets[0] != 1 || budgets[1] < 0.29 || budgets[1] > 0.31 || res.cost < 0.99 {
		t.Fatalf("calls %d, budgets %v, cost %v", calls, budgets, res.cost)
	}
	st := loadDreamState()
	sec := loadDreamLast("acme/api").Sections["habits"]
	if st.Seen["acme/api#habits"] != "" || len(st.Carry) != 1 || st.Carry[0] != "acme/api" || sec == nil || !strings.Contains(sec.Carried, "carries over") || st.Spent < 0.99 {
		t.Fatalf("state %+v, section %+v", st, sec)
	}
	// tonight's cap: what is left of it is what a call may spend, then nothing
	updateSettings(func(s *Settings) { s.Dream.RepoBudgetUSD = 100; s.Dream.NightBudgetUSD = 1.2 })
	dc := newDreamCtx("acme", "api", p, dreamRun{Trigger: "merge"})
	if err := dc.Model(context.Background(), ModelRun{Prompt: "x"}, nil); err != nil {
		t.Fatal(err)
	}
	var broke errDreamMoney
	if err := dc.Model(context.Background(), ModelRun{Prompt: "x"}, nil); !errors.As(err, &broke) || !broke.night {
		t.Fatalf("tonight's cap: %v", err)
	}
	// a run without a cap problem clears the carry and marks the pass
	updateSettings(func(s *Settings) { s.Dream.NightBudgetUSD = 100 })
	q := &dreamPass{Key: "habits", Name: "x", Model: true, PerRepo: true, Digest: func(*dreamCtx) string { return "same" }, Run: func(context.Context, *dreamCtx) error { return nil }}
	runDreamPasses("acme", "api", []dreamStep{{p: q}}, dreamRun{Trigger: "nightly"})
	if st := loadDreamState(); st.Seen["acme/api#habits"] != "same" || len(st.Carry) != 0 {
		t.Fatalf("after a good night: %+v", st)
	}
	if res := runDreamPasses("acme", "api", []dreamStep{{p: q}}, dreamRun{Trigger: "nightly"}); res.ran != 0 {
		t.Fatal("an unchanged digest ran again")
	}
	// an on-merge part may not call a model at all
	dc = newDreamCtx("acme", "api", p, dreamRun{Trigger: "merge"})
	dc.goOnly = true
	if err := dc.Model(context.Background(), ModelRun{}, nil); err == nil {
		t.Fatal("an on-merge part called a model")
	}
}

// Run now: one repository's switches (admin, audited), refused for unknown switches and for share on a repository;
// every repository's in the background.
func TestDreamRunNow(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	addLearning("acme", "api", "Always use the `db.tx` helper for multi-row writes.", "test", nil)
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(_ context.Context, r ModelRun, out any) error {
		return json.Unmarshal([]byte(`{"summary":"kept everything","operations":[]}`), out)
	}
	for body, code := range map[string]int{`{"passes":["nope"]}`: 400, `{"passes":["share"]}`: 400, `{"passes":["tidy","links"],"dry":true}`: 200} {
		if w := do(t, h, "POST", "/api/dream/acme/api", body, tok); w.Code != code {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	var v struct {
		Passes []dreamPassView `json:"passes"`
	}
	w := do(t, h, "GET", "/api/dream/acme/api", "", tok)
	json.Unmarshal(w.Body.Bytes(), &v)
	got := map[string]*DreamSection{}
	for _, p := range v.Passes {
		got[p.Key] = p.Section
	}
	if got["tidy"] == nil || got["tidy"].Trigger != "admin" || !got["tidy"].Dry || got["tidy"].Summary != "kept everything" || got["links"] == nil || got["retire"] != nil {
		t.Fatalf("sections: %s", w.Body)
	}
	var n int
	dbScan(`SELECT count(*) FROM audit_log WHERE action = 'dream.run'`, nil, &n)
	if n != 1 {
		t.Fatalf("audit rows: %d", n)
	}
	if w := do(t, h, "POST", "/api/dream/run", `{}`, tok); w.Code != 400 {
		t.Fatalf("no passes: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/dream/run", `{"passes":["share"]}`, tok); w.Code != 200 {
		t.Fatalf("share: %d %s", w.Code, w.Body)
	}
	for i := 0; dreamAllRunning.Load() && i < 200; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if s := loadDreamLast(acrossRepos).Sections["share"]; s == nil || s.Trigger != "admin" {
		t.Fatalf("share's section: %+v", s)
	}
}

// tidy reads one row per finding (the latest), only from pull requests merged into the main branch, and counts an
// accepted finding like a dismissal.
func TestTidyInputs(t *testing.T) {
	hookEnv(t)
	dbExec(`INSERT INTO pull_requests (repo, number, into_main) VALUES ('acme/api', 5, true), ('acme/api', 6, false)`)
	at := func(d int) string { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC).Format(time.RFC3339) }
	now := time.Now()
	row := func(pr int, outcome, fp string, d int) Decision {
		return Decision{At: now.Add(time.Duration(d) * time.Minute).Format(time.RFC3339), Repo: "acme/api", PR: pr, ReviewID: fmt.Sprint("rv", pr), Fingerprint: fp, Category: "bug", Title: "req.user may be null", Outcome: outcome}
	}
	appendDecisions("acme/api", row(5, "posted", "aaaaaaaaaaaa", 1), row(5, "addressed", "aaaaaaaaaaaa", 2), row(5, "accepted", "bbbbbbbbbbbb", 3), row(6, "addressed", "aaaaaaaaaaaa", 4))
	ds := tidyDecisions("acme", "api")
	if len(ds) != 2 || ds[0].Outcome != "addressed" || ds[1].Outcome != "accepted" {
		t.Fatalf("decisions: %+v", ds)
	}
	d := parseLearnings("- Don't flag `req.user` as null <!-- from x fp=aaaaaaaaaaaa,bbbbbbbbbbbb cat=bug at=" + at(1) + " -->\n")
	gatherEvidence(d.items, ds)
	if d.items[0].Harmful != 1 || d.items[0].Helpful != 1 {
		t.Fatalf("counters: %+v", d.items[0])
	}
}

// Undo after a dream puts the rules back, says so in the archive, and the report no longer says applied; the
// version's note names what it undid.
func TestDreamUndo(t *testing.T) {
	hookEnv(t)
	addLearning("acme", "api", "Always use the `db.tx` helper for multi-row writes.", "test", nil)
	before := rulesOf("acme", "api")
	rep := &DreamReport{Repo: "acme/api", At: "tonight", Before: before, BaseHash: sha(before), After: before + "- new rule <!-- origin=dream -->\n"}
	if err := commitDream("acme", "api", rep); err != nil || !readReport("acme", "api", "dream_last").Applied {
		t.Fatalf("commit: %v", err)
	}
	note, err := restoreDream("acme", "api", "admin")
	if err != nil || note != "Dreaming" || rulesOf("acme", "api") != before {
		t.Fatalf("undo: %q %v", note, err)
	}
	if !strings.Contains(docText("acme", "api", "archive"), "## Undone ") || readReport("acme", "api", "dream_last").Applied {
		t.Fatalf("archive or report not marked: %s", docText("acme", "api", "archive"))
	}
	if s := loadDreamLast("acme/api").Sections["tidy"]; s == nil || s.Undone == "" {
		t.Fatalf("section: %+v", s)
	}
}

// A pass's rule changes go through the versioned path; a person's rule, or a security one, goes to an admin instead.
// The admin keeps (reworded), or discards, each item of tonight's one message on its own.
func TestDreamRulesAndProposals(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	putRules("acme", "api", "- Mine: use `db.tx`.\n- Old `parseFoo` is fine. <!-- from dreaming at=2026-01-01T00:00:00Z origin=dream -->\n- Logging `patient.id` is fine. <!-- from x cat=security origin=dream -->\n")
	p := dreamPasses["retire"]
	dc := newDreamCtx("acme", "api", p, dreamRun{Trigger: "nightly"})
	err := dc.ApplyRules([]RuleChange{
		{Op: "remove", Old: "Mine: use `db.tx`.", Why: "`db.tx` is gone", Proof: []string{"commit abc123"}},
		{Op: "remove", Old: "Old `parseFoo` is fine.", Why: "`parseFoo` no longer defined on main@abc1234"},
		{Op: "remove", Old: "Logging `patient.id` is fine.", Why: "gone"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := rulesOf("acme", "api")
	if strings.Contains(rules, "parseFoo") || !strings.Contains(rules, "Mine") || !strings.Contains(rules, "patient.id") || !strings.Contains(docText("acme", "api", "archive"), "Dreaming: Retire outdated learnings") {
		t.Fatalf("rules:\n%s\narchive:\n%s", rules, docText("acme", "api", "archive"))
	}
	var note string
	dbScan(`SELECT note FROM rule_versions WHERE repo = 'acme/api' ORDER BY id DESC LIMIT 1`, nil, &note)
	if note != "Dreaming: Retire outdated learnings" || len(dc.Section.Refused) != 2 {
		t.Fatalf("version %q, refused %+v", note, dc.Section.Refused)
	}
	dc.Propose(RuleChange{Op: "add", Key: "habit-1", Text: "Use `db.tx` for writes.", Why: "seen in #4 and #7", Proof: []string{"PR #4", "PR #7"}})
	q := dc.Queued()["acme/api"]
	if len(q) != 3 || q[2].Key != "retire:habit-1" || q[0].Pass != "retire" {
		t.Fatalf("queued: %+v", q)
	}
	dc.props.post()
	// a later run the same night adds to the same message, and never asks about a key again
	dc2 := newDreamCtx("acme", "api", dreamPasses["habits"], dreamRun{Trigger: "merge"})
	dc2.Propose(RuleChange{Op: "add", Key: "x", Text: "Prefer `errors.Is`.", Why: "seen in #8 and #9"})
	dc2.props.post()
	dc3 := newDreamCtx("acme", "api", p, dreamRun{Trigger: "nightly"})
	dc3.ProposeFor("acme/api", RuleChange{Op: "add", Key: "habit-1", Text: "again"})
	dc3.props.post()
	ms := loadLearnChat("acme", "api")
	if len(ms) != 1 || ms[0].Source != "dream" || !ms[0].Proposal.PerItem || len(ms[0].Proposal.Changes) != 4 || !strings.HasPrefix(ms[0].Key, "dream:") {
		t.Fatalf("messages: %+v", ms)
	}
	id := ms[0].ID
	w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+id, `{"action":"apply","changes":[{"i":2,"text":"Use the `+"`db.tx`"+` helper for every write."},{"i":0,"discard":true}]}`, tok)
	if w.Code != 200 {
		t.Fatalf("decide: %d %s", w.Code, w.Body)
	}
	m := loadLearnChat("acme", "api")[0]
	if !strings.Contains(rulesOf("acme", "api"), "helper for every write") || m.Proposal.Changes[2].Status != "kept" || m.Proposal.Changes[0].Status != "discarded" || m.Proposal.Status != "pending" {
		t.Fatalf("after deciding: %+v\n%s", m.Proposal, rulesOf("acme", "api"))
	}
	dbScan(`SELECT note FROM rule_versions WHERE repo = 'acme/api' ORDER BY id DESC LIMIT 1`, nil, &note)
	if !strings.HasPrefix(note, "Dreaming: kept by ") {
		t.Fatalf("kept item's version: %q", note)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+id, `{"action":"apply","changes":[{"i":2}]}`, tok); w.Code != 409 {
		t.Fatalf("deciding twice: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+id, `{"action":"discard"}`, tok); w.Code != 200 {
		t.Fatalf("discard the rest: %d", w.Code)
	}
	if m := loadLearnChat("acme", "api")[0]; m.Proposal.Status != "applied" || len(m.Proposal.Kept) != 1 {
		t.Fatalf("decided: %+v", m.Proposal)
	}
	// an item that isn't a rule change is applied by the switch that asked (registerDreamApply)
	var applied []string
	registerDreamApply("test-unlink", func(o, n string, c RuleChange, by string) error {
		applied = append(applied, o+"/"+n+" "+c.Data["edge"]+" "+by)
		return nil
	})
	t.Cleanup(func() { delete(dreamApply, "test-unlink") })
	dc4 := newDreamCtx("acme", "api", dreamPasses["links"], dreamRun{Trigger: "nightly"})
	dc4.Propose(RuleChange{Op: "test-unlink", Key: "edge-7", Text: "Remove the link to acme/old: the repository is gone", Data: map[string]string{"edge": "7"}})
	dc4.props.post()
	ms = loadLearnChat("acme", "api")
	m = ms[0]
	if len(m.Proposal.Changes) != 5 {
		t.Fatalf("added to tonight's message: %+v", m.Proposal.Changes)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+id, `{"action":"apply","changes":[{"i":4}]}`, tok); w.Code != 200 || len(applied) != 1 || applied[0] != "acme/api 7 token link" {
		t.Fatalf("custom apply: %d %s %v", w.Code, w.Body, applied)
	}
}

// Link flags count nights only at night, and clear when the code matches again.
func TestDreamLinkFlags(t *testing.T) {
	hookEnv(t)
	var id int64
	if err := dbScan(`INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/web', 'acme/api', 'interface', 'active') RETURNING id`, nil, &id); err != nil {
		t.Fatal(err)
	}
	p := dreamPasses["links"]
	night := newDreamCtx("acme", "api", p, dreamRun{Trigger: "nightly"})
	merge := newDreamCtx("acme", "api", p, dreamRun{Trigger: "merge"})
	night.FlagLink(id, "POST /v1/signup is no longer called")
	merge.FlagLink(id, "still not called")
	f := edgeFlags("acme/api")
	if len(f) != 1 || f[0].StaleNights != 1 || f[0].StaleSince == nil || f[0].StaleReason != "still not called" {
		t.Fatalf("flags: %+v", f)
	}
	night.ClearLinkFlag(id)
	if f := edgeFlags("acme/web"); f[0].StaleNights != 0 || f[0].StaleSince != nil {
		t.Fatalf("cleared: %+v", f)
	}
}

// Merges into a repository while its on-merge run is going become one more run, not one per merge; the waiting set
// is in dream_state until it ends.
func TestDreamOnMergeCoalesces(t *testing.T) {
	hookEnv(t)
	updateSettings(func(s *Settings) { s.Dream.Enabled = true })
	old, oldSettle := dreamMergeRun, dreamMergeSettle
	t.Cleanup(func() { dreamMergeRun, dreamMergeSettle = old, oldSettle })
	dreamMergeSettle = 0 // merges during a run, not before it (TestDreamOnMergeBurstIsOneRun)
	var mu sync.Mutex
	var whys []string
	release := make(chan struct{})
	done := make(chan struct{}, 4)
	dreamMergeRun = func(o, n, why string) {
		mu.Lock()
		whys = append(whys, why)
		first := len(whys) == 1
		mu.Unlock()
		if first {
			<-release
		}
		done <- struct{}{}
	}
	dreamOnMergeReal("acme", "api", "merge of #1")
	for i := 0; i < 100 && len(loadDreamState().Merges) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	dreamOnMergeReal("acme", "api", "merge of #2")
	dreamOnMergeReal("acme", "api", "merge of #3")
	if st := loadDreamState(); st.Merges["acme/api"] == "" {
		t.Fatalf("waiting set: %+v", st.Merges)
	}
	close(release)
	<-done
	<-done
	for i := 0; i < 200 && len(loadDreamState().Merges) > 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(whys) != 2 || whys[1] != "merge of #3" || len(loadDreamState().Merges) != 0 {
		t.Fatalf("runs %v, waiting %v", whys, loadDreamState().Merges)
	}
	// what runs on merge: the instant parts of switches that are on, and a model pass only when asked
	self, linked, across := dreamMergeSteps(DreamCfg{})
	name := func(ss []dreamStep) (out []string) {
		for _, s := range ss {
			out = append(out, fmt.Sprint(s.p.Key, map[bool]string{true: "+merge"}[s.onMerge]))
		}
		return out
	}
	if fmt.Sprint(name(self), name(linked), name(across)) != "[links+merge retire+merge] [] [share+merge]" {
		t.Fatalf("defaults on merge: %v %v %v", name(self), name(linked), name(across))
	}
	self, linked, _ = dreamMergeSteps(DreamCfg{Passes: map[string]DreamSwitch{"tidy": {On: true, ModelOnMerge: true}, "explain": {On: true, OnMerge: true}}})
	if fmt.Sprint(name(self), name(linked)) != "[links+merge retire+merge tidy explain+merge] [explain+merge]" {
		t.Fatalf("tidy and explain on merge: %v %v", name(self), name(linked))
	}
}

// A switch's own tables and columns are created after the main schema.
func TestDreamSchema(t *testing.T) {
	old := dreamSchemas
	t.Cleanup(func() { dreamSchemas = old })
	registerDreamSchema(`CREATE TABLE IF NOT EXISTS dream_schema_probe (id integer)`)
	testHome(t)
	if err := dbExec(`INSERT INTO dream_schema_probe VALUES (1)`); err != nil {
		t.Fatal(err)
	}
}

// At the model's usage limit the model passes stop and continue when it ends; Go-only passes never pause, and a
// continued night doesn't run them twice. A merge's model part that met the pause is recorded as paused work and
// run by the recovery runner once the pause ends.
func TestDreamPauses(t *testing.T) {
	hookEnv(t)
	start := time.Now().Truncate(time.Minute)
	clock := stubPollClock(t, start)
	scope := "model:" + activeProvider()
	t.Cleanup(func() { clearPause(scope) })
	setPause(scope, start.Add(time.Hour), "Claude usage limit reached")
	old := runModel
	t.Cleanup(func() { runModel = old })
	var mu sync.Mutex
	modelCalls := 0
	runModel = func(_ context.Context, r ModelRun, out any) error {
		mu.Lock()
		modelCalls++
		mu.Unlock()
		if out != nil {
			return json.Unmarshal([]byte(`{"summary":"kept everything","operations":[]}`), out)
		}
		return nil
	}
	goRuns, modelRuns := 0, 0
	goOnly := &dreamPass{Key: "links", Name: "Check repo links", PerRepo: true, Run: func(context.Context, *dreamCtx) error { goRuns++; return nil }}
	model := &dreamPass{Key: "habits", Name: "Learn new team habits", Model: true, PerRepo: true, Digest: func(*dreamCtx) string { return "d" },
		Run: func(ctx context.Context, dc *dreamCtx) error {
			modelRuns++
			return dc.Model(ctx, ModelRun{Prompt: "x"}, nil)
		}}
	steps := []dreamStep{{p: goOnly}, {p: model}}
	night := dreamRun{Trigger: "nightly", Night: "2026-06-10"}
	res := runDreamPasses("acme", "api", steps, night)
	if goRuns != 1 || modelRuns != 1 || modelCalls != 0 || res.paused == "" || res.pause.until.IsZero() {
		t.Fatalf("during the pause: go %d, model %d (%d calls), paused %q", goRuns, modelRuns, modelCalls, res.paused)
	}
	if st := loadDreamState(); st.Seen["acme/api#habits"] != "" || st.Seen["acme/api#links"] != "night:2026-06-10" {
		t.Fatalf("marks: %+v", st.Seen)
	}
	// the pause ends: the night continues with the model pass only
	clearPause(scope)
	clock.set(start.Add(time.Hour + time.Second))
	if res := runDreamPasses("acme", "api", steps, night); goRuns != 1 || modelRuns != 2 || modelCalls != 1 || res.paused != "" {
		t.Fatalf("after the pause: go %d, model %d (%d calls), paused %q", goRuns, modelRuns, modelCalls, res.paused)
	}
	// a pass the model refuses with its usage limit mid-run stops the model passes after it, not the Go-only ones
	modelRuns = 0
	limited := &dreamPass{Key: "security", Name: "x", Model: true, PerRepo: true, Run: func(context.Context, *dreamCtx) error {
		modelRuns++
		return &ModelError{Class: "usage_limit", Msg: "5-hour limit", Provider: activeProvider(), Until: start.Add(3 * time.Hour)}
	}}
	res = runDreamPasses("acme", "api", []dreamStep{{p: limited}, {p: model}, {p: goOnly}}, dreamRun{Trigger: "nightly", Night: "2026-06-11"})
	if modelRuns != 1 || goRuns != 2 || res.paused == "" || !res.pause.until.Equal(start.Add(3*time.Hour)) {
		t.Fatalf("limit mid-run: model %d, go %d, paused %q until %v", modelRuns, goRuns, res.paused, res.pause.until)
	}
	if w, ok := getWork(workID("job", "dream acme/api#security")); ok && w.Status != "done" {
		t.Fatalf("a pause recorded as a failure: %+v", w)
	}
	clearPause(scope)

	// on merge: tidy's model part waits for the pause as paused work, and runs when the runner finds it due
	addLearning("acme", "api", "Always use the `db.tx` helper for multi-row writes.", "test", nil)
	updateSettings(func(s *Settings) {
		s.Dream.Enabled = true
		s.Dream.Passes = map[string]DreamSwitch{"tidy": {On: true, ModelOnMerge: true}}
	})
	setPause(scope, clock.now.Add(time.Hour), "Claude usage limit reached")
	modelCalls = 0
	runDreamMergeParts("acme", "api", "merge of #4", false)
	w, ok := getWork(workID("job", "dream acme/api#merge"))
	if !ok || w.Status != "paused" || w.NextAt == nil || !w.NextAt.Equal(clock.now.Add(time.Hour)) || modelCalls != 0 {
		t.Fatalf("the merge's model part: %+v (%d model calls)", w, modelCalls)
	}
	clearPause(scope)
	clock.set(clock.now.Add(time.Hour + time.Second))
	recoveryTick(clock.now)
	for i := 0; i < 400; i++ {
		mu.Lock()
		n := modelCalls
		mu.Unlock()
		if w, _ := getWork(workID("job", "dream acme/api#merge")); n > 0 && w.Status == "done" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	w, _ = getWork(workID("job", "dream acme/api#merge"))
	t.Fatalf("the merge's model part didn't run after the pause: %+v (%d model calls)", w, modelCalls)
}

// A burst of merges (four quick pushes to main) is one on-merge run: the run waits a moment before it starts, and
// reads main's head after the wait, so every merge of the burst is in it.
func TestDreamOnMergeBurstIsOneRun(t *testing.T) {
	hookEnv(t)
	updateSettings(func(s *Settings) { s.Dream.Enabled = true })
	oldRun, oldHead, oldSettle := dreamMergeRun, remoteHead, dreamMergeSettle
	t.Cleanup(func() { dreamMergeRun, remoteHead, dreamMergeSettle = oldRun, oldHead, oldSettle })
	dreamMergeSettle = 200 * time.Millisecond
	var mu sync.Mutex
	head := "707bf455aaaa"
	remoteHead = func(string, string, string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		return head, nil
	}
	runs := make(chan string, 8)
	dreamMergeRun = func(_, _, why string) { runs <- why }
	for i, h := range []string{"707bf455aaaa", "8a1c2d3e4444", "b2c3d4e5ffff", "c64151d9bbbb"} {
		mu.Lock()
		head = h
		mu.Unlock()
		dreamOnMergeReal("acme", "api", fmt.Sprintf("push to main at %s", h[:8]))
		if i < 3 {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if why := <-runs; why != "push to main at c64151d9" {
		t.Fatalf("the run should carry the last merge: %q", why)
	}
	for i := 0; i < 200 && len(loadDreamState().Merges) > 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case why := <-runs:
		t.Fatalf("a burst of merges ran twice: %q", why)
	default:
	}
	if h := loadDreamState().MergeHeads["acme/api"]; h != "c64151d9bbbb" {
		t.Fatalf("dreamed head %q", h)
	}
}

// One merge says so twice (the pull request's closed webhook, then the push to main), and quick pushes arrive just
// after a run ends: a main head already dreamed on merge is not dreamed again; a new head is.
func TestDreamOnMergeSkipsDreamedHead(t *testing.T) {
	hookEnv(t)
	updateSettings(func(s *Settings) { s.Dream.Enabled = true })
	oldRun, oldHead, oldSettle := dreamMergeRun, remoteHead, dreamMergeSettle
	t.Cleanup(func() { dreamMergeRun, remoteHead, dreamMergeSettle = oldRun, oldHead, oldSettle })
	dreamMergeSettle = 0
	head := "36f30f68aaaa"
	remoteHead = func(string, string, string) (string, error) { return head, nil }
	runs := make(chan string, 4)
	dreamMergeRun = func(_, _, why string) { runs <- why }
	settle := func() {
		for i := 0; i < 200 && len(loadDreamState().Merges) > 0; i++ {
			time.Sleep(5 * time.Millisecond)
		}
	}
	dreamOnMergeReal("acme", "api", "merge of #11")
	<-runs
	settle()
	dreamOnMergeReal("acme", "api", "push to main at 36f30f68")
	settle()
	select {
	case why := <-runs:
		t.Fatalf("the same head was dreamed twice: %q", why)
	default:
	}
	head = "97b0eda8bbbb"
	dreamOnMergeReal("acme", "api", "push to main at 97b0eda8")
	if why := <-runs; why != "push to main at 97b0eda8" {
		t.Fatalf("a new head: %q", why)
	}
}

// A step that failed is retried by the recovery runner only while its switch (and dreaming) is on: an admin who turns
// it off after the failure stops the retries, and the work row ends instead of spending money every hour.
func TestDreamRetryRespectsSwitchOff(t *testing.T) {
	hookEnv(t)
	start := time.Now().Truncate(time.Minute)
	clock := stubPollClock(t, start)
	var mu sync.Mutex
	runs := 0
	fake := &dreamPass{Key: "retire", Name: "Retire outdated learnings", PerRepo: true, Run: func(context.Context, *dreamCtx) error {
		mu.Lock()
		defer mu.Unlock()
		runs++
		return &ModelError{Class: "transient", Msg: "http 502 bad gateway"}
	}}
	old := dreamPasses["retire"]
	dreamPasses["retire"] = fake
	t.Cleanup(func() { dreamPasses["retire"] = old })
	updateSettings(func(s *Settings) {
		s.Dream.Enabled = true
		s.Dream.Passes = map[string]DreamSwitch{"retire": {On: true}}
	})
	runDreamPasses("acme", "api", []dreamStep{{p: fake}}, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	id := workID("job", "dream acme/api#retire")
	w, ok := getWork(id)
	if !ok || w.Status != "retrying" || w.NextAt == nil || runs != 1 {
		t.Fatalf("after the failure: %+v (%d runs)", w, runs)
	}
	updateSettings(func(s *Settings) { s.Dream.Passes = map[string]DreamSwitch{"retire": {On: false}} })
	clock.set(w.NextAt.Add(time.Second))
	recoveryTick(clock.now)
	for i := 0; i < 400; i++ {
		if w, _ = getWork(id); w.Status == "done" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if w.Status != "done" || runs != 1 {
		t.Fatalf("a switched-off step was retried: %+v (%d runs)", w, runs)
	}
}
