---
title: Maintaining the documentation
status: current
summary: How the docs stay in sync with the code — the lifecycle and tooling, and how docs/ is published as the docs site (MkDocs Material on GitHub Pages).
related_code:
  - mkdocs.yml
  - scripts/docs-site
  - .github/workflows/docs-site.yml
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

`docs/` is also published as a website, <https://uemitcebi.github.io/cocon/>,
built with [MkDocs](https://www.mkdocs.org/) and the
[Material theme](https://squidfunk.github.io/mkdocs-material/). The Markdown
stays the source: nothing is written for the site only, and every page
reads the same on GitHub.

- **Config:** [`mkdocs.yml`](../../mkdocs.yml) at the repository root;
  pinned versions in
  [`scripts/docs-site/requirements.txt`](../../scripts/docs-site/requirements.txt).
- **Hooks** ([`scripts/docs-site/hooks.py`](../../scripts/docs-site/hooks.py)):
  links that leave `docs/` (`../../deploy/compose/README.md`, source files)
  become GitHub URLs on `main`; a nav entry that names a directory
  (`decisions/`) lists its Markdown files under their front-matter titles,
  so new ADRs and module pages appear without editing the nav. Other pages
  are added to the `nav` in `mkdocs.yml` by hand.
- **Entry paths:** the home page ([index.md](../index.md), above the
  generated map) sends readers to three start pages:
  [operators](../guides/start-operators.md),
  [engineers](../guides/start-engineers.md) and
  [agent builders](../guides/start-agent-builders.md).
- **CI:** the `docs-site` workflow builds with `mkdocs build --strict` on
  every pull request (a broken link or anchor inside `docs/` fails it) and
  deploys to GitHub Pages on `main` once Pages is enabled with source
  "GitHub Actions"; until then the deploy is skipped with a notice.
- **Locally:**

  ```sh
  python3 -m venv .venv && .venv/bin/pip install -r scripts/docs-site/requirements.txt
  .venv/bin/mkdocs serve        # http://127.0.0.1:8000, reloads on save
  ```
