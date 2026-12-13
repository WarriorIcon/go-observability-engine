#!/usr/bin/env bash
# Dispatch Make targets to the Go checks or the matching Docker Compose workflow.
set -euo pipefail
cd "$(dirname "$0")/../.."
action=${1:-status}

unit() {
  local unformatted
  unformatted=$(gofmt -l cmd internal integration)
  if [[ -n $unformatted ]]; then
    echo "Run gofmt on: $unformatted" >&2
    return 1
  fi
  go mod verify

  # Query policy stays independent of HTTP, database clients and adapters.
  local deps pkg module
  module=$(go list -m -f '{{.Path}}')
  deps=$(go list -deps -f '{{.ImportPath}}' ./internal/{access,logsearch,incident})
  while read -r pkg; do
    case "$pkg" in
      "$module"/internal/access|"$module"/internal/logsearch|"$module"/internal/incident) ;;
      "$module"/*|net/http|net/http/*|database/sql|database/sql/*|github.com/lib/pq*)
        echo "Unexpected dependency in query policy: $pkg" >&2
        return 1 ;;
    esac
  done <<< "$deps"
  go vet ./...
  go test -race -count=1 ./...
}

case "$action" in
  unit) unit; exit ;;
  test) unit; source zarf/scripts/common.sh test ;;
  recovery) source zarf/scripts/common.sh recovery ;;
  bench|delivery) source zarf/scripts/common.sh bench ;;
  *)
    source zarf/scripts/common.sh demo
    source zarf/scripts/local.sh
    ;;
esac

case "$action" in
  up) start_local ;;
  links) show_links ;;
  traffic) run_traffic ;;
  demo) start_local; run_traffic ;;
  test)
    # Only this isolated, disposable project is removed by the test target.
    source zarf/scripts/startup_test.sh
    trap 'stop_workload || echo "Workload stop failed during cleanup." >&2; dc down --volumes --remove-orphans' EXIT
    stop_workload
    dc down --volumes --remove-orphans
    build
    docker run --rm --network none --user 0:0 --tmpfs /work -w /work -i \
      -v "$PWD/zarf/scripts/vm-runtime.sh:/runtime.sh:ro" \
      "go-observability-engine:$COMPOSE_PROJECT_NAME" sh < zarf/scripts/vm_runtime_test.sh
    start_workload
    [[ -z "$(dc ps -aq vector clickhouse)" ]]
    verify ColdStart
    start_observability
    verify Ready
    verify Retention
    verify Controls
    verify LoggingResumed
    verify Smoke
    traffic drive -duration 3s -fault-every 5
    traffic load -requests 11 -rps 50 -fault-every 5
    permissions=$(dc exec -T postgres-alpha psql -U postgres -d shortener -Atqc "SELECT has_table_privilege('probe','links','SELECT')")
    [[ $permissions == f ]]
    : > "$lab_dir/reports/seeded"
    : > "$lab_dir/reports/replaced"
    verify Continuity &
    checker=$!
    until [[ -s "$lab_dir/reports/seeded" ]]; do
      kill -0 "$checker" 2>/dev/null || { wait "$checker"; exit 1; }
      sleep .25
    done
    dc up -d --no-deps --force-recreate --wait --wait-timeout 45 url-shortener-alpha
    echo ready > "$lab_dir/reports/replaced"
    wait "$checker"
    ;;
  recovery)
    export VM_SCRAPE_FILE="$PWD/$lab_dir/scrape.yml"
    cp zarf/compose/victoria/scrape.yml "$VM_SCRAPE_FILE"
    build
    start
    verify Ready
    source zarf/scripts/recovery.sh
    ;;
  bench|delivery) source zarf/scripts/bench.sh ;;
  smoke) verify Ready; verify Smoke ;;
  credentials) credentials ;;
  ops) dc up -d grafana; echo "Grafana (admin) $GRAFANA_DASHBOARD_URL" ;;
  status)
    docker ps -a --filter "label=com.docker.compose.project=$COMPOSE_PROJECT_NAME" \
      --format 'table {{.Names}}\t{{.Image}}\t{{.Status}}\t{{.Ports}}'
    ;;
  down) stop_workload; dc down ;;
  reset)
    read -r -p "Delete only goobs-demo database volumes? Type goobs-demo to confirm: " answer
    [[ "$answer" == goobs-demo ]] || exit 1
    stop_workload
    dc down --volumes
    echo "Database volumes reset. Existing credentials and run reports were kept."
    ;;
  *) echo "Unknown action. Try make help." >&2; exit 2 ;;
esac
