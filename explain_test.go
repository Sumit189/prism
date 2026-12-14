package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// "Generate explainer": only for a finished review without one; one run at a time; the explainer lands on the
// review and, while nothing is posted, the summary gains its diagrams; a failure is recorded for "Try again".
func TestGenerateExplainer(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	oldRun, oldHead := runModel, prHead
	t.Cleanup(func() { runModel, prHead = oldRun, oldHead })
	headDir := t.TempDir()
	prHead = func(string, string, int, string) (string, error) { return headDir, nil }
	release, fail := make(chan struct{}), false
	var prompt string
	runModel = func(_ context.Context, r ModelRun, out any) error {
		prompt = r.Prompt
		<-release
		if fail {
			return errString("structured output failed")
		}
		return json.Unmarshal([]byte(`{"story":"Adds a check.","sequence":"sequenceDiagram\n  C->>A: deleteUser\n  A-->>C: ok","lenses":[]}`), out)
	}
	rv := &Review{ID: "gen1", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 7, HeadSHA: "abc", Title: "Admin tools"},
		Files: []*DiffFile{{Path: "admin.js", Additions: 18}}, Summary: "s"}
	running := &Review{ID: "gen2", Status: "running"}
	has := &Review{ID: "gen3", Status: "done", Explainer: &Explainer{Story: "x"}}
	putReview(t, rv)
	putReview(t, running)
	putReview(t, has)

	for id, code := range map[string]int{"gen2": 409, "gen3": 409} {
		if w := do(t, h, "POST", "/api/reviews/"+id+"/explain", "", tok); w.Code != code {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body)
		}
	}
	if w := do(t, h, "POST", "/api/reviews/gen1/explain", "", tok); w.Code != 200 {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/reviews/gen1/explain", "", tok); w.Code != 409 {
		t.Fatalf("second start while running: %d", w.Code)
	}
	var snap struct {
		Explaining bool `json:"explaining"`
	}
	json.Unmarshal(do(t, h, "GET", "/api/reviews/gen1", "", tok).Body.Bytes(), &snap)
	if !snap.Explaining {
		t.Fatal("not served as explaining while it runs")
	}
	release <- struct{}{}
	waitFor(t, "the explainer run", func() bool { return !explainingNow("gen1") })
	rv.mu.Lock()
	ex, body := rv.Explainer, rv.SummaryBody
	rv.mu.Unlock()
	if ex == nil || ex.Sequence == "" || !strings.Contains(body, "```mermaid") {
		t.Fatalf("explainer %+v, summary:\n%s", ex, body)
	}
	if !strings.Contains(prompt, "admin.js | +18 -0") || !strings.Contains(prompt, "Admin tools") {
		t.Fatalf("prompt lacks the files or title:\n%.600s", prompt)
	}

	// a failure is kept for "Try again", and a posted summary is left alone
	rv.mu.Lock()
	rv.Explainer, rv.Submitted, rv.SummaryBody = nil, &Submitted{URL: "u"}, "posted"
	rv.mu.Unlock()
	fail = true
	do(t, h, "POST", "/api/reviews/gen1/explain", "", tok)
	release <- struct{}{}
	waitFor(t, "the explainer run", func() bool { return !explainingNow("gen1") })
	rv.mu.Lock()
	defer rv.mu.Unlock()
	if rv.Explainer != nil || !strings.Contains(rv.ExplainErr, "structured output") || rv.SummaryBody != "posted" {
		t.Fatalf("after a failure: %+v %q %q", rv.Explainer, rv.ExplainErr, rv.SummaryBody)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
