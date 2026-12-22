package main

// The "explain" switch's Go part: what a repository must follow when a repository it uses changed an interface on
// its main branch, and the pairs of merged pull requests that changed both sides. It reads only what prism stored
// (the code graph, the pull requests merged into the main branch, their reviews' diffs): no network.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	explainFollowDays = "7 days"  // a consumer has this long to follow before it is a one-sided change
	explainScanDays   = "14 days" // the nightly scan re-reads merges this old (a merge dreaming missed is caught)
	explainFollowWin  = 7 * 24 * time.Hour
)

// followKey is one interface a merged change touched and where the consumer uses it.
type followKey struct {
	Kind  string `json:"kind"`             // the provider's kind: http_route, topic_pub, grpc_service, graphql, package_pub, table
	Key   string `json:"key"`              // the provider's key
	At    string `json:"at,omitempty"`     // where the provider has it now, path:line ("" when it is gone)
	Use   string `json:"use"`              // the consumer's key
	UseAt string `json:"use_at"`           // where the consumer uses it, path:line
	How   string `json:"how"`              // changed | removed
	Extra string `json:"detail,omitempty"` // the consumer's detail ("fetch", "subscribes")
}

// explainFollow is one row of edge_cochanges: a merged change in From that To must follow (kind dangling), or the
// pair of merged changes that did (kind pair). status: open (waiting, at most 7 days), followed, missed (a one-sided
// change: To merged nothing that follows), resolved (To no longer uses it).
type explainFollow struct {
	ID         int64       `json:"id"`
	Kind       string      `json:"kind"`
	From       string      `json:"from"`
	FromPR     int         `json:"from_pr"`
	To         string      `json:"to"`
	ToPR       int         `json:"to_pr,omitempty"`
	Keys       []followKey `json:"keys"`
	Status     string      `json:"status"`
	MergedAt   time.Time   `json:"merged_at"`
	FollowedAt *time.Time  `json:"followed_at,omitempty"`
	GapHours   int         `json:"gap_hours,omitempty"`
}

const followCols = `id, kind, from_repo, from_pr, to_repo, coalesce(to_pr, 0), keys, status, merged_at, followed_at, gap_hours`

func cochangesWhere(where string, args ...any) []explainFollow {
	out := []explainFollow{}
	if err := dbRows(`SELECT `+followCols+` FROM edge_cochanges WHERE `+where+` ORDER BY merged_at, id`, args, func(r pgx.Rows) error {
		var f explainFollow
		var keys []byte
		if err := r.Scan(&f.ID, &f.Kind, &f.From, &f.FromPR, &f.To, &f.ToPR, &keys, &f.Status, &f.MergedAt, &f.FollowedAt, &f.GapHours); err != nil {
			return err
		}
		json.Unmarshal(keys, &f.Keys)
		out = append(out, f)
		return nil
	}); err != nil {
		return nil
	}
	return out
}

// explainPRDiff is a merged pull request's diff as prism's newest finished review of it stored it ("" when prism
// never reviewed it). A variable so tests need no review.
var explainPRDiff = func(repo string, num int) string {
	o, n, _ := strings.Cut(repo, "/")
	if r := latestReviewOf(o, n, num); r != nil {
		return string(r.artifact("pr.diff"))
	}
	return ""
}

var mergeOfRe = regexp.MustCompile(`^merge of #(\d+)$`)

// mergedPRNumber is the pull request an on-merge run is for ("merge of #12"), 0 for a push.
func mergedPRNumber(why string) int {
	if m := mergeOfRe.FindStringSubmatch(why); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

type mainMerge struct {
	num int
	at  time.Time
}

// mergedInto is every pull request merged into repo's main branch since since, oldest first.
func mergedInto(repo string, since time.Time) []mainMerge {
	var out []mainMerge
	dbRows(`SELECT number, merged_at FROM pull_requests WHERE repo = $1 AND into_main AND merged_at >= $2 ORDER BY merged_at, number`,
		[]any{strings.ToLower(repo), since}, func(r pgx.Rows) error {
			var p mainMerge
			err := r.Scan(&p.num, &p.at)
			out = append(out, p)
			return err
		})
	return out
}

// providerSide: the kinds a repository offers to others (a table counts where it is defined).
var providerSide = []string{"http_route", "grpc_service", "graphql", "topic_pub", "package_pub", "table"}

// evidenceKind: an edge evidence's kind as the consumer's interface kind.
var evidenceKind = map[string]string{"http": "http_call", "grpc": "grpc_call", "graphql": "graphql_op", "topic": "topic_sub", "package": "package_import", "table": "table"}

// followsOf finds, for a diff merged into provider's main branch, every other listed repository that uses an
// interface the diff changed, with where: an interface of the provider on a line the diff added (its graph is the
// one just built), or a place where a consumer met the provider in a file the diff touched that no longer meets
// anything there (removed or renamed). Keyed by the consumer, as settings spell it. strict: the diff is not the merge
// the graph was just built for (the nightly scan, several merges in one run), so a file it touched isn't enough to
// blame it for what is gone today: it must have removed the line where the provider had it, or the whole file.
func followsOf(provider string, files []*DiffFile, strict bool) map[string][]followKey {
	self := strings.ToLower(provider)
	spell := listedSpelling()
	others := func(r string) bool { _, ok := spell[r]; return ok && r != self }
	added, removed, gone := map[string]map[int]bool{}, map[string]map[int]bool{}, map[string]bool{}
	var paths []string
	for _, f := range files {
		a, rm := changedLines(f)
		added[f.Path] = a
		removed[cmp.Or(f.OldPath, f.Path)] = rm
		paths = appendUniq(paths, f.Path)
		if f.OldPath != "" {
			paths = appendUniq(paths, f.OldPath)
			gone[f.OldPath] = f.OldPath != f.Path
		}
		if f.Status == "deleted" {
			gone[f.Path] = true
		}
	}
	out := map[string][]followKey{}
	seen := map[string]bool{}
	add := func(repo string, k followKey) {
		s := strings.ToLower(repo) + "|" + k.Use + "|" + k.UseAt + "|" + k.Key
		if !seen[s] {
			seen[s] = true
			out[repo] = append(out[repo], k)
		}
	}
	// changed: a provider interface on an added line
	dbRows(`SELECT kind, key, path, line, detail FROM code_ifaces WHERE repo = $1 AND path = ANY($2) AND kind = ANY($3) ORDER BY path, line`,
		[]any{self, paths, providerSide}, func(r pgx.Rows) error {
			var x ifaceRow
			if err := r.Scan(&x.kind, &x.key, &x.path, &x.line, &x.detail); err != nil {
				return err
			}
			if !added[x.path][x.line] || (x.kind == "table" && x.detail != "defines") {
				return nil
			}
			for _, c := range counterparts(x.kind, x.key, others, math.MaxInt32) {
				if x.kind == "table" && c.Detail != "uses" {
					continue
				}
				add(spell[c.Repo], followKey{Kind: x.kind, Key: x.key, At: x.at(), Use: c.Key, UseAt: fmt.Sprintf("%s:%d", c.Path, c.Line), How: "changed", Extra: c.Detail})
			}
			return nil
		})
	// removed: a consumer's match into a touched file that the provider's graph no longer has (only a fresh graph
	// may say something is gone)
	if !graphFreshness(self).Fresh {
		return out
	}
	for _, e := range queryEdges(`WHERE lower(to_repo) = $1 AND kind IN ('interface', 'package') AND status <> 'dismissed'`, self) {
		cons := strings.ToLower(e.From)
		if !others(cons) {
			continue
		}
		for _, ev := range e.Evidence {
			path, line := splitAt(ev.To)
			ck := evidenceKind[ev.Kind]
			if ck == "" || !slices.Contains(paths, path) || strict && !gone[path] && !removed[path][line] {
				continue
			}
			if len(counterparts(ck, ev.Key, func(r string) bool { return r == self }, 1)) > 0 {
				continue // still meets something in the provider
			}
			upath, uline := splitAt(ev.From)
			var still bool
			dbScan(`SELECT EXISTS (SELECT 1 FROM code_ifaces WHERE repo = $1 AND kind = $2 AND key = $3 AND path = $4)`, []any{cons, ck, ev.Key, upath}, &still)
			if !still {
				continue
			}
			kind := counterKind[ck]
			if ck == "table" {
				kind = "table"
			}
			add(spell[cons], followKey{Kind: kind, Key: cmp.Or(ev.ToKey, ev.Key), Use: ev.Key, UseAt: fmt.Sprintf("%s:%d", upath, uline), How: "removed", Extra: ev.Detail})
		}
	}
	return out
}

func splitAt(at string) (string, int) {
	i := strings.LastIndexByte(at, ':')
	if i < 0 {
		return at, 0
	}
	n, _ := strconv.Atoi(at[i+1:])
	return at[:i], n
}

// explainScan is the Go part for one repository: for each pull request merged lately (or the one just merged), what
// its consumers must follow is recorded; items this repository had to follow are checked against what it merged; old
// items become one-sided changes; items whose consumer no longer uses the interface are resolved.
func explainScan(dc *dreamCtx, justMerged int) error {
	repo := dc.Repo
	since := time.Now().Add(-14 * 24 * time.Hour)
	prs := mergedInto(repo, since)
	var unsettled []mainMerge // the merge that woke us, before prism settled which branch it went into
	if justMerged > 0 && !slices.ContainsFunc(prs, func(p mainMerge) bool { return p.num == justMerged }) {
		unsettled = []mainMerge{{num: justMerged, at: time.Now()}}
		prs = append(prs, unsettled...)
	}
	if dc.OnMerge() && justMerged > 0 {
		prs = slices.DeleteFunc(prs, func(p mainMerge) bool { return p.num != justMerged }) // the rest were read before
	}
	asked := 0
	for _, p := range prs {
		diff := explainPRDiff(repo, p.num)
		if diff == "" {
			dc.Count("no diff stored", 1)
			continue
		}
		dc.Count("merges read", 1)
		by := followsOf(repo, parseDiff(diff), p.num != justMerged)
		for _, cons := range sortedKeys(by) {
			keys := by[cons]
			n, err := recordFollow(dc, repo, p, cons, keys)
			if err != nil {
				return err
			}
			if n {
				asked++
				dc.Note("must follow", fmt.Sprintf("%s must follow #%d: %s", cons, p.num, followKeysText(keys)), followProof(repo, p.num, cons, keys)...)
			}
		}
	}
	dc.Count("must follow", asked)
	// what this repository merged against what it had to follow, and what its own merges asked others to follow
	lr := strings.ToLower(repo)
	for _, f := range cochangesWhere(`status = 'open' AND (lower(to_repo) = $1 OR lower(from_repo) = $1)`, lr) {
		var extra []mainMerge
		if strings.EqualFold(f.To, repo) {
			extra = unsettled
		}
		if p, ok := followedBy(f, extra); ok {
			gap := int(math.Abs(p.at.Sub(f.MergedAt).Hours()))
			dc.Note("followed", fmt.Sprintf("%s#%d followed %s#%d (%s)", f.To, p.num, f.From, f.FromPR, followKeysText(f.Keys)),
				fmt.Sprintf("PR %s#%d", f.From, f.FromPR), fmt.Sprintf("PR %s#%d", f.To, p.num))
			dc.Count("followed", 1)
			if !dc.Dry {
				if err := dbExec(`UPDATE edge_cochanges SET kind = 'pair', to_pr = $2, status = 'followed', followed_at = now(), gap_hours = $3 WHERE id = $1`, f.ID, p.num, gap); err != nil {
					return err
				}
			}
		}
	}
	// one-sided: nothing followed within the window
	for _, f := range cochangesWhere(`status = 'open' AND merged_at < now() - $2::interval AND (lower(to_repo) = $1 OR lower(from_repo) = $1)`, lr, explainFollowDays) {
		dc.Note("one-sided", fmt.Sprintf("%s#%d changed %s; %s merged nothing that follows in 7 days", f.From, f.FromPR, followKeysText(f.Keys), f.To),
			followProof(f.From, f.FromPR, f.To, f.Keys)...)
		dc.Count("one-sided", 1)
		if !dc.Dry {
			if err := dbExec(`UPDATE edge_cochanges SET status = 'missed' WHERE id = $1 AND status = 'open'`, f.ID); err != nil {
				return err
			}
		}
	}
	// resolved: the consumer no longer uses any of it (only a fresh graph may say so)
	for _, f := range cochangesWhere(`status IN ('open', 'missed') AND lower(to_repo) = $1`, lr) {
		if !graphFreshness(lr).Fresh || consumerUses(f) {
			continue
		}
		dc.Note("resolved", fmt.Sprintf("%s no longer uses what %s#%d changed", f.To, f.From, f.FromPR), fmt.Sprintf("PR %s#%d", f.From, f.FromPR))
		if !dc.Dry {
			if err := dbExec(`UPDATE edge_cochanges SET status = 'resolved' WHERE id = $1`, f.ID); err != nil {
				return err
			}
		}
	}
	if asked == 0 && dc.Section.Summary == "" && dc.OnMerge() {
		dc.Say("No linked repository uses what this merge changed.")
	}
	return nil
}

// recordFollow stores what cons must follow from provider's pull request p; false when it was recorded before.
func recordFollow(dc *dreamCtx, provider string, p mainMerge, cons string, keys []followKey) (bool, error) {
	if dc.Dry {
		var known bool
		dbScan(`SELECT EXISTS (SELECT 1 FROM edge_cochanges WHERE lower(from_repo) = $1 AND from_pr = $2 AND lower(to_repo) = $3)`,
			[]any{strings.ToLower(provider), p.num, strings.ToLower(cons)}, &known)
		return !known, nil
	}
	b, _ := json.Marshal(keys)
	var id int64
	err := dbScan(`INSERT INTO edge_cochanges (kind, from_repo, from_pr, to_repo, keys, status, merged_at) VALUES ('dangling', $1, $2, $3, $4, 'open', $5)
		ON CONFLICT (lower(from_repo), from_pr, lower(to_repo)) DO NOTHING RETURNING id`, []any{provider, p.num, cons, b, p.at}, &id)
	if noRows(err) {
		return false, nil
	}
	return err == nil, err
}

// followedBy finds the pull request merged into the consumer's main branch within 7 days of the change (before or
// after it) that touched a file where the consumer uses what changed: the closest in time.
func followedBy(f explainFollow, extra []mainMerge) (mainMerge, bool) {
	var best mainMerge
	found := false
	for _, p := range append(mergedInto(f.To, f.MergedAt.Add(-explainFollowWin)), extra...) {
		if p.at.After(f.MergedAt.Add(explainFollowWin)) {
			continue
		}
		diff := explainPRDiff(f.To, p.num)
		if diff == "" || !slices.ContainsFunc(parseDiff(diff), func(d *DiffFile) bool {
			return slices.ContainsFunc(f.Keys, func(k followKey) bool { return touchesUse(d, k) })
		}) {
			continue
		}
		if !found || p.at.Sub(f.MergedAt).Abs() < best.at.Sub(f.MergedAt).Abs() {
			best, found = p, true
		}
	}
	return best, found
}

// touchesUse: the diff changed the consumer's use of a key, not just its file: the line it is on, or a changed line
// naming the key (its last path segment for a route, its last part for a topic, service or package).
func touchesUse(d *DiffFile, k followKey) bool {
	path, line := splitAt(k.UseAt)
	if d.Path != path && d.OldPath != path {
		return false
	}
	added, removed := changedLines(d)
	if added[line] || removed[line] {
		return true
	}
	needle := k.Use
	if _, p, ok := strings.Cut(needle, " "); ok && strings.HasPrefix(p, "/") {
		needle = ""
		for _, seg := range strings.Split(p, "/") {
			if seg != "" && seg != "{}" {
				needle = seg
			}
		}
	} else if i := strings.LastIndexAny(needle, "./:"); i >= 0 && i < len(needle)-1 {
		needle = needle[i+1:]
	}
	if needle == "" {
		return false
	}
	for _, h := range d.Hunks {
		for _, l := range h.Lines {
			if l.T != " " && strings.Contains(l.S, needle) {
				return true
			}
		}
	}
	return false
}

// consumerUses: the consumer's graph still has one of the interfaces the item names, in the file it named.
func consumerUses(f explainFollow) bool {
	for _, k := range f.Keys {
		p, _ := splitAt(k.UseAt)
		var ok bool
		dbScan(`SELECT EXISTS (SELECT 1 FROM code_ifaces WHERE repo = $1 AND key = $2 AND path = $3)`, []any{strings.ToLower(f.To), k.Use, p}, &ok)
		if ok {
			return true
		}
	}
	return false
}

func followKeysText(keys []followKey) string {
	var parts []string
	for _, k := range keys {
		s := "`" + k.Key + "`"
		if k.How == "removed" {
			s += " (removed or renamed)"
		}
		parts = appendUniq(parts, s)
	}
	return strings.Join(parts, ", ")
}

func followProof(provider string, pr int, cons string, keys []followKey) []string {
	out := []string{fmt.Sprintf("PR %s#%d", provider, pr)}
	for _, k := range keys {
		if k.At != "" {
			out = appendUniq(out, provider+":"+k.At)
		}
		out = appendUniq(out, cons+":"+k.UseAt)
	}
	return out
}

// explainLinkedSide: on a merge into a linked repository, this repository's section lists what it must follow
// from that merge.
func explainLinkedSide(dc *dreamCtx) error {
	n := mergedPRNumber(dc.Why)
	if n == 0 {
		return nil
	}
	fs := cochangesWhere(`lower(from_repo) = $1 AND from_pr = $2 AND lower(to_repo) = $3`, strings.ToLower(dc.Merged), n, strings.ToLower(dc.Repo))
	for _, f := range fs {
		dc.Note("must follow", fmt.Sprintf("%s#%d changed %s, which this repository uses", f.From, f.FromPR, followKeysText(f.Keys)), followProof(f.From, f.FromPR, f.To, f.Keys)...)
	}
	dc.Count("must follow", len(fs))
	return nil
}

// followsFor is what a repository must follow, for its page and reviews: open items, and one-sided changes where the
// other side removed or renamed what it uses (a change it kept compatible stops being shown after 7 days).
func followsFor(repo string) []explainFollow {
	fs := cochangesWhere(`lower(to_repo) = $1 AND status IN ('open', 'missed')`, strings.ToLower(repo))
	return slices.DeleteFunc(fs, func(f explainFollow) bool {
		return f.Status == "missed" && !slices.ContainsFunc(f.Keys, func(k followKey) bool { return k.How == "removed" })
	})
}

// mustFollowBlock is the review prompt's part about changes this repository must follow. When the reviewed
// repository is public, changes in a private one (or one GitHub won't say is public) are left out, as its related
// checkouts are (relatedForAudience).
func mustFollowBlock(owner, name string, selfPrivate bool) string {
	var b strings.Builder
	for _, f := range followsFor(owner + "/" + name) {
		if !selfPrivate {
			o, n, _ := strings.Cut(f.From, "/")
			if m, err := repoMetaOf(o, n); err != nil || m.Private {
				continue
			}
		}
		for _, k := range f.Keys {
			what := "changed"
			if k.How == "removed" {
				what = "removed or renamed"
			}
			at := ""
			if k.At != "" {
				at = fmt.Sprintf(" (there at `%s`)", untrustedText(k.At))
			}
			fmt.Fprintf(&b, "- `%s` PR #%d, merged into its main branch %s, %s `%s`%s. This repository uses it as `%s` at `%s`.\n",
				f.From, f.FromPR, f.MergedAt.Format("2006-01-02"), what, untrustedText(k.Key), at, untrustedText(k.Use), untrustedText(k.UseAt))
		}
	}
	return b.String()
}
