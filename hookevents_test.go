package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ghActions is every action GitHub sends for the events prism subscribes to (GitHub's webhook docs): the router must
// have a row for each, handled or ignored with a reason.
var ghActions = map[string][]string{
	"ping": {""},
	"push": {""},
	"pull_request": {"assigned", "auto_merge_disabled", "auto_merge_enabled", "closed", "converted_to_draft", "demilestoned",
		"dequeued", "edited", "enqueued", "labeled", "locked", "milestoned", "opened", "ready_for_review", "reopened",
		"review_request_removed", "review_requested", "synchronize", "unassigned", "unlabeled", "unlocked"},
	"issue_comment":               {"created", "edited", "deleted"},
	"pull_request_review":         {"submitted", "edited", "dismissed"},
	"pull_request_review_comment": {"created", "edited", "deleted"},
	"pull_request_review_thread":  {"resolved", "unresolved"},
	"repository":                  {"archived", "created", "deleted", "edited", "privatized", "publicized", "renamed", "transferred", "unarchived"},
	"installation":                {"created", "deleted", "new_permissions_accepted", "suspend", "unsuspend"},
	"installation_repositories":   {"added", "removed"},
}

func TestHookTableCoversEveryAction(t *testing.T) {
	for event, acts := range ghActions {
		for _, a := range acts {
			r, ok := hookRouteOf(event, a)
			if !ok {
				t.Errorf("%s/%s: no route", event, a)
				continue
			}
			if r.run == nil && r.ignored == "" {
				t.Errorf("%s/%s: ignored without a reason", event, a)
			}
		}
	}
	for _, e := range appEvents { // every event the App subscribes to is routed
		if hookTable[e] == nil {
			t.Errorf("subscribed event %s has no routes", e)
		}
	}
}

// hookOf builds a payload the way GitHub sends it.
func hookOf(t *testing.T, payload map[string]any) ghHook {
	t.Helper()
	b, _ := json.Marshal(payload)
	var h ghHook
	if err := json.Unmarshal(b, &h); err != nil {
		t.Fatal(err)
	}
	return h
}

// Through the router, every action of a listed repository reaches its handler or says why it is ignored.
func TestRouterActions(t *testing.T) {
	c, _ := mentionEnvAs(t, "prism-bot[bot]")
	oldD := editDebounce
	editDebounce = 0 // an edit is acted on at once, not by a timer after the test
	t.Cleanup(func() { editDebounce = oldD })
	const own = "Summary\n\n<!-- prism:sticky -->"
	person := map[string]any{"login": "maintainer", "type": "User"}
	bot := map[string]any{"login": "prism-bot[bot]", "type": "Bot"}
	comment := func(by map[string]any, body string) map[string]any {
		id := 77 // GitHub never gives a person's comment and prism's the same id
		if by["type"] == "Bot" {
			id = 78
		}
		return map[string]any{"id": id, "body": body, "user": by, "updated_at": "2026-12-01T10:00:00Z"}
	}
	issue := map[string]any{"number": 9, "pull_request": map[string]any{"url": "x"}}
	pr := map[string]any{"number": 9, "state": "open", "base": map[string]any{"ref": "main"}}
	cases := []struct {
		event string
		p     map[string]any
		want  []string
		watch bool
	}{
		{"pull_request", map[string]any{"action": "labeled", "pull_request": pr}, []string{"ignored: labels"}, false},
		{"pull_request", map[string]any{"action": "edited", "pull_request": pr, "changes": map[string]any{"title": map[string]any{"from": "old"}}}, []string{"no finished review of this pull request yet"}, false},
		{"pull_request", map[string]any{"action": "converted_to_draft", "pull_request": pr}, []string{"no automatic review was waiting to start"}, false},
		{"pull_request", map[string]any{"action": "some_new_action", "pull_request": pr}, []string{"ignored: prism doesn't know"}, false},
		{"issue_comment", map[string]any{"action": "edited", "issue": issue, "comment": comment(person, "@prism-bot why?"), "sender": person}, []string{"mention from maintainer queued"}, false},
		{"issue_comment", map[string]any{"action": "deleted", "issue": issue, "comment": comment(person, "@prism-bot why?"), "sender": person}, []string{"prism hadn't answered it"}, false},
		{"issue_comment", map[string]any{"action": "edited", "issue": issue, "comment": comment(bot, own), "sender": person}, []string{"prism's summary comment edited by maintainer"}, false},
		{"issue_comment", map[string]any{"action": "deleted", "issue": issue, "comment": comment(bot, own), "sender": person}, []string{"prism's summary comment deleted by maintainer"}, false},
		{"issue_comment", map[string]any{"action": "edited", "issue": issue, "comment": comment(bot, own), "sender": bot}, []string{"prism's own change"}, false}, // loop-proof
		{"issue_comment", map[string]any{"action": "edited", "issue": map[string]any{"number": 9}, "comment": comment(person, "x"), "sender": person}, []string{"not a pull request comment"}, false},
		{"pull_request_review_comment", map[string]any{"action": "edited", "pull_request": pr, "comment": comment(person, "fixed?"), "sender": person}, []string{"no answer to it on record", "not a reply in prism's threads", "watching"}, true},
		{"pull_request_review_comment", map[string]any{"action": "deleted", "pull_request": pr, "comment": comment(person, "fixed?"), "sender": person}, []string{"prism hadn't answered it", "not a reply in prism's threads", "watching"}, true},
		{"pull_request_review_comment", map[string]any{"action": "edited", "pull_request": pr, "comment": comment(bot, "x\n\n<!-- prism:fp=abcdefabcdef -->"), "sender": person}, []string{"prism's comment edited by maintainer", "watching"}, true},
		{"pull_request_review_comment", map[string]any{"action": "deleted", "pull_request": pr, "comment": comment(bot, "x\n\n<!-- prism:fp=abcdefabcdef -->"), "sender": bot}, []string{"prism's own change", "watching"}, true},
		{"pull_request_review", map[string]any{"action": "submitted", "pull_request": pr, "review": map[string]any{"id": 5, "body": "@prism-bot is this safe?", "user": person}, "sender": person}, []string{"mention from maintainer queued"}, false},
		{"pull_request_review", map[string]any{"action": "submitted", "pull_request": pr, "review": map[string]any{"id": 6, "body": "r\n\n<!-- prism:summary -->", "user": bot}, "sender": bot}, []string{"prism's own review"}, false},
		{"pull_request_review", map[string]any{"action": "edited", "pull_request": pr, "review": map[string]any{"id": 5, "body": "b", "user": person}, "sender": person}, []string{"no answer to it on record"}, false},
		{"pull_request_review", map[string]any{"action": "edited", "pull_request": pr, "review": map[string]any{"id": 6, "body": "r\n\n<!-- prism:summary -->", "user": bot}, "sender": person}, []string{"prism's review edited by maintainer"}, false},
		{"pull_request_review", map[string]any{"action": "dismissed", "pull_request": pr, "review": map[string]any{"id": 6, "body": "r\n\n<!-- prism:summary -->", "user": bot}, "sender": person}, []string{"dismissed review"}, false},
		{"pull_request_review", map[string]any{"action": "dismissed", "pull_request": pr, "review": map[string]any{"id": 5, "body": "b", "user": person}, "sender": person}, []string{"a person's review was dismissed"}, false},
		{"pull_request_review_thread", map[string]any{"action": "unresolved", "pull_request": pr, "thread": map[string]any{"node_id": "T_1"}, "sender": person}, []string{"no resolution of prism's to undo", "watching"}, true},
		{"pull_request_review_thread", map[string]any{"action": "resolved", "pull_request": pr, "thread": map[string]any{"node_id": "T_1"}, "sender": person}, []string{"watching"}, true},
		{"repository", map[string]any{"action": "renamed", "changes": map[string]any{"repository": map[string]any{"name": map[string]any{"from": "old-api"}}}}, []string{"listed under its new name already"}, false},
		{"repository", map[string]any{"action": "created"}, []string{"ignored: a new repository"}, false},
		{"issues", map[string]any{"action": "opened"}, []string{"event issues ignored"}, false},
	}
	for _, tc := range cases {
		tc.p["repository"] = map[string]any{"full_name": "acme/api"}
		c.watched = 0
		code, msg := handleGitHubEvent(tc.event, hookOf(t, tc.p))
		for _, w := range tc.want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s/%v: %d %q, want %q", tc.event, tc.p["action"], code, msg, w)
			}
		}
		if (c.watched > 0) != tc.watch {
			t.Errorf("%s/%v: watcher called %d times", tc.event, tc.p["action"], c.watched)
		}
	}
	// a repository that isn't listed: only repository events reach their handlers (a rename names the new name)
	if _, msg := handleGitHubEvent("issue_comment", hookOf(t, map[string]any{"action": "edited", "repository": map[string]any{"full_name": "evil/x"}})); !strings.Contains(msg, "not enabled") {
		t.Errorf("unlisted: %s", msg)
	}
	if _, msg := handleGitHubEvent("repository", hookOf(t, map[string]any{"action": "transferred", "repository": map[string]any{"full_name": "newowner/api"}})); !strings.Contains(msg, "no old name in the payload") {
		t.Errorf("transferred to a new owner: %s", msg)
	}
	// prism's login unknown: it can't tell its own changes from people's, so the new handlers do nothing
	prismLogin = func() string { return "" }
	if _, msg := handleGitHubEvent("issue_comment", hookOf(t, map[string]any{"action": "edited", "repository": map[string]any{"full_name": "acme/api"}, "issue": issue, "comment": comment(person, "@prism-bot why?"), "sender": person})); !strings.Contains(msg, "prism's own change") {
		t.Errorf("login unknown: %s", msg)
	}
}

// Installations and pings need no repository; a ping isn't even read.
func TestRouterNoRepo(t *testing.T) {
	testHome(t)
	for _, ev := range []string{"installation", "installation_repositories"} {
		if code, msg := processDelivery(getSettings(), ev, []byte(`{"action":"something_new"}`)); code != 200 || msg != "installations noted" {
			t.Errorf("%s: %d %s", ev, code, msg)
		}
	}
	if code, msg := processDelivery(getSettings(), "ping", []byte(`not json`)); code != 200 || msg != "pong" {
		t.Errorf("ping: %d %s", code, msg)
	}
	if code, _ := processDelivery(getSettings(), "issue_comment", []byte(`not json`)); code != 400 {
		t.Errorf("bad JSON: %d", code)
	}
}

// Each change is acted on once: a redelivery (or the second webhook, or the poll) of the same edit is not, a later
// edit is.
func TestHandleOnce(t *testing.T) {
	testHome(t)
	person := map[string]any{"login": "maintainer"}
	edit := func(at string) *hookEvent {
		h := hookOf(t, map[string]any{"action": "edited", "repository": map[string]any{"full_name": "acme/api"}, "issue": map[string]any{"number": 3},
			"comment": map[string]any{"id": 41, "body": "b", "user": person, "updated_at": at}})
		return &hookEvent{Event: "issue_comment", Action: "edited", H: h, Owner: "acme", Name: "api", Num: 3}
	}
	if !edit("2026-12-01T10:00:00Z").once() || edit("2026-12-01T10:00:00Z").once() {
		t.Fatal("the same edit must be acted on exactly once")
	}
	if !edit("2026-12-01T10:05:00Z").once() {
		t.Fatal("a later edit is new")
	}
	if !handledOnce(kindIssueComment, "41", "2026-12-01T10:05:00Z") || handledOnce(kindIssueComment, "41", "deleted") {
		t.Fatal("handledOnce")
	}
	del := edit("")
	del.Action, del.H.Action = "deleted", "deleted"
	if hookVersion(del) != "deleted" || !del.once() || del.once() {
		t.Fatal("a deletion is acted on once")
	}
	// a review has no updated_at: its edits are told apart by what they say
	rev := func(body string) *hookEvent {
		h := hookOf(t, map[string]any{"action": "edited", "review": map[string]any{"id": 9, "body": body}, "changes": map[string]any{"body": map[string]any{"from": "x"}}})
		return &hookEvent{Event: "pull_request_review", Action: "edited", H: h, Owner: "acme", Name: "api"}
	}
	a1, a2 := rev("a"), rev("a") // two deliveries of one edit
	if hookVersion(a1) == hookVersion(rev("b")) || hookVersion(a1) != hookVersion(a2) {
		t.Fatal("review edit versions")
	}
}

func TestDebounce(t *testing.T) {
	var mu sync.Mutex
	var ran []int
	done := make(chan struct{}, 3)
	for i := range 3 {
		debounce("k", 30*time.Millisecond, func() { mu.Lock(); ran = append(ran, i); mu.Unlock(); done <- struct{}{} })
	}
	<-done
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(ran) != 1 || ran[0] != 2 {
		t.Fatalf("quick calls in a row run once, the last: %v", ran)
	}
	old := editDebounce
	editDebounce = 0 // what tests of the edit handlers set
	t.Cleanup(func() { editDebounce = old })
	n := 0
	debounce("now", editDebounce, func() { n++ })
	if n != 1 {
		t.Fatal("no wait runs at once")
	}
}

// editOwnComment PATCHes the comment on GitHub; a failure becomes edit work that recovery.go retries; a comment that
// is gone is said so, not retried.
func TestEditOwnComment(t *testing.T) {
	testHome(t)
	var mu sync.Mutex
	status := 200
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		st := status
		mu.Unlock()
		w.WriteHeader(st)
		fmt.Fprint(w, `{"message":"x"}`)
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old })

	if err := editOwnComment("acme", "api", kindReviewComment, 12, "new text"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != `PATCH /repos/acme/api/pulls/comments/12 {"body":"new text"}` {
		t.Fatalf("request: %v", got)
	}
	status = 502
	if err := editOwnComment("acme", "api", kindIssueComment, 13, "later"); err == nil {
		t.Fatal("a failed edit is an error")
	}
	w, ok := getWork(workID("edit", editTarget("acme", "api", kindIssueComment, 13)))
	if !ok || w.Status != "retrying" || w.NextAt == nil {
		t.Fatalf("failed edit work: %+v", w)
	}
	status = 200
	if err := retryEdit(w); err != nil {
		t.Fatal(err)
	}
	if last := got[len(got)-1]; last != `PATCH /repos/acme/api/issues/comments/13 {"body":"later"}` {
		t.Fatalf("retry: %s", last)
	}
	// a person edits the comment while prism's edit waits to be retried: the retry leaves their text alone
	status = 502
	if err := editOwnComment("acme", "api", kindIssueComment, 15, "prism's text"); err == nil {
		t.Fatal("a failed edit is an error")
	}
	w, _ = getWork(workID("edit", editTarget("acme", "api", kindIssueComment, 15)))
	markPersonEdited(kindIssueComment, "acme/api", 15, "")
	status = 200
	n := len(got)
	if err := retryEdit(w); err != nil || len(got) != n {
		t.Fatalf("the retry overwrote a person's edit: %v %v", err, got[n:])
	}
	status = 404
	if err := editOwnComment("acme", "api", kindIssueComment, 14, "x"); err != errCommentGone {
		t.Fatalf("gone: %v", err)
	}
	if _, ok := getWork(workID("edit", editTarget("acme", "api", kindIssueComment, 14))); ok {
		t.Fatal("a gone comment leaves no work to retry")
	}
}

// A 503 from one handler of an event outranks a 202 from another, so the event inbox retries the failed half.
func TestHookResultsGravestWins(t *testing.T) {
	cases := []struct {
		codes []int
		want  int
	}{
		{[]int{202, 503}, 503},
		{[]int{503, 202}, 503},
		{[]int{200, 202}, 202},
		{[]int{202, 400}, 400},
		{[]int{400, 502}, 502},
		{[]int{200, 200}, 200},
		{nil, 200},
	}
	for _, c := range cases {
		var r hookResults
		for _, code := range c.codes {
			r.add(code, "")
		}
		if got, _ := r.result(); got != c.want {
			t.Errorf("%v: got %d, want %d", c.codes, got, c.want)
		}
	}
}
