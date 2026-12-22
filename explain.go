package main

// The explainer on its own: the review pipeline runs it next to the review pass, and "Generate explainer" runs it
// on a finished review that has none (a quick review skips it, or the run failed). Both go through explainRun.

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// explainRun asks Claude for the explainer of a review whose diff is at vars["out"]/pr.diff and whose code is
// checked out at tree. A sequence diagram that wouldn't draw is dropped.
func explainRun(ctx context.Context, r *Review, vars map[string]string, tree string, dirs []string, model, effort string, budget float64, turns int) (*Explainer, error) {
	var ex Explainer
	st := &RunStats{Pass: "explain", Model: resolveModel(model)}
	err := runModel(ctx, ModelRun{Prompt: fill(prompt("explain.md"), vars), Schema: explainSchema, Dir: tree, AddDirs: dirs,
		Model: model, Effort: effort, MaxTurns: cmp.Or(turns, 25), MaxBudgetUSD: budget, Timeout: 20 * time.Minute,
		Log: filepath.Join(r.dir(), "run-explain.jsonl"), Stats: st,
		Activity: func(a string) { r.emit(Event{Phase: "explain", Agent: "explain", Activity: a}) }}, &ex)
	r.addRun(st, err)
	if err != nil {
		return nil, err
	}
	ex.Sequence = cleanSequence(ex.Sequence) // only diagrams that draw are kept
	return &ex, nil
}

// explainVars fills the explainer prompt from what the review already holds: its diff (written to its folder as
// pr.diff), its files and the PR's title and body.
func explainVars(rv *Review) map[string]string {
	rv.mu.Lock()
	defer rv.mu.Unlock()
	var stat strings.Builder
	for _, f := range rv.Files {
		fmt.Fprintf(&stat, " %s | +%d -%d\n", f.Path, f.Additions, f.Deletions)
	}
	return map[string]string{"out": rv.dir(), "title": untrustedText(rv.PR.Title), "body": untrustedText(clip(rv.PR.Body, 4000)),
		"stat": stat.String()}
}

// actionReview: the GitHub Action started this review. Its PR comment always carries the sequence diagram, so it
// always runs the explainer and always keeps the summary comment, whatever the depth and the repository's settings.
func actionReview(r *Review) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Trigger != nil && r.Trigger.Source == "action"
}

// explaining: the reviews whose explainer is being generated now, so a second click doesn't start another run.
var explaining sync.Map // review id -> struct{}

func explainingNow(id string) bool { _, ok := explaining.Load(id); return ok }

func explainRoutes(api registrar) {
	api("POST /api/reviews/{id}/explain", func(w http.ResponseWriter, req *http.Request) (any, error) {
		rv, err := find(req)
		if err != nil {
			return nil, err
		}
		rv.mu.Lock()
		status, has := rv.Status, rv.Explainer != nil
		rv.mu.Unlock()
		if status != "done" {
			return nil, codeErr{409, "the review hasn't finished"}
		}
		if has {
			return nil, codeErr{409, "this review already has an explainer"}
		}
		if why := overBudget(); why != "" {
			return nil, codeErr{429, "not started: " + why}
		}
		if _, busy := explaining.LoadOrStore(rv.ID, struct{}{}); busy {
			return nil, codeErr{409, "the explainer is already being generated"}
		}
		release, err := startInteractive()
		if err != nil {
			explaining.Delete(rv.ID)
			return nil, err
		}
		go func() {
			defer release()
			generateExplainer(rv)
		}()
		return map[string]bool{"explaining": true}, nil
	})
}

// generateExplainer runs the explainer for a finished review: the standard depth's settings, the review's diff and
// a checkout of its head (checked out again when cleaned up). The summary is redrawn with the diagrams when it
// hasn't been posted yet.
var generateExplainer = func(rv *Review) {
	defer explaining.Delete(rv.ID)
	rv.borrow()
	defer rv.giveBack()
	fail := func(err error) {
		rv.mu.Lock()
		rv.ExplainErr = err.Error()
		rv.mu.Unlock()
		rv.save()
		rv.emit(Event{Phase: "explain", Message: "Visual explainer failed: " + err.Error()})
	}
	tree, err := chatTree(rv)
	if err != nil {
		fail(err)
		return
	}
	vars := explainVars(rv)
	rv.mu.Lock()
	related := append([]Related(nil), rv.Related...)
	rv.mu.Unlock()
	p := presets["standard"]
	rv.emit(Event{Phase: "explain", Message: "Generating the visual explainer"})
	ex, err := explainRun(context.Background(), rv, vars, tree, append([]string{rv.dir()}, chatRelatedDirs(rv, related)...), p.ExplainModel, p.ExplainEffort, p.ExplainBudget, p.ExplainTurns)
	if err != nil {
		fail(err)
		return
	}
	rv.mu.Lock()
	rv.Explainer, rv.ExplainErr = ex, ""
	if rv.Submitted == nil {
		rv.SummaryBody = renderBody(rv) // not posted yet: the summary gains the diagrams
	}
	rv.mu.Unlock()
	rv.save()
	rv.emit(Event{Phase: "explain", Message: "Visual explainer ready"})
}
