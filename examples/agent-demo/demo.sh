#!/usr/bin/env bash
# The cocon agent demo: an agent builds, tests and ships a workflow over MCP,
# a person approves it, every worker is killed mid-run, and the run still
# finishes with its side effect done exactly once. See README.md.
#
#   examples/agent-demo/demo.sh            # build the image from this checkout
#   examples/agent-demo/demo.sh --image ghcr.io/uemitcebi/cocon:0.2.0
#   examples/agent-demo/demo.sh --yes      # approve automatically (CI, recordings)
#   examples/agent-demo/demo.sh --keep     # leave the stack running afterwards
#
# COCON_DEMO_IMAGE sets the default for --image (the GIF recording uses it).
# Needs Docker with Compose v2.24+, curl, jq, and free ports 80 and 443 on 127.0.0.1.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
image=${COCON_DEMO_IMAGE:-} yes=false keep=false
while [ $# -gt 0 ]; do
  case "$1" in
    --image) image=$2; shift ;;
    --yes) yes=true ;;
    --keep) keep=true ;;
    *) echo "unknown option $1" >&2; exit 2 ;;
  esac
  shift
done

project=cocon-agent-demo
work=${DEMO_WORK:-$(mktemp -d)}
bundle="$work/deploy/compose"
password=demo-owner-password
base=https://localhost

# --- presentation -------------------------------------------------------------
if [ -t 1 ] || [ -n "${FORCE_COLOR:-}" ]; then
  B=$'\e[1m' D=$'\e[2m' R=$'\e[0m' G=$'\e[32m' Y=$'\e[33m' C=$'\e[36m' M=$'\e[35m' RED=$'\e[31m'
else
  B="" D="" R="" G="" Y="" C="" M="" RED=""
fi
t0=$(date +%s)
step() { printf '\n%s%s%s %s%s\n' "$B" "$1" "$R" "$B$2" "$R"; }
say() { printf '  %s%-8s%s %s\n' "$1" "$2" "$R" "$3"; }
operator() { say "$C" operator "$*"; }
agent() { say "$M" agent "$*"; }
person() { say "$Y" person "$*"; }
ok() { printf '  %s✔%s %s\n' "$G" "$R" "$*"; }
note() { printf '  %s%s%s\n' "$D" "$*" "$R"; }
fail() { printf '  %s✘ %s%s\n' "$RED" "$*" "$R" >&2; exit 1; }

# --- plumbing -----------------------------------------------------------------
dc() { docker compose -p "$project" --project-directory "$bundle" -f "$bundle/compose.yaml" -f "$bundle/compose.demo.yaml" "$@"; }
cleanup() {
  status=$?
  if [ "$status" -ne 0 ] && [ -f "$bundle/compose.yaml" ]; then
    dc ps -a >&2 || true
    dc logs --tail 30 >&2 || true
  fi
  if $keep && [ "$status" -eq 0 ]; then
    note "The stack keeps running: $base/ui/ (tenant demo, owner@demo.example, $password)."
    note "Stop it: docker compose -p $project --project-directory $bundle -f $bundle/compose.yaml -f $bundle/compose.demo.yaml down -v"
  elif [ -f "$bundle/compose.yaml" ]; then
    dc down -v --remove-orphans >/dev/null 2>&1 || true
    [ -n "${DEMO_WORK:-}" ] || rm -rf "$work"
  fi
  exit "$status"
}
trap cleanup EXIT

# api METHOD PATH [JSON] — the REST API as the operator (owner token).
api() {
  local m=$1 p=$2
  shift 2
  curl -fsS --cacert "$work/ca.crt" -X "$m" -H "Authorization: Bearer $owner" -H 'Content-Type: application/json' \
    "$base$p" ${1:+-d "$1"}
}

# mcp TOOL [ARGS-JSON] — one MCP tool call as the agent: JSON-RPC over
# Streamable HTTP with the agent token, exactly what an MCP client sends.
# Prints the tool's text result; fails on an MCP error.
mcp_id=0
mcp() {
  local tool=$1 args=${2:-'{}'} out
  mcp_id=$((mcp_id + 1))
  out=$(curl -fsS --cacert "$work/ca.crt" "$base/mcp" -H "Authorization: Bearer $agent_token" \
    -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    -d "$(jq -nc --arg t "$tool" --argjson a "$args" --argjson id "$mcp_id" \
      '{jsonrpc: "2.0", id: $id, method: "tools/call", params: {name: $t, arguments: $a}}')")
  printf '%s\n' "$out" >>"$work/agent-received.log" # everything the agent got back
  if [ "$(jq -r '.error // .result.isError // false' <<<"$out")" != false ]; then
    printf '%s\n' "$out" >&2
    return 1
  fi
  jq -r '.result.content[0].text' <<<"$out"
}
mcp_list() {
  curl -fsS --cacert "$work/ca.crt" "$base/mcp" -H "Authorization: Bearer $agent_token" \
    -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    -d '{"jsonrpc":"2.0","id":0,"method":"tools/list"}' | tee -a "$work/agent-received.log" | jq -r '[.result.tools[].name] | join(", ")'
}
shop_stats() { dc exec -T shop wget -qO- http://127.0.0.1:8080/stats; }

# =============================================================================
printf '%scocon agent demo%s  %sagents decide, cocon executes%s\n' "$B" "$R" "$D" "$R"

step 1 "Start a cocon server"
if [ -z "$image" ]; then
  image=ghcr.io/uemitcebi/cocon:demo
  operator "build the image from this checkout"
  docker build -q -t "$image" --build-arg VERSION=demo "$root" >/dev/null
  t0=$(date +%s) # the build is not part of the install
fi
case "$image" in
  ghcr.io/uemitcebi/cocon:*) ;;
  *) fail "--image must be ghcr.io/uemitcebi/cocon:<tag> (the bundle uses that name)" ;;
esac
mkdir -p "$work"
cp -R "$root/deploy" "$work/deploy"
cp "$here/compose.demo.yaml" "$bundle/"
cp -R "$here/shop" "$bundle/shop"
shop_token=shop_$(openssl rand -hex 16)
"$bundle/init.sh" localhost >/dev/null
{
  echo "COCON_VERSION=${image#ghcr.io/uemitcebi/cocon:}"
  echo "COCON_HTTP_ALLOWED_CIDRS=172.30.99.10/32"
  echo "SHOP_TOKEN=$shop_token"
} >>"$bundle/.env"
operator "docker compose up: Caddy (TLS), api, 2 workers, scheduler, Postgres, backups + a fake shop API"
dc up -d --wait --quiet-pull >"$work/up.log" 2>&1 &
up=$!
if [ -t 1 ]; then # a live line of services that are up, for people watching
  services=$(dc config --services | grep -cv '^migrate$' || true)
  while kill -0 "$up" 2>/dev/null; do
    ready=$(dc ps --format '{{.Service}} {{.Health}} {{.State}}' 2>/dev/null | awk '$2 == "healthy" || ($2 == "" && $3 == "running") { print $1 }' | sort -u | tr '\n' ' ')
    printf '\r\e[K  %s⠿%s %s%s/%s up%s  %s' "$D" "$R" "$B" "$(wc -w <<<"$ready" | tr -d ' ')" "$services" "$R" "$ready"
    sleep 0.5
  done
  printf '\r\e[K'
fi
wait "$up" || { cat "$work/up.log" >&2; fail "docker compose up"; }
out=$(printf '%s\n' "$password" | dc run --rm -T api admin bootstrap --tenant demo --email owner@demo.example --password-stdin 2>/dev/null)
owner=$(grep -E '^cct_' <<<"$out")
pid=$(sed -nE 's/^Project +default \(([^)]+)\)$/\1/p' <<<"$out")
for _ in $(seq 30); do dc cp caddy:/data/caddy/pki/authorities/local/root.crt "$work/ca.crt" >/dev/null 2>&1 && break; sleep 1; done
ok "up in $(($(date +%s) - t0)) s at $base (UI $base/ui/, MCP $base/mcp)"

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
if $yes; then
  person "reviews the draft at $base/ui/ and approves ${D}(--yes: through the API)${R}"
  api POST "/v1/approvals/$approval/approve" '{"comment": "looks good"}' >/dev/null
else
  person "open $base/ui/ — tenant ${B}demo${R}, ${B}owner@demo.example${R}, password ${B}$password${R}"
  person "(your browser will warn about the local certificate) → Approvals → approve"
fi
for _ in $(seq 600); do
  status=$(api GET "/v1/approvals/$approval" | jq -r .status)
  [ "$status" = pending ] || break
  sleep 1
done
[ "$status" = approved ] || fail "approval $status"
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
