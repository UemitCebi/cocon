---
title: Contribute a declarative connector
status: current
summary: Adapt a tested JSON template, validate it against a local provider and submit a connector with an example and fixture.
related_code:
  - internal/nodes/declarative/testdata/catalog.json
  - internal/nodes/declarative/catalog_test.go
  - internal/nodes/declarative/defs
---

# Contribute a declarative connector

Use this route for JSON APIs that need one request per page.
Definitions are reviewed in this repository and embedded in the binary.
For binary transfers or multi-step calls, discuss a Go node first.
See [ADR 0025](../decisions/0025-declarative-nodes.md) and
[ADR 0054](../decisions/0054-declarative-oauth-pagination.md).

## Start with the working example

The [catalog definition](../../internal/nodes/declarative/testdata/catalog.json)
reads a product by SKU. The [test](../../internal/nodes/declarative/catalog_test.go)
supplies a fake token, runs a local server, checks path escaping and
response mapping, and verifies that a 404 fails permanently. The template
lives outside the directory embedded by Go.

From the repository root, run the example and copy both files.

```sh
dir=internal/nodes/declarative
go test ./internal/nodes/declarative -run TestCatalogTemplate -v
cp "$dir/testdata/catalog.json" "$dir/defs/myservice.json"
cp "$dir/catalog_test.go" "$dir/myservice_test.go"
```

1. Rename the copied test and change its file path to `defs/myservice.json`.
   Set a unique node type, credential type and display names. Use version
   1 for a new node. A broken embedded definition prevents startup.
2. Fix the HTTPS origin and API prefix in `baseUrl`. Put dynamic IDs in
   separate path segments. Supply user values as data in `params`.
   Follow the [format reference](../architecture/modules/nodes-declarative.md)
   for required fields, response mappings and pagination.
3. For delegated OAuth2, replace the entire credential type array with
   `[{"type":"oauth2AuthorizationCode"}]`. Use a matching resource origin.
   For an API token, mark the field secret and select the fixed auth
   scheme from the provider documentation. Keep credentials out of
   templates, outputs, fixtures, logs and examples. Avoid endpoints that
   return temporary access links or echo credentials.
4. Return only useful fields. Treat writes as non-idempotent unless you
   can show why a repeat is safe. One unsafe operation makes the entire
   node non-idempotent. Include the provider reference in your PR.
5. Exercise each operation locally. Check the request, authentication,
   output shape, missing parameters and relevant failures. For paged
   operations cover continuation and termination. For writes demonstrate
   that the node does not silently replay a failed request.
6. Include a workflow and [pinned fixture](workflows-as-code.md#testing)
   under `examples/`. Document the narrowest permissions and a safe
   manual trial. Update the module page and feature list.

## Verify and submit

Run `cocon validate` in the example directory with a CLI built from your
branch. Run `cocon test` against a test server from that same build with
the named credentials registered. From the repository root run
`task test:unit`, `task lint`, `maat sync` and `maat check`.

Follow the [development guide](development.md) for branch and PR conventions.
Include the following checklist in your PR.

- [ ] Provider documentation, API version, operations and permissions linked
- [ ] Exposure of credentials, personal data and temporary URLs reviewed
- [ ] Retry behavior, pagination bounds and possible duplicate effects documented
- [ ] Local provider tests and pinned workflow fixture passed
- [ ] Live verification results or untested cases stated without secrets
