# cocon server with Docker Compose

A production setup for one server: Caddy (automatic TLS), Postgres 18 with a
persistent volume and scheduled backups, and separate `api`, `worker` (2
replicas) and `scheduler` containers from the signed image
`ghcr.io/uemitcebi/cocon`.

You need a server with Docker Compose v2, and a DNS name pointing at it with
ports 80 and 443 open.

```sh
git clone https://github.com/UemitCebi/cocon.git && cd cocon/deploy/compose
./init.sh cocon.example.com          # writes .env and secrets/master_key
docker compose up -d --wait          # until every service is healthy
docker compose run --rm api admin bootstrap --tenant acme --email you@example.com
```

Bootstrap asks for your password and prints the UI address
(`https://cocon.example.com/ui/`), the MCP endpoint for agents
(`https://cocon.example.com/mcp`) and how to issue an agent token.

To try it on a laptop, use `./init.sh localhost`; Caddy then uses its own
local CA (`curl -k`, or trust it with `docker compose exec caddy caddy trust`).

| File | Purpose |
|---|---|
| `compose.yaml` | The services. Only Caddy publishes ports; Postgres has no internet access; only workers reach the internet. cocon containers are read-only, non-root, without capabilities. |
| `.env.example` | Every setting, explained. `init.sh` turns it into `.env`. |
| `init.sh` | Generates passwords and the credential master key; never overwrites them. |
| `Caddyfile` | TLS and security headers in front of the API. |
| `backup.sh` | Runs in the `backup` service: database dump and binary data every 24 h into `backups/`, kept 14 days. |
| `restore.sh` | Restores a backup into this setup. |
| `rotate-master-key.sh` | Rotates the credential master key without downtime; keeps the old key as `secrets/master_key.<time>.old` for older backups. |

**Back up `.env` and `secrets/` separately from the server.** Without the
master key, stored credentials cannot be decrypted, even from a good
backup. Copy `backups/` off the server too.

Operations (upgrades, scaling, monitoring, restore on a new server) are in the
[deployment guide](../../docs/guides/deployment.md).
