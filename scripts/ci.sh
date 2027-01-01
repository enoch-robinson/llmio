#!/usr/bin/env bash
# Local equivalent of both test.yml jobs, after `make setup`.
set -eu
if ! command -v bun >/dev/null 2>&1 && [ -n "${HOME:-}" ] && [ -x "$HOME/.bun/bin/bun" ]; then
  PATH="$HOME/.bun/bin${PATH:+:$PATH}"
  export PATH
fi
if ! command -v bun >/dev/null 2>&1; then
  echo "找不到 Bun，请运行 make doctor" >&2
  exit 1
fi
export GOFLAGS=-tags=nomsgpack LLMIO_REQUIRE_CORPUS=1
dir=.artifacts
if [[ $# -gt 0 ]]; then
  [[ $1 =~ ^[a-f0-9-]{36}$ ]] || exit 2
  dir=.artifacts/checks/$1
else
  mkdir -p "$dir"
  : >"$dir/checks.jsonl"
fi
report=$dir/checks.jsonl
check() {
  local name=$1 start=$SECONDS result=0
  shift
  "$@" >"$dir/$name.log" 2>&1 || result=$?
  printf '{"check":"%s","seconds":%d,"exit":%d,"log":"%s/%s.log"}\n' \
    "$name" "$((SECONDS-start))" "$result" "$dir" "$name" | tee -a "$report"
  if ((result)); then
    tail -n 25 "$dir/$name.log"
    exit "$result"
  fi
}
check format make fmt-check
check workflows make check-workflows
check tools make test-tools
check lint bun run --cwd webui lint
check web-tests bun run --cwd webui test:coverage &
web=$!
trap 'wait "$web" || :' EXIT
check web-build bun run --cwd webui build
check vet go vet ./...
check go-tests make cover
trap - EXIT
wait "$web"
check build env CGO_ENABLED=0 go build -ldflags='-X github.com/atopos31/llmio/consts.BuildMode=ci' -o .artifacts/llmio .
check build-info .artifacts/llmio --version --format=json
