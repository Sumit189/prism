package main

// Edits and deletions of replies in prism's comment threads, and threads unresolved by people (ev-threads). The
// router (hookevents.go) calls these only for a person's change in a listed repository; the watcher (watch.go) is
// still called after them for every review-comment change, as before.
//
//   - An edited reply is new input. The watcher decides it (reply.go threadJobsFor): the reply prism dealt with is
//     kept as its id and its last edit (Talk.HandledID, HandledEdit), so an edit since sends it to the conversation
//     worker again. prism checks again and edits the answer it gave that reply (no new comment), or replies once if
//     it hadn't answered it. Editing an answer isn't a new one: maxReplies counts answers.
//   - A lesson read from a reply (Talk.LessonFrom) that is edited is read again (Talk.Relearn, a "relearn" job): not
//     saved yet or held for the merge, it is replaced; already a rule, proposed or asked about, the change becomes a
//     proposal in the learnings chat for an admin. A rule never changes here.
//   - A deleted reply: a lesson that came only from it is dropped (a rule: a proposal to remove it), and prism's
//     answer to it is edited down to one line.
//   - A thread a person unresolves after prism resolved it: the finding is open again, a concession recorded with
//     that resolution is taken back (the commit status follows), and prism doesn't resolve it again on its own until
//     the code changes (Talk.NoResolveAt).
//
// Each change is acted on once (hook_handled, kind "thread_reply", keyed by the comment's updated_at or "deleted");
// what a change did is kept in the reviews' conversations (Talk), so polling, a redelivery or a restart doesn't act
// twice. A failure to read the thread from GitHub answers 503, so recovery.go processes the delivery again.

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The one-line notes prism leaves in its answers.
const (
	replyEditedNote  = "_Updated after the reply was edited._"
	replyDeletedNote = "The reply this answered was deleted."
)

// The reply prompt's task for a "relearn" job (reply.go threadTasks).
func init() {
	threadTasks["relearn"] = "You took a lesson from this conversation earlier, and a reply in it has been edited or deleted since. Don't reply (return `none`); give the `lesson` the conversation implies now, as precisely as the code lets you, or an empty `lesson` if it no longer implies one."
}

// threadReplyKind is what hook_handled records these handlers' work under (the mention handlers record theirs under
// the comment's kind, for the same comment).
const threadReplyKind = "thread_reply"

// threadEditLocks: one change to a pull request's conversations from these handlers at a time (two webhooks can
// deliver the same change at once), per pull request (prLock): GitHub calls made under it never hold up another
// pull request's.
var threadEditLocks [64]sync.Mutex

// hookThreadReplyEdited: a person edited a comment in a review thread (pull_request_review_comment "edited").
func hookThreadReplyEdited(e *hookEvent) (int, string) {
	c := e.H.Comment
	editor := e.H.Sender.Login
	if editor == "" { // found by polling: the comment's author edited it
		editor = c.User.Login
	}
	if c.User.Type == "Bot" || isBot(c.User.Login) || isBot(editor) {
		return 200, "a bot's edit: prism doesn't answer bots"
	}
	if len(threadHits(e.Owner, e.Name, e.Num, c.ID, c.InReplyTo)) == 0 {
		return 200, "not a reply in prism's threads"
	}
	wait := editDebounce
	if e.Now { // a kept edit retried (retryHook): at once
		wait = 0
	}
	version := hookVersion(e)
	undecided := "" // set when the edit couldn't be decided in a retry run inline (e.Now): the 503 below
	debounce("edit:"+threadReplyKind+":"+strconv.FormatInt(c.ID, 10), wait, func() {
		obj := strconv.FormatInt(c.ID, 10)
		if !handleOnce(threadReplyKind, repoKey(e.Owner, e.Name), obj, version) {
			return // a redelivery, the second webhook, or the poll finding the same edit
		}
		// Only people who can push teach prism: someone else's edit leaves a lesson a writer decided as it is.
		ok, err := canWrite(e.Owner, e.Name, editor)
		if err != nil { // doubt is not "no": the record is taken back and the edit kept to handle again
			forgetHandled(threadReplyKind, obj, version)
			why := "write access of " + editor + " can't be read right now: " + err.Error()
			if e.Now { // retryHook's run: its error keeps the work row retrying (keepForRetry here would be marked done after)
				undecided = why
				return
			}
			keepForRetry(e, why)
			return
		}
		if ok {
			lk := prLock(threadEditLocks[:], e.Owner, e.Name, e.Num)
			lk.Lock()
			for _, ht := range threadHits(e.Owner, e.Name, e.Num, c.ID, c.InReplyTo) {
				if _, tk, ok := threadTalk(ht.rv, ht.fp); ok && tk.Lesson != "" && slices.Contains(tk.LessonFrom, c.ID) {
					tk.Relearn = "edited"
					putThreadTalk(ht.rv, ht.fp, tk)
				}
			}
			lk.Unlock()
		}
		if wait > 0 { // the router's watch pass ran before the edit settled: the reply is checked now
			e.watch()
		}
	})
	if wait > 0 {
		return 202, "reply edit: prism checks it again once it settles"
	}
	if undecided != "" {
		return 503, undecided
	}
	return 200, "reply edit: prism checks it again"
}

// hookThreadReplyDeleted: a person's comment in a review thread was deleted (pull_request_review_comment "deleted").
func hookThreadReplyDeleted(e *hookEvent) (int, string) {
	c := e.H.Comment
	if c.User.Type == "Bot" || (c.User.Login != "" && isBot(c.User.Login)) {
		return 200, "a bot's comment: nothing of prism's depends on it"
	}
	obj := strconv.FormatInt(c.ID, 10)
	if handledOnce(threadReplyKind, obj, "deleted") {
		return 200, "reply deletion already handled"
	}
	lk := prLock(threadEditLocks[:], e.Owner, e.Name, e.Num)
	lk.Lock()
	defer lk.Unlock()
	hits := threadHits(e.Owner, e.Name, e.Num, c.ID, c.InReplyTo)
	if len(hits) == 0 {
		handleOnce(threadReplyKind, repoKey(e.Owner, e.Name), obj, "deleted")
		return 200, "not a reply in prism's threads"
	}
	// GitHub doesn't say who deleted a comment polling found missing: the reply is gone either way. A person known
	// not to push leaves a lesson a writer decided as it is.
	who := e.H.Sender.Login
	lessons := writerOrUnknown(e.Owner, e.Name, who)
	created, notes := c.CreatedAt, []string{}
	for _, ht := range hits {
		f, tk, ok := threadTalk(ht.rv, ht.fp)
		if !ok {
			continue
		}
		if created == "" && tk.HandledID == c.ID {
			created = tk.HandledAt
		}
		if tk.Lesson == "" || !slices.Contains(tk.LessonFrom, c.ID) {
			continue
		}
		if !lessons() {
			notes = append(notes, "the lesson stays: "+who+" has no write access")
			continue
		}
		tk.LessonFrom = slices.DeleteFunc(slices.Clone(tk.LessonFrom), func(id int64) bool { return id == c.ID })
		if len(tk.LessonFrom) > 0 {
			tk.Relearn = "deleted" // read again from the replies left
		} else if err := lessonChanged(e.Owner, e.Name, e.Num, ht.rv.ID, &f, &tk, "", "deleted"); err != nil {
			log.Printf("lesson of %s on %s/%s#%d after a deleted reply: %v", ht.fp, e.Owner, e.Name, e.Num, err)
		}
		putThreadTalk(ht.rv, ht.fp, tk)
		notes = append(notes, "its lesson was updated")
	}
	if created != "" {
		code, msg := answerDeleted(e, hits, created)
		if code >= 500 { // the lessons above are done and won't be done twice (LessonFrom no longer names it)
			return code, msg
		}
		if msg != "" {
			notes = append(notes, msg)
		}
	}
	handleOnce(threadReplyKind, repoKey(e.Owner, e.Name), obj, "deleted")
	if len(notes) == 0 {
		return 200, "reply deleted: nothing of prism's depended on it"
	}
	return 200, "reply deleted: " + strings.Join(notes, "; ")
}

// answerDeleted edits prism's answer to a deleted reply (written at created) down to one line: the answer is the
// comment right after it in the thread, when it is one of prism's replies.
func answerDeleted(e *hookEvent, hits []threadHit, created string) (int, string) {
	tops := map[int64]bool{}
	for _, ht := range hits {
		if ht.top != 0 {
			tops[ht.top] = true
		}
	}
	pt, err := fetchThreads(e.Owner, e.Name, e.Num)
	if err != nil {
		return 503, "reading the thread from GitHub: " + err.Error() + " (prism tries again)"
	}
	me := e.prism()
	for _, t := range pt.Threads {
		ns := t.Comments.Nodes
		if len(ns) == 0 || !tops[ns[0].DatabaseID] {
			continue
		}
		for i := 1; i < len(ns); i++ {
			// GitHub gives times to the second, so an answer posted in the same second as the reply doesn't look later;
			// comment ids grow, so when both are known the id says what came after.
			if id, nid := e.H.Comment.ID, ns[i].DatabaseID; id != 0 && nid != 0 {
				if nid < id {
					continue
				}
			} else if !replyAfter(ns[i].CreatedAt, created) {
				continue
			}
			a := prismAnswer(ns[i:], me)
			if a == nil {
				return 200, ""
			}
			if strings.Contains(a.Body, replyDeletedNote) {
				return 200, "prism's answer already says so"
			}
			if q := askOnComment(e.Owner, e.Name, e.Num, a.DatabaseID); q != nil { // its lesson stays (whoever deleted the reply can't take it back): so does the question
				if q = setAnswer(q.ID, replyDeletedNote); q != nil {
					refreshQuestion(q)
				}
				return 200, "prism's answer now says the reply was deleted; its question about the lesson stays"
			}
			err := editOwnComment(e.Owner, e.Name, kindReviewComment, a.DatabaseID, replyBody(replyDeletedNote, threadFP(ns[0], me)))
			if errors.Is(err, errPersonEdited) {
				return 200, "a person edited prism's answer: their text stays"
			}
			if err != nil && !errors.Is(err, errCommentGone) {
				return 202, "editing prism's answer failed; prism tries again (" + err.Error() + ")"
			}
			return 200, "prism's answer now says the reply was deleted"
		}
	}
	return 200, ""
}

// hookThreadUnresolved: a review thread was unresolved (pull_request_review_thread "unresolved") by someone other
// than prism.
func hookThreadUnresolved(e *hookEvent) (int, string) {
	th := e.H.Thread
	if th == nil || th.NodeID == "" {
		return 200, "no thread in the payload"
	}
	who := e.H.Sender.Login
	if who != "" && isBot(who) {
		return 200, "unresolved by a bot: ignored"
	}
	var top int64
	if len(th.Comments) > 0 {
		top = th.Comments[0].ID
	}
	head := ""
	if e.H.PullRequest != nil {
		head = e.H.PullRequest.Head.SHA
	}
	lessons := writerOrUnknown(e.Owner, e.Name, who) // anyone may reopen (it only makes the gate stricter); writers take lessons back
	lk := prLock(threadEditLocks[:], e.Owner, e.Name, e.Num)
	lk.Lock()
	defer lk.Unlock()
	var runs []*Review
	reopened, undone := 0, 0
	for _, rv := range doneRunsOf(e.Owner, e.Name, e.Num, "") {
		runs = append(runs, rv)
		var ds []Decision
		var fps []string
		rv.mu.Lock()
		at, noted := head, false
		if at == "" {
			at = rv.PR.HeadSHA
		}
		for _, f := range rv.Findings {
			if f.Thread == nil || (f.Thread.Node != th.NodeID && (top == 0 || f.Thread.Comment != top)) || !postedOutcome(f.Outcome) {
				continue
			}
			// whoever had resolved it: prism doesn't resolve it again on its own until the code changes
			t := Talk{}
			if f.Talk != nil {
				t = *f.Talk
			}
			t.NoResolveAt, f.Talk, noted = at, &t, true
			if (f.Talk.Resolved || (f.Talk.Lesson != "" && f.Talk.Learned != "dropped" && f.Talk.Learned != "none")) && !slices.Contains(fps, f.Fingerprint) {
				fps = append(fps, f.Fingerprint)
			}
			if f.Talk.Resolved && f.Outcome == "conceded" { // the agreement the resolution recorded is taken back
				d := newDecision(rv, f, "posted")
				d.Source, d.By = "unresolved", who
				ds = append(ds, d)
			}
		}
		rv.mu.Unlock()
		if noted {
			rv.save()
		}
		// the decisions first, as the watcher does: the outcome changes only once its decision is stored
		if len(ds) > 0 {
			if err := appendDecisions(e.Owner+"/"+e.Name, ds...); err != nil {
				return 503, "recording the reopened finding: " + err.Error() + " (prism tries again)"
			}
		}
		for _, fp := range fps {
			f, tk, ok := threadTalk(rv, fp)
			if !ok {
				continue
			}
			byPrism := tk.Resolved
			if byPrism {
				reopened++
				tk.Resolved, tk.AgreedWriter, tk.NoResolveAt = false, false, at
			}
			// a lesson the resolution taught (prism's agreement, or the team's decision) is taken back with it
			if tk.Lesson != "" && tk.Learned != "dropped" && tk.Learned != "none" && lessons() {
				if err := lessonChanged(e.Owner, e.Name, e.Num, rv.ID, &f, &tk, "", "unresolved"); err != nil {
					log.Printf("lesson of %s on %s/%s#%d after the thread was unresolved: %v", fp, e.Owner, e.Name, e.Num, err)
				}
				undone++
			}
			rv.mu.Lock()
			for _, x := range rv.Findings {
				if x.Fingerprint != fp {
					continue
				}
				t := tk
				x.Talk = &t
				if byPrism && x.Outcome == "conceded" {
					x.Outcome = "posted"
				}
				if x.Thread != nil {
					x.Thread.State, x.Thread.By, x.Thread.ByPrism, x.Thread.ByWriter = "open", "", false, false
				}
			}
			rv.mu.Unlock()
			rv.save()
		}
	}
	if reopened == 0 && undone == 0 {
		return 200, "no resolution of prism's to undo"
	}
	if len(runs) > 0 { // the newest review's commit status counts what is settled again (status.go)
		statusDone(runs[0])
	}
	return 200, fmt.Sprintf("thread unresolved: %d of prism's resolutions undone, %d lessons taken back", reopened, undone)
}

// ---- shared by the handlers and the conversation worker (reply.go) ----

// threadHit is one copy of a finding (a re-review carries posted findings over) whose thread a comment is in.
type threadHit struct {
	rv  *Review
	fp  string
	top int64 // the thread's first comment: prism's
}

// threadHits are prism's posted findings on the pull request whose review thread holds the comment id: a reply names
// the thread's first comment (in_reply_to_id), and a conversation names the replies it read.
func threadHits(owner, name string, num int, id, inReplyTo int64) []threadHit {
	var out []threadHit
	for _, rv := range doneRunsOf(owner, name, num, "") {
		rv.mu.Lock()
		for _, f := range rv.Findings {
			if !postedOutcome(f.Outcome) || f.Thread == nil {
				continue
			}
			in := inReplyTo != 0 && f.Thread.Comment == inReplyTo
			if tk := f.Talk; tk != nil && (tk.HandledID == id || slices.Contains(tk.LessonFrom, id)) {
				in = true
			}
			if in {
				out = append(out, threadHit{rv, f.Fingerprint, f.Thread.Comment})
			}
		}
		rv.mu.Unlock()
	}
	return out
}

// threadTalk copies finding fp of rv and its conversation out of the review.
func threadTalk(rv *Review, fp string) (Finding, Talk, bool) {
	rv.mu.Lock()
	defer rv.mu.Unlock()
	for _, f := range rv.Findings {
		if f.Fingerprint == fp && f.Talk != nil {
			return *f, *f.Talk, true
		}
	}
	return Finding{}, Talk{}, false
}

// putThreadTalk writes a conversation back to every copy of fp in rv, and saves the review.
func putThreadTalk(rv *Review, fp string, tk Talk) {
	rv.mu.Lock()
	for _, f := range rv.Findings {
		if f.Fingerprint == fp {
			t := tk
			f.Talk = &t
		}
	}
	rv.mu.Unlock()
	rv.save()
}

// keepHookTalk keeps, in a conversation job's result t, what these handlers set on the conversation cur while the
// job ran: a lesson to read again, and a person's reopening.
func keepHookTalk(t, cur *Talk) {
	if cur != nil {
		t.Relearn, t.NoResolveAt = cur.Relearn, cur.NoResolveAt
	}
}

// writerOrUnknown asks once, when first needed, whether login can push to owner/name; an unknown login ("": GitHub
// doesn't say who deleted a comment polling found missing) counts as able to.
func writerOrUnknown(owner, name, login string) func() bool {
	var once sync.Once
	ok := true
	return func() bool {
		once.Do(func() { ok = login == "" || writes(owner, name, login) })
		return ok
	}
}

// replyEditedSince: h is the reply prism last dealt with, and it was edited since (and has been quiet for
// editDebounce, so quick edits in a row are read once: the handler's debounced pass comes back for it).
func replyEditedSince(h *ghThreadComment, tk *Talk) bool {
	if tk.HandledID == 0 || h.DatabaseID != tk.HandledID || h.EditedAt == "" || h.EditedAt == tk.HandledEdit {
		return false
	}
	at, err := time.Parse(time.RFC3339, h.EditedAt)
	return err != nil || time.Since(at) >= editDebounce
}

// replyAfter: time a is later than b (RFC 3339; compared as text when either can't be read).
func replyAfter(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339, a)
	tb, errB := time.Parse(time.RFC3339, b)
	if errA != nil || errB != nil {
		return a > b
	}
	return ta.After(tb)
}

// answerTo is prism's answer to the reply id in thread t: its reply right after it, before anyone else spoke.
func answerTo(t ghThread, id int64, me string) *ghThreadComment {
	for i, c := range t.Comments.Nodes {
		if i > 0 && c.DatabaseID == id {
			return prismAnswer(t.Comments.Nodes[i+1:], me)
		}
	}
	return nil
}

// prismAnswer: the first of these comments that isn't a bot's, when it is one of prism's conversation replies (not
// an answer to a mention, which mention.go keeps).
func prismAnswer(ns []ghThreadComment, me string) *ghThreadComment {
	for i := range ns {
		c := &ns[i]
		if isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) {
			if strings.Contains(c.Body, "<!-- prism:reply fp=") {
				return c
			}
			return nil
		}
		if !isBot(c.Author.Login) {
			return nil // a person spoke first
		}
	}
	return nil
}

// replyIDs are the people's replies in thread t (not prism's, not bots').
func replyIDs(t ghThread, me string) []int64 {
	var out []int64
	for i, c := range t.Comments.Nodes {
		if i > 0 && !isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) && !isBot(c.Author.Login) {
			out = append(out, c.DatabaseID)
		}
	}
	return out
}

// lessonKept: the lesson was kept somewhere a change must reach: held for the merge, a rule, a proposal, or asked
// about on the pull request.
func lessonKept(learned string) bool {
	switch learned {
	case "held", "asked", "confirmed", "rule", "proposal", "asking":
		return true
	}
	return false
}

// heldForMerge: the lesson waits for the pull request to merge, asked about in prism's reply or not.
func heldForMerge(learned string) bool {
	return learned == "held" || learned == "asked" || learned == "confirmed"
}

// relearnLesson ends a "relearn" job: the lesson as the conversation gives it now replaces the one kept.
func relearnLesson(j threadJob, rv *Review, fc *Finding, lesson string) error {
	tk := *fc.Talk
	err := lessonChanged(j.Owner, j.Name, j.Num, j.Review, fc, &tk, clipRunes(strings.TrimSpace(lesson), 500), "edited")
	tk.Relearn = ""
	rv.mu.Lock()
	for _, x := range rv.Findings {
		if x.Fingerprint == j.FP {
			t := tk
			if x.Talk != nil {
				t.NoResolveAt = x.Talk.NoResolveAt
			}
			x.Talk = &t
		}
	}
	rv.mu.Unlock()
	rv.save()
	if err != nil { // the new lesson is kept on the conversation; a "learn" job saves it
		return fmt.Errorf("saving the lesson: %w", err)
	}
	return nil
}

// lessonChanged changes what became of tk's lesson after the reply it came from changed (how: "edited", "deleted",
// or "unresolved": the resolution that taught it was taken back). lesson is what it says now ("" when nothing is
// left). Not saved yet or held for the merge: replaced or dropped, and with it the question prism asked about it in
// its reply (asks_early.go). A rule, a proposal or a question on the pull
// request: a proposal in the learnings chat, for an admin; nothing changes until one decides.
func lessonChanged(o, n string, num int, reviewID string, f *Finding, tk *Talk, lesson, how string) error {
	if lesson == tk.Lesson && how == "edited" {
		return nil
	}
	switch tk.Learned {
	case "", "held", "asked", "confirmed":
		why := map[string]string{"edited": "the reply it came from was edited",
			"deleted": "the reply it came from was deleted", "unresolved": "the thread was unresolved"}[how]
		held := heldForMerge(tk.Learned)
		var ask *lessonAsk
		if held {
			ask = askOfLesson(o, n, num, f.Fingerprint, tk.Lesson)
			dropHeldLesson(o, n, num, f.Fingerprint, tk.Lesson, why)
		}
		if ask != nil && (how == "unresolved" || lesson == "") {
			endAsk(ask.ID, why)
		}
		switch {
		case how == "unresolved": // the decision was taken back: a later one may teach it again
			tk.Lesson, tk.LessonBy, tk.Learned, tk.LessonFrom = "", "", "", nil
		case lesson == "":
			tk.Learned = map[bool]string{true: "dropped", false: "none"}[held]
		default:
			tk.Lesson = lesson
			learned, err := learnFromThread(o, n, num, reviewID, f, lesson, tk.LessonBy)
			if err != nil {
				if ask != nil { // saved later, by a "learn" job: the merge asks about it
					unask(ask.ID)
				}
				tk.Learned = ""
				return err
			}
			tk.Learned = learned
			switch {
			case ask == nil:
			case learned == "held":
				tk.Learned = moveAsk(ask.ID, heldLessonID(o, n, num, f.Fingerprint, lesson), lesson)
			default: // people said no to it before, or it isn't held any more
				endAsk(ask.ID, why)
			}
		}
	case "rule", "proposal", "asking":
		return proposeLessonChange(o, n, num, f, tk, lesson, how)
	}
	return nil
}

// dropHeldLesson drops a lesson held for the pull request's merge (mainbranch.go holdLesson's row); the row stays.
func dropHeldLesson(o, n string, num int, fp, lesson, note string) {
	heldMu.Lock()
	defer heldMu.Unlock()
	if err := dbExec(`UPDATE held_learning SET status = 'dropped', note = $4, settled_at = now()
		WHERE repo = $1 AND number = $2 AND key = $3 AND status = 'held'`, repoKey(o, n), num, heldLessonKey(fp, lesson), note); err != nil {
		log.Printf("held lesson on %s/%s#%d: %v", o, n, num, err)
	}
}

// proposeLessonChange posts, in the repository's learnings chat, what an admin should do about a lesson already
// learned, proposed or asked about whose reply changed: reword or remove the rule, or keep the new wording instead of
// the earlier proposal. Once per change.
func proposeLessonChange(o, n string, num int, f *Finding, tk *Talk, lesson, how string) error {
	old := tk.Lesson
	key := "reply-change:" + hashID(f.Fingerprint + "|" + old + "|" + lesson + "|" + how)[:12]
	var dup bool
	if err := dbScan(`SELECT EXISTS (SELECT 1 FROM messages WHERE thread = $1 AND body->>'key' = $2)`, []any{learnThread(o, n), key}, &dup); err != nil {
		return err
	}
	if dup {
		return nil
	}
	what := map[string]string{"edited": "was edited", "deleted": "was deleted", "unresolved": "was taken back: the thread was unresolved"}[how]
	src := fmt.Sprintf("https://github.com/%s/%s/pull/%d (reply by %s)", o, n, num, tk.LessonBy)
	why := fmt.Sprintf("The reply on #%d it came from %s", num, what)
	m := LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), PR: num, Source: "reply", Key: key}
	switch {
	case tk.Learned == "rule":
		rule := lessonRule(o, n, old)
		switch {
		case rule == "":
			m.Text = fmt.Sprintf("The reply on #%d I learned “%s” from %s. That rule has been changed since, so I’m not proposing anything: check it on this page.", num, clipRunes(old, 300), what)
		case lesson == "":
			m.Text = fmt.Sprintf("The reply on #%d I learned the rule “%s” from %s. Remove the rule?", num, clipRunes(old, 300), what)
			m.Proposal = &RuleProposal{Status: "pending", From: src, Changes: []RuleChange{{Op: "remove", Old: rule, Why: why, Category: f.Category, Fingerprint: f.Fingerprint}}}
		default:
			m.Text = fmt.Sprintf("The reply on #%d I learned the rule “%s” from %s. It reads like this now:\n\n> %s\n\nReword the rule?", num, clipRunes(old, 300), what, clipRunes(lesson, 600))
			m.Proposal = &RuleProposal{Status: "pending", From: src, Changes: []RuleChange{{Op: "edit", Old: rule, Text: lesson, Why: why, Category: f.Category, Fingerprint: f.Fingerprint}}}
		}
	default: // proposed to an admin, or asked about on the pull request: not a rule yet
		did := map[string]string{"proposal": "proposed", "asking": "asked the pull request's people about"}[tk.Learned]
		if lesson == "" {
			m.Text = fmt.Sprintf("The reply on #%d behind the lesson “%s” I %s earlier %s. Discard that lesson.", num, clipRunes(old, 300), did, what)
			break
		}
		m.Text = fmt.Sprintf("The reply on #%d behind the lesson “%s” I %s earlier %s. It reads like this now; keep this instead, and discard the earlier one?", num, clipRunes(old, 300), did, what)
		m.Proposal = &RuleProposal{Status: "pending", From: src, Changes: []RuleChange{{Op: "add", Text: lesson, Why: why, Category: f.Category, Fingerprint: f.Fingerprint}}}
	}
	_, err := postProposal(o, n, m) // applied at once only as "Apply learnings automatically" allows (learnauto.go)
	return err
}

// lessonRule is the rule a lesson became, as the rules list has it now; "" when no rule reads so any more.
func lessonRule(o, n, lesson string) string {
	want := safeRule(lesson)
	for _, l := range strings.Split(rulesOf(o, n), "\n") {
		if t := ruleText(l); t != "" && t == want {
			return t
		}
	}
	return ""
}
