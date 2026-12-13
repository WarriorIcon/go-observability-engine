#!/bin/sh
# Create the links table and separate PostgreSQL roles for the shortener and the probe on first use.
set -eu
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" --set=app_password="$APP_PASSWORD" --set=probe_password="$PROBE_PASSWORD" <<'SQL'
CREATE ROLE app LOGIN PASSWORD :'app_password';
CREATE ROLE probe LOGIN PASSWORD :'probe_password';
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
CREATE TABLE links (code text PRIMARY KEY, destination text NOT NULL);
REVOKE ALL ON links FROM PUBLIC;
GRANT SELECT, INSERT ON links TO app;
GRANT CONNECT ON DATABASE shortener TO probe;
SQL
