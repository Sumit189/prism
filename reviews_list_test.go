package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

var tok = map[string]string{"X-Token": "tok"}

type testPage struct {
	Items      []map[string]any `json:"items"`
	NextCursor string           `json:"next_cursor"`
	Counts     map[string]int   `json:"counts"`
}

func listGet(t *testing.T, h http.Handler, q string) testPage {
	t.Helper()
	w := do(t, h, "GET", "/api/reviews?"+q, "", tok)
	if w.Code != 200 {
		t.Fatalf("GET /api/reviews?%s: %d %s", q, w.Code, w.Body)
	}
	var p testPage
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// listAll pages through the list with ?limit=n and returns every item, failing on a repeated id.
func listAll(t *testing.T, h http.Handler, q string, n int) []map[string]any {
	t.Helper()
	var out []map[string]any
	seen := map[string]bool{}
	cursor := ""
	for range 10000 {
		p := listGet(t, h, fmt.Sprintf("%s&limit=%d&cursor=%s", q, n, url.QueryEscape(cursor)))
		if len(p.Items) > n {
			t.Fatalf("a page of %d items with limit %d", len(p.Items), n)
		}
		for _, c := range p.Items {
			id := c["id"].(string)
			if seen[id] {
				t.Fatalf("%s served twice (%s)", id, q)
			}
			seen[id] = true
			out = append(out, c)
		}
		if cursor = p.NextCursor; cursor == "" {
			return out
		}
	}
	t.Fatal("the cursor never ended")
	return nil
}

func ids(cs []map[string]any) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c["id"].(string))
	}
	return out
}

// ---- the UI's old client-side rules, on the cards, as ui/app.js had them before the list moved to the server ----

func oldPersonPosts(c map[string]any) bool {
	return c["status"] == "done" && c["submitted"] == nil && (c["manual"] == true || c["post_error"] != "")
}
func oldPRClosed(c map[string]any) bool {
	return c["pr_state"] == "merged" || c["pr_state"] == "closed"
}
func oldNeedsTriage(c map[string]any) bool {
	return oldPersonPosts(c) && !oldPRClosed(c)
}

var oldTabs = map[string]func(map[string]any) bool{
	"":          func(map[string]any) bool { return true },
	"triage":    oldNeedsTriage,
	"running":   func(c map[string]any) bool { return c["status"] == "running" && !oldPRClosed(c) },
	"submitted": func(c map[string]any) bool { return c["submitted"] != nil && !oldPRClosed(c) },
	"failed": func(c map[string]any) bool {
		return c["status"] == "error" && c["resumed_by"] == nil && !oldPRClosed(c)
	},
	"closed": oldPRClosed,
}

func filterCards(cs []map[string]any, f func(map[string]any) bool) []map[string]any {
	out := []map[string]any{}
	for _, c := range cs {
		if f(c) {
			out = append(out, c)
		}
	}
	return out
}

func repoOfCard(c map[string]any) string {
	pr := c["pr"].(map[string]any)
	return fmt.Sprint(pr["owner"], "/", pr["repo"])
}

// The old list: every review, newest first (what GET /api/reviews returned before it paged).
func oldList(t *testing.T, h http.Handler) []map[string]any { return listAll(t, h, "", 100) }

// Each tab's rows and count are the UI's old rule applied to the whole list; so are the repository, risk and search
// filters, and the counts under them.
func TestListTabsMatchOldRules(t *testing.T) {
	h := authServer(t)
	seedReviews(t, 260, 7, time.Now())
	all := oldList(t, h)
	if len(all) != 260 {
		t.Fatalf("%d reviews", len(all))
	}
	for i := 1; i < len(all); i++ { // newest first, ties by id
		if a, b := all[i-1]["created_at"].(string), all[i]["created_at"].(string); a < b {
			t.Fatalf("out of order at %d: %s < %s", i, a, b)
		}
	}
	type filter struct {
		q    string
		keep func(map[string]any) bool
	}
	filters := []filter{
		{"", func(map[string]any) bool { return true }},
		{"repo=ACME/repo03", func(c map[string]any) bool { return strings.EqualFold(repoOfCard(c), "acme/repo03") }},
		{"risk=high", func(c map[string]any) bool { return c["risk"] == "high" }},
		{"q=" + url.QueryEscape("BILLING"), func(c map[string]any) bool {
			return strings.Contains(strings.ToLower(c["pr"].(map[string]any)["title"].(string)), "billing")
		}},
	}
	for _, f := range filters {
		base := filterCards(all, f.keep)
		first := listGet(t, h, f.q)
		for tab, rule := range oldTabs {
			want := ids(filterCards(base, rule))
			got := ids(listAll(t, h, f.q+"&status="+tab, 9))
			if !slices.Equal(got, want) {
				t.Errorf("%s tab %q: %d rows, want %d", f.q, tab, len(got), len(want))
			}
			key := tab
			if key == "" {
				key = "all"
			}
			if first.Counts[key] != len(want) {
				t.Errorf("%s count %q = %d, want %d", f.q, key, first.Counts[key], len(want))
			}
		}
	}
	// every tab is exercised by the seed, and tabMatch (the same rules for a review in memory) agrees on every card
	for tab, rule := range oldTabs {
		if len(filterCards(all, rule)) == 0 {
			t.Errorf("the seed has nothing under %q", tab)
		}
		for _, c := range all {
			prState, _ := c["pr_state"].(string)
			held := c["manual"] == true || c["post_error"] != ""
			if got := tabMatch(tab, c["status"].(string), c["submitted"] != nil, held, c["resumed_by"] != nil, prState); got != rule(c) {
				t.Errorf("tabMatch(%q) on %s = %v, want %v", tab, c["id"], got, rule(c))
			}
		}
	}
}

// The search matches the repository, the number (with or without #), the title and the author, in any case; LIKE's
// wildcards are plain characters.
func TestListSearch(t *testing.T) {
	h := authServer(t)
	seedReviews(t, 60, 5, time.Now())
	n := func(q string) int { return len(listAll(t, h, "q="+url.QueryEscape(q), 100)) }
	cases := map[string]int{
		"repo02":        12, // the repository
		"ACME-LABS/":    20, // owner, any case
		"#1007":         1,  // the number
		"1007":          1,
		"carol-DEV":     15, // the author
		"50%_off":       12, // a title with % and _ in it
		"50%":           12,
		"5_%":           0, // _ and % are not wildcards
		"zzz-not-there": 0,
		"   ":           60, // blank is no search
	}
	for q, want := range cases {
		if got := n(q); got != want {
			t.Errorf("q=%q: %d, want %d", q, got, want)
		}
	}
}

// Pages never repeat or skip a review, also while new reviews arrive between them, and ties on created_at are broken
// by id.
func TestListCursorWithInserts(t *testing.T) {
	h := authServer(t)
	base := time.Now().Add(-time.Hour)
	seedReviews(t, 40, 3, base)
	same := base.Add(-30 * time.Second) // five reviews created at the same instant
	for i := range 5 {
		rv := seedReview(100+i, 3, base, false)
		rv.created, rv.CreatedAt = same, same.Format(time.RFC3339)
		rv.save()
	}
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	if n := len(listAll(t, h, "", 100)); n != 45 {
		t.Fatalf("%d reviews", n)
	}
	for _, tab := range []string{"", "submitted", "closed"} {
		want := ids(listAll(t, h, "status="+tab, 100)) // before anything new arrives
		var got []string
		cursor := ""
		for page := 0; ; page++ {
			p := listGet(t, h, fmt.Sprintf("status=%s&limit=4&cursor=%s", tab, url.QueryEscape(cursor)))
			got = append(got, ids(p.Items)...)
			// a new review, the newest of all, lands before the next page is read
			now := time.Now()
			fresh := seedReview(1000+page+len(tab)*100, 3, now, false)
			fresh.created, fresh.CreatedAt = now, now.Format(time.RFC3339)
			fresh.save()
			if cursor = p.NextCursor; cursor == "" {
				break
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("tab %q: pages gave %d ids, want %d\n got %v\nwant %v", tab, len(got), len(want), got, want)
		}
	}
}

// A review in memory is served live: its card replaces the stored one, and it moves tab with its live state.
func TestListLiveOverride(t *testing.T) {
	h := authServer(t)
	seedReviews(t, 30, 3, time.Now())
	rv := getReview("seed-00020") // stored running (20 % 20 == 0)
	rv.mu.Lock()
	rv.Status, rv.PR.Title = "error", "Live title" // not saved yet
	rv.mu.Unlock()
	p := listGet(t, h, "")
	var got map[string]any
	for _, c := range p.Items {
		if c["id"] == "seed-00020" {
			got = c
		}
	}
	if got == nil || got["status"] != "error" || got["pr"].(map[string]any)["title"] != "Live title" {
		t.Fatalf("not live: %v", got)
	}
	if _, ok := got["pr_state"]; !ok {
		t.Fatal("the live card lost its pull request state")
	}
	for _, c := range listAll(t, h, "status=running", 100) {
		if c["id"] == "seed-00020" {
			t.Fatal("a review that ended still shows under Running")
		}
	}
}

// ?limit is clamped to 1..100, bad parameters are 400s, and only the first page carries the counts.
func TestListLimitsAndErrors(t *testing.T) {
	h := authServer(t)
	seedReviews(t, 130, 3, time.Now())
	for q, want := range map[string]int{"limit=0": 1, "limit=-5": 1, "limit=1000": 100, "limit=abc": 50, "": 50, "limit=7": 7} {
		if p := listGet(t, h, q); len(p.Items) != want {
			t.Errorf("%s: %d items, want %d", q, len(p.Items), want)
		}
	}
	for _, q := range []string{"status=nope", "risk=extreme", "cursor=!!!", "cursor=" + url.QueryEscape("bm90LWEtY3Vyc29y"), "pr=x"} {
		if w := do(t, h, "GET", "/api/reviews?"+q, "", tok); w.Code != 400 {
			t.Errorf("%s: %d", q, w.Code)
		}
	}
	p := listGet(t, h, "limit=10")
	if p.Counts == nil || p.NextCursor == "" {
		t.Fatalf("first page: %+v", p.Counts)
	}
	if next := listGet(t, h, "limit=10&cursor="+url.QueryEscape(p.NextCursor)); next.Counts != nil {
		t.Fatal("a later page counted again")
	}
	if p := listGet(t, h, "repo=Zeta_Org/Repo02&pr=1002&limit=1"); len(p.Items) != 1 || p.Items[0]["id"] != "seed-00002" {
		t.Fatalf("pr: %v", ids(p.Items))
	}
}

// The slim card has what a row shows: an error is one line, and nothing of the full review (findings, files).
func TestListSlimCard(t *testing.T) {
	h := authServer(t)
	seedReviews(t, 3, 1, time.Now())
	for _, c := range listGet(t, h, "").Items {
		if c["id"] == "seed-00001" && c["error"] != "claude: the run failed" {
			t.Fatalf("error: %q", c["error"])
		}
		for _, k := range []string{"findings", "files", "summary_body", "explainer"} {
			if _, ok := c[k]; ok {
				t.Fatalf("the row carries %s", k)
			}
		}
	}
}

// ---- the summary against the Overview, sidebar and Repositories' old computations over the whole list ----

func within(iso string, d time.Duration, now time.Time) bool {
	at, err := time.Parse(time.RFC3339, iso)
	return err == nil && now.Sub(at) < d
}

func TestSummaryMatchesOldComputation(t *testing.T) {
	h := authServer(t)
	now := time.Now()
	seedReviews(t, 900, 9, now) // 900 minutes: 15 hours of reviews
	for i := range 40 {         // and some months back
		rv := seedReview(2000+i, 9, now.Add(-time.Duration(i)*24*time.Hour-2*time.Hour), false)
		rv.save()
	}
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	all := oldList(t, h)
	got, err := summary("UTC", []string{"seed-00005", "nope", "seed-00002"}, now)
	if err != nil {
		t.Fatal(err)
	}
	num := func(c map[string]any, k string) int {
		v, _ := c["counts"].(map[string]any)[k].(float64)
		return int(v)
	}
	tri := filterCards(all, oldNeedsTriage)
	var last30, posted30, v30, r30 int
	for _, c := range all {
		if within(c["created_at"].(string), 30*24*time.Hour, now) {
			last30++
			v30 += num(c, "verified")
			r30 += num(c, "refuted")
		}
		if s, ok := c["submitted"].(map[string]any); ok && within(s["at"].(string), 30*24*time.Hour, now) {
			posted30++
		}
	}
	if got.Total != len(all) || got.Triage != len(tri) || got.Last30 != last30 || got.Posted30 != posted30 || got.Verified30 != v30 || got.Refuted30 != r30 {
		t.Errorf("totals: %+v\nwant total %d triage %d last30 %d posted30 %d v30 %d r30 %d", got, len(all), len(tri), last30, posted30, v30, r30)
	}
	// repositories, newest review first, with their counts
	type repoRow struct {
		name                  string
		n, t, v, u, rf, withF int
	}
	var order []string
	rows := map[string]*repoRow{}
	for _, c := range all {
		k := repoOfCard(c)
		if rows[k] == nil {
			rows[k] = &repoRow{name: k}
			order = append(order, k)
		}
		r := rows[k]
		r.n++
		if oldNeedsTriage(c) {
			r.t++
		}
		r.v, r.u, r.rf = r.v+num(c, "verified"), r.u+num(c, "uncertain"), r.rf+num(c, "refuted")
		if num(c, "verified")+num(c, "uncertain")+num(c, "refuted") > 0 {
			r.withF++
		}
	}
	if len(got.Repos) != len(order) {
		t.Fatalf("%d repos, want %d", len(got.Repos), len(order))
	}
	for i, k := range order {
		g, w := got.Repos[i], rows[k]
		if g.Repo != w.name || g.Reviews != w.n || g.Triage != w.t || g.Verified != w.v || g.Uncertain != w.u || g.Refuted != w.rf || g.WithFindings != w.withF {
			t.Errorf("repo %d: %+v, want %+v", i, g, *w)
		}
	}
	// Needs attention: waiting to post by risk then newest, then failed in the last 7 days; then the latest
	risk := map[any]int{"high": 0, "medium": 1, "low": 2}
	rank := func(c map[string]any) int {
		if r, ok := risk[c["risk"]]; ok {
			return r
		}
		return 3
	}
	att := slices.Clone(tri)
	sort.SliceStable(att, func(i, j int) bool {
		if rank(att[i]) != rank(att[j]) {
			return rank(att[i]) < rank(att[j])
		}
		return att[i]["created_at"].(string) > att[j]["created_at"].(string)
	})
	att = append(att, filterCards(all, func(c map[string]any) bool {
		return c["status"] == "error" && c["stopped"] != true && within(c["created_at"].(string), 7*24*time.Hour, now)
	})...)
	att = att[:min(6, len(att))]
	if g, w := ids(got.Attention), ids(att); !slices.Equal(g, w) {
		t.Errorf("attention: %v, want %v", g, w)
	}
	attIDs := map[string]bool{}
	for _, c := range att {
		attIDs[c["id"].(string)] = true
	}
	latest := filterCards(all, func(c map[string]any) bool { return !attIDs[c["id"].(string)] })[:5]
	gl := filterCards(got.Latest, func(c map[string]any) bool { return !attIDs[c["id"].(string)] })
	if g, w := ids(gl[:5]), ids(latest); !slices.Equal(g, w) {
		t.Errorf("latest: %v, want %v", g, w)
	}
	if g := ids(got.Recent); !slices.Equal(g, []string{"seed-00005", "seed-00002"}) {
		t.Errorf("recent: %v", g)
	}
	// reviews per day (UTC): the last 30 days, oldest first
	if len(got.PerDay) != 30 || got.PerDay[29].Date != now.UTC().Format("2006-01-02") {
		t.Fatalf("per day: %+v", got.PerDay)
	}
	perDay := map[string]int{}
	for _, c := range all {
		at, _ := time.Parse(time.RFC3339, c["created_at"].(string))
		perDay[at.UTC().Format("2006-01-02")]++
	}
	for _, d := range got.PerDay {
		if d.Reviews != perDay[d.Date] {
			t.Errorf("%s: %d reviews, want %d", d.Date, d.Reviews, perDay[d.Date])
		}
	}
	// another zone shifts the days; a zone Postgres doesn't know is UTC
	if z, err := summary("Asia/Kolkata", nil, now); err != nil || len(z.PerDay) != 30 || z.PerDay[29].Date != now.In(mustZone(t, "Asia/Kolkata")).Format("2006-01-02") {
		t.Errorf("Asia/Kolkata: %v %+v", err, z.PerDay[29:])
	}
	if z, err := summary("Mars/Olympus", nil, now); err != nil || len(z.PerDay) != 30 {
		t.Errorf("unknown zone: %v", err)
	}
	if z, err := summary("'; DROP TABLE reviews; --", nil, now); err != nil || len(z.PerDay) != 30 {
		t.Errorf("odd zone: %v", err)
	}
	if w := do(t, h, "GET", "/api/summary?tz=UTC&recent=seed-00001", "", tok); w.Code != 200 || !strings.Contains(w.Body.String(), `"recent":[{`) {
		t.Fatalf("GET /api/summary: %d %s", w.Code, w.Body.String()[:min(200, w.Body.Len())])
	}
}

func mustZone(t *testing.T, name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	return l
}

// Two reviews of one pull request started in the same second: the later one is the newest, and the earlier one
// points at it. CreatedAt has whole seconds and the database the fraction, so newerReview compares the fraction.
func TestNewerReviewSameSecond(t *testing.T) {
	authServer(t)
	base := time.Date(2026, 12, 22, 3, 6, 6, 0, time.UTC)
	mk := func(id string, ms int) *Review {
		at := base.Add(time.Duration(ms) * time.Millisecond)
		rv := &Review{ID: id, Status: "done", CreatedAt: at.Format(time.RFC3339), created: at, PR: PRInfo{Owner: "acme", Repo: "web", Number: 22}}
		putReview(t, rv)
		return rv
	}
	first, second := mk("acme-web-22-x", 401), mk("acme-web-22-x-2", 931)
	if got := newerReview(second); got != "" {
		t.Fatalf("the newest review points at %q", got)
	}
	if got := newerReview(first); got != second.ID {
		t.Fatalf("the earlier review points at %q, want %s", got, second.ID)
	}
}
