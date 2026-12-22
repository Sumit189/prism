package main

// Edits and deletions without a webhook (ev-repo-poll). Polling finds them the way a webhook would deliver them and
// hands each to the same event router (routeEvent, polled): the handlers behave the same whichever way it came.
//
//   - Edits: GitHub's since= lists of a repository's comments (its conversations' and its review threads') return
//     every comment updated after the repository's cursor (change_poll). One edited after it was written (updated_at
//     later than created_at) goes through the router as "edited", keyed like a webhook's edit by its updated_at, so
//     the webhook delivering it too, a redelivery or the next poll acts once. The sender is the comment's author;
//     for one of prism's comments GitHub is asked who edited it (GraphQL editor), so prism's own edits never trigger
//     it and a person's edit of prism's comment is theirs.
//   - Deletions: the comments of each pull request prism follows (watchTargets: reviewed in the last 30 days, not
//     closed) are listed in full, with conditional requests (nothing changed costs nothing), and compared with the
//     list the poll kept last time (poll_comments). One no longer there was deleted: it goes through the router as
//     "deleted" with no sender (GitHub doesn't say who), which the handlers take as a person, never as prism.
//   - It runs in the watcher's pass (poll.go pollRepo): every 15 minutes for a repository without a live webhook,
//     and in the 6-hourly safety sweep of one with a webhook (GitHub doesn't redeliver failed deliveries by itself).
//   - Failures go through recovery.go as "poll" work: GitHub's rate limit pauses every poll (pollPaused), another
//     failure is retried by the policy. The cursor moves only after a read that worked, so nothing is skipped.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// polledGHComment is a comment as GitHub's REST lists return it: the same object a webhook's payload carries.
type polledGHComment struct {
	ID        int64      `json:"id"`
	NodeID    string     `json:"node_id"`
	User      ghHookUser `json:"user"`
	CreatedAt string     `json:"created_at"`
	UpdatedAt string     `json:"updated_at"`
	HTMLURL   string     `json:"html_url"`
	PRURL     string     `json:"pull_request_url"` // review comments
	InReplyTo int64      `json:"in_reply_to_id"`
	raw       json.RawMessage
}

// commentSorts are the two kinds of pull request comment: the event a webhook names it by, and its REST paths.
var commentSorts = []struct{ kind, event, repoPath, prPath string }{
	{kindIssueComment, "issue_comment", "issues/comments", "issues/%d/comments"},
	{kindReviewComment, "pull_request_review_comment", "pulls/comments", "pulls/%d/comments"},
}

// listComments reads every page of a REST list of comments (100 a page, until a short one). changed is false when
// every page was unchanged since the last read (304s, which cost no rate limit).
func listComments(path string) (out []polledGHComment, changed bool, err error) {
	gh := newGH()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; ; page++ {
		p := fmt.Sprintf("%s%sper_page=100&page=%d", path, sep, page)
		var raws []json.RawMessage
		ch, err := gh.getCond(p, &raws)
		if err != nil {
			return nil, false, err
		}
		changed = changed || ch
		for _, raw := range raws {
			var c polledGHComment
			if json.Unmarshal(raw, &c) == nil && c.ID != 0 {
				c.raw = raw
				out = append(out, c)
			}
		}
		if len(raws) < 100 {
			return out, changed, nil
		}
	}
}

var prNumberRe = regexp.MustCompile(`/pulls?/(\d+)`)

// prNumberOf is the pull request a listed comment is on; 0 for a comment on a plain issue.
func prNumberOf(c polledGHComment) int {
	for _, u := range []string{c.HTMLURL, c.PRURL} {
		if m := prNumberRe.FindStringSubmatch(u); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	return 0
}

// polledHook builds the webhook payload of what the poll found, so the router reads it as a delivery.
func polledHook(full, event, action string, num int, comment any, sender ghHookUser) (ghHook, error) {
	payload := map[string]any{"action": action, "repository": map[string]any{"full_name": full}, "comment": comment, "sender": sender}
	if event == "issue_comment" {
		payload["issue"] = map[string]any{"number": num, "pull_request": map[string]any{"url": "polled"}}
	} else {
		payload["pull_request"] = map[string]any{"number": num}
	}
	b, _ := json.Marshal(payload)
	var h ghHook
	return h, json.Unmarshal(b, &h)
}

// routePolled hands what the poll found to the router: a variable so tests can see what it hands on.
var routePolled = func(event string, h ghHook) (int, string) { return routeEvent(event, h, true) }

// commentEditors asks GitHub who last edited each comment (GraphQL node ids): login by node id, "" when unknown.
// A variable so tests can stand in for GitHub's GraphQL.
var commentEditors = func(owner string, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for i := 0; i < len(ids); i += 100 { // GitHub takes 100 ids a request
		var res struct {
			Nodes []*struct {
				ID     string `json:"id"`
				Editor *struct {
					Login string `json:"login"`
				} `json:"editor"`
			} `json:"nodes"`
		}
		err := (&GH{app: true, owner: owner}).graphql(`query($ids:[ID!]!){nodes(ids:$ids){... on IssueComment{id editor{login}} ... on PullRequestReviewComment{id editor{login}}}}`,
			map[string]any{"ids": ids[i:min(i+100, len(ids))]}, &res)
		if err != nil {
			return nil, err
		}
		for _, n := range res.Nodes {
			if n != nil && n.Editor != nil {
				out[n.ID] = n.Editor.Login
			}
		}
	}
	return out, nil
}

// changeCursor is the repository's edit poll cursor; false when it has none yet.
func changeCursor(key string) (time.Time, bool) {
	var at time.Time
	if err := dbScan(`SELECT cursor_at FROM change_poll WHERE repo = $1`, []any{key}, &at); err != nil {
		return time.Time{}, false
	}
	return at, true
}

func saveChangeCursor(key string, at time.Time) error {
	return dbExec(`INSERT INTO change_poll (repo, cursor_at) VALUES ($1, $2)
		ON CONFLICT (repo) DO UPDATE SET cursor_at = GREATEST(change_poll.cursor_at, EXCLUDED.cursor_at)`, key, at)
}

// pollChangesOf is the watcher's pass's look for edits and deletions in one repository; its failure is work for
// recovery.go.
func pollChangesOf(owner, name string) {
	workEnded("poll", repoKey(owner, name), "Look for edited and deleted comments on "+owner+"/"+name, pollChanges(owner, name))
}

// retryPoll runs a failed look again (recovery.go's workers).
func retryPoll(w Work) error {
	o, n, _ := strings.Cut(w.Target, "/")
	return pollChanges(o, n)
}

// pollChanges looks for comments edited and deleted in a listed repository since the last look.
func pollChanges(owner, name string) error {
	c, ok := repoConfig(owner, name)
	if !ok || repoStopped(c) != "" {
		return nil
	}
	if paused, _ := pollPaused(); paused {
		return nil // the next pass looks: the cursor stays
	}
	if err := pollEdits(c); err != nil {
		return err
	}
	return pollDeletions(c)
}

// pollEdits hands on the comments edited since the cursor, and moves it.
func pollEdits(c RepoCfg) error {
	owner, name := c.repoOwner(), c.repoName()
	key := repoKey(owner, name)
	now := pollClock()
	cur, has := changeCursor(key)
	if !has { // the first look: from now on, never edits from before prism looked
		return saveChangeCursor(key, now)
	}
	lower := cur
	if floor := now.Add(-mentionLookback); floor.After(lower) {
		lower = floor
	}
	since := url.QueryEscape(lower.UTC().Format(time.RFC3339))
	me := prismLogin()
	type edit struct {
		event string
		num   int
		c     polledGHComment
	}
	var edits []edit
	var mine []string // node ids of prism's comments that were edited: who edited them is asked
	for _, s := range commentSorts {
		cs, _, err := listComments(fmt.Sprintf("repos/%s/%s/%s?since=%s&sort=updated&direction=asc", owner, name, s.repoPath, since))
		if err != nil {
			return err
		}
		for _, cm := range cs {
			up, err1 := time.Parse(time.RFC3339, cm.UpdatedAt)
			made, err2 := time.Parse(time.RFC3339, cm.CreatedAt)
			num := prNumberOf(cm)
			if err1 != nil || err2 != nil || !up.After(made) || !up.After(lower) || num == 0 {
				continue // never edited, edited before the cursor, or not on a pull request
			}
			if handledOnce(s.kind, strconv.FormatInt(cm.ID, 10), cm.UpdatedAt) {
				continue // acted on already (the webhook, or an earlier look)
			}
			edits = append(edits, edit{s.event, num, cm})
			if me != "" && sameLogin(cm.User.Login, me) && cm.NodeID != "" {
				mine = append(mine, cm.NodeID)
			}
		}
	}
	editors := map[string]string{}
	if len(mine) > 0 {
		var err error
		if editors, err = commentEditors(owner, mine); err != nil {
			return err // the cursor stays: read again next time
		}
	}
	var failed error
	for _, e := range edits {
		sender := e.c.User // GitHub's lists don't say who edited: the author, as for a webhook's own payload
		if login, ok := editors[e.c.NodeID]; ok && login != "" {
			sender = ghHookUser{Login: login}
		}
		h, err := polledHook(c.Repo, e.event, "edited", e.num, e.c.raw, sender)
		if err != nil {
			continue
		}
		if code, msg := routePolled(e.event, h); code >= 500 {
			failed = errors.New(msg) // the cursor stays: the next look hands it on again
		}
	}
	if failed != nil {
		return failed
	}
	return saveChangeCursor(key, now.Add(-mentionOverlap))
}

// knownComment is a comment the poll listed last time on a pull request it follows.
type knownComment struct {
	author  string
	replyTo int64
}

// pollDeletions compares the comments of the pull requests prism follows with what the poll listed last time, and
// hands on the ones that are gone as deletions.
func pollDeletions(c RepoCfg) error {
	owner, name := c.repoOwner(), c.repoName()
	key := repoKey(owner, name)
	nums := []int{}
	for _, t := range watchTargets() {
		if repoKey(t.Owner, t.Name) == key {
			nums = append(nums, t.Num)
		}
	}
	// pull requests no longer followed (closed, or reviewed too long ago) are forgotten
	if err := dbExec(`DELETE FROM poll_comments WHERE repo = $1 AND NOT (number = ANY($2))`, key, nums); err != nil {
		return err
	}
	for _, num := range nums {
		for _, s := range commentSorts {
			if paused, _ := pollPaused(); paused {
				return nil
			}
			path := fmt.Sprintf("repos/%s/%s/"+s.prPath, owner, name, num)
			cs, changed, err := listComments(path)
			if err != nil {
				return err
			}
			if !changed {
				continue
			}
			if err := comparePolled(c, num, s.kind, s.event, cs); err != nil {
				newGH().forgetCond(path + "?per_page=100&page=1") // read in full again next time
				return err
			}
		}
	}
	return nil
}

// comparePolled hands on, as deletions, the comments listed last time on the pull request that GitHub no longer
// lists, and keeps the new list.
func comparePolled(c RepoCfg, num int, kind, event string, cs []polledGHComment) error {
	key := strings.ToLower(c.Repo)
	known := map[int64]knownComment{}
	err := dbRows(`SELECT id, author, reply_to FROM poll_comments WHERE repo = $1 AND number = $2 AND kind = $3`, []any{key, num, kind}, func(r pgx.Rows) error {
		var id int64
		var k knownComment
		if err := r.Scan(&id, &k.author, &k.replyTo); err != nil {
			return err
		}
		known[id] = k
		return nil
	})
	if err != nil {
		return err
	}
	now := map[int64]bool{}
	for _, cm := range cs {
		now[cm.ID] = true
		if _, ok := known[cm.ID]; !ok {
			if err := dbExec(`INSERT INTO poll_comments (repo, number, kind, id, author, reply_to) VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (kind, id) DO UPDATE SET repo = EXCLUDED.repo, number = EXCLUDED.number`, key, num, kind, cm.ID, cm.User.Login, cm.InReplyTo); err != nil {
				return err
			}
		}
	}
	var failed error
	for id, k := range known {
		if now[id] {
			continue
		}
		comment := map[string]any{"id": id, "user": map[string]any{"login": k.author}}
		if k.replyTo != 0 {
			comment["in_reply_to_id"] = k.replyTo
		}
		h, err := polledHook(c.Repo, event, "deleted", num, comment, ghHookUser{}) // GitHub doesn't say who deleted it
		if err != nil {
			continue
		}
		if code, msg := routePolled(event, h); code >= 500 {
			failed = errors.New(msg) // kept: the next look hands it on again
			continue
		}
		if err := dbExec(`DELETE FROM poll_comments WHERE kind = $1 AND id = $2`, kind, id); err != nil {
			return err
		}
	}
	return failed
}
