---
title: cocon Product Specification
status: draft
summary: Vision, scope, data model, node system, access control, AI features, stack, roadmap and decision log for cocon.
---

# cocon — Workflow Automation Engine

**Status:** Draft v0.7: slices 1 to 5 are built. Launch readiness continues with connectors (D36, [launch-readiness](reference/launch-readiness.md)); positioning revised in [ADR 0026](decisions/0026-positioning.md). Engine design: [ENGINE.md](ENGINE.md)
**Date:** 2026-12-20
**Working name:** `cocon` (work in progress)
**Team:** solo, pre-1.0, no target date

Markers:
- **[Q n]** = open question (numbering matches the latest question round)
- **[REC]** = recommendation, open for discussion
- **[LATER]** = out of scope for the first slice, but the design must not block it
- **[DECIDED]** = settled, see Decision Log (§15)

---

## 1. Vision & Motivation

**Agents decide, cocon executes** ([ADR 0026](decisions/0026-positioning.md)). cocon is reliable, secure automation for engineers, with AI agents as the main authors and callers of workflows. Workflows are the deterministic, credential-safe, auditable layer between agents (or schedules and webhooks) and real systems.

- **Primary user:** engineers and platform teams. They set up cocon, define what agents may do, and review and approve drafts. Agents write drafts and invoke workflows through scoped capabilities.
- **Main workload: engineers' glue work.** This means data syncs, ingestion pipelines, and connecting proprietary systems with your own: the repeated manual work nobody wants to own a cron server for. It must be excellent, but it is not the differentiator.
- **Differentiator 1, governance for agent-driven automation:** capability-scoped tokens, approval policies, an audit log of agent actions, and credentials agents never hold. Network scope and tenant isolation come built in.
- **Differentiator 2, crystallization:** repeated agent work becomes a reviewed, deterministic workflow, promoted on evidence and flagged when it regresses (§10.3).
- **Foundation:** one static Go binary plus Postgres, self-hosted, fair licensing (AGPL engine, Apache SDK). Durable execution, and draft/publish with content-addressed versions.

### 1.1 Goals
1. Workflows are directed graphs of nodes, stored as versioned, diffable JSON. They live as files in the engineer's repository as well as in the server (workflows as code).
2. Durable execution: every run is persisted, inspectable, resumable after crashes, and retryable from the failed node.
3. Tenant isolation from day one.
4. One node SDK, three ways to build nodes: built-in Go, declarative (no code, safe for agents to write), and WASM plugins (§7).
5. API-first: the CLI, the MCP server, agents and a later UI all use the same public API.
6. Nothing an agent does is unscoped, unaudited or unapproved where approval is required.

### 1.2 Non-Goals
- A visual builder for non-technical users. A review and observability UI is planned; a canvas editor is optional and later.
- An in-workflow agent framework (agent nodes with memory and tool loops). Agents live outside cocon and call in; the LLM node covers single judgment steps.
- A catalog of a thousand hosted connectors. Breadth comes from declarative and generated nodes plus HTTP.
- Holding credentials for third-party cloud agents.
- Also later: real-time co-editing, SSO, a plugin marketplace, an n8n importer, and a hosted SaaS with billing.

---

## 2. Glossary

| Term | Meaning |
|---|---|
| **Tenant** | An isolated customer/organization. All data is tenant-scoped. |
| **Project** | Permission boundary inside a tenant: workflows, credentials, members (users and groups). |
| **Folder** | Organization only inside a project. No own permissions. |
| **Group** | Set of users in a tenant; can be added to projects as a unit. |
| **Workflow** | Named graph of nodes + connections. Has a version history. |
| **Version** | Immutable, content-addressed snapshot of a workflow definition (git-like, with a parent pointer). |
| **Draft / Published** | A workflow has one working draft and at most one published (live) version. Triggers only run the published version. |
| **Node** / **Node Type** | Step in a workflow / its versioned implementation (`http.request@1`). |
| **Item** | Unit of data between nodes: typed JSON + binary refs + lineage (§5.1). |
| **Execution** / **Node Run** | One run of a workflow version / one run of a node in it. |
| **Credential** | Encrypted secret referenced by nodes, never embedded in definitions. |

---

## 3. Product Principles

1. **Built for engineers and their agents:** definitions are files that tools can read, diff, validate and test. Errors are precise and name the failing item. Every parameter has an enforced schema, so an agent's mistakes are caught when it saves, not at 3 a.m.
2. **High ceiling:** Code node, expressions, workflows as code (JSON + CLI + Git), full API, custom nodes.
3. **Nothing runs by accident:** editing never affects production; only publishing does. Agents create drafts; publishing needs a person, or a policy that allows it explicitly. Rollback is one step.
4. **Boring infrastructure:** every extra stateful component must justify itself with a concrete feature.
5. **Licensing hygiene:** take inspiration from n8n (Sustainable Use License) and Node-RED (Apache 2.0) concepts and UX only; never copy code or node descriptions. Prefer permissively licensed dependencies (MIT/BSD/Apache) so all future license options (OSS, open core, SaaS) stay open.

---

## 4. First Slice (MVP Pilot) — Scope

**Goal:** a manually triggered workflow with a handful of nodes runs end-to-end, durably persisted and inspectable, through API and CLI, in a multi-tenant setup.

### 4.1 In scope
- Tenants, users, projects (data model + API; basic RBAC enforcement). Groups, folders and personal projects moved to later slices ([ADR 0021](decisions/0021-defer-folders-groups-personal-projects.md)).
- Workflow CRUD + versioning, draft/publish, rollback.
- Manual trigger via API, with an optional input payload.
- Durable execution engine (§6): DAG traversal, typed items, branching/merging, error handling, retries, crash recovery.
- Expressions (`expr-lang/expr`) **[DECIDED]**.
- Code node (JavaScript, sandboxed) **[DECIDED]**.
- Initial node set (§8.2).
- Encrypted credentials store.
- Auth: email/password + API tokens.
- CLI: `cocon run workflow.json` for local runs and engine tests.
- Docker Compose setup (cocon + Postgres).

### 4.2 Definition of Done (slice 1)
Each item names the automated tests that prove it.

- [x] `Manual Trigger → HTTP Request → IF → (Set | Code) → Merge → Postgres insert` can be created via API, published and executed. *`TestSlice1EndToEnd` (`internal/api`): real HTTP service and target Postgres, rows checked in the target table.*
- [x] Each node's input/output and timing can be queried; the inferred output schema is visible per node. *`TestWorkflowsExecutionsCredentials`, `TestSlice1EndToEnd`, runner test "output schemas are inferred and stored".*
- [x] Failing node → execution failed with error + failing item; `continueOnFail`, error output and retry policy work. *`TestSlice1EndToEnd` (failing item named in the error, its input queryable; a transient 503 absorbed by the retry policy), runner tests "permanent error fails the execution", "onError errorOutput routes the failure", "retry with backoff until success", golden case `errors` (`onError: continue` is n8n's continueOnFail).*
- [x] Killing a worker mid-execution: another worker resumes from the last completed node. *Chaos tests (`test/chaos`: SIGKILL and SIGSTOP of real processes), `TestCrashRecoveryAndConcurrency`, `TestLeasesAndRecovery`.*
- [x] "Retry from failed node" works on a failed execution. *`TestRetryFromNode`, `TestKillNonIdempotentNodeThenRetry`.*
- [x] Two tenants on one installation cannot see or affect each other's data (automated tests against RLS policies). *`TestTenantIsolation`, `TestEveryTenantTableHasForcedRLS`, tenant isolation of executions, credentials (`TestVault`) and the worker's tenant filter, outsider 404s in the API tests.*
- [x] Code node cannot exceed CPU/memory/time limits or reach the network/filesystem. *`TestTimeoutAndCancel` (busy loops; the VM runs on one goroutine, so CPU is bounded by the time limit), `TestMemoryLimit`, `TestUserErrors` (stack), `TestNoHostAccess`, `TestFreshVMPerInvocation`.*
- [x] Rolling back to a previous version publishes it as the new live version. *`TestWorkflowsExecutionsCredentials`.*

Slice 1 is complete. Folders, groups and personal projects follow in slices 3 and 4 ([ADR 0021](decisions/0021-defer-folders-groups-personal-projects.md)).

### 4.3 Slice 2 — production use
Slice 2 is split into three parts, each finished by its own Definition of Done.

**2a — Triggers and durable waiting** ([ADR 0023](decisions/0023-triggers-and-durable-waits.md))
- Workflows are switched active or inactive; active workflows fire their live published version.
- Webhook trigger (`/v1/hooks/{tenant}/{path}`, header/basic/HMAC authentication, response modes, body limit, rate limit, deduplication) and Respond to Webhook node.
- Schedule trigger (cron or interval, workflow time zone, catch-up once, overlap policy).
- Durable Wait (duration, until a time, until resumed) and Approval; execution status `waiting`; resume API and resume URLs (`execution.resumeUrl`).
- Execution modes `webhook` and `schedule`; the transaction round trip saved by sending `set_config` with `BEGIN`.

**2b — Workflow plumbing** ([ADR 0024](decisions/0024-workflow-plumbing.md))
- Error workflows (`settings.errorWorkflow`, Error Trigger node).
- Sub-workflows (Execute Sub-Workflow node; the parent waits durably; same project, published version).
- `saveData` enforced and a tenant retention job.
- Binary data (`Item.Binary`) with a blob store (filesystem, then S3) and offload of large outputs.

**2c — Nodes** ([ADR 0025](decisions/0025-declarative-nodes.md) for declarative nodes)
- LLM node (BYOK, `llmProvider` credential, [ADR 0012](decisions/0012-llm-byok.md)); OAuth2 client credentials for HTTP-based nodes.
- Slack, SMTP, S3, SFTP, IMAP trigger.
- Utility nodes: Date & Time, CSV/JSON/XML, Crypto/Hash, Compression.
- Declarative node format (HTTP request template, parameter schema, credential slot, response mapping), with Slack rebuilt declaratively as proof.
- Microsoft 365 moves to slice 5: it needs the OAuth2 authorization-code flow, which belongs with the UI.
- **Re-cut by [ADR 0026](decisions/0026-positioning.md):** 2c closes with the utility nodes and the declarative format (Slack). The LLM node, OAuth2 client credentials, SMTP, S3, SFTP and IMAP move to slice 4 (glue work), after slice 3 (agent-ready).

#### Definition of Done (2a)
- [x] An active workflow with a webhook trigger runs on an HTTP request; inactive, unpublished or unknown webhooks answer 404; deactivation stops new runs. *`TestWebhooks` (`internal/api`).*
- [x] Webhook authentication (header, basic, HMAC plain and Stripe-style) rejects wrong requests with 401 before anything is stored. *`TestAuthenticate` (`internal/nodes/webhook`), `TestWebhooks`.*
- [x] Response modes: `immediately` (202), `lastNode` and `responseNode` return the workflow's answer; a timeout falls back to 202. *`TestWebhooks`, `TestRespond`.*
- [x] Body limit (413), rate limit (429) and deduplication (same execution id, nothing started) work. *`TestWebhooks`, `TestRateLimiter`.*
- [x] A schedule fires in the workflow's time zone, once after downtime, never twice with two schedulers, and skips while the previous execution runs. *`TestSchedules` (`internal/engine/runner`), `TestCronInTimeZone`, `TestCatchUpOnce` (`internal/trigger`).*
- [x] A Wait of hours holds no worker: the run is `waiting`, the execution `waiting`, and a worker restart in between does not matter. *`TestDurableWaits` (`internal/engine/runner`: no running run while waiting; any worker continues after the scheduler wakes it), `TestDurableWait` (`internal/nodes/core`).*
- [x] An approval waits until resumed through the API or the resume URL; approve and reject take the matching port; timeouts go to `rejected`. *`TestResume` (`internal/api`), `TestDurableWaits`, `TestApproval`.*
- [x] Cancelling a waiting execution cancels it; tenants cannot resume or trigger each other's executions. *`TestDurableWaits`, `TestResume`, `TestWebhooks`.*
- [x] Publishing or rolling back an active workflow changes what the next firing runs. *`TestWebhooks` (republish and rollback while active), `TestSchedules` (republish keeps or resets the next run).*

#### Definition of Done (2b)
- [x] A failed execution starts its error workflow once, with the failed execution's details; cancelled executions and failing error workflows do not. A broken error workflow setting is recorded, not retried forever. *`TestErrorWorkflows` (`internal/engine/runner`).*
- [x] Execute Sub-Workflow runs a published workflow of the same project, once or per item; the parent waits durably and gets the children's output; a failed child fails the node; depth over 10 is refused. *`TestSubWorkflows` (`internal/engine/runner`).*
- [x] A crash between starting children and suspending the parent neither loses nor duplicates children; cancelling the parent cancels its children. *`TestSubWorkflowChildrenAtomic`, `TestSubWorkflows/cancel`.*
- [x] `saveData: errorsOnly` and `none` drop item payloads after the grace period, keeping statuses and errors; tenant retention prunes payloads and deletes old executions in batches. *`TestRetention` (`internal/engine/runner`), `TestRetentionAPI` (`internal/api`).*
- [x] Nodes can store and read binary data; items carry references only; another tenant's blob reference is refused; unreferenced blobs are collected. *`TestBinaryData` (`internal/engine/runner`), `TestFS` (`internal/blob`), `TestBinary` (`internal/nodes/httpnode`), `TestBinaryAPI` (`internal/api`).*
- [x] Outputs above the offload threshold are stored as blobs and read back transparently; HTTP Request can return binary, the webhook trigger accepts binary bodies, and blobs can be downloaded through the API. *`TestOutputOffload`, `TestBinaryData` (`internal/engine/runner`), `TestBinary` (`internal/nodes/httpnode`), `TestBinaryAPI` (`internal/api`).*

#### Definition of Done (2c)
- [x] Utility nodes: Date & Time (time zones, calendar arithmetic, patterns), Extract from File and Convert to File (CSV, JSON, XML, text; CSV injection defused, no XML entities), Crypto (hash, HMAC, UUID, random bytes) and Compression (gzip, zip; entry and size limits). *`TestDateTime`, `TestExtractCSV`, `TestExtractJSONXMLText`, `TestConvertToFile`, `TestCrypto`, `TestCompression`, `TestRegistry` (`internal/nodes/util`).*
- [x] Declarative node format: a node defined as data (HTTP request template, parameter schema, credential slot, response mapping) runs like a Go node; Slack is rebuilt declaratively. *`TestSlackPostMessage`, `TestSlackErrors`, `TestSlackListChannelsPaginates`, `TestSlackGetUserPerItem`, `TestGenericFeatures`, `TestEscapedPathHeaderAndAuth`, `TestLoadRejects`, `TestRegistryAndValidateParams` (`internal/nodes/declarative`), `TestExtraNames` (`internal/expression`).*
- *Moved to slice 4 ([ADR 0026](decisions/0026-positioning.md)):* LLM node with BYOK `llmProvider` credentials ([ADR 0012](decisions/0012-llm-byok.md)); OAuth2 client credentials; SMTP, S3 and SFTP nodes and an IMAP trigger.

### 4.4 Slice 3 — agent-ready
Engineers and their agents author, test and operate workflows from repositories and through MCP, within scopes an engineer sets ([ADR 0026](decisions/0026-positioning.md)).
- Workflows as code ([ADR 0027](decisions/0027-workflows-as-code.md)): workflow keys, portable references, atomic deploy and plan, export; CLI `validate`, `plan`, `deploy`, `pull`.
- Test fixtures ([ADR 0028](decisions/0028-test-fixtures.md)): pinned nodes, assertions on outputs, safe by default, run on the server in hidden scratch workflows; CLI `test`; fixtures recorded from executions (`test --record`).
- Agent tokens ([ADR 0029](decisions/0029-agent-tokens-and-mcp.md)): issued by a person for one project with capabilities `invoke`, `diagnose`, `author`, never more than the issuer's role, enforced for every API route.
- MCP server on those tokens (ADR 0029): stateless Streamable HTTP at `/mcp`, tools by capability, one `run_<key>` tool per published workflow ([guide](guides/agents-mcp.md)). Traces of agent actions are recorded from the start (raw material for crystallization, §10.3) with the audit log.
- Audit log ([ADR 0030](decisions/0030-audit-log.md)): every agent request and tool call and every change by a person, written before the action runs (fail closed), append-only, no request content; read per project or tenant by admins.
- Approval policies ([ADR 0031](decisions/0031-approval-policies.md)): per project and action (publish, run, deploy) for agent tokens; a gated request waits as an approval; a person approves and cocon replays it as the agent token only if nothing changed; expiry and an optional notification workflow.

#### Definition of Done (3)
- [x] A project's workflows deploy atomically from files: keys identify workflows, credentials are referenced by name and workflows by key, the plan shows exactly what changes, a stale plan is refused as a whole, and exports return the source form. *`TestMakePlan`, `TestResolveAndPortable`, `TestKeys` (`internal/deploy`), `TestDeploy` (`internal/api`).*
- [x] The CLI validates offline, plans, deploys and pulls a repository; CI can gate on it. *`TestValidateRepo`, `TestDeployCommands`, `TestRunWorkflow` (`internal/cli`); [guide](guides/workflows-as-code.md).*
- [x] Fixtures: a workflow runs against pinned node outputs and its outputs are asserted on the server without being deployed; nodes with side effects run only when pinned or marked live; fixtures are checked offline and can be recorded from executions. *`TestParseFixture`, `TestPrepare`, `TestCheck`, `TestRecordRuns` (`internal/testrun`), `TestRunTests` (`internal/api`), `TestValidateFixtures`, `TestTestCommand` (`internal/cli`).*
- [x] An agent connected through MCP can only do what its token's capabilities allow; every action is audited. *`TestAgentTokens`, `TestAgentScope`, `TestMCP`, `TestAuditLog` (`internal/api`, `internal/auth`, `internal/store`).*
- [x] Approval policies: an engineer decides which agent publishes, runs and changes wait for a person, and an approval runs exactly what was approved or nothing. *`TestApprovals` (`internal/api`).*
- [x] Milestone: a coding agent builds, tests and operates workflows within scopes set by an engineer. *Shown in three Claude Code sessions over MCP against a local server (2026-12-13/14). The agent built `demo/vat2` with fixtures, deployed drafts, requested a publish under a publish policy, reported the pending approval, saw it approved, and ran the workflow with `run_workflow`. The audit log shows every step. Agents may run fixtures with `live` nodes only where they could run the workflow without a person (`TestApprovals`).*


### 4.5 Slice 4 — glue work (MVP)
Agents build real incremental syncs that people can review and approve in a browser ([ADR 0026](decisions/0026-positioning.md)). **MVP milestone:** a coding agent builds the reference job, a person approves it in the review view, and it runs on a schedule. The reference job syncs the issues of a public GitHub repository into Postgres every 15 minutes, fetching only what changed since the last successful run.
- **4a Sync primitives** ([ADR 0032](decisions/0032-sync-primitives.md)): workflow state across executions (`state.<key>`, `core.setState`), saved only when an execution succeeds and by compare-and-set; HTTP Request pagination. Polling triggers are schedules plus state; deduplication came with the IMAP trigger ([ADR 0040](decisions/0040-deduplication.md)).
- **4b Minimal review view** ([ADR 0033](decisions/0033-review-view.md)): a static app in the binary at `/ui/` on the existing API and login (approvals with diffs and approve/reject, workflows with state, executions, audit log). It is a stopgap; the SvelteKit UI (D15) replaces or absorbs it in slice 5.
- **4c Reference job:** the job above as a CI test against a fake API, and a real agent session that builds it.
- **After the MVP (4d):** one connector per PR, in this order: OAuth2 client credentials (done: [ADR 0034](decisions/0034-oauth2-client-credentials.md)), the LLM node (BYOK; done: [ADR 0035](decisions/0035-llm-node.md)), SMTP (done: [ADR 0036](decisions/0036-email-send.md)), the S3 node (done: [ADR 0037](decisions/0037-s3.md)), S3 as blob backend (done: [ADR 0038](decisions/0038-s3-blob-backend.md)), SFTP (done: [ADR 0039](decisions/0039-sftp.md)), deduplication (done: [ADR 0040](decisions/0040-deduplication.md)), the IMAP trigger (done: [ADR 0041](decisions/0041-imap.md); schedule + `imap.read` + state + dedupe). 4d closed with a real agent session that built a workflow with the new connectors (see the Definition of Done). The OpenAPI-to-node generator was deferred: agents write HTTP Request nodes well, so it is built only if they struggle with an API (§4.6).

#### Definition of Done (4)
- [x] A workflow keeps state across executions: expressions read a snapshot, `core.setState` stages `set`/`max`/`min` changes that are saved only when the execution succeeds; a concurrent change fails the later execution (`state_conflict`); a watermark never skips data or moves back; fixtures seed and assert state and never save it; people read and reset state through the API, agents only read it. *`TestWorkflowState` (`internal/engine/runner`), `TestWorkflowStateAPI`, `TestMCP` (`internal/api`), `TestCompare`, `TestCheckAndApply` (`internal/wfstate`).*
- [x] HTTP Request follows Link-header, next-URL, cursor, page and offset pagination and emits one item per record; credentials stay on the first host; more pages than allowed fail unless told to stop. *`TestPagination` (`internal/nodes/httpnode`).*
- [x] Review view ([ADR 0033](decisions/0033-review-view.md)): people log in, see and decide approvals with diffs of what changes, read workflows with their state, executions with node outputs, and the audit log in a browser; only the public API is used, data is rendered as text under a strict CSP. *`TestServe`, `TestNoHTMLSinks` (`internal/ui`), `node --test internal/ui/jstest`; checked by hand in headless Chrome (login, publish and deploy approvals incl. a stale one, execution output, audit, a markup-named workflow).*
- [x] The reference sync ([examples/github-sync](../examples/github-sync/README.md)) runs against a fake GitHub API and a real Postgres table: the agent's fixture passes, its publish request is approved by a person, the scheduler fires the first run (three pages), a second run fetches nothing new, edits and new issues arrive incrementally, and failures part-way (an API error on page 2, a database error after some rows were written) leave the watermark so the next run repairs everything. *`TestReferenceSync` (`internal/api`), `TestSchemas` (`internal/mcpserver`), `cocon validate` on the example.*
- [x] Milestone: a coding agent builds the reference job, a person approves it in the review view, and it runs on its schedule. *Shown in one Claude Code session over MCP against a local server (2026-12-14), from an empty directory and a prompt that names neither state nor pagination. The agent wrote a GitHub issues → Postgres sync with `state.since`, `core.setState` (`max`), Link-header pagination and 4 fixtures, deployed it and asked to publish; the publish was approved in `/ui/`. Its first full load stored nothing: GitHub returns an empty list for `since` in 1970, a default taken from the guide (fixed: the first run leaves `since` out, and `fakeGitHub` mimics the quirk). Asked only that the table stayed empty, the agent found the cause from its executions and the GitHub API, fixed it, checked it with one live fetch, and asked to publish again. After approval, a scheduled run loaded all 62 records and saved the watermark; the next run fetched only the record at the watermark.*
- [x] 4d closes: a coding agent builds a workflow with the new connectors over MCP, a person approves it, and it runs on its schedule. *Shown in one Claude Code session over MCP against a local server (2026-12-17/18) with [examples/invoice-mail](../examples/invoice-mail/README.md) (GreenMail, versitygw), from an empty directory and a prompt that asks for "exactly once" but names neither state, cursors nor deduplication. The agent built `finance/supplier-invoices`: schedule → `imap.read` with the cursor in state (`core.setState` on its own branch) → `core.dedupe` on the message ID → mails with one CSV → per mail (Loop) archive to S3 under the supplier domain, parse, validate in a Code node, `INSERT … ON CONFLICT DO NOTHING`; 5 fixtures; it requested the publish, which was approved in `/ui/`. It flagged that its conflict key `(supplier, invoice_no, line)` needed a unique index the example table lacked; the first two scheduled runs failed on exactly that and saved nothing; after the index the next run booked 6 lines of 3 invoices, archived 3 files, ignored the newsletter and dropped a re-sent invoice (same Message-ID, new UID); 72 later runs found nothing new. The setup first lacked a publish policy (fixed). Gaps it surfaced: the guide did not name `receivedAt` (fixed), fixtures cannot pin binary data, Split Out drops binary data and the Code node cannot read it, so attachment parsing is not covered by fixtures.*

### 4.6 Slice 5 — binary data, crystallization, review UI
Slice 5 addressed the gaps the 4d session found, then added crystallization and the review UI ([ADR 0026](decisions/0026-positioning.md): agents come first, people review).
- **5a Binary data in tests and transforms:** one change per PR, in this order: fixtures pin and assert binary data; Split Out keeps binary data; the Code node reads binary data. Afterwards an agent can cover attachment parsing (like the invoice-mail workflow) with fixtures.
- **5b Crystallization** (§10.3, [ADR 0045](decisions/0045-crystallization.md)): step 0 `nodes["<id>"]` in expressions; step 1 agents act through cocon (`act` capability, `call_node`, traces by task); step 2 `propose_workflow` (linear drafts with fixtures from traces); step 3 promotion through the publish approval with traces as evidence; step 4 regression flags and fallback to `call_node`.
- **5c Review UI and OAuth2 authorization code** (complete on main, [milestone 7 assessment](reference/launch-readiness.md#milestone-7-review-ui-then-oauth2-authorization-code)). The SvelteKit review UI ([ADR 0052](decisions/0052-review-ui.md)) has replaced 4b at `/ui/`. It covers approvals, evidence, diffs, versions, graphs, recovery, governance and audit. Delegated OAuth2 works in the HTTP Request node ([ADR 0053](decisions/0053-oauth2-authorization-code.md)). Milestone 8 adds Microsoft 365 and Google Workspace connectors.
- The OpenAPI-to-node generator is dropped from slice 5: in both agent sessions agents wrote HTTP Request nodes without trouble. It comes back only if a session shows that they need it.

#### Definition of Done (5a)
- [x] A fixture pins items with binary data and asserts on binary data (names, file name, MIME type, size, content). *[ADR 0042](decisions/0042-binary-data-in-fixtures.md); `TestFixtureBinary` (`internal/api`), `TestCheckBinary`, `TestParseFixture` (`internal/testrun`).*
- [x] Split Out passes the binary data of the item it splits on to every item it emits. *With `binaryFromField`, each item gets only the file its element names, as `data` ([ADR 0043](decisions/0043-split-out-binary.md)); `TestSplitOutBinary` (`internal/nodes/core`), `TestFixtureBinary` (`internal/api`).*
- [x] The Code node reads an item's binary data. *`item.binary` with metadata; `readBinary` loads the content; returned items pass files on by id ([ADR 0044](decisions/0044-code-node-binary.md)); `TestNodeBinary` (`internal/nodes/codenode`), `TestFixtureBinary` (`internal/api`).*

#### Definition of Done (5b)
- [x] Step 0: expressions read earlier nodes' paired items (`nodes["<id>"].json`, `.items`), checked at save time. *`TestNodesExpression` (`internal/engine/runner`), `TestNodeRefs` (`internal/engine/graph`), conformance corpus.*
- [x] Step 1: agents act through cocon (`act`, `call_node`, traces). *`act` with `actTypes`/`actCredentials`, `POST /v1/projects/{id}/actions` and `call_node` as mode `agent` executions of a hidden workflow, traces with `end_trace` and 24-hour abandoning, `act` approval policies by node type; `TestAgentActions` (`internal/api`), `TestActScope` (`internal/auth`).*
- [x] Step 2: `propose_workflow` turns traces into a draft with fixtures. *Linear drafts from at least 3 alike traces, `POST /v1/projects/{id}/proposals`; `TestProposeWorkflow` (`internal/api`), `internal/crystallize`.*
- [x] Step 3: promotion through the publish approval with traces as evidence. *`crystallizedFrom` in the definition, traces and server-run fixture results in the approval and the review view, `workflows.task`, `call_node` answers with a hint; `TestPublishEvidence` (`internal/api`).*
- [x] Step 4: regression flags and fallback. *A failed run flags the crystallized workflow in its finishing transaction (`settings.regressedAfter`), audit event `workflow.regressed`, project setting `notifyWorkflowId`, `run_<key>` and `call_node` answers tell agents to fall back, cleared by another version or a person; `TestRegressionFlags` (`internal/api`).*

---

## 5. Data Model

### 5.1 Item model: "typed items" **[REC]**

We keep n8n's proven core idea (nodes take a list of items and return lists of items per output port) and fix its known weak spots:

| n8n pain point | cocon approach |
|---|---|
| Data shape unknown until you run the workflow → no autocomplete, late errors | **Schemas:** each port carries a JSON Schema: declared by the node type (e.g. Postgres from table columns, HTTP from an OpenAPI spec), or inferred from the last run. This enables field pickers, design-time validation, and it lets the AI agent understand workflows. |
| `pairedItem` lineage frequently breaks, "can't determine matching item" errors | **Engine-managed lineage:** for 1:1 and 1:N nodes the engine records lineage automatically; only N:M nodes (Aggregate, Merge) declare it explicitly. |
| Confusion between "run once for all items" vs "once per item" | Explicit per-node **mode** (`perItem` / `batch`), shown in the UI; most nodes are `perItem` and the SDK handles the loop. |
| Loops are awkward (SplitInBatches) | A dedicated **Loop** node with clear semantics; the engine checkpoints each iteration. |
| Large binary data in memory | Binary data is always a **reference** to a content-addressed blob store (filesystem → S3), never inline. |
| Reaching into other nodes via `$node["X"]` creates hidden coupling | Kept for power users, plus **execution variables** (`$vars`): an explicitly set, scoped key-value store for workflow-wide state. |

```go
type Item struct {
    JSON    map[string]any
    Binary  map[string]BlobRef // content-addressed reference
    Lineage []ItemRef          // set by the engine
}
```

**Streaming-ready SDK:** nodes consume input as an iterator (`iter.Seq[Item]`) instead of a slice. Slice 1 materializes the list; later the engine can stream in chunks (Go channels, backpressure, checkpoint per chunk) for large datasets **without changing the node API**.

### 5.2 Workflow definition format
JSON, ID-keyed (stable references, good for diffs and future CRDT co-editing), UI layout kept apart from logic.

```json
{
  "schemaVersion": 2,
  "name": "Sync new leads",
  "nodes": [
    { "id": "n_trigger", "type": "core.manualTrigger@1", "name": "Start", "params": {} },
    { "id": "n_http", "type": "http.request@1", "name": "Fetch leads",
      "params": { "method": "GET", "url": "{{ env.CRM_URL + '/leads' }}" },
      "credentials": { "auth": { "id": "cred_123" } },
      "settings": { "retry": { "maxAttempts": 3, "backoff": "exponential" }, "onError": "stop" } },
    { "id": "n_if", "type": "core.if@1", "name": "Is new?",
      "params": { "condition": "{{ json.status == 'new' }}" } }
  ],
  "connections": [
    { "from": "n_trigger", "fromPort": "main", "to": "n_http", "toPort": "main" },
    { "from": "n_http",    "fromPort": "main", "to": "n_if",   "toPort": "main" }
  ],
  "settings": { "timezone": "Europe/Berlin", "saveData": "all" },
  "ui": { "positions": { "n_trigger": [0, 0], "n_http": [240, 0] } }
}
```
Validation on save: unknown node types, required parameters, expression syntax, cycles (only through Loop nodes), dangling connections, schema compatibility (warning, not error).

### 5.3 Versioning, draft/publish & rollback **[REC]**
- **Postgres is the source of truth** for versions, modeled git-like: `version_id = hash(content)`, `parent_id`, author, timestamp, message. Append-only.
- Each workflow has one **draft** (editable, autosaved) and a pointer to the **published** version.
- **Publish** = snapshot draft → new version → move the published pointer (atomic). **Rollback** = move the pointer to an older version (recorded as a new event in the history).
- Executions always reference an exact `version_id`.
- **Workflows as code (slice 3, [ADR 0027](decisions/0027-workflows-as-code.md)):** a repository holds `workflows/<key>.json` and an optional `cocon.json` manifest. Files use portable references: credentials by name, workflows by `key:<key>`. One atomic server-side deploy (`POST /v1/projects/{id}/deploy`, with a dry run that serves as plan) resolves the references, compares content hashes, creates, updates, publishes and activates. The CLI (`validate`, `plan`, `deploy`, `pull`) and the MCP server use it. A server-driven Git sync can come later on top of it.

*Why not Git as primary storage:* tenant isolation, concurrent writes, querying ("which workflows use credential X"), and transactional consistency with executions are all much harder with Git repositories than with Postgres. Git stays an export/sync target.

### 5.4 Multi-tenancy **[REC]**
- **Shared database, shared schema, `tenant_id` on every tenant-scoped table, enforced by Postgres Row-Level Security.** The app sets `SET LOCAL app.tenant_id` per transaction; RLS is defense in depth against application bugs.
- Path for later: very large or regulated tenants can get a dedicated database (same schema) via a tenant → DB routing table.
- **Fairness / noisy neighbors:** per-tenant concurrency and rate quotas in the scheduler, so one tenant cannot starve the queue.
- Per-tenant encryption keys for credentials (§11).
- Blob storage keys prefixed with tenant ID; separate buckets per tenant possible later.
- Admin (installation-level) plane separate from tenant plane.

---

## 6. Execution Engine

### 6.1 Durable execution: checkpoint per node **[DECIDED in principle]**

The workflow graph *is* the program, and the engine interprets it deterministically. Therefore **"durable execution" = persisting which node runs have completed and what they produced.** Unlike code-based engines (Temporal, Restate), we need no replay of user code. Checkpoint-per-node *is* a full durable execution engine for graph workflows.

Flow:
1. A job "execute node X of execution E" is taken from the queue (Postgres, `SKIP LOCKED`).
2. The node runs (goroutine, `context` with timeout/cancellation).
3. **In one transaction:** store the node run's output, then compute newly ready successor nodes and enqueue them.
4. A worker crash → lease expires → another worker re-runs the node from its persisted input.

Durable primitives on top of this (slice 2, [ADR 0023](decisions/0023-triggers-and-durable-waits.md)):
- **Durable timers:** Wait node stores `wake_at`; no goroutine is held for minutes or days.
- **Signals:** "wait for webhook / human approval" stores a resume token; an incoming request resumes the execution.
- **Retry from failed node:** a new linked execution that reuses the completed runs' outputs and reruns the node and everything downstream ([ENGINE.md §5.8](ENGINE.md#58-retry-from-node--draft-runs)).

**Known downsides and mitigations:**

| Downside | Impact | Mitigation |
|---|---|---|
| **At-least-once side effects:** crash after the external call but before the checkpoint → node runs again (e.g. duplicate email) | Real, but the same with Temporal/any engine | Node types declare `idempotent: bool`. Non-idempotent nodes are not auto-resumed (marked "uncertain", user decides) or get an **idempotency key** (`executionId:nodeId:scope`, stable across attempts) passed to APIs that support it. |
| **Write amplification:** every node output goes to Postgres | Negligible at the current scale (thousands of executions/month); relevant at millions | Payload offload to blob storage above a threshold, `saveData: errorsOnly`, retention policies, table partitioning by month. |
| **Latency:** ~1–5 ms DB round trip per node | Irrelevant for business automation | Optional "fast mode" later: run a chain of pure, cheap nodes (Set, IF, Filter) in memory and checkpoint only at the chain's end. |
| **State inside a node is not durable** (a node processing 10k items crashes at 9k → restarts) | Only for long batch nodes | Chunked processing with checkpoint per chunk (§5.1 streaming), Loop node checkpoints per iteration. |

**Why not Temporal/Restate now:** an extra cluster to run, a programming model that dictates the whole architecture, and mostly duplicate value for graph workflows. **Escape hatch:** the engine sits behind an `Executor` interface. DBOS Transact for Go and River were evaluated in slice 0 and not adopted. The queue is implemented on `node_runs` ([ADR 0014](decisions/0014-job-queue-implementation.md)).

### 6.2 Scheduling & concurrency
- A node becomes ready when its required inputs have arrived (Merge nodes have a wait policy: all / any / per pair).
- Independent branches run concurrently across goroutines/workers; per-execution, per-worker and per-tenant limits.
- Within a node, per-item parallelism is opt-in (`concurrency: 5`) to respect target API rate limits.
- Deterministic ordering of results regardless of parallelism.

### 6.3 Error handling (per node)
- `onError`: `stop` | `continue` (error as item) | `errorOutput` (dedicated error port).
- `retry`: `{ maxAttempts, backoff: fixed|exponential, initialDelay, maxDelay }`.
- `timeout`.
- Workflow-level **error workflow** [slice 2].

### 6.4 Expressions **[DECIDED]**
- `expr-lang/expr`: safe, fast, typed, compiled once per version and cached. Syntax and semantics: [ADR 0016](decisions/0016-expression-semantics.md).
- Context: `json` (current item), `nodes["<node id>"]`, `vars`, `env`, `execution`, `now`, helper functions (dates, strings, JSON path).
- Schemas (§5.1) drive autocomplete and type checking at design time.
- Anything beyond expressions → Code node.

### 6.5 Code node **[DECIDED: in slice 1]**
Multi-tenancy makes sandboxing security-critical.

**Decided after the slice 0 spike ([ADR 0015](decisions/0015-code-node-modernc-quickjs.md)):** `modernc.org/quickjs` (QuickJS transpiled to pure Go, no cgo), one fresh VM per invocation (~0.3 ms) with enforced memory limit, timeout and cancellation; no host access. goja was rejected (cannot limit memory), QuickJS-WASM via fastschema/qjs was rejected (memory limit not enforced for large allocations, host exposure by default). Isolation is in-process; a separate sandbox worker process is the escalation path if the threat model requires it.

Code node API: `items` in, `items` out, plus `vars`, `log`, and an optional capability-checked `fetch`. No npm packages in slice 1 (curated helpers are bundled instead).
**[LATER]** Python via WASM.

### 6.6 Data retention
Per workflow `saveData: all | errorsOnly | none` plus a tenant-level retention period (full data for N days, metadata afterwards, deletion after M days; defaults 30 and 90, [ADR 0024](decisions/0024-workflow-plumbing.md)).

---

## 7. Node System & Plugins

### 7.1 One SDK, three tiers **[REC]**

| Tier | Who | How | Isolation | Slice |
|---|---|---|---|---|
| **Built-in** | core team | Go code compiled into the binary | none (trusted) | 1 |
| **Declarative** | anyone, no coding | YAML/JSON node definition: HTTP endpoints, parameters, auth, response mapping. Optionally **generated from an OpenAPI spec**. | runs through the trusted HTTP engine → safe | 2 |
| **WASM plugin** | third parties, any language (Go, Rust, TS, …) | WASM component, loaded at runtime, hot-pluggable | wazero sandbox + capability-based host API (HTTP with SSRF policy, credentials, logging, blobs) | 3–5 |

Declarative nodes are the main lever against n8n's integration breadth: most integrations are "call a REST API with auth", which needs no code at all.

### 7.2 SDK contract (sketch)
```go
type NodeType interface {
    Describe() NodeDescription // id@version, ports, param JSON Schema, output schema, credential types, mode, idempotent
    Execute(ctx context.Context, in Input) (Output, error)
}

type Input interface {
    Items(port string) iter.Seq[Item]
    Param(name string, item Item) (any, error) // evaluates expressions per item
    Credential(name string) (Credential, error)
    Blobs() BlobStore
    Logger() *slog.Logger
}
```
- Node types are versioned; saved workflows keep their node version forever.
- The WASM ABI mirrors this interface so built-in nodes could also be compiled as plugins.
- **[LATER]** Plugin registry per tenant/installation, signed packages, permissions requested by a plugin are shown on install.

---

## 8. Node Catalog

### 8.1 Typical use case: fetch → transform → store → notify
Recommended top integrations, driven by that pattern:

| # | Integration | Role in pattern | Slice |
|---|---|---|---|
| 1 | **HTTP Request** (+ declarative/OpenAPI later) | fetch / push to any API | 1 |
| 2 | **Postgres** (then MySQL, MSSQL via one SQL node family) | fetch / store | 1 |
| 3 | **Webhook trigger + Respond to Webhook** | inbound events, simple APIs | 2 |
| 4 | **Schedule (cron) trigger** | periodic jobs | 2 |
| 5 | **S3-compatible storage** (AWS S3, MinIO, Cloudflare R2, Hetzner, …) | file storage | 2 |
| 6 | **SFTP / FTP** | file exchange with B2B partners (still very common) | 2 |
| 7 | **Email: SMTP send, IMAP trigger** | notify / inbound | 2 |
| 8 | **Microsoft 365: Teams, Outlook, OneDrive/SharePoint, Excel** | notify / files | Launch milestone 8 |
| 9 | **Slack** | notify | 2 |
| 10 | **SMS via Twilio** (or a generic SMS provider abstraction) | notify | 3 |
| 11 | **LLM** (provider-agnostic) | generate/classify/extract | 2 (§10) |
| — | Google Workspace (Sheets, Drive, Gmail) | after Microsoft 365 | Launch milestone 8 |

### 8.2 Slice 1 node set
Manual Trigger · HTTP Request · Postgres · Set/Edit Fields · IF · Switch · Filter · Merge · Loop · Split Out · Aggregate · Code (JS) · Wait (short, in-process in slice 1, durable in slice 2a) · Approval (slice 2a) · No-Op · Stop and Error.

Utility nodes slice 2: Date & Time, CSV/JSON/XML parse & build, Crypto/Hash, Compression, Execute Sub-Workflow, Error Trigger.

---

## 9. Organization, Access Control & Collaboration

### 9.1 Hierarchy **[DECIDED]**
```
Tenant
 ├── Users, Groups
 └── Project  ← permission boundary; members = users and/or groups, each with a role
      ├── Folder (nestable, organization only, no own permissions)
      │    └── Workflow
      └── Credential (project-scoped)
```
Every user gets a personal project for private drafts.

### 9.2 Roles **[DECIDED]**
| Scope | Role | Can |
|---|---|---|
| Tenant | Owner | everything incl. tenant settings |
| Tenant | Admin | manage users, groups, projects |
| Tenant | Member | create projects, see what they are invited to |
| Project | Admin | manage members, delete project |
| Project | Editor | create/edit/publish/run workflows, use credentials |
| Project | Runner | run and view workflows/executions |
| Project | Viewer | read-only, cannot use credentials |

RBAC with permission strings (`workflow:publish`, `credential:use`); roles = permission sets; effective role = maximum of direct and group memberships. Using a credential ≠ reading its secret values.

### 9.3 Reuse across projects: fork & reference **[REC, slice 4]**
Instead of sharing individual workflows (which blurs the permission model), two explicit mechanisms:
- **Fork:** copy a workflow into another project, with a provenance link (`forked from P/W@v7`). The fork is fully independent; the UI can show "upstream has newer versions" and offer a diff. Simple for end users ("make my own copy").
- **Reference (callable workflow):** a project marks a workflow as **callable** with a typed input/output schema (like a function) and grants `workflow:invoke` to other projects. They use it through the Execute Sub-Workflow node and always run the *published* version of the owner. Credentials stay with the owning project and are never exposed. Great for shared building blocks ("Send notification according to company standard").

Both build on existing concepts (versions, schemas, sub-workflows), so they add little end-user complexity.

### 9.4 Collaboration
**Slice 1–3 (asynchronous):**
- Everyone with project access sees its workflows; editing according to role.
- Optimistic concurrency on drafts (`baseRevision`, HTTP 409 on conflict).
- Soft edit lock + presence ("Alice is editing"), auto-expiring.
- Version history: list, diff, restore, author/message per version.

**[LATER]** Real-time co-editing via CRDT (Yjs over WebSocket); the ID-keyed format (§5.2) is prepared for it.

### 9.5 Authentication
Slice 1: email/password (argon2id) + personal API tokens (hashed), as decided in [ADR 0019](decisions/0019-authentication-and-authorization.md). **[LATER]** OIDC, SAML, SCIM, MFA.

---

## 10. AI Features

### 10.0 Model access: BYOK **[DECIDED]**
- **Bring Your Own Key:** tenants store their own LLM provider credentials (credential type `llmProvider`: provider, API key, base URL, allowed models). cocon never pays for or resells tokens in this mode.
- Because the base URL is configurable, BYOK covers hosted APIs, EU-hosted endpoints and self-hosted models (Ollama/vLLM via the OpenAI-compatible API), so the data-protection choice lies with the tenant.
- Tenant-level **AI settings** pick the default credential/model used by the cocon Agent (§10.2); individual LLM nodes can override.
- Token usage recorded per node run and per agent action (cost visibility for the tenant).
- **[LATER, SaaS]** Optional platform-provided models (operator key, metered per tenant), coexisting with BYOK.

### 10.1 LLM node
- Provider-agnostic via BYOK credentials (§10.0).
- Modes: generate text, **structured output** (typed items matching a JSON Schema, which fits §5.1), classify, extract.
- Token usage and cost are recorded per node run.
- It covers single judgment steps inside deterministic workflows. An in-workflow agent framework is a non-goal (§1.2).

### 10.2 Agents as authors and callers (MCP)
Agents live outside cocon (Claude Code, Cursor, orchestrators) and work through an **MCP server** with **capability-scoped tokens** ([ADR 0026](decisions/0026-positioning.md); tokens and server design in [ADR 0029](decisions/0029-agent-tokens-and-mcp.md)):
- **Invoke capabilities:** run workflow X with input matching its schema, and nothing else. Published workflows become MCP tools.
- **Author capabilities:** create and change drafts in project P, validate them, run them against test fixtures (dry run), and read executions and errors for diagnosis. Publishing needs a person, or an approval policy that allows it.
- **Approval policies** per action class, for example: steps of node type Y need a human (durable approval, ADR 0023).
- **Audit log** of every agent action: who, which capability, what changed or ran.
- Agents never see credentials: nodes resolve them at run time and errors are redacted.
- **Formats agents can read:** tool inputs carry JSON Schemas for definitions and fixtures, and `get_authoring_guide` explains formats, expressions and fixtures with examples that are tested. The first real agent session needed 4 validation and 5 test rounds without them.
- **Later, exact decimals:** expression numbers are floating point (`10 * 1.19` is `11.899999999999999`); for now the guide teaches `round(x * 100) / 100`. Money workflows may need decimal functions; decide when a real workflow needs them.
- n8n's MCP server already lets agents build workflows (2026). The difference is governance: scoped capabilities, approvals, audit, self-hosted.

### 10.3 Crystallization
Repeated agent work becomes deterministic workflows. The pattern is shown by research such as Progressive Crystallization and TraceCompiler (see ADR 0026); no workflow product owns it yet.
- Record an agent's actions through cocon (MCP tool calls and their results) as a trace. Agents must act through cocon for this (`call_node`, [ADR 0045](decisions/0045-crystallization.md)).
- Propose a workflow draft from repeated traces, with fixtures taken from the observed data.
- Promote it on evidence (successful runs, tests) after human review. Flag it, or fall back to the agent, when it regresses.
- This comes after the MCP server, fixtures and the audit log, which provide its raw material.

### 10.4 cocon Agent (later)
Our own agent focuses on what an external assistant cannot do continuously:
- **Maintain:** watch failing executions, diagnose them ("API returned 401 since Tuesday, the credential probably expired"), and propose fix drafts.
- **Report:** periodic summaries per project (runs, failures, slowest nodes, cost, LLM usage).
- **Knowledge retrieval over workflows:** "Which workflows write to the CRM?" Embeddings in **pgvector** (Postgres-only).

Building workflows from a description is covered by external agents through MCP (§10.2) and does not need our own agent.

---

## 11. Security
- **Credentials:** envelope encryption: per-credential data key, wrapped by a per-tenant key, wrapped by the master key (env/file in slice 1; KMS/Vault later). Write-only via the API, redacted from logs and execution data. Implemented as decided in [ADR 0018](decisions/0018-credentials-and-outbound-http.md).
- **Tenant isolation:** RLS (§5.4), tenant-scoped blob paths, automated isolation tests in CI.
- **Sandboxing:** Code node and plugins in WASM with memory/CPU/time limits and capability-based host functions (§6.5, §7).
- **SSRF protection:** outbound HTTP from nodes goes through one client with a deny-list for internal ranges (configurable per installation), DNS rebinding protection ([ADR 0018](decisions/0018-credentials-and-outbound-http.md): check at dial time, allow-list `COCON_HTTP_ALLOWED_CIDRS`).
- **Audit log:** append-only, tenant-scoped (who changed, published, ran, shared what).
- Rate limiting per tenant and token.

---

## 12. Architecture & Tech Stack

### 12.1 Overview
```
                 ┌───────────────────────────┐
 SvelteKit UI ──▶│ API  (REST/OpenAPI, SSE)  │
 CLI, Agent      └─────────────┬─────────────┘
                               ▼
                 ┌───────────────────────────┐      ┌──────────────────────┐
                 │ Postgres                  │◀────▶│ Workers (N replicas) │
                 │ state · queue · RLS ·     │ jobs │ engine · nodes ·     │
                 │ versions · pgvector       │      │ wazero sandbox       │
                 └───────────────────────────┘      └──────────┬───────────┘
                                                               ▼
                                              Blob store (FS → S3/MinIO)
 [LATER] NATS JetStream: event triggers, live updates, high fan-out
 [LATER] Valkey: rate limits, caches, webhook dedupe
```
One binary, roles via flag: `cocon serve --role=api|worker|scheduler|all`. Slice 1 runs `all`.

### 12.2 Stack (latest stable versions at project start)
| Area | Choice |
|---|---|
| Language | Go (latest stable), `log/slog`, `iter`, generics |
| HTTP | stdlib `net/http` routing, OpenAPI spec-first (`api/openapi.yaml`, 3.0.3 until a code generator is chosen) |
| DB | PostgreSQL (latest stable, 18+), `pgx`, `sqlc`, migrations with `goose` or `atlas`, RLS, `pgvector` later |
| Queue / durability | Own queue on the `node_runs` table (ENGINE.md §5.1, ADR 0014); River and DBOS evaluated and not used |
| Expressions | `expr-lang/expr` |
| Sandbox | Code node: `modernc.org/quickjs` (ADR 0015); plugins: `wazero` (ADR 0010) |
| CLI | `cobra` |
| Observability | OpenTelemetry (traces per execution/node), Prometheus metrics |
| Frontend | SvelteKit + Svelte 5 (runes), Svelte Flow, TypeScript, typed API client generated from OpenAPI, Tailwind |
| Dev env | Docker Compose (cocon, Postgres, MinIO later), `Taskfile`/`make`, testcontainers-go for integration tests |
| Deploy [LATER] | Container image, Helm chart for Kubernetes |

### 12.3 Repository layout (monorepo)
```
cmd/cocon/          CLI + server entrypoint
internal/api/       handlers, middleware (auth, tenant, RBAC)
internal/engine/    scheduler, executor, items, expressions, durability
internal/nodes/     built-in node types (one package per node)
internal/sandbox/   wazero, QuickJS, host functions
internal/store/     sqlc queries, migrations, RLS policies
internal/auth/      users, tokens, RBAC
internal/crypto/    envelope encryption
pkg/sdk/            public node SDK
api/openapi.yaml    API contract
web/                SvelteKit app (pnpm)
deploy/             docker-compose, helm [LATER]
docs/               specs, ADRs
```

---

## 13. Non-Functional Requirements
Expected load: **a few thousand executions per month** at the start (≈ 0.1/min). That is trivial; we design for **100× growth without architectural change** and document what changes at 10,000×.

| Area | Target |
|---|---|
| Capacity | ≥ 50 executions/s on one worker for simple workflows (≈ 100M+/month headroom) |
| Engine overhead | < 10 ms per node excluding node work and checkpoint |
| Scaling | Stateless workers, horizontal scale by adding replicas |
| Availability | Worker loss → automatic resume via lease expiry |
| Isolation | No cross-tenant data access, enforced in DB |
| Observability | Structured logs, metrics, traces correlated by `execution_id` |
| Testing | Golden tests (workflow JSON + input → expected outputs), tenant isolation tests, chaos test (kill worker mid-run) |

---

## 14. Roadmap

Re-cut after slice 2b by [ADR 0026](decisions/0026-positioning.md). The remaining 2c items moved into slices 3 and 4.

| Slice | Content |
|---|---|
| **0 — Foundations & spikes** ✅ | Repo, CI, Compose, migrations, RLS skeleton, OpenAPI skeleton, CLI. **Spikes:** own queue vs River vs DBOS (ADR 0014); goja vs QuickJS-WASM vs modernc QuickJS for the Code node (ADR 0015). |
| **1 — Pilot** ✅ | §4: engine, typed items, expressions, Code node, ~15 nodes, manual trigger, versions/draft/publish/rollback, tenants/projects/RBAC basics, credentials. |
| **2 — Production use** ✅ | §4.3. **2a:** activation, webhook, schedule, durable Wait/approval. **2b:** error workflows, sub-workflows, retention, binary data. **2c (done part):** utility nodes, declarative nodes with Slack. |
| **3 — Agent-ready** ✅ | Workflows as code (files, `cocon` CLI validate/plan/deploy, CI-friendly). Test fixtures and dry runs. MCP server with capability-scoped tokens (invoke, author, diagnose). Audit log (API). Approval policies. **Milestone:** a coding agent builds, tests and operates workflows within scopes set by an engineer. |
| **4 — Glue work** (§4.5) ✅ | **MVP ✅:** sync primitives (workflow state, pagination; ADR 0032), a minimal review view (approvals, executions, audit), a reference incremental sync built by an agent. **Then:** OAuth2 client credentials, SMTP, S3 (also as a blob backend), LLM node (BYOK), SFTP, IMAP trigger with deduplication. |
| **5 — Binary data, crystallization, review UI** (§4.6) | **5a:** binary data in fixtures, Split Out and the Code node (gaps from 4d). **5b:** crystallization: traces to drafts, promotion on evidence, regression flags (§10.3). **5c:** review and observability UI (SvelteKit, replacing the 4b view): diffs, executions, approvals, credentials, audit; then the OAuth2 authorization-code flow. Milestone 8 adds Microsoft 365 and Google Workspace connectors. The OpenAPI-to-node generator only if agents need it. |
| **Launch readiness** (D36) | Ahead of the rest of slice 5: production deployment (multi-arch signed image, Compose with Caddy TLS and backups, Helm chart, operations guide, a CI job that installs from scratch), client tooling (release binaries, Homebrew, `cocon login`, GitHub Action, MCP configs), a reproducible agent demo, README and docs site, trust signals. Plan and order: [launch-readiness](reference/launch-readiness.md). |
| **6 — Teams & ecosystem** | Groups, personal projects, fork/reference, SSO (OIDC), WASM plugins + registry, cocon Agent (maintain, report, RAG), NATS, chunked streaming; canvas editor and n8n importer if still wanted. |

---

## 15. Decision Log

Significant decisions are recorded as ADRs in [`decisions/`](decisions/README.md) — that log is authoritative and append-only. This table is a summary.

| # | Decision | Record |
|---|---|---|
| D1 | Working name `cocon` | — |
| D2 | AGPL-3.0 for the engine, Apache-2.0 for the node SDK; business model open; keep dependencies permissive (MIT/BSD/Apache) | [ADR 0017](decisions/0017-licensing.md) |
| D3 | No SSO in slice 1, OIDC later | §9.5 |
| D4 | Multi-tenant, shared schema + RLS | [ADR 0004](decisions/0004-multi-tenancy-rls.md) |
| D5 | Durable execution via per-node checkpoints | [ADR 0005](decisions/0005-durable-execution-checkpoints.md) |
| D6 | Typed items data model | [ADR 0006](decisions/0006-typed-items-data-model.md) |
| D7 | Expressions with `expr-lang/expr` | [ADR 0007](decisions/0007-expression-language.md) |
| D8 | JavaScript Code node on modernc.org/quickjs, fresh VM per run | [ADR 0015](decisions/0015-code-node-modernc-quickjs.md) (supersedes 0008) |
| D9 | Three-tier node system, WASM plugins | [ADR 0010](decisions/0010-node-tiers-wasm-plugins.md) |
| D10/D11 | Projects, groups, roles, fork & reference | [ADR 0011](decisions/0011-access-model.md) |
| D12 | n8n importer later | §14 |
| D13 | Content-addressed versions, draft/publish, Git as sync target | [ADR 0009](decisions/0009-versioning-draft-publish.md) |
| D14 | AI: LLM node + operations agent | §10 |
| D15 | UI: SvelteKit + Svelte 5 + Svelte Flow | §12.2 |
| D16 | LLM access via BYOK | [ADR 0012](decisions/0012-llm-byok.md) |
| D17 | Microsoft 365 before Google Workspace | §8.1 |
| D18/D19 | Engine design first; engine defaults E1–E5 | [ADR 0013](decisions/0013-graph-execution-semantics.md) |
| D20 | Documentation-as-code with Ma'at | [ADR 0001](decisions/0001-record-architecture-decisions.md) |
| D21 | Go single binary with roles | [ADR 0002](decisions/0002-go-single-binary.md) |
| D22 | Postgres as only stateful dependency | [ADR 0003](decisions/0003-postgres-only-infrastructure.md) |
| D23 | Job queue on `node_runs` (own implementation) | [ADR 0014](decisions/0014-job-queue-implementation.md) |
| D24 | Expression syntax and semantics (`{{ }}`, typed lone segments, strict conditions) | [ADR 0016](decisions/0016-expression-semantics.md) |
| D25 | Credential envelope encryption, project-scoped credentials, dial-time SSRF guard | [ADR 0018](decisions/0018-credentials-and-outbound-http.md) |
| D26 | Per-tenant users, argon2id, opaque hashed bearer tokens, permission strings checked in the API | [ADR 0019](decisions/0019-authentication-and-authorization.md) |
| D27 | Observability: Prometheus, OTel traces, structured logs | [ADR 0020](decisions/0020-observability.md) |
| D28 | Folders to slice 3, groups and personal projects to slice 4 | [ADR 0021](decisions/0021-defer-folders-groups-personal-projects.md) |
| D29 | One-way doors: version content hash, upgrades on load, node refs by id, credential refs as objects, own date API, one value domain, SDK module | [ADR 0022](decisions/0022-one-way-doors.md) |
| D30 | Slice 2 in three parts (2a triggers and waits, 2b plumbing, 2c nodes); Microsoft 365 to slice 3 | §4.3 |
| D31 | Explicit activation; webhooks, schedules and durable waits | [ADR 0023](decisions/0023-triggers-and-durable-waits.md) |
| D32 | Error workflows via outbox, sub-workflows started with the parent's suspend, retention jobs, per-tenant blob store | [ADR 0024](decisions/0024-workflow-plumbing.md) |
| D33 | Declarative nodes: JSON definitions with `{{ }}` templates, fixed auth schemes, cursor pagination; built in first, Slack as proof | [ADR 0025](decisions/0025-declarative-nodes.md) |
| D34 | Positioning: agents decide, cocon executes. Engineers' glue work is the main workload; agent governance and crystallization are the differentiators; roadmap re-cut | [ADR 0026](decisions/0026-positioning.md) |
| D35 | Slice 5 order: binary data gaps from 4d (5a), crystallization (5b), then the SvelteKit UI and OAuth2 authorization code (5c); OpenAPI-to-node generator dropped unless agents need it | §4.6 |
| D36 | Launch readiness before the rest of slice 5: server deployment (image, Compose with TLS, Helm, operations guide), client tooling (release binaries, `cocon login`, GitHub Action), a reproducible demo and the README come before crystallization steps 2–4 and the SvelteKit UI; crystallization interleaves while those wait on the maintainer. Community nodes are contributed as declarative definitions into this repository (ADR 0025 unchanged) | [launch-readiness](reference/launch-readiness.md) |

---

## 16. Risks
- **Scope vs. solo developer:** the biggest risk. Slice 1 is deliberately engine + API only; spikes in slice 0 settle the risky choices early.
- **Integration breadth** (n8n has 400+ nodes): countered by declarative/OpenAPI-generated nodes (agents can write them safely) and HTTP + Code nodes.
- **Competitors closing the gap** ([ADR 0026](decisions/0026-positioning.md)): n8n already builds workflows over MCP; Windmill is strong at code-first glue work; Temporal adds agent policy layers. cocon's defence is thorough, self-hosted governance plus crystallization, not being first.
- **Thesis risk:** if coding agents cannot author and operate workflows well through MCP, the positioning is wrong. Slice 3 ends with that test, before any UI work.
- **One-way doors:** definition format, expression language, item model and SDK contract. Reviewed at the end of slice 1 ([review](reference/one-way-doors-review.md), [ADR 0022](decisions/0022-one-way-doors.md)).
- **Multi-tenant security:** sandboxing and RLS must be tested continuously, not assumed.
