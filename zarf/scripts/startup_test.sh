#!/usr/bin/env bash
# Exercise local degraded startup without starting containers or displaying credentials.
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
