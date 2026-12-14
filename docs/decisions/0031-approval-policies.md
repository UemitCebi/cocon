---
title: 0031 Approval policies
status: current
summary: Project admins set approval policies per action (publish, run, deploy) for agent tokens. A gated agent request does not run; it becomes an approval request (202, the request stored until the decision) that a person with project:manage approves or rejects. On approval cocon replays the stored request in-process as the agent token, as it is at that moment, and refuses it if what was approved changed in between (approval_stale). Requests expire after 24 h by default; a policy can start a workflow to notify people.
---

# 0031. Approval policies

- **Status:** accepted
- **Date:** 2026-12-14

## Context

[ADR 0029](0029-agent-tokens-and-mcp.md) gives agents scoped tokens, and
[ADR 0030](0030-audit-log.md) records what they do. SPEC §10.2 asks for
the third part of governance: some agent actions should need a person
first. Today agents can never publish, and they run and change workflows
whenever their capabilities allow it. Neither extreme fits every team: an
agent may run a report freely but should not send payments without a
human, and a team may let an agent publish once someone has looked at it.

The workflow approval node (`core.approval@1`, ADR 0023) pauses a running
workflow for a human decision. It cannot gate what an agent does before a
workflow runs, so this is a separate mechanism.

## Decision

**Scope: agent tokens only, three actions.** People act on their own
permissions; policies govern agents.
- `publish`: an agent token with `author` may *request* publishing a
  workflow's draft. Without a publish policy, agents still cannot publish
  (403), so this policy **enables** a gated publish.
- `run`: starting an execution of a published workflow (REST, `run_<key>`,
  `run_workflow`) needs approval. The policy **adds** a gate to `invoke`.
- `deploy`: a deploy that changes the draft of an existing workflow needs
  approval. Creating new workflows does not. It also adds a gate.

**Policies.** At most one policy per project and action, managed with
`project:manage` (`PUT|DELETE /v1/projects/{id}/approval-policies/{action}`).
A policy can:
- limit itself to listed workflows (empty: all workflows of the project);
- set `expiresAfter` (default 24 h, 1 min to 30 days);
- name a `notifyWorkflowId`.

Anyone who can read the project can list policies, agents included, so
an agent can tell in advance which of its actions will wait.

Policies live on the project, never in workflow definitions, because an
author agent edits definitions and could remove its own gate.

**Request.**
- The gated request is fully checked first (permissions, validation, the
  deploy plan), so an approval never waits on something that would fail
  anyway.
- Then the request is stored instead of run. The answer is `202` with
  the approval and `Location: /v1/approvals/{id}`; MCP tools say the
  action waits for approval.
- The stored request is the handler's decoded input. It is kept only
  until the decision or expiry, then deleted. An approver needs to see
  what they approve; the audit log keeps only a hash.
- Each request pins what it was checked against: the draft revision
  (publish), the published version (run), or a fingerprint of the deploy
  plan (deploy).

**Decision.**
- `POST /v1/approvals/{id}/approve` or `/reject`, with an optional
  `comment`. It needs `project:manage` and is refused to agent tokens.
- On approval, cocon replays the stored request in-process as the agent
  token, loaded again by its ID: a revoked or expired token, or one whose
  issuer lost the permission, fails.
- The handler runs every check again. If the pin no longer matches, the
  approval fails with `approval_stale` and nothing happens.
- For `publish`, the approval itself grants the publish permission for
  that one replay.
- The result (status and answer) is stored on the approval: `approved`
  when the replay succeeded, `failed` otherwise.
- `rejected` and `expired` never run. Expiry is checked on every read and
  decision; the hourly retention job also marks expired requests and
  deletes their stored request.

**Visibility.**
- People with `project:manage` list and read a project's approvals
  (`GET /v1/projects/{id}/approvals`, `GET /v1/approvals/{id}`).
- Agent tokens see only their own approvals: the `get_approval` tool, and
  the same endpoints.

**Audit.**
- The gated request is an audit event with status 202 and its location.
- The approve and reject requests are events of the person.
- The replay is a child event of the approve event, with `via` =
  `approval`.

**Notification.** If the policy names a workflow, cocon starts its
published version (execution mode `approval`) with the approval as input,
for example to post to Slack. This is best effort and never blocks the
request. Teams use cocon itself to route approvals.

**Agents.**
- Author tokens get a `request_publish` tool.
- All agent tokens get `get_approval`.
- Tools that hit a gate return the approval and tell the agent to wait,
  or to ask its user to approve.

## Consequences

- Teams can let agents publish, and can put a person in front of runs and
  changes that matter, per project and per workflow.
- A replay does exactly what was approved or nothing.
- The stored request can hold real data, such as run input, for up to
  the expiry. It is readable only by approvers and the agent that sent
  it, and it is deleted at the decision.
- A publication that was approved records the agent token's issuer as
  publisher. The audit log names the approver.

## Alternatives considered

- **Policies in workflow definitions:** an author agent could remove its
  own gate. Rejected.
- **Approval through the workflow approval node:** it gates steps inside a
  run, not the decision to run, publish or change. It stays for in-run
  approvals.
- **Executing as the approver:** it would hide who acted. It could also
  do more than the agent was allowed. Rejected.
- **Typed per-action payloads instead of replaying the request:** this
  needs one code path per action and loses the guarantee that the replay
  is checked exactly like the original. Rejected.
- **Gating people's actions:** out of scope; roles cover people.

## Open points

- ~~Fixtures with `live` nodes let an author agent cause side effects
  through `run_tests` without a `run` policy.~~ Resolved: agent tokens may
  mark nodes `live` only where they could run the workflow without a
  person. That needs `invoke` for the workflow and no run policy covering
  it; for a new workflow, no invoke list and no policy for all workflows.
- Two approvers (four-eyes) and "not the token's issuer" can come as
  policy options.

## Implementation notes

- `internal/api/approvals.go` has the gate, the replay and the endpoints; `internal/store/approvals.go` and migration `00023_approvals.sql` have the storage ([approvals module](../architecture/modules/approvals.md)).
- `expiresAfter` is stored in seconds.
- `cocon deploy` with an agent token under a deploy policy prints the approval and exits 3, instead of printing an empty plan as if the deploy had been applied.
- The authoring guide served to agents explains approvals and tells agents to report them, not retry.
- Tests: `TestApprovals` (api), `TestDeployCommands` (cli), `TestMCP`.
