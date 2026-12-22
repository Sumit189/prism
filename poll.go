package main

// Webhook first, polling as the fallback. When GitHub can reach prism, the webhook tells it everything as it
// happens; polling GitHub as well would only spend the token's rate limit. So prism polls a repository only while
// its webhook isn't live:
//
//   - Liveness: every correctly signed webhook delivery records the repository it names (noteDelivery, after the
//     signature check) in webhook_seen, at most once a minute per repository. An organization's webhook records
//     "owner/*" (its ping names no repository), which counts for every repository of that owner. A repository's
//     webhook is live while its last delivery is less than 24 hours old.
//   - The watcher's pass (the "watch" job, every 15 minutes by default, staggered across repositories): the PR state poll
//     (prstate.go), merged PRs (merged.go) and the watcher (watch.go) run for a repository without a live webhook.
//     One with a live webhook gets a safety sweep instead: once a minute after start and then every 6 hours, as
//     GitHub doesn't redeliver failed deliveries by itself (pollDue).
//   - Mentions without a webhook (the "mentions" job, every 5 minutes, PRISM_MENTION_POLL_MINUTES, at least 2): for each
//     repository with on-demand on and no live webhook, a conditional REST request (304, free, while no open pull
//     request changed) decides whether to read anything; when one did, one GraphQL request reads the recent comments
//     of the open pull requests updated since the repository's cursor, and each comment created after the cursor
//     goes through the webhook's own decision (handleGitHubEvent, mentionHook): the same call-word parsing, write
//     access, own-comment and dedupe rules (firstTimeKept, kept in the database so webhook and poll, and a restart,
//     answer each comment once). The cursor starts at the first poll: old comments are never answered.
//   - Every poll gives way to the rate-limit guard (recovery.go) and spreads its repositories across its interval,
//     with ±10% jitter, instead of asking about all of them at once.
//
// prism never creates webhooks and never needs admin rights: an admin adds the webhook by hand (Settings >
// Integrations).

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	watchEvery          = 15 * time.Minute // the watcher's pass
	sweepEvery          = 6 * time.Hour    // the safety sweep of a repository with a live webhook
	webhookLiveFor      = 24 * time.Hour   // a delivery this recent makes a repository's webhook live
	webhookWriteEvery   = time.Minute      // liveness is written at most this often per repository
	pollStartDelay      = time.Minute      // the first passes wait this long after start
	mentionOverlap      = 2 * time.Minute  // the mention poll looks this far behind its last read: GitHub's lists lag a little
	mentionLookback     = 48 * time.Hour   // and never further back than this (prism was down, or on-demand was off)
	defaultMentionEvery = 5                // minutes
	minMentionEvery     = 2                // minutes
	handledKeepDays     = 30
)

// The clock, the sleep and the jitter of the polls: variables so tests run them without waiting.
var (
	pollClock  = time.Now
	pollSleep  = time.Sleep
	pollJitter = rand.Float64
)

// mentionPollEvery is how often the mention poll runs: its job's interval (Schedules), by default
// PRISM_MENTION_POLL_MINUTES, at least 2, else 5.
func mentionPollEvery() time.Duration {
	if d := sched.every("mentions"); d > 0 {
		return d
	}
	return mentionEnvEvery()
}

// watchInterval is how often the watcher's pass runs: its job's interval (Schedules), by default 15 minutes.
func watchInterval() time.Duration {
	if d := sched.every("watch"); d > 0 {
		return d
	}
	return watchEvery
}

// mentionEnvEvery is the mention poll's default interval: PRISM_MENTION_POLL_MINUTES, 2 to 60 (what the scheduler
// accepts for the job, so it can still be changed and turned off), by default 5.
func mentionEnvEvery() time.Duration {
	m := defaultMentionEvery
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("PRISM_MENTION_POLL_MINUTES"))); err == nil {
		m = min(max(v, minMentionEvery), 60)
	}
	return time.Duration(m) * time.Minute
}

// staggerGaps are the pauses after each of n repositories so that one pass spreads them across every, each gap
// every/n with ±10% jitter.
func staggerGaps(n int, every time.Duration) []time.Duration {
	gaps := make([]time.Duration, n)
	for i := range gaps {
		gaps[i] = time.Duration(float64(every) / float64(n) * (0.9 + 0.2*pollJitter()))
	}
	return gaps
}

// ---- webhook liveness ----

var webhookWrites = struct {
	sync.Mutex
	m map[string]time.Time // row -> when it was last written by this process
}{m: map[string]time.Time{}}

// orgKey is the liveness row of an organization's webhook.
func orgKey(owner string) string { return strings.ToLower(owner) + "/*" }

// noteDelivery records a signed webhook delivery: the listed repository it names, and for an organization's webhook
// (GitHub's X-GitHub-Hook-Installation-Target-Type, or the ping's hook type) the organization, which counts for all
// its repositories.
func noteDelivery(event, target string, body []byte) {
	if pool() == nil {
		return
	}
	var p struct {
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		Organization struct {
			Login string `json:"login"`
		} `json:"organization"`
		Hook struct {
			Type string `json:"type"`
		} `json:"hook"`
	}
	if json.Unmarshal(body, &p) != nil {
		return
	}
	org := strings.EqualFold(target, "organization") || (event == "ping" && strings.EqualFold(p.Hook.Type, "Organization"))
	if o, n, ok := strings.Cut(p.Repository.FullName, "/"); ok && o != "" && n != "" {
		if _, listed := repoConfig(o, n); listed {
			noteWebhook(repoKey(o, n))
		}
		if org {
			noteWebhook(orgKey(o))
		}
		return
	}
	if org && p.Organization.Login != "" {
		noteWebhook(orgKey(p.Organization.Login))
	}
}

// noteWebhook writes a liveness row, at most once a minute (busy repositories get many deliveries a minute).
func noteWebhook(key string) {
	now := pollClock()
	webhookWrites.Lock()
	if last, ok := webhookWrites.m[key]; ok && now.Sub(last) < webhookWriteEvery {
		webhookWrites.Unlock()
		return
	}
	webhookWrites.m[key] = now
	webhookWrites.Unlock()
	if err := dbExec(`INSERT INTO webhook_seen (repo, last_at) VALUES ($1, $2)
		ON CONFLICT (repo) DO UPDATE SET last_at = GREATEST(webhook_seen.last_at, EXCLUDED.last_at)`, key, now); err != nil {
		log.Printf("webhook liveness of %s: %v", key, err)
		webhookWrites.Lock()
		delete(webhookWrites.m, key) // the next delivery tries again
		webhookWrites.Unlock()
	}
}

// webhookLastAt is when a delivery last named the repository, or its organization's webhook delivered (zero: never).
func webhookLastAt(owner, name string) time.Time {
	var at *time.Time
	if err := dbScan(`SELECT max(last_at) FROM webhook_seen WHERE repo IN ($1, $2)`, []any{repoKey(owner, name), orgKey(owner)}, &at); err != nil || at == nil {
		return time.Time{}
	}
	return *at
}

// webhookTimes is every liveness row, for a list.
func webhookTimes() map[string]time.Time {
	out := map[string]time.Time{}
	err := dbRows(`SELECT repo, last_at FROM webhook_seen`, nil, func(r pgx.Rows) error {
		var k string
		var at time.Time
		if err := r.Scan(&k, &at); err != nil {
			return err
		}
		out[k] = at
		return nil
	})
	if err != nil {
		log.Printf("webhook liveness: %v", err)
	}
	return out
}

func lastOf(times map[string]time.Time, owner, name string) time.Time {
	a, b := times[repoKey(owner, name)], times[orgKey(owner)]
	if b.After(a) {
		return b
	}
	return a
}

func liveAt(last, now time.Time) bool { return !last.IsZero() && now.Sub(last) < webhookLiveFor }

// webhookLive: the repository's webhook delivered in the last 24 hours.
func webhookLive(owner, name string) bool { return liveAt(webhookLastAt(owner, name), pollClock()) }

// ---- the watcher's pass ----

// sweeps: when this process last polled each repository, for one poll.
type sweeps struct {
	sync.Mutex
	m map[string]time.Time // repository -> when this process last polled it
}

var swept = &sweeps{m: map[string]time.Time{}} // the watcher's pass

// due: the poll checks the repository now. Always without a live webhook; with one, once after start and then
// every sweepEvery, so what was missed while prism was down (GitHub doesn't redeliver by itself) is caught.
func (s *sweeps) due(repo string, live bool, now time.Time) bool {
	if !live {
		return true
	}
	s.Lock()
	last, ok := s.m[repo]
	s.Unlock()
	return !ok || now.Sub(last) >= sweepEvery
}

func (s *sweeps) mark(repo string, now time.Time) {
	s.Lock()
	s.m[repo] = now
	s.Unlock()
}

func pollDue(repo string, live bool, now time.Time) bool { return swept.due(repo, live, now) }

func markSwept(repo string, now time.Time) { swept.mark(repo, now) }

// repoWork is what the pass checks for one repository.
type repoWork struct {
	Owner, Name string
	States      *prPollTarget // pull requests whose state is asked (prstate.go)
	Merged      *RepoCfg      // recently merged PRs are read (merged.go)
	Watch       []int         // pull requests whose posted comments are followed (watch.go)
	Changes     bool          // edited and deleted comments are looked for (hook_repo_poll.go)
}

// watchWork gathers the pass's work by repository.
func watchWork() []*repoWork {
	by := map[string]*repoWork{}
	get := func(o, n string) *repoWork {
		k := repoKey(o, n)
		if by[k] == nil {
			by[k] = &repoWork{Owner: o, Name: n}
		}
		return by[k]
	}
	for _, t := range prPollTargets() {
		get(t.Owner, t.Name).States = &t
	}
	for _, c := range getSettings().Repos {
		if c.LearnMerged {
			get(c.repoOwner(), c.repoName()).Merged = &c
		}
	}
	for _, t := range watchTargets() {
		if c, ok := repoConfig(t.Owner, t.Name); ok && c.Watch {
			w := get(t.Owner, t.Name)
			w.Watch = append(w.Watch, t.Num)
		}
	}
	for _, c := range getSettings().Repos {
		get(c.repoOwner(), c.repoName()).Changes = true
	}
	out := make([]*repoWork, 0, len(by))
	for _, k := range slices.Sorted(maps.Keys(by)) {
		// an archived or deleted repository is not polled (hook_repo.go); its data stays
		if c, ok := repoConfig(by[k].Owner, by[k].Name); ok && repoStopped(c) != "" {
			continue
		}
		out = append(out, by[k])
	}
	return out
}

// pollRepo runs the pass's checks for one repository when they are due, and reports whether it did.
func pollRepo(w *repoWork) bool {
	now := pollClock()
	key := repoKey(w.Owner, w.Name)
	if !pollDue(key, webhookLive(w.Owner, w.Name), now) {
		return false
	}
	if paused, _ := pollPaused(); paused {
		return false
	}
	if _, listed := repoConfig(w.Owner, w.Name); listed && !repoGoneCheck(w.Owner, w.Name) {
		markSwept(key, now) // in Problems now; the next pass asks again
		return true
	}
	if w.States != nil {
		pollPRStatesOf(*w.States) // unposted and running reviews whose PR closed without a webhook
	}
	if w.Merged != nil {
		pollMergedOf(*w.Merged) // merged PRs whose webhook never came
	}
	for _, num := range w.Watch {
		if _, err := watchPR(w.Owner, w.Name, num); err != nil {
			log.Printf("watch %s/%s#%d: %v", w.Owner, w.Name, num, err)
		}
	}
	if w.Changes {
		pollChangesOf(w.Owner, w.Name) // edits and deletions a webhook would have delivered
	}
	markSwept(key, now)
	return true
}

// watchPass is one pass, its repositories spread across the watcher's interval. Only a repository that is due costs
// a pause. It says how many it polled. The "watch" job runs it (scheduler.go): a minute after start, then every 15
// minutes by default.
func watchPass() int {
	if githubOff() { // no token: nothing to read; one log line, not one a pass
		return 0
	}
	work := watchWork()
	gaps := staggerGaps(len(work), watchInterval())
	n := 0
	for i, w := range work {
		if pollRepo(w) {
			n++
			pollSleep(gaps[i])
		}
	}
	return n
}

// pruneHandled forgets handled comments older than 30 days: the mention poll never looks back that far. Facts that
// must outlive that are kept: a review command already handled is never started again (editNow), a comment a person
// edited is never edited over by prism (personEdited), and a summary a person edited is still found (editedSummaryIDs),
// however long the pull request stays open. They are one small row per command or edit.
func pruneHandled() {
	if err := dbExec(`DELETE FROM handled_comments WHERE at < $1 AND key NOT LIKE 'review:%'`, pollClock().AddDate(0, 0, -handledKeepDays)); err != nil {
		log.Printf("handled comments: %v", err)
	}
	if err := dbExec(`DELETE FROM hook_handled WHERE at < $1 AND kind NOT IN ('prism_edited', 'summary_edited')`, pollClock().AddDate(0, 0, -handledKeepDays)); err != nil {
		log.Printf("handled events: %v", err)
	}
	if err := dbExec(`DELETE FROM mention_answers WHERE at < $1`, pollClock().AddDate(0, 0, -handledKeepDays)); err != nil {
		log.Printf("answers to questions: %v", err)
	}
}

// ---- mentions without a webhook ----

// mentionCursor is the repository's mention poll cursor; false when it has none yet.
func mentionCursor(key string) (time.Time, bool) {
	var at time.Time
	if err := dbScan(`SELECT cursor_at FROM mention_poll WHERE repo = $1`, []any{key}, &at); err != nil {
		return time.Time{}, false
	}
	return at, true
}

// saveMentionCursor moves the cursor to at, never back.
func saveMentionCursor(key string, at time.Time) {
	if err := dbExec(`INSERT INTO mention_poll (repo, cursor_at) VALUES ($1, $2)
		ON CONFLICT (repo) DO UPDATE SET cursor_at = GREATEST(mention_poll.cursor_at, EXCLUDED.cursor_at)`, key, at); err != nil {
		log.Printf("mention poll cursor of %s: %v", key, err)
	}
}

// mentionRecheck: repositories whose last read saw activity so fresh that GitHub may not have listed all of it yet;
// the next tick reads them again even when nothing changed.
var mentionRecheck sync.Map

// openPRActivity asks which open pull request changed last, conditionally: changed is false (and the request cost no
// rate limit) when GitHub answered 304. top is that pull request's updated_at, zero when none is open. A variable so
// tests can count it.
var openPRActivity = func(owner, name string) (changed bool, top time.Time, err error) {
	var prs []struct {
		UpdatedAt string `json:"updated_at"`
	}
	changed, err = newGH().getCond(fmt.Sprintf("repos/%s/%s/pulls?state=open&sort=updated&direction=desc&per_page=1", owner, name), &prs)
	if err != nil || len(prs) == 0 {
		return changed, time.Time{}, err
	}
	top, _ = time.Parse(time.RFC3339, prs[0].UpdatedAt)
	return changed, top, nil
}

type polledAuthor struct {
	Login    string `json:"login"`
	Typename string `json:"__typename"` // User | Bot | Mannequin | ...
}

type polledComment struct {
	DatabaseID   int64         `json:"databaseId"`
	Body         string        `json:"body"`
	URL          string        `json:"url"`
	CreatedAt    time.Time     `json:"createdAt"`
	Author       *polledAuthor `json:"author"` // nil for a deleted account
	Path         string        `json:"path"`
	Line         int           `json:"line"`
	StartLine    int           `json:"startLine"`
	OriginalLine int           `json:"originalLine"`
	DiffHunk     string        `json:"diffHunk"`
	ReplyTo      *struct {
		DatabaseID int64 `json:"databaseId"`
	} `json:"replyTo"`
}

type polledPR struct {
	Number    int       `json:"number"`
	UpdatedAt time.Time `json:"updatedAt"`
	Comments  struct {
		TotalCount int             `json:"totalCount"`
		Nodes      []polledComment `json:"nodes"`
	} `json:"comments"`
	Reviews struct { // review bodies, which may ask prism something too (hook_mentions_edit.go)
		TotalCount int             `json:"totalCount"`
		Nodes      []polledComment `json:"nodes"`
	} `json:"reviews"`
	ReviewThreads struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			DiffSide string `json:"diffSide"`
			Comments struct {
				TotalCount int             `json:"totalCount"`
				Nodes      []polledComment `json:"nodes"`
			} `json:"comments"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
}

// mentionPollQuery reads, in one request, the recent comments of the 30 open pull requests updated last (after the
// page cursor): the last 20 of each conversation, the bodies of its last 20 reviews, and the last 10 comments of each
// of its last 20 review threads (about 8 points of GraphQL cost), with how many there are of each. A pull request
// with more than that is read in full from the REST lists (polledRest), so no comment is skipped by a count.
const mentionPollQuery = `query($owner:String!,$name:String!,$after:String){rateLimit{limit remaining resetAt cost}
repository(owner:$owner,name:$name){pullRequests(states:OPEN,first:30,after:$after,orderBy:{field:UPDATED_AT,direction:DESC}){pageInfo{hasNextPage endCursor} nodes{
number updatedAt
comments(last:20){totalCount nodes{databaseId body url createdAt author{login __typename}}}
reviews(last:20){totalCount nodes{databaseId body url createdAt author{login __typename}}}
reviewThreads(last:20){totalCount nodes{diffSide comments(last:10){totalCount nodes{databaseId body url createdAt author{login __typename}
path line startLine originalLine diffHunk replyTo{databaseId}}}}}}}}}`

// polledItem is a comment (or a review body) the poll found, with the event it is handed on as.
type polledItem struct {
	event string // issue_comment | pull_request_review_comment | pull_request_review
	c     polledComment
	side  string // a review comment's diff side
}

// polledRest reads in full, from GitHub's REST lists, what mentionPollQuery cut short on one pull request: its
// conversation (conv), its review comments (threads) or its reviews, each since lower. A variable so tests can stand
// in for GitHub.
var polledRest = func(owner, name string, num int, lower time.Time, conv, threads, reviews bool) ([]polledItem, error) {
	type restComment struct {
		ID          int64     `json:"id"`
		Body        string    `json:"body"`
		HTMLURL     string    `json:"html_url"`
		CreatedAt   time.Time `json:"created_at"`
		SubmittedAt time.Time `json:"submitted_at"` // a review
		User        *struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
		Path         string `json:"path"`
		Line         int    `json:"line"`
		StartLine    int    `json:"start_line"`
		OriginalLine int    `json:"original_line"`
		DiffHunk     string `json:"diff_hunk"`
		InReplyTo    int64  `json:"in_reply_to_id"`
		Side         string `json:"side"`
	}
	since := url.QueryEscape(lower.UTC().Format(time.RFC3339))
	var out []polledItem
	for _, l := range []struct {
		on    bool
		event string
		path  string
	}{
		{conv, "issue_comment", fmt.Sprintf("repos/%s/%s/issues/%d/comments?since=%s", owner, name, num, since)},
		{threads, "pull_request_review_comment", fmt.Sprintf("repos/%s/%s/pulls/%d/comments?since=%s", owner, name, num, since)},
		{reviews, "pull_request_review", fmt.Sprintf("repos/%s/%s/pulls/%d/reviews", owner, name, num)},
	} {
		if !l.on {
			continue
		}
		cs, _, err := listComments(l.path)
		if err != nil {
			return nil, err
		}
		for _, x := range cs {
			var r restComment
			if json.Unmarshal(x.raw, &r) != nil {
				continue
			}
			pc := polledComment{DatabaseID: r.ID, Body: r.Body, URL: r.HTMLURL, CreatedAt: r.CreatedAt, Path: r.Path, Line: r.Line,
				StartLine: r.StartLine, OriginalLine: r.OriginalLine, DiffHunk: r.DiffHunk}
			if l.event == "pull_request_review" {
				pc.CreatedAt = r.SubmittedAt
			}
			if r.User != nil {
				typ := "User"
				if r.User.Type == "Bot" {
					typ = "Bot"
				}
				pc.Author = &polledAuthor{Login: r.User.Login, Typename: typ}
			}
			if r.InReplyTo != 0 {
				pc.ReplyTo = &struct {
					DatabaseID int64 `json:"databaseId"`
				}{r.InReplyTo}
			}
			out = append(out, polledItem{l.event, pc, r.Side})
		}
	}
	return out, nil
}

// fetchPolledPRs runs mentionPollQuery, page after page while the pull requests were updated after since: every
// pull request updated since the cursor is read (a busy repository, or the look back after prism was down), none
// skipped by a page count. A variable so tests can stand in for GitHub.
var fetchPolledPRs = func(owner, name string, since time.Time) ([]polledPR, error) {
	var out []polledPR
	var after any // nil: the first page
	for {
		var res struct {
			RateLimit struct {
				Limit     int    `json:"limit"`
				Remaining int    `json:"remaining"`
				ResetAt   string `json:"resetAt"`
			} `json:"rateLimit"`
			Repository struct {
				PullRequests struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []polledPR `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		if err := newGH().graphql(mentionPollQuery, map[string]any{"owner": owner, "name": name, "after": after}, &res); err != nil {
			return nil, err // the cursor stays: the next poll reads it all again (each comment is handed on once)
		}
		noteGraphQLRate(res.RateLimit.Limit, res.RateLimit.Remaining, res.RateLimit.ResetAt)
		prs := res.Repository.PullRequests
		out = append(out, prs.Nodes...)
		if !prs.PageInfo.HasNextPage || prs.PageInfo.EndCursor == "" || len(prs.Nodes) == 0 || !prs.Nodes[len(prs.Nodes)-1].UpdatedAt.After(since) {
			break
		}
		after = prs.PageInfo.EndCursor
	}
	return out, nil
}

// pollMentions is one tick of the mention poll for one repository. It reports whether it asked GitHub anything.
func pollMentions(c RepoCfg) bool {
	owner, name := c.repoOwner(), c.repoName()
	key := repoKey(owner, name)
	now := pollClock()
	cur, has := mentionCursor(key)
	if last := webhookLastAt(owner, name); liveAt(last, now) {
		// the webhook brings the comments: the cursor follows what it has delivered, so if it stops, the poll picks
		// up from there
		next := last.Add(-mentionOverlap)
		if !has {
			next = now
		}
		if !has || next.After(cur) {
			saveMentionCursor(key, next)
		}
		return false
	}
	if !has { // the first look: from now on, never what was asked before
		saveMentionCursor(key, now)
		return false
	}
	if paused, _ := pollPaused(); paused {
		return false
	}
	lower := cur
	if floor := now.Add(-mentionLookback); floor.After(lower) {
		lower = floor
	}
	changed, top, err := openPRActivity(owner, name)
	if err != nil {
		log.Printf("mention poll of %s: %v", c.Repo, err)
		return true
	}
	_, recheck := mentionRecheck.LoadAndDelete(key)
	if (!changed && !recheck) || top.IsZero() || (!top.After(lower) && !recheck) {
		return true // nothing open changed since the last read
	}
	prs, err := fetchPolledPRs(owner, name, lower)
	if err != nil {
		log.Printf("mention poll of %s: %v", c.Repo, err)
		return true
	}
	// failed: the earliest comment whose handling said "not decided yet" (a 5xx: write access unknown): the cursor stays
	// before it and the next tick reads it again, rather than moving past it for good
	var failed time.Time
	retry := func(cm polledComment, again bool) {
		if again && (failed.IsZero() || cm.CreatedAt.Before(failed)) {
			failed = cm.CreatedAt
		}
	}
	for _, pr := range prs {
		if !pr.UpdatedAt.After(lower) {
			break // newest first: the rest didn't change either
		}
		for _, cm := range pr.Comments.Nodes {
			if cm.CreatedAt.After(lower) {
				retry(cm, feedPolledComment(c, pr.Number, "issue_comment", cm, ""))
			}
		}
		for _, t := range pr.ReviewThreads.Nodes {
			for _, cm := range t.Comments.Nodes {
				if cm.CreatedAt.After(lower) {
					retry(cm, feedPolledComment(c, pr.Number, "pull_request_review_comment", cm, t.DiffSide))
				}
			}
		}
		for _, rv := range pr.Reviews.Nodes {
			if rv.CreatedAt.After(lower) {
				retry(rv, feedPolledReview(c, pr.Number, rv))
			}
		}
		// more than the query reads (a PR with many of prism's finding threads): the rest from the REST lists. What was
		// handed on above is skipped there (polledSeen).
		threads := pr.ReviewThreads.TotalCount > len(pr.ReviewThreads.Nodes)
		for _, th := range pr.ReviewThreads.Nodes {
			threads = threads || th.Comments.TotalCount > len(th.Comments.Nodes)
		}
		conv, reviews := pr.Comments.TotalCount > len(pr.Comments.Nodes), pr.Reviews.TotalCount > len(pr.Reviews.Nodes)
		if !conv && !threads && !reviews {
			continue
		}
		items, err := polledRest(owner, name, pr.Number, lower, conv, threads, reviews)
		if err != nil {
			log.Printf("mention poll of %s#%d: %v", c.Repo, pr.Number, err)
			retry(polledComment{CreatedAt: lower.Add(time.Second)}, true) // the cursor stays: read again next tick
			continue
		}
		for _, it := range items {
			if !it.c.CreatedAt.After(lower) {
				continue
			}
			if it.event == "pull_request_review" {
				retry(it.c, feedPolledReview(c, pr.Number, it.c))
			} else {
				retry(it.c, feedPolledComment(c, pr.Number, it.event, it.c, it.side))
			}
		}
	}
	next := now.Add(-mentionOverlap)
	if !failed.IsZero() && failed.Add(-time.Second).Before(next) {
		next = failed.Add(-time.Second)
	}
	saveMentionCursor(key, next)
	if now.Sub(top) < mentionOverlap || !failed.IsZero() {
		mentionRecheck.Store(key, struct{}{})
	}
	return true
}

// polledSeen: the comments the poll handed on in this process.
var polledSeen = newRecent[string, struct{}](20000)

// feedPolledComment hands a comment the poll found to the webhook's own decision, built as the webhook's payload.
// again: the decision answered 5xx (not decided yet, nothing recorded): the comment is to be handed on again.
func feedPolledComment(c RepoCfg, num int, event string, cm polledComment, side string) (again bool) {
	if cm.Author == nil || cm.Author.Login == "" || cm.DatabaseID == 0 {
		return
	}
	owner, name := c.repoOwner(), c.repoName()
	// only a comment that may call prism is worth more; one acted on already (by the webhook too) is skipped here,
	// before the permission check costs a request
	if !isPrismMention(cm.Body) && reviewCommand(cm.Body) == nil {
		return
	}
	// each comment is decided once per process (a refused one would cost a permission check on every read), and one
	// acted on already, by the webhook too or before a restart, never again
	seenKey := event + ":" + strconv.FormatInt(cm.DatabaseID, 10)
	if !polledSeen.put(seenKey, struct{}{}) {
		return
	}
	if handledBefore(mentionKeyOf(owner, name, cm.DatabaseID)) || handledBefore(reviewKeyOf(owner, name, cm.DatabaseID)) {
		return
	}
	typ := "User"
	if cm.Author.Typename == "Bot" {
		typ = "Bot"
	}
	user := map[string]any{"login": cm.Author.Login, "type": typ}
	comment := map[string]any{"id": cm.DatabaseID, "body": cm.Body, "html_url": cm.URL, "user": user}
	payload := map[string]any{"action": "created", "repository": map[string]any{"full_name": c.Repo}, "comment": comment, "sender": user}
	if event == "issue_comment" {
		payload["issue"] = map[string]any{"number": num, "state": "open", "pull_request": map[string]any{"url": "polled"}}
	} else {
		payload["pull_request"] = map[string]any{"number": num, "state": "open"}
		if cm.ReplyTo != nil {
			comment["in_reply_to_id"] = cm.ReplyTo.DatabaseID
		}
		comment["path"], comment["line"], comment["start_line"], comment["original_line"], comment["diff_hunk"], comment["side"] =
			cm.Path, cm.Line, cm.StartLine, cm.OriginalLine, cm.DiffHunk, side
	}
	b, _ := json.Marshal(payload)
	var h ghHook
	if err := json.Unmarshal(b, &h); err != nil {
		return
	}
	// through the event router, as a webhook delivery: the review command first, then a mention. In a review thread
	// only a question: the watcher's own pass follows the thread, so the router doesn't start it for a polled comment.
	code, msg := routeEvent(event, h, true)
	if msg != "no command" {
		log.Printf("mention poll %s#%d comment %d: %d %s", c.Repo, num, cm.DatabaseID, code, msg)
	}
	if code >= 500 {
		polledSeen.forget(seenKey)
		return true
	}
	return false
}

// mentionPass is one tick of the mention poll: repositories with on-demand on, without a live webhook, spread across
// the interval. A repository with a live webhook only has its cursor moved.
func mentionPass() int {
	if githubOff() {
		return 0
	}
	every := mentionPollEvery()
	now := pollClock()
	times := webhookTimes()
	var polled []RepoCfg
	for _, c := range getSettings().Repos {
		if !c.OnDemand || repoStopped(c) != "" {
			continue
		}
		if liveAt(lastOf(times, c.repoOwner(), c.repoName()), now) {
			pollMentions(c)
			continue
		}
		polled = append(polled, c)
	}
	gaps := staggerGaps(len(polled), every)
	for i, c := range polled {
		pollMentions(c) // liveness is read again: a webhook may have come since the pass began
		pollSleep(gaps[i])
	}
	return len(polled)
}

// ---- the repositories' view ----

// repoOut is a listed repository as GET /api/repos serves it: its settings, and how prism hears from it.
type repoOut struct {
	RepoCfg
	WebhookLastAt      *string `json:"webhook_last_at"` // the last signed delivery naming it (or its organization's webhook)
	WebhookLive        bool    `json:"webhook_live"`    // within 24 hours: polling is off but for the 6-hourly sweep
	MentionPollMinutes int     `json:"mention_poll_minutes"`
	WatchMinutes       int     `json:"watch_minutes"`            // the watcher's interval (Schedules)
	DefaultBranch      string  `json:"default_branch,omitempty"` // its GitHub default branch, when this process knows it (mainbranch.go)
	// Links: its admin and learned edges (graph_edges.go), as the settings form edits them
	Links []RepoLink `json:"links"`
}

func reposOut() []repoOut {
	times, now := webhookTimes(), pollClock()
	every := int(mentionPollEvery() / time.Minute)
	links := map[string][]RepoLink{} // one query for every repository's links
	for _, e := range queryEdges(`WHERE kind IN ('admin', 'learned') AND status = 'active' ORDER BY id`) {
		k := strings.ToLower(e.From)
		links[k] = append(links[k], RepoLink{Repo: e.To, Note: e.Note, Learned: e.Kind == "learned", StaleSince: e.StaleSince, StaleReason: e.StaleReason})
	}
	for _, c := range reposView() {
		if links[strings.ToLower(c.Repo)] == nil {
			links[strings.ToLower(c.Repo)] = []RepoLink{}
		}
	}
	out := []repoOut{}
	for _, c := range reposView() {
		r := repoOut{RepoCfg: c, MentionPollMinutes: every, WatchMinutes: int(watchInterval() / time.Minute), DefaultBranch: cachedDefaultBranch(c.repoOwner(), c.repoName()), Links: links[strings.ToLower(c.Repo)]}
		if last := lastOf(times, c.repoOwner(), c.repoName()); !last.IsZero() {
			s := last.UTC().Format(time.RFC3339)
			r.WebhookLastAt, r.WebhookLive = &s, liveAt(last, now)
		}
		out = append(out, r)
	}
	warmDefaultBranches(out)
	return out
}
