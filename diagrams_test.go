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
	if strings.Contains(got, ";") || strings.Contains(got, "<b>") || !strings.Contains(got, "A->>+DB:") || !strings.Contains(got, "Note over A,DB: changed: checks rowCount") {
		t.Fatalf("cleaned:\n%s", got)
	}
	for name, bad := range map[string]string{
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
	for _, want := range []string{"flowchart LR", ":::modified", ":::removed", "subgraph", "n0 -->|writes| n1", "n0 -.-> n2", "classDef added"} {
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
