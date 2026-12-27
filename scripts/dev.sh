#!/usr/bin/env bash
# Keep dev data separate. Preview data is disposable, even when the user's
# shell points LLMIO_DB_PATH or LLMIO_QUOTA_CONFIG at a real installation.
set -eu
mkdir -p .artifacts
tmp=$(mktemp -d .artifacts/dev.XXXXXXXX)
# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() {
  for pid in "${api:-}" "${vite:-}"; do
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" || true; fi
  done
  rm -rf -- "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
export LLMIO_DB_PATH="$PWD/.artifacts/dev.db" LLMIO_QUOTA_CONFIG="$PWD/.artifacts/dev-quota.json"
export LLMIO_DISCOVERY_AUTO=false LLMIO_SERVER_PORT="${LLMIO_SERVER_PORT:-17070}"
unset LLMIO_DEMO_SEED VERCEL PORT LLMIO_PRIVACY_KEY_FILE LLMIO_PRIVACY_SOCKET
unset LLMIO_CREDENTIAL_ENCRYPTION_KEY LLMIO_CREDENTIAL_ENCRYPTION_KEY_FILE LLMIO_CREDENTIAL_ENCRYPTION_KEY_PREVIOUS
if [[ $1 == preview ]]; then
  export LLMIO_DB_PATH="$PWD/$tmp/preview.db" LLMIO_QUOTA_CONFIG="$PWD/$tmp/preview-quota.json"
  export LLMIO_DEMO_SEED=1 TOKEN=preview LLMIO_CHATGPT_DISABLED=true
  echo "Preview login: preview"
fi
go build -tags=devui -o "$tmp/llmio" .
"$tmp/llmio" >"$tmp/server.log" 2>&1 &
api=$!
echo "API 127.0.0.1:$LLMIO_SERVER_PORT · log: $tmp/server.log"
(cd webui && exec node node_modules/vite/bin/vite.js) &
vite=$!
result=0
wait -n || result=$?
if ! kill -0 "$api" 2>/dev/null; then
  tail -n 12 "$tmp/server.log"
  exit 1
fi
exit "$result"
