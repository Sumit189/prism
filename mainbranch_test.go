package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// stubDefaultBranch makes GitHub's default branch for every repository def (err: GitHub can't say) and counts lookups.
func stubDefaultBranch(t *testing.T, def string, err error) *int {
	t.Helper()
	resetDefaultBranches()
	n := 0
	var mu sync.Mutex
	old := ghDefaultBranch
	ghDefaultBranch = func(string, string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		n++
		return def, err
	}
	t.Cleanup(func() { ghDefaultBranch = old; resetDefaultBranches() })
	return &n
}

// ageDefaultBranch makes the cached default branch of o/n look d old.
func ageDefaultBranch(o, n string, d time.Duration) {
	defaultBranches.Lock()
	e := defaultBranches.m[repoKey(o, n)]
	e.at = e.at.Add(-d)
	defaultBranches.m[repoKey(o, n)] = e
	defaultBranches.Unlock()
}

// The default branch comes from GitHub once an hour per repository; when GitHub can't say, "main" (retried after five
// minutes, the last real answer kept); a configured main branch wins and needs no lookup.
func TestDefaultBranchLookup(t *testing.T) {
	testHome(t)
	calls := stubDefaultBranch(t, "master", nil)
	if b := mainBranch("acme", "api"); b != "master" || *calls != 1 {
		t.Fatalf("default: %q after %d lookups", b, *calls)
	}
	if b := mainBranch("Acme", "API"); b != "master" || *calls != 1 {
		t.Fatalf("not cached: %q after %d lookups", b, *calls)
	}
	if cachedDefaultBranch("acme", "api") != "master" || cachedDefaultBranch("acme", "web") != "" {
		t.Fatal("the cache view")
	}
	ageDefaultBranch("acme", "api", defaultBranchTTL+time.Second)
	mainBranch("acme", "api")
	if *calls != 2 {
		t.Fatalf("an hour-old answer wasn't looked up again: %d", *calls)
	}
	// GitHub fails: the last real answer stays; a repository never seen falls back to "main"
	ghDefaultBranch = func(string, string) (string, error) { *calls++; return "", errors.New("GitHub 502") }
	ageDefaultBranch("acme", "api", defaultBranchTTL+time.Second)
	if b := mainBranch("acme", "api"); b != "master" {
		t.Fatalf("a failed lookup forgot the last answer: %q", b)
	}
	if b := mainBranch("acme", "web"); b != "main" || cachedDefaultBranch("acme", "web") != "" {
		t.Fatalf("fallback: %q", b)
	}
	before := *calls
	mainBranch("acme", "web")
	if *calls != before {
		t.Fatal("a failed lookup is retried at once")
	}
	ageDefaultBranch("acme", "web", defaultBranchRetry+time.Second)
	mainBranch("acme", "web")
	if *calls != before+1 {
		t.Fatal("a failed lookup isn't retried after five minutes")
	}
	// configured: as typed, no lookup
	updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "acme/api", MainBranch: "Production"}} })
	before = *calls
	if b := mainBranch("acme", "api"); b != "Production" || *calls != before {
		t.Fatalf("configured: %q", b)
	}
}

// Settings → Repositories: a typed main branch is checked against GitHub (404: no such branch) and stored as typed;
// empty follows the default branch; the default is served for the placeholder and the chip.
func TestMainBranchSetting(t *testing.T) {
	h := authServer(t)
	stubRepoNames(t)
	stubDefaultBranch(t, "main", nil)
	asked := []string{}
	old := ghBranchExists
	ghBranchExists = func(o, n, b string) (bool, error) {
		asked = append(asked, b)
		if b == "flaky" {
			return false, errors.New("GitHub 502")
		}
		return b == "main" || b == "release/1.2", nil
	}
	t.Cleanup(func() { ghBranchExists = old })
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/api"}`, tok); w.Code != 200 {
		t.Fatalf("add: %d", w.Code)
	}
	put := func(branch string) (int, string) {
		w := do(t, h, "PUT", "/api/repos/acme/api", fmt.Sprintf(`{"auto_review":true,"learn_merged":true,"main_branch":%q}`, branch), tok)
		return w.Code, w.Body.String()
	}
	if code, body := put("prod"); code != 400 || !strings.Contains(body, "acme/api has no branch called prod") {
		t.Fatalf("missing branch: %d %s", code, body)
	}
	if code, body := put("flaky"); code != 400 || !strings.Contains(body, "couldn't check branch flaky") {
		t.Fatalf("GitHub down: %d %s", code, body)
	}
	if code, body := put("bad name"); code != 400 || !strings.Contains(body, "not a branch name") {
		t.Fatalf("bad name: %d %s", code, body)
	}
	if c, _ := repoConfig("acme", "api"); c.MainBranch != "" {
		t.Fatalf("a refused branch was saved: %q", c.MainBranch)
	}
	if code, body := put(" release/1.2 "); code != 200 || !strings.Contains(body, `"main_branch":"release/1.2"`) {
		t.Fatalf("good branch: %d %s", code, body)
	}
	n := len(asked)
	put("release/1.2") // unchanged: not asked again
	if len(asked) != n || mainBranch("acme", "api") != "release/1.2" {
		t.Fatalf("asked again: %v", asked)
	}
	if code, _ := put(""); code != 200 || mainBranch("acme", "api") != "main" {
		t.Fatal("clearing it doesn't follow the default branch")
	}
	w := do(t, h, "GET", "/api/repos/acme/api/default-branch", "", tok)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"default_branch":"main"`) || !strings.Contains(w.Body.String(), `"fallback":false`) {
		t.Fatalf("default-branch: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/repos", "", tok); !strings.Contains(w.Body.String(), `"default_branch":"main"`) {
		t.Fatalf("list: %s", w.Body)
	}
}

// The webhook: a merge into the main branch starts learning from the merged PR; a merge into another branch or a
// close without merging doesn't. learnFromMerged itself refuses another branch too.
func TestWebhookLearnsOnlyFromMainMerges(t *testing.T) {
	h, secret, _ := hookEnv(t)
	stubDefaultBranch(t, "main", nil)
	oldW, oldL := watchHook, learnFromMerged
	t.Cleanup(func() { watchHook, learnFromMerged = oldW, oldL })
	watchHook = func(string, ghHook) string { return "watching" }
	learned := make(chan int, 4)
	learnFromMerged = func(o, n string, num int, base string) (int, error) { learned <- num; return 0, nil }
	hook := func(num int, merged bool, base string) {
		ghEvent(t, h, secret, "pull_request", fmt.Sprintf(`{"action":"closed","repository":{"full_name":"acme/api"},"sender":{"login":"dev"},
			"pull_request":{"number":%d,"state":"closed","merged":%v,"merged_at":"2026-12-01T00:00:00Z","closed_at":"2026-12-01T00:00:00Z","base":{"ref":%q}}}`, num, merged, base))
	}
	hook(1, true, "release/1.2")
	hook(2, false, "main")
	hook(3, true, "Main") // case-sensitive, as git is
	hook(4, true, "main")
	if got := select1(learned); got != 4 {
		t.Fatalf("learned from #%d", got)
	}
	select {
	case n := <-learned:
		t.Fatalf("also learned from #%d", n)
	case <-time.After(100 * time.Millisecond):
	}
	for num, want := range map[int]string{1: "release/1.2", 2: "main", 4: "main"} {
		if pl := loadPRLearn("acme", "api", num); pl.Base != want || !pl.Settled || pl.IntoMain != (num == 4) {
			t.Fatalf("#%d recorded %+v", num, pl)
		}
	}
	if pl := loadPRLearn("acme", "api", 1); pl.Note != "Lessons from this PR weren't learned: it was merged into release/1.2, not main." {
		t.Fatalf("note: %q", pl.Note)
	}
	if pl := loadPRLearn("acme", "api", 2); pl.Note != "Lessons from this PR weren't learned: it was closed without merging." {
		t.Fatalf("note: %q", pl.Note)
	}
	// an edited base (any other pull_request action) is recorded too
	ghEvent(t, h, secret, "pull_request", `{"action":"edited","repository":{"full_name":"acme/api"},"pull_request":{"number":5,"base":{"ref":"develop"}}}`)
	if pl := loadPRLearn("acme", "api", 5); pl.Base != "develop" || pl.Settled {
		t.Fatalf("edited: %+v", pl)
	}

	// the real learnFromMerged doesn't read a PR merged into another branch (no GitHub call at all)
	learnFromMerged = oldL
	oldT := fetchThreads
	t.Cleanup(func() { fetchThreads = oldT })
	reads := 0
	fetchThreads = func(string, string, int) (prThreads, error) { reads++; return prThreads{State: "MERGED"}, nil }
	oldLogin := prismLogin
	t.Cleanup(func() { prismLogin = oldLogin })
	prismLogin = func() string { return "prism-bot" }
	learnFromMerged("acme", "api", 7, "release/1.2")
	learnFromMerged("acme", "api", 8, "")
	if reads != 0 {
		t.Fatal("read a PR merged into another branch")
	}
	learnFromMerged("acme", "api", 9, "main")
	if reads != 1 {
		t.Fatal("didn't read a PR merged into main")
	}
}

// The poll asks GitHub for closed PRs into the main branch only (?base=, keeping the ETag), reads only those that
// merged into it, and records each merge with its base.
func TestPollMergedByBase(t *testing.T) {
	testHome(t)
	stubDefaultBranch(t, "main", nil)
	updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "acme/api", LearnMerged: true, MainBranch: "release/1.2"}}
	})
	now := time.Now().UTC()
	var mu sync.Mutex
	var queries []string
	lists, notMod := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasPrefix(r.URL.Path, "/repos/acme/api/pulls") {
			http.Error(w, "unexpected "+r.URL.String(), 500)
			return
		}
		queries = append(queries, r.URL.RawQuery)
		if r.Header.Get("If-None-Match") == `W/"1"` {
			notMod++
			w.WriteHeader(304)
			return
		}
		lists++
		w.Header().Set("ETag", `W/"1"`)
		at := now.Add(-time.Hour).Format(time.RFC3339)
		// GitHub filtered by base; one stray entry of another base is filtered again
		fmt.Fprintf(w, `[{"number":1,"merged_at":%q,"base":{"ref":"release/1.2"}},{"number":2,"merged_at":null,"base":{"ref":"release/1.2"}},
			{"number":3,"merged_at":%q,"base":{"ref":"main"}},{"number":4,"merged_at":%q,"base":{"ref":"release/1.2"}}]`, at, at, now.Add(-100*time.Hour).Format(time.RFC3339))
	}))
	defer srv.Close()
	old := ghAPIBase
	ghAPIBase = srv.URL + "/"
	t.Cleanup(func() { ghAPIBase = old; etags.reset() })
	etags.reset()
	oldL := learnFromMerged
	t.Cleanup(func() { learnFromMerged = oldL })
	var got []string
	learnFromMerged = func(o, n string, num int, base string) (int, error) {
		got = append(got, fmt.Sprintf("%d@%s", num, base))
		return 0, nil
	}
	c, _ := repoConfig("acme", "api")
	pollMergedOf(c)
	pollMergedOf(c)
	if strings.Join(got, ",") != "1@release/1.2,1@release/1.2" {
		t.Fatalf("learned: %v", got)
	}
	if len(queries) != 2 || !strings.Contains(queries[0], "base=release%2F1.2") || !strings.Contains(queries[0], "state=closed") {
		t.Fatalf("queries: %v", queries)
	}
	if lists != 1 || notMod != 1 {
		t.Fatalf("the second poll wasn't conditional: %d full, %d not modified", lists, notMod)
	}
	if pl := loadPRLearn("acme", "api", 1); pl.Base != "release/1.2" || !pl.IntoMain {
		t.Fatalf("the merge wasn't recorded: %+v", pl)
	}
	if prStateIs(t, "acme", "api", 3, ""); loadPRLearn("acme", "api", 3).Settled {
		t.Fatal("a PR into another branch was recorded from the main branch's list")
	}
	// a read that failed is the recovery runner's to retry (learnMergedRun's end, jobEnded): the poll leaves it
	workFailed("job", "learn-merged acme/api#1", "Learning from merged pull requests: acme/api#1", &ModelError{Class: "refused", Msg: "no"})
	pollMergedOf(c)
	if len(got) != 2 {
		t.Fatalf("a failed read was polled again: %v", got)
	}
}

// Lessons from people's replies are held while the PR is open, applied when it merges into the main branch, and
// dropped (with the reason on the review page) when it closes or merges elsewhere; a reopen holds them again.
func TestHeldLessons(t *testing.T) {
	h, _, _ := hookEnv(t)
	noAsking(t) // asking the PR's people first is asks_test.go's
	stubDefaultBranch(t, "main", nil)
	oldW := canWrite
	t.Cleanup(func() { canWrite = oldW })
	canWrite = func(_, _, login string) (bool, error) { return login == "dev", nil }
	mk := func(id string, num int) *Review {
		rv := &Review{ID: id, Status: "done", Submitted: &Submitted{URL: "u"}, PR: PRInfo{Owner: "acme", Repo: "api", Number: num, HeadSHA: "h"},
			Findings: []*Finding{
				{ID: "f1", Fingerprint: "aaaaaaaaaaa" + fmt.Sprint(num), Category: "bug", Severity: "low", Title: "Null user", Talk: &Talk{}},
				{ID: "f2", Fingerprint: "bbbbbbbbbbb" + fmt.Sprint(num), Category: "security", Severity: "high", Title: "Missing auth", Talk: &Talk{}}}}
		putReview(t, rv)
		return rv
	}
	teach := func(rv *Review, i int, lesson string) string {
		got, err := learnFromThread("acme", "api", rv.PR.Number, rv.ID, rv.Findings[i], lesson, "dev")
		if err != nil {
			t.Fatal(err)
		}
		rv.Findings[i].Talk.Learned = got
		return got
	}
	tok := map[string]string{"X-Token": "tok"}
	page := func(id string) map[string]any {
		var out map[string]any
		json.Unmarshal(do(t, h, "GET", "/api/reviews/"+id, "", tok).Body.Bytes(), &out)
		return out
	}

	// open: held, nothing learned or proposed
	a := mk("a1", 11)
	if got := teach(a, 0, "Nulls from loadUser can't happen in controllers."); got != "held" {
		t.Fatalf("open PR: %s", got)
	}
	if got := teach(a, 1, "Admin routes sit behind the VPN, so auth is not needed there."); got != "held" {
		t.Fatalf("open PR, protected: %s", got)
	}
	if got, _ := learnFromThread("acme", "api", 11, "a1", a.Findings[0], "someone else", "stranger"); got != "none" {
		t.Fatalf("a non-writer: %s", got)
	}
	if rulesOf("acme", "api") != "" || len(loadLearnChat("acme", "api")) != 0 {
		t.Fatal("learned from an open PR")
	}
	if p := page("a1"); p["held_lessons"] != float64(2) || p["learn_note"] != "" || p["main_branch"] != "main" {
		t.Fatalf("review page while open: %v %v %v", p["held_lessons"], p["learn_note"], p["main_branch"])
	}
	// merged into main: the rule is added, the protected lesson proposed in the learnings chat, exactly as before
	prStateNow("acme", "api", 11, "merged", "main", time.Time{})
	if l := rulesOf("acme", "api"); !strings.Contains(l, "Nulls from loadUser") || !strings.Contains(l, "decided by dev") {
		t.Fatalf("rules: %q", l)
	}
	if ms := loadLearnChat("acme", "api"); len(ms) != 1 || ms[0].Source != "reply" || !strings.Contains(ms[0].Proposal.Changes[0].Text, "VPN") {
		t.Fatalf("proposals: %+v", ms)
	}
	if a.Findings[0].Talk.Learned != "rule" || a.Findings[1].Talk.Learned != "proposal" {
		t.Fatalf("talk: %+v %+v", a.Findings[0].Talk, a.Findings[1].Talk)
	}
	prStateNow("acme", "api", 11, "merged", "main", time.Time{}) // recorded again: nothing twice
	if strings.Count(rulesOf("acme", "api"), "Nulls from loadUser") != 1 || len(loadLearnChat("acme", "api")) != 1 {
		t.Fatal("applied twice")
	}
	// a lesson that arrives after the merge into main is applied at once
	if got := teach(a, 0, "Controllers may assume a user is loaded."); got != "rule" {
		t.Fatalf("after the merge: %s", got)
	}

	// closed without merging: dropped, with the reason; a reopen holds it again
	b := mk("b1", 12)
	teach(b, 0, "Retries in the queue worker are bounded elsewhere.")
	prStateNow("acme", "api", 12, "closed", "main", time.Time{})
	if p := page("b1"); p["learn_note"] != "Lessons from this PR weren't learned: it was closed without merging." || p["held_lessons"] != float64(0) {
		t.Fatalf("review page after close: %v", p["learn_note"])
	}
	if b.Findings[0].Talk.Learned != "dropped" || strings.Contains(rulesOf("acme", "api"), "queue worker") {
		t.Fatalf("closed: %+v", b.Findings[0].Talk)
	}
	if got := teach(b, 1, "A late lesson on a closed pull request."); got != "dropped" {
		t.Fatalf("after the close: %s", got)
	}
	prStateNow("acme", "api", 12, "open", "", time.Time{})
	if b.Findings[0].Talk.Learned != "held" || page("b1")["learn_note"] != "" || heldLessons("acme", "api", 12) != 2 {
		t.Fatalf("reopened: %+v, %d held", b.Findings[0].Talk, heldLessons("acme", "api", 12))
	}
	prStateNow("acme", "api", 12, "merged", "main", time.Time{})
	if !strings.Contains(rulesOf("acme", "api"), "queue worker") {
		t.Fatal("not learned after the reopen and the merge")
	}

	// merged into another branch: dropped, with the branch named
	c := mk("c1", 13)
	teach(c, 0, "Feature flags are read once at start.")
	prStateNow("acme", "api", 13, "merged", "release/1.2", time.Time{})
	if p := page("c1"); p["learn_note"] != "Lessons from this PR weren't learned: it was merged into release/1.2, not main." {
		t.Fatalf("review page after another branch: %v", p["learn_note"])
	}
	if c.Findings[0].Talk.Learned != "dropped" || strings.Contains(rulesOf("acme", "api"), "Feature flags") {
		t.Fatalf("other branch: %+v", c.Findings[0].Talk)
	}
	// a merge seen without its base asks GitHub for it
	d := mk("d1", 14)
	teach(d, 0, "The cache is warmed by the deploy job.")
	oldB := fetchPR
	t.Cleanup(func() { fetchPR = oldB })
	fetchPR = func(string, string, int) (*ghPR, error) { pr := &ghPR{}; pr.Base.Ref = "main"; return pr, nil }
	prStateNow("acme", "api", 14, "merged", "", time.Time{})
	if pl := loadPRLearn("acme", "api", 14); pl.Base != "main" || !pl.IntoMain || !strings.Contains(rulesOf("acme", "api"), "warmed by the deploy job") {
		t.Fatalf("base looked up: %+v", pl)
	}
}

// Dreaming reads only the decisions of PRs merged into the main branch; statistics count every decision. Changing a
// repository's main branch later changes only later merges.
func TestDreamDecisionsOnlyFromMainMerges(t *testing.T) {
	testHome(t)
	stubDefaultBranch(t, "main", nil)
	updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "acme/api"}} })
	at := time.Now().Add(-time.Hour).Format(time.RFC3339)
	var ds []Decision
	for pr := 1; pr <= 6; pr++ {
		ds = append(ds, Decision{At: at, Repo: "acme/api", PR: pr, ReviewID: fmt.Sprint("r", pr), Fingerprint: fmt.Sprint("fp", pr), Category: "bug", Outcome: "dismissed", Reason: "fine here"})
	}
	if err := appendDecisions("acme/api", ds...); err != nil {
		t.Fatal(err)
	}
	prStateNow("acme", "api", 1, "merged", "main", time.Time{})
	prStateNow("acme", "api", 2, "open", "main", time.Time{})
	prStateNow("acme", "api", 3, "closed", "main", time.Time{})
	prStateNow("acme", "api", 4, "merged", "release/1.2", time.Time{})
	prs := func() []int {
		var out []int
		for _, d := range loadLearnableDecisions("acme/api", time.Time{}) {
			out = append(out, d.PR)
		}
		return out
	}
	if got := fmt.Sprint(prs()); got != "[1]" || countLearnableDecisions("acme/api") != 1 {
		t.Fatalf("dreaming reads %s", got)
	}
	if st, _ := repoStats("acme/api"); st.Total.Dismissed != 6 {
		t.Fatalf("stats don't count every decision: %+v", st.Total)
	}
	// the main branch becomes production: #1 stays learned from; a later merge into main doesn't count, into
	// production does
	updateSettings(func(s *Settings) { s.Repos[0].MainBranch = "production" })
	prStateNow("acme", "api", 5, "merged", "main", time.Time{})
	prStateNow("acme", "api", 6, "merged", "production", time.Time{})
	if got := fmt.Sprint(prs()); got != "[1 6]" {
		t.Fatalf("after changing the main branch, dreaming reads %s", got)
	}
}

// The repository chat reads the configured main branch (and says so); without one, the default branch. The
// checkout fetches that branch into a ref of its own.
func TestRepoChatReadsMainBranch(t *testing.T) {
	h := authServer(t)
	rcRepos(t)
	s := rcStubs(t, plainAnswer, nil)
	updateSettings(func(st *Settings) { st.Repos[0].MainBranch = "production" }) // acme/web
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "POST", "/api/repos/acme/web/chat", `{"text":"Where is auth handled?"}`, tok); w.Code != 200 {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	waitFor(t, "the answer", func() bool { return repoChatRunning("acme", "web") == nil && len(rcMessages(t, "acme", "web")) == 2 })
	if p := s.run().Prompt; !strings.Contains(p, "at its main branch `production`") {
		t.Fatalf("prompt doesn't name the branch:\n%s", p)
	}
	if w := do(t, h, "GET", "/api/repos/acme/web/chat", "", tok); !strings.Contains(w.Body.String(), `"branch":"production"`) {
		t.Fatalf("GET: %s", w.Body)
	}
	if readBranchText("acme", "api") != "its default branch" {
		t.Fatal("no configured branch")
	}
}

// branchTree checks out the named branch, not the default one, from the clone's origin.
func TestBranchTree(t *testing.T) {
	testHome(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	src := t.TempDir()
	run(src, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("main\n"), 0o644)
	run(src, "add", ".")
	run(src, "commit", "-q", "-m", "main")
	run(src, "checkout", "-q", "-b", "production")
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("production\n"), 0o644)
	run(src, "commit", "-q", "-am", "production")
	prod := run(src, "rev-parse", "HEAD")
	run(src, "checkout", "-q", "main")
	clone := clonePath("acme", "web")
	os.MkdirAll(filepath.Dir(clone), 0o700)
	run("", "clone", "-q", src, clone)
	updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "acme/web", MainBranch: "production"}} })
	dir, head, err := mainTree("acme", "web", func(string) {})
	if err != nil || head != prod {
		t.Fatalf("main tree: %s %v (want %s)", head, err, prod)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "production\n" {
		t.Fatalf("checked out %q", b)
	}
	if _, head2, err := relatedTree("acme", "web", func(string) {}); err != nil || head2 == prod {
		t.Fatalf("the default branch: %s %v", head2, err)
	}
	if _, _, err := branchTree("acme", "web", "x:y", func(string) {}); err == nil {
		t.Fatal("a bad branch name reached git")
	}
}

// validBranchName guards the settings form, the fetch of a main branch and the push to a PR's branch.
func TestValidBranchName(t *testing.T) {
	for b, want := range map[string]bool{"main": true, "feature/x-1": true, "release/v1.2": true,
		"": false, "-x": false, "/x": false, "x/": false, "x.": false, "x.lock": false, "a..b": false, "a//b": false,
		"a@{b": false, "@": false, "a b": false, "a:b": false, "a^b": false, "a~b": false, "a?b": false, "a*b": false,
		"a[b": false, "a\\b": false, "a\x01b": false, "a\x7fb": false, "a/.b": false, strings.Repeat("a", 256): false} {
		if got := validBranchName(b); got != want {
			t.Errorf("validBranchName(%q) = %v", b, got)
		}
	}
}
