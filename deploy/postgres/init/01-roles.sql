-- Runs once when the Postgres container initializes (docker-entrypoint-initdb.d)
-- and in integration tests. The superuser from POSTGRES_USER owns the schema and
-- runs migrations; the application connects as cocon_app, which is subject to
-- row-level security (ADR 0004). Change the password outside local development.
CREATE ROLE cocon_app LOGIN PASSWORD 'cocon_app' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
