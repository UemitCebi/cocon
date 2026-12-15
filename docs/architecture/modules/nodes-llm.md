---
title: nodes/llm module
status: current
summary: LLM node (llm.prompt@1) — one prompt per item, answered as text or as JSON checked against a schema — with Anthropic Messages and OpenAI-compatible chat completions adapters in plain Go, and the llmProvider credential type (ADR 0035).
related_code:
  - internal/nodes/llm
---

# nodes/llm

## Responsibility

The `llm.prompt@1` node and the `llmProvider` credential type
([ADR 0035](../../decisions/0035-llm-node.md), [ADR 0012](../../decisions/0012-llm-byok.md)).
Requests go through the [netguard](netguard.md) client, so self-hosted
models on private networks need `COCON_HTTP_ALLOWED_CIDRS`.

## Key files

Package `cocon.xebi.io/internal/nodes/llm`.

- `llm.go` — `Node` (`New(client)`), `Describe`, `ValidateParams` (a literal `schema` must compile with [schema](schema.md)'s validator), per-item execution, answer checking, `CredentialType`, provider selection and the shared `post` (status → retryable/permanent).
- `anthropic.go` — Messages API adapter (`anthropic-version: 2026-10-21`, `output_config.format`/`effort`, stop reasons `max_tokens`/`refusal`, usage incl. cache tokens).
- `openai.go` — chat completions adapter (`response_format` json_schema, `max_completion_tokens` for api.openai.com else `max_tokens`, `finish_reason` `length`/`content_filter`, optional key).
- `llm_test.go` — fake providers: request shapes, structured answers, schema misses (retryable, usage still recorded), stop reasons, error classes, credential rules.

## Interfaces / contracts

- Params: `model`, `prompt` (required), `system`, `schema`, `maxTokens` (4096, 1–16000), `effort` (Anthropic), `outputField` (`response`). Output: the input item with `outputField` set to the answer (text, or parsed JSON with a schema); binary data kept. Mode `perItem`, category `action` (fixtures pin it), idempotent.
- Credential `llmProvider`: `provider` (`anthropic`|`openai`), `apiKey` (secret; required for Anthropic), `baseUrl` (openai: include `/v1`), `models` (allowlist). http base URLs with a key only on loopback.
- Errors: answer not JSON or not matching the schema → retryable; cut off at `maxTokens`, declined, bad params or credential → permanent; 408/409/429/5xx and transport → retryable, other 4xx permanent with the provider's error type and message.
- Usage: every answered call reports `sdk.RecordUsage`; the runner stores the sums as `inputTokens`/`outputTokens` in the node run's metrics.

## Gotchas

- Only the schema keywords cocon's validator supports are allowed, even if a provider supports more.
- Requests are not streamed: answers above 16000 tokens need a later streaming mode.
- `TestLLMNode` (`internal/api`) is the end-to-end reference: fixtures, a real run through a fake Anthropic API, metrics, and a schema miss retried.
