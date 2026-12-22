package main

// Learning from merged pull requests. When a PR in a listed repository merges into its main branch (mainbranch.go:
// RepoCfg.MainBranch, else the GitHub default branch; a merge into any other branch teaches nothing), prism reads its
// review conversations:
// every resolved thread a person started is a point the team agreed mattered. Claude compares them with what prism's
// own review said and keeps the ones prism missed that make a general rule (not a typo, a one-off preference or
// something prism already raised). They arrive in the repository's learnings chat (learnchat.go) as one prism
// message with a rule for each, which an admin confirms there. A merged PR with no resolved threads from people
// costs nothing.
//
// The merge arrives by webhook (pull_request closed, merged, with base.ref) or, without one, from the 15-minute poll
// of PRs recently merged into the main branch (?base=). pull_requests.learned_at remembers which PRs were read, so
// each is read once.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// UnmarshalJSON: a repository saved before learning from merges, keeping the index up to date, or asking the PR's
// people to confirm lessons existed has them on.
func (c *RepoCfg) UnmarshalJSON(b []byte) error {
	type plain RepoCfg
	p := plain{LearnMerged: true, KeepIndex: true, AskLessons: true}
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	if p.AskAutoApply { // the old "Apply unanswered lessons automatically" is now "Apply learnings automatically"
		p.AutoLearn, p.AskAutoApply = true, false
	}
	*c = RepoCfg(p)
	return nil
}

// mergedStale is how long a claim whose read never finished (prism stopped mid-read) holds the PR.
const mergedStale = 15 * time.Minute

// mergedReading holds the PRs this process is reading now: a read that outlasts mergedStale (waiting for the slot)
// is not claimed again while it runs.
var mergedReading sync.Map

// claimMerged marks the PR as read; false when it already was, or a read of it is running. One statement, so a
// webhook and the poll arriving together can't both read it. A claim older than mergedStale whose read never
// finished (learn_claimed still set) is claimed again. finishMerged ends the claim.
func claimMerged(o, n string, num int) bool {
	key := fmt.Sprintf("%s#%d", repoKey(o, n), num)
	if _, busy := mergedReading.LoadOrStore(key, true); busy {
		return false
	}
	var got int
	err := dbScan(`INSERT INTO pull_requests (repo, number, learned_at, learn_claimed) VALUES ($1, $2, now(), now())
		ON CONFLICT (repo, number) DO UPDATE SET learned_at = now(), learn_claimed = now()
		WHERE pull_requests.learned_at IS NULL OR pull_requests.learn_claimed < now() - make_interval(secs => $3)
		RETURNING number`, []any{repoKey(o, n), num, mergedStale.Seconds()}, &got)
	if err != nil {
		mergedReading.Delete(key)
		return false
	}
	return true
}

// finishMerged ends a claim: the PR stays read (unless unclaimMerged released it) and is no longer being read.
func finishMerged(o, n string, num int) {
	if err := dbExec(`UPDATE pull_requests SET learn_claimed = NULL WHERE repo = $1 AND number = $2`, repoKey(o, n), num); err != nil {
		log.Printf("merged %s/%s#%d: finishing the claim: %v", o, n, num, err)
	}
	mergedReading.Delete(fmt.Sprintf("%s#%d", repoKey(o, n), num))
}

// unclaimMerged: a failed read can be read again: by the recovery runner's retry (recovery.go), which the poll leaves
// it to (failedLately), or by the next poll when the read ended without a failure on record.
func unclaimMerged(o, n string, num int) {
	if err := dbExec(`UPDATE pull_requests SET learned_at = NULL, learn_claimed = NULL WHERE repo = $1 AND number = $2`, repoKey(o, n), num); err != nil {
		log.Printf("merged %s/%s#%d: releasing the claim: %v", o, n, num, err)
	}
}

var mergedSchema = object(obj{"items": array(object(obj{
	"thread": str, "missed": obj{"type": "boolean"}, "learnable": obj{"type": "boolean"},
	"summary": str, "path": str, "start_line": integer, "end_line": integer,
	"category":   learnChatSchema["properties"].(obj)["changes"].(obj)["items"].(obj)["properties"].(obj)["category"],
	"why_missed": str, "rule": str, "why": str,
}, "thread", "missed", "learnable", "summary", "path", "start_line", "end_line", "category", "why_missed", "rule", "why"))}, "items")

type mergedItem struct {
	Thread    string `json:"thread"`
	Missed    bool   `json:"missed"`
	Learnable bool   `json:"learnable"`
	Summary   string `json:"summary"`
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Category  string `json:"category"`
	WhyMissed string `json:"why_missed"`
	Rule      string `json:"rule"`
	Why       string `json:"why"`
}

// mergedSlot caps unattended merged-PR reads at one at a time (webhooks start one goroutine per merge). It isn't
// latency-sensitive, so the rest wait; like reviewSlot, it keeps a burst from burning the usage window.
var mergedSlot = make(chan struct{}, 1)

// learnFromMerged reads one merged PR once, when base (the branch it merged into) is the repository's main branch.
// It returns how many rules it proposed in the learnings chat.
var learnFromMerged = func(o, n string, num int, base string) (int, error) {
	c, ok := repoConfig(o, n)
	if !ok || !c.LearnMerged {
		return 0, nil
	}
	if base == "" || base != mainBranch(o, n) { // case-sensitive, as git is
		return 0, nil
	}
	if !claimMerged(o, n, num) {
		return 0, nil
	}
	defer finishMerged(o, n, num)
	me := prismLogin()
	if me == "" {
		unclaimMerged(o, n, num)
		return 0, fmt.Errorf("prism's GitHub login is unknown: %s", loginProblem())
	}
	pt, err := fetchThreads(o, n, num)
	if err != nil {
		unclaimMerged(o, n, num)
		return 0, err
	}
	if pt.State != "MERGED" {
		unclaimMerged(o, n, num)
		return 0, nil
	}
	// resolved threads a person started: the team agreed the point mattered. Only a thread someone with write access
	// started teaches: on a public repository anyone can open one, and its resolution after a writer's reply often
	// means "won't do" (as every other path that learns from GitHub: learnFromThread, the asks). Replies by people
	// without write access are marked so in what the model reads, and a rule from a thread that has any goes to an
	// admin (Protected), never applied by itself.
	writer := map[string]bool{} // per login, asked once per merge
	isWriter := func(login string) bool {
		k := strings.ToLower(login)
		ok, seen := writer[k]
		if !seen {
			ok = writes(o, n, login)
			writer[k] = ok
		}
		return ok
	}
	var b strings.Builder
	byID := map[string]ghThread{}
	outsider := map[string]bool{} // threads with text by someone without write access
	for _, t := range pt.Threads {
		cs := t.Comments.Nodes
		if !t.IsResolved || len(cs) == 0 {
			continue
		}
		// a thread the person whose account prism shares started is a person's (isPrismComment goes by marker)
		if a := cs[0].Author.Login; isBot(a) || isPrismComment(kindReviewComment, cs[0].DatabaseID, a, cs[0].Body, me) || fpMarker.MatchString(cs[0].Body) {
			continue
		}
		if a := cs[0].Author.Login; a == "" || !isWriter(a) {
			continue
		}
		byID[t.ID] = t
		fmt.Fprintf(&b, "<thread id=%q path=%q line=%d>\n", t.ID, t.Path, t.line())
		for _, cm := range cs {
			who := cm.Author.Login
			if l := cm.Author.Login; l == "" || isBot(l) || !isWriter(l) {
				who += " (no write access)"
				outsider[t.ID] = true
			}
			fmt.Fprintf(&b, "%s: %s\n", who, clipRunes(strings.Join(strings.Fields(cm.Body), " "), 800))
		}
		b.WriteString("</thread>\n")
	}
	if len(byID) == 0 {
		return 0, nil // nothing a person raised and resolved: no Claude run
	}
	// one merged PR read at a time: a release merging twenty PRs must not start twenty checkouts and Claude runs
	mergedSlot <- struct{}{}
	defer func() { <-mergedSlot }()
	workRunning("job", fmt.Sprintf("learn-merged %s/%s#%d", o, n, num)) // a retry waited "queued" for the slot (retryJob)
	if why := overBudget(); why != "" {
		unclaimMerged(o, n, num)
		return 0, fmt.Errorf("not read: %s", why)
	}
	in, err := fetchPRContext(o, n, num)
	if err != nil {
		unclaimMerged(o, n, num)
		return 0, err
	}
	dir, err := os.MkdirTemp("", "prism-merged-")
	if err != nil {
		unclaimMerged(o, n, num)
		return 0, err
	}
	defer os.RemoveAll(dir)
	os.WriteFile(filepath.Join(dir, "pr.diff"), []byte(in.Diff), privFile)
	earlier, reviewID := "(prism did not review this pull request)", ""
	if rv := latestReviewOf(o, n, num); rv != nil {
		rv.mu.Lock()
		earlier, reviewID = reviewDigest(rv), rv.ID
		rv.mu.Unlock()
	}
	vars := map[string]string{"repo": o + "/" + n, "num": fmt.Sprint(num), "title": untrustedText(in.PR.Title), "dir": dir,
		"threads": untrustedText(clip(b.String(), 30000)), "earlier": earlier, "rules": untrustedText(orNone(capLearnings(rulesOf(o, n), "", "", reviewRulesCap)))}
	var out struct {
		Items []mergedItem `json:"items"`
	}
	if err := runModel(context.Background(), ModelRun{Prompt: fill(prompt("merged.md"), vars), Schema: mergedSchema, Dir: in.Tree,
		AddDirs: []string{dir}, MaxTurns: 30, Timeout: 10 * time.Minute, Effort: "medium", MaxBudgetUSD: 2}, &out); err != nil {
		unclaimMerged(o, n, num)
		return 0, err
	}
	// one chat message for the PR, listing what prism missed, with one proposed rule per point
	var text strings.Builder
	p := &RuleProposal{Status: "pending", From: fmt.Sprintf("https://github.com/%s/%s/pull/%d (merged, resolved review threads)", o, n, num)}
	for _, it := range out.Items {
		t, ok := byID[it.Thread]
		if !ok || !it.Missed || !it.Learnable || strings.TrimSpace(it.Rule) == "" {
			continue
		}
		first := t.Comments.Nodes[0]
		fmt.Fprintf(&text, "**%s** raised this on [%s](%s), and the thread was resolved:\n\n> %s\n\n%s",
			first.Author.Login, lineRef(it.Path, it.StartLine, it.EndLine, t), first.URL, clipRunes(strings.Join(strings.Fields(first.Body), " "), 600), it.Summary)
		if it.WhyMissed != "" {
			fmt.Fprintf(&text, " My review missed it: %s", it.WhyMissed)
		}
		text.WriteString("\n\n")
		p.Changes = append(p.Changes, RuleChange{Op: "add", Text: strings.Join(strings.Fields(it.Rule), " "), Why: it.Why, Category: it.Category,
			Protected: outsider[it.Thread]}) // words from outside the team: an admin decides
		if p.Regression == nil && reviewID != "" && it.Path != "" && it.EndLine > 0 {
			p.Regression = &Regression{PR: num, ReviewID: reviewID, Path: it.Path, StartLine: it.StartLine, EndLine: it.EndLine}
		}
	}
	if len(p.Changes) == 0 {
		return 0, nil
	}
	head := fmt.Sprintf("#%d (%s) merged. Of the %d review %s people resolved, %d raised %s my review didn’t:\n\n", num, in.PR.Title,
		len(byID), plural(len(byID), "thread", "threads"), len(p.Changes), plural(len(p.Changes), "a point", "points"))
	if _, err := postProposal(o, n, LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), PR: num, Source: "merged",
		Text: head + strings.TrimSpace(text.String()) + "\n\nKeep these rules?", Proposal: p}); err != nil {
		unclaimMerged(o, n, num) // nothing was saved: the next poll reads it again
		return 0, err
	}
	return len(p.Changes), nil
}

// lineRef names where a thread sits: path:lines, or the thread's own path and line.
func lineRef(path string, start, end int, t ghThread) string {
	if path == "" {
		path, start, end = t.Path, t.line(), t.line()
	}
	switch {
	case path == "":
		return "the pull request"
	case end <= 0:
		return path
	case start > 0 && start < end:
		return fmt.Sprintf("%s:%d-%d", path, start, end)
	}
	return fmt.Sprintf("%s:%d", path, end)
}

// mergedPR is a pull request recently merged, and the branch it merged into.
type mergedPR struct {
	Number   int
	Base     string
	MergedAt string
}

// recentlyMerged lists PRs of the repository merged into base in the last three days (the poll's fallback for
// webhooks). GitHub filters the list by base (?base=), so merges into other branches don't take its 30 places; the
// answer is filtered again. The request is conditional (getCond): while nothing closes, GitHub answers 304, which
// costs no rate limit, and the last answer is read again (a read that failed is tried again; claimMerged skips the
// ones done).
var recentlyMerged = func(o, n, base string) ([]mergedPR, error) {
	var prs []struct {
		Number   int    `json:"number"`
		MergedAt string `json:"merged_at"`
		Base     struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if _, err := newGH().getCond(fmt.Sprintf("repos/%s/%s/pulls?state=closed&base=%s&sort=updated&direction=desc&per_page=30", o, n, url.QueryEscape(base)), &prs); err != nil {
		return nil, err
	}
	cutoff := time.Now().Add(-72 * time.Hour).Format(time.RFC3339)
	var out []mergedPR
	for _, p := range prs {
		if p.MergedAt != "" && p.MergedAt >= cutoff && p.Base.Ref == base {
			out = append(out, mergedPR{Number: p.Number, Base: p.Base.Ref, MergedAt: p.MergedAt})
		}
	}
	return out, nil
}

// pollMergedOf reads one repository's recently merged PRs during the watcher's pass (poll.go): the PRs merged into
// its main branch. Each merge is recorded too (with its base), which settles what the PR taught (mainbranch.go).
func pollMergedOf(c RepoCfg) {
	if !c.LearnMerged {
		return
	}
	o, n, _ := strings.Cut(c.Repo, "/")
	main := mainBranch(o, n)
	prs, err := recentlyMerged(o, n, main)
	if err != nil {
		log.Printf("merged PRs of %s: %v", c.Repo, err)
		return
	}
	for _, p := range prs {
		if p.Base != main {
			continue
		}
		num := p.Number
		at, _ := time.Parse(time.RFC3339, p.MergedAt)
		prStateNow(o, n, num, "merged", p.Base, at)
		if failedLately("job", fmt.Sprintf("learn-merged %s#%d", c.Repo, num)) {
			continue // its read failed: the recovery policy says when to try again (recovery.go), not every pass
		}
		learnMergedRun(c.Repo, o, n, num, p.Base)
	}
}

// learnMergedRun learns from one merged pull request, and records it on the Schedules page (the "learn-merged" job)
// when it read anything: a merge it had already read, or one into another branch, is not a run.
func learnMergedRun(repo, o, n string, num int, base string) {
	h := sched.begin("learn-merged", fmt.Sprintf("merge of #%d in %s", num, repo), fmt.Sprintf("%s#%d", repo, num))
	k, err := learnFromMerged(o, n, num, base)
	switch {
	case err != nil:
		log.Printf("learn from %s#%d: %v", repo, num, err)
	case k > 0:
		log.Printf("learn from %s#%d: %d rules proposed in the learnings chat", repo, num, k)
	default:
		h.drop()
		return
	}
	h.done(RunOut{Msg: fmt.Sprintf("%s#%d: %d %s proposed in the learnings chat", repo, num, k, plural(k, "rule", "rules")), Link: fmt.Sprintf("#/learned/%s/%d", repo, num)}, err) // the PR's "Learned from this PR" panel
}
