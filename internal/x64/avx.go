package x64

import (
	x "golang.org/x/arch/x86/x86asm"
)

// The instructions of AVX and AVX2 that the interpreter runs, decoded by
// vex.go. Most of them are an instruction of SSE on each 128-bit lane of
// their operands, with a first source in VEX.vvvv instead of the
// destination: vexSSE lists those, and sse runs the instruction of SSE on
// each lane. What has no such instruction is here.
//
// A VEX instruction that writes an XMM register clears the upper half of
// its YMM register; one of SSE leaves it as it is. VEX instructions take
// memory at any alignment, but for the moves that say aligned (MOVAPS,
// MOVAPD, MOVDQA and the non-temporal ones), which want the operand's own.

// ymm is a value of a VEX operand. One of 128 bits is in the low half.
type ymm [32]byte

// vectorReg is the number of the XMM or YMM register that a names, and its
// size in bytes.
func vectorReg(a x.Arg) (n, size int, ok bool) {
	r, isReg := a.(x.Reg)
	switch {
	case !isReg:
	case r >= x.X0 && r <= x.X15:
		return int(r - x.X0), 16, true
	case r >= x.Y0 && r <= x.Y15:
		return int(r - x.Y0), 32, true
	}
	return 0, 0, false
}

// vexAllowed reports whether the task may run the VEX instruction i: the
// processor offers its extension and the kernel has enabled the state of
// AVX in XCR0.
func (c *CPU) vexAllowed(i *x.Inst) bool {
	if c.isa&isaAVX == 0 || c.r.xcr0&6 != 6 {
		return false
	}
	switch vexFeature(i) {
	case vexAVX2:
		return c.isa&isaAVX2 != 0
	case vexFMA:
		return c.isa&isaFMA != 0
	case vexF16C:
		return c.isa&isaF16C != 0
	}
	return true
}

// vread reads a VEX operand into the low bytes of a ymm: a vector
// register, the memory that the instruction says how much of, a general
// register or a constant.
func (c *CPU) vread(a x.Arg) (v ymm, ok bool) {
	if c.event != running {
		return v, false
	}
	switch t := a.(type) {
	case x.Reg:
		if n, size, ok := vectorReg(t); ok {
			copy(v[:size], c.r.ymm[n][:size])
			return v, true
		}
		if _, w, _ := regInfo(t); w != 0 {
			le.PutUint64(v[:], c.reg(t))
			return v, true
		}
	case x.Mem:
		n := c.inst.MemBytes
		return v, n <= 32 && c.transfer(c.address(t, true), v[:n], false)
	case x.Imm:
		v[0] = byte(t)
		return v, true
	}
	return v, false
}

// aligned faults (#GP) unless a, if it is memory, is aligned to its size.
func (c *CPU) aligned(a x.Arg) bool {
	if m, ok := a.(x.Mem); ok && c.address(m, true)&uint64(c.inst.MemBytes-1) != 0 {
		c.event, c.addr = gpf, c.r.rip
		return false
	}
	return true
}

// vwrite writes v to a VEX operand: all of a YMM register, the low half of
// one for its XMM register and zeros above, as much memory as the
// instruction says, or a general register.
func (c *CPU) vwrite(a x.Arg, v ymm) bool {
	if c.event != running {
		return true
	}
	switch t := a.(type) {
	case x.Reg:
		if n, size, ok := vectorReg(t); ok {
			c.r.ymm[n] = [32]byte(v)
			if size == 16 {
				clear(c.r.ymm[n][16:])
			}
			return true
		}
		if _, w, _ := regInfo(t); w != 0 {
			return c.write(t, w, le.Uint64(v[:]))
		}
	case x.Mem:
		c.transfer(c.address(t, true), v[:c.inst.MemBytes], true)
		return true
	}
	return false
}

// vexSize is how many bytes the vector operand a has: a register's, or
// what the instruction says of memory.
func (c *CPU) vexSize(a x.Arg) int {
	if _, size, ok := vectorReg(a); ok {
		return size
	}
	return c.inst.MemBytes
}

// An sseForm is the instruction of SSE that a VEX instruction is on each
// lane. shift is how far its constant moves right for the second lane,
// where it has a bit for each element of the whole.
type sseForm struct {
	op    x.Op
	shift uint8
}

var vexSSE = map[x.Op]sseForm{
	x.VPADDB: {op: x.PADDB}, x.VPADDW: {op: x.PADDW}, x.VPADDD: {op: x.PADDD}, x.VPADDQ: {op: x.PADDQ},
	x.VPSUBB: {op: x.PSUBB}, x.VPSUBW: {op: x.PSUBW}, x.VPSUBD: {op: x.PSUBD}, x.VPSUBQ: {op: x.PSUBQ},
	x.VPADDSB: {op: x.PADDSB}, x.VPADDSW: {op: x.PADDSW}, x.VPADDUSB: {op: x.PADDUSB}, x.VPADDUSW: {op: x.PADDUSW},
	x.VPSUBSB: {op: x.PSUBSB}, x.VPSUBSW: {op: x.PSUBSW}, x.VPSUBUSB: {op: x.PSUBUSB}, x.VPSUBUSW: {op: x.PSUBUSW},
	x.VPMULLW: {op: x.PMULLW}, x.VPMULHW: {op: x.PMULHW}, x.VPMULHUW: {op: x.PMULHUW}, x.VPMULUDQ: {op: x.PMULUDQ},
	x.VPMADDWD: {op: x.PMADDWD}, x.VPSADBW: {op: x.PSADBW}, x.VPAVGB: {op: x.PAVGB}, x.VPAVGW: {op: x.PAVGW},
	x.VPMINUB: {op: x.PMINUB}, x.VPMAXUB: {op: x.PMAXUB}, x.VPMINSW: {op: x.PMINSW}, x.VPMAXSW: {op: x.PMAXSW},
	x.VPCMPEQB: {op: x.PCMPEQB}, x.VPCMPEQW: {op: x.PCMPEQW}, x.VPCMPEQD: {op: x.PCMPEQD},
	x.VPCMPGTB: {op: x.PCMPGTB}, x.VPCMPGTW: {op: x.PCMPGTW}, x.VPCMPGTD: {op: x.PCMPGTD},
	x.VPAND: {op: x.PAND}, x.VPANDN: {op: x.PANDN}, x.VPOR: {op: x.POR}, x.VPXOR: {op: x.PXOR},
	x.VPUNPCKLBW: {op: x.PUNPCKLBW}, x.VPUNPCKLWD: {op: x.PUNPCKLWD}, x.VPUNPCKLDQ: {op: x.PUNPCKLDQ}, x.VPUNPCKLQDQ: {op: x.PUNPCKLQDQ},
	x.VPUNPCKHBW: {op: x.PUNPCKHBW}, x.VPUNPCKHWD: {op: x.PUNPCKHWD}, x.VPUNPCKHDQ: {op: x.PUNPCKHDQ}, x.VPUNPCKHQDQ: {op: x.PUNPCKHQDQ},
	x.VPACKSSWB: {op: x.PACKSSWB}, x.VPACKSSDW: {op: x.PACKSSDW}, x.VPACKUSWB: {op: x.PACKUSWB}, x.VPACKUSDW: {op: x.PACKUSDW},
	x.VPSHUFD: {op: x.PSHUFD}, x.VPSHUFHW: {op: x.PSHUFHW}, x.VPSHUFLW: {op: x.PSHUFLW},
	x.VPSLLW: {op: x.PSLLW}, x.VPSLLD: {op: x.PSLLD}, x.VPSLLQ: {op: x.PSLLQ}, x.VPSRLW: {op: x.PSRLW},
	x.VPSRLD: {op: x.PSRLD}, x.VPSRLQ: {op: x.PSRLQ}, x.VPSRAW: {op: x.PSRAW}, x.VPSRAD: {op: x.PSRAD},
	x.VPSLLDQ: {op: x.PSLLDQ}, x.VPSRLDQ: {op: x.PSRLDQ},
	x.VPSHUFB: {op: x.PSHUFB}, x.VPHADDW: {op: x.PHADDW}, x.VPHADDD: {op: x.PHADDD}, x.VPHADDSW: {op: x.PHADDSW},
	x.VPHSUBW: {op: x.PHSUBW}, x.VPHSUBD: {op: x.PHSUBD}, x.VPHSUBSW: {op: x.PHSUBSW}, x.VPMADDUBSW: {op: x.PMADDUBSW},
	x.VPMULHRSW: {op: x.PMULHRSW}, x.VPSIGNB: {op: x.PSIGNB}, x.VPSIGNW: {op: x.PSIGNW}, x.VPSIGND: {op: x.PSIGND},
	x.VPABSB: {op: x.PABSB}, x.VPABSW: {op: x.PABSW}, x.VPABSD: {op: x.PABSD}, x.VPALIGNR: {op: x.PALIGNR},
	x.VPBLENDW: {op: x.PBLENDW}, x.VPBLENDVB: {op: x.PBLENDVB},
	x.VPMINSB: {op: x.PMINSB}, x.VPMINSD: {op: x.PMINSD}, x.VPMINUW: {op: x.PMINUW}, x.VPMINUD: {op: x.PMINUD},
	x.VPMAXSB: {op: x.PMAXSB}, x.VPMAXSD: {op: x.PMAXSD}, x.VPMAXUW: {op: x.PMAXUW}, x.VPMAXUD: {op: x.PMAXUD},
	x.VPMULDQ: {op: x.PMULDQ}, x.VPMULLD: {op: x.PMULLD}, x.VPCMPEQQ: {op: x.PCMPEQQ}, x.VPCMPGTQ: {op: x.PCMPGTQ},
	x.VMPSADBW: {op: x.MPSADBW, shift: 3}, x.VPHMINPOSUW: {op: x.PHMINPOSUW},
	// Logic, shuffles, blends and moves of floating-point data, which
	// compute nothing.
	x.VANDPS: {op: x.ANDPS}, x.VANDPD: {op: x.ANDPD}, x.VANDNPS: {op: x.ANDNPS}, x.VANDNPD: {op: x.ANDNPD},
	x.VORPS: {op: x.ORPS}, x.VORPD: {op: x.ORPD}, x.VXORPS: {op: x.XORPS}, x.VXORPD: {op: x.XORPD},
	x.VUNPCKLPS: {op: x.UNPCKLPS}, x.VUNPCKLPD: {op: x.UNPCKLPD}, x.VUNPCKHPS: {op: x.UNPCKHPS}, x.VUNPCKHPD: {op: x.UNPCKHPD},
	x.VSHUFPS: {op: x.SHUFPS}, x.VSHUFPD: {op: x.SHUFPD, shift: 2},
	x.VBLENDPS: {op: x.BLENDPS, shift: 4}, x.VBLENDPD: {op: x.BLENDPD, shift: 2},
	x.VBLENDVPS: {op: x.BLENDVPS}, x.VBLENDVPD: {op: x.BLENDVPD},
	x.VMOVSLDUP: {op: x.MOVSLDUP}, x.VMOVSHDUP: {op: x.MOVSHDUP}, x.VMOVDDUP: {op: x.MOVDDUP},
	// Floating point, as SSE computes it on each lane, and the scalar
	// forms, whose first source gives the rest of the destination.
	x.VADDPS: {op: x.ADDPS}, x.VADDPD: {op: x.ADDPD}, x.VSUBPS: {op: x.SUBPS}, x.VSUBPD: {op: x.SUBPD},
	x.VMULPS: {op: x.MULPS}, x.VMULPD: {op: x.MULPD}, x.VDIVPS: {op: x.DIVPS}, x.VDIVPD: {op: x.DIVPD},
	x.VMINPS: {op: x.MINPS}, x.VMINPD: {op: x.MINPD}, x.VMAXPS: {op: x.MAXPS}, x.VMAXPD: {op: x.MAXPD},
	x.VSQRTPS: {op: x.SQRTPS}, x.VSQRTPD: {op: x.SQRTPD}, x.VRSQRTPS: {op: x.RSQRTPS}, x.VRCPPS: {op: x.RCPPS},
	x.VHADDPS: {op: x.HADDPS}, x.VHADDPD: {op: x.HADDPD}, x.VHSUBPS: {op: x.HSUBPS}, x.VHSUBPD: {op: x.HSUBPD},
	x.VADDSUBPS: {op: x.ADDSUBPS}, x.VADDSUBPD: {op: x.ADDSUBPD},
	x.VROUNDPS: {op: x.ROUNDPS}, x.VROUNDPD: {op: x.ROUNDPD},
	x.VCVTDQ2PS: {op: x.CVTDQ2PS}, x.VCVTPS2DQ: {op: x.CVTPS2DQ}, x.VCVTTPS2DQ: {op: x.CVTTPS2DQ},
	x.VADDSS: {op: x.ADDSS}, x.VADDSD: {op: x.ADDSD}, x.VSUBSS: {op: x.SUBSS}, x.VSUBSD: {op: x.SUBSD},
	x.VMULSS: {op: x.MULSS}, x.VMULSD: {op: x.MULSD}, x.VDIVSS: {op: x.DIVSS}, x.VDIVSD: {op: x.DIVSD},
	x.VMINSS: {op: x.MINSS}, x.VMINSD: {op: x.MINSD}, x.VMAXSS: {op: x.MAXSS}, x.VMAXSD: {op: x.MAXSD},
	x.VSQRTSS: {op: x.SQRTSS}, x.VSQRTSD: {op: x.SQRTSD}, x.VRSQRTSS: {op: x.RSQRTSS}, x.VRCPSS: {op: x.RCPSS},
	x.VROUNDSS: {op: x.ROUNDSS}, x.VROUNDSD: {op: x.ROUNDSD}, x.VCVTSS2SD: {op: x.CVTSS2SD}, x.VCVTSD2SS: {op: x.CVTSD2SS},
	x.VCOMISS: {op: x.COMISS}, x.VCOMISD: {op: x.COMISD}, x.VUCOMISS: {op: x.UCOMISS}, x.VUCOMISD: {op: x.UCOMISD},
}

// vexOwn is the VEX instructions that avx and avx2 run without an
// instruction of SSE.
var vexOwn = append([]x.Op{
	x.VZEROUPPER, x.VZEROALL, x.VMOVAPS, x.VMOVAPD, x.VMOVDQA, x.VMOVNTPS, x.VMOVNTPD, x.VMOVNTDQ, x.VMOVNTDQA,
	x.VMOVUPS, x.VMOVUPD, x.VMOVDQU, x.VLDDQU, x.VMOVSS, x.VMOVSD, x.VMOVLPS, x.VMOVLPD, x.VMOVHPS, x.VMOVHPD,
	x.VMOVHLPS, x.VMOVLHPS, x.VMOVD, x.VMOVQ, x.VPEXTRB, x.VPEXTRW, x.VPEXTRD, x.VPEXTRQ, x.VEXTRACTPS,
	x.VPINSRB, x.VPINSRW, x.VPINSRD, x.VPINSRQ, x.VINSERTPS, x.VPMOVMSKB, x.VMOVMSKPS, x.VMOVMSKPD,
	x.VPTEST, x.VTESTPS, x.VTESTPD, x.VPMOVSXBW, x.VPMOVSXBD, x.VPMOVSXBQ, x.VPMOVSXWD, x.VPMOVSXWQ, x.VPMOVSXDQ,
	x.VPMOVZXBW, x.VPMOVZXBD, x.VPMOVZXBQ, x.VPMOVZXWD, x.VPMOVZXWQ, x.VPMOVZXDQ,
	x.VPCMPESTRI, x.VPCMPESTRM, x.VPCMPISTRI, x.VPCMPISTRM, x.VLDMXCSR, x.VSTMXCSR, x.VMASKMOVDQU,
	x.VBROADCASTSS, x.VBROADCASTSD, x.VPBROADCASTB, x.VPBROADCASTW, x.VPBROADCASTD, x.VPBROADCASTQ,
	x.VBROADCASTF128, x.VBROADCASTI128, x.VINSERTF128, x.VINSERTI128, x.VEXTRACTF128, x.VEXTRACTI128,
	x.VPERM2F128, x.VPERM2I128, x.VPERMILPS, x.VPERMILPD, x.VPERMD, x.VPERMPS, x.VPERMQ, x.VPERMPD, x.VPBLENDD,
	x.VPSLLVD, x.VPSLLVQ, x.VPSRLVD, x.VPSRLVQ, x.VPSRAVD, x.VMASKMOVPS, x.VMASKMOVPD, x.VPMASKMOVD, x.VPMASKMOVQ,
	x.VPGATHERDD, x.VPGATHERDQ, x.VPGATHERQD, x.VPGATHERQQ, x.VGATHERDPS, x.VGATHERDPD, x.VGATHERQPS, x.VGATHERQPD,
	// Floating point: avx_fp.go, fma.go and f16c.go.
	x.VDPPS, x.VDPPD, x.VCMPPS, x.VCMPPD, x.VCMPSS, x.VCMPSD, x.VCVTPS2PD, x.VCVTPD2PS, x.VCVTDQ2PD, x.VCVTPD2DQ, x.VCVTTPD2DQ,
	x.VCVTSI2SS, x.VCVTSI2SD, x.VCVTSS2SI, x.VCVTSD2SI, x.VCVTTSS2SI, x.VCVTTSD2SI, x.VCVTPH2PS, x.VCVTPS2PH,
}, fmaOps...)

// vexInterpreted reports whether the interpreter runs the VEX instruction
// op. What it does not run yet the guest cannot be offered, and the
// translator does not run either.
func vexInterpreted(op x.Op) bool {
	if _, ok := vexSSE[op]; ok {
		return true
	}
	return vexOwnSet[op]
}

var vexOwnSet = func() map[x.Op]bool {
	m := map[x.Op]bool{}
	for _, op := range vexOwn {
		m[op] = true
	}
	return m
}()

// sse runs the SSE instruction op on each of the lanes of 128 bits of a
// VEX instruction's operands, on registers of their own: the destination,
// XMM1, starts as d, s is the source, in XMM2, m what the instruction
// finds in XMM0, the mask of the variable blends, and imm the constant of
// each lane, if it has one. alone says that op has no source besides its
// destination: a shift by a constant. The task's registers stay as they
// are but for the flags, which are op's. The exceptions of floating point
// that the lanes find are raised together: ok is false if one of them is
// not masked, or if op is no instruction here.
func (c *CPU) sse(op x.Op, lanes int, d, s, m *ymm, imm func(lane int) x.Arg, alone bool) (out ymm, ok bool) {
	saved, inst, isa := c.r, c.inst, c.isa
	t := &c.lane
	t.mxcsr, t.flags, t.rip, t.xcr0 = saved.mxcsr, saved.flags, saved.rip, saved.xcr0
	c.laneInst = x.Inst{Op: op, Mode: 64, AddrSize: 64, DataSize: 32, Len: inst.Len, Args: x.Args{x.X1, x.X2}}
	c.r, c.inst, c.isa = t, &c.laneInst, ^uint64(0)
	c.collect, c.collected = true, 0
	ok = true
	for k := range lanes {
		copy(t.ymm[1][:16], d[16*k:])
		copy(t.ymm[2][:16], s[16*k:])
		if m != nil {
			copy(t.ymm[0][:16], m[16*k:])
		}
		args := &c.laneInst.Args
		switch {
		case alone && imm != nil:
			args[1] = imm(k)
		case imm != nil:
			args[2] = imm(k)
		}
		if !c.vector() || c.event != running {
			ok = false
			break
		}
		copy(out[16*k:], t.ymm[1][:16])
	}
	c.r, c.inst, c.isa, c.collect = saved, inst, isa, false
	if !ok {
		return out, false
	}
	if c.raise(c.collected) {
		// An exception that is not masked leaves the flags too.
		return out, false
	}
	c.r.flags = t.flags
	return out, true
}

// vexLanes runs an instruction of vexSSE. Its operands are a destination
// and a first and second source (V H W), or a destination and a source
// (V W), each with a constant or a register in place of one (L) after
// them, or, for a shift by a constant, a destination and the register
// that it shifts (H U I).
func (c *CPU) vexLanes(f sseForm) bool {
	i := c.inst
	a := i.Args
	_, size, _ := vectorReg(a[0])
	lanes := size / 16
	var d, s, m ymm
	var mask *ymm
	var ok bool
	last := a[2]
	_, constant := a[2].(x.Imm)
	shift, compare := false, false
	switch f.op {
	case x.PSLLW, x.PSLLD, x.PSLLQ, x.PSRLW, x.PSRLD, x.PSRLQ, x.PSRAW, x.PSRAD, x.PSLLDQ, x.PSRLDQ:
		shift = true
	case x.COMISS, x.COMISD, x.UCOMISS, x.UCOMISD:
		compare = true
	}
	switch {
	case compare:
		// Two operands that are compared, and the flags.
		d, ok = c.vread(a[0])
		if ok {
			s, ok = c.vread(a[1])
		}
	case shift && constant:
		// The source is what the instruction shifts.
		d, ok = c.vread(a[1])
	case a[2] == nil || constant:
		s, ok = c.vread(a[1])
	default:
		d, ok = c.vread(a[1])
		if ok {
			s, ok = c.vread(a[2])
		}
		if lanes == 2 && c.vexSize(a[2]) == 16 {
			// A count in an XMM register shifts both lanes.
			copy(s[16:], s[:16])
		}
		last = a[3]
	}
	if !ok {
		return false
	}
	var imm func(int) x.Arg
	switch t := last.(type) {
	case x.Imm:
		imm = func(lane int) x.Arg { return x.Imm(byte(t) >> (uint(f.shift) * uint(lane))) }
	case x.Reg:
		if m, ok = c.vread(t); !ok {
			return false
		}
		mask = &m
	}
	out, ok := c.sse(f.op, lanes, &d, &s, mask, imm, shift && constant)
	if !ok || compare {
		return ok || c.event != running
	}
	return c.vwrite(a[0], out)
}

// avx runs a VEX instruction, or reports that it has none such.
func (c *CPU) avx() bool {
	i := c.inst
	if !c.vexAllowed(i) {
		return false
	}
	a, b, d := i.Args[0], i.Args[1], i.Args[2]
	if f, ok := vexSSE[i.Op]; ok {
		return c.vexLanes(f)
	}
	switch i.Op {
	case x.VZEROUPPER:
		for k := range c.r.ymm {
			clear(c.r.ymm[k][16:])
		}
	case x.VZEROALL:
		c.r.ymm = [16][32]byte{}
	case x.VMOVAPS, x.VMOVAPD, x.VMOVDQA, x.VMOVNTPS, x.VMOVNTPD, x.VMOVNTDQ, x.VMOVNTDQA:
		if !c.aligned(a) || !c.aligned(b) {
			return true
		}
		fallthrough
	case x.VMOVUPS, x.VMOVUPD, x.VMOVDQU, x.VLDDQU:
		v, ok := c.vread(b)
		return ok && c.vwrite(a, v)
	case x.VMOVSS, x.VMOVSD:
		n := 4
		if i.Op == x.VMOVSD {
			n = 8
		}
		if d == nil {
			// Memory to the low element of a register, the rest zeros, or
			// that element to memory.
			v, ok := c.vread(b)
			if _, mem := b.(x.Mem); !mem {
				clear(v[n:])
			}
			return ok && c.vwrite(a, v)
		}
		v, ok := c.vread(b)
		low, ok2 := c.vread(d)
		if !ok || !ok2 {
			return false
		}
		copy(v[:n], low[:n])
		return c.vwrite(a, v)
	case x.VMOVLPS, x.VMOVLPD, x.VMOVHPS, x.VMOVHPD, x.VMOVHLPS, x.VMOVLHPS:
		return c.vexHalves()
	case x.VMOVD, x.VMOVQ:
		n := 4
		if i.Op == x.VMOVQ {
			n = 8
		}
		v, ok := c.vread(b)
		if !ok {
			return false
		}
		clear(v[n:])
		if _, vec, _ := vectorReg(a); vec == 0 {
			if _, mem := a.(x.Mem); !mem {
				return c.write(a, n, le.Uint64(v[:]))
			}
		}
		return c.vwrite(a, v)
	case x.VPEXTRB, x.VPEXTRW, x.VPEXTRD, x.VPEXTRQ, x.VEXTRACTPS:
		n := map[x.Op]int{x.VPEXTRB: 1, x.VPEXTRW: 2, x.VPEXTRD: 4, x.VPEXTRQ: 8, x.VEXTRACTPS: 4}[i.Op]
		v, ok := c.vread(b)
		if !ok {
			return false
		}
		k := int(byte(c.read(d, 1))) & (16/n - 1)
		if _, mem := a.(x.Mem); mem {
			var out ymm
			copy(out[:n], v[k*n:])
			return c.vwrite(a, out)
		}
		return c.write(a, c.width(a), lane(v[k*n:], n))
	case x.VPINSRB, x.VPINSRW, x.VPINSRD, x.VPINSRQ:
		n := map[x.Op]int{x.VPINSRB: 1, x.VPINSRW: 2, x.VPINSRD: 4, x.VPINSRQ: 8}[i.Op]
		v, ok := c.vread(b)
		e, ok2 := c.vread(d)
		if !ok || !ok2 {
			return false
		}
		k := int(byte(c.read(i.Args[3], 1))) & (16/n - 1)
		copy(v[k*n:k*n+n], e[:n])
		return c.vwrite(a, v)
	case x.VINSERTPS:
		v, ok := c.vread(b)
		e, ok2 := c.vread(d)
		if !ok || !ok2 {
			return false
		}
		imm := int(byte(c.read(i.Args[3], 1)))
		from := 0
		if _, mem := d.(x.Mem); !mem {
			from = imm >> 6 * 4
		}
		to := imm >> 4 & 3 * 4
		copy(v[to:to+4], e[from:from+4])
		for j := range 4 {
			if imm&(1<<j) != 0 {
				clear(v[4*j : 4*j+4])
			}
		}
		return c.vwrite(a, v)
	case x.VPMOVMSKB, x.VMOVMSKPS, x.VMOVMSKPD:
		v, ok := c.vread(b)
		if !ok {
			return false
		}
		n := map[x.Op]int{x.VPMOVMSKB: 1, x.VMOVMSKPS: 4, x.VMOVMSKPD: 8}[i.Op]
		var z uint64
		for j := 0; j < c.vexSize(b)/n; j++ {
			z |= uint64(v[j*n+n-1]>>7) << j
		}
		return c.write(a, 4, z)
	case x.VPTEST, x.VTESTPS, x.VTESTPD:
		l, ok := c.vread(a)
		r, ok2 := c.vread(b)
		if !ok || !ok2 {
			return false
		}
		var and, andn byte
		for j := range c.vexSize(a) {
			// VTESTPS and VTESTPD look at the sign bits alone.
			bit := byte(0xff)
			switch {
			case i.Op == x.VTESTPS && j%4 != 3, i.Op == x.VTESTPD && j%8 != 7:
				bit = 0
			case i.Op != x.VPTEST:
				bit = 0x80
			}
			and |= l[j] & r[j] & bit
			andn |= ^l[j] & r[j] & bit
		}
		c.r.flags = c.r.flags&^arithmeticFlags | flag(and == 0, zf) | flag(andn == 0, cf)
	case x.VPMOVSXBW, x.VPMOVSXBD, x.VPMOVSXBQ, x.VPMOVSXWD, x.VPMOVSXWQ, x.VPMOVSXDQ,
		x.VPMOVZXBW, x.VPMOVZXBD, x.VPMOVZXBQ, x.VPMOVZXWD, x.VPMOVZXWQ, x.VPMOVZXDQ:
		return c.vexWiden()
	case x.VPCMPESTRI, x.VPCMPESTRM, x.VPCMPISTRI, x.VPCMPISTRM:
		legacy := *i
		legacy.Op = map[x.Op]x.Op{x.VPCMPESTRI: x.PCMPESTRI, x.VPCMPESTRM: x.PCMPESTRM,
			x.VPCMPISTRI: x.PCMPISTRI, x.VPCMPISTRM: x.PCMPISTRM}[i.Op]
		c.inst = &legacy
		ok := c.pcmpstr()
		c.inst = i
		if ok && c.event == running && (i.Op == x.VPCMPESTRM || i.Op == x.VPCMPISTRM) {
			clear(c.r.ymm[0][16:])
		}
		return ok
	case x.VLDMXCSR:
		v := c.read(a, 4)
		if c.event == running {
			if v>>16 != 0 {
				c.event, c.addr = gpf, c.r.rip
			} else {
				c.r.mxcsr = uint32(v)
			}
		}
	case x.VSTMXCSR:
		c.write(a, 4, uint64(c.r.mxcsr))
	case x.VMASKMOVDQU:
		return c.vexMaskStoreBytes()
	case x.VDPPS, x.VDPPD:
		return c.vexDot()
	case x.VCMPPS, x.VCMPPD, x.VCMPSS, x.VCMPSD:
		return c.vexCompare()
	case x.VCVTPS2PD, x.VCVTPD2PS, x.VCVTDQ2PD, x.VCVTPD2DQ, x.VCVTTPD2DQ:
		return c.vexConvert()
	case x.VCVTSI2SS, x.VCVTSI2SD:
		return c.vexFromInteger()
	case x.VCVTSS2SI, x.VCVTSD2SI, x.VCVTTSS2SI, x.VCVTTSD2SI:
		return c.vexToInteger()
	case x.VCVTPH2PS, x.VCVTPS2PH:
		return c.vexHalf()
	default:
		if _, ok := fmaShapes[i.Op]; ok {
			return c.fma()
		}
		return c.avx2()
	}
	return true
}

// vexHalves moves the halves of XMM registers: the MOVLPS kin and
// MOVHLPS and MOVLHPS.
func (c *CPU) vexHalves() bool {
	i := c.inst
	a, b, d := i.Args[0], i.Args[1], i.Args[2]
	high := i.Op == x.VMOVHPS || i.Op == x.VMOVHPD
	if _, mem := a.(x.Mem); mem {
		v, ok := c.vread(b)
		if !ok {
			return false
		}
		if high {
			copy(v[:8], v[8:16])
		}
		return c.vwrite(a, v)
	}
	v, ok := c.vread(b)
	s, ok2 := c.vread(d)
	if !ok || !ok2 {
		return false
	}
	switch i.Op {
	case x.VMOVHLPS:
		copy(v[:8], s[8:16])
	case x.VMOVLHPS, x.VMOVHPS, x.VMOVHPD:
		copy(v[8:16], s[:8])
	default:
		copy(v[:8], s[:8])
	}
	return c.vwrite(a, v)
}

// vexWiden is VPMOVSX and VPMOVZX: the low elements of the source, each
// made twice, four or eight times as wide, with its sign or zeros.
func (c *CPU) vexWiden() bool {
	i := c.inst
	from, to := 1, 2
	switch i.Op {
	case x.VPMOVSXBD, x.VPMOVZXBD:
		to = 4
	case x.VPMOVSXBQ, x.VPMOVZXBQ:
		to = 8
	case x.VPMOVSXWD, x.VPMOVZXWD:
		from, to = 2, 4
	case x.VPMOVSXWQ, x.VPMOVZXWQ:
		from, to = 2, 8
	case x.VPMOVSXDQ, x.VPMOVZXDQ:
		from, to = 4, 8
	}
	s, ok := c.vread(i.Args[1])
	if !ok {
		return false
	}
	sign := false
	switch i.Op {
	case x.VPMOVSXBW, x.VPMOVSXBD, x.VPMOVSXBQ, x.VPMOVSXWD, x.VPMOVSXWQ, x.VPMOVSXDQ:
		sign = true
	default:
		sign = false
	}
	var out ymm
	_, size, _ := vectorReg(i.Args[0])
	for j := 0; j < size/to; j++ {
		v := lane(s[j*from:], from)
		if sign {
			v = uint64(signed(v, from))
		}
		setLane(out[j*to:], to, v)
	}
	return c.vwrite(i.Args[0], out)
}

// vexMaskStoreBytes is VMASKMOVDQU: the bytes of the first register whose
// byte in the second has its top bit set, to the address in RDI. Every
// byte that it stores has to be one that it may.
func (c *CPU) vexMaskStoreBytes() bool {
	i := c.inst
	v, ok := c.vread(i.Args[0])
	m, ok2 := c.vread(i.Args[1])
	if !ok || !ok2 {
		return false
	}
	at := x.Mem{Base: x.RDI}
	if i.AddrSize == 32 {
		at.Base = x.EDI
	}
	for _, p := range i.Prefix {
		if p == 0 {
			break
		}
		switch byte(p) {
		case 0x64:
			at.Segment = x.FS
		case 0x65:
			at.Segment = x.GS
		}
	}
	va := c.address(at, true)
	for _, write := range []bool{false, true} {
		for j := range 16 {
			if m[j]&0x80 == 0 {
				continue
			}
			p := c.page(va+uint64(j), 1)
			if p == nil {
				return true
			}
			if write {
				p[(va+uint64(j))&4095] = v[j]
			}
		}
	}
	return true
}
