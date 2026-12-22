package main

// Conversations: prism follows up on its own comments. When someone replies, prism reads the reply and the PR's
// current code and answers: it resolves the thread when the code is fixed or the reply is right, and answers back
// otherwise. When it agrees and has a lesson, the same answer asks whether to remember it (asks_early.go). When the
// team resolves a thread they argued without changing the code, prism learns from it. Either way only once the
// pull request merges into the repository's main branch (the lesson is held until then, and dropped when it closes
// or merges elsewhere: mainbranch.go). Lessons that would weaken security, data or high-severity bug checks become
// proposals an admin accepts, and the dreaming pass needs the same reason on two pull requests before it turns them
// into rules (see dream.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Talk is what prism did in one comment's conversation.
type Talk struct {
	HandledAt string `json:"handled_at,omitempty"` // createdAt of the last reply prism dealt with
	FixHead   string `json:"fix_head,omitempty"`   // the head prism last checked a fix at
	Replies   int    `json:"replies,omitempty"`    // how many times prism answered (at most maxReplies)
	Verdict   string `json:"verdict,omitempty"`    // fixed | agree | stand | answer | none
	Lesson    string `json:"lesson,omitempty"`
	Learned   string `json:"learned,omitempty"`   // "rule" (added to learnings) | "proposal" (waits for an admin) | "held" (until the PR merges into the main branch) | "asked" (held, and the PR's people were asked in prism's reply) | "confirmed" (held, and they said yes) | "asking" (merged, not answered yet) | "rejected" (they said no) | "dropped" (it didn't) | "none"
	LessonBy  string `json:"lesson_by,omitempty"` // who taught it (a lesson not saved yet is retried as a "learn" job)
	Resolved  bool   `json:"resolved,omitempty"`  // prism resolved the thread
	// AgreedWriter: prism agreed with ("conceded" to) a person who can push to the repository. Only then does the
	// commit-status gate count the concession as the team's decision; a PR author without write access can't settle it.
	AgreedWriter bool   `json:"agreed_writer,omitempty"`
	At           string `json:"at,omitempty"`
	// Edits, deletions and unresolved threads (hook_threads_edit.go). HandledID and HandledEdit: the reply prism last
	// dealt with and its last edit then ("" when never edited): an edit since is new input, answered by editing
	// prism's answer. LessonFrom: the people's replies the lesson was read from. Relearn: one of them changed since,
	// so the next check reads the lesson again. NoResolveAt: a person unresolved the thread after prism resolved it,
	// at this head: prism doesn't resolve it again on its own until the code changes.
	HandledID   int64   `json:"handled_id,omitempty"`
	HandledEdit string  `json:"handled_edit,omitempty"`
	LessonFrom  []int64 `json:"lesson_from,omitempty"`
	Relearn     string  `json:"relearn,omitempty"`
	NoResolveAt string  `json:"no_resolve_at,omitempty"`
	// EditAnswers: how many times an edited reply made prism answer again. Edits get their own maxReplies, so editing
	// a reply over and over (anyone can reply in a public repository's threads) is no way around the limit.
	EditAnswers int `json:"edit_answers,omitempty"`
}

const maxReplies = 3 // per thread: prism doesn't argue forever

var replySchema = object(obj{
	"verdict": enum("fixed", "agree", "stand", "answer", "none"),
	"reply":   str,
	"lesson":  str,
}, "verdict", "reply", "lesson")

type threadJob struct {
	Me         string // prism's login, as the watcher that decided the job knew it: the job reads the thread the same way
	Review, FP string
	Kind       string // reply (someone answered) | fix (the code changed under the comment) | lesson (resolved by the team)
	Owner      string
	Name       string
	Num        int
	Head       string
	Thread     ghThread
}

// threadQ: the conversation jobs waiting or running, one worker per pull request (its jobs in order, as its threads
// are one conversation), pull requests side by side up to convLimit. No count of waiting jobs is refused: each is
// also a "queued" work row (recovery.go), so a restart runs what was waiting instead of losing it.
var threadQ = struct {
	sync.Mutex
	pending map[string]bool        // review|fp|kind, waiting or running: the same job is queued once
	byPR    map[string][]threadJob // a pull request's jobs in order; one with an entry has a worker
}{pending: map[string]bool{}, byPR: map[string][]threadJob{}}

// enqueueThread schedules a job unless the same one is waiting; each pull request's worker runs its jobs in order. A
// variable so tests see the jobs instead of running them.
var enqueueThread = enqueueThreadReal

func enqueueThreadReal(j threadJob) { queueThread(j) }

// queueThread queues j and reports that it is queued (the same job already waiting counts: it records the end for
// both). A job that failed lately isn't queued: recovery.go's policy makes it due again (threadDue).
func queueThread(j threadJob) bool {
	k := j.Review + "|" + j.FP + "|" + j.Kind
	threadQ.Lock()
	if threadQ.pending[k] {
		threadQ.Unlock()
		return true
	}
	threadQ.pending[k] = true
	threadQ.Unlock()
	if !threadDue(j) {
		threadQ.Lock()
		delete(threadQ.pending, k)
		threadQ.Unlock()
		return true
	}
	// durable, and "queued" while it only waits: a restart runs it again without counting a crash (recoverAtStart)
	workSet("thread", threadTarget(j), threadTitle(j), "queued", nil)
	pr := fmt.Sprintf("%s#%d", repoKey(j.Owner, j.Name), j.Num)
	threadQ.Lock()
	q, running := threadQ.byPR[pr]
	threadQ.byPR[pr] = append(q, j)
	threadQ.Unlock()
	if !running {
		go threadWorker(pr)
	}
	return true
}

// threadWorker runs one pull request's jobs in order, then ends. What fails, and what a pause or the budget holds
// back, is recovery.go's to retry (threadEnded); a job that failed isn't run again by a watch pass until the policy
// makes it due.
func threadWorker(pr string) {
	for {
		threadQ.Lock()
		q := threadQ.byPR[pr]
		if len(q) == 0 {
			delete(threadQ.byPR, pr)
			threadQ.Unlock()
			return
		}
		j := q[0]
		threadQ.Unlock()
		convAcquire()
		if threadDue(j) {
			if held := threadHeld(); held != nil {
				threadEnded(j, held)
			} else {
				dbExec(`UPDATE work SET status = 'running', updated_at = now() WHERE id = $1 AND status = 'queued'`, workID("thread", threadTarget(j)))
				noPanic("conversation "+threadTarget(j), func() error { runThreadJob(j); return nil })
			}
		}
		convRelease()
		threadQ.Lock()
		threadQ.byPR[pr] = threadQ.byPR[pr][1:]
		delete(threadQ.pending, j.Review+"|"+j.FP+"|"+j.Kind)
		threadQ.Unlock()
	}
}

// convSlots bounds the conversation jobs running at once across pull requests: each is a model run with its own
// checkout. The limit follows the server's concurrency setting (Reviews at once), never fewer than two, so one slow
// answer doesn't hold up every other pull request's.
var convSlots = struct {
	sync.Mutex
	cond *sync.Cond
	n    int
}{}

func convLimit() int { return max(2, reviewsAtOnce()) }

func convAcquire() {
	convSlots.Lock()
	if convSlots.cond == nil {
		convSlots.cond = sync.NewCond(&convSlots.Mutex)
	}
	for convSlots.n >= convLimit() {
		convSlots.cond.Wait()
	}
	convSlots.n++
	convSlots.Unlock()
}

func convRelease() {
	convSlots.Lock()
	convSlots.n--
	if convSlots.cond != nil {
		convSlots.cond.Broadcast()
	}
	convSlots.Unlock()
}

// isBot: GitHub apps and bots reply in threads too (CI, coverage, other reviewers); prism never answers them.
func isBot(login string) bool {
	return login == "" || strings.HasSuffix(strings.ToLower(login), "[bot]")
}

// teamWriter: login is a person (not a bot) who can push to owner/name. writers caches canWrite for one pass, keyed
// by the lower-cased login. It is the only code that fills or reads such a cache (mentionRouted and changeVars ask
// through it).
func teamWriter(owner, name, login string, writers map[string]bool) bool {
	if !ghLogin.MatchString(login) || isBot(login) {
		return false
	}
	k := strings.ToLower(login)
	w, known := writers[k]
	if !known {
		w = writes(owner, name, login)
		writers[k] = w
	}
	return w
}

// lastHuman is the latest comment in the thread by a person other than prism (the first comment is prism's own).
// prism's own replies are told by their marker (isPrismComment): on a shared account the person's replies count.
func lastHuman(t ghThread, me string) *ghThreadComment {
	var last *ghThreadComment
	for i := range t.Comments.Nodes {
		c := &t.Comments.Nodes[i]
		if i == 0 || isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) || isBot(c.Author.Login) {
			continue
		}
		last = c
	}
	return last
}

// repeatsLastReply: is text what prism's last reply in the thread already says?
func repeatsLastReply(t ghThread, me, text string) bool {
	for i := len(t.Comments.Nodes) - 1; i > 0; i-- {
		c := t.Comments.Nodes[i]
		if isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) {
			return strings.TrimSpace(stripComments(answerOnly(c.Body))) == strings.TrimSpace(stripComments(replyBody(text, "")))
		}
	}
	return false
}

// teamResolved: a person resolved the thread. prism's own resolution isn't the team's; on a shared account the person's
// is (resolvedByPrism).
func teamResolved(t ghThread, f *Finding, me string) bool {
	return t.IsResolved && t.ResolvedBy != nil && !isBot(t.ResolvedBy.Login) && !resolvedByPrism(t, f, me)
}

// threadJobsFor decides what, if anything, prism should do about one of its comments. It only reads: the watcher
// calls it with the review locked, and a job with its own copy of the finding.
func threadJobsFor(f *Finding, t ghThread, prState, head, me string) []string {
	if !postedOutcome(f.Outcome) {
		return nil
	}
	tk := f.Talk
	if tk == nil {
		tk = &Talk{}
	}
	h := lastHuman(t, me)
	resolvedByTeam := teamResolved(t, f, me)
	var kinds []string
	if tk.Lesson != "" && tk.Learned == "" && tk.LessonBy != "" {
		kinds = append(kinds, "learn") // the lesson is known; saving it failed last time
	}
	if tk.Relearn != "" && tk.Lesson != "" {
		kinds = append(kinds, "relearn") // a reply the lesson came from was edited (hook_threads_edit.go)
	}
	switch {
	case resolvedByTeam && h != nil && f.Outcome != "addressed" && tk.Learned == "" && (tk.Lesson == "" || tk.LessonBy == ""):
		kinds = append(kinds, "lesson") // argued, then resolved without a fix: the team decided
	case prState != "OPEN" || t.IsResolved:
	case h != nil && h.CreatedAt > tk.HandledAt && tk.Replies < maxReplies:
		kinds = append(kinds, "reply")
	case h != nil && replyEditedSince(h, tk) && tk.EditAnswers < maxReplies: // past maxReplies too: prism edits its answer, which isn't a new one
		kinds = append(kinds, "reply")
	case f.Outcome == "addressed" && head != "" && tk.FixHead != head && tk.Replies < maxReplies:
		kinds = append(kinds, "fix")
	}
	return kinds
}

// prHead checks out the PR's head read-only (one directory per commit; see commitTree).
var prHead = func(owner, name string, num int, head string) (string, error) {
	if why := lowDisk(0); why != "" {
		return "", fmt.Errorf("not checked out: %s", why)
	}
	repo := clonePath(owner, name)
	unlock := lockRepo(repo)
	defer unlock()
	if err := ensureClone(repo, owner, name, fmt.Sprintf("https://github.com/%s/%s.git", owner, name), func(string) {}); err != nil {
		return "", err
	}
	if err := ensurePRCommit(repo, num, head); err != nil {
		return "", err
	}
	return commitTree(repo, filepath.Join(dataDir(), "heads", safeSeg(owner), safeSeg(name)), head)
}

var replyToThread = func(owner, name string, num int, topCommentID int64, body string) error {
	out, err := postThreadReply(owner, name, num, topCommentID, body) // own.go
	if err == nil {
		noteAnswer(owner, name, num, kindReviewComment, out.ID, body)
	}
	return err
}

var resolveThread = func(threadID string) error {
	return newGH().graphql(`mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}`, map[string]any{"id": threadID}, nil)
}

var mentionRe = regexp.MustCompile(`@([A-Za-z0-9-]+)`)

// zwsp is the zero-width space that breaks an @mention so GitHub pings no one (and a @<app> so it calls no prism), yet
// it reads the same.
const zwsp = "\u200b"

// defuseAt breaks every @mention in s with a zero-width space. Callers keep code out of it (safeText).
func defuseAt(s string) string { return mentionRe.ReplaceAllString(s, "@"+zwsp+"$1") }

// replyBody: prism's text, clipped (a code block left open is closed), made safe like an answer to a mention
// (safeText: no HTML comments or prism markers, no pings from a model's words), and prism's marker on its own line.
func replyBody(text, fp string) string { return answerText(text) + "\n\n" + replyMarker(fp) }

func answerText(text string) string { return safeText(clipReply(strings.TrimSpace(text), 1500)) }

// threadAnswer is the answer a conversation job is about to post, kept in its work row before it is: to which reply (On,
// Edit) and at which head.
type threadAnswer struct {
	On      int64  `json:"on,omitempty"`
	Edit    string `json:"edit,omitempty"`
	Head    string `json:"head,omitempty"`
	Verdict string `json:"verdict"`
	Reply   string `json:"reply"`
	Lesson  string `json:"lesson,omitempty"`
}

// landedAnswer is the answer j recorded before posting it, when it is in the thread already: prism's last reply there,
// to the same reply h (as last edited) and, for a fix job, at the same head.
func landedAnswer(j threadJob, t ghThread, h *ghThreadComment, head, me string) (was threadAnswer, landed bool) {
	w, ok := getWork(workID("thread", threadTarget(j)))
	if !ok || json.Unmarshal(w.body, &was) != nil || was.Reply == "" || (j.Kind == "fix" && was.Head != head) {
		return was, false
	}
	if h == nil {
		h = &ghThreadComment{}
	}
	return was, was.On == h.DatabaseID && was.Edit == h.EditedAt && repeatsLastReply(t, me, was.Reply)
}

// replyAsk is the question in prism's answer to h (asks_early.go), when that answer is in the thread already.
func replyAsk(j threadJob, t ghThread, h *ghThreadComment, me string) *lessonAsk {
	if j.Kind != "reply" || h == nil {
		return nil
	}
	if a := askForReply(j.Owner, j.Name, j.Num, j.FP, h); a != nil && markedIn(t.Comments.Nodes, a.Key, me) != nil {
		return a
	}
	return nil
}

// runThreadJob does one job, and records how it ended (recovery.go retries a failure by its kind).
func runThreadJob(j threadJob) error {
	err := doThreadJob(&j) // it may move j to the thread and head as GitHub has them now
	threadEnded(j, err)
	return err
}

func doThreadJob(j *threadJob) error {
	rv := getReview(j.Review)
	if rv == nil {
		return nil
	}
	defer rv.hold()() // held across the model run and GitHub calls, then saved: one copy in memory meanwhile
	rv.mu.Lock()
	var f *Finding
	for _, x := range rv.Findings {
		if x.Fingerprint == j.FP {
			f = x
		}
	}
	if f == nil {
		rv.mu.Unlock()
		return nil
	}
	fc := *f
	if f.Talk != nil {
		tk := *f.Talk
		fc.Talk = &tk
	}
	rv.mu.Unlock()
	if j.Kind == "learn" {
		return retryLesson(*j, rv, &fc)
	}
	me, now := j.Me, prismLogin()
	switch { // it would read the thread as one account and post as another. Not a failure: the next check decides.
	case me == "":
		log.Printf("conversation %s: queued without prism's login; left to the next check", j.FP)
		return nil
	case now == "":
		log.Printf("conversation %s: prism's GitHub login can't be read right now; left to the next check", j.FP)
		return nil
	case !strings.EqualFold(me, now):
		log.Printf("conversation %s: prism's GitHub account changed since this was queued; left to the next check", j.FP)
		return nil
	}
	// The thread as GitHub has it now (the job may have waited): resolved, merged or answered since? Then do it only
	// if the rule that scheduled it still would; two watch passes can also decide the same job.
	pt, err := fetchThreads(j.Owner, j.Name, j.Num)
	if err != nil { // GitHub busy: not this job's failure; the next watch pass decides again
		log.Printf("conversation %s: reading the thread: %v; left to the next check", j.FP, err)
		return nil
	}
	raw, found := prismThreads(pt.Threads, me)[j.FP]
	fresh := ghThread{}
	writers := map[string]bool{}
	if found { // replies prism answers as mentions (mention.go) aren't this job's: one answer each
		fresh = threadForReplies(raw, j.Owner, j.Name, me, writers)
	}
	due := func(t ghThread) bool {
		return found && slices.Contains(threadJobsFor(&fc, t, pt.State, pt.HeadSHA, me), j.Kind)
	}
	h := lastHuman(fresh, me)
	was, landed := landedAnswer(*j, fresh, h, pt.HeadSHA, me)
	if !due(fresh) {
		// prism answered and resolved the thread, and stopped before the conversation was saved: this job still ends it
		open := fresh
		open.IsResolved = false
		if !found || !resolvedByPrism(fresh, &fc, me) || !due(open) {
			return nil
		}
		if a := replyAsk(*j, raw, h, me); !landed && a == nil {
			return nil
		}
	}
	j.Thread, j.Head = fresh, pt.HeadSHA
	// the reply prism already dealt with was edited: its answer, if it gave one, is edited rather than repeated
	var answer *ghThreadComment
	edited := j.Kind == "reply" && h != nil && fc.Talk != nil && replyEditedSince(h, fc.Talk)
	if edited {
		answer = answerTo(raw, h.DatabaseID, me)
	}

	var out struct {
		Verdict string `json:"verdict"`
		Reply   string `json:"reply"`
		Lesson  string `json:"lesson"`
	}
	// ask is the question about the lesson in this answer (asks_early.go). One made already is a run that stopped before
	// it was done: it ends with that answer, without the model, and what it posted isn't posted again.
	var ask *lessonAsk
	if j.Kind == "reply" && h != nil && !edited {
		ask = askForReply(j.Owner, j.Name, j.Num, j.FP, h)
	} else if j.Kind == "lesson" {
		// asked about already (another review's copy of the finding, a stop before this was saved): once is enough
		a := askForFinding(j.Owner, j.Name, j.Num, j.FP, h)
		if a != nil && a.ReviewID == rv.ID && a.State == askPosting && a.From == h.DatabaseID && a.FromEdit != h.EditedAt && markedIn(raw.Comments.Nodes, a.Key, me) == nil {
			unmakeAsk(a.ID, heldChanged[0]) // never posted, and the reply reads otherwise now: read it again
			a = nil
		}
		if a != nil {
			keepAsked(rv, *j, a, h, replyIDs(fresh, me))
			return nil
		}
		if tk, ok := lessonOfCopy(rv, *j, h); ok {
			keepLesson(rv, j.FP, h, tk.Lesson, tk.LessonBy, tk.Learned, nil)
			return nil
		}
	}
	resumed := ask != nil
	// a stop after the reply was posted and before the conversation was saved: that reply is in the thread, so the job
	// ends with the answer it recorded before posting (threadAnswer), without the model and without a second reply
	said := threadAnswer{Head: j.Head}
	if h != nil {
		said.On, said.Edit = h.DatabaseID, h.EditedAt
	}
	landed = landed && !resumed
	if resumed {
		out.Verdict, out.Reply, out.Lesson = "agree", ask.Answer, ask.Original
	} else if landed {
		out.Verdict, out.Reply, out.Lesson = was.Verdict, was.Reply, was.Lesson
	} else {
		dir, err := prHead(j.Owner, j.Name, j.Num, j.Head)
		if err != nil {
			return fmt.Errorf("checkout: %w", err)
		}
		err = runModel(context.Background(), ModelRun{
			Prompt: fill(prompt("reply.md"), map[string]string{"repo": j.Owner + "/" + j.Name, "num": fmt.Sprint(j.Num), "path": fc.Path, "line": fmt.Sprint(fc.Line),
				"severity": fc.Severity, "category": fc.Category, "comment": untrustedText(fc.Title + "\n\n" + fc.Body), "conversation": threadConversation(raw, fresh, me), "task": threadTasks[j.Kind], "head": shortSHA(j.Head)}),
			Schema: replySchema, Dir: dir, MaxTurns: 20, Timeout: 5 * time.Minute, MaxBudgetUSD: 1, Effort: "medium",
		}, &out)
		if err != nil {
			return err
		}
		if j.Kind == "lesson" { // the model took a while: reopened, answered or merged meanwhile?
			if pt, err = fetchThreads(j.Owner, j.Name, j.Num); err != nil {
				return fmt.Errorf("reading the thread again: %w", err)
			}
			if raw, found = prismThreads(pt.Threads, me)[j.FP]; found {
				fresh = threadForReplies(raw, j.Owner, j.Name, me, writers)
			}
			if now := lastHuman(fresh, me); !due(fresh) || now.DatabaseID != h.DatabaseID || now.EditedAt != h.EditedAt {
				if found && !fresh.IsResolved {
					reopenedAt(rv, j.FP, pt.HeadSHA)
				}
				return nil // the next check decides, from the thread as it is now
			}
			j.Thread = fresh
		}
	}
	if j.Kind == "relearn" {
		return relearnLesson(*j, rv, &fc, out.Lesson)
	}
	top := int64(0)
	if len(j.Thread.Comments.Nodes) > 0 {
		top = j.Thread.Comments.Nodes[0].DatabaseID
	}
	tk := Talk{}
	if fc.Talk != nil {
		tk = *fc.Talk
	}
	tk.Verdict, tk.At = out.Verdict, time.Now().Format(time.RFC3339)
	if edited { // counted once the model has run: the money is spent whatever is posted
		tk.EditAnswers++
	}
	if h != nil {
		tk.HandledAt, tk.HandledID, tk.HandledEdit = h.CreatedAt, h.DatabaseID, h.EditedAt
	}
	if j.Kind == "fix" {
		tk.FixHead = j.Head
	}
	// A fix job speaks only to say the problem is fixed: Go holds that line, not the model (the prompt says "don't
	// nag", but a model that answers "stand" anyway would repeat itself on every push). Nor is the same reply
	// posted twice in a row in one thread.
	post := j.Kind != "lesson" && out.Verdict != "none" && (j.Kind != "fix" || out.Verdict == "fixed") &&
		strings.TrimSpace(out.Reply) != "" && top != 0 && (resumed || !repeatsLastReply(j.Thread, me, out.Reply))
	resolve := j.Kind != "lesson" && (out.Verdict == "fixed" || (out.Verdict == "agree" && j.Kind != "fix")) && j.Thread.ID != "" &&
		(tk.NoResolveAt == "" || tk.NoResolveAt != j.Head) // a person reopened it: not again on its own until the code changes
	// An edited reply: the answer prism gave it is edited, and isn't a new answer; one it hadn't answered gets a new
	// reply, within maxReplies.
	if answer != nil {
		if _, ok := personEdited(kindReviewComment, answer.DatabaseID); ok { // a person edited it: their text stays
			answer = nil
		}
	}
	editAnswer := post && answer != nil
	if editAnswer || (edited && tk.Replies >= maxReplies) {
		post = false
	}
	if post || resolve || editAnswer {
		switch now := prismLogin(); {
		case now == "": // a passing failure to read it: not this job's; the next check decides again
			log.Printf("conversation %s: prism's GitHub login can't be read right now; not acting", j.FP)
			return nil
		case !strings.EqualFold(now, me): // counted: Claude has run, and mustn't run again on every check
			return fmt.Errorf("prism's GitHub account changed while it worked; not acting")
		}
	}
	// Who taught it: for a resolved thread, the person who resolved it (they made the decision; the reply only
	// explains it); when prism agrees with a reply, the person who wrote it.
	by := ""
	if j.Kind == "lesson" && j.Thread.ResolvedBy != nil {
		by = j.Thread.ResolvedBy.Login
	} else if j.Kind != "lesson" && h != nil {
		by = h.Author.Login
	}
	// The model read the whole thread (threadConversation), not only the last reply: an agreement is a writer's only
	// if everyone who argued in it can push. Otherwise a PR author's argument, answered by any maintainer's reply,
	// would be credited to the maintainer: it would settle the finding for the gate and teach a lesson in their name.
	writersOnly := j.Kind != "lesson" && onlyWritersSpoke(raw, j.Owner, j.Name, me, writers)
	var saveErr error
	learned := false
	learn := func() {
		learned = true
		lesson := strings.TrimSpace(out.Lesson)
		if lesson == "" || by == "" || (j.Kind != "lesson" && (out.Verdict != "agree" || !writersOnly)) {
			return
		}
		if j.Kind == "lesson" {
			tk.LessonFrom = replyIDs(j.Thread, me) // the team's decision, read from the whole argument
		} else {
			tk.LessonFrom = []int64{h.DatabaseID}
		}
		if lessonKept(tk.Learned) && tk.Lesson != "" { // an edited reply taught again: what was kept changes, never silently
			saveErr = lessonChanged(j.Owner, j.Name, j.Num, j.Review, &fc, &tk, clipRunes(lesson, 500), "edited")
		} else {
			tk.Lesson, tk.LessonBy = clipRunes(lesson, 500), by
			tk.Learned, saveErr = learnFromThread(j.Owner, j.Name, j.Num, j.Review, &fc, tk.Lesson, by)
		}
	}
	// The question about the lesson goes in this very answer: so the lesson is held first, then its question is written
	// down (newReplyAsk), then the answer is posted with it. A lesson that can't be held, or a repository that doesn't
	// ask here, gets the plain answer.
	question := func(answer string, on int64) {
		if heldForMerge(tk.Learned) && saveErr == nil && asksInReplies(j.Owner, j.Name) {
			ask = newReplyAsk(j, &fc, tk.Lesson, by, answer, h, on)
		}
	}
	if post && !resumed && asksInReplies(j.Owner, j.Name) && out.Verdict == "agree" && writersOnly && h != nil {
		if tk.Lesson != clipRunes(strings.TrimSpace(out.Lesson), 500) && strings.TrimSpace(out.Lesson) != "" {
			// a new answer with another lesson: the question moves to it, out of the answer before
			if a := askOfLesson(j.Owner, j.Name, j.Num, j.FP, tk.Lesson); a != nil {
				unask(a.ID)
			}
		}
		if learn(); strings.TrimSpace(out.Lesson) != "" {
			question(answerText(out.Reply), 0)
		}
	}
	// People replied and resolved the thread themselves: prism says nothing about the finding, but a lesson in their reply
	// is asked about right here (asks_early.go), while they are still there. The thread stays resolved.
	// It is posted below, once this conversation is saved: whatever happens to the thread meanwhile then reaches it.
	if j.Kind == "lesson" && h != nil && top != 0 {
		if learn(); pt.State == "OPEN" {
			question(teamDecided, 0)
		}
	}
	if post {
		asked := false
		if ask != nil {
			if asked, err = postReplyAsk(ask.ID, raw, me); err != nil {
				return fmt.Errorf("reply: %w", err)
			}
		}
		if !asked {
			said.Verdict, said.Reply, said.Lesson = out.Verdict, out.Reply, out.Lesson
			workSet("thread", threadTarget(*j), "", "running", said)
			if err := replyToThread(j.Owner, j.Name, j.Num, top, replyBody(out.Reply, j.FP)); err != nil {
				return fmt.Errorf("reply: %w", err)
			}
		}
		tk.Replies++
	} else if landed {
		tk.Replies++
	}
	if editAnswer {
		text := out.Reply + "\n\n" + replyEditedNote
		if a := askOnComment(j.Owner, j.Name, j.Num, answer.DatabaseID); a != nil { // the question stays under the answer
			setAnswer(a.ID, answerText(text))
		}
		if learn(); out.Verdict == "agree" && writersOnly && strings.TrimSpace(out.Lesson) != "" && askOnComment(j.Owner, j.Name, j.Num, answer.DatabaseID) == nil {
			question(answerText(text), answer.DatabaseID)
		}
		if a := askOnComment(j.Owner, j.Name, j.Num, answer.DatabaseID); a != nil {
			ask = a
			if a.Reword {
				postReword(a.ID)
			} else {
				refreshQuestion(a)
			}
		} else if err := editOwnComment(j.Owner, j.Name, kindReviewComment, answer.DatabaseID, replyBody(out.Reply+"\n\n"+replyEditedNote, j.FP)); err != nil && !errors.Is(err, errCommentGone) && !errors.Is(err, errPersonEdited) {
			log.Printf("conversation %s: editing the answer: %v (retried by itself)", j.FP, err) // editOwnComment queued it (recovery.go)
		}
	}
	if resolve {
		// until what prism did is saved, the watcher reads this resolution as prism's (the webhook comes at once)
		resolving.Store(j.FP, true)
		defer resolving.Delete(j.FP)
		if err := resolveThread(j.Thread.ID); err != nil {
			log.Printf("resolve thread %s: %v", j.Thread.ID, err)
		} else {
			tk.Resolved = true
		}
	}
	if !learned {
		learn()
	}
	if j.Kind == "lesson" && (strings.TrimSpace(out.Lesson) == "" || by == "") {
		tk.Learned = "none" // nothing to learn; don't ask again
	}
	// What the conversation settled is a decision too, like the watcher's: insights and the priors count it.
	outcome := map[string]string{"fixed": "addressed", "agree": "conceded"}[out.Verdict]
	if j.Kind == "lesson" {
		outcome = ""
	}
	if j.Kind != "lesson" { // a later verdict replaces an earlier one: a stale agreement doesn't survive it
		tk.AgreedWriter = outcome == "conceded" && writersOnly && teamWriter(j.Owner, j.Name, by, writers)
	}
	var ds []Decision
	var settle []*Finding
	rv.mu.Lock()
	for _, x := range rv.Findings {
		if x.Fingerprint == j.FP {
			t := tk
			keepHookTalk(&t, x.Talk)
			x.Talk = &t
			if outcome != "" && x.Outcome != outcome {
				settle = append(settle, x)
				d := newDecision(rv, x, outcome)
				d.Source, d.By = "conversation", by
				if outcome == "conceded" && h != nil {
					d.Reason = clipRunes(strings.TrimSpace(stripComments(h.Body)), 500)
				}
				ds = append(ds, d)
			}
		}
	}
	repo := rv.PR.Owner + "/" + rv.PR.Repo
	rv.mu.Unlock()
	// the decision first: the outcome changes only once it is stored, so a finding never shows a decision the
	// team's history lacks
	if len(ds) > 0 {
		if err := appendDecisions(repo, ds...); err != nil {
			log.Printf("conversation decision %s: %v", j.FP, err)
		} else {
			rv.mu.Lock()
			for _, x := range settle {
				x.Outcome = outcome
			}
			rv.mu.Unlock()
		}
	}
	rv.save()
	if ask != nil && ask.Team {
		postAsks(j.Owner, j.Name, j.Num) // a failure is the recovery policy's
	} else if ask != nil { // an answer to its question may have come before this conversation was saved
		syncTalk(ask.ID)
	}
	if saveErr != nil { // what was posted is kept above; the lesson is retried as a "learn" job
		return fmt.Errorf("saving the lesson: %w", saveErr)
	}
	return nil
}

// onlyWritersSpoke: every reply in the thread by a person (not prism, not a bot) is by someone who can push to
// owner/name. The first comment is prism's own.
func onlyWritersSpoke(t ghThread, owner, name, me string, writers map[string]bool) bool {
	for i, c := range t.Comments.Nodes {
		if i == 0 || isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) || isBot(c.Author.Login) {
			continue
		}
		if !teamWriter(owner, name, c.Author.Login, writers) {
			return false
		}
	}
	return true
}

// threadConversation is the conversation under prism's comment, for the reply prompt (all of it, without the comment
// itself). raw is the whole thread; fresh is the part this job answers (replies answered as mentions are left out of
// it). Bodies are clipped and marked as untrusted. A question to prism answered as a mention stays, for the context,
// marked as not this job's to answer.
func threadConversation(raw, fresh ghThread, me string) string {
	mine := map[int64]bool{}
	for _, c := range fresh.Comments.Nodes {
		mine[c.DatabaseID] = true
	}
	var conv strings.Builder
	for i, c := range raw.Comments.Nodes {
		if i == 0 {
			continue
		}
		who := c.Author.Login
		if isPrismComment(kindReviewComment, c.DatabaseID, who, c.Body, me) {
			who = "prism (you)"
		} else if !mine[c.DatabaseID] {
			who += " (a question to prism, answered separately: don't answer it here)"
		}
		fmt.Fprintf(&conv, "[%s] %s: %s\n", c.CreatedAt, who, untrustedText(clipRunes(strings.TrimSpace(stripComments(c.Body)), 1500)))
	}
	if conv.Len() == 0 {
		conv.WriteString("(no replies)\n")
	}
	return conv.String()
}

// threadTasks is what the reply prompt asks for, by job kind.
var threadTasks = map[string]string{
	"reply":  "Someone replied. Decide whether they are right, and answer their reply (not a question marked as answered separately).",
	"fix":    "No one replied, but the lines your comment points at changed since you posted it. Check whether the problem is fixed. If it is, say so in one sentence (verdict `fixed`); otherwise return `none`: don't nag.",
	"lesson": "The team resolved this thread after replying, without changing the code at your comment. They decided it is not a problem here. Don't reply (return `none`); give the `lesson` their reply implies, as precisely as the code lets you.",
}

// retryLesson saves a lesson an earlier job worked out but couldn't store. No Claude run, no GitHub call.
func retryLesson(j threadJob, rv *Review, fc *Finding) error {
	if fc.Talk == nil || fc.Talk.Lesson == "" || fc.Talk.Learned != "" {
		return nil // nothing to save, or saved already (two passes can queue the same retry)
	}
	learned, err := learnFromThread(j.Owner, j.Name, j.Num, j.Review, fc, fc.Talk.Lesson, fc.Talk.LessonBy)
	if err != nil {
		return fmt.Errorf("saving the lesson: %w", err)
	}
	rv.mu.Lock()
	for _, x := range rv.Findings {
		if x.Fingerprint == j.FP && x.Talk != nil {
			x.Talk.Learned = learned
		}
	}
	rv.mu.Unlock()
	rv.save()
	return nil
}

// protectedLesson: lessons that could switch off checks that protect users never become rules on one person's word.
func protectedLesson(f *Finding) bool {
	return protectedKind(f.Category, f.Severity)
}

// protectedKind: security and data findings, and high-severity bugs (neverDemoted), are taught only through an admin.
func protectedKind(category, severity string) bool {
	return category == "security" || category == "data" || neverDemoted(&Finding{Category: category, Severity: severity})
}

// protectedTopic: words of the lessons protectedKind keeps for an admin (access, secrets, injection, personal data,
// running commands, files and redirects). Matched anywhere in a word, so "unescaped", "unauthenticated" and
// "authz" count: a note that names nothing here wrongly goes to an admin now and then, which costs an admin a click;
// one that slips through switches off a whole class of security findings for the repository.
var protectedTopic = regexp.MustCompile(`(?i)(auth|permission|access.?control|secret|token|passw|credential|api.?key|` +
	`inject|xss|csrf|ssrf|xxe|sqli|saniti[sz]|escap|pii|personal.?data|privacy|crypt|secur|vulnerab|cve|exploit|` +
	`session|cookie|cors|csp|tls|ssl|certificate|rate.?limit|data.?(loss|leak)|traversal|exec|shell|command|` +
	`ownership|idor|privilege|role|admin|validat|redirect|deseriali[sz]|upload|taint|jwt|login|key|sql|eval|pickle|unsafe|` +
	`guard|protect|expose|public|hash|random|html|input|env|leak)`)

// protectedNote: a person's note that would teach a protected lesson, whatever finding it was written on (a note on a
// style finding can still say "don't raise missing authorization checks"); it goes to an admin, as protectedKind's.
// The one check for a Bypass note, a same-change note and what dreaming writes. Letters outside ASCII (a Cyrillic
// "а" in "аuthorization") can't be read by the word list, so such a note goes to an admin too; invisible characters
// are dropped before matching. The list also reads the note squashed (entities decoded, letters only, lower case), so
// "a.u.t.h" and "a-u-t-h", which a model reads back as the word, count; a character reference ("&#97;") hides a letter
// from both, so a note with one goes to an admin.
func protectedNote(note string) bool {
	note = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, note)
	decoded := html.UnescapeString(note)
	squashed := strings.Map(func(r rune) rune {
		if r <= unicode.MaxASCII && unicode.IsLetter(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, decoded)
	return protectedTopic.MatchString(note) || protectedTopic.MatchString(squashed) || strings.Contains(note, "&#") ||
		strings.ContainsFunc(decoded, func(r rune) bool { return r > unicode.MaxASCII && unicode.IsLetter(r) })
}

// learnFromThread keeps the lesson for the pull request's merge into the main branch (holdLesson), where it becomes
// a repository rule, or a proposal for protected findings (applyLesson). Only people who can push to the repository
// teach prism. reviewID is the review whose finding taught it.
// It returns what became of the lesson ("held", "asking", "dropped", "rule", "proposal" or "none"), or an error when it
// couldn't be saved.
var learnFromThread = func(owner, name string, num int, reviewID string, f *Finding, lesson, by string) (string, error) {
	ok, err := canWrite(owner, name, by)
	if err != nil { // GitHub couldn't say: not "none" (that ends it); Learned stays "" and the "learn" retry asks again
		return "", fmt.Errorf("write access of %s: %w", by, err)
	}
	if !ok {
		return "none", nil
	}
	return holdLesson(owner, name, num, reviewID, f, lesson, by, true)
}
