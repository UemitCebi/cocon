---
title: 0045 Crystallization
status: current
summary: 'Design for turning repeated agent work into reviewed workflows (SPEC §10.3), in five steps. (0) Expressions read the paired items of earlier nodes (nodes["id"].json, as ENGINE.md planned). (1) Agents act through cocon: an act capability and a call_node MCP tool run one node with project credentials by name as an execution of mode agent, grouped into traces by an agent-given task and a trace ID; approval policies can gate it. (2) propose_workflow turns the succeeded traces of a task into a linear workflow draft (constants, inputs, references to earlier steps) with one fixture per trace, which the agent edits and deploys as usual. (3) Promotion is the existing publish approval, with the traces and fixture results as evidence; the task is then linked to the workflow and call_node points agents to it. (4) A crystallized workflow that fails is flagged as regressed, and agents are told to fall back to step-by-step work, which records new traces for a fix.'
---

# 0045. Crystallization

- **Status:** accepted
- **Date:** 2026-12-18

## Context

Crystallization is the second differentiator of
[ADR 0026](0026-positioning.md): repeated agent work becomes a reviewed,
deterministic workflow, promoted on evidence and flagged when it regresses
(SPEC §10.3). It was put after the MCP server, fixtures and the audit log.
Those are built, and slice 5b is next (SPEC §4.6).

Two facts shape the design:

- **cocon does not see agent work today.** Agents call cocon to author,
  test and run workflows. The work worth crystallizing (call an API, look
  something up, write a row, send a mail) they do with their own tools,
  outside cocon. The audit log records authoring, not those steps. There is
  nothing to crystallize from until agents act *through* cocon.
- **Expressions see only the current item.** A workflow derived from a
  trace needs step 3 to use a value from step 1 or from the input.
  ENGINE.md (expressions) and [ADR 0022](0022-one-way-doors.md) already
  designed `nodes["<node id>"].json` (the paired item via lineage), but it
  is not built.

Research (Progressive Crystallization, TraceCompiler; see ADR 0026)
compiles observed tool-call traces into programs, keeps a person in the
loop for promotion, and demotes on regression. cocon has the parts for the
last two: drafts, fixtures, publish approvals, executions and audit.

## Decision

Crystallization is built in five steps, one PR or more each, in this
order.

### Step 0: earlier nodes in expressions

Expressions get `nodes["<node id>"].json` as ENGINE.md describes: the item
of that node paired with the current item through lineage, else its first
item; `.all()` gives all of its items. This is useful without
crystallization (agents ask for it), and generated drafts need it.

### Step 1: agents act through cocon (traces)

- **A new capability, `act`**, for agent tokens. It is more than `invoke`:
  the agent chooses what runs, not a person-reviewed workflow. The token
  can limit it to node types and credential names (`actTypes`,
  `actCredentials`; empty means none, so the person issuing the token
  lists them).
- **The MCP tool `call_node`** (and `POST /v1/projects/{id}/actions`):
  `{type, params, credentials: {slot: name}, input, task, traceId?}`. It
  runs one node as an execution with mode `agent` of a hidden per-project
  workflow (like test runs use scratch workflows), so retries, timeouts,
  netguard, secret redaction, binary data and audit all apply unchanged.
  The answer holds the output items (capped like `run_<key>`), the
  execution ID and the `traceId`.
- Allowed are action and transform nodes. Triggers, Loop, Wait, approval
  and sub-workflow nodes are refused.
- **Approval policies** get the action `act`, optionally per node type, so
  a person can gate, for example, every `email.send` an agent makes.
- **Traces.** `task` is a short key the agent chooses for what it is doing
  (`refund-order`, `onboard-supplier`). The first call of an attempt has no
  `traceId` and gets a new one; later calls of the same attempt pass it.
  `end_trace({traceId, outcome: succeeded | failed, note})` closes an
  attempt. Only closed, succeeded traces count as evidence. A trace without
  a call for 24 hours is closed as `abandoned`.
- The authoring guide tells agents to prefer `run_<key>` when a workflow
  exists, and otherwise to use `call_node` with a stable `task` name for
  work they repeat.

### Step 2: proposals

- **`propose_workflow({task, traces?})`** (`author`) builds a draft from
  the succeeded traces of a task (default: the latest 10; at least 3).
- Traces are grouped by **shape**: the sequence of node types, credential
  names and parameter names. The largest group is used; others are listed
  in the answer.
- Per step and parameter, across the traces:
  - the same value in all → a literal;
  - equal to a field of an earlier step's output or of the first step's
    input → an expression (`json.…` for the previous step,
    `nodes["…"].json.…` otherwise);
  - otherwise → a field of the trigger input, which becomes the workflow's
    input (a manual trigger, so `run_<key>` can call it).
- **The answer** is a definition with a suggested key (`<task>`), one
  fixture per trace (trigger input from the trace; action nodes pinned with
  their recorded outputs; the last step's output expected), and a report:
  which parameters became literals, inputs or references, and what could
  not be explained (for example a value computed by the agent).
- The draft is a starting point, not a result. The agent reviews it, fixes
  what the report flags (often with a Set or Code node for a computed
  value), and uses the normal path: `deploy`, `run_tests`,
  `request_publish`. Nothing is deployed by the proposal itself.
- Version 1 proposes **linear** workflows only. Traces with a varying
  number of steps (loops over items) or branches are reported as not
  covered.

### Step 3: promotion on evidence

- Promotion is the existing publish approval
  ([ADR 0031](0031-approval-policies.md)); a person decides. A deployed
  draft can declare `crystallizedFrom: {task, traces}`. The approval then
  shows the evidence: the traces, their outcomes and the result of the
  fixtures generated from them.
- Once published, the task is **linked** to the workflow. `call_node` with
  that task still works but answers with a hint to use `run_<key>`. This is
  the "zero-token" path: the agent calls one tool instead of planning the
  steps again.

### Step 4: regression flags

- A published, crystallized workflow is flagged `regressed` when a
  non-test execution of it fails (configurable: the first failure, or N in
  a row). The flag is an audit event, shows on the workflow, and starts the
  project's notification workflow if one is set.
- While flagged, `run_<key>`'s description and answers tell the agent to
  fall back to `call_node` with the same task and to report the failure.
  The fallback records new traces, which are the evidence for a fixed
  version. Publishing a new version clears the flag.
- cocon never unpublishes on its own. A person decides.

### Implementation notes

- Step 0 (2026-12-18): `.items` instead of `.all()`: method calls are
  compile errors in expressions (ADR 0022). Node IDs must be literal
  strings, so references are known and checked when a workflow is saved:
  the node must be upstream, not a Loop node, and not inside a loop the
  referencing node is outside of.
- Step 1, first part (2026-12-18): the `act` capability, `call_node`,
  `end_trace` and traces. An `act` token grants `credential:use` (so the
  issuer must hold it), not `workflow:run`; people use the endpoint with
  `workflow:run`. The hidden workflow is the project's scratch workflow
  with `test_of` `*agent-actions` (never a key): a manual trigger `input`
  with the input items, connected to node `action`. Besides the node kinds
  the decision names, `core.setState`, `core.dedupe` and
  `core.respondToWebhook` are refused: the shared action workflow would
  mix workflow state and seen keys across tasks, and there is no webhook
  to answer. A trace belongs to the token that started it; another token
  or task cannot continue it. Calls of a trace are its executions
  (`executions.trace_id`). The REST endpoint answers 202 like a run;
  `call_node` waits and returns the node's outputs like `run_<key>`.
- Step 1, second part (2026-12-18): the approval policy action `act`,
  optionally limited by `nodeTypes` (empty: all); act policies have no
  workflows. The pin is the content-addressed ID of the action's
  definition (node, params, resolved credentials). A gated call without
  `traceId` starts its trace when the approval is replayed; the approval's
  result holds the `traceId`. Act-only tokens also get
  `get_authoring_guide`, which has a `call_node` section, and
  `list_approval_policies`, to see which actions will wait.
- Step 2 (2026-12-22): `POST /v1/projects/{id}/proposals` (`workflow:write`
  and `execution:read`) and the MCP tool `propose_workflow`; the logic is
  the pure package `internal/crystallize`. Decisions the text above left
  open: values are also matched inside texts, word by word, because agents
  put IDs into URLs and subjects; calls that failed inside a succeeded
  trace are left out of the shape and reported; where a call's input was
  not the output before it, helper nodes (Set, Split Out, Aggregate)
  rebuild it; traces of another shape are listed with a reason (a repeated
  step is named as a likely loop); fewer than 3 alike traces answer 200
  with the report and no definition. The input is matched before earlier
  outputs. Every generated expression is evaluated against the recorded
  traces, since fixtures pin the action nodes and never use their
  parameters.
- Step 3 (2026-12-22): `crystallizedFrom` is a top-level field of the
  definition that is not part of the version ID (like the name), so it
  travels through Git without making versions; proposals fill it in. Trace
  IDs a server does not know never block a deploy; the approval shows them
  as `not_found`. `request_publish` takes the fixtures and cocon runs them
  against the draft itself, because an agent's word is not evidence; each
  is marked as recorded (its pins equal its trace's outputs) or edited.
  Failures are shown and do not block: the person decides. The approval
  keeps results, never fixture data. The link is `workflows.task`, set by
  publishing and rolling back: one workflow per task and project, the
  latest publish wins, and a version without `crystallizedFrom` lets go.
- Step 4 (2026-12-22): the flag is set in the transaction that finishes the
  failed execution, so it cannot be lost. `settings.regressedAfter` (1 to
  20, default 1) is the number of failures in a row; unlike
  `crystallizedFrom` it is a setting and makes a new version. Only runs of
  the currently published version count, in the order they started: no
  tests, no cancelled runs, no runs from before the last publish, rollback
  or clearing. The audit event is `workflow.regressed` with the new `via`
  value `engine`, since no request caused it. The project's notification
  workflow is a new project setting (`notifyWorkflowId`, `PATCH
  /v1/projects/{id}`), not the approval policy's: policies are per action,
  and a project may have none. It is started from an outbox like error
  workflows (mode `regression`). A later success does not clear the flag,
  because one good run is no evidence that the cause is gone; another
  version does, and people who may publish can clear it themselves (an
  outage was the cause). Agents cannot. While flagged, `run_<key>` still
  runs when called; its description and answers advise against it, and
  `call_node` stops pointing to it.

## Consequences

- cocon becomes the path through which agents touch real systems, not only
  the place their workflows run. That is also governance (ADR 0026,
  differentiator 1): agents use project credentials without seeing them,
  every step is audited, and people can gate steps with policies.
- Agents have to adopt `call_node` and name their tasks. If they keep using
  their own tools, nothing is recorded. The guide and the `act`
  capability's instructions must make the benefit clear.
- Traces are executions, so retention, redaction and tenant isolation apply
  as they are. Recorded outputs become fixture pins and can hold personal
  data. Proposals warn about this as recording does (ADR 0028).
- Shape grouping and value matching are simple heuristics. They will miss
  computed values and loops. The agent and the report close the gap; a
  smarter compiler can replace step 2 later without changing steps 1, 3
  and 4.
- `act` is powerful. Its default limits are empty, so a person must list
  node types and credentials when issuing the token.

## Alternatives considered

- **Crystallizing from agent transcripts the client uploads:** no
  credential isolation, unverifiable, and every agent framework has its own
  format. Recording at the execution layer is trustworthy and the same for
  every agent.
- **Grouping traces automatically, without a task name:** clustering
  unlabelled traces is a research problem. A task name chosen by the agent
  is cheap and reliable. Clustering can be added later as a suggestion.
- **Deploying or publishing proposals automatically:** contradicts "agents
  decide, cocon executes, people approve". The proposal goes through the
  same review as any other change.
- **Shadow runs before promotion** (run the draft next to the agent and
  compare): stronger evidence, but it doubles side effects or needs pinning
  in production. Fixtures from real traces are the first form of evidence;
  shadow runs can follow.
- **Unpublishing on regression:** a single external outage would remove a
  workflow that is fine. Flagging and falling back keeps the work going.
