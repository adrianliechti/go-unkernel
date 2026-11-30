# Roomette

Roomette runs a Linux guest inside a Go process. It builds upstream Linux for WebAssembly using a kernel port maintained in this repository. The Go package compiles the embedded kernel to native code and translates unmodified ARM64 Linux programs to the host's instruction set. It runs on ARM64 and x86-64 hosts using Go and assembly, without cgo, a hypervisor or a helper process.

## Install

Use Go 1.26 or later.

```sh
go get github.com/adrianliechti/roomette
```

The embedded kernel and initramfs add about 9.3 MiB to the executable.

## Usage

```go
package main

import (
	"context"
	"log"
	"os"

	"github.com/adrianliechti/roomette"
)

const script = `#!/bin/busybox sh
echo "hello from $(/bin/busybox uname -srm)"
exec /bin/busybox poweroff -f
`

func main() {
	err := roomette.Run(context.Background(), roomette.Config{
		Kernel:    roomette.Bundle,
		Console:   os.Stdout,
		InitFiles: map[string][]byte{"init": []byte(script)},
	})
	if err != nil {
		log.Fatal(err)
	}
}
```

```
hello from Linux 7.3.4+ aarch64
```

`Run` blocks until the guest powers off or the context is cancelled. It returns an error if the guest halts instead, which is how a guest reports failure.

| Field | Purpose |
| --- | --- |
| `Kernel` | The kernel to boot. `Bundle` is the embedded release, and `KernelBytes(path)` loads another build. |
| `InitFiles` | Executable files added to the initramfs. A name ending in `/` creates a directory. |
| `Console` | Receives the guest console: the kernel log and whatever PID 1 prints. |
| `Disks` | Files attached as block devices `/dev/wda`, `/dev/wdb` and so on. |
| `Network` | An optional private network from `NewNetwork`. |

## Examples

Each example is a small program. Run one with `go run ./examples/hello`.

| Example | Shows |
| --- | --- |
| [hello](examples/hello) | The smallest guest: one script that replaces `/init`. |
| [network](examples/network) | A host service that the guest calls, and a guest port published on the host. |
| [debian](examples/debian) | Booting Debian with a persistent disk and running a command in it. |
| [bench](examples/bench) | Timing fixed CPU, memory and disk workloads in a guest. |

They also show the three places to hook into the boot:

- A file named `init` replaces the kernel's own `/init`. The guest is then only the initramfs with its static busybox.
- With no distro disk, the kernel's `/init` starts busybox init. Replace `etc/inittab` to run your script once `/dev`, `/proc` and `/sys` are mounted.
- With a Debian disk, the kernel's `/init` mounts it and runs `kw/layer/usr/local/sbin/kw-init` as PID 1. Files below `kw/layer/` are overlaid on the Debian root, and the initramfs stays visible at `/run/kw-lower`.

## Networking

`NewNetwork` gives the guest a user-mode network with DHCP, DNS and outbound access through the host. The guest is `192.168.127.2` (`GuestIP`) and the host side is the gateway `192.168.127.1` (`GatewayIP`).

- `Listen(port)` opens a TCP listener on the gateway, which only this guest can reach.
- `ListenAt("192.0.2.1", 80)` opens one at any address outside the guest's subnet, which the guest reaches through the gateway. Several addresses can serve the same port.
- `Publish("tcp", "127.0.0.1:8080", 80)` forwards a host TCP or UDP address to a guest port.
- `Dial(ctx, 80)` connects to a guest port from this process, without a port on the host.
- The guest reaches the host's own loopback at `192.168.127.254` (`HostIP`), which its DNS server also knows as `host.containers.internal` and `host.docker.internal`. Whatever listens on the host's loopback is thereby open to the guest.

The network stack logs through logrus at info level. Call `logrus.SetLevel(logrus.WarnLevel)` to quiet it.

## Disks and Debian

The Debian example pins its optional `debian.erofs` image and SHA-256 in [examples/debian/main.go](examples/debian/main.go). It downloads and verifies the image on first use and attaches it read-only as the first disk.

The kernel carries a template for a persistent ext4 data disk. `DataDiskTemplate(kernel)` extracts it and `Seed` writes it to a sparse file of at least 4 GiB. With that disk attached, changes to the Debian root survive a reboot. Only one guest may use a data disk at a time.

`Disk.Sync` selects what a guest flush, such as an `fsync`, does to the disk's file. Data that the guest wrote survives the guest and the process in every mode.

| Mode | After a power failure or host crash | Cost of a flush on an Apple M4 |
| --- | --- | --- |
| `SyncFull`, the default | Flushed data is on the drive. | About 4 ms |
| `SyncOrdered` | The file system is consistent, but what the guest flushed last may be missing. | About 0.3 ms |
| `SyncNone` | The file system may be corrupt. | None |

`SyncOrdered` is faster on macOS only, where a full flush makes the drive empty its cache. Other hosts treat it as `SyncFull`.

## Checksums

ext4 and its journal take the CRC32C of every block of metadata they write. The kernel computes it one byte at a time, which showed as 8 percent of the time a database took to initialise. `Run` therefore has the kernel's `crc32c` hand buffers of 128 bytes and more to the host, whose processor has instructions for it. A kernel whose `crc32c` is not the function it expects computes its own.

## Development

```sh
go test ./...            # boots real guests
task roomette:build      # rebuild bundle/roomette.wasm from source
```

The task requires Docker with BuildKit. It fetches pinned Linux and LLVM revisions and boot tools from their original projects. It applies Roomette's patches, compiles Linux, and builds the initramfs and ext4 disk template with networking disabled. Clang cross-compiles the ARM64 boot utilities against musl. The build verifies the finished Wasm before replacing the embedded bundle. Go builds and tests use the checked-in artifact. [Kernel sources and build](tools/kernel)

## Kernel and runtime ownership

| Component | Where it lives |
| --- | --- |
| Guest CPU | This repo executes AArch64 user instructions. Its arm64 and amd64 translators handle common instructions in native code. Its Go interpreter handles the rest of the supported instruction set and can execute all user code when native translation is disabled. The kernel calls these through a small C adapter. The bundle builds without the upstream Zig emulator, `kwemu`. |
| User MMU | This repo walks the four-level Sv48-style page tables for each guest address space, checks user read, write and execute permissions, caches translations in software TLBs, and reports faults. The Linux port defines the page-table format. Linux owns the tables, maps pages, implements copy-on-write and handles the faults. |
| Kernel execution | This repo compiles the kernel's Wasm to native code, provides linear memory, switches kernel stacks and implements the host calls for clocks, console, disk I/O and networking. Host-side networking uses gVisor. |
| Linux and boot | Roomette maintains the `arch/wasm` port, device and linker patches, CPU ABI, base initramfs, disk template and bundle writer under `tools/kernel/`. Upstream Linux supplies syscalls, processes, signals, scheduling, filesystems and the guest TCP/IP stack. |

The port and boot files originate in [unkernel](https://github.com/pithings/unkernel) at `df6d726178d9f37b141a8f3af5f355cc36590f67`. Kernel builds use Roomette's copies. The Debian example can download a root filesystem from that release independently.

## The kernel

`Run` compiles the kernel's WebAssembly module to host machine code at startup. Its compiler in `internal/wasm` emits code in one pass. Each run creates its own kernel instance.

- The values of WebAssembly's operand stack stay in registers along straight code and go to the stack frame where paths meet and around calls. The integer locals that a function uses most, weighted by loop depth, have a register for the whole function.
- Guest memory is 3 GiB at the start of an 8 GiB reservation of address space. No address that compiled code can form leaves the reservation, so no load or store is checked. In exchange, an out-of-bounds access by the kernel crashes the process with a Go fatal error instead of making `Run` return an error.
- Every Linux task has a stack of compiled code of its own, and all of them run on one goroutine: the kernel's switch between tasks is a switch of stacks. A call of the host leaves the compiled code's stack for the goroutine's and comes back.
- The embedded kernel calls the host CPU through Wasm imports. A host hook accelerates CRC32C.

It compiles what the kernel uses and no more: one memory, one table, no tables of other types, no SIMD, no conversions between integers and floating point, at most one result. Anything else is an error when `Run` starts, not a wrong result. Hosts other than ARM64 and x86-64 have no compiler, and `Run` returns an error there.

## Guest code

Linux supplies the user register frame, page tables and instruction budget through its `cpu_run` import. The Go host runs AArch64 user code on both supported host architectures. The translators in `internal/a64` compile guest instructions one block at a time.

- A load or store first looks the guest address up in a table of the pages seen so far, and then runs on the host address. The table holds 262,144 pages, 1 GiB of the guest's memory at a time, and takes memory only for the part of it that is used.
- A branch inside a page jumps to the translation of its target. Calls, returns and branches to another page go through a cache of where blocks start.
- On AArch64 the translator can copy supported instructions that only compute on registers. The host has eight registers fewer for the guest than the guest has, so eight guest registers live in memory, and an instruction that names one loads or stores it around the copy. They are x11 to x18, the ones that code names least; the registers whose numbers the host needs for itself take the host registers that these leave free. Flags, floating point and AdvSIMD run on the processor itself.
- On x86-64 every instruction is rewritten. Eight of the guest's registers, the ones that code names most (x0 to x4, x8, x19 and the stack pointer), are in host registers; the others stay in memory. The guest's flags are kept as x86 flags. Floating point is SSE2's while the guest's FPCR is 0, and a result that the two architectures could disagree on (a NaN, a denormal, a conversion out of range) is not kept. AdvSIMD has translations for what C libraries, checksums and a Java virtual machine run most.
- A translation does not depend on the address that the guest has the code at. Linux loads a program at another address in every process, and all of them run the one translation of each physical page.
- A guest may store into a page that it also runs code from, as a program that compiles while it runs does all the time. The translator hears of the first such store and then lets the guest write as it likes. When code next runs from the page it compares the page with what the page's blocks were made from: the blocks whose own instructions changed are made again, and the others stay. `ic ivau` asks for the same look at code that the kernel wrote, and the next instruction fetch uses the updated code.

The Go interpreter executes instructions the native translator hands back, including floating-point and AdvSIMD operations that the host cannot execute directly. Both paths share the register frame, exclusive monitor and page-table format. They report system calls, faults, breakpoints, illegal instructions, alignment faults, interrupts and exhausted budgets to Linux. The interpreter completes the tail of a budget when a full native block would exceed it.

Timmy startup times on an Apple M4 Max, with a fresh data directory for every run, were measured from process launch. The cold column includes pulling the arm64 image. The previous runtime is `9dbf0440bcf6`, tested with the same cached images.

| Workload and readiness check | Cold | Cached | Previous runtime, cached |
| --- | ---: | ---: | ---: |
| PostgreSQL 19.0, final server ready for connections | 10.98 s | 1.80–1.95 s | 2.33 s |
| Elasticsearch 9.5.7, authenticated HTTPS cluster health green | 125.53 s | 96.98 s | 92.19 s |

Each cell is one run except cached PostgreSQL on the new runtime, which was timed twice. Both runs answered `SELECT 1` through a published port within 2.03 s of launch.

The following measurements were taken with the previous kernel bundle on an Apple M4 and a four-core AMD EPYC (Genoa) virtual machine.

| Workload | M4 | EPYC |
| --- | ---: | ---: |
| busybox `ash` counting to 300,000 | 0.97 s | 2.4 s |
| `seq 100000 \| sort -r` | 0.21 s | 0.49 s |
| `seq 250000 \| gzip \| gunzip` | 0.21 s | 0.48 s |
| `sha256sum` of 20 MiB | 0.20 s | 0.45 s |
| 600,000 system calls | 0.070 s | 0.113 s |
| 300 processes started | 0.033 s | 0.078 s |
| 1 GiB through a pipe | 0.209 s | 0.275 s |
| Postgres in loop-docker, until it accepts connections | 1.6 to 1.8 s | 4.4 to 5.0 s |
| `zstd -19` of 16 MB in loop-docker | 6.9 to 7.2 s | 21.5 to 22 s |
| Elasticsearch 9.5 in loop-docker, until it has started | 56 to 58 s | 185 to 210 s |

Set `ROOMETTE_NATIVE=0` to run all guest user instructions in the Go interpreter. `TestNative` compares an interpreted guest boot with a translated boot. Set `ROOMETTE_A64_TESTS` to a directory containing the upstream static AArch64 Linux instruction-test programs to run `TestNativeInstructions`.

`ROOMETTE_NATIVE_CODE` sets the native translator's code cache size in MiB.

What it does not do yet:

- macOS on AArch64 and Linux on x86-64 are tested. The Linux build for AArch64 passes its tests run inside a guest, where it also boots a guest of its own. The Windows builds and the macOS build for x86-64 compile and have never run, neither the kernel's compiler nor the translators.
- A guest that makes machine code as it runs, such as a Java virtual machine, is still slow: Elasticsearch needs about a minute to start on the M4 and more than three on the EPYC, nearly all of it in translated code. All its threads share the guest's one CPU, the compiler's among them: with the first of the virtual machine's two compilers only (`-XX:TieredStopAtLevel=1` in `ES_JAVA_OPTS`) the start on the M4 takes 35 s. Its interpreter jumps through the cache of where blocks start for every bytecode, and the code that it makes and runs fills the translator's 96 MiB three times during a start, after which all translations are made again.
- A system call still crosses from the kernel's compiled code into Go and from there into translated code, and the same way back. In a loop of nothing but system calls that is about a quarter of the time.
- On x86-64 most of the guest's registers are still in memory, every load and store costs about nine host instructions for the look-up of its address, and the AdvSIMD instructions that none of the workloads above ran run in the Go interpreter. SHA-256 and AES run on the processor's own instructions for them where it has them, and use the Go interpreter on other processors. SHA-512, the instructions of SHA-3 and CRC-32 are worked out in general registers and by carry-less multiplication; SHA-1 runs in the Go interpreter on x86-64.

`ROOMETTE_NATIVE_STATS=1` prints what was translated and what was handed back by kind of instruction (`2`: by instruction). It also times the run, which itself costs about a tenth: translated code, making blocks, the rest of the translator, the kernel, and the kernel's calls of the host by name, with each disk's reads, writes and flushes. On macOS trust these numbers over a CPU profile, which counts code that enters the kernel often, such as page faults and system calls, many times over.

## Acknowledgements

Thank you to Pooya Parsa and the unkernel contributors for making it possible to boot Linux as WebAssembly and run unmodified ARM64 programs inside it. Roomette builds on their kernel port, guest device drivers, linker patches and boot filesystem. Parts of Roomette’s Go interpreter also draw on the ARM64 instruction semantics in their `kwemu` emulator. [unkernel](https://github.com/pithings/unkernel)

We also thank Joel Severin for the original linux-wasm port and linker work on which unkernel and Roomette build. [Joel Severin’s Linux port](https://github.com/joelseverin/linux/tree/wasm-7.0)

## License

Seven Go ARM64 interpreter files adapted from unkernel are licensed under GPL-2.0-or-later. They compile into the Roomette host on arm64 and amd64. Distributing a host binary that includes them brings the combined executable under the GPL, including its corresponding-source requirements. Roomette currently declares no project-wide license for its original Go and assembly code. [Interpreter source](internal/a64/interpreter.go) · [GPL version 2, sections 2 and 3](bundle/LICENSE)

The embedded Linux kernel is GPL-2.0-only, with the Linux syscall exception for applications using its userspace interface. The guest CPU adapter and boot utilities carry GPL-2.0-or-later notices. The initramfs includes BusyBox under GPL version 2, and the static boot utility links musl and LLVM compiler-rt. [Linux licensing rules](https://docs.kernel.org/process/license-rules.html) · [BusyBox license](https://busybox.net/license.html) · [musl copyright](tools/kernel/guest/licenses/musl-COPYRIGHT) · [LLVM runtime license](tools/kernel/guest/licenses/compiler-rt-LICENSE.txt)

The upstream MIT notice covers the components that unkernel identifies as MIT-licensed. [Component notices](bundle/THIRD-PARTY.md) · [Upstream MIT notice](bundle/LICENSE-MIT)
