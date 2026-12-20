#!/bin/sh
# Backs up the cocon database (pg_dump custom format) and the binary data
# (blob directory) every BACKUP_INTERVAL_HOURS into /backups, and deletes
# backups older than BACKUP_KEEP_DAYS. Runs in the postgres image; the first
# backup is taken at start; `sh /cocon/backup.sh once` takes one now.
# Restore with restore.sh. Copy /backups off the
# server: a backup on the same disk does not survive losing the disk.
set -eu
interval=$(( ${BACKUP_INTERVAL_HOURS:-24} * 3600 ))
keep=${BACKUP_KEEP_DAYS:-14}

backup() {
	ts=$(date -u +%Y%m%dT%H%M%SZ)
	tmp="/backups/.cocon-$ts"
	if pg_dump --format=custom --file="$tmp.dump" && tar -C /data -czf "$tmp-blobs.tar.gz" blobs; then
		mv "$tmp.dump" "/backups/cocon-$ts.dump"
		mv "$tmp-blobs.tar.gz" "/backups/cocon-$ts-blobs.tar.gz"
		echo "backup cocon-$ts done"
	else
		echo "backup cocon-$ts FAILED" >&2
		rm -f "$tmp.dump" "$tmp-blobs.tar.gz"
		return 1
	fi
	find /backups -maxdepth 1 -name 'cocon-*' -mtime "+$keep" -print -delete
}

until pg_isready -q; do sleep 2; done
# `backup.sh once` takes one backup and exits:
#   docker compose exec backup sh /cocon/backup.sh once
if [ "${1:-}" = once ]; then
	backup
	exit
fi
while :; do
	backup || true
	sleep "$interval"
done
