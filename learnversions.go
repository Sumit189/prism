package main

// Every change to learnings goes through one write path, and every change is a version.
//
// A repository's rules (repo_docs kind "rules") and the team's shared learnings (repo "*", kind "team_rules") are
// changed only by changeRules or appendRule. Each runs in one transaction: it reads the rules as they are (locking
// the row), writes the new ones, and records the change in rule_versions with the rules before and after it, who made
// it (a person, or "prism"), what made it (ruleMeta.Source), the pull requests it came from and a short note. A read
// that fails ends the transaction, so it can never look like "no rules" and wipe them.
//
// Undo and Restore never delete history: they write the older rules back as a new version ("Restored the version
// from …"). Undo walks back one change at a time (the newest change not undone yet); the history restores any version.
// Versions are never pruned: rule text is small, and the history pages.

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ruleMeta is what a version records about its change.
type ruleMeta struct {
	By     string // who: a person, or "prism"
	Source string // what made it: one of the src* below ("dream:<switch>" for dreaming)
	PRs    []int  // the pull requests it came from, when known
	Note   string // a short summary
	Auto   bool   // applied automatically ("Apply learnings automatically", learnauto.go)
	Batch  string // the automatic apply it belongs to: its Undo finds every version of it
	undid  int64  // an Undo: the version it took back
}

// Where a change came from.
const (
	srcManual   = "manual"   // an admin edited the rules on the Learnings page
	srcChat     = "chat"     // a learnings chat proposal
	srcLesson   = "lesson"   // a lesson from a review thread (a reply prism agreed with, held until the merge)
	srcBypass   = "bypass"   // a Bypass note on a finding, or on the same change in another repository
	srcMerge    = "merge"    // reading a merged pull request's resolved threads
	srcReply    = "reply"    // a person's reason on a finding about security or data
	srcRepoChat = "repochat" // a rule suggested in the repository chat
	srcAsk      = "ask"      // a lesson asked about on GitHub
	srcDream    = "dream"    // nightly dreaming; "dream:<switch>"
	srcImport   = "import"   // rules imported from files
	srcShared   = "shared"   // the team's shared learnings ("Share learnings across repos")
	srcRestore  = "restore"  // Undo, or a version restored from the history
)

// rulesKind is the document a learnings key holds: the team's learnings, or a repository's rules.
func rulesKind(repo string) string {
	if repo == acrossRepos {
		return "team_rules"
	}
	return "rules"
}

// readRulesTx reads the rules a change starts from, inside its transaction, locking the row until it commits. A
// variable so a test can make the read fail.
var readRulesTx = func(ctx context.Context, tx pgx.Tx, repo, kind string) (string, error) {
	var body string
	err := tx.QueryRow(ctx, `SELECT body FROM repo_docs WHERE repo = $1 AND kind = $2 FOR UPDATE`, repo, kind).Scan(&body)
	if noRows(err) {
		return "", nil
	}
	return body, err
}

// changeRules is the write path for learnings: edit gets the rules as they are and returns them changed. Nothing
// changed: no write and no version (id 0). The caller holds learningsMu.
func changeRules(repo string, m ruleMeta, edit func(cur string) (string, error)) (int64, error) {
	repo = strings.ToLower(repo)
	return rulesTx(repo, m, func(ctx context.Context, tx pgx.Tx, cur string) (string, error) {
		next, err := edit(cur)
		if err != nil || next == cur {
			return cur, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO repo_docs (repo, kind, body, updated_at) VALUES ($1, $2, $3, now())
			ON CONFLICT (repo, kind) DO UPDATE SET body = EXCLUDED.body, updated_at = now()`, repo, rulesKind(repo), next)
		return next, err
	})
}

// appendRule adds one line (with its newline) to the end of the rules in one statement, never by writing back what
// was read, and records the version in the same transaction. The caller holds learningsMu.
func appendRule(repo, line string, m ruleMeta) (int64, error) {
	repo = strings.ToLower(repo)
	return rulesTx(repo, m, func(ctx context.Context, tx pgx.Tx, _ string) (string, error) {
		var after string
		// a hand edit without a final newline gets one first
		err := tx.QueryRow(ctx, `INSERT INTO repo_docs (repo, kind, body, updated_at) VALUES ($1, $2, $3, now())
			ON CONFLICT (repo, kind) DO UPDATE SET body = repo_docs.body
				|| CASE WHEN repo_docs.body <> '' AND right(repo_docs.body, 1) <> E'\n' THEN E'\n' ELSE '' END
				|| EXCLUDED.body, updated_at = now()
			RETURNING body`, repo, rulesKind(repo), line).Scan(&after)
		return after, err
	})
}

// rulesTx reads the rules, lets write change them (returning the rules after), and records the version when they
// changed, all in one transaction.
func rulesTx(repo string, m ruleMeta, write func(ctx context.Context, tx pgx.Tx, cur string) (string, error)) (int64, error) {
	dbQueries.Add(1)
	ctx, cancel := dbCtx()
	defer cancel()
	var id int64
	err := pgx.BeginFunc(ctx, pool(), func(tx pgx.Tx) error {
		id = 0
		cur, err := readRulesTx(ctx, tx, repo, rulesKind(repo))
		if err != nil {
			return fmt.Errorf("reading the rules: %w", err)
		}
		after, err := write(ctx, tx, cur)
		if err != nil || after == cur {
			return err
		}
		prs := m.PRs
		if prs == nil {
			prs = []int{}
		}
		var undid *int64
		if m.undid > 0 {
			undid = &m.undid
		}
		return tx.QueryRow(ctx, `INSERT INTO rule_versions (repo, body, after, note, who, source, prs, auto, batch, undid)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
			repo, cur, after, clipRunes(m.Note, 300), cmp.Or(m.By, "prism"), m.Source, prs, m.Auto, m.Batch, undid).Scan(&id)
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

var prNumRe = regexp.MustCompile(`/pull/(\d+)`)

// prsIn is the pull request numbers a provenance names (".../pull/12").
func prsIn(s string) []int {
	var out []int
	for _, m := range prNumRe.FindAllStringSubmatch(s, -1) {
		if n := atoiOr(m[1]); n > 0 && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// ---- Undo and Restore ----

// restoreRules writes back the rules from before version id (to "before": its Undo) or as it left them ("after"),
// as a new version. It returns the note of the version it went back from.
func restoreRules(repo string, id int64, to, by string) (string, error) {
	learningsMu.Lock()
	defer learningsMu.Unlock()
	return restoreLocked(strings.ToLower(repo), id, to, by)
}

func restoreLocked(repo string, id int64, to, by string) (string, error) {
	var before, note string
	var after *string
	var at time.Time
	if err := dbScan(`SELECT body, after, note, at FROM rule_versions WHERE id = $1 AND repo = $2`, []any{id, repo}, &before, &after, &note, &at); err != nil {
		if noRows(err) {
			return "", codeErr{404, "no such version"}
		}
		return "", err
	}
	m := ruleMeta{By: by, Source: srcRestore}
	target := before
	switch to {
	case "before":
		m.undid = id
		m.Note = fmt.Sprintf("Restored the version from before “%s” (%s)", cmp.Or(note, "a change"), versionTime(at))
	case "after":
		if after == nil {
			return "", codeErr{409, "this version is from before prism kept whole versions: restore the change after it instead"}
		}
		target = *after
		m.Note = "Restored the version from " + versionTime(at)
	default:
		return "", codeErr{400, `to must be "before" or "after"`}
	}
	nid, err := changeRules(repo, m, func(string) (string, error) { return target, nil })
	if err == nil && nid == 0 {
		err = codeErr{409, "the rules already are that version"}
	}
	return note, err
}

func versionTime(t time.Time) string { return t.UTC().Format("Jan 2, 2006 15:04 UTC") }

// undoNewest takes back the newest change not undone yet (a restore is not itself undone this way: the history
// restores any version), so Undo after Undo walks back one change at a time. want is the version the page showed as
// that change (0: whatever it is now).
func undoNewest(repo, by, none string, want int64) (string, error) {
	learningsMu.Lock()
	defer learningsMu.Unlock()
	repo = strings.ToLower(repo)
	var id int64
	if err := dbScan(`SELECT v.id FROM rule_versions v WHERE v.repo = $1 AND v.source <> $2
		AND NOT EXISTS (SELECT 1 FROM rule_versions u WHERE u.undid = v.id) ORDER BY v.id DESC LIMIT 1`, []any{repo, srcRestore}, &id); err != nil {
		if noRows(err) {
			return "", codeErr{404, none}
		}
		return "", err
	}
	if want != 0 && id != want { // the page showed another change as the newest: never undo one it didn't show
		return "", codeErr{409, "the rules changed since this page showed them; reload to see what Undo would restore now"}
	}
	return restoreLocked(repo, id, "before", by)
}

// undoBatch takes back every version one automatic apply made, and only them: the lines they added go, the lines
// they removed come back, and every change made since (other people's rules, later lessons) stays. Versions from
// before prism kept whole versions have no "after": those documents go back to how they were before the first.
func undoBatch(batch, by string) error {
	if batch == "" {
		return codeErr{404, "nothing to undo"}
	}
	learningsMu.Lock()
	defer learningsMu.Unlock()
	type first struct {
		repo string
		id   int64
	}
	var fs []first
	if err := dbRows(`SELECT repo, min(id) FROM rule_versions WHERE batch = $1 GROUP BY repo ORDER BY repo`, []any{batch}, func(r pgx.Rows) error {
		var f first
		if err := r.Scan(&f.repo, &f.id); err != nil {
			return err
		}
		fs = append(fs, f)
		return nil
	}); err != nil {
		return err
	}
	if len(fs) == 0 {
		return codeErr{404, "nothing to undo: this change wrote no rules"}
	}
	for _, f := range fs {
		// the batch's own change in this document: before its first version, after its last
		var before, note string
		var after *string
		var at time.Time
		if err := dbScan(`SELECT f.body, l.after, f.note, f.at FROM rule_versions f, LATERAL (SELECT after FROM rule_versions
			WHERE repo = $1 AND batch = $3 ORDER BY id DESC LIMIT 1) l WHERE f.id = $2`, []any{f.repo, f.id, batch}, &before, &after, &note, &at); err != nil {
			return err
		}
		var err error
		if after == nil {
			_, err = restoreLocked(f.repo, f.id, "before", by)
		} else {
			m := ruleMeta{By: by, Source: srcRestore, undid: f.id, Note: fmt.Sprintf("Undid “%s” (%s)", cmp.Or(note, "a change"), versionTime(at))}
			_, err = changeRules(f.repo, m, func(cur string) (string, error) { return revertLines(cur, before, *after), nil })
		}
		if ce, ok := err.(codeErr); ok && ce.code == 409 && strings.HasPrefix(ce.msg, "the rules already") {
			continue // already as they were before it
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// revertLines takes back in cur the change from before to after: a line after added (a rule matched by its text,
// whatever its comment says now) is removed, and a line after removed is put back below the line it followed, or at
// the end. The rest of cur, everything changed since, stays.
func revertLines(cur, before, after string) string {
	key := func(l string) string { return cmp.Or(ruleText(l), strings.TrimSpace(l)) }
	set := func(t string) map[string]bool {
		m := map[string]bool{}
		for _, l := range strings.Split(t, "\n") {
			m[key(l)] = true
		}
		return m
	}
	was, now := set(before), set(after)
	var out []string
	for _, l := range strings.Split(cur, "\n") {
		if k := key(l); k == "" || was[k] || !now[k] {
			out = append(out, l)
		}
	}
	prev := ""
	for _, l := range strings.Split(before, "\n") {
		if k := key(l); k != "" && !now[k] && !slices.ContainsFunc(out, func(x string) bool { return key(x) == k }) {
			at := len(out)
			if i := slices.IndexFunc(out, func(x string) bool { return prev != "" && key(x) == prev }); i >= 0 {
				at = i + 1
			} else if at > 0 && out[at-1] == "" { // before the final newline
				at--
			}
			out = slices.Insert(out, at, l)
		}
		if k := key(l); k != "" {
			prev = k
		}
	}
	return strings.Join(out, "\n")
}

// ---- the history ----

type ruleVersion struct {
	ID     int64  `json:"id"`
	At     string `json:"at"`
	Note   string `json:"note"` // what the change was
	Chars  int    `json:"chars"`
	By     string `json:"by"`
	Source string `json:"source"`
	Label  string `json:"source_label"` // the source in plain words
	PRs    []int  `json:"prs"`
	Auto   bool   `json:"auto,omitempty"`
	Undone bool   `json:"undone,omitempty"` // an Undo took it back
	Before string `json:"before"`
	After  string `json:"after"`
	Whole  bool   `json:"whole"` // after is known (rows from before it was kept have only before)
}

const versionPage = 20 // rule versions per page

// ruleVersionPage is one page of a learnings document's changes, newest first (a list, not a conversation): the
// newest, or those before the id p.Before; the cursor is the oldest id served.
func ruleVersionPage(repo string, p histPage) ([]ruleVersion, string, error) {
	out := []ruleVersion{}
	err := dbRows(`SELECT v.id, v.at, v.note, length(v.body), v.who, v.source, v.prs, v.auto, v.body, v.after,
			EXISTS (SELECT 1 FROM rule_versions u WHERE u.undid = v.id)
		FROM rule_versions v WHERE v.repo = $1 AND ($2 = 0 OR v.id < $2) ORDER BY v.id DESC LIMIT $3`,
		[]any{strings.ToLower(repo), p.Before, p.Limit + 1}, func(r pgx.Rows) error {
			var v ruleVersion
			var at time.Time
			var after *string
			if err := r.Scan(&v.ID, &at, &v.Note, &v.Chars, &v.By, &v.Source, &v.PRs, &v.Auto, &v.Before, &after, &v.Undone); err != nil {
				return err
			}
			v.At, v.Label = at.Format(time.RFC3339), sourceLabel(v.Source)
			if v.PRs == nil {
				v.PRs = []int{}
			}
			if after != nil {
				v.After, v.Whole = *after, true
			}
			out = append(out, v)
			return nil
		})
	if err != nil {
		return nil, "", err
	}
	if len(out) > p.Limit {
		out = out[:p.Limit]
		return out, strconv.FormatInt(out[p.Limit-1].ID, 10), nil
	}
	return out, "", nil
}

func learnVersionRoutes(api registrar) {
	page := func(r *http.Request, repo string) (any, error) {
		p, err := histPageOf(r, versionPage)
		if err != nil {
			return nil, err
		}
		if p.After > 0 {
			return nil, codeErr{400, "versions page backwards only: use before"}
		}
		vs, next, err := ruleVersionPage(repo, p)
		if err != nil {
			return nil, err
		}
		return map[string]any{"versions": vs, "next_cursor": next}, nil
	}
	// undo is the document's own Undo (restoreDream, restoreTeamRules: they also note it in the archive)
	restore := func(r *http.Request, repo string, undo func(by string, want int64) (string, error)) (any, error) {
		var in struct {
			ID      int64  `json:"id"`      // 0: Undo the newest change
			To      string `json:"to"`      // before (Undo: the version before it) | after (the version it made)
			Version int64  `json:"version"` // Undo: the change the page showed as the newest (409 if another is now)
		}
		if r.ContentLength != 0 {
			if err := decode(r, &in); err != nil {
				return nil, err
			}
		}
		var note string
		var err error
		if in.ID == 0 {
			note, err = undo(requester(r), in.Version)
		} else {
			note, err = restoreRules(repo, in.ID, cmp.Or(in.To, "after"), requester(r))
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "restored": note}, nil
	}
	// The history of a repository's rules, newest first, a page at a time: {versions, next_cursor}.
	api("GET /api/learnings/{owner}/{repo}/versions", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		return page(r, repoKey(o, n))
	})
	// Restoring a version is an admin's: {id, to} restores one (to "after": as that change left the rules; "before": as
	// they were before it); no id undoes the newest change.
	api("POST /api/learnings/{owner}/{repo}/restore", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		return restore(r, repoKey(o, n), func(by string, want int64) (string, error) { return restoreDreamAt(o, n, by, want) })
	}))
	// The same for the team's shared learnings.
	api("GET /api/learnings/team/versions", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return page(r, acrossRepos)
	})
	api("POST /api/learnings/team/restore", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return restore(r, acrossRepos, restoreTeamRules)
	}))
}
