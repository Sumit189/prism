package main

// Failures and recovery: everything prism does when something goes wrong lives here, and every other file calls in.
//
//   - classifyErr decides, in one place, what kind of failure an error is:
//     LIMIT: a usage or rate limit (the model's, GitHub's, OSV.dev's) or prism's own monthly budget;
//     TRANSIENT: the network, a timeout, a server error, an overloaded or unreachable model, the database
//     connection, a git fetch, a full disk, prism stopping mid-work;
//     PERMANENT: rejected credentials, a missing permission, a repository or pull request that is gone, a pull
//     request closed before posting, a bad setting, a model that keeps answering garbage after its retries.
//     failText is the one table of what each kind says, in plain English, and what to do about it.
//   - the policy (failure.next): a LIMIT pauses until it lifts (an unknown reset: 5, 10, 20, 40 minutes, then hourly)
//     and continues by itself; a TRANSIENT failure is retried from the last checkpoint, 30 seconds doubling up to an
//     hour, with jitter, and needs attention once it has failed for 24 hours (it is still retried hourly); a
//     PERMANENT one stops and needs attention, with a Retry button. Work that was running when prism stopped twice in
//     a row (a crash loop) needs attention instead of a third start. backoff is the only backoff in prism: the agent
//     loop's request retries, GitHub's and OSV's pauses, Slack's reconnects and every retry here use it.
//   - pauses (setPause / pausedFor): what is paused and until when, per model provider ("model:<provider>"), for
//     GitHub ("github", with its per-resource limits in ghRate) and OSV.dev ("osv"). Every pause is kept in the
//     database (config "pauses", and GitHub's nearly spent limits in config "github_rate"), so a restart doesn't
//     run into the same limit again. The budget is never stored as a pause: overBudget says it.
//   - work: every unit of background work is a row of the work table (kind, target, status, attempts, when it is
//     tried next, the last failure, a pointer to its checkpoint), written as it happens. The runner (recoveryTick)
//     retries what is due through each kind's retry in workers.
//   - the outbox: before prism posts a review on GitHub it records the intent (the post row), and the post carries
//     prism's review marker; a retry or a restart reads the markers on the pull request first, so a review, comment or
//     summary is never posted twice. A same-change suggestion carries its own marker and is checked the same way
//     (commentLanded). A person's press is recorded too ("press" work), only to be recorded as posted if it landed.
//     The work ends after the review is stored as posted, never before: a stop in between is reconciled at start.
//   - conversations: prism's replies in its comments' threads (reply.go) are work too: a failure or a pause waits for
//     the policy instead of being dropped.
//   - webhooks: each delivery is stored when it arrives (a redelivery's id is already there: ignored), processed,
//     and processed again at start if prism stopped in the middle: the event inbox the router (hookevents.go) runs
//     from. An edit of one of prism's own comments that failed (editOwnComment) is "edit" work, retried here, and
//     the summary comment's last state (stickyDone) is "sticky" work.
//   - start-up (recoverAtStart): reviews that were running resume from their checkpoint, oldest first, then the
//     outbox, then stored webhook deliveries, then the other work; reviews resume within "Reviews at once".
//   - decisions: what a person or prism decided after something already happened (a review posted, a bypass, a
//     withdraw) is written with recordDecisions; a failed write becomes decisions work instead of being lost.
//   - the Problems page and the banner (problemsRoutes, problemsBrief).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ---- failure classes ----

const (
	classLimit     = "limit"
	classTransient = "transient"
	classPermanent = "permanent"
)

// failure is a classified error. Reason is a row of failText.
type failure struct {
	Class  string
	Reason string
	Scope  string    // a limit: what it pauses (model:<provider>, github, osv, budget)
	Until  time.Time // a limit: when it lifts; zero when unknown
	Detail string    // the error's own text, for admins only: never posted to GitHub
}

// failText says what each kind of failure is and what to do about it. "outcome" is not a problem: a review that
// had nothing to review, was too large or was stopped ended the way it should.
var failText = map[string]struct{ class, msg, fix string }{
	"model_limit":  {classLimit, "The model's usage limit is reached", "Nothing: prism continues by itself when the limit resets."},
	"github_limit": {classLimit, "GitHub's rate limit is reached", "Nothing: prism continues by itself when GitHub allows it again."},
	"osv_limit":    {classLimit, "OSV.dev asked prism to slow down", "Nothing: prism continues by itself."},
	"budget":       {classLimit, "This month's model budget is used up", "Raise the monthly budget in Settings (prism continues at once), or wait for next month."},
	"network":      {classTransient, "prism couldn't reach the service over the network", "Nothing: prism tries again. If it lasts, check this machine's network."},
	"timeout":      {classTransient, "It took too long and timed out", "Nothing: prism tries again."},
	"server":       {classTransient, "GitHub or the model's service had a server error", "Nothing: prism tries again."},
	"overloaded":   {classTransient, "The model's service is overloaded", "Nothing: prism tries again."},
	"unreachable":  {classTransient, "The model provider isn't answering", "Check that the provider is running and reachable (Ollama, the LiteLLM proxy); prism tries again."},
	"busy":         {classTransient, "Something it needs is still being prepared", "Nothing: prism tries again."},
	"database":     {classTransient, "The database connection dropped", "Nothing: prism tries again. If it lasts, check the database."},
	"git":          {classTransient, "A git clone or fetch failed", "Nothing: prism tries again. If it lasts, check that this machine can reach GitHub."},
	"disk_full":    {classTransient, "The disk is full", "Free disk space on the machine prism runs on; prism tries again."},
	"crash":        {classTransient, "prism stopped while this was running", "Nothing: it continues from its last checkpoint."},
	"auth":         {classPermanent, "The credentials were rejected", "Check the model's key or sign-in (Settings → Model provider) or the GitHub App (Settings → GitHub), then Retry."},
	"permission":   {classPermanent, "prism's GitHub App can't do this here", "Install the GitHub App on the repository and accept its permissions, then Retry."},
	"gone":         {classPermanent, "The repository or pull request is gone or was renamed", "Check the repository in Settings → Repositories, then Retry or Dismiss."},
	"closed":       {classPermanent, "The pull request was closed or merged first", "Nothing to do: Dismiss it, or reopen the pull request and Retry."},
	"config":       {classPermanent, "A setting is missing or invalid", "Fix the setting the details name, then Retry."},
	"bad_output":   {classPermanent, "The model didn't give a usable answer, even after retries", "Retry, or choose another model in Settings → Model provider."},
	"crash_loop":   {classPermanent, "prism stopped twice while this was running", "Retry it; if prism stops again, its log says why."},
	"failed":       {classPermanent, "It failed", "Read the details, then Retry."},
	"repo_deleted": {classPermanent, "The repository was deleted on GitHub: prism stopped everything for it and kept its data", "Remove it from prism, or Keep it if it was restored on GitHub (prism turns it back on)."},
	"repo_taken":   {classPermanent, "The repository was renamed or moved on GitHub to a name prism already lists", "Remove one of the two in Settings → Repositories, then Retry: prism moves the old one's settings, rules and links to the new name."},
	"outcome":      {classPermanent, "", ""},
}

func (f failure) msg() string { return failText[f.Reason].msg }
func (f failure) fix() string { return failText[f.Reason].fix }

// quiet: an ending, not a problem to show or retry.
func (f failure) quiet() bool { return f.Reason == "outcome" }

// attentionErr is something a person must decide (a reason of failText): it needs attention at once.
type attentionErr struct{ reason, why string }

func (e attentionErr) Error() string { return e.why }

// pauseErr is a limit prism knows of before trying: a paused model, the budget, a review's turn under a limit.
type pauseErr struct {
	reason, scope, why string
	until              time.Time
}

func (e pauseErr) Error() string { return e.why }

// errLater: a retry started work that ends in the background and records its own end.
var errLater = errors.New("continues in the background")

// classifyErr is the one place that decides what kind of failure err is.
func classifyErr(err error) failure {
	if err == nil {
		return failure{}
	}
	f := failure{Detail: err.Error()}
	set := func(reason string) failure {
		f.Reason, f.Class = reason, failText[reason].class
		if f.Class == classLimit && f.Scope == "" {
			f.Scope = map[string]string{"github_limit": "github", "osv_limit": "osv", "budget": "budget"}[reason]
		}
		return f
	}
	low := strings.ToLower(f.Detail)
	var pe pauseErr
	var ae attentionErr
	var me *ModelError
	var ge *APIError
	var ce codeErr
	var pg *pgconn.PgError
	var ne net.Error
	switch {
	case errors.As(err, &pe):
		f.Scope, f.Until = pe.scope, pe.until
		return set(pe.reason)
	case errors.As(err, &ae):
		return set(ae.reason)
	case errors.As(err, new(prClosedErr)):
		return set("closed")
	case errClass(err) != "":
		prov := activeProvider()
		if errors.As(err, &me) && me.Provider != "" {
			prov, f.Until = me.Provider, me.Until
		}
		switch errClass(err) {
		case "usage_limit":
			f.Scope = "model:" + prov
			if rl := lastRL.Load(); f.Until.IsZero() && prov == provClaudeCode && rl != nil && rl.ResetsAt > 0 {
				f.Until = time.Unix(rl.ResetsAt, 0)
			}
			return set("model_limit")
		case "transient":
			switch {
			case strings.Contains(low, "overloaded"):
				return set("overloaded")
			case strings.Contains(low, "connection refused") || strings.Contains(low, "no such host"):
				return set("unreachable")
			case strings.Contains(low, "http 5"):
				return set("server")
			}
			return set("network")
		case "timeout":
			return set("timeout")
		case "auth":
			return set("auth")
		case "context", "max_turns", "max_budget", "structured_retries", "refused":
			return set("bad_output")
		}
		if strings.Contains(low, "no model is chosen") || strings.Contains(low, "unknown model provider") {
			return set("config")
		}
	case errors.As(err, &ge):
		gl := strings.ToLower(ge.Msg)
		switch {
		case ge.Status == 429 || ge.Status == 403 && strings.Contains(gl, "rate limit"):
			_, f.Until = pollPaused()
			return set("github_limit")
		case ge.Status >= 500:
			return set("server")
		case ge.Status == 408:
			return set("timeout")
		case ge.Status == 401:
			return set("auth")
		case ge.Status == 403:
			return set("permission")
		case ge.Status == 404 || ge.Status == 410:
			return set("gone")
		}
		return set("failed")
	case errors.Is(err, syscall.ENOSPC):
		return set("disk_full")
	case errors.As(err, new(*pgconn.ConnectError)) || pgconn.Timeout(err) || pgconn.SafeToRetry(err) ||
		errors.As(err, &pg) && (strings.HasPrefix(pg.Code, "08") || pg.Code == "57P01" || pg.Code == "57P03"):
		return set("database")
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		return set("timeout")
	case errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED):
		return set("network")
	case errors.As(err, &ce):
		switch ce.code {
		case 429:
			if strings.Contains(low, "not started") || strings.Contains(low, "usage") {
				break // a limit at the door: the text below says which
			}
			return set("busy")
		case 412:
			return set("config")
		case 403:
			return set("permission")
		case 404:
			return set("gone")
		}
	}
	// what crossed a string boundary (git's output, a stored review's error) is read by its words
	switch {
	case strings.HasPrefix(low, notStartedPrefix) || strings.Contains(low, "not started: "):
		if overBudget() != "" {
			return set("budget")
		}
		f.Scope = "model:" + activeProvider()
		return set("model_limit")
	case strings.Contains(low, "usage limit") || strings.Contains(low, "usage is high"):
		f.Scope = "model:" + activeProvider()
		return set("model_limit")
	case strings.Contains(low, "interrupted: the app stopped"):
		return set("crash")
	case strings.Contains(low, "too large to review") || strings.HasPrefix(low, "nothing to review") || strings.Contains(low, "already reviewed at this commit") ||
		low == strings.ToLower(stoppedMsg) || strings.HasPrefix(low, "stopped: "):
		return set("outcome")
	case strings.Contains(low, "only open pull requests"):
		return set("closed")
	case strings.Contains(low, "no space left on device"):
		return set("disk_full")
	case strings.Contains(low, "try again in a") || strings.Contains(low, "is being indexed"):
		return set("busy")
	case strings.Contains(low, "conn closed") || strings.Contains(low, "database is shutting down"):
		return set("database")
	}
	for _, w := range []string{"could not resolve host", "connection reset", "connection refused", "timed out", "early eof", "remote end hung up",
		"tls handshake", "temporary failure in name resolution", "network is unreachable", "i/o timeout", "broken pipe", "unexpected eof"} {
		if strings.Contains(low, w) {
			if strings.Contains(low, "git ") || strings.Contains(low, "clone") || strings.Contains(low, "fetch") {
				return set("git")
			}
			if w == "timed out" || w == "i/o timeout" {
				return set("timeout")
			}
			return set("network")
		}
	}
	return set("failed")
}

// ---- the model providers' errors (agent.go's requests, Claude Code's result line) ----

// retryable: a request worth asking again after a short wait, inside one run.
func (e *modelAPIError) retryable() bool {
	if e.Net {
		return true
	}
	if e.billing() {
		return false // waiting won't add credits
	}
	return e.Status == 408 || e.Status == 409 || e.Status == 429 || e.Status >= 500 || e.Type == "overloaded_error"
}

// class maps a failed request to the pipeline's model classes (usage_limit, transient, auth, context, other).
func (e *modelAPIError) class() string {
	low := strings.ToLower(e.Msg + " " + e.Code + " " + e.Type)
	switch {
	case e.billing():
		return "usage_limit"
	case e.Status == 401 || e.Status == 403 || e.Type == "authentication_error" || e.Type == "permission_error":
		return "auth"
	case e.Status == 429:
		return "usage_limit"
	case strings.Contains(low, "context_length") || strings.Contains(low, "prompt is too long") || strings.Contains(low, "context window") ||
		strings.Contains(low, "maximum context length") || strings.Contains(low, "too many tokens") || strings.Contains(low, "context length"):
		return "context"
	case e.Net || e.Status >= 500 || e.Type == "overloaded_error" || e.Status == 408:
		return "transient"
	}
	return "other"
}

// billing: the account is out of credits or quota, which no retry fixes.
func (e *modelAPIError) billing() bool {
	if e.Code == "insufficient_quota" || e.Type == "billing_error" || e.Type == "insufficient_quota" || e.Status == 402 {
		return true
	}
	if e.Status != 400 && e.Status != 403 && e.Status != 429 {
		return false
	}
	low := strings.ToLower(e.Msg)
	return strings.Contains(low, "no credits") || strings.Contains(low, "credit balance") || strings.Contains(low, "insufficient_quota") ||
		strings.Contains(low, "exceeded your current quota")
}

// The agent loop's retries of one request (agent.go): up to maxRetries more, waiting Retry-After when the API gives
// one (at most maxRetryWait; longer, and the limit is reported instead), else the backoff from retryBase.
var (
	maxRetries   = 4
	retryBase    = 2 * time.Second
	maxRetryWait = 2 * time.Minute
)

// modelRetryWait: whether to ask again after the attempt-th failed request (from 0), and after how long.
func modelRetryWait(ae *modelAPIError, attempt int) (time.Duration, bool) {
	wait := ae.RetryAfter
	if wait == 0 {
		wait = jitter(backoff(attempt, retryBase, retryBase<<5))
	}
	return wait, ae.retryable() && attempt < maxRetries && wait <= maxRetryWait
}

// classifyResult maps Claude Code's terminal signals to a model class. Text in the model's reply never decides it:
// "rate limit" in an assistant message is a code review comment, not a quota.
// A retried 429 (api_retry rate_limit) the CLI recovered from does not outrank the run's real terminal subtype:
// otherwise a max_turns run would stop every remaining verifier as "usage limit".
func classifyResult(res *resultLine, rl *RateLimit, lastRetry string) string {
	if (rl != nil && rl.Status == "rejected") || (res != nil && res.APIErrorStatus == 429) {
		return "usage_limit"
	}
	if res == nil {
		if lastRetry == "rate_limit" {
			return "usage_limit"
		}
		return "transient" // no result line: the process died or the stream broke
	}
	switch res.Subtype {
	case "error_max_turns":
		return "max_turns"
	case "error_max_budget_usd":
		return "max_budget"
	case "error_max_structured_output_retries":
		return "structured_retries"
	}
	if lastRetry == "rate_limit" && res.IsError {
		return "usage_limit" // an API error after rate-limit retries ran out
	}
	if res.APIErrorStatus >= 500 || lastRetry == "overloaded" || lastRetry == "server_error" ||
		strings.Contains(strings.ToLower(res.Result), "overloaded") {
		return "transient"
	}
	return "other"
}

// errClass is a model failure's class, "" for an error that isn't one.
func errClass(err error) string {
	var ce *ModelError
	if errors.As(err, &ce) {
		return ce.Class
	}
	var ae *modelAPIError
	if errors.As(err, &ae) {
		return ae.class()
	}
	return ""
}

// stopsEverything: after this failure no other run of the same review can succeed either (the limit is per
// account, a rejected key is rejected for every run), so the pipeline stops starting new ones.
func stopsEverything(class string) bool { return class == "usage_limit" || class == "auth" }

// noteModelRun records what a model run's end says about its provider: a usage limit pauses it, a success lifts a
// pause, but only one set before the run started: a run already in flight when another hit the limit may still get
// through, and that says nothing about the limit.
func noteModelRun(provider string, start time.Time, err error) {
	scope := "model:" + provider
	if err == nil {
		liftPause(scope, start)
		return
	}
	if f := classifyErr(err); f.Reason == "model_limit" {
		setPause(scope, f.Until, providerLabel(provider)+" usage limit reached")
	}
}

// ---- backoff, and the policy ----

// backoff is the wait before retry number attempt (from 0): base, doubling, at most ceil. Every retry in prism waits
// this.
func backoff(attempt int, base, ceil time.Duration) time.Duration {
	d := base
	for i := 0; i < attempt && d < ceil; i++ {
		d *= 2
	}
	return min(d, ceil)
}

// blipWait is retryBlip's first wait (tests shorten it).
var blipWait = 2 * time.Second

// retryBlip runs fn, and again (after 2 s, then 4 s) while it fails with a blip: a transient failure that came
// quickly (a dropped connection, a 502, an overloaded model). A timeout isn't a blip: it already took long, and so do
// limits and permanent failures; those are the work's to retry (the outbox, the runner). Every retry in place in prism
// goes through here.
func retryBlip(ctx context.Context, fn func() error) error {
	for try := 0; ; try++ {
		err := fn()
		if f := classifyErr(err); err == nil || try == 2 || f.Class != classTransient || f.Reason == "timeout" || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(backoff(try, blipWait, 4*blipWait)):
		}
	}
}

// jitter adds up to a quarter at random, so many waiters don't all come back at once.
func jitter(d time.Duration) time.Duration { return d + time.Duration(rand.Int64N(int64(d/4)+1)) }

const (
	retryFirst     = 30 * time.Second // a transient failure's first retry; it doubles up to retryCeil
	retryCeil      = time.Hour
	attentionAfter = 24 * time.Hour // a transient failure this old needs a person too (and is still retried hourly)
	pausedRecheck  = 10 * time.Minute
)

// pauseSteps: how a pause with no known end grows, per kind of scope: first wait, longest wait.
var pauseSteps = map[string][2]time.Duration{"model": {5 * time.Minute, time.Hour}, "github": {time.Minute, 30 * time.Minute}, "osv": {30 * time.Second, 10 * time.Minute}}

// next is what the policy does after the attempts-th failure in a row (from 1), failing since since: the work's
// status and when it is tried again (zero: when a person, or the budget, says so).
func (f failure) next(attempts int, since, now time.Time) (string, time.Time) {
	switch f.Class {
	case classLimit:
		if f.Scope == "budget" {
			return "paused", time.Time{} // recoveryTick continues it once the budget allows
		}
		if !f.Until.After(now) {
			f.Until = now.Add(backoff(attempts-1, 5*time.Minute, time.Hour))
		}
		return "paused", f.Until
	case classTransient:
		at := now.Add(jitter(backoff(attempts-1, retryFirst, retryCeil)))
		if now.Sub(since) >= attentionAfter {
			return "needs_attention", at
		}
		return "retrying", at
	}
	return "needs_attention", time.Time{}
}

// pausedRetryAt is when work that found a limit in its way at end looks again: when the model's pause ends, and at
// least pausedRecheck later (dreaming).
func pausedRetryAt(end time.Time) time.Time {
	at := end.Add(pausedRecheck)
	if until, _ := pausedFor("model:" + activeProvider()); until.After(at) {
		at = until
	}
	return at
}

// ---- pauses ----

type pause struct {
	Until time.Time `json:"until"`
	Why   string    `json:"why"`
	Known bool      `json:"known,omitempty"` // the end came from the service, not from backoff
	N     int       `json:"n,omitempty"`     // pauses in a row without a known end
	Set   time.Time `json:"set,omitempty"`   // the last failure that set or kept it
}

var pauses = struct {
	sync.Mutex
	m    map[string]pause
	wake chan struct{} // closed when a pause lifts or the budget changes: waiters look again
}{m: map[string]pause{}, wake: make(chan struct{})}

func scopeKind(scope string) string { k, _, _ := strings.Cut(scope, ":"); return k }

// setPause pauses scope until until; zero is unknown, and the pause grows by pauseSteps, one step per pause: the
// failures of runs in flight while a pause is in force keep it as it is. It never shortens a pause, except that a
// known end replaces a guessed one. It returns when the pause ends.
func setPause(scope string, until time.Time, why string) time.Time {
	now := pollClock()
	pauses.Lock()
	p := pauses.m[scope]
	was := p.Until
	switch {
	case until.IsZero():
		if p.Until.After(now) {
			break
		}
		st := pauseSteps[scopeKind(scope)]
		p.Until, p.Known = now.Add(backoff(p.N, st[0], st[1])), false
		p.N++
	case !p.Known || until.After(p.Until) || p.Until.Before(now):
		p.Until, p.Known = until, true
	}
	p.Why, p.Set = why, now
	pauses.m[scope] = p
	until = p.Until
	pauses.Unlock()
	// saved so a restart keeps it; a GitHub or OSV pause only when its end moved (requests in flight that meet the
	// same pause write nothing)
	if scopeKind(scope) == "model" || !until.Equal(was) {
		savePauses()
		log.Printf("%s: paused until %s", why, until.Format(time.Kitchen))
	}
	return until
}

// pausedFor: scope is paused now, until when and why (zero when it isn't).
func pausedFor(scope string) (time.Time, string) {
	now := pollClock()
	pauses.Lock()
	defer pauses.Unlock()
	if p, ok := pauses.m[scope]; ok && now.Before(p.Until) {
		return p.Until, p.Why
	}
	return time.Time{}, ""
}

// pauseOK: scope answered: the next pause without a known end starts small again. The pause in force stays.
func pauseOK(scope string) {
	pauses.Lock()
	if p, ok := pauses.m[scope]; ok && p.N > 0 {
		p.N = 0
		pauses.m[scope] = p
	}
	pauses.Unlock()
}

// clearPause lifts scope's pause, and wakes whatever waits on one.
func clearPause(scope string) { liftPause(scope, time.Time{}) }

// liftPause lifts scope's pause if its last failure came at or before setBy (zero: whenever).
func liftPause(scope string, setBy time.Time) {
	pauses.Lock()
	p, had := pauses.m[scope]
	if had = had && (setBy.IsZero() || !p.Set.After(setBy)); had {
		delete(pauses.m, scope)
	}
	pauses.Unlock()
	if had {
		savePauses()
		wakePaused()
	}
}

// wakePaused wakes the reviews waiting for their turn under a pause, and the runner: a pause lifted, or the budget
// changed.
func wakePaused() {
	pauses.Lock()
	close(pauses.wake)
	pauses.wake = make(chan struct{})
	pauses.Unlock()
	recoveryPoke()
}

// waitPause waits for t, a pause change, or ctx.
func waitPause(ctx context.Context, t time.Time) error {
	pauses.Lock()
	ch := pauses.wake
	pauses.Unlock()
	timer := time.NewTimer(max(time.Until(t), 0))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	case <-ch:
	}
	return nil
}

// modelPaused: the active provider is paused, until when and why.
func modelPaused() (time.Time, string) { return pausedFor("model:" + activeProvider()) }

// savePauses keeps the pauses in the database: the model's, GitHub's and OSV's.
func savePauses() {
	if pool() == nil {
		return
	}
	pauses.Lock()
	keep := maps.Clone(pauses.m)
	pauses.Unlock()
	if err := putConfig("pauses", keep); err != nil {
		log.Printf("saving pauses: %v", err)
	}
}

func loadPauses() {
	var m map[string]pause
	if !getConfig("pauses", &m) {
		return
	}
	pauses.Lock()
	for k, p := range m {
		pauses.m[k] = p
	}
	pauses.Unlock()
	var rs map[string]savedRate
	if getConfig("github_rate", &rs) {
		ghRate.Lock()
		for res, r := range rs {
			ghRate.by[res] = rateState{limit: r.Limit, remaining: r.Remaining, reset: r.Reset}
		}
		ghRate.Unlock()
	}
}

// savedRate is a GitHub resource's nearly spent limit as config "github_rate" keeps it: polling stays paused until
// its reset after a restart too.
type savedRate struct {
	Limit, Remaining int
	Reset            time.Time
}

func (s rateState) low() bool { return float64(s.remaining) < rateFloor*float64(s.limit) }

// noteRateState records a resource's limit, and saves the nearly spent ones when that changes (not on every answer).
func noteRateState(res string, s rateState) {
	ghRate.Lock()
	prev := ghRate.by[res]
	ghRate.by[res] = s
	save := s.low() != prev.low() || (s.low() && !s.reset.Equal(prev.reset))
	keep := map[string]savedRate{}
	for r, x := range ghRate.by {
		if x.low() && x.reset.After(pollClock()) {
			keep[r] = savedRate{x.limit, x.remaining, x.reset}
		}
	}
	ghRate.Unlock()
	if save && pool() != nil {
		if err := putConfig("github_rate", keep); err != nil {
			log.Printf("saving GitHub's rate limits: %v", err)
		}
	}
}

// ---- GitHub's rate limits ----
//
// prism's GitHub App's rate limit is shared by everything prism does. The polls that stand in for a webhook are the
// only part that can wait, so they give way first (pollPaused):
//   - every answer from GitHub carries X-RateLimit-Limit / -Remaining / -Reset (per resource: core for REST, graphql
//     for GraphQL), and noteRate keeps the latest per resource; a GraphQL query may also ask for rateLimit{...}
//     (noteGraphQLRate). When a resource has less than 20% of its limit left, polling pauses until it resets;
//   - a 403 or 429 with Retry-After, or one that says "secondary rate limit", pauses GitHub ("github") for
//     Retry-After, else for a backoff that doubles from a minute up to half an hour, reset by the next success.
// Work that GitHub's limit stopped (classifyErr: github_limit) is retried when that pause ends.

const rateFloor = 0.2 // polling pauses when less than this share of a resource's limit is left

type rateState struct {
	limit, remaining int
	reset            time.Time
}

var ghRate = struct {
	sync.Mutex
	by        map[string]rateState // by resource: core, graphql, search...
	loggedFor time.Time            // the pause end already logged
}{by: map[string]rateState{}}

// noteRate reads an answer's rate-limit headers, and a 403/429 that asks prism to slow down.
func noteRate(status int, h http.Header, body []byte) {
	if h == nil {
		return
	}
	if lim, err := strconv.Atoi(h.Get("X-RateLimit-Limit")); err == nil && lim > 0 {
		rem, _ := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
		reset, _ := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
		res := h.Get("X-RateLimit-Resource")
		if res == "" {
			res = "core"
		}
		noteRateState(res, rateState{limit: lim, remaining: rem, reset: time.Unix(reset, 0)})
	}
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		if status < 300 {
			pauseOK("github")
		}
		return
	}
	if s, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && s > 0 {
		setPause("github", pollClock().Add(time.Duration(s)*time.Second), "GitHub asked prism to slow down")
	} else if status == http.StatusTooManyRequests || strings.Contains(strings.ToLower(string(body)), "secondary rate limit") {
		setPause("github", time.Time{}, "GitHub asked prism to slow down")
	}
}

// noteGraphQLRate records the rateLimit object a GraphQL query asked for.
func noteGraphQLRate(limit, remaining int, resetAt string) {
	reset, err := time.Parse(time.RFC3339, resetAt)
	if limit <= 0 || err != nil {
		return
	}
	noteRateState("graphql", rateState{limit: limit, remaining: remaining, reset: reset})
}

// pollPaused: the polls should send nothing now, and until when. It logs a pause once.
func pollPaused() (bool, time.Time) {
	now := pollClock()
	until, why := pausedFor("github")
	ghRate.Lock()
	defer ghRate.Unlock()
	for res, s := range ghRate.by {
		if float64(s.remaining) < rateFloor*float64(s.limit) && now.Before(s.reset) && s.reset.After(until) {
			until, why = s.reset, res+" rate limit has "+strconv.Itoa(s.remaining)+" of "+strconv.Itoa(s.limit)+" requests left"
		}
	}
	if until.IsZero() {
		return false, time.Time{}
	}
	if !until.Equal(ghRate.loggedFor) {
		ghRate.loggedFor = until
		log.Printf("GitHub polling paused until %s: %s (webhooks and what people do in prism carry on)", until.Format(time.Kitchen), why)
	}
	return true, until
}

// ---- OSV.dev's pacing and pause (advisory_osv.go sends through it) ----

var osvGate struct {
	sync.Mutex
	next time.Time
}

// osvWait takes the next slot, or says OSV paused prism.
func osvWait(ctx context.Context) error {
	if until, _ := pausedFor("osv"); !until.IsZero() {
		return errOSVPaused
	}
	osvGate.Lock()
	now := time.Now()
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

// osvPause: OSV answered 429 or 5xx: Retry-After (at most half an hour), else the growing pause.
func osvPause(retryAfter string) {
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s > 0 {
		setPause("osv", pollClock().Add(min(time.Duration(s)*time.Second, 30*time.Minute)), "OSV.dev asked prism to slow down")
		return
	}
	setPause("osv", time.Time{}, "OSV.dev asked prism to slow down")
}

func osvOK() { pauseOK("osv") }

// ---- work records ----

// Work is one unit of background work as the work table keeps it.
type Work struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Target     string     `json:"target"`
	Title      string     `json:"title"`
	Status     string     `json:"status"` // queued | running | paused | retrying | needs_attention | done
	Attempts   int        `json:"attempts"`
	Crashes    int        `json:"crashes,omitempty"`
	NextAt     *time.Time `json:"next_at,omitempty"`
	Since      *time.Time `json:"failing_since,omitempty"`
	Class      string     `json:"class,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Message    string     `json:"message,omitempty"`
	Fix        string     `json:"fix,omitempty"`
	Detail     string     `json:"detail,omitempty"`
	Checkpoint string     `json:"checkpoint,omitempty"`
	Link       string     `json:"link,omitempty"`
	Updated    time.Time  `json:"updated_at"`
	body       []byte
}

const workCols = `id, kind, target, title, status, attempts, crashes, next_at, failing_since, class, reason, detail, checkpoint, body, updated_at`

func scanWork(r pgx.Row) (Work, error) {
	var w Work
	err := r.Scan(&w.ID, &w.Kind, &w.Target, &w.Title, &w.Status, &w.Attempts, &w.Crashes, &w.NextAt, &w.Since, &w.Class, &w.Reason, &w.Detail, &w.Checkpoint, &w.body, &w.Updated)
	w.Message, w.Fix = failText[w.Reason].msg, failText[w.Reason].fix
	w.Link = workLink(w)
	return w, err
}

func workID(kind, target string) string { return kind + ":" + target }

func getWork(id string) (Work, bool) {
	if pool() == nil {
		return Work{}, false
	}
	ctx, cancel := dbCtx()
	defer cancel()
	w, err := scanWork(pool().QueryRow(ctx, `SELECT `+workCols+` FROM work WHERE id = $1`, id))
	return w, err == nil
}

// workSet writes a work row as status (inserting it when new). body nil keeps the stored one.
func workSet(kind, target, title, status string, body any) {
	if pool() == nil {
		return
	}
	b := []byte(nil)
	if body != nil {
		b, _ = json.Marshal(body)
	}
	if err := dbExec(`INSERT INTO work (id, kind, target, title, status, body) VALUES ($1, $2, $3, $4, $5, coalesce($6::jsonb, '{}'))
		ON CONFLICT (id) DO UPDATE SET status = EXCLUDED.status, title = CASE WHEN EXCLUDED.title = '' THEN work.title ELSE EXCLUDED.title END,
		body = CASE WHEN $6::jsonb IS NULL THEN work.body ELSE EXCLUDED.body END, next_at = NULL, updated_at = now()`,
		workID(kind, target), kind, target, title, status, b); err != nil {
		log.Printf("work %s: %v", workID(kind, target), err)
	}
}

// workRunning: queued work (a retry waiting for its slot) is running now. Only a "queued" row is touched: one a person
// dismissed or the policy moved meanwhile stays as it is. A restart counts a crash only for running work.
func workRunning(kind, target string) {
	if pool() == nil {
		return
	}
	if err := dbExec(`UPDATE work SET status = 'running', updated_at = now() WHERE id = $1 AND status = 'queued'`, workID(kind, target)); err != nil {
		log.Printf("work %s: %v", workID(kind, target), err)
	}
}

// workDone: the work finished (or a person dismissed it). Only a row that exists is touched: a job that runs every
// few minutes doesn't write a row for every good run.
func workDone(kind, target string) {
	if pool() == nil {
		return
	}
	if err := dbExec(`UPDATE work SET status = 'done', attempts = 0, crashes = 0, next_at = NULL, failing_since = NULL,
		class = '', reason = '', detail = '', body = CASE WHEN kind = 'webhook' THEN '{}' ELSE body END, updated_at = now()
		WHERE id = $1 AND status <> 'done'`, workID(kind, target)); err != nil {
		log.Printf("work %s: %v", workID(kind, target), err)
	}
}

// workFailed records a failure of the work and applies the policy: the row says what happens next.
func workFailed(kind, target, title string, err error) (Work, failure) {
	f := classifyErr(err)
	now := pollClock()
	if f.Class == classLimit && f.Scope != "" && f.Scope != "budget" {
		if until, _ := pausedFor(f.Scope); f.Until.IsZero() && !until.IsZero() {
			f.Until = until // the run that hit the limit paused it already: one step, not two
		} else {
			f.Until = setPause(f.Scope, f.Until, f.msg())
		}
	}
	w := Work{ID: workID(kind, target), Kind: kind, Target: target, Title: title, Class: f.Class, Reason: f.Reason, Detail: clipRunes(f.Detail, 2000)}
	if old, ok := getWork(w.ID); ok {
		w.Attempts, w.Since, w.Crashes = old.Attempts, old.Since, old.Crashes
	}
	w.Attempts++
	if w.Since == nil || f.Class != classTransient {
		w.Since = &now
	}
	status, at := f.next(w.Attempts, *w.Since, now)
	w.Status, w.Message, w.Fix = status, f.msg(), f.fix()
	if !at.IsZero() {
		w.NextAt = &at
	}
	if pool() != nil {
		if e := dbExec(`INSERT INTO work (id, kind, target, title, status, attempts, next_at, failing_since, class, reason, detail)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			ON CONFLICT (id) DO UPDATE SET status = EXCLUDED.status, attempts = EXCLUDED.attempts, next_at = EXCLUDED.next_at,
			failing_since = EXCLUDED.failing_since, class = EXCLUDED.class, reason = EXCLUDED.reason, detail = EXCLUDED.detail,
			title = CASE WHEN EXCLUDED.title = '' THEN work.title ELSE EXCLUDED.title END, updated_at = now()`,
			w.ID, kind, target, title, w.Status, w.Attempts, w.NextAt, w.Since, f.Class, f.Reason, w.Detail); e != nil {
			log.Printf("work %s: %v", w.ID, e)
		}
	}
	return w, f
}

// failedLately: the work failed and the policy hasn't made it due again (or it waits for a person): a safety check
// that would start it anyway leaves it to the runner.
func failedLately(kind, target string) bool {
	var n int
	dbScan(`SELECT count(*) FROM work WHERE id = $1 AND status IN ('paused', 'retrying', 'needs_attention') AND (next_at IS NULL OR next_at > $2)`,
		[]any{workID(kind, target), pollClock()}, &n)
	return n > 0
}

// workLink is where a person sees the work in prism.
func workLink(w Work) string {
	switch w.Kind {
	case "review", "post", "press", "sticky":
		return "#/reviews/" + w.Target
	case "thread": // "<review> <fingerprint> <kind>"
		id, _, _ := strings.Cut(w.Target, " ")
		return "#/reviews/" + id
	case "mention": // "<owner/name>#<num> <comment id>...": the repository's page
		if repo, _, ok := strings.Cut(w.Target, "#"); ok {
			return "#/repos/" + repo
		}
	case "job":
		id, _, _ := strings.Cut(w.Target, " ")
		if id == "index-merge" { // the description refresh is part of keeping the index up to date on merge
			id = "graph-merge"
		}
		return "#/schedules?job=" + id
	case "repo", "poll": // the repository's page
		return "#/repos/" + w.Target
	case "asks": // the repository's learnings, where its open questions are listed
		if repo, _, ok := strings.Cut(w.Target, "#"); ok && !strings.HasPrefix(w.Target, "update ") && !strings.HasPrefix(w.Target, "reword ") {
			return "#/learnings/" + repo
		}
	}
	return ""
}

// ---- the runner ----

// workers retry each kind of work from its record. A retry that starts work in the background returns errLater;
// that work records its own end.
var workers = map[string]func(Work) error{
	"review":    retryReview,
	"press":     retryPress, // a person's post cut off by a stop: recorded if it landed, never posted for them
	"post":      retryPost,
	"webhook":   retryWebhook,
	"job":       retryJob,
	"decisions": retryDecisions,
	"asks":      retryAsks,
	"thread":    retryThread,
	"mention":   retryMention, // a question waiting or being answered when prism stopped (mention.go)
	"edit":      retryEdit,    // an edit of one of prism's own comments (hookevents.go)
	"hook":      retryHook,    // a person's edit whose handling, once it settled, wasn't decided (hookevents.go)
	"sticky":    retrySticky,  // the summary comment's last state (sticky.go)
	"repo":      retryRepo,    // a repository GitHub deleted, or moved to a name already listed (hook_repo.go)
	"poll":      retryPoll,    // the poll of edited and deleted comments without a webhook (hook_repo_poll.go)
	// re-checking findings after a pull request's title or description changed (hook_prdesc.go)
	"prdesc": retryPRDesc,
}

var recoveryWake = make(chan struct{}, 1)

// recoveryPoke wakes the runner: a pause lifted, the budget changed, a person pressed Retry.
func recoveryPoke() {
	select {
	case recoveryWake <- struct{}{}:
	default:
	}
}

// startRecovery runs the runner: every 15 seconds, or at once when poked.
func startRecovery() {
	go func() {
		for {
			recoveryTick(pollClock())
			select {
			case <-recoveryWake:
			case <-time.After(15 * time.Second):
			}
		}
	}()
}

// recoveryTick retries the work that is due, in order: reviews, then the outbox, then webhook deliveries, then the
// rest; oldest first in each. Work paused on the budget is due once the budget allows.
func recoveryTick(now time.Time) int {
	if pool() == nil {
		return 0
	}
	var due []Work
	err := dbRows(`SELECT `+workCols+` FROM work
		WHERE (status IN ('paused', 'retrying', 'needs_attention') AND next_at <= $1) OR (status = 'paused' AND reason = 'budget' AND $2)
		ORDER BY CASE kind WHEN 'review' THEN 0 WHEN 'press' THEN 1 WHEN 'post' THEN 2 WHEN 'webhook' THEN 3 ELSE 4 END, created_at, id`,
		[]any{now, overBudget() == ""}, func(r pgx.Rows) error {
			w, err := scanWork(r)
			due = append(due, w)
			return err
		})
	if err != nil {
		log.Printf("recovery: %v", err)
		return 0
	}
	n := 0
	for _, w := range due {
		if w.Reason == "model_limit" { // the model is still paused (a newer limit): wait for it, without spending
			if until, _ := modelPaused(); until.After(now) {
				dbExec(`UPDATE work SET next_at = $2 WHERE id = $1`, w.ID, until)
				continue
			}
		}
		if runWork(w) {
			n++
		}
	}
	return n
}

// runWork claims w and runs its retry; false when someone else claimed it first.
func runWork(w Work) bool {
	var id string
	if dbScan(`UPDATE work SET status = 'running', updated_at = now() WHERE id = $1 AND status = $2 RETURNING id`, []any{w.ID, w.Status}, &id) != nil {
		return false
	}
	f := workers[w.Kind]
	var err error
	if f == nil {
		err = fmt.Errorf("prism doesn't know how to retry %s work", w.Kind)
	} else {
		err = noPanic("retrying "+w.ID, func() error { return f(w) })
	}
	switch {
	case err == nil:
		workDone(w.Kind, w.Target)
	case errors.Is(err, errLater):
	default:
		workFailed(w.Kind, w.Target, w.Title, err)
	}
	return true
}

// retryWork is a person's Retry (or Resume now): the work is tried at once.
func retryWork(id string) error {
	w, ok := getWork(id)
	if !ok {
		return codeErr{404, "no such work"}
	}
	if w.Status == "running" || w.Status == "queued" || w.Status == "done" {
		return codeErr{409, "it isn't waiting for a retry"}
	}
	if err := dbExec(`UPDATE work SET status = 'retrying', next_at = now(), updated_at = now() WHERE id = $1`, id); err != nil {
		return err
	}
	// Resume now: the admin says the limit is gone (credits topped up), so prism's guessed pause ends here; a limit
	// still in force pauses it again at the first call
	switch w.Reason {
	case "model_limit":
		clearPause("model:" + activeProvider())
		// and the last usage reading, which would hold the resume in the queue until its old reset (pausedAtTurn):
		// the resume tries the model at once, and a limit still in force pauses it again with the provider's new time
		lastRL.Store(nil)
	case "github_limit":
		clearPause("github")
	}
	w.Status = "retrying"
	go runWork(w)
	return nil
}

// resumePause lifts scope's pause, and makes the work waiting on it due now instead of at the guessed end.
func resumePause(scope string) {
	reason := map[string]string{"github": "github_limit", "osv": "osv_limit"}[scope]
	if scopeKind(scope) == "model" {
		reason = "model_limit"
		lastRL.Store(nil) // as retryWork: the stale reading must not hold what waits on it
	}
	if reason == "" {
		return
	}
	if pool() != nil {
		if err := dbExec(`UPDATE work SET next_at = now() WHERE status = 'paused' AND reason = $1 AND next_at > now()`, reason); err != nil {
			log.Printf("resume %s: %v", scope, err)
		}
	}
	clearPause(scope)
}

// ---- reviews ----

// Recovery is a review's own state while it is paused, retried or needs a person: what the review page and the
// list show, and (without the details) what GitHub reads.
type Recovery struct {
	State    string `json:"state"` // paused | retrying | needs_attention
	Reason   string `json:"reason"`
	Message  string `json:"message"`
	Fix      string `json:"fix,omitempty"`
	Until    string `json:"until,omitempty"` // when prism continues, RFC 3339
	Attempts int    `json:"attempts,omitempty"`
	Done     string `json:"done,omitempty"` // what is kept for the resume
}

func reviewTitle(r *Review) string {
	t := fmt.Sprintf("%s/%s#%d", r.PR.Owner, r.PR.Repo, r.PR.Number)
	if r.PR.Title != "" {
		t += " " + r.PR.Title
	}
	return t
}

// reviewQueued: a review was created and waits for its turn. A resume carries on the failures of the review it
// continues (their attempts and crashes count on), and that review's work is done.
func reviewQueued(r *Review) {
	r.mu.Lock()
	id, title, replay, base := r.ID, reviewTitle(r), r.Replay, r.base
	r.mu.Unlock()
	if replay || pool() == nil {
		return
	}
	if base != nil {
		dbExec(`INSERT INTO work (id, kind, target, title, status, attempts, crashes, failing_since)
			SELECT $1, 'review', $2, $3, 'queued', attempts, crashes, failing_since FROM work WHERE id = $4 AND status <> 'done'
			ON CONFLICT (id) DO NOTHING`, workID("review", id), id, title, workID("review", base.ID))
		workDone("review", base.ID)
	}
	workSet("review", id, title, "queued", nil)
}

// reviewStarted: its turn came.
func reviewStarted(r *Review) {
	r.mu.Lock()
	id, title, replay := r.ID, reviewTitle(r), r.Replay
	r.mu.Unlock()
	if !replay {
		workSet("review", id, title, "running", nil)
	}
}

// reviewEnded records how a review ended, before its end hooks run (the sticky comment reads r.Recovery): done, or
// failed and what happens next. A review a person or a newer push stopped, or one with nothing to review, simply
// ended.
func reviewEnded(r *Review, err error, stopped bool) {
	r.mu.Lock()
	id, title, replay := r.ID, reviewTitle(r), r.Replay
	r.Recovery = nil
	r.mu.Unlock()
	if replay {
		return
	}
	if err == nil || stopped || classifyErr(err).quiet() {
		workDone("review", id)
		return
	}
	w, f := workFailed("review", id, title, err)
	rc := &Recovery{State: w.Status, Reason: f.Reason, Message: f.msg(), Fix: f.fix(), Attempts: w.Attempts}
	if w.NextAt != nil {
		rc.Until = w.NextAt.UTC().Format(time.RFC3339)
	}
	if n := doneShardCount(r); n > 0 { // how much is done and how much is left
		total := max(n, len(loadShards(r).Shards))
		rc.Done = fmt.Sprintf("%d of %d %s of the review pass kept; the resume runs only the %d left", n, total, plural(total, "part", "parts"), total-n)
		if n == total {
			rc.Done = fmt.Sprintf("All %d %s of the review pass kept; the resume continues after it", total, plural(total, "part", "parts"))
		}
	}
	if kept, left := verifierProgress(r); left > 0 { // the limit hit the verifiers: what they finished is kept too
		v := fmt.Sprintf("%d of %d verifier %s kept; the resume verifies only the %d left", kept, kept+left, plural(kept+left, "check", "checks"), left)
		rc.Done = strings.TrimPrefix(rc.Done+"; "+v, "; ")
	}
	r.mu.Lock()
	r.Recovery = rc
	r.mu.Unlock()
	if !strings.HasPrefix(err.Error(), notStartedPrefix) {
		log.Printf("review %s: %s (%s): next %s", id, f.msg(), f.Detail, w.Status)
	}
}

// verifierProgress: of the findings a usage limit or the budget stopped the verifiers on, how many have a verdict kept
// (verdicts.json, which the resume reads) and how many are left to verify.
func verifierProgress(r *Review) (kept, left int) {
	var verdicts map[string][]Verdict
	json.Unmarshal(r.artifact("verdicts.json"), &verdicts)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.Findings {
		if unverifiedForLimit(f) {
			left++
		} else if _, ok := lookupVerdict(verdicts, f); ok {
			kept++
		}
	}
	return kept, left
}

// publicRecovery is what GitHub may read of a paused or retried review: no amounts, no internals.
func publicRecovery(rc *Recovery) string {
	if rc == nil || rc.State == "needs_attention" {
		return ""
	}
	at := ""
	if t, err := time.Parse(time.RFC3339, rc.Until); err == nil {
		at = " at " + t.UTC().Format("15:04 UTC")
	}
	switch rc.Reason {
	case "model_limit":
		return "Paused: the model's usage limit is reached; prism continues automatically" + at + "."
	case "github_limit":
		return "Paused: GitHub's rate limit is reached; prism continues automatically" + at + "."
	case "budget":
		return "Paused: prism's model budget for this month is used up; it continues when an admin raises it."
	}
	return "Interrupted by a temporary problem; prism tries again automatically" + at + "."
}

// retryReview continues a paused or failed review from its checkpoint, in a new review that runs only what it didn't
// finish (resumeReview). A newer review of the pull request, or a closed pull request, ends it instead.
func retryReview(w Work) error {
	rv, err := getReviewErr(w.Target)
	if err != nil { // couldn't read it: a transient failure, retried, never taken for "gone"
		return err
	}
	if rv == nil {
		return nil
	}
	rv.mu.Lock()
	if rv.Status == "running" && rv.cancel == nil { // "running" in the database, but nothing in this process runs it: a
		// stop cut it off and the start couldn't read it then (recoverReviews)
		rv.Status, rv.Error = "error", "interrupted: the app stopped during this review"
		rv.mu.Unlock()
		rv.save()
		rv.persistArtifacts()
		rv.mu.Lock()
	}
	status, by, owner, name, num, trig := rv.Status, rv.ResumedBy, rv.PR.Owner, rv.PR.Repo, rv.PR.Number, rv.Trigger
	rv.mu.Unlock()
	if status != "error" || by != "" {
		return nil
	}
	settle := func(msg string) error {
		rv.mu.Lock()
		rv.Recovery = nil
		rv.mu.Unlock()
		rv.emit(Event{Message: msg})
		rv.save()
		return nil
	}
	if revs := reviewsOfPR(owner, name, num); len(revs) > 0 && revs[len(revs)-1].ID != rv.ID {
		return settle("Not continued: a newer review of this pull request took over")
	}
	var t *Trigger
	if trig != nil {
		c := *trig
		t = &c
	}
	nr, err := resumeLaunch(rv, t)
	if err != nil {
		if classifyErr(err).Reason == "closed" {
			return settle("Not continued: the pull request is closed")
		}
		return err
	}
	settle("Continued in review " + nr.ID)
	return nil
}

// recoverReadWait is the wait between tries of recoverReviews' list (a variable so tests don't wait).
var recoverReadWait = 2 * time.Second

// recoverReviews runs at start: a review that was running when prism stopped ended there, and is resumed in a new
// review that runs only what it didn't finish; one that finished but whose post was cut off is reconciled by the
// outbox; any other finished, unposted one waits for a person (prism doesn't post an old review by itself).
func recoverReviews() {
	var ids []string
	var err error
	for try := range 3 { // never a partial list: a failure part-way reads them all again
		if try > 0 {
			time.Sleep(time.Duration(try) * recoverReadWait)
		}
		ids = nil
		err = dbRows(`SELECT id FROM reviews WHERE status = 'running'
		OR (status = 'done' AND NOT submitted AND NOT coalesce((doc->>'manual')::boolean, false) AND coalesce(doc->>'post_error', '') = '')
		ORDER BY created_at, id`, // the queue keeps its order
			nil, func(r pgx.Rows) error {
				var id string
				err := r.Scan(&id)
				ids = append(ids, id)
				return err
			})
		if err == nil {
			break
		}
	}
	if err != nil { // the reviews left running are resumed by the next start; say so loudly
		log.Printf("ERROR recovering reviews: couldn't list them (%v): reviews cut off by the last stop stay as they are until prism restarts", err)
		return
	}
	var cut []string
	for _, id := range ids {
		r, err := getReviewErr(id)
		if err != nil { // couldn't read it, never taken for "gone": retried by the runner (retryReview), shown in Problems
			log.Printf("recovering review %s: %v", id, err)
			workFailed("review", id, "Recover review "+id, err)
			continue
		}
		if r == nil {
			continue
		}
		outbox, held := false, false
		if w, ok := getWork(workID("post", id)); ok && w.Status != "done" {
			outbox = true
		}
		r.mu.Lock()
		switch {
		case r.Status == "running":
			r.Status, r.Error = "error", "interrupted: the app stopped during this review"
			cut = append(cut, id)
		case r.Replay:
			r.Submitted = &Submitted{At: r.CreatedAt, Auto: true, None: replayNote}
		case outbox: // its post was under way: the outbox finishes it (recoverWork)
		default:
			r.Manual, r.Deferred = true, false
			held = true
		}
		r.mu.Unlock()
		r.save()
		if held { // the stop came before autoPost: its summary comment still says "Reviewing"
			if w, ok := getWork(workID("sticky", id)); !ok || w.Status == "done" {
				stickyDue(r)
			}
		}
		// what a cut-off review left in its scratch folder (a checkpoint whose database write the stop cut short)
		// goes to the database now: the resume reads it from there, and a lost disk later costs nothing
		r.persistArtifacts()
	}
	resumeInterrupted(cut) // what they finished is kept: each continues in a new review (rereview.go)
}

// resumeInterrupted resumes reviews a restart cut off: each the newest of its PR. One cut off at work is resumed once:
// a resume that is itself cut off needs a person (a crash loop), so a review that takes prism down can't do it
// forever. One still waiting in the queue goes back to it after every restart. Over the budget, they pause until it
// allows (recoveryTick).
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
		if owner == "" || num == 0 || replay {
			continue
		}
		revs, err := reviewsOfPRErr(owner, name, num)
		if err != nil { // couldn't read: retried (retryReview resumes it), never taken for "a newer review took over"
			reviewEnded(rv, err, false)
			rv.save()
			continue
		}
		if len(revs) == 0 || revs[len(revs)-1].ID != id {
			workDone("review", id)
			continue // a newer review of the PR took over
		}
		if auto && started {
			reviewEnded(rv, pauseErr{reason: "crash_loop", why: "interrupted twice: the app stopped during this review and during its resume"}, false)
			rv.emit(Event{Message: "Not resumed after the restart: prism stopped twice while it ran. Retry it from Problems."})
			rv.save()
			continue
		}
		if why := overBudget(); why != "" {
			reviewEnded(rv, pauseErr{reason: "budget", scope: "budget", why: notStartedPrefix + why}, false)
			rv.emit(Event{Message: "Paused after the restart: " + why})
			rv.save()
			continue
		}
		var t *Trigger
		if trig != nil {
			c := *trig
			t = &c
		}
		nr, err := resumeLaunch(rv, t)
		if err != nil {
			reviewEnded(rv, err, false)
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

// ---- the outbox: prism's posts on GitHub ----

const reviewMarkerPrefix = "<!-- prism:review:"

// reviewMarker is put in every review prism posts: a retry or a restart finds it on the pull request (prismMarkers)
// and doesn't post the review again.
func reviewMarker(id string) string { return reviewMarkerPrefix + id + " -->" }

// sameMarker is put in a "Same change suggested" comment (samechange.go), alone on its line before the summary
// marker: a Post pressed again after GitHub's answer was lost finds it (prismMarkers, under "same:<fp>") instead of
// posting the suggestion twice. Text prism posts has its markers broken (safeText), so no one else can write it.
func sameMarker(fp string) string { return "<!-- prism:summary same=" + fp + " -->" }

var sameIDMarker = regexp.MustCompile(`(?m)^<!-- prism:summary same=([0-9a-f]{12}) -->[ \t]*\r?$`)

// commentLanded: the pull request already carries prism's comment key (as prismMarkers names it: "same:<fp>"), and
// its address. Every post that GitHub may have taken without saying so asks this first, and again after a failure.
func commentLanded(pr PRInfo, key string) (string, bool, error) {
	_, said, err := postedOnPR(pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return "", false, err
	}
	url, ok := said[key]
	return url, ok, nil
}

// postIntent is what prism is about to post, recorded before it calls GitHub.
type postIntent struct {
	Head     string   `json:"head"`
	Findings []string `json:"findings"` // fingerprints of the inline comments
	Summary  bool     `json:"summary"`
}

// postBegin records the intent to post r.
func postBegin(r *Review, in postIntent) {
	r.mu.Lock()
	id, title := r.ID, reviewTitle(r)
	r.mu.Unlock()
	workSet("post", id, title, "running", in)
}

// pressIntent is what a person's press ("press" work: Post review, Post comment) is about to post, recorded before
// it calls GitHub: Bodies by finding id, as they pressed it. More: a post after the review was posted (postMore).
type pressIntent struct {
	Event  string            `json:"event,omitempty"`
	Bodies map[string]string `json:"bodies"`
	More   bool              `json:"more,omitempty"`
}

func pressBegin(r *Review, in pressIntent) {
	r.mu.Lock()
	id, title := r.ID, reviewTitle(r)
	r.mu.Unlock()
	workSet("press", id, title, "running", in)
}

// pressInDoubt: a post of r, a person's or prism's, was cut off or failed in a way that may have left it on the pull
// request, and nobody has looked there since.
func pressInDoubt(r *Review) bool {
	r.mu.Lock()
	doubt := postInDoubt(r)
	r.mu.Unlock()
	w, ok := getWork(workID("press", r.ID))
	return doubt || (ok && w.Status != "done")
}

// retryPress ends a person's press that a stop cut off: what landed on the pull request is recorded as posted, as they
// posted it. What didn't is theirs to press again: prism never posts it for them.
func retryPress(w Work) error {
	var in pressIntent
	if err := json.Unmarshal(w.body, &in); err != nil {
		return fmt.Errorf("the kept post can't be read: %w", err)
	}
	r, err := getReviewErr(w.Target)
	if err != nil || r == nil {
		return err
	}
	r.mu.Lock()
	owner, name, num := r.PR.Owner, r.PR.Repo, r.PR.Number
	r.mu.Unlock()
	defer lockPRPosts(owner, name, num)()
	r.mu.Lock()
	posted := r.Submitted != nil
	for _, f := range r.Findings {
		if postedOutcome(f.Outcome) { // recorded before the stop
			delete(in.Bodies, f.ID)
		}
	}
	r.mu.Unlock()
	if posted != in.More || (in.More && len(in.Bodies) == 0) {
		return nil
	}
	on, said, err := postedOnPR(owner, name, num)
	if err != nil {
		return err
	}
	if in.More {
		moreLanded(r, in.Bodies, on, said)
	} else {
		postLanded(r, on, said, in.Event, in.Bodies, false)
	}
	return nil
}

// postLanded: the pull request already carries this review (a post whose answer, or whose record, was lost). It is
// recorded as posted instead of being posted again: its findings on the pull request (on, by fingerprint) are labelled
// posted, so the watcher follows their threads; a "nothing new" note settles it as one, so the next push edits it.
// auto: prism's own post (autoPost's candidates, its own text). A person's second press (submitReview) is recorded as
// theirs: their event, and the findings on the pull request (with the text they pressed Post with, where it has it).
func postLanded(r *Review, on map[string]bool, said map[string]string, event string, bodies map[string]string, auto bool) bool {
	url, ok := said["review:"+r.ID]
	if !ok {
		return false
	}
	_, none := said["none:"+r.ID]
	if auto {
		event = "COMMENT"
	}
	r.mu.Lock()
	if r.Submitted == nil {
		r.Submitted = &Submitted{URL: url, At: time.Now().Format(time.RFC3339), Event: event, Auto: auto}
		if auto && none {
			r.Submitted.Event, r.Submitted.None = "", "nothing new to post; prism said so on the pull request"
		}
	}
	if auto {
		bodies = map[string]string{}
		for _, f := range r.Findings {
			if f.Selected && f.Status == "verified" && f.InDiff && on[f.Fingerprint] && !postedOutcome(f.Outcome) { // autoPost's candidates
				bodies[f.ID] = f.Comment
			}
		}
	} else {
		// what landed, not what is ticked now: the person may have changed their ticks since the press GitHub took. A
		// line comment counts by its marker on the pull request; a finding outside the diff (in the summary, with no
		// marker) can't be told, so it keeps its press.
		landed := map[string]string{}
		for _, f := range r.Findings {
			body, ticked := bodies[f.ID]
			switch {
			case f.InDiff && on[f.Fingerprint] && ticked:
				landed[f.ID] = body
			case f.InDiff && on[f.Fingerprint] && !postedOutcome(f.Outcome) && !slices.Contains([]string{"refuted", "skipped", "pending", "withdrawn"}, f.Status):
				landed[f.ID] = f.Comment // ticked at that press, unticked since (a gated copy is another review's comment)
			case !f.InDiff && ticked:
				landed[f.ID] = body
			}
		}
		bodies = landed
	}
	r.PostError, r.Recovery, r.Deferred = "", nil, false
	r.mu.Unlock()
	if len(bodies) > 0 || !auto { // a person's post labels what they left unticked too (skipped)
		recordSubmit(r, event, bodies, auto)
	}
	r.save()
	workDone("post", r.ID)
	workDone("press", r.ID) // a person's press a stop cut off: this is what became of it
	r.emit(Event{Message: "Already on the pull request: a post prism made before was found there"})
	return true
}

// lostOwnPosts keeps in cands (finding id -> text: findings of r whose comment prism finds on the pull request) only
// those no other review of the PR posted: r's own earlier "Post comment" put them there and its answer was lost
// (postMore's review has no marker of its own to find). They are recorded as posted, not just left out.
func lostOwnPosts(r *Review, cands map[string]string) {
	if len(cands) == 0 {
		return
	}
	r.mu.Lock()
	owner, name, num, fps := r.PR.Owner, r.PR.Repo, r.PR.Number, map[string]string{}
	for _, f := range r.Findings {
		if _, ok := cands[f.ID]; ok {
			fps[f.Fingerprint] = f.ID
		}
	}
	r.mu.Unlock()
	others, err := reviewsOfPRErr(owner, name, num)
	if err != nil { // can't tell whose comment it is: claim none (they are only marked on the PR), never a second "posted"
		log.Printf("reviews of %s/%s#%d: %v", owner, name, num, err)
		clear(cands)
		return
	}
	for _, o := range others {
		if o.ID == r.ID {
			continue
		}
		o.mu.Lock()
		for _, f := range o.Findings {
			if id, ok := fps[f.Fingerprint]; ok && postedOutcome(f.Outcome) {
				delete(cands, id)
			}
		}
		o.mu.Unlock()
	}
}

// postEnded records the post's end. A limit or a transient failure is retried by the outbox (no person needed:
// returned true); a permanent one goes to a person, as before.
func postEnded(r *Review, err error) (retried bool) {
	r.mu.Lock()
	id, title := r.ID, reviewTitle(r)
	r.mu.Unlock()
	if err == nil {
		r.mu.Lock()
		r.Recovery = nil // a retried or crashed post that ended: nothing left to show
		r.mu.Unlock()
		workDone("post", id)
		return false
	}
	w, f := workFailed("post", id, title, err)
	rc := &Recovery{State: w.Status, Reason: f.Reason, Message: f.msg(), Fix: f.fix(), Attempts: w.Attempts}
	if w.NextAt != nil {
		rc.Until = w.NextAt.UTC().Format(time.RFC3339)
	}
	retried = f.Class != classPermanent
	r.mu.Lock()
	if retried {
		r.Recovery = rc
	} else {
		r.Recovery = nil
	}
	r.mu.Unlock()
	return retried
}

// postInDoubt: the review's post failed in a way the outbox retries, so it may be on the pull request already (GitHub
// took it, then answered 502). Until the retry reads the markers, a change to what it posts would be wrong either
// way. The caller holds r.mu.
func postInDoubt(r *Review) bool {
	return r.Status == "done" && r.Submitted == nil && r.Recovery != nil
}

// retryPost posts a finished review again through autoPost, which reads the pull request's markers first.
func retryPost(w Work) error {
	r, err := getReviewErr(w.Target)
	if err != nil { // couldn't read it: retried, the post never abandoned
		return err
	}
	if r != nil {
		r.mu.Lock()
		posted := r.Submitted != nil
		r.mu.Unlock()
		if !posted {
			landed, err := recordLanded(r)
			if err != nil && postEnded(r, err) { // couldn't read the pull request: later, as autoPost
				r.save()
				return errLater
			}
			if !landed {
				autoPost(r)
			}
		}
	}
	// autoPost recorded its end; one that decided not to post leaves nothing to do
	dbExec(`UPDATE work SET status = 'done', updated_at = now() WHERE id = $1 AND status = 'running'`, w.ID)
	return errLater
}

// recordLanded records r as posted when the pull request carries it already. A retry asks before autoPost, which may
// decide not to post it any more (a newer review of the pull request, posting held since) without looking there.
func recordLanded(r *Review) (bool, error) {
	r.mu.Lock()
	owner, name, num := r.PR.Owner, r.PR.Repo, r.PR.Number
	r.mu.Unlock()
	landed, err := func() (bool, error) {
		defer lockPRPosts(owner, name, num)()
		r.mu.Lock()
		posted := r.Submitted != nil
		r.mu.Unlock()
		if posted { // by a person, while this waited for the lock
			return false, nil
		}
		on, said, err := postedOnPR(owner, name, num)
		return err == nil && postLanded(r, on, said, "", nil, true), err
	}()
	if landed { // as autoPost ends: the older reviews that waited for it, then the summary comment
		for _, w := range otherReviews(r).waiting {
			settle(w, "a newer review of this pull request posts instead", "")
		}
		stickyDone(r)
	}
	return landed, err
}

// ---- webhooks ----

// deliveryArrived stores a signed webhook delivery before it is processed; false when the delivery id was seen
// before (GitHub's redelivery), so it is ignored. Without a database, memory decides.
func deliveryArrived(id, event string, body []byte) bool {
	if id == "" {
		return true
	}
	if pool() == nil {
		return firstTime("gh:" + id)
	}
	if _, ok := seen.get("gh:" + id); ok {
		return false
	}
	b, _ := json.Marshal(map[string]string{"event": event, "payload": string(body)})
	var got string
	err := dbScan(`INSERT INTO work (id, kind, target, title, status, body) VALUES ($1, 'webhook', $2, $3, 'running', $4)
		ON CONFLICT (id) DO NOTHING RETURNING id`, []any{workID("webhook", id), id, "GitHub " + event + " delivery", b}, &got)
	if noRows(err) {
		return false
	}
	if err != nil { // processed all the same: only a crash in the middle would lose it
		log.Printf("storing webhook delivery %s: %v", id, err)
	}
	firstTime("gh:" + id)
	return true
}

// deliveryDone: the delivery was processed. A failure to process it is retried like any other work.
func deliveryDone(id string, code int, msg string) {
	if id == "" {
		return
	}
	if code >= 500 {
		err := error(errors.New(msg))
		if classifyErr(err).Reason == "failed" { // its words name no kind: a handler's 5xx asks for a retry, like a server's
			err = &APIError{Status: code, Msg: msg}
		}
		workFailed("webhook", id, "", err)
		return
	}
	workDone("webhook", id)
}

// retryWebhook processes a stored delivery again.
func retryWebhook(w Work) error {
	var d struct{ Event, Payload string }
	if err := json.Unmarshal(w.body, &d); err != nil || d.Event == "" {
		return nil // nothing kept to process
	}
	code, msg := processDelivery(getSettings(), d.Event, []byte(d.Payload))
	log.Printf("github webhook %s (stored delivery %s, processed again): %s", d.Event, w.Target, msg)
	if code >= 500 {
		return errors.New(msg)
	}
	return nil
}

// ---- deliveries that never reached prism ----

// GitHub doesn't redeliver a webhook delivery that failed (prism restarting, down, unreachable), and while a webhook
// counts as live the polls don't read new comments or heads. So the app's own delivery log (GET /app/hook/deliveries,
// newest first) is read once after start and then with each safety sweep, back to the last read (at most the 3 days
// GitHub can redeliver), and each delivery that never succeeded and that prism never stored is asked for again
// (POST .../attempts). It arrives with its own GUID, so deliveryArrived still takes it once.

// redeliveryWindow: GitHub redelivers only what it delivered in the last 3 days.
const redeliveryWindow = 3 * 24 * time.Hour

// deliveryRecovery is when this process last read the delivery log.
var deliveryRecovery struct {
	sync.Mutex
	at time.Time
}

// recoverDeliveriesDue reads the delivery log when it is due: once after start, then every sweepEvery.
func recoverDeliveriesDue() {
	now := pollClock()
	deliveryRecovery.Lock()
	due := deliveryRecovery.at.IsZero() || now.Sub(deliveryRecovery.at) >= sweepEvery
	if due {
		deliveryRecovery.at = now
	}
	deliveryRecovery.Unlock()
	if !due {
		return
	}
	if n, err := recoverDeliveries(); err != nil {
		log.Printf("missed webhook deliveries: %v", err)
	} else if n > 0 {
		log.Printf("asked GitHub to redeliver %d webhook %s prism never got", n, plural(n, "delivery", "deliveries"))
	}
}

// recoverDeliveries asks GitHub to redeliver what failed and never reached prism, and says how many it asked for.
// Without a live webhook it does nothing: every delivery fails then, and the polls cover the repositories.
func recoverDeliveries() (int, error) {
	a := getSettings().GitHubApp
	if !a.ready() || pool() == nil {
		return 0, nil
	}
	live := false
	for _, at := range webhookTimes() {
		live = live || liveAt(at, pollClock())
	}
	if !live {
		return 0, nil
	}
	now := appNow()
	since := now.Add(-redeliveryWindow)
	var last time.Time
	if getConfig("hook_recovered_at", &last) && last.Add(-time.Hour).After(since) {
		since = last.Add(-time.Hour) // an hour of overlap: a delivery still being retried at the last read
	}
	type delivery struct {
		ID          int64     `json:"id"`
		GUID        string    `json:"guid"`
		DeliveredAt time.Time `json:"delivered_at"`
		StatusCode  int       `json:"status_code"`
	}
	ok, newest := map[string]bool{}, map[string]int64{} // by GUID: one attempt succeeded; the newest attempt
	var guids []string
	for path := "app/hook/deliveries?per_page=100"; path != ""; {
		jwt, err := appJWT(a)
		if err != nil {
			return 0, err
		}
		status, hdr, data, err := (&GH{token: jwt}).roundTrip("GET", path, nil, nil)
		if err != nil {
			return 0, err
		}
		if status >= 300 {
			return 0, apiError(status, data)
		}
		var page []delivery
		if err := json.Unmarshal(data, &page); err != nil {
			return 0, fmt.Errorf("reading GitHub's delivery log: %w", err)
		}
		older := len(page) == 0
		for _, d := range page {
			if d.DeliveredAt.Before(since) {
				older = true
				continue
			}
			if d.GUID == "" {
				continue
			}
			if d.StatusCode >= 200 && d.StatusCode < 300 {
				ok[d.GUID] = true
			}
			if _, had := newest[d.GUID]; !had {
				newest[d.GUID] = d.ID
				guids = append(guids, d.GUID)
			}
		}
		path = ""
		if !older {
			path = nextPagePath(hdr.Get("Link"))
		}
	}
	var ids []string
	for _, g := range guids {
		if !ok[g] {
			ids = append(ids, workID("webhook", g))
		}
	}
	stored := map[string]bool{} // it reached prism: a failure to handle it is retried from the work table
	if len(ids) > 0 {
		if err := dbRows(`SELECT target FROM work WHERE id = ANY($1)`, []any{ids}, func(r pgx.Rows) error {
			var g string
			if err := r.Scan(&g); err != nil {
				return err
			}
			stored[g] = true
			return nil
		}); err != nil {
			return 0, err
		}
	}
	n := 0
	for _, g := range guids {
		if ok[g] || stored[g] {
			continue
		}
		if err := appAPI("POST", fmt.Sprintf("app/hook/deliveries/%d/attempts", newest[g]), nil, nil); err != nil {
			log.Printf("redelivering webhook delivery %s: %v", g, err)
			continue
		}
		n++
	}
	if err := putConfig("hook_recovered_at", now); err != nil {
		return n, err
	}
	return n, nil
}

// nextPagePath is the path of a Link header's rel="next" page, relative to the API ("" when there is none).
func nextPagePath(link string) string {
	for _, part := range strings.Split(link, ",") {
		u, rel, found := strings.Cut(part, ";")
		if !found || !strings.Contains(rel, `rel="next"`) {
			continue
		}
		u = strings.Trim(strings.TrimSpace(u), "<>")
		if i := strings.Index(u, "://"); i >= 0 {
			if j := strings.Index(u[i+3:], "/"); j >= 0 {
				return u[i+3+j+1:]
			}
		}
		return strings.TrimPrefix(u, "/")
	}
	return ""
}

// ---- background jobs (scheduler.go) ----

// jobEnded records a job's run: a failure is retried by the policy; a success ends earlier failures. target names
// what an event run worked on ("example/api", "example/api#7").
func jobEnded(job, target string, err error) {
	t := job
	if target != "" {
		t += " " + target
	}
	var sk skipErr
	switch {
	case err == nil:
		workDone("job", t)
	case errors.As(err, &sk):
		// a retry that didn't run (a pause, the budget, GitHub off): it waits again, not "running" with nobody to end it
		dbExec(`UPDATE work SET status = 'retrying', next_at = $2, updated_at = now() WHERE id = $1 AND status IN ('running', 'queued')`,
			workID("job", t), pollClock().Add(pausedRecheck))
	default:
		workFailed("job", t, jobTitle(job, target), err)
	}
}

func jobTitle(job, target string) string {
	if job == "dream" && target != "" { // one dreaming step (dream_passes.go)
		return dreamWorkTitle(target)
	}
	if job == "index-merge" {
		return "Index refresh on merge: " + target
	}
	t := job
	if j := sched.by[job]; j != nil {
		t = j.Title
	}
	if target != "" {
		t += ": " + target
	}
	return t
}

// eventRetries run an event job again for what it worked on.
var eventRetries = map[string]func(target string){
	"graph-merge": func(t string) {
		if o, n, ok := strings.Cut(t, "/"); ok {
			graphOnMerge(o, n, "retry after a failure")
		}
	},
	"advisory-merge": func(t string) {
		if o, n, ok := strings.Cut(t, "/"); ok {
			startAdvisoryScan(o, n, "retry after a failure", false, "advisory-merge")
		}
	},
	"learn-merged": func(t string) {
		repo, num, _ := strings.Cut(t, "#")
		o, n, _ := strings.Cut(repo, "/")
		k, _ := strconv.Atoi(num)
		var base string
		dbScan(`SELECT base_ref FROM pull_requests WHERE repo = $1 AND number = $2`, []any{repoKey(o, n), k}, &base)
		learnMergedRun(repo, o, n, k, base)
		// a merge with nothing left to read records no run: nothing more to retry
		dbExec(`UPDATE work SET status = 'done', attempts = 0, updated_at = now() WHERE id = $1 AND status IN ('running', 'queued')`, workID("job", "learn-merged "+t))
	},
	"index-merge": func(t string) { // the description refresh on merge failed (graph_merge.go): run it again
		if o, n, ok := strings.Cut(t, "/"); ok {
			indexOnMerge(o, n, "retry after a failure")
		}
	},
}

// retryJob runs a failed job again: a scheduled or interval job now, an event job for what it worked on.
func retryJob(w Work) error {
	job, target, _ := strings.Cut(w.Target, " ")
	if target == "" {
		if err := sched.runNow(job, "retry after a failure"); err != nil {
			var ce codeErr
			if errors.As(err, &ce) && ce.code == 409 {
				return errLater // running now: that run records its end
			}
			return err
		}
		return errLater
	}
	f := eventRetries[job]
	if f == nil {
		return nil
	}
	// in the background, as a scheduled job's Run now: learning from a merge waits for its slot, checks out and runs
	// the model for minutes, and the posts, deliveries and resumes that come due meanwhile mustn't wait behind it.
	// The run records its own end (jobEnded). "queued" until it starts (sched.begin, or learn-merged's slot): a
	// restart while it only waited counts no crash.
	workSet("job", w.Target, "", "queued", nil)
	go noPanic("retrying "+w.ID, func() error { f(target); return nil })
	return errLater
}

// workEnded records how work prism does by itself ended: done, or failed for the policy to retry or show.
func workEnded(kind, target, title string, err error) {
	if err == nil {
		workDone(kind, target)
		return
	}
	log.Printf("%s %s: %v", kind, target, err)
	workFailed(kind, target, title, err)
}

// ---- conversations: prism's replies in its comments' threads (reply.go) ----

func threadTarget(j threadJob) string { return j.Review + " " + j.FP + " " + j.Kind }

// threadEnded records how a conversation job ended: a failure is retried by the policy, and one that keeps failing
// shows in Problems instead of being dropped.
func threadEnded(j threadJob, err error) {
	workEnded("thread", threadTarget(j), threadTitle(j), err)
}

func threadTitle(j threadJob) string {
	return fmt.Sprintf("Conversation on %s/%s#%d", j.Owner, j.Name, j.Num)
}

// threadDue: the job hasn't failed lately, or the policy made it due again. A watch pass every few minutes would
// otherwise run a failing job again at once.
func threadDue(j threadJob) bool { return !failedLately("thread", threadTarget(j)) }

// threadHeld is what holds conversation jobs back now (the budget, a paused model) as the failure that makes them
// wait: nil when they can run.
func threadHeld() error {
	if why := overBudget(); why != "" {
		return pauseErr{reason: "budget", scope: "budget", why: why}
	}
	if until, why := modelPaused(); !until.IsZero() {
		return pauseErr{reason: "model_limit", why: why, until: pausedRetryAt(until)}
	}
	return nil
}

// retryThread queues a conversation job again from its record; the job reads the thread as GitHub has it now and
// records its own end.
func retryThread(w Work) error {
	id, rest, _ := strings.Cut(w.Target, " ")
	fp, kind, _ := strings.Cut(rest, " ")
	rv, err := getReviewErr(id)
	if err != nil {
		return err
	}
	if rv == nil {
		return nil
	}
	rv.mu.Lock()
	pr := rv.PR
	rv.mu.Unlock()
	queueThread(threadJob{Me: prismLogin(), Review: id, FP: fp, Kind: kind, Owner: pr.Owner, Name: pr.Repo, Num: pr.Number, Head: pr.HeadSHA})
	return errLater // the row is "queued" until its worker runs it, which records the end
}

// ---- lesson questions ----

// retryAsks posts a pull request's lesson questions again ("owner/name#n"), or a corrected lesson ("update <id>")
// (askgh.go). They find what an earlier attempt posted by its marker.
func retryAsks(w Work) error {
	if id, ok := strings.CutPrefix(w.Target, "update "); ok {
		n, _ := strconv.ParseInt(id, 10, 64)
		return postUpdateErr(n)
	}
	if id, ok := strings.CutPrefix(w.Target, "reword "); ok {
		n, _ := strconv.ParseInt(id, 10, 64)
		return postRewordErr(n)
	}
	repo, num, _ := strings.Cut(w.Target, "#")
	o, n, _ := strings.Cut(repo, "/")
	k, _ := strconv.Atoi(num)
	return postAsksErr(o, n, k)
}

// ---- decisions ----

// keptDecisions is the body of decisions work: a batch whose write failed.
type keptDecisions struct {
	Repo      string     `json:"repo"`
	Decisions []Decision `json:"decisions"`
}

// keepDecisionsFirst is the first wait before a batch the database refused is offered to it again as work.
var keepDecisionsFirst = time.Second

// recordDecisions writes decisions taken after something already happened (a review posted on GitHub, a bypass, a
// withdraw), so the step can't simply be tried again: that would post or reply twice. A failed write, usually the
// database dropping for a moment, isn't lost: the batch becomes decisions work, which the runner writes
// (retryDecisions). While the database refuses even that row, the batch waits in memory and is offered again.
func recordDecisions(repo string, ds ...Decision) {
	err := appendDecisions(repo, ds...)
	if err == nil {
		return
	}
	f := classifyErr(err)
	target := strings.ToLower(repo) + " " + strconv.FormatInt(time.Now().UnixNano(), 36)
	title := fmt.Sprintf("Saving what was decided on %d %s in %s", len(ds), plural(len(ds), "finding", "findings"), repo)
	body, _ := json.Marshal(keptDecisions{Repo: repo, Decisions: ds})
	keep := func() error {
		return dbExec(`INSERT INTO work (id, kind, target, title, status, attempts, next_at, failing_since, class, reason, detail, body)
			VALUES ($1, 'decisions', $2, $3, 'retrying', 1, now(), now(), $4, $5, $6, $7) ON CONFLICT (id) DO NOTHING`,
			workID("decisions", target), target, title, f.Class, f.Reason, clipRunes(f.Detail, 2000), body)
	}
	log.Printf("decisions of %s: %v (kept: prism writes them again)", repo, err)
	if keep() == nil {
		recoveryPoke()
		return
	}
	go func() {
		for attempt := 0; pool() != nil; attempt++ {
			time.Sleep(backoff(attempt, keepDecisionsFirst, time.Minute))
			if keep() == nil {
				recoveryPoke()
				return
			}
		}
	}()
}

// retryDecisions writes a kept batch of decisions.
func retryDecisions(w Work) error {
	var k keptDecisions
	if err := json.Unmarshal(w.body, &k); err != nil {
		return fmt.Errorf("the kept decisions can't be read: %w", err)
	}
	return appendDecisions(k.Repo, k.Decisions...)
}

// ---- start-up ----

// recoverAtStart runs once the database is open: the model pauses come back, reviews resume (oldest first), and work
// that was running when prism stopped is due again (or needs a person after two such stops in a row); the runner
// (startRecovery, with the other loops) then takes the outbox, then stored webhook deliveries, then the rest.
func recoverAtStart() {
	loadPauses()
	recoverReviews()
	var posts []Work
	if err := dbRows(`UPDATE work SET crashes = crashes + 1,
		status = CASE WHEN crashes + 1 >= 2 THEN 'needs_attention' ELSE 'retrying' END,
		class = CASE WHEN crashes + 1 >= 2 THEN 'permanent' ELSE 'transient' END,
		reason = CASE WHEN crashes + 1 >= 2 THEN 'crash_loop' ELSE 'crash' END,
		next_at = CASE WHEN crashes + 1 >= 2 THEN NULL ELSE now() END, updated_at = now()
		WHERE status = 'running' AND kind <> 'review' RETURNING `+workCols, nil, func(r pgx.Rows) error {
		w, err := scanWork(r)
		if w.Kind == "post" {
			posts = append(posts, w)
		}
		return err
	}); err != nil {
		log.Printf("recovery at start: %v", err)
	}
	// a post cut off by the stop: its review says so (retried, or needing a person after a crash loop), never "Posting"
	for _, w := range posts {
		if r := getReview(w.Target); r != nil {
			r.mu.Lock()
			if r.Submitted == nil {
				r.Recovery = &Recovery{State: w.Status, Reason: w.Reason, Message: w.Message, Fix: w.Fix, Attempts: w.Attempts}
			} else { // posted and stored as posted: the stop only came before the work's end was written
				workDone("post", r.ID)
			}
			r.mu.Unlock()
			r.save()
		}
	}
	// work that only waited in a queue or for its slot when prism stopped (a conversation job, a retry in the
	// background) is due again, no crash counted: it never ran. A review's row follows its review (below).
	dbExec(`UPDATE work SET status = 'retrying', next_at = now(), updated_at = now() WHERE kind <> 'review' AND status = 'queued'`)
	// a review's own row follows the review: recoverReviews resumed it (its row carried on) or recorded why not
	dbExec(`UPDATE work SET status = 'done', updated_at = now() WHERE kind = 'review' AND status IN ('queued', 'running')
		AND target NOT IN (SELECT id FROM reviews WHERE status = 'running')`)
}

// pruneWork forgets finished work after 30 days (cleanup); webhook delivery ids are kept that long against
// redelivery.
func pruneWork() {
	if err := dbExec(`DELETE FROM work WHERE status = 'done' AND updated_at < now() - interval '30 days'`); err != nil {
		log.Printf("pruning work: %v", err)
	}
}

// ---- the Problems page and the banner ----

// pauseNow is the pause in force that holds work back the most, in words for the banner, and until when.
func pauseNow() (label string, until time.Time) {
	if u, _ := modelPaused(); !u.IsZero() {
		return providerLabel(activeProvider()) + " usage limit reached", u
	}
	if why := overBudget(); why != "" {
		return "the monthly model budget is used up", time.Time{}
	}
	if p, u := pollPaused(); p {
		return "GitHub rate limit reached", u
	}
	return "", time.Time{}
}

// problemsBrief is what the banner shows: a pause in force, and (admins) how much work needs attention or waits.
func problemsBrief(admin bool) map[string]any {
	out := map[string]any{}
	if label, until := pauseNow(); label != "" {
		out["paused"] = label
		if !until.IsZero() {
			out["until"] = until
		}
	}
	if admin && pool() != nil {
		var attention, waiting int
		dbScan(`SELECT count(*) FILTER (WHERE status = 'needs_attention'), count(*) FILTER (WHERE status IN ('paused', 'retrying'))
			FROM work WHERE status IN ('needs_attention', 'paused', 'retrying')`, nil, &attention, &waiting)
		out["attention"], out["waiting"] = attention, waiting
	}
	return out
}

func problemsRoutes(api registrar) {
	api("GET /api/problems", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		items := []Work{}
		// needs attention first, then what waits; every one of them: the page collapses long lists
		err := dbRows(`SELECT `+workCols+` FROM work WHERE status IN ('needs_attention', 'paused', 'retrying')
			ORDER BY CASE status WHEN 'needs_attention' THEN 0 WHEN 'retrying' THEN 1 ELSE 2 END, updated_at DESC, id`, nil, func(r pgx.Rows) error {
			w, err := scanWork(r)
			items = append(items, w)
			return err
		})
		if err != nil {
			return nil, err
		}
		type pv struct {
			Label string     `json:"label"`
			Until *time.Time `json:"until,omitempty"`
			Scope string     `json:"scope,omitempty"` // what Resume now lifts; none for the budget, which an admin raises
		}
		ps := []pv{}
		if u, _ := modelPaused(); !u.IsZero() {
			ps = append(ps, pv{providerLabel(activeProvider()) + " usage limit reached", &u, "model:" + activeProvider()})
		}
		if overBudget() != "" {
			ps = append(ps, pv{"The monthly model budget is used up: raise it in Settings", nil, ""})
		}
		if p, u := pollPaused(); p {
			ps = append(ps, pv{"GitHub rate limit reached: polling waits", &u, "github"})
		}
		if u, _ := pausedFor("osv"); !u.IsZero() {
			ps = append(ps, pv{"OSV.dev asked prism to slow down", &u, "osv"})
		}
		return map[string]any{"pauses": ps, "items": items}, nil
	}))
	// Resume now on a pause itself: a chat, the explainer or dreaming may have set it, with no work row to retry.
	// The admin says the limit is gone; a limit still in force pauses again at the first call.
	api("POST /api/problems/pauses/{scope}/clear", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		resumePause(r.PathValue("scope"))
		return map[string]bool{"ok": true}, nil
	}))
	api("POST /api/problems/{id}/retry", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := retryWork(r.PathValue("id")); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	}))
	api("POST /api/problems/{id}/dismiss", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		wk, ok := getWork(r.PathValue("id"))
		if !ok || wk.Status == "done" {
			return nil, codeErr{404, "no such problem"}
		}
		workDone(wk.Kind, wk.Target)
		if wk.Kind == "review" || wk.Kind == "post" {
			if rv := getReview(wk.Target); rv != nil {
				rv.mu.Lock()
				rv.Recovery = nil
				if wk.Kind == "post" && rv.Submitted == nil {
					rv.Manual = true // nobody retries it now: a person posts it, or doesn't
				}
				rv.mu.Unlock()
				rv.save()
			}
		}
		return map[string]bool{"ok": true}, nil
	}))
}
