package main

// The LiteLLM provider: a LiteLLM proxy (https://docs.litellm.ai) in front of 100+ providers (Gemini, Bedrock,
// Vertex, Mistral, Groq, DeepSeek...). prism doesn't embed LiteLLM (it is Python): it speaks to the proxy's
// OpenAI-compatible API with the same core as the OpenAI provider (prov_openai.go), and adds what the proxy knows:
// its model list (/v1/models), each model's capabilities (/model/info: supports_function_calling, which prism's loop
// needs), and the cost of each call (the x-litellm-response-cost header, preferred over prism's price table).
// The key is the proxy's master key or a virtual key, optional when the proxy has no auth. Model names are the
// proxy's model_name entries. The answer comes through the submit tool like every API provider; the loop's last
// resort asks for response_format json_schema and, when the backend behind the proxy refuses it, falls back to
// the submit tool again (agent.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

const defaultLiteLLMBase = "http://localhost:4000"

type liteLLMProvider struct{}

func (liteLLMProvider) Name() string { return provLiteLLM }

// liteLLMBaseURL: Settings, else LITELLM_BASE_URL, else the proxy's default port on this machine.
func liteLLMBaseURL() string {
	return strings.TrimRight(cmpOr(cmpOr(getSettings().Provider.LiteLLMBaseURL, strings.TrimSpace(os.Getenv("LITELLM_BASE_URL"))), defaultLiteLLMBase), "/")
}

func liteLLMEndpoint() oaiEndpoint {
	k, _ := providerKey(provLiteLLM)
	return oaiEndpoint{provider: provLiteLLM, base: liteLLMBaseURL(), key: k, envFree: true}
}

// liteLLMEndpointCtx is liteLLMEndpoint, or with a proxy URL being checked before it is saved.
func liteLLMEndpointCtx(ctx context.Context) oaiEndpoint {
	e := liteLLMEndpoint()
	if b := overrideOf(ctx).LiteLLMBaseURL; b != "" {
		if !keyGoesTo(b, e.base) { // the saved key goes only to the address it was saved with
			e.key = ""
		}
		e.base = strings.TrimRight(b, "/")
	}
	return e
}

func (liteLLMProvider) Run(ctx context.Context, r ModelRun, out any) error {
	return liteLLMEndpoint().run(ctx, r, out)
}

func (liteLLMProvider) Models(ctx context.Context) ([]ModelInfo, error) {
	ms, err := liteLLMEndpointCtx(ctx).models(ctx)
	if err != nil {
		return nil, err
	}
	info := liteLLMModelInfo(ctx)
	for i := range ms {
		ms[i].Tools = info[ms[i].ID]
	}
	return ms, nil
}

// liteLLMModelInfo reads /model/info: per model name, whether it supports function calling (nil when unknown). An
// older proxy, or a virtual key without access to it, gives nothing: the check then can't warn, nothing else.
func liteLLMModelInfo(ctx context.Context) map[string]*bool {
	e := liteLLMEndpointCtx(ctx)
	root := strings.TrimSuffix(e.base, "/v1")
	req, err := http.NewRequestWithContext(ctx, "GET", root+"/model/info", nil)
	if err != nil || e.plainHTTP() != nil {
		return nil
	}
	if e.key != "" {
		req.Header.Set("Authorization", "Bearer "+e.key)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := ollamaHTTP.Do(req.WithContext(ctx)) // a plain client: no GitHub settings, no retries
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	var body struct {
		Data []struct {
			ModelName string `json:"model_name"`
			ModelInfo struct {
				SupportsFunctionCalling *bool `json:"supports_function_calling"`
			} `json:"model_info"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil {
		return nil
	}
	out := map[string]*bool{}
	for _, d := range body.Data {
		if d.ModelInfo.SupportsFunctionCalling != nil || out[d.ModelName] == nil {
			out[d.ModelName] = d.ModelInfo.SupportsFunctionCalling // a model group: any deployment that says wins
		}
	}
	return out
}

func (p liteLLMProvider) Check(ctx context.Context) ProviderStatus {
	e := liteLLMEndpointCtx(ctx)
	st := ProviderStatus{Host: e.base}
	ms, err := p.Models(ctx)
	if err != nil {
		switch errClass(err) {
		case "auth":
			st.Error = "The LiteLLM proxy at " + e.base + " refused the key: save its master key or a virtual key (LITELLM_API_KEY): " + err.Error()
		default:
			st.Error = "The LiteLLM proxy at " + e.base + " didn't answer: " + err.Error()
		}
		return st
	}
	st.OK, st.Models = true, ms
	if len(ms) == 0 {
		st.Warnings = append(st.Warnings, "The proxy lists no models: add them to its config.yaml (model_list).")
	}
	m := modelsFor(provLiteLLM)
	for _, want := range slices.Compact([]string{m.Main, m.Fast}) {
		if want == "" {
			continue
		}
		i := slices.IndexFunc(ms, func(x ModelInfo) bool { return x.ID == want })
		switch {
		case i < 0 && len(ms) > 0:
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s isn't among the proxy's models (its model_name entries)", want))
		case i >= 0 && ms[i].Tools != nil && !*ms[i].Tools:
			st.Warnings = append(st.Warnings, fmt.Sprintf("LiteLLM says %s doesn't support function calling, which prism's reviews need: choose another model", want))
		}
	}
	return st
}
