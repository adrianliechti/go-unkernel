#!/bin/sh
# Fetch the Wasm optimizer and the guest's BusyBox.
set -eu
fetch() {
    curl -fsSL --retry 3 "$1" -o "$2"
    echo "$3  $2" | sha256sum -c
}
arch=$(uname -m)
case "$arch" in
    aarch64) sha=89c07ea56faf38d0fbecf36ca8ec0721756716185f265b568e133d427f299bf8 ;;
    x86_64)  sha=2dc9c7813f5375db93d96ead4b78222fcc3e2677bbb832297af4797782a37489 ;;
    *) echo "unsupported build architecture: $arch" >&2; exit 1 ;;
esac
fetch "https://github.com/WebAssembly/binaryen/releases/download/version_133/binaryen-version_133-$arch-linux.tar.gz" /tmp/binaryen.tar.gz "$sha"
mkdir -p /opt/binaryen
tar xzf /tmp/binaryen.tar.gz -C /opt/binaryen --strip-components=1

alpine=https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64
mkdir -p /opt/guest
fetch "$alpine/busybox-static-1.37.0-r31.apk" /tmp/busybox.apk 965777e06b94bf11981d5f4ecdfcd577879f4b0dda544294d1dd3f72b217bc75
tar xzf /tmp/busybox.apk -C /opt/guest --strip-components=1 bin/busybox.static
