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
//   - team:   learnings/global.md (+ learnings/<repo>.md) shipped inside the binary
const sharedPath = ".github/prism/learnings.md"

var safeName = regexp.MustCompile(`[^\w.-]+`)

// rulesOf is the repository's local rules: markdown, one rule per "- " line, each with its provenance comment.
func rulesOf(owner, repo string) string { s, _ := repoDoc(repoKey(owner, repo), "rules"); return s }

func putRules(owner, repo, text string) error { return putRepoDoc(repoKey(owner, repo), "rules", text) }

// safeSeg makes a name one safe storage segment ("." and ".." included).
func safeSeg(s string) string {
	s = safeName.ReplaceAllString(s, "_")
	if strings.Trim(s, ".") == "" {
		return strings.Repeat("_", max(1, len(s)))
	}
	return s
}

func readFile(p string) string { b, _ := os.ReadFile(p); return string(b) }

func teamLearnings(repo string) string {
	g, _ := assets.ReadFile("learnings/global.md")
	r, _ := assets.ReadFile("learnings/" + repo + ".md")
	return strings.TrimSpace(string(g) + "\n\n" + string(r))
}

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
func learningsFor(owner, repo, shared string) string {
	return capLearnings(rulesOf(owner, repo), shared, teamLearnings(repo), reviewRulesCap)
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

// addLearning appends one line with its provenance: the PR, and for dismiss-and-teach the finding's
// fingerprint and category, so a learning can be traced back to the decision that made it.
// The line is appended in one statement, never read and written back: a read that failed would otherwise look like
// no rules, and the write would replace them all with this one line.
func addLearning(owner, repo, text, source string, from *Finding) error {
	learningsMu.Lock()
	defer learningsMu.Unlock()
	prov := "from " + source
	if from != nil {
		prov += fmt.Sprintf(" fp=%s cat=%s", from.Fingerprint, from.Category)
	}
	prov += " at=" + time.Now().Format(time.RFC3339)
	line := fmt.Sprintf("- %s <!-- %s -->\n", strings.Join(strings.Fields(text), " "), prov)
	// a hand edit without a final newline gets one first
	return dbExec(`INSERT INTO repo_docs (repo, kind, body, updated_at) VALUES ($1, 'rules', $2, now())
		ON CONFLICT (repo, kind) DO UPDATE SET body = repo_docs.body
			|| CASE WHEN repo_docs.body <> '' AND right(repo_docs.body, 1) <> E'\n' THEN E'\n' ELSE '' END
			|| EXCLUDED.body, updated_at = now()`, repoKey(owner, repo), line)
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
	dbRows(`SELECT DISTINCT ON (repo) repo, card->'pr'->>'owner', card->'pr'->>'repo' FROM reviews ORDER BY repo, created_at DESC`, nil, func(r pgx.Rows) error {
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
