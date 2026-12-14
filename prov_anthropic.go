package main

// The Anthropic API provider: Claude models through the Messages API, with the official Go SDK
// (github.com/anthropics/anthropic-sdk-go). prism's loop (agent.go) drives it. Each request:
//   - sends the tools with the submit tool last and asks for automatic prompt caching, so the turns of a run reuse
//     the system prompt, the tools and the conversation so far;
//   - sets the effort (output_config.effort) the preset asks for, dropped for a model that refuses it;
//   - on the models that support it, opts in to server-side refusal fallbacks ("default"), so a reply a safety
//     classifier declines (security reviews can look like attack work) is served by a fallback model instead of
//     failing; the answering model is recorded and priced;
//   - replays each assistant message unchanged (resp.ToParam), thinking blocks included.
// Retries are the loop's (the SDK's own are off), so Retry-After and the error classes behave as for every provider.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// anthropicBaseURL overrides the API's address; tests point it at a fake.
var anthropicBaseURL = ""

// fallbackModels can take server-side refusal fallbacks (the beta only accepts these).
var fallbackModels = []string{"claude-fable-5-2", "claude-fable-5-1", "claude-opus-5-5", "claude-opus-5", "claude-sonnet-5-5"}

type anthropicProvider struct{}

func (anthropicProvider) Name() string { return provAnthropic }

func anthropicClient(timeout time.Duration) anthropic.Client {
	opts := []option.RequestOption{option.WithMaxRetries(0), option.WithRequestTimeout(timeout)}
	if k, _ := providerKey(provAnthropic); k != "" {
		opts = append(opts, option.WithAPIKey(k))
	}
	if anthropicBaseURL != "" {
		opts = append(opts, option.WithBaseURL(anthropicBaseURL))
	}
	return anthropic.NewClient(opts...)
}

func (anthropicProvider) Run(ctx context.Context, r ModelRun, out any) error {
	return runAgent(ctx, r, &anthropicBackend{client: anthropicClient(min(cmpDur(r.Timeout, 15*time.Minute), 10*time.Minute))}, out)
}

func cmpDur(a, b time.Duration) time.Duration {
	if a > 0 {
		return a
	}
	return b
}

func (p anthropicProvider) Models(ctx context.Context) ([]ModelInfo, error) {
	c := anthropicClient(20 * time.Second)
	var ms []ModelInfo
	pager := c.Models.ListAutoPaging(ctx, anthropic.ModelListParams{})
	for pager.Next() {
		m := pager.Current()
		ms = append(ms, ModelInfo{ID: m.ID, Label: m.DisplayName})
		if len(ms) >= 200 {
			break
		}
	}
	if err := pager.Err(); err != nil {
		return nil, anthropicErr(err)
	}
	return ms, nil
}

func (p anthropicProvider) Check(ctx context.Context) ProviderStatus {
	st := ProviderStatus{}
	if k, _ := providerKey(provAnthropic); k == "" {
		st.Warnings = append(st.Warnings, "No API key is saved and ANTHROPIC_API_KEY isn't set; prism tries the SDK's other sign-ins (ANTHROPIC_AUTH_TOKEN, an `ant auth login` profile).")
	}
	ms, err := p.Models(ctx)
	if err != nil {
		st.Error = "The Anthropic API didn't list the models: " + err.Error()
		return st
	}
	st.OK, st.Models = true, ms
	return st
}

type anthropicBackend struct {
	client anthropic.Client
}

func (b *anthropicBackend) turn(ctx context.Context, req *chatReq) (*chatReply, error) {
	p := anthropic.BetaMessageNewParams{
		Model:        anthropic.Model(req.Model),
		MaxTokens:    int64(req.MaxTokens),
		System:       []anthropic.BetaTextBlockParam{{Text: req.System}},
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
	}
	if req.Effort != "" && !req.NoEffort {
		p.OutputConfig.Effort = anthropic.BetaOutputConfigEffort(req.Effort)
	}
	if slices.Contains(fallbackModels, req.Model) {
		p.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
		p.Betas = append(p.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01)
	}
	for _, t := range req.Tools {
		props, _ := t.Schema["properties"].(map[string]any)
		var required []string
		if rq, ok := t.Schema["required"].([]any); ok {
			for _, x := range rq {
				required = append(required, fmt.Sprint(x))
			}
		} else if rq, ok := t.Schema["required"].([]string); ok {
			required = rq
		}
		extra := map[string]any{}
		for k, v := range t.Schema {
			if k != "type" && k != "properties" && k != "required" {
				extra[k] = v
			}
		}
		tp := anthropic.BetaToolParam{Name: t.Name, Description: anthropic.String(t.Description),
			InputSchema: anthropic.BetaToolInputSchemaParam{Properties: props, Required: required, ExtraFields: extra}}
		p.Tools = append(p.Tools, anthropic.BetaToolUnionParam{OfTool: &tp})
	}
	for _, m := range req.Msgs {
		switch m.Role {
		case "user":
			p.Messages = append(p.Messages, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(m.Text)))
		case "assistant":
			if native, ok := m.Native.(anthropic.BetaMessageParam); ok {
				p.Messages = append(p.Messages, native)
				continue
			}
			var blocks []anthropic.BetaContentBlockParamUnion
			if m.Text != "" {
				blocks = append(blocks, anthropic.NewBetaTextBlock(m.Text))
			}
			for _, c := range m.Calls {
				blocks = append(blocks, anthropic.NewBetaToolUseBlock(c.ID, c.Input, c.Name))
			}
			p.Messages = append(p.Messages, anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks}})
		case "tool":
			var blocks []anthropic.BetaContentBlockParamUnion
			for _, x := range m.Results {
				blocks = append(blocks, anthropic.NewBetaToolResultBlock(x.ID, x.Content, x.IsError))
			}
			if m.Text != "" {
				blocks = append(blocks, anthropic.NewBetaTextBlock(m.Text))
			}
			p.Messages = append(p.Messages, anthropic.NewBetaUserMessage(blocks...))
		}
	}
	resp, err := b.client.Beta.Messages.New(ctx, p)
	if err != nil {
		return nil, anthropicErr(err)
	}
	rep := &chatReply{Model: string(resp.Model), Native: resp.ToParam(),
		Usage: tokenUsage{In: int(resp.Usage.InputTokens), Out: int(resp.Usage.OutputTokens),
			CacheRead: int(resp.Usage.CacheReadInputTokens), CacheWrite: int(resp.Usage.CacheCreationInputTokens)}}
	var text []string
	for _, blk := range resp.Content {
		switch blk.Type {
		case "text":
			text = append(text, blk.Text)
		case "thinking":
			if blk.Thinking != "" {
				rep.Thinking += blk.Thinking
			}
		case "tool_use":
			rep.Calls = append(rep.Calls, toolCall{ID: blk.ID, Name: blk.Name, Input: blk.Input})
		}
	}
	rep.Text = strings.TrimSpace(strings.Join(text, "\n"))
	switch resp.StopReason {
	case anthropic.BetaStopReasonToolUse:
		rep.Stop = "tool_use"
	case anthropic.BetaStopReasonMaxTokens:
		rep.Stop = "max_tokens"
	case anthropic.BetaStopReasonRefusal:
		rep.Stop = "refusal"
		if resp.StopDetails.Explanation != "" {
			rep.Text = strings.TrimSpace(rep.Text + " " + resp.StopDetails.Explanation)
		}
	case anthropic.BetaStopReasonModelContextWindowExceeded:
		return nil, &modelAPIError{Status: 400, Msg: "the conversation reached the model's context window", Code: "context_length_exceeded"}
	default:
		rep.Stop = "end"
	}
	return rep, nil
}

// anthropicErr turns the SDK's error into the loop's.
func anthropicErr(err error) error {
	var ae *anthropic.Error
	if errors.As(err, &ae) {
		e := &modelAPIError{Status: ae.StatusCode, Type: string(ae.Type()), Msg: ae.Message}
		if e.Msg == "" {
			e.Msg = strings.TrimSpace(ae.Error())
		}
		if ae.Response != nil {
			e.RetryAfter = parseRetryAfter(ae.Response.Header.Get)
		}
		return e
	}
	var ue *url.Error
	if errors.As(err, &ue) || errors.Is(err, context.DeadlineExceeded) {
		return &modelAPIError{Net: true, Msg: err.Error()}
	}
	return err
}
