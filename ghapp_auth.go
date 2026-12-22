package main

// Acting as prism's own GitHub App (Settings → GitHub; ghapp.go creates it), the only way prism reaches GitHub. prism
// never holds a long-lived token:
//   - The app JWT (RS256, signed with the app's private key; iat 60 seconds back, exp 9 minutes ahead, iss the client
//     ID: docs.github.com, "Generating a JSON Web Token (JWT) for a GitHub App") authenticates /app endpoints only.
//   - An installation access token (POST /app/installations/{id}/access_tokens, valid one hour) acts on the
//     repositories of one installation. prism keeps one per installation and mints a new one 5 minutes before the
//     old one expires.
//   - Which installation: the one on the repository owner's account (every repository of an account is in that
//     account's one installation of the app). REST paths name the owner (repos/{owner}/…), GraphQL queries pass it as
//     $owner; a repository whose owner isn't in the saved list is looked up with GET /repos/{o}/{r}/installation
//     (cached), and the list is refreshed. A request that names no owner uses the only installation (a GraphQL
//     mutation by node id tries each).
// The GitHub client (GH, github.com) and git (gitAuthEnvNow) take their credentials from here. prism never uses a
// personal token, the gh CLI's login, GH_TOKEN or GITHUB_TOKEN.

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// appNow is the app credentials' clock, a variable so tests check expiry and refresh.
var appNow = time.Now

// parseAppKey reads the app's private key: GitHub gives PKCS#1 ("RSA PRIVATE KEY"); PKCS#8 works too.
func parseAppKey(p string) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode([]byte(p))
	if b == nil {
		return nil, errors.New("the GitHub App's private key isn't PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, errors.New("the GitHub App's private key can't be read")
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the GitHub App's private key isn't an RSA key")
	}
	return rk, nil
}

var b64url = base64.RawURLEncoding

// appJWT is the app's JSON Web Token: RS256, iat 60 seconds back (clock drift), exp 9 minutes ahead (GitHub allows
// 10), iss the client ID (GitHub recommends it; the app id when there is none).
func appJWT(a GitHubAppCfg) (string, error) {
	key, err := parseAppKey(a.PEM)
	if err != nil {
		return "", err
	}
	iss := a.ClientID
	if iss == "" {
		iss = strconv.FormatInt(a.ID, 10)
	}
	now := appNow()
	claims, _ := json.Marshal(map[string]any{"iat": now.Add(-60 * time.Second).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": iss})
	signing := b64url.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + b64url.EncodeToString(claims)
	h := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	return signing + "." + b64url.EncodeToString(sig), nil
}

// appAPI calls a GitHub endpoint as the app itself (the JWT): /app, /app/installations, /app/hook/config…
func appAPI(method, path string, body, out any) error {
	a := getSettings().GitHubApp
	if !a.ready() {
		return errors.New("no GitHub App is set up")
	}
	jwt, err := appJWT(a)
	if err != nil {
		return err
	}
	return (&GH{token: jwt}).do(method, path, body, out)
}

// ---- installation tokens ----

type instToken struct {
	token string
	exp   time.Time
}

var instTokens = struct {
	sync.Mutex
	m map[string]instToken // "<app id>:<installation id>" -> its token
}{m: map[string]instToken{}}

// tokenRefreshBefore: an installation token is replaced this long before it expires, so none expires mid-review.
const tokenRefreshBefore = 5 * time.Minute

// installationToken is a current token for installation id, minted when there is none or it expires within 5
// minutes.
func installationToken(id int64) (string, error) {
	a := getSettings().GitHubApp
	key := fmt.Sprintf("%d:%d", a.ID, id)
	instTokens.Lock()
	t, ok := instTokens.m[key]
	instTokens.Unlock()
	if ok && appNow().Add(tokenRefreshBefore).Before(t.exp) {
		return t.token, nil
	}
	// minted without the lock: a slow GitHub doesn't hold up every other installation's cached token (two callers
	// at once may both mint; either token works)
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := appAPI("POST", fmt.Sprintf("app/installations/%d/access_tokens", id), nil, &out); err != nil {
		return "", fmt.Errorf("getting a token for the GitHub App's installation %d: %w", id, err)
	}
	if out.Token == "" {
		return "", errors.New("GitHub's answer has no installation token")
	}
	if out.ExpiresAt.IsZero() {
		out.ExpiresAt = appNow().Add(time.Hour)
	}
	instTokens.Lock()
	instTokens.m[key] = instToken{out.Token, out.ExpiresAt}
	instTokens.Unlock()
	return out.Token, nil
}

// ---- which installation ----

// repoInstalls caches GET /repos/{o}/{r}/installation: "o/r" (lower case) -> installation id (0: not installed).
var repoInstalls = struct {
	sync.Mutex
	m map[string]repoInstall
}{m: map[string]repoInstall{}}

type repoInstall struct {
	id int64
	at time.Time
}

const repoInstallTTL = 10 * time.Minute

// lastInstallRefresh: the installation list is asked again at most once a minute when a repository's owner isn't in
// it.
var lastInstallRefresh struct {
	sync.Mutex
	at time.Time
}

// appInstallations are the app's installations as last read, suspended ones left out, by id.
func appInstallations() []ghInstallation {
	var out []ghInstallation
	for _, in := range getSettings().GitHubApp.Installations {
		if !in.Suspended {
			out = append(out, in)
		}
	}
	slices.SortFunc(out, func(a, b ghInstallation) int { return int(a.ID - b.ID) })
	return out
}

func installOfOwner(owner string) int64 {
	for _, in := range appInstallations() {
		if strings.EqualFold(in.Account, owner) {
			return in.ID
		}
	}
	return 0
}

// installationFor is the installation that acts on owner's repository repo (repo may be "").
func installationFor(owner, repo string) (int64, error) {
	a := getSettings().GitHubApp
	insts := appInstallations()
	if owner == "" {
		if len(insts) == 0 {
			refreshInstallationsSoon()
			if insts = appInstallations(); len(insts) == 0 {
				return 0, fmt.Errorf("the GitHub App %s isn't installed anywhere yet: install it at https://github.com/apps/%s/installations/new", a.Slug, a.Slug)
			}
		}
		return insts[0].ID, nil
	}
	if id := installOfOwner(owner); id != 0 {
		return id, nil
	}
	if repo != "" {
		k := strings.ToLower(owner + "/" + repo)
		repoInstalls.Lock()
		c, ok := repoInstalls.m[k]
		repoInstalls.Unlock()
		if !ok || appNow().Sub(c.at) > repoInstallTTL {
			var out struct {
				ID int64 `json:"id"`
			}
			err := appAPI("GET", fmt.Sprintf("repos/%s/%s/installation", owner, repo), nil, &out)
			var ae *APIError
			if err != nil && !(errors.As(err, &ae) && ae.Status == 404) {
				return 0, err
			}
			c = repoInstall{out.ID, appNow()}
			repoInstalls.Lock()
			repoInstalls.m[k] = c
			repoInstalls.Unlock()
		}
		if c.id != 0 {
			refreshInstallationsSoon() // an installation prism didn't know yet: list them again
			return c.id, nil
		}
	} else if refreshInstallationsSoon() {
		if id := installOfOwner(owner); id != 0 {
			return id, nil
		}
	}
	return 0, fmt.Errorf("the GitHub App %s isn't installed on %s's repositories%s: install it at https://github.com/apps/%s/installations/new", a.Slug, owner,
		map[bool]string{true: "", false: " (or not on " + owner + "/" + repo + ")"}[repo == ""], a.Slug)
}

// refreshInstallationsSoon reads the installation list again unless it was read in the last minute; true when it did.
func refreshInstallationsSoon() bool {
	lastInstallRefresh.Lock()
	if appNow().Sub(lastInstallRefresh.at) < time.Minute {
		lastInstallRefresh.Unlock()
		return false
	}
	lastInstallRefresh.at = appNow()
	lastInstallRefresh.Unlock()
	if err := refreshInstallations(); err != nil {
		log.Printf("GitHub App: listing installations: %v", err)
		return false
	}
	return true
}

// appTokenFor is the installation token for owner's repository repo (either may be ""). git pushes with it
// (change.go). A variable so the tests stand in an installed App (set in init: the client it serves mints with it).
var appTokenFor func(owner, repo string) (string, error)

func init() { appTokenFor = installTokenFor }

func installTokenFor(owner, repo string) (string, error) {
	if !githubConnected() {
		return "", errNoGitHub
	}
	id, err := installationFor(owner, repo)
	if err != nil {
		return "", err
	}
	tok, err := installationToken(id)
	var ae *APIError
	if err != nil && errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 403 || ae.Status == 404) {
		// the installation is gone (the App was uninstalled and installed again, with a new id): read them again,
		// and try once more with the one that acts on the repository now
		if repo != "" {
			repoInstalls.Lock()
			delete(repoInstalls.m, strings.ToLower(owner+"/"+repo))
			repoInstalls.Unlock()
		}
		refreshInstallationsSoon()
		if id2, err2 := installationFor(owner, repo); err2 == nil && id2 != id {
			return installationToken(id2)
		}
	}
	return tok, err
}

// ghPathOwner is the repository owner (and name) a GitHub API request is about: repos/{owner}/{name}/… in the path,
// $owner/$name in a GraphQL query's variables, the context of a markdown render. "" when it names none.
func ghPathOwner(path string, body any) (owner, repo string) {
	if rest, ok := strings.CutPrefix(path, "repos/"); ok {
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) >= 2 {
			name, _, _ := strings.Cut(parts[1], "?")
			return parts[0], name
		}
		return strings.SplitN(parts[0], "?", 2)[0], ""
	}
	m, _ := body.(map[string]any)
	if m == nil {
		if ms, ok := body.(map[string]string); ok && path == "markdown" {
			o, n, _ := strings.Cut(ms["context"], "/")
			return o, n
		}
		return "", ""
	}
	if vars, ok := m["variables"].(map[string]any); ok {
		o, _ := vars["owner"].(string)
		n, _ := vars["name"].(string)
		return o, n
	}
	return "", ""
}

// ---- git ----

// gitAuthEnvNow is gitAuthEnv with each installation's token for its account's repositories only (git's http.<url>.extraheader matches the URL's path
// by prefix, on a slash boundary, and case-sensitively: the account is given as GitHub spells it, in lower case, and
// as listed repositories spell it).
func gitAuthEnvNow() []string { return gitAuthEnvFor(appGitCreds()) }

// appGitCreds maps "https://github.com/<account>" to that installation's token.
func appGitCreds() map[string]string {
	creds := map[string]string{}
	owners := map[string][]string{} // lower-case account -> spellings
	for _, r := range getSettings().Repos {
		if o, _, ok := strings.Cut(r.Repo, "/"); ok {
			owners[strings.ToLower(o)] = append(owners[strings.ToLower(o)], o)
		}
	}
	for _, in := range appInstallations() {
		tok, err := installationToken(in.ID)
		if err != nil {
			log.Printf("git: %v", err)
			continue
		}
		for _, o := range append([]string{in.Account, strings.ToLower(in.Account)}, owners[strings.ToLower(in.Account)]...) {
			creds["https://github.com/"+o] = tok
		}
	}
	return creds
}

// appIdentity is prism's login and id: <slug>[bot] and the app's bot user. GitHub's REST API names the bot
// "<slug>[bot]"; its GraphQL API names it "<slug>" (sameLogin takes both).
func appIdentity() (string, int64, error) {
	a := getSettings().GitHubApp
	if a.Slug == "" {
		return "", 0, errors.New("the GitHub App has no slug")
	}
	return a.Slug + "[bot]", a.BotUserID, nil
}

// selfCache keeps what ghSelf answered for a minute: every page of the app asks /api/me, and each would otherwise
// be a GitHub request (and a token mint) for the same answer. Keyed by the App and the API base. A failure is kept
// for selfFailKeep, so while GitHub is failing or hanging the pages don't each wait on a new token mint and user read;
// one read at a time refreshes it (flight), and meanwhile the last good answer is served at once.
var selfCache struct {
	sync.Mutex
	key    string
	at     time.Time
	body   []byte // the last good answer
	err    error  // the last read's failure (nil after a success)
	errAt  time.Time
	flight chan struct{} // closed when the read under way ends
}

const selfFailKeep = 30 * time.Second

func cachedSelf(out any) error {
	a := getSettings().GitHubApp
	key := fmt.Sprintf("%s|%d|%s|%d", ghAPIBase, a.ID, a.Slug, a.BotUserID)
	for {
		selfCache.Lock()
		if selfCache.key != key {
			selfCache.key, selfCache.body, selfCache.err, selfCache.at, selfCache.errAt = key, nil, nil, time.Time{}, time.Time{}
		}
		body, cerr := selfCache.body, selfCache.err
		if body != nil && cerr == nil && time.Since(selfCache.at) < time.Minute {
			selfCache.Unlock()
			return json.Unmarshal(body, out)
		}
		if cerr != nil && time.Since(selfCache.errAt) < selfFailKeep {
			selfCache.Unlock()
			if body != nil {
				json.Unmarshal(body, out) // who prism was, with the failure: the page still names it
			}
			return cerr
		}
		if ch := selfCache.flight; ch != nil {
			selfCache.Unlock()
			if body != nil { // a read is under way: the last good answer, now
				return json.Unmarshal(body, out)
			}
			<-ch
			continue
		}
		ch := make(chan struct{})
		selfCache.flight = ch
		selfCache.Unlock()
		var raw json.RawMessage
		err := ghSelf(newGH(), &raw)
		selfCache.Lock()
		if selfCache.key == key {
			switch {
			case err == nil:
				selfCache.body, selfCache.at, selfCache.err = raw, time.Now(), nil
			case errors.Is(err, errNoGitHub): // nothing asked of GitHub: nothing to spare it
			default:
				selfCache.err, selfCache.errAt = err, time.Now()
			}
		}
		selfCache.flight = nil
		close(ch)
		selfCache.Unlock()
		if err != nil {
			if body != nil {
				json.Unmarshal(body, out)
			}
			return err
		}
		return json.Unmarshal(raw, out)
	}
}

// ghSelf reads the account prism posts as into out (login, id, name, avatar_url): the app's bot user, read with an
// installation token, which also checks that the app can mint one.
func ghSelf(g *GH, out any) error {
	if !githubConnected() {
		return errNoGitHub
	}
	l, _, err := appIdentity()
	if err != nil {
		return err
	}
	return g.do("GET", "users/"+url.PathEscape(l), nil, out)
}
