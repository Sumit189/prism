package main

// prism's own GitHub App, created in a few clicks: the only way prism reaches GitHub (Settings → GitHub, and the
// setup's GitHub step: create the App, install it on repositories, done).
// The team creates and owns the app: it is registered on their account or organization, private to it, and prism
// keeps its key. GitHub's manifest flow (docs.github.com, "Registering a GitHub App from a manifest"):
//
//  1. prism renders a form that POSTs `manifest` (JSON) to https://github.com/settings/apps/new?state=… (a personal
//     account) or https://github.com/organizations/{org}/settings/apps/new?state=… The admin checks the name and
//     clicks Create. GitHub app names are unique across GitHub: on a clash GitHub says so on its page, and the admin
//     edits the name there.
//  2. GitHub redirects the browser to <public URL>/setup/github-app/callback?code=…&state=… A browser redirect, so it
//     works on localhost too. prism sends the browser on into Settings, which hands code and state to
//     POST /api/github-app/convert: the state must be one prism issued in the last 30 minutes, to the same admin
//     session (the token link or the Google session that started it), and is used once (a CSRF guard).
//  3. prism exchanges the code (POST /app-manifests/{code}/conversions, no auth, within an hour) for the app's id,
//     slug, client id and secret, webhook secret and private key. The key and the secrets are stored write-only:
//     never returned by the API, never logged.
//  4. "Install" opens https://github.com/apps/{slug}/installations/new: the owner picks repositories, and GitHub sends
//     the browser back to <public URL>/setup/github-app/installed; prism lists the installations with the app JWT
//     (GET /app/installations) rather than trusting the URL.
//
// The manifest asks for the least prism needs: metadata read, contents read (write only if the admin lets prism push
// requested changes), pull requests and issues write, and commit statuses write only if the admin wants a "prism"
// status on pull requests (for branch protection: appHasStatuses). Never administration, workflows, members or
// any organization permission. Its webhook (hook_attributes) is active only when prism's public URL is public;
// otherwise prism polls (poll.go). GET /app is read again on refresh, and a permission someone widened on GitHub
// shows as a warning.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHubAppCfg is the GitHub App prism acts as. PEM, ClientSecret and WebhookSecret are secrets.
type GitHubAppCfg struct {
	ID            int64             `json:"id,omitempty"`
	Slug          string            `json:"slug,omitempty"`
	Name          string            `json:"name,omitempty"`
	ClientID      string            `json:"client_id,omitempty"`
	ClientSecret  string            `json:"client_secret,omitempty"`
	PEM           string            `json:"pem,omitempty"`
	WebhookSecret string            `json:"webhook_secret,omitempty"`
	HTMLURL       string            `json:"html_url,omitempty"`
	Owner         string            `json:"owner,omitempty"`      // the account that owns the app
	OwnerType     string            `json:"owner_type,omitempty"` // User | Organization
	BotUserID     int64             `json:"bot_user_id,omitempty"`
	Push          bool              `json:"push,omitempty"`        // created with Contents: write
	Statuses      bool              `json:"statuses,omitempty"`    // created with Commit statuses: write
	HookActive    bool              `json:"hook_active,omitempty"` // created with its webhook on
	HookURL       string            `json:"hook_url,omitempty"`
	HookSetAt     string            `json:"hook_set_at,omitempty"` // prism pointed the app's webhook at itself (PATCH /app/hook/config)
	Permissions   map[string]string `json:"permissions,omitempty"` // as GitHub last said (GET /app)
	Events        []string          `json:"events,omitempty"`
	Installations []ghInstallation  `json:"installations,omitempty"`
	CheckedAt     string            `json:"checked_at,omitempty"`
	LastDelivery  string            `json:"last_delivery,omitempty"` // GET /app/hook/deliveries: the newest one's time
	LastStatus    int               `json:"last_status,omitempty"`   // and its HTTP status
	CreatedAt     string            `json:"created_at,omitempty"`
}

// ghInstallation is one account the app is installed on.
type ghInstallation struct {
	ID        int64             `json:"id"`
	Account   string            `json:"account"`
	Type      string            `json:"type"`                // User | Organization
	Selection string            `json:"selection,omitempty"` // all | selected
	Repos     int               `json:"repos"`
	Suspended bool              `json:"suspended,omitempty"`
	Perms     map[string]string `json:"permissions,omitempty"` // what the account approved
}

func (a GitHubAppCfg) clone() GitHubAppCfg {
	a.Permissions, a.Events = maps.Clone(a.Permissions), slices.Clone(a.Events)
	a.Installations = slices.Clone(a.Installations)
	for i := range a.Installations {
		a.Installations[i].Perms = maps.Clone(a.Installations[i].Perms)
	}
	return a
}

// ready: prism can act as the app (it has the app's id and key).
func (a GitHubAppCfg) ready() bool { return a.ID != 0 && a.PEM != "" }

// appNeutralURL is the app's homepage when prism has no public URL: prism's own site.
const appNeutralURL = "https://prismreview.dev/"

// appEvents are the webhook events the app subscribes to (they matter only while its webhook is active): what
// handleGitHubEvent acts on.
var appEvents = []string{"issue_comment", "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread", "push", "repository"}

// appMissingEvents are the events prism needs that the app doesn't send, as GitHub's settings page names them
// ("Repository"): an app created before prism asked for one keeps its old list until someone ticks it. Nothing when
// GitHub hasn't said yet (GET /app).
func appMissingEvents(have []string) []string {
	var out []string
	for _, ev := range appEvents {
		if have != nil && !slices.Contains(have, ev) {
			label := strings.ReplaceAll(ev, "_", " ")
			out = append(out, strings.ToUpper(label[:1])+label[1:])
		}
	}
	return out
}

// appPerms are the permissions prism asks for: push adds Contents write, for pushing changes people ask for;
// statuses adds Commit statuses write, for the "prism" status on pull requests.
func appPerms(push, statuses bool) map[string]string {
	contents := "read"
	if push {
		contents = "write"
	}
	p := map[string]string{"metadata": "read", "contents": contents, "pull_requests": "write", "issues": "write"}
	if statuses {
		p["statuses"] = "write"
	}
	return p
}

// appOptional are the permissions prism may use but doesn't need: an App that has them isn't wider than needed.
var appOptional = map[string]string{"statuses": "write"}

// appHasStatuses: the App may set commit statuses, as GitHub last said (GET /app, read again by Check again), so an
// owner who adds "Commit statuses: read and write" on GitHub later gets the status too. Before prism read the App's
// permissions, what it was created with.
func appHasStatuses(a GitHubAppCfg) bool {
	if a.Permissions != nil {
		return a.Permissions["statuses"] == "write"
	}
	return a.Statuses
}

// appManifest is the app prism asks GitHub to create.
func appManifest(name, base string, public, push, statuses bool) map[string]any {
	home := base
	if !public {
		home = appNeutralURL
	}
	return map[string]any{
		"name":                name,
		"url":                 home,
		"description":         "AI code review for this team, by its self-hosted prism. Posts reviews and answers on pull requests.",
		"public":              false,
		"hook_attributes":     map[string]any{"url": base + "/hooks/github", "active": public},
		"redirect_url":        base + "/setup/github-app/callback",
		"setup_url":           base + "/setup/github-app/installed",
		"setup_on_update":     true,
		"default_permissions": appPerms(push, statuses),
		"default_events":      appEvents,
	}
}

// appNewURL is where the manifest form posts: a personal account's or an organization's "new GitHub App" page.
func appNewURL(org, state string) string {
	if org == "" {
		return "https://github.com/settings/apps/new?state=" + url.QueryEscape(state)
	}
	return "https://github.com/organizations/" + url.PathEscape(org) + "/settings/apps/new?state=" + url.QueryEscape(state)
}

// appSettingsURL is the app's settings page on GitHub (its webhook, permissions, delete).
func appSettingsURL(a GitHubAppCfg) string {
	if a.Slug == "" {
		return ""
	}
	if a.OwnerType == "Organization" {
		return "https://github.com/organizations/" + url.PathEscape(a.Owner) + "/settings/apps/" + url.PathEscape(a.Slug)
	}
	return "https://github.com/settings/apps/" + url.PathEscape(a.Slug)
}

// installManageURL is where an account manages its installation of the app (which repositories).
func installManageURL(in ghInstallation) string {
	if in.Type == "Organization" {
		return fmt.Sprintf("https://github.com/organizations/%s/settings/installations/%d", url.PathEscape(in.Account), in.ID)
	}
	return fmt.Sprintf("https://github.com/settings/installations/%d", in.ID)
}

// ---- the manifest flow's state: CSRF, single use, short-lived, bound to the session that started it ----

type appStart struct {
	bind     string
	exp      time.Time
	org      string
	push     bool
	statuses bool
}

var appStates = struct {
	sync.Mutex
	m map[string]appStart
}{m: map[string]appStart{}}

const appStateTTL = 30 * time.Minute

// sessionBinding names the session a request comes from, never holding its secret: the token link (a hash of the
// token) or a Google session (a hash of its cookie).
func sessionBinding(r *http.Request) string {
	if whoFrom(r).ViaToken {
		t := r.Header.Get("X-Token")
		if t == "" {
			t = r.URL.Query().Get("t")
		}
		return "token:" + hashID(t)
	}
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		return "session:" + hashID(c.Value)
	}
	return ""
}

func newAppState(r *http.Request, org string, push, statuses bool) string {
	st := randomString(24)
	appStates.Lock()
	defer appStates.Unlock()
	now := appNow()
	for k, v := range appStates.m {
		if now.After(v.exp) {
			delete(appStates.m, k)
		}
	}
	appStates.m[st] = appStart{bind: sessionBinding(r), exp: now.Add(appStateTTL), org: org, push: push, statuses: statuses}
	return st
}

// takeAppState uses up state: it must exist, be unexpired and belong to r's session. Used or not, it is gone.
func takeAppState(r *http.Request, state string) (appStart, error) {
	appStates.Lock()
	st, ok := appStates.m[state]
	delete(appStates.m, state)
	appStates.Unlock()
	switch {
	case !ok:
		return st, codeErr{400, "this GitHub App link is unknown or was already used: start again from Settings → GitHub"}
	case appNow().After(st.exp):
		return st, codeErr{400, "the GitHub App setup took too long: start again from Settings → GitHub"}
	case st.bind == "" || st.bind != sessionBinding(r):
		return st, codeErr{403, "the GitHub App setup was started in another session: start again from this one"}
	}
	return st, nil
}

// ---- GitHub's answers ----

// appConversion is GitHub's answer to the manifest conversion.
type appConversion struct {
	ID            int64             `json:"id"`
	Slug          string            `json:"slug"`
	Name          string            `json:"name"`
	ClientID      string            `json:"client_id"`
	ClientSecret  string            `json:"client_secret"`
	WebhookSecret string            `json:"webhook_secret"`
	PEM           string            `json:"pem"`
	HTMLURL       string            `json:"html_url"`
	Permissions   map[string]string `json:"permissions"`
	Events        []string          `json:"events"`
	Owner         struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"owner"`
}

// ghPublic calls GitHub without credentials: the manifest conversion (the code is the credential) and public
// profiles.
func ghPublic(method, path string, out any) error {
	req, _ := http.NewRequest(method, ghAPIBase+path, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	res, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return apiError(res.StatusCode, data)
	}
	return decodeInto(data, out)
}

var appCodeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// convertAppCode exchanges the manifest flow's code for the new app and keeps it.
func convertAppCode(code string, st appStart) (GitHubAppCfg, error) {
	var c appConversion
	if !appCodeRe.MatchString(code) {
		return GitHubAppCfg{}, codeErr{400, "that isn't a code from GitHub"}
	}
	if err := ghPublic("POST", "app-manifests/"+code+"/conversions", &c); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && (ae.Status == 404 || ae.Status == 422) {
			return GitHubAppCfg{}, codeErr{400, "GitHub didn't accept the code (it works once, for an hour): create the app again"}
		}
		return GitHubAppCfg{}, codeErr{502, "GitHub didn't hand over the new app: " + err.Error()}
	}
	if c.ID == 0 || c.PEM == "" || c.Slug == "" {
		return GitHubAppCfg{}, codeErr{502, "GitHub's answer has no app id, slug or key"}
	}
	base, public := publicReach()
	a := GitHubAppCfg{ID: c.ID, Slug: c.Slug, Name: c.Name, ClientID: c.ClientID, ClientSecret: c.ClientSecret, PEM: c.PEM,
		WebhookSecret: c.WebhookSecret, HTMLURL: c.HTMLURL, Owner: c.Owner.Login, OwnerType: c.Owner.Type, Push: st.push, Statuses: st.statuses,
		HookActive: public, HookURL: base + "/hooks/github", Permissions: c.Permissions, Events: c.Events, CreatedAt: appNow().UTC().Format(time.RFC3339)}
	var bot struct {
		ID int64 `json:"id"`
	}
	if err := ghPublic("GET", "users/"+url.PathEscape(c.Slug+"[bot]"), &bot); err == nil { // its bot user: commits and own-comment checks
		a.BotUserID = bot.ID
	}
	err := updateSettings(func(s *Settings) {
		s.GitHubApp = a
		s.forgetUnreadableSetting("github_app.") // a secret of the old app that can't be decrypted must not join the new one
	})
	log.Printf("GitHub App %s (id %d) created on %s", a.Slug, a.ID, orDash(a.Owner)) // never its key or secrets
	return a, err
}

// refreshApp reads the app (GET /app: its permissions and events) and its installations, and keeps them.
func refreshApp() error {
	var app struct {
		Slug        string            `json:"slug"`
		Name        string            `json:"name"`
		HTMLURL     string            `json:"html_url"`
		Permissions map[string]string `json:"permissions"`
		Events      []string          `json:"events"`
		Owner       struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"owner"`
	}
	if err := appAPI("GET", "app", nil, &app); err != nil {
		return err
	}
	var last []struct {
		DeliveredAt string `json:"delivered_at"`
		StatusCode  int    `json:"status_code"`
	}
	_ = appAPI("GET", "app/hook/deliveries?per_page=1", nil, &last) // best effort: an app without a webhook has none
	if err := updateSettings(func(s *Settings) {
		a := &s.GitHubApp
		if app.Slug != "" {
			a.Slug, a.Name, a.HTMLURL = app.Slug, app.Name, app.HTMLURL
		}
		if app.Owner.Login != "" {
			a.Owner, a.OwnerType = app.Owner.Login, app.Owner.Type
		}
		a.Permissions, a.Events = app.Permissions, app.Events
		if len(last) > 0 {
			a.LastDelivery, a.LastStatus = last[0].DeliveredAt, last[0].StatusCode
		}
		a.CheckedAt = appNow().UTC().Format(time.RFC3339)
	}); err != nil {
		return err
	}
	return refreshInstallations()
}

// refreshInstallations reads the app's installations (GET /app/installations) and how many repositories each has.
func refreshInstallations() error {
	var list []struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"account"`
		Selection   string            `json:"repository_selection"`
		SuspendedAt *string           `json:"suspended_at"`
		Permissions map[string]string `json:"permissions"`
	}
	if err := appAPI("GET", "app/installations?per_page=100", nil, &list); err != nil {
		return err
	}
	out := []ghInstallation{}
	for _, in := range list {
		out = append(out, ghInstallation{ID: in.ID, Account: in.Account.Login, Type: in.Account.Type, Selection: in.Selection, Suspended: in.SuspendedAt != nil, Perms: in.Permissions})
	}
	if err := updateSettings(func(s *Settings) { s.GitHubApp.Installations = out }); err != nil {
		return err
	}
	for i, in := range out { // how many repositories each covers, with its own token
		if in.Suspended {
			continue
		}
		var r struct {
			Total int `json:"total_count"`
		}
		if err := (&GH{app: true, owner: in.Account}).do("GET", "installation/repositories?per_page=1", nil, &r); err == nil {
			out[i].Repos = r.Total
		}
	}
	return updateSettings(func(s *Settings) {
		for i := range s.GitHubApp.Installations {
			for _, in := range out {
				if s.GitHubApp.Installations[i].ID == in.ID {
					s.GitHubApp.Installations[i].Repos = in.Repos
				}
			}
		}
	})
}

// appRepos lists the repositories the app's installations cover, for the setup's repository picker.
func appRepos() ([]setupRepo, bool, error) {
	out := []setupRepo{}
	more := false
	insts := appInstallations()
	if len(insts) == 0 {
		refreshInstallationsSoon()
		insts = appInstallations()
	}
	for _, in := range insts {
		g := &GH{app: true, owner: in.Account}
		for page := 1; ; page++ { // every page: the endpoint has no sort, so the newest may be on the last one
			var r struct {
				Repos []struct {
					FullName    string `json:"full_name"`
					Private     bool   `json:"private"`
					Archived    bool   `json:"archived"`
					Description string `json:"description"`
					PushedAt    string `json:"pushed_at"`
				} `json:"repositories"`
			}
			if err := g.do("GET", fmt.Sprintf("installation/repositories?per_page=100&page=%d", page), nil, &r); err != nil {
				return nil, false, err
			}
			for _, x := range r.Repos {
				if !x.Archived && x.FullName != "" {
					out = append(out, setupRepo{Repo: x.FullName, Private: x.Private, Description: clipRunes(x.Description, 200), PushedAt: x.PushedAt})
				}
			}
			if len(r.Repos) < 100 {
				break
			}
		}
	}
	slices.SortStableFunc(out, func(a, b setupRepo) int { return strings.Compare(b.PushedAt, a.PushedAt) })
	return out, more, nil
}

// appPermNotes compares what the app may do (GET /app) with what prism asks for: permissions someone widened on
// GitHub (warnings: prism needs none of them) and ones it lacks. An optional one (appOptional) is neither.
func appPermNotes(have map[string]string, push bool) (wider, missing []string) {
	rank := map[string]int{"read": 1, "write": 2, "admin": 3}
	want := appPerms(push, false)
	for _, k := range slices.Sorted(maps.Keys(have)) {
		v := have[k]
		if o, ok := appOptional[k]; ok && rank[v] <= rank[o] {
			continue
		}
		if w, ok := want[k]; !ok {
			wider = append(wider, fmt.Sprintf("%s: %s (prism doesn't need it)", k, v))
		} else if rank[v] > rank[w] {
			wider = append(wider, fmt.Sprintf("%s: %s (prism asks for %s)", k, v, w))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if rank[have[k]] < rank[want[k]] {
			missing = append(missing, fmt.Sprintf("%s: %s", k, want[k]))
		}
	}
	return
}

// appView is the GitHub App as Settings shows it: never its key or secrets.
type appView struct {
	Set           bool              `json:"set"`
	ID            int64             `json:"id,omitempty"`
	Slug          string            `json:"slug,omitempty"`
	Name          string            `json:"name,omitempty"`
	HTMLURL       string            `json:"html_url,omitempty"`
	SettingsURL   string            `json:"settings_url,omitempty"`
	InstallURL    string            `json:"install_url,omitempty"`
	Owner         string            `json:"owner,omitempty"`
	OwnerType     string            `json:"owner_type,omitempty"`
	PostsAs       string            `json:"posts_as,omitempty"`
	Push          bool              `json:"push"`
	Statuses      bool              `json:"statuses"` // the App may set commit statuses (appHasStatuses)
	Installations []appInstallView  `json:"installations"`
	Repos         int               `json:"repos"`
	Permissions   map[string]string `json:"permissions,omitempty"`
	Wanted        map[string]string `json:"wanted"`
	Events        []string          `json:"events,omitempty"`
	Wider         []string          `json:"wider,omitempty"`   // permissions beyond what prism asks for
	Missing       []string          `json:"missing,omitempty"` // permissions prism needs and the app lacks
	Hook          appHookView       `json:"hook"`
	KeySet        bool              `json:"key_set"`
	CheckedAt     string            `json:"checked_at,omitempty"`
	Public        bool              `json:"public"`
	CallbackURL   string            `json:"callback_url"`
	NeutralURL    string            `json:"neutral_url"`

	// events prism needs that the app doesn't send (appMissingEvents)
	MissingEvents []string `json:"missing_events,omitempty"`
}

type appInstallView struct {
	ID        int64  `json:"id"`
	Account   string `json:"account"`
	Type      string `json:"type"`
	Selection string `json:"selection,omitempty"`
	Repos     int    `json:"repos"`
	Suspended bool   `json:"suspended,omitempty"`
	ManageURL string `json:"manage_url"`
	Pending   bool   `json:"pending,omitempty"` // the account hasn't approved every permission the app asks for
}

type appHookView struct {
	Active       bool   `json:"active"`  // created on, or deliveries seen
	Pending      bool   `json:"pending"` // URL and secret set by prism; Active not ticked on GitHub yet (no delivery since)
	URL          string `json:"url,omitempty"`
	SecretSet    bool   `json:"secret_set"`
	LastDelivery string `json:"last_delivery,omitempty"`
	LastStatus   int    `json:"last_status,omitempty"`
}

func githubAppView(s Settings) appView {
	a := s.GitHubApp
	base, public := publicReach()
	v := appView{Set: a.ID != 0, Installations: []appInstallView{}, Wanted: appPerms(a.Push, appHasStatuses(a)), Public: public, CallbackURL: base + "/setup/github-app/callback", NeutralURL: appNeutralURL}
	if !v.Set {
		return v
	}
	v.ID, v.Slug, v.Name, v.HTMLURL, v.Owner, v.OwnerType, v.Push, v.Statuses = a.ID, a.Slug, a.Name, a.HTMLURL, a.Owner, a.OwnerType, a.Push, appHasStatuses(a)
	v.SettingsURL, v.InstallURL, v.PostsAs, v.KeySet, v.CheckedAt = appSettingsURL(a), "https://github.com/apps/"+url.PathEscape(a.Slug)+"/installations/new", a.Slug+"[bot]", a.PEM != "", a.CheckedAt
	v.Permissions, v.Events = a.Permissions, a.Events
	v.Wider, v.Missing = appPermNotes(a.Permissions, a.Push)
	v.MissingEvents = appMissingEvents(a.Events)
	for _, in := range a.Installations {
		pending := false
		for k, w := range a.Permissions {
			if in.Perms != nil && in.Perms[k] != w {
				pending = true
			}
		}
		v.Installations = append(v.Installations, appInstallView{ID: in.ID, Account: in.Account, Type: in.Type, Selection: in.Selection, Repos: in.Repos, Suspended: in.Suspended, ManageURL: installManageURL(in), Pending: pending})
		if !in.Suspended {
			v.Repos += in.Repos
		}
	}
	delivered := a.LastDelivery != "" && a.LastDelivery >= a.HookSetAt // RFC 3339 times in UTC compare as text
	v.Hook = appHookView{Active: a.HookActive || delivered, Pending: a.HookSetAt != "" && !a.HookActive && !delivered, URL: a.HookURL, SecretSet: a.WebhookSecret != "", LastDelivery: a.LastDelivery, LastStatus: a.LastStatus}
	return v
}

var appNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,33}$`)

// appDefaultName is a name for the app: "prism-<org>", else "prism-<the owner of the first listed repository>".
func appDefaultName(org string) string {
	owner := org
	if owner == "" {
		for _, r := range reposView() {
			if o, _, ok := strings.Cut(r.Repo, "/"); ok {
				owner = o
				break
			}
		}
	}
	if owner == "" {
		owner = "team"
	}
	return clipRunes("prism-"+strings.ToLower(owner), 34)
}

// appSlug is the app's address on GitHub, as GitHub makes it from the name: lower case, spaces and dots to dashes.
func appSlug(name string) string {
	return strings.Trim(strings.NewReplacer(" ", "-", ".", "-", "_", "-").Replace(strings.ToLower(strings.TrimSpace(name))), "-")
}

// appNameTaken says why GitHub would refuse the name ("" when it is free or GitHub can't be asked): a user or an
// organization has that login, or another app that slug. Both are public lookups, without credentials.
var appNameTaken = func(name string) string {
	slug := appSlug(name)
	var x struct {
		Type string `json:"type"`
	}
	if err := ghPublic("GET", "users/"+url.PathEscape(slug), &x); err == nil {
		if x.Type == "Organization" {
			return "the organization @" + slug + " has that name"
		}
		return "the account @" + slug + " has that name"
	}
	if err := ghPublic("GET", "apps/"+url.PathEscape(slug), &x); err == nil {
		return "another GitHub App is called that"
	}
	return ""
}

// freeAppName is the first of a few names GitHub would take, built from the owner: prism-<owner>, prism-review-<owner>,
// <owner>-prism, then prism-<owner>-<4 random letters>.
func freeAppName(org, tried string) string {
	owner := strings.TrimPrefix(appDefaultName(org), "prism-")
	if owner == "team" {
		owner = "code"
	}
	b := make([]byte, 2)
	rand.Read(b)
	for _, c := range []string{"prism-" + owner, "prism-review-" + owner, owner + "-prism", "prism-" + owner + "-" + hex.EncodeToString(b)} {
		c = clipRunes(c, 34)
		if appSlug(c) != appSlug(tried) && appNameRe.MatchString(c) && appNameTaken(c) == "" {
			return c
		}
	}
	return ""
}

var ghAccountRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// ---- routes ----

func githubAppRoutes(api registrar) {
	api("GET /api/github-app", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return githubAppView(getSettings()), nil
	}))

	// The form the browser posts to GitHub: where, the manifest, and the state that comes back.
	api("POST /api/github-app/manifest", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Org      string `json:"org"`
			Name     string `json:"name"`
			Push     bool   `json:"push"`
			Statuses bool   `json:"statuses"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		org, name := strings.TrimSpace(in.Org), strings.TrimSpace(in.Name)
		if org != "" && !ghAccountRe.MatchString(org) {
			return nil, codeErr{400, "the organization is its GitHub login, as in github.com/<org>"}
		}
		picked := name == "" // prism names it: a taken name is swapped for a free one without asking
		if picked {
			name = appDefaultName(org)
		}
		if !appNameRe.MatchString(name) {
			return nil, codeErr{400, "the app's name: up to 34 letters, digits, spaces, dots, dashes or underscores"}
		}
		// GitHub refuses a name an account or another app already has, after the admin filled in its form: check first
		// GitHub lets an app have its own owner's name (organization prism-review → app prism-review): not a clash
		why := ""
		if org == "" || !strings.EqualFold(appSlug(name), org) {
			why = appNameTaken(name)
		}
		if why != "" && picked {
			if free := freeAppName(org, name); free != "" {
				name = free
			}
		} else if why != "" {
			writeJSON(w, 409, map[string]any{"name_taken": true, "name": name, "suggestion": freeAppName(org, name),
				"error": fmt.Sprintf("GitHub won’t take “%s”: %s. App names are unique across all of GitHub.", name, why)})
			return nil, nil
		}
		base, public := publicReach()
		m, _ := json.Marshal(appManifest(name, base, public, in.Push, in.Statuses))
		state := newAppState(r, org, in.Push, in.Statuses)
		return map[string]any{"action": appNewURL(org, state), "manifest": string(m), "state": state, "name": name, "public": public}, nil
	}))

	// The end of GitHub's redirect: the code is exchanged for the app, once, by the session that started it.
	api("POST /api/github-app/convert", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Code  string `json:"code"`
			State string `json:"state"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		st, err := takeAppState(r, in.State)
		if err != nil {
			return nil, err
		}
		if _, err := convertAppCode(strings.TrimSpace(in.Code), st); err != nil {
			return nil, err
		}
		return viewSettings(), nil
	}))

	// Read the app and its installations again (after installing, or to check its permissions).
	api("POST /api/github-app/refresh", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if !getSettings().GitHubApp.ready() {
			return nil, codeErr{412, "create the GitHub App first"}
		}
		if err := refreshApp(); err != nil {
			return nil, codeErr{502, "GitHub didn't answer about the app: " + err.Error()}
		}
		return viewSettings(), nil
	}))

	// Point the app's webhook at prism's public URL with a new secret (PATCH /app/hook/config, the app JWT: no
	// repository admin). GitHub's API can't switch a webhook on: the admin ticks Active on the app's page.
	api("POST /api/github-app/webhook", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		a := getSettings().GitHubApp
		if !a.ready() {
			return nil, codeErr{412, "create the GitHub App first"}
		}
		base, public := publicReach()
		if !public {
			return nil, codeErr{400, "GitHub can't reach " + base + ": set a public URL first (Settings → Server)"}
		}
		secret := randomString(32)
		hook := base + "/hooks/github"
		// saved first: a secret GitHub signs with but prism couldn't save would fail every delivery from then on.
		// If GitHub doesn't take it, the saved one goes back.
		oldSecret, oldURL, oldAt := a.WebhookSecret, a.HookURL, a.HookSetAt
		if err := updateSettings(func(s *Settings) {
			s.GitHubApp.WebhookSecret, s.GitHubApp.HookURL, s.GitHubApp.HookSetAt = secret, hook, appNow().UTC().Format(time.RFC3339)
		}); err != nil {
			return nil, err
		}
		if err := appAPI("PATCH", "app/hook/config", map[string]any{"url": hook, "content_type": "json", "secret": secret, "insecure_ssl": "0"}, nil); err != nil {
			if rerr := updateSettings(func(s *Settings) {
				if s.GitHubApp.WebhookSecret == secret { // unless another request changed it since
					s.GitHubApp.WebhookSecret, s.GitHubApp.HookURL, s.GitHubApp.HookSetAt = oldSecret, oldURL, oldAt
				}
			}); rerr != nil {
				log.Printf("GitHub App webhook: putting the saved secret back: %v", rerr)
			}
			return nil, codeErr{502, "GitHub didn't update the app's webhook: " + err.Error()}
		}
		return map[string]any{"settings_url": appSettingsURL(a), "settings": viewSettings()}, nil
	}))

	// Forget the app (it stays on GitHub until deleted there). GitHub is then not connected until a new App is created.
	api("DELETE /api/github-app", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		err := updateSettings(func(s *Settings) {
			s.GitHubApp = GitHubAppCfg{}
			s.forgetUnreadableSetting("github_app.") // even secrets that can't be decrypted: the right key must not bring it back
		})
		instTokens.Lock()
		instTokens.m = map[string]instToken{}
		instTokens.Unlock()
		return viewSettings(), err
	}))
}

// githubAppPages are the browser's way back from GitHub (no token or cookie needed: they only send the browser on
// into Settings, where the signed-in admin's session finishes the step through the API).
func githubAppPages(mux *http.ServeMux) {
	mux.HandleFunc("GET /setup/github-app/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		code, state := q.Get("code"), q.Get("state")
		if !appCodeRe.MatchString(code) || !appCodeRe.MatchString(state) {
			http.Redirect(w, r, "/#/settings?sec=github&ghapp_error=1", http.StatusFound)
			return
		}
		// in the fragment: it never reaches a server log or a Referer
		http.Redirect(w, r, "/#/settings?sec=github&ghapp_code="+url.QueryEscape(code)+"&ghapp_state="+url.QueryEscape(state), http.StatusFound)
	})
	mux.HandleFunc("GET /setup/github-app/installed", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
		http.Redirect(w, r, fmt.Sprintf("/#/settings?sec=github&ghapp_installed=%d", max(id, 0)), http.StatusFound)
	})
}

// githubHealth is GitHub's line in GET /api/me's integrations health.
func githubHealth() map[string]any {
	a := getSettings().GitHubApp
	out := map[string]any{"app": a.Slug, "installations": len(appInstallations())}
	if a.ready() {
		wider, missing := appPermNotes(a.Permissions, a.Push)
		out["wider"], out["missing"] = len(wider), len(missing)
	}
	return out
}
