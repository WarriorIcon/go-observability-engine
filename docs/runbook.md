# Operator runbook

Run commands from the repository root in Bash. The scripts choose the Compose file, project name, host port and per-project credentials. The first run creates a private settings file in `.lab/<scope>/`. Do not share that file, the passwords printed by `make up` or `make credentials`, raw container environments or resolved Compose configuration. Keep the settings with the volumes they initialize.

## Check the demo

`make up` builds the Go image and prints [shortener links](../README.md#start-locally) once both apps pass their database checks. Dashboard and API links follow when the five monitoring services start.

If monitoring fails to start, `make up` returns an error and leaves the shorteners running. Redirects can succeed without a stored log. Check `make status`, fix the failed service and retry `make up`.

The [launcher](../zarf/scripts/local.sh) prints passwords only in interactive terminals outside CI. `SHOW_PASSWORDS=0 make up` hides passwords for that run. Authentication and terminal scrollback stay unchanged. Use `make links` for URLs alone.

Create a link to `https://www.google.com/` and follow it. Only the redirect increments the counter. The first full window takes about 85 seconds. Allow roughly 15 seconds for later redirects. The [browser ports](../zarf/compose/local.yaml) expose neither metrics nor fault injection.

`make traffic` waits for coverage, runs one incident and verifies both projects. Avoid manual requests during the run. Its replay links span the entire fault, even across a clock boundary.

To send an exact number of redirect attempts, run `make traffic REQUESTS=600 RPS=100`. The two app instances split the total, with Alpha taking the first and any odd extra request. Creating the initial links is separate. The default rate is 100 combined requests/s. Omitting the count schedules one minute at the chosen rate. The custom mode permits 1–1,000 requests/s for up to one hour. Supply whole numbers without commas. It starts immediately, so a fresh stack can show partial metrics. Avoid overlapping workloads.

Custom traffic fails every fifth Alpha request throughout the run. Set `FAULT_EVERY=0` for healthy traffic or `FAULT_EVERY=N` to fail every Nth Alpha request. Check the terminal for planned vs unexpected responses and client p95. This command does not perform ID reconciliation. Use the [delivery test](#interpret-a-delivery-trial) to investigate lost events.

The live page refreshes every five seconds. Open a log to pause or choose **Pin this minute** to freeze the window. **Back to live** resumes updates. A network failure leaves the previous report visible with a warning. History lists sampled 5xx minutes over 24 hours. Gaps can hide failures.

In Grafana, compare the two shortener error panels with **Waiting events**. A brief queue spike that drains shows events waiting for delivery. Watch for growing queue age, persistent backlog or rejections. A 503 can be delivered successfully as a log event while the database probe remains healthy. Widen the Grafana time range to see an older run. No notification rules are configured.

The previous `make demo` command still combines startup and traffic. `make ops` remains available to start Grafana alone.

```bash
make status
make credentials
curl -i -u alice 'http://127.0.0.1:18080/v1/projects/alpha/incident?service=shortener'
curl -i -u alice 'http://127.0.0.1:18080/v1/projects/beta/logs?service=shortener'
```

Enter Alice’s generated password when curl prompts. Expect 200 once the stack has warmed and 403 for the second request. Use a separate private browser session to sign in as Ben. To inspect a deployment, use `/v1/projects/alpha/logs?service=shortener&deployment=blue`. To look up a single event, use `/v1/projects/alpha/logs/{event_id}?service=shortener`. Search and lookup default to the last 15 minutes. Supply RFC 3339 `start` and `end` for a past interval of at most 15 minutes. Incident history accepts an `end` between ten seconds and 24 hours ago.

Read `partial` even after HTTP 200. A zero total has no error rate. A null total means the count is unknown. A 5xx in the logs can fall after the last scrape, so inspect the example even when the sampled rate is zero.

`logs.state` describes heartbeat freshness. A separate query returns `logs.examples`. An empty list means no matches. A null result means the query failed. Check `logs.examples_reason`. A passing database probe verifies only Vector’s connection.

| Symptom | First check | Next action |
| --- | --- | --- |
| Incident returns 503 | Compare private metrics and log readiness. Check Docker and disk capacity. | Restore one reader. Confirm a partial 200 before expecting both paths to recover. |
| Missing counters | Read the last scrape, target status and raw sample timestamps. | Wait for a complete minute after a restart. A detected reset or a gap over 15 seconds invalidates that window. |
| Failed probe | Compare the exporter scrape, original probe age and application errors. | Check the probe login, view compatibility and connectivity. Check PostgreSQL’s start time to prove a restart. |
| Delayed logs | Check queue age, queue depth and worker outcomes. | Inspect Vector errors and ClickHouse write latency, active parts, merges and free space. Keep client timings and the current incident JSON. |
| 429 or slow searches | Compare concurrent reads per project and API p95. | Inspect query cost before adding readers. A global write bottleneck calls for a different fix. |

## Shared image preview

Use this path to validate an already-built local `go-url-shortener:local` image. The [bundled stack](../README.md#start-locally) remains the default. The preview needs Docker Compose 2.24.4 or later for overlay replacement and a local Docker daemon with the Fluentd logging driver. Run the commands in Bash on Linux or WSL 2. The test runner also uses `flock`.

```bash
docker image inspect go-url-shortener:local --format '{{.Id}}'
make test-shared
```

The test uses only `goobs-shared-test`. It starts with fresh volumes, verifies startup before Vector, repeats schema initialization with data present, checks grant boundaries and runs the full incident. It then stops Alpha's database, verifies the linked 503 events and the failed probe, restores the database, and interrupts Vector under load. It cleans up that test project's containers and volumes on exit. The test dashboard, apps, Grafana and log receiver use loopback ports 18086, 18087–18088, 13001 and 24226 respectively. Allow several minutes.

To explore interactively, stop the bundled demo first with `make down` if it is running.

```bash
make up SHORTENER_IMAGE=go-url-shortener:local
make traffic
make down
```

The two modes use the same browser links. `make traffic`, `make status`, `make links`, `make credentials`, `make smoke` and `make down` follow the selected running project. Shared smoke creates test links and one synthetic 503. Custom traffic flags still work. Large runs retain client timings and, in shared mode, both sets of event IDs in memory. Start with 600 attempts and check memory and disk usage before increasing the count. The original `make test`, `make recovery`, `make bench` and `make delivery` exercise the bundled path.

- The interactive preview uses `goobs-shared`, private settings in `.lab/shared` and Docker's log forwarder on 127.0.0.1:24225. Keep both modes local. The preview allows HTTP and HTTPS destinations for development. Never publish the demo ports or the unauthenticated log receiver.
- Each database starts with the local probe role. The image runs `/migrate` once per startup to create or validate its own role and schema. Existing bundled volumes are separate. Neither `make up` nor `make down` migrates or deletes existing links. Stop the preview, then run plain `make up` to return to the bundled stack.
- The customer report uses `metrics_source: "edge"` and a separate `application_metrics` object. A linked error contains `app_event_id`. Use `/v1/projects/alpha/logs?service=shortener-app` with Alice's login for the app stream. The ordinary `shortener` stream and the error-minute history reflect the edge.
- If counters advance but the heartbeat stalls, check that Docker can reach the loopback receiver. Inspect Grafana for producer drops and Vector errors. Only the verified incident compares the IDs of every expected event. The restart drill separately reports how many are still missing by its deadline.

The image is local and the launcher never publishes it. Before switching the default, require anonymous pull by immutable digest, both projects using the same tested digest, and a clean-checkout run of `make up` and `make traffic` without registry credentials.

## Standalone shortener

Use this optional target to test a deployment platform. The normal demo still starts with `make up`.

```bash
docker build -f zarf/docker/Dockerfile --target standalone -t shortener:local .
```

Supply `DATABASE_URL` through the runtime's secret configuration. The PostgreSQL database needs a table `links(code text PRIMARY KEY, destination text NOT NULL)` and an application role with schema usage and `SELECT` and `INSERT` on that table. The workload needs no credentials for the monitoring system. The [test configuration](../zarf/compose/standalone.yaml) uses a disposable database prepared by the demo.

| Interface | Contract |
| --- | --- |
| HTTP on port 8080 | `POST /links` with `{"destination":"https://example.com/docs"}`, then `GET /r/{code}` returns a 307 redirect. This API only permits HTTPS destinations on example.com. |
| Probes | `/healthz` checks the process. `/readyz` checks database connectivity. Creating and resolving a link also tests the schema and grants. |
| Metrics | Keep `/metrics` internal. It exposes redirect counts and local queue and write failures. |
| Logs | Each redirect has an `X-Event-ID` matching the JSON access record on stdout. The collector must supply trusted project and deployment metadata. A full queue can drop logs. |

The image starts `shortener -standalone` as a non-root user. It disables fault injection, demo headers, heartbeats, the delivery ledger and the local browser form. Only the shortener binary is included from the Go build.

Run `make test` to verify the boundary. The suite creates a link before starting Vector, stops the standalone container and replays its stdout through Alpha's Vector listener. Alice must find the exact event ID through the API and Ben must get a 404 from Beta. This one-event replay uses the host Docker CLI and gives the container no Docker socket access.

## Private diagnostics

```bash
# Use a subshell to keep the helpers local.
(
  source zarf/scripts/common.sh demo
  dc exec -T url-shortener-alpha wget -qO- http://127.0.0.1:8080/metrics
  dc exec -T logapi wget -qO- http://127.0.0.1:9090/metrics
  dc exec -T vector wget -qO- http://127.0.0.1:9598/metrics
  dc exec -T vector wget -qO- http://127.0.0.1:9600/metrics | head -40
  dc exec -T postgres-alpha psql -U postgres -d shortener -c 'SELECT pg_postmaster_start_time()'
  dc exec -T clickhouse sh -c 'clickhouse-client --user operator --password "$CLICKHOUSE_PASSWORD" --multiquery' <<'SQL'
SELECT database, table, count(), sum(rows) FROM system.parts WHERE active AND database='lab' GROUP BY database, table;
SELECT database, table, elapsed, progress FROM system.merges WHERE database='lab';
SELECT name, free_space, total_space FROM system.disks;
SELECT count(), sum(written_rows), quantile(0.95)(query_duration_ms) FROM system.query_log
WHERE user='writer' AND type='QueryFinish' AND query_kind='Insert' AND event_time >= now() - INTERVAL 5 MINUTE;
SQL
)
```

`make up` includes [the internal dashboard](http://127.0.0.1:13000/d/engine/engine) with the generated admin login. It reads VictoriaMetrics. If VictoriaMetrics is offline, use the direct diagnostics above. Operator reports under `.lab/<scope>/reports` survive a container outage. The entire system shares one host.

## Reproduce and recover

- `make test` uses **goobs-test** on 18081 and resets only its own volumes. It verifies redirects without Vector, missing offline IDs, fresh logs after recovery and VM report permissions. Other checks cover idle traffic, 404s, project denials, duplicates, labels, privileges and shortener replacement.
- `make recovery` uses **goobs-recovery** on 18082. It interrupts only this stack. Compare the probe failure with a failed exporter scrape. Inspect the metrics-only, logs-only and both-down captures. Check the sender ledger against client IDs and the stored ID set at 60 and 120 seconds after traffic ends. The longer pause is expected to overflow the application queue.
- `make bench` compares two synthetic batch caps at Vector, then sends real redirects at 10 and 100 Alpha requests/s. The comparison JSON separates the synthetic decision from the two customer workloads.
- `make delivery` measures the real redirect path at 500, 250 and 100 ms flush intervals in both orders. Short 10, 25, 50 and 200 requests/s checks explore overload. Both commands use **goobs-bench** on 18083 and reset its volumes. Run them separately, on a quiet host.
- Prefix `make bench`, `make delivery` or `make recovery` with `LAB_QUICK=1` for a wiring check. Only full trials support a tuning decision.

### Interpret a delivery trial

Read `.lab/bench/reports/<trial>-delivery.json` with the series host record. Command success means the measurements completed. Overload is intentional. Compare `full_trial` and `meets_targets` and check both projects.

1. Confirm the scheduled requests ran in the window with expected responses. Inspect maximum dispatch delay for bursts. Beta search p95 must stay at or below 500 ms. The warmed searches must contain correctly scoped rows.
2. Compare client IDs, sender outcomes and physical ClickHouse rows. Every access ID must arrive once, acknowledged, under the correct project and replica. Rejected, unknown, pending, duplicate or unexplained IDs fail the trial. The snapshot follows the final probe plus four seconds. A sender can still be waiting for its 35-second timeout. Recheck pending IDs before calling them lost.
3. Two IDs per project per second are sampled. At least 95% per project must be searchable within two seconds of dispatch. A miss counts against the target. Compare insert and merge counts, active parts and ClickHouse CPU for similar delivered workloads. The [results](results.md#redirect-delivery-under-load) explain the measurement windows.

To compare against the previous local setting, use `BATCH_SECONDS=0.5 make up` and repeat `make traffic`. Omit the override to restore the current default. Check for queue rejections after either change.

If an interrupted run leaves services behind, inspect the named project before cleanup. For example, `(source zarf/scripts/common.sh recovery; dc ps -a)`. To stop only that project, run `(source zarf/scripts/common.sh recovery && stop_workload && dc down)`. For the demo, `make down` stops the shorteners first so queued events can drain, then shuts down monitoring and preserves the database volumes. To intentionally discard only the demo database volumes, run `make reset` and identify the project when prompted. Reports and settings remain on disk.

## Disk use and retention

The two PostgreSQL databases hold short links. ClickHouse stores access events for 48 hours and VictoriaMetrics keeps seven days of samples. Raw test reports and sender records in `.lab` have no automatic expiry. Keep them private. Inspect space with `du -sh .lab/*/reports` and `docker system df -v` before running longer tests.

The [ClickHouse configuration](../zarf/compose/clickhouse/config.xml) disables stack-sample and processor profiling and keeps one day of query, part, text, metric, asynchronous metric and error logs. Query and part logs support the benchmarks. Expiry happens during [background merges](https://clickhouse.com/docs/reference/system-tables/overview), so it cannot enforce a hard byte limit.

**Upgrading an existing demo.** Run `make down` and `make up` once to reload the mounted configuration and rebuild the traffic program. This preserves data volumes. ClickHouse can leave old diagnostic tables under their original names or with a numeric suffix. These historical tables can retain space even after writes stop. Review sizes before deciding whether to remove any historical data. `make reset` also deletes customer links and incident history.

Inspect active table sizes without reading any event contents.

```bash
(
  source zarf/scripts/common.sh demo
  dc exec -T clickhouse clickhouse-client --user operator --query "
    SELECT database, table, formatReadableSize(sum(bytes_on_disk))
    FROM system.parts WHERE active AND database IN ('system', 'lab')
    GROUP BY database, table ORDER BY sum(bytes_on_disk) DESC LIMIT 15"
)
```
