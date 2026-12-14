package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type slackSpy struct {
	sync.Mutex
	calls []string // method: text
}

func (s *slackSpy) texts() string { s.Lock(); defer s.Unlock(); return strings.Join(s.calls, "\n") }

func slackEnv(t *testing.T) (http.Handler, *slackSpy, *[]reviewOpts) {
	t.Helper()
	h, _, launched := hookEnv(t)
	updateSettings(func(s *Settings) { // reviews from Slack are off unless an admin turns them on per repository
		for i := range s.Repos {
			s.Repos[i].Slack = true
		}
	})
	spy := &slackSpy{}
	old := slackAPI
	slackAPI = func(token, method string, body, out any) error {
		spy.Lock()
		defer spy.Unlock()
		if m, ok := body.(map[string]any); ok {
			spy.calls = append(spy.calls, method+": "+fmt.Sprint(m["text"]))
		} else {
			spy.calls = append(spy.calls, method)
		}
		if method == "auth.test" && token != "xoxb-good-token-123" {
			return fmt.Errorf("slack auth.test: invalid_auth")
		}
		return nil
	}
	t.Cleanup(func() { slackAPI = old })
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "PUT", "/api/integrations/slack", `{"bot_token":"xoxb-bad","signing_secret":"0123456789abcdef0123"}`, tok); w.Code != 400 {
		t.Fatalf("bad bot token saved: %d", w.Code)
	}
	if w := do(t, h, "PUT", "/api/integrations/slack", `{"bot_token":"xoxb-good-token-123","signing_secret":"0123456789abcdef0123"}`, tok); w.Code != 200 || strings.Contains(w.Body.String(), "xoxb-good") || strings.Contains(w.Body.String(), "0123456789abcdef0123") {
		t.Fatalf("save slack: %d %s", w.Code, w.Body)
	}
	return h, spy, launched
}

func slackPost(t *testing.T, h http.Handler, body string, at time.Time) (int, string) {
	t.Helper()
	ts := fmt.Sprint(at.Unix())
	mac := hmac.New(sha256.New, []byte("0123456789abcdef0123"))
	fmt.Fprintf(mac, "v0:%s:%s", ts, body)
	w := do(t, h, "POST", "/hooks/slack", body, map[string]string{"X-Slack-Request-Timestamp": ts, "X-Slack-Signature": "v0=" + hex.EncodeToString(mac.Sum(nil))})
	return w.Code, w.Body.String()
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200 && !ok(); i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if !ok() {
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestSlackMentions(t *testing.T) {
	h, spy, launched := slackEnv(t)
	if code, body := slackPost(t, h, `{"type":"url_verification","challenge":"abc"}`, time.Now()); code != 200 || !strings.Contains(body, "abc") {
		t.Fatalf("challenge: %d %s", code, body)
	}
	if code, _ := slackPost(t, h, `{"type":"url_verification","challenge":"abc"}`, time.Now().Add(-10*time.Minute)); code != 401 {
		t.Fatalf("replayed request accepted: %d", code)
	}
	mention := func(id, text string) string {
		return fmt.Sprintf(`{"type":"event_callback","event_id":%q,"event":{"type":"app_mention","user":"U1","text":%q,"channel":"C1","ts":"1.1"}}`, id, text)
	}
	slackPost(t, h, mention("E1", "<@UBOT> review please"), time.Now())
	waitFor(t, "help reply", func() bool { return strings.Contains(spy.texts(), "Mention me with a pull request link") })
	slackPost(t, h, mention("E2", "<@UBOT> review <https://github.com/evil/repo/pull/1>"), time.Now())
	waitFor(t, "refusal", func() bool {
		return strings.Contains(spy.texts(), "reviews from Slack aren't turned on for this repository")
	})
	slackPost(t, h, mention("E3", "<@UBOT> review quick <https://github.com/acme/api/pull/12|acme/api#12>"), time.Now())
	slackPost(t, h, mention("E3", "<@UBOT> review quick <https://github.com/acme/api/pull/12|acme/api#12>"), time.Now()) // a Slack retry
	waitFor(t, "review start", func() bool {
		return strings.Contains(spy.texts(), "Reviewing <https://github.com/acme/api/pull/12|acme/api#12>")
	})
	if len(*launched) != 1 || (*launched)[0].Depth != "quick" || (*launched)[0].Trigger.Slack.ThreadTS != "1.1" {
		t.Fatalf("launches: %+v", *launched)
	}
}

// Slack can ask for a review only of a repository whose Slack switch is on, only from the workspace prism's app
// was connected in, and a refusal says nothing about prism's internals.
func TestSlackRepoSwitchAndWorkspace(t *testing.T) {
	h, spy, launched := slackEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "PUT", "/api/repos/acme/api", `{"on_demand":true}`, tok); w.Code != 200 { // the form without the switch: off
		t.Fatalf("repo settings: %d %s", w.Code, w.Body)
	}
	if c, _ := repoConfig("acme", "api"); !c.OnDemand || c.Slack {
		t.Fatalf("slack switch: %+v", c)
	}
	mention := func(id, team, text string) string {
		return fmt.Sprintf(`{"type":"event_callback","team_id":%q,"event_id":%q,"event":{"type":"app_mention","user":"U1","user_team":%q,"text":%q,"channel":"C1","ts":"1.1"}}`, team, id, team, text)
	}
	slackPost(t, h, mention("S1", "T1", "<@UBOT> review <https://github.com/acme/api/pull/12>"), time.Now())
	waitFor(t, "refusal", func() bool {
		return strings.Contains(spy.texts(), "reviews from Slack aren't turned on for this repository")
	})
	if len(*launched) != 0 {
		t.Fatalf("a review started with Slack off: %+v", *launched)
	}
	if w := do(t, h, "PUT", "/api/repos/acme/api", `{"on_demand":true,"slack":true}`, tok); w.Code != 200 {
		t.Fatalf("repo settings: %d %s", w.Code, w.Body)
	}
	// another workspace (the app installed there too, or a shared channel's other side): ignored
	updateSettings(func(s *Settings) { s.Slack.TeamID = "T1" })
	slackPost(t, h, mention("S2", "T2", "<@UBOT> review <https://github.com/acme/api/pull/12>"), time.Now())
	if got := slackSlash(slashCmd{Text: "review <https://github.com/acme/api/pull/12>", User: "U9", Channel: "C9", Team: "T2"}); !strings.Contains(fmt.Sprint(got["text"]), "only answers the Slack workspace") {
		t.Fatalf("slash from another workspace: %v", got)
	}
	time.Sleep(50 * time.Millisecond)
	if len(*launched) != 0 {
		t.Fatalf("another workspace started a review: %+v", *launched)
	}
	// ours: started; a refusal is the neutral reply, never the raw error
	slackPost(t, h, mention("S3", "T1", "<@UBOT> review <https://github.com/acme/api/pull/12>"), time.Now())
	waitFor(t, "review start", func() bool { return strings.Contains(spy.texts(), "Reviewing <https://github.com/acme/api/pull/12") })
	if len(*launched) != 1 { // read after the reply: the launch happened before it
		t.Fatalf("launches: %+v", *launched)
	}
	old := fetchPR
	t.Cleanup(func() { fetchPR = old })
	fetchPR = func(string, string, int) (*ghPR, error) { return &ghPR{State: "closed"}, nil }
	slackPost(t, h, mention("S4", "T1", "<@UBOT> review <https://github.com/acme/api/pull/13>"), time.Now())
	waitFor(t, "closed refusal", func() bool {
		return strings.Contains(spy.texts(), "I didn't start a review of <https://github.com/acme/api/pull/13|acme/api#13>: Not started:")
	})
}

func TestSlackRequestParsing(t *testing.T) {
	refs, depth := slackRequest("<@U1> review <https://github.com/a/b/pull/3|this> and c/d#4, standard; again <https://github.com/a/b/pull/3>")
	if len(refs) != 2 || refs[0] != [3]string{"a", "b", "3"} || refs[1] != [3]string{"c", "d", "4"} || depth != "standard" {
		t.Fatalf("refs %v depth %q", refs, depth)
	}
	r := &Review{ID: "x", Status: "done", Risk: "high", Summary: "<!channel> breaks <b>", PR: PRInfo{URL: "https://github.com/a/b/pull/3", Owner: "a", Repo: "b", Number: 3},
		Findings: []*Finding{{Status: "verified", Severity: "high", Title: "uses <@U123>", Path: "x.js", Line: 2}}}
	r.Stats.Verified = 1
	if out := renderSlack(r); strings.Contains(out, "<!channel>") || strings.Contains(out, "<@U123>") || !strings.Contains(out, "*High*") {
		t.Fatalf("slack text not escaped:\n%s", out)
	}
}
