package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// noClaude makes any Claude call fail the test: replay must never reach the CLI.
func noClaude(t *testing.T) {
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(context.Context, ModelRun, any) error { t.Fatal("eval replay called Claude"); return nil }
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, _ := os.ReadFile(p)
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
}

func TestEvalReplayAcmeAPIMini(t *testing.T) {
	testHome(t)
	noClaude(t)
	rep, err := runEval(evalOpts{Cases: "testdata/eval/cases", Out: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Cases) != 1 {
		t.Fatalf("cases = %+v", rep.Cases)
	}
	c := rep.Cases[0]
	// f1 verified (saved verdict), f2 verified, f3 low tests skipped by E3, f4 bad quote -> uncertain by E1
	if c.Mode != "replay" || c.Raised != 4 || c.Surfaced != 3 || c.Selected != 2 || c.TPSurfaced != 1 || c.FoundSurfaced != 1 || c.MustFind != 2 ||
		c.HighFound != 1 || c.High != 1 || c.KnownFP != 1 || c.VerifierSaved != 2 || strings.Join(c.Missed, ",") != "M1" {
		t.Errorf("case = %+v", c)
	}
	if c.CostUSD != 1.75 || c.Turns != 48 || c.WallMS != 265000 {
		t.Errorf("recorded cost/turns/time: %+v", c)
	}
	m := rep.Total
	if m.PrecisionSurfaced != 0.333 || m.RecallSurfaced != 0.5 || m.PrecisionSelected != 0.5 || m.RecallSelected != 0.5 || m.HighRecall != 1 || m.F1Surfaced != 0.4 {
		t.Errorf("metrics = %+v", m)
	}

	// A clean case counts everything surfaced as a false positive and stays out of precision/recall.
	dir := t.TempDir()
	copyDir(t, "testdata/eval/cases", dir)
	abs, _ := filepath.Abs("testdata/eval/reviews/acme-api-mini")
	os.MkdirAll(filepath.Join(dir, "clean"), 0o755)
	b, _ := json.Marshal(EvalCase{ReviewDir: abs, Clean: true})
	os.WriteFile(filepath.Join(dir, "clean", "case.json"), b, 0o644)
	os.WriteFile(filepath.Join(dir, "acme-api-mini", "case.json"), []byte(strings.Replace(readFile(filepath.Join(dir, "acme-api-mini", "case.json")), "../../reviews/acme-api-mini", abs, 1)), 0o644)
	rep2, err := runEval(evalOpts{Cases: dir, Out: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Total.CleanFPSurfaced != 3 || rep2.Total.CleanFPSelected != 2 || rep2.Total.PrecisionSurfaced != m.PrecisionSurfaced {
		t.Errorf("clean case: %+v", rep2.Total)
	}
}

func TestEvalLegacyWithoutVerdicts(t *testing.T) {
	testHome(t)
	noClaude(t)
	dir := t.TempDir()
	copyDir(t, "testdata/eval", dir)
	review := filepath.Join(dir, "reviews", "acme-api-mini")
	os.Remove(filepath.Join(review, "verdicts.json"))
	os.Remove(filepath.Join(review, "replay.json"))
	before := readFile(filepath.Join(review, "review.json"))
	rep, err := runEval(evalOpts{Cases: filepath.Join(dir, "cases"), Out: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	c := rep.Cases[0]
	notes := strings.Join(c.Notes, " | ")
	if c.Mode != "replay-legacy" || !strings.Contains(notes, "no verdicts.json") || !strings.Contains(notes, "lossy") || !strings.Contains(notes, "no replay.json") {
		t.Errorf("legacy notes: %+v", c)
	}
	// f1 was "uncertain" in the old review: the v1 verdict keeps it uncertain, so it is surfaced but not selected
	if c.FoundSurfaced != 1 || c.FoundSelected != 0 || c.Selected != 1 {
		t.Errorf("legacy replay: %+v", c)
	}
	if readFile(filepath.Join(review, "review.json")) != before {
		t.Error("replay must not write into the review dir")
	}
	if _, err := os.Stat(filepath.Join(review, "verdicts.json")); err == nil {
		t.Error("replay wrote verdicts.json")
	}
}

func TestCompareReportsFlagsHighRecallRegression(t *testing.T) {
	prev := EvalReport{Total: EvalMetrics{HighRecall: 1, High: 2, RecallSurfaced: 0.5}, Cases: []CaseResult{{Name: "a", HighFound: 2}}}
	cur := EvalReport{Total: EvalMetrics{HighRecall: 0.5, High: 2, RecallSurfaced: 0.5}, Cases: []CaseResult{{Name: "a", HighFound: 1}}}
	text, reg := compareReports(prev, cur)
	if !reg || !strings.Contains(text, "REGRESSION") || !strings.Contains(text, "case a: high-severity found 2 -> 1") {
		t.Errorf("regression not flagged:\n%s", text)
	}
	cur.Total.HighRecall, cur.Cases[0].HighFound, cur.Total.PrecisionSurfaced = 1, 2, 0.9
	if text, reg := compareReports(prev, cur); reg || !strings.Contains(text, "precision@surfaced") {
		t.Errorf("false regression:\n%s", text)
	}

	// evalMain: -compare against a better report exits 1, and -out writes the report
	testHome(t)
	noClaude(t)
	dir := t.TempDir()
	better, _ := json.Marshal(EvalReport{Total: EvalMetrics{HighRecall: 1, High: 1}, Cases: []CaseResult{{Name: "acme-api-mini", HighFound: 2}}})
	os.WriteFile(filepath.Join(dir, "prev.json"), better, 0o644)
	var out, errb bytes.Buffer
	if code := evalMain([]string{"-cases", "testdata/eval/cases", "-out", filepath.Join(dir, "r.json"), "-compare", filepath.Join(dir, "prev.json")}, &out, &errb); code != 1 {
		t.Errorf("exit %d, want 1\n%s%s", code, out.String(), errb.String())
	}
	var r EvalReport
	if readJSON(filepath.Join(dir, "r.json"), &r) != nil || len(r.Cases) != 1 {
		t.Error("-out report not written")
	}
}

func TestEvalLiveNeedsYes(t *testing.T) {
	testHome(t)
	noClaude(t)
	setBilling(t, "")
	var out bytes.Buffer
	_, err := runEval(evalOpts{Cases: "testdata/eval/cases", Live: true, Out: &out})
	if !errors.Is(err, errNeedsYes) || !strings.Contains(out.String(), "through Claude on your subscription") || !strings.Contains(out.String(), "standard reviews' worth of usage") {
		t.Errorf("err %v, out %q", err, out.String())
	}
	setBilling(t, "sk-ant-api03-test") // with an API key the notice says billed, in dollars
	var apiOut bytes.Buffer
	if _, err := runEval(evalOpts{Cases: "testdata/eval/cases", Live: true, Out: &apiOut}); !errors.Is(err, errNeedsYes) || !strings.Contains(apiOut.String(), "billed: about $") || strings.Contains(apiOut.String(), "subscription") {
		t.Errorf("api: err %v, out %q", err, apiOut.String())
	}
	setBilling(t, "")
	var errb bytes.Buffer
	if code := evalMain([]string{"-live", "-cases", "testdata/eval/cases"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "without -yes") {
		t.Errorf("evalMain -live without -yes: %d %q", code, errb.String())
	}
	errb.Reset()
	evalMain([]string{"-h"}, &out, &errb)
	if help := errb.String(); !strings.Contains(help, "never calls a model") || !strings.Contains(help, "CALLS THE MODEL") {
		t.Errorf("help must say which modes call Claude:\n%s", help)
	}
}

func TestCasesFromDecisions(t *testing.T) {
	testHome(t)
	appendDecisions("o/r",
		Decision{ReviewID: "rv1", FindingID: "f1", Fingerprint: "a", Path: "a.js", Line: 9, StartLine: 7, Severity: "high", Outcome: "posted"},
		Decision{ReviewID: "rv1", FindingID: "f2", Fingerprint: "b", Path: "b.js", Line: 3, Severity: "low", Category: "convention", Outcome: "dismissed"},
		Decision{ReviewID: "rv1", FindingID: "f3", Fingerprint: "c", Path: "c.js", Line: 3, Outcome: "skipped"},
		Decision{ReviewID: "rv2", FindingID: "f1", Fingerprint: "d", Path: "d.js", Line: 1, Outcome: "skipped"})
	dir := t.TempDir()
	n, err := casesFromDecisions("o/r", dir)
	if err != nil || n != 1 {
		t.Fatalf("drafted %d, %v", n, err)
	}
	var c EvalCase
	readJSON(filepath.Join(dir, "rv1", "case.json"), &c)
	if len(c.Expect) != 2 || !c.Expect[0].MustFind || c.Expect[0].Lines[0] != 7 || c.Expect[1].MustFind || c.Expect[1].Category != "convention" || c.Review != "rv1" {
		t.Errorf("case = %+v", c)
	}
	os.WriteFile(filepath.Join(dir, "rv1", "case.json"), []byte(`{"pruned":true}`), 0o644)
	if n, _ := casesFromDecisions("o/r", dir); n != 0 || readFile(filepath.Join(dir, "rv1", "case.json")) != `{"pruned":true}` {
		t.Error("an existing case must not be overwritten")
	}
}

func TestMatchFinding(t *testing.T) {
	e := EvalExpect{Path: "a.js", Lines: []int{2482, 2482}, Keywords: []string{"memory", "log"}}
	if !matchFinding(&Finding{Path: "a.js", Line: 2778, InDiff: true, Flow: &Flow{Sink: FlowStep{Path: "a.js", Line: 2484}}}, e) {
		t.Error("a flow sink near the expected line must match")
	}
	if matchFinding(&Finding{Path: "a.js", Line: 2778, InDiff: true, Title: "memory log"}, e) {
		t.Error("an in-diff finding far from the line must not match on keywords")
	}
	if !matchFinding(&Finding{Path: "a.js", Line: 1, Title: "Memory facts are logged"}, e) {
		t.Error("a finding outside the diff matches on all keywords")
	}
	if matchFinding(&Finding{Path: "x.js", Line: 1, Title: "Memory facts are logged"}, e) {
		t.Error("the keyword fallback must not match a finding in another file")
	}
}
