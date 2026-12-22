package main

// Confirming lessons on GitHub. The people who argued on a pull request know why prism was wrong far better than an
// admin reading the lesson later, and they never use prism's app: everything they do happens on GitHub. So prism asks
// them there about the lessons held for the pull request (mainbranch.go):
//
//   - When and where: in prism's own reply, when it agrees with a person and has a lesson to hold (asks_early.go: one
//     comment, while the person is still there). At the merge into the main branch, only about lessons never asked: one
//     from a review thread in that thread (a reply under prism's finding), those with no thread of their own (the review
//     chat, a finding only in the summary, two lessons from one thread) in ONE numbered comment on the pull request.
//     Every held lesson is asked (none skips the confirmation for being the sixth). A comment at the merge mentions the
//     PR's author and the people who argued in that thread, once each across the round, only people who can decide,
//     never bots.
//   - Before the merge an answer is recorded and nothing is learned: a yes is "waiting" and applied at the merge with no
//     second question, a no drops the lesson at once. A reaction taken back by then stops counting, and the votes left
//     decide again (takeBack); each person has one vote, their last. A question nobody answered counts its days from the merge.
//   - Who decides (askEligible, askgh.go, the one place): people GitHub's permission API says can write (canWrite:
//     write, maintain or admin), and the people reviewing this pull request: requested, or with a submitted review (on a
//     public repository only a member's or collaborator's, or one that had been asked for). A comment's
//     author_association only saves the permission request (CONTRIBUTOR, NONE and the like can't write): MEMBER and
//     COLLABORATOR include people who can only read, and a reaction carries no association at all. The PR's author needs
//     write access. prism's own comments and reactions (its login) and bots never count.
//   - Outcomes: an eligible 👍 and no 👎 keeps the lesson (a rule, "confirmed on GitHub by @x"; protected lessons
//     become a proposal an admin applies); an eligible 👎 and no 👍 drops it (kept in history, restorable); both make
//     it an admin's ("Thanks — an admin will settle this.", once). A reply in the thread is read by the model
//     (prompts/lessonfix.md, the reply as data): keep, drop, or a correction, which prism posts as "Updated: …" and
//     waits for a 👍 on. "@<app> keep", "@<app> drop" and "@<app> change: <text>" (the text as given, kept at once:
//     its author's yes to that wording, and what was said before it no longer counts) need no model; in the PR comment, "keep 2", "drop 2" and "2: <correction>" work per lesson. Nobody answers
//     within RepoCfg.AskDays (7) days of the merge: an admin decides on the Learnings page, or with "Apply unanswered lessons
//     automatically" it is applied.
//   - Held posting (the repository's "Hold comments for a person", or Settings' manual posting): no reply carries a
//     question; after the merge it waits on the Learnings page for an admin to send it (Send now), or to skip asking.
//   - Reactions have no webhook event, so a pass every 15 minutes (the "asks" job) reads each open question's reactions and
//     the PR's new comments with conditional requests (a 304 costs no rate limit), gives way to the rate-limit
//     guard, and stops reading a pull request once all its lessons are settled (before the merge it reads less and less
//     often, pollEarly; a yes that waits for the merge is still read, for a 👎, and once more at the merge; so is what a
//     reaction decided before the merge, mayReopen). Comments also come by the webhook
//     (askHook). Every vote is an event on the ask, deduped by its GitHub id, and every question carries a marker
//     (prism:ask key=…) that prism looks for before posting: restarts and duplicate deliveries never ask twice.
//
// Admins can always decide from the Learnings page, where each ask shows the conversation on GitHub.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	defaultAskDays = 7 // days to wait for an answer
	maxAskDays     = 30
	maxAskMentions = 5 // people mentioned in one comment
	maxFixTries    = 3 // model runs on one correction before an admin reads it
)

// The states of an ask.
const (
	askQueued    = "queued"    // posting is held for a person: an admin sends it from the Learnings page
	askPosting   = "posting"   // prism posts it; the pass retries until it is on GitHub
	askAsking    = "asking"    // on GitHub, waiting for the PR's people
	askAdmin     = "admin"     // an admin decides: people disagreed, nobody answered, or a correction couldn't be read
	askWaiting   = "waiting"   // confirmed before the pull request merged: learned when it merges into the main branch
	askConfirmed = "confirmed" // learned: a rule, or a proposal for a protected lesson
	askRejected  = "rejected"  // dropped; an admin can restore it
	askSkipped   = "skipped"   // an admin chose not to ask: learned as before
)

func askOpen(state string) bool {
	return state == askQueued || state == askPosting || state == askAsking || state == askAdmin || state == askWaiting
}

// askEvent is one thing that happened to an ask on GitHub or on the Learnings page: a reaction, a reply, a
// correction, an admin's decision. Key dedupes it (a reaction by its comment, person and content; a reply by its id).
type askEvent struct {
	Key      string `json:"key"`
	Kind     string `json:"kind"`           // reaction | comment | update | conflict | timeout | admin
	By       string `json:"by,omitempty"`   // a GitHub login, or an admin's email
	Vote     string `json:"vote,omitempty"` // up | down | change | pending (the model reads it) | none | unread
	Text     string `json:"text,omitempty"`
	ID       int64  `json:"id,omitempty"` // the reply's comment id
	On       int64  `json:"on,omitempty"` // the comment a reaction is on
	URL      string `json:"url,omitempty"`
	At       string `json:"at"`
	Eligible bool   `json:"eligible"`
	Note     string `json:"note,omitempty"` // why it didn't count, or what prism made of it
	Tries    int    `json:"tries,omitempty"`
}

// lessonAsk is one lesson asked about (lesson_asks.body).
type lessonAsk struct {
	ID        int64      `json:"id"`
	HeldID    int64      `json:"held_id"`
	Repo      string     `json:"repo"` // owner/name as GitHub spells it
	Number    int        `json:"number"`
	PRTitle   string     `json:"pr_title,omitempty"`
	State     string     `json:"state"`
	ReviewID  string     `json:"review_id,omitempty"`
	FP        string     `json:"fp,omitempty"`
	Title     string     `json:"title,omitempty"` // the finding it came from
	Path      string     `json:"path,omitempty"`
	Category  string     `json:"category,omitempty"`
	Severity  string     `json:"severity,omitempty"`
	By        string     `json:"by,omitempty"` // who taught it
	Lesson    string     `json:"lesson"`       // as it is asked now (a correction replaces it)
	Original  string     `json:"original"`
	Key       string     `json:"key"`              // the marker of its question
	Item      int        `json:"item,omitempty"`   // its number in the PR comment; 0 when asked in its own thread
	TopID     int64      `json:"top_id,omitempty"` // the finding's thread (prism's comment); 0: the PR's conversation
	ThreadURL string     `json:"thread_url,omitempty"`
	CommentID int64      `json:"comment_id,omitempty"` // prism's question
	URL       string     `json:"url,omitempty"`
	Days      int        `json:"days"`
	Asked     []string   `json:"asked,omitempty"` // logins mentioned in its question
	AskedAt   string     `json:"asked_at,omitempty"`
	DueAt     string     `json:"due_at,omitempty"`
	Update    *askUpdate `json:"update,omitempty"` // a correction waiting for a 👍
	Told      bool       `json:"told,omitempty"`   // "an admin will settle this" was said
	Events    []askEvent `json:"events"`
	Outcome   string     `json:"outcome,omitempty"` // confirmed | changed | auto | admin_keep | rejected | admin_drop | conflict | timeout | unread | skipped | closed | gone
	DecidedBy string     `json:"decided_by,omitempty"`
	Learned   string     `json:"learned,omitempty"` // rule | proposal, once it was learned
	Note      string     `json:"note,omitempty"`    // what became of it, in words
	CreatedAt string     `json:"created_at,omitempty"`
	SettledAt string     `json:"settled_at,omitempty"`
	// PostingAt: since when prism has been posting it (state posting): at the merge, or when an admin sent a
	// question that waited. Its time to get onto GitHub runs from here, not from the merge.
	PostingAt string `json:"posting_at,omitempty"`
	// Asked in prism's own reply, before the merge (asks_early.go). MergedAt: when its pull request merged into the
	// main branch ("" while it hasn't: nothing is learned). Answer: prism's answer above the question. From, FromEdit:
	// the reply it answered, and that reply's last edit then. Reword: the lesson changed and the new wording isn't on
	// GitHub yet; WordedAt: since when it is (only newer answers count). Was: where it stood when the pull request closed.
	Early    bool    `json:"early,omitempty"`
	Team     bool    `json:"team,omitempty"` // people resolved the thread themselves: the question is all prism posts
	MergedAt string  `json:"merged_at,omitempty"`
	Answer   string  `json:"answer,omitempty"`
	From     int64   `json:"from,omitempty"`
	FromEdit string  `json:"from_edit,omitempty"`
	Reword   bool    `json:"reword,omitempty"`
	WordedAt string  `json:"worded_at,omitempty"`
	Was      *askWas `json:"was,omitempty"`
}

// askUpdate is a correction prism posted, waiting for a 👍 on it.
type askUpdate struct {
	Key  string `json:"key"`
	By   string `json:"by"`
	From int64  `json:"from"` // the reply that corrected it: votes count after it
	ID   int64  `json:"id,omitempty"`
	URL  string `json:"url,omitempty"`
	At   string `json:"at"`
}

func (a *lessonAsk) owner() string { o, _, _ := strings.Cut(a.Repo, "/"); return o }
func (a *lessonAsk) name() string  { _, n, _ := strings.Cut(a.Repo, "/"); return n }
func (a *lessonAsk) prURL() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", a.Repo, a.Number)
}

// commentKind is the kind of id prism's question (and its update) has on GitHub.
func (a *lessonAsk) commentKind() string {
	if a.TopID != 0 {
		return kindReviewComment
	}
	return kindIssueComment
}

// current is the comment whose reactions count now: the update while a correction waits, else the question.
func (a *lessonAsk) current() int64 {
	if a.Update != nil {
		return a.Update.ID
	}
	return a.CommentID
}

// setBy is the "change: <text>" the lesson reads as now, nil when it reads as asked or as a correction prism posted
// (a correction the model read has a note; one of the two replaces the other, by who spoke last).
func (a *lessonAsk) setBy() *askEvent {
	var by *askEvent
	for i := range a.Events {
		e := &a.Events[i]
		if e.Kind == "comment" && e.Eligible && e.Vote == "change" && e.Note == "" && (a.Update == nil || e.ID > a.Update.From) && (by == nil || e.ID > by.ID) {
			by = e
		}
	}
	return by
}

// wording is the lesson without the correction in Update: the last "change: <text>" that stands, or as it was asked.
func (a *lessonAsk) wording() string {
	if e := a.setBy(); e != nil {
		return cleanLesson(e.Text)
	}
	return a.Original
}

// takeUpdate drops the correction waiting for a 👍. The caller has runEffects say so on its comment, or people would
// go on answering where nobody reads.
func (a *lessonAsk) takeUpdate() []askEffect {
	u := a.Update
	a.Update = nil
	if u == nil || u.ID == 0 {
		return nil
	}
	return []askEffect{{stale: u, on: a}}
}

// after is the comment id replies must come after to count as votes now.
func (a *lessonAsk) after() int64 {
	if a.Update != nil {
		return max(a.Update.From, a.Update.ID)
	}
	return a.CommentID
}

func (a *lessonAsk) hasEvent(key string) bool {
	return slices.ContainsFunc(a.Events, func(e askEvent) bool { return e.Key == key })
}

func (a *lessonAsk) event(key string) *askEvent {
	for i := range a.Events {
		if a.Events[i].Key == key {
			return &a.Events[i]
		}
	}
	return nil
}

// addEvent appends e unless one with its key is there; false when it was.
func (a *lessonAsk) addEvent(e askEvent) bool {
	if a.hasEvent(e.Key) {
		return false
	}
	if e.At == "" {
		e.At = pollClock().UTC().Format(time.RFC3339)
	}
	a.Events = append(a.Events, e)
	return true
}

// votes are the logins of eligible people who said keep and drop, as things stand for its current wording. A "change:"
// is a yes to its own wording, and what came before it was about another. A keep said before a correction's update is on
// GitHub was about the wording people could see: it doesn't count for the corrected one (a drop still stops it).
// Each person has one vote, the last they gave: a changed mind is no disagreement.
func (a *lessonAsk) votes() (up, down []string) {
	cur, after, set := a.current(), a.after(), a.setBy()
	unseen := a.Update != nil && a.Update.ID == 0
	last := map[string]int{} // by login: the index of the vote that counts
	for i, e := range a.Events {
		counts := (e.Kind == "reaction" && e.On != 0 && e.On == cur) || (e.Kind == "comment" && e.ID > after)
		if set != nil {
			counts = counts && (e.ID >= set.ID || e.Kind == "reaction" && replyAfter(e.At, set.At))
		}
		counts = counts && (e.Vote == "up" && !unseen || e.Vote == "change" && set != nil && e.ID == set.ID || e.Vote == "down")
		if !e.Eligible || !counts {
			continue
		}
		by := strings.ToLower(e.By)
		if p, ok := last[by]; !ok || !replyAfter(a.Events[p].At, e.At) {
			last[by] = i
		}
	}
	for i, e := range a.Events {
		if p, ok := last[strings.ToLower(e.By)]; !ok || p != i {
			continue
		}
		if e.Vote == "down" {
			down = append(down, e.By)
		} else {
			up = append(up, e.By)
		}
	}
	return up, down
}

// ---- storage ----

// askLock serialises every change to a pull request's asks: the webhook, the pass and the Learnings page read, change
// and write back whole rows (one prism server per database). Per pull request (prLock): every ask belongs to one,
// and posting one pull request's questions, which talks to GitHub under it, never holds up another's comments.
func askLock(o, n string, num int) *sync.Mutex { return prLock(askLocks[:], o, n, num) }

var askLocks [64]sync.Mutex

// lockAsk takes the lock of ask id's pull request and reads the ask under it (nil, and no lock held, when it's gone).
func lockAsk(id int64) (*lessonAsk, *sync.Mutex) {
	a := getAsk(id)
	if a == nil {
		return nil, nil
	}
	lk := askLock(a.owner(), a.name(), a.Number)
	lk.Lock()
	if a = getAsk(id); a == nil {
		lk.Unlock()
		return nil, nil
	}
	return a, lk
}

func loadAsks(where string, args ...any) []*lessonAsk {
	var out []*lessonAsk
	err := dbRows(`SELECT id, state, comment_id, body FROM lesson_asks WHERE `+where+` ORDER BY id`, args, func(r pgx.Rows) error {
		var id, cid int64
		var state string
		var b []byte
		if err := r.Scan(&id, &state, &cid, &b); err != nil {
			return err
		}
		a := &lessonAsk{}
		if json.Unmarshal(b, a) != nil {
			return nil
		}
		a.ID, a.State, a.CommentID = id, state, cid
		out = append(out, a)
		return nil
	})
	if err != nil {
		log.Printf("lesson asks: %v", err)
	}
	return out
}

func getAsk(id int64) *lessonAsk {
	if as := loadAsks(`id = $1`, id); len(as) == 1 {
		return as[0]
	}
	return nil
}

func saveAsk(a *lessonAsk) error {
	if !askOpen(a.State) && a.SettledAt == "" {
		a.SettledAt = pollClock().UTC().Format(time.RFC3339)
	}
	if askOpen(a.State) {
		a.SettledAt = ""
	}
	if a.State != askPosting {
		a.PostingAt = ""
	}
	var due any
	if t, err := time.Parse(time.RFC3339, a.DueAt); err == nil && a.State == askAsking {
		due = t
	}
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return dbExec(`UPDATE lesson_asks SET state = $2, comment_id = $3, due_at = $4, body = $5,
		settled_at = CASE WHEN $6 THEN NULL ELSE coalesce(settled_at, now()) END, held_id = $7 WHERE id = $1`,
		a.ID, a.State, a.CommentID, due, string(b), askOpen(a.State), a.HeldID)
}

// heldOf is a held lesson's row.
func heldOf(id int64) (heldLesson, bool) {
	var b []byte
	var hl heldLesson
	if err := dbScan(`SELECT body FROM held_learning WHERE id = $1 AND kind = 'lesson'`, []any{id}, &b); err != nil {
		return hl, false
	}
	return hl, json.Unmarshal(b, &hl) == nil
}

func askDays(c RepoCfg) int {
	if c.AskDays <= 0 {
		return defaultAskDays
	}
	return min(c.AskDays, maxAskDays)
}

// postingHeld: prism doesn't post on this repository by itself (autopost.go's rule).
func postingHeld(c RepoCfg) bool { return getSettings().ManualPost || c.Hold }

// askOf is a new ask about a held lesson.
func askOf(c RepoCfg, num int, held int64, hl heldLesson, state, now string) lessonAsk {
	a := lessonAsk{HeldID: held, Repo: c.Repo, Number: num, State: state, ReviewID: hl.ReviewID, FP: hl.Finding.Fingerprint,
		Title: hl.Finding.Title, Path: hl.Finding.Path, Category: hl.Finding.Category, Severity: hl.Finding.Severity, By: hl.By,
		Lesson: hl.Lesson, Original: hl.Lesson, Days: askDays(c), Events: []askEvent{}, CreatedAt: now, PostingAt: map[bool]string{true: now}[state == askPosting],
		Key: hashID(fmt.Sprintf("ask|%s|%d|%d", strings.ToLower(c.Repo), num, held))[:12]}
	if rv := getReview(hl.ReviewID); rv != nil {
		a.PRTitle = rv.PR.Title
	}
	return a
}

// insertAsk stores a new ask and gives it its id; false when its lesson has one already, or it couldn't be stored.
func insertAsk(a *lessonAsk) bool {
	b, _ := json.Marshal(a)
	err := dbScan(`INSERT INTO lesson_asks (held_id, repo, number, state, comment_id, body) VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (held_id) DO NOTHING RETURNING id`,
		[]any{a.HeldID, strings.ToLower(a.Repo), a.Number, a.State, a.CommentID, string(b)}, &a.ID)
	if err != nil && !noRows(err) {
		log.Printf("asking about a lesson of %s#%d: %v", a.Repo, a.Number, err)
	}
	return err == nil
}

// ---- the merge: lessons are asked about before they are learned ----

// askKick posts a pull request's questions; a variable so tests run it in line.
var askKick = func(o, n string, num int) { go postAsks(o, n, num) }

// askFirst takes, from the rows releaseHeld is about to apply, the lessons the PR's people decide, and returns their
// ids (releaseHeld leaves them alone). Called with heldMu held. A lesson asked about already, in prism's reply before
// the merge or in this round before a restart, keeps its ask, whatever the switch says now: people were asked. The
// others are asked about now.
func askFirst(o, n string, num int, rows []heldRow) map[int64]bool {
	c, listed := repoConfig(o, n)
	asks := listed && c.AskLessons && githubConnected()
	taken := map[int64]bool{}
	for _, a := range loadAsks(`repo = $1 AND number = $2`, repoKey(o, n), num) {
		if !asks && a.waitsMerge() && a.State == askPosting { // its question never got onto GitHub, and none may now
			deleteAsk(a)
			continue
		}
		taken[a.HeldID] = true
	}
	state := askPosting
	if postingHeld(c) {
		state = askQueued
	}
	now := pollClock().UTC().Format(time.RFC3339)
	made := 0
	for _, h := range rows {
		if !asks || h.Kind != "lesson" || taken[h.ID] { // every held lesson is asked: none skips the ask
			continue
		}
		var hl heldLesson
		if json.Unmarshal(h.Body, &hl) != nil || strings.TrimSpace(hl.Lesson) == "" {
			continue
		}
		a := askOf(c, num, h.ID, hl, state, now)
		if insertAsk(&a) {
			taken[h.ID] = true
			made++
		}
	}
	for _, h := range rows {
		if h.Kind != "lesson" || !taken[h.ID] {
			continue
		}
		if err := dbExec(`UPDATE held_learning SET status = 'asking' WHERE id = $1 AND status = 'held'`, h.ID); err != nil {
			log.Printf("asking about a lesson of %s/%s#%d: %v", o, n, num, err)
		}
		h.setTalk("asking")
	}
	if made > 0 {
		log.Printf("%s/%s#%d merged: asking its people about %d lessons on GitHub%s", o, n, num, made, map[bool]string{true: " (held: an admin sends the question)"}[state == askQueued])
		if state == askPosting {
			askKick(o, n, num)
		}
	}
	return taken
}

// ---- outcomes ----

// askSource is a rule's provenance when it was asked about on GitHub.
func askSource(a *lessonAsk, how string) string {
	src := fmt.Sprintf("https://github.com/%s/pull/%d (", a.Repo, a.Number)
	if a.By != "" {
		src += "thread decided by " + a.By + ", "
	}
	return src + how + ")"
}

// learnAsked makes the lesson what it would have become without asking (a rule, or a proposal for a protected
// lesson), with how it was confirmed in its provenance. asAdmin: an admin kept it, so it is a rule whatever it is
// about (an admin is who protected lessons wait for).
func learnAsked(a *lessonAsk, how string, asAdmin bool) (string, error) {
	hl, ok := heldOf(a.HeldID)
	if !ok {
		return "", fmt.Errorf("the held lesson %d is gone", a.HeldID)
	}
	f := hl.Finding
	o, n := a.owner(), a.name()
	learned := "rule"
	if !asAdmin && (protectedLesson(&f) || protectedNote(a.Lesson)) { // as applyLesson: the finding or the lesson's own words
		proposeFromReply(o, n, a.Number, &f, a.Lesson, strings.TrimSuffix(strings.TrimPrefix(how, "("), ")"))
		learned = "proposal"
	} else if err := addLearningAs(o, n, a.Lesson, askSource(a, how), &f, askMeta(a, how)); err != nil {
		return "", err
	}
	heldMu.Lock()
	err := dbExec(`UPDATE held_learning SET status = 'learned', note = $2, settled_at = now() WHERE id = $1`, a.HeldID, learned)
	heldMu.Unlock()
	if err != nil {
		log.Printf("lesson %d: %v", a.HeldID, err)
	}
	setTalkLearned(a.ReviewID, a.FP, learned)
	return learned, nil
}

// dropAsked keeps the lesson out of the rules; the row stays, so an admin can restore it.
func dropAsked(a *lessonAsk, note string) {
	heldMu.Lock()
	err := dbExec(`UPDATE held_learning SET status = 'dropped', note = $2, settled_at = now() WHERE id = $1`, a.HeldID, note)
	heldMu.Unlock()
	if err != nil {
		log.Printf("lesson %d: %v", a.HeldID, err)
	}
	setTalkLearned(a.ReviewID, a.FP, "rejected")
}

// confirm learns the lesson. Called with its pull request's askLock held.
func (a *lessonAsk) confirm(outcome, by string) error {
	how := ""
	switch outcome {
	case "confirmed":
		how = "confirmed on GitHub by " + by
	case "changed":
		how = "changed and confirmed on GitHub by " + by
	case "auto":
		how = fmt.Sprintf("applied after %d days without an answer on GitHub", a.Days)
	case "admin_keep":
		how = "kept by an admin after asking on GitHub"
	case "skipped":
		how = "an admin chose not to ask on GitHub"
	}
	if a.waitsMerge() { // prism learns only from what merges: remembered, and learned then with no second question
		var err error
		heldMu.Lock()
		if outcome == "admin_keep" { // an admin restoring one that was dropped: its lesson waits for the merge again
			err = dbExec(`UPDATE held_learning SET status = 'held', note = '', settled_at = NULL WHERE id = $1 AND status = 'dropped'`, a.HeldID)
		} else { // an answer that comes while the lesson is being replaced or dropped never brings the old one back
			var status string
			if err = dbScan(`SELECT status FROM held_learning WHERE id = $1`, []any{a.HeldID}, &status); err == nil && status == "dropped" {
				err = fmt.Errorf("the held lesson %d was dropped meanwhile", a.HeldID)
			}
		}
		heldMu.Unlock()
		if err != nil {
			return err
		}
		a.State, a.Outcome, a.DecidedBy = askWaiting, outcome, by
		a.Note = cap1(how) + "; prism uses it once the pull request merges"
		if a.needsAdminToo() {
			a.Note = cap1(how) + "; once the pull request merges, an admin adds it to the rules"
		}
		setTalkLearned(a.ReviewID, a.FP, "confirmed")
		return nil
	}
	learned, err := learnAsked(a, how, outcome == "admin_keep")
	if err != nil {
		return err
	}
	a.State, a.Outcome, a.DecidedBy, a.Learned = askConfirmed, outcome, by, learned
	if outcome == "skipped" {
		a.State = askSkipped
	}
	a.Note = cap1(how)
	if a.proposalWaits() {
		a.Note += "; it waits for an admin in the learnings chat"
	}
	return nil
}

// reject drops the lesson. Called with its pull request's askLock held.
func (a *lessonAsk) reject(outcome, by string) {
	a.State, a.Outcome, a.DecidedBy = askRejected, outcome, by
	if outcome == "admin_drop" {
		a.Note = "Dropped by an admin"
	} else {
		a.Note = "Rejected on GitHub by " + by
	}
	dropAsked(a, a.Note)
}

func cap1(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// askEffect is GitHub work an evaluation leaves for after the lock: an edit of the question, a notice.
type askEffect struct {
	edit   *lessonAsk // re-render this ask's question
	tell   *lessonAsk // say an admin will settle it
	update *lessonAsk // post its update
	stale  *askUpdate // an update of the ask on that no longer counts: its comment says so
	on     *lessonAsk
}

// evaluate settles the ask when its votes decide it. Called with its pull request's askLock held; it saves the ask when it changed.
func (a *lessonAsk) evaluate() []askEffect {
	if !a.takesAnswers() || a.Reword { // reworded: the votes were for wording that is being replaced
		return nil
	}
	up, down := a.votes()
	if a.State == askWaiting { // confirmed, not learned yet: only someone who objects changes anything
		if len(down) == 0 {
			return nil
		}
		if len(up) == 0 && !slices.ContainsFunc(down, func(x string) bool { return strings.EqualFold(x, a.DecidedBy) }) {
			up = []string{a.DecidedBy} // someone who said yes and now says no changed their mind: nobody disagrees
		}
	}
	if a.waitsMerge() && len(down) == 0 && slices.ContainsFunc(a.Events, func(e askEvent) bool { return e.Eligible && e.Vote == "pending" }) {
		return nil // someone may be correcting it: nothing is lost by reading that first, the merge is still to come
	}
	switch {
	case len(up) > 0 && len(down) > 0:
		a.State, a.Outcome = askAdmin, "conflict"
		a.DecidedBy = ""
		a.Note = fmt.Sprintf("People disagreed on GitHub (keep: %s; drop: %s): an admin decides", strings.Join(up, ", "), strings.Join(down, ", "))
		saveAskLogged(a)
		if a.waitsMerge() {
			setTalkLearned(a.ReviewID, a.FP, a.talkWord())
		}
		eff := []askEffect{{edit: a}}
		if !a.Told {
			eff = append(eff, askEffect{tell: a})
		}
		return eff
	case len(up) > 0:
		outcome := "confirmed"
		if a.Update != nil || a.setBy() != nil {
			outcome = "changed"
		}
		if err := a.confirm(outcome, up[0]); err != nil {
			log.Printf("lesson ask %d: %v", a.ID, err)
			return nil
		}
	case len(down) > 0:
		a.reject("rejected", down[0])
	default:
		return nil
	}
	saveAskLogged(a)
	return []askEffect{{edit: a}}
}

// evaluateAsks settles asks by the votes left after one of their answers was edited.
func evaluateAsks(as []*lessonAsk) {
	var effs []askEffect
	for _, x := range as {
		if a, lk := lockAsk(x.ID); a != nil {
			effs = append(effs, a.evaluate()...)
			lk.Unlock()
		}
	}
	runEffects(effs)
}

func saveAskLogged(a *lessonAsk) {
	if err := saveAsk(a); err != nil {
		log.Printf("lesson ask %d: %v", a.ID, err)
	}
}

// runEffects does the GitHub work evaluations left. Each edit re-reads the asks it renders.
func runEffects(effs []askEffect) {
	edited := map[int64]bool{}
	for _, e := range effs {
		switch {
		case e.edit != nil:
			if !edited[e.edit.CommentID] {
				edited[e.edit.CommentID] = true
				refreshQuestion(e.edit)
			}
		case e.tell != nil:
			tellAdmin(e.tell)
		case e.update != nil:
			postUpdate(e.update.ID)
		case e.stale != nil:
			if err := askEdit(e.on.owner(), e.on.name(), e.on.commentKind(), e.stale.ID, "The lesson has changed since this update, so reactions here don’t count any more.\n\n"+askMarker(e.stale.Key)); err != nil {
				log.Printf("updating prism's correction on %s#%d: %v", e.on.Repo, e.on.Number, err)
			}
		}
	}
}

// ---- timeouts ----

// askTimeouts hands unanswered questions to an admin, or applies them when the repository says so.
func askTimeouts() {
	var effs []askEffect
	for _, due := range loadAsks(`state = 'asking' AND due_at < $1`, pollClock()) {
		a, lk := lockAsk(due.ID)
		if a == nil {
			continue
		}
		if a.State != askAsking { // decided since it was listed
			lk.Unlock()
			continue
		}
		// what people said counts first: a vote recorded but never counted (the confirm failed once) decides it now,
		// and a writer's reply the model hasn't read yet (the budget, failures) is no "nobody answered"
		if e := a.evaluate(); a.State != askAsking {
			lk.Unlock()
			effs = append(effs, e...)
			continue
		}
		if slices.ContainsFunc(a.Events, func(e askEvent) bool { return e.Eligible && e.Vote == "pending" }) {
			a.State, a.Outcome = askAdmin, "unread"
			a.Note = "A reply on GitHub wasn't read in time: an admin decides"
			saveAskLogged(a)
			lk.Unlock()
			effs = append(effs, askEffect{edit: a})
			if !a.Told {
				effs = append(effs, askEffect{tell: a})
			}
			continue
		}
		c, _ := repoConfig(a.owner(), a.name())
		a.addEvent(askEvent{Key: "timeout", Kind: "timeout", Note: fmt.Sprintf("no answer in %d days", a.Days)})
		if c.AutoLearn { // "Apply learnings automatically": a protected lesson still waits unless AutoLearnAll (learnauto.go)
			if err := a.confirm("auto", ""); err != nil {
				log.Printf("lesson ask %d: %v", a.ID, err)
				lk.Unlock()
				continue
			}
		} else {
			a.State, a.Outcome = askAdmin, "timeout"
			a.Note = fmt.Sprintf("Nobody answered on GitHub in %d days: an admin decides", a.Days)
		}
		saveAskLogged(a)
		lk.Unlock()
		effs = append(effs, askEffect{edit: a})
	}
	// a question prism couldn't post in all that time (GitHub refused it, prism's login unreadable): an admin's
	for _, due := range loadAsks(`state = 'posting' AND NOT `+askBeforeMerge+` AND coalesce((body->>'posting_at')::timestamptz, created_at) < $1::timestamptz - make_interval(days => greatest((body->>'days')::int, 1))`, pollClock()) {
		a, lk := lockAsk(due.ID)
		if a == nil {
			continue
		}
		if a.State == askPosting { // not posted since it was listed
			a.State, a.Outcome, a.Note = askAdmin, "unposted", fmt.Sprintf("prism couldn't ask on GitHub in %d days: an admin decides", a.Days)
			saveAskLogged(a)
		}
		lk.Unlock()
	}
	runEffects(effs)
}

// ---- what the Learnings page shows ----

type askView struct {
	*lessonAsk
	PRURL    string   `json:"pr_url"`
	Up       []string `json:"up"`
	Down     []string `json:"down"`
	DaysLeft *int     `json:"days_left,omitempty"`
	Ignored  int      `json:"ignored"` // replies and reactions that didn't count (people who can't decide, bots, an earlier wording)
	// BeforeMerge: asked in prism's reply, and the pull request hasn't merged yet: nothing is learned until it does.
	BeforeMerge bool `json:"before_merge"`
	NeedsAdmin  bool `json:"needs_admin"`  // confirmed, and an admin still adds it to the rules after the merge
	NeverMerged bool `json:"never_merged"` // its pull request ended without merging into the main branch: it can't be kept
}

// neverMerged: its pull request closed, or merged into another branch: prism learns nothing from it.
func (a *lessonAsk) neverMerged() bool {
	if !a.waitsMerge() {
		return false
	}
	pl := loadPRLearn(a.owner(), a.name(), a.Number)
	return pl.Settled && !pl.IntoMain
}

func viewAsk(a *lessonAsk) askView {
	v := askView{lessonAsk: a, PRURL: a.prURL(), Up: []string{}, Down: []string{}, BeforeMerge: a.waitsMerge(),
		NeedsAdmin: a.State == askWaiting && a.needsAdminToo(), NeverMerged: a.neverMerged()}
	v.Up, v.Down = a.votes()
	if v.Up == nil {
		v.Up = []string{}
	}
	if v.Down == nil {
		v.Down = []string{}
	}
	if t, err := time.Parse(time.RFC3339, a.DueAt); err == nil && a.State == askAsking {
		d := max(0, int(t.Sub(pollClock()).Hours()/24+0.999))
		v.DaysLeft = &d
	}
	for _, e := range a.Events {
		if (e.Kind == "reaction" || e.Kind == "comment") && !e.Eligible {
			v.Ignored++
		}
	}
	return v
}

func askRoutes(api registrar) {
	// The lessons asked about on GitHub for a repository: open ones, and those decided in the last 30 days.
	api("GET /api/learnings/{owner}/{repo}/asks", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		open, recent := []askView{}, []askView{}
		for _, a := range loadAsks(`repo = $1 AND state IN ('queued', 'posting', 'asking', 'admin', 'waiting')`, repoKey(o, n)) {
			open = append(open, viewAsk(a))
		}
		for _, a := range loadAsks(`repo = $1 AND state NOT IN ('queued', 'posting', 'asking', 'admin', 'waiting') AND settled_at > now() - interval '30 days'`, repoKey(o, n)) {
			recent = append(recent, viewAsk(a))
		}
		slices.Reverse(recent)
		c, listed := repoConfig(o, n)
		return map[string]any{"open": open, "recent": recent[:min(len(recent), 50)], "listed": listed,
			"ask_lessons": c.AskLessons, "ask_days": askDays(c), "auto_apply": c.AutoLearn, "held": listed && postingHeld(c)}, nil
	})

	// An admin's decision: send (a held question goes to GitHub), skip (don't ask: learn it as before), keep, drop.
	api("POST /api/learnings/{owner}/{repo}/asks/{id}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			return nil, codeErr{400, "bad id"}
		}
		var in struct {
			Action string `json:"action"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		a, effs, err := adminAsk(o, n, id, in.Action, requester(r))
		if err != nil {
			return nil, err
		}
		if in.Action == "send" {
			askKick(a.owner(), a.name(), a.Number)
		}
		runEffects(effs)
		if fresh := getAsk(a.ID); fresh != nil {
			a = fresh
		}
		return viewAsk(a), nil
	}))
}

// adminAsk applies an admin's decision.
func adminAsk(o, n string, id int64, action, by string) (*lessonAsk, []askEffect, error) {
	a, lk := lockAsk(id)
	if a == nil {
		return nil, nil, codeErr{404, "no such lesson"}
	}
	defer lk.Unlock()
	if !strings.EqualFold(a.Repo, o+"/"+n) {
		return nil, nil, codeErr{404, "no such lesson"}
	}
	ev := askEvent{Key: fmt.Sprintf("admin:%d", len(a.Events)), Kind: "admin", By: by, Vote: action, Eligible: true}
	var effs []askEffect
	switch action {
	case "send":
		if a.State != askQueued {
			return nil, nil, codeErr{409, "this question isn't waiting to be sent"}
		}
		a.State, a.PostingAt = askPosting, pollClock().UTC().Format(time.RFC3339) // its time to post starts now
	case "skip":
		if a.State != askQueued && a.State != askPosting {
			return nil, nil, codeErr{409, "this question is already on GitHub: keep or drop it instead"}
		}
		if err := a.confirm("skipped", by); err != nil {
			return nil, nil, err
		}
	case "keep":
		if a.State == askConfirmed || a.State == askSkipped {
			return nil, nil, codeErr{409, "this lesson is already learned"}
		}
		if a.State == askWaiting && a.Outcome == "admin_keep" {
			return nil, nil, codeErr{409, "this lesson is already kept: prism uses it once the pull request merges"}
		}
		if a.neverMerged() {
			return nil, nil, codeErr{409, "prism learns only from pull requests merged into the main branch, and this one wasn't"}
		}
		if err := a.confirm("admin_keep", by); err != nil {
			return nil, nil, err
		}
		effs = append(effs, askEffect{edit: a})
	case "drop":
		if !askOpen(a.State) {
			return nil, nil, codeErr{409, "this lesson is already decided"}
		}
		a.reject("admin_drop", by)
		effs = append(effs, askEffect{edit: a})
	default:
		return nil, nil, codeErr{400, "action must be send, skip, keep or drop"}
	}
	a.addEvent(ev)
	if err := saveAsk(a); err != nil {
		return nil, nil, err
	}
	return a, effs, nil
}

// ---- corrections: the model reads a reply ----

var lessonFixSchema = object(obj{"intent": enum("keep", "drop", "change", "none"), "lesson": str}, "intent", "lesson")

// askAsync runs a correction in the background; a variable so tests run it in line.
var askAsync = func(f func()) { go f() }

var fixing sync.Map // ask id + event key: a correction being read now

// fixAsk has the model read one reply (event key) to an ask: keep, drop, or a correction prism posts as an update.
func fixAsk(id int64, key string) {
	k := fmt.Sprintf("%d|%s", id, key)
	if _, busy := fixing.LoadOrStore(k, true); busy {
		return
	}
	defer fixing.Delete(k)
	a, lk := lockAsk(id)
	var reply string
	if a != nil {
		if e := a.event(key); e != nil && e.Vote == "pending" {
			reply = e.Text
		}
		lk.Unlock()
	}
	if a == nil || a.State != askAsking || reply == "" {
		return
	}
	if why := overBudget(); why != "" {
		log.Printf("lesson ask %d: reply not read: %s", id, why)
		return // read by a later pass; an admin sees it on the Learnings page meanwhile
	}
	intent, lesson, err := readCorrection(a, reply)
	a, lk = lockAsk(id)
	if a == nil {
		return
	}
	if a.State != askAsking {
		lk.Unlock()
		return
	}
	e := a.event(key)
	if e == nil || e.Vote != "pending" {
		lk.Unlock()
		return
	}
	var effs []askEffect
	switch {
	case err != nil:
		e.Tries++
		log.Printf("lesson ask %d: reading the reply: %v", id, err)
		if e.Tries >= maxFixTries {
			e.Vote, e.Note = "unread", "prism couldn't read it: an admin decides"
			a.State, a.Outcome, a.Note = askAdmin, "unread", "prism couldn't read a correction on GitHub: an admin decides"
			effs = append(effs, askEffect{edit: a})
		}
	case intent == "keep":
		e.Vote, e.Note = "up", "read as keep"
	case intent == "drop":
		e.Vote, e.Note = "down", "read as drop"
	case intent == "change" && lesson != "":
		e.Vote, e.Note = "change", "a correction"
		effs = a.takeUpdate() // an earlier correction's
		a.Lesson = lesson
		// the wording is in the key: a correction edited later gets an update of its own, never the 👍s of the old one
		a.Update = &askUpdate{Key: hashID(fmt.Sprintf("askupd|%d|%s|%s", a.ID, key, lesson))[:12], By: e.By, From: e.ID, At: pollClock().UTC().Format(time.RFC3339)}
		effs = append(effs, askEffect{update: a}, askEffect{edit: a})
	default:
		e.Vote, e.Note = "none", "not about the lesson"
	}
	saveAskLogged(a)
	effs = append(effs, a.evaluate()...)
	lk.Unlock()
	runEffects(effs)
}

// readCorrection runs prompts/lessonfix.md on a reply. The reply is data: the prompt says so, and it reaches the
// model marked as untrusted. The model runs in an empty folder: it reads nothing.
var readCorrection = func(a *lessonAsk, reply string) (intent, lesson string, err error) {
	dir, err := os.MkdirTemp("", "prism-lessonfix-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(dir)
	var out struct {
		Intent string `json:"intent"`
		Lesson string `json:"lesson"`
	}
	err = runModel(context.Background(), ModelRun{
		Prompt: fill(prompt("lessonfix.md"), map[string]string{"repo": a.Repo, "num": fmt.Sprint(a.Number), "lesson": untrustedText(a.Lesson),
			"title": untrustedText(a.Title), "path": a.Path, "reply": untrustedText(clipRunes(reply, 1500))}),
		Schema: lessonFixSchema, Dir: dir, Model: fastTier, MaxTurns: 3, Timeout: 3 * time.Minute, MaxBudgetUSD: 0.25, Effort: "low",
	}, &out)
	if err != nil {
		return "", "", err
	}
	return out.Intent, cleanLesson(out.Lesson), nil
}

// cleanLesson is a lesson as prism keeps it: one line, at most 500 characters.
func cleanLesson(s string) string { return clipRunes(strings.Join(strings.Fields(s), " "), 500) }

// retryFixes reads again the replies a pass couldn't (a failure, the budget, a restart).
func retryFixes() {
	type job struct {
		id  int64
		key string
	}
	var jobs []job
	for _, a := range loadAsks(`state = 'asking'`) {
		for _, e := range a.Events {
			if e.Vote == "pending" && e.Tries < maxFixTries {
				jobs = append(jobs, job{a.ID, e.Key})
			}
		}
	}
	// read without a lock: fixAsk reads each ask again under its pull request's
	for _, j := range jobs {
		askAsync(func() { fixAsk(j.id, j.key) })
	}
}

// ---- the pass ----

// askPass is one pass: unanswered questions time out, questions not posted yet are posted, replies not read yet are
// read, and then (unless the rate-limit guard says wait) each pull request with open questions is read.
func askPass() {
	if githubOff() || pool() == nil {
		return
	}
	for _, p := range askStragglers() {
		asksFollowPR(p.owner, p.name, p.num) // a restart between the merge (or close) and its questions
	}
	askTimeouts()
	// a question for prism's reply is posted by the job that answers (reply.go); here it is only looked for, in case
	// GitHub's answer to the post was lost, for a day
	for _, p := range askPRs(`state = 'posting' AND (NOT ` + askBeforeMerge + ` OR created_at > now() - interval '1 day')`) {
		if failedLately("asks", fmt.Sprintf("%s/%s#%d", p.owner, p.name, p.num)) {
			continue // it failed: the recovery policy says when to try again (recovery.go), not every pass
		}
		postAsks(p.owner, p.name, p.num)
	}
	for _, a := range loadAsks(`state = 'asking' AND body->'update' IS NOT NULL AND coalesce((body->'update'->>'id')::bigint, 0) = 0`) {
		if !failedLately("asks", fmt.Sprintf("update %d", a.ID)) {
			postUpdate(a.ID) // a correction whose update didn't reach GitHub
		}
	}
	for _, a := range loadAsks(`state = 'asking' AND (body->>'reword')::boolean`) {
		if !failedLately("asks", fmt.Sprintf("reword %d", a.ID)) {
			postReword(a.ID) // a changed lesson whose question still has the old wording
		}
	}
	retryFixes()
	for _, p := range askPRs(askReadsReactions) {
		if paused, _ := pollPaused(); paused {
			return
		}
		pollAsks(p.owner, p.name, p.num)
	}
}

type askPR struct {
	owner, name string
	num         int
}

// askPRs are the pull requests with asks that match where.
func askPRs(where string) []askPR {
	var out []askPR
	seen := map[string]bool{}
	for _, a := range loadAsks(where) {
		k := fmt.Sprintf("%s#%d", strings.ToLower(a.Repo), a.Number)
		if !seen[k] {
			seen[k] = true
			out = append(out, askPR{a.owner(), a.name(), a.Number})
		}
	}
	return out
}

// ---- "@<app> lessons": what prism learned from a pull request ----

// lessonsReply lists what the pull request taught and what became of each lesson.
func lessonsReply(o, n string, num int) string {
	type row struct {
		id           int64
		status, note string
		body         []byte
	}
	var rows []row
	dbRows(`SELECT id, status, note, body FROM held_learning WHERE repo = $1 AND number = $2 AND kind = 'lesson' ORDER BY id`, []any{repoKey(o, n), num}, func(r pgx.Rows) error {
		var x row
		if err := r.Scan(&x.id, &x.status, &x.note, &x.body); err != nil {
			return err
		}
		rows = append(rows, x)
		return nil
	})
	if len(rows) == 0 {
		return "prism hasn't learned anything from this pull request."
	}
	asks := map[int64]*lessonAsk{}
	for _, a := range loadAsks(`repo = $1 AND number = $2`, repoKey(o, n), num) {
		asks[a.HeldID] = a
	}
	main := mainBranch(o, n)
	var b strings.Builder
	b.WriteString("What prism learned from this pull request:\n\n")
	for i, x := range rows {
		var hl heldLesson
		json.Unmarshal(x.body, &hl)
		lesson, state := hl.Lesson, ""
		if a := asks[x.id]; a != nil {
			lesson, state = a.Lesson, askStateWords(a)
		} else {
			switch x.status {
			case "held":
				state = "held until this pull request merges into " + main
			case "learned":
				state = map[string]string{"proposal": "proposed for an admin to apply"}[x.note]
				if state == "" {
					state = "a rule for future reviews"
				}
			case "dropped":
				state = "not learned"
				if x.note != "" {
					state += ": " + strings.TrimPrefix(x.note, "Lessons from this PR weren't learned: ")
				}
			}
		}
		fmt.Fprintf(&b, "%d. %s — %s\n", i+1, quoteInline(lesson), state)
	}
	return b.String()
}

// askStateWords says where an ask stands, for "@<app> lessons" and the PR comment.
// proposalWaits: the lesson became a proposal for an admin (learnAsked), and the repository doesn't apply such
// proposals by itself ("Also apply security, data..." is off): nothing is in the rules yet.
func (a *lessonAsk) proposalWaits() bool {
	if a.Learned != "proposal" {
		return false
	}
	_, all := autoLearn(a.owner(), a.name())
	return !all
}

func askStateWords(a *lessonAsk) string {
	switch a.State {
	case askQueued:
		return "waiting for an admin to ask about it here"
	case askPosting:
		return "about to be asked about here"
	case askAsking:
		where := "here"
		if a.Update != nil && a.Update.URL != "" {
			return fmt.Sprintf("updated after %s's correction: waiting for a 👍 [on the update](%s)", a.Update.By, a.Update.URL)
		}
		if a.URL != "" {
			where = fmt.Sprintf("[on the question](%s)", a.URL)
		}
		left := ""
		if t, err := time.Parse(time.RFC3339, a.DueAt); err == nil {
			d := max(0, int(t.Sub(pollClock()).Hours()/24+0.999))
			left = fmt.Sprintf(", %d %s left", d, map[bool]string{true: "day", false: "days"}[d == 1])
		}
		return "waiting for a 👍 or 👎 " + where + left
	case askAdmin:
		return "an admin will decide"
	case askWaiting:
		s := "confirmed by " + a.DecidedBy
		if a.Outcome == "admin_keep" {
			s = "kept by an admin"
		} else if a.Outcome == "skipped" { // DecidedBy is an admin's email: never on GitHub
			s = "an admin chose not to ask"
		}
		if a.needsAdminToo() {
			return s + ": once this pull request merges, an admin adds it to the rules"
		}
		return s + ": used once this pull request merges"
	case askConfirmed:
		switch a.Outcome {
		case "admin_keep":
			return "kept by an admin"
		case "auto":
			if a.proposalWaits() {
				return fmt.Sprintf("nobody answered in %d days: it could switch off a check that protects users, so an admin decides", a.Days)
			}
			return fmt.Sprintf("kept: nobody answered in %d days", a.Days)
		}
		if a.proposalWaits() {
			return "confirmed by " + a.DecidedBy + "; an admin adds it to the rules"
		}
		return "kept: confirmed by " + a.DecidedBy
	case askRejected:
		switch a.Outcome {
		case "admin_drop":
			return "dropped by an admin"
		case "closed", "gone":
			return "not learned: " + a.whyNot()
		}
		return "dropped: " + a.DecidedBy + " said no"
	case askSkipped:
		return "learned without asking"
	}
	return a.State
}

// whyNot is why a question ended without an answer, for the middle of a sentence.
func (a *lessonAsk) whyNot() string {
	s := strings.TrimSuffix(strings.TrimPrefix(a.Note, "Lessons from this PR weren't learned: "), ".")
	if s == "" {
		return "the lesson was taken back"
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// quoteInline is a lesson inside a sentence or list item: one line, made safe to post, in quotes.
func quoteInline(s string) string { return "“" + safeText(cleanLesson(s)) + "”" }
