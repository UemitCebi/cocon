---
title: Development guide
status: current
summary: How to set up, run, and contribute to the project locally.
---

# Development guide

## Prerequisites

<!-- Languages, runtimes, tools and versions. -->

## Setup

<!-- Exact commands to get from a fresh clone to a running dev environment. -->

## Everyday workflow

### Branches and pull requests

`main` is protected by convention: never commit to it directly. Every change goes through a branch and a pull request into `main`.

| Prefix | Use for |
|---|---|
| `feature/` | new functionality |
| `fix/` | bug fixes |
| `docs/` | documentation-only changes |
| `chore/` | tooling, CI, dependencies |
| `refactor/` | behaviour-preserving restructuring |
| `spike/` | time-boxed experiments; results land as an ADR, code may be discarded |

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/) (`feat:`, `fix:`, `docs:`, `chore:`, `refactor:`, `test:`).

Before opening a PR: `maat sync && maat check` must pass, and docs are updated in the same change (see AGENTS.md).

## Coding conventions

<!-- Point at docs/meta/conventions.md or state the essentials. -->
