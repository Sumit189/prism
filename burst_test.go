package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// burstGitHub answers every "read the pull request" (the first thing a review does once its turn comes) after a
// moment, with a pull request too large to review, and records how many ran at once.
type burstGitHub struct {
	mu        sync.Mutex
	now, most int
	seen      map[string]int
	want      int // the first reads wait until this many run at once (0: they don't)
}

func newBurst(t *testing.T) *burstGitHub {
	t.Helper()
	testHome(t)
	b := &burstGitHub{seen: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.Contains(r.URL.Path, "/pulls/") {
			w.WriteHeader(404)
			return
		}
		b.mu.Lock()
		b.seen[r.URL.Path]++
		b.now++
		b.most = max(b.most, b.now)
		for end := time.Now().Add(5 * time.Second); b.most < b.want && time.Now().Before(end); { // a busy machine starts them slowly
			b.mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			b.mu.Lock()
		}
		b.mu.Unlock()
		time.Sleep(15 * time.Millisecond) // long enough for one too many to show
		b.mu.Lock()
		b.now--
		b.mu.Unlock()
		w.Write([]byte(`{"number":1,"state":"open","additions":100000000}`))
	}))
	oldB, oldS := ghAPIBase, upsertSticky
	ghAPIBase = srv.URL + "/"
	upsertSticky = func(string, string, int, string) (string, error) { return "", nil }
	t.Cleanup(func() {
		srv.Close()
		ghAPIBase, upsertSticky = oldB, oldS
		store.Lock()
		store.m = map[string]*Review{}
		store.Unlock()
	})
	return b
}

func burstStart(t *testing.T, repo, num int, trig *Trigger) *Review {
	t.Helper()
	rv, err := startReviewWith(reviewOpts{URL: fmt.Sprintf("https://github.com/acme/r%d/pull/%d", repo, num), Trigger: trig})
	if err != nil {
		t.Fatal(err)
	}
	return rv
}

func burstEnd(t *testing.T, rv *Review) string {
	t.Helper()
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		rv.mu.Lock()
		status, msg := rv.Status, rv.Error
		rv.mu.Unlock()
		if status != "running" {
			return msg
		}
	}
	t.Fatalf("%s never ended", rv.ID)
	return ""
}

// Forty pull requests of eight repositories arriving together: every one is reviewed once, and never more at a time
// than the setting allows.
func TestBurstOfPullRequests(t *testing.T) {
	for _, c := range []struct{ set, want int }{{0, 1}, {3, 3}} {
		t.Run(fmt.Sprint(c.want), func(t *testing.T) {
			b := newBurst(t)
			b.want = c.want
			updateSettings(func(s *Settings) { s.ReviewsAtOnce = c.set })
			var all []*Review
			for repo := range 8 {
				for num := 1; num <= 5; num++ {
					all = append(all, burstStart(t, repo, num, &Trigger{Source: "github", Event: "opened"}))
				}
			}
			for _, rv := range all {
				if msg := burstEnd(t, rv); !strings.Contains(msg, "PR too large to review") {
					t.Fatalf("%s: %s", rv.ID, msg)
				}
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.most != c.want || len(b.seen) != 40 {
				t.Fatalf("%d at once (want %d), %d pull requests read", b.most, c.want, len(b.seen))
			}
			for p, n := range b.seen {
				if n != 1 {
					t.Errorf("%s read %d times", p, n)
				}
			}
		})
	}
}

// A burst passes the budget check at the door before any of it has spent: it is checked again at each one's turn.
// A review a person started was theirs to decide, and still runs.
func TestBurstStopsAtBudget(t *testing.T) {
	b := newBurst(t)
	updateSettings(func(s *Settings) { s.MonthlyBudget = 1 })
	first := holder{id: "first"}
	if err := reviewSlot.acquire(t.Context(), first, false, nil); err != nil {
		t.Fatal(err)
	}
	var auto []*Review
	for num := 1; num <= 6; num++ {
		auto = append(auto, burstStart(t, 1, num, &Trigger{Source: "github", Event: "opened"}))
	}
	mine := burstStart(t, 2, 1, nil)
	recordSpend(2, 0, 0) // what the first one cost
	reviewSlot.release(first)
	for _, rv := range auto {
		msg := burstEnd(t, rv)
		if !strings.HasPrefix(msg, notStartedPrefix) || rv.StartedAt != "" {
			t.Fatalf("over budget: %q, started %q", msg, rv.StartedAt)
		}
		if pub := publicError(msg, false); !strings.HasPrefix(pub, "Not started") || strings.Contains(pub, "$") {
			t.Fatalf("on GitHub: %s", pub)
		}
	}
	if msg := burstEnd(t, mine); !strings.Contains(msg, "PR too large to review") {
		t.Fatalf("a person's review: %s", msg)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.seen) != 1 {
		t.Fatalf("read %v", b.seen)
	}
}

func TestReviewsAtOnceSetting(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "GET", "/api/settings", "", tok); !strings.Contains(w.Body.String(), `"reviews_at_once":1`) {
		t.Fatalf("default: %s", w.Body)
	}
	for _, bad := range []string{"0", "-1", "9"} {
		if w := do(t, h, "PUT", "/api/settings", `{"reviews_at_once":`+bad+`}`, tok); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if w := do(t, h, "PUT", "/api/settings", `{"reviews_at_once":4}`, tok); w.Code != 200 || reviewsAtOnce() != 4 {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}
	if do(t, h, "PUT", "/api/settings", `{"monthly_budget":5}`, tok); reviewsAtOnce() != 4 {
		t.Fatal("saving another setting reset it")
	}
}
