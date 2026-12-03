#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
stage="$(mktemp -d)"
image="wasi-worker-ci:$(basename "$stage")"

cleanup() {
  docker image rm "$image" >/dev/null 2>&1 || true
  rm -rf -- "$stage"
}
trap cleanup EXIT

arch="$(docker version --format '{{.Server.Arch}}')"
mkdir "$stage/image"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
  -o "$stage/image/wasm-sandbox-worker" ./cmd/wasm-sandbox-worker
docker build --network=none --platform "linux/$arch" --provenance=false \
  -t "$image" -f Dockerfile.worker "$stage/image"
GOOS=wasip1 GOARCH=wasm go build -trimpath -o "$stage/integration.wasm" ./dockerworker/testdata/guest
WASM_DOCKER_TEST_IMAGE="$image" WASM_DOCKER_TEST_MODULE="$stage/integration.wasm" \
  go test -count=1 -timeout 2m -run '^TestDockerWorkerIntegration$' -v ./dockerworker
