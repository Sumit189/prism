package main

// Reading a pull request for the learnings chat (learnchat.go) and for learning from merged PRs (merged.go): its
// head checked out read-only, its diff, what people said in their reviews, and prism's own review of it.

import (
	"fmt"
	"log"
	"strings"
)

// prContext is what the analysis reads, fetched from GitHub; a package var so tests can stand in for GitHub.
type prContext struct {
	PR    *ghPR
	Tree  string // the PR head, checked out read-only
	Diff  string
	Human string // people's review comments, prism's own left out
}

var fetchPRContext = func(o, n string, num int) (*prContext, error) {
	gh := newGH()
	pr := &ghPR{}
	if err := gh.do("GET", fmt.Sprintf("repos/%s/%s/pulls/%d", o, n, num), nil, pr); err != nil {
		return nil, err
	}
	tree, err := prHead(o, n, num, pr.Head.SHA)
	if err != nil {
		return nil, fmt.Errorf("couldn't check out the PR: %w", err)
	}
	diff, err := prDiff(o, n, pr.Base.SHA, pr.Head.SHA)
	if err != nil {
		return nil, fmt.Errorf("couldn't diff the PR: %w", err)
	}
	return &prContext{PR: pr, Tree: tree, Diff: diff, Human: humanReviewComments(gh, o, n, num)}, nil
}

// prDiff is the PR's change from where it branched (base...head), from the clone prHead keeps; it works after a
// merge too, unlike diffing against the base branch's tip.
func prDiff(o, n, base, head string) (string, error) {
	repo := clonePath(o, n)
	unlock := lockRepo(repo)
	defer unlock()
	if base == "" {
		return "", fmt.Errorf("GitHub gave no base commit")
	}
	if _, err := git(repo, "cat-file", "-e", base+"^{commit}"); err != nil {
		if _, err := git(repo, "fetch", "--no-tags", "origin", base); err != nil {
			return "", err
		}
	}
	return git(repo, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "-M", base+"..."+head)
}

// humanReviewComments: what people wrote in their reviews of the PR (inline comments and review bodies), without
// prism's own comments (isPrismComment: on a shared account the person's are kept) or bots. Best effort: "" when
// GitHub doesn't answer.
func humanReviewComments(gh *GH, o, n string, num int) string {
	type user struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	}
	var inline []struct {
		ID   int64  `json:"id"`
		User user   `json:"user"`
		Path string `json:"path"`
		Line int    `json:"line"`
		Body string `json:"body"`
	}
	var reviews []struct {
		ID    int64  `json:"id"`
		User  user   `json:"user"`
		State string `json:"state"`
		Body  string `json:"body"`
	}
	gh.do("GET", fmt.Sprintf("repos/%s/%s/pulls/%d/comments?per_page=100", o, n, num), nil, &inline)
	gh.do("GET", fmt.Sprintf("repos/%s/%s/pulls/%d/reviews?per_page=100", o, n, num), nil, &reviews)
	me := prismLogin()
	person := func(kind string, id int64, u user, body string) bool {
		return u.Type != "Bot" && !isPrismComment(kind, id, u.Login, body, me)
	}
	var b strings.Builder
	for _, r := range reviews {
		if person(kindReview, r.ID, r.User, r.Body) && strings.TrimSpace(r.Body) != "" {
			fmt.Fprintf(&b, "- %s (%s): %s\n", r.User.Login, strings.ToLower(r.State), clipRunes(strings.Join(strings.Fields(r.Body), " "), 600))
		}
	}
	for _, c := range inline {
		if person(kindReviewComment, c.ID, c.User, c.Body) {
			fmt.Fprintf(&b, "- %s on %s:%d: %s\n", c.User.Login, c.Path, c.Line, clipRunes(strings.Join(strings.Fields(c.Body), " "), 600))
		}
	}
	return clip(b.String(), 12000)
}

// latestReviewOf is prism's newest finished review of the PR, or nil.
func latestReviewOf(o, n string, num int) *Review {
	r, err := latestReviewOfErr(o, n, num)
	if err != nil {
		log.Printf("reviews of %s/%s#%d: %v", o, n, num, err)
	}
	return r
}

// latestReviewOfErr is latestReviewOf with its database error, for a caller that must not take "couldn't read" for
// "no review".
func latestReviewOfErr(o, n string, num int) (*Review, error) {
	rs, err := reviewsOfPRErr(o, n, num)
	if err != nil {
		return nil, err
	}
	for i := len(rs) - 1; i >= 0; i-- {
		r := rs[i]
		r.mu.Lock()
		ok := r.Status == "done" && !r.Replay
		r.mu.Unlock()
		if ok {
			return r, nil
		}
	}
	return nil, nil
}

// writeRegressionCase stores a `prism eval` case: replaying prism's review reviewID must find something at
// path:start-end.
func writeRegressionCase(name, reviewID, path string, start, end int) error {
	if start <= 0 || start > end {
		start = end
	}
	c := EvalCase{Review: reviewID, Expect: []EvalExpect{{ID: name, Path: path, Lines: []int{start, end}, MustFind: true}}}
	body, err := jsonText(c)
	if err != nil {
		return err
	}
	return dbExec(`INSERT INTO eval_cases (name, body) VALUES ($1, $2) ON CONFLICT (name) DO UPDATE SET body = EXCLUDED.body`, name, body)
}
