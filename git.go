package main

// git: every repository prism reviews is cloned once into <data>/repos/<owner>/<name>, and each review gets its own
// worktree of the PR head. lockRepo serialises git commands on one clone (git doesn't like two at once).

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

func gitCmd(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(), gitAuthEnvNow()...) // the GitHub App installations' tokens (ghapp_auth.go)
	return cmd
}

// gitAuthEnv is how every git command prism runs is authenticated: through its environment only (GIT_CONFIG_*), so
// the token never shows in its arguments (ps), a remote URL or .git/config.
//   - The GitHub App installation's token goes as an http.extraheader for https://github.com/<its account> only.
//   - The machine's global and system git config are not read (GIT_CONFIG_GLOBAL, GIT_CONFIG_NOSYSTEM): a credential
//     helper there (a keychain, `gh auth git-credential`), an extraheader or an insteadOf to ssh would make git use
//     the login of whoever runs prism. Credential helpers are switched off too, and git never prompts.
//   - Redirects aren't followed, so the header can't go anywhere else.
//
// Proxies and CAs still work from the environment (HTTPS_PROXY, GIT_SSL_CAINFO).
func gitAuthEnv(token string) []string {
	creds := map[string]string{}
	if token != "" {
		creds["https://github.com/"] = token
	}
	return gitAuthEnvFor(creds)
}

// gitAuthEnvFor is gitAuthEnv with a token per URL prefix ("https://github.com/prism": that account's repositories).
func gitAuthEnvFor(creds map[string]string) []string {
	var kv [][2]string
	for _, prefix := range slices.Sorted(maps.Keys(creds)) {
		kv = append(kv, [2]string{"http." + prefix + ".extraheader", "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+creds[prefix]))})
	}
	kv = append(kv, [2]string{"credential.helper", ""}, [2]string{"http.followRedirects", "false"})
	env := []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(kv))}
	for i, p := range kv {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, p[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, p[1]))
	}
	return env
}

func git(dir string, args ...string) (string, error) {
	cmd := gitCmd(dir, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", gitVerb(args), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// gitVerb names a command for an error: its subcommand and what follows, without the -c settings before it
// (gitTree's are about 200 characters, and a status or list row shows only the start of an error).
func gitVerb(args []string) string {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-c":
			i++
		case strings.HasPrefix(a, "--git-dir=") || strings.HasPrefix(a, "--work-tree="):
		default:
			return strings.Join(args[i:], " ")
		}
	}
	return ""
}

// gitCapped is git for output an untrusted party sizes (a PR's diff): it reads at most limit bytes, then kills git
// and fails with errTooLarge, so a huge pull request can't fill prism's memory.
func gitCapped(dir string, limit int64, args ...string) (string, error) {
	cmd := gitCmd(dir, args...) // a blobless clone fetches the diff's blobs as it goes
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	b, rerr := io.ReadAll(io.LimitReader(out, limit+1))
	if int64(len(b)) > limit {
		cmd.Process.Kill()
		cmd.Wait()
		return "", errTooLarge
	}
	if err := cmd.Wait(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", gitVerb(args), err, strings.TrimSpace(stderr.String()))
	}
	if rerr != nil {
		return "", rerr
	}
	return string(b), nil
}

var errTooLarge = errors.New("output too large")

// gitTree is git for commands that write an untrusted tree to disk: checking out a PR head (forks included) or a
// linked repository's branch. A blobless clone fetches blobs as it checks out (with gitAuthEnv). Nothing the tree
// holds can make git run
// anything: no hooks (a global core.hooksPath or template post-checkout hook), no fsmonitor, no symlinks, and every
// filter driver the config defines is switched off. A tree's .gitattributes picks filter drivers by name: with git-lfs
// installed, `filter=lfs` would have git-lfs send requests to whatever URL the tree's .lfsconfig names, from the
// operator's machine. Files are checked out as they are stored (an LFS file stays its pointer).
func gitTree(dir string, args ...string) (string, error) {
	safe, err := treeSafety(dir)
	if err != nil {
		return "", err
	}
	return git(dir, append(safe, args...)...)
}

// treeSafety is gitTree's options for the clone or worktree dir.
func treeSafety(dir string) ([]string, error) {
	opts := []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.symlinks=false"}
	drivers := []string{"lfs"} // always, even where the config can't be read
	out, _ := git(dir, "config", "-z", "--name-only", "--get-regexp", `^filter\.`)
	for _, k := range strings.Split(out, "\x00") {
		k = strings.TrimPrefix(k, "filter.")
		i := strings.LastIndex(k, ".")
		if i <= 0 {
			continue
		}
		if d := k[:i]; !slices.Contains(drivers, d) {
			drivers = append(drivers, d)
		}
	}
	for _, d := range drivers {
		if strings.ContainsAny(d, "=\n") { // can't be named in -c: fail safe
			return nil, fmt.Errorf("git filter driver %q can't be switched off; not checking out", d)
		}
		// an empty command is no filter (git's convert.c); not required, so the checkout goes on without it
		opts = append(opts, "-c", "filter."+d+".process=", "-c", "filter."+d+".smudge=", "-c", "filter."+d+".clean=", "-c", "filter."+d+".required=false")
	}
	return opts, nil
}

// clonePath is the cached clone of owner/name under the data folder.
func clonePath(owner, name string) string { return filepath.Join(dataDir(), "repos", owner, name) }

// defaultsRoot holds owner/name's default-branch checkouts, one directory per commit.
func defaultsRoot(owner, name string) string {
	return filepath.Join(dataDir(), "defaults", safeSeg(owner), safeSeg(name))
}

var repoLocks sync.Map // path -> *sync.Mutex; git ref/object writes in one clone must not interleave

func lockRepo(dir string) func() {
	m, _ := repoLocks.LoadOrStore(dir, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	return m.(*sync.Mutex).Unlock
}

// prRef is the local ref a PR's head is fetched into, which keeps the commit reachable in the cached clone.
func prRef(num int) string { return fmt.Sprintf("refs/prism/pr/%d", num) }

// ensurePRCommit makes sure the commit sha is in the cached clone, fetching PR num's head when it isn't. The
// caller holds lockRepo(repo).
func ensurePRCommit(repo string, num int, sha string) error {
	if _, err := git(repo, "cat-file", "-e", sha+"^{commit}"); err == nil {
		return nil
	}
	_, err := git(repo, "fetch", "--no-tags", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", num, prRef(num)))
	return err
}

// checkout fetches the PR into a cached blobless clone (over https, with the GitHub App installation's token) and adds a detached worktree for this review, so parallel reviews and later "ask" calls never collide.
func checkout(owner, name string, pr *ghPR, tree string, emit func(string)) (head string, err error) {
	repo := clonePath(owner, name)
	unlock := lockRepo(repo)
	defer unlock()
	if err := ensureClone(repo, owner, name, pr.Base.Repo.CloneURL, emit); err != nil {
		return "", err
	}
	emit(fmt.Sprintf("Fetching %s and PR #%d", pr.Base.Ref, pr.Number))
	ref := prRef(pr.Number)
	if _, err = git(repo, "fetch", "--no-tags", "origin",
		fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", pr.Base.Ref, pr.Base.Ref),
		fmt.Sprintf("+refs/pull/%d/head:%s", pr.Number, ref)); err != nil {
		return "", err
	}
	head, err = git(repo, "rev-parse", ref)
	if err != nil {
		return "", err
	}
	head = strings.TrimSpace(head)
	git(repo, "worktree", "prune")
	if _, err = gitTree(repo, "worktree", "add", "--detach", "-f", tree, head); err != nil {
		return "", err
	}
	return head, nil
}

// ensureClone makes the cached blobless clone, over https with the GitHub App installation's token (gitAuthEnv): never ssh,
// whose keys are the login of whoever runs prism. A clone made over ssh before is moved to https. The caller holds
// lockRepo(repo). Checkouts never create symlinks: a symlink in a PR or a related repo becomes a plain file holding
// its target path, so no tool or reader can follow it out of the tree.
// The clone only ever lives at <data>/repos/<owner>/<name>, and a failed clone removes only a directory it created
// itself: a path that existed before (a parent of the data folder, say) is never deleted.
func ensureClone(repo, owner, name, httpsURL string, emit func(string)) error {
	if !safeSegment(owner) || !safeSegment(name) || filepath.Clean(repo) != clonePath(owner, name) {
		return fmt.Errorf("refusing to clone %s/%s into %s", owner, name, repo)
	}
	if httpsURL == "" || strings.HasPrefix(httpsURL, "git@") || strings.HasPrefix(httpsURL, "ssh://") {
		httpsURL = fmt.Sprintf("https://github.com/%s/%s.git", owner, name)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		emit(fmt.Sprintf("Cloning %s/%s (one time, blobless)", owner, name))
		os.MkdirAll(filepath.Dir(repo), privDir)
		_, statErr := os.Lstat(repo)
		existed := statErr == nil
		if _, err = git("", "clone", "--filter=blob:none", "--no-checkout", httpsURL, repo); err != nil {
			if !existed {
				os.RemoveAll(repo)
			}
			return err
		}
	} else if u, _ := git(repo, "config", "--get", "remote.origin.url"); strings.HasPrefix(u, "git@") || strings.HasPrefix(u, "ssh://") {
		if _, err := git(repo, "remote", "set-url", "origin", httpsURL); err != nil { // cloned over ssh before
			return err
		}
	}
	_, err := git(repo, "config", "core.symlinks", "false")
	return err
}

func removeWorktree(owner, name, tree string) {
	repo := clonePath(owner, name)
	unlock := lockRepo(repo)
	defer unlock()
	git(repo, "worktree", "remove", "--force", tree)
}

// Everything under the data directory (clones of private repositories, diffs, Claude's transcripts, secrets) is for
// prism's own OS user only: folders privDir, files privFile. The data directory itself is made privDir at start, so
// files whose mode prism doesn't choose (git checkouts) are covered too.
const (
	privDir  = 0o700
	privFile = 0o600
)

// ensureDataDir creates the data directory, or narrows an existing one, to privDir.
func ensureDataDir() {
	d := dataDir()
	if err := os.MkdirAll(d, privDir); err != nil {
		log.Printf("creating %s: %v", d, err)
		return
	}
	if err := os.Chmod(d, privDir); err != nil {
		log.Printf("restricting %s to this user: %v", d, err)
	}
}

func dataDir() string {
	if d := os.Getenv("PRISM_HOME"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".prism")
}
