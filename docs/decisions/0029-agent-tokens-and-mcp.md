---
title: 0029 Agent tokens and the MCP server
status: current
summary: Agents authenticate with agent tokens (cca_…). Each token is issued by a user for one project with a set of capabilities (invoke, diagnose, author) and an optional list of invocable workflows; its permissions are the intersection of the capabilities and the issuer's current role, enforced in auth.Authorize for every API route. The MCP server is a stateless Streamable HTTP endpoint (/mcp) built on the official Go SDK; it lists only the tools a token's capabilities allow, and published workflows become tools.
---

# 0029. Agent tokens and the MCP server

- **Status:** accepted
- **Date:** 2026-12-13

## Context

[ADR 0026](0026-positioning.md) makes agents the main authors and callers
of workflows, through an MCP server with capability-scoped tokens (SPEC
§10.2). Today every token acts with its user's full role. An agent that
should only run one workflow, or only edit drafts, would get everything
its engineer may do.

## Decision

**Agent tokens.** A third token kind next to sessions and personal tokens
([ADR 0019](0019-authentication-and-authorization.md)):

- Prefix `cca_`, same format and storage (SHA-256 hash, shown once,
  revocable, optional expiry).
- Issued by a user, for **one project**, with a name and a set of
  **capabilities**:

  | Capability | Permissions | For |
  |---|---|---|
  | `invoke` | `workflow:read`, `workflow:run`, `execution:read` | running published workflows |
  | `diagnose` | `workflow:read`, `execution:read` | reading workflows, executions, node outputs; recording fixtures |
  | `author` | `workflow:read`, `workflow:write`, `execution:read` | drafts, deploys without publishing, validation, test fixtures |

- `invoke` may be limited to a list of workflows (by ID). An empty list
  means every published workflow of the project.
- **Effective permissions = capabilities ∩ the issuer's current role** in
  the project. Demoting or disabling the issuer shrinks or blocks the
  token at once. A user can only issue capabilities they hold.
- Not grantable in v1: `workflow:publish`, `credential:*`,
  `execution:cancel|retry|resume`, `project:manage`, and every tenant
  permission. Publishing stays with people until approval policies
  exist.
- **Enforced in `auth.Authorize`** for every route, not only in MCP: an
  agent token used against the REST API has exactly the same limits.
  Routes outside the token's project are 404. The workflow list for
  `invoke` is checked where a workflow is run.

**MCP server.**

- **Transport:** Streamable HTTP at `POST /mcp` on the API server,
  stateless, JSON responses (no SSE, no sessions). Every request carries
  `Authorization: Bearer cca_…`. Stateless requests let any API replica
  answer.
- **Library:** the official Go SDK `github.com/modelcontextprotocol/go-sdk`
  (Apache-2.0/MIT). Its per-request server factory builds the tool list
  from the token.
- **Tools** depend on the capabilities. A token sees only what it may use:
  - `diagnose`: `list_workflows`, `get_workflow` (draft and issues),
    `list_executions`, `get_execution` (node runs and errors),
    `get_node_output`, `record_fixture`, `describe_node_types` (types and
    parameter schemas).
  - `author`: the `diagnose` tools, plus `validate_workflow`, `deploy`
    (drafts by key, plan with `dryRun`; never publishes) and `run_tests`
    (fixtures; nodes with credentials only as pins, since `credential:use`
    is not granted).
  - `invoke`: one tool per published, invocable workflow, `run_<key>`, with
    its name and description from the workflow. It waits up to 60 s and
    returns the status and the output of the last nodes, or the execution
    ID to poll with `get_execution`. Also `get_execution` for its own runs.
- **Errors** are tool results with `isError` and a clear message (MCP
  convention), so the agent can correct itself. Credentials never appear
  in tool results; node errors are already redacted.

**Order of work.** Agent tokens first (one PR, REST only). Then the MCP
server. The audit log of agent actions and approval policies follow as
separate ADRs and complete slice 3.

## Consequences

- One enforcement point: scoped tokens limit the REST API as well, so the
  CLI could use them in CI too (for example an `author` token for
  `cocon test`).
- The token's scope can never exceed its issuer's role, and it shrinks when
  the role does.
- Agents cannot publish, touch credentials or run drafts. They change
  drafts, test them with fixtures, and hand over to a person to publish.
- `run_<key>` tool names change when a key changes. Agents re-list tools.

## Alternatives considered

- **Service accounts** (non-human users with roles): more flexible, but
  they add a user type, and nobody is answerable for the token. Possible
  later. Agent tokens keep a human issuer.
- **Scope checks only in the MCP layer:** the same token would have full
  power against the REST API. Rejected.
- **stdio MCP via `cocon mcp`:** needs a local binary and still talks to
  the server. Clients that only speak stdio can use a generic
  HTTP-to-stdio bridge. Possible later.
- **SSE or sessions:** nothing in v1 needs server-initiated messages.
  Stateless HTTP scales and is simpler. Long runs return an execution ID
  instead.
- **A single `run_workflow(key, input)` tool:** simpler, but agents find
  and choose tools by name and description. One tool per workflow is what
  SPEC §10.2 asks for.
