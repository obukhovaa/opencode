# Include environment variables
-include .env

# Directories
TMP_DIR := tmp
COVER_DATA_DIR ?= $(TMP_DIR)/test/cov/data
COVER_REPORT_DIR ?= $(TMP_DIR)/test/cov
COVER_REPORT_NAME ?= test-report.html
MYSQL_HOST := 0.0.0.0
SESSION_PROVIDER ?= mysql
GO_TEST_FLAGS ?= -race -coverprofile=$(COVER_DATA_DIR)/coverage.out
VERSION := $(shell git tag | sort -V | tail -1)
GOOSE_DIR = ./internal/db/migrations/$(SESSION_PROVIDER)
GOOSE_DSN = "$(MYSQL_USER):$(MYSQL_PASSWORD)@tcp($(MYSQL_HOST):3306)/$(MYSQL_DATABASE)?parseTime=true"
SCOPE ?= minor

# Define all phony targets
.PHONY: init init-hooks clean generate build \
        init-test-bin build-test-bin coverage-report-bin coverage-report \
        test-bin test-it test test-it-debug test-debug init-test lint \
        schema schema-check \
        dev-build  dev dev-stop build-docker run-docker release version \
        test-e2e test-e2e-offline test-e2e-live test-mysql test-mysql-up test-mysql-down

# Main targets
init: clean init-hooks

clean:
	@rm -rf dist 
	docker compose down -v

init-hooks:
	find .githooks/ -type f ! -name "*.sample" -exec chmod +x {} \;
	find .git/hooks -type l -exec rm {} \;
	find .githooks -type f -exec ln -sf ../../{} .git/hooks/ \;

generate:
	@mkdir -p $(TMP_DIR) $(TMP_DIR)/mysql_data
	$(MAKE) schema
	@go generate ./...

# Regenerate the JSON Schema for .opencode.json. Run this whenever a field
# is added to / renamed on anything that surfaces in .opencode.json, and
# commit the result alongside the code change.
schema:
	@go run cmd/schema/main.go > opencode-schema.json

# Fail if the committed opencode-schema.json no longer matches what the
# generator produces. The file is consumed by IDEs, vscode-jsonschema and
# CI validators, so drift is a silent breakage: users get false-positive
# errors on a valid config, or no validation on an invalid one.
#
# NOTE this catches only generator-vs-artifact drift — someone editing
# cmd/schema/main.go and forgetting to regenerate. It CANNOT catch a
# generator that is itself stale against internal/config (both sides agree
# and the diff is empty); that class is covered by the consistency tests in
# cmd/schema/main_test.go, which assert the schema's enums against the
# validators that actually accept the values at runtime.
schema-check:
	@mkdir -p $(TMP_DIR)
	@go run cmd/schema/main.go > $(TMP_DIR)/opencode-schema.expected.json
	@diff -u opencode-schema.json $(TMP_DIR)/opencode-schema.expected.json > $(TMP_DIR)/schema.diff || { \
		echo "opencode-schema.json is out of date with cmd/schema/main.go:"; \
		echo ""; \
		cat $(TMP_DIR)/schema.diff; \
		echo ""; \
		echo "Fix: run 'make schema' and commit opencode-schema.json."; \
		exit 1; \
	}
	@echo "opencode-schema.json is up to date."

# Build targets
build: generate
	$(MAKE) version
	go build $(BUILDARGS) $(PKGARGS) -o ./$(TMP_DIR)/opencode-$(VERSION) ./main.go

# Build lean image with opencode
docker-build:
	@echo "Building Docker image..."
	docker build -f build/agent.dockerfile -t opencode:latest .

dev-build: generate
	REGISTRY_URL=docker.io docker compose up -d --build

dev: generate 
	@set -a; . .env; set +a; \
	REGISTRY_URL=docker.io docker compose up -d; \
	docker compose logs -f --since 0s mysql
	@echo "Logging..."

dev-stop:
	docker compose stop

# Test targets
init-test-bin:
	rm -rf $(COVER_DATA_DIR)
	mkdir -p $(COVER_DATA_DIR)

build-test-bin:
	BUILDARGS="-cover" $(MAKE) build
	$(MAKE) init-test-bin

coverage-report-bin:
	go tool covdata percent -i=$(COVER_DATA_DIR)
	go tool covdata textfmt -i=$(COVER_DATA_DIR) -o=$(COVER_REPORT_DIR)/test-bin-report.txt
	go tool cover -func=$(COVER_REPORT_DIR)/test-bin-report.txt
	go tool cover -html=$(COVER_REPORT_DIR)/test-bin-report.txt

coverage-report:
	go tool cover -func=$(COVER_DATA_DIR)/coverage.out | grep total
	go tool cover -html=$(COVER_DATA_DIR)/coverage.out -o $(COVER_REPORT_DIR)/$(COVER_REPORT_NAME)

init-test: init-test-bin generate

test-it: init-test lint
	go test $(GO_TEST_FLAGS) -tags=integration ./...
	$(MAKE) COVER_REPORT_NAME=test-it.report.html coverage-report

test: init-test lint
	go test $(GO_TEST_FLAGS) -short ./...
	$(MAKE) coverage-report

test-debug:
	$(MAKE) GO_TEST_FLAGS="$(GO_TEST_FLAGS) -v" test

lint:
	go fmt ./...
	go vet ./...

test-e2e:
	@python3 -I scripts/e2e/run.py

test-e2e-offline:
	@python3 -I scripts/e2e/run.py --offline

test-e2e-live:
	@python3 -I scripts/e2e/run.py --live

# MySQL integration tests. Boots a throwaway MySQL 8 on host port 3307,
# waits for it to become healthy, runs all tests built with the
# `mysql_integration` build tag (in particular the bridge store and
# provider round-trip tests), then tears the container down.
#
# Env vars consumed by the integration tests:
#   TEST_MYSQL_DSN — fully qualified DSN for the throwaway DB.
#
# The DSN below intentionally matches docker-compose.test-mysql.yml so
# operators can `make test-mysql-up` once and re-run tests interactively
# with the same connection string.
TEST_MYSQL_DSN ?= opencode_test:opencode_test@tcp(127.0.0.1:3307)/opencode_test?parseTime=true&multiStatements=true

test-mysql-up:
	docker compose -f docker-compose.test-mysql.yml up -d --wait

test-mysql-down:
	docker compose -f docker-compose.test-mysql.yml down -v

# -p 1 serializes test packages so the two MySQL integration suites
# (internal/db and internal/bridge/store) don't race each other
# dropping and recreating the same schema in the shared throwaway DB.
# Without it, Go runs different packages' test binaries concurrently
# and the parallel drop/migrate cycles produce nondeterministic
# "Table 'X' doesn't exist" / "Duplicate key" errors mid-migration.
test-mysql: test-mysql-up
	@trap 'docker compose -f docker-compose.test-mysql.yml down -v' EXIT; \
	TEST_MYSQL_DSN='$(TEST_MYSQL_DSN)' go test -tags=mysql_integration -count=1 -p 1 ./...

mysql-cli:
	@mysql --host=$(MYSQL_HOST) --port=3306 --user=$(MYSQL_USER) --password=$(MYSQL_PASSWORD) --database=$(MYSQL_DATABASE)

goose-%:
	@goose -dir $(GOOSE_DIR) $(SESSION_PROVIDER) $(GOOSE_DSN) $*

spec-%:
	@touch "./spec/$$(date +"%Y%m%dT%H%M%S")-$*.md"

# Release targets
version:
	@echo $(VERSION)

release:
	@./scripts/release --$(SCOPE)

