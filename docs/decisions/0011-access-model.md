---
title: 0011 Projects, groups and RBAC as access model
status: current
summary: Tenant → project (permission boundary) → folder (organization only); users and groups get roles on projects; cross-project reuse via fork and callable workflows.
---

# 0011. Projects, groups and RBAC as access model

- **Status:** accepted
- **Date:** 2026-12-11

## Context

Multiple users must see and edit each other's workflows according to rights, organized in groupings. Sharing single workflows across projects was considered.

## Decision

We will use: tenant roles Owner/Admin/Member; projects as permission boundary with roles Admin/Editor/Runner/Viewer; groups assignable to projects as a unit (effective role = maximum); folders for organization only, without permissions; a personal project per user. Permissions are strings (`workflow:publish`, `credential:use`); using a credential is distinct from reading it. Cross-project reuse uses **fork** (copy with provenance) and **callable workflows** (typed sub-workflows invoked with `workflow:invoke`), not per-workflow sharing.

## Consequences

- Simple mental model for end users; permission checks stay project-level.
- Fork/reference cover reuse without per-object ACLs; if fine-grained sharing is needed later, OpenFGA/SpiceDB can be evaluated.

## Alternatives considered

- **Per-workflow sharing (n8n style)** — blurs the permission model.
- **Folder-level permissions** — more flexible, much more complex.
