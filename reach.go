package main

// Whether GitHub and Slack can reach prism: its public URL (Settings > Integrations) names a host on the internet.
// When it doesn't (not set, localhost, a private address or name), prism doesn't ask them to call it: Slack connects
// through Socket Mode (prism dials out), and GitHub is polled (poll.go) instead of sending webhooks.

import (
	"net/url"
	"strings"
)

// publicReach is prism's public URL and whether services on the internet can reach it there: a BaseURL an admin
// set whose host is not on this machine or a private network (privateHost).
func publicReach() (base string, public bool) {
	s := getSettings()
	base = s.publicBase()
	if strings.TrimSpace(s.BaseURL) == "" {
		return base, false
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return base, false
	}
	return base, !privateHost(u.Hostname())
}

// publicHTTPS: the public URL is reachable and https, as Slack requires of a request URL.
func publicHTTPS() bool {
	base, public := publicReach()
	return public && strings.HasPrefix(base, "https://")
}

// integrationsHealth is what GET /api/me says about Slack and GitHub's webhooks for an admin: states only, never a
// secret.
func integrationsHealth() map[string]any {
	_, public := publicReach()
	return map[string]any{"public": public, "slack": slackHealth(), "github": githubHealth(), "webhooks": webhookHealth()}
}
