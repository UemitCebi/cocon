#!/usr/bin/env bash
# Starts a throwaway cocon server for the GitHub Action test
# (.github/workflows/github-action.yml): Postgres 18 in a container with
# cocon's roles, `cocon migrate up`, `cocon serve` in the background,
# `admin bootstrap` with project "data", and the credential "warehouse"
# that examples/github-sync references. Prints COCON_URL, COCON_TOKEN and
# COCON_BIN as KEY=value lines (append them to $GITHUB_ENV in CI).
#
#   test/action/start-server.sh <work-dir>      # stop: test/action/start-server.sh <work-dir> stop
#
# Needs Docker, Go, curl and jq. Ports: ACTION_TEST_PG_PORT (15433),
# ACTION_TEST_PORT (18090).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
work=${1:?usage: start-server.sh <work-dir> [stop]}
pg_port=${ACTION_TEST_PG_PORT:-15433}
port=${ACTION_TEST_PORT:-18090}
container=cocon-action-test-pg

if [ "${2:-}" = stop ]; then
  [ -f "$work/serve.pid" ] && kill "$(cat "$work/serve.pid")" 2>/dev/null || true
  docker rm -f "$container" >/dev/null 2>&1 || true
  exit 0
fi

mkdir -p "$work"
chmod a+rx "$root/deploy/postgres/init" "$root/deploy/postgres/init/01-roles.sh" 2>/dev/null || true
log() { echo "--- $*" >&2; }

log "build cocon"
(cd "$root" && go build -o "$work/cocon" ./cmd/cocon)

log "postgres on :$pg_port"
docker rm -f "$container" >/dev/null 2>&1 || true
docker run -d --name "$container" -p "127.0.0.1:$pg_port:5432" \
  -e POSTGRES_DB=cocon -e POSTGRES_USER=cocon -e POSTGRES_PASSWORD=cocon \
  -v "$root/deploy/postgres/init:/docker-entrypoint-initdb.d:ro" \
  -v "$root/deploy/postgres/roles.psql:/cocon/roles.psql:ro" \
  postgres:18-alpine >/dev/null
# The init script runs on a temporary server first; wait for the real one.
for _ in $(seq 60); do
  docker exec "$container" pg_isready -U cocon -d cocon -h 127.0.0.1 >/dev/null 2>&1 &&
    [ "$(docker exec "$container" psql -U cocon -d cocon -h 127.0.0.1 -tAc "select 1 from pg_roles where rolname = 'cocon_app'" 2>/dev/null)" = 1 ] && break
  sleep 1
done

export COCON_DATABASE_URL="postgres://cocon_app:cocon_app@127.0.0.1:$pg_port/cocon?sslmode=disable"
export COCON_MIGRATION_DATABASE_URL="postgres://cocon_owner:cocon_owner@127.0.0.1:$pg_port/cocon?sslmode=disable"
export COCON_MASTER_KEY=ZGV2LW9ubHktbWFzdGVyLWtleS1kby1ub3QtdXNlISE=   # public development key
export COCON_HTTP_ADDR="127.0.0.1:$port" COCON_PUBLIC_URL="http://127.0.0.1:$port" COCON_METRICS_ADDR=off COCON_LOG_FORMAT=text

log "migrate and serve on :$port"
"$work/cocon" migrate up >&2
nohup "$work/cocon" serve --role=all >"$work/serve.log" 2>&1 &
echo $! >"$work/serve.pid"
for _ in $(seq 60); do curl -fs -o /dev/null "http://127.0.0.1:$port/readyz" && break; sleep 0.5; done
curl -fs -o /dev/null "http://127.0.0.1:$port/readyz" || { cat "$work/serve.log" >&2; exit 1; }

log "bootstrap and credential"
out=$(echo "ci-password-not-secret" | "$work/cocon" admin bootstrap --tenant ci --email ci@example.com --project data --password-stdin)
token=$(printf '%s\n' "$out" | grep -E '^cct_')
pid=$(curl -fsS -H "Authorization: Bearer $token" "http://127.0.0.1:$port/v1/projects" | jq -r '.items[] | select(.name == "data") | .id')
curl -fsS -o /dev/null -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
  "http://127.0.0.1:$port/v1/projects/$pid/credentials" \
  -d '{"name":"warehouse","type":"postgres","data":{"host":"127.0.0.1","port":5432,"database":"warehouse","user":"ci","password":"ci","sslmode":"disable"}}'

echo "COCON_URL=http://127.0.0.1:$port"
echo "COCON_TOKEN=$token"
echo "COCON_BIN=$work/cocon"
