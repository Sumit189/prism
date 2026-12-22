package main

// Keep learning relationships: when verified findings of one listed repository keep pointing into another listed
// repository (a cross-repo finding, or a data flow that crosses into it) on two different pull requests, and both
// repositories have "keep learning" on, prism links them so later reviews read the counterpart. A pull request's
// evidence counts only once it merged into its repository's main branch (mainbranch.go). A link is only ever
// between repositories an admin already listed, so a pull request can't make prism clone something new; learned
// links are marked and an admin can edit or remove them like any other.

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

const linkEvidenceNeeded = 2

// linkTargets: the other listed repositories a finished review's verified findings point into.
func linkTargets(r *Review) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	self := strings.ToLower(r.PR.Owner + "/" + r.PR.Repo)
	set := map[string]bool{}
	add := func(x string) {
		if x = strings.ToLower(strings.TrimSpace(x)); x != "" && x != self {
			set[x] = true
		}
	}
	for _, f := range r.Findings {
		if f.Status != "verified" {
			continue
		}
		add(f.Repo)
		for _, c := range f.Repos { // every repository it reaches (xrepo.go)
			add(c.Repo)
		}
		if f.Flow != nil {
			for _, s := range f.Flow.steps() {
				add(s.Repo)
			}
		}
	}
	return sortedKeys(set)
}

type linkSeen struct {
	PRs map[string][]string `json:"prs"` // "a/b|c/d" (sorted) -> PR refs that showed it
}

var linkMu sync.Mutex

// learnLinks takes a finished review's cross-repo evidence. It counts only once the pull request merged into the
// repository's main branch: until then it is held (holdLinks, mainbranch.go), and a pull request that closes or
// merges elsewhere is no evidence.
func learnLinks(r *Review) {
	r.mu.Lock()
	ok := r.Status == "done"
	owner, name, num, id := r.PR.Owner, r.PR.Repo, r.PR.Number, r.ID
	r.mu.Unlock()
	if !ok {
		return
	}
	self, found := repoConfig(owner, name)
	if !found || !self.LearnLinks {
		return
	}
	targets := linkTargets(r)
	if len(targets) == 0 {
		return
	}
	holdLinks(owner, name, num, id, targets)
}

// creditLinks counts one merged pull request's evidence: the listed repositories its reviews' verified findings
// pointed into. On the second pull request showing the same pair, the repositories are linked.
func creditLinks(owner, name string, num int, targets []string) {
	self, found := repoConfig(owner, name)
	if !found || !self.LearnLinks || len(targets) == 0 {
		return
	}
	linkMu.Lock()
	defer linkMu.Unlock()
	seen := linkSeen{PRs: map[string][]string{}}
	getConfig("links_seen", &seen)
	if seen.PRs == nil {
		seen.PRs = map[string][]string{}
	}
	pr := fmt.Sprintf("%s#%d", self.Repo, num)
	for _, t := range targets {
		o, n, _ := strings.Cut(t, "/")
		to, ok := repoConfig(o, n)
		if !ok || !to.LearnLinks || pairLinked(self.Repo, to.Repo) {
			continue
		}
		pair := []string{strings.ToLower(self.Repo), strings.ToLower(to.Repo)}
		slices.Sort(pair)
		k := strings.Join(pair, "|")
		seen.PRs[k] = appendUniq(seen.PRs[k], pr)
		if len(seen.PRs[k]) < linkEvidenceNeeded {
			continue
		}
		note := fmt.Sprintf("Learned %s: verified findings in %s crossed into it", time.Now().Format("2006-01-02"), strings.Join(seen.PRs[k], ", "))
		if err := addLearnedEdge(self.Repo, to.Repo, note); err != nil {
			log.Printf("learn link %s -> %s: %v", self.Repo, to.Repo, err)
			continue
		}
		delete(seen.PRs, k)
		log.Printf("learned link %s -> %s", self.Repo, to.Repo)
	}
	if err := putConfig("links_seen", seen); err != nil {
		log.Printf("link evidence: %v", err)
	}
}
