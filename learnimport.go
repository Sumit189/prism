package main

// Importing rules from files: an admin uploads the markdown their team already wrote for a repository (review
// guidelines, CLAUDE.md-style notes, a style guide) and prism proposes the rules document with them folded in.
//
// Claude never rewrites the document (see dream.go): it sorts what the files say into add / merge / duplicate /
// conflict / not a rule, naming current rules by number, and Go builds the new document from that. Existing lines
// stay as they are, provenance comments included, and new rules get "from import:<files>". The result is a proposal
// in the repository's learnings chat, applied through the same admin step as the chat's own proposals; applying it
// backs up the current rules in rule_versions (so it can be undone) and refuses if the rules changed since.
//
// Without Claude (the monthly budget is reached, or the run failed) the admin can append the files as they are,
// each under "## Imported from <file>": the same kind of proposal, confirmed the same way.

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// RuleImport is an import proposal: the whole new document, what it was computed from, and what happened to each
// part of the files.
type RuleImport struct {
	Mode        string       `json:"mode"`  // claude | as_is
	Files       []string     `json:"files"` // cleaned file names
	Label       string       `json:"label"` // "Imported from a.md, b.md": the pill and the version history note
	Instruction string       `json:"instruction,omitempty"`
	Before      string       `json:"before"` // the rules it was computed from
	Base        string       `json:"base"`   // sha(Before): apply refuses if the rules changed since
	Doc         string       `json:"doc"`    // the proposed rules document
	Notes       []ImportNote `json:"notes"`
	Clipped     []string     `json:"clipped,omitempty"` // what was cut to fit maxImportText
	Warning     string       `json:"warning,omitempty"` // the result is longer than reviews read
	Edited      bool         `json:"edited,omitempty"`  // the admin changed the document before applying
	Undone      string       `json:"undone,omitempty"`  // when the version history's Undo put the rules back
}

// ImportNote is one line of the change list. Kind: added | merged | duplicate | conflict | not_rule | removed |
// appended | refused (Claude asked for something prism doesn't do without being told, e.g. removing a rule).
type ImportNote struct {
	Kind    string `json:"kind"`
	File    string `json:"file,omitempty"`
	Section string `json:"section,omitempty"`
	Text    string `json:"text,omitempty"` // the rule as written, or the file's words
	Rule    string `json:"rule,omitempty"` // the current rule it is about
	Why     string `json:"why,omitempty"`
}

const (
	maxImportText  = 200 << 10 // bytes of text read from all files together
	maxImportInstr = 500       // characters in the admin's instruction
	reviewRulesCap = 8000      // what learningsFor passes to each review
)

var importExts = []string{".md", ".markdown", ".txt"}

type importFile struct{ Name, Text string }

// cleanImportName makes a file name safe to put in a heading, a provenance comment and a pill: one line, no
// markup that could end or open a comment, at most 100 characters.
func cleanImportName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '<' || r == '>' || r == '"' || r == '`' {
			return ' '
		}
		return r
	}, s)
	if s = clipRunes(strings.Join(strings.Fields(s), " "), 100); s == "" {
		s = "file"
	}
	return s
}

// provToken is the source new rules record ("from import:a.md,b.md"): one word, because dream.go's fromRe reads
// the source up to the first space.
func provToken(names []string) string {
	ns := make([]string, len(names))
	for i, n := range names {
		ns[i] = strings.Join(strings.Fields(n), "_")
	}
	return "import:" + strings.Join(ns, ",")
}

// noComment keeps text from opening or closing an HTML comment, which the rules document uses for provenance.
func noComment(s string) string {
	for strings.Contains(s, "<!--") || strings.Contains(s, "-->") {
		s = strings.NewReplacer("<!--", "<! --", "-->", "-- >").Replace(s)
	}
	return s
}

// readImportFiles checks the uploads (the chat's attachment shape and limits, text files with a markdown or text
// name only) and caps their text at maxImportText together, saying which file was cut.
func readImportFiles(as []Attachment) (files []importFile, clipped []string, err error) {
	if len(as) == 0 {
		return nil, nil, codeErr{400, "choose at least one file to import"}
	}
	if len(as) > maxAttachments {
		return nil, nil, codeErr{400, fmt.Sprintf("import at most %d files at once", maxAttachments)}
	}
	total := 0
	for _, a := range as {
		name, raw, kind, err := readAttachment(a)
		name = cleanImportName(name)
		if err != nil {
			return nil, nil, err
		}
		if !slices.Contains(importExts, strings.ToLower(filepath.Ext(name))) {
			return nil, nil, codeErr{400, fmt.Sprintf("%s: import .md, .markdown or .txt files", name)}
		}
		if kind != "text" {
			return nil, nil, codeErr{400, fmt.Sprintf("%s is not a UTF-8 text file", name)}
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if left := maxImportText - total; len(text) > left {
			text = strings.ToValidUTF8(text[:max(0, left)], "")
			if text == "" {
				clipped = append(clipped, fmt.Sprintf("%s was not read: the files are over %s together", name, sizeText(maxImportText)))
				continue
			}
			clipped = append(clipped, fmt.Sprintf("%s was cut after %s; the rest was not read", name, sizeText(len(text))))
		}
		total += len(text)
		files = append(files, importFile{name, text})
	}
	return files, clipped, nil
}

// headingsOf lists the document's markdown headings, for Claude to file new rules under.
func headingsOf(doc string) string {
	var hs []string
	for _, l := range strings.Split(doc, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "#") {
			hs = append(hs, t)
		}
	}
	if len(hs) == 0 {
		return "(none)"
	}
	return strings.Join(hs, "\n")
}

func headingText(l string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#")))
}

type importItem struct {
	Kind, File, Section, Rule, Text, Heading, Why string
}

// renderImport builds the proposed document from Claude's items. Every current line is kept as it is unless an
// item merges (edits) or, when the admin's instruction allowed it, removes that rule; new rules go under the
// heading Claude named when the document has it, else under a new "## <label>" section at the end.
func renderImport(cur string, items []importItem, label, from string, mayRemove bool) (string, []ImportNote) {
	now := time.Now().Format(time.RFC3339)
	var lines []string
	if strings.TrimSpace(cur) != "" {
		lines = strings.Split(strings.TrimRight(cur, "\n"), "\n")
	}
	rules := rulesList(cur)
	lineOf := func(ref string) (int, string) {
		var i int
		if _, err := fmt.Sscanf(strings.TrimSpace(ref), "R%d", &i); err != nil || i < 1 || i > len(rules) {
			return -1, ""
		}
		for j, l := range lines {
			if ruleText(l) == rules[i-1] {
				return j, rules[i-1]
			}
		}
		return -1, ""
	}
	oneLine := func(s string) string { return noComment(strings.Join(strings.Fields(s), " ")) }
	edits, removed := map[int]string{}, map[int]bool{}
	inserts := map[int][]string{}
	var tail []string
	var out []ImportNote
	note := func(it importItem, kind, text, rule, why string) {
		out = append(out, ImportNote{Kind: kind, File: clipRunes(cleanImportName(it.File), 100), Section: clipRunes(oneLine(it.Section), 120),
			Text: text, Rule: rule, Why: clipRunes(oneLine(cmp.Or(why, it.Why)), 300)})
	}
	for _, it := range items {
		text := clipRunes(oneLine(it.Text), maxRuleRunes)
		switch it.Kind {
		case "add":
			if text == "" {
				continue
			}
			line := fmt.Sprintf("- %s <!-- from %s at=%s -->", text, from, now)
			at := -1
			if h := headingText(it.Heading); h != "" {
				for j, l := range lines {
					if strings.HasPrefix(strings.TrimSpace(l), "#") && headingText(l) == h {
						at = j + 1 // the end of that section: before the next heading, after its last non-blank line
						for at < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[at]), "#") {
							at++
						}
						for at > j+1 && strings.TrimSpace(lines[at-1]) == "" {
							at--
						}
						break
					}
				}
			}
			if at < 0 {
				tail = append(tail, line)
			} else {
				inserts[at] = append(inserts[at], line)
			}
			note(it, "added", text, "", "")
		case "merge":
			j, old := lineOf(it.Rule)
			switch {
			case j < 0 || text == "":
				note(it, "refused", text, "", "it named no current rule")
			case edits[j] != "" || removed[j]:
				note(it, "refused", text, old, "another item already changes this rule")
			case !keepsTicks(old, text):
				note(it, "conflict", text, old, "the merged wording would drop a specific the rule names; kept the rule as it is")
			default:
				prov := "from " + from
				if m := provRe.FindStringSubmatch(strings.TrimSpace(lines[j])); m != nil {
					prov = strings.TrimSpace(m[1])
				}
				edits[j] = fmt.Sprintf("- %s <!-- %s edited=%s -->", text, prov, now)
				note(it, "merged", text, old, "")
			}
		case "remove":
			j, old := lineOf(it.Rule)
			switch {
			case j < 0:
				note(it, "refused", "", "", "it named no current rule")
			case !mayRemove:
				note(it, "refused", "", old, "removing a rule needs an instruction that asks for it; kept")
			case edits[j] != "":
				note(it, "refused", "", old, "another item already changes this rule")
			default:
				removed[j] = true
				note(it, "removed", "", old, "")
			}
		case "duplicate", "conflict":
			_, old := lineOf(it.Rule)
			note(it, it.Kind, clipRunes(oneLine(it.Text), 600), old, "")
		case "not_rule":
			note(it, "not_rule", clipRunes(oneLine(it.Text), 300), "", "")
		}
	}
	var b strings.Builder
	for j := 0; j <= len(lines); j++ {
		for _, l := range inserts[j] {
			b.WriteString(l + "\n")
		}
		if j == len(lines) {
			break
		}
		switch {
		case removed[j]:
		case edits[j] != "":
			b.WriteString(edits[j] + "\n")
		default:
			b.WriteString(lines[j] + "\n")
		}
	}
	if len(tail) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("## " + label + "\n\n" + strings.Join(tail, "\n") + "\n")
	}
	return b.String(), out
}

// keepsTicks: a merged rule keeps every `identifier` the current rule names (dream.go's keepsSpecifics, for text).
func keepsTicks(old, text string) bool {
	for _, t := range ticks(old) {
		if !strings.Contains(text, "`"+t+"`") {
			return false
		}
	}
	return true
}

// appendAsIs is the fallback without Claude: each file's text under "## Imported from <file>". Comment markers in
// the text are broken up so nothing can pose as provenance, each "- " line, which becomes a rule, says where it
// came from, and the file's own headings move two levels down so they sit under "Imported from", not beside it.
func appendAsIs(cur string, files []importFile) (string, []ImportNote) {
	now := time.Now().Format(time.RFC3339)
	var b strings.Builder
	b.WriteString(strings.TrimRight(cur, "\n"))
	var notes []ImportNote
	for _, f := range files {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "## Imported from %s\n\n", f.Name)
		n, fence := 0, false
		for _, l := range strings.Split(strings.Trim(f.Text, "\n"), "\n") {
			l = noComment(strings.TrimRight(l, " \t"))
			if t := strings.TrimSpace(l); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
				fence = !fence
			} else if !fence {
				l = demoteHeading(l)
			}
			if ruleText(l) != "" {
				l += fmt.Sprintf(" <!-- from %s at=%s -->", provToken([]string{f.Name}), now)
				n++
			}
			b.WriteString(l + "\n")
		}
		notes = append(notes, ImportNote{Kind: "appended", File: f.Name, Why: fmt.Sprintf("%s; %d %s that reviews treat as rules; every review reads the text as written", sizeText(len(f.Text)), n, plural(n, "line", "lines"))})
	}
	return strings.TrimRight(b.String(), "\n") + "\n", notes
}

// demoteHeading moves a markdown heading two levels down ("# A" becomes "### A"), at most to level six.
func demoteHeading(l string) string {
	t := strings.TrimLeft(l, " ")
	if len(l)-len(t) > 3 {
		return l // indented code
	}
	k := len(t) - len(strings.TrimLeft(t, "#"))
	if k == 0 || k > 6 || (k < len(t) && t[k] != ' ' && t[k] != '\t') {
		return l
	}
	return strings.Repeat("#", min(k+2, 6)) + t[k:]
}

// sizeWarning says when reviews would not read the whole document: learningsFor keeps its last reviewRulesCap
// characters, so the oldest rules drop out first.
func sizeWarning(doc string) string {
	d := strings.TrimSpace(doc)
	if len(d) <= reviewRulesCap {
		return ""
	}
	lost := len(rulesList(d[:len(d)-reviewRulesCap]))
	return fmt.Sprintf("After this the rules are %d characters. Reviews read only the last %d, so the %d oldest %s would stop being used. Prefer short rules over whole documents.",
		len(d), reviewRulesCap, lost, plural(lost, "rule", "rules"))
}

var learnImportSchema = object(obj{
	"summary": str,
	"items": array(object(obj{
		"kind": enum("add", "merge", "duplicate", "conflict", "not_rule", "remove"),
		"file": str, "section": str, "rule": str, "text": str, "heading": str, "why": str,
	}, "kind", "file", "section", "rule", "text", "heading", "why")),
}, "summary", "items")

// runLearnImport asks Claude how the files fit the rules and posts the proposal in the learnings chat.
func runLearnImport(o, n string, lr *chatRun, files []importFile, imp *RuleImport) {
	defer learnRuns.Delete(repoKey(o, n))
	msg := LearnMsg{Role: "prism", Source: "import", Files: imp.Files}
	post := func() {
		msg.At, msg.Steps, msg.Secs = time.Now().Format(time.RFC3339), lr.snapshot(), lr.secs()
		if _, err := appendLearnChat(o, n, msg); err != nil {
			log.Printf("rule import %s/%s: %v", o, n, err)
		}
	}
	defer func() { // runs before the slot is released: a panic ends this import, not the server
		if r := recover(); r != nil {
			log.Printf("rule import %s/%s: panic: %v", o, n, r)
			msg = LearnMsg{Role: "prism", Source: "import", Files: imp.Files, Error: "prism stopped with an internal error; try again"}
			post()
		}
	}()
	work, err := os.MkdirTemp("", "prism-import-") // an empty folder: the files are in the prompt, nothing is read from disk
	if err != nil {
		msg.Error = err.Error()
		post()
		return
	}
	defer os.RemoveAll(work)
	var fb strings.Builder
	for i, f := range files {
		fmt.Fprintf(&fb, "<file n=\"%d\" name=\"%s\">\n%s\n</file>\n\n", i+1, f.Name, untrustedText(f.Text))
	}
	clipped := ""
	if len(imp.Clipped) > 0 {
		clipped = "\nNot everything was read: " + strings.Join(imp.Clipped, "; ") + ".\n"
	}
	instr := "(none: take every review rule the files contain, and keep every current rule)"
	if imp.Instruction != "" {
		instr = untrustedText(imp.Instruction)
	}
	vars := map[string]string{"repo": o + "/" + n, "rules": untrustedText(numberedRules(rulesList(imp.Before))),
		"headings": untrustedText(headingsOf(imp.Before)), "instruction": instr, "clipped": clipped, "files": fb.String()}
	var out struct {
		Summary string       `json:"summary"`
		Items   []importItem `json:"items"`
	}
	lr.note("read", fmt.Sprintf("Reading %s", strings.Join(imp.Files, ", ")))
	err = runModel(context.Background(), ModelRun{Prompt: fill(prompt("learnimport.md"), vars), Schema: learnImportSchema, Dir: work,
		MaxTurns: 4, Timeout: 8 * time.Minute, Effort: "medium", MaxBudgetUSD: 2, Stats: &RunStats{Pass: "learnimport"},
		Activity: func(a string) { lr.note("read", a) }, Thought: func(t string) { lr.note("think", t) }}, &out)
	if err != nil {
		msg.Error = fmt.Sprintf("The import didn't finish: %v. You can append the files as they are instead.", err)
		post()
		return
	}
	imp.Doc, imp.Notes = renderImport(imp.Before, out.Items, imp.Label, provToken(imp.Files), imp.Instruction != "")
	imp.Warning = sizeWarning(imp.Doc)
	msg.Text = out.Summary
	if len(imp.Clipped) > 0 {
		msg.Text += "\n\nNot everything was read: " + strings.Join(imp.Clipped, "; ") + "."
	}
	if imp.Doc == imp.Before {
		msg.Text += "\n\nNothing in the files changes the rules."
	}
	msg.Proposal = &RuleProposal{Status: "pending", Changes: []RuleChange{}, From: provToken(imp.Files), Import: imp}
	post()
}

// applyImport writes an import's document (or the admin's edit of it): only if the rules are still the ones it was
// computed from, and after keeping them in rule_versions so the import can be undone.
func applyImport(o, n string, imp *RuleImport, edited string) error {
	doc := imp.Doc
	if strings.TrimSpace(edited) != "" && edited != imp.Doc {
		doc, imp.Edited = edited, true
	}
	learningsMu.Lock()
	defer learningsMu.Unlock()
	cur := rulesOf(o, n)
	if sha(cur) != imp.Base {
		return codeErr{409, "The rules changed since this import was proposed. Import the files again, or use Edit before applying."}
	}
	if err := saveRuleVersion(repoKey(o, n), cur, imp.Label); err != nil {
		return err
	}
	return putRules(o, n, doc)
}

// markImportUndone marks the newest applied, not yet undone import with this label as undone, so the chat no longer
// shows it only as applied after the version history's Undo put the rules back.
func markImportUndone(o, n, label string) {
	learnChatMu.Lock()
	defer learnChatMu.Unlock()
	ms := loadLearnChat(o, n)
	for i := len(ms) - 1; i >= 0; i-- {
		p := ms[i].Proposal
		if p == nil || p.Import == nil || p.Status != "applied" || p.Import.Undone != "" || p.Import.Label != label {
			continue
		}
		p.Import.Undone = time.Now().Format(time.RFC3339)
		id, _ := strconv.ParseInt(ms[i].ID, 10, 64)
		if err := updateMessage(learnThread(o, n), id, &ms[i]); err != nil {
			log.Printf("learnings %s/%s: marking the import undone: %v", o, n, err)
		}
		return
	}
}

type ruleVersion struct {
	ID    int64  `json:"id"`
	At    string `json:"at"`
	Note  string `json:"note"` // what replaced this version
	Chars int    `json:"chars"`
}

const versionPage = 20 // rule versions per page

// ruleVersionPage is one page of the repository's earlier rule versions, newest first (a list, not a
// conversation): the newest, or those before the id p.Before; the cursor is the oldest id served.
func ruleVersionPage(o, n string, p histPage) ([]ruleVersion, string) {
	out := []ruleVersion{}
	err := dbRows(`SELECT id, at, note, length(body) FROM rule_versions WHERE repo = $1 AND ($2 = 0 OR id < $2) ORDER BY id DESC LIMIT $3`,
		[]any{repoKey(o, n), p.Before, p.Limit + 1}, func(r pgx.Rows) error {
			var v ruleVersion
			var at time.Time
			if err := r.Scan(&v.ID, &at, &v.Note, &v.Chars); err != nil {
				return err
			}
			v.At = at.Format(time.RFC3339)
			out = append(out, v)
			return nil
		})
	if err != nil {
		log.Printf("rule versions of %s/%s: %v", o, n, err)
	}
	if len(out) > p.Limit {
		out = out[:p.Limit]
		return out, strconv.FormatInt(out[p.Limit-1].ID, 10)
	}
	return out, ""
}

func learnImportRoutes(api registrar) {
	// The rules' earlier versions, newest first, a page at a time: {versions, next_cursor}; POST /api/dream/{owner}/{repo}/restore puts back the newest.
	api("GET /api/learnings/{owner}/{repo}/versions", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		p, err := histPageOf(r, versionPage)
		if err != nil {
			return nil, err
		}
		if p.After > 0 {
			return nil, codeErr{400, "versions page backwards only: use before"}
		}
		vs, next := ruleVersionPage(o, n, p)
		return map[string]any{"versions": vs, "next_cursor": next}, nil
	})

	// Importing is an admin action: it spends Claude usage and its result rewrites the rules once applied.
	api("POST /api/learnings/{owner}/{repo}/import", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Attachments []Attachment `json:"attachments"`
			Instruction string       `json:"instruction"`
			AsIs        bool         `json:"as_is"` // append the files without Claude
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		instr := strings.Join(strings.Fields(in.Instruction), " ")
		if runes(instr) > maxImportInstr {
			return nil, codeErr{400, fmt.Sprintf("keep the instruction under %d characters", maxImportInstr)}
		}
		files, clipped, err := readImportFiles(in.Attachments)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, f := range files {
			names = append(names, f.Name)
		}
		if len(names) == 0 {
			return nil, codeErr{400, "nothing to import"}
		}
		release := func() {}
		started := false
		if !in.AsIs {
			if why := overBudget(); why != "" {
				return nil, codeErr{429, why + ". You can still append the files as they are."}
			}
			if release, err = startInteractive(); err != nil {
				return nil, err
			}
			defer func() {
				if !started {
					release()
				}
			}()
		}
		lr := &chatRun{started: time.Now()}
		if _, busy := learnRuns.LoadOrStore(repoKey(o, n), lr); busy {
			return nil, codeErr{409, "prism is still answering the last message"}
		}
		by := requester(r)
		text := "Import rules from these files."
		if in.AsIs {
			text = "Append these files to the rules as they are."
		}
		if instr != "" {
			text += "\n\n" + instr
		}
		if _, err := appendLearnChat(o, n, LearnMsg{Role: "user", By: by, At: time.Now().Format(time.RFC3339), Text: text, Files: names}); err != nil {
			learnRuns.Delete(repoKey(o, n))
			return nil, err
		}
		cur := rulesOf(o, n)
		imp := &RuleImport{Mode: "claude", Files: names, Label: "Imported from " + strings.Join(names, ", "), Instruction: instr,
			Before: cur, Base: sha(cur), Clipped: clipped}
		if !in.AsIs {
			started = true
			go func() {
				defer release()
				runLearnImport(o, n, lr, files, imp)
			}()
			return learnChatPageOf(o, n, histPage{Limit: learnChatPage}), nil
		}
		defer learnRuns.Delete(repoKey(o, n))
		imp.Mode = "as_is"
		imp.Doc, imp.Notes = appendAsIs(cur, files)
		imp.Warning = sizeWarning(imp.Doc)
		reply := "Here are the files appended as they are, each under its own heading. Nothing changes until you apply it."
		if len(clipped) > 0 {
			reply += "\n\nNot everything was read: " + strings.Join(clipped, "; ") + "."
		}
		if _, err := appendLearnChat(o, n, LearnMsg{Role: "prism", Source: "import", Files: names, At: time.Now().Format(time.RFC3339), Text: reply,
			Proposal: &RuleProposal{Status: "pending", Changes: []RuleChange{}, From: provToken(names), Import: imp}}); err != nil {
			return nil, err
		}
		return learnChatPageOf(o, n, histPage{Limit: learnChatPage}), nil
	}))
}
