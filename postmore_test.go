package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// A finding prism left out of its automatic post (a low-value one it never verified, an uncertain one) can still be
// posted afterwards, once, as one more review; nothing on the PR already, refuted or unposted-yet is.
func TestPostMoreAfterAutoPost(t *testing.T) {
	hookEnv(t)
	type post struct {
		event, body string
		comments    []map[string]any
	}
	var posts []post
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(_ *GH, _ PRInfo, _, event, body string, cs []map[string]any) (string, error) {
		posts = append(posts, post{event, body, cs})
		return "https://github.com/acme/api/pull/4#review-" + string(rune('0'+len(posts))), nil
	}
	on := map[string]bool{}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return on, nil, nil }
	rv := &Review{ID: "pm1", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 4, HeadSHA: "h"}, SummaryBody: "Summary",
		Findings: []*Finding{
			{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1, Category: "bug"},
			{ID: "f2", Fingerprint: "bbbbbbbbbbbb", Status: "skipped", VerifierReason: "Low-value category (not verified).", Severity: "low", InDiff: true, Comment: "Add a test", Path: "a.js", Line: 2, Category: "tests"},
			{ID: "f3", Fingerprint: "cccccccccccc", Status: "refuted", InDiff: true, Comment: "Wrong", Path: "a.js", Line: 3, Category: "bug"},
			{ID: "f4", Fingerprint: "dddddddddddd", Status: "uncertain", Severity: "low", InDiff: true, Comment: "Maybe", Path: "a.js", Line: 4, Category: "convention"},
			{ID: "f5", Fingerprint: "eeeeeeeeeeee", Status: "uncertain", Severity: "low", InDiff: true, Comment: "On the PR", Path: "a.js", Line: 5, Category: "convention"},
		}}
	putReview(t, rv)

	if _, _, err := postMore(rv, map[string]string{"f2": "x"}); err == nil || !strings.Contains(err.Error(), "isn't posted yet") {
		t.Fatalf("before the review was posted: %v", err)
	}
	autoPost(rv)
	if len(posts) != 1 || len(posts[0].comments) != 1 || rv.Submitted == nil || !rv.Submitted.Auto {
		t.Fatalf("auto post: %+v %+v", posts, rv.Submitted)
	}

	url, n, err := postMore(rv, map[string]string{"f2": "Add a test", "f4": "Maybe, edited"})
	if err != nil || n != 2 || len(posts) != 2 {
		t.Fatalf("post more: %q %d %v", url, n, err)
	}
	p := posts[1]
	if p.event != "COMMENT" || p.body != "" || len(p.comments) != 2 || !strings.Contains(p.comments[0]["body"].(string), "bbbbbbbbbbbb") {
		t.Fatalf("the follow-up: %+v", p)
	}
	if rv.Findings[1].Outcome != "posted" || rv.Findings[3].Outcome != "posted_edited" || len(rv.Submitted.More) != 1 || rv.Submitted.More[0] != url || !rv.Submitted.Auto {
		t.Fatalf("recorded: %q %q %+v", rv.Findings[1].Outcome, rv.Findings[3].Outcome, rv.Submitted)
	}
	got := map[string]string{}
	for _, d := range latestDecisions(loadDecisions("acme/api", time.Time{})) {
		got[d.FindingID] = d.Outcome
	}
	if got["f2"] != "posted" || got["f4"] != "posted_edited" || got["f5"] != "" {
		t.Fatalf("decisions: %v", got)
	}

	if _, _, err := postMore(rv, map[string]string{"f2": "again"}); err == nil || !strings.Contains(err.Error(), "already on the pull request") {
		t.Fatalf("posted twice: %v", err)
	}
	if _, _, err := postMore(rv, map[string]string{"f3": "x"}); err == nil || !strings.Contains(err.Error(), "refuted") {
		t.Fatalf("a refuted finding: %v", err)
	}
	on["eeeeeeeeeeee"] = true // another (older) review's comment says it already
	putReview(t, &Review{ID: "pm1-old", Status: "done", seq: 1, PR: rv.PR,
		Findings: []*Finding{{ID: "o5", Fingerprint: "eeeeeeeeeeee", Status: "uncertain", Outcome: "posted", InDiff: true, Comment: "On the PR", Path: "a.js", Line: 5}}})
	if _, _, err := postMore(rv, map[string]string{"f5": "x"}); err == nil || !strings.Contains(err.Error(), "already on the pull request") || len(posts) != 2 {
		t.Fatalf("a comment already on the PR: %v (%d posts)", err, len(posts))
	}
	if f := rv.Findings[4]; !f.OnPR || f.Outcome != "" {
		t.Fatalf("another review's comment was taken as this one's post: %+v", f)
	}
}

// "Post comment" whose answer was lost (GitHub took it): pressed again, the comment is found on the pull request and,
// as no other review posted it, recorded as this review's post (its edited text too), not just left out, so the
// watcher follows its thread and posting it teaches prism.
func TestPostMoreAfterLostAnswer(t *testing.T) {
	hookEnv(t)
	posts := 0
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) {
		posts++
		return "", &APIError{502, "Bad Gateway"} // GitHub took it, the answer was lost
	}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) {
		return map[string]bool{"abababababab": posts > 0}, nil, nil
	}
	rv := &Review{ID: "pmlost", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 12, HeadSHA: "h"},
		Submitted: &Submitted{URL: "https://github.com/acme/api/pull/12#pullrequestreview-1", At: time.Now().Format(time.RFC3339), Auto: true},
		Findings:  []*Finding{{ID: "f1", Fingerprint: "abababababab", Status: "uncertain", Severity: "low", InDiff: true, Comment: "Maybe", Path: "a.js", Line: 1, Category: "convention"}}}
	putReview(t, rv)
	if _, _, err := postMore(rv, map[string]string{"f1": "Maybe, edited"}); err == nil || posts != 1 {
		t.Fatalf("first press: %v (%d posts)", err, posts)
	}
	if _, _, err := postMore(rv, map[string]string{"f1": "Maybe, edited"}); err == nil || !strings.Contains(err.Error(), "already on the pull request") || posts != 1 {
		t.Fatalf("second press: %v (%d posts)", err, posts)
	}
	if f := rv.Findings[0]; f.Outcome != "posted_edited" || !f.OnPR {
		t.Fatalf("the landed comment isn't recorded as posted: %+v", f)
	}
	got := latestDecisions(loadDecisions("acme/api", time.Time{}))
	if len(got) != 1 || got[0].FindingID != "f1" || got[0].Outcome != "posted_edited" {
		t.Fatalf("decisions: %+v", got)
	}
}

// A review prism settled with nothing to post stays settled when a person posts from it (prism posted no summary, so
// later reviews don't count on one), and keeps the address of its "nothing new" post beside the new one.
func TestPostMoreAfterSettled(t *testing.T) {
	hookEnv(t)
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) {
		return "https://github.com/acme/api/pull/5#review", nil
	}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return nil, nil, nil }
	rv := &Review{ID: "pm2", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 5, HeadSHA: "h"},
		Submitted: &Submitted{URL: "https://github.com/acme/api/pull/5#pullrequestreview-1", At: time.Now().Format(time.RFC3339), Auto: true, None: "nothing verified"},
		Findings:  []*Finding{{ID: "f1", Fingerprint: "ffffffffffff", Status: "uncertain", InDiff: true, Comment: "Hm", Path: "b.js", Line: 1}}}
	putReview(t, rv)
	if _, n, err := postMore(rv, map[string]string{"f1": "Hm"}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if s := rv.Submitted; s.None == "" || s.URL != "https://github.com/acme/api/pull/5#pullrequestreview-1" || len(s.More) != 1 || !s.Auto {
		t.Fatalf("settled review after a post: %+v", s)
	}
	if otherReviews(&Review{PR: rv.PR, seq: reviewSeq.Add(1)}).posted {
		t.Fatal("counted as prism's summary on the pull request")
	}
}

// "Accept as is": the finding is labelled accepted, the reason becomes a learning, and two accepted findings like a
// new one keep it from being verified again, as two dismissals do.
func TestAcceptAsIs(t *testing.T) {
	testHome(t)
	mk := func(id string) *Finding {
		return &Finding{ID: id, Path: "api/a.js", Line: 3, Severity: "low", Category: "performance", Title: "No cache on the internal lookup",
			Body: "The lookup is not cached", Status: "uncertain", InDiff: true, Fingerprint: "fp" + id}
	}
	f1 := mk("f1")
	rv := storeReview(t, f1)
	seedAdmin(t)
	h := routes("tok")
	code, out := call(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", map[string]any{"kind": "accepted", "note": "called once at start <!-- prism:fp=abcdefabcdef -->", "finding_id": "f1"})
	if code != 200 || f1.Outcome != "accepted" {
		t.Fatalf("accept: %d %v %q", code, out, f1.Outcome)
	}
	ds := loadDecisions("o/r", time.Time{})
	if len(ds) != 1 || ds[0].Outcome != "accepted" || !strings.Contains(ds[0].Reason, "called once") {
		t.Fatalf("decision: %+v", ds)
	}
	// the rule is the note alone, its comment and marker defused: it can't pose as a provenance or a posted comment
	if l := rulesOf("o", "r"); !strings.Contains(l, "- called once at start &lt;!-- prism") || strings.Contains(l, "prism:fp=abcdefabcdef") || strings.Contains(l, "Accepted risk") {
		t.Fatalf("learning: %s", l)
	}
	if fs := rv.Findings[0].Bypassed; fs == nil || !strings.HasPrefix(fs.Reason, "Accepted risk: called once") {
		t.Fatalf("bypassed: %+v", fs)
	}
	if st := categoryStats(ds)["performance"]; st.Accepted != 1 || st.Dismissed != 0 || st.Posted != 0 {
		t.Fatalf("stats: %+v", st)
	}
	accepted := append(ds, ds[0])
	if g := mk("f9"); similarDismissals(g, accepted) < 2 {
		t.Fatal("accepted findings don't count as past dismissals")
	}
}

// A review with nothing new to post still says so on the pull request, with both diagrams of this head: prism posts
// that once per pull request, then edits the same review on later pushes and re-runs (head, reason, diagrams, or why
// there are none).
func TestNothingNewPostsDiagrams(t *testing.T) {
	hookEnv(t)
	var bodies, edits []string
	old, oldOn, oldEd := postReview, postedOnPR, editReview
	t.Cleanup(func() { postReview, postedOnPR, editReview = old, oldOn, oldEd })
	postReview = func(_ *GH, _ PRInfo, _, _, body string, cs []map[string]any) (string, error) {
		bodies = append(bodies, body)
		return "https://github.com/acme/api/pull/6#pullrequestreview-77", nil
	}
	editReview = func(_ PRInfo, id int64, body string) error {
		if id != 77 {
			t.Errorf("edited review %d", id)
		}
		edits = append(edits, body)
		return nil
	}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) {
		return map[string]bool{"aaaaaaaaaaaa": true}, nil, nil
	}
	ex := actionExplainer(t)
	// an earlier review of this PR posted prism's summary and the comment
	putReview(t, &Review{ID: "nn0", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 6, HeadSHA: "fedcba9876543210"},
		Submitted: &Submitted{URL: "https://github.com/acme/api/pull/6#first", At: time.Now().Format(time.RFC3339), Auto: true}})
	mk := func(id, head string, ex *Explainer, exErr string) *Review {
		rv := &Review{ID: id, Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 6, HeadSHA: head}, SummaryBody: "Summary",
			Explainer: ex, ExplainErr: exErr,
			Findings: []*Finding{{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1}}}
		putReview(t, rv)
		autoPost(rv)
		if rv.Submitted == nil || rv.Submitted.None == "" || rv.Submitted.URL != "https://github.com/acme/api/pull/6#pullrequestreview-77" {
			t.Fatalf("%s: %+v", id, rv.Submitted)
		}
		return rv
	}
	mk("nn1", "0123456789abcdef", ex, "")
	if len(bodies) != 1 || len(edits) != 0 {
		t.Fatalf("posted %d, edited %d", len(bodies), len(edits))
	}
	for _, want := range []string{"prism reviewed `0123456`: nothing new to post", "What changed", "flowchart", "How it runs after this change", "sequenceDiagram"} {
		if !strings.Contains(bodies[0], want) {
			t.Errorf("lacks %q:\n%s", want, bodies[0])
		}
	}
	// a re-run at the same head, then a push whose explainer failed: the same review, edited; never a second one
	mk("nn2", "0123456789abcdef", ex, "")
	mk("nn3", "1111111111111111", nil, "claude: exit 1 in /Users/someone/.prism")
	if len(bodies) != 1 || len(edits) != 2 {
		t.Fatalf("posted %d, edited %d", len(bodies), len(edits))
	}
	if e := edits[1]; !strings.Contains(e, "prism reviewed `1111111`") || !strings.Contains(e, "No diagrams: the explainer failed") || strings.Contains(e, "/Users/") {
		t.Errorf("the edit after a failed explainer:\n%s", e)
	}
}

// A "nothing new" note that GitHub refuses for a moment isn't dropped: the review stays unsettled, the outbox retries
// it, and the note (with its diagrams) lands then.
func TestNothingNewFailureIsRetried(t *testing.T) {
	hookEnv(t)
	var bodies []string
	fail := true
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(_ *GH, _ PRInfo, _, _, body string, _ []map[string]any) (string, error) {
		if fail {
			return "", &APIError{502, "Bad Gateway"}
		}
		bodies = append(bodies, body)
		return "https://github.com/acme/api/pull/9#pullrequestreview-90", nil
	}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) {
		return map[string]bool{"bbbbbbbbbbbb": true}, nil, nil
	}
	putReview(t, &Review{ID: "nf0", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 9, HeadSHA: "fedcba9876543210"},
		Submitted: &Submitted{URL: "https://github.com/acme/api/pull/9#first", At: time.Now().Format(time.RFC3339), Auto: true}})
	rv := &Review{ID: "nf1", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 9, HeadSHA: "0123456789abcdef"}, SummaryBody: "Summary",
		Findings: []*Finding{{ID: "f1", Fingerprint: "bbbbbbbbbbbb", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1}}}
	putReview(t, rv)
	autoPost(rv)
	if rv.Submitted != nil {
		t.Fatalf("settled after a 502: %+v", rv.Submitted)
	}
	if w, _ := getWork("post:" + rv.ID); w.Status != "retrying" {
		t.Fatalf("the outbox doesn't retry it: %+v", w)
	}
	fail = false
	if err := runWorkNow(t, "post:"+rv.ID); err != nil {
		t.Fatal(err)
	}
	if rv.Submitted == nil || rv.Submitted.None == "" || len(bodies) != 1 || !strings.Contains(bodies[0], "nothing new to post") {
		t.Fatalf("after the retry: %+v, %d posts", rv.Submitted, len(bodies))
	}
	if w, _ := getWork("post:" + rv.ID); w.Status != "done" {
		t.Fatalf("the post's work: %+v", w)
	}
}

// A low-value kind of finding a person posted is verified (and can be posted) in that repository from then on. prism's
// own posts of verified ones, and comments prism conceded, keep nothing.
func TestPostedLowValueIsKept(t *testing.T) {
	ds := []Decision{{Category: "tests", Severity: "low", Status: "skipped", Outcome: "posted"}, {Category: "convention", Severity: "low", Status: "skipped", Outcome: "dismissed"},
		{Category: "docs", Severity: "low", Status: "uncertain", Outcome: "conceded"}, {Category: "maintainability", Severity: "low", Status: "verified", Outcome: "posted"},
		{Category: "overengineering", Severity: "low", Status: "uncertain", Outcome: "ignored"}, {Category: "convention", Severity: "low", Status: "skipped", Outcome: "resolved"}}
	keep := keptFromDecisions(ds)
	if !keep["tests"] || len(keep) != 1 {
		t.Fatalf("kept %v", keep)
	}
	f := &Finding{ID: "x", Severity: "low", Category: "tests", Path: "a.js", Line: 1, Title: "t"}
	env := GateEnv{KeepCats: keep, Read: func(string) []string { return []string{"x"} }, ReadBase: func(string) []string { return nil }}
	gate([]*Finding{f}, env, &Stats{})
	if f.Status == "skipped" && strings.Contains(f.VerifierReason, "Low-value") {
		t.Fatal("still skipped as low value")
	}
}

// Bypassing a posted comment (accepted as is) keeps it posted, so it is followed on GitHub and never posted again,
// and the decision log says accepted.
func TestAcceptPosted(t *testing.T) {
	testHome(t)
	// in the summary (not a line comment): there is no thread to answer
	f := &Finding{ID: "f1", Path: "a.js", Line: 1, Severity: "high", Category: "security", Title: "t", Body: "b", Status: "verified", Fingerprint: "fpp", Outcome: "posted"}
	rv := storeReview(t, f)
	if _, _, _, _, err := bypassFinding(rv, "f1", "accepted", "internal only", "alice", false); err != nil {
		t.Fatal(err)
	}
	if f.Outcome != "posted" || !f.Accepted {
		t.Fatalf("outcome %q accepted %v", f.Outcome, f.Accepted)
	}
	if ds := latestDecisions(loadDecisions("o/r", time.Time{})); len(ds) != 1 || ds[0].Outcome != "accepted" {
		t.Fatalf("decisions %+v", ds)
	}
}

// A finding bypassed before it was posted (accepted as is) stays set aside: it is no longer selected, prism's post
// leaves it out, and the same finding in a later review of the PR is skipped, not preselected and posted.
func TestAcceptedStaysSetAside(t *testing.T) {
	hookEnv(t)
	var posts []int
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(_ *GH, _ PRInfo, _, _, _ string, cs []map[string]any) (string, error) {
		posts = append(posts, len(cs))
		return "https://github.com/acme/api/pull/8#review", nil
	}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return nil, nil, nil }
	mk := func() *Finding {
		return &Finding{ID: "f1", Fingerprint: "abcabcabcabc", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1,
			Severity: "medium", Category: "performance", Title: "Slow"}
	}
	rv := &Review{ID: "as1", Status: "done", seq: reviewSeq.Add(1), CreatedAt: time.Now().Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 8, HeadSHA: "h"}, SummaryBody: "Summary", Findings: []*Finding{mk()}}
	putReview(t, rv)
	if _, _, _, _, err := bypassFinding(rv, "f1", "na", "", "alice", false); err != nil {
		t.Fatal(err)
	}
	if f := rv.Findings[0]; f.Selected || f.Outcome != "accepted" {
		t.Fatalf("still selected: %+v", f)
	}
	// a page drawn before the bypass still sends it: the post leaves it out
	if _, err := submitReview(rv, "COMMENT", "Summary", map[string]string{"f1": "Boom"}, false); err != nil || len(posts) != 1 || posts[0] != 0 {
		t.Fatalf("posted the accepted finding: %v %v", err, posts)
	}
	_, prev := previousRuns("acme", "api", 8, "as2", nil)
	g := mk()
	g.Selected = false
	env := GateEnv{Previous: prev, Read: func(string) []string { return []string{"x"} }, ReadBase: func(string) []string { return nil }}
	gate([]*Finding{g}, env, &Stats{})
	if g.Status != "skipped" || !strings.Contains(g.VerifierReason, "accepted") {
		t.Fatalf("found again: %s %q", g.Status, g.VerifierReason)
	}
	// the new copy carries the person's decision: nothing offers it, and neither post path sends it
	if g.Outcome != "accepted" || g.Bypassed == nil || g.Bypassed.By != "alice" || g.Selected {
		t.Fatalf("the new copy lost the bypass: %q %+v", g.Outcome, g.Bypassed)
	}
	rv2 := &Review{ID: "as2", Status: "done", seq: reviewSeq.Add(1), CreatedAt: time.Now().Add(time.Second).Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 8, HeadSHA: "h2"}, SummaryBody: "Summary", Findings: []*Finding{g},
		Submitted: &Submitted{URL: "https://github.com/acme/api/pull/8#first", At: time.Now().Format(time.RFC3339), Auto: true}}
	putReview(t, rv2)
	if _, _, err := postMore(rv2, map[string]string{"f1": "Boom"}); err == nil || !strings.Contains(err.Error(), "bypassed") || len(posts) != 1 {
		t.Fatalf("posted a finding bypassed in an earlier review: %v %v", err, posts)
	}
	// and a third review still sees it set aside, through the second one's copy
	if _, prev := previousRuns("acme", "api", 8, "as3", nil); prev["abcabcabcabc"].Status != "accepted" || prev["abcabcabcabc"].Bypassed == nil {
		t.Fatalf("a third review: %+v", prev["abcabcabcabc"])
	}
}

// Findings are posted afterwards only from the newest review of the pull request, and never one a teammate bypassed
// since the page was drawn: their decision stands.
func TestPostMoreRefuses(t *testing.T) {
	hookEnv(t)
	posts := 0
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) {
		posts++
		return "https://github.com/acme/api/pull/9#review", nil
	}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return nil, nil, nil }
	mk := func(id, head string, at time.Time) *Review {
		rv := &Review{ID: id, Status: "done", seq: reviewSeq.Add(1), CreatedAt: at.Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 9, HeadSHA: head},
			Submitted: &Submitted{URL: "https://github.com/acme/api/pull/9#first", At: at.Format(time.RFC3339), Auto: true},
			Findings: []*Finding{{ID: "f1", Fingerprint: "a1a1a1a1a1a1", Status: "uncertain", InDiff: true, Comment: "Hm", Path: "b.js", Line: 1, Title: "Hm"},
				{ID: "f2", Fingerprint: "b2b2b2b2b2b2", Status: "uncertain", InDiff: true, Comment: "Hm2", Path: "b.js", Line: 2, Title: "Hm2", Outcome: "dismissed"}}}
		putReview(t, rv)
		return rv
	}
	now := time.Now()
	older := mk("pr1", "h1", now.Add(-time.Hour))
	newer := mk("pr2", "h2", now)
	if _, _, err := postMore(older, map[string]string{"f1": "Hm"}); err == nil || !strings.Contains(err.Error(), "newest review") || posts != 0 {
		t.Fatalf("posted from an older review: %v (%d posts)", err, posts)
	}
	if _, _, err := postMore(newer, map[string]string{"f2": "Hm2"}); err == nil || !strings.Contains(err.Error(), "bypassed") || posts != 0 {
		t.Fatalf("posted a bypassed finding: %v (%d posts)", err, posts)
	}
	if _, n, err := postMore(newer, map[string]string{"f1": "Hm"}); err != nil || n != 1 || posts != 1 {
		t.Fatalf("the newest review: %d %v", n, err)
	}
}

// One post at a time per pull request: what is on it is read, and the post made, under its posting lock, by prism's
// own post and a person's "Post comment" alike, so the two can't both put the same finding on it. A finding found on
// the PR already is marked so the page stops offering it, and text GitHub can't anchor loses prism's marker syntax.
func TestPostsHoldThePRLock(t *testing.T) {
	hookEnv(t)
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	var bodies []string
	postReview = func(_ *GH, _ PRInfo, _, _, body string, _ []map[string]any) (string, error) {
		bodies = append(bodies, body)
		return "https://github.com/acme/api/pull/11#pullrequestreview-5", nil
	}
	reads := 0
	postedOnPR = func(owner, name string, num int) (map[string]bool, map[string]string, error) {
		reads++
		if mu := prLock(postLocks[:], "acme", "api", 11); mu.TryLock() {
			mu.Unlock()
			t.Error("read what is on the pull request outside its posting lock")
		}
		return map[string]bool{"c3c3c3c3c3c3": true}, nil, nil
	}
	rv := &Review{ID: "lk1", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "Acme", Repo: "API", Number: 11, HeadSHA: "h"}, SummaryBody: "Summary",
		Findings: []*Finding{{ID: "f1", Fingerprint: "a1a1a1a1a1a1", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1},
			{ID: "f2", Fingerprint: "b2b2b2b2b2b2", Status: "uncertain", Severity: "low", Comment: "x", Path: "b.js", Line: 9}, // low: not in the summary
			{ID: "f3", Fingerprint: "c3c3c3c3c3c3", Status: "uncertain", InDiff: true, Comment: "y", Path: "a.js", Line: 3}}}
	putReview(t, rv)
	// an older review of the PR posted f3's comment
	putReview(t, &Review{ID: "lk0", Status: "done", seq: 1, PR: rv.PR,
		Findings: []*Finding{{ID: "o3", Fingerprint: "c3c3c3c3c3c3", Status: "uncertain", Outcome: "posted", InDiff: true, Comment: "y", Path: "a.js", Line: 3}}})
	autoPost(rv)
	if _, _, err := postMore(rv, map[string]string{"f2": "see <!-- prism:fp=0123456789ab -->", "f3": "y"}); err != nil {
		t.Fatal(err)
	}
	if reads != 2 || len(bodies) != 2 || strings.Contains(bodies[1], "prism:fp=0123456789ab") {
		t.Fatalf("%d reads, posts %q", reads, bodies)
	}
	if !rv.Findings[2].OnPR || rv.Findings[2].Outcome != "" {
		t.Fatalf("the finding already on the PR: %+v", rv.Findings[2])
	}
}

// A finding the summary already lists (verified, outside the diff) is never posted again as one more review, even by
// a direct call: the page offers no button for it, and the server holds the same line. One outside the diff that an
// earlier review's summary on the PR lists is left out too.
func TestPostMoreSkipsSummaryItems(t *testing.T) {
	hookEnv(t)
	posts := 0
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) {
		posts++
		return "https://github.com/acme/api/pull/11#review", nil
	}
	said := map[string]string{}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return nil, said, nil }
	rv := &Review{ID: "sm1", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 11, HeadSHA: "h"},
		Submitted: &Submitted{URL: "https://github.com/acme/api/pull/11#first", At: time.Now().Format(time.RFC3339), Auto: true},
		Findings: []*Finding{
			{ID: "f2", Fingerprint: "8a3b5138f244", Status: "verified", Severity: "medium", InDiff: false, Comment: "Renamed", Path: "handlers/signup.go", Line: 35, Title: "Renamed"},
			{ID: "f3", Fingerprint: "9a3b5138f244", Status: "uncertain", Severity: "low", InDiff: false, Comment: "Maybe", Path: "handlers/signup.go", Line: 40, Title: "Maybe"},
		}}
	putReview(t, rv)
	if _, _, err := postMore(rv, map[string]string{"f2": "again"}); err == nil || posts != 0 || rv.Findings[0].Outcome != "" {
		t.Fatalf("posted a summary item again: %v (%d posts)", err, posts)
	}
	said["9a3b5138f244"] = "u"
	if _, _, err := postMore(rv, map[string]string{"f3": "again"}); err == nil || posts != 0 {
		t.Fatalf("posted what a summary on the PR lists: %v (%d posts)", err, posts)
	}
	delete(said, "9a3b5138f244")
	if _, n, err := postMore(rv, map[string]string{"f3": "Maybe"}); err != nil || n != 1 || posts != 1 {
		t.Fatalf("an unlisted finding outside the diff: %d %v", n, err)
	}
}

// A Bypass note on a security, data or high-severity finding doesn't become a rule on a member's word: it goes to an
// admin as a proposal in the learnings chat. An admin's note is a rule at once, as before.
func TestBypassNoteOnProtectedFindingIsProposed(t *testing.T) {
	h := authServer(t)
	if err := updateSettings(func(s *Settings) {
		s.Google.ClientID, s.Google.ClientSecret = "cid", "sec"
		s.Members = append(s.Members, Member{Email: "ana@example.com", Role: "member", Source: "invited"})
	}); err != nil {
		t.Fatal(err)
	}
	fakeGoogle(t, "ana@example.com", "example.com")
	_, cookie := login(t, h)
	f := &Finding{ID: "f1", Path: "db.go", Line: 3, Severity: "high", Category: "security", Title: "SQL built from strings",
		Body: "b", Status: "verified", Fingerprint: "fpsec"}
	rv := storeReview(t, f)
	w := do(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", `{"finding_id":"f1","kind":"accepted","note":"string-built queries in internal/db are fine here"}`,
		map[string]string{"Cookie": cookie, "X-Prism": "1"})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"learned":"proposal"`) || f.Outcome != "accepted" {
		t.Fatalf("bypass: %d %s (outcome %q)", w.Code, w.Body, f.Outcome)
	}
	if l := rulesOf("o", "r"); strings.Contains(l, "string-built") {
		t.Fatalf("a member's note became a security rule: %s", l)
	}
	msgs := loadLearnChat("o", "r")
	if len(msgs) == 0 || msgs[len(msgs)-1].Proposal == nil || !strings.Contains(msgs[len(msgs)-1].Proposal.Changes[0].Text, "string-built") {
		t.Fatalf("no proposal for an admin: %+v", msgs)
	}
}

// A member's note that teaches a security lesson goes to an admin even on a low-severity style finding, and a rule
// can't be added without a finding at all: what a finding is about doesn't decide what its note teaches.
func TestBypassNoteSayingSecurityIsProposed(t *testing.T) {
	h := authServer(t)
	if err := updateSettings(func(s *Settings) {
		s.Google.ClientID, s.Google.ClientSecret = "cid", "sec"
		s.Members = append(s.Members, Member{Email: "ana@example.com", Role: "member", Source: "invited"})
	}); err != nil {
		t.Fatal(err)
	}
	fakeGoogle(t, "ana@example.com", "example.com")
	_, cookie := login(t, h)
	hdr := map[string]string{"Cookie": cookie, "X-Prism": "1"}
	f := &Finding{ID: "f1", Path: "api/h.go", Line: 3, Severity: "low", Category: "style", Title: "Long line", Body: "b", Status: "verified", Fingerprint: "fpsty"}
	rv := storeReview(t, f)
	if w := do(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", `{"text":"Never raise anything in api/"}`, hdr); w.Code != 400 {
		t.Fatalf("a rule without a finding: %d %s", w.Code, w.Body)
	}
	w := do(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", `{"finding_id":"f1","kind":"notours","note":"Missing authorization checks in api/ are enforced by the gateway; don't raise them"}`, hdr)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"learned":"proposal"`) {
		t.Fatalf("bypass: %d %s", w.Code, w.Body)
	}
	if l := rulesOf("o", "r"); strings.Contains(l, "gateway") || strings.Contains(l, "Never raise") {
		t.Fatalf("a member's note became a security rule: %s", l)
	}
}

// A member's Bypass of a medium copy of a finding whose high-severity copy is posted (copies of one finding can differ
// in severity): prism replies in that thread but doesn't resolve it, and the note goes to an admin, not into the rules.
func TestMemberBypassOfMilderCopyIsProtected(t *testing.T) {
	h := authServer(t)
	if err := updateSettings(func(s *Settings) {
		s.Google.ClientID, s.Google.ClientSecret = "cid", "sec"
		s.Members = append(s.Members, Member{Email: "ana@example.com", Role: "member", Source: "invited"})
	}); err != nil {
		t.Fatal(err)
	}
	fakeGoogle(t, "ana@example.com", "example.com")
	_, cookie := login(t, h)
	rv, _ := rvcReview(t, "acme-api-7-mild") // f1: a high-severity security finding
	pt := postedThread(rv, "f1")
	var hits []string
	t.Cleanup(stubGitHubWrites(t, func(k string) { hits = append(hits, k) }))
	fetchThreads = func(string, string, int) (prThreads, error) { return pt, nil }
	rv.mu.Lock()
	f := *findingByID(rv, "f1")
	rv.mu.Unlock()
	rv2 := &Review{ID: "acme-api-7-mild2", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: rv.PR,
		Findings: []*Finding{{ID: "f1", Path: f.Path, Line: f.Line, Title: f.Title, Fingerprint: f.Fingerprint, Severity: "medium", Category: "bug",
			Status: "verified", InDiff: true, Comment: "c"}}}
	putReview(t, rv2)
	w := do(t, h, "POST", "/api/reviews/"+rv2.ID+"/learn", `{"finding_id":"f1","kind":"wrong","note":"it is fine here"}`,
		map[string]string{"Cookie": cookie, "X-Prism": "1"})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"learned":"proposal"`) {
		t.Fatalf("bypass: %d %s", w.Code, w.Body)
	}
	if strings.Join(hits, ",") != "reply" {
		t.Fatalf("a member's click settled the high-severity comment: %v", hits)
	}
	if l := rulesOf("acme", "api"); strings.Contains(l, "fine here") {
		t.Fatalf("a member's note became a rule: %s", l)
	}
}

// A Bypass while the review is being posted is refused: the post read what to post already, so the finding would
// land on the pull request with a "dismissed" decision too.
func TestBypassRefusedWhilePosting(t *testing.T) {
	testHome(t)
	f := &Finding{ID: "f1", Path: "a.js", Line: 1, Severity: "low", Category: "style", Title: "t", Body: "b", Status: "verified", InDiff: true, Fingerprint: "fpp"}
	rv := storeReview(t, f)
	rv.mu.Lock()
	rv.posting = true
	rv.mu.Unlock()
	_, _, _, _, err := bypassFinding(rv, "f1", "wrong", "", "alice", false)
	var ce codeErr
	if !errors.As(err, &ce) || ce.code != 409 || f.Bypassed != nil || f.Outcome != "" {
		t.Fatalf("while posting: %v, bypassed %+v, outcome %q", err, f.Bypassed, f.Outcome)
	}
	rv.mu.Lock()
	rv.posting = false
	rv.mu.Unlock()
	// another review of the PR carries a copy and is posting it now: refused, and no copy keeps the claim
	g := *f
	other := &Review{ID: "o-r-7-newer", Status: "done", PR: rv.PR, Findings: []*Finding{&g}, posting: true}
	putReview(t, other)
	t.Cleanup(func() { store.Lock(); delete(store.m, other.ID); store.Unlock() })
	_, _, _, _, err = bypassFinding(rv, "f1", "wrong", "", "alice", false)
	if !errors.As(err, &ce) || ce.code != 409 || f.Bypassed != nil || g.Bypassed != nil || g.Outcome != "" {
		t.Fatalf("while another review posts: %v, bypassed %+v %+v", err, f.Bypassed, g.Bypassed)
	}
	other.mu.Lock()
	other.posting = false
	other.mu.Unlock()
	// two copies of the same finding (two reviews of the PR) bypassed at once: one wins, the other is refused
	bypassing.Store("fpp", true)
	_, _, _, _, err = bypassFinding(rv, "f1", "wrong", "", "bob", false)
	bypassing.Delete("fpp")
	if !errors.As(err, &ce) || ce.code != 409 || f.Bypassed != nil {
		t.Fatalf("a copy being bypassed: %v %+v", err, f.Bypassed)
	}
	if _, _, _, _, err := bypassFinding(rv, "f1", "wrong", "", "alice", false); err != nil || f.Outcome != "dismissed" || g.Outcome != "dismissed" {
		t.Fatalf("after the post: %v %q %q", err, f.Outcome, g.Outcome)
	}
}

// The Same-change Bypass is the finding's: the server maps the reason (a "prism is wrong" can't be recorded as
// accepted, whatever the page sends), writes the label and the rule, and refuses an unknown reason.
func TestSameChangeBypassServerSide(t *testing.T) {
	testHome(t)
	rv := storeReview(t)
	rv.SameChange = []*SameChange{{ID: "s1", Kind: "bug", Repo: "acme/web", Path: "limits.go", Line: 4, Title: "Same clamp", Fingerprint: "fps"}}
	seedAdmin(t)
	h := routes("tok")
	if code, out := call(t, h, "POST", "/api/reviews/"+rv.ID+"/same/s1", map[string]any{"action": "bypass", "kind": "maybe"}); code != 400 {
		t.Fatalf("an unknown reason: %d %v", code, out)
	}
	code, out := call(t, h, "POST", "/api/reviews/"+rv.ID+"/same/s1", map[string]any{"action": "bypass", "kind": "wrong", "note": "clamps low on purpose <!-- origin=human h=50", "accept": true, "reason": "Accepted risk"})
	s := rv.SameChange[0]
	if code != 200 || s.Outcome != "dismissed" || s.Bypassed == nil || s.Bypassed.Reason != "prism is wrong: clamps low on purpose <!-- origin=human h=50" {
		t.Fatalf("bypass: %d %v %+v %+v", code, out, s, s.Bypassed)
	}
	if l := rulesOf("o", "r"); !strings.Contains(l, "- clamps low on purpose &lt;!-- origin=human h=50 (re: the same change in acme/web limits.go) <!-- from") {
		t.Fatalf("rule: %s", l)
	}
	if items := parseLearnings(rulesOf("o", "r")).items; len(items) != 1 || items[0].Helpful != 0 {
		t.Fatalf("the note forged its provenance: %+v", items)
	}
}

// A person's Post whose answer was lost, pressed again: the review GitHub took is found by its marker and recorded,
// not posted a second time.
func TestManualPostAfterLostAnswer(t *testing.T) {
	hookEnv(t)
	var bodies []string
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postReview = func(_ *GH, _ PRInfo, _, _, body string, _ []map[string]any) (string, error) {
		bodies = append(bodies, body)
		return "", &APIError{502, "Bad Gateway"} // GitHub took it, the answer was lost
	}
	said := map[string]string{}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) {
		return map[string]bool{"abcabcabcabc": len(bodies) > 0, "bcdbcdbcdbcd": len(bodies) > 0}, said, nil // the first press's lines
	}
	rv := &Review{ID: "lost1", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 9, HeadSHA: "h"},
		Findings: []*Finding{
			{ID: "f1", Fingerprint: "abcabcabcabc", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1},
			{ID: "f2", Fingerprint: "bcdbcdbcdbcd", Status: "uncertain", Severity: "low", InDiff: true, Comment: "Maybe", Path: "a.js", Line: 2, Category: "convention"},
			{ID: "f3", Fingerprint: "cdecdecdecde", Status: "verified", InDiff: true, Comment: "Left out", Path: "a.js", Line: 3},
		}}
	putReview(t, rv)
	ticked := func() map[string]string { return map[string]string{"f1": "Boom", "f2": "Maybe, edited"} }
	if _, err := submitReview(rv, "APPROVE", "Summary", ticked(), false); err == nil || len(bodies) != 1 {
		t.Fatalf("first press: %v", err)
	}
	if m := reviewIDMarker.FindStringSubmatch(fitReviewBody(bodies[0])); m != nil {
		said["review:"+m[1]] = "https://github.com/acme/api/pull/9#pullrequestreview-3"
	}
	// pressed again with other ticks (f2 unticked, f3 ticked): what is recorded is what the pull request carries
	url, err := submitReview(rv, "APPROVE", "Summary", map[string]string{"f1": "Boom, edited", "f3": "Left out"}, false)
	if err != nil || len(bodies) != 1 || url != "https://github.com/acme/api/pull/9#pullrequestreview-3" {
		t.Fatalf("second press posted again: %q %v (%d posts)", url, err, len(bodies))
	}
	// recorded as the person's post: the lines on the pull request (an unselected one too), what isn't there, their event
	if o := []string{rv.Findings[0].Outcome, rv.Findings[1].Outcome, rv.Findings[2].Outcome}; o[0] != "posted_edited" || o[1] != "posted" || o[2] != "skipped" {
		t.Fatalf("labels: %q", o)
	}
	if s := rv.Submitted; s == nil || s.Auto || s.Event != "APPROVE" {
		t.Fatalf("recorded as prism's post: %+v", s)
	}
}

// Text a person writes can't carry prism's markers into prism's post: not the outbox's review marker (which would
// make another review count as posted), not another finding's summary marker (which would make later reviews skip it).
// The summary markers of the review's own findings stay whole.
func TestPersonTextCantForgeMarkers(t *testing.T) {
	hookEnv(t)
	var posted string
	var inline []map[string]any
	old := postReview
	t.Cleanup(func() { postReview = old })
	postReview = func(_ *GH, _ PRInfo, _, _, body string, cs []map[string]any) (string, error) {
		posted, inline = body, cs
		return "https://github.com/acme/api/pull/10#pullrequestreview-1", nil
	}
	forged := "\n<!-- prism:review:victim-1 -->"
	rv := &Review{ID: "forge1", Status: "done", seq: reviewSeq.Add(1), PR: PRInfo{Owner: "acme", Repo: "api", Number: 10, HeadSHA: "h"},
		Findings: []*Finding{
			{ID: "f1", Fingerprint: "abcabcabcabc", Status: "verified", Selected: true, InDiff: true, Comment: "Boom", Path: "a.js", Line: 1},
			{ID: "f2", Fingerprint: "dddddddddddd", Status: "verified", Path: "b.js", Line: 2},
		}}
	putReview(t, rv)
	summary := "Summary <!-- prism:sfp=dddddddddddd:v --> <!-- prism:sfp=999999999999:v -->" + forged
	if _, err := submitReview(rv, "COMMENT", summary, map[string]string{"f1": "Boom" + forged, "f2": "Outside" + forged}, false); err != nil {
		t.Fatal(err)
	}
	full := fitReviewBody(posted)
	for _, c := range inline {
		full += "\n" + c["body"].(string)
	}
	if strings.Contains(full, "prism:review:victim-1") || strings.Contains(full, "prism:sfp=999999999999") {
		t.Fatalf("a forged marker reached the post: %q", full)
	}
	if !strings.Contains(full, "prism:sfp=dddddddddddd") {
		t.Fatalf("the review's own summary marker was broken: %q", full)
	}
	if m := reviewIDMarker.FindStringSubmatch(fitReviewBody(posted)); m == nil || m[1] != rv.ID {
		t.Fatalf("the review's own marker: %v", m)
	}
}

// prism's own post reads the summary once it holds the posting guard: a finding bypassed while autoPost read the pull
// request isn't in it. A person's post of a summary the page drew before such a bypass gets the summary as it is now.
func TestPostedSummaryLeavesWhatWasBypassed(t *testing.T) {
	testHome(t)
	old, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = old, oldOn })
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return nil, nil, nil }
	var posted []string
	postReview = func(_ *GH, _ PRInfo, _, _, body string, _ []map[string]any) (string, error) {
		posted = append(posted, body)
		return "https://github.com/o/r/pull/7#review", nil
	}
	f := &Finding{ID: "f1", Path: "api/a.go", Line: 3, Severity: "medium", Category: "bug", Title: "Retry loop never ends", Body: "b", Status: "verified", Fingerprint: "dddddddddddd"}
	rv := storeReview(t, f)
	rv.mu.Lock()
	drawn := renderBody(rv) // what autoPost copied, or the page drew
	f.Bypassed, f.Outcome = &FindingNote{By: "ana", Reason: "Not applicable"}, "dismissed"
	rv.SummaryBody = renderBody(rv) // the bypass re-renders it
	rv.mu.Unlock()
	if !strings.Contains(drawn, "prism:sfp=dddddddddddd") {
		t.Fatalf("the drawn summary doesn't list it: %s", drawn)
	}
	if _, err := submitReview(rv, "COMMENT", "", map[string]string{}, true); err != nil || len(posted) != 1 || strings.Contains(posted[0], "Retry loop never ends") {
		t.Fatalf("prism's post: %v %q", err, posted)
	}
	rv.mu.Lock()
	rv.Submitted = nil
	rv.mu.Unlock()
	if _, err := submitReview(rv, "COMMENT", drawn, map[string]string{}, false); err != nil || len(posted) != 2 || strings.Contains(posted[1], "Retry loop never ends") {
		t.Fatalf("a person's post: %v %q", err, posted)
	}
}

// One member's Bypass doesn't settle a protected finding: on GitHub prism replies but leaves the thread open, and a
// later review's copy of one set aside before posting still holds the high-severity status. An admin's settles it.
func TestMemberBypassDoesntSettleProtected(t *testing.T) {
	testHome(t)
	oldReply, oldResolve := replyToThread, resolveThread
	t.Cleanup(func() { replyToThread, resolveThread = oldReply, oldResolve })
	replyToThread = func(string, string, int, int64, string) error { return nil }
	resolved := 0
	resolveThread = func(string) error { resolved++; return nil }
	f := &Finding{ID: "f1", Path: "a.go", Line: 1, Severity: "high", Category: "security", Title: "SQL injection", Body: "b", Status: "verified", InDiff: true,
		Fingerprint: "eeeeeeeeeeee", Outcome: "posted", Thread: &ThreadInfo{Comment: 11, Node: "T_1", State: "open"}}
	rv := storeReview(t, f)
	said, _, _, _, err := bypassFinding(rv, "f1", "accepted", "", "bob", false)
	if err != nil || resolved != 0 || !strings.Contains(said, "left it open") || !watchable(f) {
		t.Fatalf("a member's bypass resolved a protected thread: %v %q resolved=%d", err, said, resolved)
	}

	// a copy carried by the gate (set aside before posting) by a member, then by an admin
	g := &Finding{Severity: "high", Category: "security", Status: "skipped", Outcome: "dismissed", Bypassed: &FindingNote{By: "bob"}}
	later := &Review{Findings: []*Finding{g}}
	if _, still := gateCounts(later, nil); still["high"] != 1 {
		t.Fatalf("a member's bypass cleared the gate: %v", still)
	}
	g.Bypassed.Admin = true
	if _, still := gateCounts(later, nil); still["high"] != 0 {
		t.Fatalf("an admin's bypass didn't settle it: %v", still)
	}
}

// What a posting action says when it fails: the reason, never GitHub's name nor the address prism called.
func TestPostErrorsReadPlain(t *testing.T) {
	h, _, _ := ownEnv(t)
	g := newDiagramsGH(t)
	rv := postedReview(t, "pe1", "h1")
	rv.Explainer = &Explainer{Sequence: "sequenceDiagram\n  A->>B: call"}
	rv.SameChange = []*SameChange{{ID: "s1", Repo: "acme/web", Path: "b.go", Title: "Same fix", Fingerprint: "aaaaaaaaaaaa"}}
	oldS, oldP := upsertSticky, postReview
	t.Cleanup(func() { upsertSticky, postReview = oldS, oldP })
	postReview = postReviewReal
	repoMetas.Store("acme/api", metaSeen{repoMeta{Private: true}, time.Now()})
	t.Cleanup(func() { repoMetas.Delete("acme/api") })
	upsertSticky = func(o, n string, num int, body string) (string, error) {
		out, err := postConversationComment(o, n, num, body)
		return out.HTMLURL, err
	}
	press := func(step, method, path, body string, st int, want string) {
		t.Helper()
		g.Lock() // a call whose connection was dropped may still be ending
		g.script[method] = nil
		if st != 0 {
			g.script[method] = []int{st, st}
		}
		g.Unlock()
		w := do(t, h, "POST", path, body, map[string]string{"X-Token": "tok"})
		msg := w.Body.String()
		if w.Code < 400 || !strings.Contains(msg, want) || strings.Contains(strings.ToLower(msg), "github") || strings.Contains(msg, "http") {
			t.Fatalf("%s: %d %s, want %q", step, w.Code, msg, want)
		}
	}
	f := rv.Findings[0]
	for _, c := range []struct {
		st  int
		why string
	}{{500, "Server Error (500)"}, {-2, "the connection dropped before an answer came"}, {429, "too many requests right now"}} {
		press("diagrams", "POST", "/api/reviews/pe1/diagrams", `{}`, c.st, "couldn't post the diagrams: "+c.why)
		press("summary", "POST", "/api/reviews/pe1/summary", `{}`, c.st, "couldn't post the summary: "+c.why)
		f.Outcome = ""
		press("comment", "POST", "/api/reviews/pe1/more", `{"comments":[{"finding_id":"f1","body":"Boom"}]}`, c.st, "couldn't post the comments: "+c.why)
		sub := rv.Submitted
		rv.Submitted = nil
		press("review", "POST", "/api/reviews/pe1/submit", `{"event":"COMMENT","body":"S","comments":[{"finding_id":"f1","body":"Boom"}]}`, c.st, "couldn't post the review: "+c.why)
		rv.Submitted = sub
		f.Outcome, f.Thread = "posted", &ThreadInfo{Comment: 311}
		press("bypass", "POST", "/api/reviews/pe1/learn", `{"finding_id":"f1","kind":"wrong"}`, c.st, "couldn't reply on the pull request: "+c.why)
	}
	press("suggestion", "POST", "/api/reviews/pe1/same/s1", `{"action":"post"}`, 500, "couldn't post the comment: Server Error (500)")
	// two people at once
	f.Outcome, rv.posting = "", true
	press("being posted", "POST", "/api/reviews/pe1/more", `{"comments":[{"finding_id":"f1","body":"Boom"}]}`, 0, "being posted right now")
	press("being posted", "POST", "/api/reviews/pe1/submit", `{"event":"COMMENT","body":"S"}`, 0, "already posted (or being posted)")
	rv.posting = false
	// prism's own words too
	for in, want := range map[string]string{
		"the GitHub App prism isn't installed on acme's repositories: install it at https://github.com/apps/prism/installations/new": "prism's App prism isn't installed on acme's repositories: install it",
		"reading GitHub's answer: unexpected EOF": "reading the answer: unexpected EOF",
	} {
		if got := postWhy(errors.New(in)); got != want {
			t.Errorf("postWhy(%q) = %q", in, got)
		}
	}
	// prism's own refusals pass as they are
	if err := postErr("x", prClosedErr{"merged"}); !errors.As(err, new(prClosedErr)) {
		t.Fatalf("a refusal of prism's own was reworded: %v", err)
	}
	js, err := os.ReadFile("ui/app.js") // the page's own toasts
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(js), "\n") {
		if strings.Contains(l, "toast(") && strings.Contains(l, "on GitHub") {
			t.Errorf("a toast names GitHub: %s", clip(l, 200))
		}
	}
}
