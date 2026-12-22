package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A review is saved in pieces: the row each time, only the new events, and a finished review's feed trimmed.
func TestReviewRoundTrip(t *testing.T) {
	testHome(t)
	rv := &Review{ID: "acme-api-1-x", Status: "running", CreatedAt: time.Now().Format(time.RFC3339), Findings: []*Finding{},
		PR: PRInfo{Owner: "Acme", Repo: "API", Number: 1, Title: "Fix login"}}
	putReview(t, rv)
	rv.emit(Event{Phase: "a", Message: "one"})
	rv.emit(Event{Phase: "b", Message: "two"})
	rv.save()
	rv.save() // nothing new: no duplicate events
	var n int
	dbScan(`SELECT count(*) FROM review_events WHERE review_id = $1`, []any{rv.ID}, &n)
	if n != 2 {
		t.Fatalf("events stored: %d", n)
	}
	var repo string
	dbScan(`SELECT repo FROM reviews WHERE id = $1`, []any{rv.ID}, &repo)
	if repo != "acme/api" {
		t.Fatalf("repo key: %q", repo)
	}
	// out of memory, then back from the database
	store.Lock()
	delete(store.m, rv.ID)
	store.Unlock()
	got := getReview(rv.ID)
	if got == nil || got == rv || got.PR.Title != "Fix login" || len(got.events) != 2 || got.events[1].Message != "two" {
		t.Fatalf("reloaded: %+v", got)
	}
	if getReview("nope") != nil {
		t.Fatal("a missing review was found")
	}
	// a finished review keeps only its newest maxEvents events
	for i := range maxEvents + 5 {
		got.emit(Event{Phase: "x", Message: fmt.Sprint(i)})
	}
	got.mu.Lock()
	got.Status = "done"
	got.mu.Unlock()
	got.save()
	dbScan(`SELECT count(*) FROM review_events WHERE review_id = $1`, []any{rv.ID}, &n)
	if n != maxEvents {
		t.Fatalf("trimmed to %d", n)
	}
}

// The list comes from the cards, newest first, narrowed by repository; running reviews show their live state.
func TestReviewList(t *testing.T) {
	h := authServer(t)
	base := time.Now().Add(-time.Hour)
	for i, repo := range []string{"api", "web", "api"} {
		putReview(t, &Review{ID: fmt.Sprintf("r%d", i), Status: "done", CreatedAt: base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
			created: base.Add(time.Duration(i) * time.Minute), PR: PRInfo{Owner: "acme", Repo: repo, Number: i}})
	}
	live := getReview("r2")
	live.mu.Lock()
	live.Status = "running" // not saved yet: the list shows memory
	live.mu.Unlock()
	var page struct{ Items []map[string]any }
	json.Unmarshal(do(t, h, "GET", "/api/reviews?repo=ACME/api", "", map[string]string{"X-Token": "tok"}).Body.Bytes(), &page)
	if list := page.Items; len(list) != 2 || list[0]["id"] != "r2" || list[0]["status"] != "running" || list[1]["id"] != "r0" {
		t.Fatalf("list: %v", list)
	}
	json.Unmarshal(do(t, h, "GET", "/api/reviews?limit=1", "", map[string]string{"X-Token": "tok"}).Body.Bytes(), &page)
	if len(page.Items) != 1 {
		t.Fatalf("limit: %v", page.Items)
	}
}

// At start, a review cut off mid-run is an error, and a finished one nobody posted waits for a person.
func TestRecoverReviews(t *testing.T) {
	testHome(t)
	now := time.Now().Format(time.RFC3339)
	putReview(t, &Review{ID: "run", Status: "running", CreatedAt: now})
	putReview(t, &Review{ID: "fin", Status: "done", CreatedAt: now})
	putReview(t, &Review{ID: "posted", Status: "done", CreatedAt: now, Submitted: &Submitted{URL: "u"}})
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	recoverReviews()
	if r := getReview("run"); r.Status != "error" || !strings.Contains(r.Error, "interrupted") {
		t.Fatalf("running: %s %s", r.Status, r.Error)
	}
	if r := getReview("fin"); !r.Manual {
		t.Fatal("an unposted review would post itself")
	}
	if r := getReview("posted"); r.Manual {
		t.Fatal("a posted review was touched")
	}
}

// Idle reviews leave memory; running ones and ones someone is watching stay.
func TestSweepStore(t *testing.T) {
	testHome(t)
	old := time.Now().Add(-time.Hour)
	var held *Review
	for _, r := range []*Review{{ID: "idle", Status: "done"}, {ID: "busy", Status: "running"}, {ID: "fresh", Status: "done"}, {ID: "held", Status: "done"}} {
		r.CreatedAt = old.Format(time.RFC3339)
		putReview(t, r)
		r.used = old
		if r.ID == "held" {
			held = r
		}
	}
	release := held.hold() // background work (a description re-check) holds it across model runs
	getReview("fresh")     // just used
	sweepStore()
	store.Lock()
	_, idle := store.m["idle"]
	_, busy := store.m["busy"]
	_, fresh := store.m["fresh"]
	_, kept := store.m["held"]
	store.Unlock()
	if idle || !busy || !fresh || !kept {
		t.Fatalf("idle %v busy %v fresh %v held %v", idle, busy, fresh, kept)
	}
	release()
	sweepStore()
	store.Lock()
	_, kept = store.m["held"]
	store.Unlock()
	if kept {
		t.Fatal("a review let go of stays in memory")
	}
	if getReview("idle") == nil {
		t.Fatal("a swept review is gone from the database")
	}
}

// Deleting a review takes its events, files and conversation with it.
func TestDeleteReview(t *testing.T) {
	testHome(t)
	rv := &Review{ID: "gone", Status: "done", CreatedAt: time.Now().Format(time.RFC3339)}
	putReview(t, rv)
	rv.emit(Event{Phase: "a"})
	rv.save()
	dbExec(`INSERT INTO review_files (review_id, name, body) VALUES ('gone', 'pr.diff', 'x')`)
	addMessage("review:gone", ChatMsg{Role: "user", Text: "hi"})
	if err := deleteReview("gone"); err != nil {
		t.Fatal(err)
	}
	var n int
	dbScan(`SELECT (SELECT count(*) FROM review_events) + (SELECT count(*) FROM review_files) + (SELECT count(*) FROM messages)`, nil, &n)
	if n != 0 {
		t.Fatalf("%d rows left", n)
	}
}

// Concurrent writers can't lose each other's updates where the database does the arithmetic.
func TestAtomicWrites(t *testing.T) {
	testHome(t)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recordSpend(0.5, 0, 0)
			appendRepoDoc("acme/api", "archive", fmt.Sprintf("- line %d\n", i))
		}()
	}
	wg.Wait()
	if s := monthSpend(); s != 10 {
		t.Fatalf("spend %v", s)
	}
	if a, _ := repoDoc("acme/api", "archive"); strings.Count(a, "- line") != 20 {
		t.Fatalf("archive lost lines: %q", a)
	}
}

// Opening the same database again (a restart) keeps everything: the schema is created only where missing.
func TestReopenKeepsData(t *testing.T) {
	testHome(t)
	putConfig("probe", map[string]int{"n": 1})
	var u string
	if err := dbScan(`SELECT current_schema()`, nil, &u); err != nil {
		t.Fatal(err)
	}
	cfg := pool().Config().ConnString()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := openDB(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	var v map[string]int
	if !getConfig("probe", &v) || v["n"] != 1 {
		t.Fatalf("lost after reopening: %v", v)
	}
	if !strings.Contains(databaseView()["where"].(string), "postgres") {
		t.Fatalf("where: %v", databaseView())
	}
}

// A regression case from the learnings chat lives in the database; prism eval writes its review out to replay it.
func TestEvalCaseFromDatabase(t *testing.T) {
	testHome(t)
	putReview(t, &Review{ID: "rv9", Status: "done", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 9}})
	dbExec(`INSERT INTO review_files (review_id, name, body) VALUES ('rv9', 'raw-review.json', '{}')`)
	if err := writeRegressionCase("learned-1", "rv9", "a.js", 3, 5); err != nil {
		t.Fatal(err)
	}
	cases, err := loadCases(t.TempDir())
	if err != nil || len(cases) != 1 || cases[0].name != "learned-1" || cases[0].Expect[0].Lines[1] != 5 {
		t.Fatalf("cases: %+v %v", cases, err)
	}
	for _, f := range []string{"review.json", "raw-review.json"} {
		if readFile(filepath.Join(cases[0].ReviewDir, f)) == "" {
			t.Errorf("%s not written for the replay", f)
		}
	}
}

// A database a 1.0 prism made has rule_versions and repo_edges without the columns added since: opening it adds them
// (CREATE TABLE IF NOT EXISTS alone leaves the old tables as they are, and the rule_versions_batch index then failed).
func TestOpenDBUpgradesOldTables(t *testing.T) {
	testHome(t)
	var schema string
	if err := dbScan(`SELECT current_schema()`, nil, &schema); err != nil {
		t.Fatal(err)
	}
	old := `DROP TABLE rule_versions; DROP TABLE repo_edges CASCADE;
CREATE TABLE rule_versions (
  id   bigserial PRIMARY KEY,
  repo text NOT NULL,
  at   timestamptz NOT NULL DEFAULT now(),
  body text NOT NULL,
  note text NOT NULL DEFAULT ''
);
CREATE TABLE repo_edges (
  id             bigserial PRIMARY KEY,
  from_repo      text NOT NULL,
  to_repo        text NOT NULL,
  kind           text NOT NULL,
  status         text NOT NULL,
  note           text NOT NULL DEFAULT '',
  evidence       jsonb NOT NULL DEFAULT '[]',
  evidence_count integer NOT NULL DEFAULT 0,
  strength       integer NOT NULL DEFAULT 0,
  created_by     text NOT NULL DEFAULT '',
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now()
);
INSERT INTO rule_versions (repo, body, note) VALUES ('acme/api', '- old rule', 'Dreaming');`
	if err := dbExec(old); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(testDB)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := openDB(ctx, u.String()); err != nil {
		t.Fatalf("a 1.0 database doesn't open: %v", err)
	}
	var who, batch string
	var auto bool
	if err := dbScan(`SELECT who, batch, auto FROM rule_versions WHERE repo = 'acme/api'`, nil, &who, &batch, &auto); err != nil {
		t.Fatalf("the old row with the new columns: %v", err)
	}
	if err := dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status, contract, stale_nights, stale_reason)
		VALUES ('acme/web', 'acme/api', 'admin', 'active', 'c', 1, 'r')`); err != nil {
		t.Fatalf("repo_edges lacks its new columns: %v", err)
	}
}
