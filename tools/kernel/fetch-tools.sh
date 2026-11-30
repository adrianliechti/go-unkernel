#!/bin/sh
# Fetch the Wasm optimizer and the target files used to cross-compile /usr/bin/kwbox.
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
sysroot=/opt/guest/sysroot
mkdir -p "$sysroot" /opt/guest/rt
fetch "$alpine/busybox-static-1.37.0-r31.apk" /tmp/busybox.apk 965777e06b94bf11981d5f4ecdfcd577879f4b0dda544294d1dd3f72b217bc75
tar xzf /tmp/busybox.apk -C /opt/guest --strip-components=1 bin/busybox.static
fetch "$alpine/musl-dev-1.2.6-r3.apk" /tmp/musl.apk 45afe0a9f78de3402b6b5d11f5153ed955bf59d59b45344d9c3fed9f4bbf2f66
tar xzf /tmp/musl.apk -C "$sysroot" usr/include usr/lib
fetch "$alpine/linux-headers-7.0.0-r1.apk" /tmp/headers.apk d61656e81116040ebac0bc8d9046a3ba97f01a00ee085809103576e8a437468f
tar xzf /tmp/headers.apk -C "$sysroot" usr/include
fetch "$alpine/compiler-rt-22.1.3-r0.apk" /tmp/rt.apk 4339f4d0ea4e3c0825ce164e9b26289af894c852005f1f08dcd17709d1d9def5
rt=usr/lib/llvm22/lib/clang/22/lib/aarch64-alpine-linux-musl
tar xzf /tmp/rt.apk -C /opt/guest/rt --strip-components=8 \
    "$rt/clang_rt.crtbegin-aarch64.o" "$rt/libclang_rt.builtins-aarch64.a" "$rt/clang_rt.crtend-aarch64.o"
