package main

// Anonymous stats: once about two minutes after start, then every 24 hours, the public build POSTs one small JSON
// document to statsURL, and that is the only connection prism makes to us:
//
//	{"install":"inst_…","version":"1.2.0","os":"linux","arch":"amd64","authors":"6-10","repos":"1-5"}
//
// install is the random id in config install_id; authors is the active PR authors on private repositories (last 30
// days, bots excluded) and repos the listed private repositories, both as a range (statsBucket). Never a name, a
// repository, code, an email or a setting; the address it comes from is the only thing the network adds. The answer
// may name the newest release ({"latest":"x.y.z"}): admins then see that a newer prism is available.
//
// The public build always sends them: there is no setting or environment variable that turns them off. A company
// build (main.licensee set) never sends them. They never block anything: they go on their own goroutine, give up
// after 5 seconds, aren't retried before the next day, and a failure (a firewall that blocks them, say) is logged
// only with PRISM_DEBUG set; prism keeps working. They go through HTTPS_PROXY when one is set.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const releasesURL = "https://github.com/Sumit189/prism/releases"

const (
	statsDefaultURL = "https://analytics.prismreview.dev/v1/ping"
	statsFirstDelay = 2 * time.Minute
	statsEvery      = 24 * time.Hour
)

// What tests change: where the stats go, and how long they wait for an answer.
var (
	statsURL     = statsDefaultURL
	statsTimeout = 5 * time.Second
)

// statsPing is everything the stats send: these six fields, nothing else.
type statsPing struct {
	Install string `json:"install"`
	Version string `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Authors string `json:"authors"`
	Repos   string `json:"repos"`
}

// statsBucket is a count as the range the stats send.
func statsBucket(n int) string {
	switch {
	case n <= 0:
		return "0"
	case n <= 5:
		return "1-5"
	case n <= 10:
		return "6-10"
	case n <= 25:
		return "11-25"
	case n <= 50:
		return "26-50"
	case n <= 100:
		return "51-100"
	default:
		return "101+"
	}
}

// statsEnabled: the stats are sent. Always in the public build; never in a company build.
func statsEnabled() bool { return !companyBuild() }

// statsPayload is what the stats send now, from prism's own database.
func statsPayload(u licenseUsage) (statsPing, error) {
	id, err := installIDErr()
	if err != nil {
		return statsPing{}, err
	}
	return statsPing{Install: id, Version: version, OS: runtime.GOOS, Arch: runtime.GOARCH,
		Authors: statsBucket(u.Authors), Repos: statsBucket(u.PrivateRepos)}, nil
}

// statsState is what the last sends found, kept in config stats so it outlives a restart.
type statsState struct {
	LastSent string `json:"last_sent,omitempty"` // RFC 3339: the last send that was answered with 2xx
	Latest   string `json:"latest,omitempty"`    // the newest release the answer named
}

var statsMem struct {
	sync.Mutex
	loaded bool
	s      statsState
}

// statsStateNow is the state, read from the database the first time; a read that fails is tried again next time.
func statsStateNow() statsState {
	statsMem.Lock()
	defer statsMem.Unlock()
	if !statsMem.loaded && pool() != nil {
		var b []byte
		switch err := dbScan(`SELECT value FROM config WHERE key = 'stats'`, nil, &b); {
		case noRows(err): // never sent
			statsMem.loaded = true
		case err == nil:
			json.Unmarshal(b, &statsMem.s) // one that can't be decoded is written over by the next send
			statsMem.loaded = true
		default:
			debugf("anonymous stats: reading their state: %v", err)
		}
	}
	return statsMem.s
}

func keepStatsState(f func(*statsState)) {
	statsStateNow() // loaded first
	statsMem.Lock()
	defer statsMem.Unlock()
	f(&statsMem.s)
	if err := putConfig("stats", statsMem.s); err != nil {
		debugf("anonymous stats: keeping their state: %v", err)
	}
}

// statsLatest: the newest release the stats' answer named ("" none).
func statsLatest() string { return statsStateNow().Latest }

// sendStats sends the stats once and reads the answer. The default transport honours HTTPS_PROXY.
func sendStats(ctx context.Context) error {
	u, err := licenseUsageNow()
	if err != nil {
		return err
	}
	p, err := statsPayload(u)
	if err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, statsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, statsURL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "prism/"+version)
	resp, err := (&http.Client{Timeout: statsTimeout}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("anonymous stats: the answer was %s", resp.Status)
	}
	latest := ""
	if resp.StatusCode == http.StatusOK {
		var a struct {
			Latest string `json:"latest"`
		}
		if json.Unmarshal(body, &a) == nil {
			latest = latestRelease(a.Latest)
		}
	}
	keepStatsState(func(s *statsState) {
		s.LastSent = time.Now().UTC().Format(time.RFC3339)
		if latest != "" { // a malformed or empty answer changes nothing
			s.Latest = latest
		}
	})
	return nil
}

// statsOnce sends the stats (public build only); a failure is only logged with PRISM_DEBUG.
func statsOnce() {
	if !statsEnabled() {
		return
	}
	if err := sendStats(context.Background()); err != nil {
		debugf("anonymous stats: %v", err)
	}
}

// statsLoop sends the stats first after start, then every every, until ctx ends: startLoops starts it on its own
// goroutine with statsFirstDelay and statsEvery, for as long as prism runs.
func statsLoop(ctx context.Context, first, every time.Duration) {
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			statsOnce()
			t.Reset(every)
		}
	}
}

// statsView is the stats as GET /api/license shows them.
type statsView struct {
	Enabled         bool      `json:"enabled"` // they are sent: the public build
	LastSent        string    `json:"last_sent,omitempty"`
	Latest          string    `json:"latest,omitempty"`
	UpdateAvailable bool      `json:"update_available"` // latest is newer than this prism
	Version         string    `json:"version"`
	URL             string    `json:"url"`     // where they go
	Payload         statsPing `json:"payload"` // exactly what the next send carries, from the counts now
}

func viewStats(u licenseUsage) statsView {
	st := statsStateNow()
	p, err := statsPayload(u)
	if err != nil {
		log.Printf("anonymous stats: the install id: %v", err)
	}
	return statsView{Enabled: statsEnabled(), LastSent: st.LastSent,
		Latest: st.Latest, UpdateAvailable: newerVersion(st.Latest, version), Version: version, URL: statsURL, Payload: p}
}

// ---------- versions ----------

// semver is a parsed x.y.z[-pre][+build].
type semver struct {
	n   [3]int
	pre string
}

// describeSuffix is what git describe adds after the tag: -<commits>-g<hash> when it is past the tag, -dirty with
// local changes (scripts/release.sh names a build so). Such a build is at least the tag's version.
var describeSuffix = regexp.MustCompile(`(-[0-9]+-g[0-9a-f]{4,40})?(-dirty)?$`)

// parseSemver reads "1.2.3", "v1.2.3", "1.2.3-rc.1" or "1.2.3+build", and a git describe name such as
// "v1.2.3-4-gabc1234-dirty" as the tag it names ("1.2.3"); nil for anything else (dev, a commit).
func parseSemver(s string) *semver {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	s = describeSuffix.ReplaceAllString(s, "")
	var v semver
	if i := strings.IndexByte(s, '-'); i >= 0 {
		s, v.pre = s[:i], s[i+1:]
		if v.pre == "" {
			return nil
		}
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return nil
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p == "" || (len(p) > 1 && p[0] == '0') {
			return nil
		}
		v.n[i] = n
	}
	return &v
}

// compareSemver is -1, 0 or 1, by semver's precedence: a pre-release sorts before its release; two pre-releases
// compare identifier by identifier, numbers as numbers (rc.10 after rc.9) and before words, and a shorter list
// first when the rest is equal.
func compareSemver(a, b semver) int {
	if c := slices.Compare(a.n[:], b.n[:]); c != 0 {
		return c
	}
	switch {
	case a.pre == b.pre:
		return 0
	case a.pre == "":
		return 1
	case b.pre == "":
		return -1
	}
	as, bs := strings.Split(a.pre, "."), strings.Split(b.pre, ".")
	for i := range min(len(as), len(bs)) {
		x, xerr := strconv.ParseUint(as[i], 10, 64)
		y, yerr := strconv.ParseUint(bs[i], 10, 64)
		var c int
		switch {
		case xerr == nil && yerr == nil:
			c = cmp.Compare(x, y)
		case xerr == nil: // a number before a word
			c = -1
		case yerr == nil:
			c = 1
		default:
			c = strings.Compare(as[i], bs[i])
		}
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(len(as), len(bs))
}

// newerVersion: latest is a newer release than current. false when either can't be read (a dev build).
func newerVersion(latest, current string) bool {
	l, c := parseSemver(latest), parseSemver(current)
	return l != nil && c != nil && compareSemver(*l, *c) > 0
}

// releaseName is a release as the usage server may name it: x.y.z with at most a short pre-release, nothing else
// (no build metadata, no describe suffix).
var releaseName = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]{1,32})?$`)

// latestRelease is the newest release an answer named, "" when it named none prism takes: a release name
// (releaseName, a leading v allowed) that parses.
func latestRelease(s string) string {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if !releaseName.MatchString(s) || parseSemver(s) == nil {
		return ""
	}
	return s
}

// debugf logs only with PRISM_DEBUG set.
func debugf(format string, args ...any) {
	if os.Getenv("PRISM_DEBUG") != "" {
		log.Printf(format, args...)
	}
}
