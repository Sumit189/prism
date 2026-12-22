package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// asPublic: this test runs as the public build (TestMain runs everything else as a company build: no footer, no
// anonymous stats).
func asPublic(t *testing.T) { asLicensee(t, "") }

// asLicensee: this test runs as a build made with -X main.licensee=name ("" the public build).
func asLicensee(t *testing.T, name string) {
	t.Helper()
	old := licensee
	licensee = name
	t.Cleanup(func() { licensee = old })
}

// The reminder past free use (with the pricing link), and a newer prism when the stats' answer named one.
func TestLicenseWarnings(t *testing.T) {
	asPublic(t)
	has := func(ws []licenseWarning, text, url string) bool {
		return slices.ContainsFunc(ws, func(w licenseWarning) bool { return strings.Contains(w.Text, text) && w.URL == url })
	}
	if ws := licenseWarnings(licenseUsage{Authors: freeUseAuthors}, ""); len(ws) != 0 {
		t.Fatalf("free use at %d authors: %+v", freeUseAuthors, ws)
	}
	ws := licenseWarnings(licenseUsage{Authors: 6}, "")
	if len(ws) != 1 || ws[0].Level != "warning" || !has(ws, "This prism has 6 active PR authors on private repositories in the last 30 days. Production use by organizations with more than 5 active PR authors on private repositories needs a commercial license — contact us.", pricingURL) {
		t.Fatalf("over 5: %+v", ws)
	}
	old := version
	t.Cleanup(func() { version = old })
	version = "1.2.0"
	if ws := licenseWarnings(licenseUsage{}, "1.3.0"); len(ws) != 1 || ws[0].Level != "info" || !has(ws, "prism 1.3.0 is available (this is 1.2.0).", releasesURL) {
		t.Fatalf("a newer prism: %+v", ws)
	}
	for _, latest := range []string{"", "1.2.0", "1.1.9", "garbage"} {
		if ws := licenseWarnings(licenseUsage{}, latest); len(ws) != 0 {
			t.Fatalf("latest %q: %+v", latest, ws)
		}
	}
	version = "dev"
	if ws := licenseWarnings(licenseUsage{}, "9.9.9"); len(ws) != 0 {
		t.Fatalf("a dev build: %+v", ws)
	}
	version = "1.2.0"
	asLicensee(t, "Acme Corp")
	if ws := licenseWarnings(licenseUsage{Authors: 500}, "1.3.0"); len(ws) != 0 || overFreeUse(licenseUsage{Authors: 500}) {
		t.Fatalf("a company build: %+v", ws)
	}
}

func stubVisibility(t *testing.T) {
	t.Helper()
	old := repoVisibility
	repoVisibility = func(o, n string) (string, error) {
		if strings.HasPrefix(n, "pub") {
			return "public", nil
		}
		return "private", nil
	}
	t.Cleanup(func() { repoVisibility = old })
}

func seedReviewBy(t *testing.T, repo, author string, ago time.Duration) {
	t.Helper()
	id := fmt.Sprintf("lic-%s-%d", author, time.Now().UnixNano())
	if err := dbExec(`INSERT INTO reviews (id, repo, number, status, created_at, card, doc, author) VALUES ($1, $2, 1, 'done', $3, '{}', '{}', $4)`,
		id, strings.ToLower(repo), time.Now().Add(-ago), author); err != nil {
		t.Fatal(err)
	}
}

// prBy is a pull request as prOpen gives it, by author, without its repository (its visibility unknown).
func prBy(login string) *ghPR {
	pr := &ghPR{}
	pr.User.Login = login
	return pr
}

// prIn is prBy with the repository GitHub gave with the pull request, and its visibility.
func prIn(login, full string, private bool) *ghPR {
	pr := prBy(login)
	pr.Base.Repo.FullName, pr.Base.Repo.Private = full, private
	return pr
}

// The public build always ends its summaries with the "Reviewed by prism" line, put there when prism posts (never
// stored with the review); there is no setting that turns it off. A company build never adds it, and takes out one the
// text the browser sends back still carries.
func TestLicenseFooter(t *testing.T) {
	asPublic(t)
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	r := &Review{Summary: "Looks fine."}
	r.PR.HeadSHA = "abc1234"
	if b := renderBody(r); strings.Contains(b, "prismreview.dev") {
		t.Fatalf("the stored summary carries the footer:\n%s", b)
	}
	if b := renderSticky(r, time.Now()); strings.Count(b, freeFooter) != 1 {
		t.Fatalf("sticky without the footer:\n%s", b)
	}
	var posted []string
	old := postReview
	t.Cleanup(func() { postReview = old })
	postReview = func(_ *GH, _ PRInfo, _, _, body string, _ []map[string]any) (string, error) {
		posted = append(posted, body)
		return "https://github.com/o/r/pull/7#review-1", nil
	}
	post := func(body string) string {
		t.Helper()
		if _, err := submitReview(storeReview(t), "COMMENT", body, map[string]string{}, false); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(posted[len(posted)-1], "\n"+reviewMarker("o-r-7-test")) // the outbox's marker (recovery.go)
	}
	stale := "Summary.\n\n" + freeFooter + "\n" // sent back by the browser
	if b := post(stale); b != "Summary.\n\n"+freeFooter {
		t.Fatalf("post: %q", b)
	}
	if b := post("Edited: the line deleted."); b != "Edited: the line deleted.\n\n"+freeFooter {
		t.Fatalf("post without the line: %q", b)
	}
	// no switch: the old setting's name is ignored, and nothing in the settings reads as one
	do(t, h, "PUT", "/api/settings", `{"summary_footer":false,"hide_footer":true}`, tok)
	if b := post("Still on."); b != "Still on.\n\n"+freeFooter {
		t.Fatalf("the footer was turned off: %q", b)
	}
	if strings.Contains(do(t, h, "GET", "/api/settings", "", tok).Body.String(), "footer") || strings.Contains(configText("settings"), "footer") {
		t.Fatal("the settings carry a footer switch")
	}
	if v := jsonOf(t, do(t, h, "GET", "/api/license", "", tok)); v["footer"] != true || v["licensee"] != "" {
		t.Fatalf("license view: %v", v)
	}
	if me := jsonOf(t, do(t, h, "GET", "/api/me", "", tok)); me["licensee"] != "" {
		t.Fatalf("me: licensee %v", me["licensee"])
	}

	asLicensee(t, "Acme Corp")
	if b := post(stale); b != "Summary." {
		t.Fatalf("company build kept the line: %q", b)
	}
	if b := renderSticky(r, time.Now()); strings.Contains(b, "prismreview.dev") {
		t.Fatalf("company build's sticky has the footer:\n%s", b)
	}
}

// A company build (-X main.licensee): no footer, no reminder past free use, no anonymous stats, and it says who it is
// licensed to.
func TestLicenseCompanyBuild(t *testing.T) {
	asLicensee(t, " Acme Corp ")
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	got, mu := statsServer(t, func() (int, string) { return 200, `{"latest":"99.0.0"}` })
	if err := updateSettings(func(s *Settings) { s.Repos = []RepoCfg{{Repo: "acme/app", Visibility: "private"}} }); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 9; i++ {
		seedReviewBy(t, "acme/app", fmt.Sprintf("dev%d", i), time.Hour)
	}
	statsOnce()
	mu.Lock()
	n := len(*got)
	mu.Unlock()
	if n != 0 || statsEnabled() || statsStateNow().LastSent != "" {
		t.Fatalf("a company build sent anonymous stats: %d", n)
	}
	v := jsonOf(t, do(t, h, "GET", "/api/license", "", tok))
	uc := v["stats"].(map[string]any)
	if v["licensee"] != "Acme Corp" || v["footer"] != false || v["over"] != false || len(v["warnings"].([]any)) != 0 || v["authors_30d"] != 9.0 || uc["enabled"] != false {
		t.Fatalf("license view: %v", v)
	}
	me := jsonOf(t, do(t, h, "GET", "/api/me", "", tok))
	if me["licensee"] != "Acme Corp" || len(me["notices"].([]any)) != 0 {
		t.Fatalf("me: %v %v", me["licensee"], me["notices"])
	}
	if summaryFooter() != "" || withSummaryFooter("Done.") != "Done." {
		t.Fatal("a company build adds the footer")
	}
}

// The install id is made once, and only when the database has none: one that can't be read is never replaced.
func TestLicenseInstallID(t *testing.T) {
	testHome(t)
	reset := func() { installCache.Lock(); installCache.id = ""; installCache.Unlock() }
	installCache.Lock()
	was := installCache.id
	installCache.Unlock()
	t.Cleanup(func() { installCache.Lock(); installCache.id = was; installCache.Unlock() })
	reset()
	id, err := installIDErr()
	if err != nil || !strings.HasPrefix(id, "inst_") || configText("install_id") != `"`+id+`"` {
		t.Fatalf("made: %q %v (%s)", id, err, configText("install_id"))
	}
	if err := dbExec(`UPDATE config SET value = '123' WHERE key = 'install_id'`); err != nil {
		t.Fatal(err)
	}
	reset()
	if got, err := installIDErr(); err == nil {
		t.Fatalf("an unreadable id read as %q", got)
	}
	if configText("install_id") != "123" {
		t.Fatalf("an unreadable id was replaced: %s", configText("install_id"))
	}
	if err := dbExec(`UPDATE config SET value = to_jsonb($1::text) WHERE key = 'install_id'`, id); err != nil {
		t.Fatal(err)
	}
	if got, err := installIDErr(); err != nil || got != id {
		t.Fatalf("read again: %q %v", got, err)
	}
}

// Well past free use, nothing is refused: reviews start, private repositories are listed without a cap, more than
// one person signs in, and every feature works. An admin sees the reminder, and the summaries keep the footer.
func TestLicenseFreeUseNeverBlocks(t *testing.T) {
	asPublic(t)
	h, _, launched := hookEnv(t) // acme/api listed, its visibility unknown: private
	stubVisibility(t)
	tok := map[string]string{"X-Token": "tok"}
	for _, r := range []string{"acme/one", "acme/two", "acme/three", "acme/four", "acme/five", "acme/six", "acme/pubdocs"} {
		if w := do(t, h, "POST", "/api/repos", `{"repo":"`+r+`"}`, tok); w.Code != 200 {
			t.Fatalf("add %s over free use: %d %s", r, w.Code, w.Body)
		}
	}
	for i := 1; i <= 6; i++ {
		seedReviewBy(t, "acme/api", fmt.Sprintf("dev%d", i), time.Hour)
	}

	// the reminder, on the Overview (GET /api/me) and the License page
	const notice = "Production use by organizations with more than 5 active PR authors on private repositories needs a commercial license — contact us."
	me := jsonOf(t, do(t, h, "GET", "/api/me", "", tok))
	if _, ok := me["plan"]; ok || !strings.Contains(fmt.Sprint(me["notices"]), notice) || me["licensee"] != "" {
		t.Fatalf("me: %v", me)
	}
	v := jsonOf(t, do(t, h, "GET", "/api/license", "", tok))
	if v["free_authors"] != 5.0 || v["over"] != true || v["footer"] != true || !strings.Contains(fmt.Sprint(v["warnings"]), notice) ||
		!strings.Contains(fmt.Sprint(v["warnings"]), pricingURL) || v["authors_30d"] != 6.0 || v["private_repos"] != 7.0 || v["public_repos"] != 1.0 {
		t.Fatalf("license view: %v", v)
	}

	// a seventh author's pull request is reviewed, from a trigger and from the app
	oldF := fetchPR
	fetchPR = func(o, n string, num int) (*ghPR, error) { return prIn("dev7", o+"/"+n, true), nil }
	t.Cleanup(func() { fetchPR = oldF })
	var gen struct{ Secret string }
	json.Unmarshal(do(t, h, "POST", "/api/integrations/trigger-token", "", tok).Body.Bytes(), &gen)
	if w := do(t, h, "POST", "/hooks/trigger", `{"pr":"acme/api#3"}`, map[string]string{"Authorization": "Bearer " + gen.Secret}); w.Code != 202 || len(*launched) != 1 {
		t.Fatalf("a trigger over free use: %d %s (launched %d)", w.Code, w.Body, len(*launched))
	}
	if err := reviewable(Trigger{Source: "app"}, "acme", "six", 4); err != nil {
		t.Fatalf("a review from the app over free use: %v", err)
	}

	// more than one account
	if w := do(t, h, "POST", "/api/members", `{"emails":["bo@acme.com","cy@acme.com"]}`, tok); w.Code != 200 {
		t.Fatalf("add accounts: %d %s", w.Code, w.Body)
	}
	updateSettings(func(s *Settings) { s.Google.ClientID, s.Google.ClientSecret = "cid", "sec" })
	if !userAllowed(testAdmin) || !userAllowed("bo@acme.com") || !userAllowed("cy@acme.com") {
		t.Fatal("invited accounts can't sign in over free use")
	}

	// the map, its chat, map edges, the merge gate, links between repositories, dreaming and the advisory scan
	old := sched
	sched = newScheduler(defaultJobs()...)
	sched.load()
	t.Cleanup(func() { sched = old })
	for _, g := range [][3]string{
		{"GET", "/api/map", ""},
		{"GET", "/api/map/chat", ""},
		{"PUT", "/api/integrations/dream", `{"enabled":true,"hour":3}`},
		{"PUT", "/api/schedules/advisory-scan", `{"enabled":true}`},
		{"PUT", "/api/repos/acme/api", `{"auto_review":true,"gate":true,"auto_edges":true,"links":[{"repo":"acme/one","note":"shared types"}]}`},
	} {
		if w := do(t, h, g[0], g[1], g[2], tok); w.Code != 200 {
			t.Fatalf("%s %s over free use: %d %s", g[0], g[1], w.Code, w.Body)
		}
	}
	for _, p := range []string{"/api/edges/1/accept", "/api/edges/1/dismiss"} {
		if w := do(t, h, "POST", p, "", tok); w.Code == 402 {
			t.Fatalf("POST %s over free use: %d %s", p, w.Code, w.Body)
		}
	}
	if c, _ := repoConfig("acme", "api"); !c.Gate || !c.AutoEdges || len(linksOf("acme/api")) != 1 {
		t.Fatalf("the gate and links: %+v %v", c, linksOf("acme/api"))
	}
	if n := dreamNext(time.Now(), &jobState{}); n.IsZero() {
		t.Fatal("dreaming isn't due over free use")
	}
	if summaryFooter() != freeFooter {
		t.Fatal("no footer over free use")
	}
}

// Active PR authors: distinct, in the last 30 days, on listed repositories not known to be public; bots (by their
// login or GitHub's user type) left out.
func TestLicenseUsage(t *testing.T) {
	authServer(t)
	if err := updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "acme/app", Visibility: "private"}, {Repo: "acme/unknown"}, {Repo: "acme/pubsite", Visibility: "public"}}
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		seedReviewBy(t, "acme/app", fmt.Sprintf("dev%d", i), time.Hour)
	}
	seedReviewBy(t, "acme/app", "DEV1", time.Minute)          // the same person
	seedReviewBy(t, "acme/unknown", "dev5", time.Hour)        // unknown counts as private
	seedReviewBy(t, "acme/app", "dependabot[bot]", time.Hour) // a bot by its login
	seedReviewBy(t, "acme/app", "ghost", time.Hour)
	seedReviewBy(t, "acme/app", "old-timer", 40*24*time.Hour) // outside the 30 days
	for i := 1; i <= 9; i++ {
		seedReviewBy(t, "acme/pubsite", fmt.Sprintf("oss%d", i), time.Hour)
	}
	if err := dbExec(`INSERT INTO reviews (id, repo, number, status, created_at, card, doc, author) VALUES ('lic-copilot', 'acme/app', 1, 'done', now(), '{}', '{"pr":{"author_bot":true}}', 'Copilot')`); err != nil {
		t.Fatal(err) // a bot by GitHub's user type, not by its login
	}
	u, err := licenseUsageNow()
	if err != nil || u.Authors != 5 || u.PrivateRepos != 2 || u.PublicRepos != 1 {
		t.Fatalf("usage: %+v %v", u, err)
	}
}

// The visibility GitHub gives with a pull request is kept when a review starts; the cleanup job refreshes every
// listed repository; a lookup that fails never refuses adding one.
func TestLicenseLiveVisibility(t *testing.T) {
	h := authServer(t)
	stubRepoNames(t)
	tok := map[string]string{"X-Token": "tok"}
	updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "acme/one", Visibility: "private"}, {Repo: "acme/opened", Visibility: "private"},
			{Repo: "acme/closed", Visibility: "public"}, {Repo: "acme/unknown"}}
	})
	vis := func(r string) string { c, _ := repoConfig("acme", r); return c.Visibility }
	oldF := fetchPR
	t.Cleanup(func() { fetchPR = oldF })
	fetchPR = func(o, n string, num int) (*ghPR, error) { return prIn("ana", o+"/"+n, n == "closed"), nil }
	for _, r := range []string{"opened", "closed"} {
		if err := reviewable(Trigger{Source: "app"}, "acme", r, 1); err != nil {
			t.Fatalf("%s: %v", r, err)
		}
	}
	if vis("opened") != "public" || vis("closed") != "private" {
		t.Fatalf("kept from the pull request: opened %q closed %q", vis("opened"), vis("closed"))
	}

	old := repoVisibility
	t.Cleanup(func() { repoVisibility = old })
	gh := map[string]string{"one": "private", "opened": "public", "closed": "public", "unknown": "public", "docs": "public"}
	asked := map[string]int{}
	repoVisibility = func(o, n string) (string, error) { asked[n]++; return gh[n], nil }
	licensePass() // the cleanup job: every listed repository
	if vis("closed") != "public" || vis("unknown") != "public" || vis("one") != "private" || asked["one"] != 1 {
		t.Fatalf("refreshed: closed %q unknown %q one %q, asked %v", vis("closed"), vis("unknown"), vis("one"), asked)
	}

	// GitHub doesn't answer: the add goes in, unknown
	repoVisibility = func(string, string) (string, error) { return "", fmt.Errorf("GitHub is down") }
	if w := do(t, h, "POST", "/api/repos", `{"repo":"acme/docs"}`, tok); w.Code != 200 || vis("docs") != "" {
		t.Fatalf("add while GitHub can't say: %d %s (stored %q)", w.Code, w.Body, vis("docs"))
	}
	// at start only the unknown ones are asked
	clear(asked)
	repoVisibility = func(o, n string) (string, error) { asked[n]++; return gh[n], nil }
	refreshVisibility(false)
	if vis("docs") != "public" || len(asked) != 1 {
		t.Fatalf("at start: docs %q, asked %v", vis("docs"), asked)
	}
}
