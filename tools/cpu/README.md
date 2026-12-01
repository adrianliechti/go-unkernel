# Guest CPU conformance

`go test -run TestCPUConformance -v .` runs the same ARM64 and amd64 Linux executables on Roomette's interpreter and with native translation enabled. The checked-in records came from those executables running directly on matching Linux hardware. The initial ARM64 reference used an Apple M4 Max with a native Linux VM. The amd64 reference used an AMD EPYC server.

Each form runs with eight edge-case operand pairs and sixteen reproducible pseudorandom pairs. A record contains the integer result, defined status flags selected by the form, 128 bits of vector state, and eight bytes of scratch memory. A mismatch identifies the form and seed. Floating-point cases use finite inputs and default rounding. The unit and kernel tests also exercise feature masks, instruction and data faults, write permissions, fork/copy-on-write, syscall entry, XMM restoration across a signal and mixed-architecture exec.

Run `python3 tools/cpu/generate.py` to see the number of forms and the reviewed mnemonic families that still lack a dedicated case. CI requires dedicated cases for at least 90% of the mnemonic families in each checked-in user-mode profile. The report counts each family once across its operand sizes. It does not establish full architecture or x86-64 psABI level conformance. The amd64 profile covers the baseline under development, the v2 user instructions, and four v3 scalar extensions (BMI1, BMI2, LZCNT and MOVBE). For SSE4.2 the probe checks all 128 defined control-byte values for each of the four packed string instructions. AVX and AVX-512 need separate inventories and hardware that implements the corresponding levels. An executable can also exercise instructions indirectly in its harness. Those do not count as dedicated cases.

## Updating a reference

Add the form and its defined flag mask to `forms.py`. Record and check the changed architecture on matching Linux hardware. The assembler and object copier are only needed to regenerate the ELF.

```sh
python3 tools/cpu/generate.py --build --arch amd64
python3 tools/cpu/generate.py --record-native --arch amd64
python3 tools/cpu/generate.py --check-native --arch amd64
go test -count=1 -run TestCPUConformance -v .
```

Use `--arch arm64` for the ARM64 probe. Set `CLANG` or `LLVM_OBJCOPY` if the tools use versioned names. ARM64 reference hardware must implement LSE, CRC32, AES, SHA1/SHA2, SHA-512 and SHA-3, and the integer extensions of ARMv8.1 to ARMv8.6 that Roomette advertises: RDM, DotProd, LRCPC and LRCPC2, LSE2, FlagM and FlagM2, PAuth, SB, DIT, DPB and DPB2, and the floating-point ones: FP16, FHM, FCMA, BF16, JSCVT, FRINTTS and AFP. Docker's Linux virtual machine on an Apple M2 or later has all of them. The forms of AFP set FPCR and record FPSR; they leave out FRECPE and FRSQRTE of singles, whose estimate under FPCR.AH is finer on a processor with RPRES, as those are, than on Roomette's, which does not have it. Pointer authentication runs with that processor's keys, so its forms only compute what the keys do not change: a stripped pointer, a pointer signed and authenticated again, a branch or load through one. The amd64 reference requires v2 plus BMI1, BMI2, LZCNT and MOVBE. CI checks the live native result and the Roomette runs on each host architecture. Linux handles the probes as ordinary user executables. Their outputs contain offsets and values independent of addresses, clock frequency and CPU vendor.
