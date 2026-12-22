package main

// The store: reviews in memory.
//
// The database holds every review; memory holds the ones in use: every running review (created here, so always
// present) and those read recently. A review is loaded on first use and dropped after a while unused, so memory
// stays flat however many reviews there are. While a review is in memory, that copy is the one everybody shares
// and saves: one prism process per database.

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

var store = struct {
	sync.Mutex
	m map[string]*Review
}{m: map[string]*Review{}}

const storeIdle = 15 * time.Minute

// getReview returns the review, loading it when it isn't in memory; nil when there is no such review (or it couldn't
// be read: getReviewErr tells the two apart).
func getReview(id string) *Review {
	r, err := getReviewErr(id)
	if err != nil {
		log.Printf("loading review %s: %v", id, err)
	}
	return r
}

// getReviewErr is getReview for work that must not take "couldn't read" for "gone" (recovery.go's workers): nil and
// no error only when there is no such review; a failed read (a timeout, a dropped connection) is the error.
func getReviewErr(id string) (*Review, error) {
	store.Lock()
	r := store.m[id]
	if r != nil {
		r.used = time.Now()
	}
	store.Unlock()
	if r != nil {
		return r, nil
	}
	r, err := loadReview(id)
	if err != nil {
		if noRows(err) {
			return nil, nil
		}
		return nil, err
	}
	store.Lock()
	defer store.Unlock()
	if x := store.m[id]; x != nil { // loaded twice at once: keep the first
		return x, nil
	}
	store.m[id] = r
	return r, nil
}

func loadReview(id string) (*Review, error) {
	var doc []byte
	var created time.Time
	if err := dbScan(`SELECT doc, created_at FROM reviews WHERE id = $1`, []any{id}, &doc, &created); err != nil {
		return nil, err
	}
	r := &Review{}
	if err := json.Unmarshal(doc, r); err != nil {
		return nil, err
	}
	evs, err := dbJSONs[Event](`SELECT body FROM (SELECT id, body FROM review_events WHERE review_id = $1 ORDER BY id DESC LIMIT $2) e ORDER BY id`, id, maxEvents)
	if err != nil {
		return nil, err
	}
	return loadedReview(r, created, evs), nil
}

// loadedReview finishes a review read from the database: when it was created, its feed, and its generated text.
func loadedReview(r *Review, created time.Time, evs []Event) *Review {
	r.created, r.used = created, time.Now()
	r.events, r.evSaved = evs, len(evs)
	if r.Status == "done" { // keep generated text in the current format; people's edits live in the browser
		for _, f := range r.Findings {
			f.Comment = renderComment(f)
		}
		r.SummaryBody = renderBody(r)
	}
	return r
}

// loadReviews reads several reviews in two statements however many there are (their docs, then the newest maxEvents
// events of each) and keeps them in memory, so reading every review of a busy pull request isn't two queries per
// review. A review that can't be read is left out and logged, as getReview does.
func loadReviews(ids []string) {
	docs, created := map[string]*Review{}, map[string]time.Time{}
	err := dbRows(`SELECT id, doc, created_at FROM reviews WHERE id = ANY($1)`, []any{ids}, func(row pgx.Rows) error {
		var id string
		var doc []byte
		var at time.Time
		if err := row.Scan(&id, &doc, &at); err != nil {
			return err
		}
		r := &Review{}
		if err := json.Unmarshal(doc, r); err != nil {
			log.Printf("loading review %s: %v", id, err)
			return nil
		}
		docs[id], created[id] = r, at
		return nil
	})
	if err != nil {
		log.Printf("loading reviews: %v", err)
		return
	}
	evs := map[string][]Event{}
	err = dbRows(`SELECT review_id, body FROM (SELECT review_id, id, body, row_number() OVER (PARTITION BY review_id ORDER BY id DESC) AS k
		FROM review_events WHERE review_id = ANY($1)) e WHERE k <= $2 ORDER BY review_id, id`, []any{ids, maxEvents}, func(row pgx.Rows) error {
		var id string
		var b []byte
		if err := row.Scan(&id, &b); err != nil {
			return err
		}
		var e Event
		if err := json.Unmarshal(b, &e); err != nil {
			return err
		}
		evs[id] = append(evs[id], e)
		return nil
	})
	if err != nil {
		log.Printf("loading reviews: %v", err)
		return
	}
	store.Lock()
	defer store.Unlock()
	for id, r := range docs {
		if store.m[id] == nil { // loaded at the same time by someone else: keep theirs
			e := evs[id]
			if e == nil {
				e = []Event{} // as loadReview reads none
			}
			store.m[id] = loadedReview(r, created[id], e)
		}
	}
}

// reviewsOfPR is every review of the PR, oldest first.
func reviewsOfPR(owner, name string, num int) []*Review {
	out, err := reviewsOfPRErr(owner, name, num)
	if err != nil {
		log.Printf("reviews of %s/%s#%d: %v", owner, name, num, err)
	}
	return out
}

// reviewsOfPRErr is reviewsOfPR with its database error, for a caller that must not take "couldn't read" for "none".
func reviewsOfPRErr(owner, name string, num int) ([]*Review, error) {
	var ids []string
	err := dbRows(`SELECT id FROM reviews WHERE repo = $1 AND number = $2 ORDER BY created_at, id`, []any{repoKey(owner, name), num}, func(r pgx.Rows) error {
		var id string
		err := r.Scan(&id)
		ids = append(ids, id)
		return err
	})
	var missing []string
	store.Lock()
	for _, id := range ids {
		if store.m[id] == nil {
			missing = append(missing, id)
		}
	}
	store.Unlock()
	if len(missing) > 1 {
		loadReviews(missing)
	}
	var out []*Review
	for _, id := range ids {
		if r := getReview(id); r != nil {
			out = append(out, r)
		}
	}
	return out, err
}

// cachedReviews is what is in memory now (every running review is).
func cachedReviews() []*Review {
	store.Lock()
	defer store.Unlock()
	out := make([]*Review, 0, len(store.m))
	for _, r := range store.m {
		out = append(out, r)
	}
	return out
}

// sweepStore drops reviews unused for a while from memory, and removes scratch folders (worktrees included) of
// reviews nobody opened for two weeks: everything in them is in the database or rebuilt from GitHub. It also prunes the
// per-commit checkouts under defaults/ and heads/ (sweepCommitTrees).
func sweepStore() {
	now := time.Now()
	store.Lock()
	for id, r := range store.m {
		r.mu.Lock()
		busy := r.Status == "running" || r.posting || len(r.subs) > 0 || r.deleted || r.holds.Load() > 0
		r.mu.Unlock()
		r.artMu.Lock()
		busy = busy || r.users > 0 // borrowed (an explainer, a chat answer): in use
		r.artMu.Unlock()
		if !busy && now.Sub(r.used) > storeIdle {
			delete(store.m, id)
		}
	}
	store.Unlock()
	ents, _ := os.ReadDir(filepath.Join(dataDir(), "reviews"))
	for _, e := range ents {
		info, err := e.Info()
		if err != nil || !e.IsDir() || now.Sub(info.ModTime()) < 14*24*time.Hour {
			continue
		}
		store.Lock()
		r := store.m[e.Name()]
		store.Unlock()
		if r != nil {
			continue
		}
		dir := filepath.Join(dataDir(), "reviews", e.Name())
		var o, n string
		if dbScan(`SELECT card->'pr'->>'owner', card->'pr'->>'repo' FROM reviews WHERE id = $1`, []any{e.Name()}, &o, &n) == nil {
			removeWorktree(o, n, filepath.Join(dir, "tree"))
		}
		os.RemoveAll(dir)
	}
	sweepCommitTrees()
}
