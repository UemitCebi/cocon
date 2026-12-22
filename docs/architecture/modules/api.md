---
title: api module
status: current
summary: HTTP API — handlers, middleware and the OpenAPI contract.
related_code:
  - internal/api
  - api/openapi.yaml
---

# api

## Responsibility

Serves the public HTTP API. The contract lives in `api/openapi.yaml`
(spec-first: change the contract, then the handlers). Besides the operational
endpoints it serves authentication, users, tokens, projects, memberships,
workflows (drafts, publish, rollback, versions, activation, keys, deploys and exports), executions,
credentials, and the public webhook endpoint `/v1/hooks/{tenant}/{path}`.

## Key files

Package `cocon.xebi.io/internal/api`.


- `internal/api/server.go` — `NewHandler(log, Deps{DB, Auth, …, HTTP})` (stdlib `net/http` routing with method patterns), operational endpoints, access log (with the route pattern) and panic recovery middleware. Without `Deps.Auth` only the operational endpoints are served. `Deps.HTTP` (`HTTPObserver`, optional) receives method, route pattern, status and duration per request (Prometheus, [metrics](metrics.md)). When the request context has a recording span (`otelhttp`, set up by `serve`), the access log renames it to the route pattern and logs its `trace_id` ([tracing](tracing.md)).
- `internal/api/auth.go` — bearer middleware (`authed`), error mapping, strict JSON decoding, the `/v1` auth, user, token, project and member handlers; `routes()` lists every `/v1` route (an empty method means any method: the webhook endpoint).
- `internal/api/workflows.go` — workflows, drafts, publish, rollback, versions, publications, starting executions.
- `internal/api/deploy.go` — workflows as code ([ADR 0027](../../decisions/0027-workflows-as-code.md)):
  - `POST /v1/projects/{id}/deploy` takes up to 16 MiB. It needs `workflow:write`, plus `workflow:publish` for `publish` or `activation`. It loads `store.DeployState`, plans with [deploy](deploy.md) `MakePlan`, and compiles each workflow with the registry (`issuesOf`).
    - An invalid plan returns 422 with `plan`.
    - A dry run, or a plan without changes, returns 200 with the plan.
    - Otherwise the handler applies the plan with `store.ApplyDeploy`. `liveRegs` supplies trigger registrations for workflows that are or become active. A plan gone stale returns 409 `deploy_conflict`.
  - `GET /v1/projects/{id}/export` returns drafts in source form (`deploy.Portable`), with a free `suggestedKey` for workflows that have no key.
  - `PUT /v1/workflows/{id}/key` sets or clears a key (`workflow:write`). A taken key returns 409.
- `server.go` mounts the [MCP server](mcpserver.md) at `/mcp` (`mcpRoute`) on the same mux; its tools call the routes in-process. `Deps.MCPRunWait` sets how long run tools wait. `/mcp` is not an OpenAPI route (it speaks JSON-RPC). It also mounts the review view ([ui](ui.md)) at `GET /ui/`, with `/` and `/ui` redirecting there; these static files are not OpenAPI routes either.
- `internal/api/mcp_integration_test.go` — `TestMCP` with the SDK client: only agent tokens connect; an invoke token sees its run tool and runs it; an author token validates, deploys a draft (never publishes), runs fixtures, describes node types and records a fixture; IDs are checked before they reach a path; the authoring guide's examples pass as written, the input schemas reject malformed definitions, the `={{` prefix is a warning, and `run_workflow` runs a workflow published after the agent connected.
- `internal/api/approvals.go` — approval policies for agent actions ([ADR 0031](../../decisions/0031-approval-policies.md), module [approvals](approvals.md)): the `gate` in `startExecution`, `publish`, `deploy` and `runAction` (`act`, covered by node type); policy endpoints `GET /v1/projects/{id}/approval-policies`, `PUT|DELETE …/approval-policies/{action}`; approvals `GET /v1/projects/{id}/approvals`, `GET /v1/approvals/{id}`, `POST /v1/approvals/{id}/approve|reject`. Approved requests are replayed through `handlers.mux`; `authed` takes the replay's principal from the context.
- `internal/api/approvals_integration_test.go` — `TestApprovals`.
- `internal/api/actions.go` — agent actions ([ADR 0045](../../decisions/0045-crystallization.md) step 1): `POST /v1/projects/{id}/actions` runs one node (`type`, `params`, `credentials` by name, `input`, `task`, `traceId`) as an execution with mode `agent` of the project's hidden action workflow and answers 202 with `executionId`, `traceId`, `nodeId`, `versionId` and, when a published workflow does the task, `workflow`. Agent tokens need `act` and both the type and the credentials on their lists (403); people need `workflow:run`; credentials need `credential:use`. Triggers, Loop, Wait, approval, sub-workflow, webhook-answer and workflow-state nodes are refused (400); invalid params or unknown credentials are 422; a trace that is not open is 409 `trace_closed`. `POST /v1/projects/{id}/traces/{traceId}/end` closes a trace of the caller's token with `succeeded` or `failed`; `GET /v1/traces/{id}` returns a trace with its executions. `executionFor` lets an `act` token read the action workflow's executions even with an invoke list. An `act` approval policy gates agent actions by node type; the pin is the action definition's version ID.
- `internal/api/actions_integration_test.go` — `TestAgentActions`: issuing act lists, every refusal, a call with a credential by name (redacted in the output), a trace continued and closed, other tokens and tasks refused, a stale trace refused and abandoned by retention, an `act` policy that gates one node type (approval replays the action and starts its trace), and `call_node`/`end_trace` over MCP (act-only tokens also list the approval policies).
- `internal/api/proposals.go` — `POST /v1/projects/{id}/proposals` ([ADR 0045](../../decisions/0045-crystallization.md) step 2; `workflow:write` and `execution:read`, not for tokens limited to workflows): loads the succeeded traces of a task (the latest 10, or the named ones), lets [crystallize](crystallize.md) build the draft and validates it like a dry-run deploy. A trace with pruned data or a deleted credential is reported, not an error.
- `internal/api/evidence.go` — the evidence of an agent's publish request (step 3): the traces of the draft's `crystallizedFrom` and the results of the request's `fixtures`, which cocon runs against the draft (every node with side effects pinned, no credentials). It is made only when the request will wait (`gateSpec.summarize`) and stored in the approval's summary; the fixtures are not.
- Regression flags (step 4): `Workflow.regression`, `DELETE /v1/workflows/{id}/regression` (`clearRegression`, `workflow:publish`, so no agents), `PATCH /v1/projects/{id}` (`updateProject`, `project:manage`: `notifyWorkflowId`), and `workflow.regressed` in the answer of an action.
- `internal/api/proposals_integration_test.go` — `TestProposeWorkflow`: three refund traces become a draft whose fixtures pass and which, published, refunds a fourth order. `TestPublishEvidence`: evidence with recorded, edited, failing and refused fixtures and an unknown trace, the `call_node` hint, and one workflow per task. `TestRegressionFlags`: flag, audit event, notification, fallback hints, clearing, failures in a row.
- `internal/api/email_integration_test.go` — `TestSendEmailNode`: the 4d reference for SMTP ([ADR 0036](../../decisions/0036-email-send.md)): an `smtp` credential, an unpinned email node refused in fixtures, a published workflow that turns rows into a CSV (`util.convertToFile`) and mails it through `emailtest` with STARTTLS and PLAIN; one message with the attachment, the Message-ID in the node run, no password in it.
- `internal/api/s3_integration_test.go` — `TestS3Node`: the 4d reference for S3 ([ADR 0037](../../decisions/0037-s3.md)): an `s3` credential, unpinned S3 nodes refused in fixtures (and nothing written to the bucket), a published workflow that uploads a generated CSV to the s3test server under a dated key, lists the prefix, downloads the file and parses it again; no secret in the node run.
- `internal/api/imap_integration_test.go` — `TestIMAPTrigger`: the 4d reference for IMAP and deduplication ([ADR 0041](../../decisions/0041-imap.md), [ADR 0040](../../decisions/0040-deduplication.md)): an `imap` credential, unpinned IMAP node refused in fixtures (a pinned fixture asserts the cursor it would save), then four published runs against the imaptest server: both invoices parsed and the cursor saved, only the new one, a re-created mailbox (new UIDVALIDITY) where dedupe skips the repeat, and nothing new.
- `internal/api/sftp_integration_test.go` — `TestSFTPNode`: the 4d reference for SFTP ([ADR 0039](../../decisions/0039-sftp.md)): an `sftp` credential with a private key and pinned host key, unpinned SFTP nodes refused in fixtures (and the server untouched), a published workflow that lists `/inbox/*.csv` on the sftptest server, downloads and parses each file and moves it to `/done`; no key in the node run.
- `internal/api/llm_integration_test.go` — `TestLLMNode`: the 4d reference for the LLM node ([ADR 0035](../../decisions/0035-llm-node.md)): an `llmProvider` credential, an unpinned LLM node refused in fixtures and a pinned one passing without API calls, a published workflow classifying tickets through a fake Anthropic API with a structured answer, token usage in the node run's metrics, no key in node runs, an answer outside the schema retried.
- `internal/api/oauth2_integration_test.go` — `TestOAuth2ClientCredentials`: the 4d reference for OAuth2 ([ADR 0034](../../decisions/0034-oauth2-client-credentials.md)): a person creates an `oauth2ClientCredentials` credential (validated, secret never returned), a published workflow calls a fake API behind a fake token endpoint; one token fetch for two runs, a revoked token replaced by the node's retry, no token or secret in node runs.
- `internal/api/reference_integration_test.go` — `TestReferenceSync`: the slice 4 reference job ([examples/github-sync](../../../examples/github-sync/README.md)) end to end through the API: an agent tests, deploys and asks to publish, a person approves and activates, the scheduler and manual runs sync a fake GitHub (`fakeGitHub`: inclusive `since`, everything without one and nothing for the Unix epoch as on GitHub, update order, pages with Link headers, an injectable failing page; every third issue has labels) into a real Postgres database, labels as a `jsonb` array of names; nothing new on a second run, incremental changes, API and database failures part-way keep the watermark.
- `internal/api/audit.go` — the audit log ([ADR 0030](../../decisions/0030-audit-log.md), module [audit](audit.md)):
  - `authed` passes every agent-token request and every changing request through `audited`, which writes the event before the handler runs. If that write fails, the API answers 503 `audit_unavailable` and the handler does not run.
  - `GET /v1/projects/{id}/audit` needs `project:manage`; `GET /v1/audit` needs `user:manage`.
- `internal/api/audit_integration_test.go` — `TestAuditLog`: what is recorded and what is not, body hashes, MCP tool events with children, paging and filters, who may read, fail closed.
- `internal/api/agenttokens.go` — `POST|GET /v1/projects/{id}/agent-tokens` and `DELETE …/agent-tokens/{tokenId}` ([ADR 0029](../../decisions/0029-agent-tokens-and-mcp.md)); the secret is returned once with `Cache-Control: no-store`. Agent tokens are enforced by `auth.Authorize` for every route. In addition, `workflowFor`, `executionFor` and `listWorkflows` hide workflows outside an invoke-only token's list (404), `startExecution` requires `MayInvoke` and refuses drafts and explicit versions for agent tokens (403), and export is refused to invoke-only tokens with a list.
- `internal/api/agenttokens_integration_test.go` — `TestAgentTokens`: issuing rules, an invoke token limited to one workflow, everything outside the scope refused, author deploys and tests but cannot publish or run, the token shrinking with its issuer's role, listing and revoking.
- `internal/api/tests.go` — `POST /v1/projects/{id}/tests` ([ADR 0028](../../decisions/0028-test-fixtures.md)): up to 16 MiB and 100 fixtures, `workflow:write`. The workflows are planned like a dry-run deploy (`deploy.MakePlan`); an invalid workflow is 422 with the plan. Each fixture is parsed and prepared with [testrun](testrun.md) `NewCase`; problems become that fixture's `error`. A fixture whose test copy keeps credentials needs `credential:use`. For agent tokens, `live` nodes need what running the workflow without a person needs (`agentMayRunLive`, [ADR 0031](../../decisions/0031-approval-policies.md)). Up to 8 fixtures run at once; the answer (`TestReport`) comes when all have finished. `issuesOf` rejects `test.pinned@1` (`testrun.RejectPinned`).
  `GET /v1/executions/{id}/fixture` (`execution:read`) records a fixture from an execution (`testrun.Record`) and returns it with the workflow's key and warnings; an execution that cannot be recorded is 409 `not_recordable`.
- `internal/api/tests_integration_test.go` — `TestRunTests`: passing and failing fixtures, an unsafe fixture, an unknown key, permissions, hidden scratch workflows, mode `test`, an invalid workflow, the pinned type refused by deploy, and record then replay (test runs are not recordable). `TestFixtureBinary`: a pinned CSV file parsed by Extract from File, binary assertions that pass and fail, and `$binary` refused in trigger input (ADR 0042); a pinned mail split into one item per attachment and parsed, by Extract from File and by a Code node with `readBinary` that passes the file on (ADR 0043, 0044).
- `internal/api/deploy_integration_test.go` — `TestDeploy`: plan, deploy with publish, resolved references, redeploy and rename, invalid input, activation, a stale apply refused as a whole, export and keys, permissions.
- `internal/api/webhooks.go` — activate/deactivate/triggers handlers (`GET …/triggers` lists webhooks with their URLs and, while active, schedules with spec, time zone, overlap, next and last run) and the webhook endpoint: resolve the route across tenants, rate limit (`rateLimiter`, token bucket per webhook and process), body limit, authentication with the trigger's credential, start the execution (mode `webhook`, optional dedup key), then answer by response mode. `responseNode`/`lastNode` wait for `Deps.Events` notifications (polling every 100 ms without it, every second as a safety net with it) up to `WebhookConfig.ResponseTimeout`, then 202. `WebhookConfig` (public URL, body limit, default rate limit, response timeout) comes from [configuration](../../reference/configuration.md).
- `internal/api/webhooks_integration_test.go` — `TestWebhooks`: activation, authentication, method/tenant/body checks, all response modes, a failed execution, route conflicts between workflows, deactivation, generated paths, republish and rollback while active, dedup and rate limit, response timeout.
- `internal/api/binary_integration_test.go` — `TestBinaryAPI`: a webhook with a PNG body stores binary data, node run `binary`, download headers, other tenant and unrelated executions 404.
- `internal/api/tenant.go` — `GET /v1/tenant` (any member) and `PATCH /v1/tenant` (`tenant:manage`): the retention policy (`dataRetentionDays`, `executionRetentionDays`, `auditRetentionDays` (default 365, [ADR 0030](../../decisions/0030-audit-log.md)); absent fields stay, `null` keeps forever, 1–36500 days).
- `internal/api/tenant_integration_test.go` — `TestRetentionAPI`: defaults, owner-only changes, null and invalid values, a pruned execution (`dataPrunedAt`, node run `pruned`, retry 409 `data_pruned`).
- `internal/api/resume_integration_test.go` — `TestResume`: `POST /v1/executions/{id}/resume` permissions and tenant isolation, the public resume URL taken from `execution.resumeUrl` (GET link with `?approved=true`), wrong token, second resume.
- `internal/api/state.go` — `GET /v1/workflows/{id}/state` (`workflow:read`, agents too) and `PUT` (`workflow:publish`, people only; 400 for states over the limits) ([ADR 0032](../../decisions/0032-sync-primitives.md)).
- `internal/api/executions.go` — execution listing (executions carry `stateAfter` when they saved workflow state, `parentExecutionId` for waited-for sub-workflows and `dataPrunedAt` once retention removed their payloads; node run details then have `pruned: true` and no outputs), detail (node run details list `binary` references per port and item; `GET /v1/executions/{id}/blobs/{blobId}` downloads a referenced blob as an attachment with `nosniff` and `Content-Security-Policy: sandbox`; failed executions with an error workflow add `errorWorkflow`: `pending`, `started` with its execution ID, or `failed` with the reason), node run detail, cancel, retry, resume (`POST /v1/executions/{id}/resume`, `execution:resume`) and the public resume URL `GET|POST /v1/resume/{id}/{token}/{nodeId}` (POST body or GET query parameters as data; `true`/`false` become booleans; 404 for a wrong token, 409 `not_waiting`).
- `internal/api/credentials.go` — credentials (write-only secrets), credential and node types.
- `internal/api/workflows_integration_test.go` — workflows, executions and credentials over HTTP with real workers.
- `internal/api/e2e_integration_test.go` — the slice 1 reference workflow (Manual Trigger → HTTP → IF → Set | Code → Merge → Postgres) created, published and run over HTTP against a real HTTP service and a target Postgres; also a failing item. `newServerWith` takes a registry with the HTTP and Postgres nodes allowed to reach loopback.
- `internal/api/contract_test.go` — the served routes must equal the operations in `api/openapi.yaml`, and only the operational endpoints and login may be public.
- `internal/api/auth_integration_test.go` — the whole auth flow over HTTP against Postgres.
- `api/openapi.yaml` — OpenAPI 3.0.3 contract (global `bearer` security; public operations set `security: []`).

## Interfaces / contracts

| Endpoint | Purpose |
|---|---|
| `GET /healthz` | liveness, no dependencies checked |
| `GET /readyz` | readiness, pings Postgres (503 when unavailable) |
| `GET /v1/version` | build version and commit |
| `POST /v1/auth/login` | tenant + email + password → session token (public) |
| `POST /v1/auth/logout` | revoke the calling token |
| `GET /v1/me`, `PUT /v1/me/password` | the caller; set password |
| `GET`/`POST /v1/me/tokens`, `DELETE /v1/me/tokens/{id}` | personal API tokens |
| `GET`/`POST /v1/users`, `PATCH /v1/users/{id}` | user management (`user:manage`) |
| `GET`/`POST /v1/projects` | readable projects with the caller's role; create (creator becomes admin) |
| `GET /v1/projects/{id}/members`, `PUT`/`DELETE /v1/projects/{id}/members/{userId}` | memberships (`project:read` / `project:manage`) |
| `GET`/`POST /v1/projects/{id}/workflows` | list (without drafts) / create from a definition (`workflow:read` / `workflow:write`); `schemaVersion` 1 definitions are accepted and upgraded |
| `GET /v1/workflows/{id}` | workflow with draft, `draftRevision` and the draft's validation `issues` |
| `PUT /v1/workflows/{id}/draft` | replace the draft; `baseRevision` required, 409 `revision_conflict` when stale |
| `POST /v1/workflows/{id}/publish`, `POST …/rollback` | move the live version (`workflow:publish`); 201 new, 200 unchanged, 422 `invalid_workflow` with issues |
| `GET /v1/workflows/{id}/versions[/{versionId}]`, `GET …/publications` | version history; publish/rollback history |
| `GET /v1/workflows/{id}/schemas?version=` | newest inferred output schema per node and port over the last 50 executions (`version`: an ID or `published`) |
| `POST`/`GET /v1/workflows/{id}/executions` | start (`workflow:run`; `version`: `published` default, `draft`, or an ID; 202 + `Location`) / list (cursor pagination, `status`, `limit` ≤ 200) |
| `GET /v1/executions/{id}`, `GET …/node-runs/{nodeId}?scope=`, `POST …/cancel` | execution with node runs; node run with attempts, input references, output items and inferred schemas per port; cancel (`execution:cancel`, 409 when finished) |
| `POST /v1/executions/{id}/retry` | `{fromNodeId}` → new execution (`mode` `retry`, `retryOf`), 202 + `Location` (`execution:retry`); 400 for triggers, loop body and unknown nodes, 409 `execution_running`. Reused runs are marked `reused` in node run lists |
| `GET`/`POST /v1/projects/{id}/credentials`, `PATCH`/`DELETE /v1/credentials/{id}` | credentials (`credential:use` to list, `credential:write` to change); secrets are never returned |
| `GET /v1/credential-types`, `GET /v1/node-types` | installed types (node types carry `kind` and `mode` as strings) |

- Authentication: `Authorization: Bearer <ccs_…|cct_…>` ([auth](auth.md), [ADR 0019](../../decisions/0019-authentication-and-authorization.md)).
- Errors: `{"code", "message"}` with `invalid` (400), `unauthenticated` / `invalid_login` (401, with `WWW-Authenticate`), `forbidden` (403), `not_found` (404, also for projects the caller cannot read and malformed IDs), `conflict` (409), `rate_limited` (429, `Retry-After`), `internal` (500, logged).
- Workflow, execution and credential endpoints authorize through the resource's project (`auth.Service.Authorize`); resources in projects the caller cannot read are 404.
- Drafts may contain validation errors (saved, reported as `issues`); errors block publish and draft runs (422). Running a draft stores it as a `draft_snapshot` version; publishing the same content later promotes that version.
- `PATCH /v1/credentials/{id}` with `data` replaces all fields (send secrets again).
- Output items in node run details keep large integers exact.
- Request bodies: JSON, at most 1 MiB, unknown fields rejected. Lists are `{"items": […]}`. Responses carrying secrets set `Cache-Control: no-store`.
## Gotchas

- Executions are listed per workflow (`/v1/workflows/{id}/executions`) rather than `GET /v1/executions?workflowId=` as sketched in ENGINE.md §9: the workflow carries the project for authorization.

- Token and session expiry is checked by Postgres (`authenticate_token`, database clock). Tests of expiry poll instead of sleeping an exact time: container clocks drift from the host's.
- OpenAPI 3.0.3, not 3.1, until code generation is chosen (oapi-codegen's 3.1 support is partial).
- Handler tests build requests with `httptest.NewRequestWithContext(t.Context(), …)`; the `noctx` linter rejects context-less requests.

The OpenAPI approval summary documents trace and fixture evidence, action
parameters and the shared planned workflow schema. Generated clients use
`getWorkflowVersion` for the workflow endpoint and `getVersion` for the
server build. Both HTTP paths are unchanged.

The credential-type catalog describes each field by name, display name,
secret flag and required flag. The UI builds forms from those descriptors.
Only credential metadata is readable.

## Delegated OAuth2

`oauth.go` provides session-only status, start and finish operations under
`/v1/oauth2/{id}` for credential writers. GET /v1/oauth2/callback is
public. It redirects to a fixed UI hash and sets a five-minute HttpOnly
handoff cookie, with no grant or API authority. Finish consumes the
handoff and checks the sealed transaction. See [ADR 0053](../../decisions/0053-oauth2-authorization-code.md).
