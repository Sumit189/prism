package main

// People editing or deleting prism's own comments and reviews, and prism's review dismissed (ev-prism-own). The
// router (hookevents.go) calls these only when the comment or review is prism's (isOwnComment) and the change was
// made by someone else (not isOwnEdit), in a listed repository. Polling finds deletions too, with no sender: GitHub
// doesn't say who deleted a comment, so an empty login is "someone", never prism.
//
// What prism does:
//   - one of its inline comments deleted: the finding is "removed on the PR" (Finding.Removed) in every review of the
//     PR that holds it, never posted again there (submitReview, postMore, the gate's history), and, when a person with
//     write access did it, a dismissal for learning (a "dismissed" decision with no rule text) and no longer blocking
//     the commit status;
//   - one of its comments edited: their text is kept (Finding.PersonEdited for a finding) and prism never edits that
//     comment again (personEdited, which editOwnComment and the review chat ask first);
//   - its summary comment deleted: recorded (Review.SummaryGone); postSticky doesn't post it again until a review of a
//     new head, or a person presses Post summary; edited: the next update replaces it, with a one-line note;
//   - its review dismissed: the findings it carried are "review dismissed" (Finding.ReviewDismissed) on that head, stop
//     blocking the commit status, and count as dismissals for learning (by a person with write access);
//   - its review's body edited: kept (Review.ReviewEdits), and the "nothing new" note is never edited over it.
//
// Every handler is idempotent: what it marks is marked once (a mark already there is left alone), and the change is
// recorded as handled (hook_handled) only once it is done, so a redelivery, the second webhook or the poll does
// nothing, and a delivery that failed half way (GitHub couldn't be read: 503, retried by recovery.go) does the rest.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// PrismNote is what a person did on the pull request to something prism posted.
type PrismNote struct {
	By   string `json:"by,omitempty"` // their login; "" when GitHub didn't say (a deletion found by polling)
	At   string `json:"at"`
	ID   int64  `json:"id,omitempty"`   // the comment or review on GitHub
	Head string `json:"head,omitempty"` // the head it was about (a dismissed review's commit, the summary's head)
	Body string `json:"body,omitempty"` // an edit: the text they left
	// Team: a person who can push to the repository did it (teamWriter): only then does it teach prism or change the
	// commit status. Anyone else's change (a bot, someone polling couldn't name) is recorded and nothing more.
	Team bool `json:"team,omitempty"`
}

// errPersonEdited: a person edited this comment of prism's on the pull request; prism keeps their text.
var errPersonEdited = errors.New("a person edited prism's comment on the pull request; prism keeps their text")

// prismNote records who changed prism's comment or review, and whether they can push (Team). An error when GitHub
// couldn't say: the handler answers 503 before marking anything, so the change is handled again (the event inbox, the
// poll), never frozen as a non-writer's.
func prismNote(e *hookEvent, id int64) (PrismNote, error) {
	by := e.H.Sender.Login
	n := PrismNote{By: by, At: time.Now().Format(time.RFC3339), ID: id}
	if !ghLogin.MatchString(by) || isBot(by) {
		return n, nil
	}
	ok, err := canWrite(e.Owner, e.Name, by)
	n.Team = ok && err == nil
	return n, err
}

// noteUndecided is the 503 a handler answers when prismNote couldn't tell whether the person can write.
func noteUndecided(e *hookEvent, err error) (int, string) {
	return 503, "not decided yet: write access of " + e.H.Sender.Login + " can't be read right now (" + err.Error() + "); prism tries again"
}

// who names the person for a message ("someone" when GitHub didn't say).
func (n *PrismNote) who() string {
	if n == nil || n.By == "" {
		return "someone"
	}
	return n.By
}

// hookPrismCommentEdited: a person edited one of prism's comments (an inline finding, a reply, the summary comment,
// an answer).
func hookPrismCommentEdited(e *hookEvent) (int, string) {
	c := e.H.Comment
	kind := e.commentKind()
	if handledOnce(kind, hookObject(e), hookVersion(e)) {
		return 200, "this edit of prism's comment was handled already"
	}
	note, _ := prismNote(e, c.ID) // an edit: Team decides nothing here, so doubt costs nothing
	var msg string
	if kind == kindIssueComment && (strings.Contains(c.Body, stickyMarker) || strings.Contains(oldBody(e), stickyMarker)) {
		// prism's summary: its next update replaces the person's text, saying so
		handleOnce("summary_edited", repoKey(e.Owner, e.Name), postedKey(kind, c.ID), prKey(e.Owner, e.Name, e.Num))
		markPR(e.Owner, e.Name, e.Num, func(rv *Review, newest bool) bool {
			if !newest {
				return false
			}
			n := note
			rv.SummaryEdited = &n
			return true
		})
		msg = "prism's summary comment edited by " + note.who() + ": prism's next update replaces it, with a note"
	} else {
		fp := findingFP(e)
		markPersonEdited(kind, repoKey(e.Owner, e.Name), c.ID, fp)
		msg = "prism's comment edited by " + note.who() + ": prism keeps their text"
		if fp != "" {
			note.Body = strings.TrimSpace(stripComments(c.Body))
			n := markFindings(e.Owner, e.Name, e.Num, fp, "", func(f *Finding) bool {
				nn := note
				f.PersonEdited = &nn
				return true
			})
			if n > 0 {
				msg += " (finding " + fp + ")"
			}
		}
	}
	e.once()
	return 200, msg
}

// hookPrismCommentDeleted: a person deleted one of prism's comments.
func hookPrismCommentDeleted(e *hookEvent) (int, string) {
	c := e.H.Comment
	kind := e.commentKind()
	if handledOnce(kind, hookObject(e), "deleted") && !namesRemover(e) {
		return 200, "this deletion of prism's comment was handled already"
	}
	note, err := prismNote(e, c.ID)
	if err != nil {
		return noteUndecided(e, err)
	}
	msg := "prism's comment deleted by " + note.who() + ": nothing else to do"
	switch fp := findingFP(e); {
	case kind == kindIssueComment && summaryComment(e):
		head := ""
		markPR(e.Owner, e.Name, e.Num, func(rv *Review, newest bool) bool {
			if newest {
				head = reviewHeadOrTrigger(rv)
			}
			return false
		})
		note.Head = head
		markPR(e.Owner, e.Name, e.Num, func(rv *Review, _ bool) bool {
			n := note
			rv.SummaryGone, rv.SummaryEdited = &n, nil // the comment a person edited is gone with it
			return true
		})
		msg = "prism's summary comment deleted by " + note.who() + ": not posted again until a review of a new head, or Post summary"
	case kind == kindReviewComment && fp != "":
		var d *Decision
		n := markFindings(e.Owner, e.Name, e.Num, fp, "", func(f *Finding) bool {
			if f.Removed != nil && (f.Removed.By != "" || note.By == "") {
				return false
			}
			nn := note
			f.Removed = &nn
			return true
		}, func(rv *Review, f *Finding) { // the newest copy that was posted teaches
			if postedOutcome(f.Outcome) {
				x := newDecision(rv, f, "dismissed")
				x.Source, x.By = "removed", note.By
				d = &x
			}
		})
		msg = fmt.Sprintf("prism's comment for finding %s removed by %s: recorded; it isn't posted again on this pull request", fp, note.who())
		if n > 0 && note.Team {
			if d != nil {
				recordDecisions(d.Repo, *d)
			}
			refreshGate(e.Owner, e.Name, e.Num, "")
		}
	}
	e.once()
	return 200, msg
}

// namesRemover: the event says who deleted prism's comment for a finding, and the poll, which can't, recorded the
// deletion first (a webhook that came late, or was answered 503 and tried again).
func namesRemover(e *hookEvent) bool {
	fp := findingFP(e)
	if fp == "" || e.H.Sender.Login == "" {
		return false
	}
	held, named := false, false
	markPR(e.Owner, e.Name, e.Num, func(rv *Review, _ bool) bool {
		for _, f := range rv.Findings {
			if f.Fingerprint == fp {
				held, named = true, named || (f.Removed != nil && f.Removed.By != "")
			}
		}
		return false
	})
	return held && !named
}

// keepRemoved marks r's findings whose comment was deleted on the pull request while r was being reviewed, or that
// were not skipped from the history (carried over, an advisory, another spot). r's findings are in place by now, so a
// deletion from here on marks them itself (markFindings).
func keepRemoved(r *Review) {
	r.mu.Lock()
	owner, name, num := r.PR.Owner, r.PR.Repo, r.PR.Number
	r.mu.Unlock()
	removed := map[string]*PrismNote{}
	for _, o := range reviewsOfPR(owner, name, num) {
		if o == r {
			continue
		}
		o.mu.Lock()
		for _, f := range o.Findings {
			if f.Removed != nil && f.Fingerprint != "" && (removed[f.Fingerprint] == nil || removed[f.Fingerprint].By == "") {
				removed[f.Fingerprint] = f.Removed
			}
		}
		o.mu.Unlock()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.Findings {
		if n := removed[f.Fingerprint]; n != nil && f.Removed == nil {
			nn := *n
			f.Removed = &nn
		}
	}
}

// summaryComment: the deleted comment was prism's summary comment. It carries the marker; a deletion the poll found
// carries no text (hook_repo_poll.go), so then a review of the pull request that links to the comment says so.
func summaryComment(e *hookEvent) bool {
	c := e.H.Comment
	if strings.Contains(c.Body, stickyMarker) || strings.Contains(oldBody(e), stickyMarker) {
		return true
	}
	if c.Body != "" {
		return false
	}
	suffix, found := "#issuecomment-"+strconv.FormatInt(c.ID, 10), false
	markPR(e.Owner, e.Name, e.Num, func(rv *Review, _ bool) bool {
		found = found || strings.HasSuffix(rv.Sticky, suffix)
		return false
	})
	return found
}

// hookPrismReviewEdited: a person edited the body of one of prism's reviews (pull_request_review "edited").
func hookPrismReviewEdited(e *hookEvent) (int, string) {
	rvw := e.H.Review
	if handledOnce(kindReview, hookObject(e), hookVersion(e)) {
		return 200, "this edit of prism's review was handled already"
	}
	note, _ := prismNote(e, rvw.ID) // an edit: Team decides nothing here, so doubt costs nothing
	note.Body = strings.TrimSpace(stripComments(rvw.Body))
	markPersonEdited(kindReview, repoKey(e.Owner, e.Name), rvw.ID, "")
	if rv := prismReviewOf(e); rv != nil {
		rv.mu.Lock()
		rv.ReviewEdits = append(rv.ReviewEdits, note)
		rv.mu.Unlock()
		rv.save()
	}
	e.once()
	return 200, "prism's review edited by " + note.who() + ": kept, prism doesn't edit it again"
}

// hookPrismReviewDismissed: one of prism's reviews was dismissed (pull_request_review "dismissed").
func hookPrismReviewDismissed(e *hookEvent) (int, string) {
	rvw := e.H.Review
	if handledOnce(kindReview, hookObject(e), "dismissed") {
		return 200, "this dismissal of prism's review was handled already"
	}
	fps, err := reviewFingerprints(e)
	if err != nil && classifyErr(err).Class == classPermanent { // retrying won't help (a missing permission): said, not retried
		return 200, "couldn't read the dismissed review's comments from GitHub, so its findings weren't marked: " + err.Error()
	}
	if err != nil { // the delivery is retried by recovery.go (the event inbox): nothing was marked yet
		return 503, "couldn't read the dismissed review's comments from GitHub: " + err.Error()
	}
	note, err := prismNote(e, rvw.ID)
	if err != nil {
		return noteUndecided(e, err)
	}
	note.Head = rvw.CommitID
	ds := map[string]Decision{} // the newest copy of each finding teaches
	n := 0
	for fp := range fps {
		n += markFindings(e.Owner, e.Name, e.Num, fp, rvw.CommitID, func(f *Finding) bool {
			if f.ReviewDismissed != nil {
				return false
			}
			nn := note
			f.ReviewDismissed = &nn
			return true
		}, func(rv *Review, f *Finding) {
			d := newDecision(rv, f, "dismissed")
			d.Source, d.By = "review_dismissed", note.By
			ds[fp] = d
		})
	}
	if n > 0 && note.Team {
		var out []Decision
		for _, d := range ds {
			out = append(out, d)
		}
		if len(out) > 0 {
			recordDecisions(out[0].Repo, out...)
		}
		refreshGate(e.Owner, e.Name, e.Num, rvw.CommitID)
	}
	e.once()
	return 200, fmt.Sprintf("prism's review dismissed by %s: %d %s marked, not posted again on this head", note.who(), n, plural(n, "finding", "findings"))
}

// ---- helpers ----

// prKey names a pull request in hook_handled.
func prKey(owner, name string, num int) string { return repoKey(owner, name) + "#" + strconv.Itoa(num) }

// oldBody is what an edited comment said before (changes.body.from), "" when the payload doesn't say.
func oldBody(e *hookEvent) string {
	if ch := e.H.Changes; ch != nil && ch.Body != nil {
		return ch.Body.From
	}
	return ""
}

// findingFP is the finding prism's review comment is about: its marker, now or before the edit (a person may have
// taken it out), or the finding whose thread starts with this comment (the watcher keeps its id).
func findingFP(e *hookEvent) string {
	if e.commentKind() != kindReviewComment || e.H.Comment == nil {
		return ""
	}
	for _, b := range []string{e.H.Comment.Body, oldBody(e)} {
		if ms := fpMarkerLine.FindAllStringSubmatch(b, -1); len(ms) > 0 {
			return ms[len(ms)-1][1]
		}
	}
	if strings.Contains(e.H.Comment.Body, "prism:reply") || strings.Contains(e.H.Comment.Body, "prism:mention") {
		return "" // a reply in the thread, not the finding itself
	}
	if fp, ok := personEdited(kindReviewComment, e.H.Comment.ID); ok && fp != "" {
		return fp
	}
	fp := ""
	markPR(e.Owner, e.Name, e.Num, func(rv *Review, _ bool) bool {
		for _, f := range rv.Findings {
			if f.Thread != nil && f.Thread.Comment == e.H.Comment.ID {
				fp = f.Fingerprint
			}
		}
		return false
	})
	return fp
}

// markPR runs mark on every review of the pull request, oldest first (newest says which is the last), each under its
// lock, and saves those it changed.
func markPR(owner, name string, num int, mark func(rv *Review, newest bool) bool) {
	rvs := reviewsOfPR(owner, name, num)
	for i, rv := range rvs {
		rv.mu.Lock()
		changed := mark(rv, i == len(rvs)-1)
		rv.mu.Unlock()
		if changed {
			rv.save()
		}
	}
}

// markFindings runs mark on every copy of finding fp in the pull request's reviews (only those of head, when given)
// and returns how many it changed. each, when given, sees every copy mark changed, oldest review first.
func markFindings(owner, name string, num int, fp, head string, mark func(*Finding) bool, each ...func(*Review, *Finding)) int {
	n := 0
	markPR(owner, name, num, func(rv *Review, _ bool) bool {
		if head != "" && rv.PR.HeadSHA != "" && rv.PR.HeadSHA != head {
			return false
		}
		changed := false
		for _, f := range rv.Findings {
			if f.Fingerprint == fp && mark(f) {
				changed = true
				n++
				for _, fn := range each {
					fn(rv, f)
				}
			}
		}
		return changed
	})
	return n
}

// reviewHeadOrTrigger is the head a review is about: fetched, or (still starting) the one its push named.
func reviewHeadOrTrigger(rv *Review) string {
	if rv.PR.HeadSHA == "" && rv.Trigger != nil {
		return rv.Trigger.Head
	}
	return rv.PR.HeadSHA
}

// markPersonEdited records that a person edited prism's comment (kind and id as GitHub numbers it), with the finding
// it is about when it is one: prism never edits it again, and the watcher still finds the finding's thread when they
// took the marker out (editedFP).
func markPersonEdited(kind, repo string, id int64, fp string) {
	if fp == "" {
		fp = "-"
	}
	handleOnce("prism_edited", repo, postedKey(kind, id), fp)
}

// personEdited: a person edited this comment or review of prism's (markPersonEdited), and the finding it is about
// ("" when none).
func personEdited(kind string, id int64) (string, bool) {
	if pool() == nil || id == 0 {
		return "", false
	}
	var fp string
	err := dbScan(`SELECT version FROM hook_handled WHERE kind = 'prism_edited' AND object = $1 ORDER BY at DESC LIMIT 1`, []any{postedKey(kind, id)}, &fp)
	if err != nil {
		if !noRows(err) {
			log.Printf("was prism's comment %s edited: %v", postedKey(kind, id), err)
		}
		return "", false
	}
	if fp == "-" {
		fp = ""
	}
	return fp, true
}

// editedFP is the finding of a review thread whose first comment is prism's, edited by a person who took its marker
// out (markPersonEdited kept the fingerprint). Only a comment by prism's account counts.
func editedFP(first ghThreadComment, me string) string {
	if me == "" || !sameLogin(first.Author.Login, me) {
		return ""
	}
	fp, _ := personEdited(kindReviewComment, first.DatabaseID)
	return fp
}

// editedSummaryIDs are prism's summary comments on the pull request a person edited (they may have taken the marker
// out): upsertSticky still finds and replaces them.
func editedSummaryIDs(owner, name string, num int) map[int64]bool {
	out := map[int64]bool{}
	if pool() == nil {
		return out
	}
	err := dbRows(`SELECT object FROM hook_handled WHERE kind = 'summary_edited' AND version = $1`, []any{prKey(owner, name, num)}, func(r pgx.Rows) error {
		var o string
		if err := r.Scan(&o); err != nil {
			return err
		}
		if id, err := strconv.ParseInt(strings.TrimPrefix(o, kindIssueComment+":"), 10, 64); err == nil {
			out[id] = true
		}
		return nil
	})
	if err != nil {
		log.Printf("edited summary comments of %s: %v", prKey(owner, name, num), err)
	}
	return out
}

// prismReviewOf is the review in prism that posted the GitHub review of the event: by the review's address (its
// first post, or one of the findings posted later), or by the outbox marker in its body, now or before the edit.
func prismReviewOf(e *hookEvent) *Review {
	id := e.H.Review.ID
	var found *Review
	markPR(e.Owner, e.Name, e.Num, func(rv *Review, _ bool) bool {
		if s := rv.Submitted; s != nil {
			for _, u := range append([]string{s.URL}, s.More...) {
				if m := reviewURLID.FindStringSubmatch(u); m != nil && m[1] == strconv.FormatInt(id, 10) {
					found = rv
				}
			}
		}
		return false
	})
	if found != nil {
		return found
	}
	for _, b := range []string{e.H.Review.Body, oldBody(e)} {
		if m := reviewIDMarker.FindStringSubmatch(b); m != nil {
			if rv := getReview(m[1]); rv != nil {
				return rv
			}
		}
	}
	return nil
}

// reviewFingerprints are the findings a review of prism's carried: the markers of its inline comments (read from
// GitHub: the payload has only the body) and those its body lists. A review GitHub no longer has (404) has its body.
func reviewFingerprints(e *hookEvent) (map[string]bool, error) {
	out := map[string]bool{}
	for _, m := range sfpMarker.FindAllStringSubmatch(e.H.Review.Body, -1) {
		out[m[1]] = true
	}
	me := e.prism()
	gh := newGH()
	for page := 1; ; page++ {
		var cs []ghComment
		err := gh.do("GET", fmt.Sprintf("repos/%s/%s/pulls/%d/reviews/%d/comments?per_page=100&page=%d", e.Owner, e.Name, e.Num, e.H.Review.ID, page), nil, &cs)
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			break
		}
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			if !isPrismComment(kindReviewComment, c.ID, c.User.Login, c.Body, me) {
				continue
			}
			if ms := fpMarkerLine.FindAllStringSubmatch(c.Body, -1); len(ms) > 0 {
				out[ms[len(ms)-1][1]] = true
			}
		}
		if len(cs) < 100 {
			break
		}
	}
	return out, nil
}

// prismSetAside: a person who can push to the repository removed prism's comment for f, or dismissed the review that
// carried it: the commit-status gate doesn't count it (gateCounts).
func prismSetAside(f *Finding) bool {
	return (f.Removed != nil && f.Removed.Team) || (f.ReviewDismissed != nil && f.ReviewDismissed.Team)
}

// goneFromPR: prism's comment for f was deleted on the pull request, or the review that carried it dismissed: it is
// never posted again there (submitReview, postMore).
func goneFromPR(f *Finding) bool { return f.Removed != nil || f.ReviewDismissed != nil }

// refreshGate sets the commit status again from the newest finished review of the pull request, when it reviewed
// head ("" for any): what a person removed or dismissed no longer counts.
func refreshGate(owner, name string, num int, head string) {
	runs := doneRunsOf(owner, name, num, "")
	if len(runs) == 0 {
		return
	}
	rv := runs[0]
	rv.mu.Lock()
	ok := head == "" || rv.PR.HeadSHA == head
	rv.mu.Unlock()
	if ok {
		statusDone(rv)
	}
}

// stickyHeld says whether prism's summary comment may be posted for r now, and the note it carries. A person deleted
// it: not again for the same head (a review of a new head posts a new one, and the record is cleared). A person
// edited it: this update replaces their text, and says so.
func stickyHeld(r *Review) (skip bool, note string) {
	r.mu.Lock()
	owner, name, num, head := r.PR.Owner, r.PR.Repo, r.PR.Number, reviewHeadOrTrigger(r)
	r.mu.Unlock()
	var gone, edited *PrismNote
	rvs := reviewsOfPR(owner, name, num)
	for _, o := range rvs {
		o.mu.Lock()
		if o.SummaryGone != nil {
			gone = o.SummaryGone
		}
		if o.SummaryEdited != nil {
			edited = o.SummaryEdited
		}
		o.mu.Unlock()
	}
	if gone != nil {
		if head == "" || head == gone.Head {
			return true, ""
		}
		clearSummaryGone(owner, name, num) // a new head: a new summary comment
		edited = nil
	}
	if edited != nil {
		note = "<sub>A person edited this summary; prism's next update replaced it.</sub>"
	}
	return false, note
}

// clearSummaryGone forgets that prism's summary comment was deleted (and edited): the next post is a new comment.
func clearSummaryGone(owner, name string, num int) {
	markPR(owner, name, num, func(rv *Review, _ bool) bool {
		changed := rv.SummaryGone != nil || rv.SummaryEdited != nil
		rv.SummaryGone, rv.SummaryEdited = nil, nil
		return changed
	})
}

// diagramsMarker marks the comment Post diagrams puts on a pull request as prism's (ownMarker).
const diagramsMarker = "<!-- prism:diagrams -->"

var commentURL = regexp.MustCompile(`#(?:issuecomment-|discussion_r)(\d+)$`)

// commentURLID reads a comment's id from the address GitHub gives it (0: none there).
func commentURLID(url string) int64 {
	m := commentURL.FindStringSubmatch(url)
	if m == nil {
		return 0
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	return id
}

// putDiagrams edits prism's diagrams comment id (0: none known) or, when there is none or it is gone (a person deleted
// it), posts a new one: never two of them. Any other failed edit is an error, not a new comment, and before posting,
// and again after a failed post, the pull request is read for a diagrams comment prism has no record of (GitHub took
// it and the answer was lost). Through the posting module (own.go). A variable so tests never reach GitHub.
var putDiagrams = func(owner, name string, num int, id int64, body string) (ghPosted, error) {
	edit := func(id int64) (gone bool, err error) {
		err = editCommentText(owner, name, kindIssueComment, id, body)
		var ae *APIError
		return errors.As(err, &ae) && (ae.Status == 404 || ae.Status == 410), err
	}
	if id != 0 {
		gone, err := edit(id)
		if !gone {
			return ghPosted{ID: id}, err
		}
		log.Printf("diagrams comment %d on %s/%s#%d is gone: %v", id, owner, name, num, err)
	}
	on, err := diagramsOnPR(owner, name, num, id)
	if err != nil { // without knowing what is on the PR, posting could repeat it
		return ghPosted{}, fmt.Errorf("reading the pull request's comments: %w", err)
	}
	if on.ID != 0 {
		if gone, err := edit(on.ID); !gone {
			return on, err
		}
	}
	out, err := postConversationComment(owner, name, num, body)
	if err != nil {
		if on, rerr := diagramsOnPR(owner, name, num, id, on.ID); rerr == nil && on.ID != 0 {
			return on, nil
		}
	}
	return out, err
}

// diagramsOnPR is prism's newest diagrams comment on the pull request, found by its marker (ID 0: none). One a person
// edited is theirs now, and those in not are known to be gone: neither counts.
func diagramsOnPR(owner, name string, num int, not ...int64) (ghPosted, error) {
	me := prismLogin()
	if me == "" { // anyone can paste the marker into a comment
		return ghPosted{}, errors.New("prism's login can't be read right now; try again")
	}
	var cs []ghComment
	if err := retryBlip(context.Background(), func() (err error) {
		cs, err = prCommentsErr(newGH(), owner, name, num)
		return err
	}); err != nil {
		return ghPosted{}, err
	}
	var out ghPosted
	for _, c := range cs {
		if c.kind() != kindIssueComment || c.ID <= out.ID || slices.Contains(not, c.ID) || !strings.Contains(c.Body, diagramsMarker) ||
			!isPrismComment(kindIssueComment, c.ID, c.User.Login, c.Body, me) {
			continue
		}
		if _, ok := personEdited(kindIssueComment, c.ID); !ok {
			out = ghPosted{ID: c.ID, HTMLURL: c.HTMLURL}
		}
	}
	return out, nil
}

// postDiagrams puts the explainer's diagrams of the newest finished review on its pull request again, for a
// person: the summary comment when the repository has it (the diagrams are in it), otherwise one comment of their
// own, edited on a second press (a newer review's too) unless a person edited it. It returns the comment's address.
func postDiagrams(rv *Review) (string, error) {
	rv.mu.Lock()
	owner, name, num, head, ex, exErr := rv.PR.Owner, rv.PR.Repo, rv.PR.Number, rv.PR.HeadSHA, rv.Explainer, rv.ExplainErr
	rv.mu.Unlock()
	lines := diagramsSection(ex, exErr)
	if len(lines) == 0 {
		return "", codeErr{409, "this review has no explainer yet: generate it first"}
	}
	if wantsSticky(rv) {
		clearSummaryGone(owner, name, num)
		if err := postSticky(rv); err != nil {
			return "", codeErr{502, "couldn't post the diagrams: " + postWhy(err)}
		}
		rv.mu.Lock()
		defer rv.mu.Unlock()
		return rv.Sticky, nil
	}
	at := head
	if len(at) > 7 {
		at = at[:7]
	}
	// not the review's own marker (reviewMarker): Post review would take this comment for the review, and post nothing
	body := fmt.Sprintf("**prism's diagrams of `%s`**\n%s\n%s", at, safeText(strings.Join(lines, "\n")), diagramsMarker)
	unlock := lockPRPosts(owner, name, num)
	defer unlock()
	// under the lock: a newer review may have finished, and put its diagrams in the same comment, while this waited
	if newer := newerReview(rv); newer != "" {
		return "", codeErr{409, "post from the newest review of this pull request (" + newer + ")"}
	}
	rv.mu.Lock()
	id, url := rv.DiagramsID, rv.DiagramsURL
	rv.mu.Unlock()
	if _, ok := personEdited(kindIssueComment, id); ok { // theirs stays: a new comment
		id, url = 0, ""
	}
	out, err := putDiagrams(owner, name, num, id, body)
	if err != nil {
		return "", codeErr{502, "couldn't post the diagrams: " + postWhy(err)}
	}
	if out.ID != id || out.HTMLURL != "" {
		url = out.HTMLURL
	}
	rv.mu.Lock()
	rv.DiagramsID, rv.DiagramsURL = out.ID, cmp.Or(url, rv.PR.URL) // posted, its answer lost: the PR shows it
	url = rv.DiagramsURL
	rv.mu.Unlock()
	rv.save()
	return url, nil
}

// prismOwnRoutes: Post summary, for a summary comment a person deleted, and Post diagrams, for the explainer's
// diagrams of a finished review (deleted with the review that carried them, or never posted).
func prismOwnRoutes(api registrar) {
	api("POST /api/reviews/{id}/diagrams", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		if !mayPost(whoFrom(r)) {
			return nil, codeErr{403, "sign in to post the diagrams"}
		}
		rv.mu.Lock()
		owner, name, num, done := rv.PR.Owner, rv.PR.Repo, rv.PR.Number, rv.Status == "done" && !rv.Replay
		rv.mu.Unlock()
		if !done {
			return nil, codeErr{409, "only a finished review can post its diagrams"}
		}
		// the diagrams show the pull request's code: an older review's are of an older head
		if newer := newerReview(rv); newer != "" {
			return nil, codeErr{409, "post from the newest review of this pull request (" + newer + ")"}
		}
		if err := checkPostable(owner, name, num); err != nil {
			return nil, err
		}
		noteAudit(r, "", "pr", fmt.Sprintf("%s/%s#%d", owner, name, num), "diagrams", true)
		url, err := postDiagrams(rv)
		if err != nil {
			return nil, err
		}
		return map[string]string{"url": url}, nil
	})

	api("POST /api/reviews/{id}/summary", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		if !mayPost(whoFrom(r)) {
			return nil, codeErr{403, "sign in to post the summary"}
		}
		rv.mu.Lock()
		owner, name, num, done := rv.PR.Owner, rv.PR.Repo, rv.PR.Number, rv.Status == "done" && !rv.Replay
		rv.mu.Unlock()
		if !done {
			return nil, codeErr{409, "only a finished review can post its summary"}
		}
		// the summary speaks for the pull request: an older review's findings at an older head must never replace it
		if newer := newerReview(rv); newer != "" {
			return nil, codeErr{409, "post from the newest review of this pull request (" + newer + ")"}
		}
		if err := checkPostable(owner, name, num); err != nil {
			return nil, err
		}
		noteAudit(r, "", "pr", fmt.Sprintf("%s/%s#%d", owner, name, num), "summary", true)
		clearSummaryGone(owner, name, num)
		if err := postSticky(rv); err != nil {
			return nil, codeErr{502, "couldn't post the summary: " + postWhy(err)}
		}
		rv.mu.Lock()
		url := rv.Sticky
		rv.mu.Unlock()
		return map[string]string{"url": url}, nil
	})
}
