package main

// prism's own comments. prism must know which comments on GitHub it wrote: it never answers, acts on or learns from
// them, and it reads its fingerprints only from them. prism posts as its GitHub App's bot (<slug>[bot]), an account
// of its own, so its author says it; the marker is a second check for when prism's login can't be read. A comment is
// prism's when:
//
//   - prism posted it in this process (its id is in postedIDs: recorded from GitHub's answer to every post), or
//   - it is by prism's account and carries one of prism's identity markers, alone on a line, in the exact form prism
//     writes it (ownMarker), or
//   - it is by prism's account and that account is a bot of its own, not a person's (botAccount).
//
// A comment without a marker by the same login is a person's. Every comment prism posts carries a marker: findings
// (prism:fp=), the summary comment (prism:sticky), review bodies (prism:summary), answers to mentions (prism:mention,
// budget and failure notices and change replies included), thread replies (prism:reply) and the questions about a
// PR's lessons (prism:ask, asks.go; in its reply before the merge, asks_early.go). Text prism posts for a
// model or a person has the marker syntax broken (safeText, defuseMarkers: markerRe covers every marker), so no one
// can make prism post a marker. The limit: the person whose login prism shares can write a marker line in their own
// comment by hand, and prism then reads it as its own after a restart (in this process postedIDs decides). That only
// hides their own comment from prism; no one else can do it, as the login must match too.

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// The kinds of comment ids GitHub keeps apart (each has its own numbering).
const (
	kindIssueComment  = "issue_comment"  // the PR's conversation (the sticky summary, answers there)
	kindReviewComment = "review_comment" // a comment in a review thread (findings, replies)
	kindReview        = "review"         // a review's body
)

// ownMarker is one of prism's identity markers, alone on its line, as prism writes it. Anchored to the line start, a
// quoted marker ("> <!-- prism:...") never counts; read on the raw body, a marker after a code block the model left
// open still does. sfp markers are data inside prism's comments, not identity: the "u" one sits mid-line.
var ownMarker = regexp.MustCompile(`(?m)^<!-- prism:(?:fp=[0-9a-f]{12}(?: [^>\n]*)?|sticky|summary|diagrams|mention id=[0-9]+|reply fp=[0-9a-f]{12}|ask key=[0-9a-f]{12}) -->[ \t]*\r?$`)

// summaryMarker marks a review body prism posted.
const summaryMarker = "<!-- prism:summary -->"

func hasOwnMarker(body string) bool { return ownMarker.MatchString(body) }

// withMarker ends prism's text with its marker on a line of its own: a code block the text leaves open is closed
// first, or the marker would be code.
func withMarker(body, marker string) string {
	body = strings.TrimRight(body, "\n")
	if f := openFence(body); f != "" {
		body += "\n" + f
	}
	if body == "" {
		return marker
	}
	return body + "\n\n" + marker
}

// isPrismComment: prism wrote this comment (kind and id as GitHub numbers it; id 0 when unknown). me is prism's
// login; when it is unknown, a marker decides (failing safe: prism never acts on what may be its own).
func isPrismComment(kind string, id int64, login, body, me string) bool {
	if id != 0 && postedByPrism(kind, id) {
		return true
	}
	if me == "" {
		return hasOwnMarker(body)
	}
	if login == "" || !sameLogin(login, me) {
		return false
	}
	return hasOwnMarker(body) || botAccount(me)
}

// botAccount: me is prism's own account, its GitHub App's bot (<slug>[bot]), prism's by construction: its author alone
// says a comment is prism's.
func botAccount(me string) bool {
	if me == "" || !githubConnected() {
		return false
	}
	l, _, _ := appIdentity()
	return l != "" && sameLogin(me, l)
}

// sameLogin: login is the account me, as either of GitHub's APIs names it. A GitHub App's bot is "<slug>[bot]" in the
// REST API and webhooks but "<slug>" in GraphQL (review threads, the mention poll). The bare slug counts only when it
// can't be anyone else's: GitHub keeps app names apart from account names, except the app owner's own (a slug equal to
// its owner's login is never stripped).
func sameLogin(login, me string) bool {
	if login == "" || me == "" {
		return false
	}
	if strings.EqualFold(login, me) {
		return true
	}
	base, isBot := strings.CutSuffix(strings.ToLower(me), "[bot]")
	if !isBot || base == "" || !strings.EqualFold(login, base) {
		return false
	}
	a := getSettings().GitHubApp
	return strings.EqualFold(a.Slug, base) && !strings.EqualFold(a.Slug, a.Owner)
}

// postedIDs are the comments prism posted in this process, by kind and id, as GitHub answered: the last 20000.
var postedIDs = newRecent[string, struct{}](20000)

func postedKey(kind string, id int64) string { return kind + ":" + strconv.FormatInt(id, 10) }

// notePosted records a comment prism just posted.
func notePosted(kind string, id int64) {
	if id == 0 {
		return
	}
	postedIDs.put(postedKey(kind, id), struct{}{})
}

// ---- posting prism's comments: the one place that writes a comment or a reply to GitHub ----
//
// Every comment and thread reply prism posts, and every edit of one, goes through these three, and each new post is
// recorded as prism's (notePosted) the same way. The callers keep their own variables (askReply, askComment, askEdit,
// replyToThread, postIssueComment, editReviewComment, upsertSticky) as test seams. A review goes through postReview
// (server.go), and an edit that recovery.go must retry through editOwnComment (hookevents.go).

// ghPosted is GitHub's answer to a post: id is 0 (and the link "") when GitHub accepted it but its answer was lost.
type ghPosted struct {
	ID      int64  `json:"id"`
	HTMLURL string `json:"html_url"`
}

// postThreadReply posts a reply in a review thread (top is the thread's first comment).
func postThreadReply(owner, name string, num int, top int64, body string) (ghPosted, error) {
	var out ghPosted
	path := fmt.Sprintf("repos/%s/%s/pulls/%d/comments/%d/replies", owner, name, num, top)
	err := newGH().write("POST", path, map[string]any{"body": body}, &out)
	if err == nil {
		notePosted(kindReviewComment, out.ID)
	}
	return out, err
}

// postConversationComment posts a comment in the pull request's conversation.
func postConversationComment(owner, name string, num int, body string) (ghPosted, error) {
	var out ghPosted
	path := fmt.Sprintf("repos/%s/%s/issues/%d/comments", owner, name, num)
	err := newGH().write("POST", path, map[string]any{"body": body}, &out)
	if err == nil {
		notePosted(kindIssueComment, out.ID)
	}
	return out, err
}

// editCommentText replaces the text of one of prism's own comments (kind: kindIssueComment or kindReviewComment).
func editCommentText(owner, name, kind string, id int64, body string) error {
	path := fmt.Sprintf("repos/%s/%s/issues/comments/%d", owner, name, id)
	if kind == kindReviewComment {
		path = fmt.Sprintf("repos/%s/%s/pulls/comments/%d", owner, name, id)
	}
	return newGH().write("PATCH", path, map[string]any{"body": body}, nil)
}

func postedByPrism(kind string, id int64) bool {
	_, ok := postedIDs.get(postedKey(kind, id))
	return ok
}

// resolving holds the findings (by fingerprint) whose thread prism is resolving right now, until what it did is
// saved: the "resolved" webhook comes at once, and the watcher must not take prism's resolution for the team's.
var resolving sync.Map

// resolvedByPrism: the thread was resolved by prism: its App's bot login says it (botAccount); without it, only
// prism's own record does (or a resolution under way).
func resolvedByPrism(t ghThread, f *Finding, me string) bool {
	if !t.IsResolved || t.ResolvedBy == nil || me == "" || !sameLogin(t.ResolvedBy.Login, me) {
		return false
	}
	if botAccount(me) || f == nil || (f.Talk != nil && f.Talk.Resolved) { // no finding to ask: failing safe
		return true
	}
	_, busy := resolving.Load(f.Fingerprint)
	return busy
}

// findingMarker is the marker of one of prism's findings, as its comment ends: the watcher and later reviews find the
// comment by its fingerprint.
func findingMarker(f *Finding) string {
	return fmt.Sprintf("<!-- prism:fp=%s sev=%s cat=%s conf=%.2f -->", f.Fingerprint, f.Severity, f.Category, f.Confidence)
}

// withFindingMarker is a finding's comment text (edited in prism) ending with its marker. The finding's own marker
// line is taken out, every other bit of marker syntax in the text is broken, and the marker is added back at the end:
// whatever the text says, the comment carries exactly one marker, prism's. A @<app> in its prose is defused: prism's
// comment never calls prism.
func withFindingMarker(text string, f *Finding) string {
	if f.Fingerprint == "" {
		return text
	}
	re := regexp.MustCompile(`(?m)^<!-- prism:fp=` + regexp.QuoteMeta(f.Fingerprint) + `(?: [^>\n]*)? -->[ \t]*\r?$`)
	return withMarker(defuseTriggerText(defuseMarkers(re.ReplaceAllString(text, ""))), findingMarker(f))
}

// fpMarkerLine is a finding's marker, alone on its line, as prism writes it (the fp form of ownMarker).
var fpMarkerLine = regexp.MustCompile(`(?m)^<!-- prism:fp=([0-9a-f]{12})(?: [^>\n]*)? -->[ \t]*\r?$`)

// threadFP is the fingerprint of the finding a review thread is about, or "" when the thread isn't one of prism's.
// The first comment must be prism's (isPrismComment): anyone can start a thread whose body carries a copied marker,
// and prism reads fingerprints only from its own comments. The fingerprint is read from prism's marker line, the
// last one in the body (prism appends it), never from text above it.
func threadFP(first ghThreadComment, me string) string {
	if !isPrismComment(kindReviewComment, first.DatabaseID, first.Author.Login, first.Body, me) {
		return editedFP(first, me) // a person edited prism's comment and took its marker out (hook_prism_own.go)
	}
	ms := fpMarkerLine.FindAllStringSubmatch(first.Body, -1)
	if len(ms) == 0 {
		return editedFP(first, me)
	}
	return ms[len(ms)-1][1]
}

// prismThreads maps fingerprint -> the review thread prism started for that finding. GitHub lists threads oldest
// first; on a duplicate fingerprint the oldest wins, so a later thread can never take the place of prism's.
func prismThreads(threads []ghThread, me string) map[string]ghThread {
	out := map[string]ghThread{}
	for _, t := range threads {
		if len(t.Comments.Nodes) == 0 {
			continue
		}
		if fp := threadFP(t.Comments.Nodes[0], me); fp != "" {
			if _, seen := out[fp]; !seen {
				out[fp] = t
			}
		}
	}
	return out
}
