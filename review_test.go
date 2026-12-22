package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParsePRRef(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/acme/api/pull/5502":         "acme/api#5502",
		"https://github.com/acme/api/pull/5502/files#x": "acme/api#5502",
		" acme/api#7 ": "acme/api#7",
	} {
		o, n, num, err := parsePRRef(in)
		if got := o + "/" + n + "#" + itoa(num); err != nil || got != want {
			t.Errorf("parsePRRef(%q) = %q, %v", in, got, err)
		}
	}
	if _, _, _, err := parsePRRef("https://github.com/x/y/issues/3"); err == nil {
		t.Error("issue link accepted")
	}
	// owner and name become paths under <data> (clones, review folders) and GitHub API paths
	for _, in := range []string{"https://github.com/../y/pull/3", "https://github.com/x/../pull/3", "../x#3", "x/.#3"} {
		if o, n, _, err := parsePRRef(in); err == nil {
			t.Errorf("parsePRRef(%q) = %q/%q, want an error", in, o, n)
		}
	}
}

func TestSafeSegment(t *testing.T) {
	for s, want := range map[string]bool{"acme": true, "my-repo.js": true, "a..b": true, "_x": true, strings.Repeat("a", 100): true,
		"": false, ".": false, "..": false, "a/b": false, `a\b`: false, "a b": false, "é": false, "a?b": false, "a\x00": false,
		strings.Repeat("a", 101): false, "x\n": false} {
		if safeSegment(s) != want {
			t.Errorf("safeSegment(%q) = %v, want %v", s, !want, want)
		}
	}
}

func TestNormPath(t *testing.T) {
	for in, want := range map[string]string{"./a/b.js": "a/b.js", "b/a.js": "a.js", "/repo/a/../c.js": "c.js", "a.js": "a.js"} {
		if got := normPath("/repo", in); got != want {
			t.Errorf("normPath(%q) = %q, want %q", in, got, want)
		}
	}
	// a real top-level b/ folder keeps its name
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "b", "web"), 0o755)
	os.WriteFile(filepath.Join(root, "b", "web", "token.go"), []byte("package web\n"), 0o644)
	if got := normPath(root, "b/web/token.go"); got != "b/web/token.go" {
		t.Errorf("a path under b/: %q", got)
	}
	if got := normPath(root, "b/a.js"); got != "a.js" {
		t.Errorf("the diff prefix: %q", got)
	}
}

func TestFillAndFingerprint(t *testing.T) {
	if got := fill("a {{x}} {{missing}}!", map[string]string{"x": "$1 {{y}}"}); got != "a $1 {{y}} !" {
		t.Errorf("fill = %q", got)
	}
	if fingerprint("a.js", "Null deref on `user`!") != fingerprint("a.js", "null DEREF on user") {
		t.Error("fingerprint should ignore case/punctuation")
	}
}

func TestRenderCommentFence(t *testing.T) {
	f := &Finding{Severity: "high", Category: "bug", Title: "Boom", Body: "why", Confidence: 0.9, Status: "verified",
		InDiff: true, Suggestion: "const s = ```x```;\n", Fingerprint: "abc"}
	md := renderComment(f)
	if !strings.Contains(md, "````suggestion\nconst s = ```x```;\n````") || !strings.Contains(md, "Verified") || !strings.Contains(md, "**Boom.**") || !strings.Contains(md, "Prompt for AI agents") {
		t.Errorf("bad comment:\n%s", md)
	}
	f.InDiff = false
	if strings.Contains(renderComment(f), "```suggestion") {
		t.Error("suggestion block outside the diff")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// TestReviewPipelineWithStubbedClaude drives everything after the GitHub fetch on a temp repo. Claude is a stub:
// it returns a canned review (a duplicate pair, a noise finding, a bad quote, a flow finding) and canned verdicts.
func TestReviewPipelineWithStubbedClaude(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{
		"api/models/Order.js":           "module.exports = {\n  attributes: {\n    user: { model: 'user' },\n    notes: { type: 'json' },\n  },\n};\n",
		"api/services/BillingClient.js": "exports.handleRequest = function (opts, cb) {\n  request.post({ url: process.env.billing_host, json: opts.body }, function (err, res, body) {\n    if (err) {\n      logger.error('Billing failed ' + JSON.stringify(body));\n    }\n    cb(err, body);\n  });\n};\n",
		"api/services/Count.js":         "exports.count = function (x) {\n  return x.length;\n};\n",
	}, map[string]string{
		"api/services/CheckoutService.js": "exports.saveNotes = function (user, order, cb) {\n  const order_notes = order.notes;\n  BillingClient.handleRequest({ body: { order_notes: order_notes } }, cb);\n};\n",
		"api/services/Count.js":           "exports.count = function (x) {\n  if (!x) return 0;\n  return x.length + 1;\n};\n",
	})
	diff, _ := git(tree, "diff", mb, "HEAD")
	gsvc := "api/services/CheckoutService.js"
	canned := rawReview{Summary: "Saves order notes.", Risk: "high", RiskReason: "Order notes reach a log.", Walkthrough: []WalkItem{{Path: gsvc, Change: "new"}},
		Findings: []rawFinding{
			{Path: gsvc, Line: 3, Severity: "high", Category: "security", Title: "Order notes logged on billing error", Body: "order notes reach logger.error via handleRequest",
				Confidence: 0.6, Evidence: []Evidence{{Path: gsvc, Line: 3, Code: "BillingClient.handleRequest({ body: { order_notes: order_notes } }, cb);"}},
				Flow: &Flow{Family: "confidentiality", Source: FlowStep{Label: "SENSITIVE", Path: gsvc, Line: 2, Code: "const order_notes = order.notes;"},
					Hops: []FlowStep{{Path: gsvc, Line: 3, Code: "BillingClient.handleRequest({ body: { order_notes: order_notes } }, cb);"}},
					Sink: FlowStep{Kind: "log", Path: "api/services/BillingClient.js", Line: 4, Code: "logger.error('Billing failed ' + JSON.stringify(body));"}}},
			{Path: gsvc, Line: 3, Severity: "medium", Category: "security", Title: "Billing error log leaks order notes", Body: "order notes reach logger.error via handleRequest on error",
				Confidence: 0.5, Evidence: []Evidence{{Path: gsvc, Line: 3, Code: "BillingClient.handleRequest({ body: { order_notes: order_notes } }, cb);"}}},
			{Path: "api/services/Count.js", Line: 3, Severity: "low", Category: "tests", Title: "No test for count", Body: "add a test", Confidence: 0.9,
				Evidence: []Evidence{{Path: "api/services/Count.js", Line: 3, Code: "return x.length + 1;"}}},
			{Path: "api/services/Count.js", Line: 3, Severity: "medium", Category: "bug", Title: "Off by one in count", Body: "returns length + 1", Confidence: 0.8,
				Suggestion: "  return x.length;", Evidence: []Evidence{{Path: "api/services/Count.js", Line: 3, Code: "return x.length + 1;"}}},
			{Path: "api/services/Count.js", Line: 2, Severity: "high", Category: "bug", Title: "Invented problem", Body: "not real", Confidence: 0.9,
				Evidence: []Evidence{{Path: "api/services/Count.js", Line: 2, Code: "this line does not exist"}}},
		}}
	canned.Checklist = append(canned.Checklist, struct {
		Item    string `json:"item"`
		Status  string `json:"status"`
		Finding int    `json:"finding"`
	}{"No PII in logs", "fail", 2}) // points at the duplicate that gets merged away

	var mu sync.Mutex
	var order []string
	verifyCalls := 0
	reviewDir := ""
	old := runModel
	defer func() { runModel = old }()
	runModel = func(ctx context.Context, cr ModelRun, out any) error {
		if strings.Contains(cr.Prompt, "{{") {
			t.Errorf("unfilled template variable in prompt:\n%s", cr.Prompt[strings.Index(cr.Prompt, "{{"):][:40])
		}
		if len(cr.AddDirs) != 1 || filepath.Base(cr.AddDirs[0]) != "ctx" {
			t.Errorf("agents must only get the ctx dir, got %v", cr.AddDirs)
		}
		if cr.MaxBudgetUSD <= 0 || cr.Effort == "" {
			t.Errorf("budget/effort not set: %+v", cr)
		}
		switch out := out.(type) {
		case *rawReview:
			reviewDir = filepath.Dir(cr.Log)
			if cr.MaxTurns != 2*presets["standard"].turnsFor(parseDiff(diff)) || !strings.Contains(cr.Prompt, "L3+ ") || !strings.Contains(cr.Prompt, "BillingClient.js:4") {
				t.Errorf("review run: max turns %d, prompt lacks annotated diff or leads", cr.MaxTurns)
			}
			os.WriteFile(cr.Log, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"`+filepath.Join(tree, gsvc)+`"}}]}}`+"\n"), 0o644)
			*out = canned
		case *Explainer:
			if cr.Model != fastTier {
				t.Errorf("standard explainer model = %q", cr.Model)
			}
			out.Story = "story"
		case *Verdict:
			mu.Lock()
			verifyCalls++
			n := verifyCalls
			order = append(order, fmt.Sprintf("start %d", n))
			mu.Unlock()
			if n == 1 {
				time.Sleep(30 * time.Millisecond)
				mu.Lock()
				order = append(order, "first started")
				mu.Unlock()
				cr.Started()
			}
			yes := Check{"yes", gsvc + ":3"}
			switch {
			case strings.Contains(cr.Prompt, "Order notes logged"):
				if cr.Model != "" || !strings.Contains(cr.Prompt, "Data-flow checklist") {
					t.Errorf("flow finding must be verified on Opus with the taint checklist (model %q)", cr.Model)
				}
				*out = Verdict{Reason: "reaches the log", Checks: &Checks{yes, yes, yes, yes}, Verdict: "confirmed", Confidence: 0.85}
			case strings.Contains(cr.Prompt, "Off by one"):
				f := false
				*out = Verdict{Reason: "real", Checks: &Checks{Check{"yes", "api/services/Count.js:3"}, Check{"yes", "api/services/Count.js:3"}, Check{"yes", "api/services/Count.js:3"}, Check{"yes", "api/services/Count.js:3"}},
					Verdict: "confirmed", Confidence: 0.9, SuggestionOK: &f}
			default:
				t.Errorf("unexpected verification: %s", cr.Prompt[len(cr.Prompt)-300:])
			}
		}
		return nil
	}

	r := &Review{ID: "o-r-1-test", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1}}
	in := prInput{Tree: tree, BaseRef: "origin/main", MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff, Title: "t", Body: "b"}
	if err := r.review(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if reviewDir != r.dir() || r.Status != "done" || r.Preset == nil || r.Preset.Name != "standard" || r.Explainer == nil {
		t.Fatalf("review: status %s preset %+v", r.Status, r.Preset)
	}
	by := map[string]*Finding{}
	for _, f := range r.Findings {
		by[f.Title] = f
	}
	flow := by["Order notes logged on billing error"]
	if flow == nil || flow.Status != "verified" || flow.Reports != 2 || flow.Confidence != 0.85 || !flow.Selected || !strings.Contains(flow.Comment, "Data flow:") {
		t.Errorf("flow finding: %+v", flow)
	}
	if f := by["No test for count"]; f.Status != "skipped" || f.Selected {
		t.Errorf("noise finding: %+v", f)
	}
	if f := by["Off by one in count"]; f.Status != "verified" || f.Suggestion != "" {
		t.Errorf("suggestion_ok=false must drop only the suggestion: %+v", f)
	}
	if f := by["Invented problem"]; f.Status != "uncertain" || !strings.Contains(f.VerifierReason, "not found") {
		t.Errorf("bad quote: %+v", f)
	}
	if verifyCalls != 2 || r.Stats.Merged != 1 || r.Stats.Verified != 2 {
		t.Errorf("verify calls %d, stats %+v", verifyCalls, r.Stats)
	}
	if order[0] != "start 1" || order[1] != "first started" {
		t.Errorf("verifiers 2..n must wait for the first one's first event: %v", order)
	}
	if len(r.Checklist) != 1 || r.Checklist[0].FindingID != flow.ID {
		t.Errorf("checklist should point at the merged finding: %+v", r.Checklist)
	}
	if r.Coverage == nil || strings.Join(r.Coverage.UnreadFiles, ",") != "api/services/Count.js" {
		t.Errorf("coverage = %+v", r.Coverage)
	}
	vb, err := os.ReadFile(filepath.Join(r.dir(), "verdicts.json"))
	var verdicts map[string][]Verdict
	if err != nil || json.Unmarshal(vb, &verdicts) != nil || len(verdicts[verdictKey(flow)]) != 1 {
		t.Errorf("verdicts.json: %v %s", err, vb)
	}
	for _, name := range []string{"ctx/pr.diff", "ctx/functions.diff", "ctx/taint-leads.md", "ctx/catalog.md", "raw-review.json"} {
		if _, err := os.Stat(filepath.Join(r.dir(), name)); err != nil {
			t.Errorf("missing %s", name)
		}
	}
	if !strings.Contains(r.SummaryBody, "Not inspected beyond the diff") {
		t.Error("summary should list files not inspected")
	}
}

// An old review.json (today's shape) loads, re-renders and marshals without any of the new fields.
func TestOldReviewJSONLoads(t *testing.T) {
	old := `{"id":"acme-api-1-20260101-000000","status":"done","created_at":"2026-01-01T00:00:00Z","model":"opus","phase":"done",
"input_url":"x","pr":{"owner":"acme","repo":"api","number":1,"title":"t","url":"u","author":"a","author_avatar":"","base":"main","head_ref":"h","head_sha":"abcdef0123","body":"","additions":1,"deletions":0,"changed_files":1,"draft":false},
"summary":"s","risk":"low","risk_reason":"r","walkthrough":[{"path":"a.js","change":"c"}],"checklist":[{"item":"No PII","status":"pass"},{"item":"Auth","status":"fail","finding_id":"f1"}],
"questions":[],"findings":[{"id":"f1","path":"a.js","line":2,"severity":"high","category":"security","title":"PII logged","body":"b","confidence":0.8,"status":"verified","verifier_reason":"yes","in_diff":true,"selected":true,"comment":"c","fingerprint":"0123456789ab"}],
"stats":{"raised":1,"verified":1,"refuted":0,"uncertain":0,"low_confidence":0,"over_cap":0},"files":[],"explainer":null,"summary_body":"x"}`
	r := &Review{}
	if err := json.Unmarshal([]byte(old), r); err != nil {
		t.Fatal(err)
	}
	for _, f := range r.Findings {
		f.Comment = renderComment(f)
	}
	r.SummaryBody = renderBody(r)
	b, _ := json.Marshal(r)
	for _, k := range []string{`"evidence"`, `"flow"`, `"bucket"`, `"reports"`, `"checks"`, `"preset"`, `"usage_warning"`, `"coverage"`, `"merged"`, `"gated"`, `"repo":""`, `"runs"`, `"timings"`, `"outcome"`, `"edit_ratio"`, `"event"`} {
		if strings.Contains(string(b), k) {
			t.Errorf("old review re-marshals with new field %s", k)
		}
	}
	if !strings.Contains(r.SummaryBody, "1 no issue found") || strings.Contains(r.SummaryBody, "✅") {
		t.Errorf("pass rows must be counted, not shown as checked:\n%s", r.SummaryBody)
	}
	if !strings.Contains(r.Findings[0].Comment, "Verified") {
		t.Error("re-rendered comment")
	}
}

func TestPromptTemplatesFillCompletely(t *testing.T) {
	re := regexp.MustCompile(`\{\{(\w+)\}\}`)
	provided := map[string][]string{
		"review.md": {"ctx", "turns", "stop_at", "lead_calls", "catalog", "instructions", "learnings", "scope", "stat", "title", "body", "issues", "existing", "previous", "focus", "leads", "callers", "dependents", "diff", "rest", "related", "must_follow"},
		"verify.md": {"ctx", "reachable_rule", "instructions", "learnings", "catalog", "flow_checklist", "lens", "finding", "evidence", "gate_notes", "hunk", "related", "dependents"},
	}
	for name, keys := range provided {
		have := map[string]bool{}
		for _, k := range keys {
			have[k] = true
		}
		tpl := prompt(name)
		for _, m := range re.FindAllStringSubmatch(tpl, -1) {
			if !have[m[1]] {
				t.Errorf("%s uses {{%s}}, which the pipeline does not fill", name, m[1])
			}
		}
		// static blocks first, per-PR / per-finding content last, so runs share a cached prefix
		if strings.Index(tpl, "{{instructions}}") > strings.Index(tpl, map[string]string{"review.md": "{{diff}}", "verify.md": "{{finding}}"}[name]) {
			t.Errorf("%s: dynamic content before the static blocks", name)
		}
	}
}

func TestRenderFlowAndPreExisting(t *testing.T) {
	f := &Finding{Severity: "high", Category: "security", Title: "Leak", Body: "b", Status: "verified", InDiff: true, Fingerprint: "x",
		Flow: &Flow{Source: FlowStep{Label: "SENSITIVE.payment", Path: "a.js", Line: 2, Note: "cardNumber"}, Hops: []FlowStep{{Path: "b.js", Line: 9, Note: "passed as opts.body"}},
			Sink: FlowStep{Kind: "log", Path: "c.js", Line: 4}, Sanitizers: []FlowSanitizer{{Name: "getFormatString", Covers: "no", Why: "objects pass through"}}}}
	md := renderComment(f)
	for _, want := range []string{"Data flow:", "**source** (SENSITIVE.payment) `a.js:2`: cardNumber", "1. hop `b.js:9`", "**sink** (log) `c.js:4`", "`getFormatString` ✗"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
	r := &Review{Findings: []*Finding{{Severity: "high", Title: "Old leak", Path: "x.js", Line: 1, Status: "uncertain", Bucket: "pre_existing", VerifierReason: "Pre-existing"}}}
	if !strings.Contains(renderBody(r), "Old leak.** (pre-existing)") {
		t.Error("pre-existing label in summary")
	}
}

func numbered(n int, edit map[int]string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		l := "line " + itoa(i)
		if e, ok := edit[i]; ok {
			l = e
		}
		b.WriteString(l + "\n")
	}
	return b.String()
}

func prevReview(t *testing.T, id, head, diff string, fs ...*Finding) *Review {
	t.Helper()
	rv := &Review{ID: id, Status: "done", Engine: engineVersion(), CreatedAt: "2026-01-01T00:00:00Z", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head},
		Preset: &PresetInfo{Name: "standard"}, Findings: fs}
	for _, f := range fs {
		f.Comment = renderComment(f)
	}
	os.MkdirAll(rv.dir(), 0o755)
	os.WriteFile(filepath.Join(rv.dir(), "pr.diff"), []byte(diff), 0o644)
	putReview(t, rv)
	t.Cleanup(func() { store.Lock(); delete(store.m, id); store.Unlock() })
	return rv
}

// A rebase (same patch-id, new head) copies the previous result, its explainer too, and makes no Claude call.
func TestIncrementalSamePatchCopiesWithoutClaude(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{"lib/a.js": numbered(20, nil), "other.js": "x\n"}, map[string]string{"lib/a.js": numbered(20, map[int]string{15: "line 15 changed"})})
	head1 := mustGit(t, tree, "rev-parse", "HEAD")
	diff1 := mustGit(t, tree, "diff", mb, head1) + "\n"
	f := &Finding{ID: "f1", Path: "lib/a.js", Line: 15, Severity: "medium", Category: "bug", Title: "Changed line is wrong", Body: "b", Status: "verified",
		InDiff: true, Selected: true, Confidence: 0.9, Fingerprint: fingerprint("lib/a.js", "Changed line is wrong"),
		Evidence: []Evidence{{Path: "lib/a.js", Line: 15, Code: "line 15 changed"}}}
	prev := prevReview(t, "o-r-1-prev", head1, diff1, f)
	prev.Explainer, prev.RiskBeforeEdit = &Explainer{Sequence: "sequenceDiagram\n  A->>B: call"}, true

	// the base moves: three lines inserted at the top of the same file, then the PR is rebased onto it
	mustGit(t, tree, "checkout", "-q", "-b", "newbase", mb)
	os.WriteFile(filepath.Join(tree, "lib/a.js"), []byte("a\nb\nc\n"+numbered(20, nil)), 0o644)
	mustGit(t, tree, "commit", "-qam", "base moved")
	mb2 := mustGit(t, tree, "rev-parse", "HEAD")
	mustGit(t, tree, "cherry-pick", head1)
	head2 := mustGit(t, tree, "rev-parse", "HEAD")
	diff2 := mustGit(t, tree, "diff", mb2, head2) + "\n"

	old := runModel
	defer func() { runModel = old }()
	runModel = func(context.Context, ModelRun, any) error {
		t.Fatal("an unchanged patch must not call Claude")
		return nil
	}
	r := &Review{ID: "o-r-1-new", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb2, DiffArgs: []string{mb2, "HEAD"}, DiffText: diff2}); err != nil {
		t.Fatal(err)
	}
	if r.Status != "done" || r.Preset == nil || !strings.Contains(r.Preset.Reason, "unchanged since o-r-1-prev") || len(r.Runs) != 0 {
		t.Fatalf("copy: status %s preset %+v runs %d", r.Status, r.Preset, len(r.Runs))
	}
	if g := r.Findings[0]; g.Line != 18 || g.Evidence[0].Line != 18 || !g.InDiff || !g.Selected || g == f {
		t.Errorf("copied finding not re-anchored: %+v", g)
	}
	if !r.RiskBeforeEdit {
		t.Error("the copied risk was judged before the description edit too")
	}
	if f.Line != 15 {
		t.Error("the previous review must not change")
	}

	// an explicit depth that differs from the previous review's gets a fresh review
	r2 := &Review{ID: "o-r-1-deep", depth: "deep", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
	if r2.copyIfUnchanged(context.Background(), getReview("o-r-1-prev"), tree, diff2, parseDiff(diff2), nil) {
		t.Error("deep re-run must not copy a standard review")
	}
}

// A push on top of a reviewed head: the reviewer gets a focus diff, and verdicts carry over for untouched findings.
func TestIncrementalFocusDiffAndVerdictCarryOver(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{"a.js": numbered(30, nil)}, map[string]string{"a.js": numbered(30, map[int]string{5: "line 5 changed", 25: "line 25 changed"})})
	head1 := mustGit(t, tree, "rev-parse", "HEAD")
	diff1 := mustGit(t, tree, "diff", mb, head1) + "\n"
	oldFP := fingerprint("a.js", "Old bug at five")
	prev := prevReview(t, "o-r-1-prev", head1, diff1, &Finding{ID: "f1", Path: "a.js", Line: 5, Severity: "medium", Category: "bug", Title: "Old bug at five",
		Status: "verified", InDiff: true, Fingerprint: oldFP})
	yes := Check{"yes", "a.js:5"}
	vb, _ := json.Marshal(map[string][]Verdict{oldFP: {{Reason: "real", Checks: &Checks{yes, yes, yes, yes}, Verdict: "confirmed", Confidence: 0.9}}})
	os.WriteFile(filepath.Join(prev.dir(), "verdicts.json"), vb, 0o644)

	os.WriteFile(filepath.Join(tree, "a.js"), []byte(numbered(30, map[int]string{5: "line 5 changed", 25: "line 25 changed", 26: "line 26 changed"})), 0o644)
	mustGit(t, tree, "commit", "-qam", "push")
	head2 := mustGit(t, tree, "rev-parse", "HEAD")
	diff2 := mustGit(t, tree, "diff", mb, head2) + "\n"

	var mu sync.Mutex
	var verified []string
	old := runModel
	defer func() { runModel = old }()
	runModel = func(ctx context.Context, cr ModelRun, out any) error {
		switch out := out.(type) {
		case *rawReview:
			i := strings.Index(cr.Prompt, "## Changes since the last prism review")
			if i < 0 || !strings.Contains(cr.Prompt[i:], "o-r-1-prev") || !strings.Contains(cr.Prompt[i:], "focus.diff") {
				t.Errorf("review prompt lacks the focus section")
			}
			*out = rawReview{Summary: "s", Findings: []rawFinding{
				{Path: "a.js", Line: 5, Severity: "medium", Category: "bug", Title: "Old bug at five", Body: "b", Confidence: 0.8, Evidence: []Evidence{{Path: "a.js", Line: 5, Code: "line 5 changed"}}},
				{Path: "a.js", Line: 26, Severity: "medium", Category: "bug", Title: "New bug at twenty six", Body: "b", Confidence: 0.8, Evidence: []Evidence{{Path: "a.js", Line: 26, Code: "line 26 changed"}}},
			}}
		case *Verdict:
			mu.Lock()
			verified = append(verified, cr.Prompt[strings.LastIndex(cr.Prompt, "title: "):][:40])
			mu.Unlock()
			c := Check{"yes", "a.js:26"}
			*out = Verdict{Reason: "new", Checks: &Checks{c, c, c, c}, Verdict: "confirmed", Confidence: 0.8}
		}
		return nil
	}
	r := &Review{ID: "o-r-1-new", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff2}); err != nil {
		t.Fatal(err)
	}
	if len(verified) != 1 || !strings.Contains(verified[0], "twenty six") {
		t.Errorf("only the new finding should be verified: %v", verified)
	}
	for _, f := range r.Findings {
		if f.Status != "verified" {
			t.Errorf("%s: %s %s", f.Title, f.Status, f.VerifierReason)
		}
		if f.Title == "Old bug at five" && !strings.Contains(f.VerifierReason, "\n\nCarried over from review o-r-1-prev") {
			t.Errorf("carried verdict: %q", f.VerifierReason)
		}
	}
	var saved map[string][]Verdict
	if readJSON(filepath.Join(r.dir(), "verdicts.json"), &saved) != nil || len(saved) != 2 {
		t.Errorf("verdicts.json must hold carried and new verdicts: %v", saved)
	}
	if _, err := os.Stat(filepath.Join(r.dir(), "ctx", "focus.diff")); err != nil {
		t.Error("ctx/focus.diff missing")
	}
	if r.BaseReview != "o-r-1-prev" || r.BaseHead != head1 || r.Continued == nil || r.Continued.Mode != "new_commits" || r.Continued.Changed != 1 || r.Continued.NewEngine {
		t.Errorf("a continued review records its base: %s@%s %+v", r.BaseReview, r.BaseHead, r.Continued)
	}
	passes := map[string]int{}
	for _, run := range r.Runs {
		passes[run.Pass]++
	}
	if passes["review"] != 1 || passes["verify"] != 1 || r.Timings == nil || len(r.Timings) < 4 {
		t.Errorf("runs %v timings %v", passes, r.Timings)
	}
	var ri replayInput
	if readJSON(filepath.Join(r.dir(), "replay.json"), &ri) != nil || ri.MergeBase != mb || ri.Preset == "" {
		t.Errorf("replay.json = %+v", ri)
	}
}

func TestTouched(t *testing.T) {
	focus := parseDiff("diff --git a/a.js b/a.js\n--- a/a.js\n+++ b/a.js\n@@ -23,7 +23,7 @@\n l23\n l24\n l25\n-l26\n+L26\n l27\n l28\n l29\n")
	if touched(focus, &Finding{Path: "a.js", Line: 5}) || !touched(focus, &Finding{Path: "a.js", Line: 31}) || touched(focus, &Finding{Path: "b.js", Line: 26}) {
		t.Error("touched by line range")
	}
	if !touched(focus, &Finding{Path: "b.js", Line: 1, Evidence: []Evidence{{Path: "a.js", Line: 26}}}) {
		t.Error("touched through evidence in another file")
	}
	// a refutation that rests on a guard in another file (present=no, ref a.js:26) is stale once that guard changes,
	// in the ancestor path (touched) and the carry path (refsPaths); a linked repository's ref is not this diff's
	refuted := &Finding{Path: "b.js", Line: 30, Checks: &Checks{Present: Check{Answer: "no", Ref: "`a.js:26`"}, Reachable: Check{Answer: "no", Ref: "acme/lib:a.js:5"}}}
	if !touched(focus, refuted) || touched(focus, withChecks(refuted, nil)) {
		t.Error("touched through the code a verdict cited")
	}
	if ps := refsPaths(refuted); !slices.Contains(ps, "a.js") || slices.Contains(ps, "acme/lib:a.js") {
		t.Errorf("refsPaths: %v", ps)
	}
	// a verdict's refs are the earlier head's lines: ten lines inserted above the cited guard (old line 40) and the
	// guard removed still touch it, though its new-side lines are 49-50
	var ins strings.Builder
	ins.WriteString("diff --git a/g.js b/g.js\n--- a/g.js\n+++ b/g.js\n@@ -9,2 +9,12 @@\n l9\n")
	for i := range 10 {
		fmt.Fprintf(&ins, "+n%d\n", i)
	}
	ins.WriteString(" l10\n@@ -39,3 +49,2 @@\n l39\n-guard\n l41\n")
	moved := parseDiff(ins.String())
	guarded := &Finding{Path: "b.js", Line: 3, Checks: &Checks{Present: Check{Answer: "no", Ref: "g.js:40"}}}
	if !touched(moved, guarded) || !touchedPrev(moved, &Finding{Path: "g.js", Line: 40}) || touchedPrev(moved, &Finding{Path: "g.js", Line: 25}) {
		t.Error("a cited guard in the earlier head's lines")
	}
}

// Copying a finding to a rebased diff moves every line it cites (anchor, evidence, each data-flow step), not only
// the anchor: the posted comment's flow must not point at unrelated code. Base-side evidence and other
// repositories' steps stay as they were.
func TestShiftFindingMovesFlow(t *testing.T) {
	shift := func(p string, _ int) int {
		if p == "a.go" {
			return 10
		}
		return 0
	}
	f := &Finding{Path: "a.go", Line: 55, StartLine: 50, Evidence: []Evidence{{Path: "a.go", Line: 40}, {Path: "a.go", Line: 41, Side: "base"}},
		Flow: &Flow{Source: FlowStep{Path: "a.go", Line: 40}, Hops: []FlowStep{{Path: "a.go", Line: 47}, {Repo: "acme/lib", Path: "a.go", Line: 3}}, Sink: FlowStep{Path: "a.go", Line: 55}}}
	orig := f.Flow
	shiftFinding(f, shift, nil)
	if f.Line != 65 || f.StartLine != 60 || f.Evidence[0].Line != 50 || f.Evidence[1].Line != 41 {
		t.Fatalf("anchor or evidence: %+v", f)
	}
	if f.Flow.Source.Line != 50 || f.Flow.Sink.Line != 65 || f.Flow.Hops[0].Line != 57 || f.Flow.Hops[1].Line != 3 {
		t.Fatalf("flow: %+v", f.Flow)
	}
	if orig.Source.Line != 40 || orig.Hops[0].Line != 47 {
		t.Fatal("the original finding's flow was changed")
	}
	g := &Finding{Path: "a.go", Line: 5, Flow: &Flow{Source: FlowStep{Path: "b.go", Line: 9}}}
	shiftFinding(g, func(string, int) int { return 1 }, map[string]bool{"a.go": true})
	if g.Line != 6 || g.Flow.Source.Line != 9 {
		t.Fatalf("limited to the diff's paths: %+v %+v", g, g.Flow)
	}
}
