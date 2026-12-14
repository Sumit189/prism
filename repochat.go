package main

// The repository chat: on each listed repository's page, anyone signed in asks anything about its code ("where is
// authentication handled?", "what calls the billing API?"). prism checks the repository's main branch out (the one
// set in Settings → Repositories, else its default branch) read-only (mainTree, behind the checkoutRefusal size and
// disk guard), and when the question names other listed
// repositories, or asks how this one works with the repositories it is linked to on the Map, up to
// repoChatLinkedMax of those too. Claude reads them with Read, Grep and Glob only and answers with citations, which
// prism checks against the checkouts and turns into GitHub links at the commit it read. It can't change anything.
//
// An answer may carry a rule suggestion: a convention prism's reviews of the repository should check. An admin can
// send it to the repository's learnings chat as a proposal, and apply it there like any other; nothing is applied
// from here.
//
// Messages are rows of the messages table, thread "repochat:<owner/name>" (the learnings chat already has
// "repo:<owner/name>"), paged newest first with ?before and polled with ?after. A running answer lives in memory
// (repoChatRuns) until it is saved, like the map chat's.

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	repoChatPageSize  = 30      // messages a page shows by default
	repoChatPageMax   = maxPage // the most one GET returns
	repoChatHistory   = 10      // earlier messages Claude sees
	repoChatLinkedMax = 3       // other repositories one answer checks out
	maxRepoCitations  = 12
)

type RepoChatMsg struct {
	ID             string         `json:"id"`
	Role           string         `json:"role"` // user | prism
	By             string         `json:"by,omitempty"`
	At             string         `json:"at"`
	Text           string         `json:"text"`
	Steps          []LearnStep    `json:"steps,omitempty"` // what prism read and thought while answering
	Secs           int            `json:"secs,omitempty"`  // how long the answer took
	Read           []RepoChatRead `json:"read,omitempty"`  // the repositories prism checked out, or left out, for this answer
	Citations      []LinkEvidence `json:"citations,omitempty"`
	RuleSuggestion string         `json:"rule_suggestion,omitempty"`
	RuleSent       *RuleSent      `json:"rule_sent,omitempty"`    // set once an admin sent the suggestion to the learnings chat
	RuleIgnored    *RuleSent      `json:"rule_ignored,omitempty"` // set once an admin ignored the suggestion: by whom, when
	Error          string         `json:"error,omitempty"`
}

// RepoChatRead is one repository an answer read at Commit, or left out on purpose (Skipped says why) and judged by
// prism's index alone.
type RepoChatRead struct {
	Repo    string `json:"repo"`
	Commit  string `json:"commit,omitempty"`
	Skipped string `json:"skipped,omitempty"`
}

// RuleSent is the learnings chat message a rule suggestion became.
type RuleSent struct {
	ID string `json:"id"`
	By string `json:"by,omitempty"`
	At string `json:"at"`
}

func repoChatThread(o, n string) string { return "repochat:" + repoKey(o, n) }

var (
	repoChatRuns sync.Map   // repoKey -> *chatRun: one running answer per repository
	repoChatMu   sync.Mutex // orders sending suggestions to the learnings chat
)

// repoChatTree checks a repository's main branch out read-only. A variable so tests never reach git.
var repoChatTree = mainTree

// repoChatWait bounds the checkouts of one answer, as mapCheckoutWait does the map chat's.
var repoChatWait = 8 * time.Minute

// ----- reading the thread -----

func setRepoChatID(m *RepoChatMsg, id int64) { m.ID = strconv.FormatInt(id, 10) }

// repoChatBefore is the newest limit messages of the thread older than id before (0: the newest), oldest first, and
// the cursor for the older ones ("" when there are none).
func repoChatBefore(thread string, before int64, limit int) ([]RepoChatMsg, string) {
	return threadPage(thread, histPage{Before: before, Limit: limit}, setRepoChatID)
}

func appendRepoChat(o, n string, m RepoChatMsg) (RepoChatMsg, error) {
	m.ID = ""
	id, err := addMessage(repoChatThread(o, n), m)
	m.ID = strconv.FormatInt(id, 10)
	return m, err
}

func repoChatRunning(o, n string) *chatRun {
	if v, ok := repoChatRuns.Load(repoKey(o, n)); ok {
		return v.(*chatRun)
	}
	return nil
}

// ----- which repositories to read -----

var interactRe = regexp.MustCompile(`(?i)\b(interact\w*|integrat\w*|connect\w*|communicat\w*|talks?|talking|calls?|called|calling|callers?|consum\w*|depend\w*|between|linked|links?|across|cross[- ]repo\w*|upstream|downstream|in sync|share[sd]?|other (?:repo|repositor|service)\w*)\b`)

// repoChatReadSet is what an answer about full checks out: full itself, then the other listed repositories the
// question names, then (when it asks how things interact) those linked to full on the map, at most
// repoChatLinkedMax besides full.
func repoChatReadSet(full, text string, repos []RepoCfg, links []Related) []string {
	pick := []string{full}
	add := func(r string) {
		if len(pick) <= repoChatLinkedMax && !slices.ContainsFunc(pick, func(p string) bool { return strings.EqualFold(p, r) }) {
			pick = append(pick, r)
		}
	}
	for _, r := range namedRepos(text, repos) {
		add(r)
	}
	if interactRe.MatchString(text) {
		for _, l := range links {
			if o, n, ok := strings.Cut(l.Repo, "/"); ok {
				if c, listed := repoConfig(o, n); listed {
					add(c.Repo)
				}
			}
		}
	}
	return pick
}

// ----- what Claude is told -----

// repoIndexBlock is what prism's index says of one repository: what lives there, its stack, modules, what it
// exposes and what it calls.
func repoIndexBlock(c RepoCfg) string {
	var b strings.Builder
	o, n, _ := strings.Cut(c.Repo, "/")
	ix := loadIndex(o, n)
	if c.Role != "" {
		fmt.Fprintf(&b, "What lives here: %s\n", clipRunes(c.Role, 400))
	}
	if ix == nil {
		b.WriteString("(not indexed yet)\n")
		return untrustedText(b.String())
	}
	if ix.Summary != "" && ix.Summary != c.Role {
		fmt.Fprintf(&b, "Summary: %s\n", ix.Summary) // index.go bounds it
	}
	if ix.Head != "" {
		fmt.Fprintf(&b, "Indexed at commit %s\n", shortSHA(ix.Head))
	}
	if len(ix.Stack) > 0 {
		fmt.Fprintf(&b, "Stack: %s\n", strings.Join(ix.Stack, ", "))
	}
	for i, m := range ix.Modules {
		if i == 15 {
			fmt.Fprintf(&b, "(%d more modules)\n", len(ix.Modules)-i)
			break
		}
		fmt.Fprintf(&b, "module %s (%s): %s\n", m.Name, m.Path, clipRunes(m.Purpose, 300))
	}
	indexLines(&b, ix, "", repoChatIndexItems)
	return untrustedText(b.String())
}

func repoChatLinksBlock(links []Related) string {
	var b strings.Builder
	for _, l := range links {
		fmt.Fprintf(&b, "- `%s`", l.Repo)
		if l.Role != "" {
			fmt.Fprintf(&b, ": %s", clipRunes(l.Role, 300))
		}
		if l.Note != "" {
			fmt.Fprintf(&b, " (must stay in sync: %s)", clipRunes(l.Note, 500))
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return "(none)"
	}
	return untrustedText(b.String())
}

func repoChatHistoryBlock(hist []RepoChatMsg) string {
	var hb strings.Builder
	for _, m := range hist {
		who := "prism (you)"
		if m.Role == "user" {
			who = orDash(m.By)
		}
		text := m.Text
		if m.Error != "" {
			text = "(could not answer: " + m.Error + ")"
		}
		fmt.Fprintf(&hb, "[%s] %s: %s\n\n", m.At, who, untrustedText(clipRunes(text, 2000)))
	}
	if hb.Len() == 0 {
		return "(this is the first question)\n"
	}
	return hb.String()
}

var repoChatSchema = object(obj{
	"answer":          str,
	"citations":       array(object(obj{"repo": str, "path": str, "line": integer}, "repo", "path", "line")),
	"rule_suggestion": str,
}, "answer", "citations", "rule_suggestion")

type rawCitation struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	Line int    `json:"line"`
}

// cleanCitations keeps the citations prism can show as links: in a repository this answer checked out (named as
// listed, by its bare name when that is unique, or through an absolute path into its checkout; none means self), in
// a file that is there, at a line it has. Each gets a GitHub link at the commit read. One per place, at most
// maxRepoCitations.
func cleanCitations(in []rawCitation, self string, read []MapRead) []LinkEvidence {
	names := make([]string, 0, len(read))
	for _, r := range read {
		names = append(names, r.Repo)
	}
	canon := func(s string) string {
		if strings.Trim(strings.TrimSpace(s), "`") == "" {
			return self
		}
		return canonRepo(s, names)
	}
	out := []LinkEvidence{}
	seen := map[string]bool{}
	for _, c := range in {
		if len(out) >= maxRepoCitations {
			break
		}
		ev, ok := cleanEvidence(canon(c.Repo), c.Path, c.Line, read)
		if !ok || ev.Unchecked || ev.URL == "" {
			continue
		}
		k := strings.ToLower(ev.Repo) + "\x00" + ev.Path + "\x00" + strconv.Itoa(ev.Line)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, ev)
	}
	return out
}

// ----- the answer -----

// runRepoChat answers msg about owner/name in the background and saves prism's answer with its steps.
func runRepoChat(o, n string, lr *chatRun, msg RepoChatMsg) {
	defer repoChatRuns.CompareAndDelete(repoKey(o, n), lr)
	fail := func(err error, read []RepoChatRead) {
		if _, e := appendRepoChat(o, n, RepoChatMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Steps: lr.snapshot(),
			Secs: lr.secs(), Read: read, Error: err.Error()}); e != nil {
			log.Printf("repository chat %s/%s: %v", o, n, e)
		}
	}
	defer func() { // runs before the slot is released: a panic ends this answer, not the server
		if r := recover(); r != nil {
			log.Printf("repository chat %s/%s: panic: %v", o, n, r)
			fail(fmt.Errorf("prism stopped with an internal error; try again"), nil)
		}
	}()
	c, ok := repoConfig(o, n)
	if !ok {
		fail(fmt.Errorf("%s/%s is no longer listed in prism's repositories", o, n), nil)
		return
	}
	full := c.Repo
	id, _ := strconv.ParseInt(msg.ID, 10, 64)
	hist, _ := repoChatBefore(repoChatThread(o, n), id, repoChatHistory)
	links := relatedOf(o, n)

	read := chatCheckouts(lr, repoChatReadSet(full, msg.Text, reposView(), links), repoChatTree, repoChatWait)
	var stored []RepoChatRead
	var dirs, skipped []string
	const noCheckout = "it couldn't be checked out"
	selfRead, selfWhy := false, noCheckout
	for _, r := range read {
		stored = append(stored, RepoChatRead{Repo: r.Repo, Commit: r.Head, Skipped: r.Skipped})
		self := strings.EqualFold(r.Repo, full)
		if r.Skipped != "" {
			skipped = append(skipped, fmt.Sprintf("%s (%s)", r.Repo, r.Skipped))
			if self {
				selfWhy = r.Skipped
			}
			continue
		}
		dirs = append(dirs, r.dir)
		selfRead = selfRead || self
	}
	if !selfRead && selfWhy == noCheckout {
		// not left out on purpose: git failed or took too long. Without its code there is nothing to ground an answer in.
		fail(fmt.Errorf("couldn't check out %s to read it; try again in a minute", full), stored)
		return
	}
	if len(dirs) == 0 { // left out on purpose (too large, or the disk too full): answer from the index, in an empty directory
		empty, err := os.MkdirTemp("", "prism-repochat-")
		if err != nil {
			fail(err, stored)
			return
		}
		defer os.RemoveAll(empty)
		dirs = append(dirs, empty)
	}
	var rb strings.Builder
	for _, r := range read {
		if r.dir != "" {
			what := "this repository"
			if !strings.EqualFold(r.Repo, full) {
				what = "a linked repository"
			}
			ro, rn, _ := strings.Cut(r.Repo, "/")
			fmt.Fprintf(&rb, "- `%s` (%s) at %s (%s), read-only in `%s`\n", r.Repo, what, readBranchText(ro, rn), shortSHA(r.Head), r.dir)
		}
	}
	if rb.Len() == 0 {
		rb.WriteString("(none this time)\n")
	}
	unread := ""
	if !selfRead {
		unread = fmt.Sprintf("`%s` itself was NOT checked out (%s), so you can't read its code: answer only from prism's index above, say plainly that you did and why, and cite nothing in it.", full, selfWhy)
	}
	if len(skipped) > 0 {
		unread = strings.TrimSpace(unread + fmt.Sprintf(" Left out on purpose: %s.", strings.Join(skipped, "; ")))
	}
	vars := map[string]string{
		"repo": full, "index": repoIndexBlock(c), "links": repoChatLinksBlock(links), "read": rb.String(), "unread": unread,
		"graph":   untrustedText(repoGraphBlock(c.repoOwner(), c.repoName(), msg.Text)),
		"history": repoChatHistoryBlock(hist), "by": untrustedText(orDash(msg.By)), "message": untrustedText(msg.Text),
		"max_citations": strconv.Itoa(maxRepoCitations),
	}
	var out struct {
		Answer         string        `json:"answer"`
		Citations      []rawCitation `json:"citations"`
		RuleSuggestion string        `json:"rule_suggestion"`
	}
	err := runModel(context.Background(), ModelRun{Prompt: fill(prompt("repochat.md"), vars), Schema: repoChatSchema,
		Dir: dirs[0], AddDirs: dirs[1:], MaxTurns: 40, Timeout: 10 * time.Minute, Effort: "medium", MaxBudgetUSD: 2,
		Activity: func(a string) { lr.note("read", a) }, Thought: func(t string) { lr.note("think", t) }}, &out)
	if err != nil {
		fail(err, stored)
		return
	}
	reply := RepoChatMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Text: strings.TrimSpace(out.Answer), Read: stored,
		Steps: lr.snapshot(), Secs: lr.secs(), Citations: cleanCitations(out.Citations, full, read),
		RuleSuggestion: flatLine(out.RuleSuggestion, 500)}
	if _, err := appendRepoChat(o, n, reply); err != nil {
		log.Printf("repository chat %s/%s: %v", o, n, err)
	}
}

// ----- routes -----

func repoChatRoutes(api registrar) {
	// GET: the newest page (?before=<id> for the page before it), or with ?after=<id> only the newer messages, for
	// polling. Messages come oldest first. The run is read before the messages: an answer saved as it ends is then
	// in the messages, or the run is still there and the page polls again.
	api("GET /api/repos/{owner}/{name}/chat", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		q := r.URL.Query()
		cursor := func(k string) (int64, error) {
			v := q.Get(k)
			if v == "" {
				return 0, nil
			}
			id, err := strconv.ParseInt(v, 10, 64)
			if err != nil || id < 0 {
				return 0, codeErr{400, "bad " + k}
			}
			return id, nil
		}
		limit := repoChatPageSize
		if v := q.Get("limit"); v != "" {
			l, err := strconv.Atoi(v)
			if err != nil || l < 1 {
				return nil, codeErr{400, "bad limit"}
			}
			limit = min(l, repoChatPageMax)
		}
		before, err := cursor("before")
		if err != nil {
			return nil, err
		}
		after, err := cursor("after")
		if err != nil {
			return nil, err
		}
		lr := repoChatRunning(o, n)
		out := map[string]any{"branch": configuredMainBranch(o, n)} // the branch it reads; "" is the default branch
		if q.Has("after") {                                         // all of them, up to repoChatPageMax: polling doesn't page
			out["messages"], _ = threadPage(repoChatThread(o, n), histPage{After: after, Limit: repoChatPageMax}, setRepoChatID)
		} else {
			ms, next := repoChatBefore(repoChatThread(o, n), before, limit)
			out["messages"] = ms
			if next != "" {
				out["next_cursor"] = next
			}
		}
		if lr != nil {
			out["running"] = lr.view()
		}
		return out, nil
	})

	api("POST /api/repos/{owner}/{name}/chat", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Text string `json:"text"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		text := strings.TrimSpace(in.Text)
		if text == "" {
			return nil, codeErr{400, "empty message"}
		}
		if len([]rune(text)) > maxChatMessage {
			return nil, codeErr{400, fmt.Sprintf("keep a message under %d characters", maxChatMessage)}
		}
		if _, ok := repoConfig(o, n); !ok {
			return nil, codeErr{400, fmt.Sprintf("%s/%s is not listed in prism's repositories: an admin adds it under Settings > Repositories", o, n)}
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
		if _, busy := repoChatRuns.LoadOrStore(repoKey(o, n), lr); busy {
			return nil, codeErr{409, "prism is still answering the last question about this repository"}
		}
		msg, err := appendRepoChat(o, n, RepoChatMsg{Role: "user", By: requester(r), At: time.Now().Format(time.RFC3339), Text: text})
		if err != nil {
			repoChatRuns.CompareAndDelete(repoKey(o, n), lr)
			return nil, err
		}
		started = true
		go func() {
			defer release()
			runRepoChat(o, n, lr, msg)
		}()
		ms, next := repoChatBefore(repoChatThread(o, n), 0, repoChatPageSize)
		out := map[string]any{"messages": ms, "running": lr.view()}
		if next != "" {
			out["next_cursor"] = next
		}
		return out, nil
	})

	// Sending an answer's rule suggestion to the repository's learnings chat, as a proposal an admin applies there.
	api("POST /api/repos/{owner}/{name}/chat/{id}/rule", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		repoChatMu.Lock()
		defer repoChatMu.Unlock()
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		m := &RepoChatMsg{}
		if !getMessage(repoChatThread(o, n), id, m) || m.Role != "prism" || m.RuleSuggestion == "" {
			return nil, codeErr{404, "no such rule suggestion"}
		}
		if m.RuleSent != nil {
			return nil, codeErr{409, "this suggestion is already in the learnings chat"}
		}
		if m.RuleIgnored != nil {
			return nil, codeErr{409, "this suggestion was ignored"}
		}
		name := o + "/" + n
		if c, ok := repoConfig(o, n); ok {
			name = c.Repo
		}
		question := ""
		if prev, _ := repoChatBefore(repoChatThread(o, n), id, 4); len(prev) > 0 {
			for i := len(prev) - 1; i >= 0; i-- {
				if prev[i].Role == "user" {
					question = flatLine(prev[i].Text, 200)
					break
				}
			}
		}
		by := requester(r)
		now := time.Now()
		why := "Suggested in the repository chat"
		if question != "" {
			why += fmt.Sprintf(" while answering “%s”", question)
		}
		text := fmt.Sprintf("From the chat on %s’s page, %s asked to add this as a review rule. It waits for an admin to apply it, possibly reworded.", name, by)
		lm, err := appendLearnChat(o, n, LearnMsg{Role: "prism", At: now.Format(time.RFC3339), Text: text, Source: "repochat",
			Key: fmt.Sprintf("repochat:%d", id), Proposal: &RuleProposal{Status: "pending", From: fmt.Sprintf("repository chat, %s", now.Format("2006-01-02")),
				Changes: []RuleChange{{Op: "add", Text: m.RuleSuggestion, Why: why}}}})
		if err != nil {
			return nil, err
		}
		m.RuleSent = &RuleSent{ID: lm.ID, By: by, At: now.Format(time.RFC3339)}
		if err := updateMessage(repoChatThread(o, n), id, m); err != nil {
			return nil, err
		}
		m.ID = strconv.FormatInt(id, 10)
		return map[string]any{"message": m, "learnings": "#/learnings/" + name}, nil
	}))
	// An admin ignores a suggested rule: it stays in the answer, folded, and is never offered again.
	api("POST /api/repos/{owner}/{name}/chat/{id}/rule/ignore", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		repoChatMu.Lock()
		defer repoChatMu.Unlock()
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		m := &RepoChatMsg{}
		if !getMessage(repoChatThread(o, n), id, m) || m.Role != "prism" || m.RuleSuggestion == "" {
			return nil, codeErr{404, "no such rule suggestion"}
		}
		if m.RuleSent != nil {
			return nil, codeErr{409, "this suggestion is already in the learnings chat"}
		}
		if m.RuleIgnored == nil {
			m.RuleIgnored = &RuleSent{By: requester(r), At: time.Now().Format(time.RFC3339)}
			if err := updateMessage(repoChatThread(o, n), id, m); err != nil {
				return nil, err
			}
		}
		m.ID = strconv.FormatInt(id, 10)
		return map[string]any{"message": m}, nil
	}))
}
