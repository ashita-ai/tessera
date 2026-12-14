#!/usr/bin/env bash
# Build native Linux and cross-compiled desktop downloads for one CPU.
set -euo pipefail
arch=${1:?usage: package.sh amd64|arm64 [version]}
version=${2:-2.0.0-dev}
case "$arch" in amd64|arm64) ;; *) echo "Unsupported architecture" >&2; exit 1 ;; esac
if [[ ! $version =~ ^2\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-dev)?$ ]]; then
    echo "Expected a v2 version such as 2.1.0" >&2
    exit 1
fi
mkdir -p bin/release
for target in linux darwin windows; do
    name="tessera-$target-$arch"
    if [[ $target == windows ]]; then name+=.exe; fi
    CGO_ENABLED=0 GOOS=$target GOARCH=$arch go build -trimpath -buildvcs=false \
        -ldflags="-s -w -X github.com/ashita-ai/tessera/internal/config.Version=$version" \
        -o "bin/release/$name" ./cmd/tessera
done
