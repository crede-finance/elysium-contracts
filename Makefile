.DEFAULT_GOAL := help
SHELL := /bin/bash
COMPONENTS := contracts keeper app research

.PHONY: help setup build test lint fmt check ci clean anvil

help: ## List root targets; run `make -C <component> help` for component targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_%-]+:.*## / {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)
	@echo ""
	@echo "Components: $(COMPONENTS)  (each has its own Makefile)"

setup: ## Install deps in every component (submodules, go modules, pnpm, uv)
	git submodule update --init --recursive
	@for c in $(COMPONENTS); do $(MAKE) -C $$c setup || exit 1; done

build: ## Build every component
	@for c in $(COMPONENTS); do $(MAKE) -C $$c build || exit 1; done

test: ## Run tests in every component
	@for c in $(COMPONENTS); do $(MAKE) -C $$c test || exit 1; done

lint: ## Lint every component
	@for c in $(COMPONENTS); do $(MAKE) -C $$c lint || exit 1; done

fmt: ## Auto-format every component
	@for c in $(COMPONENTS); do $(MAKE) -C $$c fmt || exit 1; done

check: ## Run the CI gate for every component in the working tree (ci.yml runs the same targets)
	@for c in $(COMPONENTS); do $(MAKE) -C $$c check || exit 1; done

ci: ## Run the CI gate on a clean export of the staged tree, as a fresh checkout would see it; no commit needed
	@set -euo pipefail; \
	tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	git checkout-index --all --prefix="$$tmp/"; \
	git ls-files --stage | awk '$$1 == "160000" {print $$2, $$4}' | while read -r sha path; do \
		mkdir -p "$$tmp/$$path"; \
		git -C "$$path" archive "$$sha" | tar -x -C "$$tmp/$$path"; \
	done; \
	skipped=$$(git status --porcelain | grep -Ev '^[MARCD] ' || true); \
	if [ -n "$$skipped" ]; then echo "ci: not staged, so not tested:"; echo "$$skipped"; fi; \
	$(MAKE) -C "$$tmp" check

clean: ## Remove build artifacts in every component
	@for c in $(COMPONENTS); do $(MAKE) -C $$c clean || exit 1; done

anvil: ## Start local anvil on 127.0.0.1:8545 (the only network agents may broadcast to)
	$(MAKE) -C contracts anvil
