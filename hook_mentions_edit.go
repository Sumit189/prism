package main

// Edits and deletions of comments that talk to prism, and people's review bodies (ev-mentions): a question to prism
// edited or deleted, "@<app> review" added by an edit, an answer to a lesson ask changed, a person's review body
// asking prism something. The router (hookevents.go) calls these only for a person's change to a person's comment in
// a listed repository; prism's own changes (isOwnEdit) and prism's own comments (isOwnComment) never reach them.
//
//   - Every answer prism posts to a question is recorded as it is posted (noteAnswer: mention_answers), so prism finds
//     its answer again without asking GitHub.
//   - An edited question: quick edits in a row are one (debounce, in memory); when the comment has been quiet for
//     editDebounce, the edit is handled once (handleOnce, keyed by the comment's updated_at) and never after a later
//     change was. prism answers the question again and replaces its answer in place ("Updated after the question was
//     edited."), through the same queue and checks as a new question. An edit that no longer asks prism anything
//     turns the answer into one line. An edit that adds a question, or "@<app> review", to a comment prism never acted
//     on is a new question or review command (once per comment ever, as for a new comment); a review command already
//     handled is never started again, and taking it out does nothing.
//   - A deleted question: prism's answer becomes one line, "The question was deleted.".
//   - A question taken back (deleted, or edited so it no longer asks prism) while prism answers it: no event can stop
//     the answer, so the answering itself reads the question again (questionTakenBack): before the model runs, before
//     a change is made and pushed, before the answer is posted and right after. It asks GitHub, not the events, so it
//     holds without a webhook and after a restart.
//   - An answer to a lesson ask (asks.go) that changes: before the lesson is decided, prism forgets what it read from
//     the comment and reads it again; after, the change is recorded on the ask and, if the lesson is a rule and the
//     comment counted, an admin gets a proposal in the learnings chat. A rule is never changed here.
//   - A person's review body that asks prism something is answered in the conversation like any question; its edits
//     are handled as above. Without a webhook the mention poll (poll.go) reads review bodies as well.
//
// Edits of prism's answers go through editOwnComment: a failure is work recovery.go retries.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

// question is the comment, or review body, an event is about, as the mention code reads it.
type question struct {
	kind   string // kindIssueComment, kindReviewComment or kindReview
	id     int64
	body   string
	user   ghHookUser
	key    string // its handled_comments key as a mention (mentionKeyOf, reviewBodyKeyOf)
	answer string // the kind of prism's answer: kindReviewComment in a review thread, else kindIssueComment
	hook   ghHook // the payload as mentionHook reads it: a review's body is put where a comment would be
}

// newOf is a new value of the type p points to (ghHook's comment is a struct without a name).
func newOf[T any](_ *T) *T { return new(T) }

func questionOf(e *hookEvent) question {
	q := question{kind: e.commentKind(), answer: kindIssueComment, hook: e.H}
	if rv := e.H.Review; e.Event == "pull_request_review" && rv != nil {
		cm := newOf(e.H.Comment)
		cm.ID, cm.Body, cm.User, cm.HTMLURL = rv.ID, rv.Body, rv.User, rv.HTMLURL
		q.hook.Comment = cm
		q.key = reviewBodyKeyOf(e.Owner, e.Name, rv.ID)
	} else {
		q.key = mentionKeyOf(e.Owner, e.Name, e.H.Comment.ID)
	}
	if q.kind == kindReviewComment {
		q.answer = kindReviewComment
	}
	q.id, q.body, q.user = q.hook.Comment.ID, q.hook.Comment.Body, q.hook.Comment.User
	return q
}

// reviewBodyKeyOf is the handled_comments key of a question in a review's body: review ids are numbered apart from
// comment ids.
func reviewBodyKeyOf(owner, name string, id int64) string {
	return fmt.Sprintf("mention:%s:review-%d", repoKey(owner, name), id)
}

// ---- prism's answers, as posted ----

// noteAnswer records that prism's comment answer (of kind, on pull request num) answers the question its marker names
// (answerMarker). Called by every post of an answer (postIssueComment, replyToThread); other comments carry no such
// marker and are left out.
func noteAnswer(owner, name string, num int, kind string, answer int64, body string) {
	m := answerMarker.FindAllStringSubmatch(body, -1)
	if answer == 0 || len(m) == 0 || pool() == nil {
		return
	}
	q, err := strconv.ParseInt(m[len(m)-1][1], 10, 64)
	if err != nil || q == 0 {
		return
	}
	if err := dbExec(`INSERT INTO mention_answers (repo, number, kind, question, answer) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repo, number, kind, question) DO UPDATE SET answer = EXCLUDED.answer, at = now()`,
		repoKey(owner, name), num, kind, q, answer); err != nil {
		log.Printf("remembering prism's answer %d on %s/%s#%d: %v", answer, owner, name, num, err)
	}
}

// answerOf is prism's answer (of kind) to the question, 0 when it has none on record.
func answerOf(owner, name string, num int, kind string, question int64) int64 {
	var id int64
	if pool() == nil {
		return 0
	}
	if err := dbScan(`SELECT answer FROM mention_answers WHERE repo = $1 AND number = $2 AND kind = $3 AND question = $4`,
		[]any{repoKey(owner, name), num, kind, question}, &id); err != nil && !noRows(err) {
		log.Printf("prism's answer on %s/%s#%d: %v", owner, name, num, err)
	}
	return id
}

// editMentionAnswer replaces prism's answer to an edited question with text (postMentionReply, for a job with
// Edited). done is false when prism has no answer on record to replace: the answer is then posted as new. An answer a
// person deleted stays deleted.
func editMentionAnswer(j mentionJob, text string) (done bool, err error) {
	kind := kindIssueComment
	if j.inThread() {
		kind = kindReviewComment
	}
	ans := answerOf(j.Owner, j.Name, j.Num, kind, j.CommentID)
	if ans == 0 {
		return false, nil
	}
	if _, ok := personEdited(kind, ans); ok { // a person edited prism's answer: their text stays, a new answer is posted
		return false, nil
	}
	if err := editOwnComment(j.Owner, j.Name, kind, ans, mentionReply(text, j)); err != nil && err != errCommentGone {
		return true, fmt.Errorf("updating the answer: %w", err)
	}
	return true, nil
}

// oneLine turns prism's answer to q into one line (the question changed or is gone), keeping its marker.
func oneLine(e *hookEvent, q question, text string) (int, string) {
	return oneLineOf(e, q, answerOf(e.Owner, e.Name, e.Num, q.answer, q.id), text)
}

// oneLineOf is oneLine for the answer ans (0: none on record).
func oneLineOf(e *hookEvent, q question, ans int64, text string) (int, string) {
	if ans == 0 {
		return 200, "prism has no answer to it on record"
	}
	switch err := editOwnComment(e.Owner, e.Name, q.answer, ans, withMarker(text, fmt.Sprintf("<!-- prism:mention id=%d -->", q.id))); {
	case err == errCommentGone:
		return 200, "prism's answer was already deleted"
	case err == errPersonEdited:
		return 200, "a person edited prism's answer: their text stays"
	case err != nil: // edit work: recovery.go sends it again
		return 202, "prism's answer couldn't be changed yet: it is retried"
	}
	return 200, "prism's answer now says: " + text
}

// ---- a question taken back while it is answered ----

// readQuestion reads a question as it is on GitHub now; gone: it was deleted. A variable so tests never reach GitHub.
var readQuestion = func(j mentionJob) (body string, gone bool, err error) {
	path := fmt.Sprintf("repos/%s/%s/issues/comments/%d", j.Owner, j.Name, j.CommentID)
	switch {
	case j.Review:
		path = fmt.Sprintf("repos/%s/%s/pulls/%d/reviews/%d", j.Owner, j.Name, j.Num, j.CommentID)
	case j.inThread():
		path = fmt.Sprintf("repos/%s/%s/pulls/comments/%d", j.Owner, j.Name, j.CommentID)
	}
	var out struct {
		Body string `json:"body"`
	}
	err = retryBlip(context.Background(), func() error { return newGH().do("GET", path, nil, &out) })
	var ae *APIError
	if errors.As(err, &ae) && (ae.Status == 404 || ae.Status == 410) {
		return "", true, nil
	}
	return out.Body, false, err
}

// questionUnread: GitHub couldn't show the question, so prism can't tell whether it is still asked. Nothing was posted,
// or with posted its answer was; either way the question is work recovery.go tries again (mentionWorker).
type questionUnread struct {
	err    error
	posted bool
}

func (e *questionUnread) Error() string { return "reading the question again: " + e.err.Error() }
func (e *questionUnread) Unwrap() error { return e.err }

// questionGone is the one line that takes the answer's place when the question was deleted, or edited so it no longer
// asks prism anything; "" while it is still asked.
func questionGone(j mentionJob) (string, error) {
	kind := j.answerKind()
	if j.Review {
		kind = kindReview
	}
	const deleted = "The question was deleted."
	if handledOnce(kind, strconv.FormatInt(j.CommentID, 10), "deleted") { // its event came already
		return deleted, nil
	}
	body, gone, err := readQuestion(j)
	switch {
	case err != nil:
		return "", &questionUnread{err: err}
	case gone:
		return deleted, nil
	case body == j.Body: // unchanged, whatever prism is called by now
		return "", nil
	case kind == kindIssueComment && reviewCommand(body) != nil:
		return nowReviewRequest, nil
	case !isPrismMention(body) || (isLessonsCmd(body) && !isLessonsCmd(j.Body)):
		return "The question was edited and no longer asks prism anything.", nil
	}
	return "", nil
}

const nowReviewRequest = "The question was changed into a review request."

// questionTakenBack: the question is gone (questionGone), so it gets no answer; one that is on GitHub already (the
// question went as it was posted, or before an edit's new answer) becomes the one line. One changed into a review
// request is cut down only when this job has just posted its answer (posted, its comment's id; 0 before that): the comment
// on record may be the reply to that request by now, and the edit itself cuts down an older answer.
func questionTakenBack(j mentionJob, posted int64) (bool, error) {
	why, err := questionGone(j)
	if why == "" {
		return false, err
	}
	log.Printf("mention %s by %s (comment %d): not answered: %s", mentionKey(j), j.By, j.CommentID, why)
	if why == nowReviewRequest && posted == 0 {
		return true, nil
	}
	if ans := cmp.Or(posted, answerOf(j.Owner, j.Name, j.Num, j.answerKind(), j.CommentID)); ans != 0 {
		err := editOwnComment(j.Owner, j.Name, j.answerKind(), ans, withMarker(why, fmt.Sprintf("<!-- prism:mention id=%d -->", j.CommentID)))
		if err != nil && err != errCommentGone && err != errPersonEdited {
			log.Printf("mention %s: cutting down the answer: %v (retried by itself)", mentionKey(j), err)
		}
	}
	return true, nil
}

// postAnswer posts prism's answer to a question that is still asked, and cuts it down when the question went as it was
// posted: its event may have come before the answer was on record. From then on the events find the answer; the
// question is put on the poll's list, or one deleted before the poll ever listed it would never be missed. With pushed (the
// answer says what prism did to the branch) it is posted even when GitHub can't show the question.
func postAnswer(j mentionJob, text string, pushed bool) error {
	if back, err := questionTakenBack(j, 0); back || err != nil && !pushed {
		return err
	}
	if err := postMentionReply(j, text); err != nil {
		return err
	}
	mine := answerOf(j.Owner, j.Name, j.Num, j.answerKind(), j.CommentID)
	if pool() != nil && !j.Review { // a submitted review can't be deleted
		top := j.TopID
		if top == j.CommentID { // it started its thread
			top = 0
		}
		if err := dbExec(`INSERT INTO poll_comments (repo, number, kind, id, author, reply_to) VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`,
			repoKey(j.Owner, j.Name), j.Num, j.answerKind(), j.CommentID, j.By, top); err != nil {
			log.Printf("mention %s: remembering the question: %v", mentionKey(j), err)
		}
	}
	_, err := questionTakenBack(j, mine)
	var un *questionUnread
	if errors.As(err, &un) { // looked at again later: without a webhook nothing else may say it went
		un.posted = true
	}
	return err
}

// ---- the queue: a question still waiting for its answer ----

// queuedQuestion changes a question waiting in the mention queue (not the one being answered now): with drop it is
// taken out, else its text is replaced. It reports whether one was waiting.
func queuedQuestion(owner, name string, num int, id int64, body string, drop bool) bool {
	k := mentionKey(mentionJob{Owner: owner, Name: name, Num: num})
	mentionQ.Lock()
	defer mentionQ.Unlock()
	q, found := mentionQ.pending[k], false
	for i := len(q) - 1; i >= 1; i-- { // q[0] is being answered
		if q[i].CommentID != id {
			continue
		}
		found = true
		if drop {
			workDone("mention", mentionTarget(q[i])) // its work row too: a restart doesn't answer it
			q = slices.Delete(q, i, i+1)
		} else {
			q[i].Body = body
			workSet("mention", mentionTarget(q[i]), "", "queued", q[i])
		}
	}
	if found {
		mentionQ.pending[k] = q
	}
	return found
}

// ---- the handlers ----

// hookMentionEdited: a person edited their comment (issue_comment or pull_request_review_comment "edited").
func hookMentionEdited(e *hookEvent) (int, string) { return editedQuestion(e) }

// hookReviewBodyEdited: a person edited their own review's body (pull_request_review "edited").
func hookReviewBodyEdited(e *hookEvent) (int, string) { return editedQuestion(e) }

// editedQuestion: an edit worth acting on waits until the comment has been quiet for editDebounce (quick edits in a
// row are one); the rest says why there is nothing to do.
func editedQuestion(e *hookEvent) (int, string) {
	q := questionOf(e)
	if !isPrismMention(q.body) && (q.kind != kindIssueComment || reviewCommand(q.body) == nil) &&
		!handledBefore(q.key) && answerOf(e.Owner, e.Name, e.Num, q.answer, q.id) == 0 && !askAnswer(e, q) {
		return 200, "edit: nothing in it for prism"
	}
	wait := editDebounce
	if wait <= 0 || e.Now {
		return editNow(e)
	}
	debounce("edit:"+q.kind+":"+strconv.FormatInt(q.id, 10), wait, func() {
		code, msg := editNow(e)
		log.Printf("edit of %s %d on %s/%s#%d: %d %s", q.kind, q.id, e.Owner, e.Name, e.Num, code, msg)
		if code >= 500 { // the delivery was answered long ago: kept as work, retried until it decides
			keepForRetry(e, msg)
		}
	})
	return 202, fmt.Sprintf("edit noted: prism acts on it once the comment stays unchanged for %s", wait)
}

// editNow handles an edit once the comment is quiet: once per edit, and never one older than a change already handled.
// A 5xx (not decided yet: write access unknown) takes the record back, so the edit is handled when it comes back.
func editNow(e *hookEvent) (int, string) {
	if !e.once() {
		return 200, "edit already handled"
	}
	code, msg := editOnce(e)
	if code >= 500 {
		e.unonce()
	}
	return code, msg
}

func editOnce(e *hookEvent) (int, string) {
	q := questionOf(e)
	if laterChangeHandled(q.kind, strconv.FormatInt(q.id, 10), hookVersion(e)) {
		return 200, "a later change of this comment was handled already"
	}
	if code, msg, ok := askAnswerChanged(e, q); ok {
		return code, msg
	}
	if q.kind == kindIssueComment && handledBefore(reviewKeyOf(e.Owner, e.Name, q.id)) {
		return 200, "review command already handled: editing it changes nothing"
	}
	answered := handledBefore(q.key) // prism took it as a question before (answered, or waiting for its answer)
	switch {
	case q.kind == kindIssueComment && reviewCommand(q.body) != nil:
		// "@<app> review" added by an edit: one review, once per comment ever, exactly as for a new comment. The answer
		// is read first: on a closed pull request the command gets an answer of its own.
		ans := answerOf(e.Owner, e.Name, e.Num, q.answer, q.id)
		code, msg := hookIssueCommentCreated(e)
		if answered && mentionRefused(e, q) == "" {
			queuedQuestion(e.Owner, e.Name, e.Num, q.id, "", true)
			_, m := oneLineOf(e, q, ans, nowReviewRequest)
			msg += "; " + m
		}
		return code, msg
	case !isPrismMention(q.body) || isLessonsCmd(q.body):
		if !answered {
			return 200, "edit: not a question to prism"
		}
		if why := mentionRefused(e, q); why != "" {
			return refusedCode(why), why
		}
		queuedQuestion(e.Owner, e.Name, e.Num, q.id, "", true)
		return oneLine(e, q, "The question was edited and no longer asks prism anything.")
	case !answered: // a question added by an edit: answered like a new one
		code, msg, _ := mentionHook(e.Event, q.hook, e.Cfg, e.Owner, e.Name, e.Num)
		return code, msg
	}
	if why := mentionRefused(e, q); why != "" {
		return refusedCode(why), why
	}
	if queuedQuestion(e.Owner, e.Name, e.Num, q.id, q.body, false) {
		return 200, "the question was still waiting for its answer: prism answers it as edited"
	}
	j := mentionJobOf(e.Event, q.hook, e.Owner, e.Name, e.Num, e.prism())
	j.Edited = true
	enqueueMention(j)
	return 202, "edited question from " + q.user.Login + " queued: prism updates its answer"
}

// mentionRefused is why prism doesn't act on a question by this person here, as mentionHook decides for a new one;
// "" when it does.
func mentionRefused(e *hookEvent, q question) string {
	by := q.user.Login
	switch {
	case !e.Cfg.OnDemand:
		return "not answered: on-demand reviews (and answers) are off for " + e.Cfg.Repo
	case q.user.Type == "Bot" || isBot(by):
		return "ignored: " + by + " is a bot"
	case e.prism() == "":
		return "not answered: prism's GitHub login can't be read right now"
	}
	switch ok, err := canWrite(e.Owner, e.Name, by); {
	case err != nil: // doubt is not "no": the edit is handled again (refusedCode)
		log.Printf("write access of %s to %s/%s: %v", by, e.Owner, e.Name, err)
		return mentionUndecided
	case !ok:
		return "ignored: " + by + " has no write access"
	}
	return ""
}

// mentionUndecided is mentionRefused's answer when GitHub couldn't say whether the person can write.
const mentionUndecided = "not decided yet: write access can't be read right now; prism tries again"

// refusedCode is the status of a mentionRefused answer: 503 for one not decided yet (retried), 200 otherwise.
func refusedCode(why string) int {
	if why == mentionUndecided {
		return 503
	}
	return 200
}

// laterChangeHandled: a change of the object after version (a later edit, by updated_at, or its deletion) was
// handled already, so this one is out of date (a late redelivery, or the poll finding an older edit).
func laterChangeHandled(kind, object, version string) bool {
	if pool() == nil || version == "deleted" {
		return false
	}
	var ok bool
	dbScan(`SELECT EXISTS (SELECT 1 FROM hook_handled WHERE kind = $1 AND object = $2 AND (version = 'deleted'
		OR (version > $3 AND $3 NOT LIKE 'edit:%' AND version NOT LIKE 'edit:%')))`, []any{kind, object, version}, &ok)
	return ok
}

// hookMentionDeleted: a person's comment was deleted (issue_comment or pull_request_review_comment "deleted"). GitHub
// doesn't always say who deleted it (the poll can't): whoever it was, the question is gone.
func hookMentionDeleted(e *hookEvent) (int, string) {
	q := questionOf(e)
	if !e.once() {
		return 200, "deletion already handled"
	}
	if code, msg, ok := askAnswerChanged(e, q); ok {
		return code, msg
	}
	queuedQuestion(e.Owner, e.Name, e.Num, q.id, "", true) // a question still waiting is never answered
	if answerOf(e.Owner, e.Name, e.Num, q.answer, q.id) == 0 {
		return 200, "deleted: prism hadn't answered it"
	}
	return oneLine(e, q, "The question was deleted.")
}

// hookReviewBody: a person submitted a review (pull_request_review "submitted"); its body may ask prism something,
// answered in the conversation like any question (once per review: the poll reads review bodies too).
func hookReviewBody(e *hookEvent) (int, string) {
	q := questionOf(e)
	if e.Num == 0 || !isPrismMention(q.body) {
		return 200, "review: no question for prism"
	}
	code, msg, _ := mentionHook(e.Event, q.hook, e.Cfg, e.Owner, e.Name, e.Num)
	return code, msg
}

// feedPolledReview hands a review body the mention poll found (poll.go) to the router, built as the webhook's
// "submitted" payload, so it is decided exactly like a delivered one.
func feedPolledReview(c RepoCfg, num int, rv polledComment) (again bool) {
	if rv.Author == nil || rv.Author.Login == "" || rv.DatabaseID == 0 || !isPrismMention(rv.Body) {
		return
	}
	owner, name := c.repoOwner(), c.repoName()
	seenKey := "pull_request_review:" + strconv.FormatInt(rv.DatabaseID, 10)
	if !polledSeen.put(seenKey, struct{}{}) || handledBefore(reviewBodyKeyOf(owner, name, rv.DatabaseID)) {
		return
	}
	typ := "User"
	if rv.Author.Typename == "Bot" {
		typ = "Bot"
	}
	user := ghHookUser{Login: rv.Author.Login, Type: typ}
	h := ghHook{Action: "submitted", Review: &ghHookReview{ID: rv.DatabaseID, Body: rv.Body, User: user, HTMLURL: rv.URL}, Sender: user}
	h.Repository.FullName = c.Repo
	h.PullRequest = newOf(h.PullRequest)
	h.PullRequest.Number, h.PullRequest.State = num, "open"
	code, msg := routeEvent("pull_request_review", h, true)
	log.Printf("mention poll %s#%d review %d: %d %s", c.Repo, num, rv.DatabaseID, code, msg)
	if code >= 500 { // not decided yet: handed on again (pollMentions keeps its cursor before it)
		polledSeen.forget(seenKey)
		return true
	}
	return false
}

// ---- answers to lesson asks (asks.go) ----

// askKeyOf is the prefix of the keys asks.go gives the events it read from a comment ("c:<kind>:<id>", then ":<item>"
// in the conversation).
func askKeyOf(kind string, id int64) string { return fmt.Sprintf("c:%s:%d", kind, id) }

func isAskKey(key, prefix string) bool { return key == prefix || strings.HasPrefix(key, prefix+":") }

// asksAnswered are the asks of the pull request that read something from the comment. Called with the pull request's askLock held.
func asksAnswered(e *hookEvent, q question) []*lessonAsk {
	if pool() == nil || q.kind == kindReview {
		return nil
	}
	prefix := askKeyOf(q.kind, q.id)
	var out []*lessonAsk
	for _, a := range loadAsks(`repo = $1 AND number = $2 AND body->'events' @> $3::jsonb`, repoKey(e.Owner, e.Name), e.Num,
		fmt.Sprintf(`[{"kind":"comment","id":%d}]`, q.id)) {
		if slices.ContainsFunc(a.Events, func(ev askEvent) bool { return ev.ID == q.id && isAskKey(ev.Key, prefix) }) {
			out = append(out, a)
		}
	}
	return out
}

// mayAnswerAsk: some ask of the pull request read something from the comment, asked without askLock (posting a question
// holds it while it talks to GitHub): almost every edit and deletion is of a comment no ask read, and it mustn't
// queue behind that. Only a comment that did takes the lock (asksAnswered, read again under it).
func mayAnswerAsk(e *hookEvent, q question) bool {
	if pool() == nil {
		return true // memory only: askLock decides
	}
	if q.kind == kindReview {
		return false
	}
	var ok bool
	if err := dbScan(`SELECT EXISTS (SELECT 1 FROM lesson_asks WHERE repo = $1 AND number = $2 AND body->'events' @> $3::jsonb)`,
		[]any{repoKey(e.Owner, e.Name), e.Num, fmt.Sprintf(`[{"kind":"comment","id":%d}]`, q.id)}, &ok); err != nil {
		return true // couldn't tell: the locked read decides
	}
	return ok
}

// askAnswer: the comment answered a lesson ask.
func askAnswer(e *hookEvent, q question) bool {
	if !mayAnswerAsk(e, q) {
		return false
	}
	lk := askLock(e.Owner, e.Name, e.Num)
	lk.Lock()
	defer lk.Unlock()
	return len(asksAnswered(e, q)) > 0
}

// askAnswerChanged handles an edited or deleted answer to a lesson ask; ok is false when the comment answered none
// (or, read again, is no longer about the lessons: then it may be a question to prism).
func askAnswerChanged(e *hookEvent, q question) (code int, msg string, ok bool) {
	if !mayAnswerAsk(e, q) {
		return 0, "", false
	}
	prefix := askKeyOf(q.kind, q.id)
	by := cmp1(e.H.Sender.Login, q.user.Login)
	deleted := e.Action == "deleted"
	var props []*lessonAsk
	var effs []askEffect
	reread, recorded := false, 0
	lk := askLock(e.Owner, e.Name, e.Num)
	lk.Lock()
	asks := asksAnswered(e, q)
	for _, a := range asks {
		if a.takesAnswers() { // not decided, or not learned yet: forget what the comment said; an edit is read again below
			var was askEvent
			for _, ev := range a.Events {
				if ev.ID == q.id && isAskKey(ev.Key, prefix) && ev.Eligible {
					was = ev
				}
			}
			switch {
			case a.Update != nil && a.Update.From == q.id: // the correction itself: the lesson reads as before it
				a.undecide()
				effs = append(effs, a.takeUpdate()...)
				for i := range a.Events { // said about the corrected wording
					if ev := &a.Events[i]; ev.Kind == "comment" && ev.ID > q.id && ev.Eligible {
						ev.Eligible, ev.Note = false, "about the earlier wording"
					}
				}
				effs = append(effs, askEffect{edit: a})
			case a.State == askWaiting && was.Vote != "" && was.Vote != "none": // it may be what confirmed it
				a.undecide()
				effs = append(effs, askEffect{edit: a})
			}
			a.Events = slices.DeleteFunc(a.Events, func(ev askEvent) bool { return ev.ID == q.id && isAskKey(ev.Key, prefix) })
			if a.Update == nil { // without what this comment made it say
				a.Lesson = a.wording()
			}
			if deleted {
				a.addEvent(askEvent{Key: prefix + ":deleted", Kind: "comment", By: by, Vote: "none", Note: "the reply was deleted before the lesson was decided"})
			}
			saveAskLogged(a)
			if deleted { // an edit is read again first: what it says now decides with the others
				effs = append(effs, a.evaluate()...)
			}
			reread = !deleted
			continue
		}
		// decided: recorded on the ask; a rule it helped decide goes to an admin, never changed here
		counted := slices.ContainsFunc(a.Events, func(ev askEvent) bool {
			return ev.ID == q.id && isAskKey(ev.Key, prefix) && ev.Eligible && ev.Vote != "none" && ev.Vote != "unread"
		})
		note, text := "edited after the lesson was decided", clipRunes(askText(q.body), 1500)
		if deleted {
			note, text = "deleted after the lesson was decided", ""
		}
		if a.addEvent(askEvent{Key: prefix + ":" + e.Action + ":" + hookVersion(e), Kind: "comment", By: by, Vote: "none", Text: text, Note: note}) {
			recorded++
			saveAskLogged(a)
			if counted && a.State == askConfirmed && a.Learned == "rule" {
				props = append(props, a)
			}
		}
	}
	lk.Unlock()
	if len(asks) == 0 {
		return 0, "", false
	}
	runEffects(effs)
	for _, a := range props {
		proposeAskChange(e, q, a, by)
	}
	if reread {
		c := askGHComment{ID: q.id, Body: q.body, HTMLURL: q.hook.Comment.HTMLURL, InReplyTo: q.hook.Comment.InReplyTo,
			Association: q.hook.Comment.AuthorAssociation, User: q.user, CreatedAt: q.hook.Comment.CreatedAt, UpdatedAt: q.hook.Comment.UpdatedAt}
		// GitHub couldn't say who may decide (retry): nothing of it is recorded now, so the lessons' own pass, which
		// reads comments by when they last changed, reads it again
		handled, msg, _ := handleAskComment(e.Owner, e.Name, e.Num, q.kind, c)
		evaluateAsks(asks)
		if handled {
			return 200, "lesson answer read again: " + msg, true
		}
		return 0, "", false
	}
	switch {
	case deleted && recorded == 0 && len(props) == 0:
		return 200, "lesson answer deleted before the lesson was decided: its vote no longer counts", true
	case len(props) > 0:
		return 200, "lesson answer changed after the lesson was learned: an admin decides in the learnings chat", true
	}
	return 200, "lesson answer changed after the lesson was decided: recorded", true
}

// proposeAskChange asks an admin, in the learnings chat, whether a rule learned from a lesson ask still stands after
// an answer that counted was edited or deleted: drop it, or reword it as the answer now says. Posted once per change.
func proposeAskChange(e *hookEvent, q question, a *lessonAsk, by string) {
	o, n := e.Owner, e.Name
	key := "askchange:" + hashID(fmt.Sprintf("%d|%s|%d|%s", a.ID, q.kind, q.id, hookVersion(e)))[:12]
	var dup bool
	if err := dbScan(`SELECT EXISTS (SELECT 1 FROM messages WHERE thread = $1 AND body->>'key' = $2)`, []any{learnThread(o, n), key}, &dup); err != nil {
		log.Printf("lesson ask %d: checking for a proposal: %v", a.ID, err)
	}
	if dup {
		return
	}
	rule := safeRule(a.Lesson)
	ch := RuleChange{Op: "remove", Old: rule, Fingerprint: a.FP, Category: a.Category}
	what := "deleted the answer"
	if e.Action != "deleted" {
		what = "edited the answer"
		var cmd askCmd
		for _, c := range askCommands(q.body, a.TopID == 0) {
			if c.Item == 0 || c.Item == a.Item {
				cmd = c
				break
			}
		}
		switch {
		case cmd.Vote == "up":
			return // it still says keep: the rule stands
		case (cmd.Vote == "change" || cmd.Vote == "fix") && strings.TrimSpace(cmd.Text) != "":
			ch.Op, ch.Text = "edit", cleanLesson(cmd.Text)
		}
	}
	ch.Why = fmt.Sprintf("%s %s on #%d that this rule was learned from", by, what, a.Number)
	now := ""
	if q.kind != kindReview && e.Action != "deleted" {
		now = "\n\nIt now says:\n\n> " + clipRunes(strings.Join(strings.Fields(askText(q.body)), " "), 600)
	}
	act := map[string]string{"remove": "Remove the rule?", "edit": "Change the rule to match?"}[ch.Op]
	text := fmt.Sprintf("**%s** %s on #%d after I learned the rule “%s” from it.%s\n\n%s", by, what, a.Number, clipRunes(rule, 300), now, act)
	m := LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), PR: a.Number, Source: "reply", Key: key, Text: text,
		Proposal: &RuleProposal{Status: "pending", From: fmt.Sprintf("https://github.com/%s/pull/%d (answer by %s, changed after the lesson was learned)", a.Repo, a.Number, by),
			Changes: []RuleChange{ch}}}
	if _, err := postProposal(o, n, m); err != nil { // applied at once only as "Apply learnings automatically" allows (learnauto.go)
		log.Printf("lesson ask %d: proposing the change: %v", a.ID, err)
	}
}
