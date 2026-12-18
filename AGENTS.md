# cocon

<!--
This is the single source of truth for AI coding agents working in this
repository. It follows the AGENTS.md open standard (https://agents.md) and is
read natively by Codex, Cursor, Gemini CLI, Jules, Factory, Aider, goose,
opencode, Zed, GitHub Copilot's coding agent, Windsurf, Devin, Hermes, and
others. Agents that use a different filename are pointed here by generated
adapter files (CLAUDE.md, .github/copilot-instructions.md, etc.).

Keep this file concise and stable. Detailed, changing knowledge belongs in
docs/ — this file tells agents how to FIND and MAINTAIN those docs.
-->

## Project overview

cocon (working name) is an experimental, multi-tenant workflow automation engine for engineers and their AI agents ("agents decide, cocon executes", ADR 0026): durable, versioned, credential-safe workflows for glue work (sync, ingestion, integration) and for scoped agent actions, built in Go on Postgres. Slices 1 to 4 (engine, triggers, plumbing, nodes; agent-ready: workflows as code, MCP, fixtures, audit, approvals; glue work: sync primitives, review view, connectors) are built; slice 5 (binary data in tests and transforms, crystallization, review UI) is next, see SPEC §4.6. The product spec is [`docs/SPEC.md`](docs/SPEC.md) (incl. its decision log, §15) and the engine design is [`docs/ENGINE.md`](docs/ENGINE.md); read both before designing or implementing anything, and do not contradict a decided item without discussing it first. Tenant isolation (Postgres RLS) and sandboxing of user code are security-critical.

## Where the documentation lives

All durable knowledge lives in [`docs/`](docs/). It is documentation-as-code:
versioned with the source, reviewed in pull requests, and treated as a
first-class part of every change.

- **Start here:** [`docs/llms.txt`](docs/llms.txt) — a machine-readable index
  of every document. Read it first to locate what a task needs.
- **Human entry point:** [`docs/index.md`](docs/index.md).
- Documentation is organized into:
  - `docs/architecture/` — how the system is built (the *what*).
  - `docs/decisions/` — Architecture Decision Records; the *why*, append-only.
  - `docs/guides/` — how to develop, test, deploy, troubleshoot (the *how*).
  - `docs/reference/` — factual surface: configuration, environment, API.
  - `docs/meta/` — conventions and glossary for the docs themselves.

## Before you change code

1. Read [`docs/llms.txt`](docs/llms.txt) and open the documents relevant to
   your task.
2. Check `docs/decisions/` for any ADR that constrains the area you are about
   to touch. Do not silently contradict an accepted decision — if you believe
   one should change, write a new ADR that supersedes it.

<!--
The Documentation update protocol, the front-matter schema, and the skills
list are Ma'at framework invariants, so they are maintained for you in a
generated managed block that `maat sync` splices in below (edit the source
docs, not that block). This keeps the contract identical in every Ma'at repo
and lets it drop non-destructively into a brownfield AGENTS.md that already
existed. Keep this file's hand-written sections (above) about *this* project.
-->

## Human approval

Agents may draft documentation changes, but a human reviews them in the pull
request alongside the code. The CI check (`maat check`) enforces that docs
were updated; the reviewer confirms they are *correct*.

## Setup, build, and test commands

- Start local stack: `task up` (Docker Compose: Postgres 18, migrations, cocon on :8080)
- Test: `task test` (integration tests need Docker) · unit only: `task test:unit`
- Lint: `task lint` · Regenerate sqlc: `task generate`
- Docs: `task docs` (`maat sync && maat check`)
- Git: branch per change (`feature/`, `fix/`, `docs/`, `chore/`, `spike/`), PRs into `main` — see [`docs/guides/development.md`](docs/guides/development.md).

<!-- maat:begin (generated — edit the source docs, not this block) -->
## Documentation update protocol

**A change is not complete until its documentation is updated in the same
change.** Treat docs edits as part of the diff, never a follow-up.

When you modify code, update docs as follows:

| If you… | Then update… |
|---|---|
| Change how a module works or how modules relate | the module's page in `docs/architecture/` |
| Make a non-obvious, hard-to-reverse choice | add a new ADR in `docs/decisions/` (copy `_template.md`) |
| Change build/test/deploy/run steps | the relevant `docs/guides/` page |
| Add/rename/remove a CLI flag, config key, or front-matter field | `docs/reference/` |
| Add or move a source file a doc's `related_code` points at | that doc's `related_code` front-matter |

Then regenerate derived indexes and adapter files, and validate before
committing:

```bash
maat sync      # regenerate llms.txt, index nav, adapters, and this block
maat check     # fails on stale/broken/missing/drifted docs
```

### Front-matter every doc carries

Each Markdown file in `docs/` begins with a front-matter block. The
`related_code` list is what lets tooling detect when code drifts from docs:

```markdown
---
title: Human-readable title
status: current            # current | draft | deprecated
summary: One-line description used in indexes.
related_code:              # source paths this doc describes (optional)
  - src/module/thing.ext
---
```

## Skills (reusable procedures)

Ma'at ships step-by-step procedures for recurring documentation tasks
under `.maat/skills/`. When a task matches one, read the skill file
and follow it.

- [`retrospect`](.maat/skills/retrospect/SKILL.md) — Retrofit Ma'at documentation onto an existing repository: inventory gaps, interview the developer, derive documentation and retrospective ADRs.

These files are generated — `maat sync` regenerates them, and hand-edits
are overwritten. Team-authored skills may live alongside them and are
never touched.
<!-- maat:end -->
