package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

const actionSeq = "sequenceDiagram\n  participant U as User\n  U->>A: call\n  A-->>U: done"

// stubClaudeForAction answers the review pass with an empty review and the explainer with a sequence diagram,
// counting explainer runs and recording their settings.
func stubClaudeForAction(t *testing.T) (*int, *[]ModelRun) {
	t.Helper()
	var mu sync.Mutex
	n, runs := 0, &[]ModelRun{}
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(ctx context.Context, cr ModelRun, out any) error {
		switch out := out.(type) {
		case *rawReview:
			*out = rawReview{Summary: "Changes a.", Risk: "low"}
		case *Explainer:
			mu.Lock()
			n++
			*runs = append(*runs, cr)
			mu.Unlock()
			out.Story, out.Sequence = "story", actionSeq
		default:
			t.Errorf("unexpected Claude run: %T", out)
		}
		return nil
	}
	return &n, runs
}

// Every review runs the explainer, at quick depth too (the fast model at low effort), whatever started it: every
// summary posted on GitHub carries the diagrams.
func TestQuickDepthRunsExplainer(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{"a.js": "x\n"}, map[string]string{"a.js": "y\n"})
	diff, _ := git(tree, "diff", mb, "HEAD")
	in := prInput{Tree: tree, BaseRef: "origin/main", MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff, Title: "t", Body: "b"}
	calls, runs := stubClaudeForAction(t)
	q := presets["quick"]
	for i, trig := range []*Trigger{{Source: "action"}, nil, {Source: "github"}, {Source: "comment"}, {Source: "slack"}} {
		*calls, *runs = 0, nil
		r := &Review{ID: fmt.Sprintf("o-r-%d-quick", i+1), Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: i + 1}, Trigger: trig}
		if err := r.review(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		if r.Preset == nil || r.Preset.Name != "quick" || *calls != 1 || r.Explainer == nil || r.Explainer.Sequence == "" {
			t.Fatalf("trigger %+v: preset %+v, explainer runs %d, explainer %+v", trig, r.Preset, *calls, r.Explainer)
		}
		if cr := (*runs)[0]; cr.Model != q.ExplainModel || cr.Effort != "low" || cr.MaxBudgetUSD != q.ExplainBudget {
			t.Errorf("trigger %+v: explainer settings: model %q effort %q budget %v", trig, cr.Model, cr.Effort, cr.MaxBudgetUSD)
		}
	}
}

// A review that copies an unchanged earlier review without an explainer runs the explainer, and only it, whatever
// started it: its post carries the diagrams.
func TestCopyRunsExplainer(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{"a.js": "x\n"}, map[string]string{"a.js": "y\n"})
	head := mustGit(t, tree, "rev-parse", "HEAD")
	diff := mustGit(t, tree, "diff", mb, head) + "\n"
	prevReview(t, "o-r-1-prev", "0123456789abcdef", diff)
	calls, _ := stubClaudeForAction(t)
	r := &Review{ID: "o-r-1-new", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head}, Trigger: &Trigger{Source: "github"}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff}); err != nil {
		t.Fatal(err)
	}
	if r.Preset == nil || !strings.Contains(r.Preset.Reason, "unchanged since o-r-1-prev") || !strings.Contains(r.Preset.Reason, "only the explainer ran") {
		t.Fatalf("not copied: %+v", r.Preset)
	}
	if *calls != 1 || r.Explainer == nil || r.Explainer.Sequence == "" || !strings.Contains(r.SummaryBody, "```mermaid") {
		t.Fatalf("copy without the explainer: runs %d, explainer %+v", *calls, r.Explainer)
	}
}

// stickyEnv: settings with a public URL, and every summary comment captured instead of posted.
func stickyEnv(t *testing.T, base string) *[]string {
	t.Helper()
	authServer(t)
	updateSettings(func(s *Settings) { s.BaseURL = base })
	t.Cleanup(func() { updateSettings(func(s *Settings) { s.BaseURL = "" }) })
	var mu sync.Mutex
	posted := &[]string{}
	old := upsertSticky
	upsertSticky = func(owner, repo string, num int, body string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		*posted = append(*posted, body)
		return "https://github.com/acme/web/pull/5#issuecomment-1", nil
	}
	t.Cleanup(func() {
		upsertSticky = old
		store.Lock()
		store.m = map[string]*Review{}
		store.Unlock()
	})
	return posted
}

func actionExplainer(t *testing.T) *Explainer {
	t.Helper()
	var ex Explainer
	if err := json.Unmarshal([]byte(`{"story":"s","sequence":`+strconvQuote(actionSeq)+`,"lenses":[{"id":"flow","title":"Flow","description":"",
	  "nodes":[{"id":"a","label":"deleteUser","kind":"function","status":"modified","detail":""},{"id":"b","label":"users","kind":"table","status":"unchanged","detail":""}],
	  "edges":[{"from":"a","to":"b","label":"writes","status":"unchanged"}],"steps":[]}]}`), &ex); err != nil {
		t.Fatal(err)
	}
	if flowMermaid(ex.Lenses[0]) == "" {
		t.Fatal("fixture lens draws no flowchart")
	}
	return &ex
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

// The Action's review posts the summary comment at start with the link to prism, even on a repository without
// the summary comment turned on (acme/web isn't listed at all), and its final version carries the sequence diagram
// as an open mermaid block, never the flowchart.
func TestActionStickyCarriesLinkAndSequence(t *testing.T) {
	posted := stickyEnv(t, "https://prism.example.com/")
	r := &Review{ID: "acme-web-5-20261211-090000", Status: "running", PR: PRInfo{Owner: "acme", Repo: "web", Number: 5}, Trigger: &Trigger{Source: "action"}}
	putReview(t, r)
	link := "https://prism.example.com/#/reviews/acme-web-5-20261211-090000"

	stickyStart(r)
	if len(*posted) != 1 || !strings.Contains((*posted)[0], link) || !strings.Contains((*posted)[0], "Reviewing this pull request") {
		t.Fatalf("start comment: %q", *posted)
	}
	if r.Sticky == "" {
		t.Error("the comment's URL was not kept")
	}

	r.mu.Lock()
	r.Status, r.Risk, r.Summary, r.Explainer = "done", "low", "Changes how users are deleted.", actionExplainer(t)
	r.mu.Unlock()
	stickyDone(r)
	if len(*posted) != 2 {
		t.Fatalf("final comment not posted: %d", len(*posted))
	}
	final := (*posted)[1]
	for _, want := range []string{stickyMarker, "Changes how users are deleted.", "How it runs after this change", "```mermaid\nsequenceDiagram\n", "p0 as U", "p0->>p1: call", link,
		"What changed", "```mermaid\nflowchart"} {
		if !strings.Contains(final, want) {
			t.Errorf("final comment lacks %q:\n%s", want, final)
		}
	}
	if strings.Index(final, "What changed") > strings.Index(final, "How it runs after this change") {
		t.Error("the diagrams are out of order: what changed comes first")
	}
	for _, bad := range []string{"<details>"} {
		if strings.Contains(final, bad) {
			t.Errorf("final comment has %q:\n%s", bad, final)
		}
	}

	// the explainer failed: one plain sentence instead of the diagram
	r.mu.Lock()
	r.Explainer, r.ExplainErr = nil, "claude: exit 1 in /Users/someone/.prism"
	r.mu.Unlock()
	out := renderSticky(r, time.Now())
	if strings.Contains(out, "```mermaid") || !strings.Contains(out, "No sequence diagram: the explainer failed") || strings.Contains(out, "/Users/") {
		t.Errorf("failed explainer:\n%s", out)
	}
	// an explainer whose sequence doesn't draw
	r.mu.Lock()
	r.Explainer, r.ExplainErr = &Explainer{Story: "s", Sequence: "flowchart LR\n A-->B"}, ""
	r.mu.Unlock()
	if out := renderSticky(r, time.Now()); strings.Contains(out, "```mermaid") || !strings.Contains(out, "did not produce one") {
		t.Errorf("undrawable sequence:\n%s", out)
	}

	// a newer triggered review of the PR is running: this one leaves the comment alone
	putReview(t, &Review{ID: "acme-web-5-newer", Status: "running", PR: PRInfo{Owner: "acme", Repo: "web", Number: 5}, Trigger: &Trigger{Source: "action"}})
	getReview("acme-web-5-newer").seq = r.seq + 1
	stickyDone(r)
	if len(*posted) != 2 {
		t.Errorf("a superseded review rewrote the comment")
	}
}

// An Action review replaced by a newer review that won't write the summary comment (an automatic review on a
// repository with the comment off) still writes its last state, so the PR isn't left with "Reviewing" for good.
func TestActionStickyReplacedByNonPostingReview(t *testing.T) {
	posted := stickyEnv(t, "https://prism.example.com/")
	r := &Review{ID: "acme-web-6-action", Status: "running", PR: PRInfo{Owner: "acme", Repo: "web", Number: 6}, Trigger: &Trigger{Source: "action"}}
	putReview(t, r)
	stickyStart(r)
	newer := &Review{ID: "acme-web-6-github", Status: "running", PR: PRInfo{Owner: "acme", Repo: "web", Number: 6}, Trigger: &Trigger{Source: "github"}}
	putReview(t, newer)
	newer.seq = r.seq + 1
	r.mu.Lock()
	r.Status, r.Error, r.Stopped = "error", stoppedMsg, true
	r.mu.Unlock()
	stickyDone(r)
	if len(*posted) != 2 || !strings.Contains((*posted)[1], "Stopped before it finished") {
		t.Fatalf("replaced action review left its comment at the start version: %q", *posted)
	}
	// the newer review is the Action's too: it writes the comment, this one doesn't
	newer.mu.Lock()
	newer.Trigger = &Trigger{Source: "action"}
	newer.mu.Unlock()
	stickyDone(r)
	if len(*posted) != 2 {
		t.Errorf("a review replaced by a newer Action review rewrote the comment")
	}
}

// Without a public URL the start comment still posts and says where the review is.
func TestActionStickyWithoutPublicURL(t *testing.T) {
	posted := stickyEnv(t, "")
	r := &Review{ID: "acme-web-5-20261211-090000", Status: "running", PR: PRInfo{Owner: "acme", Repo: "web", Number: 5}, Trigger: &Trigger{Source: "action"}}
	putReview(t, r)
	stickyStart(r)
	if len(*posted) != 1 || !strings.Contains((*posted)[0], "under Reviews (`acme-web-5-20261211-090000`)") || strings.Contains((*posted)[0], "](") {
		t.Fatalf("start comment without a public URL: %q", *posted)
	}
}

// Other triggers: no comment on a repository without the summary comment. On one with it the comment carries both
// diagrams too (every review's do, whoever started it), but no where-to-find-it line.
func TestOtherTriggersSticky(t *testing.T) {
	posted := stickyEnv(t, "")
	for _, src := range []string{"github", "comment", "slack"} {
		r := &Review{ID: "acme-web-5-" + src, Status: "running", PR: PRInfo{Owner: "acme", Repo: "web", Number: 5}, Trigger: &Trigger{Source: src}}
		putReview(t, r)
		stickyStart(r)
		r.mu.Lock()
		r.Status, r.Explainer = "done", actionExplainer(t)
		r.mu.Unlock()
		stickyDone(r)
		if len(*posted) != 0 {
			t.Fatalf("%s review posted on a repository without the summary comment: %q", src, *posted)
		}
		withEx := renderSticky(r, time.Unix(0, 0))
		if !strings.Contains(withEx, "What changed") || !strings.Contains(withEx, "How it runs after this change") || strings.Contains(withEx, "under Reviews") {
			t.Errorf("%s review's comment:\n%s", src, withEx)
		}
		r.Status = "running"
		if out := renderSticky(r, time.Unix(0, 0)); strings.Contains(out, "under Reviews") {
			t.Errorf("%s start comment changed:\n%s", src, out)
		}
		store.Lock()
		delete(store.m, r.ID)
		store.Unlock()
	}
	// a repository with the summary comment on: posted at start and end, with the diagrams
	updateSettings(func(s *Settings) { s.Repos = append(s.Repos, RepoCfg{Repo: "acme/api", Sticky: true}) })
	r := &Review{ID: "acme-api-5-github", Status: "running", PR: PRInfo{Owner: "acme", Repo: "api", Number: 5}, Trigger: &Trigger{Source: "github"}}
	putReview(t, r)
	stickyStart(r)
	r.mu.Lock()
	r.Status, r.Explainer = "done", actionExplainer(t)
	r.mu.Unlock()
	stickyDone(r)
	if len(*posted) != 2 || !strings.Contains((*posted)[1], "```mermaid\nflowchart") || strings.Contains((*posted)[1], "under Reviews") || !strings.Contains((*posted)[1], "automatic") {
		t.Errorf("listed repository: %q", *posted)
	}
	// and the repository's setting off silences it, as before
	updateSettings(func(s *Settings) { s.Repos[len(s.Repos)-1].Sticky = false })
	stickyDone(r)
	if len(*posted) != 2 {
		t.Errorf("posted with the summary comment off")
	}
}

// The summary comment says a person posts the inline comments only when posting is held (for everyone, or for the
// repository); otherwise prism posts them itself. A size-limit failure names the limits, not a deep review.
func TestStickyPostingAndSizeLimitWording(t *testing.T) {
	stickyEnv(t, "")
	r := &Review{ID: "acme-api-6", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 6}}
	held := "Inline comments are posted after a person checks them in prism."
	if out := renderSticky(r, time.Unix(0, 0)); strings.Contains(out, held) || !strings.Contains(out, "Inline comments are on the changed lines.") {
		t.Fatalf("posting on:\n%s", out)
	}
	updateSettings(func(s *Settings) { s.Repos = append(s.Repos, RepoCfg{Repo: "acme/api", Hold: true}) })
	if out := renderSticky(r, time.Unix(0, 0)); !strings.Contains(out, held) {
		t.Fatalf("repository held:\n%s", out)
	}
	updateSettings(func(s *Settings) { s.Repos, s.ManualPost = nil, true })
	if out := renderSticky(r, time.Unix(0, 0)); !strings.Contains(out, held) {
		t.Fatalf("posting off for everyone:\n%s", out)
	}
	for msg, want := range map[string]string{
		"PR too large to review: 200000 changed lines (the limit is 100000, PRISM_MAX_PR_LINES)": "an admin can raise PRISM_MAX_PR_LINES or PRISM_MAX_DIFF_MB",
		"PR too large to review: its diff is over 10 MB (PRISM_MAX_DIFF_MB)":                     "an admin can raise PRISM_MAX_PR_LINES or PRISM_MAX_DIFF_MB",
		"PR too large for the standard preset (x); try deep":                                     "Start a deep review",
	} {
		if got := publicError(msg, false); !strings.Contains(got, want) {
			t.Errorf("publicError(%q) = %q", msg, got)
		}
	}
}

// On a repository with the summary comment, a review with nothing new posts no review of its own: the summary
// comment says so, with both diagrams, whoever started the review. Model-written diagram labels can't carry prism's
// marker syntax onto the pull request.
func TestStickyNothingNewWithDiagrams(t *testing.T) {
	posted := stickyEnv(t, "")
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) {
		t.Error("posted a review: the summary comment says it")
		return "", nil
	}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) {
		return map[string]bool{"aaaaaaaaaaaa": true}, nil, nil
	}
	updateSettings(func(s *Settings) { s.Repos = append(s.Repos, RepoCfg{Repo: "acme/web", Sticky: true}) })
	ex := actionExplainer(t)
	ex.Lenses[0].Nodes[0].Label = "prism:fp=0123456789ab"
	r := &Review{ID: "acme-web-7-github", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "web", Number: 7, HeadSHA: "abc"},
		Trigger: &Trigger{Source: "github"}, Explainer: ex,
		Findings: []*Finding{{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1}}}
	putReview(t, r)
	autoPost(r)
	if r.Submitted == nil || r.Submitted.None == "" || len(*posted) != 1 {
		t.Fatalf("settled %+v, %d comments", r.Submitted, len(*posted))
	}
	out := (*posted)[0]
	for _, want := range []string{"Nothing new to post: what it found is already commented on the pull request.", "```mermaid\nflowchart", "```mermaid\nsequenceDiagram"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "prism:fp=0123456789ab") || strings.Contains(out, "Inline comments are on the changed lines") {
		t.Errorf("comment:\n%s", out)
	}
}

// The summary comment's last state is "sticky" work (recovery.go): a failed edit is retried by the policy, and an
// edit a stop cut off is due again at start, so the comment never says "Reviewing" for good after the review is done.
func TestStickyDoneIsRecoveryWork(t *testing.T) {
	posted := stickyEnv(t, "")
	updateSettings(func(s *Settings) { s.Repos = append(s.Repos, RepoCfg{Repo: "acme/web", Sticky: true}) })
	fail := true
	inner := upsertSticky
	upsertSticky = func(owner, repo string, num int, body string) (string, error) {
		if fail {
			return "", &APIError{Status: 502, Msg: "Bad Gateway"}
		}
		return inner(owner, repo, num, body)
	}
	r := &Review{ID: "acme-web-31", Status: "done", PR: PRInfo{Owner: "acme", Repo: "web", Number: 31}, Trigger: &Trigger{Source: "github"}}
	putReview(t, r)
	stickyDone(r)
	w, ok := getWork(workID("sticky", r.ID))
	if !ok || w.Status != "retrying" || w.Reason != "server" || w.Link != "#/reviews/"+r.ID {
		t.Fatalf("a failed summary edit: %+v", w)
	}
	fail = false
	if !runWork(w) {
		t.Fatal("the retry didn't run")
	}
	if w, _ := getWork(workID("sticky", r.ID)); w.Status != "done" || len(*posted) != 1 || strings.Contains((*posted)[0], "Reviewing") {
		t.Fatalf("after the retry: %+v %q", w, *posted)
	}
	// a stop during the edit: the row was running, so the start makes it due again
	workSet("sticky", r.ID, "", "running", nil)
	recoverAtStart()
	if w, _ := getWork(workID("sticky", r.ID)); w.Status != "retrying" || w.Reason != "crash" {
		t.Fatalf("cut off by a stop: %+v", w)
	}
}

// An older review whose post (or its own summary update) is retried after a newer review of the PR finished leaves
// the summary comment alone: it speaks for the newer head.
func TestStickyOlderReviewLeavesNewerSummary(t *testing.T) {
	posted := stickyEnv(t, "")
	updateSettings(func(s *Settings) { s.Repos = append(s.Repos, RepoCfg{Repo: "acme/web", Sticky: true}) })
	old := &Review{ID: "acme-web-40-a", Status: "done", CreatedAt: "2026-12-01T10:00:00Z", PR: PRInfo{Owner: "acme", Repo: "web", Number: 40, HeadSHA: "aaaaaaa"}, Trigger: &Trigger{Source: "github"}}
	putReview(t, old)
	newer := &Review{ID: "acme-web-40-b", Status: "done", CreatedAt: "2026-12-01T10:05:00Z", PR: PRInfo{Owner: "acme", Repo: "web", Number: 40, HeadSHA: "bbbbbbb"}, Trigger: &Trigger{Source: "github"}}
	putReview(t, newer)
	stickyDone(newer)
	if len(*posted) != 1 {
		t.Fatalf("the newest review's summary: %d writes", len(*posted))
	}
	stickyDone(old) // autoPost's deferred write after a retried post settled as "a newer review posts instead"
	if err := retrySticky(Work{Kind: "sticky", Target: old.ID}); err != nil {
		t.Fatal(err)
	}
	if len(*posted) != 1 {
		t.Fatalf("an older review rewrote the newer one's summary: %q", (*posted)[1:])
	}
	// a newer review that stopped doesn't speak for the PR: the older one's summary still goes up
	newer.mu.Lock()
	newer.Status = "error"
	newer.mu.Unlock()
	stickyDone(old)
	if len(*posted) != 2 {
		t.Fatalf("with the newer review stopped: %d writes", len(*posted))
	}
}

// A wide cross-repo review fits GitHub's comment limit: the Other repositories section is cut to what fits, says
// every item is in prism, keeps each listed finding's summary marker, and still closes its <details>.
func TestStickyFitsGitHubLimit(t *testing.T) {
	stickyEnv(t, "")
	r := &Review{ID: "acme-api-7", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 7, HeadSHA: "abcdef1"}}
	long := strings.Repeat("this exported function is called with the old argument order and must change ", 3)
	for i := range 120 {
		f := &Finding{ID: fmt.Sprintf("f%d", i), Fingerprint: fmt.Sprintf("%012x", i+1), Status: "verified", Severity: "high", Path: "lib/api.go", Line: 10 + i,
			Title: fmt.Sprintf("Breaking change number %d %s", i, long[:80])}
		for j := range 3 {
			f.Repos = append(f.Repos, CrossRepo{Repo: fmt.Sprintf("acme/svc%d", j), Kind: "breaks", Change: long, Path: "cmd/main.go", Line: i + 1})
		}
		r.Findings = append(r.Findings, f)
	}
	for i := range 200 {
		r.HeadsUps = append(r.HeadsUps, HeadsUp{Repo: fmt.Sprintf("acme/svc%d", i%20), Path: "x.go", Line: i + 1, Note: long})
	}
	out := renderSticky(r, time.Unix(0, 0))
	if n := len([]rune(out)); n > 65536 {
		t.Fatalf("summary comment of %d characters: GitHub refuses it", n)
	}
	if !strings.Contains(out, "too long for this comment: every one is in prism") {
		t.Fatalf("no note that the section was cut")
	}
	at := strings.Index(out, "<strong>Other repositories</strong>")
	sec := out[strings.LastIndex(out[:at], "<details"):]
	if strings.Count(sec, "<details") != strings.Count(sec, "</details>") {
		t.Fatal("the cut section leaves a <details> open")
	}
	for _, f := range r.Findings {
		if !strings.Contains(out, "prism:sfp="+f.Fingerprint) {
			t.Fatalf("finding %s lost its summary marker", f.Fingerprint)
		}
	}
	if !strings.Contains(out, "<sub>Updated ") {
		t.Fatal("the date line was cut")
	}
}
