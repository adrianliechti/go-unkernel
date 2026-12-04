package wasm

import (
	"math"

	"github.com/adrianliechti/roomette/internal/a64"
	w "github.com/adrianliechti/roomette/internal/wasm"
)

// Fused multiply-add, and the floating point of AdvSIMD, for the
// translator to WebAssembly: element by element, with the arithmetic of
// fp.go and its Inexact. What would raise another exception goes to
// the interpreter, before the instruction writes anything; FPSR may have
// had Inexact added for elements before, which the instruction raises
// too.

// fp3 translates FMADD, FMSUB, FNMADD and FNMSUB.
func (t *wtr) fp3(inst uint32) bool {
	c := &t.C
	k, ok := t.fkindH(inst)
	if !ok || inst>>31 != 0 {
		return false
	}
	o1, o0 := inst>>21&1, inst>>15&1
	t.fbegin()
	x, y, a := t.fload(k, a64.Rn(inst)), t.fload(k, a64.Rm(inst)), t.fload(k, a64.Ra(inst))
	neg := func(l uint32) {
		c.LocalGet(l)
		c.Op(k.Op(w.F32Neg))
		c.LocalSet(l)
	}
	if o0 != o1 {
		neg(x)
	}
	if o1 != 0 {
		neg(a)
	}
	r := t.ftmp(k)
	t.ffma(k, a, x, y, r)
	t.fput(k, a64.Rd(inst), r)
	return true
}

// felem loads element e of format k of Vn into a new local.
func (t *wtr) felem(k wfp, n uint32, e int) uint32 {
	c := &t.C
	if t.half {
		return t.halfElem(n, e)
	}
	l := t.ftmp(k)
	c.LocalGet(lRegs)
	if k.Dbl {
		c.Mem(w.F64Load, 0, 0, vOff(n)+8*uint32(e))
	} else {
		c.Mem(w.F32Load, 0, 0, vOff(n)+4*uint32(e))
	}
	c.LocalSet(l)
	return l
}

// fbits pushes the bits of local l of format k as an i64.
func (t *wtr) fbits(k wfp, l uint32) {
	if t.half {
		t.halfStore(l)
		return
	}
	t.C.LocalGet(l)
	if k.Dbl {
		t.C.Op(w.I64ReinterpretF64)
	} else {
		t.C.Op(w.I32ReinterpretF32, w.I64ExtendI32U)
	}
}

// fnegated is a new local of -x.
func (t *wtr) fnegated(k wfp, x uint32) uint32 {
	l := t.ftmp(k)
	t.C.LocalGet(x)
	t.C.Op(k.Op(w.F32Neg))
	t.C.LocalSet(l)
	return l
}

// fop pushes the bits of op (binary's, or -2 FMLA, -3 FMLS) of x and y,
// locals of format k, acc the accumulator of FMLA and FMLS.
func (t *wtr) fop(op int, k wfp, x, y, acc uint32) {
	c := &t.C
	r := t.ftmp(k)
	nan := func() {
		t.isNaN(k, x)
		t.isNaN(k, y)
		c.Op(w.I32Or)
		t.bail()
	}
	switch op {
	case a64.FAdd:
		t.fadd(k, x, y, r)
	case a64.FSub, a64.FAbd:
		t.fadd(k, x, t.fnegated(k, y), r)
		if op == a64.FAbd {
			c.LocalGet(r)
			c.Op(k.Op(w.F32Abs))
			c.LocalSet(r)
		}
	case a64.FMul, a64.FMulX:
		t.fmul(k, x, y, r)
	case a64.FDiv:
		t.fdiv(k, x, y, r)
	case a64.FMax, a64.FMin, a64.FMaxNM, a64.FMinNM:
		nan()
		c.LocalGet(x)
		c.LocalGet(y)
		if op == a64.FMax || op == a64.FMaxNM {
			c.Op(k.Op(w.F32Max))
		} else {
			c.Op(k.Op(w.F32Min))
		}
		c.LocalSet(r)
	case a64.FRecps, a64.FRsqrts: // 2 - x*y, (3 - x*y)/2, rounded once
		v := 2.0
		if op == a64.FRsqrts {
			v = 3
		}
		cst := t.ftmp(k)
		t.fconst(k, v)
		c.LocalSet(cst)
		t.ffma(k, cst, t.fnegated(k, x), y, r)
		if op == a64.FRsqrts {
			// Halving is exact but for what is tiny.
			t.absLess(k, r, 0x1p-120)
			c.LocalGet(r)
			t.fconst(k, 0)
			c.Op(k.Cmp(w.F32Ne), w.I32And)
			t.bail()
			c.LocalGet(r)
			t.fconst(k, 0.5)
			c.Op(k.Op(w.F32Mul))
			c.LocalSet(r)
		}
	case a64.FCmEQ, a64.FCmGE, a64.FCmGT, a64.FAcGE, a64.FAcGT:
		nan()
		get := func(l uint32) {
			c.LocalGet(l)
			if op >= a64.FAcGE {
				c.Op(k.Op(w.F32Abs))
			}
		}
		get(x)
		get(y)
		switch op {
		case a64.FCmEQ:
			c.Op(k.Cmp(w.F32Eq))
		case a64.FCmGE, a64.FAcGE:
			c.Op(k.Cmp(w.F32Ge))
		default:
			c.Op(k.Cmp(w.F32Gt))
		}
		c.Op(w.I64ExtendI32U)
		c.I64Const(-1)
		c.Op(w.I64Mul)
		return
	case -2:
		t.ffma(k, acc, x, y, r)
	case -3:
		t.ffma(k, acc, t.fnegated(k, x), y, r)
	default:
		panic("a64: no such operation of floating point")
	}
	t.fbits(k, r)
}

// fvecFormat is the format of AdvSIMD floating point of bit 22, and the
// bits and number of the elements of a vector of q.
func fvecFormat(inst uint32, q uint32, half bool) (k wfp, eb uint32, elems int) {
	if half {
		return wDouble, 16, int(4 << q)
	}
	k = wfp{Dbl: inst>>22&1 != 0}
	eb = 32
	if k.Dbl {
		eb = 64
	}
	return k, eb, int(64 << q / eb)
}

// fpSame translates the floating-point three same instructions, of vectors
// and scalars, but FMLAL and its kin (threeSameFP's rules).
func (t *wtr) fpSame(inst uint32, scalar bool) bool {
	if inst>>11&31 < 0x18 {
		return false
	}
	return t.fpSameOf(inst, scalar, false)
}

// fpSameHalf translates the floating-point three same instructions of half
// precision, FP16's encodings, of vectors and scalars.
func (t *wtr) fpSameHalf(inst uint32, scalar bool) bool {
	return t.isa&a64.IsaFP16 != 0 && t.fpSameOf(inst, scalar, true)
}

func (t *wtr) fpSameOf(inst uint32, scalar, half bool) bool {
	q, key := inst>>30&1, inst>>29&1<<4|inst>>23&1<<3|inst>>11&7
	op := a64.ThreeSameOps[key]
	pairwise := key == 0x10 || key == 0x12 || key == 0x16 || key == 0x18 || key == 0x1e
	switch {
	case op == -1:
		return false
	case op == -4:
		return !half && !scalar && t.fmlal(inst, false)
	case scalar:
		switch key {
		case 0x03, 0x04, 0x07, 0x0f, 0x14, 0x15, 0x1a, 0x1c, 0x1d:
		default:
			return false
		}
	}
	k, eb, elems := fvecFormat(inst, q, half)
	if !half && !scalar && k.Dbl && q == 0 {
		return false
	}
	if scalar {
		elems = 1
	}
	n, m, d := a64.Rn(inst), a64.Rm(inst), a64.Rd(inst)
	t.half = half
	t.fbegin()
	fused := !half && !scalar && (op == -2 || op == -3) && t.fmlaFused(k, q, n, d, op == -3, func() { t.vget(m) })
	t.lanes(eb, 0, elems, t.zeros, func(e int) {
		var x, y uint32
		if pairwise {
			src, j := n, 2*e
			if j >= elems {
				src, j = m, j-elems
			}
			x, y = t.felem(k, src, j), t.felem(k, src, j+1)
		} else {
			x, y = t.felem(k, n, e), t.felem(k, m, e)
		}
		var acc uint32
		if op < 0 {
			acc = t.felem(k, d, e)
		}
		t.fop(op, k, x, y, acc)
	})
	if scalar {
		t.vput(d, 1)
	} else {
		t.vput(d, q)
	}
	t.fmlaEnd(fused)
	return true
}

// fpByElem translates FMLA, FMLS, FMUL and FMULX by element, of vectors
// and scalars (byElementFP's rules, but of half precision).
func (t *wtr) fpByElem(inst uint32, scalar bool) bool {
	q, u, size, op := inst>>30&1, inst>>29&1, inst>>22&3, inst>>12&15
	l, h := inst>>21&1, inst>>11&1
	key := u<<4 | op
	switch key {
	case 0x01, 0x05, 0x09, 0x19:
	case 0x00, 0x04, 0x18, 0x1c:
		return !scalar && size == 2 && t.fmlal(inst, true)
	case 0x11, 0x13, 0x15, 0x17:
		return !scalar && t.complexFP(inst, true)
	default:
		return false
	}
	var k wfp
	var index int
	m := a64.Rm(inst)
	eb := uint32(32)
	switch size {
	case 0:
		if t.isa&a64.IsaFP16 == 0 {
			return false
		}
		k, index, eb, m = wDouble, int(h<<2|l<<1|m>>4), 16, m&15
		t.half = true
	case 2:
		k, index = wSingle, int(h<<1|l)
	case 3:
		if l != 0 || !scalar && q == 0 {
			return false
		}
		k, index = wDouble, int(h)
	default:
		return false
	}
	if k.Dbl && !t.half {
		eb = 64
	}
	elems := int(64 << q / eb)
	if scalar {
		elems = 1
	}
	n, d := a64.Rn(inst), a64.Rd(inst)
	ops := map[uint32]int{0x01: -2, 0x05: -3, 0x09: a64.FMul, 0x19: a64.FMulX}
	t.fbegin()
	fused := !t.half && !scalar && (key == 0x01 || key == 0x05) && t.fmlaFused(k, q, n, d, key == 0x05, func() {
		y := t.felem(k, m, index)
		t.C.LocalGet(y)
		t.C.SIMD(fsplat(k))
	})
	t.lanes(eb, 0, elems, t.zeros, func(e int) {
		x, y := t.felem(k, n, e), t.felem(k, m, index)
		var acc uint32
		if key == 0x01 || key == 0x05 {
			acc = t.felem(k, d, e)
		}
		t.fop(ops[key], k, x, y, acc)
	})
	if scalar {
		t.vput(d, 1)
	} else {
		t.vput(d, q)
	}
	t.fmlaEnd(fused)
	return true
}

// fmlaFused starts FMLA, or FMLS if sub, of the vectors of format k in Vd,
// Vn and the one that pushY pushes, where the host's relaxed multiply-adds
// are fused: while FPSR has Inexact raised already, every element at once,
// each rounded once, leaving for the interpreter unless every sum raises
// nothing but Inexact (w.FusedLeast's rules). It says whether it did: the
// code of the other case is then the caller's, in an Else that fmlaEnd
// ends, and the elements' fused multiply-adds there are exact ones alone.
func (t *wtr) fmlaFused(k wfp, q, n, d uint32, sub bool, pushY func()) bool {
	if !t.feat.FusedMulAdd {
		return false
	}
	c := &t.C
	t.sticky()
	c.If(w.Void)
	x, y, acc, r := t.TmpV128(), t.TmpV128(), t.TmpV128(), t.TmpV128()
	t.vget(n)
	c.LocalSet(x)
	pushY()
	c.LocalSet(y)
	t.vget(d)
	c.LocalSet(acc)
	cmp, sign, madd, all := uint32(0), uint32(0), uint32(w.F32x4RelaxedMadd), uint32(w.I32x4AllTrue)
	if k.Dbl {
		cmp, sign, madd, all = w.F64x2CmpDelta, w.F64x2Delta, w.F64x2RelaxedMadd, w.I64x2AllTrue
	}
	if sub {
		madd++ // relaxed_nmadd: -(x*y) + acc
	}
	c.LocalGet(x)
	c.LocalGet(y)
	c.LocalGet(acc)
	c.SIMD(madd)
	c.LocalSet(r)
	// Each element a finite sum of at least the bound, or an exact zero.
	abs := func(cmpOp uint32, v float64) {
		c.LocalGet(r)
		c.SIMD(w.F32x4Abs + sign)
		t.fconst(k, v)
		c.SIMD(fsplat(k))
		c.SIMD(cmpOp + cmp)
	}
	abs(w.F32x4Ge, w.FusedLeast(k))
	abs(w.F32x4Lt, math.Inf(1))
	c.SIMD(w.V128And)
	zero := func(l uint32) {
		c.LocalGet(l)
		c.V128Const([16]byte{})
		c.SIMD(w.F32x4Eq + cmp)
	}
	zero(r)
	zero(acc)
	c.SIMD(w.V128And)
	zero(x)
	zero(y)
	c.SIMD(w.V128Or)
	c.SIMD(w.V128And)
	c.SIMD(w.V128Or)
	if q == 0 {
		// The high elements are not the instruction's.
		c.V128Const(highHalf)
		c.SIMD(w.V128Or)
	}
	c.SIMD(all)
	c.Op(w.I32Eqz)
	t.bail()
	c.LocalGet(r)
	t.vput(d, q)
	c.Else()
	t.exactFMA = true
	return true
}

// fmlaEnd ends what fmlaFused started, if it did.
func (t *wtr) fmlaEnd(fused bool) {
	if fused {
		t.exactFMA = false
		t.C.End()
	}
}

// fsplat is the splat of format k.
func fsplat(k wfp) uint32 {
	if k.Dbl {
		return w.F64x2Splat
	}
	return w.F32x4Splat
}

// fpPairScalar translates FADDP, FMAXP, FMINP, FMAXNMP and FMINNMP of a
// scalar: of the two elements of Vn (pairwiseFP's rules).
func (t *wtr) fpPairScalar(inst uint32) bool {
	u, a, op := inst>>29&1, inst>>23&1, inst>>12&31
	if u == 0 && (inst>>22&1 != 0 || t.isa&a64.IsaFP16 == 0) {
		return false
	}
	var kind int
	switch {
	case op == 0x0c:
		kind = a64.FMaxNM + int(a)
	case op == 0x0d && a == 0:
		kind = a64.FAdd
	case op == 0x0f:
		kind = a64.FMax + int(a)
	default:
		return false
	}
	k := wfp{Dbl: inst>>22&1 != 0}
	eb := uint32(32)
	if k.Dbl {
		eb = 64
	}
	if u == 0 {
		k, eb = wDouble, 16
		t.half = true
	}
	n := a64.Rn(inst)
	t.fbegin()
	t.lanes(eb, 0, 1, t.zeros, func(int) { t.fop(kind, k, t.felem(k, n, 0), t.felem(k, n, 1), 0) })
	t.vput(a64.Rd(inst), 1)
	return true
}

// fpReduce translates FMAXV, FMINV, FMAXNMV and FMINNMV of singles
// (reduceFP's rules, but of half precision).
func (t *wtr) fpReduce(inst uint32) bool {
	q, u, a, op := inst>>30&1, inst>>29&1, inst>>23&1, inst>>12&31
	if u == 0 && inst>>22&1 == 0 && (op == 0x0c || op == 0x0f) {
		return t.fpReduceHalf(inst)
	}
	if u == 0 || inst>>22&1 != 0 || q == 0 || op != 0x0c && op != 0x0f {
		return false
	}
	kind := a64.FMaxNM + int(a)
	if op == 0x0f {
		kind = a64.FMax + int(a)
	}
	n := a64.Rn(inst)
	t.fbegin()
	k := wSingle
	t.lanes(32, 0, 1, t.zeros, func(int) {
		var v [4]uint32
		for e := range v {
			v[e] = t.felem(k, n, e)
		}
		// As reduce: the halves, and then the two.
		pair := func(x, y uint32) uint32 {
			t.fop(kind, k, x, y, 0)
			r := t.ftmp(k)
			t.C.Op(w.I32WrapI64, w.F32ReinterpretI32)
			t.C.LocalSet(r)
			return r
		}
		t.fop(kind, k, pair(v[0], v[1]), pair(v[2], v[3]), 0)
	})
	t.vput(a64.Rd(inst), 1)
	return true
}

// Rounding modes of the conversions and FRINT*.
const (
	fmN = w.RoundNearest
	fmP = w.RoundPlus
	fmM = w.RoundMinus
	fmZ = w.RoundZero
	fmA = w.RoundAway
)

// fpMisc translates the floating-point two-register instructions, of
// vectors and scalars, but the estimates, FRECPX, FRINT32 and FRINT64 and
// the conversions between precisions (twoMiscFP's rules).
func (t *wtr) fpMisc(inst uint32, scalar bool) bool {
	return t.fpMiscOf(inst, scalar, false)
}

// fpMiscHalf translates the floating-point two-register instructions of
// half precision, FP16's encodings.
func (t *wtr) fpMiscHalf(inst uint32, scalar bool) bool {
	return inst>>22&1 != 0 && t.isa&a64.IsaFP16 != 0 && t.fpMiscOf(inst, scalar, true)
}

func (t *wtr) fpMiscOf(inst uint32, scalar, half bool) bool {
	c := &t.C
	q, u, op := inst>>30&1, inst>>29&1 != 0, inst>>12&31
	key := inst>>29&1<<6 | inst>>23&1<<5 | op
	if !(op >= 0x0c && op < 0x12 || op >= 0x15) {
		return false
	}
	if !half && (key == 0x16 || key == 0x56 || key == 0x17 || key == 0x36) {
		return t.fpConvertVec(inst, scalar, key)
	}
	switch key {
	case 0x2c, 0x6c, 0x2d, 0x6d, 0x2e,
		0x1a, 0x1b, 0x1c, 0x3a, 0x3b, 0x5a, 0x5b, 0x5c, 0x7a, 0x7b,
		0x1d, 0x5d:
	case 0x2f, 0x6f, 0x18, 0x19, 0x38, 0x39, 0x58, 0x59, 0x79, 0x7f:
		if scalar {
			return false
		}
	case 0x1e, 0x1f, 0x5e, 0x5f: // FRINT32Z, FRINT64Z, FRINT32X, FRINT64X
		if scalar || half || t.isa&a64.IsaFRINTTS == 0 {
			return false
		}
	default:
		return false
	}
	k, eb, elems := fvecFormat(inst, q, half)
	if !half && !scalar && k.Dbl && q == 0 {
		return false
	}
	if scalar {
		elems = 1
	}
	n, d := a64.Rn(inst), a64.Rd(inst)
	t.half = half
	t.fbegin()
	zero := t.ftmp(k)
	t.fconst(k, 0)
	c.LocalSet(zero)
	t.lanes(eb, 0, elems, t.zeros, func(e int) {
		if half && (key == 0x2f || key == 0x6f) { // FABS, FNEG: of the bits
			t.elem(n, e, 16, false)
			if key == 0x2f {
				c.I64Const(0x7fff)
				c.Op(w.I64And)
			} else {
				c.I64Const(0x8000)
				c.Op(w.I64Xor)
			}
			return
		}
		x := t.felem(k, n, e)
		switch key {
		case 0x2c:
			t.fop(a64.FCmGT, k, x, zero, 0)
		case 0x6c:
			t.fop(a64.FCmGE, k, x, zero, 0)
		case 0x2d:
			t.fop(a64.FCmEQ, k, x, zero, 0)
		case 0x6d:
			t.fop(a64.FCmGE, k, zero, x, 0)
		case 0x2e:
			t.fop(a64.FCmGT, k, zero, x, 0)
		case 0x2f, 0x6f: // FABS, FNEG: of the bits
			t.fbits(k, x)
			sign := int64(math.MinInt64)
			if !k.Dbl {
				sign = 1 << 31
			}
			if key == 0x2f {
				c.I64Const(^sign)
				c.Op(w.I64And)
			} else {
				c.I64Const(sign)
				c.Op(w.I64Xor)
			}
		case 0x7f:
			r := t.ftmp(k)
			t.fsqrt(k, x, r)
			t.fbits(k, r)
		case 0x1e, 0x1f, 0x5e, 0x5f:
			mode := fmZ
			if key&0x40 != 0 {
				mode = fmN
			}
			t.fbits(k, t.frintN(k, x, mode, 32<<(key&1)))
		case 0x18, 0x19, 0x38, 0x39, 0x58, 0x59, 0x79: // FRINT*
			t.isNaN(k, x)
			t.bail()
			mode := map[uint32]int{0x18: fmN, 0x19: fmM, 0x38: fmP, 0x39: fmZ, 0x58: fmA, 0x59: fmN, 0x79: fmN}[key]
			xd := x
			if !k.Dbl {
				xd = t.ftmp(wDouble)
				c.LocalGet(x)
				c.Op(w.F64PromoteF32)
				c.LocalSet(xd)
			}
			rd := t.ftmp(wDouble)
			t.fround(xd, mode)
			c.LocalSet(rd)
			if key == 0x59 { // FRINTX: Inexact
				c.LocalGet(rd)
				c.LocalGet(xd)
				c.Op(w.F32Ne + w.F64CmpDelta)
				t.inexact()
			}
			r := rd
			if !k.Dbl {
				r = t.ftmp(k)
				c.LocalGet(rd)
				c.Op(w.F32DemoteF64)
				c.LocalSet(r)
			}
			t.fbits(k, r)
		case 0x1d, 0x5d: // SCVTF, UCVTF
			r := t.ftmp(k)
			if half { // exactly a double
				t.fromInt(k, func() { t.elem(n, e, 16, !u) }, 64, false, r)
				t.fbits(k, r)
				return
			}
			t.fromInt(k, func() {
				t.elem(n, e, eb, false)
				if eb == 32 {
					c.Op(w.I32WrapI64)
				}
			}, int(eb), u, r)
			t.fbits(k, r)
		default: // FCVTNS and the others
			mode := fmZ
			switch key &^ 0x40 {
			case 0x1a:
				mode = fmN
			case 0x1b:
				mode = fmM
			case 0x1c:
				mode = fmA
			case 0x3a:
				mode = fmP
			}
			t.ftoInt(k, x, int(eb), u, mode)
		}
	})
	if scalar {
		t.vput(d, 1)
	} else {
		t.vput(d, q)
	}
	return true
}

// fixedVec translates SCVTF, UCVTF, FCVTZS and FCVTZU of fixed point of
// vectors and scalars (fixedVector's rules, but of half precision).
func (t *wtr) fixedVec(inst uint32, scalar bool, eb, fbits uint32) bool {
	c := &t.C
	q, u, op := inst>>30&1, inst>>29&1 != 0, inst>>11&31
	var k wfp
	switch eb {
	case 16:
		if t.isa&a64.IsaFP16 == 0 {
			return false
		}
		k = wDouble
		t.half = true
	case 32:
		k = wSingle
	case 64:
		if !scalar && q == 0 {
			return false
		}
		k = wDouble
	default:
		return false
	}
	elems := int(64 << q / eb)
	if scalar {
		elems = 1
	}
	n, d := a64.Rn(inst), a64.Rd(inst)
	t.fbegin()
	t.lanes(eb, 0, elems, t.zeros, func(e int) {
		if op == 0x1c { // SCVTF, UCVTF: the integer, then divided
			r := t.ftmp(k)
			if t.half {
				t.fromInt(k, func() { t.elem(n, e, 16, !u) }, 64, false, r)
			} else {
				t.fromInt(k, func() {
					t.elem(n, e, eb, false)
					if eb == 32 {
						c.Op(w.I32WrapI64)
					}
				}, int(eb), u, r)
			}
			c.LocalGet(r)
			t.fconst(k, math.Ldexp(1, -int(fbits)))
			c.Op(k.Op(w.F32Mul))
			c.LocalTee(r)
			c.Op(k.Op(w.F32Abs))
			if k.Dbl {
				c.F64Const(0x1p-1000)
			} else {
				c.F32Const(0x1p-120)
			}
			c.Op(k.Cmp(w.F32Lt))
			c.LocalGet(r)
			t.fconst(k, 0)
			c.Op(k.Cmp(w.F32Ne), w.I32And)
			t.bail()
			t.fbits(k, r)
			return
		}
		// FCVTZS, FCVTZU: multiplied, exactly, then the integer.
		x := t.felem(k, n, e)
		xd := t.ftmp(wDouble)
		c.LocalGet(x)
		if !k.Dbl {
			c.Op(w.F64PromoteF32)
		}
		c.F64Const(math.Ldexp(1, int(fbits)))
		c.Op(w.F32Mul + w.F64Delta)
		c.LocalSet(xd)
		t.ftoInt(wDouble, xd, int(eb), u, fmZ)
	})
	if scalar {
		t.vput(d, 1)
	} else {
		t.vput(d, q)
	}
	return true
}

// fpConvertVec translates FCVTN, FCVTXN and FCVTL between double and single
// precision (convertVector's rules, but of half precision).
func (t *wtr) fpConvertVec(inst uint32, scalar bool, key uint32) bool {
	c := &t.C
	q, sz := inst>>30&1, inst>>22&1
	n, d := a64.Rn(inst), a64.Rd(inst)
	if sz == 0 {
		return t.fpConvertHalf(inst, scalar, key)
	}
	switch key {
	case 0x16, 0x56: // FCVTN, FCVTXN: doubles to singles, to half q
		if scalar && key == 0x16 {
			return false
		}
		elems, at := 2, 2*int(q)
		start := t.zeros
		if scalar {
			elems, at = 1, 0
		} else if q == 1 {
			start = func() { t.vget(d) }
		}
		t.fbegin()
		t.lanes(32, at, elems, start, func(e int) {
			x := t.felem(wDouble, n, e)
			r := t.ftmp(wSingle)
			c.LocalGet(x)
			c.Op(w.F32DemoteF64)
			c.LocalSet(r)
			t.notFinite(wSingle, r)
			t.absLess(wDouble, x, 0x1p-126)
			c.LocalGet(x)
			c.F64Const(0)
			c.Op(w.F32Ne+w.F64CmpDelta, w.I32And, w.I32Or)
			t.bail()
			ex := t.TmpI32()
			c.LocalGet(r)
			c.Op(w.F64PromoteF32)
			c.LocalGet(x)
			c.Op(w.F32Ne + w.F64CmpDelta)
			c.LocalTee(ex)
			t.inexact()
			if key == 0x16 {
				t.fbits(wSingle, r)
				return
			}
			// Rounded to odd: an inexact even single moves toward x.
			c.LocalGet(r)
			c.Op(w.I32ReinterpretF32)
			c.I32Const(1)
			c.I32Const(-1)
			c.LocalGet(x)
			c.Op(w.F32Abs + w.F64Delta)
			c.LocalGet(r)
			c.Op(w.F64PromoteF32, w.F32Abs+w.F64Delta, w.F32Gt+w.F64CmpDelta)
			c.Select()
			c.LocalGet(ex)
			c.LocalGet(r)
			c.Op(w.I32ReinterpretF32)
			c.I32Const(1)
			c.Op(w.I32And, w.I32Eqz, w.I32And, w.I32Mul, w.I32Add, w.I64ExtendI32U)
		})
		t.vput(d, 1)
	case 0x17: // FCVTL: singles of half q to doubles, exactly
		if scalar {
			return false
		}
		t.fbegin()
		t.lanes(64, 0, 2, t.zeros, func(e int) {
			x := t.felem(wSingle, n, 2*int(q)+e)
			t.isNaN(wSingle, x)
			t.bail()
			c.LocalGet(x)
			c.Op(w.F64PromoteF32, w.I64ReinterpretF64)
		})
		t.vput(d, 1)
	default:
		return false
	}
	return true
}

// complexFP translates FCMLA, of vectors or by element, and FCADD: pairs of
// a real and an imaginary part (complexBF16's and byElementFP's rules).
func (t *wtr) complexFP(inst uint32, byElem bool) bool {
	c := &t.C
	q, size := inst>>30&1, inst>>22&3
	n, m, d := a64.Rn(inst), a64.Rm(inst), a64.Rd(inst)
	if t.isa&a64.IsaFCMA == 0 {
		return false
	}
	var k wfp
	var eb uint32
	index := -1
	switch {
	case size == 1 && t.isa&a64.IsaFP16 != 0:
		k, eb = wDouble, 16
		t.half = true
	case size == 2:
		k, eb = wSingle, 32
	case size == 3 && q == 1 && !byElem:
		k, eb = wDouble, 64
	default:
		return false
	}
	add, rot := false, inst>>11&3
	if byElem {
		h, l := inst>>11&1, inst>>21&1
		switch eb {
		case 16:
			if h == 1 && q == 0 {
				return false
			}
			index = int(h<<1 | l)
		default:
			if l != 0 || q == 0 {
				return false
			}
			index = int(h)
		}
		rot = inst >> 13 & 3
	} else if inst>>11&13 == 12 {
		add, rot = true, inst>>12&1
	}
	elems := int(64 << q / eb)
	t.fbegin()
	// The pairs of Vm: of the element, or the one with each pair of Vn.
	t.lanes(eb, 0, elems, t.zeros, func(e int) {
		p := e &^ 1
		j := p
		if index >= 0 {
			j = 2 * index
		}
		neg := func(l uint32) uint32 { return t.fnegated(k, l) }
		r := t.ftmp(k)
		if add {
			// FCADD: n0 - m1, n1 + m0 by 90 degrees; n0 + m1, n1 - m0 by 270.
			x := t.felem(k, n, e)
			var y uint32
			if e == p {
				y = t.felem(k, m, p+1)
				if rot == 0 {
					y = neg(y)
				}
			} else {
				y = t.felem(k, m, p)
				if rot == 1 {
					y = neg(y)
				}
			}
			t.fadd(k, x, y, r)
			t.fbits(k, r)
			return
		}
		// FCMLA: d + n*m of fcmla's elements, by rot.
		acc := t.felem(k, d, e)
		var x, y uint32
		switch rot {
		case 0:
			x = t.felem(k, n, p)
			y = t.felem(k, m, j+e-p)
		case 1:
			x = t.felem(k, n, p+1)
			if e == p {
				y = neg(t.felem(k, m, j+1))
			} else {
				y = t.felem(k, m, j)
			}
		case 2:
			x = t.felem(k, n, p)
			y = neg(t.felem(k, m, j+e-p))
		default:
			x = t.felem(k, n, p+1)
			if e == p {
				y = t.felem(k, m, j+1)
			} else {
				y = neg(t.felem(k, m, j))
			}
		}
		t.ffma(k, acc, x, y, r)
		t.fbits(k, r)
	})
	_ = c
	t.vput(d, q)
	return true
}
