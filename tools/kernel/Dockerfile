FROM node:24-bookworm-slim AS node
FROM ubuntu:24.04 AS tools
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl gnupg && \
    curl -fsSLo /tmp/llvm.key https://apt.llvm.org/llvm-snapshot.gpg.key && \
    gpg --dearmor -o /usr/share/keyrings/llvm.gpg /tmp/llvm.key && \
    echo 'deb [signed-by=/usr/share/keyrings/llvm.gpg] https://apt.llvm.org/noble/ llvm-toolchain-noble-22 main' > /etc/apt/sources.list.d/llvm.list && \
    apt-get update && apt-get install -y --no-install-recommends \
        clang-22 lld-22 llvm-22-dev libzstd-dev zlib1g-dev build-essential \
        cmake ninja-build flex bison bc m4 e2fsprogs file git jq python3 xz-utils zstd
ENV PATH="/usr/lib/llvm-22/bin:${PATH}"
COPY --from=node /usr/local/bin/node /usr/local/bin/node

# The patched WebAssembly linker can use the distribution's LLVM libraries.
# Only lld/wasm differs from the pinned LLVM release.
FROM tools AS linker
ARG LLVM_REV=ca7933e47d3a3451d81e72ac174dcb5aa28b59d1
ARG UPSTREAM_REV
WORKDIR /build
# Fetch only the kernel port, guest userland and packaging tools.
RUN git init -q /checkout && cd /checkout && \
    git remote add origin https://github.com/pithings/unkernel.git && \
    git config remote.origin.promisor true && git config remote.origin.partialclonefilter blob:none && \
    git sparse-checkout set --no-cone /kernel/ /guest/ /include/ /js/core/ /gl/bridge/ /vk/ /va/ \
        /package.json /LICENSE /LICENSE-MIT /THIRD-PARTY.md && \
    git fetch --depth=1 --filter=blob:none origin "$UPSTREAM_REV" && \
    git checkout -q --detach FETCH_HEAD && test "$(git rev-parse HEAD)" = "$UPSTREAM_REV" && \
    cp -a kernel guest include js gl vk va package.json LICENSE LICENSE-MIT THIRD-PARTY.md /build/
RUN mkdir /llvm && curl -fsSL --retry 3 "https://codeload.github.com/llvm/llvm-project/tar.gz/${LLVM_REV}" | \
    tar xz -C /llvm --strip-components=1 --wildcards '*/lld/*' '*/cmake/*' '*/libunwind/include/*' && \
    cd /llvm && for patch in /build/kernel/patches/llvm/*.patch; do git apply "$patch"; done && \
    cmake -S lld -B /lld -G Ninja -DCMAKE_BUILD_TYPE=Release \
        -DLLVM_DIR=/usr/lib/llvm-22/lib/cmake/llvm -DLLVM_INCLUDE_TESTS=OFF && \
    cmake --build /lld --target lld -j4

FROM linker AS kernel
RUN mkdir -p vendor/src vendor/toolchain/bin && \
    for t in clang llvm-ar llvm-nm llvm-objcopy llvm-objdump llvm-ranlib llvm-readelf llvm-strip; do \
        ln -s "/usr/lib/llvm-22/bin/$t" "vendor/toolchain/bin/$t"; done && \
    ln -s /lld/bin/lld vendor/toolchain/bin/wasm-ld
COPY cpu.c /build/cpu.c
# Only the public struct is kernel-owned. The Go host keeps its caches
# outside linear memory. Keep the allocation aligned for the kernel.
RUN sed -i 's/^#define KW_CPU_SIZE .*/#define KW_CPU_SIZE 128/' include/kw_emu.h && \
    clang --target=wasm64-unknown-unknown -O2 -ffreestanding -Iinclude -c cpu.c -o /build/cpu.o && llvm-ar rcs /build/libcpu.a /build/cpu.o
# KWEMU is the upstream build variable for the CPU archive. Supply only the
# Wasm-to-host adapter compiled above.
ENV KWEMU=/build/libcpu.a KW_SMP=0 KW_RELEASE=1 JOBS=6
RUN KBUILD_BUILD_VERSION="go-$(sha256sum cpu.o | cut -c1-12)" kernel/build.sh kernel

# Zig cross-compiles the static Linux programs in the initramfs.
FROM kernel AS bundle
RUN arch="$(uname -m)" && case "$arch" in \
       aarch64) sha=ea4b09bfb22ec6f6c6ceac57ab63efb6b46e17ab08d21f69f3a48b38e1534f17;; \
       x86_64) sha=70e49664a74374b48b51e6f3fdfbf437f6395d42509050588bd49abe52ba3d00;; esac && \
    curl -fsSL --retry 3 "https://ziglang.org/download/0.16.0/zig-$arch-linux-0.16.0.tar.xz" -o /tmp/zig.tar.xz && \
    echo "$sha  /tmp/zig.tar.xz" | sha256sum -c && mkdir /opt/zig && \
    tar xJf /tmp/zig.tar.xz -C /opt/zig --strip-components=1
ENV ZIG=/opt/zig/zig
# The disk packer imports the Node disk reader. The guest ICD build also
# compiles its test clients while producing the library for the initramfs.
RUN git -C /checkout sparse-checkout add --no-cone /js/node/disk.ts /test/vk/guest/ && \
    cp -a /checkout/js/node js/ && mkdir -p test/vk && cp -a /checkout/test/vk/guest test/vk/
RUN kernel/build.sh datadisk && kernel/build.sh base

COPY verify.mjs /build/verify.mjs
RUN node verify.mjs vendor/build/bundle/unkernel.wasm

FROM scratch AS artifact
COPY --from=bundle /build/LICENSE /build/LICENSE-MIT /build/THIRD-PARTY.md /
COPY --from=bundle /build/vendor/build/bundle/unkernel.wasm /roomette.wasm
