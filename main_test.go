package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// testDB is the Postgres the tests use (PRISM_TEST_DATABASE_URL). Each test that calls testHome gets a schema of
// its own in it, dropped afterwards; the rest share one.
var testDB string

// TestMain keeps the suite off the network and away from the developer's credentials: a stand-in for an installed
// GitHub App (githubConnected, and a fake installation token from appTokenFor; the developer's GH_TOKEN and
// GITHUB_TOKEN are dropped, though prism ignores them anyway) and an HTTP client that only reaches loopback test
// servers.
func TestMain(m *testing.M) {
	testDB = os.Getenv("PRISM_TEST_DATABASE_URL")
	if testDB == "" {
		fmt.Fprintln(os.Stderr, "the tests need a Postgres they may create schemas in: set PRISM_TEST_DATABASE_URL (scripts/test.sh starts one with Docker)")
		os.Exit(2)
	}
	os.Unsetenv("PRISM_DATABASE_URL")
	requireIndex = false // most test repositories have no code graph; TestReviewNeedsIndex covers the check
	// stored secrets are encrypted with a key of this run, never the developer's <data>/secret.key
	setSecretKey(testSecretKey())
	cleanup := useTestSchema(nil)
	code := runTests(m)
	cleanup()
	os.Exit(code)
}

func runTests(m *testing.M) int {
	os.Unsetenv("GH_TOKEN")
	os.Unsetenv("GITHUB_TOKEN")
	githubConnected = func() bool { return true }
	appTokenFor = func(string, string) (string, error) { return "test-token-not-real", nil }
	httpc = &http.Client{Transport: loopbackOnly{http.DefaultTransport}}
	enqueueThread = func(j threadJob) { queuedThreads = append(queuedThreads, j) } // never clone or call Claude
	enqueueMention = func(mentionJob) bool { return true }                         // mention tests capture their own
	reactEyes = func(string, string, bool, int64) {}
	postIssueComment = func(string, string, int, string) error { return fmt.Errorf("test: stub postIssueComment") }
	setStatus = func(_, _, _, _, _, _ string) error { return nil }
	postedOnPR = func(string, string, int) (map[string]bool, map[string]string, error) { return nil, nil, nil }
	branchGuarded = func(string, string, string) (bool, error) { return false, nil } // change tests set their own
	fetchPR = func(string, string, int) (*ghPR, error) { return nil, fmt.Errorf("test: stub fetchPR") }
	fetchPRStates = func(string, string, []int) (map[int]ghPRState, error) {
		return nil, fmt.Errorf("test: stub fetchPRStates")
	}
	prStateRefresh = func(string, string, int, prStateRow) {}                     // no background reads that outlive a test's database
	ghDefaultBranch = func(string, string) (string, error) { return "main", nil } // mainbranch tests set their own
	ghBranchExists = func(_, _, b string) (bool, error) { return b == "main", nil }
	claudeCanRestrict = func() bool { return true }
	// the code graph never clones or builds in the background: graph tests build from fixtures themselves
	graphTree = func(o, n string, _ func(string)) (string, string, error) {
		return "", "", fmt.Errorf("test: stub graphTree")
	}
	graphOnMerge = func(string, string, string) {}
	graphCheck = func(string, string) {}
	advisoryOnMerge = func(string, string, string) {}
	advisoryFiles = func(string, string, bool) (string, map[string][]byte, error) {
		return "", nil, fmt.Errorf("test: stub advisoryFiles")
	}
	remoteHead = func(string, string, string) (string, error) { return "", fmt.Errorf("test: stub remoteHead") }
	askKick = func(string, string, int) {} // questions about lessons are posted by the tests that want them (asks_test.go)
	askAsync = func(f func()) { f() }
	// tests run as a company build (no footer, no reminder, no anonymous stats); license_test.go and stats_test.go
	// run as the public build where they need it (asPublic)
	licensee = "prism tests"
	// anonymous stats never leave the machine: a test that sends them points them at its own server
	statsURL = "http://127.0.0.1:1/usage-check-disabled-in-tests"
	repoVisibility = func(string, string) (string, error) { return "", fmt.Errorf("test: stub repoVisibility") }
	return m.Run()
}

var schemaSeq atomic.Int64

// useTestSchema points prism at a new, empty schema in the test database and returns what drops it.
func useTestSchema(t *testing.T) func() {
	name := fmt.Sprintf("t_%d_%d", os.Getpid(), schemaSeq.Add(1))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, testDB)
	if err == nil {
		_, err = admin.Exec(ctx, "CREATE SCHEMA "+name)
		admin.Close(ctx)
	}
	if err == nil {
		u, perr := url.Parse(testDB)
		if perr != nil {
			err = perr
		} else {
			q := u.Query()
			q.Set("search_path", name)
			u.RawQuery = q.Encode()
			err = openDB(ctx, u.String())
		}
	}
	if err != nil {
		if t != nil {
			t.Fatalf("test database: %v", err)
		}
		fmt.Fprintln(os.Stderr, "test database:", err)
		os.Exit(2)
	}
	store.Lock()
	store.m = map[string]*Review{}
	store.Unlock()
	loadSettings()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if c, err := pgx.Connect(ctx, testDB); err == nil {
			c.Exec(ctx, "DROP SCHEMA "+name+" CASCADE")
			c.Close(ctx)
		}
	}
}

// testHome gives the test its own data folder and its own empty database schema.
func testHome(t *testing.T) {
	t.Helper()
	t.Setenv("PRISM_HOME", t.TempDir())
	t.Cleanup(useTestSchema(t))
}

// configText is a config row as Postgres stores it ("" when absent).
func configText(key string) string {
	var s string
	dbScan(`SELECT value::text FROM config WHERE key = $1`, []any{key}, &s)
	return s
}

// docText is one of a repository's documents (rules, archive...).
func docText(o, n, kind string) string {
	s, _ := repoDoc(repoKey(o, n), kind)
	return s
}

// putReview stores a review the way the pipeline does, and keeps it in memory.
func putReview(t *testing.T, rv *Review) {
	t.Helper()
	store.Lock()
	store.m[rv.ID] = rv
	store.Unlock()
	rv.save()
}

type loopbackOnly struct{ next http.RoundTripper }

func (l loopbackOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if ip := net.ParseIP(r.URL.Hostname()); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("test tried to reach %s: stub it", r.URL.Host)
	}
	return l.next.RoundTrip(r)
}

var queuedThreads []threadJob // conversation jobs the watcher scheduled in this test binary

// The data directory holds private checkouts, diffs and Claude transcripts: it is narrowed to this OS user at start
// (an existing 0755 one too), and the scratch files prism writes in a review folder are not group or world readable.
func TestDataDirIsPrivate(t *testing.T) {
	home := filepath.Join(t.TempDir(), "prism")
	t.Setenv("PRISM_HOME", home)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	os.Chmod(home, 0o755)
	ensureDataDir()
	if fi, err := os.Stat(home); err != nil || fi.Mode().Perm() != privDir {
		t.Fatalf("data dir mode: %v %v", fi.Mode().Perm(), err)
	}
	dir := filepath.Join(home, "reviews", "x")
	os.MkdirAll(dir, privDir)
	rawReview{}.save(dir)
	saveReplay(dir, "abc", GateEnv{})
	filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if fi, err := d.Info(); err == nil && fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is readable by others: %v", p, fi.Mode().Perm())
		}
		return nil
	})
}

// The UI's files are checked on every load (no-cache) and an unchanged one comes back as a 304, not the whole file.
func TestUIRevalidates(t *testing.T) {
	h := compress(uiHandler())
	for _, p := range []string{"/", "/app.js", "/style.css"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		tag := w.Header().Get("Etag")
		if w.Code != 200 || tag == "" || w.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s: %d, etag %q, cache %q", p, w.Code, tag, w.Header().Get("Cache-Control"))
		}
		req := httptest.NewRequest("GET", p, nil)
		req.Header.Set("If-None-Match", tag)
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 304 || w.Body.Len() != 0 {
			t.Errorf("%s again: %d, %d bytes", p, w.Code, w.Body.Len())
		}
	}
}
