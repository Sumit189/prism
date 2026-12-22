package main

// The audit log: who changed what, for admins (Settings → Server). Every successful call to a route that isn't a GET
// (and isn't in auditExempt) is one row, written by the api wrapper (server.go, runAudited): the action, who called (an email, or "token link"),
// what it was done to (from the route's path, or what the handler noted with noteAudit) and, when the call changed
// the settings, which sections and fields changed (names only: never a value, so never a secret). A call that changed
// the settings and then failed is a row too, with the error. Only the call's own writes are named: updateSettings
// names each write's changes under the settings lock (noteSettingsWrite), for the request on whose goroutine it
// runs; a sign-in, a background job or another admin's request writing at the same time is never on this row.
// Sign-ins, successful or not, are rows too (auth.go); the same failure (address, reason, account) is one row a
// minute, with a count.
// Rows are kept for a year (pruneAudit, the cleanup job).

import (
	"bytes"
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const auditKeepDays = 365

// auditActions: the action each audited route records. Every route that isn't a GET is audited unless auditExempt
// names it: one missing from here records an action made from its path (auditDerivedAction), and a test asks every
// new route to be in one of the two.
var auditActions = map[string]string{
	"PUT /api/settings":                                    "settings.update",
	"PUT /api/setup":                                       "settings.setup",
	"POST /api/setup/account":                              "setup.account",
	"POST /api/setup/model":                                "setup.model",
	"PUT /api/settings/claude-token":                       "settings.claude_token",
	"PUT /api/settings/provider-key":                       "settings.provider_key",
	"PUT /api/advisories/settings":                         "settings.advisories",
	"POST /api/repos":                                      "repo.add",
	"PUT /api/repos/{owner}/{name}":                        "repo.settings",
	"DELETE /api/repos/{owner}/{name}":                     "repo.remove",
	"PUT /api/repos/{owner}/{name}/advisories/settings":    "repo.advisories",
	"POST /api/repos/{owner}/{name}/index":                 "repo.index",
	"POST /api/repos/{owner}/{name}/graph/rebuild":         "repo.graph_rebuild",
	"POST /api/members":                                    "member.add",
	"PUT /api/members/{email}":                             "member.change",
	"DELETE /api/members/{email}":                          "member.remove",
	"POST /api/github-app/convert":                         "github_app.create",
	"POST /api/github-app/refresh":                         "github_app.refresh",
	"POST /api/github-app/webhook":                         "github_app.webhook",
	"DELETE /api/github-app":                               "github_app.forget",
	"PUT /api/integrations/slack":                          "slack.connect",
	"DELETE /api/integrations/slack":                       "slack.disconnect",
	"PUT /api/integrations/slack/channel":                  "slack.channel",
	"POST /api/integrations/{kind}":                        "integration.token_create",
	"DELETE /api/integrations/{kind}":                      "integration.token_delete",
	"PUT /api/integrations/dream":                          "schedule.dream",
	"PUT /api/dream/settings":                              "dream.settings",
	"POST /api/dream/run":                                  "dream.run_all",
	"PUT /api/schedules/{id}":                              "schedule.update",
	"POST /api/schedules/{id}/run":                         "schedule.run",
	"POST /api/problems/{id}/retry":                        "problem.retry",
	"POST /api/problems/{id}/dismiss":                      "problem.dismiss",
	"POST /api/problems/{id}/remove":                       "problem.repo_remove",
	"POST /api/problems/{id}/keep":                         "problem.repo_keep",
	"PUT /api/learnings/{owner}/{repo}":                    "learnings.edit",
	"POST /api/learnings/{owner}/{repo}/import":            "learnings.import",
	"POST /api/learnings/{owner}/{repo}/chat/{id}":         "learnings.chat_apply",
	"POST /api/learnings/{owner}/{repo}/asks/{id}":         "learnings.ask_decide",
	"POST /api/learned/{owner}/{repo}/{number}/undo":       "learnings.undo_rule",
	"POST /api/repos/{owner}/{name}/chat/{id}/rule":        "learnings.rule_add",
	"POST /api/repos/{owner}/{name}/chat/{id}/rule/ignore": "learnings.rule_ignore",
	"POST /api/dream/{owner}/{repo}":                       "dream.run",
	"POST /api/dream/{owner}/{repo}/apply":                 "dream.apply",
	"POST /api/dream/{owner}/{repo}/discard":               "dream.discard",
	"POST /api/dream/{owner}/{repo}/restore":               "learnings.restore",
	"POST /api/dream/{owner}/{repo}/catalog/{id}/remove":   "dream.catalog_remove",
	"POST /api/learnings/team/restore":                     "learnings.team_restore",
	"POST /api/learnings/{owner}/{repo}/restore":           "learnings.restore",
	"POST /api/learnings/{owner}/{repo}/chat/{id}/undo":    "learnings.auto_undo",
	"PUT /api/learnings/team/auto":                         "learnings.team_auto",
	"POST /api/edges/{id}/accept":                          "map.edge_accept",
	"POST /api/edges/{id}/dismiss":                         "map.edge_dismiss",
	"POST /api/edges/{id}/restore":                         "map.edge_restore",
	"POST /api/map/chat/{id}/apply":                        "map.chat_apply",
	"POST /api/map/chat/{id}/dismiss":                      "map.chat_dismiss",
	"POST /api/reviews/{id}/chat/{msg}/apply":              "finding.chat_apply",
	"POST /api/reviews/{id}/submit":                        "review.post",
	"POST /api/reviews/{id}/more":                          "review.post_more",
	"POST /api/reviews/{id}/learn":                         "review.learn",
	"POST /api/reviews/{id}/same/{sid}":                    "review.same_change",
	"DELETE /api/reviews/{id}":                             "review.delete",
	"POST /api/reviews":                                    "review.start",
	"POST /api/reviews/{id}/stop":                          "review.stop",
	"POST /api/reviews/{id}/resume":                        "review.resume",
	"POST /api/reviews/{id}/explain":                       "review.explain",
	"POST /api/reviews/{id}/summary":                       "review.post_summary",
	"POST /api/reviews/{id}/diagrams":                      "review.post_diagrams",
	"POST /api/reviews/{id}/chat/{msg}/dismiss":            "finding.chat_dismiss",
	"POST /api/repos/{owner}/{name}/advisories/scan":       "repo.advisories_scan",
	"POST /api/problems/pauses/{scope}/clear":              "problem.pause_clear",
}

// auditExempt: the routes that aren't GETs but change nothing worth a row, and why.
var auditExempt = map[string]string{
	"POST /api/setup/database":                "names the database before there is one to write the row to",
	"POST /api/github-app/manifest":           "builds the manifest GitHub is sent to; creating the App is github_app.create",
	"POST /api/reviews/{id}/chat":             "a chat message: kept in its chat, with who wrote it",
	"POST /api/learnings/{owner}/{repo}/chat": "a chat message: kept in its chat, with who wrote it",
	"POST /api/map/chat":                      "a chat message: kept in its chat, with who wrote it",
	"POST /api/repos/{owner}/{name}/chat":     "a chat message: kept in its chat, with who wrote it",
	"POST /api/attention/read":                "marks what the person has read",
	"POST /api/reviews/{id}/watch":            "Check GitHub now: reads the pull request",
	"POST /api/integrations/slack/test":       "a test message to the chosen Slack channel",
	"POST /api/preview":                       "renders text, writes nothing",
}

// auditActionOf is the action a call to the route pattern records, and whether it is audited.
func auditActionOf(pattern string) (string, bool) {
	if a, ok := auditActions[pattern]; ok {
		return a, true
	}
	if _, ok := auditExempt[pattern]; ok || strings.HasPrefix(pattern, "GET ") {
		return "", false
	}
	return auditDerivedAction(pattern), true
}

// auditDerivedAction names a route's action from its path: "POST /api/repos/{owner}/{name}/thing" is "repos.thing",
// a DELETE adds ".delete".
func auditDerivedAction(pattern string) string {
	method, path, _ := strings.Cut(pattern, " ")
	var parts []string
	for _, s := range strings.Split(strings.TrimPrefix(path, "/api/"), "/") {
		if s != "" && !strings.HasPrefix(s, "{") {
			parts = append(parts, s)
		}
	}
	if method == "DELETE" {
		parts = append(parts, "delete")
	}
	return strings.Join(parts, ".")
}

// ---- what a handler adds ----

type auditKey struct{}

// auditNote is what the handler of an audited route adds to its row: a better target, and details; and the settings
// fields its own writes changed (noteSettingsWrite).
type auditNote struct {
	mu      sync.Mutex
	target  string
	detail  map[string]any
	changed []string
}

// noteAudit sets the row's target (unless "") and adds key/value details. Never pass a secret. A route that isn't
// audited ignores it.
func noteAudit(r *http.Request, target string, kv ...any) {
	n, _ := r.Context().Value(auditKey{}).(*auditNote)
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if target != "" {
		n.target = target
	}
	for i := 0; i+1 < len(kv); i += 2 {
		if k, ok := kv[i].(string); ok {
			n.detail[k] = kv[i+1]
		}
	}
}

// auditActor is who made the request: their email, or "token link".
func auditActor(r *http.Request) string {
	if a := whoFrom(r).Email; a != "" {
		return a
	}
	return "token link"
}

// auditTarget is what the route's path names: a repository, an email, an id.
func auditTarget(r *http.Request) string {
	if o := r.PathValue("owner"); o != "" {
		return o + "/" + r.PathValue("name") + r.PathValue("repo")
	}
	for _, k := range []string{"email", "kind", "id"} {
		if v := r.PathValue(k); v != "" {
			if k == "kind" && r.URL.Query().Get("repo") != "" {
				return v + " " + r.URL.Query().Get("repo")
			}
			return v
		}
	}
	return ""
}

// runAudited calls h, the handler of the route pattern, and when the route is audited writes its row: when the call
// succeeded, and when it failed after changing the settings (detail.error says how it failed).
func runAudited(pattern string, r *http.Request, h func(*http.Request) (any, error)) (any, error) {
	action, audited := auditActionOf(pattern)
	if !audited {
		return h(r)
	}
	n := &auditNote{detail: map[string]any{}}
	r = r.WithContext(context.WithValue(r.Context(), auditKey{}, n))
	out, err := func() (any, error) {
		defer watchSettingsWrites(n)()
		return h(r)
	}()
	n.mu.Lock()
	// a call that wrote to a pull request before it failed is kept too: what it posted there stays posted
	changed := len(n.changed) > 0 || n.detail["posted_reply"] == true
	n.mu.Unlock()
	if err == nil || changed {
		auditAPI(r, action, n, err)
	}
	return out, err
}

// auditAPI writes the row of a call to an audited route; err is how it failed, nil when it didn't.
func auditAPI(r *http.Request, action string, n *auditNote, err error) {
	target, detail := auditTarget(r), map[string]any{}
	n.mu.Lock()
	target = cmp.Or(n.target, target)
	maps.Copy(detail, n.detail)
	if len(n.changed) > 0 {
		detail["changed"] = slices.Sorted(slices.Values(n.changed))
	}
	n.mu.Unlock()
	if m := r.PathValue("msg"); m != "" {
		detail["message"] = m
	}
	if err != nil {
		detail["error"] = clipRunes(err.Error(), 300)
	}
	audit(auditActor(r), action, target, detail)
}

// ---- which settings writes are a request's own ----

// settingsWriters: the audited calls running now, by the goroutine serving them. A handler writes the settings on its
// request's goroutine (updateSettings is synchronous), so that goroutine is what ties a write to its request without
// passing the request down to every updateSettings call. A write from any other goroutine (a sign-in, a background
// job, another request) belongs to no row.
var settingsWriters struct {
	sync.Mutex
	by map[uint64]*auditNote
	n  atomic.Int32 // len(by), read without the lock by every write
}

// watchSettingsWrites adds this goroutine's settings writes to n until the returned function is called.
func watchSettingsWrites(n *auditNote) func() {
	id := goid()
	settingsWriters.Lock()
	if settingsWriters.by == nil {
		settingsWriters.by = map[uint64]*auditNote{}
	}
	settingsWriters.by[id] = n
	settingsWriters.n.Store(int32(len(settingsWriters.by)))
	settingsWriters.Unlock()
	return func() {
		settingsWriters.Lock()
		delete(settingsWriters.by, id)
		settingsWriters.n.Store(int32(len(settingsWriters.by)))
		settingsWriters.Unlock()
	}
}

// noteSettingsWrite: updateSettings stored after over before (called under the settings lock). The fields it changed
// go to the audited call running on this goroutine, if any.
func noteSettingsWrite(before, after Settings) {
	if settingsWriters.n.Load() == 0 {
		return
	}
	id := goid()
	settingsWriters.Lock()
	n := settingsWriters.by[id]
	settingsWriters.Unlock()
	if n == nil {
		return
	}
	ch := settingsChanges(before, after)
	n.mu.Lock()
	for _, c := range ch {
		if !slices.Contains(n.changed, c) {
			n.changed = append(n.changed, c)
		}
	}
	n.mu.Unlock()
}

// goid is the running goroutine's id, from the first line of its stack ("goroutine 18 [running]:"). Go has no API for
// it on purpose; here it only ties a settings write to the request served on the same goroutine.
func goid() uint64 {
	var buf [64]byte
	f := bytes.Fields(buf[:runtime.Stack(buf[:], false)])
	if len(f) < 2 {
		return 0
	}
	id, _ := strconv.ParseUint(string(f[1]), 10, 64)
	return id
}

// audit writes one row and returns its id (0 when it couldn't); a failure is logged, never in the way of what was
// done.
func audit(actor, action, target string, detail map[string]any) int64 {
	if pool() == nil {
		return 0
	}
	if detail == nil {
		detail = map[string]any{}
	}
	d, err := jsonText(detail)
	if err != nil {
		d = "{}"
	}
	var id int64
	if err := dbScan(`INSERT INTO audit_log (actor, action, target, detail) VALUES ($1, $2, $3, $4) RETURNING id`,
		[]any{clipRunes(actor, 200), action, clipRunes(target, 300), d}, &id); err != nil {
		log.Printf("audit log: %s %s: %v", action, target, err)
	}
	return id
}

// settingsChanges names what differs between two settings: a section ("repos", "members") or a section's field
// ("slack.bot_token"). Names only, never values.
func settingsChanges(before, after Settings) []string {
	top := func(s Settings) map[string]json.RawMessage {
		b, _ := json.Marshal(s)
		var m map[string]json.RawMessage
		json.Unmarshal(b, &m)
		return m
	}
	obj := func(raw json.RawMessage) (map[string]json.RawMessage, bool) {
		var m map[string]json.RawMessage
		if len(raw) == 0 {
			return map[string]json.RawMessage{}, true
		}
		return m, json.Unmarshal(raw, &m) == nil && m != nil
	}
	b, a := top(before), top(after)
	var out []string
	for _, k := range slices.Sorted(maps.Keys(mergeKeys(b, a))) {
		if bytes.Equal(b[k], a[k]) {
			continue
		}
		ob, okb := obj(b[k])
		oa, oka := obj(a[k])
		if !okb || !oka {
			out = append(out, k)
			continue
		}
		for _, f := range slices.Sorted(maps.Keys(mergeKeys(ob, oa))) {
			if !bytes.Equal(ob[f], oa[f]) {
				out = append(out, k+"."+f)
			}
		}
	}
	return out
}

func mergeKeys(a, b map[string]json.RawMessage) map[string]bool {
	m := map[string]bool{}
	for k := range a {
		m[k] = true
	}
	for k := range b {
		m[k] = true
	}
	return m
}

// auditSignIn records a Google sign-in, with the address it came from.
func auditSignIn(r *http.Request, email string) {
	audit(email, "signin.success", email, map[string]any{"ip": clientIP(r)})
}

// signInFailureWindow: the same failed sign-in (one address, one reason, one account) is one row per window, its
// count going up.
const signInFailureWindow = time.Minute

var signInFailures = struct {
	sync.Mutex
	by map[string]*signInFailureRow // by signInFailureKey
}{by: map[string]*signInFailureRow{}}

// signInFailureKey groups failed sign-ins: behind a reverse proxy every client has the proxy's address, so the
// address alone would hide a second person's failure, or another reason, under the first one's row.
func signInFailureKey(ip, why, email string) string {
	return ip + "|" + why + "|" + strings.ToLower(email)
}

type signInFailureRow struct {
	id      int64
	since   time.Time
	count   int
	written int       // the count the row holds
	wroteAt time.Time // when it was last written
}

// signInFailureWriteEvery: a repeat raises the row's count in memory and writes it at most this often; the rest is
// written when the row's window is over (the next failure, or the cleanup job: flushSignInFailures). A flood of
// failed callbacks is then a write every few seconds, not one per request on one hot row.
const signInFailureWriteEvery = 10 * time.Second

// auditSignInFailure records a refused sign-in and why. email is the address Google returned: the actor and target
// only when Google verified it (verified); an unverified one is only a claim, kept in the detail. The same failure
// (address, reason, account) within signInFailureWindow is one row: the first, whose detail.count counts them all, so
// a flood of failed callbacks can't flood the log. The database is written outside the lock.
func auditSignInFailure(r *http.Request, why, email string, verified bool) {
	ip := clientIP(r)
	actor, target, detail := "unknown", "", map[string]any{"reason": why, "ip": ip, "count": 1}
	if verified && email != "" {
		actor, target = email, email
	} else if email != "" {
		detail["claimed_email"] = email
	}
	key, now := signInFailureKey(ip, why, email), time.Now()
	signInFailures.Lock()
	if f := signInFailures.by[key]; f != nil && now.Sub(f.since) < signInFailureWindow {
		f.count++
		var id int64
		n := 0
		if f.id != 0 && now.Sub(f.wroteAt) >= signInFailureWriteEvery { // id 0: still being written; its writer sets the count
			id, n, f.written, f.wroteAt = f.id, f.count, f.count, now
		}
		signInFailures.Unlock()
		if id != 0 {
			setSignInFailureCount(id, n)
		}
		return
	}
	stale := takeSignInFailures(now, false)
	f := &signInFailureRow{since: now, count: 1}
	signInFailures.by[key] = f
	signInFailures.Unlock()
	for id, n := range stale {
		setSignInFailureCount(id, n)
	}
	id := audit(actor, "signin.failure", target, detail)
	signInFailures.Lock()
	f.id, f.written, f.wroteAt = id, f.count, time.Now()
	n := f.count
	signInFailures.Unlock()
	if id != 0 && n > 1 {
		setSignInFailureCount(id, n)
	}
}

// takeSignInFailures drops the rows whose window is over and returns the counts they still have to write (id -> count);
// all: the counts of the open rows too. The caller holds signInFailures and writes them after unlocking.
func takeSignInFailures(now time.Time, all bool) map[int64]int {
	out := map[int64]int{}
	for k, f := range signInFailures.by {
		over := now.Sub(f.since) >= signInFailureWindow
		if (over || all) && f.id != 0 && f.count > f.written {
			out[f.id] = f.count
			f.written, f.wroteAt = f.count, now
		}
		if over {
			delete(signInFailures.by, k)
		}
	}
	return out
}

// flushSignInFailures writes every count not written yet (the cleanup job; tests).
func flushSignInFailures() {
	signInFailures.Lock()
	out := takeSignInFailures(time.Now(), true)
	signInFailures.Unlock()
	for id, n := range out {
		setSignInFailureCount(id, n)
	}
}

// setSignInFailureCount raises a failure row's count to n (never lowers it: two updates may land out of order).
func setSignInFailureCount(id int64, n int) {
	if err := dbExec(`UPDATE audit_log SET detail = jsonb_set(detail, '{count}', to_jsonb(GREATEST(COALESCE((detail->>'count')::int, 0), $2::int))) WHERE id = $1`, id, n); err != nil {
		log.Printf("audit log: signin.failure: %v", err)
	}
}

// clientIP is the address the request came from, for the sign-in rate limit and the audit log's "ip": the peer's;
// when the peer is a reverse proxy named in PRISM_TRUSTED_PROXIES (comma-separated addresses or CIDRs), the
// right-most X-Forwarded-For address that isn't one of those proxies (the left-most when all are). X-Forwarded-For is
// read only from a trusted peer: anyone else could write any address into it.
func clientIP(r *http.Request) string {
	peer := r.RemoteAddr
	if h, _, err := net.SplitHostPort(peer); err == nil {
		peer = h
	}
	trusted := trustedProxies()
	if len(trusted) == 0 || !ipIn(peer, trusted) {
		return peer
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for h := range strings.SplitSeq(v, ",") {
			if h = strings.TrimSpace(h); net.ParseIP(h) != nil {
				hops = append(hops, h)
			}
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		if !ipIn(hops[i], trusted) {
			return hops[i]
		}
	}
	if len(hops) > 0 {
		return hops[0]
	}
	return peer
}

// trustedProxies parses PRISM_TRUSTED_PROXIES; an entry that is neither an address nor a CIDR is logged and skipped.
func trustedProxies() []*net.IPNet {
	var out []*net.IPNet
	for e := range strings.SplitSeq(os.Getenv("PRISM_TRUSTED_PROXIES"), ",") {
		if e = strings.TrimSpace(e); e == "" {
			continue
		}
		if !strings.Contains(e, "/") {
			if ip := net.ParseIP(e); ip != nil {
				bits := 128
				if ip.To4() != nil {
					bits = 32
				}
				e += "/" + strconv.Itoa(bits)
			}
		}
		_, n, err := net.ParseCIDR(e)
		if err != nil {
			log.Printf("PRISM_TRUSTED_PROXIES: %q is not an address or CIDR: skipped", e)
			continue
		}
		out = append(out, n)
	}
	return out
}

func ipIn(s string, nets []*net.IPNet) bool {
	ip := net.ParseIP(s)
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// pruneAudit drops rows older than a year (the cleanup job).
func pruneAudit() {
	flushSignInFailures() // counts of failed sign-ins whose minute is over and nothing came after
	if err := dbExec(`DELETE FROM audit_log WHERE at < now() - make_interval(days => $1)`, auditKeepDays); err != nil {
		log.Printf("audit log: %v", err)
	}
}

// ---- reading it ----

type auditRow struct {
	ID     int64           `json:"id"`
	At     time.Time       `json:"at"`
	Actor  string          `json:"actor"`
	Action string          `json:"action"`
	Target string          `json:"target"`
	Detail json.RawMessage `json:"detail"`
}

// auditRows is up to limit rows older than the row before (0: the newest), newest first.
func auditRows(before int64, limit int) ([]auditRow, error) {
	out := []auditRow{}
	err := dbRows(`SELECT id, at, actor, action, target, detail FROM audit_log WHERE ($1::bigint = 0 OR id < $1::bigint) ORDER BY id DESC LIMIT $2`,
		[]any{before, limit}, func(r pgx.Rows) error {
			var x auditRow
			if err := r.Scan(&x.ID, &x.At, &x.Actor, &x.Action, &x.Target, &x.Detail); err != nil {
				return err
			}
			out = append(out, x)
			return nil
		})
	return out, err
}

// csvCell keeps a spreadsheet from reading a cell as a formula.
func csvCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// auditCSVPage: rows read at a time for the CSV export; a variable so a test can page through a few.
var auditCSVPage = 1000

func auditRoutes(api registrar) {
	api("GET /api/audit", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 {
			limit = 50
		}
		limit = min(limit, 500)
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		rows, err := auditRows(max(before, 0), limit+1)
		if err != nil {
			return nil, err
		}
		more := len(rows) > limit
		return map[string]any{"entries": rows[:min(len(rows), limit)], "more": more, "keep_days": auditKeepDays}, nil
	}))

	// The whole log, streamed a page at a time. A read that fails once rows were sent can't change the status any
	// more: the file then ends with a row that says it is incomplete.
	api("GET /api/audit.csv", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		rows, err := auditRows(0, auditCSVPage)
		if err != nil {
			return nil, err
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="prism-audit-%s.csv"`, time.Now().Format("2006-01-02")))
		c := csv.NewWriter(w)
		c.Write([]string{"time", "actor", "action", "target", "detail"})
		for len(rows) > 0 {
			for _, x := range rows {
				c.Write([]string{x.At.UTC().Format(time.RFC3339), csvCell(x.Actor), x.Action, csvCell(x.Target), csvCell(string(x.Detail))})
			}
			c.Flush()
			if len(rows) < auditCSVPage || r.Context().Err() != nil {
				break
			}
			if rows, err = auditRows(rows[len(rows)-1].ID, auditCSVPage); err != nil {
				c.Write([]string{time.Now().UTC().Format(time.RFC3339), "", "export.incomplete", "", csvCell("the export stopped early: " + err.Error())})
				break
			}
		}
		c.Flush()
		return nil, nil
	}))
}
