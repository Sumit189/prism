package main

// The "share" dreaming switch (Settings → Dreaming): Share learnings across repos. When the same learning shows up
// in several repos, suggest moving it to your team’s shared learnings, and flag learnings that contradict each other
// across repos. You keep or discard each suggestion.
//
// It reads every learning prism knows: each repository's local rules, each listed repository's committed
// .github/prism/learnings.md, and the team's learnings (learnings/global.md built in, plus the team learnings kept
// from this switch, in the database). Go does the finding, the model only confirms:
//   - Near-duplicates: the same words once punctuation and case are gone, or most of the meaningful words in common
//     with the same backticked names and the same direction (both "do", or both "don't"). A group of them in two or
//     more repositories becomes ONE proposal listing the repositories: keep the learning once in the team's
//     learnings (every repository's reviews read them; a public one's leave out rules moved from a private one,
//     teamRulesForAudience) and remove the local copies. Found in Go, so it is queued on
//     every merge too.
//   - Contradictions: two learnings in different repositories with the same anchors (a backticked name in common, or
//     most words in common) where one says to do it and the other not to. That is only a candidate: at night the
//     model confirms or rejects each one and words it, within the money caps, and Go checks the answer (a pair it
//     was asked about, a reason, no name the two learnings don't name). On a merge, without a model, only the
//     strongest candidates (the same names, most words in common) are asked about, in Go's words.
//
// Nothing changes until an admin keeps an item in the learnings chat. Keeping a move adds the learning to the team's
// learnings (repo_docs "*" kind "team_rules", versioned like every learnings change (learnversions.go), undone with
// POST /api/learnings/team/restore) and removes each local copy through the versioned path (each repository's Undo).
// Keeping a conflict marks the local learnings involved with conflict="…", which reviews see, also versioned.
//
// The model's verdicts are kept with the run's report (repo_docs "*" kind "dream_share"), keyed by the two texts, so
// a pair is paid for once and checked again only when one of its texts changes.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
)

func init() {
	registerDreamPass(&dreamPass{Key: "share", Name: "Share learnings across repos",
		Desc:  "When the same learning shows up in several repos, suggest moving it to your team’s shared learnings, and flag learnings that contradict each other across repos. You keep or discard each suggestion.",
		Model: true, DefaultOn: true, OnMerge: dreamShareOnMerge, Run: dreamShareRun, Digest: dreamShareDigest})
	registerDreamApply("share_move", applyShareMove)
	registerDreamApply("share_conflict", applyShareConflict)
}

// ---- the learnings, from every place ----

// shareEntry is one learning: a bullet of a repository's local rules, of its committed shared file, or of the team's.
type shareEntry struct {
	Repo   string // "owner/name" as listed; "" for the team's learnings
	Where  string // local | shared | team
	Text   string
	Origin string
	Cats   []string
	norm   string          // the words, lower case, punctuation gone
	words  map[string]bool // the meaningful words: no filler, no do/don't
	ticks  []string        // the backticked names, sorted
	neg    bool            // says not to do something
}

func (e *shareEntry) label() string {
	switch e.Where {
	case "team":
		return "team learnings"
	case "shared":
		return e.Repo + " (" + sharedPath + ")"
	}
	return e.Repo
}

// owner is who holds the learning, for "in two or more repos": the repository, or the team.
func (e *shareEntry) owner() string { return cmp.Or(strings.ToLower(e.Repo), "team") }

// shareSharedFile reads a listed repository's committed shared learnings from its cached clone (no network); a
// variable so tests don't need a clone.
var shareSharedFile = func(owner, name string) string { return sharedLearnings(owner, name, "") }

// teamRules is the team learnings this switch's kept moves wrote: read by every repository's reviews (teamLearnings).
func teamRules() string { s, _ := repoDoc(acrossRepos, "team_rules"); return s }

var (
	shareStop = setOf("a", "an", "the", "is", "are", "be", "been", "to", "of", "in", "on", "for", "and", "or", "it", "its",
		"this", "that", "these", "those", "with", "as", "by", "at", "from", "we", "you", "our", "your", "i", "t", "s",
		"do", "does", "should", "must", "always", "can", "will", "please", "here", "there", "when", "if", "so")
	shareNeg = setOf("never", "not", "no", "don", "dont", "doesn", "isn", "aren", "shouldn", "mustn", "cannot",
		"avoid", "without", "nor", "forbid", "forbidden", "disallow", "stop", "skip", "ignore")
)

func setOf(ws ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range ws {
		m[w] = true
	}
	return m
}

func shareNorm(s string) string {
	return strings.Join(wordRe.FindAllString(strings.ToLower(s), -1), " ")
}

func newShareEntry(repo, where string, it *Item) *shareEntry {
	e := &shareEntry{Repo: repo, Where: where, Text: it.Text, Origin: it.Origin, Cats: it.Cats, norm: shareNorm(it.Text), words: map[string]bool{}}
	for _, w := range strings.Fields(e.norm) {
		switch {
		case shareNeg[w]:
			e.neg = true
		case !shareStop[w]:
			e.words[w] = true
		}
	}
	e.ticks = ticks(it.Text)
	slices.Sort(e.ticks)
	return e
}

// shareEntries is every learning prism knows, from every repository and the team.
func shareEntries() []*shareEntry {
	var out []*shareEntry
	add := func(repo, where, text string) {
		for _, it := range parseLearnings(text).items {
			if strings.TrimSpace(it.Text) != "" {
				out = append(out, newShareEntry(repo, where, it))
			}
		}
	}
	for _, repo := range dreamTargets() {
		o, n, _ := strings.Cut(repo, "/")
		add(repo, "local", rulesOf(o, n))
	}
	for _, r := range getSettings().Repos {
		o, n, _ := strings.Cut(r.Repo, "/")
		add(r.Repo, "shared", shareSharedFile(o, n))
	}
	g, _ := assets.ReadFile("learnings/global.md")
	add("", "team", string(g))
	add("", "team", teamRules())
	return out
}

func wordJaccard(a, b map[string]bool) float64 {
	inter := 0
	for w := range a {
		if b[w] {
			inter++
		}
	}
	if u := len(a) + len(b) - inter; u > 0 {
		return float64(inter) / float64(u)
	}
	return 0
}

// shareDup: the same learning, in other words. Different backticked names are different subjects, and "do" and
// "don't" are never duplicates.
func shareDup(a, b *shareEntry) bool {
	if a.norm == b.norm {
		return true
	}
	if a.neg != b.neg || !slices.Equal(a.ticks, b.ticks) {
		return false
	}
	j := wordJaccard(a.words, b.words)
	return j >= 0.6 || (len(a.ticks) > 0 && j >= 0.4)
}

// shareClash: a candidate contradiction, the same anchors and opposite directions. strong: the same names and most
// words in common, asked about on a merge without the model.
func shareClash(a, b *shareEntry) (clash, strong bool) {
	if a.neg == b.neg || a.norm == b.norm {
		return false, false
	}
	common := 0
	for _, t := range a.ticks {
		if slices.Contains(b.ticks, t) {
			common++
		}
	}
	j := wordJaccard(a.words, b.words)
	clash = (common > 0 && j >= 0.3) || j >= 0.5
	strong = clash && len(a.ticks) > 0 && slices.Equal(a.ticks, b.ticks) && j >= 0.5
	return clash, strong
}

// ---- what Go finds ----

// shareGroup is one learning repeated across repositories.
type shareGroup struct {
	entries []*shareEntry
	key     string
}

// sharePair is one candidate contradiction.
type sharePair struct {
	a, b   *shareEntry
	strong bool
	key    string // the proposal's key: the two learnings, wherever they are
	hash   string // the verdict's key: the two texts
}

type shareFound struct {
	entries []*shareEntry
	repos   int // repositories with learnings (the team's not counted)
	groups  []*shareGroup
	pairs   []*sharePair
}

func shareProtected(es ...*shareEntry) bool {
	for _, e := range es {
		if slices.ContainsFunc(e.Cats, func(c string) bool { return protectedKind(c, "") }) {
			return true
		}
	}
	return false
}

// shareFind compares every learning with every learning of another repository (no cap: the work is words, no model).
// With a focus repository (a merge's), only that repository's own learnings are compared with the others: what the
// merge can have changed, at a cost that grows with its rules times all, not all squared; the night compares all.
func shareFind(focus string) shareFound {
	f := shareFound{entries: shareEntries()}
	es := f.entries
	owners := map[string]bool{}
	isFocus := func(e *shareEntry) bool { return e.Where == "local" && strings.EqualFold(e.Repo, focus) }
	parent := make([]int, len(es))
	for i := range parent {
		parent[i] = i
	}
	var root func(int) int
	root = func(i int) int {
		if parent[i] != i {
			parent[i] = root(parent[i])
		}
		return parent[i]
	}
	for _, a := range es {
		if a.Repo != "" {
			owners[a.owner()] = true
		}
	}
	for i, a := range es {
		if focus != "" && !isFocus(a) {
			continue
		}
		lo := i + 1
		if focus != "" {
			lo = 0 // a focus entry against every other entry, before it too
		}
		for j := lo; j < len(es); j++ {
			b := es[j]
			if j == i || a.owner() == b.owner() { // within one repository: the tidy switch's work
				continue
			}
			if shareDup(a, b) {
				parent[root(i)] = root(j)
			} else if c, strong := shareClash(a, b); c {
				p := &sharePair{a: a, b: b, strong: strong}
				if p.a.Repo+p.a.Where+p.a.norm > p.b.Repo+p.b.Where+p.b.norm {
					p.a, p.b = p.b, p.a
				}
				p.key = "conflict:" + sha(p.a.owner()+"\x00"+p.a.Where+"\x00"+p.a.norm+"\x00"+p.b.owner()+"\x00"+p.b.Where+"\x00"+p.b.norm)
				p.hash = sha(p.a.Text + "\x00" + p.b.Text)
				f.pairs = append(f.pairs, p)
			}
		}
	}
	f.repos = len(owners)
	by := map[int]*shareGroup{}
	for i, e := range es {
		r := root(i)
		if by[r] == nil {
			by[r] = &shareGroup{}
		}
		by[r].entries = append(by[r].entries, e)
	}
	for _, g := range by {
		held := map[string]bool{}
		var srcs []string
		for _, e := range g.entries {
			held[e.owner()] = true
			srcs = append(srcs, e.owner()+":"+e.Where)
		}
		if len(held) < 2 {
			continue
		}
		slices.Sort(srcs)
		g.key = "move:" + sha(shareCanon(g).norm+"\x00"+strings.Join(slices.Compact(srcs), ","))
		f.groups = append(f.groups, g)
	}
	// what matters first: security and data, then the most repositories
	slices.SortFunc(f.groups, func(x, y *shareGroup) int {
		return cmp.Or(boolFirst(shareProtected(x.entries...), shareProtected(y.entries...)), len(y.entries)-len(x.entries), strings.Compare(x.key, y.key))
	})
	slices.SortFunc(f.pairs, func(x, y *sharePair) int {
		return cmp.Or(boolFirst(shareProtected(x.a, x.b), shareProtected(y.a, y.b)), boolFirst(x.strong, y.strong), strings.Compare(x.key, y.key))
	})
	return f
}

func boolFirst(a, b bool) int {
	switch {
	case a && !b:
		return -1
	case b && !a:
		return 1
	}
	return 0
}

// shareCanon is the wording a move keeps: the team's when it has one, else the one most repositories use, else the
// longest (it keeps the most specifics).
func shareCanon(g *shareGroup) *shareEntry {
	n := map[string]int{}
	for _, e := range g.entries {
		n[e.norm]++
	}
	best := g.entries[0]
	for _, e := range g.entries[1:] {
		if c := cmp.Or(boolFirst(e.Where == "team", best.Where == "team"), n[best.norm]-n[e.norm], runes(best.Text)-runes(e.Text), strings.Compare(e.Text, best.Text)); c < 0 {
			best = e
		}
	}
	return best
}

func (g *shareGroup) locals() []*shareEntry {
	var out []*shareEntry
	for _, e := range g.entries {
		if e.Where == "local" {
			out = append(out, e)
		}
	}
	return out
}

func (g *shareGroup) labels() []string {
	var out []string
	for _, e := range g.entries {
		out = appendUniq(out, e.label())
	}
	slices.Sort(out)
	return out
}

// ---- asking an admin ----

// shareAsked says whether a key was asked about in any of the repositories' learnings chats: a finding is asked once,
// wherever it was asked, whatever was decided.
type shareAsked map[string]map[string]bool

func (s shareAsked) any(key string, repos ...string) bool {
	for _, r := range repos {
		if r == "" {
			continue
		}
		o, n, _ := strings.Cut(r, "/")
		t := learnThread(o, n)
		if s[t] == nil {
			s[t] = dreamKeys(t)
		}
		if s[t]["share:"+key] {
			return true
		}
	}
	return false
}

// shareHome is the repository whose learnings chat gets the item: the merged one when it holds the learning, else
// the first repository (by name) with a copy of its own, else the first with a committed one.
func shareHome(merged string, es ...*shareEntry) string {
	var mine, any []string
	for _, e := range es {
		if e.Repo == "" {
			continue
		}
		any = append(any, e.Repo)
		if e.Where == "local" {
			if strings.EqualFold(e.Repo, merged) {
				return e.Repo
			}
			mine = append(mine, e.Repo)
		}
	}
	slices.SortFunc(mine, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	slices.SortFunc(any, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	if len(mine) > 0 {
		return mine[0]
	}
	if len(any) > 0 {
		return any[0]
	}
	return ""
}

func entryRepos(es ...*shareEntry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Repo)
	}
	return out
}

func shareCategory(es ...*shareEntry) string {
	var first string
	for _, e := range es {
		for _, c := range e.Cats {
			if protectedKind(c, "") {
				return c
			}
			first = cmp.Or(first, c)
		}
	}
	return first
}

// proposeMove asks to keep a repeated learning once, in the team's learnings, and to remove the local copies. A
// group with no local copy (committed files and the team only) is noted: prism has nothing of its own to change.
func proposeMove(dc *dreamCtx, g *shareGroup, asked shareAsked) {
	labels := g.labels()
	canon := shareCanon(g)
	locals := g.locals()
	if len(locals) == 0 {
		dc.Count("repeated in committed files", 1)
		dc.Note("repeated", fmt.Sprintf("“%s” is in %s; prism changes none of them (a committed file changes by a pull request).", clipRunes(canon.Text, 200), strings.Join(labels, ", ")), labels...)
		return
	}
	if asked.any(g.key, entryRepos(g.entries...)...) {
		dc.Count("already asked", 1)
		return
	}
	dc.Count("repeated", 1)
	inTeam := slices.ContainsFunc(g.entries, func(e *shareEntry) bool { return e.Where == "team" })
	copies := map[string][]string{}
	for _, e := range locals {
		copies[e.Repo] = appendUniq(copies[e.Repo], e.Text)
	}
	data := map[string]string{}
	var repos []string
	for r, ts := range copies {
		repos = append(repos, r)
		data["copy:"+r] = strings.Join(ts, "\n")
	}
	slices.Sort(repos)
	data["repos"] = strings.Join(repos, "\n")
	// every repository whose learning is in the group, committed files too: the kept wording may come from any of
	// them, and the team rule's provenance must name them all so a public repository's review never reads a private
	// one's wording (teamRulesForAudience)
	var sources []string
	for _, e := range g.entries {
		if e.Repo != "" && !slices.ContainsFunc(sources, func(s string) bool { return strings.EqualFold(s, e.Repo) }) {
			sources = append(sources, e.Repo)
		}
	}
	slices.Sort(sources)
	data["sources"] = strings.Join(sources, "\n")
	why := fmt.Sprintf("The same learning is in %s. Keep it once in your team’s shared learnings (every repository’s reviews read them) and remove the copies from %s.",
		strings.Join(labels, ", "), strings.Join(repos, ", "))
	if inTeam {
		data["team"] = "already"
		why = fmt.Sprintf("Your team’s learnings already say this, and %s repeat it. Keep to remove the copies from %s.", strings.Join(repos, ", "), strings.Join(repos, ", "))
	}
	if slices.ContainsFunc(g.entries, func(e *shareEntry) bool { return e.Where == "shared" }) {
		why += " Copies in a committed " + sharedPath + " stay until a pull request removes them."
	}
	dc.ProposeFor(shareHome(dc.Merged, g.entries...), RuleChange{Op: "share_move", Key: g.key, Text: canon.Text, Why: why,
		Category: shareCategory(g.entries...), Proof: labels, Data: data})
}

// proposeConflict asks an admin about two learnings that contradict each other. text is the model's sentence, or Go's
// on a merge.
func proposeConflict(dc *dreamCtx, p *sharePair, text string) {
	data := map[string]string{"a_repo": p.a.Repo, "a_where": p.a.Where, "a_text": p.a.Text, "b_repo": p.b.Repo, "b_where": p.b.Where, "b_text": p.b.Text}
	dc.Count("conflicts", 1)
	dc.ProposeFor(shareHome(dc.Merged, p.a, p.b), RuleChange{Op: "share_conflict", Key: p.key, Text: text,
		Why:      fmt.Sprintf("%s says “%s”; %s says “%s”. Keep to mark both as conflicting, so reviews see it; discard if both are right in their own repository.", p.a.label(), p.a.Text, p.b.label(), p.b.Text),
		Category: shareCategory(p.a, p.b), Proof: []string{p.a.label(), p.b.label()}, Data: data})
}

func goConflictText(p *sharePair) string {
	return fmt.Sprintf("%s and %s give opposite advice about the same thing: decide which one holds.", p.a.label(), p.b.label())
}

// ---- the two parts ----

// dreamShareOnMerge is the instant part, run on every merge into the main branch (Go only, no model): the merged
// repository's learnings (the lessons its merges just added among them) against every other repository's.
func dreamShareOnMerge(ctx context.Context, dc *dreamCtx) error {
	f := shareFind(dc.Merged)
	asked := shareAsked{}
	mine := func(es ...*shareEntry) bool {
		return slices.ContainsFunc(es, func(e *shareEntry) bool { return e.Where == "local" && strings.EqualFold(e.Repo, dc.Merged) })
	}
	later := 0
	for _, g := range f.groups {
		if mine(g.entries...) {
			proposeMove(dc, g, asked)
		}
	}
	for _, p := range f.pairs {
		switch {
		case !mine(p.a, p.b):
		case !p.strong:
			later++ // the model confirms it tonight
		case asked.any(p.key, p.a.Repo, p.b.Repo):
			dc.Count("already asked", 1)
		default:
			proposeConflict(dc, p, goConflictText(p))
		}
	}
	if later > 0 {
		dc.Count("to check tonight", later)
	}
	c := dc.Section.Counts
	dc.Say(fmt.Sprintf("Compared %s’s learnings with every other repository’s and the team’s: %d repeated, %d %s, %d to check with the model tonight.",
		cmp.Or(dc.Merged, "the merged repository"), c["repeated"], c["conflicts"], plural(c["conflicts"], "conflict", "conflicts"), later))
	return nil
}

// dreamShareRun is the nightly part: every repeated learning is proposed as a move; every candidate contradiction not
// asked about yet goes to the model (once per pair of texts), within the money caps.
func dreamShareRun(ctx context.Context, dc *dreamCtx) error {
	f := shareFind("")
	asked := shareAsked{}
	dc.Count("learnings", len(f.entries))
	dc.Count("repos", f.repos)
	for _, g := range f.groups {
		proposeMove(dc, g, asked)
	}
	checked := loadShareChecked()
	keep := map[string]shareVerdict{}
	var todo []*sharePair
	for _, p := range f.pairs {
		if v, ok := checked[p.hash]; ok {
			keep[p.hash] = v
		}
		if asked.any(p.key, p.a.Repo, p.b.Repo) {
			dc.Count("already asked", 1)
			continue
		}
		v, ok := checked[p.hash]
		switch {
		case !ok:
			todo = append(todo, p)
		case v.Conflict:
			proposeConflict(dc, p, v.Why)
		default:
			dc.Count("not conflicts", 1)
		}
	}
	err := shareConfirm(ctx, dc, todo, keep)
	if !dc.Dry {
		if serr := putRepoJSON(acrossRepos, "dream_share", keep); serr != nil {
			err = cmp.Or(err, serr)
		}
	}
	c := dc.Section.Counts
	dc.Say(fmt.Sprintf("Compared %d learnings across %d repositories and the team’s: %d repeated, %d %s.",
		len(f.entries), f.repos, c["repeated"], c["conflicts"], plural(c["conflicts"], "conflict", "conflicts")))
	return err
}

// shareVerdict is the model's answer about one pair, kept by the pair's texts.
type shareVerdict struct {
	Conflict bool   `json:"conflict"`
	Why      string `json:"why,omitempty"`
	At       string `json:"at"`
}

func loadShareChecked() map[string]shareVerdict {
	m := map[string]shareVerdict{}
	getRepoJSON(acrossRepos, "dream_share", &m)
	return m
}

var shareSchema = object(obj{
	"results": array(object(obj{"id": str, "conflict": obj{"type": "boolean"}, "why": str}, "id", "conflict", "why")),
}, "results")

// shareBatchBytes keeps one model call's pairs readable (a size, not a count: every pair is checked, in more calls).
const shareBatchBytes = 24000

// shareConfirm asks the model about the candidate pairs, a batch at a time, and keeps what Go accepts. It stops at the
// money caps; the pairs left are asked next night.
func shareConfirm(ctx context.Context, dc *dreamCtx, todo []*sharePair, keep map[string]shareVerdict) error {
	for len(todo) > 0 {
		type side struct {
			Where string `json:"where"`
			Text  string `json:"text"`
		}
		type pair struct {
			ID string `json:"id"`
			A  side   `json:"a"`
			B  side   `json:"b"`
		}
		var batch []pair
		byID := map[string]*sharePair{}
		size := 0
		for len(todo) > 0 && (len(batch) == 0 || size < shareBatchBytes) {
			p := todo[0]
			todo = todo[1:]
			id := fmt.Sprintf("C%d", len(batch)+1)
			byID[id] = p
			batch = append(batch, pair{ID: id, A: side{p.a.label() + " (" + p.a.Where + ")", untrustedText(p.a.Text)}, B: side{p.b.label() + " (" + p.b.Where + ")", untrustedText(p.b.Text)}})
			size += len(p.a.Text) + len(p.b.Text) + 80
		}
		pb, _ := json.MarshalIndent(batch, "", " ")
		var out struct {
			Results []struct {
				ID       string `json:"id"`
				Conflict bool   `json:"conflict"`
				Why      string `json:"why"`
			} `json:"results"`
		}
		run := ModelRun{Prompt: fill(prompt("dream_share.md"), map[string]string{"pairs": string(pb)}), Schema: shareSchema,
			MaxTurns: 2, Timeout: 5 * time.Minute, Effort: "medium"}
		if err := dc.Model(ctx, run, &out); err != nil {
			return err
		}
		dc.Count("checked by the model", len(batch))
		seen := map[string]bool{}
		for _, r := range out.Results {
			p := byID[r.ID]
			if why := shareCheck(r.ID, r.Conflict, r.Why, p, seen); why != "" {
				dc.Refuse("pair "+cmp.Or(r.ID, "without an id"), why)
				continue
			}
			seen[r.ID] = true
			why := strings.Join(strings.Fields(r.Why), " ")
			keep[p.hash] = shareVerdict{Conflict: r.Conflict, Why: why, At: time.Now().Format(time.RFC3339)}
			if !r.Conflict {
				dc.Count("not conflicts", 1)
				continue
			}
			proposeConflict(dc, p, why)
		}
	}
	return nil
}

// shareCheck is Go's check of one answer: a pair prism asked about, answered once, a conflict with a reason of a
// sentence or two that names nothing the two learnings don't name. "" accepts it.
func shareCheck(id string, conflict bool, why string, p *sharePair, seen map[string]bool) string {
	switch {
	case p == nil:
		return "not one of the pairs prism asked about"
	case seen[id]:
		return "answered twice"
	case !conflict:
		return ""
	case strings.TrimSpace(why) == "":
		return "a conflict without a reason"
	case runes(why) > maxRuleRunes:
		return fmt.Sprintf("the reason is longer than %d characters", maxRuleRunes)
	}
	for _, t := range ticks(why) {
		if !slices.Contains(p.a.ticks, t) && !slices.Contains(p.b.ticks, t) {
			return "the reason names `" + t + "`, which neither learning mentions"
		}
	}
	return ""
}

// dreamShareDigest is what the switch reads, from the database alone: every repository's rules, the team's, the
// listed repositories and their main branch's head (a committed shared file changes with it). Unchanged: skipped.
func dreamShareDigest(dc *dreamCtx) string {
	var rules, heads string
	if err := dbScan(`SELECT COALESCE(string_agg(repo || ':' || kind || ':' || md5(body), ',' ORDER BY repo, kind), '') FROM repo_docs
		WHERE kind = 'rules' OR (repo = $1 AND kind = 'team_rules')`, []any{acrossRepos}, &rules); err != nil {
		return ""
	}
	if err := dbScan(`SELECT COALESCE(string_agg(repo || ':' || head, ',' ORDER BY repo), '') FROM graph_state`, nil, &heads); err != nil {
		return ""
	}
	var repos []string
	for _, r := range getSettings().Repos {
		repos = append(repos, strings.ToLower(r.Repo))
	}
	slices.Sort(repos)
	g, _ := assets.ReadFile("learnings/global.md")
	return sha(rules + "\x00" + heads + "\x00" + strings.Join(repos, ",") + "\x00" + string(g))
}

// ---- what keeping an item does ----

// applyShareMove keeps a repeated learning once in the team's learnings and removes the local copies, each through
// the versioned path. Go checks first that every copy is still there word for word; otherwise nothing changes.
func applyShareMove(_, _ string, c RuleChange, by string) error {
	repos := strings.Fields(c.Data["repos"])
	if len(repos) == 0 {
		return codeErr{400, "this suggestion names no repository"}
	}
	copies := map[string][]string{}
	for _, r := range repos {
		o, n, ok := strings.Cut(r, "/")
		if !ok {
			return codeErr{400, "not a repository: " + r}
		}
		have := rulesList(rulesOf(o, n))
		for _, t := range strings.Split(c.Data["copy:"+r], "\n") {
			if t = strings.TrimSpace(t); t == "" {
				continue
			}
			if !slices.Contains(have, t) {
				return codeErr{409, fmt.Sprintf("the learning “%s” in %s changed since prism suggested this. Nothing was changed.", clipRunes(t, 80), r)}
			}
			copies[r] = append(copies[r], t)
		}
	}
	m := c.metaFor(by, srcShared)
	if c.Data["team"] == "" {
		from := slices.Clone(repos) // the repositories the wording may come from (proposeMove's sources), for its audience
		for _, s := range strings.Fields(c.Data["sources"]) {
			if !slices.ContainsFunc(from, func(r string) bool { return strings.EqualFold(r, s) }) {
				from = append(from, s)
			}
		}
		if err := addTeamRule(c.Text, "dreaming-share:"+strings.Join(from, ","), m); err != nil {
			return err
		}
	}
	for _, r := range repos {
		var cs []RuleChange
		for _, t := range copies[r] {
			cs = append(cs, RuleChange{Op: "remove", Old: t, Why: "moved to the team’s shared learnings (kept by an admin)"})
		}
		if len(cs) == 0 {
			continue
		}
		o, n, _ := strings.Cut(r, "/")
		if _, err := applyRuleChangesAs(o, n, cs, "", m); err != nil {
			return err
		}
	}
	return nil
}

const teamRulesHead = "# Team learnings\n\nRead by every repository's reviews. Kept from nightly dreaming's suggestions; Undo puts back the version before the last change.\n\n"

// addTeamRule adds one learning to the team's (unless it is there already), as a version recording m.
func addTeamRule(text, source string, m ruleMeta) error {
	text = strings.Join(strings.Fields(text), " ")
	learningsMu.Lock()
	defer learningsMu.Unlock()
	_, err := changeRules(acrossRepos, m, func(cur string) (string, error) {
		for _, t := range rulesList(cur) {
			if shareNorm(t) == shareNorm(text) {
				return cur, nil
			}
		}
		body := cur
		if strings.TrimSpace(body) == "" {
			body = teamRulesHead
		} else if !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		return body + fmt.Sprintf("- %s <!-- from %s at=%s -->\n", text, strings.Join(strings.Fields(source), "_"), time.Now().Format(time.RFC3339)), nil
	})
	return err
}

// restoreTeamRules undoes the newest change to the team's learnings not undone yet (a new version: history is kept),
// and says so in the archive.
func restoreTeamRules(by string, want int64) (string, error) {
	note, err := undoNewest(acrossRepos, by, "no earlier version of the team’s learnings to restore", want)
	if err != nil {
		return "", err
	}
	if err := appendRepoDoc(acrossRepos, "archive", fmt.Sprintf("\n## Undone %s: %s\n\nThe team’s learnings went back to how they were before it.\n", time.Now().Format(time.RFC3339), note)); err != nil {
		log.Printf("team learnings archive: %v", err)
	}
	return note, nil
}

// applyShareConflict marks each local learning of a kept conflict with conflict="…" (reviews see it), versioned. A
// side in a committed file or the team's built-in learnings is left as it is.
func applyShareConflict(_, _ string, c RuleChange, by string) error {
	type side struct{ repo, where, text, other string }
	sides := []side{
		{c.Data["a_repo"], c.Data["a_where"], c.Data["a_text"], cmp.Or(c.Data["b_repo"], "team learnings")},
		{c.Data["b_repo"], c.Data["b_where"], c.Data["b_text"], cmp.Or(c.Data["a_repo"], "team learnings")},
	}
	for _, s := range sides { // checked first: both sides, or nothing
		if s.where != "local" {
			continue
		}
		o, n, ok := strings.Cut(s.repo, "/")
		if !ok || !slices.Contains(rulesList(rulesOf(o, n)), s.text) {
			return codeErr{409, fmt.Sprintf("the learning “%s” in %s changed since prism asked. Nothing was changed.", clipRunes(s.text, 80), s.repo)}
		}
	}
	for _, s := range sides {
		if s.where != "local" {
			continue
		}
		o, n, _ := strings.Cut(s.repo, "/")
		note := c.Text + " (see " + s.other + ")"
		if !crossRepoTextAllowed(s.repo, s.other) { // the note is in every review's prompt of this repository
			note = "conflicts with a learning in another repository; see the learnings chat"
		}
		if err := markConflict(o, n, s.text, note, c.metaFor(by, srcShared)); err != nil {
			return err
		}
	}
	return nil
}

// crossRepoTextAllowed: text about repository from (its name, its rule's gist) may be written into to's rules, which
// every review of to reads and can quote on a pull request: to is private, or from is public (or not a repository:
// the team's learnings). GitHub not saying counts as public for to and private for from (fail closed), as
// teamRulesForAudience does.
func crossRepoTextAllowed(to, from string) bool {
	if fo, fn, ok := strings.Cut(from, "/"); !ok {
		return true
	} else if m, err := repoMetaOf(fo, fn); err == nil && !m.Private {
		return true
	}
	to2o, to2n, ok := strings.Cut(to, "/")
	if !ok {
		return false
	}
	m, err := repoMetaOf(to2o, to2n)
	return err == nil && m.Private
}

var conflictKV = regexp.MustCompile(`\s*conflict=("[^"]*"|\S+)`)

// markConflict sets conflict="note" in a rule's provenance comment (replacing an earlier one), as a version.
func markConflict(o, n, text, note string, m ruleMeta) error {
	note = clipRunes(strings.Join(strings.Fields(strings.NewReplacer(`"`, "'", "-->", "->", "<!--", "").Replace(note)), " "), 300)
	learningsMu.Lock()
	defer learningsMu.Unlock()
	_, err := changeRules(repoKey(o, n), m, func(cur string) (string, error) {
		lines := strings.Split(cur, "\n")
		at, end := ruleSpan(lines, text)
		if at < 0 {
			return cur, codeErr{409, fmt.Sprintf("the learning “%s” changed since prism asked.", clipRunes(text, 80))}
		}
		at = end - 1 // a wrapped rule's provenance comment ends its last line
		l := strings.TrimRight(lines[at], " ")
		if m := provRe.FindStringSubmatchIndex(l); m != nil {
			inner := strings.TrimSpace(conflictKV.ReplaceAllString(l[m[2]:m[3]], ""))
			l = l[:m[0]] + " <!-- " + strings.TrimSpace(inner+` conflict="`+note+`"`) + " -->"
		} else {
			l += ` <!-- conflict="` + note + `" -->`
		}
		lines[at] = l
		return strings.Join(lines, "\n"), nil
	})
	return err
}
