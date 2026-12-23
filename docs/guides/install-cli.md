---
title: Installing the CLI
status: current
summary: How engineers and CI get the cocon binary — Homebrew, install.sh, release archives (incl. Windows), go install — and how to verify a release's checksums and cosign signature.
related_code:
  - install.sh
  - .goreleaser.yaml
---

# Installing the CLI

The `cocon` binary is both the server and the client. Engineers and CI
use it to `validate`, `test`, `plan`, `deploy` and `pull` workflows
against a server ([workflows as code](workflows-as-code.md)). Releases
are built for Linux, macOS and Windows on amd64 and arm64
([ADR 0050](../decisions/0050-cli-release.md)). Operators who run the
server use the container image or the deployment bundles instead
([operations guide](operations.md)).

## Homebrew (macOS, Linux)

```sh
brew install uemitcebi/tap/cocon
```

Upgrades come with `brew upgrade`. Pre-releases are not in the tap.

## install.sh (Linux, macOS)

```sh
curl -fsSL https://raw.githubusercontent.com/UemitCebi/cocon/main/install.sh | sh
```

It downloads the archive for your system, checks its SHA-256 against
the release's `checksums.txt`, checks the cosign signature if `cosign`
is installed, and installs into `/usr/local/bin` if you can write there,
otherwise into `~/.local/bin`. It never asks for `sudo`. Settings:

| Variable | Default | Meaning |
|---|---|---|
| `COCON_VERSION` | latest release | tag to install, e.g. `v0.1.0` |
| `COCON_INSTALL_DIR` | `/usr/local/bin` or `~/.local/bin` | target directory |
| `COCON_DOWNLOAD_URL` | the GitHub release | base URL of the release files (mirrors) |

In CI, pin the version:

```sh
curl -fsSL https://raw.githubusercontent.com/UemitCebi/cocon/v0.4.0/install.sh | COCON_VERSION=v0.4.0 sh
```

## Release archives (all platforms, Windows)

Download `cocon_<version>_<os>_<arch>.tar.gz` (or `.zip` for Windows)
from the [releases page](https://github.com/UemitCebi/cocon/releases),
unpack it and put `cocon` (`cocon.exe`) on your `PATH`.

On macOS, a binary downloaded with a browser is quarantined because it
is not notarized by Apple. Remove the flag once:
`xattr -d com.apple.quarantine ./cocon`.

## From source

```sh
git clone --depth 1 --branch v0.4.0 https://github.com/UemitCebi/cocon.git
cd cocon
go install ./cmd/cocon
```

Use Go 1.27.5 or later. The source build reports `cocon dev (none)`. The SDK lives
in a separate module under `pkg/sdk`. The local `replace` directive in
`go.mod` requires the checkout, so Go rejects a versioned `go install`
from outside the repository. Use a release archive for a version-stamped
binary.

## Verifying a release

Every release has `checksums.txt` (SHA-256 of every archive) and
`checksums.txt.sigstore.json`, a keyless cosign signature made by this
repository's release workflow for that tag:

```sh
V=v0.4.0
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/UemitCebi/cocon/.github/workflows/release.yml@refs/tags/$V" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
sha256sum --ignore-missing -c checksums.txt   # macOS: shasum -a 256 --ignore-missing -c checksums.txt
```

Each archive also has an SPDX SBOM (`<archive>.sbom.json`). The server
image is verified the same way, see
[ADR 0046](../decisions/0046-release-artifacts.md).

## Next

Log in to your server and start a repository: see
[workflows as code](workflows-as-code.md).
