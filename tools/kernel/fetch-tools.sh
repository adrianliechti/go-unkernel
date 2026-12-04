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
fetch "$alpine/busybox-static-1.37.0-r32.apk" /tmp/busybox.apk 677be92640c267bb276d96701dbda9c771fcfea7a08a8b7b43d3b2c67e520834
tar xzf /tmp/busybox.apk -C /opt/guest --strip-components=1 bin/busybox.static
