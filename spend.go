package main

// Spend: every model run's cost, estimated at list price (the Claude CLI's own figure, or prism's price table for the
// APIs, prices.go; Ollama costs nothing), and its tokens are added to a monthly ledger, the spend table. An admin can
// set a monthly budget: once this month's spend reaches it, prism stops doing model work nobody asked for in the app
// (webhook, Action, Slack and comment reviews, answering threads, nightly dreaming), and a review started in the app
// asks for confirmation first. On a Claude subscription the figure is a usage indicator, not a bill: claudeBilling
// decides which, and the wording follows (the budget is a "usage limit").

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Billing modes. "api": the claude CLI authenticates with an Anthropic API key (or a gateway token, or a cloud
// provider), so every run is billed at the price the CLI reports. "subscription": it uses a Claude Pro/Max/Team
// login (its own OAuth login, CLAUDE_CODE_OAUTH_TOKEN, or the token saved in Settings), and nothing is billed per
// run; the CLI's dollar figure is only a list-price estimate of usage.
const (
	billingAPI          = "api"
	billingSubscription = "subscription"
)

// billingMode reads the environment a claude run gets (claudeEnv). The CLI prefers these over any OAuth token, so
// any one of them makes the run billed: ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN, or CLAUDE_CODE_USE_BEDROCK /
// _VERTEX / _FOUNDRY switched on. An empty value doesn't count. The user's Claude settings file adds to this (see
// claudeSettingsAuth). Not detected: a CLI logged in with an Anthropic Console account rather than a subscription.
func billingMode(env []string) string {
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		v = strings.TrimSpace(v)
		switch k {
		case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN":
			if v != "" {
				return billingAPI
			}
		case "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY":
			if v != "" && v != "0" && !strings.EqualFold(v, "false") {
				return billingAPI
			}
		}
	}
	return billingSubscription
}

// claudeBilling is the billing mode of the claude runs this process starts. It reads the same environment the runs
// get, plus the user's Claude settings file, so it follows a Claude token saved in Settings (setClaudeToken) and an
// edited settings file without a restart.
func claudeBilling() string {
	env := claudeEnv()
	return billingMode(append(env, claudeSettingsAuth(env)...))
}

// claudeSettingsAuth returns, as KEY=value pairs, what the user's Claude settings file ($CLAUDE_CONFIG_DIR or
// ~/.claude, settings.json) adds to how a run authenticates. Runs load that file (--setting-sources user): its "env"
// block reaches the CLI, and an "apiKeyHelper" makes it use an API key (reported as ANTHROPIC_API_KEY, without the
// helper's output). A missing or unreadable file adds nothing.
func claudeSettingsAuth(env []string) []string {
	var dir, home string
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		switch k {
		case "CLAUDE_CONFIG_DIR":
			dir = v
		case "HOME":
			home = v
		}
	}
	if dir == "" {
		if home == "" {
			return nil
		}
		dir = filepath.Join(home, ".claude")
	}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return nil
	}
	var s struct {
		Env          map[string]any `json:"env"`
		APIKeyHelper string         `json:"apiKeyHelper"`
	}
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	var out []string
	if strings.TrimSpace(s.APIKeyHelper) != "" {
		out = append(out, "ANTHROPIC_API_KEY=apiKeyHelper")
	}
	for k, v := range s.Env {
		if v != nil {
			out = append(out, k+"="+fmt.Sprint(v))
		}
	}
	return out
}

// currentBilling is how the active provider's runs are paid for: subscription, api, or local (Ollama).
func currentBilling() string { return providerBilling(activeProvider()) }

func onSubscription() bool { return currentBilling() == billingSubscription }

// claudeEnvDropped are the variables a claude run never gets: the GitHub tokens, prism's database URLs (with
// their passwords), prism's secret key and another provider's key. The model must not see them. CLAUDE_CODE_OAUTH_TOKEN stays: the CLI signs in with it.
// (PRISM_SECRET_KEY is also removed from prism's own environment once read, secrets.go: this is the second guard.)
var claudeEnvDropped = []string{"GH_TOKEN=", "GITHUB_TOKEN=", "PRISM_DATABASE_URL=", "PRISM_TEST_DATABASE_URL=", "PRISM_SECRET_KEY=", "OPENAI_API_KEY=", "LITELLM_API_KEY="}

// claudeEnv is the environment of a claude run: prism's own, minus claudeEnvDropped.
func claudeEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if !slices.ContainsFunc(claudeEnvDropped, func(p string) bool { return strings.HasPrefix(e, p) }) {
			env = append(env, e)
		}
	}
	return env
}

// limitWord names the monthly cap: a usage limit on a Claude subscription, a budget otherwise.
func limitWord(mode string) string {
	if mode == billingSubscription {
		return "usage limit"
	}
	return "budget"
}

// limitReached starts a reply that says the monthly cap stopped prism, e.g. "... , so it didn't make the change."
func limitReached() string {
	if onSubscription() {
		return "prism has reached its monthly Claude usage limit"
	}
	return "prism's monthly model budget is used up"
}

func monthKey(t time.Time) string { return t.Format("2006-01") }

// recordSpend adds one run's estimated cost and tokens to this month, in one statement. Every run counts, even one
// with no cost (Ollama, or a model missing from the price table), so the tokens and runs are still shown.
func recordSpend(usd float64, in, out int) {
	if usd < 0 {
		usd = 0
	}
	if err := dbExec(`INSERT INTO spend (month, usd, tokens_in, tokens_out, runs) VALUES ($1, $2, $3, $4, 1)
		ON CONFLICT (month) DO UPDATE SET usd = spend.usd + EXCLUDED.usd, tokens_in = spend.tokens_in + EXCLUDED.tokens_in,
		tokens_out = spend.tokens_out + EXCLUDED.tokens_out, runs = spend.runs + 1`,
		monthKey(time.Now()), usd, in, out); err != nil {
		log.Printf("spend ledger: %v ($%.2f not counted)", err, usd)
	}
}

func monthSpend() float64 { return monthUsage().USD }

// MonthUsage is this month's model usage across providers: estimated dollars, tokens and runs.
type MonthUsage struct {
	USD  float64 `json:"usd"`
	In   int64   `json:"in"`
	Out  int64   `json:"out"`
	Runs int     `json:"runs"`
}

func monthUsage() MonthUsage {
	var u MonthUsage
	if err := dbScan(`SELECT usd, tokens_in, tokens_out, runs FROM spend WHERE month = $1`, []any{monthKey(time.Now())}, &u.USD, &u.In, &u.Out, &u.Runs); err != nil && !noRows(err) {
		log.Printf("spend ledger: %v", err)
	}
	return u
}

// overBudget explains why automatic model work is paused, or "" when it may run.
func overBudget() string {
	b := getSettings().MonthlyBudget
	if b <= 0 {
		return ""
	}
	if s := monthSpend(); s >= b {
		return budgetMsg(s, b, currentBilling())
	}
	return ""
}

func budgetMsg(spent, limit float64, mode string) string {
	if mode != billingSubscription {
		return fmt.Sprintf("this month's model spend ($%.2f, estimated at list price) has reached the $%.2f budget set in Settings", spent, limit)
	}
	return fmt.Sprintf("this month's Claude usage (estimated at $%.2f list price) has reached the $%.2f usage limit set in Settings", spent, limit)
}
