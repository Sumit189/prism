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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

type DreamCfg struct {
	Enabled bool   `json:"enabled"`
	Hour    int    `json:"hour"`             // 0-23: tonight's run starts after this time (the "dream" job, scheduler.go)
	Minute  int    `json:"minute,omitempty"` // 0-59
	TZ      string `json:"tz,omitempty"`     // an IANA zone; "" is the server's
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
	line    int      // position in the file
}

// doc is the file: items in place, and every other line (headings, prose) kept verbatim where it was.
type doc struct {
	lines []string // non-item lines; items are placeholders "\x00<index>"
	items []*Item
}

var (
	provRe = regexp.MustCompile(`\s*<!--(.*?)-->\s*$`)
	kvRe   = regexp.MustCompile(`\b(fp|cat|at|origin|h|x|conflict)=("[^"]*"|\S+)`)
	fromRe = regexp.MustCompile(`from (\S+)`)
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
		body := strings.TrimSpace(l[2:])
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
				}
			}
		}
		it.Text = body
		it.line = len(d.lines)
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
	if prov = strings.TrimSpace(prov); prov == "" {
		return "- " + it.Text
	}
	return fmt.Sprintf("- %s <!-- %s -->", it.Text, prov)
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
		agree := d.Outcome == "dismissed" || d.Outcome == "disputed"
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
	if len(ev) > 120 { // the newest matter most; the prompt stays small
		ev = ev[len(ev)-120:]
	}
	for i := range ev {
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
			if len(srcs) < 2 {
				reject(o, "CONFLICT takes two or more rules")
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
					protected = protected || protectedKind(e.Category, e.Severity)
				}
			}
			switch {
			case o.Text == "" || runes(o.Text) > maxRuleRunes:
				reject(o, "ADD needs a rule of reasonable length")
			case protected: // as learnFromThread: these lessons go to an admin, never in by themselves
				reject(o, "security, data and high-severity lessons need an admin: teach them from the review page")
			case n < 2 || len(prs) < 2:
				reject(o, "a new rule needs two dismissals from different pull requests")
			default:
				added = append(added, &Item{Text: o.Text, Origin: "dream", FPs: fps, Sources: []string{"dreaming over PRs " + strings.Join(prs, ",")}, At: now, Helpful: n, line: -1})
				changes++
			}
		default:
			reject(o, "unknown operation")
		}
		if o.Rejected == "" {
			o.Applied = true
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

// ---- running it ----

var dreamSchema = object(obj{
	"summary": str,
	"operations": array(object(obj{
		"op": enum("KEEP", "EDIT", "MERGE", "RETIRE", "CONFLICT", "ADD"), "ids": array(str), "text": str,
		"evidence": array(str), "reason": str,
	}, "op", "ids", "reason")),
}, "summary", "operations")

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:8]) }

var dreamMu sync.Mutex // one dream at a time

// teamDecisions drops the disputes the watcher recorded from people who can't push to the repository: anyone can
// reply on a public pull request, and only the team teaches prism (rows from before the watcher checked included).
func teamDecisions(owner, name string, ds []Decision) []Decision {
	writers := map[string]bool{}
	return slices.DeleteFunc(ds, func(d Decision) bool {
		return d.Source == "watch" && d.Outcome == "disputed" && !teamWriter(owner, name, d.By, writers)
	})
}

// dreamRepo consolidates one repository's local learnings. With dry it only proposes (pending.json); otherwise it
// writes the result, a backup and the archive.
func dreamRepo(owner, name string, dry bool) (*DreamReport, error) {
	dreamMu.Lock()
	defer dreamMu.Unlock()
	text := rulesOf(owner, name)
	d := parseLearnings(text)
	// only decisions of pull requests merged into the main branch teach (mainbranch.go); stats still count them all
	ev := gatherEvidence(d.items, teamDecisions(owner, name, loadLearnableDecisions(owner+"/"+name, decisionsSince())))
	rep := &DreamReport{Repo: owner + "/" + name, At: time.Now().Format(time.RFC3339), Before: text, BaseHash: sha(text), Evidence: len(ev)}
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
	eb, _ := json.MarshalIndent(ev, "", " ")
	work, err := os.MkdirTemp("", "prism-dream-") // an empty folder: dreaming reads nothing from disk
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	var out struct {
		Summary    string    `json:"summary"`
		Operations []DreamOp `json:"operations"`
	}
	st := &RunStats{Pass: "dream"}
	err = runModel(context.Background(), ModelRun{Prompt: fill(prompt("dream.md"), map[string]string{"repo": owner + "/" + name, "items": string(ib), "evidence": string(eb)}),
		Schema: dreamSchema, Dir: work, MaxTurns: 4, Timeout: 8 * time.Minute, MaxBudgetUSD: 1, Effort: "high",
		Stats: st}, &out)
	rep.Stats = st
	if err != nil {
		return rep, err
	}
	kept, archived, ops, whole := applyDream(d, ev, out.Operations)
	rep.Summary, rep.Ops, rep.Rejected = out.Summary, ops, whole
	rep.After = d.render(kept)
	if whole != "" {
		rep.After = text
	}
	for _, a := range archived {
		rep.Archived = append(rep.Archived, a.render())
	}
	rep.CharsBefore, rep.CharsAfter = runes(text), runes(rep.After)
	if dry || whole != "" {
		if dry && whole == "" {
			if err := putRepoJSON(repoKey(owner, name), "dream_pending", rep); err != nil {
				return rep, err
			}
		}
		return rep, putRepoJSON(repoKey(owner, name), "dream_last", rep)
	}
	return rep, commitDream(owner, name, rep)
}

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
		return putRepoJSON(repo, "dream_last", rep)
	}
	if err := saveRuleVersion(repo, rep.Before, "Dreaming"); err != nil {
		return err
	}
	if len(rep.Archived) > 0 {
		if err := appendRepoDoc(repo, "archive", fmt.Sprintf("\n## Retired by dreaming, %s\n\n%s\n", rep.At, strings.Join(rep.Archived, "\n"))); err != nil {
			return err
		}
	}
	if err := putRules(owner, name, rep.After); err != nil {
		return err
	}
	rep.Applied = true
	deleteRepoDoc(repo, "dream_pending")
	return putRepoJSON(repo, "dream_last", rep)
}

// restoreDream puts back the newest backup (the rules as they were before the last applied dream, or import).
// Undoing an import also marks its proposal in the learnings chat as undone.
func restoreDream(owner, name string) error {
	note, err := restoreNewest(owner, name)
	if err == nil && strings.HasPrefix(note, "Imported from ") {
		markImportUndone(owner, name, note) // outside learningsMu: the chat's apply takes learnChatMu, then learningsMu
	}
	return err
}

// keptRuleVersions is how many backups of a repository's rules are kept; the oldest go as new ones are saved.
const keptRuleVersions = 50

// saveRuleVersion backs up a repository's rules (for Undo and the version history) and drops all but the newest
// keptRuleVersions. The caller holds learningsMu.
func saveRuleVersion(repo, body, note string) error {
	if err := dbExec(`INSERT INTO rule_versions (repo, body, note) VALUES ($1, $2, $3)`, repo, body, note); err != nil {
		return err
	}
	if err := dbExec(`DELETE FROM rule_versions WHERE repo = $1 AND id < (SELECT min(id) FROM (SELECT id FROM rule_versions WHERE repo = $1 ORDER BY id DESC LIMIT $2) t)`, repo, keptRuleVersions); err != nil {
		log.Printf("pruning rule versions of %s: %v", repo, err) // the backup is saved; pruning is retried on the next one
	}
	return nil
}

func restoreNewest(owner, name string) (string, error) {
	learningsMu.Lock()
	defer learningsMu.Unlock()
	repo := repoKey(owner, name)
	var id int64
	var body, note string
	if err := dbScan(`SELECT id, body, note FROM rule_versions WHERE repo = $1 ORDER BY id DESC LIMIT 1`, []any{repo}, &id, &body, &note); err != nil {
		if noRows(err) {
			return "", codeErr{404, "no earlier version to restore"}
		}
		return "", err
	}
	if err := putRules(owner, name, body); err != nil {
		return "", err
	}
	return note, dbExec(`DELETE FROM rule_versions WHERE id = $1`, id)
}

// ---- tonight's run ----

type dreamState struct {
	LastNight string            `json:"last_night"` // YYYY-MM-DD of the last completed nightly run
	Seen      map[string]string `json:"seen"`       // repo -> hash of (learnings + decision count) at its last dream
}

func loadDreamState() dreamState {
	st := dreamState{Seen: map[string]string{}}
	getConfig("dream_state", &st)
	if st.Seen == nil {
		st.Seen = map[string]string{}
	}
	return st
}

// dreamTargets: listed repositories and any with local learnings.
func dreamTargets() []string {
	set := map[string]bool{}
	for _, r := range getSettings().Repos {
		set[r.Repo] = true
	}
	for _, x := range learningRepos() {
		if x.Count > 0 {
			set[x.Repo] = true
		}
	}
	return sortedKeys(set)
}

// nightly runs every repository whose learnings or decisions changed since its last dream. It waits for the review
// slot (a dream never competes with a review) and pauses when Claude usage runs high. Each repository's mark is saved
// as soon as it is dreamed, so a pause (the "dream" job tries again in 10 minutes: dreamNext) or a restart picks up
// where it stopped instead of dreaming the same repositories again. It says how many it dreamed, and why it paused.
// night is the date of the scheduled time it runs for, recorded as LastNight once it completes; "" for an admin's
// "Run now", which never marks a night done.
func nightly(night string) (int, string) {
	st := loadDreamState()
	dreamed := 0
	for _, repo := range dreamTargets() {
		o, n, _ := strings.Cut(repo, "/")
		mark := sha(rulesOf(o, n) + fmt.Sprint(countLearnableDecisions(repo)))
		if st.Seen[repo] == mark {
			continue
		}
		msg := needsConfirm("", lastRateLimit())
		if msg == "" {
			msg = overBudget()
		}
		if msg != "" {
			log.Printf("dream: pausing until usage drops: %s", msg)
			return dreamed, msg
		}
		h := holder{id: "the nightly dream of " + repo}
		reviewSlot.acquire(context.Background(), h, false, nil) // behind the reviews people started, like automatic ones
		rep, err := dreamRepo(o, n, false)
		reviewSlot.release(h)
		if err != nil {
			log.Printf("dream %s: %v", repo, err)
			continue
		}
		log.Printf("dream %s: %s", repo, orDash(rep.Rejected+rep.Summary))
		dreamed++
		st.Seen[repo] = sha(rulesOf(o, n) + fmt.Sprint(countLearnableDecisions(repo)))
		if err := putConfig("dream_state", st); err != nil {
			log.Printf("dream state: %v", err)
		}
	}
	if night != "" {
		st.LastNight = night
		if err := putConfig("dream_state", st); err != nil {
			log.Printf("dream state: %v", err)
		}
	}
	return dreamed, ""
}

// ---- API ----

// dreamIntegrationView is the dreaming part of the integrations page.
func dreamIntegrationView() any {
	c := getSettings().Dream
	return map[string]any{"enabled": c.Enabled, "hour": c.Hour, "minute": c.Minute, "zone": zoneName(c.TZ), "last_night": loadDreamState().LastNight}
}

// readReport is the repository's last or pending dream report (kind dream_last or dream_pending), or nil.
func readReport(owner, name, kind string) *DreamReport {
	var r DreamReport
	if !getRepoJSON(repoKey(owner, name), kind, &r) {
		return nil
	}
	return &r
}

func dreamRoutes(api registrar) {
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
		return map[string]any{"last": readReport(o, n, "dream_last"), "pending": readReport(o, n, "dream_pending")}, nil
	})
	// Dreaming on demand spends Claude usage, so it is an admin action. dry=true proposes; apply commits a proposal.
	api("POST /api/dream/{owner}/{repo}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Dry bool `json:"dry"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		return dreamRepo(o, n, in.Dry)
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
		return map[string]bool{"ok": true}, restoreDream(o, n)
	}))
}
