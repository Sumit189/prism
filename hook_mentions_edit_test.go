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

// answerGH stands in for GitHub's comment endpoints: posts get ids from 900 up, edits are recorded, and edits can be
// made to fail.
type answerGH struct {
	mu      sync.Mutex
	next    int64
	posts   []string // "POST <path> <body>"
	patches []string // "PATCH <path> <body>"
	status  int      // for PATCH
}

func (g *answerGH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Body string `json:"body"`
	}
	b, _ := io.ReadAll(r.Body)
	json.Unmarshal(b, &in)
	g.mu.Lock()
	defer g.mu.Unlock()
	switch r.Method {
	case "POST":
		g.next++
		g.posts = append(g.posts, r.URL.Path+" "+in.Body)
		fmt.Fprintf(w, `{"id":%d}`, 900+g.next-1)
	case "PATCH":
		g.patches = append(g.patches, r.URL.Path+" "+in.Body)
		if g.status != 0 && g.status != 200 {
			w.WriteHeader(g.status)
			fmt.Fprint(w, `{"message":"down"}`)
			return
		}
		fmt.Fprint(w, `{}`)
	default:
		w.WriteHeader(404)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

// realPostIssueComment is the real post (tests stub postIssueComment in TestMain, after this is read).
var realPostIssueComment = postIssueComment

func (g *answerGH) counts() (posts, patches int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.posts), len(g.patches)
}

func (g *answerGH) lastPatch() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.patches) == 0 {
		return ""
	}
	return g.patches[len(g.patches)-1]
}

// editEnv: mentionEnv (acme/api, prism-bot, maintainer can write), edits acted on at once, GitHub stood in for.
func editEnv(t *testing.T) (*mentionCapture, *answerGH) {
	t.Helper()
	c, _ := mentionEnv(t)
	g := &answerGH{}
	srv := httptest.NewServer(g)
	oldBase, oldD := ghAPIBase, editDebounce
	oldP := postIssueComment
	ghAPIBase, editDebounce, postIssueComment = srv.URL+"/", 0, realPostIssueComment
	t.Cleanup(func() { srv.Close(); ghAPIBase, editDebounce, postIssueComment = oldBase, oldD, oldP })
	postedIDs.reset()
	return c, g
}

func (c *mentionCapture) jobList() []mentionJob {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]mentionJob(nil), c.jobs...)
}

// commentEvent is an issue_comment (or, with thread, a review comment in reply to 50) on #9.
func commentEvent(t *testing.T, action string, id int64, login, body, updated, sender string, thread bool) (string, ghHook) {
	t.Helper()
	cm := map[string]any{"id": id, "body": body, "user": map[string]any{"login": login, "type": "User"}, "updated_at": updated,
		"html_url": fmt.Sprintf("https://github.com/acme/api/pull/9#issuecomment-%d", id)}
	p := map[string]any{"action": action, "repository": map[string]any{"full_name": "acme/api"}, "comment": cm}
	if sender != "" {
		p["sender"] = map[string]any{"login": sender, "type": "User"}
	}
	event := "issue_comment"
	if thread {
		event = "pull_request_review_comment"
		cm["in_reply_to_id"], cm["path"], cm["line"] = 50, "a.go", 12
		p["pull_request"] = map[string]any{"number": 9, "state": "open"}
	} else {
		p["issue"] = map[string]any{"number": 9, "state": "open", "pull_request": map[string]any{"url": "x"}}
	}
	return event, hookOf(t, p)
}

func sendComment(t *testing.T, action string, id int64, login, body, updated, sender string, thread bool) (int, string) {
	t.Helper()
	ev, h := commentEvent(t, action, id, login, body, updated, sender, thread)
	return handleGitHubEvent(ev, h)
}

// An edited question: prism answers it again and replaces its answer in place (no new comment), once per edit;
// quick redeliveries and an older edit arriving late do nothing; an edit that drops the question turns the answer into
// one line; prism's own edits do nothing.
func TestQuestionEditedUpdatesAnswer(t *testing.T) {
	c, g := editEnv(t)
	if code, msg := sendComment(t, "created", 4, "maintainer", "@prism-bot where is loadUser used?", "", "maintainer", false); code != 202 {
		t.Fatalf("question: %d %s", code, msg)
	}
	jobs := c.jobList()
	if len(jobs) != 1 {
		t.Fatalf("jobs: %d", len(jobs))
	}
	// prism answers: the answer is recorded as it is posted
	if err := postMentionReply(jobs[0], "In api/users.go."); err != nil {
		t.Fatal(err)
	}
	if got := answerOf("acme", "api", 9, kindIssueComment, 4); got != 900 {
		t.Fatalf("answer on record: %d", got)
	}

	// the edit: one new job that updates the answer
	code, msg := sendComment(t, "edited", 4, "maintainer", "@prism-bot where is saveUser used?", "2026-12-01T10:00:00Z", "maintainer", false)
	if code != 202 || !strings.Contains(msg, "prism updates its answer") {
		t.Fatalf("edit: %d %s", code, msg)
	}
	jobs = c.jobList()
	if len(jobs) != 2 || !jobs[1].Edited || !strings.Contains(jobs[1].Body, "saveUser") {
		t.Fatalf("edit job: %+v", jobs)
	}
	// a redelivery (or the organization's webhook) of the same edit does nothing more
	if _, msg := sendComment(t, "edited", 4, "maintainer", "@prism-bot where is saveUser used?", "2026-12-01T10:00:00Z", "maintainer", false); !strings.Contains(msg, "already handled") || len(c.jobList()) != 2 {
		t.Fatalf("redelivery: %s", msg)
	}
	// the new answer replaces the old one
	if err := postMentionReply(jobs[1], "In api/save.go."); err != nil {
		t.Fatal(err)
	}
	posts, patches := g.counts()
	if posts != 1 || patches != 1 {
		t.Fatalf("posts %d patches %d", posts, patches)
	}
	p := g.lastPatch()
	if !strings.HasPrefix(p, "/repos/acme/api/issues/comments/900 ") || !strings.Contains(p, "In api/save.go.") ||
		!strings.Contains(p, "Updated after the question was edited") || !strings.Contains(p, "<!-- prism:mention id=4 -->") {
		t.Fatalf("patch: %s", p)
	}

	// an edit that no longer asks prism anything: the answer becomes one line
	if _, msg := sendComment(t, "edited", 4, "maintainer", "never mind, found it", "2026-12-01T10:05:00Z", "maintainer", false); !strings.Contains(msg, "no longer asks prism anything") {
		t.Fatalf("question removed: %s", msg)
	}
	if p := g.lastPatch(); !strings.Contains(p, "The question was edited and no longer asks prism anything.") || !strings.Contains(p, "prism:mention id=4") || strings.Contains(p, "save.go") {
		t.Fatalf("one line: %s", p)
	}
	// an older edit delivered late is out of date
	if _, msg := sendComment(t, "edited", 4, "maintainer", "@prism-bot old text", "2026-12-01T10:02:00Z", "maintainer", false); !strings.Contains(msg, "later change") || len(c.jobList()) != 2 {
		t.Fatalf("late edit: %s", msg)
	}
	// prism's own edit of a person's comment, and of its own answer, never trigger it
	if _, msg := sendComment(t, "edited", 4, "maintainer", "@prism-bot again?", "2026-12-01T10:09:00Z", "prism-bot", false); !strings.Contains(msg, "prism's own change") {
		t.Fatalf("prism's edit: %s", msg)
	}
	if _, msg := sendComment(t, "edited", 900, "prism-bot", "x\n\n<!-- prism:mention id=4 -->", "2026-12-01T10:09:00Z", "prism-bot", false); !strings.Contains(msg, "prism's own change") {
		t.Fatalf("prism's answer edited by prism: %s", msg)
	}
	if _, patches := g.counts(); patches != 2 || len(c.jobList()) != 2 {
		t.Fatalf("acted on its own edits: %d patches", patches)
	}
	// a comment that never talked to prism: nothing
	if _, msg := sendComment(t, "edited", 5, "maintainer", "typo fixed", "2026-12-01T10:00:00Z", "maintainer", false); !strings.Contains(msg, "nothing in it for prism") {
		t.Fatalf("unrelated edit: %s", msg)
	}
}

// Writers only, as for a new question: someone without write access, or a bot, editing a question prism answered
// changes nothing.
func TestQuestionEditedNoWriteAccess(t *testing.T) {
	c, g := editEnv(t)
	firstTimeKept(mentionKeyOf("acme", "api", 6)) // answered before they lost write access
	noteAnswer("acme", "api", 9, kindIssueComment, 950, "a\n\n<!-- prism:mention id=6 -->")
	if _, msg := sendComment(t, "edited", 6, "stranger", "@prism-bot and now?", "2026-12-01T10:00:00Z", "stranger", false); !strings.Contains(msg, "stranger has no write access") {
		t.Fatalf("no write access: %s", msg)
	}
	if _, msg := sendComment(t, "edited", 6, "ci[bot]", "@prism-bot and now?", "2026-12-01T10:01:00Z", "ci[bot]", false); !strings.Contains(msg, "is a bot") {
		t.Fatalf("bot: %s", msg)
	}
	// nor a new question added by an edit from someone without write access
	if _, msg := sendComment(t, "edited", 7, "stranger", "@prism-bot why?", "2026-12-01T10:00:00Z", "stranger", false); !strings.Contains(msg, "no write access") {
		t.Fatalf("new question by an edit: %s", msg)
	}
	if _, patches := g.counts(); patches != 0 || len(c.jobList()) != 0 {
		t.Fatalf("acted: %d patches, %d jobs", patches, len(c.jobList()))
	}
}

// A deleted question: prism's answer becomes one line, once; a failure from GitHub is edit work that recovery.go
// retries, with the one line.
func TestQuestionDeleted(t *testing.T) {
	_, g := editEnv(t)
	noteAnswer("acme", "api", 9, kindReviewComment, 960, "In a.go.\n\n<!-- prism:mention id=77 -->")
	g.status = 502
	code, msg := sendComment(t, "deleted", 77, "maintainer", "@prism-bot why?", "", "maintainer", true)
	if code != 202 || !strings.Contains(msg, "retried") {
		t.Fatalf("failed edit: %d %s", code, msg)
	}
	w, ok := getWork(workID("edit", editTarget("acme", "api", kindReviewComment, 960)))
	if !ok || w.Status != "retrying" {
		t.Fatalf("edit work: %+v", w)
	}
	g.status = 200
	if err := retryEdit(w); err != nil {
		t.Fatal(err)
	}
	if p := g.lastPatch(); !strings.HasPrefix(p, "/repos/acme/api/pulls/comments/960 ") || !strings.Contains(p, "The question was deleted.") || !strings.Contains(p, "prism:mention id=77") {
		t.Fatalf("patch: %s", p)
	}
	// redelivered, or found by the poll with no sender: acted on once
	if _, msg := sendComment(t, "deleted", 77, "maintainer", "@prism-bot why?", "", "", true); !strings.Contains(msg, "deletion already handled") {
		t.Fatalf("redelivery: %s", msg)
	}
	if _, patches := g.counts(); patches != 2 {
		t.Fatalf("patches: %d", patches)
	}
	// a deleted comment prism never answered: nothing
	if _, msg := sendComment(t, "deleted", 78, "maintainer", "lgtm", "", "", false); !strings.Contains(msg, "hadn't answered") {
		t.Fatalf("unanswered: %s", msg)
	}
}

// "@<app> review" added by an edit starts one review, once per comment ever; editing a handled command again, or
// taking it out, does nothing.
func TestEditAddsReviewCommand(t *testing.T) {
	c, g := editEnv(t)
	if _, msg := sendComment(t, "created", 20, "maintainer", "looks fine", "", "maintainer", false); !strings.Contains(msg, "no command") {
		t.Fatalf("created: %s", msg)
	}
	code, msg := sendComment(t, "edited", 20, "maintainer", "looks fine @prism-bot review", "2026-12-01T10:00:00Z", "maintainer", false)
	if code != 202 || len(*c.reviews) != 1 {
		t.Fatalf("command by an edit: %d %s (%d reviews)", code, msg, len(*c.reviews))
	}
	if _, msg := sendComment(t, "edited", 20, "maintainer", "looks fine @prism-bot review quick", "2026-12-01T10:01:00Z", "maintainer", false); !strings.Contains(msg, "already handled") {
		t.Fatalf("edited again: %s", msg)
	}
	sendComment(t, "edited", 20, "maintainer", "looks fine", "2026-12-01T10:02:00Z", "maintainer", false) // taken out
	sendComment(t, "edited", 20, "maintainer", "looks fine @prism-bot review", "2026-12-01T10:03:00Z", "maintainer", false)
	if len(*c.reviews) != 1 {
		t.Fatalf("reviews: %d", len(*c.reviews))
	}
	// a command posted as one, then edited: no second review
	sendComment(t, "created", 21, "maintainer", "@prism-bot review", "", "maintainer", false)
	sendComment(t, "edited", 21, "maintainer", "@prism-bot review deep", "2026-12-01T10:00:00Z", "maintainer", false)
	if len(*c.reviews) != 2 {
		t.Fatalf("reviews: %d", len(*c.reviews))
	}
	// a question prism answered, edited into a review command: one review, and the answer becomes one line
	firstTimeKept(mentionKeyOf("acme", "api", 23))
	noteAnswer("acme", "api", 9, kindIssueComment, 970, "a\n\n<!-- prism:mention id=23 -->")
	if code, msg := sendComment(t, "edited", 23, "maintainer", "@prism-bot review", "2026-12-01T10:00:00Z", "maintainer", false); code != 202 || len(*c.reviews) != 3 ||
		!strings.Contains(msg, "changed into a review request") {
		t.Fatalf("question into a command: %d %s", code, msg)
	}
	if p := g.lastPatch(); !strings.HasPrefix(p, "/repos/acme/api/issues/comments/970 ") {
		t.Fatalf("answer not changed: %s", p)
	}
	// someone without write access adding it by an edit starts nothing
	if _, msg := sendComment(t, "edited", 22, "stranger", "@prism-bot review", "2026-12-01T10:00:00Z", "stranger", false); !strings.Contains(msg, "no write access") || len(*c.reviews) != 3 {
		t.Fatalf("no write access: %s", msg)
	}
}

func reviewEvent(t *testing.T, action string, id int64, login, body, sender string) ghHook {
	t.Helper()
	p := map[string]any{"action": action, "repository": map[string]any{"full_name": "acme/api"}, "pull_request": map[string]any{"number": 9, "state": "open"},
		"review":  map[string]any{"id": id, "body": body, "user": map[string]any{"login": login, "type": "User"}, "html_url": fmt.Sprintf("https://github.com/acme/api/pull/9#pullrequestreview-%d", id)},
		"sender":  map[string]any{"login": sender, "type": "User"},
		"changes": map[string]any{"body": map[string]any{"from": "before"}}}
	return hookOf(t, p)
}

// A person's review body that asks prism something is answered in the conversation, once (the poll finds it too);
// its edits update that answer; a bot's, or a non-writer's, is not answered.
func TestReviewBodyQuestion(t *testing.T) {
	c, g := editEnv(t)
	code, msg := handleGitHubEvent("pull_request_review", reviewEvent(t, "submitted", 3001, "maintainer", "Looks good. @prism-bot is the retry safe?", "maintainer"))
	if code != 202 || !strings.Contains(msg, "queued") {
		t.Fatalf("review: %d %s", code, msg)
	}
	jobs := c.jobList()
	if len(jobs) != 1 || !jobs[0].Review || jobs[0].inThread() || jobs[0].CommentID != 3001 {
		t.Fatalf("job: %+v", jobs)
	}
	if eyes := c.eyesSeen(0); len(eyes) != 0 {
		t.Fatalf("eyes on a review: %v", eyes)
	}
	// the poll finds the same review: nothing more
	feedPolledReview(RepoCfg{Repo: "acme/api"}, 9, polledComment{DatabaseID: 3001, Body: "Looks good. @prism-bot is the retry safe?", Author: &polledAuthor{Login: "maintainer"}})
	if _, msg := handleGitHubEvent("pull_request_review", reviewEvent(t, "submitted", 3001, "maintainer", "Looks good. @prism-bot is the retry safe?", "maintainer")); !strings.Contains(msg, "already handled") || len(c.jobList()) != 1 {
		t.Fatalf("redelivery: %s", msg)
	}
	if err := postMentionReply(jobs[0], "Yes."); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	first := strings.Join(g.posts, "\n")
	g.mu.Unlock()
	if !strings.Contains(first, "in [this review](https://github.com/acme/api/pull/9#pullrequestreview-3001)") || answerOf("acme", "api", 9, kindIssueComment, 3001) != 900 {
		t.Fatalf("answer: %v", first)
	}
	// edited: the answer is updated in place
	code, msg = handleGitHubEvent("pull_request_review", reviewEvent(t, "edited", 3001, "maintainer", "Looks good. @prism-bot is the backoff safe?", "maintainer"))
	if code != 202 || len(c.jobList()) != 2 || !c.jobList()[1].Edited {
		t.Fatalf("edit: %d %s", code, msg)
	}
	if err := postMentionReply(c.jobList()[1], "Yes, it is capped."); err != nil {
		t.Fatal(err)
	}
	if posts, _ := g.counts(); posts != 1 || !strings.Contains(g.lastPatch(), "/repos/acme/api/issues/comments/900 ") {
		t.Fatalf("not edited in place: %d posts, %s", posts, g.lastPatch())
	}
	// a review polled without a webhook is answered the same way
	feedPolledReview(RepoCfg{Repo: "acme/api"}, 9, polledComment{DatabaseID: 3002, Body: "@prism-bot why this lock?", Author: &polledAuthor{Login: "maintainer"}})
	if jobs := c.jobList(); len(jobs) != 3 || jobs[2].CommentID != 3002 || !jobs[2].Review {
		t.Fatalf("polled review: %+v", jobs)
	}
	// not answered: a person without write access, a bot
	if _, msg := handleGitHubEvent("pull_request_review", reviewEvent(t, "submitted", 3003, "stranger", "@prism-bot why?", "stranger")); !strings.Contains(msg, "no write access") {
		t.Fatalf("stranger: %s", msg)
	}
	if _, msg := handleGitHubEvent("pull_request_review", reviewEvent(t, "submitted", 3004, "ci[bot]", "@prism-bot why?", "ci[bot]")); !strings.Contains(msg, "is a bot") {
		t.Fatalf("bot: %s", msg)
	}
	if _, msg := handleGitHubEvent("pull_request_review", reviewEvent(t, "submitted", 3005, "maintainer", "LGTM", "maintainer")); !strings.Contains(msg, "no question for prism") {
		t.Fatalf("plain review: %s", msg)
	}
	if len(c.jobList()) != 3 {
		t.Fatalf("jobs: %d", len(c.jobList()))
	}
}

// An answer to a lesson ask that is edited before the lesson is decided is read again; after the decision the
// change is recorded and, for a rule, an admin gets a proposal; the rule itself never changes.
func TestLessonAnswerEdited(t *testing.T) {
	e := askEnv(t)
	oldA, oldD := askAsync, editDebounce
	askAsync, editDebounce = func(func()) {}, 0 // a correction waits for the model: here it never runs
	t.Cleanup(func() { askAsync, editDebounce = oldA, oldD })
	mergeWith(t, fpA)
	send := func(action string, c askGHComment, updated string) string {
		body, _ := json.Marshal(map[string]any{"action": action, "repository": map[string]any{"full_name": "acme/api"},
			"pull_request": map[string]any{"number": 7, "state": "closed"}, "sender": c.User,
			"comment": map[string]any{"id": c.ID, "in_reply_to_id": c.InReplyTo, "body": c.Body, "html_url": c.HTMLURL, "author_association": c.Association, "user": c.User, "updated_at": updated}})
		_, msg := ghEvent(t, e.h, e.secret, "pull_request_review_comment", string(body))
		return msg
	}
	// a correction, waiting for the model
	c := e.gh.say(topA, "maint", "MEMBER", "Only for invoices, not refunds.")
	if msg := send("created", c, ""); !strings.Contains(msg, "recorded") {
		t.Fatalf("correction: %s", msg)
	}
	if a := asksOf(t)[0]; a.State != askAsking {
		t.Fatalf("decided too early: %+v", a)
	}
	// edited before the decision: read again, and now it drops the lesson
	c.Body = "@prism-bot drop"
	if msg := send("edited", c, "2026-12-01T10:00:00Z"); !strings.Contains(msg, "read again") {
		t.Fatalf("edit: %s", msg)
	}
	a := asksOf(t)[0]
	if a.State != askRejected || a.DecidedBy != "maint" {
		t.Fatalf("not read again: %+v", a)
	}
	for _, ev := range a.Events {
		if ev.ID == c.ID && ev.Vote == "pending" {
			t.Fatalf("the old text still counts: %+v", ev)
		}
	}
}

func TestLessonAnswerEditedAfterRule(t *testing.T) {
	e := askEnv(t)
	oldD := editDebounce
	editDebounce = 0
	t.Cleanup(func() { editDebounce = oldD })
	mergeWith(t, fpA)
	send := func(action string, c askGHComment, updated string) string {
		body, _ := json.Marshal(map[string]any{"action": action, "repository": map[string]any{"full_name": "acme/api"},
			"pull_request": map[string]any{"number": 7, "state": "closed"}, "sender": c.User,
			"comment": map[string]any{"id": c.ID, "in_reply_to_id": c.InReplyTo, "body": c.Body, "html_url": c.HTMLURL, "author_association": c.Association, "user": c.User, "updated_at": updated}})
		_, msg := ghEvent(t, e.h, e.secret, "pull_request_review_comment", string(body))
		return msg
	}
	c := e.gh.say(topA, "maint", "MEMBER", "@prism-bot keep")
	send("created", c, "")
	if a := asksOf(t)[0]; a.State != askConfirmed || a.Learned != "rule" {
		t.Fatalf("not learned: %+v", a)
	}
	rules := rulesOf("acme", "api")
	c.Body = "@prism-bot drop"
	if msg := send("edited", c, "2026-12-01T10:00:00Z"); !strings.Contains(msg, "an admin decides") {
		t.Fatalf("edit after the rule: %s", msg)
	}
	// redelivered: one proposal
	send("edited", c, "2026-12-01T10:00:00Z")
	if rulesOf("acme", "api") != rules {
		t.Fatal("the rule changed without an admin")
	}
	var props []*RuleProposal
	for _, m := range loadLearnChat("acme", "api") {
		if m.Proposal != nil && strings.HasPrefix(m.Key, "askchange:") {
			props = append(props, m.Proposal)
		}
	}
	if len(props) != 1 || props[0].Status != "pending" || props[0].Changes[0].Op != "remove" || !strings.Contains(props[0].Changes[0].Old, "Lesson 1") {
		t.Fatalf("proposal: %+v", props)
	}
	if a := asksOf(t)[0]; !strings.Contains(fmt.Sprint(a.Events), "edited after the lesson was decided") {
		t.Fatalf("not recorded: %+v", a.Events)
	}
	// the proposal applies through the learnings chat's one write path
	if _, err := applyRuleChangesAs("acme", "api", props[0].Changes, props[0].From, ruleMeta{Source: srcChat, Note: "test"}); err != nil || strings.Contains(rulesOf("acme", "api"), "Lesson 1") {
		t.Fatalf("apply: %v %q", err, rulesOf("acme", "api"))
	}
}

// With "Apply learnings automatically" and its "Also apply ... people's own rules" switch on for the repository, the
// change an edited answer asks for is applied at once, versioned as automatic and undoable; otherwise it waits.
func TestLessonAnswerEditedAutoApplied(t *testing.T) {
	e := askEnv(t)
	oldD := editDebounce
	editDebounce = 0
	t.Cleanup(func() { editDebounce = oldD })
	mergeWith(t, fpA)
	send := func(action string, c askGHComment, updated string) string {
		body, _ := json.Marshal(map[string]any{"action": action, "repository": map[string]any{"full_name": "acme/api"},
			"pull_request": map[string]any{"number": 7, "state": "closed"}, "sender": c.User,
			"comment": map[string]any{"id": c.ID, "in_reply_to_id": c.InReplyTo, "body": c.Body, "html_url": c.HTMLURL, "author_association": c.Association, "user": c.User, "updated_at": updated}})
		_, msg := ghEvent(t, e.h, e.secret, "pull_request_review_comment", string(body))
		return msg
	}
	c := e.gh.say(topA, "maint", "MEMBER", "@prism-bot keep")
	send("created", c, "")
	if !strings.Contains(rulesOf("acme", "api"), "Lesson 1") {
		t.Fatalf("not learned: %q", rulesOf("acme", "api"))
	}
	autoOn(t, true, true)
	c.Body = "@prism-bot drop"
	send("edited", c, "2026-12-01T10:00:00Z")
	send("edited", c, "2026-12-01T10:00:00Z") // redelivered: applied once
	if strings.Contains(rulesOf("acme", "api"), "Lesson 1") {
		t.Fatalf("not applied automatically: %q", rulesOf("acme", "api"))
	}
	n := 0
	for _, m := range loadLearnChat("acme", "api") {
		if m.Proposal != nil && strings.HasPrefix(m.Key, "askchange:") {
			n++
			if m.Auto == nil || m.Proposal.Status != "applied" {
				t.Fatalf("not marked applied automatically: %+v %+v", m.Auto, m.Proposal)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d proposals, want 1", n)
	}
}

// A person edited prism's answer (hook_prism_own.go keeps their text): when the question is edited, prism posts a new
// answer instead of writing over theirs, and the new answer is the one on record.
func TestQuestionEditedAfterPersonEditedAnswer(t *testing.T) {
	c, g := editEnv(t)
	sendComment(t, "created", 4, "maintainer", "@prism-bot where is loadUser used?", "", "maintainer", false)
	if err := postMentionReply(c.jobList()[0], "In api/users.go."); err != nil {
		t.Fatal(err)
	}
	if _, msg := sendComment(t, "edited", 900, "prism-bot", "Their words.\n\n<!-- prism:mention id=4 -->", "2026-12-01T09:00:00Z", "maintainer", false); !strings.Contains(msg, "edited by maintainer") {
		t.Fatalf("person's edit of the answer: %s", msg)
	}
	sendComment(t, "edited", 4, "maintainer", "@prism-bot where is saveUser used?", "2026-12-01T10:00:00Z", "maintainer", false)
	jobs := c.jobList()
	if len(jobs) != 2 || !jobs[1].Edited {
		t.Fatalf("edit job: %+v", jobs)
	}
	if err := postMentionReply(jobs[1], "In api/save.go."); err != nil {
		t.Fatal(err)
	}
	if posts, patches := g.counts(); posts != 2 || patches != 0 {
		t.Fatalf("posts %d patches %d: prism wrote over the person's text", posts, patches)
	}
	if got := answerOf("acme", "api", 9, kindIssueComment, 4); got != 901 {
		t.Fatalf("answer on record: %d", got)
	}
}

// An edit whose handling can't tell whether the person can write (GitHub fails the permission call) is not recorded
// as handled: the redelivery (or, after a debounce, the kept work) handles it once GitHub answers.
func TestEditUndecidedWriteAccessRetried(t *testing.T) {
	c, _ := editEnv(t)
	firstTimeKept(mentionKeyOf("acme", "api", 6))
	noteAnswer("acme", "api", 9, kindIssueComment, 950, "a\n\n<!-- prism:mention id=6 -->")
	old := canWrite
	t.Cleanup(func() { canWrite = old })
	canWrite = func(_, _, login string) (bool, error) { return false, &APIError{Status: 502, Msg: "Bad Gateway"} }
	if code, msg := sendComment(t, "edited", 6, "maintainer", "@prism-bot and now?", "2026-12-01T10:00:00Z", "maintainer", false); code != 503 {
		t.Fatalf("undecided: %d %s", code, msg)
	}
	canWrite = func(_, _, login string) (bool, error) { return login == "maintainer", nil }
	if code, msg := sendComment(t, "edited", 6, "maintainer", "@prism-bot and now?", "2026-12-01T10:00:00Z", "maintainer", false); code != 202 || len(c.jobList()) != 1 {
		t.Fatalf("the same edit again: %d %s (%d jobs)", code, msg, len(c.jobList()))
	}
	// a kept edit is retried at once through the router
	canWrite = func(_, _, login string) (bool, error) { return false, &APIError{Status: 502, Msg: "Bad Gateway"} }
	ev, h := commentEvent(t, "edited", 6, "maintainer", "@prism-bot and once more?", "2026-12-01T10:03:00Z", "maintainer", false)
	e := &hookEvent{Event: ev, Action: h.Action, H: h, Owner: "acme", Name: "api", Num: 9}
	keepForRetry(e, "write access can't be read right now")
	w, ok := getWork(workID("hook", ev+":"+e.onceKind()+":"+hookObject(e)+":"+hookVersion(e)))
	if !ok || retryHook(w) == nil {
		t.Fatalf("kept edit: %v %+v", ok, w)
	}
	canWrite = func(_, _, login string) (bool, error) { return login == "maintainer", nil }
	if err := retryHook(w); err != nil || len(c.jobList()) != 2 {
		t.Fatalf("kept edit retried: %v (%d jobs)", err, len(c.jobList()))
	}
}

// An ordinary edit (no question, no ask read it) never waits for askLock, which posting a lesson question holds while
// it talks to GitHub.
func TestOrdinaryEditSkipsAskLock(t *testing.T) {
	editEnv(t)
	askLock("acme", "api", 9).Lock()
	done := make(chan string, 1)
	go func() {
		_, msg := sendComment(t, "edited", 77, "maintainer", "typo fixed", "2026-12-01T10:00:00Z", "maintainer", false)
		done <- msg
	}()
	select {
	case msg := <-done:
		askLock("acme", "api", 9).Unlock()
		if !strings.Contains(msg, "nothing in it for prism") {
			t.Fatalf("edit: %s", msg)
		}
	case <-time.After(5 * time.Second):
		askLock("acme", "api", 9).Unlock()
		<-done
		t.Fatal("an ordinary edit waited for askLock")
	}
}
