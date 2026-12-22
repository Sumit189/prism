//go:build e2e

// The end-to-end harness: the real prism server (the same routes and embedded UI as main) against a stand-in
// GitHub that records every call, with the model stubbed out, seeded with repositories, pull requests, reviews,
// rules, links and people. Browser tests drive it; nothing leaves the machine.
//
// One instance needs its own port, database and home folder. Build once, then run as many as you like:
//
//	go test -c -tags e2e -o /tmp/prism-e2e.test .
//	E2E_PORT=4601 E2E_DB=prism_e2e_a E2E_HOME=/tmp/prism-e2e-a /tmp/prism-e2e.test -test.run '^TestE2E$' -test.timeout 0 -test.v
//
// (or `go test -tags e2e -run '^TestE2E$' -timeout 0 -count=1 -v .` with the same variables; kill the compiled
// binary rather than `go test`, whose child would keep the port).
//
//   - E2E_DB must start with prism_e2e_ (or be prism_<something>_e2e): that database is dropped and created afresh on E2E_PG (default the dev
//     container, postgres://prism:prism-test-only@127.0.0.1:55432). Drop it when done:
//     docker exec prism-dev-pg dropdb -U prism --force <name>
//   - E2E_HOME (default <tmp>/prism-e2e-<db>) holds the git repositories the stand-in GitHub serves and prism's data
//     folder; it is emptied at start.
//   - E2E_KEEP=1 restarts on what the last run left instead: the database and E2E_HOME are kept, the stand-in
//     GitHub's state (its pull requests, comments, recorded calls; saved to E2E_HOME/stand-in.json before it answers
//     any write, and after each POST /__e2e route) is read back, nothing is seeded, and prism starts as after a crash (recoverAtStart). For the
//     restart, crash-loop and kill-mid-post scenarios: kill the binary (kill -9 too), start it again with E2E_KEEP=1.
//     With no saved state it starts fresh, as without it.
//   - E2E_WEBHOOK=off starts with the webhook off (polling only; see POST /__e2e/mode), once seeding is done.
//   - E2E_ECHO=1: prism's own writes on the stand-in (its comments, replies, reviews, edits, deletions, resolved
//     threads) come back to it as webhooks, as GitHub sends them, so loop-proofing is tested for real.
//   - E2E_EDIT_DEBOUNCE (a Go duration, e.g. 1s or 0s): how long an edited comment must stay quiet before prism acts on
//     it; prism's own default is 20s.
//
// It blocks until killed (or POST /__e2e/stop). GET /__e2e/info answers {"ready": true, ...} once seeding is done,
// with the sign-in links and the seeded review ids. The test routes, none of which need signing in:
//
//	GET  /__e2e/info                      urls, sign-in links, seeded ids, people
//	GET  /__e2e/login?as=admin|member|owner[&to=#/reviews]   signs the browser in (a session cookie) and opens prism
//	GET  /__e2e/calls[?since=N]           {"github": [every call to the stand-in], "model": [every model call], "next": N}
//	POST /__e2e/push    {"repo","number","files":{"path":"content"|null},"message"}   new head + synchronize webhook (re-review)
//	POST /__e2e/merge   {"repo","number","files","message"}   merge into main: closed+merged and push webhooks (the real on-merge path);
//	                    without "number": a direct push to main
//	POST /__e2e/close   {"repo","number"}   closed without merging (+ its webhook)
//	POST /__e2e/pr      {"repo","number","branch","title","body","author","files"}   opens a pull request from main (+ its
//	                    opened webhook); without "number" the next free one. Its merge base is main as it is now, so a
//	                    direct push to main first (merge without "number") sets what the PR changes from (a go.mod
//	                    require line, then a PR bumping it)
//	POST /__e2e/comment {"repo","number","body","user","reply_to","path","line","resolve"}   a person's comment (+ its webhook)
//	POST /__e2e/hook    {"event","payload"}   any signed GitHub webhook to the real handler, sent even with the webhook
//	                    off (/__e2e/webhook is the same)
//	POST /__e2e/edit    {"comment_id","body"|"delete":true|"dismiss":true,"user"}   edit or delete a comment, edit or
//	                    dismiss a review, on the stand-in (+ its webhook, with changes.body.from). user: who does it, by
//	                    default its author; "prism" is prism's own login (its own change, which must trigger nothing)
//	POST /__e2e/thread  {"comment_id","resolved":true|false,"user"}   resolve or unresolve a review thread
//	POST /__e2e/pr-edit {"repo","number","title","body","base","draft":true|false,"user"}   edited (with changes), or
//	                    converted_to_draft / ready_for_review
//	POST /__e2e/repo    {"repo","action","to","user"}   archived | unarchived | renamed | transferred ("to": the new
//	                    owner/name; the old name keeps answering, as GitHub redirects) | deleted | privatized | publicized
//	POST /__e2e/react   {"comment_id","user","content":"+1"|"-1"|...,"remove":true}   a person's reaction, or taken back (GitHub
//	                    has no webhook for either: POST /__e2e/poll {"what":"asks"} reads them)
//	POST /__e2e/review  {"repo","number","user","state":"APPROVED"|"CHANGES_REQUESTED"|"COMMENTED","body"}   a person submits a
//	                    review (+ its webhook); as on GitHub, they are no longer a requested reviewer then
//	POST /__e2e/request {"repo","number","user"|"team","remove":true}   asks a person or a team to review (+ its webhook)
//	POST /__e2e/reopen  {"repo","number"}   reopens a closed pull request (+ its webhook)
//	GET  /__e2e/comments[?repo=&number=]   the stand-in's comments and reviews as it keeps them, deleted ones too
//	GET  /__e2e/mode    POST /__e2e/mode {"webhook":false|true,"echo":true|false,"debounce_ms":N,"teams":true|false,
//	                    "clock_ahead_s":N}   teams: the App may read team members (off: 403, as without the Members
//	                    permission); clock_ahead_s: how far prism's clock for polls and time-outs runs ahead; webhook off: the
//	                    harness's changes send no webhook and prism forgets the deliveries it saw, so it polls
//	POST /__e2e/poll    {"repo","what":"changes"|"mentions"|"watch"|"all"|"asks"}   runs prism's polls now (the fallback for
//	                    edits and deletions reads the stand-in's since= lists, by updated_at)
//	POST /__e2e/fail    {"github":[{"method","path","query","status","retry_after","rate_limit","timeout_ms","drop","lose","times","message"}],
//	                     "model":[{"pass","mode","reset_in_s","until","delay_ms","times"}],
//	                     "db":{"drop":true,"down_ms":N}, "clear":"all"|"github"|"model"}      GET /__e2e/fail lists the rules
//	POST /__e2e/model   {"pass","output"} | {"clear":true}   replace a pass's canned answer
//	POST /__e2e/stop    exits
//
// Every route that changes the stand-in (comment, edit, thread, pr-edit, repo, hook) also takes "delivery" (the
// X-GitHub-Delivery id), "same_id": N (N more deliveries with that id: GitHub's redelivery), "new_id": N (N more,
// each with a new id, as the organization's webhook sending the same event) and "webhook": false (no webhook). Each
// answers what prism said to every delivery ("webhooks", or "deliveries" for hook). GET /__e2e/calls?writes=1 lists
// only the calls that change something (POST, PATCH, PUT, DELETE, GraphQL mutations). seeded.events in /__e2e/info
// has the ids seedEvents made for the webhook-event scenarios.
//
// Model passes (for /fail and /model): review verify explain samechange index merged reply mention change talk learnchat
// learnimport mapchat repochat lessonfix dream_tidy dream_habits dream_retire dream_security dream_share dream_explain.
// Model failure modes: usage_limit (pauses the provider until the reset), overloaded, timeout, auth, error, garbage
// (the answer doesn't fit the schema), nonsense (a well-formed answer citing things that don't exist).
package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// e2eReal keeps the real implementations TestMain swaps for stubs, captured when the package initializes (before
// TestMain runs): the harness puts them back, since its GitHub is a local stand-in.
var e2eReal = struct {
	enqueueThread    func(threadJob)
	enqueueMention   func(mentionJob) bool
	reactEyes        func(string, string, bool, int64)
	postIssueComment func(string, string, int, string) error
	readQuestion     func(mentionJob) (string, bool, error)
	setStatus        func(string, string, string, string, string, string) error
	postedOnPR       func(string, string, int) (map[string]bool, map[string]string, error)
	branchGuarded    func(string, string, string) (bool, error)
	fetchPR          func(string, string, int) (*ghPR, error)
	fetchPRStates    func(string, string, []int) (map[int]ghPRState, error)
	prStateRefresh   func(string, string, int, prStateRow)
	ghDefaultBranch  func(string, string) (string, error)
	ghBranchExists   func(string, string, string) (bool, error)
	graphTree        func(string, string, func(string)) (string, string, error)
	graphOnMerge     func(string, string, string)
	dreamTree        func(string, string) (string, string, error)
	graphCheck       func(string, string)
	remoteHead       func(string, string, string) (string, error)
	askKick          func(string, string, int)
	askAsync         func(func())
	repoVisibility   func(string, string) (string, error)
}{enqueueThread, enqueueMention, reactEyes, postIssueComment, readQuestion, setStatus, postedOnPR, branchGuarded, fetchPR, fetchPRStates,
	prStateRefresh, ghDefaultBranch, ghBranchExists, graphTree, graphOnMerge, dreamTree, graphCheck, remoteHead, askKick, askAsync,
	repoVisibility}

const (
	e2eHookSecret = "e2e-webhook-secret-not-real"
	e2eBot        = "prism-e2e[bot]"
)

var e2eDBURL string

// e2eKeep: E2E_KEEP=1 with a saved stand-in state: this run continues the last one (no wipe, no seed).
var e2eKeep bool

const e2eStateFile = "stand-in.json"

// init prepares what TestMain reads first: a fresh database (TestMain wants PRISM_TEST_DATABASE_URL) and a data
// folder that is never the developer's ~/.prism. Only when E2E_DB is set: the normal suite never sees this.
func init() {
	name := os.Getenv("E2E_DB")
	if name == "" {
		return
	}
	if !regexp.MustCompile(`^prism_(e2e_[a-z0-9_]{1,50}|[a-z0-9_]{1,40}_e2e)$`).MatchString(name) {
		fmt.Fprintln(os.Stderr, "E2E_DB must look like prism_e2e_<lower case letters, digits, _> or prism_<...>_e2e: it is dropped and created afresh")
		os.Exit(2)
	}
	home := cmp.Or(os.Getenv("E2E_HOME"), filepath.Join(os.TempDir(), "prism-e2e-"+strings.TrimPrefix(name, "prism_e2e_")))
	home, _ = filepath.Abs(home)
	_, err := os.Stat(filepath.Join(home, e2eStateFile))
	e2eKeep = os.Getenv("E2E_KEEP") == "1" && err == nil
	if !e2eKeep {
		if err := e2eFreshHome(home); err != nil {
			fmt.Fprintln(os.Stderr, "E2E_HOME:", err)
			os.Exit(2)
		}
	}
	os.Setenv("E2E_HOME", home)
	os.Setenv("PRISM_HOME", filepath.Join(home, "data"))
	// git can only reach the local stand-in: an https remote (github.com) goes to a closed local port
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		os.Setenv(k, "http://127.0.0.1:9")
	}
	os.Setenv("NO_PROXY", "127.0.0.1,localhost")
	base := strings.TrimRight(cmp.Or(os.Getenv("E2E_PG"), "postgres://prism:prism-test-only@127.0.0.1:55432"), "/")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, base+"/postgres?sslmode=disable")
	if err == nil {
		if e2eKeep { // the last run's database, as it was when the server stopped
			var n int
			if err = c.QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE datname = $1", name).Scan(&n); err == nil && n == 0 {
				err = fmt.Errorf("E2E_KEEP=1, but database %s is gone", name)
			}
		} else if _, err = c.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err == nil {
			_, err = c.Exec(ctx, "CREATE DATABASE "+name)
		}
		c.Close(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "E2E database:", err)
		os.Exit(2)
	}
	e2eDBURL = base + "/" + name + "?sslmode=disable"
	os.Setenv("PRISM_TEST_DATABASE_URL", e2eDBURL)
}

// e2eSaved is the stand-in GitHub's state and the harness's records, written to E2E_HOME/stand-in.json so that a
// restart with E2E_KEEP=1 sees the same pull requests, comments and markers prism left on them.
type e2eSaved struct {
	Repos    []e2eSavedRepo
	Moved    map[string]string
	PRs      map[string]*fakePR
	Comments []*fakeComment
	Next     int64
	Calls    []map[string]any
	Seq      int64
	Seeded   map[string]any
	Model    []map[string]any
	HookOff  bool
	Echo     bool
}

type e2eSavedRepo struct {
	Full              string
	Private, Archived bool
	Bare, Work        string
}

// saveState writes the state, whole, in place of the last copy (a kill mid-write leaves the last one). The stand-in
// calls it before each answer: whatever prism was told landed is on disk before prism hears it.
func (h *e2eHarness) saveState() {
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	var st e2eSaved
	g := h.gh
	g.mu.Lock()
	for _, r := range g.repos {
		st.Repos = append(st.Repos, e2eSavedRepo{r.Full, r.Private, r.Archived, r.bare, r.work})
	}
	st.Moved, st.PRs, st.Comments, st.Next, st.Calls = g.moved, g.prs, g.cs, g.next, g.calls
	gh, err := json.Marshal(st)
	g.mu.Unlock()
	if err != nil {
		log.Printf("e2e: saving the stand-in's state: %v", err)
		return
	}
	var out e2eSaved // a copy: the live maps stay the stand-in's
	json.Unmarshal(gh, &out)
	out.Seq, out.HookOff, out.Echo = h.seq.Load(), h.hookOff.Load(), h.echo.Load()
	h.mu.Lock()
	out.Seeded, out.Model = h.seeded, h.model
	b, err := json.Marshal(out)
	h.mu.Unlock()
	if err != nil {
		log.Printf("e2e: saving the harness's state: %v", err)
		return
	}
	tmp := filepath.Join(h.home, e2eStateFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		err = os.Rename(tmp, filepath.Join(h.home, e2eStateFile))
		if err != nil {
			log.Printf("e2e: saving state: %v", err)
		}
	}
}

// restore reads back what saveState wrote.
func (h *e2eHarness) restore() error {
	b, err := os.ReadFile(filepath.Join(h.home, e2eStateFile))
	if err != nil {
		return err
	}
	var st e2eSaved
	if err := json.Unmarshal(b, &st); err != nil {
		return err
	}
	g := h.gh
	g.mu.Lock()
	for _, r := range st.Repos {
		g.repos[strings.ToLower(r.Full)] = &fakeRepo{Full: r.Full, Private: r.Private, Archived: r.Archived, bare: r.Bare, work: r.Work}
	}
	if st.PRs != nil {
		g.prs = st.PRs
	}
	if st.Moved != nil {
		g.moved = st.Moved
	}
	g.cs, g.next, g.calls = st.Comments, st.Next, st.Calls
	g.mu.Unlock()
	for _, c := range st.Calls { // JSON reads numbers as float64; the routes read seq as int64
		if f, ok := c["seq"].(float64); ok {
			c["seq"] = int64(f)
		}
	}
	for _, c := range st.Model {
		if f, ok := c["seq"].(float64); ok {
			c["seq"] = int64(f)
		}
	}
	h.seq.Store(st.Seq)
	h.hookOff.Store(st.HookOff)
	h.echo.Store(st.Echo)
	h.mu.Lock()
	if st.Seeded != nil {
		h.seeded = st.Seeded
	}
	h.model = st.Model
	h.mu.Unlock()
	return nil
}

// e2eFreshHome empties home, but only a folder this harness made (or an empty one): never someone's files.
func e2eFreshHome(home string) error {
	marker := filepath.Join(home, ".prism-e2e")
	if ents, err := os.ReadDir(home); err == nil && len(ents) > 0 {
		if _, err := os.Stat(marker); err != nil {
			return fmt.Errorf("%s is not empty and was not made by the e2e harness", home)
		}
		if err := os.RemoveAll(home); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	return os.WriteFile(marker, nil, 0o600)
}

type e2eHarness struct {
	home, url, token string
	port             int
	app              *app
	gh               *fakeGH
	ready            atomic.Bool
	hookOff          atomic.Bool  // polling only: the harness's own changes send no webhook (POST /__e2e/mode)
	echo             atomic.Bool  // prism's own writes on the stand-in come back as webhooks, as on GitHub
	seq              atomic.Int64 // orders GitHub and model calls together
	gitMu            sync.Mutex
	teams            atomic.Bool  // the App may read team members (POST /__e2e/mode)
	ahead            atomic.Int64 // seconds prism's pollClock runs ahead (POST /__e2e/mode)
	saveMu           sync.Mutex   // one saveState at a time, so an older copy never replaces a newer one

	mu        sync.Mutex
	model     []map[string]any
	modelFail []*e2eModelFail
	override  map[string]json.RawMessage
	seeded    map[string]any
	passOf    map[uintptr]string
	dbDown    context.CancelFunc
}

// TestE2E is the harness. It runs only with E2E_DB and E2E_PORT set, and never returns.
func TestE2E(t *testing.T) {
	port, _ := strconv.Atoi(os.Getenv("E2E_PORT"))
	if e2eDBURL == "" || port == 0 {
		t.Skip("set E2E_DB and E2E_PORT to run the end-to-end harness")
	}
	h := &e2eHarness{home: os.Getenv("E2E_HOME"), port: port, url: fmt.Sprintf("http://127.0.0.1:%d", port), token: randomString(16),
		override: map[string]json.RawMessage{}, seeded: map[string]any{}}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("listen on %d: %v", port, err)
	}
	h.setup(t)
	go func() { log.Fatal(newServer(h.handler()).Serve(ln)) }()
	if e2eKeep {
		log.Printf("e2e: listening on %s (restarting on the last run's state)", h.url)
		if err := h.restore(); err != nil {
			t.Fatalf("restoring: %v", err)
		}
		if err := h.app.start(); err != nil { // as after a crash: recoverAtStart picks up what was interrupted
			t.Fatalf("starting: %v", err)
		}
	} else {
		log.Printf("e2e: listening on %s (seeding)", h.url)
		if err := h.seed(); err != nil {
			t.Fatalf("seeding: %v", err)
		}
	}
	if os.Getenv("E2E_ECHO") == "1" {
		h.echo.Store(true)
	}
	if os.Getenv("E2E_WEBHOOK") == "off" { // after seeding, which needs the webhook
		if err := h.setWebhook(false); err != nil {
			t.Fatalf("turning the webhook off: %v", err)
		}
	}
	h.ready.Store(true)
	h.saveState()
	info, _ := json.MarshalIndent(h.info(), "", "  ")
	fmt.Printf("E2E READY %s\n%s\n", h.url, info)
	os.WriteFile(filepath.Join(h.home, "ready.json"), info, 0o600)
	select {}
}

// setup puts back the real GitHub-facing code, points it at the stand-in, stubs the model and opens the database.
func (h *e2eHarness) setup(t *testing.T) {
	r := e2eReal
	enqueueThread, enqueueMention, reactEyes, postIssueComment, setStatus = r.enqueueThread, r.enqueueMention, r.reactEyes, r.postIssueComment, r.setStatus
	postedOnPR, branchGuarded, fetchPR, fetchPRStates, prStateRefresh = r.postedOnPR, r.branchGuarded, r.fetchPR, r.fetchPRStates, r.prStateRefresh
	ghDefaultBranch, ghBranchExists, graphTree, graphOnMerge, dreamTree = r.ghDefaultBranch, r.ghBranchExists, r.graphTree, r.graphOnMerge, r.dreamTree
	readQuestion, graphCheck, remoteHead, askKick, askAsync, repoVisibility = r.readQuestion, r.graphCheck, r.remoteHead, r.askKick, r.askAsync, r.repoVisibility
	appTokenFor = installTokenFor // a real installation token, minted by the stand-in with the App key made below
	githubConnected = appConnected
	requireIndex = true
	pushURL = func(o, n string) string { return h.gh.bareOf(o + "/" + n) }
	// nothing may leave the machine: every Go HTTP client only reaches loopback (prism's own is already so)
	http.DefaultTransport = loopbackOnly{http.DefaultTransport}

	h.gh = newFakeGH(h)
	srv := httptest.NewServer(h.gh)
	h.gh.base = srv.URL
	ghAPIBase = srv.URL + "/"
	// a stand-in OSV.dev that knows no advisories, so a pull request changing go.mod or package.json with advisories on
	// is checked as usual without leaving the machine
	osvBase = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Queries []json.RawMessage `json:"queries"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/querybatch" || json.NewDecoder(r.Body).Decode(&q) != nil {
			http.Error(w, `{"code":5,"message":"Bug not found"}`, http.StatusNotFound)
			return
		}
		res := make([]struct{}, len(q.Queries))
		json.NewEncoder(w).Encode(map[string]any{"results": res})
	})).URL

	h.passOf = map[uintptr]string{}
	for name, s := range map[string]obj{"review": reviewSchema, "verify": verdictSchema, "explain": explainSchema, "samechange": sameSchema,
		"dream_tidy": dreamSchema, "dream_habits": habitsSchema, "dream_retire": retireSchema, "dream_security": dreamSecuritySchema,
		"dream_share": shareSchema, "dream_explain": dreamExplainSchema, "index": indexSchema, "merged": mergedSchema,
		"learnchat": learnChatSchema, "learnimport": learnImportSchema, "mapchat": mapChatSchema, "repochat": repoChatSchema,
		"mention": mentionSchema, "reply": replySchema, "change": changeSchema, "talk": talkSchema, "lessonfix": lessonFixSchema} {
		h.passOf[reflect.ValueOf(s).Pointer()] = name
	}
	providerFor = func(p string) Provider { return e2eProvider{h, p} }
	pollClock = func() time.Time { return time.Now().Add(time.Duration(h.ahead.Load()) * time.Second) }

	// how long an edited comment must stay quiet before prism acts on it (prism's own default: 20s)
	if d, err := time.ParseDuration(os.Getenv("E2E_EDIT_DEBOUNCE")); err == nil {
		editDebounce = d
	}
	listenURL = h.url
	ensureDataDir()
	// stored secrets (the App's key, the provider key) are encrypted with a key kept in E2E_HOME, like secret.key: a
	// restart with E2E_KEEP=1 reads them again (TestMain's key is new on every run)
	kf := filepath.Join(h.home, "e2e-secret.key")
	key, _ := os.ReadFile(kf) // none yet on a fresh home: made now
	if len(key) != 32 {
		key = make([]byte, 32)
		rand.Read(key)
		if err := os.WriteFile(kf, key, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setSecretKey(newKeyState(key, kf))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := openDB(ctx, e2eDBURL); err != nil { // the database's own schema, not TestMain's
		t.Fatal(err)
	}
	if err := loadSettings(); err != nil {
		t.Fatal(err)
	}
	h.app = newApp(h.token)
}

func (h *e2eHarness) handler() http.Handler {
	mux := http.NewServeMux()
	h.routes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !h.ready.Load() {
			http.Error(w, "the e2e harness is still seeding: wait for GET /__e2e/info to say ready", http.StatusServiceUnavailable)
			return
		}
		h.app.ServeHTTP(w, r)
	})
	return mux
}

func (h *e2eHarness) info() map[string]any {
	h.mu.Lock()
	seeded := map[string]any{}
	for k, v := range h.seeded {
		seeded[k] = v
	}
	h.mu.Unlock()
	return map[string]any{
		"ready": h.ready.Load(), "url": h.url, "pid": os.Getpid(), "home": h.home, "data": dataDir(), "database": e2eDBURL,
		"github_api": h.gh.base, "token": h.token, "token_url": h.url + "/?t=" + h.token,
		"login": map[string]string{
			"admin":  h.url + "/__e2e/login?as=admin",
			"member": h.url + "/__e2e/login?as=member",
			"owner":  h.url + "/__e2e/login?as=owner",
		},
		"people": map[string]string{
			"owner@acme.test":  "admin; the account the token link is",
			"admin@acme.test":  "admin",
			"member@acme.test": "member: uses prism and may post as a comment, but can't approve, request changes or change settings",
		},
		"github_people": map[string]string{"alice": "writer, author of acme/api PRs", "bob": "writer, acme/web", "carol": "writer, acme/billing",
			"dave": "writer, reviewer who replies", "eve": "read-only outsider",
			"rita": "read-only, to ask for a review", "vera": "a member who can only read", "tom": "read-only, in the platform team"},
		"repos":  h.gh.repoList(),
		"mode":   h.mode(),
		"seeded": seeded,
	}
}

// ---------------- the model stub ----------------

// e2eProvider stands in for every provider: runModelReal still resolves the model, honours a paused provider and
// records a usage limit (recovery.go), as with a real one.
type e2eProvider struct {
	h *e2eHarness
	p string
}

func (p e2eProvider) Name() string { return p.p }
func (p e2eProvider) Run(ctx context.Context, r ModelRun, out any) error {
	return p.h.runModel(ctx, p.p, r, out)
}
func (p e2eProvider) Check(context.Context) ProviderStatus {
	ms, _ := p.Models(context.Background())
	return ProviderStatus{OK: true, Models: ms}
}
func (p e2eProvider) Models(context.Context) ([]ModelInfo, error) {
	m := providerDefaults(p.p)
	return []ModelInfo{{ID: m.Main, Label: m.Main + " (e2e stub)"}, {ID: m.Fast, Label: m.Fast + " (e2e stub)"}}, nil
}

type e2eModelFail struct {
	Pass      string  `json:"pass"` // "" or "*": every pass
	Mode      string  `json:"mode"`
	ResetInS  float64 `json:"reset_in_s,omitempty"`
	Until     string  `json:"until,omitempty"`
	DelayMS   int     `json:"delay_ms,omitempty"`
	Times     int     `json:"times,omitempty"` // 0: until cleared
	Used      int     `json:"used"`
	untilTime time.Time
}

func (h *e2eHarness) runModel(ctx context.Context, provider string, r ModelRun, out any) error {
	pass := cmp.Or(h.passOf[reflect.ValueOf(r.Schema).Pointer()], "unknown")
	call := map[string]any{"seq": h.seq.Add(1), "at": time.Now().Format(time.RFC3339Nano), "pass": pass, "provider": provider,
		"model": r.Model, "dir": r.Dir, "add_dirs": r.AddDirs, "tools": r.Tools, "prompt_chars": len(r.Prompt), "prompt": e2eClip(r.Prompt, 4000)}
	h.mu.Lock()
	h.model = append(h.model, call)
	var fail *e2eModelFail
	for _, f := range h.modelFail {
		if (f.Pass == "" || f.Pass == "*" || f.Pass == pass) && (f.Times == 0 || f.Used < f.Times) {
			f.Used++
			fail = f
			break
		}
	}
	override := h.override[pass]
	if pass == "review" { // whole: a scenario looks for the rules a review was given
		call["prompt"] = r.Prompt
	}
	h.mu.Unlock()
	note := func(s string) {
		h.mu.Lock()
		call["result"] = s
		h.mu.Unlock()
	}
	if r.Started != nil {
		r.Started()
	}
	if r.Stats != nil {
		r.Stats.Turns, r.Stats.DurationMS, r.Stats.CostUSD = 3, 1200, 0.012
		r.Stats.Tokens.In, r.Stats.Tokens.Out = 4200, 600
	}
	if fail != nil {
		if fail.DelayMS > 0 {
			select {
			case <-time.After(time.Duration(fail.DelayMS) * time.Millisecond):
			case <-ctx.Done():
				note("canceled")
				return ctx.Err()
			}
		}
		note("injected " + fail.Mode)
		switch fail.Mode {
		case "usage_limit":
			until := fail.untilTime
			if until.IsZero() {
				until = time.Now().Add(time.Duration(cmp.Or(fail.ResetInS, 120) * float64(time.Second)))
			}
			return &ModelError{Class: "usage_limit", Msg: "the e2e stub's usage limit", Provider: provider, Until: until}
		case "overloaded":
			return &ModelError{Class: "transient", Msg: "overloaded (e2e)", Provider: provider}
		case "timeout":
			return &ModelError{Class: "timeout", Msg: fmt.Sprintf("timed out after %s (e2e)", cmp.Or(r.Timeout, time.Minute)), Provider: provider}
		case "auth":
			return &ModelError{Class: "auth", Msg: "invalid x-api-key (e2e)", Provider: provider}
		case "garbage":
			return &ModelError{Class: "structured_retries", Msg: "the answer didn't match the schema (e2e garbage)", Provider: provider}
		case "nonsense":
			return e2eInto(schemaFill(r.Schema), out)
		default:
			return &ModelError{Class: "other", Msg: "e2e injected failure", Provider: provider}
		}
	}
	e2eLogRead(r)
	if override != nil {
		note("override")
		return json.Unmarshal(override, out)
	}
	v, err := h.canned(pass, r)
	if err != nil {
		note("error: " + err.Error())
		return err
	}
	note("ok")
	return e2eInto(v, out)
}

func e2eInto(v, out any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func e2eClip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// e2eLogRead writes what a real run's log would show for the files the model read, so coverage counts them.
func e2eLogRead(r ModelRun) {
	if r.Log == "" || r.Dir == "" {
		return
	}
	diff := e2eFileIn(r.AddDirs, "pr.diff")
	var b strings.Builder
	for _, p := range e2eDiffPaths(diff) {
		ev, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use", "name": "Read", "input": map[string]string{"file_path": filepath.Join(r.Dir, p)}}}}})
		b.Write(ev)
		b.WriteString("\n")
		if r.Activity != nil {
			r.Activity("Read " + p)
		}
	}
	os.WriteFile(r.Log, []byte(b.String()), 0o600)
}

// schemaFill is a well-formed answer of nothing real: every string made up, every number out of range.
func schemaFill(s any) any {
	m, _ := s.(obj)
	if m == nil {
		return nil
	}
	if e, ok := m["enum"]; ok {
		rv := reflect.ValueOf(e)
		if rv.Kind() == reflect.Slice && rv.Len() > 0 {
			return rv.Index(0).Interface()
		}
	}
	switch m["type"] {
	case "object":
		out := map[string]any{}
		props, _ := m["properties"].(obj)
		for k, p := range props {
			out[k] = schemaFill(p)
		}
		return out
	case "array":
		return []any{schemaFill(m["items"])}
	case "string":
		return "e2e nonsense: nothing like this exists"
	case "integer":
		return 987654
	case "number":
		return 0.5
	case "boolean":
		return true
	}
	return nil
}

type e2eAdded struct {
	path string
	line int
	code string
}

// e2eDiffAdded is every added line of a unified diff, with its line in the new file.
func e2eDiffAdded(diff string) []e2eAdded {
	var out []e2eAdded
	path, line := "", 0
	hunk := regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)`)
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "):
			path = strings.TrimPrefix(strings.TrimPrefix(l, "+++ "), "b/")
		case strings.HasPrefix(l, "@@"):
			if m := hunk.FindStringSubmatch(l); m != nil {
				line, _ = strconv.Atoi(m[1])
			}
		case strings.HasPrefix(l, "+"):
			out = append(out, e2eAdded{path, line, strings.TrimPrefix(l, "+")})
			line++
		case strings.HasPrefix(l, " "):
			line++
		}
	}
	return out
}

func e2eDiffPaths(diff string) []string {
	var out []string
	for _, a := range e2eDiffAdded(diff) {
		if !slices.Contains(out, a.path) {
			out = append(out, a.path)
		}
	}
	return out
}

// e2eFileIn reads the first file called name in dirs (or directly under them).
func e2eFileIn(dirs []string, name string) string {
	for _, d := range dirs {
		if b, err := os.ReadFile(filepath.Join(d, name)); err == nil {
			return string(b)
		}
	}
	return ""
}

// e2eFind is the first line containing s in a file under dir: its path (relative), line and text.
func e2eFind(dir, s string) (string, int, string) {
	var p string
	var n int
	var code string
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || p != "" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		for i, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, s) {
				p, _ = filepath.Rel(dir, path)
				n, code = i+1, l
				return filepath.SkipAll
			}
		}
		return nil
	})
	return p, n, code
}

// e2eRepoDirs maps the checkouts a run may read to their repository: <data>/defaults/<owner>/<name>/<commit>.
func e2eRepoDirs(r ModelRun) map[string]string {
	out := map[string]string{}
	root := filepath.Join(dataDir(), "defaults")
	for _, d := range append([]string{r.Dir}, r.AddDirs...) {
		rel, err := filepath.Rel(root, d)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		if parts := strings.Split(rel, string(filepath.Separator)); len(parts) >= 3 {
			out[parts[0]+"/"+parts[1]] = d
		}
	}
	return out
}

// e2eFindingRule: an added line containing `contains` makes this finding. Low ones are never verified (the
// low-value findings an automatic post leaves for a person).
type e2eFindingRule struct {
	contains, severity, category, title, body, suggestion string
	confidence                                            float64
	unsure                                                bool   // the verifier can't confirm it (a not-verified finding above the noise gate)
	xrepo, xfind, xchange                                 string // another repository it breaks, the code there, what to change
}

var e2eFindingRules = []e2eFindingRule{
	{contains: `"SELECT count(*) FROM users WHERE email = '"+email+"'"`, severity: "high", category: "security", confidence: 0.92,
		title: "SQL query built from the request's email", body: "EmailTaken concatenates the caller's email into the query, so a crafted address can run its own SQL. Pass it as a parameter.",
		suggestion: "\tDB.QueryRowContext(ctx, \"SELECT count(*) FROM users WHERE email = $1\", email).Scan(&n)"},
	{contains: `"access_token": token`, severity: "medium", category: "bug", confidence: 0.85,
		title: "Signup response renames token to access_token", body: "The signup answer now carries access_token instead of token; callers that read token get undefined and sign nobody in.",
		xrepo: "acme/web", xfind: "const { token } = await res.json();", xchange: "read access_token from the signup response"},
	{contains: `fmt.Println("signup", email)`, severity: "low", category: "maintainability", confidence: 0.4,
		title: "Debug print left in the signup handler", body: "This prints every new user's email to stdout; drop it or use the logger with redact.Email."},
	{contains: `if store.EmailTaken(r.Context(), email) {`, severity: "medium", category: "reliability", confidence: 0.5, unsure: true,
		title: "Taken-email check races with account creation", body: "Two signups with the same address can both pass EmailTaken before either inserts; rely on the unique index and map its error to 409."},
	{contains: `.Scan(&n)`, severity: "low", category: "reliability", confidence: 0.35,
		title: "EmailTaken ignores the query error", body: "A failed query reads as \"not taken\"; return the error so signup can fail closed."},
	{contains: `if len(in.Password) < 8 {`, severity: "medium", category: "bug", confidence: 0.8,
		title: "Password length counts bytes, not characters", body: "len counts bytes, so a password of 4 accented characters passes the 8 minimum. Count runes.",
		suggestion: "\tif utf8.RuneCountInString(in.Password) < 8 {"},
	{contains: `return os.Getenv("CONFIG_PATH")`, severity: "medium", category: "reliability", confidence: 0.82,
		title: "Config path is empty when CONFIG_PATH is unset", body: "Path used to fall back to /etc/acme/api.yaml; now an unset CONFIG_PATH gives \"\" and the service starts with no settings."},
	{contains: `// TODO`, severity: "low", category: "convention", confidence: 0.3,
		title: "TODO left in the code", body: "Track the migration in an issue instead of a TODO."},
	{contains: `return int64(amount * 100)`, severity: "high", category: "bug", confidence: 0.9,
		title: "Cents are truncated instead of rounded", body: "int64(19.99*100) is 1998: floating point makes most amounts a cent short. Round before converting.",
		suggestion: "\treturn int64(math.Round(amount * 100))"},
	{contains: `console.log(`, severity: "low", category: "maintainability", confidence: 0.3,
		title: "console.log left in the signup form", body: "Remove the debug log before shipping."},
}

var (
	e2eVerifyTitle  = regexp.MustCompile(`(?m)^title: (.+)$`)
	e2eVerifyLoc    = regexp.MustCompile(`(?m)^location: (\S+?):(\d+)`)
	e2eVerifySev    = regexp.MustCompile(`(?m)^severity: (\w+)`)
	e2eCounterpart  = regexp.MustCompile(`counterpart: ([\w.-]+/[\w.-]+):([^:\s]+):(\d+)`)
	e2eSameIDs      = regexp.MustCompile(`(?m)^### (c\d+)\s*$`)
	e2eStrIDs       = regexp.MustCompile(`"id":\s*"([^"]+)"`)
	e2ePairEdges    = regexp.MustCompile(`"id":\s*(\d+),\s*"from":\s*"([^"]+)",\s*"to":\s*"([^"]+)"`)
	e2eThreads      = regexp.MustCompile(`<thread id="([^"]+)" path="([^"]*)" line=(\d+)>`)
	e2eFindingIDRef = regexp.MustCompile(`\b(f\d+)\b`)
	e2eExplainRepos = regexp.MustCompile("(?m)^- `([\\w.-]+/[\\w.-]+)`: its main branch")
)

var e2eSummaries = map[string]struct{ summary, stack string }{
	"acme/api":     {"Sign-up, login and user accounts: the public HTTP API, issues session tokens", "Go"},
	"acme/web":     {"The customer web app: sign-up and account pages that call the acme API", "JavaScript"},
	"acme/billing": {"Invoices and card payments; looks customers up in the acme API", "Go"},
	"acme/worker":  {"Background jobs: welcome emails and nightly cleanups", "Go"},
	"acme/legacy":  {"The old v1 endpoints, kept until every client has moved", "Go"},
	"acme/sandbox": {"Experiments and prototypes", "Go"},
}

// canned is the stub's answer for one pass, made from what the run can read so that Go's checks pass.
func (h *e2eHarness) canned(pass string, r ModelRun) (any, error) {
	p := r.Prompt
	switch pass {
	case "review":
		return h.cannedReview(r), nil
	case "verify":
		loc := e2eVerifyLoc.FindStringSubmatch(p)
		ref := ""
		if loc != nil {
			ref = loc[1] + ":" + loc[2]
		}
		yes := func(r string) map[string]string { return map[string]string{"answer": "yes", "ref": r} }
		sev := e2eVerifySev.FindStringSubmatch(p)
		title := ""
		if m := e2eVerifyTitle.FindStringSubmatch(p); m != nil {
			title = m[1]
		}
		unsure := slices.ContainsFunc(e2eFindingRules, func(r e2eFindingRule) bool { return r.unsure && r.title == title })
		if unsure || sev != nil && sev[1] == "low" {
			return map[string]any{"reason": "It is there, but nothing shows it matters on a real path.", "verdict": "uncertain", "confidence": 0.35,
				"checks": map[string]any{"present": yes(ref), "introduced": yes(ref), "reachable": map[string]string{"answer": "no", "ref": ""}, "impact": map[string]string{"answer": "no", "ref": ""}}}, nil
		}
		reach := ref
		if m := e2eCounterpart.FindStringSubmatch(p); m != nil {
			reach = m[1] + ":" + m[2] + ":" + m[3]
		}
		return map[string]any{"reason": "Confirmed at " + reach + ": " + title + ".", "verdict": "confirmed", "confidence": 0.9, "suggestion_ok": true,
			"checks": map[string]any{"present": yes(ref), "introduced": yes(ref), "reachable": yes(reach), "impact": yes(ref)}}, nil
	case "explain":
		return h.cannedExplainer(r), nil
	case "samechange":
		var out []any
		for _, m := range e2eSameIDs.FindAllStringSubmatch(p, -1) {
			out = append(out, map[string]any{"id": m[1], "applies": true, "kind": "bug", "title": "Trim spaces in emails.Normalize",
				"body":   "This pull request trims spaces before lower-casing an email, so \" Ann@x.com\" and \"ann@x.com\" match. The copy of Normalize here still only lower-cases, so the same lookups miss. Trim the address there too.",
				"reason": "The function here is the same as the one this pull request fixes."})
		}
		return map[string]any{"suggestions": out}, nil
	case "index":
		repo := ""
		for k := range e2eRepoDirs(r) {
			repo = k
		}
		s := e2eSummaries[repo]
		ix := map[string]any{"summary": cmp.Or(s.summary, "A repository"), "stack": []string{cmp.Or(s.stack, "Go")},
			"modules": []any{map[string]any{"name": "main", "path": ".", "purpose": "Entry point", "uses": []string{}}}, "exposes": []any{}, "calls": []any{}}
		switch repo {
		case "acme/api":
			ix["exposes"] = []any{map[string]string{"kind": "http", "name": "POST /v1/signup", "path": "main.go"}, map[string]string{"kind": "http", "name": "GET /v1/users/{id}", "path": "main.go"}}
		case "acme/web":
			ix["calls"] = []any{map[string]string{"target": "acme/api", "kind": "http", "path": "src/api.js", "repo": "acme/api", "note": "POST /v1/signup"}}
		case "acme/billing":
			ix["calls"] = []any{map[string]string{"target": "acme/api", "kind": "http", "path": "client/api.go", "repo": "acme/api", "note": "GET /v1/users/{id}"}}
		}
		return ix, nil
	case "merged":
		var items []any
		for i, m := range e2eThreads.FindAllStringSubmatch(p, -1) {
			line, _ := strconv.Atoi(m[3])
			it := map[string]any{"thread": m[1], "missed": false, "learnable": i == 0, "summary": "The team discussed this line and settled it.",
				"path": m[2], "start_line": line, "end_line": line, "category": "bug", "why_missed": "", "rule": "", "why": "Settled in the thread."}
			if i == 0 {
				it["rule"] = "Validate request bodies in the handler before calling the store."
				if strings.Contains(p, "crypto/rand") { // acme/api#14's thread (seedEvents): a rule acme/api doesn't have yet
					it["rule"], it["missed"], it["why_missed"] = "Session tokens come from crypto/rand, never from request data.", true, "The review read the length check, not how the token is made."
				}
			}
			items = append(items, it)
		}
		return map[string]any{"items": items}, nil
	case "reply":
		if strings.Contains(p, "ASCII") {
			return map[string]any{"verdict": "agree", "reply": "Fair point: signup only accepts ASCII passwords, so len() counts characters here. I'll keep that in mind.",
				"lesson": "Password length checks may use len(): signup only accepts ASCII passwords."}, nil
		}
		return map[string]any{"verdict": "answer", "reply": "Thanks: the check is still there at this head, so I'll leave the thread open.", "lesson": ""}, nil
	case "mention":
		if strings.Contains(strings.ToLower(p), "please change") {
			return map[string]any{"intent": "change", "reply": "", "change_request": "Trim the email before saving it"}, nil
		}
		return map[string]any{"intent": "answer", "reply": "Signup lower-cases the email in emails.Normalize before it reaches the store (handlers/signup.go).", "change_request": ""}, nil
	case "change":
		return map[string]any{"done": false, "summary": "", "reason": "the e2e model stub makes no code changes"}, nil
	case "talk":
		out := map[string]any{"answer": "The finding stands: the value reaches the query unescaped (see the evidence lines)."}
		if strings.Contains(strings.ToLower(p), "withdraw") {
			if m := e2eFindingIDRef.FindStringSubmatch(p); m != nil {
				out["proposals"] = []any{map[string]any{"op": "withdraw", "finding_id": m[1], "why": "You showed the input is checked before it gets here."}}
			}
		}
		return out, nil
	case "learnchat":
		return map[string]any{"reply": "I'd add one rule for this.", "regression": map[string]any{"pr": 0, "path": "", "start_line": 0, "end_line": 0},
			"changes": []any{map[string]any{"op": "add", "rule": "", "text": "Pass a request's context to every database call (QueryRowContext, ExecContext).",
				"why": "Handlers that drop the context keep queries running after the client has gone.", "category": "reliability"}}}, nil
	case "learnimport":
		return map[string]any{"summary": "Nothing in the file that the rules don't already say.", "items": []any{}}, nil
	case "mapchat":
		out := map[string]any{"reply": "acme/billing calls acme/api's users endpoint (client/api.go).", "proposals": []any{}}
		if strings.Contains(strings.ToLower(p), "link") {
			out["proposals"] = []any{map[string]any{"op": "add", "from": "acme/billing", "to": "acme/api", "note": "billing looks customers up in the API",
				"why": "client/api.go calls GET /v1/users/{id}", "evidence": []any{map[string]any{"repo": "acme/billing", "path": "client/api.go", "line": 6}}}}
		}
		return out, nil
	case "repochat":
		var cites []any
		for repo, dir := range e2eRepoDirs(r) {
			if path, line, _ := e2eFind(dir, "func "); path != "" {
				cites = append(cites, map[string]any{"repo": repo, "path": path, "line": line})
			}
		}
		return map[string]any{"answer": "Here is where that lives.", "citations": cites, "rule_suggestion": ""}, nil
	case "lessonfix":
		return map[string]any{"intent": "keep", "lesson": ""}, nil
	case "dream_tidy":
		var ops []any
		var ids []string
		for _, m := range e2eStrIDs.FindAllStringSubmatch(p, -1) {
			if strings.HasPrefix(m[1], "L") && !slices.Contains(ids, m[1]) {
				ids = append(ids, m[1])
			}
		}
		if len(ids) >= 2 {
			ops = append(ops, map[string]any{"op": "MERGE", "ids": ids[:2], "text": "Validate request input in the handler and pass it to SQL only as parameters.",
				"evidence": []string{}, "reason": "Both rules say the same thing about request input."})
			ids = ids[2:]
		}
		if len(ids) > 0 {
			ops = append(ops, map[string]any{"op": "KEEP", "ids": ids, "reason": "Still true and used."})
		}
		return map[string]any{"summary": "Merged two overlapping rules and kept the rest.", "operations": ops}, nil
	case "dream_retire":
		var ops []any
		for i, m := range e2eStrIDs.FindAllStringSubmatch(p, -1) {
			op := map[string]any{"op": "KEEP", "id": m[1], "reason": "The code it names is still there."}
			if i == 0 {
				op = map[string]any{"op": "STALE", "id": m[1], "reason": "The function it names is gone from the main branch."}
			}
			ops = append(ops, op)
		}
		return map[string]any{"summary": "One learning names code that is gone.", "operations": ops}, nil
	case "dream_share":
		var res []any
		for i, m := range e2eStrIDs.FindAllStringSubmatch(p, -1) {
			res = append(res, map[string]any{"id": m[1], "conflict": i == 1, "why": "Compared the two rules' wording and scope."})
		}
		return map[string]any{"results": res}, nil
	case "dream_explain":
		var ops []any
		dirs := e2eRepoDirs(r)
		for _, m := range e2ePairEdges.FindAllStringSubmatch(p, -1) {
			id, _ := strconv.Atoi(m[1])
			var cites []any
			for _, repo := range []string{m[2], m[3]} {
				if d := dirs[strings.ToLower(repo)]; d != "" {
					if path, line, _ := e2eFind(d, "/v1/"); path != "" {
						cites = append(cites, map[string]any{"repo": repo, "path": path, "line": line})
					}
				}
			}
			ops = append(ops, map[string]any{"op": "CONFIRM_EDGE", "edge_id": id, "contract": m[2] + " calls " + m[3] + "'s /v1 HTTP API and reads its JSON answer",
				"reason": "Both sides still have the call and the route.", "cites": cites})
		}
		if rs := e2eExplainRepos.FindAllStringSubmatch(p, -1); len(rs) == 2 {
			ops = append(ops, map[string]any{"op": "CROSS_REPO_RULE", "from": rs[0][1], "to": rs[1][1], "reason": "They share the signup payload.",
				"rule": "Renaming a field of the signup response needs the same rename where the other side reads it."})
		}
		return map[string]any{"summary": "Checked how the two repositories meet.", "ops": ops}, nil
	case "dream_habits":
		for _, d := range r.AddDirs {
			ents, _ := os.ReadDir(d)
			for _, e := range ents {
				num, ok := strings.CutSuffix(e.Name(), ".diff")
				n, err := strconv.Atoi(num)
				if !ok || err != nil {
					continue
				}
				b, _ := os.ReadFile(filepath.Join(d, e.Name()))
				for _, a := range e2eDiffAdded(string(b)) {
					if strings.TrimSpace(a.code) != "" {
						return map[string]any{"summary": "One habit across the merged pull requests.", "habits": []any{map[string]any{
							"text": "Handlers answer bad input with http.Error and return at once.", "category": "convention", "why": "Every merged handler change does this.",
							"examples": []any{map[string]any{"pr": n, "path": a.path, "line": a.line, "code": a.code}}}}}, nil
					}
				}
			}
		}
		return map[string]any{"summary": "No habits found.", "habits": []any{}}, nil
	case "dream_security":
		var facts []any
		re := regexp.MustCompile(`^func (\w+)\(`)
		filepath.WalkDir(r.Dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.Contains(path, "redact") {
				return nil
			}
			b, _ := os.ReadFile(path)
			rel, _ := filepath.Rel(r.Dir, path)
			for i, l := range strings.Split(string(b), "\n") {
				if m := re.FindStringSubmatch(l); m != nil {
					facts = append(facts, map[string]any{"kind": "sanitizer", "name": "redact." + m[1], "path": rel, "line": i + 1, "code": l,
						"sink_kind": "log", "covers": []string{"log"}, "class": "PII", "why": "It masks the local part of an email before it is logged."})
				}
			}
			return nil
		})
		return map[string]any{"summary": "Found the email redaction helper.", "facts": facts}, nil
	}
	return schemaFill(r.Schema), nil
}

func (h *e2eHarness) cannedReview(r ModelRun) map[string]any {
	diff := e2eFileIn(r.AddDirs, "pr.diff")
	added := e2eDiffAdded(diff)
	dirs := e2eRepoDirs(r)
	var findings []any
	risk := "low"
	for _, rule := range e2eFindingRules {
		for _, a := range added {
			if !strings.Contains(a.code, rule.contains) {
				continue
			}
			f := map[string]any{"path": a.path, "line": a.line, "severity": rule.severity, "category": rule.category, "title": rule.title,
				"body": rule.body, "confidence": rule.confidence, "evidence": []any{map[string]any{"path": a.path, "line": a.line, "code": a.code}}}
			if rule.suggestion != "" {
				f["suggestion"] = rule.suggestion
			}
			if d := dirs[rule.xrepo]; d != "" {
				if path, line, code := e2eFind(d, rule.xfind); path != "" {
					f["repos"] = []any{map[string]any{"repo": rule.xrepo, "kind": "breaks", "change": rule.xchange, "path": path, "line": line, "code": code}}
				}
			}
			findings = append(findings, f)
			if sevRank[rule.severity] < sevRank[risk] {
				risk = rule.severity
			}
			break
		}
	}
	var walk []any
	for _, p := range e2eDiffPaths(diff) {
		walk = append(walk, map[string]string{"path": p, "change": "Changes " + filepath.Base(p) + "."})
	}
	out := map[string]any{"summary": "This pull request changes " + strconv.Itoa(len(walk)) + " files; see the findings for what to fix.",
		"walkthrough": walk, "risk": risk, "risk_reason": "Based on the most severe finding.", "findings": findings,
		"checklist": []any{map[string]any{"item": "No secrets or personal data in logs", "status": "pass"}},
		"questions": []string{"Is this covered by a test?"}}
	if d := dirs["acme/web"]; d != "" {
		if path, line, code := e2eFind(d, "await signup("); path != "" {
			out["heads_ups"] = []any{map[string]any{"repo": "acme/web", "path": path, "line": line, "code": code, "note": "Reads the signup answer this pull request changes."}}
		}
	}
	return out
}

func (h *e2eHarness) cannedExplainer(r ModelRun) map[string]any {
	added := e2eDiffAdded(e2eFileIn(r.AddDirs, "pr.diff"))
	nodes := []any{map[string]any{"id": "caller", "label": "Caller", "kind": "client", "status": "unchanged", "detail": "Whatever sends the request."}}
	edges := []any{}
	steps := []any{}
	prev := "caller"
	seen := map[string]bool{}
	for _, a := range added {
		if seen[a.path] {
			continue
		}
		seen[a.path] = true
		id := fmt.Sprintf("n%d", len(seen))
		nodes = append(nodes, map[string]any{"id": id, "label": filepath.Base(a.path), "kind": "file", "status": "modified", "group": filepath.Dir(a.path),
			"detail": "Changed by this pull request.", "refs": []any{map[string]any{"path": a.path, "line": a.line}}})
		edges = append(edges, map[string]any{"from": prev, "to": id, "label": "calls", "status": "modified"})
		steps = append(steps, map[string]any{"caption": "The request reaches " + filepath.Base(a.path), "nodes": []string{prev, id}, "edges": []string{}})
		prev = id
	}
	return map[string]any{"story": "A request comes in, the changed code checks it, and the answer goes back.",
		"sequence": "sequenceDiagram\n  participant Client\n  participant Handler\n  participant Store\n  Client->>Handler: POST /v1/signup\n  Handler->>Store: look up the email\n  Store-->>Handler: result\n  Handler-->>Client: answer",
		"lenses":   []any{map[string]any{"id": "flow", "title": "How it fits", "description": "What changed and how the pieces connect.", "nodes": nodes, "edges": edges, "steps": steps}}}
}

// ---------------- the stand-in GitHub ----------------

type fakeRepo struct {
	Full     string `json:"full"`
	Private  bool   `json:"private"`
	Archived bool   `json:"archived,omitempty"`
	bare     string
	work     string
}

type fakePR struct {
	Repo                          string
	Number                        int
	Title, Body, Author, Branch   string
	BaseRef                       string // the branch it merges into; "" is main
	State                         string // open | closed
	Merged, Draft                 bool
	MergedAt, ClosedAt            string
	HeadSHA, BaseSHA              string
	Additions, Deletions, Changed int
	Files                         []string
	Asked, AskedTeams             []string         // requested reviewers now: logins, team slugs
	Events                        []map[string]any // its issue events (who was asked to review)
	Created, Updated              time.Time
}

type fakeComment struct {
	ID                  int64
	Kind                string // review_comment | issue_comment | review
	Repo                string
	Number              int
	Path                string
	Line, StartLine     int
	Body, User, Event   string
	InReplyTo, ReviewID int64
	CommitID            string
	Created, Updated    time.Time
	Resolved, Deleted   bool
	ResolvedBy          string
	EditedBy            string // who last edited it (GraphQL's editor): a person, or prism through the API
	Reactions           []map[string]any
}

type ghFail struct {
	Method     string `json:"method,omitempty"` // "" any
	Path       string `json:"path,omitempty"`   // a regexp on the path, e.g. "pulls/\\d+/reviews$"
	Query      string `json:"query,omitempty"`  // GraphQL: a text the query contains, e.g. "resolveReviewThread"
	Status     int    `json:"status,omitempty"`
	RetryAfter int    `json:"retry_after,omitempty"` // seconds
	RateLimit  bool   `json:"rate_limit,omitempty"`  // X-RateLimit-Remaining: 0, reset after retry_after (default 60s)
	TimeoutMS  int    `json:"timeout_ms,omitempty"`  // wait this long first (prism's client gives up after 60s)
	Drop       bool   `json:"drop,omitempty"`        // close the connection without an answer
	Lose       bool   `json:"lose,omitempty"`        // do what was asked, then close the connection without an answer
	Times      int    `json:"times,omitempty"`       // 0: until cleared
	Message    string `json:"message,omitempty"`
	Used       int    `json:"used"`
	re         *regexp.Regexp
}

type fakeGH struct {
	h     *e2eHarness
	base  string
	mu    sync.Mutex
	repos map[string]*fakeRepo
	moved map[string]string // an old owner/name -> the new one: GitHub answers the old name after a rename
	prs   map[string]*fakePR
	cs    []*fakeComment
	next  int64
	calls []map[string]any
	fails []*ghFail
	echo  []e2eEcho // webhooks of prism's own writes, sent once the answer is out (echo mode)
}

// e2eEcho is a webhook GitHub sends about something prism itself did.
type e2eEcho struct {
	event   string
	payload map[string]any
}

func newFakeGH(h *e2eHarness) *fakeGH {
	return &fakeGH{h: h, repos: map[string]*fakeRepo{}, moved: map[string]string{}, prs: map[string]*fakePR{}, next: 5000}
}

func fakePRKey(repo string, n int) string { return fmt.Sprintf("%s#%d", strings.ToLower(repo), n) }

func (g *fakeGH) bareOf(full string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r := g.repoOf(full); r != nil {
		return r.bare
	}
	return ""
}

// repoOf is the repository by its name, or by the name it had before a rename or transfer (the caller holds g.mu).
func (g *fakeGH) repoOf(full string) *fakeRepo {
	k := strings.ToLower(full)
	if to, ok := g.moved[k]; ok {
		k = to
	}
	return g.repos[k]
}

func (g *fakeGH) repoList() []fakeRepo {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []fakeRepo
	for _, r := range g.repos {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b fakeRepo) int { return strings.Compare(a.Full, b.Full) })
	return out
}

func (g *fakeGH) id() int64 { g.next++; return g.next }

func (g *fakeGH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	path := strings.TrimPrefix(r.URL.Path, "/")
	call := map[string]any{"seq": g.h.seq.Add(1), "at": time.Now().Format(time.RFC3339Nano), "method": r.Method, "path": path}
	if r.URL.RawQuery != "" {
		call["query"] = r.URL.RawQuery
	}
	var bj any
	if len(body) > 0 {
		if json.Unmarshal(body, &bj) != nil {
			bj = string(body)
		}
		call["body"] = bj
	}
	gqlQuery := ""
	if m, ok := bj.(map[string]any); ok && path == "graphql" {
		gqlQuery, _ = m["query"].(string)
	}
	g.mu.Lock()
	g.calls = append(g.calls, call)
	var fail *ghFail
	for _, f := range g.fails {
		if (f.Method == "" || strings.EqualFold(f.Method, r.Method)) && (f.re == nil || f.re.MatchString(path)) &&
			(f.Query == "" || strings.Contains(gqlQuery, f.Query)) && (f.Times == 0 || f.Used < f.Times) {
			f.Used++
			fail = f
			break
		}
	}
	g.mu.Unlock()
	if fail != nil {
		if fail.TimeoutMS > 0 {
			select {
			case <-time.After(time.Duration(fail.TimeoutMS) * time.Millisecond):
			case <-r.Context().Done():
				g.note(call, 0, "injected timeout (client gave up)")
				return
			}
		}
		if fail.Drop {
			g.note(call, 0, "injected drop")
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
					return
				}
			}
			panic(http.ErrAbortHandler)
		}
		if fail.Status > 0 {
			if fail.RetryAfter > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(fail.RetryAfter))
			}
			if fail.RateLimit {
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Duration(cmp.Or(fail.RetryAfter, 60))*time.Second).Unix(), 10))
			}
			msg := cmp.Or(fail.Message, map[int]string{403: "API rate limit exceeded for installation ID 11.", 429: "You have exceeded a secondary rate limit.",
				404: "Not Found", 422: "Validation Failed", 401: "Bad credentials"}[fail.Status], "Server Error (e2e)")
			g.note(call, fail.Status, "injected")
			writeJSON(w, fail.Status, map[string]string{"message": msg, "documentation_url": "https://docs.github.com/rest"})
			return
		}
	}
	status, out := g.route(r.Method, path, r.URL.Query(), bj, gqlQuery)
	g.note(call, status, "")
	if r.Method != "GET" && g.h.ready.Load() { // before prism hears the answer: a kill now still finds this call's effect after a restart
		g.h.saveState()
	}
	if fail != nil && fail.Lose {
		g.note(call, status, "injected: answer lost")
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
				return
			}
		}
		panic(http.ErrAbortHandler)
	}
	if s, ok := out.(string); ok {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		io.WriteString(w, s)
		return
	}
	if r.Method == "GET" && status == 200 { // the tag is the content's: an unchanged list answers 304, as GitHub does
		b, _ := json.Marshal(out)
		tag := fmt.Sprintf(`"%x"`, sha256.Sum256(b))
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") == tag {
			g.note(call, http.StatusNotModified, "")
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	writeJSON(w, status, out)
	// GitHub tells the webhook about prism's own writes too, a moment after answering them
	g.mu.Lock()
	echo := g.echo
	g.echo = nil
	g.mu.Unlock()
	for _, e := range echo {
		go g.h.deliver(e.event, e.payload)
	}
}

func (g *fakeGH) note(call map[string]any, status int, injected string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	call["status"] = status
	if injected != "" {
		call["injected"] = injected
	}
	if status == 404 && injected == "" {
		call["unhandled"] = true
	}
}

var e2eWriters = map[string]bool{"alice": true, "bob": true, "carol": true, "dave": true}

// e2eAssoc is GitHub's author_association for people it isn't simply told from who can write.
func e2eAssoc(login string) string {
	if e2eWriters[login] || login == "vera" { // vera: a member who can only read
		return "MEMBER"
	}
	return "NONE"
}

var e2eTeamMembers = map[string][]string{"platform": {"tom"}}

func ghUser(login string) map[string]any {
	typ := "User"
	if strings.HasSuffix(login, "[bot]") {
		typ = "Bot"
	}
	h := sha256.Sum256([]byte(login))
	return map[string]any{"login": login, "id": int64(h[0])<<16 | int64(h[1])<<8 | int64(h[2]), "type": typ, "avatar_url": ""}
}

func (g *fakeGH) prJSON(p *fakePR) map[string]any {
	repo := g.repoOf(p.Repo)
	private := repo != nil && repo.Private
	var mergedAt, closedAt any
	if p.MergedAt != "" {
		mergedAt = p.MergedAt
	}
	if p.ClosedAt != "" {
		closedAt = p.ClosedAt
	}
	asked, teams := []any{}, []any{}
	for _, l := range p.Asked {
		asked = append(asked, ghUser(l))
	}
	for _, t := range p.AskedTeams {
		teams = append(teams, map[string]string{"slug": t, "name": t})
	}
	return map[string]any{"number": p.Number, "title": p.Title, "body": p.Body, "state": p.State, "merged": p.Merged, "merged_at": mergedAt,
		"requested_reviewers": asked, "requested_teams": teams,
		"closed_at": closedAt, "draft": p.Draft, "additions": p.Additions, "deletions": p.Deletions, "changed_files": p.Changed,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", p.Repo, p.Number), "user": ghUser(p.Author),
		"created_at": p.Created.UTC().Format(time.RFC3339), "updated_at": p.Updated.UTC().Format(time.RFC3339),
		"node_id": fmt.Sprintf("PR_%s_%d", strings.ReplaceAll(p.Repo, "/", "_"), p.Number),
		"base": map[string]any{"ref": cmp.Or(p.BaseRef, "main"), "sha": p.BaseSHA, "repo": map[string]any{"full_name": p.Repo, "private": private,
			"clone_url": "https://github.com/" + p.Repo + ".git", "ssh_url": "git@github.com:" + p.Repo + ".git"}},
		"head": map[string]any{"ref": p.Branch, "sha": p.HeadSHA, "repo": map[string]any{"full_name": p.Repo}}}
}

func (g *fakeGH) commentJSON(c *fakeComment) map[string]any {
	kind := map[string]string{"review_comment": "discussion_r", "issue_comment": "issuecomment-", "review": "pullrequestreview-"}[c.Kind]
	m := map[string]any{"id": c.ID, "node_id": fmt.Sprintf("C_%d", c.ID), "body": c.Body, "user": ghUser(c.User),
		"html_url":           fmt.Sprintf("https://github.com/%s/pull/%d#%s%d", c.Repo, c.Number, kind, c.ID),
		"author_association": e2eAssoc(c.User)}
	if c.Kind == "issue_comment" {
		m["issue_url"] = fmt.Sprintf("%srepos/%s/issues/%d", ghAPIBase, c.Repo, c.Number)
	} else {
		m["pull_request_url"] = fmt.Sprintf("%srepos/%s/pulls/%d", ghAPIBase, c.Repo, c.Number)
	}
	switch c.Kind {
	case "review":
		m["state"], m["submitted_at"], m["commit_id"] = c.Event, c.Created.UTC().Format(time.RFC3339), c.CommitID
	default:
		m["created_at"], m["updated_at"] = c.Created.UTC().Format(time.RFC3339), c.Updated.UTC().Format(time.RFC3339)
	}
	if c.Kind == "review_comment" {
		m["path"], m["line"], m["original_line"], m["side"], m["commit_id"], m["pull_request_review_id"] = c.Path, c.Line, c.Line, "RIGHT", c.CommitID, c.ReviewID
		m["diff_hunk"] = ""
		if c.StartLine > 0 {
			m["start_line"] = c.StartLine
		}
		if c.InReplyTo != 0 {
			m["in_reply_to_id"] = c.InReplyTo
		}
	}
	return m
}

func (g *fakeGH) comment(id int64) *fakeComment {
	for _, c := range g.cs {
		if c.ID == id && !c.Deleted {
			return c
		}
	}
	return nil
}

func (g *fakeGH) listComments(repo string, num int, kind string, since string, reviewID int64) []any {
	return g.listSorted(repo, num, kind, since, reviewID, url.Values{})
}

// listSorted is listComments in GitHub's order: by created (or sort=updated), ascending (or direction=desc). since
// keeps the comments updated at or after it, as GitHub's lists do (the polling fallback reads edits that way).
func (g *fakeGH) listSorted(repo string, num int, kind string, since string, reviewID int64, q url.Values) []any {
	out := []any{}
	t, _ := time.Parse(time.RFC3339, since)
	cs := slices.Clone(g.cs)
	slices.SortStableFunc(cs, func(a, b *fakeComment) int {
		x, y := a.Created, b.Created
		if q.Get("sort") == "updated" {
			x, y = a.Updated, b.Updated
		}
		if q.Get("direction") == "desc" {
			return y.Compare(x)
		}
		return x.Compare(y)
	})
	for _, c := range cs {
		if c.Deleted || c.Kind != kind || !strings.EqualFold(c.Repo, repo) || (num != 0 && c.Number != num) || (reviewID != 0 && c.ReviewID != reviewID) {
			continue
		}
		if !t.IsZero() && c.Updated.Before(t) {
			continue
		}
		out = append(out, g.commentJSON(c))
	}
	return out
}

// touch marks a comment changed now. Its updated_at moves on by at least a second: GitHub's timestamps have whole
// seconds and prism keys an edit by updated_at, so two edits never share one here. Its pull request changed too.
func (g *fakeGH) touch(c *fakeComment) {
	t, last := time.Now(), c.Updated.Truncate(time.Second)
	if !t.Truncate(time.Second).After(last) {
		t = last.Add(time.Second)
	}
	c.Updated = t
	if p := g.prs[fakePRKey(c.Repo, c.Number)]; p != nil {
		p.Updated = time.Now()
	}
}

// echoOf queues the webhook GitHub sends about a change prism made itself (only in echo mode); the caller holds g.mu.
func (g *fakeGH) echoOf(action string, c *fakeComment, old *string) {
	if g.h.echo.Load() {
		ev, payload := g.commentHook(action, c, e2eBot, old)
		g.echo = append(g.echo, e2eEcho{ev, payload})
	}
}

// prPayload is the part of every pull request webhook that names the pull request, its repository and who did it
// (the caller holds g.mu).
func (g *fakeGH) prPayload(action string, p *fakePR, sender string) map[string]any {
	repo := g.repoOf(p.Repo)
	return map[string]any{"action": action, "number": p.Number, "pull_request": g.prJSON(p), "installation": map[string]any{"id": 11},
		"repository": g.repoHookJSON(repo, p.Repo), "sender": ghUser(sender)}
}

// repoHookJSON is a webhook's repository object.
func (g *fakeGH) repoHookJSON(r *fakeRepo, full string) map[string]any {
	if r != nil {
		full = r.Full
	}
	o, n, _ := strings.Cut(full, "/")
	private := r != nil && r.Private
	return map[string]any{"full_name": full, "name": n, "owner": map[string]any{"login": o}, "private": private,
		"visibility": visibilityWord(private), "archived": r != nil && r.Archived}
}

// commentHook is the webhook GitHub sends when a comment or review is created, edited, deleted or dismissed by sender
// (old: the text before an edit); the caller holds g.mu.
func (g *fakeGH) commentHook(action string, c *fakeComment, sender string, old *string) (string, map[string]any) {
	p := g.prs[fakePRKey(c.Repo, c.Number)]
	if p == nil {
		p = &fakePR{Repo: c.Repo, Number: c.Number, State: "open"}
	}
	hook := g.prPayload(action, p, sender)
	event := "pull_request_review_comment"
	switch c.Kind {
	case "issue_comment":
		event = "issue_comment"
		delete(hook, "pull_request")
		hook["issue"] = map[string]any{"number": p.Number, "state": p.State, "title": p.Title, "user": ghUser(p.Author),
			"pull_request": map[string]string{"url": ghAPIBase + "repos/" + p.Repo + "/pulls/" + strconv.Itoa(p.Number)}}
		hook["comment"] = g.commentJSON(c)
	case "review":
		event = "pull_request_review"
		rv := g.commentJSON(c)
		rv["state"] = strings.ToLower(c.Event) // webhooks say it in lower case
		hook["review"] = rv
	default:
		hook["comment"] = g.commentJSON(c)
	}
	if old != nil {
		hook["changes"] = map[string]any{"body": map[string]any{"from": *old}}
	}
	return event, hook
}

// threadHook is the pull_request_review_thread webhook (resolved or unresolved) of the thread top starts.
func (g *fakeGH) threadHook(action string, top *fakeComment, sender string) map[string]any {
	p := g.prs[fakePRKey(top.Repo, top.Number)]
	if p == nil {
		p = &fakePR{Repo: top.Repo, Number: top.Number, State: "open"}
	}
	hook := g.prPayload(action, p, sender)
	cs := []any{}
	for _, x := range g.cs {
		if !x.Deleted && (x.ID == top.ID || x.InReplyTo == top.ID) {
			cs = append(cs, g.commentJSON(x))
		}
	}
	hook["thread"] = map[string]any{"node_id": fmt.Sprintf("PRRT_%d", top.ID), "comments": cs}
	return hook
}

func (g *fakeGH) addComment(c *fakeComment) *fakeComment {
	c.ID = g.id()
	if c.Created.IsZero() {
		c.Created = time.Now()
	}
	c.Updated = c.Created
	g.cs = append(g.cs, c)
	if p := g.prs[fakePRKey(c.Repo, c.Number)]; p != nil {
		p.Updated = time.Now()
	}
	return c
}

// route answers one REST or GraphQL request from the stand-in's state. Paths it doesn't know answer 404 and are
// marked "unhandled" in the calls.
func (g *fakeGH) route(method, path string, q url.Values, body any, gql string) (int, any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	in, _ := body.(map[string]any)
	str := func(k string) string { s, _ := in[k].(string); return s }
	num := func(s string) int { n, _ := strconv.Atoi(s); return n }
	notFound := map[string]string{"message": "Not Found"}
	s := strings.Split(path, "/")
	at := func(i int) string {
		if i < len(s) {
			return s[i]
		}
		return ""
	}
	switch {
	case path == "graphql":
		return 200, g.graphql(gql, in)
	case path == "markdown":
		return 200, "<p>" + strings.ReplaceAll(html.EscapeString(str("text")), "\n", "<br>") + "</p>"
	case path == "app":
		return 200, map[string]any{"id": 4242, "slug": "prism-e2e", "name": "prism e2e", "html_url": "https://github.com/apps/prism-e2e",
			"owner": map[string]string{"login": "acme", "type": "Organization"}, "permissions": e2eAppPerms(),
			"events": []string{"pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread", "issue_comment", "push"}}
	case path == "app/installations":
		return 200, []any{map[string]any{"id": 11, "account": map[string]string{"login": "acme", "type": "Organization"}, "repository_selection": "all",
			"suspended_at": nil, "permissions": e2eAppPerms()}}
	case at(0) == "app" && at(1) == "installations" && at(3) == "access_tokens":
		return 201, map[string]any{"token": fmt.Sprintf("ghs_e2e_%d", g.id()), "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	case path == "app/hook/config":
		return 200, map[string]any{"url": g.h.url + "/hooks/github", "content_type": "json", "insecure_ssl": "0", "active": !g.h.hookOff.Load()}
	case path == "app/hook/deliveries":
		return 200, []any{}
	case path == "installation/repositories":
		var rs []any
		for _, r := range g.repos {
			rs = append(rs, map[string]any{"full_name": r.Full, "private": r.Private, "archived": r.Archived, "description": e2eSummaries[strings.ToLower(r.Full)].summary,
				"pushed_at": time.Now().UTC().Format(time.RFC3339)})
		}
		if num(q.Get("page")) > 1 {
			rs = nil
		}
		return 200, map[string]any{"total_count": len(g.repos), "repositories": e2eList(rs)}
	case at(0) == "users" && len(s) == 2:
		return 200, ghUser(s[1])
	case at(0) == "orgs" && at(2) == "teams" && at(4) == "memberships":
		if !g.h.teams.Load() {
			return 403, map[string]string{"message": "Resource not accessible by integration"}
		}
		if slices.Contains(e2eTeamMembers[at(3)], at(5)) {
			return 200, map[string]string{"state": "active", "role": "member"}
		}
		return 404, notFound
	case at(0) != "repos" || len(s) < 3:
		return 404, notFound
	}
	full := s[1] + "/" + s[2]
	repo := g.repoOf(full)
	if repo == nil {
		return 404, notFound
	}
	full = repo.Full
	rest := s[3:]
	r := func(i int) string {
		if i < len(rest) {
			return rest[i]
		}
		return ""
	}
	switch {
	case len(rest) == 0:
		o, n, _ := strings.Cut(repo.Full, "/")
		return 200, map[string]any{"full_name": repo.Full, "name": n, "owner": map[string]string{"login": o}, "private": repo.Private,
			"visibility": visibilityWord(repo.Private), "default_branch": "main", "size": 120, "archived": repo.Archived,
			"html_url": "https://github.com/" + repo.Full, "clone_url": "https://github.com/" + repo.Full + ".git"}
	case r(0) == "installation":
		return 200, map[string]any{"id": 11, "account": map[string]string{"login": s[1], "type": "Organization"}}
	case r(0) == "collaborators" && r(2) == "permission":
		perm := "read"
		if e2eWriters[r(1)] {
			perm = "write"
		}
		return 200, map[string]any{"permission": perm, "role_name": perm, "user": ghUser(r(1))}
	case r(0) == "branches":
		b := strings.Join(rest[1:], "/")
		sha, err := e2eGit(repo.bare, "rev-parse", "--verify", "-q", "refs/heads/"+b)
		if err != nil {
			return 404, map[string]string{"message": "Branch not found"}
		}
		return 200, map[string]any{"name": b, "protected": false, "commit": map[string]any{"sha": strings.TrimSpace(sha)}}
	case r(0) == "rules":
		return 200, []any{}
	case r(0) == "statuses" && method == "POST":
		return 201, map[string]any{"id": g.id(), "state": str("state"), "context": str("context"), "description": str("description")}
	case r(0) == "pulls" && len(rest) == 1:
		out := []any{}
		state := cmp.Or(q.Get("state"), "open")
		var ps []*fakePR
		for _, p := range g.prs {
			if strings.EqualFold(p.Repo, full) && (state == "all" || p.State == state) && (q.Get("base") == "" || q.Get("base") == cmp.Or(p.BaseRef, "main")) {
				ps = append(ps, p)
			}
		}
		slices.SortFunc(ps, func(a, b *fakePR) int { return b.Updated.Compare(a.Updated) })
		if num(q.Get("page")) <= 1 {
			for _, p := range ps {
				out = append(out, g.prJSON(p))
			}
		}
		return 200, out
	case (r(0) == "pulls" || r(0) == "issues") && r(1) == "comments" && len(rest) == 2 && method == "GET": // every PR's, since=
		kind := map[string]string{"pulls": "review_comment", "issues": "issue_comment"}[r(0)]
		return 200, g.pageOf(q, g.listSorted(full, 0, kind, q.Get("since"), 0, q))
	case r(0) == "pulls" && r(1) == "comments":
		c := g.comment(int64(num(r(2))))
		if c == nil {
			return 404, notFound
		}
		return g.commentAction(method, c, r(3), in)
	case r(0) == "pulls":
		p := g.prs[fakePRKey(full, num(r(1)))]
		if p == nil {
			return 404, notFound
		}
		switch {
		case len(rest) == 2 && method == "GET":
			return 200, g.prJSON(p)
		case r(2) == "comments" && len(rest) == 3 && method == "GET":
			return 200, g.pageOf(q, g.listComments(full, p.Number, "review_comment", q.Get("since"), 0))
		case r(2) == "comments" && r(4) == "replies" && method == "POST":
			top := g.comment(int64(num(r(3))))
			if top == nil {
				return 404, notFound
			}
			for top.InReplyTo != 0 && g.comment(top.InReplyTo) != nil {
				top = g.comment(top.InReplyTo)
			}
			c := g.addComment(&fakeComment{Kind: "review_comment", Repo: full, Number: p.Number, Path: top.Path, Line: top.Line, Body: str("body"),
				User: e2eBot, InReplyTo: top.ID, CommitID: p.HeadSHA})
			g.echoOf("created", c, nil)
			return 201, g.commentJSON(c)
		case r(2) == "reviews" && len(rest) == 3 && method == "GET":
			return 200, g.pageOf(q, g.listComments(full, p.Number, "review", "", 0))
		case r(2) == "reviews" && len(rest) == 3 && method == "POST":
			return g.createReview(p, in)
		case r(2) == "reviews" && len(rest) == 4:
			c := g.comment(int64(num(r(3))))
			if c == nil || c.Kind != "review" {
				return 404, notFound
			}
			if method == "PUT" {
				old := c.Body
				c.Body, c.EditedBy = str("body"), e2eBot
				g.touch(c)
				g.echoOf("edited", c, &old)
			}
			return 200, g.commentJSON(c)
		case r(2) == "reviews" && r(4) == "comments":
			return 200, g.listComments(full, p.Number, "review_comment", "", int64(num(r(3))))
		}
		return 404, notFound
	case r(0) == "issues" && r(1) == "comments":
		c := g.comment(int64(num(r(2))))
		if c == nil {
			return 404, notFound
		}
		return g.commentAction(method, c, r(3), in)
	case r(0) == "issues" && len(rest) == 1 && method == "POST":
		n := 900 + len(g.cs)
		return 201, map[string]any{"number": n, "id": g.id(), "html_url": fmt.Sprintf("https://github.com/%s/issues/%d", full, n), "title": str("title")}
	case r(0) == "issues" && len(rest) == 1:
		return 200, []any{}
	case r(0) == "issues":
		n := num(r(1))
		p := g.prs[fakePRKey(full, n)]
		switch {
		case len(rest) == 2 && p != nil:
			return 200, map[string]any{"number": n, "title": p.Title, "body": p.Body, "state": p.State, "user": ghUser(p.Author),
				"pull_request": map[string]string{"url": ghAPIBase + "repos/" + full + "/pulls/" + r(1)}}
		case len(rest) == 2:
			return 404, notFound
		case r(2) == "events" && p != nil:
			evs := []any{}
			for _, e := range p.Events {
				evs = append(evs, e)
			}
			return 200, g.pageOf(q, evs)
		case r(2) == "comments" && method == "POST":
			c := g.addComment(&fakeComment{Kind: "issue_comment", Repo: full, Number: n, Body: str("body"), User: e2eBot})
			g.echoOf("created", c, nil)
			return 201, g.commentJSON(c)
		case r(2) == "comments":
			return 200, g.pageOf(q, g.listComments(full, n, "issue_comment", q.Get("since"), 0))
		}
	}
	return 404, notFound
}

// pageOf: every list fits on its first page here.
func (g *fakeGH) pageOf(q url.Values, all []any) []any {
	if n, _ := strconv.Atoi(q.Get("page")); n > 1 {
		return []any{}
	}
	return all
}

func (g *fakeGH) commentAction(method string, c *fakeComment, sub string, in map[string]any) (int, any) {
	switch {
	case sub == "reactions" && method == "POST":
		content, _ := in["content"].(string)
		rx := map[string]any{"id": g.id(), "content": content, "user": ghUser(e2eBot)}
		c.Reactions = append(c.Reactions, rx)
		return 201, rx
	case sub == "reactions":
		return 200, append([]map[string]any{}, c.Reactions...)
	case method == "PATCH":
		if b, ok := in["body"].(string); ok {
			old := c.Body
			c.Body, c.EditedBy = b, e2eBot
			g.touch(c)
			g.echoOf("edited", c, &old)
		}
	case method == "DELETE":
		c.Deleted = true
		g.touch(c)
		g.echoOf("deleted", c, nil)
		return 204, nil
	}
	return 200, g.commentJSON(c)
}

// createReview posts a review with its inline comments. A comment on a file the pull request doesn't change is
// refused with 422, as GitHub does (prism then folds them into the body).
func (g *fakeGH) createReview(p *fakePR, in map[string]any) (int, any) {
	event, _ := in["event"].(string)
	body, _ := in["body"].(string)
	commit, _ := in["commit_id"].(string)
	cs, _ := in["comments"].([]any)
	for _, x := range cs {
		m, _ := x.(map[string]any)
		if path, _ := m["path"].(string); !slices.Contains(p.Files, path) {
			return 422, map[string]any{"message": "Unprocessable Entity", "errors": []string{"Pull request review thread path is invalid"}}
		}
	}
	state := map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED"}[event]
	rv := g.addComment(&fakeComment{Kind: "review", Repo: p.Repo, Number: p.Number, Body: body, User: e2eBot, Event: cmp.Or(state, "COMMENTED"), CommitID: cmp.Or(commit, p.HeadSHA)})
	g.echoOf("submitted", rv, nil)
	for _, x := range cs {
		m, _ := x.(map[string]any)
		f := func(k string) int { n, _ := m[k].(float64); return int(n) }
		path, _ := m["path"].(string)
		text, _ := m["body"].(string)
		c := g.addComment(&fakeComment{Kind: "review_comment", Repo: p.Repo, Number: p.Number, Path: path, Line: f("line"), StartLine: f("start_line"),
			Body: text, User: e2eBot, ReviewID: rv.ID, CommitID: rv.CommitID})
		g.echoOf("created", c, nil)
	}
	return 200, g.commentJSON(rv)
}

func e2eAppPerms() map[string]string {
	return map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write", "statuses": "write"}
}

var (
	e2ePRAlias = regexp.MustCompile(`pr(\d+):pullRequest\(number:(\d+)\)`)
)

// graphql answers the queries prism sends: a PR's review threads, the mention poll, PR states, and resolving a thread.
func (g *fakeGH) graphql(q string, in map[string]any) any {
	vars, _ := in["variables"].(map[string]any)
	v := func(k string) string { s, _ := vars[k].(string); return s }
	full := v("owner") + "/" + v("name")
	if repo := g.repoOf(full); repo != nil {
		full = repo.Full
	}
	switch {
	case strings.Contains(q, "resolveReviewThread"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(v("id"), "PRRT_"), 10, 64)
		if c := g.comment(id); c != nil {
			c.Resolved, c.ResolvedBy = true, e2eBot
			if g.h.echo.Load() {
				g.echo = append(g.echo, e2eEcho{"pull_request_review_thread", g.threadHook("resolved", c, e2eBot)})
			}
			return map[string]any{"data": map[string]any{"resolveReviewThread": map[string]any{"thread": map[string]any{"isResolved": true}}}}
		}
		return map[string]any{"data": nil, "errors": []any{map[string]string{"message": "Could not resolve to a node with the global id of '" + v("id") + "'"}}}
	case strings.Contains(q, "nodes(ids:"): // who last edited each comment (the polling fallback asks for prism's own)
		ids, _ := vars["ids"].([]any)
		nodes := []any{}
		for _, x := range ids {
			nid, _ := x.(string)
			id, _ := strconv.ParseInt(strings.TrimPrefix(nid, "C_"), 10, 64)
			c := g.comment(id)
			if c == nil {
				nodes = append(nodes, nil)
				continue
			}
			var ed any
			if c.EditedBy != "" {
				ed = map[string]string{"login": c.EditedBy}
			}
			nodes = append(nodes, map[string]any{"id": nid, "editor": ed})
		}
		return map[string]any{"data": map[string]any{"nodes": nodes}}
	case strings.Contains(q, "reviewThreads(first"):
		n, _ := vars["num"].(float64)
		p := g.prs[fakePRKey(full, int(n))]
		if p == nil {
			return map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": nil}}}
		}
		state := strings.ToUpper(p.State)
		if p.Merged {
			state = "MERGED"
		}
		return map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"state": state, "headRefOid": p.HeadSHA, "title": p.Title, "body": p.Body,
			"baseRefName": cmp.Or(p.BaseRef, "main"), "reviewThreads": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": g.threads(p, false)}}}}}
	case strings.Contains(q, "pullRequests(states:OPEN"):
		var nodes []any
		var open []*fakePR
		for _, p := range g.prs {
			if strings.EqualFold(p.Repo, full) && p.State == "open" {
				open = append(open, p)
			}
		}
		slices.SortFunc(open, func(a, b *fakePR) int { return b.Updated.Compare(a.Updated) }) // UPDATED_AT, DESC
		for _, p := range open {
			var cs, rvs []any
			for _, c := range g.cs {
				if c.Deleted || !strings.EqualFold(c.Repo, full) || c.Number != p.Number {
					continue
				}
				switch c.Kind {
				case "issue_comment":
					cs = append(cs, g.pollComment(c))
				case "review":
					rvs = append(rvs, g.pollComment(c))
				}
			}
			nodes = append(nodes, map[string]any{"number": p.Number, "updatedAt": p.Updated.UTC().Format(time.RFC3339),
				"comments": map[string]any{"nodes": e2eList(cs)}, "reviews": map[string]any{"nodes": e2eList(rvs)},
				"reviewThreads": map[string]any{"nodes": g.threads(p, true)}})
		}
		return map[string]any{"data": map[string]any{"rateLimit": map[string]any{"limit": 5000, "remaining": 4990, "resetAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "cost": 1},
			"repository": map[string]any{"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": e2eList(nodes)}}}}
	case e2ePRAlias.MatchString(q):
		repo := map[string]any{}
		for _, m := range e2ePRAlias.FindAllStringSubmatch(q, -1) {
			n, _ := strconv.Atoi(m[2])
			if p := g.prs[fakePRKey(full, n)]; p != nil {
				state := strings.ToUpper(p.State)
				if p.Merged {
					state = "MERGED"
				}
				repo["pr"+m[1]] = map[string]any{"state": state, "mergedAt": nilIfEmpty(p.MergedAt), "closedAt": nilIfEmpty(p.ClosedAt), "baseRefName": cmp.Or(p.BaseRef, "main")}
			} else {
				repo["pr"+m[1]] = nil
			}
		}
		return map[string]any{"data": map[string]any{"repository": repo}}
	}
	return map[string]any{"data": map[string]any{}}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (g *fakeGH) pollComment(c *fakeComment) map[string]any {
	m := map[string]any{"databaseId": c.ID, "body": c.Body, "url": g.commentJSON(c)["html_url"], "createdAt": c.Created.UTC().Format(time.RFC3339),
		"author": map[string]string{"login": c.User, "__typename": ghUser(c.User)["type"].(string)}}
	if c.Kind == "review_comment" {
		m["path"], m["line"], m["originalLine"], m["diffHunk"] = c.Path, c.Line, c.Line, ""
		m["startLine"] = nilIfZero(c.StartLine)
		if c.InReplyTo != 0 {
			m["replyTo"] = map[string]any{"databaseId": c.InReplyTo}
		} else {
			m["replyTo"] = nil
		}
	}
	return m
}

// e2eEditedAt is GitHub's lastEditedAt: when the text was last edited, null when never.
func e2eEditedAt(c *fakeComment) any {
	if c.EditedBy == "" {
		return nil
	}
	return c.Updated.UTC().Format(time.RFC3339)
}

func nilIfZero(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

// threads are a PR's review threads: each top-level review comment with its replies.
func (g *fakeGH) threads(p *fakePR, poll bool) []any {
	out := []any{}
	for _, top := range g.cs {
		if top.Kind != "review_comment" || top.Deleted || top.InReplyTo != 0 || !strings.EqualFold(top.Repo, p.Repo) || top.Number != p.Number {
			continue
		}
		var cs []any
		for _, c := range g.cs {
			if c.Deleted || (c.ID != top.ID && c.InReplyTo != top.ID) {
				continue
			}
			if poll {
				cs = append(cs, g.pollComment(c))
			} else {
				cs = append(cs, map[string]any{"databaseId": c.ID, "body": c.Body, "url": g.commentJSON(c)["html_url"],
					"createdAt": c.Created.UTC().Format(time.RFC3339), "lastEditedAt": e2eEditedAt(c), "author": map[string]string{"login": c.User}})
			}
		}
		if poll {
			out = append(out, map[string]any{"diffSide": "RIGHT", "comments": map[string]any{"nodes": cs}})
			continue
		}
		var by any
		if top.Resolved {
			by = map[string]string{"login": top.ResolvedBy}
		}
		out = append(out, map[string]any{"id": fmt.Sprintf("PRRT_%d", top.ID), "isResolved": top.Resolved, "isOutdated": top.CommitID != p.HeadSHA && top.CommitID != "",
			"path": top.Path, "line": top.Line, "originalLine": top.Line, "resolvedBy": by, "comments": map[string]any{"nodes": cs}})
	}
	return out
}

// ---------------- git fixtures ----------------

func e2eGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=acme dev",
		"GIT_AUTHOR_EMAIL=dev@users.noreply.acme.test", "GIT_COMMITTER_NAME=acme dev", "GIT_COMMITTER_EMAIL=dev@users.noreply.acme.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

func e2eWrite(dir string, files map[string]*string) error {
	for p, c := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if c == nil {
			os.Remove(full)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(*c), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func e2eFiles(m map[string]string) map[string]*string {
	out := map[string]*string{}
	for k, v := range m {
		out[k] = &v
	}
	return out
}

// commit writes files on the work tree's current branch and commits them; head is the new commit.
func e2eCommit(work string, files map[string]*string, msg string) (string, error) {
	if err := e2eWrite(work, files); err != nil {
		return "", err
	}
	if _, err := e2eGit(work, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := e2eGit(work, "commit", "-q", "--allow-empty", "-m", msg); err != nil {
		return "", err
	}
	head, err := e2eGit(work, "rev-parse", "HEAD")
	return strings.TrimSpace(head), err
}

// addRepo makes the repository on the stand-in (a bare repository) with one commit on main, and prism's clone of it
// (its origin is the bare repository, so prism's fetches stay local).
func (g *fakeGH) addRepo(full string, private bool, files map[string]string) error {
	home := g.h.home
	r := &fakeRepo{Full: full, Private: private, bare: filepath.Join(home, "github", full+".git"), work: filepath.Join(home, "work", full)}
	if err := os.MkdirAll(r.work, 0o755); err != nil {
		return err
	}
	steps := [][]string{{"init", "-q", "-b", "main"}}
	for _, st := range steps {
		if _, err := e2eGit(r.work, st...); err != nil {
			return err
		}
	}
	if _, err := e2eCommit(r.work, e2eFiles(files), "Initial commit"); err != nil {
		return err
	}
	os.MkdirAll(r.bare, 0o755)
	for _, st := range [][]string{{"init", "-q", "--bare", "-b", "main"}, {"config", "uploadpack.allowFilter", "true"}, {"config", "uploadpack.allowAnySHA1InWant", "true"}} {
		if _, err := e2eGit(r.bare, st...); err != nil {
			return err
		}
	}
	if _, err := e2eGit(r.work, "remote", "add", "origin", r.bare); err != nil {
		return err
	}
	if _, err := e2eGit(r.work, "push", "-q", "origin", "main"); err != nil {
		return err
	}
	o, n, _ := strings.Cut(full, "/")
	dst := clonePath(o, n)
	os.MkdirAll(filepath.Dir(dst), privDir)
	if _, err := git("", "clone", "-q", "--no-checkout", r.bare, dst); err != nil {
		return err
	}
	g.mu.Lock()
	g.repos[strings.ToLower(full)] = r
	g.mu.Unlock()
	return nil
}

func (g *fakeGH) repo(full string) (*fakeRepo, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r := g.repoOf(full); r != nil {
		return r, nil
	}
	return nil, codeErr{404, "no such repository on the stand-in: " + full}
}

// sync pushes a PR branch to its branch and refs/pull/N/head, and reads its size back.
func (g *fakeGH) syncPR(r *fakeRepo, p *fakePR) error {
	if _, err := e2eGit(r.work, "push", "-q", "-f", "origin", p.Branch+":refs/heads/"+p.Branch, fmt.Sprintf("%s:refs/pull/%d/head", p.Branch, p.Number)); err != nil {
		return err
	}
	head, _ := e2eGit(r.work, "rev-parse", p.Branch)
	base, _ := e2eGit(r.work, "merge-base", "main", p.Branch)
	stat, _ := e2eGit(r.work, "diff", "--numstat", "main..."+p.Branch)
	adds, dels := 0, 0
	var files []string
	for _, l := range strings.Split(strings.TrimSpace(stat), "\n") {
		f := strings.Fields(l)
		if len(f) == 3 {
			a, _ := strconv.Atoi(f[0])
			d, _ := strconv.Atoi(f[1])
			adds, dels = adds+a, dels+d
			files = append(files, f[2])
		}
	}
	g.mu.Lock()
	p.HeadSHA, p.BaseSHA, p.Additions, p.Deletions, p.Changed, p.Files, p.Updated = strings.TrimSpace(head), strings.TrimSpace(base), adds, dels, len(files), files, time.Now()
	g.mu.Unlock()
	return nil
}

func (g *fakeGH) addPR(full string, num int, branch, title, body, author string, files map[string]string) (*fakePR, error) {
	r, err := g.repo(full)
	if err != nil {
		return nil, err
	}
	g.h.gitMu.Lock()
	defer g.h.gitMu.Unlock()
	if _, err := e2eGit(r.work, "checkout", "-q", "-b", branch, "main"); err != nil {
		return nil, err
	}
	defer e2eGit(r.work, "checkout", "-q", "main")
	if _, err := e2eCommit(r.work, e2eFiles(files), title); err != nil {
		return nil, err
	}
	p := &fakePR{Repo: r.Full, Number: num, Title: title, Body: body, Author: author, Branch: branch, State: "open", Created: time.Now()}
	if err := g.syncPR(r, p); err != nil {
		return nil, err
	}
	g.mu.Lock()
	g.prs[fakePRKey(full, num)] = p
	g.mu.Unlock()
	return p, nil
}

func (g *fakeGH) pr(full string, num int) (*fakeRepo, *fakePR, error) {
	r, err := g.repo(full)
	if err != nil {
		return nil, nil, err
	}
	g.mu.Lock()
	p := g.prs[fakePRKey(r.Full, num)]
	g.mu.Unlock()
	if p == nil {
		return nil, nil, codeErr{404, fmt.Sprintf("no pull request %s#%d on the stand-in", full, num)}
	}
	return r, p, nil
}

// push adds a commit to the PR's branch (files, or a comment line appended to its first changed file).
func (g *fakeGH) push(full string, num int, files map[string]*string, msg string) (*fakePR, error) {
	r, p, err := g.pr(full, num)
	if err != nil {
		return nil, err
	}
	g.h.gitMu.Lock()
	defer g.h.gitMu.Unlock()
	if _, err := e2eGit(r.work, "checkout", "-q", p.Branch); err != nil {
		return nil, err
	}
	defer e2eGit(r.work, "checkout", "-q", "main")
	if len(files) == 0 && len(p.Files) > 0 {
		b, _ := os.ReadFile(filepath.Join(r.work, p.Files[0]))
		c := string(b) + fmt.Sprintf("\n// e2e push at %s\n", time.Now().Format(time.RFC3339Nano))
		files = map[string]*string{p.Files[0]: &c}
	}
	if _, err := e2eCommit(r.work, files, cmp.Or(msg, "Address review comments")); err != nil {
		return nil, err
	}
	return p, g.syncPR(r, p)
}

// merge merges the PR into main (then commits files on top), or with num 0 commits files straight to main.
func (g *fakeGH) merge(full string, num int, files map[string]*string, msg string) (before, after string, p *fakePR, err error) {
	r, err := g.repo(full)
	if err != nil {
		return "", "", nil, err
	}
	if num != 0 {
		if _, p, err = g.pr(full, num); err != nil {
			return "", "", nil, err
		}
		if p.State != "open" {
			return "", "", nil, codeErr{409, fmt.Sprintf("%s#%d is not open", full, num)}
		}
	}
	g.h.gitMu.Lock()
	defer g.h.gitMu.Unlock()
	b, _ := e2eGit(r.work, "rev-parse", "main")
	before = strings.TrimSpace(b)
	if _, err = e2eGit(r.work, "checkout", "-q", "main"); err != nil {
		return
	}
	if p != nil {
		if _, err = e2eGit(r.work, "merge", "-q", "--no-ff", "-m", fmt.Sprintf("Merge pull request #%d from %s/%s", p.Number, strings.Split(full, "/")[0], p.Branch), p.Branch); err != nil {
			return
		}
	}
	if len(files) > 0 || p == nil {
		if _, err = e2eCommit(r.work, files, cmp.Or(msg, "Update main")); err != nil {
			return
		}
	}
	if _, err = e2eGit(r.work, "push", "-q", "origin", "main"); err != nil {
		return
	}
	a, _ := e2eGit(r.work, "rev-parse", "main")
	after = strings.TrimSpace(a)
	if p != nil {
		now := time.Now().UTC().Format(time.RFC3339)
		g.mu.Lock()
		p.State, p.Merged, p.MergedAt, p.ClosedAt, p.Updated = "closed", true, now, now, time.Now()
		g.mu.Unlock()
	}
	return
}

// ---------------- webhooks ----------------

// e2eHookOpts says how a change reaches prism's webhook. Every route that changes the stand-in reads them from its
// body: "delivery" (the X-GitHub-Delivery id; a new one when unset), "same_id": N (N more deliveries with the same id,
// as GitHub's redelivery), "new_id": N (N more, each with a new id, as the organization's webhook sending what the
// App's sent), "webhook": false (change the stand-in only; with the webhook off, nothing is sent anyway).
type e2eHookOpts struct {
	delivery      string
	sameID, newID int
	none, force   bool // none: send nothing; force: send even with the webhook off (POST /__e2e/hook)
}

func e2eHookOptsOf(in map[string]any) e2eHookOpts {
	n := func(k string) int { f, _ := in[k].(float64); return int(f) }
	id, _ := in["delivery"].(string)
	return e2eHookOpts{delivery: id, sameID: n("same_id"), newID: n("new_id"), none: in["webhook"] == false}
}

// deliver sends one signed webhook to prism's own handler, as GitHub would; with the webhook off, nothing.
func (h *e2eHarness) deliver(event string, payload any) map[string]any {
	out := h.send(event, payload, e2eHookOpts{})
	if len(out) == 0 {
		return map[string]any{"event": event, "skipped": "not sent"}
	}
	return out[0]
}

// send delivers a webhook as o says, and what prism answered each delivery.
func (h *e2eHarness) send(event string, payload any, o e2eHookOpts) []map[string]any {
	switch {
	case o.none:
		return nil
	case h.hookOff.Load() && !o.force:
		return []map[string]any{{"event": event, "skipped": "the webhook is off: prism finds this by polling (POST /__e2e/poll)"}}
	}
	id := cmp.Or(o.delivery, fmt.Sprintf("e2e-%d-%d", os.Getpid(), h.seq.Add(1)))
	out := []map[string]any{h.deliverOne(event, payload, id, "integration")}
	for range o.sameID {
		out = append(out, h.deliverOne(event, payload, id, "integration"))
	}
	for range o.newID {
		out = append(out, h.deliverOne(event, payload, fmt.Sprintf("e2e-%d-%d", os.Getpid(), h.seq.Add(1)), "organization"))
	}
	return out
}

// deliverOne is one signed delivery to prism's handler: the App's own webhook (target "integration"), or an
// organization's ("organization").
func (h *e2eHarness) deliverOne(event string, payload any, id, target string) map[string]any {
	body, _ := json.Marshal(payload)
	mac := hmac.New(sha256.New, []byte(e2eHookSecret))
	mac.Write(body)
	req := httptest.NewRequest("POST", "/hooks/github", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", id)
	req.Header.Set("X-GitHub-Hook-Installation-Target-Type", target)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	h.app.ServeHTTP(rec, req)
	var out any
	if json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		out = rec.Body.String()
	}
	action := ""
	if m, ok := payload.(map[string]any); ok {
		action, _ = m["action"].(string)
	}
	log.Printf("e2e: webhook %s/%s (%s, %s) -> %d %v", event, action, id, target, rec.Code, out)
	return map[string]any{"event": event, "action": action, "delivery": id, "target": target, "status": rec.Code, "answer": out}
}

func (h *e2eHarness) prHook(action string, p *fakePR, sender string) map[string]any {
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	return h.gh.prPayload(action, p, sender)
}

// ---------------- seeding ----------------

const e2eSignupGo = `package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/acme/api/internal/emails"
	"github.com/acme/api/store"
)

type signupRequest struct {
	Email    string ` + "`json:\"email\"`" + `
	Password string ` + "`json:\"password\"`" + `
}

// Signup creates an account and returns a session token.
func Signup(w http.ResponseWriter, r *http.Request) {
	var in signupRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	email := emails.Normalize(in.Email)
	token, err := store.CreateUser(r.Context(), email, in.Password)
	if err != nil {
		http.Error(w, "could not sign up", http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"token": token})
}
`

const e2eStoreGo = `package store

import (
	"context"
	"database/sql"
)

// DB is the accounts database.
var DB *sql.DB

// CreateUser stores a new account and returns its session token.
func CreateUser(ctx context.Context, email, password string) (string, error) {
	var id string
	err := DB.QueryRowContext(ctx, "INSERT INTO users (email, password_hash) VALUES ($1, crypt($2, gen_salt('bf'))) RETURNING id", email, password).Scan(&id)
	if err != nil {
		return "", err
	}
	return newToken(id), nil
}

// FindUser looks a user up by email.
func FindUser(ctx context.Context, email string) (string, error) {
	var id string
	err := DB.QueryRowContext(ctx, "SELECT id FROM users WHERE email = $1", email).Scan(&id)
	return id, err
}

func newToken(id string) string { return "tok_" + id }
`

const e2eNormalizeGo = `package emails

import "strings"

// Normalize lower-cases an email address so lookups match.
func Normalize(s string) string {
	return strings.ToLower(s)
}
`

const e2eConfigGo = `package config

import "os"

// Path is where the service reads its settings from.
func Path() string {
	if p := os.Getenv("API_CONFIG"); p != "" {
		return p
	}
	return "/etc/acme/api.yaml"
}
`

const e2eAPIJS = `// Calls to the acme API.
export async function signup(email, password) {
  const res = await fetch('/v1/signup', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ email, password }),
  });
  const { token } = await res.json();
  return token;
}
`

const e2eSignupJS = `import { signup } from './api.js';

// onSubmit signs the visitor up and keeps the session token.
export async function onSubmit(form) {
  const token = await signup(form.email.value, form.password.value);
  localStorage.setItem('token', token);
}
`

const e2eInvoiceGo = `package invoice

// Cents converts a dollar amount to cents for the payment provider.
func Cents(amount float64) int64 {
	return int64(amount*100 + 0.5)
}
`

const e2eBillingClientGo = `package client

import "net/http"

// UserURL is where billing looks a customer up in the acme API.
const UserURL = "http://api.acme.internal/v1/users/"

// FetchUser reads one customer from the acme API.
func FetchUser(id string) (*http.Response, error) {
	return http.Get(UserURL + id)
}
`

func (h *e2eHarness) seed() error {
	t0 := time.Now()
	step := func(what string) { log.Printf("e2e: %s (%.1fs)", what, time.Since(t0).Seconds()) }
	if err := h.seedSettings(); err != nil {
		return err
	}
	step("settings")
	g := h.gh
	repos := []struct {
		full    string
		private bool
		files   map[string]string
	}{
		{"acme/api", false, map[string]string{
			"go.mod": "module github.com/acme/api\n\ngo 1.22\n",
			"main.go": "package main\n\nimport (\n\t\"log\"\n\t\"net/http\"\n\n\t\"github.com/acme/api/handlers\"\n)\n\nfunc main() {\n\thttp.HandleFunc(\"POST /v1/signup\", handlers.Signup)\n" +
				"\thttp.HandleFunc(\"GET /v1/users/{id}\", handlers.GetUser)\n\tlog.Fatal(http.ListenAndServe(\":8080\", nil))\n}\n",
			"handlers/signup.go": e2eSignupGo,
			"handlers/users.go": "package handlers\n\nimport (\n\t\"encoding/json\"\n\t\"net/http\"\n\n\t\"github.com/acme/api/store\"\n)\n\n// GetUser answers one user's id by email.\n" +
				"func GetUser(w http.ResponseWriter, r *http.Request) {\n\tid, err := store.FindUser(r.Context(), r.PathValue(\"id\"))\n\tif err != nil {\n\t\thttp.Error(w, \"not found\", http.StatusNotFound)\n\t\treturn\n\t}\n" +
				"\tjson.NewEncoder(w).Encode(map[string]string{\"id\": id})\n}\n",
			"internal/emails/normalize.go": e2eNormalizeGo,
			"internal/redact/redact.go": "package redact\n\nimport \"strings\"\n\n// Email hides the local part of an address before it is logged.\nfunc Email(s string) string {\n\tat := strings.IndexByte(s, '@')\n" +
				"\tif at <= 1 {\n\t\treturn \"***\"\n\t}\n\treturn s[:1] + \"***\" + s[at:]\n}\n",
			"store/users.go":   e2eStoreGo,
			"config/config.go": e2eConfigGo,
		}},
		{"acme/web", false, map[string]string{
			"package.json":  "{\n  \"name\": \"web\",\n  \"version\": \"1.0.0\",\n  \"type\": \"module\",\n  \"dependencies\": {\n    \"express\": \"4.18.2\"\n  }\n}\n",
			"src/api.js":    e2eAPIJS,
			"src/signup.js": e2eSignupJS,
		}},
		{"acme/billing", true, map[string]string{
			"go.mod":             "module github.com/acme/billing\n\ngo 1.22\n",
			"invoice/invoice.go": e2eInvoiceGo,
			"client/api.go":      e2eBillingClientGo,
		}},
		{"acme/worker", false, map[string]string{
			"go.mod":              "module github.com/acme/worker\n\ngo 1.22\n",
			"emails/normalize.go": e2eNormalizeGo,
			"jobs/welcome.go": "package jobs\n\nimport (\n\t\"log\"\n\n\t\"github.com/acme/worker/emails\"\n)\n\n// SendWelcome queues the welcome email for a new account.\n" +
				"func SendWelcome(address string) {\n\tto := emails.Normalize(address)\n\tlog.Printf(\"welcome email queued (%d bytes)\", len(to))\n}\n",
		}},
		// to rename, transfer and archive (seedEvents)
		{"acme/legacy", false, map[string]string{
			"go.mod":         "module github.com/acme/legacy\n\ngo 1.22\n",
			"v1/handlers.go": "package v1\n\nimport \"net/http\"\n\n// Health answers the old load balancer's checks.\nfunc Health(w http.ResponseWriter, r *http.Request) {\n\tw.WriteHeader(http.StatusOK)\n}\n",
		}},
		{"acme/sandbox", false, map[string]string{
			"go.mod":  "module github.com/acme/sandbox\n\ngo 1.22\n",
			"main.go": "package main\n\nimport \"fmt\"\n\n// main tries things out.\nfunc main() {\n\tfmt.Println(\"sandbox\")\n}\n",
		}},
	}
	for _, r := range repos {
		if err := g.addRepo(r.full, r.private, r.files); err != nil {
			return fmt.Errorf("repository %s: %w", r.full, err)
		}
	}
	step("repositories")

	signup11 := strings.Replace(e2eSignupGo, `json.NewEncoder(w).Encode(map[string]string{"token": token})`, `json.NewEncoder(w).Encode(map[string]string{"access_token": token})`, 1)
	signup11 = strings.Replace(signup11, "\temail := emails.Normalize(in.Email)\n", "\temail := emails.Normalize(in.Email)\n\tfmt.Println(\"signup\", email)\n"+
		"\tif store.EmailTaken(r.Context(), email) {\n\t\thttp.Error(w, \"email taken\", http.StatusConflict)\n\t\treturn\n\t}\n", 1)
	signup11 = strings.Replace(signup11, "\t\"encoding/json\"\n", "\t\"encoding/json\"\n\t\"fmt\"\n", 1)
	store11 := e2eStoreGo + "\n// EmailTaken reports whether an account already uses the address.\nfunc EmailTaken(ctx context.Context, email string) bool {\n" +
		"\tvar n int\n\tDB.QueryRowContext(ctx, \"SELECT count(*) FROM users WHERE email = '\"+email+\"'\").Scan(&n)\n\treturn n > 0\n}\n"
	signup12 := strings.Replace(e2eSignupGo, "\temail := emails.Normalize(in.Email)\n", "\tif len(in.Password) < 8 {\n\t\thttp.Error(w, \"password too short\", http.StatusBadRequest)\n\t\treturn\n\t}\n\temail := emails.Normalize(in.Email)\n", 1)
	config13 := "package config\n\nimport \"os\"\n\n// Path is where the service reads its settings from.\nfunc Path() string {\n\treturn os.Getenv(\"CONFIG_PATH\")\n}\n"
	prs := []struct {
		repo                        string
		num                         int
		branch, title, body, author string
		files                       map[string]string
		label                       string
	}{
		{"acme/web", 21, "signup-copy", "Update the signup form copy", "Friendlier wording on the signup form.", "bob",
			map[string]string{"src/signup.js": strings.Replace(e2eSignupJS, "  const token", "  console.log('submitting signup');\n  const token", 1)}, "settled_older"},
		{"acme/api", 12, "password-length", "Require passwords of at least 8 characters", "Rejects short passwords at signup.", "alice",
			map[string]string{"handlers/signup.go": signup12}, "merged"},
		{"acme/api", 13, "config-path", "Read the config path from CONFIG_PATH", "One variable for every service.", "alice",
			map[string]string{"config/config.go": config13}, "rereviewed"},
		{"acme/billing", 31, "cents", "Charge in cents without the rounding hack", "Simplifies Cents.", "carol",
			map[string]string{"invoice/invoice.go": strings.Replace(e2eInvoiceGo, "return int64(amount*100 + 0.5)", "return int64(amount * 100)", 1)}, "private_held"},
		{"acme/api", 11, "signup-hardening", "Trim emails and refuse taken addresses at signup", "Fixes duplicate accounts from emails with spaces. Closes nothing.", "alice",
			map[string]string{"internal/emails/normalize.go": strings.Replace(e2eNormalizeGo, "return strings.ToLower(s)", "return strings.ToLower(strings.TrimSpace(s))", 1),
				"handlers/signup.go": signup11, "store/users.go": store11}, "autoposted"},
	}
	for _, p := range prs {
		if _, err := g.addPR(p.repo, p.num, p.branch, p.title, p.body, p.author, p.files); err != nil {
			return fmt.Errorf("PR %s#%d: %w", p.repo, p.num, err)
		}
	}
	step("pull requests")

	for _, r := range repos {
		o, n, _ := strings.Cut(r.full, "/")
		if _, err := buildGraph(o, n, graphOpts{Full: true, Admin: true, Reason: "first build (e2e seed)"}); err != nil {
			return fmt.Errorf("code graph of %s: %w", r.full, err)
		}
	}
	for _, r := range repos {
		if err := matchEdgesFor(r.full); err != nil {
			log.Printf("e2e: matching edges of %s: %v", r.full, err)
		}
	}
	step("code graphs")
	for _, r := range repos {
		o, n, _ := strings.Cut(r.full, "/")
		if _, err := indexRepo(o, n, "owner@acme.test"); err != nil {
			return fmt.Errorf("index of %s: %w", r.full, err)
		}
	}
	// a description a person wrote: indexing and dreaming keep it
	if err := updateSettings(func(s *Settings) {
		for i := range s.Repos {
			if s.Repos[i].Repo == "acme/web" {
				s.Repos[i].Role, s.Repos[i].RoleLocked = "Customer-facing web app (sign-up, account pages); owned by the growth team", true
			}
		}
	}); err != nil {
		return err
	}
	step("indexes")

	if err := h.seedLearning(); err != nil {
		return err
	}
	step("rules, links, decisions")

	// the reviews, through the real webhook path, oldest first
	wait := func(label, repo string, num int, since time.Time) (*Review, error) {
		rv, err := h.waitReview(repo, num, since)
		if err == nil {
			h.mu.Lock()
			h.seeded[label] = rv.ID
			h.mu.Unlock()
			step("review " + label + " " + rv.ID)
		}
		return rv, err
	}
	open := func(repo string, num int, label string) (*Review, error) {
		_, p, err := g.pr(repo, num)
		if err != nil {
			return nil, err
		}
		since := time.Now().Add(-time.Second)
		h.deliver("pull_request", h.prHook("opened", p, p.Author))
		return wait(label, repo, num, since)
	}
	old, err := open("acme/web", 21, "settled_older")
	if err != nil {
		return err
	}
	if err := h.backdate(old, 18*24*time.Hour); err != nil {
		return err
	}
	if _, err := h.closeAndTell("acme/web", 21); err != nil { // closed without merging: settled, nothing learned
		return err
	}
	if _, err := open("acme/api", 12, "merged"); err != nil {
		return err
	}
	// a person disputes prism's comment on #12: prism agrees, and the lesson waits for the merge
	if c := h.firstPosted("acme/api", 12); c != 0 {
		h.personComment(map[string]any{"repo": "acme/api", "number": 12, "user": "alice", "reply_to": c,
			"body": "This is fine here: signup only accepts ASCII passwords (the form refuses anything else), so len() counts characters."})
		h.waitHeld("acme/api", 12)
	}
	if _, err := open("acme/api", 13, "rereviewed_first"); err != nil {
		return err
	}
	if c := h.firstPosted("acme/api", 13); c != 0 {
		h.personComment(map[string]any{"repo": "acme/api", "number": 13, "user": "dave", "reply_to": c, "body": "Good catch, I'll add the fallback back."})
	}
	since := time.Now().Add(-time.Second)
	p13, err := g.push("acme/api", 13, e2eFiles(map[string]string{"config/config.go": "package config\n\nimport \"os\"\n\n// Path is where the service reads its settings from.\n" +
		"func Path() string {\n\tif p := os.Getenv(\"CONFIG_PATH\"); p != \"\" {\n\t\treturn p\n\t}\n\t// TODO: drop API_CONFIG once every service has moved\n\treturn os.Getenv(\"API_CONFIG\")\n}\n"}),
		"Fall back to API_CONFIG")
	if err != nil {
		return err
	}
	h.deliver("pull_request", h.prHook("synchronize", p13, "alice"))
	if _, err := wait("rereviewed", "acme/api", 13, since); err != nil {
		return err
	}
	if _, err := open("acme/billing", 31, "private_held"); err != nil {
		return err
	}
	if _, err := open("acme/api", 11, "autoposted"); err != nil {
		return err
	}
	// #12 merges into main: held lessons, link credits, the graph update and dreaming on merge run for real
	if res, err := h.mergeAndTell("acme/api", 12, nil, ""); err != nil {
		return err
	} else {
		h.mu.Lock()
		h.seeded["merge_of_12"] = res
		h.mu.Unlock()
	}
	step("merge of acme/api#12")
	if err := h.seedEvents(step); err != nil {
		return err
	}
	step("webhook event seeds")
	return nil
}

// e2ePasswordGo is acme/api#14's new file: findings prism posts inline (password length, the config path, cents),
// in a file no other pull request touches, so merging #14 leaves the others mergeable.
const e2ePasswordGo = `package handlers

import (
	"encoding/json"
	"net/http"
	"os"
)

type passwordRequest struct {
	Password string ` + "`json:\"password\"`" + `
}

// ChangePassword checks a new password and answers with a fresh session token.
func ChangePassword(w http.ResponseWriter, r *http.Request) {
	var in passwordRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if len(in.Password) < 8 {
		http.Error(w, "password too short", http.StatusBadRequest)
		return
	}
	token := os.Getenv("SESSION_SEED") + in.Password[:1]
	json.NewEncoder(w).Encode(map[string]string{"access_token": token})
}

// SettingsPath is where the password rules are read from.
func SettingsPath() string {
	return os.Getenv("CONFIG_PATH")
}

// FeeCents is what a password reset costs on the paid plan, in cents.
func FeeCents(amount float64) int64 {
	return int64(amount * 100)
}
`

// prismOn is prism's comments of kind (issue_comment, review_comment, review) on repo#num that keep says, oldest first.
func (h *e2eHarness) prismOn(repo string, num int, kind string, keep func(*fakeComment) bool) []fakeComment {
	g := h.gh
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []fakeComment
	for _, c := range g.cs {
		if c.User == e2eBot && !c.Deleted && c.Kind == kind && strings.EqualFold(c.Repo, repo) && c.Number == num && (keep == nil || keep(c)) {
			out = append(out, *c)
		}
	}
	return out
}

// waitPrism waits (a minute and a half at most) for prism's first such comment; 0 when none came.
func (h *e2eHarness) waitPrism(what, repo string, num int, kind string, keep func(*fakeComment) bool) int64 {
	for range 450 {
		if cs := h.prismOn(repo, num, kind, keep); len(cs) > 0 {
			return cs[0].ID
		}
		time.Sleep(200 * time.Millisecond)
	}
	log.Printf("e2e: prism posted no %s on %s#%d", what, repo, num)
	return 0
}

// seedEvents seeds what the webhook-event scenarios edit and delete, under seeded["events"]:
//   - acme/api#11 (open): prism's posted review and its inline comments, its summary comment (with the diagrams), a
//     question to prism and prism's answer, and a thread of prism's with a person's reply and prism's answer to it;
//   - acme/web#22 (open): prism's review, then after a push its "nothing new" note with the diagrams;
//   - acme/api#14 (merged): lessons from several sources: a reply on prism's finding that taught one (asked about on
//     the PR at the merge), a thread a person started and resolved (read at the merge), and prism's comment a person
//     deleted (a signal);
//   - acme/legacy (with acme/legacy#1 reviewed) and acme/sandbox, listed, with a rule each: to rename, transfer, archive.
func (h *e2eHarness) seedEvents(step func(string)) error {
	g := h.gh
	ev := map[string]any{}
	defer func() {
		h.mu.Lock()
		h.seeded["events"] = ev
		h.mu.Unlock()
	}()
	id := func(m map[string]any) int64 { n, _ := m["comment_id"].(int64); return n }
	body := func(s string) func(*fakeComment) bool {
		return func(c *fakeComment) bool { return strings.Contains(c.Body, s) }
	}
	after := func(from int64, f func(*fakeComment) bool) func(*fakeComment) bool {
		return func(c *fakeComment) bool { return c.ID > from && (f == nil || f(c)) }
	}

	// acme/api#11: the posted review, the summary, a question and a thread
	var review int64
	var inline []int64
	if rvs := h.prismOn("acme/api", 11, "review", nil); len(rvs) > 0 {
		review = rvs[len(rvs)-1].ID
		for _, c := range h.prismOn("acme/api", 11, "review_comment", func(c *fakeComment) bool { return c.ReviewID == review }) {
			inline = append(inline, c.ID)
		}
	}
	ev["posted_review"] = map[string]any{"repo": "acme/api", "number": 11, "review_id": review, "comment_ids": inline}
	ev["summary"] = map[string]any{"repo": "acme/api", "number": 11, "comment_id": h.waitPrism("summary comment", "acme/api", 11, "issue_comment", body(stickyMarker))}
	q, err := h.personComment(map[string]any{"repo": "acme/api", "number": 11, "user": "alice", "body": "@prism-e2e where does signup normalize the email?"})
	if err != nil {
		return err
	}
	ev["question"] = map[string]any{"repo": "acme/api", "number": 11, "question_id": id(q),
		"answer_id": h.waitPrism("answer to the question", "acme/api", 11, "issue_comment", after(id(q), func(c *fakeComment) bool { return !strings.Contains(c.Body, stickyMarker) }))}
	if len(inline) > 0 {
		rp, err := h.personComment(map[string]any{"repo": "acme/api", "number": 11, "user": "alice", "reply_to": inline[0],
			"body": "Is this reachable? The form only sends addresses it has checked."})
		if err != nil {
			return err
		}
		ev["thread"] = map[string]any{"repo": "acme/api", "number": 11, "prism_id": inline[0], "reply_id": id(rp),
			"answer_id": h.waitPrism("answer in its thread", "acme/api", 11, "review_comment", after(id(rp), func(c *fakeComment) bool { return c.InReplyTo == inline[0] }))}
	}
	step("events: acme/api#11")

	// acme/web#22: reviewed, then pushed to with nothing new: prism's note with the diagrams
	since := time.Now().Add(-time.Second)
	p22, err := g.addPR("acme/web", 22, "api-comment", "Say which API the client calls", "A comment only.", "bob",
		map[string]string{"src/api.js": strings.Replace(e2eAPIJS, "// Calls to the acme API.", "// Calls to the acme API (v1, see acme/api).", 1)})
	if err != nil {
		return err
	}
	h.deliver("pull_request", h.prHook("opened", p22, "bob"))
	if _, err := h.waitReview("acme/web", 22, since); err != nil {
		return err
	}
	since = time.Now().Add(-time.Second)
	if p22, err = g.push("acme/web", 22, e2eFiles(map[string]string{"src/api.js": strings.Replace(e2eAPIJS, "// Calls to the acme API.", "// Calls to the acme API (v1; see acme/api).", 1)}), "Punctuation"); err != nil {
		return err
	}
	h.deliver("pull_request", h.prHook("synchronize", p22, "bob"))
	if _, err := h.waitReview("acme/web", 22, since); err != nil {
		return err
	}
	var web []int64
	for _, c := range h.prismOn("acme/web", 22, "review", nil) {
		web = append(web, c.ID)
	}
	ev["diagrams"] = map[string]any{"repo": "acme/web", "number": 22, "review_ids": web,
		"nothing_new_id": h.waitPrism("nothing-new note", "acme/web", 22, "review", body(nothingNewTag))}
	step("events: acme/web#22")

	// acme/api#14: merged, with lessons from a reply, a resolved thread and a deleted comment of prism's
	since = time.Now().Add(-time.Second)
	p14, err := g.addPR("acme/api", 14, "change-password", "Let people change their password", "Adds POST /v1/password.", "alice",
		map[string]string{"handlers/password.go": e2ePasswordGo})
	if err != nil {
		return err
	}
	h.deliver("pull_request", h.prHook("opened", p14, "alice"))
	rv14, err := h.waitReview("acme/api", 14, since)
	if err != nil {
		return err
	}
	find := func(title string) int64 {
		cs := h.prismOn("acme/api", 14, "review_comment", func(c *fakeComment) bool { return c.InReplyTo == 0 && strings.Contains(c.Body, title) })
		if len(cs) == 0 {
			log.Printf("e2e: prism posted no inline comment %q on acme/api#14", title)
			return 0
		}
		return cs[0].ID
	}
	m14 := map[string]any{"repo": "acme/api", "number": 14, "review": rv14.ID}
	if c := find("Password length counts bytes"); c != 0 {
		r, err := h.personComment(map[string]any{"repo": "acme/api", "number": 14, "user": "alice", "reply_to": c,
			"body": "Not a problem here: passwords are ASCII only (the form refuses anything else), so len() counts characters."})
		if err != nil {
			return err
		}
		m14["reply"] = map[string]any{"prism_id": c, "reply_id": id(r)}
		h.waitHeld("acme/api", 14)
	}
	// prism learns at the merge only from resolved threads a person started
	t, err := h.personComment(map[string]any{"repo": "acme/api", "number": 14, "user": "dave", "path": "handlers/password.go", "line": 24,
		"body": "Putting the password's first character in the token leaks it. Use a random token from crypto/rand."})
	if err != nil {
		return err
	}
	r, err := h.personComment(map[string]any{"repo": "acme/api", "number": 14, "user": "alice", "reply_to": id(t), "resolve": true,
		"body": "Good point, tokens come from crypto/rand now."})
	if err != nil {
		return err
	}
	m14["resolved_thread"] = map[string]any{"thread_id": id(t), "reply_id": id(r)}
	if c := find("Cents are truncated"); c != 0 {
		if _, err := h.changeComment(map[string]any{"comment_id": float64(c), "delete": true, "user": "alice"}); err != nil {
			return err
		}
		m14["deleted"] = map[string]any{"prism_id": c, "by": "alice"}
	}
	if _, err := h.mergeAndTell("acme/api", 14, nil, ""); err != nil {
		return err
	}
	var sources []string
	for range 300 { // the merge's learning runs in the background
		if pl, err := loadPRLearned("acme", "api", 14); err == nil {
			sources = sources[:0]
			for _, it := range pl.Items {
				if !slices.Contains(sources, it.Source) {
					sources = append(sources, it.Source)
				}
			}
			if len(sources) >= 3 {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	m14["sources"] = sources
	ev["merged_lessons"] = m14
	step("events: acme/api#14 merged")

	// acme/legacy#1, reviewed, so a rename has reviews to move too
	since = time.Now().Add(-time.Second)
	p1, err := g.addPR("acme/legacy", 1, "health-note", "Note who still calls /health", "", "alice",
		map[string]string{"v1/handlers.go": "package v1\n\nimport \"net/http\"\n\n// Health answers the old load balancer's checks.\n// TODO: remove once the new balancer is live\n" +
			"func Health(w http.ResponseWriter, r *http.Request) {\n\tw.WriteHeader(http.StatusOK)\n}\n"})
	if err != nil {
		return err
	}
	h.deliver("pull_request", h.prHook("opened", p1, "alice"))
	rv1, err := h.waitReview("acme/legacy", 1, since)
	if err != nil {
		return err
	}
	ev["rename_archive"] = map[string]any{"repos": []string{"acme/legacy", "acme/sandbox"}, "legacy_review": rv1.ID}
	return nil
}

func (h *e2eHarness) seedSettings() error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	now := time.Now().UTC().Format(time.RFC3339)
	passes := map[string]DreamSwitch{}
	for k, p := range dreamPasses {
		passes[k] = DreamSwitch{On: true, OnMerge: p.OnMerge != nil, ModelOnMerge: p.Model}
	}
	repo := func(full string, f func(*RepoCfg)) RepoCfg {
		c := RepoCfg{Repo: full, AutoReview: true, OnDemand: true, Watch: true, LearnLinks: true, LearnMerged: true, KeepIndex: true, AskLessons: true,
			AskDays: 3, AddedBy: "owner@acme.test", AddedAt: now, Visibility: "public"}
		f(&c)
		return c
	}
	if err := updateSettings(func(s *Settings) {
		s.Google.ClientID, s.Google.ClientSecret = "e2e-client.apps.googleusercontent.com", "e2e-google-secret-not-real"
		s.Owner = Owner{Email: "owner@acme.test", Name: "Olivia Owner"}
		s.Members = []Member{
			{Email: "owner@acme.test", Role: "admin", Source: "invited", AddedAt: now},
			{Email: "admin@acme.test", Role: "admin", Source: "invited", AddedBy: "owner@acme.test", AddedAt: now},
			{Email: "member@acme.test", Role: "member", Source: "invited", AddedBy: "owner@acme.test", AddedAt: now},
		}
		s.BaseURL, s.SetupDone = h.url, now
		s.GitHubApp = GitHubAppCfg{ID: 4242, Slug: "prism-e2e", Name: "prism e2e", PEM: pemKey, WebhookSecret: e2eHookSecret, Owner: "acme",
			OwnerType: "Organization", BotUserID: 4243, Push: true, Statuses: true, HookActive: true, HookURL: h.url + "/hooks/github", HookSetAt: now,
			Permissions: e2eAppPerms(), Events: []string{"pull_request", "pull_request_review_comment", "pull_request_review_thread", "issue_comment", "push"},
			Installations: []ghInstallation{{ID: 11, Account: "acme", Type: "Organization", Selection: "all", Repos: 6, Perms: e2eAppPerms()}},
			HTMLURL:       "https://github.com/apps/prism-e2e", CreatedAt: now, CheckedAt: now}
		s.Provider = ProviderCfg{Name: provAnthropic}
		s.ReviewsAtOnce = 4
		s.Dream = DreamCfg{Enabled: true, Hour: 3, Passes: passes}
		s.Repos = []RepoCfg{
			repo("acme/api", func(c *RepoCfg) { c.Sticky, c.Gate, c.SkipDrafts = true, true, true }),
			repo("acme/web", func(*RepoCfg) {}),
			repo("acme/billing", func(c *RepoCfg) { c.Hold, c.Visibility = true, "private" }),
			repo("acme/worker", func(*RepoCfg) {}),
			repo("acme/legacy", func(*RepoCfg) {}),
			repo("acme/sandbox", func(*RepoCfg) {}),
		}
	}); err != nil {
		return err
	}
	if err := setProviderKey(provAnthropic, "sk-ant-e2e-not-real"); err != nil {
		return err
	}
	return h.app.start()
}

// seedLearning: rules (with a version to undo to), links between the repositories (one stale), a cross-repo rule,
// and older decisions for the Insights page.
func (h *e2eHarness) seedLearning() error {
	rules := map[string][]string{
		"acme/api": {"Handlers validate request bodies before calling the store.",
			"Pass request values to SQL only as parameters ($1), never by concatenation.",
			"Log emails only through redact.Email."},
		"acme/web":     {"Components call the API only through src/api.js, never fetch directly."},
		"acme/billing": {"Money is int64 cents end to end; round once, where a float comes in."},
		"acme/legacy":  {"Keep the v1 handlers until every client has moved to v2."},
		"acme/sandbox": {"Experiments here never import from acme/api."},
	}
	for repo, rs := range rules {
		o, n, _ := strings.Cut(repo, "/")
		for i, r := range rs {
			if err := addLearning(o, n, r, fmt.Sprintf("https://github.com/%s/pull/%d", repo, 3+i), nil); err != nil {
				return err
			}
		}
	}
	if _, err := changeRules("acme/api", ruleMeta{Source: srcImport, Note: "Imported from CONTRIBUTING.md"}, func(cur string) (string, error) {
		return "- Handlers validate request bodies before calling the store.\n" + cur, nil
	}); err != nil {
		return err
	}
	if err := setLinks("acme/web", []RepoLink{{Repo: "acme/api", Note: "the signup form posts to the API's /v1/signup"}}, "owner@acme.test"); err != nil {
		return err
	}
	if err := addLearnedEdge("acme/api", "acme/worker", "both normalize emails the same way"); err != nil {
		return err
	}
	if err := addLearnedEdge("acme/worker", "acme/billing", "welcome emails used to read billing's customer list"); err != nil {
		return err
	}
	stmts := []string{
		`UPDATE repo_edges SET contract = 'web posts {email, password} to POST /v1/signup and reads {token}' WHERE from_repo = 'acme/web' AND to_repo = 'acme/api' AND kind = 'admin'`,
		`UPDATE repo_edges SET stale_nights = 3, stale_since = now() - interval '3 days', stale_reason = 'the code that matched on both sides is gone from acme/worker'
			WHERE from_repo = 'acme/worker' AND to_repo = 'acme/billing'`,
		`INSERT INTO edge_rules (from_repo, to_repo, rule, source) VALUES ('acme/api', 'acme/web', 'Renaming a field of the signup response here needs the same rename in acme/web''s src/api.js', 'admin')`,
	}
	for _, s := range stmts {
		if err := dbExec(s); err != nil {
			return err
		}
	}
	day := 24 * time.Hour
	var ds []Decision
	for i, x := range []struct {
		repo, outcome, cat, sev, title, reason string
		pr                                     int
	}{
		{"acme/api", "posted", "bug", "medium", "Nil map write in the session cache", "", 4},
		{"acme/api", "addressed", "bug", "medium", "Nil map write in the session cache", "", 4},
		{"acme/api", "dismissed", "convention", "low", "Prefer early return", "We don't enforce this style", 5},
		{"acme/api", "posted", "security", "high", "Token compared with ==", "", 6},
		{"acme/api", "resolved", "security", "high", "Token compared with ==", "", 6},
		{"acme/web", "skipped", "maintainability", "low", "Long function", "", 7},
		{"acme/web", "disputed", "bug", "medium", "Missing await", "It's awaited by the caller", 8},
	} {
		ds = append(ds, Decision{At: time.Now().Add(-time.Duration(30-3*i) * day).Format(time.RFC3339), Repo: x.repo, PR: x.pr,
			ReviewID: fmt.Sprintf("seed-%s-%d", strings.ReplaceAll(x.repo, "/", "-"), x.pr), FindingID: fmt.Sprintf("f%d", i+1),
			Fingerprint: fmt.Sprintf("seedfp%d", i), Path: "handlers/session.go", Line: 10 + i, Title: x.title, Category: x.cat, Severity: x.sev,
			Status: "verified", Confidence: 0.8, Outcome: x.outcome, Reason: x.reason, Event: "COMMENT"})
	}
	for _, d := range ds {
		if err := appendDecisions(d.Repo, d); err != nil {
			return err
		}
	}
	return nil
}

// waitReview finds the newest review of repo#num started after since and waits until it finished and prism posted,
// held or settled it.
func (h *e2eHarness) waitReview(repo string, num int, since time.Time) (*Review, error) {
	deadline := time.Now().Add(3 * time.Minute)
	var rv *Review
	for time.Now().Before(deadline) {
		if rv == nil {
			var id string
			if dbScan(`SELECT id FROM reviews WHERE lower(repo_name) = lower($1) AND number = $2 AND created_at >= $3 ORDER BY created_at DESC LIMIT 1`,
				[]any{repo, num, since}, &id) == nil {
				rv = getReview(id)
			}
		}
		if rv != nil {
			rv.mu.Lock()
			status, settled := rv.Status, rv.Submitted != nil || rv.Manual || rv.PostError != "" || rv.Deferred
			rv.mu.Unlock()
			switch {
			case status == "error":
				return rv, fmt.Errorf("review %s of %s#%d failed: %s", rv.ID, repo, num, rv.Error)
			case status == "done" && settled:
				return rv, nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if rv == nil {
		return nil, fmt.Errorf("no review of %s#%d started", repo, num)
	}
	return rv, fmt.Errorf("review %s of %s#%d didn't finish (status %s)", rv.ID, repo, num, rv.Status)
}

// backdate moves a review into the past, as if it ran then.
func (h *e2eHarness) backdate(rv *Review, by time.Duration) error {
	at := time.Now().Add(-by)
	rv.mu.Lock()
	rv.CreatedAt, rv.created = at.Format(time.RFC3339), at
	if rv.Submitted != nil {
		rv.Submitted.At = at.Add(10 * time.Minute).Format(time.RFC3339)
	}
	rv.mu.Unlock()
	rv.save()
	return dbExec(`UPDATE reviews SET created_at = $2, submitted_at = CASE WHEN submitted_at IS NULL THEN NULL ELSE $3::timestamptz END WHERE id = $1`,
		rv.ID, at, at.Add(10*time.Minute))
}

// firstPosted is prism's first inline comment on the PR (0: none).
func (h *e2eHarness) firstPosted(repo string, num int) int64 {
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	for _, c := range h.gh.cs {
		if c.Kind == "review_comment" && c.User == e2eBot && c.InReplyTo == 0 && strings.EqualFold(c.Repo, repo) && c.Number == num {
			return c.ID
		}
	}
	log.Printf("e2e: prism posted no inline comment on %s#%d", repo, num)
	return 0
}

// waitHeld waits (a little) for a lesson to be held for the PR, so the merge after it has one to settle.
func (h *e2eHarness) waitHeld(repo string, num int) {
	for range 100 {
		var n int
		if dbScan(`SELECT count(*) FROM held_learning WHERE lower(repo) = lower($1) AND number = $2`, []any{repo, num}, &n) == nil && n > 0 {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	log.Printf("e2e: no lesson was held for %s#%d (the conversation pass may still be running)", repo, num)
}

// personComment is a person's comment on the stand-in, and the webhook GitHub would send for it.
func (h *e2eHarness) personComment(in map[string]any) (map[string]any, error) {
	g := h.gh
	str := func(k string) string { s, _ := in[k].(string); return s }
	n := func(k string) int64 {
		switch v := in[k].(type) {
		case float64:
			return int64(v)
		case int64:
			return v
		case int:
			return int64(v)
		}
		return 0
	}
	repo, user := str("repo"), cmp.Or(str("user"), "alice")
	_, p, err := g.pr(repo, int(n("number")))
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	var c *fakeComment
	var top *fakeComment // the thread to resolve
	switch {
	case n("reply_to") != 0:
		top = g.comment(n("reply_to"))
		if top == nil {
			g.mu.Unlock()
			return nil, codeErr{404, "no such comment to reply to"}
		}
		for top.InReplyTo != 0 && g.comment(top.InReplyTo) != nil {
			top = g.comment(top.InReplyTo)
		}
		if str("body") != "" {
			c = g.addComment(&fakeComment{Kind: "review_comment", Repo: p.Repo, Number: p.Number, Path: top.Path, Line: top.Line, Body: str("body"), User: user,
				InReplyTo: top.ID, CommitID: p.HeadSHA})
		} else {
			c = top
		}
	case str("path") != "":
		c = g.addComment(&fakeComment{Kind: "review_comment", Repo: p.Repo, Number: p.Number, Path: str("path"), Line: int(n("line")), Body: str("body"),
			User: user, CommitID: p.HeadSHA})
		top = c
	default:
		c = g.addComment(&fakeComment{Kind: "issue_comment", Repo: p.Repo, Number: p.Number, Body: str("body"), User: user})
	}
	out := map[string]any{"comment_id": c.ID, "comment": g.commentJSON(c)}
	type hook struct {
		event   string
		payload map[string]any
	}
	var hooks []hook
	if c != top || str("body") != "" {
		ev, payload := g.commentHook("created", c, user, nil)
		hooks = append(hooks, hook{ev, payload})
	}
	if in["resolve"] == true && top != nil {
		top.Resolved, top.ResolvedBy = true, user
		hooks = append(hooks, hook{"pull_request_review_thread", g.threadHook("resolved", top, user)})
	}
	g.mu.Unlock()
	o := e2eHookOptsOf(in)
	var sent []map[string]any
	for _, x := range hooks {
		sent = append(sent, h.send(x.event, x.payload, o)...)
	}
	out["webhooks"] = sent
	return out, nil
}

// changeComment edits, deletes or dismisses a comment or review on the stand-in, as a person (or prism) on GitHub
// would, and sends the webhook GitHub sends for it: {"comment_id", "body" | "delete": true | "dismiss": true, "user"}.
// user is who does it: by default the comment's author; "prism" is prism's own login.
func (h *e2eHarness) changeComment(in map[string]any) (map[string]any, error) {
	g := h.gh
	id, _ := in["comment_id"].(float64)
	body, hasBody := in["body"].(string)
	user, _ := in["user"].(string)
	if user == "prism" {
		user = e2eBot
	}
	g.mu.Lock()
	c := g.comment(int64(id))
	if c == nil {
		g.mu.Unlock()
		return nil, codeErr{404, "no such comment on the stand-in (or it was deleted)"}
	}
	user = cmp.Or(user, c.User)
	var action string
	var old *string
	switch {
	case in["delete"] == true && c.Kind == "review":
		g.mu.Unlock()
		return nil, codeErr{400, "GitHub can't delete a submitted review: edit or dismiss it"}
	case in["delete"] == true:
		c.Deleted, action = true, "deleted"
		g.touch(c)
	case in["dismiss"] == true && c.Kind != "review":
		g.mu.Unlock()
		return nil, codeErr{400, "only a review can be dismissed"}
	case in["dismiss"] == true:
		c.Event, action = "DISMISSED", "dismissed"
		g.touch(c)
	case hasBody:
		was := c.Body
		c.Body, c.EditedBy, action, old = body, user, "edited", &was
		g.touch(c)
	default:
		g.mu.Unlock()
		return nil, codeErr{400, `say what changes: "body", "delete": true or "dismiss": true`}
	}
	ev, payload := g.commentHook(action, c, user, old)
	cj := g.commentJSON(c)
	g.mu.Unlock()
	return map[string]any{"comment": cj, "webhooks": h.send(ev, payload, e2eHookOptsOf(in))}, nil
}

// setThread resolves or unresolves the thread a review comment is in, as a person (or prism): {"comment_id",
// "resolved": true|false, "user"}.
func (h *e2eHarness) setThread(in map[string]any) (map[string]any, error) {
	g := h.gh
	id, _ := in["comment_id"].(float64)
	user, _ := in["user"].(string)
	if user == "prism" {
		user = e2eBot
	}
	user = cmp.Or(user, "alice")
	g.mu.Lock()
	top := g.comment(int64(id))
	for top != nil && top.InReplyTo != 0 && g.comment(top.InReplyTo) != nil {
		top = g.comment(top.InReplyTo)
	}
	if top == nil || top.Kind != "review_comment" {
		g.mu.Unlock()
		return nil, codeErr{404, "no such review comment on the stand-in"}
	}
	action := "resolved"
	if in["resolved"] == false {
		action = "unresolved"
		top.Resolved, top.ResolvedBy = false, ""
	} else {
		top.Resolved, top.ResolvedBy = true, user
	}
	payload := g.threadHook(action, top, user)
	g.mu.Unlock()
	return map[string]any{"thread": payload["thread"], "webhooks": h.send("pull_request_review_thread", payload, e2eHookOptsOf(in))}, nil
}

// react is a person's reaction on a comment, or its removal. GitHub sends no webhook for either.
func (h *e2eHarness) react(in map[string]any) (map[string]any, error) {
	g := h.gh
	id, _ := in["comment_id"].(float64)
	user, _ := in["user"].(string)
	content, _ := in["content"].(string)
	if user == "prism" {
		user = e2eBot
	}
	user, content = cmp.Or(user, "alice"), cmp.Or(content, "+1")
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.comment(int64(id))
	if c == nil {
		return nil, codeErr{404, "no such comment on the stand-in"}
	}
	same := func(r map[string]any) bool { // the user is a map[string]any before and after a restart
		u, _ := r["user"].(map[string]any)
		return r["content"] == content && u["login"] == user
	}
	if in["remove"] == true {
		c.Reactions = slices.DeleteFunc(c.Reactions, same)
	} else if !slices.ContainsFunc(c.Reactions, same) { // GitHub keeps one of each per person
		c.Reactions = append(c.Reactions, map[string]any{"id": g.id(), "content": content, "user": ghUser(user), "created_at": time.Now().UTC().Format(time.RFC3339)})
	}
	return map[string]any{"comment_id": c.ID, "reactions": len(c.Reactions)}, nil
}

// personReview is a person submitting a review: GitHub then takes them off the requested reviewers.
func (h *e2eHarness) personReview(in map[string]any) (map[string]any, error) {
	g := h.gh
	str := func(k string) string { s, _ := in[k].(string); return s }
	n, _ := in["number"].(float64)
	_, p, err := g.pr(str("repo"), int(n))
	if err != nil {
		return nil, err
	}
	user := cmp.Or(str("user"), "dave")
	g.mu.Lock()
	c := g.addComment(&fakeComment{Kind: "review", Repo: p.Repo, Number: p.Number, Body: str("body"), User: user, Event: cmp.Or(str("state"), "APPROVED"), CommitID: p.HeadSHA})
	p.Asked = slices.DeleteFunc(p.Asked, func(l string) bool { return l == user })
	ev, payload := g.commentHook("submitted", c, user, nil)
	g.mu.Unlock()
	return map[string]any{"review_id": c.ID, "webhooks": h.send(ev, payload, e2eHookOptsOf(in))}, nil
}

// requestReview asks a person or a team to review a pull request, or takes that back.
func (h *e2eHarness) requestReview(in map[string]any) (map[string]any, error) {
	g := h.gh
	str := func(k string) string { s, _ := in[k].(string); return s }
	n, _ := in["number"].(float64)
	_, p, err := g.pr(str("repo"), int(n))
	if err != nil {
		return nil, err
	}
	action, list, who := "review_requested", &p.Asked, str("user")
	ev := map[string]any{"requested_reviewer": ghUser(who)}
	if t := str("team"); t != "" {
		list, who = &p.AskedTeams, t
		ev = map[string]any{"requested_team": map[string]string{"slug": t, "name": t}}
	}
	g.mu.Lock()
	*list = slices.DeleteFunc(*list, func(x string) bool { return x == who })
	if in["remove"] == true {
		action = "review_request_removed"
	} else {
		*list = append(*list, who)
	}
	ev["event"] = action
	p.Events = append(p.Events, ev)
	payload := g.prPayload(action, p, p.Author)
	for _, k := range []string{"requested_reviewer", "requested_team"} {
		if ev[k] != nil {
			payload[k] = ev[k]
		}
	}
	g.mu.Unlock()
	return map[string]any{"webhooks": h.send("pull_request", payload, e2eHookOptsOf(in))}, nil
}

// reopen opens a closed pull request again.
func (h *e2eHarness) reopen(in map[string]any) (map[string]any, error) {
	repo, _ := in["repo"].(string)
	n, _ := in["number"].(float64)
	_, p, err := h.gh.pr(repo, int(n))
	if err != nil {
		return nil, err
	}
	h.gh.mu.Lock()
	if p.State != "closed" || p.Merged {
		h.gh.mu.Unlock()
		return nil, codeErr{409, "only a pull request closed without merging can be reopened"}
	}
	p.State, p.ClosedAt, p.Updated = "open", "", time.Now()
	h.gh.mu.Unlock()
	return map[string]any{"webhooks": h.send("pull_request", h.prHook("reopened", p, p.Author), e2eHookOptsOf(in))}, nil
}

// editPR changes a pull request's title, description or base branch, or turns it into a draft or back
// ({"repo", "number", "title", "body", "base", "draft": true|false, "user"}), and sends the webhook.
func (h *e2eHarness) editPR(in map[string]any) (map[string]any, error) {
	g := h.gh
	repo, _ := in["repo"].(string)
	num, _ := in["number"].(float64)
	user, _ := in["user"].(string)
	_, p, err := g.pr(repo, int(num))
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	action, changes := "edited", map[string]any{}
	if d, ok := in["draft"].(bool); ok {
		p.Draft, action = d, map[bool]string{true: "converted_to_draft", false: "ready_for_review"}[d]
	}
	if t, ok := in["title"].(string); ok && action == "edited" {
		changes["title"] = map[string]any{"from": p.Title}
		p.Title = t
	}
	if b, ok := in["body"].(string); ok && action == "edited" {
		changes["body"] = map[string]any{"from": p.Body}
		p.Body = b
	}
	if b, ok := in["base"].(string); ok && action == "edited" {
		changes["base"] = map[string]any{"ref": map[string]any{"from": cmp.Or(p.BaseRef, "main")}, "sha": map[string]any{"from": p.BaseSHA}}
		p.BaseRef = b
	}
	p.Updated = time.Now()
	payload := g.prPayload(action, p, cmp.Or(user, p.Author))
	if action == "edited" {
		payload["changes"] = changes
	}
	pj := g.prJSON(p)
	g.mu.Unlock()
	return map[string]any{"pull_request": pj, "webhooks": h.send("pull_request", payload, e2eHookOptsOf(in))}, nil
}

// repoEvent does to a repository on the stand-in what GitHub's repository events say ({"repo", "action", "to",
// "user"}): archived, unarchived, renamed or transferred (to the new owner/name; the old name keeps answering, as
// GitHub redirects it), deleted, privatized, publicized. Then the webhook.
func (h *e2eHarness) repoEvent(in map[string]any) (map[string]any, error) {
	g := h.gh
	full, _ := in["repo"].(string)
	action, _ := in["action"].(string)
	to, _ := in["to"].(string)
	user, _ := in["user"].(string)
	g.mu.Lock()
	r := g.repoOf(full)
	if r == nil {
		g.mu.Unlock()
		return nil, codeErr{404, "no such repository on the stand-in: " + full}
	}
	oldFull := r.Full
	var changes map[string]any
	switch action {
	case "archived", "unarchived":
		r.Archived = action == "archived"
	case "privatized", "publicized":
		r.Private = action == "privatized"
	case "deleted":
		delete(g.repos, strings.ToLower(r.Full))
	case "renamed", "transferred":
		oo, on, _ := strings.Cut(oldFull, "/")
		no, _, ok := strings.Cut(to, "/")
		if !ok || g.repoOf(to) != nil || (action == "renamed" && !strings.EqualFold(no, oo)) || (action == "transferred" && strings.EqualFold(no, oo)) {
			g.mu.Unlock()
			return nil, codeErr{400, `"to" is the new owner/name: a free name, the same owner for renamed, another for transferred`}
		}
		if action == "renamed" {
			changes = map[string]any{"repository": map[string]any{"name": map[string]any{"from": on}}}
		} else {
			changes = map[string]any{"owner": map[string]any{"from": map[string]any{"organization": map[string]any{"login": oo, "type": "Organization"}}}}
		}
		delete(g.repos, strings.ToLower(oldFull))
		r.Full = to
		g.repos[strings.ToLower(to)] = r
		for k, v := range g.moved { // an older name follows it too
			if v == strings.ToLower(oldFull) {
				g.moved[k] = strings.ToLower(to)
			}
		}
		g.moved[strings.ToLower(oldFull)] = strings.ToLower(to)
		for k, p := range g.prs {
			if strings.EqualFold(p.Repo, oldFull) {
				delete(g.prs, k)
				p.Repo = to
				g.prs[fakePRKey(to, p.Number)] = p
			}
		}
		for _, c := range g.cs {
			if strings.EqualFold(c.Repo, oldFull) {
				c.Repo = to
			}
		}
	default:
		g.mu.Unlock()
		return nil, codeErr{400, "action is one of archived, unarchived, renamed, transferred, deleted, privatized, publicized"}
	}
	payload := map[string]any{"action": action, "repository": g.repoHookJSON(r, r.Full), "sender": ghUser(cmp.Or(user, "alice")),
		"installation": map[string]any{"id": 11}, "organization": map[string]any{"login": strings.SplitN(r.Full, "/", 2)[0]}}
	if changes != nil {
		payload["changes"] = changes
	}
	g.mu.Unlock()
	return map[string]any{"repo": r.Full, "was": oldFull, "webhooks": h.send("repository", payload, e2eHookOptsOf(in))}, nil
}

// mergeAndTell merges on the stand-in and sends what GitHub sends: the PR closed as merged, and the push to main.
func (h *e2eHarness) mergeAndTell(repo string, num int, files map[string]*string, msg string) (map[string]any, error) {
	before, after, p, err := h.gh.merge(repo, num, files, msg)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"main_before": before, "main_head": after}
	var hooks []any
	r, _ := h.gh.repo(repo)
	if p != nil {
		hooks = append(hooks, h.deliver("pull_request", h.prHook("closed", p, p.Author)))
	}
	hooks = append(hooks, h.deliver("push", map[string]any{"ref": "refs/heads/main", "before": before, "after": after,
		"repository": map[string]any{"full_name": r.Full, "private": r.Private}, "sender": ghUser("alice")}))
	out["webhooks"] = hooks
	return out, nil
}

// closeAndTell closes the PR without merging it, and sends the webhook.
func (h *e2eHarness) closeAndTell(repo string, num int) (map[string]any, error) {
	_, p, err := h.gh.pr(repo, num)
	if err != nil {
		return nil, err
	}
	h.gh.mu.Lock()
	p.State, p.ClosedAt, p.Updated = "closed", time.Now().UTC().Format(time.RFC3339), time.Now()
	h.gh.mu.Unlock()
	return h.deliver("pull_request", h.prHook("closed", p, p.Author)), nil
}

// ---------------- the /__e2e routes ----------------

func (h *e2eHarness) routes(mux *http.ServeMux) {
	j := func(f func(r *http.Request) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			out, err := f(r)
			if err != nil {
				code := 400
				var ce codeErr
				if errors.As(err, &ce) {
					code = ce.code
				}
				writeJSON(w, code, map[string]string{"error": err.Error()})
				return
			}
			if r.Method == "POST" && h.ready.Load() {
				h.saveState()
			}
			writeJSON(w, 200, out)
		}
	}
	readyOnly := func(f func(r *http.Request) (any, error)) func(r *http.Request) (any, error) {
		return func(r *http.Request) (any, error) {
			if !h.ready.Load() {
				return nil, codeErr{503, "still seeding"}
			}
			return f(r)
		}
	}
	decodeIn := func(r *http.Request) (map[string]any, error) {
		in := map[string]any{}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			return nil, codeErr{400, "bad JSON: " + err.Error()}
		}
		return in, nil
	}
	files := func(in map[string]any) map[string]*string {
		m, _ := in["files"].(map[string]any)
		out := map[string]*string{}
		for k, v := range m {
			if s, ok := v.(string); ok {
				out[k] = &s
			} else {
				out[k] = nil
			}
		}
		return out
	}
	mux.HandleFunc("GET /__e2e/info", j(func(*http.Request) (any, error) { return h.info(), nil }))
	mux.HandleFunc("GET /__e2e/calls", j(func(r *http.Request) (any, error) {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		writes := r.URL.Query().Get("writes") == "1"
		pick := func(all []map[string]any) []map[string]any {
			out := []map[string]any{}
			for _, c := range all {
				if writes && !e2eChanges(c) {
					continue
				}
				if c["seq"].(int64) > since {
					cc := map[string]any{}
					for k, v := range c {
						cc[k] = v
					}
					out = append(out, cc)
				}
			}
			return out
		}
		h.gh.mu.Lock()
		gh := pick(h.gh.calls)
		h.gh.mu.Unlock()
		h.mu.Lock()
		md := pick(h.model)
		h.mu.Unlock()
		return map[string]any{"github": gh, "model": md, "next": h.seq.Load()}, nil
	}))
	mux.HandleFunc("GET /__e2e/login", func(w http.ResponseWriter, r *http.Request) {
		as := cmp.Or(r.URL.Query().Get("as"), "admin")
		email := map[string]string{"admin": "admin@acme.test", "member": "member@acme.test", "owner": "owner@acme.test"}[as]
		if email == "" {
			http.Error(w, "as must be admin, member or owner", 400)
			return
		}
		id := randomString(32)
		name := map[string]string{"admin": "Adam Admin", "member": "Mia Member", "owner": "Olivia Owner"}[as]
		if err := saveSession(id, &Session{Email: email, Name: name, Expires: time.Now().Add(sessionTTL)}); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Expires: time.Now().Add(sessionTTL)})
		to := r.URL.Query().Get("to")
		if !strings.HasPrefix(to, "#/") {
			to = "#/reviews"
		}
		http.Redirect(w, r, "/"+to, http.StatusFound)
	})
	mux.HandleFunc("POST /__e2e/push", j(readyOnly(func(r *http.Request) (any, error) {
		in, err := decodeIn(r)
		if err != nil {
			return nil, err
		}
		repo, _ := in["repo"].(string)
		num, _ := in["number"].(float64)
		msg, _ := in["message"].(string)
		p, err := h.gh.push(repo, int(num), files(in), msg)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"head": p.HeadSHA}
		if in["webhook"] != false {
			out["webhook"] = h.deliver("pull_request", h.prHook("synchronize", p, p.Author))
		}
		return out, nil
	})))
	mux.HandleFunc("POST /__e2e/merge", j(readyOnly(func(r *http.Request) (any, error) {
		in, err := decodeIn(r)
		if err != nil {
			return nil, err
		}
		repo, _ := in["repo"].(string)
		num, _ := in["number"].(float64)
		msg, _ := in["message"].(string)
		return h.mergeAndTell(repo, int(num), files(in), msg)
	})))
	mux.HandleFunc("POST /__e2e/pr", j(readyOnly(func(r *http.Request) (any, error) {
		in, err := decodeIn(r)
		if err != nil {
			return nil, err
		}
		repo, _ := in["repo"].(string)
		num, _ := in["number"].(float64)
		str := func(k, def string) string { v, _ := in[k].(string); return cmp.Or(v, def) }
		n := int(num)
		if n == 0 { // the next free number in the repository
			h.gh.mu.Lock()
			n = 1
			for _, p := range h.gh.prs {
				if strings.EqualFold(p.Repo, repo) && p.Number >= n {
					n = p.Number + 1
				}
			}
			h.gh.mu.Unlock()
		}
		fs := map[string]string{}
		for k, v := range files(in) {
			if v != nil {
				fs[k] = *v
			}
		}
		p, err := h.gh.addPR(repo, n, str("branch", fmt.Sprintf("e2e-%d", n)), str("title", "e2e pull request"), str("body", ""), str("author", "alice"), fs)
		if err != nil {
			return nil, err
		}
		return map[string]any{"number": n, "head": p.HeadSHA, "base": p.BaseSHA, "webhook": h.deliver("pull_request", h.prHook("opened", p, p.Author))}, nil
	})))
	mux.HandleFunc("POST /__e2e/close", j(readyOnly(func(r *http.Request) (any, error) {
		in, err := decodeIn(r)
		if err != nil {
			return nil, err
		}
		repo, _ := in["repo"].(string)
		num, _ := in["number"].(float64)
		return h.closeAndTell(repo, int(num))
	})))
	mux.HandleFunc("POST /__e2e/comment", j(readyOnly(func(r *http.Request) (any, error) {
		in, err := decodeIn(r)
		if err != nil {
			return nil, err
		}
		return h.personComment(in)
	})))
	// any signed webhook, sent even with the webhook off: what the first delivery got, and every delivery
	hook := j(readyOnly(func(r *http.Request) (any, error) {
		in, err := decodeIn(r)
		if err != nil {
			return nil, err
		}
		ev, _ := in["event"].(string)
		if ev == "" {
			return nil, codeErr{400, "event is required"}
		}
		o := e2eHookOptsOf(in)
		o.none, o.force = false, true
		sent := h.send(ev, in["payload"], o)
		out := maps.Clone(sent[0])
		out["deliveries"] = sent
		return out, nil
	}))
	mux.HandleFunc("POST /__e2e/hook", hook)
	mux.HandleFunc("POST /__e2e/webhook", hook)
	for path, f := range map[string]func(map[string]any) (map[string]any, error){
		"/__e2e/edit": h.changeComment, "/__e2e/thread": h.setThread, "/__e2e/pr-edit": h.editPR, "/__e2e/repo": h.repoEvent,
		"/__e2e/react": h.react, "/__e2e/review": h.personReview, "/__e2e/request": h.requestReview, "/__e2e/reopen": h.reopen,
	} {
		mux.HandleFunc("POST "+path, j(readyOnly(func(r *http.Request) (any, error) {
			in, err := decodeIn(r)
			if err != nil {
				return nil, err
			}
			return f(in)
		})))
	}
	mux.HandleFunc("GET /__e2e/comments", j(func(r *http.Request) (any, error) {
		q := r.URL.Query()
		num, _ := strconv.Atoi(q.Get("number"))
		h.gh.mu.Lock()
		defer h.gh.mu.Unlock()
		out := []fakeComment{}
		for _, c := range h.gh.cs {
			if (q.Get("repo") == "" || strings.EqualFold(c.Repo, q.Get("repo"))) && (num == 0 || c.Number == num) {
				out = append(out, *c)
			}
		}
		return out, nil
	}))
	mux.HandleFunc("GET /__e2e/mode", j(func(*http.Request) (any, error) { return h.mode(), nil }))
	mux.HandleFunc("POST /__e2e/mode", j(readyOnly(func(r *http.Request) (any, error) {
		in, err := decodeIn(r)
		if err != nil {
			return nil, err
		}
		if v, ok := in["echo"].(bool); ok {
			h.echo.Store(v)
		}
		if v, ok := in["teams"].(bool); ok {
			h.teams.Store(v)
		}
		if v, ok := in["clock_ahead_s"].(float64); ok {
			h.ahead.Store(int64(v))
		}
		if v, ok := in["debounce_ms"].(float64); ok {
			editDebounce = time.Duration(v) * time.Millisecond
		}
		if v, ok := in["webhook"].(bool); ok {
			if err := h.setWebhook(v); err != nil {
				return nil, err
			}
		}
		return h.mode(), nil
	})))
	mux.HandleFunc("POST /__e2e/poll", j(readyOnly(func(r *http.Request) (any, error) {
		in, err := decodeIn(r)
		if err != nil {
			return nil, err
		}
		repo, _ := in["repo"].(string)
		what, _ := in["what"].(string)
		return h.poll(repo, cmp.Or(what, "all"))
	})))
	mux.HandleFunc("GET /__e2e/fail", j(func(*http.Request) (any, error) { return h.failRules(), nil }))
	mux.HandleFunc("POST /__e2e/fail", j(func(r *http.Request) (any, error) {
		var in struct {
			Clear  string          `json:"clear"`
			GitHub []*ghFail       `json:"github"`
			Model  []*e2eModelFail `json:"model"`
			DB     *struct {
				Drop   bool `json:"drop"`
				DownMS int  `json:"down_ms"`
			} `json:"db"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return nil, codeErr{400, "bad JSON: " + err.Error()}
		}
		for _, f := range in.GitHub {
			if f.Path != "" {
				re, err := regexp.Compile(f.Path)
				if err != nil {
					return nil, codeErr{400, "path: " + err.Error()}
				}
				f.re = re
			}
		}
		for _, f := range in.Model {
			if f.Until != "" {
				t, err := time.Parse(time.RFC3339, f.Until)
				if err != nil {
					return nil, codeErr{400, "until: " + err.Error()}
				}
				f.untilTime = t
			} else if f.Mode == "usage_limit" {
				f.untilTime = time.Now().Add(time.Duration(cmp.Or(f.ResetInS, 120) * float64(time.Second)))
			}
		}
		if in.Clear == "all" || in.Clear == "github" {
			h.gh.mu.Lock()
			h.gh.fails = nil
			h.gh.mu.Unlock()
		}
		h.mu.Lock()
		if in.Clear == "all" || in.Clear == "model" {
			h.modelFail = nil
		}
		h.modelFail = append(h.modelFail, in.Model...)
		if (in.Clear == "all" || in.Clear == "db") && h.dbDown != nil {
			h.dbDown()
			h.dbDown = nil
		}
		h.mu.Unlock()
		h.gh.mu.Lock()
		h.gh.fails = append(h.gh.fails, in.GitHub...)
		h.gh.mu.Unlock()
		out := h.failRules()
		if in.DB != nil && (in.DB.Drop || in.DB.DownMS > 0) {
			n, err := h.dropDB(in.DB.DownMS)
			if err != nil {
				return nil, err
			}
			out["db_terminated"] = n
		}
		return out, nil
	}))
	mux.HandleFunc("POST /__e2e/model", j(func(r *http.Request) (any, error) {
		var in struct {
			Pass   string          `json:"pass"`
			Output json.RawMessage `json:"output"`
			Clear  bool            `json:"clear"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return nil, codeErr{400, "bad JSON: " + err.Error()}
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case in.Clear && in.Pass == "":
			h.override = map[string]json.RawMessage{}
		case in.Clear || len(in.Output) == 0:
			delete(h.override, in.Pass)
		default:
			h.override[in.Pass] = in.Output
		}
		return map[string]any{"overrides": h.override}, nil
	}))
	mux.HandleFunc("POST /__e2e/stop", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]bool{"ok": true})
		go func() { time.Sleep(100 * time.Millisecond); os.Exit(0) }()
	})
}

// e2eChanges: a call that changes something on GitHub (a GraphQL mutation, or any REST method but GET).
func e2eChanges(c map[string]any) bool {
	if c["method"] == "GET" {
		return false
	}
	if c["path"] == "graphql" {
		b, _ := c["body"].(map[string]any)
		q, _ := b["query"].(string)
		return strings.HasPrefix(strings.TrimSpace(q), "mutation")
	}
	return true
}

func (h *e2eHarness) mode() map[string]any {
	return map[string]any{"webhook": !h.hookOff.Load(), "echo": h.echo.Load(), "debounce_ms": editDebounce.Milliseconds(),
		"teams": h.teams.Load(), "clock_ahead_s": h.ahead.Load()}
}

// setWebhook turns the webhook off (polling only) or back on. Off: the harness's changes send no webhook, the App's
// webhook reads as inactive, and prism forgets the deliveries it saw (a delivery keeps the webhook "live" for 24
// hours, and polling relaxes while it is). The polls then take their first look, which only sets where they read from,
// so whatever happens next is found by the next POST /__e2e/poll (or the scheduler's own passes).
func (h *e2eHarness) setWebhook(on bool) error {
	h.hookOff.Store(!on)
	if err := updateSettings(func(s *Settings) { s.GitHubApp.HookActive = on }); err != nil {
		return err
	}
	if on {
		return nil
	}
	if err := dbExec(`DELETE FROM webhook_seen`); err != nil {
		return err
	}
	webhookWrites.Lock()
	clear(webhookWrites.m)
	webhookWrites.Unlock()
	editHookStat(func(s *hookStat) { s.LastAt, s.LastEvent = time.Time{}, "" })
	_, err := h.poll("", "first")
	return err
}

// poll runs prism's polls now, for one listed repository or all: "changes" (edited and deleted comments, the
// webhook's fallback), "mentions" (new comments asking prism), "watch" (the watcher's whole pass for the repository:
// pull request states, merges, watched threads, then changes), "all" (watch and mentions). With a live webhook the
// mention poll only moves its cursor, as in prism.
func (h *e2eHarness) poll(repo, what string) (map[string]any, error) {
	if !slices.Contains([]string{"changes", "mentions", "watch", "all", "asks", "first"}, what) {
		return nil, codeErr{400, "what is one of changes, mentions, watch, all, asks"}
	}
	if what == "asks" { // the lesson questions' own job, for every repository
		askPass()
		return map[string]any{"polled": "asks", "next": h.seq.Load()}, nil
	}
	var out []any
	for _, c := range getSettings().Repos {
		if repo != "" && !strings.EqualFold(c.Repo, repo) {
			continue
		}
		o, n := c.repoOwner(), c.repoName()
		res := map[string]any{"repo": c.Repo}
		if what == "changes" || what == "first" {
			if err := pollChanges(o, n); err != nil {
				res["changes_error"] = err.Error()
			}
		}
		if what == "watch" || what == "all" {
			swept.Lock()
			delete(swept.m, repoKey(o, n)) // due now, live webhook or not
			swept.Unlock()
			for _, w := range watchWork() {
				if repoKey(w.Owner, w.Name) == repoKey(o, n) {
					res["watched"] = pollRepo(w)
				}
			}
		}
		if what == "mentions" || what == "all" || what == "first" {
			res["mentions_asked"] = pollMentions(c)
		}
		out = append(out, res)
	}
	if len(out) == 0 {
		return nil, codeErr{404, "no listed repository " + repo}
	}
	return map[string]any{"polled": out, "next": h.seq.Load()}, nil
}

func (h *e2eHarness) failRules() map[string]any {
	h.gh.mu.Lock()
	gh := slices.Clone(h.gh.fails)
	h.gh.mu.Unlock()
	h.mu.Lock()
	md := slices.Clone(h.modelFail)
	down := h.dbDown != nil
	h.mu.Unlock()
	return map[string]any{"github": gh, "model": md, "db_down": down}
}

// dropDB ends every connection prism has to its database (pg_terminate_backend), once or again and again for downMS.
func (h *e2eHarness) dropDB(downMS int) (int, error) {
	kill := func(ctx context.Context) (int, error) {
		c, err := pgx.Connect(ctx, e2eDBURL)
		if err != nil {
			return 0, err
		}
		defer c.Close(ctx)
		var n int
		err = c.QueryRow(ctx, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()`).Scan(&n)
		return n, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	n, err := kill(ctx)
	cancel()
	if err != nil || downMS <= 0 {
		return n, err
	}
	dctx, stop := context.WithTimeout(context.Background(), time.Duration(downMS)*time.Millisecond)
	h.mu.Lock()
	h.dbDown = stop
	h.mu.Unlock()
	go func() {
		defer func() {
			h.mu.Lock()
			h.dbDown = nil
			h.mu.Unlock()
		}()
		for dctx.Err() == nil {
			kill(dctx)
			select {
			case <-dctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	return n, nil
}

// e2eList: a list GitHub sends as [] rather than null.
func e2eList(s []any) []any {
	if s == nil {
		return []any{}
	}
	return s
}
