# Start the local project, generate a repeatable incident or run the verification suites.
SHELL := /bin/bash
.DEFAULT_GOAL := help
commands := up traffic down links credentials status unit test test-shared smoke recovery bench delivery reset
.PHONY: help $(commands) demo ops

help:
	@echo "make up           Start both shorteners, incident dashboards and Grafana"
	@echo "make traffic      Run a verified Alpha incident and compare Beta"
	@echo "  make traffic REQUESTS=600 RPS=100   Custom total and rate across both apps"
	@echo "  make traffic RPS=200 FAULT_EVERY=0  One minute without injected errors"
	@echo "make down         Stop the local stack and keep its data"
	@echo "Inspect           make links | credentials | status"
	@echo "Verify            make unit | test | smoke | recovery"
	@echo "make test-shared  Verify a local go-url-shortener image in an isolated stack"
	@echo "make delivery     Measure redirect log delivery and search latency"
	@echo "make bench        Compare synthetic ingestion and real redirect traffic"

# Preserve the previous demo and ops entry points for existing checkouts.
$(commands) demo ops:
	@bash zarf/scripts/stack.sh $@
