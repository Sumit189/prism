package main

// The review list (GET /api/reviews) and the summary the Overview, the sidebar, Repositories and Insights read
// (GET /api/summary). Both are SQL on the reviews table's columns (storage.go): a page is one indexed keyset query,
// the tab counts one aggregate, the summary three statements, whatever the number of reviews. Nothing loads every
// review into Go or into the browser.
//
// A review in memory (running, or read lately) is live: its card replaces the stored one in what is served.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// listFrom joins each review to its pull request's state (prstate.go).
const listFrom = ` FROM reviews r LEFT JOIN pull_requests p ON p.repo = r.repo AND p.number = r.number`

// closedSQL: the pull request merged or closed, so the review can't be posted (prClosed).
const closedSQL = `coalesce(p.state IN ('merged', 'closed'), false)`

// resumedSQL: the review stopped and another continued it (resumed_by): that one carries on, so this one isn't failed.
const resumedSQL = `r.card->>'resumed_by' IS NOT NULL`

// listTabs are the Reviews page's tabs as SQL on reviews r joined to pull_requests p, the single source of the tab
// rules (STATUS_TABS in ui/app.js holds only their keys and labels): a review of a merged or closed pull request is
// only under Closed (and All), and Waiting to post is a finished, unposted review whose posting waits for a person
// (held). tabMatch is the same rule for a review in memory.
var listTabs = map[string]string{
	"":          `true`,
	"triage":    `r.status = 'done' AND NOT r.submitted AND r.held AND NOT ` + closedSQL,
	"running":   `r.status = 'running' AND NOT ` + closedSQL,
	"submitted": `r.submitted AND NOT ` + closedSQL,
	"failed":    `r.status = 'error' AND NOT ` + resumedSQL + ` AND NOT ` + closedSQL,
	"closed":    closedSQL,
}

// tabKeys is the order of the counts; "" is counted as "all".
var tabKeys = []string{"", "triage", "running", "submitted", "failed", "closed"}

// tabMatch is listTabs for a review's own fields.
func tabMatch(tab, status string, submitted, held, resumed bool, prState string) bool {
	closed := prClosed(prState)
	switch tab {
	case "triage":
		return status == "done" && !submitted && held && !closed
	case "running":
		return status == "running" && !closed
	case "submitted":
		return submitted && !closed
	case "failed":
		return status == "error" && !resumed && !closed
	case "closed":
		return closed
	}
	return true
}

// listQuery is what one GET /api/reviews asks for.
type listQuery struct {
	Status, Repo, Risk, Q string
	PR                    int // one pull request number, exactly (the palette's "open the latest review of")
	Limit                 int
	Cursor                *listCursor
}

// listCursor is the last row a page served; the next page starts strictly after it.
type listCursor struct {
	At time.Time
	ID string
}

func (c listCursor) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.At.UnixMicro(), 10) + "." + c.ID))
}

func parseCursor(s string) (*listCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		if us, id, ok := strings.Cut(string(b), "."); ok && id != "" {
			if n, err := strconv.ParseInt(us, 10, 64); err == nil {
				return &listCursor{time.UnixMicro(n), id}, nil
			}
		}
	}
	return nil, codeErr{400, "cursor is not one this server gave (next_cursor)"}
}

var risks = map[string]bool{"": true, "high": true, "medium": true, "low": true}

func listQueryOf(r *http.Request) (listQuery, error) {
	v := r.URL.Query()
	q := listQuery{Status: v.Get("status"), Repo: strings.ToLower(strings.TrimSpace(v.Get("repo"))), Risk: v.Get("risk"),
		Q: v.Get("q"), Limit: pageLimit(r, 50)}
	if _, ok := listTabs[q.Status]; !ok {
		return q, codeErr{400, "status must be one of triage, running, submitted, failed, closed (or none for all)"}
	}
	if !risks[q.Risk] {
		return q, codeErr{400, "risk must be high, medium or low"}
	}
	if s := v.Get("pr"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return q, codeErr{400, "pr must be a pull request number"}
		}
		q.PR = n
	}
	if s := v.Get("cursor"); s != "" {
		c, err := parseCursor(s)
		if err != nil {
			return q, err
		}
		q.Cursor = c
	}
	return q, nil
}

// likeEscape makes s match itself in a LIKE pattern.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// where is the filters but the tab and the cursor, as SQL conditions on r, and their arguments.
func (q listQuery) where() ([]string, []any) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if q.Repo != "" {
		add(`r.repo = $%d`, q.Repo)
	}
	if q.Risk != "" {
		add(`r.risk = $%d`, q.Risk)
	}
	if q.PR > 0 {
		add(`r.number = $%d`, q.PR)
	}
	// the search box: repository, PR number, title and author, case-insensitive; "#12" finds number 12 too
	if s := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(q.Q), "#")); s != "" {
		add(`r.search LIKE $%d`, "%"+likeEscaper.Replace(s)+"%")
	}
	return conds, args
}

// listPage is GET /api/reviews: a page of slim cards, the cursor for the next page ("" at the end), and on the first
// page the number of reviews under each tab for the same repository, risk and search.
type listPage struct {
	Items      []map[string]any `json:"items"`
	NextCursor string           `json:"next_cursor"`
	Counts     map[string]int   `json:"counts,omitempty"`
}

// cardSel is a row's slim card and its pull request's state.
const cardSel = `r.id, r.created_at, r.card, ` + prStateSQL

// scanCard reads a cardSel row: the stored card, or the live one for a review in memory, with its pull request's
// state; rv is the review in memory (nil when there is none).
func scanCard(row pgx.Rows) (c map[string]any, at time.Time, rv *Review, prState string, err error) {
	var id string
	var b []byte
	var stAt *time.Time
	if err = row.Scan(&id, &at, &b, &prState, &stAt); err != nil {
		return
	}
	store.Lock()
	rv = store.m[id]
	store.Unlock()
	if rv != nil {
		rv.mu.Lock()
		c = maps.Clone(rv.cardLocked())
		rv.mu.Unlock()
	} else if err = json.Unmarshal(b, &c); err != nil {
		return
	}
	maps.Copy(c, prStateFields(prState, stAt))
	return
}

func listReviews(q listQuery) (listPage, error) {
	sql, pageArgs := q.pageSQL()
	out := listPage{Items: []map[string]any{}}
	n := 0
	err := dbRows(sql, pageArgs, func(row pgx.Rows) error {
		c, at, rv, prState, err := scanCard(row)
		if err != nil {
			return err
		}
		if n++; n > q.Limit {
			return nil // the extra row: there is a next page
		}
		if n == q.Limit {
			out.NextCursor = listCursor{at, fmt.Sprint(c["id"])}.String()
		}
		if rv != nil { // live: it may have moved tab since it was saved
			rv.mu.Lock()
			ok := tabMatch(q.Status, rv.Status, rv.Submitted != nil, rv.heldLocked(), rv.ResumedBy != "", prState)
			rv.mu.Unlock()
			if !ok {
				return nil
			}
		}
		out.Items = append(out.Items, c)
		return nil
	})
	if err != nil {
		return out, err
	}
	if n <= q.Limit {
		out.NextCursor = ""
	}
	if q.Cursor == nil {
		out.Counts, err = countReviews(q)
	}
	return out, err
}

// pageSQL is the query for one page: the filters, the tab, after the cursor, newest first, one row more than the
// limit (to tell whether there is a next page).
func (q listQuery) pageSQL() (string, []any) {
	conds, args := q.where()
	conds = append(conds, listTabs[q.Status])
	if q.Cursor != nil {
		args = append(args, q.Cursor.At, q.Cursor.ID)
		conds = append(conds, fmt.Sprintf(`(r.created_at, r.id) < ($%d, $%d)`, len(args)-1, len(args)))
	}
	return `SELECT ` + cardSel + listFrom + ` WHERE ` + strings.Join(conds, ` AND `) +
		fmt.Sprintf(` ORDER BY r.created_at DESC, r.id DESC LIMIT %d`, q.Limit+1), args
}

// countSQL counts the reviews under each tab for the filters but the tab, in one aggregate.
func (q listQuery) countSQL() (string, []any) {
	conds, args := q.where()
	var sel []string
	for _, k := range tabKeys {
		sel = append(sel, `count(*) FILTER (WHERE `+listTabs[k]+`)`)
	}
	sql := `SELECT ` + strings.Join(sel, `, `) + listFrom
	if len(conds) > 0 {
		sql += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	return sql, args
}

// countReviews is the number of reviews under each tab ("all" for every one).
func countReviews(q listQuery) (map[string]int, error) {
	sql, args := q.countSQL()
	ns := make([]int, len(tabKeys))
	dest := make([]any, len(ns))
	for i := range ns {
		dest[i] = &ns[i]
	}
	if err := dbScan(sql, args, dest...); err != nil {
		return nil, err
	}
	out := map[string]int{}
	for i, k := range tabKeys {
		if k == "" {
			k = "all"
		}
		out[k] = ns[i]
	}
	return out, nil
}

// ---- the summary ----

// RepoSummary is one repository's reviews: how many, how many wait for a person, the newest, and the verifier's
// counts summed (with_findings: reviews with any finding counted).
type RepoSummary struct {
	Repo         string `json:"repo"` // as GitHub spells it (repo_name)
	Reviews      int    `json:"reviews"`
	Triage       int    `json:"triage"`
	LastAt       string `json:"last_at"`
	Verified     int    `json:"verified"`
	Uncertain    int    `json:"uncertain"`
	Refuted      int    `json:"refuted"`
	WithFindings int    `json:"with_findings"`
}

// DaySummary is the number of reviews created on one day, in the asker's time zone.
type DaySummary struct {
	Date    string `json:"date"` // YYYY-MM-DD
	Reviews int    `json:"reviews"`
}

// Summary is GET /api/summary.
type Summary struct {
	Total      int              `json:"total"`
	Triage     int              `json:"triage"`
	Last30     int              `json:"last_30"`     // created in the last 30 days
	Posted30   int              `json:"posted_30"`   // posted (or settled) in the last 30 days
	Verified30 int              `json:"verified_30"` // verified findings of the reviews created in the last 30 days
	Refuted30  int              `json:"refuted_30"`
	PerDay     []DaySummary     `json:"per_day"`   // the last 30 days, oldest first, today last
	Repos      []RepoSummary    `json:"repos"`     // newest review first
	Attention  []map[string]any `json:"attention"` // waiting to post (highest risk first), then failed in the last 7 days
	Latest     []map[string]any `json:"latest"`    // the newest reviews
	Recent     []map[string]any `json:"recent"`    // the reviews asked for by ?recent=, in that order
}

const (
	summaryAttention = 6
	summaryLatest    = 11 // the Overview shows 5 not already under Needs attention
	summaryRecent    = 8
)

// repoSummarySQL is every repository's counts, newest review first; $1 is 30 days ago. The name is one of its
// reviews' spellings (GitHub's names are case-insensitive; they all agree but for a rename's case).
var repoSummarySQL = `SELECT r.repo, max(r.repo_name), count(*),
	count(*) FILTER (WHERE ` + listTabs["triage"] + `), max(r.created_at), sum(r.verified), sum(r.uncertain), sum(r.refuted),
	count(*) FILTER (WHERE r.verified + r.uncertain + r.refuted > 0), count(*) FILTER (WHERE r.created_at > $1),
	count(*) FILTER (WHERE r.submitted_at > $1), coalesce(sum(r.verified) FILTER (WHERE r.created_at > $1), 0),
	coalesce(sum(r.refuted) FILTER (WHERE r.created_at > $1), 0)` + listFrom + `
	GROUP BY r.repo ORDER BY max(r.created_at) DESC, r.repo`

// summaryCardsSQL is Needs attention (waiting to post by risk then newest: tag 0; failed, not stopped or continued,
// since $1: tag 1), the newest reviews (tag 2) and the reviews whose ids are $2 (tag 3), in one statement.
var summaryCardsSQL = strings.Join([]string{
	fmt.Sprintf(`(SELECT 0 AS tag, %s%s WHERE %s ORDER BY CASE r.risk WHEN 'high' THEN 0 WHEN 'medium' THEN 1 WHEN 'low' THEN 2 ELSE 3 END,
		r.created_at DESC, r.id DESC LIMIT %d)`, cardSel, listFrom, listTabs["triage"], summaryAttention),
	fmt.Sprintf(`(SELECT 1, %s%s WHERE r.status = 'error' AND NOT r.stopped AND NOT `+resumedSQL+` AND r.created_at > $1 ORDER BY r.created_at DESC, r.id DESC LIMIT %d)`,
		cardSel, listFrom, summaryAttention),
	fmt.Sprintf(`(SELECT 2, %s%s ORDER BY r.created_at DESC, r.id DESC LIMIT %d)`, cardSel, listFrom, summaryLatest),
	fmt.Sprintf(`(SELECT 3, %s%s WHERE r.id = ANY($2))`, cardSel, listFrom),
}, ` UNION ALL `)

var tzRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+\-]*(/[A-Za-z0-9_+\-]+){0,2}$`)

// summary: tz is the IANA zone the days are counted in (UTC when absent or unknown); recent are review ids.
func summary(tz string, recent []string, now time.Time) (Summary, error) {
	out := Summary{PerDay: []DaySummary{}, Repos: []RepoSummary{}, Attention: []map[string]any{}, Latest: []map[string]any{}, Recent: []map[string]any{}}
	err := dbRows(repoSummarySQL, []any{now.Add(-30 * 24 * time.Hour)}, func(row pgx.Rows) error {
		var s RepoSummary
		var key string
		var last time.Time
		var c30, p30, v30, r30 int
		if err := row.Scan(&key, &s.Repo, &s.Reviews, &s.Triage, &last, &s.Verified, &s.Uncertain, &s.Refuted, &s.WithFindings,
			&c30, &p30, &v30, &r30); err != nil {
			return err
		}
		if s.Repo == "" {
			s.Repo = key
		}
		s.LastAt = last.UTC().Format(time.RFC3339)
		out.Repos = append(out.Repos, s)
		out.Total, out.Triage, out.Last30, out.Posted30 = out.Total+s.Reviews, out.Triage+s.Triage, out.Last30+c30, out.Posted30+p30
		out.Verified30, out.Refuted30 = out.Verified30+v30, out.Refuted30+r30
		return nil
	})
	if err != nil {
		return out, err
	}
	if out.PerDay, err = perDay(tz); err != nil {
		return out, err
	}
	// Needs attention, the newest reviews and the recent ones in one statement; tag says which list a row is for.
	if len(recent) > summaryRecent {
		recent = recent[:summaryRecent]
	}
	byID := map[string]map[string]any{}
	var failed []map[string]any
	err = dbRows(summaryCardsSQL, []any{now.Add(-7 * 24 * time.Hour), recent}, func(row pgx.Rows) error {
		var tag int
		c, _, _, _, err := scanCard(taggedRow{row, &tag})
		if err != nil {
			return err
		}
		switch tag {
		case 0:
			out.Attention = append(out.Attention, c)
		case 1:
			failed = append(failed, c)
		case 2:
			out.Latest = append(out.Latest, c)
		case 3:
			byID[fmt.Sprint(c["id"])] = c
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	out.Attention = append(out.Attention, failed...)
	if len(out.Attention) > summaryAttention {
		out.Attention = out.Attention[:summaryAttention]
	}
	for _, id := range recent {
		if c := byID[id]; c != nil {
			out.Recent = append(out.Recent, c)
		}
	}
	return out, nil
}

// taggedRow reads the leading tag into tag and the rest as a cardSel row.
type taggedRow struct {
	pgx.Rows
	tag *int
}

func (t taggedRow) Scan(dest ...any) error { return t.Rows.Scan(append([]any{t.tag}, dest...)...) }

// perDaySQL counts the reviews created on each of the last 30 days in the zone $1.
const perDaySQL = `WITH d AS (SELECT generate_series(date_trunc('day', now() AT TIME ZONE $1) - interval '29 days',
	  date_trunc('day', now() AT TIME ZONE $1), interval '1 day') AS day)
	SELECT to_char(d.day, 'YYYY-MM-DD'), count(r.id) FROM d LEFT JOIN reviews r
	  ON r.created_at >= d.day AT TIME ZONE $1 AND r.created_at < (d.day + interval '1 day') AT TIME ZONE $1
	GROUP BY d.day ORDER BY d.day`

// perDay counts the reviews created on each of the last 30 days in the time zone tz: one index range scan per day.
func perDay(tz string) ([]DaySummary, error) {
	if !tzRe.MatchString(tz) {
		tz = "UTC"
	}
	read := func(tz string) ([]DaySummary, error) {
		out := []DaySummary{}
		err := dbRows(perDaySQL, []any{tz}, func(row pgx.Rows) error {
			var d DaySummary
			err := row.Scan(&d.Date, &d.Reviews)
			out = append(out, d)
			return err
		})
		return out, err
	}
	out, err := read(tz)
	if err != nil && tz != "UTC" { // a zone Postgres doesn't know
		return read("UTC")
	}
	return out, err
}

func listRoutes(api registrar) {
	// The review list, newest first, a page at a time; see listQueryOf for the filters and listPage for the answer.
	api("GET /api/reviews", func(w http.ResponseWriter, r *http.Request) (any, error) {
		q, err := listQueryOf(r)
		if err != nil {
			return nil, err
		}
		return listReviews(q)
	})

	// What the Overview, the sidebar, Repositories and Insights show of the reviews, in three statements.
	api("GET /api/summary", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var recent []string
		for _, id := range strings.Split(r.URL.Query().Get("recent"), ",") {
			if id = strings.TrimSpace(id); id != "" {
				recent = append(recent, id)
			}
		}
		return summary(r.URL.Query().Get("tz"), recent, time.Now())
	})
}
