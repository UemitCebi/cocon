#!/bin/sh
# Test setup that mirrors a managed Postgres service (ADR 0047): the database
# is owned by an admin role with CREATEROLE but without SUPERUSER or
# BYPASSRLS, and that admin creates cocon's roles with deploy/postgres/roles.psql
# (copied to /cocon/roles.psql). Passwords equal the role names in tests.
set -eu
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
  -c "CREATE ROLE cocon_admin LOGIN PASSWORD 'cocon_admin' CREATEROLE" \
  -c "ALTER DATABASE \"$POSTGRES_DB\" OWNER TO cocon_admin"
psql -v ON_ERROR_STOP=1 --username cocon_admin --dbname "$POSTGRES_DB" \
  -v owner_password=cocon_owner -v app_password=cocon_app \
  -f /cocon/roles.psql
