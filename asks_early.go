package main

// Asking about a lesson in prism's own reply, before the merge (asks.go has the rules for the answers). When prism
// agrees with a person's reply and has a lesson to hold, the question goes in that same comment, while the person is
// still there (reply.go doThreadJob): prism's answer, "Remember this for future reviews?", the lesson and the ways to
// answer. When people replied and resolved the thread before prism answered, its comment is the question alone, under
// one line (teamDecided), in the thread they resolved; nothing is posted when their reply has no lesson (that comment is
// posted by postAsks, once the conversation is saved). It is an ordinary ask (lesson_asks) with Early set, asked while its lesson is still held for the merge:
//
//   - Order: the lesson is held, the ask's row is written (state posting, with prism's answer in it), then the comment
//     is posted and the ask is "asking". A job that stopped in between finds its row again (askForReply): it posts
//     the same comment, or finds it on GitHub by its marker, and never runs the model or asks twice.
//   - Until the pull request merges nothing is learned: a confirmed lesson is "waiting" (askWaiting), its
//     held_learning row stays held, and there is no due date. asksFollowPR brings the asks in line with what the pull
//     request became (mainbranch.go settles it): merged into the main branch, a confirmed lesson is learned and an
//     unanswered one gets its days from then; closed or merged elsewhere, they are dropped, keeping where they stood
//     (Was) for a reopen. The pass runs it again for a pull request a restart left half done.
//   - A lesson that changes (its reply edited, prism's answer edited) changes its question in place (moveAsk). The
//     answers given to the old wording are kept for the history and never count again: nothing counts until the new
//     wording is on GitHub (Reword), and then only what is newer than it, by GitHub's own clock (WordedAt).
//   - Reactions are polled, more rarely as a question ages, and not at all once it is older than askPollStops: the
//     merge starts the poll again (pollEarly).

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// askHeading opens the question in prism's reply. answerOnly reads the answer above it back.
const askHeading = "**Remember this for future reviews?**"

// teamDecided stands above the question when people resolved the thread themselves: prism has no answer to give there.
const teamDecided = "Noted: the team decided this isn’t a problem here."

// askBeforeMerge is waitsMerge in SQL: an ask made in prism's reply whose pull request hasn't merged yet.
const askBeforeMerge = `(coalesce((body->>'early')::boolean, false) AND coalesce(body->>'merged_at', '') = '')`

// askWas is where an ask stood when its pull request closed without merging, for a reopen.
type askWas struct {
	State     string `json:"state"`
	Outcome   string `json:"outcome,omitempty"`
	DecidedBy string `json:"decided_by,omitempty"`
	Note      string `json:"note,omitempty"`
}

// waitsMerge: asked in prism's reply, and its pull request hasn't merged into the main branch: nothing may be learned.
func (a *lessonAsk) waitsMerge() bool { return a.Early && a.MergedAt == "" }

// votedYes: people (not an admin) confirmed it and it waits for the merge: someone who objects now still counts.
func (a *lessonAsk) votedYes() bool {
	return a.State == askWaiting && (a.Outcome == "confirmed" || a.Outcome == "changed")
}

// askTakesAnswers is takesAnswers in SQL.
const askTakesAnswers = `(state = 'asking' OR (state = 'waiting' AND body->>'outcome' IN ('confirmed', 'changed')))`

// takesAnswers: an answer on GitHub can still change what becomes of it.
func (a *lessonAsk) takesAnswers() bool { return a.State == askAsking || a.votedYes() }

// mayReopen: people dropped it, or disagreed, with a reaction that counted, and its pull request hasn't merged:
// nothing but that reaction being taken back changes it (recordReactions).
func (a *lessonAsk) mayReopen() bool {
	return a.waitsMerge() && (a.State == askRejected && a.Outcome == "rejected" || a.State == askAdmin && a.Outcome == "conflict") &&
		slices.ContainsFunc(a.Events, func(e askEvent) bool { return e.Kind == "reaction" && e.Eligible })
}

// askMayReopen is mayReopen in SQL, and askReadsReactions the asks whose reactions are read.
const (
	askMayReopen = `(` + askBeforeMerge + ` AND (body->>'state' = 'rejected' AND body->>'outcome' = 'rejected' OR body->>'state' = 'admin' AND body->>'outcome' = 'conflict')
		AND body->'events' @> '[{"kind": "reaction", "eligible": true}]')`
	askReadsReactions = `(` + askTakesAnswers + ` OR ` + askMayReopen + `)`
)

// takeBack stops the reactions on comment on that count and are no longer in rs, everything GitHub lists there now,
// from counting, and says whether there were any. They stay in the history.
func (a *lessonAsk) takeBack(on int64, rs []askGHReaction) (back bool) {
	if len(rs) >= 100 { // one page of a longer list: a reaction missing from it may be on the next
		return false
	}
	there := map[string]bool{}
	for _, r := range rs {
		there[reactionKey(on, r)] = true
	}
	for i := range a.Events {
		if e := &a.Events[i]; e.Kind == "reaction" && e.On == on && e.Eligible && !there[e.Key] {
			e.Key = fmt.Sprintf("back:%d:%s", i, e.Key) // reacting again is a new answer
			e.Eligible, e.Note, back = false, "taken back before the lesson was decided", true
		}
	}
	return back
}

// reopen takes the ask back to a question, a lesson people dropped held again; false when it was dropped otherwise since.
func (a *lessonAsk) reopen() bool {
	if a.State == askRejected {
		var id int64
		heldMu.Lock()
		err := dbScan(`UPDATE held_learning SET status = 'held', note = '', settled_at = NULL WHERE id = $1 AND status = 'dropped' AND note = $2 RETURNING id`,
			[]any{a.HeldID, a.Note}, &id)
		heldMu.Unlock()
		if err != nil {
			log.Printf("lesson ask %d: holding its lesson again: %v", a.ID, err)
			return false
		}
	}
	a.undecide()
	return true
}

// undecide takes what people decided before the merge back to a question.
func (a *lessonAsk) undecide() {
	a.State, a.Outcome, a.DecidedBy, a.Note = askAsking, "", "", ""
	if a.waitsMerge() {
		setTalkLearned(a.ReviewID, a.FP, "asked")
	}
}

// oldAnswer: an answer given at (GitHub's time) was to an earlier wording. One without a time can't be told: it
// doesn't count (a person can answer again; a rule nobody agreed to is worse).
func (a *lessonAsk) oldAnswer(at string) bool {
	if a.Reword { // the new wording isn't on GitHub yet: whatever people answered, they read the old one
		return true
	}
	return a.WordedAt != "" && !replyAfter(at, a.WordedAt)
}

// needsAdminToo: a yes on this lesson still leaves it to an admin (as learnAsked decides at the merge).
func (a *lessonAsk) needsAdminToo() bool {
	if a.Outcome == "admin_keep" || !(protectedKind(a.Category, a.Severity) || protectedNote(a.Lesson)) {
		return false
	}
	_, all := autoLearn(a.owner(), a.name())
	return !all
}

// talkWord is what the finding's conversation says about the lesson (Talk.Learned) while it waits for the merge.
func (a *lessonAsk) talkWord() string {
	switch {
	case a.State == askWaiting:
		return "confirmed"
	case a.State == askPosting || a.State == askQueued:
		return "held"
	case a.State == askRejected:
		return map[bool]string{true: "dropped", false: "rejected"}[a.Outcome == "closed" || a.Outcome == "gone"]
	}
	return "asked"
}

// asksInReplies: prism asks about a repository's lessons in its replies: the switch is on, and posting isn't held for a
// person (then the question waits for an admin, after the merge, as it always did).
func asksInReplies(o, n string) bool {
	c, listed := repoConfig(o, n)
	return listed && c.AskLessons && !postingHeld(c) && githubConnected()
}

// ---- the comment ----

func replyMarker(fp string) string { return fmt.Sprintf("<!-- prism:reply fp=%s -->", fp) }

// answerOnly is a comment of prism's without the question under its answer.
func answerOnly(body string) string {
	if i := strings.LastIndex(body, askHeading+"\n\n> "); i >= 0 {
		return strings.TrimSpace(body[:i])
	}
	return body
}

// askReplyBody is prism's answer with the question under it, as the ask stands now.
func askReplyBody(a *lessonAsk) string {
	var b strings.Builder
	b.WriteString(a.Answer + "\n\n" + askHeading + "\n\n" + quoteBlock(a.Lesson) + "\n\n")
	switch {
	case a.State != askAsking && a.State != askPosting:
		b.WriteString(askStatusLine(a))
	case a.Update != nil:
		on := "on the update below"
		if a.Update.URL != "" {
			on = fmt.Sprintf("[on the update](%s)", a.Update.URL)
		}
		fmt.Fprintf(&b, "Updated after %s’s correction (it said %s). React 👍 %s to keep it as updated, or 👎 to drop it.", safeText(a.Update.By), quoteInline(a.Original), on)
	default:
		cw := callWord()
		fmt.Fprintf(&b, "👍 yes · 👎 no · reply with a correction, or `%s keep` / `%s drop`\n\n", cw, cw)
		when := "prism uses it only"
		if a.waitsMerge() {
			when += " once this pull request merges into " + mainBranchCode(a) + ". "
		} else {
			when += " once it is confirmed. "
		}
		fmt.Fprintf(&b, "<sub>%s can answer. %sIf nobody answers within %s after the merge, %s.</sub>", askWho, when, dayWord(a.Days), unansweredWords(a))
	}
	b.WriteString("\n\n" + replyMarker(a.FP) + "\n" + askMarker(a.Key))
	return b.String()
}

func mainBranchCode(a *lessonAsk) string {
	return "`" + strings.ReplaceAll(mainBranch(a.owner(), a.name()), "`", "") + "`"
}

// plainReply is the same comment with the question taken out.
func (a *lessonAsk) plainReply() string { return a.Answer + "\n\n" + replyMarker(a.FP) }

// ---- asking ----

func askWhere(where string, args ...any) *lessonAsk {
	if as := loadAsks(where, args...); len(as) > 0 {
		return as[len(as)-1]
	}
	return nil
}

// askForReply is the question prism already made for its answer to the reply h (as last edited) about finding fp: a job
// run again after it stopped half way answers with it. nil when there is none.
func askForReply(o, n string, num int, fp string, h *ghThreadComment) *lessonAsk {
	return askWhere(`repo = $1 AND number = $2 AND body->>'fp' = $3 AND (body->>'from')::bigint = $4 AND coalesce(body->>'from_edit', '') = $5
		AND NOT coalesce((body->>'team')::boolean, false) AND coalesce(body->>'outcome', '') <> 'gone' AND `+askBeforeMerge,
		repoKey(o, n), num, fp, h.DatabaseID, h.EditedAt)
}

// askForFinding is the question that already covers a thread people resolved, h their last reply: one still open,
// whichever reply it came from, or one decided about this very reply. One that ended because its reply changed or the
// thread was reopened ("gone") covers nothing.
func askForFinding(o, n string, num int, fp string, h *ghThreadComment) *lessonAsk {
	a := askWhere(`repo = $1 AND number = $2 AND body->>'fp' = $3 AND coalesce(body->>'outcome', '') <> 'gone'`, repoKey(o, n), num, fp)
	if a == nil || !askOpen(a.State) && a.From != 0 && a.From != h.DatabaseID {
		return nil
	}
	return a
}

// keepAsked writes what became of ask a's lesson onto rv's copy of its finding, and posts its question if a stop kept it
// from being posted. Only the review that asked follows later changes of the replies (from): one job each.
func keepAsked(rv *Review, j threadJob, a *lessonAsk, h *ghThreadComment, from []int64) {
	learned := cmp.Or(a.Learned, "asking")
	if a.Learned == "" && (a.State == askRejected || a.waitsMerge()) {
		learned = a.talkWord()
	}
	if a.ReviewID != rv.ID {
		from = nil
	}
	keepLesson(rv, j.FP, h, a.Lesson, a.By, learned, from)
	if a.State != askPosting || !a.waitsMerge() {
		return
	}
	if !a.Team { // prism's own answer never got onto GitHub, and people settled the thread without it
		if x, lk := lockAsk(a.ID); x != nil {
			if x.State == askPosting && x.CommentID == 0 && x.waitsMerge() {
				x.Team = true
				saveAskLogged(x)
			}
			lk.Unlock()
		}
	}
	postAsks(j.Owner, j.Name, j.Num)
}

// keepLesson writes what became of the lesson in a thread people resolved, h their last reply, onto rv's finding fp.
func keepLesson(rv *Review, fp string, h *ghThreadComment, lesson, by, learned string, from []int64) {
	editTalk(rv, fp, func(t *Talk) {
		t.Lesson, t.LessonBy, t.LessonFrom, t.Learned = lesson, by, from, learned
		t.HandledAt, t.HandledID, t.HandledEdit, t.At = h.CreatedAt, h.DatabaseID, h.EditedAt, time.Now().Format(time.RFC3339)
	})
}

// lessonOfCopy is what another review's copy of the finding already took from the same reply (a lesson held without a
// question, while posting is held or asking is off): it isn't read, held or learned a second time in other words.
func lessonOfCopy(rv *Review, j threadJob, h *ghThreadComment) (Talk, bool) {
	for _, x := range doneRunsOf(j.Owner, j.Name, j.Num, rv.ID) {
		if _, tk, ok := threadTalk(x, j.FP); ok && tk.Learned != "" && tk.HandledID == h.DatabaseID && tk.HandledEdit == h.EditedAt {
			return tk, true
		}
	}
	return Talk{}, false
}

// reopenedAt notes that a person reopened the thread at head: prism may answer it, but doesn't resolve it again on its
// own until the code changes.
func reopenedAt(rv *Review, fp, head string) {
	editTalk(rv, fp, func(t *Talk) { t.Resolved, t.AgreedWriter, t.NoResolveAt = false, false, head })
}

// editTalk changes the conversation of rv's finding fp, and saves the review.
func editTalk(rv *Review, fp string, change func(*Talk)) {
	rv.mu.Lock()
	for _, x := range rv.Findings {
		if x.Fingerprint == fp {
			t := Talk{}
			if x.Talk != nil {
				t = *x.Talk
			}
			change(&t)
			x.Talk = &t
		}
	}
	rv.mu.Unlock()
	rv.save()
}

// unmakeAsk drops a question that never got onto GitHub, and its lesson.
func unmakeAsk(id int64, why string) {
	a, lk := lockAsk(id)
	if a == nil {
		return
	}
	defer lk.Unlock()
	if a.CommentID == 0 && a.waitsMerge() {
		a.unmake(why)
	}
}

func (a *lessonAsk) unmake(why string) {
	dropHeldLesson(a.owner(), a.name(), a.Number, a.FP, a.Lesson, why)
	deleteAsk(a)
}

// mayPostTeam says whether the question under a thread people resolved may be posted now, the thread being t on GitHub.
// Reopened meanwhile, its lesson is taken back and prism answers the thread again. Called with askLock held.
func (a *lessonAsk) mayPostTeam(pt prThreads, t ghThread, me string) bool {
	if pt.State != "OPEN" { // the merge asks
		return false
	}
	if !asksInReplies(a.owner(), a.name()) {
		deleteAsk(a)
		return false
	}
	rv := getReview(a.ReviewID)
	if rv == nil {
		return false
	}
	if f, _, ok := threadTalk(rv, a.FP); ok && teamResolved(t, &f, me) {
		a.Answer = teamDecided
		return true
	}
	a.unmake(heldChanged[2])
	editTalk(rv, a.FP, func(t *Talk) {
		t.Lesson, t.LessonBy, t.Learned, t.LessonFrom, t.HandledAt, t.HandledID, t.HandledEdit = "", "", "", nil, "", 0, ""
	})
	reopenedAt(rv, a.FP, pt.HeadSHA)
	return false
}

// askOnComment is the question still open in prism's comment id, before the merge.
func askOnComment(o, n string, num int, id int64) *lessonAsk {
	a := askWhere(`repo = $1 AND number = $2 AND comment_id = $3 AND `+askBeforeMerge, repoKey(o, n), num, id)
	if a == nil || !askOpen(a.State) {
		return nil
	}
	return a
}

// askOfLesson is the question open before the merge about a lesson held for finding fp, nil when it wasn't asked.
func askOfLesson(o, n string, num int, fp, lesson string) *lessonAsk {
	a := askWhere(`held_id = $1 AND `+askBeforeMerge, heldLessonID(o, n, num, fp, lesson))
	if a == nil || !askOpen(a.State) {
		return nil
	}
	return a
}

// heldLessonID is the row of a lesson (mainbranch.go holdLesson's key), 0 when there is none.
func heldLessonID(o, n string, num int, fp, lesson string) int64 {
	var id int64
	if err := dbScan(`SELECT id FROM held_learning WHERE repo = $1 AND number = $2 AND key = $3`, []any{repoKey(o, n), num, heldLessonKey(fp, lesson)}, &id); err != nil && !noRows(err) {
		log.Printf("held lesson on %s/%s#%d: %v", o, n, num, err)
	}
	return id
}

// newReplyAsk writes the ask for a lesson just held, before the comment carrying its question is posted: answer is
// prism's answer as it is posted, h the reply it answers. on is the comment when the question goes into an answer
// already on GitHub (an edited reply), else 0. nil when the lesson has an ask already, or it couldn't be written (the
// answer then goes without a question, and the lesson is asked about at the merge).
func newReplyAsk(j *threadJob, f *Finding, lesson, by, answer string, h *ghThreadComment, on int64) *lessonAsk {
	o, n, num := j.Owner, j.Name, j.Num
	lk := askLock(o, n, num)
	lk.Lock()
	defer lk.Unlock()
	// a question that never got onto GitHub for an earlier wording of this answer: this one replaces it
	for _, x := range loadAsks(`repo = $1 AND number = $2 AND state = 'posting' AND comment_id = 0 AND body->>'fp' = $3 AND `+askBeforeMerge, repoKey(o, n), num, f.Fingerprint) {
		if x.Lesson != lesson {
			dropHeldLesson(o, n, num, f.Fingerprint, x.Original, "prism answered again")
			deleteAsk(x)
		}
	}
	held := heldLessonID(o, n, num, f.Fingerprint, lesson)
	if held == 0 {
		return nil
	}
	c, _ := repoConfig(o, n)
	now := pollClock().UTC().Format(time.RFC3339)
	a := askOf(c, num, held, heldLesson{ReviewID: j.Review, Lesson: lesson, By: by, Finding: *f}, askPosting, now)
	a.Early, a.Team, a.Answer, a.From, a.FromEdit = true, j.Kind == "lesson", answer, h.DatabaseID, h.EditedAt
	first := j.Thread.Comments.Nodes[0]
	a.TopID, a.ThreadURL = first.DatabaseID, first.URL
	// not the key a question at the merge would have: a comment a person took the question out of is never taken for it
	// (nor is one that ended when the thread was reopened, when the same reply teaches the lesson again: hence the time)
	a.Key = hashID(fmt.Sprintf("askreply|%s|%d|%d|%d|%s|%d", repoKey(o, n), num, held, h.DatabaseID, h.EditedAt, time.Now().UnixNano()))[:12]
	if on != 0 {
		// people may have reacted to the answer it was before: nothing counts until the question is on it (postReword)
		dbExec(`UPDATE lesson_asks SET comment_id = 0 WHERE repo = $1 AND number = $2 AND comment_id = $3`, repoKey(o, n), num, on)
		a.State, a.CommentID, a.Reword, a.PostingAt = askAsking, on, true, ""
		a.asked()
	}
	if !insertAsk(&a) {
		return nil
	}
	return &a
}

// asked records that its question is on GitHub, in prism's reply.
func (a *lessonAsk) asked() {
	a.State, a.AskedAt = askAsking, pollClock().UTC().Format(time.RFC3339)
	a.addEvent(askEvent{Key: "asked", Kind: "asked", Text: "Asked in prism's reply", URL: a.URL, Eligible: true})
}

// postReplyAsk posts prism's answer with the question of ask id under it, once: a comment that is on GitHub already
// (thread, as GitHub has it) is taken as posted. asked is false when the question may not be asked any more (the pull
// request merged meanwhile, an admin decided): the caller posts the answer alone.
func postReplyAsk(id int64, thread ghThread, me string) (asked bool, err error) {
	a, lk := lockAsk(id)
	if a == nil {
		return false, nil
	}
	defer lk.Unlock()
	if a.CommentID != 0 { // posted before the job stopped
		return true, nil
	}
	if !a.waitsMerge() || a.State != askPosting {
		return false, nil
	}
	if c := markedIn(thread.Comments.Nodes, a.Key, me); c != nil {
		a.CommentID, a.URL = c.DatabaseID, c.URL
	} else if !asksInReplies(a.owner(), a.name()) { // switched off, or posting held, since the job failed: asked at the merge
		deleteAsk(a)
		return false, nil
	} else {
		cid, link, err := askReply(a.owner(), a.name(), a.Number, a.TopID, askReplyBody(a))
		if err != nil {
			return false, err
		}
		if cid == 0 { // GitHub took it, its answer was lost: the pass finds it by its marker
			return true, nil
		}
		a.CommentID, a.URL, a.Reword = cid, link, false // posted as it reads now
	}
	a.asked()
	saveAskLogged(a)
	return true, nil
}

// syncTalk writes where an ask stands onto its finding's conversation (the job that asked saves its own copy after an
// answer may have come).
func syncTalk(id int64) {
	if a := getAsk(id); a != nil && a.waitsMerge() {
		setTalkLearned(a.ReviewID, a.FP, a.talkWord())
	}
}

// setAnswer changes the answer above an ask's question; refreshQuestion then shows it.
func setAnswer(id int64, answer string) *lessonAsk {
	a, lk := lockAsk(id)
	if a == nil {
		return nil
	}
	defer lk.Unlock()
	a.Answer = answer
	saveAskLogged(a)
	return a
}

// ---- the lesson changes ----

func deleteAsk(a *lessonAsk) {
	if err := dbExec(`DELETE FROM lesson_asks WHERE id = $1`, a.ID); err != nil {
		log.Printf("lesson ask %d: %v", a.ID, err)
	}
}

// unask takes a question back before the merge: the comment is prism's answer alone again, and the lesson counts as
// never asked about (the merge asks).
func unask(id int64) {
	a, lk := lockAsk(id)
	if a == nil {
		return
	}
	defer lk.Unlock()
	if a.waitsMerge() {
		a.unaskLocked()
	}
}

func (a *lessonAsk) unaskLocked() {
	deleteAsk(a)
	runEffects(a.takeUpdate())
	if a.CommentID != 0 {
		err := editOwnComment(a.owner(), a.name(), kindReviewComment, a.CommentID, a.plainReply())
		if err != nil && !errors.Is(err, errCommentGone) && !errors.Is(err, errPersonEdited) {
			log.Printf("taking the lesson question out of %s#%d: %v (retried by itself)", a.Repo, a.Number, err)
		}
	}
}

// endAsk drops a question before the merge because its lesson is gone (the reply it came from was deleted, the thread
// was unresolved...): the comment says so.
func endAsk(id int64, note string) {
	a, lk := lockAsk(id)
	if a == nil {
		return
	}
	if !a.waitsMerge() || !askOpen(a.State) {
		lk.Unlock()
		return
	}
	if a.CommentID == 0 { // never on GitHub
		deleteAsk(a)
		lk.Unlock()
		return
	}
	a.State, a.Outcome, a.DecidedBy, a.Note, a.Reword = askRejected, "gone", "", cap1(note), false
	stale := a.takeUpdate()
	saveAskLogged(a)
	lk.Unlock()
	runEffects(stale)
	refreshQuestion(a)
}

// moveAsk gives a question the lesson as it reads now (held as heldID), and returns what the conversation says about it
// (talkWord). What people answered was about the old wording: it stays in the history and never counts again.
func moveAsk(id, heldID int64, lesson string) string {
	a, lk := lockAsk(id)
	if a == nil {
		return "held"
	}
	if !a.waitsMerge() || heldID == 0 {
		lk.Unlock()
		return "held"
	}
	for i := range a.Events {
		e := &a.Events[i]
		if e.Kind != "reaction" && e.Kind != "comment" {
			continue
		}
		e.Eligible, e.Note = false, "about the earlier wording"
		if e.Vote == "pending" {
			e.Vote = "none"
		}
		if e.Kind == "reaction" { // reacting again to the new wording is a new answer
			e.Key = fmt.Sprintf("old:%d:%s", i, e.Key)
		}
	}
	a.undecide()
	stale := a.takeUpdate()
	a.HeldID, a.Lesson, a.Original, a.Told = heldID, lesson, lesson, false
	a.Reword = true // also when it isn't posted: it may be on GitHub with the old wording, its answer to the post lost
	if a.CommentID == 0 {
		a.State = askPosting
	} else {
		a.addEvent(askEvent{Key: fmt.Sprintf("reworded:%d", heldID), Kind: "reworded", Text: lesson, Eligible: true, Note: "the lesson changed, so prism asks again"})
	}
	if err := saveAsk(a); err != nil {
		log.Printf("lesson ask %d: %v", a.ID, err)
		a.unaskLocked()
		lk.Unlock()
		return "held"
	}
	lk.Unlock()
	runEffects(stale)
	postReword(id)
	if a = getAsk(id); a == nil {
		return "held"
	}
	return a.talkWord()
}

// postReword puts the wording a question has now on GitHub; until it is there no answer counts. A failure is the
// recovery policy's, and the pass tries again.
func postReword(id int64) {
	workEnded("asks", fmt.Sprintf("reword %d", id), "Changed lesson question", postRewordErr(id))
}

func postRewordErr(id int64) error {
	a, lk := lockAsk(id)
	if a == nil {
		return nil
	}
	defer lk.Unlock()
	if !a.Reword || a.CommentID == 0 || a.State != askAsking {
		return nil
	}
	o, n := a.owner(), a.name()
	_, edited := personEdited(kindReviewComment, a.CommentID)
	// a new question may not go out by itself here any more, or a person's own text is on the comment: asked at the merge
	if a.waitsMerge() && (edited || !asksInReplies(o, n)) {
		a.unaskLocked()
		return nil
	}
	err := patchComment(o, n, kindReviewComment, a.CommentID, askThreadBody(a, nil))
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == 404 { // someone deleted the comment
		if a.waitsMerge() {
			deleteAsk(a)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("changing the lesson question: %w", err)
	}
	workDone("edit", editTarget(o, n, kindReviewComment, a.CommentID)) // an older edit still waiting would bring the old wording back
	at, err := commentUpdatedAt(o, n, kindReviewComment, a.CommentID)
	if err != nil {
		return fmt.Errorf("reading when the lesson question changed: %w", err)
	}
	a.Reword, a.WordedAt = false, cmp.Or(at, pollClock().UTC().Format(time.RFC3339))
	saveAskLogged(a)
	return nil
}

// commentUpdatedAt is when a comment's text last changed, by GitHub's clock (reactions are compared with it).
var commentUpdatedAt = func(o, n, kind string, id int64) (string, error) {
	var c struct {
		UpdatedAt string `json:"updated_at"`
	}
	what := "issues"
	if kind == kindReviewComment {
		what = "pulls"
	}
	err := newGH().do("GET", fmt.Sprintf("repos/%s/%s/%s/comments/%d", o, n, what, id), nil, &c)
	return c.UpdatedAt, err
}

// ---- the pull request settles ----

// asksFollowPR brings the questions asked before the merge in line with what became of their pull request. Called once
// mainbranch.go recorded it (never with heldMu held: learning takes it), and by the pass (askStragglers).
func asksFollowPR(o, n string, num int) {
	if pool() == nil {
		return
	}
	var early bool
	if dbScan(`SELECT EXISTS (SELECT 1 FROM lesson_asks WHERE repo = $1 AND number = $2 AND `+askBeforeMerge+`)`, []any{repoKey(o, n), num}, &early); !early {
		return
	}
	// A yes is learned below, for good: a 👎 since the last pass (or since the poll stopped), or a reaction taken back,
	// is read first.
	read := true
	if now := loadPRLearn(o, n, num); now.Settled && now.IntoMain && githubConnected() &&
		len(loadAsks(`repo = $1 AND number = $2 AND (state = 'waiting' AND `+askTakesAnswers+` AND `+askBeforeMerge+` OR `+askMayReopen+`)`, repoKey(o, n), num)) > 0 {
		read = readReactions(o, n, num)
	}
	lk := askLock(o, n, num)
	lk.Lock()
	pl := loadPRLearn(o, n, num)
	c, _ := repoConfig(o, n)
	var effs []askEffect
	post := false
	for _, a := range loadAsks(`repo = $1 AND number = $2 AND `+askBeforeMerge, repoKey(o, n), num) {
		merged := pl.Settled && pl.IntoMain
		if a.Was != nil && (merged || !pl.Settled) { // reopened: as it stood, with its answer
			a.State, a.Outcome, a.DecidedBy, a.Note, a.Was = a.Was.State, a.Was.Outcome, a.Was.DecidedBy, a.Was.Note, nil
			setTalkLearned(a.ReviewID, a.FP, a.talkWord())
			saveAskLogged(a)
			effs = append(effs, askEffect{edit: a})
		}
		switch {
		case merged:
			if (a.votedYes() || a.mayReopen()) && !read {
				continue // GitHub couldn't show its reactions now: still waiting, and the pass tries again
			}
			now := pollClock().UTC()
			a.MergedAt = now.Format(time.RFC3339)
			switch a.State {
			case askWaiting: // confirmed: learned now, with no second question
				if err := a.confirm(a.Outcome, a.DecidedBy); err != nil {
					log.Printf("lesson ask %d: %v", a.ID, err) // still waiting: the pass tries again
					continue
				}
				effs = append(effs, askEffect{edit: a})
			case askAsking: // the question stands; its days count from now
				a.DueAt = now.AddDate(0, 0, a.Days).Format(time.RFC3339)
			case askPosting: // it never got onto GitHub: asked now, as lessons without a question are
				a.Early, a.PostingAt, post = false, a.MergedAt, true
				if postingHeld(c) {
					a.State, post = askQueued, false
				}
			}
			saveAskLogged(a)
		case pl.Settled && askOpen(a.State):
			a.Was = &askWas{a.State, a.Outcome, a.DecidedBy, a.Note}
			a.State, a.Outcome, a.DecidedBy, a.Note = askRejected, "closed", "", pl.Note
			saveAskLogged(a)
			effs = append(effs, askEffect{edit: a})
		}
	}
	lk.Unlock()
	if post {
		askKick(o, n, num)
	}
	if len(effs) > 0 {
		askAsync(func() { runEffects(effs) })
	}
}

// askStragglers are the pull requests whose questions didn't follow a merge, a close or a reopen (a restart in between,
// a lesson that couldn't be saved).
func askStragglers() []askPR {
	var out []askPR
	err := dbRows(`SELECT DISTINCT a.body->>'repo', a.number FROM lesson_asks a JOIN pull_requests p ON p.repo = a.repo AND p.number = a.number
		WHERE `+askBeforeMerge+` AND ((a.state IN ('queued', 'posting', 'asking', 'admin', 'waiting') AND p.settled_at IS NOT NULL)
		OR (p.into_main AND `+askMayReopen+`) OR (a.body ? 'was' AND (p.settled_at IS NULL OR p.into_main)))`, nil, func(r pgx.Rows) error {
		var repo string
		var p askPR
		if err := r.Scan(&repo, &p.num); err != nil {
			return err
		}
		p.owner, p.name, _ = strings.Cut(repo, "/")
		out = append(out, p)
		return nil
	})
	if err != nil {
		log.Printf("lesson asks: %v", err)
	}
	return out
}

// ---- polling before the merge ----

// askPollStops: a question older than this, with nothing new on it, isn't polled until its pull request merges (its
// reactions stay on GitHub and are read then; replies come by the webhook all along).
const askPollStops = 30 * 24 * time.Hour

var askPolled = newRecent[string, time.Time](2000) // pull request -> its last early poll

// pollEarly says whether a pull request whose questions all wait for the merge is due: every pass on the first day, hourly in
// the first week, then every six hours, by the newest thing that happened on them.
func pollEarly(as []*lessonAsk) bool {
	if len(as) == 0 {
		return false
	}
	newest := ""
	for _, a := range as {
		if !a.waitsMerge() { // merged: the days are running, every pass reads it
			return true
		}
		for _, at := range []string{a.AskedAt, a.WordedAt} {
			if replyAfter(at, newest) {
				newest = at
			}
		}
		for _, e := range a.Events {
			if replyAfter(e.At, newest) {
				newest = e.At
			}
		}
	}
	at, err := time.Parse(time.RFC3339, newest)
	if err != nil {
		return true
	}
	now := pollClock()
	age, every := now.Sub(at), time.Duration(0)
	switch {
	case age > askPollStops:
		return false
	case age > 7*24*time.Hour:
		every = 6 * time.Hour
	case age > 24*time.Hour:
		every = time.Hour
	}
	k := fmt.Sprintf("%s#%d", strings.ToLower(as[0].Repo), as[0].Number)
	if last, ok := askPolled.get(k); ok && now.Sub(last) < every-time.Minute { // a pass a few seconds early still counts
		return false
	}
	askPolled.put(k, now)
	return true
}

// ---- the conversation worker ----

// withoutAskAnswers is the thread without the comments that answered the question in prism's reply: asks.go reads those,
// and prism doesn't answer them a second time. One read as not about the lesson stays: it is conversation.
func withoutAskAnswers(t ghThread, o, n string) ghThread {
	if pool() == nil || len(t.Comments.Nodes) < 3 || !slices.ContainsFunc(t.Comments.Nodes, func(c ghThreadComment) bool { return strings.Contains(c.Body, "prism:ask key=") }) {
		return t
	}
	asks := loadAsks(`repo = $1 AND body->>'top_id' = $2`, repoKey(o, n), fmt.Sprint(t.Comments.Nodes[0].DatabaseID))
	answered := func(c ghThreadComment) bool {
		for _, a := range asks {
			if a.CommentID == 0 || c.DatabaseID <= a.CommentID || strings.Contains(c.Body, "<!-- prism:") {
				continue
			}
			if e := a.event(askKeyOf(kindReviewComment, c.DatabaseID)); e != nil {
				return e.Vote != "none"
			}
			if a.takesAnswers() && len(askCommands(c.Body, false)) > 0 {
				return true // on its way: the webhook or the next pass reads it
			}
		}
		return false
	}
	var keep []ghThreadComment
	for i, c := range t.Comments.Nodes {
		if i == 0 || !answered(c) {
			keep = append(keep, c)
		}
	}
	t.Comments.Nodes = keep
	return t
}
