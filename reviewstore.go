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

// getReview returns the review, loading it when it isn't in memory; nil when there is no such review.
func getReview(id string) *Review {
	store.Lock()
	r := store.m[id]
	if r != nil {
		r.used = time.Now()
	}
	store.Unlock()
	if r != nil {
		return r
	}
	r, err := loadReview(id)
	if err != nil {
		if !noRows(err) {
			log.Printf("loading review %s: %v", id, err)
		}
		return nil
	}
	store.Lock()
	defer store.Unlock()
	if x := store.m[id]; x != nil { // loaded twice at once: keep the first
		return x
	}
	store.m[id] = r
	return r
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
	r.created, r.used = created, time.Now()
	evs, err := dbJSONs[Event](`SELECT body FROM (SELECT id, body FROM review_events WHERE review_id = $1 ORDER BY id DESC LIMIT $2) e ORDER BY id`, id, maxEvents)
	if err != nil {
		return nil, err
	}
	r.events, r.evSaved = evs, len(evs)
	if r.Status == "done" { // keep generated text in the current format; people's edits live in the browser
		for _, f := range r.Findings {
			f.Comment = renderComment(f)
		}
		r.SummaryBody = renderBody(r)
	}
	return r, nil
}

// reviewsOfPR is every review of the PR, oldest first.
func reviewsOfPR(owner, name string, num int) []*Review {
	var ids []string
	err := dbRows(`SELECT id FROM reviews WHERE repo = $1 AND number = $2 ORDER BY created_at, id`, []any{repoKey(owner, name), num}, func(r pgx.Rows) error {
		var id string
		err := r.Scan(&id)
		ids = append(ids, id)
		return err
	})
	if err != nil {
		log.Printf("reviews of %s/%s#%d: %v", owner, name, num, err)
	}
	var out []*Review
	for _, id := range ids {
		if r := getReview(id); r != nil {
			out = append(out, r)
		}
	}
	return out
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

// recoverReviews runs at start: a review that was running when prism stopped ended there, and is resumed in a new
// review that runs only what it didn't finish; one that finished but was never posted waits for a person (prism
// doesn't post an old review by itself on start-up).
func recoverReviews() {
	var ids []string
	err := dbRows(`SELECT id FROM reviews WHERE status = 'running'
		OR (status = 'done' AND NOT submitted AND NOT coalesce((doc->>'manual')::boolean, false) AND coalesce(doc->>'post_error', '') = '')
		ORDER BY created_at, id`, // the queue keeps its order
		nil, func(r pgx.Rows) error {
			var id string
			err := r.Scan(&id)
			ids = append(ids, id)
			return err
		})
	if err != nil {
		log.Printf("recovering reviews: %v", err)
	}
	var cut []string
	for _, id := range ids {
		r := getReview(id)
		if r == nil {
			continue
		}
		r.mu.Lock()
		switch {
		case r.Status == "running":
			r.Status, r.Error = "error", "interrupted: the app stopped during this review"
			cut = append(cut, id)
		case r.Replay:
			r.Submitted = &Submitted{At: r.CreatedAt, Auto: true, None: replayNote}
		default:
			r.Manual, r.Deferred = true, false
		}
		r.mu.Unlock()
		r.save()
	}
	resumeInterrupted(cut) // what they finished is kept: each continues in a new review (rereview.go)
}

// sweepStore drops reviews unused for a while from memory, and removes scratch folders (worktrees included) of
// reviews nobody opened for two weeks: everything in them is in the database or rebuilt from GitHub. It also prunes the
// per-commit checkouts under defaults/ and heads/ (sweepCommitTrees).
func sweepStore() {
	now := time.Now()
	store.Lock()
	for id, r := range store.m {
		r.mu.Lock()
		busy := r.Status == "running" || r.posting || len(r.subs) > 0 || r.deleted
		r.mu.Unlock()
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
