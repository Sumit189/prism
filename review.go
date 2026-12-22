package main

// The review pipeline and its data. startReviewWith creates a Review and runs it in a goroutine: check out the PR,
// build the context pack, pick a depth (preset.go), run the reviewer in parallel shards and the explainer, merge and
// gate the findings (gates.go), verify them with independent Claude runs (verify.go), decide, render, save. Finding, Review and
// the types around them are what the API returns and the UI draws. The store (reviewstore.go) keeps the reviews in
// use in memory, saved through storage.go.

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

type PRInfo struct {
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	Number       int    `json:"number"`
	Title        string `json:"title"`
	URL          string `json:"url"`
	Author       string `json:"author"`
	AuthorAvatar string `json:"author_avatar"`
	AuthorBot    bool   `json:"author_bot,omitempty"` // GitHub says the author is a bot: never an active author (license.go)
	Base         string `json:"base"`
	HeadRef      string `json:"head_ref"`
	HeadSHA      string `json:"head_sha"`
	Body         string `json:"body"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	ChangedFiles int    `json:"changed_files"`
	Draft        bool   `json:"draft"`
}

type Finding struct {
	ID             string  `json:"id"`
	Path           string  `json:"path"`
	Line           int     `json:"line"`
	StartLine      int     `json:"start_line,omitempty"`
	Severity       string  `json:"severity"`
	Category       string  `json:"category"`
	Title          string  `json:"title"`
	Body           string  `json:"body"`
	Suggestion     string  `json:"suggestion,omitempty"`
	Confidence     float64 `json:"confidence"`
	Status         string  `json:"status"`
	VerifierReason string  `json:"verifier_reason,omitempty"`
	InDiff         bool    `json:"in_diff"`
	Selected       bool    `json:"selected"`
	Comment        string  `json:"comment"`
	Fingerprint    string  `json:"fingerprint"`
	// Added later, all optional so older review.json files load and re-marshal unchanged.
	Evidence []Evidence `json:"evidence,omitempty"` // exact lines the reviewer read; side "base" = removed code
	Flow     *Flow      `json:"flow,omitempty"`     // source -> hops -> sink for data-flow findings
	Repo     string     `json:"repo,omitempty"`     // another repository (summary only): the first of Repos, kept for older reviews
	// Repos: every other repository the finding reaches, what must change there and the counterpart (xrepo.go)
	Repos   []CrossRepo `json:"repos,omitempty"`
	Bucket  string      `json:"bucket,omitempty"`  // "pre_existing": not caused by this PR
	Reports int         `json:"reports,omitempty"` // >1 when duplicates were merged into this finding
	Checks  *Checks     `json:"checks,omitempty"`  // the verifier's answers that decided the status
	// What the user did with it (set at submit, by dismiss-and-teach, or when a later push touches it).
	Outcome   string      `json:"outcome,omitempty"`    // posted | posted_edited | skipped | dismissed | addressed | resolved | disputed | ignored
	Reply     string      `json:"reply,omitempty"`      // disputed: the latest reply on its GitHub thread (the watcher)
	Thread    *ThreadInfo `json:"thread,omitempty"`     // its GitHub conversation, as last fetched
	Talk      *Talk       `json:"talk,omitempty"`       // what prism did in that conversation (reply.go)
	EditRatio float64     `json:"edit_ratio,omitempty"` // posted_edited: 1 - token Jaccard(generated comment, posted body)
	// OnPR: left out when this review posted because prism's comment for it was on the pull request already (another
	// review of the PR posted it): there is nothing left to post for it
	OnPR bool `json:"on_pr,omitempty"`
	// CarriedFrom: the review this finding was carried over from, unchanged (rereview.go); its verdict and outcome came with it.
	CarriedFrom string `json:"carried_from,omitempty"`
	// Accepted: a person accepted it as is after it was posted ("Bypass"): it keeps its posted outcome
	Accepted bool `json:"accepted,omitempty"`
	// Guided from the review's chat (rvchat.go): who added, withdrew or corrected it there, and why.
	Source    string       `json:"source,omitempty"`    // "chat": a person added it from the review's chat
	Added     *FindingNote `json:"added,omitempty"`     // source "chat": who added it and why
	Withdrawn *FindingNote `json:"withdrawn,omitempty"` // status "withdrawn": who withdrew it, why, and its status before
	// Bypassed: who set it aside from the review page and why ("Bypass"): discarded when it wasn't posted, accepted
	// and its thread resolved when it was
	Bypassed *FindingNote  `json:"bypassed,omitempty"`
	Edited   []FindingEdit `json:"edited,omitempty"` // each correction from the chat, with what it replaced
	// Advisory: a known vulnerability in a dependency, from OSV.dev, not from the model (advisory.go).
	Advisory *AdvisoryHit `json:"advisory,omitempty"`
	// What people did on the pull request to prism's own comment for it (hook_prism_own.go): deleted it (never posted
	// again on this PR), edited it (prism keeps their text), or dismissed the review that carried it.
	Removed         *PrismNote `json:"removed,omitempty"`
	PersonEdited    *PrismNote `json:"person_edited,omitempty"`
	ReviewDismissed *PrismNote `json:"review_dismissed,omitempty"`

	gateNote string // deterministic-gate notes for the verifier
}

type Check struct {
	Answer string `json:"answer"` // yes | no; impact also: unproven
	Ref    string `json:"ref"`    // path:line
}

type Checks struct {
	Present    Check `json:"present"`
	Introduced Check `json:"introduced"`
	Reachable  Check `json:"reachable"`
	Impact     Check `json:"impact"`
}

type ChecklistItem struct {
	Item      string `json:"item"`
	Status    string `json:"status"`
	FindingID string `json:"finding_id,omitempty"`
}

type Stats struct {
	Raised        int `json:"raised"`
	Verified      int `json:"verified"`
	Refuted       int `json:"refuted"`
	Uncertain     int `json:"uncertain"`
	LowConfidence int `json:"low_confidence"`
	Merged        int `json:"merged,omitempty"` // duplicates folded into another finding
	Gated         int `json:"gated,omitempty"`  // stopped by a deterministic gate before verification
}

type Node struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Kind    string `json:"kind"`
	Status  string `json:"status"`
	Group   string `json:"group,omitempty"`
	Detail  string `json:"detail"`
	Verdict string `json:"verdict,omitempty"`
	Changes []struct {
		Field  string `json:"field"`
		Before string `json:"before,omitempty"`
		After  string `json:"after,omitempty"`
	} `json:"changes,omitempty"`
	Refs []struct {
		Path string `json:"path"`
		Line int    `json:"line"`
	} `json:"refs,omitempty"`
}

type Lens struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Nodes       []Node `json:"nodes"`
	Edges       []struct {
		From   string `json:"from"`
		To     string `json:"to"`
		Label  string `json:"label,omitempty"`
		Status string `json:"status"`
	} `json:"edges"`
	Steps []struct {
		Caption string   `json:"caption"`
		Nodes   []string `json:"nodes"`
		Edges   []string `json:"edges"`
	} `json:"steps"`
}

type Explainer struct {
	Story    string `json:"story"`
	Sequence string `json:"sequence"`
	Lenses   []Lens `json:"lenses"`
}

type Event struct {
	At       string    `json:"at"`
	Phase    string    `json:"phase"`
	Message  string    `json:"message"`
	Progress *Progress `json:"progress,omitempty"`
	Agent    string    `json:"agent,omitempty"`
	Activity string    `json:"activity,omitempty"`
}
type Progress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

type Submitted struct {
	URL   string `json:"url"`
	At    string `json:"at"`
	Event string `json:"event,omitempty"` // COMMENT | APPROVE | REQUEST_CHANGES
	Auto  bool   `json:"auto,omitempty"`  // posted by prism when the review finished, not by a person
	None  string `json:"none,omitempty"`  // prism settled the review without posting anything, and why
	// More: the reviews posted afterwards with findings a person ticked then (postMore), oldest first
	More []string `json:"more,omitempty"`
}

type Review struct {
	ID          string          `json:"id"`
	Status      string          `json:"status"`
	Error       string          `json:"error,omitempty"`
	Stopped     bool            `json:"stopped,omitempty"`     // status "error" because the user stopped it
	ReplacedBy  string          `json:"replaced_by,omitempty"` // a newer triggered review of the PR replaced this one
	CreatedAt   string          `json:"created_at"`
	StartedAt   string          `json:"started_at,omitempty"` // when its turn came; empty while it waits in the queue
	Model       string          `json:"model"`
	Engine      string          `json:"engine,omitempty"`     // fingerprint of the prompts, rules and model that produced it
	WatchedAt   string          `json:"watched_at,omitempty"` // when its GitHub conversations were last fetched
	Phase       string          `json:"phase"`
	InputURL    string          `json:"input_url"`
	PR          PRInfo          `json:"pr"`
	Summary     string          `json:"summary"`
	Risk        string          `json:"risk"`
	RiskReason  string          `json:"risk_reason"`
	Walkthrough []WalkItem      `json:"walkthrough"`
	Checklist   []ChecklistItem `json:"checklist"`
	Questions   []string        `json:"questions"`
	Findings    []*Finding      `json:"findings"`
	Stats       Stats           `json:"stats"`
	Files       []*DiffFile     `json:"files"`
	Explainer   *Explainer      `json:"explainer"`
	SummaryBody string          `json:"summary_body"`
	Submitted   *Submitted      `json:"submitted,omitempty"`
	Manual      bool            `json:"manual,omitempty"`     // posting was held for a person when it finished
	PostError   string          `json:"post_error,omitempty"` // prism's own post failed; a person can retry
	Deferred    bool            `json:"deferred,omitempty"`   // finished while a newer review of the PR runs (autopost.go)
	Replay      bool            `json:"replay,omitempty"`     // eval -live replay of a recorded head: never posted, never counted
	ExplainErr  string          `json:"explain_error,omitempty"`
	Explaining  bool            `json:"explaining,omitempty"` // set when served: "Generate explainer" is running now
	// Added later (optional, so older review.json files still load).
	Preset       *PresetInfo `json:"preset,omitempty"`
	UsageWarning string      `json:"usage_warning,omitempty"`
	Coverage     *Coverage   `json:"coverage,omitempty"`
	// Run costs and phase timings (optional, so older review.json files still load).
	Runs    []RunStats       `json:"runs,omitempty"`    // one per model run: review pass(es), explainer, verifiers
	Timings map[string]int64 `json:"timings,omitempty"` // ms per phase: fetch, context, review, verify, render
	// Cross-repo: the linked repositories checked out for this review (Settings > Repositories), and those the code
	// graph found depending on the change (Graph).
	Related []Related `json:"related,omitempty"`
	// HeadsUps: code in another repository that reads what this PR changed, with no break shown ("may affect"): not
	// findings, listed under Other repositories (xrepo.go)
	HeadsUps []HeadsUp `json:"heads_ups,omitempty"`
	// RiskBeforeEdit: Risk was judged before a description edit refuted one of the findings (hook_prdesc.go).
	RiskBeforeEdit bool `json:"risk_before_edit,omitempty"`
	// Trigger says who started a review that ran without a person in the app (webhook, Action, Slack, PR comment).
	Trigger *Trigger `json:"trigger,omitempty"`
	Sticky  string   `json:"sticky,omitempty"` // the summary comment's URL, once posted
	// Diagrams: the comment a person's Post diagrams put on the pull request (POST /api/reviews/{id}/diagrams), so a
	// second press edits it instead of posting another
	DiagramsID  int64  `json:"diagrams_id,omitempty"`
	DiagramsURL string `json:"diagrams_url,omitempty"`
	// WritersOnly: everything the review read was written by people with write access (reviewWritersOnly), so its
	// digest may reach the run that can push to the branch. Worked out only where prism may push; false when unknown.
	WritersOnly bool `json:"writers_only,omitempty"`
	// Re-reviews (rereview.go): the review this one continued from, at which head, and how.
	BaseReview string     `json:"base_review,omitempty"`
	BaseHead   string     `json:"base_head,omitempty"`
	Continued  *Continued `json:"continued,omitempty"`
	ResumedBy  string     `json:"resumed_by,omitempty"`  // a failed or stopped review: the review that resumed it
	AutoResume bool       `json:"auto_resume,omitempty"` // prism started it after a restart, to finish an interrupted review
	Recovery   *Recovery  `json:"recovery,omitempty"`    // it failed, and prism continues it by itself or a person must (recovery.go)

	// Guided: this review was run again from a chat proposal, with the team's notes in its review and verify prompts
	// (rvchat.go). GuidedRerun: the review a chat proposal ran again from this one.
	Guided      *Guidance `json:"guided,omitempty"`
	GuidedRerun string    `json:"guided_rerun,omitempty"`
	// Advisories: what the check of the changed dependencies against OSV.dev did (advisory.go); nil when no
	// dependency file changed or checking is off.
	Advisories *AdvisoryCheck `json:"advisories,omitempty"`
	// SameChange: places in other listed repositories that probably need this pull request's change too
	// (samechange.go). Never findings of this pull request.
	SameChange []*SameChange `json:"same_change,omitempty"`
	// What people did on the pull request to prism's summary comment and its reviews (hook_prism_own.go): deleted the
	// summary comment (prism posts it again only for a new head, or when a person presses Post summary), edited it
	// (prism's next update replaces it, with a note), or edited one of its reviews' bodies (kept, never overwritten).
	SummaryGone   *PrismNote  `json:"summary_gone,omitempty"`
	SummaryEdited *PrismNote  `json:"summary_edited,omitempty"`
	ReviewEdits   []PrismNote `json:"review_edits,omitempty"`
	// PRChange: the pull request's base, title or description changed since this review read it (hook_prdesc.go)
	PRChange *PRChange `json:"pr_change,omitempty"`

	base       *Review    // the review it continues from, when one was named (Resume, the review chat, re-check)
	opts       RunOptions // fresh or findings only (rereview.go)
	depth      string
	pin        string // eval -live: review this head SHA instead of the PR's current head
	deleted    bool   // set by DELETE: a running pipeline must not recreate the directory
	stopReq    bool   // set by POST /stop: whatever run() returns, the review ends as stopped
	resuming   bool   // resumeReview is starting the review that continues this one: a second Resume is refused
	stopWhy    string // why it was stopped, when not by a person ("Stopped: the pull request was merged")
	saveMu     sync.Mutex
	mu         sync.Mutex
	events     []Event
	evBase     int // events dropped from the front of events since it was loaded: events[i] is number evBase+i+1
	subs       map[chan SeqEvent]bool
	cancel     context.CancelFunc
	seq        uint64     // creation order in this process: breaks ties between reviews started in the same second
	posting    bool       // submitReview is posting it right now
	created    time.Time  // created_at, to the nanosecond (CreatedAt has seconds)
	used       time.Time  // last read from the store: idle reviews leave memory
	evSaved    int        // events[:evSaved] are in the database
	watchSaved time.Time  // when the watcher last saved it (watch.go saves an unchanged review only now and then)
	artMu      sync.Mutex // materialize and persistArtifacts, one at a time; users: borrow calls not given back yet
	users      int
	// holds: background work holding this *Review across long waits (hold): the store keeps it in memory meanwhile,
	// or a second copy would be loaded and the two copies' saves would overwrite each other
	holds atomic.Int32
	// checkpoints waiting to be stored (checkpoint), and whether a writer is on its way; ckWrite keeps writes in order
	ckMu      sync.Mutex
	ckPending map[string][]byte
	ckBusy    bool
	ckWrite   sync.Mutex
}

type PresetInfo struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type Coverage struct {
	UnreadFiles []string `json:"unread_files"` // changed files the reviewer never read beyond the inline diff
}

type WalkItem struct {
	Path   string `json:"path"`
	Change string `json:"change"`
}

func (r *Review) dir() string  { return filepath.Join(dataDir(), "reviews", r.ID) }
func (r *Review) tree() string { return filepath.Join(r.dir(), "tree") }

// SeqEvent is an event as the API serves it: with its number in the review's feed (from 1), which ?before= and
// ?after= page by.
type SeqEvent struct {
	Seq int `json:"seq"`
	Event
}

func (r *Review) emit(e Event) {
	e.At = time.Now().Format(time.RFC3339)
	r.mu.Lock()
	defer r.mu.Unlock()
	if e.Phase != "" && e.Activity == "" {
		r.Phase = e.Phase
	}
	r.events = append(r.events, e)
	if k := len(r.events) - maxEvents; k > 0 {
		r.events = r.events[k:]
		r.evSaved = max(0, r.evSaved-k)
		r.evBase += k
	}
	se := SeqEvent{r.evBase + len(r.events), e}
	for ch := range r.subs {
		select {
		case ch <- se:
		default: // slow client: drop the event rather than block the pipeline
		}
	}
}

// subscribe returns the newest tail events (all of them when tail <= 0) and a channel of the ones to come.
func (r *Review) subscribe(tail int) (backlog []SeqEvent, ch chan SeqEvent, done func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch = make(chan SeqEvent, 256)
	if r.subs == nil {
		r.subs = map[chan SeqEvent]bool{}
	}
	r.subs[ch] = true
	from := 0
	if tail > 0 {
		from = max(0, len(r.events)-tail)
	}
	for i := from; i < len(r.events); i++ {
		backlog = append(backlog, SeqEvent{r.evBase + i + 1, r.events[i]})
	}
	return backlog, ch, func() { r.mu.Lock(); delete(r.subs, ch); r.mu.Unlock() }
}

// eventPage is one page of the review's feed (pages.go), by event number: oldest first, with the next cursor.
func (r *Review) eventPage(p histPage) ([]SeqEvent, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	lo, hi := 0, len(r.events) // the slice of events to page, as indexes
	if p.After > 0 {
		lo = min(max(0, int(p.After)-r.evBase), hi)
		hi = min(hi, lo+p.Limit+1)
	} else {
		if p.Before > 0 {
			hi = min(max(0, int(p.Before)-1-r.evBase), hi)
		}
		lo = max(0, hi-p.Limit-1)
	}
	out, ids := []SeqEvent{}, []int64{}
	for i := lo; i < hi; i++ {
		out, ids = append(out, SeqEvent{r.evBase + i + 1, r.events[i]}), append(ids, int64(r.evBase+i+1))
	}
	return pageOfIDs(out, ids, p)
}

// snapshot is the review as the API serves it, marshalled under the lock so the pipeline can keep writing.
func (r *Review) snapshot() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Explaining = explainingNow(r.ID) // only in what is served, never stored
	b, _ := json.Marshal(r)
	r.Explaining = false
	return b
}

// card is what a list row shows of a review (the slim card: GET /api/reviews/{id} has the rest); the caller holds
// r.mu. An error is cut to its first line: the row shows that line, the review page the whole text.
func (r *Review) cardLocked() map[string]any {
	c := map[string]any{"id": r.ID, "status": r.Status, "created_at": r.CreatedAt, "risk": r.Risk,
		"pr":        map[string]any{"owner": r.PR.Owner, "repo": r.PR.Repo, "number": r.PR.Number, "title": r.PR.Title, "url": r.PR.URL},
		"counts":    map[string]int{"verified": r.Stats.Verified, "uncertain": r.Stats.Uncertain, "refuted": r.Stats.Refuted},
		"submitted": r.Submitted, "error": errLine(r.Error, 300), "stopped": r.Stopped, "manual": r.Manual,
		"post_error": errLine(r.PostError, 300), "deferred": r.Deferred, "recovery": r.Recovery}
	if r.Preset != nil {
		c["depth"] = r.Preset.Name
	}
	if r.BaseReview != "" {
		c["base_review"] = r.BaseReview
	}
	if r.ResumedBy != "" {
		c["resumed_by"] = r.ResumedBy // continued in another review: not failed (the list's Failed tab leaves it out)
	}
	return c
}

// errLine is an error's first line, at most n runes: what a list row shows of it.
func errLine(s string, n int) string { return clipRunes(firstLine(strings.TrimSpace(s)), n) }

// held: posting waits for a person, because an admin held it or prism's own post failed (personPosts in ui/app.js
// is held on a finished, unposted review). The caller holds r.mu.
func (r *Review) heldLocked() bool { return r.Manual || r.PostError != "" }

// save writes the review and the events emitted since the last save, one writer per review at a time. A finished
// review's feed is trimmed to its newest maxEvents.
func (r *Review) save() {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	r.mu.Lock()
	if r.deleted {
		r.mu.Unlock()
		return
	}
	doc, _ := json.Marshal(r)
	card, _ := json.Marshal(r.cardLocked())
	newEv := append([]Event(nil), r.events[min(r.evSaved, len(r.events)):]...)
	r.evSaved = len(r.events)
	repo, num, status, created := repoKey(r.PR.Owner, r.PR.Repo), r.PR.Number, r.Status, r.created
	submitted, replay := r.Submitted != nil, r.Replay
	// the columns the list filters, searches and sums (storage.go)
	var submittedAt any // NULL unless submitted with a parseable time
	if r.Submitted != nil {
		if at, err := time.Parse(time.RFC3339, r.Submitted.At); err == nil {
			submittedAt = at
		}
	}
	cols := []any{r.PR.Owner + "/" + r.PR.Repo, r.PR.Title, r.PR.Author, r.Risk, r.heldLocked(), r.Stopped, submittedAt,
		r.Stats.Verified, r.Stats.Uncertain, r.Stats.Refuted}
	r.mu.Unlock()
	if created.IsZero() {
		created, _ = time.Parse(time.RFC3339, r.CreatedAt)
	}
	ctx, cancel := dbCtx()
	defer cancel()
	err := pgx.BeginFunc(ctx, pool(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO reviews (id, repo, number, status, created_at, submitted, replay, card, doc, updated_at,
			  repo_name, title, author, risk, held, stopped, submitted_at, verified, uncertain, refuted)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now(), $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
			ON CONFLICT (id) DO UPDATE SET status = EXCLUDED.status, submitted = EXCLUDED.submitted, card = EXCLUDED.card,
			  doc = EXCLUDED.doc, updated_at = now(), repo_name = EXCLUDED.repo_name, title = EXCLUDED.title,
			  author = EXCLUDED.author, risk = EXCLUDED.risk, held = EXCLUDED.held, stopped = EXCLUDED.stopped,
			  submitted_at = EXCLUDED.submitted_at, verified = EXCLUDED.verified, uncertain = EXCLUDED.uncertain,
			  refuted = EXCLUDED.refuted`,
			append([]any{r.ID, repo, num, status, created, submitted, replay, string(card), string(doc)}, cols...)...); err != nil {
			return err
		}
		b := &pgx.Batch{}
		for _, e := range newEv {
			body, _ := json.Marshal(e)
			b.Queue(`INSERT INTO review_events (review_id, body) VALUES ($1, $2)`, r.ID, string(body))
		}
		if status != "running" {
			b.Queue(`DELETE FROM review_events WHERE review_id = $1 AND id < (SELECT id FROM review_events WHERE review_id = $1
				ORDER BY id DESC OFFSET $2 LIMIT 1)`, r.ID, maxEvents-1)
		}
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		log.Printf("saving review %s: %v", r.ID, err)
		r.mu.Lock()
		r.evSaved = max(0, r.evSaved-len(newEv)) // try those events again next time
		r.mu.Unlock()
	}
}

// remove deletes the review: it stops the run, takes it out of memory, removes its worktree, then (after a save in
// flight) its directory and rows. The order matters: deleted is set first, so a pipeline still finishing never
// recreates the directory on its next save.
func (r *Review) remove() error {
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Lock()
	r.deleted = true
	r.mu.Unlock()
	store.Lock()
	delete(store.m, r.ID)
	store.Unlock()
	removeWorktree(r.PR.Owner, r.PR.Repo, r.tree())
	r.saveMu.Lock() // wait out a save in flight
	defer r.saveMu.Unlock()
	os.RemoveAll(r.dir())
	return deleteReview(r.ID)
}

const maxEvents = 2000

var reviewSeq atomic.Uint64

// uniqueIDLocked: two reviews of a PR started in the same second (two webhooks) get distinct IDs, so neither
// overwrites the other's record or folder. The caller holds store's lock and inserts the review under it.
func uniqueIDLocked(id string) string {
	cand := id
	for n := 2; store.m[cand] != nil || reviewStored(cand); n++ {
		cand = fmt.Sprintf("%s-%d", id, n)
	}
	return cand
}

func reviewStored(id string) bool {
	var ok bool
	dbScan(`SELECT EXISTS (SELECT 1 FROM reviews WHERE id = $1)`, []any{id}, &ok)
	return ok
}

// artifact reads a file the pipeline wrote (pr.diff, verdicts.json…): from the scratch folder while it is there,
// otherwise from the database, where persistArtifacts put it.
func (r *Review) artifact(name string) []byte {
	if b, err := os.ReadFile(filepath.Join(r.dir(), name)); err == nil {
		return b
	}
	var b []byte
	dbScan(`SELECT body FROM review_files WHERE review_id = $1 AND name = $2`, []any{r.ID, name}, &b)
	return b
}

// checkpoint writes one of a running review's files (pr.diff, shards.json, raw-review.json, verdicts.json…) to the
// scratch folder, where the pipeline and the model runs read it, and to the database, so a crash or a lost disk
// mid-review loses nothing a resume needs (artifact reads either). The database write runs in the background and
// coalesces: files written while one write waits or is in flight go together in the next, each in its newest version,
// so a burst of shards finishing at once is one write, and the pipeline never waits for it.
func (r *Review) checkpoint(name string, b []byte) {
	r.mu.Lock()
	gone := r.deleted // a deleted review's pipeline, still finishing, must not recreate its folder or rows
	r.mu.Unlock()
	if gone {
		return
	}
	os.MkdirAll(r.dir(), privDir)
	os.WriteFile(filepath.Join(r.dir(), name), b, privFile)
	r.ckMu.Lock()
	if r.ckPending == nil {
		r.ckPending = map[string][]byte{}
	}
	r.ckPending[name] = b
	start := !r.ckBusy
	r.ckBusy = true
	r.ckMu.Unlock()
	if start {
		go func() {
			time.Sleep(checkpointDelay)
			r.storeCheckpoints()
		}()
	}
}

// checkpointDelay lets files written together (shards finishing at once, a batch of verdicts) share one write.
const checkpointDelay = 200 * time.Millisecond

// storeCheckpoints writes the pending checkpoints to review_files until none is left: one statement per round, in
// order (ckWrite). The pipeline calls it when it returns, so what it wrote is stored before anything reads the database.
func (r *Review) storeCheckpoints() {
	r.ckWrite.Lock()
	defer r.ckWrite.Unlock()
	for {
		r.ckMu.Lock()
		p := r.ckPending
		r.ckPending = nil
		if len(p) == 0 {
			r.ckBusy = false
			r.ckMu.Unlock()
			return
		}
		r.ckMu.Unlock()
		r.mu.Lock()
		gone := r.deleted
		r.mu.Unlock()
		if gone {
			continue
		}
		var names []string
		var bodies [][]byte
		for n, b := range p {
			names, bodies = append(names, n), append(bodies, b)
		}
		err := retryBlip(context.Background(), func() error { // a database blip (a failover) is retried in place
			return dbExec(`INSERT INTO review_files (review_id, name, body) SELECT $1, n, b FROM unnest($2::text[], $3::bytea[]) AS t (n, b)
			WHERE EXISTS (SELECT 1 FROM reviews WHERE id = $1) ON CONFLICT (review_id, name) DO UPDATE SET body = EXCLUDED.body`, r.ID, names, bodies)
		})
		if err != nil {
			// still failing: the files wait in ckPending (unless rewritten since) for the next checkpoint or the
			// review's end, so a resume on another machine doesn't pay for them again
			log.Printf("checkpointing %s of review %s: %v", strings.Join(names, ", "), r.ID, err)
			r.ckMu.Lock()
			if r.ckPending == nil {
				r.ckPending = map[string][]byte{}
			}
			for n, b := range p {
				if _, newer := r.ckPending[n]; !newer {
					r.ckPending[n] = b
				}
			}
			r.ckBusy = false
			r.ckMu.Unlock()
			return
		}
	}
}

// persistArtifacts moves a finished review's files from its scratch folder into the database. The model runs' raw logs
// (run-*.jsonl) stay on this machine for debugging and can be lost: the review keeps each run's cost, turns and error
// (Runs), and nothing reads a log after its run; the worktree and the context pack are rebuilt from GitHub.
func (r *Review) persistArtifacts() {
	r.storeCheckpoints() // first: the database never ends with an older copy of a file than the one moved there
	r.artMu.Lock()
	defer r.artMu.Unlock()
	if r.users > 0 {
		return // a chat or the explainer still reads the files: the last to give them back stores them
	}
	r.mu.Lock()
	skip := r.deleted || r.Status == "running" // the pipeline still reads and writes its scratch files
	r.mu.Unlock()
	if skip {
		return
	}
	ents, _ := os.ReadDir(r.dir())
	for _, e := range ents {
		n := e.Name()
		if !e.Type().IsRegular() || n == "review.json" || n == "events.json" || strings.HasSuffix(n, ".tmp") || strings.HasPrefix(n, "run-") || strings.HasPrefix(n, "claude-") {
			continue
		}
		p := filepath.Join(r.dir(), n)
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if err := dbExec(`INSERT INTO review_files (review_id, name, body) VALUES ($1, $2, $3)
			ON CONFLICT (review_id, name) DO UPDATE SET body = EXCLUDED.body`, r.ID, n, b); err != nil {
			log.Printf("storing %s of review %s: %v", n, r.ID, err)
			continue
		}
		os.Remove(p)
	}
	os.RemoveAll(filepath.Join(r.dir(), "ctx")) // the context pack (code excerpts) is rebuilt from GitHub when needed
}

// borrow puts the review's files back in its scratch folder for a reader (a review chat, the explainer) and keeps them
// there until it calls giveBack: another reader finishing first doesn't move them into the database under it.
// hold keeps r in the store (sweepStore) until the returned release is called: for work that holds the pointer
// across model runs or GitHub calls and saves it as it goes.
func (r *Review) hold() (release func()) {
	r.holds.Add(1)
	var once sync.Once
	return func() { once.Do(func() { r.holds.Add(-1) }) }
}

func (r *Review) borrow() {
	r.artMu.Lock()
	r.users++
	r.artMu.Unlock()
	r.materialize()
}

func (r *Review) giveBack() {
	r.artMu.Lock()
	r.users--
	r.artMu.Unlock()
	r.persistArtifacts()
}

// materialize puts the files Claude reads when answering questions back into the scratch folder.
func (r *Review) materialize() {
	r.artMu.Lock()
	defer r.artMu.Unlock()
	os.MkdirAll(r.dir(), privDir)
	os.WriteFile(filepath.Join(r.dir(), "review.json"), r.snapshot(), privFile)
	for _, n := range []string{"pr.diff", "commits.txt"} {
		p := filepath.Join(r.dir(), n)
		if _, err := os.Stat(p); err == nil {
			continue
		}
		if b := r.artifact(n); b != nil {
			os.WriteFile(p, b, privFile)
		}
	}
}

// reviewFolder writes a stored review and its files into its scratch folder (for prism eval) and returns it.
func reviewFolder(id string) (string, error) {
	r := getReview(id)
	if r == nil {
		return "", fmt.Errorf("no review %s in the database", id)
	}
	r.materialize()
	err := dbRows(`SELECT name, body FROM review_files WHERE review_id = $1`, []any{id}, func(row pgx.Rows) error {
		var n string
		var b []byte
		if err := row.Scan(&n, &b); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(r.dir(), filepath.Base(n)), b, privFile)
	})
	return r.dir(), err
}

func deleteReview(id string) error {
	ctx, cancel := dbCtx()
	defer cancel()
	return pgx.BeginFunc(ctx, pool(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM messages WHERE thread = $1`, "review:"+id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM chat_reads WHERE thread = $1`, "review:"+id); err != nil { // attention.go
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM reviews WHERE id = $1`, id) // events and files go with it
		return err
	})
}

// ---- pipeline ----

var prRe = []*regexp.Regexp{
	regexp.MustCompile(`github\.com/([\w.-]+)/([\w.-]+)/pull/(\d+)`),
	regexp.MustCompile(`^([\w.-]+)/([\w.-]+)#(\d+)$`),
}

func parsePRRef(s string) (owner, name string, num int, err error) {
	s = strings.TrimSpace(s)
	for _, re := range prRe {
		m := re.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		// checked as variables, not m[1]: CodeQL tracks a check on a variable to its later uses, not on an index
		if owner, name = m[1], m[2]; safeSegment(owner) && safeSegment(name) {
			fmt.Sscan(m[3], &num)
			return owner, name, num, nil
		}
	}
	return "", "", 0, fmt.Errorf("not a pull request link: %q (expected https://github.com/owner/repo/pull/123 or owner/repo#123)", s)
}

// confirmErr asks the UI to confirm before spending a lot of the user's Claude usage.
type confirmErr struct{ msg string }

func (e confirmErr) Error() string { return "Confirm to continue: " + e.msg }

type reviewOpts struct {
	URL, Depth string
	Confirm    bool
	Pin        string     // eval -live: review this head SHA
	Trigger    *Trigger   // set when no person started it in the app
	Run        RunOptions // a re-run: fresh, findings only, a base, guidance (rereview.go)
}

// Trigger records what started an automatic review, and where to report back.
type Trigger struct {
	Source string      `json:"source"`          // github | action | slack | comment
	Event  string      `json:"event,omitempty"` // e.g. opened, synchronize, workflow_dispatch
	By     string      `json:"by,omitempty"`    // GitHub login or Slack user id
	Slack  *SlackReply `json:"slack,omitempty"` // where to answer in Slack
	// threads of earlier reviews this one replaced: they get the answer too
	AlsoSlack []SlackReply `json:"also_slack,omitempty"`
	At        string       `json:"at,omitempty"`
	Head      string       `json:"head,omitempty"`  // the head the trigger was for, when it said (a push's webhook)
	Depth     string       `json:"depth,omitempty"` // the depth it asked for (triggerReview)
}

type SlackReply struct {
	Channel  string `json:"channel"`
	ThreadTS string `json:"thread_ts"`
}

// startHooks run when a triggered review is queued; doneHooks after any review ends (done, error or stopped).
// runHooks starts each in its own goroutine and none fails the review, so their order does not matter.
// Add a new hook here. (Functions, not vars: a package-level slice of these would make an initialization cycle.)
func startHooks() []func(*Review) { return []func(*Review){stickyStart} }

func doneHooks() []func(*Review) {
	return []func(*Review){autoPost, learnLinks, slackDone, statusDone} // autoPost draws the summary comment last
}

func runHooks(hooks []func(*Review), r *Review) {
	for _, h := range hooks {
		go func() {
			defer func() {
				if p := recover(); p != nil {
					log.Printf("hook for %s panicked: %v", r.ID, p)
				}
			}()
			h(r)
		}()
	}
}

func startReviewWith(o reviewOpts) (*Review, error) {
	url, depth, confirm, pin := o.URL, o.Depth, o.Confirm, o.Pin
	owner, name, num, err := parsePRRef(url)
	if err != nil {
		return nil, err
	}
	if !githubConnected() { // a review reads the PR and its code from GitHub
		return nil, errNoGitHub
	}
	if _, ok := presets[depth]; depth != "" && !ok {
		return nil, fmt.Errorf("unknown depth %q (quick, standard or deep)", depth)
	}
	// one question that names every reason: confirming it confirms all of them
	var ask []string
	confirmDepth := depth
	if o.Run.RecheckOnly { // only verifiers run: the depth's question is about the reviewer
		confirmDepth = ""
	}
	rl := lastRateLimit()
	if o.Trigger != nil && rl != nil && rl.ResetsAt > 0 && time.Unix(rl.ResetsAt, 0).After(time.Now()) {
		rl = nil // high usage with a known reset: an automatic review waits for it in the queue (pausedAtTurn)
	}
	if msg := needsConfirm(confirmDepth, rl); msg != "" {
		ask = append(ask, msg)
	}
	// Over budget, an automatic review is queued all the same: it pauses at its turn (pausedAtTurn) with reason budget,
	// and continues by itself when an admin raises the budget or the month turns. Nobody is there to confirm it.
	if why := overBudget(); why != "" && o.Trigger == nil {
		ask = append(ask, why)
	}
	if len(ask) > 0 && !confirm {
		return nil, confirmErr{strings.Join(ask, "; and ")}
	}
	now := time.Now()
	r := &Review{
		ID:     fmt.Sprintf("%s-%s-%d-%s", owner, name, num, now.Format("20060102-150405")),
		Status: "running", CreatedAt: now.Format(time.RFC3339), Model: mainModel(), InputURL: url, depth: depth, pin: pin, Replay: pin != "",
		PR:       PRInfo{Owner: owner, Repo: name, Number: num, URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, name, num)},
		Findings: []*Finding{}, Files: []*DiffFile{}, Walkthrough: []WalkItem{}, Checklist: []ChecklistItem{}, Questions: []string{},
		Trigger: o.Trigger, opts: o.Run, base: o.Run.Base, Guided: o.Run.Guidance,
	}
	if b := o.Run.Base; b != nil { // a continuation shows its pull request's title (lists, Problems) before it reads it again
		b.mu.Lock()
		r.PR.Title = b.PR.Title
		b.mu.Unlock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.seq, r.created, r.used = reviewSeq.Add(1), now, now
	store.Lock()
	r.ID = uniqueIDLocked(r.ID)
	store.m[r.ID] = r
	store.Unlock()
	r.save() // in the database from the start, so every query sees it
	reviewQueued(r)
	r.emit(Event{Phase: "queued", Message: "Queued"})
	if r.Trigger != nil {
		runHooks(startHooks(), r)
	}
	go func() {
		defer cancel()
		err := r.runSafe(ctx)
		r.mu.Lock()
		stopped, why := r.stopReq, r.stopWhy
		if why == "" {
			why = stoppedMsg
		}
		if stopped {
			r.Status, r.Error, r.Stopped = "error", why, true
		} else if err != nil {
			r.Status, r.Error = "error", err.Error()
		}
		r.mu.Unlock()
		reviewEnded(r, err, stopped) // paused, retried or needing a person: before the end hooks tell GitHub (recovery.go)
		if stopped {
			r.emit(Event{Phase: "error", Message: why})
		} else if err != nil {
			r.emit(Event{Phase: "error", Message: err.Error()})
		}
		r.save()
		r.persistArtifacts()
		runHooks(doneHooks(), r)
		r.dropTree()
	}()
	return r, nil
}

// runSafe runs the review and turns a panic into a failed review: one PR's odd content must never stop prism for
// everyone.
func (r *Review) runSafe(ctx context.Context) error {
	return noPanic("review "+r.ID, func() error { return r.run(ctx) })
}

// noPanic runs f, turning a panic into an error (logged with its stack).
func noPanic(what string, f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("%s panicked: %v\n%s", what, p, debug.Stack())
			err = fmt.Errorf("prism hit an internal error reviewing this pull request: %v", p)
		}
	}()
	return f()
}

// dropTree removes the review's checkout when it ends (done, failed or stopped): a PR's author could push again and
// again and fill the disk with one full checkout per push. Ask and chat check the head out again, shared per commit
// and removed after a day (chatTree).
func (r *Review) dropTree() {
	if _, err := os.Stat(r.tree()); err != nil {
		return
	}
	r.mu.Lock()
	o, n := r.PR.Owner, r.PR.Repo
	r.mu.Unlock()
	removeWorktree(o, n, r.tree())
	os.RemoveAll(r.tree())
}

const stoppedMsg = "Stopped by you"

// stop cancels a running or queued review. Claude runs are killed through their context.
func (r *Review) stop() error { return r.stopWith("") }

// stopWith stops the review and gives the reason it ends with ("" is a person stopping it: stoppedMsg).
func (r *Review) stopWith(why string) error {
	r.mu.Lock()
	if r.Status != "running" || r.cancel == nil {
		r.mu.Unlock()
		return fmt.Errorf("this review is not running")
	}
	if !r.stopReq { // the first reason stands
		r.stopReq, r.stopWhy = true, why
	}
	r.mu.Unlock()
	r.emit(Event{Phase: "stopping", Message: "Stopping…"})
	r.cancel()
	return nil
}

// How many reviews run at once is a setting (reviewsAtOnce, 1 by default: parallel reviews are how a 5-hour window gets
// burned). The rest wait, still "running".
var reviewSlot = &slot{limit: reviewsAtOnce}

const maxReviewsAtOnce = 8

func reviewsAtOnce() int { return min(max(getSettings().ReviewsAtOnce, 1), maxReviewsAtOnce) }

// slot hands out limit() places in order of arrival within two classes: a review a person started in the app goes
// ahead of every automatic one (webhook, Action, Slack, comment) and the nightly dream, which would otherwise keep
// them waiting behind a whole backlog. People start reviews rarely, so the automatic ones still get their turn.
// Two holders never share a key (a pull request): the second waits, and whoever is behind it may go first.
type slot struct {
	mu        sync.Mutex
	limit     func() int // nil: 1
	running   []holder
	high, low []*waiter
}

// holder is who has a place: id names it, key is what only one may work on at a time ("" for nothing).
type holder struct{ id, key string }

type waiter struct {
	holder
	ch chan struct{} // closed when the place is handed over
}

// acquire waits for a place; queued, when it has to wait, is told how many others wait ahead of it and who is running.
func (s *slot) acquire(ctx context.Context, h holder, high bool, queued func(ahead int, running []string)) error {
	w := &waiter{h, make(chan struct{})}
	s.mu.Lock()
	ahead := len(s.high)
	if high {
		s.high = append(s.high, w)
	} else {
		ahead += len(s.low)
		s.low = append(s.low, w)
	}
	s.dispatch()
	var running []string
	for _, o := range s.running {
		running = append(running, o.id)
	}
	s.mu.Unlock()
	select {
	case <-w.ch:
		return nil
	default:
	}
	if queued != nil {
		queued(ahead, running)
	}
	select {
	case <-w.ch:
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		waiting := s.drop(w)
		s.mu.Unlock()
		if !waiting { // handed over at the same moment: pass it on
			s.release(h)
		}
		return ctx.Err()
	}
}

// drop takes w off the waiting lists; false when it isn't there (a place was handed to it).
func (s *slot) drop(w *waiter) bool {
	for _, l := range []*[]*waiter{&s.high, &s.low} {
		if i := slices.Index(*l, w); i >= 0 {
			*l = slices.Delete(*l, i, i+1)
			return true
		}
	}
	return false
}

// release gives h's place back and hands it on.
func (s *slot) release(h holder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.running, h); i >= 0 {
		s.running = slices.Delete(s.running, i, i+1)
	}
	s.dispatch()
}

// wake hands out places a raised limit just opened.
func (s *slot) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dispatch()
}

// dispatch fills the free places: the oldest person-started waiter whose key is free, else the oldest other one.
// The caller holds s.mu.
func (s *slot) dispatch() {
	limit := 1
	if s.limit != nil {
		limit = s.limit()
	}
	for len(s.running) < limit {
		w := s.next()
		if w == nil {
			return
		}
		s.drop(w)
		s.running = append(s.running, w.holder)
		close(w.ch)
	}
}

func (s *slot) next() *waiter {
	for _, l := range [][]*waiter{s.high, s.low} {
		for _, w := range l {
			if w.key == "" || !slices.ContainsFunc(s.running, func(h holder) bool { return h.key == w.key }) {
				return w
			}
		}
	}
	return nil
}

func (r *Review) acquire(ctx context.Context) (func(), error) {
	r.mu.Lock()
	high := r.Trigger == nil && !r.Replay // started by a person in the app
	h := holder{r.ID, strings.ToLower(fmt.Sprintf("%s/%s#%d", r.PR.Owner, r.PR.Repo, r.PR.Number))}
	r.mu.Unlock()
	err := reviewSlot.acquire(ctx, h, high, func(ahead int, running []string) {
		msg := "Queued behind " + strings.Join(running, ", ")
		if ahead > 0 {
			msg += fmt.Sprintf(" and %d more", ahead)
		}
		r.emit(Event{Phase: "queued", Message: msg})
	})
	if err != nil {
		return nil, err
	}
	return func() { reviewSlot.release(h) }, nil
}

// notStartedPrefix starts the error of a queued review whose turn came with the budget or the usage window used up.
const notStartedPrefix = "not started: "

// pausedAtTurn is why a review must not run now, and when that ends (zero: not known). Checked again when its turn
// comes: a burst of pull requests all passes the check at the door before any of them has spent anything. A paused
// model holds every review (its first run would fail); the budget and high usage hold those nobody is there to
// confirm.
func (r *Review) pausedAtTurn() (string, time.Time) {
	if until, why := modelPaused(); !until.IsZero() {
		return why, until
	}
	r.mu.Lock()
	auto := r.Trigger != nil
	r.mu.Unlock()
	if !auto {
		return "", time.Time{}
	}
	if why := overBudget(); why != "" {
		return why, time.Time{}
	}
	rl := lastRateLimit()
	if why := needsConfirm("", rl); why != "" {
		if rl != nil && rl.ResetsAt > 0 && time.Unix(rl.ResetsAt, 0).After(time.Now()) {
			return why, time.Unix(rl.ResetsAt, 0)
		}
		return why, time.Time{}
	}
	return "", time.Time{}
}

const ignoreGlobs = ".github/workflows/**,**/package-lock.json,**/yarn.lock,**/pnpm-lock.yaml,**/*.min.js,**/dist/**"

// prInput is everything the pipeline needs after the PR is fetched and checked out.
type prInput struct {
	Tree, BaseRef, MergeBase string
	DiffArgs                 []string // what follows `git diff`: merge-base, HEAD and the pathspec
	DiffText, Stat, Commits  string
	Title, Body              string
	Existing                 string
	PostedFPs                map[string]bool
	Issues                   string
	Related                  []Related // linked repositories, checked out read-only at their default branch
	SelfRole                 string    // what lives in this repository, from its settings
	SelfPrivate              bool      // the repository is private: its review may name private linked repositories' code
}

func (r *Review) run(ctx context.Context) error {
	release, err := r.acquire(ctx)
	if err != nil {
		return err
	}
	defer func() { release() }()
	// a limit with a known end keeps the review waiting in the queue, its place given up meanwhile; one without
	// (the budget) ends it paused, and prism continues it when the budget allows (recovery.go)
	for {
		why, until := r.pausedAtTurn()
		if why == "" {
			break
		}
		if until.IsZero() && overBudget() != "" {
			return pauseErr{reason: "budget", scope: "budget", why: notStartedPrefix + why}
		}
		if until.IsZero() {
			// high usage with no known reset is a warning, not a limit: this review waits and looks again, but the
			// provider isn't paused (people's reviews, chats and dreaming still run, and their runs refresh the reading)
			return pauseErr{reason: "model_limit", why: notStartedPrefix + why, until: pausedRetryAt(pollClock())}
		}
		release()
		release = func() {}
		r.emit(Event{Phase: "queued", Message: "Waiting: " + why + "; continues at " + until.Format("3:04 PM")})
		if err := waitPause(ctx, until); err != nil {
			return err
		}
		if release, err = r.acquire(ctx); err != nil {
			release = func() {}
			return err
		}
	}
	r.mu.Lock()
	r.StartedAt = time.Now().Format(time.RFC3339)
	r.mu.Unlock()
	r.save() // a restart tells a review cut off at work from one still waiting (resumeInterrupted)
	reviewStarted(r)
	t0 := time.Now()
	gh := newGH()
	pr := &ghPR{}
	r.emit(Event{Phase: "fetch", Message: "Loading pull request"})
	if err := gh.do("GET", fmt.Sprintf("repos/%s/%s/pulls/%d", r.PR.Owner, r.PR.Repo, r.PR.Number), nil, pr); err != nil {
		return err
	}
	// recorded only: a review started on a closed PR was started on purpose, and isn't stopped for it (prstate.go)
	if state, at := restPRState(pr); state != "" && r.pin == "" {
		if prev, err := setPRState(r.PR.Owner, r.PR.Repo, r.PR.Number, state, pr.Base.Ref, at); err != nil {
			log.Printf("pull request state of %s: %v", r.ID, err)
		} else {
			prLearnEffects(r.PR.Owner, r.PR.Repo, r.PR.Number, state, prev) // a merge or close settles what it taught
		}
	}
	// Before anything is fetched: the PR's author decides its size, and a huge one would fill the disk and memory.
	if n := pr.Additions + pr.Deletions; n > maxPRLines() {
		return fmt.Errorf("PR too large to review: %d changed lines (the limit is %d, PRISM_MAX_PR_LINES)", n, maxPRLines())
	}
	if why := lowDisk(0); why != "" {
		return fmt.Errorf("not checked out: %s", why)
	}
	os.MkdirAll(r.dir(), privDir)
	head, err := checkout(r.PR.Owner, r.PR.Repo, pr, r.tree(), func(m string) { r.emit(Event{Phase: "fetch", Message: m}) })
	if err != nil {
		return err
	}
	tree := r.tree()
	if r.pin != "" && r.pin != head { // eval -live replays a case at its recorded head
		if _, err := gitTree(tree, "checkout", "--detach", "-q", r.pin); err != nil {
			return fmt.Errorf("recorded head %s is not available: %w", r.pin, err)
		}
		head = r.pin
	}
	mergeBase, err := git(tree, "merge-base", "origin/"+pr.Base.Ref, "HEAD")
	if err != nil {
		return err
	}
	in := prInput{Tree: tree, BaseRef: "origin/" + pr.Base.Ref, MergeBase: strings.TrimSpace(mergeBase), Title: pr.Title, Body: pr.Body}
	in.DiffArgs = []string{in.MergeBase, "HEAD", "--", "."}
	for _, g := range strings.Split(ignoreGlobs, ",") {
		in.DiffArgs = append(in.DiffArgs, ":(exclude,glob)"+g)
	}
	if in.DiffText, err = gitCapped(tree, maxDiffBytes(), append([]string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "-M"}, in.DiffArgs...)...); err != nil {
		if errors.Is(err, errTooLarge) {
			return fmt.Errorf("PR too large to review: its diff is over %s (PRISM_MAX_DIFF_MB)", diskSize(maxDiffBytes()))
		}
		return err
	}
	in.Stat, _ = git(tree, append([]string{"diff", "--stat=120", "--no-ext-diff", "--no-textconv"}, in.DiffArgs...)...)
	in.Commits, _ = git(tree, "log", "--no-color", "--format=%h %s", in.MergeBase+"..HEAD")
	r.mu.Lock()
	r.PR = PRInfo{Owner: r.PR.Owner, Repo: r.PR.Repo, Number: pr.Number, Title: pr.Title, URL: pr.HTMLURL,
		Author: pr.User.Login, AuthorAvatar: pr.User.AvatarURL, AuthorBot: pr.User.Type == "Bot", Base: pr.Base.Ref, HeadRef: pr.Head.Ref, HeadSHA: head,
		Body: pr.Body, Additions: pr.Additions, Deletions: pr.Deletions, ChangedFiles: pr.Changed, Draft: pr.Draft}
	r.mu.Unlock()
	if r.pin == "" {
		statusStart(r) // the head is known now: mark it pending on GitHub (before any final status can be set)
	}
	if strings.TrimSpace(in.DiffText) == "" {
		r.mu.Lock()
		r.Files = parseDiff(in.DiffText)
		r.mu.Unlock()
		return fmt.Errorf("nothing to review: the diff is empty after ignoring %s", ignoreGlobs)
	}
	r.emit(Event{Phase: "fetch", Message: "Reading earlier comments and linked issues"})
	var existing []ghComment
	if r.pin == "" { // eval -live is a first review: earlier comments carry the very findings the case labels as true
		existing = prComments(gh, r.PR.Owner, r.PR.Repo, r.PR.Number)
		in.Existing, in.PostedFPs = formatExisting(existing, prismLogin())
	}
	var issueAuthors []string
	in.Issues, issueAuthors = linkedIssues(gh, pr.Body, r.PR.Owner, r.PR.Repo)
	if c, ok := repoConfig(r.PR.Owner, r.PR.Repo); ok && c.Push && r.pin == "" {
		wo := reviewWritersOnly(r, pr.User.Login, existing, issueAuthors, prismLogin())
		r.mu.Lock()
		r.WritersOnly = wo
		r.mu.Unlock()
	}
	if rel := relatedOf(r.PR.Owner, r.PR.Repo); len(rel) > 0 {
		say := func(m string) { r.emit(Event{Phase: "fetch", Message: m}) }
		if rel = relatedForAudience(pr.Base.Repo.Private, rel, say); len(rel) > 0 {
			r.emit(Event{Phase: "fetch", Message: fmt.Sprintf("Checking out %d related repositories", len(rel))})
			in.Related = checkoutRelated(rel, say)
		}
	}
	if c, ok := repoConfig(r.PR.Owner, r.PR.Repo); ok {
		in.SelfRole = c.Role
	}
	in.SelfPrivate = pr.Base.Repo.Private
	r.timing("fetch", t0)
	return r.review(ctx, in)
}

// The size limits on a pull request's own diff. GitHub's line count includes lockfiles and other ignored paths, so
// its limit is generous; the diff prism actually reads (without them) is capped in bytes.
const (
	defaultMaxPRLines = 100000 // PRISM_MAX_PR_LINES overrides it
	defaultMaxDiffMB  = 10     // PRISM_MAX_DIFF_MB overrides it
)

func maxPRLines() int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("PRISM_MAX_PR_LINES"))); err == nil && v > 0 {
		return v
	}
	return defaultMaxPRLines
}

func maxDiffBytes() int64 {
	if v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("PRISM_MAX_DIFF_MB")), 10, 64); err == nil && v > 0 {
		return v << 20
	}
	return defaultMaxDiffMB << 20
}

// timing records how long a phase took, in ms, for review.json's timings.
func (r *Review) timing(phase string, since time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Timings == nil {
		r.Timings = map[string]int64{}
	}
	r.Timings[phase] += time.Since(since).Milliseconds()
}

// addRun records one Claude run's cost. Stubs in tests leave the numbers at zero; the row is still kept.
func (r *Review) addRun(st *RunStats, err error) {
	if err != nil {
		st.ErrorClass = errClass(err)
		if st.ErrorClass == "" {
			st.ErrorClass = "other"
		}
	}
	r.mu.Lock()
	r.Runs = append(r.Runs, *st)
	r.mu.Unlock()
}

// review is the pipeline after fetch: context pack, preset, review pass(es) and explainer, merge and gates,
// verification, calibration. It never touches GitHub, so tests drive it with a stubbed runModel.
func (r *Review) review(ctx context.Context, in prInput) error {
	tree := in.Tree
	files := parseDiff(in.DiffText)
	t0 := time.Now()
	r.mu.Lock()
	r.Files = files
	owner, repo, num, head := r.PR.Owner, r.PR.Repo, r.PR.Number, r.PR.HeadSHA
	r.mu.Unlock()

	// whatever ends the pipeline, its checkpoints are in the database when it returns
	defer r.storeCheckpoints()
	r.checkpoint("pr.diff", []byte(in.DiffText)) // for ask/chat, which read the review dir, and a resume
	r.checkpoint("commits.txt", []byte(in.Commits))

	// Re-reviews continue from the last review point (rereview.go, incremental.go): a base review of this PR, and
	// what this run takes from it. eval -live (pin) is a first review: it must not see its own labels, and must not
	// relabel newer reviews from an older head.
	if r.pin == "" {
		markAddressed(tree, owner, repo, num, head, r.ID)
	}
	r.mu.Lock()
	r.Engine = engineVersion()
	r.mu.Unlock()
	cp := r.planContinuation(tree, in.DiffText, files, head)
	if cp.base != nil {
		r.mu.Lock()
		r.BaseReview, r.BaseHead = cp.base.ID, cp.baseHead
		r.Continued = &Continued{Mode: cp.label, NewEngine: cp.stale}
		r.mu.Unlock()
	}
	if cp.mode == modeCopy {
		if r.copyIfUnchanged(ctx, cp.base, tree, in.DiffText, files, in.PostedFPs) {
			r.timing("context", t0)
			r.save()
			return nil
		}
		cp.mode = modeCarry // it couldn't copy: file by file, where every file is unchanged
	}
	switch {
	case cp.mode == modeCarry && cp.label == "recheck":
		r.emit(Event{Phase: "review", Message: fmt.Sprintf("Re-checking the findings of review %s with the current model and prompts", cp.base.ID)})
	case cp.mode == modeCarry && cp.partial:
		r.emit(Event{Phase: "review", Message: fmt.Sprintf("Resuming review %s: %d review shards finished, %d files left to review", cp.base.ID, len(cp.done), len(cp.review))})
	case cp.mode == modeCarry && len(cp.review) == 0 && r.Guided != nil:
		r.emit(Event{Phase: "verify", Message: fmt.Sprintf("Same patch as %s: verifying its findings again with the team's notes", cp.base.ID)})
	case cp.mode == modeCarry:
		r.emit(Event{Phase: "review", Message: fmt.Sprintf("Continuing from review %s file by file: %d files changed since %s, %d unchanged", cp.base.ID, len(cp.review), short(cp.baseHead), len(cp.keep))})
	}
	if cp.stale && cp.base != nil {
		r.emit(Event{Phase: "review", Message: fmt.Sprintf("Review %s was made with other prompts or another model: its findings are checked again, none of its verdicts is reused", cp.base.ID)})
	}

	r.emit(Event{Phase: "fetch", Message: "Building the review context"})
	ctxDir := filepath.Join(r.dir(), "ctx")
	os.MkdirAll(ctxDir, privDir)
	write := func(name, text string) { os.WriteFile(filepath.Join(ctxDir, name), []byte(text), privFile) }
	write("pr.diff", in.DiffText)
	write("commits.txt", in.Commits)
	write("functions.diff", functionsDiff(tree, in.DiffArgs, in.DiffText))
	advisories := r.startAdvisories(ctx, owner, repo, tree, in.MergeBase) // known vulnerabilities in changed dependencies (advisory.go)

	var changed []string
	changedSet := map[string]bool{}
	for _, f := range files {
		changed = append(changed, f.Path)
		changedSet[f.Path] = true
	}
	instructions, truncated := repoInstructions(tree, in.BaseRef, changed, 30000)
	learn := learningsFor(owner, repo, sharedLearnings(owner, repo, in.BaseRef), in.SelfPrivate)
	previous, prev := "", map[string]prevFinding{}
	if r.pin == "" {
		previous, prev = previousRuns(owner, repo, num, r.ID, in.PostedFPs)
	}
	cat := buildCatalog(tree, in.BaseRef, in.MergeBase, owner+"/"+repo)
	sensitiveModels := map[string]bool{}
	for _, f := range cat {
		if f.Kind == "data_class" && strings.HasPrefix(f.Object, "SENSITIVE") && len(f.Evidence) > 0 {
			sensitiveModels[f.Evidence[0].Path] = true
		}
	}
	callersMD, callersTop, callerCount := callerHits(tree, files, 5, 40)
	write("callers.md", callersMD)
	depsTop, depsMD, depRepos, err := dependents(ctx, owner, repo, tree, in.MergeBase, files, in.SelfPrivate) // the code graph (graph_query.go)
	if err != nil {
		return fmt.Errorf("the code graph of %s/%s: %w", owner, repo, err)
	}
	write("dependents.md", orNone(depsMD))
	in.Related = append(in.Related, readGraphRepos(owner+"/"+repo, in.SelfPrivate, depRepos, in.Related, func(m string) { r.emit(Event{Phase: "fetch", Message: m}) })...)
	leads := taintLeads(files, tree, cat, 8)
	write("taint-leads.md", orNone(renderLeads(leads, 8, 0)))
	catalog := renderCatalog(cat, changedSet, in.DiffText, 4000)
	write("catalog.md", orNone(renderCatalog(cat, changedSet, in.DiffText, 1<<30)))
	// What the reviewer focuses on, and the verdicts that may carry over to findings it raises again.
	focus, focusFiles, prevVerdicts, prevRv := "(none)", []*DiffFile(nil), map[string][]Verdict(nil), (*Review)(nil)
	switch cp.mode {
	case modeAncestor:
		prevRv = cp.base
		focus, focusFiles, prevVerdicts = r.focusSince(cp.base, tree, in.DiffArgs, ctxDir)
		r.mu.Lock()
		if r.Continued != nil {
			r.Continued.Changed = len(focusFiles)
		}
		r.mu.Unlock()
	case modeCarry:
		focusFiles = cp.review
		if len(cp.review) > 0 {
			focus = cp.carryFocus()
		}
		r.mu.Lock()
		r.Continued.Changed, r.Continued.Shards = len(cp.review), len(cp.done)
		r.mu.Unlock()
	}
	if cp.stale || r.Guided != nil {
		prevVerdicts = nil // other prompts or another model, or the team's notes: every finding is verified again
	}
	// A refuted finding stays suppressed only while its code is unchanged (at the same head, or the push since didn't
	// touch it) and its verdict came from this engine. Otherwise one bad verifier would silence a real bug for
	// the life of the PR, or an old prompt's verdict would outlive the prompt.
	for fp, p := range prev {
		if p.Status == "refuted" && refutedStale(p, head, r.Engine, cp, focusFiles) {
			delete(prev, fp)
			previous = markRefutedStale(previous, fp)
		}
	}
	logged, err := queryDecisions(owner+"/"+repo, decisionsSince())
	if err != nil {
		return fmt.Errorf("the decisions of %s/%s: %w", owner, repo, err)
	}
	decided := latestDecisions(logged)
	priors := categoryStats(decided)
	var dismissed, others []Decision
	for _, d := range decided {
		if r.pin != "" && d.PR == num { // eval -live: this PR's decisions are its labels
			continue
		}
		others = append(others, d)
		if personSetAside(d) {
			dismissed = append(dismissed, d)
		}
	}

	p, why, err := choosePreset(r.depth, files, leads, sensitiveModels)
	if err != nil {
		return err
	}
	reviewModel := p.ReviewModel
	if reviewModel == "" {
		reviewModel = mainModel()
	}
	r.mu.Lock()
	reviewModel = resolveModel(reviewModel)
	r.Preset, r.Model = &PresetInfo{Name: p.Name, Reason: why}, reviewModel
	r.mu.Unlock()
	r.emit(Event{Phase: "review", Message: fmt.Sprintf("Depth: %s (%s)", p.Name, why)})
	if len(truncated) > 0 {
		r.emit(Event{Phase: "review", Message: "Instructions clipped to fit: " + strings.Join(truncated, ", ")})
	}

	turns := p.turnsFor(files)
	base := map[string]string{
		"ctx": ctxDir, "out": ctxDir, "title": untrustedText(in.Title), "body": untrustedText(clip(in.Body, 4000)), "stat": in.Stat,
		"instructions": orNone(instructions), "learnings": orNone(untrustedText(learn)), "existing": orNone(in.Existing),
		"issues": orNone(in.Issues), "previous": orNone(previous), "catalog": orNone(catalog),
		"leads": orNone(renderLeads(leads, p.InlineLeads, 3)), "callers": orNone(callersTop), "dependents": orNone(depsTop),
		"turns": fmt.Sprint(turns), "stop_at": fmt.Sprint(turns * 7 / 10), "lead_calls": fmt.Sprint(turns * 4 / 10),
		"focus": focus, "related": orNone(renderRelated(in.SelfRole, in.Related)),
		"team_notes": teamNotes(r.Guided), // appended to the review and verify prompts (withTeamNotes)
	}
	// what other repositories changed that this one must follow (dreaming's "explain" switch, dream_explain_follow.go)
	base["must_follow"] = orNone(mustFollowBlock(owner, repo, in.SelfPrivate))
	adv := advisories() // waits at most prAdvisoryWait, beside the context build
	base["advisories_note"] = adv.promptNote()
	if adv != nil {
		r.mu.Lock()
		r.Advisories = adv.view
		r.mu.Unlock()
	}
	r.mu.Lock()
	r.Related = in.Related
	r.mu.Unlock()
	sctx, scancel := context.WithCancel(ctx) // a review that stops or fails stops it too
	defer scancel()
	sameChanges := r.startSameChange(sctx, sameInput{self: owner + "/" + repo, tree: tree, mergeBase: in.MergeBase, ctxDir: ctxDir, num: num,
		files: files, related: in.Related, adv: adv, decided: decided, prev: cp.base, stale: cp.stale, preset: p}) // beside the review pass
	readDirs := append([]string{ctxDir}, relatedDirs(in.Related)...)
	keepCats := keptCategories(instructions + "\n" + learn)
	maps.Copy(keepCats, keptFromDecisions(others))

	// Review pass(es) and the explainer run side by side. A failed review cancels the explainer. A file-by-file run
	// reviews only the files that changed (none: the reviewer doesn't run); a resume at the same head runs the shards
	// its base didn't finish, as they were.
	reviewFiles, scope := files, ""
	if cp.mode == modeCarry {
		reviewFiles = cp.review
		scope = "the files in the annotated diff below: they changed since the last review, whose findings for the other files were carried over"
	}
	var shards [][]*DiffFile
	switch {
	case len(cp.unfinish) > 0:
		shards = cp.unfinish
	case len(reviewFiles) > 0:
		shards = [][]*DiffFile{reviewFiles}
		if p.MaxShards > 1 {
			shards = shard(reviewFiles, p.MaxShards)
		}
	}
	explain := p.ExplainModel != "-"
	// the PR's story is what it was; without one (the base's explainer failed, or it ran before every depth had one)
	// the explainer runs, a re-check at the same head too, so this review's post carries the diagrams as well
	if cp.mode == modeCarry && (len(shards) == 0 || cp.sameHead) && cp.explainer != nil {
		r.mu.Lock()
		r.Explainer = cp.explainer
		r.mu.Unlock()
		r.save() // saved now, as a finished explainer is: a resume of this review cut off before render reuses it too
		explain = false
	}
	r.timing("context", t0)
	t1 := time.Now()
	if len(shards) > 0 {
		r.emit(Event{Phase: "review", Message: fmt.Sprintf("Reviewing (%d tool-call budget%s)", turns, map[bool]string{true: fmt.Sprintf(", %d shards", len(shards)), false: ""}[len(shards) > 1])})
	} else if cp.mode == modeCarry {
		r.emit(Event{Phase: "review", Message: fmt.Sprintf("Nothing new to review since %s: the reviewer doesn't run", cp.base.ID)})
	}
	ectx, ecancel := context.WithCancel(ctx)
	defer ecancel()
	var wg sync.WaitGroup
	if explain {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ex, err := explainRun(ectx, r, base, tree, readDirs, p.ExplainModel, p.ExplainEffort, p.ExplainBudget, p.ExplainTurns)
			r.mu.Lock()
			if err != nil {
				r.ExplainErr = err.Error()
			} else {
				r.Explainer = ex
			}
			r.mu.Unlock()
			if err != nil {
				r.emit(Event{Phase: "explain", Message: "Visual explainer failed: " + err.Error()})
			} else {
				r.emit(Event{Phase: "explain", Message: "Visual explainer ready"})
				r.save() // a resume reuses it
			}
		}()
	}
	var okRaws []rawReview
	var failedFiles, logs []string
	if len(shards) > 0 {
		okRaws, failedFiles, logs, err = r.runShards(ctx, shardRun{shards: shards, base: base, tree: tree, readDirs: readDirs, preset: p,
			model: reviewModel, turns: turns, leads: leads, callerCount: callerCount, sensitiveModels: sensitiveModels, scope: scope, done: cp.done})
		if err == nil && ctx.Err() != nil { // stopped: shards.json keeps what finished, for a resume
			err = ctx.Err()
		}
		if err != nil {
			ecancel()
			wg.Wait()
			return err
		}
	}
	wg.Wait()
	var raws []rawReview
	if len(cp.done) > 0 {
		shift := lineShifter(cp.oldFiles, files)
		for _, s := range cp.done {
			raws = append(raws, remapRaw(*s.Raw, shift))
		}
	}
	raws = append(raws, okRaws...)
	var raw rawReview
	if len(raws) > 0 {
		raw = combineRaws(raws)
	}
	r.checkpoint("raw-review.json", raw.encode())
	if len(shards) > 0 || explain {
		r.timing("review", t1)
	}

	r.mu.Lock()
	if unread := append(unreadFiles(logs, tree, reviewFiles), failedFiles...); len(unread) > 0 && len(shards) > 0 {
		r.Coverage = &Coverage{UnreadFiles: unread}
	} else if cp.findings() && cp.snap.Coverage != nil && len(shards) == 0 {
		r.Coverage = cp.snap.Coverage
	}
	r.mu.Unlock()
	r.save() // checkpoint: the expensive part is done

	env := newGateEnv(tree, in.MergeBase, files, cat, p)
	env.Related = map[string]string{}
	for _, rl := range in.Related {
		env.Related[strings.ToLower(rl.Repo)] = rl.Dir
	}
	env.PostedFPs, env.Previous, env.KeepCats = in.PostedFPs, prev, keepCats
	env.Priors, env.Dismissed = priors, dismissed
	r.checkpoint("replay.json", replayJSON(in.MergeBase, env))
	findings, alias := mergeFindings(toFindings(raw, tree, env))
	hs := raw.HeadsUps
	if cp.findings() { // the base's heads-ups about files this run didn't review again come with its findings
		for _, h := range cp.snap.HeadsUps {
			if p, _, _ := strings.Cut(h.From, ":"); h.From == "" || cp.keep[p] {
				hs = append(hs, h)
			}
		}
	}
	heads := checkHeadsUps(hs, env)
	stats := Stats{Raised: len(raw.Findings), Merged: len(raw.Findings) - len(findings)}
	findings, advDup := dropAdvisoryDuplicates(findings, adv) // the model repeating an advisory prism raises itself
	stats.Merged += advDup
	var carried, again []*Finding
	keptVerdicts, ids := map[string][]Verdict{}, map[string]string{}
	if cp.findings() {
		carried, again, keptVerdicts, ids = r.carryFindings(cp, files, in.PostedFPs, env, len(raw.Findings))
		var dup int
		findings, dup = dropCarriedDuplicates(findings, carried)
		stats.Merged += dup
		stats.Raised += len(carried)
	}
	verify := gate(findings, env, &stats)
	advFindings := r.advisoryFindings(adv, env, in.PostedFPs)
	r.mu.Lock()
	if cp.findings() && len(shards) == 0 && r.Preset != nil { // say why no review pass ran
		switch {
		case r.Guided != nil:
			r.Preset.Reason = fmt.Sprintf("run again with guidance from %s: the %d findings of %s verified again with the team's notes (the patch is unchanged, so no new review pass)",
				orDash(r.Guided.By), len(again), cp.base.ID)
		case len(again) > 0:
			r.Preset.Reason = fmt.Sprintf("nothing changed since %s: its %d findings verified again with the current model and prompts, no review pass", cp.base.ID, len(again))
		default:
			r.Preset.Reason = fmt.Sprintf("nothing changed since %s: its findings carried over, no review pass", cp.base.ID)
		}
	}
	r.overviewLocked(raw, len(shards) > 0, cp, alias, ids)
	all := mergeAdvisoryFindings(append(findings, carried...), advFindings, adv.ran(), &stats)
	r.Findings, r.Stats, r.HeadsUps = all, stats, heads
	r.mu.Unlock()
	if r.pin == "" {
		keepRemoved(r)
	}
	r.save()

	verify, verdicts := r.carryVerdicts(verify, prevRv, prevVerdicts, focusFiles, env)
	maps.Copy(verdicts, keptVerdicts)
	if len(again) > 0 {
		r.emit(Event{Phase: "verify", Message: fmt.Sprintf("Checking %d carried findings again", len(again))})
	}
	verify = append(verify, again...)
	t2 := time.Now()
	stop := r.verifyAll(ctx, verify, env, base, verdicts)
	r.timing("verify", t2)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.mu.Lock()
	limited := slices.ContainsFunc(verify, unverifiedForLimit)
	r.mu.Unlock()
	if limited { // the usage limit, the budget or rejected credentials stopped the verifiers: the resume verifies only the rest
		if why := overBudget(); why != "" {
			return pauseErr{reason: "budget", scope: "budget", why: "the verifiers stopped: " + why}
		}
		// on the provider that failed (a second-opinion verifier's, not the reviewer's): only its scope pauses
		prov := cmpOr(stop.provider, activeProvider())
		if stop.class == "auth" { // a person must fix the key: not a pause, and not called a usage limit
			return &ModelError{Class: "auth", Msg: "the verifiers stopped: " + providerLabel(prov) + " rejected the credentials", Provider: prov}
		}
		return &ModelError{Class: "usage_limit", Msg: "the verifiers stopped at the usage limit", Provider: prov}
	}
	if len(again) > 0 {
		r.mu.Lock()
		for _, f := range again {
			f.VerifierReason = strings.TrimSpace(f.VerifierReason + fmt.Sprintf("\n\nChecked again in this review with the current model and prompts (carried over from review %s).", f.CarriedFrom))
		}
		r.mu.Unlock()
	}

	same := sameChanges()
	t3 := time.Now()
	r.emit(Event{Phase: "render", Message: "Rendering review"})
	r.mu.Lock()
	r.SameChange = same
	anchorInDiff(r.Findings, env.Diff)
	finalize(r.Findings, &r.Stats, priors)
	for _, f := range r.Findings {
		if f.Removed != nil || (f.CarriedFrom != "" && in.PostedFPs[f.Fingerprint]) { // its comment was deleted there, or is on the PR already
			f.Selected = false
		}
	}
	r.UsageWarning = usageWarning(lastRateLimit())
	r.SummaryBody = renderBody(r)
	r.Status = "done"
	r.mu.Unlock()
	r.timing("render", t3)
	r.save()
	r.emit(Event{Phase: "done", Message: fmt.Sprintf("%d verified · %d uncertain · %d refuted", r.Stats.Verified, r.Stats.Uncertain, r.Stats.Refuted)})
	return nil
}

// shardRun is what runShards needs from review(): the shards, the shared prompt variables and the preset's limits.
type shardRun struct {
	shards          [][]*DiffFile
	base            map[string]string
	tree            string
	readDirs        []string
	preset          Preset
	model           string // the resolved review model, for RunStats
	turns           int
	leads           []Lead
	callerCount     map[string]int
	sensitiveModels map[string]bool
	scope           string       // what the pass covers, when not the whole pull request (a file-by-file re-review)
	done            []savedShard // a resume: shards of the base that finished, kept in shards.json
}

// runShards runs one review pass per shard in parallel and applies the shard error policy. Deep keeps the shards
// that succeeded (their output is paid for) and reports the failed shards' files as not inspected, unless the usage
// limit hit. err is set only when the review must stop: every shard failed, or the usage limit hit; a max_turns
// failure is rewritten to suggest deep. logs lists each shard's Claude log, in shard order.
func (r *Review) runShards(ctx context.Context, sr shardRun) (okRaws []rawReview, failedFiles, logs []string, err error) {
	shards, base, tree, readDirs, p, reviewModel, turns := sr.shards, sr.base, sr.tree, sr.readDirs, sr.preset, sr.model, sr.turns
	leads, callerCount, sensitiveModels := sr.leads, sr.callerCount, sr.sensitiveModels
	saver := newShardSaver(r, p.Name, sr.done, shards) // shards.json: a stopped review resumes with the rest
	raws := make([]rawReview, len(shards))
	errs := make([]error, len(shards))
	var rwg sync.WaitGroup
	for i, sf := range shards {
		logName := "run-review.jsonl"
		if len(shards) > 1 {
			logName = fmt.Sprintf("run-review-%d.jsonl", i+1)
		}
		logPath := filepath.Join(r.dir(), logName) // not logs[i]: append may move the slice while shards run
		logs = append(logs, logPath)
		inline, rest := annotateDiff(riskOrder(sf, leads, callerCount, sensitiveModels), 100000) // ~25k tokens
		vars := maps.Clone(base)
		vars["diff"] = inline
		vars["rest"] = orNone(strings.Join(rest, "\n"))
		vars["scope"] = "the whole pull request"
		if sr.scope != "" {
			vars["scope"] = sr.scope
		}
		if len(shards) > 1 {
			vars["scope"] = fmt.Sprintf("shard %d of %d (the files in the annotated diff below); other shards cover the rest", i+1, len(shards))
		}
		rwg.Add(1)
		go func(i int) {
			defer rwg.Done()
			st := &RunStats{Pass: "review", Model: reviewModel}
			errs[i] = runModel(ctx, ModelRun{Prompt: withTeamNotes(fill(prompt("review.md"), vars), vars), Schema: reviewSchema, Dir: tree, AddDirs: readDirs,
				Model: p.ReviewModel, Effort: p.ReviewEffort, MaxTurns: 2 * turns, MaxBudgetUSD: p.ReviewBudget, Timeout: 25 * time.Minute,
				Log: logPath, Stats: st,
				Activity: func(a string) { r.emit(Event{Phase: "review", Agent: "review", Activity: a}) }}, &raws[i])
			r.addRun(st, errs[i])
			if errs[i] == nil {
				saver.finish(i, raws[i])
			}
		}(i)
	}
	rwg.Wait()
	var firstErr error
	for i, e := range errs {
		if e == nil {
			okRaws = append(okRaws, raws[i])
			continue
		}
		if firstErr == nil || stopsEverything(errClass(e)) {
			firstErr = e
		}
		for _, f := range shards[i] {
			failedFiles = append(failedFiles, f.Path)
		}
		r.emit(Event{Phase: "review", Message: fmt.Sprintf("Shard %d of %d failed: %v", i+1, len(shards), e)})
	}
	if firstErr != nil && (len(okRaws) == 0 || stopsEverything(errClass(firstErr))) {
		if errClass(firstErr) == "max_turns" {
			return nil, nil, logs, fmt.Errorf("PR too large for the %s preset (%v); try deep", p.Name, firstErr)
		}
		return nil, nil, logs, firstErr
	}
	return okRaws, failedFiles, logs, nil
}

// combineRaws joins shard outputs. With one pass it is the identity.
func combineRaws(raws []rawReview) rawReview {
	if len(raws) == 1 {
		return raws[0]
	}
	out := rawReview{Risk: "low"}
	risk := map[string]int{"low": 0, "medium": 1, "high": 2}
	check := map[string]int{}
	var sums []string
	for _, rw := range raws {
		offset := len(out.Findings)
		sums = append(sums, strings.TrimSpace(rw.Summary))
		if risk[rw.Risk] >= risk[out.Risk] {
			out.Risk, out.RiskReason = rw.Risk, rw.RiskReason
		}
		out.Walkthrough = append(out.Walkthrough, rw.Walkthrough...)
		out.Questions = append(out.Questions, rw.Questions...)
		out.Findings = append(out.Findings, rw.Findings...)
		out.HeadsUps = append(out.HeadsUps, rw.HeadsUps...)
		for _, c := range rw.Checklist {
			if c.Finding > 0 {
				c.Finding += offset
			}
			i, ok := check[c.Item]
			if !ok {
				check[c.Item] = len(out.Checklist)
				out.Checklist = append(out.Checklist, c)
				continue
			}
			if c.Status == "fail" || (c.Status == "na" && out.Checklist[i].Status == "pass") {
				out.Checklist[i] = c
			}
		}
	}
	out.Summary = strings.Join(sums, "\n\n")
	return out
}

var sevRank = map[string]int{"high": 0, "medium": 1, "low": 2}

type rawFinding struct {
	Path       string      `json:"path"`
	Line       int         `json:"line"`
	StartLine  int         `json:"start_line"`
	Severity   string      `json:"severity"`
	Category   string      `json:"category"`
	Title      string      `json:"title"`
	Body       string      `json:"body"`
	Suggestion string      `json:"suggestion"`
	Confidence float64     `json:"confidence"`
	Evidence   []Evidence  `json:"evidence,omitempty"`
	Repo       string      `json:"repo,omitempty"` // older outputs: one other repository, its counterpart in evidence
	Repos      []CrossRepo `json:"repos,omitempty"`
	Flow       *Flow       `json:"flow,omitempty"`
}

type rawReview struct {
	Summary     string       `json:"summary"`
	Walkthrough []WalkItem   `json:"walkthrough"`
	Risk        string       `json:"risk"`
	RiskReason  string       `json:"risk_reason"`
	Findings    []rawFinding `json:"findings"`
	Checklist   []struct {
		Item    string `json:"item"`
		Status  string `json:"status"`
		Finding int    `json:"finding"`
	} `json:"checklist"`
	Questions []string  `json:"questions"`
	HeadsUps  []HeadsUp `json:"heads_ups,omitempty"`
}

// encode is raw-review.json: what the review pass(es) returned, before the gates.
func (raw rawReview) encode() []byte {
	b, _ := json.MarshalIndent(raw, "", " ")
	return b
}

// normPath is a path the model gave, relative to root: git's "b/" diff prefix is taken off, unless the checkout has
// a top-level b/ that the path really is in.
func normPath(root, p string) string {
	if rest, ok := strings.CutPrefix(p, "b/"); ok {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p))); root == "" || err != nil {
			p = rest
		}
	}
	p = strings.TrimPrefix(p, "./")
	if filepath.IsAbs(p) {
		if rel, err := filepath.Rel(root, p); err == nil {
			p = rel
		}
	}
	return filepath.ToSlash(filepath.Clean(p))
}

var nonWord = regexp.MustCompile(`[^a-z0-9]+`)

func fingerprint(path, title string) string {
	h := sha1.Sum([]byte(path + "|" + strings.TrimSpace(nonWord.ReplaceAllString(strings.ToLower(title), " "))))
	return hex.EncodeToString(h[:])[:12]
}

func reviewHead(rv *Review) string {
	rv.mu.Lock()
	defer rv.mu.Unlock()
	return rv.PR.HeadSHA
}
