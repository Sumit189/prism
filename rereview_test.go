package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// forcePushFixture: a PR changes a.js, b.js and c.js (head1); then the base moves (three lines on top of a.js) and the
// author force-pushes head2 onto it: a.js with the same change, b.js with a different one, c.js no longer changed.
func forcePushFixture(t *testing.T) (tree, mb2, head1, diff1, head2, diff2 string) {
	t.Helper()
	tree, mb := fixtureRepo(t, map[string]string{"a.js": numbered(20, nil), "b.js": numbered(20, nil), "c.js": numbered(20, nil)},
		map[string]string{"a.js": numbered(20, map[int]string{15: "line 15 changed"}), "b.js": numbered(20, map[int]string{5: "line 5 changed"}),
			"c.js": numbered(20, map[int]string{10: "line 10 changed"})})
	head1 = mustGit(t, tree, "rev-parse", "HEAD")
	diff1 = mustGit(t, tree, "diff", mb, head1) + "\n"
	mustGit(t, tree, "checkout", "-q", "-b", "newbase", mb)
	os.WriteFile(filepath.Join(tree, "a.js"), []byte("a\nb\nc\n"+numbered(20, nil)), 0o644)
	mustGit(t, tree, "commit", "-qam", "base moved")
	mb2 = mustGit(t, tree, "rev-parse", "HEAD")
	mustGit(t, tree, "update-ref", "refs/remotes/origin/main", mb2)
	os.WriteFile(filepath.Join(tree, "a.js"), []byte("a\nb\nc\n"+numbered(20, map[int]string{15: "line 15 changed"})), 0o644)
	os.WriteFile(filepath.Join(tree, "b.js"), []byte(numbered(20, map[int]string{5: "line 5 changed differently"})), 0o644)
	mustGit(t, tree, "commit", "-qam", "force-pushed")
	head2 = mustGit(t, tree, "rev-parse", "HEAD")
	diff2 = mustGit(t, tree, "diff", mb2, head2) + "\n"
	return
}

func confirmed(ref string, conf float64) Verdict {
	c := Check{"yes", ref}
	return Verdict{Reason: "real", Checks: &Checks{c, c, c, c}, Verdict: "confirmed", Confidence: conf}
}

// forcePushBase is the review of head1: one finding per file, and a saved verdict for each.
func forcePushBase(t *testing.T, head1, diff1 string) (*Review, map[string]*Finding) {
	t.Helper()
	mk := func(id, path string, line int, code, title string) *Finding {
		return &Finding{ID: id, Path: path, Line: line, Severity: "medium", Category: "bug", Title: title, Body: "b", Status: "verified",
			InDiff: true, Selected: true, Confidence: 0.9, Fingerprint: fingerprint(path, title), VerifierReason: "real",
			Checks: confirmed(path+":1", 0.9).Checks, Evidence: []Evidence{{Path: path, Line: line, Code: code}}}
	}
	fs := map[string]*Finding{
		"a": mk("f1", "a.js", 15, "line 15 changed", "Bug in a"),
		"b": mk("f2", "b.js", 5, "line 5 changed", "Bug in b"),
		"c": mk("f3", "c.js", 10, "line 10 changed", "Bug in c"),
	}
	prev := prevReview(t, "o-r-1-prev", head1, diff1, fs["a"], fs["b"], fs["c"])
	vs := map[string][]Verdict{}
	for _, f := range fs {
		vs[verdictKey(f)] = []Verdict{confirmed(f.Path+":1", 0.9)}
	}
	vb, _ := json.Marshal(vs)
	os.WriteFile(filepath.Join(prev.dir(), "verdicts.json"), vb, 0o644)
	return prev, fs
}

// claudeLog records what a stubbed Claude was asked: review prompts, verified titles, explainer runs.
type claudeLog struct {
	mu       sync.Mutex
	reviews  []string
	verified []string
	explains int
}

func (l *claudeLog) stub(t *testing.T, review func(prompt string) rawReview) {
	t.Helper()
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(ctx context.Context, cr ModelRun, out any) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		switch out := out.(type) {
		case *rawReview:
			l.reviews = append(l.reviews, cr.Prompt)
			*out = review(cr.Prompt)
		case *Explainer:
			l.explains++
			out.Story = "story"
		case *Verdict:
			field := func(k string) string {
				v := cr.Prompt[strings.LastIndex(cr.Prompt, k)+len(k):]
				return v[:strings.Index(v, "\n")]
			}
			l.verified = append(l.verified, field("title: "))
			*out = confirmed(strings.Replace(field("location: "), ":L", ":", 1), 0.85)
		}
		return nil
	}
}

func byPath(fs []*Finding) map[string][]*Finding {
	m := map[string][]*Finding{}
	for _, f := range fs {
		m[f.Path] = append(m[f.Path], f)
	}
	return m
}

// A force-push: only the file whose change differs is reviewed; the unchanged file's finding is carried with its line
// moved and its verdict kept; the file no longer in the PR drops its finding, which is recorded.
func TestRereviewForcePushCarriesUnchangedFiles(t *testing.T) {
	testHome(t)
	tree, mb2, head1, diff1, head2, diff2 := forcePushFixture(t)
	forcePushBase(t, head1, diff1)
	var l claudeLog
	l.stub(t, func(string) rawReview {
		return rawReview{Summary: "b changed", Risk: "medium", Findings: []rawFinding{
			{Path: "b.js", Line: 5, Severity: "medium", Category: "bug", Title: "New bug in b", Body: "b", Confidence: 0.8, Evidence: []Evidence{{Path: "b.js", Line: 5, Code: "line 5 changed differently"}}},
			// raised again in a carried file: the carried finding stands
			{Path: "a.js", Line: 18, Severity: "medium", Category: "bug", Title: "Bug in a", Body: "b", Confidence: 0.8, Evidence: []Evidence{{Path: "a.js", Line: 18, Code: "line 15 changed"}}},
		}}
	})
	r := &Review{ID: "o-r-1-new", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb2, DiffArgs: []string{mb2, "HEAD"}, DiffText: diff2}); err != nil {
		t.Fatal(err)
	}
	if len(l.reviews) != 1 || strings.Contains(l.reviews[0], "line 15 changed") || !strings.Contains(l.reviews[0], "line 5 changed differently") {
		t.Fatalf("only b.js must be reviewed (%d review runs)", len(l.reviews))
	}
	if len(l.verified) != 1 || l.verified[0] != "New bug in b" {
		t.Errorf("only the new finding is verified: %v", l.verified)
	}
	got := byPath(r.Findings)
	if len(got["a.js"]) != 1 || len(got["c.js"]) != 0 || len(got["b.js"]) != 1 {
		t.Fatalf("findings by file: %v", got)
	}
	a := got["a.js"][0]
	if a.Line != 18 || a.Evidence[0].Line != 18 || !a.InDiff || a.Status != "verified" || a.CarriedFrom != "o-r-1-prev" || !strings.Contains(a.VerifierReason, "Carried over from review o-r-1-prev") {
		t.Errorf("carried finding: %+v", a)
	}
	if r.BaseReview != "o-r-1-prev" || r.BaseHead != head1 || r.Continued == nil || r.Continued.Mode != "rewritten" || r.Continued.Changed != 1 || r.Continued.Carried != 1 ||
		len(r.Continued.Dropped) != 1 || r.Continued.Dropped[0].Path != "c.js" {
		t.Errorf("continued: base %s@%s %+v", r.BaseReview, r.BaseHead, r.Continued)
	}
	var saved map[string][]Verdict
	if readJSON(filepath.Join(r.dir(), "verdicts.json"), &saved) != nil || len(saved[verdictKey(a)]) != 1 || len(saved) != 2 {
		t.Errorf("verdicts.json must keep the carried verdict for the next push: %v", saved)
	}
	if r.Summary != "b changed" || len(r.Walkthrough) != 0 && r.Walkthrough[0].Path == "c.js" {
		t.Errorf("summary: %q", r.Summary)
	}
}

// A new engine (other prompts or another model): the changed file is reviewed, the carried finding is verified again
// instead of keeping its verdict, and the unchanged file is not reviewed.
func TestRereviewEngineChangeRechecksCarried(t *testing.T) {
	testHome(t)
	tree, mb2, head1, diff1, head2, diff2 := forcePushFixture(t)
	prev, _ := forcePushBase(t, head1, diff1)
	prev.Engine = "0123456789ab"
	prev.save()
	var l claudeLog
	l.stub(t, func(string) rawReview {
		return rawReview{Summary: "s", Findings: []rawFinding{{Path: "b.js", Line: 5, Severity: "medium", Category: "bug", Title: "New bug in b", Body: "b", Confidence: 0.8,
			Evidence: []Evidence{{Path: "b.js", Line: 5, Code: "line 5 changed differently"}}}}}
	})
	r := &Review{ID: "o-r-1-new", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb2, DiffArgs: []string{mb2, "HEAD"}, DiffText: diff2}); err != nil {
		t.Fatal(err)
	}
	if len(l.reviews) != 1 || strings.Contains(l.reviews[0], "line 15 changed") {
		t.Fatalf("the unchanged file must not be reviewed again (%d review runs)", len(l.reviews))
	}
	if strings.Join(sortedStrings(l.verified), ",") != "Bug in a,New bug in b" {
		t.Errorf("the carried finding must be verified again with the new engine: %v", l.verified)
	}
	a := byPath(r.Findings)["a.js"][0]
	if a.Line != 18 || a.Status != "verified" || !strings.Contains(a.VerifierReason, "Checked again in this review") || strings.Contains(a.VerifierReason, "Carried over") {
		t.Errorf("rechecked finding: %+v", a)
	}
	if c := r.Continued; c == nil || !c.NewEngine || c.Rechecked != 1 || r.Engine != engineVersion() {
		t.Errorf("continued: %+v", c)
	}
}

// Same patch under a new engine: nothing to review, so the reviewer doesn't run; the findings are verified again.
func TestStaleEngineRechecksWithoutReviewing(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{"lib/a.js": numbered(20, nil)}, map[string]string{"lib/a.js": numbered(20, map[int]string{15: "line 15 changed"})})
	head1 := mustGit(t, tree, "rev-parse", "HEAD")
	f := &Finding{ID: "f1", Path: "lib/a.js", Line: 15, Severity: "medium", Category: "bug", Title: "Old verdict", Body: "b", Status: "verified", InDiff: true,
		Confidence: 0.9, Fingerprint: fingerprint("lib/a.js", "Old verdict"), Evidence: []Evidence{{Path: "lib/a.js", Line: 15, Code: "line 15 changed"}}}
	prev := prevReview(t, "o-r-1-old", head1, mustGit(t, tree, "diff", mb, head1)+"\n", f)
	prev.Engine = "0123456789ab" // an older prism
	prev.save()
	mustGit(t, tree, "commit", "-q", "--allow-empty", "-m", "same patch, new head")
	head2 := mustGit(t, tree, "rev-parse", "HEAD")
	var l claudeLog
	l.stub(t, func(string) rawReview { t.Error("nothing changed: the reviewer must not run"); return rawReview{} })
	r := &Review{ID: "o-r-1-new", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: mustGit(t, tree, "diff", mb, head2) + "\n"}); err != nil {
		t.Fatal(err)
	}
	if len(l.verified) != 1 || r.Engine != engineVersion() || r.Continued == nil || !r.Continued.NewEngine || len(r.Findings) != 1 || r.Findings[0].Status != "verified" {
		t.Fatalf("verified %v, continued %+v, findings %d", l.verified, r.Continued, len(r.Findings))
	}
}

// Re-check findings only: the verifier runs over the base's findings, nothing else, and the review is linked to it.
func TestRecheckOnlyRunsVerifyOnly(t *testing.T) {
	testHome(t)
	tree, mb, head1, diff1, _, _ := forcePushFixture(t)
	mustGit(t, tree, "checkout", "-q", head1)
	prev, _ := forcePushBase(t, head1, diff1)
	prev.Explainer = &Explainer{Story: "s"} // its diagrams are reused, not drawn again
	var l claudeLog
	l.stub(t, func(string) rawReview { t.Error("re-check only must not run the reviewer"); return rawReview{} })
	r := &Review{ID: "o-r-1-recheck", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head1}, opts: RunOptions{RecheckOnly: true}, base: prev, depth: "standard"}
	mbOld := strings.TrimSpace(mustGit(t, tree, "merge-base", "main", head1))
	if mbOld == "" {
		mbOld = mb
	}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mbOld, DiffArgs: []string{mbOld, "HEAD"}, DiffText: diff1}); err != nil {
		t.Fatal(err)
	}
	if l.explains != 0 || len(l.verified) != 3 {
		t.Fatalf("explainer runs %d, verified %v", l.explains, l.verified)
	}
	for _, run := range r.Runs {
		if run.Pass != "verify" {
			t.Errorf("a %s run in a re-check", run.Pass)
		}
	}
	if _, ok := r.Timings["review"]; ok || r.Timings["verify"] == 0 && len(r.Timings) == 0 {
		t.Errorf("timings: %v", r.Timings)
	}
	if r.Continued == nil || r.Continued.Mode != "recheck" || r.Continued.Rechecked != 3 || r.Continued.Changed != 0 || r.BaseReview != prev.ID {
		t.Errorf("continued: %+v", r.Continued)
	}
	if r.Summary != prev.Summary || len(r.Findings) != 3 {
		t.Errorf("the base's overview and findings stand: %q, %d findings", r.Summary, len(r.Findings))
	}
	var said bool
	for _, e := range r.events {
		said = said || strings.Contains(e.Message, "Re-checking the findings of review o-r-1-prev")
	}
	if !said {
		t.Error("the feed must say it re-checks only")
	}
}

// fresh:true reviews from scratch at the same head: no base, the reviewer runs on the whole PR.
func TestFreshRunsFullReview(t *testing.T) {
	testHome(t)
	tree, mb, head1, diff1, _, _ := forcePushFixture(t)
	mustGit(t, tree, "checkout", "-q", head1)
	forcePushBase(t, head1, diff1)
	var l claudeLog
	l.stub(t, func(string) rawReview { return rawReview{Summary: "s"} })
	r := &Review{ID: "o-r-1-fresh", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head1}, opts: RunOptions{Fresh: true}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff1}); err != nil {
		t.Fatal(err)
	}
	if len(l.reviews) != 1 || !strings.Contains(l.reviews[0], "line 15 changed") || !strings.Contains(l.reviews[0], "line 10 changed") || r.BaseReview != "" || r.Continued != nil {
		t.Fatalf("fresh: %d review runs, base %q", len(l.reviews), r.BaseReview)
	}
}

// A posted finding carried over keeps its outcome, isn't preselected, and is never posted again; no second decision.
func TestCarriedPostedFindingIsNotPostedTwice(t *testing.T) {
	testHome(t)
	tree, mb2, head1, diff1, head2, diff2 := forcePushFixture(t)
	prev, fs := forcePushBase(t, head1, diff1)
	fs["a"].Outcome, fs["a"].Thread = "posted", &ThreadInfo{URL: "https://github.com/o/r/pull/1#discussion_r1"}
	prev.save()
	var l claudeLog
	l.stub(t, func(string) rawReview {
		return rawReview{Summary: "s", Findings: []rawFinding{{Path: "b.js", Line: 5, Severity: "medium", Category: "bug", Title: "New bug in b", Body: "b", Confidence: 0.8,
			Evidence: []Evidence{{Path: "b.js", Line: 5, Code: "line 5 changed differently"}}}}}
	})
	r := &Review{ID: "o-r-1-new", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
	putReview(t, r)
	posted := map[string]bool{fs["a"].Fingerprint: true} // its marker is on the PR
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb2, DiffArgs: []string{mb2, "HEAD"}, DiffText: diff2, PostedFPs: posted}); err != nil {
		t.Fatal(err)
	}
	got := byPath(r.Findings)
	a, b := got["a.js"][0], got["b.js"][0]
	if a.Outcome != "posted" || a.Thread == nil || a.Selected || !b.Selected {
		t.Fatalf("carried posted finding: outcome %q selected %v; new one selected %v", a.Outcome, a.Selected, b.Selected)
	}
	var comments []map[string]any
	old := postReview
	defer func() { postReview = old }()
	postReview = func(_ *GH, _ PRInfo, _, _, _ string, cs []map[string]any) (string, error) {
		comments = cs
		return "https://github.com/o/r/pull/1#review", nil
	}
	if _, err := submitReview(r, "COMMENT", "summary", map[string]string{a.ID: a.Comment, b.ID: b.Comment}, false); err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 || comments[0]["path"] != "b.js" {
		t.Fatalf("posted comments: %v", comments)
	}
	n := 0
	for _, d := range recentDecisions("o/r") {
		if d.Fingerprint == a.Fingerprint {
			n++
		}
	}
	if n != 0 || a.Outcome != "posted" {
		t.Errorf("the carried finding got %d new decisions (outcome %q)", n, a.Outcome)
	}
}

// A deep review stopped with two of three shards done: the resume runs only the unfinished shard, reuses the explainer,
// and ends with every shard's findings.
func TestResumeRunsOnlyUnfinishedShards(t *testing.T) {
	testHome(t)
	base, head := map[string]string{}, map[string]string{}
	for _, d := range []string{"x", "y", "z"} {
		for i := 1; i <= 15; i++ {
			p := fmt.Sprintf("%s/f%d.js", d, i)
			base[p], head[p] = "a\n", "a\nb\n"
		}
	}
	tree, mb := fixtureRepo(t, base, head)
	h := mustGit(t, tree, "rev-parse", "HEAD")
	diff := mustGit(t, tree, "diff", mb, h) + "\n"
	in := prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff}
	if n := len(shard(parseDiff(diff), presets["deep"].MaxShards)); n != 3 {
		t.Fatalf("fixture makes %d shards", n)
	}
	shardOf := func(prompt string) string {
		for _, d := range []string{"x", "y", "z"} {
			if strings.Contains(prompt, d+"/f1.js") {
				return d
			}
		}
		return "?"
	}
	finding := func(d string) rawReview {
		return rawReview{Summary: d, Findings: []rawFinding{{Path: d + "/f1.js", Line: 2, Severity: "medium", Category: "bug", Title: "Bug in " + d, Body: "b", Confidence: 0.8,
			Evidence: []Evidence{{Path: d + "/f1.js", Line: 2, Code: "b"}}}}}
	}

	// the first run: x and z finish, y is still running when the review is stopped
	ctx, stop := context.WithCancel(context.Background())
	var mu sync.Mutex
	finished := 0
	old := runModel
	defer func() { runModel = old }()
	runModel = func(c context.Context, cr ModelRun, out any) error {
		switch out := out.(type) {
		case *rawReview:
			d := shardOf(cr.Prompt)
			if d == "y" {
				<-c.Done()
				return c.Err()
			}
			*out = finding(d)
			mu.Lock()
			if finished++; finished == 2 {
				go stop()
			}
			mu.Unlock()
		case *Explainer:
			out.Story = "story"
		case *Verdict:
			t.Error("a stopped review must not verify")
		}
		return nil
	}
	r1 := &Review{ID: "o-r-1-r1", Status: "running", CreatedAt: "2026-01-01T00:00:00Z", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: h}, depth: "deep"}
	putReview(t, r1)
	if err := r1.review(ctx, in); err == nil {
		t.Fatal("the stopped review ended without an error")
	}
	r1.Status, r1.Stopped, r1.Error = "error", true, stoppedMsg
	r1.save()
	r1.persistArtifacts() // what the pipeline does when it ends: shards.json goes to the database
	if n := doneShardCount(r1); n != 2 || latestRun("o", "r", 1, "other") != r1 {
		t.Fatalf("%d shards checkpointed; latestRun must offer the stopped review", n)
	}

	// the resume
	var l claudeLog
	l.stub(t, func(p string) rawReview { return finding(shardOf(p)) })
	r2 := &Review{ID: "o-r-1-r2", Status: "running", CreatedAt: "2026-01-01T00:01:00Z", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: h}, depth: "deep", base: r1}
	putReview(t, r2)
	if err := r2.review(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if len(l.reviews) != 1 || shardOf(l.reviews[0]) != "y" || strings.Contains(l.reviews[0], "x/f2.js") || l.explains != 0 {
		t.Fatalf("resume ran %d review passes (want only y), %d explainers", len(l.reviews), l.explains)
	}
	got := byPath(r2.Findings)
	if len(got["x/f1.js"]) != 1 || len(got["y/f1.js"]) != 1 || len(got["z/f1.js"]) != 1 || len(l.verified) != 3 || r2.Explainer == nil {
		t.Fatalf("resumed findings %v, verified %v", got, l.verified)
	}
	if c := r2.Continued; c == nil || c.Mode != "resume" || c.Shards != 2 || r2.BaseReview != r1.ID {
		t.Errorf("continued: %+v", c)
	}
	if sc := loadShards(r2); len(sc.Shards) != 3 || sc.Shards[0].From != r1.ID || !sc.Shards[2].Done {
		t.Errorf("the resume's shards.json: %+v", sc)
	}
}

// After a restart, a review interrupted at work is resumed once (a resume that is cut off again waits for a person), one
// still waiting in the queue goes back to it every time, oldest first, and only the newest review of a PR.
func TestRestartRecoveryResumes(t *testing.T) {
	testHome(t)
	now := time.Now()
	putReview(t, &Review{ID: "o-r-1-int", Status: "running", CreatedAt: now.Format(time.RFC3339), StartedAt: now.Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: "h1"}})
	putReview(t, &Review{ID: "o-r-2-int", Status: "running", CreatedAt: now.Format(time.RFC3339), StartedAt: now.Format(time.RFC3339), AutoResume: true, PR: PRInfo{Owner: "o", Repo: "r", Number: 2, HeadSHA: "h1"}})
	putReview(t, &Review{ID: "o-r-4-wait", Status: "running", CreatedAt: now.Add(-time.Minute).Format(time.RFC3339), AutoResume: true, PR: PRInfo{Owner: "o", Repo: "r", Number: 4}})
	putReview(t, &Review{ID: "o-r-5-wait", Status: "running", CreatedAt: now.Add(time.Second).Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 5}})
	putReview(t, &Review{ID: "o-r-3-old", Status: "running", CreatedAt: now.Add(-time.Hour).Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 3, HeadSHA: "h1"}})
	putReview(t, &Review{ID: "o-r-3-new", Status: "done", CreatedAt: now.Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 3, HeadSHA: "h2"}})
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	var resumed []string
	old := resumeLaunch
	defer func() { resumeLaunch = old }()
	resumeLaunch = func(rv *Review, _ *Trigger) (*Review, error) {
		resumed = append(resumed, rv.ID)
		nr := &Review{ID: rv.ID + "-resume", Status: "running", CreatedAt: now.Add(time.Second).Format(time.RFC3339), PR: rv.PR}
		putReview(t, nr)
		return nr, nil
	}
	recoverReviews()
	if strings.Join(resumed, ",") != "o-r-4-wait,o-r-1-int,o-r-5-wait" {
		t.Fatalf("resumed %v", resumed)
	}
	if r := getReview("o-r-1-int"); r.Status != "error" || !strings.Contains(r.Error, "interrupted") {
		t.Errorf("interrupted review: %s %s", r.Status, r.Error)
	}
	if r := getReview("o-r-1-int-resume"); r == nil || !r.AutoResume {
		t.Error("the automatic resume must be marked, so it is tried once")
	}
	if r := getReview("o-r-4-wait-resume"); r == nil || !r.AutoResume {
		t.Error("a resume that was waiting again forgot that it is one")
	}
	if r := getReview("o-r-5-wait-resume"); r == nil || r.AutoResume {
		t.Error("a review that never ran used up its one automatic resume")
	}
}

// Resume through the API: a new review linked to the stopped one; a second resume is refused.
func TestResumeEndpoint(t *testing.T) {
	h := authServer(t)
	stop := &Review{ID: "acme-api-4-stopped", Status: "error", Stopped: true, Error: stoppedMsg, CreatedAt: time.Now().Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 4, HeadSHA: "h1", URL: "https://github.com/acme/api/pull/4"}, Preset: &PresetInfo{Name: "quick"}}
	putReview(t, stop)
	tok := map[string]string{"X-Token": "tok"}
	w := do(t, h, "POST", "/api/reviews/acme-api-4-stopped/resume", "", tok)
	var out struct{ ID, BaseReview string }
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out.ID == "" {
		t.Fatalf("resume: %d %s", w.Code, w.Body)
	}
	nr := getReview(out.ID)
	waitEnded(t, nr) // it can't reach GitHub here, and fails at the fetch
	if nr.base != stop || nr.depth != "quick" || stop.ResumedBy != out.ID {
		t.Errorf("resume: base %v depth %q resumed_by %q", nr.base, nr.depth, stop.ResumedBy)
	}
	if w := do(t, h, "POST", "/api/reviews/acme-api-4-stopped/resume", "", tok); w.Code != 409 || !strings.Contains(w.Body.String(), "already resumed") {
		t.Errorf("second resume: %d %s", w.Code, w.Body)
	}
}

func waitEnded(t *testing.T, rv *Review) {
	t.Helper()
	for i := 0; i < 200; i++ {
		rv.mu.Lock()
		done := rv.Status != "running"
		rv.mu.Unlock()
		if done {
			time.Sleep(50 * time.Millisecond) // its done hooks
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("review %s still running", rv.ID)
}

func stubHead(t *testing.T, sha string) {
	t.Helper()
	old := fetchPR
	t.Cleanup(func() { fetchPR = old })
	fetchPR = func(string, string, int) (*ghPR, error) {
		pr := &ghPR{State: "open"}
		pr.Head.SHA = sha
		return pr, nil
	}
}

// Run again at the head the last review saw answers 409 "no new commits" (nothing spent); fresh:true and recheck:true
// start a review.
func TestRunAgainSameHead(t *testing.T) {
	h := authServer(t)
	putReview(t, &Review{ID: "acme-api-5-a", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), Engine: engineVersion(),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 5, HeadSHA: "abc1234def"}, Preset: &PresetInfo{Name: "quick"}})
	stubHead(t, "abc1234def")
	tok := map[string]string{"X-Token": "tok"}
	w := do(t, h, "POST", "/api/reviews", `{"url":"acme/api#5"}`, tok)
	var out struct {
		Error        string `json:"error"`
		BaseReview   string `json:"base_review"`
		NoNewCommits bool   `json:"no_new_commits"`
		ID           string `json:"id"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 409 || out.BaseReview != "acme-api-5-a" || !out.NoNewCommits || !strings.Contains(out.Error, "no new commits since review acme-api-5-a") {
		t.Fatalf("same head: %d %s", w.Code, w.Body)
	}
	if n := len(reviewsOfPR("acme", "api", 5)); n != 1 {
		t.Fatalf("a review started anyway (%d)", n)
	}
	for _, body := range []string{`{"url":"acme/api#5","fresh":true}`, `{"url":"acme/api#5","recheck":true}`} {
		w := do(t, h, "POST", "/api/reviews", body, tok)
		out.ID = ""
		json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != 200 || out.ID == "" {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
		rv := getReview(out.ID)
		waitEnded(t, rv)
		if strings.Contains(body, "fresh") != rv.opts.Fresh || strings.Contains(body, "recheck") != rv.opts.RecheckOnly {
			t.Errorf("%s: options %+v", body, rv.opts)
		}
		if rv.opts.RecheckOnly && (rv.base == nil || rv.base.ID != "acme-api-5-a" || rv.depth != "quick") {
			t.Errorf("recheck base %v depth %q", rv.base, rv.depth)
		}
	}
	stubHead(t, "0000000new")
	if w := do(t, h, "POST", "/api/reviews", `{"url":"acme/api#5"}`, tok); w.Code != 200 {
		t.Fatalf("new commits: %d %s", w.Code, w.Body)
	} else {
		json.Unmarshal(w.Body.Bytes(), &out)
		waitEnded(t, getReview(out.ID))
	}
}

// Automatic triggers never review a head prism already reviewed; "@prism-bot review" there says so on the PR, once.
func TestSameHeadTriggers(t *testing.T) {
	h, secret, launched := hookEnv(t)
	putReview(t, &Review{ID: "acme-api-9-a", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 9, HeadSHA: "abc1234def"}})
	pr := func(action, sha string) string {
		return fmt.Sprintf(`{"action":%q,"repository":{"full_name":"acme/api"},"sender":{"login":"dev"},"pull_request":{"number":9,"state":"open","head":{"sha":%q}}}`, action, sha)
	}
	updateSettings(func(s *Settings) {
		for i := range s.Repos {
			s.Repos[i].AutoReview, s.Repos[i].OnDemand = true, true
		}
	})
	if code, body := ghEvent(t, h, secret, "pull_request", pr("reopened", "abc1234def")); code != 200 || !strings.Contains(body, "already reviewed at this commit") || len(*launched) != 0 {
		t.Fatalf("same head webhook: %d %s (%d launches)", code, body, len(*launched))
	}
	if code, body := ghEvent(t, h, secret, "pull_request", pr("synchronize", "fff0000new")); code != 202 || len(*launched) != 1 {
		t.Fatalf("new head webhook: %d %s", code, body)
	}
	store.Lock()
	delete(store.m, "rv1")
	store.Unlock()
	deleteReview("rv1")

	stubHead(t, "abc1234def")
	var replies []string
	old := postIssueComment
	defer func() { postIssueComment = old }()
	postIssueComment = func(_, _ string, _ int, body string) error { replies = append(replies, body); return nil }
	comment := `{"action":"created","repository":{"full_name":"acme/api"},"issue":{"number":9,"state":"open","pull_request":{"url":"x"}},"comment":{"id":501,"body":"@prism-bot review","user":{"login":"maintainer","type":"User"}}}`
	if code, body := ghEvent(t, h, secret, "issue_comment", comment); code != 200 || !strings.Contains(body, "already reviewed at this commit") || len(*launched) != 1 {
		t.Fatalf("@prism-bot review at the same head: %d %s", code, body)
	}
	ghEvent(t, h, secret, "issue_comment", comment) // the same comment delivered again
	if len(replies) != 1 || !strings.Contains(replies[0], "Already reviewed at this commit (`abc1234`)") || !strings.Contains(replies[0], "acme-api-9-a") {
		t.Fatalf("replies: %q", replies)
	}
}

// "@prism-bot review" over the budget is queued (it waits, paused, for the budget); one refused at the door says so
// on the PR, without amounts.
func TestReviewCommandRefusalReplied(t *testing.T) {
	h, secret, launched := hookEnv(t)
	updateSettings(func(s *Settings) {
		for i := range s.Repos {
			s.Repos[i].OnDemand = true
		}
		s.MonthlyBudget = 1
	})
	recordSpend(2, 0, 0)
	var replies []string
	old := postIssueComment
	defer func() { postIssueComment = old }()
	postIssueComment = func(_, _ string, _ int, body string) error { replies = append(replies, body); return nil }
	comment := `{"action":"created","repository":{"full_name":"acme/api"},"issue":{"number":9,"state":"open","pull_request":{"url":"x"}},"comment":{"id":601,"body":"@prism-bot review","user":{"login":"maintainer","type":"User"}}}`
	if code, body := ghEvent(t, h, secret, "issue_comment", comment); code != 202 || len(*launched) != 1 || len(replies) != 0 {
		t.Fatalf("over budget: %d %s %q", code, body, replies)
	}
	if got := notStartedReply(codeErr{429, "not started: this month's model spend ($2.00) has reached the $1.00 budget"}); !strings.Contains(got, "Not started") ||
		!strings.Contains(got, "budget") || strings.Contains(got, "$") {
		t.Fatalf("a refusal on the PR: %q", got)
	}
	if got := notStartedReply(fmt.Errorf("git: /Users/x/.prism/repos: boom")); strings.Contains(got, "/Users") {
		t.Fatalf("an internal error on the PR: %s", got)
	}
}

// A PR link typed in another case than the listed repository still finds its reviews, and runs under the listed
// spelling (git's credentials match the clone URL case-sensitively).
func TestRepoCaseFindsRuns(t *testing.T) {
	testHome(t)
	updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "Acme/Api"}} })
	putReview(t, &Review{ID: "Acme-Api-4-a", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "Acme", Repo: "Api", Number: 4, HeadSHA: "abc"}})
	if runs := doneRunsOf("acme", "api", 4, ""); len(runs) != 1 {
		t.Fatalf("doneRunsOf in another case: %d", len(runs))
	}
	if rv := latestRun("ACME", "API", 4, ""); rv == nil || rv.ID != "Acme-Api-4-a" {
		t.Fatalf("latestRun in another case: %v", rv)
	}
	if o, n, ok := listedRepoSpelling("ACME", "api"); !ok || o != "Acme" || n != "Api" {
		t.Fatalf("listed spelling: %s/%s %v", o, n, ok)
	}
	if _, _, ok := listedRepoSpelling("other", "x"); ok {
		t.Fatal("an unlisted repository has a listed spelling")
	}
}

func sortedStrings(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// The review chat's "Run again with guidance" after a force-push: only the changed file is reviewed, with the team's
// notes; the carried finding is verified again with them (no verdict reused under guidance).
func TestGuidanceRerunAfterForcePush(t *testing.T) {
	testHome(t)
	tree, mb2, head1, diff1, head2, diff2 := forcePushFixture(t)
	prev, _ := forcePushBase(t, head1, diff1)
	var l claudeLog
	l.stub(t, func(string) rawReview { return rawReview{Summary: "s"} })
	r := &Review{ID: "o-r-1-guided", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2},
		Guided: &Guidance{Text: "look at the error handling", By: "lead", From: prev.ID}, base: prev}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb2, DiffArgs: []string{mb2, "HEAD"}, DiffText: diff2}); err != nil {
		t.Fatal(err)
	}
	if len(l.reviews) != 1 || !strings.Contains(l.reviews[0], "look at the error handling") || strings.Contains(l.reviews[0], "line 15 changed") {
		t.Fatalf("guided review: %d runs", len(l.reviews))
	}
	if len(l.verified) != 1 || l.verified[0] != "Bug in a" {
		t.Errorf("the carried finding is verified again with the notes: %v", l.verified)
	}
	if c := r.Continued; c == nil || c.Mode != "guidance" || r.BaseReview != prev.ID || c.Rechecked != 1 {
		t.Errorf("continued: %+v", c)
	}
}

// A whitespace-only push that changes behaviour (a dedent out of a guard) is not "the same patch": only a patch
// whose content is byte-identical, moved to other lines, is.
func TestPatchIDKeepsWhitespace(t *testing.T) {
	diff := func(at int, body string) string {
		return fmt.Sprintf("diff --git a/p.py b/p.py\n--- a/p.py\n+++ b/p.py\n@@ -%d,2 +%d,5 @@\n def purge(req):\n+    if not req.user.is_staff:\n+        return deny()\n%s\n x = 1\n", at, at, body)
	}
	dir := t.TempDir()
	guarded, dedented := diff(1, "+        purge_all()"), diff(1, "+    purge_all()")
	a, b := patchID(dir, guarded), patchID(dir, dedented)
	if a == "" || a == b {
		t.Fatalf("dedent: %q %q", a, b)
	}
	if moved := patchID(dir, diff(40, "+        purge_all()")); moved != a {
		t.Fatalf("the same patch at other lines: %q %q", moved, a)
	}
}

// Two readers of a finished review's files (its chat and the explainer): the first to finish doesn't move the files
// into the database while the other still reads them; the last one does.
func TestReviewFilesBorrowed(t *testing.T) {
	testHome(t)
	r := &Review{ID: "o-r-2-borrow", Status: "done", CreatedAt: "2026-01-01T00:00:00Z", PR: PRInfo{Owner: "o", Repo: "r", Number: 2}}
	putReview(t, r)
	os.MkdirAll(r.dir(), privDir)
	os.WriteFile(filepath.Join(r.dir(), "pr.diff"), []byte("diff"), privFile)
	onDisk := func() bool { _, err := os.Stat(filepath.Join(r.dir(), "pr.diff")); return err == nil }
	r.borrow()
	r.borrow()
	r.giveBack()
	if !onDisk() {
		t.Fatal("moved away while the other reader still reads it")
	}
	r.giveBack()
	if onDisk() || string(r.artifact("pr.diff")) != "diff" {
		t.Fatalf("not stored when the last reader finished: on disk %v", onDisk())
	}
}

// Two Resume clicks at once start one run; a resume that failed to start leaves the review resumable.
func TestResumeClaimedOnce(t *testing.T) {
	authServer(t)
	bad := &Review{ID: "acme-api-5-stopped", Status: "error", Stopped: true, Error: stoppedMsg, CreatedAt: time.Now().Format(time.RFC3339),
		InputURL: "not a pull request", PR: PRInfo{Owner: "acme", Repo: "api", Number: 5}, Preset: &PresetInfo{Name: "quick"}}
	putReview(t, bad)
	if _, err := resumeReview(bad, false, nil); err == nil {
		t.Fatal("a resume of an unparseable URL started")
	}
	if bad.resuming || bad.ResumedBy != "" {
		t.Fatalf("a failed start kept the claim: resuming=%v by=%q", bad.resuming, bad.ResumedBy)
	}
	stop := &Review{ID: "acme-api-6-stopped", Status: "error", Stopped: true, Error: stoppedMsg, CreatedAt: time.Now().Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 6, HeadSHA: "h1", URL: "https://github.com/acme/api/pull/6", Title: "Add login"}, Preset: &PresetInfo{Name: "quick"}}
	putReview(t, stop)
	oldG := githubConnected
	t.Cleanup(func() { githubConnected = oldG })
	githubConnected = func() bool { time.Sleep(20 * time.Millisecond); return true } // widens the window between the clicks
	var wg sync.WaitGroup
	var mu sync.Mutex
	var started []*Review
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if nr, err := resumeReview(stop, false, nil); err == nil {
				mu.Lock()
				started = append(started, nr)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(started) != 1 || stop.ResumedBy != started[0].ID {
		t.Fatalf("%d resumes started (resumed_by %q)", len(started), stop.ResumedBy)
	}
	// the resume shows the pull request's title from the start, before it reads the pull request (Problems, lists)
	if w, _ := getWork("review:" + started[0].ID); !strings.Contains(w.Title, "Add login") {
		t.Fatalf("the resume's work title: %q", w.Title)
	}
	waitEnded(t, started[0])
}

// The verdict of a finding in an unchanged file cited code in a file that changed (its guard, its caller): the finding
// is carried and verified again, not dropped (nobody reviews its own file again, and it was not listed as dropped).
func TestRereviewStaleCitedRefRechecks(t *testing.T) {
	testHome(t)
	tree, mb2, head1, diff1, head2, diff2 := forcePushFixture(t)
	prev, fs := forcePushBase(t, head1, diff1)
	cited := Check{"yes", "b.js:5"}
	fs["a"].Checks = &Checks{cited, cited, cited, cited}
	prev.save()
	vs := map[string][]Verdict{}
	for _, f := range fs {
		vs[verdictKey(f)] = []Verdict{{Reason: "real", Checks: f.Checks, Verdict: "confirmed", Confidence: 0.9}}
	}
	vb, _ := json.Marshal(vs)
	os.WriteFile(filepath.Join(prev.dir(), "verdicts.json"), vb, 0o644)
	var l claudeLog
	l.stub(t, func(string) rawReview { return rawReview{Summary: "b changed", Risk: "low"} })
	r := &Review{ID: "o-r-1-new", Status: "running", PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb2, DiffArgs: []string{mb2, "HEAD"}, DiffText: diff2}); err != nil {
		t.Fatal(err)
	}
	got := byPath(r.Findings)
	if len(got["a.js"]) != 1 {
		t.Fatalf("the finding whose cited code changed vanished: %v", got)
	}
	a := got["a.js"][0]
	if a.CarriedFrom != "o-r-1-prev" || a.Line != 18 || a.Status != "verified" || strings.Contains(a.VerifierReason, "Carried over") {
		t.Errorf("carried finding: %+v", a)
	}
	if !strings.Contains(strings.Join(l.verified, "|"), "Bug in a") {
		t.Errorf("it must be verified again: %v", l.verified)
	}
}

// An earlier refutation is stale when its code may have changed since its head, judged in the right numbering: a
// file-by-file re-review compares by file (its diff is from the merge base, not from that head), an ancestor
// continuation compares lines only for a refutation from its base, and another engine's refutation never holds.
// The reviewer's previous-runs text then says to check it again.
func TestRefutedStaleNumbering(t *testing.T) {
	added := "diff --git a/api/h.go b/api/h.go\n--- a/api/h.go\n+++ b/api/h.go\n@@ -95,2 +95,152 @@\n x\n" + strings.Repeat("+y\n", 150) + " x\n"
	focus := parseDiff(added)
	p := prevFinding{Review: "A", Status: "refuted", Head: "h1", Path: "api/h.go", Line: 120, Engine: "e1"}
	carry := &contPlan{mode: modeCarry, base: &Review{ID: "A"}, baseHead: "h1", removed: map[string]bool{}}
	if !refutedStale(p, "h2", "e1", carry, focus) {
		t.Error("modeCarry: a refutation inside a block re-reviewed in its file was kept")
	}
	if refutedStale(p, "h2", "e1", carry, parseDiff(strings.ReplaceAll(added, "api/h.go", "api/other.go"))) {
		t.Error("modeCarry: a refutation in a file nobody touched went stale")
	}
	if !refutedStale(p, "h2", "e1", &contPlan{mode: modeCarry, removed: map[string]bool{"api/h.go": true}}, parseDiff(strings.ReplaceAll(added, "api/h.go", "api/other.go"))) {
		t.Error("modeCarry: a refutation in a removed file was kept")
	}
	anc := &contPlan{mode: modeAncestor, base: &Review{ID: "B"}, baseHead: "h1b"}
	if !refutedStale(p, "h2", "e1", anc, parseDiff(strings.ReplaceAll(added, "api/h.go", "api/other.go"))) {
		t.Error("modeAncestor: a refutation older than the base was kept on a diff from another head")
	}
	anc.base.ID = "A"
	if refutedStale(p, "h2", "e1", anc, parseDiff(strings.ReplaceAll(added, "api/h.go", "api/other.go"))) {
		t.Error("modeAncestor: the base's own untouched refutation went stale")
	}
	if !refutedStale(p, "h1", "e2", anc, nil) {
		t.Error("another engine's refutation was kept")
	}
	if refutedStale(p, "h1", "e1", nil, nil) {
		t.Error("a refutation at the same head by the same engine went stale")
	}
	prevText := "- [refuted] api/h.go:120 Nil deref (fp aaaaaaaaaaaa, review A)\n- [refuted] b.go:3 Other (fp bbbbbbbbbbbb, review A)\n"
	got := markRefutedStale(prevText, "aaaaaaaaaaaa")
	if !strings.Contains(got, "- [refuted earlier, code changed since: check again] api/h.go:120") || !strings.Contains(got, "- [refuted] b.go:3") {
		t.Fatalf("previous text: %q", got)
	}
}

// A finding a description edit refuted is carried into the next review, but the risk that review judges read the new
// text: only a risk taken from the base is still from before the edit.
func TestRereviewRiskAfterDescriptionEdit(t *testing.T) {
	base := &Review{Risk: "medium", RiskBeforeEdit: true, Findings: []*Finding{{ID: "f1", Status: "refuted"}}}
	cp := &contPlan{mode: modeCarry, snap: base}
	for _, c := range []struct {
		risk string
		ran  bool
		want bool
	}{{"high", true, false}, {"medium", true, false}, {"low", true, true}, {"", false, true}} {
		r := &Review{}
		r.overviewLocked(rawReview{Risk: c.risk}, c.ran, cp, nil, nil)
		if r.RiskBeforeEdit != c.want {
			t.Errorf("risk %q (ran %v): before the edit %v, want %v", c.risk, c.ran, r.RiskBeforeEdit, c.want)
		}
	}
}
