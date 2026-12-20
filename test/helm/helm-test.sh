#!/usr/bin/env bash
# Helm test (docs/guides/testing.md): installs deploy/helm/cocon on a fresh
# kind cluster against an in-cluster Postgres prepared with
# deploy/postgres/roles.psql, then bootstraps, deploys and runs a workflow
# with the CLI, upgrades the release, and rotates the master key through the
# chart's values (ADR 0048). Prints timings (and writes them to the GitHub job
# summary).
#
#   test/helm/helm-test.sh [image]
#
#   image  defaults to building ghcr.io/uemitcebi/cocon:helm-test from this
#          checkout. Needs Docker, kind, kubectl and helm.
#
# It uses its own kubeconfig and never touches your current kube context.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
image=${1:-}
cluster=cocon-helm-test
ns=cocon
password=helm-test-password-1
old_key=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
new_key=BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBA=

log() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
since() { echo $(( $(date +%s) - $1 )); }

work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig
pf=
stop_pf() { if [ -n "$pf" ]; then kill "$pf" 2>/dev/null || true; wait "$pf" 2>/dev/null || true; pf=; fi; return 0; }
forward() {
	stop_pf
	kubectl -n "$ns" port-forward svc/cocon 18080:80 >/dev/null 2>&1 &
	pf=$!
	for _ in $(seq 30); do curl -fs -o /dev/null http://localhost:18080/readyz && return 0; sleep 1; done
	fail "port-forward to the API"
}
cleanup() {
	status=$?
	stop_pf
	if [ $status -ne 0 ]; then
		echo "--- diagnostics" >&2
		kubectl -n "$ns" get pods,jobs >&2 || true
		kubectl -n "$ns" get events --sort-by=.lastTimestamp >&2 || true
		kubectl -n "$ns" logs -l app.kubernetes.io/name=cocon --all-containers --tail=50 --prefix >&2 || true
	fi
	kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT

if [ -z "$image" ]; then
	log "build image (not timed)"
	image=ghcr.io/uemitcebi/cocon:helm-test
	docker build -q -t "$image" --build-arg VERSION=helm-test "$root" >/dev/null
fi
(cd "$root" && go build -o "$work/cocon" ./cmd/cocon)

log "kind cluster (not timed)"
kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
kind create cluster --name "$cluster" --kubeconfig "$KUBECONFIG" --wait 120s >/dev/null
kind load docker-image "$image" --name "$cluster" >/dev/null

log "external Postgres with cocon's roles (not timed)"
kubectl create namespace "$ns" >/dev/null
kubectl -n "$ns" create configmap pg-init --from-file="$root/deploy/postgres/init/01-roles.sh" --from-file="$root/deploy/postgres/roles.psql" >/dev/null
kubectl -n "$ns" apply -f "$root/test/helm/postgres.yaml" >/dev/null
kubectl -n "$ns" rollout status deploy/postgres --timeout=180s >/dev/null

chart=$root/deploy/helm/cocon
values=(-f "$chart/ci/default-values.yaml" --set image.repository="${image%:*}" --set image.tag="${image##*:}" --set image.pullPolicy=Never)

start=$(date +%s)
log "helm install --wait"
helm install cocon "$chart" -n "$ns" "${values[@]}" --wait --timeout 5m >/dev/null
helm test cocon -n "$ns" >/dev/null || fail "helm test"
installed=$(since "$start")

log "admin bootstrap"
out=$(printf '%s\n' "$password" | kubectl -n "$ns" exec -i deploy/cocon-api -- cocon admin bootstrap --tenant acme --email owner@acme.example --password-stdin)
token=$(printf '%s\n' "$out" | grep -E '^cct_') || fail "no token in bootstrap output: $out"
pid=$(printf '%s\n' "$out" | sed -nE 's/^Project +default \(([^)]+)\)$/\1/p')
[ -n "$pid" ] || fail "no project in bootstrap output: $out"

forward
api() { curl -fsS -H "Authorization: Bearer $token" -H 'Content-Type: application/json' "$@"; }

log "cocon deploy --publish and a run"
export COCON_URL=http://localhost:18080 COCON_TOKEN="$token"
cp -R "$root/test/install/repo" "$work/repo"
"$work/cocon" deploy "$work/repo" --publish -m "helm test" >/dev/null
wid=$(api "$COCON_URL/v1/projects/$pid/workflows" | jq -r '.items[] | select(.key == "smoke/gross") | .id')
[ -n "$wid" ] || fail "deployed workflow not found"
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
ran=$(since "$start")

log "helm upgrade (migration hook again, 3 workers)"
up_start=$(date +%s)
helm upgrade cocon "$chart" -n "$ns" "${values[@]}" --set worker.replicas=3 --wait --timeout 5m >/dev/null
[ "$(kubectl -n "$ns" get deploy cocon-worker -o jsonpath='{.status.readyReplicas}')" = 3 ] || fail "3 workers after upgrade"
run
upgraded=$(since "$up_start")

log "master key rotation through the chart's values"
rot_start=$(date +%s)
cid=$(api -X POST "$COCON_URL/v1/projects/$pid/credentials" -d '{"name":"crm","type":"httpBearer","data":{"token":"t"}}' | jq -r .id)
helm upgrade cocon "$chart" -n "$ns" "${values[@]}" --set secrets.masterKey="$new_key" --set secrets.masterKeyPrevious="$old_key" --wait --timeout 5m >/dev/null
kubectl -n "$ns" exec deploy/cocon-api -- cocon admin rotate-master-key
helm upgrade cocon "$chart" -n "$ns" "${values[@]}" --set secrets.masterKey="$new_key" --wait --timeout 5m >/dev/null
forward # the old API pods are gone
api -X PATCH "$COCON_URL/v1/credentials/$cid" -d '{"data":{"token":"after"}}' >/dev/null || fail "credential unusable after rotation"
kubectl -n "$ns" exec deploy/cocon-api -- cocon admin rotate-master-key >/dev/null || fail "a tenant key is still on the old master key"
rotated=$(since "$rot_start")

report=$(cat <<EOT
| Step | Seconds |
|---|---:|
| \`helm install --wait\` + \`helm test\` (kind, image preloaded) | $installed |
| … + bootstrap, \`cocon deploy\`, first run succeeded | $ran |
| \`helm upgrade\` (migration hook, scale workers) + a run | $upgraded |
| Master key rotation (two \`helm upgrade\`s) | $rotated |
| **Total** | **$(since "$start")** |
EOT
)
printf '\n%s\n' "$report"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	{ echo "### Helm test ($(date -u +%Y-%m-%d), image $image)"; echo; echo "$report"; } >> "$GITHUB_STEP_SUMMARY"
fi
echo "helm test passed"
