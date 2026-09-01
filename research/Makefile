.DEFAULT_GOAL := help

# Python 3.11 is pinned in .python-version; uv version is pinned in CI (UV_VERSION)
UV ?= uv

.PHONY: help setup build test lint fmt check shell clean

help: ## List targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

setup: ## Create .venv from uv.lock exactly (--locked fails if the lock is stale)
	$(UV) sync --locked

build: ## Nothing to build; kept so root `make build` works
	@echo "research: nothing to build"

test: ## No tests yet; no-op until research code lands
	@echo "research: no tests yet"

lint: ## No linter configured yet; no-op
	@echo "research: no linter configured"

fmt: ## No formatter configured yet; no-op
	@echo "research: no formatter configured"

check: setup ## CI gate (ci.yml runs this target): locked sync, assert Python is 3.11
	$(UV) run python -c "import sys; assert sys.version_info[:2] == (3, 11), sys.version"

shell: ## Run a script in the locked env: make shell CMD="python script.py"
	$(UV) run $(CMD)

clean: ## Remove .venv/ (data/ is kept: it is gitignored but may be expensive to rebuild)
	rm -rf .venv
