package a64

import (
	"math"

	w "github.com/adrianliechti/roomette/internal/wasmgen"
)

// Fused multiply-add, and the floating point of AdvSIMD, for the
// translator to WebAssembly: element by element, with the arithmetic of
// wasm_fp.go and its Inexact. What would raise another exception goes to
// the interpreter, before the instruction writes anything; FPSR may have
// had Inexact added for elements before, which the instruction raises
// too.

// twoSum leaves a + b in s and its error in e, exactly: Knuth's TwoSum.
func (t *wtr) twoSum(k wfp, a, b uint32) (s, e uint32) {
	c := &t.c
	s, e = t.ftmp(k), t.ftmp(k)
	bb := t.ftmp(k)
	add, sub := k.op(w.F32Add), k.op(w.F32Sub)
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(add)
	c.LocalTee(s)
	c.LocalGet(a)
	c.Op(sub)
	c.LocalSet(bb)
	c.LocalGet(a)
	c.LocalGet(s)
	c.LocalGet(bb)
	c.Op(sub, sub)
	c.LocalGet(b)
	c.LocalGet(bb)
	c.Op(sub, add)
	c.LocalSet(e)
	return s, e
}

// roundOdd pushes the double in s rounded to odd with the error e that
// rounding it to nearest had: s itself if e is zero or s is odd, else the
// next double toward s + e.
func (t *wtr) roundOdd(s, e uint32) {
	c := &t.c
	c.LocalGet(s)
	c.Op(w.I64ReinterpretF64)
	// +1 if e has the sign of s, -1 if not, where it is to be moved.
	c.I64Const(1)
	c.I64Const(-1)
	c.LocalGet(s)
	c.Op(w.I64ReinterpretF64)
	c.LocalGet(e)
	c.Op(w.I64ReinterpretF64, w.I64Xor)
	c.I64Const(0)
	c.Op(w.I64GeS)
	c.Select()
	c.LocalGet(e)
	c.F64Const(0)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalGet(s)
	c.Op(w.I64ReinterpretF64)
	c.Op(w.I32WrapI64)
	c.I32Const(1)
	c.Op(w.I32And, w.I32Eqz, w.I32And, w.I64ExtendI32U, w.I64Mul, w.I64Add, w.F64ReinterpretI64)
}

// ffma leaves c0 + a*b in r, rounded once: for doubles, Dekker's product
// ph + pl, ph + c0 = sh + sl and sl + pl = vh + vl, both TwoSum, and then
// RN(sh + RO(vh + vl)), which Boldo and Melquiond prove the fused sum;
// it is exact if vl and the error of the last sum are zero. For singles,
// the product is exact as a double, and the sum rounded to odd as a double
// rounds to nearest as a single as the sum would.
func (t *wtr) ffma(k wfp, c0, a, b, r uint32) {
	c := &t.c
	D := wDouble
	if !k.dbl {
		a64, b64, c64 := t.ftmp(D), t.ftmp(D), t.ftmp(D)
		for i, l := range [3]uint32{a, b, c0} {
			c.LocalGet(l)
			c.Op(w.F64PromoteF32)
			c.LocalSet([3]uint32{a64, b64, c64}[i])
		}
		t.notFinite(k, a)
		t.notFinite(k, b)
		t.notFinite(k, c0)
		c.Op(w.I32Or, w.I32Or)
		t.bail()
		p := t.ftmp(D)
		c.LocalGet(a64)
		c.LocalGet(b64)
		c.Op(w.F32Mul + w.F64Delta)
		c.LocalSet(p)
		s, e := t.twoSum(D, p, c64)
		so := t.ftmp(D)
		t.roundOdd(s, e)
		c.LocalTee(so)
		c.Op(w.F32DemoteF64)
		c.LocalSet(r)
		t.notFinite(k, r)
		t.absLess(D, so, 0x1p-126)
		c.LocalGet(so)
		c.F64Const(0)
		c.Op(w.F32Ne+w.F64CmpDelta, w.I32And, w.I32Or)
		t.bail()
		c.LocalGet(e)
		c.F64Const(0)
		c.Op(w.F32Ne + w.F64CmpDelta)
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		c.LocalGet(so)
		c.Op(w.F32Ne+w.F64CmpDelta, w.I32Or)
		t.inexact()
		return
	}
	ne, eq := byte(w.F32Ne+w.F64CmpDelta), byte(w.F32Eq+w.F64CmpDelta)
	// zp: a factor is zero, and so the product, exactly; one that
	// underflows to zero is not.
	ph, zp := t.ftmp(D), t.itmp()
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(w.F32Mul + w.F64Delta)
	c.LocalSet(ph)
	c.LocalGet(a)
	c.F64Const(0)
	c.Op(eq)
	c.LocalGet(b)
	c.F64Const(0)
	c.Op(eq, w.I32Or)
	c.LocalSet(zp)
	// Within Dekker's bounds and far from overflow and underflow.
	t.absLess(D, a, dekkerBig)
	t.absLess(D, b, dekkerBig)
	t.absLess(D, c0, 0x1p1000)
	c.Op(w.I32And, w.I32And, w.I32Eqz)
	t.absLess(D, ph, dekkerTiny)
	t.absLess(D, ph, 0x1p1000)
	c.Op(w.I32Eqz, w.I32Or)
	c.LocalGet(zp)
	c.Op(w.I32Eqz, w.I32And, w.I32Or)
	t.absLess(D, c0, 0x1p-900)
	c.LocalGet(c0)
	c.F64Const(0)
	c.Op(ne, w.I32And, w.I32Or)
	t.bail()
	pl := t.ftmp(D)
	t.twoProduct(a, b, ph, pl)
	sh, sl := t.twoSum(D, ph, c0)
	vh, vl := t.twoSum(D, sl, pl)
	v := t.ftmp(D)
	t.roundOdd(vh, vl)
	c.LocalSet(v)
	z, e2 := t.twoSum(D, sh, v)
	// A product of zero: the sum, which is exact.
	c.LocalGet(ph)
	c.LocalGet(c0)
	c.Op(w.F32Add + w.F64Delta)
	c.LocalGet(z)
	c.LocalGet(zp)
	c.Select()
	c.LocalSet(r)
	t.notFinite(D, r)
	t.absLess(D, r, 0x1p-900)
	c.LocalGet(r)
	c.F64Const(0)
	c.Op(ne, w.I32And, w.I32Or)
	t.bail()
	c.LocalGet(vl)
	c.F64Const(0)
	c.Op(ne)
	c.LocalGet(e2)
	c.F64Const(0)
	c.Op(ne, w.I32Or)
	c.LocalGet(zp)
	c.Op(w.I32Eqz, w.I32And)
	t.inexact()
}

// fp3 translates FMADD, FMSUB, FNMADD and FNMSUB.
func (t *wtr) fp3(inst uint32) bool {
	c := &t.c
	k, ok := fkind(inst)
	if !ok || inst>>31 != 0 {
		return false
	}
	o1, o0 := inst>>21&1, inst>>15&1
	t.fbegin()
	x, y, a := t.fload(k, rn(inst)), t.fload(k, rm(inst)), t.fload(k, ra(inst))
	neg := func(l uint32) {
		c.LocalGet(l)
		c.Op(k.op(w.F32Neg))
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
	t.fput(k, rd(inst), r)
	return true
}

// felem loads element e of format k of Vn into a new local.
func (t *wtr) felem(k wfp, n uint32, e int) uint32 {
	c := &t.c
	l := t.ftmp(k)
	c.LocalGet(lRegs)
	if k.dbl {
		c.Mem(w.F64Load, 0, 0, vOff(n)+8*uint32(e))
	} else {
		c.Mem(w.F32Load, 0, 0, vOff(n)+4*uint32(e))
	}
	c.LocalSet(l)
	return l
}

// fbits pushes the bits of local l of format k as an i64.
func (t *wtr) fbits(k wfp, l uint32) {
	t.c.LocalGet(l)
	if k.dbl {
		t.c.Op(w.I64ReinterpretF64)
	} else {
		t.c.Op(w.I32ReinterpretF32, w.I64ExtendI32U)
	}
}

// fnegated is a new local of -x.
func (t *wtr) fnegated(k wfp, x uint32) uint32 {
	l := t.ftmp(k)
	t.c.LocalGet(x)
	t.c.Op(k.op(w.F32Neg))
	t.c.LocalSet(l)
	return l
}

// fop pushes the bits of op (binary's, or -2 FMLA, -3 FMLS) of x and y,
// locals of format k, acc the accumulator of FMLA and FMLS.
func (t *wtr) fop(op int, k wfp, x, y, acc uint32) {
	c := &t.c
	r := t.ftmp(k)
	nan := func() {
		t.isNaN(k, x)
		t.isNaN(k, y)
		c.Op(w.I32Or)
		t.bail()
	}
	switch op {
	case fAdd:
		t.fadd(k, x, y, r)
	case fSub, fAbd:
		t.fadd(k, x, t.fnegated(k, y), r)
		if op == fAbd {
			c.LocalGet(r)
			c.Op(k.op(w.F32Abs))
			c.LocalSet(r)
		}
	case fMul, fMulX:
		t.fmul(k, x, y, r)
	case fDiv:
		t.fdiv(k, x, y, r)
	case fMax, fMin, fMaxNM, fMinNM:
		nan()
		c.LocalGet(x)
		c.LocalGet(y)
		if op == fMax || op == fMaxNM {
			c.Op(k.op(w.F32Max))
		} else {
			c.Op(k.op(w.F32Min))
		}
		c.LocalSet(r)
	case fRecps, fRsqrts: // 2 - x*y, (3 - x*y)/2, rounded once
		v := 2.0
		if op == fRsqrts {
			v = 3
		}
		cst := t.ftmp(k)
		t.fconst(k, v)
		c.LocalSet(cst)
		t.ffma(k, cst, t.fnegated(k, x), y, r)
		if op == fRsqrts {
			// Halving is exact but for what is tiny.
			t.absLess(k, r, 0x1p-120)
			c.LocalGet(r)
			t.fconst(k, 0)
			c.Op(k.cmp(w.F32Ne), w.I32And)
			t.bail()
			c.LocalGet(r)
			t.fconst(k, 0.5)
			c.Op(k.op(w.F32Mul))
			c.LocalSet(r)
		}
	case fCmEQ, fCmGE, fCmGT, fAcGE, fAcGT:
		nan()
		get := func(l uint32) {
			c.LocalGet(l)
			if op >= fAcGE {
				c.Op(k.op(w.F32Abs))
			}
		}
		get(x)
		get(y)
		switch op {
		case fCmEQ:
			c.Op(k.cmp(w.F32Eq))
		case fCmGE, fAcGE:
			c.Op(k.cmp(w.F32Ge))
		default:
			c.Op(k.cmp(w.F32Gt))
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
func fvecFormat(inst uint32, q uint32) (k wfp, eb uint32, elems int) {
	k = wfp{inst>>22&1 != 0}
	eb = 32
	if k.dbl {
		eb = 64
	}
	return k, eb, int(64 << q / eb)
}

// fpSame translates the floating-point three same instructions, of vectors
// and scalars, but FMLAL and its kin (threeSameFP's rules).
func (t *wtr) fpSame(inst uint32, scalar bool) bool {
	q, key := inst>>30&1, inst>>29&1<<4|inst>>23&1<<3|inst>>11&7
	if inst>>11&31 < 0x18 {
		return false
	}
	op := threeSameOps[key]
	pairwise := key == 0x10 || key == 0x12 || key == 0x16 || key == 0x18 || key == 0x1e
	switch {
	case op == -1, op == -4:
		return false
	case scalar:
		switch key {
		case 0x03, 0x04, 0x07, 0x0f, 0x14, 0x15, 0x1a, 0x1c, 0x1d:
		default:
			return false
		}
	}
	k, eb, elems := fvecFormat(inst, q)
	if !scalar && k.dbl && q == 0 {
		return false
	}
	if scalar {
		elems = 1
	}
	n, m, d := rn(inst), rm(inst), rd(inst)
	t.fbegin()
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
	default:
		return false
	}
	var k wfp
	var index int
	switch size {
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
	eb := uint32(32)
	if k.dbl {
		eb = 64
	}
	elems := int(64 << q / eb)
	if scalar {
		elems = 1
	}
	n, m, d := rn(inst), rm(inst), rd(inst)
	ops := map[uint32]int{0x01: -2, 0x05: -3, 0x09: fMul, 0x19: fMulX}
	t.fbegin()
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
	return true
}

// fpPairScalar translates FADDP, FMAXP, FMINP, FMAXNMP and FMINNMP of a
// scalar: of the two elements of Vn (pairwiseFP's rules).
func (t *wtr) fpPairScalar(inst uint32) bool {
	u, a, op := inst>>29&1, inst>>23&1, inst>>12&31
	if u == 0 {
		return false // half precision
	}
	var kind int
	switch {
	case op == 0x0c:
		kind = fMaxNM + int(a)
	case op == 0x0d && a == 0:
		kind = fAdd
	case op == 0x0f:
		kind = fMax + int(a)
	default:
		return false
	}
	k := wfp{inst>>22&1 != 0}
	eb := uint32(32)
	if k.dbl {
		eb = 64
	}
	n := rn(inst)
	t.fbegin()
	t.lanes(eb, 0, 1, t.zeros, func(int) { t.fop(kind, k, t.felem(k, n, 0), t.felem(k, n, 1), 0) })
	t.vput(rd(inst), 1)
	return true
}

// fpReduce translates FMAXV, FMINV, FMAXNMV and FMINNMV of singles
// (reduceFP's rules, but of half precision).
func (t *wtr) fpReduce(inst uint32) bool {
	q, u, a, op := inst>>30&1, inst>>29&1, inst>>23&1, inst>>12&31
	if u == 0 || inst>>22&1 != 0 || q == 0 || op != 0x0c && op != 0x0f {
		return false
	}
	kind := fMaxNM + int(a)
	if op == 0x0f {
		kind = fMax + int(a)
	}
	n := rn(inst)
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
			t.c.Op(w.I32WrapI64, w.F32ReinterpretI32)
			t.c.LocalSet(r)
			return r
		}
		t.fop(kind, k, pair(v[0], v[1]), pair(v[2], v[3]), 0)
	})
	t.vput(rd(inst), 1)
	return true
}

// Rounding modes of the conversions and FRINT*, as fpModes has them, with
// away from zero.
const (
	fmN = iota
	fmP
	fmM
	fmZ
	fmA
)

// fround pushes x, a double, rounded to an integral value in mode.
func (t *wtr) fround(x uint32, mode int) {
	c := &t.c
	if mode != fmA {
		c.LocalGet(x)
		c.Op([4]byte{w.F32Nearest, w.F32Ceil, w.F32Floor, w.F32Trunc}[mode] + w.F64Delta)
		return
	}
	// trunc(x), and one away from zero if what it cut is a half or more:
	// x - trunc(x) is exact.
	tr := t.ftmp(wDouble)
	c.LocalGet(x)
	c.Op(w.F32Trunc + w.F64Delta)
	c.LocalTee(tr)
	c.F64Const(1)
	c.LocalGet(x)
	c.Op(w.F32Copysign+w.F64Delta, w.F32Add+w.F64Delta)
	c.LocalGet(tr) // which keeps the sign of a zero
	c.LocalGet(x)
	c.LocalGet(tr)
	c.Op(w.F32Sub+w.F64Delta, w.F32Abs+w.F64Delta)
	c.F64Const(0.5)
	c.Op(w.F32Ge + w.F64CmpDelta)
	c.Select()
}

// ftoInt pushes x, of format k, converted to an integer of bits bits,
// unsigned or not, rounded in mode: the interpreter's toFixed, of what is
// in range; what is not, or a NaN, is the interpreter's.
func (t *wtr) ftoInt(k wfp, x uint32, bits int, unsigned bool, mode int) {
	c := &t.c
	if !k.dbl {
		xd := t.ftmp(wDouble)
		c.LocalGet(x)
		c.Op(w.F64PromoteF32)
		c.LocalSet(xd)
		x = xd
	}
	r := t.ftmp(wDouble)
	t.fround(x, mode)
	c.LocalSet(r)
	lo, hi := -math.Ldexp(1, bits-1), math.Ldexp(1, bits-1)
	if unsigned {
		lo, hi = 0, math.Ldexp(1, bits)
	}
	c.LocalGet(r)
	c.F64Const(lo)
	c.Op(w.F32Ge + w.F64CmpDelta)
	c.LocalGet(r)
	c.F64Const(hi)
	c.Op(w.F32Lt+w.F64CmpDelta, w.I32And, w.I32Eqz)
	t.bail()
	c.LocalGet(r)
	c.LocalGet(x)
	c.Op(w.F32Ne + w.F64CmpDelta)
	t.inexact()
	c.LocalGet(r)
	u := uint32(0)
	if unsigned {
		u = 1
	}
	c.TruncSat(w.I64TruncSatF32S + 2 + u)
	if bits == 32 {
		c.Op(w.I32WrapI64, w.I64ExtendI32U)
	}
}

// fromInt leaves in r, of format k, the integer of bits bits that push
// pushes (an i64, or an i32 if bits is 32), unsigned or not, rounded to
// nearest; and raises Inexact if it is not exact.
func (t *wtr) fromInt(k wfp, push func(), bits int, unsigned bool, r uint32) {
	c := &t.c
	u := byte(0)
	if unsigned {
		u = 1
	}
	convert := func(to wfp) {
		switch {
		case to.dbl && bits == 32:
			c.Op(w.F64ConvertI32S + u)
		case to.dbl:
			c.Op(w.F64ConvertI64S + u)
		case bits == 32:
			c.Op(w.F32ConvertI32S + u)
		default:
			c.Op(w.F32ConvertI64S + u)
		}
	}
	push()
	convert(k)
	c.LocalSet(r)
	switch {
	case k.dbl && bits == 32: // exact
	case bits == 32:
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		push()
		convert(wDouble)
		c.Op(w.F32Ne + w.F64CmpDelta)
		t.inexact()
	default:
		c.LocalGet(r)
		if k.dbl {
			c.TruncSat(w.I64TruncSatF32S + 2 + uint32(u))
		} else {
			c.TruncSat(w.I64TruncSatF32S + uint32(u))
		}
		push()
		c.Op(w.I64Ne)
		c.LocalGet(r)
		t.fconst(k, math.Ldexp(1, 63+int(u)))
		c.Op(k.cmp(w.F32Ge), w.I32Or)
		t.inexact()
	}
}

// fpMisc translates the floating-point two-register instructions, of
// vectors and scalars, but the estimates, FRECPX, FRINT32 and FRINT64 and
// the conversions between precisions (twoMiscFP's rules).
func (t *wtr) fpMisc(inst uint32, scalar bool) bool {
	c := &t.c
	q, u, op := inst>>30&1, inst>>29&1 != 0, inst>>12&31
	key := inst>>29&1<<6 | inst>>23&1<<5 | op
	if !(op >= 0x0c && op < 0x12 || op >= 0x15) {
		return false
	}
	if key == 0x16 || key == 0x56 || key == 0x17 {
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
	default:
		return false
	}
	k, eb, elems := fvecFormat(inst, q)
	if !scalar && k.dbl && q == 0 {
		return false
	}
	if scalar {
		elems = 1
	}
	n, d := rn(inst), rd(inst)
	t.fbegin()
	zero := t.ftmp(k)
	t.fconst(k, 0)
	c.LocalSet(zero)
	t.lanes(eb, 0, elems, t.zeros, func(e int) {
		x := t.felem(k, n, e)
		switch key {
		case 0x2c:
			t.fop(fCmGT, k, x, zero, 0)
		case 0x6c:
			t.fop(fCmGE, k, x, zero, 0)
		case 0x2d:
			t.fop(fCmEQ, k, x, zero, 0)
		case 0x6d:
			t.fop(fCmGE, k, zero, x, 0)
		case 0x2e:
			t.fop(fCmGT, k, zero, x, 0)
		case 0x2f, 0x6f: // FABS, FNEG: of the bits
			t.fbits(k, x)
			sign := int64(math.MinInt64)
			if !k.dbl {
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
		case 0x18, 0x19, 0x38, 0x39, 0x58, 0x59, 0x79: // FRINT*
			t.isNaN(k, x)
			t.bail()
			mode := map[uint32]int{0x18: fmN, 0x19: fmM, 0x38: fmP, 0x39: fmZ, 0x58: fmA, 0x59: fmN, 0x79: fmN}[key]
			xd := x
			if !k.dbl {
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
			if !k.dbl {
				r = t.ftmp(k)
				c.LocalGet(rd)
				c.Op(w.F32DemoteF64)
				c.LocalSet(r)
			}
			t.fbits(k, r)
		case 0x1d, 0x5d: // SCVTF, UCVTF
			r := t.ftmp(k)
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
	c := &t.c
	q, u, op := inst>>30&1, inst>>29&1 != 0, inst>>11&31
	var k wfp
	switch eb {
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
	n, d := rn(inst), rd(inst)
	t.fbegin()
	t.lanes(eb, 0, elems, t.zeros, func(e int) {
		if op == 0x1c { // SCVTF, UCVTF: the integer, then divided
			r := t.ftmp(k)
			t.fromInt(k, func() {
				t.elem(n, e, eb, false)
				if eb == 32 {
					c.Op(w.I32WrapI64)
				}
			}, int(eb), u, r)
			c.LocalGet(r)
			t.fconst(k, math.Ldexp(1, -int(fbits)))
			c.Op(k.op(w.F32Mul))
			c.LocalTee(r)
			c.Op(k.op(w.F32Abs))
			if k.dbl {
				c.F64Const(0x1p-1000)
			} else {
				c.F32Const(0x1p-120)
			}
			c.Op(k.cmp(w.F32Lt))
			c.LocalGet(r)
			t.fconst(k, 0)
			c.Op(k.cmp(w.F32Ne), w.I32And)
			t.bail()
			t.fbits(k, r)
			return
		}
		// FCVTZS, FCVTZU: multiplied, exactly, then the integer.
		x := t.felem(k, n, e)
		xd := t.ftmp(wDouble)
		c.LocalGet(x)
		if !k.dbl {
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
	c := &t.c
	q, sz := inst>>30&1, inst>>22&1
	n, d := rn(inst), rd(inst)
	if sz == 0 {
		return false // of half precision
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
			ex := t.itmp()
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
