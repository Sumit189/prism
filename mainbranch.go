package main

// The main branch: prism learns only from pull requests that merge into each repository's main branch (main,
// master, production… RepoCfg.MainBranch, or the repository's GitHub default branch when it is empty). It still
// reviews pull requests into any branch; only what it learns waits for the merge:
//   - learning from merged PRs (merged.go) reads a PR only when it merged into the main branch;
//   - lessons from people's replies and resolutions on prism's comments (reply.go) are held per pull request in
//     held_learning while it is open, and applied when it merges into the main branch, exactly as they would have
//     been at once before (a rule, or a proposal in the learnings chat), unless the PR's people are asked to
//     confirm them on GitHub (asks.go): in prism's own reply while the pull request is open (asks_early.go: the
//     lesson stays held whatever they say, and a yes is applied at the merge), else once it merged (status 'asking'
//     until they, or an admin, decide);
//   - link learning (linklearn.go) holds a review's cross-repo evidence the same way and credits it at the merge;
//   - dreaming (dream.go) reads only the decisions of pull requests that merged into the main branch.
//
// When the pull request closes without merging, or merges into another branch, what was held is dropped, and why is
// recorded on the pull request (pull_requests.learn_note) for the review page. A pull request closed and reopened
// gets its held lessons back. Which branch a pull request merged into is decided once, when it merges
// (pull_requests.into_main), so changing a repository's main branch later only affects later merges. Direct pushes
// to the main branch are never learned from: there is no review or discussion to learn from.
//
// Outcome statistics, Insights and the category priors keep counting every decision: they measure, they don't learn
// rules.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- the main branch ----

// ghDefaultBranch asks GitHub for the repository's default branch. A variable so tests never reach GitHub.
var ghDefaultBranch = func(owner, name string) (string, error) {
	var out struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := newGH().do("GET", fmt.Sprintf("repos/%s/%s", owner, name), nil, &out); err != nil {
		return "", err
	}
	if out.DefaultBranch == "" {
		return "", errors.New("GitHub named no default branch")
	}
	return out.DefaultBranch, nil
}

// ghBranchExists asks GitHub whether the repository has the branch: false (no error) when GitHub answers 404. A
// variable so tests never reach GitHub.
var ghBranchExists = func(owner, name, branch string) (bool, error) {
	err := newGH().do("GET", fmt.Sprintf("repos/%s/%s/branches/%s", owner, name, escapeRef(branch)), nil, nil) // slashes kept: GitHub reads release/1.2 as one name
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

const (
	defaultBranchTTL   = time.Hour       // a default branch read from GitHub is believed this long
	defaultBranchRetry = 5 * time.Minute // a lookup that failed is tried again after this
	fallbackBranch     = "main"
)

type branchEntry struct {
	name   string
	at     time.Time
	failed bool  // GitHub couldn't say: name is the fallback (or the last real answer)
	err    error // why it couldn't (repoGoneErr reads a 404 here)
}

var defaultBranches = struct {
	sync.Mutex
	m map[string]branchEntry
}{m: map[string]branchEntry{}}

var defaultBranchLogged sync.Map // repo key -> true: a failed lookup is logged once per repository

// defaultBranch is the repository's GitHub default branch, cached per process for an hour. When GitHub can't say,
// the last answer it gave, else "main" (logged once); a failed lookup is tried again after five minutes.
func defaultBranch(owner, name string) string {
	k := repoKey(owner, name)
	defaultBranches.Lock()
	e, ok := defaultBranches.m[k]
	defaultBranches.Unlock()
	ttl := defaultBranchTTL
	if e.failed {
		ttl = defaultBranchRetry
	}
	if ok && time.Since(e.at) < ttl {
		return e.name
	}
	b, err := ghDefaultBranch(owner, name)
	ne := branchEntry{name: b, at: time.Now()}
	if err != nil || b == "" {
		ne.failed, ne.name, ne.err = true, fallbackBranch, err
		if ok && e.name != "" {
			ne.name = e.name
		}
		if _, logged := defaultBranchLogged.LoadOrStore(k, true); !logged {
			log.Printf("default branch of %s/%s: %v; using %q", owner, name, err, ne.name)
		}
	} else {
		defaultBranchLogged.Delete(k)
	}
	defaultBranches.Lock()
	defaultBranches.m[k] = ne
	defaultBranches.Unlock()
	return ne.name
}

// repoGoneErr is GitHub's 404 for the repository itself, from the default branch lookup (and cached with it, so the
// watcher's pass asks nothing more): nil while GitHub answers for it, or fails another way.
func repoGoneErr(owner, name string) error {
	defaultBranch(owner, name)
	defaultBranches.Lock()
	e := defaultBranches.m[repoKey(owner, name)]
	defaultBranches.Unlock()
	var ae *APIError
	if errors.As(e.err, &ae) && ae.Status == http.StatusNotFound {
		return e.err
	}
	return nil
}

// cachedDefaultBranch is the default branch only when this process already knows it from GitHub ("" otherwise):
// lists show it without a lookup per repository.
func cachedDefaultBranch(owner, name string) string {
	defaultBranches.Lock()
	defer defaultBranches.Unlock()
	if e, ok := defaultBranches.m[repoKey(owner, name)]; ok && !e.failed {
		return e.name
	}
	return ""
}

var warmingDefaultBranches atomic.Bool

// warmDefaultBranches looks up, in the background and one at a time, the default branches a repository list didn't
// know yet, so the next list shows them (Settings: "Learns from merges into main").
func warmDefaultBranches(rs []repoOut) {
	var todo []repoOut
	for _, r := range rs {
		if r.MainBranch == "" && r.DefaultBranch == "" {
			todo = append(todo, r)
		}
	}
	if len(todo) == 0 || !warmingDefaultBranches.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer warmingDefaultBranches.Store(false)
		for _, r := range todo {
			defaultBranch(r.repoOwner(), r.repoName())
		}
	}()
}

// configuredMainBranch is the main branch an admin typed for a listed repository ("" when it follows the default).
func configuredMainBranch(owner, name string) string {
	if c, ok := repoConfig(owner, name); ok {
		return c.MainBranch
	}
	return ""
}

// mainBranch is the branch prism learns from in the repository: the one configured, else its default branch.
func mainBranch(owner, name string) string {
	if b := configuredMainBranch(owner, name); b != "" {
		return b
	}
	return defaultBranch(owner, name)
}

// validBranchName follows git's rules for a branch name (git check-ref-format --branch), so a name can be sent to
// GitHub and used in a refspec as it is: a typed main branch in a fetch (branchTree), a PR's head branch in a push
// (canPush). It is prism's only such check.
func validBranchName(b string) bool {
	if b == "" || len(b) > 255 || strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") ||
		strings.HasSuffix(b, ".") || strings.HasSuffix(b, ".lock") || strings.Contains(b, "..") || strings.Contains(b, "//") ||
		strings.Contains(b, "@{") || b == "@" {
		return false
	}
	for _, c := range b {
		if c < 0x20 || c == 0x7f || strings.ContainsRune(" ~^:?*[\\", c) {
			return false
		}
	}
	for _, part := range strings.Split(b, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

// checkMainBranch refuses a typed main branch the repository doesn't have (a 400 for the settings form).
func checkMainBranch(owner, name, branch string) error {
	if !validBranchName(branch) {
		return codeErr{400, fmt.Sprintf("%q is not a branch name", branch)}
	}
	ok, err := ghBranchExists(owner, name, branch)
	if err != nil {
		return codeErr{400, fmt.Sprintf("couldn't check branch %s on GitHub: %v", branch, err)}
	}
	if !ok {
		return codeErr{400, fmt.Sprintf("%s/%s has no branch called %s", owner, name, branch)}
	}
	return nil
}

// ---- which branch a pull request merged into ----

// prLearn is what pull_requests records about learning from one pull request.
type prLearn struct {
	Base     string // the branch it targets, as last seen ("" when unknown)
	Settled  bool   // merged or closed, and decided
	IntoMain bool   // it merged into the main branch of the time: what it taught is learned
	Note     string // why it wasn't, for the review page
}

func loadPRLearn(o, n string, num int) prLearn {
	var p prLearn
	err := dbScan(`SELECT base_ref, settled_at IS NOT NULL, coalesce(into_main, false), learn_note FROM pull_requests WHERE repo = $1 AND number = $2`,
		[]any{repoKey(o, n), num}, &p.Base, &p.Settled, &p.IntoMain, &p.Note)
	if err != nil && !noRows(err) {
		log.Printf("pull request %s/%s#%d: %v", o, n, num, err)
	}
	return p
}

// notePRBase records the branch a pull request targets (a webhook, a review's fetch, the poll); "" changes nothing.
func notePRBase(o, n string, num int, base string) {
	if base == "" || num <= 0 {
		return
	}
	if err := dbExec(`INSERT INTO pull_requests (repo, number, base_ref) VALUES ($1, $2, $3)
		ON CONFLICT (repo, number) DO UPDATE SET base_ref = EXCLUDED.base_ref`, repoKey(o, n), num, base); err != nil {
		log.Printf("base branch of %s/%s#%d: %v", o, n, num, err)
	}
}

// heldMu serialises holding and settling: a lesson held while its pull request merges is either released with the
// others or applied at once, never left behind.
var heldMu sync.Mutex

// learnNote says why what a pull request taught wasn't learned.
func learnNote(state, base, main string) string {
	const lead = "Lessons from this PR weren't learned: "
	switch {
	case state == "closed":
		return lead + "it was closed without merging."
	case base == "":
		return lead + "it was merged, but prism couldn't tell into which branch."
	case base != main:
		return lead + fmt.Sprintf("it was merged into %s, not %s.", base, main)
	}
	return ""
}

// prLearnEffects applies a recorded state change to learning: a merge or close settles the pull request, a reopen
// takes a close back.
func prLearnEffects(o, n string, num int, state, prev string) {
	reopened := prev == "closed" && state != "closed" // (or merged after a reopen nobody reported)
	if reopened {
		reopenPR(o, n, num)
	}
	if prClosed(state) {
		settlePR(o, n, num, state)
	}
	if reopened || prClosed(state) {
		asksFollowPR(o, n, num) // the lessons asked about before the merge (asks_early.go); without heldMu: it learns
	}
}

// settlePR decides once whether the pull request merged into the main branch, then releases what was held for it
// (merged into the main branch) or drops it (anything else). It is called on every merged or closed state recorded,
// so a release that failed is tried again.
func settlePR(o, n string, num int, state string) {
	heldMu.Lock()
	defer heldMu.Unlock()
	pl := loadPRLearn(o, n, num)
	if !pl.Settled {
		base := pl.Base
		if base == "" && state == "merged" {
			if pr, err := fetchPR(o, n, num); err != nil { // a merge seen without the branch it targets
				log.Printf("base branch of %s/%s#%d: %v", o, n, num, err)
			} else if pr.Base.Ref != "" {
				base = pr.Base.Ref
				notePRBase(o, n, num, base)
			}
		}
		main := mainBranch(o, n)
		into := state == "merged" && base != "" && base == main
		note := learnNote(state, base, main)
		if err := dbExec(`INSERT INTO pull_requests (repo, number, settled_at, into_main, learn_note) VALUES ($1, $2, now(), $3, $4)
			ON CONFLICT (repo, number) DO UPDATE SET settled_at = now(), into_main = EXCLUDED.into_main, learn_note = EXCLUDED.learn_note
			WHERE pull_requests.settled_at IS NULL`, repoKey(o, n), num, into, note); err != nil {
			log.Printf("settling %s/%s#%d: %v", o, n, num, err)
			return
		}
		pl = loadPRLearn(o, n, num)
		if into {
			log.Printf("%s/%s#%d merged into %s: learning from it", o, n, num, main)
		}
	}
	if pl.IntoMain {
		releaseHeld(o, n, num)
	} else {
		dropHeld(o, n, num, pl.Note)
	}
}

// reopenPR takes a close back: the pull request is undecided again and what was dropped for the close is held again.
func reopenPR(o, n string, num int) {
	heldMu.Lock()
	defer heldMu.Unlock()
	note := loadPRLearn(o, n, num).Note
	if err := dbExec(`UPDATE pull_requests SET settled_at = NULL, into_main = NULL, learn_note = ''
		WHERE repo = $1 AND number = $2 AND settled_at IS NOT NULL AND NOT coalesce(into_main, false)`, repoKey(o, n), num); err != nil {
		log.Printf("reopening %s/%s#%d: %v", o, n, num, err)
		return
	}
	// only what the close dropped (its note says so): a lesson people said no to, or whose reply is gone, stays dropped
	for _, h := range updateHeld(`UPDATE held_learning SET status = 'held', note = '', settled_at = NULL
		WHERE repo = $1 AND number = $2 AND status = 'dropped' AND note = $3 RETURNING id, kind, body`, repoKey(o, n), num, note) {
		h.setTalk("held")
	}
}

// ---- held lessons and evidence ----

// heldLesson is a lesson from a person's reply or resolution, waiting for its pull request to merge.
type heldLesson struct {
	ReviewID string  `json:"review_id"`
	Lesson   string  `json:"lesson"`
	By       string  `json:"by"`
	Finding  Finding `json:"finding"` // the parts a rule's provenance and the proposal read
}

// heldLinks is a review's cross-repo evidence (link learning), waiting for its pull request to merge.
type heldLinks struct {
	ReviewID string   `json:"review_id"`
	Targets  []string `json:"targets"`
}

type heldRow struct {
	ID   int64
	Kind string // lesson | links
	Body []byte
}

// setTalk writes what became of a held lesson onto its finding's conversation (Talk.Learned), for the review page.
func (h heldRow) setTalk(learned string) {
	if h.Kind != "lesson" {
		return
	}
	var hl heldLesson
	if json.Unmarshal(h.Body, &hl) != nil {
		return
	}
	setTalkLearned(hl.ReviewID, hl.Finding.Fingerprint, learned)
}

func setTalkLearned(reviewID, fp, learned string) {
	rv := getReview(reviewID)
	if rv == nil {
		return
	}
	rv.mu.Lock()
	changed := false
	for _, f := range rv.Findings {
		if f.Fingerprint == fp && f.Talk != nil && f.Talk.Learned != learned {
			f.Talk.Learned, changed = learned, true
		}
	}
	rv.mu.Unlock()
	if changed {
		rv.save()
	}
}

// updateHeld runs a statement that returns held rows (id, kind, body).
func updateHeld(sql string, args ...any) []heldRow {
	var out []heldRow
	err := dbRows(sql, args, func(r pgx.Rows) error {
		var h heldRow
		if err := r.Scan(&h.ID, &h.Kind, &h.Body); err != nil {
			return err
		}
		out = append(out, h)
		return nil
	})
	if err != nil {
		log.Printf("held lessons: %v", err)
	}
	return out
}

// lessonFinding keeps the parts of a finding a held lesson needs.
func lessonFinding(f *Finding) Finding {
	return Finding{ID: f.ID, Fingerprint: f.Fingerprint, Title: f.Title, Category: f.Category, Severity: f.Severity, Path: f.Path, Line: f.Line, StartLine: f.StartLine}
}

// heldChanged are the notes of a lesson dropped because what taught it changed, not because anyone said no to it: taught
// again (a reply edited back, a thread settled again), it is held again.
var heldChanged = []string{"the reply it came from was edited", "the reply it came from was deleted", "the thread was unresolved", "prism answered again"}

// heldLessonKey dedupes a held lesson per pull request: its finding and its words.
func heldLessonKey(fp, lesson string) string { return "lesson:" + hashID(fp + "|" + lesson)[:12] }

// holdLesson keeps a lesson until its pull request merges into the main branch. It returns what became of it now:
// "held", "dropped" (the pull request already closed or merged elsewhere), or, when it already merged into the main
// branch, what applying it gave ("rule" or "proposal").
// ask: a lesson read from a thread whose pull request merged before prism had read it is asked about like those the
// merge found ("asking"), when the repository asks: never a rule nobody said yes to.
func holdLesson(o, n string, num int, reviewID string, f *Finding, lesson, by string, ask bool) (string, error) {
	heldMu.Lock()
	defer heldMu.Unlock()
	pl := loadPRLearn(o, n, num)
	merged := pl.Settled && pl.IntoMain
	if c, listed := repoConfig(o, n); merged && !(ask && listed && c.AskLessons && githubConnected()) {
		return applyLesson(o, n, num, f, lesson, by)
	}
	status, note := "held", ""
	if pl.Settled && !merged {
		status, note = "dropped", pl.Note
	}
	body, _ := json.Marshal(heldLesson{ReviewID: reviewID, Lesson: lesson, By: by, Finding: lessonFinding(f)})
	key := heldLessonKey(f.Fingerprint, lesson)
	// Dropped only because what taught it changed, and now taught again: held again, and the question that ended with it
	// goes, or it would stand for this lesson at the merge.
	for _, h := range updateHeld(`UPDATE held_learning SET status = $4, note = $5, body = $6, settled_at = CASE WHEN $4::text = 'held' THEN NULL ELSE now() END
		WHERE repo = $1 AND number = $2 AND key = $3 AND status = 'dropped' AND note = ANY($7) RETURNING id, kind, body`,
		repoKey(o, n), num, key, status, note, string(body), heldChanged) {
		if err := dbExec(`DELETE FROM lesson_asks WHERE held_id = $1 AND state = 'rejected' AND body->>'outcome' = 'gone'`, h.ID); err != nil {
			return "", err
		}
	}
	var got, gotNote string
	err := dbScan(`INSERT INTO held_learning (repo, number, kind, key, body, status, note, settled_at)
		VALUES ($1, $2, 'lesson', $3, $4, $5, $6, CASE WHEN $5::text = 'held' THEN NULL ELSE now() END)
		ON CONFLICT (repo, number, key) DO UPDATE SET body = held_learning.body RETURNING status, note`,
		[]any{repoKey(o, n), num, key, string(body), status, note}, &got, &gotNote)
	if err != nil {
		return "", err
	}
	if got == "learned" { // the same lesson was learned before: what it became
		return gotNote, nil
	}
	if merged && got == "held" {
		rows := updateHeld(`SELECT id, kind, body FROM held_learning WHERE repo = $1 AND number = $2 AND key = $3 AND status = 'held'`, repoKey(o, n), num, key)
		if len(rows) == 1 && askFirst(o, n, num, rows)[rows[0].ID] {
			return "asking", nil
		}
	}
	return got, nil
}

// applyLesson is what a lesson from a person with write access becomes once its pull request merged into the main
// branch: a rule, or for lessons that could switch off checks protecting users, a proposal an admin applies: those
// on a security, data or high-severity finding, and those whose own text is on a protected topic (protectedNote: a
// lesson on a style finding can still say "don't flag missing CSRF checks").
func applyLesson(o, n string, num int, f *Finding, lesson, by string) (string, error) {
	if protectedLesson(f) || protectedNote(lesson) {
		proposeFromReply(o, n, num, f, lesson, by)
		return "proposal", nil
	}
	src := fmt.Sprintf("https://github.com/%s/%s/pull/%d (thread decided by %s)", o, n, num, by)
	if err := addLearning(o, n, lesson, src, f); err != nil {
		return "", err
	}
	return "rule", nil
}

// releaseHeld applies what was held for a pull request that merged into the main branch. A row that fails stays held
// and is tried again the next time the merge is recorded.
func releaseHeld(o, n string, num int) {
	rows := updateHeld(`SELECT id, kind, body FROM held_learning WHERE repo = $1 AND number = $2 AND status = 'held' ORDER BY id`, repoKey(o, n), num)
	asked := askFirst(o, n, num, rows) // the PR's people confirm these on GitHub first (asks.go)
	for _, h := range rows {
		if asked[h.ID] {
			continue
		}
		note := ""
		switch h.Kind {
		case "lesson":
			var hl heldLesson
			if json.Unmarshal(h.Body, &hl) != nil {
				continue
			}
			f := hl.Finding
			learned, err := applyLesson(o, n, num, &f, hl.Lesson, hl.By)
			if err != nil {
				log.Printf("held lesson on %s/%s#%d: %v", o, n, num, err)
				continue
			}
			note = learned
			setTalkLearned(hl.ReviewID, f.Fingerprint, learned)
		case "links":
			var hk heldLinks
			if json.Unmarshal(h.Body, &hk) != nil {
				continue
			}
			creditLinks(o, n, num, hk.Targets)
		}
		if err := dbExec(`UPDATE held_learning SET status = 'learned', note = $2, settled_at = now() WHERE id = $1`, h.ID, note); err != nil {
			log.Printf("held lesson on %s/%s#%d: %v", o, n, num, err)
		}
	}
}

// dropHeld drops what was held for a pull request that closed without merging or merged into another branch.
func dropHeld(o, n string, num int, note string) {
	for _, h := range updateHeld(`UPDATE held_learning SET status = 'dropped', note = $3, settled_at = now()
		WHERE repo = $1 AND number = $2 AND status = 'held' RETURNING id, kind, body`, repoKey(o, n), num, note) {
		h.setTalk("dropped")
	}
}

// holdLinks keeps a finished review's cross-repo evidence until its pull request merges into the main branch, credits
// it at once when it already has, and discards it when the pull request closed or merged elsewhere.
func holdLinks(o, n string, num int, reviewID string, targets []string) {
	heldMu.Lock()
	defer heldMu.Unlock()
	pl := loadPRLearn(o, n, num)
	switch {
	case pl.Settled && pl.IntoMain:
		creditLinks(o, n, num, targets)
	case pl.Settled:
		return // not evidence: closed, or merged into another branch
	default:
		body, _ := json.Marshal(heldLinks{ReviewID: reviewID, Targets: targets})
		if err := dbExec(`INSERT INTO held_learning (repo, number, kind, key, body) VALUES ($1, $2, 'links', $3, $4)
			ON CONFLICT (repo, number, key) DO UPDATE SET body = EXCLUDED.body`, repoKey(o, n), num, "links:"+reviewID, string(body)); err != nil {
			log.Printf("link evidence of %s/%s#%d: %v", o, n, num, err)
		}
	}
}

// ---- what the app shows ----

// heldLessons counts the lessons waiting for the pull request to merge.
func heldLessons(o, n string, num int) int {
	var k int
	dbScan(`SELECT count(*) FROM held_learning WHERE repo = $1 AND number = $2 AND kind = 'lesson' AND status = 'held'`, []any{repoKey(o, n), num}, &k)
	return k
}

// reviewPRFields is what GET /api/reviews/{id} adds to a review: its pull request's state, the branch it targets,
// lessons held for its merge into the main branch, and why its lessons weren't learned when they weren't.
func reviewPRFields(o, n string, num int, st prStateRow) map[string]any {
	out := prStateFields(st.State, st.At)
	pl := loadPRLearn(o, n, num)
	out["base_ref"], out["learn_note"], out["held_lessons"] = pl.Base, pl.Note, 0
	if !pl.Settled {
		out["held_lessons"] = heldLessons(o, n, num)
		if _, listed := repoConfig(o, n); listed {
			out["main_branch"] = mainBranch(o, n) // cached: at most one GitHub lookup an hour per repository
		}
	}
	return out
}

// ---- dreaming ----

// loadLearnableDecisions is loadDecisions for dreaming: only rows of pull requests that merged into their
// repository's main branch. Rows of open pull requests wait; those of closed or other-branch ones never count.
func loadLearnableDecisions(repo string, since time.Time) []Decision {
	ds, err := dbJSONs[Decision](`SELECT d.body FROM decisions d
		JOIN pull_requests p ON p.repo = d.repo AND p.number = (d.body->>'pr')::int
		WHERE d.repo = $1 AND d.at >= $2 AND p.into_main ORDER BY d.id`, strings.ToLower(repo), since)
	if err != nil {
		log.Printf("decisions of %s: %v", repo, err)
	}
	return ds
}

// countLearnableDecisions is how many rows dreaming may read: a merge into the main branch makes rows count, so the
// nightly mark notices it.
func countLearnableDecisions(repo string) int {
	var k int
	dbScan(`SELECT count(*) FROM decisions d JOIN pull_requests p ON p.repo = d.repo AND p.number = (d.body->>'pr')::int
		WHERE d.repo = $1 AND p.into_main`, []any{strings.ToLower(repo)}, &k)
	return k
}

// ---- routes ----

func mainBranchRoutes(api registrar) {
	// The repository's GitHub default branch, for the settings form's placeholder (admins: it is that form's). fallback: GitHub couldn't say.
	api("GET /api/repos/{owner}/{name}/default-branch", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		b := defaultBranch(o, n)
		return map[string]any{"default_branch": b, "fallback": cachedDefaultBranch(o, n) == ""}, nil
	}))
}
