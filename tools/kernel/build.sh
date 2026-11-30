#!/bin/sh
# Rebuild the current release unless a different upstream tag is requested.
set -eu
cd "$(dirname "$0")/../.."
tag=${ROOMETTE_TAG:-$(cut -d' ' -f1 bundle/release.txt)}
repo=pithings/unkernel
tmp=$(mktemp -d "./.bundle-build.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
curl -fsSL "https://api.github.com/repos/$repo/releases/tags/$tag" -o "$tmp/release.json"
digest=$(jq -er '.assets[] | select(.name == "debian.erofs") | .digest | capture("^sha256:(?<sha>[0-9a-f]{64})$").sha' "$tmp/release.json")
git ls-remote --exit-code "https://github.com/$repo.git" "refs/tags/$tag" "refs/tags/$tag^{}" > "$tmp/refs"
# Prefer the peeled commit for an annotated tag.
rev=$(tail -1 "$tmp/refs" | cut -f1)
test "${#rev}" = 40
docker build --build-arg "UPSTREAM_REV=$rev" --output "type=local,dest=$tmp/out" tools/kernel
printf '%s %s\n' "$tag" "$digest" > "$tmp/out/release.txt"
for file in LICENSE LICENSE-MIT THIRD-PARTY.md roomette.wasm release.txt; do
    test -s "$tmp/out/$file"
done
for file in LICENSE LICENSE-MIT THIRD-PARTY.md roomette.wasm release.txt; do
    mv "$tmp/out/$file" "bundle/$file"
done
printf 'Built bundle/roomette.wasm from %s (%s)\n' "$tag" "$rev"
