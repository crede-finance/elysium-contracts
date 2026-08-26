.DEFAULT_GOAL := help

SLITHER_VERSION ?= 0.11.3
ANVIL_HOST ?= 127.0.0.1
ANVIL_PORT ?= 8545
# Filters: make test-contract C=CancunOpcodeSmokeTest, make test-fn F=testName
C ?=
F ?=

.PHONY: help setup build build-ci sizes test test-ci test-contract test-fn test-unit test-fuzz test-invariant \
        gas snapshot coverage lint fmt fmt-check slither check anvil clean

help: ## List targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

setup: ## Fetch git submodules (forge-std, openzeppelin-contracts)
	git submodule update --init --recursive

build: ## Compile contracts (default profile)
	forge build

build-ci: ## Clean compile with warnings as errors, as CI does
	FOUNDRY_PROFILE=ci forge build --force --sizes -D warnings

sizes: ## Compile and print contract sizes (24KB limit)
	forge build --sizes

test: ## Run all tests (default profile: 1024 fuzz runs, 256 invariant runs)
	forge test

test-ci: ## Run all tests with the heavier ci profile (4096 fuzz, 512x256 invariant)
	FOUNDRY_PROFILE=ci forge test -vvv

test-contract: ## Run one test contract verbosely: make test-contract C=Name
	@test -n "$(C)" || { echo "usage: make test-contract C=<TestContractName>"; exit 1; }
	forge test -vvv --match-contract '$(C)'

test-fn: ## Run tests matching a function name verbosely: make test-fn F=name
	@test -n "$(F)" || { echo "usage: make test-fn F=<testFunctionName>"; exit 1; }
	forge test -vvv --match-test '$(F)'

test-unit: ## Run only test/unit
	forge test --match-path 'test/unit/*'

test-fuzz: ## Run only test/fuzz
	forge test --match-path 'test/fuzz/*'

test-invariant: ## Run only test/invariant
	forge test --match-path 'test/invariant/*'

gas: ## Gas report across the test suite
	forge test --gas-report

snapshot: ## Write .gas-snapshot
	forge snapshot

coverage: ## Line coverage summary (lcov.info is gitignored)
	forge coverage --report summary --report lcov

fmt: ## Format Solidity in place
	forge fmt

fmt-check: ## Fail if Solidity is not formatted
	forge fmt --check

lint: fmt-check ## Format check plus forge lint
	forge lint

slither: ## Static analysis, pinned version via uvx (needs uv)
	uvx --python 3.11 --from "slither-analyzer==$(SLITHER_VERSION)" slither .

check: ## CI gate (ci.yml runs this target): fmt, lint, strict build, ci-profile tests, slither
	$(MAKE) lint build-ci test-ci slither

anvil: ## Local anvil node; Cancun hardfork to match evm_version
	anvil --host $(ANVIL_HOST) --port $(ANVIL_PORT) --hardfork cancun

clean: ## Remove out/ and cache/ (gitignored)
	forge clean
