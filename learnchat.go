package main

// The learnings chat: one conversation per repository, on the Learnings page, about the rules prism follows there.
// People tell prism what it missed ("#42 shipped a bug: deleting a missing user said ok"), paste a reviewer's
// comment, ask why a rule exists or ask it to tidy the rules up. prism reads the code (the PR's head when the
// conversation is about a PR, else the default branch), and the page shows what it reads and thinks while it works.
// It answers and may propose changes: rules to add, edit or remove, and a regression case for `prism eval`.
// Nothing changes until an admin confirms; they can untick or reword each change first.
//
// Learning from merged PRs (merged.go) posts here too: what prism missed in a merged PR's resolved review threads
// arrives as a prism message with its proposal, waiting for the same confirmation.
//
// Stored at learnings/<owner>/<repo>.chat.json. A running answer lives in memory (learnRuns) until it is saved.

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type LearnMsg struct {
	ID       string        `json:"id"`
	Role     string        `json:"role"` // user | prism
	By       string        `json:"by,omitempty"`
	At       string        `json:"at"`
	Text     string        `json:"text"`
	Files    []string      `json:"files,omitempty"`  // names of attached files; the files are not kept
	PR       int           `json:"pr,omitempty"`     // the pull request the message is about
	Steps    []LearnStep   `json:"steps,omitempty"`  // what prism read and thought while answering
	Secs     int           `json:"secs,omitempty"`   // how long the answer took
	Source   string        `json:"source,omitempty"` // merged | reply: posted by prism on its own
	Key      string        `json:"key,omitempty"`    // what an automatic post is about, so it is posted once
	Error    string        `json:"error,omitempty"`
	Proposal *RuleProposal `json:"proposal,omitempty"`
	Auto     *LearnAuto    `json:"auto,omitempty"` // applied automatically (learnauto.go), with Undo
}

// LearnStep is one line of prism's live work: K is "read" (a tool call or a step prism took) or "think".
type LearnStep struct {
	K string `json:"k"`
	T string `json:"t"`
}

type RuleChange struct {
	Op          string `json:"op"`             // add | edit | remove
	Old         string `json:"old,omitempty"`  // edit and remove: the rule's text when proposed, to find it again
	Text        string `json:"text,omitempty"` // add and edit: the new text
	Why         string `json:"why"`
	Category    string `json:"category,omitempty"`
	Severity    string `json:"severity,omitempty"`    // the finding's, when a lesson came from one (protectedKind)
	Fingerprint string `json:"fingerprint,omitempty"` // the finding a lesson came from
	// Protected: a lesson about a check that protects users (proposeFromReply: security, data, a high-severity bug,
	// or a protected topic): only an admin applies it, unless "Also apply security, data..." is on
	Protected bool `json:"protected,omitempty"`
	// Nightly dreaming's items (dream_passes.go), each decided on its own: Key is stable across nights, Pass the
	// switch that asked, Proof what Go checked (file:line, a commit, a pull request), Data what an op other than a
	// rule change needs (a link's id, a repository). Status is pending, kept or discarded, by whom and when.
	Key    string            `json:"key,omitempty"`
	Pass   string            `json:"pass,omitempty"`
	Proof  []string          `json:"proof,omitempty"`
	Data   map[string]string `json:"data,omitempty"`
	Status string            `json:"status,omitempty"`
	By     string            `json:"by,omitempty"`
	At     string            `json:"at,omitempty"`
	// main is the main branch the confirm route checked out before it took the chat lock (a catalog item's evidence
	// is checked there again, applyCatalogFact); never stored
	main *mainCheckout
	// meta is the version record of an item applied automatically (learnauto.go); never stored
	meta *ruleMeta
}

type Regression struct {
	PR        int    `json:"pr"`
	ReviewID  string `json:"review_id"`
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

type RuleProposal struct {
	Status     string       `json:"status"` // pending | applied | discarded
	Changes    []RuleChange `json:"changes"`
	Regression *Regression  `json:"regression,omitempty"`
	From       string       `json:"from"`                // the provenance new rules get
	By         string       `json:"by,omitempty"`        // who decided
	At         string       `json:"at,omitempty"`        // when
	Kept       []RuleChange `json:"kept,omitempty"`      // what was applied, as reworded
	EvalCase   string       `json:"eval_case,omitempty"` // the eval case's name
	Import     *RuleImport  `json:"import,omitempty"`    // set for an import from files (learnimport.go): a whole new document
	PerItem    bool         `json:"per_item,omitempty"`  // nightly dreaming: each change is kept, reworded or discarded on its own
}

const (
	maxLearnChat  = 300 // messages read at once inside prism (the model's history, marking an import undone)
	learnChatPage = 50  // messages per page the API serves
)

var learnChatMu sync.Mutex // one decision on a repository's proposals at a time

func learnThread(o, n string) string { return "repo:" + repoKey(o, n) }

func loadLearnChat(o, n string) []LearnMsg {
	return threadMessages(learnThread(o, n), maxLearnChat, func(m *LearnMsg, id int64) { m.ID = strconv.FormatInt(id, 10) })
}

// learnChatPageOf is one page of the repository's learnings chat (pages.go): {messages, next_cursor}, with the
// answer being worked on as running.
func learnChatPageOf(o, n string, p histPage) map[string]any {
	ms, next := threadPage(learnThread(o, n), p, func(m *LearnMsg, id int64) { m.ID = strconv.FormatInt(id, 10) })
	out := map[string]any{"messages": ms, "next_cursor": next}
	if v, ok := learnRuns.Load(repoKey(o, n)); ok {
		out["running"] = v.(*chatRun).view()
	}
	return out
}

// appendLearnChat stores a message and returns it with its id.
func appendLearnChat(o, n string, m LearnMsg) (LearnMsg, error) {
	m.ID = ""
	id, err := addMessage(learnThread(o, n), m)
	m.ID = strconv.FormatInt(id, 10)
	return m, err
}

// ----- the rules as Claude sees them, and changing them -----

// provRe (dream.go) finds a rule line's provenance comment.

// ruleText is a rule line's text: the "- " and the provenance comment left out.
func ruleText(line string) string {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "- ") {
		return ""
	}
	return strings.TrimSpace(provRe.ReplaceAllString(t[2:], ""))
}

// rulesList is the repository's rules in order, by text: parseLearnings' items, the one reading of the rules (a
// bullet's indented continuation lines are part of it, "* " bullets are rules too), as dreaming and needsAdmin see them.
func rulesList(doc string) []string {
	var out []string
	for _, it := range parseLearnings(doc).items {
		if it.Text != "" {
			out = append(out, it.Text)
		}
	}
	return out
}

// ruleSpan finds the rule whose text is text (rulesList's) in lines: it is lines[start:end], or start is -1.
func ruleSpan(lines []string, text string) (start, end int) {
	if text != "" {
		for _, it := range parseLearnings(strings.Join(lines, "\n")).items {
			if it.Text == text {
				return it.start, it.end
			}
		}
	}
	return -1, -1
}

// spanText is a rule's lines as one line: each trimmed, joined by a space (its provenance comment at the end).
func spanText(lines []string) string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimSpace(l)
	}
	return strings.Join(out, " ")
}

func numberedRules(rs []string) string {
	if len(rs) == 0 {
		return "(no rules yet)"
	}
	var b strings.Builder
	for i, r := range rs {
		fmt.Fprintf(&b, "R%d: %s\n", i+1, r)
	}
	return b.String()
}

// applyRuleChanges edits and removes rules (found by their text, so a rule that changed since is an error, not a
// wrong edit) and adds new ones with the provenance from, as a learnings chat change. Removed rules go to the archive
// with the reason.
func applyRuleChanges(o, n string, cs []RuleChange, from string) error {
	_, err := applyRuleChangesAs(o, n, cs, from, ruleMeta{Source: srcChat, PRs: prsIn(from), Note: "From the learnings chat"})
	return err
}

// applyRuleChangesAs is applyRuleChanges as one version recording m (learnversions.go), whatever the changes are;
// archived rules are headed with m.Note. It returns the version (0: nothing changed).
func applyRuleChangesAs(o, n string, cs []RuleChange, from string, m ruleMeta) (int64, error) {
	now := time.Now().Format(time.RFC3339)
	var removed []string
	learningsMu.Lock()
	id, err := changeRules(repoKey(o, n), m, func(cur string) (string, error) {
		lines := strings.Split(cur, "\n")
		removed = nil
		for _, c := range cs {
			if c.Op == "add" {
				continue
			}
			at, end := ruleSpan(lines, c.Old) // the whole rule: a wrapped bullet is edited or removed with its continuation
			if at < 0 {
				return cur, codeErr{409, fmt.Sprintf("the rule “%s” changed since prism proposed this. Ask prism again.", clipRunes(c.Old, 80))}
			}
			switch c.Op {
			case "edit":
				prov := "from learnings chat" // a line with no provenance says where this edit came from
				if from != "" {
					prov = "from " + from
				}
				if pm := provRe.FindStringSubmatch(spanText(lines[at:end])); pm != nil {
					prov = strings.TrimSpace(pm[1])
					if !m.Auto && m.By != "" && m.By != "prism" { // a person's wording now: their rule
						prov = personsProv(prov)
					}
				}
				lines = slices.Replace(lines, at, end, fmt.Sprintf("- %s <!-- %s edited=%s -->", safeRule(c.Text), prov, now))
			case "remove":
				removed = append(removed, fmt.Sprintf("%s <!-- removed: %s -->", spanText(lines[at:end]), strings.Join(strings.Fields(c.Why), " ")))
				lines = append(lines[:at], lines[end:]...)
			}
		}
		out := strings.Join(lines, "\n")
		for _, c := range cs {
			if c.Op == "add" {
				if slices.Contains(rulesList(out), safeRule(c.Text)) { // already a rule (two proposals said the same): not twice
					continue
				}
				if out != "" && !strings.HasSuffix(out, "\n") { // a hand edit without a final newline gets one first
					out += "\n"
				}
				out += ruleLine(c.Text, from, &Finding{Category: c.Category, Fingerprint: c.Fingerprint})
			}
		}
		return out, nil
	})
	learningsMu.Unlock()
	if err != nil {
		return 0, err
	}
	if len(removed) > 0 {
		heading := "Removed in the learnings chat"
		if m.Source != srcChat && m.Note != "" {
			heading = m.Note
		}
		if err := appendRepoDoc(repoKey(o, n), "archive", fmt.Sprintf("\n## %s, %s\n\n%s\n", heading, now, strings.Join(removed, "\n"))); err != nil {
			log.Printf("learnings archive %s/%s: %v", o, n, err)
		}
	}
	return id, nil
}

// ----- one answer at a time per repository, shown live -----

// chatRun is one running answer of a chat (the learnings chat and rule import of a repository, the map chat),
// shown live until it is saved.
type chatRun struct {
	mu      sync.Mutex
	started time.Time
	steps   []LearnStep
}

var learnRuns sync.Map // "owner/repo" lowercased, or mapRunKey -> *chatRun

func (lr *chatRun) secs() int { return int(time.Since(lr.started).Seconds()) }

// view is the running answer as the chat's GET shows it.
func (lr *chatRun) view() map[string]any {
	return map[string]any{"since": lr.started.Format(time.RFC3339), "steps": lr.snapshot()}
}

func (lr *chatRun) note(k, t string) {
	t = clipRunes(strings.Join(strings.Fields(t), " "), 600)
	if t == "" {
		return
	}
	lr.mu.Lock()
	defer lr.mu.Unlock()
	if n := len(lr.steps); n > 0 && lr.steps[n-1].T == t {
		return
	}
	if len(lr.steps) < 120 {
		lr.steps = append(lr.steps, LearnStep{k, t})
	}
}

func (lr *chatRun) snapshot() []LearnStep {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	return append([]LearnStep{}, lr.steps...) // [] in JSON, not null
}

var prMentionRe = regexp.MustCompile(`(?i)(?:github\.com/([\w.-]+)/([\w.-]+)/pull/(\d+))|(?:(?:^|[\s(])#(\d+)\b)|(?:\b(?:PR|pull request)\s+#?(\d+)\b)`)

// prMention is the first pull request of this repository the text names, or 0.
func prMention(s, o, n string) int {
	for _, m := range prMentionRe.FindAllStringSubmatch(s, -1) {
		if m[3] != "" {
			if strings.EqualFold(m[1], o) && strings.EqualFold(m[2], n) {
				return atoiOr(m[3])
			}
			continue
		}
		if v := atoiOr(m[4] + m[5]); v > 0 {
			return v
		}
	}
	return 0
}

// atoiOr is s as a number, or 0 when it isn't one (or is past any real pull request number).
func atoiOr(s string) int {
	if v, err := strconv.Atoi(s); err == nil && v <= 1e9 {
		return v
	}
	return 0
}

// learnTree is the repository's default branch, checked out read-only. A variable so tests never reach git.
var learnTree = func(o, n string) (string, error) {
	dir, _, err := relatedTree(o, n, func(string) {})
	return dir, err
}

var learnChatSchema = object(obj{
	"reply": str,
	"changes": array(object(obj{
		"op": obj{"type": "string", "enum": []string{"add", "edit", "remove"}}, "rule": str, "text": str, "why": str,
		"category": enum("bug", "security", "performance", "reliability", "data", "maintainability", "convention", "tests", "overengineering"),
	}, "op", "rule", "text", "why", "category")),
	"regression": object(obj{"pr": integer, "path": str, "start_line": integer, "end_line": integer}, "pr", "path", "start_line", "end_line"),
}, "reply", "changes", "regression")

// runLearnChat answers the user message id, then saves prism's answer with its steps and proposal.
func runLearnChat(o, n string, lr *chatRun, msg LearnMsg, attDir, attNote string, cleanup func()) {
	defer learnRuns.Delete(repoKey(o, n))
	defer cleanup()
	fail := func(err error) {
		if _, e := appendLearnChat(o, n, LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Steps: lr.snapshot(),
			Secs: lr.secs(), Error: err.Error()}); e != nil {
			log.Printf("learnings chat %s/%s: %v", o, n, e)
		}
	}
	defer func() { // runs before the slot is released: a panic ends this answer, not the server
		if r := recover(); r != nil {
			log.Printf("learnings chat %s/%s: panic: %v", o, n, r)
			fail(fmt.Errorf("prism stopped with an internal error; try again"))
		}
	}()
	hist := loadLearnChat(o, n)
	pr := msg.PR
	for i := len(hist) - 1; pr == 0 && i >= max(0, len(hist)-8); i-- { // a follow-up keeps the PR in focus
		pr = hist[i].PR
	}
	var hb strings.Builder
	for _, m := range hist[max(0, len(hist)-chatHistory-1):] {
		if m.ID == msg.ID {
			continue
		}
		who := "prism (you)"
		if m.Role == "user" {
			who = orDash(m.By)
		}
		fmt.Fprintf(&hb, "[%s] %s: %s\n", m.At, who, untrustedText(clipRunes(m.Text, 2000)))
		if p := m.Proposal; p != nil {
			fmt.Fprintf(&hb, "(prism proposed %d rule changes; status: %s)\n", len(p.Changes), p.Status)
		}
		hb.WriteString("\n")
	}
	if hb.Len() == 0 {
		hb.WriteString("(this is the first message)\n")
	}
	rules := rulesList(rulesOf(o, n))
	vars := map[string]string{"repo": o + "/" + n, "rules": untrustedText(numberedRules(rules)), "history": hb.String(),
		"message": untrustedText(msg.Text), "attachments": attNote, "pr": "No pull request is part of this conversation.", "dir": ""}
	var tree string
	dirs := []string{}
	if attDir != "" {
		dirs = append(dirs, attDir)
	}
	if pr > 0 {
		lr.note("read", fmt.Sprintf("Reading #%d: its diff, the review comments and prism’s review", pr))
		pc, err := fetchPRContext(o, n, pr)
		if err != nil {
			lr.note("read", fmt.Sprintf("Couldn’t read #%d (%v); reading the default branch instead", pr, err))
		} else {
			tree = pc.Tree
			pdir, cleanPR, err := writeTemp("prism-learn-", map[string]string{"pr.diff": pc.Diff})
			if err == nil {
				defer cleanPR()
				dirs = append(dirs, pdir)
			}
			earlier := "(prism did not review this pull request)"
			if rv := latestReviewOf(o, n, pr); rv != nil {
				rv.mu.Lock()
				earlier = fmt.Sprintf("Review %s:\n%s", rv.ID, reviewDigest(rv))
				rv.mu.Unlock()
			}
			vars["pr"] = fmt.Sprintf("The conversation is about PR #%d: %s. Its head is checked out in your working directory; its diff is at `%s/pr.diff`.\n\nWhat people said in their reviews of it:\n%s\n\nWhat prism's own review of it said:\n%s",
				pr, untrustedText(pc.PR.Title), pdir, untrustedText(orNone(pc.Human)), earlier)
		}
	}
	if tree == "" {
		lr.note("read", "Checking out the default branch")
		t, err := learnTree(o, n)
		if err != nil {
			fail(fmt.Errorf("couldn't check out %s/%s: %w", o, n, err))
			return
		}
		tree = t
		vars["dir"] = "The repository's default branch is checked out in your working directory."
	}
	var out struct {
		Reply   string `json:"reply"`
		Changes []struct {
			Op, Rule, Text, Why, Category string
		} `json:"changes"`
		Regression Regression `json:"regression"`
	}
	err := runModel(context.Background(), ModelRun{Prompt: fill(prompt("learnchat.md"), vars), Schema: learnChatSchema, Dir: tree, AddDirs: dirs,
		MaxTurns: 30, Timeout: 8 * time.Minute, Effort: "medium", MaxBudgetUSD: 2,
		Activity: func(a string) { lr.note("read", a) }, Thought: func(t string) { lr.note("think", t) }}, &out)
	if err != nil {
		fail(err)
		return
	}
	reply := LearnMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Text: out.Reply, PR: pr,
		Steps: lr.snapshot(), Secs: lr.secs()}
	p := &RuleProposal{Status: "pending", From: fmt.Sprintf("learnings chat, %s", time.Now().Format("2006-01-02"))}
	if pr > 0 {
		p.From = fmt.Sprintf("https://github.com/%s/%s/pull/%d (learnings chat)", o, n, pr)
	}
	for _, c := range out.Changes {
		rc := RuleChange{Op: c.Op, Text: strings.Join(strings.Fields(c.Text), " "), Why: c.Why, Category: c.Category}
		if c.Op != "add" {
			var i int
			if _, err := fmt.Sscanf(strings.TrimSpace(c.Rule), "R%d", &i); err != nil || i < 1 || i > len(rules) {
				continue // names no rule: not something an admin can confirm
			}
			rc.Old = rules[i-1]
		}
		if c.Op != "remove" && rc.Text == "" {
			continue
		}
		p.Changes = append(p.Changes, rc)
	}
	if g := out.Regression; g.PR > 0 && g.Path != "" && g.EndLine > 0 {
		if rv := latestReviewOf(o, n, g.PR); rv != nil {
			g.ReviewID = rv.ID
			p.Regression = &g
		}
	}
	if len(p.Changes) > 0 || p.Regression != nil {
		reply.Proposal = p
	}
	if _, err := postProposal(o, n, reply); err != nil { // applied at once with "Apply learnings automatically" (learnauto.go)
		log.Printf("learnings chat %s/%s: %v", o, n, err)
	}
}

func learnChatRoutes(api registrar) {
	api("GET /api/learnings/{owner}/{repo}/chat", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		p, err := histPageOf(r, learnChatPage)
		if err != nil {
			return nil, err
		}
		return learnChatPageOf(o, n, p), nil
	})

	api("POST /api/learnings/{owner}/{repo}/chat", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Message     string       `json:"message"`
			Attachments []Attachment `json:"attachments"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		text := strings.TrimSpace(in.Message)
		if text == "" && len(in.Attachments) == 0 {
			return nil, codeErr{400, "empty message"}
		}
		if len([]rune(text)) > maxChatMessage {
			return nil, codeErr{400, fmt.Sprintf("keep a message under %d characters", maxChatMessage)}
		}
		if why := overBudget(); why != "" {
			return nil, codeErr{429, why}
		}
		release, err := startInteractive()
		if err != nil {
			return nil, err
		}
		started := false
		defer func() {
			if !started {
				release()
			}
		}()
		lr := &chatRun{started: time.Now()}
		if _, busy := learnRuns.LoadOrStore(repoKey(o, n), lr); busy {
			return nil, codeErr{409, "prism is still answering the last message"}
		}
		attDir, attNote, files, cleanup, err := saveAttachments(in.Attachments)
		if err != nil {
			learnRuns.Delete(repoKey(o, n))
			return nil, err
		}
		if text == "" {
			text = "(see the attached files)"
		}
		by := requester(r)
		msg, err := appendLearnChat(o, n, LearnMsg{Role: "user", By: by, At: time.Now().Format(time.RFC3339), Text: text, Files: files, PR: prMention(text, o, n)})
		if err != nil {
			cleanup()
			learnRuns.Delete(repoKey(o, n))
			return nil, err
		}
		started = true
		go func() {
			defer release()
			runLearnChat(o, n, lr, msg, attDir, attNote, cleanup)
		}()
		return learnChatPageOf(o, n, histPage{Limit: learnChatPage}), nil
	})

	// Confirming a proposal: an admin keeps some of its changes, possibly reworded, or discards it.
	api("POST /api/learnings/{owner}/{repo}/chat/{id}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Action  string `json:"action"` // apply | discard
			Changes []struct {
				I int `json:"i"`
				// The page sends text only when the admin edited it: absent means the proposal's own text, as stored.
				// That keeps the request small (a firewall in front of prism may refuse a large or code-like body).
				Text    *string `json:"text"`
				Discard bool    `json:"discard"` // nightly dreaming's items: discard this one
			} `json:"changes"`
			Eval bool   `json:"eval"`
			Doc  string `json:"doc"` // an import: the document as the admin edited it before applying ("" = as proposed)
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		var picks []dreamPick
		for _, c := range in.Changes {
			pk := dreamPick{I: c.I, Discard: c.Discard} // no text: the item as prism wrote it
			if c.Text != nil {
				pk.Text = *c.Text
			}
			picks = append(picks, pk)
		}
		// a kept security-helper item is checked on main again: that checkout (a fetch, maybe a clone, under the
		// repository's lock) happens before the chat lock, which every repository's confirms and dreaming runs share
		var main *mainCheckout
		if pre := (&LearnMsg{}); in.Action == "apply" && getMessage(learnThread(o, n), id, pre) && pre.Proposal != nil && pre.Proposal.PerItem {
			main = catalogMain(o, n, pre.Proposal, picks)
		}
		learnChatMu.Lock()
		defer learnChatMu.Unlock()
		m := &LearnMsg{}
		if !getMessage(learnThread(o, n), id, m) || m.Proposal == nil {
			return nil, codeErr{404, "no such proposal"}
		}
		p := m.Proposal
		if p.Status != "pending" {
			return nil, codeErr{409, "this proposal was already " + p.Status}
		}
		by := requester(r)
		if p.PerItem { // nightly dreaming: each item is decided on its own, and what was applied is saved even when one fails
			derr := decideDreamItems(o, n, p, in.Action, picks, by, main)
			if err := updateMessage(learnThread(o, n), id, m); err != nil {
				return nil, err
			}
			if derr != nil {
				return nil, derr
			}
			return map[string]any{"ok": true}, nil
		}
		switch in.Action {
		case "discard":
			p.Status = "discarded"
		case "apply":
			if p.Import != nil { // a whole document: checked against the rules it was made from, backed up first
				if err := applyImport(o, n, p.Import, in.Doc, by); err != nil {
					return nil, err
				}
				p.Status = "applied"
				break
			}
			var kept []RuleChange
			for _, c := range in.Changes {
				if c.I < 0 || c.I >= len(p.Changes) {
					return nil, codeErr{400, "no such change"}
				}
				k := p.Changes[c.I]
				if k.Op != "remove" {
					if c.Text != nil { // the admin's edit; absent: the stored text exactly
						k.Text = strings.Join(strings.Fields(*c.Text), " ")
					}
					if k.Text == "" {
						return nil, codeErr{400, "a kept rule can't be empty"}
					}
				}
				kept = append(kept, k)
			}
			eval := in.Eval && p.Regression != nil
			if len(kept) == 0 && !eval {
				return nil, codeErr{400, "keep at least one change, or discard the proposal"}
			}
			meta := msgMeta(m)
			meta.By = by
			if _, err := applyRuleChangesAs(o, n, kept, p.From, meta); err != nil {
				return nil, err
			}
			if eval {
				g := p.Regression
				name := fmt.Sprintf("learned-%d", id)
				if err := writeRegressionCase(name, g.ReviewID, g.Path, g.StartLine, g.EndLine); err != nil {
					return nil, err
				}
				p.EvalCase = name
			}
			p.Status, p.Kept = "applied", kept
		default:
			return nil, codeErr{400, "action must be apply or discard"}
		}
		p.By, p.At = by, time.Now().Format(time.RFC3339)
		if err := updateMessage(learnThread(o, n), id, m); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}))

}

// writeTemp writes files into a new temporary directory Claude may read; the func removes it.
func writeTemp(prefix string, files map[string]string) (string, func(), error) {
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", func() {}, err
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			os.RemoveAll(dir)
			return "", func() {}, err
		}
	}
	return dir, func() { os.RemoveAll(dir) }, nil
}
