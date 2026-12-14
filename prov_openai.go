package main

// The OpenAI provider, and the OpenAI-compatible core the LiteLLM provider shares (prov_litellm.go): Chat Completions through the official Go SDK (github.com/openai/openai-go). Chat Completions,
// not the newer Responses API, because it is what every OpenAI-compatible server speaks: with a base URL the same
// provider reaches Azure OpenAI, OpenRouter, vLLM, LM Studio, or Ollama's /v1. prism's loop (agent.go) drives it:
// function tools (the submit tool among them), reasoning_effort from the preset (dropped for a model or server that
// refuses it), and the usage each reply reports (cached prompt tokens priced as cache reads). The answer comes through
// the submit tool, not response_format, because a JSON-schema response format next to tools is not supported
// everywhere; the loop's last resort uses response_format json_schema without tools.

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/shared"
)

type openAIProvider struct{}

func (openAIProvider) Name() string { return provOpenAI }

// oaiEndpoint is an OpenAI-compatible server: OpenAI itself, a compatible endpoint by base URL, or a LiteLLM proxy.
type oaiEndpoint struct {
	provider string // provOpenAI or provLiteLLM: errors and the cost estimate name it
	base     string // without a trailing slash
	key      string // "" = no key is sent
	org      string // OpenAI's organization header, OpenAI only
	envFree  bool   // ignore the ambient OPENAI_* variables (a LiteLLM proxy must never receive an OpenAI key)
}

func openAIEndpoint() oaiEndpoint {
	k, _ := providerKey(provOpenAI)
	return oaiEndpoint{provider: provOpenAI, base: openAIBaseURL(), key: k, org: openAIOrg()}
}

// privateHost: a host on this machine or a private network (a Docker service name, a .local or .internal name, a
// private address), where a plain-http key doesn't cross the internet.
func privateHost(h string) bool {
	h = strings.ToLower(h)
	if h == "localhost" || !strings.Contains(h, ".") && net.ParseIP(h) == nil {
		return true // localhost, or a single-label name such as a compose service ("litellm")
	}
	for _, suf := range []string{".local", ".internal", ".lan", ".home.arpa", ".localhost"} {
		if strings.HasSuffix(h, suf) {
			return true
		}
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// plainHTTP: a key would go in clear text across the internet, which prism (and the SDK) refuse.
func (e oaiEndpoint) plainHTTP() error {
	u, err := url.Parse(e.base)
	if e.key == "" || err != nil || u.Scheme != "http" || privateHost(u.Hostname()) {
		return nil
	}
	return &ModelError{Class: "auth", Provider: e.provider, Msg: "the base URL is plain http to a public address, and an API key is never sent in clear text there: use https, or remove the key if the server needs none"}
}

func (e oaiEndpoint) client(timeout time.Duration, extra ...option.RequestOption) openai.Client {
	opts := []option.RequestOption{option.WithMaxRetries(0), option.WithRequestTimeout(timeout), option.WithBaseURL(e.base + "/")}
	if e.envFree { // the SDK reads OPENAI_API_KEY, OPENAI_ORG_ID... by default: none of it goes to another server
		opts = append(opts, option.WithAPIKey(""), option.WithAdminAPIKey(""), option.WithHeaderDel("OpenAI-Organization"), option.WithHeaderDel("OpenAI-Project"))
	}
	// No key: none is sent (a local vLLM, LM Studio or an open LiteLLM proxy needs none). With one: over https as the
	// SDK sends it; over plain http only to this machine or a private network (plainHTTP refused the rest first). The
	// SDK sends a key over http only to loopback, so to a private host (a compose service) it goes as a header.
	if e.key != "" {
		u, _ := url.Parse(e.base)
		switch {
		case u == nil || u.Scheme != "http":
			opts = append(opts, option.WithAPIKey(e.key))
		case u.Hostname() == "localhost" || net.ParseIP(u.Hostname()) != nil && net.ParseIP(u.Hostname()).IsLoopback():
			opts = append(opts, option.WithAPIKey(e.key), option.WithUnsafeAllowHTTP())
		default:
			opts = append(opts, option.WithHeader("Authorization", "Bearer "+e.key))
		}
	}
	if e.org != "" {
		opts = append(opts, option.WithOrganization(e.org))
	}
	return openai.NewClient(append(opts, extra...)...)
}

func (e oaiEndpoint) run(ctx context.Context, r ModelRun, out any) error {
	if err := e.plainHTTP(); err != nil {
		return err
	}
	return runAgent(ctx, r, &openAIBackend{ep: e, client: e.client(min(cmpDur(r.Timeout, 15*time.Minute), 10*time.Minute))}, out)
}

func (e oaiEndpoint) models(ctx context.Context) ([]ModelInfo, error) {
	if err := e.plainHTTP(); err != nil {
		return nil, err
	}
	c := e.client(20 * time.Second)
	var ms []ModelInfo
	pager := c.Models.ListAutoPaging(ctx)
	for pager.Next() {
		ms = append(ms, ModelInfo{ID: pager.Current().ID})
		if len(ms) >= 500 {
			break
		}
	}
	if err := pager.Err(); err != nil {
		return nil, e.err(err)
	}
	return ms, nil
}

// ping: one tiny request to the model (a handful of tokens).
func (e oaiEndpoint) ping(ctx context.Context, model string) error {
	c := e.client(30 * time.Second)
	_, err := c.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{Model: shared.ChatModel(model), MaxCompletionTokens: openai.Int(16),
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("Reply with the word OK.")}})
	if err != nil {
		return e.err(err)
	}
	return nil
}

func (e oaiEndpoint) err(err error) error { return openAIErr(err) }

func (openAIProvider) Run(ctx context.Context, r ModelRun, out any) error {
	return openAIEndpoint().run(ctx, r, out)
}

func (openAIProvider) Models(ctx context.Context) ([]ModelInfo, error) {
	return openAIEndpoint().models(ctx)
}

func (p openAIProvider) Check(ctx context.Context) ProviderStatus {
	e := openAIEndpoint()
	keyHeld := false
	if b := overrideOf(ctx).OpenAIBaseURL; b != "" { // a base URL being checked before it is saved
		if !keyGoesTo(b, e.base) {
			keyHeld, e.key = e.key != "", ""
		}
		e.base = strings.TrimRight(b, "/")
	}
	st := ProviderStatus{Host: e.base}
	custom := e.base != "https://api.openai.com/v1"
	if e.key == "" && !custom {
		st.Error = "No API key: save one here or set OPENAI_API_KEY"
		return st
	}
	ms, err := e.models(ctx)
	if err != nil && custom && errClass(err) != "auth" && mainModel() != "" {
		// some compatible endpoints (an Azure deployment, a proxy) don't list models: ask the chosen one for a word
		if perr := e.ping(ctx, mainModel()); perr == nil {
			st.OK = true
			st.Warnings = append(st.Warnings, "The endpoint doesn't list its models, but "+mainModel()+" answered.")
			return st
		}
	}
	if err != nil {
		st.Error = "The endpoint didn't list the models: " + err.Error()
		if keyHeld {
			st.Error += " (the saved API key is sent only to the address it was saved with: save this address and its key to check it)"
		}
		return st
	}
	st.OK, st.Models = true, ms
	return st
}

type openAIBackend struct {
	ep     oaiEndpoint
	client openai.Client
}

func (b *openAIBackend) supportsFormat() bool { return true }

func (b *openAIBackend) turn(ctx context.Context, req *chatReq) (*chatReply, error) {
	p := openai.ChatCompletionNewParams{Model: shared.ChatModel(req.Model), MaxCompletionTokens: openai.Int(int64(req.MaxTokens))}
	if req.Effort != "" && !req.NoEffort {
		p.ReasoningEffort = shared.ReasoningEffort(req.Effort)
	}
	if req.Format != nil {
		p.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{
			JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{Name: "answer", Schema: req.Format, Strict: openai.Bool(false)}}}
	}
	for _, t := range req.Tools {
		p.Tools = append(p.Tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: t.Name, Description: openai.String(t.Description), Parameters: shared.FunctionParameters(t.Schema)}))
	}
	p.Messages = append(p.Messages, openai.SystemMessage(req.System))
	for _, m := range req.Msgs {
		switch m.Role {
		case "user":
			p.Messages = append(p.Messages, openai.UserMessage(m.Text))
		case "assistant":
			if native, ok := m.Native.(openai.ChatCompletionMessageParamUnion); ok {
				p.Messages = append(p.Messages, native)
				continue
			}
			asst := openai.ChatCompletionAssistantMessageParam{}
			if m.Text != "" {
				asst.Content.OfString = openai.String(m.Text)
			}
			for _, c := range m.Calls {
				asst.ToolCalls = append(asst.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
					ID: c.ID, Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{Name: c.Name, Arguments: string(c.Input)}}})
			}
			p.Messages = append(p.Messages, openai.ChatCompletionMessageParamUnion{OfAssistant: &asst})
		case "tool":
			for _, x := range m.Results {
				content := x.Content
				if x.IsError {
					content = "[error] " + content
				}
				p.Messages = append(p.Messages, openai.ToolMessage(content, x.ID))
			}
			if m.Text != "" {
				p.Messages = append(p.Messages, openai.UserMessage(m.Text))
			}
		}
	}
	var hr *http.Response
	resp, err := b.client.Chat.Completions.New(ctx, p, option.WithResponseInto(&hr))
	if err != nil {
		return nil, b.ep.err(err)
	}
	if len(resp.Choices) == 0 {
		return nil, &modelAPIError{Status: 502, Msg: "the endpoint answered with no choices"}
	}
	ch := resp.Choices[0]
	cached := int(resp.Usage.PromptTokensDetails.CachedTokens)
	rep := &chatReply{Model: resp.Model, Text: strings.TrimSpace(ch.Message.Content), Native: ch.Message.ToParam(),
		Usage: tokenUsage{In: max(int(resp.Usage.PromptTokens)-cached, 0), Out: int(resp.Usage.CompletionTokens), CacheRead: cached}}
	for _, tc := range ch.Message.ToolCalls {
		if tc.Type != "" && tc.Type != "function" {
			continue
		}
		f := tc.AsFunction()
		args := json.RawMessage(f.Function.Arguments)
		if !json.Valid(args) {
			args = json.RawMessage(`{}`)
		}
		rep.Calls = append(rep.Calls, toolCall{ID: f.ID, Name: f.Function.Name, Input: args})
	}
	switch ch.FinishReason {
	case "tool_calls", "function_call":
		rep.Stop = "tool_use"
	case "length":
		rep.Stop = "max_tokens"
	case "content_filter":
		rep.Stop = "refusal"
	default:
		rep.Stop = "end"
	}
	if ch.Message.Refusal != "" {
		rep.Stop, rep.Text = "refusal", ch.Message.Refusal
	}
	if hr != nil { // a LiteLLM proxy says what the call cost (USD), from its own price map: better than prism's guess
		if c, err := strconv.ParseFloat(strings.TrimSpace(hr.Header.Get("x-litellm-response-cost")), 64); err == nil && c >= 0 {
			rep.CostUSD = &c
		}
	}
	return rep, nil
}

// openAIErr turns the SDK's error into the loop's.
func openAIErr(err error) error {
	var oe *openai.Error
	if errors.As(err, &oe) {
		e := &modelAPIError{Status: oe.StatusCode, Type: oe.Type, Code: oe.Code, Msg: oe.Message}
		if e.Msg == "" {
			e.Msg = strings.TrimSpace(oe.Error())
		}
		if oe.Response != nil {
			e.RetryAfter = parseRetryAfter(oe.Response.Header.Get)
		}
		return e
	}
	var ue *url.Error
	if errors.As(err, &ue) || errors.Is(err, context.DeadlineExceeded) {
		return &modelAPIError{Net: true, Msg: err.Error()}
	}
	return err
}
