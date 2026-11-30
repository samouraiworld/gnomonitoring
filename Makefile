# Local dev stack: gnomonitoring backend + Postgres + the Samourai devnet
# (chain id "dev"), defined by compose_dev_chain.yml. The devnet itself lives
# in a gno-validator-tools checkout; this repository keeps only the
# gnomonitoring side: the stack, its chain reset and its own scenarios.
#
# DEVNET_DIR is that checkout's devnet directory. Default: the sibling clone.
# Override:
#   make dev-up DEVNET_DIR=/path/to/gno-validator-tools/devnet
# One-time devnet setup (keys, genesis, images) happens there:
#   make -C ../gno-validator-tools/devnet full-reinit
#
# Prerequisites and gno versions per scenario: docs/dev-chain.md.

DEVNET_DIR ?= ../gno-validator-tools/devnet
ifeq ($(strip $(DEVNET_DIR)),)
override DEVNET_DIR := ../gno-validator-tools/devnet
endif
# Absolute, so the scripts (which cd into it) and compose (which resolves
# relative paths against this directory) see the same devnet. The original
# command-line value is dropped from what sub-makes inherit.
override DEVNET_DIR := $(abspath $(DEVNET_DIR))
MAKEOVERRIDES := $(filter-out DEVNET_DIR=%,$(MAKEOVERRIDES))
export DEVNET_DIR

# Both env files are needed: compose interpolates ${POSTGRES_PASSWORD} (this
# repository's .env) and ${DOCKER_USER}/${GNO_IMAGE} (the devnet .env) before
# reading any service env_file.
DEV_COMPOSE := docker compose -f $(CURDIR)/compose_dev_chain.yml \
               --env-file $(CURDIR)/.env --env-file $(DEVNET_DIR)/.env

.PHONY: help check-dev-env dev-up dev-down dev-logs scenario-govdao-dead-chain scenario-halt

help:
	@echo "Dev stack (backend + Postgres + devnet in $(DEVNET_DIR)):"
	@echo "  make dev-up                      - tear down, reset the chain to block 0, purge the 'dev' DB rows, start"
	@echo "  make dev-down                    - stop and remove the whole stack (keeps the Postgres volume)"
	@echo "  make dev-logs                    - follow the gnomonitoring backend logs"
	@echo "Self-asserting scenarios (fresh chain: 'make dev-up' first; versions in docs/dev-chain.md):"
	@echo "  make scenario-govdao-dead-chain  - a 2nd chain with hanging RPCs must not delay dev's GovDAO notice (gno < v1.8.0)"
	@echo "  make scenario-halt               - GovDAO-voted chain halt: scheduled, reminders, resumed (gno >= v1.8.0)"
	@echo "Devnet scenarios (scenario1..5, scenario-mute): make -C $(DEVNET_DIR) help"

check-dev-env:
	@test -f "$(DEVNET_DIR)/docker-compose.yml" || { \
		echo "❌ $(DEVNET_DIR) is not a devnet directory: clone gno-validator-tools next to this repository, or set DEVNET_DIR"; exit 1; }
	@test -f "$(DEVNET_DIR)/.env" && test -f "$(DEVNET_DIR)/genesis.json" || { \
		echo "❌ $(DEVNET_DIR)/.env or genesis.json missing: run 'make full-reinit' there first"; exit 1; }
	@grep -q '^scenario1-propose:' "$(DEVNET_DIR)/Makefile" && grep -q 'signer-mode' "$(DEVNET_DIR)/Makefile" || { \
		echo "❌ $(DEVNET_DIR) predates the gnomonitoring contract: update gno-validator-tools to main (098b645 or later)"; exit 1; }
	@test -f .env || { echo "❌ .env missing: copy it from .env.example"; exit 1; }
	@test -f backend/config_dev_chain.yaml || { \
		echo "❌ backend/config_dev_chain.yaml missing: copy it from backend/config_dev_chain.yaml.template"; exit 1; }

# The stack is always torn down first: the chain-reset service only wipes
# chain state when no validator answers, so 'dev-up' guarantees a fresh chain
# on every call. '--remove-orphans' also removes the devnet's own containers
# of the same compose project (validator4, tmkms, snapshotter started from
# $DEVNET_DIR). validator4 (phase2) is not started here; the devnet's
# 'make scenario1' onboards it.
dev-up: check-dev-env
	$(DEV_COMPOSE) --profile phase2 down --remove-orphans
	$(DEV_COMPOSE) up -d --build

# By project name only: works even when the devnet .env is gone (its
# 'make clean-all') and still removes every container of the project.
dev-down:
	docker compose -p gnoland-test down --remove-orphans

dev-logs:
	docker logs -f gnomonitoring-backend

# Reproduces the 2026-11-09 GovDAO delay incident and checks the fix. Needs
# validator4 for the devnet's scenario1 halves it runs.
scenario-govdao-dead-chain: check-dev-env
	$(MAKE) -C "$(DEVNET_DIR)" --no-print-directory up-validator4
	MAKE="$(MAKE)" ./scripts/dev-chain/scenario-govdao-dead-chain.sh

scenario-halt: check-dev-env
	./scripts/dev-chain/scenario-halt.sh
