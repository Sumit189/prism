package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// habitDiff is a diff that adds files: path -> lines.
func habitDiff(files map[string][]string) string {
	var b strings.Builder
	for _, p := range sortedKeys(files) {
		fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", p, p, p, len(files[p]))
		for _, l := range files[p] {
			b.WriteString("+" + l + "\n")
		}
	}
	return b.String()
}

// habitPRFixture stores a pull request merged into the main branch (merged days ago) with prism's review of it and
// its diff; files nil: merged, but prism never reviewed it.
func habitPRFixture(t *testing.T, num int, days float64, files map[string][]string) {
	t.Helper()
	at := time.Now().Add(-time.Duration(days * float64(24*time.Hour)))
	if err := dbExec(`INSERT INTO pull_requests (repo, number, state, merged_at, settled_at, into_main) VALUES ('acme/api', $1, 'merged', $2, $2, true)`, num, at); err != nil {
		t.Fatal(err)
	}
	if files == nil {
		return
	}
	id := fmt.Sprintf("hab-%d", num)
	putReview(t, &Review{ID: id, Status: "done", CreatedAt: at.Format(time.RFC3339), PR: PRInfo{Owner: "acme", Repo: "api", Number: num, Title: fmt.Sprintf("Change %d", num)}})
	if err := dbExec(`INSERT INTO review_files (review_id, name, body) VALUES ($1, 'pr.diff', $2)`, id, []byte(habitDiff(files))); err != nil {
		t.Fatal(err)
	}
}

const (
	habitTxOrders = "return db.tx(ctx, func(tx *sql.Tx) error { return insertOrder(tx, o) })"
	habitTxUsers  = "return db.tx(ctx, func(tx *sql.Tx) error { return insertUser(tx, u) })"
	habitCtx      = "if err := ctx.Err(); err != nil {"
)

// habitTree is the main branch at its head: the two store files still hold the habits; app.go's debug line is gone.
func habitTree(t *testing.T) string {
	dir := t.TempDir()
	for p, body := range map[string]string{
		"store/orders.go": "package store\n\nfunc SaveOrder(ctx context.Context, o Order) error {\n\t" + habitCtx + "\n\t\treturn err\n\t}\n\t" + habitTxOrders + "\n}\n",
		"store/users.go":  "package store\n\nfunc SaveUser(ctx context.Context, u User) error {\n\t" + habitCtx + "\n\t\treturn err\n\t}\n\t" + habitTxUsers + "\n}\n",
		"app.go":          "package main\n",
	} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644)
	}
	old := dreamTree
	t.Cleanup(func() { dreamTree = old })
	dreamTree = func(o, n string) (string, string, error) { return dir, "abc1234def", nil }
	return dir
}

// habitsFixture: #3 merged 10 days ago (before the last run), #7 and #9 since, #5 since but never reviewed, #6
// closed without merging into the main branch.
func habitsFixture(t *testing.T) string {
	hookEnv(t)
	tree := habitTree(t)
	habitPRFixture(t, 3, 10, map[string][]string{"store/orders.go": {"func SaveOrder(ctx context.Context, o Order) error {", "\t" + habitCtx, "\t" + habitTxOrders}})
	habitPRFixture(t, 7, 2, map[string][]string{"store/users.go": {"func SaveUser(ctx context.Context, u User) error {", "\t" + habitCtx, "\t" + habitTxUsers}})
	habitPRFixture(t, 9, 1, map[string][]string{"app.go": {`log.Printf("debug %v", x)`}, "vendor/x/y.go": {"package y // vendored"}, "package-lock.json": {`{"lockfileVersion":3}`}})
	habitPRFixture(t, 5, 1, nil)
	dbExec(`INSERT INTO pull_requests (repo, number, state, closed_at, settled_at, into_main) VALUES ('acme/api', 6, 'closed', now(), now(), false)`)
	putRepoJSON("acme/api", "dream_habits", habitsMark{Since: time.Now().Add(-5 * 24 * time.Hour)})
	return tree
}

// What the model says: two real habits (the security one should come first), and five Go must refuse.
const habitsAnswer = `{"summary":"Two habits.","habits":[
 {"text":"Wrap multi-row writes in ` + "`db.tx`" + `.","category":"reliability","why":"Both stores do it.","examples":[
   {"pr":3,"path":"store/orders.go","line":7,"code":"return db.tx(ctx, func(tx *sql.Tx) error { return insertOrder(tx, o) })"},
   {"pr":7,"path":"./store/users.go","line":99,"code":"return db.tx(ctx, func(tx *sql.Tx) error { return insertUser(tx, u) })"}]},
 {"text":"Check ` + "`ctx.Err()`" + ` before writing.","category":"security","why":"Cancelled requests write nothing.","examples":[
   {"pr":3,"path":"store/orders.go","line":4,"code":"if err := ctx.Err(); err != nil {"},
   {"pr":7,"path":"store/users.go","line":4,"code":"if err := ctx.Err(); err != nil {"}]},
 {"text":"Log with ` + "`log.Printf`" + `.","category":"convention","why":"x","examples":[
   {"pr":9,"path":"app.go","line":1,"code":"log.Printf(\"debug %v\", x)"}]},
 {"text":"Always call ` + "`auditWrite`" + ` after a write.","category":"convention","why":"x","examples":[
   {"pr":3,"path":"store/orders.go","line":7,"code":"return db.tx(ctx, func(tx *sql.Tx) error { return insertOrder(tx, o) })"},
   {"pr":7,"path":"store/users.go","line":7,"code":"return db.tx(ctx, func(tx *sql.Tx) error { return insertUser(tx, u) })"}]},
 {"text":"Writes go through stores.","category":"convention","why":"x","examples":[
   {"pr":42,"path":"store/orders.go","line":7,"code":"return db.tx(ctx, func(tx *sql.Tx) error { return insertOrder(tx, o) })"},
   {"pr":7,"path":"../etc/passwd","line":1,"code":"root:x:0:0:root:/root:/bin/sh"},
   {"pr":7,"path":"store/users.go","line":7,"code":"return db.tx(ctx, func(tx *sql.Tx) error { return insertUser(tx, u) })"}]},
 {"text":"Use the stores for every write.","category":"convention","why":"x","examples":[
   {"pr":3,"path":"store/orders.go","line":7,"code":"}"},
   {"pr":7,"path":"store/users.go","line":3,"code":"func SaveOrder(ctx context.Context, o Order) error {"}]},
 {"text":"keep handlers   small.","category":"convention","why":"already a rule","examples":[]}
]}`

func stubHabitsModel(t *testing.T, answer string, check func(ModelRun)) *int {
	old := runModel
	t.Cleanup(func() { runModel = old })
	calls := 0
	runModel = func(_ context.Context, r ModelRun, out any) error {
		calls++
		if check != nil {
			check(r)
		}
		r.Stats.CostUSD = 0.05
		return json.Unmarshal([]byte(answer), out)
	}
	return &calls
}

// The run reads the merges since the last run (with the earlier ones to compare), from stored diffs only, and proposes
// only what Go checked: two or more merged pull requests whose added lines are still at the head. Nothing is applied.
func TestHabitsRun(t *testing.T) {
	tree := habitsFixture(t)
	putRules("acme", "api", "- Keep handlers small.\n")
	rules := rulesOf("acme", "api")
	calls := stubHabitsModel(t, habitsAnswer, func(r ModelRun) {
		if r.Tools != nil || r.Dir != tree || len(r.AddDirs) != 1 || r.Stats.Pass != "dream:habits" || r.MaxBudgetUSD <= 0 {
			t.Errorf("run: tools %v dir %q add %v pass %q budget %v", r.Tools, r.Dir, r.AddDirs, r.Stats.Pass, r.MaxBudgetUSD)
		}
		newPart := r.Prompt[strings.Index(r.Prompt, "## New pull requests"):strings.Index(r.Prompt, "## Earlier merged")]
		earlier := r.Prompt[strings.Index(r.Prompt, "## Earlier merged"):strings.Index(r.Prompt, "## The repository's rules")]
		if !strings.Contains(newPart, "#7 Change 7") || !strings.Contains(newPart, "#9 ") || strings.Contains(newPart, "#3 ") || strings.Contains(newPart, "#5 ") ||
			!strings.Contains(earlier, "#3 Change 3") || strings.Contains(r.Prompt, "#6 ") || !strings.Contains(r.Prompt, "Keep handlers small.") {
			t.Errorf("prompt:\n%s", r.Prompt)
		}
		names, _ := os.ReadDir(r.AddDirs[0])
		var got []string
		for _, e := range names {
			got = append(got, e.Name())
		}
		nine, _ := os.ReadFile(filepath.Join(r.AddDirs[0], "9.diff"))
		if strings.Join(got, ",") != "3.diff,7.diff,9.diff" || strings.Contains(string(nine), "vendor/") || strings.Contains(string(nine), "package-lock") || !strings.Contains(string(nine), "app.go") {
			t.Errorf("diffs %v; 9.diff:\n%s", got, nine)
		}
	})
	dc := newDreamCtx("acme", "api", dreamPasses["habits"], dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	if err := dreamPasses["habits"].Run(context.Background(), dc); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Fatalf("model calls: %d", *calls)
	}
	q := dc.Queued()["acme/api"]
	if len(q) != 2 || q[0].Category != "security" || q[1].Category != "reliability" {
		t.Fatalf("proposals: %+v", q)
	}
	c := q[1]
	if c.Op != "add" || c.Text != "Wrap multi-row writes in `db.tx`." || c.Key != "habits:rule:"+sha(habitNorm(c.Text)) || c.Pass != "habits" ||
		!slices.Equal(c.Proof, []string{"PR #3", "PR #7", "store/orders.go:7", "store/users.go:7"}) || !strings.Contains(c.Why, "#3, #7") {
		t.Fatalf("proposal: %+v", c)
	}
	if s := dc.Section; len(s.Refused) != 5 || s.Counts["asked"] != 2 || s.Counts["refused"] != 5 || s.Counts["merged"] != 3 || s.Counts["without a stored diff"] != 1 || s.Summary != "Two habits." {
		t.Fatalf("section: %+v", s)
	}
	for i, want := range []string{"not 2 or more", "`auditWrite`", "#42 is not", "too short", "already a rule"} {
		if !strings.Contains(dc.Section.Refused[i].Why, want) {
			t.Errorf("refusal %d: %+v, want %q", i, dc.Section.Refused[i], want)
		}
	}
	if rulesOf("acme", "api") != rules {
		t.Fatal("a habit was applied without an admin")
	}
	var m habitsMark
	getRepoJSON("acme/api", "dream_habits", &m)
	if time.Since(m.Since) > 25*time.Hour || time.Since(m.Since) < 23*time.Hour {
		t.Fatalf("mark: %v", m.Since)
	}

	// the next run has nothing new: no model
	dc = newDreamCtx("acme", "api", dreamPasses["habits"], dreamRun{Trigger: "nightly"})
	if err := dreamPasses["habits"].Run(context.Background(), dc); err != nil || *calls != 1 || !strings.Contains(dc.Section.Summary, "Nothing merged") {
		t.Fatalf("second run: %v %d %q", err, *calls, dc.Section.Summary)
	}
}

// The whole runner: the proposals land in tonight's "Nightly dreaming" message, asked once; a later run doesn't ask
// again what is already asked. A dry run reports but saves no mark and asks nobody.
func TestHabitsRunner(t *testing.T) {
	habitsFixture(t)
	stubHabitsModel(t, habitsAnswer, nil)
	res := runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["habits"]}}, dreamRun{Trigger: "admin", Dry: true})
	if res.ran != 1 || len(res.sections[0].Proposed) != 2 || len(loadLearnChat("acme", "api")) != 0 {
		t.Fatalf("dry: %+v", res)
	}
	var m habitsMark
	getRepoJSON("acme/api", "dream_habits", &m)
	if time.Since(m.Since) < 4*24*time.Hour {
		t.Fatalf("a dry run moved the mark: %v", m.Since)
	}
	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["habits"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	msgs := loadLearnChat("acme", "api")
	if len(msgs) != 1 || msgs[0].Proposal == nil || len(msgs[0].Proposal.Changes) != 2 || !msgs[0].Proposal.PerItem || msgs[0].Source != "dream" {
		t.Fatalf("chat: %+v", msgs)
	}
	if s := loadDreamLast("acme/api").Sections["habits"]; s == nil || s.CostUSD != 0.05 || s.Error != "" {
		t.Fatalf("report: %+v", s)
	}
	if got := habitsAsked("acme", "api"); len(got) != 2 {
		t.Fatalf("asked: %v", got)
	}
	// a new merge: the model is told what was asked, and Go refuses the same habits again
	habitPRFixture(t, 11, 0.1, map[string][]string{"store/users.go": {"\t" + habitTxUsers}})
	stubHabitsModel(t, habitsAnswer, func(r ModelRun) {
		if !strings.Contains(r.Prompt[strings.Index(r.Prompt, "## Already asked"):], "Wrap multi-row writes") {
			t.Errorf("asked list missing:\n%s", r.Prompt)
		}
	})
	runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["habits"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-11"})
	if msgs := loadLearnChat("acme", "api"); len(msgs) != 1 || len(msgs[0].Proposal.Changes) != 2 {
		t.Fatalf("asked twice: %+v", msgs)
	}
}

// A money cap stops the pass before the model: nothing is read as done, and the repository goes first next night.
func TestHabitsMoney(t *testing.T) {
	habitsFixture(t)
	updateSettings(func(s *Settings) { s.Dream.RepoBudgetUSD = 0.001 })
	calls := stubHabitsModel(t, habitsAnswer, nil)
	res := runDreamPasses("acme", "api", []dreamStep{{p: dreamPasses["habits"]}}, dreamRun{Trigger: "nightly", Night: "2026-06-10"})
	if *calls != 0 || len(res.sections) != 1 || res.sections[0].Carried == "" || res.sections[0].Error != "" {
		t.Fatalf("money stop: %d %+v", *calls, res.sections)
	}
	if !slices.Contains(loadDreamState().Carry, "acme/api") {
		t.Fatalf("carry: %+v", loadDreamState().Carry)
	}
	var m habitsMark
	getRepoJSON("acme/api", "dream_habits", &m)
	if time.Since(m.Since) < 4*24*time.Hour || len(loadLearnChat("acme", "api")) != 0 {
		t.Fatalf("mark moved or asked: %v", m.Since)
	}
	if _, ok := loadDreamState().Seen[markKey("acme/api", "habits")]; ok {
		t.Fatal("a stopped pass was marked done")
	}
}

// Nothing merged: no model. Merges with no stored diff: read as done, no model. No checkout: an error, not marked.
func TestHabitsSkips(t *testing.T) {
	hookEnv(t)
	habitTree(t)
	calls := stubHabitsModel(t, habitsAnswer, nil)
	run := func() *dreamCtx {
		dc := newDreamCtx("acme", "api", dreamPasses["habits"], dreamRun{Trigger: "nightly"})
		if err := dreamPasses["habits"].Run(context.Background(), dc); err != nil {
			t.Fatal(err)
		}
		return dc
	}
	if dc := run(); !strings.Contains(dc.Section.Summary, "Nothing merged") {
		t.Fatalf("nothing merged: %+v", dc.Section)
	}
	habitPRFixture(t, 1, 3, nil)
	habitPRFixture(t, 2, 2, nil)
	if dc := run(); !strings.Contains(dc.Section.Summary, "Not enough") || dc.Section.Counts["without a stored diff"] != 2 {
		t.Fatalf("no diffs: %+v", dc.Section)
	}
	if dc := run(); !strings.Contains(dc.Section.Summary, "Nothing merged") {
		t.Fatalf("not read as done: %+v", dc.Section)
	}
	habitPRFixture(t, 3, 1, map[string][]string{"store/orders.go": {"\t" + habitTxOrders}})
	habitPRFixture(t, 4, 0.5, map[string][]string{"store/users.go": {"\t" + habitTxUsers}})
	old := dreamTree
	dreamTree = func(o, n string) (string, string, error) {
		return "", "", fmt.Errorf("too large for an automatic checkout")
	}
	dc := newDreamCtx("acme", "api", dreamPasses["habits"], dreamRun{Trigger: "nightly"})
	if err := dreamPasses["habits"].Run(context.Background(), dc); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("no checkout: %v", err)
	}
	dreamTree = old
	if *calls != 0 {
		t.Fatalf("model calls: %d", *calls)
	}
	// the digest moves with merges into the main branch only
	d := habitsDigest(dc)
	dbExec(`INSERT INTO pull_requests (repo, number, into_main) VALUES ('acme/api', 40, false)`)
	if habitsDigest(dc) != d {
		t.Fatal("a pull request that didn't merge into main woke the pass")
	}
	habitPRFixture(t, 41, 0.1, nil)
	if habitsDigest(dc) == d {
		t.Fatal("a merge didn't wake the pass")
	}
}
