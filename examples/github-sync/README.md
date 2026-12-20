# Reference job: GitHub issues → Postgres

The slice 4 reference job ([SPEC §4.5](../../docs/SPEC.md)). Every 15
minutes it fetches the issues of a GitHub repository changed since the last
successful run, upserts them into a Postgres table and moves its watermark
([ADR 0032](../../docs/decisions/0032-sync-primitives.md)).

```
cocon.json                                         {"project": "<name or ID>"}
workflows/github/issues.json                       the workflow (key github/issues)
tests/github/issues/advances-watermark.json        fixture: pinned fetch and upsert, asserts the watermark
schema.sql                                         the target table
```

How it stays correct:
- It fetches with `since = state.since` (GitHub's `since` is inclusive; left out on the first run, which fetches everything: GitHub returns nothing for the Unix epoch), sorted by update time, all pages (`pagination: linkHeader`).
- Labels are stored as a `jsonb` array of names: `{{ map(json.labels ?? [], #.name) }}` is an array, and the Postgres node writes arrays as JSON.
- The upsert makes repeats harmless: the boundary issue comes back every run, and a failed run is repeated in full.
- `core.setState` keeps the newest `updated_at` (`max`), saved only when the whole run succeeds. An API error or a database error part-way leaves the watermark where it was.

`TestReferenceSync` (`internal/api`) runs this file against a fake GitHub and a real Postgres table: the agent's fixture, deploy and publish request, a person's approval, a scheduled first run, a second run that fetches nothing new, incremental changes, and both kinds of failure.

## In CI

This repository's `github-action` workflow runs this example through the
[GitHub Action](../../docs/guides/github-action.md) on every change:
validate, test and deploy against a throwaway server, then a plan that must
show no changes.

## Running it

1. Create the table in your warehouse database: `psql "$WAREHOUSE_URL" -f schema.sql`.
2. In the cocon project, create a `postgres` credential named `warehouse` for that database.
3. Set `vars.repo` in the workflow, and `cocon.json` to your project.
4. `cocon validate`, `cocon test`, `cocon deploy --publish`, then activate the workflow.

### Locally with `task up`

The compose Postgres can serve as the warehouse. Nodes may not reach private
networks by default, so allow the compose network for this:

```bash
COCON_HTTP_ALLOWED_CIDRS=172.16.0.0/12 task up
docker compose exec postgres createdb -U cocon warehouse
docker compose exec -T postgres psql -U cocon -d warehouse < schema.sql
```

The credential `warehouse` then has host `postgres`, port `5432`, database
`warehouse`, user and password `cocon`, `sslmode` `disable` (development only).

Unauthenticated GitHub requests are limited to 60 per hour. For private
repositories or higher limits, add an `httpBearer` credential (a GitHub token)
named `github` and reference it on the `fetch` node:
`"credentials": {"auth": {"name": "github"}}`.
