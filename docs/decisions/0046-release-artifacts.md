---
title: 0046 Release artifacts — signed multi-arch image
status: current
summary: The server is distributed as a multi-arch (amd64, arm64) distroless static, non-root container image on ghcr.io/uemitcebi/cocon, cross-compiled without emulation, with an SBOM and provenance attestation and a keyless cosign signature; CI builds and smoke-tests it on every change and pushes only for a maintainer-created tag or a manual run.
related_code:
  - Dockerfile
  - .github/workflows/image.yml
---

# 0046. Release artifacts — signed multi-arch image

- **Status:** accepted
- **Date:** 2026-12-20

## Context

cocon is a server product: operators deploy it once for a team
([launch readiness](../reference/launch-readiness.md), D36). Until now the
only artifact was a `Dockerfile` that operators had to build themselves on
amd64. Operators expect a published image they can pin and verify, and
many small VPSs and Macs are arm64. Supply-chain signals (SBOM, signature,
provenance) are also what security-minded operators check first.

## Decision

- **One image, two platforms:** `linux/amd64` and `linux/arm64`. The Go
  build runs on the build platform and cross-compiles
  (`--platform=$BUILDPLATFORM`, `GOOS`/`GOARCH` from `TARGETOS`/`TARGETARCH`,
  `CGO_ENABLED=0`), so no emulation is needed for the build itself.
- **Runtime stays as it was:** `gcr.io/distroless/static-debian12:nonroot`,
  explicit `USER 65532:65532`, OCI labels (source, revision, version,
  license).
- **Registry:** `ghcr.io/uemitcebi/cocon` (renamed with the project if the
  name changes). Tags: `X.Y.Z` and `X.Y` from a `vX.Y.Z` git tag, `sha-<short>`
  always, `edge` for manual runs.
- **Supply chain:** BuildKit SBOM (SPDX) and provenance (`mode=max`)
  attestations attached to the image; the pushed digest is signed with
  cosign keyless (GitHub OIDC, Sigstore transparency log), so no signing key
  exists to leak.
- **When it is pushed:** every pull request and push to `main` builds all
  platforms and smoke-tests each one (`cocon version`, non-root user) but
  pushes nothing. The image is pushed and signed only for a tag `v*` (tags
  are created by the maintainer) or a manual `workflow_dispatch` with
  `push: true`.

Verification for operators:

```sh
cosign verify ghcr.io/uemitcebi/cocon:<tag> \
  --certificate-identity-regexp '^https://github.com/UemitCebi/cocon/\.github/workflows/image\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Consequences

- Operators get a pinned, verifiable image on both common architectures;
  the Compose bundle and Helm chart reference it by tag (and can pin by
  digest).
- The arm64 smoke test runs under QEMU in CI (a few seconds for
  `cocon version`); the build itself does not.
- Nothing is published without a maintainer action, so a merged PR never
  changes what operators pull.
- Keyless signing ties trust to this repository's workflow path: renaming
  the repository or the workflow file changes the identity operators verify
  against; the deployment guide documents the command.
- CLI binaries (GoReleaser, milestone 3) follow the same rules: built on
  every change, published only for a maintainer tag, checksummed and
  signed.

## Alternatives considered

- **Docker Hub:** rate limits for anonymous pulls and a separate account;
  ghcr.io is tied to the repository and free for public images.
- **Building arm64 under QEMU:** works but is several times slower; Go
  cross-compiles natively.
- **A long-lived cosign key in repository secrets:** a key that can leak and
  must be rotated; keyless signing avoids it.
- **Pushing `edge` on every merge to `main`:** useful later, but the first
  public push is the maintainer's decision; a manual run covers it until
  then.
