package main

// Cross-repo impact: what a pull request means for the other repositories it reaches. One finding can name several
// (Finding.Repos), each with what must change there and the counterpart path:line in that repository's checkout:
//   - breaks: the two sides disagree now (a renamed field a client still reads, a removed route still called);
//   - needs_change: this PR only keeps working once that repository changes too (a new required field its client
//     must send, a new enum value a consumer must handle, a renamed event a subscriber listens for).
//
// Both kinds need code from both sides. Go checks it before the verifier runs (checkCrossRepo), and a verifier must
// cite the other side to verify one (decide, citesOtherSide). "May affect" heads-ups (HeadsUp) are consumers of a
// changed interface with no break shown: not findings, never verified, counted or posted on a line.
//
// All of it is listed under "Other repositories", grouped by repository, in the PR summary and the summary comment
// (otherReposSection) and on the review page (ui/app.js). Only repositories checked out for this review can be named
// there: the linked ones (relatedOf) and those the code graph found depending on the change (graphOnlyRelated), both
// after relatedForAudience, so a public pull request never shows a private repository's code.

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CrossRepo is one other repository a finding reaches.
type CrossRepo struct {
	Repo   string `json:"repo"`             // owner/name
	Kind   string `json:"kind"`             // breaks | needs_change
	Change string `json:"change,omitempty"` // what must change there, in a sentence
	Path   string `json:"path,omitempty"`   // the counterpart, relative to that repository's root
	Line   int    `json:"line,omitempty"`
	Code   string `json:"code,omitempty"` // the counterpart line, as read from its checkout
}

// HeadsUp is code in another repository that reads something this PR changed, with no break shown ("may affect").
type HeadsUp struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	Line int    `json:"line"`
	Code string `json:"code,omitempty"`
	Note string `json:"note"`           // what it reads and why it may be affected
	From string `json:"from,omitempty"` // the changed code in this PR, path:line
}

// crossRepos is what a finding says about other repositories. A review stored before Repos existed has only Repo.
func crossRepos(f *Finding) []CrossRepo {
	if len(f.Repos) > 0 || f.Repo == "" {
		return f.Repos
	}
	return []CrossRepo{{Repo: f.Repo, Kind: "breaks"}}
}

// otherSide splits an "owner/name:path" the model wrote for code in another repository.
func otherSide(p string) (repo, rest string, ok bool) {
	repo, rest, ok = strings.Cut(strings.Trim(strings.TrimSpace(p), "`"), ":")
	if !ok {
		return "", "", false
	}
	o, n, ok := parseRepoRef(repo)
	if !ok || strings.Count(repo, "/") != 1 {
		return "", "", false
	}
	return o + "/" + n, rest, true
}

// rawCrossRepos reads a raw finding's other repositories. An older output names one in repo, with its counterpart as
// an evidence entry "owner/name:path"; that entry becomes the counterpart.
func rawCrossRepos(f rawFinding) []CrossRepo {
	in := f.Repos
	if len(in) == 0 && strings.TrimSpace(f.Repo) != "" {
		c := CrossRepo{Repo: f.Repo, Kind: "breaks"}
		for _, e := range f.Evidence {
			if repo, p, ok := otherSide(e.Path); ok && strings.EqualFold(repo, strings.TrimSpace(f.Repo)) {
				c.Path, c.Line, c.Code = p, e.Line, e.Code
				break
			}
		}
		in = []CrossRepo{c}
	}
	var out []CrossRepo
	for _, c := range in {
		o, n, ok := parseRepoRef(strings.Trim(strings.TrimSpace(c.Repo), "`"))
		if !ok {
			continue
		}
		c.Repo = o + "/" + n
		if repo, p, ok := otherSide(c.Path); ok && strings.EqualFold(repo, c.Repo) {
			c.Path = p // the model wrote the counterpart as it cites it in a ref
		}
		if c.Kind != "needs_change" {
			c.Kind = "breaks"
		}
		c.Change = strings.TrimSpace(c.Change)
		if !slices.ContainsFunc(out, func(x CrossRepo) bool {
			return strings.EqualFold(x.Repo, c.Repo) && x.Path == c.Path && x.Line == c.Line
		}) {
			out = append(out, c)
		}
	}
	return out
}

// thisSideEvidence drops the evidence entries that quote another repository ("owner/name:path"): those are the
// counterparts in Repos, checked against that repository's checkout, not this one's.
func thisSideEvidence(ev []Evidence, repos []CrossRepo) []Evidence {
	if len(repos) == 0 {
		return ev
	}
	return slices.DeleteFunc(ev, func(e Evidence) bool {
		repo, _, ok := otherSide(e.Path)
		return ok && slices.ContainsFunc(repos, func(c CrossRepo) bool { return strings.EqualFold(c.Repo, repo) })
	})
}

// readOther reads a file of another repository's checkout for this review, or nil.
func readOther(env GateEnv, repo, p string) (dir, rel string, lines []string) {
	dir = env.Related[strings.ToLower(repo)]
	if dir == "" {
		return "", "", nil
	}
	rel = normPath(dir, p)
	if b, err := readInTree(dir, rel); err == nil {
		lines = strings.Split(string(b), "\n")
	}
	return dir, rel, lines
}

// checkCrossRepo is E1 for a finding that reaches other repositories: its own lines must be in this checkout, and
// each counterpart's code must be at its line (±5) in that repository's checkout for this review. A counterpart that
// isn't (a repository not checked out, the audience rule left it out, or code that isn't there) is dropped; with none
// left, it says why the finding is not verified.
func checkCrossRepo(f *Finding, env GateEnv) string {
	if env.Read(f.Path) == nil && env.ReadBase(f.Path) == nil {
		return "Cited file not found in this repository's checkout: not verified."
	}
	if len(f.Evidence) == 0 || !checkEvidence(f, env) {
		return "No code from this repository cited at the given lines: not verified."
	}
	var kept []CrossRepo
	var gone []string
	for _, c := range f.Repos {
		dir, rel, lines := readOther(env, c.Repo, c.Path)
		if dir == "" {
			gone = append(gone, c.Repo+" (not read by this review)")
			continue
		}
		n, ok := findLine(lines, c.Code, c.Line, 5)
		if !ok {
			gone = append(gone, fmt.Sprintf("%s:%s:%d (that code isn't there)", c.Repo, rel, c.Line))
			continue
		}
		c.Path, c.Line = rel, n
		kept = append(kept, c)
	}
	if len(kept) == 0 { // Repo stays set: still a cross-repo finding, kept off the diff
		if len(gone) == 0 {
			return "No counterpart in another repository cited: not verified."
		}
		return "Its counterpart in the other repository wasn't found: " + strings.Join(gone, "; ") + ". Not verified."
	}
	f.Repos, f.Repo = kept, kept[0].Repo
	if len(gone) > 0 { // unnamed: a repository the review didn't read stays out of everything the verifier writes
		f.gateNote = strings.TrimSpace(f.gateNote + fmt.Sprintf("\n%d other counterparts the reviewer cited were left out: no matching code in a checkout this review read.", len(gone)))
	}
	return ""
}

// citesOtherSide: one of the verifier's checks points at code in a repository the finding names (a ref
// "owner/name:path:line", which refOK has resolved in that checkout).
func citesOtherSide(f *Finding, c *Checks) bool {
	for _, x := range []Check{c.Present, c.Introduced, c.Reachable} {
		repo, _, ok := otherSide(x.Ref)
		if ok && slices.ContainsFunc(crossRepos(f), func(cr CrossRepo) bool { return strings.EqualFold(cr.Repo, repo) }) {
			return true
		}
	}
	return false
}

// checkHeadsUps keeps the heads-ups whose code is at its line (±5) in a checkout this review read, once each, with
// a note. From is kept only when it resolves in this repository.
func checkHeadsUps(hs []HeadsUp, env GateEnv) []HeadsUp {
	var out []HeadsUp
	for _, h := range hs {
		o, n, ok := parseRepoRef(strings.Trim(strings.TrimSpace(h.Repo), "`"))
		h.Note = strings.TrimSpace(h.Note)
		if !ok || h.Note == "" {
			continue
		}
		h.Repo = o + "/" + n
		if repo, p, ok := otherSide(h.Path); ok && strings.EqualFold(repo, h.Repo) {
			h.Path = p
		}
		dir, rel, lines := readOther(env, h.Repo, h.Path)
		at, found := findLine(lines, h.Code, h.Line, 5)
		if dir == "" || !found {
			continue
		}
		h.Path, h.Line = rel, at
		if h.From = strings.Trim(strings.TrimSpace(h.From), "`"); h.From != "" && !refOK(h.From, env) {
			h.From = ""
		}
		if !slices.ContainsFunc(out, func(x HeadsUp) bool { return strings.EqualFold(x.Repo, h.Repo) && x.Path == h.Path && x.Line == h.Line }) {
			out = append(out, h)
		}
	}
	return out
}

// graphOnlyRelated: the repositories the code graph names as depending on this change (dependents) that the review
// doesn't read yet, to be checked out read-only for it too. The caller applies relatedForAudience and checkoutRelated
// (its size and disk rules), as for linked ones.
func graphOnlyRelated(self string, names []string, have []Related) []Related {
	var out []Related
	for _, name := range names {
		if strings.EqualFold(name, self) || slices.ContainsFunc(have, func(r Related) bool { return strings.EqualFold(r.Repo, name) }) {
			continue
		}
		r := Related{Repo: name, Graph: true}
		if o, n, ok := strings.Cut(name, "/"); ok {
			if c, ok := repoConfig(o, n); ok {
				r.Repo, r.Role = c.Repo, c.Role
			}
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil
	}
	return withEdgeRules(self, out)
}

// readGraphRepos checks out read-only, for this review, the repositories the code graph found depending on the change
// that it doesn't read yet (graphOnlyRelated), under the same rules as linked ones: none the pull request's audience
// may not read (relatedForAudience), none too large or with the disk too full (checkoutRelated, checkoutRefusal).
func readGraphRepos(self string, selfPrivate bool, names []string, have []Related, say func(string)) []Related {
	extra := graphOnlyRelated(self, names, have)
	if len(extra) == 0 {
		return nil
	}
	if extra = relatedForAudience(selfPrivate, extra, say); len(extra) == 0 {
		return nil
	}
	say(fmt.Sprintf("Checking out %d %s the code graph found", len(extra), plural(len(extra), "repository", "repositories")))
	return checkoutRelated(extra, say)
}

// withEdgeRules adds to each related repository the cross-repo rules kept for it and self, either way (edge_rules,
// storage.go), as "from → to: rule".
func withEdgeRules(self string, rs []Related) []Related {
	if len(rs) == 0 {
		return rs
	}
	dbRows(`SELECT from_repo, to_repo, rule FROM edge_rules WHERE lower(from_repo) = $1 OR lower(to_repo) = $1 ORDER BY id`,
		[]any{strings.ToLower(self)}, func(row pgx.Rows) error {
			var from, to, rule string
			if err := row.Scan(&from, &to, &rule); err != nil {
				return err
			}
			other := to
			if strings.EqualFold(to, self) {
				other = from
			}
			rule = squash(rule)
			for i := range rs {
				if strings.EqualFold(rs[i].Repo, other) && rule != "" {
					rs[i].Rules = append(rs[i].Rules, fmt.Sprintf("%s → %s: %s", from, to, rule))
				}
			}
			return nil
		})
	return rs
}

// ----- Other repositories: the PR summary and the summary comment -----

// impactItem is one line under a repository: a finding's counterpart there, or a heads-up.
type impactItem struct {
	Kind   string // breaks | needs_change | may_affect
	Change string
	Path   string
	Line   int
	F      *Finding // nil for a heads-up
	From   string   // a heads-up's changed code here
}

type repoImpact struct {
	Repo  string
	Items []impactItem
}

var impactRank = map[string]int{"breaks": 0, "needs_change": 1, "may_affect": 2}

// otherRepos groups by repository what the findings keep says about other repositories, and the heads-ups (except
// those at a finding's counterpart): breaks first, then matching changes, then heads-ups, each by severity; the
// repository with the most serious item first. Nothing is cut: a long list is collapsed where it is shown.
func otherRepos(fs []*Finding, hs []HeadsUp, keep func(*Finding) bool) []repoImpact {
	by := map[string]*repoImpact{}
	var order []string
	add := func(repo string, it impactItem) {
		k := strings.ToLower(repo)
		if by[k] == nil {
			by[k] = &repoImpact{Repo: repo}
			order = append(order, k)
		}
		by[k].Items = append(by[k].Items, it)
	}
	for _, f := range fs {
		if !keep(f) {
			continue
		}
		for _, c := range crossRepos(f) {
			add(c.Repo, impactItem{Kind: c.Kind, Change: c.Change, Path: c.Path, Line: c.Line, F: f})
		}
	}
	for _, h := range hs {
		dup := false
		if g := by[strings.ToLower(h.Repo)]; g != nil {
			dup = slices.ContainsFunc(g.Items, func(it impactItem) bool { return it.F != nil && it.Path == h.Path && it.Line == h.Line })
		}
		if !dup {
			add(h.Repo, impactItem{Kind: "may_affect", Change: h.Note, Path: h.Path, Line: h.Line, From: h.From})
		}
	}
	sev := func(it impactItem) int {
		if it.F == nil {
			return 3
		}
		return sevRank[it.F.Severity]
	}
	out := make([]repoImpact, 0, len(order))
	for _, k := range order {
		g := *by[k]
		slices.SortStableFunc(g.Items, func(a, b impactItem) int {
			if d := impactRank[a.Kind] - impactRank[b.Kind]; d != 0 {
				return d
			}
			return sev(a) - sev(b)
		})
		out = append(out, g)
	}
	first := func(g repoImpact) int { return impactRank[g.Items[0].Kind]*10 + sev(g.Items[0]) }
	slices.SortStableFunc(out, func(a, b repoImpact) int { return first(a) - first(b) })
	return out
}

var impactLabel = map[string]string{"breaks": "Breaks", "needs_change": "Needs a matching change", "may_affect": "May affect"}

// githubLine links path:line in a repository's default branch (GitHub reads HEAD as it).
func githubLine(repo, p string, line int) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if s == "" || s == "." || s == ".." { // a model's raw path: "../.." would point the link at another repository
			return ""
		}
		segs[i] = url.PathEscape(s)
	}
	return fmt.Sprintf("https://github.com/%s/blob/HEAD/%s#L%d", repo, strings.Join(segs, "/"), line)
}

// otherReposSection is the one "Other repositories" section of the PR summary and the summary comment. First the
// impact: for each repository, what to change there and where, and the verified finding it comes from (with its
// summary marker, as the summary's other lists have), then the heads-ups, clearly marked as not checked. Then same,
// the "Same change suggested" lines (samechange.go), which are not findings of this pull request. Collapsed when long,
// never cut. The caller holds r.mu.
func otherReposSection(r *Review, same []string) []string {
	groups := otherRepos(r.Findings, r.HeadsUps, func(f *Finding) bool {
		return f.Status == "verified" && f.Advisory == nil && !setAsideOutcome(f.Outcome)
	})
	shown := sameShown(r)
	if len(same) == 0 {
		shown = nil
	}
	if len(groups) == 0 && len(shown) == 0 {
		return nil
	}
	repos := map[string]bool{}
	n := len(shown)
	for _, g := range groups {
		repos[g.Repo] = true
		n += len(g.Items)
	}
	for _, s := range shown {
		repos[s.Repo] = true
	}
	open := ""
	if n <= 6 {
		open = " open"
	}
	L := []string{"", fmt.Sprintf("<details%s>\n<summary><strong>Other repositories</strong> · %d %s</summary>", open, len(repos), plural(len(repos), "repository", "repositories"))}
	if len(groups) > 0 {
		L = append(L, "", "This change reaches code in other repositories. Links point at each one's default branch.")
	}
	marked := map[*Finding]bool{}
	for _, g := range groups {
		L = append(L, "", safeText("**`"+g.Repo+"`**"), "")
		for _, it := range g.Items {
			what := strings.TrimSpace(it.Change)
			if what == "" && it.F != nil {
				what = sentence(it.F.Title)
			}
			line := "- **" + impactLabel[it.Kind] + "**"
			if it.F != nil {
				line += " · " + sevIcon[it.F.Severity] + " " + label(sevLabel, it.F.Severity)
			} else {
				line += " (a heads-up: no break found)"
			}
			line += ": " + strings.TrimRight(what, ".") + "."
			if u := githubLine(g.Repo, it.Path, it.Line); it.Path != "" && it.Line > 0 && u != "" {
				line += fmt.Sprintf(" [`%s:%d`](%s)", it.Path, it.Line, u)
			}
			switch {
			case it.F != nil:
				line += fmt.Sprintf(" · from *%s* (`%s:%s`)", strings.TrimSpace(it.F.Title), it.F.Path, lineRange(it.F))
			case it.From != "":
				line += " · changed here: `" + it.From + "`"
			}
			line = safeText(strings.ReplaceAll(line, "\n", " "))
			if it.F != nil && !marked[it.F] {
				marked[it.F] = true
				line += fmt.Sprintf(" <!-- prism:sfp=%s:v -->", it.F.Fingerprint)
			}
			L = append(L, line)
		}
	}
	if len(shown) > 0 {
		L = append(L, "")
		L = append(L, same...)
	}
	return append(L, "", "</details>")
}
