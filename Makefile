.PHONY: help test test-race test-int test-pkg lint

PKG ?= ./...

help:
	@echo "make test       - unit test"
	@echo "make test-race  - unit test and race detector"
	@echo "make test-int   - integration test (-tags=integration)"
	@echo "make test-pkg   - test for 1 package (eg: make test-pkg PKG=./internal/app)"
	@echo "make lint       - go vet and golangci-lint"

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