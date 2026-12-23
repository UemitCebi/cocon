---
title: Threat model
status: current
summary: Trust boundaries, controls and residual risks for a self-hosted cocon installation, with operator decisions and verification tests.
related_code:
  - internal/auth/permissions.go
  - internal/api/actions.go
  - internal/api/approvals.go
  - internal/api/audit.go
  - internal/api/webhooks.go
  - internal/store/store.go
  - deploy/postgres/roles.psql
  - internal/credential
  - internal/engine/runner/worker.go
  - internal/netguard
  - internal/nodes/codenode
  - .github/workflows/image.yml
  - .github/workflows/release.yml
---

# Threat model

**Who can cause a side effect, with whose credentials, and where can the
result go?** Ask these questions before exposing a workflow or issuing an
agent token. For example, an agent allowed to run a fixed refund workflow
can still supply a bad order ID. The workflow must check the customer,
order and amount against the system of record before issuing the refund.

This model covers the self-hosted server, its clients and release artifacts.
It assumes a trusted operator, host, deployment configuration, database
administrators and installed server code. Tenants may distrust each other.
Treat workflow inputs, external responses and agent decisions as untrusted,
even when the caller has authenticated. The root development Compose file
uses known secrets and is outside this deployment model.

## Where trust changes

| Boundary | What crosses it | Who enforces the decision |
|---|---|---|
| Browser, CLI or agent → TLS proxy → API | Bearer tokens, workflow changes, inputs and approval decisions | The Go API checks identity and permissions. REST and MCP share authorization. |
| External sender → webhook or resume endpoint | Events and data that can start or continue work | The trigger checks configured authentication. A resume URL carries its own authority. |
| API, scheduler and workers → Postgres and blob storage | Tenant data, credentials, checkpoints, audit records and files | Tenant-scoped transactions, database policies, restricted cross-tenant functions and tenant-scoped blob access |
| Workflow → worker → provider | Code, resolved parameters, credential use, outbound data and side effects | The worker runs installed nodes, limits JavaScript and applies network policy. The provider enforces the external account's rights. |
| Release pipeline → operator → running services | Executable code, configuration, migration privileges and keys | Maintainers control releases. Operators choose, verify and configure what runs. |

## Identity and delegated authority

**Stolen sessions or tokens.** A bearer can act within the token's current
authority. The [auth service](modules/auth.md) checks hashed tokens, expiry,
revocation and user status. The [review UI](../decisions/0052-review-ui.md)
keeps its session in the tab, accessible to script. Protect the UI origin,
terminate TLS, isolate the plain HTTP backend and keep tokens out of URLs,
logs and repositories. Revoke exposed tokens and review recent activity.
A password change alone is insufficient for a leaked API token.

**An agent follows malicious instructions.** A ticket, document or tool
response can influence an agent. Enforce limits outside the model, following
[OWASP's prompt injection guidance](https://cheatsheetseries.owasp.org/cheatsheets/LLM_Prompt_Injection_Prevention_Cheat_Sheet.html#least-privilege).
Issue a separate, expiring agent token per job. Its permissions intersect
the issuer's current rights in one project. A personal token carries human
permissions and skips agent approval policies.

| Grant or policy | Review before granting |
|---|---|
| `invoke` | An empty workflow list covers every published workflow in the project. Restrict it to reviewed workflows and validate inputs inside each one. |
| `diagnose`, `author` | Both widen read access beyond an invoke list. Outputs and fixtures can contain customer data. Authors can change drafts. Review changes and any live test nodes. |
| `act` | The agent chooses node parameters. Allowed types and credential names are separate lists. An empty list grants none of that category. Prefer a fixed workflow when the destination or operation must be constrained. |
| Approval policies | `run` and `act` gate covered calls. `deploy` covers changes to existing workflows, not creation. An agent needs a covering `publish` policy and a human decision to publish. |

[Approval](modules/approvals.md) replays the stored request under the
agent's current authority and rejects stale pins. A project admin should
inspect the actual parameters, destination, credentials, inputs and diff.
A matching revision cannot freeze external account permissions or prove
business intent. Check the replay result. Approval starts the action
immediately. Notifications are best effort.

## Tenant data and secrets

**Cross-tenant access.** The API checks project permissions within a
tenant. The [store](modules/store.md) sets tenant context per transaction
and Postgres forces row-level security on tenant tables. Queue and identity
operations cross tenants through narrowly granted functions owned by
non-login roles ([ADR 0047](../decisions/0047-rls-role-policies.md)).
[Blob storage](modules/blob.md) separates tenant namespaces. Run with
`cocon_app`, reserve `cocon_owner` for migrations and keep the function
roles separate. RLS relies on trusted code setting the right context.
Protect database credentials, storage and backups from direct access.
Tenant owners and admins have broad rights across their own projects.

**Disclosure or misuse of credentials.** The [vault](modules/credential.md)
uses envelope encryption with tenant keys wrapped by the installation
master key. Workers resolve references in the workflow's project and
check credential types. A caller can exercise a provider privilege without
receiving a secret from the vault. Limit provider scopes and separate
projects with different trust requirements. Store the master key separately
from database backups. Retain the matching keys for restores. If a provider
secret leaks, rotate it at the provider too.

**Sensitive outputs.** The worker redacts registered secret values of at
least four bytes in raw and JSON-escaped form from persisted node errors
and outputs. Derived values, binary content and ordinary business data
can remain sensitive. Vault encryption does not cover the whole database.
Limit access to execution history, approval requests, traces, fixtures,
logs and backups. Set retention and review what leaves the installation
through notifications, model prompts and exported fixtures.

## Untrusted execution and network traffic

**Outbound requests.** [Network policy](modules/netguard.md) checks the
resolved address at dial time, including new connections after redirects.
It blocks private, loopback, link-local and other special ranges by default.
Keep `COCON_HTTP_ALLOWED_CIDRS` narrow. A public destination can still be
untrusted. A generic HTTP credential does not constrain the target origin.
Review dynamic URLs and enforce destination restrictions at the network
boundary when required.

[Delegated OAuth](../guides/oauth2.md) binds authorization to the initiating
session using short-lived state and PKCE. The resource grant is restricted
to one origin and redirects are refused. Configure the exact callback,
provider endpoints and minimum scopes. Access to an origin may cover
many operations. Both API and worker need access to the token endpoint.

**User code.** Each [Code node](modules/nodes-codenode.md) invocation gets
a fresh QuickJS VM with heap, stack and time limits and no host filesystem
or network API. It runs **inside the worker process**. A runtime defect
could affect other workflows in that process. The VM also sees its inputs
and can pass data to later nodes. Review downstream sinks and console logs.
If mutually hostile authors require process isolation, use separate
installations with independent data, keys and network policies.

**Forged or repeated events.** A [webhook](modules/nodes-webhook.md)
without an auth credential accepts unauthenticated requests. Configure
sender authentication, validate event types and use a stable delivery ID
for deduplication where available. For example, GitHub preserves its
[delivery ID on redelivery](https://docs.github.com/en/webhooks/using-webhooks/best-practices-for-using-webhooks#use-the-x-github-delivery-header).
Body limits and per-process rate limits bound some costs. They do not
provide global flood protection. Keep resume URLs out of access logs and
shared channels. Anyone holding a valid link can resume the matching wait.

## Failure, detection and recovery

- **Worker loss.** Checkpoints and fenced leases protect committed state.
  After expiry, the engine can retry idempotent work. Non-idempotent work
  becomes interrupted and may already have taken effect. Reconcile with
  the provider before retrying. Use provider idempotency keys where
  supported ([engine design](../ENGINE.md#56-crash-recovery--idempotency)).
- **Resource exhaustion.** Tenant concurrency caps limit running nodes.
  Workers, storage and Postgres remain shared. Monitor queue age, lease
  expiries and disk capacity. Keep the unauthenticated metrics endpoint
  private. Follow the [operations checklist](../guides/operations.md#before-production-checklist)
  and test restores of both database and blobs.
- **Missing evidence.** The [audit log](modules/audit.md) records agent
  requests, MCP tool calls and authenticated human changes. Failure to
  start an audit event blocks the covered action. An unfinished event can
  still correspond to a committed change. Human reads and unauthenticated
  entry points lack this coverage. Correlate audit, execution and provider
  records. Protect independent logs from the same failure or compromise.
- **Compromised releases.** Pin the server image and verify its
  [signature and signing identity](../guides/deployment.md#image). Verify
  the [CLI release](../guides/install-cli.md) checksum signature and archive
  checksum. Review deployment manifests, migrations and CI changes.
  A valid signature still relies on the signing workflow and its inputs.

## How to verify the boundaries

Run [the test suite](../guides/testing.md) on a disposable installation.
These checks exercise specific cases and leave operator configuration
and provider behavior for deployment review.

| Boundary | Regression evidence |
|---|---|
| Tenant scope and files | `TestTenantIsolation`, `TestEveryTenantTableHasForcedRLS`, `TestBinaryData` |
| Agent authority and review | `TestAgentTokens`, `TestAgentActions`, `TestApprovals`, `TestAuditLog` |
| Vault, network and ingress | `TestVault`, `TestOAuthBinding`, `TestClientBlocksLoopbackAndRedirects`, `TestWebhooks` |
| JavaScript | `TestNoHostAccess`, `TestMemoryLimit`, `TestTimeoutAndCancel` |
| Recovery and contention | `task test:chaos` and the [deployed resilience suite](../reference/benchmarks.md#crash-recovery-and-tenant-isolation) |

Report suspected vulnerabilities privately through [SECURITY.md](../../SECURITY.md).
