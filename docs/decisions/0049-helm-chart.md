---
title: 0049 Helm chart shape
status: current
summary: The Helm chart runs api/worker/scheduler against an external Postgres (no bundled database), migrates in a pre-install/pre-upgrade hook Job with the owner URL, keeps secrets in one Secret (user-provided or a kept hook resource), and stores binary data in S3 or a ReadWriteMany volume.
related_code:
  - deploy/helm/cocon
  - test/helm
  - .github/workflows/helm.yml
---

# 0049. Helm chart shape

- **Status:** accepted
- **Date:** 2026-12-20

## Context

Milestone 2 of the launch plan needs a Kubernetes install next to the
Compose bundle. Teams that run Kubernetes expect a chart that works with
their managed Postgres, survives `helm upgrade`, and passes a security
review. ADR 0047 made managed Postgres possible (no `BYPASSRLS`); the
binary's roles (`serve --role=api|worker|scheduler`) already split the
processes.

## Decision

- **External Postgres only.** The chart has no Postgres subchart. Operators
  point it at a managed service or an operator (CloudNativePG) where an
  admin ran `deploy/postgres/roles.psql`. A bundled single-pod database
  would be the least reliable part of the install and invite data loss.
- **Migrations in a hook Job** (`pre-install,pre-upgrade`, weight −5), not
  in init containers: goose takes no lock, so several pods migrating at
  once is unsafe, and only the Job sees the `cocon_owner` URL.
- **One Secret** with `database-url`, `migration-database-url`,
  `master-key`, optional `master-key-previous` (ADR 0048) and
  `s3-secret-access-key`. Production names its own (`existingSecret`).
  Otherwise the chart renders it as a hook resource (weight −10) so the
  migration Job can read it; Helm does not delete hook resources on
  uninstall, which keeps the master key. Pods restart on a changed
  chart-managed Secret (checksum annotation).
- **Binary data in S3** (ADR 0038) **or a ReadWriteMany claim**; pods share
  no disk, so the Compose bundle's local directory has no equivalent.
- **Secure by default:** uid 65532, read-only root, no capabilities,
  `RuntimeDefault` seccomp, no service account token. NetworkPolicy,
  ServiceMonitor and PrometheusRule (the alerts of `deploy/monitoring`,
  copied into the chart's `files/` because Helm cannot read outside the
  chart; CI compares the copies) are opt-in: they depend on the cluster's
  CNI and the Prometheus Operator.
- **Tested on kind in CI** (`test/helm/helm-test.sh`): install, `helm
  test`, bootstrap, deploy and run a workflow, upgrade, rotate the master
  key; plus `helm lint`, `ct lint` and kubeconform.

## Consequences

- No one-command "try it" on Kubernetes without a database; the Compose
  bundle remains the quickest start.
- GitOps tools run hooks differently (Argo CD maps them to PreSync, which
  works); tools that ignore hooks must run `cocon migrate up` themselves
  (`migrations.enabled: false`) and provide `existingSecret`.
- The chart is not published to a chart repository yet; installing from
  the Git checkout until releases exist (publishing to an OCI registry is
  a maintainer decision, like the image push).

## Alternatives considered

- **A Postgres subchart** — convenient for a demo, a poor production
  default (single pod, backups left to the operator).
- **Migrations on api start with an advisory lock** — gives every api pod
  the owner credentials.
- **Kustomize base instead of Helm** — fewer users, and values documentation
  is what operators read first.
