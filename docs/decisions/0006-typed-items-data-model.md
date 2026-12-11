---
title: 0006 Typed items as the data model
status: current
summary: Nodes exchange lists of items (JSON + binary refs + engine-managed lineage), with JSON Schemas per port, consumed through an iterator API.
---

# 0006. Typed items as the data model

- **Status:** accepted
- **Date:** 2026-12-11

## Context

n8n's item model (lists of items between nodes) is easy to understand for business workflows, but data shapes are unknown until run time, item pairing breaks often, the per-item vs. batch distinction confuses users and binary data is held in memory. Node-RED's single-message model suits developers and IoT but less so business data processing.

## Decision

We will use "typed items": `Item{JSON, Binary (refs only), Lineage}`, lists per port; JSON Schemas per port, declared by nodes or inferred from runs; lineage recorded automatically for 1:1 and 1:N nodes; explicit `PerItem`/`Batch` mode per node; binary data always as references to a content-addressed blob store; nodes consume input via `iter.Seq` so the engine can stream chunks later without SDK changes. Integers are decoded without precision loss.

## Consequences

- Enables autocomplete, design-time validation and AI understanding of workflows.
- Schema inference and lineage tracking add engine complexity.
- The item and SDK contract are a one-way door: changes later break nodes and saved workflows.

## Alternatives considered

- **Node-RED single message** — less suitable for bulk business data.
- **Plain n8n model** — keeps known pain points.
- **Columnar/dataframe model** — powerful for analytics, unfamiliar for automation users.
