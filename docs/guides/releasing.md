---
title: Releasing
status: current
summary: Maintainer procedure for a release — one-time setup (Homebrew tap repository, tap token secret), checking a snapshot locally, creating the tag that triggers the CLI release and the image push, and what to check afterwards.
related_code:
  - scripts/set-version.sh
  - .goreleaser.yaml
  - .github/workflows/release.yml
  - .github/workflows/image.yml
---

# Releasing

A release is one git tag `vX.Y.Z` (or `vX.Y.Z-rc.N` for a pre-release),
created by the maintainer. The tag triggers two workflows:

- `release.yml` (CLI, [ADR 0050](../decisions/0050-cli-release.md)):
  binaries, archives, checksums, SBOMs, cosign signature, the GitHub
  release, the Homebrew cask.
- `image.yml` (server, [ADR 0046](../decisions/0046-release-artifacts.md)):
  `ghcr.io/uemitcebi/cocon:X.Y.Z` and `:X.Y`, signed.

Nothing else publishes: pull requests and `main` build both as
snapshots only.

## One-time setup

1. **Tap repository:** create the public repository
   `UemitCebi/homebrew-tap` with a README (it must not be empty; the
   release commits `Casks/cocon.rb` into it).
2. **Tap token:** create a fine-grained personal access token with
   *Repository access: only UemitCebi/homebrew-tap* and *Contents: read
   and write* (nothing else). Store it in this repository as the Actions
   secret `HOMEBREW_TAP_TOKEN`:

   ```sh
   gh secret set HOMEBREW_TAP_TOKEN --repo UemitCebi/cocon
   ```

   Set an expiry reminder; an expired token fails only the cask step.
3. Nothing else: the GitHub release uses the workflow's `GITHUB_TOKEN`,
   signing is keyless (OIDC).

## Before a tag

For a stable release, point the deployment bundles at it in a pull
request and merge it first. `release.yml` refuses a tag `vX.Y.Z` whose
defaults are not `X.Y.Z` (pre-releases skip the check and leave the
defaults alone):

```sh
git switch -c chore/release-0.2.0
scripts/set-version.sh 0.2.0   # compose.yaml + .env.example, Chart.yaml version + appVersion, systemd README
```

In the same pull request, write `.github/release-notes/v0.2.0.md`: what is
new in a few sentences, and what to know before upgrading (migrations,
breaking changes). It becomes the top of the GitHub release;
`release.yml` refuses a stable tag without it. Below it GoReleaser lists
the `feat` and `fix` commits; merges, docs, chores and fixes of CI, tests
and the docs site are left out.

Then check the release build:

```sh
task release:snapshot   # all six archives, checksums and the cask in dist/
task test:release       # install.sh installs from dist/, a wrong checksum is refused
```

The local snapshot skips signing, SBOMs and publishing. CI installs Syft and generates SBOMs in the `release-snapshot` job on every change.
Check that `main` is green and that the changelog (`feat` and `fix`
commits since the last tag) reads well.

## Create the release

```sh
git switch main && git pull
git tag -a v0.2.0 -m "cocon v0.2.0"
git push origin v0.2.0
```

Pre-releases (`v0.1.0-rc.1`) are marked as such on GitHub and are not
pushed to the tap.

## Afterwards

- `release` and `image` workflows green; the release job verifies its
  own signature with the command users run.
- `brew install uemitcebi/tap/cocon && cocon version` on a Mac.
- `curl -fsSL https://raw.githubusercontent.com/UemitCebi/cocon/main/install.sh | sh` on Linux.
- If the cask step failed (token), fix the secret and re-run the
  workflow: it rebuilds the same archives (reproducible builds) and
  replaces the release files.
