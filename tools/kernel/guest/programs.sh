#!/usr/bin/env bash
# Build /usr/bin/kwbox for the guest. It uses no C library, so clang and
# ld.lld are all it needs.
set -euo pipefail
mkdir -p programs
clang --target=aarch64-linux-gnu -O2 -ffreestanding -fno-stack-protector -fno-pic \
	-fno-asynchronous-unwind-tables -c guest/src/kwbox.c -o programs/kwbox.o
ld.lld -m aarch64elf -static -s -e _start -o programs/kwbox programs/kwbox.o
