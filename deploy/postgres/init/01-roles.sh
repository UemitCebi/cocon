#!/bin/sh
# Runs once when the Postgres container initializes (docker-entrypoint-initdb.d),
# as POSTGRES_USER against POSTGRES_DB. Creates cocon's roles with
# deploy/postgres/roles.psql, which the Compose file mounts at
# /cocon/roles.psql. The fallback passwords are for local development only;
# production sets COCON_OWNER_PASSWORD and COCON_APP_PASSWORD.
set -eu
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
  -v owner_password="${COCON_OWNER_PASSWORD:-cocon_owner}" \
  -v app_password="${COCON_APP_PASSWORD:-cocon_app}" \
  -f /cocon/roles.psql
