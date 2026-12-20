#!/bin/sh
# Install the cocon CLI from a GitHub release (Linux and macOS).
#
#   curl -fsSL https://raw.githubusercontent.com/UemitCebi/cocon/main/install.sh | sh
#
# Environment:
#   COCON_VERSION       release tag to install, e.g. v0.1.0 (default: the latest release)
#   COCON_INSTALL_DIR   where to put the binary (default: /usr/local/bin if writable,
#                       otherwise ~/.local/bin)
#   COCON_DOWNLOAD_URL  base URL of the release files (default: the GitHub release of
#                       COCON_VERSION); for mirrors and tests
#
# The archive is checked against checksums.txt. If cosign is installed, the
# signature of checksums.txt is verified as well (keyless, this repository's
# release workflow); a failed verification aborts the install.
set -eu

repo="UemitCebi/cocon"

say() { printf '%s\n' "$*" >&2; }
fail() { say "install.sh: $*"; exit 1; }

command -v curl >/dev/null 2>&1 || fail "curl is required"
command -v tar >/dev/null 2>&1 || fail "tar is required"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail "unsupported system $(uname -s); on Windows download the zip from https://github.com/${repo}/releases" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) fail "unsupported architecture $(uname -m) (amd64 and arm64 are built)" ;;
esac

version="${COCON_VERSION:-}"
if [ -z "$version" ]; then
  # The /releases/latest page redirects to /releases/tag/<tag>; no API token
  # or rate limit involved.
  latest=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${repo}/releases/latest") ||
    fail "could not look up the latest release"
  version="${latest##*/}"
  case "$version" in
    v*) ;;
    *) fail "no release found (set COCON_VERSION)" ;;
  esac
fi
base="${COCON_DOWNLOAD_URL:-https://github.com/${repo}/releases/download/${version}}"
archive="cocon_${version#v}_${os}_${arch}.tar.gz"

if [ -n "${COCON_INSTALL_DIR:-}" ]; then
  dir="$COCON_INSTALL_DIR"
elif [ -w /usr/local/bin ]; then
  dir=/usr/local/bin
else
  dir="$HOME/.local/bin"
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

say "Downloading cocon ${version} (${os}/${arch})"
curl -fsSL -o "$tmp/$archive" "$base/$archive" || fail "download failed: $base/$archive"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || fail "download failed: $base/checksums.txt"

want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || fail "$archive is not listed in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
else
  got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
fi
[ "$want" = "$got" ] || fail "checksum mismatch for $archive"
say "Checksum OK"

if command -v cosign >/dev/null 2>&1 && [ -z "${COCON_DOWNLOAD_URL:-}" ]; then
  curl -fsSL -o "$tmp/checksums.txt.sigstore.json" "$base/checksums.txt.sigstore.json" ||
    fail "download failed: checksums.txt.sigstore.json"
  cosign verify-blob --bundle "$tmp/checksums.txt.sigstore.json" \
    --certificate-identity "https://github.com/${repo}/.github/workflows/release.yml@refs/tags/${version}" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    "$tmp/checksums.txt" >/dev/null 2>&1 || fail "cosign could not verify checksums.txt"
  say "Signature OK"
fi

tar -xzf "$tmp/$archive" -C "$tmp" cocon
mkdir -p "$dir"
if command -v install >/dev/null 2>&1; then
  install -m 0755 "$tmp/cocon" "$dir/cocon"
else
  cp "$tmp/cocon" "$dir/cocon" && chmod 0755 "$dir/cocon"
fi

say "Installed $("$dir/cocon" version) to $dir/cocon"
case ":$PATH:" in
  *":$dir:"*) ;;
  *) say "Note: $dir is not on your PATH; add it, e.g. export PATH=\"$dir:\$PATH\"" ;;
esac
say "Next: cocon login https://cocon.example.com"
