package main

import (
	"strings"
	"testing"
)

// testEnv is a GateEnv over in-memory files. head/base map path -> lines; added/removed mark changed lines.
func testEnv(head, base map[string][]string, added, removed map[string]map[int]bool) GateEnv {
	env := GateEnv{Tree: "/t", Read: func(p string) []string { return head[p] }, ReadBase: func(p string) []string { return base[p] },
		Added: added, Removed: removed, Diff: map[string]map[int]int{}, Preset: presets["standard"]}
	for p, m := range added {
		env.Diff[p] = map[int]int{}
		for n := range m {
			env.Diff[p][n] = 0
		}
	}
	return env
}

func TestMergeFindings(t *testing.T) {
	a := &Finding{ID: "f1", Path: "a.js", Line: 10, Category: "bug", Severity: "medium", Title: "Null user crashes login", Body: "user may be null when login runs", Confidence: 0.6}
	b := &Finding{ID: "f2", Path: "a.js", Line: 12, Category: "bug", Severity: "high", Title: "Login crashes on null user", Body: "user can be null here when login runs", Confidence: 0.8, Evidence: []Evidence{{Path: "a.js", Line: 12}}}
	c := &Finding{ID: "f3", Path: "a.js", Line: 11, Category: "security", Severity: "high", Title: "Null user crashes login", Body: "user may be null when login runs and leaks", Confidence: 0.8}
	for _, f := range []*Finding{a, b, c} {
		f.Fingerprint, f.Reports = fingerprint(f.Path, f.Title), 1
	}
	out, alias := mergeFindings([]*Finding{a, b, c})
	if len(out) != 2 || alias["f2"] != "f1" {
		t.Fatalf("merged %d, alias %v", len(out), alias)
	}
	if a.Reports != 2 || a.Severity != "high" || a.Confidence != 0.8 || len(a.Evidence) != 1 || !strings.Contains(a.Body, "Also reported as: Login crashes on null user") {
		t.Errorf("merged finding = %+v", a)
	}
	// same words, adjacent lines, different category: two different problems
	if out[1] != c {
		t.Error("different categories must not merge")
	}
}

func TestGates(t *testing.T) {
	head := map[string][]string{
		"a.js":         {"function f(user) {", "  const n = user.name;", "  logger.info(n);", "  return n;", "}"},
		"README.md":    {"# x"},
		"test/a.js":    {"it('x')"},
		"old.js":       {"keep();"},
		"unchanged.js": {"legacy();"},
	}
	base := map[string][]string{"old.js": {"if (!isAdmin(req)) return res.forbidden();", "keep();"}}
	added := map[string]map[int]bool{"a.js": {2: true, 3: true}, "old.js": {}}
	removed := map[string]map[int]bool{"old.js": {1: true}}
	env := testEnv(head, base, added, removed)
	env.PostedFPs = map[string]bool{fingerprint("a.js", "already posted"): true}
	mk := func(id, path string, line int, sev, cat, title string, conf float64, ev ...Evidence) *Finding {
		return &Finding{ID: id, Path: path, Line: line, Severity: sev, Category: cat, Title: title, Body: title, Confidence: conf,
			Status: "pending", Fingerprint: fingerprint(path, title), Evidence: ev, InDiff: canComment(env.Diff, path, line, 0)}
	}
	fs := []*Finding{
		mk("moved", "a.js", 1, "high", "security", "PII logged", 0.8, Evidence{Path: "a.js", Line: 1, Code: "logger.info(n);"}),
		mk("base", "old.js", 1, "high", "security", "Admin guard removed", 0.8, Evidence{Path: "old.js", Line: 1, Code: "if (!isAdmin(req)) return res.forbidden();"}),
		mk("ghost", "a.js", 2, "high", "bug", "Made up", 0.9, Evidence{Path: "a.js", Line: 2, Code: "nothing like this exists"}),
		mk("legacy", "a.js", 2, "medium", "bug", "No evidence field", 0.7),
		mk("loop", "a.js", 2, "high", "reliability", "Infinite loop blocks the event loop (DoS)", 0.8, Evidence{Path: "a.js", Line: 2, Code: "const n = user.name;"}),
		mk("ratelimit", "a.js", 2, "medium", "security", "Missing rate limit on login", 0.8, Evidence{Path: "a.js", Line: 2, Code: "const n = user.name;"}),
		mk("docs", "README.md", 1, "low", "bug", "Typo", 0.9),
		mk("testfile", "test/a.js", 1, "medium", "bug", "Test is wrong", 0.9),
		mk("noise", "a.js", 3, "low", "tests", "No tests for f", 0.9, Evidence{Path: "a.js", Line: 3, Code: "logger.info(n);"}),
		mk("pre-med", "unchanged.js", 1, "medium", "bug", "Legacy bug", 0.9, Evidence{Path: "unchanged.js", Line: 1, Code: "legacy();"}),
		mk("pre-high", "unchanged.js", 1, "high", "security", "Legacy leak", 0.9, Evidence{Path: "unchanged.js", Line: 1, Code: "legacy();"}),
		mk("posted", "a.js", 2, "high", "bug", "already posted", 0.9),
		mk("lowconf", "a.js", 2, "medium", "bug", "Maybe", 0.2),
	}
	fs[3].Suggestion = "  const n = user.name;" // identical to the current line: E4 drops it
	var st Stats
	verify := gate(fs, env, &st)
	by := map[string]*Finding{}
	for _, f := range fs {
		by[f.ID] = f
	}
	want := map[string]string{"moved": "pending", "base": "pending", "ghost": "uncertain", "legacy": "pending", "loop": "pending",
		"ratelimit": "skipped", "docs": "skipped", "testfile": "skipped", "noise": "skipped", "pre-med": "skipped", "pre-high": "uncertain",
		"posted": "skipped", "lowconf": "skipped"}
	for id, s := range want {
		if by[id].Status != s {
			t.Errorf("%s: status %s (%s), want %s", id, by[id].Status, by[id].VerifierReason, s)
		}
	}
	if m := by["moved"]; m.Line != 3 || !m.InDiff || m.Evidence[0].Line != 3 {
		t.Errorf("E1 should re-anchor to line 3: %+v", m)
	}
	if b := by["base"]; b.Evidence[0].Side != "base" {
		t.Errorf("removed guard should match on the base side: %+v", b.Evidence)
	}
	if by["legacy"].Suggestion != "" {
		t.Error("E4: a no-op suggestion should be dropped")
	}
	if by["pre-high"].Bucket != "pre_existing" || by["pre-med"].Bucket != "pre_existing" {
		t.Error("E6 bucket")
	}
	if len(verify) != 4 || verify[0].Severity != "high" || st.LowConfidence != 1 {
		t.Errorf("verify = %d, stats %+v", len(verify), st)
	}
	env.KeepCats = keptCategories("Always flag missing tests for new branches.")
	noise := mk("noise2", "a.js", 3, "low", "tests", "No tests for g", 0.9, Evidence{Path: "a.js", Line: 3, Code: "logger.info(n);"})
	if gate([]*Finding{noise}, env, &st); noise.Status != "pending" {
		t.Errorf("a repo that asks for tests keeps them: %s", noise.VerifierReason)
	}
	env.Preset = Preset{MaxVerify: 1}
	two := []*Finding{mk("x", "a.js", 2, "medium", "bug", "X", 0.9), mk("y", "a.js", 2, "high", "bug", "Y", 0.9)}
	if v := gate(two, env, &st); len(v) != 1 || v[0].ID != "y" || two[0].Status != "skipped" {
		t.Error("cap keeps the highest severity")
	}
}

func TestApplyVerdict(t *testing.T) {
	env := testEnv(map[string][]string{"a.js": {"1", "2", "3", "4", "5"}}, nil, map[string]map[int]bool{"a.js": {2: true, 3: true, 4: true}}, nil)
	yes := Check{"yes", "a.js:2"}
	no := Check{"no", "a.js:2"}
	base := func(sev string) *Finding {
		return &Finding{Path: "a.js", Line: 2, Severity: sev, Category: "bug", Confidence: 0.5, Suggestion: "x", Status: "pending"}
	}
	f := base("high")
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, no, yes, yes}, Verdict: "refuted", Confidence: 0.9}}, env)
	if f.Status != "uncertain" || f.Bucket != "pre_existing" {
		t.Errorf("introduced=no on high must be pre-existing, not refuted: %s %s", f.Status, f.Bucket)
	}
	f = base("medium")
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, no, yes, yes}, Confidence: 0.9}}, env)
	if f.Status != "skipped" || f.Bucket != "pre_existing" {
		t.Errorf("introduced=no on medium: %s", f.Status)
	}
	f = base("high")
	applyVerdict(f, []Verdict{{Checks: &Checks{no, yes, yes, yes}, Verdict: "confirmed", Confidence: 0.9}}, env)
	if f.Status != "refuted" {
		t.Errorf("present=no refutes: %s", f.Status)
	}
	f = base("high")
	ok := false
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, yes, yes}, Confidence: 0.9, SuggestionOK: &ok, CorrectedLine: 4, Severity: "medium"}}, env)
	if f.Status != "verified" || f.Confidence != 0.9 || f.Suggestion != "" || f.Line != 4 || !f.InDiff || f.Severity != "medium" {
		t.Errorf("verified + repairs: %+v", f)
	}
	f = base("low")
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, yes, yes}, Confidence: 0.9, Severity: "high"}}, env)
	if f.Severity != "low" {
		t.Error("severity upgrade must be ignored")
	}
	f = base("high")
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, Check{"yes", "missing.js:9"}, yes}, Confidence: 0.9}}, env)
	if f.Status != "uncertain" {
		t.Errorf("a ref that doesn't resolve counts as no: %s", f.Status)
	}
	f = base("high")
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, yes, no}, Confidence: 0.8}}, env)
	if f.Status != "verified" || f.Severity != "low" {
		t.Errorf("impact=no downgrades, doesn't block: %s %s", f.Status, f.Severity)
	}
	f = base("high")
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, no, yes}, Reason: "no caller", Confidence: 0.5}, {Checks: &Checks{yes, yes, yes, yes}, Reason: "route reaches it", Confidence: 0.8}}, env)
	if f.Status != "verified" || !strings.HasPrefix(f.VerifierReason, "route reaches it") || !strings.Contains(f.VerifierReason, "Split vote:") {
		t.Errorf("second vote: %s %q", f.Status, f.VerifierReason)
	}
	f = base("high")
	applyVerdict(f, []Verdict{{Verdict: "confirmed", Confidence: 0.7}}, env)
	if f.Status != "verified" {
		t.Errorf("legacy v1 verdict: %s", f.Status)
	}
	f = base("high")
	applyVerdict(f, []Verdict{{Error: "boom"}}, env)
	if f.Status != "uncertain" || !strings.Contains(f.VerifierReason, "boom") {
		t.Error("failed verifier -> uncertain")
	}
}

func TestFinalizeRankAndCap(t *testing.T) {
	var fs []*Finding
	for i := 0; i < 7; i++ {
		fs = append(fs, &Finding{ID: string(rune('a' + i)), Severity: "medium", Status: "verified", InDiff: true, Confidence: 0.8})
	}
	fs = append(fs,
		&Finding{ID: "pre", Severity: "high", Status: "verified", InDiff: true, Confidence: 0.9, Bucket: "pre_existing"},
		&Finding{ID: "top", Severity: "high", Status: "verified", InDiff: true, Confidence: 0.9, Suggestion: "x"},
		&Finding{ID: "unc", Severity: "high", Status: "uncertain", InDiff: true, Confidence: 0.9})
	var st Stats
	finalize(fs, &st, nil)
	if fs[0].ID != "top" {
		t.Errorf("rank order: first is %s", fs[0].ID)
	}
	sel := 0
	for _, f := range fs {
		if f.Selected {
			sel++
		}
		if f.ID == "pre" && f.Selected || f.ID == "unc" && f.Selected {
			t.Errorf("%s must not be preselected", f.ID)
		}
	}
	if sel != 5 || st.Verified != 9 || st.Uncertain != 1 {
		t.Errorf("selected %d, stats %+v", sel, st)
	}
	if rank(&Finding{Severity: "high", Status: "verified", Confidence: 1, Reports: 2}, 1) <= rank(&Finding{Severity: "high", Status: "verified", Confidence: 1}, 1) {
		t.Error("agreement between passes should raise rank")
	}
}

func TestPostProcessReplay(t *testing.T) {
	env := testEnv(map[string][]string{"a.js": {"x", "bad(user.email);", "y"}}, nil, map[string]map[int]bool{"a.js": {2: true}}, nil)
	raw := rawReview{Findings: []rawFinding{
		{Path: "a.js", Line: 2, Severity: "high", Category: "security", Title: "Email logged", Body: "b", Confidence: 0.7, Evidence: []Evidence{{Path: "a.js", Line: 2, Code: "bad(user.email);"}}},
		{Path: "a.js", Line: 2, Severity: "high", Category: "bug", Title: "Old style finding", Body: "b", Confidence: 0.7}, // legacy: no evidence
	}}
	fp := fingerprint("a.js", "Email logged")
	fs, st := postProcess(raw, map[string][]Verdict{fp: {{Checks: &Checks{Check{"yes", "a.js:2"}, Check{"yes", "a.js:2"}, Check{"yes", "a.js:2"}, Check{"yes", "a.js:2"}}, Confidence: 0.9}}}, env)
	if len(fs) != 2 || fs[0].Status != "verified" || !fs[0].Selected || fs[1].Status != "uncertain" || st.Raised != 2 {
		t.Errorf("replay: %+v / %+v / %+v", fs[0], fs[1], st)
	}
}
