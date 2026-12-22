package main

// The context pack: everything the reviewer reads besides the code itself. The diff annotated with line numbers,
// changed files in risk order, the callers of changed functions, the repository's own instructions (CLAUDE.md,
// AGENTS.md, CONTRIBUTING), earlier comments on the PR and earlier prism runs of it. All of it is clipped to budgets:
// it goes into every prompt.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// The context pack is computed once per review, deterministically, and written to <review>/ctx/. Every agent gets
// that directory and the worktree, never the review directory (verifiers must not read raw-review.json).

type prevFinding struct {
	Review, Status, Title string
	Head                  string `json:",omitempty"` // the head SHA that run reviewed
	Path                  string `json:",omitempty"`
	Line, StartLine       int    `json:",omitempty"`
	// Checks: the verifier's answers, whose refs a refutation rests on (touched): a change there makes it stale
	Checks *Checks `json:",omitempty"`
	// Bypassed: who set it aside (Status dismissed or accepted) and why: a later review's copy carries it
	Bypassed *FindingNote `json:",omitempty"`
	// Removed: a person deleted prism's comment for it on the pull request (Status removed): never posted there again
	Removed *PrismNote `json:",omitempty"`
	// Engine: the engine fingerprint of the review it comes from: a refutation by another engine is stale
	Engine string `json:",omitempty"`
	// Category and Codes (the lines it cited in its own file, trimmed): with Line, where it was, so the history gate
	// takes a new finding for it only at the same spot (sameSpot), not anywhere a title repeats
	Category string   `json:",omitempty"`
	Codes    []string `json:",omitempty"`
}

// citedCodes is the code f cited in its own file at its head (evidence on the head side), trimmed (sameSpot).
func citedCodes(f *Finding) []string {
	var out []string
	for _, e := range f.Evidence {
		if c := strings.TrimSpace(e.Code); c != "" && e.Side != "base" && e.Path == f.Path && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// ---- annotated diff ----

// annotateDiff renders files in pr-agent's numbered style: "L12+ code" for added lines, "L12  code" for context and
// "O12- code" for removed lines (12 = the base-file line), so the model cites real line numbers on both sides.
// A hunk with no new-side line at all (in practice a whole deleted file, since -U3 hunks carry context) is collapsed
// when it is long. Files that don't fit in maxChars, or that alone would take more than half of it (a generated
// file the ignore globs missed), are returned in rest: their diff stays in ctx/pr.diff.
func annotateDiff(files []*DiffFile, maxChars int) (inline string, rest []string) {
	var b strings.Builder
	for _, f := range files {
		var fb strings.Builder
		fmt.Fprintf(&fb, "## %s (%s, +%d -%d)\n", f.Path, f.Status, f.Additions, f.Deletions)
		if f.OldPath != "" {
			fmt.Fprintf(&fb, "renamed from %s\n", f.OldPath)
		}
		for _, h := range f.Hunks {
			newSide := 0 // added or context lines
			for _, l := range h.Lines {
				if l.T != "-" {
					newSide++
				}
			}
			if newSide == 0 && len(h.Lines) > 12 {
				o := 0
				if len(h.Lines) > 0 {
					o = h.Lines[0].O
				}
				fmt.Fprintf(&fb, "@@ %d lines removed at old line %d (full text in pr.diff)\n", len(h.Lines), o)
				continue
			}
			fmt.Fprintln(&fb, h.Header)
			for _, l := range h.Lines {
				switch l.T {
				case "+":
					fmt.Fprintf(&fb, "L%d+ %s\n", l.N, l.S)
				case " ":
					fmt.Fprintf(&fb, "L%d  %s\n", l.N, l.S)
				default:
					fmt.Fprintf(&fb, "O%d- %s\n", l.O, l.S)
				}
			}
		}
		if fb.Len() > maxChars/2 || (b.Len()+fb.Len() > maxChars && b.Len() > 0) {
			rest = append(rest, f.Path)
			continue
		}
		b.WriteString(fb.String())
		b.WriteString("\n")
	}
	return b.String(), rest
}

// riskOrder puts the files a reviewer must not skip first: sensitive paths, files with taint leads, sensitive models,
// then by how many callers their changed symbols have, then the smaller change first.
func riskOrder(files []*DiffFile, leads []Lead, callers map[string]int, sensitiveModels map[string]bool) []*DiffFile {
	score := map[string]int{}
	for _, f := range files {
		if sensitivePath.MatchString(f.Path) || sensitiveModels[f.Path] {
			score[f.Path] += 100
		}
		score[f.Path] += min(callers[f.Path], 20)
	}
	for _, l := range leads {
		score[l.Source.Path] += 50
		score[l.Sink.Path] += 50
	}
	out := append([]*DiffFile(nil), files...)
	sort.SliceStable(out, func(i, j int) bool {
		if score[out[i].Path] != score[out[j].Path] {
			return score[out[i].Path] > score[out[j].Path]
		}
		return out[i].Additions+out[i].Deletions < out[j].Additions+out[j].Deletions // smaller first: more files fit inline
	})
	return out
}

// functionsDiff is the diff with whole enclosing functions (git diff -W), falling back to -U10 when -W balloons. Both
// are read capped (gitCapped): -W of a PR's huge functions is never read whole into memory to be thrown away.
func functionsDiff(tree string, args []string, plain string) string {
	w, err := gitCapped(tree, int64(3*len(plain)), append([]string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "-M", "-W"}, args...)...)
	if err != nil {
		w, _ = gitCapped(tree, max(int64(3*len(plain)), maxDiffBytes()), append([]string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "-M", "-U10"}, args...)...)
	}
	return w
}

// ---- callers ----

var defRes = []*regexp.Regexp{
	regexp.MustCompile(`\bfunction\s+([A-Za-z_$][\w$]*)\s*\(`),
	regexp.MustCompile(`^\s*(?:(?:const|let|var)\s+)?([A-Za-z_$][\w$]*)\s*[:=]\s*(?:async\s*)?(?:function\b|\([^)]*\)\s*=>|[A-Za-z_$][\w$]*\s*=>)`),
	regexp.MustCompile(`\bexports\.([A-Za-z_$][\w$]*)\s*=`),
	regexp.MustCompile(`^\s*(?:async\s+)?([A-Za-z_$][\w$]*)\s*\([^)]*\)\s*\{`),
	regexp.MustCompile(`^\s*(?:async\s+)?def\s+([A-Za-z_]\w*)\s*\(`),
}

var notSymbol = set("if", "for", "while", "switch", "catch", "function", "return", "constructor", "else", "then", "exports", "module")

// changedSymbols lists functions and exports defined or changed on added lines, with their defining file.
func changedSymbols(files []*DiffFile) [][2]string {
	var out [][2]string
	seen := map[string]bool{}
	for _, f := range files {
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				if l.T != "+" {
					continue
				}
				for _, re := range defRes {
					if m := re.FindStringSubmatch(l.S); m != nil && len(m[1]) >= 4 && !notSymbol[m[1]] && !seen[m[1]] {
						seen[m[1]] = true
						out = append(out, [2]string{m[1], f.Path})
						break
					}
				}
			}
		}
	}
	return out
}

// maxCallerSymbols caps the symbols callerHits greps for: each is a grep over the whole tree, run while the review
// holds the one review slot, and a symbol nobody else calls costs as much as one that is.
const maxCallerSymbols = 60

// callerSymbols is the changed symbols callerHits looks up: those of the files with the most added lines first, at
// most maxCallerSymbols.
func callerSymbols(files []*DiffFile) [][2]string {
	files = slices.Clone(files)
	sort.SliceStable(files, func(i, j int) bool { return files[i].Additions > files[j].Additions })
	syms := changedSymbols(files)
	return syms[:min(len(syms), maxCallerSymbols)]
}

// callerHits greps call sites of changed symbols outside their defining file: at most perSym each, total overall.
func callerHits(tree string, files []*DiffFile, perSym, total int) (md string, inline string, count map[string]int) {
	var b, top strings.Builder
	count = map[string]int{}
	n, shown := 0, 0
	for _, s := range callerSymbols(files) {
		if n >= total {
			break
		}
		out, _ := git(tree, "grep", "-n", "-z", "-I", "-w", "-F", s[0], "--", "*.js", "*.ts", "*.mjs", "*.cjs", "*.py", "*.go",
			":(exclude)**/node_modules/**", ":(exclude)**/*.min.js", ":(exclude)"+s[1])
		var hits []string
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			if l == "" || len(hits) >= perSym || n >= total {
				continue
			}
			p, ln, code, ok := splitGrepPlain(l)
			if !ok {
				continue
			}
			hits = append(hits, fmt.Sprintf("- %s:%d `%s`", p, ln, clipLine(code)))
			n++
		}
		if len(hits) == 0 {
			continue
		}
		count[s[1]] += len(hits)
		block := fmt.Sprintf("### %s (changed in %s)\n%s\n", s[0], s[1], strings.Join(hits, "\n"))
		b.WriteString(block)
		for _, h := range hits {
			if shown < 10 {
				if shown == 0 || !strings.Contains(top.String(), "### "+s[0]+" ") {
					fmt.Fprintf(&top, "### %s (changed in %s)\n", s[0], s[1])
				}
				top.WriteString(h + "\n")
				shown++
			}
		}
	}
	return b.String(), top.String(), count
}

// splitGrepPlain parses one line of `git grep -n -z`: path, line number and text separated by NUL, so a ":" in a
// file name (legal in git, and a PR's author picks the names) can't shift the fields.
func splitGrepPlain(l string) (path string, line int, text string, ok bool) {
	parts := strings.SplitN(l, "\x00", 3)
	if len(parts) < 3 {
		return "", 0, "", false
	}
	if _, err := fmt.Sscan(parts[1], &line); err != nil || line < 1 {
		return "", 0, "", false
	}
	return parts[0], line, parts[2], true
}

// ---- repo instructions (from the base branch) ----

type instrPart struct{ Name, Text string }

// repoInstructions collects instruction files from the base branch in priority order. A PR can't rewrite the rules it
// is reviewed against, and `git show` prints a symlink's target path instead of following it.
func repoInstructions(tree, baseRef string, changed []string, maxChars int) (string, []string) {
	show := func(p string) string { s, _ := git(tree, "show", baseRef+":"+p); return s }
	var parts []instrPart
	addIf := func(name, text string) {
		if strings.TrimSpace(text) != "" {
			parts = append(parts, instrPart{name, text})
		}
	}
	addIf(".github/instructions/claude-review.md", show(".github/instructions/claude-review.md"))
	addIf("REVIEW.md", show("REVIEW.md"))
	ls, _ := git(tree, "ls-tree", "--name-only", baseRef+":.github/instructions/")
	for _, name := range strings.Fields(ls) {
		if !strings.HasSuffix(name, ".instructions.md") {
			continue
		}
		text := show(".github/instructions/" + name)
		if ex := frontmatter(text, "excludeAgent"); strings.Contains(ex, "code-review") {
			continue // the team keeps this file away from review agents (GitHub's excludeAgent front matter)
		}
		if glob := frontmatter(text, "applyTo"); glob != "" && applyToMatch(glob, changed) {
			addIf(".github/instructions/"+name, text)
		}
	}
	addIf(".github/copilot-instructions.md", show(".github/copilot-instructions.md"))
	addIf("AGENTS.md", show("AGENTS.md"))
	addIf("CLAUDE.md", show("CLAUDE.md"))
	dirs := []string{}
	seen := map[string]bool{".": true}
	for _, c := range changed {
		for d := path.Dir(c); !seen[d] && len(dirs) < 5; d = path.Dir(d) {
			seen[d] = true
			if s := show(d + "/CLAUDE.md"); strings.TrimSpace(s) != "" {
				dirs = append(dirs, d)
				addIf(d+"/CLAUDE.md", s)
			}
		}
	}
	addIf(".cursor/BUGBOT.md", show(".cursor/BUGBOT.md"))
	addIf("CONTRIBUTING.md", clipLines(show("CONTRIBUTING.md"), 2000))
	return assembleInstructions(parts, maxChars)
}

// assembleInstructions concatenates parts in priority order and cuts from the lowest priority, on line boundaries.
func assembleInstructions(parts []instrPart, maxChars int) (string, []string) {
	var b strings.Builder
	var truncated []string
	for _, p := range parts {
		block := fmt.Sprintf("<file path=%q>\n%s\n</file>\n", p.Name, strings.TrimSpace(p.Text))
		room := maxChars - b.Len()
		if len(block) <= room {
			b.WriteString(block)
			continue
		}
		truncated = append(truncated, p.Name)
		if room > 200 {
			b.WriteString(clipLines(block, room-40) + "\n…[truncated]\n</file>\n")
		}
	}
	return b.String(), truncated
}

// clipLines cuts s to at most n bytes at the last full line, never mid-rune.
func clipLines(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	if i := strings.LastIndexByte(s, '\n'); i > 0 {
		return s[:i]
	}
	return strings.ToValidUTF8(s, "")
}

func frontmatter(text, key string) string {
	if !strings.HasPrefix(text, "---") {
		return ""
	}
	end := strings.Index(text[3:], "\n---")
	if end < 0 {
		return ""
	}
	for _, l := range strings.Split(text[3:3+end], "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == key {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

// applyToMatch reports whether any path matches any of the comma-separated globs (`**` crosses directories).
func applyToMatch(globs string, paths []string) bool {
	for _, g := range strings.Split(globs, ",") {
		if g = strings.TrimSpace(g); g == "" {
			continue
		}
		re := globRe(g)
		for _, p := range paths {
			if re.MatchString(p) {
				return true
			}
		}
	}
	return false
}

func globRe(g string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch c := g[i]; {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// ---- linked issues, prior comments, previous runs ----

var (
	issueHash = regexp.MustCompile(`(?:^|[\s(])#(\d+)\b`)
	issueURL  = regexp.MustCompile(`github\.com/([\w.-]+)/([\w.-]+)/issues/(\d+)`)
)

// issueRefs finds "#N" and full issue URLs in a PR body, in order, at most two. A URL is kept only when it names the
// reviewed repository: the body is the PR author's, and an issue from another repository (fetched with prism's own
// token, which may read private repositories the author can't) could be quoted in the review posted on their PR.
func issueRefs(body, owner, repo string) []string {
	type hit struct {
		at  int
		ref string
	}
	var hits []hit
	for _, m := range issueHash.FindAllStringSubmatchIndex(body, -1) {
		hits = append(hits, hit{m[2], fmt.Sprintf("%s/%s#%s", owner, repo, body[m[2]:m[3]])})
	}
	for _, m := range issueURL.FindAllStringSubmatchIndex(body, -1) {
		if !strings.EqualFold(body[m[2]:m[3]], owner) || !strings.EqualFold(body[m[4]:m[5]], repo) {
			continue
		}
		hits = append(hits, hit{m[0], fmt.Sprintf("%s/%s#%s", owner, repo, body[m[6]:m[7]])})
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].at < hits[j].at })
	var out []string
	seen := map[string]bool{}
	for _, h := range hits {
		if !seen[h.ref] && len(out) < 2 {
			seen[h.ref] = true
			out = append(out, h.ref)
		}
	}
	return out
}

// linkedIssues is the issues a PR body links, for the review prompt, and who wrote them.
func linkedIssues(gh *GH, body, owner, repo string) (string, []string) {
	var b strings.Builder
	var authors []string
	for _, ref := range issueRefs(body, owner, repo) {
		o, rest, _ := strings.Cut(ref, "/")
		rp, num, _ := strings.Cut(rest, "#")
		var is struct {
			Title string `json:"title"`
			Body  string `json:"body"`
			User  struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		if gh.do("GET", fmt.Sprintf("repos/%s/%s/issues/%s", o, rp, num), nil, &is) != nil {
			continue
		}
		authors = append(authors, is.User.Login)
		fmt.Fprintf(&b, "<issue ref=%q>\n%s\n\n%s\n</issue>\n", ref, untrustedText(clip(is.Title, 300)), untrustedText(clip(is.Body, 2000)))
	}
	return b.String(), authors
}

// untrustedText keeps author-written text from closing the tags it is wrapped in.
func untrustedText(s string) string { return strings.ReplaceAll(s, "</", "< /") }

// fpMarker finds a finding's fingerprint anywhere in a body. Never use it to bind a thread to a finding (prismThreads
// does that with fpMarkerLine, from prism's own comments only); merged.go uses it to leave out threads that look like prism's.
var fpMarker = regexp.MustCompile(`prism:fp=([0-9a-f]{12})`)

// sfpMarker marks a finding listed only in a summary (outside the diff, or unconfirmed). It tells a later review
// the summary already said it; unlike fpMarker it doesn't mean a comment is on the line.
var sfpMarker = regexp.MustCompile(`prism:sfp=([0-9a-f]{12})(?::([vu]))?`)

// reviewIDMarker finds the review a posted summary came from (reviewMarker, recovery.go): only on its own line at the
// end of the body (before the summary marker postReview adds), where prism puts it, so text quoted above it never counts.
var reviewIDMarker = regexp.MustCompile(`(?:^|\n)` + regexp.QuoteMeta(reviewMarkerPrefix) + `([A-Za-z0-9._-]+) -->\s*(?:` +
	regexp.QuoteMeta(summaryMarker) + `\s*)?$`)

// formatExisting lists earlier comments for the prompt and collects prism's own fingerprints. The fp markers are read
// before HTML comments are stripped, or prism could never recognise its own earlier posts, and only from prism's own
// comments (isPrismComment: by prism's account, with its marker): a marker typed by anyone else must not hide a
// finding. With me unknown (GitHub didn't say who prism is) every marker counts, so an outage can't make prism post
// twice. The listing is newest first, skips bots (CI, coverage) and stops at maxExisting chars: it goes into every
// review prompt.
const maxExisting = 8000

func formatExisting(cs []ghComment, me string) (string, map[string]bool) {
	var b strings.Builder
	fps := map[string]bool{}
	for _, c := range cs {
		if me != "" && !isPrismComment(c.kind(), c.ID, c.User.Login, c.Body, me) {
			continue
		}
		for _, m := range fpMarker.FindAllStringSubmatch(c.Body, -1) {
			fps[m[1]] = true
		}
	}
	for i := len(cs) - 1; i >= 0 && b.Len() < maxExisting; i-- { // the API returns oldest first
		c := cs[i]
		body := strings.TrimSpace(stripComments(c.Body))
		if body == "" || c.User.Type == "Bot" {
			continue
		}
		where := "PR conversation"
		if c.Path != "" {
			where = fmt.Sprintf("%s:%d", c.Path, c.Line)
		}
		fmt.Fprintf(&b, "- %s (%s): %s\n", where, c.User.Login, untrustedText(clip(body, 400)))
	}
	return b.String(), fps
}

// prismMarkers: the fingerprints prism's own comments on the PR carry, on lines (fp) and in summaries (sfp, with
// the heading they were listed under: "v" or "u", see summaryEntry), and under "review:<id>" the address of a whole
// review prism posted (its marker: the outbox, recovery.go), also under "none:<id>" when that was its "nothing new" note,
// under "same:<fp>" a same-change suggestion prism posted, and under "mention:<kind>:<id>" its
// answer to that question. It fails rather than return a partial picture.
func prismMarkers(gh *GH, owner, repo string, num int) (lines map[string]bool, summaries map[string]string, err error) {
	me := prismLogin()
	lines, summaries = map[string]bool{}, map[string]string{}
	cs, err := prCommentsErr(gh, owner, repo, num)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range cs {
		if me != "" && !isPrismComment(c.kind(), c.ID, c.User.Login, c.Body, me) {
			continue
		}
		for _, m := range fpMarker.FindAllStringSubmatch(c.Body, -1) {
			lines[m[1]] = true
		}
		for _, m := range sfpMarker.FindAllStringSubmatch(c.Body, -1) {
			h := m[2]
			if h == "" {
				h = "v" // no heading recorded: it was said; don't post it again
			}
			if summaries[m[1]] != "v" { // verified wins over an earlier "needs confirmation"
				summaries[m[1]] = h
			}
		}
		if m := sameIDMarker.FindStringSubmatch(c.Body); m != nil { // a same-change suggestion prism posted (commentLanded)
			summaries["same:"+m[1]] = c.HTMLURL
		}
		for _, m := range answerMarker.FindAllStringSubmatch(c.Body, -1) { // prism's answer to a question (retryMention)
			summaries["mention:"+c.kind()+":"+m[1]] = c.HTMLURL
		}
		if m := reviewIDMarker.FindStringSubmatch(c.Body); m != nil && !strings.Contains(c.Body, diagramsMarker) { // a whole review prism posted (not its diagrams): the outbox reads it
			summaries["review:"+m[1]] = c.HTMLURL
			if strings.Contains(c.Body, nothingNewTag) { // its "nothing new" note (postNothingNew)
				summaries["none:"+m[1]] = c.HTMLURL
			}
		}
	}
	return lines, summaries, nil
}

// prComments reads what it can; a page that fails ends that list (the review's context is best effort).
func prComments(gh *GH, owner, repo string, num int) []ghComment {
	cs, _ := prCommentsErr(gh, owner, repo, num)
	return cs
}

const maxCommentPages = 30

var errTooManyComments = errors.New("too many comments to read")

// prCommentsErr reads inline comments, conversation comments and review bodies, up to 3000 each, and says
// when one couldn't be read.
func prCommentsErr(gh *GH, owner, repo string, num int) ([]ghComment, error) {
	var all []ghComment
	var firstErr error
	lists := map[string]string{"pulls/%d/comments": "inline comments", "issues/%d/comments": "conversation comments", "pulls/%d/reviews": "reviews"}
	for _, ep := range []string{"pulls/%d/comments", "issues/%d/comments", "pulls/%d/reviews"} {
		for page := 1; page <= maxCommentPages+1; page++ {
			var cs []ghComment
			if err := gh.do("GET", fmt.Sprintf("repos/%s/%s/"+ep+"?per_page=100&page=%d", owner, repo, num, page), nil, &cs); err != nil {
				if firstErr == nil { // the probe past the limit too: more entries may be there, unread
					firstErr = err
				}
				break
			}
			if page > maxCommentPages { // a page past the limit that has entries: too many to read
				if len(cs) > 0 && firstErr == nil {
					firstErr = fmt.Errorf("%w: more than %d %s", errTooManyComments, maxCommentPages*100, lists[ep])
				}
				break
			}
			all = append(all, cs...)
			if len(cs) < 100 {
				break
			}
		}
	}
	// oldest first, across the three lists (formatExisting lists the newest first)
	sort.SliceStable(all, func(i, j int) bool { return all[i].when() < all[j].when() })
	return all, firstErr
}

// previousRuns lists earlier prism runs of the same PR: what was raised, how it was judged, and whether it was posted.
func previousRuns(owner, repo string, num int, self string, posted map[string]bool) (string, map[string]prevFinding) {
	runs := doneRunsOf(owner, repo, num, self)
	prev := map[string]prevFinding{}
	var b strings.Builder
	for _, rv := range runs {
		rv.mu.Lock()
		for _, f := range rv.Findings {
			if _, ok := prev[f.Fingerprint]; ok {
				continue
			}
			st, by, rm := f.Status, (*FindingNote)(nil), (*PrismNote)(nil)
			switch {
			case f.Removed != nil && (f.Removed.Team || f.Status != "refuted"): // deleted on the pull request: a later review skips it (gate); one refuted since stays refuted unless the team deleted it
				st, rm = "removed", f.Removed
			case posted[f.Fingerprint] || f.Outcome == "posted" || f.Outcome == "posted_edited" || f.Outcome == "addressed":
				st = "posted"
			case setAsideOutcome(f.Outcome): // dismissed or accepted: a later review skips it (gate)
				st, by = f.Outcome, f.Bypassed
			}
			prev[f.Fingerprint] = prevFinding{Review: rv.ID, Status: st, Title: f.Title, Head: rv.PR.HeadSHA, Path: f.Path, Line: f.Line, StartLine: f.StartLine, Checks: f.Checks, Bypassed: by, Removed: rm, Engine: rv.Engine,
				Category: f.Category, Codes: citedCodes(f)}
			fmt.Fprintf(&b, "- [%s] %s:%d %s (fp %s, review %s)\n", st, f.Path, f.Line, f.Title, f.Fingerprint, rv.ID)
		}
		rv.mu.Unlock()
	}
	return b.String(), prev
}

// doneRunsOf lists the finished reviews of a PR other than self, newest first. Status and PR are read under each
// review's own lock: the pipeline and the submit handler write them while store scans run.
func doneRunsOf(owner, repo string, num int, self string) []*Review {
	var runs []*Review
	for _, rv := range reviewsOfPR(owner, repo, num) {
		rv.mu.Lock()
		ok := rv.ID != self && strings.EqualFold(rv.PR.Owner, owner) && strings.EqualFold(rv.PR.Repo, repo) && rv.PR.Number == num && rv.Status == "done" && !rv.Replay
		rv.mu.Unlock()
		if ok {
			runs = append(runs, rv)
		}
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt > runs[j].CreatedAt })
	return runs
}

// ---- coverage ledger ----

// unreadFiles parses Read calls from stream-json transcripts and returns changed files whose changed lines the
// reviewer never read beyond the inline diff. Zero tokens: it is the honest "not inspected" list for a budgeted pass.
func unreadFiles(transcripts []string, tree string, files []*DiffFile) []string {
	type span struct{ from, to int }
	reads := map[string][]span{}
	for _, t := range transcripts {
		fh, err := os.Open(t)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			var ev struct {
				Type    string `json:"type"`
				Message struct {
					Content []struct {
						Type  string `json:"type"`
						Name  string `json:"name"`
						Input struct {
							FilePath string `json:"file_path"`
							Offset   int    `json:"offset"`
							Limit    int    `json:"limit"`
						} `json:"input"`
					} `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "assistant" {
				continue
			}
			for _, c := range ev.Message.Content {
				if c.Type != "tool_use" || c.Name != "Read" {
					continue
				}
				p := c.Input.FilePath
				if rel, err := filepath.Rel(tree, p); err == nil && !strings.HasPrefix(rel, "..") {
					p = filepath.ToSlash(rel)
				}
				s := span{1, 1 << 30}
				if c.Input.Offset > 0 {
					s.from = c.Input.Offset
				}
				if c.Input.Limit > 0 {
					s.to = s.from + c.Input.Limit - 1
				} else {
					s.to = s.from + 1999 // Claude Code's Read returns about 2000 lines without a limit
				}
				reads[p] = append(reads[p], s)
			}
		}
		fh.Close()
	}
	var out []string
	for _, f := range files {
		if f.Status == "deleted" || f.Status == "binary" {
			continue
		}
		read := false
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				if l.T != "+" {
					continue
				}
				for _, s := range reads[f.Path] {
					if l.N >= s.from && l.N <= s.to {
						read = true
					}
				}
			}
		}
		if !read {
			out = append(out, f.Path)
		}
	}
	return out
}
