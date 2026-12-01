#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
out="$root/dist/router"
mkdir -p "$out"
version=$(git rev-parse --short HEAD)
export CGO_ENABLED=0 GOOS=linux
case "${1:-kn1112}" in
  kn1112)
    export GOARCH=mipsle GOMIPS=softfloat
    target="$out/flashco-router-kn1112"
    ;;
  native)
    export GOARCH=amd64
    unset GOMIPS
    target="$out/flashco-router-native"
    ;;
  *) echo "usage: $0 [kn1112|native]" >&2; exit 2 ;;
esac
go -C core build -mod=readonly -tags router_micro -trimpath \
    -ldflags "-s -w -buildid= -X main.version=$version" \
    -o "$target" ./cmd/router
if [[ $GOARCH == mipsle ]]; then
  file "$target"
  go version -m "$target" | grep -q "GOMIPS=softfloat"
  readelf -h "$target" | grep -q 'little endian'
  readelf -h "$target" | grep -q 'MIPS'
  gzip -n -9 -c "$target" > "$target.gz"
  wc -c "$target" "$target.gz" > "$out/sizes.txt"
  (cd "$out"; sha256sum flashco-router-kn1112 flashco-router-kn1112.gz > SHA256SUMS)
fi
