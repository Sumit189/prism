package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// statsServer is a fake usage endpoint answering with answer (status 200 unless it is a number): it records every
// body it gets. The stats go to it for this test.
func statsServer(t *testing.T, answer func() (int, string)) (*[][]byte, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var got [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ping" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("anonymous stats: %s %s %q", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
		code, body := answer()
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	oldURL := statsURL
	statsURL = srv.URL + "/v1/ping"
	t.Cleanup(func() { statsURL = oldURL })
	resetStatsState(t)
	return &got, &mu
}

// resetStatsState forgets what an earlier test's checks found (each test has its own database).
func resetStatsState(t *testing.T) {
	t.Helper()
	clear := func() { statsMem.Lock(); statsMem.loaded, statsMem.s = false, statsState{}; statsMem.Unlock() }
	clear()
	t.Cleanup(clear)
}

func withVersion(t *testing.T, v string) {
	t.Helper()
	old := version
	version = v
	t.Cleanup(func() { version = old })
}

func TestStatsDefaults(t *testing.T) {
	if statsDefaultURL != "https://analytics.prismreview.dev/v1/ping" || statsFirstDelay != 2*time.Minute || statsEvery != 24*time.Hour || statsTimeout != 5*time.Second {
		t.Fatalf("defaults: %s %v %v %v", statsDefaultURL, statsFirstDelay, statsEvery, statsTimeout)
	}
}

func TestStatsBuckets(t *testing.T) {
	for n, want := range map[int]string{-1: "0", 0: "0", 1: "1-5", 5: "1-5", 6: "6-10", 10: "6-10", 11: "11-25", 25: "11-25",
		26: "26-50", 50: "26-50", 51: "51-100", 100: "51-100", 101: "101+", 5000: "101+"} {
		if got := statsBucket(n); got != want {
			t.Errorf("statsBucket(%d) = %q, want %q", n, got, want)
		}
	}
}

// The check sends exactly the six fields, the counts as ranges, and keeps the newest release the answer names.
func TestStatsPayload(t *testing.T) {
	asPublic(t)
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	withVersion(t, "1.2.0")
	got, mu := statsServer(t, func() (int, string) { return 200, `{"latest":"1.3.0"}` })
	if err := updateSettings(func(s *Settings) {
		s.Repos = []RepoCfg{{Repo: "acme/app", Visibility: "private"}, {Repo: "acme/unknown"}, {Repo: "acme/pubsite", Visibility: "public"}}
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 7; i++ {
		seedReviewBy(t, "acme/app", fmt.Sprintf("dev%d", i), time.Hour)
	}
	seedReviewBy(t, "acme/app", "renovate[bot]", time.Hour)
	for i := 1; i <= 30; i++ {
		seedReviewBy(t, "acme/pubsite", fmt.Sprintf("oss%d", i), time.Hour) // public: never counted
	}

	statsOnce()
	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 1 {
		t.Fatalf("sent %d checks", len(*got))
	}
	var m map[string]any
	if err := json.Unmarshal((*got)[0], &m); err != nil {
		t.Fatalf("body %s: %v", (*got)[0], err)
	}
	want := map[string]any{"install": installID(t), "version": "1.2.0", "os": runtime.GOOS, "arch": runtime.GOARCH, "authors": "6-10", "repos": "1-5"}
	if !maps.Equal(m, want) {
		t.Fatalf("sent %s\nwant  %v", (*got)[0], want)
	}
	for _, leak := range []string{"acme", "dev1", "oss", "@"} {
		if strings.Contains(string((*got)[0]), leak) {
			t.Fatalf("the check carries %q: %s", leak, (*got)[0])
		}
	}

	st := statsStateNow()
	if st.Latest != "1.3.0" || st.LastSent == "" || !strings.Contains(configText("stats"), "1.3.0") {
		t.Fatalf("state: %+v (%s)", st, configText("stats"))
	}
	v := jsonOf(t, do(t, h, "GET", "/api/license", "", tok))
	uc := v["stats"].(map[string]any)
	p := uc["payload"].(map[string]any)
	if uc["enabled"] != true || uc["latest"] != "1.3.0" || uc["update_available"] != true || uc["last_sent"] == nil || uc["url"] != statsURL ||
		!maps.Equal(p, want) || v["authors_30d"] != 7.0 || v["private_repos"] != 2.0 || v["over"] != true {
		t.Fatalf("license view: %v", v)
	}
	if me := jsonOf(t, do(t, h, "GET", "/api/me", "", tok)); !strings.Contains(fmt.Sprint(me["notices"]), "prism 1.3.0 is available") ||
		!strings.Contains(fmt.Sprint(me["notices"]), releasesURL) {
		t.Fatalf("me notices: %v", me["notices"])
	}
}

// An answer that isn't {"latest": x.y.z} changes nothing about the newest release; one that isn't 2xx isn't a send.
func TestStatsAnswers(t *testing.T) {
	asPublic(t)
	authServer(t)
	withVersion(t, "1.2.0")
	answer := 200
	body := `{"latest":"1.4.0"}`
	statsServer(t, func() (int, string) { return answer, body })
	statsOnce()
	if statsLatest() != "1.4.0" {
		t.Fatalf("latest: %q", statsLatest())
	}
	for _, b := range []string{`not json`, `{"latest":"banana"}`, `{"latest":1.5}`, `{}`, ``, `{"latest":"1.5"}`, `{"latest":"1.5.0+build.1"}`, `{"latest":"1.5.0-2-gabc1234"}`} {
		body = b
		statsOnce()
		if statsLatest() != "1.4.0" {
			t.Fatalf("after %q: latest %q", b, statsLatest())
		}
	}
	sent := statsStateNow().LastSent
	answer, body = 500, `{"latest":"9.0.0"}`
	if err := sendStats(t.Context()); err == nil || statsLatest() != "1.4.0" || statsStateNow().LastSent != sent {
		t.Fatalf("a 500: %v, latest %q", err, statsLatest())
	}
	answer, body = 204, ``
	if err := sendStats(t.Context()); err != nil {
		t.Fatalf("a 204: %v", err)
	}
}

func TestStatsVersions(t *testing.T) {
	for _, c := range []struct {
		latest, current string
		newer           bool
	}{
		{"1.2.1", "1.2.0", true}, {"1.10.0", "1.9.9", true}, {"2.0.0", "1.99.99", true}, {"v1.3.0", "v1.2.0", true},
		{"1.2.0", "1.2.0-rc.1", true}, {"1.2.0-rc.2", "1.2.0-rc.1", true}, {"1.2.0+build.5", "1.1.0", true},
		{"1.2.0", "1.2.0", false}, {"1.1.0", "1.2.0", false}, {"1.2.0-rc.1", "1.2.0", false}, {"1.9.0", "1.10.0", false},
		{"", "1.2.0", false}, {"1.2", "1.0.0", false}, {"1.2.3.4", "1.0.0", false}, {"01.2.3", "1.0.0", false}, {"x.y.z", "1.0.0", false},
		{"1.2.3-", "1.0.0", false}, {"9.9.9", "dev", false}, {"9.9.9", "abc1234-dirty", false},
		// a build git describe named is at least its tag
		{"1.2.0", "v1.2.0-3-gabc1234", false}, {"1.2.0", "v1.2.0-dirty", false}, {"1.2.0", "v1.2.0-3-gabc1234-dirty", false},
		{"1.2.1", "v1.2.0-3-gabc1234", true}, {"1.2.0", "v1.2.0-rc.1-2-gdeadbeef", true}, {"1.1.9", "1.2.0-dirty", false},
		// pre-releases compare identifier by identifier, numbers as numbers
		{"1.2.0-rc.10", "1.2.0-rc.9", true}, {"1.2.0-rc.9", "1.2.0-rc.10", false}, {"1.2.0-rc.1", "1.2.0-beta.5", true},
		{"1.2.0-alpha.1", "1.2.0-alpha", true}, {"1.2.0-alpha", "1.2.0-alpha.1", false}, {"1.2.0-alpha.beta", "1.2.0-alpha.1", true},
		{"1.2.0-rc.2", "1.2.0-rc.2", false},
	} {
		if got := newerVersion(c.latest, c.current); got != c.newer {
			t.Errorf("newerVersion(%q, %q) = %v", c.latest, c.current, got)
		}
	}
}

// The usage server's latest is taken only as a plain release name: x.y.z with at most a short pre-release.
func TestLatestRelease(t *testing.T) {
	for in, want := range map[string]string{
		"1.3.0": "1.3.0", " v1.3.0 ": "1.3.0", "1.3.0-rc.1": "1.3.0-rc.1", "10.20.30": "10.20.30",
		"1.3.0+build.5": "", "1.3.0-3-gabc1234": "", "1.3.0-dirty-": "", "1.3": "", "01.3.0": "", "1.3.0-" + strings.Repeat("a", 33): "",
		"1.3.0\n": "1.3.0", "1.3.0 <b>": "", "": "", "banana": "", "1.3.0-rc_1": "",
	} {
		if got := latestRelease(in); got != want {
			t.Errorf("latestRelease(%q) = %q, want %q", in, got, want)
		}
	}
}

// The public build always sends the stats: no setting and no environment variable turns them off, and the settings
// have no such switch.
func TestStatsCannotBeTurnedOff(t *testing.T) {
	asPublic(t)
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	got, mu := statsServer(t, func() (int, string) { return 200, `{}` })
	sent := func() int { mu.Lock(); defer mu.Unlock(); return len(*got) }
	if w := do(t, h, "PUT", "/api/settings", `{"usage_check":false,"usage_check_off":true,"stats":false,"stats_off":true}`, tok); w.Code != 200 {
		t.Fatalf("settings: %d %s", w.Code, w.Body)
	}
	for _, env := range []string{"PRISM_USAGE_CHECK", "PRISM_STATS", "PRISM_TELEMETRY", "DO_NOT_TRACK"} {
		t.Setenv(env, "off")
	}
	statsOnce()
	if sent() != 1 || !statsEnabled() {
		t.Fatalf("the stats were turned off: sent %d", sent())
	}
	for _, body := range []string{do(t, h, "GET", "/api/settings", "", tok).Body.String(), configText("settings")} {
		if strings.Contains(body, "usage_check") || strings.Contains(body, "stats") {
			t.Fatalf("the settings carry a stats switch: %s", body)
		}
	}
	if st := jsonOf(t, do(t, h, "GET", "/api/license", "", tok))["stats"].(map[string]any); st["enabled"] != true {
		t.Fatalf("view: %v", st)
	}
}

// The stats never hold anything up: an endpoint that doesn't answer is given up on after the timeout, the app
// answers meanwhile, and the loop runs on its own after its first delay.
func TestStatsNeverBlocks(t *testing.T) {
	asPublic(t)
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	release := make(chan struct{})
	got, mu := statsServer(t, func() (int, string) { <-release; return 200, `{}` })
	t.Cleanup(func() { close(release) })
	oldT := statsTimeout
	statsTimeout = 300 * time.Millisecond
	t.Cleanup(func() { statsTimeout = oldT })

	done := make(chan struct{})
	start := time.Now()
	go func() { statsOnce(); close(done) }()
	for _, p := range []string{"/api/me", "/api/license", "/api/settings"} {
		if w := do(t, h, "GET", p, "", tok); w.Code != 200 {
			t.Fatalf("GET %s while a check hangs: %d %s", p, w.Code, w.Body)
		}
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the check didn't give up")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the check took %v", d)
	}
	if statsStateNow().LastSent != "" {
		t.Fatal("a check that timed out counted as sent")
	}
	if err := sendStats(t.Context()); err == nil {
		t.Fatal("a hanging endpoint: no error")
	}
	mu.Lock()
	n := len(*got)
	mu.Unlock()
	if n < 1 {
		t.Fatal("the check never reached the endpoint")
	}

	// nothing listening at all: an error, at once
	statsURL = "http://127.0.0.1:1/v1/ping"
	if err := sendStats(t.Context()); err == nil {
		t.Fatal("nothing listening: no error")
	}
}

// The loop sends its first check after its delay, on its own goroutine.
func TestStatsLoop(t *testing.T) {
	asPublic(t)
	authServer(t)
	got, mu := statsServer(t, func() (int, string) { return 200, `{"latest":"0.0.1"}` })
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { statsLoop(ctx, 10*time.Millisecond, time.Hour); close(ended) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("the loop didn't stop")
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for statsStateNow().LastSent == "" {
		if time.Now().After(deadline) {
			t.Fatal("the loop never sent its first check")
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 1 || !slices.Contains([]string{"0.0.1"}, statsLatest()) {
		t.Fatalf("sent %d, latest %q", len(*got), statsLatest())
	}
}
