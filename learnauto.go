package main

// "Apply learnings automatically" (Settings → Repositories; the team's shared learnings have the same switch on the
// Learnings page). Off, every proposed learning change waits in the learnings chat for an admin. On, a proposal is
// applied the moment it is made: from the learnings chat, from reading a merged pull request, from nightly dreaming,
// from a person's reply on a finding, from the repository chat, cross-repo suggestions for the team's learnings, and
// lessons asked about on GitHub that nobody answered.
//
// Changes about security or data, and edits or removals of a rule a person wrote (ruleNeedsAdmin), still wait for an
// admin unless the second switch, "Also apply security, data and changes to people's own rules", is on too. Imports
// from files and dreaming's items that are not learnings (links, summaries, security helpers) always wait.
//
// An applied change is posted in the learnings chat as "Applied automatically", with what changed, where it came
// from and Undo, which writes back the rules from before it (learnversions.go undoBatch: a new version, nothing
// deleted). It is decided, so it never counts as waiting.
//
// Each proposal is stored in the chat first, as waiting, and applied after: a failure leaves it for an admin, and a
// redelivered event finds the stored message (each source's own key) instead of applying twice.

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// LearnAuto marks a learnings chat message applied automatically: Batch finds the versions it wrote, for Undo.
type LearnAuto struct {
	Batch    string `json:"batch"`
	Failed   string `json:"failed,omitempty"` // it couldn't be applied: it waits for an admin
	Undone   string `json:"undone,omitempty"`
	UndoneBy string `json:"undone_by,omitempty"`
}

func newBatch() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "auto:" + hex.EncodeToString(b)
}

// autoLearn is whether a repository's (repo acrossRepos: the team's) proposals are applied automatically, and
// whether security, data and people's own rules are too.
func autoLearn(o, n string) (on, all bool) {
	if o == "" || o+"/"+n == acrossRepos {
		s := getSettings()
		return s.TeamAutoLearn, s.TeamAutoLearn && s.TeamAutoLearnAll
	}
	c, ok := repoConfig(o, n)
	return ok && c.AutoLearn, ok && c.AutoLearn && c.AutoLearnAll
}

// ruleNeedsAdmin: a change that model output alone, or one person's word, must not make: editing or removing a rule
// a person wrote (it is the origin of every rule prism didn't write itself), and anything about security or data, or
// whose text is on a protected topic (protectedNote). it is the rule changed, nil for an add.
func ruleNeedsAdmin(it *Item, c RuleChange) bool {
	cats := []string{c.Category}
	human := false
	if it != nil {
		cats = append(cats, it.Cats...)
		human = it.Origin == "human" || rewordedProtected(it) // the rule as it stands, too: a remove has no new text
	}
	return human || c.Protected || protectedKind(c.Category, c.Severity) ||
		slices.ContainsFunc(cats, func(cat string) bool { return protectedKind(cat, "") }) || protectedNote(c.Text)
}

// rewordedProtected: a rule whose wording was changed after prism wrote it (edited=: before personsProv, a person's
// rewording kept origin=) and now reads as a protected topic: prism doesn't change or retire it alone.
func rewordedProtected(it *Item) bool { return it.Edited != "" && protectedNote(it.Text) }

// personsProv is a rule's kept provenance after a person changed its wording: without origin=, so the rule is theirs
// (origin human) and prism no longer changes it alone (ruleNeedsAdmin, retireAuto).
func personsProv(prov string) string {
	return strings.TrimSpace(originKV.ReplaceAllString(prov, ""))
}

var originKV = regexp.MustCompile(`\s*\borigin=("[^"]*"|\S+)`)

var editedKV = regexp.MustCompile(`\s*\bedited=\S+`)

// markPersonEdits is after, a document a person wrote by hand (the Learnings page, an edited import), with every rule
// prism wrote (origin=) whose wording isn't in before made the person's, as the chat's edit does: personsProv and
// edited=now. A rule left as it was keeps its provenance; one moved keeps it too (its text is in before).
func markPersonEdits(before, after, now string) string {
	had := map[string]bool{}
	for _, it := range parseLearnings(before).items {
		had[it.Text] = true
	}
	items := parseLearnings(after).items
	if len(items) == 0 {
		return after
	}
	lines := strings.Split(after, "\n")
	for i := len(items) - 1; i >= 0; i-- { // from the end: a replaced span doesn't move the ones before it
		it := items[i]
		if it.Origin == "human" || had[it.Text] || it.end > len(lines) {
			continue
		}
		pm := provRe.FindStringSubmatch(spanText(lines[it.start:it.end]))
		if pm == nil {
			continue
		}
		prov := strings.TrimSpace(editedKV.ReplaceAllString(personsProv(pm[1]), ""))
		lines = slices.Replace(lines, it.start, it.end, fmt.Sprintf("- %s <!-- %s edited=%s -->", it.Text, prov, now))
	}
	return strings.Join(lines, "\n")
}

// sharedRuleOp: dreaming's suggestions for the team's shared learnings (dream_share.go), governed by the team's switch.
func sharedRuleOp(op string) bool { return op == "share_move" || op == "share_conflict" }

// autoAllowed: c may be applied without an admin in repository o/n now.
func autoAllowed(o, n string, c RuleChange) bool {
	var on, all bool
	switch {
	case c.Op == "add" || c.Op == "edit" || c.Op == "remove":
		on, all = autoLearn(o, n)
	case sharedRuleOp(c.Op):
		on, all = autoLearn("", "")
	default:
		return false // not a learning: links, summaries and security helpers wait for an admin
	}
	return on && (all || !needsAdmin(o, n, c))
}

// needsAdmin is ruleNeedsAdmin for any learning change: a suggestion for the team's learnings touches every local
// rule it removes or marks.
func needsAdmin(o, n string, c RuleChange) bool {
	itemIn := func(o, n, text string) *Item {
		for _, it := range parseLearnings(rulesOf(o, n)).items {
			if it.Text == text {
				return it
			}
		}
		return nil
	}
	if !sharedRuleOp(c.Op) {
		if c.Op == "add" {
			return ruleNeedsAdmin(nil, c)
		}
		it := itemIn(o, n, c.Old)
		if it == nil { // a rule that can't be found can't be shown to be prism's own: an admin decides (fail closed)
			return true
		}
		return ruleNeedsAdmin(it, c)
	}
	if ruleNeedsAdmin(nil, c) {
		return true
	}
	var local [][2]string // repo, text
	for _, r := range strings.Fields(c.Data["repos"]) {
		for _, t := range strings.Split(c.Data["copy:"+r], "\n") {
			local = append(local, [2]string{r, strings.TrimSpace(t)})
		}
	}
	for _, side := range []string{"a", "b"} {
		if c.Data[side+"_where"] == "local" {
			local = append(local, [2]string{c.Data[side+"_repo"], c.Data[side+"_text"]})
		}
	}
	for _, l := range local {
		ro, rn, ok := strings.Cut(l[0], "/")
		if l[1] == "" || !ok {
			continue
		}
		if it := itemIn(ro, rn, l[1]); it == nil || ruleNeedsAdmin(it, RuleChange{Op: "remove", Old: l[1]}) {
			return true
		}
	}
	return false
}

// metaFor is the version record of a kept dreaming item: the automatic one it carries, else an admin's keep.
func (c RuleChange) metaFor(by, source string) ruleMeta {
	if c.meta != nil {
		return *c.meta
	}
	return ruleMeta{By: by, Source: source, Note: keptNote + by} // Undo of it marks the item undone (restoreDreamAt)
}

// msgMeta is what a version records about a chat message's proposal: where it came from and its pull requests.
func msgMeta(m *LearnMsg) ruleMeta {
	r := ruleMeta{Source: srcChat, Note: "From the learnings chat"}
	switch m.Source {
	case "merged":
		r.Source, r.Note = srcMerge, fmt.Sprintf("From merged #%d", m.PR)
	case "reply":
		r.Source, r.Note = srcReply, fmt.Sprintf("From a reply on #%d", m.PR)
	case "repochat":
		r.Source, r.Note = srcRepoChat, "From the repository chat"
	case "ask":
		r.Source, r.Note = srcAsk, fmt.Sprintf("A lesson asked about on #%d", m.PR)
	case "dream":
		r.Source, r.Note = srcDream, "From nightly dreaming"
	}
	if m.Proposal != nil {
		r.PRs = prsIn(m.Proposal.From)
	}
	if m.PR > 0 && !slices.Contains(r.PRs, m.PR) {
		r.PRs = append(r.PRs, m.PR)
	}
	return r
}

// msgSourceOf is the chat message source for a version source (the pill the chat shows).
func msgSourceOf(src string) string {
	switch src {
	case srcMerge:
		return "merged"
	case srcReply:
		return "reply"
	case srcRepoChat:
		return "repochat"
	case srcAsk:
		return "ask"
	}
	if strings.HasPrefix(src, srcDream) {
		return "dream"
	}
	return ""
}

// askMeta is the version record of a lesson asked about on GitHub; "applied after N days without an answer"
// (lessonAsk.confirm's "auto") was applied automatically.
func askMeta(a *lessonAsk, how string) ruleMeta {
	m := metaOf(askSource(a, how))
	m.Source, m.PRs = srcAsk, []int{a.Number}
	m.Auto = strings.HasPrefix(how, "applied after")
	if m.Auto {
		m.By, m.Note = "prism", fmt.Sprintf("Nobody answered on GitHub in %d days", a.Days)
	}
	return m
}

// postProposal stores a prism message with a proposal in the repository's learnings chat. With "Apply learnings
// automatically" on, what may be applied is posted as its own message and applied at once; the rest waits in m. A
// regression case (a `prism eval` case, no person's rule) waits with the rest, or goes with the applied message when
// nothing else waits, so an applied lesson leaves nothing waiting. It returns the first message stored.
func postProposal(o, n string, m LearnMsg) (LearnMsg, error) {
	p := m.Proposal
	if p == nil || p.Import != nil || p.PerItem || p.Status != "pending" {
		return appendLearnChat(o, n, m)
	}
	var auto, wait []RuleChange
	for _, c := range p.Changes {
		if autoAllowed(o, n, c) {
			auto = append(auto, c)
		} else {
			wait = append(wait, c)
		}
	}
	if len(auto) == 0 {
		return appendLearnChat(o, n, m)
	}
	var first LearnMsg
	if len(wait) > 0 {
		w, wp := m, *p
		wp.Changes = wait
		w.Proposal = &wp
		var err error
		if first, err = appendLearnChat(o, n, w); err != nil {
			return first, err
		}
	}
	a, ap := m, *p
	ap.Changes = auto
	if len(wait) > 0 {
		ap.Regression = nil
	}
	a.Proposal, a.Auto = &ap, &LearnAuto{Batch: newBatch()}
	stored, err := appendLearnChat(o, n, a)
	if err != nil {
		if first.ID != "" {
			return first, nil // the rest waits; these were not stored, so they are asked again where the source retries
		}
		return stored, err
	}
	applyAutoMsg(o, n, stored.ID)
	if first.ID != "" {
		return first, nil
	}
	return stored, nil
}

// applyAutoMsg applies a stored automatic proposal, unless someone decided it meanwhile, and marks it applied, or
// failed (then it waits for an admin like any proposal).
func applyAutoMsg(o, n, id string) {
	learnChatMu.Lock()
	defer learnChatMu.Unlock()
	mid, _ := strconv.ParseInt(id, 10, 64)
	m := &LearnMsg{}
	if !getMessage(learnThread(o, n), mid, m) || m.Proposal == nil || m.Auto == nil || m.Proposal.Status != "pending" {
		return
	}
	p := m.Proposal
	meta := msgMeta(m)
	meta.By, meta.Auto, meta.Batch = "prism", true, m.Auto.Batch
	meta.Note = "Applied automatically: " + strings.ToLower(meta.Note[:1]) + meta.Note[1:]
	if _, err := applyRuleChangesAs(o, n, p.Changes, p.From, meta); err != nil {
		log.Printf("learnings %s/%s: applying automatically: %v", o, n, err)
		m.Auto.Failed = err.Error()
	} else {
		if g := p.Regression; g != nil {
			name := fmt.Sprintf("learned-%d", mid) // the name an admin's apply gives it (learnchat.go)
			if err := writeRegressionCase(name, g.ReviewID, g.Path, g.StartLine, g.EndLine); err != nil {
				log.Printf("learnings %s/%s: regression case: %v", o, n, err)
			} else {
				p.EvalCase = name
			}
		}
		p.Status, p.Kept, p.By, p.At = "applied", p.Changes, "prism", time.Now().Format(time.RFC3339)
		m.Text = strings.TrimSpace(m.Text + "\n\nApplied automatically: “Apply learnings automatically” is on for this repository. Undo puts the rules back.")
	}
	if err := updateMessage(learnThread(o, n), mid, m); err != nil {
		log.Printf("learnings %s/%s: %v", o, n, err)
	}
}

// noteAutoApplied posts a change a writer applied automatically by itself (a lesson nobody answered) in the
// learnings chat, decided, with Undo.
func noteAutoApplied(o, n string, m ruleMeta, cs []RuleChange, from string) {
	now := time.Now().Format(time.RFC3339)
	pr := 0
	if len(m.PRs) > 0 {
		pr = m.PRs[0]
	}
	text := "Applied automatically."
	if m.Note != "" {
		text = m.Note + ": applied automatically."
	}
	if _, err := appendLearnChat(o, n, LearnMsg{Role: "prism", At: now, PR: pr, Source: msgSourceOf(m.Source), Text: text, Auto: &LearnAuto{Batch: m.Batch},
		Proposal: &RuleProposal{Status: "applied", Changes: cs, Kept: cs, From: from, By: "prism", At: now}}); err != nil {
		log.Printf("learnings %s/%s: posting what was applied automatically: %v", o, n, err)
	}
}

// autoDreamItems applies tonight's dreaming items that may be applied automatically, as one message of their own (the
// same "dream" source, so they are never asked about again), and returns the rest, which wait for an admin. The
// caller holds learnChatMu.
func autoDreamItems(o, n string, cs []RuleChange, from string) []RuleChange {
	var auto, wait []RuleChange
	for _, c := range cs {
		if autoAllowed(o, n, c) {
			auto = append(auto, c)
		} else {
			wait = append(wait, c)
		}
	}
	if len(auto) == 0 {
		return cs
	}
	batch := newBatch()
	p := &RuleProposal{Status: "pending", PerItem: true, Changes: auto, From: from}
	m, err := appendLearnChat(o, n, LearnMsg{Role: "prism", Source: "dream", Key: "dream:" + batch, At: time.Now().Format(time.RFC3339), Text: dreamMsgText(p), Proposal: p, Auto: &LearnAuto{Batch: batch}})
	if err != nil {
		log.Printf("learnings %s/%s: %v", o, n, err)
		return cs // not stored: they wait in tonight's message instead
	}
	now := time.Now().Format(time.RFC3339)
	var failed []string
	for i := range p.Changes {
		c := &p.Changes[i]
		k := *c
		src := srcDream + ":" + c.Pass
		if sharedRuleOp(c.Op) {
			src = srcShared
		}
		k.meta = &ruleMeta{By: "prism", Source: src, Auto: true, Batch: batch, Note: "Dreaming: applied automatically"}
		if err := applyDreamChange(o, n, k, from, "prism"); err != nil {
			failed = append(failed, err.Error())
			continue // it waits for an admin in this message
		}
		c.Status, c.By, c.At = "kept", "prism", now
		p.Kept = append(p.Kept, *c)
	}
	if len(failed) > 0 {
		m.Auto.Failed = strings.Join(failed, "; ")
	} else {
		p.Status, p.By, p.At = "applied", "prism", now
	}
	m.Text = dreamMsgText(p)
	id, _ := strconv.ParseInt(m.ID, 10, 64)
	if err := updateMessage(learnThread(o, n), id, &m); err != nil {
		log.Printf("learnings %s/%s: %v", o, n, err)
	}
	return wait
}

func learnAutoRoutes(api registrar) {
	// Undo of a change applied automatically: the rules it wrote go back to how they were before it, as new versions.
	api("POST /api/learnings/{owner}/{repo}/chat/{id}/undo", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		learnChatMu.Lock()
		defer learnChatMu.Unlock()
		m := &LearnMsg{}
		if !getMessage(learnThread(o, n), id, m) || m.Auto == nil {
			return nil, codeErr{404, "no change applied automatically here"}
		}
		if m.Auto.Undone != "" {
			return nil, codeErr{409, "this was already undone"}
		}
		by := requester(r)
		if err := undoBatch(m.Auto.Batch, by); err != nil {
			return nil, err
		}
		m.Auto.Undone, m.Auto.UndoneBy = time.Now().Format(time.RFC3339), by
		if err := updateMessage(learnThread(o, n), id, m); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}))
	// The team's shared learnings' switches.
	api("GET /api/learnings/team/auto", func(w http.ResponseWriter, r *http.Request) (any, error) {
		s := getSettings()
		return map[string]bool{"on": s.TeamAutoLearn, "all": s.TeamAutoLearnAll}, nil
	})
	api("PUT /api/learnings/team/auto", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			On  bool `json:"on"`
			All bool `json:"all"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if err := updateSettings(func(s *Settings) { s.TeamAutoLearn, s.TeamAutoLearnAll = in.On, in.All }); err != nil {
			return nil, err
		}
		return map[string]bool{"on": in.On, "all": in.All}, nil
	}))
}

// sourceLabel names a version's source in plain words (the history and the chat say it the same way).
func sourceLabel(src string) string {
	if p, ok := strings.CutPrefix(src, srcDream+":"); ok {
		if dp := dreamPasses[p]; dp != nil {
			return "Nightly dreaming: " + dp.Name
		}
		return "Nightly dreaming"
	}
	return cmp.Or(map[string]string{srcManual: "Edited by hand", srcChat: "Learnings chat", srcLesson: "Lesson from a review thread",
		srcBypass: "Bypass note", srcMerge: "Merged pull request", srcReply: "A person's reply", srcRepoChat: "Repository chat",
		srcAsk: "Lesson asked on GitHub", srcDream: "Nightly dreaming", srcImport: "Import from files", srcShared: "Team learnings",
		srcRestore: "Restore"}[src], src)
}
