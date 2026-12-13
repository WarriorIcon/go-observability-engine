# Operator runbook

Run commands from the repository root in Bash. The scripts choose the Compose file, project name, host port and per-project credentials. The first run creates a private settings file in `.lab/<scope>/`. Do not share that file, the passwords printed by `make up` or `make credentials`, raw container environments or resolved Compose configuration. Keep the settings with the volumes they initialize.

## Check the demo

`make up` builds the Go image, starts the nine services and prints the [browser links](../README.md#start-locally). The local launcher adds [local.yaml](../zarf/compose/local.yaml) and enables the Grafana profile. It prints passwords only in an interactive terminal outside CI. Use `SHOW_PASSWORDS=0 make up` to suppress password output for that invocation. It leaves authentication and existing terminal scrollback unchanged. Use `make links` to see just the URLs.

Open a shortener, create a link to `https://www.google.com/` and follow it. Only the redirect increments the request counter. At startup the first full metrics window takes about 85 seconds. After that, allow roughly 15 seconds for a new redirect to appear, including the live delay. The visible dashboard refreshes automatically every five seconds. Ports 18084 and 18085 publish the two browser handlers. Internal metrics and synthetic fault injection stay on the Compose network.

Run `make traffic` once per incident. The command waits for coverage, runs the workload, verifies both projects and prints links to the same minute for Alpha and Beta. Avoid extra manual requests during measured runs. The project dashboard also lists completed UTC minutes with 5xx responses from the last 24 hours. A **Pin this minute** link preserves the exact end time for later investigation. Use **Back to live** to resume. A missing history entry may indicate a gap in metrics. The replay links printed after the run cover the entire injected fault even when it straddles a clock boundary.

In Grafana, compare the two shortener error panels with **Waiting events**. A brief queue spike that drains shows events waiting for delivery. Watch for growing queue age, persistent backlog or rejections. A 503 can be delivered successfully as a log event while the database probe remains healthy. Widen the Grafana time range to see an older run. No notification rules are configured.

The previous `make demo` command still combines startup and traffic. `make ops` remains available to start Grafana alone.

```bash
make status
make credentials
curl -i -u alice 'http://127.0.0.1:18080/v1/projects/alpha/incident?service=shortener'
curl -i -u alice 'http://127.0.0.1:18080/v1/projects/beta/logs?service=shortener'
```

Enter Alice’s generated password when curl prompts. Expect 200 once the stack has warmed and 403 for the second request. Use a separate private browser session to sign in as Ben. To inspect a deployment, use `/v1/projects/alpha/logs?service=shortener&deployment=blue`. To look up a single event, use `/v1/projects/alpha/logs/{event_id}?service=shortener`. Search and lookup default to the last 15 minutes. Supply RFC 3339 `start` and `end` for a past interval of at most 15 minutes. Incident history accepts an `end` between ten seconds and 24 hours ago.

A known zero count has no denominator. A null total means missing coverage. An empty examples list means the search completed. Null examples mean the log read failed. A healthy probe reports successful statistics collection from Vector’s network position. It cannot verify that the application has a working connection or the right privileges.

| Symptom | First check | Next action |
| --- | --- | --- |
| Incident returns 503 | Compare private metrics and log readiness. Check Docker and disk capacity. | Restore one reader. Confirm a partial 200 before expecting both paths to recover. |
| Missing counters | Read the last scrape, target status and raw sample timestamps. | Wait for a complete minute after a restart. A detected reset or a gap over 15 seconds invalidates that window. |
| Failed probe | Compare the exporter scrape, original probe age and application errors. | Check the probe login, view compatibility and connectivity. Check PostgreSQL’s start time to prove a restart. |
| Delayed logs | Check queue age, queue depth and worker outcomes. | Inspect Vector errors and ClickHouse write latency, active parts, merges and free space. Keep client timings and the current incident JSON. |
| 429 or slow searches | Compare concurrent reads per project and API p95. | Inspect query cost before adding readers. A global write bottleneck calls for a different fix. |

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

- `make test` uses **goobs-test** on 18081. It resets only the test volumes. It checks an idle minute, 404s, project denials, duplicate IDs, source labels, database privileges and a replacement shortener.
- `make recovery` uses **goobs-recovery** on 18082. It interrupts only this stack. Compare the probe failure with a failed exporter scrape. Inspect the metrics-only, logs-only and both-down captures. Check the sender ledger against client IDs and the stored ID set at 60 and 120 seconds after traffic ends. The longer pause is expected to overflow the application queue.
- `make bench` uses **goobs-bench** on 18083. It resets only its own volumes between trials. Read the comparison JSON with its host record and measured trial files. Use the reported offered load, insert counts and all sampled IDs. A missing observation still counts against the visibility target.
- `LAB_QUICK=1 make bench` and `LAB_QUICK=1 make recovery` shorten the measurement and drain intervals. Keep their results separate from full trials.

If an interrupted run leaves services behind, inspect the named project before cleanup. For example, `(source zarf/scripts/common.sh recovery; dc ps -a)`. To stop only that project, run `(source zarf/scripts/common.sh recovery; dc down)`. To stop the demo and Grafana while preserving the database volumes, use `make down`. To intentionally discard only the demo database volumes, run `make reset` and identify the project when prompted. Reports and settings remain on disk.

Keep `.lab` private and archive or remove local run reports when you are finished. Log events expire by a 48-hour ClickHouse TTL and VictoriaMetrics uses seven-day retention. Cleanup is asynchronous. The run reports are separate files without an automatic expiry.
