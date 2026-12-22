# Providers & Models

An agent's `model` is a model ID such as `vertexai.claude-opus-4-6` or `kimi.kimi-k3`; the prefix selects the provider. Credentials come from `providers.<name>` in `.opencode.json` or from the environment variables below. The full list of model IDs is in the `opencode-schema.json` enum (generated from `internal/llm/models`).

## Supported models

| Provider | Models |
|----------|--------|
| **OpenAI** | GPT-6.3 Astra, GPT-6.2 Sol |
| **Anthropic** | Claude 5.6 Opus (1M), Claude 5.6 Sonnet (1M), Claude 5.5 Opus (1M), Claude 5 Opus (1M), Claude Fable 5.1 (1M), Claude Fable 5 (1M), Claude 4.8 Opus (1M), Claude 4.7 Opus (1M), Claude 5.5 Sonnet (1M), Claude 5 Sonnet (1M), Claude 4.6 Sonnet (1M), Claude 4.6 Opus (1M), Claude 5.5 Haiku (1M), Claude 4.5 Haiku |
| **Google Gemini** | Gemini 3.0 Pro, Gemini 3.0 Flash |
| **AWS Bedrock** | Claude 5.6 Opus (1M, global/US), Claude 5.6 Sonnet (1M, global/US/India), Claude 5.5 Opus (1M)(EU/Global), Claude 5 Opus (1M)(EU/Global), Claude Fable 5.1 (1M)(EU/Global), Claude Fable 5 (1M)(EU/Global), Claude 4.8 Opus (1M)(EU/Global), Claude 4.7 Opus (1M)(EU/Global), Claude 5.5 Sonnet (1M)(EU/Global), Claude 5 Sonnet (1M)(EU/Global), Claude 4.6 Sonnet (1M)(EU/Global), Claude 4.6 Opus (1M)(EU/Global), Claude 5.5 Haiku (1M)(EU/Global), Claude 4.5 Haiku (EU/Global), Kimi K3.1 (1M)(US/Global), Kimi K3 (1M)(US/Global), GPT-6.3 Astra (US/Global), GPT-6.2 Sol (US/Global), GPT-6.1 Sol (US/Global), GPT-6.1 Terra (US/Global) |
| **VertexAI** | Claude 5.6 Opus (1M), Claude 5.6 Sonnet (1M), Gemini 3.0 Pro, Gemini 3.0 Flash, Claude 5.5 Opus (1M), Claude 5 Opus (1M), Claude Fable 5.1 (1M), Claude Fable 5 (1M), Claude 4.8 Opus (1M), Claude 4.7 Opus (1M), Claude 5.5 Sonnet (1M), Claude 5 Sonnet (1M), Claude 4.6 Sonnet (1M), Claude 4.6 Opus (1M), Claude 5.5 Haiku (1M), Claude 4.5 Haiku |
| **YandexCloud** | Alice AI LLM, YandexGPT Pro 5.1, YandexGPT Pro 5, YandexGPT Lite 5, DeepSeek V3.2, Qwen3 235B, Qwen3.5 35B, gpt-oss-120b |
| **Kimi (Moonshot)** | Kimi K3.2 Flash (1M), Kimi K3.1 Pro (1M), Kimi K3.1 Pro Highspeed (1M), Kimi K3 (1M), Kimi K2.7 Code, Kimi K2.7 Code Highspeed |
| **Local** | Any OpenAI-compatible API |

## Claude Opus 5.6 and Sonnet 5.6

| Route | Opus | Sonnet |
|---|---|---|
| Anthropic | `claude-5.6-opus` | `claude-5.6-sonnet` |
| Bedrock global | `bedrock.claude-opus-5-6` | `bedrock.claude-sonnet-5-6` |
| Bedrock US | `bedrock.us-claude-opus-5-6` | `bedrock.us-claude-sonnet-5-6` |
| Bedrock India | — | `bedrock.in-claude-sonnet-5-6` |
| Vertex AI | `vertexai.claude-opus-5-6` | `vertexai.claude-sonnet-5-6` |

Both models use a 1,000,000-token context window and up to 128,000 output tokens. Adaptive thinking is always on. Choose `low`, `medium` (default), `high`, `xhigh` or `max`. Both support attachments, task budgets and tool search. Forced tool choice is unavailable, so rescue turns keep automatic tool choice.

Standard USD per million tokens, with five-minute cache writes:

| Model | Input | Output | Cache write | Cache read |
|---|---:|---:|---:|---:|
| [Opus 5.6](https://platform.claude.com/docs/en/models/opus-5-6/overview) | 4 | 20 | 5 | 0.20 |
| [Sonnet 5.6](https://platform.claude.com/docs/en/models/sonnet-5-6/overview) | 2 | 10 | 2.50 | 0.10 |

Bedrock sends the full inference profile ID, such as `global.anthropic.claude-sonnet-5-6`. The catalog applies the [10% geographic premium](https://platform.claude.com/docs/en/about-claude/pricing) to US and India profiles. Vertex AI uses standard global rates and the undated identifiers `claude-opus-5-6` and `claude-sonnet-5-6`. Check the [Bedrock Opus](https://docs.aws.amazon.com/bedrock/latest/userguide/model-card-anthropic-claude-opus-5-6.html) and [Sonnet](https://docs.aws.amazon.com/bedrock/latest/userguide/model-card-anthropic-claude-sonnet-5-6.html) cards for region availability. Neither has a listed EU inference profile at launch.

## Config-defined models

`customModels` adds Bedrock models without a release, for example a newcomer for a [model pool](flows.md#model-pools-and-shadow-runs). Config load registers every entry into the catalog before it validates agents, so agents, flow step `model` values and pools accept the id like a built-in's, and the Bedrock client routes it by `wire`.

```json
{
  "customModels": [
    {
      "id": "bedrock.acme-large",
      "name": "Bedrock US: Acme Large",
      "provider": "bedrock",
      "wire": "openai-chat",
      "apiModel": "us.acme.large-v1",
      "costPer1MIn": 1.5,
      "costPer1MOut": 6,
      "costPer1MInCached": 1.875,
      "costPer1MOutCached": 0.15,
      "contextWindow": 400000,
      "defaultMaxTokens": 64000,
      "canReason": true,
      "supportsXHighThinking": true,
      "defaultReasoningEffort": "medium"
    }
  ]
}
```

| Field | Notes |
|---|---|
| `id` | Required, `^bedrock\.[a-z0-9][a-z0-9._-]*$`. An id that is already a built-in model is ignored with a warning; the built-in wins. |
| `provider` | Required, `bedrock`. |
| `wire` | Required. `anthropic-messages` for Claude, `openai-chat` for models InvokeModel serves with chat-completions bodies (Kimi, GPT). |
| `apiModel` | Required. The model or inference-profile id Bedrock gets. |
| `costPer1MIn`, `costPer1MOut` | Required, positive, USD per million tokens. `costPer1MInCached` (cache writes) and `costPer1MOutCached` (cache reads) default to 0. |
| `contextWindow`, `defaultMaxTokens` | Required, positive; output at most the window. |
| `canReason`, `supportsMaximumThinking`, `supportsXHighThinking`, `supportsAttachments` | Capabilities. The thinking flags need `canReason`. |
| `supportsAdaptiveThinking`, `supportsTaskBudget`, `supportsToolSearch`, `rejectsForcedToolChoice` | Anthropic request features; `anthropic-messages` only. |
| `longContextThreshold`, `longContextCostMultiplier`, `longContextOutputCostMultiplier` | Long-prompt pricing; threshold and multiplier go together, the output multiplier is optional. |
| `defaultReasoningEffort` | A level the model accepts; used when an agent sets none. |

Any other violation of these rules fails the config load. Entries are registered once per load; restart to change them.

## Credentials

```json
{
  "providers": {
    "openai": { "apiKey": "..." },
    "anthropic": { "apiKey": "..." },
    "gemini": { "apiKey": "..." },
    "vertexai": {
      "project": "your-project-id",
      "location": "us-central1"
    },
    "yandexcloud": { "apiKey": "..." }
  }
}
```

| Variable | Purpose |
|----------|---------|
| `ANTHROPIC_API_KEY` | Anthropic Claude models |
| `OPENAI_API_KEY` | OpenAI models |
| `GEMINI_API_KEY` | Google Gemini models |
| `VERTEXAI_PROJECT` | Google Cloud VertexAI |
| `VERTEXAI_LOCATION` | Google Cloud VertexAI |
| `VERTEXAI_LOCATION_COUNT` | VertexAI token count endpoint (global doesn't support) |
| `AWS_ACCESS_KEY_ID` | AWS Bedrock |
| `AWS_SECRET_ACCESS_KEY` | AWS Bedrock |
| `AWS_REGION` | AWS Bedrock |
| `YANDEXCLOUD_API_KEY` | YandexCloud AI Studio API key |
| `YANDEXCLOUD_FOLDER_ID` | YandexCloud folder ID (required for model URI) |
| `MOONSHOT_API_KEY` | Kimi (Moonshot) models |
| `KIMI_API_KEY` | Alias for `MOONSHOT_API_KEY` |
| `LOCAL_ENDPOINT` | Self-hosted model endpoint |
| `LOCAL_ENDPOINT_API_KEY` | Self-hosted model API key |

## Self-hosted models

```bash
export LOCAL_ENDPOINT=http://localhost:1235/v1
export LOCAL_ENDPOINT_API_KEY=secret
```

```json
{
  "agents": {
    "coder": {
      "model": "local.granite-3.3-2b-instruct@q8_0"
    }
  }
}
```

## LiteLLM proxy

Point a provider at a LiteLLM passthrough route with `baseURL` and pass the proxy key as a header:

```json
{
  "providers": {
    "vertexai": {
      "apiKey": "litellm-api-key",
      "baseURL": "https://localhost/vertex_ai",
      "headers": {
        "x-litellm-api-key": "litellm-api-key"
      }
    }
  }
}
```

## YandexCloud

YandexCloud AI Studio provides an OpenAI-compatible API. Set both environment variables:

```bash
export YANDEXCLOUD_API_KEY="AQVN..."
export YANDEXCLOUD_FOLDER_ID="b1g..."
```

The folder ID is required for constructing model URIs (`gpt://<folder_id>/<model_path>`). If not set, the provider will fail with a clear error message.

## Kimi (Moonshot)

### K3.2 Flash

Use `kimi.kimi-k3.2-flash` with the Kimi provider. It sends `kimi-k3.2-flash` over the Messages API. For a Kimi Code subscription set `providers.kimi.baseURL` to `https://api.kimi.ai/coding` and supply the matching key through the environment. The [Kimi Code](https://www.kimi.com/code/docs/en/) and public API platform rollouts are separate.

[Flash](https://platform.kimi.ai/docs/guide/kimi-k3-2-flash-quickstart) supports images, tools, streaming and a 1,048,576-token context. Its default output limit is 131,072. Thinking is always on with `low`, `medium`, `high`, `xhigh` or `max` (default) effort. Use automatic tool choice. [Standard prices per million tokens](https://platform.kimi.ai/docs/pricing/chat) are $0.30 input, $1.20 output, $0.30 per five-minute cache write and $0.006 per cache read.

**Preparing for Bedrock.** AWS has not published a Flash profile or rates. If a deployment offers Flash via the Kimi Chat Completions wire, supply the confirmed profile and four USD rates to this command and merge the resulting entry into [customModels](#config-defined-models). Check the model limits and test the profile with `scripts/probe_bedrock_tools.sh "$PROFILE"` before routing traffic. The Bedrock route has only been checked offline.

```bash
jq -n --arg profile "$PROFILE" --argjson input "$INPUT" --argjson output "$OUTPUT" \
  --argjson write "$CACHE_WRITE" --argjson read "$CACHE_READ" '{
  customModels: [{
    id:"bedrock.kimi-k3.2-flash", name:"Bedrock: Kimi K3.2 Flash",
    provider:"bedrock", wire:"openai-chat", apiModel:$profile,
    costPer1MIn:$input, costPer1MOut:$output,
    costPer1MInCached:$write, costPer1MOutCached:$read,
    contextWindow:1048576, defaultMaxTokens:131072, supportsAttachments:true,
    canReason:true, supportsMaximumThinking:true, supportsXHighThinking:true,
    defaultReasoningEffort:"max"
  }]
}'
```

### Other Kimi models

Kimi K3 is served through Moonshot's Anthropic-compatible endpoint (`https://api.moonshot.ai/anthropic`) — the same integration path Moonshot documents for Claude Code — so it gets streaming thinking, tool-call streaming, vision, and reasoning replay out of the box:

```bash
export MOONSHOT_API_KEY="sk-..."   # KIMI_API_KEY works as an alias
```

Kimi K3 reasons by default; when `reasoningEffort` is not set for an agent it resolves to `max` (the only effort level K3 exposes at launch). Override the endpoint with `providers.kimi.baseURL` if needed:

```json
{
  "providers": { "kimi": { "apiKey": "sk-..." } },
  "agents": { "coder": { "model": "kimi.kimi-k3" } }
}
```

Token counting uses Moonshot's [estimate-token-count endpoint](https://platform.kimi.ai/docs/api/estimate) rather than the Anthropic `count_tokens` route. Its URL is derived from `providers.kimi.baseURL` by removing a trailing `/anthropic` and appending `/v1/tokenizers/estimate-token-count`. The estimator accepts the model and messages (including the system prompt and images), but not tool schemas; OpenCode therefore takes the larger of its result and the local estimate that includes tools. Endpoint errors fall back to local estimation, and a 404/405 disables further estimator calls for that provider client.

Kimi K3.1 Pro (`kimi.kimi-k3.1-pro`) and K3.1 Pro Highspeed (`kimi.kimi-k3.1-pro-highspeed`) use the same native endpoint. Both have a 1,048,576-token context, 131,072 default output tokens, vision, and reasoning effort `low`/`high`/`max` (default `max`). Official USD prices per million tokens are **$2 input / $10 output / $0.20 cache reads** for Pro and **$4 / $20 / $0.20** for Highspeed. Default 5-minute cache writes cost $2 and $4 respectively; no long-context surcharge applies. These require a pay-as-you-go Moonshot API key; Kimi Code subscription endpoints may accept only the `k3` alias. Bedrock serves the Highspeed variant as Kimi K3.1 (see below). Sources: [Kimi pricing](https://platform.kimi.ai/), [model guide](https://platform.kimi.ai/docs/guide/kimi-k3-1-pro-quickstart), [AWS model list](https://docs.aws.amazon.com/bedrock/latest/userguide/model-cards-moonshot-ai.html).

Kimi K2.7 Code (`kimi.kimi-k2.7-code`) and its faster, double-priced Highspeed variant (`kimi.kimi-k2.7-code-highspeed`) ride the same endpoint with a 256K context. They accept every effort level from `low` to `max`, so an unset `reasoningEffort` keeps the client default (`high`) instead of being pinned to `max`.

Kimi K3 is also available on AWS Bedrock as `bedrock.kimi-k3` (global profile) and `bedrock.us-kimi-k3` (US profile; there is no EU profile yet). Bedrock serves it with OpenAI chat-completions bodies rather than Anthropic Messages, so it is sent through the OpenAI client, with the requests rewritten onto Bedrock's InvokeModel routes. That means it works through the same `providers.bedrock` config and the LiteLLM Bedrock passthrough as the Claude models. Reasoning goes through the OpenAI-style `reasoning_effort` field but keeps K3's levels: `reasoningEffort` `low`/`high`/`max`, defaulting to `max` as on the `kimi` provider (Bedrock also accepts `medium`; `xhigh` folds to `high`). Bedrock caches the prompt prefix automatically, so no cache breakpoints are needed.

Kimi K3.1 is on Bedrock as `bedrock.kimi-k3.1` (global) and `bedrock.us-kimi-k3.1` (US), the model AWS lists as "Kimi K3.1 Pro - Highspeed" (launched 2026-11-04; no EU profile). It rides the same OpenAI chat-completions path as K3, but takes every effort level from `low` to `max`, `xhigh` included, and still defaults to `max`. Prices per million tokens are **$4 input / $20 output / $5 cache writes / $0.20 cache reads** on the global profile, 10% more on the US one; 1,048,576-token context, 131,072 default output tokens, vision. Source: [AWS model list](https://docs.aws.amazon.com/bedrock/latest/userguide/model-cards-moonshot-ai.html).

## GPT-6 on OpenAI and Bedrock

| Model | Direct OpenAI | Bedrock global | Bedrock US |
|---|---|---|---|
| GPT-6.3 Astra | `gpt-6.3-astra` | `bedrock.gpt-6.3-astra` | `bedrock.us-gpt-6.3-astra` |
| GPT-6.2 Sol | `gpt-6.2-sol` | `bedrock.gpt-6.2-sol` | `bedrock.us-gpt-6.2-sol` |

OpenAI auto-selection defaults to Sol. Replace explicit `o3`, `o4-mini` and `gpt-5` settings in agents, overrides and pools with one of the new IDs. Both models support image input, a 1,050,000-token context window, a 128,000-token output budget and `low`, `medium` (default), `high`, `xhigh` and `max` reasoning effort.

On direct OpenAI, tool turns and histories containing tool calls use `/v1/responses` with `store: false`. Text-only requests without tools use Chat Completions. A custom OpenAI endpoint must serve both APIs. The opt-in command `go test -tags bedrock_live -run TestOpenAILiveToolRoundTrip ./internal/llm/provider/` uses `OPENAI_API_KEY` against the first-party API.

The Bedrock profiles use InvokeModel via the existing OpenAI chat adapter. **Live Bedrock tool calls for Astra and Sol remain unverified.** The account must have model access through AWS Marketplace. Run the two-turn probe below on the selected profile before adding it to a pool. [Astra on OpenAI](https://developers.openai.com/api/docs/models/gpt-6.3-astra) · [Sol on OpenAI](https://developers.openai.com/api/docs/models/gpt-6.2-sol) · [Astra on AWS](https://docs.aws.amazon.com/bedrock/latest/userguide/model-card-openai-gpt-6-3-astra.html) · [Sol on AWS](https://docs.aws.amazon.com/bedrock/latest/userguide/model-card-openai-gpt-6-2-sol.html)

OpenAI's GPT-6.1 Sol and Terra are registered as `bedrock.gpt-6.1-sol` / `bedrock.us-gpt-6.1-sol` and `bedrock.gpt-6.1-terra` / `bedrock.us-gpt-6.1-terra`. Like Kimi they take OpenAI chat-completions bodies on Bedrock's InvokeModel routes, so they use `providers.bedrock` and the LiteLLM Bedrock passthrough. There is no EU profile: keep them away from client data.

| Model | Input | Output | Cache write | Cache read | Efforts |
|---|---|---|---|---|---|
| GPT-6.3 Astra | $8 | $40 | $10 | $0.40 | `low`–`max` |
| GPT-6.2 Sol | $2 | $10 | $2.50 | $0.10 | `low`–`max` |
| GPT-6.1 Sol | $2 | $10 | $2.50 | $0.10 | `low`–`max` |
| GPT-6.1 Terra | $1 | $5 | $1.25 | $0.05 | `low`–`high` |

The catalog uses standard direct OpenAI prices per million tokens for the global profile and adds 10% for the US profile. A prompt over 272,000 tokens bills the whole request at 2x input and 1.5x output (`LongContextOutputCostMultiplier`). The two GPT-6.1 models default to effort `medium` when an agent sets none, allow 128,000 output tokens and run without attachments. The 1,050,000-token context and Terra's effort levels are not on the Bedrock cards yet; Terra's `xhigh` / `max` fold to `high`.

**Pending tool-call verification.** OpenAI documents GPT-6.1 tool calling for the Responses API, while these entries send Chat Completions. Do not give either model traffic before a tool-call round trip through the deployment's Bedrock route has succeeded. `scripts/probe_bedrock_tools.sh` runs one (tool call, then tool result and answer) for the Kimi K3.1 and GPT-6 profiles, or for the profiles given as arguments; `PROBE_REASONING_EFFORT` adds a `reasoning_effort`. The same round trip through the harness's own Bedrock client, on both the send and stream paths, is an opt-in test:

```bash
export LOCAL_ENDPOINT=https://litellm.example LOCAL_ENDPOINT_API_KEY=...
scripts/probe_bedrock_tools.sh
go test -tags bedrock_live -run TestBedrockLiveToolRoundTrip ./internal/llm/provider/
```

## OpenAI-compatible reasoning continuity

The Chat Completions adapter retains JSON string `reasoning_content` and `reasoning` fields from streaming and non-streaming responses, including Bedrock Kimi. Completed reasoning is stored separately from assistant text in the existing message JSON. After a tool result or session restart, it is replayed under the observed field only when the provider, model ID, API model and endpoint/dialect match. Endpoint identity is stored as a digest; changing the endpoint under the same model alias disables replay of its old reasoning.

Absent, empty, null, array and object values are not converted into reasoning text. Opaque formats such as `reasoning_details` are unsupported. Legacy unsigned previews without origin metadata remain display-only. Interrupted streams never acquire replay metadata; streams retry only before visible output, preventing duplicated previews. Native Claude signed/redacted thinking and cache breakpoints are unchanged, and first-party OpenAI requests receive no scalar reasoning fields.

This repairs transport continuity; it is not evidence of a particular cost reduction. Replay can increase input tokens, so measure net usage and retries for the affected routes before claiming savings.

Anthropic tool-call history preserves numeric JSON argument types and exact digits, including IDs above `2^53`. Canonical raw JSON is used at the SDK serialization boundary so these values are neither rounded nor converted to strings; this applies to ordinary calls as well as composed MCP reads.

## Stalled streams

Anthropic, OpenAI and Gemini streams time out after five minutes without an event. `OPENCODE_PROVIDER_STREAM_INACTIVITY_TIMEOUT` retains its existing override. The agent resends a stalled model turn at most twice, then fails it with a stall error. The max-turns wrap-up keeps its existing fallback: return any previously accepted structured output and mark the run as turn-exhausted. Recap and compaction calls each have their own two-resend stall budget, independent of the main iteration. HTTP rate-limit and transient-error retry policies are separate and unchanged.

Before each stall resend, the agent discards the unfinished assistant response and adds pending inbox messages to the request. It also delivers pending input before the first model call when a session runs again. Input arriving during a model or tool call waits for that call to end; it never interrupts it. Input left after the final failed call remains unacknowledged for the next run.

## Gateway failures

Anthropic-compatible clients retry an HTTP 502 with an HTML, plain-text or empty
body at most twice, after 2 and 4 seconds. Streaming calls retry only before any
output reaches the consumer. A JSON 502 or any HTTP 504 stays outside this retry
policy. Gateway responses follow these limits even when their bodies mention a
transport reset. Once retries run out, the error is classified as transient for
the flow runner's existing postpone-and-resume handling. Ordinary bridge turns
receive a failure reason and a prompt to resend their message.
