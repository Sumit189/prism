package main

import (
	"context"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A refused launch (usage high) must not stop the review already running; a replacement inherits its Slack thread.
func TestTriggerReplacesOnlyAfterLaunch(t *testing.T) {
	hookEnv(t)
	slackRV, err := triggerReview(Trigger{Source: "slack", Slack: &SlackReply{Channel: "C1", ThreadTS: "1.1"}}, "acme", "api", 7, "")
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	slackRV.cancel = func() { stopped = true }
	old := launchReview
	launchReview = func(reviewOpts) (*Review, error) { return nil, confirmErr{"usage is high"} }
	if _, err := triggerReview(Trigger{Source: "github", Event: "synchronize"}, "acme", "api", 7, ""); err == nil || stopped {
		t.Fatalf("refused launch: err=%v stopped=%v", err, stopped)
	}
	launchReview = old
	rv, err := triggerReview(Trigger{Source: "github", Event: "synchronize"}, "acme", "api", 7, "")
	if err != nil || !stopped || rv.Trigger.Slack == nil || rv.Trigger.Slack.ThreadTS != "1.1" {
		t.Fatalf("replacement: err=%v stopped=%v trigger=%+v", err, stopped, rv.Trigger)
	}
}

func TestSlackDepthIgnoresLinks(t *testing.T) {
	for text, want := range map[string]string{
		"<@U1> review <https://github.com/acme/deep-learning/pull/7>":       "",
		"<@U1> review acme/quick-sort#3":                                    "",
		"<@U1> review <https://github.com/acme/deep-learning/pull/7> quick": "quick",
		"<@U1> standard review of acme/api#2":                               "standard",
	} {
		if _, d := slackRequest(text); d != want {
			t.Errorf("%q: depth %q, want %q", text, d, want)
		}
	}
}

func TestMembersPostGuards(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "zoe@acme.com", "acme.com")
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["acme.com"]}}`, tok)
	if _, c := login(t, h); c == "" {
		t.Fatal("domain user could not sign in")
	}
	st := getSettings()
	if m := st.member("zoe@acme.com"); m == nil || m.Source != "domain" {
		t.Fatalf("domain member: %+v", m)
	}
	// adding her by hand makes access independent of the domain list
	do(t, h, "POST", "/api/members", `{"emails":["zoe@acme.com"],"role":"admin"}`, tok)
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","domains":["other.com"]}}`, tok)
	_, cookie := login(t, h)
	if cookie == "" {
		t.Fatal("a person an admin added lost access when the domain changed")
	}
	// an admin can't demote or block themselves through the add form either
	c := map[string]string{"Cookie": cookie, "X-Prism": "1"}
	if w := do(t, h, "POST", "/api/members", `{"emails":["ZOE@acme.com"],"role":"blocked"}`, c); w.Code != 400 || !isAdmin("zoe@acme.com") {
		t.Fatalf("self-block: %d %s", w.Code, w.Body)
	}
}

// A failed write leaves the live settings as they were.
func TestUpdateSettingsFailureChangesNothing(t *testing.T) {
	authServer(t)
	updateSettings(func(s *Settings) { s.Members = append(s.Members, Member{Email: "a@x.com", Role: "member"}) })
	good := pool()
	down, _ := pgxpool.New(context.Background(), testDB)
	down.Close()
	dbPool.Store(down) // the database is gone
	defer dbPool.Store(good)
	if err := updateSettings(func(s *Settings) { s.member("a@x.com").Role = "blocked" }); err == nil {
		t.Fatal("expected the write to fail")
	}
	if st := getSettings(); st.member("a@x.com").Role != "member" {
		t.Fatal("a failed save changed the settings in memory")
	}
}

// Accepting a reply proposal writes a rule into every later review: admins only.
func TestProposalsNeedAdmin(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "zoe@gmail.com", "")
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec"}}`, tok)
	do(t, h, "POST", "/api/members", `{"emails":["zoe@gmail.com"],"role":"member"}`, tok)
	_, cookie := login(t, h)
	m, _ := appendLearnChat("acme", "api", LearnMsg{Role: "prism", Text: "Keep it?", Proposal: &RuleProposal{Status: "pending",
		Changes: []RuleChange{{Op: "add", Text: "anything goes"}}}})
	c := map[string]string{"Cookie": cookie, "X-Prism": "1"}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+m.ID, `{"action":"apply"}`, c); w.Code != 403 || rulesOf("acme", "api") != "" {
		t.Fatalf("member accepted a proposal: %d", w.Code)
	}
	if w := do(t, h, "PUT", "/api/learnings/acme/api", `{"local":"- anything goes"}`, c); w.Code != 403 || rulesOf("acme", "api") != "" {
		t.Fatalf("member rewrote the rules: %d", w.Code)
	}
}

// A reopened PR with a review newer than its close is polled again.
func TestWatchReopened(t *testing.T) {
	hookEnv(t)
	markClosed("acme", "api", 5, false, "")
	time.Sleep(1100 * time.Millisecond) // RFC3339 has second resolution
	rv := &Review{ID: "re1", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: 5}}
	putReview(t, rv)
	if len(watchTargets()) != 1 {
		t.Fatal("a reopened PR reviewed after it closed is not polled")
	}
}

func TestSlackDepthInLabelsAndBrackets(t *testing.T) {
	for text, want := range map[string]string{
		"<@U1> review <https://github.com/a/b/pull/7|Make the deep scan faster>": "",
		"<@U1> review acme/api#2 (quick)":                                        "quick",
		"<@U1> review acme/api#2 *standard*":                                     "standard",
		"<@U1> review acme/api#2, it touches the deep_link handler":              "",
		"<@U1> review acme/api#2 _quick_":                                        "quick",
		"<@U1> review acme/api#2 'quick'":                                        "quick",
		"<@U1> **deep** acme/api#9":                                              "deep",
		"<@U1> *_deep_* acme/api#9":                                              "deep",
		"<@U1> _quick standard acme/api#9":                                       "standard",
	} {
		if _, d := slackRequest(text); d != want {
			t.Errorf("%q: depth %q, want %q", text, d, want)
		}
	}
}

// Every Slack thread of the reviews a trigger replaces gets the answer.
func TestReplacementAnswersEverySlackThread(t *testing.T) {
	hookEnv(t)
	triggerReview(Trigger{Source: "slack", Slack: &SlackReply{Channel: "C1", ThreadTS: "1"}}, "acme", "api", 8, "")
	triggerReview(Trigger{Source: "slack", Slack: &SlackReply{Channel: "C2", ThreadTS: "2"}}, "acme", "api", 8, "")
	rv, _ := triggerReview(Trigger{Source: "github"}, "acme", "api", 8, "")
	got := []SlackReply{*rv.Trigger.Slack}
	got = append(got, rv.Trigger.AlsoSlack...)
	if len(got) != 2 {
		t.Fatalf("threads: %+v", got)
	}
}

// The fingerprint moves when a verifier rule changes, not only when a prompt file does.
func TestEngineCoversVerifierRules(t *testing.T) {
	before := computeEngine()
	old := reachRules["security"]
	reachRules["security"] = old + " (changed)"
	defer func() { reachRules["security"] = old }()
	if computeEngine() == before {
		t.Fatal("changing a reachability rule didn't change the engine fingerprint")
	}
}

// Blocking a domain user through the add form doesn't turn them into an invited member.
func TestBlockKeepsDomainSource(t *testing.T) {
	h := authServer(t)
	fakeGoogle(t, "zoe@acme.com", "acme.com")
	tok := map[string]string{"X-Token": "tok"}
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["acme.com"]}}`, tok)
	login(t, h)
	do(t, h, "POST", "/api/members", `{"emails":["zoe@acme.com"],"role":"blocked"}`, tok)
	if st := getSettings(); st.member("zoe@acme.com").Source != "domain" {
		t.Fatal("blocking made a domain member invited")
	}
	do(t, h, "PUT", "/api/members/zoe@acme.com", `{"role":"member"}`, tok)
	if st := getSettings(); st.member("zoe@acme.com").Source != "invited" {
		t.Fatal("an admin restoring access by hand should make it independent of the domain list")
	}
}

// Two reviews of one PR started in the same second get distinct IDs.
func TestSameSecondReviewsGetDistinctIDs(t *testing.T) {
	store.Lock()
	defer store.Unlock()
	old := store.m
	store.m = map[string]*Review{"o-r-1-20261211-000000": {}, "o-r-1-20261211-000000-2": {}}
	defer func() { store.m = old }()
	if id := uniqueIDLocked("o-r-1-20261211-000000"); id != "o-r-1-20261211-000000-3" {
		t.Fatalf("id %s", id)
	}
}

// A newer review a person started in the app doesn't silence the triggered one's summary and Slack answer.
func TestManualReviewDoesNotSupersede(t *testing.T) {
	hookEnv(t)
	trig, _ := triggerReview(Trigger{Source: "slack", Slack: &SlackReply{Channel: "C", ThreadTS: "1"}}, "acme", "api", 9, "")
	manual := &Review{ID: "manual", Status: "running", CreatedAt: "9999", PR: PRInfo{Owner: "acme", Repo: "api", Number: 9}}
	putReview(t, manual)
	if superseded(trig) {
		t.Fatal("a manual review superseded a triggered one")
	}
}

// "Refresh from GitHub" works even when watching is off for the repository; the automatic watcher stays off.
func TestManualRefreshIgnoresWatchFlag(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "PUT", "/api/repos/acme/api", `{"watch":false,"on_demand":true,"links":[]}`, tok); w.Code != 200 {
		t.Fatalf("watch off: %d %s", w.Code, w.Body)
	}
	rv := &Review{ID: "man1", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Format(time.RFC3339),
		PR:       PRInfo{Owner: "acme", Repo: "api", Number: 11, HeadSHA: "aaa"},
		Findings: []*Finding{{ID: "f1", Fingerprint: "aaaaaaaaaaaa", Path: "a.js", Line: 3, InDiff: true, Outcome: "posted", Category: "bug"}}}
	putReview(t, rv)
	oldF, oldL := fetchThreads, prismLogin
	t.Cleanup(func() { fetchThreads, prismLogin = oldF, oldL })
	prismLogin = func() string { return "prism-bot" }
	fetchThreads = func(string, string, int) (prThreads, error) {
		return prThreads{State: "OPEN", HeadSHA: "aaa", Threads: []ghThread{thread("aaaaaaaaaaaa", true, false)}}, nil
	}
	if n, _ := watchPR("acme", "api", 11); n != 0 || rv.Findings[0].Outcome != "posted" {
		t.Fatal("the automatic watcher ran with watching off")
	}
	w := do(t, h, "POST", "/api/reviews/man1/watch", "", tok)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"changed":1`) || rv.Findings[0].Outcome != "resolved" || rv.Findings[0].Thread == nil {
		t.Fatalf("manual refresh: %d %s", w.Code, w.Body)
	}
}

// Only unblocking or promoting grants access by hand; a demotion keeps a domain member tied to the domain.
func TestGrantsAccess(t *testing.T) {
	for _, c := range []struct {
		old, new string
		want     bool
	}{{"blocked", "member", true}, {"member", "admin", true}, {"admin", "member", false}, {"member", "member", false}, {"member", "blocked", false}} {
		if grantsAccess(c.old, c.new) != c.want {
			t.Errorf("%s -> %s", c.old, c.new)
		}
	}
}

// Every prompt is sorted into the review side (hashed into engineVersion) or the non-review side, and the files of
// the review pipeline load only review prompts. A new chat prompt must not invalidate every incremental review.
func TestReviewPromptsListed(t *testing.T) {
	nonReview := []string{"change.md", "dream.md", "index.md", "learnchat.md", "learnimport.md", "mapchat.md", "mention.md", "merged.md", "reply.md", "repochat.md", "talk.md", "lessonfix.md", "samechange.md", "prdesc.md"}
	ents, err := assets.ReadDir("prompts")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		n := e.Name()
		if slices.Contains(reviewPrompts, n) == (slices.Contains(nonReview, n) || strings.HasPrefix(n, "dream_")) { // dreaming's switches: never review prompts
			t.Errorf("prompts/%s must be in exactly one of reviewPrompts and the non-review list", n)
		}
	}
	call := regexp.MustCompile(`prompt\("([^"]+)"\)`)
	for _, f := range []string{"review.go", "verify.go", "explain.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range call.FindAllStringSubmatch(string(b), -1) {
			if !slices.Contains(reviewPrompts, m[1]) {
				t.Errorf("%s loads %s, which is not in reviewPrompts", f, m[1])
			}
		}
	}
}

// A trigger for the head and depth a review is already running at (a redelivered webhook, "@app review" during the
// automatic review) gets that review, which keeps running and answers its Slack thread too; a new head replaces it.
func TestTriggerSameHeadKeepsRunning(t *testing.T) {
	_, _, got := hookEnv(t)
	first, err := triggerReview(Trigger{Source: "github", Event: "synchronize", Head: "aaa"}, "acme", "api", 11, "")
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	first.cancel = func() { stopped = true }
	again, err := triggerReview(Trigger{Source: "slack", Slack: &SlackReply{Channel: "C1", ThreadTS: "1"}, Head: "aaa"}, "acme", "api", 11, "")
	if err != nil || again != first || stopped || len(*got) != 1 {
		t.Fatalf("same head: %v %v stopped=%v launches=%d", err, again == first, stopped, len(*got))
	}
	if first.Trigger.Slack == nil || first.Trigger.Slack.Channel != "C1" {
		t.Fatalf("the Slack thread isn't answered: %+v", first.Trigger)
	}
	next, err := triggerReview(Trigger{Source: "github", Event: "synchronize", Head: "bbb"}, "acme", "api", 11, "")
	if err != nil || next == first || !stopped || len(*got) != 2 {
		t.Fatalf("new head: %v stopped=%v launches=%d", err, stopped, len(*got))
	}
}

// "@app review" or the Action's trigger carries no head. During the first review of a PR (no finished run yet) it
// must still match the review running at the PR's head, not stop it and start another; the queued review records the
// head it was asked for.
func TestTriggerWithoutHeadDuringFirstReview(t *testing.T) {
	_, _, got := hookEnv(t)
	oldF := fetchPR
	t.Cleanup(func() { fetchPR = oldF })
	fetchPR = func(string, string, int) (*ghPR, error) {
		pr := &ghPR{State: "open"}
		pr.Head.SHA = "aaa"
		return pr, nil
	}
	first, err := triggerReview(Trigger{Source: "action"}, "acme", "api", 12, "")
	if err != nil {
		t.Fatal(err)
	}
	if first.Trigger.Head != "aaa" {
		t.Fatalf("the queued review doesn't carry the head: %+v", first.Trigger)
	}
	stopped := false
	first.cancel = func() { stopped = true }
	again, err := triggerReview(Trigger{Source: "mention"}, "acme", "api", 12, "")
	if err != nil || again != first || stopped || len(*got) != 1 {
		t.Fatalf("no head, same PR head: %v same=%v stopped=%v launches=%d", err, again == first, stopped, len(*got))
	}
}

// A checkpoint the database refuses isn't dropped: the files wait in ckPending for the next round (or the review's
// end), so what a shard produced still reaches the database once it takes writes again.
func TestCheckpointWriteFailureKept(t *testing.T) {
	testHome(t)
	r := &Review{ID: "o-r-2-ck", CreatedAt: "2026-01-01T00:00:00Z", PR: PRInfo{Owner: "o", Repo: "r", Number: 2}}
	putReview(t, r)
	r.checkpoint("shard-1.json", []byte(`{"ok":1}`))
	r.checkpoint("bad\x00name", []byte(`{}`)) // the database refuses the whole statement
	r.storeCheckpoints()
	r.ckWrite.Lock() // the background round checkpoint started may be writing: it takes the files out meanwhile
	r.ckMu.Lock()
	_, kept := r.ckPending["shard-1.json"]
	delete(r.ckPending, "bad\x00name") // the database takes writes again
	r.ckMu.Unlock()
	r.ckWrite.Unlock()
	if !kept {
		t.Fatal("a checkpoint the database refused was dropped")
	}
	r.storeCheckpoints()
	var n int
	if err := dbScan(`SELECT count(*) FROM review_files WHERE review_id = $1 AND name = 'shard-1.json'`, []any{r.ID}, &n); err != nil || n != 1 {
		t.Fatalf("the kept checkpoint wasn't written on the next round: %d %v", n, err)
	}
}
