package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustVuln(t *testing.T, js string) *OSVVuln {
	t.Helper()
	var v OSVVuln
	if err := json.Unmarshal([]byte(js), &v); err != nil {
		t.Fatalf("%v: %s", err, js)
	}
	return &v
}

// fakeOSV answers like api.osv.dev: querybatch from a table of package@version -> ids, vulns/{id} from records.
type fakeOSV struct {
	mu      sync.Mutex
	affects map[string][]string // "eco|name|version" -> ids
	recs    map[string]string   // id -> record JSON
	asked   []string            // every package@version a querybatch carried
	batches int
	details map[string]int
	delay   time.Duration
	status  int
}

func newFakeOSV(t *testing.T) *fakeOSV {
	t.Helper()
	f := &fakeOSV{affects: map[string][]string{}, recs: map[string]string{}, details: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		delay, status := f.delay, f.status
		f.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if status != 0 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(status)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/querybatch":
			f.batches++
			var req struct {
				Queries []osvQuery `json:"queries"`
			}
			b, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(b, &req); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			var res struct {
				Results []map[string]any `json:"results"`
			}
			for _, q := range req.Queries {
				k := q.Package.Ecosystem + "|" + q.Package.Name + "|" + q.Version
				f.asked = append(f.asked, k)
				vs := []map[string]string{}
				for _, id := range f.affects[k] {
					var m struct {
						Modified string `json:"modified"`
					}
					json.Unmarshal([]byte(f.recs[id]), &m)
					vs = append(vs, map[string]string{"id": id, "modified": m.Modified})
				}
				res.Results = append(res.Results, map[string]any{"vulns": vs})
			}
			json.NewEncoder(w).Encode(res)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/vulns/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/vulns/")
			f.details[id]++
			if f.recs[id] == "" {
				http.Error(w, `{"code":5,"message":"Bug not found"}`, 404)
				return
			}
			io.WriteString(w, f.recs[id])
		default:
			http.Error(w, "no", 404)
		}
	}))
	t.Cleanup(srv.Close)
	old := osvBase
	osvBase = srv.URL
	t.Cleanup(func() { osvBase = old })
	resetOSVGate()
	t.Cleanup(resetOSVGate)
	return f
}

func resetOSVGate() {
	osvGate.Lock()
	osvGate.next = time.Time{}
	osvGate.Unlock()
	clearPause("osv")
}

func (f *fakeOSV) add(id, modified, eco, name string, versions []string, extra string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range versions {
		k := eco + "|" + name + "|" + v
		f.affects[k] = append(f.affects[k], id)
	}
	if extra == "" {
		extra = `"summary":"Bad thing in ` + name + `","database_specific":{"severity":"HIGH"},"affected":[{"package":{"ecosystem":"` + eco + `","name":"` + name + `"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"99.0.0"}]}]}]`
	}
	f.recs[id] = `{"id":"` + id + `","modified":"` + modified + `",` + extra + `}`
}

func (f *fakeOSV) set(delay time.Duration, status int) {
	f.mu.Lock()
	f.delay, f.status = delay, status
	f.mu.Unlock()
}

func (f *fakeOSV) reset() {
	f.mu.Lock()
	f.asked, f.batches, f.details = nil, 0, map[string]int{}
	f.mu.Unlock()
}

func lodashRec(modified string) string {
	return `"summary":"Prototype Pollution in lodash","details":"### Impact\n\nlodash before 4.17.21 lets an attacker pollute Object.prototype.\n\nMore text.",
		"aliases":["CVE-2020-8203"],"database_specific":{"severity":"HIGH"},
		"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:H/PR:N/UI:N/S:U/C:N/I:H/A:H"}],
		"affected":[{"package":{"ecosystem":"npm","name":"lodash"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"4.17.21"}]}]}],
		"references":[{"type":"ADVISORY","url":"https://nvd.nist.gov/vuln/detail/CVE-2020-8203"}]`
}

func TestOSVBatchDetailsCacheAndModified(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.add("GHSA-p6mc-m468-83gw", "2024-01-01T00:00:00Z", "npm", "lodash", []string{"4.17.20"}, lodashRec("2024-01-01T00:00:00Z"))
	deps := []Dep{{Eco: "npm", Name: "lodash", Version: "4.17.20"}, {Eco: "npm", Name: "react", Version: "18.2.0"},
		{Eco: "npm", Name: "@acme/secret", Version: "1.0.0", Private: "private registry"}}
	got, err := osvMatches(context.Background(), deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(got["npm|lodash|4.17.20"]) != 1 || len(got["npm|react|18.2.0"]) != 0 {
		t.Fatalf("matches: %+v", got)
	}
	if f.batches != 1 || f.details["GHSA-p6mc-m468-83gw"] != 1 || slices.ContainsFunc(f.asked, func(k string) bool { return strings.Contains(k, "acme") }) {
		t.Errorf("first: %d batches, details %v, asked %v (a private package must never be sent)", f.batches, f.details, f.asked)
	}
	// within the TTL: nothing is asked
	f.reset()
	if _, err := osvMatches(context.Background(), deps); err != nil || f.batches != 0 || len(f.details) != 0 {
		t.Errorf("cached: %v, %d batches, details %v", err, f.batches, f.details)
	}
	// past the TTL, unchanged modified: the query again, not the record
	dbExec(`UPDATE osv_queries SET fetched_at = now() - interval '7 hours'`)
	f.reset()
	osvMatches(context.Background(), deps)
	if f.batches != 1 || len(f.details) != 0 {
		t.Errorf("stale query: %d batches, details %v", f.batches, f.details)
	}
	// OSV says the record changed: fetched again
	f.add("GHSA-p6mc-m468-83gw", "2024-06-01T00:00:00Z", "npm", "lodash", nil, strings.Replace(lodashRec(""), "Prototype Pollution in lodash", "Prototype Pollution in lodash (updated)", 1))
	dbExec(`UPDATE osv_queries SET fetched_at = now() - interval '7 hours'`)
	f.reset()
	got, _ = osvMatches(context.Background(), deps)
	if f.details["GHSA-p6mc-m468-83gw"] != 1 || got["npm|lodash|4.17.20"][0].Summary != "Prototype Pollution in lodash (updated)" {
		t.Errorf("modified: details %v, %+v", f.details, got["npm|lodash|4.17.20"])
	}
}

func TestOSVTimeoutAndBackoff(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.set(500*time.Millisecond, 0) // well past the wait; the stand-in's Close waits this long for the abandoned request
	old := prAdvisoryWait
	prAdvisoryWait = 150 * time.Millisecond
	defer func() { prAdvisoryWait = old }()
	ch := []depChange{{Path: "go.mod", Base: []byte("module x\n"), Head: []byte("module x\nrequire golang.org/x/net v0.7.0\n")}}
	ctx, cancel := context.WithTimeout(context.Background(), prAdvisoryWait)
	defer cancel()
	t0 := time.Now()
	res := checkPRAdvisories(ctx, "o", "r", ch, []string{"go.mod"})
	if time.Since(t0) > time.Second || res == nil || res.view.State != "skipped" || !strings.Contains(res.view.Note, "didn't answer within") || res.ran() {
		t.Fatalf("timeout: %v %+v", time.Since(t0), res.view)
	}
	// a 429 pauses every request, at once
	f.set(0, 429)
	if _, err := osvMatches(context.Background(), []Dep{{Eco: "npm", Name: "a", Version: "1.0.0"}}); err == nil {
		t.Fatal("a 429 is an error")
	}
	f.set(0, 0)
	if _, err := osvMatches(context.Background(), []Dep{{Eco: "npm", Name: "b", Version: "1.0.0"}}); err != errOSVPaused {
		t.Errorf("paused: %v", err)
	}
}

// the PR's dependency change: only introduced and removed pairs are sent; a finding per vulnerable version it adds
// or upgrades into, and a fix for one it moves away from.
func TestPRAdvisoriesIntroducedAndFixed(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.add("GHSA-p6mc-m468-83gw", "2024-01-01T00:00:00Z", "npm", "lodash", []string{"4.17.20"}, lodashRec(""))
	f.add("GHSA-xvch-5gv4-984h", "2024-01-01T00:00:00Z", "npm", "minimist", []string{"1.2.5"}, "")
	lock := func(lodash, minimist string) []byte {
		return []byte(`{"lockfileVersion":3,"packages":{"":{"name":"app"},
"node_modules/lodash":{"version":"` + lodash + `","resolved":"https://registry.npmjs.org/lodash/-/lodash.tgz"},
"node_modules/minimist":{"version":"` + minimist + `","resolved":"https://registry.npmjs.org/minimist/-/minimist.tgz"},
"node_modules/express":{"version":"4.18.0","resolved":"https://registry.npmjs.org/express/-/express.tgz"},
"node_modules/@acme/x":{"version":"1.0.0","resolved":"https://npm.acme.internal/x.tgz"}}}`)
	}
	ch := []depChange{{Path: "package-lock.json", Base: lock("4.17.19", "1.2.5"), Head: lock("4.17.20", "1.2.6")},
		{Path: "package.json", Base: []byte(`{"dependencies":{"lodash":"^4.17.19"}}`), Head: []byte(`{"dependencies":{"lodash":"^4.17.20"}}`)}}
	res := checkPRAdvisories(context.Background(), "o", "r", ch, []string{"package.json", "package-lock.json"})
	if !res.ran() || len(res.hits) != 1 {
		t.Fatalf("check: %+v", res)
	}
	slices.Sort(f.asked)
	if want := []string{"npm|lodash|4.17.19", "npm|lodash|4.17.20", "npm|minimist|1.2.5", "npm|minimist|1.2.6"}; !slices.Equal(f.asked, want) {
		t.Errorf("sent %v, want only the changed pairs %v (express is unchanged, @acme/x private, package.json covered by the lockfile)", f.asked, want)
	}
	h := res.hits[0]
	if h.Package != "lodash" || h.Versions[0] != "4.17.20" || h.Advisory.Fixed != "4.17.21" || h.Advisory.Severity != "high" ||
		!slices.Equal(h.Was, []string{"4.17.19"}) || h.WasHit || h.Reach == nil || h.Reach.State != "unknown" {
		t.Errorf("hit: %+v %+v", h, h.Advisory)
	}
	if len(res.view.Fixed) != 1 || res.view.Fixed[0].Package != "minimist" || res.view.Fixed[0].To != "1.2.6" || res.view.Found != 1 {
		t.Errorf("fixed: %+v", res.view)
	}
	// an upgrade still inside the advisory's range is said to fix nothing
	f.add("GHSA-p6mc-m468-83gw", "2024-01-01T00:00:00Z", "npm", "lodash", []string{"4.17.19", "4.17.20"}, lodashRec(""))
	dbExec(`DELETE FROM osv_queries`)
	res = checkPRAdvisories(context.Background(), "o", "r", ch, []string{"package.json", "package-lock.json"})
	if len(res.hits) != 1 || !res.hits[0].WasHit || slices.ContainsFunc(res.view.Fixed, func(x AdvisoryFix) bool { return x.Package == "lodash" }) {
		t.Errorf("still affected: %+v %+v", res.hits[0], res.view.Fixed)
	}
}

// graphFixture writes a minimal code graph: one row per import and call.
func graphFixture(t *testing.T, key string, imports map[string][2]any, calls [][3]any) {
	t.Helper()
	if err := dbExec(`INSERT INTO graph_state (repo, head, built_at) VALUES ($1, 'abc', now())`, key); err != nil {
		t.Fatal(err)
	}
	for k, at := range imports {
		dbExec(`INSERT INTO code_ifaces (repo, kind, key, path, line, detail) VALUES ($1, 'package_import', $2, $3, $4, 'import')`, key, k, at[0], at[1])
	}
	for _, c := range calls {
		dbExec(`INSERT INTO code_refs (repo, path, line, to_name, kind) VALUES ($1, $2, $3, $4, 'call')`, key, c[0], c[1], c[2])
	}
	// a manifest's line is not an import in code
	dbExec(`INSERT INTO code_ifaces (repo, kind, key, path, line, detail) VALUES ($1, 'package_import', 'npm:left-pad', 'package.json', 3, 'package.json')`, key)
}

func TestReachabilityFromTheGraph(t *testing.T) {
	testHome(t)
	if r := reachability("o/r", "npm", "lodash", nil); r.State != "unknown" {
		t.Errorf("no graph: %+v", r)
	}
	graphFixture(t, "o/r", map[string][2]any{"npm:lodash": {"src/x.ts", 12}, "go:golang.org/x/net/http2": {"srv/main.go", 5}, "go:golang.org/x/net/html": {"web/page.go", 4}},
		[][3]any{{"srv/main.go", 40, "ServeConn"}, {"other.go", 9, "Parse"}})
	if r := reachability("o/r", "npm", "lodash", nil); r.State != "imported" || r.Where[0] != "src/x.ts:12" || !strings.Contains(r.text(), "imported in `src/x.ts:12`") {
		t.Errorf("imported: %+v", r)
	}
	if r := reachability("o/r", "npm", "left-pad", nil); r.State != "not_imported" || r.text() != "not imported by your code (transitive)" {
		t.Errorf("only in the manifest: %+v", r)
	}
	if r := reachability("o/r", "Maven", "a:b", nil); r.State != "unknown" {
		t.Errorf("maven: %+v", r)
	}
	called := &Advisory{Imports: []GoVulnImport{{Path: "golang.org/x/net/http2", Symbols: []string{"Server.ServeConn"}}}}
	if r := reachability("o/r", "Go", "golang.org/x/net", called); r.State != "called" || r.Calls[0] != "ServeConn at srv/main.go:40" {
		t.Errorf("Go symbol called: %+v", r)
	}
	// Parse is called, but not in a file importing the vulnerable package
	notCalled := &Advisory{Imports: []GoVulnImport{{Path: "golang.org/x/net/html", Symbols: []string{"Parse"}}}}
	if r := reachability("o/r", "Go", "golang.org/x/net", notCalled); r.State != "imported" || !strings.Contains(r.Note, "none of the vulnerable functions") {
		t.Errorf("Go imported, not called: %+v", r)
	}
	elsewhere := &Advisory{Imports: []GoVulnImport{{Path: "golang.org/x/net/idna"}}}
	if r := reachability("o/r", "Go", "golang.org/x/net", elsewhere); r.State != "not_imported" || !strings.Contains(r.Note, "golang.org/x/net/idna") {
		t.Errorf("Go package not imported: %+v", r)
	}
	if r := reachability("o/r", "Go", "golang.org/x/net", nil); r.State != "imported" {
		t.Errorf("Go module prefix: %+v", r)
	}
	if reachConfidence(&Reach{State: "called"}) <= reachConfidence(&Reach{State: "not_imported"}) {
		t.Error("a called package must rank above one nothing imports")
	}
	// a partial graph left files out: no import found is not "not imported"
	dbExec(`UPDATE graph_state SET partial = true, partial_note = 'too many files' WHERE repo = 'o/r'`)
	if r := reachability("o/r", "npm", "left-pad", nil); r.State != "unknown" || !strings.Contains(r.Note, "partial") {
		t.Errorf("partial graph: %+v", r)
	}
	if r := reachability("o/r", "npm", "lodash", nil); r.State != "imported" {
		t.Errorf("partial graph, imported: %+v", r)
	}
}

// The whole review: an advisory finding for the lockfile change, deterministic (no verifier), with the fix noted;
// a model finding that repeats it dropped; a re-review carries what happened to it instead of raising it again.
func TestReviewRaisesAdvisoryFindings(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.add("GHSA-p6mc-m468-83gw", "2024-01-01T00:00:00Z", "npm", "lodash", []string{"4.17.20"}, lodashRec(""))
	f.add("GHSA-xvch-5gv4-984h", "2024-01-01T00:00:00Z", "npm", "minimist", []string{"1.2.5"}, "")
	lock := func(lodash, minimist string) string {
		return `{"lockfileVersion":3,"packages":{"":{"name":"app"},
"node_modules/lodash":{"version":"` + lodash + `","resolved":"https://registry.npmjs.org/lodash/-/lodash.tgz"},
"node_modules/minimist":{"version":"` + minimist + `","resolved":"https://registry.npmjs.org/minimist/-/minimist.tgz"}}}
`
	}
	pj := func(v string) string {
		return "{\n  \"name\": \"app\",\n  \"dependencies\": {\n    \"lodash\": \"^" + v + "\"\n  }\n}\n"
	}
	tree, mb := fixtureRepo(t, map[string]string{"package.json": pj("4.17.19"), "package-lock.json": lock("4.17.19", "1.2.5"), "src/a.js": "x\n"},
		map[string]string{"package.json": pj("4.17.20"), "package-lock.json": lock("4.17.20", "1.2.6"), "src/a.js": "y\n"})
	head := mustGit(t, tree, "rev-parse", "HEAD")
	var in prInput
	for _, g := range strings.Split(ignoreGlobs, ",") {
		in.DiffArgs = append(in.DiffArgs, ":(exclude,glob)"+g)
	}
	diff := mustGit(t, tree, append([]string{"diff", mb, "HEAD", "--", "."}, in.DiffArgs...)...) + "\n"
	verifies, sawNote := 0, false
	old := runModel
	defer func() { runModel = old }()
	runModel = func(ctx context.Context, cr ModelRun, out any) error {
		switch o := out.(type) {
		case *rawReview:
			sawNote = strings.Contains(cr.Prompt, "## Known advisories in dependencies touched by this PR") && strings.Contains(cr.Prompt, "GHSA-p6mc-m468-83gw")
			*o = rawReview{Summary: "Bumps lodash.", Findings: []rawFinding{
				{Path: "package.json", Line: 4, Severity: "high", Category: "security", Title: "lodash 4.17.20 is vulnerable to CVE-2020-8203", Body: "prototype pollution", Confidence: 0.9},
				{Path: "src/a.js", Line: 1, Severity: "medium", Category: "bug", Title: "y is wrong", Body: "b", Confidence: 0.8, Evidence: []Evidence{{Path: "src/a.js", Line: 1, Code: "y"}}}}}
		case *Verdict:
			verifies++
			if strings.Contains(cr.Prompt, "GHSA-p6mc") && !strings.Contains(cr.Prompt, "Known advisories") {
				t.Error("an advisory finding must never reach the verifier")
			}
			c := Check{"yes", "src/a.js:1"}
			*o = Verdict{Reason: "r", Checks: &Checks{c, c, c, c}, Verdict: "confirmed", Confidence: 0.9}
		case *Explainer:
		}
		return nil
	}
	run := func(id string, posted map[string]bool) *Review {
		r := &Review{ID: id, Status: "running", CreatedAt: time.Now().Format(time.RFC3339), PR: PRInfo{Owner: "o", Repo: "r", Number: 1, HeadSHA: head},
			opts: RunOptions{Fresh: posted != nil}} // the second run reviews again from scratch: the advisory is raised anew, and must carry
		putReview(t, r) // in the store, as a running review is
		in := prInput{Tree: tree, BaseRef: "origin/main", MergeBase: mb, DiffArgs: append([]string{mb, "HEAD", "--", "."}, in.DiffArgs...), DiffText: diff, PostedFPs: posted}
		if err := r.review(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := run("o-r-1-adv1", nil)
	var adv []*Finding
	for _, x := range r.Findings {
		if x.Advisory != nil {
			adv = append(adv, x)
		}
		if strings.Contains(x.Title, "vulnerable to CVE-2020-8203") {
			t.Errorf("the model's duplicate of the advisory must be dropped: %+v", x)
		}
	}
	if len(adv) != 1 {
		t.Fatalf("advisory findings: %+v", r.Findings)
	}
	a := adv[0]
	if !sawNote || verifies != 1 || a.Status != "verified" || a.Severity != "high" || a.Category != "security" || !a.InDiff || a.Path != "package.json" || a.Line != 4 || !a.Selected ||
		a.Title != "lodash 4.17.20 has CVE-2020-8203 / GHSA-p6mc-m468-83gw (Prototype Pollution in lodash)" {
		t.Errorf("note %v, verifies %d, finding %+v", sawNote, verifies, a)
	}
	for _, s := range []string{"Known vulnerability (OSV.dev)", "not from the model", "Fix: upgrade `lodash` to 4.17.21 or later.", "CVE-2020-8203",
		"https://osv.dev/vulnerability/GHSA-p6mc-m468-83gw", "https://github.com/advisories/GHSA-p6mc-m468-83gw", "CVSS 7.4", "**Advisory:** CVE-2020-8203 / GHSA-p6mc-m468-83gw", "prism:fp=" + a.Fingerprint} {
		if !strings.Contains(a.Comment, s) {
			t.Errorf("comment lacks %q:\n%s", s, a.Comment)
		}
	}
	if r.Advisories == nil || len(r.Advisories.Fixed) != 1 || !strings.Contains(r.SummaryBody, "Fixes known vulnerabilities") || !strings.Contains(r.SummaryBody, "minimist") {
		t.Errorf("fix note: %+v\n%s", r.Advisories, r.SummaryBody)
	}
	t.Logf("rendered advisory comment:\n%s", a.Comment)
	// a re-review after it was posted: carried, not raised again
	r.mu.Lock()
	a.Outcome = "posted"
	r.Status = "done"
	r.mu.Unlock()
	r.save()
	r2 := run("o-r-1-adv2", map[string]bool{a.Fingerprint: true})
	n := 0
	for _, x := range r2.Findings {
		if x.Advisory != nil {
			n++
			if x.Fingerprint != a.Fingerprint || x.Outcome != "posted" || x.Selected || x.CarriedFrom != "o-r-1-adv1" {
				t.Errorf("re-review: %+v", x)
			}
		}
	}
	if n != 1 {
		t.Errorf("re-review advisory findings: %d", n)
	}
}

func TestAdvisoryOffSwitchesSendNothing(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.add("GHSA-1", "2024-01-01T00:00:00Z", "Go", "golang.org/x/net", []string{"0.7.0"}, "")
	updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "o/r", AdvisoriesOff: true}, {Repo: "o/s"}}
	})
	files := map[string][]byte{"go.mod": []byte("module x\nrequire golang.org/x/net v0.7.0\n")}
	old := advisoryFiles
	advisoryFiles = func(string, string, bool) (string, map[string][]byte, error) { return "abc", files, nil }
	defer func() { advisoryFiles = old }()
	r := &Review{ID: "x", PR: PRInfo{Owner: "o", Repo: "r"}}
	if got := r.startAdvisories(context.Background(), "o", "r", t.TempDir(), "HEAD")(); got != nil {
		t.Errorf("repository off: %+v", got)
	}
	if _, err := scanAdvisories("o", "r", "test", true); err == nil || advisoryPass() != 1 {
		t.Error("a repository switched off is not scanned; the other one is")
	}
	f.reset()
	if got := r.startAdvisories(context.Background(), "o", "s", t.TempDir(), "HEAD")(); got != nil {
		t.Error("global off: no PR check")
	}
	if f.batches != 0 || len(f.details) != 0 {
		t.Errorf("sent %d batches while off", f.batches)
	}
}

// The main branch: open advisories stored, a new high one said once in Slack, fixed when it goes; GitHub issues only
// where opted in, one per advisory, never twice.
func TestMainScanStoresNotifiesOnceAndOpensIssues(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.add("GHSA-high", "2024-01-01T00:00:00Z", "npm", "lodash", []string{"4.17.20"}, lodashRec(""))
	f.add("GHSA-low", "2024-01-01T00:00:00Z", "PyPI", "requests", []string{"2.19.0"},
		`"summary":"Low thing","database_specific":{"severity":"LOW"},"affected":[{"package":{"ecosystem":"PyPI","name":"requests"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"2.20.0"}]}]}]`)
	updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "Acme/App"}}
		s.Slack.BotToken, s.AdvisorySlackChannel = "xoxb-test", "C123"
	})
	files := map[string][]byte{
		"package-lock.json": []byte(`{"lockfileVersion":3,"packages":{"node_modules/lodash":{"version":"4.17.20","resolved":"https://registry.npmjs.org/l.tgz"}}}`),
		"requirements.txt":  []byte("requests==2.19.0\n"),
	}
	oldFiles := advisoryFiles
	advisoryFiles = func(string, string, bool) (string, map[string][]byte, error) { return "c0ffee", files, nil }
	defer func() { advisoryFiles = oldFiles }()
	var slackMsgs []string
	oldSlack := slackAPI
	slackAPI = func(token, method string, body, out any) error {
		b, _ := json.Marshal(body)
		slackMsgs = append(slackMsgs, string(b))
		return nil
	}
	defer func() { slackAPI = oldSlack }()
	var created []string
	issues := map[string]string{}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/user":
			io.WriteString(w, `{"login":"prism-bot","id":1}`)
		case r.Method == "GET" && r.URL.Path == "/repos/Acme/App/issues":
			if r.URL.Query().Get("creator") != "prism-bot" {
				t.Errorf("issues listed for %q", r.URL.Query().Get("creator"))
			}
			var out []map[string]string
			for id, u := range issues {
				out = append(out, map[string]string{"html_url": u, "body": "x\n<!-- prism:advisory id=" + id + " -->"})
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == "POST" && r.URL.Path == "/repos/Acme/App/issues":
			var in struct{ Title, Body string }
			json.NewDecoder(r.Body).Decode(&in)
			created = append(created, in.Title+"\n"+in.Body)
			u := fmt.Sprintf("https://github.com/Acme/App/issues/%d", len(created))
			if m := advisoryMarkerRe.FindStringSubmatch(in.Body); m != nil {
				issues[m[1]] = u
			}
			json.NewEncoder(w).Encode(map[string]string{"html_url": u})
		default:
			t.Errorf("GitHub: %s %s", r.Method, r.URL)
			http.Error(w, "no", 404)
		}
	}))
	defer gh.Close()
	oldGH := ghAPIBase
	ghAPIBase = gh.URL + "/"
	defer func() { ghAPIBase = oldGH }()
	oldLogin := prismLogin
	prismLogin = func() string { return "prism-bot" }
	defer func() { prismLogin = oldLogin }()

	hits, err := scanAdvisories("Acme", "App", "merge of #3", false)
	if err != nil || len(hits) != 2 {
		t.Fatalf("scan: %v %d", err, len(hits))
	}
	open := repoAdvisories("acme/app", "open", 10)
	if len(open) != 2 || open[0].Severity != "high" || open[0].Advisory.ID != "GHSA-high" || open[0].Head != "c0ffee" || open[0].Notified == nil {
		t.Fatalf("open: %+v", open)
	}
	if len(slackMsgs) != 1 || !strings.Contains(slackMsgs[0], "GHSA-high") || strings.Contains(slackMsgs[0], "GHSA-low") || !strings.Contains(slackMsgs[0], `"channel":"C123"`) {
		t.Errorf("slack: %v", slackMsgs)
	}
	if len(created) != 0 {
		t.Errorf("issues are off by default: %v", created)
	}
	// again: nothing new is said
	scanAdvisories("Acme", "App", "daily check", false)
	if len(slackMsgs) != 1 {
		t.Errorf("notified twice: %v", slackMsgs)
	}
	// opted in: one issue for the high advisory, with its marker; a second scan opens none
	updateSettings(func(s *Settings) { s.Repos[0].AdvisoryIssues = true })
	scanAdvisories("Acme", "App", "daily check", false)
	scanAdvisories("Acme", "App", "daily check", false)
	if len(created) != 1 || !strings.Contains(created[0], "<!-- prism:advisory id=GHSA-high -->") || !strings.HasPrefix(created[0], "Security: lodash 4.17.20 has CVE-2020-8203 / GHSA-high") {
		t.Errorf("issues: %q", created)
	}
	if open := repoAdvisories("acme/app", "open", 10); open[0].IssueURL != "https://github.com/Acme/App/issues/1" {
		t.Errorf("issue url: %+v", open[0])
	}
	// an issue that exists on GitHub (prism's marker) but not in the database is found, not opened again
	dbExec(`UPDATE repo_advisories SET issue_url = ''`)
	scanAdvisories("Acme", "App", "daily check", false)
	if len(created) != 1 {
		t.Errorf("an issue found by its marker must not be opened again: %d", len(created))
	}
	// fixed on main: the row is fixed, nothing said
	files["package-lock.json"] = []byte(`{"lockfileVersion":3,"packages":{"node_modules/lodash":{"version":"4.17.21","resolved":"https://registry.npmjs.org/l.tgz"}}}`)
	scanAdvisories("Acme", "App", "merge of #4", false)
	if open := repoAdvisories("acme/app", "open", 10); len(open) != 1 || open[0].Advisory.ID != "GHSA-low" {
		t.Errorf("after the fix: %+v", open)
	}
	if fixed := repoAdvisories("acme/app", "fixed", 10); len(fixed) != 1 || fixed[0].FixedAt == nil {
		t.Errorf("fixed: %+v", fixed)
	}
	// a newly published advisory against an existing dependency is caught by the scheduled pass
	f.add("GHSA-new", "2024-02-01T00:00:00Z", "PyPI", "requests", []string{"2.19.0"},
		`"summary":"New critical","database_specific":{"severity":"CRITICAL"},"affected":[{"package":{"ecosystem":"PyPI","name":"requests"}}]`)
	dbExec(`DELETE FROM osv_queries`)
	slackMsgs = nil
	if n := advisoryPass(); n != 1 {
		t.Errorf("daily pass scanned %d", n)
	}
	if len(slackMsgs) != 1 || !strings.Contains(slackMsgs[0], "GHSA-new") || !strings.Contains(slackMsgs[0], "critical") {
		t.Errorf("new critical: %v", slackMsgs)
	}
	if n := advisoryPass(); n != 1 {
		t.Errorf("the schedule decides when: a pass scans every repository again: %d", n)
	}
	// the API and the @prism-bot command read what is stored
	if reply := advisoriesReply("Acme", "App", 7); !strings.Contains(reply, "hasn't finished a review") || !strings.Contains(reply, "1 critical, 1 low") {
		t.Errorf("reply: %s", reply)
	}
}

// A Slack post that fails leaves the advisory unsaid, so the next scan says it; a high advisory on a guessed version
// (a package.json range) is listed but neither said in Slack nor given an issue.
func TestMainScanSlackFailureAndApprox(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.add("GHSA-high", "2024-01-01T00:00:00Z", "npm", "lodash", []string{"4.17.20"}, lodashRec(""))
	updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "acme/app", AdvisoryIssues: true}}
		s.Slack.BotToken, s.AdvisorySlackChannel = "xoxb-test", "C123"
	})
	files := map[string][]byte{"package.json": []byte(`{"dependencies":{"lodash":"^4.17.20"}}`)}
	oldFiles := advisoryFiles
	advisoryFiles = func(string, string, bool) (string, map[string][]byte, error) { return "c0ffee", files, nil }
	defer func() { advisoryFiles = oldFiles }()
	var slackMsgs []string
	slackDown := false
	oldSlack := slackAPI
	slackAPI = func(token, method string, body, out any) error {
		if slackDown {
			return fmt.Errorf("slack chat.postMessage: channel_not_found")
		}
		b, _ := json.Marshal(body)
		slackMsgs = append(slackMsgs, string(b))
		return nil
	}
	defer func() { slackAPI = oldSlack }()
	oldIssues := prismAdvisoryIssues
	prismAdvisoryIssues = func(string, string) (map[string]string, error) {
		t.Error("an issue was considered for a guessed version")
		return map[string]string{}, nil
	}
	defer func() { prismAdvisoryIssues = oldIssues }()

	if hits, err := scanAdvisories("acme", "app", "test", false); err != nil || len(hits) != 1 || !hits[0].Approx {
		t.Fatalf("scan: %v %+v", err, hits)
	}
	if len(slackMsgs) != 0 {
		t.Fatalf("a guessed version was said in Slack: %v", slackMsgs)
	}
	if open := repoAdvisories("acme/app", "open", 10); len(open) != 1 || open[0].Notified != nil {
		t.Fatalf("open: %+v", open)
	}

	// read exactly now, and Slack fails: not marked said; the next scan says it once
	prismAdvisoryIssues = func(string, string) (map[string]string, error) {
		return map[string]string{"GHSA-high": "https://x/1"}, nil
	}
	files["package-lock.json"] = []byte(`{"lockfileVersion":3,"packages":{"node_modules/lodash":{"version":"4.17.20","resolved":"https://registry.npmjs.org/l.tgz"}}}`)
	slackDown = true
	scanAdvisories("acme", "app", "test", false)
	if open := repoAdvisories("acme/app", "open", 10); len(open) != 1 || open[0].Notified != nil {
		t.Fatalf("marked said though Slack failed: %+v", open)
	}
	slackDown = false
	scanAdvisories("acme", "app", "test", false)
	scanAdvisories("acme", "app", "test", false)
	if len(slackMsgs) != 1 || !strings.Contains(slackMsgs[0], "GHSA-high") {
		t.Fatalf("slack after the failure: %v", slackMsgs)
	}
}

// An advisory found first under one id keeps its row when OSV later leads with a GitHub id for the same advisory:
// no second row, Slack message or issue.
func TestMainScanKeepsAdvisoryIDWhenLeadChanges(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	rec := func(aliases string) string {
		return `"aliases":[` + aliases + `],"summary":"Bad","database_specific":{"severity":"HIGH"},"affected":[{"package":{"ecosystem":"PyPI","name":"requests"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"2.20.0"}]}]}]`
	}
	f.add("PYSEC-2018-1", "2024-01-01T00:00:00Z", "PyPI", "requests", []string{"2.19.0"}, rec(`"CVE-2018-1"`))
	updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "acme/app"}}
		s.Slack.BotToken, s.AdvisorySlackChannel = "xoxb-test", "C123"
	})
	oldFiles := advisoryFiles
	advisoryFiles = func(string, string, bool) (string, map[string][]byte, error) {
		return "c0ffee", map[string][]byte{"requirements.txt": []byte("requests==2.19.0\n")}, nil
	}
	defer func() { advisoryFiles = oldFiles }()
	msgs := 0
	oldSlack := slackAPI
	slackAPI = func(string, string, any, any) error { msgs++; return nil }
	defer func() { slackAPI = oldSlack }()
	scanAdvisories("acme", "app", "test", false)
	f.add("GHSA-aaaa-bbbb-cccc", "2024-02-01T00:00:00Z", "PyPI", "requests", []string{"2.19.0"}, rec(`"CVE-2018-1","PYSEC-2018-1"`))
	dbExec(`DELETE FROM osv_queries`)
	scanAdvisories("acme", "app", "test", false)
	var n int
	dbScan(`SELECT count(*) FROM repo_advisories WHERE repo = 'acme/app'`, nil, &n)
	open := repoAdvisories("acme/app", "open", 10)
	if n != 1 || len(open) != 1 || open[0].Advisory.ID != "PYSEC-2018-1" || !slices.Contains(open[0].Advisory.Aliases, "GHSA-aaaa-bbbb-cccc") || msgs != 1 {
		t.Fatalf("rows %d, open %+v, slack messages %d", n, open, msgs)
	}
}

// In a re-review, an advisory OSV now leads with another of its ids keeps the earlier finding's fingerprint, so a
// dismissal carries over instead of the finding coming back.
func TestAdvisoryFindingKeepsFingerprintAcrossIDs(t *testing.T) {
	testHome(t)
	old := &AdvisoryHit{Advisory: &Advisory{ID: "PYSEC-2018-1", Aliases: []string{"CVE-2018-1"}, Severity: "high"}, Eco: "PyPI", Package: "requests", Versions: []string{"2.19.0"}, Path: "requirements.txt", Line: 1}
	of := advisoryFinding(old, GateEnv{})
	of.Outcome = "dismissed"
	putReview(t, &Review{ID: "acme-app-1-a", Status: "done", CreatedAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
		PR: PRInfo{Owner: "acme", Repo: "app", Number: 1, HeadSHA: "a"}, Findings: []*Finding{of}})
	now := &AdvisoryHit{Advisory: &Advisory{ID: "GHSA-aaaa-bbbb-cccc", Aliases: []string{"CVE-2018-1", "PYSEC-2018-1"}, Severity: "high"}, Eco: "PyPI", Package: "requests", Versions: []string{"2.19.0"}, Path: "requirements.txt", Line: 1}
	r := &Review{ID: "acme-app-1-b", PR: PRInfo{Owner: "acme", Repo: "app", Number: 1}}
	fs := r.advisoryFindings(&prAdvisories{hits: []*AdvisoryHit{now}}, GateEnv{}, map[string]bool{})
	if len(fs) != 1 || fs[0].Fingerprint != of.Fingerprint || fs[0].Outcome != "dismissed" || fs[0].CarriedFrom != "acme-app-1-a" {
		t.Fatalf("finding %+v, want the fingerprint %s and its dismissal", fs[0], of.Fingerprint)
	}
}

func TestAdvisoryRoutes(t *testing.T) {
	testHome(t)
	updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "o/r"}} })
	dbExec(`INSERT INTO repo_advisories (repo, advisory_id, package, severity, hit) VALUES ('o/r', 'GHSA-1', 'npm:a', 'critical', $1)`,
		`{"advisory":{"id":"GHSA-1","summary":"s","severity":"critical","url":"u"},"ecosystem":"npm","package":"a","versions":["1.0.0"],"path":"package-lock.json"}`)
	got := map[string]handler{}
	advisoryRoutes(func(p string, h handler) { got[p] = h })
	req := func(method, path, body string, admin bool) (any, error) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		email := "m@acme.com"
		if admin {
			updateSettings(func(s *Settings) { s.Members = []Member{{Email: "a@acme.com", Role: "admin"}} })
			email = "a@acme.com"
		}
		r = withWho(r, &who{Email: email, Admin: admin})
		pat := method + " " + path
		for p := range got {
			if strings.HasPrefix(p, method+" ") && routeMatch(strings.TrimPrefix(p, method+" "), path, r) {
				pat = p
			}
		}
		return got[pat](httptest.NewRecorder(), r)
	}
	v, err := req("GET", "/api/repos/o/r/advisories", "", false)
	m, _ := v.(map[string]any)
	if err != nil || len(m["open"].([]RepoAdvisory)) != 1 || m["repo_enabled"] != true {
		t.Fatalf("GET: %v %+v", err, v)
	}
	if _, err := req("PUT", "/api/repos/o/r/advisories/settings", `{"enabled":false,"issues":true}`, true); err != nil {
		t.Fatal(err)
	}
	if c, _ := repoConfig("o", "r"); !c.AdvisoriesOff || !c.AdvisoryIssues {
		t.Errorf("repo settings: %+v", c)
	}
	if _, err := req("PUT", "/api/advisories/settings", `{"private":["@acme/*, github.com/acme"],"slack_channel":"C42"}`, true); err != nil {
		t.Fatal(err)
	}
	if s := getSettings(); !slices.Equal(s.AdvisoryPrivate, []string{"@acme/*", "github.com/acme"}) || s.AdvisorySlackChannel != "C42" {
		t.Errorf("settings: %v %s", s.AdvisoryPrivate, s.AdvisorySlackChannel)
	}
	v, _ = req("GET", "/api/advisories", "", false)
	if m := v.(map[string]any); m["total"].(map[string]int)["critical"] != 1 {
		t.Errorf("overview: %+v", v)
	}
}

// routeMatch sets the path values of a pattern like "/api/repos/{owner}/{name}/advisories" on r when path fits it.
func routeMatch(pattern, path string, r *http.Request) bool {
	ps, xs := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(ps) != len(xs) {
		return false
	}
	for i := range ps {
		if strings.HasPrefix(ps[i], "{") {
			continue
		}
		if ps[i] != xs[i] {
			return false
		}
	}
	for i := range ps {
		if strings.HasPrefix(ps[i], "{") {
			r.SetPathValue(strings.Trim(ps[i], "{}"), xs[i])
		}
	}
	return true
}

// The Go database rates nothing: an unrated record's GitHub alias is fetched for its rating.
func TestUnratedRecordTakesItsGitHubRating(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.add("GO-2024-3333", "2024-01-01T00:00:00Z", "Go", "golang.org/x/net", []string{"0.7.0"},
		`"aliases":["CVE-2024-45338","GHSA-w32m-9786-jp63","BIT-golang-2024-45338"],"summary":"Non-linear parsing","affected":[{"package":{"ecosystem":"Go","name":"golang.org/x/net"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"0.33.0"}]}],"ecosystem_specific":{"imports":[{"path":"golang.org/x/net/html","symbols":["Parse"]}]}}]`)
	f.add("GHSA-w32m-9786-jp63", "2024-01-01T00:00:00Z", "Go", "golang.org/x/net", nil,
		`"aliases":["CVE-2024-45338","GO-2024-3333"],"summary":"Non-linear parsing in x/net/html","database_specific":{"severity":"MODERATE"},"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:H"}],"affected":[{"package":{"ecosystem":"Go","name":"golang.org/x/net"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"0.33.0"}]}]}]`)
	d := Dep{Eco: "Go", Name: "golang.org/x/net", Version: "0.7.0"}
	m, err := osvMatches(context.Background(), []Dep{d})
	if err != nil {
		t.Fatal(err)
	}
	g := groupAdvisories(d, m[d.key()])
	if len(g) != 1 || g[0].ID != "GHSA-w32m-9786-jp63" || g[0].Severity != "medium" || g[0].Score != 7.5 || !g[0].Rated || len(g[0].Imports) != 1 ||
		slices.Contains(g[0].Aliases, "BIT-golang-2024-45338") || g[0].Fixed != "0.33.0" {
		t.Errorf("joined: %+v", g)
	}
}

func goStdRec(pkg, sym, fixed string, aliases string) string {
	return `"aliases":[` + aliases + `],"summary":"Bug in ` + pkg + `","affected":[{"package":{"ecosystem":"Go","name":"stdlib"},
		"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"` + fixed + `"}]}],
		"ecosystem_specific":{"imports":[{"path":"` + pkg + `","symbols":["` + sym + `"]}]}}]`
}

// Go's standard library and toolchain, from go.mod's go and toolchain lines: advisories in packages nothing imports
// dropped, the rest folded into one finding per Go version, with the CVE first.
func TestGoStdlibAndToolchainAdvisories(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.add("GO-2024-0001", "2024-01-01T00:00:00Z", "Go", "stdlib", []string{"1.22.1"}, goStdRec("net/http", "Server.Serve", "1.22.2", `"CVE-2024-0001"`))
	f.add("GO-2024-0002", "2024-01-01T00:00:00Z", "Go", "stdlib", []string{"1.22.1"}, goStdRec("crypto/x509", "Certificate.Verify", "1.22.5", `"CVE-2024-0002"`))
	f.add("GO-2024-0003", "2024-01-01T00:00:00Z", "Go", "stdlib", []string{"1.22.1"}, goStdRec("net/mail", "ParseAddress", "1.22.3", `"CVE-2024-0003"`))
	f.add("GO-2024-0009", "2024-01-01T00:00:00Z", "Go", "toolchain", []string{"1.22.1"},
		`"aliases":["CVE-2024-0009"],"summary":"Code execution in cmd/go","affected":[{"package":{"ecosystem":"Go","name":"toolchain"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.22.3"}]}],"ecosystem_specific":{"imports":[{"path":"cmd/go"}]}}]`)
	dbExec(`INSERT INTO graph_state (repo, head, built_at) VALUES ('o/r', 'abc', now())`)
	for _, r := range [][4]any{{"srv/main.go", 3, "", "import"}, {"srv/tls.go", 4, "", "import"}, {"srv/main.go", 20, "Serve", "call"}} {
		spec := map[string]string{"srv/main.go": "go:net/http", "srv/tls.go": "go:crypto/x509"}[r[0].(string)]
		if r[3] == "call" {
			spec = ""
		}
		dbExec(`INSERT INTO code_refs (repo, path, line, to_name, kind, spec) VALUES ('o/r', $1, $2, $3, $4, $5)`, r[0], r[1], r[2], r[3], spec)
	}
	ch := []depChange{{Path: "go.mod", Base: []byte("module x\n\ngo 1.22.0\n"), Head: []byte("module x\n\ngo 1.22.0\n\ntoolchain go1.22.1\n")}}
	res := checkPRAdvisories(context.Background(), "o", "r", ch, []string{"go.mod"})
	if !res.ran() || len(res.hits) != 2 {
		t.Fatalf("hits: %+v", res)
	}
	var std, tool *AdvisoryHit
	for _, h := range res.hits {
		map[string]func(){"stdlib": func() { std = h }, "toolchain": func() { tool = h }}[h.Package]()
	}
	if std.Advisory.ID != "GO-2024-0001" || len(std.More) != 1 || std.More[0].ID != "GO-2024-0002" || std.Reach.State != "called" ||
		std.Line != 5 || std.Approx || std.fixAll() != "1.22.5" {
		t.Errorf("stdlib: %+v reach %+v more %d (net/mail isn't imported: dropped)", std, std.Reach, len(std.More))
	}
	if tool.Reach.State != "unknown" || !strings.Contains(tool.Reach.Note, "go command") {
		t.Errorf("toolchain: %+v", tool.Reach)
	}
	env := GateEnv{Diff: map[string]map[int]int{"go.mod": {5: 1}}}
	fd := advisoryFinding(std, env)
	if fd.Title != "Go standard library 1.22.1 has 2 known vulnerabilities, among them CVE-2024-0001 / GO-2024-0001 (Bug in net/http)" || !fd.InDiff || fd.Line != 5 {
		t.Errorf("title %q in diff %v line %d", fd.Title, fd.InDiff, fd.Line)
	}
	for _, s := range []string{"Fix: upgrade Go to 1.22.5 or later (fixes all 2", "[CVE-2024-0002 / GO-2024-0002]", "`crypto/x509`", "vulnerable function called: Serve at srv/main.go:20"} {
		if !strings.Contains(fd.Body, s) {
			t.Errorf("body lacks %q:\n%s", s, fd.Body)
		}
	}
	// the same Go version, another review: the same finding, whichever advisory leads
	if advisoryFinding(tool, env).Fingerprint == fd.Fingerprint || fd.Fingerprint != fingerprint("advisory:Go:stdlib", "1.22.1") {
		t.Error("one fingerprint per Go module and version")
	}
	// main: per advisory, the unimported one dropped
	old := advisoryFiles
	advisoryFiles = func(string, string, bool) (string, map[string][]byte, error) {
		return "abc", map[string][]byte{"go.mod": ch[0].Head}, nil
	}
	defer func() { advisoryFiles = old }()
	updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "o/r"}} })
	if _, err := scanAdvisories("o", "r", "test", true); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, x := range repoAdvisories("o/r", "open", 10) {
		ids = append(ids, x.Advisory.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"GO-2024-0001", "GO-2024-0002", "GO-2024-0009"}) {
		t.Errorf("main: %v", ids)
	}
}

// GitHub Actions: OSV.dev doesn't match their tags, so the package is asked for once and the ranges compared here;
// a moving tag (v4) already has a fix released in its line.
func TestGitHubActionsAdvisories(t *testing.T) {
	testHome(t)
	f := newFakeOSV(t)
	f.add("GHSA-mrrh-fwg8-r2c3", "2025-03-15T00:00:00Z", "GitHub Actions", "tj-actions/changed-files", []string{""},
		`"aliases":["CVE-2025-30066"],"summary":"tj-actions/changed-files leaks secrets","database_specific":{"severity":"HIGH"},
		"affected":[{"package":{"ecosystem":"GitHub Actions","name":"tj-actions/changed-files"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"46.0.1"}]}]}]`)
	f.add("GHSA-cache", "2024-01-01T00:00:00Z", "GitHub Actions", "actions/cache", []string{""},
		`"summary":"cache poisoning","database_specific":{"severity":"MODERATE"},
		"affected":[{"package":{"ecosystem":"GitHub Actions","name":"actions/cache"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"3.0.0"},{"fixed":"3.3.2"}]}]}]`)
	deps := []Dep{
		{Eco: "GitHub Actions", Name: "tj-actions/changed-files", Version: "45.0.7"},
		{Eco: "GitHub Actions", Name: "tj-actions/changed-files", Version: "46.0.1"},
		{Eco: "GitHub Actions", Name: "actions/cache", Version: "3", Approx: true},             // v3 follows 3.x: has 3.3.2
		{Eco: "GitHub Actions", Name: "actions/cache", Version: "3.3.1"},                       // pinned before the fix
		{Eco: "GitHub Actions", Name: "tj-actions/changed-files", Version: "44", Approx: true}, // no fix in 44.x
	}
	m, err := osvMatches(context.Background(), deps)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, d := range deps {
		got[d.Name+"@"+d.Version] = len(m[d.key()])
	}
	want := map[string]int{"tj-actions/changed-files@45.0.7": 1, "tj-actions/changed-files@46.0.1": 0, "actions/cache@3": 0, "actions/cache@3.3.1": 1, "tj-actions/changed-files@44": 1}
	if !maps.Equal(got, want) {
		t.Errorf("matched %v, want %v", got, want)
	}
	slices.Sort(f.asked)
	if !slices.Equal(f.asked, []string{"GitHub Actions|actions/cache|", "GitHub Actions|tj-actions/changed-files|"}) {
		t.Errorf("asked %v: once per package, without a version", f.asked)
	}
	a := groupAdvisories(deps[0], m[deps[0].key()])[0]
	h := &AdvisoryHit{Advisory: a, Eco: "GitHub Actions", Package: "tj-actions/changed-files", Versions: []string{"45.0.7"}, Path: ".github/workflows/ci.yml", Line: 8,
		Reach: reachability("o/r", "GitHub Actions", "tj-actions/changed-files", a)}
	fd := advisoryFinding(h, GateEnv{})
	if fd.Title != "tj-actions/changed-files 45.0.7 has CVE-2025-30066 / GHSA-mrrh-fwg8-r2c3 (tj-actions/changed-files leaks secrets)" || fd.InDiff ||
		!strings.Contains(fd.Body, "runs in your CI") || !strings.Contains(fd.Body, "Fix: upgrade `tj-actions/changed-files` to 46.0.1 or later.") {
		t.Errorf("%s\n%s", fd.Title, fd.Body)
	}
}

// The cleanup drops OSV answers a day old and keeps fresh ones; cachedQueries reads fresh ones in one query.
func TestOSVQueryCacheBatchAndPrune(t *testing.T) {
	testHome(t)
	a, b := Dep{Eco: "npm", Name: "a", Version: "1.0.0"}, Dep{Eco: "npm", Name: "b", Version: "2.0.0"}
	storeQueries([]Dep{a, b, a}, [][]osvRef{{{ID: "GHSA-1"}}, {}, {{ID: "GHSA-1"}}})
	got := cachedQueries([]Dep{a, b, {Eco: "npm", Name: "c", Version: "1"}})
	if len(got) != 2 || len(got[a.key()]) != 1 || got[a.key()][0].ID != "GHSA-1" {
		t.Fatalf("cached: %+v", got)
	}
	dbExec(`UPDATE osv_queries SET fetched_at = now() - interval '2 days' WHERE name = 'a'`)
	pruneOSVQueries()
	var n int
	dbScan(`SELECT count(*) FROM osv_queries`, nil, &n)
	if n != 1 {
		t.Fatalf("%d rows after the prune, want b's", n)
	}
}

// A Go version whose lead advisory has no fix has no version that fixes them all, whatever the others say.
func TestFixAllNeedsTheLeadsFix(t *testing.T) {
	h := &AdvisoryHit{Advisory: &Advisory{ID: "GO-1"}, More: []*Advisory{{ID: "GO-2", Fixed: "1.22.5"}}}
	if got := h.fixAll(); got != "" {
		t.Fatalf("fixAll = %q with no fix for the lead", got)
	}
	h.Advisory.Fixed = "1.22.3"
	if got := h.fixAll(); got != "1.22.5" {
		t.Fatalf("fixAll = %q", got)
	}
}

// A package-lock.json of one huge line indexes in linear time, and the review never waits on the advisory check
// past a stop.
func TestAdvisoryLockfileLinearAndStoppable(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"lockfileVersion":3,"packages":{"":{"name":"x"}`)
	const n = 40000
	for i := range n {
		fmt.Fprintf(&b, `,"node_modules/p%07d":{"version":"1.0.0"}`, i)
	}
	b.WriteString("}}")
	t0 := time.Now()
	deps := parseDepFile("package-lock.json", []byte(b.String()), nil)
	if len(deps) != n || deps[n-1].Line != 1 {
		t.Fatalf("%d deps, last on line %d", len(deps), deps[len(deps)-1].Line)
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("parsing took %v: not linear", d)
	}
	li := &lineIndex{text: "a\nb\nc\nb\n"}
	if li.find("c") != 3 || li.find("b") != 4 || li.find("a") != 1 {
		t.Fatal("lineIndex lines")
	}

	testHome(t)
	block, called := make(chan struct{}), make(chan struct{})
	old := prDepChanges
	prDepChanges = func(string, string) ([]depChange, []string, error) { close(called); <-block; return nil, nil, nil }
	defer close(block)
	ctx, cancel := context.WithCancel(context.Background())
	r := &Review{ID: "adv-stop", PR: PRInfo{Owner: "o", Repo: "r"}}
	wait := r.startAdvisories(ctx, "o", "r", t.TempDir(), "HEAD")
	<-called // the check has read prDepChanges: it can be put back
	prDepChanges = old
	cancel()
	t0 = time.Now()
	wait()
	if d := time.Since(t0); d > 2*time.Second {
		t.Fatalf("waited %v after a stop", d)
	}
}
