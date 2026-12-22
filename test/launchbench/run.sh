#!/usr/bin/env bash
# Run from the repository root. Never reuse an operator's bundle or volumes.
set -euo pipefail
work=$(mktemp -d)
bundle=$work/deploy/compose
project=cocon-bench-$(basename "$work" | tr -cd '[:alnum:]' | tr '[:upper:]' '[:lower:]')
image=ghcr.io/uemitcebi/cocon:$project
dc() {
	docker compose -p "$project" --env-file "$bundle/.env" -f "$bundle/compose.yaml" -f "$bundle/bench.yaml" "$@"
}
active=false
cleanup() {
	status=$?
	trap - EXIT
	if $active; then dc down -v || status=1; fi
	docker image rm "$image" >/dev/null 2>&1 || true
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT
# Task may load the development .env. Use only init.sh's generated secrets.
unset POSTGRES_PASSWORD COCON_OWNER_PASSWORD COCON_APP_PASSWORD COCON_DOMAIN COCON_HTTP_ALLOWED_CIDRS COCON_LOG_LEVEL COCON_BACKUP_INTERVAL_HOURS COCON_BACKUP_KEEP_DAYS
export COCON_VERSION="$project" COCON_WORKER_CONCURRENCY=16
mkdir -p "$bundle" dist
cp -R deploy/postgres "$work/deploy/"
cp deploy/compose/{compose.yaml,Caddyfile,init.sh,backup.sh,.env.example} "$bundle/"
"$bundle/init.sh" localhost >/dev/null
cat > "$bundle/bench.yaml" <<'YAML'
services:
  caddy:
    ports: !override
      - "127.0.0.1::443"
YAML

case $(uname -s) in
	Darwin) cpu=$(sysctl -n machdep.cpu.brand_string) ;;
	Linux) cpu=$(sed -n 's/^model name[[:space:]]*: //p' /proc/cpuinfo | sed -n '1p') ;;
	*) cpu=unknown ;;
esac
commit=$(git rev-parse HEAD)
dirty=false
if [ -n "$(git status --porcelain)" ]; then dirty=true; fi
go build -o "$work/driver" ./test/launchbench
docker build -q -t "$image" --build-arg VERSION=bench --build-arg COMMIT="$commit" .
output=dist/launch-$(date -u +%Y%m%dT%H%M%SZ)-$$.json
echo "Results: $output"
for workers in 1 2; do
	export COCON_WORKERS=$workers
	active=true
	dc up -d --wait --wait-timeout 180 --quiet-pull
	echo "Bootstrapping disposable tenant"
	bootstrap=$(openssl rand -hex 24 | dc exec -T api /usr/local/bin/cocon admin bootstrap --tenant bench --email owner@bench.example --password-stdin)
	token=$(printf '%s\n' "$bootstrap" | grep '^cct_')
	pid=$(printf '%s\n' "$bootstrap" | sed -nE 's/^Project +default \(([^)]+)\)$/\1/p')
	[ -n "$pid" ] && [ -n "$token" ] || exit 1
	for _ in {1..30}; do
		if dc cp caddy:/data/caddy/pki/authorities/local/root.crt "$work/ca-$workers.crt" >/dev/null 2>&1; then break; fi
		sleep 1
	done
	[ -s "$work/ca-$workers.crt" ] || { echo "Missing Caddy CA" >&2; exit 1; }
	port=$(dc port caddy 443 | cut -d: -f2)
	dc images --format json | jq '[.[] | {Repository,Tag,ID}] | unique' > "$work/images"
	pg=$(dc exec -T postgres psql -U postgres -d cocon -Atc "select json_object_agg(name, current_setting(name)) from pg_settings where name in ('server_version','shared_buffers','max_connections','fsync','synchronous_commit','work_mem')")
	echo "Benchmarking $workers worker(s)"
	ok=true
	BENCH_CA="$work/ca-$workers.crt" BENCH_PORT="$port" BENCH_PROJECT="$pid" BENCH_TOKEN="$token" \
		"$work/driver" > "$work/rounds" || ok=false
	jq -s --argjson workers "$workers" --argjson slots "$COCON_WORKER_CONCURRENCY" \
		--argjson pg "$pg" --slurpfile images "$work/images" --argjson ok "$ok" \
		'{workers:$workers, slots_per_worker:$slots, postgres:$pg, images:$images[0], ok:$ok, workloads:.}' \
		"$work/rounds" >> "$work/stacks"
	jq -s --arg commit "$commit" --argjson dirty "$dirty" --arg host "$(uname -sm)" --arg cpu "$cpu" \
		--arg go "$(go version)" --arg compose "$(docker compose version --short)" \
		--arg docker "$(docker info --format '{{.ServerVersion}}')" \
		--argjson cpus "$(docker info --format '{{.NCPU}}')" --argjson memory "$(docker info --format '{{.MemTotal}}')" \
		'{commit:$commit, dirty:$dirty, host:$host, cpu:$cpu, go:$go, compose:$compose, docker:$docker,
		  docker_cpus:$cpus, docker_memory_bytes:$memory, stacks:.}' "$work/stacks" > "$output"
	$ok || exit 1
	dc down -v
	active=false
done
