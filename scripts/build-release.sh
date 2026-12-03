#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 2 ]]; then
  echo "Usage: $0 <v-tag> <output-directory>" >&2
  exit 2
fi

version="$1"
if [[ "$version" != v* || "$version" == */* ]] || ! git check-ref-format "refs/tags/$version"; then
  echo "Expected a valid v-prefixed Git tag without slashes." >&2
  exit 2
fi

mkdir -p "$2"
output="$(cd "$2" && pwd)"
cd "$(dirname "$0")/.."

stage="$(mktemp -d)"
trap 'rm -rf -- "$stage"' EXIT

CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -trimpath \
  -o "$stage/workspace.wasm" ./examples/workspace

archives=()
for os in darwin linux; do
  for arch in amd64 arm64; do
    bundle="wasm-sandbox_${version}_${os}_${arch}"
    mkdir "$stage/$bundle"
    programs=(wasm-sandbox wasm-sandbox-docker)
    if [[ "$os" == darwin ]]; then
      programs+=(wasm-sandbox-mcp)
    else
      programs+=(wasm-sandbox-worker)
      cp Dockerfile.worker "$stage/$bundle/"
    fi

    for program in "${programs[@]}"; do
      CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=true \
        -ldflags='-s -w' -o "$stage/$bundle/$program" "./cmd/$program"
    done

    cp README.md "$stage/workspace.wasm" "$stage/$bundle/"
    COPYFILE_DISABLE=1 tar -C "$stage" -czf "$stage/$bundle.tar.gz" "$bundle"
    archives+=("$bundle.tar.gz")
  done
done

(
  cd "$stage"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${archives[@]}" > SHA256SUMS
  else
    shasum -a 256 "${archives[@]}" > SHA256SUMS
  fi
  mv "${archives[@]}" SHA256SUMS "$output/"
)
