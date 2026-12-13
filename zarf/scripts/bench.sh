#!/usr/bin/env bash
# Run isolated batch-size trials, then measure Beta's search latency as Alpha's traffic increases.
if [[ "${COMPOSE_PROJECT_NAME:-}" != goobs-bench || "${lab_dir:-}" != .lab/bench ]]; then
  echo "Refusing to run benchmark outside goobs-bench" >&2
  exit 2
fi
bench_reset() {
  [[ "$COMPOSE_PROJECT_NAME" == goobs-bench && "$lab_dir" == .lab/bench ]] || return 2
  dc down --volumes --timeout 10
}

bench_wait_vector() {
  for _ in {1..30}; do
    if dc exec -T logapi wget -q -T 2 -O /dev/null http://vector:9600/metrics; then
      return
    fi
    sleep 1
  done
  dc logs --tail=20 vector >&2
  return 1
}

series="bench-$(date -u +%Y%m%dT%H%M%S)-$$"
warm=5 duration=60 drain=60 quick=false
if [[ "${LAB_QUICK:-0}" == 1 ]]; then
  warm=1 duration=5 drain=3 quick=true
  echo "Short run only. Repeat with the full load and drain intervals before choosing a batch size."
fi
echo "Benchmark reports in $lab_dir/reports/$series-*"
build
{
  docker info --format 'Docker {{.ServerVersion}}, {{.Architecture}}, {{.NCPU}} CPUs, {{.MemTotal}} bytes'
  dc config --images | sort -u
} > "$lab_dir/reports/$series-host.txt"

trap bench_reset EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export BATCH_SECONDS=1
for round in 1 2; do
  for limit in 50 500; do
    trial="$series-$round-$limit"
    echo "Trial $trial, $duration seconds of traffic then $drain seconds of drain"
    bench_reset
    export BATCH_EVENTS="$limit"
    # No shorteners means no heartbeat or unrelated inserts in this sink.
    dc up -d --wait --wait-timeout 120 postgres-alpha postgres-beta clickhouse vector logapi
    bench_wait_vector
    traffic bench -run-id "$trial-warm" -duration "${warm}s" -seed "$round"
    # The client waits for all acknowledgements. Allow an extra two flush periods.
    sleep 2
    traffic bench -run-id "$trial" -duration "${duration}s" -seed "$round"
    sleep "$drain"
    verify Bench -bench-id "$trial" -bench-batch "$limit" -bench-quick="$quick"
  done
done

# Separate workload. Change only Alpha's redirect rate. Beta's search rate stays fixed.
bench_reset
export BATCH_EVENTS=50 BATCH_SECONDS=0.5
start
bench_wait_vector
traffic drive -run-id "$series-prime" -duration "${warm}s"
for rate in 10 100; do
  trial="$series-alpha-$rate"
  traffic drive -run-id "$trial" -duration "${duration}s" -rps "$rate" \
    -beta-rps 10 -beta-search-rps 2 -allow-errors
  for project in alpha beta; do
    dc exec -T "url-shortener-$project" wget -qO- http://127.0.0.1:8080/metrics > "$lab_dir/reports/$trial-$project.prom"
  done
  dc exec -T logapi wget -qO- http://127.0.0.1:9090/metrics > "$lab_dir/reports/$trial-logapi.prom"
done
verify Bench -bench-id "$series" -bench-quick="$quick"
echo "Comparison written to $lab_dir/reports/$series-comparison.json"
