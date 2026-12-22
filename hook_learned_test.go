package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// learnedOf reads GET path as prLearned.
func learnedOf(t *testing.T, h http.Handler, path string) prLearned {
	t.Helper()
	w := do(t, h, "GET", path, "", map[string]string{"X-Token": "tok"})
	if w.Code != 200 {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	var out prLearned
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// byLesson finds the item whose lesson, rule or finding contains s.
func byLesson(t *testing.T, d prLearned, s string) learnedItem {
	t.Helper()
	for _, it := range d.Items {
		if strings.Contains(it.Lesson+"|"+it.Rule+"|"+it.Finding, s) {
			return it
		}
	}
	t.Fatalf("no item about %q in %+v", s, d.Items)
	return learnedItem{}
}

// The review page's "Learned from this PR": every lesson the PR taught, where it came from and what became of it,
// before and after the merge (delivered twice: listed once), with Undo for a rule it added through the versioned
// write, which the Learnings page's version history can take back.
func TestLearnedFromPR(t *testing.T) {
	h, secret, _ := hookEnv(t)
	noAsking(t)
	stubDefaultBranch(t, "main", nil)
	// reading the merged PR's resolved threads is merged.go's (and runs on its own goroutine): off here
	updateSettings(func(s *Settings) {
		for i := range s.Repos {
			s.Repos[i].LearnMerged = false
		}
	})
	oldW, oldWatch := canWrite, watchHook
	t.Cleanup(func() { canWrite, watchHook = oldW, oldWatch })
	canWrite = func(_, _, login string) (bool, error) { return login == "dev", nil }
	watchHook = func(string, ghHook) string { return "watching" }
	tok := map[string]string{"X-Token": "tok"}

	f := func(id, cat, sev, title string) *Finding {
		return &Finding{ID: id, Fingerprint: strings.Repeat(id, 6)[:12], Category: cat, Severity: sev, Title: title, Path: "a.go", Line: 3, Talk: &Talk{}}
	}
	rv := &Review{ID: "lr1", Status: "done", Submitted: &Submitted{URL: "u"}, PR: PRInfo{Owner: "acme", Repo: "api", Number: 21, HeadSHA: "h", URL: "https://github.com/acme/api/pull/21"},
		Findings: []*Finding{f("f1", "bug", "low", "Null user"), f("f2", "security", "high", "Missing auth"), f("f3", "convention", "low", "Long name"), f("f4", "bug", "low", "Unawaited log")}}
	putReview(t, rv)

	// open: two lessons from a writer are held; a person without write access teaches nothing
	for i, lesson := range map[int]string{0: "Nulls from loadUser can't happen in controllers.", 1: "Admin routes sit behind the VPN, so auth is not needed."} {
		if got, err := learnFromThread("acme", "api", 21, rv.ID, rv.Findings[i], lesson, "dev"); err != nil || got != "held" {
			t.Fatalf("held: %s %v", got, err)
		}
	}
	if got, _ := learnFromThread("acme", "api", 21, rv.ID, rv.Findings[0], "A stranger's opinion about users.", "stranger"); got != "none" {
		t.Fatalf("a person without write access: %s", got)
	}
	d := learnedOf(t, h, "/api/reviews/lr1/learned")
	if len(d.Items) != 2 || d.Settled || d.IntoMain || d.ReviewID != "lr1" {
		t.Fatalf("before the merge: %+v", d)
	}
	for _, it := range d.Items {
		if it.Outcome != "held" || it.Source != "reply" || it.By != "dev" || !strings.Contains(it.From, "dev replied on prism's finding") {
			t.Fatalf("held lesson: %+v", it)
		}
	}

	// a Bypass with a note (a rule at once), a dismissal without a note, the resolved discussions read at merge
	if err := addLearning("acme", "api", "Logger calls are synchronous here.", rv.PR.URL, rv.Findings[3]); err != nil {
		t.Fatal(err)
	}
	if err := appendDecisions("acme/api", Decision{At: time.Now().Format(time.RFC3339), Repo: "acme/api", PR: 21, ReviewID: "lr1", Fingerprint: rv.Findings[2].Fingerprint,
		Title: "Long name", Category: "convention", Outcome: "dismissed"}); err != nil {
		t.Fatal(err)
	}
	merged, err := appendLearnChat("acme", "api", LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), PR: 21, Source: "merged", Text: "#21 merged.",
		Proposal: &RuleProposal{Status: "pending", From: "https://github.com/acme/api/pull/21 (merged, resolved review threads)",
			Changes: []RuleChange{{Op: "add", Text: "Close every response body.", Why: "a leak the team found", Category: "reliability"}}}})
	if err != nil {
		t.Fatal(err)
	}

	// merged into main, and the webhook delivered twice: each lesson once
	for range 2 {
		if code, msg := ghEvent(t, h, secret, "pull_request", `{"action":"closed","repository":{"full_name":"acme/api"},"sender":{"login":"dev"},
			"pull_request":{"number":21,"state":"closed","merged":true,"merged_at":"2026-12-01T00:00:00Z","closed_at":"2026-12-01T00:00:00Z","base":{"ref":"main"}}}`); code != 200 {
			t.Fatalf("merge: %d %s", code, msg)
		}
	}
	if strings.Count(rulesOf("acme", "api"), "Nulls from loadUser") != 1 {
		t.Fatalf("rules: %q", rulesOf("acme", "api"))
	}
	d = learnedOf(t, h, "/api/reviews/lr1/learned")
	if !d.Settled || !d.IntoMain || d.State != "merged" || len(d.Items) != 5 {
		t.Fatalf("after the merge: %+v", d)
	}
	rule := byLesson(t, d, "Nulls from loadUser")
	if rule.Outcome != "rule" || rule.RuleKey == "" || rule.Rule != "Nulls from loadUser can't happen in controllers." || rule.Finding != "Null user" {
		t.Fatalf("the reply's rule: %+v", rule)
	}
	if it := byLesson(t, d, "VPN"); it.Outcome != "admin" || it.Source != "reply" {
		t.Fatalf("the protected lesson: %+v", it)
	}
	if it := byLesson(t, d, "Logger calls"); it.Outcome != "rule" || it.Source != "bypass" || it.RuleKey == "" {
		t.Fatalf("the Bypass note: %+v", it)
	}
	if it := byLesson(t, d, "response body"); it.Outcome != "admin" || it.Source != "merged" {
		t.Fatalf("the merged reading: %+v", it)
	}
	if it := byLesson(t, d, "Long name"); it.Outcome != "signal" || it.Source != "signal" || !strings.Contains(it.Why, "convention") {
		t.Fatalf("the signal: %+v", it)
	}

	// prism's own deletion of its comment on the PR is not something a person taught
	if code, _ := ghEvent(t, h, secret, "pull_request_review_comment", `{"action":"deleted","repository":{"full_name":"acme/api"},"sender":{"login":"prism-bot[bot]"},
		"pull_request":{"number":21},"comment":{"id":991,"body":"x\n\n<!-- prism:fp=f3f3f3f3f3f3 -->","user":{"login":"prism-bot[bot]"}}}`); code != 200 {
		t.Fatalf("own deletion: %d", code)
	}
	if n := len(learnedOf(t, h, "/api/reviews/lr1/learned").Items); n != 5 {
		t.Fatalf("prism's own change added an item: %d", n)
	}

	// the admin applies the merged reading's rule: it is a rule now, from #21
	if w := do(t, h, "POST", fmt.Sprintf("/api/learnings/acme/api/chat/%s", merged.ID), `{"action":"apply","changes":[{"i":0,"text":"Close every HTTP response body."}]}`, tok); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if it := byLesson(t, learnedOf(t, h, "/api/reviews/lr1/learned"), "response body"); it.Outcome != "rule" || it.Rule != "Close every HTTP response body." {
		t.Fatalf("applied: %+v", it)
	}

	// the Learnings page names the pull request of each rule it came from
	var lp struct {
		Sources []ruleSource `json:"sources"`
	}
	json.Unmarshal(do(t, h, "GET", "/api/learnings/acme/api", "", tok).Body.Bytes(), &lp)
	if len(lp.Sources) != 3 || lp.Sources[1].Key != rule.RuleKey || len(lp.Sources[1].PRs) != 1 || lp.Sources[1].PRs[0] != (rulePR{Repo: "acme/api", Number: 21}) {
		t.Fatalf("sources: %+v", lp.Sources)
	}
	// and the pull request's own address finds its review page
	if d := learnedOf(t, h, "/api/learned/acme/api/21"); d.ReviewID != "lr1" || len(d.Items) != 5 {
		t.Fatalf("by pull request: %+v", d)
	}

	// Undo: members can't; an admin's removes the rule, backed up first, and the version history puts it back
	got := map[string]handler{}
	learnedRoutes(func(p string, hd handler) { got[p] = hd })
	req := withWho(httptest.NewRequest("POST", "/api/learned/acme/api/21/undo", strings.NewReader(`{"rule_key":"`+rule.RuleKey+`"}`)), &who{Email: "member@acme.com"})
	if _, err := got["POST /api/learned/{owner}/{repo}/{number}/undo"](httptest.NewRecorder(), req); err == nil || err.(codeErr).code != 403 {
		t.Fatalf("a member's undo: %v", err)
	}
	if w := do(t, h, "POST", "/api/learned/acme/api/21/undo", `{"rule_key":"`+rule.RuleKey+`"}`, tok); w.Code != 200 {
		t.Fatalf("undo: %d %s", w.Code, w.Body)
	}
	if strings.Contains(rulesOf("acme", "api"), "Nulls from loadUser") || !strings.Contains(rulesOf("acme", "api"), "Logger calls") {
		t.Fatalf("after undo: %q", rulesOf("acme", "api"))
	}
	if vs := ruleVersions("acme", "api"); len(vs) == 0 || vs[0].Note != "Undo: a rule from #21" {
		t.Fatalf("versions: %+v", vs)
	}
	if it := byLesson(t, learnedOf(t, h, "/api/reviews/lr1/learned"), "Nulls from loadUser"); it.Outcome != "removed" || it.RuleKey != "" {
		t.Fatalf("after undo: %+v", it)
	}
	if w := do(t, h, "POST", "/api/learned/acme/api/21/undo", `{"rule_key":"`+rule.RuleKey+`"}`, tok); w.Code != 404 {
		t.Fatalf("undo twice: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/dream/acme/api/restore", `{}`, tok); w.Code != 200 || !strings.Contains(rulesOf("acme", "api"), "Nulls from loadUser") {
		t.Fatalf("restore: %d %q", w.Code, rulesOf("acme", "api"))
	}
}

// A rule's pull requests come from its provenance only, each once: several after dreaming merged two rules, none for
// an older rule without one, and never a link in the rule's own text.
func TestRulePRs(t *testing.T) {
	cases := map[string][]string{
		"- Close bodies <!-- from https://github.com/acme/api/pull/12 (thread decided by dev); from https://github.com/acme/api/pull/40 fp=a,b at=x -->": {"acme/api#12", "acme/api#40"},
		"- See https://github.com/acme/api/pull/7 for why <!-- from learnings chat, 2026-01-02 at=x -->":                                                 {},
		"- An old rule without provenance": {},
		"- Shared <!-- from https://github.com/Acme/Web/pull/3; from https://github.com/acme/web/pull/3 (learnings chat) -->": {"Acme/Web#3"},
	}
	for line, want := range cases {
		var got []string
		for _, p := range rulePRs(line) {
			got = append(got, fmt.Sprintf("%s#%d", p.Repo, p.Number))
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: %v, want %v", line, got, want)
		}
	}
}

// The panel is read from the database alone: a GitHub that fails every request changes nothing and is never asked.
func TestLearnedWithoutGitHub(t *testing.T) {
	h, _, _ := hookEnv(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(502) }))
	t.Cleanup(srv.Close)
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })
	putReview(t, &Review{ID: "lr2", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 22, URL: "https://github.com/acme/api/pull/22"}})
	if err := addLearning("acme", "api", "Retries are bounded by the queue.", "https://github.com/acme/api/pull/22", &Finding{Fingerprint: "ffffffffffff"}); err != nil {
		t.Fatal(err)
	}
	if d := learnedOf(t, h, "/api/reviews/lr2/learned"); len(d.Items) != 1 || d.Items[0].Outcome != "rule" {
		t.Fatalf("panel: %+v", d)
	}
	learnedOf(t, h, "/api/learned/acme/api/22")
	if hits.Load() != 0 {
		t.Fatalf("asked GitHub %d times", hits.Load())
	}
}

// A merge's run on the Schedules page links to what the pull request taught.
func TestLearnMergedRunLinksToPanel(t *testing.T) {
	testHome(t)
	old, oldL := sched, learnFromMerged
	sched = newScheduler(defaultJobs()...)
	t.Cleanup(func() { sched, learnFromMerged = old, oldL })
	learnFromMerged = func(string, string, int, string) (int, error) { return 1, nil }
	learnMergedRun("acme/api", "acme", "api", 21, "main")
	if v := sched.view("learn-merged"); v.Last == nil || v.Last.Link != "#/learned/acme/api/21" {
		t.Fatalf("run: %+v", v.Last)
	}
}

// The signals hook_prism_own.go records read as what the person did on the pull request.
func TestSignalFromPrismOwn(t *testing.T) {
	for src, want := range map[string]string{"removed": "deleted prism's comment", "review_dismissed": "dismissed prism's review"} {
		d := Decision{Outcome: "dismissed", Source: src, By: "maintainer", Title: "Nil map write"}
		if !signalDecision(d) || !strings.Contains(signalFrom(d), "maintainer "+want) {
			t.Errorf("%s: %q", src, signalFrom(d))
		}
	}
}
