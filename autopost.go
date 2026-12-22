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
	"hash/fnv"
	"log"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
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

// settle closes a review prism decided not to post: nobody has to press anything, and it says why. url is prism's
// "nothing new" post on the pull request, when it made (or edited) one.
func settle(r *Review, why, url string) {
	r.mu.Lock()
	r.Deferred = false
	if r.Submitted == nil {
		r.Submitted = &Submitted{URL: url, At: time.Now().Format(time.RFC3339), Auto: true, None: why}
	}
	r.mu.Unlock()
	r.save()
	if url != "" {
		r.emit(Event{Message: "Nothing new to post: " + why + ". prism said so on the pull request, with the diagrams"})
		return
	}
	r.emit(Event{Message: "Nothing posted: " + why})
}

// postLocks: one post at a time per pull request, from reading what prism's comments on it carry to posting, so two
// reviews of it (prism's own post of one, a person's "Post comment" on another) never put the same finding on it twice.
// A fixed set of locks, picked by a hash of the pull request: a map of one lock per pull request ever posted to would
// only grow in a process that runs for months. Two pull requests sharing a lock just take turns (no path holds two).
var postLocks [64]sync.Mutex

// lockPRPosts takes the pull request's posting lock and returns its release.
func lockPRPosts(owner, repo string, num int) func() {
	m := prLock(postLocks[:], owner, repo, num)
	m.Lock()
	return m.Unlock
}

// prLock is the pull request's lock among locks.
func prLock(locks []sync.Mutex, owner, repo string, num int) *sync.Mutex {
	h := fnv.New32a()
	fmt.Fprintf(h, "%s/%s#%d", strings.ToLower(owner), strings.ToLower(repo), num)
	return &locks[h.Sum32()%uint32(len(locks))]
}

// markOnPR notes findings of r left out of a post because prism's comment for them is on the pull request already.
func markOnPR(r *Review, ids []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.Findings {
		if slices.Contains(ids, f.ID) {
			f.OnPR = true
		}
	}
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
// A blip in the network is tried again in place (retryBlip); anything longer is the outbox's to retry (recovery.go).
var postedOnPR = func(owner, name string, num int) (lines map[string]bool, summaries map[string]string, err error) {
	err = retryBlip(context.Background(), func() (e error) {
		lines, summaries, e = prismMarkers(newGH(), owner, name, num)
		return e
	})
	return
}

// autoPost runs when any review ends. The newest finished review of a PR speaks for it: an older one's lines may
// have moved. One that finishes while a newer review still runs waits (Deferred) and is posted only if that newer
// review doesn't finish.
func autoPost(r *Review) {
	// the summary comment is drawn last, on every path, once the post settled and the PR's lock is released: one
	// write with the final state, not one at the review's end and another after the post (stickyDone isn't a doneHook).
	// It is due from here on: a stop anywhere before it still brings the comment up to date at the next start
	stickyDue(r)
	defer stickyDone(r)
	r.mu.Lock()
	ended, replay := r.Status != "done" && r.Status != "running", r.Replay
	r.mu.Unlock()
	if replay { // eval -live replays an old head: never posted, never stands in for a real review
		if !ended {
			settle(r, replayNote, "")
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
		settle(r, "a newer review of this pull request posts instead", "")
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
			settle(w, "a newer review of this pull request posts instead", "")
		}
	}()
	r.mu.Lock()
	owner, name, num := r.PR.Owner, r.PR.Repo, r.PR.Number
	cands := map[string]string{} // finding id -> fingerprint
	bodies := map[string]string{}
	raised := 0 // found again, and already commented on by an earlier review
	for _, f := range r.Findings {
		if f.Selected && f.Status == "verified" && f.InDiff && !goneFromPR(f) {
			bodies[f.ID], cands[f.ID] = f.Comment, f.Fingerprint
		}
		if f.Status == "skipped" && f.VerifierReason == alreadyRaised {
			raised++
		}
	}
	// what only the summary carries, and under which heading: new if no summary on the PR said it that way yet
	summaryOnly := map[string]string{}
	for _, f := range r.Findings {
		if e := summaryEntry(f); e != "" && !setAsideOutcome(f.Outcome) {
			summaryOnly[f.Fingerprint] = e
		}
	}
	head := r.PR.HeadSHA
	r.mu.Unlock()
	// from reading what is on the PR to posting, no other post to it: a person's "Post comment" can't land the same
	// finding in between (released before the deferred settling of the reviews that waited for this one)
	defer lockPRPosts(owner, name, num)()
	// the outbox: the intent is recorded before GitHub is called, and what is on the PR is read before posting, so a
	// retry or a restart never posts this review twice (recovery.go)
	postBegin(r, postIntent{Head: head, Findings: slices.Sorted(maps.Values(cands)), Summary: true})
	on, said, err := postedOnPR(owner, name, num)
	if err != nil { // without knowing what is on the PR, posting could repeat it: retried, or a person decides
		r.mu.Lock()
		msg := "couldn't read the pull request's comments: " + err.Error()
		r.mu.Unlock()
		log.Printf("auto-post %s: %v", r.ID, err)
		if postEnded(r, err) {
			r.save()
			r.emit(Event{Message: "Couldn't read the pull request's comments; prism tries again by itself"})
			return
		}
		r.mu.Lock()
		r.PostError = msg
		r.mu.Unlock()
		r.save()
		handOff = true
		r.emit(Event{Message: "Couldn't post the review on GitHub: " + msg})
		return
	}
	if postLanded(r, on, said, "", nil, true) { // an earlier attempt landed: recorded, not posted again
		return
	}
	var already []string
	for id, fp := range cands {
		if on[fp] {
			delete(bodies, id)
			already = append(already, id)
		}
	}
	markOnPR(r, already)
	summaryNews := false
	for fp, e := range summaryOnly {
		summaryNews = summaryNews || !(on[fp] || said[fp] == e || said[fp] == "v")
	}
	if len(bodies) == 0 && (wantsSticky(r) || (otherReviews(r).posted && !summaryNews)) {
		why := "no new comments; prism's summary on the pull request covers it"
		if len(cands)+raised > 0 {
			why = "what it found is already commented on the pull request"
		}
		if wantsSticky(r) { // prism's summary comment says so, with the diagrams: drawn again now that it is settled
			settle(r, why, "")
			postEnded(r, nil)
			return
		}
		// once, then edited on later runs (postNothingNew). A limit or a blip leaves the review unsettled for the
		// outbox to say it later, diagrams and all; a permanent failure settles it without the note, as an event
		if err := sayNothingNew(r, why); err != nil && classifyErr(err).Class != classPermanent && postEnded(r, err) {
			r.save()
			r.emit(Event{Message: "Couldn't say on the pull request that nothing is new yet; prism tries again by itself"})
			return
		} else if err != nil {
			settle(r, why, "")
		}
		postEnded(r, nil)
		return
	}
	// body "": submitReview reads the summary (or, with the summary comment, counts the comments) once it holds the
	// posting guard, so a finding bypassed while this read the pull request leaves it
	_, err = submitReview(r, "COMMENT", "", bodies, true)
	otherDone := true
	var closed prClosedErr
	isClosed := errors.As(err, &closed)
	if ce := (codeErr{}); !isClosed && errors.As(err, &ce) && ce.code == 409 {
		otherDone = waitPosting(r) // a person's post is in flight: what matters is whether it lands
	}
	conflict := false // a person's post at the same moment: theirs decides
	if ce := (codeErr{}); errors.As(err, &ce) && ce.code == 409 {
		conflict = true
	}
	retried := err != nil && !isClosed && !conflict && postEnded(r, err) // a limit or a blip: the outbox posts it later
	if err == nil || conflict {
		postEnded(r, nil)
	}
	r.mu.Lock()
	r.PostError = ""
	if retried && r.Submitted == nil {
		r.mu.Unlock()
		r.save()
		log.Printf("auto-post %s: %v (retried)", r.ID, err)
		r.emit(Event{Message: "Couldn't post the review on GitHub yet; prism tries again by itself"})
		return
	}
	if err != nil && r.Submitted == nil && isClosed {
		// not posted, and not settled either: the review waits for a person, shown again if the PR is reopened
		r.PostError, r.Manual = "the pull request was "+closedWord(closed.state)+" before prism posted this review", true
		handOff = true
		workDone("post", r.ID) // nothing left to retry: a person decides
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

// stickyReviewBody is the body of prism's review when its summary comment carries the summary: n inline comments.
func stickyReviewBody(n int) string {
	return fmt.Sprintf("prism found %d %s worth fixing; they are on the lines below. The full summary is in prism's comment on this pull request.",
		n, plural(n, "issue", "issues"))
}

// sayNothingNew settles r with nothing new to post, and says so on the pull request with the diagrams of this head
// (or why there are none). It runs inside r's posting guard, so a person's post of r can't land in between and its
// address is never mixed up with theirs: if a person is posting r, their post speaks for it. A failed post leaves r
// unsettled, and its error is the caller's to retry or settle.
func sayNothingNew(r *Review, why string) error {
	r.mu.Lock()
	busy := r.posting
	r.mu.Unlock()
	if busy {
		waitPosting(r)
	}
	r.mu.Lock()
	if r.Submitted != nil || r.posting {
		r.mu.Unlock()
		return nil
	}
	r.posting = true
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.posting = false; r.mu.Unlock() }()
	url, err := postNothingNew(r, why)
	if err != nil {
		log.Printf("auto-post %s: nothing new: %v", r.ID, err)
		r.emit(Event{Message: "Couldn't say on the pull request that nothing is new: " + err.Error()})
		return err
	}
	settle(r, why, url)
	return nil
}

// nothingNewTag is in every "nothing new" note prism posts: the outbox tells it from a review with findings.
const nothingNewTag = ": nothing new to post**"

// reviewURLID reads a review's id from the address GitHub gives it.
var reviewURLID = regexp.MustCompile(`#pullrequestreview-(\d+)$`)

// postNothingNew says on the pull request that this review found nothing new, with the explainer's diagrams of this
// head (what changed, how it runs after the change), or why there are none. prism posts it once per pull request and
// edits that same review on every later push or re-run (its head, its reason, its diagrams), so the PR doesn't fill
// up with them. It returns the review's address.
func postNothingNew(r *Review, why string) (string, error) {
	r.mu.Lock()
	pr, head, ex, exErr := r.PR, r.PR.HeadSHA, r.Explainer, r.ExplainErr
	r.mu.Unlock()
	if err := checkPostable(pr.Owner, pr.Repo, pr.Number); err != nil {
		return "", err
	}
	at := head
	if len(at) > 7 {
		at = at[:7]
	}
	body := fmt.Sprintf("**prism reviewed `%s`"+nothingNewTag+" (%s).\n%s", at, why, safeText(strings.Join(diagramsSection(ex, exErr), "\n")))
	// the outbox's marker, this review's (an edited post carries the newest): a retry after a lost answer finds the
	// note on the pull request and doesn't post it twice (postLanded)
	body = withSummaryFooter(body) + "\n" + reviewMarker(r.ID)
	// the post an earlier review of this PR made: the newest one settled with a post
	url, id := "", int64(0)
	for _, o := range reviewsOfPR(pr.Owner, pr.Repo, pr.Number) {
		if o == r {
			continue
		}
		o.mu.Lock()
		if s := o.Submitted; s != nil && s.None != "" {
			if m := reviewURLID.FindStringSubmatch(s.URL); m != nil {
				url = s.URL
				id, _ = strconv.ParseInt(m[1], 10, 64)
			}
		}
		o.mu.Unlock()
	}
	if _, ok := personEdited(kindReview, id); ok { // a person edited that note: theirs stays, prism posts a new one
		id = 0
	}
	if id != 0 {
		err := retryBlip(context.Background(), func() error { return editReview(pr, id, body) })
		if err == nil {
			return url, nil
		}
		if ae := (*APIError)(nil); !errors.As(err, &ae) || ae.Status != 404 { // not edited, but there: never a second post
			return "", err
		}
		// gone from GitHub: post it again
	}
	return postReview(newGH(), pr, head, "COMMENT", body, nil)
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
