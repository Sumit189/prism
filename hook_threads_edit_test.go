package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// teGH stands in for GitHub and the model for one pull request, acme/api#7: its review threads, the replies
// prism posts, the comments it edits, the threads it resolves and the commit statuses it sets.
type teGH struct {
	mu        sync.Mutex
	threads   []ghThread
	fetchErr  error
	patchErr  error
	answer    string // the model's JSON answer
	replies   []string
	edits     map[int64]string
	patches   int
	resolved  []string
	statuses  []string
	watched   int
	modelRuns int
}

func teEnv(t *testing.T) *teGH {
	t.Helper()
	hookEnv(t)
	noAsking(t)
	g := &teGH{edits: map[int64]string{}}
	oldHead, oldRun, oldReply, oldResolve, oldWrite, oldLogin, oldFetch, oldPatch, oldDeb, oldWatch, oldStatus :=
		prHead, runModel, replyToThread, resolveThread, canWrite, prismLogin, fetchThreads, patchComment, editDebounce, watchHook, setStatus
	t.Cleanup(func() {
		prHead, runModel, replyToThread, resolveThread, canWrite, prismLogin, fetchThreads, patchComment, editDebounce, watchHook, setStatus =
			oldHead, oldRun, oldReply, oldResolve, oldWrite, oldLogin, oldFetch, oldPatch, oldDeb, oldWatch, oldStatus
	})
	editDebounce = 0
	prHead = func(string, string, int, string) (string, error) { return t.TempDir(), nil }
	prismLogin = func() string { return "prism-bot" }
	canWrite = func(_, _, login string) (bool, error) { return login == "dev" || login == "maintainer", nil }
	runModel = func(_ context.Context, _ ModelRun, out any) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.modelRuns++
		return json.Unmarshal([]byte(g.answer), out)
	}
	replyToThread = func(_, _ string, _ int, _ int64, body string) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.replies = append(g.replies, body)
		return nil
	}
	resolveThread = func(id string) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.resolved = append(g.resolved, id)
		return nil
	}
	fetchThreads = func(string, string, int) (prThreads, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.fetchErr != nil {
			return prThreads{}, g.fetchErr
		}
		return prThreads{State: "OPEN", HeadSHA: "h1", Threads: g.threads}, nil
	}
	patchComment = func(_, _, _ string, id int64, body string) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.patches++
		if g.patchErr != nil {
			return g.patchErr
		}
		g.edits[id] = body
		return nil
	}
	watchHook = func(string, ghHook) string { g.mu.Lock(); defer g.mu.Unlock(); g.watched++; return "watching" }
	setStatus = func(_, _, _, state, desc, _ string) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.statuses = append(g.statuses, state+" "+desc)
		return nil
	}
	return g
}

// editThread is prism's thread on finding fp: its comment (id top), then the comments given.
func teThread(fp string, top int64, cs ...ghThreadComment) ghThread {
	th := thread(fp, false, false)
	th.ID, th.Comments.Nodes[0].DatabaseID, th.Comments.Nodes[0].CreatedAt = "T"+fp[:1], top, "2026-01-01T00:00:00Z"
	th.Comments.Nodes = append(th.Comments.Nodes, cs...)
	return th
}

func teComment(id int64, login, body, created string) ghThreadComment {
	c := ghThreadComment{DatabaseID: id, Body: body, CreatedAt: created}
	c.Author.Login = login
	return c
}

func teReview(t *testing.T, fs ...*Finding) *Review {
	t.Helper()
	rv := &Review{ID: "te1", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 7, HeadSHA: "h1"}, Findings: fs}
	putReview(t, rv)
	return rv
}

func teTalk(rv *Review, i int) Talk {
	rv.mu.Lock()
	defer rv.mu.Unlock()
	if rv.Findings[i].Talk == nil {
		return Talk{}
	}
	return *rv.Findings[i].Talk
}

func teCommentEvent(action string, id, inReplyTo int64, author, sender, body, created, updated string) ghHook {
	var h ghHook
	b, _ := json.Marshal(map[string]any{"action": action, "repository": map[string]any{"full_name": "acme/api"},
		"pull_request": map[string]any{"number": 7, "state": "open", "head": map[string]any{"sha": "h1"}, "base": map[string]any{"ref": "main"}},
		"comment": map[string]any{"id": id, "in_reply_to_id": inReplyTo, "body": body, "user": map[string]any{"login": author, "type": "User"},
			"created_at": created, "updated_at": updated},
		"sender": map[string]any{"login": sender, "type": "User"}})
	json.Unmarshal(b, &h)
	return h
}

const teMarkerA = "\n\n<!-- prism:reply fp=aaaaaaaaaaaa -->"

// An edited reply is new input: prism checks again and edits the answer it gave (no new comment, and it isn't a
// new answer against the limit); the same edit is handled once; a reply it hadn't answered gets one new reply.
func TestThreadReplyEditReanswers(t *testing.T) {
	g := teEnv(t)
	f := &Finding{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Path: "a.js", Line: 3, Category: "bug", Severity: "medium", Outcome: "disputed", Title: "Null user",
		Thread: &ThreadInfo{Comment: 101, Node: "Ta"},
		Talk:   &Talk{HandledAt: "2026-01-02T00:00:00Z", HandledID: 201, Replies: maxReplies, Verdict: "stand"}}
	rv := teReview(t, f)
	reply := teComment(201, "dev", "this can't be null: the middleware loads it", "2026-01-02T00:00:00Z")
	reply.EditedAt = "2026-01-03T00:00:00Z"
	th := teThread("aaaaaaaaaaaa", 101, reply, teComment(301, "prism-bot", "It can: the middleware skips /health."+teMarkerA, "2026-01-02T01:00:00Z"))
	g.threads = []ghThread{th}

	if k := threadJobsFor(f, th, "OPEN", "h1", "prism-bot"); strings.Join(k, ",") != "reply" {
		t.Fatalf("an edited reply isn't new input (past the reply limit too): %v", k)
	}
	g.answer = `{"verdict":"stand","reply":"Still a problem: /health skips the middleware, so the user is null there.","lesson":""}`
	if err := runJob(threadJob{Me: "prism-bot", Review: "te1", FP: "aaaaaaaaaaaa", Kind: "reply", Owner: "acme", Name: "api", Num: 7, Head: "h1", Thread: th}); err != nil {
		t.Fatal(err)
	}
	if len(g.replies) != 0 {
		t.Fatalf("a new comment instead of an edit: %q", g.replies)
	}
	if b := g.edits[301]; !strings.Contains(b, "Still a problem") || !strings.Contains(b, replyEditedNote) || !strings.Contains(b, "prism:reply fp=aaaaaaaaaaaa") {
		t.Fatalf("prism's answer: %q", b)
	}
	tk := teTalk(rv, 0)
	if tk.Replies != maxReplies || tk.HandledEdit != reply.EditedAt || tk.HandledID != 201 || tk.EditAnswers != 1 {
		t.Fatalf("talk after the edit: %+v", tk)
	}
	// edits have their own limit: editing a reply over and over runs the model at most maxReplies times
	edited := *f
	edited.Talk = &Talk{HandledAt: f.Talk.HandledAt, HandledID: 201, Replies: maxReplies, EditAnswers: maxReplies}
	if k := threadJobsFor(&edited, th, "OPEN", "h1", "prism-bot"); len(k) != 0 {
		t.Fatalf("an edit past its limit: %v", k)
	}
	// the same edit again (a redelivery, the next watch pass): nothing to do
	rv.mu.Lock()
	again := threadJobsFor(rv.Findings[0], th, "OPEN", "h1", "prism-bot")
	rv.mu.Unlock()
	if len(again) != 0 {
		t.Fatalf("the same edit handled twice: %v", again)
	}

	// a reply prism looked at but didn't answer (verdict none), then edited: one new reply
	f2 := &Finding{ID: "f2", Fingerprint: "bbbbbbbbbbbb", Path: "b.js", Line: 9, Category: "bug", Severity: "medium", Outcome: "disputed", Title: "Race",
		Thread: &ThreadInfo{Comment: 102, Node: "Tb"}, Talk: &Talk{HandledAt: "2026-01-02T00:00:00Z", HandledID: 202, Replies: 1, Verdict: "none"}}
	rv.mu.Lock()
	rv.Findings = append(rv.Findings, f2)
	rv.mu.Unlock()
	r2 := teComment(202, "dev", "ok", "2026-01-02T00:00:00Z")
	r2.EditedAt = "2026-01-03T00:00:00Z"
	th2 := teThread("bbbbbbbbbbbb", 102, r2)
	g.threads = []ghThread{th, th2}
	g.answer = `{"verdict":"stand","reply":"The lock is taken after the read, so two writers can both pass.","lesson":""}`
	if err := runJob(threadJob{Me: "prism-bot", Review: "te1", FP: "bbbbbbbbbbbb", Kind: "reply", Owner: "acme", Name: "api", Num: 7, Head: "h1", Thread: th2}); err != nil {
		t.Fatal(err)
	}
	if len(g.replies) != 1 || !strings.Contains(g.replies[0], "two writers") {
		t.Fatalf("an unanswered edited reply: %q", g.replies)
	}
	if tk := teTalk(rv, 1); tk.Replies != 2 {
		t.Fatalf("a new answer counts: %+v", tk)
	}
}

// A lesson read from a reply that is later edited is read again: held for the merge, it is replaced; already a rule,
// it becomes a proposal for an admin and the rule stays. A redelivered edit, prism's own edit and an edit by someone
// without write access change nothing.
func TestThreadReplyEditRelearns(t *testing.T) {
	g := teEnv(t)
	fa := &Finding{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Path: "a.js", Line: 3, Category: "bug", Severity: "medium", Outcome: "conceded", Title: "Null user",
		Thread: &ThreadInfo{Comment: 101, Node: "Ta"}}
	if got, err := holdLesson("acme", "api", 7, "te1", fa, "Old lesson about loadUser", "dev", false); err != nil || got != "held" {
		t.Fatalf("hold: %s %v", got, err)
	}
	fa.Talk = &Talk{HandledAt: "2026-01-02T00:00:00Z", HandledID: 201, Lesson: "Old lesson about loadUser", LessonBy: "dev", Learned: "held", LessonFrom: []int64{201}, Resolved: true}
	fb := &Finding{ID: "f2", Fingerprint: "bbbbbbbbbbbb", Path: "b.js", Line: 9, Category: "bug", Severity: "medium", Outcome: "conceded", Title: "Race",
		Thread: &ThreadInfo{Comment: 102, Node: "Tb"}}
	if err := addLearning("acme", "api", "Writes in cache.js are single-threaded", "test", fb); err != nil {
		t.Fatal(err)
	}
	fb.Talk = &Talk{HandledAt: "2026-01-02T00:00:00Z", HandledID: 202, Lesson: "Writes in cache.js are single-threaded", LessonBy: "dev", Learned: "rule", LessonFrom: []int64{202}, Resolved: true}
	rv := teReview(t, fa, fb)
	g.threads = []ghThread{
		teThread("aaaaaaaaaaaa", 101, teComment(201, "dev", "loadUser runs first, always", "2026-01-02T00:00:00Z")),
		teThread("bbbbbbbbbbbb", 102, teComment(202, "dev", "cache.js runs on one goroutine", "2026-01-02T00:00:00Z")),
	}

	// someone without write access edits a reply: the lesson stays
	if _, msg := handleGitHubEvent("pull_request_review_comment", teCommentEvent("edited", 201, 101, "outsider", "outsider", "x", "2026-01-02T00:00:00Z", "2026-01-03T00:00:00Z")); !strings.Contains(msg, "prism checks it again") {
		t.Fatalf("an outsider's edit: %s", msg)
	}
	if tk := teTalk(rv, 0); tk.Relearn != "" {
		t.Fatalf("an outsider's edit re-read a writer's lesson: %+v", tk)
	}
	// prism's own edit of a reply (on a shared account): the router never lets it through
	if _, msg := handleGitHubEvent("pull_request_review_comment", teCommentEvent("edited", 201, 101, "dev", "prism-bot", "x", "2026-01-02T00:00:00Z", "2026-01-03T00:00:01Z")); !strings.Contains(msg, "prism's own change") {
		t.Fatalf("prism's own edit: %s", msg)
	}

	edit := teCommentEvent("edited", 201, 101, "dev", "dev", "loadUser runs first, except on /health", "2026-01-02T00:00:00Z", "2026-01-04T00:00:00Z")
	if code, msg := handleGitHubEvent("pull_request_review_comment", edit); code != 200 || !strings.Contains(msg, "prism checks it again") || !strings.Contains(msg, "watching") {
		t.Fatalf("edit: %d %s", code, msg)
	}
	if tk := teTalk(rv, 0); tk.Relearn != "edited" {
		t.Fatalf("the lesson isn't read again: %+v", tk)
	}
	rv.mu.Lock()
	kinds := threadJobsFor(rv.Findings[0], g.threads[0], "OPEN", "h1", "prism-bot")
	rv.mu.Unlock()
	if strings.Join(kinds, ",") != "relearn" {
		t.Fatalf("jobs: %v", kinds)
	}
	g.answer = `{"verdict":"none","reply":"","lesson":"loadUser runs before every controller except the /health route"}`
	if err := runJob(threadJob{Me: "prism-bot", Review: "te1", FP: "aaaaaaaaaaaa", Kind: "relearn", Owner: "acme", Name: "api", Num: 7, Head: "h1", Thread: g.threads[0]}); err != nil {
		t.Fatal(err)
	}
	tk := teTalk(rv, 0)
	if tk.Relearn != "" || tk.Learned != "held" || !strings.Contains(tk.Lesson, "except the /health route") {
		t.Fatalf("talk after reading it again: %+v", tk)
	}
	var held []string
	for _, h := range updateHeld(`SELECT id, kind, body FROM held_learning WHERE repo = 'acme/api' AND number = 7 AND status = 'held'`) {
		held = append(held, string(h.Body))
	}
	if len(held) != 1 || !strings.Contains(held[0], "except the /health route") {
		t.Fatalf("held lessons: %v", held)
	}
	if len(g.replies) != 0 || len(g.edits) != 0 {
		t.Fatalf("reading a lesson again said something on the pull request: %q %v", g.replies, g.edits)
	}
	// the same edit delivered again (a new delivery id, or the organization's webhook): handled once
	handleGitHubEvent("pull_request_review_comment", edit)
	if tk := teTalk(rv, 0); tk.Relearn != "" {
		t.Fatalf("a redelivery read the lesson again: %+v", tk)
	}

	// a rule's reply edited: a proposal to reword it, and the rule stays as it is
	rules := rulesOf("acme", "api")
	handleGitHubEvent("pull_request_review_comment", teCommentEvent("edited", 202, 102, "dev", "dev", "cache.js runs on one goroutine, except the flusher", "2026-01-02T00:00:00Z", "2026-01-04T00:00:00Z"))
	g.answer = `{"verdict":"none","reply":"","lesson":"Writes in cache.js are single-threaded, except the flusher"}`
	if err := runJob(threadJob{Me: "prism-bot", Review: "te1", FP: "bbbbbbbbbbbb", Kind: "relearn", Owner: "acme", Name: "api", Num: 7, Head: "h1", Thread: g.threads[1]}); err != nil {
		t.Fatal(err)
	}
	if rulesOf("acme", "api") != rules {
		t.Fatalf("a rule changed without an admin: %q", rulesOf("acme", "api"))
	}
	chat := loadLearnChat("acme", "api")
	if len(chat) != 1 || chat[0].Proposal == nil || chat[0].Proposal.Changes[0].Op != "edit" ||
		chat[0].Proposal.Changes[0].Old != "Writes in cache.js are single-threaded" || !strings.Contains(chat[0].Proposal.Changes[0].Text, "except the flusher") {
		t.Fatalf("proposal: %+v", chat)
	}
	if tk := teTalk(rv, 1); tk.Learned != "rule" || tk.Relearn != "" {
		t.Fatalf("talk of the rule: %+v", tk)
	}
}

// A deleted reply: the pending lesson that came only from it is dropped, a rule from it becomes a proposal to remove
// it, and prism's answer is edited down to one line. Redelivered: once. GitHub failing: recovery.go tries again.
func TestThreadReplyDeleted(t *testing.T) {
	g := teEnv(t)
	fa := &Finding{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Path: "a.js", Line: 3, Category: "bug", Severity: "medium", Outcome: "disputed", Title: "Null user",
		Thread: &ThreadInfo{Comment: 101, Node: "Ta"}}
	if _, err := holdLesson("acme", "api", 7, "te1", fa, "loadUser runs first", "dev", false); err != nil {
		t.Fatal(err)
	}
	fa.Talk = &Talk{HandledAt: "2026-01-02T00:00:00Z", HandledID: 201, Replies: 1, Lesson: "loadUser runs first", LessonBy: "dev", Learned: "held", LessonFrom: []int64{201}}
	fb := &Finding{ID: "f2", Fingerprint: "bbbbbbbbbbbb", Path: "b.js", Line: 9, Category: "bug", Severity: "medium", Outcome: "conceded", Title: "Race",
		Thread: &ThreadInfo{Comment: 102, Node: "Tb"}}
	addLearning("acme", "api", "Writes in cache.js are single-threaded", "test", fb)
	fb.Talk = &Talk{HandledID: 202, Lesson: "Writes in cache.js are single-threaded", LessonBy: "dev", Learned: "rule", LessonFrom: []int64{202}}
	rv := teReview(t, fa, fb)
	// GitHub no longer lists the deleted reply; prism's answer to it follows where it was
	g.threads = []ghThread{
		teThread("aaaaaaaaaaaa", 101, teComment(301, "prism-bot", "It can be null on /health."+teMarkerA, "2026-01-02T01:00:00Z")),
		teThread("bbbbbbbbbbbb", 102),
	}
	del := teCommentEvent("deleted", 201, 101, "dev", "dev", "loadUser runs first", "2026-01-02T00:00:00Z", "2026-01-02T00:00:00Z")

	// GitHub fails reading the thread: a 503, so the stored delivery is processed again (recovery.go)
	g.fetchErr = &APIError{Status: 502, Msg: "bad gateway"}
	if code, msg := handleGitHubEvent("pull_request_review_comment", del); code != 503 || !strings.Contains(msg, "tries again") {
		t.Fatalf("GitHub failing: %d %s", code, msg)
	}
	if tk := teTalk(rv, 0); tk.Learned != "dropped" {
		t.Fatalf("the lesson from the deleted reply: %+v", tk)
	}
	g.fetchErr = nil
	code, msg := handleGitHubEvent("pull_request_review_comment", del)
	if code != 200 || !strings.Contains(msg, "answer now says") {
		t.Fatalf("deleted: %d %s", code, msg)
	}
	if b := g.edits[301]; !strings.Contains(b, replyDeletedNote) || strings.Contains(b, "/health") || !strings.Contains(b, "prism:reply fp=aaaaaaaaaaaa") {
		t.Fatalf("prism's answer: %q", b)
	}
	if n := heldLessons("acme", "api", 7); n != 0 {
		t.Fatalf("held lessons left: %d", n)
	}
	// delivered again: nothing more
	patches := g.patches
	if _, msg := handleGitHubEvent("pull_request_review_comment", del); !strings.Contains(msg, "already handled") || g.patches != patches {
		t.Fatalf("redelivery: %s (%d edits)", msg, g.patches-patches)
	}

	// the rule's reply deleted: a proposal to remove the rule, and nothing else changes. Editing the answer fails on
	// GitHub: the edit is work recovery.go retries.
	rules := rulesOf("acme", "api")
	g.threads[1] = teThread("bbbbbbbbbbbb", 102, teComment(302, "prism-bot", "Agreed."+"\n\n<!-- prism:reply fp=bbbbbbbbbbbb -->", "2026-01-02T01:00:00Z"))
	g.patchErr = &APIError{Status: 502, Msg: "bad gateway"}
	code, msg = handleGitHubEvent("pull_request_review_comment", teCommentEvent("deleted", 202, 102, "dev", "", "x", "2026-01-02T00:00:00Z", ""))
	if code != 200 || !strings.Contains(msg, "tries again") {
		t.Fatalf("a failed edit: %d %s", code, msg)
	}
	if w, ok := getWork(workID("edit", editTarget("acme", "api", kindReviewComment, 302))); !ok || w.Status != "retrying" {
		t.Fatalf("edit work: %+v %v", w, ok)
	}
	if rulesOf("acme", "api") != rules {
		t.Fatal("a rule was removed without an admin")
	}
	chat := loadLearnChat("acme", "api")
	if len(chat) != 1 || chat[0].Proposal == nil || chat[0].Proposal.Changes[0].Op != "remove" || chat[0].Proposal.Changes[0].Old != "Writes in cache.js are single-threaded" {
		t.Fatalf("proposal: %+v", chat)
	}
}

// prism answered in the same second as the reply (GitHub's times are to the second): the deleted reply's answer is
// still found and edited down, and an earlier comment in that second is left alone.
func TestThreadReplyDeletedSameSecond(t *testing.T) {
	g := teEnv(t)
	at := "2026-01-02T00:00:00Z"
	f := &Finding{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Path: "a.js", Line: 3, Category: "bug", Severity: "medium", Outcome: "conceded", Title: "Null user",
		Thread: &ThreadInfo{Comment: 101, Node: "Ta"}, Talk: &Talk{HandledAt: at, HandledID: 202, Replies: 2, Verdict: "agree"}}
	teReview(t, f)
	g.threads = []ghThread{teThread("aaaaaaaaaaaa", 101,
		teComment(200, "prism-bot", "First answer."+teMarkerA, at),
		teComment(301, "prism-bot", "Agreed, thanks."+teMarkerA, at))}
	code, msg := handleGitHubEvent("pull_request_review_comment", teCommentEvent("deleted", 202, 101, "dev", "dev", "agree", at, at))
	if code != 200 || !strings.Contains(msg, "answer now says") {
		t.Fatalf("deleted: %d %s", code, msg)
	}
	if _, ok := g.edits[200]; ok || !strings.Contains(g.edits[301], replyDeletedNote) {
		t.Fatalf("edits: %v", g.edits)
	}
}

// A person unresolves a thread prism resolved: the finding is open again, the concession and its lesson are taken
// back, the commit status counts it again, and prism doesn't resolve it again on its own until the code changes.
func TestThreadUnresolvedReopens(t *testing.T) {
	g := teEnv(t)
	updateSettings(func(s *Settings) { s.Repos[0].Gate = true })
	fa := &Finding{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Path: "a.js", Line: 3, Category: "bug", Severity: "high", Status: "verified", Outcome: "conceded", Title: "Null user",
		Thread: &ThreadInfo{State: "resolved", By: "prism-bot", ByPrism: true, Comment: 101, Node: "Ta"}}
	if _, err := holdLesson("acme", "api", 7, "te1", fa, "loadUser runs first", "dev", false); err != nil {
		t.Fatal(err)
	}
	fa.Talk = &Talk{HandledAt: "2026-01-02T00:00:00Z", HandledID: 201, Replies: 1, Verdict: "agree", Resolved: true, AgreedWriter: true,
		Lesson: "loadUser runs first", LessonBy: "dev", Learned: "held", LessonFrom: []int64{201}}
	rv := teReview(t, fa)
	// a later review found the same problem again: the gate counts it unless the team settled it
	later := &Review{ID: "te2", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 7, HeadSHA: "h1"},
		Findings: []*Finding{{ID: "g1", Fingerprint: "aaaaaaaaaaaa", Severity: "high", Category: "bug", Status: "skipped", VerifierReason: alreadyRaised}}}
	putReview(t, later)
	if !teamSettled(fa) {
		t.Fatal("setup: the concession should settle it")
	}
	unresolve := func(sender string) (int, string) {
		var h ghHook
		b, _ := json.Marshal(map[string]any{"action": "unresolved", "repository": map[string]any{"full_name": "acme/api"},
			"pull_request": map[string]any{"number": 7, "state": "open", "head": map[string]any{"sha": "h1"}, "base": map[string]any{"ref": "main"}},
			"thread":       map[string]any{"node_id": "Ta", "comments": []map[string]any{{"id": 101, "body": "x"}}}, "sender": map[string]any{"login": sender, "type": "User"}})
		json.Unmarshal(b, &h)
		return handleGitHubEvent("pull_request_review_thread", h)
	}
	// prism unresolving (its own change) does nothing
	unresolve("prism-bot")
	if tk := teTalk(rv, 0); !tk.Resolved {
		t.Fatalf("prism's own change counted: %+v", tk)
	}

	code, msg := unresolve("dev")
	if code != 200 || !strings.Contains(msg, "1 of prism's resolutions undone") {
		t.Fatalf("unresolved: %d %s", code, msg)
	}
	tk := teTalk(rv, 0)
	if tk.Resolved || tk.AgreedWriter || tk.NoResolveAt != "h1" || tk.Lesson != "" || tk.Learned != "" {
		t.Fatalf("talk: %+v", tk)
	}
	rv.mu.Lock()
	out, state := rv.Findings[0].Outcome, rv.Findings[0].Thread.State
	settled := teamSettled(rv.Findings[0])
	rv.mu.Unlock()
	if out != "posted" || state != "open" || settled {
		t.Fatalf("the finding isn't open again: %s %s %v", out, state, settled)
	}
	if heldLessons("acme", "api", 7) != 0 {
		t.Fatal("the lesson from the taken-back agreement is still held")
	}
	if ds := latestDecisions(loadDecisions("acme/api", time.Time{})); len(ds) != 1 || ds[0].Outcome != "posted" || ds[0].Source != "unresolved" || ds[0].By != "dev" {
		t.Fatalf("decisions: %+v", ds)
	}
	if len(g.statuses) != 1 || !strings.HasPrefix(g.statuses[0], "failure") || !strings.Contains(g.statuses[0], "still open") {
		t.Fatalf("commit status: %v", g.statuses)
	}
	// delivered again: nothing more
	if _, msg := unresolve("dev"); !strings.Contains(msg, "no resolution of prism's to undo") || len(loadDecisions("acme/api", time.Time{})) != 1 {
		t.Fatalf("redelivery: %s", msg)
	}

	// prism agrees again on the same head: it answers, but leaves the thread open; on a new head it may resolve it
	th := teThread("aaaaaaaaaaaa", 101, teComment(201, "dev", "loadUser runs first", "2026-01-02T00:00:00Z"),
		teComment(203, "dev", "really, it does", "2026-01-05T00:00:00Z"))
	g.threads = []ghThread{th}
	g.answer = `{"verdict":"agree","reply":"Right, loadUser runs first here.","lesson":""}`
	if err := runJob(threadJob{Me: "prism-bot", Review: "te1", FP: "aaaaaaaaaaaa", Kind: "reply", Owner: "acme", Name: "api", Num: 7, Head: "h1", Thread: th}); err != nil {
		t.Fatal(err)
	}
	if len(g.resolved) != 0 || len(g.replies) != 1 {
		t.Fatalf("resolved again on the same head: %v %q", g.resolved, g.replies)
	}
	if tk := teTalk(rv, 0); tk.NoResolveAt != "h1" {
		t.Fatalf("the reopening was forgotten: %+v", tk)
	}
	th.Comments.Nodes = append(th.Comments.Nodes, teComment(204, "dev", "pushed a guard too", "2026-01-06T00:00:00Z"))
	if err := runJob(threadJob{Me: "prism-bot", Review: "te1", FP: "aaaaaaaaaaaa", Kind: "reply", Owner: "acme", Name: "api", Num: 7, Head: "h2", Thread: th}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(g.resolved, ",") != "Ta" {
		t.Fatalf("not resolved after the code changed: %v", g.resolved)
	}
}

// A kept reply edit whose retry still can't read the editor's write access stays retrying: the retry's run must not
// mark it done (it used to re-keep the edit and then have runWork mark that same row done, losing it).
func TestThreadReplyEditRetryStaysUndecided(t *testing.T) {
	teEnv(t)
	fa := &Finding{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Path: "a.js", Line: 3, Category: "bug", Severity: "medium", Outcome: "conceded", Title: "Null user",
		Thread: &ThreadInfo{Comment: 101, Node: "Ta"},
		Talk:   &Talk{HandledAt: "2026-01-02T00:00:00Z", HandledID: 201, Lesson: "Old lesson about loadUser", LessonBy: "dev", Learned: "held", LessonFrom: []int64{201}, Resolved: true}}
	rv := teReview(t, fa)
	old := canWrite
	t.Cleanup(func() { canWrite = old })
	canWrite = func(string, string, string) (bool, error) { return false, &APIError{Status: 502, Msg: "Bad Gateway"} }
	h := teCommentEvent("edited", 201, 101, "dev", "dev", "loadUser runs first, except on /health", "2026-01-02T00:00:00Z", "2026-01-04T00:00:00Z")
	handleGitHubEvent("pull_request_review_comment", h)
	e := &hookEvent{Event: "pull_request_review_comment", Action: h.Action, H: h, Owner: "acme", Name: "api", Num: 7}
	id := workID("hook", e.Event+":"+e.onceKind()+":"+hookObject(e)+":"+hookVersion(e))
	w, ok := getWork(id)
	if !ok || w.Status != "retrying" {
		t.Fatalf("the undecided edit wasn't kept: %v %+v", ok, w)
	}
	runWork(w) // GitHub fails again
	if w, _ := getWork(id); w.Status != "retrying" {
		t.Fatalf("a retry that still couldn't decide: %+v", w)
	}
	if tk := teTalk(rv, 0); tk.Relearn != "" {
		t.Fatalf("decided without write access: %+v", tk)
	}
	canWrite = func(_, _, login string) (bool, error) { return login == "dev", nil }
	w, _ = getWork(id)
	runWork(w)
	if w, _ := getWork(id); w.Status != "done" {
		t.Fatalf("after GitHub answered: %+v", w)
	}
	if tk := teTalk(rv, 0); tk.Relearn != "edited" {
		t.Fatalf("the lesson isn't read again: %+v", tk)
	}
}
