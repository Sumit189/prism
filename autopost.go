package main

// Automatic posting: when a review finishes, prism posts its findings on the pull request itself: the verified
// findings the gates preselected, as inline comments, with the summary. No one has to triage first. A finding already
// on the PR (same fingerprint, from prism's own account) is never posted twice; the gates drop it.
//
// Nobody presses Submit: when there is nothing new to post, the review is settled with the reason. An admin can turn
// automatic posting off for everyone (Models and posting) or hold one repository's comments for a person; then, or
// when prism's own post fails, the app shows that person the Post step.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sort"
	"strings"
	"time"
)

// autoPostWanted: a finished review nobody posted yet, where posting is on. A review held for a person is marked
// manual, so the app shows it the Post step.
func autoPostWanted(r *Review) bool {
	r.mu.Lock()
	ok := r.Status == "done" && r.Submitted == nil && !r.deleted
	owner, name := r.PR.Owner, r.PR.Repo
	r.mu.Unlock()
	if !ok {
		return false
	}
	c, listed := repoConfig(owner, name)
	if getSettings().ManualPost || (listed && c.Hold) {
		r.mu.Lock()
		r.Manual = true
		r.mu.Unlock()
		r.save()
		return false
	}
	return true
}

const replayNote = "an eval replay of a recorded head is never posted"

// settle closes a review prism decided not to post: nobody has to press anything, and it says why.
func settle(r *Review, why string) {
	r.mu.Lock()
	r.Deferred = false
	if r.Submitted == nil {
		r.Submitted = &Submitted{At: time.Now().Format(time.RFC3339), Auto: true, None: why}
	}
	r.mu.Unlock()
	r.save()
	r.emit(Event{Message: "Nothing posted: " + why})
}

// prOthers is what the other reviews of r's PR say: is a newer one (by creation order) done or still running, was
// one posted already, and which older ones wait for this one (Deferred).
type prOthers struct {
	newerDone, newerRunning, posted bool
	waiting                         []*Review // older, done, deferred: newest first
}

func otherReviews(r *Review) prOthers {
	r.mu.Lock()
	owner, name, num, seq, at := r.PR.Owner, r.PR.Repo, r.PR.Number, r.seq, r.CreatedAt
	r.mu.Unlock()
	var others []*Review
	for _, o := range reviewsOfPR(owner, name, num) {
		if o != r {
			others = append(others, o)
		}
	}
	var out prOthers
	for _, o := range others {
		o.mu.Lock()
		if strings.EqualFold(o.PR.Owner, owner) && strings.EqualFold(o.PR.Repo, name) && o.PR.Number == num && !o.deleted && !o.Replay {
			after := createdAfter(o.CreatedAt, o.seq, at, seq)
			out.newerDone = out.newerDone || (after && o.Status == "done")
			out.newerRunning = out.newerRunning || (after && o.Status == "running")
			out.posted = out.posted || (o.Submitted != nil && o.Submitted.None == "")
			if !after && o.Deferred && o.Status == "done" && o.Submitted == nil {
				out.waiting = append(out.waiting, o)
			}
		}
		o.mu.Unlock()
	}
	sort.Slice(out.waiting, func(i, j int) bool { return out.waiting[i].seq > out.waiting[j].seq })
	return out
}

// createdAfter orders two reviews by creation time (parsed: offsets differ across DST or a moved machine), then by
// creation order in this process.
func createdAfter(a string, aSeq uint64, b string, bSeq uint64) bool {
	ta, err1 := time.Parse(time.RFC3339, a)
	tb, err2 := time.Parse(time.RFC3339, b)
	if err1 == nil && err2 == nil && !ta.Equal(tb) {
		return ta.After(tb)
	}
	if err1 != nil || err2 != nil {
		if a != b {
			return a > b
		}
	}
	return aSeq > bSeq
}

// postedOnPR: what prism's own comments on the PR already carry, read just before posting (another review may have
// posted since this one's gates ran): fingerprints on lines, and those listed in a summary. A variable so tests never
// reach GitHub.
var postedOnPR = func(owner, name string, num int) (lines map[string]bool, summaries map[string]string, err error) {
	for try := 0; ; try++ {
		if lines, summaries, err = prismMarkers(newGH(), owner, name, num); err == nil || try == 2 || !transientGH(err) {
			return
		}
		time.Sleep(time.Duration(2<<try) * time.Second)
	}
}

// transientGH: worth trying again (GitHub busy or rate-limited, or the network), unlike a missing PR or a bad token.
func transientGH(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status >= 500 || ae.Status == 429 || (ae.Status == 403 && strings.Contains(strings.ToLower(ae.Msg), "rate limit"))
	}
	var ne net.Error
	// a connection cut mid-answer or a timeout is worth another try; missing credentials or too many comments aren't
	return errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded)
}

// autoPost runs when any review ends. The newest finished review of a PR speaks for it: an older one's lines may
// have moved. One that finishes while a newer review still runs waits (Deferred) and is posted only if that newer
// review doesn't finish.
func autoPost(r *Review) {
	r.mu.Lock()
	ended, replay := r.Status != "done" && r.Status != "running", r.Replay
	r.mu.Unlock()
	if replay { // eval -live replays an old head: never posted, never stands in for a real review
		if !ended {
			settle(r, replayNote)
		}
		return
	}
	if ended { // failed or stopped: an older review waiting for this one speaks after all
		if w := otherReviews(r).waiting; len(w) > 0 {
			w[0].mu.Lock()
			w[0].Deferred = false
			w[0].mu.Unlock()
			autoPost(w[0])
		}
		return
	}
	if !autoPostWanted(r) {
		r.mu.Lock()
		held := r.Manual
		r.mu.Unlock()
		if held { // older reviews that waited for this one are held for a person too
			for _, w := range otherReviews(r).waiting {
				w.mu.Lock()
				w.Manual, w.Deferred = true, false
				w.mu.Unlock()
				w.save()
			}
		}
		return
	}
	switch o := otherReviews(r); {
	case o.newerDone:
		settle(r, "a newer review of this pull request posts instead")
		return
	case o.newerRunning:
		r.mu.Lock()
		r.Deferred = true
		r.mu.Unlock()
		r.save()
		r.emit(Event{Message: "A newer review of this pull request is running; it posts instead, unless it doesn't finish"})
		return
	}
	handOff := false // set when this review couldn't post: the reviews waiting for it go to a person too
	defer func() {   // older reviews that waited for this one are settled by it
		for _, w := range otherReviews(r).waiting {
			if handOff {
				w.mu.Lock()
				w.Manual, w.Deferred = true, false
				w.mu.Unlock()
				w.save()
				w.emit(Event{Message: "The newer review of this pull request couldn't post; this one waits for a person"})
				continue
			}
			settle(w, "a newer review of this pull request posts instead")
		}
	}()
	r.mu.Lock()
	owner, name, num := r.PR.Owner, r.PR.Repo, r.PR.Number
	cands := map[string]string{} // finding id -> fingerprint
	bodies := map[string]string{}
	raised := 0 // found again, and already commented on by an earlier review
	for _, f := range r.Findings {
		if f.Selected && f.Status == "verified" && f.InDiff {
			bodies[f.ID], cands[f.ID] = f.Comment, f.Fingerprint
		}
		if f.Status == "skipped" && f.VerifierReason == alreadyRaised {
			raised++
		}
	}
	// what only the summary carries, and under which heading: new if no summary on the PR said it that way yet
	summaryOnly := map[string]string{}
	for _, f := range r.Findings {
		if e := summaryEntry(f); e != "" {
			summaryOnly[f.Fingerprint] = e
		}
	}
	body := r.SummaryBody
	r.mu.Unlock()
	on, said, err := postedOnPR(owner, name, num)
	if err != nil { // without knowing what is on the PR, posting could repeat it: a person decides
		r.mu.Lock()
		msg := "couldn't read the pull request's comments: " + err.Error()
		r.PostError = msg
		r.mu.Unlock()
		r.save()
		handOff = true
		log.Printf("auto-post %s: %v", r.ID, err)
		r.emit(Event{Message: "Couldn't post the review on GitHub: " + msg})
		return
	}
	for id, fp := range cands {
		if on[fp] {
			delete(bodies, id)
		}
	}
	summaryNews := false
	for fp, e := range summaryOnly {
		summaryNews = summaryNews || !(on[fp] || said[fp] == e || said[fp] == "v")
	}
	if len(bodies) == 0 && (wantsSticky(r) || (otherReviews(r).posted && !summaryNews)) {
		why := "no new comments; prism's summary on the pull request covers it"
		if len(cands)+raised > 0 {
			why = "what it found is already commented on the pull request"
		}
		settle(r, why)
		return
	}
	if wantsSticky(r) {
		body = fmt.Sprintf("prism found %d %s worth fixing; they are on the lines below. The full summary is in prism's comment on this pull request.",
			len(bodies), plural(len(bodies), "issue", "issues"))
	}
	_, err = submitReview(r, "COMMENT", body, bodies, true)
	otherDone := true
	var closed prClosedErr
	isClosed := errors.As(err, &closed)
	if ce := (codeErr{}); !isClosed && errors.As(err, &ce) && ce.code == 409 {
		otherDone = waitPosting(r) // a person's post is in flight: what matters is whether it lands
	}
	r.mu.Lock()
	r.PostError = ""
	if err != nil && r.Submitted == nil && isClosed {
		// not posted, and not settled either: the review waits for a person, shown again if the PR is reopened
		r.PostError, r.Manual = "the pull request was "+closedWord(closed.state)+" before prism posted this review", true
		handOff = true
	} else if err != nil && r.Submitted == nil {
		r.PostError = err.Error() // the app offers Post to a person
		if ce := (codeErr{}); errors.As(err, &ce) && ce.code == 409 {
			r.PostError = "a person was posting this review at the same moment, and that post didn't land; post it again"
			if !otherDone {
				r.PostError = "a person is still posting this review; check GitHub before posting it again"
			}
		}
		handOff = true
	}
	postedAnyway := err != nil && r.Submitted != nil // a person posted it at the same moment
	if postedAnyway {
		r.PostError, handOff = "", false
	}
	shown := r.PostError
	r.mu.Unlock()
	r.save()
	switch {
	case isClosed && !postedAnyway:
		log.Printf("auto-post %s: %v", r.ID, err)
		r.emit(Event{Message: "Not posted: " + shown})
	case err != nil && !postedAnyway:
		log.Printf("auto-post %s: %v", r.ID, err)
		r.emit(Event{Message: "Couldn't post the review on GitHub: " + shown})
	}
}

// waitPosting waits for another post of r to finish: up to five minutes, more than two GitHub timeouts and saving.
// It reports whether that post finished.
func waitPosting(r *Review) bool {
	for i := 0; i < 600; i++ {
		r.mu.Lock()
		busy := r.posting
		r.mu.Unlock()
		if !busy {
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
