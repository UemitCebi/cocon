---
title: 0009 Content-addressed versions with draft/publish in Postgres
status: current
summary: Workflow versions are immutable, content-addressed and stored in Postgres; edits go to a draft, only published versions run on triggers; Git is a sync target.
---

# 0009. Content-addressed versions with draft/publish in Postgres

- **Status:** accepted
- **Date:** 2026-12-11

## Context

Users need safe editing, history, rollback and, later, Git-based workflows. Using Git repositories as primary storage was considered.

## Decision

We will store versions in Postgres, modeled like commits: `id = sha256(canonical JSON)`, parent pointer, author, message; append-only. Each workflow has one editable draft and a pointer to the published version. Publish snapshots the draft; rollback moves the pointer. Executions reference exact versions. Manual runs of drafts are allowed (snapshotted as `draft_snapshot`). Git sync per project comes later as an export/import target.

## Consequences

- Transactional consistency between versions and executions; tenant isolation via RLS; queryable history.
- Git sync maps naturally because versions already behave like commits.

## Alternatives considered

- **Git as primary storage** — hard tenant isolation, concurrency, querying and transactional consistency.
- **Mutable workflows with audit log** — no reliable rollback or reproducible executions.
