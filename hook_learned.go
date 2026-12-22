package main

// What a pull request taught prism (ev-learned): the "Learned from this PR" panel on its review page, the "from #12"
// links on the Learnings page and in the learnings chat, and Undo for a rule a pull request added.
//
// Nothing new is recorded for it: everything is read from what the learning paths already keep in the database, so
// it stays true whichever path taught the lesson and however it was decided later:
//   - held_learning (mainbranch.go): lessons from a person's reply on prism's finding, held until the merge, and what
//     became of each (a rule, a proposal, dropped and why), with lesson_asks (asks.go) when the PR's people were asked;
//   - the learnings chat (learnchat.go): proposals about the pull request (its resolved discussions read at merge,
//     protected lessons, a Bypass note waiting for an admin) and whether an admin applied or discarded them;
//   - the rules themselves: every rule a pull request taught names it in its provenance comment ("from
//     https://github.com/o/n/pull/12 (...)"), which edits and dreaming keep (several pull requests after a merge of
//     rules), so the rules are where a rule's pull requests are recorded;
//   - decisions (decisions.go): a finding set aside without a note, one of prism's comments deleted on the pull
//     request or its review dismissed, counted as a signal only.
//
// Undo removes the rule through the one versioned write for learnings (applyRuleChangesAs, learnversions.go): it is a
// new version, so the Learnings page's History can put it back.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// learnedItem is one lesson a pull request taught, or tried to.
type learnedItem struct {
	Source  string `json:"source"`             // reply | ask | bypass | chat | merged | signal
	From    string `json:"from"`               // where it came from, in plain words
	Lesson  string `json:"lesson,omitempty"`   // what it says
	Outcome string `json:"outcome"`            // rule | admin | dropped | removed | changed | held | asked | confirmed | asking | signal
	Waits   bool   `json:"waits,omitempty"`    // nothing is learned from it until the pull request merges into the main branch
	Why     string `json:"why,omitempty"`      // what happened, in plain words (why it was dropped, what a signal counts for)
	Rule    string `json:"rule,omitempty"`     // the rule as it reads now
	RuleKey string `json:"rule_key,omitempty"` // finds the rule on the Learnings page and for Undo
	Finding string `json:"finding,omitempty"`  // the finding it is about
	By      string `json:"by,omitempty"`       // who taught it
	At      string `json:"at,omitempty"`
}

// prLearned is GET /api/reviews/{id}/learned: the pull request, whether it merged into the main branch, and its lessons.
type prLearned struct {
	Repo     string        `json:"repo"`
	Number   int           `json:"number"`
	ReviewID string        `json:"review_id,omitempty"` // the review page that shows the panel
	State    string        `json:"state"`               // open | merged | closed ("" when prism hasn't seen it)
	Settled  bool          `json:"settled"`             // merged or closed, and decided whether to learn from it
	IntoMain bool          `json:"into_main"`           // merged into the main branch: what it taught is learned
	Note     string        `json:"learn_note,omitempty"`
	Items    []learnedItem `json:"items"`
}

// prRefRe finds a pull request a rule's provenance names, and what follows it in brackets (how it was decided).
var prRefRe = regexp.MustCompile(`(?i)github\.com/([\w.-]+)/([\w.-]+)/pull/(\d+)(?:\s*\(([^)]*)\))?`)

// rulePR is one pull request a rule came from.
type rulePR struct {
	Repo   string `json:"repo"` // owner/name as the provenance spells it
	Number int    `json:"number"`
	how    string // the words in brackets after it ("thread decided by dev", "merged, resolved review threads")
}

// rulePRs is the pull requests a rule line came from, in order, each once. Only the provenance comment counts: a
// link in the rule's own text is not where it came from.
func rulePRs(line string) []rulePR {
	m := provRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return nil
	}
	var out []rulePR
	for _, x := range prRefRe.FindAllStringSubmatch(m[1], -1) {
		p := rulePR{Repo: x[1] + "/" + x[2], Number: atoiOr(x[3]), how: strings.TrimSpace(x[4])}
		if p.Number > 0 && !slices.ContainsFunc(out, func(q rulePR) bool { return q.Number == p.Number && strings.EqualFold(q.Repo, p.Repo) }) {
			out = append(out, p)
		}
	}
	return out
}

// ruleKey names a rule by its text, for links to it and for Undo (a rule edited since is another rule).
func ruleKey(text string) string { return hashID(text)[:10] }

// ruleSource is a rule and the pull requests it came from, for the Learnings page.
type ruleSource struct {
	Key  string   `json:"key"`
	Rule string   `json:"rule"`
	PRs  []rulePR `json:"prs"`
}

// ruleSources is the repository's rules that name the pull requests they came from. Older rules without one are left
// out: the page shows nothing for them.
func ruleSources(o, n string) []ruleSource {
	out := []ruleSource{}
	for _, l := range strings.Split(rulesOf(o, n), "\n") {
		if t := ruleText(l); t != "" {
			if ps := rulePRs(l); len(ps) > 0 {
				out = append(out, ruleSource{Key: ruleKey(t), Rule: t, PRs: ps})
			}
		}
	}
	return out
}

// prRule is a rule that came from the pull request being read.
type prRule struct {
	Text, Key, How string
	FPs            []string
	used           bool // already shown with the lesson that made it
}

func prRules(o, n string, num int) []*prRule {
	var out []*prRule
	for _, l := range strings.Split(rulesOf(o, n), "\n") {
		t := ruleText(l)
		if t == "" {
			continue
		}
		ps := rulePRs(l)
		i := slices.IndexFunc(ps, func(p rulePR) bool { return p.Number == num && strings.EqualFold(p.Repo, o+"/"+n) })
		if i < 0 {
			continue
		}
		r := &prRule{Text: t, Key: ruleKey(t), How: ps[i].how}
		for _, kv := range kvRe.FindAllStringSubmatch(provRe.FindStringSubmatch(strings.TrimSpace(l))[1], -1) {
			if kv[1] == "fp" {
				r.FPs = strings.Split(strings.Trim(kv[2], `"`), ",")
			}
		}
		out = append(out, r)
	}
	return out
}

// takeRule finds the rule a lesson became, not shown yet: by its text as stored, else by the finding it came from (an
// admin may have reworded it).
func takeRule(rs []*prRule, text, fp string) *prRule {
	for _, pass := range []func(r *prRule) bool{
		func(r *prRule) bool { return text != "" && r.Text == safeRule(text) },
		func(r *prRule) bool { return fp != "" && slices.Contains(r.FPs, fp) },
	} {
		for _, r := range rs {
			if !r.used && pass(r) {
				r.used = true
				return r
			}
		}
	}
	return nil
}

func (it *learnedItem) asRule(r *prRule) {
	it.Outcome, it.Rule, it.RuleKey = "rule", r.Text, r.Key
}

// fromProposal is what an admin did with a change proposed in the learnings chat.
func (it *learnedItem) fromProposal(p *RuleProposal, c RuleChange, rs []*prRule) {
	switch p.Status {
	case "pending":
		it.Outcome, it.Why = "admin", "Waiting for an admin in the learnings chat."
	case "discarded":
		it.Outcome, it.Why = "dropped", "An admin discarded it in the learnings chat."
	case "applied":
		i := slices.IndexFunc(p.Kept, func(k RuleChange) bool {
			return k.Op == c.Op && k.Old == c.Old && k.Why == c.Why && k.Fingerprint == c.Fingerprint
		})
		switch {
		case i < 0:
			it.Outcome, it.Why = "dropped", "An admin left it out when applying the others."
		case c.Op == "edit":
			it.Outcome, it.Why, it.Lesson = "changed", "An admin changed an existing rule with it.", p.Kept[i].Text
		case c.Op == "remove":
			it.Outcome, it.Why = "changed", "An admin removed the rule."
		default:
			it.Lesson = p.Kept[i].Text
			if r := takeRule(rs, p.Kept[i].Text, c.Fingerprint); r != nil {
				it.asRule(r)
			} else {
				it.Outcome, it.Why = "removed", "Added as a rule, then removed from the rules."
			}
		}
	}
}

// heldFrom says where a lesson held for the merge came from.
func heldFrom(hl heldLesson) string {
	who := cmp.Or(hl.By, "A person")
	if hl.Finding.Title == "" {
		return who + " replied on one of prism's findings"
	}
	return fmt.Sprintf("%s replied on prism's finding “%s”", who, hl.Finding.Title)
}

// ruleFrom says where a rule from this pull request came from, when no other record of it is left: from the words its
// provenance has after the pull request.
func ruleFrom(how string) (source, from string) {
	h := strings.ToLower(how)
	switch {
	case strings.Contains(h, "merged, resolved"):
		return "merged", "The team's resolved discussions, read when it merged"
	case strings.Contains(h, "learnings chat"):
		return "chat", "What someone said in the learnings chat about this PR"
	case strings.Contains(h, "github") || strings.Contains(h, "ask"):
		return "ask", "An answer on the PR to prism's question about a lesson (" + how + ")"
	case strings.Contains(h, "decided by") || strings.Contains(h, "reply by"):
		return "reply", "A reply on one of prism's findings (" + how + ")"
	}
	return "bypass", "A Bypass with a note on one of prism's findings"
}

// signalDecision: a decision that counts for learning only as a signal (no rule text): a finding set aside without a
// note, one of prism's comments deleted on the pull request, prism's review dismissed.
func signalDecision(d Decision) bool {
	return d.Outcome == "dismissed" || strings.Contains(d.Outcome, "removed") || strings.Contains(d.Outcome, "deleted")
}

func signalFrom(d Decision) string {
	who := cmp.Or(d.By, "Someone")
	s := strings.ToLower(d.Outcome + " " + d.Source + " " + d.Event + " " + d.Reason)
	switch {
	case d.Source == "removed": // a person deleted prism's inline comment (hook_prism_own.go)
		return fmt.Sprintf("%s deleted prism's comment “%s” on the PR", who, d.Title)
	case d.Source == "review_dismissed": // a person dismissed prism's review (hook_prism_own.go)
		return fmt.Sprintf("%s dismissed prism's review with the finding “%s”", who, d.Title)
	case strings.Contains(s, "delet") || strings.Contains(s, "removed"):
		return fmt.Sprintf("%s deleted prism's comment “%s” on the PR", who, d.Title)
	case strings.Contains(s, "review") && strings.Contains(s, "dismiss"):
		return fmt.Sprintf("%s dismissed prism's review with the finding “%s”", who, d.Title)
	}
	return fmt.Sprintf("“%s” was dismissed without a note", d.Title)
}

// loadPRLearned reads everything the pull request taught. It never calls GitHub: it is what the database says now.
func loadPRLearned(o, n string, num int) (prLearned, error) {
	out := prLearned{Repo: o + "/" + n, Number: num, Items: []learnedItem{}}
	out.State = loadPRState(o, n, num).State
	pl := loadPRLearn(o, n, num)
	out.Settled, out.IntoMain, out.Note = pl.Settled, pl.IntoMain, pl.Note
	rules := prRules(o, n, num)

	// the learnings chat's proposals about this pull request
	type prop struct {
		m    LearnMsg
		used bool
	}
	var props []*prop
	err := dbRows(`SELECT id, body FROM messages WHERE thread = $1 AND body->>'pr' = $2 AND body ? 'proposal' ORDER BY id`,
		[]any{learnThread(o, n), strconv.Itoa(num)}, func(r pgx.Rows) error {
			var id int64
			var b []byte
			if err := r.Scan(&id, &b); err != nil {
				return err
			}
			p := &prop{}
			if json.Unmarshal(b, &p.m) == nil && p.m.Proposal != nil && !p.m.Proposal.PerItem && p.m.Proposal.Import == nil {
				props = append(props, p)
			}
			return nil
		})
	if err != nil {
		return out, err
	}
	// takeProp finds the proposal a protected lesson became (proposeFromReply), by the finding it is about
	takeProp := func(fp string) *prop {
		for _, p := range props {
			if !p.used && p.m.Source == "reply" && slices.ContainsFunc(p.m.Proposal.Changes, func(c RuleChange) bool { return c.Fingerprint == fp }) {
				p.used = true
				return p
			}
		}
		return nil
	}

	// lessons from people's replies, held for the merge, and what became of each
	seen := map[string]bool{} // findings that taught a lesson: a signal from them isn't listed again
	err = dbRows(`SELECT h.status, h.note, h.body, h.created_at, coalesce(a.state, ''), coalesce(a.body->>'lesson', ''), coalesce(a.body, '{}')
		FROM held_learning h LEFT JOIN lesson_asks a ON a.held_id = h.id
		WHERE h.repo = $1 AND h.number = $2 AND h.kind = 'lesson' ORDER BY h.id`, []any{repoKey(o, n), num}, func(r pgx.Rows) error {
		var status, note, askState, askLesson string
		var b, ab []byte
		var at time.Time
		if err := r.Scan(&status, &note, &b, &at, &askState, &askLesson, &ab); err != nil {
			return err
		}
		var hl heldLesson
		if json.Unmarshal(b, &hl) != nil {
			return nil
		}
		seen[hl.Finding.Fingerprint] = true
		it := learnedItem{Source: "reply", From: heldFrom(hl), Lesson: hl.Lesson, Finding: hl.Finding.Title, By: hl.By, At: at.Format(time.RFC3339)}
		if askState != "" && !(status == "held" && askState == askPosting) { // not on GitHub yet: nobody was asked
			it.Source, it.From = "ask", heldFrom(hl)+"; the PR's people were asked to confirm it on the PR"
			it.Lesson = cmp.Or(askLesson, it.Lesson) // a correction they confirmed replaces it
		}
		switch status {
		case "held":
			it.Waits = true
			ask := lessonAsk{}
			json.Unmarshal(ab, &ask)
			then := "Used once the PR merges into the main branch."
			if ask.needsAdminToo() {
				then = "Once the PR merges into the main branch, an admin adds it to the rules."
			}
			switch { // asked in prism's reply, before the merge (asks_early.go)
			case askState == askAsking:
				it.Outcome, it.Why = "asked", "prism asked in its reply on the PR; nobody has answered yet. Nothing is learned before the PR merges into the main branch."
			case askState == askWaiting && ask.Outcome == "admin_keep":
				it.Outcome, it.Why = "confirmed", "Kept by an admin. "+then
			case askState == askWaiting && ask.Outcome == "skipped":
				it.Outcome, it.Why = "confirmed", "An admin chose not to ask on the PR. "+then
			case askState == askWaiting:
				it.Outcome, it.Why = "confirmed", fmt.Sprintf("Confirmed on the PR by %s. %s", ask.DecidedBy, then)
			case askState == askAdmin:
				it.Outcome, it.Why = "admin", "People on the PR didn't settle it: waiting for an admin on the Learnings page."
			default:
				it.Outcome, it.Why = "held", "Waits until the PR merges into the main branch."
			}
		case "asking":
			it.Outcome, it.Why = "asking", "Waiting for the PR's people to confirm it on the PR."
			if askState == askAdmin {
				it.Outcome, it.Why = "admin", "Waiting for an admin on the Learnings page."
			}
		case "dropped":
			it.Outcome, it.Why = "dropped", cmp.Or(note, "Not learned.")
		default: // learned: note is what it became
			switch note {
			case "proposal":
				if p := takeProp(hl.Finding.Fingerprint); p != nil {
					i := slices.IndexFunc(p.m.Proposal.Changes, func(c RuleChange) bool { return c.Fingerprint == hl.Finding.Fingerprint })
					it.fromProposal(p.m.Proposal, p.m.Proposal.Changes[i], rules)
				} else {
					it.Outcome, it.Why = "admin", "Proposed to an admin in the learnings chat."
				}
			default:
				if rl := takeRule(rules, it.Lesson, hl.Finding.Fingerprint); rl != nil {
					it.asRule(rl)
				} else {
					it.Outcome, it.Why = "removed", "Added as a rule, then removed from the rules."
				}
			}
		}
		out.Items = append(out.Items, it)
		return nil
	})
	if err != nil {
		return out, err
	}

	// the other proposals: the resolved discussions read at merge, a Bypass note for an admin, the learnings chat
	for _, p := range props {
		if p.used {
			continue
		}
		for _, c := range p.m.Proposal.Changes {
			it := learnedItem{Lesson: cmp.Or(c.Text, c.Old), At: p.m.At}
			switch p.m.Source {
			case "merged":
				it.Source, it.From = "merged", "The team's resolved discussions, read when it merged"
			case "reply":
				it.Source, it.From = "bypass", "A note on one of prism's findings ("+cmp.Or(c.Why, "a reply or a Bypass")+")"
			default:
				it.Source, it.From = "chat", "What someone said in the learnings chat about this PR"
			}
			it.fromProposal(p.m.Proposal, c, rules)
			out.Items = append(out.Items, it)
		}
	}

	// the rules from this pull request no record above accounts for: a Bypass with a note, a lesson asked about
	for _, r := range rules {
		if r.used {
			continue
		}
		it := learnedItem{Lesson: r.Text}
		it.Source, it.From = ruleFrom(r.How)
		it.asRule(r)
		out.Items = append(out.Items, it)
	}

	// signals: the newest per finding, unless that finding already taught a lesson above
	ds, err := dbJSONs[Decision](`SELECT body FROM decisions WHERE repo = $1 AND body->>'pr' = $2 ORDER BY id DESC`, repoKey(o, n), strconv.Itoa(num))
	if err != nil {
		return out, err
	}
	for _, r := range rules {
		for _, fp := range r.FPs {
			seen[fp] = true
		}
	}
	for _, p := range props {
		for _, c := range p.m.Proposal.Changes {
			seen[c.Fingerprint] = true
		}
	}
	for _, d := range ds {
		if d.Fingerprint == "" || seen[d.Fingerprint] {
			continue
		}
		seen[d.Fingerprint] = true
		if !signalDecision(d) {
			continue
		}
		it := learnedItem{Source: "signal", From: signalFrom(d), Finding: d.Title, By: d.By, At: d.At, Outcome: "signal"}
		it.Why = fmt.Sprintf("Counted as a signal only: prism raises %s findings like it less often.", cmp.Or(d.Category, "these"))
		if !out.IntoMain {
			it.Why = "Counted as a signal only, once the PR merges into the main branch."
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}

// prReviewID is the review page of a pull request: its newest finished review, else its newest.
func prReviewID(o, n string, num int) string {
	var id string
	if err := dbScan(`SELECT id FROM reviews WHERE repo = $1 AND number = $2 AND NOT replay ORDER BY status = 'done' DESC, created_at DESC LIMIT 1`,
		[]any{repoKey(o, n), num}, &id); err != nil && !noRows(err) {
		log.Printf("review of %s/%s#%d: %v", o, n, num, err)
	}
	return id
}

// undoPRRule removes a rule the pull request added, by, through the one versioned write (learnversions.go): the
// change is a new version (the Learnings page's History can restore it), and the removed rule goes to the archive.
func undoPRRule(o, n string, num int, key, by string) error {
	for _, r := range prRules(o, n, num) {
		if r.Key == key {
			_, err := applyRuleChangesAs(o, n, []RuleChange{{Op: "remove", Old: r.Text, Why: fmt.Sprintf("undone from what #%d taught", num)}},
				"", ruleMeta{By: by, Source: srcManual, PRs: []int{num}, Note: fmt.Sprintf("Undo: a rule from #%d", num)})
			return err
		}
	}
	return codeErr{404, "that rule from this PR isn't in the rules any more"}
}

func prParams(r *http.Request) (string, string, int, error) {
	o, n, err := repoParams(r)
	if err != nil {
		return "", "", 0, err
	}
	num := atoiOr(r.PathValue("number"))
	if num <= 0 {
		return "", "", 0, codeErr{400, "bad pull request number"}
	}
	return o, n, num, nil
}

func learnedRoutes(api registrar) {
	// What a review's pull request taught prism ("Learned from this PR" on the review page).
	api("GET /api/reviews/{id}/learned", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, err := find(r)
		if err != nil {
			return nil, err
		}
		rv.mu.Lock()
		o, n, num := rv.PR.Owner, rv.PR.Repo, rv.PR.Number
		rv.mu.Unlock()
		out, err := loadPRLearned(o, n, num)
		out.ReviewID = rv.ID
		return out, err
	})
	// The same for a pull request, with its review page when it has one (links from the Learnings page and Schedules).
	api("GET /api/learned/{owner}/{repo}/{number}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, num, err := prParams(r)
		if err != nil {
			return nil, err
		}
		out, err := loadPRLearned(o, n, num)
		out.ReviewID = prReviewID(o, n, num)
		return out, err
	})
	// Undo a rule the pull request added: {rule_key}. Changing the rules is an admin's.
	api("POST /api/learned/{owner}/{repo}/{number}/undo", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, num, err := prParams(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			RuleKey string `json:"rule_key"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		noteAudit(r, fmt.Sprintf("%s/%s#%d", o, n, num), "rule", in.RuleKey)
		if err := undoPRRule(o, n, num, in.RuleKey, requester(r)); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	}))
}
