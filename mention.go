package main

// Mentions: people ask prism things on GitHub. A comment on a pull request, in its conversation or in any review
// thread (prism's or anyone's), that calls prism with its call word (callWord: an @mention of prism's GitHub App,
// "@<slug>") is a request: "@prismreview-app explain this comment better", "@prismreview-app where is this used?",
// "please fix this @prismreview-app". prism answers in the same place.
//
// A comment counts when the call word stands as a word of its own in the comment's prose (triggerSpans: not
// "@prismreview-apps", not "x@prismreview-app.com", and not in code, a quote or an HTML comment). prism's own comments
// are told apart by their author, the App's bot, and their marker (own.go), and the text prism posts has every call
// word and @mention defused (safeText). "@<app> review" in the conversation starts a review (hooks.go checks that
// first). Only people with write access are answered, never bots and never prism itself; each comment once; one
// answer at a time per PR, queued. Repositories answer mentions when on-demand reviews are on.
//
// The life of a mention: githubHook (or, without a live webhook, the mention poll: poll.go) -> handleGitHubEvent ->
// mentionHook (guards, eyes, enqueueMention) ->
// mentionWorker -> runMention (budget, mentionContext, Claude with prompts/mention.md) -> postAnswer (only while the
// question is still asked: hook_mentions_edit.go) -> postMentionReply. When the
// person asked prism to change code (intent "change"), mentionChange (change.go) makes the change in a worktree of its
// own and pushes it to the PR branch, or proposes it in the reply when prism may not push.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// mentionJob is one accepted mention, waiting for its answer.
type mentionJob struct {
	Owner, Name string
	Num         int
	Event       string // issue_comment (the PR's conversation) | pull_request_review_comment (a review thread)
	CommentID   int64
	TopID       int64  // review threads: the thread's first comment, which replies attach to
	URL         string // the comment on GitHub
	Body        string
	By          string
	Path        string // review threads: where the comment sits
	Line        int
	StartLine   int
	DiffHunk    string
	Side        string // RIGHT | LEFT: which version Line counts in
	Outdated    bool   // the thread's lines are gone from the head: Line is where they were
	Me          string // prism's GitHub login when the mention was accepted
	Review      bool   // the question is a review's body (CommentID is the review's id): answered in the conversation
	Edited      bool   // the question was edited: prism updates its answer in place (hook_mentions_edit.go)
	Posted      bool   // its answer is on GitHub: a retry only looks whether the question was taken back since
}

func (j mentionJob) inThread() bool { return j.Event == "pull_request_review_comment" }

// answerKind is the kind of comment prism answers it with.
func (j mentionJob) answerKind() string {
	if j.inThread() {
		return kindReviewComment
	}
	return kindIssueComment
}

// ---- what counts as a mention ----

// triggerLeadRe is triggerLead (hooks.go) as a test on the last character before the call word.
var triggerLeadRe = regexp.MustCompile(triggerLead + `$`)

// triggerSpans are the byte ranges of the call words in s that call prism (callWord: "@<the App's slug>", or
// "@<slug>[bot]"): each stands as a word of its own, after the start, a space or punctuation (triggerLead) and before
// the end, a space or punctuation other than "-" and "_". "@prismreview-apps", "@prismreview-app-x",
// "x@prismreview-app.com" and "github.com/@prismreview-app" don't. Read the same way where prism calls are found
// (isPrismMention) and where prism's own text is defused (defuseTrigger). None before the App exists.
func triggerSpans(s string) [][]int {
	c := callRegexps()
	if c == nil {
		return nil
	}
	var out [][]int
	for _, m := range c.any.FindAllStringIndex(s, -1) {
		lead := ""
		if m[0] > 0 {
			_, n := utf8.DecodeLastRuneInString(s[:m[0]])
			lead = s[m[0]-n : m[0]]
		}
		if lead != "" && !triggerLeadRe.MatchString(lead) {
			continue
		}
		if m[1] < len(s) {
			if c := s[m[1]]; c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

// isPrismMention: the comment calls prism with the call word (triggerSpans). Only in its own prose: not in code,
// inline code or a quote (a quoted request is an old one), nor in an HTML comment.
func isPrismMention(body string) bool {
	return len(triggerSpans(proseOf(stripComments(body)))) > 0
}

// mdSeg is a piece of markdown: code (fenced blocks and inline code spans) or not.
type mdSeg struct {
	text string
	code bool
}

// fenceOpener is the fence a line opens ("" when none): three or more backticks or tildes, indented less than four
// spaces. A backtick fence's info string can't hold a backtick (CommonMark): "``` a`b" is a paragraph line.
func fenceOpener(line string) string {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) >= 4 || !(strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
		return ""
	}
	c := trimmed[:1]
	rest := strings.TrimLeft(trimmed, c)
	if c == "`" && strings.Contains(rest, "`") {
		return ""
	}
	return strings.Repeat(c, len(trimmed)-len(rest))
}

// fenceCloses: the line closes a block opened with fence.
func fenceCloses(line, fence string) bool {
	trimmed := strings.TrimLeft(line, " ")
	t := strings.TrimSpace(trimmed)
	return len(line)-len(trimmed) < 4 && strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]) == ""
}

// htmlStart is a line that starts an HTML block, as far as fences go.
var htmlStart = regexp.MustCompile(`^ {0,3}<[A-Za-z/!?]`)

// openFence is the fence of a code block s leaves open ("" when every block is closed), read the way mdSegments
// reads fences, so a ``` inside a longer fence doesn't count.
func openFence(s string) string {
	f, _, _ := openFenceAt(s)
	return f
}

// openFenceAt is openFence with the open block's info string ("suggestion", "go", ...) and the byte offset of the
// line that opened it.
func openFenceAt(s string) (fence, info string, at int) {
	off, inHTML := 0, false
	for _, line := range strings.SplitAfter(s, "\n") {
		l := strings.TrimSuffix(line, "\n")
		switch {
		case fence != "":
			if fenceCloses(l, fence) {
				fence, info = "", ""
			}
		case strings.TrimSpace(l) == "":
			inHTML = false
		case htmlStart.MatchString(l):
			inHTML = true
		default:
			if f := fenceOpener(l); f != "" && !inHTML {
				fence, at = f, off
				info = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), f[:1]))
			}
		}
		off += len(line)
	}
	return fence, info, at
}

// mdSegments splits markdown into code and prose, keeping every byte, so prose can be changed and the text put
// back together. Inline code is matched within a line; an unmatched or backslash-escaped backtick is prose. A fence
// inside an HTML block (from a line starting with a tag to the next blank line) is no code: GitHub reads it as part
// of the HTML, where an @mention pings.
func mdSegments(s string) []mdSeg {
	var out []mdSeg
	add := func(t string, code bool) {
		if t == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].code == code {
			out[n-1].text += t
			return
		}
		out = append(out, mdSeg{t, code})
	}
	fence := "" // the open fence, e.g. "```"
	inHTML := false
	for _, line := range strings.SplitAfter(s, "\n") {
		l := strings.TrimSuffix(line, "\n")
		if fence != "" {
			add(line, true)
			if fenceCloses(l, fence) {
				fence = ""
			}
			continue
		}
		switch {
		case strings.TrimSpace(l) == "":
			inHTML = false
		case htmlStart.MatchString(l):
			inHTML = true
		}
		if f := fenceOpener(l); f != "" && !inHTML {
			fence = f
			add(line, true)
			continue
		}
		for i := 0; i < len(line); {
			j := strings.IndexByte(line[i:], '`')
			if j < 0 {
				add(line[i:], false)
				break
			}
			add(line[i:i+j], false)
			k := i + j
			if bs := len(line[:k]) - len(strings.TrimRight(line[:k], "\\")); bs%2 == 1 { // \` is a plain backtick
				add("`", false)
				i = k + 1
				continue
			}
			n := 0
			for k+n < len(line) && line[k+n] == '`' {
				n++
			}
			run := line[k : k+n]
			end := -1 // the closing run of exactly n backticks
			for p := k + n; p < len(line); {
				q := strings.IndexByte(line[p:], '`')
				if q < 0 {
					break
				}
				m := 0
				for p+q+m < len(line) && line[p+q+m] == '`' {
					m++
				}
				if m == n {
					end = p + q + m
					break
				}
				p += q + m
			}
			if end < 0 {
				add(run, false)
				i = k + n
				continue
			}
			add(line[k:end], true)
			i = end
		}
	}
	return out
}

// proseOf is the markdown without code and without quoted lines.
func proseOf(s string) string {
	var b strings.Builder
	for _, sg := range mdSegments(s) {
		if !sg.code {
			b.WriteString(sg.text)
		}
	}
	var keep []string
	for _, l := range strings.Split(b.String(), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), ">") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

// ---- the webhook: deciding whether a comment is a mention prism answers ----

// mentionHook handles a new comment on a pull request that may mention prism. isMention says whether it was one;
// when it isn't, the caller carries on as before (no command, or the watcher).
func mentionHook(event string, h ghHook, c RepoCfg, owner, name string, num int) (code int, msg string, isMention bool) {
	cm := h.Comment
	body := cm.Body
	if !isPrismMention(body) {
		return 0, "", false
	}
	accepted, decided := false, true // what was decided, for the conversation worker (mentionRouted)
	defer func() {
		if decided {
			noteMention(cm.ID, accepted)
		}
	}()
	by := cm.User.Login
	if !c.OnDemand {
		return 200, "mention not answered: on-demand reviews (and answers) are off for " + c.Repo, true
	}
	me := prismLogin()
	if cm.User.Type == "Bot" || isBot(by) {
		return 200, "mention ignored: " + by + " is a bot", true
	}
	kind, key := kindIssueComment, mentionKeyOf(owner, name, cm.ID)
	switch event {
	case "pull_request_review_comment":
		kind = kindReviewComment
	case "pull_request_review": // a review's body (hook_mentions_edit.go): review ids are numbered apart from comments
		kind, key = kindReview, reviewBodyKeyOf(owner, name, cm.ID)
	}
	// by its author, the App's bot (or its marker)
	if isPrismComment(kind, cm.ID, by, body, me) {
		return 200, "mention ignored: prism's own comment", true
	}
	if me == "" { // without its own login prism can't tell its comments from people's: it could answer itself
		return 200, "mention not answered: prism's GitHub login can't be read right now", true
	}
	// GitHub's permission, not the comment's author_association: MEMBER and COLLABORATOR include people who can
	// only read this repository. mentionRouted asks GitHub the same way (through teamWriter), so both decide alike.
	switch ok, err := canWrite(owner, name, by); {
	case err != nil: // GitHub couldn't say (a rate limit, a 502): not "no", and nothing recorded, so the inbox retries
		log.Printf("write access of %s to %s/%s: %v", by, owner, name, err)
		decided = false
		return 503, "mention not decided yet: GitHub couldn't say whether " + by + " has write access; prism tries again", true
	case !ok:
		return 200, "mention ignored: " + by + " has no write access", true
	}
	if !firstTimeKept(key) {
		decided = false // the first delivery decided
		return 200, "mention already handled", true
	}
	j := mentionJobOf(event, h, owner, name, num, me)
	enqueueMention(j)
	accepted = true
	if !j.Review { // GitHub has no reactions on a review's body
		go reactEyes(j.Owner, j.Name, j.inThread(), cm.ID)
	}
	return 202, "mention from " + by + " queued", true
}

// mentionJobOf is the job that answers the comment in h (for a review's body, h.Comment holds the review).
func mentionJobOf(event string, h ghHook, owner, name string, num int, me string) mentionJob {
	cm := h.Comment
	j := mentionJob{Owner: owner, Name: name, Num: num, Event: event, CommentID: cm.ID, URL: cm.HTMLURL,
		Body: cm.Body, By: cm.User.Login, Me: me}
	switch event {
	case "pull_request_review": // a review's body has no thread of its own: answered in the conversation
		j.Event, j.Review = "issue_comment", true
	case "pull_request_review_comment":
		j.TopID = cm.ID
		if cm.InReplyTo != 0 {
			j.TopID = cm.InReplyTo
		}
		j.Path, j.Line, j.StartLine, j.DiffHunk, j.Side = cm.Path, cm.Line, cm.StartLine, cm.DiffHunk, cm.Side
		if j.Line == 0 {
			j.Line, j.Outdated = cm.OriginalLine, true
		}
	}
	return j
}

// mentionSeen is what mentionHook decided for the comments it saw (answered as a mention or not), by comment id, so
// the conversation worker follows that decision instead of working it out again: exactly one answer each, even when
// GitHub answers the two permission checks differently. The last few thousand are kept; older ones (and those from
// before a restart) are worked out again by mentionRouted.
var mentionSeen = newRecent[int64, bool](5000)

func noteMention(id int64, accepted bool) {
	if id == 0 {
		return
	}
	mentionSeen.put(id, accepted)
}

func mentionDecision(id int64) (accepted, known bool) { return mentionSeen.get(id) }

// ---- the queue: one answer at a time per pull request ----
//
// Every question taken is answered: none is turned away for the number waiting, and each is a "mention" work row
// (recovery.go) from when it is queued until its answer ends, so a restart answers what was waiting or cut off
// (handled_comments already holds its key, so neither a redelivery nor the poll would).

var mentionQ = struct {
	sync.Mutex
	pending map[string][]mentionJob // by PR; the first is being answered, and a PR with an entry has a worker
}{pending: map[string][]mentionJob{}}

// enqueueMention queues a job for its PR's worker and reports whether it was taken. A variable so tests see the
// jobs instead of running them.
var enqueueMention = enqueueMentionReal

// mentionTarget names a question's work row: its pull request and comment, and whether it is an edit's new answer.
func mentionTarget(j mentionJob) string {
	t := fmt.Sprintf("%s %d", mentionKey(j), j.CommentID)
	if j.Review {
		t += " review"
	}
	if j.Edited {
		t += " edited"
	}
	return t
}

func mentionTitle(j mentionJob) string {
	return fmt.Sprintf("Question on %s/%s#%d", j.Owner, j.Name, j.Num)
}

// retryMention queues again a question whose answer a restart cut off, or that waited when prism stopped.
func retryMention(w Work) error {
	var j mentionJob
	if err := json.Unmarshal(w.body, &j); err != nil || j.Owner == "" || j.CommentID == 0 {
		return nil // nothing to answer from: done
	}
	// the stop may have come after the answer was posted: found by its marker, it isn't given twice
	_, said, err := postedOnPR(j.Owner, j.Name, j.Num)
	if err != nil {
		return err
	}
	kind := kindIssueComment
	if j.inThread() {
		kind = kindReviewComment
	}
	if url := said[fmt.Sprintf("mention:%s:%d", kind, j.CommentID)]; url != "" {
		if !j.Edited {
			return nil
		}
		// an edited question's new answer replaces the one there: it must be on record to be found (editMentionAnswer)
		if id := commentURLID(url); id != 0 && answerOf(j.Owner, j.Name, j.Num, kind, j.CommentID) == 0 {
			noteAnswer(j.Owner, j.Name, j.Num, kind, id, fmt.Sprintf("<!-- prism:mention id=%d -->", j.CommentID))
		}
	}
	enqueueMention(j)
	return errLater // the worker records the end
}

// runMentionJob answers one mention; a variable so tests can watch the queue.
var runMentionJob = runMention

// mentionSlot bounds answers across pull requests: each is a Claude run with its own checkout, and mentions on
// thirty PRs must not start thirty. Two keeps a second person from waiting on the first.
var mentionSlot = make(chan struct{}, 2)

func mentionKey(j mentionJob) string { return fmt.Sprintf("%s#%d", repoKey(j.Owner, j.Name), j.Num) }

func enqueueMentionReal(j mentionJob) bool {
	k := mentionKey(j)
	workSet("mention", mentionTarget(j), mentionTitle(j), "queued", j)
	mentionQ.Lock()
	q, running := mentionQ.pending[k]
	mentionQ.pending[k] = append(q, j)
	mentionQ.Unlock()
	if !running {
		go mentionWorker(k)
	}
	return true
}

func mentionWorker(k string) {
	for {
		mentionQ.Lock()
		q := mentionQ.pending[k]
		if len(q) == 0 {
			delete(mentionQ.pending, k)
			mentionQ.Unlock()
			return
		}
		j := q[0]
		mentionQ.Unlock()
		mentionSlot <- struct{}{} // across PRs, at most cap(mentionSlot) answers run at once
		dbExec(`UPDATE work SET status = 'running', updated_at = now() WHERE id = $1 AND status = 'queued'`, workID("mention", mentionTarget(j)))
		unread := false
		if err := noPanic("mention "+mentionTarget(j), func() error { return runMentionJob(j) }); err != nil {
			// runMention told the person on the pull request already ("couldn't answer, ask again"): not retried
			log.Printf("mention %s by %s (comment %d): %v", k, j.By, j.CommentID, err)
			var un *questionUnread
			if unread = errors.As(err, &un); unread { // nobody knows whether it is still asked: tried again, by the recovery policy
				if un.posted {
					j.Posted = true
					workSet("mention", mentionTarget(j), mentionTitle(j), "running", j)
				}
				workFailed("mention", mentionTarget(j), mentionTitle(j), un.err)
			}
		}
		if !unread {
			workDone("mention", mentionTarget(j))
		}
		<-mentionSlot
		mentionQ.Lock()
		mentionQ.pending[k] = mentionQ.pending[k][1:]
		mentionQ.Unlock()
	}
}

// ---- answering ----

type mentionOut struct {
	Intent        string `json:"intent"` // answer | change
	Reply         string `json:"reply"`
	ChangeRequest string `json:"change_request"`
}

// mentionCtx is what prism read to answer: the PR, its checkout and diff, and the comment's surroundings.
type mentionCtx struct {
	Cfg     RepoCfg
	PR      *ghPR
	Tree    string // the PR head, checked out read-only
	DiffDir string // holds pr.diff
	Human   string // people's review comments
	Thread  string // the review thread or the conversation before the comment, for the prompt
	Finding string // the finding of prism's own this thread is on, if it is
	Review  string // prism's latest review of the PR
	// ReviewClean: Review read only what people with write access wrote (Review.WritersOnly), or there is none.
	ReviewClean bool
	lines       []ctxLine
	cleanup     func()
}

// ctxLine is one comment of the thread or conversation the prompt shows, or a note in its place.
type ctxLine struct {
	who, at, body string
	kind          string // kindIssueComment or kindReviewComment
	prism         bool   // prism wrote it
	head          bool   // prism's finding the thread is on (the same text as mentionCtx.Finding)
	note          string // instead of a comment, e.g. "(3 earlier comments left out)"
}

// threadText is the thread or conversation for a prompt. With keep, comments by anyone keep refuses are left out,
// and so are prism's own after the first such comment (an answer to it may carry what they said) and every answer
// of prism's not known to be clean (cleanAnswer: the comment it answered may since have been deleted, or be out of
// the window this reads); left says whether any was.
func (mc *mentionCtx) threadText(keep func(login string) bool) (text string, left bool) {
	var b strings.Builder
	for _, l := range mc.lines {
		switch {
		case l.note != "":
			b.WriteString(l.note + "\n")
		case l.prism && left:
			fmt.Fprintf(&b, "[%s] prism (you): (left out: written after a comment by someone without write access)\n", l.at)
		case l.prism && keep != nil && !l.head && !cleanAnswer(l.kind, l.body):
			fmt.Fprintf(&b, "[%s] prism (you): (left out: it may repeat what someone without write access wrote)\n", l.at)
			left = true
		case l.prism:
			fmt.Fprintf(&b, "[%s] prism (you): %s\n", l.at, untrustedText(clipRunes(strings.TrimSpace(stripComments(l.body)), 1500)))
		case keep != nil && !keep(l.who):
			fmt.Fprintf(&b, "[%s] %s: (left out: written by someone without write access)\n", l.at, l.who)
			left = true
		default:
			fmt.Fprintf(&b, "[%s] %s: %s\n", l.at, l.who, untrustedText(clipRunes(strings.TrimSpace(stripComments(l.body)), 1500)))
		}
	}
	return b.String(), left
}

// writersView is the thread for a run that may only read what people with write access wrote (writer says who),
// and whether anything a run on mc reads was left out of it: a comment by anyone else, an answer of prism's that may
// carry one, the PR's title and description when its author can't write, a review comment by someone who can't, or
// a review of prism's that read any of these.
func (mc *mentionCtx) writersView(writer func(login string) bool) (thread string, left bool) {
	thread, left = mc.threadText(writer)
	if mc.PR == nil || !writer(mc.PR.User.Login) || !mc.ReviewClean {
		left = true
	}
	for _, l := range strings.Split(mc.Human, "\n") { // "- <login> ..." per review comment, which the first run read
		if f := strings.Fields(l); len(f) > 1 && f[0] == "-" && !writer(f[1]) {
			left = true
		}
	}
	return thread, left
}

// cleanAnswers are the mentions (by postedKey of the comment that asked) prism answered having read only what people
// with write access wrote (writersView): only those answers may reach the run that can push (changeVars). Kept in
// memory only: after a restart every earlier answer counts as one that may carry someone else's text.
var cleanAnswers = newRecent[string, struct{}](20000)

// answerMarker is the marker prism ends an answer with, naming the comment it answered.
var answerMarker = regexp.MustCompile(`(?m)^<!-- prism:mention id=([0-9]+) -->[ \t]*\r?$`)

// cleanAnswer: body, one of prism's comments of kind, is an answer prism gave from writers' text alone. An answer is
// posted where it was asked, so it is of the same kind as the comment it answers.
func cleanAnswer(kind, body string) bool {
	m := answerMarker.FindAllStringSubmatch(body, -1)
	if len(m) == 0 {
		return false
	}
	id, err := strconv.ParseInt(m[len(m)-1][1], 10, 64)
	_, clean := cleanAnswers.get(postedKey(kind, id))
	return err == nil && clean
}

// noteCleanAnswer records that the answer to j is being given from writers' text alone.
func noteCleanAnswer(j mentionJob) {
	kind := kindIssueComment
	if j.inThread() {
		kind = kindReviewComment
	}
	cleanAnswers.put(postedKey(kind, j.CommentID), struct{}{})
}

// fetchIssueComments reads the PR's conversation (oldest first, at most 1000). A variable so tests never reach GitHub.
var fetchIssueComments = func(owner, name string, num int) ([]ghComment, error) {
	gh := newGH()
	var all []ghComment
	for page := 1; page <= 10; page++ {
		var cs []ghComment
		if err := gh.do("GET", fmt.Sprintf("repos/%s/%s/issues/%d/comments?per_page=100&page=%d", owner, name, num, page), nil, &cs); err != nil {
			return all, err
		}
		all = append(all, cs...)
		if len(cs) < 100 {
			break
		}
	}
	return all, nil
}

const mentionHistory = 10 // earlier comments of the conversation or thread the model sees

func mentionContext(j mentionJob, me string) (*mentionCtx, error) {
	c, ok := repoConfig(j.Owner, j.Name)
	if !ok {
		return nil, fmt.Errorf("%s/%s is no longer listed", j.Owner, j.Name)
	}
	pc, err := fetchPRContext(j.Owner, j.Name, j.Num)
	if err != nil {
		return nil, err
	}
	dir, cleanup, err := writeTemp("prism-mention-", map[string]string{"pr.diff": pc.Diff})
	if err != nil {
		return nil, err
	}
	mc := &mentionCtx{Cfg: c, PR: pc.PR, Tree: pc.Tree, DiffDir: dir, Human: pc.Human, cleanup: cleanup,
		Review: "(prism has not reviewed this pull request)", ReviewClean: true}
	var head int64 // the comment of prism's finding the thread is on
	line := func(kind string, id int64, who, at, body string) {
		mc.lines = append(mc.lines, ctxLine{who: who, at: at, body: body, kind: kind, prism: isPrismComment(kind, id, who, body, me),
			head: head != 0 && id == head})
	}
	if j.inThread() {
		// the thread as GitHub has it: earlier comments, and whether it is one of prism's findings
		pt, err := fetchThreads(j.Owner, j.Name, j.Num)
		if err != nil {
			log.Printf("mention %s/%s#%d: reading the thread: %v; answering without it", j.Owner, j.Name, j.Num, err)
		}
		for _, t := range pt.Threads {
			if !threadHas(t, j) {
				continue
			}
			nodes := t.Comments.Nodes
			if i := slices.IndexFunc(nodes, func(x ghThreadComment) bool { return x.DatabaseID == j.CommentID }); i >= 0 {
				nodes = nodes[:i] // what came before the request
			}
			first := 0
			if len(nodes) > 0 {
				if fp := threadFP(nodes[0], me); fp != "" {
					mc.Finding = findingText(j, fp, nodes[0].Body)
					head = nodes[0].DatabaseID
				}
			}
			if len(nodes) > mentionHistory {
				first = len(nodes) - mentionHistory
				mc.lines = append(mc.lines, ctxLine{note: fmt.Sprintf("(%d earlier comments left out)", first)})
				if mc.Finding == "" { // the first comment says what the thread is about: keep it
					line(kindReviewComment, nodes[0].DatabaseID, nodes[0].Author.Login, nodes[0].CreatedAt, nodes[0].Body)
				}
			}
			for _, x := range nodes[first:] {
				line(kindReviewComment, x.DatabaseID, x.Author.Login, x.CreatedAt, x.Body)
			}
			break
		}
	} else {
		cs, err := fetchIssueComments(j.Owner, j.Name, j.Num)
		if err != nil {
			log.Printf("mention %s/%s#%d: reading the conversation: %v; answering without it", j.Owner, j.Name, j.Num, err)
		}
		if i := slices.IndexFunc(cs, func(x ghComment) bool { return x.ID == j.CommentID }); i >= 0 {
			cs = cs[:i]
		}
		var keep []ghComment
		for _, x := range cs { // prism's summary comment and bots add nothing a person said
			if x.User.Type != "Bot" && !isBot(x.User.Login) && !strings.Contains(x.Body, stickyMarker) {
				keep = append(keep, x)
			}
		}
		for _, x := range keep[max(0, len(keep)-mentionHistory):] {
			line(kindIssueComment, x.ID, x.User.Login, x.CreatedAt, x.Body)
		}
	}
	mc.Thread, _ = mc.threadText(nil)
	if rv := latestReviewOf(j.Owner, j.Name, j.Num); rv != nil {
		rv.mu.Lock()
		mc.Review = fmt.Sprintf("Review %s, at %s:\n%s", rv.ID, shortSHA(rv.PR.HeadSHA), reviewDigest(rv))
		mc.ReviewClean = rv.WritersOnly
		rv.mu.Unlock()
	}
	return mc, nil
}

// threadHas: the review thread holds the comment (or starts with the comment it replies to).
func threadHas(t ghThread, j mentionJob) bool {
	for i, c := range t.Comments.Nodes {
		if c.DatabaseID == j.CommentID || (i == 0 && j.TopID != 0 && c.DatabaseID == j.TopID) {
			return true
		}
	}
	return false
}

// findingText is prism's finding a thread is on: from its review when prism still has it, else the comment as posted.
func findingText(j mentionJob, fp, posted string) string {
	for _, rv := range reviewsOfPR(j.Owner, j.Name, j.Num) {
		rv.mu.Lock()
		for _, f := range rv.Findings {
			if f.Fingerprint == fp {
				s := fmt.Sprintf("On `%s` line %d, %s %s (%s): %s\n\n%s", f.Path, f.Line, f.Severity, f.Category, f.Status, f.Title, f.Body)
				rv.mu.Unlock()
				return untrustedText(clipRunes(s, 4000))
			}
		}
		rv.mu.Unlock()
	}
	return untrustedText(clipRunes(strings.TrimSpace(stripComments(posted)), 4000))
}

// mentionVars fills prompts/mention.md.
func mentionVars(j mentionJob, mc *mentionCtx) map[string]string {
	where := "the pull request's conversation (a general comment, not on a line)"
	suggest := "as a ```diff block (a unified diff with the file paths)"
	if j.inThread() {
		path := untrustedText(clipRunes(j.Path, 300)) // a file name is the PR author's text too
		lines := fmt.Sprintf("line %d", j.Line)
		if j.StartLine > 0 && j.StartLine < j.Line {
			lines = fmt.Sprintf("lines %d-%d", j.StartLine, j.Line)
		}
		where = fmt.Sprintf("a review thread on `%s`, %s", path, lines)
		switch {
		case j.Side == "LEFT": // a suggestion would land on the head's lines, not these
			where += " of the base (the code before the change)"
		case j.Outdated:
			where += " where the thread was (the head has changed those lines since)"
		default: // the same rule suggestionFor uses
			suggest = fmt.Sprintf("as a GitHub suggestion block (```suggestion) holding the new text of exactly %s of `%s` when "+
				"the change replaces only those lines; otherwise as a ```diff block (a unified diff with the file paths)", lines, path)
		}
	}
	thread := "(nothing before it)"
	if strings.TrimSpace(mc.Thread) != "" {
		thread = mc.Thread
	}
	finding := ""
	if mc.Finding != "" {
		finding = "The thread is on a finding you (prism) posted in your review:\n<finding>\n" + mc.Finding + "\n</finding>\n"
	}
	hunk := ""
	if j.inThread() && strings.TrimSpace(j.DiffHunk) != "" {
		hunk = "The diff hunk the thread is on:\n<hunk>\n" + untrustedText(clip(j.DiffHunk, 6000)) + "\n</hunk>\n"
	}
	return map[string]string{"repo": j.Owner + "/" + j.Name, "num": fmt.Sprint(j.Num), "title": untrustedText(clipRunes(mc.PR.Title, 300)),
		"author": orDash(mc.PR.User.Login), "by": j.By, "where": where, "request": untrustedText(clipRunes(strings.TrimSpace(stripComments(j.Body)), 4000)),
		"thread": thread, "finding": finding, "hunk": hunk, "description": untrustedText(orNone(clipRunes(stripComments(mc.PR.Body), 4000))),
		"human": untrustedText(orNone(mc.Human)), "review": mc.Review, "head": shortSHA(mc.PR.Head.SHA),
		"diff": filepath.Join(mc.DiffDir, "pr.diff"), "suggest": suggest}
}

// runMention answers one mention, in the place it was asked.
func runMention(j mentionJob) error {
	if back, err := questionTakenBack(j, false); back || err != nil { // taken back while it waited: nothing is read or spent
		return err
	}
	if j.Posted || !j.Edited && answerOf(j.Owner, j.Name, j.Num, j.answerKind(), j.CommentID) != 0 {
		return nil // answered before prism stopped, or by an edit's answer while this waited to be tried again
	}
	if advisoriesCommand(j.Body) { // "@<app> advisories": answered from what prism has, no model run (advisory_main.go)
		return postAnswer(j, advisoriesReply(j.Owner, j.Name, j.Num), false)
	}
	if why := overBudget(); why != "" {
		log.Printf("mention %s by %s: %s", mentionKey(j), j.By, why)
		return postAnswer(j, limitReached()+", so it can't answer this until next month, or until an admin raises the "+limitWord(claudeBilling())+" in prism's Settings.", false)
	}
	me := prismLogin()
	// Without its login, or under another account, prism would read the thread as one account and post as another:
	// it doesn't answer, but says so, as the comment already has its eyes and won't be delivered again.
	switch {
	case me == "":
		return errors.Join(fmt.Errorf("prism's GitHub login can't be read right now; not answered"), postAnswer(j, "prism couldn't answer this time. Ask again in a while.", false))
	case j.Me != "" && !strings.EqualFold(me, j.Me):
		return errors.Join(fmt.Errorf("prism's GitHub account changed since this was asked; not answered"), postAnswer(j, "prism couldn't answer this time. Ask again in a while.", false))
	}
	mc, err := mentionContext(j, me)
	if err != nil {
		return errors.Join(fmt.Errorf("reading the pull request: %w", err), postAnswer(j, "prism couldn't read this pull request just now, so it can't answer. Ask again in a while.", false))
	}
	defer mc.cleanup()
	var out mentionOut
	err = runModel(context.Background(), ModelRun{Prompt: fill(prompt("mention.md"), mentionVars(j, mc)), Schema: mentionSchema,
		Dir: mc.Tree, AddDirs: []string{mc.DiffDir}, MaxTurns: 30, Timeout: 6 * time.Minute, Effort: "medium", MaxBudgetUSD: 1.5}, &out)
	if err != nil {
		return errors.Join(fmt.Errorf("claude: %w", err), postAnswer(j, "prism couldn't answer this time. Ask again in a while.", false))
	}
	if mc.Cfg.Push { // only a run that can push asks; it costs a permission check per person in the thread
		known := map[string]bool{}
		if _, left := mc.writersView(func(l string) bool { return strings.EqualFold(l, j.By) || teamWriter(j.Owner, j.Name, l, known) }); !left {
			noteCleanAnswer(j)
		}
	}
	text := strings.TrimSpace(out.Reply)
	if out.Intent == "change" {
		// a merged or closed pull request still gets answers, but its code isn't changed or pushed to (prstate.go)
		if st := mentionPRState(j, mc.PR); prClosed(st) {
			text = closedReply(st, "change its code")
		} else {
			if back, err := questionTakenBack(j, false); back || err != nil { // nobody asks for the change any more
				return err
			}
			text = mentionChange(j, mc, out)
			if text == "" { // taken back before the push: no answer, even when GitHub can't say so again now
				_, err := questionTakenBack(j, false)
				return err
			}
			return postAnswer(j, text, true) // the change may be pushed: never made twice, and the person is told
		}
	} else if text == "" {
		text = "prism read the code but has nothing to add here."
	}
	return postAnswer(j, text, false)
}

// postIssueComment adds a comment to the PR's conversation. A variable so tests never reach GitHub.
var postIssueComment = func(owner, name string, num int, body string) error {
	out, err := postConversationComment(owner, name, num, body) // own.go
	if err == nil {
		noteAnswer(owner, name, num, kindIssueComment, out.ID, body)
	}
	return err
}

// postMentionReply posts the answer where the question was: in the review thread, or in the conversation.
func postMentionReply(j mentionJob, text string) error {
	if j.Edited { // the question was edited: prism's answer is updated where it is (hook_mentions_edit.go)
		if done, err := editMentionAnswer(j, text); done {
			return err
		}
	}
	body := mentionReply(text, j)
	if j.inThread() {
		if err := replyToThread(j.Owner, j.Name, j.Num, j.TopID, body); err != nil {
			return fmt.Errorf("reply: %w", err)
		}
		return nil
	}
	if err := postIssueComment(j.Owner, j.Name, j.Num, body); err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	return nil
}

const maxMentionReply = 6000 // characters of the answer

var ghLogin = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// mentionReply is prism's answer as posted: in the conversation it quotes the request briefly; the text is clipped
// and made safe (safeText: no HTML comments or prism markers, @mentions and @<app> outside code defused); then
// "Asked by @user" (prism's own words: the one mention that pings) and prism's marker.
func mentionReply(text string, j mentionJob) string {
	var b strings.Builder
	if !j.inThread() {
		q := strings.Join(strings.Fields(proseQuote(j.Body)), " ")
		if q != "" {
			fmt.Fprintf(&b, "> %s\n\n", safeText(clipRunes(q, 200)))
		}
	}
	b.WriteString(safeText(clipReply(strings.TrimSpace(text), maxMentionReply)))
	asked := "Asked"
	if ghLogin.MatchString(j.By) {
		asked += " by @" + j.By
	}
	if strings.HasPrefix(j.URL, "https://github.com/") {
		asked += " in [this " + map[bool]string{true: "review", false: "comment"}[j.Review] + "](" + j.URL + ")"
	}
	if j.Edited {
		asked += ". Updated after the question was edited"
	}
	fmt.Fprintf(&b, "\n\n<sub>%s.</sub>\n\n<!-- prism:mention id=%d -->", asked, j.CommentID)
	return b.String()
}

// clipReply clips the answer to n runes. A code block it leaves open is closed, or the rest (prism's footer
// included) would become code; a suggestion block the cut went through is left out whole, as GitHub would offer
// the cut one as the new text of all the commented lines.
func clipReply(s string, n int) string {
	c := clipRunes(s, n)
	f, info, at := openFenceAt(c)
	switch {
	case f == "":
		return c
	case c != s && strings.EqualFold(firstWord(info), "suggestion"):
		return strings.TrimRight(c[:at], "\n") + "\n\n(The suggested change was too long to show here.)"
	}
	return c + "\n" + f
}

func firstWord(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

// markerRe is prism's own marker syntax (prism:fp=, prism:sfp=, prism:sticky, ...): later reviews trust it in
// prism's comments, and it tells prism's comments from people's (ownMarker, own.go), so text prism posts for a model
// or a person must not carry it. It covers every marker ownMarker accepts, and the outbox's review marker.
var markerRe = regexp.MustCompile(`(?i)(prism):(fp=|sfp=|sticky|summary|diagrams|mention|reply|ask|review:)`)

func defuseMarkers(s string) string { return markerRe.ReplaceAllString(s, "$1\u200b:$2") }

// defuseTrigger breaks every call word in s that would call prism (triggerSpans) with a zero-width space after the
// "@": it reads the same, pings no one, and prism's own posts never call it, even without their marker. A call word
// inside a word, an email address or a link is left whole, so they keep working. Callers keep code out of it (safeText, defuseTriggerText).
func defuseTrigger(s string) string {
	spans := triggerSpans(s)
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range spans {
		b.WriteString(s[last : m[0]+1]) // up to and including the "@"
		b.WriteString(zwsp)
		last = m[0] + 1
	}
	b.WriteString(s[last:])
	return b.String()
}

// defuseTriggerText is defuseTrigger on the prose of markdown s: code keeps every byte (a suggestion stays exact).
func defuseTriggerText(s string) string {
	var b strings.Builder
	for _, sg := range mdSegments(s) {
		if sg.code {
			b.WriteString(sg.text)
		} else {
			b.WriteString(defuseTrigger(sg.text))
		}
	}
	return b.String()
}

// safeText is text from a model or a person made safe to post as prism. Outside code: HTML comments are removed
// (until none is left, so pieces can't join into one) and a "<!--" left open is escaped (it would hide what
// follows, prism's marker included), and @mentions and @<app> are defused (no pings, no calls to prism).
// Everywhere: prism's marker syntax is broken. Code keeps every other byte, so a suggestion or a diff from git stays
// exact.
func safeText(s string) string {
	var b strings.Builder
	for _, sg := range mdSegments(s) {
		if sg.code {
			b.WriteString(defuseMarkers(sg.text))
			continue
		}
		t := sg.text
		for u := stripComments(t); u != t; u = stripComments(t) {
			t = u
		}
		t = strings.ReplaceAll(t, "<!--", "&lt;!--")
		b.WriteString(defuseMarkers(defuseTrigger(defuseAt(t))))
	}
	return b.String()
}

// proseQuote is the request for a one-line quote: no code blocks, no HTML comments, and code spans as plain text.
func proseQuote(s string) string {
	var b strings.Builder
	for _, sg := range mdSegments(stripComments(s)) {
		if !sg.code {
			b.WriteString(sg.text)
		} else if !strings.Contains(sg.text, "\n") {
			b.WriteString(strings.Trim(sg.text, "`"))
		}
	}
	return b.String()
}

// ---- one answer when a mention is a reply to prism's own finding ----

// mentionRouted: this comment in one of prism's own threads will be answered as a mention (by mentionHook), so the
// conversation worker (reply.go) leaves it alone. When mentionHook saw the comment, its decision stands (mentionSeen).
// Otherwise (an old comment, or prism restarted) it is worked out the same way: the repository answers mentions
// (they arrive by the webhook, or by the mention poll without one: poll.go) and the comment is a mention by a person
// GitHub says can write, not a bot, not prism.
func mentionRouted(owner, name string, c ghThreadComment, me string, writers map[string]bool) bool {
	if accepted, known := mentionDecision(c.DatabaseID); known { // mentionHook saw it: its decision stands
		return accepted
	}
	if handledBefore(mentionKeyOf(owner, name, c.DatabaseID)) { // taken as a question, before a restart too
		return true
	}
	// not decided by mentionHook: only a fresh comment may still be on its way to it (the webhook, the next poll).
	// An older one it never saw (the poll reads each pull request's newest threads) is the conversation worker's,
	// or nobody would answer it.
	if at, err := time.Parse(time.RFC3339, c.CreatedAt); err == nil && pollClock().Sub(at) > max(15*time.Minute, 2*mentionPollEvery()+mentionOverlap) {
		return false
	}
	cfg, ok := repoConfig(owner, name)
	if !ok || !cfg.OnDemand || isBot(c.Author.Login) || isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) {
		return false
	}
	if !isPrismMention(c.Body) {
		return false
	}
	return teamWriter(owner, name, c.Author.Login, writers)
}

// threadForReplies is the thread as the conversation worker should see it: without the comments answered as
// mentions, and without the answers to the question in prism's reply (withoutAskAnswers). The first comment (prism's own) is always kept.
func threadForReplies(t ghThread, owner, name, me string, writers map[string]bool) ghThread {
	t = withoutAskAnswers(t, owner, name)
	var keep []ghThreadComment
	for i, c := range t.Comments.Nodes {
		if i > 0 && mentionRouted(owner, name, c, me, writers) {
			continue
		}
		keep = append(keep, c)
	}
	t.Comments.Nodes = keep
	return t
}
