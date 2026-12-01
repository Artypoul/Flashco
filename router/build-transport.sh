#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
out="$root/dist/router-transport"
mkdir -p "$out"
version=$(git rev-parse --short HEAD)
export CGO_ENABLED=0 GOOS=linux
case "${1:-kn1112}" in
  kn1112)
    export GOARCH=mipsle GOMIPS=softfloat
    target="$out/flashco-router-transport-kn1112"
    ;;
  native)
    export GOARCH=amd64
    unset GOMIPS
    target="$out/flashco-router-transport-native"
    ;;
  *) echo "usage: $0 [kn1112|native]" >&2; exit 2 ;;
esac
go -C core build -mod=readonly -tags router_transport -trimpath \
    -ldflags "-s -w -buildid= -X main.version=$version" \
    -o "$target" ./cmd/routertransport
if [[ $GOARCH == mipsle ]]; then
  file "$target"
  go version -m "$target" > "$out/build-info.txt"
  grep -q 'GOMIPS=softfloat' "$out/build-info.txt"
  readelf -h "$target" | grep -q 'little endian'
  readelf -h "$target" | grep -q 'MIPS'
  gzip -n -9 -c "$target" > "$target.gz"
  wc -c "$target" "$target.gz" > "$out/sizes.txt"
  git rev-parse HEAD > "$out/source-sha.txt"
  (cd "$out"; sha256sum flashco-router-transport-kn1112 flashco-router-transport-kn1112.gz > SHA256SUMS)
fi
