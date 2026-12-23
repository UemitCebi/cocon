---
title: approvals module
status: current
summary: Approval policies for agent actions (ADR 0031) — the gate in the publish, run, deploy and agent-action (act) handlers that turns a covered agent request into a stored approval, the approve/reject endpoints that replay it in-process as the agent token with a pin check, notification workflows, and expiry; storage in store, tools in mcpserver.
related_code:
  - internal/api/approvals.go
  - internal/store/approvals.go
---

# approvals

## Responsibility

Puts a person in front of the agent actions that a project chooses
([ADR 0031](../../decisions/0031-approval-policies.md)): publishing,
running, deploying changes to existing workflows and [single-node actions](../../decisions/0045-crystallization.md). It has no package
of its own:
- the gate, the replay and the endpoints are in [api](api.md);
- the tables and queries are in [store](store.md);
- the tools are in [mcpserver](mcpserver.md).

## Key files

- `internal/api/approvals.go`:
  - **`gate(w, r, p, gateSpec)`** is called by a handler after every other check. It does nothing for people. For an agent token whose request a project policy covers, it stores the request and answers 202 with the approval and `Location`. For `required` actions (publish) without a covering policy, it answers 403. During a replay it compares the pin and answers 409 `approval_stale` on a mismatch.
  - **`replay`** loads the agent token again (`auth.Service.TokenPrincipal`) and sends the stored request through the mux. The `replayKey` context value makes `authed` use that principal instead of a bearer token. Context values cannot come from clients.
  - **`decideApproval`**, `getApproval`, `listApprovals`: the approval endpoints.
  - **Policy endpoints:** `listApprovalPolicies`, `setApprovalPolicy`, `deleteApprovalPolicy`.
  - **`notifyApproval`** starts the policy's notification workflow.
  - `decodeOptional`.
- **Gates:**
  - `runAction` (`act`), pinned to the action definition with resolved credential references. A policy can cover selected node types.
  - `startExecution` (`run`), pinned to the published version.
  - `publish` (`publish`, `required`), pinned to the draft revision and the live version. Agent tokens are authorized for `workflow:write` there, and the approval grants the publish.
  - `deploy` (`deploy`), pinned to `planPin`, a fingerprint of each plan entry's base state. It applies only when an entry updates an existing workflow that the policy covers.
- `internal/store/approvals.go`:
  - Policies: `ApprovalPolicies`, `ApprovalPolicyFor`, `SetApprovalPolicy`, `DeleteApprovalPolicy`.
  - Approvals: `CreateApproval`, `Approval`, `Approvals`, `DecideApproval` (locks the pending row, returns it with the request, then clears the request), `SetApprovalResult`, `PruneApprovals`.
  - Helpers: `ActiveTokenOwner` (with the token's act lists, ADR 0045), `ProjectHasWorkflows`.
- `internal/api/approvals_integration_test.go`, `TestApprovals`:
  - policy rules, and gating of run, publish and deploy;
  - who may read and decide;
  - approve, reject, stale, expiry, a revoked token, notification;
  - audit children and the MCP tools.

- `internal/api/evidence.go`: the traces and fixture results shown with a publish request ([api](api.md), [ADR 0045](../../decisions/0045-crystallization.md) step 3).

## Interfaces / contracts

- **Policies:** at most one per project and action (`publish`, `run`, `deploy`, `act`); workflows (empty: all; not for `act`); `nodeTypes` (only `act`, [ADR 0045](../../decisions/0045-crystallization.md): the node types whose agent actions wait, empty: all; migration `00027_act_approvals.sql`, `ApprovalPolicy.CoversType`); `expiresAfter` (1m to 720h, default 24h); `notifyWorkflowId` (a workflow of the project). Setting one needs `project:manage`; reading needs `project:read`, so agents can read them too.
- **Approval statuses:** `pending`, then `approved` (the replay succeeded), `failed` (the replay answered ≥ 400, or the token was unusable), `rejected`, or `expired`. Expiry applies when it passes (`approvalOf`); retention writes it within the hour.
- **The stored request** is the handler's decoded input, re-encoded (at most 1 MiB). It is visible to approvers and to the requesting token, and deleted at the decision or expiry (a check constraint enforces it). The audit log keeps only its hash.
- **Replays:**
  - The replay is audited as a child of the approve event, with `via` = `approval`.
  - Its answer (at most 64 KiB) is kept in `result`.
- **Notification:** the policy's workflow is started in mode `approval`. Its input holds the approval without the request, plus `approvePath` and `rejectPath`. This is best effort; failures are logged.

## Gotchas

- A new agent action that should be gateable needs a `gate` call in its handler after all validation, and a pin that captures what the approver sees.
- The replay runs inside the approve request. A slow action makes the approval call slow.
- A crash between the decision and the stored result leaves `approved` without `resultStatus`. Check the audit log for the replay's outcome.
- Publishing through an approval records the token's issuer as publisher; the approver is in the audit log and on the approval.
- Fixtures with `live` nodes: `agentMayRunLive` (`internal/api/tests.go`) lets agent tokens mark nodes `live` only where they could run the workflow without a person. That needs `invoke` for the workflow and no run policy covering it. Otherwise tests would bypass the policy.
