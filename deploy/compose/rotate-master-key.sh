#!/bin/sh
# Rotates the credential master key without downtime (ADR 0048):
#
#   ./rotate-master-key.sh
#
#   1. writes a new secrets/master_key; the old key goes to
#      secrets/master_key_previous and to secrets/master_key.<UTC time>.old
#   2. restarts api, worker and scheduler, which now read both keys
#   3. runs `cocon admin rotate-master-key`: every tenant key is re-wrapped
#      with the new key (credentials themselves are not re-encrypted)
#   4. empties secrets/master_key_previous and restarts them again
#
# Credentials keep working throughout. If step 3 fails, nothing is lost: both
# keys stay configured; fix the cause and run
#   docker compose run --rm api admin rotate-master-key
# then continue with step 4 by hand (see docs/guides/deployment.md).
#
# Keep secrets/master_key.*.old as long as you keep backups taken before the
# rotation: restoring one needs the key it was taken with.
set -eu
cd "$(dirname "$0")"
[ -s secrets/master_key ] || { echo "secrets/master_key is missing; run ./init.sh first" >&2; exit 1; }
if [ -s secrets/master_key_previous ]; then
	echo "secrets/master_key_previous is not empty: a rotation is already in progress." >&2
	echo "Finish it: docker compose run --rm api admin rotate-master-key, then empty that file and restart." >&2
	exit 1
fi

restart() { docker compose up -d --no-deps --force-recreate --wait api worker scheduler; }

umask 077
stamp=$(date -u +%Y%m%dT%H%M%SZ)
cp secrets/master_key "secrets/master_key.$stamp.old"
# Rewrite in place (cat >, not mv): the files stay the ones Compose mounts.
cat secrets/master_key > secrets/master_key_previous
head -c 32 /dev/urandom | base64 | tr -d '\n' > secrets/master_key
echo "New master key written; the old one is in secrets/master_key.$stamp.old."

echo "Restarting cocon with both keys"
restart
echo "Re-wrapping tenant keys"
docker compose run --rm -T api admin rotate-master-key
: > secrets/master_key_previous
echo "Restarting cocon with the new key only"
restart
echo "Master key rotated. Back up secrets/master_key now; keep secrets/master_key.$stamp.old with the older backups."
