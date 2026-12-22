package main

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// attentionCall runs one of the attention routes as w, the way the server does after sign-in.
func attentionCall(t *testing.T, w *who, method, path, body string) (attentionView, error) {
	t.Helper()
	var h handler
	attentionRoutes(func(p string, f handler) {
		if p == method+" "+path {
			h = f
		}
	})
	out, err := h(httptest.NewRecorder(), withWho(httptest.NewRequest(method, path, strings.NewReader(body)), w))
	if err != nil {
		return attentionView{}, err
	}
	return out.(attentionView), nil
}

func attentionAs(t *testing.T, w *who) attentionView {
	t.Helper()
	v, err := attentionCall(t, w, "GET", "/api/attention", "")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func addMsg(t *testing.T, thread string, v any) string {
	t.Helper()
	id, err := addMessage(thread, v)
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10)
}

var (
	attAdmin  = &who{Email: "ada@acme.com", Admin: true}
	attMember = &who{Email: "mo@acme.com"}
)

// Everything only an admin decides waits for every admin, counted per item, and for no member: a learnings proposal,
// nightly dreaming's open items, a map link, a repository chat's rule suggestion, a lesson asked on GitHub that came
// back to an admin, and a link the index suggested.
func TestAttentionAdminItems(t *testing.T) {
	testHome(t)
	now := time.Now().Format(time.RFC3339)
	rule := addMsg(t, learnThread("Acme", "API"), LearnMsg{Role: "prism", At: now, Text: "Keep it?",
		Proposal: &RuleProposal{Status: "pending", Changes: []RuleChange{{Op: "add", Text: "a"}, {Op: "add", Text: "b"}}}})
	dream := addMsg(t, learnThread("acme", "api"), LearnMsg{Role: "prism", At: now, Source: "dream",
		Proposal: &RuleProposal{Status: "pending", PerItem: true, Changes: []RuleChange{{Op: "add", Text: "x"}, {Op: "add", Text: "y", Status: "kept"}, {Op: "share_move", Text: "z", Status: "pending"}}}})
	addMsg(t, learnThread("acme", "api"), LearnMsg{Role: "prism", At: now, Proposal: &RuleProposal{Status: "applied", Changes: []RuleChange{{Op: "add", Text: "old"}}}})
	addMsg(t, mapThread, MapMsg{Role: "prism", At: now, Proposals: []LinkProposal{{Op: "add", From: "acme/web", To: "acme/api", Status: "pending"}, {Op: "add", Status: "dismissed"}}})
	addMsg(t, repoChatThread("acme", "web"), RepoChatMsg{Role: "prism", At: now, Text: "x", RuleSuggestion: "Check the cache"})
	addMsg(t, repoChatThread("acme", "web"), RepoChatMsg{Role: "prism", At: now, Text: "y", RuleSuggestion: "Sent already", RuleSent: &RuleSent{ID: "1", At: now}})
	if err := dbExec(`INSERT INTO lesson_asks (held_id, repo, number, state, body) VALUES (1, 'acme/api', 3, 'admin', '{}'), (2, 'acme/api', 4, 'asking', '{}')`); err != nil {
		t.Fatal(err)
	}
	if err := dbExec(`INSERT INTO repo_edges (from_repo, to_repo, kind, status) VALUES ('acme/web', 'acme/api', 'suggested', 'suggested')`); err != nil {
		t.Fatal(err)
	}

	v := attentionAs(t, attAdmin)
	l := v.Chats["repo:acme/api"]
	if l == nil || l.Waiting != 3 || strings.Join(l.IDs, ",") != rule+","+dream || l.Repo != "acme/api" {
		t.Fatalf("learnings chat = %+v, want 3 waiting (one proposal, two open dreaming items) in messages %s,%s", l, rule, dream)
	}
	if v.Chats["map"].Waiting != 1 || v.Chats["repochat:acme/web"].Waiting != 1 || v.Chats["asks:acme/api"].Waiting != 1 || v.Chats["links"].Waiting != 1 {
		t.Fatalf("chats = %s", attJSON(v.Chats))
	}
	if v.Total != 7 || v.Learnings != 4 || v.Repos["acme/api"] != 4 || v.Repos["acme/web"] != 1 {
		t.Fatalf("total %d learnings %d repos %v, want 7, 4, acme/api 4 and acme/web 1", v.Total, v.Learnings, v.Repos)
	}
	if m := attentionAs(t, attMember); m.Total != 0 || len(m.Chats) != 0 {
		t.Fatalf("a member was shown admin-only items: %s", attJSON(m))
	}
	// one query, however many chats: no request storms on the server side either
	before := dbQueries.Load()
	attentionAs(t, attAdmin)
	if n := dbQueries.Load() - before; n != 1 {
		t.Fatalf("GET /api/attention sent %d statements, want 1", n)
	}
}

// What prism proposes in a review's chat waits for the person who asked, admin or not, and for nobody else; it
// clears as soon as it is decided, from the chat or anywhere else.
func TestAttentionReviewChatAsker(t *testing.T) {
	testHome(t)
	putReview(t, &Review{ID: "rv1", Status: "done", PR: PRInfo{Owner: "Acme", Repo: "Web", Number: 7}})
	th, now := "review:rv1", time.Now().Format(time.RFC3339)
	addMsg(t, th, ChatMsg{Role: "user", By: attMember.Email, At: now, Text: "is this right?"})
	ans := addMsg(t, th, ChatMsg{Role: "prism", At: now, Text: "No.", Proposals: []FindingProposal{{Op: "withdraw", Status: "pending"}, {Op: "rerun", Status: "pending"}}})

	v := attentionAs(t, attMember)
	c := v.Chats[th]
	if c == nil || c.Waiting != 2 || c.IDs[0] != ans || c.Repo != "acme/web" || v.Repos["acme/web"] != 2 || v.Learnings != 0 {
		t.Fatalf("asker = %s, want 2 waiting in %s for acme/web", attJSON(v), ans)
	}
	if a := attentionAs(t, attAdmin); a.Chats[th] != nil {
		t.Fatalf("an admin who didn't ask was shown the review chat's proposals: %s", attJSON(a))
	}
	if o := attentionAs(t, &who{Email: "other@acme.com"}); o.Total != 0 {
		t.Fatalf("another member was shown them: %s", attJSON(o))
	}
	// decided: one dismissed, then the other applied
	id, _ := strconv.ParseInt(ans, 10, 64)
	m := &ChatMsg{}
	getMessage(th, id, m)
	m.Proposals[0].Status = "dismissed"
	updateMessage(th, id, m)
	if v := attentionAs(t, attMember); v.Chats[th].Waiting != 1 {
		t.Fatalf("after one decision: %s, want 1 waiting", attJSON(v))
	}
	m.Proposals[1].Status = "applied"
	updateMessage(th, id, m)
	if v := attentionAs(t, attMember); v.Total != 0 || v.Chats[th] != nil {
		t.Fatalf("after both decisions: %s, want nothing waiting", attJSON(v))
	}
}

// Unread is per person and per chat, in the database: only prism's messages after the last one the person saw, only
// in chats they opened, never going back; marking a chat read again (two tabs, a retry) changes nothing.
func TestAttentionUnread(t *testing.T) {
	testHome(t)
	th, now := learnThread("acme", "api"), time.Now().Format(time.RFC3339)
	first := addMsg(t, th, LearnMsg{Role: "prism", At: now, Text: "first"})
	if v := attentionAs(t, attMember); len(v.Chats) != 0 {
		t.Fatalf("a chat never opened counts as unread: %s", attJSON(v))
	}
	v, err := attentionCall(t, attMember, "POST", "/api/attention/read", `{"chat":"repo:Acme/API"}`)
	if err != nil || len(v.Chats) != 0 {
		t.Fatalf("after opening: %v %s", err, attJSON(v))
	}
	seen := addMsg(t, th, LearnMsg{Role: "user", By: attMember.Email, At: now, Text: "why?"})
	addMsg(t, th, LearnMsg{Role: "prism", At: now, Text: "because"})
	addMsg(t, th, LearnMsg{Role: "prism", At: now, Text: "and also"})
	v = attentionAs(t, attMember)
	if c := v.Chats[th]; c == nil || c.Unread != 2 || c.Waiting != 0 || v.Unread != 1 || v.Total != 0 || strconv.FormatInt(c.Read, 10) != first {
		t.Fatalf("after two answers: %s, want 2 unread after message %s", attJSON(v), first)
	}
	if a := attentionAs(t, attAdmin); len(a.Chats) != 0 {
		t.Fatalf("another person's reading leaked: %s", attJSON(a))
	}
	// read up to the user's message only, then the whole chat; then an older id again doesn't go back
	if v, _ = attentionCall(t, attMember, "POST", "/api/attention/read", `{"chat":"repo:acme/api","id":"`+seen+`"}`); v.Chats[th].Unread != 2 {
		t.Fatalf("read up to %s: %s", seen, attJSON(v))
	}
	for range 2 {
		if v, _ = attentionCall(t, attMember, "POST", "/api/attention/read", `{"chat":"repo:acme/api","id":"999999999"}`); len(v.Chats) != 0 {
			t.Fatalf("read to the end: %s", attJSON(v))
		}
	}
	if v, _ = attentionCall(t, attMember, "POST", "/api/attention/read", `{"chat":"repo:acme/api","id":"`+seen+`"}`); len(v.Chats) != 0 {
		t.Fatalf("an older id took the last read back: %s", attJSON(v))
	}
	if _, err := attentionCall(t, attMember, "POST", "/api/attention/read", `{"chat":"settings"}`); err == nil || !strings.Contains(err.Error(), "chat must be") {
		t.Fatalf("an unknown chat: %v", err)
	}
}

func attJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
