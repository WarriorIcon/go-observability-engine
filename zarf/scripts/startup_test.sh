#!/usr/bin/env bash
# Exercise local startup and traffic dispatch without starting containers or displaying credentials.
# Sourced by the test launcher after common.sh defines both startup phases.
(
  source zarf/scripts/local.sh
  SHOW_PASSWORDS=0
  base=http://127.0.0.1:18081
  build() { :; }
  dc() {
    case "$*" in
      *"url-shortener-alpha url-shortener-beta") return 0 ;;
      *) return 1 ;;
    esac
  }
  if output=$(start_local 2>&1); then
    echo "A telemetry failure must fail the full-stack command." >&2
    exit 1
  fi
  [[ "$output" == *":18084/"* && "$output" == *":18085/"* && "$output" == *"Observability"* &&
     "$output" != *"/incident?"* && "$output" != *"PASSWORD="* ]]
)

# Check that only explicit options override the verified demo.
(
  source zarf/scripts/local.sh
  unset REQUESTS RPS FAULT_EVERY
  action=traffic
  dc() {
    if [[ $1 == ps || $1 == config ]]; then echo shortener; fi
  }
  verify() { echo "checking $1"; }
  traffic() { echo "runner $*"; }
  lab_dir=$(mktemp -d)
  trap 'rm -f "$lab_dir"/reports/demo-*-client.log; rmdir "$lab_dir/reports" "$lab_dir"' EXIT
  mkdir "$lab_dir/reports"
  output=$(run_traffic)
  [[ $output == *"checking Ready"* && $output == *"checking Demo"* ]]
  output=$(REQUESTS=100000 RPS=200 FAULT_EVERY=0 run_traffic)
  [[ $output == *"runner load -requests 100000 -rps 200 -fault-every 0"* && $output != *"checking"* ]]
  output=$(RPS=25 run_traffic)
  [[ $output == *"runner load -rps 25"* ]]
  if REQUESTS=10,000 run_traffic >/dev/null 2>&1; then exit 1; fi
)
