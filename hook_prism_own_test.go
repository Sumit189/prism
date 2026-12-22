package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const ownFP = "abcdefabcdef"

// ownEnv is a listed acme/api with prism's App "prism-bot" (login prism-bot[bot]), "maintainer" the only writer, the
// watcher counted, and deliveries sent signed through the webhook (each with a new delivery id).
func ownEnv(t *testing.T) (http.Handler, func(event string, p map[string]any) (int, string), *int) {
	t.Helper()
	h, secret, _ := hookEnv(t)
	oldL, oldW := prismLogin, watchHook
	t.Cleanup(func() { prismLogin, watchHook = oldL, oldW })
	prismLogin = func() string { return "prism-bot[bot]" }
	watched := 0
	watchHook = func(string, ghHook) string { watched++; return "watching" }
	send := func(event string, p map[string]any) (int, string) {
		p["repository"] = map[string]any{"full_name": "acme/api"}
		b, _ := json.Marshal(p)
		return ghEvent(t, h, secret, event, string(b))
	}
	return h, send, &watched
}

var (
	ownBot    = map[string]any{"login": "prism-bot[bot]", "type": "Bot"}
	ownPerson = map[string]any{"login": "maintainer", "type": "User"}
	ownPR     = map[string]any{"number": 4, "state": "open", "base": map[string]any{"ref": "main"}}
	ownIssue  = map[string]any{"number": 4, "pull_request": map[string]any{"url": "x"}}
)

func findingComment(text string) string {
	return text + "\n\n<!-- prism:fp=" + ownFP + " sev=high cat=bug conf=0.90 -->"
}

// postedReview is a finished, posted review of acme/api#4 at head with prism's finding ownFP posted.
func postedReview(t *testing.T, id, head string) *Review {
	t.Helper()
	rv := &Review{ID: id, Status: "done", seq: reviewSeq.Add(1), CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 4, HeadSHA: head},
		Submitted: &Submitted{URL: "https://github.com/acme/api/pull/4#pullrequestreview-900", At: time.Now().Format(time.RFC3339), Event: "COMMENT", Auto: true},
		Findings: []*Finding{{ID: "f1", Fingerprint: ownFP, Status: "verified", Severity: "high", Category: "bug", Selected: true, InDiff: true,
			Outcome: "posted", Path: "a.go", Line: 3, Title: "Nil map write", Body: "Boom", Comment: "Boom"}}}
	putReview(t, rv)
	return rv
}

func ownDecisions(t *testing.T, source string) []Decision {
	t.Helper()
	var out []Decision
	for _, d := range loadDecisions("acme/api", time.Time{}) {
		if d.Source == source {
			out = append(out, d)
		}
	}
	return out
}

// A person with write access deletes one of prism's inline comments: the finding is removed on the PR, once however
// often GitHub delivers it, teaches as a dismissal, stops blocking, and is never posted again there.
func TestPrismCommentDeletedByPerson(t *testing.T) {
	_, send, watched := ownEnv(t)
	rv := postedReview(t, "own1", "h1")
	del := func(sender map[string]any) map[string]any {
		return map[string]any{"action": "deleted", "pull_request": ownPR, "sender": sender,
			"comment": map[string]any{"id": 311, "body": findingComment("Boom"), "user": ownBot}}
	}
	// prism deleting its own comment does nothing
	if _, msg := send("pull_request_review_comment", del(ownBot)); !strings.Contains(msg, "prism's own change") || rv.Findings[0].Removed != nil {
		t.Fatalf("prism's own deletion: %s %+v", msg, rv.Findings[0].Removed)
	}
	code, msg := send("pull_request_review_comment", del(ownPerson))
	if code != 200 || !strings.Contains(msg, "removed by maintainer") || *watched != 2 {
		t.Fatalf("deleted: %d %s (watched %d)", code, msg, *watched)
	}
	f := rv.Findings[0]
	if f.Removed == nil || f.Removed.By != "maintainer" || !f.Removed.Team || f.Removed.ID != 311 {
		t.Fatalf("not recorded: %+v", f.Removed)
	}
	if ds := ownDecisions(t, "removed"); len(ds) != 1 || ds[0].Outcome != "dismissed" || ds[0].Reason != "" || ds[0].Category != "bug" || ds[0].By != "maintainer" {
		t.Fatalf("dismissal for learning: %+v", ds)
	}
	if by, _ := gateCounts(rv, nil); by["high"] != 0 {
		t.Fatalf("still blocking: %v", by)
	}
	// a redelivery (or the organization's webhook) acts once
	if _, msg := send("pull_request_review_comment", del(ownPerson)); !strings.Contains(msg, "handled already") || len(ownDecisions(t, "removed")) != 1 {
		t.Fatalf("redelivery: %s", msg)
	}
	// never posted again on this PR: not by a later review (the gate's history), nor by a person ticking it
	_, prev := previousRuns("acme", "api", 4, "later", nil)
	g := &Finding{Fingerprint: ownFP, Status: "verified", Selected: true}
	gate([]*Finding{g}, GateEnv{Previous: prev}, &Stats{})
	if g.Status != "skipped" || g.Selected || g.Removed == nil || !strings.Contains(g.VerifierReason, "Removed on the pull request by maintainer") {
		t.Fatalf("a later review: %+v", g)
	}
	if _, _, err := postMore(rv, map[string]string{"f1": "again"}); err == nil || !strings.Contains(err.Error(), "removed on the pull request") {
		t.Fatalf("post more: %v", err)
	}
}

// A person without write access (or a deletion polling found, where GitHub doesn't say who) is recorded and kept off
// the PR, but teaches nothing and doesn't change the gate.
func TestPrismCommentDeletedNoWriteAccess(t *testing.T) {
	_, send, _ := ownEnv(t)
	rv := postedReview(t, "own2", "h1")
	if _, msg := send("pull_request_review_comment", map[string]any{"action": "deleted", "pull_request": ownPR, "sender": map[string]any{"login": "outsider"},
		"comment": map[string]any{"id": 312, "body": findingComment("Boom"), "user": ownBot}}); !strings.Contains(msg, "removed by outsider") {
		t.Fatal(msg)
	}
	f := rv.Findings[0]
	if f.Removed == nil || f.Removed.Team || len(ownDecisions(t, "removed")) != 0 {
		t.Fatalf("a non-writer's deletion taught or settled: %+v", f.Removed)
	}
	if by, _ := gateCounts(rv, nil); by["high"] != 1 || !goneFromPR(f) {
		t.Fatalf("gate: %v", by)
	}
	// polled: no sender, never taken for prism
	rv.mu.Lock()
	rv.Findings[0].Removed = nil
	rv.mu.Unlock()
	h := hookOf(t, map[string]any{"action": "deleted", "repository": map[string]any{"full_name": "acme/api"}, "pull_request": ownPR,
		"comment": map[string]any{"id": 313, "body": findingComment("Boom"), "user": ownBot}})
	if _, msg := routeEvent("pull_request_review_comment", h, true); !strings.Contains(msg, "removed by someone") || rv.Findings[0].Removed == nil || rv.Findings[0].Removed.By != "" {
		t.Fatalf("polled deletion: %s", msg)
	}
}

// A person edits one of prism's inline comments: their text is kept, prism never edits it again, and the watcher
// still finds the finding's thread when they took the marker out.
func TestPrismCommentEditedByPerson(t *testing.T) {
	_, send, watched := ownEnv(t)
	rv := postedReview(t, "own3", "h1")
	var patched []string
	oldP := patchComment
	t.Cleanup(func() { patchComment = oldP })
	patchComment = func(_, _, kind string, id int64, body string) error { patched = append(patched, body); return nil }
	edit := func(sender map[string]any, at string) map[string]any {
		return map[string]any{"action": "edited", "pull_request": ownPR, "sender": sender,
			"comment": map[string]any{"id": 321, "body": "My own words for this.", "user": ownBot, "updated_at": at},
			"changes": map[string]any{"body": map[string]any{"from": findingComment("Boom")}}}
	}
	if _, msg := send("pull_request_review_comment", edit(ownBot, "2026-12-01T10:00:00Z")); !strings.Contains(msg, "prism's own change") || rv.Findings[0].PersonEdited != nil {
		t.Fatalf("prism's own edit: %s", msg)
	}
	code, msg := send("pull_request_review_comment", edit(ownPerson, "2026-12-01T10:01:00Z"))
	if code != 200 || !strings.Contains(msg, "edited by maintainer") || *watched != 2 {
		t.Fatalf("edited: %d %s (watched %d)", code, msg, *watched)
	}
	f := rv.Findings[0]
	if f.PersonEdited == nil || f.PersonEdited.By != "maintainer" || f.PersonEdited.Body != "My own words for this." || f.Outcome != "posted" {
		t.Fatalf("not kept: %+v", f.PersonEdited)
	}
	if err := editOwnComment("acme", "api", kindReviewComment, 321, "prism's update"); err != errPersonEdited || len(patched) != 0 {
		t.Fatalf("prism overwrote a person's edit: %v %v", err, patched)
	}
	first := ghThreadComment{DatabaseID: 321, Body: "My own words for this."}
	first.Author.Login = "prism-bot"
	if fp := threadFP(first, "prism-bot[bot]"); fp != ownFP {
		t.Fatalf("the watcher lost the thread: %q", fp)
	}
	if _, msg := send("pull_request_review_comment", edit(ownPerson, "2026-12-01T10:01:00Z")); !strings.Contains(msg, "handled already") {
		t.Fatalf("redelivery: %s", msg)
	}
}

// prism's summary comment: edited by a person, the next update replaces it with a note; deleted, it isn't posted
// again for the same head, a review of a new head posts a new one, and Post summary posts it on request.
func TestPrismSummaryEditedAndDeleted(t *testing.T) {
	h, send, _ := ownEnv(t)
	var mu sync.Mutex
	var bodies []string
	oldU := upsertSticky
	t.Cleanup(func() { upsertSticky = oldU })
	upsertSticky = func(_, _ string, _ int, body string) (string, error) {
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		return "https://github.com/acme/api/pull/4#issuecomment-1", nil
	}
	rv := postedReview(t, "own4", "h1")
	rv.Trigger = &Trigger{Source: "github"}
	sticky := func(action string, id int64, sender map[string]any) map[string]any {
		return map[string]any{"action": action, "issue": ownIssue, "sender": sender,
			"comment": map[string]any{"id": id, "body": "Summary\n\n" + stickyMarker, "user": ownBot, "updated_at": "2026-12-01T10:00:00Z"}}
	}
	if _, msg := send("issue_comment", sticky("edited", 501, ownPerson)); !strings.Contains(msg, "summary comment edited by maintainer") || rv.SummaryEdited == nil {
		t.Fatalf("edited: %s", msg)
	}
	postSticky(rv)
	if len(bodies) != 1 || !strings.Contains(bodies[0], "A person edited this summary; prism's next update replaced it.") {
		t.Fatalf("the update after a person's edit: %q", bodies)
	}
	if _, msg := send("issue_comment", sticky("deleted", 501, ownPerson)); !strings.Contains(msg, "summary comment deleted by maintainer") {
		t.Fatal(msg)
	}
	if g := rv.SummaryGone; g == nil || g.Head != "h1" || g.By != "maintainer" || rv.SummaryEdited != nil {
		t.Fatalf("deletion: %+v %+v", g, rv.SummaryEdited)
	}
	postSticky(rv)
	if len(bodies) != 1 {
		t.Fatal("prism recreated a summary a person deleted, for the same head")
	}
	if _, msg := send("issue_comment", sticky("deleted", 501, ownPerson)); !strings.Contains(msg, "handled already") {
		t.Fatalf("redelivery: %s", msg)
	}
	rv2 := postedReview(t, "own4b", "h2")
	rv2.Trigger = &Trigger{Source: "github"}
	postSticky(rv2)
	if len(bodies) != 2 || strings.Contains(bodies[1], "A person edited") || rv.SummaryGone != nil {
		t.Fatalf("a new head posts a new summary: %d %+v", len(bodies), rv.SummaryGone)
	}
	// deleted again: Post summary on the review page posts it now
	if _, msg := send("issue_comment", sticky("deleted", 502, ownPerson)); !strings.Contains(msg, "deleted") || rv2.SummaryGone == nil {
		t.Fatal(msg)
	}
	if w := do(t, h, "POST", "/api/reviews/own4b/summary", `{}`, map[string]string{"X-Token": "tok"}); w.Code != 200 || len(bodies) != 3 || rv2.SummaryGone != nil {
		t.Fatalf("Post summary: %d %s (%d posts)", w.Code, w.Body.String(), len(bodies))
	}
	// the older review's summary never replaces the newest one's
	if w := do(t, h, "POST", "/api/reviews/own4/summary", `{}`, map[string]string{"X-Token": "tok"}); w.Code != 409 || !strings.Contains(w.Body.String(), "newest review") || len(bodies) != 3 {
		t.Fatalf("Post summary from an older review: %d %s (%d posts)", w.Code, w.Body.String(), len(bodies))
	}
	// a deletion the poll found carries no text and no sender: the review's link to the comment says it was the summary
	polled := map[string]any{"action": "deleted", "issue": ownIssue, "comment": map[string]any{"id": 1, "user": ownBot}}
	if _, msg := send("issue_comment", polled); !strings.Contains(msg, "summary comment deleted by") || rv2.SummaryGone == nil {
		t.Fatalf("polled deletion of the summary: %s (sticky %q)", msg, rv2.Sticky)
	}
}

// prism's review dismissed by a person: GitHub failing first goes through recovery.go (the delivery is retried); then
// its findings on that head are marked, teach as dismissals and stop blocking, once.
func TestPrismReviewDismissed(t *testing.T) {
	_, send, _ := ownEnv(t)
	var mu sync.Mutex
	status := 502
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		st := status
		mu.Unlock()
		if r.URL.Path != "/repos/acme/api/pulls/4/reviews/900/comments" {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		w.WriteHeader(st)
		if st != 200 {
			fmt.Fprint(w, `{"message":"bad gateway"}`)
			return
		}
		b, _ := json.Marshal([]map[string]any{{"id": 1, "path": "a.go", "body": findingComment("Boom"), "user": ownBot},
			{"id": 2, "path": "a.go", "body": "<!-- prism:fp=999999999999 -->", "user": map[string]any{"login": "mallory"}}})
		w.Write(b)
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })
	var statuses []string
	oldS := setStatus
	t.Cleanup(func() { setStatus = oldS })
	setStatus = func(_, _, sha, state, desc, _ string) error {
		statuses = append(statuses, sha+" "+state+" "+desc)
		return nil
	}

	older := postedReview(t, "own5a", "h0") // the same finding on an earlier head: not this review's
	rv := postedReview(t, "own5", "h1")
	rv.Findings = append(rv.Findings, &Finding{ID: "f2", Fingerprint: "999999999999", Status: "verified", Severity: "high", Category: "bug", Outcome: "posted", InDiff: true})
	dismissed := map[string]any{"action": "dismissed", "pull_request": ownPR, "sender": ownPerson,
		"review": map[string]any{"id": 900, "state": "dismissed", "commit_id": "h1", "body": "prism found 1 issue\n\n" + summaryMarker, "user": ownBot}}

	code, msg := send("pull_request_review", dismissed)
	if code != 503 || rv.Findings[0].ReviewDismissed != nil {
		t.Fatalf("GitHub failing: %d %s", code, msg)
	}
	w, ok := getWork(workID("webhook", fmt.Sprint("d", delivery)))
	if !ok || w.Status != "retrying" {
		t.Fatalf("not retried by recovery.go: %+v", w)
	}
	mu.Lock()
	status = 200
	mu.Unlock()
	if err := retryWebhook(w); err != nil {
		t.Fatal(err)
	}
	f := rv.Findings[0]
	if f.ReviewDismissed == nil || f.ReviewDismissed.By != "maintainer" || !f.ReviewDismissed.Team || f.ReviewDismissed.Head != "h1" || f.Outcome != "posted" {
		t.Fatalf("not marked: %+v", f.ReviewDismissed)
	}
	if rv.Findings[1].ReviewDismissed != nil || older.Findings[0].ReviewDismissed != nil {
		t.Fatal("marked a finding the review didn't carry (another's marker, or an earlier head)")
	}
	if ds := ownDecisions(t, "review_dismissed"); len(ds) != 1 || ds[0].Outcome != "dismissed" || ds[0].ReviewID != "own5" {
		t.Fatalf("dismissal for learning: %+v", ds)
	}
	if by, _ := gateCounts(rv, nil); by["high"] != 1 || len(statuses) == 0 || !strings.HasPrefix(statuses[len(statuses)-1], "h1 ") {
		t.Fatalf("gate: %v %v", by, statuses)
	}
	if _, msg := send("pull_request_review", dismissed); !strings.Contains(msg, "handled already") || len(ownDecisions(t, "review_dismissed")) != 1 {
		t.Fatalf("redelivery: %s", msg)
	}
	// prism dismissing its own review does nothing
	dismissed["sender"] = ownBot
	if _, msg := send("pull_request_review", dismissed); !strings.Contains(msg, "prism dismissed it itself") {
		t.Fatal(msg)
	}
}

// A person edits prism's review body: kept, and prism's "nothing new" note is never edited over it.
func TestPrismReviewEditedByPerson(t *testing.T) {
	_, send, _ := ownEnv(t)
	rv := postedReview(t, "own6", "h1")
	rv.Submitted = &Submitted{URL: "https://github.com/acme/api/pull/4#pullrequestreview-777", At: time.Now().Format(time.RFC3339), Auto: true, None: "nothing new"}
	edit := map[string]any{"action": "edited", "pull_request": ownPR, "sender": ownPerson,
		"review":  map[string]any{"id": 777, "body": "Ignore this one, we discussed it.\n\n" + summaryMarker, "user": ownBot},
		"changes": map[string]any{"body": map[string]any{"from": "prism reviewed: nothing new\n\n" + summaryMarker}}}
	if _, msg := send("pull_request_review", edit); !strings.Contains(msg, "review edited by maintainer") {
		t.Fatal(msg)
	}
	if len(rv.ReviewEdits) != 1 || rv.ReviewEdits[0].Body != "Ignore this one, we discussed it." || rv.ReviewEdits[0].ID != 777 {
		t.Fatalf("not kept: %+v", rv.ReviewEdits)
	}
	if _, msg := send("pull_request_review", edit); !strings.Contains(msg, "handled already") || len(rv.ReviewEdits) != 1 {
		t.Fatalf("redelivery: %s", msg)
	}
	oldE, oldP := editReview, postReview
	t.Cleanup(func() { editReview, postReview = oldE, oldP })
	edits, posts := 0, 0
	editReview = func(PRInfo, int64, string) error { edits++; return nil }
	postReview = func(*GH, PRInfo, string, string, string, []map[string]any) (string, error) {
		posts++
		return "https://github.com/acme/api/pull/4#pullrequestreview-778", nil
	}
	later := postedReview(t, "own6b", "h2")
	later.Submitted = nil
	if _, err := postNothingNew(later, "no new comments"); err != nil || edits != 0 || posts != 1 {
		t.Fatalf("edited over a person's text: %v (%d edits, %d posts)", err, edits, posts)
	}
}

// A later review of the same head finds the findings of prism's dismissed review again: they stay set aside, so the
// commit status doesn't block on them again. On a new head they count as before; a deleted comment stays set aside.
func TestDismissedStaysSetAsideOnHead(t *testing.T) {
	ownEnv(t)
	rv := postedReview(t, "own7", "h1")
	rv.Findings[0].ReviewDismissed = &PrismNote{By: "maintainer", Head: "h1", Team: true}
	rv.save()
	again := func(id, head string) string {
		later := postedReview(t, id, head)
		later.Findings[0].Status, later.Findings[0].VerifierReason, later.Findings[0].Outcome = "skipped", alreadyRaised, ""
		state, desc := statusOf(later, true, settledEarlier(later))
		return state + " " + desc
	}
	if got := again("own7b", "h1"); got != "success No issues found" {
		t.Fatalf("same head: %s", got)
	}
	if _, _, err := postMore(rv, map[string]string{"f1": "again"}); err == nil || !strings.Contains(err.Error(), "the review that carried it was dismissed") {
		t.Fatalf("posting a dismissed finding: %v", err)
	}
	if got := again("own7c", "h2"); !strings.HasPrefix(got, "failure ") {
		t.Fatalf("a new head: %s", got)
	}
	rv.Findings[0].ReviewDismissed, rv.Findings[0].Removed = nil, &PrismNote{By: "maintainer", Team: true}
	rv.save()
	if got := again("own7d", "h3"); got != "success No issues found" {
		t.Fatalf("a deleted comment: %s", got)
	}
}

// Post diagrams: the newest finished review puts its explainer's diagrams on the pull request as one comment of
// prism's, a second press edits that comment, an older review and a review without an explainer are refused.
func TestPostDiagrams(t *testing.T) {
	h, _, _ := ownEnv(t)
	type put struct {
		id   int64
		body string
	}
	var puts []put
	oldP := putDiagrams
	t.Cleanup(func() { putDiagrams = oldP })
	putDiagrams = func(_, _ string, _ int, id int64, body string) (ghPosted, error) {
		puts = append(puts, put{id, body})
		if id != 0 {
			return ghPosted{ID: id}, nil
		}
		return ghPosted{ID: 77, HTMLURL: "https://github.com/acme/api/pull/4#issuecomment-77"}, nil
	}
	tok := map[string]string{"X-Token": "tok"}
	old := postedReview(t, "dg1", "h1")
	old.Explainer = &Explainer{Sequence: "sequenceDiagram\n  A->>B: call"}
	rv := postedReview(t, "dg2", "h2")
	if w := do(t, h, "POST", "/api/reviews/dg2/diagrams", `{}`, tok); w.Code != 409 || !strings.Contains(w.Body.String(), "no explainer") {
		t.Fatalf("no explainer: %d %s", w.Code, w.Body)
	}
	rv.Explainer = &Explainer{Sequence: "sequenceDiagram\n  A->>B: call"}
	if w := do(t, h, "POST", "/api/reviews/dg1/diagrams", `{}`, tok); w.Code != 409 || !strings.Contains(w.Body.String(), "newest review") || len(puts) != 0 {
		t.Fatalf("older review: %d %s", w.Code, w.Body)
	}
	w := do(t, h, "POST", "/api/reviews/dg2/diagrams", `{}`, tok)
	if w.Code != 200 || len(puts) != 1 || puts[0].id != 0 || !strings.Contains(w.Body.String(), "issuecomment-77") {
		t.Fatalf("Post diagrams: %d %s %+v", w.Code, w.Body, puts)
	}
	if b := puts[0].body; !strings.Contains(b, "```mermaid") || !strings.Contains(b, diagramsMarker) || !hasOwnMarker(b) {
		t.Fatalf("the comment: %q", b)
	}
	if w := do(t, h, "POST", "/api/reviews/dg2/diagrams", `{}`, tok); w.Code != 200 || len(puts) != 2 || puts[1].id != 77 || !strings.Contains(w.Body.String(), "issuecomment-77") {
		t.Fatalf("second press: %d %s %+v", w.Code, w.Body, puts)
	}
	if rows := auditFor(t, "review.post_diagrams"); len(rows) != 2 {
		t.Fatalf("audit rows: %d", len(rows))
	}
}

// diagramsGH is a GitHub that keeps acme/api#4's conversation: script answers a call first ("PATCH", "POST", "GET":
// a status, -1 to do it and drop the answer, or -2 to drop the connection and do nothing).
type diagramsGH struct {
	sync.Mutex
	next   int64
	live   map[int64]string // the comments on the pull request, all prism's
	others []map[string]any // someone else's
	script map[string][]int
	calls  []string
}

func newDiagramsGH(t *testing.T) *diagramsGH {
	t.Helper()
	g := &diagramsGH{next: 77, live: map[int64]string{}, script: map[string][]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.Lock()
		defer g.Unlock()
		var in struct{ Body string }
		json.NewDecoder(r.Body).Decode(&in)
		if r.Method != "GET" {
			g.calls = append(g.calls, r.Method)
		}
		st := 0
		if q := g.script[r.Method]; len(q) > 0 {
			st, g.script[r.Method] = q[0], q[1:]
		}
		if st > 0 {
			w.WriteHeader(st)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		drop := func() {
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				c.Close()
			}
		}
		if st == -2 {
			drop()
			return
		}
		comment := func(id int64) map[string]any {
			return map[string]any{"id": id, "body": g.live[id], "user": ownBot, "html_url": fmt.Sprintf("https://github.com/acme/api/pull/4#issuecomment-%d", id)}
		}
		var out any = []any{}
		switch r.Method {
		case "POST":
			g.live[g.next] = in.Body
			out = comment(g.next)
			g.next++
		case "PATCH":
			var id int64
			fmt.Sscanf(r.URL.Path, "/repos/acme/api/issues/comments/%d", &id)
			if _, ok := g.live[id]; !ok {
				w.WriteHeader(404)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			g.live[id] = in.Body
			out = comment(id)
		case "GET":
			if strings.HasSuffix(r.URL.Path, "/issues/4/comments") {
				cs := append([]map[string]any{}, g.others...)
				for id := range g.live {
					cs = append(cs, comment(id))
				}
				out = cs
			}
		}
		if st < 0 {
			drop()
			return
		}
		json.NewEncoder(w).Encode(out)
	}))
	oldB, oldW, oldIDs := ghAPIBase, blipWait, postedIDs
	ghAPIBase, blipWait = srv.URL+"/", time.Millisecond
	postedIDs = newRecent[string, struct{}](100) // its ids are other people's comments in other tests
	t.Cleanup(func() { srv.Close(); ghAPIBase, blipWait, postedIDs = oldB, oldW, oldIDs })
	return g
}

// Post diagrams never leaves two live copies: a failed edit posts a new comment only when the old one is gone, and
// prism's marker is looked for on the pull request before posting, and again after a post that failed.
func TestPostDiagramsNeverTwice(t *testing.T) {
	h, _, _ := ownEnv(t)
	g := newDiagramsGH(t)
	rv := postedReview(t, "dt1", "h1")
	rv.Explainer = &Explainer{Sequence: "sequenceDiagram\n  A->>B: call"}
	press := func(id, step string, code int, calls string, live ...int64) string {
		t.Helper()
		g.calls = nil
		w := do(t, h, "POST", "/api/reviews/"+id+"/diagrams", `{}`, map[string]string{"X-Token": "tok"})
		g.Lock() // a call whose answer was dropped may still be ending
		defer g.Unlock()
		if w.Code != code || strings.Join(g.calls, " ") != calls || len(g.live) != len(live) {
			t.Fatalf("%s: %d %s, calls %v, live %v", step, w.Code, w.Body, g.calls, g.live)
		}
		for _, id := range live {
			if _, ok := g.live[id]; !ok {
				t.Fatalf("%s: live %v, want %v", step, g.live, live)
			}
		}
		return w.Body.String()
	}
	// someone else's comment with the marker pasted in is never taken for prism's
	g.others = []map[string]any{{"id": 5, "body": "x\n" + diagramsMarker, "user": ownPerson}}
	// the pull request can't be read: nothing is posted blind
	g.script["GET"] = []int{403}
	press("dt1", "unreadable", 502, "")
	// the first post landed, its answer was lost: found on the pull request, so it is a success
	g.script["POST"] = []int{-1}
	if b := press("dt1", "answer lost", 200, "POST", 77); !strings.Contains(b, "issuecomment-77") {
		t.Fatalf("its address: %s", b)
	}
	press("dt1", "second press", 200, "PATCH", 77)
	// prism has no record of it (the pull request couldn't be read after the lost answer): found by its marker
	rv.DiagramsID, rv.DiagramsURL = 0, ""
	press("dt1", "no record", 200, "PATCH", 77)
	if rv.DiagramsID != 77 {
		t.Fatalf("not recorded: %d", rv.DiagramsID)
	}
	// an edit that fails for a while, is refused, or loses its answer posts nothing
	for _, st := range []int{502, 403, -1} {
		g.script["PATCH"] = []int{st}
		press("dt1", fmt.Sprint("edit fails with ", st), 502, "PATCH", 77)
	}
	// a newer review's diagrams replace the older one's in the same comment
	rv2 := postedReview(t, "dt2", "h2")
	rv2.Explainer = rv.Explainer
	press("dt2", "newer review", 200, "PATCH", 77)
	if !strings.Contains(g.live[77], "diagrams of `h2`") {
		t.Fatalf("the comment: %q", g.live[77])
	}
	// gone (404, or 410): a new one
	delete(g.live, 77)
	press("dt2", "deleted", 200, "PATCH POST", 78)
	g.script["PATCH"] = []int{410}
	delete(g.live, 78)
	press("dt2", "deleted, 410", 200, "PATCH POST", 79)
	// a person edited it: theirs stays, and the next press edits prism's new one
	markPersonEdited(kindIssueComment, "acme/api", 79, "")
	press("dt2", "a person's text", 200, "POST", 79, 80)
	rv2.DiagramsID = 0
	press("dt2", "after a person's text", 200, "PATCH", 79, 80)
}

// Diagrams on the pull request before its review was posted aren't that review: Post review still posts it.
func TestPostDiagramsThenReview(t *testing.T) {
	h, _, _ := ownEnv(t)
	g := newDiagramsGH(t)
	oldP, oldOn := postReview, postedOnPR
	t.Cleanup(func() { postReview, postedOnPR = oldP, oldOn })
	postReview = postReviewReal
	postedOnPR = func(owner, name string, num int) (map[string]bool, map[string]string, error) {
		return prismMarkers(newGH(), owner, name, num)
	}
	rv := postedReview(t, "dr1", "h1")
	rv.Submitted, rv.Findings[0].Outcome = nil, ""
	rv.Explainer = &Explainer{Sequence: "sequenceDiagram\n  A->>B: call"}
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "POST", "/api/reviews/dr1/diagrams", `{}`, tok); w.Code != 200 || len(g.live) != 1 {
		t.Fatalf("Post diagrams: %d %s", w.Code, w.Body)
	}
	w := do(t, h, "POST", "/api/reviews/dr1/submit", `{"event":"COMMENT","body":"S","comments":[{"finding_id":"f1","body":"Boom"}]}`, tok)
	if w.Code != 200 || strings.Join(g.calls, " ") != "POST POST" || rv.Submitted == nil || rv.Findings[0].Outcome != "posted" {
		t.Fatalf("Post review after the diagrams: %d %s, calls %v", w.Code, w.Body, g.calls)
	}
}

// An older review's press that waited for the pull request's lock while a newer review finished: the two share one
// comment, so it must not put the older head's diagrams over the newer ones.
func TestPostDiagramsOlderWaited(t *testing.T) {
	ownEnv(t)
	g := newDiagramsGH(t)
	old := postedReview(t, "dw1", "h1")
	old.Explainer = &Explainer{Sequence: "sequenceDiagram\n  A->>B: call"}
	rv := postedReview(t, "dw2", "h2")
	rv.Explainer = old.Explainer
	if _, err := postDiagrams(rv); err != nil {
		t.Fatal(err)
	}
	if _, err := postDiagrams(old); err == nil || !strings.Contains(err.Error(), "newest review") || !strings.Contains(g.live[77], "diagrams of `h2`") {
		t.Fatalf("the older review's press: %v, the comment %q", err, g.live[77])
	}
}

// GitHub can't say whether the person who deleted prism's comment can write: nothing is marked yet (a non-writer's
// mark would be frozen), the delivery answers 5xx and its retry records it as the writer's it was.
func TestPrismCommentDeletedWriteAccessUnknown(t *testing.T) {
	_, send, _ := ownEnv(t)
	rv := postedReview(t, "own9", "h1")
	old := canWrite
	t.Cleanup(func() { canWrite = old })
	canWrite = func(_, _, _ string) (bool, error) { return false, &APIError{Status: 502, Msg: "Bad Gateway"} }
	del := map[string]any{"action": "deleted", "pull_request": ownPR, "sender": ownPerson,
		"comment": map[string]any{"id": 319, "body": findingComment("Boom"), "user": ownBot}}
	if code, msg := send("pull_request_review_comment", del); code < 500 || rv.Findings[0].Removed != nil {
		t.Fatalf("undecided deletion: %d %s %+v", code, msg, rv.Findings[0].Removed)
	}
	canWrite = func(_, _, login string) (bool, error) { return login == "maintainer", nil }
	if code, msg := send("pull_request_review_comment", del); code != 200 || rv.Findings[0].Removed == nil || !rv.Findings[0].Removed.Team {
		t.Fatalf("retried: %d %s %+v", code, msg, rv.Findings[0].Removed)
	}
	if len(ownDecisions(t, "removed")) != 1 {
		t.Fatal("the writer's deletion didn't teach")
	}
}

// Prism's comment on a high finding is deleted by someone without write access, by a bot, or by someone polling can't
// name: a later head that still has the problem fails the gate, for as long as it has it. A writer's deletion, or an
// admin's bypass of the removed finding, settles it.
func TestRemovedCommentStillGatesLaterHeads(t *testing.T) {
	for _, c := range []struct{ name, by, state string }{
		{"no write access", "outsider", "failure"}, {"a bot", "cleanup[bot]", "failure"}, {"polled", "", "failure"},
		{"polled after the push", "late", "failure"}, {"polled, its thread never seen", "unseen", "failure"}, {"a writer", "maintainer", "success"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, send, _ := ownEnv(t)
			oldReply, oldResolve := replyToThread, resolveThread
			t.Cleanup(func() { replyToThread, resolveThread = oldReply, oldResolve })
			replyToThread = func(string, string, int, int64, string) error { return nil }
			resolveThread = func(string) error { return nil }
			rv := postedReview(t, "rg1", "h1")
			if c.by != "unseen" { // the watcher has seen the comment's thread
				rv.Findings[0].Thread = &ThreadInfo{Comment: 331, State: "open"}
				rv.save()
			}
			var poll func(ids ...int64)
			switch c.by {
			case "outsider", "cleanup[bot]", "maintainer":
				if code, msg := send("pull_request_review_comment", map[string]any{"action": "deleted", "pull_request": ownPR, "sender": map[string]any{"login": c.by},
					"comment": map[string]any{"id": 331, "body": findingComment("Boom"), "user": ownBot}}); code != 200 {
					t.Fatal(msg)
				}
			default: // the poll lists the comment, then finds it gone: no sender and no text, only the thread's comment id
				poll = func(ids ...int64) {
					t.Helper()
					var cs []polledGHComment
					for _, id := range ids {
						cs = append(cs, polledGHComment{ID: id, User: ghHookUser{Login: "prism-bot[bot]"}})
					}
					cfg, _ := repoConfig("acme", "api")
					if err := comparePolled(cfg, 4, kindReviewComment, "pull_request_review_comment", cs); err != nil {
						t.Fatal(err)
					}
				}
				poll(331)
				if c.by != "late" {
					poll()
				}
				if got := rv.Findings[0].Removed != nil; got != (c.by == "") {
					t.Fatalf("recorded as removed: %v", got)
				}
			}
			// push reviews the next head: the model finds the problem again, and its comment isn't on the PR any more
			push := func(id, head string) *Review {
				_, prev := previousRuns("acme", "api", 4, id, nil)
				f := &Finding{ID: "f1", Fingerprint: ownFP, Severity: "high", Category: "bug", Path: "a.go", Line: 3, Title: "Nil map write"}
				gate([]*Finding{f}, GateEnv{Previous: prev}, &Stats{})
				if f.Status != "skipped" {
					t.Fatalf("%s: not skipped from the history: %+v", id, f)
				}
				later := &Review{ID: id, Status: "done", seq: reviewSeq.Add(1), CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 4, HeadSHA: head}, Findings: []*Finding{f}}
				putReview(t, later)
				return later
			}
			check := func(when string, r *Review, want string) {
				t.Helper()
				if state, desc := statusOf(r, true, settledEarlier(r)); state != want {
					t.Fatalf("%s: %s (%s), want %s", when, state, desc, want)
				}
				if high := triggerStatus(r).VerifiedHigh; (high > 0) != (want == "failure") {
					t.Fatalf("%s: the Action's high count is %d", when, high)
				}
			}
			r2 := push("rg2", "h2")
			check("the next head", r2, c.state)
			if c.by == "unseen" {
				return // nothing says it was removed: a later review verifies it anew
			}
			if c.by == "late" {
				poll()
				check("once the poll found the deletion", r2, c.state)
			}
			r3 := push("rg3", "h3")
			check("the head after", r3, c.state)
			r3.Findings[0].VerifierReason += "\n\nCarried over from review rg2 (this file's change is the same as then)."
			check("carried over", r3, c.state)
			if c.state == "failure" {
				admin := c.by == ""
				if _, _, _, _, err := bypassFinding(r3, "f1", "accepted", "", "bob", admin); err != nil {
					t.Fatal(err)
				}
				check("a bypass", r3, map[bool]string{true: "success", false: "failure"}[admin])
			}
		})
	}
}

// Prism's comment is deleted while the next head is being reviewed: that review's copy, carried over from before the
// deletion, is marked too. A writer's deletion settles it there; anyone else's doesn't; neither posts it again.
func TestRemovedDuringNextReview(t *testing.T) {
	for _, team := range []bool{true, false} {
		testHome(t)
		tree, mb2, head1, diff1, head2, diff2 := forcePushFixture(t)
		_, fs := forcePushBase(t, head1, diff1)
		a := fs["a"]
		a.Severity, a.Outcome = "high", "posted"
		var l claudeLog
		l.stub(t, func(string) rawReview {
			if n := markFindings("o", "r", 1, a.Fingerprint, "", func(f *Finding) bool { f.Removed = &PrismNote{By: "x", Team: team}; return true }); n != 1 {
				t.Errorf("marked %d copies", n)
			}
			return rawReview{Summary: "s", Risk: "low"}
		})
		r := &Review{ID: "o-r-1-new", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head2}}
		if err := r.review(context.Background(), prInput{Tree: tree, MergeBase: mb2, DiffArgs: []string{mb2, "HEAD"}, DiffText: diff2}); err != nil {
			t.Fatal(err)
		}
		got := byPath(r.Findings)["a.js"]
		if len(got) != 1 || got[0].Removed == nil || got[0].Removed.Team != team || got[0].Selected {
			t.Fatalf("team %v: the copy isn't marked: %+v", team, got)
		}
		want := map[bool]string{true: "success", false: "failure"}[team]
		if state, desc := statusOf(r, true, settledEarlier(r)); state != want {
			t.Fatalf("team %v: %s (%s), want %s", team, state, desc, want)
		}
	}
}

// The poll found the deletion first and can't say whose it was; the webhook that names a writer comes later (GitHub
// answered 5xx, or it was redelivered): theirs counts, and teaches once.
func TestRemoverNamedAfterPoll(t *testing.T) {
	for _, seen := range []bool{true, false} { // whether the poll could tell which finding it was
		_, send, _ := ownEnv(t)
		rv := postedReview(t, "rn1", "h1")
		if seen {
			rv.Findings[0].Thread = &ThreadInfo{Comment: 341, State: "open"}
			rv.save()
		}
		cfg, _ := repoConfig("acme", "api")
		for _, cs := range [][]polledGHComment{{{ID: 341, User: ghHookUser{Login: "prism-bot[bot]"}}}, nil} {
			if err := comparePolled(cfg, 4, kindReviewComment, "pull_request_review_comment", cs); err != nil {
				t.Fatal(err)
			}
		}
		if got := rv.Findings[0].Removed != nil; got != seen {
			t.Fatalf("recorded by the poll: %v", got)
		}
		for range 2 {
			if code, msg := send("pull_request_review_comment", map[string]any{"action": "deleted", "pull_request": ownPR, "sender": ownPerson,
				"comment": map[string]any{"id": 341, "body": findingComment("Boom"), "user": ownBot}}); code != 200 {
				t.Fatal(msg)
			}
		}
		if n := rv.Findings[0].Removed; n == nil || n.By != "maintainer" || !n.Team || len(ownDecisions(t, "removed")) != 1 {
			t.Fatalf("seen %v: the writer isn't recorded once: %+v, %d decisions", seen, n, len(ownDecisions(t, "removed")))
		}
	}
}

// A removed finding the team didn't settle counts without a verifier only where it was: the same title at another
// spot is verified first, and one a verifier refuted since stays refuted.
func TestRemovedElsewhereIsVerified(t *testing.T) {
	ownEnv(t)
	rv := postedReview(t, "re1", "h1")
	rv.Findings[0].Removed = &PrismNote{By: "outsider"}
	again := func(line int) *Finding {
		_, prev := previousRuns("acme", "api", 4, "later", nil)
		f := &Finding{ID: "f1", Fingerprint: ownFP, Severity: "high", Category: "bug", Path: "a.go", Line: line, Title: "Nil map write", Confidence: 0.9}
		lines := func(string) []string { return make([]string, 300) }
		if v := gate([]*Finding{f}, GateEnv{Previous: prev, Read: lines, ReadBase: lines}, &Stats{}); (len(v) == 1) != (f.Status == "") {
			t.Fatalf("verify %d, status %q", len(v), f.Status)
		}
		return f
	}
	if f := again(4); !raisedEarlier(f) {
		t.Fatalf("the same spot: %+v", f)
	}
	if f := again(200); f.Status != "" {
		t.Fatalf("another spot isn't verified: %+v", f)
	}
	rv.Findings[0].Removed.Team = true
	if f := again(200); f.Status != "skipped" || !prismSetAside(f) {
		t.Fatalf("the team's deletion: %+v", f)
	}
	rv.Findings[0].Removed.Team, rv.Findings[0].Status, rv.Findings[0].Outcome = false, "refuted", "" // a later review's copy
	if f := again(4); f.Status != "skipped" || raisedEarlier(f) {
		t.Fatalf("refuted since: %+v", f)
	}
}

// The comment is gone and the poll hasn't recorded it: an admin's bypass as accepted settles the finding found again.
func TestAdminBypassSettlesBeforePoll(t *testing.T) {
	ownEnv(t)
	old := replyToThread
	t.Cleanup(func() { replyToThread = old })
	replyToThread = func(string, string, int, int64, string) error { return nil }
	postedReview(t, "ab1", "h1").Findings[0].Thread = &ThreadInfo{Comment: 351, State: "open"}
	later := &Review{ID: "ab2", Status: "done", seq: reviewSeq.Add(1), CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 4, HeadSHA: "h2"},
		Findings: []*Finding{{ID: "f1", Fingerprint: ownFP, Status: "skipped", VerifierReason: postedReason + "ab1.", Severity: "high", Category: "bug", Path: "a.go", Line: 3, Title: "Nil map write"}}}
	putReview(t, later)
	if state, _ := statusOf(later, true, settledEarlier(later)); state != "failure" {
		t.Fatal(state)
	}
	if _, _, _, _, err := bypassFinding(later, "f1", "accepted", "", "ana", true); err != nil {
		t.Fatal(err)
	}
	if state, desc := statusOf(later, true, settledEarlier(later)); state != "success" {
		t.Fatalf("%s (%s) after an admin's bypass", state, desc)
	}
}
