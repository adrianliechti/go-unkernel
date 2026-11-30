#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
out=$(mktemp -d ./bundle/.roomette-build.XXXXXXXX)
trap 'rm -rf "$out"' EXIT
docker build --output "type=local,dest=$out" tools/kernel
test -s "$out/roomette.wasm"
mv "$out/roomette.wasm" bundle/roomette.wasm
