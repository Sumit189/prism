package main

// The GitHub App's webhook. GitHub sends prism the events of every repository the App is installed on at
// /hooks/github, signed with the App's webhook secret. prism points the App's webhook at its public URL with a new
// secret itself (Settings → GitHub, ghapp.go: the App's own JWT, no repository or organization admin); an admin ticks
// Active on the App's page. Without a public URL GitHub can't deliver, and prism polls instead (poll.go).
//
//   - What the webhook did lately, in memory (hookStats): the last good delivery and event, and the last delivery
//     whose signature didn't match the App's secret. Liveness for polling stays in webhook_seen (poll.go): a live
//     webhook relaxes polling to a safety sweep every 6 hours.

import (
	"fmt"
	"sync"
	"time"
)

type hookStat struct {
	LastAt, BadAt time.Time
	LastEvent     string
}

var hookStats = struct {
	sync.Mutex
	s hookStat
}{}

func hookStatNow() hookStat {
	hookStats.Lock()
	defer hookStats.Unlock()
	return hookStats.s
}

func editHookStat(f func(*hookStat)) {
	hookStats.Lock()
	defer hookStats.Unlock()
	f(&hookStats.s)
}

// verifyHook checks a delivery's signature with the App's webhook secret and records the outcome.
func verifyHook(s Settings, event string, body []byte, sig string) bool {
	now := pollClock()
	if s.GitHubApp.WebhookSecret != "" && validSignature(s.GitHubApp.WebhookSecret, body, sig) {
		editHookStat(func(h *hookStat) { h.LastAt, h.LastEvent = now, event })
		return true
	}
	editHookStat(func(h *hookStat) { h.BadAt = now })
	return false
}

// appHookState is the GitHub App's webhook as Settings and the Overview show it.
type appHookState struct {
	On           bool   `json:"on"`
	Pending      bool   `json:"pending"`
	Failing      bool   `json:"failing,omitempty"` // the last delivery's signature didn't match the App's secret
	LastDelivery string `json:"last_delivery,omitempty"`
	LastEvent    string `json:"last_event,omitempty"`
	SettingsURL  string `json:"settings_url"`
	CanTurnOn    bool   `json:"can_turn_on"`
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// appHookNow is the GitHub App's webhook: on (created on, or delivering), pending (prism set its URL and secret,
// Active isn't ticked yet), and its last delivery as prism or GitHub saw it. nil before the App exists.
func appHookNow(s Settings) *appHookState {
	if !s.GitHubApp.ready() {
		return nil
	}
	_, public := publicReach()
	v := githubAppView(s).Hook
	st := hookStatNow()
	last := st.LastAt
	if t, err := time.Parse(time.RFC3339, v.LastDelivery); err == nil {
		last = laterOf(last, t)
	}
	setAt, _ := time.Parse(time.RFC3339, s.GitHubApp.HookSetAt)
	on := v.Active || (!st.LastAt.IsZero() && !st.LastAt.Before(setAt))
	return &appHookState{On: on, Pending: v.Pending && !on, Failing: !st.BadAt.IsZero() && st.BadAt.After(st.LastAt),
		LastDelivery: fmtTime(last), LastEvent: st.LastEvent, SettingsURL: appSettingsURL(s.GitHubApp), CanTurnOn: public && !on && !v.Pending}
}

// pollingText says how prism learns about pull requests while the webhook is (or isn't) on.
func pollingText(on bool) string {
	if on {
		return fmt.Sprintf("polling relaxed to a safety check every %d hours", int(sweepEvery/time.Hour))
	}
	return fmt.Sprintf("prism checks GitHub every %d minutes (mentions every %d)", int(watchInterval()/time.Minute), int(mentionPollEvery()/time.Minute))
}

// webhookHealth is the webhook part of /api/me's integrations health: the App's webhook, and how prism polls.
func webhookHealth() map[string]any {
	s := getSettings()
	_, public := publicReach()
	h := appHookNow(s)
	out := map[string]any{"public": public, "app": h != nil && h.On, "polling": pollingText(h != nil && h.On),
		"poll_minutes": int(watchInterval() / time.Minute), "mention_minutes": int(mentionPollEvery() / time.Minute)}
	if h != nil {
		out["hook"] = h
	}
	return out
}
