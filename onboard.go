package main

// Account-first onboarding.
//
// prism can start without a database. Until one is connected it serves only the UI, GET /api/me and POST
// /api/setup/database (the token link only); every other /api route answers 503. Connecting one creates the tables,
// remembers the address, finishes the startup main would have done (settings, the Claude token, interrupted reviews,
// the background loops, once) and switches to every route without a restart.
//
// And until an admin account exists, the token-link holder creates one (POST /api/setup/account) before changing
// anything else: the api wrapper in routes answers 409 to the token link's other writes (requireAccount).

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// Owner is the account the token link's holder created at first run: the token-link session is shown as this person.
type Owner struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
	// Picture: the owner's Google profile photo, remembered the first time they sign in with Google (auth.go), so
	// the token link shows it too. Only a Google photo address (googlePicture) is kept.
	Picture string `json:"picture,omitempty"`
}

// googlePicture keeps a profile photo address only if it is Google's (https://lhN.googleusercontent.com/...), the
// one place the UI loads it from.
func googlePicture(u string) string {
	if googlePictureRE.MatchString(u) {
		return u
	}
	return ""
}

var googlePictureRE = regexp.MustCompile(`^https://lh\d\.googleusercontent\.com/[^\s"'<>]+$`)

// app switches from the database-less routes to the full ones once a database is connected.
type app struct {
	token     string
	full      http.Handler
	bare      http.Handler // no database yet
	ready     atomic.Bool  // the database is connected and startup has finished
	mu        sync.Mutex   // one database setup at a time
	startOnce sync.Once
}

func newApp(token string) *app {
	a := &app{token: token, full: routes(token)}
	a.bare = a.noDatabaseRoutes()
	return a
}

func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a.ready.Load() {
		a.full.ServeHTTP(w, r)
		return
	}
	a.bare.ServeHTTP(w, r)
}

// startLoops starts the background work; a variable so tests can count it. The scheduler (scheduler.go) runs every
// job an admin sees on the Schedules page; besides it run the Slack connection, a check at start, and the anonymous
// stats' own daily loop.
var startLoops = func() {
	sched.start()
	startRecovery()    // retries paused and failed work when it is due (recovery.go)
	slackSocketStart() // Slack's Socket Mode connection, when Slack is set up that way (slack_socket.go)
	// listed repositories whose visibility GitHub hasn't told yet: they count as private until it does (license.go)
	go refreshVisibility(false)
	// dreaming's on-merge runs a restart cut off (dream_passes.go)
	go resumeDreamMerges()
	go statsLoop(context.Background(), statsFirstDelay, statsEvery) // the daily anonymous stats, public build (stats.go)
}

// start finishes starting once the database is open: what main does after openDB. It runs once. Settings that can't
// be read stop it: prism never runs on empty settings, or the next change would store them over the real ones.
func (a *app) start() error {
	var err error
	a.startOnce.Do(func() {
		initSecretKey() // before anything reads a stored secret (secrets.go)
		if err = loadSettings(); err != nil {
			return
		}
		upgradeStoredSecrets() // secrets stored in plain text or as enc:v1: are encrypted as enc:v2: (secrets.go)
		convertStoredLinks()   // links stored in the settings before repo_edges (graph_edges.go), once
		loadClaudeToken()
		loadProviderKeys()
		logProviderStart()
		restoreAdminFiles() // prices.json and the local seed, back from the database on a new disk (storage.go)
		recoverAtStart()    // interrupted reviews, posts, webhook deliveries and jobs (recovery.go)
		startLoops()
		a.ready.Store(true)
	})
	return err
}

// tokenMatches: the request carries the startup token in X-Token. ?t= counts only outside /api/ (the printed link,
// which the UI reads, checks with X-Token and strips from the address bar): a full-admin token in an API URL would be
// kept by every reverse proxy's and load balancer's access log. The UI reads the review event stream with fetch and
// the header for the same reason (ui/app.js sseStream).
func tokenMatches(r *http.Request, token string) bool {
	eq := func(s string) bool { return s != "" && subtle.ConstantTimeCompare([]byte(s), []byte(token)) == 1 }
	if token == "" {
		return false
	}
	if eq(r.Header.Get("X-Token")) {
		return true
	}
	return !strings.HasPrefix(r.URL.Path, "/api/") && eq(r.URL.Query().Get("t"))
}

const noDatabaseYet = "prism has no database yet"

// noDatabaseRoutes: the UI, who is calling, and connecting a database. Nothing here touches the database.
func (a *app) noDatabaseRoutes() http.Handler {
	mux := http.NewServeMux()
	files := uiHandler()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/hooks/") || strings.HasPrefix(p, "/auth/") {
			writeJSON(w, 503, map[string]any{"error": noDatabaseYet, "needs_database": true})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		if !tokenMatches(r, a.token) {
			writeJSON(w, 403, map[string]any{"error": "bad or missing token: open the link printed in the terminal", "login": false})
			return
		}
		writeJSON(w, 200, map[string]any{"database": false, "needs_database": true, "needs_account": true, "admin": true, "via_token": true,
			"sso": false, "setup_done": false, "model": mainModel(), "provider": activeProvider(), "provider_label": providerLabel(activeProvider()),
			"billing": currentBilling(), "data_dir": dataDir(), "storage": ""})
	})
	mux.HandleFunc("POST /api/setup/database", a.setupDatabase)
	return securityHeaders(mux)
}

// setupDatabase connects the database the token link's holder typed in, creates the tables, remembers the address
// and switches prism to every route. The address is never logged or returned.
func (a *app) setupDatabase(w http.ResponseWriter, r *http.Request) {
	if !tokenMatches(r, a.token) {
		writeJSON(w, 401, map[string]string{"error": "only the link prism printed in the terminal can connect a database"})
		return
	}
	var in struct {
		URL string `json:"url"`
	}
	if err := decode(r, &in); err != nil {
		writeJSON(w, 400, map[string]string{"error": "send {\"url\": \"postgres://…\"}"}) // the decode error could quote the body
		return
	}
	dsn, msg := checkDatabaseURL(in.URL)
	if msg != "" {
		writeJSON(w, 400, map[string]string{"error": msg})
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ready.Load() {
		writeJSON(w, 409, map[string]string{"error": "prism already has a database"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := openDB(ctx, dsn); err != nil {
		writeJSON(w, 400, map[string]string{"error": databaseError(err, dsn)})
		return
	}
	saved := true
	if os.Getenv("PRISM_DATABASE_URL") == "" {
		if err := saveDatabaseURL(dsn); err != nil {
			log.Printf("couldn't remember the database address: %v", err)
			saved = false
		}
	}
	if err := a.start(); err != nil {
		log.Printf("start: %v", err)
		writeJSON(w, 500, map[string]string{"error": "prism couldn't read its settings from this database; restart prism and try again"})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "storage": dbWhereText(), "version": dbVersionText(), "saved": saved})
}

// checkDatabaseURL: a postgres:// or postgresql:// address with a host. The message never quotes the address.
func checkDatabaseURL(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	const shape = "it should look like postgres://user:password@host:5432/database"
	if raw == "" {
		return "", "enter the database address: " + shape
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "the database address doesn't parse: " + shape
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return "", "the database address must start with postgres:// or postgresql://"
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", "the database address has no host: " + shape
	}
	return raw, ""
}

// databaseError says why the database can't be used, without the password or the address.
func databaseError(err error, dsn string) string {
	msg := pgMessage(err)
	if u, perr := url.Parse(dsn); perr == nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			msg = strings.ReplaceAll(msg, pw, "********")
			msg = strings.ReplaceAll(msg, url.QueryEscape(pw), "********")
			msg = strings.ReplaceAll(msg, url.PathEscape(pw), "********")
		}
	}
	msg = strings.ReplaceAll(msg, dsn, "the address")
	low := strings.ToLower(msg)
	host := ""
	if u, perr := url.Parse(dsn); perr == nil {
		host = u.Host
	}
	switch {
	case strings.Contains(low, "password authentication failed") || strings.Contains(low, "28p01") || strings.Contains(low, "sqlstate 28000"):
		return "the database refused the user name or password"
	case strings.Contains(low, "connection refused") || strings.Contains(low, "no such host") || strings.Contains(low, "timeout") ||
		strings.Contains(low, "deadline exceeded") || strings.Contains(low, "network is unreachable"):
		return "can't reach a database at " + host + ": is it running, and is the host and port right?"
	case strings.Contains(low, "3d000") || (strings.Contains(low, "database") && strings.Contains(low, "does not exist")):
		return "the server has no such database: create it first (prism creates the tables, not the database)"
	}
	return "can't use the database: " + msg
}

// ---------- the admin account ----------

// hasAdmin: some member is an admin. Until then the token link must create the admin account first.
func hasAdmin() bool { return len(adminEmails(getSettings())) > 0 }

// setupRoute: the onboarding writes the token link may make before an admin account exists.
func setupRoute(pattern string) bool {
	return pattern == "POST /api/setup/account" || pattern == "POST /api/setup/database"
}

// requireAccount: the token link's writes wait for the admin account; reads, other people and the setup routes don't.
func requireAccount(pattern string, r *http.Request, id *who) bool {
	if !id.ViaToken || r.Method == http.MethodGet || r.Method == http.MethodHead || setupRoute(pattern) {
		return false
	}
	return !hasAdmin()
}

// normalEmail lowercases and checks a work email: one plain address, no display name.
func normalEmail(s string) (string, bool) {
	e := strings.ToLower(strings.TrimSpace(s))
	if len(e) < 3 || len(e) > 254 || strings.ContainsAny(e, " \t\r\n<>,;\"'") {
		return "", false
	}
	a, err := mail.ParseAddress(e)
	if err != nil || a.Name != "" || a.Address != e {
		return "", false
	}
	at := strings.LastIndex(e, "@")
	if at <= 0 || strings.Count(e, "@") != 1 {
		return "", false
	}
	domain := e[at+1:]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return "", false
	}
	return e, true
}

// cleanName: a display name without control characters, at most 80 characters.
func cleanName(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if r := []rune(s); len(r) > 80 {
		s = strings.TrimSpace(string(r[:80]))
	}
	return s
}

func onboardRoutes(api registrar) {
	setupCheckRoutes(api)
	// Creating the first admin account: the token link only, and only while no admin exists.
	api("POST /api/setup/account", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if !whoFrom(r).ViaToken {
			return nil, codeErr{403, "only the link prism printed in the terminal can create the admin account"}
		}
		var in struct {
			Name  string `json:"name"`
			Email string `json:"email"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		email, ok := normalEmail(in.Email)
		if !ok {
			return nil, codeErr{400, "enter a work email address, like you@example.com"}
		}
		name := cleanName(in.Name)
		if hasAdmin() {
			return nil, codeErr{409, "an admin account already exists"}
		}
		taken := false
		now := time.Now().Format(time.RFC3339)
		if err := updateSettings(func(s *Settings) {
			if len(adminEmails(*s)) > 0 { // checked again in the same step as the save
				taken = true
				return
			}
			if m := s.member(email); m != nil {
				m.Role, m.Source, m.AddedAt = "admin", "invited", now
			} else {
				s.Members = append(s.Members, Member{Email: email, Role: "admin", Source: "invited", AddedAt: now})
			}
			s.Owner = Owner{Email: email, Name: name}
		}); err != nil {
			return nil, err
		}
		if taken {
			return nil, codeErr{409, "an admin account already exists"}
		}
		return map[string]any{"user": map[string]string{"email": email, "name": name}, "setup_done": getSettings().SetupDone != ""}, nil
	})

	// With a database already connected there is nothing to set up: moving to another is a restart with -db.
	api("POST /api/setup/database", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if !whoFrom(r).ViaToken {
			return nil, codeErr{403, "only the link prism printed in the terminal can connect a database"}
		}
		return nil, codeErr{409, "prism already has a database: to move to another, restart prism with -db"}
	})
}

// ---------- the setup checks: what onboarding shows for the model and GitHub ----------

// claudeProbe runs the claude CLI with the environment reviews run with; a variable so tests don't run it.
var claudeProbe = func(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Env = claudeEnv()
	cmd.WaitDelay = 2 * time.Second
	return cmd.Output()
}

// claudeCheck is what onboarding's Claude step shows: is the CLI here, which version, and is it signed in.
type claudeCheck struct {
	Found    bool   `json:"found"`
	Version  string `json:"version,omitempty"`
	LoggedIn *bool  `json:"logged_in"`         // null when this CLI can't say (no `claude auth status`)
	Method   string `json:"method,omitempty"`  // how it signs in, as the CLI says: claude.ai, oauth_token, api_key…
	Account  string `json:"account,omitempty"` // the Claude account's email
	Plan     string `json:"plan,omitempty"`    // the subscription: pro, max, team, enterprise
	Source   string `json:"source"`            // settings | env | cli, as GET /api/settings
	Billing  string `json:"billing"`
}

func checkClaude(ctx context.Context) claudeCheck {
	c := claudeCheck{Source: claudeSource(), Billing: claudeBilling()}
	if _, err := exec.LookPath("claude"); err != nil {
		return c
	}
	c.Found = true
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if out, err := claudeProbe(ctx, "--version"); err == nil {
		c.Version, _, _ = strings.Cut(strings.TrimSpace(string(out)), " ") // "2.1.345 (Claude Code)"
	}
	out, err := claudeProbe(ctx, "auth", "status", "--json")
	var st struct {
		LoggedIn         *bool  `json:"loggedIn"`
		AuthMethod       string `json:"authMethod"`
		Email            string `json:"email"`
		SubscriptionType string `json:"subscriptionType"`
	}
	// a signed-out CLI exits non-zero but still prints its status
	if len(out) > 0 && json.Unmarshal(out, &st) == nil && st.LoggedIn != nil {
		c.LoggedIn, c.Method, c.Account, c.Plan = st.LoggedIn, st.AuthMethod, st.Email, st.SubscriptionType
	} else if err == nil {
		log.Printf("claude auth status: unexpected answer")
	}
	return c
}

// setupRepo is one repository prism's GitHub identity can read, for onboarding's checklist.
type setupRepo struct {
	Repo        string `json:"repo"`
	Private     bool   `json:"private"`
	Description string `json:"description,omitempty"`
	PushedAt    string `json:"pushed_at,omitempty"`
}

// githubRepos lists the repositories prism's GitHub App is installed on, most recently pushed first, without archived
// ones (appRepos: all of them, every page). more: there are more than it read (never, now that it reads them all).
func githubRepos() ([]setupRepo, bool, error) {
	if !getSettings().GitHubApp.ready() {
		return nil, false, errNoGitHub
	}
	return appRepos()
}

func setupCheckRoutes(api registrar) {
	api("GET /api/setup/claude", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return checkClaude(r.Context()), nil
	}))
	// The active provider's check (or ?provider=), with the settings as saved: setup saves a key or host first.
	api("GET /api/setup/model", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		p := r.URL.Query().Get("provider")
		if p == "" {
			p = activeProvider()
		}
		if !validProvider(p) {
			return nil, codeErr{400, "provider is one of claudecode, anthropic, openai or ollama"}
		}
		return checkProvider(r.Context(), p), nil
	}))
	// The same check with a base URL or host typed in Settings or setup and not saved yet, so the models are listed
	// as it is typed. Keys stay the saved ones. A POST: a cookie session needs X-Prism for it, so no other site can
	// have prism send a saved key to an address of its choosing.
	api("POST /api/setup/model", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Provider       string `json:"provider"`
			OpenAIBaseURL  string `json:"openai_base_url"`
			OllamaHost     string `json:"ollama_host"`
			LiteLLMBaseURL string `json:"litellm_base_url"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		p := in.Provider
		if p == "" {
			p = activeProvider()
		}
		if !validProvider(p) {
			return nil, codeErr{400, "provider is one of claudecode, anthropic, openai, ollama or litellm"}
		}
		o := endpointOverride{OpenAIBaseURL: strings.TrimRight(strings.TrimSpace(in.OpenAIBaseURL), "/"), OllamaHost: strings.TrimRight(strings.TrimSpace(in.OllamaHost), "/"), LiteLLMBaseURL: strings.TrimRight(strings.TrimSpace(in.LiteLLMBaseURL), "/")}
		if !validEndpoint(o.OpenAIBaseURL) || !validEndpoint(o.LiteLLMBaseURL) || !validOllamaHost(o.OllamaHost) {
			return nil, codeErr{400, "the address must be an http or https URL"}
		}
		return checkProvider(withEndpointOverride(r.Context(), o), p), nil
	}))
	// prism's GitHub App, as GitHub says now: its permissions, events and installations (ghapp.go).
	api("GET /api/setup/github", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if !getSettings().GitHubApp.ready() {
			return nil, errNoGitHub
		}
		if err := refreshApp(); err != nil {
			return nil, codeErr{502, "GitHub didn't answer about the GitHub App: " + err.Error()}
		}
		return map[string]any{"source": "app", "app": githubAppView(getSettings())}, nil
	}))
	api("GET /api/setup/github/repos", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		rs, more, err := githubRepos()
		if isNoGitHub(err) {
			return nil, errNoGitHub
		}
		if err != nil {
			return nil, codeErr{502, "GitHub didn't list the repositories: " + err.Error()}
		}
		return map[string]any{"repos": rs, "more": more, "app": true}, nil
	}))
}
