package main

// The sticky summary: one comment per PR, posted when an automatic review starts and edited in place when it ends
// (Sonar-style). It carries risk, counts, the top findings and a link to the review in prism. The inline comments are
// posted separately when the review finishes (autopost.go). A review the GitHub Action started always posts it. Its
// final version shows the explainer's two diagrams (what changed, how the code runs after the change), and says when
// the review had nothing new to post.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const stickyMarker = "<!-- prism:sticky -->"

func wantsSticky(r *Review) bool {
	r.mu.Lock()
	trig, owner, repo := r.Trigger, r.PR.Owner, r.PR.Repo
	r.mu.Unlock()
	if trig == nil {
		return false
	}
	if trig.Source == "action" { // the Action's review always reports on the PR, whatever the repository's setting
		return true
	}
	c, ok := repoConfig(owner, repo)
	return ok && c.Sticky
}

func stickyStart(r *Review) {
	if wantsSticky(r) {
		postSticky(r)
	}
}

// stickyDue records that r's summary comment is still to be written ("queued": it only waits), for a stop before
// stickyDone writes it.
func stickyDue(r *Review) {
	if wantsSticky(r) && !stickySuperseded(r) {
		workSet("sticky", r.ID, stickyTitle(r), "queued", nil)
	}
}

func stickyTitle(r *Review) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return "Update the summary comment on " + reviewTitle(r)
}

// stickyDone writes the summary comment's last state as "sticky" work (recovery.go): marked running before the
// edit, so a stop in the middle is due again at start, and a failed edit is retried by the policy, rather than the
// comment saying "Reviewing" for good.
func stickyDone(r *Review) {
	if !wantsSticky(r) {
		return
	}
	if stickySuperseded(r) { // maybe since stickyDue: another review's to write now
		workDone("sticky", r.ID)
		return
	}
	title := stickyTitle(r)
	workSet("sticky", r.ID, title, "running", nil)
	workEnded("sticky", r.ID, title, postSticky(r))
}

// retrySticky writes a review's summary comment again from its state now (recovery.go's workers).
func retrySticky(w Work) error {
	r, err := getReviewErr(w.Target)
	if err != nil { // couldn't read it: retried, never taken for "gone"
		return err
	}
	if r == nil || !wantsSticky(r) || stickySuperseded(r) {
		return nil
	}
	return postSticky(r)
}

// stickySuperseded: a newer triggered review of the PR is running and will write the summary comment. Only the
// Action's review can be replaced by one that won't (an automatic or comment review on a repository with the summary
// comment off): then this one still writes its last state, so its comment doesn't say "Reviewing" for good.
func stickySuperseded(r *Review) bool {
	if !superseded(r) {
		return false
	}
	if !actionReview(r) {
		return true
	}
	r.mu.Lock()
	owner, repo, num, seq := r.PR.Owner, r.PR.Repo, r.PR.Number, r.seq
	r.mu.Unlock()
	for _, o := range runningReviewsOf(owner, repo, num) {
		o.mu.Lock()
		newer := o != r && o.seq > seq && o.Trigger != nil
		o.mu.Unlock()
		if newer && wantsSticky(o) {
			return true
		}
	}
	return false
}

// superseded: a newer review of the same PR is running (a push replaced this one), so the comment is its to write.
func superseded(r *Review) bool {
	r.mu.Lock()
	owner, repo, num, seq := r.PR.Owner, r.PR.Repo, r.PR.Number, r.seq
	r.mu.Unlock()
	for _, o := range runningReviewsOf(owner, repo, num) {
		o.mu.Lock()
		// only a newer triggered review takes over the summary comment and the Slack threads; one a person
		// started in the app posts neither, so it must not silence this one
		newer := o != r && o.seq > seq && o.Trigger != nil
		o.mu.Unlock()
		if newer {
			return true
		}
	}
	return false
}

var stickyLocks [64]sync.Mutex // per pull request, as postLocks (prLock)

// stickyNewer: a triggered review of the same PR created after r, running or finished, that writes the summary
// comment itself. The comment then speaks for that newer review: r's state (an older head, its findings) must never
// replace it, whichever path writes (stickyDone after a retried post, retrySticky, a description re-check).
func stickyNewer(r *Review) bool {
	r.mu.Lock()
	owner, name, num, seq, at := r.PR.Owner, r.PR.Repo, r.PR.Number, r.seq, r.CreatedAt
	r.mu.Unlock()
	for _, o := range reviewsOfPR(owner, name, num) {
		if o == r {
			continue
		}
		o.mu.Lock()
		newer := !o.deleted && !o.Replay && o.Trigger != nil && (o.Status == "done" || o.Status == "running") &&
			createdAfter(o.CreatedAt, o.seq, at, seq)
		o.mu.Unlock()
		if newer && wantsSticky(o) {
			return true
		}
	}
	return false
}

// postSticky renders under a per-PR lock, from the review's state at that moment: the start and done hooks race,
// and the later write must always carry the newer state. A summary comment a person deleted isn't posted again for
// the same head; one they edited is replaced, with a note saying so (stickyHeld, hook_prism_own.go). An older review
// than a newer triggered one that writes the comment writes nothing (stickyNewer).
func postSticky(r *Review) error {
	r.mu.Lock()
	owner, repo, num := r.PR.Owner, r.PR.Repo, r.PR.Number
	r.mu.Unlock()
	m := prLock(stickyLocks[:], owner, repo, num)
	m.Lock()
	defer m.Unlock()
	if stickyNewer(r) { // under the lock: a newer review's write can't slip in between the check and this one
		return nil
	}
	skip, note := stickyHeld(r)
	if skip {
		return nil
	}
	body := renderSticky(r, time.Now())
	if note != "" {
		body = strings.Replace(body, "\n<sub>Updated ", "\n"+note+"\n\n<sub>Updated ", 1)
	}
	url, err := upsertSticky(owner, repo, num, body)
	if err != nil {
		r.emit(Event{Phase: "notify", Message: "Summary comment not updated: " + err.Error()})
		return err
	}
	r.mu.Lock()
	if url != "" {
		r.Sticky = url
	} else if r.Sticky == "" {
		r.Sticky = r.PR.URL // posted, but GitHub's answer was lost: the PR shows it
	}
	r.mu.Unlock()
	r.save()
	return nil
}

// upsertSticky edits prism's summary comment on the PR, or creates it. A variable so tests never reach GitHub.
var upsertSticky = func(owner, repo string, num int, body string) (string, error) {
	gh := newGH()
	me, err := gh.login()
	if err != nil {
		return "", err
	}
	type comment struct {
		ID      int64  `json:"id"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		User    struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	var out comment
	edited := editedSummaryIDs(owner, repo, num) // a person's edit may have taken the marker out: still prism's summary
	for page := 1; ; page++ {                    // every page: past the tenth, a busy PR would get a second summary comment
		var cs []comment
		if err := gh.do("GET", fmt.Sprintf("repos/%s/%s/issues/%d/comments?per_page=100&page=%d", owner, repo, num, page), nil, &cs); err != nil {
			return "", err
		}
		for _, c := range cs { // only our own: anyone can paste the marker into a comment
			if (strings.Contains(c.Body, stickyMarker) || edited[c.ID]) && isPrismComment(kindIssueComment, c.ID, c.User.Login, c.Body, me) {
				err := gh.write("PATCH", fmt.Sprintf("repos/%s/%s/issues/comments/%d", owner, repo, c.ID), map[string]string{"body": body}, &out)
				if err == nil && out.HTMLURL == "" {
					out.HTMLURL = c.HTMLURL // edited; the answer was lost
				}
				if err == nil {
					notePosted(kindIssueComment, c.ID)
				}
				return out.HTMLURL, err
			}
		}
		if len(cs) < 100 {
			break
		}
	}
	// own.go; the link is "" when posted but the answer was lost: the caller keeps what it knew
	posted, err := postConversationComment(owner, repo, num, body)
	return posted.HTMLURL, err
}

// reviewLink is the review's address in prism for people who aren't on this machine, if an admin set a public URL.
func reviewLink(id string) string {
	base := strings.TrimRight(getSettings().BaseURL, "/")
	if base == "" {
		return ""
	}
	return base + "/#/reviews/" + id
}

var (
	mention  = regexp.MustCompile(`@([A-Za-z0-9])`)
	htmlTags = regexp.MustCompile(`<[^>]*>`)
)

// mdCell makes model or author text safe for one table cell of a public comment: no HTML, no @-mentions that would
// ping people, no @<app> that would call prism, no marker syntax, no line breaks or pipes that would break the table.
func mdCell(s string, n int) string {
	s = defuseMarkers(htmlTags.ReplaceAllString(stripComments(s), ""))
	s = strings.Join(strings.Fields(s), " ")
	s = defuseTrigger(mention.ReplaceAllString(s, "@\u2060$1"))
	s = strings.ReplaceAll(s, "|", `\|`)
	if r := []rune(s); len(r) > n {
		s = string(r[:n-1]) + "…"
	}
	return s
}

var sevWord = map[string]string{"high": "🔴 High", "medium": "🟠 Medium", "low": "🟡 Low"}
var riskWord = map[string]string{"high": "🔴 High", "medium": "🟠 Medium", "low": "🟢 Low"}

// publicError says why a review didn't finish without leaking local paths or command lines to GitHub.
func publicError(msg string, stopped bool) string {
	switch {
	case stopped:
		return "Stopped before it finished."
	case strings.HasPrefix(msg, notStartedPrefix):
		return "Not started: prism's model usage limit or monthly budget is reached right now. An admin can start it from prism."
	case strings.Contains(msg, "usage limit"):
		return "The model's usage limit was reached. An admin can continue it from prism."
	case strings.HasPrefix(msg, "nothing to review"):
		return "Nothing to review: every changed file is generated or ignored."
	case strings.Contains(msg, "PR too large to review"): // the size limits: a deeper review wouldn't get past them
		return "Too large for prism's size limit; an admin can raise PRISM_MAX_PR_LINES or PRISM_MAX_DIFF_MB."
	case strings.Contains(msg, "PR too large"):
		return "Too large for an automatic review. Start a deep review from prism."
	}
	return "The review failed. The details are in prism."
}

// stickyRoom is how much of the summary comment the findings tables may fill: GitHub refuses a comment over 65,536
// characters, and the diagrams and links come after them.
const stickyRoom = 40000

// stickyMax bounds the whole summary comment (bytes, so never over GitHub's 65,536 characters); stickyTail is kept
// for what follows the diagrams and the Other repositories section: the posting line, the link, the date, the footer
// and a note from postSticky.
const (
	stickyMax  = 62000
	stickyTail = 2500
)

var sfpTag = regexp.MustCompile(`<!-- prism:sfp=[0-9a-f]{12}(?::[vu])? -->`)

// fitStickySection is the Other repositories section (otherReposSection's lines: the first two open its <details>,
// the last closes it) within room bytes. Lines that don't fit are left out with a sentence saying every one is in
// prism; their summary markers stay (hidden), so a later review still knows those findings were listed.
func fitStickySection(L []string, room int) string {
	if text := strings.TrimSpace(strings.Join(L, "\n")); len(text) <= room || len(L) < 3 {
		return text
	}
	const note = "\n…the rest is too long for this comment: every one is in prism."
	marks := make([]int, len(L)+1) // marks[i]: the size of the markers in L[i:len(L)-1]
	for i := len(L) - 2; i >= 0; i-- {
		marks[i] = marks[i+1]
		for _, m := range sfpTag.FindAllString(L[i], -1) {
			marks[i] += len(m)
		}
	}
	var b strings.Builder
	var kept []string
	cut := false
	for i, l := range L[:len(L)-1] {
		if !cut && i >= 2 && b.Len()+len(l)+1+marks[i]+len(note)+len(L[len(L)-1])+4 > room {
			cut = true
		}
		if cut {
			kept = append(kept, sfpTag.FindAllString(l, -1)...)
			continue
		}
		b.WriteString(l + "\n")
	}
	b.WriteString(note)
	if len(kept) > 0 {
		b.WriteString(" " + strings.Join(kept, ""))
	}
	b.WriteString("\n\n" + L[len(L)-1])
	return strings.TrimSpace(b.String())
}

func renderSticky(r *Review, now time.Time) string {
	r.mu.Lock()
	owner, name := r.PR.Owner, r.PR.Repo
	r.mu.Unlock()
	c, _ := repoConfig(owner, name)
	held := postingHeld(c) // a person posts the comments (Models and posting, or the repository's hold)
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	b.WriteString(stickyMarker + "\n### 🔺 prism review\n\n")
	link := reviewLink(r.ID)
	head := shortSHA(r.PR.HeadSHA)
	action := r.Trigger != nil && r.Trigger.Source == "action"
	switch r.Status {
	case "running":
		fmt.Fprintf(&b, "⏳ Reviewing this pull request%s. This comment updates when it finishes, with diagrams of what changed and how the code runs after this change.\n",
			map[bool]string{true: "", false: " at `" + head + "`"}[head == ""])
	case "error":
		if p := publicRecovery(r.Recovery); p != "" { // paused or retried: prism continues it, and edits this comment
			fmt.Fprintf(&b, "⏸️ %s\n", p)
			break
		}
		fmt.Fprintf(&b, "⚠️ %s\n", publicError(r.Error, r.Stopped))
	default:
		v, u, rf := r.Stats.Verified, r.Stats.Uncertain, r.Stats.Refuted
		fmt.Fprintf(&b, "**Risk: %s**%s · %d verified · %d %s a human · %d refuted by the verifier", orDash(riskWord[r.Risk]), map[bool]string{true: " at review time"}[r.RiskBeforeEdit], v, u, map[bool]string{true: "needs", false: "need"}[u == 1], rf)
		if head != "" {
			fmt.Fprintf(&b, " · at `%s`", head)
		}
		b.WriteString("\n\n")
		if s := strings.TrimSpace(r.Summary); s != "" {
			b.WriteString(mdCell(s, 600) + "\n\n")
		}
		// every verified finding, and every unsure one above low: the first few in view, the rest folded under "N more"
		var top, unsure []*Finding
		for _, f := range r.Findings {
			switch {
			case f.Status == "verified":
				top = append(top, f)
			case f.Status == "uncertain" && f.Severity != "low":
				unsure = append(unsure, f)
			}
		}
		rows := func(title string, fs []*Finding, open int) {
			if len(fs) == 0 {
				return
			}
			const head = "| Severity | Finding | Where |\n|---|---|---|\n"
			fmt.Fprintf(&b, "**%s**\n\n%s", title, head)
			for i, f := range fs {
				if i == open {
					fmt.Fprintf(&b, "\n<details><summary>%d more</summary>\n\n%s", len(fs)-open, head)
				}
				if b.Len() > stickyRoom { // GitHub's comment size, not a count: what doesn't fit is in prism
					fmt.Fprintf(&b, "\n…and %d more, too many for one comment: every one is in prism.\n", len(fs)-i)
					break
				}
				where := fmt.Sprintf("`%s:%s`", mdCell(f.Path, 120), lineRange(f))
				if f.Repo != "" {
					var names []string
					for _, c := range crossRepos(f) {
						if !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, c.Repo) }) {
							names = append(names, c.Repo)
						}
					}
					where = fmt.Sprintf("`%s` (%s)", mdCell(strings.Join(names, ", "), 200), plural(len(names), "other repository", "other repositories"))
				}
				fmt.Fprintf(&b, "| %s | %s | %s |\n", orDash(sevWord[f.Severity]), mdCell(f.Title, 120), where)
			}
			if len(fs) > open {
				b.WriteString("\n</details>\n")
			}
			b.WriteString("\n")
		}
		rows("Verified", top, 5)
		rows("Needs a human", unsure, 3)
		if len(top)+len(unsure) == 0 {
			b.WriteString("No verified issues.\n\n")
		}
		// one "Other repositories" section: the impact (xrepo.go) and the same change suggested there (samechange.go)
		var same []string
		if sc := sameChangeSticky(r); sc != "" {
			same = []string{strings.TrimSpace(sc)}
		}
		// the rest must fit GitHub's limit too (stickyMax): the diagrams, then this section in what is left
		diagrams := safeText(stickySequence(r.Explainer, r.ExplainErr))
		if b.Len()+len(diagrams)+stickyTail > stickyMax {
			diagrams = "\nThe diagrams are too large for this comment: they are in prism.\n"
		}
		if x := otherReposSection(r, same); len(x) > 0 {
			b.WriteString(fitStickySection(x, stickyMax-stickyTail-len(diagrams)-b.Len()) + "\n\n")
		}
		switch {
		case r.Submitted != nil && r.Submitted.None != "":
			fmt.Fprintf(&b, "Nothing new to post: %s.\n", mdCell(r.Submitted.None, 200))
		case held:
			b.WriteString("Inline comments are posted after a person checks them in prism.\n")
		default:
			b.WriteString("Inline comments are on the changed lines.\n")
		}
		// every review's diagrams, whoever started it; model-written labels, so no marker syntax or mentions get through
		b.WriteString(diagrams)
	}
	if link != "" {
		fmt.Fprintf(&b, "\n[Open the full review in prism](%s)\n", link)
	} else if action { // no public URL to link: say where to find it
		fmt.Fprintf(&b, "\nThe full review is in prism, under Reviews (`%s`). An admin can set prism's public URL in Settings to link it here.\n", mdCell(r.ID, 120))
	}
	by := ""
	if r.Trigger != nil {
		by = " · " + map[string]string{"github": "automatic", "action": "GitHub Action", "slack": "requested in Slack", "comment": "requested in a comment"}[r.Trigger.Source]
	}
	fmt.Fprintf(&b, "\n<sub>Updated %s%s</sub>", now.UTC().Format("2006-01-02 15:04 UTC"), by)
	return withSummaryFooter(b.String()) + "\n" // the footer, in the public build (license.go)
}

// stickySequence is the sticky comment's diagram section, shown open (GitHub draws the mermaid blocks): what
// changed (the first lens's flowchart) when there is one, then the explainer's sequence diagram, or one sentence
// saying why there is none. cleanSequence and flowMermaid keep only syntax that draws and labels that can't close the
// code fence.
func stickySequence(ex *Explainer, explainErr string) string {
	s, flow := "", ""
	if ex != nil {
		s = cleanSequence(ex.Sequence)
		if len(ex.Lenses) > 0 {
			if f := flowMermaid(ex.Lenses[0]); f != "" {
				flow = "\n#### What changed\n\nGreen added, yellow changed, red removed.\n\n```mermaid\n" + f + "\n```\n"
			}
		}
	}
	head := flow + "\n#### How it runs after this change\n\n"
	switch {
	case s != "":
		return head + "```mermaid\n" + s + "\n```\n"
	case ex == nil && explainErr != "":
		return head + "No sequence diagram: " + explainerFailure(explainErr) + ".\n"
	default:
		return head + "No sequence diagram: the explainer did not produce one that GitHub can draw.\n"
	}
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
