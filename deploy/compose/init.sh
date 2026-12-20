#!/bin/sh
# Prepares this bundle for its first start: writes .env (from .env.example,
# with the domain and generated passwords) and secrets/master_key. Run once:
#
#   ./init.sh cocon.example.com
#
# It never overwrites an existing .env or master key.
set -eu
cd "$(dirname "$0")"
domain=${1:?usage: ./init.sh <domain>   (e.g. cocon.example.com, or localhost to try it out)}

if [ -e .env ]; then
	echo ".env exists; not overwriting it (delete it first to start over)" >&2
	exit 1
fi
if [ -e secrets/master_key ]; then
	echo "secrets/master_key exists; not overwriting it: it decrypts every stored credential" >&2
	exit 1
fi

# Hex passwords: safe inside database URLs without escaping.
password() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }

umask 077
mkdir -p secrets backups
head -c 32 /dev/urandom | base64 | tr -d '\n' > secrets/master_key
# Empty unless a rotation is in progress (rotate-master-key.sh).
: > secrets/master_key_previous
# The files are bind-mounted into the containers, which run as uid 65532; the
# directory (700) keeps other users on this host out.
chmod 644 secrets/master_key secrets/master_key_previous

sed -e "s|^COCON_DOMAIN=.*|COCON_DOMAIN=$domain|" \
	-e "s|^POSTGRES_PASSWORD=.*|POSTGRES_PASSWORD=$(password)|" \
	-e "s|^COCON_OWNER_PASSWORD=.*|COCON_OWNER_PASSWORD=$(password)|" \
	-e "s|^COCON_APP_PASSWORD=.*|COCON_APP_PASSWORD=$(password)|" \
	.env.example > .env

cat <<MSG
Wrote .env and secrets/master_key. Back up both, separately from the server.

Next:
  docker compose up -d
  docker compose run --rm api admin bootstrap --tenant <your-team> --email <you@example.com>
MSG
