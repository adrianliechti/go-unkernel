#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Cross-compile the static AArch64 tools for the initramfs.
set -euo pipefail
mkdir -p programs
sysroot=/opt/guest/sysroot
lib="$sysroot/usr/lib"
rt=/opt/guest/rt
cc=(clang --target=aarch64-alpine-linux-musl --sysroot="$sysroot" -O2 -ffile-prefix-map=/build/=)
objects=()
for name in kwvsock kwshm kwtty kw9p kwwasi kwcmd; do
    "${cc[@]}" -c "-Dmain=${name}_main" -o "programs/$name.o" "guest/src/$name.c"
    objects+=("programs/$name.o")
done
"${cc[@]}" -c guest/src/kwbox.c -o programs/kwbox.o
ld.lld -m aarch64elf -static -s -o programs/kwbox \
    "$lib/crt1.o" "$lib/crti.o" "$rt/clang_rt.crtbegin-aarch64.o" programs/kwbox.o "${objects[@]}" \
    --start-group "$lib/libc.a" "$rt/libclang_rt.builtins-aarch64.a" --end-group \
    "$rt/clang_rt.crtend-aarch64.o" "$lib/crtn.o"
