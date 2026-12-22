package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const (
	shareAPI = "# acme/api\n\n" +
		"- Always wrap multi-row writes in `db.tx`. <!-- from https://github.com/acme/api/pull/3 at=2026-01-01T00:00:00Z origin=merged -->\n" +
		"- Never log `user.email` in request handlers. <!-- from https://github.com/acme/api/pull/4 cat=security at=2026-01-02T00:00:00Z -->\n" +
		"- Don't retry `fetchUser` from the controller layer.\n"
	shareWeb = "- Always wrap multi-row writes in `db.tx`!\n" +
		"- Log `user.email` in request handlers, it helps support.\n" +
		"- Retry `fetchUser` calls twice.\n" +
		"- Prefer table tests in `pkg/http`.\n"
)

// shareEnv: acme/api and acme/web listed, with a repeated learning, a strong contradiction (the same names, most
// words in common) and a weak one; no shared files; the model must not be called unless a test stubs it.
func shareEnv(t *testing.T) http.Handler {
	t.Helper()
	h, _, _ := hookEnv(t)
	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/web"}`, map[string]string{"X-Token": "tok"}); w.Code != 200 {
		t.Fatalf("add repo: %d %s", w.Code, w.Body)
	}
	putRules("acme", "api", shareAPI)
	putRules("acme", "web", shareWeb)
	oldS, oldM := shareSharedFile, runModel
	t.Cleanup(func() { shareSharedFile, runModel = oldS, oldM })
	shareSharedFile = func(string, string) string { return "" }
	runModel = func(context.Context, ModelRun, any) error {
		t.Error("the model was called")
		return errors.New("no model in this test")
	}
	return h
}

func shareRun(t *testing.T, run dreamRun) *dreamCtx {
	t.Helper()
	dc := newDreamCtx("", "", dreamPasses["share"], run)
	f := dreamShareRun
	if run.Trigger == "merge" {
		dc.goOnly = true
		f = dreamShareOnMerge
	}
	if err := f(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	return dc
}

func byOp(cs []RuleChange, op string) []RuleChange {
	var out []RuleChange
	for _, c := range cs {
		if c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

// Go's matching: duplicates need the same names and direction; contradictions need the same anchors and opposite ones.
func TestShareMatching(t *testing.T) {
	e := func(s string) *shareEntry { return newShareEntry("acme/x", "local", &Item{Text: s}) }
	for _, c := range []struct {
		a, b        string
		dup, clash  bool
		strongClash bool
		why         string
	}{
		{"Always wrap writes in `db.tx`.", "always wrap writes in `db.tx`!", true, false, false, "the same words"},
		{"Use `db.tx` for multi-row writes in services.", "Use `db.tx` for multi-row writes in handlers.", true, false, false, "most words, the same names"},
		{"Use `db.tx` for multi-row writes in services.", "Use `db.batch` for multi-row writes in services.", false, false, false, "different names are different subjects"},
		{"Never log `user.email` in handlers.", "Log `user.email` in handlers.", false, true, true, "do and don't"},
		{"Don't retry `fetchUser` from the controller layer.", "Retry `fetchUser` calls twice.", false, true, false, "a name in common, few words"},
		{"Never log tokens.", "Prefer table tests.", false, false, false, "nothing in common"},
	} {
		a, b := e(c.a), e(c.b)
		clash, strong := shareClash(a, b)
		if shareDup(a, b) != c.dup || clash != c.clash || strong != c.strongClash {
			t.Errorf("%s: dup %v clash %v strong %v", c.why, shareDup(a, b), clash, strong)
		}
	}
}

// Go refuses model output that isn't about a pair it asked, answers twice, gives no reason, or names what neither
// learning names.
func TestShareCheckRefusesBadModelOutput(t *testing.T) {
	p := &sharePair{a: newShareEntry("acme/a", "local", &Item{Text: "Never log `user.email`."}), b: newShareEntry("acme/b", "local", &Item{Text: "Log `user.email`."})}
	seen := map[string]bool{"C2": true}
	for _, c := range []struct {
		id       string
		conflict bool
		why      string
		p        *sharePair
		refused  string
	}{
		{"C9", true, "x", nil, "not one of the pairs"},
		{"C2", true, "x", p, "answered twice"},
		{"C1", true, "  ", p, "without a reason"},
		{"C1", true, strings.Repeat("x", 401), p, "longer than"},
		{"C1", true, "They disagree about `session.token`.", p, "`session.token`"},
		{"C1", true, "acme/a forbids logging `user.email`, acme/b asks for it.", p, ""},
		{"C1", false, "", p, ""},
	} {
		if got := shareCheck(c.id, c.conflict, c.why, c.p, seen); (c.refused == "") != (got == "") || !strings.Contains(got, c.refused) {
			t.Errorf("%s %q: %q, want %q", c.id, c.why, got, c.refused)
		}
	}
}

// The night: the repeated learning becomes one move listing both repositories; every candidate goes to the model,
// and only what Go accepts is asked; verdicts are kept, so a second night pays nothing; an item asked is never asked
// again.
func TestShareNightly(t *testing.T) {
	shareEnv(t)
	calls := 0
	runModel = func(_ context.Context, r ModelRun, out any) error {
		calls++
		r.Stats.CostUSD = 0.1
		if r.Tools != nil || !strings.Contains(r.Prompt, "Never log `user.email` in request handlers.") || !strings.Contains(r.Prompt, `"id": "C2"`) {
			t.Errorf("run: tools %v, prompt:\n%s", r.Tools, r.Prompt)
		}
		return json.Unmarshal([]byte(`{"results":[
			{"id":"C1","conflict":true,"why":"acme/api forbids logging `+"`user.email`"+` in handlers, acme/web asks for it."},
			{"id":"C2","conflict":false,"why":""},
			{"id":"C9","conflict":true,"why":"made up"},
			{"id":"C1","conflict":false,"why":""}]}`), out)
	}
	dc := shareRun(t, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	q := dc.Queued()
	moves, conflicts := byOp(q["acme/api"], "share_move"), byOp(q["acme/api"], "share_conflict")
	if len(moves) != 1 || len(conflicts) != 1 || len(q) != 1 {
		t.Fatalf("queued: %+v", q)
	}
	m := moves[0]
	if m.Data["repos"] != "acme/api\nacme/web" || m.Data["copy:acme/web"] != "Always wrap multi-row writes in `db.tx`!" || m.Data["team"] != "" ||
		!strings.Contains(m.Text, "`db.tx`") || !strings.HasPrefix(m.Key, "share:move:") || len(m.Proof) != 2 {
		t.Fatalf("move: %+v", m)
	}
	c := conflicts[0]
	if !strings.Contains(c.Text, "forbids logging") || c.Category != "security" || c.Data["a_repo"] != "acme/api" || c.Data["b_text"] != "Log `user.email` in request handlers, it helps support." {
		t.Fatalf("conflict: %+v", c)
	}
	s := dc.Section
	if calls != 1 || s.CostUSD != 0.1 || s.Counts["not conflicts"] != 1 || s.Counts["repeated"] != 1 || s.Counts["repos"] != 2 || len(s.Refused) != 2 {
		t.Fatalf("section: calls %d %+v", calls, s)
	}
	var kept map[string]shareVerdict
	if !getRepoJSON(acrossRepos, "dream_share", &kept) || len(kept) != 2 {
		t.Fatalf("verdicts: %+v", kept)
	}
	// verdicts kept: a second night asks the same, without the model
	dc = shareRun(t, dreamRun{Trigger: "nightly"})
	if calls != 1 || len(dc.Queued()["acme/api"]) != 2 {
		t.Fatalf("second night: calls %d, %+v", calls, dc.Queued())
	}
	dc.props.post()
	msgs := loadLearnChat("acme", "api")
	if len(msgs) != 1 || msgs[0].Proposal == nil || len(msgs[0].Proposal.Changes) != 2 || !msgs[0].Proposal.PerItem {
		t.Fatalf("chat: %+v", msgs)
	}
	// asked once: never again, in any repository's chat
	dc = shareRun(t, dreamRun{Trigger: "nightly"})
	if len(dc.Queued()) != 0 || dc.Section.Counts["already asked"] != 2 {
		t.Fatalf("third night: %+v %+v", dc.Queued(), dc.Section.Counts)
	}
	// nothing changed in anyone's rules
	if rulesOf("acme", "api") != shareAPI || rulesOf("acme", "web") != shareWeb {
		t.Fatal("rules changed without an admin")
	}
}

// Money: once tonight's budget is spent the model isn't called, the moves Go found are still asked, the pass carries
// over (the run across repositories goes first next night), and nothing is marked.
func TestShareMoneyCap(t *testing.T) {
	shareEnv(t)
	addDreamSpend(getSettings().Dream.NightBudget())
	res := runDreamPasses("", "", []dreamStep{{p: dreamPasses["share"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	s := loadDreamLast(acrossRepos).Sections["share"]
	if res.ran != 1 || s == nil || !strings.Contains(s.Carried, "budget") || s.Error != "" || len(s.Proposed) != 1 {
		t.Fatalf("section: %+v", s)
	}
	st := loadDreamState()
	if len(st.Carry) != 1 || st.Carry[0] != acrossRepos || st.Seen[markKey(acrossRepos, "share")] != "" {
		t.Fatalf("state: %+v", st)
	}
	if msgs := loadLearnChat("acme", "api"); len(msgs) != 1 || len(msgs[0].Proposal.Changes) != 1 || msgs[0].Proposal.Changes[0].Op != "share_move" {
		t.Fatalf("chat: %+v", msgs)
	}
}

// On merge (Go only): the merged repository's learnings against the others; the strong contradiction is asked in Go's
// words, the weak one waits for the model tonight. A dry run asks nobody and keeps nothing.
func TestShareOnMerge(t *testing.T) {
	shareEnv(t)
	dry := shareRun(t, dreamRun{Trigger: "merge", Merged: "acme/web", By: "merge of #7", Dry: true})
	if len(dry.Queued()) != 0 || len(dry.Section.Proposed) != 2 {
		t.Fatalf("dry: %+v %+v", dry.Queued(), dry.Section)
	}
	dc := shareRun(t, dreamRun{Trigger: "merge", Merged: "acme/web", By: "merge of #7"})
	q := dc.Queued()["acme/web"] // the merged repository holds a copy: asked there
	if len(q) != 2 || len(byOp(q, "share_move")) != 1 || len(byOp(q, "share_conflict")) != 1 || dc.Section.Counts["to check tonight"] != 1 {
		t.Fatalf("queued: %+v %+v", dc.Queued(), dc.Section.Counts)
	}
	if c := byOp(q, "share_conflict")[0]; !strings.Contains(c.Text, "opposite advice") {
		t.Fatalf("conflict: %+v", c)
	}
	dc.props.post()
	// the night finds the same move asked in acme/web's chat: not asked again in acme/api's
	runModel = func(_ context.Context, r ModelRun, out any) error {
		return json.Unmarshal([]byte(`{"results":[{"id":"C1","conflict":false,"why":""}]}`), out)
	}
	night := shareRun(t, dreamRun{Trigger: "nightly"})
	if len(night.Queued()) != 0 || night.Section.Counts["already asked"] != 2 {
		t.Fatalf("night: %+v %+v", night.Queued(), night.Section.Counts)
	}
	// a merge into a repository whose learnings aren't repeated anywhere asks nothing
	putRules("acme", "web", "- Prefer table tests in `pkg/http`.\n")
	if q := shareRun(t, dreamRun{Trigger: "merge", Merged: "acme/web"}).Queued(); len(q) != 0 {
		t.Fatalf("unrelated merge: %+v", q)
	}
}

// Keeping a move: the learning is added to the team's learnings (read by every review), the local copies are removed
// through the versioned path, and both are undoable. A copy that changed since stops it before anything changes.
func TestShareApplyMove(t *testing.T) {
	h := shareEnv(t)
	dc := shareRun(t, dreamRun{Trigger: "merge", Merged: "acme/api"})
	m := byOp(dc.Queued()["acme/api"], "share_move")[0]

	stale := m
	stale.Data = map[string]string{"repos": m.Data["repos"], "copy:acme/api": m.Data["copy:acme/api"], "copy:acme/web": "Always wrap writes in `db.tx`."}
	var ce codeErr
	if err := applyDreamChange("acme", "api", stale, "", "admin@acme.com"); !errors.As(err, &ce) || ce.code != 409 || teamRules() != "" || rulesOf("acme", "api") != shareAPI {
		t.Fatalf("stale copy: %v, team %q", err, teamRules())
	}

	m.Text = "Wrap every multi-row write in `db.tx`." // the admin reworded it
	if err := applyDreamChange("acme", "api", m, "", "admin@acme.com"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(teamRules(), "- Wrap every multi-row write in `db.tx`. <!-- from dreaming-share:acme/api,acme/web at=") || strings.Contains(teamRules(), "admin@acme.com") {
		t.Fatalf("team: %q", teamRules())
	}
	if !strings.Contains(teamLearnings("api"), "Wrap every multi-row write in `db.tx`.") {
		t.Fatal("reviews don't read the team's learnings")
	}
	// a public repository's review reads a moved rule only when every repository it came from is public (GitHub not
	// saying is private: fail closed)
	oldMeta := ghRepoMeta
	t.Cleanup(func() { ghRepoMeta = oldMeta; repoMetas.Delete("acme/api"); repoMetas.Delete("acme/web") })
	for _, tc := range []struct {
		web  error
		priv bool
		want bool
	}{{nil, false, true}, {nil, true, false}, {errors.New("test: no GitHub"), false, false}} {
		repoMetas.Delete("acme/api")
		repoMetas.Delete("acme/web")
		ghRepoMeta = func(o, n string) (repoMeta, error) {
			if n == "web" {
				return repoMeta{Private: tc.priv}, tc.web
			}
			return repoMeta{}, nil
		}
		if got := strings.Contains(teamLearningsAs("sdk", false), "multi-row"); got != tc.want {
			t.Errorf("public review, acme/web private=%v err=%v: read=%v", tc.priv, tc.web, got)
		}
		if !strings.Contains(teamLearningsAs("sdk", true), "multi-row") {
			t.Error("a private repository's review left a team rule out")
		}
	}
	if strings.Contains(rulesOf("acme", "api"), "multi-row") || strings.Contains(rulesOf("acme", "web"), "multi-row") {
		t.Fatalf("local copies stayed:\n%s\n%s", rulesOf("acme", "api"), rulesOf("acme", "web"))
	}
	if !strings.Contains(docText("acme", "web", "archive"), "moved to the team’s shared learnings") {
		t.Fatalf("archive: %q", docText("acme", "web", "archive"))
	}
	// keeping it twice adds nothing twice
	if err := addTeamRule("wrap every multi-row write in `db.tx`", "x", ruleMeta{By: "admin", Source: srcShared}); err != nil || strings.Count(teamRules(), "db.tx") != 1 {
		t.Fatalf("twice: %v %q", err, teamRules())
	}
	// Undo: each repository's own, and the team's
	if _, err := restoreDream("acme", "web", "admin"); err != nil || rulesOf("acme", "web") != shareWeb {
		t.Fatalf("undo web: %v\n%s", err, rulesOf("acme", "web"))
	}
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "POST", "/api/learnings/team/restore", "", tok); w.Code != 200 || teamRules() != "" {
		t.Fatalf("team undo: %d %s, %q", w.Code, w.Body, teamRules())
	}
	if w := do(t, h, "POST", "/api/learnings/team/restore", "", tok); w.Code != 404 {
		t.Fatalf("nothing to undo: %d", w.Code)
	}
}

// A repository's learning already in the team's learnings: keeping removes the local copy and adds nothing.
func TestShareAlreadyInTeam(t *testing.T) {
	shareEnv(t)
	putRepoDoc(acrossRepos, "team_rules", "- Always wrap multi-row writes in `db.tx`.\n")
	dc := shareRun(t, dreamRun{Trigger: "merge", Merged: "acme/api"})
	m := byOp(dc.Queued()["acme/api"], "share_move")[0]
	if m.Data["team"] != "already" || !strings.Contains(m.Proof[len(m.Proof)-1], "team learnings") {
		t.Fatalf("move: %+v", m)
	}
	if err := applyDreamChange("acme", "api", m, "", "admin"); err != nil {
		t.Fatal(err)
	}
	if teamRules() != "- Always wrap multi-row writes in `db.tx`.\n" || strings.Contains(rulesOf("acme", "api"), "multi-row") {
		t.Fatalf("team %q\napi %s", teamRules(), rulesOf("acme", "api"))
	}
}

// Keeping a conflict marks both local learnings (versioned); reviews see conflict="…".
func TestShareApplyConflict(t *testing.T) {
	shareEnv(t)
	oldMeta := ghRepoMeta
	webPrivate := false
	ghRepoMeta = func(o, n string) (repoMeta, error) { return repoMeta{Private: n == "web" && webPrivate}, nil }
	t.Cleanup(func() { ghRepoMeta = oldMeta; repoMetas.Delete("acme/api"); repoMetas.Delete("acme/web") })
	dc := shareRun(t, dreamRun{Trigger: "merge", Merged: "acme/web"})
	c := byOp(dc.Queued()["acme/web"], "share_conflict")[0]
	c.Text = `Decide whether "user.email" may be logged.`
	if err := applyDreamChange("acme", "web", c, "", "admin"); err != nil {
		t.Fatal(err)
	}
	noteOf := func(r string) string {
		for _, it := range parseLearnings(rulesOf("acme", r)).items {
			if strings.Contains(it.Text, "user.email") {
				return it.Note
			}
		}
		return ""
	}
	for _, r := range []string{"api", "web"} {
		if note := noteOf(r); !strings.HasPrefix(note, "Decide whether 'user.email' may be logged. (see acme/") {
			t.Fatalf("%s: %q\n%s", r, note, rulesOf("acme", r))
		}
	}
	if !strings.Contains(rulesOf("acme", "api"), "cat=security at=2026-01-02T00:00:00Z conflict=") {
		t.Fatalf("provenance lost: %s", rulesOf("acme", "api"))
	}
	if _, err := restoreDream("acme", "api", "admin"); err != nil || rulesOf("acme", "api") != shareAPI {
		t.Fatalf("undo: %v", err)
	}
	// the other side is private: the public repository's rules (every review's prompt) get a note naming neither
	// that repository nor its rule; the private one may read about the public one
	restoreDream("acme", "web", "admin")
	webPrivate = true
	repoMetas.Delete("acme/web")
	if err := applyDreamChange("acme", "web", c, "", "admin"); err != nil {
		t.Fatal(err)
	}
	if note := noteOf("api"); strings.Contains(note, "acme/web") || strings.Contains(note, "user.email") || note == "" {
		t.Fatalf("public side's note: %q", note)
	}
	if note := noteOf("web"); !strings.Contains(note, "(see acme/api)") {
		t.Fatalf("private side's note: %q", note)
	}
}

// Shared files count: a learning committed in one repository and kept locally in another is repeated; a group with
// no local copy is only noted.
func TestShareSharedFiles(t *testing.T) {
	shareEnv(t)
	putRules("acme", "web", "- Prefer table tests in `pkg/http`.\n")
	shareSharedFile = func(o, n string) string {
		if n == "web" {
			return "# Shared\n\n- Always wrap multi-row writes in `db.tx`.\n- Treat secrets and personal data in logs, errors, analytics or third-party calls as high severity.\n"
		}
		return ""
	}
	dc := shareRun(t, dreamRun{Trigger: "merge", Merged: "acme/api"})
	m := byOp(dc.Queued()["acme/api"], "share_move")
	if len(m) != 1 || m[0].Data["repos"] != "acme/api" || !strings.Contains(m[0].Why, sharedPath) || !strings.Contains(strings.Join(m[0].Proof, ","), "acme/web ("+sharedPath+")") {
		t.Fatalf("move: %+v", m)
	}
	night := shareRun(t, dreamRun{Trigger: "nightly", Dry: true})
	if night.Section.Counts["repeated in committed files"] != 1 {
		t.Fatalf("night: %+v", night.Section)
	}
	if repoDocExists(acrossRepos, "dream_share") {
		t.Fatal("a dry run kept verdicts")
	}
}

func repoDocExists(repo, kind string) bool { s, _ := repoDoc(repo, kind); return s != "" }

// The digest reads the database alone, and changes with any repository's rules or the team's.
func TestShareDigest(t *testing.T) {
	shareEnv(t)
	dc := newDreamCtx("", "", dreamPasses["share"], dreamRun{Trigger: "nightly"})
	d := dreamShareDigest(dc)
	if d == "" || dreamShareDigest(dc) != d {
		t.Fatal("digest not stable")
	}
	putRules("acme", "web", shareWeb+"- One more.\n")
	d2 := dreamShareDigest(dc)
	putRepoDoc(acrossRepos, "team_rules", "- Team.\n")
	if d2 == d || dreamShareDigest(dc) == d2 {
		t.Fatal("digest missed a change")
	}
}

// Kept in the learnings chat, as an admin does: the move and the conflict apply, each on its own.
func TestShareKeptInChat(t *testing.T) {
	h := shareEnv(t)
	runDreamPasses("", "", []dreamStep{{p: dreamPasses["share"], onMerge: true}}, dreamRun{Trigger: "merge", Merged: "acme/api", By: "merge of #7"})
	msgs := loadLearnChat("acme", "api")
	if len(msgs) != 1 || len(msgs[0].Proposal.Changes) != 2 {
		t.Fatalf("chat: %+v", msgs)
	}
	w := do(t, h, "POST", "/api/learnings/acme/api/chat/"+msgs[0].ID, `{"action":"apply","changes":[{"i":0},{"i":1}]}`, map[string]string{"X-Token": "tok"})
	if w.Code != 200 {
		t.Fatalf("keep: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(teamRules(), "`db.tx`") || strings.Contains(rulesOf("acme", "web"), "multi-row") || !strings.Contains(rulesOf("acme", "web"), "conflict=") {
		t.Fatalf("team %q\nweb %s", teamRules(), rulesOf("acme", "web"))
	}
	if p := loadLearnChat("acme", "api")[0].Proposal; p.Status != "applied" || p.Changes[0].Status != "kept" || p.Changes[1].Status != "kept" {
		t.Fatalf("proposal: %+v", p)
	}
	if s := loadDreamLast(acrossRepos).SinceNight; len(s) != 1 || s[0].Trigger != "merge" || len(s[0].Proposed) != 2 {
		t.Fatalf("report: %+v", s)
	}
}

// A move's team rule names every repository whose learning is in the group, a committed file's too: the kept wording
// may be a private repository's, and a public repository's review must then not read it.
func TestShareMoveNamesCommittedSources(t *testing.T) {
	h := shareEnv(t)
	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/priv"}`, map[string]string{"X-Token": "tok"}); w.Code != 200 {
		t.Fatalf("add repo: %d %s", w.Code, w.Body)
	}
	shareSharedFile = func(_, n string) string {
		if n == "priv" {
			return "- Always wrap multi-row writes in `db.tx`.\n"
		}
		return ""
	}
	dc := shareRun(t, dreamRun{Trigger: "merge", Merged: "acme/api"})
	moves := byOp(dc.Queued()["acme/api"], "share_move")
	if len(moves) != 1 || !strings.Contains(moves[0].Data["sources"], "acme/priv") {
		t.Fatalf("moves: %+v", moves)
	}
	if err := applyDreamChange("acme", "api", moves[0], "", "admin@acme.com"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(teamRules(), "dreaming-share:acme/api,acme/web,acme/priv") {
		t.Fatalf("team: %q", teamRules())
	}
	oldMeta := ghRepoMeta
	t.Cleanup(func() {
		ghRepoMeta = oldMeta
		repoMetas.Delete("acme/api")
		repoMetas.Delete("acme/web")
		repoMetas.Delete("acme/priv")
	})
	ghRepoMeta = func(o, n string) (repoMeta, error) { return repoMeta{Private: n == "priv"}, nil }
	if strings.Contains(teamLearningsAs("sdk", false), "multi-row") {
		t.Fatal("a public repository's review read wording a private repository's committed file may have given")
	}
}

// On a merge only the merged repository's learnings are compared with the rest, and it finds every repeat and
// conflict the full comparison finds that involves that repository.
func TestShareFindFocus(t *testing.T) {
	shareEnv(t)
	putRules("acme", "web", shareWeb+"- Never retry `chargeCard` in jobs.\n")
	full, focus := shareFind(""), shareFind("acme/api")
	key := func(p *sharePair) string { return p.key }
	mine := func(es ...*shareEntry) bool {
		return slices.ContainsFunc(es, func(e *shareEntry) bool { return e.Where == "local" && e.Repo == "acme/api" })
	}
	var want, got []string
	for _, p := range full.pairs {
		if mine(p.a, p.b) {
			want = append(want, key(p))
		}
	}
	for _, p := range focus.pairs {
		got = append(got, key(p))
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) || len(got) == 0 {
		t.Fatalf("conflicts: focus %v, full %v", got, want)
	}
	var wantG, gotG []string
	for _, g := range full.groups {
		if mine(g.entries...) {
			wantG = append(wantG, g.key)
		}
	}
	for _, g := range focus.groups {
		gotG = append(gotG, g.key)
	}
	slices.Sort(wantG)
	slices.Sort(gotG)
	if !slices.Equal(wantG, gotG) || len(gotG) == 0 {
		t.Fatalf("repeats: focus %v, full %v", gotG, wantG)
	}
}
