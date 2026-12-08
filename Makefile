# Run `make help` for the list of targets. `make check` runs what CI runs.

# Load .env if present (see .env.example).
-include .env
include .github/tool-versions.env
export

GO_PKGS := ./cmd/... ./internal/...
# Tools run with `go run`, so they are built with this repo's Go toolchain at
# the pinned version (a golangci-lint binary built with an older Go refuses to
# lint a newer go.mod).
GOLANGCI_LINT := go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
GOVULNCHECK := go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
WEB := cd internal/web &&

.DEFAULT_GOAL := help

.PHONY: help
help: ## List targets
	@grep -hE '^[a-zA-Z0-9_-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  %-18s %s\n", $$1, $$2}'

# ── Run ──────────────────────────────────────────────────────────────────────

.PHONY: db run-api run-worker migrate web-dev
db: ## Start Postgres in Docker (localhost only)
	docker compose up -d postgres

run-api: ## Run the API server (no embedded SPA; use web-dev for the UI)
	go run ./cmd/dashmap serve

run-worker: ## Run the ingest worker
	go run ./cmd/dashmap worker

migrate: ## Apply database migrations
	go run ./cmd/dashmap migrate

web-dev: ## Run the Vue dev server with hot reload (proxies /api to :8080)
	$(WEB) npm run dev

# ── Check (CI runs the same steps) ──────────────────────────────────────────

.PHONY: check go-check web-check fmt vet gofix-check lint test test-race test-integration vuln
.PHONY: web-install web-typecheck web-lint web-format-check web-test web-build
check: go-check web-check ## Everything CI checks, except gitleaks, proto and Docker

go-check: fmt vet gofix-check lint test-race vuln ## Go checks; test-race needs DATABASE_URL (make db)

fmt: ## Fail if any Go file is not gofmt-formatted
	@test -z "$$(gofmt -l cmd internal)" || { echo "gofmt needed:"; gofmt -l cmd internal; exit 1; }

vet: ## go vet
	go vet $(GO_PKGS)

gofix-check: ## Fail if `go fix` would change anything
	go fix $(GO_PKGS)
	@git diff --exit-code -- '*.go' || { echo "'go fix' changed files; review and commit them"; exit 1; }

lint: ## golangci-lint at the CI version
	$(GOLANGCI_LINT) run $(GO_PKGS)

test: ## Go unit tests (no database)
	go test $(GO_PKGS)

test-race: ## Unit + integration tests with -race, as CI (needs DATABASE_URL)
	@test -n "$(DATABASE_URL)" || { echo "DATABASE_URL is not set: run 'make db' and set it (see .env.example)"; exit 1; }
	go test -race -shuffle=on -count=1 -tags integration $(GO_PKGS)

test-integration: ## Integration tests in a throwaway container against compose Postgres
	docker compose --profile test run --rm test-runner

vuln: ## govulncheck at the CI version
	$(GOVULNCHECK) $(GO_PKGS)

web-check: web-install web-typecheck web-lint web-format-check web-test web-build ## Web checks, as CI

web-install:
	$(WEB) npm ci

web-typecheck: ## vue-tsc over the app and its tests
	$(WEB) npm run typecheck

web-lint: ## eslint
	$(WEB) npm run lint

web-format-check: ## prettier --check
	$(WEB) npm run format:check

web-test: ## vitest
	$(WEB) npm run test

web-build: ## Production build of the SPA
	$(WEB) npm run build

# ── Generate and build ───────────────────────────────────────────────────────

.PHONY: proto-gen docker-build
proto-gen: ## Regenerate protobuf Go code (needs buf)
	buf generate

docker-build: ## Build the image for linux/amd64
	docker buildx build --platform linux/amd64 -t dashmap:dev .
