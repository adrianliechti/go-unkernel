#!/usr/bin/env python3
"""Build the freestanding instruction probes. Expected results come from native Linux."""
import argparse
import gzip
import hashlib
import json
import os
import platform
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
from collections import Counter

sys.dont_write_bytecode = True
import forms

ROOT = Path(__file__).resolve().parents[2]
OUTPUT = ROOT / "testdata/cpu"
ROWS = [
    (0, 1), (1, 0), (0xffffffffffffffff, 1),
    (0x7fffffffffffffff, 1), (0x8000000000000000, 0xffffffffffffffff),
    (0x807fff017f00ff80, 0x018001ff07ff0020),
    (0x0123456789abcdef, 0xfedcba9876543210), (0x55555555aaaaaaaa, 0xaaaaaaaa55555555),
]
# A fixed xorshift sequence adds reproducible full-width operands.
state = 0x8db72ac09f135eed
def next_word():
    global state
    state ^= (state << 13) & 0xffffffffffffffff
    state ^= state >> 7
    state ^= (state << 17) & 0xffffffffffffffff
    return state

ROWS += [(next_word(),next_word()) for _ in range(16)]

# Keep both packed singles and doubles finite. Integer templates additionally
# see the full carry, signed-overflow and partial-register patterns above.
FP = (0x3ff000003f800000, 0x4008000040200000, 0x400000003fa00000, 0x401000003fc00000)
RECORD = 40


def header(machine):
    return f'''
.text
header:
    .ascii "\\177ELF\\2\\1\\1"
    .zero 9
    .short 2,{machine}
    .long 1
    .quad 0x400000+(start-header),64,0
    .long 0
    .short 64,56,1,0,0,0
    .long 1,5
    .quad 0,0x400000,0x400000,end-header,end-header,4096
'''


def arm_driver(size):
    return f'''
start:
    movz x9,#{size & 65535}
    movk x9,#{size >> 16},lsl #16
    sub sp,sp,x9
    mov x24,sp
    add x21,sp,#32
    mov x22,x21
    adr x20,table
form_loop:
    adr x19,inputs
sample_loop:
    ldp x0,x1,[x19]
    ldr x4,[x19,#16]
    msr nzcv,x4
    ldp q0,q1,[x19,#32]
    mov x3,x24
    stp x0,x1,[x3]
    adr x10,table
    ldrsw x11,[x20]
    add x10,x10,x11
    blr x10
    mrs x5,nzcv
    ldr w23,[x20,#4]
    and x5,x5,x23
    stp x0,x5,[x21]
    str q0,[x21,#16]
    ldr x5,[x24]
    str x5,[x21,#32]
    add x21,x21,#40
    add x19,x19,#64
    adr x10,inputs_end
    cmp x19,x10
    b.ne sample_loop
    add x20,x20,#8
    adr x10,table_end
    cmp x20,x10
    b.ne form_loop
    mov x1,x22
    sub x2,x21,x22
write_loop:
    mov x0,#1
    mov x8,#64
    svc #0
    cmp x0,#0
    b.le failed
    add x1,x1,x0
    subs x2,x2,x0
    b.ne write_loop
    mov x0,#0
    b done
failed: mov x0,#1
done: mov x8,#93
    svc #0
'''


def x86_driver(size):
    return f'''
start:
    sub ${size},%rsp
    mov %rsp,%rbp
    lea 32(%rsp),%r14
    mov %r14,%r15
    lea table(%rip),%r13
form_loop:
    lea inputs(%rip),%r12
sample_loop:
    movl $0x1f80,16(%rbp)
    ldmxcsr 16(%rbp)
    pushq 24(%r12)
    popfq
    mov (%r12),%rax
    mov 8(%r12),%rcx
    movdqu 32(%r12),%xmm0
    movdqu 48(%r12),%xmm1
    mov %rbp,%rsi
    mov %rax,(%rsi)
    mov %rcx,8(%rsi)
    lea table(%rip),%r10
    movslq (%r13),%r11
    lea (%r10,%r11),%r10
    call *%r10
    pushfq
    pop %rdx
    and 4(%r13),%edx
    mov %rax,(%r14)
    mov %rdx,8(%r14)
    movdqu %xmm0,16(%r14)
    mov (%rbp),%rdx
    mov %rdx,32(%r14)
    add $40,%r14
    add $64,%r12
    lea inputs_end(%rip),%r10
    cmp %r10,%r12
    jne sample_loop
    add $8,%r13
    lea table_end(%rip),%r10
    cmp %r10,%r13
    jne form_loop
    mov %r15,%rsi
    mov %r14,%rdx
    sub %r15,%rdx
write_loop:
    mov $1,%edi
    mov $1,%eax
    syscall
    test %rax,%rax
    jle failed
    add %rax,%rsi
    sub %rax,%rdx
    jne write_loop
    xor %edi,%edi
    jmp done
failed: mov $1,%edi
done: mov $60,%eax
    syscall
'''


def assembly(arch, cases):
    size = (len(cases) * len(ROWS) * RECORD + 64 + 15) & ~15
    arm = arch == "arm64"
    parts = [header(183 if arm else 62), (arm_driver if arm else x86_driver)(size)]
    for i, case in enumerate(cases):
        parts += [f"case_{i}:\n{case.code}\nret"]
    parts += [".balign 16", "table:"]
    parts += [f".long case_{i}-table,{case.flags}" for i, case in enumerate(cases)]
    parts += ["table_end:", ".balign 16", "inputs:"]
    for i, (a,b) in enumerate(ROWS):
        status = (0, 0xf, 6, 9, 2, 5, 0xc, 3)[i%8]
        eflags = 2 | (0, 0x8d5, 0x45, 0x880, 1, 0x84, 0x41, 0x811)[i%8]
        words = [a, b, status << 28, eflags, *(FP[(j+i)%4] for j in range(4))]
        parts.append(".quad " + ",".join(map(hex, words)))
    parts += ["inputs_end:", "end:"]
    return "\n".join(parts) + "\n"


def family(arch, name):
    import re
    if name == "movq xmm":
        return "movq"
    key = name.split()[0].split(".")[0]
    if arch == "amd64":
        match = re.fullmatch(r"(mov|add|adc|sub|sbb|cmp|and|or|xor|test|xchg|xadd|inc|dec|not|neg|shl|shr|sar|rol|ror|rcl|rcr|bt|btc|btr|bts|bsf|bsr|imul|shld|shrd)[bwlq]", key)
        if match:
            return match.group(1)
        if name.startswith("lock."):
            return name.split(".")[1]
        if name.startswith("rep."):
            return name.split(".")[1]
    return key


def coverage(arch, cases):
    # The declared inventory is reviewed separately from the generated cases.
    # Missing cases stay visible and newly assembled forms do not shrink it.
    catalog = set()
    for line in (Path(__file__).parent / (arch + ".profile")).read_text().splitlines():
        catalog.update(line.partition("#")[0].split())
    tested = {family(arch, c.name) for c in cases}
    missing = sorted(catalog - tested)
    print(f"  reviewed mnemonic families: {len(catalog)-len(missing)}/{len(catalog)}")
    print("  without a dedicated form: " + (", ".join(missing) or "none"))
    return len(catalog)-len(missing), len(catalog)


def check_native(out, arch, count, record):
    import sys
    elf = out / (arch + ".elf")
    result = subprocess.run([elf.resolve()], check=True, stdout=subprocess.PIPE).stdout
    if len(result) != count * len(ROWS) * RECORD:
        sys.exit(f"{arch}: incomplete native output ({len(result)} bytes)")
    golden = out / (arch + ".golden.gz")
    if record:
        golden.write_bytes(gzip.compress(result, mtime=0))
    else:
        expected = gzip.decompress(golden.read_bytes())
        if result != expected:
            if len(result) != len(expected):
                sys.exit(f"{arch}: reference and native output lengths differ")
            i = next(i for i, (a,b) in enumerate(zip(result, expected)) if a != b)
            labels = json.loads(elf.with_suffix(".json").read_text())["forms"]
            row = i // RECORD
            sys.exit(f"{arch}: hardware mismatch at {labels[row//len(ROWS)]}, seed {row%len(ROWS)}")
        print(f"  native {arch}: all {count*len(ROWS)} records matched")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", action="store_true", help="reassemble the two ELF probes and their form indexes")
    parser.add_argument("--output", type=Path, default=OUTPUT)
    parser.add_argument("--arch", choices=["arm64", "amd64"])
    parser.add_argument("--min-coverage", type=int, choices=range(101), metavar="PERCENT",
                        default=0, help="minimum family coverage of each reviewed profile")
    operation = parser.add_mutually_exclusive_group()
    operation.add_argument("--check-native", action="store_true", help="compare the native CPU with the recorded results")
    operation.add_argument("--record-native", action="store_true", help="replace the reference with the native CPU output")
    args = parser.parse_args()
    for arch, triple, cases in [
        ("arm64", "aarch64-linux-gnu", forms.arm64()),
        ("amd64", "x86_64-linux-gnu", forms.amd64()),
    ]:
        if args.arch and args.arch != arch:
            continue
        names = [c.name for c in cases]
        if len(set(names)) != len(names):
            raise ValueError(f"duplicate {arch} form")
        print(f"{arch}: {len(cases)} forms, {len(cases)*len(ROWS)} hardware comparisons")
        print("  " + ", ".join(f"{k}={v}" for k,v in sorted(Counter(c.group for c in cases).items())))
        covered, total = coverage(arch, cases)
        if total == 0 or 100 * covered < args.min_coverage * total:
            sys.exit(f"{arch}: {covered}/{total} families, minimum {args.min_coverage}%")
        if args.check_native or args.record_native:
            if args.build:
                parser.error("rebuild the ELF before recording or checking it")
            host = {"x86_64":"amd64","aarch64":"arm64"}.get(platform.machine())
            if platform.system() != "Linux" or host != arch:
                parser.error(f"run with --arch {arch} on matching Linux hardware")
            check_native(args.output, arch, len(cases), args.record_native)
        if not args.build:
            continue
        out=args.output
        out.mkdir(parents=True,exist_ok=True)
        with tempfile.TemporaryDirectory() as tmp:
            source=Path(tmp)/"probe.S"
            obj=Path(tmp)/"probe.o"
            source.write_text(assembly(arch,cases))
            flags=["-march=armv8.6-a+crypto+sha3+crc+lse+fp16+fp16fml"] if arch=="arm64" else []
            subprocess.run([os.getenv("CLANG","clang"),"-target",triple,*flags,"-c",source,"-o",obj],check=True)
            copier=os.getenv("LLVM_OBJCOPY") or shutil.which("llvm-objcopy") or "objcopy"
            elf=out/(arch+".elf")
            subprocess.run([copier,"--only-section=.text","-O","binary",obj,elf],check=True)
            elf.chmod(0o755)
        index={"seeds":len(ROWS),"record_bytes":RECORD,"elf_sha256":hashlib.sha256(elf.read_bytes()).hexdigest(),
               "forms":names}
        (out/(arch+".json")).write_text(json.dumps(index,indent=2)+"\n")


if __name__ == "__main__":
    main()
