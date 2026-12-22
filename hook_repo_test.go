package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var adminTok = map[string]string{"X-Token": "tok"}

func auditCount(action string) int {
	var n int
	dbScan(`SELECT count(*) FROM audit_log WHERE action = $1`, []any{action}, &n)
	return n
}

func repoEv(action, full string, extra string) string {
	return fmt.Sprintf(`{"action":%q,"repository":{"full_name":%q}%s,"sender":{"login":"boss"}}`, action, full, extra)
}

func prOpened(full string) string {
	return fmt.Sprintf(`{"action":"opened","repository":{"full_name":%q},"sender":{"login":"dev"},"pull_request":{"number":7,"state":"open"}}`, full)
}

// Archived: automatic reviews and polling stop, the data stays; a redelivery changes nothing; unarchived: back on.
func TestRepoArchived(t *testing.T) {
	h, secret, launched := hookEnv(t)
	putRepoDoc("acme/api", "rules", "- keep it")
	if code, msg := ghEvent(t, h, secret, "repository", repoEv("archived", "acme/api", "")); code != 200 || !strings.Contains(msg, "archived on GitHub") {
		t.Fatalf("archived: %d %s", code, msg)
	}
	if c, _ := repoConfig("acme", "api"); c.GitHubState != "archived" || repoStopped(c) == "" {
		t.Fatalf("state: %+v", c)
	}
	if _, msg := ghEvent(t, h, secret, "repository", repoEv("archived", "acme/api", "")); !strings.Contains(msg, "already") || auditCount("repository.archived") != 1 {
		t.Fatalf("redelivery: %s, %d audit rows", msg, auditCount("repository.archived"))
	}
	if _, msg := ghEvent(t, h, secret, "pull_request", prOpened("acme/api")); !strings.Contains(msg, "archived on GitHub: ignored") || len(*launched) != 0 {
		t.Fatalf("a pull request of an archived repository: %s", msg)
	}
	for _, w := range watchWork() {
		if w.Name == "api" {
			t.Fatal("an archived repository is still polled")
		}
	}
	if docText("acme", "api", "rules") != "- keep it" {
		t.Fatal("its data is kept")
	}
	if _, msg := ghEvent(t, h, secret, "repository", repoEv("unarchived", "acme/api", "")); !strings.Contains(msg, "back on") {
		t.Fatalf("unarchived: %s", msg)
	}
	if code, msg := ghEvent(t, h, secret, "pull_request", prOpened("acme/api")); code != 202 || len(*launched) != 1 {
		t.Fatalf("reviews again after unarchiving: %d %s", code, msg)
	}
}

// Deleted: everything stops, the data stays, and an admin removes or keeps it from the Problems page; a member can't.
func TestRepoDeleted(t *testing.T) {
	h, secret, launched := hookEnv(t)
	putRepoDoc("acme/api", "rules", "- keep it")
	if _, msg := ghEvent(t, h, secret, "repository", repoEv("deleted", "acme/api", "")); !strings.Contains(msg, "deleted on GitHub") {
		t.Fatalf("deleted: %s", msg)
	}
	id := workID("repo", "acme/api")
	w, ok := getWork(id)
	if !ok || w.Status != "needs_attention" || w.Reason != "repo_deleted" || w.Link != "#/repos/acme/api" {
		t.Fatalf("needs attention: %+v", w)
	}
	ghEvent(t, h, secret, "repository", repoEv("deleted", "acme/api", "")) // the organization's webhook, or a redelivery
	if w2, _ := getWork(id); w2.Attempts != w.Attempts || auditCount("repository.deleted") != 1 {
		t.Fatalf("acted twice: %+v, %d audit rows", w2, auditCount("repository.deleted"))
	}
	if _, msg := ghEvent(t, h, secret, "pull_request", prOpened("acme/api")); !strings.Contains(msg, "ignored") || len(*launched) != 0 {
		t.Fatalf("a deleted repository's event: %s", msg)
	}
	// a member can't decide (admins only)
	routes := map[string]handler{}
	repoEventRoutes(func(p string, hd handler) { routes[p] = hd })
	r := withWho(httptest.NewRequest("POST", "/api/problems/x/remove", nil), &who{Email: "member@acme.com"})
	r.SetPathValue("id", id)
	var ce codeErr
	if _, err := routes["POST /api/problems/{id}/remove"](httptest.NewRecorder(), r); !errors.As(err, &ce) || ce.code != 403 {
		t.Fatalf("a member removed it: %v", err)
	}
	if c, ok := repoConfig("acme", "api"); !ok || c.GitHubState != "deleted" {
		t.Fatal("a member's call changed it")
	}
	// Keep: restored on GitHub, prism works for it again
	if wr := do(t, h, "POST", "/api/problems/"+url.PathEscape(id)+"/keep", "", adminTok); wr.Code != 200 {
		t.Fatalf("keep: %d %s", wr.Code, wr.Body)
	}
	if c, ok := repoConfig("acme", "api"); !ok || c.GitHubState != "" {
		t.Fatalf("kept: %+v", c)
	}
	if w, _ := getWork(id); w.Status != "done" {
		t.Fatalf("kept, still a problem: %+v", w)
	}
	// deleted for good: Remove takes it off the list and keeps its data
	ghEvent(t, h, secret, "repository", repoEv("deleted", "acme/api", ""))
	if w, _ := getWork(id); w.Status != "needs_attention" {
		t.Fatalf("deleted again: %+v", w)
	}
	if wr := do(t, h, "POST", "/api/problems/"+url.PathEscape(id)+"/remove", "", adminTok); wr.Code != 200 {
		t.Fatalf("remove: %d %s", wr.Code, wr.Body)
	}
	if _, ok := repoConfig("acme", "api"); ok || docText("acme", "api", "rules") != "- keep it" {
		t.Fatal("removed: still listed, or its data deleted")
	}
	if wr := do(t, h, "POST", "/api/problems/"+url.PathEscape(id)+"/remove", "", adminTok); wr.Code != 404 {
		t.Fatalf("decided twice: %d", wr.Code)
	}
}

// A listed repository GitHub answers 404 for (deleted with no repository event, or the App no longer on it) shows in
// Problems from the watcher's pass, once, and the rest of the pass leaves it alone; Retry asks again, and once GitHub
// answers the row is done.
func TestRepoGoneShowsInProblems(t *testing.T) {
	hookEnv(t)
	old := ghDefaultBranch
	t.Cleanup(func() { ghDefaultBranch = old; resetDefaultBranches() })
	resetDefaultBranches()
	gone := true
	ghDefaultBranch = func(string, string) (string, error) {
		if gone {
			return "", &APIError{Status: 404, Msg: "Not Found"}
		}
		return "main", nil
	}
	id := workID("repo", "acme/api")
	for range 2 {
		if repoGoneCheck("acme", "api") {
			t.Fatal("a repository GitHub answers 404 for counts as there")
		}
	}
	w, ok := getWork(id)
	if !ok || w.Status != "needs_attention" || w.Reason != "gone" || w.Attempts != 1 || w.Link != "#/repos/acme/api" {
		t.Fatalf("needs attention: %+v", w)
	}
	if err := retryRepo(w); err == nil {
		t.Fatal("Retry while still gone succeeded")
	}
	gone = false
	if err := retryRepo(w); err != nil {
		t.Fatalf("Retry once it's back: %v", err)
	}
	workSet("repo", "acme/api", "", "needs_attention", nil) // as if the runner hadn't run: the pass clears it too
	if !repoGoneCheck("acme", "api") {
		t.Fatal("back on GitHub, still gone")
	}
	if w, _ := getWork(id); w.Status != "done" {
		t.Fatalf("back on GitHub, still a problem: %+v", w)
	}
}

// Renamed or transferred: its settings, rules, links, reviews and pending work move to the new name at once; a
// redelivery finds it moved.
func TestRepoRenamed(t *testing.T) {
	h, secret, _ := hookEnv(t)
	putRepoDoc("acme/api", "rules", "- r1")
	if err := setLinks("acme/api", []RepoLink{{Repo: "acme/web", Note: "shared types"}}, "boss"); err != nil {
		t.Fatal(err)
	}
	rv := &Review{ID: "rn1", Status: "done", CreatedAt: time.Now().UTC().Format(time.RFC3339), Submitted: &Submitted{URL: "u"}, PR: PRInfo{Owner: "acme", Repo: "api", Number: 7}}
	putReview(t, rv)
	dbExec(`INSERT INTO held_learning (repo, number, kind, key, body) VALUES ('acme/api', 7, 'lesson', 'k1', '{}')`)
	dbExec(`INSERT INTO handled_comments (key) VALUES ('mention:acme/api:55')`)
	dbExec(`INSERT INTO mention_answers (repo, number, kind, question, answer) VALUES ('acme/api', 7, 'issue_comment', 55, 56)`)
	if _, err := addMessage(repoChatThread("acme", "api"), LearnMsg{Role: "prism", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	dbExec(`INSERT INTO chat_reads (person, thread, last_id) VALUES ('you', 'repochat:acme/api', 1)`)
	workSet("job", "learn-merged acme/api#7", "Learning from acme/api#7", "retrying", nil)
	workSet("job", "learn-merged acme/apix#7", "Another repository", "retrying", nil)
	updateSettings(func(s *Settings) { s.TriggerRepos = map[string]string{"acme/api": "hash"} })

	body := repoEv("renamed", "acme/core", `,"changes":{"repository":{"name":{"from":"api"}}}`)
	if code, msg := ghEvent(t, h, secret, "repository", body); code != 200 || !strings.Contains(msg, "moved acme/api to acme/core") {
		t.Fatalf("renamed: %d %s", code, msg)
	}
	if _, ok := repoConfig("acme", "api"); ok {
		t.Fatal("the old name is still listed")
	}
	if c, ok := repoConfig("acme", "core"); !ok || c.Repo != "acme/core" || getSettings().TriggerRepos["acme/core"] != "hash" {
		t.Fatalf("the new name: %+v %v", c, getSettings().TriggerRepos)
	}
	if docText("acme", "core", "rules") != "- r1" || docText("acme", "api", "rules") != "" {
		t.Fatal("rules didn't move")
	}
	if es := edgesOf("acme/core"); len(es) != 1 || es[0].From != "acme/core" || len(edgesOf("acme/api")) != 0 {
		t.Fatalf("links: %+v", es)
	}
	var repo, name, cardRepo, docOwner string
	dbScan(`SELECT repo, repo_name, card->'pr'->>'repo', doc->'pr'->>'owner' FROM reviews WHERE id = 'rn1'`, nil, &repo, &name, &cardRepo, &docOwner)
	if repo != "acme/core" || name != "acme/core" || cardRepo != "core" || docOwner != "acme" || rv.PR.Repo != "core" {
		t.Fatalf("review: %s %s %s %s, in memory %s", repo, name, cardRepo, docOwner, rv.PR.Repo)
	}
	var n int
	dbScan(`SELECT count(*) FROM held_learning WHERE repo = 'acme/core'`, nil, &n)
	if n != 1 || !handledBefore("mention:acme/core:55") {
		t.Fatal("pending lessons or handled comments didn't move")
	}
	if answerOf("acme", "core", 7, kindIssueComment, 55) != 56 {
		t.Fatal("prism's answers on record didn't move")
	}
	var chats, reads int
	dbScan(`SELECT (SELECT count(*) FROM messages WHERE thread = 'repochat:acme/core'), (SELECT count(*) FROM chat_reads WHERE thread = 'repochat:acme/core')`, nil, &chats, &reads)
	if chats != 1 || reads != 1 {
		t.Fatalf("the repository chat didn't move: %d messages, %d read marks", chats, reads)
	}
	if _, ok := getWork(workID("job", "learn-merged acme/core#7")); !ok {
		t.Fatal("pending work didn't move")
	}
	if _, ok := getWork(workID("job", "learn-merged acme/apix#7")); !ok {
		t.Fatal("another repository's work moved")
	}
	if auditCount("repository.renamed") != 1 {
		t.Fatal("not recorded")
	}
	if _, msg := ghEvent(t, h, secret, "repository", body); !strings.Contains(msg, "listed under its new name already") || auditCount("repository.renamed") != 1 {
		t.Fatalf("redelivery: %s", msg)
	}
	// transferred to another owner: same name
	body = repoEv("transferred", "newco/core", `,"changes":{"owner":{"from":{"organization":{"login":"acme"}}}}`)
	if _, msg := ghEvent(t, h, secret, "repository", body); !strings.Contains(msg, "moved acme/core to newco/core") {
		t.Fatalf("transferred: %s", msg)
	}
	if docText("newco", "core", "rules") != "- r1" {
		t.Fatal("rules didn't follow the transfer")
	}
}

// Renamed onto a name prism already lists: the old listing stops and an admin decides; Retry once one is removed.
func TestRepoRenamedOntoListed(t *testing.T) {
	h, secret, launched := hookEnv(t)
	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/core"}`, adminTok); w.Code != 200 {
		t.Fatalf("add: %d", w.Code)
	}
	putRepoDoc("acme/api", "rules", "- r1")
	body := repoEv("renamed", "acme/core", `,"changes":{"repository":{"name":{"from":"api"}}}`)
	if _, msg := ghEvent(t, h, secret, "repository", body); !strings.Contains(msg, "already lists") {
		t.Fatalf("taken: %s", msg)
	}
	w, ok := getWork(workID("repo", "acme/api"))
	if !ok || w.Status != "needs_attention" || w.Reason != "repo_taken" {
		t.Fatalf("needs attention: %+v", w)
	}
	if c, _ := repoConfig("acme", "api"); c.GitHubState != "moved" || docText("acme", "api", "rules") != "- r1" {
		t.Fatalf("the old listing: %+v", c)
	}
	if _, msg := ghEvent(t, h, secret, "pull_request", prOpened("acme/api")); !strings.Contains(msg, "ignored") || len(*launched) != 0 {
		t.Fatalf("the old listing still reviews: %s", msg)
	}
	if wr := do(t, h, "DELETE", "/api/repos/acme/core", "", adminTok); wr.Code != 200 {
		t.Fatalf("remove the new one: %d", wr.Code)
	}
	if err := retryRepo(w); err != nil && !errors.Is(err, errLater) {
		t.Fatal(err)
	}
	if c, ok := repoConfig("acme", "core"); !ok || c.GitHubState != "" || docText("acme", "core", "rules") != "- r1" {
		t.Fatalf("after Retry: %+v", c)
	}
	if w, _ := getWork(workID("repo", "acme/api")); w.Status != "done" {
		t.Fatalf("still a problem: %+v", w)
	}
}

// Privatized / publicized: recorded, and the cross-repo privacy check uses the new visibility at once, for a linked
// repository that isn't listed too.
func TestRepoVisibility(t *testing.T) {
	h, secret, _ := hookEnv(t)
	repoMetas.Store("acme/web", metaSeen{repoMeta{SizeKB: 10}, time.Now()})
	t.Cleanup(func() { repoMetas.Delete("acme/web") })
	if len(relatedForAudience(false, []Related{{Repo: "acme/web"}}, func(string) {})) != 1 {
		t.Fatal("a public repository is left out")
	}
	if _, msg := ghEvent(t, h, secret, "repository", repoEv("privatized", "acme/web", "")); !strings.Contains(msg, "not listed") {
		t.Fatalf("unlisted: %s", msg)
	}
	if len(relatedForAudience(false, []Related{{Repo: "acme/web"}}, func(string) {})) != 0 {
		t.Fatal("a repository made private is still read into a public pull request's review")
	}
	if _, msg := ghEvent(t, h, secret, "repository", repoEv("privatized", "acme/api", "")); !strings.Contains(msg, "private now") {
		t.Fatalf("privatized: %s", msg)
	}
	if c, _ := repoConfig("acme", "api"); c.Visibility != "private" || auditCount("repository.privatized") != 1 {
		t.Fatalf("not recorded: %+v", c)
	}
	if _, msg := ghEvent(t, h, secret, "repository", repoEv("privatized", "acme/api", "")); !strings.Contains(msg, "already") || auditCount("repository.privatized") != 1 {
		t.Fatalf("redelivery: %s", msg)
	}
	ghEvent(t, h, secret, "repository", repoEv("publicized", "acme/api", ""))
	if c, _ := repoConfig("acme", "api"); c.Visibility != "public" {
		t.Fatalf("publicized: %+v", c)
	}
}

// New Apps subscribe to repository events; an existing App that doesn't send one is told how to tick it.
func TestAppMissingEvents(t *testing.T) {
	testHome(t)
	if !slices.Contains(appManifest("p", "https://x", true, false, false)["default_events"].([]string), "repository") {
		t.Fatal("new Apps don't subscribe to repository events")
	}
	if appMissingEvents(nil) != nil {
		t.Fatal("nothing is missing before GitHub says what the App sends")
	}
	useTestApp(t, "prism-bot")
	updateSettings(func(s *Settings) {
		s.GitHubApp.Events = []string{"issue_comment", "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread", "push"}
	})
	if v := githubAppView(getSettings()); !slices.Equal(v.MissingEvents, []string{"Repository"}) {
		t.Fatalf("missing events: %v", v.MissingEvents)
	}
	updateSettings(func(s *Settings) { s.GitHubApp.Events = appEvents })
	if v := githubAppView(getSettings()); len(v.MissingEvents) != 0 {
		t.Fatalf("nothing missing: %v", v.MissingEvents)
	}
}

// pollEnv is a listed repository without a webhook, a stand-in GitHub, and what the poll hands the router.
type pollEnv struct {
	mu     sync.Mutex
	lists  map[string]string // path -> JSON answer
	status int
	header http.Header
	reqs   []string
	routed []ghHook
	msgs   []string
}

func newPollEnv(t *testing.T) (*pollEnv, *pollTestClock) {
	t.Helper()
	testHome(t)
	clock := stubPollClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	useTestApp(t, "prism-bot")
	updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "acme/api", Watch: true, OnDemand: true}} })
	p := &pollEnv{lists: map[string]string{}, status: 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.reqs = append(p.reqs, r.URL.Path+"?"+r.URL.RawQuery)
		for k, v := range p.header {
			w.Header()[k] = v
		}
		if p.status != 200 {
			w.WriteHeader(p.status)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation"}`)
			return
		}
		if b, ok := p.lists[r.URL.Path]; ok {
			fmt.Fprint(w, b)
			return
		}
		fmt.Fprint(w, `[]`)
	}))
	t.Cleanup(srv.Close)
	oldB, oldR, oldL, oldE := ghAPIBase, routePolled, prismLogin, commentEditors
	ghAPIBase = srv.URL + "/"
	prismLogin = func() string { return "prism-bot[bot]" }
	routePolled = func(event string, h ghHook) (int, string) {
		code, msg := routeEvent(event, h, true)
		p.mu.Lock()
		p.routed, p.msgs = append(p.routed, h), append(p.msgs, msg)
		p.mu.Unlock()
		return code, msg
	}
	t.Cleanup(func() {
		ghAPIBase, routePolled, prismLogin, commentEditors = oldB, oldR, oldL, oldE
		clearPause("github")
	})
	return p, clock
}

func (p *pollEnv) take() ([]ghHook, []string, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, m, q := p.routed, p.msgs, p.reqs
	p.routed, p.msgs, p.reqs = nil, nil, nil
	return r, m, q
}

func polledJSON(id int64, login, node, created, updated, url string) map[string]any {
	return map[string]any{"id": id, "node_id": node, "body": "text", "user": map[string]any{"login": login, "type": "User"},
		"created_at": created, "updated_at": updated, "html_url": url}
}

func listJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// Without a webhook, edits come back from since= lists and go through the router as "edited", keyed by updated_at:
// prism's own edits are its own, a person's edit of prism's comment is the person's, and each edit is handed on once.
func TestPollEdits(t *testing.T) {
	p, clock := newPollEnv(t)
	start := clock.now
	if err := pollChanges("acme", "api"); err != nil {
		t.Fatal(err)
	}
	if _, _, reqs := p.take(); len(reqs) != 0 { // the first look only starts the cursor (no pull request followed)
		t.Fatalf("first look asked GitHub: %v", reqs)
	}
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339) }
	pr := "https://github.com/acme/api/pull/9"
	p.lists["/repos/acme/api/issues/comments"] = listJSON([]any{
		polledJSON(1, "maintainer", "IC_1", at(-time.Hour), at(5*time.Minute), pr+"#issuecomment-1"),                                  // a person's edit
		polledJSON(2, "maintainer", "IC_2", at(3*time.Minute), at(3*time.Minute), pr+"#issuecomment-2"),                               // new, never edited
		polledJSON(3, "maintainer", "IC_3", at(-time.Hour), at(5*time.Minute), "https://github.com/acme/api/issues/4#issuecomment-3"), // a plain issue
		polledJSON(4, "prism-bot[bot]", "IC_4", at(-time.Hour), at(6*time.Minute), pr+"#issuecomment-4"),                              // prism's, edited by a person
		polledJSON(5, "prism-bot[bot]", "IC_5", at(-time.Hour), at(7*time.Minute), pr+"#issuecomment-5"),                              // prism's, edited by prism
	})
	rc := polledJSON(6, "dev", "RC_6", at(-time.Hour), at(8*time.Minute), pr+"#discussion_r6")
	rc["pull_request_url"], rc["in_reply_to_id"] = "https://api.github.com/repos/acme/api/pulls/9", 3
	handled := polledJSON(7, "dev", "RC_7", at(-time.Hour), at(9*time.Minute), pr+"#discussion_r7")
	p.lists["/repos/acme/api/pulls/comments"] = listJSON([]any{rc, handled})
	handleOnce(kindReviewComment, "acme/api", "7", at(9*time.Minute)) // the webhook delivered this one already
	commentEditors = func(owner string, ids []string) (map[string]string, error) {
		if owner != "acme" || !slices.Equal(ids, []string{"IC_4", "IC_5"}) {
			t.Errorf("editors asked for %s %v", owner, ids)
		}
		return map[string]string{"IC_4": "maintainer", "IC_5": "prism-bot"}, nil
	}
	clock.set(start.Add(15 * time.Minute))
	if err := pollChanges("acme", "api"); err != nil {
		t.Fatal(err)
	}
	routed, msgs, reqs := p.take()
	if !slices.ContainsFunc(reqs, func(r string) bool {
		return strings.HasPrefix(r, "/repos/acme/api/issues/comments?since="+url.QueryEscape(start.Format(time.RFC3339))+"&sort=updated")
	}) {
		t.Fatalf("since= from the cursor: %v", reqs)
	}
	var got []string
	for i, h := range routed {
		got = append(got, fmt.Sprintf("%s %d %s by %s", h.Action, h.Comment.ID, h.Comment.UpdatedAt, h.Sender.Login))
		own := strings.Contains(msgs[i], "prism's own change")
		if own != (h.Comment.ID == 5) {
			t.Errorf("comment %d: %s", h.Comment.ID, msgs[i])
		}
	}
	want := []string{"edited 1 " + at(5*time.Minute) + " by maintainer", "edited 4 " + at(6*time.Minute) + " by maintainer",
		"edited 5 " + at(7*time.Minute) + " by prism-bot", "edited 6 " + at(8*time.Minute) + " by dev"}
	if !slices.Equal(got, want) {
		t.Fatalf("routed:\n%v\nwant\n%v", got, want)
	}
	if routed[3].PullRequest == nil || routed[3].PullRequest.Number != 9 || routed[3].Comment.InReplyTo != 3 || routed[0].Issue == nil || routed[0].Issue.Number != 9 {
		t.Fatalf("payload: %+v %+v", routed[3].PullRequest, routed[0].Issue)
	}
	// the next look: the cursor moved, the same edits aren't handed on again
	clock.set(start.Add(30 * time.Minute))
	if err := pollChanges("acme", "api"); err != nil {
		t.Fatal(err)
	}
	if routed, _, _ := p.take(); len(routed) != 0 {
		t.Fatalf("handed on twice: %d", len(routed))
	}
}

// Without a webhook, a comment gone from a followed pull request's list goes through the router as "deleted", with no
// sender (a person, never prism); once.
func TestPollDeletions(t *testing.T) {
	p, clock := newPollEnv(t)
	putReview(t, &Review{ID: "pd1", Status: "done", CreatedAt: time.Now().UTC().Format(time.RFC3339), Submitted: &Submitted{URL: "u"}, PR: PRInfo{Owner: "acme", Repo: "api", Number: 9}})
	at := clock.now.Format(time.RFC3339)
	issue := []any{polledJSON(10, "maintainer", "", at, at, ""), polledJSON(11, "prism-bot[bot]", "", at, at, "")}
	reply := polledJSON(12, "maintainer", "", at, at, "")
	reply["in_reply_to_id"] = 3
	p.lists["/repos/acme/api/issues/9/comments"] = listJSON(issue)
	p.lists["/repos/acme/api/pulls/9/comments"] = listJSON([]any{reply})
	if err := pollChanges("acme", "api"); err != nil {
		t.Fatal(err)
	}
	if routed, _, _ := p.take(); len(routed) != 0 {
		t.Fatalf("the first list is what prism knows, not deletions: %d", len(routed))
	}
	p.lists["/repos/acme/api/issues/9/comments"] = listJSON(issue[:1])
	p.lists["/repos/acme/api/pulls/9/comments"] = `[]`
	clock.set(clock.now.Add(15 * time.Minute))
	if err := pollChanges("acme", "api"); err != nil {
		t.Fatal(err)
	}
	routed, msgs, _ := p.take()
	slices.SortFunc(routed, func(a, b ghHook) int { return int(a.Comment.ID - b.Comment.ID) })
	if len(routed) != 2 || routed[0].Comment.ID != 11 || routed[1].Comment.ID != 12 {
		t.Fatalf("deleted: %+v", routed)
	}
	for i, h := range routed {
		if h.Action != "deleted" || h.Sender.Login != "" || strings.Contains(msgs[i], "prism's own change") {
			t.Errorf("deletion %d: %s by %q: %s", h.Comment.ID, h.Action, h.Sender.Login, msgs[i])
		}
	}
	if routed[0].Comment.User.Login != "prism-bot[bot]" || routed[0].Issue == nil || routed[0].Issue.Number != 9 || routed[1].Comment.InReplyTo != 3 || routed[1].PullRequest == nil {
		t.Fatalf("what a deletion carries: %+v / %+v", routed[0].Comment, routed[1].Comment)
	}
	clock.set(clock.now.Add(15 * time.Minute))
	pollChanges("acme", "api")
	if routed, _, _ := p.take(); len(routed) != 0 {
		t.Fatalf("handed on twice: %d", len(routed))
	}
}

// A failure from GitHub goes through recovery.go: retried by the policy, a rate limit pauses every poll; the cursor
// stays so nothing is skipped.
func TestPollChangesFailure(t *testing.T) {
	p, clock := newPollEnv(t)
	pollChangesOf("acme", "api") // starts the cursor
	cur, _ := changeCursor("acme/api")
	clock.set(clock.now.Add(15 * time.Minute))
	p.status = 502
	pollChangesOf("acme", "api")
	w, ok := getWork(workID("poll", "acme/api"))
	if !ok || w.Status != "retrying" || w.Reason != "server" || w.Link != "#/repos/acme/api" {
		t.Fatalf("a server error: %+v", w)
	}
	if now, _ := changeCursor("acme/api"); !now.Equal(cur) {
		t.Fatal("the cursor moved past a failed read")
	}
	p.status = 403
	p.header = http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Reset": {fmt.Sprint(clock.now.Add(20 * time.Minute).Unix())}, "X-Ratelimit-Resource": {"core"}}
	pollChangesOf("acme", "api")
	if w, _ := getWork(workID("poll", "acme/api")); w.Status != "paused" || w.Reason != "github_limit" {
		t.Fatalf("a rate limit: %+v", w)
	}
	if paused, _ := pollPaused(); !paused {
		t.Fatal("the rate limit doesn't pause the polls")
	}
	p.take()
	pollChanges("acme", "api")
	if _, _, reqs := p.take(); len(reqs) != 0 {
		t.Fatalf("asked GitHub while paused: %v", reqs)
	}
	// the limit lifts: the retry reads from the same cursor
	clock.set(clock.now.Add(21 * time.Minute))
	clearPause("github")
	resetRate()
	p.status, p.header = 200, nil
	w, _ = getWork(workID("poll", "acme/api"))
	if err := retryPoll(w); err != nil {
		t.Fatal(err)
	}
	if _, _, reqs := p.take(); len(reqs) == 0 || !strings.Contains(reqs[0], url.QueryEscape(cur.UTC().Format(time.RFC3339))) {
		t.Fatalf("the retry didn't read from the cursor: %v", reqs)
	}
}
