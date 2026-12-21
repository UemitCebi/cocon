# cocon with systemd (single VM)

One `cocon serve --role=all` process (api, worker, scheduler) under systemd,
next to a Postgres on the same or another machine. For a container-based
single server use [`deploy/compose`](../compose/README.md); for Kubernetes
[`deploy/helm`](../helm/cocon/README.md).

```sh
# 1. The binary (checksum-verified release; also checks the signature if cosign is installed)
curl -fsSL https://raw.githubusercontent.com/UemitCebi/cocon/main/install.sh | sudo COCON_VERSION=v0.1.0 COCON_INSTALL_DIR=/usr/local/bin sh

# 2. Postgres roles, once, as an admin with CREATEROLE
psql "$ADMIN_DATABASE_URL" -v ON_ERROR_STOP=1 \
  -v owner_password="$COCON_OWNER_PASSWORD" -v app_password="$COCON_APP_PASSWORD" \
  -f deploy/postgres/roles.psql

# 3. User, keys and settings
sudo useradd --system --home-dir /var/lib/cocon --shell /usr/sbin/nologin cocon
sudo install -d -m 750 -g cocon /etc/cocon
openssl rand -base64 32 | sudo install -m 640 -g cocon /dev/stdin /etc/cocon/master_key
sudo install -m 640 -g cocon /dev/null /etc/cocon/master_key_previous
sudo install -m 600 cocon.env.example /etc/cocon/cocon.env       # then edit it
sudo install -m 600 migrate.env.example /etc/cocon/migrate.env   # then edit it

# 4. Units
sudo install -m 644 cocon.service cocon-migrate.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now cocon

# 5. First tenant
sudo sh -c 'set -a; . /etc/cocon/cocon.env; cocon admin bootstrap --tenant acme --email you@example.com'
```

Put a TLS proxy (Caddy: `reverse_proxy 127.0.0.1:8080`) in front of the API
and set `COCON_PUBLIC_URL` to its address.

| File | Purpose |
|---|---|
| `cocon.service` | The engine, as user `cocon`, with systemd's sandboxing (`systemd-analyze security cocon.service`: 1.2, "OK"). Requires `cocon-migrate`. |
| `cocon-migrate.service` | `cocon migrate up` as `cocon_owner` before every (re)start; only it reads `migrate.env`. |
| `cocon.env.example` | Settings of the engine (`/etc/cocon/cocon.env`). |
| `migrate.env.example` | Database URLs for migrations (`/etc/cocon/migrate.env`). |

- **Upgrade:** replace `/usr/local/bin/cocon`, then `sudo systemctl restart
  cocon` (migrations run first).
- **Logs:** `journalctl -u cocon -u cocon-migrate`. **Metrics:**
  `127.0.0.1:9464/metrics`.
- **Backups:** `pg_dump -Fc` of the database and `/var/lib/cocon/blobs`,
  plus `/etc/cocon` (the master key) stored separately.
- **Master key rotation** ([ADR 0048](../../docs/decisions/0048-master-key-rotation.md)),
  credentials keep working throughout:

  ```sh
  cd /etc/cocon && sudo install -m 600 master_key "master_key.$(date -u +%Y%m%dT%H%M%SZ).old"
  sudo sh -c 'cat master_key > master_key_previous && openssl rand -base64 32 > master_key'
  sudo systemctl restart cocon
  sudo sh -c 'set -a; . /etc/cocon/cocon.env; COCON_MASTER_KEY_FILE=/etc/cocon/master_key \
    COCON_MASTER_KEY_PREVIOUS_FILE=/etc/cocon/master_key_previous cocon admin rotate-master-key'
  sudo sh -c ': > /etc/cocon/master_key_previous' && sudo systemctl restart cocon
  ```

  Keep the `.old` key as long as backups taken before the rotation.

The keys are files readable by group `cocon`, not systemd credentials
(`LoadCredential=`): those fail on systemd 252 and 257 where the
credentials directory falls back to ACLs the kernel or container does not
support. Tested on Debian 12 by `test/systemd/systemd-test.sh` (CI job
`systemd`).
