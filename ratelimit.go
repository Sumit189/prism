package main

// The rate-limit guard every poller shares. prism's GitHub App's rate limit is shared by everything prism does: reviews,
// posting, answers, people in the app, and the polls that stand in for a webhook (poll.go). The polls are the only
// part that can wait, so they give way first:
//   - every answer from GitHub carries X-RateLimit-Limit / -Remaining / -Reset (per resource: core for REST, graphql
//     for GraphQL), and noteRate keeps the latest per resource; a GraphQL query may also ask for rateLimit{...}
//     (noteGraphQLRate). When a resource has less than 20% of its limit left, polling pauses until it resets;
//   - a 403 or 429 with Retry-After, or one that says "secondary rate limit", pauses polling for Retry-After, else
//     for a backoff that doubles from a minute up to half an hour, reset by the next successful answer.
// Webhook-driven work and what people do in the app are never held back by this: only pollPaused's callers are.

import (
	"bytes"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const rateFloor = 0.2 // polling pauses when less than this share of a resource's limit is left

type rateState struct {
	limit, remaining int
	reset            time.Time
}

var ghRate = struct {
	sync.Mutex
	by        map[string]rateState // by resource: core, graphql, search...
	backoff   time.Time            // a secondary limit or Retry-After: no polling before this
	backoffN  int                  // backoffs in a row, for the doubling
	loggedFor time.Time            // the pause end already logged
}{by: map[string]rateState{}}

// noteRate reads an answer's rate-limit headers, and a 403/429 that asks prism to slow down.
func noteRate(status int, h http.Header, body []byte) {
	if h == nil {
		return
	}
	now := pollClock()
	ghRate.Lock()
	defer ghRate.Unlock()
	if lim, err := strconv.Atoi(h.Get("X-RateLimit-Limit")); err == nil && lim > 0 {
		rem, _ := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
		reset, _ := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
		res := h.Get("X-RateLimit-Resource")
		if res == "" {
			res = "core"
		}
		ghRate.by[res] = rateState{limit: lim, remaining: rem, reset: time.Unix(reset, 0)}
	}
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		if status < 300 {
			ghRate.backoffN = 0
		}
		return
	}
	var wait time.Duration
	if s, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && s > 0 {
		wait = time.Duration(s) * time.Second
	} else if status == http.StatusTooManyRequests || bytes.Contains(bytes.ToLower(body), []byte("secondary rate limit")) {
		wait = min(time.Minute<<min(ghRate.backoffN, 5), 30*time.Minute)
		ghRate.backoffN++
	}
	if wait > 0 && now.Add(wait).After(ghRate.backoff) {
		ghRate.backoff = now.Add(wait)
	}
}

// noteGraphQLRate records the rateLimit object a GraphQL query asked for.
func noteGraphQLRate(limit, remaining int, resetAt string) {
	reset, err := time.Parse(time.RFC3339, resetAt)
	if limit <= 0 || err != nil {
		return
	}
	ghRate.Lock()
	ghRate.by["graphql"] = rateState{limit: limit, remaining: remaining, reset: reset}
	ghRate.Unlock()
}

// pollPaused: the polls should send nothing now, and until when. It logs a pause once.
func pollPaused() (bool, time.Time) {
	now := pollClock()
	ghRate.Lock()
	defer ghRate.Unlock()
	until, why := time.Time{}, ""
	if now.Before(ghRate.backoff) {
		until, why = ghRate.backoff, "GitHub asked prism to slow down"
	}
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
