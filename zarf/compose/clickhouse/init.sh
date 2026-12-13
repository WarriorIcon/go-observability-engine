#!/bin/sh
# Create the ClickHouse event table and separate accounts for Vector writes and API reads.
set -eu
# Passwords are generated as hex by the stack launcher.
clickhouse-client --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" --multiquery <<SQL
CREATE DATABASE IF NOT EXISTS lab;
CREATE TABLE IF NOT EXISTS lab.events (
    ts DateTime64(3, 'UTC'),
    project_id LowCardinality(String),
    service LowCardinality(String),
    run_id String, event_id String, request_id String,
    deployment_id LowCardinality(String), replica_id LowCardinality(String),
    kind LowCardinality(String), reason LowCardinality(String),
    status Nullable(UInt16), payload String DEFAULT ''
) ENGINE = MergeTree
ORDER BY (project_id, service, ts, event_id)
TTL toDateTime(ts) + INTERVAL 48 HOUR;
CREATE USER IF NOT EXISTS reader IDENTIFIED WITH sha256_password BY '$READER_PASSWORD' SETTINGS readonly=2;
CREATE USER IF NOT EXISTS writer IDENTIFIED WITH sha256_password BY '$WRITER_PASSWORD';
GRANT SELECT ON lab.events TO reader;
GRANT INSERT ON lab.events TO writer;
SQL
