package main

// Model providers. prism is a code review harness: it supplies the agent loop, the read-only tools, the sandbox,
// the verifier, learning and the GitHub workflow; the model is pluggable. Every pass (review, verify, explain, chat,
// replies, indexing, dreaming, changes) calls runModel with a ModelRun, and the provider chosen in Settings (or
// PRISM_PROVIDER) runs it:
//   - claudecode: the claude CLI (Claude Code) in headless mode, as prism always did (claude.go).
//   - anthropic, openai, ollama: prism's own agent loop (agent.go) over that provider's API, with prism's tools
//     (tools.go) confined to the run's directories, and the answer validated against the run's schema.
// A provider is configured by its credentials (a key saved in Settings wins over the environment), and per role by
// a model: main (reviews, chat, indexing, dreaming) and fast (quick reviews, the explainer, low-risk verifiers).

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	provClaudeCode = "claudecode"
	provAnthropic  = "anthropic"
	provOpenAI     = "openai"
	provOllama     = "ollama"
	provLiteLLM    = "litellm"
)

var providerIDs = []string{provClaudeCode, provAnthropic, provOpenAI, provOllama, provLiteLLM}

// ProviderChoices are the provider cards in Settings and setup.
var ProviderChoices = []map[string]string{
	{"id": provClaudeCode, "label": "Claude Code", "hint": "The claude CLI on this machine, with a Claude subscription or an Anthropic key."},
	{"id": provAnthropic, "label": "Anthropic API", "hint": "Claude models through the Anthropic API, billed per token with an API key."},
	{"id": provOpenAI, "label": "OpenAI", "hint": "OpenAI models, or any OpenAI-compatible endpoint (Azure OpenAI, OpenRouter, vLLM, LM Studio) by base URL."},
	{"id": provOllama, "label": "Ollama", "hint": "Open models on your own machine or server. No per-token cost; the model needs tool calling."},
	{"id": provLiteLLM, "label": "LiteLLM", "hint": "100+ providers through your LiteLLM proxy: Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek…"},
}

func validProvider(p string) bool { return slices.Contains(providerIDs, p) }

func providerLabel(p string) string {
	for _, c := range ProviderChoices {
		if c["id"] == p {
			return c["label"]
		}
	}
	return p
}

// ProviderCfg is the provider part of Settings. Keys are not here: they live in the config table like the Claude
// token (providerKey), and the API never returns them.
type ProviderCfg struct {
	Name           string `json:"name,omitempty"` // "" = PRISM_PROVIDER, else claudecode
	OpenAIBaseURL  string `json:"openai_base_url,omitempty"`
	OpenAIOrg      string `json:"openai_org,omitempty"`
	OllamaHost     string `json:"ollama_host,omitempty"`
	LiteLLMBaseURL string `json:"litellm_base_url,omitempty"` // "" = LITELLM_BASE_URL, else http://localhost:4000
	// The verifier's second opinion: another provider (and model) checks the reviewer's findings. "" = the reviewer's.
	VerifyProvider string `json:"verify_provider,omitempty"`
	VerifyModel    string `json:"verify_model,omitempty"`
}

// Startup configuration: flags and environment. Settings saved by an admin win over these.
var (
	providerFlag  string // -provider / PRISM_PROVIDER
	modelFlag     string // -model / PRISM_MODEL as given ("" = the provider's default)
	fastModelFlag string // PRISM_FAST_MODEL
)

// activeProvider is the provider every run uses unless it names another (the verifier's second opinion).
func activeProvider() string { return activeProviderOf(getSettings()) }

func activeProviderOf(s Settings) string {
	if p := s.Provider.Name; validProvider(p) {
		return p
	}
	if validProvider(providerFlag) {
		return providerFlag
	}
	return provClaudeCode
}

func providerSource() string {
	switch {
	case validProvider(getSettings().Provider.Name):
		return "settings"
	case validProvider(providerFlag):
		return "env"
	}
	return "default"
}

// startupProvider is the provider the flags and environment chose: PRISM_MODEL and PRISM_FAST_MODEL apply to it.
func startupProvider() string {
	if validProvider(providerFlag) {
		return providerFlag
	}
	return provClaudeCode
}

// providerDefaults are the models each role uses when Settings name none.
func providerDefaults(p string) ModelCfg {
	var d ModelCfg
	switch p {
	case provClaudeCode:
		d = ModelCfg{Main: model, Fast: "sonnet"}
	case provAnthropic:
		d = ModelCfg{Main: "claude-opus-5-5", Fast: "claude-sonnet-5-5"}
	case provOpenAI:
		d = ModelCfg{Main: "gpt-6.2-sol", Fast: "gpt-6.1-terra"}
	case provOllama:
		d = ModelCfg{} // nothing is pulled by default: the admin picks one (setup lists what is pulled)
	case provLiteLLM:
		d = ModelCfg{} // the proxy's model names are its own: the admin picks one (setup lists them)
	}
	if p == startupProvider() {
		d.Main, d.Fast = cmp.Or(modelFlag, d.Main), cmp.Or(fastModelFlag, d.Fast)
	}
	if d.Fast == "" {
		d.Fast = d.Main
	}
	return d
}

// modelChoices are suggestions in Settings for a provider; any other id can be typed, and setup lists the models the
// provider itself reports.
func modelChoices(p string) []map[string]string {
	switch p {
	case provClaudeCode:
		return ModelChoices
	case provAnthropic:
		return []map[string]string{
			{"id": "claude-opus-5-5", "label": "Claude Opus 5.5", "hint": "Most capable. The default for the main passes."},
			{"id": "claude-sonnet-5-5", "label": "Claude Sonnet 5.5", "hint": "Fast and strong. The default for the fast passes."},
			{"id": "claude-haiku-5-5", "label": "Claude Haiku 5.5", "hint": "Fastest and cheapest."},
		}
	case provOpenAI:
		return []map[string]string{
			{"id": "gpt-6.2-sol", "label": "GPT-6.2 Sol", "hint": "Balanced for coding and agents. The default for the main passes."},
			{"id": "gpt-6.2-astra", "label": "GPT-6.2 Astra", "hint": "OpenAI's flagship for the hardest work; about 4x Sol's price."},
			{"id": "gpt-6.1-terra", "label": "GPT-6.1 Terra", "hint": "Quick and efficient. The default for the fast passes."},
			{"id": "gpt-6-luna", "label": "GPT-6 Luna", "hint": "Cheapest, for high volume."},
		}
	}
	return []map[string]string{}
}

// modelsFor is the main and fast model of provider p: Settings' choice for the active provider, else the defaults.
func modelsFor(p string) ModelCfg {
	d := providerDefaults(p)
	if p != activeProvider() {
		return d
	}
	m := getSettings().Models
	return ModelCfg{Main: cmp.Or(m.Main, d.Main), Fast: cmp.Or(m.Fast, m.Main, d.Fast)}
}

// ---------- credentials ----------

// providerKeys are the API keys saved in Settings, by provider, loaded from the config table at start (keys never
// sit in the settings JSON, and never in prism's environment: a claude run must not inherit an OpenAI key).
var providerKeys = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

var keyEnv = map[string]string{provAnthropic: "ANTHROPIC_API_KEY", provOpenAI: "OPENAI_API_KEY", provLiteLLM: "LITELLM_API_KEY"}

func keyConfigName(p string) string { return p + "_api_key" }

// loadProviderKeys reads the saved keys; called at start next to loadClaudeToken.
func loadProviderKeys() {
	providerKeys.Lock()
	defer providerKeys.Unlock()
	for p := range keyEnv {
		var k string
		if getConfig(keyConfigName(p), &k) && strings.TrimSpace(k) != "" {
			providerKeys.m[p] = strings.TrimSpace(k)
		}
	}
}

func setProviderKey(p, key string) error {
	if _, ok := keyEnv[p]; !ok {
		return codeErr{400, "only the Anthropic, OpenAI and LiteLLM providers take an API key"}
	}
	key = strings.TrimSpace(key)
	if key == "" {
		if err := deleteConfig(keyConfigName(p)); err != nil {
			return err
		}
	} else if err := putConfig(keyConfigName(p), key); err != nil {
		return err
	}
	providerKeys.Lock()
	defer providerKeys.Unlock()
	if key == "" {
		delete(providerKeys.m, p)
	} else {
		providerKeys.m[p] = key
	}
	return nil
}

// providerKey is the key a provider uses and where it came from: settings (saved by an admin), env, or "" for none.
func providerKey(p string) (key, source string) {
	providerKeys.Lock()
	k := providerKeys.m[p]
	providerKeys.Unlock()
	if k != "" {
		return k, "settings"
	}
	if e := keyEnv[p]; e != "" {
		if v := strings.TrimSpace(os.Getenv(e)); v != "" {
			return v, "env"
		}
	}
	return "", ""
}

func openAIBaseURL() string {
	return strings.TrimRight(cmp.Or(getSettings().Provider.OpenAIBaseURL, os.Getenv("OPENAI_BASE_URL"), "https://api.openai.com/v1"), "/")
}

func openAIOrg() string { return cmp.Or(getSettings().Provider.OpenAIOrg, os.Getenv("OPENAI_ORG_ID")) }

const defaultOllamaHost = "http://127.0.0.1:11434"

// ollamaHost is the Ollama server: Settings, else OLLAMA_HOST (which may be a bare host:port, or 0.0.0.0 as the
// server's listen address), else the local default.
func ollamaHost() string {
	return normalizeOllamaHost(cmp.Or(getSettings().Provider.OllamaHost, os.Getenv("OLLAMA_HOST")))
}

func normalizeOllamaHost(h string) string {
	if u, ok := parseOllamaHost(h); ok {
		return u
	}
	return defaultOllamaHost
}

// validOllamaHost: empty (the default) or an address that parses. normalizeOllamaHost falls back to the default for
// anything else, so checking its result would accept every typo.
func validOllamaHost(h string) bool {
	if strings.TrimSpace(h) == "" {
		return true
	}
	u, ok := parseOllamaHost(h)
	return ok && validEndpoint(u)
}

func parseOllamaHost(h string) (string, bool) {
	h = strings.TrimRight(strings.TrimSpace(h), "/")
	if h == "" {
		return "", false
	}
	if !strings.Contains(h, "://") {
		h = "http://" + h
	}
	u, err := url.Parse(h)
	if err != nil || u.Host == "" {
		return "", false
	}
	if u.Port() == "" {
		u.Host += ":11434"
	}
	if u.Hostname() == "0.0.0.0" {
		u.Host = "127.0.0.1:" + u.Port()
	}
	return strings.TrimRight(u.String(), "/"), true
}

// endpointOverride is a base URL or host typed in Settings or setup and not saved yet: POST /api/setup/model checks
// with it in place of the saved one, so the models can be listed as it is typed. Only that check reads it.
type endpointOverride struct{ OpenAIBaseURL, OllamaHost, LiteLLMBaseURL string }

type endpointOverrideKey struct{}

func withEndpointOverride(ctx context.Context, o endpointOverride) context.Context {
	return context.WithValue(ctx, endpointOverrideKey{}, o)
}

func overrideOf(ctx context.Context) endpointOverride {
	o, _ := ctx.Value(endpointOverrideKey{}).(endpointOverride)
	return o
}

// keyGoesTo: a saved API key is sent to an address being checked (typed, not saved) only when it is on the saved
// address's scheme and host, so a half-typed or mistyped address never receives it.
func keyGoesTo(typed, saved string) bool {
	t, err1 := url.Parse(typed)
	s, err2 := url.Parse(saved)
	return err1 == nil && err2 == nil && t.Host != "" && strings.EqualFold(t.Scheme, s.Scheme) && strings.EqualFold(t.Host, s.Host)
}

// ollamaHostCtx is ollamaHost, or a host being checked before it is saved.
func ollamaHostCtx(ctx context.Context) string {
	if h := overrideOf(ctx).OllamaHost; h != "" {
		return normalizeOllamaHost(h)
	}
	return ollamaHost()
}

// validEndpoint: an http(s) URL with a host and nothing after the path, for a base URL or a host typed in Settings.
func validEndpoint(s string) bool {
	if s == "" {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.RawQuery == "" && u.Fragment == "" && u.User == nil
}

// modelReady is the cheap readiness check /api/me shows (no network): the CLI is installed, a key is set, a host is.
func modelReady(p string) bool {
	switch p {
	case provClaudeCode:
		return claudeInstalled()
	case provAnthropic:
		k, _ := providerKey(p)
		return k != ""
	case provOpenAI:
		k, _ := providerKey(p)
		return k != "" || getSettings().Provider.OpenAIBaseURL != "" || os.Getenv("OPENAI_BASE_URL") != ""
	case provOllama, provLiteLLM:
		return modelsFor(p).Main != ""
	}
	return false
}

// providerBilling: subscription or api for Claude Code (claudeBilling), api for the paid APIs, local for Ollama.
func providerBilling(p string) string {
	switch p {
	case provClaudeCode:
		return claudeBilling()
	case provOllama:
		return "local"
	}
	return billingAPI
}

// ---------- the run ----------

type ModelRun struct {
	Prompt       string
	Schema       any
	Dir          string   // the PR worktree; the agent can read only here and AddDirs
	AddDirs      []string //
	Tools        []string // "" = Read, Grep, Glob (and LS). Only editTools may widen it (change.go): Edit and Write, never a shell or the web
	Provider     string   // "" = the active provider (the verifier's second opinion names another)
	Model        string   // "" = the main model, fastTier = the fast model, else a model id
	Effort       string   // low | medium | high; "" leaves the provider's default
	MaxTurns     int
	MaxBudgetUSD float64 // runaway backstop; 0 = none
	Timeout      time.Duration
	Log          string            // append the run's events here (JSON lines)
	Activity     func(text string) // tool calls, for the live feed
	Thought      func(text string) // what the model says or thinks between tool calls, for a live "thinking" feed
	Started      func()            // called once, on the first model reply (lets callers stagger starts for cache reuse)
	Stats        *RunStats         // if set, filled with turns, tokens and cost (summed over retries)
}

// RunStats is what one model run cost. cost_usd is an estimate at list price: the Claude CLI's own, or prism's price
// table (prices.go) for the APIs; on a Claude subscription it is a usage indicator, not a bill; on Ollama it is 0.
type RunStats struct {
	Pass       string  `json:"pass"`                 // review | explain | verify
	FindingID  string  `json:"finding_id,omitempty"` // verify runs: "f3", or "f3-reachability" for a second vote
	Provider   string  `json:"provider,omitempty"`
	Model      string  `json:"model,omitempty"`
	Turns      int     `json:"turns"`
	DurationMS int64   `json:"duration_ms"`
	APIMS      int64   `json:"api_ms,omitempty"`
	CostUSD    float64 `json:"cost_usd"`
	Tokens     struct {
		In         int `json:"in"`
		Out        int `json:"out"`
		CacheRead  int `json:"cache_read"`
		CacheWrite int `json:"cache_write"`
	} `json:"tokens"`
	Subtype    string     `json:"subtype,omitempty"`
	ErrorClass string     `json:"error_class,omitempty"`
	RateLimit  *RateLimit `json:"rate_limit,omitempty"`
}

// ModelError carries the classified failure so the pipeline can decide whether to retry and what to tell the user.
type ModelError struct {
	Class    string // usage_limit | max_turns | max_budget | structured_retries | transient | timeout | auth | context | refused | other
	Msg      string
	Provider string    // "" = Claude Code
	Until    time.Time // a usage limit: when it lifts, if the provider said (zero: unknown)
}

func (e *ModelError) Error() string {
	who := "Claude"
	if e.Provider != "" && e.Provider != provClaudeCode {
		who = providerLabel(e.Provider)
	}
	switch e.Class {
	case "usage_limit":
		if who == "Claude" {
			return "Claude usage limit reached: " + e.Msg
		}
		return who + " rate or usage limit reached: " + e.Msg
	case "max_turns":
		if who == "Claude" {
			return "Claude ran out of turns: " + e.Msg
		}
		return "the model ran out of turns: " + e.Msg
	case "max_budget":
		if who == "Claude" && onSubscription() {
			return "Claude hit prism's per-run usage limit (measured with the CLI's list-price estimate, not a bill): " + e.Msg
		}
		if who == "Claude" {
			return "Claude hit the per-run budget cap: " + e.Msg
		}
		return "the model hit the per-run budget cap (estimated at list price): " + e.Msg
	case "auth":
		return who + " rejected prism's credentials: " + e.Msg
	case "context":
		return "the prompt is too long for the model's context window: " + e.Msg
	case "timeout":
		if who == "Claude" {
			return "claude: " + e.Msg
		}
		return "the model " + e.Msg
	case "refused":
		return who + " declined to answer: " + e.Msg
	case "structured_retries":
		if who != "Claude" {
			return "the model didn't give a valid answer: " + e.Msg
		}
	}
	if who == "Claude" {
		return "claude: " + e.Msg
	}
	return e.Provider + ": " + e.Msg
}

// Provider runs one model run. claudecode drives the CLI; the others are prism's agent loop over an API.
type Provider interface {
	Name() string
	Run(ctx context.Context, r ModelRun, out any) error
	Check(ctx context.Context) ProviderStatus
	Models(ctx context.Context) ([]ModelInfo, error)
}

// ModelInfo is one model a provider offers. Tools: whether it can call tools, when the provider says (Ollama).
type ModelInfo struct {
	ID     string `json:"id"`
	Label  string `json:"label,omitempty"`
	Detail string `json:"detail,omitempty"` // what the provider says about it: Ollama's size and quantization
	Tools  *bool  `json:"tools,omitempty"`
}

// ProviderStatus is what setup and Settings show for a provider: ready or not, why, and the models it offers.
type ProviderStatus struct {
	Provider string       `json:"provider"`
	Label    string       `json:"label"`
	OK       bool         `json:"ok"`
	Error    string       `json:"error,omitempty"`
	Warnings []string     `json:"warnings"`
	Models   []ModelInfo  `json:"models"`
	Main     string       `json:"main"`
	Fast     string       `json:"fast"`
	Host     string       `json:"host,omitempty"`
	Billing  string       `json:"billing"`
	Claude   *claudeCheck `json:"claude,omitempty"`
}

// providerFor builds the provider p; a variable so tests can swap one in.
var providerFor = func(p string) Provider {
	switch p {
	case provAnthropic:
		return anthropicProvider{}
	case provOpenAI:
		return openAIProvider{}
	case provOllama:
		return ollamaProvider{}
	case provLiteLLM:
		return liteLLMProvider{}
	}
	return claudeCodeProvider{}
}

// resolveModelFor turns a preset's tier into provider p's model.
func resolveModelFor(p, m string) string {
	switch strings.TrimSpace(m) {
	case "":
		return modelsFor(p).Main
	case fastTier:
		return modelsFor(p).Fast
	}
	return m
}

// runModel is a variable so tests stub the model; nothing in the test suite may call a real model.
var runModel = runModelReal

// runModelReal picks the run's provider, resolves the model and runs it.
func runModelReal(ctx context.Context, r ModelRun, out any) error {
	p := cmp.Or(r.Provider, activeProvider())
	if !validProvider(p) {
		return &ModelError{Class: "other", Msg: "unknown model provider " + p, Provider: p}
	}
	r.Provider = p
	r.Model = resolveModelFor(p, r.Model)
	if r.Stats != nil {
		r.Stats.Provider, r.Stats.Model = p, r.Model
	}
	if r.Model == "" {
		return &ModelError{Class: "other", Msg: "no model is chosen for " + providerLabel(p) + ": pick one in Settings → Model provider", Provider: p}
	}
	if until, why := pausedFor("model:" + p); !until.IsZero() { // don't run into the limit again before it lifts
		return &ModelError{Class: "usage_limit", Msg: why + "; it resets at " + until.Format("3:04 PM"), Provider: p, Until: until}
	}
	start := pollClock()
	err := providerFor(p).Run(ctx, r, out)
	if ctx.Err() == nil {
		noteModelRun(p, start, err) // a usage limit pauses the provider; a success lifts its pause (recovery.go)
	}
	return err
}

// verifierRoute is where a verifier runs: the reviewer's provider with the preset's model, unless Settings (or
// PRISM_VERIFY_PROVIDER) ask for a second opinion from another provider, then that provider and its model.
func verifierRoute(presetModel string) (provider, model string) {
	pc := getSettings().Provider
	vp, vm := cmp.Or(pc.VerifyProvider, os.Getenv("PRISM_VERIFY_PROVIDER")), cmp.Or(pc.VerifyModel, os.Getenv("PRISM_VERIFY_MODEL"))
	if !validProvider(vp) || vp == activeProvider() {
		return "", cmp.Or(vm, presetModel) // a verifier model of its own, on the same provider
	}
	if m := cmp.Or(vm, providerDefaults(vp).Main); m != "" {
		return vp, m
	}
	// a second provider with no model to run (PRISM_VERIFY_PROVIDER=ollama alone): the reviewer's provider verifies,
	// rather than every verifier failing with "no model is chosen" (logProviderStart says why)
	return "", presetModel
}

// verifierNoModel is the second-opinion provider asked for that has no model to run, or "".
func verifierNoModel() string {
	pc := getSettings().Provider
	vp, vm := cmp.Or(pc.VerifyProvider, os.Getenv("PRISM_VERIFY_PROVIDER")), cmp.Or(pc.VerifyModel, os.Getenv("PRISM_VERIFY_MODEL"))
	if validProvider(vp) && vp != activeProvider() && cmp.Or(vm, providerDefaults(vp).Main) == "" {
		return vp
	}
	return ""
}

// engineModels is what engineVersion mixes in: the provider and both models, and a second-opinion verifier.
func engineModels() string {
	p := activeProvider()
	m := modelsFor(p)
	s := p + "\x00" + m.Main + "\x00" + m.Fast
	if vp, vm := verifierRoute(""); vp != "" || vm != "" {
		s += "\x00verify:" + vp + "/" + vm
	}
	return s
}

// checkProvider is GET /api/setup/model: the provider's own check, with its models resolved.
func checkProvider(ctx context.Context, p string) ProviderStatus {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	st := providerFor(p).Check(ctx)
	st.Provider, st.Label, st.Billing = p, providerLabel(p), providerBilling(p)
	m := modelsFor(p)
	st.Main, st.Fast = m.Main, m.Fast
	if st.Warnings == nil {
		st.Warnings = []string{}
	}
	if st.Models == nil {
		st.Models = []ModelInfo{}
	}
	if st.OK && len(st.Models) > 0 && p != provClaudeCode {
		for _, want := range slices.Compact([]string{m.Main, m.Fast}) {
			if want != "" && !slices.ContainsFunc(st.Models, func(x ModelInfo) bool { return x.ID == want || strings.TrimSuffix(x.ID, ":latest") == want }) {
				st.Warnings = append(st.Warnings, fmt.Sprintf("%s isn't among the models %s lists for this account", want, providerLabel(p)))
			}
		}
	}
	if p != provClaudeCode && m.Main == "" {
		st.OK = false
		st.Error = cmp.Or(st.Error, "choose a model for the reviews")
	}
	return st
}

func logProviderStart() {
	p := activeProvider()
	m := modelsFor(p)
	log.Printf("model provider: %s (main %s, fast %s)", providerLabel(p), cmp.Or(m.Main, "not chosen"), cmp.Or(m.Fast, "not chosen"))
	if vp := verifierNoModel(); vp != "" {
		log.Printf("choose the verifier's model for %s (PRISM_VERIFY_MODEL): it has no default model; verifiers run on %s until then", providerLabel(vp), providerLabel(p))
	}
}
