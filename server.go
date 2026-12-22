package main

// The HTTP server: the embedded UI (ui/) and the JSON API under /api. Every /api handler goes through `api`, which
// checks who is calling (the startup token or a Google session), turns a codeErr into its HTTP status and writes JSON.
// Routes for other areas are registered from their own files (reviews_http.go, settingsRoutes in auth.go, hooks,
// repos, index, talk).

import (
	"cmp"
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
	"net"
	"net/http"
	"net/url"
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
		// Every answer prism itself gives says so. An error without it came from something in front of prism (a
		// firewall, proxy or load balancer refusing the request), and the page says that instead of a bare code.
		hd.Set("X-Prism-Server", "1")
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
			if id == nil && why == whyDBDown { // not signed out: the page keeps its state and tries again
				writeJSON(w, 503, map[string]any{"error": why})
				return
			}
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
			// A startup token from an earlier start (prism restarted) with a Google session: the call is the session's, and
			// it may not be an admin's. Say so: the page forgets the token and draws itself again for who is signed in,
			// instead of offering what only the token's admin may do (ui/app.js api).
			if !id.ViaToken && r.Header.Get("X-Token") != "" {
				w.Header().Set("X-Prism-Token", "stale")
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
	attentionRoutes(api) // what waits for the person in the chats, and what they haven't read (attention.go)
	learnImportRoutes(api)
	learnVersionRoutes(api)
	learnAutoRoutes(api)
	mapChatRoutes(api)
	repoChatRoutes(api)
	indexRoutes(api)
	graphRoutes(api)
	advisoryRoutes(api)
	scheduleRoutes(api)
	problemsRoutes(api) // the Problems page: paused, retried and failed work (recovery.go)
	repoEventRoutes(api)
	edgeRoutes(api)
	dreamExplainRoutes(api)
	integrationRoutes(api)
	slackAdminRoutes(api)
	dreamRoutes(api)
	licenseRoutes(api)
	askRoutes(api)
	learnedRoutes(api) // what a pull request taught prism (hook_learned.go)
	reviewRoutes(api)
	sameChangeRoutes(api)
	prismOwnRoutes(api) // Post summary again, after a person deleted it (hook_prism_own.go)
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
		out["problems"] = problemsBrief(me.Admin) // the banner: a pause in force, and work that needs attention (recovery.go)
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
		local := rulesOf(o, n)
		return map[string]any{"repo": o + "/" + n, "local": local, "base": sha(local),
			"shared": sharedLearnings(o, n, ""), "shared_path": sharedPath, "team": teamLearnings(n),
			"local_path": dbWhereText(), "sources": ruleSources(o, n)}, nil
	})

	// Rewriting the rules every review follows is an admin action; members teach through "Dismiss and teach".
	api("PUT /api/learnings/{owner}/{repo}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, n, err := repoParams(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Local string  `json:"local"`
			Base  *string `json:"base"` // the GET's base: what the page edited, so a rule added since isn't written over
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Base == nil {
			return nil, codeErr{400, "base is required: send the base the rules were read with"}
		}
		learningsMu.Lock()
		defer learningsMu.Unlock()
		written := in.Local
		_, err = changeRules(repoKey(o, n), ruleMeta{By: requester(r), Source: srcManual, Note: "Edited by hand"}, func(cur string) (string, error) {
			if sha(cur) != *in.Base {
				return cur, codeErr{409, "The rules changed since you opened them (a lesson, a note or dreaming added to them). Reload, then make your edit again."}
			}
			// a rule prism wrote that the admin reworded is theirs now, as with the chat's edit (learnauto.go)
			written = markPersonEdits(cur, in.Local, time.Now().UTC().Format(time.RFC3339))
			return written, nil
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "base": sha(written), "local": written}, nil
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
// a 409), for a person's post and prism's own alike: its state is read from GitHub first. prism's own post passes body
// "": the summary is read under the posting guard, after any bypass that came while autoPost read the pull request.
func submitReview(rv *Review, event, body string, bodies map[string]string, auto bool) (string, error) {
	ownBody := auto && body == ""
	sticky := ownBody && wantsSticky(rv)
	rv.mu.Lock()
	if rv.Submitted != nil || rv.posting { // prism posting by itself and a person pressing Post at the same moment
		rv.mu.Unlock()
		return "", codeErr{409, "this review is already posted (or being posted)"}
	}
	if rv.Status != "done" || rv.Replay { // a running, stopped or failed review, or an eval replay, is never posted
		rv.mu.Unlock()
		return "", codeErr{409, "only a finished review can be posted"}
	}
	rv.posting = true
	defer func() { rv.mu.Lock(); rv.posting = false; rv.mu.Unlock() }()
	byID := map[string]*Finding{}
	for _, f := range rv.Findings {
		byID[f.ID] = f
	}
	for id := range bodies {
		if f := byID[id]; f != nil && (setAsideOutcome(f.Outcome) || f.Bypassed != nil || goneFromPR(f)) { // bypassed since the page was drawn, or removed on the pull request: that decision stands
			delete(bodies, id)
		}
	}
	switch {
	case sticky:
		body = stickyReviewBody(len(bodies))
	case ownBody:
		body = rv.SummaryBody // a bypass re-renders it before posting starts (bypassFinding)
	case !auto:
		// the page drew the summary before a finding it lists was bypassed: the summary as it is now, without it
		if slices.ContainsFunc(rv.Findings, func(f *Finding) bool {
			return f.Fingerprint != "" && (f.Bypassed != nil || setAsideOutcome(f.Outcome)) && strings.Contains(body, "prism:sfp="+f.Fingerprint)
		}) {
			body = rv.SummaryBody
		}
		body = ownSummaryMarkers(body, rv.Findings) // a person's summary: no marker of theirs passes for prism's, but the list markers of this review's findings
	}
	pr, head := rv.PR, rv.PR.HeadSHA
	rv.mu.Unlock()
	if err := checkPostable(pr.Owner, pr.Repo, pr.Number); err != nil {
		return "", err
	}
	// a person's Post after an earlier press whose answer was lost: that post is recorded, not repeated (autoPost read
	// the PR already). A comment another review of this PR put on the same lines is not posted again either (the
	// caller holds the PR's posting lock, so no other post lands in between).
	if !auto {
		if on, said, err := postedOnPR(pr.Owner, pr.Repo, pr.Number); err != nil && pressInDoubt(rv) { // posting could repeat it
			return "", codeErr{502, "an earlier post of this review may be on the pull request already, and its comments can't be read right now; try again in a moment: " + err.Error()}
		} else if err != nil {
			log.Printf("post %s: reading the pull request's comments: %v", rv.ID, err) // posted all the same: a person is there to see it
		} else if postLanded(rv, on, said, event, bodies, false) {
			rv.mu.Lock()
			url := rv.Submitted.URL
			rv.mu.Unlock()
			return url, nil
		} else {
			var already []string
			for id := range bodies {
				if f := byID[id]; f != nil && on[f.Fingerprint] {
					delete(bodies, id)
					already = append(already, id)
				}
			}
			if len(already) > 0 {
				markOnPR(rv, already)
			}
		}
	}
	body, comments, err := reviewComments(byID, bodies, body)
	if err != nil {
		return "", err
	}
	body = withSummaryFooter(body) + "\n" + reviewMarker(rv.ID) // the footer, in the public build (license.go); the outbox's marker (recovery.go)
	// before GitHub is called, for a stop in between; prism's own is in the outbox already (postBegin)
	if !auto {
		pressBegin(rv, pressIntent{Event: event, Bodies: bodies})
	}
	url, err := postReview(newGH(), pr, head, event, body, comments)
	if err != nil {
		if !auto { // the person is told, and a second press reads the pull request first
			workDone("press", rv.ID)
		}
		return "", err
	}
	rv.mu.Lock()
	rv.Submitted = &Submitted{URL: url, At: time.Now().Format(time.RFC3339), Event: event, Auto: auto}
	rv.PostError, rv.Recovery = "", nil
	rv.mu.Unlock()
	recordSubmit(rv, event, bodies, auto) // the review is posted: a label the database refuses is kept and written later
	rv.save()
	// last, once the review is stored as posted: a stop before this leaves the work open, and the start reads the
	// pull request (postLanded) instead of taking the review for one nobody posted
	postEnded(rv, nil) // a person's post ends prism's failed one too: it leaves Problems
	if !auto {
		workDone("press", rv.ID)
	}
	return url, nil
}

// ownSummaryMarkers is a summary a person posts (the page sends the rendered one, maybe edited): all marker syntax in it
// is broken (defuseMarkers), then the sfp markers of fs, the review's own findings, are made whole again, so a later
// review still knows what the summary listed. Text that names another finding, or prism's review marker, stays broken:
// it could stop a later review from posting.
func ownSummaryMarkers(body string, fs []*Finding) string {
	body = defuseMarkers(body)
	for _, f := range fs {
		if f.Fingerprint != "" {
			body = strings.ReplaceAll(body, "prism\u200b:sfp="+f.Fingerprint, "prism:sfp="+f.Fingerprint)
		}
	}
	return body
}

// reviewComments turns bodies (finding id -> text) into GitHub's inline comments, adding to body what GitHub can't
// anchor. A finding posted earlier (carried over from a review that posted it) is left out, and out of bodies.
func reviewComments(byID map[string]*Finding, bodies map[string]string, body string) (string, []map[string]any, error) {
	comments := []map[string]any{}
	ids := slices.Sorted(maps.Keys(bodies)) // a stable order on GitHub
	for _, id := range ids {
		f, text := byID[id], bodies[id]
		if f == nil {
			return "", nil, codeErr{400, "unknown finding " + id}
		}
		if postedOutcome(f.Outcome) { // its comment is on GitHub already
			delete(bodies, id) // and its decision was recorded there
			continue
		}
		// the text a person may have edited in prism, posted as prism's App: no live @mentions (of people, teams or
		// other bots), no @<app>, no HTML comment hiding text or posing as prism's marker (safeText, as a Bypass note)
		text = safeText(text)
		if !f.InDiff { // GitHub can't anchor it: put it in the body, with the summary's marker for it, so a retry after a
			// lost answer finds it there (postedOnPR) instead of posting it twice
			body += fmt.Sprintf("\n\n---\n\n#### `%s:%d`\n%s <!-- prism:sfp=%s:v -->", f.Path, f.Line, text, f.Fingerprint)
			continue
		}
		// the finding's marker, which the text edited in prism may have lost: the watcher finds the thread by it
		cm := map[string]any{"path": f.Path, "line": f.Line, "side": "RIGHT", "body": withFindingMarker(text, f)}
		if f.StartLine > 0 && f.StartLine < f.Line {
			cm["start_line"], cm["start_side"] = f.StartLine, "RIGHT"
		}
		comments = append(comments, cm)
	}
	return body, comments, nil
}

// postMore posts findings a person ticked after the review was posted, by prism or by a person (or settled with
// nothing to post), as one more review of the same pull request: a comment, with no summary. Only the newest review
// of the PR posts (an older one's lines are behind the code), never a finding a teammate bypassed, and never what
// prism's comments on the PR already carry: that is read under the PR's posting lock, so prism's own post of another
// review can't land the same comment in between. Only what it posts is recorded: the findings left unticked keep
// their labels. Its address is added to Submitted.More; a settled review stays settled (prism posted no summary),
// with its "nothing new" post kept. It returns the review's address and how many findings it posted.
func postMore(rv *Review, bodies map[string]string) (string, int, error) {
	rv.mu.Lock()
	switch {
	case rv.Submitted == nil:
		rv.mu.Unlock()
		return "", 0, codeErr{409, "this review isn't posted yet: post it first"}
	case rv.posting:
		rv.mu.Unlock()
		return "", 0, codeErr{409, "this review is being posted right now"}
	case rv.Replay:
		rv.mu.Unlock()
		return "", 0, codeErr{409, "an evaluation replay is never posted"}
	}
	byID := map[string]*Finding{}
	for _, f := range rv.Findings {
		byID[f.ID] = f
	}
	for id := range bodies {
		f := byID[id]
		if f == nil {
			rv.mu.Unlock()
			return "", 0, codeErr{400, "unknown finding " + id}
		}
		if f.Status == "refuted" || f.Status == "withdrawn" || f.Status == "pending" {
			rv.mu.Unlock()
			return "", 0, codeErr{400, fmt.Sprintf("%q can't be posted: it is %s", f.Title, f.Status)}
		}
		if setAsideOutcome(f.Outcome) || (f.Bypassed != nil && !postedOutcome(f.Outcome)) { // a teammate bypassed it since this page was drawn: their decision stands
			rv.mu.Unlock()
			return "", 0, codeErr{409, fmt.Sprintf("%q can't be posted: it was bypassed", f.Title)}
		}
		if goneFromPR(f) { // a person deleted prism's comment for it, or dismissed the review that carried it
			why := "it was removed on the pull request"
			if f.Removed == nil {
				why = "the review that carried it was dismissed"
			}
			rv.mu.Unlock()
			return "", 0, codeErr{409, fmt.Sprintf("%q can't be posted: %s", f.Title, why)}
		}
		if postedOutcome(f.Outcome) || inSummaryOnly(f) { // inSummaryOnly: the summary lists it already (the page offers no button)
			delete(bodies, id)
		}
	}
	if len(bodies) == 0 {
		rv.mu.Unlock()
		return "", 0, codeErr{409, "nothing to post: these comments are already on the pull request"}
	}
	pr := rv.PR
	rv.mu.Unlock()
	// the PR's lock first, the review's posting flag second, as autoPost does: autoPost, holding the lock, waits for
	// that flag to clear (waitPosting), which it never would if this set it and then waited for the lock
	defer lockPRPosts(pr.Owner, pr.Repo, pr.Number)()
	rv.mu.Lock()
	if rv.posting || rv.Submitted == nil {
		rv.mu.Unlock()
		return "", 0, codeErr{409, "this review is being posted right now"}
	}
	rv.posting = true
	head := rv.PR.HeadSHA
	rv.mu.Unlock()
	defer func() { rv.mu.Lock(); rv.posting = false; rv.mu.Unlock() }()
	// under the lock: a newer review may have finished (and posted) while this waited for it
	if why := reviewStale(rv); why != "" { // its head is old: a newer review's comments land where the code is now
		return "", 0, codeErr{409, "post from the newest review of this pull request: " + strings.TrimSuffix(why, "; ask in the newer review")}
	}
	if err := checkPostable(pr.Owner, pr.Repo, pr.Number); err != nil {
		return "", 0, err
	}
	on, said, err := postedOnPR(pr.Owner, pr.Repo, pr.Number)
	if err != nil { // without knowing what is on the PR, posting could repeat it
		return "", 0, codeErr{502, "couldn't read the pull request's comments: " + postWhy(err)}
	}
	moreLanded(rv, bodies, on, said)
	if len(bodies) == 0 {
		workDone("press", rv.ID) // an earlier press a stop cut off, if there was one: recorded now
		return "", 0, codeErr{409, "nothing to post: these comments are already on the pull request"}
	}
	rv.mu.Lock()
	body, comments, err := reviewComments(byID, bodies, "")
	rv.mu.Unlock()
	if err != nil {
		return "", 0, err
	}
	pressBegin(rv, pressIntent{Bodies: bodies, More: true})
	url, err := postReview(newGH(), pr, head, "COMMENT", body, comments)
	if err != nil {
		workDone("press", rv.ID) // the person is told, and a second press reads the pull request first
		return "", 0, err
	}
	rv.mu.Lock()
	rv.Submitted.More = append(rv.Submitted.More, url)
	rv.PostError = ""
	rv.mu.Unlock()
	// auto: label only what was posted (the rest were decided, or not, when the review was posted)
	recordSubmit(rv, "COMMENT", bodies, true)
	rv.save()
	workDone("press", rv.ID)
	return url, len(bodies), nil
}

// moreLanded takes out of bodies (finding id -> text) what prism's comments on the pull request already carry (on and
// said: postedOnPR), so the page stops offering it. A comment an earlier press of this review put there, its answer
// or its record lost, is recorded as posted.
func moreLanded(rv *Review, bodies map[string]string, on map[string]bool, said map[string]string) {
	var already []string
	lost := map[string]string{}
	rv.mu.Lock()
	for _, f := range rv.Findings {
		text, ok := bodies[f.ID]
		// a finding outside the diff goes into the review's body: if a summary on the PR lists it, that would repeat it
		if !ok || (!on[f.Fingerprint] && (f.InDiff || said[f.Fingerprint] == "")) {
			continue
		}
		if on[f.Fingerprint] {
			lost[f.ID] = text
		}
		delete(bodies, f.ID)
		already = append(already, f.ID)
	}
	rv.mu.Unlock()
	if len(already) == 0 {
		return
	}
	markOnPR(rv, already)
	if lostOwnPosts(rv, lost); len(lost) > 0 { // an earlier press of this one landed, its answer lost: posted
		recordSubmit(rv, "COMMENT", lost, true)
	}
	rv.save()
}

// postReview is a variable so tests never reach GitHub.
var postReview = postReviewReal

// postReviewReal posts one review with all inline comments; if GitHub rejects a line (422),
// it folds the comments into the body. Bodies are capped below GitHub's 65536-char limit, and end with prism's
// marker (a body a person edited in prism is prism's post too), with any @<app> in its prose defused. The ids GitHub
// gives are recorded as prism's.
func postReviewReal(gh *GH, pr PRInfo, head, event, body string, comments []map[string]any) (string, error) {
	path := fmt.Sprintf("repos/%s/%s/pulls/%d/reviews", pr.Owner, pr.Repo, pr.Number)
	fit := fitReviewBody
	var res struct {
		ID      int64  `json:"id"`
		HTMLURL string `json:"html_url"`
	}
	inline := len(comments) > 0
	err := gh.write("POST", path, map[string]any{"commit_id": head, "event": event, "body": fit(body), "comments": comments}, &res)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == 422 && len(comments) > 0 && !strings.Contains(ae.Msg, "Can not approve your own") {
		var b strings.Builder
		mark := "" // the outbox's marker stays the body's last line (reviewIDMarker): after the folded comments
		if i := strings.LastIndex(body, "\n"+reviewMarkerPrefix); i >= 0 {
			body, mark = body[:i], body[i:]
		}
		b.WriteString(body)
		for _, c := range comments {
			fmt.Fprintf(&b, "\n\n---\n\n#### `%s:%v`\n%s", c["path"], c["line"], c["body"])
		}
		b.WriteString(mark)
		inline = false
		err = gh.write("POST", path, map[string]any{"commit_id": head, "event": event, "body": fit(b.String())}, &res)
	}
	if err == nil && res.HTMLURL == "" {
		res.HTMLURL = pr.URL // posted, but GitHub's answer was lost: the PR is where it is
	}
	if err == nil {
		notePosted(kindReview, res.ID)
		if inline && res.ID != 0 { // best effort: the comments carry their markers anyway
			for page := 1; ; page++ { // every page: a review may carry more than 100 comments
				var cs []struct {
					ID int64 `json:"id"`
				}
				if gh.do("GET", fmt.Sprintf("%s/%d/comments?per_page=100&page=%d", path, res.ID, page), nil, &cs) != nil {
					break
				}
				for _, c := range cs {
					notePosted(kindReviewComment, c.ID)
				}
				if len(cs) < 100 {
					break
				}
			}
		}
	}
	return res.HTMLURL, err
}

// fitReviewBody is a review body as prism posts it: any @<app> in its prose defused, capped below GitHub's limit, and
// ending with prism's marker.
func fitReviewBody(s string) string {
	s = defuseTriggerText(s)
	if len(s) > 65000 {
		mark := "" // the outbox's marker is the last line (reviewIDMarker): the cut must not take it, or a retry posts twice
		if i := strings.LastIndex(s, "\n"+reviewMarkerPrefix); i >= 0 && !strings.Contains(s[i+1:], "\n") {
			s, mark = s[:i], s[i:]
		}
		s = strings.ToValidUTF8(s[:min(len(s), 64000)], "") + "\n\n…[truncated: too long for GitHub]" + mark // no half a character
	}
	if strings.TrimSpace(s) == "" { // no body: nothing anyone could take for a person's words
		return s
	}
	return withMarker(s, summaryMarker) // after the cut, which may leave a code block open: withMarker closes it
}

// editReview changes the body of one of prism's reviews on a pull request. A variable so tests never reach GitHub.
var editReview = func(pr PRInfo, id int64, body string) error {
	return newGH().write("PUT", fmt.Sprintf("repos/%s/%s/pulls/%d/reviews/%d", pr.Owner, pr.Repo, pr.Number, id), map[string]string{"body": fitReviewBody(body)}, nil)
}

type codeErr struct {
	code int
	msg  string
}

func (e codeErr) Error() string { return e.msg }

var urlInText = regexp.MustCompile(`(?: at)? ?https?://\S+`)

// postWhy is why a call for a person's post failed, in the words the page shows them: the reason, without GitHub's
// name or an address prism called. Only for what a person reads: the retries classify the error itself (classifyErr).
func postWhy(err error) string {
	if isNoGitHub(err) { // the API answers it with what to do (routes)
		return err.Error()
	}
	why := err.Error()
	var ae *APIError
	var ue *url.Error
	var oe *net.OpError
	switch {
	case classifyErr(err).Reason == "github_limit":
		return "too many requests right now; try again in a few minutes"
	case errors.As(err, &ae):
		why = fmt.Sprintf("%s (%d)", cmp.Or(strings.TrimSpace(ae.Msg), http.StatusText(ae.Status), "refused"), ae.Status)
	case errors.As(err, &ue) && ue.Timeout():
		return "no answer in time"
	case errors.As(err, &ue) && errors.As(err, &oe) && oe.Op == "dial":
		return "no connection could be made"
	case errors.As(err, &ue):
		return "the connection dropped before an answer came"
	}
	why = urlInText.ReplaceAllString(why, "")
	return strings.NewReplacer("the GitHub App", "prism's App", "GitHub's answer", "the answer", "GitHub ", "", "GitHub", "").Replace(why)
}

// postErr is what a posting route answers when a call failed under it: postWhy's reason after what. prism's own
// refusals (codeErr) are said as they are.
func postErr(what string, err error) error {
	if err == nil || errors.As(err, new(codeErr)) {
		return err
	}
	return codeErr{502, what + ": " + postWhy(err)}
}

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
