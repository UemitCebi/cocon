---
title: Architecture Decision Records
status: current
summary: Index of ADRs — the append-only log of why the system is the way it is.
---

# Decisions (ADRs)

An **Architecture Decision Record** captures one significant, hard-to-reverse
choice: the context, the decision, and its consequences. ADRs are
**append-only** — you do not edit an accepted decision to change its meaning.
To change direction, add a new ADR that supersedes the old one and set the old
one's status to `deprecated`.

Copy [`_template.md`](_template.md) to `NNNN-short-title.md` (next number).

## Log

Newest first.

- [0056 Google Workspace delegated OAuth2](0056-google-oauth.md) — accepted
- [0055 Microsoft Drive downloads](0055-drive-downloads.md) — accepted
- [0054 Delegated OAuth2 and next URLs in declarative nodes](0054-declarative-oauth-pagination.md) — accepted
- [0053 OAuth2 authorization code](0053-oauth2-authorization-code.md) — accepted

- [0052 Embedded review UI](0052-review-ui.md) — accepted

- [0045 Crystallization](0045-crystallization.md) — accepted
- [0046 Release artifacts — signed multi-arch image](0046-release-artifacts.md) — accepted
- [0047 Cross-tenant function owners use role policies instead of BYPASSRLS](0047-rls-role-policies.md) — accepted
- [0044 Binary data in the Code node](0044-code-node-binary.md) — accepted
- [0043 Split Out keeps binary data](0043-split-out-binary.md) — accepted
- [0042 Binary data in fixtures](0042-binary-data-in-fixtures.md) — accepted
- [0041 Reading email over IMAP](0041-imap.md) — accepted
- [0040 Deduplication across executions](0040-deduplication.md) — accepted
- [0039 SFTP files](0039-sftp.md) — accepted
- [0038 S3 as blob backend](0038-s3-blob-backend.md) — accepted
- [0037 S3 objects](0037-s3.md) — accepted
- [0036 Sending email over SMTP](0036-email-send.md) — accepted
- [0035 LLM node and provider adapters](0035-llm-node.md) — accepted
- [0034 OAuth2 client credentials in the HTTP Request node](0034-oauth2-client-credentials.md) — accepted
- [0024 Error workflows, sub-workflows, retention and binary data](0024-workflow-plumbing.md) — accepted
- [0025 Declarative node format](0025-declarative-nodes.md) — accepted
- [0026 Positioning: agents decide, cocon executes](0026-positioning.md) — accepted
- [0027 Workflows as code](0027-workflows-as-code.md) — accepted
- [0028 Test fixtures](0028-test-fixtures.md) — accepted
- [0023 Trigger model, webhooks, schedules and durable waits](0023-triggers-and-durable-waits.md) — accepted
- [0022 One-way doors settled before slice 2](0022-one-way-doors.md) — accepted
- [0021 Folders, groups and personal projects move to the UI and teams slices](0021-defer-folders-groups-personal-projects.md) — accepted
- [0020 Observability — Prometheus metrics, OTel traces, structured logs](0020-observability.md) — accepted
- [0019 Authentication, API tokens and authorization (slice 1)](0019-authentication-and-authorization.md) — accepted
- [0018 Credential encryption and guarded outbound HTTP](0018-credentials-and-outbound-http.md) — accepted
- [0017 AGPL-3.0 for the engine, Apache-2.0 for the node SDK](0017-licensing.md) — accepted
- [0016 Expression syntax and evaluation semantics](0016-expression-semantics.md) — accepted
- [0015 Code node runs on modernc.org/quickjs](0015-code-node-modernc-quickjs.md) — accepted
- [0014 Job queue on the node_runs table](0014-job-queue-implementation.md) — accepted
- [0013 Graph execution semantics](0013-graph-execution-semantics.md) — accepted
- [0012 LLM access via bring-your-own-key](0012-llm-byok.md) — accepted
- [0011 Projects, groups and RBAC as access model](0011-access-model.md) — accepted
- [0010 Three-tier node system with WASM plugins](0010-node-tiers-wasm-plugins.md) — accepted
- [0009 Content-addressed versions with draft/publish in Postgres](0009-versioning-draft-publish.md) — accepted
- [0008 JavaScript Code node in a sandbox](0008-code-node-sandbox.md) — superseded by 0015
- [0007 expr-lang/expr as expression language](0007-expression-language.md) — accepted
- [0006 Typed items as the data model](0006-typed-items-data-model.md) — accepted
- [0005 Durable execution via per-node checkpoints](0005-durable-execution-checkpoints.md) — accepted (queue implementation: ADR 0014)
- [0004 Multi-tenancy with shared schema and row-level security](0004-multi-tenancy-rls.md) — accepted
- [0003 Postgres as the only stateful dependency](0003-postgres-only-infrastructure.md) — accepted
- [0002 Go single binary with runtime roles](0002-go-single-binary.md) — accepted
- [0001 Record architecture decisions](0001-record-architecture-decisions.md) — accepted
