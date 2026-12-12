-- Runs once when the Postgres container initializes (docker-entrypoint-initdb.d)
-- and in integration tests, as the superuser from POSTGRES_USER against
-- POSTGRES_DB. Creates the cocon roles (ADR 0004, ADR 0014, ADR 0019). Change the
-- passwords outside local development.
--
--   cocon_owner  owns the schema, runs migrations. Not a superuser, so it is
--                subject to FORCE ROW LEVEL SECURITY like everyone else.
--   cocon_app    the application. Subject to RLS.
--   cocon_queue  NOLOGIN, BYPASSRLS. Owns only the SECURITY DEFINER functions
--                that claim and sweep node runs across tenants. BYPASSRLS is
--                not inherited through membership, so cocon_owner stays bound.
CREATE ROLE cocon_owner LOGIN PASSWORD 'cocon_owner' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
CREATE ROLE cocon_app   LOGIN PASSWORD 'cocon_app'   NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
CREATE ROLE cocon_queue NOLOGIN NOSUPERUSER BYPASSRLS NOCREATEDB NOCREATEROLE;

-- The owner must be able to hand the queue functions to cocon_queue.
GRANT cocon_queue TO cocon_owner;

ALTER SCHEMA public OWNER TO cocon_owner;

-- cocon_auth   NOLOGIN, BYPASSRLS. Owns only the SECURITY DEFINER function
--              that resolves an API token hash to its tenant and user before
--              a tenant context exists (ADR 0019).
CREATE ROLE cocon_auth NOLOGIN NOSUPERUSER BYPASSRLS NOCREATEDB NOCREATEROLE;
GRANT cocon_auth TO cocon_owner;
