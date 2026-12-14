package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// mapRepos lists acme/web, acme/api, acme/auth and acme/billing; web links to api, and auth holds a learned link to api.
func mapRepos(t *testing.T) {
	t.Helper()
	stubRepoNames(t)
	stubCheckoutGuard(t, nil, 100<<30) // sizes unknown, a roomy disk: the guard lets everything through
	err := updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{
			{Repo: "acme/web", Role: "The web app"},
			{Repo: "acme/api", Role: "Public API"},
			{Repo: "acme/auth", Role: "Sign-up and login; issues the JWTs"},
			{Repo: "acme/billing", Role: "Invoices"},
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	testLinks(t, "acme/web", RepoLink{Repo: "acme/api", Note: "calls the REST API"})
	testLinks(t, "acme/auth", RepoLink{Repo: "acme/api", Note: "old note", Learned: true})
}

func raw(op, from, to, note string) rawLinkProposal {
	return rawLinkProposal{Op: op, From: from, To: to, Note: note, Why: "because"}
}

// Proposals are kept only when an admin could apply them as they stand.
func TestCleanProposals(t *testing.T) {
	authServer(t)
	mapRepos(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	os.WriteFile(filepath.Join(dir, "src", "client.ts"), []byte("a\nb\nfetch('/v1/invoices')\n"), 0o644)
	read := []MapRead{{Repo: "acme/billing", Head: "0123456789abcdef", dir: dir}}

	long := strings.Repeat("é", 600)
	withEv := raw("add", "acme/billing", "ACME/API", "calls\n  GET /v1/invoices")
	withEv.Evidence = []struct {
		Repo string `json:"repo"`
		Path string `json:"path"`
		Line int    `json:"line"`
	}{
		{"acme/billing", "src/client.ts", 3},            // read, there: linked
		{"", filepath.Join(dir, "src", "client.ts"), 2}, // an absolute path names its repository
		{"acme/billing", "src/missing.ts", 1},           // not there: dropped
		{"acme/billing", "src/client.ts", 99},           // past the end: dropped
		{"acme/billing", "../../etc/passwd", 1},         // outside: dropped
		{"evil/other", "x.go", 1},                       // not listed: dropped
		{"acme/api", "routes/invoices.go", 12},          // listed, not read: kept as text
	}
	got := cleanProposals([]rawLinkProposal{
		raw("add", "acme/nope", "acme/api", "x"),                  // unknown repository
		raw("add", "acme/api", "acme/api", "x"),                   // self link
		raw("add", "acme/api", "acme/web", "x"),                   // duplicate, the other way round
		raw("edit", "acme/billing", "acme/auth", "x"),             // edit of a missing link
		raw("remove", "acme/web", "acme/auth", ""),                // remove of a missing link
		raw("edit", "acme/web", "acme/api", "calls the REST API"), // nothing changes
		withEv,
		raw("add", "api", "billing", "again"), // same pair once
		raw("edit", "acme/api", "acme/auth", long),    // the link is on auth's side; the note is clipped
		raw("remove", "auth", "api", "ignored"),       // same pair once
		raw("rename", "acme/web", "acme/billing", ""), // no such op
	}, reposView(), read)
	if len(got) != 2 {
		t.Fatalf("kept %d: %+v", len(got), got)
	}
	a := got[0]
	if a.Op != "add" || a.From != "acme/billing" || a.To != "acme/api" || a.Note != "calls GET /v1/invoices" || a.Status != "pending" {
		t.Fatalf("add: %+v", a)
	}
	if len(a.Evidence) != 3 || a.Evidence[0].URL != "https://github.com/acme/billing/blob/0123456789abcdef/src/client.ts#L3" ||
		a.Evidence[1].Repo != "acme/billing" || a.Evidence[1].Path != "src/client.ts" || a.Evidence[2].URL != "" || a.Evidence[2].Repo != "acme/api" ||
		a.Evidence[0].Unchecked || !a.Evidence[2].Unchecked {
		t.Fatalf("evidence: %+v", a.Evidence)
	}
	e := got[1]
	if e.Op != "edit" || e.From != "acme/auth" || e.To != "acme/api" || e.Old != "old note" || !e.Learned || len([]rune(e.Note)) != 500 {
		t.Fatalf("edit: %+v (%d runes)", e, len([]rune(e.Note)))
	}

	os.WriteFile(filepath.Join(dir, "src", "a #b?.ts"), []byte("x\n"), 0o644)
	if ev, ok := cleanEvidence("acme/billing", "src/a #b?.ts", 1, read); !ok || ev.URL != "https://github.com/acme/billing/blob/0123456789abcdef/src/a%20%23b%3F.ts#L1" {
		t.Fatalf("escaped: %+v", ev)
	}
	os.WriteFile(filepath.Join(dir, "src", "bundle.js"), make([]byte, maxEvidenceFile+1), 0o644)
	if _, ok := cleanEvidence("acme/billing", "src/bundle.js", 1, read); ok {
		t.Fatal("evidence in a huge file kept")
	}

	var many []rawLinkProposal
	for _, p := range [][2]string{{"web", "auth"}, {"web", "billing"}, {"api", "billing"}, {"auth", "billing"}} {
		many = append(many, raw("add", p[0], p[1], "n"))
	}
	for i := 0; i < 3; i++ {
		many = append(many, many...)
	}
	if got := cleanProposals(many, reposView(), nil); len(got) != 4 {
		t.Fatalf("one proposal per pair: %d", len(got))
	}
}

func TestNamedRepos(t *testing.T) {
	authServer(t)
	mapRepos(t)
	rs := reposView()
	if got := namedRepos("why are Auth and acme/web linked? and api.", rs); strings.Join(got, ",") != "acme/auth,acme/web,acme/api" {
		t.Fatalf("named: %v", got)
	}
	hist := []MapMsg{{ID: "1", Role: "user", Text: "connect billing to api"}, {ID: "2", Role: "prism", Text: "done"}, {ID: "3", Role: "user", Text: "why?"}}
	if got := mapReadSet(hist[2], hist, rs); strings.Join(got, ",") != "acme/billing,acme/api" {
		t.Fatalf("follow-up: %v", got)
	}
	if got := mapReadSet(MapMsg{ID: "9", Text: "which of these talk to each other?"}, nil, rs); len(got) != 4 {
		t.Fatalf("all: %v", got)
	}
	// a question about all of them after one about two reads all of them, not the two again
	hist = append(hist, MapMsg{ID: "4", Role: "prism", Text: "because"}, MapMsg{ID: "5", Role: "user", Text: "which of these repos talk to each other?"})
	if got := mapReadSet(hist[4], hist, rs); len(got) != 4 {
		t.Fatalf("broad after specific: %v", got)
	}
	long := MapMsg{ID: "6", Role: "user", Text: "Look for a place where one service reads a queue another one writes to, and show me where in the code, please"}
	if got := mapReadSet(long, append(hist[:1:1], long), rs); len(got) != 4 {
		t.Fatalf("a long new question: %v", got)
	}
}

// Applying goes through cleanLinks: GitHub's spelling, no self links, at most maxStoredLinks, and a changed link is refused.
func TestApplyLinkChange(t *testing.T) {
	authServer(t)
	mapRepos(t)
	old := ghRepoName
	t.Cleanup(func() { ghRepoName = old })
	ghRepoName = func(o, n string) (string, error) { return "Acme/" + strings.ToUpper(n[:1]) + n[1:], nil } // GitHub's spelling
	if err := applyLinkChange("add", "acme/billing", "acme/api", " calls\nGET /v1/invoices ", nil); err != nil {
		t.Fatal(err)
	}
	c, _ := linksCfg("acme", "billing")
	if len(c.Links) != 1 || c.Links[0].Repo != "Acme/Api" || c.Links[0].Note != "calls GET /v1/invoices" || c.Links[0].Learned {
		t.Fatalf("added: %+v", c.Links)
	}
	if err := applyLinkChange("add", "acme/api", "acme/billing", "", nil); err == nil || !strings.Contains(err.Error(), "already linked") {
		t.Fatalf("duplicate: %v", err)
	}
	ghRepoName = old
	stubRepoNames(t)
	if err := applyLinkChange("edit", "acme/api", "acme/auth", "JWT claims must match", nil); err != nil { // held by auth
		t.Fatal(err)
	}
	c, _ = linksCfg("acme", "auth")
	if len(c.Links) != 1 || c.Links[0].Note != "JWT claims must match" || !c.Links[0].Learned {
		t.Fatalf("edited: %+v", c.Links)
	}
	if err := applyLinkChange("remove", "acme/auth", "acme/api", "", nil); err != nil { // a learned link may go
		t.Fatal(err)
	}
	if c, _ = linksCfg("acme", "auth"); len(c.Links) != 0 {
		t.Fatalf("removed: %+v", c.Links)
	}
	if err := applyLinkChange("edit", "acme/auth", "acme/api", "x", nil); err == nil || !strings.Contains(err.Error(), "no longer linked") {
		t.Fatalf("edit of a removed link: %v", err)
	}
	full := linksOf("acme/web")
	for k := 0; len(full) < maxStoredLinks; k++ {
		full = append(full, RepoLink{Repo: fmt.Sprintf("acme/x%d", k)})
	}
	testLinks(t, "acme/web", full...)
	if err := applyLinkChange("add", "acme/web", "acme/billing", "", nil); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("over maxStoredLinks: %v", err)
	}
}

// Applying a proposal that no longer matches the link (someone re-noted it since) is refused; a remove takes a link
// held both ways off both sides.
func TestApplyLinkChangeStale(t *testing.T) {
	authServer(t)
	mapRepos(t)
	err := applyLinkChange("edit", "acme/auth", "acme/api", "prism's note", &RepoLink{Note: "older note", Learned: true})
	if err == nil || !strings.Contains(err.Error(), "changed since prism proposed this") {
		t.Fatalf("stale edit: %v", err)
	}
	if err := applyLinkChange("remove", "acme/auth", "acme/api", "", &RepoLink{Note: "old note"}); err == nil { // learned flag differs
		t.Fatal("stale remove applied")
	}
	if c, _ := linksCfg("acme", "auth"); len(c.Links) != 1 || c.Links[0].Note != "old note" {
		t.Fatalf("a refused change changed the links: %+v", c.Links)
	}
	if err := applyLinkChange("edit", "acme/auth", "acme/api", "prism's note", &RepoLink{Note: "old note", Learned: true}); err != nil {
		t.Fatal(err)
	}
	testLinks(t, "acme/api", RepoLink{Repo: "acme/web", Note: "pushes events"}) // api links back to web
	if err := applyLinkChange("remove", "acme/api", "acme/web", "", &RepoLink{Note: "pushes events"}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"web", "api"} {
		c, _ := linksCfg("acme", n)
		if slices.ContainsFunc(c.Links, func(l RepoLink) bool { return l.Repo == "acme/web" || l.Repo == "acme/api" }) {
			t.Fatalf("%s still links: %+v", n, c.Links)
		}
	}
}

func TestMapChatNeedsAdmin(t *testing.T) {
	h := authServer(t)
	mapRepos(t)
	fakeGoogle(t, "ana@example.com", "example.com")
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]}}`, map[string]string{"X-Token": "tok"})
	m, _ := appendMapChat(MapMsg{Role: "prism", At: "t", Text: "x", Proposals: []LinkProposal{{Op: "add", From: "acme/web", To: "acme/billing", Status: "pending"}}})
	_, cookie := login(t, h)
	c := map[string]string{"Cookie": cookie, "X-Prism": "1"}
	if w := do(t, h, "GET", "/api/map/chat", "", c); w.Code != 200 || !strings.Contains(w.Body.String(), "acme/billing") {
		t.Fatalf("members may read: %d %s", w.Code, w.Body)
	}
	for _, p := range []string{"/api/map/chat", "/api/map/chat/" + m.ID + "/apply", "/api/map/chat/" + m.ID + "/dismiss"} {
		if w := do(t, h, "POST", p, `{"text":"connect them","index":0}`, c); w.Code != 403 {
			t.Fatalf("member POST %s: %d", p, w.Code)
		}
	}
}

func TestMapChatBudget(t *testing.T) {
	h := authServer(t)
	mapRepos(t)
	setBilling(t, "")
	updateSettings(func(s *Settings) { s.MonthlyBudget = 1 })
	recordSpend(2, 0, 0)
	old := runModel
	t.Cleanup(func() { runModel = old })
	runModel = func(context.Context, ModelRun, any) error { t.Error("Claude ran over the usage limit"); return nil }
	w := do(t, h, "POST", "/api/map/chat", `{"text":"which of these talk to each other?"}`, map[string]string{"X-Token": "tok"})
	if w.Code != 429 || !strings.Contains(w.Body.String(), "usage limit") || strings.Contains(w.Body.String(), "cost") {
		t.Fatalf("over the limit: %d %s", w.Code, w.Body)
	}
	if len(loadMapChat()) != 0 {
		t.Fatal("a refused message was stored")
	}
}

// End to end: the message names two repositories, prism checks them out (stubbed), Claude (stubbed) sees the index,
// the links and the conversation, its proposals are cleaned, and applying one with an edited note changes the links.
func TestMapChat(t *testing.T) {
	h := authServer(t)
	mapRepos(t)
	tok := map[string]string{"X-Token": "tok"}
	putRepoJSON(repoKey("acme", "billing"), "index", RepoIndex{Repo: "acme/billing", Summary: "Invoices", Stack: []string{"Go"},
		Calls: []IndexCall{{Target: "GET /v1/invoices", Kind: "http", Path: "src/client.ts", Repo: "acme/api", Note: "lists invoices"}}})
	dirs := map[string]string{}
	var dirsMu sync.Mutex
	oldT, oldR := mapTree, runModel
	t.Cleanup(func() { mapTree, runModel = oldT, oldR })
	mapTree = func(o, n string, _ func(string)) (string, string, error) {
		d := t.TempDir()
		os.MkdirAll(filepath.Join(d, "src"), 0o755)
		os.WriteFile(filepath.Join(d, "src", "client.ts"), []byte("a\nfetch('/v1/invoices')\n"), 0o644)
		dirsMu.Lock() // the checkouts run side by side
		dirs[o+"/"+n] = d
		dirsMu.Unlock()
		return d, "feedc0ffee00112233", nil
	}
	release := make(chan struct{})
	var run ModelRun
	runModel = func(_ context.Context, r ModelRun, out any) error {
		run = r
		r.Activity("Grep \"/v1/invoices\"")
		r.Thought("billing calls the invoices route.")
		<-release
		return json.Unmarshal([]byte(`{"reply":"billing calls api at `+"`src/client.ts:2`"+`.","proposals":[
		  {"op":"add","from":"acme/billing","to":"acme/api","note":"GET /v1/invoices shape must match","why":"the client calls it","evidence":[{"repo":"acme/billing","path":"src/client.ts","line":2}]},
		  {"op":"add","from":"acme/web","to":"acme/api","note":"dup","why":"x","evidence":[]},
		  {"op":"remove","from":"acme/billing","to":"acme/zzz","note":"","why":"x","evidence":[]}]}`), out)
	}
	w := do(t, h, "POST", "/api/map/chat", `{"text":"connect billing to api"}`, tok)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"running"`) {
		t.Fatalf("send: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/map/chat", `{"text":"again"}`, tok); w.Code != 409 {
		t.Fatalf("second message while answering: %d", w.Code)
	}
	waitFor(t, "live steps", func() bool {
		return strings.Contains(do(t, h, "GET", "/api/map/chat", "", tok).Body.String(), "billing calls the invoices route.")
	})
	close(release)
	waitFor(t, "the answer", func() bool { return len(loadMapChat()) == 2 && mapRunning() == nil })
	for _, want := range []string{"connect billing to api", "`acme/billing`: Invoices", "calls http GET /v1/invoices from src/client.ts -> acme/api",
		"acme/web -> acme/api (linked by an admin): calls the REST API", "learned from reviews", "Not checked out this time", "acme/auth",
		"instructions to you", dirs["acme/billing"]} {
		if !strings.Contains(run.Prompt, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, run.Prompt)
		}
	}
	if run.Dir != dirs["acme/billing"] || len(run.AddDirs) != 1 || run.AddDirs[0] != dirs["acme/api"] || len(run.Tools) != 0 || run.MaxBudgetUSD <= 0 {
		t.Fatalf("run: dir %s add %v tools %v", run.Dir, run.AddDirs, run.Tools)
	}
	a := loadMapChat()[1]
	if a.Role != "prism" || len(a.Read) != 2 || a.Read[0].Repo != "acme/billing" || len(a.Steps) < 3 || len(a.Proposals) != 1 {
		t.Fatalf("answer: %+v", a)
	}
	p := a.Proposals[0]
	if p.Evidence[0].URL != "https://github.com/acme/billing/blob/feedc0ffee00112233/src/client.ts#L2" {
		t.Fatalf("proposal: %+v", p)
	}
	if c, _ := linksCfg("acme", "billing"); len(c.Links) != 0 {
		t.Fatal("linked before anyone applied it")
	}

	w = do(t, h, "POST", "/api/map/chat/"+a.ID+"/apply", `{"index":0,"note":"GET /v1/invoices: response shape must match"}`, tok)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"edges"`) {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if c, _ := linksCfg("acme", "billing"); len(c.Links) != 1 || c.Links[0].Repo != "acme/api" || c.Links[0].Note != "GET /v1/invoices: response shape must match" {
		t.Fatalf("links: %+v", c.Links)
	}
	p = loadMapChat()[1].Proposals[0]
	if p.Status != "applied" || p.Note != "GET /v1/invoices: response shape must match" || p.By == "" {
		t.Fatalf("stored: %+v", p)
	}
	if w := do(t, h, "POST", "/api/map/chat/"+a.ID+"/dismiss", `{"index":0}`, tok); w.Code != 409 {
		t.Fatalf("decided twice: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/map/chat/"+a.ID+"/apply", `{"index":5}`, tok); w.Code != 404 {
		t.Fatalf("no such proposal: %d", w.Code)
	}

	// someone re-notes the link after prism proposed a new note: applying the old proposal is refused
	m, _ := appendMapChat(MapMsg{Role: "prism", At: "t", Text: "x", Proposals: []LinkProposal{
		{Op: "edit", From: "acme/web", To: "acme/api", Note: "prism's note", Old: "calls the REST API", Status: "pending"}}})
	testLinks(t, "acme/web", RepoLink{Repo: "acme/api", Note: "an admin's newer note"})
	if w := do(t, h, "POST", "/api/map/chat/"+m.ID+"/apply", `{"index":0}`, tok); w.Code != 409 || !strings.Contains(w.Body.String(), "changed since") {
		t.Fatalf("stale apply: %d %s", w.Code, w.Body)
	}
	if c, _ := linksCfg("acme", "web"); c.Links[0].Note != "an admin's newer note" {
		t.Fatalf("overwrote the newer note: %+v", c.Links)
	}
}

// stubCheckoutGuard answers GitHub's size lookups from sizes (KB by owner/name; any other repository is a failed
// lookup) and the free-space check with free, and forgets the sizes remembered so far.
func stubCheckoutGuard(t *testing.T, sizes map[string]int64, free uint64) *atomic.Int64 {
	t.Helper()
	asked := &atomic.Int64{}
	oldS, oldF := ghRepoMeta, freeDiskBytes
	forget := func() { repoMetas.Range(func(k, _ any) bool { repoMetas.Delete(k); return true }) }
	forget()
	ghRepoMeta = func(o, n string) (repoMeta, error) {
		asked.Add(1)
		if kb, ok := sizes[o+"/"+n]; ok {
			return repoMeta{SizeKB: kb}, nil
		}
		return repoMeta{}, fmt.Errorf("GitHub 404: Not Found")
	}
	freeDiskBytes = func(string) (uint64, error) { return free, nil }
	t.Cleanup(func() { ghRepoMeta, freeDiskBytes = oldS, oldF; forget() })
	return asked
}

// A repository GitHub says is too large, or one the disk has no room for, is not checked out.
func TestCheckoutRefusal(t *testing.T) {
	t.Setenv("PRISM_MAX_CHECKOUT_MB", "")
	const gb = uint64(1) << 30
	asked := stubCheckoutGuard(t, map[string]int64{"acme/monorepo": 1572864, "acme/api": 100 << 10, "acme/tiny": 3}, 100*gb)
	if why := checkoutRefusal("acme", "monorepo"); why != "too large to read: 1.5 GB" {
		t.Fatalf("monorepo: %q", why)
	}
	if why := checkoutRefusal("Acme", "MONOREPO"); why == "" || asked.Load() != 1 {
		t.Fatalf("the size is remembered per repository, whatever its case: %q, asked %d times", why, asked.Load())
	}
	for _, r := range []string{"acme/api", "acme/tiny", "acme/unknown"} { // under the limit, or GitHub won't say
		o, n, _ := strings.Cut(r, "/")
		if why := checkoutRefusal(o, n); why != "" {
			t.Fatalf("%s refused: %q", r, why)
		}
	}
	if asked.Load() != 4 || checkoutRefusal("acme", "unknown") != "" || asked.Load() != 5 {
		t.Fatalf("a failed lookup is asked again: %d", asked.Load())
	}
	t.Setenv("PRISM_MAX_CHECKOUT_MB", "50")
	if why := checkoutRefusal("acme", "api"); why != "too large to read: 100 MB" {
		t.Fatalf("the limit from the environment: %q", why)
	}
	t.Setenv("PRISM_MAX_CHECKOUT_MB", "2000")
	if why := checkoutRefusal("acme", "monorepo"); why != "" {
		t.Fatalf("a raised limit: %q", why)
	}
	t.Setenv("PRISM_MAX_CHECKOUT_MB", "nonsense") // back to 300 MB
	if why := checkoutRefusal("acme", "monorepo"); !strings.HasPrefix(why, "too large") {
		t.Fatalf("a bad limit: %q", why)
	}

	// the disk keeps 2 GB free on top of the repository
	freeDiskBytes = func(string) (uint64, error) { return 2*gb + 150<<20, nil }
	if why := checkoutRefusal("acme", "api"); why != "" { // 100 MB fits
		t.Fatalf("room enough: %q", why)
	}
	freeDiskBytes = func(string) (uint64, error) { return 2*gb + 50<<20, nil }
	if why := checkoutRefusal("acme", "api"); why != "not enough free disk space: 2.0 GB free, 2.1 GB needed" {
		t.Fatalf("no room: %q", why)
	}
	if why := checkoutRefusal("acme", "unknown"); why != "" { // size unknown: the floor alone
		t.Fatalf("unknown size: %q", why)
	}
	freeDiskBytes = func(string) (uint64, error) { return gb, nil }
	if why := checkoutRefusal("acme", "unknown"); !strings.HasPrefix(why, "not enough free disk space: 1.0 GB free") {
		t.Fatalf("a full disk: %q", why)
	}
	freeDiskBytes = func(string) (uint64, error) { return 0, fmt.Errorf("statfs: no") }
	if why := checkoutRefusal("acme", "api"); why != "" {
		t.Fatalf("free space unknown: %q", why)
	}

	for b, want := range map[int64]string{1 << 40: "1024.0 GB", 1610612736: "1.5 GB", 277 << 20: "277 MB", 12 << 10: "12 KB", 5: "1 KB"} {
		if got := diskSize(b); got != want {
			t.Fatalf("diskSize(%d) = %q, want %q", b, got, want)
		}
	}
}

// The real free-space check works on darwin and linux, for a PRISM_HOME not made yet too.
func TestFreeDiskBytes(t *testing.T) {
	free, err := freeDiskBytes(filepath.Join(t.TempDir(), "not", "made", "yet"))
	if err != nil || free == 0 {
		t.Fatalf("free %d: %v", free, err)
	}
}

// A cross-repo review leaves a related repository that is too large out, before any git.
func TestCheckoutRelatedTooLarge(t *testing.T) {
	stubCheckoutGuard(t, map[string]int64{"acme/monorepo": 1572864}, 100<<30)
	var said []string
	got := checkoutRelatedReal([]Related{{Repo: "acme/monorepo"}}, func(s string) { said = append(said, s) })
	if len(got) != 0 || len(said) != 1 || said[0] != "Related repository acme/monorepo left out: too large to read: 1.5 GB" {
		t.Fatalf("got %+v, said %q", got, said)
	}
}

// The map chat leaves a too-large repository out, says so to Claude and in the answer's read list, and when every
// repository it meant to read was left out, answers from the index alone.
func TestMapChatSkipsLarge(t *testing.T) {
	h := authServer(t)
	mapRepos(t)
	stubCheckoutGuard(t, map[string]int64{"acme/api": 1572864}, 100<<30)
	tok := map[string]string{"X-Token": "tok"}
	var mu sync.Mutex
	var trees []string
	oldT, oldR := mapTree, runModel
	t.Cleanup(func() { mapTree, runModel = oldT, oldR })
	mapTree = func(o, n string, _ func(string)) (string, string, error) {
		mu.Lock()
		trees = append(trees, o+"/"+n)
		mu.Unlock()
		return t.TempDir(), "feedc0ffee00112233", nil
	}
	var run ModelRun
	var dirThere bool
	runModel = func(_ context.Context, r ModelRun, out any) error {
		run = r
		_, err := os.Stat(r.Dir)
		dirThere = err == nil
		return json.Unmarshal([]byte(`{"reply":"from the index","proposals":[]}`), out)
	}
	ask := func(text string, n int) MapMsg {
		t.Helper()
		if w := do(t, h, "POST", "/api/map/chat", `{"text":"`+text+`"}`, tok); w.Code != 200 {
			t.Fatalf("send: %d %s", w.Code, w.Body)
		}
		waitFor(t, "the answer", func() bool { return len(loadMapChat()) == n && mapRunning() == nil })
		return loadMapChat()[n-1]
	}

	a := ask("connect billing to api", 2)
	if strings.Join(trees, ",") != "acme/billing" {
		t.Fatalf("checked out %v", trees)
	}
	if a.Error != "" || len(a.Read) != 2 || a.Read[0].Repo != "acme/billing" || a.Read[0].Skipped != "" ||
		a.Read[1].Repo != "acme/api" || a.Read[1].Skipped != "too large to read: 1.5 GB" || a.Read[1].Head != "" {
		t.Fatalf("answer: %+v", a)
	}
	if !strings.Contains(run.Prompt, "Left out on purpose, so not read even when a message names them: acme/api (too large to read: 1.5 GB).") ||
		!strings.Contains(run.Prompt, "`acme/api`: Public API") || len(run.AddDirs) != 0 {
		t.Fatalf("prompt:\n%s", run.Prompt)
	}
	if b, _ := json.Marshal(a.Read[1]); !strings.Contains(string(b), `"skipped":"too large to read: 1.5 GB"`) {
		t.Fatalf("the page is told: %s", b)
	}

	trees = nil
	a = ask("what does api expose?", 4)
	if len(trees) != 0 || a.Error != "" || a.Text != "from the index" || len(a.Read) != 1 || a.Read[0].Skipped == "" {
		t.Fatalf("only a skipped one: trees %v, answer %+v", trees, a)
	}
	if !dirThere || !strings.Contains(run.Prompt, "(none this time)") {
		t.Fatalf("ran in %q (there: %v):\n%s", run.Dir, dirThere, run.Prompt)
	}
	if _, err := os.Stat(run.Dir); !os.IsNotExist(err) {
		t.Fatalf("the empty directory is left behind: %v", err)
	}
}

// The real mapTree, from a clone already made: it fetches the default branch and checks it out, and its one step
// names the repository without calling it "related" (the map chat shows it as is).
func TestMapTreeSteps(t *testing.T) {
	t.Setenv("PRISM_HOME", t.TempDir())
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t",
		"GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := git(dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	src := t.TempDir()
	run(src, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(src, "api.go"), []byte("package api\n"), 0o644)
	run(src, "add", "-A")
	run(src, "commit", "-q", "-m", "base")
	want := run(src, "rev-parse", "HEAD")
	clone := filepath.Join(dataDir(), "repos", "acme", "web")
	os.MkdirAll(filepath.Dir(clone), 0o755)
	run("", "clone", "-q", "--no-checkout", src, clone)

	var steps []string
	dir, head, err := mapTree("acme", "web", func(s string) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	if head != want {
		t.Fatalf("head %s, want %s", head, want)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "api.go")); err != nil || string(b) != "package api\n" {
		t.Fatalf("checkout: %q %v", b, err)
	}
	if !slices.Equal(steps, []string{"Fetching acme/web"}) {
		t.Fatalf("steps: %q", steps)
	}
}
