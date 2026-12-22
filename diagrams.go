package main

// Diagrams for the GitHub summary and the Explainer tab: the explainer's sequence diagram (how the code runs after
// the change) and a flowchart of its first lens (what changed and how the pieces connect). Both are Mermaid, which
// GitHub draws in comments. The model writes the sequence; cleanSequence keeps only a small, known-good subset of
// the syntax and drops the diagram when anything else appears, so a broken diagram is never posted.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	seqIdent   = `[A-Za-z][A-Za-z0-9_]{0,30}`
	seqPart    = regexp.MustCompile(`^(participant|actor)\s+(` + seqIdent + `)(?:\s+as\s+(.+))?$`)
	seqMsg     = regexp.MustCompile(`^(` + seqIdent + `)\s*(-->>|->>|--x|-x|-->|->|--\)|-\))\s*([+-]?)(` + seqIdent + `)\s*:\s*(.*)$`)
	seqNote    = regexp.MustCompile(`^[Nn]ote\s+(over|left of|right of)\s+(` + seqIdent + `)(?:\s*,\s*(` + seqIdent + `))?\s*:\s*(.+)$`)
	seqBlock   = regexp.MustCompile(`^(alt|else|opt|loop|par|and|option|critical|break)\b\s*(.*)$`)
	seqKeyword = regexp.MustCompile(`^(activate|deactivate)\s+(` + seqIdent + `)$`)
)

// seqText makes a label safe for Mermaid: no statement separators, no HTML, no entity codes, no quotes.
func seqText(s string) string {
	s = strings.NewReplacer(";", ",", "<", "", ">", "", "\"", "'", "#", "", "{", "(", "}", ")", "`", "'").Replace(s)
	return clipRunes(seqWrap.ReplaceAllString(strings.Join(strings.Fields(s), " "), "$1"), 80)
}

var (
	seqWrap = regexp.MustCompile(`(?i)^:?\s*((?:no)?wrap):`)       // Mermaid's own prefix: it would swallow the word
	flowDir = regexp.MustCompile(`direction(\s+)(TB|TD|BT|RL|LR)`) // a statement to Mermaid, even inside quotes
)

// cleanSequence returns the diagram rewritten from what it could parse, or "" when it isn't a sequence diagram, a
// line isn't understood, blocks don't balance or it has no messages. Three things GitHub refuses to draw are written
// another way: participants are renamed p0, p1… and keep their name as the label (one called End, Note or Loop reads as
// a keyword), activation bars are left out (closing one twice, as in both halves of an alt, is an error), and an opt
// with an else is an alt.
func cleanSequence(src string) string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(src), "\r", ""), "\n")
	body := 0 // without the participants: they are written out for those only used, and the result must pass again
	for _, l := range lines {
		if m := strings.Fields(l); len(m) > 0 && m[0] != "participant" && m[0] != "actor" {
			body++
		}
	}
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "sequenceDiagram" || body > 80 || len(lines) > 240 {
		return ""
	}
	type participant struct{ kind, label string }
	var out, order []string
	var open []int // the open blocks, as their lines in out
	parts, msgs, numbered := map[string]*participant{}, 0, false
	id := func(name string) string {
		if parts[name] == nil {
			parts[name] = &participant{"participant", name}
			order = append(order, name)
		}
		return fmt.Sprintf("p%d", slices.Index(order, name))
	}
	for _, raw := range lines[1:] {
		l := strings.TrimSpace(raw)
		switch {
		case l == "" || strings.HasPrefix(l, "%%"):
			continue
		case l == "autonumber":
			numbered = true
		case l == "end":
			if len(open) == 0 {
				return ""
			}
			open = open[:len(open)-1]
			out = append(out, "  end")
		default:
			if m := seqPart.FindStringSubmatch(l); m != nil {
				id(m[2])
				parts[m[2]].kind = m[1]
				if t := seqText(m[3]); t != "" {
					parts[m[2]].label = t
				}
			} else if m := seqMsg.FindStringSubmatch(l); m != nil {
				from, to := id(m[1]), id(m[4])
				out = append(out, fmt.Sprintf("  %s%s%s: %s", from, m[2], to, seqText(m[5])))
				msgs++
			} else if m := seqNote.FindStringSubmatch(l); m != nil {
				who := id(m[2])
				if m[3] != "" && m[1] == "over" { // only "over" spans two
					who += "," + id(m[3])
				}
				out = append(out, fmt.Sprintf("  Note %s %s: %s", m[1], who, seqText(m[4])))
			} else if m := seqBlock.FindStringSubmatch(l); m != nil {
				word := m[1]
				if word == "else" || word == "and" || word == "option" {
					if len(open) == 0 {
						return ""
					}
					top := open[len(open)-1]
					in := strings.Fields(out[top])[0]
					switch {
					case word == "else" && in == "opt":
						out[top] = strings.Replace(out[top], "opt", "alt", 1)
					case word == "else" && in == "critical":
						word = "option"
					case word == "else" && in == "alt", word == "and" && in == "par", word == "option" && in == "critical":
					default:
						return ""
					}
				} else {
					open = append(open, len(out))
				}
				out = append(out, strings.TrimRight("  "+word+" "+seqText(m[2]), " "))
			} else if m := seqKeyword.FindStringSubmatch(l); m == nil {
				return ""
			}
		}
	}
	if len(open) != 0 || msgs == 0 {
		return ""
	}
	head := []string{"sequenceDiagram"}
	if numbered {
		head = append(head, "  autonumber")
	}
	for i, name := range order {
		head = append(head, fmt.Sprintf("  %s p%d as %s", parts[name].kind, i, parts[name].label))
	}
	return strings.Join(append(head, out...), "\n")
}

// flowMermaid draws a lens as a left-to-right flowchart: one box per piece, grouped by module, colored by what the
// PR did to it; removed calls are dashed. "" when the lens has no edges to show.
func flowMermaid(l Lens) string {
	if len(l.Nodes) < 2 || len(l.Edges) == 0 {
		return ""
	}
	nodes := l.Nodes[:min(16, len(l.Nodes))]
	ids := map[string]string{}
	for i, n := range nodes {
		ids[n.ID] = fmt.Sprintf("n%d", i)
	}
	label := func(s string) string {
		return flowDir.ReplaceAllString(strings.ReplaceAll(seqText(s), "'", "’"), "direction: $2")
	}
	var b strings.Builder
	b.WriteString("flowchart LR\n")
	groups, order := map[string][]string{}, []string{}
	for _, n := range nodes {
		box := fmt.Sprintf("  %s[\"%s<br/><small>%s</small>\"]", ids[n.ID], label(n.Label), label(n.Kind))
		if n.Status == "added" || n.Status == "removed" || n.Status == "modified" {
			box += ":::" + n.Status
		}
		g := label(n.Group)
		if _, ok := groups[g]; !ok {
			order = append(order, g)
		}
		groups[g] = append(groups[g], box)
	}
	for i, g := range order {
		if g == "" {
			b.WriteString(strings.Join(groups[g], "\n") + "\n")
			continue
		}
		fmt.Fprintf(&b, "  subgraph g%d[\"%s\"]\n", i, g)
		for _, box := range groups[g] {
			b.WriteString("  " + box + "\n")
		}
		b.WriteString("  end\n")
	}
	n := 0
	for _, e := range l.Edges {
		from, ok1 := ids[e.From]
		to, ok2 := ids[e.To]
		if !ok1 || !ok2 {
			continue
		}
		arrow := "-->"
		if e.Status == "removed" {
			arrow = "-.->"
		} else if e.Status == "added" {
			arrow = "==>"
		}
		if t := label(e.Label); t != "" {
			fmt.Fprintf(&b, "  %s %s|\"%s\"| %s\n", from, arrow, t, to) // quoted: brackets, | or @ in a bare label are syntax
		} else {
			fmt.Fprintf(&b, "  %s %s %s\n", from, arrow, to)
		}
		n++
	}
	if n == 0 {
		return ""
	}
	b.WriteString("  classDef added fill:#dafbe1,stroke:#1a7f37,color:#0f3d1c\n")
	b.WriteString("  classDef removed fill:#ffebe9,stroke:#cf222e,color:#5c0b10,stroke-dasharray:4 3\n")
	b.WriteString("  classDef modified fill:#fff8c5,stroke:#9a6700,color:#3d2a00\n")
	return strings.TrimRight(b.String(), "\n")
}

// diagramsSection is the summary's Diagrams block, shown open, or one line saying why there are none: the explainer
// failed (explainErr), or drew nothing GitHub can show. nil when the explainer never ran (an eval replay).
func diagramsSection(ex *Explainer, explainErr string) []string {
	if ex == nil {
		if explainErr == "" {
			return nil
		}
		return []string{"", "<sub>No diagrams: " + explainerFailure(explainErr) + ".</sub>"}
	}
	var L []string
	if len(ex.Lenses) > 0 {
		if f := flowMermaid(ex.Lenses[0]); f != "" {
			L = append(L, "", "**What changed** · green added, yellow changed, red removed", "", "```mermaid", f, "```")
		}
	}
	if s := cleanSequence(ex.Sequence); s != "" {
		L = append(L, "", "**How it runs after this change**", "", "```mermaid", s, "```")
	}
	if len(L) == 0 {
		return []string{"", "<sub>No diagrams: the explainer did not produce one that GitHub can draw.</sub>"}
	}
	// open: the diagrams are the quickest way into a change, so they show without a click
	return append(append([]string{"", "<details open>\n<summary><strong>Diagrams</strong></summary>"}, L...), "", "</details>")
}

// explainerFailure says why the explainer failed, in words fit for a public comment: no paths or command lines.
func explainerFailure(err string) string {
	e := strings.ToLower(err)
	switch {
	case strings.Contains(e, "usage limit") || strings.Contains(e, "rate limit"):
		return "the explainer hit the model's usage limit"
	case strings.Contains(e, "budget"):
		return "the explainer ran out of its budget"
	case strings.Contains(e, "deadline exceeded") || strings.Contains(e, "timed out") || strings.Contains(e, "timeout"):
		return "the explainer ran out of time"
	}
	return "the explainer failed (the details are in prism)"
}
