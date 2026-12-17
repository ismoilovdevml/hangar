# Hangar build and development tasks. Run `make help` for the list.

SHELL := /bin/bash
.DEFAULT_GOAL := help

GO          ?= go
NPM         ?= npm
COMPOSE     ?= docker compose -f deploy/docker-compose.yml
BIN_DIR     := bin
BINARY      := $(BIN_DIR)/hangar
PKG         := github.com/ismoilovdevml/hangar
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT      ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null)
DATE        ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS     := -s -w \
               -X $(PKG)/internal/version.Version=$(VERSION) \
               -X $(PKG)/internal/version.Commit=$(COMMIT) \
               -X $(PKG)/internal/version.Date=$(DATE)
IMAGE       ?= hangar:dev
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct 2>/dev/null)
HELM_CHART  := deploy/helm/hangar
HELM_CI_VALUES := $(wildcard $(HELM_CHART)/ci/*-values.yaml)
# Explicit package roots: web/node_modules may contain stray Go packages.
# deploy/ holds the compose stack tests and the healthcheck binary.
GO_PACKAGES := ./cmd/... ./internal/... ./test/... ./deploy/...
WEB_PRESENT := $(wildcard web/package.json)

# Local development defaults for dev/run/migrate (values already in the
# environment win). Matches deploy/docker-compose.yml.
DEV_ENV := HANGAR_DATABASE_URL="$${HANGAR_DATABASE_URL:-postgres://hangar:hangar@localhost:5432/hangar?sslmode=disable}" \
           HANGAR_STORAGE_FS_PATH="$${HANGAR_STORAGE_FS_PATH:-./data/blobs}" \
           HANGAR_LOG_FORMAT="$${HANGAR_LOG_FORMAT:-text}"

.PHONY: help
help: ## Show this help
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

## ---- Development -------------------------------------------------------

.PHONY: dev
dev: dev-deps ## Start dependencies, then hangar (live reload if `air` is installed) and the web dev server
	@trap 'kill 0' INT TERM EXIT; \
	if [ -n "$(WEB_PRESENT)" ]; then $(NPM) --prefix web run dev & fi; \
	if command -v air >/dev/null 2>&1; then \
		$(DEV_ENV) air --build.cmd "$(GO) build -o $(BINARY) ./cmd/hangar" --build.bin "$(BINARY) serve --migrate" \
		    --build.include_ext "go,sql,yaml" --build.exclude_dir "web,bin,data,deploy,docs"; \
	else \
		echo "tip: install github.com/air-verse/air for live reload"; \
		$(DEV_ENV) $(GO) run ./cmd/hangar serve --migrate; \
	fi

.PHONY: dev-deps
dev-deps: ## Start postgres, minio and trivy in docker
	$(COMPOSE) up -d --wait postgres minio trivy
	$(COMPOSE) up minio-init

.PHONY: dev-down
dev-down: ## Stop the docker dependencies (keeps volumes)
	$(COMPOSE) down

.PHONY: run
run: build ## Build and run hangar serve --migrate against local dependencies
	$(DEV_ENV) $(BINARY) serve --migrate

.PHONY: migrate
migrate: ## Apply database migrations (HANGAR_DATABASE_URL)
	$(DEV_ENV) $(GO) run ./cmd/hangar migrate up

.PHONY: migrate-status
migrate-status: ## Show migration status
	$(DEV_ENV) $(GO) run ./cmd/hangar migrate status

## ---- Build -------------------------------------------------------------

.PHONY: build
build: ## Build bin/hangar (without the embedded web UI)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/hangar

.PHONY: build-embed
build-embed: web-build ## Build bin/hangar with web/dist embedded
	find internal/webui/dist -mindepth 1 ! -name .gitkeep -delete
	cp -R web/dist/. internal/webui/dist/
	CGO_ENABLED=0 $(GO) build -trimpath -tags webui -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/hangar

.PHONY: docker
docker: ## Build the container image ($(IMAGE))
	docker build -t $(IMAGE) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) \
		--build-arg SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH) .

## ---- Deployment artifacts (deploy/) ----------------------------------

.PHONY: deploy-check
deploy-check: chart-version-check chart-files-check helm-lint helm-template compose-config deploy-scripts-check alerts-check ## Validate the Helm chart, compose stack, scripts and alert rules

# The chart ships copies of the alert rules and dashboards (Helm reads files
# only inside the chart).
CHART_FILES := $(HELM_CHART)/files

.PHONY: chart-files
chart-files: ## Copy the alert rules and Grafana dashboards into the chart
	cp deploy/observability/prometheus/hangar-alerts.yml $(CHART_FILES)/hangar-alerts.yml
	rm -f $(CHART_FILES)/grafana/*.json && cp deploy/observability/grafana/*.json $(CHART_FILES)/grafana/

.PHONY: chart-files-check
chart-files-check: ## The chart's copies of the alert rules and dashboards match deploy/observability
	@diff -u deploy/observability/prometheus/hangar-alerts.yml $(CHART_FILES)/hangar-alerts.yml && \
	diff -ru deploy/observability/grafana $(CHART_FILES)/grafana && \
	echo "chart files: match deploy/observability" || \
	{ echo "chart files differ from deploy/observability: run make chart-files" >&2; exit 1; }

.PHONY: chart-version-check
chart-version-check: ## Chart.yaml version/appVersion equal, and not older than the latest release tag
	deploy/scripts/check-chart-version.sh

.PHONY: helm-lint
helm-lint: ## helm lint the chart with every value set in deploy/helm/hangar/ci
	@set -e; for v in $(HELM_CI_VALUES); do echo "helm lint -f $$v"; helm lint --strict $(HELM_CHART) -f $$v; done

.PHONY: helm-template
helm-template: ## Render the chart with every CI value set (kubeconform validates when installed; KUBECONFORM_REQUIRED=1 makes it mandatory)
	@set -e; \
	if [ "$$KUBECONFORM_REQUIRED" = 1 ] && ! command -v kubeconform >/dev/null 2>&1; then \
		echo "helm-template: KUBECONFORM_REQUIRED=1 but kubeconform is not installed" >&2; exit 1; \
	fi; \
	for v in $(HELM_CI_VALUES); do \
		echo "helm template -f $$v"; \
		helm template hangar $(HELM_CHART) -n hangar -f $$v > /dev/null; \
		if command -v kubeconform >/dev/null 2>&1; then \
			helm template hangar $(HELM_CHART) -n hangar -f $$v | kubeconform -strict -ignore-missing-schemas -summary; \
		fi; \
	done; \
	command -v kubeconform >/dev/null 2>&1 || echo "helm-template: kubeconform not installed; manifests NOT schema-validated"

.PHONY: helm-package
helm-package: ## Package the chart into bin/chart (the archive the release pushes to oci://ghcr.io/<owner>/charts)
	@mkdir -p $(BIN_DIR)/chart
	helm package $(HELM_CHART) --destination $(BIN_DIR)/chart

.PHONY: compose-config
compose-config: ## Validate deploy/compose with the settings install.sh writes
	@tmp=$$(mktemp -d); trap 'rm -r "$$tmp"' EXIT; \
	cp deploy/compose/compose.yaml deploy/compose/compose.connectors.example.yaml "$$tmp/"; \
	printf 'HANGAR_SCANNER_TRIVY_URL=http://trivy:4954\n' > "$$tmp/scanner.env"; \
	printf 'HANGAR_IMAGE=ghcr.io/ismoilovdevml/hangar:check\nHANGAR_SCANNER_IMAGE=ghcr.io/ismoilovdevml/hangar-scanner:check\nHANGAR_BASE_URL=https://hangar.example.com\nCOMPOSE_PROFILES=caddy,trivy\n' > "$$tmp/.env"; \
	docker compose -f "$$tmp/compose.yaml" --env-file "$$tmp/.env" config --quiet && \
	docker compose -f "$$tmp/compose.yaml" -f "$$tmp/compose.connectors.example.yaml" --env-file "$$tmp/.env" config --quiet && \
	echo "deploy/compose: ok"

.PHONY: docker-scanner
docker-scanner: ## Build the scan adapter image (hangar-scanner:dev)
	docker build -f deploy/scanner/Dockerfile -t hangar-scanner:dev --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) .

.PHONY: deploy-scripts-check
deploy-scripts-check: ## shellcheck the deploy scripts and run the installer and backup tests
	shellcheck -x deploy/scripts/*.sh deploy/install.sh deploy/tests/*.sh test/e2e/run-docker.sh test/e2e/ldap/run.sh test/e2e/ozone/run.sh deploy/packaging/*.sh deploy/packaging/scripts/*.sh
	bash deploy/tests/install_test.sh
	bash deploy/tests/backup_test.sh

ALERT_RULES := deploy/observability/prometheus/hangar-alerts.yml
ALERT_TESTS := deploy/observability/prometheus/hangar-alerts.test.yml

.PHONY: alerts-check
alerts-check: ## promtool check and unit-test the alert rules (skipped without promtool unless PROMTOOL_REQUIRED=1)
	@if command -v promtool >/dev/null 2>&1; then \
		promtool check rules $(ALERT_RULES) && promtool test rules $(ALERT_TESTS); \
	elif [ -n "$(PROMTOOL_REQUIRED)" ]; then \
		echo "alerts-check: promtool not installed and PROMTOOL_REQUIRED is set" >&2; exit 1; \
	else \
		echo "alerts-check: promtool not installed; alert rules NOT checked"; \
	fi

## ---- Quality -----------------------------------------------------------

.PHONY: test
test: test-go test-web ## Run Go and web unit tests

# Without a database a quarter of the Go tests would skip and the run would
# still look green, so test-go refuses to run without one.
# HANGAR_TEST_SKIP_DB=1 runs anyway and reports how many tests were skipped
# (full output in bin/test-go-nodb.log).
.PHONY: test-go
test-go: ## go test ./... (needs HANGAR_TEST_DATABASE_URL; HANGAR_TEST_SKIP_DB=1 to run without)
	@if [ -n "$$HANGAR_TEST_DATABASE_URL" ]; then \
		echo "$(GO) test -race -count=1 $(GO_PACKAGES)"; \
		$(GO) test -race -count=1 $(GO_PACKAGES); \
	elif [ "$$HANGAR_TEST_SKIP_DB" = 1 ]; then \
		mkdir -p $(BIN_DIR); log=$(BIN_DIR)/test-go-nodb.log; \
		echo "WARNING: HANGAR_TEST_DATABASE_URL not set; every database test is SKIPPED"; \
		$(GO) test -race -count=1 -v $(GO_PACKAGES) 2>&1 | tee "$$log" | grep -E '^(ok|FAIL|--- FAIL|panic:)'; \
		rc=$${PIPESTATUS[0]}; \
		echo "WARNING: $$(grep -c -- '--- SKIP' "$$log") tests and subtests SKIPPED, $$(grep -c -- '--- PASS' "$$log") passed, without a database (log: $$log)"; \
		exit $$rc; \
	else \
		echo "error: HANGAR_TEST_DATABASE_URL is not set, so every database test would be skipped." >&2; \
		echo "  Point it at an empty PostgreSQL database, for example" >&2; \
		echo "    HANGAR_TEST_DATABASE_URL='postgres://hangar:hangar@localhost:5432/hangar_test?sslmode=disable' make test" >&2; \
		echo "  or run without the database tests: HANGAR_TEST_SKIP_DB=1 make test" >&2; \
		exit 2; \
	fi

.PHONY: cover
cover: ## Go tests with coverage report (coverage.out)
	$(GO) test -count=1 -coverprofile=coverage.out $(GO_PACKAGES)
	$(GO) tool cover -func=coverage.out | tail -1

.PHONY: e2e
e2e: ## Real-client acceptance tests against HANGAR_E2E_URL with the clients on PATH
	@if [ -z "$$HANGAR_E2E_URL" ]; then echo "set HANGAR_E2E_URL (e.g. http://localhost:8080)"; exit 1; fi
	$(GO) test -tags e2e -count=1 -v ./test/e2e/...

.PHONY: e2e-docker
e2e-docker: ## Real-client acceptance tests, all in containers, strict (Linux + docker)
	test/e2e/run-docker.sh

.PHONY: web-e2e
web-e2e: ## Playwright against the mock (MSW) build
	$(call web_guard,web-e2e) cd web && CI=1 npx playwright test

.PHONY: web-e2e-live
web-e2e-live: ## Playwright smoke test against a running server (E2E_LIVE_URL, E2E_LIVE_USER, E2E_LIVE_PASSWORD, E2E_LIVE_TOKEN)
	$(call web_guard,web-e2e-live) cd web && CI=1 npx playwright test -c playwright.live.config.ts

.PHONY: lint
lint: lint-go lint-web ## golangci-lint, eslint and tsc

.PHONY: lint-go
lint-go: ## golangci-lint
	golangci-lint run $(GO_PACKAGES)

.PHONY: vuln
vuln: ## govulncheck
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.11.0 $(GO_PACKAGES)

.PHONY: fmt
fmt: ## Format Go code (gofmt + goimports via golangci-lint)
	golangci-lint fmt $(GO_PACKAGES)
	@if [ -n "$(WEB_PRESENT)" ] && $(NPM) --prefix web run | grep -q '^  format$$'; then $(NPM) --prefix web run format; fi

.PHONY: tidy
tidy: ## go mod tidy
	$(GO) mod tidy

## ---- Web UI (web/) -----------------------------------------------------

define web_guard
	@if [ -z "$(WEB_PRESENT)" ]; then echo "web/package.json not found; skipping $(1)"; exit 0; fi;
endef

.PHONY: web-install
web-install: ## npm ci in web/
	$(call web_guard,web-install) $(NPM) --prefix web ci

.PHONY: web-dev
web-dev: ## Vite dev server
	$(call web_guard,web-dev) $(NPM) --prefix web run dev

.PHONY: web-build
web-build: ## Production build into web/dist
	$(call web_guard,web-build) $(NPM) --prefix web run build

.PHONY: web-lint
web-lint: ## eslint
	$(call web_guard,web-lint) $(NPM) --prefix web run lint

.PHONY: web-typecheck
web-typecheck: ## tsc --noEmit
	$(call web_guard,web-typecheck) $(NPM) --prefix web run typecheck

.PHONY: web-test
web-test: ## vitest
	$(call web_guard,web-test) $(NPM) --prefix web run test

.PHONY: test-web
test-web: web-test

.PHONY: lint-web
lint-web: web-lint web-typecheck

.PHONY: clean
clean: ## Remove build output
	rm -rf $(BIN_DIR) coverage.out
	find internal/webui/dist -mindepth 1 ! -name .gitkeep -delete
