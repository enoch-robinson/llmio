#!/usr/bin/env bash
# Local equivalent of both test.yml jobs, after `make setup`.
set -eu
export GOFLAGS=-tags=nomsgpack LLMIO_REQUIRE_CORPUS=1
mkdir -p .artifacts
report=.artifacts/checks.jsonl
: >"$report"
check() {
  local name=$1 start=$SECONDS result=0
  shift
  "$@" >".artifacts/$name.log" 2>&1 || result=$?
  printf '{"check":"%s","seconds":%d,"exit":%d,"log":".artifacts/%s.log"}\n' \
    "$name" "$((SECONDS-start))" "$result" "$name" | tee -a "$report"
  if ((result)); then
    tail -n 25 ".artifacts/$name.log"
    exit "$result"
  fi
}
check format make fmt-check
check lint pnpm --dir webui run lint
check web-build pnpm --dir webui run build
check vet go vet ./...
check web-tests pnpm --dir webui run test:coverage
check go-tests make cover
check build env CGO_ENABLED=0 go build -o .artifacts/llmio .
