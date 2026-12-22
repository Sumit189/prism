package main

// Guiding a review from its chat. When the review is wrong, or made a false assumption, a person tells prism in the
// review's chat (talk.go). prism reads the code again with that explanation and its answer may carry proposals:
//
//   - withdraw: the finding was wrong. It gets status "withdrawn", is never posted and leaves the counts. Already
//     posted, prism replies in its GitHub thread that it was wrong and why, resolves the thread and records
//     "conceded"; otherwise the decision is "dismissed".
//   - edit: correct the finding's title, body, severity or category, keeping what it replaced (Finding.Edited).
//     Already posted, prism edits its own comment on GitHub (outcome posted_edited).
//   - add: a finding the review missed, on a changed line of this PR. It is "verified" with source "chat" (shown as
//     "Added from chat") and posted with the review like any other.
//   - rerun: run the review again with the person's notes for the review and verify prompts (rvguide.go).
//
// cleanFindingProposals validates what the model proposed before it is stored; a person who may post the review
// applies or dismisses each one (POST /api/reviews/{id}/chat/{msg}/apply, /dismiss). A proposal is refused (409) when
// the finding changed since, the review was run again or replaced, or (for what would post on GitHub) the pull
// request is merged or closed. Every applied withdraw and edit is a decision (source "chat") and a lesson held for
// the pull request (holdLesson: learned only if it merges into the main branch).

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxFindingProps = 8 // proposals one answer may carry
	maxPropEvidence = 5 // evidence lines per proposal
)

var (
	severities = map[string]bool{"high": true, "medium": true, "low": true}
	categories = map[string]bool{"bug": true, "security": true, "performance": true, "reliability": true, "data": true,
		"maintainability": true, "convention": true, "tests": true, "overengineering": true}
)

// FindingNote says who added or withdrew a finding from the chat, when and why; Status is the finding's status
// before it was withdrawn.
type FindingNote struct {
	By     string `json:"by"`
	At     string `json:"at"`
	Reason string `json:"reason,omitempty"`
	Status string `json:"status,omitempty"`
	Said   string `json:"said,omitempty"`  // Bypass: what prism did on the pull request (replied, resolved, or why not)
	Admin  bool   `json:"admin,omitempty"` // Bypass: an admin decided (only an admin's settles a protected finding: bypassSettles)
}

// FindingEdit is one correction from the chat: who made it and why, and the finding's text before it.
type FindingEdit struct {
	By       string `json:"by,omitempty"`
	At       string `json:"at,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Severity string `json:"severity"`
	Category string `json:"category"`
}

type ProposalEvidence struct {
	Path string `json:"path"`
	Line int    `json:"line"`
}

// FindingProposal is one change to the review that waits for a person who may post it.
type FindingProposal struct {
	Op        string             `json:"op"`                   // withdraw | edit | add | rerun
	FindingID string             `json:"finding_id,omitempty"` // withdraw, edit
	Title     string             `json:"title,omitempty"`      // edit: only the fields that change; add: all of them
	Body      string             `json:"body,omitempty"`
	Severity  string             `json:"severity,omitempty"`
	Category  string             `json:"category,omitempty"`
	Path      string             `json:"path,omitempty"` // add
	Line      int                `json:"line,omitempty"`
	EndLine   int                `json:"end_line,omitempty"`
	Guidance  string             `json:"guidance,omitempty"` // rerun: the notes the next review reads
	Why       string             `json:"why"`
	Evidence  []ProposalEvidence `json:"evidence,omitempty"`
	Was       *FindingEdit       `json:"was,omitempty"`    // edit: the finding when it was proposed
	Posted    bool               `json:"posted,omitempty"` // the finding was on GitHub when proposed
	Base      string             `json:"base,omitempty"`   // withdraw, edit: the finding's signature when proposed
	Status    string             `json:"status"`           // pending | applied | dismissed
	By        string             `json:"by,omitempty"`
	At        string             `json:"at,omitempty"`
	Result    string             `json:"result,omitempty"`  // add: the new finding's id; rerun: the new review's id
	Learned   string             `json:"learned,omitempty"` // withdraw, edit: what became of the lesson (holdLesson)
	Note      string             `json:"note,omitempty"`    // what applying did on GitHub, in one sentence
}

type rawFindingProposal struct {
	Op        string `json:"op"`
	FindingID string `json:"finding_id"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Severity  string `json:"severity"`
	Category  string `json:"category"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	EndLine   int    `json:"end_line"`
	Guidance  string `json:"guidance"`
	Why       string `json:"why"`
	Evidence  []struct {
		Path string `json:"path"`
		Line int    `json:"line"`
	} `json:"evidence"`
}

// talkAnswer is what the review chat's run returns (talkSchema).
type talkAnswer struct {
	Answer    string               `json:"answer"`
	Proposals []rawFindingProposal `json:"proposals"`
}

// talkSchema: severity and category are free strings here and checked by cleanFindingProposals, so a proposal that
// doesn't need them can leave them empty.
var talkSchema = object(obj{
	"answer": str,
	"proposals": array(object(obj{
		"op": enum("withdraw", "edit", "add", "rerun"), "finding_id": str,
		"title": str, "body": str, "severity": str, "category": str,
		"path": str, "line": integer, "end_line": integer, "guidance": str, "why": str,
		"evidence": array(object(obj{"path": str, "line": integer}, "path", "line")),
	}, "op", "why")),
}, "answer")

// findingByID is the review's finding with that id, or nil. The caller holds rv.mu.
func findingByID(rv *Review, id string) *Finding {
	for _, f := range rv.Findings {
		if f.ID == id {
			return f
		}
	}
	return nil
}

// findingSig is what a proposal was made against: a changed finding (text, place, verdict, posted or not) makes it
// stale.
func findingSig(f *Finding) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%d\x00%d\x00%v", f.Title, f.Body, f.Severity, f.Category,
		f.Status, f.Path, f.Line, f.StartLine, postedOutcome(f.Outcome)))
	return hex.EncodeToString(h[:])[:16]
}

func cleanTitle(s string) string { return flatLine(strings.TrimSpace(s), 200) }
func cleanBody(s string) string  { return clipRunes(strings.TrimSpace(s), 4000) }
func cleanWord(s string) string  { return strings.ToLower(strings.TrimSpace(s)) }

// cleanFindingProposals keeps the proposals a person can apply: a known op with a reason; withdraw and edit only for
// a finding of this review that isn't withdrawn, one proposal per finding; an edit that changes something, with a
// severity and category from the allowed sets; an add on a changed line of this PR's diff (every line of it in one
// hunk, on the new side), with a title, body, severity, category and at least one evidence line that exists, not a
// finding the review already has, and not once the review is posted; one rerun with notes. At most
// maxFindingProps. Evidence is kept only at lines that exist in the checkout read (tree). Text is clipped here and
// made safe (safeText) where it is posted.
func cleanFindingProposals(rv *Review, in []rawFindingProposal, tree string) []FindingProposal {
	lines := map[string]int{}
	lineCount := func(p string) int {
		if n, ok := lines[p]; ok {
			return n
		}
		n := 0
		if b, err := readInTree(tree, p); err == nil && len(b) > 0 {
			n = strings.Count(string(b), "\n")
			if b[len(b)-1] != '\n' {
				n++
			}
		}
		lines[p] = n
		return n
	}
	rv.mu.Lock()
	defer rv.mu.Unlock()
	diff := commentable(rv.Files)
	out := []FindingProposal{}
	seen := map[string]bool{}
	for _, r := range in {
		if len(out) >= maxFindingProps {
			break
		}
		p := FindingProposal{Op: r.Op, Why: flatLine(strings.TrimSpace(r.Why), 600), Status: "pending"}
		if p.Why == "" {
			continue
		}
		for _, e := range r.Evidence {
			if len(p.Evidence) >= maxPropEvidence {
				break
			}
			path := relPath(tree, e.Path)
			if path == "" || e.Line <= 0 || e.Line > lineCount(path) {
				continue
			}
			ev := ProposalEvidence{Path: path, Line: e.Line}
			dup := false
			for _, x := range p.Evidence {
				dup = dup || x == ev
			}
			if !dup {
				p.Evidence = append(p.Evidence, ev)
			}
		}
		switch r.Op {
		case "withdraw", "edit":
			f := findingByID(rv, strings.TrimSpace(r.FindingID))
			if f == nil || f.Status == "withdrawn" || seen[f.ID] {
				continue
			}
			p.FindingID, p.Base, p.Posted = f.ID, findingSig(f), postedOutcome(f.Outcome)
			if r.Op == "edit" {
				p.Was = &FindingEdit{Title: f.Title, Body: f.Body, Severity: f.Severity, Category: f.Category}
				var ok bool
				if p.Title, p.Body, p.Severity, p.Category, ok = editFields(f, r.Title, r.Body, r.Severity, r.Category); !ok {
					continue
				}
			}
			seen[f.ID] = true
		case "add":
			if rv.Submitted != nil {
				continue // posted or settled: submitReview refuses it, so nothing added could be posted
			}
			path, start, end := relPath(tree, r.Path), r.Line, r.EndLine
			if end == 0 {
				end = start
			}
			t, b, sv, c := cleanTitle(r.Title), cleanBody(r.Body), cleanWord(r.Severity), cleanWord(r.Category)
			if path == "" || start <= 0 || end < start || !canComment(diff, path, end, start) || t == "" || b == "" || !severities[sv] || !categories[c] || len(p.Evidence) == 0 {
				continue
			}
			fp := fingerprint(path, t)
			if seen["add:"+fp] || findingByFP(rv, fp) != nil {
				continue
			}
			seen["add:"+fp] = true
			p.Path, p.Line, p.Title, p.Body, p.Severity, p.Category = path, start, t, b, sv, c
			if end > start {
				p.EndLine = end
			}
		case "rerun":
			g := clipRunes(strings.TrimSpace(r.Guidance), maxGuidance)
			if g == "" || seen["rerun"] {
				continue
			}
			seen["rerun"], p.Guidance = true, g
		default:
			continue
		}
		out = append(out, p)
	}
	return out
}

// editFields is an edit's new title, body, severity and category: only those that change ("" for the rest). ok is
// false when nothing changes or a severity or category isn't one of the allowed values.
func editFields(f *Finding, title, body, sev, cat string) (t, b, s, c string, ok bool) {
	t, b, s, c = cleanTitle(title), cleanBody(body), cleanWord(sev), cleanWord(cat)
	if (s != "" && !severities[s]) || (c != "" && !categories[c]) {
		return "", "", "", "", false
	}
	if t == f.Title {
		t = ""
	}
	if b == strings.TrimSpace(f.Body) {
		b = ""
	}
	if s == f.Severity {
		s = ""
	}
	if c == f.Category {
		c = ""
	}
	return t, b, s, c, t != "" || b != "" || s != "" || c != ""
}

func findingByFP(rv *Review, fp string) *Finding {
	for _, f := range rv.Findings {
		if f.Fingerprint == fp {
			return f
		}
	}
	return nil
}

// relPath is a path the model gave, relative to the checkout (it may give it absolute, or with a/ b/ ./), or "" when
// it points outside.
func relPath(tree, p string) string {
	p = strings.Trim(strings.TrimSpace(p), "`")
	if p == "" {
		return ""
	}
	p = normPath(tree, p)
	if filepath.IsAbs(p) || p == "." || p == ".." || strings.HasPrefix(p, "../") || len(p) > 300 {
		return ""
	}
	return p
}

// mayPost is who may post a review on GitHub, the rule POST /api/reviews/{id}/submit follows: anyone signed in
// (an admin or a member, or the token link) posts it as a comment; only an admin may approve or request changes,
// which applying a proposal never does.
func mayPost(w *who) bool { return w != nil && (w.ViaToken || w.Email != "") }

// recountLocked counts the review's verdicts again after a finding was withdrawn or added, without ranking or
// selecting anything again (finalize would). The caller holds rv.mu.
func recountLocked(rv *Review) {
	rv.Stats.Verified, rv.Stats.Uncertain, rv.Stats.Refuted = 0, 0, 0
	for _, f := range rv.Findings {
		switch f.Status {
		case "verified":
			rv.Stats.Verified++
		case "uncertain":
			rv.Stats.Uncertain++
		case "refuted":
			rv.Stats.Refuted++
		}
	}
	if rv.Submitted == nil {
		rv.SummaryBody = renderBody(rv)
	}
}

// reviewStale says why proposals on rv can no longer be applied ("" when they can): it isn't finished, or it was
// run again or replaced by a newer review of the pull request.
func reviewStale(rv *Review) string {
	rv.mu.Lock()
	st, repl, again := rv.Status, rv.ReplacedBy, rv.GuidedRerun
	rv.mu.Unlock()
	switch {
	case st != "done":
		return "this review isn't finished"
	case again != "":
		return "this review was run again since (" + again + "); ask in the newer review"
	case repl != "":
		return "a newer review replaced this one (" + repl + "); ask in the newer review"
	}
	if o := otherReviews(rv); o.newerDone || o.newerRunning {
		return "a newer review of this pull request exists; ask in the newer review"
	}
	return ""
}

// replyLanded: prism's reply body is in the thread under its comment top already (a reply whose answer was lost).
func replyLanded(pr PRInfo, fp string, top int64, body string) bool {
	t, me, ok, err := prismThread(pr.Owner, pr.Repo, pr.Number, fp)
	if err != nil || !ok || t.Comments.Nodes[0].DatabaseID != top {
		return false
	}
	for _, c := range t.Comments.Nodes[1:] {
		if strings.TrimSpace(c.Body) == strings.TrimSpace(body) && isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) {
			return true
		}
	}
	return false
}

// editReviewComment changes the text of one of prism's own review comments. A variable so tests never reach GitHub.
var editReviewComment = func(owner, name string, id int64, body string) error {
	return editCommentText(owner, name, kindReviewComment, id, body) // own.go
}

// prismThread is the GitHub thread of one of prism's posted findings, found by its fingerprint among prism's own
// comments, and prism's login. ok is false when the finding isn't a line comment on the PR (it may be in the summary).
func prismThread(owner, name string, num int, fp string) (t ghThread, me string, ok bool, err error) {
	me = prismLogin()
	if me == "" {
		return t, "", false, codeErr{502, "couldn't read prism's GitHub login; try again"}
	}
	pt, err := fetchThreads(owner, name, num)
	if err != nil {
		return t, me, false, codeErr{502, "couldn't read the pull request's conversations from GitHub: " + err.Error()}
	}
	t, ok = prismThreads(pt.Threads, me)[fp]
	return t, me, ok && len(t.Comments.Nodes) > 0 && t.Comments.Nodes[0].DatabaseID != 0, nil
}

// lessonOf is the lesson a correction teaches, worded like "Dismiss and teach".
func lessonOf(why string, f *Finding) string {
	return clipRunes(fmt.Sprintf("%s (re: %q in %s)", strings.TrimSpace(why), f.Title, f.Path), 500)
}

// holdChatLesson keeps the lesson for the pull request (learned only if it merges into the main branch) and notes it
// on the finding, so the review page and a later release (setTalkLearned) see what became of it.
func holdChatLesson(rv *Review, f Finding, why, by string) string {
	lesson := lessonOf(why, &f)
	learned, err := holdLesson(rv.PR.Owner, rv.PR.Repo, rv.PR.Number, rv.ID, &f, lesson, by)
	if err != nil {
		log.Printf("chat lesson on %s: %v", rv.ID, err)
		return ""
	}
	rv.mu.Lock()
	if x := findingByID(rv, f.ID); x != nil {
		if x.Talk == nil {
			x.Talk = &Talk{}
		}
		x.Talk.Lesson, x.Talk.LessonBy, x.Talk.Learned = lesson, by, learned
	}
	rv.mu.Unlock()
	rv.save()
	return learned
}

// rvDecideLocks: one decision on a pull request's review proposals at a time (prLock), so two never apply over each
// other's findings; decisions on other pull requests don't wait behind one whose GitHub calls are slow.
var rvDecideLocks [64]sync.Mutex

// answerThread replies in the thread of prism's comment fp on the pull request (its marker, safeText) and, when
// resolve, resolves the thread (a member's decision on a protected comment leaves it open for an admin). known is the thread as the watcher last saw it: with its comment and thread ids prism answers it
// directly, without reading every thread on the pull request to find it. replied is false when the comment isn't a
// line comment there (it may be in the summary): no thread to answer. A failed reply is a 502 and nothing else
// happens; a failed resolve is only logged. The caller defers resolving.Delete(fp) and records what prism did before
// it returns: until then the watcher reads the resolution (its webhook comes at once) as prism's, not the team's.
func answerThread(pr PRInfo, fp string, known *ThreadInfo, text string, resolve bool) (replied, resolved bool, err error) {
	if err := checkPostable(pr.Owner, pr.Repo, pr.Number); err != nil {
		return false, false, err
	}
	var top int64
	var id string
	var done bool
	lookup := func() (bool, error) {
		t, _, ok, err := prismThread(pr.Owner, pr.Repo, pr.Number, fp)
		if ok {
			top, id, done = t.Comments.Nodes[0].DatabaseID, t.ID, t.IsResolved
		}
		return ok, err
	}
	if known != nil && known.Comment != 0 {
		top, id, done = known.Comment, known.Node, known.State == "resolved"
	} else if ok, err := lookup(); err != nil || !ok {
		return false, false, err
	}
	err = replyToThread(pr.Owner, pr.Repo, pr.Number, top, replyBody(text, fp))
	if ae := (*APIError)(nil); errors.As(err, &ae) && ae.Status == 404 && known != nil && known.Comment != 0 {
		// the comment the watcher saw is gone (deleted): prism's comment is looked for again, and with none there is no
		// thread to answer
		if ok, lerr := lookup(); lerr != nil || !ok {
			return false, false, lerr
		}
		err = replyToThread(pr.Owner, pr.Repo, pr.Number, top, replyBody(text, fp))
	}
	if err != nil && classifyErr(err).Class == classTransient && replyLanded(pr, fp, top, replyBody(text, fp)) {
		err = nil // the answer was lost (a timeout), not the reply: GitHub has it, and a second press must not repeat it
	}
	if err != nil {
		return false, false, codeErr{502, "couldn't reply on GitHub: " + err.Error()}
	}
	if done || id == "" || !resolve {
		return true, false, nil
	}
	resolving.Store(fp, true)
	if err := resolveThread(id); err != nil {
		log.Printf("resolve thread %s: %v", id, err)
		return true, false, nil
	}
	return true, true, nil
}

// applyWithdraw withdraws the finding. Posted on GitHub, prism replies in its thread first (marker, safeText) and
// resolves it, then records "conceded"; otherwise "dismissed".
func applyWithdraw(rv *Review, p *FindingProposal, by string, admin bool) error {
	rv.mu.Lock()
	f := findingByID(rv, p.FindingID)
	// set aside by a Bypass (claimed before it replies on GitHub): a second reply and decision would contradict it
	if f == nil || f.Status == "withdrawn" || f.Bypassed != nil || f.Accepted || setAsideOutcome(f.Outcome) || findingSig(f) != p.Base {
		rv.mu.Unlock()
		return codeErr{409, "the finding changed since prism proposed this; dismiss it or ask again"}
	}
	fc, pr, posted := *f, rv.PR, postedOutcome(f.Outcome)
	rv.mu.Unlock()
	var tk Talk
	if fc.Talk != nil {
		tk = *fc.Talk
	}
	if posted {
		defer resolving.Delete(fc.Fingerprint) // once what prism did is saved
		text := fmt.Sprintf("prism was wrong here, so it withdraws this finding.\n\n%s", strings.TrimSpace(p.Why))
		replied, resolved, err := answerThread(pr, fc.Fingerprint, fc.Thread, text, admin || !protectedLesson(&fc)) // one member doesn't settle a protected comment
		switch {
		case err != nil:
			return err
		case !replied:
			p.Note = "Not on GitHub as a line comment (it is in the review's summary), so there was no thread to reply in."
		case resolved:
			tk.Replies++
			tk.Resolved = true
			p.Note = "prism replied in its thread on GitHub that it was wrong, and resolved it."
		default:
			tk.Replies++
			p.Note = "prism replied in its thread on GitHub that it was wrong."
		}
	}
	now := time.Now().Format(time.RFC3339)
	rv.mu.Lock()
	f = findingByID(rv, p.FindingID)
	if f == nil {
		rv.mu.Unlock()
		return codeErr{409, "the finding is gone"}
	}
	before := f.Status
	f.Status, f.Selected = "withdrawn", false
	f.Withdrawn = &FindingNote{By: by, At: now, Reason: p.Why, Status: before}
	outcome := "dismissed"
	if posted {
		outcome = "conceded"
		tk.Verdict, tk.At = "agree", now
		tk.AgreedWriter = admin || !protectedLesson(f) // a person who may post this review decided: the team's decision, as the gate counts it (an admin's, for a protected comment)
		f.Talk = &tk
	}
	f.Outcome, f.EditRatio = outcome, 0
	d := newDecision(rv, f, outcome)
	d.Status, d.Source, d.By, d.Reason = before, "chat", by, p.Why
	recountLocked(rv)
	fc = *f
	rv.mu.Unlock()
	rv.save()
	recordDecisions(d.Repo, d)
	p.Learned = holdChatLesson(rv, fc, p.Why, by)
	return nil
}

// applyEdit corrects the finding. Posted on GitHub, prism edits its own comment first (outcome posted_edited).
func applyEdit(rv *Review, p *FindingProposal, by string) error {
	rv.mu.Lock()
	f := findingByID(rv, p.FindingID)
	// set aside by a Bypass (claimed before it replies on GitHub): a second reply and decision would contradict it
	if f == nil || f.Status == "withdrawn" || f.Bypassed != nil || f.Accepted || setAsideOutcome(f.Outcome) || findingSig(f) != p.Base {
		rv.mu.Unlock()
		return codeErr{409, "the finding changed since prism proposed this; dismiss it or ask again"}
	}
	nf, pr, posted := *f, rv.PR, postedOutcome(f.Outcome)
	rv.mu.Unlock()
	setEdit(&nf, p)
	nf.Comment = renderComment(&nf) // the fingerprint stays: the watcher finds the comment by it
	if posted {
		if err := checkPostable(pr.Owner, pr.Repo, pr.Number); err != nil {
			return err
		}
		t, _, ok, err := prismThread(pr.Owner, pr.Repo, pr.Number, nf.Fingerprint)
		if err != nil {
			return err
		}
		if !ok {
			return codeErr{409, "this finding isn't a line comment on GitHub (it is in the posted review's summary), so prism can't edit it there"}
		}
		if _, edited := personEdited(kindReviewComment, t.Comments.Nodes[0].DatabaseID); edited || nf.PersonEdited != nil {
			return codeErr{409, "a person edited prism's comment on the pull request, so prism keeps their text there"}
		}
		if err := editReviewComment(pr.Owner, pr.Repo, t.Comments.Nodes[0].DatabaseID, withFindingMarker(nf.Comment, &nf)); err != nil {
			return codeErr{502, "couldn't edit prism's comment on GitHub: " + err.Error()}
		}
		p.Note = "prism edited its comment on GitHub."
	}
	now := time.Now().Format(time.RFC3339)
	rv.mu.Lock()
	f = findingByID(rv, p.FindingID)
	if f == nil {
		rv.mu.Unlock()
		return codeErr{409, "the finding is gone"}
	}
	f.Edited = append(f.Edited, FindingEdit{By: by, At: now, Reason: p.Why, Title: f.Title, Body: f.Body, Severity: f.Severity, Category: f.Category})
	setEdit(f, p)
	f.Comment = renderComment(f)
	outcome := "edited" // corrected before posting: posting labels it again
	if posted {
		outcome, f.Outcome = "posted_edited", "posted_edited"
	}
	d := newDecision(rv, f, outcome)
	d.Source, d.By, d.Reason = "chat", by, p.Why
	recountLocked(rv)
	fc := *f
	rv.mu.Unlock()
	rv.save()
	recordDecisions(d.Repo, d)
	p.Learned = holdChatLesson(rv, fc, p.Why, by)
	return nil
}

func setEdit(f *Finding, p *FindingProposal) {
	if p.Title != "" {
		f.Title = p.Title
	}
	if p.Body != "" {
		f.Body = p.Body
	}
	if p.Severity != "" {
		f.Severity = p.Severity
	}
	if p.Category != "" {
		f.Category = p.Category
	}
}

// applyAdd adds the finding a person confirmed: verified, source "chat", preselected for posting.
func applyAdd(rv *Review, p *FindingProposal, by string) error {
	now := time.Now().Format(time.RFC3339)
	start, end := p.Line, p.EndLine
	if end == 0 {
		end = start
	}
	fp := fingerprint(p.Path, p.Title)
	rv.mu.Lock()
	var why string
	switch {
	case rv.Submitted != nil:
		why = "this review is already posted on GitHub; run it again with guidance instead"
	case !canComment(commentable(rv.Files), p.Path, end, start):
		why = "that line isn't in this pull request's diff"
	case findingByFP(rv, fp) != nil:
		why = "the review already has this finding"
	}
	if why != "" {
		rv.mu.Unlock()
		return codeErr{409, why}
	}
	n := 1
	for findingByID(rv, fmt.Sprintf("chat%d", n)) != nil {
		n++
	}
	f := &Finding{ID: fmt.Sprintf("chat%d", n), Path: p.Path, Line: end, Severity: p.Severity, Category: p.Category, Title: p.Title,
		Body: p.Body, Confidence: 1, Status: "verified", InDiff: true, Selected: true, Fingerprint: fp, Source: "chat",
		VerifierReason: "Added from the review's chat by " + by + ": " + p.Why, Added: &FindingNote{By: by, At: now, Reason: p.Why}}
	if end > start {
		f.StartLine = start
	}
	for _, e := range p.Evidence {
		f.Evidence = append(f.Evidence, Evidence{Path: e.Path, Line: e.Line})
	}
	f.Comment = renderComment(f)
	rv.Findings = append(rv.Findings, f)
	recountLocked(rv)
	p.Result = f.ID
	rv.mu.Unlock()
	rv.save()
	return nil
}

// applyRerun runs the review again through the normal pipeline, continuing from this one, with the notes.
func applyRerun(rv *Review, p *FindingProposal, by string, confirm bool) error {
	rv.mu.Lock()
	pr, url, depth := rv.PR, cmp.Or(rv.InputURL, rv.PR.URL), ""
	if rv.Preset != nil {
		depth = rv.Preset.Name
	}
	rv.mu.Unlock()
	if st := loadPRState(pr.Owner, pr.Repo, pr.Number).State; prClosed(st) { // a new review may post by itself
		return codeErr{409, "the pull request was " + st + ", so prism won't review it again from here"}
	}
	if _, ok := presets[depth]; !ok {
		depth = ""
	}
	nr, err := startRun(reviewOpts{URL: url, Depth: depth, Confirm: confirm, Run: RunOptions{Base: rv,
		Guidance: &Guidance{Text: p.Guidance, By: by, From: rv.ID, At: time.Now().Format(time.RFC3339)}}})
	if errors.As(err, new(confirmErr)) {
		return codeErr{409, err.Error()}
	}
	if err != nil {
		var ce codeErr
		if errors.As(err, &ce) {
			return err
		}
		return codeErr{400, err.Error()}
	}
	rv.mu.Lock()
	rv.GuidedRerun = nr.ID
	rv.mu.Unlock()
	rv.save()
	p.Result = nr.ID
	return nil
}

func rvChatRoutes(api registrar) {
	// Deciding one proposal: apply it (with the person's edits, when given) or dismiss it.
	decide := func(apply bool) handler {
		return func(w http.ResponseWriter, r *http.Request) (any, error) {
			if !mayPost(whoFrom(r)) {
				return nil, codeErr{403, "only someone who may post this review can apply or dismiss what prism proposes"}
			}
			rv, err := find(r)
			if err != nil {
				return nil, err
			}
			var in struct {
				Index   int  `json:"index"`
				Confirm bool `json:"confirm"` // rerun: go ahead even when the depth or usage asks to confirm
				Edits   *struct {
					Title    *string `json:"title"`
					Body     *string `json:"body"`
					Severity *string `json:"severity"`
					Category *string `json:"category"`
					Guidance *string `json:"guidance"`
				} `json:"edits"`
			}
			if err := decode(r, &in); err != nil {
				return nil, err
			}
			rv.mu.Lock()
			lk := prLock(rvDecideLocks[:], rv.PR.Owner, rv.PR.Repo, rv.PR.Number)
			rv.mu.Unlock()
			lk.Lock()
			defer lk.Unlock()
			id, _ := strconv.ParseInt(r.PathValue("msg"), 10, 64)
			m := &ChatMsg{}
			if !getMessage(chatThread(rv), id, m) || in.Index < 0 || in.Index >= len(m.Proposals) {
				return nil, codeErr{404, "no such proposal"}
			}
			p := &m.Proposals[in.Index]
			if p.Status != "pending" {
				return nil, codeErr{409, "this proposal was already " + p.Status}
			}
			by := requester(r)
			if apply && (p.Op == "withdraw" || p.Op == "edit") && !whoFrom(r).Admin && gateGuarded(rv, p.FindingID) {
				return nil, codeErr{403, "only an admin can withdraw or change a high-severity finding while this repository's prism status gates merges"}
			}
			if apply {
				if why := reviewStale(rv); why != "" {
					return nil, codeErr{409, why}
				}
				if e := in.Edits; e != nil {
					val := func(s *string, cur string) string {
						if s == nil {
							return cur
						}
						return *s
					}
					switch p.Op {
					case "edit":
						rv.mu.Lock()
						f := findingByID(rv, p.FindingID)
						var t, b, s, c string
						ok := f != nil
						if ok {
							t, b, s, c, ok = editFields(f, val(e.Title, cmp.Or(p.Title, f.Title)), val(e.Body, cmp.Or(p.Body, f.Body)),
								val(e.Severity, cmp.Or(p.Severity, f.Severity)), val(e.Category, cmp.Or(p.Category, f.Category)))
						}
						rv.mu.Unlock()
						if !ok {
							return nil, codeErr{400, "the edit changes nothing, or its severity or category isn't allowed"}
						}
						p.Title, p.Body, p.Severity, p.Category = t, b, s, c
					case "add":
						t, b, s, c := cleanTitle(val(e.Title, p.Title)), cleanBody(val(e.Body, p.Body)), cleanWord(val(e.Severity, p.Severity)), cleanWord(val(e.Category, p.Category))
						if t == "" || b == "" || !severities[s] || !categories[c] {
							return nil, codeErr{400, "a finding needs a title, a body, a severity (high, medium, low) and a category"}
						}
						p.Title, p.Body, p.Severity, p.Category = t, b, s, c
					case "rerun":
						g := clipRunes(strings.TrimSpace(val(e.Guidance, p.Guidance)), maxGuidance)
						if g == "" {
							return nil, codeErr{400, "write the notes for the next review"}
						}
						p.Guidance = g
					}
				}
				switch p.Op {
				case "withdraw":
					err = applyWithdraw(rv, p, by, whoFrom(r).Admin)
				case "edit":
					err = applyEdit(rv, p, by)
				case "add":
					err = applyAdd(rv, p, by)
				case "rerun":
					err = applyRerun(rv, p, by, in.Confirm)
				default:
					err = codeErr{400, "unknown proposal"}
				}
				if err != nil {
					return nil, err
				}
				p.Status = "applied"
			} else {
				p.Status = "dismissed"
			}
			p.By, p.At = by, time.Now().Format(time.RFC3339)
			if err := updateMessage(chatThread(rv), id, m); err != nil {
				return nil, err
			}
			noteAudit(r, "", "op", p.Op, "finding", p.FindingID, "pr", fmt.Sprintf("%s/%s#%d", rv.PR.Owner, rv.PR.Repo, rv.PR.Number))
			return map[string]any{"proposal": p}, nil
		}
	}
	api("POST /api/reviews/{id}/chat/{msg}/apply", decide(true))
	api("POST /api/reviews/{id}/chat/{msg}/dismiss", decide(false))
}

// gateGuarded: the finding is high severity and its repository's "prism" status fails on one, so settling it in
// the chat turns a failing gate green. prism members aren't tied to GitHub accounts, so their write access can't be
// checked: only an admin may (on GitHub, a person with write access settles it in the thread as before).
func gateGuarded(rv *Review, findingID string) bool {
	c, ok := repoConfig(rv.PR.Owner, rv.PR.Repo)
	if !ok || !c.Gate {
		return false
	}
	rv.mu.Lock()
	defer rv.mu.Unlock()
	f := findingByID(rv, findingID)
	return f != nil && f.Severity == "high"
}
