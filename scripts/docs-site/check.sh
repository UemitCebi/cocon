#!/usr/bin/env bash
# Checks a built site (default site/) for what the go command needs from
# cocon.xebi.io: the go-import tag on the home page, a _redirects rule for
# every top-level directory with Go code, and one go-import value across the
# docs pages, the vanity page and deploy/vanity/index.html.
set -euo pipefail
cd "$(dirname "$0")/../.."
site=${1:-site}
fail() { echo "check.sh: $*" >&2; exit 1; }

tag() { grep -o '<meta name="go-import" content="[^"]*">' "$1" | head -1; }
want=$(tag deploy/vanity/index.html)
[ -n "$want" ] || fail "no go-import tag in deploy/vanity/index.html"
for f in "$site/index.html" "$site/go-import/index.html" "$site/guides/start-engineers/index.html"; do
  [ -f "$f" ] || fail "$f missing"
  [ "$(tag "$f")" = "$want" ] || fail "$f: go-import differs from deploy/vanity/index.html"
done

[ -f "$site/_redirects" ] || fail "$site/_redirects missing"
for dir in $(git ls-files '*.go' | cut -d/ -f1 | sort -u); do
  [ -d "$site/$dir" ] && fail "/$dir is both a Go directory and a docs path"
  grep -Eq "^/$dir/\*[[:space:]]+/go-import/[[:space:]]+200$" "$site/_redirects" \
    || fail "_redirects has no rule for /$dir/* (Go code lives there)"
done
echo "check.sh: go-import tag and Go path rules OK"
