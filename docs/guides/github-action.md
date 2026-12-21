---
title: GitHub Action
status: current
summary: How to validate, test, plan and deploy a repository of cocon workflows from GitHub Actions with the action in this repository — inputs, outputs, a copy-paste pull request and main workflow, and how it is tested in CI.
related_code:
  - action.yml
  - action/run.sh
  - .github/workflows/github-action.yml
  - test/action/start-server.sh
---

# GitHub Action

`UemitCebi/cocon` is also a GitHub Action. It installs a cocon release
(checksum-verified, [installing the CLI](install-cli.md)) and runs one of
`validate`, `test`, `plan` or `deploy` on a
[workflows-as-code](workflows-as-code.md) repository. The output goes to
the log and the job summary. It runs on Linux and macOS runners.

## Copy-paste workflow

Create a CI user on the server with a role that may deploy to the
project, give it a personal API token (`cocon login` as that user, or
`POST /v1/me/tokens`), and store the URL and token as repository secrets
`COCON_URL` and `COCON_TOKEN`.

```yaml
# .github/workflows/cocon.yml
name: cocon
on:
  pull_request:
  push:
    branches: [main]

jobs:
  workflows:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4

      - uses: UemitCebi/cocon@v0.2.0          # pin the action and the CLI version
        with:
          command: validate                  # offline, no secrets needed
          version: v0.2.0

      - uses: UemitCebi/cocon@v0.2.0
        with:
          command: test                      # fixtures run on the server, nothing is deployed
          version: v0.2.0
          url: ${{ secrets.COCON_URL }}
          token: ${{ secrets.COCON_TOKEN }}

      - id: plan
        if: github.event_name == 'pull_request'
        uses: UemitCebi/cocon@v0.2.0
        with:
          command: plan
          version: v0.2.0
          publish: "true"
          url: ${{ secrets.COCON_URL }}
          token: ${{ secrets.COCON_TOKEN }}

      - if: github.ref == 'refs/heads/main'
        uses: UemitCebi/cocon@v0.2.0
        with:
          command: deploy
          version: v0.2.0
          publish: "true"
          url: ${{ secrets.COCON_URL }}
          token: ${{ secrets.COCON_TOKEN }}
```

Pull requests from forks get no secrets: keep `validate` unconditional and
guard the other steps with
`if: github.event.pull_request.head.repo.full_name == github.repository`
if you accept outside contributions.

## Inputs

| Input | Default | Meaning |
|---|---|---|
| `command` | (required) | `validate`, `test`, `plan` or `deploy` |
| `working-directory` | `.` | directory with `cocon.json` and `workflows/` |
| `url` | — | server URL; required except for `validate` |
| `token` | — | personal API token (`cct_…`); required except for `validate` |
| `project` | from `cocon.json` | project name or ID |
| `publish` | `false` | `plan`/`deploy` with `--publish`: new published versions and the activation in `cocon.json` |
| `message` | repository, commit and run | deploy message |
| `args` | — | extra arguments, space-separated (e.g. `--key billing/sync` for `test`) |
| `version` | `latest` | CLI release to install |
| `cocon-binary` | — | use this binary instead of installing a release |

## Outputs

| Output | Meaning |
|---|---|
| `changes` | `plan` only: `true` if a deploy would change the project (the step still succeeds) |
| `exit-code` | exit code of the cocon command |

A deploy that an approval policy holds exits 3 and fails the step;
approval policies apply to agent tokens, so CI should use a personal
token of a CI user.

## How it is tested

`.github/workflows/github-action.yml` runs the action from the checkout
(`uses: ./`) on every change: `test/action/start-server.sh` starts
Postgres, `cocon serve`, bootstraps a tenant with project `data` and the
`warehouse` credential, then [examples/github-sync](../../examples/github-sync/README.md)
goes through validate, test, plan (changes), deploy and plan (no
changes). The same script works locally:

```sh
test/action/start-server.sh /tmp/action > /tmp/action.env
set -a; . /tmp/action.env; set +a
INPUT_COMMAND=test INPUT_DIR=examples/github-sync action/run.sh
test/action/start-server.sh /tmp/action stop
```
