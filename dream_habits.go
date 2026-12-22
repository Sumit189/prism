package main

// The "habits" dreaming switch (Settings → Dreaming): Learn new team habits. Suggest learnings from patterns
// repeated in 2 or more merged PRs. You keep or discard each one.
//
// It reads the pull requests merged into the main branch since its last run (their diffs, stored with prism's review
// of each, so no network), with the earlier ones of the last 90 days to compare against, and the main branch checked
// out read-only. The model names habits with examples; Go keeps a habit only when lines that two or more of those
// pull requests added (at least one of them new) are still in the code at the main branch's head, and every name it
// puts in backticks is in that code. A kept habit is never applied: it becomes an item of tonight's "Nightly
// dreaming" message, which an admin keeps, rewords or discards. Where it got to is repo_docs kind "dream_habits".

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func init() {
	registerDreamPass(&dreamPass{Key: "habits", Name: "Learn new team habits",
		Desc:  "Suggest learnings from patterns repeated in 2 or more merged PRs. You keep or discard each one.",
		Model: true, PerRepo: true, Run: dreamHabitsRun, Digest: habitsDigest})
}

// habitsDigest: the pull requests merged into the main branch. A night with no new merge leaves habits asleep.
func habitsDigest(dc *dreamCtx) string {
	var s string
	dbScan(`SELECT count(*) || ' ' || coalesce(max(coalesce(settled_at, merged_at))::text, '') FROM pull_requests WHERE repo = $1 AND into_main`,
		[]any{repoKey(dc.Owner, dc.Name)}, &s)
	return sha(s)
}

// habitPR is a pull request merged into the main branch, with what its diff added (lockfiles, vendored and generated
// files left out: they show no habit of the team's).
type habitPR struct {
	Num   int
	At    time.Time // when prism learned it merged into the main branch
	Title string
	diff  string              // the diff the model reads
	added map[string][]string // path -> the lines it added
}

// habitMerged is every pull request merged into the repository's main branch after since, oldest first.
func habitMerged(repo string, since time.Time) []*habitPR {
	var out []*habitPR
	dbRows(`SELECT number, coalesce(settled_at, merged_at) FROM pull_requests WHERE repo = $1 AND into_main AND coalesce(settled_at, merged_at) > $2
		ORDER BY 2, 1`, []any{repo, since}, func(r pgx.Rows) error {
		p := &habitPR{}
		out = append(out, p)
		return r.Scan(&p.Num, &p.At)
	})
	return out
}

// habitNoise: files whose lines say nothing about how the team writes code.
func habitNoise(p string) bool {
	if why := graphSkipPath(p); strings.HasPrefix(why, "vendored") || why == "generated or minified" {
		return true
	}
	base := path.Base(p)
	_, dep := depFileParser(p)
	return base == "go.sum" || base == "npm-shrinkwrap.json" || dep && strings.Contains(base, "lock")
}

// load reads the pull request's diff from prism's newest review of it; false when there is none to read.
func (p *habitPR) load(o, n string) bool {
	rv := latestReviewOf(o, n, p.Num)
	if rv == nil {
		return false
	}
	rv.mu.Lock()
	p.Title = rv.PR.Title
	rv.mu.Unlock()
	var b strings.Builder
	p.added = map[string][]string{}
	for _, f := range parseDiff(string(rv.artifact("pr.diff"))) {
		if f.Status == "deleted" || f.Status == "binary" || habitNoise(f.Path) {
			continue
		}
		fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n", f.Path, f.Path, cmp.Or(f.OldPath, f.Path), f.Path)
		for _, h := range f.Hunks {
			b.WriteString(h.Header + "\n")
			for _, l := range h.Lines {
				b.WriteString(l.T + l.S + "\n")
				if l.T == "+" {
					p.added[f.Path] = append(p.added[f.Path], l.S)
				}
			}
		}
	}
	p.diff = b.String()
	return p.diff != ""
}

// habitExample is one place the model says a habit shows: a line a merged pull request added, still at the head.
type habitExample struct {
	PR   int    `json:"pr"`
	Path string `json:"path"`
	Line int    `json:"line"`
	Code string `json:"code"`
}

type habitOut struct {
	Text     string         `json:"text"`
	Category string         `json:"category"`
	Why      string         `json:"why"`
	Examples []habitExample `json:"examples"`
}

var habitsSchema = object(obj{
	"summary": str,
	"habits": array(object(obj{"text": str, "category": enum(sortedKeys(categories)...), "why": str,
		"examples": array(object(obj{"pr": integer, "path": str, "line": integer, "code": str}, "pr", "path", "line", "code")),
	}, "text", "category", "why", "examples")),
}, "summary", "habits")

func habitNorm(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// checkHabitExample says where at the head the example's line is, or why it can't be checked: the pull request must
// be one this run read, its diff must add the quoted line to that path, and the file at the main branch's head must
// still hold it.
func checkHabitExample(tree string, prs map[int]*habitPR, e habitExample) (int, string) {
	p := prs[e.PR]
	rel := strings.TrimPrefix(e.Path, "./")
	switch {
	case p == nil:
		return 0, fmt.Sprintf("#%d is not a pull request merged into the main branch that prism read", e.PR)
	case !filepath.IsLocal(rel):
		return 0, e.Path + " is outside the repository"
	case p.added[rel] == nil:
		return 0, fmt.Sprintf("#%d added nothing to %s", e.PR, rel)
	case len(squash(e.Code)) < 8:
		return 0, fmt.Sprintf("the line quoted from %s is too short to show a habit", rel)
	}
	if _, ok := findLine(p.added[rel], e.Code, 1, len(p.added[rel])); !ok {
		return 0, fmt.Sprintf("#%d didn't add “%s” to %s", e.PR, clipRunes(squash(e.Code), 80), rel)
	}
	full := filepath.Join(tree, rel)
	fi, err := os.Lstat(full)
	if err != nil || !fi.Mode().IsRegular() {
		return 0, rel + " is not on the main branch any more"
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return 0, rel + " can't be read: " + err.Error()
	}
	lines := strings.Split(string(b), "\n")
	at, ok := findLine(lines, e.Code, min(max(e.Line, 1), len(lines)), len(lines)) // nearest the line it named, anywhere in the file
	if !ok {
		return 0, fmt.Sprintf("“%s” is no longer in %s on the main branch", clipRunes(squash(e.Code), 80), rel)
	}
	return at, ""
}

// checkHabit turns a habit the model found into a proposal, or says why Go refuses it. fresh are the pull requests
// new tonight; known are the rules and habits asked before, normalised (habitNorm).
func checkHabit(tree string, prs map[int]*habitPR, fresh map[int]bool, known map[string]bool, h habitOut) (RuleChange, string) {
	text := strings.Join(strings.Fields(h.Text), " ")
	switch {
	case text == "":
		return RuleChange{}, "no text"
	case runes(text) > maxRuleRunes:
		return RuleChange{}, fmt.Sprintf("longer than a rule may be (%d characters)", maxRuleRunes)
	case known[habitNorm(text)]:
		return RuleChange{}, "already a rule, or asked before"
	}
	var nums []int
	var places, bad []string
	added := ""
	for _, e := range h.Examples {
		at, why := checkHabitExample(tree, prs, e)
		if why != "" {
			bad = append(bad, why)
			continue
		}
		if !slices.Contains(nums, e.PR) {
			nums = append(nums, e.PR)
			for _, ls := range prs[e.PR].added {
				added += strings.Join(ls, "\n") + "\n"
			}
		}
		places = appendUniq(places, fmt.Sprintf("%s:%d", strings.TrimPrefix(e.Path, "./"), at))
	}
	if len(nums) < 2 {
		why := fmt.Sprintf("the code shows it in %d merged pull %s, not 2 or more", len(nums), plural(len(nums), "request", "requests"))
		if len(bad) > 0 {
			why += ": " + bad[0]
		}
		return RuleChange{}, why
	}
	if !slices.ContainsFunc(nums, func(n int) bool { return fresh[n] }) {
		return RuleChange{}, "no pull request merged since the last run shows it"
	}
	for _, t := range ticks(text) {
		if !strings.Contains(added, t) {
			return RuleChange{}, "it names `" + t + "`, which the code of the cited pull requests doesn't contain"
		}
	}
	slices.Sort(nums)
	var proof, refs []string
	for _, n := range nums {
		proof = append(proof, fmt.Sprintf("PR #%d", n))
		refs = append(refs, fmt.Sprintf("#%d", n))
	}
	cat := strings.ToLower(h.Category)
	if !categories[cat] {
		cat = "convention"
	}
	why := fmt.Sprintf("A habit in merged pull requests %s, still in the code on the main branch.", strings.Join(refs, ", "))
	if w := strings.Join(strings.Fields(h.Why), " "); w != "" {
		why += " " + clipRunes(w, 400)
	}
	return RuleChange{Op: "add", Key: "rule:" + sha(habitNorm(text)), Text: text, Why: why, Category: cat, Proof: append(proof, places...)}, ""
}

// habitRank puts what matters most first: security, data and bugs before style.
func habitRank(cat string) int {
	if i := slices.Index([]string{"security", "data", "bug", "reliability", "performance"}, cat); i >= 0 {
		return i
	}
	return 9
}

// habitsAsked is every habit this switch asked about in the repository's learnings chat, decided or not.
func habitsAsked(o, n string) []string {
	var out []string
	dbRows(`SELECT c->>'text' FROM messages m, jsonb_array_elements(COALESCE(m.body->'proposal'->'changes', '[]')) c
		WHERE m.thread = $1 AND m.body->>'source' = 'dream' AND c->>'pass' = 'habits'`, []any{learnThread(o, n)}, func(r pgx.Rows) error {
		var s *string
		if err := r.Scan(&s); err != nil || s == nil {
			return err
		}
		out = append(out, *s)
		return nil
	})
	return out
}

type habitsMark struct {
	Since time.Time `json:"since"` // the newest merge read
}

// dreamHabitsRun is the nightly part. New merges are read in parts no bigger than the largest diff prism reviews
// (oldest first), each saved as read once it is done, so a money stop carries only the rest over.
func dreamHabitsRun(ctx context.Context, dc *dreamCtx) error {
	repo := repoKey(dc.Owner, dc.Name)
	var mark habitsMark
	getRepoJSON(repo, "dream_habits", &mark)
	var earlier, fresh []*habitPR
	for _, p := range habitMerged(repo, decisionsSince()) {
		if p.At.After(mark.Since) {
			fresh = append(fresh, p)
		} else {
			earlier = append(earlier, p)
		}
	}
	if len(fresh) == 0 {
		dc.Say("Nothing merged into the main branch since the last run.")
		return nil
	}
	save := func(at time.Time) error {
		if dc.Dry {
			return nil
		}
		return putRepoJSON(repo, "dream_habits", habitsMark{Since: at})
	}
	last := fresh[len(fresh)-1].At
	read := func(ps []*habitPR) []*habitPR {
		return slices.DeleteFunc(ps, func(p *habitPR) bool { return !p.load(dc.Owner, dc.Name) })
	}
	merged := len(fresh)
	fresh, earlier = read(fresh), read(earlier)
	dc.Count("merged", merged)
	if k := merged - len(fresh); k > 0 {
		dc.Count("without a stored diff", k)
	}
	if len(fresh) == 0 || len(fresh)+len(earlier) < 2 {
		dc.Say("Not enough merged pull requests with a stored diff to compare yet.")
		return save(last)
	}
	tree, head, err := dc.Tree()
	if err != nil {
		return fmt.Errorf("no checkout of the main branch to check habits against: %w", err)
	}
	dir, err := os.MkdirTemp("", "prism-habits-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for _, p := range append(slices.Clone(earlier), fresh...) {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.diff", p.Num)), []byte(p.diff), 0o600); err != nil {
			return err
		}
	}
	known := map[string]bool{}
	var rules []string
	for _, it := range parseLearnings(rulesOf(dc.Owner, dc.Name)).items {
		known[habitNorm(it.Text)] = true
		rules = append(rules, "- "+it.Text)
	}
	var asked []string
	for _, t := range habitsAsked(dc.Owner, dc.Name) {
		known[habitNorm(t)] = true
		asked = append(asked, "- "+t)
	}
	var said []string
	for start := 0; start < len(fresh); {
		end, size := start, int64(0)
		for end < len(fresh) && (end == start || size+int64(len(fresh[end].diff)) <= maxDiffBytes()) {
			size += int64(len(fresh[end].diff))
			end++
		}
		before := append(slices.Clone(earlier), fresh[:start]...)
		s, err := habitsPart(ctx, dc, tree, head, dir, fresh[start:end], before, known, rules, asked)
		if err != nil {
			return err
		}
		said = append(said, s)
		if err := save(fresh[end-1].At); err != nil {
			return err
		}
		start = end
	}
	dc.Say(strings.Join(said, " "))
	return save(last)
}

// habitsPart asks the model about some of the new merges, with every earlier one to compare, and proposes the habits
// Go checked, most important first.
func habitsPart(ctx context.Context, dc *dreamCtx, tree, head, dir string, fresh, before []*habitPR, known map[string]bool, rules, asked []string) (string, error) {
	list := func(ps []*habitPR) string {
		if len(ps) == 0 {
			return "(none)"
		}
		var b strings.Builder
		for _, p := range ps {
			fmt.Fprintf(&b, "- #%d %s (%d.diff: %s)\n", p.Num, untrustedText(strings.Join(strings.Fields(p.Title), " ")), p.Num, strings.Join(sortedKeys(p.added), ", "))
		}
		return b.String()
	}
	orNone := func(xs []string) string { return cmp.Or(strings.Join(xs, "\n"), "(none)") }
	run := ModelRun{Schema: habitsSchema, Dir: tree, AddDirs: []string{dir}, MaxTurns: 40, Timeout: 15 * time.Minute, Effort: "medium",
		Prompt: fill(prompt("dream_habits.md"), map[string]string{"repo": dc.Repo, "prs": "the folder " + dir,
			"dir": fmt.Sprintf("The repository's main branch is checked out read-only in your working directory (commit %s).", shortSHA(head)),
			"new": list(fresh), "earlier": list(before), "rules": untrustedText(orNone(rules)), "asked": untrustedText(orNone(asked))})}
	var out struct {
		Summary string     `json:"summary"`
		Habits  []habitOut `json:"habits"`
	}
	if err := dc.Model(ctx, run, &out); err != nil {
		return "", err
	}
	prs, isNew := map[int]*habitPR{}, map[int]bool{}
	for _, p := range before {
		prs[p.Num] = p
	}
	for _, p := range fresh {
		prs[p.Num], isNew[p.Num] = p, true
	}
	var ok []RuleChange
	for _, h := range out.Habits {
		c, why := checkHabit(tree, prs, isNew, known, h)
		if why != "" {
			dc.Refuse(clipRunes(cmp.Or(strings.Join(strings.Fields(h.Text), " "), "(a habit with no text)"), 200), why)
			dc.Count("refused", 1)
			continue
		}
		known[habitNorm(c.Text)] = true
		ok = append(ok, c)
	}
	slices.SortStableFunc(ok, func(a, b RuleChange) int { return habitRank(a.Category) - habitRank(b.Category) })
	for _, c := range ok {
		dc.Propose(c)
	}
	dc.Count("read", len(fresh))
	dc.Count("asked", len(ok))
	return strings.Join(strings.Fields(out.Summary), " "), nil
}
