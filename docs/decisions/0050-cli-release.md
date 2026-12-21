---
title: 0050 CLI release — GoReleaser, Homebrew cask, install.sh
status: current
summary: The cocon binary is released for engineers and CI by GoReleaser from a maintainer-created tag — linux, macOS and Windows on amd64 and arm64, archives with SHA-256 checksums and SPDX SBOMs, checksums.txt signed with cosign keyless — and installed with a Homebrew cask in UemitCebi/homebrew-tap, a POSIX install.sh that checks the checksum (and the signature when cosign is present), or a release download; CI builds the same release as a snapshot on every change.
related_code:
  - .goreleaser.yaml
  - .github/workflows/release.yml
  - .github/workflows/ci.yml
  - install.sh
  - test/release/install-test.sh
  - scripts/set-version.sh
---

# 0050. CLI release — GoReleaser, Homebrew cask, install.sh

- **Status:** accepted
- **Date:** 2026-12-20

## Context

The same `cocon` binary that runs the server is the client engineers and
CI use (`validate`, `test`, `deploy`, `pull`). Until now the only way to
get it outside a container was the Go toolchain (`go install` or
`task build`), which the [launch readiness audit](../reference/launch-readiness.md)
counts as the main cost of the engineer install story. The server image
already follows a release rule ([ADR 0046](0046-release-artifacts.md)):
built on every change, published only for a maintainer tag, signed
keylessly. The CLI needs the same for the platforms engineers use.

## Decision

- **GoReleaser** (`.goreleaser.yaml`) builds `cmd/cocon` with
  `CGO_ENABLED=0` for `linux`, `darwin` and `windows` on `amd64` and
  `arm64`, with `-trimpath`, the version and commit stamped into
  `internal/version`, and file times taken from the commit (reproducible
  archives). Archives are `cocon_<version>_<os>_<arch>.tar.gz` (`.zip` on
  Windows) with `LICENSE` and `README.md`.
- **Integrity:** one `checksums.txt` (SHA-256) for all archives, an SPDX
  SBOM per archive (Syft), and a cosign **keyless** signature of
  `checksums.txt` as a Sigstore bundle (`checksums.txt.sigstore.json`),
  bound to `.github/workflows/release.yml` at the tag. Signing the
  checksum file signs every archive in it; no key exists to leak.
- **Homebrew:** a **cask** in `UemitCebi/homebrew-tap` (`Casks/cocon.rb`),
  pushed by the release with a fine-grained token limited to that
  repository; `brew install uemitcebi/tap/cocon`. Pre-releases are not
  pushed. Because the macOS binaries are not notarized, the cask removes
  the quarantine attribute after install.
- **install.sh** at the repository root (also attached to each release):
  POSIX `sh`, Linux and macOS, picks the latest release through the
  `/releases/latest` redirect (no API rate limit), verifies the SHA-256
  against `checksums.txt`, verifies the cosign bundle when `cosign` is
  installed, and installs into `/usr/local/bin` if writable, otherwise
  `~/.local/bin` (`COCON_VERSION`, `COCON_INSTALL_DIR`,
  `COCON_DOWNLOAD_URL` override). It never calls `sudo`.
- **When it runs:** `.github/workflows/release.yml` runs only for a tag
  `v*`, which only the maintainer creates. CI (`release-snapshot` in
  `ci.yml`) builds the full release as a snapshot on every change
  (nothing signed or published) and installs it with `install.sh`,
  including a check that a wrong checksum is refused
  (`test/release/install-test.sh`).

Verification for users:

```sh
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/UemitCebi/cocon/.github/workflows/release.yml@refs/tags/v0.1.0" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
sha256sum --ignore-missing -c checksums.txt
```

- **Deployment defaults follow releases:** `deploy/compose` (the
  `COCON_VERSION` fallback and `.env.example`), the Helm chart (`version`
  and `appVersion`) and the systemd README install the latest stable
  release, set by `scripts/set-version.sh` before tagging. `release.yml`
  checks them for stable tags, so a bundle never silently installs `edge`
  or an older release. (Added 2026-12-21.)

## Consequences

- Engineers install without a toolchain on every common platform; CI
  pipelines can pin a version and check its checksum.
- A broken release config fails a pull request, not the first tag.
- The tag is the only release action: it also triggers the image build
  (ADR 0046), so the CLI and the server image always share a version.
- The tap push needs a repository secret (`HOMEBREW_TAP_TOKEN`); without
  it the GitHub release is still created but the cask step fails.
- macOS users who download archives by hand meet Gatekeeper until the
  project pays for Apple notarization; the cask and `install.sh` (curl
  sets no quarantine attribute) avoid it.
- Renaming the repository or `release.yml` changes the signing identity
  users verify against, as with the image.

## Alternatives considered

- **Homebrew formula (`brews`):** GoReleaser deprecated generating
  formulas for prebuilt binaries in favour of casks (since v2.10, kept
  only until v3); the install command is the same for users.
- **Submitting to homebrew-core:** needs notability and a source build;
  a tap now, homebrew-core after launch if there is demand.
- **Signing each archive:** more files with no added assurance over a
  signed checksum file.
- **`go install` as the documented path:** stays possible, but needs Go
  1.27 and skips the version stamp.
- **Scoop/winget, deb/rpm packages:** later, if users ask; the zip covers
  Windows and `install.sh` covers Linux for now.
