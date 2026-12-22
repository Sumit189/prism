package main

import (
	"fmt"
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

// A one-click suggestion replaces exactly its finding's lines: a duplicate's is taken only for the same range.
func TestMergeSuggestionKeepsItsRange(t *testing.T) {
	for _, tc := range []struct {
		start, line int
		want        string
	}{{10, 12, "fixed"}, {0, 12, ""}, {10, 13, ""}, {11, 12, ""}} {
		a := &Finding{ID: "f1", Path: "a.js", StartLine: 10, Line: 12, Category: "bug", Severity: "high", Title: "T", Fingerprint: "x"}
		b := &Finding{ID: "f2", Path: "a.js", StartLine: tc.start, Line: tc.line, Category: "bug", Severity: "high", Title: "T", Fingerprint: "x", Suggestion: "fixed"}
		out, _ := mergeFindings([]*Finding{a, b})
		if len(out) != 1 || a.Suggestion != tc.want || a.StartLine != 10 || a.Line != 12 {
			t.Errorf("duplicate at %d-%d: %d findings, suggestion %q at %d-%d, want %q", tc.start, tc.line, len(out), a.Suggestion, a.StartLine, a.Line, tc.want)
		}
	}
}

// E2 stops hardening wishes and guesses about denial of service, not a finding that mentions one in passing or shows
// a concrete failure on a changed line.
func TestSecurityExclusions(t *testing.T) {
	env := testEnv(map[string][]string{"a.js": {"old();", "changed();"}}, map[string][]string{"a.js": {"guard();"}},
		map[string]map[int]bool{"a.js": {2: true}}, map[string]map[int]bool{"a.js": {1: true}})
	integrity := &Flow{Family: "integrity"}
	for _, tc := range []struct {
		title, body string
		line        int
		flow        *Flow
		want        string // part of the reason; "" = goes on to the verifier
	}{
		{"Missing rate limit on login", "An attacker can guess passwords.", 2, nil, "rate limiting"},
		{"Login accepts unlimited attempts", "Consider adding a check. Add a rate limit per account.", 2, nil, "rate limiting"},
		{"Possible denial of service through large uploads", "A malicious user could send a big file.", 2, nil, "denial of service"},
		{"Upload size is not capped", "A malicious user could cause resource exhaustion.", 2, nil, "denial of service"},
		{"ReDoS risk in the name pattern", "The pattern looks complex.", 2, nil, "ReDoS"},
		{"ReDoS in the name pattern", "Catastrophic backtracking on a crafted name.", 1, nil, "ReDoS"}, // not a changed line
		{"ReDoS in the name pattern", "Backtracking is quadratic in the length of the request header.", 2, nil, ""},
		{"ReDoS in the name pattern", "The regex backtracks at each space.", 2, integrity, ""},
		{"Denial of service: an empty body crashes the server", "An unauthenticated client sends one request and the handler throws.", 2, nil, ""},
		{"An empty body crashes the server", "An unauthenticated client can trigger this denial of service.", 2, nil, ""},
		{"Client address can be forged", "Allowlists, rate limits and logs then use the attacker's address.", 2, nil, ""},
		{"Client address can be forged", "Services that enforce rate limits by address trust the wrong one.", 2, nil, ""},
		{"Rate limit bypass through a forged header", "The attacker picks the key.", 2, nil, ""},
		{"API key written to the log", "The rate limit key holds the raw key.", 2, &Flow{Family: "confidentiality"}, ""},
		{"The rate limit key writes raw API keys to the log", "It is logged at info.", 2, &Flow{Family: "confidentiality"}, ""},
		{"Rate limiting for login", "Attackers can guess passwords.", 2, nil, "rate limiting"},
		{"Login has no rate limit", "Attackers can guess passwords.", 2, nil, "rate limiting"},
	} {
		f := &Finding{Path: "a.js", Line: tc.line, Category: "security", Severity: "medium", Title: tc.title, Body: tc.body, Flow: tc.flow}
		if got := excluded(f, env); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%q: excluded as %q, want %q", tc.title, got, tc.want)
		}
	}
	high := &Finding{Path: "a.js", Line: 2, Category: "security", Severity: "high", Title: "Admin check removed", Body: "Anyone can delete users. It could also lead to denial of service."}
	if got := excluded(high, env); got != "" {
		t.Errorf("a high finding with an aside about denial of service is excluded as %q", got)
	}
	// a removed rate limiter is a regression, not a wish
	f := &Finding{Path: "a.js", Line: 1, Category: "security", Title: "Rate limiter removed from login", Body: "An attacker can now guess passwords.",
		Evidence: []Evidence{{Path: "a.js", Line: 1, Side: "base"}}}
	if got := excluded(f, env); got != "" {
		t.Errorf("a removed guard is excluded as %q", got)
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
	// no count cap: every finding past the gates is verified, highest severity first (the budget stops verifiers)
	var many []*Finding
	for i := range 40 {
		many = append(many, mk(fmt.Sprint("m", i), "a.js", 2, "medium", "bug", fmt.Sprint("M", i), 0.9))
	}
	many = append(many, mk("y", "a.js", 2, "high", "bug", "Y", 0.9))
	if v := gate(many, env, &st); len(v) != len(many) || v[0].ID != "y" {
		t.Errorf("all %d findings should be verified, highest severity first: got %d", len(many), len(v))
	}
	for _, f := range many {
		if f.Status == "skipped" {
			t.Errorf("%s skipped: %s", f.ID, f.VerifierReason)
		}
	}
}

func TestApplyVerdict(t *testing.T) {
	env := testEnv(map[string][]string{"a.js": {"1", "2", "3", "4", "5"}}, nil, map[string]map[int]bool{"a.js": {2: true, 3: true, 4: true}}, nil)
	yes := Check{"yes", "a.js:2"}
	no := Check{"no", "a.js:2"}
	base := func(sev string) *Finding {
		return &Finding{Path: "a.js", Line: 2, Severity: sev, Category: "bug", Confidence: 0.5, Suggestion: "x", Status: "pending"}
	}
	older := Check{"no", "a.js:5"} // a line this PR didn't add: it can show the code predates the PR
	f := base("high")
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, older, yes, yes}, Verdict: "refuted", Confidence: 0.9}}, env)
	if f.Status != "uncertain" || f.Bucket != "pre_existing" {
		t.Errorf("introduced=no on high must be pre-existing, not refuted: %s %s", f.Status, f.Bucket)
	}
	f = base("medium")
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, older, yes, yes}, Confidence: 0.9}}, env)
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
	// unproven (it rests on something outside the repository) is not "no": confirmed, it keeps its severity and is
	// posted; otherwise it is uncertain, whatever the other checks say
	unproven := Check{"unproven", yes.Ref}
	for verdict, want := range map[string]string{"confirmed": "verified", "uncertain": "uncertain", "refuted": "uncertain", "": "uncertain"} {
		f = base("high")
		f.InDiff = true
		applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, yes, unproven}, Verdict: verdict, Confidence: 0.8}}, env)
		finalize([]*Finding{f}, &Stats{}, nil)
		if f.Status != want || f.Severity != "high" || f.Selected != (want == "verified") {
			t.Errorf("impact unproven, verdict %q: %s %s selected %v", verdict, f.Status, f.Severity, f.Selected)
		}
	}
	// a saved verdict, or a model, that knows only yes and no: "no" is still not posted, even when confirmed
	f = base("high")
	f.InDiff = true
	applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, yes, no}, Verdict: "confirmed", Confidence: 0.9}}, env)
	if finalize([]*Finding{f}, &Stats{}, nil); f.Status != "verified" || f.Severity != "low" || f.Selected {
		t.Errorf("impact no, confirmed: %s %s selected %v", f.Status, f.Severity, f.Selected)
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
	if sel != 8 || st.Verified != 9 || st.Uncertain != 1 { // every verified one in the diff that isn't pre-existing: no cap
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

// The history gate takes a new finding for an earlier one only at the same spot: the same category, and the same
// lines (or the same code, moved). A same-titled finding elsewhere in the file, or in another category, is verified.
func TestHistoryGateNeedsSameSpot(t *testing.T) {
	src := make([]string, 320)
	for i := range src {
		src[i] = fmt.Sprintf("line%d()", i+1)
	}
	src[39] = `q := "SELECT * FROM t WHERE id = " + id`
	src[89] = `q := "SELECT * FROM t WHERE id = " + id` // the first one, moved by a push
	src[299] = `q2 := "SELECT * FROM u WHERE name = " + req.query`
	env := testEnv(map[string][]string{"store.go": src}, map[string][]string{"store.go": src}, map[string]map[int]bool{}, map[string]map[int]bool{})
	title := "SQL built by string concatenation"
	fp := fingerprint("store.go", title)
	env.Previous = map[string]prevFinding{fp: {Review: "A", Status: "refuted", Title: title, Path: "store.go", Line: 40, Category: "security", Codes: []string{src[39]}}}
	mk := func(line int, cat string) *Finding {
		return &Finding{ID: fmt.Sprint(line, cat), Fingerprint: fp, Path: "store.go", Line: line, Category: cat, Severity: "high", Title: title, Body: "b", Confidence: 0.8,
			Evidence: []Evidence{{Path: "store.go", Line: line, Code: src[line-1]}}}
	}
	for _, c := range []struct {
		f    *Finding
		gate bool
	}{
		{mk(41, "security"), true},   // the same spot
		{mk(90, "security"), true},   // the same code, moved
		{mk(300, "security"), false}, // a new query elsewhere in the file
		{mk(40, "bug"), false},       // another category
	} {
		gate([]*Finding{c.f}, env, &Stats{})
		if skipped := strings.HasPrefix(c.f.VerifierReason, "Already refuted"); skipped != c.gate {
			t.Errorf("line %d %s: skipped %v (%s)", c.f.Line, c.f.Category, skipped, c.f.VerifierReason)
		}
	}
	// a fingerprint already on GitHub stops only the finding at its spot too
	env.PostedFPs = map[string]bool{fp: true}
	far, here := mk(300, "security"), mk(40, "security")
	gate([]*Finding{far, here}, env, &Stats{})
	if far.VerifierReason == alreadyRaised {
		t.Error("a new finding elsewhere was taken for the one already on the pull request")
	}
	if here.VerifierReason != alreadyRaised {
		t.Errorf("the finding already on the pull request: %q", here.VerifierReason)
	}
}

// The verifier often names the exact bad line inside the finding's range. Moving the range there would put a one-click
// suggestion on lines it wasn't written for (here it would replace the "if" above the range).
func TestCorrectedLineInsideRangeKeepsRange(t *testing.T) {
	env := testEnv(map[string][]string{"a.go": {"func f() {", "if tee {", "n := copy()", "count += n", "return n", "}", "}"}},
		nil, map[string]map[int]bool{"a.go": {4: true}}, nil)
	yes := Check{"yes", "a.go:4"}
	for _, tc := range []struct{ corrected, start, line int }{{4, 3, 5}, {3, 3, 5}, {5, 3, 5}, {0, 3, 5}, {6, 4, 6}, {2, 0, 2}} {
		f := &Finding{Path: "a.go", StartLine: 3, Line: 5, Severity: "medium", Category: "bug", Confidence: 0.9, Suggestion: "n := copy()\nreturn n"}
		applyVerdict(f, []Verdict{{Checks: &Checks{yes, yes, yes, yes}, Confidence: 0.9, CorrectedLine: tc.corrected}}, env)
		if f.Status != "verified" || f.Line != tc.line || f.StartLine != tc.start {
			t.Errorf("corrected line %d: %s at %d-%d, want %d-%d", tc.corrected, f.Status, f.StartLine, f.Line, tc.start, tc.line)
		}
	}
}

// GitHub takes a range only within one hunk. A finding over several hunks goes on the part of its last hunk, without the
// suggestion (written for the whole range), instead of under "Outside the diff" as unchanged code.
func TestRangeOverSeveralHunksIsPosted(t *testing.T) {
	diff := map[string]map[int]int{"a.js": {3: 0, 4: 0, 5: 0, 18: 1, 19: 1, 20: 1, 21: 1}}
	for _, tc := range []struct {
		name                    string
		start, line, wantStart  int
		repo                    string
		wantInDiff, wantSuggest bool
	}{
		{"two hunks", 4, 20, 18, "", true, false},
		{"starts above the hunk", 1, 4, 3, "", true, false},
		{"only the last line", 4, 18, 18, "", true, false},
		{"one hunk", 19, 21, 19, "", true, true},
		{"one line", 0, 20, 0, "", true, true},
		{"ends outside the diff", 4, 10, 4, "", false, true},
		{"unchanged line", 0, 10, 0, "", false, true},
		{"another repository", 4, 20, 4, "acme/web", false, true},
	} {
		f := &Finding{Path: "a.js", StartLine: tc.start, Line: tc.line, Repo: tc.repo, Severity: "high", Category: "bug", Title: "t", Body: "b",
			Status: "verified", Confidence: 0.9, Suggestion: "x", Fingerprint: "abcdefabcdef"}
		f.InDiff = f.Repo == "" && canComment(diff, f.Path, f.Line, f.StartLine)
		anchorInDiff([]*Finding{f}, diff)
		finalize([]*Finding{f}, &Stats{}, nil)
		if f.StartLine != tc.wantStart || f.Line != tc.line || f.InDiff != tc.wantInDiff || f.Selected != tc.wantInDiff || (f.Suggestion != "") != tc.wantSuggest {
			t.Errorf("%s: %d-%d in diff %v, selected %v, suggestion %q", tc.name, f.StartLine, f.Line, f.InDiff, f.Selected, f.Suggestion)
		}
		if tc.wantInDiff && (!canComment(diff, f.Path, f.Line, f.StartLine) || strings.Contains(renderBody(&Review{Findings: []*Finding{f}}), "Outside the diff")) {
			t.Errorf("%s: GitHub would refuse it, or the summary still lists it as outside the diff", tc.name)
		}
	}
}
