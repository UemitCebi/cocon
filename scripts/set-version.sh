#!/usr/bin/env bash
# Sets the cocon release that the deployment bundles install by default:
# deploy/compose (compose.yaml fallback, .env.example), the Helm chart
# (version and appVersion) and the systemd README. Run it on a branch before
# tagging a stable release (docs/guides/releasing.md); release.yml refuses a
# tag vX.Y.Z whose defaults are not X.Y.Z.
#
#   scripts/set-version.sh 0.2.0        # set
#   scripts/set-version.sh --check 0.2.0  # exit 1 if any default differs
set -euo pipefail

check=false
if [ "${1:-}" = --check ]; then check=true; shift; fi
v=${1:?usage: set-version.sh [--check] X.Y.Z}
v=${v#v}
[[ "$v" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "not a stable version: $v" >&2; exit 1; }
root=$(cd "$(dirname "$0")/.." && pwd)

# file, sed expression that sets the version, grep pattern that proves it
edits=(
  "deploy/compose/compose.yaml|s#ghcr.io/uemitcebi/cocon:\\\${COCON_VERSION:-[^}]*}#ghcr.io/uemitcebi/cocon:\${COCON_VERSION:-$v}#g|cocon:\${COCON_VERSION:-$v}"
  "deploy/compose/.env.example|s#^COCON_VERSION=.*#COCON_VERSION=$v#|^COCON_VERSION=$v\$"
  "deploy/helm/cocon/Chart.yaml|s#^version: .*#version: $v#|^version: $v\$"
  "deploy/helm/cocon/Chart.yaml|s#^appVersion: .*#appVersion: \"$v\"#|^appVersion: \"$v\"\$"
  "deploy/systemd/README.md|s#COCON_VERSION=v[0-9][0-9.]*#COCON_VERSION=v$v#g|COCON_VERSION=v$v"
)

status=0
for e in "${edits[@]}"; do
  IFS='|' read -r file expr want <<<"$e"
  if ! $check; then
    sed -i.bak -e "$expr" "$root/$file" && rm "$root/$file.bak"
  fi
  if ! grep -q -- "$want" "$root/$file"; then
    echo "$file: default is not $v" >&2
    status=1
  fi
done
$check || [ "$status" != 0 ] || echo "Deployment defaults set to $v."
exit "$status"
