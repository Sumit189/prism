package main

// The Ollama provider: open models on a local or remote Ollama server, through its native REST API (/api/chat).
// Native rather than Ollama's OpenAI-compatible /v1 because only the native API lets prism
//   - set the context window per request (options.num_ctx; Ollama's own default is a few thousand tokens, which
//     would silently cut a review's prompt), PRISM_OLLAMA_NUM_CTX, 65536 by default;
//   - constrain the final answer to the run's JSON schema (format), the loop's last resort for a model that won't
//     call the submit tool;
//   - ask a model what it can do (/api/show capabilities), so setup warns about a model without tool calling.
// Tool calls arrive with their arguments as an object and without ids; prism numbers them. Runs cost nothing.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

type ollamaProvider struct{}

func (ollamaProvider) Name() string { return provOllama }

func ollamaNumCtx() int {
	if n, err := strconv.Atoi(os.Getenv("PRISM_OLLAMA_NUM_CTX")); err == nil && n >= 2048 {
		return n
	}
	return 65536
}

var ollamaHTTP = &http.Client{}

// ollamaDo sends one request to the Ollama server and decodes its JSON answer.
func ollamaDo(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, ollamaHostCtx(ctx)+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := ollamaHTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && ctx.Err() == nil {
			return &modelAPIError{Net: true, Msg: "can't reach Ollama at " + ollamaHostCtx(ctx) + ": " + ue.Err.Error()}
		}
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(b, &e)
		msg := strings.TrimSpace(e.Error)
		if msg == "" {
			msg = clipRunes(strings.TrimSpace(string(b)), 300)
		}
		ae := &modelAPIError{Status: resp.StatusCode, Msg: msg, RetryAfter: parseRetryAfter(resp.Header.Get)}
		if resp.StatusCode == 404 && strings.Contains(msg, "not found") {
			ae.Msg = msg + " (pull it with `ollama pull`)"
		}
		return ae
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return &modelAPIError{Status: 502, Msg: "Ollama's answer isn't JSON: " + err.Error()}
	}
	return nil
}

func (ollamaProvider) Run(ctx context.Context, r ModelRun, out any) error {
	return runAgent(ctx, r, &ollamaBackend{}, out)
}

func (ollamaProvider) Models(ctx context.Context) ([]ModelInfo, error) {
	var tags struct {
		Models []struct {
			Name    string `json:"name"`
			Model   string `json:"model"`
			Size    int64  `json:"size"`
			Details struct {
				ParameterSize     string `json:"parameter_size"`
				QuantizationLevel string `json:"quantization_level"`
			} `json:"details"`
		} `json:"models"`
	}
	if err := ollamaDo(ctx, "GET", "/api/tags", nil, &tags); err != nil {
		return nil, err
	}
	var ms []ModelInfo
	for _, m := range tags.Models {
		d := []string{m.Details.ParameterSize, m.Details.QuantizationLevel}
		if m.Size > 0 {
			d = append(d, fmt.Sprintf("%.1f GB", float64(m.Size)/1e9))
		}
		ms = append(ms, ModelInfo{ID: cmpOr(m.Name, m.Model), Detail: strings.Join(slices.DeleteFunc(d, func(s string) bool { return s == "" }), " · ")})
	}
	return ms, nil
}

// ollamaTools asks the server whether a model can call tools; nil when it can't say.
func ollamaTools(ctx context.Context, model string) *bool {
	t, _ := ollamaShow(ctx, model)
	return t
}

// ollamaShow: whether the model can call tools (nil when the server doesn't say), or why the server can't use it
// (not pulled, or a cloud model that was retired).
func ollamaShow(ctx context.Context, model string) (*bool, error) {
	var show struct {
		Capabilities []string `json:"capabilities"`
	}
	if err := ollamaDo(ctx, "POST", "/api/show", map[string]string{"model": model}, &show); err != nil {
		return nil, err
	}
	if show.Capabilities == nil {
		return nil, nil
	}
	ok := slices.Contains(show.Capabilities, "tools")
	return &ok, nil
}

func (p ollamaProvider) Check(ctx context.Context) ProviderStatus {
	st := ProviderStatus{Host: ollamaHostCtx(ctx)}
	var v struct {
		Version string `json:"version"`
	}
	if err := ollamaDo(ctx, "GET", "/api/version", nil, &v); err != nil {
		st.Error = fmt.Sprintf("Ollama isn't reachable at %s: %v", st.Host, err)
		return st
	}
	ms, err := p.Models(ctx)
	if err != nil {
		st.Error = "Ollama didn't list its models: " + err.Error()
		return st
	}
	st.OK, st.Models = true, ms
	if len(ms) == 0 {
		st.Warnings = append(st.Warnings, "No models are pulled yet: pull one that supports tool calling, e.g. `ollama pull qwen3-coder`.")
	}
	for i := range st.Models { // tool support for the first models, enough to pick from without a long wait
		if i >= 20 {
			break
		}
		st.Models[i].Tools = ollamaTools(ctx, st.Models[i].ID)
	}
	m := modelsFor(provOllama)
	for _, want := range slices.Compact([]string{m.Main, m.Fast}) {
		if want == "" {
			continue
		}
		t, err := ollamaShow(ctx, want)
		switch {
		case err != nil:
			st.OK, st.Error = false, fmt.Sprintf("Ollama can't use %s: %v", want, err)
			return st
		case t != nil && !*t:
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s doesn't support tool calling, which prism's reviews need: choose another model", want))
		}
	}
	return st
}

type ollamaBackend struct {
	turns int // Ollama's tool calls have no ids: prism numbers them per turn
}

func (*ollamaBackend) supportsFormat() bool { return true }

type ollamaMsg struct {
	Role      string           `json:"role"`
	Content   string           `json:"content"`
	Thinking  string           `json:"thinking,omitempty"`
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolName  string           `json:"tool_name,omitempty"`
}

type ollamaToolCall struct {
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

func (b *ollamaBackend) turn(ctx context.Context, req *chatReq) (*chatReply, error) {
	b.turns++
	body := map[string]any{"model": req.Model, "stream": false,
		"options": map[string]any{"num_ctx": ollamaNumCtx(), "num_predict": req.MaxTokens}}
	if req.Format != nil {
		body["format"] = req.Format
	}
	var tools []any
	for _, t := range req.Tools {
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Schema}})
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	msgs := []ollamaMsg{{Role: "system", Content: req.System}}
	for _, m := range req.Msgs {
		switch m.Role {
		case "user":
			msgs = append(msgs, ollamaMsg{Role: "user", Content: m.Text})
		case "assistant":
			am := ollamaMsg{Role: "assistant", Content: m.Text}
			for _, c := range m.Calls {
				var tc ollamaToolCall
				tc.Function.Name, tc.Function.Arguments = c.Name, c.Input
				am.ToolCalls = append(am.ToolCalls, tc)
			}
			msgs = append(msgs, am)
		case "tool":
			for _, x := range m.Results {
				content := x.Content
				if x.IsError {
					content = "[error] " + content
				}
				msgs = append(msgs, ollamaMsg{Role: "tool", Content: content, ToolName: x.Name})
			}
			if m.Text != "" {
				msgs = append(msgs, ollamaMsg{Role: "user", Content: m.Text})
			}
		}
	}
	body["messages"] = msgs
	var resp struct {
		Model           string    `json:"model"`
		Message         ollamaMsg `json:"message"`
		DoneReason      string    `json:"done_reason"`
		PromptEvalCount int       `json:"prompt_eval_count"`
		EvalCount       int       `json:"eval_count"`
	}
	if err := ollamaDo(ctx, "POST", "/api/chat", body, &resp); err != nil {
		return nil, err
	}
	rep := &chatReply{Model: resp.Model, Text: strings.TrimSpace(resp.Message.Content), Thinking: strings.TrimSpace(resp.Message.Thinking),
		Usage: tokenUsage{In: resp.PromptEvalCount, Out: resp.EvalCount}}
	for i, tc := range resp.Message.ToolCalls {
		args := tc.Function.Arguments
		var s string
		if json.Unmarshal(args, &s) == nil && json.Valid([]byte(s)) { // some models send the arguments as a JSON string
			args = json.RawMessage(s)
		}
		if len(args) == 0 || !json.Valid(args) {
			args = json.RawMessage(`{}`)
		}
		rep.Calls = append(rep.Calls, toolCall{ID: fmt.Sprintf("call_%d_%d", b.turns, i), Name: tc.Function.Name, Input: args})
	}
	switch {
	case len(rep.Calls) > 0:
		rep.Stop = "tool_use"
	case resp.DoneReason == "length":
		rep.Stop = "max_tokens"
	default:
		rep.Stop = "end"
	}
	return rep, nil
}
