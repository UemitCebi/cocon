#!/usr/bin/env bash
# systemd test (docs/guides/testing.md): installs deploy/systemd on a Debian 12
# machine (a container with systemd as PID 1) next to a Postgres prepared with
# deploy/postgres/roles.psql, as the deployment guide describes; checks that
# cocon-migrate runs before cocon, that the API answers, bootstraps, deploys
# and runs a workflow with the CLI, restarts (migrations again), rotates the
# master key as the README describes, and prints
# the unit's systemd-analyze security score.
#
#   test/systemd/systemd-test.sh        (needs Docker; uses host port 18081)
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
name=cocon-systemd-test
net=$name
password=systemd-test-password-1

log() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
since() { echo $(( $(date +%s) - $1 )); }
vm() { docker exec -i "$name" "$@"; }

work=$(mktemp -d)
cleanup() {
	status=$?
	if [ $status -ne 0 ]; then
		echo "--- diagnostics" >&2
		vm systemctl --no-pager status cocon-migrate cocon >&2 || true
		vm journalctl --no-pager -n 60 -u cocon-migrate -u cocon >&2 || true
	fi
	docker rm -f "$name" "$name-pg" >/dev/null 2>&1 || true
	docker network rm "$net" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT
cleanup_old() { docker rm -f "$name" "$name-pg" >/dev/null 2>&1 || true; docker network rm "$net" >/dev/null 2>&1 || true; }
cleanup_old

log "build: Linux binary, CLI, machine image (not timed)"
arch=$(docker version -f '{{.Server.Arch}}')
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$work/cocon-linux" ./cmd/cocon)
(cd "$root" && go build -o "$work/cocon" ./cmd/cocon)
docker build -q -t "$name" "$root/test/systemd" >/dev/null

log "Postgres with cocon's roles, and the machine (not timed)"
docker network create "$net" >/dev/null
docker run -d --name "$name-pg" --network "$net" --network-alias postgres \
	-e POSTGRES_DB=cocon -e POSTGRES_USER=postgres -e POSTGRES_PASSWORD=postgres \
	-e COCON_OWNER_PASSWORD=owner-pw -e COCON_APP_PASSWORD=app-pw \
	-v "$root/deploy/postgres/init:/docker-entrypoint-initdb.d:ro" \
	-v "$root/deploy/postgres/roles.psql:/cocon/roles.psql:ro" postgres:18-alpine >/dev/null
docker run -d --name "$name" --network "$net" --privileged --cgroupns=host \
	-v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock \
	-p 127.0.0.1:18081:8080 "$name" >/dev/null
for _ in $(seq 60); do docker exec "$name-pg" pg_isready -U postgres -d cocon >/dev/null 2>&1 && break; sleep 1; done
for _ in $(seq 60); do s=$(vm systemctl is-system-running 2>/dev/null || true); [ "$s" = running ] || [ "$s" = degraded ] && break; sleep 1; done

start=$(date +%s)
log "install as in deploy/systemd/README.md"
docker cp "$work/cocon-linux" "$name:/usr/local/bin/cocon"
docker cp "$root/deploy/systemd/cocon.service" "$name:/etc/systemd/system/"
docker cp "$root/deploy/systemd/cocon-migrate.service" "$name:/etc/systemd/system/"
vm sh -euc '
	useradd --system --home-dir /var/lib/cocon --shell /usr/sbin/nologin cocon
	install -d -m 750 -g cocon /etc/cocon
	umask 077
	head -c 32 /dev/urandom | base64 > /etc/cocon/master_key
	: > /etc/cocon/master_key_previous
	chgrp cocon /etc/cocon/master_key /etc/cocon/master_key_previous
	chmod 640 /etc/cocon/master_key /etc/cocon/master_key_previous
	cat > /etc/cocon/cocon.env <<EOT
COCON_DATABASE_URL=postgres://cocon_app:app-pw@postgres:5432/cocon?sslmode=disable
COCON_PUBLIC_URL=http://localhost:18081
COCON_HTTP_ADDR=0.0.0.0:8080
EOT
	cat > /etc/cocon/migrate.env <<EOT
COCON_DATABASE_URL=postgres://cocon_app:app-pw@postgres:5432/cocon?sslmode=disable
COCON_MIGRATION_DATABASE_URL=postgres://cocon_owner:owner-pw@postgres:5432/cocon?sslmode=disable
EOT
	systemd-analyze verify /etc/systemd/system/cocon.service /etc/systemd/system/cocon-migrate.service
	systemctl daemon-reload
	systemctl enable --now cocon
'
for _ in $(seq 60); do curl -fs -o /dev/null http://localhost:18081/readyz && break; sleep 1; done
curl -fs -o /dev/null http://localhost:18081/readyz || fail "API not ready"
[ "$(vm systemctl show -p Result --value cocon-migrate)" = success ] || fail "migrations did not run"
started=$(since "$start")

log "bootstrap, deploy, run"
out=$(printf '%s\n' "$password" | vm sh -c 'set -a; . /etc/cocon/cocon.env; exec cocon admin bootstrap --tenant acme --email owner@acme.example --password-stdin')
token=$(printf '%s\n' "$out" | grep -E '^cct_') || fail "no token: $out"
pid=$(printf '%s\n' "$out" | sed -nE 's/^Project +default \(([^)]+)\)$/\1/p')
api() { curl -fsS -H "Authorization: Bearer $token" -H 'Content-Type: application/json' "$@"; }
export COCON_URL=http://localhost:18081 COCON_TOKEN="$token"
cp -R "$root/test/install/repo" "$work/repo"
"$work/cocon" deploy "$work/repo" --publish -m "systemd test" >/dev/null
wid=$(api "$COCON_URL/v1/projects/$pid/workflows" | jq -r '.items[] | select(.key == "smoke/gross") | .id')
run() {
	local id status=
	id=$(api -X POST "$COCON_URL/v1/workflows/$wid/executions" -d '{"input":[{"net":100}]}' | jq -r .executionId)
	for _ in $(seq 60); do
		status=$(api "$COCON_URL/v1/executions/$id" | jq -r .status)
		[ "$status" = running ] || break
		sleep 1
	done
	[ "$status" = succeeded ] || fail "execution $id: $status"
}
run
# A credential proves the service can read the master key.
cid=$(api -X POST "$COCON_URL/v1/projects/$pid/credentials" -d '{"name":"crm","type":"httpBearer","data":{"token":"t"}}' | jq -r .id) || fail "credential (master key)"
ran=$(since "$start")

log "restart (migrations run again) and a run"
before=$(vm systemctl show -p ExecMainExitTimestampMonotonic --value cocon-migrate)
vm systemctl restart cocon
for _ in $(seq 60); do curl -fs -o /dev/null http://localhost:18081/readyz && break; sleep 1; done
[ "$(vm systemctl show -p ExecMainExitTimestampMonotonic --value cocon-migrate)" != "$before" ] || fail "restart did not migrate"
run

log "master key rotation as in deploy/systemd/README.md"
vm sh -euc '
	cd /etc/cocon && install -m 600 master_key "master_key.$(date -u +%Y%m%dT%H%M%SZ).old"
	cat master_key > master_key_previous && head -c 32 /dev/urandom | base64 > master_key
	systemctl restart cocon
	set -a; . /etc/cocon/cocon.env
	COCON_MASTER_KEY_FILE=/etc/cocon/master_key COCON_MASTER_KEY_PREVIOUS_FILE=/etc/cocon/master_key_previous cocon admin rotate-master-key
	: > /etc/cocon/master_key_previous && systemctl restart cocon
'
for _ in $(seq 60); do curl -fs -o /dev/null http://localhost:18081/readyz && break; sleep 1; done
api -X PATCH "$COCON_URL/v1/credentials/$cid" -d '{"data":{"token":"after"}}' >/dev/null || fail "credential unusable after rotation"

score=$(vm systemd-analyze security cocon.service --no-pager | tail -1)
[ "$(vm sh -c 'stat -c %U /proc/$(systemctl show -p MainPID --value cocon)')" = cocon ] || fail "cocon does not run as the cocon user"

report=$(cat <<EOT
| Step | Seconds |
|---|---:|
| Install units and config, \`systemctl enable --now cocon\` until ready (migrations first) | $started |
| … + bootstrap, \`cocon deploy\`, first run succeeded | $ran |
| **Total** | **$(since "$start")** |

systemd-analyze security: $score
EOT
)
printf '\n%s\n' "$report"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	{ echo "### systemd test ($(date -u +%Y-%m-%d), Debian 12)"; echo; echo "$report"; } >> "$GITHUB_STEP_SUMMARY"
fi
echo "systemd test passed"
