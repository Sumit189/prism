package main

// The perf seeder and the query plans, for a database of realistic size. Both skip unless PRISM_PERF_DATABASE_URL
// names a database they may fill (an empty one: they never drop anything):
//
//	PRISM_PERF_DATABASE_URL=postgres://…/prism_perf_x go test -run TestPerfSeed -count=1 .     # 10,000 reviews, 30 repos
//	PRISM_PERF_DATABASE_URL=postgres://…/prism_perf_x go test -run TestPerfExplain -count=1 -v .
//
// The seed is deterministic: reviews, pull request states, decisions, and long histories (a review chat, the
// learnings and map chats, a failed review's progress feed) for paging through.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func perfDB(t *testing.T) {
	u := os.Getenv("PRISM_PERF_DATABASE_URL")
	if u == "" {
		t.Skip("PRISM_PERF_DATABASE_URL is not set")
	}
	old := pool()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := openDB(ctx, u); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbPool.Swap(old).Close() })
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
}

func TestPerfSeed(t *testing.T) {
	perfDB(t)
	const reviews, repos = 10000, 30
	var n int
	dbScan(`SELECT count(*) FROM reviews`, nil, &n)
	if n > 0 {
		t.Fatalf("the database already has %d reviews", n)
	}
	t.Setenv("PRISM_HOME", t.TempDir())
	if err := updateSettings(func(s *Settings) {
		s.Owner = Owner{Email: "perf@prism.test", Name: "Perf"}
		s.Members = append(s.Members, Member{Email: "perf@prism.test", Role: "admin", Source: "invited"})
		s.SetupDone = time.Now().Format(time.RFC3339)
	}); err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	start := time.Now()
	ctx := context.Background()
	for i := range reviews {
		// spread over about 140 days: newest every few minutes, older ones further apart
		rv := seedReview(i, repos, base, true)
		rv.created = base.Add(-time.Duration(i*i/8+i*7) * time.Second)
		rv.CreatedAt = rv.created.Format(time.RFC3339)
		if rv.Submitted != nil {
			rv.Submitted.At = rv.created.Add(4 * time.Minute).Format(time.RFC3339)
		}
		rv.save()
		if st := seedPRState(i); st != "" {
			setPRState(rv.PR.Owner, rv.PR.Repo, rv.PR.Number, st, "", rv.created.Add(time.Hour))
		}
		if i == 1 { // a failed review with a long progress feed
			for k := range 450 {
				rv.emit(Event{Phase: "review", Agent: "review", Activity: fmt.Sprintf("Read src/m%d/file%d.go", k%9, k)})
			}
			rv.save()
		}
		if i%1000 == 0 {
			store.Lock()
			store.m = map[string]*Review{}
			store.Unlock()
		}
	}
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	t.Logf("%d reviews in %s", reviews, time.Since(start))
	// decisions: 30,000 over the last 120 days
	seedDecisions(t, 30000)
	// histories
	for i := range 140 {
		role := []string{"user", "prism"}[i%2]
		addMessage("review:seed-00008", ChatMsg{Role: role, By: "perf", At: base.Add(time.Duration(i-140) * time.Minute).Format(time.RFC3339), Text: fmt.Sprintf("Message %d about this pull request.", i)})
		addMessage(learnThread("Acme", "Repo00"), LearnMsg{Role: role, By: "perf", At: base.Add(time.Duration(i-140) * time.Minute).Format(time.RFC3339), Text: fmt.Sprintf("Learnings message %d.", i)})
		addMessage(mapThread, MapMsg{Role: role, By: "perf", At: base.Add(time.Duration(i-140) * time.Minute).Format(time.RFC3339), Text: fmt.Sprintf("Map message %d.", i)})
	}
	for i := range 45 {
		changeRules("acme/repo00", ruleMeta{Note: fmt.Sprint("Version ", i)}, func(string) (string, error) { return fmt.Sprint("- rule ", i), nil })
	}
	putRepoDoc("acme/repo00", "rules", "- Always check the error\n- Prefer small functions\n")
	pool().Exec(ctx, `ANALYZE`)
	t.Logf("seeded in %s", time.Since(start))
}

// TestPerfExplain prints the plan and time of every query the list, the summary and the stats send.
func TestPerfExplain(t *testing.T) {
	perfDB(t)
	var cursor *listCursor
	dbRows(`SELECT created_at, id FROM reviews ORDER BY created_at DESC, id DESC OFFSET 2000 LIMIT 1`, nil, func(r pgx.Rows) error {
		c := listCursor{}
		cursor = &c
		return r.Scan(&c.At, &c.ID)
	})
	type plan struct {
		name string
		sql  string
		args []any
	}
	var plans []plan
	for _, q := range []listQuery{
		{Limit: 50},
		{Limit: 50, Cursor: cursor},
		{Limit: 50, Status: "triage"},
		{Limit: 50, Status: "running"},
		{Limit: 50, Status: "failed"},
		{Limit: 50, Status: "submitted"},
		{Limit: 50, Status: "closed"},
		{Limit: 50, Repo: "acme/repo03"},
		{Limit: 50, Repo: "acme/repo03", Status: "triage"},
		{Limit: 50, Q: "billing"},
		{Limit: 50, Q: "zzz-nothing"},
	} {
		sql, args := q.pageSQL()
		plans = append(plans, plan{fmt.Sprintf("page %+v", q), sql, args})
	}
	for _, q := range []listQuery{{}, {Repo: "acme/repo03"}, {Q: "billing"}} {
		sql, args := q.countSQL()
		plans = append(plans, plan{fmt.Sprintf("counts %+v", q), sql, args})
	}
	now := time.Now()
	plans = append(plans,
		plan{"summary repos", repoSummarySQL, []any{now.Add(-30 * 24 * time.Hour)}},
		plan{"summary per day", perDaySQL, []any{"Asia/Kolkata"}},
		plan{"summary cards", summaryCardsSQL, []any{now.Add(-7 * 24 * time.Hour), []string{"seed-00001", "seed-00002"}}},
		plan{"stats all", fmt.Sprintf(statsSQL, ""), []any{decisionsSince()}},
		plan{"stats one", fmt.Sprintf(statsSQL, "AND repo = $2"), []any{decisionsSince(), "acme/svc03"}},
		plan{"chat page", `SELECT id, body FROM (SELECT id, body FROM messages WHERE thread = $1 AND ($2 = 0 OR id < $2) ORDER BY id DESC LIMIT $3) m ORDER BY id`, []any{"review:seed-00008", int64(0), 51}},
	)
	ctx := context.Background()
	for _, p := range plans {
		rows, err := pool().Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+p.sql, p.args...)
		if err != nil {
			t.Fatalf("%s: %v", p.name, err)
		}
		var lines []string
		for rows.Next() {
			var l string
			rows.Scan(&l)
			lines = append(lines, l)
		}
		rows.Close()
		t.Logf("==== %s\n%s", p.name, strings.Join(lines, "\n"))
	}
}
