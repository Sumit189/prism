package main

import (
	"testing"
	"time"
)

// The tests reuse schemas (useTestSchema): the next test gets the last one emptied, with its ids starting again
// from 1, as if it were new. One whose tables a test altered is dropped and a new one made.
func TestSchemaReuseStartsClean(t *testing.T) {
	schema := func(t *testing.T) string {
		var s string
		if err := dbScan(`SELECT current_schema()`, nil, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	event := func(t *testing.T) int64 {
		var id int64
		if err := dbScan(`INSERT INTO review_events (review_id, body) VALUES ('rv1', '{}') RETURNING id`, nil, &id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	review := &Review{ID: "rv1", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 1}}
	var first string
	t.Run("used", func(t *testing.T) {
		testHome(t)
		first = schema(t)
		putReview(t, review)
		event(t)
		event(t)
		putConfig("probe", 1)
	})
	t.Run("reused", func(t *testing.T) {
		testHome(t)
		if s := schema(t); s != first {
			t.Fatalf("a new schema %s, not %s again", s, first)
		}
		var n int
		dbScan(`SELECT (SELECT count(*) FROM reviews) + (SELECT count(*) FROM review_events) + (SELECT count(*) FROM config)`, nil, &n)
		if n != 0 {
			t.Fatalf("%d rows left from the last test", n)
		}
		putReview(t, review)
		if id := event(t); id != 1 {
			t.Fatalf("ids go on from the last test: %d", id)
		}
		if err := dbExec(`ALTER TABLE config ADD COLUMN probe integer`); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("altered", func(t *testing.T) {
		testHome(t)
		var n int
		dbScan(`SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'config' AND column_name = 'probe'`, nil, &n)
		if s := schema(t); s == first || n != 0 {
			t.Fatalf("an altered schema was reused: %s (probe columns: %d)", s, n)
		}
	})
}
