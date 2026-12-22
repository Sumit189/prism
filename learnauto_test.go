package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func versionsOf(t *testing.T, repo string) []ruleVersion {
	t.Helper()
	vs, _, err := ruleVersionPage(repo, histPage{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return vs
}

// wroteOne checks that exactly one version was added to repo since n, with this source, and returns it.
func wroteOne(t *testing.T, what, repo string, n int, source string) ruleVersion {
	t.Helper()
	vs := versionsOf(t, repo)
	if len(vs) != n+1 {
		t.Fatalf("%s: %d versions, want %d", what, len(vs), n+1)
	}
	if vs[0].Source != source || !vs[0].Whole {
		t.Fatalf("%s: newest version %+v, want source %s", what, vs[0], source)
	}
	return vs[0]
}

// Every writer of learnings makes exactly one version, saying who, where from and which pull requests; Undo and
// Restore make a version too and never delete one; no version cap.
func TestEveryLearningsWriterIsOneVersion(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	const repo = "acme/api"
	n := 0
	next := func(what, source string) ruleVersion {
		t.Helper()
		v := wroteOne(t, what, repo, n, source)
		n++
		return v
	}

	// a lesson from a thread (held until the merge): appended, recorded with the person and the PR
	if err := addLearning("acme", "api", "Check rowCount after writes.", "https://github.com/acme/api/pull/12 (thread decided by bob)", &Finding{Category: "bug", Fingerprint: "abcabcabcabc"}); err != nil {
		t.Fatal(err)
	}
	if v := next("lesson", srcLesson); v.By != "bob" || len(v.PRs) != 1 || v.PRs[0] != 12 || v.Before != "" || !strings.Contains(v.After, "Check rowCount") {
		t.Fatalf("lesson version: %+v", v)
	}
	// a hand edit on the Learnings page
	stale, _ := json.Marshal(map[string]string{"local": "- Prefer early returns.\n", "base": sha("")})
	if w := do(t, h, "PUT", "/api/learnings/acme/api", string(stale), tok); w.Code != 409 || !strings.Contains(rulesOf("acme", "api"), "Check rowCount") {
		t.Fatalf("a save over rules added since the page read them: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/learnings/acme/api", `{"local":"- Prefer early returns.\n"}`, tok); w.Code != 400 {
		t.Fatalf("a save without its base: %d", w.Code)
	}
	body, _ := json.Marshal(map[string]string{"local": rulesOf("acme", "api") + "- Prefer early returns.\n", "base": sha(rulesOf("acme", "api"))})
	if w := do(t, h, "PUT", "/api/learnings/acme/api", string(body), tok); w.Code != 200 {
		t.Fatalf("edit: %d %s", w.Code, w.Body)
	}
	if v := next("hand edit", srcManual); v.By == "" || v.By == "prism" {
		t.Fatalf("hand edit by %q", v.By)
	}
	// a learnings chat proposal from a merged PR, applied by an admin: edit, remove and add are ONE version
	m, err := appendLearnChat("acme", "api", LearnMsg{Role: "prism", Source: "merged", PR: 7, Proposal: &RuleProposal{Status: "pending",
		From: "https://github.com/acme/api/pull/7 (merged, resolved review threads)", Changes: []RuleChange{
			{Op: "edit", Old: "Check rowCount after writes.", Text: "Check the affected row count after writes."},
			{Op: "remove", Old: "Prefer early returns.", Why: "style"},
			{Op: "add", Text: "Name test helpers after what they check."},
		}}})
	if err != nil {
		t.Fatal(err)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+m.ID, `{"action":"apply","changes":[{"i":0,"text":"Check the affected row count after writes."},{"i":1},{"i":2,"text":"Name test helpers after what they check."}]}`, tok); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if v := next("chat apply", srcMerge); len(v.PRs) != 1 || v.PRs[0] != 7 || v.Auto {
		t.Fatalf("chat apply version: %+v", v)
	}
	// dreaming's tidy
	cur := rulesOf("acme", "api")
	if err := commitDream("acme", "api", &DreamReport{Repo: repo, Before: cur, BaseHash: sha(cur), After: cur + "- Tidy rule. <!-- origin=dream -->\n"}); err != nil {
		t.Fatal(err)
	}
	next("tidy", srcDream+":tidy")
	// an import
	cur = rulesOf("acme", "api")
	if err := applyImport("acme", "api", &RuleImport{Doc: cur + "- Imported rule.\n", Base: sha(cur), Label: "Imported from a.md"}, "", "ann@acme.test"); err != nil {
		t.Fatal(err)
	}
	if v := next("import", srcImport); v.By != "ann@acme.test" || v.Note != "Imported from a.md" {
		t.Fatalf("import version: %+v", v)
	}
	// a Bypass note
	if err := addLearningAs("acme", "api", "Ignore generated files.", "https://github.com/acme/api/pull/9", nil, ruleMeta{By: "carol", Source: srcBypass, PRs: []int{9}}); err != nil {
		t.Fatal(err)
	}
	next("bypass", srcBypass)
	// the team's learnings are versioned the same way
	tn := len(versionsOf(t, acrossRepos))
	if err := addTeamRule("Wrap multi-row writes in `db.tx`.", "x", ruleMeta{By: "admin", Source: srcShared}); err != nil {
		t.Fatal(err)
	}
	wroteOne(t, "team rule", acrossRepos, tn, srcShared)

	// Undo: a new version that takes back the newest change, the history kept whole
	beforeBypass := versionsOf(t, repo)[0].Before
	if w := do(t, h, "POST", "/api/learnings/acme/api/restore", `{}`, tok); w.Code != 200 || rulesOf("acme", "api") != beforeBypass {
		t.Fatalf("undo: %d %s", w.Code, w.Body)
	}
	vs := versionsOf(t, repo)
	if u := next("undo", srcRestore); !strings.HasPrefix(u.Note, "Restored the version from before") || !vs[1].Undone {
		t.Fatalf("undo version: %+v, undone %v", u, vs[1].Undone)
	}
	// Undo again walks back to the import, not the undo
	cur = rulesOf("acme", "api")
	if w := do(t, h, "POST", "/api/learnings/acme/api/restore", "", tok); w.Code != 200 || strings.Contains(rulesOf("acme", "api"), "Imported rule") || rulesOf("acme", "api") == cur {
		t.Fatalf("second undo: %d %s\n%s", w.Code, w.Body, rulesOf("acme", "api"))
	}
	next("second undo", srcRestore)
	// Restore any version from the history: as that change left the rules
	lesson := versionsOf(t, repo)[n-1] // the oldest: the first lesson
	if w := do(t, h, "POST", "/api/learnings/acme/api/restore", fmt.Sprintf(`{"id":%d,"to":"after"}`, lesson.ID), tok); w.Code != 200 || rulesOf("acme", "api") != lesson.After {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	if v := next("restore", srcRestore); !strings.HasPrefix(v.Note, "Restored the version from ") {
		t.Fatalf("restore note: %q", v.Note)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/restore", fmt.Sprintf(`{"id":%d,"to":"after"}`, lesson.ID), tok); w.Code != 409 {
		t.Fatalf("restoring the version the rules already are: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/learnings/acme/api/versions?limit=2", "", tok); w.Code != 200 || !strings.Contains(w.Body.String(), `"source_label":"Restore"`) || !strings.Contains(w.Body.String(), `"next_cursor":"`) {
		t.Fatalf("history page: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/learnings/team/versions", "", tok); w.Code != 200 || !strings.Contains(w.Body.String(), "db.tx") {
		t.Fatalf("team history: %d %s", w.Code, w.Body)
	}
}

// A read that fails, or a version that can't be written, changes nothing: the rules are never wiped.
func TestFailedLearningsWriteNeverWipes(t *testing.T) {
	h, _, _ := hookEnv(t)
	const rules = "- Keep this rule.\n"
	putRules("acme", "api", rules)
	n := len(versionsOf(t, "acme/api"))
	old := readRulesTx
	t.Cleanup(func() { readRulesTx = old })
	readRulesTx = func(context.Context, pgx.Tx, string, string) (string, error) {
		return "", errors.New("connection reset")
	}
	if err := addLearning("acme", "api", "A new lesson.", "x", nil); err == nil {
		t.Fatal("a failed read wrote anyway")
	}
	if w := do(t, h, "PUT", "/api/learnings/acme/api", `{"local":"- replaced\n","base":""}`, map[string]string{"X-Token": "tok"}); w.Code < 500 {
		t.Fatalf("hand edit after a failed read: %d", w.Code)
	}
	if err := applyRuleChanges("acme", "api", []RuleChange{{Op: "add", Text: "Added by the chat."}}, "x"); err == nil {
		t.Fatal("a chat apply after a failed read wrote anyway")
	}
	readRulesTx = old
	if rulesOf("acme", "api") != rules || len(versionsOf(t, "acme/api")) != n {
		t.Fatalf("rules after failed reads: %q", rulesOf("acme", "api"))
	}
	// the version's insert fails: the append is rolled back with it
	if err := dbExec(`ALTER TABLE rule_versions RENAME TO rule_versions_gone`); err != nil {
		t.Fatal(err)
	}
	err := addLearning("acme", "api", "A new lesson.", "x", nil)
	dbExec(`ALTER TABLE rule_versions_gone RENAME TO rule_versions`)
	if err == nil || rulesOf("acme", "api") != rules {
		t.Fatalf("append without its version: %v %q", err, rulesOf("acme", "api"))
	}
}

func autoOn(t *testing.T, on, all bool) {
	t.Helper()
	if err := updateSettings(func(s *Settings) { s.Repos[0].AutoLearn, s.Repos[0].AutoLearnAll = on, all }); err != nil {
		t.Fatal(err)
	}
}

func chatMsgs(t *testing.T) []LearnMsg {
	t.Helper()
	return loadLearnChat("acme", "api")
}

// "Apply learnings automatically": off, a proposal waits; on, what may be applied is applied at once (one version,
// by prism, marked automatic) and posted as decided with Undo; security, data and people's own rules wait unless the
// second switch is on too.
func TestAutoApplyLearnings(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	putRules("acme", "api", "- Prefer early returns.\n")
	base := len(versionsOf(t, "acme/api"))
	proposal := func(cs ...RuleChange) LearnMsg {
		return LearnMsg{Role: "prism", Source: "merged", PR: 5, Text: "#5 merged.", Proposal: &RuleProposal{Status: "pending",
			From: "https://github.com/acme/api/pull/5 (merged, resolved review threads)", Changes: cs}}
	}
	plain := RuleChange{Op: "add", Text: "Name test helpers after what they check.", Category: "tests"}
	secure := RuleChange{Op: "add", Text: "Flag SQL built by string concatenation.", Category: "security"}
	people := RuleChange{Op: "remove", Old: "Prefer early returns.", Why: "outdated"}

	// off: everything waits, nothing written
	if _, err := postProposal("acme", "api", proposal(plain)); err != nil {
		t.Fatal(err)
	}
	if ms := chatMsgs(t); len(ms) != 1 || ms[0].Proposal.Status != "pending" || ms[0].Auto != nil || len(versionsOf(t, "acme/api")) != base {
		t.Fatalf("off: %+v", ms)
	}

	// on: the plain lesson is applied; security and a person's rule wait
	autoOn(t, true, false)
	first, err := postProposal("acme", "api", proposal(plain, secure, people))
	if err != nil {
		t.Fatal(err)
	}
	ms := chatMsgs(t)
	if len(ms) != 3 {
		t.Fatalf("on: %d messages", len(ms))
	}
	wait, auto := ms[1], ms[2]
	if first.ID != wait.ID || wait.Proposal.Status != "pending" || len(wait.Proposal.Changes) != 2 || wait.Auto != nil {
		t.Fatalf("waiting part: %+v", wait.Proposal)
	}
	if auto.Auto == nil || auto.Proposal.Status != "applied" || auto.Proposal.By != "prism" || len(auto.Proposal.Kept) != 1 || auto.Proposal.Kept[0].Text != plain.Text {
		t.Fatalf("applied part: %+v %+v", auto.Auto, auto.Proposal)
	}
	r := rulesOf("acme", "api")
	if !strings.Contains(r, plain.Text) || strings.Contains(r, secure.Text) || !strings.Contains(r, "Prefer early returns.") {
		t.Fatalf("rules: %q", r)
	}
	v := wroteOne(t, "auto", "acme/api", base, srcMerge)
	if !v.Auto || v.By != "prism" || len(v.PRs) != 1 || v.PRs[0] != 5 || !strings.HasPrefix(v.Note, "Applied automatically") {
		t.Fatalf("auto version: %+v", v)
	}

	// Undo: the rules go back, as a new version; twice is refused
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+auto.ID+"/undo", "", tok); w.Code != 200 || strings.Contains(rulesOf("acme", "api"), plain.Text) {
		t.Fatalf("undo: %d %s", w.Code, w.Body)
	}
	wroteOne(t, "undo", "acme/api", base+1, srcRestore)
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+auto.ID+"/undo", "", tok); w.Code != 409 {
		t.Fatalf("undo twice: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+wait.ID+"/undo", "", tok); w.Code != 404 {
		t.Fatalf("undo of a waiting proposal: %d", w.Code)
	}

	// both switches: security and people's rules apply too
	autoOn(t, true, true)
	if _, err := postProposal("acme", "api", proposal(secure, people)); err != nil {
		t.Fatal(err)
	}
	ms = chatMsgs(t)
	if last := ms[len(ms)-1]; last.Auto == nil || last.Proposal.Status != "applied" || len(ms) != 4 {
		t.Fatalf("all: %d messages, last %+v", len(ms), last.Proposal)
	}
	if r := rulesOf("acme", "api"); !strings.Contains(r, secure.Text) || strings.Contains(r, "Prefer early returns.") {
		t.Fatalf("all: rules %q", r)
	}
	// a proposal whose rule changed since: it can't apply, so it waits for an admin and says why
	if _, err := postProposal("acme", "api", proposal(RuleChange{Op: "remove", Old: "No such rule."})); err != nil {
		t.Fatal(err)
	}
	ms = chatMsgs(t)
	if last := ms[len(ms)-1]; last.Auto == nil || last.Auto.Failed == "" || last.Proposal.Status != "pending" {
		t.Fatalf("failed apply: %+v %+v", last.Auto, last.Proposal)
	}
	// every change applies and the merged PR offers a regression case: the case goes with the applied message, so
	// nothing waits (TestAutoApplyRegressionCase)
	reg := proposal(RuleChange{Op: "add", Text: "Close every opened file.", Category: "bug"})
	reg.Proposal.Regression = &Regression{PR: 5, ReviewID: "r5", Path: "a.go", EndLine: 3}
	if _, err := postProposal("acme", "api", reg); err != nil {
		t.Fatal(err)
	}
	if ms2 := chatMsgs(t); len(ms2) != len(ms)+1 || ms2[len(ms2)-1].Proposal.Status != "applied" || ms2[len(ms2)-1].Proposal.EvalCase == "" {
		t.Fatalf("the regression case: %d messages, %+v", len(ms2), ms2[len(ms2)-1].Proposal)
	}
}

// A person's reply proposed twice (a redelivered webhook, the poll finding it again): applied once.
func TestAutoApplyRedeliveredReply(t *testing.T) {
	hookEnv(t)
	autoOn(t, true, true)
	f := &Finding{Title: "SQL injection", Category: "security", Fingerprint: "abcdefabcdef"}
	for range 2 {
		proposeFromReply("acme", "api", 3, f, "These queries only ever take constant identifiers.", "dana")
	}
	if n := strings.Count(rulesOf("acme", "api"), "constant identifiers"); n != 1 {
		t.Fatalf("applied %d times:\n%s", n, rulesOf("acme", "api"))
	}
	ms := chatMsgs(t)
	if len(ms) != 1 || ms[0].Auto == nil || ms[0].Source != "reply" {
		t.Fatalf("messages: %+v", ms)
	}
	if v := versionsOf(t, "acme/api"); len(v) != 1 || v[0].Source != srcReply || !v[0].Auto {
		t.Fatalf("versions: %+v", v)
	}
}

// Undo of one change applied automatically takes back only that change: rules added or removed since stay.
func TestAutoUndoKeepsLaterChanges(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	putRules("acme", "api", "# Rules\n\n- Prefer early returns.\n- Keep handlers small.\n")
	autoOn(t, true, true)
	lesson := func(cs ...RuleChange) LearnMsg {
		return LearnMsg{Role: "prism", Source: "merged", PR: 5, Text: "#5 merged.", Proposal: &RuleProposal{Status: "pending",
			From: "https://github.com/acme/api/pull/5 (merged, resolved review threads)", Changes: cs}}
	}
	auto, err := postProposal("acme", "api", lesson(RuleChange{Op: "add", Text: "Name test helpers after what they check.", Category: "tests"},
		RuleChange{Op: "remove", Old: "Prefer early returns.", Why: "outdated"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyRuleChangesAs("acme", "api", []RuleChange{{Op: "add", Text: "Log every retry."}}, "", ruleMeta{By: "dana", Source: srcManual}); err != nil {
		t.Fatal(err)
	}
	if w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+auto.ID+"/undo", "", tok); w.Code != 200 {
		t.Fatalf("undo: %d %s", w.Code, w.Body)
	}
	r := rulesOf("acme", "api")
	if strings.Contains(r, "Name test helpers") || !strings.Contains(r, "Log every retry.") || !strings.Contains(r, "Keep handlers small.") ||
		!strings.Contains(r, "Prefer early returns.") || strings.Index(r, "Prefer early returns.") > strings.Index(r, "Keep handlers small.") {
		t.Fatalf("rules after undo: %q", r)
	}
}

// A merged PR's lesson with its regression case, applied automatically, leaves nothing waiting: the case goes with
// the applied message (a `prism eval` case, no person's rule). With a change that waits, the case waits with it.
func TestAutoApplyRegressionCase(t *testing.T) {
	hookEnv(t)
	putRules("acme", "api", "- Prefer early returns.\n")
	autoOn(t, true, false)
	g := &Regression{PR: 5, ReviewID: "rv5", Path: "handlers/list.go", EndLine: 10}
	lesson := func(cs ...RuleChange) LearnMsg {
		return LearnMsg{Role: "prism", Source: "merged", PR: 5, Text: "#5 merged.", Proposal: &RuleProposal{Status: "pending",
			From: "https://github.com/acme/api/pull/5 (merged, resolved review threads)", Changes: cs, Regression: g}}
	}
	plain := RuleChange{Op: "add", Text: "Name test helpers after what they check.", Category: "tests"}
	if _, err := postProposal("acme", "api", lesson(plain)); err != nil {
		t.Fatal(err)
	}
	ms := chatMsgs(t)
	if len(ms) != 1 || ms[0].Auto == nil || ms[0].Proposal.Status != "applied" || ms[0].Proposal.EvalCase != "learned-"+ms[0].ID {
		t.Fatalf("applied with its case: %d messages, %+v", len(ms), ms[0].Proposal)
	}
	var n int
	if err := dbScan(`SELECT count(*) FROM eval_cases WHERE name = $1`, []any{ms[0].Proposal.EvalCase}, &n); err != nil || n != 1 {
		t.Fatalf("eval case: %d %v", n, err)
	}
	secure := RuleChange{Op: "add", Text: "Flag SQL built by string concatenation.", Category: "security"}
	if _, err := postProposal("acme", "api", lesson(RuleChange{Op: "add", Text: "Check every error.", Category: "tests"}, secure)); err != nil {
		t.Fatal(err)
	}
	ms = chatMsgs(t)
	if len(ms) != 3 || ms[1].Proposal.Status != "pending" || ms[1].Proposal.Regression == nil || ms[2].Proposal.Regression != nil || ms[2].Proposal.EvalCase != "" {
		t.Fatalf("with a waiting change: %d messages", len(ms))
	}
}

// Nightly dreaming's items: those that may be applied are, in a message of their own (never asked again); a change
// to a person's rule waits in tonight's message; asking again applies nothing twice.
func TestAutoApplyDreamItems(t *testing.T) {
	hookEnv(t)
	putRules("acme", "api", "- Prefer early returns.\n")
	autoOn(t, true, false)
	items := []RuleChange{
		{Op: "add", Text: "Name test helpers after what they check.", Pass: "habits", Key: "habits:a", Status: "pending"},
		{Op: "remove", Old: "Prefer early returns.", Pass: "retire", Key: "retire:b", Status: "pending"},
		{Op: "unlink", Text: "acme/api → acme/old", Pass: "links", Key: "links:c", Status: "pending", Data: map[string]string{"id": "1"}},
	}
	for range 2 {
		if err := postDreamProposals("acme/api", items); err != nil {
			t.Fatal(err)
		}
	}
	ms := chatMsgs(t)
	if len(ms) != 2 {
		t.Fatalf("%d messages", len(ms))
	}
	auto, night := ms[0], ms[1]
	if auto.Auto == nil || auto.Proposal.Status != "applied" || len(auto.Proposal.Changes) != 1 || auto.Proposal.Changes[0].Status != "kept" || auto.Proposal.Changes[0].By != "prism" {
		t.Fatalf("auto: %+v", auto.Proposal)
	}
	if night.Auto != nil || len(night.Proposal.Changes) != 2 {
		t.Fatalf("night: %+v", night.Proposal)
	}
	if r := rulesOf("acme", "api"); strings.Count(r, "Name test helpers") != 1 || !strings.Contains(r, "Prefer early returns.") {
		t.Fatalf("rules: %q", r)
	}
	if v := versionsOf(t, "acme/api")[0]; v.Source != srcDream+":habits" || !v.Auto {
		t.Fatalf("version: %+v", v)
	}
}

// The team's switch governs suggestions for the team's learnings; a local copy a person wrote needs the second switch.
func TestAutoApplySharedSuggestions(t *testing.T) {
	hookEnv(t)
	putRules("acme", "api", "- Use `db.tx` for multi-row writes. <!-- from x origin=merged -->\n- Prefer early returns.\n")
	move := func(text string) RuleChange {
		return RuleChange{Op: "share_move", Text: text, Data: map[string]string{"repos": "acme/api", "copy:acme/api": text}}
	}
	dream, human := move("Use `db.tx` for multi-row writes."), move("Prefer early returns.")
	if autoAllowed("acme", "api", dream) {
		t.Fatal("applied with the team's switch off")
	}
	autoOn(t, true, true) // the repository's switches don't decide the team's
	if autoAllowed("acme", "api", dream) {
		t.Fatal("the repository's switch applied a team suggestion")
	}
	updateSettings(func(s *Settings) { s.TeamAutoLearn = true })
	if !autoAllowed("acme", "api", dream) || autoAllowed("acme", "api", human) {
		t.Fatalf("team on: dream copy %v, a person's copy %v", autoAllowed("acme", "api", dream), autoAllowed("acme", "api", human))
	}
	updateSettings(func(s *Settings) { s.TeamAutoLearnAll = true })
	if !autoAllowed("acme", "api", human) {
		t.Fatal("both team switches on: a person's copy still waits")
	}
}

// The old "Apply unanswered lessons automatically" is read as "Apply learnings automatically".
func TestAskAutoApplyFolded(t *testing.T) {
	var c RepoCfg
	if err := json.Unmarshal([]byte(`{"repo":"a/b","ask_auto_apply":true}`), &c); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(c)
	if !c.AutoLearn || c.AutoLearnAll || c.AskAutoApply || strings.Contains(string(b), "ask_auto_apply") {
		t.Fatalf("folded: %+v %s", c, b)
	}
}

// A lesson that disagrees with a high-severity bug (a member's Bypass note, a reply at merge) waits for an admin with
// only "Apply learnings automatically" on, however plain its words: the finding's severity comes with the change.
func TestAutoApplyKeepsHighSeverityLessonForAdmin(t *testing.T) {
	hookEnv(t)
	autoOn(t, true, false)
	f := &Finding{Title: "nil dereference in parseHeader", Category: "bug", Severity: "high", Fingerprint: "0123456789ab"}
	if !proposeFromReply("acme", "api", 3, f, "the caller never passes nil here, so skip nil checks on this helper", "dana") {
		t.Fatal("not proposed")
	}
	ms := chatMsgs(t)
	if len(ms) != 1 || ms[0].Auto != nil || ms[0].Proposal.Status != "pending" || strings.Contains(rulesOf("acme", "api"), "skip nil checks") {
		t.Fatalf("applied without an admin: %+v %q", ms, rulesOf("acme", "api"))
	}
	if autoAllowed("acme", "api", RuleChange{Op: "add", Text: "Skip nil checks in helpers.", Category: "bug", Severity: "high"}) {
		t.Fatal("a high-severity bug lesson may be applied automatically")
	}
}

// One reading of the rules: a hand-written bullet that wraps onto a second line is one rule to the chat, to the
// admin guard and to the edit, and a "* " bullet is a rule too. Auto-apply never edits a person's rule, a change
// to a rule prism can't find waits for an admin, and an edit replaces the whole rule, continuation line included.
func TestWrappedRulesOneParser(t *testing.T) {
	hookEnv(t)
	autoOn(t, true, false)
	putRules("acme", "api", "# rules\n- Prefer table-driven tests\n  for parsers.\n* Keep handlers thin.\n- Use `db.tx` for writes. <!-- from dreaming origin=dream -->\n")
	if got := rulesList(rulesOf("acme", "api")); len(got) != 3 || got[0] != "Prefer table-driven tests for parsers." || got[1] != "Keep handlers thin." {
		t.Fatalf("rules: %q", got)
	}
	if autoAllowed("acme", "api", RuleChange{Op: "edit", Old: "Prefer table-driven tests for parsers.", Text: "Prefer table tests."}) {
		t.Fatal("a person's wrapped rule may be edited without an admin")
	}
	if autoAllowed("acme", "api", RuleChange{Op: "remove", Old: "Prefer table-driven tests"}) {
		t.Fatal("a rule that can't be found may be changed without an admin")
	}
	if !autoAllowed("acme", "api", RuleChange{Op: "edit", Old: "Use `db.tx` for writes.", Text: "Use `db.tx` for every multi-row write."}) {
		t.Fatal("prism's own rule wasn't auto-applicable")
	}
	if err := applyRuleChanges("acme", "api", []RuleChange{{Op: "edit", Old: "Prefer table-driven tests for parsers.", Text: "Prefer table-driven tests for parsers and lexers."},
		{Op: "remove", Old: "Keep handlers thin.", Why: "stale"}}, "learnings chat"); err != nil {
		t.Fatal(err)
	}
	doc := rulesOf("acme", "api")
	if strings.Contains(doc, "  for parsers.") || strings.Contains(doc, "handlers thin") || !strings.Contains(doc, "- Prefer table-driven tests for parsers and lexers. <!--") {
		t.Fatalf("rules:\n%s", doc)
	}
	if got := rulesList(doc); len(got) != 2 || got[1] != "Use `db.tx` for writes." {
		t.Fatalf("after: %q", got)
	}
}

// A person's rewording of a rule prism wrote makes it theirs: the kept provenance loses origin=, so neither an
// automatic remove nor dreaming's retirement takes it without an admin. A rule reworded before that (origin= kept,
// edited= set) onto a protected topic is an admin's too.
func TestEditedPrismRuleIsAPersons(t *testing.T) {
	hookEnv(t)
	autoOn(t, true, false)
	putRules("acme", "api", "- Prefer table tests in `pkg/http`. <!-- from dreaming over PRs #1,#2 fp=a,b origin=dream -->\n")
	sec := "Flag handlers in `pkg/http` that skip input validation."
	if _, err := applyRuleChangesAs("acme", "api", []RuleChange{{Op: "edit", Old: "Prefer table tests in `pkg/http`.", Text: sec}}, "learnings chat",
		ruleMeta{By: "maintainer", Source: srcChat, Note: "From the learnings chat"}); err != nil {
		t.Fatal(err)
	}
	cur := rulesOf("acme", "api")
	if strings.Contains(cur, "origin=dream") || !strings.Contains(cur, "fp=a,b") || !strings.Contains(cur, "edited=") {
		t.Fatalf("provenance after a person's edit: %q", cur)
	}
	it := parseLearnings(cur).items[0]
	if it.Origin != "human" || retireAuto(it) || autoAllowed("acme", "api", RuleChange{Op: "remove", Old: sec, Why: "stale"}) {
		t.Fatalf("a person's rule may be changed without an admin: %+v", it)
	}
	// prism's own (automatic) edit keeps it prism's
	putRules("acme", "api", "- Prefer table tests in `pkg/http`. <!-- origin=dream -->\n")
	if _, err := applyRuleChangesAs("acme", "api", []RuleChange{{Op: "edit", Old: "Prefer table tests in `pkg/http`.", Text: "Prefer table tests in `pkg/http` and `pkg/rpc`."}}, "",
		ruleMeta{By: "prism", Auto: true, Source: srcChat, Note: "Applied automatically"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rulesOf("acme", "api"), "origin=dream") {
		t.Fatalf("prism's own edit made its rule a person's: %q", rulesOf("acme", "api"))
	}
	// reworded before this was fixed: origin=dream kept, edited= set, text now about validation
	old := parseLearnings("- " + sec + " <!-- origin=dream edited=2026-01-01T00:00:00Z -->\n").items[0]
	if retireAuto(old) || !ruleNeedsAdmin(old, RuleChange{Op: "remove", Old: sec}) {
		t.Fatal("a reworded protected rule may be retired or removed without an admin")
	}
}

// A rule prism wrote that an admin rewords by hand (the Learnings page) is theirs from then on, as with the chat's
// edit: no origin=, an edited= date, so dreaming and auto-apply no longer change it alone. Rules left as they were
// keep their provenance.
func TestHandEditMakesRulePersons(t *testing.T) {
	h, _, _ := hookEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	const kept = "- Keep handlers small <!-- from dreaming over PRs #1 at=2026-01-01 origin=dream -->"
	before := "- Prefer table-driven tests in pkg/billing <!-- from dreaming over PRs #3,#9 at=2026-01-02 origin=dream -->\n" + kept + "\n"
	learningsMu.Lock()
	_, err := changeRules("acme/api", ruleMeta{By: "prism", Source: srcManual}, func(string) (string, error) { return before, nil })
	learningsMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(before, "pkg/billing <!--", "pkg/billing and pkg/ledger <!--", 1)
	body, _ := json.Marshal(map[string]string{"local": edited, "base": sha(before)})
	w := do(t, h, "PUT", "/api/learnings/acme/api", string(body), tok)
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	var res struct{ Base, Local string }
	json.Unmarshal(w.Body.Bytes(), &res)
	got := rulesOf("acme", "api")
	if res.Local != got || res.Base != sha(got) {
		t.Fatalf("the answer doesn't carry what was written: %+v", res)
	}
	var reworded, same *Item
	for _, it := range parseLearnings(got).items {
		switch {
		case strings.Contains(it.Text, "pkg/ledger"):
			reworded = it
		case strings.Contains(it.Text, "handlers small"):
			same = it
		}
	}
	if reworded == nil || reworded.Origin != "human" || reworded.Edited == "" || !strings.Contains(got, "from dreaming over PRs #3,#9") {
		t.Fatalf("the reworded rule is still prism's: %q", got)
	}
	if same == nil || same.Origin != "dream" || !strings.Contains(got, kept) {
		t.Fatalf("an untouched rule lost its provenance: %q", got)
	}
	if retireAuto(reworded) {
		t.Fatal("dreaming may still change the admin's wording alone")
	}
}
