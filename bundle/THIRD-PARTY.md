# Third-party software

What Roomette builds into a host binary that is not Roomette's own, under which license, and where its source is.

## The kernel bundle (`roomette.wasm`)

- **Linux** 7.3, GPL-2.0-only with the Linux syscall exception. Roomette builds the stable tag from kernel.org with the patch series in this repository. The `arch/wasm` port grew from Joel Severin's [linux-wasm](https://github.com/joelseverin/linux-wasm) and was developed further in [unkernel](https://github.com/pithings/unkernel) by Pooya Parsa, Jeremy Su and contributors; each patch keeps its author and source notices. [Linux licensing rules](https://docs.kernel.org/process/license-rules.html) · [Patch series](../tools/kernel/patches/linux/series) · [GPL version 2](LICENSE)
- **CPU adapter and ABI header** ([`cpu.c`](../tools/kernel/cpu.c), [`kw_emu.h`](../tools/kernel/include/kw_emu.h)), GPL-2.0-or-later.
- **Boot scripts and utilities** (`/init`, `kwbox`, `kw-overlay`, the scripts under `/usr/lib/kw/`), GPL-2.0-or-later, adapted from unkernel; Copyright (C) 2026 Pooya Parsa. Their notice ships in the guest at `/usr/share/licenses/unkernel`. [Guest sources](../tools/kernel/guest)
- **BusyBox** 1.37, GPL version 2: Alpine Linux's `busybox-static` package. [Alpine build recipe and patches](https://gitlab.alpinelinux.org/alpine/aports/-/tree/3.24-stable/main/busybox) · [busybox.net](https://busybox.net)
- **musl**, MIT, statically linked into `kwbox`. [Copyright notice](../tools/kernel/guest/licenses/musl-COPYRIGHT)
- **LLVM compiler-rt**, Apache-2.0 WITH LLVM-exception, statically linked into `kwbox`. [License](../tools/kernel/guest/licenses/compiler-rt-LICENSE.txt)

The musl and compiler-rt notices also ship in the guest under `/usr/share/licenses/roomette/`.

Build tools that do not end up in the bundle: LLVM with Roomette's [wasm-ld patches](../tools/kernel/patches/llvm) (Apache-2.0 WITH LLVM-exception), Binaryen (Apache-2.0), and the Kbuild toolchain shim derived from linux-wasm (GPL-2.0-only).

## The Go host

- The AArch64 interpreter files in [`internal/a64`](../internal/a64) whose headers say so adapt instruction semantics from unkernel, GPL-2.0-or-later; Copyright (C) 2026 Pooya Parsa.
- [`internal/x64/segment.go`](../internal/x64/segment.go) adapts unkernel's Linux user segment descriptors, GPL-2.0-or-later; Copyright (C) 2026 Jeremy Su.
- unkernel's [MIT notice](LICENSE-MIT) is kept for anything in Roomette's host interface that follows unkernel's MIT-licensed SDK, such as the `unkernel` Wasm import module and the bundle's section names.
- Go module dependencies keep their own licenses: [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock) and [gVisor](https://github.com/google/gvisor) (Apache-2.0), `golang.org/x/arch`, `golang.org/x/sys` and the other `golang.org/x` modules (BSD-3-Clause), [logrus](https://github.com/sirupsen/logrus) (MIT) and the rest listed in [go.mod](../go.mod).

## Optional downloads

The Debian example downloads `debian.erofs` from an [unkernel release](https://github.com/pithings/unkernel/releases). Its packages keep their own licenses, in `/usr/share/doc/*/copyright` in the guest; the files unkernel adds are listed in `/usr/share/licenses/unkernel`.
