#!/usr/bin/env bash
# Install test (launch readiness, milestone 2): installs the deploy/compose
# bundle from scratch the way an operator would, then works with it the way an
# engineer would, and records how long each part took.
#
#   operator  init.sh, docker compose up, admin bootstrap (password, project)
#   engineer  cocon validate, test and deploy --publish of test/install/repo
#             over HTTPS, then a run through the API
#   restore   a backup taken after the run, restored; the run is still there
#
# Usage: test/install/install-test.sh [image]
#   image  defaults to building ghcr.io/uemitcebi/cocon:install-test from this
#          checkout (not timed: operators pull the published image).
#
# Needs Docker with Compose v2, Go, curl and jq, and free ports 80 and 443.
# With GITHUB_STEP_SUMMARY set, the timings are written there as a table;
# they are also printed.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
project=cocon-install-test
password=install-test-owner-pw
image=${1:-}

log() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

# The bundle as shipped, plus one test override (written below): Caddy on
# 127.0.0.1 only, because some CI runners hold 127.0.0.2:443 and then
# 0.0.0.0:443 cannot be bound. COMPOSE_FILE also reaches the bundle's own
# scripts (restore.sh, rotate-master-key.sh), which call plain docker compose.
export COMPOSE_FILE="$work/deploy/compose/compose.yaml:$work/deploy/compose/compose.test.yaml"
dc() { docker compose -p "$project" --project-directory "$work/deploy/compose" "$@"; }
cleanup() {
	status=$?
	if [ "$status" -ne 0 ] && [ -f "$work/deploy/compose/compose.yaml" ]; then
		dc ps -a || true
		dc logs --tail 50 || true
	fi
	[ -f "$work/deploy/compose/compose.yaml" ] && dc --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT

if [ -z "$image" ]; then
	log "build image (not timed)"
	image=ghcr.io/uemitcebi/cocon:install-test
	docker build -q -t "$image" --build-arg VERSION=install-test "$root" >/dev/null
fi
case "$image" in
ghcr.io/uemitcebi/cocon:*) tag=${image#ghcr.io/uemitcebi/cocon:} ;;
*) fail "image must be ghcr.io/uemitcebi/cocon:<tag> (the bundle uses that name)" ;;
esac

log "build the CLI (not timed: engineers install a release binary)"
(cd "$root" && go build -o "$work/cocon" ./cmd/cocon)

cp -R "$root/deploy" "$work/deploy"
cat > "$work/deploy/compose/compose.test.yaml" <<'YAML'
services:
  caddy:
    ports: !override
      - "127.0.0.1:80:80"
      - "127.0.0.1:443:443"
      - "127.0.0.1:443:443/udp"
YAML
start=$(date +%s)
since() { echo $(( $(date +%s) - $1 )); }

# --- operator -----------------------------------------------------------------
log "operator: init.sh localhost"
"$work/deploy/compose/init.sh" localhost >/dev/null
sed -i.bak "s|^COCON_VERSION=.*|COCON_VERSION=$tag|" "$work/deploy/compose/.env"

log "operator: docker compose up -d --wait"
dc up -d --wait --quiet-pull
up=$(since "$start")

log "operator: admin bootstrap"
out=$(printf '%s\n' "$password" | dc run --rm -T api admin bootstrap --tenant acme --email owner@acme.example --password-stdin 2>/dev/null)
token=$(printf '%s\n' "$out" | grep -E '^cct_') || fail "no token in bootstrap output: $out"
pid=$(printf '%s\n' "$out" | sed -nE 's/^Project +default \(([^)]+)\)$/\1/p')
[ -n "$pid" ] || fail "no project in bootstrap output: $out"
operator=$(since "$start")

# Caddy's local CA signed the certificate for localhost; trust it explicitly.
for _ in $(seq 30); do dc cp caddy:/data/caddy/pki/authorities/local/root.crt "$work/ca.crt" >/dev/null 2>&1 && break; sleep 1; done
[ -s "$work/ca.crt" ] || fail "Caddy's local CA certificate did not appear"
api() { curl -fsS --cacert "$work/ca.crt" -H "Authorization: Bearer $token" -H 'Content-Type: application/json' "$@"; }

log "checks: HTTPS, login, MCP, nothing else published"
[ "$(curl -s --cacert "$work/ca.crt" -o /dev/null -w '%{http_code}' https://localhost/readyz)" = 200 ] || fail "readyz over HTTPS"
curl -fsS --cacert "$work/ca.crt" -o /dev/null https://localhost/v1/auth/login -H 'Content-Type: application/json' \
	-d "{\"tenant\":\"acme\",\"email\":\"owner@acme.example\",\"password\":\"$password\"}" || fail "login with the bootstrap password"
[ "$(curl -s --cacert "$work/ca.crt" -o /dev/null -w '%{http_code}' -X POST https://localhost/mcp)" = 401 ] || fail "MCP endpoint must ask for a token"
headers=$(curl -fsS --cacert "$work/ca.crt" -I https://localhost/ui/)
grep -qi '^strict-transport-security' <<<"$headers" || fail "HSTS header"
published=$(dc ps --format '{{.Service}} {{.Publishers}}' | grep -v '^caddy ' | grep -c 'PublishedPort:[1-9]' || true)
[ "$published" = 0 ] || fail "only Caddy may publish ports"

# --- engineer -----------------------------------------------------------------
log "engineer: cocon validate, test, deploy --publish"
eng_start=$(date +%s)
export COCON_URL=https://localhost COCON_TOKEN="$token" SSL_CERT_FILE="$work/ca.crt"
cp -R "$root/test/install/repo" "$work/repo"
"$work/cocon" validate "$work/repo"
"$work/cocon" test "$work/repo"
"$work/cocon" deploy "$work/repo" --publish -m "install test"
deployed=$(since "$eng_start")

log "engineer: run the published workflow"
wid=$(api "https://localhost/v1/projects/$pid/workflows" | jq -r '.items[] | select(.key == "smoke/gross") | .id')
[ -n "$wid" ] || fail "deployed workflow not found"
exec_id=$(api -X POST "https://localhost/v1/workflows/$wid/executions" -d '{"input":[{"net":100},{"net":50}]}' | jq -r .executionId)
status=
for _ in $(seq 60); do
	status=$(api "https://localhost/v1/executions/$exec_id" | jq -r .status)
	[ "$status" = running ] || break
	sleep 1
done
[ "$status" = succeeded ] || fail "execution $exec_id: $status"
engineer=$(since "$eng_start")

# --- backup and restore ----------------------------------------------------------
log "backup and restore"
res_start=$(date +%s)
dc exec -T backup sh /cocon/backup.sh once
# Backup names sort by time (cocon-<UTC timestamp>.dump).
dump=backups/$(find "$work/deploy/compose/backups" -name 'cocon-*.dump' -exec basename {} \; | sort | tail -1)
api -X POST "https://localhost/v1/workflows/$wid/executions" -d '{"input":[{"net":1}]}' >/dev/null # after the backup
sed "s|docker compose |docker compose -p $project |" "$work/deploy/compose/restore.sh" > "$work/deploy/compose/restore-test.sh"
(cd "$work/deploy/compose" && sh restore-test.sh "$dump")
dc up -d --wait
[ "$(api "https://localhost/v1/executions/$exec_id" | jq -r .status)" = succeeded ] || fail "execution missing after restore"
runs=$(api "https://localhost/v1/workflows/$wid/executions" | jq '.items | length')
[ "$runs" = 1 ] || fail "after restore: $runs executions, want 1 (the one before the backup)"
restored=$(since "$res_start")

# --- master key rotation ------------------------------------------------------------
log "operator: rotate-master-key.sh"
rot_start=$(date +%s)
cid=$(api -X POST "https://localhost/v1/projects/$pid/credentials" -d '{"name":"crm","type":"httpBearer","data":{"token":"before-rotation"}}' | jq -r .id)
[ -n "$cid" ] && [ "$cid" != null ] || fail "credential not created"
old_key=$(cat "$work/deploy/compose/secrets/master_key")
sed "s|docker compose |docker compose -p $project |" "$work/deploy/compose/rotate-master-key.sh" > "$work/deploy/compose/rotate-test.sh"
(cd "$work/deploy/compose" && sh rotate-test.sh)
[ "$(cat "$work/deploy/compose/secrets/master_key")" != "$old_key" ] || fail "master key unchanged"
[ ! -s "$work/deploy/compose/secrets/master_key_previous" ] || fail "previous key left configured"
# Updating a credential unwraps its tenant key: works only with the new key.
api -X PATCH "https://localhost/v1/credentials/$cid" -d '{"data":{"token":"after-rotation"}}' >/dev/null || fail "credential unusable after rotation"
dc run --rm -T api admin rotate-master-key >/dev/null || fail "a tenant key is still on the old master key"
rotated=$(since "$rot_start")

# --- report -----------------------------------------------------------------------
report=$(cat <<EOF
| Step | Seconds |
|---|---:|
| Operator: \`init.sh\` + \`docker compose up --wait\` (images pulled, cocon image preloaded) | $up |
| Operator: … + \`admin bootstrap\` (password, first project) | $operator |
| Engineer: \`cocon validate\`, \`test\`, \`deploy --publish\` | $deployed |
| Engineer: … + first run succeeded | $engineer |
| Backup, restore, everything healthy again | $restored |
| Master key rotation (two rolling restarts) | $rotated |
| **Total** | **$(since "$start")** |
EOF
)
printf '\n%s\n' "$report"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	{
		echo "### Install test ($(date -u +%Y-%m-%d), image $image)"
		echo
		echo "$report"
	} >> "$GITHUB_STEP_SUMMARY"
fi
echo "install test passed"
