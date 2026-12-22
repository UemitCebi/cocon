# Shared by demo.sh and crystallize.sh (sourced, not run): options, output,
# the REST and MCP calls, and a cocon server from the production Compose
# bundle plus the fake shop. See README.md.
# shellcheck shell=bash

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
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
mcp_tools() {
  curl -fsS --cacert "$work/ca.crt" "$base/mcp" -H "Authorization: Bearer $agent_token" \
    -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    -d '{"jsonrpc":"2.0","id":0,"method":"tools/list"}' | tee -a "$work/agent-received.log"
}
mcp_list() { mcp_tools | jq -r '[.result.tools[].name] | join(", ")'; }
shop_stats() { dc exec -T shop wget -qO- http://127.0.0.1:8080/stats; }

# start_server: the image (built from this checkout without --image), the
# stack, the first owner and project. Sets image, owner, pid and shop_token.
start_server() {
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
}

# person_decides APPROVAL: waits for a person to approve in the review UI;
# with --yes, approves through the API.
person_decides() {
  local approval=$1 status=pending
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
}
