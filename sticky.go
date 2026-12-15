package main

// The sticky summary: one comment per PR, posted when an automatic review starts and edited in place when it ends
// (Sonar-style). It carries risk, counts, the top findings and a link to the review in prism. The inline comments are
// posted separately when the review finishes (autopost.go). A review the GitHub Action started always posts it, and
// its final version also shows the explainer's sequence diagram (how the code runs after the change).

import (
	"fmt"
	"regexp"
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

func stickyDone(r *Review) {
	if wantsSticky(r) && !stickySuperseded(r) {
		postSticky(r)
	}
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

var stickyLocks sync.Map // owner/repo#n -> *sync.Mutex

// postSticky renders under a per-PR lock, from the review's state at that moment: the start and done hooks race,
// and the later write must always carry the newer state.
func postSticky(r *Review) {
	r.mu.Lock()
	owner, repo, num := r.PR.Owner, r.PR.Repo, r.PR.Number
	r.mu.Unlock()
	m, _ := stickyLocks.LoadOrStore(fmt.Sprintf("%s/%s#%d", strings.ToLower(owner), strings.ToLower(repo), num), &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	defer m.(*sync.Mutex).Unlock()
	url, err := upsertSticky(owner, repo, num, renderSticky(r, time.Now()))
	if err != nil {
		r.emit(Event{Phase: "notify", Message: "Summary comment not updated: " + err.Error()})
		return
	}
	r.mu.Lock()
	if url != "" {
		r.Sticky = url
	} else if r.Sticky == "" {
		r.Sticky = r.PR.URL // posted, but GitHub's answer was lost: the PR shows it
	}
	r.mu.Unlock()
	r.save()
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
	for page := 1; page <= 10; page++ {
		var cs []comment
		if err := gh.do("GET", fmt.Sprintf("repos/%s/%s/issues/%d/comments?per_page=100&page=%d", owner, repo, num, page), nil, &cs); err != nil {
			return "", err
		}
		for _, c := range cs { // only our own: anyone can paste the marker into a comment
			if strings.Contains(c.Body, stickyMarker) && isPrismComment(kindIssueComment, c.ID, c.User.Login, c.Body, me) {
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
	err = gh.write("POST", fmt.Sprintf("repos/%s/%s/issues/%d/comments", owner, repo, num), map[string]string{"body": body}, &out)
	if err == nil {
		notePosted(kindIssueComment, out.ID)
	}
	return out.HTMLURL, err // "" when posted but the answer was lost: the caller keeps what it knew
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
		return "The model's usage limit was reached. It will run again on the next push."
	case strings.HasPrefix(msg, "nothing to review"):
		return "Nothing to review: every changed file is generated or ignored."
	case strings.Contains(msg, "PR too large to review"): // the size limits: a deeper review wouldn't get past them
		return "Too large for prism's size limit; an admin can raise PRISM_MAX_PR_LINES or PRISM_MAX_DIFF_MB."
	case strings.Contains(msg, "PR too large"):
		return "Too large for an automatic review. Start a deep review from prism."
	}
	return "The review failed. The details are in prism."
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
		fmt.Fprintf(&b, "⏳ Reviewing this pull request%s. This comment updates when it finishes", map[bool]string{true: "", false: " at `" + head + "`"}[head == ""])
		if action {
			b.WriteString(", with a diagram of how the code runs after this change")
		}
		b.WriteString(".\n")
	case "error":
		fmt.Fprintf(&b, "⚠️ %s\n", publicError(r.Error, r.Stopped))
	default:
		v, u, rf := r.Stats.Verified, r.Stats.Uncertain, r.Stats.Refuted
		fmt.Fprintf(&b, "**Risk: %s** · %d verified · %d %s a human · %d refuted by the verifier", orDash(riskWord[r.Risk]), v, u, map[bool]string{true: "needs", false: "need"}[u == 1], rf)
		if head != "" {
			fmt.Fprintf(&b, " · at `%s`", head)
		}
		b.WriteString("\n\n")
		if s := strings.TrimSpace(r.Summary); s != "" {
			b.WriteString(mdCell(s, 600) + "\n\n")
		}
		var top, unsure []*Finding
		for _, f := range r.Findings {
			switch {
			case f.Status == "verified" && len(top) < 5:
				top = append(top, f)
			case f.Status == "uncertain" && f.Severity != "low" && len(unsure) < 3:
				unsure = append(unsure, f)
			}
		}
		rows := func(title string, fs []*Finding) {
			if len(fs) == 0 {
				return
			}
			fmt.Fprintf(&b, "**%s**\n\n| Severity | Finding | Where |\n|---|---|---|\n", title)
			for _, f := range fs {
				where := fmt.Sprintf("`%s:%s`", mdCell(f.Path, 120), lineRange(f))
				if f.Repo != "" {
					where = fmt.Sprintf("`%s` (related repo)", mdCell(f.Repo, 80))
				}
				fmt.Fprintf(&b, "| %s | %s | %s |\n", orDash(sevWord[f.Severity]), mdCell(f.Title, 120), where)
			}
			b.WriteString("\n")
		}
		rows("Verified", top)
		rows("Needs a human", unsure)
		if len(top)+len(unsure) == 0 {
			b.WriteString("No verified issues.\n\n")
		}
		if held {
			b.WriteString("Inline comments are posted after a person checks them in prism.\n")
		} else {
			b.WriteString("Inline comments are on the changed lines.\n")
		}
		if action {
			b.WriteString(stickySequence(r.Explainer, r.ExplainErr))
		}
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

// stickySequence is the Action's diagram section: the explainer's sequence diagram shown open (GitHub draws the
// mermaid block), or one sentence saying why there is none. Never the flowchart. cleanSequence keeps only syntax
// that draws and labels that can't close the code fence.
func stickySequence(ex *Explainer, explainErr string) string {
	s := ""
	if ex != nil {
		s = cleanSequence(ex.Sequence)
	}
	head := "\n#### How it runs after this change\n\n"
	switch {
	case s != "":
		return head + "```mermaid\n" + s + "\n```\n"
	case ex == nil && explainErr != "":
		return head + "No sequence diagram: the explainer failed for this review.\n"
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
