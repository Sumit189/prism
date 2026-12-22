package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// storeReview puts a finished review in the store, as getReview would, and removes it when the test ends.
func storeReview(t *testing.T, fs ...*Finding) *Review {
	t.Helper()
	rv := &Review{ID: "o-r-7-test", Status: "done", PR: PRInfo{Owner: "o", Repo: "r", Number: 7, URL: "https://github.com/o/r/pull/7", HeadSHA: "abc"},
		Preset: &PresetInfo{Name: "standard"}, Findings: fs}
	for _, f := range fs {
		f.Comment = renderComment(f)
	}
	putReview(t, rv)
	t.Cleanup(func() { store.Lock(); delete(store.m, rv.ID); store.Unlock() })
	return rv
}

func call(t *testing.T, h http.Handler, method, path string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("X-Token", "tok")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestRecordSubmitLabelsOutcomes(t *testing.T) {
	testHome(t)
	posted := 0
	old := postReview
	defer func() { postReview = old }()
	postReview = func(gh *GH, pr PRInfo, head, event, body string, comments []map[string]any) (string, error) {
		posted++
		return "https://github.com/o/r/pull/7#review-1", nil
	}
	oldClaude := runModel
	defer func() { runModel = oldClaude }()
	runModel = func(context.Context, ModelRun, any) error { t.Fatal("submit must not call Claude"); return nil }

	f := func(id, status, sev string, inDiff bool) *Finding {
		return &Finding{ID: id, Path: "a.js", Line: 3, Severity: sev, Category: "bug", Title: "Title " + id, Body: "body " + id,
			Status: status, InDiff: inDiff, Confidence: 0.8, Fingerprint: "fp-" + id}
	}
	plain, edited, skipped, refuted, summaryOnly, dismissed := f("f1", "verified", "high", true), f("f2", "verified", "medium", true),
		f("f3", "uncertain", "low", true), f("f4", "refuted", "high", true), f("f5", "verified", "medium", false), f("f6", "verified", "low", true)
	gated := f("f7", "skipped", "low", true)
	dismissed.Outcome = "dismissed"
	rv := storeReview(t, plain, edited, skipped, refuted, summaryOnly, dismissed, gated)
	seedAdmin(t)

	h := routes("tok")
	code, out := call(t, h, "POST", "/api/reviews/"+rv.ID+"/submit", map[string]any{"event": "REQUEST_CHANGES", "body": "sum",
		"comments": []map[string]string{{"finding_id": "f1", "body": plain.Comment}, {"finding_id": "f2", "body": "My own words about this bug."}, {"finding_id": "f7", "body": gated.Comment}}})
	if code != 200 || posted != 1 || out["url"] == nil {
		t.Fatalf("submit: %d %v", code, out)
	}
	want := map[string]string{"f1": "posted", "f2": "posted_edited", "f3": "skipped", "f4": "", "f5": "", "f6": "dismissed", "f7": "posted"}
	for _, x := range rv.Findings {
		if x.Outcome != want[x.ID] {
			t.Errorf("%s outcome = %q, want %q", x.ID, x.Outcome, want[x.ID])
		}
	}
	if edited.EditRatio <= 0 || edited.EditRatio > 1 || plain.EditRatio != 0 {
		t.Errorf("edit ratios: plain %v edited %v", plain.EditRatio, edited.EditRatio)
	}
	if rv.Submitted == nil || rv.Submitted.Event != "REQUEST_CHANGES" {
		t.Errorf("submitted = %+v", rv.Submitted)
	}
	ds := loadDecisions("o/r", time.Time{})
	if len(ds) != 4 { // f1, f2, f3, f7: refuted, summary-only and already-dismissed findings get no new row
		t.Fatalf("decisions = %+v", ds)
	}
	for _, d := range ds {
		if d.Event != "REQUEST_CHANGES" || d.Preset != "standard" || d.ReviewID != rv.ID || d.HeadSHA != "abc" || d.Outcome != want[d.FindingID] {
			t.Errorf("decision row %+v", d)
		}
	}
	// Submit again: earlier posts are still on GitHub and keep their label; the latest row per finding wins.
	call(t, h, "POST", "/api/reviews/"+rv.ID+"/submit", map[string]any{"event": "COMMENT", "body": "sum", "comments": []map[string]string{}})
	latest := latestDecisions(loadDecisions("o/r", time.Time{}))
	if st := categoryStats(latest)["bug"]; len(latest) != 4 || st.Skipped != 1 || st.Posted != 3 || st.Edited != 1 {
		t.Errorf("after resubmit: %+v", categoryStats(latest))
	}
}

func TestDismissAndTeachWithFindingID(t *testing.T) {
	testHome(t)
	fl := &Finding{ID: "f1", Path: "api/services/A.js", Line: 9, Severity: "high", Category: "security", Title: "Card number logged", Body: "b",
		Status: "uncertain", InDiff: true, Fingerprint: "fpx",
		Flow: &Flow{Source: FlowStep{Label: "SENSITIVE.payment", Path: "api/services/A.js", Line: 4, Code: "const a = user.cardNumber;"}, Sink: FlowStep{Kind: "log", Path: "api/services/A.js", Line: 9}}}
	rv := storeReview(t, fl)
	seedAdmin(t)
	h := routes("tok")

	code, out := call(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", map[string]string{"kind": "wrong", "note": "sanitized by `UtilService.redact` before logging", "finding_id": "f1"})
	if code != 200 || !strings.Contains(out["proposed"].(string), "## sanitizer UtilService.redact") || !strings.Contains(out["proposed"].(string), "covers: log") {
		t.Fatalf("learn: %d %v", code, out)
	}
	if fl.Outcome != "dismissed" {
		t.Errorf("outcome = %q", fl.Outcome)
	}
	ds := loadDecisions("o/r", time.Time{})
	if len(ds) != 1 || ds[0].Outcome != "dismissed" || ds[0].Reason == "" || len(ds[0].Proposed) != 1 || ds[0].Proposed[0].Status != "proposed" {
		t.Errorf("decision = %+v", ds)
	}
	learn := rulesOf("o", "r")
	for _, want := range []string{"sanitized by", "from https://github.com/o/r/pull/7", "fp=fpx", "cat=security", "at=20"} {
		if !strings.Contains(learn, want) {
			t.Errorf("learning line lacks %q: %s", want, learn)
		}
	}
	// Without finding_id it is refused (rules are an admin's to write, or taught through a finding); a bypass needs a
	// reason, and a finding already set aside is refused (no second decision or rule).
	if code, _ := call(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", map[string]string{"text": "plain learning"}); code != 400 {
		t.Errorf("plain learn: %d", code)
	}
	if code, _ := call(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", map[string]string{"finding_id": "f9"}); code != 400 {
		t.Errorf("unknown finding: %d", code)
	}
	if code, _ := call(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", map[string]string{"finding_id": "f1"}); code != 400 {
		t.Errorf("bypass without a reason: %d", code)
	}
	before := rulesOf("o", "r")
	if code, _ := call(t, h, "POST", "/api/reviews/"+rv.ID+"/learn", map[string]string{"finding_id": "f1", "kind": "na", "note": "again"}); code != 409 || rulesOf("o", "r") != before {
		t.Errorf("bypass twice: %d, learning file changed", code)
	}
	code, out = call(t, h, "GET", "/api/stats?repo=o/r", nil)
	if code != 200 || out["decisions"].(float64) != 1 {
		t.Errorf("stats: %d %v", code, out)
	}
	if code, _ := call(t, h, "GET", "/api/stats?repo=nope", nil); code != 400 {
		t.Errorf("stats with a malformed repo: %d", code)
	}
}

// A comment prism already withdrew (conceded: it agreed it was wrong) is settled: Bypass refuses it, records no
// second decision that disagrees, and leaves the finding as it was.
func TestBypassRefusesAConcededFinding(t *testing.T) {
	testHome(t)
	fl := &Finding{ID: "f1", Path: "a.js", Line: 2, Severity: "medium", Category: "bug", Title: "T", Body: "b", Status: "verified",
		InDiff: true, Fingerprint: "fpc", Outcome: "conceded", Talk: &Talk{Verdict: "agree", Resolved: true}}
	rv := storeReview(t, fl)
	seedAdmin(t)
	code, out := call(t, routes("tok"), "POST", "/api/reviews/"+rv.ID+"/learn", map[string]string{"finding_id": "f1", "kind": "accepted", "note": "fine here"})
	if code != 409 {
		t.Fatalf("bypass of a conceded finding: %d %v", code, out)
	}
	if fl.Bypassed != nil || fl.Accepted || fl.Outcome != "conceded" {
		t.Fatalf("the finding changed: %+v", fl)
	}
	if ds := loadDecisions("o/r", time.Time{}); len(ds) != 0 {
		t.Fatalf("decisions recorded: %+v", ds)
	}
}

// Without a repo, /api/stats sums every repository in one pass, not only the first ten, and leaves out old rows.
func TestStatsForEveryRepository(t *testing.T) {
	testHome(t)
	for i := 0; i < 12; i++ {
		repo := fmt.Sprintf("Acme/Svc%02d", i)
		ds := decisionsOf("bug", "medium", 1, 2)
		for j := range ds {
			ds[j].Repo, ds[j].ReviewID = repo, "rv"+strconv.Itoa(i)
		}
		ds[1].Outcome = "conceded"
		if err := appendDecisions(repo, ds...); err != nil {
			t.Fatal(err)
		}
	}
	old := Decision{At: time.Now().AddDate(0, 0, -100).Format(time.RFC3339), Repo: "acme/old", ReviewID: "x", Fingerprint: "y", Category: "bug", Outcome: "posted"}
	if err := appendDecisions("acme/old", old); err != nil {
		t.Fatal(err)
	}
	code, out := call(t, routes("tok"), "GET", "/api/stats", nil)
	if code != 200 {
		t.Fatalf("stats: %d %v", code, out)
	}
	var st AllStats
	b, _ := json.Marshal(out)
	json.Unmarshal(b, &st)
	if st.Decisions != 24 || len(st.ByRepo) != 12 || st.Total.Surfaced != 24 || st.Total.Posted != 24 || st.Total.Conceded != 12 {
		t.Fatalf("totals = %+v", st)
	}
	if len(st.Categories) != 1 || st.Categories[0].Category != "bug" || st.Categories[0].Surfaced != 24 {
		t.Errorf("categories = %+v", st.Categories)
	}
	if r := st.ByRepo[11]; r.Repo != "Acme/Svc11" || r.Decisions != 2 || r.Total.Posted != 2 {
		t.Errorf("by_repo[11] = %+v", r)
	}
}

func decisionsOf(cat, sev string, posted, total int) []Decision {
	var ds []Decision
	for i := 0; i < total; i++ {
		out := "skipped"
		if i < posted {
			out = "posted"
		}
		ds = append(ds, Decision{ReviewID: "r", Fingerprint: cat + string(rune('a'+i)), Category: cat, Severity: sev, Outcome: out})
	}
	return ds
}

func TestCategoryPriorsAndDemotion(t *testing.T) {
	ds := append(append(decisionsOf("tests", "medium", 1, 8), decisionsOf("bug", "medium", 7, 10)...), decisionsOf("security", "high", 0, 9)...)
	ds = append(ds, decisionsOf("data", "low", 0, 7)...) // under 8 decisions: neutral
	st := categoryStats(ds)
	if st["tests"].Demote != "you post these rarely (1/8)" || st["bug"].Prior != 1.2 || st["data"].Demote != "" || st["data"].Prior != 1 {
		t.Fatalf("stats = %+v", st)
	}
	fs := []*Finding{
		{ID: "f1", Severity: "medium", Category: "tests", Status: "verified", InDiff: true, Confidence: 0.9},
		{ID: "f2", Severity: "high", Category: "security", Status: "verified", InDiff: true, Confidence: 0.9}, // demoted category, but never auto-demoted
		{ID: "f3", Severity: "medium", Category: "security", Status: "verified", InDiff: true, Confidence: 0.9},
		{ID: "f4", Severity: "medium", Category: "bug", Status: "verified", InDiff: true, Confidence: 0.5},
	}
	var s Stats
	finalize(fs, &s, st)
	by := map[string]*Finding{}
	for _, f := range fs {
		by[f.ID] = f
	}
	if by["f1"].Selected || !strings.Contains(by["f1"].VerifierReason, "you post these rarely (1/8)") || !by["f2"].Selected || by["f3"].Selected || !by["f4"].Selected {
		t.Errorf("selection: %+v %+v %+v %+v", by["f1"], by["f2"], by["f3"], by["f4"])
	}
	if strings.Contains(by["f1"].Comment, "rarely") {
		t.Error("the demotion note must not reach the posted comment")
	}
	// the 1.2 prior lifts a medium bug at 0.5 confidence above a medium security finding at 0.5
	if rank(&Finding{Severity: "medium", Status: "verified", Confidence: 0.5}, st["bug"].Prior) <= rank(&Finding{Severity: "medium", Status: "verified", Confidence: 0.5}, st["security"].Prior) {
		t.Error("prior not applied in rank")
	}
}

func TestDismissalSimilarityGate(t *testing.T) {
	tree, mb := fixtureRepo(t, map[string]string{"a.js": "x\n"}, map[string]string{"a.js": "x\nconsole.log(err)\n"})
	files := parseDiff(mustGit(t, tree, "diff", mb, "HEAD"))
	mk := func() *Finding {
		return &Finding{ID: "f1", Path: "a.js", Line: 2, Severity: "medium", Category: "convention", Title: "Use the app logger instead of console.log",
			Body: "console.log bypasses the logger", Confidence: 0.9, Status: "pending", InDiff: true, Fingerprint: "x"}
	}
	past := Decision{Category: "convention", Title: "Use the app logger instead of console.log", Text: "console.log bypasses the logger config", Outcome: "dismissed"}
	other := Decision{Category: "bug", Title: "Use the app logger instead of console.log", Text: "console.log bypasses the logger", Outcome: "dismissed"}
	env := newGateEnv(tree, mb, files, nil, presets["standard"])
	for n, ds := range map[int][]Decision{1: {past, other}, 2: {past, past}} {
		env.Dismissed = ds
		f := mk()
		var st Stats
		verify := gate([]*Finding{f}, env, &st)
		if n == 2 && (len(verify) != 0 || f.Status != "skipped" || !strings.Contains(f.VerifierReason, "Matches 2 past dismissals")) {
			t.Errorf("two similar dismissals: %+v", f)
		}
		if n == 1 && len(verify) != 1 {
			t.Errorf("one same-category dismissal must not gate: %+v", f)
		}
	}
	// two members' "Accepted risk" bypasses of a medium security finding don't stop the next one being verified:
	// security and data lessons are an admin's to teach (protectedLesson)
	sec := func() *Finding {
		f := mk()
		f.Category, f.Title, f.Body = "security", "User input reaches the SQL query unescaped", "the id is concatenated into the query"
		return f
	}
	acc := Decision{Category: "security", Title: "User input reaches the SQL query unescaped", Text: "the id is concatenated into the query", Outcome: "accepted", Source: "bypass"}
	env.Dismissed = []Decision{acc, acc}
	if f := sec(); len(gate([]*Finding{f}, env, &Stats{})) != 1 || f.Status == "skipped" {
		t.Errorf("a medium security finding skipped after two member bypasses: %+v", f)
	}
	// a finding dismissed in an earlier review of this PR is not raised again
	env.Dismissed, env.Previous = nil, map[string]prevFinding{"x": {Review: "old", Status: "dismissed"}}
	f := mk()
	var st Stats
	if gate([]*Finding{f}, env, &st); f.Status != "skipped" || !strings.Contains(f.VerifierReason, "Already dismissed") {
		t.Errorf("previously dismissed: %+v", f)
	}
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func TestAddressed(t *testing.T) {
	var lines []string
	for i := 1; i <= 30; i++ {
		lines = append(lines, "line "+itoa(i))
	}
	base := strings.Join(lines, "\n") + "\n"
	tree, _ := fixtureRepo(t, map[string]string{"a.js": base}, map[string]string{"b.js": "b\n"})
	from := mustGit(t, tree, "rev-parse", "HEAD")
	lines[9] = "line 10 fixed"
	os.WriteFile(filepath.Join(tree, "a.js"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	mustGit(t, tree, "commit", "-qam", "fix")
	to := mustGit(t, tree, "rev-parse", "HEAD")
	for _, c := range []struct {
		start, line int
		want        bool
	}{{0, 10, true}, {9, 11, true}, {0, 11, false}, {0, 12, false}, {7, 8, false}, {0, 3, false}, {20, 25, false}} {
		// a neighbour's fix is not this comment's fix (E2E: one changed line marked three findings addressed)
		if got := addressed(tree, "a.js", c.start, c.line, from, to); got != c.want {
			t.Errorf("addressed(%d-%d) = %v", c.start, c.line, got)
		}
	}
	// a guard inserted right above the commented line addresses it, and only it
	lines = append(lines[:19], append([]string{"if (!x) return;"}, lines[19:]...)...)
	os.WriteFile(filepath.Join(tree, "a.js"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	mustGit(t, tree, "commit", "-qam", "guard")
	to2 := mustGit(t, tree, "rev-parse", "HEAD")
	if !addressed(tree, "a.js", 0, 20, to, to2) || addressed(tree, "a.js", 0, 19, to, to2) || addressed(tree, "a.js", 0, 22, to, to2) {
		t.Error("insertion above line 20")
	}
	if addressed(tree, "a.js", 0, 10, to, to) {
		t.Error("same head is never addressed")
	}
	// markAddressed relabels a posted finding of an earlier review and appends a decision
	testHome(t)
	f := &Finding{ID: "f1", Path: "a.js", Line: 10, Severity: "medium", Category: "bug", Title: "t", Status: "verified", InDiff: true, Fingerprint: "fa", Outcome: "posted"}
	rv := storeReview(t, f)
	rv.PR.HeadSHA, rv.Submitted = from, &Submitted{URL: "u"}
	markAddressed(tree, "o", "r", 7, to, "other")
	if f.Outcome != "addressed" {
		t.Errorf("outcome = %q", f.Outcome)
	}
	if st := categoryStats(latestDecisions(loadDecisions("o/r", time.Time{}))); st["bug"].Addressed != 1 || st["bug"].Posted != 1 {
		t.Errorf("stats = %+v", st)
	}
}

func TestProposalsFromDecision(t *testing.T) {
	fl := &Finding{Path: "a.js", Line: 9, Flow: &Flow{Source: FlowStep{Label: "SENSITIVE.payment", Path: "a.js", Line: 3, Code: "const t = order.cardNumber;"}, Sink: FlowStep{Kind: "internal_api", Path: "a.js", Line: 9}}}
	d := Decision{Repo: "o/r"}
	if ps := proposalsFromDecision(d, fl, "this is intended: the billing service is inside our boundary"); len(ps) != 1 || ps[0].Kind != "allow" || ps[0].Name != "SENSITIVE.payment -> internal_api" {
		t.Errorf("intended: %+v", ps)
	}
	if ps := proposalsFromDecision(d, fl, "not sensitive, it is a template id"); len(ps) != 1 || ps[0].Kind != "data_class" || ps[0].Object != "SENSITIVE.payment" {
		t.Errorf("not sensitive: %+v", ps)
	}
	if ps := proposalsFromDecision(d, &Finding{Path: "a.js", Line: 2}, "Sanitised via LogUtil.scrub"); len(ps) != 1 || ps[0].Name != "LogUtil.scrub" || ps[0].Attrs["note"] == "" {
		t.Errorf("sanitized: %+v", ps)
	}
	if ps := proposalsFromDecision(d, &Finding{}, "just noise"); len(ps) != 0 {
		t.Errorf("no proposal expected: %+v", ps)
	}
	snip := seedSnippet(proposalsFromDecision(d, fl, "intended"))
	if facts := parseSeed(snip, "o/r"); len(facts) != 1 || facts[0].Kind != "allow" {
		t.Errorf("seed snippet must parse as a seed: %q -> %+v", snip, facts)
	}
}

// prism posts as the bot or the operator, never as the member: only an admin may approve or request changes, and
// only a finished review that is not an eval replay can be posted.
func TestSubmitNeedsAdminForApproveAndAFinishedReview(t *testing.T) {
	h := authServer(t)
	posted := 0
	old := postReview
	t.Cleanup(func() { postReview = old })
	postReview = func(gh *GH, pr PRInfo, head, event, body string, comments []map[string]any) (string, error) {
		posted++
		return "https://github.com/o/r/pull/7#review-1", nil
	}
	rv := storeReview(t, &Finding{ID: "f1", Path: "a.js", Line: 3, Severity: "high", Category: "bug", Title: "T", Body: "b", Status: "verified", InDiff: true})
	fakeGoogle(t, "ana@example.com", "example.com")
	do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"sec","domains":["example.com"]}}`, map[string]string{"X-Token": "tok"})
	_, cookie := login(t, h)
	member := map[string]string{"Cookie": cookie, "X-Prism": "1"}
	sub := func(event string, hdr map[string]string) int {
		return do(t, h, "POST", "/api/reviews/"+rv.ID+"/submit", `{"event":"`+event+`","body":"LGTM","comments":[]}`, hdr).Code
	}
	for _, ev := range []string{"APPROVE", "REQUEST_CHANGES"} {
		if code := sub(ev, member); code != 403 || posted != 0 {
			t.Fatalf("member %s: %d (posted %d)", ev, code, posted)
		}
	}
	for _, st := range []string{"running", "error"} { // still running, or stopped
		rv.mu.Lock()
		rv.Status = st
		rv.mu.Unlock()
		if code := sub("COMMENT", member); code != 409 || posted != 0 {
			t.Fatalf("submit of a %s review: %d (posted %d)", st, code, posted)
		}
	}
	rv.mu.Lock()
	rv.Status, rv.Replay = "done", true
	rv.mu.Unlock()
	if code := sub("APPROVE", map[string]string{"X-Token": "tok"}); code != 409 || posted != 0 {
		t.Fatalf("submit of a replay: %d", code)
	}
	rv.mu.Lock()
	rv.Replay = false
	rv.mu.Unlock()
	if code := sub("COMMENT", member); code != 200 || posted != 1 {
		t.Fatalf("member comment on a finished review: %d (posted %d)", code, posted)
	}
}

// "Carried by the summary" is summaryEntry's rule: an unconfirmed cross-repo finding is not in the summary, so it
// is a choice the user makes like any other.
func TestInSummaryOnlyFollowsSummaryEntry(t *testing.T) {
	for _, f := range []*Finding{
		{Status: "verified"}, {Status: "verified", InDiff: true}, {Status: "uncertain", Severity: "high"},
		{Status: "uncertain", Severity: "high", Repo: "acme/server"}, {Status: "uncertain", Severity: "low"}, {Status: "refuted"},
	} {
		if got, want := inSummaryOnly(f), !f.InDiff && summaryEntry(f) != ""; got != want {
			t.Errorf("%+v: %v, want %v", f, got, want)
		}
	}
	if inSummaryOnly(&Finding{Status: "uncertain", Severity: "high", Repo: "acme/server"}) {
		t.Error("a cross-repo unconfirmed finding counted as in the summary")
	}
}

// A finding only the summary carries (verified, outside the diff), bypassed before the review is posted, leaves the
// summary: it stays visible in prism as discarded, and the summary prism posts doesn't say it.
func TestBypassLeavesSummary(t *testing.T) {
	testHome(t)
	f := &Finding{ID: "f1", Path: "api/a.go", Line: 3, Severity: "medium", Category: "bug", Title: "Retry loop never ends", Body: "b",
		Status: "verified", Fingerprint: "fps"}
	rv := storeReview(t, f)
	rv.mu.Lock()
	rv.SummaryBody = renderBody(rv)
	rv.mu.Unlock()
	if !strings.Contains(rv.SummaryBody, "Retry loop never ends") {
		t.Fatalf("the summary doesn't carry it: %s", rv.SummaryBody)
	}
	seedAdmin(t)
	if code, out := call(t, routes("tok"), "POST", "/api/reviews/"+rv.ID+"/learn", map[string]any{"finding_id": "f1", "kind": "notours"}); code != 200 {
		t.Fatalf("bypass: %d %v", code, out)
	}
	rv.mu.Lock()
	defer rv.mu.Unlock()
	if strings.Contains(rv.SummaryBody, "Retry loop never ends") || f.Outcome != "accepted" || f.Bypassed == nil {
		t.Fatalf("after the bypass: outcome %q, summary %s", f.Outcome, rv.SummaryBody)
	}
}
