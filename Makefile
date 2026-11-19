# plantie-game — developer entry points. GNU Make 3.81 compatible.
SHELL := /bin/bash
.DEFAULT_GOAL := help

COMPOSE := docker compose -f docker-compose.local.yml

# Local database (see docker-compose.local.yml).
PG_ADMIN_URL      ?= postgres://plantie:plantie@localhost:5464/postgres?sslmode=disable
TEST_DATABASE_URL ?= $(PG_ADMIN_URL)

# Pinned code generators and linters, run with `go run pkg@version` (nothing to install).
OAPI_CODEGEN := go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.8.2
SQLC         := go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1

.PHONY: help up down db-reset gen gen-go gen-web gen-check migrate seed run sweep test test-int e2e qa web web-install web-check i18n-export species-import

help: ## List targets
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-14s %s\n", $$1, $$2}'

up: ## Start Postgres, Mailpit and MinIO
	$(COMPOSE) up -d --wait

down: ## Stop the local stack (data volumes are kept)
	$(COMPOSE) down

db-reset: ## Drop and recreate the local database, then migrate and seed
	psql "$(PG_ADMIN_URL)" -v ON_ERROR_STOP=1 -c 'DROP DATABASE IF EXISTS plantie_game WITH (FORCE)' -c 'CREATE DATABASE plantie_game'
	$(MAKE) migrate seed

gen: gen-go gen-web ## Regenerate all generated code

gen-go: ## Regenerate Go from api/openapi.yaml and queries/*.sql
	cd server && $(OAPI_CODEGEN) -config api/oapi-codegen.yaml api/openapi.yaml
	cd server && $(SQLC) generate

gen-web: ## Regenerate the simulator's TypeScript types from api/openapi.yaml
	@if [ -d web/node_modules ]; then cd web && npm run --silent gen:api; else echo "web/node_modules missing: run 'make web-install' first (skipping TypeScript types)"; fi

gen-check: ## Fail if generated code is not up to date
	server/scripts/gen-check.sh

migrate: ## Apply database migrations (the deploy step)
	cd server && go run ./cmd/server migrate up

seed: ## Load translations and plant species (safe to re-run)
	cd server && go run ./cmd/server seed

run: ## Run the server with developer tools on http://localhost:8400
	cd server && go run -tags devtools ./cmd/server serve

sweep: ## Run one background sweep now: make sweep NAME=purge_plants
	cd server && go run -tags devtools ./cmd/server sweep $(NAME)

test: ## Unit tests (database tests are skipped)
	cd server && TEST_DATABASE_URL= go test -race -count=1 -tags devtools ./...

test-int: ## Unit and database tests against the local Postgres
	cd server && TEST_DATABASE_URL='$(TEST_DATABASE_URL)' go test -race -count=1 -tags devtools ./...

e2e: ## Black-box flows against a freshly built server and database
	server/scripts/e2e.sh

qa: ## Full gate: format, build, vet, staticcheck, tests, govulncheck, generated code
	TEST_DATABASE_URL='$(TEST_DATABASE_URL)' server/scripts/qa.sh

# The older plantie system, where the product's plant data lives (a sibling checkout).
PLANTIE ?= ../plantie

species-import: ## Rebuild seed/species.json from the plantie repository (PLANTIE=../plantie)
	cd server && go run ./cmd/speciesimport \
		-bands $(abspath $(PLANTIE))/server/data/modeling_bands.json \
		-catalog $(abspath $(PLANTIE))/doc/PLANT-OPTIMAL-ENVIRONMENTS.md -out seed/species.json

i18n-export: ## Re-extract seed/i18n/*.json from the saved prototype page
	cd server && go run ./cmd/i18nexport -in ../doc/prototype/plantemoji-prototype.html -out seed/i18n

web-install: ## Install the simulator's dependencies
	cd web && npm install

web: ## Run the simulator on http://localhost:3400
	cd web && npm run dev

web-check: ## Type-check and build the simulator
	cd web && npm run check && npm run build
