package main

// Helpers only the tests call: production never needs them, so they stay out of the binary.

import (
	"strings"
	"testing"
	"time"
)

// pollPRStates asks about every repository's pull requests at once (the watcher's pass asks repository by
// repository, pollPRStatesOf, skipping those with a live webhook: poll.go).
func pollPRStates() {
	for _, t := range prPollTargets() {
		pollPRStatesOf(t)
	}
}

// ruleVersions is the newest page of the repository's rule versions.
func ruleVersions(o, n string) []ruleVersion {
	out, _ := ruleVersionPage(o, n, histPage{Limit: versionPage})
	return out
}

// resetPolls forgets the polls' memory.
func resetPolls() {
	swept.Lock()
	swept.m = map[string]time.Time{}
	swept.Unlock()
	graphSwept.Lock()
	graphSwept.m = map[string]time.Time{}
	graphSwept.Unlock()
	webhookWrites.Lock()
	webhookWrites.m = map[string]time.Time{}
	webhookWrites.Unlock()
	mentionRecheck.Clear()
	polledSeen.reset()
	resetRate()
}

// resetDefaultBranches forgets the cache.
func resetDefaultBranches() {
	defaultBranches.Lock()
	defaultBranches.m = map[string]branchEntry{}
	defaultBranches.Unlock()
	defaultBranchLogged.Clear()
}

// resetRate forgets what was noted.
func resetRate() {
	ghRate.Lock()
	ghRate.by, ghRate.backoff, ghRate.backoffN, ghRate.loggedFor = map[string]rateState{}, time.Time{}, 0, time.Time{}
	ghRate.Unlock()
}

// reset forgets every key.
func (r *recent[K, V]) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.m, r.order = map[K]V{}, nil
}

// testAppSecret is the webhook secret of the GitHub App useTestApp sets up.
const testAppSecret = "app-hook-secret-not-real"

// useTestApp gives prism a GitHub App for the test, as if created and installed on acme: its slug (so the call word
// is "@<slug>") and its webhook secret (testAppSecret). Installation tokens come from the suite's stand-in
// (appTokenFor in TestMain). The App before is put back afterwards.
func useTestApp(t testing.TB, slug string) {
	t.Helper()
	was := getSettings().GitHubApp
	err := updateSettings(func(s *Settings) {
		s.GitHubApp = GitHubAppCfg{ID: 4242, Slug: slug, PEM: "test-key-not-real", WebhookSecret: testAppSecret, Owner: "acme", OwnerType: "Organization",
			Permissions:   map[string]string{"metadata": "read", "contents": "read", "pull_requests": "write", "issues": "write", "statuses": "write"},
			Installations: []ghInstallation{{ID: 11, Account: "acme", Type: "Organization"}}}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { updateSettings(func(s *Settings) { s.GitHubApp = was }) })
}

// advisoryPass is advisoryPassAll's count.
func advisoryPass() int {
	n, _ := advisoryPassAll()
	return n
}

// edgesOf is every edge touching the repository, either way.
func edgesOf(repo string) []RepoEdge {
	return queryEdges(`WHERE lower(from_repo) = $1 OR lower(to_repo) = $1 ORDER BY id`, strings.ToLower(repo))
}

// installID is installIDErr, failing the test when it can't be read.
func installID(t *testing.T) string {
	t.Helper()
	id, err := installIDErr()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// setSecretKey replaces the key in use.
func setSecretKey(k *keyState) {
	secretKey.Lock()
	secretKey.k = k
	secretKey.Unlock()
}

// slackSocketStop ends the Socket Mode connection.
func slackSocketStop() {
	slackSyncMu.Lock()
	defer slackSyncMu.Unlock()
	slackStop()
}
