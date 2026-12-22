package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression checks for review correctness and prompt fixes.

func TestReadInTreeRefusesSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	os.MkdirAll(filepath.Join(tree, "src"), 0o755)
	os.WriteFile(filepath.Join(dir, "claude-token"), []byte("TOPSECRET"), 0o600)
	os.WriteFile(filepath.Join(tree, "src", "ok.js"), []byte("fine"), 0o644)
	os.Symlink("../../claude-token", filepath.Join(tree, "src", "x.js"))
	os.Symlink("..", filepath.Join(tree, "up"))
	os.Symlink("ok.js", filepath.Join(tree, "src", "alias.js"))
	env := newGateEnv(tree, "", nil, nil, presets["standard"])
	if l := env.Read("src/x.js"); l != nil {
		t.Errorf("file symlink out of the tree was read: %q", l)
	}
	if l := env.Read("up/claude-token"); l != nil {
		t.Errorf("directory symlink out of the tree was read: %q", l)
	}
	if l := env.Read("src/alias.js"); len(l) != 1 || l[0] != "fine" {
		t.Errorf("a symlink inside the tree should still read: %q", l)
	}
}

func TestDecideNeedsRefForNo(t *testing.T) {
	env := testEnv(map[string][]string{"a.js": {"1", "2", "3"}}, nil, map[string]map[int]bool{"a.js": {2: true}}, nil)
	yes, bare := Check{"yes", "a.js:2"}, Check{"no", ""}
	f := &Finding{Path: "a.js", Line: 2, Severity: "high", Category: "bug"}
	if s, _ := decide(f, Verdict{Checks: &Checks{bare, yes, yes, yes}, Verdict: "uncertain"}, env); s != "uncertain" {
		t.Errorf("present no without a ref and not refuted: %s", s)
	}
	// the model's own "refuted" doesn't stand in for the ref: a refuted finding is hidden
	if s, _ := decide(f, Verdict{Checks: &Checks{bare, yes, yes, yes}, Verdict: "refuted"}, env); s != "uncertain" {
		t.Errorf("present no with verdict refuted but no ref: %s", s)
	}
	if s, _ := decide(f, Verdict{Checks: &Checks{Check{"no", "a.js:3"}, yes, yes, yes}, Verdict: "refuted"}, env); s != "refuted" {
		t.Errorf("present no with a ref: %s", s)
	}
	f.Severity = "medium"
	if s, b := decide(f, Verdict{Checks: &Checks{yes, bare, yes, yes}, Verdict: "confirmed"}, env); s == "skipped" || b != "" {
		t.Errorf("introduced no without a ref must not skip as pre-existing: %s %s", s, b)
	}
	// an introduced "no" citing the line this PR added proves nothing about the code predating it
	if s, b := decide(f, Verdict{Checks: &Checks{yes, Check{"no", "a.js:2"}, yes, yes}, Verdict: "confirmed"}, env); s == "skipped" || b != "" {
		t.Errorf("introduced no on an added line: %s %s", s, b)
	}
	if s, b := decide(f, Verdict{Checks: &Checks{yes, Check{"no", "a.js:1-2"}, yes, yes}, Verdict: "confirmed"}, env); s != "skipped" || b != "pre_existing" {
		t.Errorf("introduced no on a range with an older line: %s %s", s, b)
	}
}

func TestGateAnchorOnAddedLineAndSimilarity(t *testing.T) {
	env := testEnv(map[string][]string{"a.js": {"function f(user) {", "  log(user.answers);", "}"}}, nil, map[string]map[int]bool{"a.js": {2: true}}, nil)
	f := &Finding{ID: "f1", Path: "a.js", Line: 2, Severity: "medium", Category: "bug", Title: "t", Confidence: 0.8, Status: "pending",
		Evidence: []Evidence{{Path: "a.js", Line: 1, Code: "function f(user) {"}}}
	if v := gate([]*Finding{f}, env, &Stats{}); len(v) != 1 || f.Bucket != "" {
		t.Errorf("anchor on an added line is not pre-existing: %s %q", f.Status, f.VerifierReason)
	}
	leak := &Finding{ID: "f2", Path: "a.js", Line: 2, Severity: "high", Category: "security", Title: "Answers logged on error", Body: "user answers logged via log", Confidence: 0.8, Status: "pending"}
	d := Decision{Category: "security", Title: leak.Title, Text: leak.Body, Outcome: "dismissed"}
	env.Dismissed = []Decision{d, d}
	if v := gate([]*Finding{leak}, env, &Stats{}); len(v) != 1 {
		t.Errorf("a high security finding must be verified despite similar dismissals: %s %q", leak.Status, leak.VerifierReason)
	}
}

func TestClassifyRetryDoesNotOutrankSubtype(t *testing.T) {
	if c := classifyResult(&resultLine{IsError: true, Subtype: "error_max_turns"}, nil, "rate_limit"); c != "max_turns" {
		t.Errorf("max_turns after a recovered 429: %s", c)
	}
	if c := classifyResult(nil, nil, "rate_limit"); c != "usage_limit" {
		t.Errorf("no result after rate-limit retries: %s", c)
	}
}

func TestKeptCategoriesNegation(t *testing.T) {
	k := keptCategories("Never flag a test, a smoke check, or a fixture as something to cut. Do not report convention issues.")
	if k["tests"] || k["convention"] {
		t.Errorf("forbidding a category must not keep it: %v", k)
	}
	if k := keptCategories("Do not report naming; always flag missing tests."); !k["tests"] {
		t.Errorf("a positive rule after a negative one: %v", k)
	}
}

func TestUnreadFilesReadWithoutLimit(t *testing.T) {
	tree := "/tmp/tree"
	files := parseDiff("diff --git a/big.js b/big.js\n--- a/big.js\n+++ b/big.js\n@@ -7400 +7400 @@\n-x\n+y\n")
	log := filepath.Join(t.TempDir(), "t.jsonl")
	os.WriteFile(log, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/tmp/tree/big.js"}}]}}`+"\n"), 0o644)
	if got := unreadFiles([]string{log}, tree, files); len(got) != 1 {
		t.Errorf("a Read without limit covers about 2000 lines, not line 7400: %v", got)
	}
}

func TestVotesErrorsAndCorrectedLine(t *testing.T) {
	env := testEnv(map[string][]string{"a.js": {"1", "2", "3", "4", "5"}}, nil, map[string]map[int]bool{"a.js": {2: true, 3: true}}, nil)
	yes := Check{"yes", "a.js:2"}
	f := &Finding{Path: "a.js", Line: 2, Severity: "high", Category: "bug", Confidence: 0.5}
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, yes, yes}, Reason: "real", Confidence: 0.8}, {Error: "canceled", ErrorClass: "other"}}, env)
	if f.Status != "verified" || strings.Contains(f.VerifierReason, "plit vote") {
		t.Errorf("an errored second vote is not a split: %s %q", f.Status, f.VerifierReason)
	}
	f = &Finding{Path: "a.js", Line: 2, Severity: "high", Category: "bug", Confidence: 0.5}
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, yes, yes}, Confidence: 0.8, CorrectedLine: 400}}, env)
	if f.Line != 2 {
		t.Errorf("a corrected line past EOF must be ignored: %d", f.Line)
	}
}

func TestImpactNoNotPreselected(t *testing.T) {
	f := &Finding{Severity: "low", Status: "verified", InDiff: true, Confidence: 0.9, Checks: &Checks{Impact: Check{"no", "a.js:1"}}}
	finalize([]*Finding{f}, &Stats{}, nil)
	if f.Selected {
		t.Error("impact no (taste or a learning) must not be preselected")
	}
}

func TestCompareFlagsMissingCase(t *testing.T) {
	prev := EvalReport{Cases: []CaseResult{{Name: "a", High: 1, HighFound: 1}}, Total: EvalMetrics{HighRecall: 1}}
	if _, bad := compareReports(prev, EvalReport{Total: EvalMetrics{HighRecall: 1}}); !bad {
		t.Error("a case with high expectations that stopped replaying is a regression")
	}
}

func TestFormatExistingCapsAndSkipsBots(t *testing.T) {
	var cs []ghComment
	for i := 0; i < 100; i++ {
		c := ghComment{Body: strings.Repeat("old ", 100)}
		cs = append(cs, c)
	}
	bot := ghComment{Body: "coverage report <!-- prism:fp=0123456789ab -->"}
	bot.User.Type = "Bot"
	newest := ghComment{Body: "newest human comment"}
	cs = append(cs, bot, newest)
	text, fps := formatExisting(cs, "")
	if len(text) > maxExisting+600 || !strings.HasPrefix(strings.TrimPrefix(text, "- "), "PR conversation") || !strings.Contains(strings.SplitN(text, "\n", 2)[0], "newest") {
		t.Errorf("existing comments: %d chars, starts %q", len(text), text[:min(len(text), 80)])
	}
	if strings.Contains(text, "coverage report") || !fps["0123456789ab"] {
		t.Error("bots are not listed, but their fp markers still count")
	}
}

func TestRepoInstructionsHonourExcludeAgent(t *testing.T) {
	tree, _ := fixtureRepo(t, map[string]string{
		".github/instructions/tests.instructions.md": "---\napplyTo: \"**\"\nexcludeAgent: \"code-review\"\n---\nTEST RULES",
		".github/instructions/api.instructions.md":   "---\napplyTo: \"**\"\n---\nAPI RULES",
		"a.js": "x",
	}, map[string]string{"a.js": "y"})
	got, _ := repoInstructions(tree, "origin/main", []string{"a.js"}, 30000)
	if strings.Contains(got, "TEST RULES") || !strings.Contains(got, "API RULES") {
		t.Errorf("instructions:\n%s", got)
	}
}

// in deep, a failed shard no longer throws away the shards that succeeded; a usage limit still stops.
func TestDeepKeepsSucceededShards(t *testing.T) {
	testHome(t)
	base, head := map[string]string{}, map[string]string{}
	for i := 0; i < 42; i++ {
		p := fmt.Sprintf("%s/f%d.js", []string{"api", "lib", "ui"}[i%3], i)
		base[p], head[p] = "a\n", "b\n"
	}
	tree, mb := fixtureRepo(t, base, head)
	diff, _ := git(tree, "diff", mb, "HEAD")
	for _, class := range []string{"max_turns", "usage_limit"} {
		old := runModel
		runModel = func(ctx context.Context, cr ModelRun, out any) error {
			if o, ok := out.(*rawReview); ok {
				if strings.Contains(cr.Prompt, "shard 2 of") {
					return &ModelError{Class: class, Msg: "boom"}
				}
				*o = rawReview{Summary: "s"}
			}
			return nil
		}
		r := &Review{ID: "o-r-9-" + class, Status: "running", depth: "deep", PR: PRInfo{Owner: "o", Repo: "r", Number: 9}}
		err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff})
		runModel = old
		if class == "usage_limit" {
			if err == nil {
				t.Error("a usage limit in one shard must still stop the review")
			}
			continue
		}
		if err != nil || r.Status != "done" || r.Coverage == nil || len(r.Coverage.UnreadFiles) < 10 {
			t.Errorf("partial deep review: err=%v status=%s coverage=%+v", err, r.Status, r.Coverage)
		}
	}
}

// eval -live (pin) is a first review: no earlier runs, no relabelling of newer reviews.
func TestPinnedReviewIgnoresEarlierRuns(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{"a.js": numbered(10, nil)}, map[string]string{"a.js": numbered(10, map[int]string{5: "line 5 changed"})})
	head := mustGit(t, tree, "rev-parse", "HEAD")
	diff := mustGit(t, tree, "diff", mb, head) + "\n"
	f := &Finding{ID: "f1", Path: "a.js", Line: 5, Severity: "medium", Category: "bug", Title: "Five is wrong", Status: "verified", Outcome: "posted",
		InDiff: true, Fingerprint: fingerprint("a.js", "Five is wrong")}
	prev := prevReview(t, "o-r-1-later", "ffffffffffffffffffffffffffffffffffffffff", diff, f)
	prev.Submitted = &Submitted{URL: "u"}
	old := runModel
	defer func() { runModel = old }()
	runModel = func(ctx context.Context, cr ModelRun, out any) error {
		switch o := out.(type) {
		case *rawReview:
			if strings.Contains(cr.Prompt, "Five is wrong") {
				t.Error("a pinned review must not see earlier runs")
			}
			*o = rawReview{Summary: "s", Findings: []rawFinding{{Path: "a.js", Line: 5, Severity: "medium", Category: "bug", Title: "Five is wrong", Body: "b",
				Confidence: 0.8, Evidence: []Evidence{{Path: "a.js", Line: 5, Code: "line 5 changed"}}}}}
		case *Verdict:
			c := Check{"yes", "a.js:5"}
			*o = Verdict{Reason: "r", Checks: &Checks{c, c, c, c}, Verdict: "confirmed", Confidence: 0.9}
		}
		return nil
	}
	r := &Review{ID: "o-r-1-pinned", Status: "running", pin: head, PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff}); err != nil {
		t.Fatal(err)
	}
	if len(r.Findings) != 1 || r.Findings[0].Status != "verified" {
		t.Errorf("the case's own finding must be verified, not gated as already posted: %+v", r.Findings[0])
	}
	if f.Outcome != "posted" {
		t.Errorf("a pinned review must not relabel other reviews: %s", f.Outcome)
	}
}

// a refuted finding is raised again once a later push changes its lines.
func TestRefutedReopensWhenItsLinesChange(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{"a.js": numbered(30, nil)}, map[string]string{"a.js": numbered(30, map[int]string{5: "line 5 changed", 25: "line 25 changed"})})
	head1 := mustGit(t, tree, "rev-parse", "HEAD")
	diff1 := mustGit(t, tree, "diff", mb, head1) + "\n"
	os.WriteFile(filepath.Join(tree, "a.js"), []byte(numbered(30, map[int]string{5: "line 5 changed again", 25: "line 25 changed"})), 0o644)
	mustGit(t, tree, "commit", "-qam", "push")
	head2 := mustGit(t, tree, "rev-parse", "HEAD")
	diff2 := mustGit(t, tree, "diff", mb, head2) + "\n"
	mk := func(line int, title string) *Finding {
		return &Finding{ID: "f", Path: "a.js", Line: line, Severity: "medium", Category: "bug", Title: title, Status: "refuted", InDiff: true, Fingerprint: fingerprint("a.js", title)}
	}
	prevReview(t, "o-r-1-prev", head1, diff1, mk(5, "Five is wrong"), mk(25, "Twenty five is wrong"))
	old := runModel
	defer func() { runModel = old }()
	runModel = func(ctx context.Context, cr ModelRun, out any) error {
		switch o := out.(type) {
		case *rawReview:
			*o = rawReview{Summary: "s", Findings: []rawFinding{
				{Path: "a.js", Line: 5, Severity: "medium", Category: "bug", Title: "Five is wrong", Body: "b", Confidence: 0.8, Evidence: []Evidence{{Path: "a.js", Line: 5, Code: "line 5 changed again"}}},
				{Path: "a.js", Line: 25, Severity: "medium", Category: "bug", Title: "Twenty five is wrong", Body: "b", Confidence: 0.8, Evidence: []Evidence{{Path: "a.js", Line: 25, Code: "line 25 changed"}}},
			}}
		case *Verdict:
			c := Check{"yes", "a.js:5"}
			*o = Verdict{Reason: "r", Checks: &Checks{c, c, c, c}, Verdict: "confirmed", Confidence: 0.9}
		}
		return nil
	}
	r := &Review{ID: "o-r-1-new", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff2}); err != nil {
		t.Fatal(err)
	}
	for _, f := range r.Findings {
		want := map[int]string{5: "verified", 25: "skipped"}[f.Line]
		if f.Status != want {
			t.Errorf("line %d: %s (%s), want %s", f.Line, f.Status, f.VerifierReason, want)
		}
	}
}
