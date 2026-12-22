---
title: Start here — operators
status: current
summary: Entry path for people who run cocon for a team — try the production bundle in one command, install it on a server, Kubernetes or a VM, then harden, back up, upgrade and monitor it.
related_code:
  - deploy/compose
  - deploy/helm/cocon
  - deploy/systemd
  - examples/agent-demo
---

# Start here: operators

You run cocon for a team: a server that engineers deploy workflows to and
that AI agents call, holding the team's credentials. This path takes you
from a trial on your laptop to a production install you can upgrade and
restore.

## 1. See it work (one command, about a minute)

```sh
git clone --depth 1 https://github.com/UemitCebi/cocon.git && cd cocon
examples/agent-demo/demo.sh --image ghcr.io/uemitcebi/cocon:0.4.0
```

It starts the production Compose bundle (Caddy with TLS, api, two workers,
scheduler, Postgres, backups), sets a credential, an approval policy and
an agent token, lets a scripted agent build and deploy a workflow, asks
you to approve it at `https://localhost/ui/`, then kills every worker
mid-run and shows the run finishing exactly once. Details:
[agent demo](../../examples/agent-demo/README.md).

To review a workflow built from repeated agent actions, try
`examples/agent-demo/crystallize.sh --image ghcr.io/uemitcebi/cocon:0.4.0`.
Compare the three recorded calls with the test results before approving.
Omit `--image` and its value to build from the checkout instead.

## 2. Install it

| Where | Guide | Proven in CI by |
|---|---|---|
| One server with Docker Compose (TLS, backups) | [Deployment: single server](deployment.md#single-server-docker-compose) | `install` job, from scratch with restore and key rotation |
| Kubernetes | [Deployment: Helm](deployment.md#kubernetes-helm) | `helm` job on kind: install, test, upgrade, key rotation |
| One VM with systemd | [Deployment: systemd](deployment.md#single-vm-systemd) | `systemd` job on Debian 12 |

Postgres is the only stateful dependency. Managed Postgres (RDS, Cloud
SQL, Aiven and others) works: no cocon role needs superuser or
`BYPASSRLS` ([ADR 0047](../decisions/0047-rls-role-policies.md)).

## 3. Run it in production

The [operations guide](operations.md) is the checklist: hardening, TLS
behind your own proxy, the master key and how to
[rotate it](deployment.md#rotating-the-master-key), tested backup and
restore, upgrades and migrations, scaling workers, and monitoring with the
shipped Grafana dashboard and Prometheus alerts (each with a runbook).
When something fails: [troubleshooting](troubleshooting.md).

## 4. Hand it to your team

- Engineers install the CLI and log in: [installing the CLI](install-cli.md),
  then [start here: engineers](start-engineers.md).
- Agents get scoped tokens, never credentials:
  [start here: agent builders](start-agent-builders.md).
- Every setting: [configuration](../reference/configuration.md) and
  [environment variables](../reference/environment.md).

## What you are trusting

- **Credentials** are encrypted per tenant (envelope encryption, AES-256-GCM)
  and only decrypted inside a node run; agents and API responses see names
  ([ADR 0018](../decisions/0018-credentials-and-outbound-http.md)).
- **Tenants** are isolated by Postgres row-level security
  ([ADR 0004](../decisions/0004-multi-tenancy-rls.md)).
- **Runs** are checkpointed per node; a dead worker's run is taken over at
  the next node ([ADR 0005](../decisions/0005-durable-execution-checkpoints.md)).
- **Security reports** go through [SECURITY.md](../../SECURITY.md).
