# Enclave developer commands. Run `make help` to list them.

SHELL := /bin/bash
.DEFAULT_GOAL := help

# Load local settings (ports, DATABASE_URL) if present; .env.example documents them.
-include .env
export

DATABASE_URL ?= postgres://enclave:enclave@localhost:5432/enclave?sslmode=disable
REDIS_URL ?= redis://localhost:6380/0
TEST_DATABASE_URL ?= postgres://enclave:enclave@localhost:5432/enclave_test?sslmode=disable
# Redis database 15 keeps test keys apart from local development data.
TEST_REDIS_URL ?= redis://localhost:6380/15
OBJECTSTORE_ENDPOINT ?= http://localhost:9000
OBJECTSTORE_ACCESS_KEY ?= enclave
# DEVELOPMENT ONLY, matches compose.yaml.
OBJECTSTORE_SECRET_KEY ?= enclave-dev-secret
TEST_OBJECTSTORE_ENDPOINT ?= $(OBJECTSTORE_ENDPOINT)
TEST_OBJECTSTORE_ACCESS_KEY ?= $(OBJECTSTORE_ACCESS_KEY)
TEST_OBJECTSTORE_SECRET_KEY ?= $(OBJECTSTORE_SECRET_KEY)
# DEVELOPMENT ONLY. Any deployed environment must set its own secret key.
API_JWT_SIGNING_KEY ?= ArYMsSrgfvqvccx//yPDW/ciJ8b8YtFUSFHXVUEtXRQ=
# The binary defaults are the safe ones; local `make run-api` over plain HTTP relaxes them.
API_ENABLE_DEBUG_ROUTES ?= true
API_SECURE_COOKIES ?= false
# DEVELOPMENT ONLY. Internal services authenticate to the LLM Gateway with these tokens;
# the RAG service uses the "rag" one, the agent service the "agent" one.
GATEWAY_SERVICE_TOKENS ?= dev=enclave-dev-gateway-token,rag=enclave-dev-rag-gateway-token,agent=enclave-dev-agent-gateway-token
RAG_GATEWAY_TOKEN ?= enclave-dev-rag-gateway-token
AGENT_GATEWAY_TOKEN ?= enclave-dev-agent-gateway-token
# DEVELOPMENT ONLY. The Core API authenticates to the agent service with this token.
AGENT_URL ?= http://localhost:8060
AGENT_SERVICE_TOKEN ?= enclave-dev-agent-service-token
# Services send traces to the local collector (`make observability`). Without it running, the
# exporters retry quietly in the background; set it empty to switch tracing off.
OTEL_EXPORTER_OTLP_ENDPOINT ?= http://localhost:4317
QDRANT_URL ?= http://localhost:6333
TEST_QDRANT_URL ?= $(QDRANT_URL)

# Some machines only have the standalone docker-compose binary.
COMPOSE := $(shell docker compose version >/dev/null 2>&1 && echo "docker compose" || echo "docker-compose")

GOOSE := go run github.com/pressly/goose/v3/cmd/goose@v3.26.0
GOLANGCI_LINT := go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.5.0
SQLC := go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0
MIGRATIONS_DIR := migrations

.PHONY: help
help: ## Show available commands
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "} {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

##@ Infrastructure
.PHONY: up down ps logs observability https https-trust
up: ## Start Postgres, Redis, Qdrant and object storage; wait until ready
	$(COMPOSE) up -d --wait
	@# --wait does not wait for one-shot containers; block until the bucket exists.
	@$(COMPOSE) wait objectstore-init >/dev/null

observability: ## Start the collector, Jaeger :16686, Prometheus :9090 and Grafana :3000
	$(COMPOSE) --profile observability up -d

https: ## Serve the UI at https://localhost:8443 and storage at :9443 through Caddy (ADR 0018)
	$(COMPOSE) --profile https up -d
	@# The bucket's CORS rules must list the https origin; re-run the idempotent setup.
	@$(COMPOSE) up objectstore-init >/dev/null 2>&1

https-trust: ## Copy Caddy's local root certificate to https/root.crt and print how to trust it
	@$(COMPOSE) cp caddy:/data/caddy/pki/authorities/local/root.crt https/root.crt
	@echo "Root certificate: https/root.crt. To trust it on macOS (asks for your password):"
	@echo "  sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain https/root.crt"

down: ## Stop local infrastructure, observability and https included (data volumes are kept)
	$(COMPOSE) --profile observability --profile https down

ps: ## Show infrastructure status
	$(COMPOSE) ps

logs: ## Follow infrastructure logs
	$(COMPOSE) logs -f

##@ Database
.PHONY: migrate-up migrate-down migrate-status migrate-new
migrate-up: ## Apply all pending migrations
	$(GOOSE) -dir $(MIGRATIONS_DIR) postgres "$(DATABASE_URL)" up

migrate-down: ## Roll back the latest migration
	$(GOOSE) -dir $(MIGRATIONS_DIR) postgres "$(DATABASE_URL)" down

migrate-status: ## Show migration status
	$(GOOSE) -dir $(MIGRATIONS_DIR) postgres "$(DATABASE_URL)" status

migrate-new: ## Create a migration: make migrate-new name=create_workspaces
	$(GOOSE) -dir $(MIGRATIONS_DIR) -s create $(name) sql

.PHONY: test-db
test-db: ## Create the enclave_test database if missing and migrate it
	@$(COMPOSE) exec -T postgres psql -U enclave -d enclave -tAc \
		"SELECT 1 FROM pg_database WHERE datname = 'enclave_test'" | grep -q 1 \
		|| $(COMPOSE) exec -T postgres createdb -U enclave enclave_test
	$(GOOSE) -dir $(MIGRATIONS_DIR) postgres "$(TEST_DATABASE_URL)" up

##@ Code
.PHONY: ci-lint ci-local proto sqlc setup lint fmt test smoke bench-gateway run-api run-rag run-rag-worker run-gateway run-mcp run-agent rag-reindex rag-eval agent-eval inference-bench
proto: ## Lint protos and regenerate Go and Python code
	buf lint
	buf generate

sqlc: ## Regenerate the typed Go code for every infra/queries.sql (see sqlc.yaml)
	$(SQLC) generate

setup: ## Install Python dependencies
	cd rag && uv sync
	cd inference && uv sync
	cd agent && uv sync

ci-lint: ## Check the GitHub Actions workflow with actionlint
	go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.9

ci-local: ## Run one CI job locally with act, never loading local secrets (JOB=go|rag|python|proto|doc-comments|smoke)
	./scripts/ci-local.sh $(JOB)

lint: ## Lint Go, Python and protos
	buf lint
	$(GOLANGCI_LINT) run ./...
	go run ./scripts/doccheck api gateway mcp internal web scripts
	cd rag && uv run ruff check . && uv run ruff format --check .
	cd inference && uv run ruff check . && uv run ruff format --check .
	cd agent && uv run ruff check . && uv run ruff format --check .
	python3 scripts/pydoccheck.py rag/src rag/eval inference/benchmark agent/src agent/eval

fmt: ## Format Go and Python code
	gofmt -w api gateway mcp
	cd rag && uv run ruff check --fix . && uv run ruff format .
	cd inference && uv run ruff check --fix . && uv run ruff format .
	cd agent && uv run ruff check --fix . && uv run ruff format .

test: test-db ## Run Go and Python tests (Go integration tests use enclave_test)
	go test -race ./...
	cd rag && uv run pytest
	cd inference && uv run pytest
	cd agent && uv run pytest

.PHONY: backup restore-drill agent-cleanup dead-jobs
backup: ## Back up Postgres and the document files into backups/<time> (ARGS=dir to choose)
	COMPOSE="$(COMPOSE)" ./scripts/backup.sh $(ARGS)

restore-drill: ## Back up, restore into a scratch database, check it and time it (live data is only read)
	COMPOSE="$(COMPOSE)" ./scripts/restore-drill.sh $(ARGS)

smoke: ## End-to-end check: Go API calls Python RAG over gRPC
	./scripts/smoke.sh

run-rag: ## Run the RAG gRPC server (answers questions)
	cd rag && PYTHONPATH=src:gen uv run python -m rag.main

run-rag-worker: ## Run the RAG ingestion worker (indexes documents)
	cd rag && PYTHONPATH=src:gen uv run python -m rag.worker

rag-reindex: ## Queue every ready document for indexing again (after changing the embedding model)
	cd rag && PYTHONPATH=src:gen uv run python -m rag.reindex

rag-eval: ## Evaluate Q&A on the sample documents (api, gateway, rag, worker running; ARGS=--ragas)
	cd rag && PYTHONPATH=src:gen:. uv run --group eval python -m eval.run $(ARGS)

dead-jobs: ## List or requeue work that ran out of retries (ARGS="list", "requeue-outbox ID|all", "requeue-ingest ID|all"); docs/runbooks/dead-jobs.md
	go run ./scripts/deadjobs $(ARGS)

agent-cleanup: ## Delete agent runs idle 30+ days, keep only the latest checkpoint of idle runs (ARGS=--dry-run)
	cd agent && PYTHONPATH=src uv run python -m agent.cleanup $(ARGS)

run-agent: ## Run the agent service (Part 7; needs mcp, api, gateway)
	cd agent && PYTHONPATH=src uv run python -m agent.main

agent-eval: ## Evaluate the agent end to end on sample tasks (all services running)
	cd agent && PYTHONPATH=src:. uv run python -m eval.run $(ARGS)

inference-bench: ## Benchmark a model server (vLLM, or Ollama as stand-in); see inference/README.md
	cd inference && uv run python -m benchmark $(ARGS)

bench-gateway: ## Measure the latency the LLM Gateway adds, with k6 and a fake provider
	./scripts/bench-gateway.sh

run-api: ## Run the Core API
	go run ./api/cmd/api

run-gateway: ## Run the LLM Gateway (start `ollama serve` for local models)
	go run ./gateway/cmd/gateway

run-mcp: ## Run the MCP server (clients connect to http://localhost:8070/mcp)
	go run ./mcp/cmd/mcp
