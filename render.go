package main

// Markdown that goes to GitHub: one inline comment per finding (with its fingerprint marker, so prism knows its own
// comments later) and the review summary body.

import (
	"fmt"
	"strings"
)

var sevIcon = map[string]string{"high": "🔴", "medium": "🟠", "low": "🟡"}

var sevLabel = map[string]string{"high": "High", "medium": "Medium", "low": "Low"}

var catLabel = map[string]string{"bug": "Correctness", "security": "Security & privacy", "performance": "Performance",
	"reliability": "Reliability", "data": "Data integrity", "maintainability": "Maintainability", "convention": "Convention",
	"tests": "Test coverage", "overengineering": "Over-engineering"}

func label(m map[string]string, k string) string {
	if v, ok := m[k]; ok {
		return v
	}
	if k == "" {
		return ""
	}
	return strings.ToUpper(k[:1]) + k[1:]
}

func lineRange(f *Finding) string {
	if f.StartLine > 0 && f.StartLine != f.Line {
		return fmt.Sprintf("%d-%d", f.StartLine, f.Line)
	}
	return fmt.Sprint(f.Line)
}

// fenced wraps code in a fence longer than any backtick run inside it.
func fenced(lang, code string) []string {
	fence := "```"
	for strings.Contains(code, fence) {
		fence += "`"
	}
	return []string{fence + lang, code, fence}
}

// sentence makes a title read as one bold sentence.
func sentence(t string) string {
	t = strings.TrimSpace(t)
	if t != "" && !strings.ContainsAny(t[len(t)-1:], ".?!") {
		t += "."
	}
	return t
}

// renderComment is one inline review comment, laid out like a senior reviewer's note:
// label line, one-sentence title, the reasoning, a committable suggestion, and a hidden agent prompt.
// Every model field goes through safeText (no live @mentions or @<app>, no HTML comments, no marker syntax) before prism's
// marker is added: PR content can steer what the reviewer writes, and prism posts it on its own. The suggestion and
// the agent prompt sit in fences and only lose marker syntax, so a suggestion stays exact.
func renderComment(f *Finding) string {
	head := []string{fmt.Sprintf("%s **%s**", sevIcon[f.Severity], label(sevLabel, f.Severity)), "**" + label(catLabel, f.Category) + "**"}
	switch {
	case f.Advisory != nil:
		head = append(head, "Known vulnerability (OSV.dev)")
	case f.Status == "verified":
		head = append(head, "Verified")
	case f.Status == "uncertain":
		head = append(head, "Needs confirmation")
	}
	out := []string{safeText(strings.Join(head, " · ")), "", safeText("**" + sentence(f.Title) + "**"), "", safeText(strings.TrimSpace(f.Body))}
	if f.Flow != nil {
		out = append(out, "", "Data flow:", "")
		out = append(out, safeText(strings.Join(renderFlow(f.Flow), "\n")))
	}
	if f.Suggestion != "" && f.InDiff {
		out = append(out, "", "Suggested change:", "")
		out = append(out, fenced("suggestion", defuseMarkers(strings.TrimSuffix(f.Suggestion, "\n")))...)
	}
	prompt := fmt.Sprintf("In %s around line %s: %s", f.Path, lineRange(f), sentence(f.Title))
	for _, l := range strings.Split(f.Body, "\n") {
		if i := strings.Index(l, "Fix:"); i >= 0 {
			prompt += " " + strings.TrimSpace(l[i:])
			break
		}
	}
	prompt += " Check the current code first, then make the smallest change that fixes it."
	out = append(out, "", "<details>", "<summary>Prompt for AI agents</summary>", "")
	out = append(out, fenced("text", defuseMarkers(prompt))...)
	out = append(out, "", "</details>", "", findingMarker(f))
	return strings.Join(out, "\n")
}

var coverMark = map[string]string{"yes": "✓", "no": "✗", "partial": "partial"}

// renderFlow lists source -> hops -> sink, each as `path:line` with its note, and the sanitizers on the path.
func renderFlow(fl *Flow) []string {
	step := func(kind string, s FlowStep) string {
		at := fmt.Sprintf("`%s:%d`", s.Path, s.Line)
		if s.Repo != "" {
			at = fmt.Sprintf("`%s:%s:%d`", s.Repo, s.Path, s.Line)
		}
		line := fmt.Sprintf("1. %s %s", kind, at)
		if s.Note != "" {
			line += ": " + s.Note
		}
		return line
	}
	src := "**source**"
	if fl.Source.Label != "" {
		src = fmt.Sprintf("**source** (%s)", fl.Source.Label)
	}
	out := []string{step(src, fl.Source)}
	for _, h := range fl.Hops {
		out = append(out, step("hop", h))
	}
	sink := "**sink**"
	if fl.Sink.Kind != "" {
		sink = fmt.Sprintf("**sink** (%s)", fl.Sink.Kind)
	}
	out = append(out, step(sink, fl.Sink))
	for _, sn := range fl.Sanitizers {
		out = append(out, fmt.Sprintf("- sanitizer `%s` %s: %s", sn.Name, label(coverMark, sn.Covers), sn.Why))
	}
	for _, u := range fl.Unverified {
		out = append(out, "- unverified: "+u)
	}
	return out
}

func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ").Replace(s)
}

// renderBody is the default review summary. The user edits it before submitting.
// Headline facts sit in <summary> lines so the collapsed comment still reads as a report. Model and PR text (summary,
// walkthrough, findings, paths) goes through safeText, as in renderComment, before the sfp markers are added.
func renderBody(r *Review) string {
	L := []string{"## prism review", "", safeText(strings.TrimSpace(r.Summary))}
	if r.Risk != "" {
		L = append(L, "", fmt.Sprintf("<details>\n<summary><strong>Merge risk:</strong> %s %s</summary>", sevIcon[r.Risk], label(sevLabel, r.Risk)), "", safeText(r.RiskReason), "", "</details>")
	}
	if len(r.Walkthrough) > 0 {
		L = append(L, "", fmt.Sprintf("<details>\n<summary><strong>Walkthrough</strong> · %d files</summary>", len(r.Walkthrough)), "", "| File | Change |", "|---|---|")
		size := map[string]int{}
		for _, f := range r.Files {
			size[f.Path] = f.Additions + f.Deletions
		}
		var small []string
		for _, w := range r.Walkthrough {
			if n, ok := size[w.Path]; ok && n <= 3 && len(r.Walkthrough) > 10 { // collapse trivial rows on big PRs
				small = append(small, "`"+cell(w.Path)+"`")
				continue
			}
			L = append(L, safeText(fmt.Sprintf("| `%s` | %s |", cell(w.Path), cell(w.Change))))
		}
		if len(small) > 0 {
			L = append(L, safeText(fmt.Sprintf("| %d small changes | %s |", len(small), strings.Join(small, ", "))))
		}
		L = append(L, "", "</details>")
	}
	if d := diagramsSection(r.Explainer, r.ExplainErr); len(d) > 0 {
		L = append(L, safeText(strings.Join(d, "\n"))) // one string, so safeText sees the fences
	}
	if r.Coverage != nil && len(r.Coverage.UnreadFiles) > 0 {
		L = append(L, "", "<sub>Not inspected beyond the diff: "+safeText(strings.Join(r.Coverage.UnreadFiles, ", "))+"</sub>")
	}
	var outside, human []*Finding
	for _, f := range r.Findings {
		if f.Advisory != nil || setAsideOutcome(f.Outcome) { // advisories have their own heading; a discarded one isn't said
			continue
		}
		switch summaryEntry(f) {
		case "v":
			if f.Repo != "" { // under Other repositories, with what to change there
				continue
			}
			outside = append(outside, f)
		case "u":
			human = append(human, f)
		}
	}
	if len(outside) > 0 {
		L = append(L, "", fmt.Sprintf("<details>\n<summary><strong>Outside the diff</strong> · %d</summary>", len(outside)), "",
			"These are in unchanged code, so they can't be posted on a line.")
		for _, f := range outside {
			L = append(L, "", safeText(fmt.Sprintf("`%s:%s` · %s **%s**", f.Path, lineRange(f), sevIcon[f.Severity], sentence(f.Title))), "", safeText(strings.TrimSpace(f.Body)),
				fmt.Sprintf("<!-- prism:sfp=%s:v -->", f.Fingerprint))
		}
		L = append(L, "", "</details>")
	}
	if len(human) > 0 {
		L = append(L, "", fmt.Sprintf("<details>\n<summary><strong>Needs confirmation</strong> · %d</summary>", len(human)), "",
			"Raised by the review, but the verifier could not confirm or rule them out.", "")
		for _, f := range human {
			pre := ""
			if f.Bucket == "pre_existing" {
				pre = " (pre-existing)"
			}
			L = append(L, safeText(fmt.Sprintf("- %s **%s**%s `%s:%s`", sevIcon[f.Severity], sentence(f.Title), pre, f.Path, lineRange(f)))+fmt.Sprintf(" <!-- prism:sfp=%s:u -->", f.Fingerprint), "  "+safeText(firstLine(f.VerifierReason)))
		}
		L = append(L, "", "</details>")
	}
	// one "Other repositories" section: the impact (xrepo.go) and the same change suggested there (samechange.go)
	L = append(L, otherReposSection(r, sameChangeSummary(r))...)
	L = append(L, advisorySummary(r)...)
	if len(r.Checklist) > 0 {
		num := map[string]int{}
		n := 0
		for _, f := range r.Findings {
			if f.Selected {
				n++
				num[f.ID] = n
			}
		}
		pass, fail, na := 0, 0, 0
		rows := []string{}
		for _, c := range r.Checklist {
			var s string
			switch {
			case c.Status == "na":
				s, na = "➖ N/A", na+1
			case c.Status == "fail" && num[c.FindingID] > 0:
				s, fail = fmt.Sprintf("❌ See comment %d", num[c.FindingID]), fail+1
			case c.Status == "fail":
				s, fail = "❔ Not verified", fail+1
			default: // pass rows were never verified, so they are counted, not shown as checked
				pass++
				continue
			}
			rows = append(rows, safeText(fmt.Sprintf("| %s | %s |", cell(c.Item), s)))
		}
		sum := fmt.Sprintf("%d no issue found", pass)
		if fail > 0 {
			sum += fmt.Sprintf(" · ❌ %d", fail)
		}
		if na > 0 {
			sum += fmt.Sprintf(" · ➖ %d", na)
		}
		if len(rows) == 0 {
			L = append(L, "", "<strong>Checklist:</strong> "+sum)
		} else {
			L = append(L, "", fmt.Sprintf("<details>\n<summary><strong>Checklist:</strong> %s</summary>", sum), "", "| Check | Result |", "|---|---|")
			L = append(L, rows...)
			L = append(L, "", "</details>")
		}
	}
	if len(r.Questions) > 0 {
		L = append(L, "", "**Questions for the author**", "")
		for i, q := range r.Questions {
			L = append(L, safeText(fmt.Sprintf("%d. %s", i+1, q)))
		}
	}
	s := r.Stats
	L = append(L, "", fmt.Sprintf("<sub>Reviewed by prism at `%s` · %d raised · %d verified · %d needs confirmation · %d ruled out by the verifier</sub>",
		short(r.PR.HeadSHA), s.Raised, s.Verified, s.Uncertain, s.Refuted))
	// the footer is added when it is posted (withSummaryFooter, license.go), in the public build
	return strings.Join(L, "\n")
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// summaryEntry: how the review summary lists a finding: "v" under Outside the diff (verified, in unchanged code), "u"
// under Needs confirmation (unconfirmed, medium or high, in this repository: an unconfirmed cross-repo finding stays
// in the app, as nothing checked what it says about the other repository's code), or "" when it doesn't.
// autopost.go and decisions.go (inSummaryOnly) read the same rule; ui/app.js inSummary mirrors it.
func summaryEntry(f *Finding) string {
	switch {
	case f.Status == "verified" && !f.InDiff:
		return "v"
	case f.Status == "uncertain" && f.Severity != "low" && f.Repo == "":
		return "u"
	}
	return ""
}
