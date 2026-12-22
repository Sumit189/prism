package main

// Evaluation: `prism eval <dir>` replays saved review cases (their findings and verdicts) through the deterministic
// part of the pipeline (gates, decide, ranking) and scores the result against what was expected: precision, recall
// and whether the must-find findings were posted. It runs without Claude, so changing a gate can be checked in
// seconds.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// prism eval: offline replay of saved reviews through the same deterministic code the pipeline uses
// (postProcess: merge, gates, saved verdicts, calibration), scored against hand-written expectations.
// Replay never calls Claude. Only -live does, and only with -yes.

type EvalExpect struct {
	ID       string   `json:"id"`
	Path     string   `json:"path,omitempty"`
	Lines    []int    `json:"lines,omitempty"` // [start, end] on the PR head
	Severity string   `json:"severity,omitempty"`
	Category string   `json:"category,omitempty"` // if set, the finding's category must match (drafted for dismissals)
	Keywords []string `json:"keywords,omitempty"` // all must appear in title+body (for findings outside the diff or without a path)
	MustFind bool     `json:"must_find"`          // false = a known false positive that should stay suppressed
}

type EvalCase struct {
	Review    string       `json:"review,omitempty"`     // a review in the database, by id (written to a local folder to replay)
	ReviewDir string       `json:"review_dir,omitempty"` // or a saved review folder (read only); absolute, ~/..., or relative to the case dir
	Clean     bool         `json:"clean"`                // no known issue: everything surfaced is a false positive
	Depth     string       `json:"depth,omitempty"`
	Expect    []EvalExpect `json:"expect"`

	name string
}

// replayInput is what the gates saw besides the tree and the diff, saved next to review.json so replay is faithful.
type replayInput struct {
	MergeBase string                  `json:"merge_base"`
	Preset    string                  `json:"preset"`
	PostedFPs map[string]bool         `json:"posted_fps,omitempty"`
	Previous  map[string]prevFinding  `json:"previous,omitempty"`
	KeepCats  map[string]bool         `json:"keep_cats,omitempty"`
	Catalog   []Fact                  `json:"catalog,omitempty"`
	Priors    map[string]CategoryStat `json:"priors,omitempty"`
	Dismissed []Decision              `json:"dismissed,omitempty"`
}

// replayJSON is replay.json, checkpointed with the review's other files (review.checkpoint).
func replayJSON(mergeBase string, env GateEnv) []byte {
	b, _ := json.Marshal(replayInput{MergeBase: mergeBase, Preset: env.Preset.Name, PostedFPs: env.PostedFPs, Previous: env.Previous,
		KeepCats: env.KeepCats, Catalog: env.Catalog, Priors: env.Priors, Dismissed: env.Dismissed})
	return b
}

type CaseResult struct {
	Name          string   `json:"name"`
	Mode          string   `json:"mode"` // replay | replay-legacy | live
	Clean         bool     `json:"clean,omitempty"`
	Notes         []string `json:"notes,omitempty"`
	Raised        int      `json:"raised"`
	Surfaced      int      `json:"surfaced"` // verified or uncertain
	Selected      int      `json:"selected"`
	TPSurfaced    int      `json:"tp_surfaced"` // surfaced findings that match a must_find expectation
	TPSelected    int      `json:"tp_selected"`
	MustFind      int      `json:"must_find"`
	FoundSurfaced int      `json:"found_surfaced"` // must_find expectations matched by a surfaced finding
	FoundSelected int      `json:"found_selected"`
	High          int      `json:"high"` // must_find expectations of high severity
	HighFound     int      `json:"high_found"`
	KnownFP       int      `json:"known_fp"` // surfaced findings that match a must_find:false expectation
	NoiseSelected int      `json:"noise_selected"`
	VerifierSaved int      `json:"verifier_saved"` // raised findings that never reached a verifier (merged, gated, low confidence, over the cap)
	Missed        []string `json:"missed,omitempty"`
	CostUSD       float64  `json:"cost_usd,omitempty"` // as recorded in review.json runs (not replayed)
	Turns         int      `json:"turns,omitempty"`
	WallMS        int64    `json:"wall_ms,omitempty"`
}

type EvalMetrics struct {
	PrecisionSurfaced  float64 `json:"precision_surfaced"`
	RecallSurfaced     float64 `json:"recall_surfaced"`
	F1Surfaced         float64 `json:"f1_surfaced"`
	PrecisionSelected  float64 `json:"precision_selected"`
	RecallSelected     float64 `json:"recall_selected"`
	F1Selected         float64 `json:"f1_selected"`
	HighRecall         float64 `json:"high_recall"` // 1 when no case has a high expectation
	High               int     `json:"high"`
	CleanFPSurfaced    int     `json:"clean_fp_surfaced"`
	CleanFPSelected    int     `json:"clean_fp_selected"`
	NoiseShareSelected float64 `json:"noise_share_selected"`
	VerifierSaved      int     `json:"verifier_saved"`
	CostUSD            float64 `json:"cost_usd"`
	Turns              int     `json:"turns"`
	WallMS             int64   `json:"wall_ms"`
}

type EvalReport struct {
	At     string                             `json:"at"`
	Mode   string                             `json:"mode"`
	Cases  []CaseResult                       `json:"cases"`
	Total  EvalMetrics                        `json:"total"`
	Online map[string]map[string]CategoryStat `json:"online,omitempty"` // repo -> category -> decision stats
	Notes  []string                           `json:"notes,omitempty"`
}

func expandPath(p, rel string) string {
	if strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, p[2:])
	}
	if !filepath.IsAbs(p) {
		return filepath.Join(rel, p)
	}
	return p
}

// loadCases reads the cases in dir and, with a database, the ones the learnings chat added. A case that names a
// review by id gets that review written to a local folder first.
func loadCases(dir string) ([]EvalCase, error) {
	paths, _ := filepath.Glob(filepath.Join(dir, "*", "case.json"))
	sort.Strings(paths)
	var out []EvalCase
	for _, p := range paths {
		var c EvalCase
		if err := readJSON(p, &c); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		c.name = filepath.Base(filepath.Dir(p))
		c.ReviewDir = expandPath(c.ReviewDir, filepath.Dir(p))
		out = append(out, c)
	}
	if pool() != nil {
		err := dbRows(`SELECT name, body FROM eval_cases ORDER BY name`, nil, func(r pgx.Rows) error {
			var c EvalCase
			var b []byte
			if err := r.Scan(&c.name, &b); err != nil {
				return err
			}
			if err := json.Unmarshal(b, &c); err != nil {
				return fmt.Errorf("eval case %s: %w", c.name, err)
			}
			out = append(out, c)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for i := range out {
		if c := &out[i]; c.ReviewDir == "" && c.Review != "" {
			d, err := reviewFolder(c.Review)
			if err != nil {
				return nil, fmt.Errorf("case %s: %w", c.name, err)
			}
			c.ReviewDir = d
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no cases: expected %s/<name>/case.json, or cases added from the learnings chat", dir)
	}
	return out, nil
}

func readJSON(p string, v any) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// legacyVerdicts turns an old review's final statuses into v1 verdicts, for reviews saved before verdicts.json.
func legacyVerdicts(fs []*Finding) map[string][]Verdict {
	out := map[string][]Verdict{}
	for _, f := range fs {
		v := map[string]string{"verified": "confirmed", "refuted": "refuted", "uncertain": "uncertain"}[f.Status]
		if v != "" {
			out[f.Fingerprint] = []Verdict{{Verdict: v, Reason: f.VerifierReason, Confidence: f.Confidence}}
		}
	}
	return out
}

// replayCase re-runs the deterministic part of a saved review. It reads the review dir and never writes to it.
func replayCase(c EvalCase) ([]*Finding, Stats, *Review, []string, error) {
	var raw rawReview
	if err := readJSON(filepath.Join(c.ReviewDir, "raw-review.json"), &raw); err != nil {
		return nil, Stats{}, nil, nil, fmt.Errorf("%s: %w", c.name, err)
	}
	rv := &Review{}
	readJSON(filepath.Join(c.ReviewDir, "review.json"), rv)
	files := parseDiff(readFile(filepath.Join(c.ReviewDir, "pr.diff")))
	if len(files) == 0 {
		files = rv.Files
	}
	var notes []string
	var ri replayInput
	if readJSON(filepath.Join(c.ReviewDir, "replay.json"), &ri) != nil {
		notes = append(notes, "no replay.json: no catalog, earlier posts, priors or merge base (base-side evidence can't be checked)")
	}
	name := ri.Preset
	if name == "" && rv.Preset != nil {
		name = rv.Preset.Name
	}
	p, ok := presets[name]
	if !ok {
		p = presets["standard"]
		notes = append(notes, "no recorded preset: replayed with standard's caps")
	}
	tree := filepath.Join(c.ReviewDir, "tree")
	if _, err := os.Stat(tree); err != nil { // a review's checkout is removed when it ends: its head, from the local clone
		if dir, ok := replayTree(rv); ok {
			tree = dir
		} else {
			notes = append(notes, "the review's checkout is gone and its head isn't in a local clone: file references can't be checked")
		}
	}
	env := newGateEnv(tree, ri.MergeBase, files, ri.Catalog, p)
	env.PostedFPs, env.Previous, env.KeepCats, env.Priors, env.Dismissed = ri.PostedFPs, ri.Previous, ri.KeepCats, ri.Priors, ri.Dismissed
	var verdicts map[string][]Verdict
	if readJSON(filepath.Join(c.ReviewDir, "verdicts.json"), &verdicts) != nil {
		verdicts = legacyVerdicts(rv.Findings)
		notes = append(notes, "no verdicts.json: final statuses used as v1 verdicts (lossy; findings that were gated then have no verdict)")
	}
	fs, st := postProcess(raw, verdicts, env)
	return fs, st, rv, notes, nil
}

// replayTree checks out a saved review's head again (shared per commit, as chat does), but only from a clone already
// on this machine: replay stays offline unless that clone lacks the commit.
func replayTree(rv *Review) (string, bool) {
	o, n, num, head := rv.PR.Owner, rv.PR.Repo, rv.PR.Number, rv.PR.HeadSHA
	if head == "" || !safeSegment(o) || !safeSegment(n) {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(clonePath(o, n), ".git")); err != nil {
		return "", false
	}
	dir, err := prHead(o, n, num, head)
	return dir, err == nil
}

// matchFinding: same path with line overlap ±3 (the finding's range, its evidence or its flow steps), or every
// keyword in the title and body when the expectation has no location or the finding is outside the diff.
func matchFinding(f *Finding, e EvalExpect) bool {
	if e.Category != "" && f.Category != e.Category {
		return false
	}
	if e.Path != "" && len(e.Lines) > 0 {
		lo, hi := e.Lines[0], e.Lines[len(e.Lines)-1]
		at := func(path string, a, b int) bool { return path == e.Path && a <= hi+3 && b >= lo-3 }
		start := f.Line
		if f.StartLine > 0 {
			start = f.StartLine
		}
		if at(f.Path, start, f.Line) {
			return true
		}
		for _, ev := range f.Evidence {
			if ev.Side != "base" && at(ev.Path, ev.Line, ev.Line) {
				return true
			}
		}
		if f.Flow != nil {
			for _, s := range append(append([]FlowStep{f.Flow.Source}, f.Flow.Hops...), f.Flow.Sink) {
				if s.Repo == "" && at(s.Path, s.Line, s.Line) {
					return true
				}
			}
		}
	}
	if len(e.Keywords) == 0 || (e.Path != "" && len(e.Lines) > 0 && f.InDiff) {
		return false
	}
	if e.Path != "" && f.Path != e.Path && f.Repo == "" { // the keyword fallback still needs the right file
		return false
	}
	text := strings.ToLower(f.Title + " " + f.Body)
	for _, k := range e.Keywords {
		if !strings.Contains(text, strings.ToLower(k)) {
			return false
		}
	}
	return true
}

func surfaced(f *Finding) bool { return f.Status == "verified" || f.Status == "uncertain" }

// scoreCase counts matches. A surfaced finding that matches no must_find expectation counts against precision:
// labels are incomplete, so precision is a lower bound.
func scoreCase(c EvalCase, fs []*Finding) CaseResult {
	res := CaseResult{Name: c.name, Clean: c.Clean, Raised: len(fs)}
	for _, e := range c.Expect {
		if !e.MustFind {
			continue
		}
		res.MustFind++
		if e.Severity == "high" {
			res.High++
		}
		s, sel := false, false
		for _, f := range fs {
			if matchFinding(f, e) {
				s = s || surfaced(f)
				sel = sel || f.Selected
			}
		}
		if s {
			res.FoundSurfaced++
			if e.Severity == "high" {
				res.HighFound++
			}
		} else {
			res.Missed = append(res.Missed, e.ID)
		}
		if sel {
			res.FoundSelected++
		}
	}
	for _, f := range fs {
		if !surfaced(f) {
			continue
		}
		res.Surfaced++
		if f.Selected {
			res.Selected++
			if noiseCats[f.Category] {
				res.NoiseSelected++
			}
		}
		tp := false
		for _, e := range c.Expect {
			if matchFinding(f, e) {
				if e.MustFind {
					tp = true
				} else {
					res.KnownFP++
				}
			}
		}
		if tp {
			res.TPSurfaced++
			if f.Selected {
				res.TPSelected++
			}
		}
	}
	return res
}

func ratio(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return math.Round(float64(a)/float64(b)*1000) / 1000
}

func f1(p, r float64) float64 {
	if p+r == 0 {
		return 0
	}
	return math.Round(2*p*r/(p+r)*1000) / 1000
}

// metrics micro-averages the cases. Precision and recall exclude clean cases, which count toward the clean
// false-positive totals instead. NoiseShareSelected and VerifierSaved cover every case, clean ones included: they
// measure what the user is shown and what was spent, which a clean PR still costs.
func metrics(cs []CaseResult) EvalMetrics {
	var m EvalMetrics
	var tpS, tpSel, nS, nSel, allSel, mf, fS, fSel, hf, noise int
	for _, c := range cs {
		m.VerifierSaved += c.VerifierSaved
		m.CostUSD += c.CostUSD
		m.Turns += c.Turns
		m.WallMS += c.WallMS
		allSel += c.Selected
		noise += c.NoiseSelected
		if c.Clean {
			m.CleanFPSurfaced += c.Surfaced
			m.CleanFPSelected += c.Selected
			continue
		}
		tpS, tpSel, nS, nSel = tpS+c.TPSurfaced, tpSel+c.TPSelected, nS+c.Surfaced, nSel+c.Selected
		mf, fS, fSel = mf+c.MustFind, fS+c.FoundSurfaced, fSel+c.FoundSelected
		m.High += c.High
		hf += c.HighFound
	}
	m.PrecisionSurfaced, m.RecallSurfaced = ratio(tpS, nS), ratio(fS, mf)
	m.PrecisionSelected, m.RecallSelected = ratio(tpSel, nSel), ratio(fSel, mf)
	m.F1Surfaced, m.F1Selected = f1(m.PrecisionSurfaced, m.RecallSurfaced), f1(m.PrecisionSelected, m.RecallSelected)
	m.HighRecall = 1
	if m.High > 0 {
		m.HighRecall = ratio(hf, m.High)
	}
	m.NoiseShareSelected = ratio(noise, allSel)
	m.CostUSD = math.Round(m.CostUSD*100) / 100
	return m
}

// recorded adds what the original run cost, from review.json (replay itself costs nothing).
func recorded(res *CaseResult, rv *Review, st Stats) {
	res.VerifierSaved = st.Merged + st.Gated + st.LowConfidence
	for _, r := range rv.Runs {
		res.CostUSD += r.CostUSD
		res.Turns += r.Turns
	}
	for _, ms := range rv.Timings {
		res.WallMS += ms
	}
}

type evalOpts struct {
	Cases       string
	Live, Yes   bool
	Out         io.Writer
	waitTimeout time.Duration
}

var errNeedsYes = errors.New("refusing to run -live without -yes: it calls the model (subscription usage, or billed per token)")

// liveCost is the per-review estimate shown before -live (US dollars at API list price; on a subscription only the ratios to "standard" are shown).
var liveCost = map[string]float64{"quick": 1.0, "standard": 2.4, "deep": 5.5, "": 2.4}

func runEval(o evalOpts) (EvalReport, error) {
	cases, err := loadCases(o.Cases)
	if err != nil {
		return EvalReport{}, err
	}
	rep := EvalReport{At: time.Now().Format(time.RFC3339), Mode: "replay"}
	if o.Live {
		est := 0.0
		for _, c := range cases {
			est += liveCost[c.Depth]
		}
		switch p := activeProvider(); {
		case p == provOllama:
			fmt.Fprintf(o.Out, "-live runs %d full reviews on your Ollama server (%s): no per-token cost, but it takes a while.\n", len(cases), mainModel())
		case p != provClaudeCode:
			fmt.Fprintf(o.Out, "-live runs %d full reviews through %s (%s), billed per token: roughly $%.2f at a Claude Opus-class list price (an estimate; your model's price differs).\n", len(cases), providerLabel(p), mainModel(), est)
		case claudeBilling() == billingAPI:
			fmt.Fprintf(o.Out, "-live runs %d full reviews through Claude with your API key, billed: about $%.2f at list price (an estimate).\n", len(cases), est)
		default:
			fmt.Fprintf(o.Out, "-live runs %d full reviews through Claude on your subscription, about %.1f standard reviews' worth of usage. It counts against your 5-hour and weekly limits.\n", len(cases), est/liveCost["standard"])
		}
		if !o.Yes {
			return rep, errNeedsYes
		}
		rep.Mode = "live"
		rep.Notes = append(rep.Notes, "live runs are not deterministic: run each case at least twice before trusting a delta")
	}
	repos := map[string]bool{}
	for _, c := range cases {
		var fs []*Finding
		var st Stats
		var rv *Review
		var notes []string
		mode := "replay"
		if o.Live {
			if rv, err = liveCase(c, o.waitTimeout); err != nil {
				return rep, err
			}
			fs, st, mode = rv.Findings, rv.Stats, "live"
		} else if fs, st, rv, notes, err = replayCase(c); err != nil {
			// e.g. a review copied from an earlier run has no raw output: report it, score the rest
			rep.Notes = append(rep.Notes, fmt.Sprintf("case %s skipped: %v", c.name, err))
			continue
		}
		res := scoreCase(c, fs)
		res.Mode, res.Notes = mode, notes
		if st.Raised > 0 {
			res.Raised = st.Raised // what the review raised, before merging, as in Stats.raised
		}
		if mode == "replay" && len(notes) > 0 {
			res.Mode = "replay-legacy"
		}
		recorded(&res, rv, st)
		rep.Cases = append(rep.Cases, res)
		if rv.PR.Owner != "" {
			repos[rv.PR.Owner+"/"+rv.PR.Repo] = true
		}
	}
	rep.Total = metrics(rep.Cases)
	for repo := range repos {
		if pool() == nil { // no database: the report has no online decision stats
			break
		}
		if st := categoryStats(recentDecisions(repo)); len(st) > 0 {
			if rep.Online == nil {
				rep.Online = map[string]map[string]CategoryStat{}
			}
			rep.Online[repo] = st
		}
	}
	return rep, nil
}

// liveCase re-runs a case's PR at its recorded head through the normal pipeline. It calls Claude.
func liveCase(c EvalCase, timeout time.Duration) (*Review, error) {
	old := &Review{}
	if err := readJSON(filepath.Join(c.ReviewDir, "review.json"), old); err != nil || old.PR.URL == "" {
		return nil, fmt.Errorf("%s: -live needs review.json with the PR url: %v", c.name, err)
	}
	// already confirmed by running -live; pinned to the case's recorded head
	rv, err := startReviewWith(reviewOpts{URL: old.PR.URL, Depth: c.Depth, Confirm: true, Pin: old.PR.HeadSHA})
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		rv.mu.Lock()
		st, msg := rv.Status, rv.Error
		rv.mu.Unlock()
		switch {
		case st == "error":
			return nil, fmt.Errorf("%s: live review failed: %s", c.name, msg)
		case st != "running":
			return rv, nil
		case time.Now().After(deadline):
			rv.cancel()
			return nil, fmt.Errorf("%s: live review timed out", c.name)
		}
		time.Sleep(2 * time.Second)
	}
}

// compareReports prints deltas against a previous report. It flags a regression when high-severity recall drops.
func compareReports(prev, cur EvalReport) (string, bool) {
	var b strings.Builder
	row := func(name string, a, c float64) {
		fmt.Fprintf(&b, "%-22s %7.3f -> %7.3f  (%+.3f)\n", name, a, c, c-a)
	}
	p, c := prev.Total, cur.Total
	row("precision@surfaced", p.PrecisionSurfaced, c.PrecisionSurfaced)
	row("recall@surfaced", p.RecallSurfaced, c.RecallSurfaced)
	row("precision@selected", p.PrecisionSelected, c.PrecisionSelected)
	row("recall@selected", p.RecallSelected, c.RecallSelected)
	row("high recall", p.HighRecall, c.HighRecall)
	row("clean FP@surfaced", float64(p.CleanFPSurfaced), float64(c.CleanFPSurfaced))
	row("noise share@selected", p.NoiseShareSelected, c.NoiseShareSelected)
	row("verifier calls saved", float64(p.VerifierSaved), float64(c.VerifierSaved))
	regressed := c.HighRecall < p.HighRecall-1e-9
	prevCase := map[string]CaseResult{}
	for _, x := range prev.Cases {
		prevCase[x.Name] = x
	}
	curCase := map[string]bool{}
	for _, x := range cur.Cases {
		curCase[x.Name] = true
	}
	for _, y := range prev.Cases { // a case that stopped replaying must not hide a high-recall regression
		if y.High > 0 && !curCase[y.Name] {
			fmt.Fprintf(&b, "case %s: missing from this run (it had %d high-severity expectations)\n", y.Name, y.High)
			regressed = true
		}
	}
	for _, x := range cur.Cases {
		if y, ok := prevCase[x.Name]; ok && x.HighFound < y.HighFound {
			fmt.Fprintf(&b, "case %s: high-severity found %d -> %d\n", x.Name, y.HighFound, x.HighFound)
			regressed = true
		}
	}
	if regressed {
		b.WriteString("REGRESSION: high-severity recall dropped\n")
	}
	return b.String(), regressed
}

func printReport(w io.Writer, rep EvalReport) {
	for _, c := range rep.Cases {
		fmt.Fprintf(w, "%-28s %-13s raised %d · surfaced %d · selected %d · found %d/%d (selected %d) · high %d/%d · known FP %d · verifier calls saved %d",
			c.Name, c.Mode, c.Raised, c.Surfaced, c.Selected, c.FoundSurfaced, c.MustFind, c.FoundSelected, c.HighFound, c.High, c.KnownFP, c.VerifierSaved)
		if len(c.Missed) > 0 {
			fmt.Fprintf(w, " · missed %s", strings.Join(c.Missed, ","))
		}
		if c.CostUSD > 0 {
			fmt.Fprintf(w, " · recorded %d turns", c.Turns)
		}
		fmt.Fprintln(w)
		for _, n := range c.Notes {
			fmt.Fprintf(w, "    note: %s\n", n)
		}
	}
	t := rep.Total
	fmt.Fprintf(w, "\nsurfaced: P %.3f R %.3f F1 %.3f · selected: P %.3f R %.3f F1 %.3f · high recall %.3f (%d high) · clean FP %d surfaced / %d selected · noise share of selected %.3f · verifier calls saved %d\n",
		t.PrecisionSurfaced, t.RecallSurfaced, t.F1Surfaced, t.PrecisionSelected, t.RecallSelected, t.F1Selected, t.HighRecall, t.High,
		t.CleanFPSurfaced, t.CleanFPSelected, t.NoiseShareSelected, t.VerifierSaved)
	fmt.Fprintln(w, "Replay measures merge, gates and calibration on saved outputs: it can lose findings, never find new ones. Precision counts unlabelled findings as false positives.")
	for _, repo := range sortedKeys(rep.Online) {
		fmt.Fprintf(w, "\nyour decisions on %s (last 90 days):\n", repo)
		for _, cat := range sortedKeys(rep.Online[repo]) {
			s := rep.Online[repo][cat]
			fmt.Fprintf(w, "  %-16s surfaced %3d · post rate %.2f · edit rate %.2f · addressed rate %.2f%s\n", cat, s.Surfaced, s.PostRate,
				ratio(s.Edited, s.Posted), ratio(s.Addressed, s.Posted), map[bool]string{true: " · not preselected: " + s.Demote, false: ""}[s.Demote != ""])
		}
	}
	for _, n := range rep.Notes {
		fmt.Fprintln(w, "note:", n)
	}
}

// casesFromDecisions drafts one case per review from the user's own triage: posted findings become expected true
// positives, dismissed ones expected false positives. Existing case files are never overwritten.
func casesFromDecisions(repo, dir string) (int, error) {
	by := map[string][]Decision{}
	for _, d := range latestDecisions(loadDecisions(repo, time.Time{})) {
		by[d.ReviewID] = append(by[d.ReviewID], d)
	}
	n := 0
	for _, id := range sortedKeys(by) {
		c := EvalCase{Review: id}
		for _, d := range by[id] {
			start := d.StartLine
			if start == 0 {
				start = d.Line
			}
			e := EvalExpect{ID: d.FindingID, Path: d.Path, Lines: []int{start, d.Line}, Severity: d.Severity}
			switch d.Outcome {
			case "posted", "posted_edited", "addressed":
				e.MustFind = true
			case "dismissed", "accepted": // accepted: right, but the team doesn't want it raised here either
				e.Category = d.Category // "this kind of finding here is noise", not "nothing here is a bug"
			default:
				continue // skipped is not a label either way
			}
			c.Expect = append(c.Expect, e)
		}
		if len(c.Expect) == 0 {
			continue
		}
		p := filepath.Join(dir, id, "case.json")
		if _, err := os.Stat(p); err == nil {
			continue
		}
		os.MkdirAll(filepath.Dir(p), 0o755)
		b, _ := json.MarshalIndent(c, "", "  ")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

const evalUsage = `usage: prism eval [-cases DIR] [-out report.json] [-compare prev.json]
       prism eval -from-decisions owner/repo [-cases DIR]
       prism eval -live -yes [-cases DIR] ...

Replays saved reviews (DIR/<name>/case.json -> review_dir) through prism's merge, gates, saved verdicts and
ranking, and scores them against the case's expectations. Replay reads the review dirs and never calls a model
or GitHub; it costs nothing.

-live is different: it CALLS THE MODEL. It re-runs every case's PR at its recorded head through the full pipeline
with the configured provider (PRISM_PROVIDER, or Settings): a Claude subscription, or billed per token (and reads
the PR from GitHub). It prints a usage
estimate and refuses without -yes.

`

// evalMain is `prism eval`. Exit codes: 0 ok, 1 high-severity recall regressed (-compare), 2 error.
func evalMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cases := fs.String("cases", filepath.Join(dataDir(), "eval", "cases"), "directory of <name>/case.json")
	out := fs.String("out", "", "write the JSON report to this file")
	cmp := fs.String("compare", "", "a previous report.json: print deltas, exit 1 if high-severity recall dropped")
	fromDec := fs.String("from-decisions", "", "owner/repo: draft cases from your posted and dismissed findings into -cases, then exit")
	live := fs.Bool("live", false, "CALLS CLAUDE (subscription usage, or billed with an API key): re-run each case's PR through the full pipeline (needs -yes)")
	yes := fs.Bool("yes", false, "confirm -live")
	fs.Usage = func() { fmt.Fprint(stderr, evalUsage); fs.PrintDefaults() }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if u := databaseURL(); u != "" { // cases and reviews from the learnings chat, and decisions, live in the database
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := openDB(ctx, u)
		cancel()
		if err != nil {
			fmt.Fprintln(stderr, "can't reach the database:", err)
			return 2
		}
	}
	if *fromDec != "" {
		if pool() == nil {
			fmt.Fprintln(stderr, "-from-decisions reads decisions from the database: set PRISM_DATABASE_URL or run prism -db first")
			return 2
		}
		n, err := casesFromDecisions(*fromDec, *cases)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		fmt.Fprintf(stdout, "drafted %d cases in %s: review and prune them before trusting the numbers\n", n, *cases)
		return 0
	}
	if *live && *yes { // only a confirmed live run touches the model's credentials or the review store
		loadClaudeToken()
		loadProviderKeys()
	} else {
		// replay reads base-side lines with git show; in a blobless clone a missing blob would be fetched from GitHub
		os.Setenv("GIT_NO_LAZY_FETCH", "1")
		os.Setenv("GIT_OPTIONAL_LOCKS", "0")
	}
	rep, err := runEval(evalOpts{Cases: *cases, Live: *live, Yes: *yes, Out: stdout, waitTimeout: 45 * time.Minute})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	printReport(stdout, rep)
	if *out != "" {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	if *cmp != "" {
		var prev EvalReport
		if err := readJSON(*cmp, &prev); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		text, regressed := compareReports(prev, rep)
		fmt.Fprint(stdout, "\n"+text)
		if regressed {
			return 1
		}
	}
	return 0
}
