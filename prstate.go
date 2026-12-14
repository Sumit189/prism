package main

// Pull request state: whether each reviewed pull request is open, merged or closed (pull_requests.state), so a
// review of a closed one is never posted, a review still running for it stops spending Claude usage, and the app
// can show it.
//
// Where the state comes from:
//   - the webhook: pull_request opened, closed (merged or not) and reopened (hooks.go);
//   - the watcher, which reads it with a posted review's threads (watch.go);
//   - the 15-minute pass (pollPRStatesOf, poll.go: repositories without a live webhook, and a 6-hourly sweep of
//     the others): per repository one GraphQL request asks for the PRs that have a review not
//     posted yet or still running, created in the last 90 days, whose recorded state isn't merged or closed. A PR
//     already merged or closed isn't asked again: a reopened one comes back by the webhook, the watcher, or the
//     just-in-time check;
//   - just in time: opening a review refreshes its PR's state in the background when it is older than two minutes,
//     and posting a review reads it first and refuses a merged or closed pull request (submitReview).
//
// When a pull request merges or closes, the reviews still running for it stop (stopForClosedPR). Nothing is deleted:
// an unposted review waits, unpostable, and returns to "Waiting to post" when the pull request is reopened.

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// prClosed: the state is one a review can't be posted in.
func prClosed(state string) bool { return state == "merged" || state == "closed" }

// setPRState records the pull request's state ('open' | 'merged' | 'closed') and returns the state recorded before
// ("" when none). at is when it merged or closed (zero: now); a state recorded again keeps its first time, so
// closed_at stays when the PR closed (watchTargets follows only reviews submitted after it). Reopened is 'open',
// which clears both times. base is the branch it targets when the caller knows it ("" keeps the one recorded).
func setPRState(owner, name string, num int, state, base string, at time.Time) (prev string, err error) {
	if state != "open" && !prClosed(state) {
		return "", fmt.Errorf("unknown pull request state %q", state)
	}
	if at.IsZero() {
		at = time.Now()
	}
	err = dbScan(`WITH old AS (SELECT state FROM pull_requests WHERE repo = $1 AND number = $2)
		INSERT INTO pull_requests (repo, number, state, closed_at, merged_at, checked_at, base_ref)
		VALUES ($1, $2, $3::text, CASE WHEN $3::text IN ('merged', 'closed') THEN $4::timestamptz END,
		  CASE WHEN $3::text = 'merged' THEN $4::timestamptz END, now(), $5::text)
		ON CONFLICT (repo, number) DO UPDATE SET state = EXCLUDED.state, checked_at = now(),
		  base_ref = CASE WHEN EXCLUDED.base_ref <> '' THEN EXCLUDED.base_ref ELSE pull_requests.base_ref END,
		  closed_at = CASE WHEN EXCLUDED.state = pull_requests.state THEN coalesce(pull_requests.closed_at, EXCLUDED.closed_at) ELSE EXCLUDED.closed_at END,
		  merged_at = CASE WHEN EXCLUDED.state = pull_requests.state THEN coalesce(pull_requests.merged_at, EXCLUDED.merged_at) ELSE EXCLUDED.merged_at END
		RETURNING coalesce((SELECT state FROM old), '')`, []any{repoKey(owner, name), num, state, at, base}, &prev)
	return prev, err
}

// prStateNow applies a state read from GitHub (or a webhook): it records it, and when the pull request has just
// merged or closed, stops the reviews still running for it. A merge or close also settles what the pull request
// taught (mainbranch.go): learned when it merged into the main branch, dropped otherwise. base is the branch it
// targets, "" when the caller doesn't know.
func prStateNow(owner, name string, num int, state, base string, at time.Time) {
	prev, err := setPRState(owner, name, num, state, base, at)
	if err != nil {
		log.Printf("pull request state of %s/%s#%d: %v", owner, name, num, err)
		return
	}
	if prClosed(state) && !prClosed(prev) {
		stopForClosedPR(owner, name, num, state, at)
	}
	prLearnEffects(owner, name, num, state, prev)
}

// prStateRow is what is recorded about a pull request; State is "" when nothing is.
type prStateRow struct {
	State   string
	At      *time.Time // when it merged or closed; for an open one, when that was last read
	Checked time.Time
}

// prStateSQL is the state columns of pull_requests p, for joins: state, and its time.
const prStateSQL = `coalesce(p.state, ''), CASE p.state WHEN 'merged' THEN p.merged_at WHEN 'closed' THEN p.closed_at WHEN 'open' THEN p.checked_at END`

func loadPRState(owner, name string, num int) prStateRow {
	var r prStateRow
	var checked *time.Time
	err := dbScan(`SELECT `+prStateSQL+`, p.checked_at FROM pull_requests p WHERE p.repo = $1 AND p.number = $2`,
		[]any{repoKey(owner, name), num}, &r.State, &r.At, &checked)
	if err != nil && !noRows(err) {
		log.Printf("pull request state of %s/%s#%d: %v", owner, name, num, err)
	}
	if checked != nil {
		r.Checked = *checked
	}
	return r
}

// prStateFields is the state as the API serves it with a review.
func prStateFields(state string, at *time.Time) map[string]any {
	out := map[string]any{"pr_state": state, "pr_state_at": nil}
	if at != nil {
		out["pr_state_at"] = at.UTC().Format(time.RFC3339)
	}
	return out
}

// ---- stopping ----

// closedWord is how a reason names the state: "merged" or "closed".
func closedWord(state string) string {
	if state == "merged" {
		return "merged"
	}
	return "closed"
}

// stopForClosedPR stops the reviews of the PR still running (reviews only: chats and indexing aren't touched). A
// review started more than a minute after the PR closed was started on a closed PR on purpose, and keeps running.
func stopForClosedPR(owner, name string, num int, state string, at time.Time) {
	why := "Stopped: the pull request was " + closedWord(state)
	for _, rv := range runningReviewsOf(owner, name, num) {
		rv.mu.Lock()
		created := rv.created
		if created.IsZero() {
			created, _ = time.Parse(time.RFC3339, rv.CreatedAt)
		}
		rv.mu.Unlock()
		if !at.IsZero() && !created.IsZero() && created.After(at.Add(time.Minute)) {
			continue
		}
		if err := rv.stopWith(why); err == nil {
			log.Printf("review %s: %s", rv.ID, why)
		}
	}
}

// ---- posting ----

// prClosedErr refuses posting a review of a merged or closed pull request. It is a 409 to the API.
type prClosedErr struct{ state string }

func (e prClosedErr) Error() string {
	if e.state == "merged" {
		return "the pull request was merged, so this review can't be posted"
	}
	return "the pull request was closed; reopen it to post"
}

func (e prClosedErr) Unwrap() error { return codeErr{409, e.Error()} }

// checkPostable reads the pull request's state just before a post. When GitHub can't say, the recorded state
// decides.
func checkPostable(owner, name string, num int) error {
	state, err := readPRState(owner, name, num)
	if err != nil {
		log.Printf("pull request state of %s/%s#%d before posting: %v; using what was recorded", owner, name, num, err)
		state = loadPRState(owner, name, num).State
	}
	if prClosed(state) {
		return prClosedErr{state}
	}
	return nil
}

// readPRState asks GitHub for one pull request's state now and applies it.
func readPRState(owner, name string, num int) (string, error) {
	got, err := fetchPRStates(owner, name, []int{num})
	if err != nil {
		return "", err
	}
	s, ok := got[num]
	if !ok {
		return "", fmt.Errorf("GitHub has no pull request #%d in %s/%s (deleted, or prism's GitHub App can't see it)", num, owner, name)
	}
	state, at := s.parse()
	prStateNow(owner, name, num, state, s.BaseRefName, at)
	return state, nil
}

// ---- just in time: a review page ----

const prStateFresh = 2 * time.Minute

// prStateRefresh refreshes the PR's state in the background when it is older than prStateFresh. A variable so tests
// don't start background reads (which would outlive the test's database).
var prStateRefresh = refreshPRStateIfStale

var refreshing sync.Map // "repo#num" -> struct{}: one background read per PR at a time

func refreshPRStateIfStale(owner, name string, num int, cur prStateRow) {
	if cur.State == "merged" || time.Since(cur.Checked) < prStateFresh { // a merged PR can't reopen
		return
	}
	key := fmt.Sprintf("%s#%d", repoKey(owner, name), num)
	if _, busy := refreshing.LoadOrStore(key, struct{}{}); busy {
		return
	}
	go func() {
		defer refreshing.Delete(key)
		if _, err := readPRState(owner, name, num); err != nil {
			log.Printf("pull request state of %s/%s#%d: %v", owner, name, num, err)
		}
	}()
}

// ---- the poll ----

// ghPRState is a pull request's state as GitHub's GraphQL API gives it.
type ghPRState struct {
	State       string `json:"state"` // OPEN | CLOSED | MERGED
	MergedAt    string `json:"mergedAt"`
	ClosedAt    string `json:"closedAt"`
	BaseRefName string `json:"baseRefName"` // the branch it targets
}

// parse is the state as prism records it, and when it merged or closed.
func (s ghPRState) parse() (string, time.Time) {
	switch strings.ToUpper(s.State) {
	case "MERGED":
		t, _ := time.Parse(time.RFC3339, s.MergedAt)
		return "merged", t
	case "CLOSED":
		t, _ := time.Parse(time.RFC3339, s.ClosedAt)
		return "closed", t
	}
	return "open", time.Time{}
}

// restPRState is the state of a pull request read from the REST API (state open | closed, and merged).
func restPRState(pr *ghPR) (string, time.Time) {
	switch {
	case pr == nil || pr.State == "":
		return "", time.Time{}
	case pr.Merged || pr.MergedAt != "":
		t, _ := time.Parse(time.RFC3339, pr.MergedAt)
		return "merged", t
	case pr.State == "closed":
		t, _ := time.Parse(time.RFC3339, pr.ClosedAt)
		return "closed", t
	}
	return "open", time.Time{}
}

const prStateChunk = 50 // pull requests per GraphQL request

// prStatesQuery asks for the pull requests' states in one request, one alias each (pr123: pullRequest(number:123)).
func prStatesQuery(nums []int) string {
	var b strings.Builder
	b.WriteString(`query($owner:String!,$name:String!){repository(owner:$owner,name:$name){`)
	for _, n := range nums {
		fmt.Fprintf(&b, "pr%d:pullRequest(number:%d){state mergedAt closedAt baseRefName} ", n, n)
	}
	b.WriteString("}}")
	return b.String()
}

// fetchPRStates asks GitHub for the states of up to prStateChunk pull requests of one repository, in one GraphQL
// request. A pull request GitHub can't find (deleted, or prism's GitHub App can't see it) is missing from the answer; the
// others still come back. A variable so tests never reach GitHub.
var fetchPRStates = func(owner, name string, nums []int) (map[int]ghPRState, error) {
	var res struct {
		Data struct {
			Repository map[string]*ghPRState `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := newGH().do("POST", "graphql", map[string]any{"query": prStatesQuery(nums), "variables": map[string]any{"owner": owner, "name": name}}, &res); err != nil {
		return nil, err
	}
	if res.Data.Repository == nil { // the repository itself is gone, or GitHub refused the query
		msg := "no repository in GitHub's answer"
		if len(res.Errors) > 0 {
			msg = res.Errors[0].Message
		}
		return nil, errors.New("GitHub GraphQL: " + msg)
	}
	out := map[int]ghPRState{}
	for _, n := range nums {
		if s := res.Data.Repository[fmt.Sprintf("pr%d", n)]; s != nil && s.State != "" {
			out[n] = *s
		}
	}
	return out, nil
}

// prPollTarget is one repository's pull requests the poll asks about.
type prPollTarget struct {
	Owner, Name string
	Nums        []int
}

const prPollDays = 90

// prPollTargets: by repository, the PRs with a review not posted yet (finished, nobody posted or settled it) or
// still running, created in the last 90 days, whose recorded state isn't merged or closed. Eval replays are left
// out: they are never posted.
func prPollTargets() []prPollTarget {
	out := []prPollTarget{}
	last := ""
	err := dbRows(`SELECT r.repo, min(r.card->'pr'->>'owner'), min(r.card->'pr'->>'repo'), r.number
		FROM reviews r LEFT JOIN pull_requests p ON p.repo = r.repo AND p.number = r.number
		WHERE NOT r.replay AND r.created_at >= $1
		  AND (r.status = 'running' OR (r.status = 'done' AND NOT r.submitted))
		  AND NOT `+closedSQL+`
		GROUP BY r.repo, r.number ORDER BY r.repo COLLATE "C", r.number`, []any{time.Now().AddDate(0, 0, -prPollDays)}, func(r pgx.Rows) error {
		var repo, o, n string
		var num int
		if err := r.Scan(&repo, &o, &n, &num); err != nil {
			return err
		}
		if len(out) == 0 || repo != last { // the rows come grouped by repository, in byte order
			out = append(out, prPollTarget{Owner: o, Name: n})
			last = repo
		}
		out[len(out)-1].Nums = append(out[len(out)-1].Nums, num)
		return nil
	})
	if err != nil {
		log.Printf("pull requests to check: %v", err)
	}
	return out
}

var missingPRs = newRecent[string, struct{}](2000) // logged once each

// pollPRStatesOf: one request per repository (per 50 pull requests).
func pollPRStatesOf(t prPollTarget) {
	for i := 0; i < len(t.Nums); i += prStateChunk {
		chunk := t.Nums[i:min(i+prStateChunk, len(t.Nums))]
		got, err := fetchPRStates(t.Owner, t.Name, chunk)
		if err != nil {
			log.Printf("pull request states of %s/%s: %v", t.Owner, t.Name, err)
			return // the next pass tries again
		}
		for _, num := range chunk {
			s, ok := got[num]
			if !ok {
				if missingPRs.put(fmt.Sprintf("%s#%d", repoKey(t.Owner, t.Name), num), struct{}{}) {
					log.Printf("pull request %s/%s#%d: GitHub doesn't have it (deleted, or prism's GitHub App can't see it); its state stays unknown", t.Owner, t.Name, num)
				}
				continue
			}
			state, at := s.parse()
			prStateNow(t.Owner, t.Name, num, state, s.BaseRefName, at)
		}
	}
}

// ---- webhooks and comments ----

// hookPRState records the state a pull_request webhook carries (opened, closed or reopened).
func hookPRState(owner, name string, h ghHook) {
	pr := h.PullRequest
	switch h.Action {
	case "opened", "reopened":
		prStateNow(owner, name, pr.Number, "open", pr.Base.Ref, time.Time{})
	case "closed":
		if pr.Merged {
			t, _ := time.Parse(time.RFC3339, pr.MergedAt)
			prStateNow(owner, name, pr.Number, "merged", pr.Base.Ref, t)
		} else {
			t, _ := time.Parse(time.RFC3339, pr.ClosedAt)
			prStateNow(owner, name, pr.Number, "closed", pr.Base.Ref, t)
		}
	}
}

// reviewedPR: prism has a review of the pull request.
func reviewedPR(owner, name string, num int) bool {
	var ok bool
	dbScan(`SELECT EXISTS (SELECT 1 FROM reviews WHERE repo = $1 AND number = $2)`, []any{repoKey(owner, name), num}, &ok)
	return ok
}

// commentPRState is the pull request's state when a comment on it arrives. payload is the issue's state in the
// webhook (open | closed, "" when absent): open is believed as it is; closed is told apart (merged or closed) by
// what was recorded, else by GitHub.
func commentPRState(owner, name string, num int, payload string) string {
	rec := loadPRState(owner, name, num).State
	switch payload {
	case "open":
		if prClosed(rec) { // reopened, and nothing said so yet
			prStateNow(owner, name, num, "open", "", time.Time{})
		}
		return "open"
	case "closed":
		if prClosed(rec) {
			return rec
		}
		if s, err := readPRState(owner, name, num); err == nil && s != "" {
			return s
		}
		return "closed"
	}
	return rec
}

// mentionPRState is the state a mention is answered in: the pull request as just read (recorded too), else what was
// recorded.
func mentionPRState(j mentionJob, pr *ghPR) string {
	if s, at := restPRState(pr); s != "" {
		prStateNow(j.Owner, j.Name, j.Num, s, pr.Base.Ref, at)
		return s
	}
	return loadPRState(j.Owner, j.Name, j.Num).State
}

// closedReply is prism's answer to a request it won't act on because the pull request is merged or closed.
func closedReply(state, what string) string {
	if state == "merged" {
		return fmt.Sprintf("This pull request was merged, so prism won't %s.", what)
	}
	return fmt.Sprintf("This pull request is closed, so prism won't %s. Reopen it and ask again.", what)
}
