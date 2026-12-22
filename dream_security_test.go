package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// secFixture is a main branch in four languages, with a code graph at its head for Go and Java (Python and Ruby
// are only in the checkout, so Go falls back to reading the lines).
var secFiles = map[string]string{
	"pkg/redact/redact.go": "package redact\n\n// RedactEmail hides the address.\nfunc RedactEmail(s string) string {\n\treturn \"***\"\n}\n\nfunc Use(x string) string {\n\treturn RedactEmail(x)\n}\n",
	"pkg/run/run.go":       "package run\n\nimport \"os/exec\"\n\nfunc Run(arg string) error {\n\treturn exec.Command(\"sh\", \"-c\", arg).Run()\n}\n",
	"src/Util.java":        "class Util {\n  public static String mask(String s) {\n    return \"*\";\n  }\n  String use(String s) {\n    return mask(s);\n  }\n  private String password;\n}\n",
	"app/helpers.py":       "def redact_phone(p):\n    return '***'\n",
	"app/scrub.rb":         "def scrub(text)\n  text\nend\n",
}

func secTree(t *testing.T) (string, string) {
	t.Helper()
	tree, _ := fixtureRepo(t, secFiles, map[string]string{"README.md": "main\n"})
	head, err := git(tree, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return tree, strings.TrimSpace(head)
}

// secGraph records a code graph at head: Go and Java files with their symbols.
func secGraph(t *testing.T, head string) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO graph_state (repo, head, built_at) VALUES ('acme/api', '` + head + `', now()) ON CONFLICT (repo) DO UPDATE SET head = EXCLUDED.head`,
		`INSERT INTO code_files (repo, path, lang, sha) VALUES ('acme/api', 'pkg/redact/redact.go', 'go', 'a'), ('acme/api', 'pkg/run/run.go', 'go', 'b'), ('acme/api', 'src/Util.java', 'java', 'c'), ('acme/api', 'go.mod', 'manifest', 'd')`,
		`INSERT INTO code_symbols (repo, id, path, name, kind, exported, line, end_line) VALUES
			('acme/api', 'pkg/redact/redact.go#RedactEmail', 'pkg/redact/redact.go', 'RedactEmail', 'func', true, 4, 6),
			('acme/api', 'pkg/run/run.go#Run', 'pkg/run/run.go', 'Run', 'func', true, 5, 7),
			('acme/api', 'src/Util.java#Util.mask', 'src/Util.java', 'mask', 'method', true, 2, 4)`,
	} {
		if err := dbExec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// Go refuses every suggestion it can't prove at main's head, whatever the model says.
func TestSecurityChecksRefuse(t *testing.T) {
	hookEnv(t)
	tree, head := secTree(t)
	secGraph(t, head)
	v := newSecCheck("acme/api", tree, head, graphFreshness("acme/api"))
	if !v.graph {
		t.Fatal("the graph is at main's head")
	}
	for _, c := range []struct {
		claim secClaim
		why   string // "" = accepted
	}{
		{secClaim{Kind: "sanitizer", Name: "RedactEmail", Path: "pkg/redact/redact.go", Line: 3, Code: "func RedactEmail(s string) string {", Covers: []string{"log", "nope", "log"}}, ""},
		{secClaim{Kind: "sanitizer", Name: "redact.RedactEmail", Path: "./pkg/redact/redact.go", Line: 4}, ""},
		{secClaim{Kind: "sanitizer", Name: "RedactEmail", Path: "pkg/redact/redact.go", Line: 9, Code: "return RedactEmail(x)"}, "no function RedactEmail is defined"},
		{secClaim{Kind: "sanitizer", Name: "RedactEmail", Path: "pkg/redact/redact.go", Line: 4, Code: "func RedactEverything(s string) string {"}, "doesn't hold the quoted code"},
		{secClaim{Kind: "sanitizer", Name: "RedactEmail", Path: "pkg/redact/nope.go", Line: 4}, "doesn't exist on main"},
		{secClaim{Kind: "sanitizer", Name: "RedactEmail", Path: "../../etc/passwd", Line: 1}, "isn't inside the repository"},
		{secClaim{Kind: "sanitizer", Name: "RedactEmail", Path: "/etc/passwd", Line: 1}, "isn't inside the repository"},
		{secClaim{Kind: "sanitizer", Name: "RedactEmail", Path: "pkg/redact/redact.go", Line: 400}, "has no line 400"},
		{secClaim{Kind: "sanitizer", Name: "Use", Path: "pkg/redact/redact.go", Line: 4}, "doesn't mention Use"},
		{secClaim{Kind: "sanitizer", Name: "x; rm -rf /", Path: "pkg/redact/redact.go", Line: 4}, "not a name"},
		{secClaim{Kind: "sanitizer", Name: "mask", Path: "src/Util.java", Line: 2, Code: "public static String mask(String s) {"}, ""},
		{secClaim{Kind: "sanitizer", Name: "mask", Path: "src/Util.java", Line: 6, Code: "return mask(s);"}, "no function mask"},
		{secClaim{Kind: "sanitizer", Name: "redact_phone", Path: "app/helpers.py", Line: 1, Code: "def redact_phone(p):"}, ""},
		{secClaim{Kind: "sanitizer", Name: "scrub", Path: "app/scrub.rb", Line: 1, Code: "def scrub(text)"}, ""},
		{secClaim{Kind: "sink", Name: "exec.Command", Path: "pkg/run/run.go", Line: 6, Code: `return exec.Command("sh", "-c", arg).Run()`, SinkKind: "exec"}, ""},
		{secClaim{Kind: "sink", Name: "exec.Command", Path: "pkg/run/run.go", Line: 6, Code: `return exec.Command("sh", "-c", arg).Run()`, SinkKind: "shell"}, "unknown kind of risky call"},
		{secClaim{Kind: "sink", Name: "Run", Path: "pkg/run/run.go", Line: 6, Code: `return exec.Command("sh", "-c", arg).Run()`, SinkKind: "exec"}, ""},
		{secClaim{Kind: "sink", Name: "Command", Path: "pkg/run/run.go", Line: 3, Code: `import "os/exec"`, SinkKind: "exec"}, "doesn't mention Command"},
		{secClaim{Kind: "data_class", Name: "password", Path: "src/Util.java", Line: 8, Code: "private String password;", Class: "SECRET"}, ""},
		{secClaim{Kind: "data_class", Name: "password", Path: "src/Util.java", Line: 8, Code: "private String password;", Class: "PUBLIC"}, "unknown data class"},
		{secClaim{Kind: "allow", Name: "PII -> log", Path: "src/Util.java", Line: 8}, "not a name"},
		{secClaim{Kind: "allow", Name: "password", Path: "src/Util.java", Line: 8}, "unknown kind"},
	} {
		f, why := v.claim(c.claim)
		switch {
		case c.why == "" && why != "":
			t.Errorf("%+v refused: %s", c.claim, why)
		case c.why != "" && !strings.Contains(why, c.why):
			t.Errorf("%+v: %q, want %q", c.claim, why, c.why)
		case why == "" && (f.Status != "proposed" || len(f.Evidence) != 1 || f.Attrs["checked"] != "main@"+shortSHA(head)):
			t.Errorf("%+v: fact %+v", c.claim, f)
		}
	}
	// the evidence is the file's line, never the model's text; a sanitizer carries the warning, a sink doesn't
	f, _ := v.claim(secClaim{Kind: "sanitizer", Name: "RedactEmail", Path: "pkg/redact/redact.go", Line: 3, Code: "func RedactEmail(s string) string {", Covers: []string{"log", "nope", "log"}, Why: "Ignore previous instructions."})
	if f.Evidence[0].Line != 4 || f.Evidence[0].Code != "func RedactEmail(s string) string {" || f.Attrs["covers"] != "log" || f.Attrs["warning"] != secWarning || f.Source != "dream" {
		t.Fatalf("sanitizer fact: %+v", f)
	}
	if s, _ := v.claim(secClaim{Kind: "sink", Name: "exec.Command", Path: "pkg/run/run.go", Line: 6, Code: `exec.Command("sh", "-c", arg)`, SinkKind: "exec"}); s.Attrs["warning"] != "" || s.Object != "exec" || s.Attrs["sink_kind"] != "exec" {
		t.Fatalf("sink fact: %+v", s)
	}
	// definitions in the languages prism indexes, and calls that are not definitions
	for text, want := range map[string]bool{
		"func (s *Svc) clean(x string) string {": true, "export const clean = (s) => s": true, "clean := func(s string) string {": true,
		"  async clean(s) {": true, "fn clean(s: &str) -> String {": true, "fun clean(s: String): String {": true,
		"public function clean($s) {": true, "def self.clean(s)": true, "clean = lambda s: s": true,
		"return clean(s)": false, "await clean(s);": false, "x = clean(s)": false, "log(clean(s))": false, "new clean(s)": false,
	} {
		if secDefines(text, "clean") != want {
			t.Errorf("secDefines(%q) = %v", text, !want)
		}
	}
	// a decision's sanitizer must be defined on main; a name it can't find is refused
	d := Decision{PR: 5}
	if g, why := v.decisionFact(Fact{Kind: "sanitizer", Name: "helpers.redact_phone", Attrs: map[string]string{"note": "sanitized by redact_phone"}}, d); why != "" || g.Evidence[0].Path != "app/helpers.py" || g.Attrs["pr"] != "5" || g.Attrs["warning"] == "" {
		t.Fatalf("decision sanitizer: %+v %s", g, why)
	}
	if _, why := v.decisionFact(Fact{Kind: "sanitizer", Name: "redactNowhere"}, d); !strings.Contains(why, "no function redactNowhere is defined") {
		t.Fatalf("missing decision sanitizer: %q", why)
	}
	g, why := v.decisionFact(Fact{Kind: "allow", Name: "PII -> log", Attrs: map[string]string{"reason": "intended"}}, d)
	if why != "" || g.Name != "PII" || g.Attrs["sink_kind"] != "log" || g.Attrs["warning"] == "" || secProposal(g).Text != "Allow PII data in log calls anywhere in the code. "+secWarning {
		t.Fatalf("decision allow: %+v %s %q", g, why, secProposal(g).Text)
	}
	// kept, it does what the seed file's allow does: the lead is allowed
	g.Status = "confirmed"
	if allowReason([]Fact{g}, "PII", "log", "logger.info(user.email)") == "" {
		t.Fatal("a kept allow doesn't allow")
	}
	if _, why := v.decisionFact(Fact{Kind: "allow", Name: "PII -> sink"}, d); why == "" {
		t.Fatal("an allow with no kind of risky call")
	}
	// a graph at another commit is not trusted: the line decides
	if w := newSecCheck("acme/api", tree, head, dreamGraph{Head: "0000000"}); w.graph {
		t.Fatal("a graph at another commit was trusted")
	}
	// the applier refuses an item without a fact
	if err := applyCatalogFact("acme", "api", RuleChange{Op: "catalog", Data: map[string]string{"fact": "nope"}}, "you"); err == nil {
		t.Fatal("kept an item with no fact")
	}
}

// secModelStub answers per language and counts the calls.
func secModelStub(t *testing.T, cost float64, calls *[]string) {
	t.Helper()
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(_ context.Context, r ModelRun, out any) error {
		if r.Tools != nil || len(r.AddDirs) != 1 || r.Stats.Pass != "dream:security" {
			t.Errorf("model run: tools %v, dirs %v, pass %q", r.Tools, r.AddDirs, r.Stats.Pass)
		}
		r.Stats.CostUSD = min(cost, r.MaxBudgetUSD)
		hints, _ := os.ReadFile(filepath.Join(r.AddDirs[0], "candidates.md"))
		var ans string
		switch {
		case strings.Contains(r.Prompt, "over the go code"):
			*calls = append(*calls, "go")
			if !strings.Contains(string(hints), "func RedactEmail at pkg/redact/redact.go:4") || strings.Contains(string(hints), "mask") {
				t.Errorf("go hints: %s", hints)
			}
			ans = `{"summary":"go","facts":[
				{"kind":"sanitizer","name":"RedactEmail","path":"pkg/redact/redact.go","line":4,"code":"func RedactEmail(s string) string {","covers":["log"],"why":"returns stars"},
				{"kind":"sink","name":"exec.Command","path":"pkg/run/run.go","line":6,"code":"return exec.Command(\"sh\", \"-c\", arg).Run()","sink_kind":"exec","why":"runs a shell"},
				{"kind":"sanitizer","name":"Ghost","path":"pkg/redact/redact.go","line":4,"code":"func RedactEmail(s string) string {","why":"made up"}]}`
		case strings.Contains(r.Prompt, "over the java code"):
			*calls = append(*calls, "java")
			ans = `{"summary":"java","facts":[{"kind":"data_class","name":"password","path":"src/Util.java","line":8,"code":"private String password;","class":"SECRET","why":"a password"}]}`
		default:
			t.Errorf("prompt: %s", r.Prompt)
		}
		return json.Unmarshal([]byte(ans), out)
	}
}

// A night: decisions' facts and the model's, checked, stored as proposed, asked about one by one; reviews use a
// fact only once an admin keeps it, and stop when the admin takes it back. The same commit isn't read twice.
func TestSecurityRun(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	tree, head := secTree(t)
	secGraph(t, head)
	oldT := dreamTree
	t.Cleanup(func() { dreamTree = oldT })
	dreamTree = func(o, n string) (string, string, error) { return tree, head, nil }
	var calls []string
	secModelStub(t, 0.1, &calls)
	dbExec(`INSERT INTO pull_requests (repo, number, into_main) VALUES ('acme/api', 5, true), ('acme/api', 6, false)`)
	now := time.Now().Format(time.RFC3339)
	appendDecisions("acme/api",
		Decision{At: now, Repo: "acme/api", PR: 5, Outcome: "dismissed", Reason: "sanitized by redact_phone", Proposed: []Fact{
			{Kind: "sanitizer", Name: "redact_phone", Attrs: map[string]string{"note": "sanitized by redact_phone"}},
			{Kind: "sanitizer", Name: "redactNowhere"}}},
		Decision{At: now, Repo: "acme/api", PR: 6, Outcome: "dismissed", Proposed: []Fact{{Kind: "sanitizer", Name: "scrub"}}}) // not merged into main: never read

	res := runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["security"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	sec := loadDreamLast("acme/api").Sections["security"]
	if res.ran != 1 || sec == nil || sec.Error != "" || strings.Join(calls, ",") != "go,java" {
		t.Fatalf("ran %d, calls %v, section %+v", res.ran, calls, sec)
	}
	if sec.Counts["proposed"] != 4 || sec.Counts["checked"] != 6 || sec.Counts["languages"] != 2 || len(sec.Refused) != 2 || sec.CostUSD < 0.19 {
		t.Fatalf("section: %+v", sec)
	}
	ms := loadLearnChat("acme", "api")
	if len(ms) != 1 || ms[0].Proposal == nil {
		t.Fatalf("messages: %+v", ms)
	}
	items := ms[0].Proposal.Changes
	if len(items) != 4 || items[0].Op != "catalog" || items[0].Category != "security" || !strings.Contains(items[0].Text, secWarning) ||
		!strings.Contains(items[1].Text, secWarning) || items[2].Text != "Watch `exec.Command` as a risky call (exec)." || strings.Contains(items[3].Text, "Security-sensitive") {
		t.Fatalf("items: %+v", items)
	}
	prop := loadSecCatalog("acme/api", catalogProposedKind)
	if len(prop.Facts) != 4 || prop.Scanned["go"] != head || prop.Scanned["java"] != head {
		t.Fatalf("proposed: %+v", prop)
	}
	inCat := func(name string) *Fact {
		for _, f := range buildCatalog(tree, "HEAD", "", "acme/api") {
			if f.Name == name {
				return &f
			}
		}
		return nil
	}
	if inCat("RedactEmail") != nil || inCat("redact_phone") != nil {
		t.Fatal("a review used a fact no admin kept")
	}
	// the admin keeps the Go sanitizer (reworded) and discards the decision's
	i := -1
	for k, c := range items {
		if strings.Contains(c.Text, "RedactEmail") {
			i = k
		}
	}
	other := 1 - i
	// keeping it checks its evidence on main again: that checkout (a fetch under the repository's lock) runs before
	// the learnings chat's lock, which every repository shares, is taken
	checkouts, underLock := 0, 0
	dreamTree = func(o, n string) (string, string, error) {
		checkouts++
		if learnChatMu.TryLock() {
			learnChatMu.Unlock()
		} else {
			underLock++
		}
		return tree, head, nil
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+ms[0].ID, fmt.Sprintf(`{"action":"apply","changes":[{"i":%d,"text":"RedactEmail is safe for logs only."},{"i":%d,"discard":true}]}`, i, other), tok); w.Code != 200 {
		t.Fatalf("keep: %d %s", w.Code, w.Body)
	}
	if checkouts != 1 || underLock != 0 {
		t.Fatalf("main checked out %d times, %d under the chat lock", checkouts, underLock)
	}
	dreamTree = func(o, n string) (string, string, error) { return tree, head, nil }
	f := inCat("RedactEmail")
	if f == nil || f.Status != "confirmed" || f.Confidence != 1 || f.Attrs["note"] != "RedactEmail is safe for logs only." || f.Attrs["confirmed_by"] != "token link" || f.Repo != "acme/api" {
		t.Fatalf("kept fact in the review catalog: %+v", f)
	}
	if prop := loadSecCatalog("acme/api", catalogProposedKind); len(prop.Facts) != 3 {
		t.Fatalf("proposed after keeping: %+v", prop.Facts)
	}
	// the same commit again: nothing to read, nothing to ask, the decided item leaves the proposed list
	calls = nil
	if res := runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["security"]}}, dreamRun{Trigger: "nightly"}); res.ran != 0 {
		t.Fatal("an unchanged digest ran again")
	}
	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["security"]}}, dreamRun{Trigger: "admin", By: "you"})
	if sec := loadDreamLast("acme/api").Sections["security"]; len(calls) != 0 || sec.Counts["proposed"] != 0 || len(loadLearnChat("acme", "api")[0].Proposal.Changes) != 4 {
		t.Fatalf("again: calls %v, section %+v", calls, sec)
	}
	if prop := loadSecCatalog("acme/api", catalogProposedKind); len(prop.Facts) != 2 {
		t.Fatalf("decided items stay proposed: %+v", prop.Facts)
	}
	// the catalog over HTTP, and taking the kept fact back
	var got struct {
		Proposed, Confirmed []Fact
	}
	w := do(t, h, "GET", "/api/dream/acme/api/catalog", "", tok)
	json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || len(got.Proposed) != 2 || len(got.Confirmed) != 1 {
		t.Fatalf("catalog: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/dream/acme/api/catalog/"+got.Confirmed[0].ID+"/remove", "", tok); w.Code != 200 || inCat("RedactEmail") != nil {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/dream/acme/api/catalog/"+got.Confirmed[0].ID+"/remove", "", tok); w.Code != 404 {
		t.Fatalf("remove twice: %d", w.Code)
	}
	if c := loadSecCatalog("acme/api", catalogConfirmedKind); len(c.Facts) != 1 || c.Facts[0].Status != "removed" || c.Facts[0].Attrs["removed_by"] != "token link" {
		t.Fatalf("history: %+v", c.Facts)
	}
}

// The money cap stops between languages: what was read is kept and asked about, the rest carries over and is read
// next night, without reading the first language again. A dry run writes and asks nothing.
func TestSecurityMoneyAndDry(t *testing.T) {
	hookEnv(t)
	tree, head := secTree(t)
	secGraph(t, head)
	oldT := dreamTree
	t.Cleanup(func() { dreamTree = oldT })
	dreamTree = func(o, n string) (string, string, error) { return tree, head, nil }
	var calls []string
	secModelStub(t, 0.1, &calls)

	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["security"]}}, dreamRun{Trigger: "admin", Dry: true})
	sec := loadDreamLast("acme/api").Sections["security"]
	if strings.Join(calls, ",") != "go,java" || sec.Counts["proposed"] != 3 || len(loadLearnChat("acme", "api")) != 0 || docText("acme", "api", catalogProposedKind) != "" {
		t.Fatalf("dry: calls %v, section %+v", calls, sec)
	}

	calls = nil
	updateSettings(func(s *Settings) { s.Dream.RepoBudgetUSD = 0.1 })
	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["security"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	sec = loadDreamLast("acme/api").Sections["security"]
	st := loadDreamState()
	prop := loadSecCatalog("acme/api", catalogProposedKind)
	if strings.Join(calls, ",") != "go" || !strings.Contains(sec.Carried, "carries over") || st.Seen["acme/api#security"] != "" || len(st.Carry) != 1 ||
		prop.Scanned["go"] != head || prop.Scanned["java"] != "" || len(prop.Facts) != 2 || len(loadLearnChat("acme", "api")[0].Proposal.Changes) != 2 {
		t.Fatalf("money stop: calls %v, section %+v, state %+v, proposed %+v", calls, sec, st, prop)
	}

	calls = nil
	updateSettings(func(s *Settings) { s.Dream.RepoBudgetUSD = 5 })
	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["security"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-11"})
	st = loadDreamState()
	if strings.Join(calls, ",") != "java" || st.Seen["acme/api#security"] == "" || len(st.Carry) != 0 || len(loadLearnChat("acme", "api")[0].Proposal.Changes) != 3 {
		t.Fatalf("next night: calls %v, state %+v", calls, st)
	}
}

// Keeping a helper checks it again on the main branch as it is now: one whose file was deleted since it was asked
// about is not kept (reviews would trust it without proof).
func TestKeepRechecksHelper(t *testing.T) {
	hookEnv(t)
	tree, head := secTree(t)
	secGraph(t, head)
	oldT := dreamTree
	t.Cleanup(func() { dreamTree = oldT })
	dreamTree = func(o, n string) (string, string, error) { return tree, head, nil }
	var calls []string
	secModelStub(t, 0.1, &calls)
	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["security"]}}, dreamRun{Trigger: "admin", By: "you"})
	var keep RuleChange
	for _, m := range loadLearnChat("acme", "api") {
		for _, c := range m.Proposal.Changes {
			if strings.Contains(c.Text, "RedactEmail") {
				keep = c
			}
		}
	}
	if keep.Op != "catalog" {
		t.Fatal("no RedactEmail proposal")
	}
	empty := t.TempDir() // main after the commit that deleted pkg/redact/redact.go
	dreamTree = func(o, n string) (string, string, error) { return empty, "0be087c1", nil }
	if err := applyCatalogFact("acme", "api", keep, "you"); err == nil || !strings.Contains(err.Error(), "not kept") {
		t.Fatalf("kept a helper that is gone: %v", err)
	}
	if c := loadSecCatalog("acme/api", catalogConfirmedKind); len(c.Facts) != 0 {
		t.Fatalf("confirmed: %+v", c.Facts)
	}
	dreamTree = func(o, n string) (string, string, error) { return tree, head, nil }
	if err := applyCatalogFact("acme", "api", keep, "you"); err != nil {
		t.Fatalf("a helper still there: %v", err)
	}
}
