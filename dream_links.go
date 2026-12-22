package main

// The "links" dreaming switch (Settings → Dreaming): Check repo links. Flag links between repos whose code no longer
// matches, and repos that were renamed or removed. Go only, no model; the same check runs at night, on Run now and
// on every merge into the main branch (for the merged repository, whose edges are exactly its links to the
// repositories joined to it).
//
// For each active edge touching the repository:
//   - the other repository is not listed: once a week per edge GitHub is asked what it is called now (ghRepoName); a
//     rename is flagged and becomes an admin proposal to repoint the link, a repository GitHub can't find one to
//     remove it. A learned, interface or package edge is also flagged for the repository no longer being listed
//     (they only join listed repositories); an admin's link may name any repository GitHub knows;
//   - an interface or package edge: matching runs again (matchEdges); one that no longer matches is flagged, one that
//     matches again is cleared. Only when both repositories' code graphs are fresh: otherwise it is unknown, and the
//     flag stays as it was;
//   - a learned edge older than 180 days with no verified cross-repo finding, no interface match and no paired pull
//     request (both merged into the main branch within a week, on the same branch name or naming each other) in 180
//     days: flagged, and proposed for removal.
//
// The links_seen evidence (linklearn.go) loses its pull requests merged more than 180 days ago. Nothing here deletes,
// repoints or downgrades a link: FlagLink and Propose only; an admin's Keep applies the change (repoint, unlink).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	linkWindow     = 180 * 24 * time.Hour // how far back evidence for a learned link counts
	linkPairWindow = 7 * 24 * time.Hour   // two pull requests merged this close, one in each repository, are a pair
	nameCheckEvery = 7 * 24 * time.Hour   // GitHub is asked for a link's other repository's name at most this often
)

func init() {
	registerDreamPass(&dreamPass{Key: "links", Name: "Check repo links",
		Desc:    "Flag links between repos whose code no longer matches, and repos that were renamed or removed.",
		PerRepo: true, DefaultOn: true, OnMerge: dreamLinksOnMerge, Run: dreamLinksRun})
	// when GitHub was last asked what a link's unlisted repository is called now, and its answer ("" = not found)
	registerDreamSchema(`ALTER TABLE repo_edges ADD COLUMN IF NOT EXISTS name_checked_at timestamptz`)
	registerDreamSchema(`ALTER TABLE repo_edges ADD COLUMN IF NOT EXISTS name_now text NOT NULL DEFAULT ''`)
	registerDreamApply("repoint", applyRepoint)
	registerDreamApply("unlink", applyUnlink)
}

// dreamLinksOnMerge is the instant part, run on every merge into the main branch (Go only, no model).
func dreamLinksOnMerge(ctx context.Context, dc *dreamCtx) error { return checkLinks(dc) }

// dreamLinksRun is the nightly part (and Run now).
func dreamLinksRun(ctx context.Context, dc *dreamCtx) error { return checkLinks(dc) }

// linkRow is an active edge as the check reads it.
type linkRow struct {
	ID          int64
	From, To    string
	Kind, Note  string
	CreatedAt   time.Time
	StaleNights int
	StaleSince  *time.Time
	NameChecked *time.Time
	NameNow     string
}

func activeLinks(repo string) ([]linkRow, error) {
	var out []linkRow
	err := dbRows(`SELECT id, from_repo, to_repo, kind, note, created_at, stale_nights, stale_since, name_checked_at, name_now FROM repo_edges
		WHERE status = 'active' AND (lower(from_repo) = $1 OR lower(to_repo) = $1) ORDER BY id`, []any{strings.ToLower(repo)}, func(r pgx.Rows) error {
		var e linkRow
		if err := r.Scan(&e.ID, &e.From, &e.To, &e.Kind, &e.Note, &e.CreatedAt, &e.StaleNights, &e.StaleSince, &e.NameChecked, &e.NameNow); err != nil {
			return err
		}
		out = append(out, e)
		return nil
	})
	return out, err
}

func checkLinks(dc *dreamCtx) error {
	c, listed := repoConfig(dc.Owner, dc.Name)
	if !listed {
		dc.Say("Not listed in prism: its links are checked from the repositories they join.")
		return nil
	}
	full, self := c.Repo, strings.ToLower(c.Repo)
	want, err := matchEdges(full, !dc.Dry) // matching runs again (a dry run only looks)
	if err != nil {
		return fmt.Errorf("matching interfaces: %w", err)
	}
	names := map[string]bool{}
	for _, r := range getSettings().Repos {
		names[strings.ToLower(r.Repo)] = true
	}
	links, err := activeLinks(full)
	if err != nil {
		return err
	}
	since := time.Now().Add(-linkWindow)
	var flagged, cleared, unknown int
	for _, e := range links {
		other := e.To
		if strings.EqualFold(other, full) {
			other = e.From
		}
		lo := strings.ToLower(other)
		if lo == self {
			continue
		}
		dc.Count("checked", 1)
		what := fmt.Sprintf("%s → %s (%s)", e.From, e.To, e.Kind)
		reason, proof := "", []string(nil)
		switch {
		case !names[lo]:
			// an admin may link any repository GitHub knows (cleanLinks); every other kind needs both listed
			if e.Kind != "admin" {
				reason = other + " is no longer listed in prism"
			}
			canon, gone, known := linkNameNow(dc, e, other)
			switch {
			case known && gone:
				reason = strings.TrimPrefix(reason+"; GitHub can't find "+other, "; ")
				dc.Propose(RuleChange{Op: "unlink", Key: fmt.Sprintf("unlink:%d", e.ID),
					Text: fmt.Sprintf("Remove the link %s: GitHub can't find %s.", what, other),
					Why:  reason, Data: map[string]string{"edge": strconv.FormatInt(e.ID, 10), "kind": e.Kind}})
			case known && !strings.EqualFold(canon, other):
				reason = strings.TrimPrefix(reason+"; GitHub says "+other+" is now "+canon, "; ")
				dc.Propose(RuleChange{Op: "repoint", Key: fmt.Sprintf("repoint:%d:%s", e.ID, strings.ToLower(canon)),
					Text: fmt.Sprintf("Point the link %s at %s: GitHub says %s was renamed.", what, canon, other),
					Why:  reason, Data: map[string]string{"edge": strconv.FormatInt(e.ID, 10), "old": other, "new": canon}})
			}
		case e.Kind == "interface" || e.Kind == "package":
			mine, theirs := dc.Graph, graphFreshness(lo)
			if !mine.Fresh || !theirs.Fresh {
				unknown++
				dc.Note("unknown", what+": a code graph is missing, partial or failed, so prism can't tell whether it still matches")
				continue
			}
			if _, ok := want[[3]string{strings.ToLower(e.From), strings.ToLower(e.To), e.Kind}]; !ok {
				reason = "prism no longer finds this coupling in code"
				if e.Note != "" {
					reason += " (" + e.Note + ")"
				}
				proof = []string{full + " at commit " + shortSHA(mine.Head), other + " at commit " + shortSHA(theirs.Head)}
			}
		case e.Kind == "learned" && e.CreatedAt.Before(since):
			ev, err := learnedEvidence(self, lo, since, want)
			if err != nil { // not "nothing found": a failed or timed-out query flags nothing and proposes nothing
				log.Printf("links: the evidence for %s: %v", what, err)
				unknown++
				dc.Note("unknown", what+": couldn't read the evidence")
				continue
			}
			if ev != "" {
				dc.Note("kept", what+": "+ev)
				break
			}
			reason = "no verified cross-repo finding, interface match or paired pull request in 180 days"
			dc.Propose(RuleChange{Op: "unlink", Key: fmt.Sprintf("unlink:%d:%s", e.ID, e.CreatedAt.UTC().Format("2006-01-02")),
				Text: fmt.Sprintf("Remove the learned link %s: nothing in the last 180 days shows they still depend on each other.", what),
				Why:  reason, Data: map[string]string{"edge": strconv.FormatInt(e.ID, 10), "kind": e.Kind}})
		}
		switch {
		case reason != "":
			flagged++
			if err := dc.FlagLink(e.ID, what+": "+reason); err != nil {
				return err
			}
			if len(proof) > 0 { // FlagLink noted it: the item carries the commits checked
				dc.mu.Lock()
				dc.Section.Items[len(dc.Section.Items)-1].Proof = proof
				dc.mu.Unlock()
			}
		case e.StaleSince != nil || e.StaleNights > 0:
			cleared++
			dc.Note("cleared", what+": matches again")
			if err := dc.ClearLinkFlag(e.ID); err != nil {
				return err
			}
		}
	}
	dropped, err := pruneLinksSeen(dc, self, since)
	if err != nil {
		return err
	}
	if flagged > 0 {
		dc.Count("flagged", flagged)
	}
	if cleared > 0 {
		dc.Count("cleared", cleared)
	}
	if unknown > 0 {
		dc.Count("unknown", unknown)
	}
	if dropped > 0 {
		dc.Count("evidence dropped", dropped)
	}
	sum := fmt.Sprintf("Checked %d %s: %d flagged, %d cleared.", len(links), plural(len(links), "link", "links"), flagged, cleared)
	if unknown > 0 {
		sum += fmt.Sprintf(" %d couldn't be checked: a code graph isn't fresh, or the evidence couldn't be read.", unknown)
	}
	dc.Say(sum)
	return nil
}

// linkNameNow is what GitHub calls a link's other repository now: asked at most once a week per edge, the answer
// kept on the edge. known false: GitHub didn't answer (asked again next time); gone: GitHub can't find it.
func linkNameNow(dc *dreamCtx, e linkRow, other string) (canon string, gone, known bool) {
	if e.NameChecked != nil && time.Since(*e.NameChecked) < nameCheckEvery {
		return e.NameNow, e.NameNow == "", true
	}
	o, n, ok := strings.Cut(other, "/")
	if !ok {
		return "", false, false
	}
	canon, err := ghRepoName(o, n)
	var ae *APIError
	switch {
	case err == nil && canon != "":
	case errors.As(err, &ae) && ae.Status == 404:
		canon, gone = "", true
	default:
		log.Printf("links: the name of %s on GitHub: %v", other, err)
		return "", false, false
	}
	if !dc.Dry {
		if err := dbExec(`UPDATE repo_edges SET name_checked_at = now(), name_now = $2 WHERE id = $1`, e.ID, canon); err != nil {
			log.Printf("links: saving the name of %s: %v", other, err)
		}
	}
	return canon, gone, true
}

// learnedEvidence says what still shows that repositories a and b (lower case) depend on each other since then: an
// interface match, a verified finding of a review of a pull request merged into the main branch that crossed into
// the other, or a paired pull request. "" when nothing does; an error when the database couldn't say. A variable so
// tests can make it fail.
var learnedEvidence = func(a, b string, since time.Time, want map[[3]string][]EdgeEvidence) (string, error) {
	for k := range want {
		if k[0] == a && k[1] == b || k[0] == b && k[1] == a {
			return "their code meets (" + k[2] + ")", nil
		}
	}
	for _, p := range [][2]string{{a, b}, {b, a}} {
		var repo string
		var num int
		err := dbScan(`SELECT r.repo_name, r.number FROM reviews r JOIN pull_requests p ON p.repo = r.repo AND p.number = r.number
			WHERE r.repo = $1 AND p.into_main AND coalesce(p.merged_at, p.settled_at) >= $3
			AND EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.doc->'findings') = 'array' THEN r.doc->'findings' ELSE '[]'::jsonb END) f
				WHERE f->>'status' = 'verified' AND (lower(coalesce(f->>'repo', '')) = $2
					OR lower(coalesce(f->'flow'->'source'->>'repo', '')) = $2 OR lower(coalesce(f->'flow'->'sink'->>'repo', '')) = $2
					OR EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(f->'flow'->'hops') = 'array' THEN f->'flow'->'hops' ELSE '[]'::jsonb END) h
						WHERE lower(coalesce(h->>'repo', '')) = $2)))
			ORDER BY coalesce(p.merged_at, p.settled_at) DESC LIMIT 1`, []any{p[0], p[1], since}, &repo, &num)
		if err == nil {
			return fmt.Sprintf("a verified finding of %s#%d crossed into %s", repo, num, p[1]), nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("findings of %s: %w", p[0], err)
		}
	}
	var pa, pb string
	err := dbScan(`SELECT ra.repo_name || '#' || ra.number, rb.repo_name || '#' || rb.number
		FROM reviews ra JOIN pull_requests pa ON pa.repo = ra.repo AND pa.number = ra.number,
		     reviews rb JOIN pull_requests pb ON pb.repo = rb.repo AND pb.number = rb.number
		WHERE ra.repo = $1 AND rb.repo = $2 AND pa.into_main AND pb.into_main
		AND coalesce(pa.merged_at, pa.settled_at) >= $3 AND coalesce(pb.merged_at, pb.settled_at) >= $3
		AND abs(extract(epoch FROM coalesce(pa.merged_at, pa.settled_at) - coalesce(pb.merged_at, pb.settled_at))) <= $4
		AND ((coalesce(ra.doc->'pr'->>'head_ref', '') <> '' AND ra.doc->'pr'->>'head_ref' = rb.doc->'pr'->>'head_ref')
			OR strpos(lower(coalesce(ra.doc->'pr'->>'body', '') || ' ' || ra.title), $2) > 0
			OR strpos(lower(coalesce(rb.doc->'pr'->>'body', '') || ' ' || rb.title), $1) > 0)
		LIMIT 1`, []any{a, b, since, linkPairWindow.Seconds()}, &pa, &pb)
	if err == nil {
		return fmt.Sprintf("paired pull requests %s and %s", pa, pb), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("paired pull requests of %s and %s: %w", a, b, err)
	}
	return "", nil
}

// pruneLinksSeen drops, from the evidence of pairs with this repository not linked yet (links_seen, linklearn.go),
// pull requests merged more than 180 days ago: two pull requests years apart are not a relationship. A pull request
// prism has no merge time for stays.
func pruneLinksSeen(dc *dreamCtx, self string, since time.Time) (int, error) {
	linkMu.Lock()
	defer linkMu.Unlock()
	seen := linkSeen{PRs: map[string][]string{}}
	getConfig("links_seen", &seen)
	dropped := 0
	for k, refs := range seen.PRs {
		if !slices.Contains(strings.Split(k, "|"), self) {
			continue
		}
		keep := refs[:0:0]
		for _, ref := range refs {
			if at, ok := prMergedAt(ref); ok && at.Before(since) {
				dropped++
				dc.Note("dropped", "Evidence for linking "+strings.ReplaceAll(k, "|", " and ")+" merged more than 180 days ago", "PR "+ref)
				continue
			}
			keep = append(keep, ref)
		}
		if len(keep) == 0 {
			delete(seen.PRs, k)
		} else {
			seen.PRs[k] = keep
		}
	}
	if dropped == 0 || dc.Dry {
		return dropped, nil
	}
	return dropped, putConfig("links_seen", seen)
}

// prMergedAt is when a pull request ("owner/name#12") merged, as prism recorded it.
func prMergedAt(ref string) (time.Time, bool) {
	repo, n, ok := strings.Cut(ref, "#")
	num, err := strconv.Atoi(n)
	if !ok || err != nil {
		return time.Time{}, false
	}
	var at *time.Time
	if err := dbScan(`SELECT coalesce(merged_at, settled_at) FROM pull_requests WHERE repo = $1 AND number = $2`, []any{strings.ToLower(repo), num}, &at); err != nil || at == nil {
		return time.Time{}, false
	}
	return *at, true
}

// ---- what an admin's Keep applies ----

func proposedEdge(c RuleChange) (RepoEdge, error) {
	id, err := strconv.ParseInt(c.Data["edge"], 10, 64)
	if err != nil || id <= 0 {
		return RepoEdge{}, codeErr{400, "this item names no link"}
	}
	e, ok := edgeByID(id)
	if !ok {
		return e, codeErr{404, "this link is gone already"}
	}
	return e, nil
}

// applyRepoint points a link at the new name of its other repository (an admin kept a "renamed" item). When a link
// of the same kind already joins the new pair, the old one is removed instead.
func applyRepoint(owner, name string, c RuleChange, by string) error {
	e, err := proposedEdge(c)
	if err != nil {
		return err
	}
	old, canon := c.Data["old"], c.Data["new"]
	if _, _, ok := parseRepoRef(canon); !ok || old == "" {
		return codeErr{400, "this item names no repository"}
	}
	from, to := e.From, e.To
	switch {
	case strings.EqualFold(from, old):
		from = canon
	case strings.EqualFold(to, old):
		to = canon
	default:
		return codeErr{409, "this link changed since prism asked"}
	}
	if strings.EqualFold(from, to) {
		return codeErr{400, "a repository can't be linked to itself"}
	}
	if es := queryEdges(`WHERE lower(from_repo) = $1 AND lower(to_repo) = $2 AND kind = $3`, strings.ToLower(from), strings.ToLower(to), e.Kind); len(es) > 0 {
		return dbExec(`DELETE FROM repo_edges WHERE id = $1`, e.ID)
	}
	return dbExec(`UPDATE repo_edges SET from_repo = $2, to_repo = $3, stale_nights = 0, stale_since = NULL, stale_reason = '',
		name_checked_at = NULL, name_now = '', updated_at = now() WHERE id = $1`, e.ID, from, to)
}

// applyUnlink removes a link an admin agreed is gone (its repository is, or a learned link nothing shows any more).
func applyUnlink(owner, name string, c RuleChange, by string) error {
	e, err := proposedEdge(c)
	if err != nil {
		return err
	}
	if k := c.Data["kind"]; k != "" && k != e.Kind {
		return codeErr{409, "this link changed since prism asked"}
	}
	return dbExec(`DELETE FROM repo_edges WHERE id = $1`, e.ID)
}
