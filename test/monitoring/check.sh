#!/usr/bin/env bash
# Checks the monitoring files in deploy/monitoring (docs/guides/testing.md):
#   - promtool: the alert rules are valid and pass test/monitoring/cocon-rules.test.yaml
#   - every PromQL expression of the Grafana dashboard parses
#   - Grafana loads the dashboard (provisioned into a throwaway container)
#   - the Helm chart's copy of the rules is identical
#
#   test/monitoring/check.sh      (needs Docker and jq; uses host port 13000)
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
prom=prom/prometheus:v3.5.0
grafana=grafana/grafana:12.1.0
dash=$root/deploy/monitoring/grafana/cocon.json
work=$(mktemp -d)
trap 'docker rm -f cocon-grafana-check >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
promtool() { docker run --rm -v "$root:/w" -v "$work:/work" -w /w --entrypoint promtool "$prom" "$@"; }

echo "== rules"
promtool check rules deploy/monitoring/cocon-rules.yaml
(cd "$root/test/monitoring" && docker run --rm -v "$root:/w" -w /w/test/monitoring --entrypoint promtool "$prom" test rules cocon-rules.test.yaml)
cmp "$root/deploy/monitoring/cocon-rules.yaml" "$root/deploy/helm/cocon/files/cocon-rules.yaml" \
	|| { echo "deploy/helm/cocon/files/cocon-rules.yaml differs from deploy/monitoring/cocon-rules.yaml: copy it" >&2; exit 1; }

echo "== dashboard queries"
# Grafana variables replaced by values PromQL accepts; each query becomes a
# recording rule so promtool parses it.
jq -r '[.panels[] | .targets[]? | .expr] | to_entries[] | "      - record: q\(.key)\n        expr: \(.value | @json)"' "$dash" \
	| sed -e 's/\$__rate_interval/5m/g' -e 's/\$job/.*/g' > "$work/body"
{ echo "groups:"; echo "  - name: dashboard"; echo "    rules:"; cat "$work/body"; } > "$work/dashboard-rules.yaml"
# The tools run as unprivileged users inside their containers.
chmod -R a+rX "$work"
promtool check rules /work/dashboard-rules.yaml

echo "== Grafana loads the dashboard"
mkdir -p "$work/prov/dashboards" "$work/prov/datasources" "$work/dashboards"
cp "$dash" "$work/dashboards/"
cat > "$work/prov/dashboards/cocon.yaml" <<YAML
apiVersion: 1
providers: [{name: cocon, type: file, options: {path: /var/lib/grafana/dashboards}}]
YAML
cat > "$work/prov/datasources/prom.yaml" <<YAML
apiVersion: 1
datasources: [{name: Prometheus, type: prometheus, url: http://localhost:9090, isDefault: true}]
YAML
chmod -R a+rX "$work"
docker run -d --name cocon-grafana-check -p 127.0.0.1:13000:3000 \
	-v "$work/prov:/etc/grafana/provisioning:ro" -v "$work/dashboards:/var/lib/grafana/dashboards:ro" "$grafana" >/dev/null
for _ in $(seq 60); do curl -fs -o /dev/null http://localhost:13000/api/health && break; sleep 1; done
got=
for _ in $(seq 30); do
	got=$(curl -fs -u admin:admin http://localhost:13000/api/dashboards/uid/cocon-overview | jq -r '.dashboard.panels | length' 2>/dev/null || true)
	[ -n "$got" ] && break
	sleep 1
done
want=$(jq '.panels | length' "$dash")
[ "$got" = "$want" ] || { echo "Grafana loaded ${got:-no} panels, want $want" >&2; docker logs cocon-grafana-check 2>&1 | grep -i 'dashboard\|error' | tail -20 >&2; exit 1; }
echo "Grafana loaded the dashboard ($got panels)"
echo "monitoring check passed"
