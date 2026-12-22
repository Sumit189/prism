package main

// Dreaming: a nightly, offline consolidation of each repository's local learnings, the way sleep-time compute
// (Lin et al., 2025, arXiv:2504.13171) moves thinking out of the review's critical path. The design follows the
// failure modes the literature measured:
//   - The model never rewrites the file. ACE (Zhang et al., ICLR 2026, arXiv:2510.04618) measured "context
//     collapse" from full rewrites (18,282 tokens down to 122, accuracy below no memory at all). Instead it proposes
//     ExpeL-style operations (Zhao et al., AAAI-24, arXiv:2308.10144) and Go validates and applies them.
//   - Evidence is counted by code, not judged by the model: each rule carries helpful/harmful counters from the
//     decision log (dismissals and disputes that agree with it; posted and fixed findings that contradict it).
//   - A new rule needs at least two independent dismissals saying the same thing (ExpeL's corroboration).
//   - Contradictions follow Anthropic's dreaming guidance: keep the later correction when it plainly is one,
//     otherwise keep both and mark the conflict for a person. Nothing is guessed.
//   - Nothing human-written disappears: a retired rule moves to an archive with its reason, every fingerprint
//     survives, a run that shrinks the rules by more than 30% is rejected whole, and every write keeps a backup.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type DreamCfg struct {
	Enabled bool   `json:"enabled"`
	Hour    int    `json:"hour"`             // 0-23: tonight's run starts after this time (the "dream" job, scheduler.go)
	Minute  int    `json:"minute,omitempty"` // 0-59
	TZ      string `json:"tz,omitempty"`     // an IANA zone; "" is the server's
	// The switches (dream_passes.go), by pass key; a pass not here has its defaults. 0 below: the default.
	Passes         map[string]DreamSwitch `json:"passes,omitempty"`
	RepoBudgetUSD  float64                `json:"repo_budget_usd,omitempty"`  // per repository per run; default $1.5
	NightBudgetUSD float64                `json:"night_budget_usd,omitempty"` // all of dreaming in one night; default $10
	RetireNights   int                    `json:"retire_nights,omitempty"`    // before prism retires its own learning; default 2
}

// ---- the learnings file as items ----

type Item struct {
	ID      string   `json:"id"`   // L1, L2… within one run
	Text    string   `json:"text"` // the rule, without its provenance comment
	Sources []string `json:"sources,omitempty"`
	FPs     []string `json:"fps,omitempty"`
	Cats    []string `json:"cats,omitempty"`
	At      string   `json:"at,omitempty"`     // when it was written (the oldest source)
	Origin  string   `json:"origin,omitempty"` // human | merged | dream
	Helpful int      `json:"helpful"`
	Harmful int      `json:"harmful"`
	Note    string   `json:"note,omitempty"` // conflict note
	Edited  string   `json:"-"`              // when a person last reworded it (edited=): kept as written
	line    int      // position in the file
	// the file lines it spans, lines[start:end] (the bullet and its indented continuation lines): a change to the
	// rule replaces or removes them whole (ruleSpan)
	start, end int
}

// doc is the file: items in place, and every other line (headings, prose) kept verbatim where it was.
type doc struct {
	lines []string // non-item lines; items are placeholders "\x00<index>"
	items []*Item
}

var (
	provRe = regexp.MustCompile(`\s*<!--(.*?)-->\s*$`)
	kvRe   = regexp.MustCompile(`\b(fp|cat|at|origin|h|x|conflict|edited)=("[^"]*"|\S+)`)
	// a source runs to the next "; from", key= or the end: "from dreaming over PRs 11,12" is one source, not "dreaming"
	fromRe = regexp.MustCompile(`from (.+?)\s*(?:;|\s\w+=|$)`)
	tickRe = regexp.MustCompile("`([^`]+)`")
)

func parseLearnings(text string) doc {
	var d doc
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if !strings.HasPrefix(l, "- ") && !strings.HasPrefix(l, "* ") {
			if l != "" || len(lines) > 1 {
				d.lines = append(d.lines, l)
			}
			continue
		}
		body, first := strings.TrimSpace(l[2:]), i
		for i+1 < len(lines) && strings.HasPrefix(lines[i+1], "  ") && !strings.HasPrefix(strings.TrimSpace(lines[i+1]), "- ") {
			i++
			body += " " + strings.TrimSpace(lines[i])
		}
		it := &Item{Origin: "human"}
		if m := provRe.FindStringSubmatch(body); m != nil {
			body = strings.TrimSpace(body[:len(body)-len(m[0])])
			prov := m[1]
			for _, f := range fromRe.FindAllStringSubmatch(prov, -1) {
				it.Sources = appendUniq(it.Sources, strings.TrimRight(f[1], ";"))
			}
			for _, kv := range kvRe.FindAllStringSubmatch(prov, -1) {
				v := strings.Trim(kv[2], `"`)
				switch kv[1] {
				case "fp":
					for _, x := range strings.Split(v, ",") {
						it.FPs = appendUniq(it.FPs, x)
					}
				case "cat":
					for _, x := range strings.Split(v, ",") {
						it.Cats = appendUniq(it.Cats, x)
					}
				case "at":
					if it.At == "" || v < it.At {
						it.At = v
					}
				case "origin":
					it.Origin = v
				case "h":
					it.Helpful, _ = strconv.Atoi(v)
				case "x":
					it.Harmful, _ = strconv.Atoi(v)
				case "conflict":
					it.Note = v
				case "edited":
					it.Edited = v
				}
			}
		}
		it.Text = body
		it.line = len(d.lines)
		it.start, it.end = first, i+1
		d.items = append(d.items, it)
		d.lines = append(d.lines, fmt.Sprintf("\x00%d", len(d.items)-1))
	}
	for i, it := range d.items {
		it.ID = fmt.Sprintf("L%d", i+1)
	}
	return d
}

func appendUniq(xs []string, x string) []string {
	if x = strings.TrimSpace(x); x == "" || slices.Contains(xs, x) {
		return xs
	}
	return append(xs, x)
}

func (it *Item) render() string {
	var p []string
	for _, s := range it.Sources {
		p = append(p, "from "+s)
	}
	prov := strings.Join(p, "; ")
	if len(it.FPs) > 0 {
		prov += " fp=" + strings.Join(it.FPs, ",")
	}
	if len(it.Cats) > 0 {
		prov += " cat=" + strings.Join(it.Cats, ",")
	}
	if it.At != "" {
		prov += " at=" + it.At
	}
	if it.Origin != "" && it.Origin != "human" {
		prov += " origin=" + it.Origin
	}
	if it.Helpful > 0 || it.Harmful > 0 {
		prov += fmt.Sprintf(" h=%d x=%d", it.Helpful, it.Harmful)
	}
	if it.Note != "" {
		prov += fmt.Sprintf(" conflict=%q", strings.ReplaceAll(it.Note, `"`, "'"))
	}
	if it.Edited != "" {
		prov += " edited=" + it.Edited
	}
	// the text as safeRule stores it: a model's ADD/EDIT/MERGE (tidy, retire) can't hide words from the page or pose
	// as provenance (h=, origin=) with an HTML comment of its own
	if prov = strings.TrimSpace(prov); prov == "" {
		return "- " + safeRule(it.Text)
	}
	return fmt.Sprintf("- %s <!-- %s -->", safeRule(it.Text), prov)
}

// render writes the file: kept lines in place, surviving items where they were, new items at the end.
func (d doc) render(items []*Item) string {
	byOld := map[int]*Item{}
	var added []*Item
	for _, it := range items {
		if it.line >= 0 {
			byOld[it.line] = it
		} else {
			added = append(added, it)
		}
	}
	var out []string
	for i, l := range d.lines {
		if strings.HasPrefix(l, "\x00") {
			if it := byOld[i]; it != nil {
				out = append(out, it.render())
			}
			continue
		}
		out = append(out, l)
	}
	for _, it := range added {
		out = append(out, it.render())
	}
	return strings.TrimSpace(strings.Join(out, "\n")) + "\n"
}

// ---- evidence from the decision log ----

type DreamEvidence struct {
	ID       string   `json:"id"` // E1…
	Outcome  string   `json:"outcome"`
	Category string   `json:"category"`
	Severity string   `json:"severity,omitempty"`
	Title    string   `json:"title"`
	Reason   string   `json:"reason,omitempty"` // the human's words (dismiss-and-teach, or a reply)
	PR       int      `json:"pr"`
	FP       string   `json:"fp"`
	At       string   `json:"at"`
	Items    []string `json:"items,omitempty"`  // rules it bears on
	Effect   string   `json:"effect,omitempty"` // supports | contradicts | unmatched
}

// gatherEvidence counts, for each rule, decisions after it was written that agree with it (the same kind of
// finding dismissed or disputed again) or contradict it (posted and kept, or fixed). Unmatched dismissals with a
// reason are candidates for new rules.
func gatherEvidence(items []*Item, ds []Decision) []DreamEvidence {
	for _, it := range items { // recomputed from the log each night, never accumulated
		it.Helpful, it.Harmful = 0, 0
	}
	var ev []DreamEvidence
	for _, d := range ds {
		e := DreamEvidence{Outcome: d.Outcome, Category: d.Category, Severity: d.Severity, Title: clipRunes(d.Title, 160), Reason: clipRunes(d.Reason, 300), PR: d.PR, FP: d.Fingerprint, At: d.At}
		if protectedNote(d.Reason) {
			e.Reason = "" // a protected note goes to an admin (a member's Bypass note was proposed): never a rule by night
		}
		agree := personSetAside(d) || d.Outcome == "disputed" // set aside by a person: dismissed, accepted as is, or bypassed after posting
		against := d.Outcome == "addressed" || d.Outcome == "posted" || d.Outcome == "posted_edited"
		if !agree && !against {
			continue
		}
		for _, it := range items {
			if it.At != "" && d.At <= it.At {
				continue // evidence must come after the rule
			}
			same := slices.Contains(it.FPs, d.Fingerprint)
			similar := (len(it.Cats) == 0 || slices.Contains(it.Cats, d.Category)) && jaccard(it.Text, d.Title+" "+d.Reason+" "+d.Text) >= 0.2
			if !same && !similar {
				continue
			}
			e.Items = append(e.Items, it.ID)
			if agree {
				it.Helpful++
			} else {
				it.Harmful++
			}
		}
		switch {
		case len(e.Items) == 0 && agree && e.Reason != "":
			e.Effect = "unmatched"
		case len(e.Items) == 0:
			continue
		case agree:
			e.Effect = "supports"
		default:
			e.Effect = "contradicts"
		}
		ev = append(ev, e)
	}
	for i := range ev { // every row: dreamRepo puts the newest in the prompt and the rest in a file the model reads

		ev[i].ID = fmt.Sprintf("E%d", i+1)
	}
	return ev
}

// ---- operations and their validation ----

type DreamOp struct {
	Op       string   `json:"op"` // KEEP | EDIT | MERGE | RETIRE | CONFLICT | ADD
	IDs      []string `json:"ids"`
	Text     string   `json:"text"`
	Evidence []string `json:"evidence"`
	Reason   string   `json:"reason"`
	Applied  bool     `json:"applied"`
	Rejected string   `json:"rejected,omitempty"` // why Go refused it
	// Ask: the op passed Go's checks but changes a rule a person wrote, or one about security, data or high severity:
	// these changes go to an admin in the learnings chat (dreamRepo), never in by model output alone
	Ask []RuleChange `json:"ask,omitempty"`
}

type DreamReport struct {
	Repo        string    `json:"repo"`
	At          string    `json:"at"`
	Summary     string    `json:"summary"`
	Ops         []DreamOp `json:"ops"`
	Rejected    string    `json:"rejected,omitempty"` // the whole run was refused (collapse guard, lost fingerprint)
	Before      string    `json:"before"`
	After       string    `json:"after"`
	Archived    []string  `json:"archived,omitempty"`
	CharsBefore int       `json:"chars_before"`
	CharsAfter  int       `json:"chars_after"`
	Evidence    int       `json:"evidence"`
	Applied     bool      `json:"applied"` // written to the learnings file
	Stats       *RunStats `json:"run,omitempty"`
	BaseHash    string    `json:"base_hash"` // the file this was computed from; apply refuses if it changed since

	evidence []DreamEvidence // this run's evidence, for the report's proof (not stored)
	run      *DreamSection   // the pass's own section when a run computed it (its trigger, who, cost); nil from the page
	by       string          // the admin applying it from the page (its version's who); never stored
}

const maxRuleRunes = 400

func ticks(s string) []string {
	var out []string
	for _, m := range tickRe.FindAllStringSubmatch(s, -1) {
		out = appendUniq(out, m[1])
	}
	return out
}

// keepsSpecifics: rewritten text must keep every `identifier` its sources named. Brevity bias drops exactly these.
func keepsSpecifics(text string, srcs ...*Item) bool {
	for _, it := range srcs {
		for _, t := range ticks(it.Text) {
			if !strings.Contains(text, t) {
				return false
			}
		}
	}
	return true
}

func runes(s string) int { return len([]rune(s)) }

// applyDream validates the model's operations and applies the ones that pass. It is pure: the caller writes files.
func applyDream(d doc, ev []DreamEvidence, ops []DreamOp) (kept []*Item, archived []*Item, outOps []DreamOp, whole string) {
	items := make([]*Item, len(d.items)) // work on copies: a refused run returns the originals untouched
	byID := map[string]*Item{}
	for i, it := range d.items {
		c := *it
		c.Sources, c.FPs, c.Cats = slices.Clone(it.Sources), slices.Clone(it.FPs), slices.Clone(it.Cats)
		items[i] = &c
		byID[c.ID] = &c
	}
	evByID := map[string]DreamEvidence{}
	for _, e := range ev {
		evByID[e.ID] = e
	}
	used := map[string]bool{}
	gone := map[string]bool{} // merged away or retired
	var replaced []*Item      // merge results, placed at the first source's position
	var added []*Item
	now := time.Now().Format(time.RFC3339)
	reject := func(o *DreamOp, why string) { o.Rejected = why }
	changes := 0
	for i := range ops {
		o := &ops[i]
		o.Op = strings.ToUpper(strings.TrimSpace(o.Op))
		o.Text = strings.Join(strings.Fields(o.Text), " ")
		var srcs []*Item
		ok := true
		for _, id := range o.IDs {
			it := byID[id]
			if it == nil || used[id] {
				ok = false
				break
			}
			srcs = append(srcs, it)
		}
		if o.Op != "ADD" && (!ok || len(srcs) == 0) {
			reject(o, "unknown or already used rule id")
			continue
		}
		// a person's rule, or a protected one: an edit, merge or retirement Go would allow is asked of an admin instead
		// and so is an edit or merge whose text is on a protected topic: the model doesn't write security rules alone
		ask := (o.Op == "EDIT" || o.Op == "MERGE" || o.Op == "RETIRE") && slices.ContainsFunc(srcs, func(it *Item) bool { return !retireAuto(it) }) ||
			(o.Op == "EDIT" || o.Op == "MERGE") && protectedNote(o.Text)
		prev := len(archived)
		switch o.Op {
		case "KEEP":
		case "EDIT":
			switch {
			case len(srcs) != 1 || o.Text == "":
				reject(o, "EDIT takes one rule and new text")
			case runes(o.Text) > maxRuleRunes:
				reject(o, "longer than a rule may be")
			case !keepsSpecifics(o.Text, srcs...):
				reject(o, "drops an identifier the rule named")
			case runes(o.Text) < runes(srcs[0].Text)/2:
				reject(o, "cuts the rule by more than half")
			default:
				srcs[0].Text = o.Text
				changes++
			}
		case "MERGE":
			longest := 0
			for _, s := range srcs {
				longest = max(longest, runes(s.Text))
			}
			switch {
			case len(srcs) < 2 || o.Text == "":
				reject(o, "MERGE takes two or more rules and the merged text")
			case runes(o.Text) > maxRuleRunes+100:
				reject(o, "longer than a rule may be")
			case !keepsSpecifics(o.Text, srcs...):
				reject(o, "drops an identifier one of the rules named")
			case float64(runes(o.Text)) < 0.6*float64(longest):
				reject(o, "shorter than the longest rule it replaces")
			default:
				m := &Item{Text: o.Text, Origin: "merged", line: srcs[0].line}
				for _, s := range srcs {
					for _, x := range s.Sources {
						m.Sources = appendUniq(m.Sources, x)
					}
					for _, x := range s.FPs {
						m.FPs = appendUniq(m.FPs, x)
					}
					for _, x := range s.Cats {
						m.Cats = appendUniq(m.Cats, x)
					}
					if m.At == "" || (s.At != "" && s.At < m.At) {
						m.At = s.At
					}
					m.Helpful += s.Helpful
					m.Harmful += s.Harmful
					gone[s.ID] = true
				}
				replaced = append(replaced, m)
				changes++
			}
		case "RETIRE":
			switch {
			case len(srcs) != 1:
				reject(o, "RETIRE takes one rule")
			case srcs[0].Harmful <= srcs[0].Helpful:
				reject(o, fmt.Sprintf("the evidence doesn't go against it (helpful %d, harmful %d)", srcs[0].Helpful, srcs[0].Harmful))
			default:
				srcs[0].Note = clipRunes(o.Reason, 200)
				gone[srcs[0].ID] = true
				archived = append(archived, srcs[0])
				changes++
			}
		case "CONFLICT":
			switch {
			case len(srcs) < 2:
				reject(o, "CONFLICT takes two or more rules")
			// the note would be model text (from evidence people's dismissal notes shape) written into a person's
			// rule, which every review reads beside it: never without an admin. The report shows it instead.
			case slices.ContainsFunc(srcs, func(it *Item) bool { return !retireAuto(it) }):
				reject(o, "names a rule a person wrote: the conflict is in this report for an admin, not written into the rules")
			}
			if o.Rejected != "" {
				break
			}
			for _, s := range srcs {
				s.Note = clipRunes(o.Reason, 200)
			}
		case "ADD":
			n, protected := 0, false
			var fps, prs []string
			for _, id := range o.Evidence {
				if e, ok := evByID[id]; ok && e.Effect == "unmatched" {
					n++
					fps = appendUniq(fps, e.FP)
					prs = appendUniq(prs, fmt.Sprintf("#%d", e.PR))
					protected = protected || protectedKind(e.Category, e.Severity) || protectedNote(e.Reason)
				}
			}
			protected = protected || protectedNote(o.Text)
			switch {
			case o.Text == "" || runes(o.Text) > maxRuleRunes:
				reject(o, "ADD needs a rule of reasonable length")
			case protected: // as learnFromThread and a Bypass note: these lessons go to an admin, never in by themselves
				reject(o, "security, data, high-severity and protected-topic lessons need an admin: teach them from the review page")
			case n < 2 || len(prs) < 2:
				reject(o, "a new rule needs two dismissals from different pull requests")
			default:
				added = append(added, &Item{Text: o.Text, Origin: "dream", FPs: fps, Sources: []string{"dreaming over PRs " + strings.Join(prs, ",")}, At: now, Helpful: n, line: -1})
				changes++
			}
		default:
			reject(o, "unknown operation")
		}
		if o.Rejected == "" && ask { // undo what the op did to the copies, and ask instead
			for _, it := range srcs {
				orig := d.items[slices.IndexFunc(d.items, func(x *Item) bool { return x.ID == it.ID })]
				it.Text, it.Note = orig.Text, orig.Note
				delete(gone, it.ID)
			}
			archived = archived[:prev]
			if o.Op == "MERGE" {
				replaced = replaced[:len(replaced)-1]
			}
			changes--
			o.Ask = dreamAsk(o, srcs)
		}
		if o.Rejected == "" {
			o.Applied = o.Ask == nil
			for _, id := range o.IDs {
				used[id] = true
			}
		}
	}
	for _, it := range items {
		if !gone[it.ID] {
			kept = append(kept, it)
		}
	}
	kept = append(kept, replaced...)
	kept = append(kept, added...)

	// whole-run guards
	if limit := max(3, len(d.items)*2/5); changes > limit {
		return d.items, nil, ops, fmt.Sprintf("too many changes in one night (%d, limit %d)", changes, limit)
	}
	before, after := 0, 0
	for _, it := range d.items {
		if !slices.ContainsFunc(archived, func(a *Item) bool { return a.ID == it.ID }) { // retiring is not collapse
			before += runes(it.Text)
		}
	}
	for _, it := range kept {
		if it.Origin != "dream" || it.line >= 0 {
			after += runes(it.Text)
		}
	}
	if before > 0 && float64(after) < 0.7*float64(before) {
		return d.items, nil, ops, fmt.Sprintf("the rules would shrink to %d%% of their length (context collapse guard)", after*100/before)
	}
	survive := map[string]bool{}
	for _, it := range append(slices.Clone(kept), archived...) {
		for _, fp := range it.FPs {
			survive[fp] = true
		}
	}
	for _, it := range d.items {
		for _, fp := range it.FPs {
			if !survive[fp] {
				return d.items, nil, ops, "a rule's provenance (fp=" + fp + ") would be lost"
			}
		}
	}
	return kept, archived, ops, ""
}

// dreamAsk is what an admin is asked for an op that changes a rule a person wrote (or a protected one): an edit, a
// removal, or for a merge the first rule edited into the merged text and the others removed, each kept or discarded
// on its own in the learnings chat.
func dreamAsk(o *DreamOp, srcs []*Item) []RuleChange {
	cat := ""
	for _, it := range srcs {
		if len(it.Cats) > 0 {
			cat = it.Cats[0]
			break
		}
	}
	why := cmp.Or(strings.TrimSpace(o.Reason), "Clean up learnings")
	switch o.Op {
	case "EDIT":
		return []RuleChange{{Op: "edit", Old: srcs[0].Text, Text: o.Text, Why: why, Category: cat}}
	case "RETIRE":
		return []RuleChange{{Op: "remove", Old: srcs[0].Text, Why: why, Category: cat}}
	}
	out := []RuleChange{{Op: "edit", Old: srcs[0].Text, Text: o.Text, Why: "Merge: " + why, Category: cat}}
	for _, it := range srcs[1:] {
		out = append(out, RuleChange{Op: "remove", Old: it.Text, Why: "Merged into: " + o.Text, Category: cat})
	}
	return out
}

// ---- running it ----

var dreamSchema = object(obj{
	"summary": str,
	"operations": array(object(obj{
		"op": enum("KEEP", "EDIT", "MERGE", "RETIRE", "CONFLICT", "ADD"), "ids": array(str), "text": str,
		"evidence": array(str), "reason": str,
	}, "op", "ids", "reason")),
}, "summary", "operations")

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:8]) }

// teamDecisions drops the disputes the watcher recorded from people who can't push to the repository: anyone can
// reply on a public pull request, and only the team teaches prism (rows from before the watcher checked included).
func teamDecisions(owner, name string, ds []Decision) []Decision {
	writers := map[string]bool{}
	return slices.DeleteFunc(ds, func(d Decision) bool {
		return d.Source == "watch" && d.Outcome == "disputed" && !teamWriter(owner, name, d.By, writers)
	})
}

// ---- the "tidy" switch: today's consolidation ----

func init() {
	registerDreamPass(&dreamPass{Key: "tidy", Name: "Clean up learnings",
		Desc:  "Merge duplicates, reword unclear ones, and drop rules your team keeps rejecting.",
		Model: true, PerRepo: true, DefaultOn: true, Run: tidyPass, Digest: tidyDigest})
}

// tidyDigest: the rules and how many decisions of merged pull requests there are. A night with neither changed
// leaves tidy asleep.
func tidyDigest(dc *dreamCtx) string {
	return sha(rulesOf(dc.Owner, dc.Name) + fmt.Sprint(countLearnableDecisions(dc.Repo)))
}

// tidyDecisions is what tidy learns from: one row per finding (its latest: a finding posted, then fixed, counts once),
// from the team, of pull requests merged into the main branch (mainbranch.go).
func tidyDecisions(owner, name string) []Decision {
	return latestDecisions(teamDecisions(owner, name, loadLearnableDecisions(owner+"/"+name, decisionsSince())))
}

// tidyPass runs the consolidation and puts its report in the section: what changed, with the pull requests behind
// each change, and what Go refused.
func tidyPass(ctx context.Context, dc *dreamCtx) error {
	rep, err := dreamRepo(ctx, dc)
	if rep == nil {
		return err
	}
	dc.Section.Tidy = rep
	dc.Say(rep.Summary)
	if rep.Rejected != "" {
		dc.Refuse("the whole night", rep.Rejected)
	}
	prs := map[string]string{}
	for _, e := range rep.evidence {
		prs[e.ID] = fmt.Sprintf("#%d", e.PR)
	}
	dc.Count("rules", len(parseLearnings(rep.Before).items))
	dc.Count("decisions", rep.Evidence)
	for _, o := range rep.Ops {
		if o.Op == "KEEP" {
			continue
		}
		var proof []string
		for _, id := range o.Evidence {
			if p := prs[id]; p != "" {
				proof = appendUniq(proof, p)
			}
		}
		what := strings.TrimSpace(strings.Join(o.IDs, ", ") + " " + o.Text)
		switch {
		case o.Rejected != "":
			dc.Refuse(o.Op+" "+what, o.Rejected)
		case o.Applied && rep.Rejected == "":
			dc.Count(strings.ToLower(o.Op), 1)
			dc.Note(strings.ToLower(o.Op), cmp.Or(o.Text, what+": "+o.Reason), proof...)
		}
	}
	return err
}

// dreamRepo consolidates one repository's local learnings. In a dry run it only proposes (dream_pending, applied or
// discarded on the Learnings page); otherwise it writes the result, a backup and the archive. The model reads the
// main branch, checked out read-only, so it can check what a rule names before changing it.
func dreamRepo(ctx context.Context, dc *dreamCtx) (*DreamReport, error) {
	owner, name := dc.Owner, dc.Name
	text := rulesOf(owner, name)
	d := parseLearnings(text)
	ev := gatherEvidence(d.items, tidyDecisions(owner, name))
	rep := &DreamReport{Repo: owner + "/" + name, At: time.Now().Format(time.RFC3339), Before: text, BaseHash: sha(text), Evidence: len(ev), evidence: ev, run: dc.Section}
	unmatched := 0
	for _, e := range ev {
		if e.Effect == "unmatched" {
			unmatched++
		}
	}
	if len(d.items) == 0 && unmatched < 2 {
		rep.Summary, rep.After = "Nothing to consolidate yet.", text
		return rep, nil
	}
	ib, _ := json.MarshalIndent(d.items, "", " ")
	where := "There is no checkout of the code tonight: judge from the rules and evidence alone."
	run := ModelRun{Schema: dreamSchema, MaxTurns: 16, Timeout: 12 * time.Minute, Effort: "high", Stats: &RunStats{Pass: "dream"}}
	if dir, head, err := dc.Tree(); err == nil {
		run.Dir = dir
		where = fmt.Sprintf("The repository's main branch is checked out read-only in your working directory (commit %s). Read the code a rule names before you change it, and cite path:line in the reason.", shortSHA(head))
	}
	// Every evidence row counts (the rules' helpful/harmful come from all of them). The newest that fit go in the
	// prompt; when there are more, all of them go in evidence.json, which the model reads: no row is left out.
	shown := ev
	if all, _ := json.MarshalIndent(ev, "", " "); len(all) > tidyEvidenceInline {
		size, n := 0, 0
		for i := len(ev) - 1; i >= 0; i-- {
			b, _ := json.MarshalIndent(ev[i], " ", " ")
			if size += len(b); size > tidyEvidenceInline {
				break
			}
			n++
		}
		shown = ev[len(ev)-n:]
		if dir, cleanup, err := writeTemp("prism-tidy-", map[string]string{"evidence.json": string(all)}); err == nil {
			defer cleanup()
			run.AddDirs = []string{dir}
			where += fmt.Sprintf("\n\nOnly the newest %d evidence rows are below. All %d (E1 to E%d) are in %s: read it for the older ones before you judge a rule.", n, len(ev), len(ev), filepath.Join(dir, "evidence.json"))
		} else {
			log.Printf("dreaming %s/%s: writing the evidence file: %v", owner, name, err)
		}
	}
	eb, _ := json.MarshalIndent(shown, "", " ")
	run.Prompt = fill(prompt("dream.md"), map[string]string{"repo": owner + "/" + name, "items": string(ib), "evidence": string(eb), "dir": where})
	var out struct {
		Summary    string    `json:"summary"`
		Operations []DreamOp `json:"operations"`
	}
	err := dc.Model(ctx, run, &out)
	rep.Stats = run.Stats
	if err != nil {
		return rep, err
	}
	kept, archived, ops, whole := applyDream(d, ev, out.Operations)
	rep.Summary, rep.Ops, rep.Rejected = out.Summary, ops, whole
	if whole == "" {
		prs := map[string]string{}
		for _, e := range ev {
			prs[e.ID] = fmt.Sprintf("#%d", e.PR)
		}
		for _, o := range ops {
			for _, c := range o.Ask { // a person's rule, or a protected one: an admin decides (learnchat.go)
				for _, id := range o.Evidence {
					if p := prs[id]; p != "" {
						c.Proof = appendUniq(c.Proof, p)
					}
				}
				dc.ProposeFor(repoKey(owner, name), c)
			}
		}
	}
	rep.After = d.render(kept)
	if whole != "" {
		rep.After = text
	}
	for _, a := range archived {
		rep.Archived = append(rep.Archived, a.render())
	}
	rep.CharsBefore, rep.CharsAfter = runes(text), runes(rep.After)
	if dc.Dry || whole != "" {
		if dc.Dry && whole == "" {
			if err := putRepoJSON(repoKey(owner, name), "dream_pending", rep); err != nil {
				return rep, err
			}
		}
		return rep, saveTidyLast(owner, name, rep)
	}
	return rep, commitDream(owner, name, rep)
}

// saveTidyLast puts a tidy report in the repository's dreaming report.
// A merge's run is not the switch's last run: it is listed under since the night (runDreamPasses), so it leaves the
// section alone. A run's section says who ran it and what it cost; one the page applies is an admin's.
func saveTidyLast(owner, name string, rep *DreamReport) error {
	if rep.run != nil && rep.run.Trigger == "merge" {
		return nil
	}
	return updateDreamLast(repoKey(owner, name), func(d *DreamLast) {
		s := d.Sections["tidy"]
		if rep.run != nil {
			s = rep.run
			d.Sections["tidy"] = s
		} else if s == nil {
			s = &DreamSection{Pass: "tidy", Name: "Clean up learnings", At: rep.At, Trigger: "admin"}
			d.Sections["tidy"] = s
		}
		s.Tidy = rep
		if rep.Applied {
			s.Undone = ""
		}
	})
}

// tidyEvidenceInline is how much evidence JSON tidy's prompt holds; the rest is in a file the model reads.
const tidyEvidenceInline = 60000

// tidyNote is the version note a tidy run leaves: Undo names what it restores.
const tidyNote = "Dreaming"

// commitDream writes a report's result: a backup of the rules, the archive, the new rules, the report. It refuses
// when the rules changed since the report was computed, so a proposal never overwrites newer edits.
func commitDream(owner, name string, rep *DreamReport) error {
	learningsMu.Lock()
	defer learningsMu.Unlock()
	repo := repoKey(owner, name)
	if sha(rulesOf(owner, name)) != rep.BaseHash {
		return codeErr{409, "the learnings changed since this dream was computed: run it again"}
	}
	if rep.After == rep.Before && len(rep.Archived) == 0 { // every rule kept: no backup, so Undo stays on the last real change
		rep.Applied = false
		deleteRepoDoc(repo, "dream_pending")
		return saveTidyLast(owner, name, rep)
	}
	if len(rep.Archived) > 0 {
		if err := appendRepoDoc(repo, "archive", fmt.Sprintf("\n## Retired by dreaming, %s\n\n%s\n", rep.At, strings.Join(rep.Archived, "\n"))); err != nil {
			return err
		}
	}
	by := cmp.Or(rep.by, "prism")
	if rep.run != nil && rep.run.Trigger == "admin" {
		by = cmp.Or(rep.run.By, by)
	}
	if _, err := changeRules(repo, ruleMeta{By: by, Source: srcDream + ":tidy", Note: tidyNote}, func(string) (string, error) { return rep.After, nil }); err != nil {
		return err
	}
	rep.Applied = true
	deleteRepoDoc(repo, "dream_pending")
	return saveTidyLast(owner, name, rep)
}

// restoreDream undoes the newest change not undone yet (learnversions.go: a new version, history kept), says so in
// the archive ("Undone <at>"), and marks what it undid: an import's proposal in the learnings chat, a kept dreaming
// item, or the dreaming report's section (no longer applied).
func restoreDream(owner, name, by string) (string, error) { return restoreDreamAt(owner, name, by, 0) }

// restoreDreamAt is restoreDream of the version the page showed as the newest (want; 0: whatever is newest): a
// change saved since (a keep in the chat, another admin's Undo) is a 409, not undone in its place.
func restoreDreamAt(owner, name, by string, want int64) (string, error) {
	note, err := undoNewest(repoKey(owner, name), by, "no earlier version to restore", want)
	if err != nil {
		return note, err
	}
	at := time.Now().Format(time.RFC3339)
	if err := appendRepoDoc(repoKey(owner, name), "archive", fmt.Sprintf("\n## Undone %s: %s\n\nThe rules went back to how they were before it.\n", at, note)); err != nil {
		log.Printf("learnings archive %s/%s: %v", owner, name, err)
	}
	switch {
	case strings.HasPrefix(note, "Imported from "):
		markImportUndone(owner, name, note) // outside learningsMu: the chat's apply takes learnChatMu, then learningsMu
	case strings.HasPrefix(note, keptNote):
		markDreamKeepUndone(owner, name, strings.TrimPrefix(note, keptNote))
	case strings.HasPrefix(note, tidyNote):
		pass := strings.TrimPrefix(strings.TrimPrefix(note, tidyNote), ": ") // "Dreaming: Retire outdated learnings", or tidy's "Dreaming"
		updateDreamLast(repoKey(owner, name), func(d *DreamLast) {
			for _, s := range d.Sections {
				if s.Name == pass || (pass == "" && s.Pass == "tidy") {
					s.Undone = at
					if s.Tidy != nil {
						s.Tidy.Applied = false
					}
				}
			}
		})
	}
	return note, nil
}

// keptNote heads the version note of an item an admin kept in the chat ("Dreaming: kept by <who>").
const keptNote = "Dreaming: kept by "

// markDreamKeepUndone: Undo restored the rules from before an admin kept a dreaming item; the newest item that admin
// kept says it was undone, and its key is freed so a later night may ask about it again.
func markDreamKeepUndone(o, n, by string) {
	learnChatMu.Lock()
	defer learnChatMu.Unlock()
	ms := loadLearnChat(o, n)
	mi, ci, at := -1, -1, ""
	for i := range ms {
		if p := ms[i].Proposal; p != nil && p.PerItem {
			for j, c := range p.Changes {
				if c.Status == "kept" && c.By == by && c.At >= at {
					mi, ci, at = i, j, c.At
				}
			}
		}
	}
	if mi < 0 {
		return
	}
	now := time.Now().Format(time.RFC3339)
	c := &ms[mi].Proposal.Changes[ci]
	c.Status, c.Key = "undone", c.Key+":undone:"+now
	id, _ := strconv.ParseInt(ms[mi].ID, 10, 64)
	if err := updateMessage(learnThread(o, n), id, &ms[mi]); err != nil {
		log.Printf("learnings %s/%s: marking a kept dreaming item undone: %v", o, n, err)
	}
}

// ---- API ----

// dreamIntegrationView is the dreaming part of the integrations page.
func dreamIntegrationView() any {
	c := getSettings().Dream
	return map[string]any{"enabled": c.Enabled, "hour": c.Hour, "minute": c.Minute, "zone": zoneName(c.TZ), "last_night": loadDreamState().LastNight}
}

// readReport is the repository's last tidy report (kind dream_last) or pending one (dream_pending), or nil.
func readReport(owner, name, kind string) *DreamReport {
	if kind == "dream_last" {
		if s := loadDreamLast(repoKey(owner, name)).Sections["tidy"]; s != nil {
			return s.Tidy
		}
		return nil
	}
	var r DreamReport
	if !getRepoJSON(repoKey(owner, name), kind, &r) {
		return nil
	}
	return &r
}

func dreamRoutes(api registrar) {
	dreamSettingsRoutes(api)
	dreamSecurityRoutes(api)
	api("PUT /api/integrations/dream", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Enabled bool `json:"enabled"`
			Hour    int  `json:"hour"`
			Minute  *int `json:"minute"` // absent: unchanged, as the time zone (the Schedules page sets both)
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Hour < 0 || in.Hour > 23 {
			return nil, codeErr{400, "hour must be 0-23"}
		}
		if in.Minute != nil && (*in.Minute < 0 || *in.Minute > 59) {
			return nil, codeErr{400, "minute must be 0-59"}
		}
		if err := updateSettings(func(s *Settings) {
			s.Dream.Enabled, s.Dream.Hour = in.Enabled, in.Hour
			if in.Minute != nil {
				s.Dream.Minute = *in.Minute
			}
		}); err != nil {
			return nil, err
		}
		sched.changed("dream")
		return integrationsView(), nil
	}))
	api("GET /api/dream/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		return dreamView(o, n), nil
	})
	// Run now for one repository: the switches named (every one that is on, when none is), in order. It spends model
	// usage, so it is an admin action. dry=true reports what would change and changes nothing (tidy keeps its
	// proposal for apply).
	api("POST /api/dream/{owner}/{repo}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Dry    bool     `json:"dry"`
			Passes []string `json:"passes"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		keys := in.Passes
		if len(keys) == 0 {
			cfg := getSettings().Dream
			for _, p := range dreamPassList() {
				if p.PerRepo && cfg.Switch(p.Key).On {
					keys = append(keys, p.Key)
				}
			}
		}
		steps, err := dreamStepsFor(keys, true)
		if err != nil {
			return nil, err
		}
		noteAudit(r, "", "passes", keys, "dry", in.Dry)
		runDreamPasses(o, n, steps, dreamRun{Trigger: "admin", Dry: in.Dry, By: requester(r)})
		return dreamView(o, n), nil
	}))
	api("POST /api/dream/{owner}/{repo}/apply", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		rep := readReport(o, n, "dream_pending")
		if rep == nil {
			return nil, codeErr{404, "no proposal to apply"}
		}
		rep.by = requester(r)
		return rep, commitDream(o, n, rep)
	}))
	api("POST /api/dream/{owner}/{repo}/discard", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, deleteRepoDoc(repoKey(o, n), "dream_pending")
	}))
	api("POST /api/dream/{owner}/{repo}/restore", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Version int64 `json:"version"` // the newest version the page showed (Undo names it); absent: whatever is newest
		}
		if r.ContentLength > 0 {
			if err := decode(r, &in); err != nil {
				return nil, err
			}
		}
		note, err := restoreDreamAt(o, n, requester(r), in.Version)
		return map[string]any{"ok": err == nil, "restored": note}, err
	}))
}
