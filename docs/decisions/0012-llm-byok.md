---
title: 0012 LLM access via bring-your-own-key
status: current
summary: Tenants bring their own LLM provider credentials (configurable base URL); platform-provided models are an optional later addition.
---

# 0012. LLM access via bring-your-own-key

- **Status:** accepted
- **Date:** 2026-12-11

## Context

cocon will have an LLM node and an operations agent. Tenants differ in data-protection needs; the project should not resell tokens early.

## Decision

We will use BYOK: an `llmProvider` credential type (provider, key, base URL, allowed models) per tenant/project. A configurable base URL covers hosted, EU-hosted and self-hosted (OpenAI-compatible) models. Tenant AI settings choose the agent's default model; LLM nodes may override. Token usage is recorded per node run and agent action. Platform-provided, metered models may be added later for a SaaS offering.

## Consequences

- No token costs for the operator; data-protection choice stays with the tenant.
- Feature quality depends on the model a tenant configures; capabilities (structured output, tool use) must be detected or configured per credential.

## Alternatives considered

- **Platform key only** — billing and data-protection burden on the operator.
