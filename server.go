package main

// The HTTP server: the embedded UI (ui/) and the JSON API under /api. Every /api handler goes through `api`, which
// checks who is calling (the startup token or a Google session), turns a codeErr into its HTTP status and writes JSON.
// Routes for other areas are registered from their own files (reviews_http.go, settingsRoutes in auth.go, hooks,
// repos, index, talk).

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

//go:embed ui
var uiFS embed.FS

// newServer: prism is on a public URL for GitHub and Slack, so a client can't hold a connection open by sending its
// headers slowly, or idle forever. No WriteTimeout: event streams (SSE) and long API calls stay open as long as needed.
// Bodies read before any authentication (the webhooks) get their own deadline (readHookBody).
func newServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
}

// uiFiles is the UI's files: the embedded ui/, or PRISM_UI_DIR in development.
func uiFiles() fs.FS {
	sub, _ := fs.Sub(uiFS, "ui")
	if d := os.Getenv("PRISM_UI_DIR"); d != "" { // development: serve ui/ from disk, so edits show on reload
		sub = os.DirFS(d)
	}
	return sub
}

var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// uiCSP is the Content-Security-Policy for every response: scripts only from prism itself plus index.html's inline
// script (the theme, set before the first paint) by its hash; styles may be inline (the UI sets style attributes);
// images from prism, data: and blob: URLs (a pasted image's preview) and the GitHub and Google avatars; requests only
// to prism; never framed. Read once at start (PRISM_UI_DIR: restart after editing index.html's inline script).
var uiCSP = sync.OnceValue(func() string {
	scripts := "'self'"
	if b, err := fs.ReadFile(uiFiles(), "index.html"); err == nil {
		for _, m := range inlineScript.FindAllSubmatch(b, -1) {
			h := sha256.Sum256(m[1])
			scripts += " 'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
		}
	}
	return "default-src 'self'; script-src " + scripts + "; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob: https://*.githubusercontent.com https://*.googleusercontent.com; connect-src 'self'; " +
		"object-src 'none'; base-uri 'self'; frame-ancestors 'none'"
})

// securityHeaders sets the browser protections on every response, the UI's and the API's.
func securityHeaders(h http.Handler) http.Handler {
	csp := uiCSP()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "same-origin")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Content-Security-Policy", csp)
		h.ServeHTTP(w, r)
	})
}

// uiHandler serves the embedded UI. The browser checks every file every time (no-cache: after an upgrade it must not
// run the old UI), and an embedded file carries an ETag, a hash of its content, so the check of an unchanged file is
// a 304 rather than the whole file again. (Embedded files have no modification time; PRISM_UI_DIR's files do, and
// get Last-Modified instead.)
func uiHandler() http.Handler {
	fsys := uiFiles()
	files := http.FileServer(http.FS(fsys))
	etags := map[string]string{} // URL path -> weak ETag
	if os.Getenv("PRISM_UI_DIR") == "" {
		fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			b, err := fs.ReadFile(fsys, p)
			if err != nil {
				return nil
			}
			h := sha256.Sum256(b)
			etags["/"+p] = `W/"` + hex.EncodeToString(h[:12]) + `"`
			return nil
		})
		etags["/"] = etags["/index.html"] // the file server answers / with index.html
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		if tag := etags[r.URL.Path]; tag != "" {
			w.Header().Set("ETag", tag) // http.FileServer answers a matching If-None-Match with 304
		}
		files.ServeHTTP(w, r)
	})
}

// routes is every route of a prism with a database (see app in onboard.go for one without).
func routes(token string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", uiHandler())

	api := func(pattern string, h func(w http.ResponseWriter, r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			// The startup token or a Google session (see identify). Both block other web pages from driving the API.
			id, why := identify(r, token)
			if id == nil {
				code := 403
				if ssoEnabled() || setupRoute(pattern) {
					code = 401
				}
				writeJSON(w, code, map[string]any{"error": why, "login": ssoEnabled()})
				return
			}
			// first run: the token link creates the admin account before it changes anything else
			if requireAccount(pattern, r, id) {
				writeJSON(w, 409, map[string]any{"error": "create the admin account first", "needs_account": true})
				return
			}
			r = withWho(r, id)
			out, err := runAudited(pattern, r, func(r *http.Request) (any, error) { return h(w, r) }) // the audit log (audit.go)
			if err != nil {
				code := 500
				var ce codeErr
				if isNoGitHub(err) { // however a handler wrapped it: 412, with what to do
					code, err = errNoGitHub.code, errNoGitHub
				} else if errors.As(err, &ce) {
					code = ce.code
				}
				writeJSON(w, code, map[string]string{"error": err.Error()})
				return
			}
			if out != nil {
				writeAPI(w, r, 200, out)
			}
		})
	}

	authRoutes(mux)
	hookRoutes(mux)
	apiRoutes(api)
	return securityHeaders(compress(mux))
}

// apiRoutes registers every /api route, in one flat list. A route only admins may call wraps its handler in
// adminOnly where it is registered; TestAPIRouteRoles lists every route with its role.
func apiRoutes(api registrar) {
	onboardRoutes(api)
	settingsRoutes(api)
	repoRoutes(api)
	mainBranchRoutes(api)
	talkRoutes(api)
	rvChatRoutes(api)
	explainRoutes(api)
	learnChatRoutes(api)
	learnImportRoutes(api)
	mapChatRoutes(api)
	repoChatRoutes(api)
	indexRoutes(api)
	graphRoutes(api)
	advisoryRoutes(api)
	scheduleRoutes(api)
	edgeRoutes(api)
	integrationRoutes(api)
	slackAdminRoutes(api)
	dreamRoutes(api)
	licenseRoutes(api)
	askRoutes(api)
	reviewRoutes(api)
	auditRoutes(api)
	coreRoutes(api)
}

// coreRoutes: who is signed in, usage, stats, the learnings list and previews. The review endpoints are in
// reviews_http.go.
func coreRoutes(api registrar) {
	api("GET /api/me", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var u struct {
			Login     string `json:"login"`
			ID        int64  `json:"id"`
			Name      string `json:"name"`
			AvatarURL string `json:"avatar_url"`
		}
		ghErr := cachedSelf(&u) // the account prism posts as: the GitHub App's bot (ghapp_auth.go)
		_, claudeErr := exec.LookPath("claude")
		me, s := whoFrom(r), getSettings()
		prov := activeProvider()
		// login is the GitHub identity prism posts as; user is the person signed in: a Google session, or for the
		// token link the account created at first run (Settings.Owner)
		out := map[string]any{"login": u.Login, "name": u.Name, "avatar_url": u.AvatarURL, "model": mainModel(),
			"data_dir": dataDir(), "storage": dbWhereText(), "claude_ok": claudeErr == nil, "claude_billing": claudeBilling(), "github_ok": ghErr == nil,
			"provider": prov, "provider_label": providerLabel(prov), "model_ok": modelReady(prov), "billing": providerBilling(prov),
			"admin": me.Admin, "via_token": me.ViaToken, "sso": ssoEnabled(), "setup_done": s.SetupDone != "",
			"github_source": map[bool]string{true: "app"}[s.GitHubApp.ready()], "github_app": s.GitHubApp.Slug, "call_word": callWord(),
			"github_statuses": s.GitHubApp.ready() && appHasStatuses(s.GitHubApp),
			"database":        true, "needs_database": false, "needs_account": len(adminEmails(s)) == 0,
			"version": version, "licensee": buildLicensee()}
		if ghErr != nil {
			out["github_error"] = ghErr.Error() // why prism can't use GitHub: onboarding says what to do
		}
		if me.Admin {
			out["integrations"] = integrationsHealth() // states only, never a secret (reach.go)
			out["notices"] = licenseWarningsNow()      // the free-use reminder, and a newer prism (license.go)
			if w := secretWarning(); w != "" {
				out["secret_warning"] = w // stored secrets can't be decrypted (secrets.go)
			}
		}
		if me.Email != "" {
			out["user"] = map[string]string{"email": me.Email, "name": me.Name, "picture": me.Picture}
		} else if me.ViaToken && s.Owner.Email != "" {
			out["user"] = map[string]string{"email": s.Owner.Email, "name": s.Owner.Name, "picture": googlePicture(s.Owner.Picture)}
		}
		return out, nil
	})

	api("GET /api/usage", func(w http.ResponseWriter, r *http.Request) (any, error) {
		p := activeProvider()
		var rl *RateLimit
		if p == provClaudeCode {
			rl = lastRateLimit() // null until a Claude Code run in this session reports it
		}
		return map[string]any{"usage": rl, "provider": p, "billing": providerBilling(p), "month": monthUsage()}, nil
	})

	api("GET /api/stats", func(w http.ResponseWriter, r *http.Request) (any, error) {
		repo := r.URL.Query().Get("repo")
		if repo == "" { // every repository, in one aggregate over the decisions
			return allRepoStats()
		}
		if o, n, ok := strings.Cut(repo, "/"); !ok || o == "" || n == "" {
			return nil, codeErr{400, "repo=owner/name, or no repo for every repository"}
		}
		return repoStats(repo)
	})

	api("GET /api/learnings", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return learningRepos(), nil
	})

	api("GET /api/learnings/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		return map[string]string{"repo": o + "/" + n, "local": rulesOf(o, n),
			"shared": sharedLearnings(o, n, ""), "shared_path": sharedPath, "team": teamLearnings(n),
			"local_path": dbWhereText()}, nil
	})

	// Rewriting the rules every review follows is an admin action; members teach through "Dismiss and teach".
	api("PUT /api/learnings/{owner}/{repo}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Local string `json:"local"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		learningsMu.Lock()
		defer learningsMu.Unlock()
		return map[string]bool{"ok": true}, putRules(o, n, in.Local)
	}))

	api("POST /api/preview", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Text, Repo string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		html, err := newGH().markdown(in.Text, in.Repo)
		return map[string]string{"html": html}, err
	})
}

// submitReview posts the review with one inline comment per finding in bodies (finding id -> text) and records the
// decisions. Findings GitHub can't anchor go into the body. A merged or closed pull request is refused (prClosedErr,
// a 409), for a person's post and prism's own alike: its state is read from GitHub first.
func submitReview(rv *Review, event, body string, bodies map[string]string, auto bool) (string, error) {
	rv.mu.Lock()
	if rv.Submitted != nil || rv.posting { // prism posting by itself and a person pressing Post at the same moment
		rv.mu.Unlock()
		return "", codeErr{409, "this review is already posted (or being posted) on GitHub"}
	}
	if rv.Status != "done" || rv.Replay { // a running, stopped or failed review, or an eval replay, is never posted
		rv.mu.Unlock()
		return "", codeErr{409, "only a finished review can be posted on GitHub"}
	}
	rv.posting = true
	defer func() { rv.mu.Lock(); rv.posting = false; rv.mu.Unlock() }()
	byID := map[string]*Finding{}
	for _, f := range rv.Findings {
		byID[f.ID] = f
	}
	pr, head := rv.PR, rv.PR.HeadSHA
	rv.mu.Unlock()
	if err := checkPostable(pr.Owner, pr.Repo, pr.Number); err != nil {
		return "", err
	}
	comments := []map[string]any{}
	ids := slices.Sorted(maps.Keys(bodies)) // a stable order on GitHub
	for _, id := range ids {
		f, text := byID[id], bodies[id]
		if f == nil {
			return "", codeErr{400, "unknown finding " + id}
		}
		if postedOutcome(f.Outcome) { // carried over from a review that posted it: its comment is on GitHub already
			delete(bodies, id) // and its decision was recorded there
			continue
		}
		if !f.InDiff { // GitHub can't anchor it: put it in the body
			body += fmt.Sprintf("\n\n---\n\n#### `%s:%d`\n%s", f.Path, f.Line, text)
			continue
		}
		// the finding's marker, which the text edited in prism may have lost: the watcher finds the thread by it
		cm := map[string]any{"path": f.Path, "line": f.Line, "side": "RIGHT", "body": withFindingMarker(text, f)}
		if f.StartLine > 0 && f.StartLine < f.Line {
			cm["start_line"], cm["start_side"] = f.StartLine, "RIGHT"
		}
		comments = append(comments, cm)
	}
	body = withSummaryFooter(body) // the footer, in the public build (license.go)
	url, err := postReview(newGH(), pr, head, event, body, comments)
	if err != nil {
		return "", err
	}
	rv.mu.Lock()
	rv.Submitted = &Submitted{URL: url, At: time.Now().Format(time.RFC3339), Event: event, Auto: auto}
	rv.PostError = ""
	rv.mu.Unlock()
	if err := recordSubmit(rv, event, bodies, auto); err != nil { // the review is posted; losing the label is not fatal
		log.Printf("recording decisions for %s: %v", rv.ID, err)
	}
	rv.save()
	return url, nil
}

// postReview is a variable so tests never reach GitHub.
var postReview = postReviewReal

// postReviewReal posts one review with all inline comments; if GitHub rejects a line (422),
// it folds the comments into the body. Bodies are capped below GitHub's 65536-char limit, and end with prism's
// marker (a body a person edited in prism is prism's post too), with any @<app> in its prose defused. The ids GitHub
// gives are recorded as prism's.
func postReviewReal(gh *GH, pr PRInfo, head, event, body string, comments []map[string]any) (string, error) {
	path := fmt.Sprintf("repos/%s/%s/pulls/%d/reviews", pr.Owner, pr.Repo, pr.Number)
	fit := func(s string) string {
		s = defuseTriggerText(s)
		if len(s) > 65000 {
			s = strings.ToValidUTF8(s[:64000], "") + "\n\n…[truncated: too long for GitHub]" // no half a character
		}
		if strings.TrimSpace(s) == "" { // no body: nothing anyone could take for a person's words
			return s
		}
		return withMarker(s, summaryMarker) // after the cut, which may leave a code block open: withMarker closes it
	}
	var res struct {
		ID      int64  `json:"id"`
		HTMLURL string `json:"html_url"`
	}
	inline := len(comments) > 0
	err := gh.write("POST", path, map[string]any{"commit_id": head, "event": event, "body": fit(body), "comments": comments}, &res)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == 422 && len(comments) > 0 && !strings.Contains(ae.Msg, "Can not approve your own") {
		var b strings.Builder
		b.WriteString(body)
		for _, c := range comments {
			fmt.Fprintf(&b, "\n\n---\n\n#### `%s:%v`\n%s", c["path"], c["line"], c["body"])
		}
		inline = false
		err = gh.write("POST", path, map[string]any{"commit_id": head, "event": event, "body": fit(b.String())}, &res)
	}
	if err == nil && res.HTMLURL == "" {
		res.HTMLURL = pr.URL // posted, but GitHub's answer was lost: the PR is where it is
	}
	if err == nil {
		notePosted(kindReview, res.ID)
		if inline && res.ID != 0 { // best effort: the comments carry their markers anyway
			var cs []struct {
				ID int64 `json:"id"`
			}
			if gh.do("GET", fmt.Sprintf("%s/%d/comments?per_page=100", path, res.ID), nil, &cs) == nil {
				for _, c := range cs {
					notePosted(kindReviewComment, c.ID)
				}
			}
		}
	}
	return res.HTMLURL, err
}

type codeErr struct {
	code int
	msg  string
}

func (e codeErr) Error() string { return e.msg }

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 8<<20)).Decode(v); err != nil {
		return codeErr{400, "bad JSON: " + err.Error()}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
