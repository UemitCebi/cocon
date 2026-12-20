# cocon Helm chart

Runs cocon's `api`, `worker` and `scheduler` on Kubernetes against an
external Postgres 16+ (managed or CloudNativePG). Migrations run in a
pre-install/pre-upgrade Job. Full guide:
[docs/guides/deployment.md](../../../docs/guides/deployment.md#kubernetes-helm);
design: [ADR 0049](../../../docs/decisions/0049-helm-chart.md).

```bash
# once, as a Postgres admin with CREATEROLE
psql "$ADMIN_DATABASE_URL" -v ON_ERROR_STOP=1 \
  -v owner_password="$COCON_OWNER_PASSWORD" -v app_password="$COCON_APP_PASSWORD" \
  -f deploy/postgres/roles.psql

kubectl -n cocon create secret generic cocon-secrets \
  --from-literal=database-url="postgres://cocon_app:…@db:5432/cocon?sslmode=require" \
  --from-literal=migration-database-url="postgres://cocon_owner:…@db:5432/cocon?sslmode=require" \
  --from-literal=master-key="$(openssl rand -base64 32)"

helm install cocon deploy/helm/cocon -n cocon \
  --set publicURL=https://cocon.example.com --set secrets.existingSecret=cocon-secrets
```

| Value | Default | Purpose |
|---|---|---|
| `publicURL` | — (required) | URL users and agents reach the API at. |
| `secrets.existingSecret` | — | Secret with `database-url`, `migration-database-url`, `master-key` (and optionally `master-key-previous`, `s3-secret-access-key`). Without it, set `secrets.*` and the chart creates one (kept on uninstall). |
| `image.tag` / `image.digest` | appVersion | Pin in production; verify with cosign. |
| `blobs.s3.*` / `blobs.existingClaim` | off | Binary data: S3(-compatible) or a ReadWriteMany volume. |
| `api.replicas`, `worker.replicas`, `scheduler.replicas` | 2, 2, 1 | Process counts; any number of schedulers is safe. |
| `worker.concurrency` | 16 | Node runs per worker. |
| `worker.autoscaling.*` | off | CPU-based HPA. |
| `migrations.enabled` | true | Hook Job running `cocon migrate up`. |
| `ingress.*` | off | Ingress for the API. |
| `networkPolicy.enabled` | false | Ingress limits: API port open, metrics only from the monitoring namespace. |
| `metrics.serviceMonitor.enabled` | false | Prometheus Operator ServiceMonitor. |
| `metrics.prometheusRule.enabled` | false | PrometheusRule with cocon's alerts ([`deploy/monitoring`](../../monitoring/cocon-rules.yaml)); dashboard in `deploy/monitoring/grafana`. |
| `extraEnv` | [] | Any [environment variable](../../../docs/reference/environment.md). |

Every value is documented in [`values.yaml`](values.yaml). Tested on kind in
CI by `test/helm/helm-test.sh` (install, `helm test`, bootstrap, a workflow
run, upgrade, master key rotation).
