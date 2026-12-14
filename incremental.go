package main

// Incremental reviews: a push to a reviewed PR doesn't start from zero. If the patch didn't change (a rebase or a
// merge from the base), the previous review is copied with its line numbers shifted, without calling Claude. If it
// changed, the reviewer focuses on what changed since and earlier verdicts are reused for findings it didn't touch.
// The engine fingerprint (prompts, rules, models) decides whether an earlier review's verdicts can be reused; the
// other cases (a force-push, a stopped base, a new engine) are rereview.go's.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Incremental review: a later review of the same PR reuses the earlier one.
//   - Same patch (a rebase or a merge of the base): copy the result, no Claude call.
//   - The earlier head is an ancestor: the reviewer gets a focus diff of what changed since, and verdicts carry
//     over for findings whose lines that diff didn't touch.
//   - Anything else: file by file (rereview.go).

// engineVersion fingerprints what decides a review's result: the review and verifier prompts, the verifier's rules
// (reachability, lenses, data-flow checklist), the presets (models, efforts, caps), the built-in learnings and the
// model. A review's verdicts (and a copy without verification) are reused only by a later one with the same
// fingerprint; under another one, the findings are verified again. Only the prompts the review pipeline loads
// (reviewPrompts) are hashed, so editing a chat, asking or dreaming prompt does not mark earlier reviews stale.
// The provider and models are chosen in Settings at run time, so they are mixed in on every call (a verdict from one
// provider or model is never reused under another); the rest is hashed once.
var engineBase = sync.OnceValue(computeEngine)

func engineVersion() string {
	h := sha256.Sum256([]byte(engineBase() + "\x00" + engineModels()))
	return hex.EncodeToString(h[:])[:12]
}

func computeEngine() string {
	h := sha256.New()
	put := func(parts ...string) {
		for _, p := range parts {
			h.Write([]byte(p))
			h.Write([]byte{0})
		}
	}
	for _, dir := range []string{"prompts", "learnings"} {
		ents, _ := assets.ReadDir(dir)
		for _, e := range ents {
			if n := e.Name(); dir == "learnings" || slices.Contains(reviewPrompts, n) {
				b, _ := assets.ReadFile(dir + "/" + n)
				put(dir+"/"+n, string(b))
			}
		}
	}
	for _, m := range []map[string]string{reachRules, lenses} {
		for _, k := range sortedKeys(m) {
			put(k, m[k])
		}
	}
	for _, k := range sortedKeys(presets) {
		put(k, fmt.Sprintf("%+v", presets[k]))
	}
	sch, _ := json.Marshal([]any{reviewSchema, verdictSchema, explainSchema}) // maps marshal in key order
	put(publicSurface, flowChecklist, string(sch))
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// reviewPrompts are the prompts/ files a review loads: the reviewer, the verifier and the explainer. A new prompt is
// left out of engineVersion unless it is added here (TestReviewPromptsListed makes every prompt pick a side).
var reviewPrompts = []string{"review.md", "verify.md", "explain.md"}

// patchID is `git patch-id --verbatim` of a diff: equal only when the patch content is byte-identical and just line
// offsets differ (a rebase or a base merge). Not --stable: it drops whitespace, so a dedent out of a guard block or a
// space inside a string would count as the same patch and copy a review of other code. "" (never the same) when it
// can't be computed, an older git without --verbatim included.
func patchID(dir, diff string) string {
	if strings.TrimSpace(diff) == "" {
		return ""
	}
	cmd := exec.Command("git", "patch-id", "--verbatim")
	cmd.Dir, cmd.Stdin = dir, strings.NewReader(diff)
	out, err := cmd.Output()
	if f := strings.Fields(string(out)); err == nil && len(f) > 0 {
		return f[0]
	}
	return ""
}

// lineShifter maps new-side line numbers of the old diff to the new diff of the same patch, hunk by hunk.
// Limitation: a line between two hunks takes the preceding hunk's offset, so a base change that lands between two
// hunks of the same file moves it by an amount we can't see. Evidence checks are not re-run on copied findings.
func lineShifter(oldFiles, newFiles []*DiffFile) func(path string, line int) int {
	starts := func(df *DiffFile) []int {
		var s []int
		for _, h := range df.Hunks {
			n := 0
			for _, l := range h.Lines {
				if l.N > 0 {
					n = l.N
					break
				}
			}
			s = append(s, n)
		}
		return s
	}
	type pair struct{ o, n []int }
	m := map[string]pair{}
	for _, nf := range newFiles {
		for _, of := range oldFiles {
			if of.Path == nf.Path && len(of.Hunks) == len(nf.Hunks) {
				m[nf.Path] = pair{starts(of), starts(nf)}
			}
		}
	}
	return func(path string, line int) int {
		p, ok := m[path]
		if !ok || len(p.o) == 0 {
			return 0
		}
		d := p.n[0] - p.o[0]
		for i := range p.o {
			if p.o[i] > 0 && p.o[i] <= line {
				d = p.n[i] - p.o[i]
			}
		}
		return d
	}
}

// copyIfUnchanged copies prev's result when the PR's patch is the same as when prev ran. It runs only for a
// review made by the preset pipeline, and only when the requested depth (if any) matches prev's. A review the Action
// started gets an explainer run of its own when prev has none.
func (r *Review) copyIfUnchanged(ctx context.Context, prev *Review, tree, diffText string, files []*DiffFile, posted map[string]bool) bool {
	prev.mu.Lock()
	preset := prev.Preset
	prev.mu.Unlock()
	if preset == nil || (r.depth != "" && r.depth != preset.Name) {
		return false
	}
	old := string(prev.artifact("pr.diff"))
	if id := patchID(tree, diffText); id == "" || id != patchID(tree, old) {
		return false
	}
	var cp Review
	if json.Unmarshal(prev.snapshot(), &cp) != nil {
		return false
	}
	shift, diff := lineShifter(parseDiff(old), files), commentable(files)
	for _, f := range cp.Findings { // what people did with each finding comes with it: posted stays posted
		d := shift(f.Path, f.Line)
		f.Line += d
		if f.StartLine > 0 {
			f.StartLine += d
		}
		for i := range f.Evidence {
			if f.Evidence[i].Side != "base" {
				f.Evidence[i].Line += shift(f.Evidence[i].Path, f.Evidence[i].Line)
			}
		}
		f.InDiff = f.Repo == "" && canComment(diff, f.Path, f.Line, f.StartLine)
		f.Selected = f.Selected && f.InDiff && !posted[f.Fingerprint] && !postedOutcome(f.Outcome) && f.Outcome != "dismissed"
		f.CarriedFrom = prev.ID
		f.Comment = renderComment(f)
	}
	claude := "no model call"
	if cp.Explainer == nil && actionReview(r) {
		// copied from a review that skipped the explainer (quick) or whose explainer failed: the Action's PR comment
		// carries the sequence diagram, so this one runs it, with the standard depth's settings
		p := presets["standard"]
		claude = "only the explainer ran"
		r.emit(Event{Phase: "explain", Message: "Generating the visual explainer"})
		ex, err := explainRun(ctx, r, explainVars(r), tree, []string{r.dir()}, p.ExplainModel, p.ExplainEffort, p.ExplainBudget)
		if err != nil {
			cp.ExplainErr = err.Error()
			r.emit(Event{Phase: "explain", Message: "Visual explainer failed: " + err.Error()})
		} else {
			cp.Explainer, cp.ExplainErr = ex, ""
			r.emit(Event{Phase: "explain", Message: "Visual explainer ready"})
		}
	}
	r.mu.Lock()
	r.Summary, r.Risk, r.RiskReason, r.Walkthrough, r.Checklist, r.Questions = cp.Summary, cp.Risk, cp.RiskReason, cp.Walkthrough, cp.Checklist, cp.Questions
	r.Findings, r.Stats, r.Explainer, r.ExplainErr, r.Coverage, r.Model = cp.Findings, cp.Stats, cp.Explainer, cp.ExplainErr, cp.Coverage, cp.Model
	r.Preset = &PresetInfo{Name: preset.Name, Reason: fmt.Sprintf("unchanged since %s (same patch after a rebase or base merge); copied, %s", prev.ID, claude)}
	r.SummaryBody = renderBody(r)
	r.Status = "done"
	if r.Continued != nil {
		r.Continued.Carried = len(cp.Findings)
	}
	r.mu.Unlock()
	if b := prev.artifact("verdicts.json"); b != nil { // so the next push can carry them over
		os.WriteFile(filepath.Join(r.dir(), "verdicts.json"), b, privFile)
	}
	r.emit(Event{Phase: "done", Message: "Unchanged since " + prev.ID + ": copied its result, " + claude})
	return true
}

// focusSince writes ctx/focus.diff (prev head..HEAD) when prev's head is an ancestor of HEAD, and returns the
// prompt section, the parsed focus diff and prev's saved verdicts. Without a usable prev it returns "(none)".
func (r *Review) focusSince(prev *Review, tree string, diffArgs []string, ctxDir string) (string, []*DiffFile, map[string][]Verdict) {
	if prev == nil {
		return "(none)", nil, nil
	}
	from := reviewHead(prev)
	if _, err := git(tree, "merge-base", "--is-ancestor", from, "HEAD"); err != nil {
		return "(none: the history was rewritten since the last review)", nil, nil
	}
	var spec []string
	if len(diffArgs) > 2 {
		spec = diffArgs[2:] // "--", ".", the ignore globs
	}
	fd, _ := git(tree, append([]string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "-M", from, "HEAD"}, spec...)...)
	if strings.TrimSpace(fd) == "" {
		return "(none)", nil, nil
	}
	os.WriteFile(filepath.Join(ctxDir, "focus.diff"), []byte(fd), privFile)
	stat, _ := git(tree, append([]string{"diff", "--stat=120", "--no-ext-diff", "--no-textconv", from, "HEAD"}, spec...)...)
	var verdicts map[string][]Verdict
	json.Unmarshal(prev.artifact("verdicts.json"), &verdicts)
	files := parseDiff(fd)
	r.emit(Event{Phase: "review", Message: fmt.Sprintf("Incremental: %d files changed since review %s", len(files), prev.ID)})
	return fmt.Sprintf("prism review %s covered head %s. The author pushed since; these files changed (diff of only these changes: `%s/focus.diff`):\n```\n%s```\nSpend most of your budget on these changes. The rest was reviewed before (see the previous findings), but still report a new problem you notice anywhere in the PR.",
		prev.ID, short(from), ctxDir, stat), files, verdicts
}

// touched: the focus diff has a hunk within ±2 lines of the finding's range, its evidence or its flow steps.
func touched(focus []*DiffFile, f *Finding) bool {
	type span struct {
		path   string
		lo, hi int
	}
	lo := f.Line
	if f.StartLine > 0 {
		lo = f.StartLine
	}
	spans := []span{{f.Path, lo, f.Line}}
	for _, e := range f.Evidence {
		if e.Side != "base" {
			spans = append(spans, span{e.Path, e.Line, e.Line})
		}
	}
	if f.Flow != nil {
		for _, s := range append(append([]FlowStep{f.Flow.Source}, f.Flow.Hops...), f.Flow.Sink) {
			if s.Repo == "" {
				spans = append(spans, span{s.Path, s.Line, s.Line})
			}
		}
	}
	for _, df := range focus {
		for _, s := range spans {
			if df.Path != s.path && df.OldPath != s.path {
				continue
			}
			for _, h := range df.Hunks {
				first, last := 0, 0
				for _, l := range h.Lines {
					if l.N > 0 {
						if first == 0 {
							first = l.N
						}
						last = l.N
					}
				}
				if first == 0 || (first <= s.hi+2 && last >= s.lo-2) { // no new-side lines: the file went away
					return true
				}
			}
		}
	}
	return false
}

// sortedKeys is for stable output in reports.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// carryVerdicts is how an incremental review verifies only new fingerprints: a finding whose verdict from the
// previous review (prevRv) had no error and whose lines the push since didn't touch gets that verdict again instead
// of a new verifier run. It returns the findings still to verify and the carried verdicts by verdictKey.
func (r *Review) carryVerdicts(verify []*Finding, prevRv *Review, prevVerdicts map[string][]Verdict, focusFiles []*DiffFile, env GateEnv) ([]*Finding, map[string][]Verdict) {
	carried := map[string][]Verdict{}
	if len(prevVerdicts) == 0 {
		return verify, carried
	}
	keep := []*Finding{}
	r.mu.Lock()
	for _, f := range verify {
		if v, _ := lookupVerdict(prevVerdicts, f); len(v) > 0 && v[0].Error == "" && !touched(focusFiles, f) {
			applyVerdict(f, v, env)
			f.VerifierReason = fmt.Sprintf("%s\n\nCarried over from review %s (these lines did not change since).", f.VerifierReason, prevRv.ID)
			carried[verdictKey(f)] = v
			continue
		}
		keep = append(keep, f)
	}
	r.mu.Unlock()
	if n := len(verify) - len(keep); n > 0 {
		r.emit(Event{Phase: "verify", Message: fmt.Sprintf("Carried %d verdicts over from %s", n, prevRv.ID)})
	}
	return keep, carried
}
