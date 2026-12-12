---
title: 0021 Folders, groups and personal projects move to the UI and teams slices
status: current
summary: Slice 1 ships projects and roles only; folders move to slice 3 (UI), groups and personal projects to slice 4 (teams & governance). The ADR 0011 model stays the target; nothing in the schema blocks it.
---

# 0021. Folders, groups and personal projects move to the UI and teams slices

- **Status:** accepted
- **Date:** 2026-12-12

## Context

[ADR 0011](0011-access-model.md) defines the access model: projects as the
permission boundary, groups assignable to projects, folders for organization
only and a personal project per user. SPEC §4.1 lists groups and folders in
slice 1. [ADR 0019](0019-authentication-and-authorization.md) already shipped
roles without groups. With the slice 1 Definition of Done met (SPEC §4.2),
folders and personal projects are the remaining open parts of that model.

None of them changes what a workflow does or who may do what in slice 1:
folders carry no permissions, a group only grants roles that direct
memberships already express, and a personal project is a project created on
sign-up. Their value shows when people browse and share work in an editor.

## Decision

- **Folders** move to slice 3 (UI), where they are designed with the workflow
  list they organize. They will be a nestable `folders` table per project and
  an optional `workflows.folder_id`; no permission checks.
- **Groups** move to slice 4 (teams & governance), next to SSO, whose group
  claims will feed them. The effective role stays the maximum of direct and
  group memberships, so `internal/auth` resolves a role from a list.
- **Personal projects** move to slice 4 as well; until then a tenant admin
  creates projects explicitly.
- Slice 1 is complete with projects, tenant and project roles.

## Consequences

- Positive: slice 1 closes now; folder UX is designed with the editor instead
  of guessed through an API nobody browses.
- Positive: adding these later is additive (new tables, a nullable column, one
  more source of memberships); no API or definition format changes.
- Negative: API clients organize workflows by project only until slice 3.
- Negative: projects with many members repeat role assignments until groups exist.

## Alternatives considered

- **Build folders now (API only).** Small, but the shape (nesting, moves,
  listing) is best decided with the UI; an early API would likely change.
- **Keep them in slice 1.** Delays slice 2 (webhooks, schedules) for features
  without users yet.
