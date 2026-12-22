package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPRMention(t *testing.T) {
	for in, want := range map[string]int{
		"In #42, deleting a user said ok":                        42,
		"see https://github.com/acme/api/pull/7 please":          7,
		"https://github.com/other/repo/pull/7 is another repo":   0,
		"PR 12 shipped a bug":                                    12,
		"no pull request here, just C# code and issue-3":         0,
		"(#5) and then #6":                                       5,
		"https://github.com/other/repo/pull/7 but really #8 too": 8,
	} {
		if got := prMention(in, "acme", "api"); got != want {
			t.Errorf("%q: %d, want %d", in, got, want)
		}
	}
}

// Rules change only when an admin applies a proposal: edits keep the rule's provenance, removals go to the archive,
// and a rule that changed since the proposal is refused rather than guessed at.
func TestApplyRuleChanges(t *testing.T) {
	authServer(t)
	putRules("acme", "api", "# notes\n- Check rowCount. <!-- from https://x/pull/1 at=t -->\n- Old rule.\n")
	if got := numberedRules(rulesList(rulesOf("acme", "api"))); got != "R1: Check rowCount.\nR2: Old rule.\n" {
		t.Fatalf("numbered: %q", got)
	}
	err := applyRuleChanges("acme", "api", []RuleChange{
		{Op: "edit", Old: "Check rowCount.", Text: "Check the affected row count of writes."},
		{Op: "remove", Old: "Old rule.", Why: "duplicate"},
		{Op: "add", Text: "Flag privileged helpers with no caller.", Category: "security"},
	}, "learnings chat")
	if err != nil {
		t.Fatal(err)
	}
	doc := rulesOf("acme", "api")
	if !strings.Contains(doc, "# notes\n- Check the affected row count of writes. <!-- from https://x/pull/1 at=t edited=") ||
		strings.Contains(doc, "Old rule.") || !strings.Contains(doc, "- Flag privileged helpers with no caller. <!-- from learnings chat fp= cat=security") {
		t.Fatalf("rules:\n%s", doc)
	}
	if a := docText("acme", "api", "archive"); !strings.Contains(a, "- Old rule. <!-- removed: duplicate -->") {
		t.Fatalf("archive: %q", a)
	}
	if err := applyRuleChanges("acme", "api", []RuleChange{{Op: "remove", Old: "Check rowCount."}}, "x"); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("stale change: %v", err)
	}
	// a second proposal adding the same rule: not added twice
	if err := applyRuleChanges("acme", "api", []RuleChange{{Op: "add", Text: "Flag  privileged helpers with no caller."}}, "learnings chat"); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(rulesOf("acme", "api"), "Flag privileged helpers"); n != 1 {
		t.Fatalf("the same rule added %d times", n)
	}
	// an edit of a line with no provenance says where the edit came from, not "learnings chat"
	putRules("acme", "api", "- Bare rule.\n")
	if _, err := applyRuleChangesAs("acme", "api", []RuleChange{{Op: "edit", Old: "Bare rule.", Text: "Tidier rule."}}, "nightly dreaming, 2026-01-01", ruleMeta{Source: srcDream + ":tidy"}); err != nil {
		t.Fatal(err)
	}
	if doc := rulesOf("acme", "api"); !strings.Contains(doc, "- Tidier rule. <!-- from nightly dreaming, 2026-01-01 edited=") {
		t.Fatalf("edit's provenance: %q", doc)
	}
}

// A message about a PR: prism reads that PR (stubbed), the live run shows what it does, its answer carries a
// proposal that names rules by number, and applying the kept, reworded changes is what changes the rules.
func TestLearnChat(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	oldF, oldR, oldT := fetchPRContext, runModel, learnTree
	t.Cleanup(func() { fetchPRContext, runModel, learnTree = oldF, oldR, oldT })
	learnTree = func(o, n string) (string, error) { return t.TempDir(), nil }
	fetchPRContext = func(o, n string, num int) (*prContext, error) {
		pr := &ghPR{Number: num, Title: "Admin tools"}
		return &prContext{PR: pr, Tree: t.TempDir(), Diff: "+x", Human: "- alice on admin.js:6: no permission check"}, nil
	}
	rv := &Review{ID: "acme-api-2-1", Status: "done", CreatedAt: "2026-12-01T00:00:00Z", PR: PRInfo{Owner: "acme", Repo: "api", Number: 2}, Summary: "Adds admin tools."}
	putReview(t, rv)
	putRules("acme", "api", "- Old vague rule.\n")
	release := make(chan struct{})
	var prompt string
	runModel = func(_ context.Context, r ModelRun, out any) error {
		prompt = r.Prompt
		r.Activity("Read admin.js")
		r.Thought("Neither helper takes a caller.")
		<-release
		return json.Unmarshal([]byte(`{"reply":"Found it in `+"`admin.js:3`"+`.","changes":[
		  {"op":"add","rule":"","text":"Flag privileged helpers that take no caller.","why":"deleteUser","category":"security"},
		  {"op":"edit","rule":"R1","text":"A sharper rule.","why":"vague","category":"convention"},
		  {"op":"remove","rule":"R9","text":"","why":"no such rule","category":"other"}],
		  "regression":{"pr":2,"path":"admin.js","start_line":3,"end_line":12}}`), out)
	}

	w := do(t, h, "POST", "/api/learnings/acme/api/chat", `{"message":"In #2 nobody checks who calls deleteUser"}`, tok)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"running"`) {
		t.Fatalf("send: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat", `{"message":"again"}`, tok); w.Code != 409 {
		t.Fatalf("second message while answering: %d", w.Code)
	}
	waitFor(t, "live steps", func() bool {
		w := do(t, h, "GET", "/api/learnings/acme/api/chat", "", tok)
		return strings.Contains(w.Body.String(), "Neither helper takes a caller.") && strings.Contains(w.Body.String(), "Read admin.js")
	})
	close(release)
	waitFor(t, "the answer", func() bool { ms := loadLearnChat("acme", "api"); return len(ms) == 2 })
	for _, want := range []string{"R1: Old vague rule.", "nobody checks who calls deleteUser", "alice on admin.js:6", "PR #2"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt lacks %q", want)
		}
	}
	a := loadLearnChat("acme", "api")[1]
	p := a.Proposal
	if a.Role != "prism" || a.PR != 2 || len(a.Steps) < 3 || p == nil || p.Status != "pending" || len(p.Changes) != 2 ||
		p.Changes[1].Old != "Old vague rule." || p.Regression == nil || p.Regression.ReviewID != rv.ID {
		t.Fatalf("answer: %+v %+v", a, p)
	}
	if rulesOf("acme", "api") != "- Old vague rule.\n" {
		t.Fatal("rules changed before anyone applied them")
	}

	body := fmt.Sprintf(`{"action":"apply","changes":[{"i":0,"text":%q}],"eval":true}`, "Flag privileged helpers that take no caller or role.")
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+a.ID, body, tok); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	doc := rulesOf("acme", "api")
	if !strings.Contains(doc, "- Old vague rule.") || !strings.Contains(doc, "- Flag privileged helpers that take no caller or role. <!-- from https://github.com/acme/api/pull/2 (learnings chat)") {
		t.Fatalf("rules after apply:\n%s", doc)
	}
	p = loadLearnChat("acme", "api")[1].Proposal
	if p.Status != "applied" || len(p.Kept) != 1 || p.EvalCase == "" {
		t.Fatalf("after apply: %+v", p)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+a.ID, `{"action":"discard"}`, tok); w.Code != 409 {
		t.Fatalf("decided twice: %d", w.Code)
	}
}

// Repository path segments become paths under <data>/repos: "..", even percent-encoded, is refused on every
// learnings and dream route, and ensureClone never deletes a directory it did not create.
func TestRepoRoutesRefuseDotDot(t *testing.T) {
	testHome(t)
	loadSettings()
	seedAdmin(t)
	h := routes("tok")
	for _, c := range [][2]string{
		{"POST", "/api/learnings/%2E%2E/%2E%2E/chat"},
		{"GET", "/api/learnings/%2E%2E/%2E%2E/chat"},
		{"GET", "/api/learnings/%2E%2E/reviews"},
		{"PUT", "/api/learnings/%2E%2E/%2E%2E"},
		{"GET", "/api/learnings/%2E%2E/%2E%2E/versions"},
		{"POST", "/api/learnings/%2E%2E/%2E%2E/import"},
		{"GET", "/api/dream/%2E%2E/%2E%2E"},
		{"POST", "/api/dream/%2E%2E/%2E%2E"},
		{"POST", "/api/dream/%2E%2E/%2E%2E/apply"},
		{"POST", "/api/dream/%2E%2E/%2E%2E/discard"},
		{"POST", "/api/dream/%2E%2E/%2E%2E/restore"},
	} {
		if code, out := call(t, h, c[0], c[1], map[string]string{"message": "hi"}); code != 400 {
			t.Errorf("%s %s: %d %v", c[0], c[1], code, out)
		}
	}

	parent := filepath.Dir(dataDir())
	keep := filepath.Join(parent, "keep.txt")
	os.WriteFile(keep, []byte("x"), 0o644)
	if err := ensureClone(filepath.Join(dataDir(), "repos", "..", ".."), "..", "..", "file:///nonexistent", func(string) {}); err == nil {
		t.Fatal("a clone outside <data>/repos must be refused")
	}
	pre := filepath.Join(dataDir(), "repos", "o", "pre")
	os.MkdirAll(pre, 0o755)
	os.WriteFile(filepath.Join(pre, "f"), []byte("x"), 0o644)
	if err := ensureClone(pre, "o", "pre", "file:///nonexistent", func(string) {}); err == nil {
		t.Fatal("clone of a bad url must fail")
	}
	if _, err := os.Stat(filepath.Join(pre, "f")); err != nil {
		t.Fatal("a failed clone must not delete a directory that existed before it")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("the data folder's parent was touched")
	}
}
