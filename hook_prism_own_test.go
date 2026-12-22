package main

import (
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
