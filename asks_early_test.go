package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// earlyEnv is askEnv with pull request #7 open and prism answering replies in its threads: a stub model, and GitHub's
// threads as the stand-in has them.
type earlyEnv struct {
	*askTestEnv
	t        *testing.T
	rv       *Review
	answer   string // the model's answer to a reply (JSON)
	fix      string // the model's reading of an answer to the question (JSON)
	runs     int    // replies the model read
	fixes    int
	resolved []string
	edited   map[int64]string // comment id -> lastEditedAt
	gone     map[int64]bool
	isRes    bool
	resBy    string // who resolved it; "" for prism
	state    string // the pull request's state on GitHub; "" for OPEN
}

const (
	lessonA    = "Money in billing/ goes through `parseMoney()`; don't flag float math there."
	agreeA     = `{"verdict":"agree","reply":"You're right, @dev: parseMoney rounds first.","lesson":"` + lessonA + `"}`
	protectedA = `{"verdict":"agree","reply":"Right, the gateway checks it.","lesson":"Requests in internal/ carry a checked auth token; don't flag missing auth there."}`
)

func newEarly(t *testing.T) *earlyEnv {
	t.Helper()
	e := &earlyEnv{askTestEnv: askEnv(t), t: t, answer: agreeA, edited: map[int64]string{}, gone: map[int64]bool{}}
	oldHead, oldResolve, oldDeb, oldWatch := prHead, resolveThread, editDebounce, watchHook
	t.Cleanup(func() { prHead, resolveThread, editDebounce, watchHook = oldHead, oldResolve, oldDeb, oldWatch })
	editDebounce = 0
	watchHook = func(string, ghHook) string { return "watching" }
	prHead = func(string, string, int, string) (string, error) { return t.TempDir(), nil }
	resolveThread = func(id string) error { e.resolved = append(e.resolved, id); e.isRes = true; return nil }
	runModel = func(_ context.Context, r ModelRun, out any) error {
		if strings.Contains(r.Prompt, "Earlier you posted a review comment") {
			e.runs++
			return json.Unmarshal([]byte(e.answer), out)
		}
		e.fixes++
		if e.fix == "" {
			return fmt.Errorf("the model isn't expected to read an answer")
		}
		return json.Unmarshal([]byte(e.fix), out)
	}
	fetchThreads = func(string, string, int) (prThreads, error) {
		e.gh.mu.Lock()
		defer e.gh.mu.Unlock()
		th := ghThread{ID: "TA", IsResolved: e.isRes}
		if e.isRes { // by prism
			th.ResolvedBy = &struct {
				Login string `json:"login"`
			}{cmp.Or(e.resBy, "prism-bot")}
		}
		first := ghThreadComment{DatabaseID: topA, URL: "https://github.com/acme/api/pull/7#discussion_r100", Body: "A finding.\n\n<!-- prism:fp=" + fpA + " sev=low cat=bug conf=0.90 -->"}
		first.Author.Login = "prism-bot"
		th.Comments.Nodes = []ghThreadComment{first}
		for _, c := range e.gh.review {
			if c.InReplyTo != topA || e.gone[c.ID] {
				continue
			}
			x := ghThreadComment{DatabaseID: c.ID, Body: c.Body, URL: c.HTMLURL, CreatedAt: c.CreatedAt, EditedAt: e.edited[c.ID]}
			x.Author.Login = c.User.Login
			th.Comments.Nodes = append(th.Comments.Nodes, x)
		}
		return prThreads{State: cmp.Or(e.state, "OPEN"), HeadSHA: "h1", Base: "main", Threads: []ghThread{th}}, nil
	}
	e.rv = &Review{ID: "early1", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "api", Number: 7, Author: "author", Title: "Billing fixes", HeadSHA: "h1"},
		Findings: []*Finding{{ID: "f1", Fingerprint: fpA, Category: "bug", Severity: "low", Title: "Float math", Path: "billing/a.go", Line: 3, Outcome: "disputed",
			Thread: &ThreadInfo{Comment: topA, Node: "TA"}}}}
	putReview(t, e.rv)
	prStateNow("acme", "api", 7, "open", "main", time.Time{})
	return e
}

func (e *earlyEnv) job() error {
	return runThreadJob(threadJob{Me: "prism-bot", Review: "early1", FP: fpA, Kind: "reply", Owner: "acme", Name: "api", Num: 7, Head: "h1"})
}

// ask has dev reply and prism answer, and returns the question made with it.
func (e *earlyEnv) ask() *lessonAsk {
	e.t.Helper()
	e.gh.say(topA, "dev", "MEMBER", "parseMoney rounds before this.")
	if err := e.job(); err != nil {
		e.t.Fatal(err)
	}
	as := asksOf(e.t)
	if len(as) != 1 || as[0].State != askAsking || as[0].CommentID == 0 {
		e.t.Fatalf("not asked in the reply: %+v", as)
	}
	return as[0]
}

func (e *earlyEnv) one() *lessonAsk {
	e.t.Helper()
	as := asksOf(e.t)
	if len(as) != 1 {
		e.t.Fatalf("%d asks, want 1", len(as))
	}
	return as[0]
}

func (e *earlyEnv) learned() string {
	e.rv.mu.Lock()
	defer e.rv.mu.Unlock()
	return e.rv.Findings[0].Talk.Learned
}

func (e *earlyEnv) merge(base string) { prStateNow("acme", "api", 7, "merged", base, time.Time{}) }

// hook sends a review comment as GitHub's webhook does.
func (e *earlyEnv) hook(action string, c askGHComment, sender string) (int, string) {
	e.t.Helper()
	if action == "deleted" {
		e.gone[c.ID] = true
	}
	b, _ := json.Marshal(map[string]any{"action": action, "repository": map[string]any{"full_name": "acme/api"},
		"pull_request": map[string]any{"number": 7, "state": "open", "head": map[string]any{"sha": "h1"}, "base": map[string]any{"ref": "main"}},
		"sender":       map[string]any{"login": sender, "type": "User"},
		"comment": map[string]any{"id": c.ID, "in_reply_to_id": c.InReplyTo, "body": c.Body, "html_url": c.HTMLURL, "author_association": c.Association,
			"user": c.User, "created_at": c.CreatedAt, "updated_at": c.at()}})
	return ghEvent(e.t, e.h, e.secret, "pull_request_review_comment", string(b))
}

// reply says something in the thread and delivers its webhook.
func (e *earlyEnv) reply(login, assoc, body string) (askGHComment, string) {
	e.t.Helper()
	c := e.gh.say(topA, login, assoc, body)
	_, msg := e.hook("created", c, login)
	return c, msg
}

func (e *earlyEnv) edit(c askGHComment, body string) askGHComment {
	e.gh.mu.Lock()
	c.Body, c.UpdatedAt = body, e.gh.tick()
	for i := range e.gh.review {
		if e.gh.review[i].ID == c.ID {
			e.gh.review[i] = c
		}
	}
	e.edited[c.ID] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	e.gh.mu.Unlock()
	return c
}

func wantIn(t *testing.T, what, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, body)
		}
	}
}

// 1. The question is in prism's answer: one comment, with the lesson and the ways to answer by the App's own name; the
// thread is resolved as before. A second run of the job, or the merge, never asks again.
func TestEarlyAskInReply(t *testing.T) {
	e := newEarly(t)
	useTestApp(t, "acme-reviewer") // the App's name comes from the settings
	a := e.ask()
	if p := e.gh.posted(); strings.Join(p, ",") != "reply:100" {
		t.Fatalf("one comment: %v", p)
	}
	b := e.gh.body(a.CommentID)
	wantIn(t, "prism's reply", b, "parseMoney rounds first.\n\n**Remember this for future reviews?**\n\n> Money in billing/ goes through `parseMoney()`",
		"👍 yes · 👎 no · reply with a correction, or `@acme-reviewer keep` / `@acme-reviewer drop`", "People who can write to this repository and this pull request’s reviewers can answer",
		"once this pull request merges into `main`", "within 7 days after the merge, an admin decides", "prism:reply fp="+fpA, askMarker(a.Key))
	if strings.Contains(b, "prism-bot") || len(triggerSpans(proseOf(b))) != 0 || !hasOwnMarker(b) {
		t.Errorf("a hard-coded name, or it calls prism:\n%s", b)
	}
	if strings.Join(e.resolved, ",") != "TA" || e.learned() != "asked" || a.TopID != topA || a.DueAt != "" {
		t.Fatalf("resolved %v, learned %s, %+v", e.resolved, e.learned(), a)
	}
	if s, _ := heldStatus(t, a.HeldID); s != "held" || rulesOf("acme", "api") != "" {
		t.Fatalf("held: %s", s)
	}
	e.isRes = false
	if err := e.job(); err != nil || e.runs != 1 || len(e.gh.posted()) != 1 {
		t.Fatalf("answered again: %v, %d runs, %v", err, e.runs, e.gh.posted())
	}
	e.merge("main")
	e.merge("main")
	askPass()
	if p := e.gh.posted(); len(p) != 1 {
		t.Fatalf("a second question at the merge: %v", p)
	}
}

// 1. Restarts: a job that stopped after its post, or whose post failed, ends with the same answer, without the model
// and without a second comment.
func TestEarlyAskSurvivesRestart(t *testing.T) {
	for _, c := range []struct {
		name  string
		stop  func(e *earlyEnv, a *lessonAsk)
		posts int
		isRes bool // the thread was still resolved by prism at the restart
	}{
		{"posted, the question's row not written", func(e *earlyEnv, a *lessonAsk) {
			a.State, a.CommentID, a.URL, a.Events = askPosting, 0, "", nil
			saveAsk(a)
		}, 1, false},
		{"posted, the conversation not saved", func(e *earlyEnv, a *lessonAsk) {}, 1, false},
		{"posted and resolved, the conversation not saved", func(e *earlyEnv, a *lessonAsk) {}, 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEarly(t)
			a := e.ask()
			c.stop(e, e.one())
			postedIDs.reset()
			e.rv.mu.Lock()
			e.rv.Findings[0].Talk = nil
			e.rv.mu.Unlock()
			e.isRes = c.isRes
			if err := e.job(); err != nil {
				t.Fatal(err)
			}
			got := e.one()
			if len(e.gh.posted()) != c.posts || e.runs != 1 || got.State != askAsking || got.CommentID != a.CommentID || e.learned() != "asked" {
				t.Fatalf("posts %v, runs %d, %s %d, learned %s", e.gh.posted(), e.runs, got.State, got.CommentID, e.learned())
			}
		})
	}
	t.Run("the post failed", func(t *testing.T) {
		e := newEarly(t)
		e.gh.say(topA, "dev", "MEMBER", "parseMoney rounds before this.")
		e.gh.postErr = 502
		if err := e.job(); err == nil {
			t.Fatal("a failed post wasn't a failure")
		}
		askPass() // the pass never posts it: the job that answers does
		e.gh.postErr = 0
		if err := e.job(); err != nil || e.runs != 1 || len(e.gh.posted()) != 1 || e.one().State != askAsking {
			t.Fatalf("again: %v, %d runs, %v", err, e.runs, e.gh.posted())
		}
	})
	t.Run("GitHub's answer to the post was lost", func(t *testing.T) {
		e := newEarly(t)
		e.gh.say(topA, "dev", "MEMBER", "parseMoney rounds before this.")
		e.gh.lost = true
		if err := e.job(); err != nil {
			t.Fatal(err)
		}
		askPass()
		if a := e.one(); a.State != askAsking || a.CommentID == 0 || len(e.gh.posted()) != 1 || e.learned() != "asked" || a.DueAt != "" {
			t.Fatalf("not found by its marker: %+v %v", a, e.gh.posted())
		}
	})
}

// 3. A 👍 before the merge: confirmed, in no review until the pull request merges into the main branch, then a rule with
// no second question. The page and the conversation say so on the way.
func TestEarlyConfirmedThenMerged(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	tok := map[string]string{"X-Token": "tok"}
	item := func() learnedItem {
		var d prLearned
		json.Unmarshal(do(t, e.h, "GET", "/api/learned/acme/api/7", "", tok).Body.Bytes(), &d)
		if len(d.Items) != 1 {
			t.Fatalf("items: %+v", d.Items)
		}
		return d.Items[0]
	}
	if it := item(); it.Outcome != "asked" || !it.Waits {
		t.Fatalf("asked: %+v", it)
	}
	e.gh.react(a.CommentID, "prism-bot", "+1") // prism's own never counts
	askPass()
	if e.one().State != askAsking {
		t.Fatal("prism confirmed its own lesson")
	}
	e.gh.react(a.CommentID, "maint", "+1")
	askPass()
	got := e.one()
	if got.State != askWaiting || got.DecidedBy != "maint" || got.Learned != "" || e.learned() != "confirmed" {
		t.Fatalf("confirmed: %+v (%s)", got, e.learned())
	}
	if s, _ := heldStatus(t, a.HeldID); s != "held" || rulesOf("acme", "api") != "" {
		t.Fatalf("used before the merge: %s %q", s, rulesOf("acme", "api"))
	}
	wantIn(t, "the comment", e.gh.body(a.CommentID), "parseMoney rounds first.", "**Yes:** confirmed by maint.", "once this pull request merges into `main`")
	if it := item(); it.Outcome != "confirmed" || !it.Waits || !strings.Contains(it.Why, "maint") {
		t.Fatalf("confirmed: %+v", it)
	}
	var v struct {
		Open []struct {
			State       string `json:"state"`
			BeforeMerge bool   `json:"before_merge"`
		} `json:"open"`
	}
	json.Unmarshal(do(t, e.h, "GET", "/api/learnings/acme/api/asks", "", tok).Body.Bytes(), &v)
	if len(v.Open) != 1 || !v.Open[0].BeforeMerge || v.Open[0].State != askWaiting {
		t.Fatalf("the Learnings page: %+v", v.Open)
	}
	// still read, for a 👎 (TestEarlyLateNo), with conditional requests
	askPass() // prism's edit of the comment
	n := e.gh.reads
	askPass()
	if e.gh.reads != n {
		t.Fatal("a confirmed question is read in full again")
	}
	e.merge("main")
	got = e.one()
	if got.State != askConfirmed || got.Learned != "rule" || e.learned() != "rule" || len(e.gh.posted()) != 1 {
		t.Fatalf("after the merge: %+v %s %v", got, e.learned(), e.gh.posted())
	}
	wantIn(t, "rules", rulesOf("acme", "api"), "parseMoney()", "confirmed on GitHub by maint")
	wantIn(t, "the comment", e.gh.body(a.CommentID), "**Kept:** confirmed by maint")
}

// 3. Closed without merging, or merged elsewhere: dropped, confirmed or not. Reopened: back with its answer, and used
// once it does merge. A lesson people said no to stays dropped through both.
func TestEarlyClosedAndReopened(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	e.reply("maint", "MEMBER", "@prism-bot keep")
	if e.one().State != askWaiting {
		t.Fatalf("not confirmed: %+v", e.one())
	}
	prStateNow("acme", "api", 7, "closed", "main", time.Time{})
	got := e.one()
	if s, n := heldStatus(t, a.HeldID); got.State != askRejected || got.Outcome != "closed" || s != "dropped" || !strings.Contains(n, "closed without merging") || e.learned() != "dropped" {
		t.Fatalf("closed: %+v %s %s", got, s, n)
	}
	wantIn(t, "the comment", e.gh.body(a.CommentID), "**Not learned:** it was closed without merging.")
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, e.h, "POST", fmt.Sprintf("/api/learnings/acme/api/asks/%d", a.ID), `{"action":"keep"}`, tok); w.Code != 409 {
		t.Fatalf("kept a lesson of a pull request that never merged: %d", w.Code)
	}
	prStateNow("acme", "api", 7, "open", "main", time.Time{})
	if got = e.one(); got.State != askWaiting || got.DecidedBy != "maint" || got.Was != nil || e.learned() != "confirmed" {
		t.Fatalf("reopened: %+v", got)
	}
	e.merge("main")
	if e.one().State != askConfirmed || !strings.Contains(rulesOf("acme", "api"), "parseMoney") {
		t.Fatalf("merged after a reopen: %+v", e.one())
	}
}

func TestEarlyMergedElsewhereAndRejected(t *testing.T) {
	t.Run("merged elsewhere", func(t *testing.T) {
		e := newEarly(t)
		a := e.ask()
		e.reply("maint", "MEMBER", "keep")
		e.merge("release/1.2")
		if s, _ := heldStatus(t, a.HeldID); s != "dropped" || e.one().Outcome != "closed" || rulesOf("acme", "api") != "" {
			t.Fatalf("learned from another branch: %s %+v", s, e.one())
		}
	})
	t.Run("no", func(t *testing.T) {
		e := newEarly(t)
		a := e.ask()
		e.gh.react(a.CommentID, "dev", "-1")
		askPass()
		if s, n := heldStatus(t, a.HeldID); e.one().State != askRejected || s != "dropped" || n != "Rejected on GitHub by dev" || e.learned() != "rejected" {
			t.Fatalf("a 👎 before the merge: %+v %s %s", e.one(), s, n)
		}
		prStateNow("acme", "api", 7, "closed", "main", time.Time{})
		prStateNow("acme", "api", 7, "open", "main", time.Time{})
		if s, _ := heldStatus(t, a.HeldID); s != "dropped" {
			t.Fatalf("a reopen brought back a lesson people said no to: %s", s)
		}
		// restorable, as after a merge: by an admin, and used once it merges
		tok := map[string]string{"X-Token": "tok"}
		if w := do(t, e.h, "POST", fmt.Sprintf("/api/learnings/acme/api/asks/%d", a.ID), `{"action":"keep"}`, tok); w.Code != 200 {
			t.Fatalf("restore: %d %s", w.Code, w.Body)
		}
		if s, _ := heldStatus(t, a.HeldID); e.one().State != askWaiting || s != "held" || rulesOf("acme", "api") != "" {
			t.Fatalf("restored before the merge: %+v %s", e.one(), s)
		}
		e.merge("main")
		if !strings.Contains(rulesOf("acme", "api"), "kept by an admin") || len(e.gh.posted()) != 1 {
			t.Fatalf("restored: %q %v", rulesOf("acme", "api"), e.gh.posted())
		}
	})
}

// 2. The rules for answers hold before the merge: 👍 and 👎 go to an admin, an objection to a confirmed lesson too, a
// correction is reworded and needs its own 👍, edited and deleted replies are taken back, and each is read once.
func TestEarlyAnswers(t *testing.T) {
	t.Run("disagree", func(t *testing.T) {
		e := newEarly(t)
		a := e.ask()
		e.gh.react(a.CommentID, "dev", "+1")
		e.gh.react(a.CommentID, "maint", "-1")
		askPass()
		if got := e.one(); got.State != askAdmin || got.Outcome != "conflict" || !got.Told {
			t.Fatalf("%+v", got)
		}
		e.merge("main")
		askPass()
		if e.one().State != askAdmin || rulesOf("acme", "api") != "" {
			t.Fatalf("the merge decided for the admin: %+v", e.one())
		}
	})
	t.Run("objection after a yes", func(t *testing.T) {
		e := newEarly(t)
		e.ask()
		c, _ := e.reply("dev", "MEMBER", "@prism-bot keep")
		e.hook("created", c, "dev") // the organization's webhook brings it too
		if got := e.one(); got.State != askWaiting || len(got.Events) != 2 {
			t.Fatalf("%+v", got)
		}
		if _, msg := e.reply("maint", "MEMBER", "@prism-bot drop"); !strings.Contains(msg, "recorded") {
			t.Fatal(msg)
		}
		if got := e.one(); got.State != askAdmin || got.Outcome != "conflict" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("correction", func(t *testing.T) {
		e := newEarly(t)
		a := e.ask()
		e.reply("dev", "MEMBER", "keep")
		e.fix = `{"intent":"change","lesson":"Money in billing/legacy/ goes through parseMoney()."}`
		c, _ := e.reply("maint", "MEMBER", "only in billing/legacy")
		got := e.one()
		if got.State != askAsking || got.Update == nil || got.Update.ID == 0 || !strings.Contains(got.Lesson, "legacy") {
			t.Fatalf("a correction of a confirmed lesson: %+v", got)
		}
		e.gh.react(a.CommentID, "maint", "+1") // on the old question
		askPass()
		if e.one().State != askAsking {
			t.Fatal("a 👍 on the old wording confirmed the correction")
		}
		first := got.Update.ID
		e.gh.react(first, "maint", "+1")
		askPass()
		if got = e.one(); got.State != askWaiting || got.Outcome != "changed" {
			t.Fatalf("%+v", got)
		}
		// the correction itself is edited: a new wording, with a 👍 of its own
		e.fix = `{"intent":"change","lesson":"Money in billing/legacy/old/ goes through parseMoney()."}`
		c = e.edit(c, "only in billing/legacy/old")
		e.hook("edited", c, "maint")
		if got = e.one(); got.State != askAsking || got.Update == nil || got.Update.ID == first || !strings.Contains(got.Lesson, "legacy/old") {
			t.Fatalf("an edited correction: %+v %+v", got, got.Update)
		}
		wantIn(t, "the old update", e.gh.body(first), "don’t count any more")
		askPass()
		if e.one().State != askAsking {
			t.Fatal("the 👍 on the earlier correction confirmed the new one")
		}
		// and then deleted: the lesson reads as it was asked, and dev's yes was to that
		e.hook("deleted", c, "maint")
		if got = e.one(); got.Lesson != lessonA || got.Update != nil || got.State != askWaiting || got.DecidedBy != "dev" {
			t.Fatalf("a deleted correction: %+v", got)
		}
		e.merge("main")
		if r := rulesOf("acme", "api"); !strings.Contains(r, "don't flag float math") || strings.Contains(r, "legacy") {
			t.Fatalf("rules: %q", r)
		}
	})
	t.Run("a yes taken back", func(t *testing.T) {
		e := newEarly(t)
		a := e.ask()
		c, _ := e.reply("dev", "MEMBER", "keep")
		c = e.edit(c, "drop")
		e.hook("edited", c, "dev")
		if got := e.one(); got.State != askRejected {
			t.Fatalf("edited to drop: %+v", got)
		}
		e2 := e.gh.body(a.CommentID)
		wantIn(t, "the comment", e2, "**Dropped:** dev")
	})
	t.Run("a yes deleted", func(t *testing.T) {
		e := newEarly(t)
		a := e.ask()
		c, _ := e.reply("dev", "MEMBER", "keep")
		e.hook("deleted", c, "dev")
		if got := e.one(); got.State != askAsking || e.learned() != "asked" {
			t.Fatalf("%+v %s", got, e.learned())
		}
		wantIn(t, "the comment", e.gh.body(a.CommentID), "👍 yes · 👎 no")
	})
}

// 4. Nobody answers: no second question at the merge, and the days count from it; then an admin, or prism applies it.
func TestEarlyUnansweredWaitsFromMerge(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint("auto ", auto), func(t *testing.T) {
			e := newEarly(t)
			updateSettings(func(s *Settings) { s.Repos[0].AutoLearn = auto })
			a := e.ask()
			wantIn(t, "the question", e.gh.body(a.CommentID), map[bool]string{false: "an admin decides", true: "prism keeps it"}[auto])
			now := time.Now()
			pollClock = func() time.Time { return now.Add(20 * 24 * time.Hour) }
			askPass()
			if e.one().State != askAsking {
				t.Fatalf("timed out before the merge: %+v", e.one())
			}
			e.merge("main")
			got := e.one()
			if s, _ := heldStatus(t, a.HeldID); got.State != askAsking || got.DueAt == "" || s != "asking" || len(e.gh.posted()) != 1 || e.learned() != "asking" {
				t.Fatalf("at the merge: %+v %s %v", got, s, e.gh.posted())
			}
			pollClock = func() time.Time { return now.Add(26 * 24 * time.Hour) }
			askPass()
			if e.one().State != askAsking {
				t.Fatal("the days counted from the question, not the merge")
			}
			pollClock = func() time.Time { return now.Add(27*24*time.Hour + time.Hour) }
			askPass()
			if got = e.one(); auto && (got.State != askConfirmed || got.Outcome != "auto") || !auto && (got.State != askAdmin || got.Outcome != "timeout") {
				t.Fatalf("after the days: %+v", got)
			}
		})
	}
}

// 4. The merge asks only about lessons never asked: one held without an answer of prism's, and one whose question
// couldn't be posted; the one asked in the reply isn't asked again.
func TestEarlyMergeAsksTheRest(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	other := &Finding{ID: "f9", Fingerprint: "cccccccccccc", Category: "bug", Severity: "low", Title: "From the review chat", Path: "b.go"}
	if got, err := holdLesson("acme", "api", 7, "early1", other, "Log lines in b.go stay in English.", "dev", false); err != nil || got != "held" {
		t.Fatal(got, err)
	}
	e.merge("main")
	if p := e.gh.posted(); strings.Join(p, ",") != "reply:100,issue" {
		t.Fatalf("posts: %v", p)
	}
	as := asksOf(t)
	if len(as) != 2 || as[1].Early || as[1].Item != 1 || strings.Contains(e.gh.body(as[1].CommentID), "parseMoney") {
		t.Fatalf("asks: %+v", as)
	}
	if as[0].CommentID != a.CommentID {
		t.Fatal("the early question moved")
	}

	e = newEarly(t)
	e.gh.say(topA, "dev", "MEMBER", "parseMoney rounds before this.")
	e.gh.postErr = 502
	e.job()
	e.gh.postErr = 0
	e.merge("main")
	got := e.one()
	if p := e.gh.posted(); strings.Join(p, ",") != "reply:100" || got.State != askAsking || got.Early || got.DueAt == "" {
		t.Fatalf("a question that never got posted: %v %+v", p, got)
	}
	wantIn(t, "the question at the merge", e.gh.body(got.CommentID), "Merged. Before prism remembers this")
}

// 5. A yes on a protected lesson still goes to an admin at the merge, unless the sub-switch applies those too.
func TestEarlyProtectedLesson(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(fmt.Sprint("all ", all), func(t *testing.T) {
			e := newEarly(t)
			updateSettings(func(s *Settings) { s.Repos[0].AutoLearn, s.Repos[0].AutoLearnAll = all, all })
			e.answer = protectedA
			a := e.ask()
			e.reply("maint", "MEMBER", "keep")
			if !all {
				wantIn(t, "the comment", e.gh.body(a.CommentID), "**Yes:** confirmed by maint.", "an admin adds it to the rules")
			}
			if ms := loadLearnChat("acme", "api"); len(ms) != 0 {
				t.Fatalf("proposed before the merge: %+v", ms)
			}
			e.merge("main")
			if has := strings.Contains(rulesOf("acme", "api"), "internal/"); has != all || e.one().Learned != "proposal" {
				t.Fatalf("in the rules: %v, %+v", has, e.one())
			}
		})
	}
}

// 6. No question by itself when the switch is off or posting is held: the plain answer, and the merge does as before.
func TestEarlyRespectsSwitches(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   func(*Settings)
		state string // the ask after the merge
	}{
		{"off", func(s *Settings) { s.Repos[0].AskLessons = false }, ""},
		{"held", func(s *Settings) { s.Repos[0].Hold = true }, askQueued},
		{"manual posting", func(s *Settings) { s.ManualPost = true }, askQueued},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEarly(t)
			updateSettings(c.set)
			var plain []string
			old := replyToThread
			t.Cleanup(func() { replyToThread = old })
			replyToThread = func(_, _ string, _ int, _ int64, body string) error { plain = append(plain, body); return nil }
			e.gh.say(topA, "dev", "MEMBER", "parseMoney rounds before this.")
			if err := e.job(); err != nil {
				t.Fatal(err)
			}
			if len(plain) != 1 || strings.Contains(plain[0], "Remember this") || len(asksOf(t)) != 0 || e.learned() != "held" {
				t.Fatalf("%q %+v %s", plain, asksOf(t), e.learned())
			}
			e.merge("main")
			if as := asksOf(t); c.state == "" && (len(as) != 0 || !strings.Contains(rulesOf("acme", "api"), "parseMoney")) || c.state != "" && (len(as) != 1 || as[0].State != c.state) {
				t.Fatalf("at the merge: %+v %q", as, rulesOf("acme", "api"))
			}
			if len(e.gh.posted()) != 0 {
				t.Fatalf("a question slipped out: %v", e.gh.posted())
			}
		})
	}
	// held since it was asked: a changed lesson isn't a new question nobody sent
	e := newEarly(t)
	a := e.ask()
	updateSettings(func(s *Settings) { s.Repos[0].Hold = true })
	e.changeLesson("Money in billing/v2 goes through parseMoney().")
	if b := e.gh.body(a.CommentID); strings.Contains(b, "Remember this") || strings.Contains(b, "v2") || !strings.Contains(b, "parseMoney rounds first") {
		t.Fatalf("the comment:\n%s", b)
	}
	e.merge("main")
	if got := e.one(); got.State != askQueued || !strings.Contains(got.Lesson, "v2") || len(e.gh.posted()) != 1 {
		t.Fatalf("at the merge: %+v", got)
	}
}

// changeLesson edits dev's reply, and prism reads the lesson again as lesson ("" when it teaches nothing now).
func (e *earlyEnv) changeLesson(lesson string) {
	e.t.Helper()
	c := e.edit(e.gh.review[0], "parseMoney rounds before this, but only there.")
	e.hook("edited", c, "dev")
	b, _ := json.Marshal(map[string]string{"verdict": "none", "reply": "", "lesson": lesson})
	e.answer = string(b)
	if err := runThreadJob(threadJob{Me: "prism-bot", Review: "early1", FP: fpA, Kind: "relearn", Owner: "acme", Name: "api", Num: 7, Head: "h1"}); err != nil {
		e.t.Fatal(err)
	}
}

// 7. The poll: conditional, rarer as a question ages, off after a month, back at the merge; it gives way to the rate-limit
// guard, never reads the conversation before the merge, and stops when the pull request closes or the comment is gone.
func TestEarlyPolling(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	base := time.Now()
	at := func(d time.Duration) { pollClock = func() time.Time { return base.Add(d) } }
	reads := func() int {
		e.gh.mu.Lock()
		n := len(e.gh.gets)
		e.gh.mu.Unlock()
		askPass()
		e.gh.mu.Lock()
		defer e.gh.mu.Unlock()
		return len(e.gh.gets) - n
	}
	if n := reads(); n != 2 {
		t.Fatalf("a pass on the first day: %d reads (%v)", n, e.gh.gets)
	}
	full := e.gh.reads
	if n := reads(); n != 2 || e.gh.reads != full {
		t.Fatalf("not conditional: %d reads, %d in full", n, e.gh.reads-full)
	}
	if slices.ContainsFunc(e.gh.gets, func(u string) bool { return strings.Contains(u, "/issues/") }) {
		t.Fatalf("read the conversation before the merge: %v", e.gh.gets)
	}
	for _, c := range []struct {
		d    time.Duration
		want int
	}{{48 * time.Hour, 2}, {48*time.Hour + 15*time.Minute, 0}, {49 * time.Hour, 2}, {240 * time.Hour, 2}, {242 * time.Hour, 0}, {246 * time.Hour, 2}, {31 * 24 * time.Hour, 0}, {60 * 24 * time.Hour, 0}} {
		if at(c.d); reads() != c.want {
			t.Errorf("after %s: want %d reads", c.d, c.want)
		}
	}
	at(time.Hour)
	setPause("github", base.Add(3*time.Hour), "test")
	if n := reads(); n != 0 {
		t.Fatalf("polled while GitHub asked prism to wait: %d", n)
	}
	resetRate()
	prStateNow("acme", "api", 7, "closed", "main", time.Time{})
	if n := reads(); n != 0 {
		t.Fatalf("polled a closed pull request: %d", n)
	}
	prStateNow("acme", "api", 7, "open", "main", time.Time{})
	at(60 * 24 * time.Hour)
	e.gh.react(a.CommentID, "maint", "+1") // while nobody looked
	e.merge("main")
	if n := reads(); n == 0 || e.one().State != askConfirmed {
		t.Fatalf("the merge didn't start the poll again: %d reads, %+v", n, e.one())
	}

	e = newEarly(t)
	e.ask()
	e.gh.noComment = true
	askPass()
	if as := asksOf(t); len(as) != 0 {
		t.Fatalf("still asking in a deleted comment: %+v", as)
	}
	e.gh.noComment = false
	e.merge("main")
	if len(e.gh.posted()) != 2 || e.one().State != askAsking {
		t.Fatalf("a question whose comment was deleted: asked at the merge: %v", e.gh.posted())
	}
}

// 8. The lesson changes: its question changes in place, and what people answered to the old wording never counts for the
// new one, whenever prism reads it. A failed edit leaves nothing countable until the new wording is up.
func TestEarlyLessonChanges(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	e.reply("dev", "MEMBER", "keep")           // recorded: confirmed
	e.gh.react(a.CommentID, "maint", "+1")     // on GitHub, not read yet
	old := e.gh.say(topA, "maint", "", "keep") // said, its webhook late
	e.gh.patchErr = 502                        // and the edit fails at first
	e.changeLesson("Money in billing/v2 goes through parseMoney().")
	got := e.one()
	if got.State != askAsking || !got.Reword || !strings.Contains(got.Lesson, "v2") || got.DecidedBy != "" {
		t.Fatalf("changed: %+v", got)
	}
	e.gh.patchErr = 0
	e.hook("created", old, "maint")
	askPass() // reads the reactions with the old wording still up: they don't count
	if e.one().State != askAsking {
		t.Fatalf("an old answer counted: %+v", e.one())
	}
	postReword(a.ID)
	askPass()
	e.hook("created", old, "maint")
	got = e.one()
	if got.State != askAsking || got.Reword || got.WordedAt == "" || got.CommentID != a.CommentID || len(e.gh.posted()) != 1 {
		t.Fatalf("after the new wording: %+v", got)
	}
	if s, _ := heldStatus(t, got.HeldID); s != "held" || got.HeldID == a.HeldID {
		t.Fatalf("the ask isn't about the new lesson: %s", s)
	}
	b := e.gh.body(a.CommentID)
	wantIn(t, "the comment", b, "parseMoney rounds first", "> Money in billing/v2", "👍 yes")
	if strings.Contains(b, "don't flag float math") {
		t.Fatalf("the old wording is still asked:\n%s", b)
	}
	e.gh.react(a.CommentID, "dev", "+1") // the new wording
	askPass()
	if got = e.one(); got.State != askWaiting || got.DecidedBy != "dev" {
		t.Fatalf("a 👍 on the new wording: %+v", got)
	}
	e.merge("main")
	if r := rulesOf("acme", "api"); !strings.Contains(r, "v2") || strings.Contains(r, "float math") {
		t.Fatalf("rules: %q", r)
	}
}

// 8. prism answers an edited reply again by editing its answer: the question under it changes with it; one is added when
// the new answer has a lesson and the old one had none, and a 👍 the old answer had doesn't answer it.
func TestEarlyAnswerEdited(t *testing.T) {
	e := newEarly(t)
	e.answer = `{"verdict":"stand","reply":"It still rounds twice.","lesson":""}`
	c := e.gh.say(topA, "dev", "MEMBER", "Is this right?")
	if err := e.job(); err != nil || len(asksOf(t)) != 0 {
		t.Fatal(err, asksOf(t))
	}
	ans := e.gh.review[1].ID
	e.gh.react(ans, "maint", "+1") // to "it still rounds twice"
	e.edit(c, "parseMoney rounds before this.")
	e.answer = agreeA
	if err := e.job(); err != nil {
		t.Fatal(err)
	}
	a := e.one()
	if a.CommentID != ans || a.State != askAsking || len(e.gh.posted()) != 1 || e.learned() != "asked" {
		t.Fatalf("the question isn't in the edited answer: %+v %v", a, e.gh.posted())
	}
	wantIn(t, "the answer", e.gh.body(ans), "parseMoney rounds first", replyEditedNote, askHeading, "👍 yes")
	askPass()
	if e.one().State != askAsking {
		t.Fatal("a 👍 on the old answer confirmed the lesson")
	}
	// edited again, with the thread open: another lesson
	e.isRes = false
	e.gh.mu.Lock()
	e.edited[c.ID] = time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)
	e.gh.mu.Unlock()
	e.answer = `{"verdict":"agree","reply":"Only in v2, I see.","lesson":"Money in billing/v2 goes through parseMoney()."}`
	if err := e.job(); err != nil {
		t.Fatal(err)
	}
	b := e.gh.body(ans)
	wantIn(t, "the answer edited again", b, "Only in v2", "> Money in billing/v2")
	if strings.Contains(b, "rounds first") || strings.Count(b, askHeading) != 1 || len(e.gh.posted()) != 1 || e.one().CommentID != ans {
		t.Fatalf("not one question in one answer: %v\n%s", e.gh.posted(), b)
	}
}

// 8. The reply is deleted, or the thread unresolved: the lesson is gone, its question with it, and answers do nothing.
func TestEarlyReplyDeletedOrUnresolved(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	c := e.gh.review[0]
	e.hook("deleted", c, "dev")
	if s, _ := heldStatus(t, a.HeldID); s != "dropped" || e.one().Outcome != "gone" || e.learned() != "dropped" {
		t.Fatalf("deleted: %s %+v %s", s, e.one(), e.learned())
	}
	if b := e.gh.body(a.CommentID); !strings.Contains(b, replyDeletedNote) || strings.Contains(b, "👍 yes") {
		t.Fatalf("the comment:\n%s", b)
	}
	e.gh.react(a.CommentID, "maint", "+1")
	askPass()
	e.merge("main")
	askPass()
	if rulesOf("acme", "api") != "" || len(e.gh.posted()) != 1 {
		t.Fatalf("learned from a deleted reply: %q %v", rulesOf("acme", "api"), e.gh.posted())
	}

	e = newEarly(t)
	a = e.ask()
	b, _ := json.Marshal(map[string]any{"action": "unresolved", "repository": map[string]any{"full_name": "acme/api"},
		"pull_request": map[string]any{"number": 7, "state": "open", "head": map[string]any{"sha": "h1"}},
		"thread":       map[string]any{"node_id": "TA", "comments": []map[string]any{{"id": topA}}}, "sender": map[string]any{"login": "dev", "type": "User"}})
	ghEvent(t, e.h, e.secret, "pull_request_review_thread", string(b))
	if got := e.one(); got.Outcome != "gone" {
		t.Fatalf("unresolved: %+v", got)
	}
	wantIn(t, "the comment", e.gh.body(a.CommentID), "**Not learned:** the thread was unresolved.")
	// a stranger deleting nothing of theirs: a deletion by someone who can't write leaves the lesson and its question
	e = newEarly(t)
	a = e.ask()
	e.hook("deleted", e.gh.review[0], "stranger")
	wantIn(t, "the comment", e.gh.body(a.CommentID), replyDeletedNote, askHeading, "👍 yes")
	if e.one().State != askAsking {
		t.Fatalf("%+v", e.one())
	}
}

// A new answer with another lesson carries the question: the one in the answer before is taken out.
func TestEarlySecondAnswerMovesQuestion(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	e.isRes = false
	e.gh.react(a.CommentID, "maint", "+1")
	askPass()
	e.fix = `{"intent":"none","lesson":""}`
	c, _ := e.reply("dev", "MEMBER", "And v2 uses decimals, see billing/v2.")
	if ev := e.one().event(askKeyOf(kindReviewComment, c.ID)); ev == nil || ev.Vote != "none" || e.one().State != askWaiting {
		t.Fatalf("not read as conversation: %+v %+v", ev, e.one())
	}
	e.answer = `{"verdict":"agree","reply":"Right, v2 is decimals.","lesson":"billing/v2 uses decimals; don't flag rounding there."}`
	if err := e.job(); err != nil {
		t.Fatal(err)
	}
	got := e.one()
	if got.ID == a.ID || got.State != askAsking || !strings.Contains(got.Lesson, "decimals") || len(e.gh.posted()) != 2 {
		t.Fatalf("%+v %v", got, e.gh.posted())
	}
	if b := e.gh.body(a.CommentID); strings.Contains(b, "Remember this") {
		t.Fatalf("two questions in one thread:\n%s", b)
	}
	// "keep" to the question isn't conversation: prism doesn't answer it
	e.isRes = false
	e.gh.say(topA, "maint", "MEMBER", "keep")
	pt, _ := fetchThreads("acme", "api", 7)
	e.rv.mu.Lock()
	k := threadJobsFor(e.rv.Findings[0], threadForReplies(pt.Threads[0], "acme", "api", "prism-bot", map[string]bool{}), "OPEN", "h1", "prism-bot")
	e.rv.mu.Unlock()
	if len(k) != 0 {
		t.Fatalf("prism would answer an answer: %v", k)
	}
}

// 9. Upgrades: a lesson held before is asked about at the merge, and a question asked after a merge by an older version
// takes its answers as before. A merge prism was stopped in the middle of is finished by the pass.
func TestEarlyUpgradeAndRestartAtMerge(t *testing.T) {
	askEnvGH := newEarly(t)
	e := askEnvGH
	// an ask as older versions stored it: none of the new fields
	f := e.rv.Findings[0]
	if _, err := holdLesson("acme", "api", 7, "early1", f, "Old lesson about billing/ totals.", "dev", false); err != nil {
		t.Fatal(err)
	}
	e.merge("main")
	a := e.one()
	if a.Early || a.State != askAsking {
		t.Fatalf("a held lesson at the merge: %+v", a)
	}
	if err := dbExec(`UPDATE lesson_asks SET body = body - 'early' - 'merged_at' - 'answer' - 'reword' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	e.gh.react(a.CommentID, "maint", "+1")
	askPass()
	if e.one().State != askConfirmed || !strings.Contains(rulesOf("acme", "api"), "Old lesson") {
		t.Fatalf("an older question: %+v", e.one())
	}

	e = newEarly(t)
	a = e.ask()
	e.reply("maint", "MEMBER", "keep")
	settlePR("acme", "api", 7, "merged") // recorded, and prism stopped before its questions followed: no base known otherwise
	if e.one().State != askWaiting {
		t.Fatalf("%+v", e.one())
	}
	askPass()
	if e.one().State != askConfirmed || !strings.Contains(rulesOf("acme", "api"), "parseMoney") {
		t.Fatalf("the pass didn't finish the merge: %+v", e.one())
	}
	if s, _ := heldStatus(t, a.HeldID); s != "learned" {
		t.Fatalf("held: %s", s)
	}
}

// 11. Who decides: people who can write, and this pull request's reviewers; for every kind of answer.
func TestEarlyWhoDecides(t *testing.T) {
	who := []struct {
		name   string
		login  string
		assoc  string
		set    func(f *fakeAskGH)
		counts bool
	}{
		{"writer", "maint", "MEMBER", nil, true},
		{"stranger", "zoe", "NONE", nil, false},
		{"requested reviewer", "zoe", "NONE", func(f *fakeAskGH) { f.requested = []string{"Zoe"} }, true},
		{"requested on a public repository", "zoe", "CONTRIBUTOR", func(f *fakeAskGH) { f.public, f.requested = true, []string{"zoe"} }, true},
		{"in a requested team", "zoe", "MEMBER", func(f *fakeAskGH) { f.teams, f.members = []string{"core"}, map[string]string{"core/zoe": "active"} }, true},
		{"not in the requested team", "zoe", "MEMBER", func(f *fakeAskGH) { f.teams, f.members = []string{"core"}, map[string]string{} }, false},
		{"a team GitHub won't show", "zoe", "MEMBER", func(f *fakeAskGH) { f.teams = []string{"core"} }, false},
		{"reviewed, private", "zoe", "CONTRIBUTOR", func(f *fakeAskGH) { f.reviews = [][2]string{{"zoe", "CONTRIBUTOR"}} }, true},
		{"reviewed, public, a stranger", "zoe", "CONTRIBUTOR", func(f *fakeAskGH) { f.public, f.reviews = true, [][2]string{{"zoe", "CONTRIBUTOR"}} }, false},
		{"reviewed, public, a collaborator", "zoe", "COLLABORATOR", func(f *fakeAskGH) { f.public, f.reviews = true, [][2]string{{"zoe", "COLLABORATOR"}} }, true},
		{"requested, then reviewed, public", "zoe", "NONE", func(f *fakeAskGH) {
			f.public, f.reviews, f.events = true, [][2]string{{"zoe", "NONE"}}, [][2]string{{"review_requested", "zoe"}}
		}, true},
		{"request taken back, then reviewed, public", "zoe", "NONE", func(f *fakeAskGH) {
			f.public, f.reviews, f.events = true, [][2]string{{"zoe", "NONE"}}, [][2]string{{"review_requested", "zoe"}, {"review_request_removed", "zoe"}}
		}, false},
		{"the author, without write access", "author", "CONTRIBUTOR", func(f *fakeAskGH) {
			f.reviews, f.requested = [][2]string{{"author", "MEMBER"}}, []string{"author"}
		}, false},
		{"a bot that reviewed", "ci[bot]", "NONE", func(f *fakeAskGH) { f.reviews = [][2]string{{"ci[bot]", "MEMBER"}} }, false},
	}
	kinds := map[string]func(e *earlyEnv, a *lessonAsk, login, assoc string){
		"👍":          func(e *earlyEnv, a *lessonAsk, l, _ string) { e.gh.react(a.CommentID, l, "+1"); askPass() },
		"👎":          func(e *earlyEnv, a *lessonAsk, l, _ string) { e.gh.react(a.CommentID, l, "-1"); askPass() },
		"keep":       func(e *earlyEnv, _ *lessonAsk, l, as string) { e.reply(l, as, "@prism-bot keep") },
		"correction": func(e *earlyEnv, _ *lessonAsk, l, as string) { e.reply(l, as, "only in legacy") },
	}
	for _, w := range who {
		for kind, answer := range kinds {
			t.Run(w.name+"/"+kind, func(t *testing.T) {
				e := newEarly(t)
				a := e.ask()
				old := canWrite
				canWrite = func(_, _, l string) (bool, error) { return l == "dev" || l == "maint", nil } // not the author here
				defer func() { canWrite = old }()
				askWriters.reset()
				if w.set != nil {
					w.set(e.gh)
				}
				e.fix = `{"intent":"change","lesson":"Only in billing/legacy."}`
				answer(e, a, w.login, w.assoc)
				got := e.one()
				if decided := got.State != askAsking || got.Update != nil; decided != w.counts {
					t.Fatalf("counted: %v, want %v (%s, %+v)", decided, w.counts, got.State, got.Events)
				}
			})
		}
	}
}

// 11. GitHub can't say who reviews: nothing is decided, and the answer is read again later. A no isn't for ever: someone
// asked to review afterwards counts. It is cheap: strangers don't cost a read each. And only lessons are widened.
func TestEarlyReviewersFailClosedCachedAndNarrow(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	e.gh.reviewErr = 502
	c := e.gh.say(topA, "zoe", "NONE", "keep")
	if code, msg := e.hook("created", c, "zoe"); code != 503 || len(e.one().Events) != 1 {
		t.Fatalf("decided without GitHub: %d %s", code, msg)
	}
	e.gh.react(a.CommentID, "zoe", "+1")
	askPass()
	if got := e.one(); got.State != askAsking || len(got.Events) != 1 {
		t.Fatalf("recorded without GitHub: %+v", got.Events)
	}
	e.gh.reviewErr = 0
	base := time.Now()
	pollClock = func() time.Time { return base }
	e.gh.reviewGets = 0
	for i := 0; i < 20; i++ {
		e.reply(fmt.Sprintf("stranger%d", i), "NONE", "drop")
	}
	if e.gh.reviewGets != 2 {
		t.Fatalf("%d reads for 20 strangers", e.gh.reviewGets)
	}
	askPass()
	if e.one().State != askAsking {
		t.Fatalf("strangers decided: %+v", e.one())
	}
	e.gh.requested = []string{"zoe"}
	pollClock = func() time.Time { return base.Add(time.Minute) }
	askPass()
	if got := e.one(); got.State != askWaiting || got.DecidedBy != "zoe" {
		t.Fatalf("a reviewer asked since: %+v", got)
	}
	// she reviews, but doesn't command prism, and her word alone teaches nothing
	if ok, _, _ := askWriterSays("acme", "api", "zoe", "User", "NONE"); ok {
		t.Fatal("a reviewer passes for a writer")
	}
	if _, msg := e.reply("zoe", "NONE", "@prism-bot lessons"); !strings.Contains(msg, "no write access") {
		t.Fatalf("a reviewer's command: %s", msg)
	}
	if got, _ := learnFromThread("acme", "api", 7, "early1", e.rv.Findings[0], "Zoe's own lesson.", "zoe"); got != "none" {
		t.Fatalf("a reviewer without write access taught a lesson: %s", got)
	}
}

// A lesson confirmed with "change: ..." keeps that yes whatever else is said in the thread, and votes on the wording it
// replaced never count for it; deleting it brings the question back.
func TestEarlyChangeStands(t *testing.T) {
	const x = "Only in billing/legacy use parseMoney."
	start := func(t *testing.T) (*earlyEnv, *lessonAsk, askGHComment) {
		e := newEarly(t)
		a := e.ask()
		e.gh.react(a.CommentID, "dev", "+1") // to the lesson as it was asked
		askPass()
		c, _ := e.reply("maint", "MEMBER", "@prism-bot change: "+x)
		e.fix = `{"intent":"none","lesson":""}`
		return e, a, c
	}
	want := func(t *testing.T, e *earlyEnv) {
		t.Helper()
		if got := e.one(); got.State != askWaiting || got.Outcome != "changed" || got.DecidedBy != "maint" || got.Lesson != x {
			t.Fatalf("the change doesn't stand: %s %s by %q: %q", got.State, got.Outcome, got.DecidedBy, got.Lesson)
		}
	}
	t.Run("an unrelated reply", func(t *testing.T) {
		e, _, _ := start(t)
		e.reply("dev", "MEMBER", "thanks, good point")
		want(t, e)
		e.merge("main")
		wantIn(t, "rules", rulesOf("acme", "api"), x, "changed and confirmed on GitHub by maint")
	})
	t.Run("someone else's keep deleted", func(t *testing.T) {
		e, _, _ := start(t)
		c, _ := e.reply("dev", "MEMBER", "keep")
		e.hook("deleted", c, "dev")
		want(t, e)
	})
	t.Run("deleted", func(t *testing.T) {
		e, _, c := start(t)
		e.hook("deleted", c, "maint")
		if got := e.one(); got.Lesson != lessonA || got.Outcome != "confirmed" || got.DecidedBy != "dev" {
			t.Fatalf("not back to what was asked, and dev's yes to it: %+v", got)
		}
	})
	t.Run("a correction of it, deleted", func(t *testing.T) {
		e, _, _ := start(t)
		e.fix = `{"intent":"change","lesson":"Only in v3."}`
		c, _ := e.reply("dev", "MEMBER", "I mean v3")
		if got := e.one(); got.State != askAsking || got.Lesson != "Only in v3." || got.Update == nil {
			t.Fatalf("%+v", got)
		}
		e.hook("deleted", c, "dev")
		want(t, e)
	})
}

// 2. A 👎 after the yes, while the lesson waits for the merge, is read: by the pass, or at the latest at the merge.
func TestEarlyLateNo(t *testing.T) {
	for _, pass := range []bool{true, false} {
		t.Run(fmt.Sprint("a pass before the merge ", pass), func(t *testing.T) {
			e := newEarly(t)
			a := e.ask()
			e.gh.react(a.CommentID, "dev", "+1")
			askPass()
			e.gh.react(a.CommentID, "maint", "-1")
			if pass {
				askPass()
				if got := e.one(); got.State != askAdmin || got.Outcome != "conflict" {
					t.Fatalf("not read: %+v", got)
				}
			}
			e.merge("main")
			if got := e.one(); got.State != askAdmin || rulesOf("acme", "api") != "" {
				t.Fatalf("learned over a 👎: %s %q", got.State, rulesOf("acme", "api"))
			}
		})
	}
	t.Run("GitHub down at the merge", func(t *testing.T) {
		e := newEarly(t)
		e.ask()
		e.reply("dev", "MEMBER", "keep")
		setPause("github", time.Now().Add(time.Hour), "test")
		e.merge("main")
		if e.one().State != askWaiting || rulesOf("acme", "api") != "" {
			t.Fatalf("learned without a last look: %+v", e.one())
		}
		resetRate()
		askPass()
		if e.one().State != askConfirmed {
			t.Fatalf("the pass didn't finish it: %+v", e.one())
		}
	})
	t.Run("the comment deleted", func(t *testing.T) {
		e := newEarly(t)
		e.ask()
		e.reply("dev", "MEMBER", "keep")
		e.gh.noComment = true
		askPass()
		e.merge("main")
		if e.one().State != askConfirmed {
			t.Fatalf("the yes was lost with the comment: %+v", e.one())
		}
	})
}

// 2. A 👍 or 👎 taken back before the merge stops counting, whichever read finds it: the votes left decide. Swapping
// one's own vote is a change of mind, not two people disagreeing.
func TestEarlyReactionTakenBack(t *testing.T) {
	type step func(e *earlyEnv, q int64)
	react := func(login, c string) step { return func(e *earlyEnv, q int64) { e.gh.react(q, login, c) } }
	unreact := func(login, c string) step { return func(e *earlyEnv, q int64) { e.gh.unreact(q, login, c) } }
	for _, c := range []struct {
		name          string
		first, then   []step
		before, after string // the state after first, and after then
		by            string // who decided it then
		merged        string // the state once it merged
	}{
		{"a yes", []step{react("dev", "+1")}, []step{unreact("dev", "+1")}, askWaiting, askAsking, "", askAsking},
		{"one yes of two", []step{react("dev", "+1"), react("maint", "+1")}, []step{unreact("dev", "+1")}, askWaiting, askWaiting, "maint", askConfirmed},
		{"a yes swapped for a no", []step{react("dev", "+1")}, []step{unreact("dev", "+1"), react("dev", "-1")}, askWaiting, askRejected, "dev", askRejected},
		{"a no added to one's own yes", []step{react("dev", "+1")}, []step{react("dev", "-1")}, askWaiting, askRejected, "dev", askRejected},
		{"a no", []step{react("dev", "-1")}, []step{unreact("dev", "-1")}, askRejected, askAsking, "", askAsking},
		{"a no swapped for a yes", []step{react("dev", "-1")}, []step{unreact("dev", "-1"), react("dev", "+1")}, askRejected, askWaiting, "dev", askConfirmed},
		{"the no of a disagreement", []step{react("dev", "+1"), react("maint", "-1")}, []step{unreact("maint", "-1")}, askAdmin, askWaiting, "dev", askConfirmed},
		{"a yes someone else objects to", []step{react("dev", "+1")}, []step{unreact("dev", "+1"), react("maint", "-1")}, askWaiting, askRejected, "maint", askRejected},
	} {
		for _, pass := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, a pass before the merge %v", c.name, pass), func(t *testing.T) {
				e := newEarly(t)
				a := e.ask()
				for _, s := range c.first {
					s(e, a.CommentID)
				}
				askPass()
				if got := e.one(); got.State != c.before {
					t.Fatalf("first: %+v", got)
				}
				posts := len(e.gh.posted())
				for _, s := range c.then {
					s(e, a.CommentID)
				}
				if pass {
					askPass()
					got := e.one()
					if got.State != c.after || got.DecidedBy != c.by {
						t.Fatalf("then: %s by %q, want %s by %q: %+v", got.State, got.DecidedBy, c.after, c.by, got)
					}
					if s, _ := heldStatus(t, a.HeldID); (s == "dropped") != (c.after == askRejected) {
						t.Errorf("the held lesson: %s", s)
					}
					if c.after == askAsking {
						wantIn(t, "the comment", e.gh.body(a.CommentID), "👍 yes · 👎 no")
						if e.learned() != "asked" {
							t.Errorf("the conversation says %s", e.learned())
						}
					}
				}
				e.merge("main")
				got := e.one()
				if got.State != c.merged || got.DecidedBy != c.by || (rulesOf("acme", "api") != "") != (c.merged == askConfirmed) {
					t.Fatalf("merged: %s by %q, rules %q", got.State, got.DecidedBy, rulesOf("acme", "api"))
				}
				if n := len(e.gh.posted()); n != posts {
					t.Errorf("said an admin will settle it: %v", e.gh.posted())
				}
			})
		}
	}
}

// 2. Only GitHub's whole list says a vote was taken back: not a read that failed, one that found nothing new (304), the
// comment gone, a list cut at a page, nor the same list read again after a restart.
func TestEarlyVoteOutlivesReads(t *testing.T) {
	for _, vote := range []struct{ content, state string }{{"+1", askWaiting}, {"-1", askRejected}} {
		t.Run(vote.content, func(t *testing.T) {
			e := newEarly(t)
			a := e.ask()
			e.gh.react(a.CommentID, "dev", vote.content)
			askPass()
			stands := func(what string) {
				t.Helper()
				askPolled.reset()
				readReactions("acme", "api", 7)
				if got := e.one(); got.State != vote.state || got.DecidedBy != "dev" {
					t.Fatalf("%s: %+v", what, got)
				}
			}
			n := e.gh.notMod
			stands("nothing new")
			if e.gh.notMod == n {
				t.Fatal("not a 304")
			}
			for _, st := range []int{500, 502, 403, 429} {
				e.gh.reactErr = st
				stands(fmt.Sprint(st))
				resetRate()
			}
			e.gh.reactErr = 0
			e.gh.noComment = true
			stands("the comment gone")
			e.gh.noComment = false
			etags.reset()
			stands("a restart")
			page := make([]askGHReaction, 100)
			for i := range page {
				page[i] = askGHReaction{ID: int64(i), Content: "heart", User: ghHookUser{Login: fmt.Sprint("u", i), Type: "User"}}
			}
			recordReactions("acme", "api", 7, a.CommentID, page)
			stands("a page of a longer list")
		})
	}
	t.Run("GitHub down at the merge", func(t *testing.T) {
		e := newEarly(t)
		a := e.ask()
		e.gh.react(a.CommentID, "dev", "-1")
		askPass()
		e.gh.unreact(a.CommentID, "dev", "-1")
		e.gh.react(a.CommentID, "dev", "+1")
		e.gh.reactErr = 502
		e.merge("main")
		if got := e.one(); got.State != askRejected || got.MergedAt != "" {
			t.Fatalf("settled without a last look: %+v", got)
		}
		e.gh.reactErr = 0
		askPass()
		if got := e.one(); got.State != askConfirmed || !strings.Contains(rulesOf("acme", "api"), "parseMoney()") {
			t.Fatalf("the pass didn't finish it: %+v", got)
		}
	})
}

// 8. A keep said while a correction is being read was to the wording on screen, not the corrected one.
func TestEarlyKeepBeforeCorrectionRead(t *testing.T) {
	e := newEarly(t)
	e.ask()
	old := askAsync
	t.Cleanup(func() { askAsync = old })
	var later []func()
	askAsync = func(f func()) { later = append(later, f) }
	e.fix = `{"intent":"change","lesson":"Only in billing/legacy."}`
	e.reply("dev", "MEMBER", "only in legacy")
	e.reply("maint", "MEMBER", "keep")
	askAsync = func(f func()) { f() }
	for _, f := range later {
		f()
	}
	got := e.one()
	if got.State != askAsking || got.Update == nil || got.Update.ID == 0 {
		t.Fatalf("a wording nobody saw was confirmed: %s by %s, %+v", got.State, got.DecidedBy, got.Update)
	}
	e.gh.react(got.Update.ID, "maint", "+1")
	askPass()
	if got = e.one(); got.State != askWaiting || got.Outcome != "changed" {
		t.Fatalf("%+v", got)
	}
}

// 8. The lesson changes while its question's post is unconfirmed (GitHub's answer was lost): found by its marker with
// the old wording, it takes no answers until the new one is up.
func TestEarlyLostPostThenChanged(t *testing.T) {
	e := newEarly(t)
	e.gh.say(topA, "dev", "MEMBER", "parseMoney rounds before this.")
	e.gh.lost = true
	if err := e.job(); err != nil {
		t.Fatal(err)
	}
	var id int64
	for _, c := range e.gh.review {
		if c.User.Login == "prism-bot" {
			id = c.ID
		}
	}
	e.gh.react(id, "maint", "+1") // to the old wording
	e.changeLesson("Never flag any math anywhere.")
	askPass()
	askPass()
	if got := e.one(); got.State != askAsking || got.Reword || got.CommentID != id {
		t.Fatalf("a 👍 on the old wording: %+v", got)
	}
	wantIn(t, "the comment", e.gh.body(id), "> Never flag any math anywhere.")
}

// 8. prism's "Updated ..." comment says so when it no longer counts: the lesson changed, or is gone.
func TestEarlyStaleUpdateSaysSo(t *testing.T) {
	for _, how := range []string{"changed", "deleted", "change:"} {
		t.Run(how, func(t *testing.T) {
			e := newEarly(t)
			e.ask()
			e.fix = `{"intent":"change","lesson":"Only in billing/legacy."}`
			e.reply("maint", "MEMBER", "only in legacy")
			u := e.one().Update.ID
			switch how {
			case "changed":
				e.changeLesson("Money in billing/v2 goes through parseMoney().")
			case "deleted":
				e.hook("deleted", e.gh.review[0], "dev")
			default:
				e.reply("dev", "MEMBER", "change: Only in v3.")
			}
			if e.one().Update != nil {
				t.Fatalf("%+v", e.one())
			}
			wantIn(t, "the update", e.gh.body(u), "don’t count any more")
		})
	}
}

// A vote read while the lesson is being replaced doesn't bring the old one back.
func TestEarlyVoteWhileReplaced(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	dropHeldLesson("acme", "api", 7, fpA, lessonA, heldChanged[0])
	e.reply("maint", "MEMBER", "keep")
	if s, _ := heldStatus(t, a.HeldID); s != "dropped" || e.one().State != askAsking {
		t.Fatalf("revived: %s %s", s, e.one().State)
	}
}

// 8. A reply edited and edited back teaches its first lesson again, and so does a thread settled again; a lesson people
// said no to stays dropped.
func TestEarlyLessonBack(t *testing.T) {
	e := newEarly(t)
	a := e.ask()
	e.changeLesson("Money in billing/v2 goes through parseMoney().")
	e.gh.mu.Lock()
	e.edited[e.gh.review[0].ID] = time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)
	e.gh.mu.Unlock()
	e.changeLesson(lessonA)
	if s, _ := heldStatus(t, a.HeldID); s != "held" || e.one().State != askAsking || e.one().Lesson != lessonA || e.one().HeldID != a.HeldID {
		t.Fatalf("edited back: %s %+v", s, e.one())
	}
	f := e.rv.Findings[0]
	dropHeldLesson("acme", "api", 7, fpA, lessonA, heldChanged[2])
	endAsk(a.ID, heldChanged[2])
	if got, err := holdLesson("acme", "api", 7, "early1", f, lessonA, "dev", false); err != nil || got != "held" || len(asksOf(t)) != 0 {
		t.Fatalf("settled again: %s %v %+v", got, err, asksOf(t))
	}
	e.merge("main")
	if got := e.one(); got.State != askAsking || len(e.gh.posted()) != 2 {
		t.Fatalf("not asked at the merge: %+v %v", got, e.gh.posted())
	}

	e = newEarly(t)
	e.ask()
	e.reply("maint", "MEMBER", "drop")
	if got, _ := holdLesson("acme", "api", 7, "early1", e.rv.Findings[0], lessonA, "dev", false); got != "dropped" {
		t.Fatalf("a rejected lesson came back: %s", got)
	}
}

// 6. A post that failed and is tried again after posting was held, or asking switched off, is the plain answer.
func TestEarlyRetryRespectsSwitches(t *testing.T) {
	for name, set := range map[string]func(*Settings){"held": func(s *Settings) { s.Repos[0].Hold = true }, "off": func(s *Settings) { s.Repos[0].AskLessons = false }} {
		t.Run(name, func(t *testing.T) {
			e := newEarly(t)
			e.gh.say(topA, "dev", "MEMBER", "parseMoney rounds before this.")
			e.gh.postErr = 502
			e.job()
			e.gh.postErr = 0
			updateSettings(set)
			if err := e.job(); err != nil {
				t.Fatal(err)
			}
			b := e.gh.review[len(e.gh.review)-1].Body
			if len(e.gh.posted()) != 1 || strings.Contains(b, "Remember this") || !strings.Contains(b, "parseMoney rounds first") || len(asksOf(t)) != 0 || e.learned() != "held" || e.runs != 1 {
				t.Fatalf("%v %s %d runs\n%s", asksOf(t), e.learned(), e.runs, b)
			}
		})
	}
}

// 5, 10. What prism says of a confirmed lesson is what will happen: an admin adds a protected one, unless the sub-switch
// applies it; and "Skip asking" is nobody's yes, its admin's email never on GitHub.
func TestEarlySaysWhatHappens(t *testing.T) {
	tok := map[string]string{"X-Token": "tok"}
	for _, all := range []bool{false, true} {
		e := newEarly(t)
		updateSettings(func(s *Settings) { s.Repos[0].AutoLearn, s.Repos[0].AutoLearnAll = all, all })
		e.answer = protectedA
		a := e.ask()
		e.reply("maint", "MEMBER", "keep")
		page := do(t, e.h, "GET", "/api/learned/acme/api/7", "", tok).Body.String()
		if strings.Contains(page, "an admin adds it to the rules") == all || strings.Contains(e.one().Note, "an admin adds") == all || viewAsk(e.one()).NeedsAdmin == all {
			t.Fatalf("all %v: %s\n%s", all, e.one().Note, page)
		}
		e.merge("main")
		if says := e.gh.body(a.CommentID) + askStateWords(e.one()) + e.one().Note; strings.Contains(says, "admin") == all {
			t.Fatalf("all %v, after the merge: %s", all, says)
		}
	}
	e := newEarly(t)
	e.gh.say(topA, "dev", "MEMBER", "parseMoney rounds before this.")
	e.gh.postErr = 502
	e.job()
	if _, _, err := adminAsk("acme", "api", e.one().ID, "skip", "admin@company.com"); err != nil {
		t.Fatal(err)
	}
	a := e.one()
	page := do(t, e.h, "GET", "/api/learned/acme/api/7", "", tok).Body.String()
	if says := askStateWords(a) + askStatusLine(a) + page; a.State != askWaiting || strings.Contains(says, "admin@company.com") || strings.Contains(strings.ToLower(says), "confirmed by") || strings.Contains(says, "Confirmed on") {
		t.Fatalf("skipped: %s", says)
	}
	// a 👎, then closed without merging: it can't be restored, and the page is told
	e = newEarly(t)
	e.ask()
	e.reply("maint", "MEMBER", "drop")
	if viewAsk(e.one()).NeverMerged {
		t.Fatal("still open")
	}
	prStateNow("acme", "api", 7, "closed", "main", time.Time{})
	if !viewAsk(e.one()).NeverMerged {
		t.Fatal("Restore is offered where it can only fail")
	}
}

// settle has dev reply and resolve the thread before prism answers, and runs the job the watcher queues for it.
func (e *earlyEnv) settle(reply string) error {
	e.t.Helper()
	if reply != "" {
		e.gh.say(topA, "dev", "MEMBER", reply)
	}
	e.isRes, e.resBy = true, "dev"
	return e.lessonJob()
}

func (e *earlyEnv) lessonJob() error {
	return runThreadJob(threadJob{Me: "prism-bot", Review: "early1", FP: fpA, Kind: "lesson", Owner: "acme", Name: "api", Num: 7, Head: "h1"})
}

const teamLesson = `{"verdict":"none","reply":"","lesson":"` + lessonA + `"}`

// People reply and resolve the thread themselves, before prism answers: the question goes there at once, the thread
// stays as they left it, a yes is used at the merge, and the merge doesn't ask again.
func TestEarlyResolvedByTheTeam(t *testing.T) {
	e := newEarly(t)
	e.answer = teamLesson
	if err := e.settle("parseMoney rounds before this."); err != nil {
		t.Fatal(err)
	}
	a := e.one()
	if p := e.gh.posted(); strings.Join(p, ",") != "reply:100" || a.State != askAsking || !a.Early || e.learned() != "asked" || len(e.resolved) != 0 || !e.isRes {
		t.Fatalf("%v %+v learned %s, resolved %v", p, a, e.learned(), e.resolved)
	}
	b := e.gh.body(a.CommentID)
	wantIn(t, "the question", b, teamDecided+"\n\n"+askHeading+"\n\n> Money in billing/", "👍 yes · 👎 no")
	if e.rv.Findings[0].Outcome != "disputed" {
		t.Fatalf("the question settled the finding: %s", e.rv.Findings[0].Outcome)
	}
	// queued again (another check, or a re-review that carried the finding over and doesn't know of it): nothing more
	e.lessonJob()
	e.rv.mu.Lock()
	e.rv.Findings[0].Talk = nil
	e.rv.mu.Unlock()
	if err := e.lessonJob(); err != nil || len(e.gh.posted()) != 1 || e.runs != 1 || e.learned() != "asked" {
		t.Fatalf("again: %v %v, %d runs, %s", err, e.gh.posted(), e.runs, e.learned())
	}
	e.gh.react(a.CommentID, "maint", "+1")
	askPass()
	if e.one().State != askWaiting || rulesOf("acme", "api") != "" {
		t.Fatalf("confirmed: %+v %q", e.one(), rulesOf("acme", "api"))
	}
	e.merge("main")
	askPass()
	if e.one().State != askConfirmed || len(e.gh.posted()) != 1 || !strings.Contains(rulesOf("acme", "api"), "parseMoney()") {
		t.Fatalf("merged: %+v %v %q", e.one(), e.gh.posted(), rulesOf("acme", "api"))
	}
}

// Nothing is posted without a reply, without a lesson, for someone who can't write, when asking is off or posting is
// held, or once the pull request is no longer open.
func TestEarlyResolvedByTheTeamQuiet(t *testing.T) {
	for name, c := range map[string]struct {
		reply, answer, by, state, learned string
		set                               func(*Settings)
	}{
		"no reply":     {answer: teamLesson},
		"no lesson":    {reply: "ok", answer: `{"verdict":"none","reply":"","lesson":""}`, learned: "none"},
		"can't write":  {reply: "It's fine.", answer: teamLesson, by: "stranger", learned: "none"},
		"asking off":   {reply: "It's fine.", answer: teamLesson, learned: "held", set: func(s *Settings) { s.Repos[0].AskLessons = false }},
		"posting held": {reply: "It's fine.", answer: teamLesson, learned: "held", set: func(s *Settings) { s.Repos[0].Hold = true }},
		"closed":       {reply: "It's fine.", answer: teamLesson, state: "CLOSED", learned: "held"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEarly(t)
			e.answer, e.state = c.answer, c.state
			if c.set != nil {
				updateSettings(c.set)
			}
			if c.reply != "" {
				e.gh.say(topA, "dev", "MEMBER", c.reply)
			}
			e.isRes, e.resBy = true, cmp.Or(c.by, "dev")
			if err := e.lessonJob(); err != nil {
				t.Fatal(err)
			}
			got := ""
			if e.rv.Findings[0].Talk != nil {
				got = e.learned()
			}
			if len(e.gh.posted()) != 0 || len(asksOf(t)) != 0 || got != c.learned {
				t.Fatalf("posted %v, asks %v, learned %q", e.gh.posted(), asksOf(t), got)
			}
		})
	}
}

// unresolve reopens the thread as dev, with its webhook.
func (e *earlyEnv) unresolve() {
	e.t.Helper()
	e.isRes = false
	b, _ := json.Marshal(map[string]any{"action": "unresolved", "repository": map[string]any{"full_name": "acme/api"},
		"pull_request": map[string]any{"number": 7, "state": "open", "head": map[string]any{"sha": "h1"}},
		"thread":       map[string]any{"node_id": "TA", "comments": []map[string]any{{"id": topA}}}, "sender": map[string]any{"login": "dev", "type": "User"}})
	ghEvent(e.t, e.h, e.secret, "pull_request_review_thread", string(b))
}

// copyReview is a re-review that carried the finding over, without its conversation.
func (e *earlyEnv) copyReview() *Review {
	e.t.Helper()
	f := *e.rv.Findings[0]
	f.Talk = nil
	rv := &Review{ID: "early2", Status: "done", Submitted: &Submitted{URL: "u"}, CreatedAt: time.Now().Format(time.RFC3339), PR: e.rv.PR, Findings: []*Finding{&f}}
	putReview(e.t, rv)
	return rv
}

func (e *earlyEnv) jobOn(review, kind string) error {
	return runThreadJob(threadJob{Me: "prism-bot", Review: review, FP: fpA, Kind: kind, Owner: "acme", Name: "api", Num: 7, Head: "h1"})
}

// A failed or lost post never asks twice nor learns without a yes; a thread reopened ends the question, and resolved
// again with the same reply asks anew, not with the comment that says it ended.
func TestEarlyResolvedByTheTeamAgain(t *testing.T) {
	e := newEarly(t)
	e.answer = teamLesson
	e.gh.postErr = 502
	e.settle("parseMoney rounds before this.")
	if e.one().State != askPosting || e.learned() != "held" {
		t.Fatalf("the conversation wasn't saved before the post: %+v %s", e.one(), e.learned())
	}
	e.gh.postErr, e.gh.lost = 0, true
	postAsks("acme", "api", 7) // as the recovery policy does
	postAsks("acme", "api", 7)
	a := e.one()
	if len(e.gh.posted()) != 1 || e.runs != 1 || a.State != askAsking || a.CommentID == 0 || e.learned() != "asked" {
		t.Fatalf("retried: %v, %d runs, %+v", e.gh.posted(), e.runs, a)
	}
	e.unresolve()
	wantIn(t, "the comment", e.gh.body(a.CommentID), "**Not learned:** the thread was unresolved.")
	e.gh.lost = false
	if err := e.settle(""); err != nil {
		t.Fatal(err)
	}
	again := e.one()
	if len(e.gh.posted()) != 2 || again.CommentID == a.CommentID || again.State != askAsking || e.learned() != "asked" {
		t.Fatalf("resolved again: %v %+v %s", e.gh.posted(), again, e.learned())
	}
	wantIn(t, "the new question", e.gh.body(again.CommentID), "👍 yes")
}

// The question never got onto GitHub before the merge: the merge asks, and nothing is a rule without a yes.
func TestEarlyResolvedByTheTeamPostFailedThenMerged(t *testing.T) {
	e := newEarly(t)
	e.answer = teamLesson
	e.gh.postErr = 502
	e.settle("parseMoney rounds before this.")
	e.gh.postErr = 0
	e.merge("main")
	e.state = "MERGED"
	e.lessonJob()
	e.copyReview()
	e.jobOn("early2", "lesson")
	postAsks("acme", "api", 7)
	a := e.one()
	if e.runs != 1 || len(e.gh.posted()) != 1 || a.State != askAsking || a.Early || rulesOf("acme", "api") != "" {
		t.Fatalf("%d runs, %v, %+v, rules %q", e.runs, e.gh.posted(), a, rulesOf("acme", "api"))
	}
	e.gh.react(a.CommentID, "maint", "-1")
	askPass()
	if e.one().State != askRejected || rulesOf("acme", "api") != "" {
		t.Fatalf("no: %+v %q", e.one(), rulesOf("acme", "api"))
	}
}

// Merged before prism read the thread, or while the model did: asked at the merge's own question, never a rule at once.
func TestEarlyResolvedByTheTeamMergedFirst(t *testing.T) {
	for _, during := range []bool{false, true} {
		e := newEarly(t)
		e.answer = teamLesson
		merge := func() { e.merge("main"); e.state = "MERGED" }
		if during {
			was := runModel
			runModel = func(c context.Context, r ModelRun, out any) error { merge(); return was(c, r, out) }
		} else {
			merge()
		}
		if err := e.settle("parseMoney rounds before this."); err != nil {
			t.Fatal(err)
		}
		postAsks("acme", "api", 7)
		a := e.one()
		if rulesOf("acme", "api") != "" || a.State != askAsking || a.Early || len(e.gh.posted()) != 1 || e.learned() != "asking" {
			t.Fatalf("during %v: %+v %v %s, rules %q", during, a, e.gh.posted(), e.learned(), rulesOf("acme", "api"))
		}
		wantIn(t, "the question", e.gh.body(a.CommentID), "Merged. Before prism remembers this")
		e.gh.react(a.CommentID, "maint", "+1")
		askPass()
		if !strings.Contains(rulesOf("acme", "api"), "parseMoney()") {
			t.Fatalf("during %v: a yes wasn't learned: %+v", during, e.one())
		}
	}
}

// Another review's copy of the finding: no second question after a no, no rule after the merge, and reopening the
// thread is never read as prism's agreement.
func TestEarlyResolvedByTheTeamCopies(t *testing.T) {
	e := newEarly(t)
	e.answer = teamLesson
	e.settle("parseMoney rounds before this.")
	cp := e.copyReview()
	e.gh.react(e.one().CommentID, "maint", "-1")
	askPass()
	e.answer = `{"verdict":"none","reply":"","lesson":"Other words for the same thing in billing/."}`
	e.jobOn("early2", "lesson")
	if len(e.gh.posted()) != 1 || e.runs != 1 || e.one().State != askRejected || cp.Findings[0].Talk == nil || cp.Findings[0].Talk.Learned != "rejected" {
		t.Fatalf("asked again after a no: %v, %d runs, %+v", e.gh.posted(), e.runs, cp.Findings[0].Talk)
	}

	e = newEarly(t)
	e.answer = teamLesson
	e.settle("parseMoney rounds before this.")
	cp = e.copyReview()
	e.unresolve()
	e.answer = `{"verdict":"stand","reply":"It still loses cents.","lesson":""}`
	e.jobOn("early2", "reply")
	if e.runs != 2 || len(e.resolved) != 0 || cp.Findings[0].Outcome == "conceded" || !strings.Contains(e.gh.review[len(e.gh.review)-1].Body, "still loses cents") {
		t.Fatalf("reopened: %d runs, resolved %v, %s", e.runs, e.resolved, cp.Findings[0].Outcome)
	}
}

// Reopened while the model read it, or just before the post: no question, no lesson, and prism may answer the thread.
func TestEarlyResolvedByTheTeamReopenedMeanwhile(t *testing.T) {
	e := newEarly(t)
	e.answer = teamLesson
	was := runModel
	runModel = func(c context.Context, r ModelRun, out any) error { e.unresolve(); return was(c, r, out) }
	e.settle("parseMoney rounds before this.")
	if len(e.gh.posted()) != 0 || len(asksOf(t)) != 0 || e.learned() != "" {
		t.Fatalf("during the model: %v %+v", e.gh.posted(), e.rv.Findings[0].Talk)
	}

	e = newEarly(t)
	e.answer = teamLesson
	e.gh.postErr = 502
	e.settle("parseMoney rounds before this.")
	e.gh.postErr, e.isRes = 0, false // no webhook told prism
	held := e.one().HeldID
	postAsks("acme", "api", 7)
	if s, _ := heldStatus(t, held); s != "dropped" || len(e.gh.posted()) != 0 || len(asksOf(t)) != 0 || e.learned() != "" || e.rv.Findings[0].Talk.HandledAt != "" {
		t.Fatalf("before the post: %s %v %+v", s, e.gh.posted(), e.rv.Findings[0].Talk)
	}
}

// An answer to the question isn't an argument about the finding.
func TestEarlyAnswerIsNoDispute(t *testing.T) {
	e := newEarly(t)
	updateSettings(func(s *Settings) { s.Repos[0].Watch = true })
	e.answer = teamLesson
	e.rv.Findings[0].InDiff = true
	e.settle("parseMoney rounds before this.")
	e.reply("maint", "MEMBER", "@prism-bot keep")
	if _, err := watchPR("acme", "api", 7); err != nil {
		t.Fatal(err)
	}
	if f := e.rv.Findings[0]; e.one().State != askWaiting || f.Reply != "parseMoney rounds before this." {
		t.Fatalf("%s, reply %q", e.one().State, f.Reply)
	}
	c := e.gh.say(topA, "maint", "MEMBER", "@prism-bot drop")
	h := ghHook{Action: "created"}
	b, _ := json.Marshal(map[string]any{"action": "created", "repository": map[string]any{"full_name": "acme/api"},
		"pull_request": map[string]any{"number": 7, "state": "open"}, "sender": map[string]any{"login": "maint", "type": "User"},
		"comment": map[string]any{"id": c.ID, "in_reply_to_id": topA, "body": c.Body, "author_association": "MEMBER", "user": c.User, "created_at": c.CreatedAt, "updated_at": c.at()}})
	json.Unmarshal(b, &h)
	if _, msg := routeEvent("pull_request_review_comment", h, true); e.one().State != askRejected || len(e.gh.posted()) != 1 {
		t.Fatalf("polled: %s %s %v", msg, e.one().State, e.gh.posted())
	}
}

// A person reopened the thread: prism may answer it, even agree, but never resolves it again on its own, whichever
// moment the reopening came at and whichever review's copy answers.
func TestEarlyReopenedStaysOpen(t *testing.T) {
	for name, reopen := range map[string]func(e *earlyEnv) string{
		"while the model read": func(e *earlyEnv) string {
			was := runModel
			runModel = func(c context.Context, r ModelRun, out any) error { e.unresolve(); return was(c, r, out) }
			e.settle("parseMoney rounds before this.")
			runModel = was
			return "early1"
		},
		"before the post, no webhook": func(e *earlyEnv) string {
			e.gh.postErr = 502
			e.settle("parseMoney rounds before this.")
			e.gh.postErr, e.isRes = 0, false
			postAsks("acme", "api", 7)
			return "early1"
		},
		"another review's copy": func(e *earlyEnv) string {
			e.settle("parseMoney rounds before this.")
			e.copyReview()
			e.unresolve()
			return "early2"
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEarly(t)
			e.answer = teamLesson
			on := reopen(e)
			e.answer = agreeA
			if err := e.jobOn(on, "reply"); err != nil {
				t.Fatal(err)
			}
			if len(e.resolved) != 0 || e.isRes {
				t.Fatalf("resolved again: %v", e.resolved)
			}
		})
	}
}

// prism's own answer failed to post and people then resolved the thread; a reply edited before its question was ever
// posted; and a lesson held without a question that a second review's copy meets again.
func TestEarlyResolvedByTheTeamCorners(t *testing.T) {
	e := newEarly(t)
	e.gh.say(topA, "dev", "MEMBER", "parseMoney rounds before this.")
	e.gh.postErr = 502
	e.job()
	e.gh.postErr = 0
	e.settle("")
	postAsks("acme", "api", 7)
	if a := e.one(); a.State != askAsking || len(e.gh.posted()) != 1 || e.runs != 1 || !strings.HasPrefix(e.gh.body(a.CommentID), teamDecided) {
		t.Fatalf("after prism's failed answer: %+v %v", a, e.gh.posted())
	}

	e = newEarly(t)
	e.answer = teamLesson
	e.gh.postErr = 502
	e.settle("parseMoney rounds before this.")
	e.gh.postErr = 0
	e.rv.mu.Lock()
	e.rv.Findings[0].Talk = nil // stopped before it was saved
	e.rv.mu.Unlock()
	e.edit(e.gh.review[0], "Sorry, wrong: only the tests round.")
	e.answer = `{"verdict":"none","reply":"","lesson":"Only tests in billing/ round."}`
	e.lessonJob()
	postAsks("acme", "api", 7)
	if a := e.one(); a.Lesson != "Only tests in billing/ round." || a.State != askAsking || len(e.gh.posted()) != 1 {
		t.Fatalf("the edited reply wasn't read: %+v %v", a, e.gh.posted())
	}

	e = newEarly(t)
	e.answer = teamLesson
	updateSettings(func(s *Settings) { s.Repos[0].Hold = true })
	e.settle("parseMoney rounds before this.")
	e.copyReview()
	e.answer = `{"verdict":"none","reply":"","lesson":"Other words for it."}`
	e.jobOn("early2", "lesson")
	updateSettings(func(s *Settings) { s.Repos[0].Hold = false })
	e.merge("main")
	postAsks("acme", "api", 7)
	if e.runs != 1 || len(asksOf(t)) != 1 || len(e.gh.posted()) != 1 {
		t.Fatalf("held twice: %d runs, %v, %v", e.runs, asksOf(t), e.gh.posted())
	}
}
