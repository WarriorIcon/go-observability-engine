#!/bin/sh
# Provision only the independent probe. The shared image owns the application role and table.
set -eu
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" --set=probe_password="$PROBE_PASSWORD" <<'SQL'
CREATE ROLE probe LOGIN PASSWORD :'probe_password';
GRANT CONNECT ON DATABASE shortener TO probe;
SQL
