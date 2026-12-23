.PHONY: help test test-race test-int test-pkg lint deadcode deadcode-report

PKG ?= ./...
DOCKER ?= docker
IMAGE ?= fleet-ci:local
GOVULNCHECK_VERSION ?= v1.10.0

help:
	@echo "make test       - unit test"
	@echo "make test-race  - unit test and race detector"
	@echo "make test-int   - integration test (-tags=integration)"
	@echo "make test-pkg   - test for 1 package (eg: make test-pkg PKG=./internal/app)"
	@echo "make lint       - go vet and golangci-lint"
	@echo "make deadcode   - run deadcode, unused/unparam/ineffassign, and tidy diff"
	@echo "make deadcode-report - write deadcode-report.txt"
	@echo "make ci         - local static, test, build and Go security gates"
	@echo "make image      - build the production container"
	@echo "make scan-image - build and scan HIGH/CRITICAL CVEs"
	@echo "make actionlint - validate GitHub workflows (Docker required)"

test:
	go test $(PKG)

test-race:
	go test -race $(PKG)

test-int:
	go test -tags=integration $(PKG)

test-pkg:
	go test -v $(PKG)

lint:
	go vet ./...
	golangci-lint run

deadcode:
	powershell -NoProfile -ExecutionPolicy Bypass -File scripts/ci/scan-deadcode.ps1

deadcode-report:
	powershell -NoProfile -ExecutionPolicy Bypass -File scripts/ci/scan-deadcode.ps1 -WriteReport

.PHONY: test-integration test-integration-up test-integration-down test-integration-status test-integration-only

test-integration:
	pwsh -NoProfile -File scripts/integration-test.ps1 run

test-integration-up:
	pwsh -NoProfile -File scripts/integration-test.ps1 up

test-integration-down:
	pwsh -NoProfile -File scripts/integration-test.ps1 down

test-integration-status:
	pwsh -NoProfile -File scripts/integration-test.ps1 status

test-integration-only:
	pwsh -NoProfile -File scripts/integration-test.ps1 test

.PHONY: format-check tidy-check build audit actionlint ci image scan-image

format-check:
	pwsh -NoProfile -File scripts/ci/check-format.ps1

tidy-check:
	go mod tidy -diff

build:
	go build ./...

audit:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./cmd/fleet-manager

actionlint:
	$(DOCKER) run --rm -v "$(CURDIR):/repo:ro" -w /repo rhysd/actionlint:1.7.12

ci: format-check lint tidy-check test test-race build audit actionlint

image:
	$(DOCKER) build --pull -t "$(IMAGE)" .

scan-image: image
	pwsh -NoProfile -File scripts/ci/scan-image.ps1 -Image "$(IMAGE)"
