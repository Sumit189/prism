package main

// Chat with a pull request: a conversation in the app (the Chat panel on the review's Review tab) about one review.
// Everyone who opens the review sees the same conversation; its messages are rows of the messages table (thread
// "review:<id>"). A message may be about one finding ("Ask about this": finding_id). prism's answer may carry
// proposals to withdraw, correct or add a finding, or to run the review again with the team's notes; they are
// validated here and applied or dismissed by a person in rvchat.go.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ChatMsg struct {
	ID   string `json:"id,omitempty"` // the message's row id, as served (pages.go); not stored in the body
	Role string `json:"role"`         // user | prism
	By   string `json:"by,omitempty"`
	At   string `json:"at"`
	Text string `json:"text"`
	// the names of files attached to a question; the files themselves are not kept
	Files []string `json:"files,omitempty"`
	// FindingID: the finding a person's message is about ("Ask about this")
	FindingID string `json:"finding_id,omitempty"`
	// Proposals: what prism's answer proposes to change in the review (rvchat.go), each pending until a person who may
	// post the review applies or dismisses it
	Proposals []FindingProposal `json:"proposals,omitempty"`
}

const (
	chatPage       = 50   // messages per page of a review's chat
	chatHistory    = 12   // messages the model sees
	maxChatMessage = 4000 // characters in one question
)

var chatLocks sync.Map // review id -> *sync.Mutex: one answer at a time, in order

func chatThread(rv *Review) string { return "review:" + rv.ID }

// chatPageOf is one page of the review's chat (pages.go) as the API serves it: {messages, next_cursor}.
func chatPageOf(rv *Review, p histPage) map[string]any {
	ms, next := threadPage(chatThread(rv), p, func(m *ChatMsg, id int64) { m.ID = strconv.FormatInt(id, 10) })
	return map[string]any{"messages": ms, "next_cursor": next}
}

// reviewDigest is what the review found, for the prompt: the summary and every finding with its id and verdict. The
// caller holds rv.mu.
func reviewDigest(rv *Review) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Risk: %s. %s\n%s\n", orDash(rv.Risk), rv.RiskReason, rv.Summary)
	if rv.Submitted != nil {
		b.WriteString("This review is already posted (or settled) on GitHub: findings can't be added to it.\n")
	}
	for _, f := range rv.Findings {
		fmt.Fprintf(&b, "- %s [%s, %s %s] %s:%s %s", f.ID, f.Status, f.Severity, f.Category, f.Path, lineRange(f), f.Title)
		if postedOutcome(f.Outcome) {
			fmt.Fprintf(&b, " (posted on GitHub: %s)", f.Outcome)
		} else if f.Outcome != "" {
			fmt.Fprintf(&b, " (%s)", f.Outcome)
		}
		if f.Source == "chat" {
			b.WriteString(" (added from this chat)")
		}
		if f.Withdrawn != nil {
			fmt.Fprintf(&b, " (withdrawn: %s)", flatLine(f.Withdrawn.Reason, 200))
		}
		b.WriteString("\n")
	}
	return untrustedText(clip(b.String(), 12000))
}

// findingContext is the finding a message is about, for the prompt; "" when there is none. The caller holds rv.mu.
func findingContext(rv *Review, id string) string {
	for _, f := range rv.Findings {
		if f.ID != id {
			continue
		}
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false) // keep `=>`, `&&` and `<` readable for the model
		enc.SetIndent("", " ")
		enc.Encode(map[string]any{"id": f.ID, "path": f.Path, "line": f.Line, "start_line": f.StartLine, "title": f.Title,
			"severity": f.Severity, "category": f.Category, "body": f.Body, "suggestion": f.Suggestion, "status": f.Status,
			"verifier_reason": f.VerifierReason, "posted": postedOutcome(f.Outcome)})
		return "Their message is about this finding of the review (" + f.ID + "):\n<finding>\n" + untrustedText(strings.TrimSpace(b.String())) + "\n</finding>"
	}
	return ""
}

// chatTree: the review's checkout when it is still there, otherwise the PR head checked out again.
func chatTree(rv *Review) (string, error) {
	if _, err := os.Stat(rv.tree()); err == nil {
		return rv.tree(), nil
	}
	rv.mu.Lock()
	o, n, num, head := rv.PR.Owner, rv.PR.Repo, rv.PR.Number, rv.PR.HeadSHA
	rv.mu.Unlock()
	if head == "" {
		return "", codeErr{409, "this review has no checkout to read; re-run it"}
	}
	return prHead(o, n, num, head)
}

func talkRoutes(api registrar) {
	api("GET /api/reviews/{id}/chat", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		p, err := histPageOf(r, chatPage)
		if err != nil {
			return nil, err
		}
		return chatPageOf(rv, p), nil
	})

	api("POST /api/reviews/{id}/chat", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Message     string       `json:"message"`
			Attachments []Attachment `json:"attachments"`
			FindingID   string       `json:"finding_id"` // "Ask about this": the finding the message is about
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		msg := strings.TrimSpace(in.Message)
		if msg == "" && len(in.Attachments) == 0 {
			return nil, codeErr{400, "empty message"}
		}
		if len([]rune(msg)) > maxChatMessage {
			return nil, codeErr{400, fmt.Sprintf("keep a message under %d characters", maxChatMessage)}
		}
		if in.FindingID != "" {
			rv.mu.Lock()
			known := findingByID(rv, in.FindingID) != nil
			rv.mu.Unlock()
			if !known {
				return nil, codeErr{400, "unknown finding " + in.FindingID}
			}
		}
		attDir, attNote, files, cleanup, err := saveAttachments(in.Attachments)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		if msg == "" {
			msg = "(see the attached files)"
		}
		if why := overBudget(); why != "" { // like every other chat: the month's budget is spent
			return nil, codeErr{429, why}
		}
		release, err := startInteractive()
		if err != nil {
			return nil, err
		}
		defer release()
		mu, _ := chatLocks.LoadOrStore(rv.ID, &sync.Mutex{})
		mu.(*sync.Mutex).Lock()
		defer mu.(*sync.Mutex).Unlock()
		rv.borrow()
		defer rv.giveBack()
		tree, err := chatTree(rv)
		if err != nil {
			return nil, err
		}
		hist := threadMessages[ChatMsg](chatThread(rv), chatHistory, nil)
		var hb strings.Builder
		for _, m := range hist[max(0, len(hist)-chatHistory):] {
			who := "prism (you)"
			if m.Role == "user" {
				who = orDash(m.By)
			}
			about := ""
			if m.FindingID != "" {
				about = " (about " + m.FindingID + ")"
			}
			fmt.Fprintf(&hb, "[%s] %s%s: %s\n", m.At, who, about, untrustedText(clipRunes(m.Text, 2000)))
			for _, p := range m.Proposals {
				fmt.Fprintf(&hb, "(you proposed: %s %s, %s)\n", p.Op, orDash(p.FindingID), p.Status)
			}
			if len(m.Files) > 0 { // gone now: only their names are kept
				fmt.Fprintf(&hb, "(attached then, no longer available: %s)\n", untrustedText(strings.Join(m.Files, ", ")))
			}
			hb.WriteString("\n")
		}
		if hb.Len() == 0 {
			hb.WriteString("(this is the first message)\n")
		}
		rv.mu.Lock()
		vars := map[string]string{"title": untrustedText(rv.PR.Title), "repo": rv.PR.Owner + "/" + rv.PR.Repo, "num": fmt.Sprint(rv.PR.Number),
			"author": orDash(rv.PR.Author), "out": rv.dir(), "review": reviewDigest(rv), "history": hb.String(), "message": untrustedText(msg), "related": "", "attachments": attNote,
			"finding": findingContext(rv, in.FindingID), "by": untrustedText(flatLine(requester(r), 120))}
		related := append([]Related(nil), rv.Related...)
		rv.mu.Unlock()
		rdirs := chatRelatedDirs(rv, related)
		dirs := append([]string{rv.dir()}, rdirs...)
		if attDir != "" {
			dirs = append(dirs, attDir)
		}
		if len(rdirs) > 0 {
			vars["related"] = "Related repositories are checked out read-only at: " + strings.Join(rdirs, ", ")
			rv.mu.Lock()
			for _, x := range rv.Related {
				if x.DirAt != "" && slices.Contains(rdirs, x.Dir) {
					vars["related"] += fmt.Sprintf(". %s is at %s, not %s that the review read (that commit is gone)", x.Repo, shortSHA(x.DirAt), shortSHA(x.Head))
				}
			}
			rv.mu.Unlock()
		}
		by := requester(r)
		var out talkAnswer
		err = runModel(r.Context(), ModelRun{
			Prompt: fill(prompt("talk.md"), vars), Schema: talkSchema, Dir: tree, AddDirs: dirs, MaxTurns: 30, Timeout: 6 * time.Minute,
			Effort: "medium", MaxBudgetUSD: 1.5, Log: filepath.Join(rv.dir(), "run-chat.jsonl"),
			Activity: func(a string) { rv.emit(Event{Agent: "chat", Activity: a}) },
		}, &out)
		if err != nil {
			return nil, err
		}
		props := cleanFindingProposals(rv, out.Proposals, tree)
		now := time.Now().Format(time.RFC3339)
		for _, m := range []ChatMsg{{Role: "user", By: by, At: now, Text: msg, Files: files, FindingID: in.FindingID}, {Role: "prism", At: now, Text: out.Answer, Proposals: props}} {
			if _, err := addMessage(chatThread(rv), m); err != nil {
				return nil, err
			}
		}
		return chatPageOf(rv, histPage{Limit: chatPage}), nil
	})
}

// chatRelatedDirs: the review's related checkouts, checked out again at the commit the review read when they were
// cleaned up since.
func chatRelatedDirs(rv *Review, rs []Related) []string {
	var out []string
	now := time.Now()
	for i, r := range rs {
		dir := r.Dir
		if _, err := os.Stat(dir); dir != "" && err == nil {
			os.Chtimes(dir, now, now) // in use: not cleaned up mid-conversation
		} else {
			o, n, ok := strings.Cut(r.Repo, "/")
			if !ok {
				continue
			}
			d, at, err := relatedTreeAt(o, n, r.Head)
			if err != nil {
				continue
			}
			dir = d
			rv.mu.Lock() // remembered, so the next message doesn't fetch again
			if i < len(rv.Related) && rv.Related[i].Repo == r.Repo {
				rv.Related[i].Dir = d
				rv.Related[i].DirAt = ""
				if at != r.Head { // the review's commit is gone: Head stays what it read, DirAt what is there now
					rv.Related[i].DirAt = at
				}
			}
			rv.mu.Unlock()
			rv.save()
		}
		if !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	return out
}
