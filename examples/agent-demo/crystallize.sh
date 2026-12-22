#!/usr/bin/env bash
# The crystallization demo: an agent does the same task three times step by
# step, cocon turns the recorded traces into a workflow, a person approves it
# on that evidence, and from then on the agent makes one call. Then the shop
# changes its API: the workflow is flagged and the agent falls back. See
# README.md.
#
#   examples/agent-demo/crystallize.sh            # build the image from this checkout
#   examples/agent-demo/crystallize.sh --image ghcr.io/uemitcebi/cocon:<tag>   # newer than 0.2.0
#   examples/agent-demo/crystallize.sh --yes      # approve automatically (CI)
#   examples/agent-demo/crystallize.sh --keep     # leave the stack running afterwards
#
# Needs Docker with Compose v2.24+, curl, jq, and free ports 80 and 443 on 127.0.0.1.
set -euo pipefail

. "$(dirname "$0")/lib.sh"

shop=http://shop:8080
task=refund-order
calls=0 # MCP tool calls of the current refund

# act TOOL ARGS: one tool call, counted, result in $answer (not a subshell).
act() {
  mcp "$1" "$2" >"$work/answer.json" || fail "$1"
  answer=$(cat "$work/answer.json")
  calls=$((calls + 1))
}

# refund_by_steps ORDER [REASON]: what an agent does without a workflow: look
# the order up, refund its total, close the trace.
refund_by_steps() {
  local order=$1 reason=${2:-} trace total
  calls=0
  act call_node "$(jq -nc --arg t "$task" --arg u "$shop/orders/$order" \
    '{type: "http.request@1", task: $t, params: {url: $u}, credentials: {auth: "shop-api"}}')"
  [ "$(jq -r .status <<<"$answer")" = succeeded ] || fail "look up order $order: $answer"
  trace=$(jq -r .traceId <<<"$answer")
  hint=$(jq -r '.hint // ""' <<<"$answer")
  total=$(jq '.outputs.action.main[0].body.total' <<<"$answer")
  act call_node "$(jq -nc --arg t "$task" --arg u "$shop/refunds" --arg tr "$trace" --argjson o "$order" --argjson a "$total" --arg r "$reason" \
    '{type: "http.request@1", task: $t, traceId: $tr, credentials: {auth: "shop-api"},
      params: {method: "POST", url: $u, bodyType: "json", body: ({order: $o, amount: $a, currency: "EUR"} + if $r == "" then {} else {reason: $r} end)}}')"
  [ "$(jq -r .status <<<"$answer")" = succeeded ] || fail "refund order $order: $answer"
  act end_trace "$(jq -nc --arg tr "$trace" '{traceId: $tr, outcome: "succeeded"}')"
}

refunds() { shop_stats | jq -c '[.refunds[] | "\(.order) \(.amount * 100 | round)"]'; } # amounts in cents
expect_refunds() { [ "$(refunds)" = "$1" ] || fail "the shop's refunds: $(refunds), want $1"; }
workflow() { api GET "/v1/workflows/$wid"; }
description() { mcp_tools | jq -r --arg n "$tool" '.result.tools[] | select(.name == $n) | .description'; }

# =============================================================================
printf '%scocon crystallization demo%s  %srepeated agent work becomes a reviewed workflow%s\n' "$B" "$R" "$D" "$R"

step 1 "Start a cocon server"
start_server

step 2 "The operator sets the rules"
api POST "/v1/projects/$pid/credentials" "$(jq -nc --arg t "$shop_token" '{name: "shop-api", type: "httpBearer", data: {token: $t}}')" >/dev/null
operator "store the shop's API key as credential ${B}shop-api${R}"
api PUT "/v1/projects/$pid/approval-policies/publish" '{"workflows": []}' >/dev/null
operator "approval policy: an agent may ask to publish, a person decides"
agent_token=$(api POST "/v1/projects/$pid/agent-tokens" '{"name": "demo agent", "capabilities": ["act", "author", "invoke"],
  "actTypes": ["http.request@1"], "actCredentials": ["shop-api"]}' | jq -r .token)
operator "agent token: act (HTTP requests with shop-api only) + author + invoke"

step 3 "The agent refunds three orders, step by step"
for order in 1001 1003 1006; do
  refund_by_steps "$order"
  agent "order $order: call_node GET /orders/$order → call_node POST /refunds → end_trace ${D}($calls tool calls)${R}"
done
by_steps=$calls
expect_refunds '["1001 4250","1003 9990","1006 6410"]'
ok "the shop has 3 refunds with the right amounts; cocon recorded 3 traces of the task ${B}$task${R}"

step 4 "The agent proposes a workflow from its traces"
act propose_workflow "$(jq -nc --arg t "$task" '{task: $t}')"
proposal=$answer
jq -e '(.report.used | length) == 3 and (.report.unexplained | length) == 0 and (.issues | length) == 0 and (.fixtures | length) == 3 and (.report.inputs | length) == 1' \
  <<<"$proposal" >/dev/null || fail "proposal: $proposal"
key=$(jq -r .key <<<"$proposal")
input=$(jq -r '.report.inputs[0]' <<<"$proposal")
definition=$(jq -c .definition <<<"$proposal")
ok "propose_workflow: draft ${B}$key${R} from 3 traces, input ${B}$input${R}, every other value explained, 3 fixtures"
[ "$(api GET "/v1/projects/$pid/workflows" | jq '.items | length')" = 0 ] || fail "the proposal saved a workflow"
ok "nothing is saved or deployed by the proposal"
act deploy "$(jq -nc --arg k "$key" --argjson d "$definition" '{workflows: [{key: $k, definition: $d}]}')"
wid=$(jq -r '.workflows[0].workflowId // empty' <<<"$answer")
[ -n "$wid" ] || fail "deploy: $answer"
act request_publish "$(jq -nc --arg w "$wid" --argjson f "$(jq -c .fixtures <<<"$proposal")" \
  '{workflowId: $w, message: "refund orders in one call", fixtures: $f}')"
approval=$(jq -r '.approval.id // empty' <<<"$answer")
[ -n "$approval" ] || fail "no approval in: $answer"
ok "deploy a draft, request_publish with the fixtures: waiting for a person"

step 5 "A person approves, with the evidence"
evidence=$(api GET "/v1/approvals/$approval" | jq -c .summary.evidence)
[ "$(jq -r '"\(.task) \([.traces[] | select(.status == "succeeded")] | length) \([.fixtures[] | select(.passed and .recorded)] | length)"' <<<"$evidence")" = "$task 3 3" ] ||
  fail "evidence: $evidence"
ok "the approval shows 3 succeeded traces of $task, and 3 of 3 fixtures passed when cocon ran them"
expect_refunds '["1001 4250","1003 9990","1006 6410"]'
ok "running the fixtures refunded nothing: the shop is pinned to what it had answered"
person_decides "$approval"
[ "$(workflow | jq -r '.task // ""')" = "$task" ] || fail "the task is not linked: $(workflow)"
ok "approved and published; the workflow now owns the task $task"

step 6 "The next refund is one call"
tool=run_${key//\//_}
calls=0
act "$tool" "$(jq -nc --arg i "$input" '{input: {($i): "1005"}}')"
[ "$(jq -r .status <<<"$answer")" = succeeded ] || fail "$tool: $answer"
expect_refunds '["1001 4250","1003 9990","1006 6410","1005 12000"]'
one_call=$calls
agent "${B}$tool${R} {\"$input\": \"1005\"}"
ok "order 1005 refunded once, 120.00 EUR: $one_call tool call instead of $by_steps"
refund_by_steps 1002
[[ $hint == *"$tool"* ]] || fail "call_node gave no hint: $hint"
ok "an agent that still does it by steps gets the hint to use $tool"

step 7 "The shop changes its API"
dc exec -T shop wget -qO- --post-data '' http://127.0.0.1:8080/require-reason >/dev/null
operator "the shop now refuses refunds without a reason"
before=$(refunds)
act "$tool" "$(jq -nc --arg i "$input" '{input: {($i): "1007"}}')"
[ "$(jq -r .status <<<"$answer")" = failed ] || fail "$tool should fail: $answer"
expect_refunds "$before"
[[ $(jq -r '.hint // ""' <<<"$answer") == *call_node* ]] || fail "no fallback hint: $answer"
ok "$tool fails, and its answer tells the agent to report it and fall back to call_node"
[ "$(workflow | jq -r '"\(.regression.failures) \(.publishedVersionId != null)"')" = "1 true" ] || fail "no flag: $(workflow)"
[ "$(api GET "/v1/projects/$pid/audit?via=engine" | jq '[.items[] | select(.action == "workflow.regressed")] | length')" = 1 ] || fail "no audit event"
ok "the workflow is flagged as ${RED}regressed${R}, with an audit event; it stays published, a person decides"
[[ $(description) == REGRESSED* ]] || fail "the tool description has no warning"
refund_by_steps 1007 "damaged on arrival"
[ "$(shop_stats | jq -r '.refunds[-1] | "\(.order) \(.amount) \(.reason)"')" = "1007 15.75 damaged on arrival" ] || fail "fallback refund: $(refunds)"
ok "the agent refunds order 1007 by steps, with a reason: the first trace for a fixed version"

if grep -qF "$shop_token" "$work/agent-received.log"; then fail "the shop API key reached the agent"; fi
ok "the agent never saw the shop API key ($(wc -c <"$work/agent-received.log" | tr -d ' ') bytes of MCP answers checked)"

printf '\n%sDone in %s s.%s  Next: %sdocs/guides/agents-mcp.md%s, "From repeated work to a workflow".\n' \
  "$B" "$(($(date +%s) - t0))" "$R" "$B" "$R"
