package main

// Pull request changes that are not pushes (ev-prdesc): the title, description or base branch edited, and a pull
// request converted to a draft. The router (hookevents.go) has already recorded a new base (notePRBase) before
// these run, as before, so learning from the merge reads the branch it targets now.
//
//   - Title or description edited: prism never reviews again for it (that still waits for a push or the review
//     command). It re-checks only the findings of its latest review that depend on what the text says (the stated
//     intent, a description that doesn't match the code, a linked issue), with the verifier's own question asked
//     again against the new text. A finding that no longer applies is marked refuted, gets a short reply in its
//     thread when it was posted, and the summary comment and the commit status follow. A change of whitespace or
//     ticked checkboxes is not a change. Quick edits in a row are one (debounce). The re-check is work in the work
//     table: over the budget or a usage limit it waits (recovery.go) and the review page says so; nothing is said on
//     the pull request.
//   - Base branch edited: the review page says the review was against the old base and offers Review again.
//   - Converted to a draft, in a repository that skips drafts: an automatic review that is queued and hasn't started
//     is stopped (its work row is done, the review records why). Marked ready again, it starts as before.
//   - Without a webhook, the watcher's pass reads the title, description and base with the threads it reads anyway
//     and hands a change to the router as an "edited" event (pollPRChange), so polling behaves the same.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PRChange is what changed on the pull request since its review read it, other than a push. Shown on the review
// page.
type PRChange struct {
	BaseFrom string     `json:"base_from,omitempty"` // the branch the review was against
	BaseTo   string     `json:"base_to,omitempty"`   // the branch the pull request targets now
	BaseBy   string     `json:"base_by,omitempty"`
	BaseAt   string     `json:"base_at,omitempty"`
	Desc     *DescCheck `json:"desc,omitempty"` // the re-check after the title or description was edited
}

// DescCheck is the re-check of the findings that depend on the title or description.
type DescCheck struct {
	State    string            `json:"state"` // checking | waiting (for the budget or a usage limit) | checked
	Note     string            `json:"note,omitempty"`
	By       string            `json:"by,omitempty"` // who edited it ("" when polling found it)
	At       string            `json:"at"`
	Version  string            `json:"version"`             // which text it is about (descVersion)
	Done     map[string]string `json:"done,omitempty"`      // fingerprint -> the verifier's verdict on that text
	NoLonger int               `json:"no_longer,omitempty"` // findings that no longer apply
}

// draftStopped is why an automatic review that hadn't started ended: it begins with "Stopped: ", an ending that is
// not a problem to retry (classifyErr).
const draftStopped = "Stopped: the pull request was converted to a draft before its review started"

// hookPREdited: pull_request "edited" (changes.title, changes.body or changes.base say what it was before).
func hookPREdited(e *hookEvent) (int, string) {
	ch := e.H.Changes
	if ch == nil {
		return 200, "nothing changed"
	}
	var out hookResults
	if ch.Base != nil && ch.Base.Ref != nil {
		out.add(prBaseEdited(e))
	}
	if ch.Title != nil || ch.Body != nil {
		out.add(prDescEdited(e))
	}
	if len(out.msgs) == 0 {
		return 200, "nothing prism reads changed"
	}
	return out.result()
}

// prBaseEdited records on the latest review that it was against another base: its page offers Review again. Changed
// back, the note goes. notePRBase already recorded the new base for learning from the merge.
func prBaseEdited(e *hookEvent) (int, string) {
	to := e.H.PullRequest.Base.Ref
	msg := "base branch is " + to + " now"
	rv := latestReviewOf(e.Owner, e.Name, e.Num)
	if rv == nil || to == "" {
		return 200, msg
	}
	rv.mu.Lock()
	from := rv.PR.Base
	nc := PRChange{}
	if rv.PRChange != nil {
		nc = *rv.PRChange
	}
	changed := false
	switch {
	case from != "" && from != to && nc.BaseTo != to:
		nc.BaseFrom, nc.BaseTo, nc.BaseBy, nc.BaseAt = from, to, e.H.Sender.Login, time.Now().UTC().Format(time.RFC3339)
		changed = true
	case from == to && nc.BaseTo != "":
		nc.BaseFrom, nc.BaseTo, nc.BaseBy, nc.BaseAt = "", "", "", ""
		changed = true
	}
	if changed {
		rv.PRChange = &nc
	}
	rv.mu.Unlock()
	if changed {
		rv.save()
	}
	if from == "" || from == to {
		return 200, msg
	}
	return 200, msg + "; review " + rv.ID + " was against " + from + ": its page offers Review again"
}

// prDescWork is what a re-check needs: the work row's body, so recovery.go can run it again.
type prDescWork struct {
	Owner   string `json:"owner"`
	Name    string `json:"name"`
	Num     int    `json:"num"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	By      string `json:"by,omitempty"`
	Version string `json:"version"` // the event's version (hookVersion): each edit is acted on once
	// Writer: the person who edited it can push. Only then does a re-check's "no longer applies" settle a finding
	// (its status, the thread, the commit status); the author without write access, or an editor polling couldn't
	// name, gets a suggestion a person with write access confirms (a fork's author can't argue a finding away)
	Writer bool `json:"writer,omitempty"`
}

func (pw prDescWork) target() string { return repoKey(pw.Owner, pw.Name) + "#" + strconv.Itoa(pw.Num) }
func (pw prDescWork) title() string {
	return fmt.Sprintf("Re-check findings after the description of %s/%s#%d changed", pw.Owner, pw.Name, pw.Num)
}

// prDescEdited: the title or description was edited. Checked here (cheap, no model): not prism's own change, not a
// bot, the pull request is open, it has a finished review, the text changed meaningfully, and the person who edited
// it wrote the pull request or can push. The re-check itself runs once the text has been quiet for editDebounce.
func prDescEdited(e *hookEvent) (int, string) {
	pr, by := e.H.PullRequest, e.H.Sender.Login
	switch {
	case isOwnEdit(e):
		return 200, "ignored: prism's own change (or prism's login can't be read right now)"
	case by != "" && (e.H.Sender.Type == "Bot" || isBot(by)):
		return 200, "ignored: " + by + " is a bot"
	case pr.State == "closed" || pr.Merged || prClosed(loadPRState(e.Owner, e.Name, e.Num).State):
		return 200, "description edited on a closed pull request: nothing to re-check"
	}
	rv := latestReviewOf(e.Owner, e.Name, e.Num)
	if rv == nil {
		return 200, "description edited: no finished review of this pull request yet; the next review reads it"
	}
	rv.mu.Lock()
	same := descVersion(rv.PR.Title, rv.PR.Body) == descVersion(pr.Title, pr.Body)
	rv.mu.Unlock()
	if same {
		return 200, "description edited: only whitespace or checkboxes changed"
	}
	// an empty sender is polling's (GitHub doesn't say who): GitHub lets only the author and people who can push edit
	// a pull request, so that is a person allowed to edit, but not known to be able to push
	writer := false
	if by != "" {
		ok, err := canWrite(e.Owner, e.Name, by)
		if err != nil { // GitHub couldn't say: not "no"; the event inbox retries the delivery
			log.Printf("write access of %s to %s/%s: %v", by, e.Owner, e.Name, err)
			return 503, "description edit not decided yet: GitHub couldn't say whether " + by + " has write access; prism tries again"
		}
		if !ok && !strings.EqualFold(by, pr.User.Login) {
			return 200, "ignored: " + by + " has no write access"
		}
		writer = ok
	}
	pw := prDescWork{Owner: e.Owner, Name: e.Name, Num: e.Num, Title: pr.Title, Body: pr.Body, By: by, Version: hookVersion(e), Writer: writer}
	wait := editDebounce
	if by != "" && !writer {
		// the author who can't push (a fork's) spends the team's model money on every re-check: their text must stay
		// put for longer, and is re-checked at most once an hour per pull request, so edits in a loop cost nothing
		if last, ok := outsiderDescChecks.get(pw.target()); ok && time.Since(last) < outsiderDescEvery {
			return 200, "description edited by " + by + ", who can't push: re-checked at most once an hour; the next review reads it"
		}
		wait *= outsiderDescQuiet
	}
	debounce("edit:pull_request:"+pw.target(), wait, func() {
		if by != "" && !writer {
			outsiderDescChecks.put(pw.target(), time.Now())
		}
		prDescStart(pw)
	})
	return 202, "description edited: prism re-checks the findings of review " + rv.ID + " that depend on it"
}

// A description edit by the author who can't push waits outsiderDescQuiet times editDebounce for quiet (10 minutes),
// and such re-checks run at most once per outsiderDescEvery per pull request (outsiderDescChecks, in memory).
const (
	outsiderDescQuiet = 30
	outsiderDescEvery = time.Hour
)

var outsiderDescChecks = newRecent[string, time.Time](5000)

// prDescStart runs the re-check of one edit once (a redelivery, the second webhook or the poll finding the same edit
// does nothing) as work: a failure or a pause is retried by recovery.go, and a restart mid-way runs it again.
func prDescStart(pw prDescWork) {
	if !handleOnce("pull_request", repoKey(pw.Owner, pw.Name), pw.target(), pw.Version) {
		return
	}
	workSet("prdesc", pw.target(), pw.title(), "running", pw)
	workEnded("prdesc", pw.target(), pw.title(), prDescRecheck(pw))
}

// retryPRDesc runs a waiting or failed re-check again (recovery.go's workers), in the background: it is a model run
// per finding, and the posts, deliveries and resumes that come due meanwhile mustn't wait behind it on the runner.
// The run records its own end, and takes a conversation slot (convAcquire) so a budget raise doesn't start them all.
func retryPRDesc(w Work) error {
	var pw prDescWork
	if err := json.Unmarshal(w.body, &pw); err != nil || pw.Num == 0 {
		return nil // nothing kept to run
	}
	workSet("prdesc", pw.target(), "", "queued", nil) // until it holds its slot: a restart while it waits counts no crash
	go noPanic("re-checking "+pw.target(), func() error {
		convAcquire()
		defer convRelease()
		workRunning("prdesc", pw.target())
		workEnded("prdesc", pw.target(), pw.title(), prDescRecheck(pw))
		return nil
	})
	return errLater
}

// prDescVerdict is the verifier's answer about one finding against the new text.
type prDescVerdict struct {
	Verdict string `json:"verdict"` // confirmed | refuted | uncertain
	Reason  string `json:"reason"`
}

var prDescSchema = object(obj{"verdict": enum("confirmed", "refuted", "uncertain"), "reason": str}, "verdict", "reason")

// prDescRecheck re-checks the latest review's findings that depend on the title or description against the text in
// pw. What each finding's verdict was is saved as it is decided, so a retry continues where it stopped; the review
// keeps the text it was checked against (PR.Title, PR.Body) only once every finding is done.
func prDescRecheck(pw prDescWork) error {
	o, n, num := pw.Owner, pw.Name, pw.Num
	if prClosed(loadPRState(o, n, num).State) { // closed or merged meanwhile: nothing more is said on it
		return nil
	}
	rv, err := latestReviewOfErr(o, n, num)
	if err != nil { // couldn't read: retried, never taken for "no review"
		return err
	}
	if rv == nil {
		return nil
	}
	defer rv.hold()() // saved after every finding, across model runs: the store must not load a second copy meanwhile
	ver := descVersion(pw.Title, pw.Body)
	rv.mu.Lock()
	oldTitle, oldBody, head := rv.PR.Title, rv.PR.Body, rv.PR.HeadSHA
	same := descVersion(oldTitle, oldBody) == ver
	done := map[string]string{}
	noLonger := 0
	if rv.PRChange != nil && rv.PRChange.Desc != nil && rv.PRChange.Desc.Version == ver {
		done, noLonger = maps.Clone(rv.PRChange.Desc.Done), rv.PRChange.Desc.NoLonger
		if done == nil {
			done = map[string]string{}
		}
	}
	var todo []Finding
	for _, f := range rv.Findings {
		if descDependent(f) && done[f.Fingerprint] == "" {
			todo = append(todo, *f)
		}
	}
	rv.mu.Unlock()
	if same { // checked already, or edited back to what the review read
		return nil
	}
	setDesc := func(state, note string) {
		rv.mu.Lock()
		nc := PRChange{}
		if rv.PRChange != nil {
			nc = *rv.PRChange
		}
		nc.Desc = &DescCheck{State: state, Note: note, By: pw.By, At: time.Now().UTC().Format(time.RFC3339), Version: ver, Done: maps.Clone(done), NoLonger: noLonger}
		rv.PRChange = &nc
		if state == "checked" { // the review now holds the text its findings were checked against
			rv.PR.Title, rv.PR.Body = pw.Title, pw.Body
		}
		rv.mu.Unlock()
		rv.save()
	}
	wait := func(err error) error {
		why := "the model's usage limit resets"
		if pe := (pauseErr{}); errors.As(err, &pe) && pe.reason == "budget" {
			why = "the monthly budget allows it"
		}
		setDesc("waiting", "prism re-checks the findings that depend on the title or description when "+why+".")
		return err
	}
	if len(todo) == 0 {
		setDesc("checked", "No finding depends on the title or description.")
		return nil
	}
	if err := threadHeld(); err != nil {
		return wait(err)
	}
	dir, err := prHead(o, n, num, head)
	if err != nil {
		return fmt.Errorf("checkout: %w", err)
	}
	changed := noLonger > 0 // a retry after an earlier run refuted one: the summary and status still follow
	for i := range todo {
		f := &todo[i]
		if err := threadHeld(); err != nil { // no count caps: money and limits bound it, and the rest waits
			return wait(err)
		}
		v, err := prDescVerify(rv, f, dir, oldTitle, oldBody, pw)
		if err != nil {
			return err
		}
		suggest := v.Verdict == "refuted" && !pw.Writer // only a writer's edit settles a finding: else a person confirms
		if suggest {
			v.Verdict = "suggested"
		}
		if v.Verdict == "refuted" && postedOutcome(f.Outcome) {
			if err := prDescReply(rv, f, v.Reason); err != nil {
				return err
			}
		}
		rv.mu.Lock()
		for _, x := range rv.Findings {
			if x.Fingerprint != f.Fingerprint || !descDependent(x) {
				continue
			}
			note := "Re-checked after the title or description was edited: " + strings.TrimSpace(v.Reason)
			switch v.Verdict {
			case "refuted":
				switch x.Status {
				case "verified":
					rv.Stats.Verified--
				case "uncertain":
					rv.Stats.Uncertain--
				}
				rv.Stats.Refuted++
				x.Status, x.VerifierReason = "refuted", note
				rv.RiskBeforeEdit = true // the page and the summary comment say so next to the risk
				changed = true
			case "confirmed", "uncertain":
				x.VerifierReason = note
			case "suggested": // nothing settled: no status, count, thread reply or commit status moves
				x.VerifierReason = "Re-checked after the title or description was edited by someone who can't push: it suggests this no longer applies (" +
					strings.TrimSpace(v.Reason) + "). A person with write access decides."
			}
			x.Comment = renderComment(x)
		}
		rv.mu.Unlock()
		done[f.Fingerprint] = v.Verdict
		if v.Verdict == "refuted" {
			noLonger++
		}
		setDesc("checking", "")
	}
	setDesc("checked", "")
	if changed {
		rv.mu.Lock()
		rv.SummaryBody = renderBody(rv)
		posted := rv.Sticky != ""
		rv.mu.Unlock()
		rv.save()
		if posted && wantsSticky(rv) { // the summary comment lists the findings: it follows, in place
			postSticky(rv)
		}
		statusDone(rv) // a finding that no longer applies no longer blocks
	}
	return nil
}

// prDescVerify asks the verifier again about one finding, against the new title and description, with the code the
// review read checked out.
func prDescVerify(rv *Review, f *Finding, dir, oldTitle, oldBody string, pw prDescWork) (prDescVerdict, error) {
	var v prDescVerdict
	vProv, vModel := verifierRoute("")
	st := &RunStats{Pass: "verify", FindingID: f.ID + "-description", Model: resolveModelFor(cmpOr(vProv, activeProvider()), vModel)}
	rv.mu.Lock()
	head := rv.PR.HeadSHA
	rv.mu.Unlock()
	err := runModel(context.Background(), ModelRun{
		Prompt: fill(prompt("prdesc.md"), map[string]string{"repo": pw.Owner + "/" + pw.Name, "num": strconv.Itoa(pw.Num), "path": f.Path,
			"line": lineRange(f), "severity": f.Severity, "category": f.Category, "finding": untrustedText(f.Title + "\n\n" + f.Body),
			"old_title": untrustedText(oldTitle), "old_body": untrustedText(clip(oldBody, 4000)),
			"new_title": untrustedText(pw.Title), "new_body": untrustedText(clip(pw.Body, 4000)), "head": shortSHA(head)}),
		Schema: prDescSchema, Dir: dir, Provider: vProv, Model: vModel, Effort: "medium", MaxTurns: 15, MaxBudgetUSD: 1,
		Timeout: 10 * time.Minute, Stats: st,
	}, &v)
	rv.addRun(st, err)
	return v, err
}

// prDescReply says, in the finding's thread, that it no longer applies. The thread's first comment is known from
// the watcher, or looked up; a comment that is gone has no thread to answer.
func prDescReply(rv *Review, f *Finding, reason string) error {
	rv.mu.Lock()
	o, n, num := rv.PR.Owner, rv.PR.Repo, rv.PR.Number
	rv.mu.Unlock()
	top := int64(0)
	if f.Thread != nil {
		top = f.Thread.Comment
	}
	if top == 0 {
		me := prismLogin()
		if me == "" {
			return errors.New("prism's GitHub login can't be read right now; try again in a minute")
		}
		pt, err := fetchThreads(o, n, num)
		if err != nil {
			return err
		}
		t, ok := prismThreads(pt.Threads, me)[f.Fingerprint]
		if !ok || len(t.Comments.Nodes) == 0 || t.Comments.Nodes[0].DatabaseID == 0 {
			return nil
		}
		top = t.Comments.Nodes[0].DatabaseID
	}
	text := "This no longer applies now that the title or description was edited. " + strings.TrimSpace(reason)
	err := replyToThread(o, n, num, top, replyBody(text, f.Fingerprint))
	if ae := (*APIError)(nil); errors.As(err, &ae) && ae.Status == 404 {
		return nil // the comment was deleted meanwhile
	}
	return err
}

// descDependsRe: a finding that relies on what the title or description says: the pull request's stated intent, a
// description that doesn't match the code, a linked issue.
var descDependsRe = regexp.MustCompile(`(?i)\b(pr|pull request)('s)? (title|description|body|summary)\b|\bthe (title|description)\b|` +
	`\bdescription (says|states|claims|promises|mentions|describes)\b|\bstated (intent|goal|purpose|behaviou?r)\b|` +
	`\b(intent|purpose|goal) of (the|this) (pr|pull request|change)\b|\blinked issue|\b(fixes|closes|resolves) #\d+|\bissue #\d+`)

// descDependent: a finding still in play (not removed or dismissed on the pull request) whose text relies on the
// title or description.
func descDependent(f *Finding) bool {
	if (f.Status != "verified" && f.Status != "uncertain") || f.Withdrawn != nil || f.Advisory != nil || goneFromPR(f) {
		return false
	}
	switch f.Outcome {
	case "", "posted", "posted_edited", "disputed":
	default:
		return false // settled: dismissed, addressed, resolved, conceded, skipped
	}
	return descDependsRe.MatchString(f.Title + "\n" + f.Body + "\n" + f.VerifierReason)
}

var checkboxRe = regexp.MustCompile(`(?i)\[[ x]\]`)

// descVersion names a title and description by what they say: whitespace and ticked checkboxes don't count.
func descVersion(title, body string) string {
	s := checkboxRe.ReplaceAllString(title+"\n"+body, "[ ]")
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(s), " ")))
	return hex.EncodeToString(sum[:6])
}

// hookPRConvertedToDraft: pull_request "converted_to_draft". In a repository that skips drafts, an automatic review
// that is queued and hasn't started is stopped: one waiting for a turn, or paused at its turn for the budget or a
// limit (its work row is done, so recovery.go doesn't start it). One already running finishes.
func hookPRConvertedToDraft(e *hookEvent) (int, string) {
	if !e.Cfg.SkipDrafts {
		return 200, "drafts are reviewed in " + e.Cfg.Repo + ": nothing to cancel"
	}
	auto := func(rv *Review) bool { return rv.Trigger != nil && rv.Trigger.Source == "github" && rv.StartedAt == "" }
	var stopped []string
	for _, rv := range runningReviewsOf(e.Owner, e.Name, e.Num) {
		rv.mu.Lock()
		queued := auto(rv) && !rv.stopReq
		rv.mu.Unlock()
		if queued && rv.stopWith(draftStopped) == nil { // its run ends as stopped and its work row is done (reviewEnded)
			stopped = append(stopped, rv.ID)
		}
	}
	for _, rv := range reviewsOfPR(e.Owner, e.Name, e.Num) {
		rv.mu.Lock()
		paused := rv.Status == "error" && auto(rv) && rv.Recovery != nil && rv.ResumedBy == "" && !rv.Stopped
		if paused {
			rv.Error, rv.Stopped, rv.Recovery = draftStopped, true, nil
		}
		id := rv.ID
		rv.mu.Unlock()
		if paused {
			workDone("review", id)
			rv.emit(Event{Phase: "error", Message: draftStopped})
			rv.save()
			stopped = append(stopped, id)
		}
	}
	if len(stopped) == 0 {
		return 200, "converted to a draft: no automatic review was waiting to start"
	}
	log.Printf("%s#%d converted to a draft: stopped %s before it started", e.Cfg.Repo, e.Num, strings.Join(stopped, ", "))
	return 200, "converted to a draft: stopped " + strings.Join(stopped, ", ") + " before it started; it starts again when marked ready"
}

// pollPRChange: without a live webhook, the watcher's pass hands what it read of the pull request (its title,
// description and base) to the router as an "edited" event when it differs from what the latest review read, so a
// polled change is handled exactly like a delivered one. GitHub doesn't say who edited it: the sender is empty.
func pollPRChange(owner, name string, num int, pt prThreads) {
	if pt.Title == "" || pt.State != "OPEN" || webhookLive(owner, name) {
		return
	}
	rv := latestReviewOf(owner, name, num)
	if rv == nil {
		return
	}
	rv.mu.Lock()
	title, body, base := rv.PR.Title, rv.PR.Body, rv.PR.Base
	noted := rv.PRChange != nil && rv.PRChange.BaseTo == pt.Base
	rv.mu.Unlock()
	changes := map[string]any{}
	if descVersion(title, body) != descVersion(pt.Title, pt.Body) {
		changes["title"], changes["body"] = map[string]any{"from": title}, map[string]any{"from": body}
	}
	if pt.Base != "" && base != "" && pt.Base != base && !noted {
		changes["base"] = map[string]any{"ref": map[string]any{"from": base}}
	}
	if len(changes) == 0 {
		return
	}
	b, _ := json.Marshal(map[string]any{"action": "edited", "repository": map[string]any{"full_name": owner + "/" + name}, "changes": changes,
		"pull_request": map[string]any{"number": num, "state": "open", "title": pt.Title, "body": pt.Body, "base": map[string]any{"ref": pt.Base},
			"head": map[string]any{"sha": pt.HeadSHA}}})
	var h ghHook
	if err := json.Unmarshal(b, &h); err != nil {
		return
	}
	code, msg := routeEvent("pull_request", h, true)
	log.Printf("watch %s/%s#%d: the pull request was edited: %d %s", owner, name, num, code, msg)
}
