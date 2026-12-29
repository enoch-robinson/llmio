.DEFAULT_GOAL := help
.PHONY: help doctor setup dev preview run webui build check check-fast check-workflows check-plan check-affected commit-check fmt-check fmt tidy mkdb test test-tools test-full test-race cover ci

ifeq ($(shell command -v bun 2>/dev/null),)
export PATH := $(HOME)/.bun/bin:$(PATH)
endif

help:
	@echo 'Setup: make doctor | setup'
	@echo 'Run:   make dev | preview | run | build'
	@echo 'Check: make check-fast | check-workflows | check | check-plan (read-only) | check-affected (working tree) | commit-check (staged) | test | test-tools | test-full | test-race | ci'

doctor:
	@go version
	@bun -e 'const expected = require("./webui/package.json").packageManager; console.log("Bun", Bun.version); if ("bun@" + Bun.version !== expected) throw Error("Expected " + expected)'

setup: doctor
	go mod download
	cd webui && bun install --frozen-lockfile --ignore-scripts

dev preview:
	bash scripts/dev.sh $@

mkdb:
	mkdir -p db

run:
	go run .

webui:
	cd webui && bun install --frozen-lockfile --ignore-scripts && bun run build

build: webui
	CGO_ENABLED=0 go build -tags=nomsgpack -o llmio .

fmt:
	go fmt -tags=devui ./...

tidy:
	go mod tidy

fmt-check: SHELL := /bin/bash
fmt-check:
	@set -o pipefail; files=$$(git ls-files -z --cached --others --exclude-standard '*.go' | \
		while IFS= read -r -d '' file; do if [[ -f $$file ]]; then printf '%s\0' "$$file"; fi; done | \
		xargs -0 gofmt -l) || exit 1; \
	if test -n "$$files"; then echo "$$files"; exit 1; fi

check-workflows:
	bun test scripts/workflows.test.mjs
	shellcheck scripts/*.sh
	@if command -v actionlint >/dev/null 2>&1; then actionlint; else go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12; fi

check-fast: fmt-check check-workflows test-tools

# Fast local feedback. No frontend bundle, installation or source writes.
check:
	cd webui && bun run lint && bun run typecheck
	go vet -tags=devui ./...

BUN_TOOL_TESTS := scripts/commit-check.test.mjs scripts/docs.test.mjs
PYTHON_TOOL_TESTS := tools/privacy/test_evaluate.py e2e/test_run_matrix.py

test-tools: $(BUN_TOOL_TESTS) $(PYTHON_TOOL_TESTS)
	bun test $(BUN_TOOL_TESTS)
	python3 -B -m unittest $(PYTHON_TOOL_TESTS)

test: test-tools
	go test -tags=devui ./...
	cd webui && bun run test

RACE_PACKAGES ?= ./internal/chatgpt ./internal/planbridge ./service ./handler
test-race:
	go test -race -tags=devui $(RACE_PACKAGES)

# Keep the threshold in one place. A missing or malformed total fails closed.
cover:
	@mkdir -p .artifacts
	go test -count=1 -coverprofile=.artifacts/coverage.out ./...
	go tool cover -func=.artifacts/coverage.out >.artifacts/coverage.txt
	@awk '$$1=="total:" && $$NF~/^[0-9]+([.][0-9]+)?%$$/ {print; pass=($$NF+0>=70)} END {if (!pass) {print "Go coverage missing or below 70%"; exit 1}}' .artifacts/coverage.txt

test-full: test-tools
	cd webui && bun run test:coverage
	LLMIO_REQUIRE_CORPUS=1 GOFLAGS=-tags=nomsgpack,devui $(MAKE) cover

check-plan:
	@bun scripts/commit-check.mjs --plan

check-affected:
	@bun scripts/commit-check.mjs --affected

commit-check:
	@bun scripts/commit-check.mjs

ci:
	bash scripts/ci.sh
