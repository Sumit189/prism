package main

// Diagrams for the GitHub summary and the Explainer tab: the explainer's sequence diagram (how the code runs after
// the change) and a flowchart of its first lens (what changed and how the pieces connect). Both are Mermaid, which
// GitHub draws in comments. The model writes the sequence; cleanSequence keeps only a small, known-good subset of
// the syntax and drops the diagram when anything else appears, so a broken diagram is never posted.

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	seqIdent   = `[A-Za-z][A-Za-z0-9_]{0,30}`
	seqPart    = regexp.MustCompile(`^(participant|actor)\s+(` + seqIdent + `)(?:\s+as\s+(.+))?$`)
	seqMsg     = regexp.MustCompile(`^(` + seqIdent + `)\s*(-->>|->>|--x|-x|-->|->|--\)|-\))\s*([+-]?)(` + seqIdent + `)\s*:\s*(.*)$`)
	seqNote    = regexp.MustCompile(`^[Nn]ote\s+(over|left of|right of)\s+(` + seqIdent + `)(?:\s*,\s*(` + seqIdent + `))?\s*:\s*(.+)$`)
	seqBlock   = regexp.MustCompile(`^(alt|else|opt|loop|par|and|critical|break)\b\s*(.*)$`)
	seqKeyword = regexp.MustCompile(`^(activate|deactivate)\s+(` + seqIdent + `)$`)
)

// seqText makes a label safe for Mermaid: no statement separators, no HTML, no entity codes, no quotes.
func seqText(s string) string {
	s = strings.NewReplacer(";", ",", "<", "", ">", "", "\"", "'", "#", "", "{", "(", "}", ")", "`", "'").Replace(s)
	return clipRunes(strings.Join(strings.Fields(s), " "), 80)
}

// cleanSequence returns the diagram rewritten from what it could parse, or "" when it isn't a sequence diagram, a
// line isn't understood, blocks don't balance or it has no messages.
func cleanSequence(src string) string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(src), "\r", ""), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "sequenceDiagram" || len(lines) > 80 {
		return ""
	}
	out := []string{"sequenceDiagram"}
	depth, msgs := 0, 0
	for _, raw := range lines[1:] {
		l := strings.TrimSpace(raw)
		switch {
		case l == "" || strings.HasPrefix(l, "%%"):
			continue
		case l == "autonumber":
			out = append(out, "  autonumber")
		case l == "end":
			if depth == 0 {
				return ""
			}
			depth--
			out = append(out, "  end")
		default:
			if m := seqPart.FindStringSubmatch(l); m != nil {
				s := "  " + m[1] + " " + m[2]
				if t := seqText(m[3]); t != "" {
					s += " as " + t
				}
				out = append(out, s)
			} else if m := seqMsg.FindStringSubmatch(l); m != nil {
				out = append(out, fmt.Sprintf("  %s%s%s%s: %s", m[1], m[2], m[3], m[4], seqText(m[5])))
				msgs++
			} else if m := seqNote.FindStringSubmatch(l); m != nil {
				who := m[2]
				if m[3] != "" {
					who += "," + m[3]
				}
				out = append(out, fmt.Sprintf("  Note %s %s: %s", m[1], who, seqText(m[4])))
			} else if m := seqBlock.FindStringSubmatch(l); m != nil {
				if m[1] == "else" || m[1] == "and" {
					if depth == 0 {
						return ""
					}
				} else {
					depth++
				}
				out = append(out, strings.TrimRight("  "+m[1]+" "+seqText(m[2]), " "))
			} else if m := seqKeyword.FindStringSubmatch(l); m != nil {
				out = append(out, "  "+m[1]+" "+m[2])
			} else {
				return ""
			}
		}
	}
	if depth != 0 || msgs == 0 {
		return ""
	}
	return strings.Join(out, "\n")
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
	label := func(s string) string { return strings.ReplaceAll(seqText(s), "'", "’") }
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
			fmt.Fprintf(&b, "  %s %s|%s| %s\n", from, arrow, t, to)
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
