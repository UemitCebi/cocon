#!/bin/sh
# Restores a backup made by the backup service into this Compose project:
#
#   ./restore.sh backups/cocon-20270101T030000Z.dump
#
# Stops the cocon services, replaces the database and the binary data with the
# backup, runs migrations (a backup from an older version is upgraded) and
# starts everything again. The roles and their passwords are not part of the
# dump: on a new server run ./init.sh and `docker compose up -d postgres`
# first, with the same .env and secrets/ as the old one (the master key must
# match, or stored credentials cannot be decrypted).
set -eu
cd "$(dirname "$0")"
dump=${1:?usage: ./restore.sh backups/cocon-<timestamp>.dump}
blobs="${dump%.dump}-blobs.tar.gz"
[ -f "$dump" ] || { echo "no such file: $dump" >&2; exit 1; }
[ -f "$blobs" ] || { echo "no such file: $blobs" >&2; exit 1; }
case "$dump" in backups/*|./backups/*) ;; *) echo "restore from the backups/ directory of this bundle" >&2; exit 1 ;; esac

docker compose stop caddy api worker scheduler backup
docker compose up -d --wait postgres
docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U postgres -d postgres \
	-c "DROP DATABASE IF EXISTS cocon WITH (FORCE)" -c "CREATE DATABASE cocon"
docker compose exec -T postgres pg_restore --exit-on-error -U postgres -d cocon < "$dump"
docker compose --profile tools run --rm --no-deps -T tools \
	-c "rm -rf /data/blobs/* && tar -C /data -xzf /backups/$(basename "$blobs")"
docker compose up -d
echo "restored $dump"
