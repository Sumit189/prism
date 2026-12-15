package main

// Re-reviews continue from the last review point, never from zero (docs/guide.md, "Re-reviews continue from the last
// review"). A run of a PR that was reviewed before picks a base: the newest review of it with finished work, a
// finished review or a failed or stopped one with finished shards or findings (latestRun). Then, by what changed:
//
//   - same patch (a rebase or a base merge), same engine: the base's result is copied (copyIfUnchanged).
//   - new commits on top of the base's head: the reviewer reads the whole PR with a focus on what changed since, and
//     verdicts carry over for findings whose lines didn't change (focusSince, carryVerdicts).
//   - anything else (a force-push, a stopped or failed base, a new engine, the same head): file by file. A file whose
//     change is the same as in the base keeps the base's findings, with their lines moved, their verdicts and what
//     people did with them; a changed or new file is reviewed; a file no longer in the PR drops its findings
//     (recorded). With nothing to review, the reviewer doesn't run at all.
//
// What is reused and what is checked again: the reviewer's output (findings, summary, walkthrough, explainer) is reused
// for files whose change is the same, whatever the engine. A verdict is reused only from a review with the same engine
// fingerprint (prompts, rules, models), and only for a finding whose code didn't change; under a new engine every
// carried finding the verifier judged before is verified again ("Findings re-checked with the new model/prompts").
// A finding never verified (stopped mid-way, a failed verifier, the usage limit) is verified now.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// RunOptions is how a re-run is asked for. startRun is the one entry point for every run a person starts: New review,
// Run again, Re-check findings only, Resume, and the review chat's "Run again with guidance".
type RunOptions struct {
	Fresh       bool      // review from scratch: no base, nothing reused
	RecheckOnly bool      // verify the base's findings again with the current engine; the reviewer doesn't run
	Base        *Review   // continue from this review (Resume, the chat); nil picks the newest usable one (latestRun)
	Guidance    *Guidance // the team's notes (the review chat's "Run again with guidance"), read by the review and verify prompts
}

// Continued says how a review continued from its base (base_review), for the review page.
type Continued struct {
	// new_commits (the base's head is an ancestor) | rewritten (a force-push or rebase) | same_patch (copied) |
	// same_head | recheck (findings only) | resume (the base failed or stopped) | guidance
	Mode      string           `json:"mode"`
	Changed   int              `json:"changed"`              // files reviewed in this run: changed or new since base_head
	Carried   int              `json:"carried,omitempty"`    // findings carried over from base_review
	Rechecked int              `json:"rechecked,omitempty"`  // carried findings verified again in this run
	NewEngine bool             `json:"new_engine,omitempty"` // base_review had other prompts or another model: no verdict reused
	Shards    int              `json:"shards,omitempty"`     // resume: review shards base_review had finished, reused
	Dropped   []DroppedFinding `json:"dropped,omitempty"`    // base_review's findings in files no longer in the PR
}

// DroppedFinding is a finding of the base whose file is no longer in the PR.
type DroppedFinding struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Title string `json:"title"`
}

const (
	modeFresh    = ""
	modeCopy     = "copy"     // copyIfUnchanged
	modeAncestor = "ancestor" // focus diff, whole PR
	modeCarry    = "carry"    // file by file
)

// contPlan is what a run takes from its base.
type contPlan struct {
	base     *Review
	mode     string
	label    string // Continued.Mode
	baseHead string
	stale    bool // the base had another engine: no verdict is reused
	recheck  bool // verify every carried finding again (RecheckOnly or stale)
	partial  bool // the base failed or stopped before it finished
	sameHead bool

	oldFiles []*DiffFile     // the base's diff
	keep     map[string]bool // paths whose change is the same as in the base, and that the base finished
	review   []*DiffFile     // modeCarry: the files the reviewer reads
	removed  map[string]bool // the base's paths no longer in the PR

	snap      *Review              // modeCarry with findings: a copy of the base as it was
	verdicts  map[string][]Verdict // the base's saved verdicts
	done      []savedShard         // modeCarry from a base stopped before its findings: its finished shards
	unfinish  [][]*DiffFile        // same head: the base's unfinished shards, run as they were
	explainer *Explainer           // the base's explainer
}

// findings: the base's findings are carried (it got past the review pass); otherwise its finished shards are.
func (cp *contPlan) findings() bool { return cp.mode == modeCarry && cp.snap != nil }

// latestRun is the review a new run continues from: the newest review of the PR other than self (not an eval
// replay) with finished work in it. That is a finished review, or a failed or stopped one that finished some review
// shards or got as far as its findings.
func latestRun(owner, repo string, num int, self string) *Review {
	revs := reviewsOfPR(owner, repo, num) // oldest first
	for i := len(revs) - 1; i >= 0; i-- {
		rv := revs[i]
		rv.mu.Lock()
		ok := rv.ID != self && !rv.Replay && rv.PR.HeadSHA != "" && strings.EqualFold(rv.PR.Owner, owner) && strings.EqualFold(rv.PR.Repo, repo) && rv.PR.Number == num
		status, nf := rv.Status, len(rv.Findings)
		rv.mu.Unlock()
		if !ok {
			continue
		}
		if status == "done" || (status == "error" && (nf > 0 || doneShardCount(rv) > 0)) {
			return rv
		}
	}
	return nil
}

// reviewedAt is the newest finished review of the PR at head, nil when there is none.
func reviewedAt(owner, repo string, num int, head string) *Review {
	if head == "" {
		return nil
	}
	for _, rv := range doneRunsOf(owner, repo, num, "") {
		if reviewHead(rv) == head {
			return rv
		}
	}
	return nil
}

var depthRank = map[string]int{"quick": 0, "standard": 1, "deep": 2}

// depthCovers: a review made at depth had looks at least as hard as one asked at want ("" lets the router choose).
func depthCovers(had, want string) bool {
	return want == "" || depthRank[had] >= depthRank[want]
}

// filePatch fingerprints a file's change without its position: path, status and every hunk's lines (added, removed
// and context), without line numbers. A rebase that only moves the change keeps it; any edit to it changes it.
func filePatch(df *DiffFile) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00", df.OldPath, df.Path, df.Status)
	for _, hk := range df.Hunks {
		h.Write([]byte("@@\x00"))
		for _, l := range hk.Lines {
			h.Write([]byte(l.T + l.S + "\x00"))
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// planContinuation picks the base and decides what this run takes from it. It never calls Claude.
func (r *Review) planContinuation(tree, diffText string, files []*DiffFile, head string) *contPlan {
	r.mu.Lock()
	o, owner, repo, num, pin, depth, named, guided := r.opts, r.PR.Owner, r.PR.Repo, r.PR.Number, r.pin, r.depth, r.base, r.Guided != nil
	r.mu.Unlock()
	if pin != "" || o.Fresh { // eval -live is a first review: it must not see its own labels
		return &contPlan{}
	}
	base := named
	if base == nil {
		base = latestRun(owner, repo, num, r.ID)
	}
	if base == nil {
		return &contPlan{}
	}
	base.mu.Lock()
	bHead, bStatus, bEngine, bID := base.PR.HeadSHA, base.Status, base.Engine, base.ID
	bPreset := ""
	if base.Preset != nil {
		bPreset = base.Preset.Name
	}
	hasFindings := bStatus == "done" || len(base.Findings) > 0 // past the review pass
	base.mu.Unlock()
	hasFindings = hasFindings || base.artifact("raw-review.json") != nil
	if bHead == "" {
		return &contPlan{}
	}
	if named == nil && !depthCovers(bPreset, depth) {
		r.emit(Event{Phase: "fetch", Message: fmt.Sprintf("Review %s was %s; a %s review starts from scratch", bID, orNone(bPreset), depth)})
		return &contPlan{}
	}
	old := string(base.artifact("pr.diff"))
	if strings.TrimSpace(old) == "" {
		return &contPlan{}
	}
	cp := &contPlan{base: base, baseHead: bHead, stale: bEngine != engineVersion(), partial: bStatus != "done", sameHead: bHead == head,
		oldFiles: parseDiff(old), removed: map[string]bool{}}
	cp.recheck = cp.stale || o.RecheckOnly || guided // the team's notes: every finding the verifier judged is judged again
	json.Unmarshal(base.artifact("verdicts.json"), &cp.verdicts)
	now := map[string]bool{}
	for _, f := range files {
		now[f.Path] = true
	}
	for _, f := range cp.oldFiles {
		if !now[f.Path] {
			cp.removed[f.Path] = true
		}
	}
	isAncestor := func() bool {
		_, err := git(tree, "merge-base", "--is-ancestor", bHead, "HEAD")
		return err == nil
	}
	id := patchID(tree, diffText)
	samePatch := cp.sameHead || (id != "" && id == patchID(tree, old))
	switch {
	case !cp.partial && !cp.recheck && bPreset != "" && depthCovers(bPreset, depth) && samePatch:
		cp.mode, cp.label = modeCopy, "same_patch"
	case !cp.partial && !cp.stale && !o.RecheckOnly && !samePatch && isAncestor():
		// new commits: the whole PR with a focus on them (with the team's notes, no verdict carried over)
		cp.mode, cp.label = modeAncestor, "new_commits"
	default: // a new engine re-reviews only what changed, file by file, and verifies the rest again
		cp.mode = modeCarry
		switch {
		case o.RecheckOnly:
			cp.label = "recheck"
		case cp.partial:
			cp.label = "resume"
		case cp.sameHead:
			cp.label = "same_head"
		case isAncestor():
			cp.label = "new_commits"
		default:
			cp.label = "rewritten"
		}
	}
	if cp.mode == modeCarry || cp.mode == modeCopy { // copy falls back to file by file when it can't copy
		r.planFiles(cp, files, hasFindings)
	}
	if guided {
		cp.label = "guidance"
	}
	return cp
}

// planFiles sorts the PR's files into kept (same change as in the base, and the base finished them) and to review.
func (r *Review) planFiles(cp *contPlan, files []*DiffFile, hasFindings bool) {
	base := cp.base
	oldPatch, oldBinary := map[string]string{}, map[string]bool{}
	for _, f := range cp.oldFiles {
		oldPatch[f.Path], oldBinary[f.Path] = filePatch(f), f.Status == "binary"
	}
	var finished func(string) bool
	if hasFindings {
		var snap Review
		if json.Unmarshal(base.snapshot(), &snap) == nil {
			cp.snap = &snap
			cp.explainer = snap.Explainer
		}
		failed := map[string]bool{} // a deep shard that failed: its files were never reviewed
		for _, s := range loadShards(base).Shards {
			for _, p := range s.Files {
				failed[p] = failed[p] || !s.Done
			}
		}
		finished = func(p string) bool { return !failed[p] }
	} else { // stopped during the review pass: only its finished shards count
		sc := loadShards(base)
		byPath := map[string]*DiffFile{}
		for _, f := range files {
			byPath[f.Path] = f
		}
		ok := map[string]bool{}
		for _, s := range sc.Shards {
			same := s.Done && s.Raw != nil
			for _, p := range s.Files {
				nf := byPath[p]
				same = same && nf != nil && oldPatch[p] == filePatch(nf)
			}
			switch {
			case same:
				if s.From == "" {
					s.From = base.ID
				}
				cp.done = append(cp.done, s)
				for _, p := range s.Files {
					ok[p] = true
				}
			case cp.sameHead && !s.Done: // run as it was planned
				var sf []*DiffFile
				for _, p := range s.Files {
					if nf := byPath[p]; nf != nil {
						sf = append(sf, nf)
					}
				}
				if len(sf) > 0 {
					cp.unfinish = append(cp.unfinish, sf)
				}
			}
		}
		finished = func(p string) bool { return ok[p] }
		base.mu.Lock()
		cp.explainer = base.Explainer
		base.mu.Unlock()
	}
	cp.keep = map[string]bool{}
	for _, f := range files {
		p, had := oldPatch[f.Path]
		if had && finished(f.Path) && (p == filePatch(f) || (f.Status == "binary" && oldBinary[f.Path])) {
			cp.keep[f.Path] = true
			continue
		}
		cp.review = append(cp.review, f)
	}
	if len(cp.unfinish) > 0 { // same head: anything not in a finished shard is in an unfinished one
		covered := map[string]bool{}
		for _, s := range cp.unfinish {
			for _, f := range s {
				covered[f.Path] = true
			}
		}
		for _, f := range cp.review {
			if !covered[f.Path] {
				cp.unfinish = append(cp.unfinish, []*DiffFile{f})
			}
		}
	}
}

// carryFocus is the reviewer's prompt section for a file-by-file run.
func (cp *contPlan) carryFocus() string {
	var names []string
	for _, f := range cp.review {
		names = append(names, f.Path)
	}
	list := strings.Join(names, "\n")
	if cp.partial {
		return fmt.Sprintf("prism review %s stopped before it finished; what it finished is reused. This run covers the files it didn't finish, the ones in the annotated diff below:\n```\n%s\n```\nReview them fully. Still report a problem you notice in another file of the PR.",
			cp.base.ID, list)
	}
	why := "The history was rewritten since (a rebase or a force-push)."
	if cp.label == "new_commits" {
		why = "The author pushed since."
	}
	return fmt.Sprintf("prism review %s covered head %s. %s The change in these files is new or different since then, and they are the ones in the annotated diff below:\n```\n%s\n```\nThe other files' changes are exactly as that review saw them, and its findings for them were carried over. Review these files fully. Still report a problem you notice in another file of the PR.",
		cp.base.ID, short(cp.baseHead), why, list)
}

// refsPaths is every file a finding points at in this repository: its anchor, its evidence and its flow.
func refsPaths(f *Finding) []string {
	out := []string{f.Path}
	for _, e := range f.Evidence {
		out = append(out, e.Path)
	}
	if f.Flow != nil {
		for _, s := range append(append([]FlowStep{f.Flow.Source}, f.Flow.Hops...), f.Flow.Sink) {
			if s.Repo == "" && s.Path != "" {
				out = append(out, s.Path)
			}
		}
	}
	return out
}

// usageLimitNote is what a finding the verifier never got to says (verifyAll).
const usageLimitNote = "Not verified: the model's usage limit was reached."

// unverifiedForLimit: the finding was left unverified by a usage limit (the note's earlier wording counts too).
func unverifiedForLimit(f *Finding) bool {
	return f.VerifierReason == usageLimitNote || f.VerifierReason == "Not verified: Claude usage limit reached."
}

// wasVerified: the verifier judged this finding in the base (a gate stopped the rest, and the gates gave their status).
func wasVerified(f *Finding, verdicts map[string][]Verdict) bool {
	if f.Status == "withdrawn" || f.Source == "chat" {
		return false
	}
	if _, ok := lookupVerdict(verdicts, f); ok {
		return true
	}
	return f.Status == "pending" || f.Status == "verified" || f.Status == "refuted" || f.Checks != nil || unverifiedForLimit(f)
}

// unverified: the base meant to verify this finding but has no good verdict for it (stopped, failed, usage limit).
func unverified(f *Finding, verdicts map[string][]Verdict) bool {
	if f.Status == "pending" || unverifiedForLimit(f) {
		return true
	}
	if f.Status == "withdrawn" {
		return false
	}
	v, ok := lookupVerdict(verdicts, f)
	if !ok {
		return false
	}
	for _, x := range v {
		if x.Error == "" {
			return false
		}
	}
	return true
}

// carryFindings takes the base's findings for files whose change is the same: lines moved to the new diff, verdicts
// and what people did with them kept, the evidence checked again at its new lines (E1). It returns the carried findings
// (numbered after the next IDs of this run), those to verify again, the verdicts kept (for verdicts.json) and the
// base's finding IDs as renamed (for the checklist).
func (r *Review) carryFindings(cp *contPlan, files []*DiffFile, posted map[string]bool, env GateEnv, firstID int) (carried, again []*Finding, kept map[string][]Verdict, ids map[string]string) {
	kept, ids = map[string][]Verdict{}, map[string]string{}
	shift, diff := lineShifter(cp.oldFiles, files), commentable(files)
	inDiff := map[string]bool{}
	for _, f := range files {
		inDiff[f.Path] = true
	}
	var dropped []DroppedFinding
	n := firstID
	for _, f := range cp.snap.Findings {
		if f.Repo == "" && cp.removed[f.Path] {
			dropped = append(dropped, DroppedFinding{ID: f.ID, Path: f.Path, Title: f.Title})
			continue
		}
		ok := true
		if f.Repo == "" {
			for _, p := range refsPaths(f) {
				ok = ok && !cp.removed[p] && (!inDiff[p] || cp.keep[p])
			}
		} else { // another repository: the PR as a whole decides it
			ok = len(cp.review) == 0
		}
		if !ok {
			continue // its file changed: the reviewer looks at it again
		}
		g := *f
		n++
		ids[f.ID] = fmt.Sprintf("f%d", n)
		g.ID = ids[f.ID]
		if g.Repo == "" {
			d := shift(g.Path, g.Line)
			g.Line += d
			if g.StartLine > 0 {
				g.StartLine += d
			}
			g.Evidence = slices.Clone(g.Evidence)
			for i := range g.Evidence {
				if g.Evidence[i].Side != "base" && inDiff[g.Evidence[i].Path] {
					g.Evidence[i].Line += shift(g.Evidence[i].Path, g.Evidence[i].Line)
				}
			}
			if g.Flow != nil {
				fl := *g.Flow
				fl.Hops = slices.Clone(fl.Hops)
				move := func(s *FlowStep) {
					if s.Repo == "" && inDiff[s.Path] {
						s.Line += shift(s.Path, s.Line)
					}
				}
				move(&fl.Source)
				move(&fl.Sink)
				for i := range fl.Hops {
					move(&fl.Hops[i])
				}
				g.Flow = &fl
			}
		}
		g.CarriedFrom = cp.base.ID
		v, hasV := lookupVerdict(cp.verdicts, f)
		person := g.Status == "withdrawn" || g.Source == "chat"                            // a person's decision in the review chat stands
		moved := !person && g.Repo == "" && len(g.Evidence) > 0 && !checkEvidence(&g, env) // E1 again, at the new lines
		g.InDiff = g.Repo == "" && canComment(diff, g.Path, g.Line, g.StartLine)
		g.Selected = g.Selected && g.InDiff && !posted[g.Fingerprint] && !postedOutcome(g.Outcome) && g.Outcome != "dismissed"
		switch {
		case person:
			if g.Status == "withdrawn" {
				g.Selected = false
			}
		case moved:
			g.Status, g.VerifierReason = "uncertain", "Cited code not found at the given lines after the rebase: not verified."
		case (cp.recheck && wasVerified(f, cp.verdicts)) || unverified(f, cp.verdicts):
			g.Status, g.Checks = "pending", nil
			again = append(again, &g)
		default:
			if hasV {
				kept[verdictKey(&g)] = v
			}
			g.VerifierReason = strings.TrimSpace(g.VerifierReason + fmt.Sprintf("\n\nCarried over from review %s (this file's change is the same as then).", cp.base.ID))
		}
		g.Comment = renderComment(&g)
		carried = append(carried, &g)
	}
	if len(dropped) > 0 {
		r.emit(Event{Phase: "review", Message: fmt.Sprintf("%d findings of %s dropped: their files are no longer in the PR", len(dropped), cp.base.ID)})
	}
	r.mu.Lock()
	if r.Continued != nil {
		r.Continued.Carried, r.Continued.Rechecked, r.Continued.Dropped = len(carried), len(again), dropped
	}
	r.mu.Unlock()
	return carried, again, kept, ids
}

// dropCarriedDuplicates: a finding the reviewer raised again in a carried file is the carried one (its verdict and what
// people did with it stay).
func dropCarriedDuplicates(fs, carried []*Finding) ([]*Finding, int) {
	have := map[string]bool{}
	for _, f := range carried {
		have[verdictKey(f)] = true
	}
	out := fs[:0:0]
	for _, f := range fs {
		if !have[verdictKey(f)] {
			out = append(out, f)
		}
	}
	return out, len(fs) - len(out)
}

// overview fills the review's summary, risk, walkthrough, questions and checklist from this run's pass and, for files
// carried over, from the base. The caller holds r.mu.
func (r *Review) overviewLocked(raw rawReview, ran bool, cp *contPlan, alias, ids map[string]string) {
	findingID := func(n int) string {
		if n <= 0 {
			return ""
		}
		id := fmt.Sprintf("f%d", n)
		if a, ok := alias[id]; ok {
			return a
		}
		return id
	}
	r.Checklist = []ChecklistItem{}
	for _, c := range raw.Checklist {
		r.Checklist = append(r.Checklist, ChecklistItem{Item: c.Item, Status: c.Status, FindingID: findingID(c.Finding)})
	}
	if !cp.findings() {
		r.Summary, r.Risk, r.RiskReason, r.Questions = raw.Summary, raw.Risk, raw.RiskReason, nonNil(raw.Questions)
		r.Walkthrough = nonNil(raw.Walkthrough)
		return
	}
	b := cp.snap
	if !ran { // nothing was reviewed again: the base's overview stands
		r.Summary, r.Risk, r.RiskReason, r.Questions, r.Walkthrough = b.Summary, b.Risk, b.RiskReason, nonNil(b.Questions), nonNil(b.Walkthrough)
		r.Checklist = []ChecklistItem{}
		for _, c := range b.Checklist {
			c.FindingID = ids[c.FindingID]
			r.Checklist = append(r.Checklist, c)
		}
		return
	}
	r.Summary, r.Risk, r.RiskReason = raw.Summary, raw.Risk, raw.RiskReason
	if r.Summary == "" {
		r.Summary = b.Summary
	}
	if risk := map[string]int{"low": 0, "medium": 1, "high": 2}; risk[b.Risk] > risk[r.Risk] {
		r.Risk, r.RiskReason = b.Risk, b.RiskReason
	}
	r.Walkthrough = []WalkItem{}
	for _, w := range b.Walkthrough {
		if cp.keep[w.Path] {
			r.Walkthrough = append(r.Walkthrough, w)
		}
	}
	r.Walkthrough = append(r.Walkthrough, raw.Walkthrough...)
	r.Questions = nonNil(raw.Questions)
	seen := map[string]int{}
	for i, c := range r.Checklist {
		seen[c.Item] = i
	}
	for _, c := range b.Checklist {
		if id, ok := ids[c.FindingID]; c.FindingID == "" || ok {
			c.FindingID = id
			if _, dup := seen[c.Item]; !dup {
				r.Checklist = append(r.Checklist, c)
			}
		}
	}
}

// ---- shard checkpoints ----

// shardCheckpoint is shards.json: the review pass's shards and the output of each one that finished, written as each
// finishes, so a stopped, failed or interrupted review resumes with only the unfinished ones.
type shardCheckpoint struct {
	Head   string       `json:"head"`
	Engine string       `json:"engine"`
	Preset string       `json:"preset"`
	Shards []savedShard `json:"shards"`
}

type savedShard struct {
	Files []string   `json:"files"`
	Done  bool       `json:"done"`
	Raw   *rawReview `json:"raw,omitempty"`
	From  string     `json:"from,omitempty"` // reused from this review
}

// shardSaver writes shards.json as shards finish.
type shardSaver struct {
	mu     sync.Mutex
	dir    string
	offset int // the reused shards come first
	cp     shardCheckpoint
}

func newShardSaver(r *Review, preset string, done []savedShard, shards [][]*DiffFile) *shardSaver {
	r.mu.Lock()
	s := &shardSaver{dir: r.dir(), offset: len(done), cp: shardCheckpoint{Head: r.PR.HeadSHA, Engine: r.Engine, Preset: preset}}
	r.mu.Unlock()
	s.cp.Shards = append(s.cp.Shards, done...)
	for _, sf := range shards {
		var ps []string
		for _, f := range sf {
			ps = append(ps, f.Path)
		}
		s.cp.Shards = append(s.cp.Shards, savedShard{Files: ps})
	}
	s.write()
	return s
}

// finish records shard i (of the shards run now) as done.
func (s *shardSaver) finish(i int, raw rawReview) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.offset + i
	s.cp.Shards[j].Done, s.cp.Shards[j].Raw = true, &raw
	s.write()
}

func (s *shardSaver) write() {
	b, _ := json.Marshal(s.cp)
	os.MkdirAll(s.dir, privDir)
	os.WriteFile(filepath.Join(s.dir, "shards.json"), b, privFile)
}

func loadShards(rv *Review) shardCheckpoint {
	var sc shardCheckpoint
	json.Unmarshal(rv.artifact("shards.json"), &sc)
	return sc
}

func doneShardCount(rv *Review) int {
	n := 0
	for _, s := range loadShards(rv).Shards {
		if s.Done && s.Raw != nil {
			n++
		}
	}
	return n
}

// remapRaw moves a reused shard's findings to the new diff's lines (a resume after the head moved).
func remapRaw(raw rawReview, shift func(string, int) int) rawReview {
	out := raw
	out.Findings = make([]rawFinding, len(raw.Findings))
	for i, f := range raw.Findings {
		if f.Repo == "" {
			d := shift(normPath("", f.Path), f.Line)
			f.Line += d
			if f.StartLine > 0 {
				f.StartLine += d
			}
			f.Evidence = slices.Clone(f.Evidence)
			for k := range f.Evidence {
				if f.Evidence[k].Side != "base" {
					f.Evidence[k].Line += shift(normPath("", f.Evidence[k].Path), f.Evidence[k].Line)
				}
			}
			if f.Flow != nil {
				fl := *f.Flow
				fl.Hops = slices.Clone(fl.Hops)
				for _, s := range append([]*FlowStep{&fl.Source, &fl.Sink}, ptrs(fl.Hops)...) {
					if s.Repo == "" {
						s.Line += shift(normPath("", s.Path), s.Line)
					}
				}
				f.Flow = &fl
			}
		}
		out.Findings[i] = f
	}
	return out
}

func ptrs[T any](s []T) []*T {
	out := make([]*T, len(s))
	for i := range s {
		out[i] = &s[i]
	}
	return out
}

// ---- starting a run ----

// noNewCommits is the answer to Run again when the PR's head is the one its last review saw.
type noNewCommits struct{ base *Review }

func (e noNewCommits) Error() string { return "no new commits since review " + e.base.ID }

// alreadyReviewed is the answer to an automatic trigger at a head prism already reviewed.
type alreadyReviewed struct{ rv *Review }

func (e alreadyReviewed) Error() string {
	msg := fmt.Sprintf("already reviewed at this commit (%s): review %s", short(reviewHead(e.rv)), e.rv.ID)
	if l := reviewLink(e.rv.ID); l != "" {
		msg += " " + l
	}
	return msg
}

// currentHead is the PR's head on GitHub now, "" when GitHub can't say.
func currentHead(owner, name string, num int) string {
	pr, err := fetchPR(owner, name, num)
	if err != nil || pr == nil {
		return ""
	}
	return pr.Head.SHA
}

// listedRepoSpelling is owner/name as the listed repository spells it (GitHub's spelling, kept when it was added).
func listedRepoSpelling(owner, name string) (string, string, bool) {
	c, ok := repoConfig(owner, name)
	if !ok {
		return owner, name, false
	}
	lo, ln, ok := strings.Cut(c.Repo, "/")
	return lo, ln, ok && lo != "" && ln != ""
}

// startRun starts a run a person (or the review chat) asked for. Without fresh, recheck or guidance, a PR whose head
// a finished review already saw answers noNewCommits instead of spending: Run again offers Re-check findings only and
// Review again from scratch. RecheckOnly without a base re-checks the newest finished review.
func startRun(o reviewOpts) (*Review, error) {
	owner, name, num, err := parsePRRef(o.URL)
	if err != nil {
		return nil, err
	}
	t := Trigger{Source: "app"}
	if o.Trigger != nil {
		t = *o.Trigger
	}
	if err := reviewable(t, owner, name, num); err != nil {
		return nil, err
	}
	if lo, ln, ok := listedRepoSpelling(owner, name); ok && lo+"/"+ln != owner+"/"+name {
		// git's credentials match the clone URL case-sensitively: PRISM/api for a listed Prism/api would clone without them
		owner, name = lo, ln
		o.URL = fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, name, num)
	}
	ro := &o.Run
	if ro.Fresh && (ro.RecheckOnly || ro.Base != nil) {
		return nil, codeErr{400, "fresh starts from scratch: it takes no base and no recheck"}
	}
	if ro.Base != nil {
		ro.Base.mu.Lock()
		same := strings.EqualFold(ro.Base.PR.Owner, owner) && strings.EqualFold(ro.Base.PR.Repo, name) && ro.Base.PR.Number == num
		status, preset, by := ro.Base.Status, ro.Base.Preset, ro.Base.ResumedBy
		ro.Base.mu.Unlock()
		switch {
		case !same:
			return nil, codeErr{400, "the base review is of another pull request"}
		case status == "running":
			return nil, codeErr{409, "the base review is still running"}
		case status == "error" && by != "" && !ro.RecheckOnly:
			return nil, codeErr{409, "this review was already resumed in review " + by}
		}
		if o.Depth == "" && preset != nil {
			o.Depth = preset.Name // resume and recheck keep the base's depth: its models and caps
		}
	}
	if ro.RecheckOnly {
		if ro.Base == nil {
			if runs := doneRunsOf(owner, name, num, ""); len(runs) > 0 {
				ro.Base = runs[0]
				ro.Base.mu.Lock()
				if o.Depth == "" && ro.Base.Preset != nil {
					o.Depth = ro.Base.Preset.Name
				}
				ro.Base.mu.Unlock()
			}
		}
		if ro.Base == nil {
			return nil, codeErr{400, "nothing to re-check: this pull request has no finished review"}
		}
	}
	explicitResume := false
	if ro.Base != nil {
		ro.Base.mu.Lock()
		explicitResume = ro.Base.Status == "error"
		ro.Base.mu.Unlock()
	}
	if !ro.Fresh && !ro.RecheckOnly && ro.Guidance == nil && !explicitResume && o.Pin == "" {
		if runs := doneRunsOf(owner, name, num, ""); len(runs) > 0 {
			last := runs[0]
			if ro.Base != nil {
				last = ro.Base
			}
			if h := currentHead(owner, name, num); h != "" && h == reviewHead(last) {
				return nil, noNewCommits{last}
			}
		}
	}
	return startReviewWith(o)
}

// resumeReview continues a failed, stopped or interrupted review in a new one: only its unfinished shards run, and
// the verifier only for findings it didn't judge (all of it, file by file, when the head moved since).
func resumeReview(rv *Review, confirm bool, t *Trigger) (*Review, error) {
	rv.mu.Lock()
	status, url, by, busy := rv.Status, rv.PR.URL, rv.ResumedBy, rv.resuming
	if url == "" {
		url = rv.InputURL
	}
	// claimed under the lock: two clicks on Resume must not start two runs
	claim := status == "error" && by == "" && !busy
	rv.resuming = rv.resuming || claim
	rv.mu.Unlock()
	switch {
	case status != "error":
		return nil, codeErr{409, "only a failed or stopped review can be resumed"}
	case by != "":
		return nil, codeErr{409, "this review was already resumed in review " + by}
	case busy:
		return nil, codeErr{409, "this review is being resumed"}
	}
	nr, err := startRun(reviewOpts{URL: url, Confirm: confirm, Trigger: t, Run: RunOptions{Base: rv}})
	rv.mu.Lock()
	rv.resuming = false
	if err == nil {
		rv.ResumedBy = nr.ID
	}
	rv.mu.Unlock()
	if err != nil {
		return nil, err
	}
	rv.save()
	return nr, nil
}

// resumeInterrupted resumes reviews a restart cut off (recoverReviews): each the newest of its PR, and never past the
// usage limit. One cut off at work is resumed once (a resume that is itself cut off waits for a person, so a review that
// takes prism down can't do it forever); one still waiting in the queue goes back to it after every restart.
func resumeInterrupted(ids []string) {
	for _, id := range ids {
		rv := getReview(id)
		if rv == nil {
			continue
		}
		rv.mu.Lock()
		owner, name, num, replay, auto, trig := rv.PR.Owner, rv.PR.Repo, rv.PR.Number, rv.Replay, rv.AutoResume, rv.Trigger
		started := rv.StartedAt != ""
		rv.mu.Unlock()
		if owner == "" || num == 0 || replay || auto && started {
			continue
		}
		if revs := reviewsOfPR(owner, name, num); len(revs) == 0 || revs[len(revs)-1].ID != id {
			continue // a newer review of the PR took over
		}
		if why := overBudget(); why != "" {
			rv.emit(Event{Message: "Not resumed after the restart: " + why})
			continue
		}
		var t *Trigger
		if trig != nil {
			c := *trig
			t = &c
		}
		nr, err := resumeLaunch(rv, t)
		if err != nil {
			rv.emit(Event{Message: "Not resumed after the restart: " + err.Error()})
			rv.save()
			continue
		}
		nr.mu.Lock()
		nr.AutoResume = auto || started
		nr.mu.Unlock()
		nr.save()
		rv.emit(Event{Message: "Resumed after the restart in review " + nr.ID})
		rv.save()
	}
}

// resumeLaunch starts the resume of an interrupted review; a variable so tests capture it.
var resumeLaunch = func(rv *Review, t *Trigger) (*Review, error) {
	// the person (or the trigger) asked for this review: its depth stands
	return resumeReview(rv, true, t)
}
