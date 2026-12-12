# Vanity import path `cocon.xebi.io`

The Go module path is `cocon.xebi.io`, independent of where the repository is
hosted. This folder is the static site that tells the `go` command where the
code lives.

## Hosting (Cloudflare Pages or Netlify)

1. Create a site from this repository with **root/publish directory**
   `deploy/vanity`, no build command.
2. Add the custom domain `cocon.xebi.io` (DNS: CNAME to the provider's host).
3. Run the checks below.

## Hosting on nginx (e.g. Coolify)

`_redirects` is ignored by nginx. Use [`nginx.conf`](nginx.conf) as the
complete server configuration; in Coolify paste it into **Custom Nginx
Configuration** (the field replaces `default.conf`, so a bare `location`
block fails with `"location" directive is not allowed here`). Adjust `root`
and `listen` if the platform serves the files elsewhere.

## Check

```bash
curl -s -o /dev/null -w '%{http_code}\n' 'https://cocon.xebi.io/pkg/sdk?go-get=1'   # 200
GOPROXY=direct go list -m cocon.xebi.io@latest                                       # resolves
```

## Moving the repository

Change the URLs in `index.html` (both `meta` tags and the link), deploy. No
import path changes.
