package main

// Review rules ("learnings"): where they come from (local rules in the database, the committed shared file, the
// team files built into the binary), how they are capped for each prompt, and how a rule is added with its
// provenance. This file also holds the embedded prompts/ and learnings/ assets and the prompt() loader.

import (
	"cmp"
	"embed"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

//go:embed prompts/*.md learnings/*.md
var assets embed.FS

func prompt(name string) string {
	b, err := assets.ReadFile("prompts/" + name)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Learnings are per repository, from three places, all injected into every review and verifier:
//   - shared: .github/prism/learnings.md committed on the repo's base branch (the whole team gets it via PRs)
//   - local:  the repository's "rules" document in the database (grows from the learnings chat, dismiss-and-teach…)
//   - team:   learnings/global.md (+ learnings/<repo>.md) shipped inside the binary, and the team learnings an admin
//     kept from nightly dreaming (repo_docs "*" kind "team_rules", dream_share.go)
const sharedPath = ".github/prism/learnings.md"

var safeName = regexp.MustCompile(`[^\w.-]+`)

// rulesOf is the repository's local rules: markdown, one rule per "- " line, each with its provenance comment.
func rulesOf(owner, repo string) string { s, _ := repoDoc(repoKey(owner, repo), "rules"); return s }

// putRules replaces the repository's rules as a hand edit, through the versioned write path (learnversions.go).
func putRules(owner, repo, text string) error {
	_, err := changeRules(repoKey(owner, repo), ruleMeta{Source: srcManual, Note: "Edited by hand"}, func(string) (string, error) { return text, nil })
	return err
}

// safeSeg makes a name one safe storage segment ("." and ".." included).
func safeSeg(s string) string {
	s = safeName.ReplaceAllString(s, "_")
	if strings.Trim(s, ".") == "" {
		return strings.Repeat("_", max(1, len(s)))
	}
	return s
}

func readFile(p string) string { b, _ := os.ReadFile(p); return string(b) }

func teamLearnings(repo string) string { return teamLearningsAs(repo, true) }

// teamLearningsAs is teamLearnings as a review of the repository reads them: a public repository's leaves out the
// team rules moved there from a private repository (teamRulesForAudience).
func teamLearningsAs(repo string, selfPrivate bool) string {
	g, _ := assets.ReadFile("learnings/global.md")
	r, _ := assets.ReadFile("learnings/" + repo + ".md")
	return strings.TrimSpace(string(g) + "\n\n" + string(r) + "\n\n" + teamRulesForAudience(teamRules(), selfPrivate)) // + what admins kept from dreaming (dream_share.go)
}

// teamRulesForAudience: cross-repo text reaches a public repository's review only from public repositories, as
// relatedForAudience has it. A team rule "Share learnings across repos" moved (provenance "from dreaming-share:<repos>",
// addTeamRule) carries the wording of those repositories' rules, so a public repository's review leaves it out when
// any of them is private, or GitHub won't say (fail closed). Rules an admin wrote there are read by every review.
func teamRulesForAudience(rules string, selfPrivate bool) string {
	if selfPrivate || !strings.Contains(rules, "dreaming-share:") {
		return rules
	}
	lines := strings.Split(rules, "\n")
	out := lines[:0]
	for _, l := range lines {
		if m := shareFromRe.FindStringSubmatch(l); m != nil && slices.ContainsFunc(strings.Split(m[1], ","), func(repo string) bool {
			o, n, ok := strings.Cut(repo, "/")
			if !ok {
				return true
			}
			meta, err := repoMetaOf(o, n)
			return err != nil || meta.Private
		}) {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

var shareFromRe = regexp.MustCompile(`<!--.*\bfrom dreaming-share:([^\s>]+)`)

// sharedLearnings reads the committed file from a ref ("origin/main") in the cached clone.
func sharedLearnings(owner, repo, ref string) string {
	dir := clonePath(owner, repo)
	if ref == "" {
		ref = "origin/HEAD"
	}
	s, _ := git(dir, "show", ref+":"+sharedPath)
	return s
}

// learningsFor puts local first, then shared, then team, and caps the block: it goes to every verifier too.
func learningsFor(owner, repo, shared string, selfPrivate bool) string {
	return capLearnings(rulesOf(owner, repo), shared, teamLearningsAs(repo, selfPrivate), reviewRulesCap)
}

func capLearnings(local, shared, team string, maxChars int) string {
	// The local file is appended over time (newest last) and may be hand-edited (headings, multi-line bullets), so its
	// order is kept; when it alone is over the cap, the oldest lines are the ones cut.
	local = strings.TrimSpace(local)
	if len(local) > maxChars {
		local = local[len(local)-maxChars:]
		if i := strings.IndexByte(local, '\n'); i >= 0 {
			local = local[i+1:]
		}
		local = strings.ToValidUTF8(local, "")
	}
	var b strings.Builder
	for _, p := range []string{local, shared, team} {
		if p = strings.TrimSpace(p); p != "" && b.Len() < maxChars {
			b.WriteString(clipLines(p, maxChars-b.Len()) + "\n\n")
		}
	}
	return strings.TrimSpace(b.String())
}

// learningsMu serialises every write of a learnings document: teaching, editing, accepting a proposal, dreaming.
var learningsMu sync.Mutex

// safeRule is a rule's text as it is stored: one line, with HTML comments and prism's markers defused, so no text a
// person (or a model) wrote can pose as the rule's provenance (origin, cat, helpful counts: dream.go provRe) or as
// one of prism's comments. Every rule writer goes through it: addLearning, the learnings chat's edit, and Item.render
// (dreaming's tidy and retire).
func safeRule(text string) string {
	s := strings.Join(strings.Fields(text), " ")
	return defuseMarkers(strings.NewReplacer("<!--", "&lt;!--", "-->", "--&gt;").Replace(s))
}

// addLearning appends one line with its provenance: the PR, and for dismiss-and-teach the finding's
// fingerprint and category, so a learning can be traced back to the decision that made it. The version it makes
// says where it came from, read from source (a thread's lesson, a merged PR's reading, a person's reply…);
// addLearningAs says it outright.
func addLearning(owner, repo, text, source string, from *Finding) error {
	return addLearningAs(owner, repo, text, source, from, metaOf(source))
}

// addLearningAs is addLearning with what the version records. The line is appended in one statement, never read and
// written back (appendRule): a read that failed would otherwise look like no rules, and the write would replace them
// all with this one line. Applied automatically (m.Auto): it is also posted in the learnings chat, with Undo.
func addLearningAs(owner, repo, text, source string, from *Finding, m ruleMeta) error {
	line := ruleLine(text, source, from)
	learningsMu.Lock()
	if m.Auto && m.Batch == "" {
		m.Batch = newBatch()
	}
	_, err := appendRule(repoKey(owner, repo), line, m)
	learningsMu.Unlock()
	if err == nil && m.Auto {
		c := RuleChange{Op: "add", Text: safeRule(text), Why: m.Note}
		if from != nil {
			c.Category, c.Fingerprint = from.Category, from.Fingerprint
		}
		noteAutoApplied(owner, repo, m, []RuleChange{c}, source)
	}
	return err
}

// ruleLine is one rule as it is stored: "- text <!-- from source fp=… cat=… at=… -->".
func ruleLine(text, source string, from *Finding) string {
	prov := "from " + source
	if from != nil {
		prov += fmt.Sprintf(" fp=%s cat=%s", from.Fingerprint, from.Category)
	}
	prov += " at=" + time.Now().Format(time.RFC3339)
	return fmt.Sprintf("- %s <!-- %s -->\n", safeRule(text), prov)
}

var decidedByRe = regexp.MustCompile(`(?:decided|reply|confirmed on GitHub) by ([\w.\[\]-]+)`)

// metaOf is what a provenance says about a lesson's change: its pull requests, who decided it, and its kind.
func metaOf(source string) ruleMeta {
	m := ruleMeta{Source: srcLesson, PRs: prsIn(source), Note: "Learned from a review thread"}
	switch {
	case strings.Contains(source, "learnings chat"):
		m.Source, m.Note = srcChat, "From the learnings chat"
	case strings.Contains(source, "(merged, resolved review threads)"):
		m.Source, m.Note = srcMerge, "From a merged pull request"
	case strings.Contains(source, "(reply by "):
		m.Source, m.Note = srcReply, "From a person's reply"
	case strings.Contains(source, "on GitHub"):
		m.Source, m.Note = srcAsk, "A lesson asked about on GitHub"
	}
	if g := decidedByRe.FindStringSubmatch(source); g != nil {
		m.By = g[1]
	}
	return m
}

type repoLearnings struct {
	Repo    string `json:"repo"`
	Count   int    `json:"count"`
	Updated string `json:"updated,omitempty"`
}

// learningRepos lists repositories that have rules or a review, by the name their newest review spelled.
func learningRepos() []repoLearnings {
	seen := map[string]*repoLearnings{}
	display := map[string]string{}
	for _, r := range getSettings().Repos {
		display[strings.ToLower(r.Repo)] = r.Repo
	}
	// each repository's newest review: one step down the (repo, created_at) index per repository, rather than sorting
	// every review (a DISTINCT ON reads them all)
	dbRows(`WITH RECURSIVE r AS (
		  (SELECT repo, card->'pr'->>'owner' AS o, card->'pr'->>'repo' AS n FROM reviews ORDER BY repo, created_at DESC, id DESC LIMIT 1)
		  UNION ALL
		  SELECT x.* FROM r, LATERAL (SELECT repo, card->'pr'->>'owner', card->'pr'->>'repo' FROM reviews
		    WHERE repo > r.repo ORDER BY repo, created_at DESC, id DESC LIMIT 1) x
		) SELECT repo, o, n FROM r`, nil, func(r pgx.Rows) error {
		var key, o, n string
		if err := r.Scan(&key, &o, &n); err != nil {
			return err
		}
		if display[key] == "" {
			display[key] = o + "/" + n
		}
		seen[key] = &repoLearnings{}
		return nil
	})
	dbRows(`SELECT repo, body, updated_at FROM repo_docs WHERE kind = 'rules'`, nil, func(r pgx.Rows) error {
		var key, text string
		var at time.Time
		if err := r.Scan(&key, &text, &at); err != nil {
			return err
		}
		seen[key] = &repoLearnings{Count: len(rulesList(text)), Updated: at.Format(time.RFC3339)}
		return nil
	})
	out := []repoLearnings{}
	for key, v := range seen {
		v.Repo = cmp.Or(display[key], key)
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out
}
