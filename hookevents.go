package main

// The event router: every GitHub event, from a webhook delivery (processDelivery, run from the event inbox in
// recovery.go) or found by polling (poll.go), goes through routeEvent, and from there through one table, hookTable,
// from (event, action) to its handler. Every action GitHub sends for the events prism subscribes to has a row: either
// a handler or "ignored" with the reason, which is returned to GitHub (Recent Deliveries) and logged. An action
// GitHub adds later, and prism doesn't know yet, is ignored with a reason too.
//
// The helpers every handler shares live here as well:
//   - isOwnEdit: the change was made by prism itself (its own edit, delete or dismissal): it never triggers prism.
//   - isOwnComment: the comment or review in the payload is prism's (a person edited or deleted something prism wrote).
//   - handleOnce / handledOnce: each (kind, comment id, version) is acted on once, recorded in hook_handled. version is
//     the comment's updated_at for an edit, "deleted" for a deletion (hookVersion): GitHub redelivers, and a repository
//     and its organization can each deliver the same event, so the delivery id is never the key.
//   - debounce: quick edits in a row become one piece of work (in memory: losing a timer is harmless, what was
//     handled is in the database).
//   - editOwnComment: PATCH one of prism's own comments; a failure is work for recovery.go to retry.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
)

// hookEvent is one GitHub event on its way through the router.
type hookEvent struct {
	Event, Action string
	H             ghHook
	Owner, Name   string  // the repository the payload names ("" for ping and installations)
	Cfg           RepoCfg // its settings, when listed
	Listed        bool
	Num           int  // the pull request, 0 when the payload names none
	Polled        bool // found by polling (poll.go), not delivered by a webhook
	Now           bool // an edit is handled at once, not after it settles (a kept edit retried: retryHook)

	me     string // prism's login, read once (prism)
	meRead bool
}

// prism is prism's GitHub login, read at most once per event; "" when it can't be read.
func (e *hookEvent) prism() string {
	if !e.meRead {
		e.me, e.meRead = prismLogin(), true
	}
	return e.me
}

// commentKind is the payload's comment kind as GitHub numbers it (own.go), or kindReview for a review's body.
func (e *hookEvent) commentKind() string {
	switch e.Event {
	case "pull_request_review_comment":
		return kindReviewComment
	case "pull_request_review":
		return kindReview
	}
	return kindIssueComment
}

// hookRoute is one row of the table: a handler, or why the action is ignored.
type hookRoute struct {
	run     func(*hookEvent) (int, string) // nil: ignored
	ignored string                         // why, when run is nil
	anyRepo bool                           // runs for repositories that aren't listed too (the handler decides)
	noRepo  bool                           // the payload names no repository (ping, installations)
}

func routeTo(f func(*hookEvent) (int, string)) hookRoute { return hookRoute{run: f} }
func ignoreBecause(why string) hookRoute                 { return hookRoute{ignored: why} }

// anyAction is the row for every action of an event the table doesn't name.
const anyAction = "*"

// hookTable: event -> action -> route. push and ping carry no action: their row is "". Built in init, as the handlers
// reach the polls that route through it.
var hookTable map[string]map[string]hookRoute

func init() {
	refresh := hookRoute{run: hookInstallations, noRepo: true}
	repo := func(f func(*hookEvent) (int, string)) hookRoute { return hookRoute{run: f, anyRepo: true} }
	hookTable = map[string]map[string]hookRoute{
		"ping": {"": {run: func(*hookEvent) (int, string) { return 200, "pong" }, noRepo: true}},
		"pull_request": {
			"opened":                 routeTo(hookPRReview),
			"reopened":               routeTo(hookPRReview),
			"ready_for_review":       routeTo(hookPRReview),
			"synchronize":            routeTo(hookPRReview),
			"closed":                 routeTo(hookPRClosed),
			"edited":                 routeTo(hookPREdited), // title, description or base branch (hook_prdesc.go)
			"converted_to_draft":     routeTo(hookPRConvertedToDraft),
			"labeled":                ignoreBecause("labels don't change what prism reviews"),
			"unlabeled":              ignoreBecause("labels don't change what prism reviews"),
			"assigned":               ignoreBecause("assignees don't change what prism reviews"),
			"unassigned":             ignoreBecause("assignees don't change what prism reviews"),
			"review_requested":       ignoreBecause("prism reviews on its own schedule, not on review requests"),
			"review_request_removed": ignoreBecause("prism reviews on its own schedule, not on review requests"),
			"locked":                 ignoreBecause("locking the conversation changes nothing prism reviews"),
			"unlocked":               ignoreBecause("locking the conversation changes nothing prism reviews"),
			"milestoned":             ignoreBecause("milestones don't change what prism reviews"),
			"demilestoned":           ignoreBecause("milestones don't change what prism reviews"),
			"auto_merge_enabled":     ignoreBecause("auto-merge changes nothing prism reviews; the merge itself arrives as closed"),
			"auto_merge_disabled":    ignoreBecause("auto-merge changes nothing prism reviews"),
			"enqueued":               ignoreBecause("the merge queue changes nothing prism reviews; the merge itself arrives as closed"),
			"dequeued":               ignoreBecause("the merge queue changes nothing prism reviews"),
		},
		"issue_comment": {
			"created":  routeTo(hookIssueCommentCreated),
			"edited":   routeTo(hookCommentChanged),
			"deleted":  routeTo(hookCommentChanged),
			"pinned":   ignoreBecause("pinning a comment changes nothing it says"),
			"unpinned": ignoreBecause("pinning a comment changes nothing it says"),
		},
		"pull_request_review_comment": {
			"created": routeTo(hookReviewCommentCreated),
			"edited":  routeTo(hookCommentChanged),
			"deleted": routeTo(hookCommentChanged),
		},
		"pull_request_review": {
			"submitted": routeTo(hookReviewSubmitted),
			"edited":    routeTo(hookReviewEdited),
			"dismissed": routeTo(hookReviewDismissed),
		},
		"pull_request_review_thread": {
			"resolved":   routeTo(hookThreadResolved),
			"unresolved": routeTo(hookThreadUnresolvedRoute),
		},
		"push": {"": routeTo(hookPush)},
		"repository": { // the old name is the listed one after a rename or transfer: the handlers find it (hook_repo.go)
			"archived":    repo(hookRepoArchived),
			"unarchived":  repo(hookRepoArchived),
			"deleted":     repo(hookRepoDeleted),
			"renamed":     repo(hookRepoMoved),
			"transferred": repo(hookRepoMoved),
			"privatized":  repo(hookRepoVisibility),
			"publicized":  repo(hookRepoVisibility),
			"created":     ignoreBecause("a new repository is reviewed once an admin adds it under Settings > Repositories"),
			"edited":      ignoreBecause("its description, topics or default branch: prism reads the default branch from GitHub when it needs it"),
		},
		"installation": {
			"created":                  refresh,
			"deleted":                  refresh,
			"suspend":                  refresh,
			"unsuspend":                refresh,
			"new_permissions_accepted": refresh,
			anyAction:                  refresh, // any change to the installation is read again from GitHub
		},
		"installation_repositories": {
			"added":   refresh,
			"removed": refresh,
			anyAction: refresh,
		},
	}
}

// hookRouteOf is the row for an event and action; ok is false for an event or action prism doesn't know.
func hookRouteOf(event, action string) (hookRoute, bool) {
	acts, ok := hookTable[event]
	if !ok {
		return hookRoute{}, false
	}
	if r, ok := acts[action]; ok {
		return r, true
	}
	r, ok := acts[anyAction]
	return r, ok
}

// hookNoRepo: the event's payload names no repository (ping, installations).
func hookNoRepo(event string) bool {
	for _, r := range hookTable[event] {
		return r.noRepo
	}
	return false
}

// handleGitHubEvent routes one webhook delivery.
func handleGitHubEvent(event string, h ghHook) (int, string) { return routeEvent(event, h, false) }

// routeEvent is the router: what a webhook delivered, or polling found (polled), to its handler.
func routeEvent(event string, h ghHook, polled bool) (int, string) {
	return routeEventAs(event, h, polled, false)
}

// routeEventAs is routeEvent; now: an edit is handled at once, without waiting for it to settle (a stored edit
// retried: retryHook).
func routeEventAs(event string, h ghHook, polled, now bool) (int, string) {
	e := &hookEvent{Event: event, Action: h.Action, H: h, Polled: polled, Now: now}
	r, known := hookRouteOf(event, h.Action)
	if known && r.noRepo {
		return r.run(e)
	}
	owner, name, ok := strings.Cut(h.Repository.FullName, "/")
	if !ok {
		return 400, "no repository in the payload"
	}
	e.Owner, e.Name = owner, name
	e.Cfg, e.Listed = repoConfig(owner, name)
	switch {
	case h.PullRequest != nil:
		e.Num = h.PullRequest.Number
	case h.Issue != nil:
		e.Num = h.Issue.Number
	}
	// A pull request opening, closing or reopening is recorded whether or not a review was posted (prstate.go): in a
	// listed repository always, elsewhere when prism reviewed it.
	if pr := h.PullRequest; event == "pull_request" && pr != nil && pr.Number > 0 && (h.Action == "opened" || h.Action == "closed" || h.Action == "reopened") &&
		(e.Listed || reviewedPR(owner, name, pr.Number)) {
		hookPRState(owner, name, h)
	} else if pr != nil && event == "pull_request" && e.Listed && pr.Number > 0 {
		notePRBase(owner, name, pr.Number, pr.Base.Ref) // edited (a new base), synchronize, ready_for_review…
	}
	if !e.Listed && !(known && r.anyRepo) {
		return 200, h.Repository.FullName + " is not enabled in prism: ignored"
	}
	if why := repoStopped(e.Cfg); e.Listed && why != "" && event != "repository" { // archived or deleted (hook_repo.go)
		return 200, e.Cfg.Repo + " " + why + ": ignored"
	}
	if event == "pull_request" && h.PullRequest == nil {
		return 400, "no pull_request in the payload"
	}
	switch {
	case !known && hookTable[event] == nil:
		return 200, "event " + event + " ignored"
	case !known:
		return 200, "action " + h.Action + " ignored: prism doesn't know this " + event + " action yet"
	case r.run == nil:
		return 200, "action " + h.Action + " ignored: " + r.ignored
	}
	return r.run(e)
}

// ---- the handlers of what prism did before the router (behaviour unchanged) ----

func hookInstallations(*hookEvent) (int, string) {
	if getSettings().GitHubApp.ready() { // the GitHub App was installed or changed
		go func() {
			if err := refreshInstallations(); err != nil {
				log.Printf("GitHub App: listing installations: %v", err)
			}
		}()
	}
	return 200, "installations noted"
}

// hookPRReview: opened, reopened, marked ready or pushed to: an automatic review.
func hookPRReview(e *hookEvent) (int, string) {
	c, h, pr := e.Cfg, e.H, e.H.PullRequest
	if h.Action == "synchronize" && c.Watch { // a push may address earlier comments
		go watchHook(e.Event, h)
	}
	if !c.AutoReview {
		return 200, "automatic reviews are off for " + c.Repo
	}
	if pr.Draft && c.SkipDrafts {
		return 200, "draft: waiting until it is marked ready"
	}
	rv, err := triggerReview(Trigger{Source: "github", Event: h.Action, By: h.Sender.Login, Head: pr.Head.SHA}, e.Owner, e.Name, pr.Number, "")
	if err != nil {
		return 200, "not started: " + err.Error()
	}
	return 202, "review " + rv.ID + " started"
}

// hookPRClosed: merged or closed.
func hookPRClosed(e *hookEvent) (int, string) {
	c, pr, owner, name := e.Cfg, e.H.PullRequest, e.Owner, e.Name
	// merged into the main branch: the code graph and index catch up (graph_merge.go)
	if base := pr.Base.Ref; pr.Merged && base != "" && base == mainBranch(owner, name) {
		go graphOnMerge(owner, name, fmt.Sprintf("merge of #%d", pr.Number))
	}
	// prism learns only from pull requests merged into the repository's main branch (mainbranch.go)
	if base := pr.Base.Ref; pr.Merged && c.LearnMerged && base != "" && base == mainBranch(owner, name) {
		go learnMergedRun(c.Repo, owner, name, pr.Number, base)
	}
	return 200, watchHook(e.Event, e.H)
}

// hookPush: a push to the main branch (a direct push, or a merge's own commit): the code graph catches up. A merged
// pull request also says so itself; startGraph runs one build for both.
func hookPush(e *hookEvent) (int, string) {
	h, owner, name := e.H, e.Owner, e.Name
	br, ok := strings.CutPrefix(h.Ref, "refs/heads/")
	if !ok || br != mainBranch(owner, name) || strings.Trim(h.After, "0") == "" {
		return 200, "push to " + h.Ref + ": not the main branch"
	}
	if !keepsIndex(owner, name) {
		return 200, "keeping the index up to date on merge is off for " + e.Cfg.Repo
	}
	go graphOnMerge(owner, name, "push to "+br+" at "+shortSHA(h.After))
	return 202, "updating the code graph of " + e.Cfg.Repo
}

// hookIssueCommentCreated: a new comment in a pull request's conversation: an answer about lessons, "@<app> review",
// or a question to prism.
func hookIssueCommentCreated(e *hookEvent) (int, string) {
	h, c, owner, name, event := e.H, e.Cfg, e.Owner, e.Name, e.Event
	if h.Issue == nil || h.Issue.PullRequest == nil || h.Comment == nil {
		return 200, "not a new pull request comment"
	}
	if code, msg, ok := askHook(event, h, owner, name); ok { // an answer about the PR's lessons, "@<app> lessons" (asks.go)
		return code, msg
	}
	m := reviewCommand(h.Comment.Body) // "@<app> review" starts a review
	if m == nil {
		if code, msg, ok := mentionHook(event, h, c, owner, name, h.Issue.Number); ok { // any other @<app> is a question
			return code, msg
		}
		return 200, "no command"
	}
	if !c.OnDemand {
		return 200, "on-demand reviews are off for " + c.Repo
	}
	// prism's answers carry model text, which may say "@<app> review" (safeText defuses it): its own comments (by
	// their author, the App's bot, or their marker) start nothing all the same.
	if isPrismComment(kindIssueComment, h.Comment.ID, h.Comment.User.Login, h.Comment.Body, prismLogin()) {
		return 200, "ignored: prism's own comment"
	}
	if h.Comment.User.Type == "Bot" {
		return 200, "ignored: " + h.Comment.User.Login + " has no write access"
	}
	switch ok, err := canWrite(owner, name, h.Comment.User.Login); {
	case err != nil: // GitHub couldn't say: not "no", and nothing recorded yet, so the event inbox retries the delivery
		log.Printf("write access of %s to %s/%s: %v", h.Comment.User.Login, owner, name, err)
		return 503, "review command not decided yet: GitHub couldn't say whether " + h.Comment.User.Login + " has write access; prism tries again"
	case !ok:
		return 200, "ignored: " + h.Comment.User.Login + " has no write access"
	}
	// one review per command comment: the same comment can arrive in more than one delivery (two webhooks on the
	// repository and its organization, or a redelivery with a new id), and each would start a review again
	if !firstTimeKept(reviewKeyOf(owner, name, h.Comment.ID)) {
		return 200, "review command already handled"
	}
	// a merged or closed pull request isn't reviewed: prism says so instead of spending Claude usage on it
	if st := commentPRState(owner, name, h.Issue.Number, h.Issue.State); prClosed(st) {
		j := mentionJob{Owner: owner, Name: name, Num: h.Issue.Number, Event: event, CommentID: h.Comment.ID, URL: h.Comment.HTMLURL,
			Body: h.Comment.Body, By: h.Comment.User.Login}
		if err := postMentionReply(j, closedReply(st, "review it")); err != nil {
			log.Printf("review command on %s#%d: %v", c.Repo, h.Issue.Number, err)
		}
		return 200, "not started: the pull request is " + st
	}
	go reactEyes(owner, name, false, h.Comment.ID)
	rv, err := triggerReview(Trigger{Source: "comment", Event: "comment", By: h.Comment.User.Login}, owner, name, h.Issue.Number, strings.ToLower(m[1]))
	if err != nil { // say why on the PR (once: the command is handled once), rather than nothing
		text := notStartedReply(err)
		var ar alreadyReviewed
		if errors.As(err, &ar) {
			text = sameHeadReply(ar.rv)
		}
		j := mentionJob{Owner: owner, Name: name, Num: h.Issue.Number, Event: event, CommentID: h.Comment.ID, URL: h.Comment.HTMLURL,
			Body: h.Comment.Body, By: h.Comment.User.Login}
		if err := postMentionReply(j, text); err != nil {
			log.Printf("review command on %s#%d: %v", c.Repo, h.Issue.Number, err)
		}
		return 200, "not started: " + err.Error()
	}
	return 202, "review " + rv.ID + " started"
}

// hookReviewCommentCreated: a new comment in a review thread: an answer in a lesson's thread, a question to prism,
// and the watcher. Polled comments are only questions: the watcher's and the lessons' own passes read the threads.
func hookReviewCommentCreated(e *hookEvent) (int, string) {
	h := e.H
	{ // polled too: "keep" under a question isn't a question to prism
		if c, msg, ok := askHook(e.Event, h, e.Owner, e.Name); ok { // an answer in a lesson's thread (asks.go)
			if !e.Polled && c == 200 && h.PullRequest != nil && h.PullRequest.State == "open" { // the thread is still followed: what didn't answer the lesson is conversation
				msg += "; " + e.watch()
			}
			return c, msg
		}
	}
	code, note := 200, ""
	if h.Comment != nil && h.PullRequest != nil {
		if mc, msg, ok := mentionHook(e.Event, h, e.Cfg, e.Owner, e.Name, h.PullRequest.Number); ok { // a question in a review thread
			code, note = mc, msg+"; "
		}
	}
	if e.Polled {
		if note == "" {
			return 200, "no command"
		}
		return code, strings.TrimSuffix(note, "; ")
	}
	return code, note + e.watch()
}

// hookThreadResolved: a thread was resolved: the watcher records what it means.
func hookThreadResolved(e *hookEvent) (int, string) { return 200, e.watch() }

// watch hands the event to the watcher, when watching is on for the repository.
func (e *hookEvent) watch() string {
	if !e.Cfg.Watch {
		return "watching is off for " + e.Cfg.Repo
	}
	return watchHook(e.Event, e.H)
}

// ---- the routes of edits, deletions, reviews and threads (the handlers are in hook_*.go) ----

// hookCommentChanged: a comment in a pull request's conversation or a review thread was edited or deleted. A change
// prism made itself does nothing; a person's change to one of prism's comments goes to hook_prism_own.go; a change
// to a person's comment to hook_mentions_edit.go (a question to prism, a review command, a lesson answer) and, in a
// review thread, to hook_threads_edit.go (a reply in prism's thread). Review threads go to the watcher as before.
func hookCommentChanged(e *hookEvent) (int, string) {
	h := e.H
	if h.Comment == nil || e.Num == 0 || (e.Event == "issue_comment" && (h.Issue == nil || h.Issue.PullRequest == nil)) {
		return 200, "not a pull request comment"
	}
	var out hookResults
	switch {
	case isOwnEdit(e):
		out.add(200, "ignored: prism's own change (or prism's login can't be read right now)")
	case isOwnComment(e):
		if e.Action == "deleted" {
			out.add(hookPrismCommentDeleted(e))
		} else {
			out.add(hookPrismCommentEdited(e))
		}
	case e.Action == "deleted":
		out.add(hookMentionDeleted(e))
		if e.Event == "pull_request_review_comment" {
			out.add(hookThreadReplyDeleted(e))
		}
	default:
		out.add(hookMentionEdited(e))
		if e.Event == "pull_request_review_comment" {
			out.add(hookThreadReplyEdited(e))
		}
	}
	if e.Event == "pull_request_review_comment" {
		out.add(200, e.watch())
	}
	return out.result()
}

// hookReviewSubmitted: a review was submitted. prism's own reviews do nothing; a person's review body may ask prism
// something (hook_mentions_edit.go).
func hookReviewSubmitted(e *hookEvent) (int, string) {
	if e.H.Review == nil {
		return 200, "no review in the payload"
	}
	if isOwnEdit(e) || isOwnComment(e) {
		return 200, "ignored: prism's own review"
	}
	return hookReviewBody(e)
}

// hookReviewEdited: a review's body was edited: prism's by a person (hook_prism_own.go), or a person's own
// (hook_mentions_edit.go).
func hookReviewEdited(e *hookEvent) (int, string) {
	switch {
	case e.H.Review == nil:
		return 200, "no review in the payload"
	case isOwnEdit(e):
		return 200, "ignored: prism's own change (or prism's login can't be read right now)"
	case isOwnComment(e):
		return hookPrismReviewEdited(e)
	}
	return hookReviewBodyEdited(e)
}

// hookReviewDismissed: a review was dismissed. Only prism's own matters (hook_prism_own.go).
func hookReviewDismissed(e *hookEvent) (int, string) {
	switch {
	case e.H.Review == nil:
		return 200, "no review in the payload"
	case isOwnEdit(e):
		return 200, "ignored: prism dismissed it itself"
	case !isOwnComment(e):
		return 200, "ignored: a person's review was dismissed, not prism's"
	}
	return hookPrismReviewDismissed(e)
}

// hookThreadUnresolvedRoute: a thread was unresolved: hook_threads_edit.go, then the watcher as before.
func hookThreadUnresolvedRoute(e *hookEvent) (int, string) {
	var out hookResults
	if !isOwnEdit(e) {
		out.add(hookThreadUnresolved(e))
	}
	out.add(200, e.watch())
	return out.result()
}

// hookResults joins what several handlers of one event said. The gravest status wins: any 5xx (the event inbox
// retries the delivery, so a failed half is never lost behind a half that was queued), then a 4xx, then 202, then
// 200; between two of the same rank the first stays.
type hookResults struct {
	code int
	msgs []string
}

func (r *hookResults) add(code int, msg string) {
	if hookRank(code) > hookRank(r.code) {
		r.code = code
	}
	if msg != "" {
		r.msgs = append(r.msgs, msg)
	}
}

// hookRank orders statuses for hookResults: 5xx over 4xx over any other non-200 (202) over 200 over none.
func hookRank(code int) int {
	switch {
	case code >= 500:
		return 4
	case code >= 400:
		return 3
	case code != 0 && code != 200:
		return 2
	case code == 200:
		return 1
	}
	return 0
}

func (r *hookResults) result() (int, string) {
	if r.code == 0 {
		r.code = 200
	}
	return r.code, strings.Join(r.msgs, "; ")
}

// ---- shared helpers ----

// isOwnEdit: prism itself made this change (edited, deleted or dismissed its own comment or review, resolved its own
// thread): it never triggers prism, or prism would answer its own edits forever. When prism's login can't be read it
// can't tell, and fails safe: the change is taken as its own.
func isOwnEdit(e *hookEvent) bool {
	me := e.prism()
	if me == "" {
		return true
	}
	return e.H.Sender.Login != "" && sameLogin(e.H.Sender.Login, me)
}

// isOwnComment: the comment (or review) the payload is about is prism's (own.go: its id, author and marker).
func isOwnComment(e *hookEvent) bool {
	me := e.prism()
	switch {
	case e.H.Comment != nil && e.Event != "pull_request_review":
		c := e.H.Comment
		return isPrismComment(e.commentKind(), c.ID, c.User.Login, c.Body, me)
	case e.H.Review != nil:
		rv := e.H.Review
		return isPrismComment(kindReview, rv.ID, rv.User.Login, rv.Body, me)
	}
	return false
}

// hookObject is what the event is about, as hook_handled keys it: the comment's or review's id, the thread's node id,
// or the pull request's number.
func hookObject(e *hookEvent) string {
	h := e.H
	switch {
	case e.Event == "pull_request_review" && h.Review != nil:
		return strconv.FormatInt(h.Review.ID, 10)
	case h.Comment != nil:
		return strconv.FormatInt(h.Comment.ID, 10)
	case h.Thread != nil && h.Thread.NodeID != "":
		return h.Thread.NodeID
	}
	return repoKey(e.Owner, e.Name) + "#" + strconv.Itoa(e.Num)
}

// hookVersion is which change of the object this event is: "deleted"; for an edit the comment's updated_at, or, when
// the payload has none (a review, a pull request), a hash of what changed and what it says now; else the action.
// Two deliveries of one change have the same version; two edits never do.
func hookVersion(e *hookEvent) string {
	h := e.H
	switch e.Action {
	case "deleted":
		return "deleted"
	case "edited":
		if h.Comment != nil && h.Comment.UpdatedAt != "" && e.Event != "pull_request_review" {
			return h.Comment.UpdatedAt
		}
		b, _ := json.Marshal([]any{h.Changes, hookBody(e)})
		sum := sha256.Sum256(b)
		return "edit:" + hex.EncodeToString(sum[:8])
	}
	return e.Action
}

// hookBody is the text the event carries now: the comment's, the review's or the pull request's (title and body).
func hookBody(e *hookEvent) string {
	h := e.H
	switch {
	case e.Event == "pull_request_review" && h.Review != nil:
		return h.Review.Body
	case h.Comment != nil:
		return h.Comment.Body
	case h.PullRequest != nil:
		return h.PullRequest.Title + "\n\n" + h.PullRequest.Body
	}
	return ""
}

// handleOnce records that prism acts on version of the object of kind (hook_handled) and reports whether it is the
// first to: a redelivery, the second webhook (repository and organization) or the poll finding the same change gets
// false. kind is a comment kind (own.go), "thread", "pr" or another short word. Without a database, memory decides.
func handleOnce(kind, repo, object, version string) bool {
	if pool() == nil {
		return firstTime("hook:" + kind + ":" + object + ":" + version)
	}
	var k string
	err := dbScan(`INSERT INTO hook_handled (kind, object, version, repo) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING RETURNING kind`, []any{kind, object, version, strings.ToLower(repo)}, &k)
	if noRows(err) {
		return false
	}
	if err != nil { // acted on all the same: missing an edit is worse than a rare second answer
		log.Printf("remembering %s %s %s: %v", kind, object, version, err)
	}
	return true
}

// handledOnce: handleOnce already recorded this version (it isn't recorded by asking).
func handledOnce(kind, object, version string) bool {
	if pool() == nil {
		_, ok := seen.get("hook:" + kind + ":" + object + ":" + version)
		return ok
	}
	var ok bool
	dbScan(`SELECT EXISTS (SELECT 1 FROM hook_handled WHERE kind = $1 AND object = $2 AND version = $3)`, []any{kind, object, version}, &ok)
	return ok
}

// once is handleOnce for the event's own object and version.
func (e *hookEvent) once() bool {
	return handleOnce(e.onceKind(), repoKey(e.Owner, e.Name), hookObject(e), hookVersion(e))
}

func (e *hookEvent) onceKind() string {
	kind := e.commentKind()
	switch {
	case e.Event == "pull_request_review_thread":
		kind = "thread"
	case e.Event == "pull_request" || e.Event == "repository":
		kind = e.Event
	}
	return kind
}

// unonce takes back what once recorded: its handler ended in a 5xx (not decided yet), so the event is handled again
// when it comes back (the inbox, the poll, a stored edit).
func (e *hookEvent) unonce() { forgetHandled(e.onceKind(), hookObject(e), hookVersion(e)) }

// forgetHandled takes back a handleOnce record.
func forgetHandled(kind, object, version string) {
	if pool() == nil {
		seen.forget("hook:" + kind + ":" + object + ":" + version)
		return
	}
	if err := dbExec(`DELETE FROM hook_handled WHERE kind = $1 AND object = $2 AND version = $3`, kind, object, version); err != nil {
		log.Printf("forgetting %s %s %s: %v", kind, object, version, err)
	}
}

// hookWork is an event kept to handle again: an edit whose handling, after it settled (debounce), answered 5xx. The
// inbox's retry never sees those (the delivery was answered 202 long before), so it is work of its own.
type hookWork struct {
	Event  string `json:"event"`
	Hook   ghHook `json:"hook"`
	Polled bool   `json:"polled,omitempty"`
}

// keepForRetry stores e as work, retried by recovery.go's policy (retryHook) until its handling decides.
func keepForRetry(e *hookEvent, why string) {
	target := e.Event + ":" + e.onceKind() + ":" + hookObject(e) + ":" + hookVersion(e)
	title := "Handle an edit on " + e.Owner + "/" + e.Name
	if e.Num > 0 {
		title += fmt.Sprintf("#%d", e.Num)
	}
	workSet("hook", target, title, "running", hookWork{Event: e.Event, Hook: e.H, Polled: e.Polled})
	workFailed("hook", target, title, &APIError{Status: 503, Msg: why})
}

// retryHook handles a kept event again, at once (recovery.go's workers).
func retryHook(w Work) error {
	var hw hookWork
	if err := json.Unmarshal(w.body, &hw); err != nil || hw.Event == "" {
		return nil // nothing kept to handle
	}
	if code, msg := routeEventAs(hw.Event, hw.Hook, hw.Polled, true); code >= 500 {
		return &APIError{Status: code, Msg: msg} // GitHub couldn't say (a 503 of ours): retried with backoff, as keepForRetry's
	}
	return nil
}

// editDebounce is how long a comment must stay unedited before prism acts on its edits: quick edits in a row are one.
// Tests set it to 0 (act at once).
var editDebounce = 20 * time.Second

var debounced = struct {
	sync.Mutex
	m map[string]*time.Timer
}{m: map[string]*time.Timer{}}

// debounce runs fn once key has been quiet for wait: another call for key before then replaces fn and starts the wait
// again. wait <= 0 runs fn now, in the caller's goroutine. Kept in memory: a restart loses a waiting fn, which is
// harmless as long as fn records what it handled (handleOnce) only when it runs.
func debounce(key string, wait time.Duration, fn func()) {
	if wait <= 0 {
		fn()
		return
	}
	debounced.Lock()
	defer debounced.Unlock()
	if t := debounced.m[key]; t != nil {
		t.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(wait, func() {
		debounced.Lock()
		if debounced.m[key] != t { // replaced by a later call
			debounced.Unlock()
			return
		}
		delete(debounced.m, key)
		debounced.Unlock()
		noPanic("debounced "+key, func() error { fn(); return nil })
	})
	debounced.m[key] = t
}

// errCommentGone: the comment prism meant to edit is no longer on GitHub (someone deleted it).
var errCommentGone = errors.New("the comment is gone")

// patchComment changes a comment's text on GitHub (askgh.go's askEdit). A variable so tests can stand in for it;
// tests that stand in for GitHub itself point ghAPIBase at their own server instead.
var patchComment = askEdit

// editTarget names an edit in the work table: "owner/name <kind> <id>".
func editTarget(owner, name, kind string, id int64) string {
	return repoKey(owner, name) + " " + kind + " " + strconv.FormatInt(id, 10)
}

// editWork is what retrying an edit needs.
type editWork struct {
	Owner string `json:"owner"`
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	ID    int64  `json:"id"`
	Body  string `json:"body"`
}

// editOwnComment replaces the text of one of prism's own comments (kind: kindIssueComment or kindReviewComment) with
// body. Sending the same body again changes nothing, so a retry or a second delivery is harmless. A failure is work
// for recovery.go: retried by its policy with the newest body (a later edit of the same comment replaces a waiting
// one). A comment that is gone (404) is not an error to retry: errCommentGone says so. The caller checks the comment
// is prism's (isOwnComment, or an id prism recorded when it posted).
func editOwnComment(owner, name, kind string, id int64, body string) error {
	if _, ok := personEdited(kind, id); ok { // a person edited it on the pull request: their text stays (hook_prism_own.go)
		return errPersonEdited
	}
	target := editTarget(owner, name, kind, id)
	err := patchComment(owner, name, kind, id, body)
	var ae *APIError
	switch {
	case err == nil:
		workDone("edit", target)
		return nil
	case errors.As(err, &ae) && ae.Status == 404:
		workDone("edit", target)
		return errCommentGone
	}
	title := "Edit prism's comment on " + owner + "/" + name
	workSet("edit", target, title, "running", editWork{Owner: owner, Name: name, Kind: kind, ID: id, Body: body})
	workFailed("edit", target, title, err)
	return err
}

// retryEdit sends a failed edit again (recovery.go's workers).
func retryEdit(w Work) error {
	var ew editWork
	if err := json.Unmarshal(w.body, &ew); err != nil || ew.ID == 0 {
		return nil // nothing kept to send
	}
	if _, ok := personEdited(ew.Kind, ew.ID); ok { // a person edited it since: their text stays, as in editOwnComment
		return nil
	}
	err := patchComment(ew.Owner, ew.Name, ew.Kind, ew.ID, ew.Body)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == 404 {
		return nil // deleted meanwhile: nothing left to edit
	}
	return err
}
