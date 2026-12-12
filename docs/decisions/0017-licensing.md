---
title: 0017 AGPL-3.0 for the engine, Apache-2.0 for the node SDK
status: current
summary: The cocon engine is licensed AGPL-3.0; the public node SDK (pkg/sdk) is licensed Apache-2.0 so nodes and plugins can use any license.
related_code:
  - LICENSE
  - pkg/sdk/LICENSE
---

# 0017. AGPL-3.0 for the engine, Apache-2.0 for the node SDK

- **Status:** accepted
- **Date:** 2026-12-12

## Context

The repository became public without a license, which means all rights are
reserved. The spec (D2) left the license and business model open, and the
options include OSS, open core and SaaS. One reason the project exists is
dissatisfaction with n8n's pricing and its source-available Sustainable Use
License. Dependencies are kept permissive (MIT/BSD/Apache) so that any license
remains possible. cocon has a single author, who holds all of the copyright.

## Decision

- Everything in the repository is licensed under **AGPL-3.0**
  (root `LICENSE`), except as noted below.
- The public node SDK, `pkg/sdk/` and its subpackages, is licensed under
  **Apache-2.0** (`pkg/sdk/LICENSE`). `pkg/sdk` must not import AGPL code
  from `internal/`. This rule already exists for other reasons.

## Consequences

- Anyone can self-host and modify cocon. Anyone who offers a modified version
  as a network service has to publish their changes, so a closed hosted fork
  is not possible.
- Because the author holds all the copyright, commercial dual-licensing stays
  possible, and so does moving to a more permissive license later. Moving to
  a stricter license later would not reach versions already released.
- Node and plugin authors depend only on the Apache-2.0 SDK, so they can
  license their nodes however they want.
- Some companies forbid AGPL software, so adoption may be lower.
- Before accepting outside contributions, a CLA is needed to keep the right
  to relicense. A DCO sign-off alone does not grant that right.
- Dependencies under MIT, BSD and Apache-2.0 are compatible with AGPL-3.0.
  New dependencies must stay compatible with AGPL-3.0, and SDK dependencies
  must stay permissive.

## Alternatives considered

- **Apache-2.0 for everything:** simplest, and the best for adoption. But it
  would allow closed hosted forks for good, for every version released under
  it.
- **Source-available licenses (BSL, FSL, Sustainable Use):** they protect the
  commercial side, but they are not open source, and they contradict the
  "fairer than n8n" positioning.
- **MIT for the SDK:** about the same, but it has no explicit patent grant.
