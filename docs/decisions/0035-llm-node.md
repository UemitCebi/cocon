---
title: 0035 LLM node and provider adapters
status: current
summary: The node llm.prompt@1 sends one prompt per item and adds the answer to the item, as text or, with a JSON Schema, as parsed JSON that cocon checks against the schema (a miss is retryable). The llmProvider credential of ADR 0012 selects one of two adapters written in plain Go, without provider SDKs - Anthropic's Messages API (structured answers through output_config.format) and OpenAI-style chat completions with a configurable base URL, which covers OpenAI, Azure, Gemini, Ollama, vLLM, OpenRouter and gateways. Requests go through the network guard; fixtures must pin the node or list it in live. Token usage is recorded through an optional sdk.RecordUsage and stored as inputTokens and outputTokens in the node run's metrics, also when the run fails. No tool calling, streaming, embeddings or cost calculation yet.
---

# 0035. LLM node and provider adapters

- **Status:** accepted
- **Date:** 2026-12-15

## Context

"Agents decide, cocon executes" ([ADR 0026](0026-positioning.md)): an agent
designs a workflow once, and cocon runs it unattended. Many such workflows
need a small judgment per record - classify a ticket, extract fields from an
email, summarize a document - which an LLM does well and cheaply. The agent
should not have to be present for that. [ADR 0012](0012-llm-byok.md) settled
bring-your-own-key with an `llmProvider` credential and per-run token
records; this ADR settles the node and how cocon talks to providers.

Ready-made Go libraries put many providers behind one API (llmkit-go, GoAI,
go-llm, LangChainGo and others), and most providers and gateways accept
OpenAI-style chat completions. The libraries are young, broad, and bring
their own HTTP handling; the OpenAI-compatible shapes all differ a little,
and Anthropic recommends its own API for structured output.

## Decision

- **Node `llm.prompt@1`**, per item: `model` and `prompt` (required),
  `system`, `schema`, `maxTokens` (default 4096, at most 16000: requests are
  not streamed), `effort` (Anthropic only) and `outputField` (default
  `response`). The answer is added to the item; its other fields are kept.
  There is no `temperature`: current Anthropic models reject sampling
  parameters.
- **Structured answers.** With `schema`, the answer is parsed JSON and
  checked against the schema with cocon's own validator, so only its
  keywords may be used (checked at save time). An answer that is not JSON or
  misses the schema is a retryable error: another attempt usually succeeds,
  and the node's retry policy decides. An answer cut off at `maxTokens`, or
  one the model declined, fails permanently.
- **Two adapters, no SDKs.**
  - `anthropic`: `POST {base}/v1/messages` with `anthropic-version:
    2026-10-21`; a schema goes into `output_config.format` (`json_schema`),
    effort into `output_config.effort`; thinking blocks are skipped and the
    text blocks are the answer. Forced tool use is not used (current models
    reject it).
  - `openai`: `POST {base}/chat/completions`, default base
    `https://api.openai.com/v1`; a schema goes into `response_format`
    (`json_schema`). `max_completion_tokens` for OpenAI itself, `max_tokens`
    for other bases, which most compatible servers expect. The API key is
    optional (local Ollama).
  Both are plain `net/http` through the node's netguard client, like every
  other outbound call ([ADR 0018](0018-credentials-and-outbound-http.md)).
  Errors: 408, 409, 429, 5xx (including Anthropic's 529) and transport
  errors are retryable; other 4xx permanent, with the provider's error type
  and message, never the key.
- **Credential `llmProvider`** (ADR 0012): `provider` (`anthropic` or
  `openai`), `apiKey` (secret; required for Anthropic), `baseUrl`, `models`
  (an optional comma-separated allowlist the node enforces). A base URL with
  an API key must be https, except on loopback.
- **Tests.** The node has category `action`: fixtures must pin it or list
  it in `live` ([ADR 0028](0028-test-fixtures.md)), so tests cost nothing
  and give the same result every time.
- **Usage.** `sdk.RecordUsage(out, sdk.Usage{InputTokens, OutputTokens})` is
  an optional engine feature like `Respond`; the runner adds the calls up and
  stores `inputTokens` and `outputTokens` in `node_runs.metrics`, also when
  the run fails afterwards (the tokens were spent). Input tokens include
  Anthropic's cache reads and writes. No cost is calculated.

## Consequences

- Workflows can classify, extract and summarize per record with the
  tenant's own provider, including EU-hosted and self-hosted models.
- Adding a provider means one adapter of about 100 lines; a provider that
  speaks one of the two shapes needs none.
- Not yet: tool calling, streaming (so no answers above 16000 tokens),
  images and documents, embeddings, prompt caching controls, cost
  calculation and a Prometheus counter for tokens. Each comes when a
  workflow needs it.
