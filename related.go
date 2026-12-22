package main

// Cross-repo intelligence: repositories an admin linked under Settings > Repositories are checked out read-only at
// their default branch and given to the reviewer and verifiers, with what lives in each and what must stay in sync.
// A PR that changes a route, payload, event, shared constant or validation rule another service depends on or
// duplicates is then flagged as a cross-repo finding (summary only: it can't be anchored in this PR's diff).

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Related struct {
	Repo     string   `json:"repo"`
	Role     string   `json:"role,omitempty"`
	Note     string   `json:"note,omitempty"`     // the sync rules from both sides' links
	Contract string   `json:"contract,omitempty"` // what passes between the two (repo_edges.contract)
	Rules    []string `json:"rules,omitempty"`    // the pair's cross-repo rules (edge_rules), "from → to: rule"
	Graph    bool     `json:"graph,omitempty"`    // not linked: the code graph found code here that depends on the change
	Dir      string   `json:"dir,omitempty"`
	Head     string   `json:"head,omitempty"`
	DirAt    string   `json:"dir_at,omitempty"` // when chat re-made Dir at another commit (Head was gone): that commit
	// every link to it is flagged stale by dreaming (dream_links.go): prism hasn't found the coupling in code since
	StaleSince *time.Time `json:"stale_since,omitempty"`
}

// checkoutRelated is a variable so tests never clone.
var checkoutRelated = checkoutRelatedReal

// checkoutRelatedReal refreshes one shared read-only worktree per related repository at its default branch
// (<data>/defaults/<owner>/<name>/<commit>). A repo that can't be fetched, or that checkoutRefusal turns down (too
// large, or the disk too full), is reported and left out; the review goes on.
func checkoutRelatedReal(rs []Related, emit func(string)) []Related {
	var out []Related
	for _, r := range rs {
		o, n, ok := strings.Cut(r.Repo, "/")
		if !ok || !safeSegment(o) || !safeSegment(n) {
			continue
		}
		if why := checkoutRefusal(o, n); why != "" {
			emit(fmt.Sprintf("Related repository %s left out: %s", r.Repo, why))
			continue
		}
		dir, head, err := relatedTree(o, n, emit)
		if err != nil {
			emit(fmt.Sprintf("Related repository %s left out: %v", r.Repo, err))
			continue
		}
		r.Dir, r.Head = dir, head
		out = append(out, r)
	}
	return out
}

// ----- the size guard -----

// A listed repository can be huge (a monorepo of a few GB on GitHub, hundreds of MB and tens of thousands of files at
// one commit), and the map chat checks out up to mapChatReadMax at once, each clone kept under PRISM_HOME. Before a
// related checkout (the map chat's, a cross-repo review's), checkoutRefusal turns down a repository GitHub says is
// over maxCheckoutMB, and any repository when the disk under PRISM_HOME would be left with less than minFreeMB.
// Indexing a repository and a review of its own pull requests skip the size cap (an admin asked for those), but a
// PR head's checkout still keeps the free-space floor (lowDisk).
const (
	defaultMaxCheckoutMB = 300  // PRISM_MAX_CHECKOUT_MB overrides it
	minFreeMB            = 2048 // free disk space kept, on top of the repository's size
	// repoMetaTTL is how long a repository's size and visibility from GitHub are trusted. It also bounds how long a
	// repository made private keeps being treated as public by relatedForAudience.
	repoMetaTTL = 24 * time.Hour
)

func maxCheckoutMB() int64 {
	if v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("PRISM_MAX_CHECKOUT_MB")), 10, 64); err == nil && v > 0 {
		return v
	}
	return defaultMaxCheckoutMB
}

// repoMeta is what prism reads of GET repos/{owner}/{name}: its size in KB (its whole history, packed, so usually
// more than one commit's checkout) and whether it is private.
type repoMeta struct {
	SizeKB  int64 `json:"size"`
	Private bool  `json:"private"`
}

// ghRepoMeta asks GitHub for a repository's size and visibility. A variable so tests never reach GitHub.
var ghRepoMeta = func(owner, name string) (repoMeta, error) {
	var out repoMeta
	err := newGH().do("GET", fmt.Sprintf("repos/%s/%s", owner, name), nil, &out)
	return out, err
}

type metaSeen struct {
	m  repoMeta
	at time.Time
}

var repoMetas sync.Map // lower-case owner/name -> metaSeen; per process, so a chat doesn't ask GitHub every message

// repoMetaOf is ghRepoMeta, remembered for repoMetaTTL. A failed lookup is not remembered.
func repoMetaOf(owner, name string) (repoMeta, error) {
	k := strings.ToLower(owner + "/" + name)
	if v, ok := repoMetas.Load(k); ok && time.Since(v.(metaSeen).at) < repoMetaTTL {
		return v.(metaSeen).m, nil
	}
	m, err := ghRepoMeta(owner, name)
	if err != nil {
		return repoMeta{}, err
	}
	repoMetas.Store(k, metaSeen{m, time.Now()})
	return m, nil
}

func repoSizeKB(owner, name string) (int64, error) {
	m, err := repoMetaOf(owner, name)
	return m.SizeKB, err
}

// relatedForAudience leaves out the related repositories the pull request's audience may not be able to read: when
// the reviewed repository is public (anyone can open a PR, from a fork, and read what prism posts on it), a private
// related repository, or one GitHub won't say is public, is not checked out, so its code can't be quoted on the PR.
func relatedForAudience(selfPrivate bool, rs []Related, emit func(string)) []Related {
	if selfPrivate {
		return rs
	}
	var out []Related
	for _, r := range rs {
		o, n, _ := strings.Cut(r.Repo, "/")
		m, err := repoMetaOf(o, n)
		switch {
		case err != nil:
			emit(fmt.Sprintf("Related repository %s left out: GitHub won't say whether it is public, and this repository is public", r.Repo))
		case m.Private:
			emit(fmt.Sprintf("Related repository %s left out: it is private and this repository is public", r.Repo))
		default:
			out = append(out, r)
		}
	}
	return out
}

// freeDiskBytes is the space an unprivileged process may still use on the disk that holds dir (darwin and linux, the
// platforms prism ships for). A variable so tests can fill the disk.
var freeDiskBytes = func(dir string) (uint64, error) {
	for { // PRISM_HOME may not exist yet: the disk it will be on
		if _, err := os.Stat(dir); err == nil || filepath.Dir(dir) == dir {
			break
		}
		dir = filepath.Dir(dir)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// checkoutRefusal says why owner/name should not be checked out ("too large to read: 1.5 GB"), or "" to go ahead.
// When GitHub won't say the size (no token, a private repository read over ssh, a hiccup) the size counts as 0 and
// only the free-space floor applies; when the free space can't be read, it goes ahead as before the guard.
func checkoutRefusal(owner, name string) string {
	kb, err := repoSizeKB(owner, name)
	if err != nil || kb < 0 {
		kb = 0
	}
	if kb > maxCheckoutMB()*1024 {
		return "too large to read: " + diskSize(kb*1024)
	}
	return lowDisk(kb / 1024)
}

// lowDisk says why a checkout of about sizeMB would leave the disk under PRISM_HOME with less than minFreeMB free, or
// "" to go ahead (also when the free space can't be read). Every checkout of a PR's head goes through it: its author
// decides how big it is and how often it is pushed.
func lowDisk(sizeMB int64) string {
	free, err := freeDiskBytes(dataDir())
	if err != nil {
		return ""
	}
	if need := uint64(minFreeMB+max(sizeMB, 0)) << 20; free < need {
		return fmt.Sprintf("not enough free disk space: %s free, %s needed", diskSize(int64(min(free, 1<<62))), diskSize(int64(need)))
	}
	return ""
}

// diskSize writes a size in bytes as people read it: "1.5 GB", "277 MB", "12 KB" (binary units, as GitHub counts).
func diskSize(b int64) string {
	switch {
	case b >= 1<<30:
		return strconv.FormatFloat(float64(b)/(1<<30), 'f', 1, 64) + " GB"
	case b >= 1<<20:
		return strconv.FormatInt(b>>20, 10) + " MB"
	default:
		return strconv.FormatInt(max(1, b>>10), 10) + " KB"
	}
}

// relatedTree checks the repository's default branch out read-only (one directory per commit, commitTree).
func relatedTree(owner, name string, emit func(string)) (dir, head string, err error) {
	return branchTree(owner, name, "", emit)
}

// mainTree checks the repository's main branch out read-only: the branch an admin set in Settings → Repositories
// (mainbranch.go), else its default branch. The repository and map chats read it.
func mainTree(owner, name string, emit func(string)) (dir, head string, err error) {
	return branchTree(owner, name, configuredMainBranch(owner, name), emit)
}

// readBranchText names what mainTree reads, for prompts: "its main branch `production`", or "its default branch".
func readBranchText(owner, name string) string {
	if b := configuredMainBranch(owner, name); b != "" {
		return "its main branch `" + b + "`"
	}
	return "its default branch"
}

// branchTree is relatedTree at a named branch ("" is the default branch, GitHub's HEAD). A named branch is fetched
// into refs/prism/branch/<name>, so it never replaces the default branch's ref.
func branchTree(owner, name, branch string, emit func(string)) (dir, head string, err error) {
	src, ref := "HEAD", "refs/prism/default"
	if branch != "" {
		if !validBranchName(branch) {
			return "", "", fmt.Errorf("%q is not a branch name", branch)
		}
		src, ref = "refs/heads/"+branch, "refs/prism/branch/"+branch
	}
	repo := clonePath(owner, name)
	unlock := lockRepo(repo)
	defer unlock()
	if err := ensureClone(repo, owner, name, fmt.Sprintf("https://github.com/%s/%s.git", owner, name), emit); err != nil {
		return "", "", err
	}
	emit(fmt.Sprintf("Fetching %s/%s", owner, name)) // no "related": the map chat shows this step too
	if _, err := git(repo, "fetch", "--no-tags", "origin", "+"+src+":"+ref); err != nil {
		return "", "", err
	}
	if head, err = git(repo, "rev-parse", "--verify", "-q", ref+"^{commit}"); err != nil {
		return "", "", err
	}
	head = strings.TrimSpace(head)
	dir, err = commitTree(repo, defaultsRoot(owner, name), head)
	return dir, head, err
}

// commitTree checks out one commit of the clone repo in a directory of its own under root, so readers at different
// commits (a review, indexing, a conversation, a chat) never have files swapped under them. Each request touches its
// directory; old ones are pruned as a new one is made (pruneCommitTrees). The caller holds the clone's lock.
func commitTree(repo, root, head string) (string, error) {
	if len(head) < 12 {
		return "", fmt.Errorf("bad commit %q", head)
	}
	dir := filepath.Join(root, safeSeg(head[:12]))
	now := time.Now()
	if _, err := git(dir, "rev-parse", "--git-dir"); err == nil {
		os.Chtimes(dir, now, now)
		_, err = gitTree(dir, "checkout", "--detach", "-f", "-q", head) // a no-op when whole; repairs an interrupted add
		return dir, err
	}
	pruneCommitTrees(root, filepath.Base(dir), commitTreesKept-1, now) // the new one is one of the kept
	os.RemoveAll(dir)                                                  // a half-made directory from an interrupted run
	git(repo, "worktree", "prune")
	_, err := gitTree(repo, "worktree", "add", "--detach", "-f", dir, head)
	return dir, err
}

// Each is a whole checkout of the repository, so a busy repository (a new main commit per merge, a new head per push
// of every PR prism talks on) would otherwise keep a day of them. The grace is well past the longest run that reads
// one without asking for it again (a review, about half an hour; eval, 45 minutes).
const (
	commitTreesKept = 3             // per root, the newest first
	commitTreeGrace = 3 * time.Hour // a directory asked for within it is kept, however many there are
	commitTreeIdle  = 24 * time.Hour
)

// pruneCommitTrees removes the commit directories under root (except skip) nobody asked for in commitTreeIdle, and
// those past the newest kept nobody asked for in commitTreeGrace. It reports whether it removed any. The caller holds
// the clone's lock, and prunes the clone's worktrees after.
func pruneCommitTrees(root, skip string, kept int, now time.Time) bool {
	ents, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	type tree struct {
		name string
		at   time.Time
	}
	var ts []tree
	for _, e := range ents {
		if info, err := e.Info(); err == nil && e.Name() != skip {
			ts = append(ts, tree{e.Name(), info.ModTime()})
		}
	}
	slices.SortFunc(ts, func(a, b tree) int { return b.at.Compare(a.at) })
	removed := false
	for i, t := range ts {
		if age := now.Sub(t.at); age > commitTreeIdle || (i >= kept && age > commitTreeGrace) {
			os.RemoveAll(filepath.Join(root, t.name))
			removed = true
		}
	}
	return removed
}

// sweepCommitTrees prunes every repository's default-branch and PR-head checkouts (see commitTree), so those of a
// repository that went quiet or was unlisted don't stay for good.
func sweepCommitTrees() {
	now := time.Now()
	for _, kind := range []string{"defaults", "heads"} {
		owners, _ := os.ReadDir(filepath.Join(dataDir(), kind))
		for _, o := range owners {
			names, _ := os.ReadDir(filepath.Join(dataDir(), kind, o.Name()))
			for _, n := range names {
				if !o.IsDir() || !n.IsDir() || !safeSegment(o.Name()) || !safeSegment(n.Name()) {
					continue
				}
				repo := clonePath(o.Name(), n.Name())
				unlock := lockRepo(repo)
				if pruneCommitTrees(filepath.Join(dataDir(), kind, o.Name(), n.Name()), "", commitTreesKept, now) {
					if _, err := os.Stat(filepath.Join(repo, ".git")); err == nil {
						git(repo, "worktree", "prune")
					}
				}
				unlock()
			}
		}
	}
}

// renderRelated is the prompt block: where each related checkout is, what lives there and what must stay in sync.
func renderRelated(self string, rs []Related) string {
	if len(rs) == 0 {
		return ""
	}
	var b strings.Builder
	if self != "" {
		fmt.Fprintf(&b, "This repository: %s\n\n", untrustedText(self))
	}
	for _, r := range rs {
		fmt.Fprintf(&b, "- `%s`, read-only at its default branch (%s) in `%s`.", r.Repo, shortSHA(r.Head), r.Dir)
		if r.Graph {
			b.WriteString(" Not linked: prism's code graph found code here that depends on this change.")
		}
		if r.Role != "" {
			fmt.Fprintf(&b, " What lives there: %s.", strings.TrimRight(untrustedText(r.Role), "."))
		}
		if r.Note != "" {
			fmt.Fprintf(&b, " Must stay in sync: %s.", strings.TrimRight(untrustedText(r.Note), "."))
		}
		if r.Contract != "" {
			fmt.Fprintf(&b, " Contract, checked by prism against both sides' code: %s.", strings.TrimRight(untrustedText(r.Contract), "."))
		}
		if r.StaleSince != nil {
			fmt.Fprintf(&b, " prism has not found this coupling in code since %s; check before relying on it.", r.StaleSince.Format("2006-01-02"))
		}
		b.WriteString("\n")
		for _, rule := range r.Rules {
			fmt.Fprintf(&b, "  - Cross-repo rule: %s\n", untrustedText(rule))
		}
	}
	return b.String()
}

func shortSHA(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

func relatedDirs(rs []Related) []string {
	var ds []string
	for _, r := range rs {
		if r.Dir != "" && !slices.Contains(ds, r.Dir) {
			ds = append(ds, r.Dir)
		}
	}
	return ds
}

// relatedTreeAt checks out a related repository at head (the commit an earlier review read) from the local clone,
// fetching only when the clone doesn't have it; when that commit is gone it uses the default branch. It returns the
// commit it checked out.
func relatedTreeAt(owner, name, head string) (dir, at string, err error) {
	repo := clonePath(owner, name)
	if head != "" {
		unlock := lockRepo(repo)
		_, err := git(repo, "cat-file", "-e", head+"^{commit}")
		if err == nil {
			dir, err = commitTree(repo, defaultsRoot(owner, name), head)
			unlock()
			return dir, head, err
		}
		unlock()
	}
	dir, at, err = relatedTree(owner, name, func(string) {})
	if err != nil || head == "" || head == at {
		return dir, at, err
	}
	unlock := lockRepo(repo)
	defer unlock()
	if _, err := git(repo, "cat-file", "-e", head+"^{commit}"); err != nil {
		return dir, at, nil // gone: the default branch it is
	}
	dir, err = commitTree(repo, defaultsRoot(owner, name), head)
	return dir, head, err
}
