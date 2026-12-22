package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBillingMode(t *testing.T) {
	for _, c := range []struct {
		env  []string
		want string
	}{
		{nil, billingSubscription},
		{[]string{"HOME=/x", "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-x"}, billingSubscription},
		{[]string{"ANTHROPIC_API_KEY="}, billingSubscription}, // empty doesn't count
		{[]string{"ANTHROPIC_API_KEY=  "}, billingSubscription},
		{[]string{"CLAUDE_CODE_OAUTH_TOKEN=t", "ANTHROPIC_API_KEY=sk-ant-api03-x"}, billingAPI}, // the CLI prefers the key
		{[]string{"ANTHROPIC_AUTH_TOKEN=gw"}, billingAPI},
		{[]string{"CLAUDE_CODE_USE_BEDROCK=1"}, billingAPI},
		{[]string{"CLAUDE_CODE_USE_VERTEX=0"}, billingSubscription},
		{[]string{"CLAUDE_CODE_USE_FOUNDRY=false"}, billingSubscription},
		{[]string{"MY_ANTHROPIC_API_KEY=x"}, billingSubscription},
	} {
		if got := billingMode(c.env); got != c.want {
			t.Errorf("%q: %s, want %s", c.env, got, c.want)
		}
	}
}

func setBilling(t *testing.T, apiKey string) {
	t.Helper()
	for _, k := range []string{"ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		t.Setenv(k, "")
	}
	t.Setenv("ANTHROPIC_API_KEY", apiKey)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir()) // the developer's own Claude settings don't count
}

// Runs load the user's Claude settings file: an API key in its env block, or an apiKeyHelper, makes them billed.
func TestBillingFromClaudeSettings(t *testing.T) {
	setBilling(t, "")
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	for _, c := range []struct{ file, want string }{
		{`{"env": {"FOO": "1"}, "model": "opus"}`, billingSubscription},
		{`{"env": {"ANTHROPIC_API_KEY": "sk-ant-api03-x"}}`, billingAPI},
		{`{"env": {"CLAUDE_CODE_USE_BEDROCK": true}}`, billingAPI},
		{`{"env": {"CLAUDE_CODE_USE_VERTEX": false}}`, billingSubscription},
		{`{"apiKeyHelper": "~/bin/get-key.sh"}`, billingAPI},
		{`{"apiKeyHelper": ""}`, billingSubscription},
		{`not json`, billingSubscription},
	} {
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(c.file), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := claudeBilling(); got != c.want {
			t.Errorf("%s: %s, want %s", c.file, got, c.want)
		}
	}
	// Without CLAUDE_CONFIG_DIR the CLI reads ~/.claude.
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".claude"), 0o700)
	os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"apiKeyHelper": "k"}`), 0o600)
	if got := billingMode(claudeSettingsAuth([]string{"HOME=" + home})); got != billingAPI {
		t.Errorf("~/.claude/settings.json: %s", got)
	}
}

// The mode follows the environment claude runs get; GitHub tokens never reach it.
func TestClaudeBillingFollowsEnv(t *testing.T) {
	setBilling(t, "")
	t.Setenv("GH_TOKEN", "gh-secret")
	if m := claudeBilling(); m != billingSubscription {
		t.Fatalf("no key: %s", m)
	}
	if os.Getenv("PRISM_TEST_DATABASE_URL") == "" {
		t.Setenv("PRISM_TEST_DATABASE_URL", "postgres://prism:secret@db/prism")
	}
	for _, e := range claudeEnv() {
		if strings.HasPrefix(e, "GH_TOKEN=") || strings.HasPrefix(e, "PRISM_TEST_DATABASE_URL=") {
			t.Fatalf("claudeEnv kept a secret: %s", strings.SplitN(e, "=", 2)[0])
		}
	}
	setBilling(t, "sk-ant-api03-x")
	if m := claudeBilling(); m != billingAPI {
		t.Fatalf("with a key: %s", m)
	}
}

// On a subscription the monthly cap is a usage limit and the dollars are an estimate; with an API key it is spend.
func TestBudgetWording(t *testing.T) {
	sub := budgetMsg(5.5, 5, billingSubscription)
	if sub != "this month's Claude usage (estimated at $5.50 list price) has reached the $5.00 usage limit set in Settings" {
		t.Fatalf("subscription: %q", sub)
	}
	for _, w := range []string{"spend", "budget", "cost", "bill"} {
		if strings.Contains(sub, w) {
			t.Errorf("subscription wording says %q: %s", w, sub)
		}
	}
	if api := budgetMsg(5.5, 5, billingAPI); api != "this month's model spend ($5.50, estimated at list price) has reached the $5.00 budget set in Settings" {
		t.Fatalf("api: %q", api)
	}

	setBilling(t, "")
	if s := limitReached(); strings.Contains(s, "budget") || !strings.Contains(s, "usage limit") {
		t.Errorf("subscription reply: %q", s)
	}
	if s := (&ModelError{Class: "max_budget", Msg: "x"}).Error(); strings.Contains(s, "budget") || !strings.Contains(s, "not a bill") {
		t.Errorf("subscription run cap: %q", s)
	}
	setBilling(t, "sk-ant-api03-x")
	if s := limitReached(); s != "prism's monthly model budget is used up" {
		t.Errorf("api reply: %q", s)
	}
	if s := (&ModelError{Class: "max_budget", Msg: "x"}).Error(); s != "Claude hit the per-run budget cap: x" {
		t.Errorf("api run cap: %q", s)
	}
}

// The same check the triggers use, through the ledger, on a subscription.
func TestOverBudgetOnSubscription(t *testing.T) {
	hookEnv(t)
	setBilling(t, "")
	updateSettings(func(s *Settings) { s.MonthlyBudget = 1 })
	recordSpend(2, 0, 0)
	if why := overBudget(); !strings.Contains(why, "usage (estimated at $2.00 list price)") || !strings.Contains(why, "$1.00 usage limit") {
		t.Fatalf("over the limit: %q", why)
	}
	// queued, and paused at its turn with what overBudget says (TestMonthlyBudget)
	if why, until := (&Review{Trigger: &Trigger{Source: "webhook"}}).pausedAtTurn(); !strings.Contains(why, "usage limit") || !until.IsZero() {
		t.Fatalf("an automatic review over the limit doesn't wait for the budget: %q %v", why, until)
	}
}
