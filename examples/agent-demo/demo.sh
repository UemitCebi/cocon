#!/usr/bin/env bash
# The cocon agent demo: an agent builds, tests and ships a workflow over MCP,
# a person approves it, every worker is killed mid-run, and the run still
# finishes with its side effect done exactly once. See README.md.
#
#   examples/agent-demo/demo.sh            # build the image from this checkout
#   examples/agent-demo/demo.sh --image ghcr.io/uemitcebi/cocon:0.4.0
#   examples/agent-demo/demo.sh --yes      # approve automatically (CI, recordings)
#   examples/agent-demo/demo.sh --keep     # leave the stack running afterwards
#
# COCON_DEMO_IMAGE sets the default for --image (the GIF recording uses it).
# Needs Docker with Compose v2.24+, curl, jq, and free ports 80 and 443 on 127.0.0.1.
set -euo pipefail

. "$(dirname "$0")/lib.sh"

# =============================================================================
printf '%scocon agent demo%s  %sagents decide, cocon executes%s\n' "$B" "$R" "$D" "$R"

step 1 "Start a cocon server"
start_server

step 2 "The operator sets the rules"
api POST "/v1/projects/$pid/credentials" "$(jq -nc --arg t "$shop_token" '{name: "shop-api", type: "httpBearer", data: {token: $t}}')" >/dev/null
operator "store the shop's API key as credential ${B}shop-api${R} (encrypted; agents only ever see the name)"
api PUT "/v1/projects/$pid/approval-policies/publish" '{"workflows": []}' >/dev/null
operator "approval policy: an agent may ask to publish, a person decides"
agent_token=$(api POST "/v1/projects/$pid/agent-tokens" '{"name": "demo agent", "capabilities": ["author", "invoke"]}' | jq -r .token)
operator "agent token: capabilities author + invoke, this project only"
note "netguard: nodes may reach the internet and 172.30.99.10 (the shop), nothing else internal"

step 3 "The agent builds a workflow over MCP"
tools=$(mcp_list)
agent "connects over MCP: $(tr ',' '\n' <<<"$tools" | wc -l | tr -d ' ') tools for its capabilities (validate_workflow, run_tests, deploy, …)"
wf=$(jq -c . "$here/repo/workflows/shop/daily-revenue.json")
fixture=$(jq -c . "$here/repo/tests/shop/daily-revenue/sums-orders.json")
key=shop/daily-revenue
agent "writes ${B}$key${R}: fetch orders (paginated) → sum up → wait 5 s → post a report"
v=$(mcp validate_workflow "$(jq -nc --arg k "$key" --argjson d "$wf" '{key: $k, definition: $d}')")
jq -e '.valid == true' <<<"$v" >/dev/null || fail "validation: $v"
ok "validate_workflow: valid, credential ${B}shop-api${R} resolved by name"
t=$(mcp run_tests "$(jq -nc --arg k "$key" --argjson d "$wf" --argjson f "$fixture" \
  '{workflows: [{key: $k, definition: $d}], fixtures: [{key: $k, name: "sums-orders", fixture: $f}]}')")
[ "$(jq -r '[.results[] | select(.passed)] | length' <<<"$t")" = 1 ] || fail "tests: $t"
ok "run_tests: 1 passed (the shop API is pinned in the fixture; nothing was sent)"
d=$(mcp deploy "$(jq -nc --arg k "$key" --argjson d "$wf" '{workflows: [{key: $k, definition: $d}]}')")
wid=$(jq -r '.workflows[0].workflowId // empty' <<<"$d")
[ -n "$wid" ] || fail "deploy: $d"
ok "deploy: saved as a draft"
if mcp run_workflow "$(jq -nc --arg k "$key" '{key: $k}')" >/dev/null 2>&1; then
  fail "the agent ran an unpublished workflow"
fi
ok "run_workflow: refused, nothing is published yet"
a=$(mcp request_publish "$(jq -nc --arg w "$wid" '{workflowId: $w, message: "daily revenue report"}')")
approval=$(jq -r '.approval.id // .id // empty' <<<"$a")
[ -n "$approval" ] || fail "no approval in: $a"
ok "request_publish: waiting for a person"

step 4 "A person approves"
person_decides "$approval"
ok "approved: published as the agent, recorded in the audit log"

step 5 "The agent runs it — and every worker dies mid-run"
mcp run_workflow "$(jq -nc --arg k "$key" '{key: $k}')" >"$work/run.json" 2>"$work/run.err" &
runner=$!
agent "run_workflow $key"
exec_id=""
for _ in $(seq 100); do
  exec_id=$(api GET "/v1/workflows/$wid/executions" | jq -r '.items[0].id // empty')
  [ -n "$exec_id" ] && [ "$(api GET "/v1/executions/$exec_id" | jq -r '.nodeRuns[]? | select(.nodeId == "settle") | .status')" = running ] && break
  sleep 0.2
done
operator "orders fetched and summed; while it waits: ${RED}docker compose kill worker${R} (both)"
dc kill worker >/dev/null 2>&1
sleep 1
operator "start new workers: docker compose up -d worker"
dc up -d --no-deps worker >/dev/null 2>&1
wait "$runner" || fail "run_workflow: $(cat "$work/run.err")"
ex=$(api GET "/v1/executions/$exec_id")
[ "$(jq -r .status <<<"$ex")" = succeeded ] || fail "execution: $(jq -c '{status, error}' <<<"$ex")"
recovered=$(jq -r '.nodeRuns[] | select(.nodeId == "settle") | .crashRecoveries // 0' <<<"$ex")
stats=$(shop_stats)
ok "succeeded: $(jq -r '.last_report | "\(.orders) orders, revenue \(.revenue)"' <<<"$stats")"
ok "the waiting step was taken over by a new worker (crashRecoveries: $recovered); finished steps did not run again"
ok "shop API: orders fetched $(jq -r .orders_requests <<<"$stats")× (2 pages), report posted $(jq -r .reports <<<"$stats")× — exactly once"
[ "$(jq -r .reports <<<"$stats")" = 1 ] && [ "$(jq -r .orders_requests <<<"$stats")" = 2 ] && [ "$recovered" -ge 1 ] ||
  fail "unexpected: $stats, recoveries $recovered"

step 6 "What the agent could not do, and what it did"
if curl -fsS -o /dev/null --cacert "$work/ca.crt" -H "Authorization: Bearer $agent_token" "$base/v1/approvals/$approval/approve" -X POST 2>/dev/null; then
  fail "the agent approved"
fi
ok "approve its own request: forbidden"
audit=$(api GET "/v1/projects/$pid/audit")
if grep -qF "$shop_token" "$work/agent-received.log" || grep -qF "$shop_token" <<<"$audit"; then
  fail "the shop API key reached the agent or the audit log"
fi
ok "see the shop API key: never ($(wc -c <"$work/agent-received.log" | tr -d ' ') bytes of MCP answers and the audit log checked)"
events=$(jq '[.items[] | select(.tokenKind == "agent")] | length' <<<"$audit")
refused=$(jq '[.items[] | select(.tokenKind == "agent" and .status == 403)] | length' <<<"$audit")
ok "audit log: $events agent events, each written before it ran, the refused approval among them ($refused)"

printf '\n%sDone in %s s.%s  Next: %sdocs/guides/agents-mcp.md%s connects your own agent the same way.\n' \
  "$B" "$(($(date +%s) - t0))" "$R" "$B" "$R"
