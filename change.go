package main

// Changes: someone with write access asked prism, in a mention (mention.go), to change the code of a pull request
// ("@<app> please fix this", "@<app> work on this"). prism makes the change in a worktree of its own and then
// either pushes it to the PR branch or shows it in its reply.
//
// The life of a change: runMention -> mentionChange -> canPush (the repository's Push switch, not a fork, the person
// can write, the PR is open) -> makeChange: newChangeTree (a fresh worktree at the PR head) -> a Claude run with
// prompts/change.md and Read, Grep, Glob, Edit and Write only (no Bash, no web) -> stageChange and gateChange (prism,
// not the model, checks with git what changed) -> commitChange (as prism's GitHub account) -> pushChange (a normal,
// non-force push with the API token in this one command's environment). When prism may not push, the same edit run
// gives the proposal: a suggestion block when the change is one hunk at the commented lines, else a collapsed diff.
// The worktree is removed afterwards, whatever happened.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	maxChangeFiles  = 20   // files one pushed change may touch
	maxChangeLines  = 400  // added plus deleted lines one pushed change may have
	maxProposalDiff = 4000 // bytes of diff a proposal shows; the rest is left out
)

// editTools are the change run's tools: read and edit files, nothing else (no Bash, no web, no MCP).
var editTools = []string{"Read", "Grep", "Glob", "Edit", "Write"}

type changeOut struct {
	Done    bool   `json:"done"`
	Summary string `json:"summary"`
	Reason  string `json:"reason"`
}

// changedFile is one path the change run changed, as git sees it after `git add -A`.
type changedFile struct {
	Path             string
	Status           string // A | M | D | T
	OldMode, NewMode string
	Added, Deleted   int
	Binary           bool
}

// changeErr is why prism didn't make or push a change, as one sentence for the reply. Its text never carries
// git's or GitHub's own words (or a token): those go to the log, redacted.
type changeErr struct{ why string }

func (e *changeErr) Error() string { return e.why }

var errNoChange = &changeErr{"prism made no change: working on it changed no code."}

var errBranchMoved = &changeErr{"The branch changed while prism was working on this, so it didn't push. Ask again to make the change on the new head."}

// errTakenBack: the question was deleted or edited away before the push.
var errTakenBack = errors.New("nobody asks for the change any more")

// changeResult is what one change run produced.
type changeResult struct {
	Summary    string
	Files      []changedFile
	Diff       string // git diff of the change
	Suggestion string // a suggestion block for the commented lines, when the change is exactly that
	Commit     string // the pushed commit, when prism pushed
	Branch     string
	NotPushed  string // why prism didn't push after all (checked again before the push), when it didn't
}

// mentionChange answers a request to change code and returns the reply to post: what prism pushed, or the change
// proposed (with one sentence on why prism didn't push it); "" when the question was taken back before
// the push. A variable, so tests can stand in for it.
var mentionChange = func(j mentionJob, mc *mentionCtx, out mentionOut) string {
	proposal := strings.TrimSpace(out.Reply)
	if proposal == "" {
		proposal = "prism understood this as a request to change the code, but couldn't work out the change."
	}
	push, why := canPush(mc.Cfg, mc.PR, j)
	ch, err := makeChange(j, mc, out, push)
	if err != nil {
		log.Printf("mention %s by %s (comment %d): change: %v", mentionKey(j), j.By, j.CommentID, err)
		var ce *changeErr
		switch {
		case err == errTakenBack:
			return ""
		case ch != nil && errors.As(err, &ce): // prism's checks refused what the run changed: show that, and why
			return ch.proposal(j) + "\n\n" + ce.why
		case errors.As(err, &ce): // no change to show (declined, nothing changed, the branch moved...): the first proposal
			return proposal + "\n\n" + ce.why
		case !push:
			return proposal + "\n\n" + why
		}
		return proposal + "\n\nprism couldn't make the change on the branch this time, so it is yours to apply. Ask again in a while."
	}
	switch {
	case ch.NotPushed != "": // pushing was allowed when the run started, and no longer is
		return ch.proposal(j) + "\n\n" + ch.NotPushed
	case !push:
		return ch.proposal(j) + "\n\n" + why
	}
	return ch.pushedReply(j)
}

// canPush decides whether prism may make a requested change on the PR branch itself, and when it may not, says why
// in one sentence for the reply. The repository must allow it (Push), the branch must be in the same repository
// (prism never pushes to a fork), the person asking must have write access, the pull request must be open and
// GitHub must not guard the branch (branchGuarded): prism's token may be an admin's, which branch protection and
// rulesets let through, and a writer must not get a push past rules that would stop their own.
func canPush(c RepoCfg, pr *ghPR, j mentionJob) (bool, string) {
	switch {
	case !c.Push:
		return false, "prism only proposes changes in this repository. An admin can let it make them on the branch: “Let prism push changes” in prism's Settings > Repositories."
	case pr == nil || pr.Head.Repo.FullName == "" || !strings.EqualFold(pr.Head.Repo.FullName, j.Owner+"/"+j.Name):
		return false, "This pull request's branch is in a fork, which prism can't push to, so the change is yours to apply."
	case pr.State != "" && pr.State != "open":
		return false, "This pull request is closed, so prism didn't push to its branch."
	case !validBranchName(pr.Head.Ref): // put in the push refspec as it is
		return false, "prism can't push to this pull request's branch, so the change is yours to apply."
	case !writes(j.Owner, j.Name, j.By):
		return false, "prism makes changes only for people with write access to the repository."
	}
	switch guarded, err := branchGuarded(j.Owner, j.Name, pr.Head.Ref); {
	case err != nil:
		log.Printf("mention %s: reading the rules of branch %s: %v", mentionKey(j), pr.Head.Ref, err)
		return false, "prism couldn't check whether this pull request's branch is protected, so it didn't push to it and the change is yours to apply."
	case guarded:
		return false, "This pull request's branch is protected on GitHub (branch protection or a ruleset), and prism never pushes to a protected branch, so the change is yours to apply."
	}
	return true, ""
}

// pushHarmless are ruleset rules a normal push by prism can't get around: it never deletes, force-pushes or merges.
var pushHarmless = map[string]bool{"deletion": true, "non_fast_forward": true, "required_linear_history": true, "creation": true}

// branchGuarded reports whether GitHub guards the branch: classic branch protection, or a ruleset rule other than
// pushHarmless. When GitHub can't say, the error says so and prism doesn't push. A variable so tests never reach
// GitHub.
var branchGuarded = branchGuardedReal

// noRulesPlan is GitHub's 403 for rulesets on a plan without them ("Upgrade to GitHub Pro or make this repository
// public to enable this feature.", a private repository on GitHub Free): no ruleset can guard its branches.
var noRulesPlan = regexp.MustCompile(`(?i)\bupgrade to github\b.*\bto enable this feature\b`)

func branchGuardedReal(owner, name, branch string) (bool, error) {
	gh := newGH()
	ref := escapeRef(branch)
	var b struct {
		Protected bool `json:"protected"`
	}
	if err := gh.do("GET", fmt.Sprintf("repos/%s/%s/branches/%s", owner, name, ref), nil, &b); err != nil {
		return true, err
	}
	if b.Protected {
		return true, nil
	}
	var rules []struct {
		Type string `json:"type"`
	}
	if err := gh.do("GET", fmt.Sprintf("repos/%s/%s/rules/branches/%s?per_page=100", owner, name, ref), nil, &rules); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == 403 && noRulesPlan.MatchString(ae.Msg) {
			return false, nil // the plan has no rulesets, and the branch isn't protected (above)
		}
		return true, err
	}
	for _, r := range rules {
		if !pushHarmless[r.Type] {
			return true, nil
		}
	}
	return false, nil
}

// escapeRef is a branch name or a file path for a URL path: each part escaped, the slashes kept.
func escapeRef(b string) string {
	parts := strings.Split(b, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// fetchPR reads the pull request as GitHub has it now. A variable so tests never reach GitHub.
var fetchPR = func(owner, name string, num int) (*ghPR, error) {
	pr := &ghPR{}
	if err := newGH().do("GET", fmt.Sprintf("repos/%s/%s/pulls/%d", owner, name, num), nil, pr); err != nil {
		return nil, err
	}
	return pr, nil
}

// pushStillAllowed is canPush again, right before the push, with the repository's settings and the pull request as
// they are now: the edit run can take minutes, in which an admin may turn pushing off, someone may close the PR or
// the person may take the request back (then the reason is "").
func pushStillAllowed(j mentionJob) (bool, string) {
	c, ok := repoConfig(j.Owner, j.Name)
	if !ok {
		return false, "This repository is no longer set up in prism, so prism didn't push and the change is yours to apply."
	}
	pr, err := fetchPR(j.Owner, j.Name, j.Num)
	if err != nil {
		log.Printf("mention %s: reading the pull request before pushing: %v", mentionKey(j), err)
		return false, "prism couldn't read the pull request again before pushing, so it didn't push and the change is yours to apply."
	}
	if ok, why := canPush(c, pr, j); !ok {
		return false, why
	}
	switch why, err := questionGone(j); { // last, so nothing slow comes between it and the push
	case err != nil:
		log.Printf("mention %s: %v", mentionKey(j), err)
		return false, "prism couldn't read the request again before pushing, so it didn't push and the change is yours to apply."
	case why != "":
		return false, "" // nor is an answer posted (runMention)
	}
	return true, ""
}

// makeChange runs the edit in a fresh worktree of the PR head and checks it; with push it also commits and pushes.
// The worktree is gone when it returns.
func makeChange(j mentionJob, mc *mentionCtx, out mentionOut, push bool) (*changeResult, error) {
	if why := overBudget(); why != "" {
		return nil, &changeErr{limitReached() + ", so it didn't make the change."}
	}
	if p := activeProvider(); p != provClaudeCode {
		return nil, &changeErr{"Code changes need the Claude Code provider (" + providerLabel(p) + " reviews and answers here, but prism edits files only through Claude Code's sandboxed tools), so the change is yours to apply."}
	}
	if !claudeCanRestrict() { // without --restricted the operator's own Claude settings could widen where it writes
		return nil, &changeErr{"This machine's Claude Code is too old for prism to edit files safely (it needs --restricted), so the change is yours to apply."}
	}
	head := mc.PR.Head.SHA
	t, cleanup, err := newChangeTree(j.Owner, j.Name, j.Num, head, j.CommentID)
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	defer cleanup()
	dotgit, err := os.ReadFile(filepath.Join(t.dir, ".git"))
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	vars, left := changeVars(j, mc, out)
	var co changeOut
	err = runModel(context.Background(), ModelRun{Prompt: fill(prompt("change.md"), vars), Schema: changeSchema,
		Dir: t.dir, AddDirs: []string{mc.DiffDir}, Tools: editTools, MaxTurns: 40, Timeout: 10 * time.Minute, Effort: "medium",
		MaxBudgetUSD: 2}, &co)
	if err != nil {
		return nil, fmt.Errorf("model: %w", err)
	}
	if !co.Done {
		why := "prism made no change."
		if r := flatLine(co.Reason, 300); r != "" { // the model's words: the reply defuses its mentions
			why += " " + strings.TrimRight(r, ".") + "."
		}
		return nil, &changeErr{why}
	}
	files, err := stageChange(t)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errNoChange
	}
	ch := &changeResult{Summary: clipRunes(strings.TrimSpace(co.Summary), 600), Files: files, Branch: mc.PR.Head.Ref}
	ch.Diff, _ = t.git(nil, "diff", "--cached", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames")
	ch.Suggestion = suggestionFor(j, t, files)
	if !push {
		return ch, nil
	}
	if err := gateChange(t, dotgit, files); err != nil {
		return ch, err // the reply shows what the run changed, and why prism didn't push it
	}
	if ok, why := pushStillAllowed(j); !ok {
		if why == "" {
			return nil, errTakenBack
		}
		ch.NotPushed = why
		return ch, nil
	}
	request := out.ChangeRequest
	if left { // the first run read text by people without write access: its words don't name prism's commit either
		request = ""
	}
	if ch.Commit, err = commitChange(t, j, request); err != nil {
		return nil, err
	}
	if err := pushChange(t, j.Owner, j.Name, ch.Branch, head); err != nil {
		return nil, err
	}
	return ch, nil
}

// changeVars fills prompts/change.md: the mention's context, the request in short and the first proposal. The run
// can edit files CI runs with the repository's secrets, so only text by people with write access (and prism's own,
// when it read nothing else) reaches it: on a public repository anyone can comment. Comments by others are left out
// of the thread, and so are prism's replies after the first of them and any answer of prism's not known to be clean
// (cleanAnswer); the title and description too when the PR's author can't write; and the first run's proposal, its
// summary of the request and prism's latest review when any such text was read, or the review read any (they may
// carry what was said): then the person's own request, the finding and the code are all it works from. left says
// so, and makeChange then commits under the fixed subject, not the first run's summary of the request.
func changeVars(j mentionJob, mc *mentionCtx, out mentionOut) (v map[string]string, left bool) {
	v = mentionVars(j, mc)
	known := map[string]bool{}
	writer := func(login string) bool {
		return strings.EqualFold(login, j.By) || teamWriter(j.Owner, j.Name, login, known)
	}
	var thread string
	thread, left = mc.writersView(writer)
	if strings.TrimSpace(thread) == "" {
		thread = "(nothing before it)"
	}
	v["thread"] = thread
	if mc.PR == nil || !writer(mc.PR.User.Login) {
		v["title"] = "(left out: the pull request's author doesn't have write access)"
		v["description"] = v["title"]
	}
	v["change"] = untrustedText(orNone(flatLine(out.ChangeRequest, 200)))
	v["proposal"] = untrustedText(orNone(clipRunes(strings.TrimSpace(stripComments(out.Reply)), 4000)))
	if left {
		v["change"] = "(left out: your earlier run read comments by people without write access; work from their comment alone)"
		v["proposal"] = v["change"]
		v["review"] = "(left out: your review read, or may have read, text by people without write access)"
	}
	v["max_files"], v["max_lines"] = fmt.Sprint(maxChangeFiles), fmt.Sprint(maxChangeLines)
	return v, left
}

// reviewWritersOnly: everything review r read was written by people with write access, so its digest may reach the
// run that can push (changeVars). The PR's author wrote its title, description and code; every comment the review
// listed (formatExisting: not by a bot, not empty) and every linked issue must be by a writer too. prism's own
// comments count only when they are answers known to be clean (cleanAnswer) or, for findings and summaries, when
// every earlier posted review of the PR was writers-only itself. Unknown counts as not.
func reviewWritersOnly(r *Review, author string, cs []ghComment, issueAuthors []string, me string) bool {
	owner, name, num := r.PR.Owner, r.PR.Repo, r.PR.Number
	known := map[string]bool{}
	if !teamWriter(owner, name, author, known) {
		return false
	}
	for _, a := range issueAuthors {
		if !teamWriter(owner, name, a, known) {
			return false
		}
	}
	prior := -1 // whether every earlier posted review was writers-only: -1 not asked yet
	for _, c := range cs {
		if strings.TrimSpace(stripComments(c.Body)) == "" || c.User.Type == "Bot" {
			continue
		}
		if !isPrismComment(c.kind(), c.ID, c.User.Login, c.Body, me) {
			if !teamWriter(owner, name, c.User.Login, known) {
				return false
			}
			continue
		}
		switch {
		case answerMarker.MatchString(c.Body):
			if !cleanAnswer(c.kind(), c.Body) {
				return false
			}
			continue
		case threadReplyMarker.MatchString(c.Body): // a reply in a finding's thread read whoever wrote there
			return false
		}
		if prior < 0 {
			prior = 0
			for _, rv := range reviewsOfPR(owner, name, num) {
				if rv.ID == r.ID {
					continue
				}
				rv.mu.Lock()
				posted, wo := rv.Status == "done" && !rv.Replay && rv.Submitted != nil, rv.WritersOnly
				rv.mu.Unlock()
				if posted && !wo {
					prior = 0
					break
				}
				if posted {
					prior = 1
				}
			}
		}
		if prior != 1 {
			return false
		}
	}
	return true
}

var threadReplyMarker = regexp.MustCompile(`(?m)^<!-- prism:reply fp=[0-9a-f]{12} -->[ \t]*\r?$`)

// ---- the worktree ----

// changeTree is a worktree of its own for one change. Every git command in it names the git dir read before the
// model ran, so a rewritten .git file can't point git somewhere else, and runs with no hooks and without the
// machine's global or system git config.
type changeTree struct {
	repo, dir, gitdir string
}

func (t changeTree) git(env []string, args ...string) (string, error) {
	// Only the clone's own config: the machine's global and system config could rewrite the push URL (insteadOf,
	// pushInsteadOf) to SSH and the operator's key, or add proxies, filters and hooks.
	env = append([]string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}, env...)
	pre := []string{"--git-dir=" + t.gitdir, "--work-tree=" + t.dir, "-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false", "-c", "core.symlinks=false", "-c", "commit.gpgsign=false"}
	return gitExec(t.dir, env, append(pre, args...)...)
}

// newChangeTree adds a detached worktree at head under <data>/changes, from the clone prHead keeps (the head is
// there already: mentionContext checked it out). The cleanup removes it. Leftovers of a crash are swept after a day.
func newChangeTree(owner, name string, num int, head string, id int64) (changeTree, func(), error) {
	if len(head) < 7 {
		return changeTree{}, nil, fmt.Errorf("bad commit %q", head)
	}
	repo := clonePath(owner, name)
	root := filepath.Join(dataDir(), "changes", safeSeg(owner), safeSeg(name))
	dir := filepath.Join(root, fmt.Sprintf("%d-%d", id, time.Now().UnixNano()))
	cleanup := func() {
		unlock := lockRepo(repo)
		defer unlock()
		git(repo, "worktree", "remove", "--force", dir)
		os.RemoveAll(dir)
		git(repo, "worktree", "prune")
	}
	gitdir, err := func() (string, error) {
		unlock := lockRepo(repo)
		defer unlock()
		if err := ensurePRCommit(repo, num, head); err != nil {
			return "", err
		}
		if ents, err := os.ReadDir(root); err == nil {
			for _, e := range ents {
				if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
					os.RemoveAll(filepath.Join(root, e.Name()))
				}
			}
		}
		os.MkdirAll(root, privDir)
		git(repo, "worktree", "prune")
		if _, err := gitTree(repo, "worktree", "add", "--detach", "-f", dir, head); err != nil {
			os.RemoveAll(dir)
			return "", err
		}
		return git(dir, "rev-parse", "--absolute-git-dir") // read before the model runs: what it writes can't move it
	}()
	if err != nil {
		cleanup()
		return changeTree{}, nil, err
	}
	return changeTree{repo: repo, dir: dir, gitdir: strings.TrimSpace(gitdir)}, cleanup, nil
}

// ---- checking what the model changed ----

// stageChange stages everything the run changed (git add -A) and lists it, with modes and line counts.
func stageChange(t changeTree) ([]changedFile, error) {
	if _, err := t.git(nil, "add", "-A"); err != nil {
		return nil, err
	}
	raw, err := t.git(nil, "diff", "--cached", "--raw", "-z", "--no-renames", "--no-ext-diff")
	if err != nil {
		return nil, err
	}
	num, err := t.git(nil, "diff", "--cached", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv")
	if err != nil {
		return nil, err
	}
	var files []changedFile
	byPath := map[string]int{}
	parts := strings.Split(raw, "\x00")
	for i := 0; i+1 < len(parts); i += 2 { // ":old new sha sha S" then the path
		f := strings.Fields(strings.TrimPrefix(parts[i], ":"))
		if len(f) < 5 {
			continue
		}
		byPath[parts[i+1]] = len(files)
		files = append(files, changedFile{Path: parts[i+1], OldMode: f[0], NewMode: f[1], Status: f[4][:1]})
	}
	for _, rec := range strings.Split(num, "\x00") { // "added\tdeleted\tpath"
		f := strings.SplitN(rec, "\t", 3)
		if len(f) != 3 {
			continue
		}
		i, ok := byPath[f[2]]
		if !ok {
			continue
		}
		if f[0] == "-" || f[1] == "-" {
			files[i].Binary = true
			continue
		}
		files[i].Added, _ = strconv.Atoi(f[0])
		files[i].Deleted, _ = strconv.Atoi(f[1])
	}
	return files, nil
}

// gateChange is prism's check of a change before it is committed: at least one change, every path inside the
// worktree and safe (no .git, nothing under .github/, no .gitmodules), no symbolic links or submodules, no binary
// files, no files stored through a filter (Git LFS), at most maxChangeFiles files and maxChangeLines lines, and the
// worktree's .git file untouched.
func gateChange(t changeTree, dotgit []byte, files []changedFile) error {
	refuse := func(why string) error { return &changeErr{"prism didn't push the change because " + why + "."} }
	if now, err := os.ReadFile(filepath.Join(t.dir, ".git")); err != nil || string(now) != string(dotgit) {
		return refuse("it touched git's own files in the checkout")
	}
	if len(files) == 0 {
		return errNoChange
	}
	lines := 0
	for _, f := range files {
		p := mdPath(f.Path)
		switch {
		case underGitHubDir(f.Path):
			return refuse(fmt.Sprintf("it changes %s, and prism never changes anything under .github/ (workflows can do more than prism may)", p))
		case !safeChangePath(f.Path):
			return refuse(fmt.Sprintf("it touches %s, a path prism never changes", p))
		case ciPath(f.Path):
			return refuse(fmt.Sprintf("it changes %s, which CI or code ownership reads, and prism never changes those (a push runs CI with the repository's secrets)", p))
		case isLinkMode(f.OldMode) || isLinkMode(f.NewMode):
			return refuse(fmt.Sprintf("it changes %s, a symbolic link or submodule", p))
		case f.Status != "D" && !insideTree(t.dir, f.Path):
			return refuse(fmt.Sprintf("it writes %s through a symbolic link", p))
		case f.Binary:
			return refuse(fmt.Sprintf("it changes %s, a binary file", p))
		}
		lines += f.Added + f.Deleted
	}
	if p := filtered(t, files); p != "" {
		return refuse(fmt.Sprintf("it changes %s, which git stores through a filter (like Git LFS) that prism doesn't run", mdPath(p)))
	}
	if len(files) > maxChangeFiles {
		return refuse(fmt.Sprintf("it changes %d files, more than the %d prism pushes at once", len(files), maxChangeFiles))
	}
	if lines > maxChangeLines {
		return refuse(fmt.Sprintf("it changes %d lines, more than the %d prism pushes at once", lines, maxChangeLines))
	}
	return nil
}

// filtered is the first changed path the repository's .gitattributes give a filter (Git LFS and the like): its
// content would go up without what the filter's hooks upload, so prism doesn't push it. "" when none.
func filtered(t changeTree, files []changedFile) string {
	args := []string{"check-attr", "-z", "filter", "--"}
	for _, f := range files {
		args = append(args, f.Path)
	}
	out, err := t.git(nil, args...)
	if err != nil {
		return files[0].Path // can't tell: don't push
	}
	parts := strings.Split(out, "\x00") // path, attribute, value, ...
	for i := 0; i+2 < len(parts); i += 3 {
		if v := parts[i+2]; v != "unspecified" && v != "unset" {
			return parts[i]
		}
	}
	return ""
}

func isLinkMode(m string) bool { return m == "120000" || m == "160000" }

// safeChangePath: a relative, clean path with no .git in it and not .gitmodules.
func safeChangePath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || path.Clean(p) != p {
		return false
	}
	for _, c := range strings.Split(p, "/") {
		if c == "" || c == "." || c == ".." || strings.EqualFold(c, ".git") {
			return false
		}
	}
	return !strings.EqualFold(p, ".gitmodules")
}

// ciDirs and ciFiles are where CI services and GitHub read what they run and who owns what (besides .github/):
// directories at the root, and files at the root or (ciAnywhere) at any depth. A change there would run with the
// repository's secrets on the next CI run, with no person having looked at it.
var (
	ciDirs     = []string{".circleci", ".buildkite", ".gitlab", ".azure-pipelines", ".teamcity", ".semaphore", ".woodpecker", ".drone"}
	ciFiles    = []string{".gitlab-ci.yml", "jenkinsfile", "azure-pipelines.yml", "azure-pipelines.yaml", ".travis.yml", "bitbucket-pipelines.yml", ".drone.yml", "appveyor.yml", ".appveyor.yml", "cloudbuild.yaml", "cloudbuild.yml", "buildspec.yml", ".pre-commit-config.yaml", ".woodpecker.yml"}
	ciAnywhere = []string{"codeowners", "action.yml", "action.yaml"} // CODEOWNERS (also in docs/), local actions (uses: ./path)
)

// ciPath: p is a file CI or code ownership reads (ciDirs, ciFiles, ciAnywhere), compared without case.
func ciPath(p string) bool {
	parts := strings.Split(strings.ToLower(p), "/")
	base := parts[len(parts)-1]
	return slices.Contains(ciAnywhere, base) || (len(parts) > 1 && slices.Contains(ciDirs, parts[0])) ||
		(len(parts) == 1 && slices.Contains(ciFiles, base))
}

func underGitHubDir(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return strings.EqualFold(first, ".github")
}

// insideTree: the file and every directory on the way to it are real (no symbolic links), so writing it stays in dir.
func insideTree(dir, p string) bool {
	cur := dir
	for _, c := range strings.Split(p, "/") {
		cur = filepath.Join(cur, c)
		info, err := os.Lstat(cur)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	real, err := filepath.EvalSymlinks(filepath.Join(dir, p))
	root, err2 := filepath.EvalSymlinks(dir)
	return err == nil && err2 == nil && strings.HasPrefix(real, root+string(filepath.Separator))
}

// mdPath is a path for a reply, as inline code that can't break out.
func mdPath(p string) string {
	return "`" + strings.ReplaceAll(clipRunes(flatLine(p, 200), 200), "`", "'") + "`"
}

// flatLine is s on one line, without control characters, clipped to n runes.
func flatLine(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return clipRunes(strings.Join(strings.Fields(s), " "), n)
}

// ---- committing and pushing ----

// prismIdentity is the GitHub account prism posts as (its configured token's account): its login and
// id, for the commit's author. A variable so tests never reach GitHub.
var prismIdentity = func() (string, int64, error) { return newGH().identity() }

// ciSkip matches what makes CI skip a commit ("[skip ci]", "[actions skip]", "skip-checks: true" and the like).
var ciSkip = regexp.MustCompile(`(?i)\[[\s_-]*(skip[\s_-]*ci|ci[\s_-]*skip|no[\s_-]*ci|skip[\s_-]*actions|actions[\s_-]*skip)[\s_-]*\]|skip-checks\s*:\s*true`)

// noCISkip is s without anything that would make CI skip the commit; removing one can't leave another behind.
func noCISkip(s string) string {
	for {
		t := ciSkip.ReplaceAllString(s, " ")
		if t == s {
			return strings.Join(strings.Fields(s), " ")
		}
		s = t
	}
}

// commitMessage is "<change request>\n\nRequested by @<user> in <comment url>". The request is the model's words:
// one line, no control characters, its @mentions and @<app> defused, so it can't add trailers, ping anyone or call
// prism, and nothing in it that would make CI skip prism's commit.
func commitMessage(j mentionJob, request string) (subject, body string) {
	subject = defuseTrigger(defuseAt(noCISkip(flatLine(request, 72))))
	if subject == "" {
		subject = "Make the change asked for on the pull request"
	}
	body = "Requested"
	if ghLogin.MatchString(j.By) {
		body += " by @" + j.By
	}
	if strings.HasPrefix(j.URL, "https://github.com/") && !strings.ContainsAny(j.URL, " \t\r\n") {
		body += " in " + j.URL
	}
	return subject, body
}

// commitChange commits what is staged as prism's GitHub account and returns the commit.
func commitChange(t changeTree, j mentionJob, request string) (string, error) {
	login, id, err := prismIdentity()
	if err != nil {
		return "", fmt.Errorf("reading prism's GitHub account: %w", err)
	}
	if j.Me != "" && !strings.EqualFold(login, j.Me) {
		return "", &changeErr{"prism's GitHub account changed while it worked on this, so it didn't push. Ask again."}
	}
	email := login + "@users.noreply.github.com"
	if id > 0 {
		email = fmt.Sprintf("%d+%s", id, email)
	}
	env := []string{"GIT_AUTHOR_NAME=" + login, "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_NAME=" + login, "GIT_COMMITTER_EMAIL=" + email}
	subject, body := commitMessage(j, request)
	unlock := lockRepo(t.repo) // the commit writes objects into the shared clone
	_, err = t.git(env, "commit", "--no-verify", "--no-gpg-sign", "-q", "-m", subject, "-m", body)
	unlock()
	if err != nil {
		return "", err
	}
	sha, err := t.git(nil, "rev-parse", "HEAD")
	return strings.TrimSpace(sha), err
}

// pushURL is where a change is pushed: the repository itself (never a fork). A variable so tests push to a local repo.
var pushURL = func(owner, name string) string { return fmt.Sprintf("https://github.com/%s/%s.git", owner, name) }

// pushChange pushes the commit to the PR branch with a normal push (never a force push). It first checks that the
// branch is still at head; a branch that moved since (forward or back) gets nothing.
func pushChange(t changeTree, owner, name, branch, head string) error {
	token, err := appTokenFor(owner, name)
	if token == "" || err != nil {
		return &changeErr{"prism has no GitHub App installation token to push with, so the change is yours to apply."}
	}
	url := pushURL(owner, name)
	out, err := gitNet(t, token, "ls-remote", url, "refs/heads/"+branch)
	if err != nil {
		return pushRefused(err)
	}
	f := strings.Fields(out)
	switch {
	case len(f) == 0:
		return &changeErr{"The pull request's branch is gone, so prism didn't push."}
	case f[0] != head:
		return errBranchMoved
	}
	if _, err := gitNet(t, token, "push", "--no-verify", "--quiet", url, "HEAD:refs/heads/"+branch); err != nil {
		return pushRefused(err)
	}
	return nil
}

// pushRefused turns a failed push into what the reply says: the branch moved, the branch is protected, no access,
// or (anything else) the error for the log, with no sentence of git's in the reply.
func pushRefused(err error) error {
	s := err.Error()
	switch {
	case strings.Contains(s, "protected branch") || strings.Contains(s, "GH006"):
		return &changeErr{"GitHub refused the push because the branch is protected, so the change is yours to apply."}
	case strings.Contains(s, "[rejected]") || strings.Contains(s, "non-fast-forward") || strings.Contains(s, "fetch first") || strings.Contains(s, "stale info"):
		return errBranchMoved
	case strings.Contains(s, "403") || strings.Contains(s, "Permission to") || strings.Contains(s, "denied"):
		return fmt.Errorf("%w (%s)", &changeErr{"GitHub refused the push: prism's GitHub App can't write to this branch (it needs Contents: Read and write), so the change is yours to apply."}, s)
	}
	return err
}

// gitNet runs one git command that talks to GitHub, authenticated with token. The token reaches git only as an
// http.extraheader for https://github.com/ in this one command's environment (gitAuthEnv): never in its arguments,
// the remote URL, .git/config or a credential helper (helpers are switched off), and redirects aren't followed.
// The token is scrubbed from whatever comes back, errors included.
func gitNet(t changeTree, token string, args ...string) (string, error) {
	out, err := t.git(gitAuthEnv(token), args...)
	if err != nil {
		return "", errors.New(redact(err.Error(), token))
	}
	return redact(out, token), nil
}

// redact removes a token, and the header made of it, from text.
func redact(s, token string) string {
	if token == "" {
		return s
	}
	for _, x := range []string{base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token)),
		base64.RawStdEncoding.EncodeToString([]byte("x-access-token:" + token)), token} {
		s = strings.ReplaceAll(s, x, "[token]")
	}
	return s
}

// gitExec runs git for a change. A variable so tests can watch the commands that reach the network.
var gitExec = func(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(), env...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", gitVerb(args), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// gitEnv is prism's environment for its git commands: no prompts, nothing that would trace requests (headers
// included), add config settings or point git at another repository, and no GitHub tokens of the environment's
// (git gets the App installation's from gitAuthEnv only).
func gitEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(k, "GIT_TRACE") || k == "GIT_CURL_VERBOSE" || k == "GIT_CONFIG_COUNT" || k == "GIT_CONFIG_PARAMETERS" ||
			strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") || k == "GIT_CONFIG_GLOBAL" || k == "GIT_CONFIG_SYSTEM" ||
			k == "GIT_DIR" || k == "GIT_WORK_TREE" || k == "GIT_INDEX_FILE" || k == "GIT_ASKPASS" || k == "SSH_ASKPASS" ||
			k == "GH_TOKEN" || k == "GITHUB_TOKEN" {
			continue
		}
		env = append(env, e)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0")
}

// ---- the reply ----

// pushedReply: what prism pushed, where, the files, and that it didn't run the tests.
func (ch *changeResult) pushedReply(j mentionJob) string {
	var b strings.Builder
	fmt.Fprintf(&b, "prism pushed [`%s`](https://github.com/%s/%s/commit/%s) to %s.", shortSHA(ch.Commit), j.Owner, j.Name, ch.Commit, mdPath(ch.Branch))
	if ch.Summary != "" {
		b.WriteString("\n\n" + ch.Summary)
	}
	b.WriteString("\n\nChanged: " + ch.fileList() + ".")
	b.WriteString("\n\nprism did not run the tests, so check CI before you merge.")
	return b.String()
}

func (ch *changeResult) fileList() string {
	var fs []string
	for i, f := range ch.Files {
		if i == 10 {
			fs = append(fs, fmt.Sprintf("and %d more", len(ch.Files)-i))
			break
		}
		fs = append(fs, fmt.Sprintf("%s (+%d −%d)", mdPath(f.Path), f.Added, f.Deleted))
	}
	return strings.Join(fs, ", ")
}

// proposal: the change as a suggestion block when it is one hunk at the commented lines, else a collapsed diff.
func (ch *changeResult) proposal(j mentionJob) string {
	var b strings.Builder
	if ch.Summary != "" {
		b.WriteString(ch.Summary + "\n\n")
	}
	if ch.Suggestion != "" {
		b.WriteString(ch.Suggestion)
		return b.String()
	}
	d := strings.TrimRight(ch.Diff, "\n")
	if len(d) > maxProposalDiff {
		cut := strings.LastIndexByte(d[:maxProposalDiff], '\n')
		if cut < 0 {
			cut = maxProposalDiff
		}
		d = d[:cut] + "\n… (the rest of the diff is left out)"
	}
	fence := codeFence(d)
	n := "1 file"
	if len(ch.Files) != 1 {
		n = fmt.Sprintf("%d files", len(ch.Files))
	}
	fmt.Fprintf(&b, "<details><summary>The change (%s)</summary>\n\n%sdiff\n%s\n%s\n\n</details>", n, fence, d, fence)
	return b.String()
}

// codeFence is a backtick fence longer than any run of backticks in s, so s can't close it.
func codeFence(s string) string {
	f := "```"
	for strings.Contains(s, f) {
		f += "`"
	}
	return f
}

var hunkHeader = regexp.MustCompile(`(?m)^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// suggestionFor is a GitHub suggestion block for the thread's lines when the change is exactly one hunk of the
// commented file inside those lines; "" otherwise (a conversation comment, another file, more hunks, other lines,
// or a thread on the base's side or on lines the head no longer has).
func suggestionFor(j mentionJob, t changeTree, files []changedFile) string {
	if !j.inThread() || j.Line <= 0 || j.Outdated || j.Side == "LEFT" || len(files) != 1 || files[0].Path != j.Path || files[0].Status != "M" || files[0].Binary {
		return ""
	}
	d0, err := t.git(nil, "diff", "--cached", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--", j.Path)
	if err != nil {
		return ""
	}
	hs := hunkHeader.FindAllStringSubmatch(d0, -1)
	if len(hs) != 1 {
		return ""
	}
	n := func(s string) int {
		if s == "" {
			return 1
		}
		v, _ := strconv.Atoi(s)
		return v
	}
	a, b, d := n(hs[0][1]), n(hs[0][2]), n(hs[0][4])
	L, S := j.Line, j.Line
	if j.StartLine > 0 && j.StartLine <= j.Line {
		S = j.StartLine
	}
	if (b > 0 && (a < S || a+b-1 > L)) || (b == 0 && (a < S-1 || a > L)) {
		return ""
	}
	blob, err := t.git(nil, "cat-file", "blob", ":"+j.Path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(blob, "\n"), "\n")
	end := L + d - b // the commented lines, after the change
	if end < S-1 || end > len(lines) {
		return ""
	}
	body := strings.Join(lines[S-1:end], "\n")
	if len(body) > maxProposalDiff || markerRe.MatchString(body) { // too long to post whole, or text prism would alter: a diff
		return ""
	}
	fence := codeFence(body)
	if body == "" {
		return fence + "suggestion\n" + fence
	}
	return fence + "suggestion\n" + body + "\n" + fence
}
