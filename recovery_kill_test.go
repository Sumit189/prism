package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// killAfter makes prism's database refuse every write after the first n, as if prism had been killed there: what it
// stored before stays, what it does after is lost. It returns whether that has happened, and a function that ends it
// and starts prism again (memory forgotten, recovery run until nothing is due).
func killAfter(t *testing.T, n int) (killed func() bool, restart func()) {
	t.Helper()
	const never = 1 << 40
	sql := func(q string, args ...any) {
		t.Helper()
		if err := dbExec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var made bool
	dbScan(`SELECT to_regclass('kill_limit') IS NOT NULL`, nil, &made)
	if !made { // left in the schema: no later test is given a schema whose shape changed (main_test.go)
		sql(`CREATE SEQUENCE kill_limit`)
		sql(`CREATE SEQUENCE kill_writes`)
		sql(`CREATE FUNCTION kill_after() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF nextval('kill_writes') > (SELECT last_value FROM kill_limit) THEN RAISE EXCEPTION 'prism was killed'; END IF; RETURN NULL; END $$`)
		// decisions aren't cut: a refused batch is kept in memory and offered again (recordDecisions), which a dead
		// process wouldn't do
		for _, tb := range []string{"work", "reviews", "review_events", "mention_answers"} {
			sql(`CREATE TRIGGER kill_after BEFORE INSERT OR UPDATE OR DELETE ON ` + tb + ` FOR EACH STATEMENT EXECUTE FUNCTION kill_after()`)
		}
	}
	// the first nextval is 2: kill_writes counts one more than the writes
	sql(`SELECT setval('kill_writes', 1), setval('kill_limit', $1)`, n+1)
	return func() bool {
			var over bool
			if err := dbScan(`SELECT w.last_value > l.last_value FROM kill_writes w, kill_limit l`, nil, &over); err != nil {
				t.Fatal(err)
			}
			return over
		}, func() {
			t.Helper()
			sql(`SELECT setval('kill_limit', $1)`, never)
			store.Lock()
			store.m = map[string]*Review{}
			store.Unlock()
			recoverAtStart()
			for i := range 4 {
				recoveryTick(time.Now().Add(time.Duration(i+1) * time.Minute))
			}
		}
}

var errKilled = errors.New("prism was killed")

// killPR is one pull request as GitHub keeps it, for the kill tests: what was posted on it, how often, and what its
// summary comment says. Nothing reaches it once prism is killed.
type killPR struct {
	posts, more int
	on          map[string]bool
	said        map[string]string
	sticky      string
	killed      func() bool
}

func killEnv(t *testing.T) *killPR {
	t.Helper()
	hookEnv(t)
	p := &killPR{}
	oldPost, oldOn, oldSticky := postReview, postedOnPR, upsertSticky
	t.Cleanup(func() {
		postReview, postedOnPR, upsertSticky = oldPost, oldOn, oldSticky
	})
	postReview = func(_ *GH, _ PRInfo, _, _, body string, comments []map[string]any) (string, error) {
		if p.killed() {
			return "", errKilled
		}
		url := fmt.Sprintf("https://github.com/acme/api/pull/9#pullrequestreview-%d", 70+p.posts+p.more)
		if m := reviewIDMarker.FindStringSubmatch(fitReviewBody(body)); m != nil {
			p.posts++
			p.said["review:"+m[1]] = url
			if strings.Contains(body, nothingNewTag) {
				p.said["none:"+m[1]] = url
			}
		} else {
			p.more++
		}
		for _, c := range comments {
			for _, m := range fpMarker.FindAllStringSubmatch(c["body"].(string), -1) {
				p.on[m[1]] = true
			}
		}
		return url, nil
	}
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return p.on, p.said, nil }
	upsertSticky = func(_, _ string, _ int, body string) (string, error) {
		if p.killed() {
			return "", errKilled
		}
		p.sticky = body
		return "https://github.com/acme/api/pull/9#issuecomment-1", nil
	}
	return p
}

// killSweep runs act once per write prism makes in it, killed right after that write, then restarts prism and checks.
func killSweep(t *testing.T, p *killPR, act func(n int), check func(n int)) {
	t.Helper()
	for n := 0; ; n++ {
		if n > 60 {
			t.Fatal("the action never ends")
		}
		p.posts, p.more, p.on, p.said = 0, 0, map[string]bool{}, map[string]string{}
		p.sticky = "Reviewing this pull request"
		p.killed = func() bool { return false }
		act(-n - 1) // set up, before the kill
		killed, restart := killAfter(t, n)
		p.killed = killed
		act(n)
		cut := killed()
		restart()
		check(n)
		var open int
		if dbScan(`SELECT count(*) FROM work WHERE status <> 'done'`, nil, &open); open != 0 {
			t.Fatalf("killed after write %d: %d pieces of work left open", n, open)
		}
		if !cut {
			if n < 3 {
				t.Fatalf("only %d writes seen: the kill doesn't work", n)
			}
			return
		}
	}
}

func killReview(id string, num int, fs ...*Finding) *Review {
	return &Review{ID: id, Status: "done", CreatedAt: time.Now().Format(time.RFC3339), Trigger: &Trigger{Source: "github"}, SummaryBody: "S",
		PR: PRInfo{Owner: "acme", Repo: "api", Number: num, HeadSHA: "h"}, Findings: fs}
}

func killFinding(id, fp string) *Finding {
	return &Finding{ID: id, Fingerprint: fp, Status: "verified", Selected: true, InDiff: true, Severity: "high", Category: "bug", Comment: "Boom", Path: "a.js", Line: 1}
}

// prism killed after any one of its writes around its own post: once GitHub has the review, the restart shows it as
// posted, never posts it again, and brings the summary comment up to date.
func TestKilledAroundAutoPost(t *testing.T) {
	for name, tc := range map[string]struct {
		sticky  bool
		finding bool
	}{"review": {false, true}, "with the summary comment": {true, true}, "nothing new": {false, false}} {
		t.Run(name, func(t *testing.T) {
			p := killEnv(t)
			updateSettings(func(s *Settings) {
				for i := range s.Repos {
					s.Repos[i].Sticky = tc.sticky
				}
			})
			var rv *Review
			killSweep(t, p, func(n int) {
				if n < 0 {
					num := 100 - n
					var fs []*Finding
					if tc.finding {
						fs = append(fs, killFinding("f1", "cccccccccccc"))
					} else { // an earlier review of the pull request was posted: this one has nothing new
						old := killReview(fmt.Sprintf("acme-api-%d-a", num), num)
						old.CreatedAt = time.Now().Add(-time.Hour).Format(time.RFC3339)
						old.Submitted = &Submitted{URL: "u", At: old.CreatedAt, Auto: true}
						putReview(t, old)
					}
					rv = killReview(fmt.Sprintf("acme-api-%d-k", num), num, fs...)
					putReview(t, rv)
					return
				}
				autoPost(rv)
			}, func(n int) {
				r := getReview(rv.ID)
				if p.posts > 1 {
					t.Fatalf("killed after write %d: posted %d times", n, p.posts)
				}
				if p.posts == 1 && (r.Submitted == nil || r.Submitted.URL != p.said["review:"+r.ID] || r.Manual || r.Recovery != nil) {
					t.Fatalf("killed after write %d: on the pull request, but prism shows %+v (manual %v, %+v)", n, r.Submitted, r.Manual, r.Recovery)
				}
				if p.posts == 1 && tc.finding && r.Findings[0].Outcome != "posted" {
					t.Fatalf("killed after write %d: the finding isn't posted: %q", n, r.Findings[0].Outcome)
				}
				if p.posts == 0 && !r.Manual { // killed before the post began: a person's to post
					t.Fatalf("killed after write %d: neither posted nor waiting for a person: %+v", n, r.Submitted)
				}
				if tc.sticky && strings.Contains(p.sticky, "Reviewing") {
					t.Fatalf("killed after write %d: the summary comment still says Reviewing", n)
				}
			})
		})
	}
}

// The same for a person's Post review, and for Post comment after it: what landed shows as posted, as theirs, with the
// text they posted; what didn't stays theirs to press again.
func TestKilledAroundAPersonsPost(t *testing.T) {
	for _, more := range []bool{false, true} {
		t.Run(fmt.Sprintf("more=%v", more), func(t *testing.T) {
			p := killEnv(t)
			var rv *Review
			killSweep(t, p, func(n int) {
				if n < 0 {
					rv = killReview(fmt.Sprintf("acme-api-%d-k", 100-n), 100-n, killFinding("f1", "cccccccccccc"))
					rv.Manual = true
					if more {
						rv.Manual, rv.Submitted = false, &Submitted{URL: "u", At: rv.CreatedAt, Event: "COMMENT"}
					}
					putReview(t, rv)
					return
				}
				if more {
					postMore(rv, map[string]string{"f1": "My words"})
				} else {
					submitReview(rv, "REQUEST_CHANGES", "Mine", map[string]string{"f1": "My words"}, false)
				}
			}, func(n int) {
				r := getReview(rv.ID)
				landed, o := p.posts+p.more, r.Findings[0].Outcome
				if landed > 1 {
					t.Fatalf("killed after write %d: posted %d times", n, landed)
				}
				if (landed == 1) != (o == "posted_edited") {
					t.Fatalf("killed after write %d: %d on the pull request, but the finding shows %q", n, landed, o)
				}
				if !more && ((landed == 1) != (r.Submitted != nil) || (r.Submitted != nil && (r.Submitted.Auto || r.Submitted.Event != "REQUEST_CHANGES"))) {
					t.Fatalf("killed after write %d: %d on the pull request, but prism shows %+v", n, landed, r.Submitted)
				}
			})
		})
	}
}

// The same for a reply in a thread: the restart finds the reply it posted and saves the conversation, without a
// second answer.
func TestKilledAroundAReply(t *testing.T) {
	for _, verdict := range []string{"stand", "agree"} { // agree: prism resolves the thread too
		t.Run(verdict, func(t *testing.T) { killedAroundAReply(t, verdict) })
	}
}

func killedAroundAReply(t *testing.T, verdict string) {
	p := killEnv(t)
	noAsking(t)
	oldHead, oldRun, oldReply, oldResolve, oldWrite, oldLogin, oldFetch, oldQ := prHead, runModel, replyToThread, resolveThread, canWrite, prismLogin, fetchThreads, enqueueThread
	t.Cleanup(func() {
		prHead, runModel, replyToThread, resolveThread, canWrite, prismLogin, fetchThreads, enqueueThread = oldHead, oldRun, oldReply, oldResolve, oldWrite, oldLogin, oldFetch, oldQ
	})
	prHead = func(string, string, int, string) (string, error) { return t.TempDir(), nil }
	prismLogin = func() string { return "prism-bot" }
	canWrite = func(_, _, login string) (bool, error) { return login == "dev", nil }
	runs, replies := 0, 0
	runModel = func(_ context.Context, _ ModelRun, out any) error { // never the same words twice, as a model
		runs++
		return json.Unmarshal([]byte(fmt.Sprintf(`{"verdict":%q,"reply":"Take %d.","lesson":""}`, verdict, runs)), out)
	}
	var th ghThread
	resolveThread = func(string) error {
		if p.killed() {
			return errKilled
		}
		th.IsResolved = true
		th.ResolvedBy = &struct {
			Login string `json:"login"`
		}{"prism-bot"}
		return nil
	}
	fetchThreads = func(string, string, int) (prThreads, error) {
		return prThreads{State: "OPEN", HeadSHA: "h", Threads: []ghThread{th}}, nil
	}
	replyToThread = func(_, _ string, _ int, _ int64, body string) error {
		if p.killed() {
			return errKilled
		}
		replies++
		c := ghThreadComment{DatabaseID: 103, Body: body, CreatedAt: "2026-01-02T00:01:00Z"}
		c.Author.Login = "prism-bot"
		th.Comments.Nodes = append(th.Comments.Nodes, c)
		return nil
	}
	var rv *Review
	var j threadJob
	killSweep(t, p, func(n int) {
		if n < 0 {
			replies = 0
			th = thread("cccccccccccc", false, false, [2]string{"dev", "this can't be null"})
			th.ID, th.Comments.Nodes[0].DatabaseID, th.Comments.Nodes[1].DatabaseID, th.Comments.Nodes[1].CreatedAt = "T1", 101, 102, "2026-01-02T00:00:00Z"
			rv = killReview(fmt.Sprintf("acme-api-%d-k", 100-n), 100-n, killFinding("f1", "cccccccccccc"))
			rv.Findings[0].Outcome, rv.Submitted = "posted", &Submitted{URL: "u"}
			putReview(t, rv)
			j = threadJob{Me: "prism-bot", Review: rv.ID, FP: "cccccccccccc", Kind: "reply", Owner: "acme", Name: "api", Num: rv.PR.Number, Head: "h"}
			workSet("thread", threadTarget(j), threadTitle(j), "running", nil) // as its worker marks it
			return
		}
		runThreadJob(j)
	}, func(n int) {
		id := workID("thread", threadTarget(j)) // the start queued it: let its worker end
		waitUntil(t, "the conversation job", func() bool { w, _ := getWork(id); return w.Status == "done" })
		f := getReview(rv.ID).Findings[0]
		tk := f.Talk
		if replies != 1 || tk == nil || tk.Verdict != verdict || tk.Replies != 1 || tk.HandledID != 102 {
			t.Fatalf("killed after write %d: %d replies, %+v", n, replies, tk)
		}
		if want := map[string]string{"stand": "posted", "agree": "conceded"}[verdict]; f.Outcome != want || tk.Resolved != (verdict == "agree") {
			t.Fatalf("killed after write %d: the finding shows %q, want %q; %+v", n, f.Outcome, want, tk)
		}
	})
}

// A question whose answer was posted just before prism stopped isn't answered again after the restart.
func TestMentionAnswerSurvivesTheStop(t *testing.T) {
	p := killEnv(t)
	p.killed = func() bool { return false }
	var asked []mentionJob
	old := enqueueMention
	t.Cleanup(func() { enqueueMention = old })
	enqueueMention = func(j mentionJob) bool { asked = append(asked, j); return true }
	j := mentionJob{Owner: "acme", Name: "api", Num: 9, CommentID: 55, Event: "issue_comment", By: "dev", Body: "@prism why?"}
	run := func() error {
		workSet("mention", mentionTarget(j), mentionTitle(j), "running", j)
		w, _ := getWork(workID("mention", mentionTarget(j)))
		return retryMention(w)
	}
	if err := run(); err != errLater || len(asked) != 1 {
		t.Fatalf("not answered yet: %v, asked %d times", err, len(asked))
	}
	p.said = map[string]string{"mention:issue_comment:55": "https://github.com/acme/api/pull/9#issuecomment-88"}
	if err := run(); err != nil || len(asked) != 1 {
		t.Fatalf("answered already: %v, asked %d times", err, len(asked))
	}
	j.Edited = true // an edited question's answer is edited in place, even when the stop lost its id
	if err := run(); err != errLater || len(asked) != 2 || answerOf("acme", "api", 9, kindIssueComment, 55) != 88 {
		t.Fatalf("edited question: %v, asked %d times", err, len(asked))
	}
}

// prism's post landed just before the stop, and what autoPost would decide has changed by the restart (a newer review
// of the pull request ended, or runs; posting is held now): the review still shows as posted, with its address.
func TestLandedPostSurvivesWhatChangedSince(t *testing.T) {
	for name, change := range map[string]func(){
		"a newer review is done": func() {
			n := killReview("acme-api-9-n", 9)
			n.CreatedAt = time.Now().Add(time.Minute).Format(time.RFC3339)
			putReview(t, n)
		},
		"a newer review runs": func() {
			n := killReview("acme-api-9-n", 9)
			n.CreatedAt, n.Status = time.Now().Add(time.Minute).Format(time.RFC3339), "running"
			putReview(t, n)
		},
		"posting is held": func() { updateSettings(func(s *Settings) { s.ManualPost = true }) },
	} {
		t.Run(name, func(t *testing.T) {
			p := killEnv(t)
			p.killed = func() bool { return false }
			rv := killReview("acme-api-9-k", 9, killFinding("f1", "cccccccccccc"))
			rv.Recovery = &Recovery{State: "retrying", Reason: "crash"}
			old := killReview("acme-api-9-a", 9) // waited for rv, which speaks for it
			old.CreatedAt, old.Deferred = time.Now().Add(-time.Hour).Format(time.RFC3339), true
			putReview(t, old)
			putReview(t, rv)
			p.on, p.said = map[string]bool{"cccccccccccc": true}, map[string]string{"review:" + rv.ID: "https://github.com/acme/api/pull/9#pullrequestreview-70"}
			postBegin(rv, postIntent{Head: "h"})
			change()
			w, _ := getWork(workID("post", rv.ID))
			runWork(w)
			if s := rv.Submitted; s == nil || s.None != "" || s.URL != p.said["review:"+rv.ID] || rv.Findings[0].Outcome != "posted" || rv.Recovery != nil || rv.Deferred {
				t.Fatalf("on the pull request, but prism shows %+v (%q, %+v)", s, rv.Findings[0].Outcome, rv.Recovery)
			}
			if old.Submitted == nil || old.Deferred || p.posts != 0 {
				t.Fatalf("the review that waited for it: %+v; posted %d times", old.Submitted, p.posts)
			}
		})
	}
}

// A press whose end is unknown (prism stopped twice, or the pull request couldn't be read since): pressed again, it
// is never posted without reading the pull request, and once recorded nothing is left in Problems.
func TestPressInDoubtIsNotRepeated(t *testing.T) {
	for _, more := range []bool{false, true} {
		t.Run(fmt.Sprintf("more=%v", more), func(t *testing.T) {
			p := killEnv(t)
			p.killed = func() bool { return false }
			rv := killReview("acme-api-9-k", 9, killFinding("f1", "cccccccccccc"))
			if more {
				rv.Submitted = &Submitted{URL: "u", At: rv.CreatedAt, Event: "COMMENT"}
			}
			putReview(t, rv)
			pressBegin(rv, pressIntent{Event: "COMMENT", Bodies: map[string]string{"f1": "Boom"}, More: more})
			dbExec(`UPDATE work SET status = 'needs_attention', reason = 'crash_loop' WHERE kind = 'press'`)
			p.on, p.said = map[string]bool{"cccccccccccc": true}, map[string]string{}
			if !more {
				p.said["review:"+rv.ID] = "https://github.com/acme/api/pull/9#pullrequestreview-70"
			}
			press := func() error {
				bodies := map[string]string{"f1": "Boom"}
				if more {
					_, _, err := postMore(rv, bodies)
					return err
				}
				_, err := submitReview(rv, "COMMENT", "Mine", bodies, false)
				return err
			}
			read := postedOnPR
			postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) {
				return nil, nil, &APIError{Status: 502, Msg: "bad gateway"}
			}
			if err := press(); err == nil || p.posts+p.more != 0 {
				t.Fatalf("posted without knowing what is on the pull request: %v, %d posts", err, p.posts+p.more)
			}
			postedOnPR = read
			press()
			if w, _ := getWork(workID("press", rv.ID)); w.Status != "done" || p.posts+p.more != 0 || rv.Findings[0].Outcome != "posted" {
				t.Fatalf("pressed again: the work is %q, %d posts, the finding shows %q", w.Status, p.posts+p.more, rv.Findings[0].Outcome)
			}
		})
	}
}
