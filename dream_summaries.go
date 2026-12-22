package main

// The "summaries" dreaming switch (Settings → Dreaming): Refresh repo summaries. Re-read repos whose summary is out
// of date. Summaries you wrote yourself stay.
//
// The description of a repository (index.go: its summary, which every review reads as the repository's role, its
// modules, what it exposes and what it calls) is refreshed on merge only when a merge changes enough
// (graph_merge.go descDecision). A quiet repository, or one that changes a little at a time, keeps an old one. Each
// night this switch:
//
//  1. Asks for a full code graph rebuild, once a week, while the graph stays partial: incremental builds keep the
//     partial flag of the build before them (graph.go), so only a full one can clear it. No model.
//  2. Re-indexes the repository when its description is out of date by age alone: the main branch moved past the
//     commit it describes, and it is older than summaryMaxAge. The on-merge rules still hold: never a repository's
//     first index (an admin's Index now writes that), at most once in 12 hours, never over the monthly budget, and
//     only while "Keep the index up to date" is on for the repository. The model runs through dc.Model (read-only,
//     within dreaming's money caps); Go checks every file it cites and drops what doesn't exist.
//  3. Keeps a role a person wrote (the role lock, dream_summaries_role.go): the rest of the description is updated,
//     and an admin is asked in the learnings chat whether prism's new summary should replace theirs.
//
// What it read, refreshed, refused and why, with what it cost, is its section of the dreaming report. Its own state
// (when it last asked for a full rebuild) is the repository's repo_docs kind "dream_summaries".

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	summaryMaxAge  = 7 * 24 * time.Hour // a description older than this is refreshed once the main branch moved
	graphFullEvery = 7 * 24 * time.Hour // how often a stuck partial graph is rebuilt whole
)

func init() {
	registerDreamPass(&dreamPass{Key: "summaries", Name: "Refresh repo summaries",
		Desc:  "Re-read repos whose summary is out of date. Summaries you wrote yourself stay.",
		Model: true, PerRepo: true, DefaultOn: true, Run: dreamSummariesRun, Digest: dreamSummariesDigest})
}

// summariesState is the switch's own memory for one repository (repo_docs kind "dream_summaries").
type summariesState struct {
	FullAt string `json:"full_at,omitempty"` // when it last asked for a full graph rebuild (RFC 3339)
}

func loadSummariesState(key string) summariesState {
	var s summariesState
	getRepoJSON(key, "dream_summaries", &s)
	return s
}

// summaryDue is descDecision's age-only trigger: the description is refreshed without a big merge when the main
// branch moved past the commit it describes and it is older than summaryMaxAge, with the same 12-hour gap and budget
// check, and never before the first index.
func summaryDue(ix *RepoIndex, st *GraphState, now time.Time) (bool, string) {
	if ix == nil {
		return false, "Not refreshed: the repository has no description yet; an admin's first Index now writes it."
	}
	if st == nil || st.Head == "" {
		return false, "Not refreshed: there is no code graph yet, so prism can't tell whether the code moved."
	}
	if ix.Head == st.Head {
		return false, "Up to date: the description is of the main branch's head, " + shortSHA(st.Head) + "."
	}
	at, err := time.Parse(time.RFC3339, ix.IndexedAt)
	if err == nil && now.Sub(at) < summaryMaxAge {
		return false, fmt.Sprintf("Not refreshed: the main branch moved since the description was written, but it is only %s old; it is refreshed once it is %d days old.",
			ageWords(now.Sub(at)), int(summaryMaxAge.Hours()/24))
	}
	reason := fmt.Sprintf("the main branch moved from %s to %s", orDash(shortSHA(ix.Head)), shortSHA(st.Head))
	if err == nil {
		reason += fmt.Sprintf(" since the description was written %s ago", ageWords(now.Sub(at)))
	}
	if last := st.DescRefreshedAt; last != nil && now.Sub(*last) < descMinGap {
		return false, fmt.Sprintf("Not refreshed yet (%s): it was refreshed %s ago; at most once in %d hours.", reason, now.Sub(*last).Round(time.Minute), int(descMinGap.Hours()))
	}
	if why := overBudget(); why != "" {
		return false, "Not refreshed (" + reason + "): " + why
	}
	return true, reason
}

// graphRebuildDue: the code graph is partial, didn't fail lately, isn't being built, and dreaming didn't ask for a
// full rebuild in the last week.
func graphRebuildDue(st *GraphState, last string, now time.Time) (bool, string) {
	if st == nil || st.BuiltAt == nil || !st.Partial {
		return false, ""
	}
	if st.ErrorAt != nil && now.Sub(*st.ErrorAt) < 6*time.Hour {
		return false, "The code graph is partial, and its last build failed lately: no full rebuild tonight."
	}
	if t, err := time.Parse(time.RFC3339, last); err == nil && now.Sub(t) < graphFullEvery {
		return false, fmt.Sprintf("The code graph is partial; a full rebuild was asked for %s ago (once a week while it stays partial).", ageWords(now.Sub(t)))
	}
	if graphRunning(st.Repo) != nil {
		return false, "The code graph is partial; a build is running, so no full rebuild tonight."
	}
	why := "the code graph is partial"
	if st.PartialNote != "" {
		why += " (" + st.PartialNote + ")"
	}
	return true, why
}

func ageWords(d time.Duration) string {
	if days := int(d.Hours() / 24); days >= 1 {
		return fmt.Sprintf("%d %s", days, plural(days, "day", "days"))
	}
	h := int(d.Hours())
	return fmt.Sprintf("%d %s", h, plural(h, "hour", "hours"))
}

// dreamSummariesDigest is everything the switch decides on: a night where none of it changed skips it.
func dreamSummariesDigest(dc *dreamCtx) string {
	c, ok := repoConfig(dc.Owner, dc.Name)
	if !ok {
		return "unlisted"
	}
	key, now := repoKey(dc.Owner, dc.Name), time.Now()
	ix, st := loadIndex(dc.Owner, dc.Name), loadGraphState(key)
	due, _ := summaryDue(ix, st, now)
	rebuild, _ := graphRebuildDue(st, loadSummariesState(key).FullAt, now)
	var ixHead, ixAt, stHead string
	if ix != nil {
		ixHead, ixAt = ix.Head, ix.IndexedAt
	}
	if st != nil {
		stHead = st.Head
	}
	return sha(fmt.Sprint(c.KeepIndex, c.Role, c.RoleLocked, ixHead, ixAt, stHead, due, rebuild))
}

// dreamSummariesRun is the nightly part.
func dreamSummariesRun(ctx context.Context, dc *dreamCtx) error {
	c, ok := repoConfig(dc.Owner, dc.Name)
	if !ok {
		dc.Say("Not a listed repository: it has no description to refresh.")
		return nil
	}
	if !c.KeepIndex {
		dc.Say("“Keep the index up to date” is off for this repository: its description stays as it is.")
		return nil
	}
	key := repoKey(dc.Owner, dc.Name)
	if !dc.Dry && !dc.OnMerge() { // on merge the graph was just built
		dc.RefreshGraph(ctx)
	}
	st := loadGraphState(key)
	dc.Count("checked", 1)
	var said []string
	if due, why := graphRebuildDue(st, loadSummariesState(key).FullAt, time.Now()); due {
		said = append(said, summariesRebuild(dc, why))
	} else if why != "" {
		said = append(said, why)
	}
	ix := loadIndex(dc.Owner, dc.Name)
	due, why := summaryDue(ix, st, time.Now())
	if !due {
		dc.Say(strings.Join(append(said, why), " "))
		return nil
	}
	if dc.Dry {
		dc.Note("would refresh", "Would refresh the description: "+why+".", "commit "+shortSHA(st.Head))
		dc.Say(strings.Join(append(said, "Would refresh the description: "+why+"."), " "))
		return nil
	}
	s, err := summariesRefresh(ctx, dc, c, ix, why)
	if s != "" {
		said = append(said, s)
	}
	dc.Say(strings.Join(said, " "))
	return err
}

// summariesRebuild asks for a full rebuild of a partial code graph (in the background: the description doesn't
// wait for it) and remembers when, so it is asked at most once a week.
func summariesRebuild(dc *dreamCtx, why string) string {
	if dc.Dry {
		dc.Note("would rebuild", "Would rebuild the code graph whole: "+why+".")
		return "Would rebuild the code graph whole: " + why + "."
	}
	startGraph(dc.Owner, dc.Name, graphOpts{Full: true, Reason: "dreaming: a full rebuild, the graph was partial"})
	if err := putRepoJSON(repoKey(dc.Owner, dc.Name), "dream_summaries", summariesState{FullAt: time.Now().Format(time.RFC3339)}); err != nil {
		dc.Refuse("remembering the full rebuild", err.Error())
	}
	dc.Count("rebuilt", 1)
	dc.Note("rebuilt", "Asked for a full rebuild of the code graph: "+why+". Incremental builds keep the partial flag; only a full one can clear it.")
	return "Asked for a full rebuild of the code graph: " + why + "."
}

// summariesRefresh re-indexes the repository through dreaming's model call, checks what the model cited, and saves
// it as an index is saved (the role lock holds). It says what it did, for the section's summary.
func summariesRefresh(ctx context.Context, dc *dreamCtx, c RepoCfg, old *RepoIndex, why string) (string, error) {
	full := c.Repo
	k := strings.ToLower(full)
	indexing.Lock() // one index of a repository at a time, whoever started it
	if indexing.m[k].State == "running" {
		indexing.Unlock()
		return "Not refreshed: an index of this repository is running already.", nil
	}
	indexing.m[k] = IndexState{State: "running", Started: time.Now().Format(time.RFC3339), Step: "checkout"}
	indexing.Unlock()
	var err error
	defer func() {
		st := IndexState{}
		var broke errDreamMoney
		var paused errDreamPaused
		if err != nil && !errors.As(err, &broke) && !errors.As(err, &paused) {
			st = IndexState{State: "error", Error: err.Error()}
		}
		indexing.Lock()
		indexing.m[k] = st
		indexing.Unlock()
	}()
	dir, head, terr := dc.Tree() // a repository too large for an automatic checkout is refused here, and says so
	if terr != nil {
		err = fmt.Errorf("couldn't check out the main branch: %w", terr)
		return "", err
	}
	select {
	case indexSem <- struct{}{}:
	case <-ctx.Done():
		err = ctx.Err()
		return "", err
	}
	defer func() { <-indexSem }()
	noteIndex(full, "read", "")
	var out RepoIndex
	stats := &RunStats{}
	err = dc.Model(ctx, ModelRun{Prompt: summariesPrompt(dc, c, old, head), Schema: indexSchema, Dir: dir, MaxTurns: 60,
		Timeout: 15 * time.Minute, MaxBudgetUSD: 3, Effort: "medium", Stats: stats, Activity: func(a string) { noteIndex(full, "", a) }}, &out)
	noteIndex(full, "save", "")
	if err != nil {
		return "", err
	}
	ix := cleanIndex(out, full)
	if refused := checkIndexPaths(dc, dir, head, ix); refused != "" {
		dc.Refuse("the new description", refused)
		return "Not refreshed: " + refused, nil
	}
	ix.Head, ix.IndexedAt, ix.By, ix.Stats = head, time.Now().Format(time.RFC3339), "prism (dreaming)", stats
	kept, serr := saveIndex(dc.Owner, dc.Name, ix)
	if serr != nil {
		err = serr
		return "", err
	}
	syncSuggestedEdges(full, ix)
	note := "Refreshed by dreaming: " + why + "."
	if e := dbExec(`INSERT INTO graph_state (repo, desc_note, desc_at, desc_refreshed_at) VALUES ($1, $2, now(), now())
		ON CONFLICT (repo) DO UPDATE SET desc_note = EXCLUDED.desc_note, desc_at = now(), desc_refreshed_at = now()`, k, clipRunes(note, 600)); e != nil {
		dc.Refuse("recording the refresh on the code graph", e.Error())
	}
	dc.Count("refreshed", 1)
	proof := "commit " + shortSHA(head)
	dc.Note("refreshed", fmt.Sprintf("Refreshed the description: %s ($%.2f).", why, costOf(stats)), proof)
	noteIndexChanges(dc, old, ix, proof)
	said := fmt.Sprintf("Refreshed the description at %s: %s.", shortSHA(head), why)
	if kept != "" && kept != ix.Summary {
		dc.Note("kept", "Kept the summary a person wrote: “"+kept+"”.")
		dc.Propose(RuleChange{Op: "role", Key: "role:" + sha(kept), Old: kept, Text: ix.Summary, Data: map[string]string{"summary": ix.Summary},
			Why:   fmt.Sprintf("prism read the code again at %s. Reviews read this summary as what lives in %s; a person wrote the current one, so prism asks before replacing it.", shortSHA(head), full),
			Proof: []string{proof}})
		said += " Kept the summary a person wrote, and asked an admin whether to use prism's new one."
	}
	return said, nil
}

// summariesPrompt wraps the index prompt with the description being refreshed (the model checks it, it doesn't
// trust it) and, when a person wrote the role, that role as context.
func summariesPrompt(dc *dreamCtx, c RepoCfg, old *RepoIndex, head string) string {
	var prev strings.Builder
	fmt.Fprintf(&prev, "summary: %s\n", old.Summary)
	if len(old.Stack) > 0 {
		fmt.Fprintf(&prev, "stack: %s\n", strings.Join(old.Stack, ", "))
	}
	for _, m := range old.Modules {
		fmt.Fprintf(&prev, "module %s (%s): %s\n", m.Name, m.Path, m.Purpose)
	}
	indexLines(&prev, old, "", max(len(old.Exposes), len(old.Calls)))
	role := ""
	if roleLocked(c, old) {
		role = "A person wrote the one-line summary reviews read for this repository; prism keeps it, and an admin decides whether yours replaces it. Write your own summary from the code anyway:\n<role>\n" + untrustedText(c.Role) + "\n</role>"
	}
	return fill(prompt("dream_summaries.md"), map[string]string{"repo": dc.Repo, "from": orDash(shortSHA(old.Head)), "to": shortSHA(head),
		"indexed_at": old.IndexedAt, "previous": untrustedText(strings.TrimSpace(prev.String())), "role": role, "index": indexPrompt(dc.Owner, dc.Name)})
}

var lineSuffix = regexp.MustCompile(`(:\d+)+$`)

// pathInTree: a path the model cited is a file or folder in the checkout. A ":12" line and a trailing "/" are
// dropped; anything outside the checkout is not there.
func pathInTree(dir, p string) bool {
	p = strings.TrimSuffix(strings.TrimPrefix(lineSuffix.ReplaceAllString(strings.TrimSpace(p), ""), "./"), "/")
	if p == "" || p == "." {
		return true
	}
	p = filepath.FromSlash(strings.TrimPrefix(p, "/"))
	if !filepath.IsLocal(p) {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, p))
	return err == nil
}

// checkIndexPaths is Go's check of a refreshed description: every module, interface and call must name a file or
// folder that exists on the main branch, or it is dropped (and listed as refused). A description with no summary,
// or whose every cited path is missing (the model didn't read the code), is refused whole: the reason, or "".
func checkIndexPaths(dc *dreamCtx, dir, head string, ix *RepoIndex) string {
	if ix.Summary == "" {
		return "the model wrote no summary; the description stays as it was."
	}
	at := " on the main branch at " + shortSHA(head)
	cited, missing, gone := 0, 0, map[string]bool{}
	check := func(what, path string) bool {
		if strings.TrimSpace(path) == "" {
			return true
		}
		cited++
		if pathInTree(dir, path) {
			return true
		}
		missing++
		dc.Refuse(what, "it cites "+path+", which is not"+at)
		return false
	}
	ix.Modules = slices.DeleteFunc(ix.Modules, func(m IndexModule) bool {
		gone[m.Name] = !check("module "+m.Name, m.Path)
		return gone[m.Name]
	})
	for i := range ix.Modules {
		ix.Modules[i].Uses = slices.DeleteFunc(ix.Modules[i].Uses, func(u string) bool { return gone[u] })
	}
	ix.Exposes = slices.DeleteFunc(ix.Exposes, func(e IndexIface) bool { return !check("exposes "+e.Kind+" "+e.Name, e.Path) })
	ix.Calls = slices.DeleteFunc(ix.Calls, func(c IndexCall) bool { return !check("calls "+c.Kind+" "+c.Target, c.Path) })
	if cited > 0 && missing == cited {
		return fmt.Sprintf("none of the %d files and folders the model cited is%s: it didn't read the code. The description stays as it was.", cited, at)
	}
	return ""
}

// noteIndexChanges lists what the refresh changed: the summary, and modules, interfaces and calls that came or went.
func noteIndexChanges(dc *dreamCtx, old, ix *RepoIndex, proof string) {
	if old.Summary != ix.Summary {
		dc.Note("summary", "New summary: “"+ix.Summary+"” (was “"+old.Summary+"”).", proof)
	}
	diff := func(what string, was, now map[string]string) {
		for _, n := range sortedKeys(now) {
			if _, ok := was[n]; !ok {
				dc.Note("added", what+" "+n, cmp.Or(now[n], proof))
			}
		}
		for _, n := range sortedKeys(was) {
			if _, ok := now[n]; !ok {
				dc.Note("removed", what+" "+n, proof)
			}
		}
	}
	mods := func(x *RepoIndex) map[string]string {
		m := map[string]string{}
		for _, v := range x.Modules {
			m[v.Name] = v.Path
		}
		return m
	}
	ifaces := func(x *RepoIndex) map[string]string {
		m := map[string]string{}
		for _, v := range x.Exposes {
			m[v.Kind+" "+v.Name] = v.Path
		}
		return m
	}
	calls := func(x *RepoIndex) map[string]string {
		m := map[string]string{}
		for _, v := range x.Calls {
			m[v.Kind+" "+v.Target] = v.Path
		}
		return m
	}
	diff("Module", mods(old), mods(ix))
	diff("Exposes", ifaces(old), ifaces(ix))
	diff("Calls", calls(old), calls(ix))
}
