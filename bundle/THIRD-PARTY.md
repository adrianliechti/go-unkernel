# Third-party software

Roomette's own code is MIT ([LICENSE](../LICENSE)). This file lists what Roomette contains or builds into a host binary that is not its own, under which license, and where the source is. Every such source file says so in its header: an SPDX license identifier, and a copyright line where the original has one.

Several files are adapted from [unkernel](https://github.com/pithings/unkernel), whose own code is GPL-2.0-or-later, and from Joel Severin's [linux-wasm](https://github.com/joelseverin/linux-wasm). Roomette has modified them; the repository history records what changed and when.

## The Go host

- **AArch64 interpreter** — the files in [`internal/a64`](../internal/a64) with a GPL-2.0-or-later header. Some adapt instruction semantics from unkernel's emulator; Copyright (C) 2026 Pooya Parsa.
- **x86-64 segment descriptors** — [`internal/x64/segment.go`](../internal/x64/segment.go), GPL-2.0-or-later, adapted from unkernel; Copyright (C) 2026 Jeremy Su.
- **Go modules** keep their own licenses: [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock) and [gVisor](https://github.com/google/gvisor) (Apache-2.0), the `golang.org/x` modules (BSD-3-Clause), [logrus](https://github.com/sirupsen/logrus) (MIT) and the rest listed in [go.mod](../go.mod).

These GPL files compile into every host binary, so a distributed binary is under the GPL as a whole. [GPL version 2](LICENSE)

## The kernel bundle (`roomette.wasm`)

- **Linux** 7.3, GPL-2.0-only with the Linux syscall exception: the stable tag from kernel.org with Roomette's [patch series](../tools/kernel/patches/linux/series). The `arch/wasm` port grew from linux-wasm and was developed further in unkernel by Pooya Parsa, Jeremy Su and contributors; each patch keeps its author. [Linux licensing rules](https://docs.kernel.org/process/license-rules.html)
- **CPU ABI and adapter** — [`kw_emu.h`](../tools/kernel/include/kw_emu.h), from unkernel, and [`cpu.c`](../tools/kernel/cpu.c), both GPL-2.0-or-later.
- **Kernel configuration** — [`roomette_defconfig`](../tools/kernel/roomette_defconfig), GPL-2.0-only, adapted from unkernel's `kw_defconfig`.
- **Boot scripts and utilities** — `/init`, `kwbox`, `kw-overlay` and the scripts under `/usr/lib/kw/`, from [tools/kernel/guest](../tools/kernel/guest), GPL-2.0-or-later, adapted from unkernel; Copyright (C) 2026 Pooya Parsa. Their notice ships in the guest at `/usr/share/licenses/unkernel`.
- **BusyBox** 1.37, GPL version 2: Alpine Linux's `busybox-static` package. [Alpine recipe and patches](https://gitlab.alpinelinux.org/alpine/aports/-/tree/3.24-stable/main/busybox) · [busybox.net](https://busybox.net)
- **musl**, MIT, statically linked into `kwbox`. [Copyright notice](../tools/kernel/guest/licenses/musl-COPYRIGHT)
- **LLVM compiler-rt**, Apache-2.0 WITH LLVM-exception, statically linked into `kwbox`. [License](../tools/kernel/guest/licenses/compiler-rt-LICENSE.txt)

The musl and compiler-rt notices also ship in the guest under `/usr/share/licenses/roomette/`.

## Build tools

These run during the kernel build and do not end up in the bundle: LLVM with Roomette's [wasm-ld patches](../tools/kernel/patches/llvm) (Apache-2.0 WITH LLVM-exception), Binaryen (Apache-2.0), and the Kbuild toolchain shim [`llvm-wrapper.py`](../tools/kernel/llvm-wrapper.py), adapted from linux-wasm (GPL-2.0-only).

## Optional downloads

The Debian example downloads `debian.erofs` from an [unkernel release](https://github.com/pithings/unkernel/releases). Its packages keep their own licenses, in `/usr/share/doc/*/copyright` in the guest; the files unkernel adds are listed in `/usr/share/licenses/unkernel`.
