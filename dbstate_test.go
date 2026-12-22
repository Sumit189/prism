package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// storedFile is a review's file as the database holds it (nil when it doesn't).
func storedFile(id, name string) []byte {
	var b []byte
	dbScan(`SELECT body FROM review_files WHERE review_id = $1 AND name = $2`, []any{id, name}, &b)
	return b
}

// eventually polls cond for up to ten seconds.
func eventually(cond func() bool) bool {
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// A deep review loses its disk mid-run (the scratch folder is wiped while a shard still runs) and prism restarts: what
// the finished shards produced was already in the database, so the resume runs only the unfinished shard, and eval's
// folder is rebuilt from the database alone.
func TestCheckpointsSurviveLostScratchFolder(t *testing.T) {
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
	in := prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff, Commits: "abc first"}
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
	now := time.Now()
	r1 := &Review{ID: "o-r-1-lost", Status: "running", CreatedAt: now.Format(time.RFC3339), StartedAt: now.Format(time.RFC3339),
		PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: h}, depth: "deep"}
	putReview(t, r1)

	// x and z finish; y waits until their output is in the database, then the disk is lost and the run stops
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var during struct {
		sync.Mutex
		shards bool
		diff   bool
	}
	old := runModel
	defer func() { runModel = old }()
	runModel = func(c context.Context, cr ModelRun, out any) error {
		switch out := out.(type) {
		case *rawReview:
			d := shardOf(cr.Prompt)
			if d != "y" {
				*out = finding(d)
				return nil
			}
			ok := eventually(func() bool {
				var sc shardCheckpoint
				json.Unmarshal(storedFile(r1.ID, "shards.json"), &sc)
				n := 0
				for _, s := range sc.Shards {
					if s.Done && s.Raw != nil {
						n++
					}
				}
				return n == 2
			})
			during.Lock()
			during.shards, during.diff = ok, string(storedFile(r1.ID, "pr.diff")) == diff
			during.Unlock()
			os.RemoveAll(r1.dir())
			stop()
			return c.Err()
		case *Explainer:
			out.Story = "story"
		case *Verdict:
			t.Error("a stopped review must not verify")
		}
		return nil
	}
	if err := r1.review(ctx, in); err == nil {
		t.Fatal("the stopped review ended without an error")
	}
	if !during.shards || !during.diff {
		t.Fatalf("checkpoints in the database while the review ran: shards.json %v, pr.diff %v", during.shards, during.diff)
	}
	if _, err := os.Stat(filepath.Join(r1.dir(), "shards.json")); err == nil {
		t.Fatal("the scratch folder was not wiped")
	}

	// the restart: nothing in memory, the review still "running" in the database
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	var resumed *Review
	oldLaunch := resumeLaunch
	defer func() { resumeLaunch = oldLaunch }()
	resumeLaunch = func(rv *Review, _ *Trigger) (*Review, error) {
		resumed = rv
		nr := &Review{ID: rv.ID + "-resume", Status: "running", CreatedAt: now.Add(time.Second).Format(time.RFC3339), PR: rv.PR, depth: "deep", base: rv}
		putReview(t, nr)
		return nr, nil
	}
	recoverReviews()
	if resumed == nil || resumed == r1 || resumed.ID != r1.ID || resumed.Status != "error" {
		t.Fatalf("the interrupted review was not resumed from the database: %+v", resumed)
	}
	if n := doneShardCount(resumed); n != 2 {
		t.Fatalf("the resume finds %d finished shards", n)
	}

	var l claudeLog
	l.stub(t, func(p string) rawReview { return finding(shardOf(p)) })
	r2 := getReview(r1.ID + "-resume")
	if err := r2.review(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if len(l.reviews) != 1 || shardOf(l.reviews[0]) != "y" {
		t.Fatalf("the resume ran %d review passes (want only y)", len(l.reviews))
	}
	got := byPath(r2.Findings)
	if len(got["x/f1.js"]) != 1 || len(got["y/f1.js"]) != 1 || len(got["z/f1.js"]) != 1 {
		t.Fatalf("resumed findings %v", got)
	}

	// eval's folder of the interrupted review, from the database alone
	dir, err := reviewFolder(r1.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"pr.diff", "commits.txt", "shards.json", "review.json"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Errorf("eval's folder has no %s", n)
		}
	}
}

// While the verifiers run, each verdict reaches the database (coalesced) before the review ends, after the review pass's
// raw-review.json and replay.json.
func TestVerdictsCheckpointedDuringVerify(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{"a.js": "a\n", "b.js": "a\n"}, map[string]string{"a.js": "a\nb\n", "b.js": "a\nb\n"})
	h := mustGit(t, tree, "rev-parse", "HEAD")
	diff := mustGit(t, tree, "diff", mb, h) + "\n"
	r := &Review{ID: "o-r-2-verify", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 2, HeadSHA: h}, depth: "standard"}
	putReview(t, r)
	var mu sync.Mutex
	calls, sawFirst, sawRaw := 0, false, false
	old := runModel
	defer func() { runModel = old }()
	runModel = func(c context.Context, cr ModelRun, out any) error {
		switch out := out.(type) {
		case *rawReview:
			var fs []rawFinding
			for _, p := range []string{"a.js", "b.js"} {
				fs = append(fs, rawFinding{Path: p, Line: 2, Severity: "medium", Category: "bug", Title: "Bug in " + p, Body: "b", Confidence: 0.8,
					Evidence: []Evidence{{Path: p, Line: 2, Code: "b"}}})
			}
			*out = rawReview{Summary: "s", Findings: fs}
		case *Explainer:
			out.Story = "story"
		case *Verdict:
			loc := cr.Prompt[strings.LastIndex(cr.Prompt, "location: ")+len("location: "):]
			loc = strings.Replace(loc[:strings.Index(loc, "\n")], ":L", ":", 1)
			mu.Lock()
			calls++
			second := calls == 2
			mu.Unlock()
			if second {
				ok := eventually(func() bool {
					var v map[string][]Verdict
					json.Unmarshal(storedFile(r.ID, "verdicts.json"), &v)
					return len(v) == 1
				})
				mu.Lock()
				sawFirst = ok
				sawRaw = storedFile(r.ID, "raw-review.json") != nil && storedFile(r.ID, "replay.json") != nil
				mu.Unlock()
			}
			*out = confirmed(loc, 0.85)
		}
		return nil
	}
	if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || !sawFirst || !sawRaw {
		t.Fatalf("%d verifiers; the first verdict in the database during the run: %v; raw-review.json and replay.json: %v", calls, sawFirst, sawRaw)
	}
	var v map[string][]Verdict
	if json.Unmarshal(storedFile(r.ID, "verdicts.json"), &v); len(v) != 2 {
		t.Fatalf("verdicts stored when the review returned: %d", len(v))
	}
}

// The files an admin writes by hand (price overrides, the local seed) are kept in the database and come back on a new disk.
func TestAdminFilesKeptInDatabase(t *testing.T) {
	testHome(t)
	prices := filepath.Join(dataDir(), "prices.json")
	seed := filepath.Join(dataDir(), "system", "system.md")
	os.MkdirAll(filepath.Dir(seed), privDir)
	os.WriteFile(prices, []byte(`{"house-model": {"in": 1, "out": 2}}`), privFile)
	os.WriteFile(seed, []byte("seed text"), privFile)
	if p, ok := priceOf("house-model"); !ok || p.Out != 2 {
		t.Fatalf("override not read: %+v %v", p, ok)
	}
	if string(readAdminFile("system/system.md")) != "seed text" {
		t.Fatal("seed not read")
	}
	if !strings.Contains(configText("file:prices.json"), "house-model") || !strings.Contains(configText("file:system/system.md"), "seed text") {
		t.Fatal("not stored in the database")
	}
	os.RemoveAll(dataDir()) // a lost disk
	restoreAdminFiles()
	if b, _ := os.ReadFile(prices); !strings.Contains(string(b), "house-model") {
		t.Fatalf("prices.json not restored: %q", b)
	}
	if b, _ := os.ReadFile(seed); string(b) != "seed text" {
		t.Fatalf("system.md not restored: %q", b)
	}
}

// A review paused at the usage limit keeps what its finished shards produced in the database: with its scratch folder
// gone (a new disk, or the sweep), the resume the recovery runner starts at the reset runs only the unfinished shard.
func TestPausedReviewResumesFromDatabase(t *testing.T) {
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
	in := prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff, Commits: "abc first"}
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
	start := time.Now().Truncate(time.Minute)
	clock := stubPollClock(t, start)
	reset := start.Add(time.Hour)
	r1 := &Review{ID: "o-r-3-paused", Status: "running", CreatedAt: start.Format(time.RFC3339), StartedAt: start.Format(time.RFC3339),
		PR: PRInfo{Owner: "o", Repo: "r", Number: 3, HeadSHA: h}, depth: "deep", Trigger: &Trigger{Source: "github"}}
	putReview(t, r1)
	reviewQueued(r1)

	// x and z finish; y hits the usage limit once their output is in the database
	old := runModel
	defer func() { runModel = old }()
	runModel = func(c context.Context, cr ModelRun, out any) error {
		switch out := out.(type) {
		case *rawReview:
			d := shardOf(cr.Prompt)
			if d != "y" {
				*out = finding(d)
				return nil
			}
			eventually(func() bool { return doneShardCount(r1) == 2 })
			return &ModelError{Class: "usage_limit", Msg: "5-hour limit", Provider: activeProvider(), Until: reset}
		case *Explainer:
			out.Story = "story"
		case *Verdict:
			t.Error("a paused review must not verify")
		}
		return nil
	}
	err := r1.review(context.Background(), in)
	if err == nil {
		t.Fatal("the review didn't stop at the usage limit")
	}
	r1.mu.Lock()
	r1.Status, r1.Error = "error", err.Error()
	r1.mu.Unlock()
	reviewEnded(r1, err, false)
	r1.save()
	r1.persistArtifacts()
	if rc := r1.Recovery; rc == nil || rc.State != "paused" || rc.Reason != "model_limit" || rc.Done != "2 of 3 parts of the review pass kept; the resume runs only the 1 left" {
		t.Fatalf("not paused, or what is left not said: %+v", r1.Recovery)
	}
	os.RemoveAll(r1.dir()) // the scratch folder is gone before the reset
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()

	var resumed *Review
	oldLaunch := resumeLaunch
	defer func() { resumeLaunch = oldLaunch }()
	resumeLaunch = func(rv *Review, _ *Trigger) (*Review, error) {
		resumed = rv
		nr := &Review{ID: rv.ID + "-resume", Status: "running", CreatedAt: clock.now.Format(time.RFC3339), PR: rv.PR, depth: "deep", base: rv}
		putReview(t, nr)
		rv.mu.Lock()
		rv.ResumedBy = nr.ID
		rv.mu.Unlock()
		return nr, nil
	}
	clock.set(reset.Add(time.Second))
	recoveryTick(reset.Add(time.Second))
	if resumed == nil || resumed.ID != r1.ID {
		t.Fatal("the paused review was not resumed at the reset")
	}
	if n := doneShardCount(resumed); n != 2 {
		t.Fatalf("the resume finds %d finished shards without the scratch folder", n)
	}
	var l claudeLog
	l.stub(t, func(p string) rawReview { return finding(shardOf(p)) })
	r2 := getReview(r1.ID + "-resume")
	if err := r2.review(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if len(l.reviews) != 1 || shardOf(l.reviews[0]) != "y" {
		t.Fatalf("the resume ran %d review passes (want only y)", len(l.reviews))
	}
	got := byPath(r2.Findings)
	if len(got["x/f1.js"]) != 1 || len(got["y/f1.js"]) != 1 || len(got["z/f1.js"]) != 1 {
		t.Fatalf("resumed findings %v", got)
	}
}

// A resume reuses its base's explainer and saves it on itself at once, so a resume of that resume (cut off before its
// render, by a crash or a limit) finds the explainer too and doesn't run it again.
func TestResumeKeepsTheExplainerWhenCutOff(t *testing.T) {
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
	in := prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff, Commits: "abc first"}
	explains := 0
	old := runModel
	defer func() { runModel = old }()
	runModel = func(c context.Context, cr ModelRun, out any) error {
		switch out := out.(type) {
		case *rawReview:
			if strings.Contains(cr.Prompt, "y/f1.js") { // the y shard never finishes
				return &ModelError{Class: "usage_limit", Msg: "5-hour limit", Provider: activeProvider(), Until: time.Now().Add(time.Hour)}
			}
			*out = rawReview{Summary: "s"}
		case *Explainer:
			explains++
			out.Story = "story"
		}
		return nil
	}
	r1 := &Review{ID: "o-r-5-cut", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 5, HeadSHA: h}, depth: "deep"}
	putReview(t, r1)
	if err := r1.review(context.Background(), in); err == nil {
		t.Fatal("the review didn't stop")
	}
	r1.mu.Lock()
	r1.Status = "error"
	r1.mu.Unlock()
	r1.save()
	if explains != 1 || r1.Explainer == nil {
		t.Fatalf("the first run's explainer: %d runs", explains)
	}
	r2 := &Review{ID: r1.ID + "-resume", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: r1.PR, depth: "deep", base: r1}
	putReview(t, r2)
	if err := r2.review(context.Background(), in); err == nil {
		t.Fatal("the resume didn't stop")
	}
	if explains != 1 {
		t.Fatalf("the resume ran the explainer again: %d runs", explains)
	}
	var story string
	dbScan(`SELECT coalesce(doc->'explainer'->>'story', '') FROM reviews WHERE id = $1`, []any{r2.ID}, &story)
	if story != "story" {
		t.Fatal("the resume, cut off before its render, didn't save the explainer it reuses")
	}
}

// A finding whose own verifier hit the usage limit, after every other verifier finished, is unverified for the
// limit (not "Verifier failed"): the review pauses, and the limited verdict isn't kept, so the resume verifies it.
func TestVerifierLimitPausesLastFinding(t *testing.T) {
	testHome(t)
	tree, mb := fixtureRepo(t, map[string]string{"a.js": "a\n", "b.js": "a\n"}, map[string]string{"a.js": "a\nb\n", "b.js": "a\nb\n"})
	h := mustGit(t, tree, "rev-parse", "HEAD")
	diff := mustGit(t, tree, "diff", mb, h) + "\n"
	r := &Review{ID: "o-r-3-vlimit", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 3, HeadSHA: h}, depth: "standard"}
	putReview(t, r)
	old := runModel
	defer func() { runModel = old }()
	runModel = func(c context.Context, cr ModelRun, out any) error {
		switch out := out.(type) {
		case *rawReview:
			var fs []rawFinding
			for _, p := range []string{"a.js", "b.js"} {
				fs = append(fs, rawFinding{Path: p, Line: 2, Severity: "high", Category: "security", Title: "Bug in " + p, Body: "b", Confidence: 0.8,
					Evidence: []Evidence{{Path: p, Line: 2, Code: "b"}}})
			}
			*out = rawReview{Summary: "s", Findings: fs}
		case *Explainer:
			out.Story = "story"
		case *Verdict:
			if strings.Contains(cr.Prompt, "location: b.js") {
				return &ModelError{Class: "usage_limit", Msg: "5-hour limit", Provider: activeProvider(), Until: time.Now().Add(time.Hour)}
			}
			*out = confirmed("a.js:2", 0.85)
		}
		return nil
	}
	err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff})
	var me *ModelError
	if !errors.As(err, &me) || me.Class != "usage_limit" {
		t.Fatalf("the review didn't pause: %v", err)
	}
	for _, f := range r.Findings {
		if f.Path == "b.js" && (f.Status != "uncertain" || f.VerifierReason != usageLimitNote) {
			t.Fatalf("b.js: %s %q", f.Status, f.VerifierReason)
		}
	}
	var v map[string][]Verdict
	if json.Unmarshal(storedFile(r.ID, "verdicts.json"), &v); len(v) != 1 {
		t.Fatalf("verdicts kept: %d (the limited one must be verified again)", len(v))
	}
}

// No count caps the verifiers: every finding past the gates goes to one, and money is what stops them. Once the
// month's budget is used up the rest are left unverified for the budget (not skipped "over a cap"), the review
// pauses for the budget, and its resume verifies them.
func TestVerifiersStopAtTheBudgetNotACount(t *testing.T) {
	testHome(t)
	const n = 30 // more than any preset used to verify
	head := "a\n"
	for i := range n { // five lines apart, so no two findings fold together as duplicates
		head += fmt.Sprintf("b%d\n-\n-\n-\n-\n", i)
	}
	tree, mb := fixtureRepo(t, map[string]string{"a.js": "a\n"}, map[string]string{"a.js": head})
	h := mustGit(t, tree, "rev-parse", "HEAD")
	diff := mustGit(t, tree, "diff", mb, h) + "\n"
	r := &Review{ID: "o-r-4-vbudget", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 4, HeadSHA: h}, depth: "quick"}
	putReview(t, r)
	updateSettings(func(s *Settings) { s.MonthlyBudget = 1 })
	t.Cleanup(func() { updateSettings(func(s *Settings) { s.MonthlyBudget = 0 }) })
	old := runModel
	defer func() { runModel = old }()
	var verifiers atomic.Int32
	runModel = func(c context.Context, cr ModelRun, out any) error {
		switch out := out.(type) {
		case *rawReview:
			var fs []rawFinding
			for i := range n {
				code := fmt.Sprintf("b%d", i)
				fs = append(fs, rawFinding{Path: "a.js", Line: 5*i + 2, Severity: "medium", Category: "bug", Title: "Bug " + code, Body: "b", Confidence: 0.8,
					Evidence: []Evidence{{Path: "a.js", Line: 5*i + 2, Code: code}}})
			}
			*out = rawReview{Summary: "s", Findings: fs}
		case *Explainer:
			out.Story = "story"
		case *Verdict:
			if verifiers.Add(1) == 1 {
				recordSpend(5, 10, 10) // this verdict uses up the month's budget
			}
			*out = confirmed("a.js:2", 0.85)
		}
		return nil
	}
	err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff})
	var pe pauseErr
	if !errors.As(err, &pe) || pe.reason != "budget" {
		t.Fatalf("the review should pause for the budget: %v", err)
	}
	var stopped int
	for _, f := range r.Findings {
		if f.Status == "skipped" {
			t.Fatalf("%s skipped: %s", f.Title, f.VerifierReason)
		}
		if f.VerifierReason == budgetNote {
			stopped++
			if !unverifiedForLimit(f) {
				t.Fatal("a finding stopped by the budget must be verified by the resume")
			}
		}
	}
	if got := int(verifiers.Load()); got != 1 || stopped != n-1 {
		t.Fatalf("verifiers run %d, stopped by the budget %d (want 1 and %d)", got, stopped, n-1)
	}
}

// A second-opinion verifier's usage limit pauses that provider, not the reviewer's; a verifier whose credentials are
// rejected fails the review for an admin ("auth"), never called a usage limit; findings a stop cut off are left for
// the resume, not saved as "Verifier failed".
func TestVerifierStopNamesItsProviderAndClass(t *testing.T) {
	testHome(t)
	files := map[string]string{}
	head := map[string]string{}
	for _, p := range []string{"a.js", "b.js", "c.js", "d.js"} {
		files[p], head[p] = "a\n", "a\nb\n"
	}
	tree, mb := fixtureRepo(t, files, head)
	h := mustGit(t, tree, "rev-parse", "HEAD")
	diff := mustGit(t, tree, "diff", mb, h) + "\n"
	updateSettings(func(s *Settings) { s.Provider.VerifyProvider, s.Provider.VerifyModel = provOpenAI, "gpt-x" })
	t.Cleanup(func() {
		updateSettings(func(s *Settings) { s.Provider.VerifyProvider, s.Provider.VerifyModel = "", "" })
	})
	if activeProvider() == provOpenAI {
		t.Skip("the reviewer already runs on OpenAI")
	}
	old := runModel
	defer func() { runModel = old }()
	for i, class := range []string{"usage_limit", "auth"} {
		r := &Review{ID: fmt.Sprintf("o-r-5-vstop%d", i), Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 5, HeadSHA: h}, depth: "standard"}
		putReview(t, r)
		runModel = func(c context.Context, cr ModelRun, out any) error {
			switch out := out.(type) {
			case *rawReview:
				var fs []rawFinding
				for _, p := range []string{"a.js", "b.js", "c.js", "d.js"} {
					fs = append(fs, rawFinding{Path: p, Line: 2, Severity: "high", Category: "security", Title: "Bug in " + p, Body: "b", Confidence: 0.8,
						Evidence: []Evidence{{Path: p, Line: 2, Code: "b"}}})
				}
				*out = rawReview{Summary: "s", Findings: fs}
			case *Explainer:
				out.Story = "story"
			case *Verdict:
				if cr.Provider != provOpenAI {
					t.Errorf("a verifier ran on %q", cr.Provider)
				}
				if strings.Contains(cr.Prompt, "location: a.js") {
					return &ModelError{Class: class, Msg: "no", Provider: provOpenAI}
				}
				<-c.Done() // the others are cut off by the stop
				return c.Err()
			}
			return nil
		}
		err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb, DiffArgs: []string{mb, "HEAD"}, DiffText: diff})
		var me *ModelError
		if !errors.As(err, &me) || me.Class != class || me.Provider != provOpenAI {
			t.Fatalf("%s: the review returned %v (provider %v)", class, err, me)
		}
		if f := classifyErr(err); class == "usage_limit" && f.Scope != "model:"+provOpenAI {
			t.Fatalf("the pause's scope: %q", f.Scope)
		}
		want := map[string]string{"usage_limit": usageLimitNote, "auth": authNote}[class]
		for _, f := range r.Findings {
			if f.VerifierReason != want || !unverifiedForLimit(f) {
				t.Fatalf("%s: %s: %s %q", class, f.Path, f.Status, f.VerifierReason)
			}
		}
		var v map[string][]Verdict
		if json.Unmarshal(storedFile(r.ID, "verdicts.json"), &v); len(v) != 0 {
			t.Fatalf("%s: verdicts kept for findings the stop cut off: %v", class, v)
		}
	}
}
