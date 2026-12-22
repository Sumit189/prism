package main

// Repositories an admin enabled for automatic work: reviews started by a GitHub webhook or Action, on-demand reviews
// from Slack or a PR comment, the sticky summary comment and the PR watcher. Reviews started in the app work for any
// repository the GitHub identity can read; everything that runs without a person in the app needs the repo listed here,
// so a stranger can't spend the team's Claude usage.

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type RepoCfg struct {
	Repo       string `json:"repo"`        // owner/name as GitHub spells it
	AutoReview bool   `json:"auto_review"` // review when a PR is opened, reopened, marked ready or pushed to
	OnDemand   bool   `json:"on_demand"`   // allow "review this" from PR comments (and Slack, with Slack on), and answer @<app> on PRs (mention.go)
	Slack      bool   `json:"slack"`       // reviews may be asked for from the connected Slack workspace (needs OnDemand); off by default
	Sticky     bool   `json:"sticky"`      // keep one summary comment on the PR, updated on every automatic review
	Watch      bool   `json:"watch"`       // follow prism's posted comments: addressed, resolved, disputed
	SkipDrafts bool   `json:"skip_drafts"` // automatic reviews wait until a draft is marked ready
	LearnLinks bool   `json:"learn_links"` // keep learning links to other listed repos from what reviews find
	Depth      string `json:"depth"`       // "" (router picks) | quick | standard. Deep is only started from the app
	Hold       bool   `json:"hold"`        // a person posts this repository's reviews; prism doesn't post by itself
	Gate       bool   `json:"gate"`        // the "prism" commit status fails on a verified high-severity finding
	// learn from merged PRs (merged.go): read the resolved review threads people started; on unless turned off
	LearnMerged bool `json:"learn_merged"`
	// MainBranch is the branch prism learns from (mainbranch.go): only pull requests merged into it teach prism.
	// Empty: the repository's GitHub default branch. Stored as typed (branch names are case-sensitive).
	MainBranch string `json:"main_branch,omitempty"`
	// let prism make a change someone asked for in a mention on the PR branch itself (never a fork's); off unless an
	// admin turns it on. Off: prism proposes the change in its reply instead.
	Push bool `json:"push"`
	// Cross-repo map: what lives here. Which repositories this one must stay in step with is the repository graph
	// (graph_edges.go): links an admin adds there, links learned from reviews, and edges the code graph finds.
	Role string `json:"role,omitempty"` // written by indexing (index.go), e.g. "Sign-up, login and sessions; issues the JWTs"
	// RoleLocked: a person wrote Role (here, or by editing it outside prism): indexing and dreaming update the rest of
	// the description but keep it (dream_summaries_role.go).
	RoleLocked bool `json:"role_locked,omitempty"`
	// KeepIndex: when something merges into the main branch, update the code graph (always: it is cheap) and
	// refresh the model-written description when the change is significant (graph_merge.go). On unless turned off.
	KeepIndex bool `json:"keep_index"`
	// AutoEdges: interface and package edges the code graph finds for this repository are active at once, instead
	// of waiting for an admin to accept them. Off by default.
	AutoEdges bool `json:"auto_edges"`
	// Security advisories (advisory.go): AdvisoriesOff stops checking this repository's dependencies against
	// OSV.dev (on by default); AdvisoryIssues opens a GitHub issue for each new critical or high advisory on the main
	// branch (off by default).
	AdvisoriesOff  bool `json:"advisories_off,omitempty"`
	AdvisoryIssues bool `json:"advisory_issues,omitempty"`
	// AskLessons: a pull request's people confirm what prism learned from it on GitHub, in prism's reply or at the
	// merge, before it becomes a rule (asks.go). On unless turned off. AskDays is how long after the merge prism waits
	// (0: defaultAskDays). What nobody answered is applied when AutoLearn is on, else an admin decides.
	AskLessons bool `json:"ask_lessons"`
	AskDays    int  `json:"ask_days,omitempty"`
	// AutoLearn: "Apply learnings automatically" (learnauto.go). Every proposed learning change for this repository
	// is applied when it is made instead of waiting in the learnings chat, except changes about security or data and
	// changes to people's own rules, which still wait unless AutoLearnAll is on too. Both off by default.
	AutoLearn    bool `json:"auto_learn"`
	AutoLearnAll bool `json:"auto_learn_all"`
	// AskAutoApply: the old "Apply unanswered lessons automatically", folded into AutoLearn when settings are read
	// (RepoCfg.UnmarshalJSON); never stored true again.
	AskAutoApply bool   `json:"ask_auto_apply,omitempty"`
	AddedBy      string `json:"added_by,omitempty"`
	AddedAt      string `json:"added_at,omitempty"`
	// Visibility: "public" or "private" as GitHub says, "" not known yet (counts as private). Active PR authors are
	// counted on private repositories only (license.go).
	Visibility string `json:"visibility,omitempty"`
	// GitHubState: what GitHub said happened to the repository (hook_repo.go): "archived" or "deleted" (prism does
	// nothing for it by itself, its data is kept), "moved" (renamed to a name that was listed already: an admin
	// decides), "" as usual.
	GitHubState string `json:"github_state,omitempty"`
}

// repoConfig finds an enabled repository, case-insensitively (GitHub names are).
func repoConfig(owner, name string) (RepoCfg, bool) {
	full := owner + "/" + name
	for _, r := range getSettings().Repos {
		if strings.EqualFold(r.Repo, full) {
			return r, true
		}
	}
	return RepoCfg{}, false
}

func validDepth(d string) bool { return d == "" || d == "quick" || d == "standard" }

func reposView() []RepoCfg {
	rs := slices.Clone(getSettings().Repos)
	slices.SortFunc(rs, func(a, b RepoCfg) int { return strings.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)) })
	if rs == nil {
		rs = []RepoCfg{}
	}
	return rs
}

// ghRepoName asks GitHub for the canonical owner/name: it proves prism's GitHub identity can read the repository.
// The same answer carries its size and visibility: they are remembered as repoMetaOf's (related.go), so the
// visibility check that follows an add (repoVisibility) doesn't ask GitHub again, and is rarely left unknown.
var ghRepoName = func(owner, name string) (string, error) {
	var out struct {
		FullName string `json:"full_name"`
		repoMeta
	}
	if err := newGH().do("GET", fmt.Sprintf("repos/%s/%s", owner, name), nil, &out); err != nil {
		return "", err
	}
	seen := metaSeen{out.repoMeta, time.Now()}
	for _, k := range []string{owner + "/" + name, out.FullName} {
		if k != "" {
			repoMetas.Store(strings.ToLower(k), seen)
		}
	}
	return out.FullName, nil
}

// parseRepoRef accepts owner/name, a github.com URL to the repo, or a PR link.
func parseRepoRef(s string) (owner, name string, ok bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git")
	if i := strings.Index(s, "github.com/"); i >= 0 {
		s = s[i+len("github.com/"):]
	}
	parts := strings.Split(s, "/")
	if len(parts) < 2 {
		return "", "", false
	}
	owner, name = parts[0], parts[1]
	if !safeSegment(owner) || !safeSegment(name) {
		return "", "", false
	}
	return owner, name, true
}

// canonRepo resolves a repository a model named to one of names (owner/name, as prism lists them): an owner/name or
// GitHub URL that matches one exactly (any case), or a bare name when exactly one of names has it. Anything else,
// including an ambiguous bare name, is "". The map chat and the repository chat both resolve names through it.
func canonRepo(s string, names []string) string {
	s = strings.Trim(strings.TrimSpace(s), "`")
	if o, n, ok := parseRepoRef(s); ok {
		s = o + "/" + n
	} else if !safeSegment(s) {
		return ""
	}
	one := "" // a bare name, when exactly one repository has it
	for _, full := range names {
		_, name, _ := strings.Cut(full, "/")
		switch {
		case strings.EqualFold(full, s):
			return full
		case strings.EqualFold(name, s):
			if one != "" {
				return ""
			}
			one = full
		}
	}
	return one
}

var segmentRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

// safeSegment is one GitHub owner or repo name: letters, digits, '-', '_', '.', and never "." or "..". It is a
// regexp match so CodeQL sees the check too: owner and name become paths under <data> and parts of GitHub API paths.
func safeSegment(s string) bool { return segmentRe.MatchString(s) && s != "." && s != ".." }

// repoParams reads a /api/.../{owner}/{repo|name}/... route's repository and refuses anything that could not be a
// GitHub owner or name (".." above all: the name becomes a path under <data>/repos).
func repoParams(r *http.Request) (string, string, error) {
	o, n := r.PathValue("owner"), r.PathValue("repo")
	if n == "" {
		n = r.PathValue("name")
	}
	if !safeSegment(o) || !safeSegment(n) {
		return "", "", codeErr{400, "bad repository"}
	}
	return o, n, nil
}

func repoRoutes(api registrar) {
	// Anyone signed in may see which repositories are enabled; only admins change them.
	api("GET /api/repos", func(w http.ResponseWriter, r *http.Request) (any, error) { return reposOut(), nil })

	api("POST /api/repos", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Repo  string `json:"repo"`
			Index bool   `json:"index"` // index it now: describe it and map its connections (uses Claude)
			Hold  bool   `json:"hold"`  // a person posts its reviews (onboarding's default); off: prism posts by itself
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		owner, name, ok := parseRepoRef(in.Repo)
		if !ok {
			return nil, codeErr{400, "enter a repository as owner/name or a github.com link"}
		}
		full, err := ghRepoName(owner, name)
		if err != nil {
			return nil, codeErr{400, fmt.Sprintf("GitHub can't find %s/%s with prism's GitHub identity: %v", owner, name, err)}
		}
		fo, fn, _ := strings.Cut(full, "/")
		if _, dup := repoConfig(fo, fn); dup {
			return nil, codeErr{409, full + " is already added"}
		}
		// from the name lookup's answer (ghRepoName). A lookup that fails anyway leaves it unknown: it counts as
		// private, never refuses the add, and a later pass asks again (refreshVisibility)
		vis, verr := repoVisibility(fo, fn)
		if verr != nil {
			vis = ""
		}
		var refused error
		err = updateSettings(func(s *Settings) { // checked and added at once: two adds of the same one can't both go in
			switch {
			case slices.ContainsFunc(s.Repos, func(c RepoCfg) bool { return strings.EqualFold(c.Repo, full) }):
				refused = codeErr{409, full + " is already added"}
			default:
				s.Repos = append(s.Repos, RepoCfg{Repo: full, Visibility: vis, AutoReview: true, OnDemand: true, Sticky: true, Watch: true, SkipDrafts: true, LearnLinks: true, LearnMerged: true, KeepIndex: true, AskLessons: true, Hold: in.Hold,
					AddedBy: whoFrom(r).Email, AddedAt: time.Now().Format(time.RFC3339)})
			}
		})
		if err == nil {
			err = refused
		}
		if err != nil {
			return nil, err
		}
		if in.Index {
			startIndex(fo, fn, requester(r))
		}
		noteAudit(r, full)
		return reposOut(), nil
	}))

	api("PUT /api/repos/{owner}/{name}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var body json.RawMessage
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		var in RepoCfg // its UnmarshalJSON keeps keep_index on when a form from before it leaves it out
		var form struct {
			Links        *[]RepoLink `json:"links"`         // absent: the links stay as they are
			AdvisoriesOn *bool       `json:"advisories_on"` // the form's switch; absent: as it is
			Role         *string     `json:"role"`          // absent: as it is; typed: kept from then on; "": prism's again
		}
		if err := json.Unmarshal(body, &in); err != nil {
			return nil, codeErr{400, "bad JSON: " + err.Error()}
		}
		if err := json.Unmarshal(body, &form); err != nil {
			return nil, codeErr{400, "bad JSON: " + err.Error()}
		}
		if !validDepth(in.Depth) {
			return nil, codeErr{400, "depth must be empty (automatic), quick or standard: deep reviews start only from the app"}
		}
		if in.AskDays < 0 || in.AskDays > maxAskDays {
			return nil, codeErr{400, fmt.Sprintf("days to wait for an answer must be between 1 and %d", maxAskDays)}
		}
		full := r.PathValue("owner") + "/" + r.PathValue("name")
		var links []RepoLink
		if form.Links != nil {
			var lerr error
			if links, lerr = cleanLinks(full, *form.Links); lerr != nil {
				return nil, lerr
			}
		}
		// a typed main branch must exist on GitHub; checked only when it changes. It affects only later merges.
		main := strings.TrimSpace(in.MainBranch)
		if cur, ok := repoConfig(r.PathValue("owner"), r.PathValue("name")); ok && main != "" && main != cur.MainBranch {
			if err := checkMainBranch(r.PathValue("owner"), r.PathValue("name"), main); err != nil {
				return nil, err
			}
		}
		role := handRole(r.PathValue("owner"), r.PathValue("name"), form.Role)
		found := false
		err := updateSettings(func(s *Settings) {
			for i := range s.Repos {
				if strings.EqualFold(s.Repos[i].Repo, full) {
					c := &s.Repos[i]
					c.AutoReview, c.OnDemand, c.Sticky, c.Watch, c.SkipDrafts, c.LearnLinks, c.Depth, c.Hold, c.Gate = in.AutoReview, in.OnDemand, in.Sticky, in.Watch, in.SkipDrafts, in.LearnLinks, in.Depth, in.Hold, in.Gate
					c.Slack = in.Slack
					c.LearnMerged, c.Push, c.MainBranch, c.KeepIndex, c.AutoEdges = in.LearnMerged, in.Push, main, in.KeepIndex, in.AutoEdges
					c.AskLessons, c.AskDays, c.AutoLearn, c.AutoLearnAll = in.AskLessons, in.AskDays, in.AutoLearn, in.AutoLearnAll
					if form.AdvisoriesOn != nil {
						c.AdvisoriesOff = !*form.AdvisoriesOn
					}
					if role != nil {
						c.Role, c.RoleLocked = role.text, role.locked
					}
					full = c.Repo
					found = true
				}
			}
		})
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, codeErr{404, full + " is not added"}
		}
		if form.Links != nil {
			if err := setLinks(full, links, whoFrom(r).Email); err != nil {
				return nil, err
			}
		}
		if in.AutoEdges {
			if err := matchEdgesFor(full); err != nil { // its waiting interface edges go active now
				log.Printf("matching %s: %v", full, err)
			}
		}
		return reposOut(), nil
	}))

	api("DELETE /api/repos/{owner}/{name}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r) // the name becomes a path under <data>/repos: never ".."
		if err != nil {
			return nil, err
		}
		full, key := o+"/"+n, repoKey(o, n)
		purge := r.URL.Query().Get("purge") == "1"
		if purge && graphRunning(key) != nil { // it would write its rows back after the purge
			return nil, codeErr{409, "its code graph is being built; delete it when that is done"}
		}
		listed := ""
		err = updateSettings(func(s *Settings) {
			s.Repos = slices.DeleteFunc(s.Repos, func(c RepoCfg) bool {
				if strings.EqualFold(c.Repo, full) {
					listed = c.Repo
					return true
				}
				return false
			})
			if purge && listed != "" {
				delete(s.TriggerRepos, key)
			}
		})
		if err != nil {
			return nil, err
		}
		if purge {
			if listed == "" { // only a repository that was added has data to delete
				return nil, codeErr{404, full + " is not added"}
			}
			lo, ln, _ := strings.Cut(listed, "/")
			if err := purgeRepo(lo, ln); err != nil {
				return nil, fmt.Errorf("the repository is removed, but deleting its data failed: %w", err)
			}
		}
		return reposOut(), nil
	}))
}

// repoTables hold what prism keeps about one repository in a repo column ("owner/name", lower case): purgeRepo
// deletes their rows, a rename on GitHub moves them (hook_repo.go).
var repoTables = []string{"decisions", "repo_docs", "rule_versions", "pull_requests", "held_learning", "lesson_asks",
	"webhook_seen", "mention_poll", "mention_answers", "change_poll", "poll_comments", "code_refs", "code_ifaces",
	"code_symbols", "code_files", "graph_state", "repo_advisories", "advisory_scans"}

// purgeRepo deletes everything prism stored about a repository, in one transaction: its reviews (their events,
// files and chats with them), PRs, decisions, learnings and their versions, lesson questions, code graph, links to
// and from it, advisories and webhook/mention bookkeeping. Then its local clone. Spend is kept: it is the month's
// total, not the repository's. Shared OSV answers stay too; they hold no repository.
func purgeRepo(o, n string) error {
	key := repoKey(o, n)
	// its reviews in memory go first: a running one stops, and none saves its rows back after the delete below
	for _, rv := range cachedReviews() {
		if repoKey(rv.PR.Owner, rv.PR.Repo) == key {
			if err := rv.remove(); err != nil {
				log.Printf("deleting review %s: %v", rv.ID, err)
			}
		}
	}
	ctx, cancel := dbCtx()
	defer cancel()
	err := pgx.BeginFunc(ctx, pool(), func(tx pgx.Tx) error {
		stmts := []string{
			`DELETE FROM messages WHERE thread IN ('repo:' || $1, 'repochat:' || $1) OR thread IN (SELECT 'review:' || id FROM reviews WHERE lower(repo) = $1)`,
			`DELETE FROM chat_reads WHERE thread IN ('repo:' || $1, 'repochat:' || $1) OR thread IN (SELECT 'review:' || id FROM reviews WHERE lower(repo) = $1)`,
			`DELETE FROM reviews WHERE lower(repo) = $1`, // review_events and review_files cascade
		}
		for _, t := range repoTables {
			stmts = append(stmts, `DELETE FROM `+t+` WHERE lower(repo) = $1`)
		}
		stmts = append(stmts, `DELETE FROM repo_edges WHERE lower(from_repo) = $1 OR lower(to_repo) = $1`,
			`DELETE FROM edge_rules WHERE lower(from_repo) = $1 OR lower(to_repo) = $1`)
		for _, q := range stmts {
			if _, err := tx.Exec(ctx, q, key); err != nil {
				return fmt.Errorf("%s: %w", strings.Fields(q)[2], err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	forgetStats() // its decisions are gone
	dir := clonePath(o, n)
	unlock := lockRepo(dir)
	defer unlock()
	if err := os.RemoveAll(dir); err != nil {
		log.Printf("deleting the clone of %s: %v", key, err)
	}
	return nil
}
