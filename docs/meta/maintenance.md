---
title: Maintaining the documentation
status: current
summary: How the docs stay in sync with the code — the lifecycle and tooling, and how docs/ is published as the docs site at cocon.xebi.io (MkDocs Material on a Cloudflare Worker, sharing the domain with the Go vanity import).
related_code:
  - mkdocs.yml
  - scripts/docs-site
  - .github/workflows/docs-site.yml
  - .github/workflows/vanity-live.yml
  - deploy/vanity
  - wrangler.jsonc
---

# Maintaining the documentation

This documentation is kept current by three actors and one tool.

## The actors

1. **AI agents** update the relevant docs in the same change they make to the
   code, following the "Documentation update protocol" in the root
   `AGENTS.md`. A human approves the result in review.
2. **Developers** editing by hand do the same, using the templates in
   `templates/` and the conventions in `conventions.md`.
3. **CI/CD** runs `maat check` on every pull request and fails the build if
   documentation is stale, links are broken, or generated files drifted.

## The tool

`maat` is a zero-dependency Go CLI, distributed as a single static binary:

- `maat sync` — regenerate `llms.txt`, `docs/index.md` navigation, and the
  per-agent adapter files from the docs tree.
- `maat check` — validate front-matter, links, `related_code` paths,
  staleness, and drift. This is the CI gate.
- `maat init` — scaffold this structure into a repository.

## Staleness detection

When a doc declares `related_code`, `maat check` flags the doc for review if
that code changed after the doc was last updated. In a git repository this is
judged from commit history (plus uncommitted edits), so update the doc in the
same change as the code. CI needs full history (`fetch-depth: 0`). Outside
git, `check` compares file modification times instead.

## The docs site

`docs/` is also published as a website, <https://cocon.xebi.io/>, built
with [MkDocs](https://www.mkdocs.org/) and the
[Material theme](https://squidfunk.github.io/mkdocs-material/) and served
by a Cloudflare Worker with static assets ([`wrangler.jsonc`](../../wrangler.jsonc)). The same domain is the Go module path, so the site
also answers the `go` command ([vanity import](../../deploy/vanity/README.md)).
The Markdown stays the source: nothing is written for the site only, and
every page reads the same on GitHub.

- **Config:** [`mkdocs.yml`](../../mkdocs.yml) at the repository root;
  pinned versions in
  [`scripts/docs-site/requirements.txt`](../../scripts/docs-site/requirements.txt).
- **Hooks** ([`scripts/docs-site/hooks.py`](../../scripts/docs-site/hooks.py)):
  links that leave `docs/` (`../../deploy/compose/README.md`, source files)
  become GitHub URLs on `main`; a nav entry that names a directory
  (`decisions/`) lists its Markdown files under their front-matter titles,
  so new ADRs and module pages appear without editing the nav. Other pages
  are added to the `nav` in `mkdocs.yml` by hand. Anchors use GitHub's
  slugs, so one link works in both places.
- **Entry paths:** the home page ([index.md](../index.md), above the
  generated map) sends readers to three start pages:
  [operators](../guides/start-operators.md),
  [engineers](../guides/start-engineers.md) and
  [agent builders](../guides/start-agent-builders.md).
- **Build:** [`scripts/docs-site/build.sh`](../../scripts/docs-site/build.sh)
  runs `mkdocs build --strict` (a broken link or anchor inside `docs/`
  fails it), adds the vanity page (`site/go-import/`, a copy of
  `deploy/vanity/index.html`) and
  [`_redirects`](../../scripts/docs-site/_redirects), which answers every
  top-level Go directory (`/cmd/*`, `/pkg/*`, …) with that page and status
  200, and then runs [`check.sh`](../../scripts/docs-site/check.sh): the
  go-import tag is the same on every docs page (theme override in
  `scripts/docs-site/overrides/`), on the vanity page and in
  `deploy/vanity/index.html`, and every directory holding Go code has a
  rule. A new top-level Go directory needs a line in `_redirects`.
- **Deploy:** Workers Builds builds `main` from GitHub (build command
  `scripts/docs-site/build.sh`, deploy command `npx wrangler deploy`,
  `PYTHON_VERSION=3.13`) and serves `site/` as static assets; `_redirects`
  works there as on Pages. Setup: [vanity README](../../deploy/vanity/README.md#cloudflare-setup-once).
  Nothing runs on a machine of ours.
- **CI:** the `docs-site` workflow runs `build.sh` on every pull request
  and on `main`, plus [`test/vanity/goimport.go`](../../test/vanity/goimport.go), which reads the built pages with the go command's own parsing rules (it stops at the first inline script unless the tag came before it, so the tag sits at the top of `<head>`), and `wrangler deploy --dry-run` for the Worker config. `vanity-live` checks the live domain daily (and on
  demand): `go list -m cocon.xebi.io@latest` without the proxy, the
  go-import tag on `/pkg/sdk` and `/cmd/cocon`, and a docs page.
- **Locally:**

  ```sh
  python3 -m venv .venv && .venv/bin/pip install -r scripts/docs-site/requirements.txt
  .venv/bin/mkdocs serve                              # http://127.0.0.1:8000, reloads on save
  PATH=.venv/bin:$PATH scripts/docs-site/build.sh     # the deployable site/, checked
  npx wrangler dev                                    # optional: the Worker locally, _redirects included
  ```
