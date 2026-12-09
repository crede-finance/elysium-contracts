.DEFAULT_GOAL := help

GOLANGCI_LINT_VERSION ?= v2.16.0
STATICCHECK_VERSION   ?= v0.8.2
GOVULNCHECK_VERSION   ?= v1.10.0

# Binaries land in bin/ (gitignored)
CMDS := hedgekeeper relayer settlekeeper
BIN  := bin
# Optional single package/test filter: make test-pkg P=./internal/venue/... or make test-run R=TestName
P ?= ./...
R ?=

.PHONY: help setup build run-hedgekeeper run-relayer run-settlekeeper test test-race test-run test-pkg \
        bindings integration cover fmt fmt-check vet lint staticcheck vuln check tidy clean

help: ## List targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

setup: ## Download Go modules (go.mod toolchain line fetches go1.27.5 automatically)
	go mod download

build: ## Build all binaries into bin/
	@mkdir -p $(BIN)
	@for c in $(CMDS); do go build -o $(BIN)/$$c ./cmd/$$c || exit 1; done

bindings: ## Regenerate Go bindings from Foundry artifacts (requires forge and jq)
	sh internal/bindings/generate.sh

integration: ## Run the keeper lifecycle and crash-recovery tests against local Anvil
	cd ../contracts && forge build --skip test --skip script
	go test -race -tags integration -count=1 ./internal/command

run-hedgekeeper: ## Run the hedge keeper; needs FLOOR_KEEPER_CONFIG and key file paths in env
	go run ./cmd/hedgekeeper

run-relayer: ## Run the relayer; needs FLOOR_KEEPER_CONFIG and key file paths in env
	go run ./cmd/relayer

run-settlekeeper: ## Run the settle keeper; needs FLOOR_KEEPER_CONFIG and key file paths in env
	go run ./cmd/settlekeeper

test: ## Run all tests
	go test -count=1 $(P)

test-race: ## Run all tests with the race detector (as CI does)
	go test -race -count=1 $(P)

test-run: ## Run tests matching a name: make test-run R=TestName [P=./pkg/...]
	@test -n "$(R)" || { echo "usage: make test-run R=<TestName> [P=<pkg>]"; exit 1; }
	go test -race -count=1 -run '$(R)' -v $(P)

test-pkg: ## Verbose tests for one package: make test-pkg P=./internal/venue/...
	go test -race -count=1 -v $(P)

cover: ## Coverage summary (coverage.txt is gitignored)
	go test -race -count=1 -coverprofile=coverage.txt ./...
	go tool cover -func=coverage.txt | tail -n 1

fmt: ## Format Go in place
	gofmt -w .

fmt-check: ## Fail if any file is not gofmt-clean
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt needed: run make fmt"; exit 1; }

vet: ## go vet
	go vet ./...

lint: ## golangci-lint via go run, pinned
	go run "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)" run ./...

staticcheck: ## staticcheck via go run, pinned
	go run "honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION)" ./...

vuln: ## govulncheck via go run, pinned
	go run "golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)" ./...

check: ## CI gate: formatting, vet, lint, vulnerabilities, race tests and Anvil integration
	$(MAKE) fmt-check vet staticcheck vuln lint
	$(MAKE) test-race P=./...
	$(MAKE) integration

tidy: ## go mod tidy
	go mod tidy

clean: ## Remove bin/ and coverage output
	rm -rf $(BIN) coverage.txt
