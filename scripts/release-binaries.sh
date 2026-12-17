#!/usr/bin/env bash
# Run from the repository root with a version (without v) and a new output directory.
set -euo pipefail
version=${1:?missing version}
out=${2:?missing output directory}
mkdir "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

export CGO_ENABLED=0
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    name="katui_${version}_${os}_${arch}"
    dir="$work/$name"
    mkdir "$dir"
    GOOS="$os" GOARCH="$arch" go build -mod=readonly -trimpath -buildvcs=false \
      -ldflags="-s -w -X github.com/orn1983/katui/internal/katui.version=$version" \
      -o "$dir/" . ./cmd/katui-web
    if [[ "$os" == windows ]]; then
      (cd "$dir" && zip -q "$out/$name.zip" katui.exe katui-web.exe)
    else
      tar -czf "$out/$name.tar.gz" -C "$dir" katui katui-web
    fi
  done
done
(cd "$out" && shasum -a 256 ./*.tar.gz ./*.zip > SHA256SUMS)
