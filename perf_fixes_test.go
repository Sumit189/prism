package main

// One test per performance fix (perf_load_test.go measures them at size): the hot paths' queries can use their
// indexes, the answers are the same, and the work skipped is really skipped.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// plansOf runs f with every statement recorded, then explains each one with sequential scans priced out, so a plan
// shows the index a query can use even on a test's few rows. It returns the plans, one text per statement. Each setup
// statement runs first in the explain's transaction, which is rolled back (e.g. dropping an index a test's few rows
// make look cheaper than the one the query has at size).
func plansOf(t *testing.T, f func(), setup ...string) []string {
	t.Helper()
	cfg := pool().Config()
	tr := &sqlTrace{on: true}
	cfg.ConnConfig.Tracer = tr
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	old := dbPool.Swap(p)
	f()
	dbPool.Swap(old)
	p.Close()
	ctx := context.Background()
	var out []string
	for _, c := range tr.calls {
		if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(c.sql)), "SELECT") && !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(c.sql)), "WITH") {
			continue
		}
		tx, err := pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range append([]string{"SET LOCAL enable_seqscan = off"}, setup...) {
			if _, err := tx.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+c.sql, c.args...)
		if err != nil {
			tx.Rollback(ctx)
			t.Fatalf("explain %q: %v", c.sql, err)
		}
		var lines []string
		for rows.Next() {
			var l string
			rows.Scan(&l)
			lines = append(lines, l)
		}
		rows.Close()
		tx.Rollback(ctx)
		out = append(out, strings.Join(strings.Fields(c.sql), " ")+"\n"+strings.Join(lines, "\n"))
	}
	return out
}

// planWith is the plan, among plans, of the statement holding sql.
func planWith(t *testing.T, plans []string, sql string) string {
	t.Helper()
	for _, p := range plans {
		if strings.Contains(p, sql) {
			return p
		}
	}
	t.Fatalf("no statement with %q among:\n%s", sql, strings.Join(plans, "\n\n"))
	return ""
}

// The banner's count of work that needs attention or waits (every /api/me of an admin) reads only those rows,
// through work_problems, however many finished rows the 30 days of webhook deliveries leave.
func TestPerfProblemsCountIndexed(t *testing.T) {
	testHome(t)
	for i, st := range []string{"needs_attention", "paused", "retrying", "done", "done", "queued"} {
		if err := dbExec(`INSERT INTO work (id, kind, target, status) VALUES ($1, 'webhook', $1, $2)`, fmt.Sprint("webhook:", i), st); err != nil {
			t.Fatal(err)
		}
	}
	var got map[string]any
	plans := plansOf(t, func() { got = problemsBrief(true) })
	if got["attention"] != 1 || got["waiting"] != 2 {
		t.Fatalf("counts: %v", got)
	}
	if p := planWith(t, plans, "FROM work"); !strings.Contains(p, "work_problems") {
		t.Fatalf("the count doesn't use work_problems:\n%s", p)
	}
}

// The license's active authors (the admin banner on every /api/me in the public build) come from reviews_authors,
// with bots flagged in a review's doc left out as before; a company build, which never warns, doesn't count at all.
func TestPerfLicenseAuthorsIndexed(t *testing.T) {
	testHome(t)
	asPublic(t)
	if err := updateSettings(func(s *Settings) { s.Repos = append(s.Repos, RepoCfg{Repo: "acme/api"}) }); err != nil {
		t.Fatal(err)
	}
	for i, a := range []string{"alice", "Alice", "bob", "dependabot", ""} {
		rv := &Review{ID: fmt.Sprint("lic-", i), Status: "done", CreatedAt: time.Now().Format(time.RFC3339),
			PR: PRInfo{Owner: "acme", Repo: "api", Number: i + 1, Author: a, AuthorBot: a == "dependabot"}}
		rv.save()
	}
	var u licenseUsage
	plans := plansOf(t, func() {
		var err error
		if u, err = licenseUsageNow(); err != nil {
			t.Fatal(err)
		}
	}, "DROP INDEX reviews_pr", "DROP INDEX reviews_repo_newest", "DROP INDEX reviews_newest") // on a few rows (or a reused schema's stale statistics) these look cheaper; at size reviews_authors is chosen
	if u.Authors != 2 {
		t.Fatalf("active authors: %d, want alice and bob", u.Authors)
	}
	if p := planWith(t, plans, "DISTINCT lower(author)"); !strings.Contains(p, "reviews_authors") || strings.Contains(p, "Filter: ((author") {
		t.Fatalf("the count doesn't use reviews_authors, or reads the doc:\n%s", p)
	}
	asLicensee(t, "Acme")
	before := dbQueries.Load()
	if ws := licenseWarningsNow(); len(ws) != 0 || dbQueries.Load() != before {
		t.Fatalf("a company build counted (%d queries) or warned: %v", dbQueries.Load()-before, ws)
	}
}

// The watcher's and the pull request poll's rounds read their window of reviews through reviews_watch and
// reviews_unposted, and find the same pull requests.
func TestPerfWatchAndPollTargetsIndexed(t *testing.T) {
	testHome(t)
	now := time.Now()
	mk := func(id string, num int, status string, submitted bool) {
		rv := &Review{ID: id, Status: status, CreatedAt: now.Format(time.RFC3339), created: now, PR: PRInfo{Owner: "Acme", Repo: "Api", Number: num}}
		if submitted {
			rv.Submitted = &Submitted{At: now.Format(time.RFC3339)}
		}
		rv.save()
	}
	mk("w1", 1, "done", true)
	mk("w2", 2, "done", false)
	mk("w3", 3, "running", false)
	var w []watchTarget
	var p []prPollTarget
	// On three rows the planner's choice is a toss-up: give it a table where the partial indexes clearly win.
	plans := plansOf(t, func() { w, p = watchTargets(), prPollTargets() },
		`INSERT INTO reviews (id, repo, number, status, created_at, replay, card, doc)
			SELECT 'fill' || g, 'acme/api', g, 'done', now(), true, '{}', '{}' FROM generate_series(1, 3000) g`,
		"ANALYZE reviews")
	if len(w) != 1 || w[0].Num != 1 || w[0].Owner != "Acme" {
		t.Fatalf("watch targets: %+v", w)
	}
	if len(p) != 1 || fmt.Sprint(p[0].Nums) != "[2 3]" {
		t.Fatalf("poll targets: %+v", p)
	}
	if pl := planWith(t, plans, "DISTINCT ON (r.repo, r.number)"); !strings.Contains(pl, "reviews_watch") {
		t.Fatalf("watch targets don't use reviews_watch:\n%s", pl)
	}
	if pl := planWith(t, plans, "GROUP BY r.repo, r.number"); !strings.Contains(pl, "reviews_unposted") {
		t.Fatalf("poll targets don't use reviews_unposted:\n%s", pl)
	}
}

// Insights' aggregate is computed once per change: a second read sends only the mark query, a new decision is in
// the next answer, and so is a decision leaving the 90 days.
func TestPerfStatsCached(t *testing.T) {
	testHome(t)
	now := time.Now()
	d := func(fp, outcome string, at time.Time) Decision {
		return Decision{At: at.Format(time.RFC3339), Repo: "Acme/Api", ReviewID: "r1", Fingerprint: fp, Category: "bug", Outcome: outcome}
	}
	edge := now.AddDate(0, 0, -decisionWindowDays).Add(3500 * time.Millisecond) // inside the window for a few seconds
	if err := appendDecisions("Acme/Api", d("a", "posted", now), d("b", "skipped", now), d("old", "posted", edge)); err != nil {
		t.Fatal(err)
	}
	first, err := allRepoStats()
	if err != nil || first.Decisions != 3 {
		t.Fatalf("first: %+v %v", first, err)
	}
	before := dbQueries.Load()
	again, _ := allRepoStats()
	if n := dbQueries.Load() - before; n != 1 || again.Decisions != 3 {
		t.Fatalf("the second read sent %d queries (want the mark only) and counted %d", n, again.Decisions)
	}
	if err := appendDecisions("Acme/Api", d("c", "dismissed", now)); err != nil {
		t.Fatal(err)
	}
	if s, _ := allRepoStats(); s.Decisions != 4 || s.Total.Dismissed != 1 {
		t.Fatalf("after a new decision: %+v", s.Total)
	}
	if s, _ := repoStats("acme/api"); s.Decisions != 4 {
		t.Fatalf("one repository: %+v", s)
	}
	time.Sleep(time.Until(edge.Truncate(time.Second).AddDate(0, 0, decisionWindowDays).Add(200 * time.Millisecond))) // the old decision leaves the window
	if s, _ := allRepoStats(); s.Decisions != 3 {
		t.Fatalf("a decision that left the window is still counted: %d", s.Decisions)
	}
}

// The learnings list names each repository as its newest review spells it, with one step down the
// (repo, created_at) index per repository rather than a sort of every review.
func TestPerfLearningReposNewestSpelling(t *testing.T) {
	testHome(t)
	now := time.Now()
	for i, o := range []string{"acme", "ACME", "Acme"} { // newest last
		at := now.Add(time.Duration(i) * time.Minute)
		rv := &Review{ID: fmt.Sprint("lr-", i), Status: "done", CreatedAt: at.Format(time.RFC3339), created: at, PR: PRInfo{Owner: o, Repo: "Api", Number: i + 1}}
		rv.save()
	}
	rv := &Review{ID: "lr-x", Status: "done", CreatedAt: now.Format(time.RFC3339), created: now, PR: PRInfo{Owner: "zeta", Repo: "Web", Number: 1}}
	rv.save()
	var got []repoLearnings
	plans := plansOf(t, func() { got = learningRepos() })
	if len(got) != 2 || got[0].Repo != "Acme/Api" || got[1].Repo != "zeta/Web" {
		t.Fatalf("learning repos: %+v", got)
	}
	if p := planWith(t, plans, "WITH RECURSIVE"); !strings.Contains(p, "reviews_repo_newest") {
		t.Fatalf("the list doesn't step down reviews_repo_newest:\n%s", p)
	}
}

// Every review of a pull request is read in three statements however many there are (it was two per review),
// oldest first, each with its feed, and a review already in memory stays the one in memory.
func TestPerfReviewsOfPRBatched(t *testing.T) {
	testHome(t)
	now := time.Now()
	for i := range 6 {
		at := now.Add(time.Duration(i) * time.Minute)
		rv := &Review{ID: fmt.Sprint("pr-", i), Status: "done", CreatedAt: at.Format(time.RFC3339), created: at, PR: PRInfo{Owner: "acme", Repo: "api", Number: 7},
			Findings: []*Finding{{ID: "f1", Title: "A finding", Body: "Body"}}}
		for k := range i + 1 {
			rv.emit(Event{Phase: "review", Activity: fmt.Sprint("step ", k)})
		}
		rv.save()
	}
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	live := getReview("pr-2")
	before := dbQueries.Load()
	got := reviewsOfPR("acme", "api", 7)
	if n := dbQueries.Load() - before; n > 3 {
		t.Fatalf("%d queries for 6 reviews", n)
	}
	if len(got) != 6 || got[2] != live {
		t.Fatalf("reviews: %d, the one in memory kept: %v", len(got), got[2] == live)
	}
	for i, rv := range got {
		if rv.ID != fmt.Sprint("pr-", i) || len(rv.events) != i+1 || rv.evSaved != i+1 || rv.created.IsZero() || rv.Findings[0].Comment == "" {
			t.Fatalf("review %d: %s, %d events (%d saved), created %v, comment %q", i, rv.ID, len(rv.events), rv.evSaved, rv.created, rv.Findings[0].Comment)
		}
	}
	if len(got[0].events) > 0 && got[0].events[0].Activity != "step 0" {
		t.Fatalf("events out of order: %+v", got[0].events)
	}
}

// A comment on a pull request prism never asked a lesson about is passed on without waiting for askLock, which
// posting a question holds while it talks to GitHub; one on a pull request with a question still waits its turn.
func TestPerfAskCommentSkipsLock(t *testing.T) {
	testHome(t)
	askLock("acme", "api", 7).Lock()
	locked := true
	defer func() {
		if locked {
			askLock("acme", "api", 7).Unlock()
		}
	}()
	done := make(chan bool, 1)
	go func() {
		ok, _, _ := handleAskComment("acme", "api", 7, kindIssueComment, askGHComment{ID: 1, Body: "looks good"})
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a comment on a pull request without questions was taken for an answer")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a comment on a pull request without questions waited for askLock")
	}
	if err := dbExec(`INSERT INTO lesson_asks (held_id, repo, number, state, body) VALUES (1, 'acme/api', 7, 'posting', '{}')`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	returned := make(chan struct{})
	go func() {
		defer wg.Done()
		handleAskComment("acme", "api", 7, kindIssueComment, askGHComment{ID: 2, Body: "looks good"})
		close(returned)
	}()
	select {
	case <-returned:
		t.Fatal("a comment on a pull request with a question didn't wait for askLock")
	case <-time.After(200 * time.Millisecond):
	}
	askLock("acme", "api", 7).Unlock()
	locked = false
	wg.Wait()
}

// The chat dock draws only the new messages when nothing else changed (chatTail), and the whole log otherwise.
func TestUIChatDrawsOnlyNewMessages(t *testing.T) {
	js := readUI(t, "app.js")
	runNode(t, uiLines(t, js, "const chatTail = (drawn, now) =>", "const chatTail = (drawn, now) =>")+`
const eq = (a, b, what) => { if (a !== b) { console.error(what, a, '!=', b); process.exit(1); } };
eq(chatTail(['c|false', '1', '2'], ['c|false', '1', '2', '3', '4']), 2, 'two new at the end');
eq(chatTail(['c|false', '1', '2'], ['c|false', '1', '2x', '3']), -1, 'a message changed');
eq(chatTail(['c|false', '1', '2'], ['d|true', '1', '2', '3']), -1, 'older messages paged in');
eq(chatTail(['c|false', '1', '2'], ['c|false', '1', '2']), -1, 'nothing new');
eq(chatTail(['c|false'], ['c|false', '1']), -1, 'the first message replaces the empty state');
eq(chatTail([], ['c|false', '1']), -1, 'nothing drawn yet');
`)
}
