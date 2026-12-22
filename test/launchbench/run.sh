#!/usr/bin/env bash
# Run from the repository root. Never reuse an operator's bundle or volumes.
set -euo pipefail
suite=${1:-launch}
case "$suite" in
	launch) workers_list="1 2" ;;
	resilience|smoke) workers_list=1 ;;
	*) echo "usage: $0 [launch|resilience|smoke]" >&2; exit 2 ;;
esac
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

if [ "$suite" != launch ]; then
	cp test/launchbench/sink.py "$bundle/"
	touch "$bundle/hits" "$bundle/gate"
	export BENCH_GATE="$bundle/gate"
	export BENCH_HITS="$bundle/hits"
	cat >> "$bundle/bench.yaml" <<'YAML'
  sink:
    image: python:3.13-alpine
    command: ["python", "/sink.py"]
    read_only: true
    networks: [backend]
    volumes: ["./sink.py:/sink.py:ro", "./hits:/hits", "./gate:/gate:ro"]
  worker:
    restart: "no"
    environment:
      COCON_HTTP_ALLOWED_CIDRS: ${BENCH_SINK_CIDR:-}
      COCON_WORKER_LEASE: 30s
  scheduler:
    environment:
      COCON_SWEEP_INTERVAL: 10s
YAML
fi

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
output=dist/$suite-$(date -u +%Y%m%dT%H%M%SZ)-$$.json
echo "Results: $output"
for workers in $workers_list; do
	export COCON_WORKERS=$workers
	active=true
	if [ "$suite" != launch ]; then
		dc up -d sink
		sink_ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(dc ps -q sink)")
		export BENCH_SINK_CIDR="${sink_ip:?missing sink IP}/32"
	fi
	dc up -d --wait --wait-timeout 180 --quiet-pull
	echo "Bootstrapping disposable tenant"
	bootstrap=$(openssl rand -hex 24 | dc exec -T api /usr/local/bin/cocon admin bootstrap --tenant bench --email owner@bench.example --password-stdin)
	token=$(printf '%s\n' "$bootstrap" | grep '^cct_')
	pid=$(printf '%s\n' "$bootstrap" | sed -nE 's/^Project +default \(([^)]+)\)$/\1/p')
	[ -n "$pid" ] && [ -n "$token" ] || exit 1
	if [ "$suite" != launch ]; then
		other=$(dc exec -T api /usr/local/bin/cocon admin bootstrap --tenant noisy --email owner@noisy.example --no-password)
		BENCH_OTHER_TOKEN=$(printf '%s\n' "$other" | grep '^cct_')
		BENCH_OTHER_PROJECT=$(printf '%s\n' "$other" | sed -nE 's/^Project +default \(([^)]+)\)$/\1/p')
		BENCH_WORKER=$(dc ps -q worker)
		export BENCH_OTHER_TOKEN BENCH_OTHER_PROJECT BENCH_WORKER
		# Only fixture setup uses the database admin. All probes use tenant tokens.
		dc exec -T postgres psql -v ON_ERROR_STOP=1 -U postgres -d cocon -c "UPDATE tenants SET max_running_node_runs = 8 WHERE slug = 'noisy'"
	fi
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
		"$work/driver" "$suite" > "$work/rounds" || ok=false
	jq -s --argjson workers "$workers" --argjson slots "$COCON_WORKER_CONCURRENCY" \
		--argjson pg "$pg" --slurpfile images "$work/images" --argjson ok "$ok" \
		'{workers:$workers, slots_per_worker:$slots, postgres:$pg, images:$images[0], ok:$ok, workloads:.}' \
		"$work/rounds" >> "$work/stacks"
	jq -s --arg suite "$suite" --arg commit "$commit" --argjson dirty "$dirty" --arg host "$(uname -sm)" --arg cpu "$cpu" \
		--arg go "$(go version)" --arg compose "$(docker compose version --short)" \
		--arg docker "$(docker info --format '{{.ServerVersion}}')" \
		--argjson cpus "$(docker info --format '{{.NCPU}}')" --argjson memory "$(docker info --format '{{.MemTotal}}')" \
		'{suite:$suite, commit:$commit, dirty:$dirty, host:$host, cpu:$cpu, go:$go, compose:$compose, docker:$docker,
		  docker_cpus:$cpus, docker_memory_bytes:$memory, stacks:.}' "$work/stacks" > "$output"
	$ok || exit 1
	dc down -v
	active=false
done

summary=${output%.json}.md
jq -er -f test/launchbench/summary.jq "$output" > "$summary"
cat "$summary"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	cat "$summary" >> "$GITHUB_STEP_SUMMARY"
fi
