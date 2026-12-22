# Bring your own model

prism supplies the agent loop, the read-only tools, the sandbox, the verifier, the learning and the GitHub workflow. The model is yours to pick: Claude Code, the Anthropic API, OpenAI (or any OpenAI-compatible endpoint: Azure OpenAI, OpenRouter, vLLM, LM Studio), Ollama on your own hardware, or 100+ providers through a LiteLLM proxy (Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek...). Back to the [README](../README.md); what each provider needs to start is in [setup.md](setup.md#install).


prism is the harness; the model is a setting. Settings → Model provider (or the **Model** step of onboarding) picks
one of five providers and, for each role, a model from the list the provider reports (or any id you type):

- **main**: reviews, chats, indexing, dreaming, the explainer on deep reviews, and verifying risky findings;
- **fast**: quick reviews, the explainer on standard reviews, and verifying low-risk findings.

| | Claude Code | Anthropic API | OpenAI (and compatible) | Ollama | LiteLLM |
| --- | --- | --- | --- | --- | --- |
| Agent loop and tools | Claude Code's own (`Read`, `Grep`, `Glob`) | prism's (`Read`, `Grep`, `Glob`, `LS`) | prism's | prism's | prism's |
| Final answer | `--json-schema` | a `submit` tool with the same schema, checked by prism | the same, then `response_format` json_schema if the model won't call it | the same, then Ollama's JSON-schema `format` | like OpenAI; back to `submit` when the backend refuses json_schema |
| Live steps and run log | yes | yes | yes | yes | yes |
| Cost | the CLI's estimate; the 5-hour window on a subscription | estimated from the price table | estimated from the price table | $0 | what the proxy reports (`x-litellm-response-cost`), else the estimate |
| Code changes (`@<your app> fix this`) | yes (`--restricted`) | no: prism answers, the change is yours | no | no | no |
| Defaults (main / fast) | `opus` / `sonnet` | `claude-opus-5-5` / `claude-sonnet-5-5` | `gpt-6.2-sol` / `gpt-6.1-terra` | none: pick a pulled model | none: pick a `model_name` |

With the API providers and Ollama, prism runs its own loop: the prompt, tool calls answered by prism inside the
run's directories, until the model submits its answer or runs out of turns or time. The answer is checked against the
same JSON schema Claude Code gets and sent back once with the error if it doesn't match. Rate limits (429) and server
errors (5xx) are retried with backoff, honouring `Retry-After`. Auth errors, rate limits, overload, a prompt too long
for the model's context and an answer that never matches the schema each get their own message.

- **OpenAI-compatible endpoints**: set `OPENAI_BASE_URL` (or the base URL in Settings) for Azure OpenAI, OpenRouter,
  vLLM, LM Studio and the like. prism uses Chat Completions with function tools, which they all speak.
- **Ollama**: prism talks to Ollama's own API (`/api/chat`), not its OpenAI-compatible one, because only the native
  API lets prism set the context window (`num_ctx`, `PRISM_OLLAMA_NUM_CTX`, default 65536; Ollama's default is far
  too small for a review), constrain the final answer with a JSON schema (`format`), and ask which models can call
  tools (`/api/show`). Setup warns when the chosen model can't. Small local models review far less well than the
  hosted ones; use the largest tool-capable model your machine runs comfortably.
- **Plain http and keys**: a key is sent over plain `http://` only to this machine or a private network (a Docker
  service name, a `.local` or `.internal` host, a private address); to a public address it needs `https://`.
- **A second opinion**: the verifier can run on another provider and model than the reviewer (Settings → Model
  provider, or `PRISM_VERIFY_PROVIDER` and `PRISM_VERIFY_MODEL`), so findings are checked by another model family.
  A provider with no default model (Ollama, LiteLLM) needs its model: without one the reviewer's provider verifies,
  and the start-up log says so.
- **Cost estimates**: prism prices tokens with a small built-in table. Override or add models in
  `<data dir>/prices.json`, dollars per million tokens:
  `{"my-model": {"in": 2.0, "out": 10.0, "cache_read": 0.2, "cache_write": 2.5}}`. A model not in the table is
  priced at the dearest built-in price on Anthropic's or OpenAI's own API, so budgets still hold, and counts its
  tokens and $0 on any other server (an OpenAI-compatible base URL, a LiteLLM proxy that doesn't report cost).
- **Incremental reviews**: the provider and the models are part of prism's engine fingerprint, so switching provider
  or model verifies carried findings again instead of reusing another model's verdicts.

## Any model through LiteLLM

prism doesn't embed [LiteLLM](https://docs.litellm.ai) (it is Python); it talks to a LiteLLM proxy you run, which
puts 100+ providers (Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek...) behind one OpenAI-compatible API. A
minimal `litellm_config.yaml`:

```yaml
model_list:
  - model_name: gemini-pro               # the name prism uses
    litellm_params:
      model: gemini/gemini-2.5-pro
      api_key: os.environ/GEMINI_API_KEY
  - model_name: gpt-6.1-sol
    litellm_params:
      model: openai/gpt-6.1-sol
      api_key: os.environ/OPENAI_API_KEY
```

Start the proxy (from LiteLLM's Docker quick start):

```sh
export GEMINI_API_KEY=... OPENAI_API_KEY=...
export LITELLM_MASTER_KEY="sk-<a long random key>"
docker run \
  -v "$PWD/litellm_config.yaml:/app/config.yaml:ro" \
  -e GEMINI_API_KEY -e OPENAI_API_KEY -e LITELLM_MASTER_KEY \
  -p 127.0.0.1:4000:4000 \
  docker.litellm.ai/berriai/litellm:latest \
  --config /app/config.yaml
```

Then pick **LiteLLM** in Settings → Model provider (or `PRISM_PROVIDER=litellm`): the proxy URL (default
`http://localhost:4000`, or `LITELLM_BASE_URL`), its master key or a virtual key (`LITELLM_API_KEY`; leave it empty if
the proxy has no auth), and for each role a `model_name` from its config. The check lists the proxy's models
(`/v1/models`) and, from `/model/info`, warns about a model whose `supports_function_calling` is false: prism's loop
needs tool calling. Each run's cost is the one the proxy reports (`x-litellm-response-cost`), else prism's estimate.
When a backend refuses a JSON-schema `response_format`, prism asks for the answer through its `submit` tool instead;
when a model's output limit is under prism's 32k, the request is sent again with 8k. With Docker Compose, the
commented-out `litellm` service in `docker-compose.yml` runs the proxy next to prism (`LITELLM_BASE_URL=http://litellm:4000`).
