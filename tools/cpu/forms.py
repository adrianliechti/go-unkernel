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
    arm64_v86(add)
    arm64_v86fp(add)
    return forms


def arm64_v86fp(add):
    """The floating-point extensions of ARMv8.2 to ARMv8.7 that Roomette
    advertises: half precision (FP16), its widening multiplications (FHM),
    complex numbers (FCMA), BFloat16, FJCVTZS (JSCVT), FRINT32Z and its kin
    (FRINTTS), and FPCR's FIZ, AH and NEP (AFP).

    Some forms take the packed singles and doubles of the inputs, which are
    finite as halves and BFloat16 numbers too; others take the bits of x0 and
    x1, which are NaNs, zeros, infinities and denormal numbers in some rows.
    Those of AFP set FPCR, record FPSR in x0 and clear FPCR again. FRECPE
    and FRSQRTE of singles are not among them: under AH a processor with
    FEAT_RPRES, as the reference is, gives a finer estimate than the one
    without it that Roomette is.
    """
    bits = "mov v0.d[0],x0\n mov v0.d[1],x1\n mov v1.d[0],x1\n mov v1.d[1],x0\n "
    for op in "fadd fsub fmul fdiv fmax fmin fmaxnm fminnm fnmul fabd fmulx frecps frsqrts".split():
        add("fp16", f"{op} h", f"{op} h0,h0,h1")
    for op in "fsqrt fneg fabs frintn frintm frintp frintz frinta frintx frinti frecpe frsqrte frecpx".split():
        add("fp16", f"{op} h", f"{op} h0,h1")
    for op in "fadd fmla fmls fmulx fdiv frecps fmaxnmp faddp fminp facgt fcmge".split():
        add("fp16", f"{op} 8h", f"{op} v0.8h,v0.8h,v1.8h")
        add("fp16", f"{op} 8h bits", f"{bits}{op} v0.8h,v0.8h,v1.8h")
    for op in "fsqrt frecpe frsqrte frintx fcvtzs fcvtnu scvtf ucvtf".split():
        add("fp16", f"{op} 8h", f"{op} v0.8h,v1.8h")
    for op in "fmaxnmv fminnmv fmaxv fminv".split():
        add("fp16", f"{op} 8h", f"{op} h0,v1.8h")
    for code in ("fmadd h0,h0,h1,h1", "fnmsub h0,h1,h0,h1", "fcmp h0,h1", "fcmpe h0,#0.0",
                 "fccmp h0,h1,#4,ne", "fcsel h0,h0,h1,gt", "fcvtzs w0,h1", "fcvtau x0,h1",
                 "fcvtzs x0,h1,#7", "scvtf h0,w0", "ucvtf h0,x0,#40", "fmov w0,h1", "fmov h0,x0",
                 "fmov h0,#-1.5", "fmov v0.8h,#0.125", "faddp h0,v1.2h", "fmla v0.8h,v0.8h,v1.h[5]",
                 "fmulx h0,h0,v1.h[2]", "fcmeq v0.8h,v1.8h,#0.0", "scvtf v0.8h,v1.8h,#3",
                 "fmlal v0.4s,v0.4h,v1.4h", "fmlal2 v0.4s,v0.4h,v1.4h", "fmlsl v0.2s,v0.2h,v1.2h",
                 "fmlsl2 v0.4s,v0.4h,v1.h[7]", "fmlal v0.4s,v0.4h,v1.h[3]",
                 "fcmla v0.4s,v0.4s,v1.4s,#90", "fcmla v0.8h,v1.8h,v0.8h,#180", "fcmla v0.2d,v0.2d,v1.2d,#270",
                 "fcmla v0.4s,v1.4s,v0.s[1],#0", "fcmla v0.4h,v0.4h,v1.h[1],#90",
                 "fcadd v0.4s,v0.4s,v1.4s,#90", "fcadd v0.2d,v1.2d,v0.2d,#270", "fcadd v0.8h,v0.8h,v1.8h,#90",
                 "bfcvt h0,s1", "bfcvtn v0.4h,v1.4s", "bfcvtn2 v0.8h,v1.4s", "bfdot v0.4s,v0.8h,v1.8h",
                 "bfdot v0.2s,v1.4h,v0.2h[1]", "bfmmla v0.4s,v0.8h,v1.8h", "bfmlalb v0.4s,v0.8h,v1.8h",
                 "bfmlalt v0.4s,v1.8h,v0.8h", "bfmlalb v0.4s,v1.8h,v0.h[6]",
                 "fjcvtzs w0,d1", "frint32z s0,s1", "frint32x d0,d1", "frint64z v0.4s,v1.4s",
                 "frint64x v0.2d,v1.2d"):
        name = code.replace(",", " ").replace("  ", " ")
        add("fp16", name, code)
        if not code.startswith(("fmov", "fcmp", "fccmp", "fcsel")):
            add("fp16", name + " fpsr", f"{bits}msr fpsr,xzr\n {code}\n mrs x5,fpsr\n eor x0,x5,x0,lsl #8")
    afp = ("fadd s0,s0,s1", "fmul d0,d0,d1", "fdiv v0.4s,v0.4s,v1.4s", "fsqrt d0,d1", "fmadd s0,s0,s1,s0",
           "fmls v0.2d,v0.2d,v1.2d", "fmax v0.4s,v0.4s,v1.4s", "fminnm s0,s0,s1", "fmaxp v0.4s,v0.4s,v1.4s",
           "fminv s0,v1.4s", "fabs v0.2d,v1.2d", "fneg s0,s1", "fnmul d0,d0,d1", "fabd s0,s0,s1",
           "fcmge v0.4s,v0.4s,v1.4s", "fcvt s0,d1", "fcvtn v0.4h,v1.4s", "fcvtzs x0,d1", "frintx s0,s1",
           "frecpe d0,d1", "frsqrte h0,h1", "frecps s0,s0,s1", "frecpx s0,s1", "scvtf s0,x0,#60",
           "fadd h0,h0,h1", "fmlal v0.4s,v0.4h,v1.4h", "bfcvt h0,s1", "bfdot v0.4s,v0.8h,v1.8h",
           "bfmlalt v0.4s,v0.8h,v1.8h", "fcmla v0.4s,v0.4s,v1.4s,#0", "fjcvtzs w0,d1", "frint32x s0,s1")
    for fpcr in (1, 2, 3, 4, 0x1000002, 0x1000007):
        set_fpcr = f"movz x4,#{fpcr & 0xffff}\n movk x4,#{fpcr >> 16},lsl #16\n msr fpcr,x4\n msr fpsr,xzr\n "
        for code in afp:
            name = code.split()[0] + " " + code.split()[1].split(",")[0] + f" fpcr {fpcr:x}"
            add("afp", name, f"{bits}{set_fpcr}{code}\n mrs x5,fpsr\n msr fpcr,xzr\n eor x0,x5,x0,lsl #8")


def arm64_v86(add):
    """The integer extensions of ARMv8.1 to ARMv8.6 that Roomette advertises.

    Pointer authentication runs with the keys of the processor, so its forms
    are those whose results do not depend on them: the strip, a pointer
    signed and then authenticated or stripped, and branches and loads through
    a pointer signed just before. Unaligned ordered, exclusive and atomic
    accesses stay within 16 bytes, which LSE2 allows.
    """
    vectors = "mov v0.d[0],x0\n mov v0.d[1],x1\n mov v1.d[0],x1\n mov v1.d[1],x0\n "
    for op in ("sqrdmlah", "sqrdmlsh"):
        for lane in ("4h", "8h", "2s", "4s"):
            add("rdm", f"{op} {lane}", f"{vectors}{op} v0.{lane},v0.{lane},v1.{lane}")
        add("rdm", f"{op} h", f"{vectors}{op} h0,h0,h1")
        add("rdm", f"{op} s", f"{vectors}{op} s0,s0,s1")
        add("rdm", f"{op} 8h elem", f"{vectors}{op} v0.8h,v0.8h,v1.h[5]")
        add("rdm", f"{op} 2s elem", f"{vectors}{op} v0.2s,v0.2s,v1.s[3]")
        add("rdm", f"{op} s elem", f"{vectors}{op} s0,s0,v1.s[1]")
        add("rdm", f"{op} qc", f"movi v1.8h,#0x80,lsl #8\n msr fpsr,xzr\n {op} v0.8h,v1.8h,v1.8h\n mrs x0,fpsr")
    for op in ("sdot", "udot"):
        add("dotprod", f"{op} 4s", f"{vectors}{op} v0.4s,v0.16b,v1.16b")
        add("dotprod", f"{op} 2s", f"{vectors}{op} v0.2s,v0.8b,v1.8b")
        add("dotprod", f"{op} 4s elem", f"{vectors}{op} v0.4s,v0.16b,v1.4b[3]")
        add("dotprod", f"{op} 2s elem", f"{vectors}{op} v0.2s,v0.8b,v1.4b[1]")
    for name, code in {
        "ldapr": "ldapr x0,[x3]", "ldapr w": "ldapr w0,[x3]", "ldaprb": "ldaprb w0,[x3]", "ldaprh": "ldaprh w0,[x3]",
        "ldapur x": "ldapur x0,[x3,#3]", "ldapur w": "add x4,x3,#8\n ldapur w0,[x4,#-5]",
        "ldapurb": "ldapurb w0,[x3,#9]", "ldapurh": "ldapurh w0,[x3,#5]",
        "ldapursb x": "ldapursb x0,[x3,#7]", "ldapursb w": "ldapursb w0,[x3,#15]",
        "ldapursh x": "ldapursh x0,[x3,#1]", "ldapursh w": "add x4,x3,#8\n ldapursh w0,[x4,#-1]",
        "ldapursw": "ldapursw x0,[x3,#2]",
        "stlur x": "stlur x1,[x3,#1]", "stlur w": "stlur w1,[x3,#4]", "stlurb": "stlurb w1,[x3,#7]",
        "stlurh": "add x4,x3,#8\n stlurh w1,[x4,#-3]",
        "ldar unaligned": "add x4,x3,#1\n ldar x0,[x4]", "stlr unaligned": "add x4,x3,#2\n stlr w1,[x4]",
        "ldaxr unaligned": "add x4,x3,#4\n ldaxr x0,[x4]\n clrex",
        "stxr unaligned": "add x4,x3,#3\n1: ldxr x5,[x4]\n stxr w0,x1,[x4]\n cbnz w0,1b",
        "ldadd unaligned": "add x4,x3,#5\n ldadd w1,w0,[x4]", "cas unaligned": "add x4,x3,#6\n cas x0,x1,[x4]",
        "swp unaligned": "add x4,x3,#2\n swph w1,w0,[x4]",
        "casp unaligned": "add x4,x3,#4\n mov x6,x0\n mov x7,x1\n casp w0,w1,w6,w7,[x4]",
    }.items():
        add("rcpc" if name.startswith(("ldap", "stlur")) else "atomic", name, code)
    for name, code in {
        "cfinv": "cfinv", "rmif": "rmif x0,#13,#11", "rmif all": "rmif x1,#0,#15",
        "setf8": "setf8 w0", "setf16": "setf16 w0", "axflag": "axflag", "xaflag": "xaflag",
    }.items():
        add("flagm", name, code)
    lr = "mov x5,x30\n and x30,x0,#0xffffffffffff\n {}\n mov x0,x30\n mov x30,x5"
    r1716 = "and x17,x0,#0xffffffffffff\n mov x16,x1\n {}\n mov x0,x17"
    for key in ("a", "b"):
        for kind in ("i", "d"):
            pac, aut, xpac = f"pac{kind}{key}", f"aut{kind}{key}", f"xpac{kind}"
            # A pointer of the lower half keeps its tag, and its address
            # whatever its extension. Only one with a good extension
            # authenticates: FPAC would trap on the others.
            add("pauth", pac, f"and x0,x0,#0xff7fffffffffffff\n {pac} x0,x1\n {xpac} x0")
            add("pauth", aut, f"and x0,x0,#0xff00ffffffffffff\n {pac} x0,x1\n {aut} x0,x1")
            add("pauth", f"{pac[:4]}z{pac[4:]}", f"and x0,x0,#0xffffffffffff\n {pac[:4]}z{pac[4:]} x0\n {xpac} x0")
            add("pauth", f"{aut[:4]}z{aut[4:]}", f"and x0,x0,#0xffffffffffff\n {pac[:4]}z{pac[4:]} x0\n {aut[:4]}z{aut[4:]} x0")
        for mod in ("sp", "z"):
            add("pauth", f"paci{key}{mod}", lr.format(f"paci{key}{mod}\n xpaclri"))
            add("pauth", f"auti{key}{mod}", lr.format(f"paci{key}{mod}\n auti{key}{mod}"))
        add("pauth", f"paci{key}1716", r1716.format(f"paci{key}1716\n xpaci x17"))
        add("pauth", f"auti{key}1716", r1716.format(f"paci{key}1716\n auti{key}1716"))
        add("pauth", f"bra{key}", f"adr x4,1f\n paci{key} x4,x1\n bra{key} x4,x1\n mov x0,#7\n1:")
        add("pauth", f"bra{key}z", f"adr x4,1f\n paciz{key} x4\n bra{key}z x4\n mov x0,#7\n1:")
        add("pauth", f"blra{key}", f"mov x5,x30\n adr x4,1f\n paci{key} x4,x0\n blra{key} x4,x0\n mov x0,#7\n1: mov x30,x5")
        add("pauth", f"blra{key}z", f"mov x5,x30\n adr x4,1f\n paciz{key} x4\n blra{key}z x4\n mov x0,#7\n1: mov x30,x5")
        add("pauth", f"reta{key}", f"mov x5,x30\n adr x30,1f\n paci{key}sp\n reta{key}\n mov x0,#7\n1: mov x30,x5")
        add("pauth", f"ldra{key}", f"pacdz{key} x3\n ldra{key} x0,[x3,#8]")
    for name, code in {
        "xpaci": "xpaci x0", "xpacd": "xpacd x0", "xpaclri": lr.replace("and x30,x0,#0xffffffffffff", "mov x30,x0").format("xpaclri"),
        "pacga": "pacga x0,x0,x1\n and x0,x0,#0xffffffff",
        "ldraa writeback": "mov x4,x3\n pacdza x4\n ldraa x0,[x4,#8]!\n sub x4,x4,x3\n add x0,x0,x4",
    }.items():
        add("pauth", name, code)
    for name, code in {
        "sb": "sb", "dit": "msr dit,#1\n mrs x0,dit\n msr dit,#0\n mrs x1,dit\n orr x0,x0,x1",
        "dc cvap": "dc cvap,x3", "dc cvadp": "dc cvadp,x3",
    }.items():
        add("system", name, code)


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
