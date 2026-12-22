package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// What a learning stands on: backticked names, files and routes; code fragments are no anchor; short or common names
// are weak; the files of the findings that taught it only help.
func TestRetireAnchors(t *testing.T) {
	it := parseLearnings("- Use `parseFoo()` from `internal/db/store.go`, never `fmt.Sprintf(\"%s\", x)`; `POST /v1/signup` and `/v1/users/:id` are public; `id`, `data` and `Store.Save` too. <!-- from x fp=aaaaaaaaaaaa -->\n").items[0]
	got := map[string]string{}
	for _, a := range retireAnchorsOf(it, map[string][]string{"aaaaaaaaaaaa": {"api/h.go"}}) {
		got[a.Name] = fmt.Sprintf("%s weak=%v from=%s", a.Kind, a.Weak, a.From)
	}
	want := map[string]string{
		"parseFoo": "name weak=false from=", "internal/db/store.go": "path weak=false from=", "POST /v1/signup": "route weak=false from=",
		"/v1/users/:id": "route weak=false from=", "id": "name weak=true from=", "data": "name weak=true from=", "Store.Save": "name weak=false from=",
		"api/h.go": "path weak=false from=decision",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("anchors:\n%v\nwant\n%v", got, want)
	}
	for as, want := range map[string][]retireAnchor{
		"grounded": {{Kind: "name", Found: true}, {Kind: "name", Weak: true}},
		"partial":  {{Kind: "name", Found: true}, {Kind: "name", Gone: true}},
		"missing":  {{Kind: "name", Gone: true}, {Kind: "path", From: "decision", Found: true}, {Kind: "name", Weak: true, Found: true}},
		"unknown":  {{Kind: "name"}},
		"general":  {{Kind: "name", Weak: true, Found: true}},
		"general ": nil,
	} {
		if got := retireStatus(want); got != strings.TrimSpace(as) {
			t.Errorf("%s: got %s", as, got)
		}
	}
	if retireStatus([]retireAnchor{{Kind: "path", From: "decision", Found: true}}) != "grounded" {
		t.Error("a learning standing only on the file it was taught on, still there, isn't grounded")
	}
}

// retireFixture is a git repository with a hand-made code graph for acme/api, and the checkout dreaming reads.
type retireFixture struct {
	t    *testing.T
	dir  string
	head string
}

func newRetireFixture(t *testing.T) *retireFixture {
	f := &retireFixture{t: t, dir: t.TempDir()}
	f.git("init", "-q", "-b", "main")
	old := dreamTree
	t.Cleanup(func() { dreamTree = old })
	dreamTree = func(o, n string) (string, string, error) { return f.dir, f.head, nil }
	return f
}

func (f *retireFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@localhost", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = f.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes files ("" deletes one), commits, and builds the graph of the new head: every file, and each
// `func name` as a symbol.
func (f *retireFixture) commit(files map[string]string) string {
	f.t.Helper()
	for p, body := range files {
		full := filepath.Join(f.dir, p)
		if body == "" {
			os.Remove(full)
			continue
		}
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "change")
	f.head = f.git("rev-parse", "HEAD")
	f.index(false)
	return f.head
}

var retireFuncRe = regexp.MustCompile(`^func (\w+)`)

func (f *retireFixture) index(partial bool) {
	f.t.Helper()
	for _, q := range []string{`DELETE FROM code_files WHERE repo = 'acme/api'`, `DELETE FROM code_symbols WHERE repo = 'acme/api'`, `DELETE FROM graph_state WHERE repo = 'acme/api'`} {
		if err := dbExec(q); err != nil {
			f.t.Fatal(err)
		}
	}
	for _, l := range strings.Split(f.git("ls-tree", "-r", f.head), "\n") {
		meta, p, _ := strings.Cut(l, "\t")
		blob := strings.Fields(meta)[2]
		dbExec(`INSERT INTO code_files (repo, path, lang, sha) VALUES ('acme/api', $1, 'go', $2)`, p, blob)
		for i, line := range strings.Split(f.git("show", f.head+":"+p), "\n") {
			if m := retireFuncRe.FindStringSubmatch(line); m != nil {
				dbExec(`INSERT INTO code_symbols (repo, id, path, name, kind, exported, line, end_line) VALUES ('acme/api', $1, $2, $3, 'func', false, $4, $4)`,
					p+"#"+m[1], p, m[1], i+1)
			}
		}
	}
	if err := dbExec(`INSERT INTO graph_state (repo, head, built_at, partial) VALUES ('acme/api', $1, now(), $2)`, f.head, partial); err != nil {
		f.t.Fatal(err)
	}
}

const retireRules = `# acme/api rules

- Errors from ` + "`parseFoo`" + ` are already wrapped; don't ask to wrap them again. <!-- from https://github.com/acme/api/pull/1 at=2000-01-01T00:00:00Z origin=merged -->
- ` + "`legacyThing`" + ` returns early on empty input; callers check it. <!-- from https://github.com/acme/api/pull/2 at=2000-01-01T00:00:00Z origin=merged -->
- Don't flag retries in ` + "`legacyThing`" + `. <!-- from https://github.com/acme/api/pull/3 at=2000-01-01T00:00:00Z -->
- ` + "`parseFoo`" + ` returns nil maps by design.
- ` + "`legacyThing`" + ` escapes its input before logging. <!-- from https://github.com/acme/api/pull/4 at=2000-01-01T00:00:00Z cat=security origin=merged -->
- Prefer small functions.
- ` + "`useEffect`" + ` cleanup is handled by ` + "`withCleanupHook`" + `. <!-- from https://github.com/acme/api/pull/5 at=2000-01-01T00:00:00Z origin=dream -->
- ` + "`keepMe`" + ` may look unused; it is called by reflection. <!-- from https://github.com/acme/api/pull/6 at=2000-01-01T00:00:00Z origin=merged -->
- ` + "`stableHelper`" + ` is safe to call twice. <!-- from https://github.com/acme/api/pull/7 at=2000-01-01T00:00:00Z origin=merged -->
`

// noModel fails the test if anything calls a model.
func retireNoModel(t *testing.T) {
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(context.Context, ModelRun, any) error { t.Error("a model was called"); return errors.New("no") }
}

func retireRuleOf(t *testing.T, text string) *retireRule {
	t.Helper()
	for _, it := range parseLearnings(retireRules).items {
		if strings.Contains(it.Text, text) {
			if r := loadRetireGround("acme/api").Rules[sha(it.Text)]; r != nil {
				return r
			}
		}
	}
	t.Fatalf("no grounding for %q", text)
	return nil
}

// retireStart: the rules, the first commit, and a first night that found everything that exists.
func retireStart(t *testing.T) (*retireFixture, string) {
	hookEnv(t)
	if err := putRules("acme", "api", retireRules); err != nil {
		t.Fatal(err)
	}
	f := newRetireFixture(t)
	c1 := f.commit(map[string]string{
		"a.go":           "package a\n\nfunc parseFoo() {}\n\nfunc keepMe() {}\n",
		"legacy/old.go":  "package legacy\n\nfunc legacyThing() {}\n",
		"util/stable.go": "package util\n\nfunc stableHelper() {}\n",
	})
	return f, c1
}

func retireNight(t *testing.T, night string) *dreamCtx {
	t.Helper()
	dc := newDreamCtx("acme", "api", dreamPasses["retire"], dreamRun{Trigger: "nightly", Night: night})
	if err := dreamPasses["retire"].Run(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	return dc
}

// The whole life of an outdated learning: found, then gone on a merge (a person's learnings asked about at once,
// prism's own only noted), counted night by night at different heads, repointed after a rename, and retired once
// missing for the nights set, with the commit that removed it; every model claim checked by Go.
func TestRetireLifecycle(t *testing.T) {
	f, _ := retireStart(t)
	retireNoModel(t)
	dc := retireNight(t, "2026-06-01")
	g := loadRetireGround("acme/api")
	if !g.Fresh || g.Head != f.head || !g.Seen["name:parseFoo"] || !g.Seen["name:legacyThing"] {
		t.Fatalf("first night: %+v", g)
	}
	if c := dc.Section.Counts; c["grounded"] != 7 || c["unknown"] != 1 || c["general"] != 1 || c["learnings"] != 9 || len(dc.Queued()) != 0 {
		t.Fatalf("first night counts: %v, queued %v", c, dc.Queued())
	}
	if r := retireRuleOf(t, "useEffect"); r.Status != "unknown" || !r.Anchors[0].Looked {
		t.Fatalf("a name never found: %+v", r)
	}

	// a rename, then a deletion, land on main
	c2 := f.commit(map[string]string{"a.go": "package a\n\nfunc parseBar() {}\n\nfunc keepMe() {}\n"})
	c3 := f.commit(map[string]string{"legacy/old.go": ""})
	dc = newDreamCtx("acme", "api", dreamPasses["retire"], dreamRun{Trigger: "merge", By: "merge of #9"})
	dc.goOnly = true
	if err := dreamPasses["retire"].OnMerge(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dc.Section.Summary, "(7 looked up again") {
		t.Fatalf("on merge, only what the merge could change is looked up again: %s", dc.Section.Summary)
	}
	a1 := retireRuleOf(t, "Errors from `parseFoo`")
	if a1.Status != "missing" || len(a1.Renames) != 1 || a1.Renames[0].To != "parseBar" || a1.Renames[0].Where != "a.go:3" || a1.Renames[0].Commit != c2 || a1.NightsMissing != 0 || a1.MissingSince == "" {
		t.Fatalf("renamed: %+v", a1)
	}
	a2 := retireRuleOf(t, "returns early")
	if a2.Status != "missing" || len(a2.Removed) != 1 || a2.Removed[0].Commit != c3 || len(a2.Renames) != 0 {
		t.Fatalf("deleted: %+v", a2)
	}
	if r := retireRuleOf(t, "keepMe"); r.Status != "grounded" {
		t.Fatalf("keepMe: %+v", r)
	}
	q := dc.Queued()["acme/api"]
	got := map[string]string{}
	for _, c := range q {
		got[c.Op+" "+c.Old] = c.Text
		if !strings.HasPrefix(c.Key, "retire:") || len(c.Proof) == 0 || c.Why == "" {
			t.Errorf("proposal without key, proof or reason: %+v", c)
		}
	}
	if len(q) != 3 || got["edit `parseFoo` returns nil maps by design."] != "`parseBar` returns nil maps by design." ||
		!strings.Contains(fmt.Sprint(got), "remove Don't flag retries") || !strings.Contains(fmt.Sprint(got), "remove `legacyThing` escapes") {
		t.Fatalf("asked at once about a person's and a security learning, never prism's own: %v", got)
	}
	if strings.Contains(rulesOf("acme", "api"), "parseBar") {
		t.Fatal("a merge changed a learning")
	}
	dc.props.post()

	// night 2, at the merge's head: one night counted; the rename goes to the model, the asked ones aren't asked again
	old := runModel
	t.Cleanup(func() { runModel = old })
	calls := 0
	var prompt string
	reply := `{"summary":"Repointed one.","operations":[
		{"op":"REPOINT","id":"R1","from":"parseFoo","to":"parseBar","text":"Errors from ` + "`parseBar`" + ` are already wrapped; don't ask to wrap them again.","path":"a.go","line":3,"quote":"func parseBar()","reason":"renamed in the same hunk"},
		{"op":"STALE","id":"R1","commit":"` + c3 + `","reason":"twice"},
		{"op":"KEEP","id":"R9","reason":"no such"}]}`
	runModel = func(_ context.Context, r ModelRun, out any) error {
		calls++
		prompt = r.Prompt
		r.Stats.CostUSD = 0.05
		return json.Unmarshal([]byte(reply), out)
	}
	dc = retireNight(t, "2026-06-02")
	if calls != 1 || !strings.Contains(prompt, "parseBar") || strings.Contains(prompt, "returns early") {
		t.Fatalf("model calls %d; only prism's renamed learning goes to it (not one missing for 1 night): %s", calls, prompt)
	}
	if a2 := retireRuleOf(t, "returns early"); a2.NightsMissing != 1 || a2.NightHead != c3 {
		t.Fatalf("night counted: %+v", a2)
	}
	rules := rulesOf("acme", "api")
	if !strings.Contains(rules, "Errors from `parseBar` are already wrapped") || !strings.Contains(rules, "origin=merged") || strings.Contains(rules, "Errors from `parseFoo`") ||
		!strings.Contains(rules, "`parseFoo` returns nil maps") {
		t.Fatalf("repointed prism's own learning only:\n%s", rules)
	}
	if dc.Section.Counts["repointed"] != 1 || dc.Section.Counts["asked before"] != 3 || len(dc.Queued()) != 0 || len(dc.Section.Refused) != 2 || dc.Section.CostUSD != 0.05 {
		t.Fatalf("night 2: %+v", dc.Section)
	}
	// the same night again (same head): no second night
	runModel = func(context.Context, ModelRun, any) error { t.Error("nothing to judge"); return nil }
	retireNight(t, "2026-06-02")
	if a2 := retireRuleOf(t, "returns early"); a2.NightsMissing != 1 {
		t.Fatalf("a night counted twice at one head: %+v", a2)
	}

	// an unrelated merge moves the head: night 3 is the second night, so STALE may pass, with the commit Go found
	f.commit(map[string]string{"util/other.go": "package util\n\nfunc otherHelper() {}\n"})
	reply = `{"summary":"Retired one.","operations":[{"op":"STALE","id":"R1","commit":"` + shortSHA(c3) + `","reason":"legacy package deleted"}]}`
	runModel = func(_ context.Context, r ModelRun, out any) error { return json.Unmarshal([]byte(reply), out) }
	dc = retireNight(t, "2026-06-03")
	rules = rulesOf("acme", "api")
	if strings.Contains(rules, "returns early") || !strings.Contains(rules, "Don't flag retries in `legacyThing`") || !strings.Contains(rules, "escapes its input") {
		t.Fatalf("retired prism's own learning only:\n%s", rules)
	}
	if dc.Section.Counts["retired"] != 1 {
		t.Fatalf("night 3: %+v", dc.Section)
	}
	arch, _ := repoDoc("acme/api", "archive")
	var versions int
	dbScan(`SELECT count(*) FROM rule_versions WHERE repo = 'acme/api' AND note = 'Dreaming: Retire outdated learnings'`, nil, &versions)
	if !strings.Contains(arch, "returns early") || !strings.Contains(arch, shortSHA(c3)) || versions != 2 {
		t.Fatalf("archive and versions (%d):\n%s", versions, arch)
	}
}

// Go refuses what the model says unless its own facts back it: STALE needs Go's "missing", a complete graph, the
// nights, and a commit Go found removing it that is on main; REPOINT needs a rename Go found and a citation that holds.
func TestRetireJudgeRefuses(t *testing.T) {
	f, c1 := retireStart(t)
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(_ context.Context, r ModelRun, out any) error {
		return json.Unmarshal([]byte(`{"summary":"","operations":[]}`), out)
	}
	retireNight(t, "2026-06-01")
	c2 := f.commit(map[string]string{"a.go": "package a\n\nfunc parseBar() {}\n\nfunc keepMe() {}\n"})
	c3 := f.commit(map[string]string{"legacy/old.go": ""})
	dc := retireNight(t, "2026-06-02")
	a1, a2 := retireRuleOf(t, "Errors from `parseFoo`"), retireRuleOf(t, "returns early")
	a2.NightsMissing = 5
	good := retireOp{Op: "REPOINT", From: "parseFoo", To: "parseBar", Text: "Errors from `parseBar` are already wrapped; don't ask to wrap them again.", Path: "a.go", Line: 3, Quote: "func parseBar()"}
	ctx := context.Background()
	if c, why := retireJudge(ctx, dc, f.dir, f.head, a1, good); c == nil || c.Op != "edit" {
		t.Fatalf("a good repoint refused: %s", why)
	}
	if c, why := retireJudge(ctx, dc, f.dir, f.head, a2, retireOp{Op: "STALE", Commit: c3}); c == nil || c.Op != "remove" {
		t.Fatalf("a good stale refused: %s", why)
	}
	bad := func(o retireOp, r *retireRule, want string) {
		t.Helper()
		if c, why := retireJudge(ctx, dc, f.dir, f.head, r, o); c != nil || !strings.Contains(why, want) {
			t.Errorf("%+v: %v %q, want %q", o, c, why, want)
		}
	}
	with := func(edit func(*retireOp)) retireOp { o := good; edit(&o); return o }
	bad(with(func(o *retireOp) { o.To = "keepMe" }), a1, "isn't a rename prism found")
	bad(with(func(o *retireOp) { o.Line = 5 }), a1, "doesn't say")
	bad(with(func(o *retireOp) { o.Path = "../../etc/passwd" }), a1, "not a file")
	bad(with(func(o *retireOp) { o.Path = "b.go" }), a1, "isn't on the main branch")
	bad(with(func(o *retireOp) { o.Quote = "func keepMe()"; o.Line = 5 }), a1, "doesn't show")
	bad(with(func(o *retireOp) { o.Text = "Errors from `parseBar` and `parseFoo` are wrapped." }), a1, "still names")
	bad(with(func(o *retireOp) { o.Text = "Errors from parseBar are wrapped." }), a1, "doesn't name")
	bad(retireOp{Op: "STALE", Commit: c1}, a2, "isn't one prism found")
	bad(retireOp{Op: "STALE", Commit: "deadbeef"}, a2, "doesn't exist")
	bad(retireOp{Op: "STALE", Commit: "HEAD~1"}, a2, "no commit")
	bad(retireOp{Op: "STALE", Commit: c3}, a1, "missing 1 of the 2 nights")
	bad(retireOp{Op: "STALE", Commit: c3}, retireRuleOf(t, "keepMe"), "still finds")
	bad(retireOp{Op: "DELETE"}, a2, "unknown operation")
	// a removing commit that isn't on main (a branch of its own)
	f.git("checkout", "-q", "-b", "side", c2)
	side := f.commit(map[string]string{"legacy/old.go": "", "side.go": "package a\n"})
	f.git("checkout", "-q", "main")
	f.head = c3
	a2.Removed = append(a2.Removed, retireRemoved{Name: "legacyThing", Commit: side})
	bad(retireOp{Op: "STALE", Commit: side}, a2, "isn't on the main branch")
	dc.Graph.Fresh = false
	bad(retireOp{Op: "STALE", Commit: c3}, a2, "isn't complete")
}

// A partial graph, a failed one or a refused checkout: every learning is unknown, nothing is asked or retired, and
// no model runs.
func TestRetireUnknownNight(t *testing.T) {
	f, _ := retireStart(t)
	retireNoModel(t)
	retireNight(t, "2026-06-01")
	f.commit(map[string]string{"legacy/old.go": ""})
	f.index(true)
	dc := retireNight(t, "2026-06-02")
	if dc.Section.Counts["unknown"] != 9 || len(dc.Queued()) != 0 || !strings.Contains(dc.Section.Summary, "left files out") {
		t.Fatalf("partial graph: %+v", dc.Section)
	}
	g := loadRetireGround("acme/api")
	if g.Fresh || g.Head == f.head || retireRuleOf(t, "returns early").NightsMissing != 0 {
		t.Fatalf("an unknown night moved the head or counted a night: %+v", g)
	}
	f.index(false)
	dreamTree = func(o, n string) (string, string, error) { return "", "", errors.New("too large to read: 9 GB") }
	dc = retireNight(t, "2026-06-03")
	if dc.Section.Counts["unknown"] != 9 || len(dc.Queued()) != 0 || !strings.Contains(dc.Section.Summary, "too large") {
		t.Fatalf("refused checkout: %+v", dc.Section)
	}
}

// The money cap stops the model part before it starts: what Go found is saved, the pass isn't marked, the
// repository goes first next night. A dry run saves nothing.
func TestRetireMoneyAndDry(t *testing.T) {
	f, _ := retireStart(t)
	retireNoModel(t)
	dc := newDreamCtx("acme", "api", dreamPasses["retire"], dreamRun{Trigger: "admin", Dry: true})
	if err := dreamPasses["retire"].Run(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	if s, _ := repoDoc("acme/api", "dream_ground"); s != "" || dc.Section.Counts["grounded"] != 7 {
		t.Fatalf("a dry run saved: %s %+v", s, dc.Section)
	}
	retireNight(t, "2026-06-01")
	f.commit(map[string]string{"a.go": "package a\n\nfunc parseBar() {}\n\nfunc keepMe() {}\n"})
	updateSettings(func(s *Settings) { s.Dream.RepoBudgetUSD = 0.001 })
	res := runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["retire"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-02"})
	sec := loadDreamLast("acme/api").Sections["retire"]
	st := loadDreamState()
	if res.ran != 1 || sec == nil || !strings.Contains(sec.Carried, "carries over") || st.Seen["acme/api#retire"] != "" || len(st.Carry) != 1 {
		t.Fatalf("money stop: %+v %+v", sec, st)
	}
	if r := retireRuleOf(t, "Errors from `parseFoo`"); r.Status != "missing" || len(r.Renames) != 1 {
		t.Fatalf("Go's grounding wasn't saved before the money stop: %+v", r)
	}
	// the human learning about the rename was asked about anyway, and is in the learnings chat
	var asked bool
	for _, m := range loadLearnChat("acme", "api") {
		if m.Proposal != nil && strings.Contains(fmt.Sprint(m.Proposal.Changes), "`parseBar` returns nil maps") {
			asked = true
		}
	}
	if !asked {
		t.Fatal("a person's learning wasn't asked about")
	}
}
