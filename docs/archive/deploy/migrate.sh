#!/bin/sh
# Database bootstrap v1 only. Append numbered migrations before changing schema.sql.
set -eu
export PGHOST=postgres PGDATABASE=assistant PGUSER=postgres PGCONNECT_TIMEOUT=5
export PGPASSWORD="$(cat /run/secrets/admin)"
export APP_PW="$(cat /run/secrets/app_db)"
export BROKER_PW="$(cat /run/secrets/broker_db)"
export WORK_PW="$(cat /run/secrets/work_db)"
export QUEUE_PW="$(cat /run/secrets/queue_db)"
export DUMP_PW="$(cat /run/secrets/dump_db)"
: "${PGPASSWORD:?}" "${APP_PW:?}" "${BROKER_PW:?}" "${WORK_PW:?}" "${QUEUE_PW:?}" "${DUMP_PW:?}"
export SCHEMA_SHA="$(sha256sum /bootstrap/schema.sql | cut -d ' ' -f1)"
psql -X -v ON_ERROR_STOP=1 <<'SQL'
SELECT pg_advisory_lock(811921);
\getenv sha SCHEMA_SHA
SELECT to_regclass('assistant.schema_versions') IS NULL AS fresh \gset
\if :fresh
  \i /bootstrap/schema.sql
\endif
SELECT EXISTS (SELECT 1 FROM assistant.schema_versions WHERE version = 1 AND checksum IS NOT NULL AND checksum <> :'sha') AS drift \gset
\if :drift
  DO $$ BEGIN RAISE EXCEPTION 'schema.sql changed, supply a new migration'; END $$;
\endif
BEGIN;
SET LOCAL log_statement = 'none';
SET LOCAL log_min_error_statement = 'panic';
\getenv app APP_PW
\getenv broker BROKER_PW
\getenv work WORK_PW
\getenv queue QUEUE_PW
\getenv dump DUMP_PW
SELECT format('CREATE ROLE %I LOGIN PASSWORD %L IN ROLE %I', username, pw, role_name)
FROM (VALUES ('app_login', :'app', 'assistant_app'), ('broker_login', :'broker', 'assistant_broker'),
             ('work_login', :'work', 'assistant_worker'), ('queue_login', :'queue', 'assistant_queue'),
             ('dump_login', :'dump', 'pg_read_all_data')) AS s(username,pw,role_name)
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname=username) \gexec
REVOKE ALL ON DATABASE assistant FROM PUBLIC;
GRANT CONNECT ON DATABASE assistant TO app_login,broker_login,work_login,queue_login,dump_login;
ALTER DATABASE assistant SET search_path TO assistant,public;
UPDATE assistant.schema_versions SET checksum=:'sha' WHERE version=1 AND checksum IS NULL;
COMMIT;
SELECT pg_advisory_unlock(811921);
SQL
