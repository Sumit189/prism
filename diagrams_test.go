package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// The sequence diagram is kept, rewritten safely, when every line is known syntax; anything unknown, unbalanced or
// message-less drops it, and labels lose characters Mermaid or HTML would act on.
func TestCleanSequence(t *testing.T) {
	good := `sequenceDiagram
  participant S as Support tool
  participant A as admin.js
  participant DB as Postgres
  S->>A: deleteUser(db, email)
  A->>+DB: DELETE FROM users WHERE email = $1; DROP
  DB-->>-A: rowCount
  alt rowCount is 0
    A-->>S: ok false <b>bold</b>
  else deleted
    A-->>S: ok true
  end
  Note over A,DB: changed: checks rowCount`
	got := cleanSequence(good)
	if got == "" {
		t.Fatal("valid diagram dropped")
	}
	if strings.Contains(got, ";") || strings.Contains(got, "<b>") || !strings.Contains(got, "p1->>p2: DELETE") || !strings.Contains(got, "p2 as Postgres") || !strings.Contains(got, "Note over p1,p2: changed: checks rowCount") {
		t.Fatalf("cleaned:\n%s", got)
	}
	if again := cleanSequence(got); again != got {
		t.Fatalf("cleaning twice changed it:\n%s", again)
	}
	// each of these was a parse error on GitHub
	for name, c := range map[string][2]string{
		"keyword names":      {"End->>Note: hi\nNote over loop: x", "  participant p0 as End\n  participant p1 as Note\n  participant p2 as loop\n  p0->>p1: hi\n  Note over p2: x"},
		"closed in 2 halves": {"A->>+B: hi\nalt ok\nB-->>-A: y\nelse bad\nB-->>-A: n\nend\ndeactivate B", "  participant p0 as A\n  participant p1 as B\n  p0->>p1: hi\n  alt ok\n  p1-->>p0: y\n  else bad\n  p1-->>p0: n\n  end"},
		"opt with an else":   {"opt x\nA->>B: a\nelse y\nA->>B: b\nend", "  participant p0 as A\n  participant p1 as B\n  alt x\n  p0->>p1: a\n  else y\n  p0->>p1: b\n  end"},
		"critical, else":     {"critical x\nA->>B: a\nelse y\nA->>B: b\nend", "  participant p0 as A\n  participant p1 as B\n  critical x\n  p0->>p1: a\n  option y\n  p0->>p1: b\n  end"},
		"a side note of two": {"A->>B: a\nNote right of A,B: x", "  participant p0 as A\n  participant p1 as B\n  p0->>p1: a\n  Note right of p0: x"},
	} {
		if got := cleanSequence("sequenceDiagram\n" + c[0]); got != "sequenceDiagram\n"+c[1] {
			t.Errorf("%s:\n%s", name, got)
		}
	}
	for name, bad := range map[string]string{
		"else in a loop": "sequenceDiagram\n loop x\n A->>B: hi\n else y\n A->>B: z\n end",
		"and in an alt":  "sequenceDiagram\n alt x\n A->>B: hi\n and y\n A->>B: z\n end",
		"not a sequence": "flowchart LR\n A-->B",
		"unknown line":   "sequenceDiagram\n A->>B: hi\n click A call alert()",
		"unclosed alt":   "sequenceDiagram\n A->>B: hi\n alt x\n B-->>A: y",
		"stray end":      "sequenceDiagram\n A->>B: hi\n end",
		"no messages":    "sequenceDiagram\n participant A",
		"empty":          "",
	} {
		if c := cleanSequence(bad); c != "" {
			t.Errorf("%s: kept\n%s", name, c)
		}
	}
}

// The flowchart: a box per node colored by status, removed calls dashed, added calls bold, labels made safe; the
// summary carries both diagrams in a collapsed block.
func TestDiagramsInSummary(t *testing.T) {
	var ex Explainer
	json.Unmarshal([]byte(`{"story":"s","sequence":"sequenceDiagram\n  U->>A: call\n  A-->>U: done","lenses":[{"id":"flow","title":"Flow","description":"",
	  "nodes":[{"id":"a","label":"deleteUser \"x\" <script>","kind":"function","status":"modified","group":"services/auth","detail":""},
	           {"id":"b","label":"users table","kind":"table","status":"unchanged","detail":""},
	           {"id":"c","label":"auditLog","kind":"function","status":"removed","detail":""}],
	  "edges":[{"from":"a","to":"b","label":"writes","status":"unchanged"},{"from":"a","to":"c","status":"removed"},{"from":"a","to":"zz","status":"added"}],
	  "steps":[]}]}`), &ex)
	f := flowMermaid(ex.Lenses[0])
	for _, want := range []string{"flowchart LR", ":::modified", ":::removed", "subgraph", "n0 -->|\"writes\"| n1", "n0 -.-> n2", "classDef added"} {
		if !strings.Contains(f, want) {
			t.Fatalf("flowchart lacks %q:\n%s", want, f)
		}
	}
	if strings.Contains(f, "<script>") || strings.Contains(f, `"x"`) {
		t.Fatalf("unsafe label:\n%s", f)
	}
	body := renderBody(&Review{Summary: "Adds a check.", Explainer: &ex, PR: PRInfo{HeadSHA: "abc1234"}})
	if !strings.Contains(body, "<summary><strong>Diagrams</strong></summary>") || strings.Count(body, "```mermaid") != 2 {
		t.Fatalf("summary lacks the diagrams:\n%s", body)
	}
	if b := renderBody(&Review{Summary: "x"}); strings.Contains(b, "Diagrams") {
		t.Fatal("diagrams block without an explainer")
	}
}

// Words Mermaid reads as its own inside a label, and a diagram long enough that writing out its participants passes
// the line limit: accepted once, accepted again.
func TestDiagramLabelsMermaidWouldEat(t *testing.T) {
	var l Lens
	json.Unmarshal([]byte(`{"nodes":[{"id":"a","label":"flex direction LR","group":"direction TB"},{"id":"b","label":"b"}],"edges":[{"from":"a","to":"b","label":"direction  BT"}]}`), &l)
	f := flowMermaid(l)
	if f == "" || flowDir.MatchString(f) || !strings.Contains(f, "direction: TB") {
		t.Errorf("flow:\n%s", f)
	}
	s := cleanSequence("sequenceDiagram\nA->>B: wrap: long lines\nB->>A: NoWrap: x")
	if !strings.Contains(s, ": wrap long lines") || !strings.Contains(s, ": NoWrap x") || cleanSequence(s) == "" {
		t.Errorf("wrap:\n%s", s)
	}
	long := "sequenceDiagram\n" + strings.Repeat("A->>B: x\nC->>D: y\n", 39) + "E->>A: z"
	if once := cleanSequence(long); once == "" || cleanSequence(once) == "" {
		t.Error("a diagram accepted once was refused the second time")
	}
}
