package main

// Licensing, the footer and the anonymous stats. prism is source-available under the Business Source License 1.1:
// production use is free for up to freeUseAuthors active PR authors on private repositories, for public-only
// repositories and for non-profits and education; organizations past that need a commercial license, which they get
// by contacting us. The license text does the gating: prism itself never refuses anything, and every build has every
// feature. There are no license keys.
//
// The public build (licensee empty):
//   - the summaries it posts end with a "Reviewed by prism" line (freeFooter), always;
//   - admins see a reminder (never a block) once the active PR authors on private repositories pass freeUseAuthors;
//   - once a day it sends anonymous stats (stats.go): the install id, the version, the OS and architecture, and the
//     active PR authors and private repositories as ranges. Nothing else, and it can't be turned off. It is the only
//     connection prism makes to us.
//
// A company's package is the same code built with -X main.licensee=<organization> (scripts/release.sh,
// PRISM_LICENSEE): no footer, no reminder, no anonymous stats, and Settings says who it is licensed to. Nothing expires.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// freeUseAuthors: active PR authors on private repositories (last 30 days, bots excluded) that free use covers.
	// Past it an admin is reminded that production use needs a commercial license; nothing is refused.
	freeUseAuthors = 5
	authorWindow   = 30 * 24 * time.Hour

	pricingURL = "https://prismreview.dev/pricing"
	freeFooter = "<sub>Reviewed by [prism](https://prismreview.dev) · free for small teams</sub>"
)

// ---------- this install ----------

var installCache struct {
	sync.Mutex
	id string
}

// installIDErr is this prism's id, made once and kept in the database (config install_id): random, it names this
// install in the anonymous stats and nothing else. A new id is made only when the database truly has none; one that
// can't be read is an error, never a new id (that would count one install as two). It is cached once read back from
// the database.
func installIDErr() (string, error) {
	installCache.Lock()
	defer installCache.Unlock()
	if installCache.id != "" {
		return installCache.id, nil
	}
	id, err := readInstallID()
	if err != nil && !noRows(err) {
		return "", err
	}
	if err != nil { // none yet: make it
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		if err := dbExec(`INSERT INTO config (key, value) VALUES ('install_id', to_jsonb($1::text)) ON CONFLICT (key) DO NOTHING`,
			"inst_"+hex.EncodeToString(b)); err != nil {
			return "", err
		}
		if id, err = readInstallID(); err != nil { // another process may have made it first: the stored one counts
			return "", err
		}
	}
	installCache.id = id
	return id, nil
}

// readInstallID reads config install_id: pgx.ErrNoRows when there is none.
func readInstallID() (string, error) {
	var b []byte
	if err := dbScan(`SELECT value FROM config WHERE key = 'install_id'`, nil, &b); err != nil {
		return "", err
	}
	var id string
	if err := json.Unmarshal(b, &id); err != nil || id == "" {
		return "", fmt.Errorf("the install id stored in the database can't be read")
	}
	return id, nil
}

// ---------- the footer ----------

// buildLicensee is who this build is licensed to (main.licensee, set at build time): "" for the public build.
func buildLicensee() string { return strings.TrimSpace(licensee) }

// companyBuild: a company's own package.
func companyBuild() bool { return buildLicensee() != "" }

// summaryFooter is the line prism adds to the summaries it posts: always in the public build, never in a company's.
func summaryFooter() string {
	if companyBuild() {
		return ""
	}
	return freeFooter
}

// withSummaryFooter is a summary as prism posts it: any footer it carries taken out (sent back by the browser after
// editing, or stored by another build), and the footer put at the end in the public build.
// It is never stored with the review: submitReview applies it to every review it posts (a person's and prism's own),
// and renderSticky to the summary comment. An empty body stays empty.
func withSummaryFooter(body string) string {
	for _, s := range []string{"\n\n" + freeFooter, "\n" + freeFooter, freeFooter} {
		body = strings.ReplaceAll(body, s, "")
	}
	body = strings.TrimRight(body, " \t\r\n")
	if f := summaryFooter(); f != "" && strings.TrimSpace(body) != "" {
		body += "\n\n" + f
	}
	return body
}

// ---------- usage ----------

type licenseUsage struct {
	Authors      int `json:"authors_30d"`   // distinct PR authors of reviews started in the last 30 days, private repositories
	PrivateRepos int `json:"private_repos"` // listed, not known to be public
	PublicRepos  int `json:"public_repos"`
}

// repoPublic: GitHub said the listed repository is public. One GitHub won't say about counts as private (for usage).
func repoPublic(c RepoCfg) bool { return c.Visibility == "public" }

// repoVisibility asks GitHub whether a repository is public, through repoMetaOf: each repository at most once per
// repoMetaTTL (adding one reads it from the name lookup's answer, ghRepoName). A variable so tests never reach GitHub.
var repoVisibility = func(owner, name string) (string, error) {
	m, err := repoMetaOf(owner, name)
	if err != nil {
		return "", err
	}
	return visibilityWord(m.Private), nil
}

func visibilityWord(private bool) string {
	if private {
		return "private"
	}
	return "public"
}

// prVisibility is the visibility of a pull request's repository as GitHub gave it with the pull request (prOpen):
// "" when the pull request wasn't read, or the answer had no base repository.
func prVisibility(pr *ghPR) string {
	if pr == nil || pr.Base.Repo.FullName == "" {
		return ""
	}
	return visibilityWord(pr.Base.Repo.Private)
}

// setVisibility keeps the visibility of listed repositories (lower-case owner/name -> public | private).
func setVisibility(vis map[string]string) {
	if len(vis) == 0 {
		return
	}
	if err := updateSettings(func(s *Settings) {
		for i := range s.Repos {
			if v := vis[strings.ToLower(s.Repos[i].Repo)]; v != "" {
				s.Repos[i].Visibility = v
			}
		}
	}); err != nil {
		log.Printf("keeping repository visibility: %v", err)
	}
}

// noteVisibility keeps what GitHub just said (vis, "" nothing) about a listed repository, when it changed.
func noteVisibility(owner, name, vis string) {
	if c, listed := repoConfig(owner, name); listed && vis != "" && c.Visibility != vis {
		setVisibility(map[string]string{strings.ToLower(c.Repo): vis})
	}
}

// refreshVisibility asks GitHub about the listed repositories (all of them, or only those whose visibility prism
// doesn't know yet) and keeps what changed. Through repoVisibility each repository is asked at most once per
// repoMetaTTL. A failed lookup changes nothing: an unknown repository stays unknown (counted as private) until a
// later pass. It runs at start for the unknown ones (startLoops) and from the cleanup job for all of them
// (licensePass), so a repository made public or private on GitHub is counted right within a day even when no review
// reads its pull requests (one that does is updated at once: reviewable and triggerReview, through noteVisibility).
func refreshVisibility(all bool) {
	vis := map[string]string{}
	for _, c := range getSettings().Repos {
		if !all && c.Visibility != "" {
			continue
		}
		o, n, _ := strings.Cut(c.Repo, "/")
		if v, err := repoVisibility(o, n); err == nil && v != "" && v != c.Visibility {
			vis[strings.ToLower(c.Repo)] = v
		}
	}
	setVisibility(vis)
}

// licensePass is the license's part of the cleanup job (scheduler.go): the listed repositories' visibility, so usage
// is counted right.
func licensePass() {
	if githubConnected() {
		refreshVisibility(true)
	}
}

// bot: a login that is no person's, by its name: GitHub App bots end in [bot], and ghost is a deleted account.
func bot(login string) bool {
	l := strings.ToLower(login)
	return l == "" || strings.HasSuffix(l, "[bot]") || l == "ghost"
}

// licenseUsageNow counts the active PR authors (reviews started in the last 30 days on listed repositories not known
// to be public; bots, by GitHub's user type or by their login, left out) and the listed repositories.
func licenseUsageNow() (licenseUsage, error) {
	u := licenseUsage{}
	private := []string{}
	for _, c := range getSettings().Repos {
		if repoPublic(c) {
			u.PublicRepos++
		} else {
			private = append(private, strings.ToLower(c.Repo))
		}
	}
	u.PrivateRepos = len(private)
	if len(private) == 0 {
		return u, nil
	}
	err := dbRows(`SELECT DISTINCT lower(author) FROM reviews WHERE created_at > $1 AND repo = ANY($2) AND author <> ''
		AND NOT coalesce((doc->'pr'->>'author_bot')::boolean, false)`,
		[]any{time.Now().Add(-authorWindow), private}, func(rows pgx.Rows) error {
			var a string
			if err := rows.Scan(&a); err != nil {
				return err
			}
			if !bot(a) {
				u.Authors++
			}
			return nil
		})
	return u, err
}

// ---------- the API ----------

// licenseWarning is one notice an admin sees (the Overview's banner, Settings): never a block.
type licenseWarning struct {
	Level string `json:"level"`         // info | warning
	Text  string `json:"text"`          // plain text
	URL   string `json:"url,omitempty"` // where to read more: pricing, or the releases
}

var freeUseText = fmt.Sprintf("Free for production use with up to %d active PR authors on private repositories, for public-only repositories, and for non-profits and education. Organizations past that need a commercial license: contact us.", freeUseAuthors)

// overFreeUse: a public build with more active PR authors on private repositories than free use covers.
func overFreeUse(u licenseUsage) bool { return !companyBuild() && u.Authors > freeUseAuthors }

// licenseWarnings: the reminder past free use, and a newer prism when the stats' answer named one. A company build
// has neither: it is licensed, and it never sends the stats.
func licenseWarnings(u licenseUsage, latest string) []licenseWarning {
	out := []licenseWarning{}
	if companyBuild() {
		return out
	}
	if overFreeUse(u) {
		out = append(out, licenseWarning{"warning", fmt.Sprintf("This prism has %d active PR authors on private repositories in the last 30 days. Production use by organizations with more than %d active PR authors on private repositories needs a commercial license — contact us.",
			u.Authors, freeUseAuthors), pricingURL})
	}
	if newerVersion(latest, version) {
		out = append(out, licenseWarning{"info", fmt.Sprintf("prism %s is available (this is %s).", strings.TrimPrefix(latest, "v"), version), releasesURL})
	}
	return out
}

// licenseWarningsNow is licenseWarnings for GET /api/me's admin banners: from prism's own data, never asking GitHub.
func licenseWarningsNow() []licenseWarning {
	if companyBuild() { // licensed: never a warning, so the count (read with every /api/me) isn't worth a query
		return []licenseWarning{}
	}
	u, err := licenseUsageNow()
	if err != nil {
		log.Printf("license usage: %v", err)
		u = licenseUsage{}
	}
	return licenseWarnings(u, statsLatest())
}

type licenseView struct {
	Licensee     string           `json:"licensee"`      // who this build is licensed to; "" for the public build
	Authors      int              `json:"authors_30d"`   // active PR authors on private repositories, last 30 days, bots excluded
	PrivateRepos int              `json:"private_repos"` // listed, not known to be public
	PublicRepos  int              `json:"public_repos"`
	FreeAuthors  int              `json:"free_authors"` // what free use covers (freeUseAuthors)
	Over         bool             `json:"over"`         // a public build with more active PR authors than free use covers
	Footer       bool             `json:"footer"`       // the summaries prism posts end with "Reviewed by prism": the public build
	Stats        statsView        `json:"stats"`
	Warnings     []licenseWarning `json:"warnings"`
	Pricing      string           `json:"pricing_url"`
	FreeUse      string           `json:"free_use"`
}

// viewLicense is GET /api/license. It first asks GitHub about the listed repositories whose visibility prism doesn't
// know yet.
func viewLicense() (licenseView, error) {
	refreshVisibility(false)
	u, err := licenseUsageNow()
	if err != nil {
		return licenseView{}, err
	}
	uc := viewStats(u)
	return licenseView{Licensee: buildLicensee(), Authors: u.Authors, PrivateRepos: u.PrivateRepos, PublicRepos: u.PublicRepos, FreeAuthors: freeUseAuthors,
		Over: overFreeUse(u), Footer: !companyBuild(), Stats: uc, Warnings: licenseWarnings(u, uc.Latest), Pricing: pricingURL, FreeUse: freeUseText}, nil
}

func licenseRoutes(api registrar) {
	api("GET /api/license", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) { return viewLicense() }))
}
