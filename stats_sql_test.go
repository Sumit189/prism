package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- the old computation of GET /api/stats, kept here as the oracle the SQL aggregate must match ----
// It loaded every decision of the window into Go, kept the latest per (review, fingerprint) and folded them with
// categoryStats.

func oldRecentDecisionsByRepo() map[string][]Decision {
	by := map[string][]Decision{}
	dbRows(`SELECT repo, body FROM decisions WHERE at >= $1 ORDER BY id`, []any{decisionsSince()}, func(r pgx.Rows) error {
		var repo string
		var b []byte
		if err := r.Scan(&repo, &b); err != nil {
			return err
		}
		var d Decision
		if err := json.Unmarshal(b, &d); err != nil {
			return err
		}
		by[repo] = append(by[repo], d)
		return nil
	})
	for k, ds := range by {
		by[k] = latestDecisions(ds)
	}
	return by
}

func oldRepoStats(repo string, ds []Decision) RepoStats {
	cats := categoryStats(ds)
	out := RepoStats{Repo: repo, Days: decisionWindowDays, Decisions: len(ds), Total: CategoryStat{Category: "all"}, Categories: []CategoryStat{}}
	for _, k := range sortedKeys(cats) {
		c := cats[k]
		out.Categories = append(out.Categories, c)
		out.Total.add(c)
	}
	out.Total.PostRate, out.Total.Prior = ratio(out.Total.Posted, out.Total.Surfaced), 1
	return out
}

func oldAllRepoStats() AllStats {
	out := AllStats{Days: decisionWindowDays, Total: CategoryStat{Category: "all"}, Categories: []CategoryStat{}, ByRepo: []RepoStats{}}
	cats := map[string]*CategoryStat{}
	by := oldRecentDecisionsByRepo()
	for _, k := range sortedKeys(by) {
		ds := by[k]
		name := k
		if len(ds) > 0 && strings.EqualFold(ds[0].Repo, k) {
			name = ds[0].Repo
		}
		rs := oldRepoStats(name, ds)
		out.ByRepo = append(out.ByRepo, rs)
		out.Decisions += rs.Decisions
		out.Total.add(rs.Total)
		for _, c := range rs.Categories {
			if cats[c.Category] == nil {
				cats[c.Category] = &CategoryStat{Category: c.Category}
			}
			cats[c.Category].add(c)
		}
	}
	for _, k := range sortedKeys(cats) {
		c := *cats[k]
		c.PostRate, c.Prior = ratio(c.Posted, c.Surfaced), 1
		out.Categories = append(out.Categories, c)
	}
	out.Total.PostRate, out.Total.Prior = ratio(out.Total.Posted, out.Total.Surfaced), 1
	return out
}

// seedDecisions adds a deterministic mix: repositories spelled two ways, every outcome and category (and none),
// findings decided more than once (the latest wins), enough per category to demote and boost, and rows outside the
// window.
func seedDecisions(t testing.TB, n int) {
	t.Helper()
	outcomes := []string{"posted", "posted_edited", "skipped", "dismissed", "addressed", "resolved", "disputed", "conceded", "ignored", "skipped", "skipped", "posted", "accepted"}
	cats := []string{"bug", "security", "tests", "convention", "", "performance"}
	now := time.Now()
	var batch []Decision
	flush := func() {
		by := map[string][]Decision{}
		for _, d := range batch {
			by[d.Repo] = append(by[d.Repo], d)
		}
		for repo, ds := range by {
			if err := appendDecisions(repo, ds...); err != nil {
				t.Fatal(err)
			}
		}
		batch = nil
	}
	for i := range n {
		repo := fmt.Sprintf("Acme/Svc%02d", i%13)
		if i%5 == 0 {
			repo = strings.ToLower(repo) // the same repository, spelled another way
		}
		age := time.Duration(i%120) * 24 * time.Hour // some fall outside the 90 days
		d := Decision{At: now.Add(-age).Format(time.RFC3339), Repo: repo, ReviewID: fmt.Sprintf("rv%d", i%57), Fingerprint: fmt.Sprintf("fp%d", i%41),
			Category: cats[(i/3)%len(cats)], Outcome: outcomes[(i*7)%len(outcomes)], Title: "t"}
		if i%11 == 0 {
			d.Category = "bug"
			d.Outcome = "skipped" // a demoted category somewhere
		}
		batch = append(batch, d)
		if len(batch) == 500 {
			flush()
		}
	}
	flush()
	for i := range 10 { // a category the team never posts (demoted) and one it always posts (ranked higher)
		at := now.Format(time.RFC3339)
		batch = append(batch, Decision{At: at, Repo: "Acme/Quiet", ReviewID: "q", Fingerprint: fmt.Sprint("q", i), Category: "tests", Outcome: "skipped"},
			Decision{At: at, Repo: "Acme/Loud", ReviewID: "l", Fingerprint: fmt.Sprint("l", i), Category: "bug", Outcome: "posted"})
	}
	flush()
}

// The SQL aggregate gives the same stats as the old Go computation, for every repository and for each one.
func TestStatsSQLMatchesOldComputation(t *testing.T) {
	h := authServer(t)
	seedDecisions(t, 4000)
	got, err := allRepoStats()
	if err != nil {
		t.Fatal(err)
	}
	want := oldAllRepoStats()
	if !reflect.DeepEqual(got, want) {
		gb, _ := json.MarshalIndent(got, "", " ")
		wb, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("all repositories differ:\n got %s\nwant %s", gb, wb)
	}
	if want.Decisions == 0 || len(want.ByRepo) < 10 {
		t.Fatalf("the seed decided too little: %+v", want)
	}
	demoted, boosted := false, false
	for _, rs := range want.ByRepo {
		for _, c := range rs.Categories {
			demoted, boosted = demoted || c.Demote != "", boosted || c.Prior > 1
		}
	}
	if !demoted || !boosted {
		t.Errorf("the seed demotes (%v) or boosts (%v) nothing", demoted, boosted)
	}
	for _, repo := range []string{"Acme/Svc03", "acme/svc07", "ACME/SVC12", "acme/none"} {
		got, err := repoStats(repo)
		if err != nil {
			t.Fatal(err)
		}
		if want := oldRepoStats(repo, recentDecisions(repo)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", repo, got, want)
		}
	}
	// and over HTTP, the same JSON as before
	w := do(t, h, "GET", "/api/stats", "", tok)
	wb, _ := json.Marshal(want)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != string(wb) {
		t.Fatalf("GET /api/stats: %d", w.Code)
	}
}

// The SQL list of posted outcomes is postedOutcome's, both ways.
func TestPostedOutcomesMatch(t *testing.T) {
	for _, o := range []string{"posted", "posted_edited", "addressed", "resolved", "disputed", "conceded", "ignored", "dismissed", "accepted", "skipped", ""} {
		if inSQL := strings.Contains(postedOutcomes, "'"+o+"'"); inSQL != postedOutcome(o) {
			t.Errorf("%q: in postedOutcomes %v, postedOutcome %v", o, inSQL, postedOutcome(o))
		}
	}
	for _, q := range strings.Split(postedOutcomes, ",") {
		if o := strings.Trim(strings.TrimSpace(q), "'"); !postedOutcome(o) {
			t.Errorf("postedOutcomes lists %q, postedOutcome doesn't", o)
		}
	}
}
