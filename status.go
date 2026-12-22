package main

// The commit status: prism marks the PR's head commit with a "prism" status while it reviews and with the result when
// it is done ("2 high · 1 medium verified"), linking to the review. It passes by default, like a human reviewer's
// comments, and never blocks a merge on its own; a repository can choose to fail it when prism verified a
// high-severity finding, and then branch protection can require it. Only when the GitHub App was given "Commit
// statuses: read and write" (optional, ghapp.go): without it prism sets no status.

import (
	"fmt"
	"log"
	"strings"
)

const statusContext = "prism"

// setStatus is a variable so tests never reach GitHub.
var setStatus = func(owner, name, sha, state, desc, url string) error {
	body := map[string]any{"state": state, "description": clipRunes(desc, 140), "context": statusContext}
	if url != "" {
		body["target_url"] = url
	}
	return newGH().write("POST", fmt.Sprintf("repos/%s/%s/statuses/%s", owner, name, sha), body, nil)
}

// wantsStatus: listed repositories get a status; reviews of other repositories started in the app don't. Nor does any
// repository while the GitHub App may not set commit statuses (an optional permission: appHasStatuses): then prism
// skips the status quietly.
func wantsStatus(r *Review) (RepoCfg, bool) {
	if !appHasStatuses(getSettings().GitHubApp) {
		return RepoCfg{}, false
	}
	r.mu.Lock()
	owner, name := r.PR.Owner, r.PR.Repo
	r.mu.Unlock()
	return repoConfig(owner, name)
}

func statusStart(r *Review) {
	if _, ok := wantsStatus(r); !ok {
		return
	}
	r.mu.Lock()
	o, n, sha, id := r.PR.Owner, r.PR.Repo, r.PR.HeadSHA, r.ID
	r.mu.Unlock()
	if sha == "" {
		return // not fetched yet: the done hook sets it
	}
	if err := setStatus(o, n, sha, "pending", "Reviewing", reviewLink(id)); err != nil {
		log.Printf("status %s: %v", id, err)
	}
}

func statusDone(r *Review) {
	c, ok := wantsStatus(r)
	r.mu.Lock()
	pinned := r.Replay
	r.mu.Unlock()
	if !ok || pinned || superseded(r) {
		return
	}
	state, desc := statusOf(r, c.Gate, settledEarlier(r))
	r.mu.Lock()
	o, n, sha, id := r.PR.Owner, r.PR.Repo, r.PR.HeadSHA, r.ID
	r.mu.Unlock()
	if sha == "" || state == "" {
		return
	}
	if err := setStatus(o, n, sha, state, desc, reviewLink(id)); err != nil {
		log.Printf("status %s: %v", id, err)
	}
}

// settledEarlier: fingerprints of prism comments on this PR that the team settled (teamSettled). A finding found
// again counts as still open unless it is here: a comment no review here knows about (deleted, or posted by another
// prism) is open. A comment a team member deleted, or that went with a review they dismissed on this head, is set
// aside (prismSetAside) and stays so for a later review that finds it again. So does one an admin
// bypassed (bypassSettles): prism resolved its thread, or it has none left to resolve.
func settledEarlier(r *Review) map[string]bool {
	r.mu.Lock()
	owner, name, num, head := r.PR.Owner, r.PR.Repo, r.PR.Number, r.PR.HeadSHA
	r.mu.Unlock()
	settled := map[string]bool{}
	for _, o := range reviewsOfPR(owner, name, num) { // already this PR's reviews only
		if o == r {
			continue
		}
		o.mu.Lock()
		for _, f := range o.Findings {
			gone := (f.Removed != nil && f.Removed.Team) || (f.ReviewDismissed != nil && f.ReviewDismissed.Team && f.ReviewDismissed.Head == head) ||
				(f.Bypassed != nil && f.Bypassed.Admin)
			if teamSettled(f) || gone {
				settled[f.Fingerprint] = true
			}
		}
		o.mu.Unlock()
	}
	return settled
}

// statusOf turns a finished review into a commit status. gate fails it on a high-severity finding: verified now, or
// found again with its earlier comment not settled by the team (settled).
func statusOf(r *Review, gate bool, settled map[string]bool) (state, desc string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.stopReq:
		return "error", "The review was stopped before it finished" // a replacement's own status follows
	case r.Status == "error" && publicRecovery(r.Recovery) != "":
		// paused or retried: prism continues it by itself, so the check waits (a red one would say a person must act)
		return "pending", publicRecovery(r.Recovery)
	case r.Status == "error":
		// GitHub shows the status to anyone who can see the PR: the error's text (a host, a path, a key in a URL) stays
		// in prism, as on the sticky comment
		return "error", publicError(r.Error, r.Stopped)
	case r.Status != "done":
		return "", ""
	}
	by, still := gateCounts(r, settled)
	count := func(m map[string]int) string {
		var parts []string
		for _, s := range []string{"high", "medium", "low"} {
			if m[s] > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", m[s], s))
			}
		}
		return strings.Join(parts, " · ")
	}
	var descs []string
	if c := count(by); c != "" {
		descs = append(descs, c+" verified")
	}
	if c := count(still); c != "" {
		descs = append(descs, c+" still open from earlier comments")
	}
	if len(descs) == 0 {
		return "success", "No issues found"
	}
	desc = strings.Join(descs, "; ")
	if gate && by["high"]+still["high"] > 0 {
		return "failure", desc
	}
	return "success", desc
}

// gateCounts counts findings by severity: verified now (by), and found again but already commented on earlier and not
// settled by the team, or set aside by one member when only an admin may (still: the problem is still in this head's
// code). The caller holds r.mu. The commit status and
// the GitHub Action's status both gate on it, so they can't drift apart.
func gateCounts(r *Review, settled map[string]bool) (by, still map[string]int) {
	by, still = map[string]int{}, map[string]int{}
	for _, f := range r.Findings {
		switch {
		case prismSetAside(f): // the team removed prism's comment or dismissed its review (hook_prism_own.go)
		case f.Status == "verified":
			by[f.Severity]++
		case raisedEarlier(f) && !settled[f.Fingerprint]: // its comment deleted by anyone else settles nothing
			still[f.Severity]++
		case f.Status == "skipped" && setAsideOutcome(f.Outcome) && !bypassSettles(f):
			still[f.Severity]++ // one member set a protected finding aside (gate carried their bypass): an admin settles it
		}
	}
	return by, still
}

// teamSettled: the team decided an earlier comment is not a problem, without changing its code: prism conceded to a
// person who can push to the repository, or such a person (not prism) resolved the thread. A PR author without write
// access can resolve threads on their own PR, or argue prism round: neither settles anything for the gate. A comment whose code changed ("addressed") or that prism resolved after
// judging it fixed is not settled when a later review finds the same problem again: then it isn't fixed.
// Anything unknown counts as open, failing safe: a thread reopened since, or a resolver GitHub doesn't name (an app or
// a deleted account). A gate should run with watching on, so the watcher records resolvers.
func teamSettled(f *Finding) bool {
	switch {
	case f.Outcome == "conceded":
		return f.Talk != nil && f.Talk.AgreedWriter
	case f.Outcome == "addressed":
		return false
	case f.Thread != nil:
		return f.Thread.State == "resolved" && f.Thread.By != "" && !f.Thread.ByPrism && !isBot(f.Thread.By) && f.Thread.ByWriter
	}
	return f.Outcome == "resolved" // from before thread details were kept
}
