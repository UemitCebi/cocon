# Contributing to cocon

A failing test, a clearer example or a small documentation fix makes a
good first pull request. Read the [Code of Conduct](CODE_OF_CONDUCT.md).
Send conduct concerns privately to [cocon@xebi.io](mailto:cocon@xebi.io).

**Suspect a vulnerability?** Follow [SECURITY.md](SECURITY.md) and report
it privately. Keep security details out of public issues and pull requests.

## Choose a change

Search [existing issues](https://github.com/UemitCebi/cocon/issues) first.
For a small fix, open a pull request directly. For a larger change, open
an issue describing the workflow you want to improve and the result you
need. Use synthetic data in reproductions, logs, screenshots and fixtures.
Remove account identifiers, credentials, resume links and signed URLs.

| I want to… | Start here |
|---|---|
| Fix a bug | Reproduce it on a disposable setup and add a focused regression test. See the [testing guide](docs/guides/testing.md). |
| Add a JSON API connector | Follow the [connector guide](docs/guides/contribute-connector.md) for a local provider test, example workflow, pinned fixture and submission checklist. |
| Improve the review UI | Follow the [UI build and browser checks](docs/guides/development.md#review-ui). Include the generated assets with the source change. |
| Improve documentation | Edit the source page under `docs/`. See the [conventions](docs/meta/conventions.md) and [site build](docs/meta/maintenance.md#the-docs-site). |

## Work locally

Fork the repository, clone your fork and branch from current `main`.
For example, with Go and [Task](https://taskfile.dev) installed, try a
connector test that needs no provider account or running cocon server.

```sh
git switch -c fix/catalog-example
go test ./internal/nodes/declarative -run '^TestCatalogTemplate$' -v
task test:unit
```

The [development guide](docs/guides/development.md) lists tools, branch
prefixes and local setup. `task up` starts the development stack. Its
fixed credentials and keys belong on a disposable machine only.

Before changing behavior, check the [spec](docs/SPEC.md), [engine design](docs/ENGINE.md)
and [decisions](docs/decisions/README.md). Discuss a conflicting decision
before implementation. Record a replacement in a new ADR and leave the
old record intact. For permissions, credentials, network access or user
code, review the [threat model](docs/architecture/threat-model.md) and
test what must be denied as well as what should succeed.

## Prepare a pull request

1. Keep the diff focused. Format Go with `gofmt` and `goimports`. For SQL
   changes, edit the source queries and run `task generate`.
2. Update the relevant module, guide or reference in the same change.
   Check its `related_code` paths. Run `task docs` to regenerate indexes
   and check links, then review and include the generated changes.
3. Run the checks below from the repository root. The full suite uses
   Docker and the web tests need the [pinned Node and pnpm versions](docs/guides/development.md#review-ui).
   If a check cannot run, say which one and why.

```sh
pnpm --dir web install --frozen-lockfile
task lint
task test
task docs
git diff --check
```

Use [Conventional Commits](docs/guides/development.md#branches-and-pull-requests),
for example `fix: preserve quoted line breaks in CSV imports`. Open the PR
against `main`. Link any issue, show the behavior before and after, and
list verification and remaining limitations. A maintainer reviews the
code and documentation together.

The engine uses [AGPL-3.0](LICENSE) and the separate node SDK uses
[Apache-2.0](pkg/sdk/LICENSE). Keep the SDK independent of `internal/`
([ADR 0017](docs/decisions/0017-licensing.md)).
