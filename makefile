.DEFAULT_GOAL := help
.PHONY: help doctor setup dev preview run webui build check commit-check fmt-check fmt tidy mkdb test test-full test-race cover ci

help:
	@echo 'Setup: make doctor | setup'
	@echo 'Run:   make dev | preview | run | build'
	@echo 'Check: make check | commit-check (staged) | test | test-full | test-race | ci'

doctor:
	@go version
	@node -e 'const [major, minor] = process.versions.node.split(".").map(Number); console.log("Node",process.version); if (major !== +require("fs").readFileSync(".node-version","utf8") || minor < 12) { console.error("Use Node 22.12+ (22.x)"); process.exit(1) }'
	@cd webui && version=$$(pnpm --version) && echo pnpm $$version && test "pnpm@$$version" = "$$(node -p 'require("./package.json").packageManager')"

setup: doctor
	go mod download
	cd webui && pnpm install --frozen-lockfile

dev preview:
	bash scripts/dev.sh $@

mkdb:
	mkdir -p db

run:
	go run .

webui:
	cd webui && pnpm install --frozen-lockfile && pnpm run build

build: webui
	CGO_ENABLED=0 go build -tags=nomsgpack -o llmio .

fmt:
	go fmt -tags=devui ./...

tidy:
	go mod tidy

fmt-check:
	@files=$$(git ls-files -z --cached --others --exclude-standard '*.go' | xargs -0 gofmt -l) || exit 1; \
	if test -n "$$files"; then echo "$$files"; exit 1; fi

# Fast local feedback. No frontend bundle, installation or source writes.
check:
	cd webui && pnpm run lint && pnpm run typecheck
	go vet -tags=devui ./...

test:
	go test -tags=devui ./...
	cd webui && pnpm test

RACE_PACKAGES ?= ./internal/chatgpt ./internal/planbridge ./service ./handler
test-race:
	go test -race -tags=devui $(RACE_PACKAGES)

# Keep the threshold in one place. A missing or malformed total fails closed.
cover:
	@mkdir -p .artifacts
	go test -count=1 -coverprofile=.artifacts/coverage.out ./...
	go tool cover -func=.artifacts/coverage.out >.artifacts/coverage.txt
	@awk '$$1=="total:" && $$NF~/^[0-9]+([.][0-9]+)?%$$/ {print; pass=($$NF+0>=70)} END {if (!pass) {print "Go coverage missing or below 70%"; exit 1}}' .artifacts/coverage.txt

test-full:
	cd webui && pnpm run test:coverage
	LLMIO_REQUIRE_CORPUS=1 GOFLAGS=-tags=nomsgpack,devui $(MAKE) cover

commit-check:
	@node scripts/commit-check.mjs

ci:
	bash scripts/ci.sh
