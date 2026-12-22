package main

// Decisions: what happened to each finding (posted, edited, skipped, dismissed, and later addressed, resolved,
// disputed or ignored on GitHub). One row per decision in the decisions table. They feed the
// Insights page, the per-category priors the gates use (a kind of finding the team keeps skipping is no longer
// preselected), and the evidence dreaming consolidates learnings from. Insights and the priors count every row;
// dreaming reads only rows of pull requests merged into their repository's main branch (loadLearnableDecisions).

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Decision is one human label on one surfaced finding: what the user did with it. Every precision loop in the
// literature (AutoCommenter, uReview, BitsAI, Bugbot) is built on this label, and prism gets it from the submit
// it already does. Rows are added to the decisions table; the latest row per
// (review, fingerprint) wins, so "Submit again" or a later "addressed" relabels instead of double-counting.
type Decision struct {
	At            string  `json:"at"`
	Repo          string  `json:"repo"` // owner/name
	PR            int     `json:"pr"`
	ReviewID      string  `json:"review_id"`
	HeadSHA       string  `json:"head_sha,omitempty"` // the head the finding was posted against (for "addressed")
	FindingID     string  `json:"finding_id"`
	Fingerprint   string  `json:"fingerprint"`
	Path          string  `json:"path"`
	Line          int     `json:"line"`
	StartLine     int     `json:"start_line,omitempty"`
	Title         string  `json:"title"`
	Text          string  `json:"text,omitempty"` // the finding body, clipped: dismissal similarity compares against it
	Category      string  `json:"category"`
	Severity      string  `json:"severity"`
	Status        string  `json:"status"`
	Confidence    float64 `json:"confidence"`
	Checks        *Checks `json:"checks,omitempty"`
	Preset        string  `json:"preset,omitempty"`
	Outcome       string  `json:"outcome"` // posted | posted_edited | skipped | dismissed | addressed | resolved | disputed | ignored | conceded
	EditRatio     float64 `json:"edit_ratio,omitempty"`
	Event         string  `json:"event,omitempty"`  // the submitted review's event
	Reason        string  `json:"reason,omitempty"` // dismiss-and-teach text, or a disputed thread's reply
	By            string  `json:"by,omitempty"`     // who replied (watcher)
	Source        string  `json:"source,omitempty"` // "watch" when the PR watcher recorded it
	HasSuggestion bool    `json:"has_suggestion,omitempty"`
	HasFlow       bool    `json:"has_flow,omitempty"`
	CrossRepo     bool    `json:"cross_repo,omitempty"`
	Proposed      []Fact  `json:"proposed,omitempty"` // catalog facts the teach text suggests (never applied by prism)
}

// appendDecisions adds the rows of one action in one statement, so they land together.
func appendDecisions(repo string, ds ...Decision) error {
	if len(ds) == 0 {
		return nil
	}
	ctx, cancel := dbCtx()
	defer cancel()
	b := &pgx.Batch{}
	for _, d := range ds {
		at, err := time.Parse(time.RFC3339, d.At)
		if err != nil {
			at = time.Now()
		}
		body, _ := json.Marshal(d)
		b.Queue(`INSERT INTO decisions (repo, at, body) VALUES ($1, $2, $3)`, strings.ToLower(repo), at, string(body))
	}
	return pool().SendBatch(ctx, b).Close()
}

// loadDecisions returns the repository's rows at or after since (zero time = all), oldest first.
func loadDecisions(repo string, since time.Time) []Decision {
	ds, err := queryDecisions(repo, since)
	if err != nil {
		log.Printf("decisions of %s: %v", repo, err)
	}
	return ds
}

// queryDecisions is loadDecisions with its error: a review must not take a dropped database for "no history" and run
// without the team's calibration and dismissed lessons (it fails and is retried instead).
func queryDecisions(repo string, since time.Time) ([]Decision, error) {
	return dbJSONs[Decision](`SELECT body FROM decisions WHERE repo = $1 AND at >= $2 ORDER BY id`, strings.ToLower(repo), since)
}

// add sums another category's counts into c (rates are recomputed by the caller).
func (c *CategoryStat) add(o CategoryStat) {
	c.Surfaced += o.Surfaced
	c.Posted += o.Posted
	c.Edited += o.Edited
	c.Dismissed += o.Dismissed
	c.Accepted += o.Accepted
	c.Skipped += o.Skipped
	c.Addressed += o.Addressed
	c.Resolved += o.Resolved
	c.Disputed += o.Disputed
	c.Conceded += o.Conceded
	c.Ignored += o.Ignored
}

// latestDecisions keeps the last row per (review, fingerprint), in order of first appearance.
func latestDecisions(ds []Decision) []Decision {
	idx := map[string]int{}
	var out []Decision
	for _, d := range ds {
		k := d.ReviewID + "|" + d.Fingerprint
		if i, ok := idx[k]; ok {
			out[i] = d
			continue
		}
		idx[k] = len(out)
		out = append(out, d)
	}
	return out
}

// decisionWindowDays is how far back the pipeline, dreaming and Insights look at decisions.
const decisionWindowDays = 90

func decisionsSince() time.Time { return time.Now().AddDate(0, 0, -decisionWindowDays) }

// recentDecisions is what the pipeline learns from: the last decisionWindowDays, one row per finding.
func recentDecisions(repo string) []Decision {
	return latestDecisions(loadDecisions(repo, decisionsSince()))
}

// RepoStats is GET /api/stats for one repository: its category rates over the last 90 days and their sum.
type RepoStats struct {
	Repo       string         `json:"repo"`
	Days       int            `json:"days"`
	Decisions  int            `json:"decisions"`
	Total      CategoryStat   `json:"total"`
	Categories []CategoryStat `json:"categories"`
}

// repoStatsOf sums a repository's categories (each finished by finishCategory) into its stats.
func repoStatsOf(repo string, cats map[string]CategoryStat) RepoStats {
	out := RepoStats{Repo: repo, Days: decisionWindowDays, Total: CategoryStat{Category: "all"}, Categories: []CategoryStat{}}
	for _, k := range sortedKeys(cats) {
		c := cats[k]
		out.Categories = append(out.Categories, c)
		out.Total.add(c)
		out.Decisions += c.Surfaced // every decision counts once, in its category
	}
	out.Total.PostRate, out.Total.Prior = ratio(out.Total.Posted, out.Total.Surfaced), 1
	return out
}

// AllStats is GET /api/stats without a repo: every repository's stats (by_repo, by name) and their sum. Category
// priors and demotions are per repository, so they are only in by_repo.
type AllStats struct {
	Days       int            `json:"days"`
	Decisions  int            `json:"decisions"`
	Total      CategoryStat   `json:"total"`
	Categories []CategoryStat `json:"categories"`
	ByRepo     []RepoStats    `json:"by_repo"`
}

// postedOutcomes are the outcomes that count as posted (postedOutcome), for SQL. A test keeps the two the same.
const postedOutcomes = `'posted', 'posted_edited', 'addressed', 'resolved', 'disputed', 'conceded', 'ignored'`

// statsSQL is categoryStats over recentDecisions, for every repository at once, in Postgres: the latest row per
// (repository, review, fingerprint) (latestDecisions), then one count per outcome for each repository and category.
// name is the repository as GitHub spells it: the latest row of the finding decided first in the window, as the
// first decision latestDecisions keeps. %s narrows it to one repository.
const statsSQL = `WITH w AS (
  SELECT DISTINCT ON (repo, coalesce(body->>'review_id', ''), coalesce(body->>'fingerprint', ''))
    repo, coalesce(body->>'repo', '') AS name, coalesce(body->>'category', '') AS category, coalesce(body->>'outcome', '') AS outcome,
    min(id) OVER (PARTITION BY repo, coalesce(body->>'review_id', ''), coalesce(body->>'fingerprint', '')) AS first_id
  FROM decisions WHERE at >= $1 %s
  ORDER BY repo, coalesce(body->>'review_id', ''), coalesce(body->>'fingerprint', ''), id DESC
), l AS (
  SELECT repo, category, outcome, first_value(name) OVER (PARTITION BY repo ORDER BY first_id) AS name FROM w
)
SELECT repo, min(name), category, count(*),
  count(*) FILTER (WHERE outcome IN (` + postedOutcomes + `)),
  count(*) FILTER (WHERE outcome = 'posted_edited'), count(*) FILTER (WHERE outcome = 'dismissed'),
  count(*) FILTER (WHERE outcome = 'skipped'), count(*) FILTER (WHERE outcome = 'addressed'),
  count(*) FILTER (WHERE outcome = 'resolved'), count(*) FILTER (WHERE outcome = 'disputed'),
  count(*) FILTER (WHERE outcome = 'conceded'), count(*) FILTER (WHERE outcome = 'ignored'),
  count(*) FILTER (WHERE outcome = 'accepted')
FROM l GROUP BY repo, category`

// statsCache keeps statsByRepo's answers. The aggregate reads every decision of the window (hundreds of milliseconds
// at a few hundred thousand rows) and the Overview, Insights and Repositories ask for it on every visit, while its
// answer changes only when a decision is added or the oldest ones leave the window. So each answer is kept with its
// mark: the newest decision's id and the oldest decision still in the window. A read whose mark is the same gets the
// kept answer (the same rows give the same answer); otherwise it computes again. Decisions are only ever added; the
// time limit bounds what a change made some other way would leave stale.
var statsCache = struct {
	sync.Mutex
	m map[string]statsEntry
}{m: map[string]statsEntry{}}

type statsEntry struct {
	mark  string
	at    time.Time
	cats  map[string]map[string]CategoryStat
	names map[string]string
}

const statsKeep = 2 * time.Minute

// forgetStats drops the kept answers: decisions were moved or deleted (a repository renamed or purged), which the
// key, built for appends, doesn't see.
func forgetStats() {
	statsCache.Lock()
	clear(statsCache.m)
	statsCache.Unlock()
}

// statsByRepo runs statsSQL (repo "" for every repository): each stored repository's finished categories, and its
// name as GitHub spells it. The maps may be shared with other callers (statsCache): read them, never change them.
func statsByRepo(repo string) (map[string]map[string]CategoryStat, map[string]string, error) {
	since, key := decisionsSince(), strings.ToLower(repo)
	// current_schema tells databases apart (each test has its own)
	markSQL, markArgs := `SELECT current_schema(), coalesce(max(id), 0), (SELECT min(at) FROM decisions WHERE at >= $1) FROM decisions`, []any{since}
	if repo != "" {
		markSQL, markArgs = `SELECT current_schema(), coalesce(max(id), 0), (SELECT min(at) FROM decisions WHERE repo = $2 AND at >= $1) FROM decisions`, append(markArgs, key)
	}
	var schema string
	var maxID int64
	var oldest *time.Time
	mark := ""
	if dbScan(markSQL, markArgs, &schema, &maxID, &oldest) == nil {
		mark = fmt.Sprint(schema, maxID, oldest)
		statsCache.Lock()
		e, ok := statsCache.m[key]
		statsCache.Unlock()
		if ok && e.mark == mark && time.Since(e.at) < statsKeep {
			return e.cats, e.names, nil
		}
	}
	cats, names, err := statsQuery(repo, since)
	if err == nil && mark != "" {
		statsCache.Lock()
		statsCache.m[key] = statsEntry{mark, time.Now(), cats, names}
		statsCache.Unlock()
	}
	return cats, names, err
}

// statsQuery is statsSQL itself, over the decisions at or after since.
func statsQuery(repo string, since time.Time) (map[string]map[string]CategoryStat, map[string]string, error) {
	q, args := fmt.Sprintf(statsSQL, ""), []any{since}
	if repo != "" {
		q, args = fmt.Sprintf(statsSQL, "AND repo = $2"), append(args, strings.ToLower(repo))
	}
	cats, names := map[string]map[string]CategoryStat{}, map[string]string{}
	err := dbRows(q, args, func(r pgx.Rows) error {
		var key, name string
		var c CategoryStat
		if err := r.Scan(&key, &name, &c.Category, &c.Surfaced, &c.Posted, &c.Edited, &c.Dismissed, &c.Skipped, &c.Addressed,
			&c.Resolved, &c.Disputed, &c.Conceded, &c.Ignored, &c.Accepted); err != nil {
			return err
		}
		finishCategory(&c)
		if cats[key] == nil {
			cats[key] = map[string]CategoryStat{}
		}
		cats[key][c.Category], names[key] = c, name
		return nil
	})
	return cats, names, err
}

// repoStats is GET /api/stats?repo=: one repository, named as asked.
func repoStats(repo string) (RepoStats, error) {
	cats, _, err := statsByRepo(repo)
	return repoStatsOf(repo, cats[strings.ToLower(repo)]), err
}

// allRepoStats is GET /api/stats: every repository with decisions in the window, by stored name, and their sum.
func allRepoStats() (AllStats, error) {
	out := AllStats{Days: decisionWindowDays, Total: CategoryStat{Category: "all"}, Categories: []CategoryStat{}, ByRepo: []RepoStats{}}
	by, names, err := statsByRepo("")
	if err != nil {
		return out, err
	}
	cats := map[string]*CategoryStat{}
	for _, k := range sortedKeys(by) {
		name := k
		if strings.EqualFold(names[k], k) {
			name = names[k] // as GitHub spells it, like the review list
		}
		rs := repoStatsOf(name, by[k])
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
	return out, nil
}

// newDecision builds a row from a finding. The caller holds rv.mu.
func newDecision(rv *Review, f *Finding, outcome string) Decision {
	d := Decision{At: time.Now().Format(time.RFC3339), Repo: rv.PR.Owner + "/" + rv.PR.Repo, PR: rv.PR.Number, ReviewID: rv.ID,
		HeadSHA: rv.PR.HeadSHA, FindingID: f.ID, Fingerprint: f.Fingerprint, Path: f.Path, Line: f.Line, StartLine: f.StartLine,
		Title: f.Title, Text: clipRunes(f.Body, 1000), Category: f.Category, Severity: f.Severity, Status: f.Status,
		Confidence: f.Confidence, Checks: f.Checks, Outcome: outcome, HasSuggestion: f.Suggestion != "", HasFlow: f.Flow != nil,
		CrossRepo: f.Repo != ""}
	if rv.Preset != nil {
		d.Preset = rv.Preset.Name
	}
	return d
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// inSummaryOnly: findings the summary body carries automatically, as summaryEntry (render.go) defines it; ui/app.js
// inSummary/canInc mirror it. The user never chose them, so they get no decision unless posted as a line comment.
func inSummaryOnly(f *Finding) bool {
	return !f.InDiff && summaryEntry(f) != ""
}

// recordSubmit labels every surfaced finding after GitHub accepted the review: posted, posted_edited (the body
// differs from the generated comment) or skipped (surfaced, not included). A finding dismissed, or posted by an
// earlier submit, keeps its label when it isn't included again. bodies maps finding id -> the posted comment body.
// With auto (prism posted by itself) nothing is labelled skipped: no person decided against the findings it left
// out, and counting them would teach the priors a preference nobody expressed.
func recordSubmit(rv *Review, event string, bodies map[string]string, auto bool) {
	rv.mu.Lock()
	var ds []Decision
	for _, f := range rv.Findings {
		body, posted := bodies[f.ID]
		switch {
		case posted:
			f.Outcome, f.EditRatio = "posted", 0
			if strings.TrimSpace(body) != strings.TrimSpace(f.Comment) {
				f.Outcome = "posted_edited"
				f.EditRatio = math.Round((1-jaccard(f.Comment, body))*100) / 100
			}
		case f.Outcome != "" && f.Outcome != "skipped": // posted earlier (still on GitHub), dismissed or addressed: keep
			continue
		case f.Outcome == "skipped" && f.CarriedFrom != "": // skipped in the review it was carried from: decided there
			continue
		case f.Status == "refuted" || f.Status == "skipped" || f.Status == "pending" || f.Status == "withdrawn" || inSummaryOnly(f):
			continue // refuted and gated findings were never surfaced as candidates
		case auto:
			continue
		default:
			f.Outcome, f.EditRatio = "skipped", 0
		}
		d := newDecision(rv, f, f.Outcome)
		d.EditRatio, d.Event = f.EditRatio, event
		ds = append(ds, d)
	}
	repo := rv.PR.Owner + "/" + rv.PR.Repo
	rv.mu.Unlock()
	recordDecisions(repo, ds...) // the review is posted: a failed write is kept and written again (recovery.go)
}

// bypassKinds: the reasons "Bypass" offers (ui/app.js BYPASS), by the kind the page sends: the label the finding and
// the thread reply show, and whether the finding is right but accepted as is (every reason but "prism is wrong").
var bypassKinds = map[string]struct {
	Label  string
	Accept bool
}{
	"accepted": {"Accepted risk", true},
	"notours":  {"We don’t do this here", true},
	"na":       {"Not applicable", true},
	"wrong":    {"prism is wrong", false},
}

// bypassFinding is "Bypass": a person (by) sets a finding aside for a reason (kind, bypassKinds) and an optional
// note. Not posted, it is discarded: labelled dismissed (prism is wrong) or accepted (right, but fine here), and never
// preselected or posted again. A comment on the pull request (posted by this review or an earlier one) keeps its
// posted outcome: accepted marks it Accepted, "prism is wrong" records conceded as the chat's withdraw does, and
// prism first says why in its thread and resolves it (answerThread, the server's text: the page never sends it). On a
// merged or closed pull request nothing is said there, and the bypass is still recorded. Every copy of the finding in
// the pull request's reviews is set aside alike, so no review carries it back or keeps following its thread. One
// decision is recorded, on the copy whose comment is on the pull request (else this one). A finding already set aside,
// or being set aside from any copy, is refused (409): a second bypass would reply twice and count twice. So is a
// bypass while this review, or another review of the PR, is being posted: the post would put the finding on the pull request all the same. So is one prism already withdrew (conceded, on
// any copy): it is settled as wrong, and accepting it as well would leave two decisions that disagree.
// It returns what prism did on GitHub (for the page), this review's finding as it is now, and the catalog facts the
// note proposes as seed markdown (prism applies nothing itself), and whether any copy is protected (protectedLesson:
// a member's note on it goes to an admin). admin: the person is an admin (what settles a protected comment for the
// commit-status gate).
// bypassing holds the findings (by fingerprint) a bypass is setting aside right now.
var bypassing sync.Map

func bypassFinding(rv *Review, findingID, kind, note, by string, admin bool) (string, Finding, string, bool, error) {
	k, ok := bypassKinds[kind]
	if !ok {
		return "", Finding{}, "", false, codeErr{400, "choose why it is bypassed"}
	}
	note = clipRunes(strings.TrimSpace(note), 500)
	bp := &FindingNote{By: by, At: time.Now().Format(time.RFC3339), Reason: k.Label, Admin: admin}
	if note != "" {
		bp.Reason += ": " + note
	}
	rv.mu.Lock()
	f := findingByID(rv, findingID)
	switch {
	case f == nil:
		rv.mu.Unlock()
		return "", Finding{}, "", false, codeErr{400, "unknown finding " + findingID}
	case f.Bypassed != nil || f.Accepted || setAsideOutcome(f.Outcome) || f.Status == "withdrawn":
		rv.mu.Unlock()
		return "", Finding{}, "", false, codeErr{409, "this finding is already set aside"}
	case rv.posting: // the post read what to post already: the finding would land on the pull request all the same
		rv.mu.Unlock()
		return "", Finding{}, "", false, codeErr{409, "this review is being posted right now; try again in a moment"}
	case postInDoubt(rv): // the comment may be on the pull request already: a discard would leave it there unanswered
		rv.mu.Unlock()
		return "", Finding{}, "", false, codeErr{409, "prism is still posting this review; try again once it lands, or press Retry"}
	}
	// claimed by fingerprint, across the pull request's reviews: two clicks on two copies (two people, two tabs) would
	// both reply in the same thread and count twice
	key := cmp.Or(f.Fingerprint, rv.ID+"/"+findingID)
	if _, busy := bypassing.LoadOrStore(key, true); busy {
		rv.mu.Unlock()
		return "", Finding{}, "", false, codeErr{409, "this finding is already set aside"}
	}
	defer bypassing.Delete(key)
	f.Bypassed = bp // claimed: a second click or tab is refused while prism answers on GitHub
	fp, pr := f.Fingerprint, rv.PR
	rv.mu.Unlock()
	same := func(o *Review, x *Finding) bool {
		return (o == rv && x.ID == findingID) || (fp != "" && x.Fingerprint == fp)
	}

	revs := []*Review{rv}
	for _, o := range reviewsOfPR(pr.Owner, pr.Repo, pr.Number) {
		if o != rv && !o.Replay {
			revs = append(revs, o)
		}
	}
	// unmark undoes the claim on every copy when nothing is recorded: the person can try again
	unmark := func() {
		for _, o := range revs {
			o.mu.Lock()
			for _, x := range o.Findings {
				if x.Bypassed == bp {
					x.Bypassed = nil
				}
			}
			o.mu.Unlock()
		}
	}
	// the other copies are claimed too, each under its review's lock: a review posting now (it read what to post
	// already) refuses the bypass, and one that starts posting after this leaves the copy out (submitReview, postMore)
	for _, o := range revs[1:] {
		o.mu.Lock()
		busy := o.posting || postInDoubt(o)
		for _, x := range o.Findings {
			if !busy && same(o, x) && x.Bypassed == nil {
				x.Bypassed = bp
			}
		}
		o.mu.Unlock()
		if busy {
			unmark()
			return "", Finding{}, "", false, codeErr{409, "another review of this pull request is being posted right now; try again once it lands"}
		}
	}
	// the copy whose comment is on the pull request: this one, or the one of the earlier review that posted it.
	// protected: any copy is (copies of one finding can differ in severity): a member's click on a medium copy
	// doesn't settle the high-severity comment, nor teach its rule
	home, homeID, onPR, conceded, protected := rv, findingID, false, false, false
	var thread *ThreadInfo
	for _, o := range revs {
		o.mu.Lock()
		for _, x := range o.Findings {
			conceded = conceded || (same(o, x) && x.Outcome == "conceded")
			protected = protected || (same(o, x) && protectedLesson(x))
			if !onPR && same(o, x) && postedOutcome(x.Outcome) && x.InDiff {
				home, homeID, onPR = o, x.ID, true
				if x.Thread != nil {
					t := *x.Thread
					thread = &t
				}
			}
		}
		o.mu.Unlock()
	}
	if conceded { // prism already agreed it was wrong (in its thread, or a bypass): a second decision would contradict it
		unmark()
		return "", Finding{}, "", false, codeErr{409, "prism already withdrew this comment, so it is settled"}
	}
	settles := admin || !protected
	said, replied, resolved := "", false, false
	if onPR {
		defer resolving.Delete(fp) // once what prism did is saved below
		var err error
		var closed prClosedErr
		replied, resolved, err = answerThread(pr, fp, thread, bypassReply(k.Label, note), settles)
		switch {
		case errors.As(err, &closed):
			said = "the pull request was " + closed.state + ", so prism didn’t reply on it"
		case err != nil:
			unmark() // nothing was recorded: the person can try again
			return "", Finding{}, "", false, err
		case resolved:
			said = "prism replied in the comment’s thread and resolved it"
		case replied && !settles:
			said = "prism replied in the comment’s thread and left it open: an admin settles security, data and high-severity comments"
		case replied:
			said = "prism replied in the comment’s thread"
		}
	}
	bp.Said = said
	now := time.Now().Format(time.RFC3339)
	var d Decision
	var mine Finding
	for _, o := range revs {
		changed := false
		o.mu.Lock()
		for _, x := range o.Findings {
			if !same(o, x) {
				continue
			}
			changed = true
			outcome := map[bool]string{true: "accepted", false: "dismissed"}[k.Accept]
			switch {
			case postedOutcome(x.Outcome) && k.Accept:
				x.Accepted = true // on GitHub already: it keeps its outcome; the decision below is what teaches
			case postedOutcome(x.Outcome):
				// prism was wrong in a comment on GitHub: conceded, as the chat's withdraw records it; still posted
				outcome = "conceded"
				if x.Talk == nil {
					x.Talk = &Talk{}
				}
				x.Talk.Verdict, x.Talk.At = "agree", now
				// a person signed in to prism decided: the team's decision, as the gate counts it; on a security, data or
				// high-severity comment only an admin's settles it (teamSettled), not one member's click
				x.Talk.AgreedWriter = settles
				x.Outcome, x.EditRatio = outcome, 0
			default:
				x.Outcome, x.EditRatio, x.Selected = outcome, 0, false
			}
			n := *bp
			x.Bypassed = &n
			if o == home && x.ID == homeID {
				if replied {
					if x.Talk == nil {
						x.Talk = &Talk{}
					}
					x.Talk.Replies++
					x.Talk.Resolved = x.Talk.Resolved || resolved
				}
				d = newDecision(o, x, outcome)
				d.Source, d.By, d.Reason = "bypass", by, note
				d.Proposed = proposalsFromDecision(d, x, note)
			}
			if o == rv && x.ID == findingID {
				mine = *x
			}
		}
		if changed && o.Submitted == nil {
			o.SummaryBody = renderBody(o) // not posted yet: what was discarded leaves the summary
		}
		o.mu.Unlock()
		if changed {
			o.save()
		}
	}
	recordDecisions(d.Repo, d) // prism may have replied on GitHub already: a failed write is kept, not refused
	return said, mine, seedSnippet(d.Proposed), protected, nil
}

// bypassSettles: the bypass of f is the team's decision for the commit-status gate, the watcher and the thread: an
// admin's, or anyone's on a finding that isn't protected (protectedLesson). One member can't settle a security, data or
// high-severity finding; a set-aside without a bypass record (from before Bypass) counts as before.
func bypassSettles(f *Finding) bool {
	return f.Bypassed == nil || f.Bypassed.Admin || !protectedLesson(f)
}

// bypassRule is the repository rule a bypass note teaches: the note alone, one line, bounded (addLearning defuses
// it). No note, no rule: the reason's label and the model-written title teach nothing a person said.
func bypassRule(note string) string { return clipRunes(strings.Join(strings.Fields(note), " "), 500) }

// personSetAside: a decision the similar-finding gate counts as a past dismissal: a finding a person dismissed or
// accepted as is, or a posted comment they bypassed because prism was wrong.
func personSetAside(d Decision) bool {
	return setAsideOutcome(d.Outcome) || (d.Outcome == "conceded" && d.Source == "bypass")
}

// ---- stats and category priors ----

type CategoryStat struct {
	Category  string  `json:"category"`
	Surfaced  int     `json:"surfaced"`  // findings the user decided on
	Posted    int     `json:"posted"`    // posted, edited or not (addressed ones included)
	Edited    int     `json:"edited"`    // posted_edited
	Dismissed int     `json:"dismissed"` // dismiss and teach
	Accepted  int     `json:"accepted"`  // right, but accepted as is
	Skipped   int     `json:"skipped"`   // surfaced but not included
	Addressed int     `json:"addressed"` // posted, and a later push changed the commented lines
	Resolved  int     `json:"resolved"`  // posted, resolved on GitHub without a code change
	Disputed  int     `json:"disputed"`  // posted, and someone replied without changing the code
	Conceded  int     `json:"conceded"`  // posted, then prism agreed with a reply that it was wrong
	Ignored   int     `json:"ignored"`   // posted, and the PR merged with it untouched
	PostRate  float64 `json:"post_rate"`
	Prior     float64 `json:"prior"`            // rank multiplier: 1.2 when you post most of these
	Demote    string  `json:"demote,omitempty"` // set when the category is no longer preselected, with the reason
}

const minDecisions = 8

// categoryStats folds decisions (one per finding, see latestDecisions) into per-category rates and priors.
// AutoCommenter's per-rule kill switch, uReview's per-category thresholds: with ≥8 decisions, a post rate under
// 15% stops preselecting the category and over 60% boosts its rank.
func categoryStats(ds []Decision) map[string]CategoryStat {
	m := map[string]*CategoryStat{}
	for _, d := range ds {
		c := m[d.Category]
		if c == nil {
			c = &CategoryStat{Category: d.Category}
			m[d.Category] = c
		}
		c.Surfaced++
		if postedOutcome(d.Outcome) {
			c.Posted++
		}
		switch d.Outcome {
		case "posted_edited":
			c.Edited++
		case "addressed":
			c.Addressed++
		case "resolved": // posted, then resolved without a code change
			c.Resolved++
		case "disputed":
			c.Disputed++
		case "conceded":
			c.Conceded++
		case "ignored": // posted, and the PR merged with it untouched
			c.Ignored++
		case "dismissed":
			c.Dismissed++
		case "accepted":
			c.Accepted++
		case "skipped":
			c.Skipped++
		}
	}
	out := map[string]CategoryStat{}
	for k, c := range m {
		finishCategory(c)
		out[k] = *c
	}
	return out
}

// finishCategory works out a category's post rate, prior and demotion from its counts.
func finishCategory(c *CategoryStat) {
	c.Prior = 1
	if c.Surfaced > 0 {
		c.PostRate = math.Round(float64(c.Posted)/float64(c.Surfaced)*100) / 100
	}
	if c.Surfaced >= minDecisions {
		switch {
		case float64(c.Posted) < 0.15*float64(c.Surfaced):
			c.Demote = fmt.Sprintf("you post these rarely (%d/%d)", c.Posted, c.Surfaced)
		case float64(c.Posted) > 0.6*float64(c.Surfaced):
			c.Prior = 1.2
		}
	}
}

// neverDemoted: a rarely-posted category still preselects its high-severity security, bug and data findings.
func neverDemoted(f *Finding) bool {
	return f.Severity == "high" && (f.Category == "security" || f.Category == "bug" || f.Category == "data")
}

// similarDismissals counts past dismissals in the repo with the same category and token-Jaccard ≥ 0.5
// (Greptile blocks a comment that resembles ≥3 downvoted ones; prism needs 2 and keeps it visible).
func similarDismissals(f *Finding, dismissed []Decision) int {
	n := 0
	for _, d := range dismissed {
		if d.Category == f.Category && jaccard(f.Title+" "+f.Body, d.Title+" "+d.Text) >= 0.5 {
			n++
		}
	}
	return n
}

// ---- addressed rate ----

var hunkOld = regexp.MustCompile(`(?m)^@@ -(\d+)(?:,(\d+))? `)

// addressed reports whether git diff fromSHA..toSHA changes the commented lines [start, line] of path (old side),
// or inserts code right before or inside them: the author changed the commented code after the comment (BitsAI's outdated rate, Atlassian's code resolution rate).
var addressedFn = addressed // tests stand in for the git diff

func addressed(repoDir, path string, start, line int, fromSHA, toSHA string) bool {
	if fromSHA == "" || toSHA == "" || fromSHA == toSHA {
		return false
	}
	out, err := git(repoDir, "diff", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", fromSHA, toSHA, "--", path)
	if err != nil {
		return false
	}
	// Only the comment's own lines count: a fix to the line above another finding is not a fix to that finding.
	// A changed or deleted line must fall in [lo, hi]; an insertion counts when it lands right before or inside
	// the range (the usual "add a guard above it" fix).
	lo, hi := line, line
	if start > 0 && start < line {
		lo = start
	}
	for _, m := range hunkOld.FindAllStringSubmatch(out, -1) {
		a, _ := strconv.Atoi(m[1])
		b := 1
		if m[2] != "" {
			b, _ = strconv.Atoi(m[2])
		}
		if b == 0 { // pure insertion after old line a
			if a >= lo-1 && a < hi {
				return true
			}
			continue
		}
		if a <= hi && a+b-1 >= lo {
			return true
		}
	}
	return false
}

// markAddressed runs when a later review of the same PR starts: posted findings of earlier reviews whose lines
// the author has since changed become "addressed". Zero tokens: one git diff per posted finding. The diffs run
// outside rv.mu (lock, copy, unlock, slow work, relock), like watchPRWith.
func markAddressed(tree, owner, repo string, num int, head, self string) {
	type spot struct {
		f           *Finding
		path        string
		start, line int
	}
	// oldest first: a finding carried into later reviews (same fingerprint) is one comment, so "addressed" is
	// recorded once for it; its copies only follow
	runs := doneRunsOf(owner, repo, num, self)
	slices.Reverse(runs)
	decided := map[string]bool{}
	for _, rv := range runs {
		rv.mu.Lock()
		for _, f := range rv.Findings {
			if f.Outcome == "addressed" {
				decided[f.Fingerprint] = true
			}
		}
		rv.mu.Unlock()
	}
	for _, rv := range runs {
		rv.mu.Lock()
		if rv.Submitted == nil {
			rv.mu.Unlock()
			continue
		}
		from := rv.PR.HeadSHA
		var todo []spot
		for _, f := range rv.Findings {
			if (f.Outcome == "posted" || f.Outcome == "posted_edited") && f.InDiff {
				todo = append(todo, spot{f, f.Path, f.StartLine, f.Line})
			}
		}
		rv.mu.Unlock()
		var hit []*Finding
		for _, t := range todo {
			if addressedFn(tree, t.path, t.start, t.line, from, head) {
				hit = append(hit, t.f)
			}
		}
		if len(hit) == 0 {
			continue
		}
		var ds []Decision
		var mark []*Finding
		rv.mu.Lock()
		for _, f := range hit {
			if f.Outcome == "posted" || f.Outcome == "posted_edited" { // the watch may have relabelled it meanwhile
				mark = append(mark, f)
				if !decided[f.Fingerprint] {
					decided[f.Fingerprint] = true
					ds = append(ds, newDecision(rv, f, "addressed"))
				}
			}
		}
		rv.mu.Unlock()
		if len(mark) == 0 {
			continue
		}
		// the decisions first: the outcome changes only once they are stored, so the next review's start tries again
		if err := appendDecisions(owner+"/"+repo, ds...); err != nil {
			log.Printf("addressed decisions %s/%s#%d: %v", owner, repo, num, err)
			return // nothing more this time: a copy must not take the outcome its finding's decision didn't get
		}
		rv.mu.Lock()
		for _, f := range mark {
			if f.Outcome == "posted" || f.Outcome == "posted_edited" {
				f.Outcome = "addressed"
			}
		}
		rv.mu.Unlock()
		rv.save()
	}
}

// ---- proposals from teach text ----

var (
	sanitizedByRe = regexp.MustCompile("(?i)saniti[sz]ed (?:by|in|via) `?([A-Za-z_$][\\w.$]*)")
	notSensitive  = regexp.MustCompile(`(?i)\bnot (?:pii|sensitive|personal(?: data)?)\b`)
	intendedRe    = regexp.MustCompile(`(?i)\b(?:intended|by design|on purpose|expected)\b`)
)

// proposalsFromDecision turns a dismissal's teach text into proposed catalog facts (taint.go): "sanitized by X"
// proposes a sanitizer, "not sensitive" a data_class downgrade and "intended" an allow entry. They stay proposals: a
// person commits them to the seed file, prism never applies them.
func proposalsFromDecision(d Decision, f *Finding, teach string) []Fact {
	if teach == "" {
		return nil
	}
	ev := []Evidence{{Path: f.Path, Line: f.Line}}
	mk := func(kind, name, object string, attrs map[string]string) Fact {
		attrs["note"] = teach
		x := newFact(d.Repo, kind, name, object, "learned")
		x.Attrs, x.Evidence, x.Status, x.Confidence = attrs, ev, "proposed", 0.5
		return x
	}
	var out []Fact
	if m := sanitizedByRe.FindStringSubmatch(teach); m != nil {
		attrs := map[string]string{}
		if f.Flow != nil && f.Flow.Sink.Kind != "" {
			attrs["covers"] = f.Flow.Sink.Kind
		}
		out = append(out, mk("sanitizer", m[1], "", attrs))
	}
	if f.Flow == nil {
		return out
	}
	label := f.Flow.Source.Label
	if label == "" {
		label = "data"
	}
	if notSensitive.MatchString(teach) {
		out = append(out, mk("data_class", "none", label, map[string]string{
			"fields": fmt.Sprintf("%s:%d `%s`", f.Flow.Source.Path, f.Flow.Source.Line, strings.TrimSpace(f.Flow.Source.Code))}))
	}
	if intendedRe.MatchString(teach) && !notSensitive.MatchString(teach) {
		sink := f.Flow.Sink.Kind
		if sink == "" {
			sink = "sink"
		}
		out = append(out, mk("allow", label+" -> "+sink, "", map[string]string{"reason": teach}))
	}
	return out
}

// seedSnippet renders proposed facts in the .github/prism/system.md seed format, ready to review and commit.
func seedSnippet(fs []Fact) string {
	var b strings.Builder
	for _, x := range fs {
		fmt.Fprintf(&b, "## %s %s\n", x.Kind, x.Name)
		if x.Kind == "data_class" {
			fmt.Fprintf(&b, "downgrades: %s\n", x.Object)
		}
		for _, k := range sortedKeys(x.Attrs) {
			fmt.Fprintf(&b, "%s: %s\n", k, strings.Join(strings.Fields(x.Attrs[k]), " "))
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// bypassReply is what prism says in a posted comment's thread when a person bypasses it: the reason and their note.
// It names nobody: a person signs in to prism with Google or the token, never with GitHub, so prism doesn't know
// their GitHub login, and their name or email must not be put on the pull request.
func bypassReply(label, note string) string {
	s := "**Bypassed: " + label + ".**"
	if note = strings.TrimSpace(note); note != "" {
		s += " " + note
	}
	return s + "\n\n<sub>Bypassed in prism.</sub>"
}
