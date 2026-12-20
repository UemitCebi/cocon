#!/usr/bin/env bash
# Checks install.sh against a GoReleaser snapshot in dist/ (build it first:
# `task release:snapshot`): serves dist/ over local HTTP, installs into a
# temporary directory, runs the installed binary, and checks that a wrong
# checksum aborts the install. Used by CI (job release-snapshot) and by hand.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
dist="$root/dist"
[ -f "$dist/metadata.json" ] || { echo "no snapshot in dist/; run: task release:snapshot" >&2; exit 1; }
version=$(sed -n 's/.*"version":"\([^"]*\)".*/\1/p' "$dist/metadata.json")

work=$(mktemp -d)
port=${INSTALL_TEST_PORT:-18765}
server=""
stop() { [ -z "$server" ] || { kill "$server" 2>/dev/null || true; wait "$server" 2>/dev/null || true; }; server=""; }
serve() {
  stop
  python3 -m http.server "$port" --bind 127.0.0.1 --directory "$1" >"$work/http.log" 2>&1 &
  server=$!
  until curl -fsS --max-time 1 -o /dev/null "http://127.0.0.1:$port/checksums.txt" 2>/dev/null; do sleep 0.2; done
}
trap 'stop; rm -rf "$work"' EXIT
serve "$dist"

echo "--- install v$version from the snapshot"
COCON_VERSION="v$version" COCON_DOWNLOAD_URL="http://127.0.0.1:$port" COCON_INSTALL_DIR="$work/bin" \
  sh "$root/install.sh"
out=$("$work/bin/cocon" version)
echo "$out"
[[ "$out" == "cocon v$version "* ]] || { echo "unexpected version output: $out" >&2; exit 1; }

echo "--- a wrong checksum aborts the install"
mkdir "$work/bad"
cp "$dist"/*.tar.gz "$work/bad/"
sed 's/^[0-9a-f]\{8\}/00000000/' "$dist/checksums.txt" >"$work/bad/checksums.txt"
serve "$work/bad"
if COCON_VERSION="v$version" COCON_DOWNLOAD_URL="http://127.0.0.1:$port" COCON_INSTALL_DIR="$work/bad-bin" \
  sh "$root/install.sh" 2>"$work/err"; then
  echo "install.sh accepted a wrong checksum" >&2
  exit 1
fi
grep -q "checksum mismatch" "$work/err" || { cat "$work/err" >&2; exit 1; }
[ ! -e "$work/bad-bin/cocon" ] || { echo "binary installed despite the wrong checksum" >&2; exit 1; }
echo "OK: install.sh installs v$version and refuses a wrong checksum"
