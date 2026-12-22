package main

// GitHub REST client: prism's own GitHub App (ghapp.go, ghapp_auth.go), JSON in and out, typed errors. Each request
// carries the token of the App's installation on the repository's owner.
// It also holds graphql (the GraphQL queries themselves are in watch.go and reply.go).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// GitHub client. prism reaches GitHub only through its own GitHub App: never a personal token, the gh CLI's login,
// GH_TOKEN or GITHUB_TOKEN, so it can't pick up the login of whoever runs it and post as them.
type GH struct {
	token string // a fixed token: the App's own JWT, for the App's endpoints (appAPI)
	app   bool   // acts as the GitHub App: each request gets the token of the installation on its repository's owner
	owner string // the owner whose installation a request that names none uses
}

func newGH() *GH { return &GH{app: true} }

// credKey names the client's credential for caches, never holding it.
func (g *GH) credKey() string {
	if g.app {
		return fmt.Sprintf("app:%d", getSettings().GitHubApp.ID)
	}
	return hashID(g.token)[:12]
}

// tokenFor is the token a request to path sends: the client's own, or the app installation's for its owner.
func (g *GH) tokenFor(path string, body any) (string, error) {
	if !g.app {
		if g.token == "" {
			return "", errNoGitHub
		}
		return g.token, nil
	}
	owner, repo := ghPathOwner(path, body)
	if owner == "" {
		owner = g.owner
	}
	return appTokenFor(owner, repo)
}

// githubConnected: prism's GitHub App is created and installed somewhere (whether GitHub accepts it is another
// question). A variable so the tests stand in an installed App.
var githubConnected = appConnected

func appConnected() bool { return getSettings().GitHubApp.ready() && len(appInstallations()) > 0 }

// noGitHubMsg is what everything that needs GitHub says when prism has no GitHub App installed.
const noGitHubMsg = "GitHub not connected: create and install prism's GitHub App"

// errNoGitHub: prism has no GitHub App installed. The API answers it with 412 (see routes in server.go).
var errNoGitHub = codeErr{412, noGitHubMsg}

// isNoGitHub: err is (or says) errNoGitHub, however it was wrapped.
func isNoGitHub(err error) bool {
	return err != nil && (errors.Is(err, errNoGitHub) || strings.Contains(err.Error(), noGitHubMsg))
}

var ghOffLogged atomic.Bool

// githubOff: prism has no GitHub App installed, so a background pass skips. It logs once each time GitHub goes from
// connected (or start) to not connected, never on every pass.
func githubOff() bool {
	if githubConnected() {
		ghOffLogged.Store(false)
		return false
	}
	if !ghOffLogged.Swap(true) {
		log.Printf("%s (Settings → GitHub): background checks of pull requests wait until then", noGitHubMsg)
	}
	return true
}

type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return fmt.Sprintf("GitHub %d: %s", e.Status, e.Msg) }

var httpc = &http.Client{Timeout: 60 * time.Second}

var ghAPIBase = "https://api.github.com/" // a variable so tests can point it at a local server

// do sends one request and decodes the answer into out. A lost answer is an error.
func (g *GH) do(method, path string, body, out any) error {
	return g.send(method, path, body, out, false)
}

// write sends a change (a comment, a review, a status, a resolve). Once GitHub accepted it, it is done: a lost answer
// leaves out empty instead of failing, so callers never repeat a change that happened.
func (g *GH) write(method, path string, body, out any) error {
	return g.send(method, path, body, out, true)
}

func (g *GH) send(method, path string, body, out any, isWrite bool) error {
	status, _, data, err := g.roundTrip(method, path, body, nil)
	if err != nil && status == 0 {
		return err
	}
	if err != nil && status < 300 {
		if isWrite {
			return nil // GitHub accepted the change: it is done, even if its answer was lost (out stays empty)
		}
		return fmt.Errorf("reading GitHub's answer: %w", err)
	}
	if status >= 300 {
		return apiError(status, data)
	}
	return decodeInto(data, out)
}

// roundTrip sends one request and returns the status, headers and body. Every answer's rate-limit headers are noted
// for the pollers (recovery.go). status is 0 when no answer came.
func (g *GH) roundTrip(method, path string, body any, hdr map[string]string) (int, http.Header, []byte, error) {
	tok, err := g.tokenFor(path, body)
	if err != nil {
		return 0, nil, nil, err
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, ghAPIBase+path, rd)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := httpc.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	noteRate(res.StatusCode, res.Header, data)
	return res.StatusCode, res.Header, data, err
}

func apiError(status int, data []byte) error {
	var e struct {
		Message string `json:"message"`
		Errors  any    `json:"errors"`
	}
	_ = json.Unmarshal(data, &e)
	msg := e.Message
	if e.Errors != nil {
		b, _ := json.Marshal(e.Errors)
		msg += " " + string(b)
	}
	return &APIError{status, msg}
}

func decodeInto(data []byte, out any) error {
	if out == nil {
		return nil
	}
	if s, ok := out.(*string); ok {
		*s = string(data)
		return nil
	}
	return json.Unmarshal(data, out)
}

// etags remembers the last answer to each GET a poll repeats (by token and path), with its ETag. GitHub answers a
// request carrying If-None-Match with 304 when nothing changed, and a 304 doesn't count against the rate limit.
var etags = newRecent[string, etagEntry](2000)

type etagEntry struct {
	tag  string
	body []byte
}

// forgetCond drops what getCond remembered of path: the next read gets the whole answer again (changed), so a pass
// that couldn't finish with some of it reads it again.
func (g *GH) forgetCond(path string) { etags.put(g.credKey()+" "+path, etagEntry{}) }

// getCond is a conditional GET: changed is false when GitHub answered 304 (nothing changed since the last answer to
// this request), and out then holds that last answer again.
func (g *GH) getCond(path string, out any) (changed bool, err error) {
	key := g.credKey() + " " + path
	var hdr map[string]string
	prev, had := etags.get(key)
	if had && prev.tag != "" {
		hdr = map[string]string{"If-None-Match": prev.tag}
	}
	status, h, data, err := g.roundTrip("GET", path, nil, hdr)
	if err != nil && status == 0 {
		return false, err
	}
	switch {
	case status == http.StatusNotModified && had:
		return false, decodeInto(prev.body, out)
	case err != nil:
		return false, fmt.Errorf("reading GitHub's answer: %w", err)
	case status >= 300:
		return false, apiError(status, data)
	}
	if tag := h.Get("ETag"); tag != "" {
		etags.put(key, etagEntry{tag, data})
	}
	return true, decodeInto(data, out)
}

type ghPR struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	HTMLURL   string `json:"html_url"`
	State     string `json:"state"` // open | closed
	Merged    bool   `json:"merged"`
	MergedAt  string `json:"merged_at"`
	ClosedAt  string `json:"closed_at"`
	Draft     bool   `json:"draft"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Changed   int    `json:"changed_files"`
	User      struct {
		Login     string `json:"login"`
		AvatarURL string `json:"avatar_url"`
		Type      string `json:"type"` // User | Bot | Organization
	} `json:"user"`
	Base struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
			SSHURL   string `json:"ssh_url"`
			CloneURL string `json:"clone_url"`
			Private  bool   `json:"private"`
		} `json:"repo"`
	} `json:"base"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"` // "" when the fork was deleted; another repository for a fork
		} `json:"repo"`
	} `json:"head"`
}

type ghComment struct {
	ID          int64  `json:"id"`
	Path        string `json:"path"`
	Line        int    `json:"line"`
	Body        string `json:"body"`
	CreatedAt   string `json:"created_at"`   // comments
	SubmittedAt string `json:"submitted_at"` // reviews
	HTMLURL     string `json:"html_url"`
	User        struct {
		Login string `json:"login"`
		Type  string `json:"type"` // "Bot" for CI and coverage bots
	} `json:"user"`
}

// kind is which of GitHub's lists the comment came from (prCommentsErr reads all three): its id is numbered there.
func (c ghComment) kind() string {
	switch {
	case c.Path != "":
		return kindReviewComment
	case c.SubmittedAt != "":
		return kindReview
	}
	return kindIssueComment
}

func (c ghComment) when() string {
	if c.CreatedAt != "" {
		return c.CreatedAt
	}
	return c.SubmittedAt
}

// markdown renders GFM exactly as GitHub will show it.
func (g *GH) markdown(text, repo string) (string, error) {
	var html string
	err := g.do("POST", "markdown", map[string]string{"text": text, "mode": "gfm", "context": repo}, &html)
	return html, err
}

// graphql runs one GitHub GraphQL query.
func (g *GH) graphql(query string, vars map[string]any, out any) error {
	// a query that names no owner (a mutation by node id), several installations: the one whose token
	// GitHub accepts is the node's
	if _, named := vars["owner"]; g.app && g.owner == "" && !named {
		if insts := appInstallations(); len(insts) > 1 {
			var err error
			for _, in := range insts {
				if err = (&GH{app: true, owner: in.Account}).graphql(query, vars, out); err == nil {
					return nil
				}
			}
			return err
		}
	}
	var res struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	// always read: GraphQL answers 200 even when a mutation failed, and says so only in the answer
	if err := g.do("POST", "graphql", map[string]any{"query": query, "variables": vars}, &res); err != nil {
		return err
	}
	if len(res.Errors) > 0 {
		return fmt.Errorf("GitHub GraphQL: %s", res.Errors[0].Message)
	}
	if out == nil { // a mutation whose answer isn't needed
		return nil
	}
	return json.Unmarshal(res.Data, out)
}

// login is the account this client acts as: the App's bot, <slug>[bot].
func (g *GH) login() (string, error) {
	l, _, err := g.identity()
	return l, err
}

// identity is the login and numeric id of the account this client acts as: the App's bot user (GET /user is for
// people, not installations). The App's own JWT acts as no account.
func (g *GH) identity() (string, int64, error) {
	if !g.app {
		return "", 0, errors.New("the GitHub App's own token acts as no account")
	}
	return appIdentity()
}
