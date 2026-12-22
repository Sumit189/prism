package main

// Benchmarks of the hottest paths, on the load seed (perf_load_test.go). They skip unless PRISM_PERF_DATABASE_URL
// names the seeded database:
//
//	PRISM_PERF_DATABASE_URL='postgres://…/db?search_path=perfload' go test -run '^$' -bench BenchmarkHot -benchtime 20x .
//
// /api/me is read by every open tab every 30 seconds; the Overview reads /api/summary and /api/stats on every visit;
// the watcher and the pull request poll list their targets every round; a review's start and finish read every
// review of its pull request.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// perfBench opens the seeded database for a benchmark, with its own settings folder.
func perfBench(b *testing.B) http.Handler {
	u := os.Getenv("PRISM_PERF_DATABASE_URL")
	if u == "" {
		b.Skip("PRISM_PERF_DATABASE_URL is not set")
	}
	old := pool()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := openDB(ctx, u); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { dbPool.Swap(old).Close() })
	b.Setenv("PRISM_HOME", b.TempDir())
	loadSettings()
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	return routes("tok")
}

func benchGet(b *testing.B, h http.Handler, path string) {
	b.Helper()
	tok := map[string]string{"X-Token": "tok"}
	b.ResetTimer()
	for b.Loop() {
		req := httptest.NewRequest("GET", path, nil)
		for k, v := range tok {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			b.Fatalf("%s: %d", path, w.Code)
		}
	}
}

func BenchmarkHotMe(b *testing.B)        { benchGet(b, perfBench(b), "/api/me") }
func BenchmarkHotStats(b *testing.B)     { benchGet(b, perfBench(b), "/api/stats") }
func BenchmarkHotSummary(b *testing.B)   { benchGet(b, perfBench(b), "/api/summary?tz=UTC") }
func BenchmarkHotLearnings(b *testing.B) { benchGet(b, perfBench(b), "/api/learnings") }
func BenchmarkHotList(b *testing.B)      { benchGet(b, perfBench(b), "/api/reviews?limit=50") }

func BenchmarkHotPollTargets(b *testing.B) {
	perfBench(b)
	for b.Loop() {
		watchTargets()
		prPollTargets()
	}
}

// BenchmarkHotReviewsOfPR reads every review of a pull request pushed to twelve times, none of them in memory (a
// review starting or finishing on it).
func BenchmarkHotReviewsOfPR(b *testing.B) {
	perfBench(b)
	o, n := loadRepo(0)
	if len(reviewsOfPR(o, n, loadBusyPR)) < 12 {
		b.Skip("the seed has no busy pull request")
	}
	for b.Loop() {
		store.Lock()
		store.m = map[string]*Review{}
		store.Unlock()
		reviewsOfPR(o, n, loadBusyPR)
	}
}

// hugeReview is a finished review of a large pull request: 120 files of 150 changed lines each, 300 findings.
func hugeReview() *Review {
	rv := &Review{ID: "huge", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 1, Title: "A large change"}}
	for f := range 120 {
		df := &DiffFile{Path: fmt.Sprintf("src/pkg%d/file%d.go", f%9, f), Status: "modified", Additions: 150}
		h := Hunk{Header: "@@ -1,150 +1,150 @@"}
		for l := range 150 {
			h.Lines = append(h.Lines, DiffLine{T: "+", N: l + 1, S: "\tif err := store.Save(ctx, item); err != nil { return fmt.Errorf(\"saving: %w\", err) }"})
		}
		df.Hunks = []Hunk{h}
		rv.Files = append(rv.Files, df)
	}
	for i := range 300 {
		rv.Findings = append(rv.Findings, &Finding{ID: fmt.Sprint("f", i), Path: "src/a.go", Line: i, Severity: "medium", Category: "bug",
			Title: "A finding title that says what is wrong", Status: "verified", Body: strings.Repeat("The body explains the problem. ", 20)})
	}
	return rv
}

// BenchmarkReviewSnapshot is GET /api/reviews/{id}'s encoding of a huge review, under the review's lock.
func BenchmarkReviewSnapshot(b *testing.B) {
	rv := hugeReview()
	b.ReportAllocs()
	for b.Loop() {
		b.SetBytes(int64(len(rv.snapshot())))
	}
}
