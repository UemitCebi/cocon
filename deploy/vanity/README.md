# Vanity import path `cocon.xebi.io`

The Go module path is `cocon.xebi.io`, independent of where the repository is
hosted. The `go` command asks `https://cocon.xebi.io/<package>?go-get=1` and
needs a 200 answer with the `go-import` tag in [`index.html`](index.html).

## How it is served

`cocon.xebi.io` is the [docs site](../../docs/meta/maintenance.md#the-docs-site)
on Cloudflare Pages, and the vanity import rides along: every docs page
carries the tag, and the build copies `index.html` to `site/go-import/` and
adds a [`_redirects`](../../scripts/docs-site/_redirects) rule per top-level
Go directory (`/cmd/*`, `/pkg/*`, …) that answers with it. Build and checks:
[`scripts/docs-site/build.sh`](../../scripts/docs-site/build.sh).

## Cloudflare Pages setup (once)

1. Workers & Pages → Create → Pages → Connect to Git → `UemitCebi/cocon`.
2. Production branch `main`; framework preset none; build command
   `scripts/docs-site/build.sh`; build output directory `site`;
   environment variable `PYTHON_VERSION` = `3.13`.
3. If `cocon.xebi.io` is routed through a Cloudflare Tunnel, remove that
   public hostname from the tunnel first (its DNS record blocks the next step).
4. Custom domains → add `cocon.xebi.io`.
5. Make sure no Cloudflare security feature challenges the hostname (Bot
   Fight Mode, Security Level, WAF or AI-bot rules): the `go` command cannot
   solve a challenge. `vanity-live` shows `cf-mitigated: challenge` if one does.
6. Run the checks below, or the `vanity-live` workflow.

## Self-hosting the vanity page alone (nginx, e.g. Coolify)

Without the docs: serve this folder and answer every path with
`index.html`. [`_redirects`](_redirects) does that on Cloudflare Pages or
Netlify; on nginx use [`nginx.conf`](nginx.conf) as the complete server
configuration (in Coolify paste it into **Custom Nginx Configuration**; the
field replaces `default.conf`, so a bare `location` block fails with
`"location" directive is not allowed here`).

## Check

```bash
curl -s -o /dev/null -w '%{http_code}\n' 'https://cocon.xebi.io/pkg/sdk?go-get=1'   # 200
GOPROXY=direct go list -m cocon.xebi.io@latest                                       # resolves
```

## Moving the repository

Change the URLs in `index.html` (both `meta` tags and the link) and in
`scripts/docs-site/overrides/main.html` (`check.sh` fails until both match),
deploy. No import path changes.
