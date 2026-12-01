# Roomette

Roomette runs a Linux guest inside a Go process. It builds upstream Linux for WebAssembly using a kernel port maintained in this repository. The Go package compiles the embedded kernel to native code and runs unmodified ARM64 Linux programs and experimental x86-64 Linux user space. The kernel selects each process's instruction set when it loads the ELF. It runs on ARM64 and x86-64 hosts using Go and assembly, without cgo, a hypervisor or a helper process.

## Install

Use Go 1.26 or later.

```sh
go get github.com/adrianliechti/roomette
```

The embedded kernel and initramfs add about 9.3 MiB to the executable.

## Guest executable compatibility

The bundled kernel runs little-endian Linux ELF64 programs. Both guest architectures have been tested on macOS with Apple silicon and on Linux with AMD EPYC.

| Guest executable | ARM64 host (`arm64`) | x86-64 host (`amd64`) |
| --- | --- | --- |
| AArch64 Linux ELF64 (`linux/arm64`), ARMv8.0 up to what Docker's Linux VM offers on Apple silicon | Translates blocks to ARM64, with a Go interpreter for remaining instructions | Translates blocks to x86-64, with a Go interpreter for remaining instructions |
| x86-64 Linux ELF64 (`linux/amd64`, baseline, v2 or v3) | Experimental. Translates blocks to ARM64, with a Go interpreter for remaining instructions | Experimental. Translates blocks to x86-64, with a Go interpreter for remaining instructions |
| x86-64 Linux ELF64 requiring v4 (AVX-512), or AArch64 requiring SVE, SME or MTE | Unsupported | Unsupported |
| Other Linux ELF targets, including 32-bit Arm, i386 and RISC-V | Unsupported | Unsupported |
| macOS Mach-O, Windows PE or a standalone Wasm/WASI guest program | Unsupported | Unsupported |

At startup, Roomette compiles the Wasm kernel to host machine code and Linux boots the ARM64 initramfs. When a process calls `execve` on an ELF file, Linux reads its machine type and selects the corresponding guest CPU. An ARM64 shell can therefore launch an amd64 child on either host. The same guest kernel handles system calls and page faults for both. The amd64 CPU exposes x86-64-v3: AVX, AVX2, FMA, F16C, BMI1, BMI2, LZCNT, MOVBE and XSAVE on top of v2 (`ROOMETTE_X64_V3=0` offers v2 and the scalar v3 extensions). The AArch64 CPU exposes what Docker's Linux VM reports on Apple silicon, `/proc/cpuinfo` and AT_HWCAP alike: AES, PMULL, SHA1, SHA2, SHA3, SHA512, CRC32, LSE and LSE2, RDM, DotProd, FP16 and FHM, BF16, FCMA, JSCVT, FRINT32/64, LRCPC and LRCPC2, FlagM and FlagM2, DPB and DPB2, DIT, SB, pointer authentication and AFP. Pointer authentication uses an implementation defined algorithm whose PAC is zero, so a signed pointer looks unsigned and a failed authentication leaves a pointer that faults where Apple's processors trap. `TestCPULevels` runs a program built for each level and compares what it prints with what an AMD EPYC and an Apple M4 printed. [amd64 instruction coverage](#amd64-guests-and-cpu-tests)

To check a program's format and target CPU, run `file ./app` on the host. To run a static Linux ELF, put its bytes in `Config.InitFiles["app"]` and invoke `/app` from the init script below. A dynamically linked ELF also needs its matching Linux loader and shared libraries in the guest filesystem. A script runs through the guest interpreter named on its `#!` line.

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
| [amd64](examples/amd64) | Running a static Linux x86-64 executable with arguments on an ARM64 or amd64 host. |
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
| Guest CPU | Roomette translates both AArch64 and x86-64 guest instructions on arm64 and amd64 hosts. Each guest CPU has a Go interpreter for instructions its translator hands back. Guest memory, system calls and exceptions use the same Wasm Linux kernel. The kernel calls these through a small C adapter. The bundle builds without the upstream Zig emulator, `kwemu`. |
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

Linux supplies the user register frame, page tables and instruction budget through `cpu_run` for AArch64 or `cpu_x64_run` for x86-64. The Go host runs AArch64 user code on both supported host architectures. The translators in `internal/a64` compile guest instructions one block at a time.

- A load or store first looks the guest address up in a table of the pages seen so far, and then runs on the host address. The table holds 262,144 pages, 1 GiB of the guest's memory at a time, and takes memory only for the part of it that is used.
- A branch inside a page jumps to the translation of its target. Calls, returns and branches to another page go through a cache of where blocks start.
- On AArch64 the translator can copy supported instructions that only compute on registers. The host has eight registers fewer for the guest than the guest has, so eight guest registers live in memory, and an instruction that names one loads or stores it around the copy. They are x11 to x18, the ones that code names least; the registers whose numbers the host needs for itself take the host registers that these leave free. Flags, floating point and AdvSIMD run on the processor itself, with the guest's FPCR: half precision and the other floating-point extensions up to ARMv8.7 are copied where the processor has them. A processor without FEAT_AFP leaves the guest to the interpreter while it has FPCR's FIZ, AH or NEP set, and one with FEAT_RPRES leaves it FRECPE and FRSQRTE of singles under AH, whose estimate is finer there than on the guest's processor.
- On x86-64 every instruction is rewritten. Eight of the guest's registers, the ones that code names most (x0 to x4, x8, x19 and the stack pointer), are in host registers; the others stay in memory. The guest's flags are kept as x86 flags. Floating point is SSE2's while the guest's FPCR is 0, and a result that the two architectures could disagree on (a NaN, a denormal, a conversion out of range) is not kept. Half precision, BFloat16 and the other floating-point extensions are the interpreter's. AdvSIMD has translations for what C libraries, checksums and a Java virtual machine run most.
- A translation does not depend on the address that the guest has the code at. Linux loads a program at another address in every process, and all of them run the one translation of each physical page.
- A guest may store into a page that it also runs code from, as a program that compiles while it runs does all the time. The translator hears of the first such store and then lets the guest write as it likes. When code next runs from the page it compares the page with what the page's blocks were made from: the blocks whose own instructions changed are made again, and the others stay. `ic ivau` asks for the same look at code that the kernel wrote, and the next instruction fetch uses the updated code.

The Go interpreter executes instructions the native translator hands back, including floating-point and AdvSIMD operations that the host cannot execute directly. Both paths share the register frame, exclusive monitor and page-table format. They report system calls, faults, breakpoints, illegal instructions, alignment faults, interrupts and exhausted budgets to Linux. The interpreter completes the tail of a budget when a full native block would exceed it.

x86-64 guest code runs through `internal/x64`. On both hosts its translator makes blocks the same way: one physical page each, whatever address the guest has it at, with a table of the guest's pages for loads and stores (262,144 of them), a cache of where blocks start and the same comparison of pages that the guest stores into. One engine keeps the blocks, the tables and the links between blocks for both hosts; what differs is the code that a block is made of. A block ends where one that exists already begins, and jumps there: code that runs into a place which something jumped to before is not translated a second time.

Accesses of a block through one register that nothing changes between them, a function's frame through the stack pointer or the fields of one structure, share one look at the table: the first of them looks up the page of all the bytes that they reach, at most a KiB, and the others take what it found. Where those bytes are not all in one page that the table has, the rest of the block runs from a second copy of its code, in which every access looks for itself. A block does not look for a pending interrupt: Go raises one only between runs of translated code, or while it fills the table or links a block, and then makes the budget run out at the next block.

On x86-64 hosts:

- Most instructions run as the guest wrote them, written again with the host's registers and with the host's address for a memory operand. Eleven of the guest's general registers are in host registers: RAX, RCX, RDX, RBX, RBP, RSI, RDI and R10 in their own, RSP, R12 and R13 in others. R8, R9, R11, R14 and R15 are in memory, which leaves the host three registers to work with and one for its state. Of R8 to R15, the three with a host register are the ones that the code of a C compiler and of a Java virtual machine names most. The XMM registers are the host's, and so are the YMM registers when the guest is offered AVX: an instruction of AVX, AVX2, FMA or F16C then runs as the guest wrote it, but for gathers and masked loads and stores, and those that the host's processor lacks, which are the interpreter's. Their upper halves are loaded only when one of them is not zero, which keeps SSE code fast on Intel's processors.
- The guest's flags stay in the host's flags. Looking an address up changes them, so the translator works out for every block where something still reads the flags, and saves and restores them around the look-ups there. A jump to another page finds its block without reading or changing a flag.
- Only the instructions on a list run on the host. System calls, x87 and MMX, the other string instructions and everything that could trap or reach the host's own state go to the Go interpreter, one instruction at a time. A division runs on the host after a test that it cannot trap there. A repeated MOVS or STOS that stays inside the pages it starts in is the host's own instruction on the host's addresses; one that does not is the interpreter's, which copies or fills up to a page each time.
- A run of pushes, or of pops that a return may end, looks the stack's page up once.
- An instruction that ends in the next page is translated with the bytes that it has there. Its block is made again where another mapping has other bytes there.

On ARM64 hosts every instruction is written again for the host:

- All sixteen general registers of the guest are in host registers, X0 to X15, and its XMM registers in V0 to V15.
- The guest's flags are the host's. N, Z and V are SF, ZF and OF. C is CF inverted, which is what a comparison leaves on ARM64, so that each of the guest's conditions is one of the host's. Inside a block the translator knows where C is CF itself, after an addition for one, and inverts it only where something needs the other sense. PF and AF, which ARM64 does not have, are kept as the values they are computed from. Looking an address up changes no flag. An instruction computes only the flags that something reads before they are set again, or that a fault would show: an access of a group cannot fault once the group's page is found.
- Floating point of SSE runs on the host's with FPCR's alternate handling where the processor has it (ARMv8.7, the Apple M2 and later): the NaNs, the minimum and maximum, and the merging of a scalar result into its register are then those of x86-64, and an instruction of the guest is one of the host. On other processors a result that is a NaN is the interpreter's to compute again, and a minimum or maximum is a comparison. A conversion to an integer that does not fit gives the guest's one value for that.
- A division runs on the host after tests that it cannot trap there; one of 64 bits whose dividend has an upper half, as a division of more than one word has, runs in a stub of two steps of 32 bits. A repeated MOVS or STOS that stays inside the pages it starts in is a loop over the host's addresses.
- The packed string comparisons of SSE4.2, which glibc takes for `strcmp`, `strspn` and `strcspn` on a processor without AVX2, as the guest's is with `ROOMETTE_X64_V3=0`, are AdvSIMD code: every element of one operand against the other's, for all four aggregations, both polarities and both outputs. A loop of Ubuntu's busybox shell runs in less than half the time it took when they were the interpreter's.
- The instructions of AVX and AVX2, for a guest that is offered them, are AdvSIMD code too: the lower halves of the YMM registers are V0 to V15, and the upper halves stay in the register frame, where an instruction of 256 bits loads and stores them around the host's instructions for each half. Gathers look up each element's page. BMI1 and BMI2 are the host's shifts, rotates, bit clears and multiplications, and MOVBE a load or store with REV. glibc's AVX2 `strlen` scan runs at the speed of its SSE2 one, a hundred times what it ran at in the interpreter. On short strings its functions for AVX2 cost a nanosecond or two more per call than those for SSE4.2 and SSE2 that it takes with `ROOMETTE_X64_V3=0`: each upper half goes through the frame, and VZEROUPPER stores all sixteen. On the M4 Ubuntu's busybox `sort` takes 9% longer with them.
- So is their floating point. The fused multiply-adds of FMA are FMADD, FMLA and FMLS, which round once as the guest's do; with the alternate handling they also give the NaN that AMD's processors give, the first of the multiplied, then the addend. A comparison is FCMEQ, FCMGE or FCMGT for any of the 32 predicates, and the conversions are FCVTL, FCVTN, SCVTF, FCVTZS and the FRINT that VROUND's constant names. Where the host would raise another exception than the guest, as for a comparison with a NaN, a conversion that may not fit or, without the alternate handling, a result that is a NaN, the instruction runs again on the interpreter, which tests compare with an AMD EPYC: register for register, MXCSR's flags and the signal of an exception that is not masked included. VCVTPS2PH, VDPPS, VDPPD, the horizontal sums and the approximations are the interpreter's, as the instructions of SSE are that some of them extend.
- Cross-page accesses, faults and the first store into a page with translated code go back to the interpreter at the original instruction, with every flag as the guest's processor would have left it.
- Processors without the flag instructions of ARMv8.4 and ARMv8.5 run the same translations with a few more instructions: the Linux build finds out from the kernel, and every Apple silicon Mac has them.

Set `ROOMETTE_X64_NATIVE=0` to leave x86-64 code to the interpreter while AArch64 code is still translated. The default x86-64 code cache is 120 MiB on ARM64 hosts, where a branch reaches 128 MiB, and 256 MiB on amd64 hosts. Roomette maps it when the first x86-64 program runs. On the EPYC, PostgreSQL 19 from the amd64 image is ready 4.7 to 4.9 s after the process starts, and from the arm64 image after 4.6 s. Elasticsearch 9.5.7 has started after 244 s from the amd64 image and after 217 s from the arm64 image.

On an Apple M4, Timmy has PostgreSQL from the cached amd64 image accepting connections 1.9 to 2.0 s after the process starts, and from the arm64 image after 1.6 to 1.75 s; with `ROOMETTE_X64_NATIVE=0` the amd64 image takes about two minutes. Elasticsearch 9.5.7 has started after 74 s from the amd64 image and after 57 s from the arm64 image.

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
- On ARM64 hosts the translator of x86-64 guests leaves x87 and MMX instructions but FNSTCW and FLDCW, system calls, the string instructions other than a repeated MOVS or STOS, a signed division whose dividend has an upper half and the rest of what it has no translation for to the interpreter.
- A guest that is told of fewer CPU features than the bundle has (`kw.x86isa`) runs its x86-64 code on the interpreter alone, on either host. With `kw.isa`, one that lacks a floating-point extension or one of the eight extensions that ARMv8.0 code may have runs its AArch64 code on the interpreter alone; the other extensions can be turned off one by one.
- The interpreter raises the exceptions that MXCSR records as an AMD EPYC does, masked or not. Translated code on ARM64 hosts takes them from FPSR, which also reports a denormal input where x86-64 does not, for a conversion to an integer say.
- The same-ISA translator of x86-64 guests leaves x87 and MMX instructions, system calls and the string instructions other than a repeated MOVS or STOS to the interpreter, which costs a few hundred nanoseconds every time. Flags that nothing reads any more may have other values in a signal handler's context than the processor would have left. Code that the kernel itself writes into a page is seen when the kernel flushes the page's mapping, as it does for `ptrace`, and not after a plain `read` into memory that code already ran from.
- A system call still crosses from the kernel's compiled code into Go and from there into translated code, and the same way back. In a loop of nothing but system calls that is about a quarter of the time.
- On x86-64 most of the guest's registers are still in memory, every load and store costs about nine host instructions for the look-up of its address, and the AdvSIMD instructions that none of the workloads above ran run in the Go interpreter. SHA-256 and AES run on the processor's own instructions for them where it has them, and use the Go interpreter on other processors. SHA-512, the instructions of SHA-3 and CRC-32 are worked out in general registers and by carry-less multiplication; SHA-1 runs in the Go interpreter on x86-64.

`ROOMETTE_NATIVE_STATS=1` prints what was translated and what was handed back by kind of instruction (`2`: by instruction). It also times the run, which itself costs about a tenth: translated code, making blocks, the rest of the translator, the kernel, and the kernel's calls of the host by name, with each disk's reads, writes and flushes. On macOS trust these numbers over a CPU profile, which counts code that enters the kernel often, such as page faults and system calls, many times over.

## amd64 guests and CPU tests

These commands build the Go assembler as a static Linux x86-64-v2 executable and run it from the repository root.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v2 go build -o /tmp/amd64-asm cmd/asm
go run ./examples/amd64 /tmp/amd64-asm -V
```

The second command runs on your host. On ARM64, Roomette selects the ARM64 translator automatically. Supply your own static amd64 Linux executable and its arguments in place of `/tmp/amd64-asm -V`.

The bundle lists `arm64 amd64` in its `roomette.guest_arches` section. Guest programs see the same amd64 features on either host.

| Guest target | Current support |
| --- | --- |
| x86-64 baseline | Integer, syscall, x87, MMX and SSE/SSE2 paths used by Alpine, PostgreSQL and the CPU tests. Instruction and floating-point exception coverage is partial. |
| x86-64-v2 | Roomette implements and advertises CX16, LAHF/SAHF, POPCNT, SSE3, SSSE3, SSE4.1 and SSE4.2. The Linux loader sees the enabled features through CPUID. Native hardware supplies the reference results for scalar and packed forms, including all SSE4.2 string comparison modes. Separate tests cover memory faults and feature masking. |
| x86-64-v3 | Roomette implements and advertises all of it: BMI1, BMI2, LZCNT and MOVBE, XGETBV, XSAVE, XSAVEOPT, XSAVEC and XRSTOR, and AVX, AVX2, FMA and F16C with 256-bit state. `ROOMETTE_X64_V3=0` offers only what x86-64-v2 has and the scalar instructions of v3. The VEX decoder was checked against GNU objdump, LLVM and an AMD EPYC over half a million encodings, and the floating point of AVX, FMA and F16C against the EPYC over 1.2 million instructions with special numbers, every rounding, denormals taken for zero and flushed, and masked and unmasked exceptions: results, MXCSR and signals agree exactly. |
| x86-64-v4 | AVX-512F, BW, CD, DQ and VL are future work, including ZMM and mask-register state. |

The kernel queries the Go CPU for its supported extensions at boot. It applies the kernel feature mask before reporting extensions to guest processes. These levels share the same Linux syscall ABI. [x86-64 psABI feature table](https://gitlab.com/x86-psABIs/x86-64-ABI/-/blob/master/x86-64-ABI/low-level-sys-info.tex)

`go test -run TestCPUConformance -v .` compares both execution modes with records from native ARM64 and amd64 Linux hardware. `python3 tools/cpu/generate.py` reports dedicated forms and missing mnemonic families in the reviewed profiles. [Conformance suite and reference procedure](tools/cpu)

## Acknowledgements

Thank you to Pooya Parsa and the unkernel contributors for making it possible to boot Linux as WebAssembly and run unmodified ARM64 programs inside it. Roomette builds on their kernel port, guest device drivers, linker patches and boot filesystem. Parts of Roomette’s Go interpreter also draw on the ARM64 instruction semantics in their `kwemu` emulator. [unkernel](https://github.com/pithings/unkernel)

Thank you to Jeremy Su and Pooya Parsa for the x86-64 user-mode work. Roomette imports the mixed-architecture Linux patches and register ABI. Its segment handling draws on Jeremy’s implementation. [unkernel PR #100](https://github.com/pithings/unkernel/pull/100)

We also thank Joel Severin for the original linux-wasm port and linker work on which unkernel and Roomette build. [Joel Severin’s Linux port](https://github.com/joelseverin/linux/tree/wasm-7.0)

## License

The Go ARM64 interpreter files and amd64 segment handling adapted from unkernel carry GPL-2.0-or-later notices. They compile into the Roomette host on arm64 and amd64. Distributing a host binary that includes them brings the combined executable under the GPL, including its corresponding-source requirements. Roomette currently declares no project-wide license for its original Go and assembly code. [Interpreter source](internal/a64/interpreter.go) · [GPL version 2, sections 2 and 3](bundle/LICENSE)

The embedded Linux kernel is GPL-2.0-only, with the Linux syscall exception for applications using its userspace interface. The guest CPU adapter and boot utilities carry GPL-2.0-or-later notices. The initramfs includes BusyBox under GPL version 2, and the static boot utility links musl and LLVM compiler-rt. [Linux licensing rules](https://docs.kernel.org/process/license-rules.html) · [BusyBox license](https://busybox.net/license.html) · [musl copyright](tools/kernel/guest/licenses/musl-COPYRIGHT) · [LLVM runtime license](tools/kernel/guest/licenses/compiler-rt-LICENSE.txt)

The upstream MIT notice covers the components that unkernel identifies as MIT-licensed. [Component notices](bundle/THIRD-PARTY.md) · [Upstream MIT notice](bundle/LICENSE-MIT)
