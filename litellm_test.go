package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// A LiteLLM proxy: its models with their function-calling support, the warning for a model without it, the key
// (never the ambient OpenAI one), and the cost the proxy reports instead of prism's estimate.
func TestLiteLLMProxy(t *testing.T) {
	f := newFakeLLM(t, provLiteLLM, step{calls: []fakeCall{{"LS", `{}`}}}, step{calls: []fakeCall{{"submit", `{"answer":"ok"}`}}})
	useProvider(t, provLiteLLM, f)
	updateSettings(func(s *Settings) { s.Models = ModelCfg{Main: "gemini-pro", Fast: "old-chat"} })
	st := checkProvider(context.Background(), provLiteLLM)
	if !st.OK || st.Host != f.srv.URL || st.Billing != billingAPI {
		t.Fatalf("check: %+v", st)
	}
	tools := map[string]string{}
	for _, m := range st.Models {
		tools[m.ID] = "unknown"
		if m.Tools != nil {
			tools[m.ID] = map[bool]string{true: "yes", false: "no"}[*m.Tools]
		}
	}
	if tools["gemini-pro"] != "yes" || tools["old-chat"] != "no" || tools["gpt-6.2-sol"] != "unknown" || len(st.Models) != 3 {
		t.Fatalf("models: %v", tools)
	}
	w := strings.Join(st.Warnings, " | ")
	if !strings.Contains(w, "LiteLLM says old-chat doesn't support function calling") || strings.Contains(w, "gemini-pro") {
		t.Fatalf("warnings: %q", w)
	}
	updateSettings(func(s *Settings) { s.Models = ModelCfg{Main: "not-in-proxy"} })
	if st := checkProvider(context.Background(), provLiteLLM); !strings.Contains(strings.Join(st.Warnings, " "), "not-in-proxy isn't among the proxy's models") {
		t.Fatalf("unknown model: %q", st.Warnings)
	}
	for _, a := range f.auth {
		if a != "" {
			t.Fatalf("a request without a LiteLLM key sent %q (OPENAI_API_KEY is set and must not reach the proxy)", a)
		}
	}
	info := liteLLMModelInfo(context.Background())
	if info["gemini-pro"] == nil || !*info["gemini-pro"] || info["old-chat"] == nil || *info["old-chat"] || info["gpt-6.2-sol"] != nil {
		t.Fatalf("model info: %v", info)
	}

	// with a key: Bearer, on every request; the proxy's cost wins over the estimate
	t.Setenv("LITELLM_API_KEY", "sk-litellm-virtual-not-real")
	f.mu.Lock()
	f.auth, f.n, f.reqs = nil, 0, nil // the checks above used up no script, but counted
	f.mu.Unlock()
	_, rs, _, out, err := agentRun(t, func(r *ModelRun) { r.Model = "gemini-pro" })
	if err != nil || out.Answer != "ok" {
		t.Fatalf("run: %v %+v", err, out)
	}
	for _, a := range f.auth {
		if a != "Bearer sk-litellm-virtual-not-real" {
			t.Fatalf("auth header %q", a)
		}
	}
	if rs.Provider != provLiteLLM || rs.CostUSD < 0.0249 || rs.CostUSD > 0.0251 || rs.Turns != 2 {
		t.Fatalf("stats: %+v (want the proxy's 2 x $0.0125)", rs)
	}
}

// The last resort, a JSON-schema response format: used when the backend takes it, and when it refuses it (some
// backends behind LiteLLM), the loop asks once more through the submit tool.
func TestFormatFallbackBothPaths(t *testing.T) {
	for _, p := range []string{provOpenAI, provLiteLLM} {
		t.Run(p+"/accepted", func(t *testing.T) {
			f := newFakeLLM(t, p, step{text: "Looks fine."}, step{text: "Still fine."}, step{text: `{"answer":"via format"}`})
			useProvider(t, p, f)
			_, _, _, out, err := agentRun(t, nil)
			if err != nil || out.Answer != "via format" {
				t.Fatalf("%v %+v", err, out)
			}
			last := f.bodies()[len(f.bodies())-1]
			if rf, _ := json.Marshal(last["response_format"]); !strings.Contains(string(rf), "json_schema") || last["tools"] != nil {
				t.Fatalf("the last request: %v", last)
			}
		})
		t.Run(p+"/refused", func(t *testing.T) {
			f := newFakeLLM(t, p, step{text: "Looks fine."}, step{text: "Still fine."},
				step{noFormat: true, calls: []fakeCall{{"submit", `{"answer":"via submit"}`}}})
			useProvider(t, p, f)
			r, _, _, out, err := agentRun(t, nil)
			if err != nil || out.Answer != "via submit" {
				t.Fatalf("%v %+v", err, out)
			}
			bs := f.bodies()
			if len(bs) != 4 || bs[2]["response_format"] == nil || bs[3]["response_format"] != nil || bs[3]["tools"] == nil {
				t.Fatalf("requests: %d", len(bs))
			}
			if log, _ := os.ReadFile(r.Log); !strings.Contains(string(log), `"subtype":"dropped_format"`) {
				t.Fatal("the refusal isn't logged")
			}
		})
	}
}

// A smaller output limit behind a proxy: the request is sent again with fewer max tokens, not failed.
func TestLowersMaxTokens(t *testing.T) {
	f := newFakeLLM(t, provLiteLLM, step{status: 400, errMsg: "litellm.BadRequestError: max_tokens: 32000 > 8192, which is the maximum allowed number of output tokens"},
		step{calls: []fakeCall{{"submit", `{"answer":"ok"}`}}})
	useProvider(t, provLiteLLM, f)
	if _, _, _, out, err := agentRun(t, nil); err != nil || out.Answer != "ok" {
		t.Fatalf("%v %+v", err, out)
	}
	if mt := f.bodies()[1]["max_completion_tokens"]; mt != float64(8192) {
		t.Fatalf("second request max tokens: %v", mt)
	}
}

// Out of credits is not retried: waiting won't add any.
func TestNoCreditsNotRetried(t *testing.T) {
	f := newFakeLLM(t, provOpenAI, step{status: 429, errMsg: "You have no credits remaining. Add credits to continue."})
	useProvider(t, provOpenAI, f)
	_, _, _, _, err := agentRun(t, nil)
	if errClass(err) != "usage_limit" || len(f.bodies()) != 1 {
		t.Fatalf("%v after %d requests", err, len(f.bodies()))
	}
}

// A key goes over plain http only to this machine or a private network; to a public address it is refused.
func TestPlainHTTPKeys(t *testing.T) {
	for h, ok := range map[string]bool{"localhost": true, "127.0.0.1": true, "litellm": true, "gpu.local": true, "10.0.0.5": true, "192.168.1.9": true,
		"host.docker.internal": true, "example.com": false, "8.8.8.8": false, "proxy.example.org": false} {
		if privateHost(h) != ok {
			t.Errorf("%s: private %v", h, !ok)
		}
	}
	e := oaiEndpoint{provider: provLiteLLM, base: "http://proxy.example.com:4000", key: "sk-x"}
	if err := e.plainHTTP(); errClass(err) != "auth" || strings.Contains(err.Error(), "sk-x") {
		t.Fatalf("public http with a key: %v", err)
	}
	e.key = ""
	if e.plainHTTP() != nil {
		t.Fatal("no key, nothing to protect")
	}
	e.base, e.key = "http://litellm:4000", "sk-x"
	if e.plainHTTP() != nil {
		t.Fatal("a compose service is private")
	}
}

// Settings: the LiteLLM base URL and key; the key is never returned.
func TestLiteLLMSettings(t *testing.T) {
	h := authServer(t)
	tok := map[string]string{"X-Token": "tok"}
	t.Setenv("LITELLM_API_KEY", "")
	t.Setenv("LITELLM_BASE_URL", "")
	providerKeys.Lock()
	providerKeys.m = map[string]string{}
	providerKeys.Unlock()
	if w := do(t, h, "PUT", "/api/settings", `{"provider":{"name":"litellm","litellm_base_url":"http://litellm:4000/"},"models":{"main":"gemini-pro"}}`, tok); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/settings/provider-key", `{"provider":"litellm","key":"sk-LITEKEY-not-real"}`, tok); w.Code != 200 {
		t.Fatalf("key: %d %s", w.Code, w.Body)
	}
	w := do(t, h, "GET", "/api/settings", "", tok)
	if strings.Contains(w.Body.String(), "LITEKEY") {
		t.Fatal("the key leaked")
	}
	var v settingsView
	json.Unmarshal(w.Body.Bytes(), &v)
	if v.Provider.Name != provLiteLLM || !v.Provider.LiteLLM.KeySet || v.Provider.LiteLLM.BaseURL != "http://litellm:4000" || liteLLMBaseURL() != "http://litellm:4000" {
		t.Fatalf("view: %+v", v.Provider.LiteLLM)
	}
	// a save without the field keeps it; a bad URL is refused
	do(t, h, "PUT", "/api/settings", `{"provider":{"name":"litellm"}}`, tok)
	if liteLLMBaseURL() != "http://litellm:4000" {
		t.Fatal("dropped the base URL")
	}
	if w := do(t, h, "PUT", "/api/settings", `{"provider":{"name":"litellm","litellm_base_url":"ftp://x"}}`, tok); w.Code != 400 {
		t.Fatal("bad URL accepted")
	}
	do(t, h, "PUT", "/api/settings", `{"provider":{"name":"litellm","litellm_base_url":""}}`, tok)
	t.Setenv("LITELLM_BASE_URL", "http://10.0.0.7:4000")
	if liteLLMBaseURL() != "http://10.0.0.7:4000" {
		t.Fatal("env")
	}
	t.Setenv("LITELLM_BASE_URL", "")
	if liteLLMBaseURL() != "http://localhost:4000" || modelsFor(provLiteLLM).Fast != "gemini-pro" {
		t.Fatal("defaults")
	}
}
