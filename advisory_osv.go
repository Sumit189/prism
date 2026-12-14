package main

// Security advisories, part two: OSV.dev (https://osv.dev), free and keyless, which gathers the GitHub Advisory
// Database, the Go vulnerability database, PyPA, RustSec and the other ecosystems' databases. prism sends package
// names and versions only, never code: POST /v1/querybatch says which advisories affect each package@version (ids and
// modified times), GET /v1/vulns/{id} gives one advisory's details.
//
// Cached in Postgres: osv_queries keeps each package@version's answer for osvQueryTTL (6 hours); advisories keeps each
// advisory's record and is fetched again only when OSV reports a newer modified time. Every request goes through
// one global gate: requests are spaced, and a 429 or 5xx pauses all of them (honouring Retry-After, else backing off
// from 30 seconds to 10 minutes), during which callers get errOSVPaused at once instead of waiting.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

var osvBase = "https://api.osv.dev" // a variable so tests point it at a local server

const (
	osvQueryTTL  = 6 * time.Hour
	osvBatchSize = 500
	osvMinGap    = 50 * time.Millisecond
)

var errOSVPaused = errors.New("OSV.dev asked prism to slow down; advisories are checked again shortly")

// OSVVuln is the part of an OSV record prism reads.
type OSVVuln struct {
	ID        string   `json:"id"`
	Modified  string   `json:"modified"`
	Published string   `json:"published,omitempty"`
	Withdrawn string   `json:"withdrawn,omitempty"`
	Aliases   []string `json:"aliases,omitempty"`
	Summary   string   `json:"summary,omitempty"`
	Details   string   `json:"details,omitempty"`
	Severity  []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity,omitempty"`
	Affected []struct {
		Package struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
		Ranges []struct {
			Type   string              `json:"type"`
			Events []map[string]string `json:"events"`
		} `json:"ranges,omitempty"`
		Versions          []string        `json:"versions,omitempty"`
		EcosystemSpecific json.RawMessage `json:"ecosystem_specific,omitempty"`
		DatabaseSpecific  json.RawMessage `json:"database_specific,omitempty"`
	} `json:"affected,omitempty"`
	References []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	} `json:"references,omitempty"`
	DatabaseSpecific json.RawMessage `json:"database_specific,omitempty"`
}

// aliasesIn: the aliases of v that are keys of m.
func (v *OSVVuln) aliasesIn(m map[string]*OSVVuln) []string {
	if v == nil {
		return nil
	}
	var out []string
	for _, a := range v.Aliases {
		if m[a] != nil {
			out = append(out, a)
		}
	}
	return out
}

type osvRef struct {
	ID       string `json:"id"`
	Modified string `json:"modified"`
}

// ----- the gate -----

var osvGate struct {
	sync.Mutex
	next        time.Time
	pausedUntil time.Time
	backoff     time.Duration
}

// osvWait takes the next slot, or says OSV paused prism.
func osvWait(ctx context.Context) error {
	osvGate.Lock()
	now := time.Now()
	if now.Before(osvGate.pausedUntil) {
		osvGate.Unlock()
		return errOSVPaused
	}
	at := osvGate.next
	if at.Before(now) {
		at = now
	}
	osvGate.next = at.Add(osvMinGap)
	osvGate.Unlock()
	if d := time.Until(at); d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// osvPause: OSV answered 429 or 5xx.
func osvPause(retryAfter string) {
	osvGate.Lock()
	defer osvGate.Unlock()
	d := 30 * time.Second
	if osvGate.backoff > 0 {
		d = min(osvGate.backoff*2, 10*time.Minute)
	}
	osvGate.backoff = d
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s > 0 {
		d = min(time.Duration(s)*time.Second, 30*time.Minute)
	}
	osvGate.pausedUntil = time.Now().Add(d)
}

func osvOK() {
	osvGate.Lock()
	osvGate.backoff = 0
	osvGate.Unlock()
}

// osvDo sends one request to OSV and decodes the answer.
func osvDo(ctx context.Context, method, p string, body, out any) error {
	if err := osvWait(ctx); err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(osvBase, "/")+p, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "prism (+https://github.com/Sumit189/prism)")
	res, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("OSV.dev: %w", err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("OSV.dev: %w", err)
	}
	if res.StatusCode == 429 || res.StatusCode >= 500 {
		osvPause(res.Header.Get("Retry-After"))
		return fmt.Errorf("OSV.dev answered %d", res.StatusCode)
	}
	if res.StatusCode == 404 {
		return errOSVNotFound
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("OSV.dev answered %d: %s", res.StatusCode, clipRunes(strings.TrimSpace(string(data)), 200))
	}
	osvOK()
	return json.Unmarshal(data, out)
}

var errOSVNotFound = errors.New("OSV.dev has no such advisory")

// ----- querying, with the cache -----

// osvMatches says, for each dependency key (Dep.key), the advisories affecting it: the full records, withdrawn ones
// left out. Only public dependencies are sent; the caller filters. Cached answers younger than osvQueryTTL are used
// without asking; records are fetched again when their modified time changed.
func osvMatches(ctx context.Context, deps []Dep) (map[string][]*OSVVuln, error) {
	refs := map[string][]osvRef{}
	var ask, cand []Dep
	seen := map[string]bool{}
	var local []Dep // matched here: OSV was asked for the package's every advisory
	for _, d := range deps {
		if d.Private != "" || seen[d.key()] {
			continue
		}
		seen[d.key()] = true
		if osvPackageOnly[d.Eco] {
			local = append(local, d)
			d.Version = ""
			if seen["pkg|"+d.key()] {
				continue
			}
			seen["pkg|"+d.key()] = true
		}
		cand = append(cand, d)
	}
	cached := cachedQueries(cand) // one query for them all
	for _, d := range cand {
		if r, ok := cached[d.key()]; ok {
			refs[d.key()] = r
			continue
		}
		ask = append(ask, d)
	}
	for i := 0; i < len(ask); i += osvBatchSize {
		chunk := ask[i:min(i+osvBatchSize, len(ask))]
		got, err := osvQueryBatch(ctx, chunk)
		if err != nil {
			return nil, err
		}
		for j, d := range chunk {
			refs[d.key()] = got[j]
		}
		storeQueries(chunk, got)
	}
	for _, d := range local { // every advisory of the package; which affect this version is decided below
		pd := d
		pd.Version = ""
		refs[d.key()] = refs[pd.key()]
	}
	for _, d := range local {
		pd := d
		pd.Version = ""
		delete(refs, pd.key())
	}
	// the records: from the cache unless OSV says one changed
	want := map[string]string{}
	for _, rs := range refs {
		for _, r := range rs {
			want[r.ID] = r.Modified
		}
	}
	recs, err := advisoryRecords(ctx, want)
	if err != nil {
		return nil, err
	}
	// a record no database rated (the Go database rates nothing): its GitHub advisory's rating, when OSV returned
	// that one under another query or not at all. Best effort: without it the advisory is shown unrated.
	alias := map[string]string{}
	for _, v := range recs {
		if _, _, rated := severityOf([]*OSVVuln{v}); !rated {
			for _, a := range v.Aliases {
				if strings.HasPrefix(a, "GHSA-") && recs[a] == nil {
					alias[a] = ""
				}
			}
		}
	}
	if len(alias) > 0 {
		if more, _ := advisoryRecords(ctx, alias); len(more) > 0 {
			for id, v := range more {
				recs[id] = v
			}
			for k, rs := range refs {
				eco, rest, _ := strings.Cut(k, "|")
				name, _, _ := strings.Cut(rest, "|")
				for _, r := range rs {
					for _, a := range recs[r.ID].aliasesIn(more) {
						// only a record about the same package: GitHub files some Go advisories under the project
						// that reported them (a stdlib bug as "roadrunner-server/http")
						if !more[a].affects(eco, name) {
							continue
						}
						if !slices.ContainsFunc(refs[k], func(x osvRef) bool { return x.ID == a }) {
							refs[k] = append(refs[k], osvRef{ID: a})
						}
					}
				}
			}
		}
	}
	byKey := map[string]Dep{}
	for _, d := range local {
		byKey[d.key()] = d
	}
	out := map[string][]*OSVVuln{}
	for k, rs := range refs {
		for _, r := range rs {
			v := recs[r.ID]
			if v == nil || v.Withdrawn != "" {
				continue
			}
			if d, ok := byKey[k]; ok && !affectsVersion(d, v) {
				continue
			}
			out[k] = append(out[k], v)
		}
	}
	return out, nil
}

// osvPackageOnly: ecosystems OSV.dev doesn't match by version (it answers nothing for a GitHub Actions tag), so it
// is asked for the package's every advisory and the ranges are compared here.
var osvPackageOnly = map[string]bool{"GitHub Actions": true}

// affects: v has an affected entry for the package.
func (v *OSVVuln) affects(eco, name string) bool {
	if v == nil {
		return false
	}
	for _, af := range v.Affected {
		if af.Package.Ecosystem == eco && samePackage(eco, af.Package.Name, name) {
			return true
		}
	}
	return false
}

// affectsVersion compares d's version with v's ranges and versions. A moving tag (v4, v4.1) points at the newest
// release of its line, so a fix released in that line (4.2.0 for v4) is in it already.
func affectsVersion(d Dep, v *OSVVuln) bool {
	for _, af := range v.Affected {
		if af.Package.Ecosystem != d.Eco || !samePackage(d.Eco, af.Package.Name, d.Name) {
			continue
		}
		if slices.Contains(af.Versions, d.Version) || slices.Contains(af.Versions, "v"+d.Version) {
			return true
		}
		fix, in := fixFor(d.Version, af.Ranges)
		if in == "" {
			continue
		}
		if d.Approx && fix != "" && strings.HasPrefix(fix+".", d.Version+".") {
			continue
		}
		return true
	}
	return false
}

type osvQuery struct {
	Version   string `json:"version,omitempty"`
	PageToken string `json:"page_token,omitempty"`
	Package   struct {
		Name      string `json:"name"`
		Ecosystem string `json:"ecosystem"`
	} `json:"package"`
}

// osvQueryBatch asks POST /v1/querybatch for deps, following next_page_token per query.
func osvQueryBatch(ctx context.Context, deps []Dep) ([][]osvRef, error) {
	out := make([][]osvRef, len(deps))
	qs := make([]osvQuery, len(deps))
	for i, d := range deps {
		qs[i].Version, qs[i].Package.Name, qs[i].Package.Ecosystem = d.Version, d.Name, d.Eco
	}
	idx := make([]int, len(deps))
	for i := range idx {
		idx[i] = i
	}
	for page := 0; len(idx) > 0 && page < 10; page++ {
		var req struct {
			Queries []osvQuery `json:"queries"`
		}
		for _, i := range idx {
			req.Queries = append(req.Queries, qs[i])
		}
		var res struct {
			Results []struct {
				Vulns         []osvRef `json:"vulns"`
				NextPageToken string   `json:"next_page_token"`
			} `json:"results"`
		}
		if err := osvDo(ctx, "POST", "/v1/querybatch", req, &res); err != nil {
			return nil, err
		}
		if len(res.Results) != len(idx) {
			return nil, fmt.Errorf("OSV.dev answered %d results for %d queries", len(res.Results), len(idx))
		}
		var more []int
		for j, r := range res.Results {
			i := idx[j]
			out[i] = append(out[i], r.Vulns...)
			if r.NextPageToken != "" {
				qs[i].PageToken = r.NextPageToken
				more = append(more, i)
			}
		}
		idx = more
	}
	for i := range out {
		if out[i] == nil {
			out[i] = []osvRef{}
		}
	}
	return out, nil
}

// cachedQueries is OSV's answer still fresh in the cache for each of ds, by Dep.key(), in one query.
func cachedQueries(ds []Dep) map[string][]osvRef {
	out := map[string][]osvRef{}
	if len(ds) == 0 {
		return out
	}
	ecos, names, vers := make([]string, len(ds)), make([]string, len(ds)), make([]string, len(ds))
	for i, d := range ds {
		ecos[i], names[i], vers[i] = d.Eco, d.Name, d.Version
	}
	err := dbRows(`SELECT q.ecosystem, q.name, q.version, q.vulns FROM osv_queries q
		JOIN unnest($1::text[], $2::text[], $3::text[]) AS k(e, n, v) ON q.ecosystem = k.e AND q.name = k.n AND q.version = k.v
		WHERE q.fetched_at > now() - $4::interval`,
		[]any{ecos, names, vers, fmt.Sprintf("%d seconds", int(osvQueryTTL.Seconds()))}, func(r pgx.Rows) error {
			var d Dep
			var b []byte
			if err := r.Scan(&d.Eco, &d.Name, &d.Version, &b); err != nil {
				return err
			}
			var rs []osvRef
			if json.Unmarshal(b, &rs) == nil {
				out[d.key()] = rs
			}
			return nil
		})
	if err != nil {
		log.Printf("osv cache: %v", err)
	}
	return out
}

// pruneOSVQueries drops cached OSV answers a day old (they are reused for osvQueryTTL only), so the cache holds the
// versions in use, not every version ever asked about.
func pruneOSVQueries() {
	if err := dbExec(`DELETE FROM osv_queries WHERE fetched_at < now() - interval '1 day'`); err != nil {
		log.Printf("pruning the OSV cache: %v", err)
	}
}

// storeQueries caches OSV's answers for a chunk (rs[i] is ds[i]'s) in one statement.
func storeQueries(ds []Dep, rs [][]osvRef) {
	seen := map[string]bool{} // one row per key: an upsert can't touch a row twice
	var ecos, names, vers, vulns []string
	for i, d := range ds {
		if seen[d.key()] {
			continue
		}
		seen[d.key()] = true
		b, _ := json.Marshal(rs[i])
		ecos, names, vers, vulns = append(ecos, d.Eco), append(names, d.Name), append(vers, d.Version), append(vulns, string(b))
	}
	if len(ecos) == 0 {
		return
	}
	if err := dbExec(`INSERT INTO osv_queries (ecosystem, name, version, vulns, fetched_at)
		SELECT e, n, v, j::jsonb, now() FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) AS k(e, n, v, j)
		ON CONFLICT (ecosystem, name, version) DO UPDATE SET vulns = EXCLUDED.vulns, fetched_at = now()`, ecos, names, vers, vulns); err != nil {
		log.Printf("osv cache: %v", err)
	}
}

// advisoryRecords reads each id's record from the cache, and from OSV when it is missing or its modified time is not
// the one wanted ("" wants whatever is cached). Eight requests at a time.
func advisoryRecords(ctx context.Context, want map[string]string) (map[string]*OSVVuln, error) {
	out := map[string]*OSVVuln{}
	ids := sortedKeys(want)
	if len(ids) == 0 {
		return out, nil
	}
	have := map[string]string{}
	dbRows(`SELECT id, modified, doc FROM advisories WHERE id = ANY($1)`, []any{ids}, func(r pgx.Rows) error {
		var id, mod string
		var b []byte
		if err := r.Scan(&id, &mod, &b); err != nil {
			return err
		}
		var v OSVVuln
		if json.Unmarshal(b, &v) == nil {
			out[id], have[id] = &v, mod
		}
		return nil
	})
	var fetch []string
	for _, id := range ids {
		if m, ok := have[id]; !ok || (want[id] != "" && m != want[id]) {
			fetch = append(fetch, id)
		}
	}
	var mu sync.Mutex
	var firstErr error
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, id := range fetch {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			var v OSVVuln
			err := osvDo(ctx, "GET", "/v1/vulns/"+url.PathEscape(id), nil, &v)
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(err, errOSVNotFound) {
				return
			}
			if err != nil {
				if out[id] == nil && firstErr == nil { // a stale record is better than none
					firstErr = err
				}
				return
			}
			b, _ := json.Marshal(v)
			dbExec(`INSERT INTO advisories (id, modified, doc, fetched_at) VALUES ($1, $2, $3, now())
				ON CONFLICT (id) DO UPDATE SET modified = EXCLUDED.modified, doc = EXCLUDED.doc, fetched_at = now()`, id, v.Modified, string(b))
			out[id] = &v
		}()
	}
	wg.Wait()
	return out, firstErr
}

// ----- one advisory as prism shows it -----

// Advisory is an advisory (several OSV records for one vulnerability, joined by their aliases) affecting one package.
type Advisory struct {
	ID       string   `json:"id"`                // the GitHub advisory id when there is one, else the first id
	Aliases  []string `json:"aliases,omitempty"` // every other id: CVE, GO-, PYSEC-, RUSTSEC-…
	Summary  string   `json:"summary"`
	Details  string   `json:"details,omitempty"` // the first paragraph, clipped
	Severity string   `json:"severity"`          // critical | high | medium | low
	Score    float64  `json:"score,omitempty"`   // CVSS v3 base score, when OSV has a vector
	Rated    bool     `json:"rated"`             // false: no source rated it; medium is prism's guess
	Affected string   `json:"affected,omitempty"`
	Fixed    string   `json:"fixed,omitempty"` // the first version that fixes it for the version in use
	URL      string   `json:"url"`             // osv.dev
	Link     string   `json:"link,omitempty"`  // the advisory itself (GitHub's, or the database's)
	Modified string   `json:"modified,omitempty"`
	// Go's vulnerability database lists the vulnerable packages and functions (ecosystem_specific.imports).
	Imports []GoVulnImport `json:"imports,omitempty"`
}

// ledBy is a copy of the advisory with id (one of its aliases) as its id, and its id among the aliases.
func (a *Advisory) ledBy(id string) *Advisory {
	c := *a
	c.ID, c.URL = id, "https://osv.dev/vulnerability/"+url.PathEscape(id)
	c.Aliases = []string{a.ID}
	for _, x := range a.Aliases {
		if x != id {
			c.Aliases = append(c.Aliases, x)
		}
	}
	slices.Sort(c.Aliases)
	return &c
}

// CVE is the advisory's CVE id, the one people search for ("" when it has none).
func (a *Advisory) CVE() string {
	if strings.HasPrefix(a.ID, "CVE-") {
		return a.ID
	}
	for _, x := range a.Aliases {
		if strings.HasPrefix(x, "CVE-") {
			return x
		}
	}
	return ""
}

// Label names the advisory the way titles and messages do: the CVE first, then the advisory's own id
// ("CVE-2021-23337 / GHSA-35jh-r3h4-6jhm"), or the one id it has.
func (a *Advisory) Label() string {
	if c := a.CVE(); c != "" && c != a.ID {
		return c + " / " + a.ID
	}
	return a.ID
}

type GoVulnImport struct {
	Path    string   `json:"path"`
	Symbols []string `json:"symbols,omitempty"`
}

// groupAdvisories joins records that are the same vulnerability (their ids and aliases meet) into one Advisory for
// the dependency d.
func groupAdvisories(d Dep, vs []*OSVVuln) []*Advisory {
	var groups [][]*OSVVuln
	ids := func(v *OSVVuln) []string { return append([]string{v.ID}, v.Aliases...) }
	for _, v := range vs {
		hit := -1
		for gi, g := range groups {
			for _, o := range g {
				for _, a := range ids(v) {
					if slices.Contains(ids(o), a) {
						hit = gi
					}
				}
			}
		}
		if hit < 0 {
			groups = append(groups, []*OSVVuln{v})
		} else {
			groups[hit] = append(groups[hit], v)
		}
	}
	var out []*Advisory
	for _, g := range groups {
		out = append(out, makeAdvisory(d, g))
	}
	slices.SortFunc(out, func(a, b *Advisory) int {
		if sa, sb := sevOrder[a.Severity], sevOrder[b.Severity]; sa != sb {
			return sa - sb
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

var sevOrder = map[string]int{"critical": 0, "high": 1, "medium": 2, "low": 3}

func makeAdvisory(d Dep, g []*OSVVuln) *Advisory {
	slices.SortFunc(g, func(a, b *OSVVuln) int { return idRank(a.ID) - idRank(b.ID) })
	p := g[0]
	a := &Advisory{ID: p.ID, Modified: p.Modified, URL: "https://osv.dev/vulnerability/" + url.PathEscape(p.ID)}
	all := map[string]bool{}
	for _, v := range g {
		for _, x := range append([]string{v.ID}, v.Aliases...) {
			all[x] = true
		}
		if a.Summary == "" {
			a.Summary = strings.TrimSpace(v.Summary)
		}
		if a.Details == "" {
			a.Details = firstParagraph(v.Details, 600)
		}
		if v.Modified > a.Modified {
			a.Modified = v.Modified
		}
	}
	delete(all, a.ID)
	for x := range all {
		if strings.HasPrefix(x, "BIT-") { // Bitnami's copies of a CVE: noise next to the CVE itself
			delete(all, x)
		}
	}
	a.Aliases = sortedKeys(all)
	if a.Summary == "" {
		a.Summary = clipRunes(firstLine(a.Details), 120)
	}
	if strings.HasPrefix(a.ID, "GHSA-") {
		a.Link = "https://github.com/advisories/" + a.ID
	} else {
		for _, v := range g {
			for _, r := range v.References {
				if r.Type == "ADVISORY" && a.Link == "" {
					a.Link = r.URL
				}
			}
		}
	}
	a.Severity, a.Score, a.Rated = severityOf(g)
	fixes, ranges := []string{}, []string{}
	for _, v := range g {
		for _, af := range v.Affected {
			if af.Package.Ecosystem != d.Eco || !samePackage(d.Eco, af.Package.Name, d.Name) {
				continue
			}
			f, r := fixFor(d.Version, af.Ranges)
			if f != "" {
				fixes = append(fixes, f)
			}
			if r != "" && !slices.Contains(ranges, r) {
				ranges = append(ranges, r)
			}
			if d.Eco == "Go" && len(af.EcosystemSpecific) > 0 {
				var es struct {
					Imports []GoVulnImport `json:"imports"`
				}
				if json.Unmarshal(af.EcosystemSpecific, &es) == nil && len(a.Imports) == 0 {
					a.Imports = es.Imports
				}
			}
		}
	}
	if len(fixes) > 0 {
		slices.SortFunc(fixes, cmpVersion)
		a.Fixed = fixes[0]
	}
	a.Affected = strings.Join(ranges[:min(3, len(ranges))], "; ")
	return a
}

func samePackage(eco, a, b string) bool {
	switch eco {
	case "PyPI":
		return pkgKey("pypi", a) == pkgKey("pypi", b)
	case "npm", "NuGet", "Packagist", "RubyGems", "crates.io", "GitHub Actions":
		return strings.EqualFold(a, b)
	}
	return a == b
}

// idRank: GitHub's advisory first (its id is what people search for), then the ecosystem databases, CVE last.
func idRank(id string) int {
	switch {
	case strings.HasPrefix(id, "GHSA-"):
		return 0
	case strings.HasPrefix(id, "GO-"), strings.HasPrefix(id, "PYSEC-"), strings.HasPrefix(id, "RUSTSEC-"):
		return 1
	case strings.HasPrefix(id, "CVE-"):
		return 3
	}
	return 2
}

func firstParagraph(s string, n int) string {
	s = strings.TrimSpace(s)
	for _, h := range []string{"### ", "## ", "# "} { // GitHub's details open with a heading
		if strings.HasPrefix(s, h) {
			if i := strings.Index(s, "\n"); i >= 0 {
				s = strings.TrimSpace(s[i:])
			}
		}
	}
	if i := strings.Index(s, "\n\n"); i >= 0 {
		s = s[:i]
	}
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n-1]) + "…"
	}
	return s
}

// severityOf: the GitHub advisory's rating, else the CVSS v3 base score, else an ecosystem's own rating; medium,
// unrated, when nobody rated it.
func severityOf(g []*OSVVuln) (sev string, score float64, rated bool) {
	label := ""
	for _, v := range g {
		for _, s := range v.Severity {
			if strings.HasPrefix(s.Type, "CVSS_V3") || strings.HasPrefix(s.Score, "CVSS:3") {
				if sc, ok := cvss3Score(s.Score); ok && sc > score {
					score = sc
				}
			}
		}
		for _, raw := range append([]json.RawMessage{v.DatabaseSpecific}, affectedSpecific(v)...) {
			var ds struct {
				Severity any `json:"severity"`
			}
			if json.Unmarshal(raw, &ds) == nil {
				if s, ok := ds.Severity.(string); ok && label == "" {
					label = normSeverity(s)
				}
			}
		}
	}
	switch {
	case label != "":
		return label, score, true
	case score > 0:
		return scoreSeverity(score), score, true
	}
	return "medium", 0, false
}

func affectedSpecific(v *OSVVuln) []json.RawMessage {
	var out []json.RawMessage
	for _, a := range v.Affected {
		out = append(out, a.DatabaseSpecific, a.EcosystemSpecific)
	}
	return out
}

func normSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return "critical"
	case "high", "important":
		return "high"
	case "moderate", "medium":
		return "medium"
	case "low", "negligible", "informational":
		return "low"
	}
	return ""
}

func scoreSeverity(s float64) string {
	switch {
	case s >= 9:
		return "critical"
	case s >= 7:
		return "high"
	case s >= 4:
		return "medium"
	}
	return "low"
}

// cvss3Score is a CVSS 3.x vector's base score (the specification's formula).
func cvss3Score(vec string) (float64, bool) {
	m := map[string]string{}
	for _, part := range strings.Split(vec, "/") {
		if k, v, ok := strings.Cut(part, ":"); ok {
			m[k] = v
		}
	}
	av := map[string]float64{"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.2}[m["AV"]]
	ac := map[string]float64{"L": 0.77, "H": 0.44}[m["AC"]]
	ui := map[string]float64{"N": 0.85, "R": 0.62}[m["UI"]]
	changed := m["S"] == "C"
	pr := map[string]float64{"N": 0.85, "L": 0.62, "H": 0.27}[m["PR"]]
	if changed {
		pr = map[string]float64{"N": 0.85, "L": 0.68, "H": 0.5}[m["PR"]]
	}
	cia := map[string]float64{"H": 0.56, "L": 0.22, "N": 0}
	c, ok1 := cia[m["C"]]
	i, ok2 := cia[m["I"]]
	a, ok3 := cia[m["A"]]
	if av == 0 || ac == 0 || ui == 0 || pr == 0 || (m["S"] != "U" && !changed) || !ok1 || !ok2 || !ok3 {
		return 0, false
	}
	iss := 1 - (1-c)*(1-i)*(1-a)
	impact := 6.42 * iss
	if changed {
		impact = 7.52*(iss-0.029) - 3.25*math.Pow(iss-0.02, 15)
	}
	expl := 8.22 * av * ac * pr * ui
	if impact <= 0 {
		return 0, true
	}
	if changed {
		return roundUp1(min(1.08*(impact+expl), 10)), true
	}
	return roundUp1(min(impact+expl, 10)), true
}

// roundUp1 is CVSS 3.1's Roundup: the smallest number with one decimal that is at least x.
func roundUp1(x float64) float64 {
	n := int64(math.Round(x * 100000))
	if n%10000 == 0 {
		return float64(n) / 100000
	}
	return float64(n/10000+1) / 10
}

// ----- versions -----

// fixFor reads OSV ranges: the fixed version of the range the version v is in, and that range as text
// (">= 4.0.0, < 4.17.21"). With no range holding v (an enumerated versions list), the smallest fix above v.
func fixFor(v string, ranges []struct {
	Type   string              `json:"type"`
	Events []map[string]string `json:"events"`
}) (fix, text string) {
	var above []string
	for _, r := range ranges {
		if r.Type == "GIT" {
			continue
		}
		intro := ""
		for _, e := range r.Events {
			switch {
			case e["introduced"] != "":
				intro = e["introduced"]
			case e["fixed"] != "" || e["last_affected"] != "":
				end, op := e["fixed"], "<"
				if end == "" {
					end, op = e["last_affected"], "<="
				}
				in := (intro == "0" || cmpVersion(intro, v) <= 0) && (cmpVersion(v, end) < 0 || op == "<=" && cmpVersion(v, end) == 0)
				if in && text == "" {
					text = rangeText(intro, op, end)
					if op == "<" {
						fix = end
					}
				}
				if op == "<" && cmpVersion(end, v) > 0 {
					above = append(above, end)
				}
				intro = ""
			}
		}
		if intro != "" && text == "" && (intro == "0" || cmpVersion(intro, v) <= 0) {
			text = rangeText(intro, "", "")
		}
	}
	if fix == "" && len(above) > 0 {
		slices.SortFunc(above, cmpVersion)
		fix = above[0]
	}
	return fix, text
}

func rangeText(intro, op, end string) string {
	var parts []string
	if intro != "" && intro != "0" {
		parts = append(parts, ">= "+intro)
	}
	if end != "" {
		parts = append(parts, op+" "+end)
	}
	if len(parts) == 0 {
		return "every version"
	}
	return strings.Join(parts, ", ")
}

// cmpVersion compares two versions the way most ecosystems order them: numeric parts as numbers, a pre-release
// ("-rc1", "a1", ".beta") before its release. Exact enough to pick a fix; OSV itself decides what is affected.
func cmpVersion(a, b string) int {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y vpart
		if i < len(pa) {
			x = pa[i]
		} else {
			x = vpart{num: true}
		}
		if i < len(pb) {
			y = pb[i]
		} else {
			y = vpart{num: true}
		}
		if c := x.cmp(y); c != 0 {
			return c
		}
	}
	return 0
}

type vpart struct {
	num bool
	n   int64
	s   string
}

func (x vpart) cmp(y vpart) int {
	switch {
	case x.num && y.num:
		return cmpInt(x.n, y.n)
	case x.num && !y.num: // 1.0.0 > 1.0.0-rc1; 1.0.1 > 1.0.rc
		if x.n == 0 && y.s == "" {
			return 0
		}
		return 1
	case !x.num && y.num:
		return -y.cmp(x)
	}
	return strings.Compare(x.s, y.s)
}

func cmpInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func versionParts(v string) []vpart {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i] // build metadata doesn't order
	}
	var out []vpart
	cur, isNum := "", false
	flush := func() {
		if cur == "" {
			return
		}
		if isNum {
			n, _ := strconv.ParseInt(cur, 10, 64)
			out = append(out, vpart{num: true, n: n})
		} else {
			out = append(out, vpart{s: strings.ToLower(cur)})
		}
		cur = ""
	}
	for _, r := range v {
		d := r >= '0' && r <= '9'
		switch {
		case r == '.' || r == '-' || r == '_':
			flush()
		case cur != "" && d != isNum:
			flush()
			cur, isNum = string(r), d
		default:
			cur, isNum = cur+string(r), d
		}
	}
	flush()
	return out
}
