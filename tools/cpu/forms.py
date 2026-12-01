"""Instruction forms and masks for the hardware differential suite.

Each body receives two scalar and two vector operands. Return the result in
x0/v0 or RAX/XMM0. The harness also records the first eight scratch bytes.
"""
from dataclasses import dataclass


@dataclass(frozen=True)
class Form:
    group: str
    name: str
    code: str
    flags: int


def arm64():
    forms = []

    def add(group, name, code, flags=0xf0000000):
        forms.append(Form(group, name, code, flags))

    for width in ("w", "x"):
        a, b = width + "0", width + "1"
        for op in "add adds sub subs adc adcs sbc sbcs and ands orr eor bic bics orn eon lsl lsr asr ror mul smulh umulh udiv sdiv".split():
            if width == "w" and op in ("smulh", "umulh"):
                continue
            add("integer", f"{op} {width}", f"{op} {a}, {a}, {b}")
        for op in "clz cls rbit rev rev16".split():
            add("integer", f"{op} {width}", f"{op} {a}, {a}")
        for op in ("madd", "msub"):
            add("integer", f"{op} {width}", f"{op} {a}, {a}, {b}, {b}")
        for op in ("sbfm", "ubfm", "bfm"):
            add("integer", f"{op} {width}", f"{op} {a}, {b}, #3, #13")
        for op in ("csel", "csinc", "csinv", "csneg"):
            for cond in ("eq", "lt", "hi"):
                add("condition", f"{op} {width} {cond}", f"{op} {a}, {a}, {b}, {cond}")
        for op in ("ccmp", "ccmn"):
            add("condition", f"{op} {width}", f"{op} {a}, {b}, #10, eq")
        for op in ("cmp", "cmn", "tst"):
            add("flags", f"{op} {width}", f"{op} {a}, {b}")
    for op in ("ldr", "ldur", "ldar", "ldxr"):
        add("memory", op, f"{op} x0, [x3]")
    for op in ("ldrb", "ldrh", "ldrsb", "ldrsh", "ldrsw"):
        reg = "w0" if op in ("ldrb", "ldrh") else "x0"
        add("memory", op, f"{op} {reg}, [x3]")
    for op in ("str", "stur", "stlr", "strb", "strh"):
        reg = "w1" if op in ("strb", "strh") else "x1"
        add("memory", op, f"{op} {reg}, [x3]")
    add("memory", "ldp", "ldp x0,x1,[x3]\n eor x0,x0,x1")
    add("memory", "stp", "stp x1,x0,[x3]")
    add("atomic", "stxr", "1: ldxr x4,[x3]\n stxr w0,x1,[x3]\n cbnz w0,1b")
    for op in "ldadd ldclr ldeor ldset ldsmax ldsmin ldumax ldumin swp cas".split():
        add("atomic", op, f"{op} x1,x0,[x3]" if op != "cas" else "cas x0,x1,[x3]")
    for op in "cbz cbnz tbz tbnz".split():
        operands = "x0,#3" if op.startswith("tb") else "x0"
        add("branch", op, f"{op} {operands},1f\n mov x0,#1\n b 2f\n1: mov x0,#2\n2:")
    for op in "crc32b crc32cb crc32h crc32ch crc32w crc32cw crc32x crc32cx".split():
        add("crc", op, f"{op} w0,w0,{'x1' if op.endswith('x') else 'w1'}")
    for op in "and orr eor bic orn bsl bit bif".split():
        add("simd", op, f"{op} v0.16b,v0.16b,v1.16b")
    for op in "add sub mul cmeq cmgt cmge cmhi cmhs smax smin umax umin sqadd uqadd sqsub uqsub shadd uhadd srhadd urhadd sabd uabd zip1 zip2 uzp1 uzp2 trn1 trn2".split():
        for lane in ("16b", "8h", "4s"):
            add("simd", f"{op} {lane}", f"{op} v0.{lane},v0.{lane},v1.{lane}")
    for op in "cnt not rev16 rev32 rev64".split():
        add("simd", f"{op} 16b", f"{op} v0.16b,v0.16b")
    add("simd", "ext", "ext v0.16b,v0.16b,v1.16b,#7")
    for op in ("shl", "ushr", "sshr", "sli", "sri"):
        add("simd", f"{op} 4s", f"{op} v0.4s,v0.4s,#5")
    for w in ("s", "d"):
        a, b = w+"0", w+"1"
        for op in "fadd fsub fmul fdiv fmin fmax fminnm fmaxnm fnmul".split():
            add("float", f"{op} {w}", f"{op} {a},{a},{b}")
        for op in "fneg fabs fsqrt frintn frintm frintp frintz".split():
            add("float", f"{op} {w}", f"{op} {a},{a}")
        add("float", f"fcmp {w}", f"fcmp {a},{b}")
        add("float", f"fcsel {w}", f"fcsel {a},{a},{b},gt")
    for op in ("aese", "aesd"):
        add("crypto", op, f"{op} v0.16b,v1.16b")
    for op in ("aesmc", "aesimc"):
        add("crypto", op, f"{op} v0.16b,v0.16b")
    add("crypto", "pmull", "pmull v0.1q,v0.1d,v1.1d")
    for op in ("sha1c","sha1m","sha1p"):
        add("crypto",op,f"{op} q0,s1,v1.4s")
    add("crypto","sha1h","sha1h s0,s1")
    for op in ("sha1su0","sha256su1"):
        add("crypto",op,f"{op} v0.4s,v1.4s,v1.4s")
    for op in ("sha1su1","sha256su0"):
        add("crypto",op,f"{op} v0.4s,v1.4s")
    for op in ("sha256h","sha256h2"):
        add("crypto",op,f"{op} q0,q1,v1.4s")
    for op in ("tbl","tbx"):
        add("simd",op,f"{op} v0.16b,{{v0.16b}},v1.16b")
    for op in ("smaddl","umaddl"):
        add("integer",op,f"{op} x0,w0,w1,x1")
    for op in ("movk","movn","movz"):
        add("integer",op,f"{op} x0,#0xbeef,lsl #32")
    for name,code in {
        "extr":"extr x0,x0,x1,#29","adr":"adr x4,1f\n1: adr x0,1b\n sub x0,x0,x4",
        "ldaxr":"ldaxr x0,[x3]", "stlxr":"1: ldaxr x4,[x3]\n stlxr w0,x1,[x3]\n cbnz w0,1b",
        "fcvt":"fcvt d0,s1","fcvtzs":"fcvtzs x0,d1","fmadd":"fmadd d0,d0,d1,d1",
        "fmov":"fmov x0,d1", "scvtf":"scvtf d0,x0","ucvtf":"ucvtf d0,x0",
    }.items():
        group = "float" if name.startswith(("f","scvt","ucvt")) else "integer"
        add(group,name,code)
    return forms


def amd64():
    forms = []

    def add(group, name, code, flags=0x8d5):
        forms.append(Form(group, name, code, flags))

    for suffix, a, b in (("b","%al","%cl"), ("w","%ax","%cx"), ("l","%eax","%ecx"), ("q","%rax","%rcx")):
        for op in "mov add adc sub sbb cmp and or xor test xchg xadd".split():
            add("integer", op+suffix, f"{op}{suffix} {b},{a}", 0x8c5 if op in ("and","or","xor","test") else 0x8d5)
        for op in ("inc", "dec", "not", "neg"):
            add("integer", op+suffix, f"{op}{suffix} {a}")
        for op in "shl shr sar rol ror rcl rcr".split():
            add("shift", op+suffix, f"{op}{suffix} $1,{a}", 0x8c5)
        if suffix == "b":
            continue
        for op in ("bt","btc","btr","bts"):
            add("integer", op+suffix, f"{op}{suffix} {b},{a}", 1)
        for op in ("bsf","bsr"):
            # Make the source nonzero so the destination is defined.
            add("integer", op+suffix, f"or{suffix} $16,{b}\n {op}{suffix} {b},{a}", 0x40)
        add("integer", "imul"+suffix, f"imul{suffix} {b},{a}", 0x801)
        for op in ("shld","shrd"):
            add("shift", op+suffix, f"{op}{suffix} $1,{b},{a}", 0x8c5)
    for cond in "a ae b be e g ge l le ne no np ns o p s".split():
        add("condition", "cmov"+cond, f"cmov{cond} %rcx,%rax")
        add("condition", "set"+cond, f"set{cond} %al")
        add("branch", "j"+cond, f"j{cond} 1f\n mov $1,%eax\n jmp 2f\n1: mov $2,%eax\n2:")
    for op, code in {
        "movzx": "movzbq %cl,%rax", "movsx":"movsbq %cl,%rax", "movsxd":"movslq %ecx,%rax",
        "lea":"lea -72(%rax,%rcx,2),%rax", "bswap":"bswap %rax", "cdqe":"cltq",
        "lahf":"lahf", "sahf":"sahf", "clc":"clc", "stc":"stc", "cmc":"cmc",
        "push.pop":"push %rcx\n pop %rax",
    }.items():
        add("integer", op, code)
    for op,code in {
        "mov.load":"mov 1(%rsi),%rax", "mov.store":"mov %rcx,1(%rsi)",
        "lock.xadd":"lock xaddq %rax,(%rsi)", "lock.cmpxchg":"lock cmpxchgq %rcx,(%rsi)",
        "xchg.memory":"xchgq %rax,(%rsi)",
    }.items():
        add("memory", op, code)
    for op in "pxor pand por pandn xorps xorpd andps andpd andnps andnpd orps orpd paddb paddw paddd paddq psubb psubw psubd psubq pcmpeqb pcmpeqw pcmpeqd pcmpgtb pcmpgtw pcmpgtd pminub pmaxub pminsw pmaxsw pmullw punpcklbw punpcklwd punpckldq punpcklqdq punpckhbw punpckhwd punpckhdq punpckhqdq unpcklpd unpckhpd unpcklps unpckhps movdqa movdqu movaps movups movapd movupd movhlps movlhps".split():
        add("simd", op, f"{op} %xmm1,%xmm0")
    for op in "psllw pslld psllq psrlw psrld psrlq psraw psrad pslldq psrldq".split():
        add("simd", op, f"{op} $3,%xmm0")
    for op in ("pshufd","pshufhw","pshuflw","shufpd","shufps"):
        add("simd", op, f"{op} $27,%xmm1,%xmm0")
    for op in ("pmovmskb","movmskpd","movmskps"):
        add("simd", op, f"{op} %xmm0,%eax")
    for suffix in ("ss","sd"):
        for name in ("add","sub","mul","div","min","max","sqrt","mov","ucomi","comi"):
            op=name+suffix
            add("float", op, f"{op} %xmm1,%xmm0")
        for predicate in (0,2,3,5,7):
            add("float", f"cmp{suffix} {predicate}", f"cmp{suffix} ${predicate},%xmm1,%xmm0")
        add("float", "cvtt"+suffix+"2si", f"cvtt{suffix}2si %xmm1,%rax")
        add("float", "cvtsi2"+suffix, f"cvtsi2{suffix} %rcx,%xmm0")
    for op in ("fld1","fldz","fldpi","fldln2"):
        add("x87", op, f"{op}\n fstpl (%rsi)")
    for suffix in ("ps","pd"):
        for name in ("add","sub","mul","div","min","max","sqrt"):
            add("float", name+suffix, f"{name}{suffix} %xmm1,%xmm0")
    for op in "cvtdq2ps cvtdq2pd cvtps2dq cvttps2dq cvtpd2dq cvttpd2dq cvtps2pd cvtpd2ps".split():
        add("float",op,f"{op} %xmm1,%xmm0")
    add("simd","pinsrw","pinsrw $3,(%rsi),%xmm0")
    add("simd","pextrw","pextrw $2,%xmm1,%eax")
    add("memory","rep.movsb","mov %rsi,%rdi\n lea 8(%rsi),%rsi\n mov $7,%ecx\n rep movsb")
    add("memory","rep.stosb","mov %rsi,%rdi\n mov $5,%ecx\n rep stosb")
    add("integer","carry chain","mov $20,%edx\n1: add %rcx,%rax\n adc %rax,%rcx\n sbb %rcx,%rax\n xor %rcx,%rax\n dec %edx\n jne 1b")
    for name,code in {
        "cdq":"cltd\n mov %edx,%eax", "cqo":"cqto\n mov %rdx,%rax",
        "cld":"cld", "std":"std\n pushfq\n pop %rax\n and $1024,%eax\n cld",
        "pop":"push %rcx\n pop %rax","pushfq":"pushfq\n pop %rax\n and $2261,%eax",
        "popfq":"pushq $67\n popfq","mul":"mulq %rcx",
        "div":"mov $17,%ecx\n xor %edx,%edx\n divq %rcx",
        "idiv":"mov $17,%ecx\n cqto\n idivq %rcx",
        "movd":"movd %ecx,%xmm0", "movq xmm":"movq %rcx,%xmm0",
        "cmpxchg8b":"mov %ecx,%ebx\n mov %ecx,%edx\n lock cmpxchg8b (%rsi)",
    }.items():
        mask=0x801 if name=="mul" else 0 if name in ("div","idiv") else 0x40 if name=="cmpxchg8b" else 0x8d5
        add("integer",name,code,mask)
    for op,src,dst in (("cvtsd2si","%xmm1","%rax"),("cvtss2si","%xmm1","%rax"),
                       ("cvtsd2ss","%xmm1","%xmm0"),("cvtss2sd","%xmm1","%xmm0")):
        add("float",op,f"{op} {src},{dst}")
    for op in ("cmppd","cmpps"):
        add("float",op,f"{op} $5,%xmm1,%xmm0")
    for op in ("fadd","fsub","fmul","fdiv"):
        add("x87",op,f"fld1\n {op}l 32(%r12)\n fstpl (%rsi)")
    for name,code in {
        "fld":"fldl 32(%r12)\n fstpl (%rsi)", "fild":"fildq (%rsi)\n fstpl (%rsi)",
        "fabs":"fld1\n fchs\n fabs\n fstpl (%rsi)","fchs":"fld1\n fchs\n fstpl (%rsi)",
        "fst":"fld1\n fstl (%rsi)\n fstp %st(0)", "fstp":"fld1\n fstpl (%rsi)",
        "fxch":"fld1\n fldz\n fxch %st(1)\n fstpl (%rsi)\n fstp %st(0)",
        "fnstcw":"fnstcw (%rsi)", "fldcw":"fnstcw 16(%rsi)\n fldcw 16(%rsi)\n fnstcw (%rsi)",
        "ldmxcsr":"stmxcsr 16(%rsi)\n ldmxcsr 16(%rsi)\n stmxcsr (%rsi)",
        "stmxcsr":"stmxcsr (%rsi)",
    }.items():
        add("float",name,code)
    # These masked bits of CPUID have the same value on Roomette and the
    # reference CPU; vendor, family, cache sizes and higher levels can differ.
    add("integer", "cpuid v2", "mov $1,%eax\n cpuid\n and $0x00982201,%ecx\n mov %ecx,%eax")
    add("integer", "cpuid bmi", "mov $7,%eax\n xor %ecx,%ecx\n cpuid\n mov %ebx,%eax\n and $0x108,%eax")
    add("integer", "clflush", "clflush (%rsi)")
    for op in ("pmuludq pmulhw pmulhuw pmaddwd psadbw pavgb pavgw packuswb packsswb packssdw "
               "paddsb paddsw paddusb paddusw psubsb psubsw psubusb psubusw").split():
        add("simd", op, f"movdqu (%r12),%xmm0\n pshufd $27,%xmm0,%xmm1\n {op} %xmm1,%xmm0")
    # Environment images contain addresses and reserved bits. Compare the
    # defined control word, stack position and restored value instead.
    for op, body in {
        "fnstenv": "fld1\n fnstenv (%rsp)\n movzwl 4(%rsp),%eax\n and $0x3800,%eax\n fstpl (%rsi)",
        "fldenv": "fnstenv (%rsp)\n orw $0xc00,(%rsp)\n fldenv (%rsp)\n fnstcw (%rsi)\n fninit",
        "fnsave": "fld1\n fnsave (%rsp)\n fnstsw %ax\n and $0x3800,%eax",
        "frstor": "fldl 32(%r12)\n fnsave (%rsp)\n frstor (%rsp)\n fstpl (%rsi)",
    }.items():
        add("x87", op, f"sub $128,%rsp\n {body}\n add $128,%rsp", 0)
    forms.extend(amd64_v2())
    forms.extend(amd64_v3_integer())
    return forms


def amd64_v2():
    cases = []

    def add(name, code, flags=0x8d5):
        cases.append(Form("v2", name, code, flags))

    for size, src, dst in (("w", "%cx", "%ax"), ("l", "%ecx", "%eax"), ("q", "%rcx", "%rax")):
        add("popcnt " + size, f"popcnt{size} {src},{dst}")
    for size, src in (("b", "%cl"), ("w", "%cx"), ("l", "%ecx"), ("q", "%rcx")):
        add("crc32 " + size, f"crc32{size} {src},{'%rax' if size == 'q' else '%eax'}")
    for name, init in (("match", "mov %rcx,%rdx"), ("mismatch", "mov %rcx,%rdx\n not %rdx")):
        add("cmpxchg16b " + name, init + "\n mov %rax,%rbx\n not %rbx\n lock cmpxchg16b (%rsi)\n movdqu (%rsi),%xmm0", 0x40)
    for op in "addsubps addsubpd haddps haddpd hsubps hsubpd movddup movshdup movsldup".split():
        add(op, f"{op} %xmm1,%xmm0")
    add("lddqu", "lddqu 1(%r12),%xmm0")
    for size in ("s", "l", "ll"):
        add("fisttp " + size, f"fldl 32(%r12)\n fisttp{size} (%rsi)")

    inputs = "movdqu (%r12),%xmm0\n pshufd $27,%xmm0,%xmm1\n "
    for op in ("pabsb pabsw pabsd palignr phaddw phaddd phaddsw phsubw phsubd phsubsw "
               "pmaddubsw pmulhrsw pshufb psignb psignw psignd").split():
        imm = "$7," if op == "palignr" else ""
        add(op + " xmm", inputs + f"{op} {imm}%xmm1,%xmm0")
        add(op + " mmx", f"movq %rax,%mm0\n movq %rcx,%mm1\n {op} {imm}%mm1,%mm0\n movq %mm0,%rax\n emms")
    for op in ("packusdw pcmpeqq phminposuw pmaxsb pmaxsd pmaxuw pmaxud pminsb pminsd pminuw pminud "
               "pmovsxbd pmovsxbq pmovsxbw pmovsxdq pmovsxwd pmovsxwq pmovzxbd pmovzxbq pmovzxbw "
               "pmovzxdq pmovzxwd pmovzxwq pmuldq pmulld ptest pcmpgtq").split():
        add(op, inputs + f"{op} %xmm1,%xmm0")
    for op in ("blendps", "blendpd", "pblendw", "mpsadbw", "insertps"):
        add(op, inputs + f"{op} $181,%xmm1,%xmm0")
    for op in ("blendvps", "blendvpd", "pblendvb"):
        add(op, inputs + f"movdqa %xmm0,%xmm2\n {op} %xmm0,%xmm1,%xmm2\n movdqa %xmm2,%xmm0")
    for op, dst in (("extractps","%eax"), ("pextrb","%eax"), ("pextrd","%eax"), ("pextrq","%rax"), ("pextrw","(%rsi)")):
        add(op + " extract", inputs + f"{op} $3,%xmm1,{dst}")
    for op, src in (("pinsrb","%ecx"), ("pinsrd","%ecx"), ("pinsrq","%rcx")):
        add(op, f"{op} $3,{src},%xmm0")
    add("movntdqa", "movntdqa (%r12),%xmm0")
    for op in ("dpps", "dppd"):
        add(op, f"{op} $0xbf,%xmm1,%xmm0")
    for op in ("roundss", "roundps", "roundpd", "roundsd"):
        for mode in range(5):
            add(f"{op} {mode}", f"{op} ${mode},%xmm1,%xmm0")

    # Exercise all aggregation, polarity, signedness, element width and output
    # controls. Bound the signed explicit lengths independently of the vectors.
    for op in ("pcmpestri", "pcmpestrm", "pcmpistri", "pcmpistrm"):
        for control in range(128):
            code = inputs
            if op.startswith("pcmpestr"):
                code += "mov %ecx,%edx\n and $31,%edx\n sub $6,%edx\n and $31,%eax\n sub $4,%eax\n "
            code += f"{op} ${control},%xmm1,%xmm0"
            if op.endswith("i"):
                code += "\n mov %ecx,%eax"
            add(f"{op} {control}", code)
    return cases


def amd64_v3_integer():
    cases = []

    def add(name, code, flags=0x8d5):
        cases.append(Form("v3-integer", name, code, flags))

    for suffix, a, b in (("w","%ax","%cx"), ("l","%eax","%ecx"), ("q","%rax","%rcx")):
        for op in ("tzcnt", "lzcnt"):
            add(f"{op} {suffix}", f"{op}{suffix} {b},{a}", 0x41)
        add(f"movbe {suffix} load", f"movbe{suffix} 1(%rsi),{a}")
        add(f"movbe {suffix} store", f"movbe{suffix} {b},1(%rsi)")
        if suffix == "w":
            continue
        for op in ("blsi", "blsmsk", "blsr"):
            add(f"{op} {suffix}", f"{op}{suffix} {b},{a}", 0x8c1)
        for op in ("andn", "bextr", "bzhi", "pdep", "pext", "sarx", "shlx", "shrx"):
            flags = {"andn":0x8c1, "bextr":0x841, "bzhi":0x8c1}.get(op, 0x8d5)
            add(f"{op} {suffix}", f"{op}{suffix} {b},{a},{a}", flags)
        add(f"rorx {suffix}", f"rorx{suffix} $47,1(%rsi),{a}")
        high, low = ("%r8d","%r9d") if suffix == "l" else ("%r8","%r9")
        add(f"mulx {suffix}", f"mov %rax,%rdx\n mulx{suffix} {b},{low},{high}\n mov %r8,%rax\n movq %r9,%xmm0")
        add(f"mulx {suffix} alias", f"mov %rcx,%rdx\n mulx{suffix} (%rsi),{a},{a}")
    add("bextr indexed", "lea -17(%rsi),%r9\n mov $2,%r8d\n mov $0x710,%r11d\n bextrq %r11,1(%r9,%r8,8),%rax", 0x841)
    return cases
