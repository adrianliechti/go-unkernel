package x64

import (
	x "golang.org/x/arch/x86/x86asm"
)

// The floating point of AVX, FMA and F16C on an ARM64 host, for what SSE's
// translations do not do on each half.

// vexFPArm64 reports whether vexFP translates i.
func vexFPArm64(i *x.Inst) bool {
	switch i.Op {
	case x.VCVTSI2SS, x.VCVTSI2SD, x.VCVTSS2SI, x.VCVTSD2SI, x.VCVTTSS2SI, x.VCVTTSD2SI,
		x.VCVTPH2PS, x.VCVTPS2PD, x.VCVTPD2PS, x.VCVTDQ2PD, x.VCVTPD2DQ, x.VCVTTPD2DQ,
		x.VCMPPS, x.VCMPPD, x.VCMPSS, x.VCMPSD, x.VCVTDQ2PS, x.VCVTPS2DQ, x.VCVTTPS2DQ:
		return true
	case x.VROUNDPS, x.VROUNDPD, x.VROUNDSS, x.VROUNDSD:
		// Not as a constant names with the inexact result flagged,
		// which the host has no instruction for.
		last := i.Args[2]
		if i.Op == x.VROUNDSS || i.Op == x.VROUNDSD {
			last = i.Args[3]
		}
		imm, ok := last.(x.Imm)
		return ok && imm&0xc != 0
	}
	_, ok := FMAShapes[i.Op]
	return ok
}

// vexFP translates the instructions that vexFPArm64 names.
func (t *translator) vexFP(i *x.Inst) bool {
	switch i.Op {
	case x.VCVTSS2SI, x.VCVTSD2SI, x.VCVTTSS2SI, x.VCVTTSD2SI:
		// SSE's, which writes no vector.
		legacy := *i
		legacy.Op = map[x.Op]x.Op{x.VCVTSS2SI: x.CVTSS2SI, x.VCVTSD2SI: x.CVTSD2SI,
			x.VCVTTSS2SI: x.CVTTSS2SI, x.VCVTTSD2SI: x.CVTTSD2SI}[i.Op]
		return t.vector(&legacy)
	case x.VCVTSI2SS, x.VCVTSI2SD:
		return t.vexFromInteger(i)
	case x.VCVTPH2PS, x.VCVTPS2PD, x.VCVTPD2PS, x.VCVTDQ2PD:
		return t.vexWidth(i)
	case x.VCVTPD2DQ, x.VCVTTPD2DQ:
		return t.vexToIntegers(i)
	case x.VCMPPS, x.VCMPPD, x.VCMPSS, x.VCMPSD:
		return t.vexCompare(i)
	case x.VCVTDQ2PS, x.VCVTPS2DQ, x.VCVTTPS2DQ:
		return t.vexSingles(i)
	case x.VROUNDPS, x.VROUNDPD, x.VROUNDSS, x.VROUNDSD:
		return t.vexRound(i)
	}
	if _, ok := FMAShapes[i.Op]; ok {
		return t.vexFMA(i)
	}
	return false
}

// vexFromInteger translates VCVTSI2SS and VCVTSI2SD (V H E): SSE's on a
// copy of the first source.
func (t *translator) vexFromInteger(i *x.Inst) bool {
	a := i.Args
	d, _, ok := vecOf(a[0])
	h, _, ok2 := vecOf(a[1])
	if !ok || !ok2 {
		return false
	}
	legacy := *i
	legacy.Op = x.CVTSI2SS
	if i.Op == x.VCVTSI2SD {
		legacy.Op = x.CVTSI2SD
	}
	legacy.Args = x.Args{x.X24, a[2]}
	t.vmov(vY0, h)
	if !t.vector(&legacy) {
		return false
	}
	t.frame()
	t.commit(d, false, vY0, vY0)
	return true
}

// vexWidth translates the conversions between numbers of two sizes that
// keep their count: VCVTPH2PS and VCVTPS2PD with FCVTL, VCVTPD2PS with
// FCVTN, and VCVTDQ2PD with SXTL and SCVTF. Their NaNs are the guest's.
func (t *translator) vexWidth(i *x.Inst) bool {
	a := i.Args
	d, wideD, ok := vecOf(a[0])
	if !ok {
		return false
	}
	t.frame()
	if i.Op == x.VCVTPD2PS {
		// Two numbers of each half of the source.
		wide := i.MemBytes == 32
		if _, w, ok := vecOf(a[1]); ok {
			wide = w
		}
		lo, hi, ok := t.vexOperand(a[1], wide, vY1, vY3, i.MemBytes, false)
		if !ok {
			return false
		}
		t.fp()
		t.emit(0x0e616800 | lo<<5 | vY0) // FCVTN
		if wide {
			t.emit(0x4e616800 | hi<<5 | vY0) // FCVTN2
		}
		t.frame()
		t.commit(d, false, vY0, vY0)
		return true
	}
	// The lower half of the source makes the lower half of the result,
	// and its upper half the upper.
	s, _, ok := t.vexOperand(a[1], false, vY1, vY1, i.MemBytes, false)
	if !ok {
		return false
	}
	t.fp()
	switch i.Op {
	case x.VCVTPH2PS:
		t.emit(0x0e217800 | s<<5 | vY0) // FCVTL
		if wideD {
			t.emit(0x4e217800 | s<<5 | vY2) // FCVTL2
		}
	case x.VCVTPS2PD:
		t.emit(0x0e617800 | s<<5 | vY0)
		if wideD {
			t.emit(0x4e617800 | s<<5 | vY2)
		}
	case x.VCVTDQ2PD:
		t.emit(0x0f20a400 | s<<5 | vY0)   // SXTL
		t.emit(0x4e61d800 | vY0<<5 | vY0) // SCVTF
		if wideD {
			t.emit(0x4f20a400 | s<<5 | vY2) // SXTL2
			t.emit(0x4e61d800 | vY2<<5 | vY2)
		}
	}
	t.frame()
	t.commit(d, wideD, vY0, vY2)
	return true
}

// vexToIntegers translates VCVTPD2DQ, which rounds as MXCSR says, and
// VCVTTPD2DQ, which truncates: FCVTZS, after FRINTX for the first, to 64
// bits and those to 32. A NaN or a number that may not fit in 32 bits,
// which the guest's processor makes the most negative integer and flags
// as an invalid operation only, starts the instruction again on the
// interpreter before the host computes anything.
func (t *translator) vexToIntegers(i *x.Inst) bool {
	a := i.Args
	d, _, ok := vecOf(a[0])
	if !ok {
		return false
	}
	wide := i.MemBytes == 32
	if _, w, ok := vecOf(a[1]); ok {
		wide = w
	}
	t.frame()
	lo, hi, ok := t.vexOperand(a[1], wide, vY1, vY3, i.MemBytes, false)
	if !ok {
		return false
	}
	t.fp()
	regs := []uint32{lo, hi}
	if !wide {
		regs = regs[:1]
	}
	t.vexBeyond(regs, 8, false, 0x41dfffffffc00000) // 2^31-1
	t.vexStep()
	convert := func(r, s uint32) {
		if i.Op == x.VCVTPD2DQ {
			t.emit(0x6e619800 | s<<5 | r) // FRINTX
			s = r
		}
		t.emit(0x4ee1b800 | s<<5 | r) // FCVTZS
	}
	convert(vY6, lo)
	t.emit(0x0ea12800 | vY6<<5 | vY0) // XTN
	if wide {
		convert(vY7, hi)
		t.emit(0x4ea12800 | vY7<<5 | vY0) // XTN2
	}
	t.frame()
	t.commit(d, false, vY0, vY0)
	return true
}

// vexCompare translates VCMPPS, VCMPPD, VCMPSS and VCMPSD, with all 32
// predicates. A NaN starts the instruction again on the interpreter: the
// host's comparisons raise the invalid operation for one otherwise than
// the guest's predicates do, and flag a denormal number compared with one
// as the guest's processor does not. Without NaNs, a predicate is one of
// equal, less, less or equal, their opposites, or always or never; one of
// those compares the numbers too, for the denormal operands.
func (t *translator) vexCompare(i *x.Inst) bool {
	a := i.Args
	d, wide, ok := vecOf(a[0])
	imm, ok2 := a[3].(x.Imm)
	if !ok || !ok2 {
		return false
	}
	p := uint8(imm) & 15
	scalar := i.Op == x.VCMPSS || i.Op == x.VCMPSD
	n := 4
	double := uint32(0)
	if i.Op == x.VCMPPD || i.Op == x.VCMPSD {
		n, double = 8, 1<<22
	}
	t.frame()
	h, hhi, ok := t.halves(a[1], wide, vY4)
	if !ok {
		return false
	}
	slo, shi, ok := t.vexOperand(a[2], wide, vY1, vY3, i.MemBytes, false)
	if !ok {
		return false
	}
	t.fp()
	regs := []uint32{h, slo, hhi, shi}
	if !wide {
		regs = regs[:2]
	}
	t.vexNaNs(regs, n, scalar)
	t.vexStep()
	eq, ge, gt := uint32(0x4e20e400), uint32(0x6e20e400), uint32(0x6ea0e400)
	if scalar {
		eq, ge, gt = 0x5e20e400, 0x7e20e400, 0x7ea0e400
	}
	eq, ge, gt = eq|double, ge|double, gt|double
	half := func(r, l, s uint32) {
		switch p {
		case 1, 5:
			t.v3(gt, r, s, l) // less
		case 2, 6:
			t.v3(ge, r, s, l)
		case 9, 13:
			t.v3(ge, r, l, s)
		case 10, 14:
			t.v3(gt, r, l, s)
		default:
			t.v3(eq, r, l, s)
		}
		switch p {
		case 4, 5, 6, 9, 10, 12:
			t.emit(0x6e205800 | r<<5 | r) // NOT
		case 3, 11:
			t.emit(0x6f00e400 | r) // MOVI: zeros
		case 7, 15:
			t.emit(0x6f07e7e0 | r) // MOVI: ones
		}
	}
	if scalar {
		half(vY5, h, slo)
		size := uint32(2)
		if n == 8 {
			size = 3
		}
		t.vmov(vY0, h)
		t.ins(size, vY0, 0, vY5, 0)
		t.frame()
		t.commit(d, false, vY0, vY0)
		return true
	}
	half(vY0, h, slo)
	if wide {
		half(vY2, hhi, shi)
	}
	t.frame()
	t.commit(d, wide, vY0, vY2)
	return true
}

// vexNaNs is vexNaN of the numbers in vectors regs, of which only the
// first may be vT0.
func (t *translator) vexNaNs(regs []uint32, n int, scalar bool) {
	inf := uint64(0x7f800000)
	if n == 8 {
		inf = 0x7ff0000000000000
	}
	t.vexBeyond(regs, n, scalar, inf)
}

// vexStep starts instruction i again on the interpreter where register
// hA is not zero.
func (t *translator) vexStep() {
	at := t.cbnz(true, hA)
	t.late = append(t.late, late{kind: lateStep, at: at, k: t.n, off: t.ti.off, carry: t.carry})
}

// vexNaN makes hA zero where none of the n-byte numbers in vectors lo
// and, for an instruction of 256 bits, hi is a NaN; of one number only
// the lowest of lo where scalar says so. lo may be vT0.
func (t *translator) vexNaN(lo, hi uint32, wide bool, n int, scalar bool) {
	regs := []uint32{lo, hi}
	if !wide {
		regs = regs[:1]
	}
	t.vexNaNs(regs, n, scalar)
}

// vexBeyond makes hA zero where no n-byte number in vectors regs, or only
// the lowest of each where scalar says so, is larger in magnitude than the
// bits of bound say; with an infinity's bits, where none is a NaN. It
// compares their bits as integers, which raises no exception: a comparison
// of numbers flags a denormal one as the guest's denormal operand where
// the host has the alternate handling. It uses vT0 to vT2 and hC; only the
// first of regs may be vT0.
func (t *translator) vexBeyond(regs []uint32, n int, scalar bool, bound uint64) {
	// Shifted out of its sign, the bits of a number are more than those
	// of bound so shifted.
	size, width := uint32(2), uint32(32)
	if n == 8 {
		size, width = 3, 64
	}
	shl := uint32(0x4f005400) | (width+1)<<16 // SHL by 1
	cmhi := uint32(0x6e203400) | size<<22
	t.emit(shl | regs[0]<<5 | vT2)
	t.dupConst(vT0, bound<<1, size)
	t.v3(cmhi, vT2, vT2, vT0)
	for _, r := range regs[1:] {
		t.emit(shl | r<<5 | vT1)
		t.v3(cmhi, vT1, vT1, vT0)
		t.v3(0x4ea01c00, vT2, vT2, vT1) // ORR
	}
	switch {
	case scalar && n == 4:
		t.emit(0x0e043c00 | vT2<<5 | hA) // UMOV of the lowest word
		return
	case scalar:
		t.emit(0x4e083c00 | vT2<<5 | hA) // of the lowest doubleword
		return
	}
	t.emit(0x4e083c00 | vT2<<5 | hA) // the lower doubleword
	t.emit(0x4e183c00 | vT2<<5 | hC) // the upper
	t.rrr(opORR, true, hA, hA, hC)
}

// vexFMA translates the fused multiply-adds of FMA3 with the host's:
// FMADD and its kin on one number, FMLA and FMLS on vectors, which round
// once as the guest's do. With the processor's alternate handling they
// also pick the NaN that the guest's do, of the multiplied first, and
// make the same default one, also where FNMSUB negates the addend of one
// number. A result that is a NaN otherwise, of a vector whose addend FNEG
// negates first, which may flip a NaN's sign even with the alternate
// handling (QEMU's does), and of ADDSUB and SUBADD, whose addend has its
// sign flipped in some elements, starts the instruction again on the
// interpreter.
func (t *translator) vexFMA(i *x.Inst) bool {
	sh, ok := FMAShapes[i.Op]
	if !ok {
		return false
	}
	a := i.Args
	d, wide, ok := vecOf(a[0])
	s2, _, ok2 := vecOf(a[1])
	if !ok || !ok2 {
		return false
	}
	check := !hostAFP || sh.Alternate != 0 || sh.NegAdd && !sh.Scalar
	t.frame()
	s3, s3hi, ok := t.vexOperand(a[2], wide, vY1, vY3, i.MemBytes, false)
	if !ok {
		return false
	}
	s1, s1hi, s2hi := d, d, s2
	if wide {
		t.upper(true, vY4, d)
		t.upper(true, vY5, s2)
		s1hi, s2hi = vY4, vY5
	}
	// What is multiplied, and what is added.
	roles := func(s1, s2, s3 uint32) (uint32, uint32, uint32) {
		switch sh.Order {
		case 132:
			return s1, s3, s2
		case 213:
			return s2, s1, s3
		}
		return s2, s3, s1
	}
	t.fp()
	double := uint32(0)
	if sh.N == 8 {
		double = 1 << 22
	}
	if sh.Scalar {
		// FMADD: a*b+c, FMSUB: c-a*b, FNMADD: -c-a*b, FNMSUB: a*b-c.
		ma, mb, c := roles(s1, s2, s3)
		word := uint32(0x1f000000) | double
		switch {
		case sh.NegMul && sh.NegAdd:
			word |= 1 << 21
		case sh.NegMul:
			word |= 1 << 15
		case sh.NegAdd:
			word |= 1<<21 | 1<<15
		}
		size := uint32(2)
		if sh.N == 8 {
			size = 3
		}
		if !check {
			// The rest of the destination, the first source, stays:
			// FMADD keeps the rest of its addend's register.
			if c == d {
				t.emit(word | mb<<16 | c<<10 | ma<<5 | d)
			} else {
				t.emit(word | mb<<16 | c<<10 | ma<<5 | vY6)
				t.ins(size, d, 0, vY6, 0)
			}
			t.frame()
			t.clearUpper(d)
			return true
		}
		t.emit(word | mb<<16 | c<<10 | ma<<5 | vY6)
		t.vexNaN(vY6, vY6, false, sh.N, true)
		t.vexStep()
		t.vmov(vY0, s1)
		t.ins(size, vY0, 0, vY6, 0)
		t.frame()
		t.commit(d, false, vY0, vY0)
		return true
	}
	if sh.Alternate != 0 {
		// The signs of the elements whose addend is subtracted: the even
		// ones of ADDSUB, the odd ones of SUBADD.
		switch {
		case sh.N == 4 && sh.Alternate == 1:
			t.dupConst(vY6, 1<<31, 3)
		case sh.N == 4:
			t.dupConst(vY6, 1<<63, 3)
		default:
			t.emit(0x6f00e400 | vY6) // MOVI: zeros
			t.movImm(hA, 1<<63)
			t.emit(0x4e001c00 | uint32(8+16*(sh.Alternate-1))<<16 | hA<<5 | vY6) // INS from a general register
		}
	}
	half := func(r, ma, mb, c uint32) {
		switch {
		case sh.Alternate != 0:
			t.v3(0x6e201c00, r, c, vY6) // EOR
		case sh.NegAdd:
			t.emit(0x6ea0f800 | double | c<<5 | r) // FNEG
		default:
			t.vmov(r, c)
		}
		op := uint32(0x4e20cc00) // FMLA: r + ma*mb
		if sh.NegMul {
			op = 0x4ea0cc00 // FMLS: r - ma*mb
		}
		t.v3(op|double, r, ma, mb)
	}
	// What accumulates the results: an addend that is the destination
	// itself where nothing starts again and nothing negates it first.
	lo, hi := uint32(vY0), uint32(vY2)
	if !check && sh.Order == 231 && !sh.NegAdd {
		lo, hi = d, s1hi
	}
	ma, mb, c := roles(s1, s2, s3)
	half(lo, ma, mb, c)
	if wide {
		ma, mb, c = roles(s1hi, s2hi, s3hi)
		half(hi, ma, mb, c)
	}
	if check {
		t.vexNaN(lo, hi, wide, sh.N, false)
		t.vexStep()
	}
	t.frame()
	t.commit(d, wide, lo, hi)
	return true
}

// vexSingles translates the conversions between single precision and
// integers of 32 bits: VCVTDQ2PS with SCVTF, VCVTTPS2DQ with FCVTZS and
// VCVTPS2DQ with FRINTX and FCVTZS. A NaN or a number that may not fit
// starts the instruction again on the interpreter before the host
// computes anything, as for VCVTPD2DQ.
func (t *translator) vexSingles(i *x.Inst) bool {
	a := i.Args
	d, wide, ok := vecOf(a[0])
	if !ok {
		return false
	}
	t.frame()
	lo, hi, ok := t.vexOperand(a[1], wide, vY1, vY3, i.MemBytes, false)
	if !ok {
		return false
	}
	t.fp()
	if i.Op != x.VCVTDQ2PS {
		regs := []uint32{lo, hi}
		if !wide {
			regs = regs[:1]
		}
		t.vexBeyond(regs, 4, false, 0x4effffff) // the largest below 2^31
		t.vexStep()
	}
	convert := func(r, s uint32) {
		switch i.Op {
		case x.VCVTDQ2PS:
			t.emit(0x4e21d800 | s<<5 | r) // SCVTF
			return
		case x.VCVTPS2DQ:
			t.emit(0x6e219800 | s<<5 | r) // FRINTX
			s = r
		}
		t.emit(0x4ea1b800 | s<<5 | r) // FCVTZS
	}
	convert(vY0, lo)
	if wide {
		convert(vY2, hi)
	}
	t.frame()
	t.commit(d, wide, vY0, vY2)
	return true
}

// vexRound translates VROUNDPS and VROUNDPD (V W I), and VROUNDSS and
// VROUNDSD (V H W I), with FRINTN, FRINTM, FRINTP or FRINTZ where the
// constant names the rounding and leaves the inexact result unflagged,
// FRINTI where MXCSR rounds and it is unflagged, and FRINTX where it is
// flagged.
func (t *translator) vexRound(i *x.Inst) bool {
	a := i.Args
	d, wide, ok := vecOf(a[0])
	if !ok {
		return false
	}
	scalar := i.Op == x.VROUNDSS || i.Op == x.VROUNDSD
	src, last := a[1], a[2]
	if scalar {
		src, last = a[2], a[3]
	}
	imm, ok := last.(x.Imm)
	if !ok || imm&0xc == 0 {
		return false
	}
	double := uint32(0)
	if i.Op == x.VROUNDPD || i.Op == x.VROUNDSD {
		double = 1 << 22
	}
	// FRINTN, FRINTM, FRINTP, FRINTZ; FRINTI and FRINTX: on vectors, and
	// on one number.
	words := [6][2]uint32{
		{0x4e218800, 0x1e244000}, {0x4e219800, 0x1e254000}, {0x4ea18800, 0x1e24c000}, {0x4ea19800, 0x1e25c000},
		{0x6ea19800, 0x1e27c000}, {0x6e219800, 0x1e274000},
	}
	k := int(imm & 3)
	switch {
	case imm&4 != 0 && imm&8 != 0:
		k = 4
	case imm&4 != 0:
		k = 5
	}
	t.frame()
	s, shi, ok := t.vexOperand(src, wide, vY1, vY3, i.MemBytes, false)
	if !ok {
		return false
	}
	t.fp()
	if scalar {
		h, _, ok := vecOf(a[1])
		if !ok {
			return false
		}
		size := uint32(2)
		if double != 0 {
			size = 3
		}
		t.emit(words[k][1] | double | s<<5 | vY6)
		t.vmov(vY0, h)
		t.ins(size, vY0, 0, vY6, 0)
		t.frame()
		t.commit(d, false, vY0, vY0)
		return true
	}
	t.emit(words[k][0] | double | s<<5 | vY0)
	if wide {
		t.emit(words[k][0] | double | shi<<5 | vY2)
	}
	t.frame()
	t.commit(d, wide, vY0, vY2)
	return true
}
