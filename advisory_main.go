package main

// Security advisories on the main branch: every dependency of each listed repository's main branch is checked against
// OSV.dev on every merge into it (graphOnMergeReal starts it, beside the code graph; the "advisory-merge" job's switch)
// and on a schedule (the "advisory-scan" job, daily at 03:00 by default: scheduler.go), so an advisory published
// today against a dependency that has been there for a year is caught. The open advisories are kept per repository
// (repo_advisories) for its page and the overview; a new critical or high one is said once in the Slack channel an
// admin chose, and, where an admin opted in per repository, opened as a GitHub issue (one per
// advisory, found again by its hidden marker; prism never closes issues). `@<app> advisories` on a pull request
// answers from what prism already has (no model run, no OSV request).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const maxIssuesPerScan = 10

// advisoryFiles reads the dependency files of the repository's main branch: its head and each file's text. A
// variable so tests hand it fixtures; the real one checks the branch out like the code graph (mainTree, behind the
// same size and disk guard unless an admin asked).
var advisoryFiles = func(owner, name string, admin bool) (string, map[string][]byte, error) {
	if !admin {
		if why := checkoutRefusal(owner, name); why != "" {
			return "", nil, fmt.Errorf("not checked automatically: %s (an admin can scan it from the repository's page)", why)
		}
	} else if why := lowDisk(0); why != "" {
		return "", nil, fmt.Errorf("not checked out: %s", why)
	}
	dir, head, err := mainTree(owner, name, func(string) {})
	if err != nil {
		return "", nil, err
	}
	ls, err := gitTree(dir, "ls-tree", "-r", "-z", "--name-only", "HEAD")
	if err != nil {
		return "", nil, err
	}
	files := map[string][]byte{}
	for _, p := range strings.Split(ls, "\x00") {
		if _, ok := depFileParser(p); !ok || depSkipDir(p) {
			continue
		}
		if b, err := gitTree(dir, "cat-file", "blob", "HEAD:"+p); err == nil {
			files[p] = []byte(b)
		}
	}
	return strings.TrimSpace(head), files, nil
}

// depsOf parses a tree's dependency files: lockfiles first, manifests only where no lockfile covers them.
func depsOf(files map[string][]byte) []Dep {
	all := sortedKeys(files)
	private := privatePatterns()
	var out []Dep
	for _, p := range all {
		fp, _ := depFileParser(p)
		if !fp.lock && manifestCovered(p, fp.eco, all) {
			continue
		}
		out = append(out, parseDepFile(p, files[p], private)...)
	}
	return out
}

// AdvisoryScan is a repository's last scan, as its page shows it.
type AdvisoryScan struct {
	Head       string     `json:"head"`
	ScannedAt  *time.Time `json:"scanned_at,omitempty"`
	Deps       int        `json:"deps"`
	Private    int        `json:"private"`
	Found      int        `json:"found"`
	Reason     string     `json:"reason,omitempty"`
	Error      string     `json:"error,omitempty"`
	ErrorAt    *time.Time `json:"error_at,omitempty"`
	DurationMS int        `json:"duration_ms"`
}

func loadAdvisoryScan(key string) *AdvisoryScan {
	var s AdvisoryScan
	err := dbScan(`SELECT head, scanned_at, deps, private, found, reason, error, error_at, duration_ms FROM advisory_scans WHERE repo = $1`,
		[]any{key}, &s.Head, &s.ScannedAt, &s.Deps, &s.Private, &s.Found, &s.Reason, &s.Error, &s.ErrorAt, &s.DurationMS)
	if err != nil {
		return nil
	}
	return &s
}

// ----- running scans -----

// advisoryAsk is why a scan was asked for, and the event job that records it ("" for none: an admin's scan).
type advisoryAsk struct{ reason, job string }

var advisoryRuns = struct {
	sync.Mutex
	m       map[string]string      // repo key -> why it runs
	pending map[string]advisoryAsk // asked again while one ran: once more after it
}{m: map[string]string{}, pending: map[string]advisoryAsk{}}

func advisoryRunning(key string) bool {
	advisoryRuns.Lock()
	defer advisoryRuns.Unlock()
	return advisoryRuns.m[key] != ""
}

// startAdvisoryScan scans in the background; asked again while one runs, it runs once more after it. job: the event
// job its run is recorded in (Schedules), "" for none.
func startAdvisoryScan(owner, name, reason string, admin bool, job string) {
	key := repoKey(owner, name)
	advisoryRuns.Lock()
	if advisoryRuns.m[key] != "" {
		advisoryRuns.pending[key] = advisoryAsk{reason, job}
		advisoryRuns.Unlock()
		return
	}
	advisoryRuns.m[key] = reason
	advisoryRuns.Unlock()
	go func() {
		for {
			scan := func() (RunOut, error) {
				hits, err := scanAdvisories(owner, name, reason, admin)
				if err != nil {
					log.Printf("advisories %s/%s: %v", owner, name, err)
				}
				return RunOut{Msg: fmt.Sprintf("%s/%s: %d open %s", owner, name, len(hits), plural(len(hits), "advisory", "advisories")),
					Link: "#/repos/" + owner + "/" + name}, err
			}
			if job != "" {
				sched.record(job, reason+" in "+owner+"/"+name, owner+"/"+name, scan)
			} else {
				scan()
			}
			advisoryRuns.Lock()
			next, more := advisoryRuns.pending[key]
			delete(advisoryRuns.pending, key)
			if !more {
				delete(advisoryRuns.m, key)
				advisoryRuns.Unlock()
				return
			}
			advisoryRuns.m[key], reason, job, admin = next.reason, next.reason, next.job, false
			advisoryRuns.Unlock()
		}
	}()
}

// advisoryOnMerge is called when something landed on the main branch (graphOnMergeReal): a scan, unless the
// "advisory-merge" job is off (Schedules, or Settings → Repositories). A var: tests replace it so a merge never
// starts a scan that clones.
var advisoryOnMerge = advisoryOnMergeReal

func advisoryOnMergeReal(owner, name, why string) {
	if !sched.on("advisory-merge") {
		return
	}
	if c, ok := repoConfig(owner, name); ok && advisoriesOn(owner, name) {
		o, n, _ := strings.Cut(c.Repo, "/")
		startAdvisoryScan(o, n, why, false, "advisory-merge")
	}
}

var advisoryScanLocks sync.Map

// scanAdvisories checks every dependency of the main branch and records the open advisories; new critical and high
// ones are notified once.
func scanAdvisories(owner, name, reason string, admin bool) ([]*AdvisoryHit, error) {
	if !advisoriesOn(owner, name) {
		return nil, fmt.Errorf("checking dependencies against OSV.dev is off for %s/%s", owner, name)
	}
	key := repoKey(owner, name)
	m, _ := advisoryScanLocks.LoadOrStore(key, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	defer m.(*sync.Mutex).Unlock()
	t0 := time.Now()
	fail := func(err error) ([]*AdvisoryHit, error) {
		dbExec(`INSERT INTO advisory_scans (repo, reason, error, error_at) VALUES ($1, $2, $3, now())
			ON CONFLICT (repo) DO UPDATE SET reason = EXCLUDED.reason, error = EXCLUDED.error, error_at = now()`, key, clipRunes(reason, 200), clipRunes(err.Error(), 500))
		return nil, err
	}
	head, files, err := advisoryFiles(owner, name, admin)
	if err != nil {
		return fail(err)
	}
	deps := depsOf(files)
	private := map[string]bool{}
	for _, d := range deps {
		if d.Private != "" {
			private[d.key()] = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	matches, err := osvMatches(ctx, deps)
	if err != nil {
		return fail(err)
	}
	byKey := map[string]*AdvisoryHit{}
	var hits []*AdvisoryHit
	for _, d := range deps {
		for _, a := range groupAdvisories(d, matches[d.key()]) {
			k := a.ID + "|" + d.pkgID()
			h := byKey[k]
			if h == nil {
				h = &AdvisoryHit{Advisory: a, Eco: d.Eco, Package: d.Name, Path: d.Path, Line: d.Line}
				byKey[k] = h
				hits = append(hits, h)
			}
			if !slices.Contains(h.Versions, d.Version) {
				h.Versions = append(h.Versions, d.Version)
			}
			h.Direct, h.Approx = h.Direct || d.Direct, h.Approx || d.Approx
		}
	}
	for _, h := range hits {
		h.Reach = reachability(key, h.Eco, h.Package, h.Advisory)
	}
	hits = dropUnusedStdlib(hits)
	if err := storeOpenAdvisories(key, head, hits); err != nil {
		return fail(err)
	}
	seen := map[string]bool{}
	for _, d := range deps {
		seen[d.key()] = true
	}
	dbExec(`INSERT INTO advisory_scans (repo, head, scanned_at, deps, private, found, reason, error, error_at, duration_ms)
		VALUES ($1, $2, now(), $3, $4, $5, $6, '', NULL, $7)
		ON CONFLICT (repo) DO UPDATE SET head = EXCLUDED.head, scanned_at = now(), deps = EXCLUDED.deps, private = EXCLUDED.private,
		  found = EXCLUDED.found, reason = EXCLUDED.reason, error = '', error_at = NULL, duration_ms = EXCLUDED.duration_ms`,
		key, head, len(seen), len(private), len(hits), clipRunes(reason, 200), int(time.Since(t0).Milliseconds()))
	log.Printf("advisories %s/%s at %s (%s): %d dependencies, %d private, %d advisories", owner, name, shortSHA(head), reason, len(seen), len(private), len(hits))
	notifyAdvisories(owner, name)
	return hits, nil
}

// storeOpenAdvisories writes what a scan found: new rows open, rows found again refreshed (a fixed one opens again),
// rows not found any more fixed. One transaction.
func storeOpenAdvisories(key, head string, hits []*AdvisoryHit) error {
	ctx, cancel := dbCtx()
	defer cancel()
	return pgx.BeginFunc(ctx, pool(), func(tx pgx.Tx) error {
		var ids, pkgs []string
		for _, h := range hits {
			// the row keeps the id it was first stored under: OSV may lead with another id of the same advisory
			// later (a GitHub one published after the CVE), which must not make a second row, message and issue
			var was string
			err := tx.QueryRow(ctx, `SELECT advisory_id FROM repo_advisories WHERE repo = $1 AND package = $2 AND advisory_id = ANY($3)
				ORDER BY advisory_id = $4 DESC, status = 'open' DESC, first_seen LIMIT 1`,
				key, h.pkgID(), append([]string{h.Advisory.ID}, h.Advisory.Aliases...), h.Advisory.ID).Scan(&was)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if was != "" && was != h.Advisory.ID {
				h.Advisory = h.Advisory.ledBy(was)
			}
			b, _ := json.Marshal(h)
			if _, err := tx.Exec(ctx, `INSERT INTO repo_advisories (repo, advisory_id, package, severity, hit, head) VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (repo, advisory_id, package) DO UPDATE SET severity = EXCLUDED.severity, hit = EXCLUDED.hit, head = EXCLUDED.head,
				  last_seen = now(), status = 'open', fixed_at = NULL`, key, h.Advisory.ID, h.pkgID(), h.Advisory.Severity, string(b), head); err != nil {
				return err
			}
			ids, pkgs = append(ids, h.Advisory.ID), append(pkgs, h.pkgID())
		}
		_, err := tx.Exec(ctx, `UPDATE repo_advisories SET status = 'fixed', fixed_at = now() WHERE repo = $1 AND status = 'open'
			AND (advisory_id, package) NOT IN (SELECT * FROM unnest($2::text[], $3::text[]))`, key, ids, pkgs)
		return err
	})
}

// RepoAdvisory is one row of a repository's advisories, as its page shows it.
type RepoAdvisory struct {
	AdvisoryHit
	Severity  string     `json:"severity"`
	Status    string     `json:"status"`
	Head      string     `json:"head"`
	FirstSeen time.Time  `json:"first_seen"`
	LastSeen  time.Time  `json:"last_seen"`
	FixedAt   *time.Time `json:"fixed_at,omitempty"`
	Notified  *time.Time `json:"notified_at,omitempty"`
	IssueURL  string     `json:"issue_url,omitempty"`
}

func repoAdvisories(key, status string, limit int) []RepoAdvisory {
	out := []RepoAdvisory{}
	order := `array_position(ARRAY['critical','high','medium','low'], severity), first_seen DESC`
	if status == "fixed" {
		order = `fixed_at DESC`
	}
	dbRows(`SELECT hit, severity, status, head, first_seen, last_seen, fixed_at, notified_at, issue_url FROM repo_advisories
		WHERE repo = $1 AND status = $2 ORDER BY `+order+` LIMIT $3`, []any{key, status, limit}, func(r pgx.Rows) error {
		var x RepoAdvisory
		var b []byte
		if err := r.Scan(&b, &x.Severity, &x.Status, &x.Head, &x.FirstSeen, &x.LastSeen, &x.FixedAt, &x.Notified, &x.IssueURL); err != nil {
			return err
		}
		if json.Unmarshal(b, &x.AdvisoryHit) == nil && x.Advisory != nil {
			out = append(out, x)
		}
		return nil
	})
	return out
}

// ----- notifications -----

// notifyAdvisories says each new open critical or high advisory once: one Slack message for the scan, and a GitHub
// issue per advisory where the repository opted in. Medium and low ones are marked as said without a message.
func notifyAdvisories(owner, name string) {
	key := repoKey(owner, name)
	if c, ok := repoConfig(owner, name); ok && c.AdvisoryIssues { // every open one without an issue: also those from before it was turned on
		defer advisoryIssues(owner, name)
	}
	var fresh []RepoAdvisory
	for _, x := range repoAdvisories(key, "open", 1000) {
		if x.Notified == nil {
			fresh = append(fresh, x)
		}
	}
	if len(fresh) == 0 {
		return
	}
	// loud: critical or high on a version read exactly. One on a guessed version (Approx: a range's lowest, a major
	// tag) stays on the repository's page and is not said, nor marked said: it is said once its version is exact.
	var loud, said []RepoAdvisory
	for _, x := range fresh {
		switch {
		case x.Severity != "critical" && x.Severity != "high":
			said = append(said, x)
		case !x.Approx:
			loud = append(loud, x)
		}
	}
	if len(loud) > 0 {
		if err := advisorySlack(owner, name, loud); err != nil {
			log.Printf("advisories %s/%s: telling Slack: %v", owner, name, err) // not marked: the next scan says them
		} else {
			said = append(said, loud...)
		}
	}
	if len(said) == 0 {
		return
	}
	var ids, pkgs []string
	for _, x := range said {
		ids, pkgs = append(ids, x.Advisory.ID), append(pkgs, x.pkgID())
	}
	dbExec(`UPDATE repo_advisories SET notified_at = now() WHERE repo = $1 AND (advisory_id, package) IN (SELECT * FROM unnest($2::text[], $3::text[]))`, key, ids, pkgs)
}

// advisorySlack posts the scan's message; an error when Slack didn't take it (nil when Slack isn't set up for it).
func advisorySlack(owner, name string, xs []RepoAdvisory) error {
	s := getSettings()
	if s.Slack.BotToken == "" || s.AdvisorySlackChannel == "" {
		return nil
	}
	full := owner + "/" + name
	var b strings.Builder
	fmt.Fprintf(&b, ":rotating_light: %d new critical or high %s on the main branch of %s:", len(xs), plural(len(xs), "advisory affects", "advisories affect"), slackEsc(full))
	for i, x := range xs {
		if i == 10 {
			fmt.Fprintf(&b, "\n… and %d more", len(xs)-10)
			break
		}
		fix := "no fixed version yet"
		if x.Advisory.Fixed != "" {
			fix = "fixed in " + slackEsc(x.Advisory.Fixed)
		}
		fmt.Fprintf(&b, "\n• *%s* %s %s: <%s|%s> %s (%s)", x.Severity, slackEsc(x.Package), slackEsc(strings.Join(x.Versions, ", ")),
			x.Advisory.URL, slackEsc(x.Advisory.Label()), slackEsc(clipRunes(x.Advisory.Summary, 120)), fix)
	}
	if base := s.publicBase(); base != "" {
		fmt.Fprintf(&b, "\n<%s/#/repos/%s|Open in prism>", base, full)
	}
	return slackAPI(s.Slack.BotToken, "chat.postMessage", map[string]any{"channel": s.AdvisorySlackChannel, "text": b.String(),
		"unfurl_links": false, "unfurl_media": false}, nil)
}

var advisoryMarkerRe = regexp.MustCompile(`<!-- prism:advisory id=([A-Za-z0-9:._-]+) -->`)

// prismAdvisoryIssues lists the issues prism's account opened with an advisory marker: advisory id -> issue URL.
// A variable so tests needn't page GitHub.
var prismAdvisoryIssues = func(owner, name string) (map[string]string, error) {
	me := prismLogin()
	if me == "" {
		return nil, fmt.Errorf("prism's GitHub login can't be read right now")
	}
	out := map[string]string{}
	gh := newGH()
	for page := 1; page <= 10; page++ {
		var is []struct {
			HTMLURL string `json:"html_url"`
			Body    string `json:"body"`
		}
		if err := gh.do("GET", fmt.Sprintf("repos/%s/%s/issues?state=all&creator=%s&per_page=100&page=%d", owner, name, me, page), nil, &is); err != nil {
			return nil, err
		}
		for _, i := range is {
			for _, m := range advisoryMarkerRe.FindAllStringSubmatch(i.Body, -1) {
				if out[m[1]] == "" {
					out[m[1]] = i.HTMLURL
				}
			}
		}
		if len(is) < 100 {
			break
		}
	}
	return out, nil
}

// advisoryIssues opens one issue per open critical or high advisory that has none yet: one per advisory id (its
// packages listed), found again by its marker, so neither a restart nor a second scan opens it twice.
func advisoryIssues(owner, name string) {
	key := repoKey(owner, name)
	byID := map[string][]RepoAdvisory{}
	var order []string
	for _, x := range repoAdvisories(key, "open", 1000) {
		if x.IssueURL != "" || (x.Severity != "critical" && x.Severity != "high") || x.Approx { // a guessed version: no issue
			continue
		}
		if byID[x.Advisory.ID] == nil {
			order = append(order, x.Advisory.ID)
		}
		byID[x.Advisory.ID] = append(byID[x.Advisory.ID], x)
	}
	if len(order) == 0 {
		return
	}
	have, err := prismAdvisoryIssues(owner, name)
	if err != nil {
		log.Printf("advisory issues %s/%s: %v", owner, name, err)
		return
	}
	made := 0
	for _, id := range order {
		u := have[id]
		if u == "" {
			if made == maxIssuesPerScan {
				break // the rest on the next scan
			}
			title, body := advisoryIssueText(owner, name, byID[id])
			var out struct {
				HTMLURL string `json:"html_url"`
			}
			if err := newGH().write("POST", fmt.Sprintf("repos/%s/%s/issues", owner, name), map[string]any{"title": title, "body": body}, &out); err != nil {
				log.Printf("advisory issue %s/%s %s: %v", owner, name, id, err)
				continue
			}
			made++
			u = out.HTMLURL
			if u == "" {
				u = "(opened)"
			}
		}
		dbExec(`UPDATE repo_advisories SET issue_url = $3 WHERE repo = $1 AND advisory_id = $2`, key, id, u)
	}
}

func advisoryIssueText(owner, name string, xs []RepoAdvisory) (string, string) {
	a := xs[0].Advisory
	var pk []string
	for _, x := range xs {
		pk = append(pk, x.Package+" "+strings.Join(x.Versions, ", "))
	}
	title := clipRunes(fmt.Sprintf("Security: %s has %s (%s)", strings.Join(pk, "; "), a.Label(), strings.TrimRight(a.Summary, ".")), 250)
	var b strings.Builder
	fmt.Fprintf(&b, "prism found a known **%s** vulnerability affecting the main branch, from [OSV.dev](%s).\n\n", a.Severity, a.URL)
	for _, x := range xs {
		h := x.AdvisoryHit
		h.Was = nil
		b.WriteString(strings.TrimPrefix(advisoryBody(&h), fmt.Sprintf("**Known vulnerability** from [OSV.dev](%s), not from the model: the verifier doesn't check it.\n\n", a.URL)))
		b.WriteString("\n\n")
	}
	b.WriteString("prism opens one issue per advisory and never closes it: close it when it is fixed. A later scan of the main branch shows the advisory as fixed on the repository's page in prism.")
	return safeText(title), safeText(b.String()) + fmt.Sprintf("\n\n<!-- prism:advisory id=%s -->", a.ID)
}

// ----- the scheduled scan -----

// advisoryPassAll scans every listed repository with the check on (one already being scanned is left to it), in
// turn: the "advisory-scan" job (scheduler.go), daily at 03:00 by default. It says how many it scanned, and which
// failed.
func advisoryPassAll() (int, []string) {
	if githubOff() {
		return 0, nil
	}
	n := 0
	var failed []string
	for _, c := range getSettings().Repos {
		o, nm, _ := strings.Cut(c.Repo, "/")
		if !advisoriesOn(o, nm) || advisoryRunning(repoKey(o, nm)) || repoStopped(c) != "" { // archived or deleted (hook_repo.go)
			continue
		}
		if _, err := scanAdvisories(o, nm, "scheduled scan", false); err != nil {
			log.Printf("advisories %s: %v", c.Repo, err)
			failed = append(failed, c.Repo+": "+clipRunes(err.Error(), 120))
		}
		n++
	}
	return n, failed
}

// ----- @<app> advisories -----

// advisoriesCommand: the comment asks "@<app> advisories" (in its prose).
func advisoriesCommand(body string) bool {
	c := callRegexps()
	return c != nil && c.advisories.MatchString(proseOf(stripComments(body)))
}

// advisoriesReply answers "@<app> advisories" from what prism has: the latest finished review of the pull request
// and the main branch's open advisories. Read-only: no model, no OSV request.
func advisoriesReply(owner, name string, num int) string {
	var b strings.Builder
	if !advisoriesOn(owner, name) {
		return "Checking dependencies against public advisories (OSV.dev) is off for this repository, so prism has nothing to say about them."
	}
	runs := doneRunsOf(owner, name, num, "")
	if len(runs) == 0 {
		b.WriteString("prism hasn't finished a review of this pull request yet, so it has no advisory data for its head. Ask for a review, and the advisories come with it.")
	} else {
		rv := runs[0]
		rv.mu.Lock()
		head, check := rv.PR.HeadSHA, rv.Advisories
		var fs []*Finding
		for _, f := range rv.Findings {
			if f.Advisory != nil {
				c := *f
				fs = append(fs, &c)
			}
		}
		rv.mu.Unlock()
		fmt.Fprintf(&b, "**Known vulnerabilities in the dependencies this pull request adds or upgrades to**, as of prism's review at `%s` (data from OSV.dev):\n\n", shortSHA(head))
		switch {
		case check == nil && len(fs) == 0:
			b.WriteString("This pull request changes no dependency file, or the review didn't check them.\n")
		case check != nil && check.State == "skipped" && len(fs) == 0:
			fmt.Fprintf(&b, "The check was skipped in that review: %s.\n", check.Note)
		case len(fs) == 0:
			b.WriteString("None found.\n")
		}
		for _, f := range fs {
			h := f.Advisory
			fix := "no fixed version yet"
			if h.Advisory.Fixed != "" {
				fix = "upgrade to " + h.Advisory.Fixed
			}
			fmt.Fprintf(&b, "- %s **%s** (%s) · `%s` · %s · [osv.dev](%s)\n", sevIcon[f.Severity], f.Title, h.Advisory.Severity, h.Path, fix, h.Advisory.URL)
		}
		if check != nil {
			for _, x := range check.Fixed {
				fmt.Fprintf(&b, "- ✅ fixes [%s](%s) in `%s` %s\n", fixLabel(x), x.URL, x.Package, x.From)
			}
		}
	}
	open := repoAdvisories(repoKey(owner, name), "open", 1000)
	if st := loadAdvisoryScan(repoKey(owner, name)); st != nil && st.ScannedAt != nil {
		count := map[string]int{}
		for _, x := range open {
			count[x.Severity]++
		}
		var parts []string
		for _, s := range []string{"critical", "high", "medium", "low"} {
			if count[s] > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", count[s], s))
			}
		}
		summary := "none open"
		if len(parts) > 0 {
			summary = strings.Join(parts, ", ")
		}
		fmt.Fprintf(&b, "\nOn the main branch (scanned %s at `%s`): %s.", st.ScannedAt.UTC().Format("2006-01-02 15:04 UTC"), shortSHA(st.Head), summary)
		s := getSettings()
		if base := s.publicBase(); len(open) > 0 && strings.HasPrefix(base, "https://") {
			fmt.Fprintf(&b, " [See them in prism](%s/#/repos/%s/%s).", base, owner, name)
		}
	}
	return b.String()
}

// ----- the API -----

// slackChannelRe is a Slack channel id (C0123…) or name, as the advisory settings take it.
var slackChannelRe = regexp.MustCompile(`^[A-Za-z0-9_#-]{1,80}$`)

func advisoryRoutes(api registrar) {
	listed := func(r *http.Request) (string, string, error) {
		if _, _, err := repoParams(r); err != nil {
			return "", "", err
		}
		c, ok := repoConfig(r.PathValue("owner"), r.PathValue("name"))
		if !ok {
			return "", "", codeErr{404, "that repository is not added"}
		}
		o, n, _ := strings.Cut(c.Repo, "/")
		return o, n, nil
	}
	view := func(o, n string) map[string]any {
		key := repoKey(o, n)
		c, _ := repoConfig(o, n)
		s := getSettings()
		return map[string]any{"enabled": true, "repo_enabled": !c.AdvisoriesOff, "issues": c.AdvisoryIssues,
			"slack": s.Slack.BotToken != "" && s.AdvisorySlackChannel != "", "scan": loadAdvisoryScan(key), "running": advisoryRunning(key),
			"open": repoAdvisories(key, "open", 500), "fixed": repoAdvisories(key, "fixed", 20)}
	}
	api("GET /api/repos/{owner}/{name}/advisories", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		return view(o, n), nil
	})
	api("POST /api/repos/{owner}/{name}/advisories/scan", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		if !advisoriesOn(o, n) {
			return nil, codeErr{409, "checking dependencies against OSV.dev is off for this repository"}
		}
		startAdvisoryScan(o, n, "scanned by "+requester(r), true, "")
		return view(o, n), nil
	}))
	api("PUT /api/repos/{owner}/{name}/advisories/settings", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := listed(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Enabled bool `json:"enabled"`
			Issues  bool `json:"issues"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		full := o + "/" + n
		if err := updateSettings(func(s *Settings) {
			for i := range s.Repos {
				if strings.EqualFold(s.Repos[i].Repo, full) {
					s.Repos[i].AdvisoriesOff, s.Repos[i].AdvisoryIssues = !in.Enabled, in.Issues
				}
			}
		}); err != nil {
			return nil, err
		}
		return view(o, n), nil
	}))
	api("GET /api/advisories", func(w http.ResponseWriter, r *http.Request) (any, error) {
		type row struct {
			Repo     string         `json:"repo"`
			Open     int            `json:"open"`
			Severity map[string]int `json:"severity"`
		}
		by := map[string]*row{}
		names := map[string]string{}
		for _, c := range getSettings().Repos {
			names[strings.ToLower(c.Repo)] = c.Repo
		}
		err := dbRows(`SELECT repo, severity, count(*) FROM repo_advisories WHERE status = 'open' GROUP BY repo, severity`, nil, func(r pgx.Rows) error {
			var k, s string
			var c int
			if err := r.Scan(&k, &s, &c); err != nil {
				return err
			}
			if names[k] == "" {
				return nil // no longer listed
			}
			if by[k] == nil {
				by[k] = &row{Repo: names[k], Severity: map[string]int{}}
			}
			by[k].Open += c
			by[k].Severity[s] += c
			return nil
		})
		out := []*row{}
		total := map[string]int{}
		for _, k := range sortedKeys(by) {
			out = append(out, by[k])
			for s, c := range by[k].Severity {
				total[s] += c
			}
		}
		return map[string]any{"repos": out, "total": total}, err
	})
	settingsView := func() map[string]any {
		s := getSettings()
		p := s.AdvisoryPrivate
		if p == nil {
			p = []string{}
		}
		on := 0
		for _, c := range s.Repos {
			if !c.AdvisoriesOff {
				on++
			}
		}
		return map[string]any{"repos_on": on, "repos": len(s.Repos), "private": p, "slack_channel": s.AdvisorySlackChannel, "slack_ready": s.Slack.BotToken != ""}
	}
	api("GET /api/advisories/settings", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return settingsView(), nil
	}))
	api("PUT /api/advisories/settings", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Private      []string `json:"private"`
			SlackChannel string   `json:"slack_channel"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		var ps []string
		for _, p := range in.Private {
			for _, x := range strings.Split(p, ",") {
				if x = strings.TrimSpace(x); x != "" && len(x) <= 200 && !slices.Contains(ps, x) {
					ps = append(ps, x)
				}
			}
		}
		if len(ps) > 200 {
			return nil, codeErr{400, "at most 200 private package patterns"}
		}
		ch := strings.TrimSpace(in.SlackChannel)
		if ch != "" && !slackChannelRe.MatchString(ch) {
			return nil, codeErr{400, "the Slack channel is a channel id (C0123…) or name"}
		}
		if err := updateSettings(func(s *Settings) {
			s.AdvisoryPrivate, s.AdvisorySlackChannel = ps, ch
		}); err != nil {
			return nil, err
		}
		return settingsView(), nil
	}))
}
