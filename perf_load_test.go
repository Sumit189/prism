package main

// The load seed and the hot-path plans: a database at the size the expected load reaches in a few months (50
// repositories, 20,000 reviews, 200,000 decisions, 100,000 review files, 20,000 rule versions, and the webhook,
// polling and learning tables around them), then every SQL statement the hot paths send, captured as they run and
// explained. Both skip unless PRISM_PERF_DATABASE_URL names a database (or a schema in one, with search_path=) they
// may fill; the seed refuses one that already has reviews:
//
//	PRISM_PERF_DATABASE_URL='postgres://…/db?search_path=perfload' go test -run TestPerfLoadSeed -count=1 -timeout 30m .
//	PRISM_PERF_DATABASE_URL='postgres://…/db?search_path=perfload' go test -run TestPerfHotPlans -count=1 -v .

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const loadRepos, loadReviewCount = 50, 20000

// loadRepo is the i-th seeded repository, as GitHub spells it.
func loadRepo(i int) (string, string) {
	return []string{"Acme", "acme-labs", "Zeta_Org"}[i%3], fmt.Sprintf("Svc%02d", i%loadRepos)
}

func TestPerfLoadSeed(t *testing.T) {
	perfDB(t)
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
		for i := range loadRepos {
			o, nm := loadRepo(i)
			s.Repos = append(s.Repos, RepoCfg{Repo: o + "/" + nm, AutoReview: true, OnDemand: true, Sticky: true, Watch: true, AskLessons: true})
		}
	}); err != nil {
		t.Fatal(err)
	}
	start, base := time.Now(), time.Now()
	// reviews: about 140 days of them, saved the way the pipeline saves them; a handful running, as at any moment
	var wg sync.WaitGroup
	jobs := make(chan int)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				rv := seedReview(i, loadRepos, base, true)
				rv.PR.Owner, rv.PR.Repo = loadRepo(i % loadRepos)
				rv.PR.Number = 1000 + i/2 // two reviews per pull request on average (pushes)
				rv.ID = fmt.Sprintf("load-%05d", i)
				rv.created = base.Add(-time.Duration(i*i/40+i*30) * time.Second)
				rv.CreatedAt = rv.created.Format(time.RFC3339)
				if rv.Status == "running" && i >= 20 {
					rv.Status = "done"
				}
				if rv.Submitted != nil {
					rv.Submitted.At = rv.created.Add(4 * time.Minute).Format(time.RFC3339)
				}
				rv.save()
				store.Lock()
				delete(store.m, rv.ID)
				store.Unlock()
			}
		}()
	}
	for i := range loadReviewCount {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	t.Logf("%d reviews in %s", loadReviewCount, time.Since(start))
	seedBusyPR(base)
	steps := []struct{ name, sql string }{
		{"pull requests", `INSERT INTO pull_requests (repo, number, state, closed_at, merged_at, checked_at, base_ref, settled_at, into_main)
			SELECT repo, number, (ARRAY['open','merged','merged','closed','open'])[1 + number % 5],
			  CASE WHEN number % 5 IN (1, 2, 3) THEN min(created_at) + interval '1 day' END,
			  CASE WHEN number % 5 IN (1, 2) THEN min(created_at) + interval '1 day' END, now(), 'main',
			  CASE WHEN number % 5 IN (1, 2, 3) THEN min(created_at) + interval '1 day' END,
			  CASE WHEN number % 5 IN (1, 2) THEN true WHEN number % 5 = 3 THEN false END
			FROM reviews GROUP BY repo, number`},
		{"review events", `INSERT INTO review_events (review_id, body)
			SELECT r.id, jsonb_build_object('at', r.created_at, 'phase', 'review', 'agent', 'review', 'activity', 'Read src/m' || g || '/file.go')
			FROM reviews r, generate_series(1, 30) g`},
		{"review files", `INSERT INTO review_files (review_id, name, body)
			SELECT r.id, f, convert_to(repeat('{"path":"src/a.go","line":12,"text":"x"},', 25), 'UTF8')
			FROM reviews r, unnest(ARRAY['pr.diff','shards.json','raw-review.json','verdicts.json','walkthrough.json']) f`},
		{"decisions", `INSERT INTO decisions (repo, at, body)
			SELECT r.repo, r.created_at + interval '5 minutes', jsonb_build_object('at', r.created_at, 'repo', r.repo_name, 'pr', r.number,
			  'review_id', r.id, 'finding_id', 'f' || g, 'fingerprint', md5(r.repo || r.number || g)::text, 'path', 'src/a.go', 'line', g,
			  'title', 'A finding title that says what is wrong', 'category', (ARRAY['bug','security','tests','convention','performance','data'])[1 + g % 6],
			  'severity', 'medium', 'status', 'verified', 'confidence', 0.8,
			  'outcome', (ARRAY['posted','posted_edited','skipped','dismissed','addressed','resolved','disputed','conceded','ignored','posted'])[1 + (g + r.number) % 10])
			FROM reviews r, generate_series(1, 10) g`},
		{"rule versions", `INSERT INTO rule_versions (repo, at, body, note)
			SELECT lower(o.o || '/svc' || lpad(((g % 50))::text, 2, '0')), now() - (g || ' minutes')::interval,
			  repeat('- Always check the error returned by the store\n', 40), 'Dreaming'
			FROM generate_series(1, 20000) g, (VALUES ('acme')) o(o)`},
		{"rules", `INSERT INTO repo_docs (repo, kind, body) SELECT DISTINCT repo, 'rules', repeat('- Always check the error\n', 60) FROM reviews`},
		{"messages", `INSERT INTO messages (thread, at, body)
			SELECT CASE WHEN g % 3 = 0 THEN 'repo:' || (SELECT repo FROM reviews WHERE id = 'load-' || lpad((g % 50)::text, 5, '0'))
			  ELSE 'review:load-' || lpad((g % 4000)::text, 5, '0') END, now() - (g || ' seconds')::interval,
			  jsonb_build_object('role', 'user', 'by', 'perf', 'at', now(), 'text', 'A message about this pull request.', 'key', 'reply:' || md5(g::text))
			FROM generate_series(1, 60000) g`},
		{"work", `INSERT INTO work (id, kind, target, title, status, next_at, created_at, updated_at, body)
			SELECT 'webhook:' || g, 'webhook', g::text, 'pull_request opened', CASE WHEN g % 500 = 0 THEN 'needs_attention' WHEN g % 700 = 0 THEN 'retrying' ELSE 'done' END,
			  CASE WHEN g % 700 = 0 THEN now() + interval '1 hour' END, now() - (g || ' seconds')::interval, now() - (g || ' seconds')::interval, '{}'
			FROM generate_series(1, 80000) g`},
		{"hook_handled", `INSERT INTO hook_handled (kind, object, version, repo, at)
			SELECT (ARRAY['issue_comment','review_comment','review','thread'])[1 + g % 4], g::text, 'v' || g, 'acme/svc00', now() - (g || ' seconds')::interval
			FROM generate_series(1, 100000) g`},
		{"handled_comments", `INSERT INTO handled_comments (key, at) SELECT 'mention:acme/svc' || (g % 50) || ':' || g, now() - (g || ' seconds')::interval FROM generate_series(1, 60000) g`},
		{"held learning", `INSERT INTO held_learning (repo, number, kind, key, body, status)
			SELECT repo, number, 'lesson', 'k' || g, '{"lesson":"Check the error"}', (ARRAY['held','learned','dropped'])[1 + g % 3]
			FROM (SELECT DISTINCT repo, number FROM reviews) p, generate_series(1, 1) g`},
		{"lesson asks", `INSERT INTO lesson_asks (held_id, repo, number, state, comment_id, body)
			SELECT id, repo, number, (ARRAY['asking','confirmed','rejected','admin'])[1 + id % 4], id * 10, '{}'
			FROM held_learning WHERE id % 4 = 0`},
		{"audit", `INSERT INTO audit_log (at, actor, action, target) SELECT now() - (g || ' minutes')::interval, 'perf@prism.test', 'settings.update', 'acme/svc00' FROM generate_series(1, 50000) g`},
		{"analyze", `ANALYZE`},
	}
	for _, s := range steps {
		t0 := time.Now()
		if err := dbExec(s.sql); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		t.Logf("%s in %s", s.name, time.Since(t0))
	}
	var size string
	dbScan(`SELECT pg_size_pretty(pg_database_size(current_database()))`, nil, &size)
	t.Logf("seeded in %s (%s)", time.Since(start), size)
}

// loadBusyPR is a pull request of the first repository pushed to twelve times: twelve reviews.
const loadBusyPR = 999

func seedBusyPR(base time.Time) {
	for i := range 12 {
		rv := seedReview(i, loadRepos, base, true)
		rv.PR.Owner, rv.PR.Repo = loadRepo(0)
		rv.PR.Number, rv.ID, rv.Status, rv.Submitted = loadBusyPR, fmt.Sprintf("load-busy-%02d", i), "done", &Submitted{At: base.Format(time.RFC3339)}
		rv.created = base.Add(-time.Duration(12-i) * time.Hour)
		rv.save()
		for k := range 30 {
			rv.emit(Event{Phase: "review", Activity: fmt.Sprintf("Read src/file%d.go", k)})
		}
		rv.save()
		store.Lock()
		delete(store.m, rv.ID)
		store.Unlock()
	}
}

// TestPerfLoadBusy adds the busy pull request to a database seeded before it was part of the seed.
func TestPerfLoadBusy(t *testing.T) {
	perfDB(t)
	t.Setenv("PRISM_HOME", t.TempDir())
	seedBusyPR(time.Now())
}

// sqlTrace records the statements the pool sends while on.
type sqlTrace struct {
	sync.Mutex
	on    bool
	calls []tracedSQL
}

type tracedSQL struct {
	path string
	sql  string
	args []any
}

var traced = &sqlTrace{}
var tracePath string // the hot path running now

func (s *sqlTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	s.Lock()
	if s.on {
		s.calls = append(s.calls, tracedSQL{tracePath, d.SQL, d.Args})
	}
	s.Unlock()
	return ctx
}

func (s *sqlTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// perfTracedDB is perfDB with every statement recorded while traced.on.
func perfTracedDB(t *testing.T) {
	perfDB(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("PRISM_PERF_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = traced
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	dbPool.Swap(p).Close()
}

// TestPerfHotPlans runs each hot path once on the seeded database, then explains every distinct statement it sent
// (EXPLAIN ANALYZE, BUFFERS): the slowest first, with a note on each sequential scan of a large table.
func TestPerfHotPlans(t *testing.T) {
	perfTracedDB(t)
	t.Setenv("PRISM_HOME", t.TempDir())
	loadSettings()
	h := routes("tok")
	tok := map[string]string{"X-Token": "tok"}
	get := func(path string) {
		w := do(t, h, "GET", path, "", tok)
		if w.Code != 200 {
			t.Errorf("%s: %d %s", path, w.Code, clipRunes(w.Body.String(), 200))
		}
	}
	o, n := loadRepo(3)
	paths := []struct {
		name string
		f    func()
	}{
		{"me", func() { get("/api/me") }},
		{"license (public)", func() { licenseUsageNow() }}, // what /api/me adds in the public build
		{"list", func() { get("/api/reviews?limit=50") }},
		{"list repo", func() { get("/api/reviews?limit=50&repo=" + strings.ToLower(o+"/"+n)) }},
		{"list tab", func() { get("/api/reviews?limit=50&status=triage") }},
		{"summary", func() { get("/api/summary?tz=UTC") }},
		{"review page", func() { get("/api/reviews/load-00103") }},
		{"review events", func() { get("/api/reviews/load-00103/events") }},
		{"review chat", func() { get("/api/reviews/load-00103/chat") }},
		{"stats", func() { get("/api/stats") }},
		{"stats again", func() { get("/api/stats") }},
		{"learnings", func() { get("/api/learnings") }},
		{"learnings repo", func() { get("/api/learnings/" + o + "/" + n) }},
		{"learnings chat", func() { get("/api/learnings/" + o + "/" + n + "/chat") }},
		{"learnings asks", func() { get("/api/learnings/" + o + "/" + n + "/asks") }},
		{"rule versions", func() { get("/api/learnings/" + o + "/" + n + "/versions") }},
		{"problems", func() { get("/api/problems") }},
		{"watch targets", func() { watchTargets() }},
		{"poll targets", func() { prPollTargets() }},
		{"recovery tick", func() { recoveryTick(time.Now()) }},
		{"handle once", func() { handleOnce("issue_comment", "acme/svc00", "424242", "v1") }},
		{"first time kept", func() { firstTimeKept("mention:acme/svc03:4242") }},
		{"webhook seen", func() { noteWebhook(repoKey(o, n)) }},
		{"pr state", func() { loadPRState(o, n, 1001) }},
		{"reviews of PR", func() { reviewsOfPR(o, n, 1001) }},
		{"recent decisions", func() { recentDecisions(o + "/" + n) }},
		{"learnable decisions", func() { loadLearnableDecisions(o+"/"+n, time.Now().AddDate(0, 0, -90)) }},
		{"save review", func() {
			if rv := getReview("load-00103"); rv != nil {
				rv.save()
			}
		}},
		{"asks", func() { handleAskComment(o, n, 1001, kindIssueComment, askGHComment{ID: 1, Body: "hello"}) }},
	}
	for _, p := range paths {
		traced.Lock()
		traced.on, tracePath = true, p.name
		traced.Unlock()
		t0 := time.Now()
		p.f()
		traced.Lock()
		traced.on = false
		traced.Unlock()
		t.Logf("path %-20s %8s", p.name, time.Since(t0).Round(time.Microsecond))
	}
	traced.Lock()
	calls := traced.calls
	traced.Unlock()
	type res struct {
		c    tracedSQL
		ms   float64
		plan string
	}
	seen := map[string]bool{}
	var out []res
	ctx := context.Background()
	for _, c := range calls {
		if seen[c.sql] {
			continue
		}
		seen[c.sql] = true
		q := strings.TrimSpace(c.sql)
		if !slices.ContainsFunc([]string{"SELECT", "WITH", "UPDATE", "DELETE", "INSERT"}, func(p string) bool { return strings.HasPrefix(strings.ToUpper(q), p) }) {
			continue
		}
		tx, err := pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+q, c.args...)
		if err != nil {
			tx.Rollback(ctx)
			t.Logf("explain %s: %v", c.path, err)
			continue
		}
		var lines []string
		var ms float64
		for rows.Next() {
			var l string
			rows.Scan(&l)
			lines = append(lines, l)
			fmt.Sscanf(strings.TrimSpace(l), "Execution Time: %f ms", &ms)
		}
		rows.Close()
		tx.Rollback(ctx) // writes are explained, never kept
		out = append(out, res{c, ms, strings.Join(lines, "\n")})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ms > out[j].ms })
	for _, r := range out {
		flag := ""
		if strings.Contains(r.plan, "Seq Scan") {
			flag = "  [seq scan]"
		}
		t.Logf("==== %.2f ms  %s%s\n%s\n%s", r.ms, r.c.path, flag, strings.Join(strings.Fields(r.c.sql), " "), r.plan)
	}
}
