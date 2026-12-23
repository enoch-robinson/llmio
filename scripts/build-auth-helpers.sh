#!/bin/sh
# Build only the browser-side loopback client. No frontend or database needed.
set -eu
out=${1:?usage: build-auth-helpers.sh OUTPUT_DIRECTORY}
mkdir -p "$out"
for os in windows darwin linux; do
  ext=
  if [ "$os" = windows ]; then ext=.exe; fi
  for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false \
      -ldflags='-s -w' -o "$out/llmio-auth-$os-$arch$ext" ./cmd/llmio-auth
  done
done
