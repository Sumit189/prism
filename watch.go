package main

// The PR watcher follows the comments prism posted (marked prism:fp=<fingerprint>) and labels what happened to
// each, from GitHub's review threads and the code:
//   addressed  the author changed the commented lines (git diff), or GitHub marked the thread outdated
//   disputed   a person replied without changing the code; the reply is kept as the reason
//   resolved   the thread was resolved with no code change and no reply
//   ignored    the PR merged while the comment was still open and untouched
// Each change is one decision row, so Insights, the category priors and nightly dreaming learn from it. A reply never
// becomes a learning by itself: dreaming needs it corroborated, and a maintainer's reply is only a proposal an admin
// applies in the learnings chat. Webhook events drive it when GitHub can reach prism; the 15-minute pass (poll.go) covers
// repositories without a live webhook, and sweeps the others every 6 hours.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// watchEvent is the watcher's entry for thread and comment events (hooks.go's watchHook).
func watchEvent(event string, h ghHook) string {
	owner, name, _ := strings.Cut(h.Repository.FullName, "/")
	num := 0
	switch {
	case h.PullRequest != nil:
		num = h.PullRequest.Number
	case h.Issue != nil:
		num = h.Issue.Number
	}
	if num == 0 {
		return "no pull request in the payload"
	}
	// prism's own comments (a review's 15 inline comments, its replies) change no outcome: no pass for them
	if h.Comment != nil {
		if me := prismLogin(); me != "" && sameLogin(h.Comment.User.Login, me) {
			return "ignored: prism's own comment"
		}
	}
	// a burst of events on one PR is one pass running and at most one more after it, which sees them all
	key := fmt.Sprintf("%s#%d", repoKey(owner, name), num)
	watchQueue.Lock()
	if st, ok := watchQueue.m[key]; ok {
		st.again = true
		watchQueue.Unlock()
		return "watching (a pass is running: one more follows it)"
	}
	st := &watchRun{}
	watchQueue.m[key] = st
	watchQueue.Unlock()
	go func() {
		for {
			if n, err := watchPR(owner, name, num); err != nil {
				log.Printf("watch %s/%s#%d: %v", owner, name, num, err)
			} else if n > 0 {
				log.Printf("watch %s/%s#%d: %d comment outcomes changed", owner, name, num, n)
			}
			watchQueue.Lock()
			if !st.again {
				delete(watchQueue.m, key)
				watchQueue.Unlock()
				return
			}
			st.again = false
			watchQueue.Unlock()
		}
	}()
	return "watching"
}

// watchQueue: the webhook passes per PR, running or asked for again while one runs.
var watchQueue = struct {
	sync.Mutex
	m map[string]*watchRun
}{m: map[string]*watchRun{}}

type watchRun struct{ again bool }

// watchSnapshot is what a pass may change in a review that is worth saving: outcomes and conversations. The caller
// holds rv.mu.
func watchSnapshot(rv *Review) string {
	type fv struct {
		Outcome, Reply string
		Thread         *ThreadInfo
	}
	var vs []fv
	for _, f := range rv.Findings {
		vs = append(vs, fv{f.Outcome, f.Reply, f.Thread})
	}
	b, _ := json.Marshal(vs)
	return string(b)
}

// watchSaveEvery: a review whose pass changed nothing is saved this often anyway, for its check time.
const watchSaveEvery = 15 * time.Minute

type ghThread struct {
	ID         string `json:"id"` // GraphQL node id, for resolving it
	IsResolved bool   `json:"isResolved"`
	ResolvedBy *struct {
		Login string `json:"login"`
	} `json:"resolvedBy"`
	IsOutdated   bool   `json:"isOutdated"`
	Path         string `json:"path"`
	Line         int    `json:"line"`
	OriginalLine int    `json:"originalLine"`
	Comments     struct {
		Nodes []ghThreadComment `json:"nodes"`
	} `json:"comments"`
}

type ghThreadComment struct {
	DatabaseID int64  `json:"databaseId"` // REST id, for replying
	Body       string `json:"body"`
	URL        string `json:"url"`
	CreatedAt  string `json:"createdAt"`
	Author     struct {
		Login string `json:"login"`
	} `json:"author"`
	// EditedAt: when its text was last edited (GitHub's lastEditedAt, "" when never): an edit since prism answered
	// is new input (hook_threads_edit.go)
	EditedAt string `json:"lastEditedAt"`
}

// line is where the thread sits on the PR head, or where it was when the code has moved on.
func (t ghThread) line() int {
	if t.Line > 0 {
		return t.Line
	}
	return t.OriginalLine
}

type prThreads struct {
	State   string // OPEN | CLOSED | MERGED
	HeadSHA string
	Base    string // the branch it targets
	Title   string // its title and description now: polling notices an edit (hook_prdesc.go)
	Body    string
	Threads []ghThread
}

const threadsQuery = `query($owner:String!,$name:String!,$num:Int!,$after:String){repository(owner:$owner,name:$name){pullRequest(number:$num){
state headRefOid baseRefName title body reviewThreads(first:100,after:$after){pageInfo{hasNextPage endCursor}
nodes{id isResolved isOutdated path line originalLine resolvedBy{login} comments(first:30){nodes{databaseId body url createdAt lastEditedAt author{login}}}}}}}}`

// fetchThreads is a variable so tests never reach GitHub.
var fetchThreads = func(owner, name string, num int) (prThreads, error) {
	var out prThreads
	gh := newGH()
	after := any(nil)
	for page := 0; page < 10; page++ {
		var res struct {
			Repository struct {
				PullRequest struct {
					State         string `json:"state"`
					HeadRefOid    string `json:"headRefOid"`
					BaseRefName   string `json:"baseRefName"`
					Title         string `json:"title"`
					Body          string `json:"body"`
					ReviewThreads struct {
						PageInfo struct {
							HasNextPage bool   `json:"hasNextPage"`
							EndCursor   string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []ghThread `json:"nodes"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := gh.graphql(threadsQuery, map[string]any{"owner": owner, "name": name, "num": num, "after": after}, &res); err != nil {
			return out, err
		}
		pr := res.Repository.PullRequest
		out.State, out.HeadSHA, out.Base, out.Title, out.Body = pr.State, pr.HeadRefOid, pr.BaseRefName, pr.Title, pr.Body
		out.Threads = append(out.Threads, pr.ReviewThreads.Nodes...)
		if !pr.ReviewThreads.PageInfo.HasNextPage {
			break
		}
		after = pr.ReviewThreads.PageInfo.EndCursor
	}
	return out, nil
}

// prismLogin is the GitHub account prism posts as. A variable so tests never reach GitHub.
var prismLogin = func() string { me, _ := newGH().login(); return me }

// loginProblem says why prism's login can't be read, in GitHub's words.
func loginProblem() string {
	_, err := newGH().login()
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == 403 && strings.Contains(ae.Msg, "not accessible by integration") {
		return "GitHub refused GET /user: prism needs a user or machine-user token (a GitHub App installation token can't report its login)"
	}
	if err != nil {
		return "GET /user failed: " + err.Error()
	}
	return "GET /user failed"
}

// codeChanged is a variable so tests decide it; the real one fetches the new head into the cached clone and diffs.
var codeChanged = func(owner, name string, num int, f *Finding, fromSHA, toSHA string) (bool, bool) {
	repo := clonePath(owner, name)
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		return false, false // no clone: the caller falls back to GitHub's "outdated"
	}
	unlock := lockRepo(repo)
	defer unlock()
	if err := ensurePRCommit(repo, num, toSHA); err != nil {
		return false, false
	}
	return addressed(repo, f.Path, f.StartLine, f.Line, fromSHA, toSHA), true
}

// threadOutcome decides what happened to one of prism's comments. me is prism's GitHub login: its own replies
// (and the comment itself) are not a person's reaction. Its replies are told by their marker (isPrismComment), so on
// a shared account the person's replies count.
func threadOutcome(t ghThread, changed, known bool, me string) (outcome, reason, by string) {
	if changed || (!known && t.IsOutdated) {
		return "addressed", "", ""
	}

	for i, c := range t.Comments.Nodes {
		if i == 0 || isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me) || c.Author.Login == "" {
			continue
		}
		reason, by = strings.TrimSpace(stripComments(c.Body)), c.Author.Login // the latest reply wins
	}
	if reason != "" {
		return "disputed", clipRunes(reason, 500), by
	}
	if t.IsResolved {
		return "resolved", "", ""
	}
	return "", "", ""
}

// watchLocks: one pass per pull request at a time (prLock), so webhook bursts and the poll never double-record a
// PR's outcomes; passes over different pull requests run side by side, and a slow GitHub read on one holds up no other.
var watchLocks [64]sync.Mutex

// watchPR refreshes the outcomes of prism's comments on one PR and returns how many changed.
func watchPR(owner, name string, num int) (int, error) {
	return watchPRWith(owner, name, num, false)
}

// watchPRWith: manual is a person pressing "Sync comments": it runs even when watching is off for the repo
// (or the watcher is stuck), as long as the repository is listed or the review was posted from prism.
func watchPRWith(owner, name string, num int, manual bool) (int, error) {
	if c, ok := repoConfig(owner, name); !manual && (!ok || !c.Watch) {
		return 0, nil
	}
	lk := prLock(watchLocks[:], owner, name, num)
	lk.Lock()
	defer lk.Unlock()
	var runs []*Review
	for _, rv := range doneRunsOf(owner, name, num, "") {
		rv.mu.Lock()
		if rv.Submitted != nil {
			runs = append(runs, rv)
		}
		rv.mu.Unlock()
	}
	if len(runs) == 0 {
		return 0, nil
	}
	// Without prism's own login nothing in a thread can be read right: its replies would look like people's and its
	// resolutions like the team's. Such a pass changes nothing (nor marks the PR closed); a later one decides.
	me := prismLogin()
	if me == "" {
		return 0, fmt.Errorf("prism's GitHub login is unknown, so its comments weren't checked: %s", loginProblem())
	}
	pt, err := fetchThreads(owner, name, num)
	if err != nil {
		return 0, err
	}
	pollPRChange(owner, name, num, pt) // without a webhook: a title, description or base edited since the review
	byFP := prismThreads(pt.Threads, me)
	// follow-up jobs read the threads without the replies prism answers as mentions (mention.go): one answer each
	forJobs, writers := map[string]ghThread{}, map[string]bool{}
	for fp, t := range byFP {
		forJobs[fp] = threadForReplies(t, owner, name, me, writers)
	}
	// Write access is checked here, outside the reviews' locks: who resolved each thread, and who disputed it. A
	// non-writer's resolution doesn't settle a comment for the gate, and their reply is never evidence for a rule.
	// People's answers to a lesson's question aren't arguments about the finding.
	isWriter, argued := map[string]bool{}, map[string]ghThread{}
	for fp, t := range byFP {
		t = withoutAskAnswers(t, owner, name)
		argued[fp] = t
		if t.IsResolved && t.ResolvedBy != nil {
			isWriter[strings.ToLower(t.ResolvedBy.Login)] = teamWriter(owner, name, t.ResolvedBy.Login, writers)
		}
		if _, _, by := threadOutcome(t, false, true, me); by != "" { // the reply a dispute is recorded from
			isWriter[strings.ToLower(by)] = teamWriter(owner, name, by, writers)
		}
	}
	// A re-review carries posted findings over with the same fingerprint: each comment on GitHub is one finding,
	// however many reviews hold a copy. The runs go oldest first; an outcome already recorded for a fingerprint (by
	// any run, or earlier in this pass) is recorded once, and one run's jobs answer each thread. Copies only mirror
	// the outcome and the conversation.
	slices.Reverse(runs)
	had := map[string]bool{} // fingerprint|outcome(|reason for a dispute) some run already holds
	decisionKey := func(fp, out, reason string) string {
		if out == "disputed" {
			return fp + "|" + out + "|" + reason
		}
		return fp + "|" + out
	}
	for _, rv := range runs {
		rv.mu.Lock()
		for _, f := range rv.Findings {
			if f.Outcome != "" {
				had[decisionKey(f.Fingerprint, f.Outcome, f.Reply)] = true
			}
		}
		rv.mu.Unlock()
	}
	jobbed := map[string]bool{}
	changedN := 0
	var jobs []threadJob
	for _, rv := range runs {
		var ds []Decision
		type change struct {
			f           *Finding
			out, reason string
		}
		var chs []change
		rv.mu.Lock()
		before := watchSnapshot(rv)
		from := rv.PR.HeadSHA
		var todo []*Finding
		for _, f := range rv.Findings {
			if t, ok := byFP[f.Fingerprint]; ok && postedOutcome(f.Outcome) {
				f.Thread = threadInfo(t, f, me) // the conversation is shown whatever the outcome
				f.Thread.ByWriter = f.Thread.By != "" && isWriter[strings.ToLower(f.Thread.By)]
			}
			if watchable(f) {
				todo = append(todo, f)
			}
		}
		rv.WatchedAt = time.Now().Format(time.RFC3339)
		rv.mu.Unlock()
		for _, f := range todo {
			t, ok := argued[f.Fingerprint]
			if !ok {
				continue // posted in the review body, or the thread was deleted
			}
			changed, known := false, false
			if pt.HeadSHA != "" && pt.HeadSHA != from {
				changed, known = codeChanged(owner, name, num, f, from, pt.HeadSHA)
			}
			out, reason, by := threadOutcome(t, changed, known, me)
			if out == "" && pt.State == "MERGED" && !t.IsResolved {
				out = "ignored"
			}
			rv.mu.Lock()
			if out != "" && (out != f.Outcome || (out == "disputed" && reason != f.Reply)) {
				chs = append(chs, change{f, out, reason})
				if k := decisionKey(f.Fingerprint, out, reason); !had[k] {
					had[k] = true
					d := newDecision(rv, f, out)
					d.Source = "watch"
					if out != "disputed" || isWriter[strings.ToLower(by)] { // a non-writer's dispute is recorded, but teaches nothing
						d.Reason, d.By = reason, by
					}
					ds = append(ds, d)
				}
			}
			rv.mu.Unlock()
		}
		// the decisions first: an outcome changes only once its decision is stored, so a failed insert is tried
		// again by the next pass (which would otherwise find the outcome already there)
		if len(ds) > 0 {
			if err := appendDecisions(owner+"/"+name, ds...); err != nil {
				rv.save() // the conversations and the check time
				return changedN, err
			}
			changedN += len(ds)
		}
		rv.mu.Lock()
		for _, c := range chs {
			c.f.Outcome, c.f.Reply = c.out, c.reason
		}
		// what prism should follow up on, decided from the outcomes this pass just updated: one run per thread
		for _, f := range rv.Findings {
			if t, ok := forJobs[f.Fingerprint]; ok && !jobbed[f.Fingerprint] {
				ks := threadJobsFor(f, t, pt.State, pt.HeadSHA, me)
				jobbed[f.Fingerprint] = len(ks) > 0
				for _, k := range ks {
					jobs = append(jobs, threadJob{Review: rv.ID, FP: f.Fingerprint, Kind: k, Owner: owner, Name: name, Num: num, Head: pt.HeadSHA, Thread: t, Me: me})
				}
			}
		}
		dirty := watchSnapshot(rv) != before || time.Since(rv.watchSaved) >= watchSaveEvery // the check time, now and then
		if dirty {
			rv.watchSaved = time.Now()
		}
		rv.mu.Unlock()
		if dirty {
			rv.save() // the outcomes and conversations, when they changed
		}
	}
	for _, j := range jobs { // answered by prism's conversation worker, one at a time, outside this lock
		enqueueThread(j)
	}
	if pt.State == "MERGED" || pt.State == "CLOSED" {
		markClosed(owner, name, num, pt.State == "MERGED", pt.Base)
	} else {
		unmarkClosed(owner, name, num, pt.Base) // reopened
	}
	return changedN, nil
}

// ThreadInfo is a posted comment's conversation on GitHub, as last fetched.
type ThreadInfo struct {
	State   string `json:"state"` // open | resolved | outdated
	By      string `json:"resolved_by,omitempty"`
	ByPrism bool   `json:"resolved_by_prism,omitempty"`
	// ByWriter: the resolver can push to the repository (checked by the watcher); only then is it the team's decision
	ByWriter bool          `json:"resolved_by_writer,omitempty"`
	URL      string        `json:"url,omitempty"`
	Replies  []ThreadReply `json:"replies,omitempty"`
	// Comment and Node: the top comment's id and the thread's, so prism answers and resolves it without reading
	// every thread on the pull request again (answerThread)
	Comment int64  `json:"comment_id,omitempty"`
	Node    string `json:"node_id,omitempty"`
}

type ThreadReply struct {
	By    string `json:"by"`
	At    string `json:"at"`
	Body  string `json:"body"`
	Prism bool   `json:"prism,omitempty"` // written by prism (isPrismComment)
}

// threadInfo is the thread as shown for finding f. ByPrism: prism resolved it (resolvedByPrism), not a person on the
// account prism shares.
func threadInfo(t ghThread, f *Finding, me string) *ThreadInfo {
	ti := &ThreadInfo{State: "open"}
	switch {
	case t.IsResolved:
		ti.State = "resolved"
		// When GitHub doesn't name the resolver (an app, or a deleted account) it stays unknown, and the gate keeps
		// counting the comment as open: failing safe, since an app's resolution isn't the team's decision.
		if me != "" && t.ResolvedBy != nil {
			ti.By, ti.ByPrism = t.ResolvedBy.Login, resolvedByPrism(t, f, me)
		}
	case t.IsOutdated:
		ti.State = "outdated"
	}
	for i, c := range t.Comments.Nodes {
		if i == 0 {
			ti.URL, ti.Comment, ti.Node = c.URL, c.DatabaseID, t.ID
			continue
		}
		ti.Replies = append(ti.Replies, ThreadReply{By: c.Author.Login, At: c.CreatedAt, Body: clipRunes(strings.TrimSpace(stripComments(c.Body)), 1000),
			Prism: me != "" && isPrismComment(kindReviewComment, c.DatabaseID, c.Author.Login, c.Body, me)})
	}
	return ti
}

// postedOutcome: a finding with this outcome was posted on GitHub. postedOutcomes is the same list for SQL.
func postedOutcome(o string) bool {
	switch o {
	case "posted", "posted_edited", "addressed", "resolved", "disputed", "ignored", "conceded":
		return true
	}
	return false
}

// setAsideOutcome: a person set the finding aside before it was posted (Bypass: dismissed as wrong, or accepted as
// is). It is never preselected or posted again, in this review or one that carries it.
func setAsideOutcome(o string) bool { return o == "dismissed" || o == "accepted" }

// watchable: a finding prism posted as an inline comment, whose fate isn't settled. Addressed is final.
func watchable(f *Finding) bool {
	if f.Accepted && bypassSettles(f) { // bypassed by a person: settled, and its "accepted" decision keeps teaching
		return false
	}
	switch f.Outcome {
	case "posted", "posted_edited", "resolved", "disputed":
		return f.InDiff
	}
	return false
}

// ---- reply proposals: a maintainer's reason becomes a learning only when an admin accepts it ----

// proposeFromReply posts a lesson from someone with write access (the caller checked: learnFromThread) in the
// repository's learnings chat, as a rule waiting for an admin (once per finding and reply). It runs when the pull
// request merges into the main branch (applyLesson), or at once when it already has.
// It reports whether the proposal is in the chat (asked now, or already waiting): a reply too short to be a rule is
// not proposed, and the caller must not say it was.
func proposeFromReply(owner, name string, num int, f *Finding, reply, by string) bool {
	if len([]rune(reply)) < 15 {
		return false
	}
	key := "reply:" + hashID(f.Fingerprint + "|" + reply)[:12]
	var dup bool
	if err := dbScan(`SELECT EXISTS (SELECT 1 FROM messages WHERE thread = $1 AND body->>'key' = $2)`, []any{learnThread(owner, name), key}, &dup); err != nil {
		log.Printf("proposing %s's lesson on %s/%s#%d: checking for a duplicate: %v", by, owner, name, num, err)
	}
	if dup {
		return true
	}
	lesson := strings.Join(strings.Fields(reply), " ")
	text := fmt.Sprintf("**%s** disagreed with my finding “%s” on #%d:\n\n> %s\n\nIt’s about %s, so I won’t learn it on one person’s word. Keep it as a rule?",
		by, f.Title, num, clipRunes(lesson, 600), map[bool]string{true: "security or data", false: "a check that protects users"}[f.Category == "security" || f.Category == "data"])
	m := LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), PR: num, Source: "reply", Key: key, Text: text,
		Proposal: &RuleProposal{Status: "pending", From: fmt.Sprintf("https://github.com/%s/%s/pull/%d (reply by %s)", owner, name, num, by),
			Changes: []RuleChange{{Op: "add", Text: clipRunes(lesson, 600), Why: fmt.Sprintf("%s’s reply on #%d", by, num), Category: f.Category,
				Severity: f.Severity, Fingerprint: f.Fingerprint, Protected: true}}}} // every caller asks because it is protected
	if _, err := postProposal(owner, name, m); err != nil {
		log.Printf("proposing %s's lesson on %s/%s#%d: %v", by, owner, name, num, err)
		return false
	}
	return true
}

// ---- poll: PRs with posted comments in watched repositories, until they close ----

// markClosed records that the watcher saw the PR merged or closed (prstate.go): it isn't followed after that.
func markClosed(owner, name string, num int, merged bool, base string) {
	prStateNow(owner, name, num, map[bool]string{true: "merged", false: "closed"}[merged], base, time.Time{})
}

// unmarkClosed: the watcher saw the PR open (reopened, when it had closed).
func unmarkClosed(owner, name string, num int, base string) {
	prStateNow(owner, name, num, "open", base, time.Time{})
}

// watchTarget is one pull request the watcher follows.
type watchTarget struct {
	Owner, Name string
	Num         int
}

// watchTargets: PRs with a review submitted in the last 30 days that haven't closed since (a PR reopened and
// reviewed again is followed again).
func watchTargets() []watchTarget {
	var out []watchTarget
	err := dbRows(`SELECT DISTINCT ON (r.repo, r.number) r.card->'pr'->>'owner', r.card->'pr'->>'repo', r.number
		FROM reviews r LEFT JOIN pull_requests p ON p.repo = r.repo AND p.number = r.number
		WHERE r.submitted AND NOT r.replay AND r.created_at >= $1 AND (p.closed_at IS NULL OR r.created_at > p.closed_at)
		ORDER BY r.repo, r.number, r.created_at DESC`, []any{time.Now().AddDate(0, 0, -30)}, func(r pgx.Rows) error {
		var o, n string
		var num int
		if err := r.Scan(&o, &n, &num); err != nil {
			return err
		}
		out = append(out, watchTarget{o, n, num})
		return nil
	})
	if err != nil {
		log.Printf("watch targets: %v", err)
	}
	return out
}
