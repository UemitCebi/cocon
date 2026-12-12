# Vanity import path `cocon.xebi.io`

The Go module path is `cocon.xebi.io`, independent of where the repository is
hosted. This folder is the static site that tells the `go` command where the
code lives.

## Hosting (Cloudflare Pages or Netlify)

1. Create a site from this repository with **root/publish directory**
   `deploy/vanity`, no build command.
2. Add the custom domain `cocon.xebi.io` (DNS: CNAME to the provider's host).
3. Check: `curl -s 'https://cocon.xebi.io/pkg/sdk?go-get=1' | grep go-import`
   must print the tag with HTTP status 200, and `GOPROXY=direct go list -m cocon.xebi.io@main`
   must resolve.

## Moving the repository

Change the URLs in `index.html` (both `meta` tags and the link), deploy. No
import path changes.
