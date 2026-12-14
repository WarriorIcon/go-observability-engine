#!/usr/bin/env bash
# Select the Compose project, load or create its credentials and define shared run commands.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
case "$1" in
  demo) port=18080 ;;
  test) port=18081 ;;
  shared) port=18080 ;;
  shared-test) port=18086 ;;
  recovery) port=18082 ;;
  bench) port=18083 ;;
  *) echo "Unknown project: $1" >&2; exit 2 ;;
esac
scope=$1
lab_dir=".lab/$scope"
settings="$lab_dir/settings.env"
umask 077
mkdir -p "$lab_dir/reports"
if [[ ! -s "$settings" ]]; then
  tmp=$(mktemp "$lab_dir/settings.XXXXXX")
  for key in ALICE_PASSWORD BEN_PASSWORD ALPHA_ADMIN BETA_ADMIN ALPHA_APP BETA_APP ALPHA_PROBE BETA_PROBE CH_ADMIN CH_READER CH_WRITER GRAFANA_PASSWORD DEMO_TOKEN; do
    secret=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
    [[ ${#secret} == 48 ]]
    echo "$key=$secret" >> "$tmp"
  done
  mv "$tmp" "$settings"
fi
export LAB_UID="$(id -u)" LAB_GID="$(id -g)" LAB_PORT="$port" LAB_DIR="$lab_dir"
export COMPOSE_PROJECT_NAME="goobs-$scope"
base="http://127.0.0.1:$port"
compose_options=()
dc() { docker compose --env-file "$settings" -f zarf/compose/compose.yaml "${compose_options[@]}" -p "$COMPOSE_PROJECT_NAME" "$@"; }
traffic() { dc run --rm -T --no-deps traffic "$@"; }
verify() {
  local test=$1
  shift
  if [[ "$test" == Ready ]]; then
    # The delayed live window can still refer to a previous container.
    local latest
    latest=$(dc ps -q url-shortener-alpha url-shortener-beta | xargs docker inspect --format '{{.State.StartedAt}}' | sort | tail -1)
    set -- "-latest-start=$latest" "$@"
  fi
  dc run --rm -T --no-deps check "-test.run=^Test$test$" "$@"
}
build() { dc build logapi; }
# Keep redirects available even if pulling or starting the telemetry services fails.
start_workload() { dc up -d --wait --wait-timeout 120 url-shortener-alpha url-shortener-beta; }
start_observability() { dc up -d --wait --wait-timeout 120 clickhouse vector victoriametrics logapi "$@"; }
start() { start_workload && start_observability; }
# Allow senders to drain while Vector and ClickHouse are still running.
stop_workload() { dc stop -t 20 url-shortener-alpha url-shortener-beta; }
credentials() {
  echo "Private demo passwords. Do not publish this output."
  grep -E '^(ALICE|BEN|GRAFANA)_PASSWORD=' "$settings"
}
