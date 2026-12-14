package main

// The Claude Code provider. prism drives the `claude` CLI (Claude Code) in headless mode: read-only tools (Read, Grep, Glob;
// a change run asked for in a mention also gets Edit and Write, in a worktree of its own),
// a JSON schema for the answer, a turn, time and budget cap, and safe mode so the machine's own Claude setup
// (plugins, hooks, CLAUDE.md) can't shape a review. runClaudeReal streams the CLI's events, reports tool calls to the
// live feed, retries what is worth retrying, and records cost and rate limits (RunStats, RateLimit).

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// RateLimit is the last rate_limit_event the CLI reported, for any run. It is per account, so one global is right.
type RateLimit struct {
	Status   string  `json:"status"` // allowed | allowed_warning | rejected
	FiveHour float64 `json:"five_hour"`
	SevenDay float64 `json:"seven_day"`
	ResetsAt int64   `json:"resets_at,omitempty"`
	At       string  `json:"at,omitempty"` // when the CLI reported it
}

// lastRL is the newest rate limit the CLI reported, nil before any. A stored value is never changed after Store:
// readers share it.
var lastRL atomic.Pointer[RateLimit]

// lastRateLimit is the Claude Code rate limit, nil while another provider is active (its limits are per request:
// a 429 is retried, then reported as the usage limit).
func lastRateLimit() *RateLimit {
	if activeProvider() != provClaudeCode {
		return nil
	}
	return lastRL.Load()
}

func parseRateLimit(line []byte) *RateLimit {
	var ev struct {
		Info struct {
			Status   string  `json:"status"`
			ResetsAt int64   `json:"resetsAt"`
			Type     string  `json:"rateLimitType"`
			Util     float64 `json:"utilization"`
			Windows  map[string]struct {
				Utilization float64 `json:"utilization"`
			} `json:"unifiedWindows"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Info.Status == "" {
		return nil
	}
	rl := &RateLimit{Status: ev.Info.Status, ResetsAt: ev.Info.ResetsAt,
		FiveHour: ev.Info.Windows["five_hour"].Utilization, SevenDay: ev.Info.Windows["seven_day"].Utilization}
	switch ev.Info.Type { // older CLIs report only the binding window
	case "five_hour":
		rl.FiveHour = max(rl.FiveHour, ev.Info.Util)
	case "seven_day":
		rl.SevenDay = max(rl.SevenDay, ev.Info.Util)
	}
	return rl
}

type resultLine struct {
	IsError        bool            `json:"is_error"`
	Subtype        string          `json:"subtype"`
	Result         string          `json:"result"`
	APIErrorStatus int             `json:"api_error_status"`
	Structured     json.RawMessage `json:"structured_output"`
	NumTurns       int             `json:"num_turns"`
	DurationMS     int64           `json:"duration_ms"`
	DurationAPIMS  int64           `json:"duration_api_ms"`
	TotalCostUSD   float64         `json:"total_cost_usd"`
	Usage          struct {
		In         int `json:"input_tokens"`
		Out        int `json:"output_tokens"`
		CacheRead  int `json:"cache_read_input_tokens"`
		CacheWrite int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	ModelUsage map[string]struct {
		CostUSD float64 `json:"costUSD"`
	} `json:"modelUsage"`
}

// addStats folds one attempt's result line into s. Retries add up: both attempts were spent.
func addStats(s *RunStats, res *resultLine, rl *RateLimit) {
	if s == nil {
		return
	}
	if rl != nil {
		s.RateLimit = rl
	}
	if res == nil {
		return
	}
	s.Turns += res.NumTurns
	s.DurationMS += res.DurationMS
	s.APIMS += res.DurationAPIMS
	s.CostUSD += res.TotalCostUSD
	s.Tokens.In += res.Usage.In
	s.Tokens.Out += res.Usage.Out
	s.Tokens.CacheRead += res.Usage.CacheRead
	s.Tokens.CacheWrite += res.Usage.CacheWrite
	s.Subtype = res.Subtype
	best := -1.0
	for m, u := range res.ModelUsage { // the model that did the work, not a helper model
		if u.CostUSD > best {
			s.Model, best = m, u.CostUSD
		}
	}
}

// classifyResult maps the stream's terminal signals to a class. Text in the model's reply never decides it:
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

// maxInteractiveRuns caps the model runs people start by hand (Ask, the review chat, "Generate explainer",
// the learnings chat, rule import, the map chat): each is a Node process of a few hundred MB for minutes, and
// without a cap one signed-in member could start dozens across reviews. Reviews have their own slot.
const maxInteractiveRuns = 3

var interactiveRuns = make(chan struct{}, maxInteractiveRuns)

// startInteractive takes one of the interactive slots without waiting, or answers 429 when all are in use (better
// than holding the request open for minutes). release is safe to call more than once.
func startInteractive() (release func(), err error) {
	select {
	case interactiveRuns <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-interactiveRuns }) }, nil
	default:
		return nil, codeErr{429, "prism is busy answering other questions; try again in a minute"}
	}
}

// claudeCodeProvider is the claude CLI: prism's original path, unchanged.
type claudeCodeProvider struct{}

func (claudeCodeProvider) Name() string { return provClaudeCode }

func (claudeCodeProvider) Run(ctx context.Context, r ModelRun, out any) error {
	return runClaudeReal(ctx, r, out)
}

// Check is today's Claude check: the CLI is installed and signed in.
func (claudeCodeProvider) Check(ctx context.Context) ProviderStatus {
	c := checkClaude(ctx)
	st := ProviderStatus{Claude: &c, OK: c.Found && (c.LoggedIn == nil || *c.LoggedIn), Models: []ModelInfo{}}
	switch {
	case !c.Found:
		st.Error = "Claude Code isn't installed on this machine"
	case c.LoggedIn != nil && !*c.LoggedIn:
		st.Error = "Claude Code isn't signed in"
	}
	for _, m := range ModelChoices {
		st.Models = append(st.Models, ModelInfo{ID: m["id"], Label: m["label"]})
	}
	return st
}

func (claudeCodeProvider) Models(context.Context) ([]ModelInfo, error) {
	var ms []ModelInfo
	for _, m := range ModelChoices {
		ms = append(ms, ModelInfo{ID: m["id"], Label: m["label"]})
	}
	return ms, nil
}

// claudeInstalled: the claude CLI is on PATH.
func claudeInstalled() bool { _, err := exec.LookPath("claude"); return err == nil }

// runClaudeReal runs Claude Code headless with read-only tools and returns its schema-validated output.
// It never loads project settings, hooks or MCP from the PR checkout: a PR must not run code on this machine.
// Only transient failures are retried, once: a usage limit, max turns or budget would just burn the same again.
func runClaudeReal(ctx context.Context, r ModelRun, out any) error {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if err = runClaudeOnce(ctx, r, out); err == nil || errClass(err) != "transient" || ctx.Err() != nil {
			return err
		}
	}
	return err
}

var cliFeatures struct {
	once                             sync.Once
	safeMode, excludeDyn, restricted bool
}

func detectCLI() {
	cliFeatures.once.Do(func() {
		cmd := exec.Command("claude", "--help")
		cmd.Env = claudeEnv()
		out, _ := cmd.CombinedOutput()
		cliFeatures.safeMode = strings.Contains(string(out), "--safe-mode")
		cliFeatures.excludeDyn = strings.Contains(string(out), "--exclude-dynamic-system-prompt-sections")
		cliFeatures.restricted = strings.Contains(string(out), "--restricted")
		if !cliFeatures.restricted && len(out) > 0 {
			log.Printf("this Claude Code has no --restricted mode: runs are confined to their directories only as far as your own ~/.claude permission settings allow, and prism won't edit files; update Claude Code")
		}
	})
}

// claudeCanRestrict: the CLI has --restricted, which a run with Edit or Write needs (see claudeArgs). A variable
// so tests don't run the CLI.
var claudeCanRestrict = func() bool {
	detectCLI()
	return cliFeatures.restricted
}

// allowedTools are the only tools a run may have: reading, and for a change run (change.go) editing files. Never
// Bash, the web or MCP.
var allowedTools = []string{"Read", "Grep", "Glob", "Edit", "Write"}

// runTools is the run's tool list and its permission mode: read-only runs never ask (dontAsk); a run that may edit
// accepts edits inside its working directory and AddDirs only (acceptEdits), and anything else it would have to ask
// for is refused, as nobody is there to answer. Every run is --restricted where the CLI has it: see claudeArgs.
func runTools(r ModelRun) (tools, mode string) {
	var keep []string
	edits := false
	for _, t := range r.Tools {
		if slices.Contains(allowedTools, t) && !slices.Contains(keep, t) {
			keep = append(keep, t)
			edits = edits || t == "Edit" || t == "Write"
		}
	}
	if len(keep) == 0 {
		return "Read,Grep,Glob", "dontAsk"
	}
	if edits {
		return strings.Join(keep, ","), "acceptEdits"
	}
	return strings.Join(keep, ","), "dontAsk"
}

// claudeArgs builds the CLI invocation. safeMode/excludeDyn/restricted come from `claude --help` (detectCLI).
func claudeArgs(r ModelRun, schema []byte, safeMode, excludeDyn, restricted bool) (args, env []string) {
	m := resolveModelFor(provClaudeCode, r.Model)
	tools, mode := runTools(r)
	args = []string{"-p", "--output-format", "stream-json", "--verbose", "--json-schema", string(schema),
		"--model", m, "--max-turns", fmt.Sprint(r.MaxTurns), "--no-session-persistence",
		"--setting-sources", "user", "--strict-mcp-config", "--permission-mode", mode, "--tools", tools}
	if restricted || mode == "acceptEdits" {
		// Every run reads untrusted PR content: --restricted ignores the user's settings files, whose permission
		// rules (allow Read(~/**), allow Edit(~/...), additionalDirectories) would otherwise let it read or write
		// outside its directories, and confines the file tools to the working directory and AddDirs. Read-only runs
		// name their tools in --tools, so they lose nothing. runClaudeOnce refuses an edit run when the CLI lacks
		// it; a read-only run then goes on, as confined as the operator's own settings (detectCLI warns).
		args = append(args, "--restricted")
	}
	if safeMode { // no plugins, hooks, skills, MCP, auto-memory or CLAUDE.md: the engineer's setup must not shape reviews
		args = append(args, "--safe-mode")
	} else {
		args = append(args, "--settings", `{"disableAllHooks":true}`, "--disable-slash-commands")
		env = []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1"}
	}
	if excludeDyn { // keeps cwd/git status out of the system prompt so runs share a cache prefix
		args = append(args, "--exclude-dynamic-system-prompt-sections")
	}
	if r.Effort != "" {
		args = append(args, "--effort", r.Effort)
	}
	if r.MaxBudgetUSD > 0 {
		args = append(args, "--max-budget-usd", fmt.Sprintf("%.2f", r.MaxBudgetUSD))
	}
	for _, d := range r.AddDirs {
		args = append(args, "--add-dir", d)
	}
	return args, env
}

func runClaudeOnce(parent context.Context, r ModelRun, out any) error {
	schema, _ := json.Marshal(r.Schema)
	if r.Timeout == 0 {
		r.Timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parent, r.Timeout)
	defer cancel()
	detectCLI()
	if _, mode := runTools(r); mode == "acceptEdits" && !cliFeatures.restricted {
		return fmt.Errorf("this Claude Code has no --restricted mode, which a run that edits files needs: update it")
	}
	args, extraEnv := claudeArgs(r, schema, cliFeatures.safeMode, cliFeatures.excludeDyn, cliFeatures.restricted)
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = r.Dir
	cmd.WaitDelay = 5 * time.Second // after a stop, don't hang on pipes a killed child left open
	cmd.Stdin = strings.NewReader(r.Prompt)
	cmd.Env = append(claudeEnv(), extraEnv...) // claudeEnv keeps GitHub tokens away from the model's process
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not start claude (is Claude Code installed?): %w", err)
	}
	var logf *os.File
	if r.Log != "" {
		logf, _ = os.OpenFile(r.Log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, privFile)
		defer logf.Close()
	}
	result, rl, lastRetry, lastText := scanStream(stdout, logf, r)
	werr := cmd.Wait()
	addStats(r.Stats, result, rl)
	if result != nil {
		recordSpend(result.TotalCostUSD, result.Usage.In+result.Usage.CacheRead+result.Usage.CacheWrite, result.Usage.Out)
	}
	if ctx.Err() == context.DeadlineExceeded {
		return &ModelError{Class: "other", Msg: fmt.Sprintf("timed out after %s", r.Timeout)} // the time is already spent: no retry
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	if result == nil {
		return &ModelError{Class: classifyResult(nil, rl, lastRetry), Msg: fmt.Sprintf("exited without a result (%v): %s", werr, strings.TrimSpace(stderr.String()+" "+lastText))}
	}
	if result.IsError || len(result.Structured) == 0 || string(result.Structured) == "null" {
		msg := strings.TrimSpace(result.Result)
		if msg == "" {
			msg = lastText
		}
		return &ModelError{Class: classifyResult(result, rl, lastRetry), Msg: strings.TrimSpace(result.Subtype + ": " + msg)}
	}
	return json.Unmarshal(result.Structured, out)
}

// scanStream reads stream-json events: the live feed, the rate-limit state, retries and the result line.
func scanStream(stdout io.Reader, logf *os.File, r ModelRun) (result *resultLine, rl *RateLimit, lastRetry, lastText string) {
	started := false
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if logf != nil {
			logf.Write(append(line, '\n'))
		}
		var ev struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			Error   string `json:"error"`
			Message struct {
				Content []struct {
					Type     string         `json:"type"`
					Name     string         `json:"name"`
					Text     string         `json:"text"`
					Thinking string         `json:"thinking"`
					Input    map[string]any `json:"input"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "assistant":
			if !started && r.Started != nil {
				r.Started()
			}
			started = true
			for _, c := range ev.Message.Content {
				if c.Type == "text" {
					lastText = c.Text
				}
				if r.Thought != nil && (c.Type == "text" || c.Type == "thinking") {
					if t := strings.TrimSpace(c.Text + c.Thinking); t != "" {
						r.Thought(t)
					}
				}
				if c.Type == "tool_use" && r.Activity != nil && c.Name != "StructuredOutput" {
					r.Activity(describeTool(c.Name, c.Input, r.Dir))
				}
			}
		case "rate_limit_event":
			if v := parseRateLimit(line); v != nil {
				v.At = time.Now().Format(time.RFC3339)
				rl = v
				lastRL.Store(v)
			}
		case "system":
			if ev.Subtype == "api_retry" {
				lastRetry = ev.Error
			}
		case "result":
			result = &resultLine{}
			json.Unmarshal(line, result)
		}
	}
	return
}

func describeTool(name string, in map[string]any, dir string) string {
	rel := func(p any) string {
		s, _ := p.(string)
		if s == "" {
			return "."
		}
		if !filepath.IsAbs(s) {
			return filepath.Clean(s)
		}
		if r, err := filepath.Rel(dir, s); err == nil && !strings.HasPrefix(r, "..") {
			return r
		}
		return filepath.Base(s)
	}
	switch name {
	case "Read":
		return "Read " + rel(in["file_path"])
	case "Grep":
		s := fmt.Sprintf("Grep %q", in["pattern"])
		if p, ok := in["path"]; ok {
			s += " in " + rel(p)
		}
		return s
	case "Glob":
		return fmt.Sprintf("Glob %v", in["pattern"])
	case "LS":
		return "List " + rel(in["path"])
	case "Edit", "Write":
		return name + " " + rel(in["file_path"])
	}
	return name
}
