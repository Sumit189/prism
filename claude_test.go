package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestClassifyResult(t *testing.T) {
	rejected := parseRateLimit([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1}}`))
	for _, c := range []struct {
		name  string
		res   *resultLine
		rl    *RateLimit
		retry string
		want  string
	}{
		{"rejected rate_limit_event", &resultLine{IsError: true, Subtype: "error_during_execution"}, rejected, "", "usage_limit"},
		{"429", &resultLine{IsError: true, APIErrorStatus: 429}, nil, "", "usage_limit"},
		{"api_retry rate_limit", nil, nil, "rate_limit", "usage_limit"},
		{"max turns", &resultLine{IsError: true, Subtype: "error_max_turns"}, nil, "", "max_turns"},
		{"max budget", &resultLine{IsError: true, Subtype: "error_max_budget_usd"}, nil, "", "max_budget"},
		{"structured retries", &resultLine{IsError: true, Subtype: "error_max_structured_output_retries"}, nil, "", "structured_retries"},
		{"529 overloaded", &resultLine{IsError: true, APIErrorStatus: 529, Result: "Overloaded"}, nil, "overloaded", "transient"},
		{"no result line", nil, nil, "", "transient"},
		// the old check was strings.Contains(msg, "limit"): a review that talks about rate limits is not a quota
		{"rate limit in text", &resultLine{IsError: true, Subtype: "success", Result: "Add a rate limit to this endpoint"}, nil, "", "other"},
	} {
		if got := classifyResult(c.res, c.rl, c.retry); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestParseRateLimitKeepsBothWindows(t *testing.T) {
	line := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","resetsAt":1796950800,"rateLimitType":"seven_day","utilization":0.81,"unifiedWindows":{"five_hour":{"utilization":0.35,"status":"allowed"},"seven_day":{"utilization":0.81,"status":"allowed_warning"}}}}`
	rl := parseRateLimit([]byte(line))
	if rl == nil || rl.Status != "allowed_warning" || rl.FiveHour != 0.35 || rl.SevenDay != 0.81 {
		t.Fatalf("rate limit = %+v", rl)
	}
	// scanStream keeps the last one globally, for the confirm rule at the next review start
	stream := line + "\n" + `{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]}}` + "\n" + `{"type":"result","subtype":"success","structured_output":{"a":1}}`
	started := 0
	res, got, _, _ := scanStream(strings.NewReader(stream), nil, ModelRun{Started: func() { started++ }})
	if res == nil || got == nil || lastRL.Load().SevenDay != 0.81 || started != 1 { // (lastRateLimit drops it once resetsAt has passed)
		t.Fatalf("scanStream: res=%v rl=%v started=%d", res, got, started)
	}
	if usageWarning(got) == "" || needsConfirm("", got) != "" || needsConfirm("", &RateLimit{SevenDay: 0.91}) == "" || needsConfirm("deep", nil) == "" {
		t.Error("usage warning / confirm thresholds")
	}
}

func TestClaudeArgs(t *testing.T) {
	schema, _ := json.Marshal(verdictSchema)
	args, env := claudeArgs(ModelRun{Model: "sonnet", Effort: "medium", MaxTurns: 30, MaxBudgetUSD: 1.5, AddDirs: []string{"/ctx"}}, schema, true, true, false)
	joined := strings.Join(args, " ")
	for _, want := range []string{"--model sonnet", "--effort medium", "--max-budget-usd 1.50", "--max-turns 30", "--safe-mode",
		"--exclude-dynamic-system-prompt-sections", "--add-dir /ctx", "--tools Read,Grep,Glob", "--setting-sources user"} {
		if !strings.Contains(joined, want) {
			t.Errorf("args missing %q: %s", want, joined)
		}
	}
	if i := slices.Index(args, "--append-system-prompt"); i < 0 || args[i+1] != untrustedDataRule {
		t.Errorf("the untrusted-data rule isn't in the system prompt: %s", joined)
	}
	if len(env) != 0 {
		t.Errorf("safe mode needs no env: %v", env)
	}
	args, env = claudeArgs(ModelRun{MaxTurns: 1}, schema, false, false, false)
	if !slices.Contains(args, "--disable-slash-commands") || !slices.Contains(env, "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1") || slices.Contains(args, "--effort") {
		t.Errorf("fallback hardening: %v %v", args, env)
	}
	if i := slices.Index(args, "--model"); args[i+1] != model {
		t.Errorf("default model = %s", args[i+1])
	}
}

func TestRunStatsFromResultLine(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","rateLimitType":"seven_day","utilization":0.82,"unifiedWindows":{"five_hour":{"utilization":0.4},"seven_day":{"utilization":0.82}}}}`,
		`{"type":"result","subtype":"success","is_error":false,"num_turns":64,"duration_ms":351000,"duration_api_ms":288824,"total_cost_usd":2.0585576,"api_error_status":null,` +
			`"usage":{"input_tokens":84,"cache_creation_input_tokens":110501,"cache_read_input_tokens":3242468,"output_tokens":26286},` +
			`"modelUsage":{"claude-haiku-4-5":{"costUSD":0.01},"claude-opus-5-5":{"costUSD":2.0485576}},"structured_output":{"ok":true}}`,
	}, "\n")
	res, rl, _, _ := scanStream(strings.NewReader(stream), nil, ModelRun{})
	st := &RunStats{Pass: "review", Model: "opus"}
	addStats(st, res, rl)
	if st.Turns != 64 || st.DurationMS != 351000 || st.APIMS != 288824 || st.CostUSD != 2.0585576 || st.Subtype != "success" || st.Model != "claude-opus-5-5" {
		t.Errorf("stats = %+v", st)
	}
	if st.Tokens.In != 84 || st.Tokens.Out != 26286 || st.Tokens.CacheRead != 3242468 || st.Tokens.CacheWrite != 110501 {
		t.Errorf("tokens = %+v", st.Tokens)
	}
	if st.RateLimit == nil || st.RateLimit.SevenDay != 0.82 || st.RateLimit.Status != "allowed_warning" {
		t.Errorf("rate limit = %+v", st.RateLimit)
	}
	addStats(st, res, nil) // a retried run adds up: both attempts were spent
	if st.Turns != 128 || st.Tokens.Out != 2*26286 {
		t.Errorf("retry sum = %+v", st)
	}
	addStats(nil, res, rl) // no Stats requested: no panic
}

// Interactive Claude runs share a small cap: with every slot busy, the review chat and the explainer
// answer 429 at once instead of starting another CLI process, and finished runs give their slot back.
func TestInteractiveRunsCapped(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	oldRun, oldHead := runModel, prHead
	t.Cleanup(func() { runModel, prHead = oldRun, oldHead })
	headDir := t.TempDir()
	prHead = func(string, string, int, string) (string, error) { return headDir, nil }
	gate, entered := make(chan struct{}), make(chan struct{}, maxInteractiveRuns)
	runModel = func(_ context.Context, r ModelRun, out any) error {
		entered <- struct{}{}
		<-gate
		return json.Unmarshal([]byte(`{"answer":"ok"}`), out)
	}
	putReview(t, &Review{ID: "cap1", Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 5, HeadSHA: "abc"}})
	var wg sync.WaitGroup
	codes := make(chan int, maxInteractiveRuns)
	for i := range maxInteractiveRuns { // one review each: a review's chat answers one message at a time
		id := fmt.Sprintf("capq%d", i)
		putReview(t, &Review{ID: id, Status: "done", PR: PRInfo{Owner: "acme", Repo: "api", Number: 50 + i, HeadSHA: "abc"}})
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- do(t, h, "POST", "/api/reviews/"+id+"/chat", `{"message":"why?"}`, tok).Code
		}()
	}
	for range maxInteractiveRuns {
		<-entered
	}
	for _, p := range []string{"/api/reviews/cap1/chat", "/api/reviews/cap1/explain"} {
		if w := do(t, h, "POST", p, `{"message":"and?"}`, tok); w.Code != 429 || !strings.Contains(w.Body.String(), "busy") {
			t.Fatalf("%s with every slot busy: %d %s", p, w.Code, w.Body)
		}
	}
	close(gate)
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != 200 {
			t.Fatalf("a run within the cap failed: %d", c)
		}
	}
	if w := do(t, h, "POST", "/api/reviews/cap1/chat", `{"message":"again?"}`, tok); w.Code != 200 {
		t.Fatalf("slots not given back: %d %s", w.Code, w.Body)
	}
	if len(interactiveRuns) != 0 {
		t.Fatalf("%d slots still held", len(interactiveRuns))
	}
}

// A blip retried in place gets only what is left of the run's money cap: a try that spent and then failed spent it.
func TestClaudeRetryKeepsBudget(t *testing.T) {
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	script := "#!/bin/sh\n[ \"$1\" = --help ] && exit 0\necho \"$@\" >> " + args + "\n" +
		`echo '{"type":"result","is_error":true,"subtype":"error_during_execution","api_error_status":529,"result":"Overloaded","total_cost_usd":0.6}'` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	st := &RunStats{}
	err := runClaudeReal(context.Background(), ModelRun{Prompt: "p", Dir: dir, MaxBudgetUSD: 1, Stats: st}, &struct{}{})
	b, _ := os.ReadFile(args)
	runs := strings.Split(strings.TrimSpace(string(b)), "\n")
	if errClass(err) != "max_budget" || len(runs) != 2 || !strings.Contains(runs[0], "--max-budget-usd 1.00") || !strings.Contains(runs[1], "--max-budget-usd 0.40") {
		t.Fatalf("retries: %v\n%s", err, b)
	}
}

// A required field sent as null is no answer: "checks": null must not pass the verdict schema (decide would read it as
// an old verdict and take "confirmed" on trust).
func TestValidAnswerRejectsNullRequired(t *testing.T) {
	verdictSchema, err := normalizeSchema(verdictSchema) // as the loop hands it over
	if err != nil {
		t.Fatal(err)
	}
	bad := `{"reason":"looks right","checks":null,"verdict":"confirmed","confidence":0.9}`
	if _, err := validAnswer(json.RawMessage(bad), verdictSchema); err == nil || !strings.Contains(err.Error(), "must not be null") {
		t.Fatalf("null checks accepted: %v", err)
	}
	ok := `{"reason":"r","checks":{"present":{"answer":"yes","ref":"a.go:1"},"introduced":{"answer":"yes","ref":"a.go:1"},"reachable":{"answer":"yes","ref":"a.go:1"},"impact":{"answer":"yes","ref":"a.go:1"}},"verdict":"confirmed","confidence":0.9,"corrected_line":null}`
	if _, err := validAnswer(json.RawMessage(ok), verdictSchema); err != nil {
		t.Fatalf("a full verdict refused: %v", err)
	}
	unproven := strings.Replace(ok, `"impact":{"answer":"yes"`, `"impact":{"answer":"unproven"`, 1)
	if _, err := validAnswer(json.RawMessage(unproven), verdictSchema); err != nil {
		t.Fatalf("impact unproven refused: %v", err)
	}
	if _, err := validAnswer(json.RawMessage(strings.Replace(ok, `"answer":"yes"`, `"answer":"unproven"`, 1)), verdictSchema); err == nil {
		t.Fatal("only impact may be unproven, present was accepted")
	}
}

// On an API provider a hand-started model run is a goroutine and an HTTP call: no interactive cap, a fourth person
// isn't turned away.
func TestInteractiveCapOnlyForClaudeCode(t *testing.T) {
	testHome(t)
	if err := updateSettings(func(s *Settings) { s.Provider.Name = provAnthropic }); err != nil {
		t.Fatal(err)
	}
	var rel []func()
	for i := range maxInteractiveRuns + 2 {
		r, err := startInteractive()
		if err != nil {
			t.Fatalf("run %d refused: %v", i+1, err)
		}
		rel = append(rel, r)
	}
	for _, r := range rel {
		r()
	}
}
