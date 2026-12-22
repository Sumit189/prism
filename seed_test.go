package main

// Seeded data for the list, summary, stats and history tests, and for the perf seeder (perf_test.go): a deterministic
// mix of reviews across repositories, every status and pull request state the tabs tell apart.

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// seedReview is the i-th review of the mix, created i minutes before base. heavy gives it a realistic document
// (findings and a diff), which only the perf seeder needs.
func seedReview(i, repos int, base time.Time, heavy bool) *Review {
	created := base.Add(-time.Duration(i) * time.Minute)
	owner := []string{"Acme", "acme-labs", "Zeta_Org"}[i%3]
	name := fmt.Sprintf("Repo%02d", i%repos)
	rv := &Review{ID: fmt.Sprintf("seed-%05d", i), CreatedAt: created.Format(time.RFC3339), created: created,
		PR: PRInfo{Owner: owner, Repo: name, Number: 1000 + i, Title: fmt.Sprintf("Fix %s in module %d", []string{"login", "cache", "billing", "50%_off coupon", "search"}[i%5], i%97),
			Author: []string{"alice", "Bob", "carol-dev", "dave"}[i%4], URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, name, 1000+i)},
		Risk: []string{"high", "medium", "low", ""}[i%4], Model: "opus"}
	rv.Stats = Stats{Verified: i % 4, Uncertain: (i / 3) % 3, Refuted: (i / 5) % 2}
	switch k := i % 20; {
	case k == 0:
		rv.Status = "running"
	case k == 1:
		rv.Status, rv.Error = "error", "claude: the run failed\nstack…"
		if i%40 == 21 { // paused, then continued in another review: not failed
			rv.ResumedBy = rv.ID + "-resume"
		}
	case k == 2:
		rv.Status, rv.Error, rv.Stopped = "error", "Stopped by you", true
	case k <= 5: // finished and held for a person
		rv.Status, rv.Manual = "done", true
	case k == 6: // prism's own post failed
		rv.Status, rv.PostError = "done", "GitHub said 422"
	case k == 7: // finished, posting (not held)
		rv.Status = "done"
	default:
		rv.Status = "done"
		rv.Submitted = &Submitted{URL: rv.PR.URL, At: created.Add(3 * time.Minute).Format(time.RFC3339), Event: "COMMENT", Auto: k%2 == 0}
		if k == 19 {
			rv.Submitted.None = "nothing new"
		}
	}
	if i%7 == 3 {
		rv.Preset = &PresetInfo{Name: "quick"}
	}
	if heavy {
		for f := range 6 {
			rv.Findings = append(rv.Findings, &Finding{ID: fmt.Sprintf("f%d", f), Path: fmt.Sprintf("src/m%d/file%d.go", i%9, f), Line: 10 + f,
				Severity: "medium", Category: "bug", Title: "A finding title that says what is wrong", Status: "verified",
				Body: strings.Repeat("The body explains the problem and why it matters. ", 8), Comment: strings.Repeat("Comment text. ", 20)})
		}
		rv.Summary = strings.Repeat("This change does several things. ", 10)
		rv.Files = []*DiffFile{{Path: "src/a.go"}}
	}
	return rv
}

// seedPRState is the state recorded for the i-th review's pull request: open, merged, closed or nothing.
func seedPRState(i int) string {
	return []string{"", "open", "merged", "open", "closed", "", "open"}[i%7]
}

// seedReviews saves n reviews across repos repositories (not kept in memory) with their pull request states.
func seedReviews(t testing.TB, n, repos int, base time.Time) {
	t.Helper()
	for i := range n {
		rv := seedReview(i, repos, base, false)
		rv.save()
		if st := seedPRState(i); st != "" {
			if _, err := setPRState(rv.PR.Owner, rv.PR.Repo, rv.PR.Number, st, "", rv.created.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
	}
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
}
