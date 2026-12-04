#!/usr/bin/env bash
# Build Roomette's Wasm port from the pristine Linux checkout in the inputs image.
set -euo pipefail
src=/linux
out=/build/kernel-out
wrap=/build/kbuild-tools
real=/build/llvm-bin
while IFS= read -r patch; do
    git -C "$src" -c user.name=Roomette -c user.email=build@roomette.invalid \
        am --committer-date-is-author-date "/build/patches/linux/$patch"
done < patches/linux/series

# Linux allocates the register/CPU frames. The Go host owns the translation caches.
install -m 644 include/kw_emu.h "$src/arch/wasm/include/asm/kw_emu.h"
install -Dm 644 roomette_defconfig "$src/arch/wasm/configs/roomette_defconfig"
clang --target=wasm64-unknown-unknown -O2 -ffreestanding -Iinclude -c cpu.c -o cpu.o
llvm-ar rcs libcpu.a cpu.o
mkdir -p "$wrap" "$real" "$out"
for tool in clang llvm-ar llvm-nm llvm-objcopy llvm-objdump llvm-ranlib llvm-readelf llvm-strip; do
    ln -s "/usr/lib/llvm-22/bin/$tool" "$real/$tool"
    ln -s /build/llvm-wrapper.py "$wrap/$tool"
done
ln -s /lld/bin/lld "$real/wasm-ld"
ln -s /build/llvm-wrapper.py "$wrap/ld.lld"
# Kbuild links its native helper programs with HOSTCC and -fuse-ld=lld.
ln -s /lld/bin/lld /usr/local/bin/ld.lld

export KBUILD_BUILD_USER=roomette KBUILD_BUILD_HOST=roomette
KBUILD_BUILD_VERSION="go-$(sha256sum cpu.o | cut -c1-12)"
epoch=$(git -C "$src" log --format=%at | sort -nr | head -1)
KBUILD_BUILD_TIMESTAMP=$(LC_ALL=C date -u -d "@$epoch")
export KBUILD_BUILD_VERSION KBUILD_BUILD_TIMESTAMP
kbuild=(make -C "$src" O="$out" ARCH=wasm LLVM="$wrap/" REAL_LLVM="$real/" CROSS_COMPILE=wasm64-unknown-unknown- HOSTCC=gcc KWEMU=/build/libcpu.a)
"${kbuild[@]}" roomette_defconfig
# Kconfig silently drops selections when a prerequisite is missing.
awk '
    /^CONFIG_[[:alnum:]_]+=/ {
        key=$0; sub(/=.*/, "", key)
        if (NR==FNR) want[key]=$0; else have[key]=$0
    }
    /^# CONFIG_[[:alnum:]_]+ is not set$/ && NR==FNR { want[$2]="" }
    END { for (key in want) if (have[key] != want[key]) {
        print key ": expected " want[key] ", got " have[key] > "/dev/stderr"; bad=1
    }; exit bad }
' roomette_defconfig "$out/.config"
"${kbuild[@]}" -j"$(nproc)" vmlinux
# Kbuild extracts .modinfo from the linked Wasm before it strips the image.
grep -qx 'kernel/fs/ext4/ext4.ko' "$out/modules.builtin"
# The kernel addresses its memory and its table with 64 bits. The Go host
# compiles it as it is. A WebAssembly engine checks every access to such a
# memory, so the browser's kernel has the addresses lowered to 32 bits, and
# with them at most 4 GiB of memory. Either lowering alone lowers both.
/opt/binaryen/bin/wasm-opt "$out/vmlinux" -g -O2 -o /build/vmlinux.wasm
/opt/binaryen/bin/wasm-opt "$out/vmlinux" -g --memory64-lowering --table64-lowering -O2 -o /build/vmlinux32.wasm
