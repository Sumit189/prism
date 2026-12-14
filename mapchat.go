package main

// The map chat: one conversation for the workspace, beside the Map, about how the listed repositories connect. An
// admin explains a connection ("web calls api for signup, and auth issues the JWT both check"), asks for one
// ("connect billing to api") or asks a question ("which of these talk to each other?", "why are billing and web
// linked?"). prism reads the index and the links, checks the repositories the message names out read-only (or, when
// it names none, all of them up to mapChatReadMax), finds the evidence in the code and answers. Its answer may carry
// link proposals: add, change the note on, or remove a link. Nothing changes until an admin applies a proposal,
// possibly with a reworded note; applying goes through cleanLinks, the same checks as PUT /api/repos/{owner}/{name}.
//
// Messages are rows of the messages table, thread "map". A running answer lives in memory (learnRuns) until it is
// saved, and the page polls it like the learnings chat.

import (
	"bytes"
	"context"
	"fmt"
	"io"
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

const (
	mapThread      = "map"
	maxMapChat     = 200 // messages read at once inside prism (the model's history)
	mapChatPage    = 50  // messages per page the API serves
	mapChatReadMax = 6   // repositories one answer checks out
	maxMapProps    = 8   // proposals one answer may carry
	maxMapEvidence = 5   // evidence lines per proposal
)

type MapMsg struct {
	ID        string         `json:"id"`
	Role      string         `json:"role"` // user | prism
	By        string         `json:"by,omitempty"`
	At        string         `json:"at"`
	Text      string         `json:"text"`
	Steps     []LearnStep    `json:"steps,omitempty"` // what prism read and thought while answering
	Secs      int            `json:"secs,omitempty"`  // how long the answer took
	Read      []MapRead      `json:"read,omitempty"`  // the repositories prism checked out for this answer
	Error     string         `json:"error,omitempty"`
	Proposals []LinkProposal `json:"proposals,omitempty"`
}

// MapRead is one repository an answer read, at the default branch's commit Head, or one it left out on purpose
// (Skipped says why: "too large to read: 1.5 GB") and judged by its index alone.
type MapRead struct {
	Repo    string `json:"repo"`
	Head    string `json:"head,omitempty"`
	Skipped string `json:"skipped,omitempty"`
	dir     string
}

// LinkProposal is one change to the links that waits for an admin. For edit and remove, From is the repository that
// holds the link (links are stored on one side), so applying it finds the link where it is.
type LinkProposal struct {
	Op       string         `json:"op"` // add | edit | remove
	From     string         `json:"from"`
	To       string         `json:"to"`
	Note     string         `json:"note,omitempty"` // add, edit: the proposed note; remove: the link's note now
	Old      string         `json:"old,omitempty"`  // edit: the note when proposed
	Learned  bool           `json:"learned,omitempty"`
	Why      string         `json:"why,omitempty"`
	Evidence []LinkEvidence `json:"evidence,omitempty"`
	Status   string         `json:"status"` // pending | applied | dismissed
	By       string         `json:"by,omitempty"`
	At       string         `json:"at,omitempty"`
}

type LinkEvidence struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	URL  string `json:"url,omitempty"` // the line on GitHub at the commit prism read; only for files prism found there
	// Unchecked: in a repository prism did not check out this time, so taken on Claude's word (from the index)
	Unchecked bool `json:"unchecked,omitempty"`
}

func loadMapChat() []MapMsg {
	return threadMessages(mapThread, maxMapChat, func(m *MapMsg, id int64) { m.ID = strconv.FormatInt(id, 10) })
}

func appendMapChat(m MapMsg) (MapMsg, error) {
	m.ID = ""
	id, err := addMessage(mapThread, m)
	m.ID = strconv.FormatInt(id, 10)
	return m, err
}

// mapRunKey is the map chat's slot in learnRuns: one running answer at a time (no "/", so no repository's key).
// mapDecideMu orders decisions on proposals.
const mapRunKey = "map"

var mapDecideMu sync.Mutex

func mapRunning() *chatRun {
	if v, ok := learnRuns.Load(mapRunKey); ok {
		return v.(*chatRun)
	}
	return nil
}

// mapTree checks a repository's main branch out read-only (mainTree: the configured one, else the default branch),
// saying how it goes through emit. A variable so tests never reach git.
var mapTree = mainTree

// mapCheckoutWait bounds the checkouts of one answer: git has no timeout of its own, and a fetch that hangs must not
// keep the chat answering forever. A checkout still running then is left to finish for a later answer.
var mapCheckoutWait = 8 * time.Minute

// ----- which repositories to read -----

var repoWordRe = regexp.MustCompile(`[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)?`)

// namedRepos lists the listed repositories a text names, in the order it names them: owner/name, or the name alone
// as a word ("billing", "web-app"). A bare name two owners share names both.
func namedRepos(text string, repos []RepoCfg) []string {
	var out []string
	add := func(r string) {
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	for _, w := range repoWordRe.FindAllString(text, -1) {
		w = strings.Trim(w, ".-_")
		for _, c := range repos {
			if strings.EqualFold(c.Repo, w) {
				add(c.Repo)
			}
		}
		if strings.Contains(w, "/") {
			continue
		}
		for _, c := range repos {
			if _, n, _ := strings.Cut(c.Repo, "/"); strings.EqualFold(n, w) {
				add(c.Repo)
			}
		}
	}
	return out
}

var (
	broadRe    = regexp.MustCompile(`(?i)\b(all|these|those repos\w*|each other|every\w*|any)\b`)
	followUpRe = regexp.MustCompile(`(?i)\b(why|it|its|they|them|that|this|both)\b`)
)

// mapReadSet picks what an answer checks out: the repositories the message names; for a follow-up that names none
// (short, or about "it", "them", "that"), those the last question named; otherwise, and for a question about all of
// them ("which of these talk to each other?"), every listed one. At most mapChatReadMax.
func mapReadSet(msg MapMsg, hist []MapMsg, repos []RepoCfg) []string {
	pick := namedRepos(msg.Text, repos)
	if len(pick) == 0 && !broadRe.MatchString(msg.Text) && (len([]rune(msg.Text)) <= 80 || followUpRe.MatchString(msg.Text)) {
		for i := len(hist) - 1; i >= max(0, len(hist)-4); i-- {
			if hist[i].Role == "user" && hist[i].ID != msg.ID {
				pick = namedRepos(hist[i].Text, repos)
				break
			}
		}
	}
	if len(pick) == 0 {
		for _, c := range repos {
			pick = append(pick, c.Repo)
		}
	}
	if len(pick) > mapChatReadMax {
		pick = pick[:mapChatReadMax]
	}
	return pick
}

// ----- what Claude is told -----

func mapReposBlock(repos []RepoCfg) string {
	var b strings.Builder
	for _, c := range repos {
		fmt.Fprintf(&b, "- `%s`", c.Repo)
		if c.Role != "" {
			fmt.Fprintf(&b, ": %s", clipRunes(c.Role, 400))
		}
		b.WriteString("\n")
		o, n, _ := strings.Cut(c.Repo, "/")
		ix := loadIndex(o, n)
		if ix == nil {
			b.WriteString("  (not indexed yet)\n")
			continue
		}
		if len(ix.Stack) > 0 {
			fmt.Fprintf(&b, "  stack: %s\n", strings.Join(ix.Stack, ", "))
		}
		indexLines(&b, ix, "  ", mapIndexItems)
	}
	return untrustedText(b.String())
}

func mapLinksBlock(v MapView) string {
	var b strings.Builder
	for _, e := range v.Edges {
		kind := map[string]string{"admin": "linked by an admin", "learned": "learned from reviews", "interface": "their code meets",
			"package": "a package one publishes and the other imports", "suggested": "suggested by indexing"}[e.Kind]
		if e.Status == "suggested" {
			kind += ", suggested: not a link yet"
		}
		fmt.Fprintf(&b, "- %s -> %s (%s)", e.From, e.To, kind)
		if e.Note != "" {
			fmt.Fprintf(&b, ": %s", e.Note)
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return "(no links yet)"
	}
	return untrustedText(b.String())
}

func mapHistory(hist []MapMsg, skip string) string {
	var hb strings.Builder
	for _, m := range hist[max(0, len(hist)-chatHistory-1):] {
		if m.ID == skip {
			continue
		}
		who := "prism (you)"
		if m.Role == "user" {
			who = orDash(m.By)
		}
		text := m.Text
		if m.Error != "" {
			text = "(could not answer: " + m.Error + ")"
		}
		fmt.Fprintf(&hb, "[%s] %s: %s\n", m.At, who, untrustedText(clipRunes(text, 2000)))
		for _, p := range m.Proposals {
			fmt.Fprintf(&hb, "(proposed: %s %s -> %s; %s)\n", p.Op, p.From, p.To, p.Status)
		}
		hb.WriteString("\n")
	}
	if hb.Len() == 0 {
		return "(this is the first message)\n"
	}
	return hb.String()
}

var mapChatSchema = object(obj{
	"reply": str,
	"proposals": array(object(obj{
		"op":   obj{"type": "string", "enum": []string{"add", "edit", "remove"}},
		"from": str, "to": str, "note": str, "why": str,
		"evidence": array(object(obj{"repo": str, "path": str, "line": integer}, "repo", "path", "line")),
	}, "op", "from", "to", "note", "why", "evidence")),
}, "reply", "proposals")

type rawLinkProposal struct {
	Op       string `json:"op"`
	From     string `json:"from"`
	To       string `json:"to"`
	Note     string `json:"note"`
	Why      string `json:"why"`
	Evidence []struct {
		Repo string `json:"repo"`
		Path string `json:"path"`
		Line int    `json:"line"`
	} `json:"evidence"`
}

// ----- checking what Claude proposed -----

// cleanProposals keeps the proposals an admin can apply: both repositories listed (named as listed), not a self link,
// an add only for a pair not linked either way, an edit or remove only for a link that exists, one proposal per pair,
// at most maxMapProps. Notes are one line of at most 500 runes. Evidence must name a listed repository; in one prism
// read, the file must be there and the line in it, and it gets a GitHub link at the commit read.
func cleanProposals(in []rawLinkProposal, repos []RepoCfg, read []MapRead) []LinkProposal {
	names := make([]string, 0, len(repos))
	for _, c := range repos {
		names = append(names, c.Repo)
	}
	canon := func(s string) string { return canonRepo(s, names) }
	out := []LinkProposal{}
	seen := map[[2]string]bool{}
	for _, r := range in {
		if len(out) >= maxMapProps {
			break
		}
		from, to := canon(r.From), canon(r.To)
		if from == "" || to == "" || strings.EqualFold(from, to) {
			continue
		}
		pair := [2]string{strings.ToLower(from), strings.ToLower(to)}
		if pair[0] > pair[1] {
			pair[0], pair[1] = pair[1], pair[0]
		}
		if seen[pair] {
			continue
		}
		p := LinkProposal{Op: r.Op, From: from, To: to, Note: flatLine(r.Note, 500), Why: flatLine(r.Why, 600), Status: "pending"}
		l, exists := linkOn(from, to)
		holder := l.From
		switch r.Op {
		case "add":
			if exists {
				continue
			}
		case "edit":
			if !exists || p.Note == "" || p.Note == l.Note {
				continue
			}
			p.Old, p.Learned = l.Note, l.Kind == "learned"
		case "remove":
			if !exists {
				continue
			}
			p.Note, p.Learned = l.Note, l.Kind == "learned"
		default:
			continue
		}
		if exists && !strings.EqualFold(holder, from) {
			p.From, p.To = p.To, p.From
		}
		for _, e := range r.Evidence {
			if len(p.Evidence) >= maxMapEvidence {
				break
			}
			if ev, ok := cleanEvidence(canon(e.Repo), e.Path, e.Line, read); ok {
				p.Evidence = append(p.Evidence, ev)
			}
		}
		seen[pair] = true
		out = append(out, p)
	}
	return out
}

// cleanEvidence makes a path relative to its repository (Claude sees checkouts by their absolute path, and may name
// the repository only through it) and checks it against the checkout prism read.
func cleanEvidence(repo, path string, line int, read []MapRead) (LinkEvidence, bool) {
	path = strings.Trim(strings.TrimSpace(path), "`")
	if filepath.IsAbs(path) { // the checkout it is in names the repository
		for _, r := range read {
			if rel, err := filepath.Rel(r.dir, path); r.dir != "" && err == nil && !strings.HasPrefix(rel, "..") {
				repo = r.Repo
				break
			}
		}
	}
	if repo == "" || path == "" {
		return LinkEvidence{}, false
	}
	var at *MapRead
	for i := range read {
		if strings.EqualFold(read[i].Repo, repo) {
			at = &read[i]
		}
	}
	if at != nil && at.dir != "" {
		path = normPath(at.dir, path)
	} else {
		path = filepath.ToSlash(filepath.Clean(strings.TrimPrefix(path, "./")))
	}
	if filepath.IsAbs(path) || path == "." || path == ".." || strings.HasPrefix(path, "../") || len(path) > 300 {
		return LinkEvidence{}, false
	}
	ev := LinkEvidence{Repo: repo, Path: path, Line: max(0, line)}
	if at == nil || at.dir == "" {
		ev.Unchecked = true // from the index, not checked: shown as text, marked so
		return ev, true
	}
	if n, err := linesInTree(at.dir, path); err != nil || ev.Line > n {
		return LinkEvidence{}, false
	}
	if at.Head != "" {
		ev.URL = fmt.Sprintf("https://github.com/%s/blob/%s/%s", repo, at.Head, escapeRef(path))
		if ev.Line > 0 {
			ev.URL += fmt.Sprintf("#L%d", ev.Line)
		}
	}
	return ev, true
}

const maxEvidenceFile = 4 << 20 // evidence in a bigger file (a bundle, a data blob) is not checked, so not kept

// linesInTree counts the lines of a file in a checkout without leaving it (resolveInTree) and without reading more
// than maxEvidenceFile of it.
func linesInTree(tree, p string) (int, error) {
	full, err := resolveInTree(tree, p)
	if err != nil {
		return 0, err
	}
	f, err := os.Open(full)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > maxEvidenceFile {
		return 0, fmt.Errorf("not a file prism checks")
	}
	b, err := io.ReadAll(f)
	return bytes.Count(b, []byte("\n")) + 1, err
}

// applyLinkChange adds, re-notes or removes one admin or learned link (graph_edges.go), with the checks PUT
// /api/repos/{owner}/{name} makes (cleanLinks). Add links from -> to; edit and remove find the link whichever way it
// goes, and remove takes a link back the other way too, so the pair is no longer linked. want, when given, is the
// link as the proposal saw it: if its note or learned flag differs now, someone changed it since, and the change is
// refused rather than overwriting theirs.
func applyLinkChange(op, from, to, note string, want *RepoLink) error {
	note = flatLine(note, 500)
	fo, fn, _ := strings.Cut(from, "/")
	to2, tn, _ := strings.Cut(to, "/")
	fc, ok1 := repoConfig(fo, fn)
	tc, ok2 := repoConfig(to2, tn)
	if !ok1 || !ok2 {
		return codeErr{409, fmt.Sprintf("%s or %s is no longer listed", from, to)}
	}
	switch op {
	case "add":
		if pairLinked(fc.Repo, tc.Repo) {
			return codeErr{409, fmt.Sprintf("%s and %s are already linked", fc.Repo, tc.Repo)}
		}
		links := linksOf(fc.Repo)
		cleaned, err := cleanLinks(fc.Repo, append(links, RepoLink{Repo: tc.Repo, Note: note}))
		if err != nil {
			return err
		}
		return setLinks(fc.Repo, cleaned, "map chat")
	case "edit", "remove":
		cur, ok := linkOn(fc.Repo, tc.Repo)
		if !ok {
			return codeErr{409, fmt.Sprintf("%s and %s are no longer linked", fc.Repo, tc.Repo)}
		}
		if want != nil && (cur.Note != want.Note || (cur.Kind == "learned") != want.Learned) {
			return codeErr{409, fmt.Sprintf("the link between %s and %s changed since prism proposed this; dismiss it or ask again", fc.Repo, tc.Repo)}
		}
		if op == "edit" {
			return dbExec(`UPDATE repo_edges SET note = $2, updated_at = now() WHERE id = $1`, cur.ID, note)
		}
		// linked both ways: the back link goes too
		return dbExec(`DELETE FROM repo_edges WHERE kind IN ('admin', 'learned') AND
			((lower(from_repo) = $1 AND lower(to_repo) = $2) OR (lower(from_repo) = $2 AND lower(to_repo) = $1))`, strings.ToLower(fc.Repo), strings.ToLower(tc.Repo))
	}
	return codeErr{400, "op must be add, edit or remove"}
}

// ----- the answer -----

// chatCheckouts checks the repositories in pick out read-only at their main branch for a chat answer, side by side
// (each clone has its own lock) and for at most wait in all, saying how it goes through lr. Before each checkout
// checkoutRefusal may leave a repository out (too large, or the disk too full): it is listed with Skipped set and
// judged by its index. One that fails, or is still checking out at the deadline, is left out of the list (the answer
// goes by its index); a slow checkout is left to finish for a later answer. The list keeps pick's order.
func chatCheckouts(lr *chatRun, pick []string, tree func(o, n string, emit func(string)) (string, string, error), wait time.Duration) []MapRead {
	type got struct{ dir, head, skipped string }
	ch := make([]chan got, len(pick))
	for i, full := range pick {
		ch[i] = make(chan got, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					lr.note("read", fmt.Sprintf("Couldn’t check out %s; going by its index", full))
					ch[i] <- got{}
				}
			}()
			o, n, _ := strings.Cut(full, "/")
			if why := checkoutRefusal(o, n); why != "" { // too large, or the disk too full: its index will do
				lr.note("read", fmt.Sprintf("Not checking out %s (%s); going by its index", full, why))
				ch[i] <- got{skipped: why}
				return
			}
			lr.note("read", "Checking out "+full)
			dir, head, err := tree(o, n, func(s string) { lr.note("read", s) })
			if err != nil {
				lr.note("read", fmt.Sprintf("Couldn’t check out %s (%v); going by its index", full, err))
				dir = ""
			}
			ch[i] <- got{dir: dir, head: head}
		}()
	}
	var read []MapRead
	deadline, late := time.After(wait), false
	for i, full := range pick {
		var t got
		if !late {
			select {
			case t = <-ch[i]:
			case <-deadline:
				late = true // the ones after get no more time than they have had
			}
		}
		if late && t.dir == "" && t.skipped == "" {
			select {
			case t = <-ch[i]:
			default:
				lr.note("read", fmt.Sprintf("Checking out %s is taking too long; going by its index", full))
			}
		}
		switch {
		case t.skipped != "":
			read = append(read, MapRead{Repo: full, Skipped: t.skipped})
		case t.dir != "":
			read = append(read, MapRead{Repo: full, Head: t.head, dir: t.dir})
		}
	}
	return read
}

// runMapChat answers msg in the background and saves prism's answer with its steps and proposals.
func runMapChat(lr *chatRun, msg MapMsg) {
	defer learnRuns.CompareAndDelete(mapRunKey, lr)
	fail := func(err error, read []MapRead) {
		if _, e := appendMapChat(MapMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Steps: lr.snapshot(),
			Secs: lr.secs(), Read: read, Error: err.Error()}); e != nil {
			log.Printf("map chat: %v", e)
		}
	}
	defer func() { // runs before the slot is released: a panic ends this answer, not the server
		if r := recover(); r != nil {
			log.Printf("map chat: panic: %v", r)
			fail(fmt.Errorf("prism stopped with an internal error; try again"), nil)
		}
	}()
	repos := reposView()
	hist := loadMapChat()
	read := chatCheckouts(lr, mapReadSet(msg, hist, repos), mapTree, mapCheckoutWait)
	var dirs, skipped []string
	for _, r := range read {
		if r.Skipped != "" {
			skipped = append(skipped, fmt.Sprintf("%s (%s)", r.Repo, r.Skipped))
		} else {
			dirs = append(dirs, r.dir)
		}
	}
	if len(dirs) == 0 {
		if len(skipped) == 0 {
			fail(fmt.Errorf("couldn't check out any of the repositories to read"), nil)
			return
		}
		// every one it meant to read was left out on purpose: answer from the index, in an empty directory
		empty, err := os.MkdirTemp("", "prism-mapchat-")
		if err != nil {
			fail(err, read)
			return
		}
		defer os.RemoveAll(empty)
		dirs = append(dirs, empty)
	}
	var rb strings.Builder
	for _, r := range read {
		if r.dir != "" {
			ro, rn, _ := strings.Cut(r.Repo, "/")
			fmt.Fprintf(&rb, "- `%s` at %s (%s), read-only in `%s`\n", r.Repo, readBranchText(ro, rn), shortSHA(r.Head), r.dir)
		}
	}
	if rb.Len() == 0 {
		rb.WriteString("(none this time)\n")
	}
	var unread []string
	for _, c := range repos {
		if !slices.ContainsFunc(read, func(r MapRead) bool { return r.dir != "" && strings.EqualFold(r.Repo, c.Repo) }) {
			unread = append(unread, c.Repo)
		}
	}
	notRead := "Every listed repository is checked out."
	if len(unread) > 0 {
		notRead = fmt.Sprintf("Not checked out this time (you know them only from the index above): %s.", strings.Join(unread, ", "))
	}
	if len(skipped) > 0 {
		notRead += fmt.Sprintf(" Left out on purpose, so not read even when a message names them: %s.", strings.Join(skipped, "; "))
	}
	vars := map[string]string{
		"repos": mapReposBlock(repos), "links": mapLinksBlock(repoMap()), "read": rb.String(), "unread": notRead,
		"graph":   untrustedText(mapGraphBlock()),
		"history": mapHistory(hist, msg.ID), "message": untrustedText(msg.Text),
		"max_links": strconv.Itoa(maxStoredLinks), "max_props": strconv.Itoa(maxMapProps),
	}
	var out struct {
		Reply     string            `json:"reply"`
		Proposals []rawLinkProposal `json:"proposals"`
	}
	err := runModel(context.Background(), ModelRun{Prompt: fill(prompt("mapchat.md"), vars), Schema: mapChatSchema,
		Dir: dirs[0], AddDirs: dirs[1:], MaxTurns: 40, Timeout: 10 * time.Minute, Effort: "medium", MaxBudgetUSD: 2,
		Activity: func(a string) { lr.note("read", a) }, Thought: func(t string) { lr.note("think", t) }}, &out)
	if err != nil {
		fail(err, read)
		return
	}
	reply := MapMsg{Role: "prism", At: time.Now().Format(time.RFC3339), Text: strings.TrimSpace(out.Reply), Read: read,
		Steps: lr.snapshot(), Secs: lr.secs(), Proposals: cleanProposals(out.Proposals, reposView(), read)}
	if _, err := appendMapChat(reply); err != nil {
		log.Printf("map chat: %v", err)
	}
}

func mapChatRoutes(api registrar) {
	// a page of the conversation (pages.go): {messages, next_cursor}, with the answer being worked on as running
	view := func(p histPage) map[string]any {
		ms, next := threadPage(mapThread, p, func(m *MapMsg, id int64) { m.ID = strconv.FormatInt(id, 10) })
		out := map[string]any{"messages": ms, "next_cursor": next}
		if lr := mapRunning(); lr != nil {
			out["running"] = lr.view()
		}
		return out
	}
	api("GET /api/map/chat", func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := histPageOf(r, mapChatPage)
		if err != nil {
			return nil, err
		}
		return view(p), nil
	})

	api("POST /api/map/chat", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Text    string `json:"text"`
			Message string `json:"message"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		text := strings.TrimSpace(in.Text)
		if text == "" {
			text = strings.TrimSpace(in.Message)
		}
		if text == "" {
			return nil, codeErr{400, "empty message"}
		}
		if len([]rune(text)) > maxChatMessage {
			return nil, codeErr{400, fmt.Sprintf("keep a message under %d characters", maxChatMessage)}
		}
		if len(getSettings().Repos) == 0 {
			return nil, codeErr{400, "add repositories first: the map chat talks about the listed ones"}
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
		if _, busy := learnRuns.LoadOrStore(mapRunKey, lr); busy {
			return nil, codeErr{409, "prism is still answering the last message"}
		}
		msg, err := appendMapChat(MapMsg{Role: "user", By: requester(r), At: time.Now().Format(time.RFC3339), Text: text})
		if err != nil {
			learnRuns.CompareAndDelete(mapRunKey, lr)
			return nil, err
		}
		started = true
		go func() {
			defer release()
			runMapChat(lr, msg)
		}()
		return view(histPage{Limit: mapChatPage}), nil
	}))

	// Deciding one proposal: apply it (with the admin's note, when given) or dismiss it.
	decide := func(apply bool) handler {
		return adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
			var in struct {
				Index int     `json:"index"`
				Note  *string `json:"note"`
			}
			if err := decode(r, &in); err != nil {
				return nil, err
			}
			mapDecideMu.Lock()
			defer mapDecideMu.Unlock()
			id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
			m := &MapMsg{}
			if !getMessage(mapThread, id, m) || in.Index < 0 || in.Index >= len(m.Proposals) {
				return nil, codeErr{404, "no such proposal"}
			}
			p := &m.Proposals[in.Index]
			if p.Status != "pending" {
				return nil, codeErr{409, "this proposal was already " + p.Status}
			}
			by := requester(r)
			if apply {
				note := p.Note
				if in.Note != nil && p.Op != "remove" {
					note = flatLine(*in.Note, 500)
				}
				var want *RepoLink // the link as the card showed it
				switch p.Op {
				case "edit":
					want = &RepoLink{Note: p.Old, Learned: p.Learned}
				case "remove":
					want = &RepoLink{Note: p.Note, Learned: p.Learned}
				}
				if err := applyLinkChange(p.Op, p.From, p.To, note, want); err != nil {
					return nil, err
				}
				p.Status = "applied"
				if p.Op != "remove" {
					p.Note = note
				}
			} else {
				p.Status = "dismissed"
			}
			p.By, p.At = by, time.Now().Format(time.RFC3339)
			if err := updateMessage(mapThread, id, m); err != nil {
				return nil, err
			}
			return map[string]any{"proposal": p, "map": repoMap()}, nil
		})
	}
	api("POST /api/map/chat/{id}/apply", decide(true))
	api("POST /api/map/chat/{id}/dismiss", decide(false))
}
