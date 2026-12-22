package main

// Machine-to-prism entry points, outside /api: they authenticate with their own secrets instead of a session.
//   POST /hooks/github        GitHub webhook (HMAC X-Hub-Signature-256): PR opened/pushed, "@<app> review"
//                             comments, any other comment on a PR that calls prism with @<app> (mention.go), and the
//                             watcher's thread and comment events.
//   POST /hooks/trigger       a GitHub Action or any CI (Authorization: Bearer <trigger token>): review a PR.
//   GET  /hooks/trigger/{id}  the same token: the review's status, for an Action that waits (a quality gate).
// Only repositories an admin listed under Settings > Repositories are ever reviewed this way.

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// callWord is how people call prism on GitHub: an @mention of its GitHub App, "@<the App's slug>"
// ("@prismreview-app where is this used?", "@prismreview-app review"); "@<slug>[bot]" works too, in any case. "" before
// the App exists: then nothing calls prism. Read for every comment, so it reads the slug without copying the settings.
func callWord() string {
	cfg.Lock()
	slug := cfg.s.GitHubApp.Slug
	cfg.Unlock()
	if slug == "" {
		return ""
	}
	return "@" + slug
}

// triggerLead is what may come right before the call word: the start, a space, or punctuation other than ".", "/",
// "-", "@", "#", a backslash and "`". A letter, digit or "_" makes it part of a word or an email address
// ("x@prismreview-app.com"), a "/" part of a URL: no call.
const triggerLead = `(?:^|[^A-Za-z0-9_./@#\\\x60-])`

// callRes are the patterns that find word, the call word, in a comment.
type callRes struct {
	any        *regexp.Regexp // the word in any case, wherever it is (triggerSpans keeps those that call prism)
	command    *regexp.Regexp // "<word> review [quick|standard|deep]"
	lessons    *regexp.Regexp // "<word> lessons" (askgh.go)
	advisories *regexp.Regexp // "<word> advisories" (advisory_main.go)
}

var callReCache sync.Map // call word -> *callRes

// callRegexps are the patterns of the call word in use; nil when there is none.
func callRegexps() *callRes {
	w := callWord()
	if w == "" {
		return nil
	}
	if v, ok := callReCache.Load(w); ok {
		return v.(*callRes)
	}
	word := regexp.QuoteMeta(w)
	ends := word + `(?:\[bot\]|\b)` // the word, as a word of its own: "@slug" or "@slug[bot]"
	c := &callRes{
		any:        regexp.MustCompile(`(?i)` + word + `(?:\[bot\])?`),
		command:    regexp.MustCompile(`(?i)` + triggerLead + ends + `[\s,:]*review\b(?:\s+(quick|standard|deep))?`),
		lessons:    regexp.MustCompile(`(?i)` + triggerLead + word + `(?:\[bot\])?[\s,:]+lessons\b`),
		advisories: regexp.MustCompile(`(?i)` + triggerLead + ends + `[\s,:]*(?:advisories|advisory|vulnerabilities|cves?)\b`),
	}
	callReCache.Store(w, c)
	return c
}

// reviewCommand is a review request in a PR comment: "<call word> review [quick|standard|deep]". Like a mention, it
// counts only in the comment's own prose: not in code, a quote or an HTML comment. nil when it is none.
func reviewCommand(body string) []string {
	c := callRegexps()
	if c == nil {
		return nil
	}
	return c.command.FindStringSubmatch(proseOf(stripComments(body)))
}

// ---- dedupe: GitHub redeliveries and Slack retries carry the same id ----

// recent remembers the last max keys put, with a value each, forgetting the oldest first. Safe for concurrent use.
type recent[K comparable, V any] struct {
	mu    sync.Mutex
	m     map[K]V
	order []K
	max   int
}

func newRecent[K comparable, V any](max int) *recent[K, V] {
	return &recent[K, V]{m: map[K]V{}, max: max}
}

// put sets k's value and reports whether k was new. A key put again keeps its place in line.
func (r *recent[K, V]) put(k K, v V) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, known := r.m[k]
	r.m[k] = v
	if known {
		return false
	}
	r.order = append(r.order, k)
	if len(r.order) > r.max {
		delete(r.m, r.order[0])
		r.order = r.order[1:]
	}
	return true
}

// forget drops k, so a later put of it is new again.
func (r *recent[K, V]) forget(k K) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.m[k]; !ok {
		return
	}
	delete(r.m, k)
	if i := slices.Index(r.order, k); i >= 0 {
		r.order = slices.Delete(r.order, i, i+1)
	}
}

func (r *recent[K, V]) get(k K) (V, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.m[k]
	return v, ok
}

var seen = newRecent[string, struct{}](2000)

// firstTime reports whether id is new, remembering the last 2000.
func firstTime(id string) bool {
	return id == "" || seen.put(id, struct{}{})
}

// firstTimeKept is firstTime for a comment prism acts on (a mention, a review command): kept in the database as
// well (handled_comments), so the webhook and the poll (poll.go), before and after a restart, act on it once. When
// the database can't say, memory decides.
func firstTimeKept(key string) bool {
	if !firstTime(key) {
		return false
	}
	if pool() == nil {
		return true
	}
	var k string
	err := dbScan(`INSERT INTO handled_comments (key) VALUES ($1) ON CONFLICT (key) DO NOTHING RETURNING key`, []any{key}, &k)
	if noRows(err) {
		return false // handled before a restart
	}
	if err != nil {
		log.Printf("remembering %s: %v", key, err)
	}
	return true
}

// handledBefore: firstTimeKept already saw key (it isn't recorded by asking).
func handledBefore(key string) bool {
	if _, ok := seen.get(key); ok {
		return true
	}
	var ok bool
	if pool() != nil {
		dbScan(`SELECT EXISTS (SELECT 1 FROM handled_comments WHERE key = $1)`, []any{key}, &ok)
	}
	return ok
}

func mentionKeyOf(owner, name string, id int64) string {
	return fmt.Sprintf("mention:%s:%d", repoKey(owner, name), id)
}

func reviewKeyOf(owner, name string, id int64) string {
	return fmt.Sprintf("review:%s:%d", repoKey(owner, name), id)
}

// ---- starting a triggered review ----

// launchReview is a variable so tests capture triggered reviews instead of running them.
var launchReview = startReviewWith

// triggerReview starts an automatic or on-demand review of a listed repository. A newer trigger for the same PR
// replaces a triggered review still running for it (like CI's cancel-in-progress); reviews a person started in the
// app are never touched. Deep reviews are refused: they need a person to confirm the cost in the app. A high Claude
// usage window refuses too, rather than burning the rest of it unattended.
func triggerReview(t Trigger, owner, name string, num int, depth string) (*Review, error) {
	c, ok := repoConfig(owner, name)
	if !ok {
		return nil, codeErr{403, fmt.Sprintf("%s/%s is not enabled in prism (Settings > Repositories)", owner, name)}
	}
	pr, err := prOpen(owner, name, num) // before the index: a closed PR never starts a build
	if err != nil {
		return nil, err
	}
	noteVisibility(owner, name, prVisibility(pr)) // what GitHub just said, for counting usage (license.go)
	if err := needsIndex(t, owner, name, num, depth); err != nil {
		return nil, err
	}
	if depth == "" {
		depth = c.Depth
	}
	if depth == "deep" {
		return nil, codeErr{400, "deep reviews start only from the prism app, where the " + map[bool]string{true: "usage", false: "cost"}[onSubscription()] + " is confirmed"}
	}
	if !validDepth(depth) {
		return nil, codeErr{400, "depth must be quick or standard"}
	}
	// Over the monthly budget it is queued, and waits paused for the budget (startReviewWith, pausedAtTurn): refusing it
	// would leave this head unreviewed after the budget is raised.
	// An older triggered review of this PR is replaced, but only once the new one has started: a refused launch
	// (usage is high) must not leave the PR with no review. The replacement answers the Slack thread the older one
	// would have answered.
	// One trigger per PR at a time: two webhooks arriving together must not both start a review.
	mu := triggerLock(fmt.Sprintf("%s/%s#%d", owner, name, num))
	mu.Lock()
	defer mu.Unlock()
	// A head prism already reviewed is never reviewed again by itself: nothing new to look at (rereview.go).
	// A late or redelivered push event names a head the PR has since moved past; the review would check out the
	// PR's head now anyway, so it is that head that is matched against the reviews done and running (staleTrigger).
	if pr != nil && staleTrigger(owner, name, t.Head, pr.Head.SHA) {
		t.Head = pr.Head.SHA
	}
	head := t.Head
	if head == "" && len(doneRunsOf(owner, name, num, "")) > 0 {
		head = currentHead(owner, name, num)
	}
	if head == "" && pr != nil { // prOpen just read it: a trigger with no head still matches the review running at it
		head = pr.Head.SHA
	}
	if t.Head == "" {
		t.Head = head // a queued review carries the head it was asked for
	}
	if done := reviewedAt(owner, name, num, head); done != nil {
		return nil, alreadyReviewed{done}
	}
	// The same head at the same depth already running (a redelivered webhook, "@app review" during the automatic
	// review): that review answers this trigger too, rather than being stopped and started again.
	if head != "" {
		for _, rv := range runningReviewsOf(owner, name, num) {
			rv.mu.Lock()
			same := rv.Trigger != nil && rv.Trigger.Depth == depth && !rv.stopReq &&
				(rv.PR.HeadSHA == head || rv.PR.HeadSHA == "" && rv.Trigger.Head == head)
			if same && t.Slack != nil && (rv.Trigger.Slack == nil || *rv.Trigger.Slack != *t.Slack) && !slices.Contains(rv.Trigger.AlsoSlack, *t.Slack) {
				nt := *rv.Trigger // a copy: readers hold the old pointer without the lock
				if s := *t.Slack; nt.Slack == nil {
					nt.Slack = &s
				} else {
					nt.AlsoSlack = append(slices.Clone(nt.AlsoSlack), s)
				}
				rv.Trigger = &nt
			}
			rv.mu.Unlock()
			if same {
				return rv, nil
			}
		}
	}
	var older []*Review
	seen := map[SlackReply]bool{}
	if t.Slack != nil {
		seen[*t.Slack] = true
	}
	for _, rv := range runningReviewsOf(owner, name, num) {
		rv.mu.Lock()
		if rv.Trigger != nil {
			older = append(older, rv)
			var threads []SlackReply
			if rv.Trigger.Slack != nil {
				threads = append(threads, *rv.Trigger.Slack)
			}
			for _, s := range append(threads, rv.Trigger.AlsoSlack...) {
				if seen[s] {
					continue
				}
				seen[s] = true
				if t.Slack == nil {
					t.Slack = &s
				} else {
					t.AlsoSlack = append(t.AlsoSlack, s)
				}
			}
		}
		rv.mu.Unlock()
	}
	t.At, t.Depth = time.Now().Format(time.RFC3339), depth
	rv, err := launchReview(reviewOpts{URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d", c.repoOwner(), c.repoName(), num), Depth: depth, Trigger: &t})
	if errors.As(err, new(confirmErr)) {
		return nil, codeErr{429, "model usage is high right now, so prism did not start an automatic review: " + err.Error()}
	}
	if err != nil {
		return nil, codeErr{400, err.Error()}
	}
	for _, o := range older {
		o.mu.Lock()
		o.ReplacedBy = rv.ID // the GitHub Action polling it follows the replacement instead of passing
		o.mu.Unlock()
		o.stop()
	}
	return rv, nil
}

// staleTrigger: a trigger's head is older than the PR's head GitHub reports now, i.e. an ancestor of it. Only then:
// GitHub's API can lag a moment behind its own webhook, so a head that merely differs (or a force-push, where
// neither is an ancestor) keeps the trigger's head, as does a compare GitHub couldn't answer.
func staleTrigger(owner, name, trig, now string) bool {
	if trig == "" || now == "" || trig == now {
		return false
	}
	behind, err := headBehind(owner, name, trig, now)
	if err != nil {
		log.Printf("comparing %s with %s in %s/%s: %v", short(trig), short(now), owner, name, err)
		return false
	}
	return behind
}

// headBehind: base is an ancestor of head (GitHub's compare says head is ahead of it). A variable so tests never
// reach GitHub.
var headBehind = func(owner, name, base, head string) (bool, error) {
	var out struct {
		Status string `json:"status"` // ahead | behind | diverged | identical
	}
	if err := newGH().do("GET", fmt.Sprintf("repos/%s/%s/compare/%s...%s?per_page=1", owner, name, url.PathEscape(base), url.PathEscape(head)), nil, &out); err != nil {
		return false, err
	}
	return out.Status == "ahead", nil
}

// notStartedReply is prism's answer on the PR to "@<app> review" that triggerReview refused. Its own refusals (not
// indexed yet, closed, depth) are said as they are; budget and usage limits and anything else are said without
// their details (amounts, internal errors), which an admin sees in prism.
func notStartedReply(err error) string {
	var ce codeErr
	if errors.As(err, &ce) {
		switch {
		case ce.code == 429:
			return "Not started: prism's model usage limit or monthly budget is reached right now. An admin can see why, and start it, in prism."
		case ce.code == 403, ce.code == 409,
			ce.code == 400 && (strings.HasPrefix(ce.msg, "deep reviews start only") || strings.HasPrefix(ce.msg, "depth must be")):
			return "Not started: " + ce.msg
		}
	}
	return "Not started: prism couldn't start the review. An admin can see why in prism."
}

// sameHeadReply is prism's answer to "@<app> review" at a head it already reviewed.
func sameHeadReply(rv *Review) string {
	where := "review `" + rv.ID + "` in prism"
	if l := reviewLink(rv.ID); l != "" {
		where = "[review " + rv.ID + "](" + l + ")"
	}
	return fmt.Sprintf("Already reviewed at this commit (`%s`): see %s. Push a commit and ask again, or run it again from prism to re-check the findings or review from scratch.", short(reviewHead(rv)), where)
}

// triggerLocks: a fixed set of locks shared by hash, so memory doesn't grow with every PR ever triggered.
// Two PRs may share a lock; that only makes one wait a moment.
var triggerLocks [64]sync.Mutex

func triggerLock(key string) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(strings.ToLower(key)))
	return &triggerLocks[h.Sum32()%uint32(len(triggerLocks))]
}

func (c RepoCfg) repoOwner() string { o, _, _ := strings.Cut(c.Repo, "/"); return o }
func (c RepoCfg) repoName() string  { _, n, _ := strings.Cut(c.Repo, "/"); return n }

// runningReviewsOf: running reviews are always in memory, so this needs no query.
func runningReviewsOf(owner, name string, num int) []*Review {
	var out []*Review
	for _, rv := range cachedReviews() {
		rv.mu.Lock()
		if rv.Status == "running" && rv.PR.Number == num && strings.EqualFold(rv.PR.Owner, owner) && strings.EqualFold(rv.PR.Repo, name) {
			out = append(out, rv)
		}
		rv.mu.Unlock()
	}
	return out
}

// ---- GitHub webhook ----

func validSignature(secret string, body []byte, header string) bool {
	if secret == "" || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

type ghHookUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// ghFrom is a value an edit replaced, as GitHub's "changes" has it: {"from": "..."}.
type ghFrom struct {
	From string `json:"from"`
}

// ghHookReview is a review in a pull_request_review payload: its body, who wrote it and its state.
type ghHookReview struct {
	ID          int64      `json:"id"`
	Body        string     `json:"body"`
	State       string     `json:"state"` // approved | changes_requested | commented | dismissed
	User        ghHookUser `json:"user"`
	HTMLURL     string     `json:"html_url"`
	CommitID    string     `json:"commit_id"`
	SubmittedAt string     `json:"submitted_at"`
}

// ghHookChanges is what an "edited" (or renamed, transferred) payload says was there before; nil parts didn't change.
type ghHookChanges struct {
	Body  *ghFrom `json:"body"`  // a comment's, review's or pull request's text
	Title *ghFrom `json:"title"` // a pull request's title
	Base  *struct {
		Ref *ghFrom `json:"ref"` // the branch it targeted before
		SHA *ghFrom `json:"sha"`
	} `json:"base"`
	Repository *struct { // repository renamed
		Name *ghFrom `json:"name"`
	} `json:"repository"`
	Owner *struct { // repository transferred: the account it came from
		From struct {
			User         *ghHookUser `json:"user"`
			Organization *ghHookUser `json:"organization"`
		} `json:"from"`
	} `json:"owner"`
}

type ghHook struct {
	Action      string `json:"action"`
	PullRequest *struct {
		Number   int        `json:"number"`
		Draft    bool       `json:"draft"`
		State    string     `json:"state"`
		Merged   bool       `json:"merged"`
		MergedAt string     `json:"merged_at"`
		ClosedAt string     `json:"closed_at"`
		Title    string     `json:"title"`
		Body     string     `json:"body"`
		User     ghHookUser `json:"user"`
		Head     struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"` // the branch it targets (merges into)
			SHA string `json:"sha"`
		} `json:"base"`
	} `json:"pull_request"`
	Issue *struct {
		Number      int    `json:"number"`
		State       string `json:"state"` // open | closed
		PullRequest *struct {
			URL string `json:"url"`
		} `json:"pull_request"`
	} `json:"issue"`
	Comment *struct {
		ID        int64      `json:"id"`
		Body      string     `json:"body"`
		HTMLURL   string     `json:"html_url"`
		User      ghHookUser `json:"user"`
		InReplyTo int64      `json:"in_reply_to_id"`
		// AuthorAssociation only pre-filters who may confirm a lesson (asks.go); write access is canWrite's
		AuthorAssociation string `json:"author_association"`
		// when it was written and last edited: an edit is keyed by UpdatedAt (hookVersion), never by delivery id
		CreatedAt string `json:"created_at"`
		UpdatedAt string `json:"updated_at"`
		// review comments: where in the diff, and the review it belongs to
		Path         string `json:"path"`
		Line         int    `json:"line"`
		StartLine    int    `json:"start_line"`
		OriginalLine int    `json:"original_line"`
		Side         string `json:"side"` // RIGHT (the PR's version) | LEFT (the base's)
		DiffHunk     string `json:"diff_hunk"`
		ReviewID     int64  `json:"pull_request_review_id"`
	} `json:"comment"`
	Review *ghHookReview `json:"review"` // pull_request_review events
	Thread *struct {
		NodeID   string `json:"node_id"` // GraphQL id, as fetchThreads has it
		Comments []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
		} `json:"comments"`
	} `json:"thread"`
	Changes    *ghHookChanges `json:"changes"`
	Repository struct {
		FullName   string `json:"full_name"`
		Name       string `json:"name"`
		Private    bool   `json:"private"`
		Visibility string `json:"visibility"` // public | private | internal
		Archived   bool   `json:"archived"`
		Owner      struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	Sender ghHookUser `json:"sender"` // who did it: the person who edited, deleted, dismissed or resolved
	// push events: the branch pushed to ("refs/heads/main") and the commit it is at now
	Ref   string `json:"ref"`
	After string `json:"after"`
}

// hookReply is what a webhook gets back: GitHub shows it under Recent Deliveries, so it says what prism did.
func hookReply(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"result": msg})
}

// Webhook bodies are read before their signature can be checked, so anyone on the network can send one. What holds
// memory is bytes received, not connections: the bodies being read share a budget charged as their bytes arrive, so
// a sender who stalls holds nothing but a goroutine (until a deadline set by the declared length), and only one who
// actually sends that much can make deliveries wait. A body must declare its length (GitHub and Slack always do).
// Small bodies (almost every pull request and comment event) have a budget of their own, so large ones can't keep
// them out, and one client address (clientIP) may hold only part of either, so one sender can't fill it alone.
var (
	hookBudget      int64        = 64 << 20         // bytes of large webhook bodies held at once
	hookInFlight    atomic.Int64                    // bytes of large webhook bodies held now
	hookSmall       int64        = 1 << 20          // a body declaring at most this is small
	hookSmallBudget int64        = 16 << 20         // bytes of small webhook bodies held at once
	hookSmallFlight atomic.Int64                    // bytes of small webhook bodies held now
	hookClientMax   int64        = 26 << 20         // bytes of large bodies one client address may hold
	hookClientSmall int64        = 4 << 20          // bytes of small bodies one client address may hold
	hookReadTimeout              = 30 * time.Second // the most time any body gets
)

// hookClients is the bytes each client address holds now, per pool ("s|" or "l|" and the address).
var hookClients = struct {
	sync.Mutex
	m map[string]int64
}{m: map[string]int64{}}

// hookClientAdd changes what key holds by n and returns the new total; an entry back at zero is dropped.
func hookClientAdd(key string, n int64) int64 {
	hookClients.Lock()
	defer hookClients.Unlock()
	v := hookClients.m[key] + n
	if v <= 0 {
		delete(hookClients.m, key)
		return 0
	}
	hookClients.m[key] = v
	return v
}

var errHookBusy = errors.New("webhook bodies over budget")

// hookDeadline is how long a body of n bytes may take: a few seconds, and a second more per MB.
func hookDeadline(n int64) time.Duration {
	return min(5*time.Second+time.Duration(n>>20)*time.Second, hookReadTimeout)
}

// budgetReader charges what it reads to its pool and to its client's share of it; the caller gives back n (done).
type budgetReader struct {
	r                 io.Reader
	n                 int64
	pool              *atomic.Int64
	budget, clientMax int64
	client            string
}

func (b *budgetReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		b.n += int64(n)
		over := b.pool.Add(int64(n)) > b.budget
		if hookClientAdd(b.client, int64(n)) > b.clientMax || over {
			return n, errHookBusy
		}
	}
	return n, err
}

func (b *budgetReader) done() {
	b.pool.Add(-b.n)
	hookClientAdd(b.client, -b.n)
}

// readHookBody reads an unauthenticated webhook body of at most limit bytes. code is 0 on success, else the status
// (with msg) to answer.
func readHookBody(w http.ResponseWriter, r *http.Request, limit int64) (body []byte, code int, msg string) {
	switch {
	case r.ContentLength < 0:
		return nil, 411, "length required"
	case r.ContentLength > limit:
		return nil, 413, "payload too large"
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(hookDeadline(r.ContentLength))) // fails only on a test recorder
	br := &budgetReader{r: http.MaxBytesReader(w, r.Body, limit), pool: &hookInFlight, budget: hookBudget, clientMax: hookClientMax, client: "l|" + clientIP(r)}
	if r.ContentLength <= hookSmall {
		br.pool, br.budget, br.clientMax, br.client = &hookSmallFlight, hookSmallBudget, hookClientSmall, "s|"+clientIP(r)
	}
	defer br.done()
	body, err := io.ReadAll(br)
	if err != nil { // the deadline stays: the server would otherwise wait for the rest of a stalled body
		switch {
		case errors.As(err, new(*http.MaxBytesError)):
			return nil, 413, "payload too large"
		case errors.Is(err, errHookBusy):
			return nil, 503, "busy: try again"
		}
		return nil, 400, "couldn't read the payload"
	}
	rc.SetReadDeadline(time.Time{})
	return body, 0, ""
}

func githubHook(w http.ResponseWriter, r *http.Request) {
	// the GitHub App's own webhook (ghapp.go, webhooks.go)
	cfg := getSettings()
	if cfg.GitHubApp.WebhookSecret == "" {
		hookReply(w, 404, "the GitHub App's webhook is not set up in prism")
		return
	}
	if r.Header.Get("X-Hub-Signature-256") == "" { // unsigned: not worth reading
		hookReply(w, 401, "bad signature: check the webhook secret")
		return
	}
	body, code, msg := readHookBody(w, r, 25<<20)
	if code != 0 {
		hookReply(w, code, msg)
		return
	}
	if !verifyHook(cfg, r.Header.Get("X-GitHub-Event"), body, r.Header.Get("X-Hub-Signature-256")) {
		hookReply(w, 401, "bad signature: check the webhook secret")
		return
	}
	noteDelivery(r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Hook-Installation-Target-Type"), body) // signed: the webhook is live
	// stored before it is processed, so a crash in the middle processes it again at start; a redelivery is ignored
	event, id := r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Delivery")
	if !deliveryArrived(id, event, body) {
		hookReply(w, 200, "already handled")
		return
	}
	// a handler's panic is this delivery's failure (retried, then in Problems), not a row left 'running' until a restart
	if err := noPanic("webhook "+event+" "+id, func() error { code, msg = processDelivery(cfg, event, body); return nil }); err != nil {
		code, msg = 500, "prism hit an internal error handling this delivery"
	}
	deliveryDone(id, code, msg)
	hookReply(w, code, msg)
}

// processDelivery handles one signed GitHub delivery: what arrives now, or a stored one processed again (recovery.go,
// the event inbox). Every event goes through the one router (hookevents.go).
func processDelivery(_ Settings, event string, body []byte) (int, string) {
	var h ghHook
	if event != "ping" {
		if err := json.Unmarshal(body, &h); err != nil && !hookNoRepo(event) {
			return 400, "bad JSON"
		}
	}
	code, msg := handleGitHubEvent(event, h)
	log.Printf("github webhook %s/%s %s: %s", event, h.Action, h.Repository.FullName, msg)
	return code, msg
}

// watchHook is the watcher's entry for thread and comment events; a var so tests can stub it.
var watchHook = watchEvent

// canWrite: login can push to owner/name, by GitHub's permission API. Never by a comment's author_association:
// MEMBER and COLLABORATOR include people who can only read or triage. An error: GitHub couldn't say (a network
// failure, rate limit, an outage), which is not "no"; a 404 (no such user here) is a plain no.
var canWrite = func(owner, name, login string) (bool, error) {
	var p struct {
		Permission string `json:"permission"`
		RoleName   string `json:"role_name"`
	}
	if err := newGH().do("GET", fmt.Sprintf("repos/%s/%s/collaborators/%s/permission", owner, name, login), nil, &p); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	for _, x := range []string{p.RoleName, p.Permission} {
		if x == "admin" || x == "maintain" || x == "write" {
			return true, nil
		}
	}
	return false, nil
}

// writes: canWrite, with a permission GitHub couldn't tell taken as no write access: only for callers that refuse
// on doubt and lose nothing by it. A webhook handler that would drop the request (a question, a review command)
// asks canWrite itself and answers 503 on an error, so the event inbox retries the delivery.
func writes(owner, name, login string) bool {
	ok, err := canWrite(owner, name, login)
	if err != nil {
		log.Printf("write access of %s to %s/%s: %v", login, owner, name, err)
	}
	return ok && err == nil
}

// reactEyes puts an "eyes" reaction on a comment: a conversation comment, or with review a review-thread one. A variable so tests
// never reach GitHub.
var reactEyes = func(owner, name string, review bool, commentID int64) {
	kind := "issues"
	if review {
		kind = "pulls"
	}
	newGH().write("POST", fmt.Sprintf("repos/%s/%s/%s/comments/%d/reactions", owner, name, kind, commentID), map[string]string{"content": "eyes"}, nil)
}

// ---- Action / CI trigger ----

func bearer(r *http.Request) string {
	a := r.Header.Get("Authorization")
	if t, ok := strings.CutPrefix(a, "Bearer "); ok {
		return strings.TrimSpace(t)
	}
	return ""
}

// triggerScope checks the bearer token against the stored hashes in constant time (prism never stores a token
// itself). ok is false for a bad or missing token; repo is the one repository a per-repository token may act on, or
// "" for the all-repositories token.
func triggerScope(r *http.Request) (repo string, ok bool) {
	got := bearer(r)
	if got == "" {
		return "", false
	}
	h, s := []byte(hashID(got)), getSettings()
	if s.TriggerHash != "" && subtle.ConstantTimeCompare(h, []byte(s.TriggerHash)) == 1 {
		return "", true
	}
	for repo, want := range s.TriggerRepos {
		if want != "" && subtle.ConstantTimeCompare(h, []byte(want)) == 1 {
			return repo, true
		}
	}
	return "", false
}

// triggerAllows: a token of this scope may start and read reviews of owner/name.
func triggerAllows(scope, owner, name string) bool {
	return scope == "" || strings.EqualFold(scope, owner+"/"+name)
}

type triggerStatusOut struct {
	ID           string `json:"id"`
	Status       string `json:"status"` // running | done | error | superseded (follow replaced_by)
	ReplacedBy   string `json:"replaced_by,omitempty"`
	Error        string `json:"error,omitempty"`
	Risk         string `json:"risk,omitempty"`
	Verified     int    `json:"verified"`
	VerifiedHigh int    `json:"verified_high"` // what the gate fails on: verified now, plus found again and still open (statusOf)
	Uncertain    int    `json:"uncertain"`
	ReviewURL    string `json:"review_url,omitempty"`
	StickyURL    string `json:"sticky_url,omitempty"`
}

// triggerStatus is what the GitHub Action polls. Its high count is the commit-status gate's (gateCounts): a high
// found again on a later push is still open unless someone with write access settled it. A review a newer trigger
// replaced is "superseded", so the Action follows the replacement rather than passing.
func triggerStatus(rv *Review) triggerStatusOut {
	settled := settledEarlier(rv)
	rv.mu.Lock()
	defer rv.mu.Unlock()
	out := triggerStatusOut{ID: rv.ID, Status: rv.Status, Risk: rv.Risk, Verified: rv.Stats.Verified, Uncertain: rv.Stats.Uncertain,
		ReviewURL: reviewLink(rv.ID), StickyURL: rv.Sticky}
	if rv.ReplacedBy != "" && rv.Status != "done" {
		out.Status, out.ReplacedBy = "superseded", rv.ReplacedBy
		return out
	}
	if rv.Status == "error" && rv.ResumedBy != "" && !rv.Stopped { // prism continued it (recovery.go): follow that one
		out.Status, out.ReplacedBy = "superseded", rv.ResumedBy
		return out
	}
	if p := publicRecovery(rv.Recovery); rv.Status == "error" && p != "" { // paused or retried: still under way
		out.Status, out.Error = "running", p
		return out
	}
	if rv.Status == "error" {
		out.Error = publicError(rv.Error, rv.Stopped)
	}
	by, still := gateCounts(rv, settled)
	out.VerifiedHigh = by["high"] + still["high"]
	return out
}

func hookRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /hooks/github", githubHook)
	mux.HandleFunc("POST /hooks/slack", slackHook)
	githubAppPages(mux) // the browser's way back from creating and installing the GitHub App (ghapp.go)

	mux.HandleFunc("POST /hooks/trigger", func(w http.ResponseWriter, r *http.Request) {
		scope, ok := triggerScope(r)
		if !ok {
			writeJSON(w, 401, map[string]string{"error": "bad or missing trigger token"})
			return
		}
		var in struct {
			PR    string `json:"pr"`    // owner/repo#123 or a PR link
			Depth string `json:"depth"` // optional: quick | standard
			Event string `json:"event"` // optional, for the record: opened, synchronize, workflow_dispatch…
			By    string `json:"by"`    // optional: the actor
		}
		if err := decode(r, &in); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		owner, name, num, err := parsePRRef(in.PR)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if !triggerAllows(scope, owner, name) {
			writeJSON(w, 403, map[string]string{"error": "this trigger token is for " + scope + " only"})
			return
		}
		c, ok := repoConfig(owner, name)
		if !ok || !(c.AutoReview || c.OnDemand) {
			writeJSON(w, 403, map[string]string{"error": fmt.Sprintf("%s/%s is not enabled for automatic or on-demand reviews in prism", owner, name)})
			return
		}
		rv, err := triggerReview(Trigger{Source: "action", Event: clipRunes(in.Event, 40), By: clipRunes(in.By, 80)}, owner, name, num, strings.ToLower(in.Depth))
		var ar alreadyReviewed
		if errors.As(err, &ar) { // the Action follows the review of this head that exists
			out := triggerStatus(ar.rv)
			writeJSON(w, 200, map[string]any{"id": ar.rv.ID, "status": out.Status, "review_url": out.ReviewURL, "status_url": "/hooks/trigger/" + ar.rv.ID,
				"note": "already reviewed at this commit"})
			return
		}
		if err != nil {
			code := 400
			var ce codeErr
			if errors.As(err, &ce) {
				code = ce.code
			}
			writeJSON(w, code, map[string]string{"error": err.Error()})
			return
		}
		out := triggerStatus(rv)
		writeJSON(w, 202, map[string]any{"id": rv.ID, "status": out.Status, "review_url": out.ReviewURL, "status_url": "/hooks/trigger/" + rv.ID})
	})

	mux.HandleFunc("GET /hooks/trigger/{id}", func(w http.ResponseWriter, r *http.Request) {
		scope, ok := triggerScope(r)
		if !ok {
			writeJSON(w, 401, map[string]string{"error": "bad or missing trigger token"})
			return
		}
		rv := getReview(r.PathValue("id"))
		if rv == nil {
			writeJSON(w, 404, map[string]string{"error": "review not found"})
			return
		}
		rv.mu.Lock()
		readable := rv.Trigger != nil && triggerAllows(scope, rv.PR.Owner, rv.PR.Repo)
		rv.mu.Unlock()
		// The token reads triggered reviews (the Action follows a replacement, which a comment or the webhook may have
		// started) of the repositories it may trigger: one repository's token sees nothing of another's.
		if !readable {
			writeJSON(w, 404, map[string]string{"error": "review not found"})
			return
		}
		writeJSON(w, 200, triggerStatus(rv))
	})
}

// ---- admin: integrations ----

func integrationRoutes(api registrar) {
	api("GET /api/integrations", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) { return integrationsView(), nil }))

	// Secrets are generated here and returned once; regenerating replaces the old one at once. A trigger token with
	// ?repo=owner/name works for that listed repository only; without it, for every listed repository.
	api("POST /api/integrations/{kind}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		secret := randomString(32)
		var err error
		switch r.PathValue("kind") {
		case "trigger-token":
			secret = "prt_" + secret
			repo, rerr := triggerRepoParam(r)
			if rerr != nil {
				return nil, rerr
			}
			err = updateSettings(func(s *Settings) {
				if repo == "" {
					s.TriggerHash = hashID(secret)
					return
				}
				if s.TriggerRepos == nil {
					s.TriggerRepos = map[string]string{}
				}
				s.TriggerRepos[repo] = hashID(secret)
			})
		default:
			return nil, codeErr{404, "unknown integration"}
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"secret": secret, "integrations": integrationsView()}, nil
	}))

	api("DELETE /api/integrations/{kind}", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var err error
		switch r.PathValue("kind") {
		case "trigger-token":
			repo := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("repo")))
			err = updateSettings(func(s *Settings) {
				if repo == "" {
					s.TriggerHash = ""
				} else {
					delete(s.TriggerRepos, repo)
				}
			})
		default:
			return nil, codeErr{404, "unknown integration"}
		}
		return integrationsView(), err
	}))
}

//go:embed examples/prism-action.yml
var actionYAML string

type integrationsOut struct {
	ActionYAML string `json:"action_yaml"`
	PublicURL  string `json:"public_url"` // empty: nothing outside this machine can reach prism
	TriggerURL string `json:"trigger_url"`
	TriggerSet bool   `json:"trigger_set"` // the all-repositories token
	// TriggerRepos: the repositories with a token of their own; Repos: the listed repositories one can be made for
	TriggerRepos []string `json:"trigger_repos"`
	Repos        []string `json:"repos"`
	Slack        any      `json:"slack"`
	Dream        any      `json:"dream"`
}

func integrationsView() integrationsOut {
	s := getSettings()
	shown := s.publicBase()
	repos := []string{}
	for _, c := range s.Repos {
		repos = append(repos, strings.ToLower(c.Repo))
	}
	return integrationsOut{ActionYAML: actionYAML, PublicURL: strings.TrimRight(s.BaseURL, "/"), TriggerURL: shown + "/hooks/trigger", TriggerSet: s.TriggerHash != "", TriggerRepos: slices.Sorted(maps.Keys(s.TriggerRepos)),
		Repos: repos, Slack: slackIntegrationView(), Dream: dreamIntegrationView()}
}

// triggerRepoParam is ?repo=owner/name of a trigger-token request, in lower case: "" for the all-repositories token,
// else a listed repository.
func triggerRepoParam(r *http.Request) (string, error) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if repo == "" {
		return "", nil
	}
	o, n, ok := strings.Cut(repo, "/")
	if !ok {
		return "", codeErr{400, "repo must be owner/name"}
	}
	if _, listed := repoConfig(o, n); !listed {
		return "", codeErr{400, repo + " is not listed under Repositories"}
	}
	return strings.ToLower(repo), nil
}

// reviewable: what every review a person starts in the app passes (the Action, webhooks and @mentions go through
// triggerReview, which checks the same): the repository is one an admin added, its code graph is built, the pull
// request is still open. Licensing never refuses a review (license.go).
func reviewable(t Trigger, owner, name string, num int) error {
	if requireIndex { // tests review repositories they never list
		if _, ok := repoConfig(owner, name); !ok {
			return codeErr{403, fmt.Sprintf("%s/%s isn't added to prism, so it can't be reviewed: an admin adds it under Settings → Repositories", owner, name)}
		}
	}
	pr, err := prOpen(owner, name, num) // before the index: a closed PR never starts a build
	if err != nil {
		return err
	}
	noteVisibility(owner, name, prVisibility(pr)) // what GitHub just said, for counting usage (license.go)
	if requireIndex {
		return needsIndex(t, owner, name, num, "")
	}
	return nil
}

// prOpen refuses a merged or closed pull request: there is nothing left to review and nowhere to post. GitHub is
// asked now; when it can't answer, the state prism last recorded decides. It returns the PR GitHub gave, or nil.
func prOpen(owner, name string, num int) (*ghPR, error) {
	state := ""
	pr, err := fetchPR(owner, name, num)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == 404 { // GitHub answered: no such pull request (or the App can't see it)
		return nil, codeErr{404, fmt.Sprintf("%s/%s#%d doesn't exist, or prism's GitHub App can't see it: check the number and that the App is installed on %s/%s", owner, name, num, owner, name)}
	}
	if err == nil && pr != nil {
		switch {
		case pr.Merged || pr.MergedAt != "":
			state = "merged"
		case pr.State == "closed":
			state = "closed"
		}
	} else if st := loadPRState(owner, name, num).State; prClosed(st) {
		state = st
	}
	if state != "" {
		return nil, codeErr{409, fmt.Sprintf("%s/%s#%d is %s: prism reviews only open pull requests", owner, name, num, state)}
	}
	if err != nil {
		pr = nil
	}
	return pr, nil
}

// requireIndex: a pull request of a listed repository whose code graph was never built is refused with the reason,
// not reviewed blind (no callers, no cross-repo dependents). prism starts the build then, so a retry in a few minutes
// works; a review GitHub's webhook asked for starts by itself once the build finishes. Off in tests, where most
// repositories have no graph; TestReviewNeedsIndex turns it on.
var requireIndex = true

var startFirstGraph = startGraph // tests see the build asked for without cloning

func needsIndex(t Trigger, owner, name string, num int, depth string) error {
	if !requireIndex {
		return nil
	}
	c, _ := repoConfig(owner, name)
	repo := c.Repo
	if repo == "" {
		repo = owner + "/" + name
	}
	if st := loadGraphState(repo); st != nil && st.BuiltAt != nil {
		return nil
	}
	o, n, _ := strings.Cut(repo, "/")
	var after []func(*graphResult, error)
	if t.Source == "github" && t.Head != "" { // the webhook won't ask again: review once the graph is there
		after = append(after, func(res *graphResult, err error) {
			if err != nil {
				log.Printf("%s#%d: not reviewed: building the code graph failed: %v", repo, num, err)
				return
			}
			if _, err := triggerReview(t, owner, name, num, depth); err != nil {
				log.Printf("%s#%d: review after the first index: %v", repo, num, err)
			}
		})
	}
	running := graphRunning(repoKey(o, n)) != nil
	for _, f := range after { // a build already running: review once it ends, without asking for another
		running = whenGraphBuilt(repoKey(o, n), f)
	}
	if running {
		return codeErr{409, fmt.Sprintf("%s is being indexed right now: prism reviews it once its code graph is built. Try again in a few minutes.", repo)}
	}
	startFirstGraph(o, n, graphOpts{Full: true, Reason: "first review of " + repo}, after...)
	return codeErr{409, fmt.Sprintf("%s isn't indexed yet, so prism can't review it. prism started building its code graph now (a few minutes, no model usage): try again then. In prism you can follow it on the repository's page.", repo)}
}
