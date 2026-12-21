#!/usr/bin/env bash
# Builds the site served at https://cocon.xebi.io/: the docs (mkdocs.yml)
# plus the Go vanity import page, into site/. Cloudflare Pages runs this
# script (build command scripts/docs-site/build.sh, output directory site),
# and so does the docs-site CI workflow. docs/meta/maintenance.md#the-docs-site
#
# Every docs page carries the go-import tag (scripts/docs-site/overrides),
# so cocon.xebi.io/?go-get=1 works; _redirects answers the Go package paths
# (/cmd/…, /pkg/…) with the vanity page and status 200, because the go
# command rejects a 404.
set -euo pipefail
cd "$(dirname "$0")/../.."

# python3 -m: on Cloudflare's build image a freshly installed console
# script is not always on PATH.
if ! python3 -c 'import material, mkdocs' 2>/dev/null; then
  python3 -m pip install --quiet -r scripts/docs-site/requirements.txt
fi
NO_MKDOCS_2_WARNING=1 python3 -m mkdocs build --strict --clean

mkdir -p site/go-import
cp deploy/vanity/index.html site/go-import/index.html
cp scripts/docs-site/_redirects site/_redirects

scripts/docs-site/check.sh site
