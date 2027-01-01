.DEFAULT_GOAL := help
.PHONY: status check-status pr-status release-plan release-verify build-info smoke-ui
.PHONY: help doctor setup dev preview run webui build check check-fast check-workflows check-plan check-affected commit-check fmt-check fmt tidy mkdb test test-tools test-full test-race cover ci

ifeq ($(shell command -v bun 2>/dev/null),)
export PATH := $(HOME)/.bun/bin:$(PATH)
endif

help:
	@echo 'Setup: make status | doctor [PROFILE=dev|ci|release] | setup'
	@echo 'Run:   make dev | preview | run | build | build-info [BINARY=./llmio] | smoke-ui [PAGE=logs]'
	@echo 'Read:  make check-plan [INTENT=work|commit] | check-status | pr-status [PR=20] | release-plan [VERSION=...] | release-verify VERSION=... (FORMAT=json)'
	@echo 'Check: make check-fast | check-workflows | check | check-plan (read-only) | check-affected (working tree) | commit-check (staged) | test | test-tools | test-full | test-race | ci'

status check-status:
	@bun scripts/checks.mjs $@

doctor pr-status:
	@bun scripts/$@.mjs

release-plan release-verify:
	@bun scripts/release.mjs $(@:release-%=%)

smoke-ui:
	@python3 -B e2e/ui/smoke.py

build-info:
	@bun scripts/build-info.mjs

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

BUN_TOOL_TESTS := scripts/commit-check.test.mjs scripts/docs.test.mjs scripts/doctor.test.mjs scripts/pr-status.test.mjs scripts/release.test.mjs
PYTHON_TOOL_TESTS := e2e/test_run_matrix.py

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
	@bun scripts/checks.mjs ci
