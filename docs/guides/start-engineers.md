---
title: Start here — engineers
status: current
summary: Entry path for engineers who write workflows — install the CLI, log in, keep workflows as code in a repository with test fixtures, deploy from CI, and write your own nodes.
related_code:
  - internal/cli
  - action.yml
  - pkg/sdk
---

# Start here: engineers

You automate glue work (syncing data between systems, ingestion,
connecting your own systems) and want it in a repository, tested and
reviewed, not clicked together. This path assumes someone runs a cocon
server ([operators](start-operators.md)); for a local one, `task up` in a
checkout ([development guide](development.md)).

## 1. Install the CLI and log in

```sh
brew install uemitcebi/tap/cocon     # or: curl -fsSL https://raw.githubusercontent.com/UemitCebi/cocon/main/install.sh | sh
cocon login https://cocon.example.com
```

Binaries for Linux, macOS and Windows (amd64, arm64), checksummed and
signed: [installing the CLI](install-cli.md).

## 2. Workflows as code

```sh
cocon init my-automations && cd my-automations
cocon test                           # fixtures run on the server; nodes that reach other systems are pinned
cocon plan && cocon deploy           # what would change, then save drafts (add --publish to go live)
```

Workflows are JSON files in your repository; credentials and other
workflows are referenced by name, so the same files deploy to any
project. Read [workflows as code](workflows-as-code.md) for the layout,
the commands and [test fixtures](workflows-as-code.md#testing).
[`examples/github-sync`](../../examples/github-sync/README.md) is a
complete incremental sync (GitHub issues → Postgres) with its fixture.

## 3. Deploy from CI

The [GitHub Action](github-action.md) validates and tests on pull requests
and deploys on `main`, with the plan in the job summary.

## 4. Go deeper

- How runs work: [architecture overview](../architecture/overview.md) and
  the [engine design](../ENGINE.md) (checkpoints, the Postgres queue,
  graph semantics).
- What exists today, area by area: [features](../reference/features.md).
- Your own node: implement one interface from the Apache-2.0 SDK
  ([SDK](../architecture/modules/sdk.md)), or describe an HTTP API as
  JSON ([declarative nodes](../decisions/0025-declarative-nodes.md)).
- Why it is built this way: the [decision records](../decisions/README.md).
- Let an agent write the workflows for you:
  [start here: agent builders](start-agent-builders.md).
