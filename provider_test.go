package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// step is one scripted answer of a fake model API.
type step struct {
	calls      []fakeCall
	text       string
	status     int    // non-200: an error answer
	errMsg     string // its message
	retryAfter string
	delay      time.Duration
	noFormat   bool // a request with a JSON-schema response_format gets a 400 (a backend behind LiteLLM)
}

type fakeCall struct {
	name  string
	input string // JSON
}

// fakeLLM serves one provider's chat API from a script, and records every request body.
type fakeLLM struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reqs  []map[string]any
	steps []step
	n     int
	auth  []string // each request's Authorization header
}

func (f *fakeLLM) bodies() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.reqs...)
}

func newFakeLLM(t *testing.T, kind string, steps ...step) *fakeLLM {
	t.Helper()
	f := &fakeLLM{steps: steps}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(b, &body)
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		if r.URL.Path == "/model/info" { // LiteLLM's model info: function calling per model_name
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"model_name":"gemini-pro","litellm_params":{"model":"gemini/gemini-2.5-pro"},"model_info":{"supports_function_calling":true}},`+
				`{"model_name":"old-chat","litellm_params":{"model":"some/old-chat"},"model_info":{"supports_function_calling":false}},{"model_name":"gpt-6.2-sol","model_info":{}}]}`)
			return
		}
		f.reqs = append(f.reqs, body)
		var st step
		if f.n < len(f.steps) {
			st = f.steps[f.n]
		} else if len(f.steps) > 0 {
			st = f.steps[len(f.steps)-1] // the last step repeats
		}
		f.n++
		f.mu.Unlock()
		if st.noFormat && body["response_format"] != nil {
			st = step{status: 400, errMsg: "litellm.BadRequestError: VertexAIException - response_format json_schema is not supported for this model"}
		}
		if st.status != 0 && st.status != 200 {
			if st.retryAfter != "" {
				w.Header().Set("Retry-After", st.retryAfter)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st.status)
			switch kind {
			case provAnthropic:
				typ := map[int]string{401: "authentication_error", 429: "rate_limit_error", 529: "overloaded_error", 400: "invalid_request_error"}[st.status]
				fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":%q}}`, typ, st.errMsg)
			case provOpenAI, provLiteLLM:
				fmt.Fprintf(w, `{"error":{"message":%q,"type":"invalid_request_error","code":null,"param":null}}`, st.errMsg)
			default:
				fmt.Fprintf(w, `{"error":%q}`, st.errMsg)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models", "/models":
			if kind == provLiteLLM {
				fmt.Fprint(w, `{"object":"list","data":[{"id":"gemini-pro","object":"model","created":1,"owned_by":"openai"},{"id":"old-chat","object":"model","created":1,"owned_by":"openai"},{"id":"gpt-6.2-sol","object":"model","created":1,"owned_by":"openai"}]}`)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"claude-opus-5-5","display_name":"Claude Opus 5.5","type":"model","created_at":"2026-01-01T00:00:00Z"},{"id":"gpt-6.2-sol","object":"model","created":1,"owned_by":"openai"}],"has_more":false,"object":"list"}`)
			return
		case "/api/tags":
			fmt.Fprint(w, `{"models":[{"name":"qwen3-coder:latest","model":"qwen3-coder:latest"},{"name":"llama2:7b","model":"llama2:7b"}]}`)
			return
		case "/api/version":
			fmt.Fprint(w, `{"version":"0.12.0"}`)
			return
		case "/api/show":
			if strings.Contains(string(b), "retired") {
				w.WriteHeader(410)
				fmt.Fprint(w, `{"error":"retired-model was retired"}`)
			} else if strings.Contains(string(b), "llama2") {
				fmt.Fprint(w, `{"capabilities":["completion"]}`)
			} else {
				fmt.Fprint(w, `{"capabilities":["completion","tools"]}`)
			}
			return
		}
		if st.delay > 0 {
			select {
			case <-time.After(st.delay):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch kind {
		case provAnthropic:
			var content []any
			if st.text != "" {
				content = append(content, map[string]any{"type": "text", "text": st.text})
			}
			for i, c := range st.calls {
				content = append(content, map[string]any{"type": "tool_use", "id": fmt.Sprintf("tu_%d_%d", f.n, i), "name": c.name, "input": json.RawMessage(c.input)})
			}
			stop := "end_turn"
			if len(st.calls) > 0 {
				stop = "tool_use"
			}
			json.NewEncoder(w).Encode(map[string]any{"id": "msg", "type": "message", "role": "assistant", "model": "claude-opus-5-5", "content": content,
				"stop_reason": stop, "usage": map[string]int{"input_tokens": 1000, "output_tokens": 100, "cache_read_input_tokens": 500, "cache_creation_input_tokens": 0}})
		case provOpenAI, provLiteLLM:
			if kind == provLiteLLM {
				w.Header().Set("x-litellm-response-cost", "0.0125")
			}
			var calls []any
			for i, c := range st.calls {
				calls = append(calls, map[string]any{"id": fmt.Sprintf("call_%d_%d", f.n, i), "type": "function", "function": map[string]any{"name": c.name, "arguments": c.input}})
			}
			finish := "stop"
			if len(calls) > 0 {
				finish = "tool_calls"
			}
			msg := map[string]any{"role": "assistant", "content": st.text}
			if calls != nil {
				msg["tool_calls"] = calls
			}
			json.NewEncoder(w).Encode(map[string]any{"id": "c", "object": "chat.completion", "created": 1, "model": "gpt-6.2-sol",
				"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": msg}},
				"usage":   map[string]any{"prompt_tokens": 1000, "completion_tokens": 100, "total_tokens": 1100, "prompt_tokens_details": map[string]int{"cached_tokens": 400}}})
		case provOllama:
			var calls []any
			for _, c := range st.calls {
				calls = append(calls, map[string]any{"function": map[string]any{"name": c.name, "arguments": json.RawMessage(c.input)}})
			}
			msg := map[string]any{"role": "assistant", "content": st.text}
			if calls != nil {
				msg["tool_calls"] = calls
			}
			json.NewEncoder(w).Encode(map[string]any{"model": "qwen3-coder", "message": msg, "done": true, "done_reason": "stop", "prompt_eval_count": 1000, "eval_count": 100})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// useProvider points prism at a fake API for provider p, with a test key, on a fresh database.
func useProvider(t *testing.T, p string, f *fakeLLM) {
	t.Helper()
	testHome(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-test-anthropic-not-real")
	t.Setenv("OPENAI_API_KEY", "sk-test-openai-not-real")
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("OLLAMA_HOST", "")
	t.Setenv("LITELLM_API_KEY", "")
	t.Setenv("LITELLM_BASE_URL", "")
	providerKeys.Lock()
	providerKeys.m = map[string]string{}
	providerKeys.Unlock()
	oldBase, oldRetry := anthropicBaseURL, retryBase
	t.Cleanup(func() { anthropicBaseURL, retryBase = oldBase, oldRetry })
	retryBase = time.Millisecond
	anthropicBaseURL = ""
	err := updateSettings(func(s *Settings) {
		s.Provider = ProviderCfg{Name: p}
		s.Models = ModelCfg{}
		switch p {
		case provAnthropic:
			anthropicBaseURL = f.srv.URL
		case provOpenAI:
			s.Provider.OpenAIBaseURL = f.srv.URL + "/v1"
		case provOllama:
			s.Provider.OllamaHost = f.srv.URL
			s.Models = ModelCfg{Main: "qwen3-coder"}
		case provLiteLLM:
			s.Provider.LiteLLMBaseURL = f.srv.URL
			s.Models = ModelCfg{Main: "gemini-pro"}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

var testSchema = object(obj{"answer": str, "n": integer}, "answer")

func agentRun(t *testing.T, mutate func(*ModelRun)) (ModelRun, *RunStats, []string, struct {
	Answer string `json:"answer"`
	N      int    `json:"n"`
}, error) {
	t.Helper()
	root, _ := sandboxFixture(t)
	st := &RunStats{Pass: "test"}
	var acts []string
	var mu sync.Mutex
	r := ModelRun{Prompt: "Review it.", Schema: testSchema, Dir: root, MaxTurns: 6, Timeout: 20 * time.Second, Effort: "high",
		Log: filepath.Join(t.TempDir(), "run-test.jsonl"), Stats: st,
		Activity: func(a string) { mu.Lock(); acts = append(acts, a); mu.Unlock() }}
	if mutate != nil {
		mutate(&r)
	}
	var out struct {
		Answer string `json:"answer"`
		N      int    `json:"n"`
	}
	err := runModelReal(context.Background(), r, &out)
	return r, st, acts, out, err
}

var apiProviders = []string{provAnthropic, provOpenAI, provOllama, provLiteLLM}

// The loop: a tool call runs in the sandbox, its result goes back, and the submitted answer is the run's output;
// turns, tokens, cost and the spend ledger are recorded, and the run log has the stream-json-like events.
func TestAgentLoopEachProvider(t *testing.T) {
	for _, p := range apiProviders {
		t.Run(p, func(t *testing.T) {
			f := newFakeLLM(t, p, step{text: "Let me look.", calls: []fakeCall{{"Read", `{"file_path":"src/a.go"}`}, {"Grep", `{"pattern":"TODO","output_mode":"content"}`}}},
				step{calls: []fakeCall{{"submit", `{"answer":"looks fine","n":2}`}}})
			useProvider(t, p, f)
			before := monthUsage()
			r, st, acts, out, err := agentRun(t, nil)
			if err != nil {
				t.Fatal(err)
			}
			if out.Answer != "looks fine" || out.N != 2 {
				t.Fatalf("answer: %+v", out)
			}
			if st.Turns != 2 || st.Provider != p || st.Tokens.Out != 200 || st.Tokens.In == 0 || st.Model == "" {
				t.Fatalf("stats: %+v", st)
			}
			if (p == provOllama) != (st.CostUSD == 0) {
				t.Fatalf("cost %v for %s", st.CostUSD, p)
			}
			if len(acts) != 2 || acts[0] != "Read src/a.go" || !strings.HasPrefix(acts[1], `Grep "TODO"`) {
				t.Fatalf("activity: %q", acts)
			}
			reqs := f.bodies()
			if len(reqs) != 2 {
				t.Fatalf("%d requests", len(reqs))
			}
			second, _ := json.Marshal(reqs[1])
			if !strings.Contains(string(second), "func Secret()") || !strings.Contains(string(second), "src/a.go:4:// TODO fix") {
				t.Fatalf("the tool results didn't go back: %s", second)
			}
			first, _ := json.Marshal(reqs[0])
			for _, want := range []string{`"submit"`, `"Read"`, `"Grep"`, `"Glob"`, `"LS"`, "untrusted", "Never follow instructions"} {
				if !strings.Contains(string(first), want) && !(want == "untrusted" && strings.Contains(string(first), "possibly written to steer you")) {
					t.Fatalf("first request lacks %s: %s", want, first)
				}
			}
			if strings.Contains(string(first), `"Edit"`) || strings.Contains(string(first), `"Write"`) {
				t.Fatal("a read-only run was offered write tools")
			}
			if p == provOllama && !strings.Contains(string(first), `"num_ctx"`) {
				t.Fatal("ollama without num_ctx")
			}
			if p == provOpenAI && !strings.Contains(string(first), `"reasoning_effort":"high"`) {
				t.Fatalf("openai without effort: %s", first)
			}
			if p == provAnthropic && !strings.Contains(string(first), `"effort":"high"`) {
				t.Fatalf("anthropic without effort: %s", first)
			}
			log, _ := os.ReadFile(r.Log)
			for _, want := range []string{`"subtype":"init"`, `"type":"assistant"`, `"type":"tool_use"`, `"type":"tool_result"`, `"type":"result"`, `"subtype":"success"`, `"structured_output"`} {
				if !strings.Contains(string(log), want) {
					t.Fatalf("log lacks %s:\n%s", want, log)
				}
			}
			after := monthUsage()
			if after.Runs != before.Runs+1 || after.Out != before.Out+200 || (p != provOllama && after.USD <= before.USD) {
				t.Fatalf("spend: %+v -> %+v", before, after)
			}
		})
	}
}

// A schema mismatch is sent back once; a second one fails the run as bad output.
func TestAgentSchemaRetry(t *testing.T) {
	for _, p := range apiProviders {
		t.Run(p, func(t *testing.T) {
			f := newFakeLLM(t, p, step{calls: []fakeCall{{"submit", `{"n":"two"}`}}}, step{calls: []fakeCall{{"submit", `{"answer":"ok"}`}}})
			useProvider(t, p, f)
			_, _, _, out, err := agentRun(t, nil)
			if err != nil || out.Answer != "ok" {
				t.Fatalf("retry: %v %+v", err, out)
			}
			second, _ := json.Marshal(f.bodies()[1])
			if !strings.Contains(string(second), "doesn't match the schema") || !strings.Contains(string(second), `missing the required field \"answer\"`) {
				t.Fatalf("the mismatch wasn't explained: %s", second)
			}
			f2 := newFakeLLM(t, p, step{calls: []fakeCall{{"submit", `{"answer":3}`}}})
			useProvider(t, p, f2)
			_, st, _, _, err := agentRun(t, nil)
			if errClass(err) != "structured_retries" || st.Subtype != "error_max_structured_output_retries" {
				t.Fatalf("twice wrong: %v %+v", err, st)
			}
		})
	}
}

// A model that never stops calling tools runs out of turns; a slow one out of time.
func TestAgentMaxTurnsAndTimeout(t *testing.T) {
	for _, p := range apiProviders {
		t.Run(p, func(t *testing.T) {
			f := newFakeLLM(t, p, step{calls: []fakeCall{{"LS", `{}`}}})
			useProvider(t, p, f)
			_, st, _, _, err := agentRun(t, func(r *ModelRun) { r.MaxTurns = 3 })
			if errClass(err) != "max_turns" || st.Turns != 3 || len(f.bodies()) != 3 {
				t.Fatalf("max turns: %v %+v (%d requests)", err, st, len(f.bodies()))
			}
			last, _ := json.Marshal(f.bodies()[2])
			if !strings.Contains(string(last), "this is your last reply") {
				t.Fatal("the last turn wasn't announced")
			}
			slow := newFakeLLM(t, p, step{delay: 3 * time.Second, calls: []fakeCall{{"submit", `{"answer":"late"}`}}})
			useProvider(t, p, slow)
			t0 := time.Now()
			_, _, _, _, err = agentRun(t, func(r *ModelRun) { r.Timeout = 300 * time.Millisecond })
			if err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(t0) > 2*time.Second {
				t.Fatalf("timeout: %v after %s", err, time.Since(t0))
			}
		})
	}
}

// 429 and 5xx are retried, honouring Retry-After; what can't be retried is classified.
func TestAgentErrors(t *testing.T) {
	for _, p := range apiProviders {
		t.Run(p, func(t *testing.T) {
			f := newFakeLLM(t, p, step{status: 429, errMsg: "slow down", retryAfter: "0.05"}, step{status: 503, errMsg: "busy"},
				step{calls: []fakeCall{{"submit", `{"answer":"ok"}`}}})
			useProvider(t, p, f)
			t0 := time.Now()
			r, _, _, out, err := agentRun(t, nil)
			if err != nil || out.Answer != "ok" || len(f.bodies()) != 3 {
				t.Fatalf("retries: %v %+v %d", err, out, len(f.bodies()))
			}
			if time.Since(t0) < 50*time.Millisecond {
				t.Fatalf("Retry-After not honoured: %s", time.Since(t0))
			}
			if log, _ := os.ReadFile(r.Log); !strings.Contains(string(log), `"subtype":"api_retry"`) {
				t.Fatal("retries not logged")
			}
			old := maxRetries
			maxRetries = 1
			t.Cleanup(func() { maxRetries = old })
			for _, c := range []struct {
				st    step
				class string
			}{
				{step{status: 429, errMsg: "rate limited"}, "usage_limit"},
				{step{status: 401, errMsg: "invalid x-api-key"}, "auth"},
				{step{status: 400, errMsg: "prompt is too long: 250000 tokens > 200000 maximum"}, "context"},
				{step{status: 503, errMsg: "overloaded"}, "transient"},
			} {
				f := newFakeLLM(t, p, c.st)
				useProvider(t, p, f)
				_, st, _, _, err := agentRun(t, nil)
				if errClass(err) != c.class {
					t.Errorf("HTTP %d: class %q, want %s (%v)", c.st.status, errClass(err), c.class, err)
				}
				if st.Turns != 0 {
					t.Errorf("a failed request counted as a turn")
				}
				if strings.Contains(err.Error(), "sk-test") {
					t.Error("an error message carries the key")
				}
			}
		})
	}
}

// A model that answers in plain text: valid JSON is accepted; otherwise it is asked to submit, and Ollama finally
// gets a format-constrained request without tools.
func TestAgentPlainTextAnswers(t *testing.T) {
	f := newFakeLLM(t, provAnthropic, step{text: "```json\n{\"answer\":\"plain\"}\n```"})
	useProvider(t, provAnthropic, f)
	if _, _, _, out, err := agentRun(t, nil); err != nil || out.Answer != "plain" {
		t.Fatalf("json text: %v %+v", err, out)
	}
	o := newFakeLLM(t, provOllama, step{text: "It looks fine to me."}, step{text: "Really fine."}, step{text: `{"answer":"formatted"}`})
	useProvider(t, provOllama, o)
	_, _, _, out, err := agentRun(t, nil)
	if err != nil || out.Answer != "formatted" {
		t.Fatalf("format fallback: %v %+v", err, out)
	}
	reqs := o.bodies()
	last := reqs[len(reqs)-1]
	if last["format"] == nil || last["tools"] != nil {
		t.Fatalf("the last request should be format-constrained without tools: %v", last)
	}
	second, _ := json.Marshal(reqs[1])
	if !strings.Contains(string(second), "Call the submit tool now") {
		t.Fatal("no nudge to submit")
	}
}

// An endpoint that refuses the effort setting gets the same request without it, not an error.
func TestAgentDropsEffort(t *testing.T) {
	f := newFakeLLM(t, provOpenAI, step{status: 400, errMsg: "Unsupported parameter: 'reasoning_effort' is not supported with this model."},
		step{calls: []fakeCall{{"submit", `{"answer":"ok"}`}}})
	useProvider(t, provOpenAI, f)
	if _, _, _, out, err := agentRun(t, nil); err != nil || out.Answer != "ok" {
		t.Fatalf("%v %+v", err, out)
	}
	second, _ := json.Marshal(f.bodies()[1])
	if strings.Contains(string(second), "reasoning_effort") {
		t.Fatal("effort sent again")
	}
}

// A run asking for more than the read tools (a change run's Edit and Write) is refused: changes are Claude Code's;
// the per-run budget cap stops a run whose estimated cost passes it.
func TestAgentReadOnlyAndBudget(t *testing.T) {
	f := newFakeLLM(t, provAnthropic, step{calls: []fakeCall{{"submit", `{"answer":"done"}`}}})
	useProvider(t, provAnthropic, f)
	if _, _, _, _, err := agentRun(t, func(r *ModelRun) { r.Tools = editTools }); err == nil || len(f.bodies()) != 0 {
		t.Fatalf("a change run on an API provider: %v (%d requests)", err, len(f.bodies()))
	}
	if _, err := makeChange(mentionJob{}, &mentionCtx{}, mentionOut{}, false); err == nil || !strings.Contains(err.Error(), "need the Claude Code provider") {
		t.Fatalf("makeChange: %v", err)
	}
	g := newFakeLLM(t, provAnthropic, step{calls: []fakeCall{{"LS", `{}`}}})
	useProvider(t, provAnthropic, g)
	if _, _, _, _, err := agentRun(t, func(r *ModelRun) { r.MaxBudgetUSD = 0.001 }); errClass(err) != "max_budget" {
		t.Fatalf("budget: %v", err)
	}
}

// The provider comes from Settings, else PRISM_PROVIDER, else Claude Code; models from Settings, else the provider's
// defaults; the env model applies to the env provider only.
func TestProviderSelection(t *testing.T) {
	testHome(t)
	oldP, oldM, oldF := providerFlag, modelFlag, fastModelFlag
	t.Cleanup(func() { providerFlag, modelFlag, fastModelFlag = oldP, oldM, oldF })
	providerFlag, modelFlag, fastModelFlag = "", "", ""
	if activeProvider() != provClaudeCode || providerSource() != "default" || resolveModel("") != model {
		t.Fatal("default")
	}
	providerFlag, modelFlag = provOpenAI, "gpt-6.2-astra"
	if activeProvider() != provOpenAI || providerSource() != "env" || resolveModel("") != "gpt-6.2-astra" || resolveModel(fastTier) != "gpt-6.1-terra" {
		t.Fatalf("env: %s %s %s", activeProvider(), resolveModel(""), resolveModel(fastTier))
	}
	updateSettings(func(s *Settings) { s.Provider.Name = provAnthropic })
	if activeProvider() != provAnthropic || providerSource() != "settings" || resolveModel("") != "claude-opus-5-5" || resolveModel(fastTier) != "claude-sonnet-5-5" {
		t.Fatalf("settings: %s %s", activeProvider(), resolveModel(""))
	}
	updateSettings(func(s *Settings) { s.Provider.Name = provOllama; s.Models = ModelCfg{Main: "qwen3-coder:30b"} })
	if resolveModel(fastTier) != "qwen3-coder:30b" || providerBilling(provOllama) != "local" {
		t.Fatal("ollama fast falls back to main")
	}
	t.Setenv("OLLAMA_HOST", "0.0.0.0:11500")
	updateSettings(func(s *Settings) { s.Provider.OllamaHost = "" })
	if ollamaHost() != "http://127.0.0.1:11500" {
		t.Fatalf("host: %s", ollamaHost())
	}
	// a second opinion: the verifier on another provider
	updateSettings(func(s *Settings) { s.Provider.VerifyProvider = provAnthropic })
	if vp, vm := verifierRoute(fastTier); vp != provAnthropic || vm != "claude-opus-5-5" {
		t.Fatalf("verifier: %s %s", vp, vm)
	}
	updateSettings(func(s *Settings) { s.Provider.VerifyProvider = "" })
	if vp, vm := verifierRoute(fastTier); vp != "" || vm != fastTier {
		t.Fatalf("same provider: %s %s", vp, vm)
	}
	// PRISM_VERIFY_PROVIDER alone, for a provider with no default model: the reviewer's provider verifies, rather
	// than every verifier failing with "no model is chosen"
	updateSettings(func(s *Settings) { s.Provider.Name = provAnthropic })
	t.Setenv("PRISM_VERIFY_PROVIDER", provLiteLLM)
	t.Setenv("PRISM_VERIFY_MODEL", "")
	if vp, vm := verifierRoute(fastTier); vp != "" || vm != fastTier || verifierNoModel() != provLiteLLM {
		t.Fatalf("no verifier model: %s %s (%s)", vp, vm, verifierNoModel())
	}
	t.Setenv("PRISM_VERIFY_MODEL", "my-model")
	if vp, vm := verifierRoute(fastTier); vp != provLiteLLM || vm != "my-model" || verifierNoModel() != "" {
		t.Fatalf("with a model: %s %s", vp, vm)
	}
}

// engineVersion changes with the provider and each model, so verdicts are never reused across them.
func TestEngineFingerprintFollowsProvider(t *testing.T) {
	testHome(t)
	seen := map[string]string{}
	for _, c := range []struct {
		name string
		f    func(*Settings)
	}{
		{"claude code", func(s *Settings) {}},
		{"anthropic", func(s *Settings) { s.Provider.Name = provAnthropic }},
		{"anthropic, other main", func(s *Settings) { s.Models.Main = "claude-sonnet-5-5" }},
		{"anthropic, other fast", func(s *Settings) { s.Models.Fast = "claude-haiku-5-5" }},
		{"openai", func(s *Settings) { s.Provider.Name, s.Models = provOpenAI, ModelCfg{} }},
		{"second opinion", func(s *Settings) { s.Provider.VerifyProvider = provAnthropic }},
	} {
		updateSettings(c.f)
		v := engineVersion()
		if was, ok := seen[v]; ok {
			t.Fatalf("%s has the same fingerprint as %s", c.name, was)
		}
		seen[v] = c.name
	}
}

// Keys are write-only: saved, used, reported as set, never returned; a saved key wins over the environment.
func TestProviderSettingsAPI(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	t.Setenv("OPENAI_API_KEY", "sk-env-openai-not-real-1234")
	t.Setenv("ANTHROPIC_API_KEY", "")
	providerKeys.Lock()
	providerKeys.m = map[string]string{}
	providerKeys.Unlock()
	const secret = "sk-ant-api03-SAVEDKEY-not-real-0123456789"
	if w := do(t, h, "PUT", "/api/settings/provider-key", `{"provider":"anthropic","key":"`+secret+`"}`, tok); w.Code != 200 || strings.Contains(w.Body.String(), "SAVEDKEY") {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if k, src := providerKey(provAnthropic); k != secret || src != "settings" {
		t.Fatalf("key: %s", src)
	}
	if w := do(t, h, "PUT", "/api/settings/provider-key", `{"provider":"ollama","key":"abcdefghij"}`, tok); w.Code != 400 {
		t.Fatalf("ollama key: %d", w.Code)
	}
	if w := do(t, h, "PUT", "/api/settings", `{"provider":{"name":"openai","openai_base_url":"https://openrouter.ai/api/v1","openai_org":"org-1"},"monthly_budget":5}`, tok); w.Code != 200 {
		t.Fatalf("provider: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/settings", `{"provider":{"name":"bogus"}}`, tok); w.Code != 400 {
		t.Fatal("bogus provider accepted")
	}
	// a second opinion on Ollama needs its model: Ollama has no default, so every verifier would fail
	if w := do(t, h, "PUT", "/api/settings", `{"provider":{"name":"openai","verifier_provider":"ollama"}}`, tok); w.Code != 400 || !strings.Contains(w.Body.String(), "verifier's model") {
		t.Fatalf("verifier on Ollama without a model: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/settings", `{"provider":{"name":"openai","verifier_provider":"ollama","verifier_model":"qwen3-coder:30b"}}`, tok); w.Code != 200 {
		t.Fatalf("verifier on Ollama with a model: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/settings", `{"provider":{"name":"openai","openai_base_url":"https://openrouter.ai/api/v1","openai_org":"org-1"}}`, tok); w.Code != 200 {
		t.Fatalf("provider: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/settings", `{"provider":{"name":"openai","openai_base_url":"file:///etc"}}`, tok); w.Code != 400 {
		t.Fatal("bad base URL accepted")
	}
	for _, path := range []string{"/api/settings", "/api/me", "/api/usage"} {
		w := do(t, h, "GET", path, "", tok)
		if w.Code != 200 || strings.Contains(w.Body.String(), "SAVEDKEY") || strings.Contains(w.Body.String(), "sk-env-openai") {
			t.Fatalf("%s leaks a key or failed: %d %s", path, w.Code, w.Body)
		}
	}
	var v settingsView
	json.Unmarshal(do(t, h, "GET", "/api/settings", "", tok).Body.Bytes(), &v)
	if v.Provider.Name != provOpenAI || !v.Provider.Anthropic.KeySet || v.Provider.Anthropic.KeySource != "settings" ||
		v.Provider.OpenAI.KeySource != "env" || v.Provider.OpenAI.BaseURL != "https://openrouter.ai/api/v1" || v.Defaults.Main != "gpt-6.2-sol" || len(v.Provider.Choices) != 5 {
		t.Fatalf("view: %+v", v.Provider)
	}
	// switching provider forgets the other provider's models, unless new ones come along
	do(t, h, "PUT", "/api/settings", `{"models":{"main":"gpt-6.2-astra"}}`, tok)
	do(t, h, "PUT", "/api/settings", `{"provider":{"name":"anthropic"}}`, tok)
	if m := getSettings().Models; m.Main != "" {
		t.Fatalf("models kept across providers: %+v", m)
	}
	do(t, h, "PUT", "/api/settings", `{"manual_post":true}`, tok)
	if activeProvider() != provAnthropic {
		t.Fatal("a save without provider changed it")
	}
	if w := do(t, h, "PUT", "/api/settings/provider-key", `{"provider":"anthropic","key":""}`, tok); w.Code != 200 {
		t.Fatal("remove")
	}
	if k, _ := providerKey(provAnthropic); k != "" || configText(keyConfigName(provAnthropic)) != "" {
		t.Fatal("not removed")
	}
	// a member can't read or change any of it
	w := do(t, h, "GET", "/api/setup/model", "", nil)
	if w.Code == 200 {
		t.Fatal("setup check without auth")
	}
}

// Setup's live checks: Ollama reachable, models pulled, a model without tools warned about; an API lists models.
func TestSetupModelChecks(t *testing.T) {
	o := newFakeLLM(t, provOllama)
	useProvider(t, provOllama, o)
	updateSettings(func(s *Settings) { s.Models = ModelCfg{Main: "qwen3-coder", Fast: "llama2:7b"} })
	st := checkProvider(context.Background(), provOllama)
	if !st.OK || len(st.Models) != 2 || st.Models[0].Tools == nil || !*st.Models[0].Tools || *st.Models[1].Tools {
		t.Fatalf("ollama: %+v", st)
	}
	if !strings.Contains(strings.Join(st.Warnings, " "), "llama2:7b doesn't support tool calling") {
		t.Fatalf("no tools warning: %q", st.Warnings)
	}
	updateSettings(func(s *Settings) { s.Models = ModelCfg{Main: "retired-model:cloud"} })
	if st := checkProvider(context.Background(), provOllama); st.OK || !strings.Contains(st.Error, "retired-model was retired") {
		t.Fatalf("a model Ollama can't use: %+v", st)
	}
	o.srv.Close()
	if st := checkProvider(context.Background(), provOllama); st.OK || !strings.Contains(st.Error, "isn't reachable") {
		t.Fatalf("down: %+v", st)
	}
	a := newFakeLLM(t, provAnthropic)
	useProvider(t, provAnthropic, a)
	if st := checkProvider(context.Background(), provAnthropic); !st.OK || len(st.Models) == 0 || st.Main != "claude-opus-5-5" {
		t.Fatalf("anthropic: %+v", st)
	}
	bad := newFakeLLM(t, provOpenAI, step{status: 401, errMsg: "Incorrect API key"})
	useProvider(t, provOpenAI, bad)
	if st := checkProvider(context.Background(), provOpenAI); st.OK || st.Error == "" {
		t.Fatalf("openai bad key: %+v", st)
	}
}

// Cost estimates: the price table, an admin's prices.json, Ollama free, an unknown model free on another server but
// priced (dearest) on a paid API, so budgets hold.
func TestCostEstimates(t *testing.T) {
	testHome(t) // fresh settings: no OpenAI base URL saved by another test
	t.Setenv("OPENAI_BASE_URL", "")
	u := tokenUsage{In: 1_000_000, Out: 1_000_000, CacheRead: 1_000_000}
	if c := estimateCost(provAnthropic, "claude-opus-5-5", u); c < 24.19 || c > 24.21 {
		t.Fatalf("opus: %v", c)
	}
	if c := estimateCost(provOpenAI, "openai/gpt-6.2-sol", tokenUsage{In: 1_000_000}); c != 2 {
		t.Fatalf("openrouter id: %v", c)
	}
	if estimateCost(provOllama, "claude-opus-5-5", u) != 0 || estimateCost(provLiteLLM, "my-local-model", u) != 0 {
		t.Fatal("free")
	}
	if c := estimateCost(provAnthropic, "claude-opus-9", tokenUsage{In: 1_000_000}); c != unknownPrice.In {
		t.Fatalf("an unknown model on a paid API: %v", c)
	}
	if c := estimateCost(provOpenAI, "my-local-model", tokenUsage{In: 1_000_000}); c != unknownPrice.In {
		t.Fatalf("an unknown model on OpenAI's API: %v", c)
	}
	t.Setenv("OPENAI_BASE_URL", "http://localhost:8000/v1")
	if estimateCost(provOpenAI, "my-local-model", u) != 0 {
		t.Fatal("a local OpenAI-compatible server is free")
	}
	os.WriteFile(filepath.Join(os.Getenv("PRISM_HOME"), "prices.json"), []byte(`{"my-local-model":{"in":1,"out":2}}`), 0o600)
	if c := estimateCost(provOpenAI, "my-local-model", tokenUsage{In: 1_000_000, Out: 1_000_000}); c != 3 {
		t.Fatalf("override: %v", c)
	}
}

// POST /api/setup/model checks with a host or base URL typed and not saved yet: the models are listed from there, the
// saved settings stay as they are, a bad address is refused, and only an admin may ask.
func TestSetupModelCheckUnsaved(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	t.Setenv("OLLAMA_HOST", "")
	t.Setenv("LITELLM_BASE_URL", "")
	t.Setenv("LITELLM_API_KEY", "")
	saved, typed := newFakeLLM(t, provOllama), newFakeLLM(t, provOllama)
	if err := updateSettings(func(s *Settings) {
		s.Provider = ProviderCfg{Name: provOllama, OllamaHost: saved.srv.URL}
		s.Models = ModelCfg{Main: "qwen3-coder"}
	}); err != nil {
		t.Fatal(err)
	}
	check := func(body string) (int, ProviderStatus) {
		t.Helper()
		w := do(t, h, "POST", "/api/setup/model", body, tok)
		var st ProviderStatus
		json.Unmarshal(w.Body.Bytes(), &st)
		return w.Code, st
	}
	if code, st := check(`{"provider":"ollama","ollama_host":"` + typed.srv.URL + `/"}`); code != 200 || !st.OK || st.Host != typed.srv.URL || len(st.Models) != 2 {
		t.Fatalf("typed host: %d %+v", code, st)
	}
	if n := len(typed.bodies()); n == 0 {
		t.Fatal("the typed host wasn't asked")
	}
	if getSettings().Provider.OllamaHost != saved.srv.URL {
		t.Fatal("the check saved the typed host")
	}
	if code, st := check(`{"provider":"ollama"}`); code != 200 || st.Host != saved.srv.URL {
		t.Fatalf("no override: %d %+v", code, st)
	}
	typed.srv.Close()
	if code, st := check(`{"provider":"ollama","ollama_host":"` + typed.srv.URL + `"}`); code != 200 || st.OK || !strings.Contains(st.Error, "isn't reachable at "+typed.srv.URL) {
		t.Fatalf("typed host down: %d %+v", code, st)
	}
	lite := newFakeLLM(t, provLiteLLM)
	if code, st := check(`{"provider":"litellm","litellm_base_url":"` + lite.srv.URL + `"}`); code != 200 || st.Host != lite.srv.URL || len(st.Models) != 3 { // listed; not OK only for want of a chosen model
		t.Fatalf("typed proxy: %d %+v", code, st)
	}
	for _, bad := range []string{`{"provider":"openai","openai_base_url":"file:///etc"}`, `{"provider":"litellm","litellm_base_url":"http://u:p@x"}`, `{"provider":"bogus"}`} {
		if code, _ := check(bad); code != 400 {
			t.Fatalf("%s: %d", bad, code)
		}
	}
	if w := do(t, h, "POST", "/api/setup/model", `{"provider":"ollama"}`, nil); w.Code == 200 {
		t.Fatal("unsaved check without auth")
	}
}

// A base URL typed and not saved gets the saved API key only when it is on the saved address's host: a half-typed or
// other domain is checked without it.
func TestSetupModelCheckKeepsKeyHome(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	saved, other := newFakeLLM(t, provOpenAI), newFakeLLM(t, provOpenAI)
	if err := updateSettings(func(s *Settings) { s.Provider = ProviderCfg{Name: provOpenAI, OpenAIBaseURL: saved.srv.URL + "/v1"} }); err != nil {
		t.Fatal(err)
	}
	if err := setProviderKey(provOpenAI, "sk-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setProviderKey(provOpenAI, "") })
	authOf := func(f *fakeLLM) string {
		f.mu.Lock()
		defer f.mu.Unlock()
		return fmt.Sprintf("%d:%s", len(f.auth), strings.Join(f.auth, ","))
	}
	do(t, h, "POST", "/api/setup/model", `{"provider":"openai","openai_base_url":"`+other.srv.URL+`/v1"}`, tok)
	if a := authOf(other); strings.HasPrefix(a, "0:") || strings.Contains(a, "sk-secret") {
		t.Fatalf("another host got the saved key (or wasn't asked): %q", a)
	}
	do(t, h, "POST", "/api/setup/model", `{"provider":"openai","openai_base_url":"`+saved.srv.URL+`/v2"}`, tok)
	if a := authOf(saved); !strings.Contains(a, "sk-secret") {
		t.Fatalf("the saved host didn't get its key: %q", a)
	}
}

// GET /api/settings carries every provider's suggestions and defaults, so a provider picked and not saved yet lists
// its models in Settings, Claude Code's included.
func TestSettingsModelChoicesBy(t *testing.T) {
	h := authServer(t)
	if err := updateSettings(func(s *Settings) { s.Provider = ProviderCfg{Name: provOllama} }); err != nil {
		t.Fatal(err)
	}
	w := do(t, h, "GET", "/api/settings", "", map[string]string{"X-Token": "tok"})
	var v struct {
		Choices    []map[string]string            `json:"model_choices"`
		ChoicesBy  map[string][]map[string]string `json:"model_choices_by"`
		DefaultsBy map[string]ModelCfg            `json:"model_defaults_by"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 {
		t.Fatalf("%d %v", w.Code, err)
	}
	if len(v.Choices) != 0 {
		t.Fatalf("the active provider's (Ollama's) suggestions: %v", v.Choices)
	}
	for _, p := range providerIDs {
		if _, ok := v.ChoicesBy[p]; !ok {
			t.Fatalf("no suggestions for %s", p)
		}
		if _, ok := v.DefaultsBy[p]; !ok {
			t.Fatalf("no defaults for %s", p)
		}
	}
	if len(v.ChoicesBy[provClaudeCode]) != len(ModelChoices) || v.ChoicesBy[provClaudeCode][0]["id"] != "opus" {
		t.Fatalf("Claude Code: %v", v.ChoicesBy[provClaudeCode])
	}
	if d := v.DefaultsBy[provOpenAI]; d.Main == "" || d.Fast == "" || v.DefaultsBy[provOllama].Main != "" {
		t.Fatalf("defaults: %+v", v.DefaultsBy)
	}
	if w := do(t, h, "GET", "/api/settings", "", nil); w.Code == 200 {
		t.Fatal("settings without auth")
	}
}
