package a64

import (
	"math"

	w "github.com/adrianliechti/roomette/internal/wasmgen"
)

// Scalar floating point of single and double precision, for the translator
// to WebAssembly. WebAssembly's arithmetic is IEEE 754's, rounded to
// nearest, and so is AArch64's with FPCR as Linux leaves it; but FPSR
// collects the exceptions that operations raise, and WebAssembly tells none.
// So the translation works out the one that ordinary operations raise,
// Inexact: an addition with Knuth's TwoSum, a product with Dekker's
// (Veltkamp's splitting), and a quotient or a square root by multiplying
// back. Whatever might raise another (a NaN, an infinity, a result that
// overflows or is tiny) goes to the interpreter, as does all of it when
// FPCR is not the default.

// fpcrPlain are the bits of FPCR that must be clear for the translation:
// the rounding mode, flushing to zero, the default NaN, FEAT_AFP's.
const fpcrPlain = fpcrRMode | fpcrFZ | fpcrDN | fpcrFIZ | fpcrAH | fpcrNEP

const (
	fpsrIOC = 1 << 0
	fpsrIXC = 1 << 4
)

// wfp is a format of scalar floating point: single or double.
type wfp struct{ dbl bool }

var (
	wSingle = wfp{false}
	wDouble = wfp{true}
)

func (k wfp) ty() byte {
	if k.dbl {
		return w.F64
	}
	return w.F32
}

// op is the operation of the format whose f32 one is op.
func (k wfp) op(op byte) byte {
	if k.dbl {
		return op + w.F64Delta
	}
	return op
}

// cmp is the comparison of the format whose f32 one is op.
func (k wfp) cmp(op byte) byte {
	if k.dbl {
		return op + w.F64CmpDelta
	}
	return op
}

// fkind is the format of the type field of scalar floating point (bits
// 23:22): single or double.
func fkind(inst uint32) (wfp, bool) {
	switch inst >> 22 & 3 {
	case 0:
		return wSingle, true
	case 1:
		return wDouble, true
	}
	return wfp{}, false
}

// ftmp is a scratch local of format k, another each time in one
// instruction.
func (t *wtr) ftmp(k wfp) uint32 {
	j := 0
	if k.dbl {
		j = 1
	}
	if t.fln[j] == len(t.fl[j]) {
		t.fl[j] = append(t.fl[j], t.local(k.ty()))
	}
	t.fln[j]++
	return t.fl[j][t.fln[j]-1]
}

// fbegin starts an instruction of floating point: it leaves the block for
// the interpreter unless FPCR is the default.
func (t *wtr) fbegin() {
	c := &t.c
	t.iln, t.fln = 0, [2]int{}
	c.LocalGet(lRegs)
	c.Mem(w.I32Load, 0, 2, regFPCR)
	c.I32Const(fpcrPlain)
	c.Op(w.I32And)
	t.bail()
}

// bail pops an i32 and leaves the block for the interpreter to run the
// instruction if it is not zero.
func (t *wtr) bail() {
	t.c.If(w.Void)
	t.exitAt(t.i, wbHost)
	t.c.End()
}

// raise pops an i32 of exception bits and adds them to FPSR.
func (t *wtr) raise() {
	c := &t.c
	x := t.itmp()
	c.LocalSet(x)
	c.LocalGet(lRegs)
	c.LocalGet(lRegs)
	c.Mem(w.I32Load, 0, 2, regFPSR)
	c.LocalGet(x)
	c.Op(w.I32Or)
	c.Mem(w.I32Store, 0, 2, regFPSR)
}

// inexact pops an i32 that is 0 or 1 and raises Inexact if it is 1.
func (t *wtr) inexact() {
	t.c.I32Const(4)
	t.c.Op(w.I32Shl)
	t.raise()
}

// fload loads the scalar of format k in Vn into a new local.
func (t *wtr) fload(k wfp, n uint32) uint32 {
	c := &t.c
	c.LocalGet(lRegs)
	if k.dbl {
		c.Mem(w.F64Load, 0, 3, vOff(n))
	} else {
		c.Mem(w.F32Load, 0, 2, vOff(n))
	}
	l := t.ftmp(k)
	c.LocalSet(l)
	return l
}

// fput writes local l of format k to Vd, with zeros above it.
func (t *wtr) fput(k wfp, d, l uint32) {
	c := &t.c
	t.putV(d, 0, func() {
		c.LocalGet(l)
		if k.dbl {
			c.Op(w.I64ReinterpretF64)
		} else {
			c.Op(w.I32ReinterpretF32, w.I64ExtendI32U)
		}
	}, nil)
}

func (t *wtr) fconst(k wfp, v float64) {
	if k.dbl {
		t.c.F64Const(v)
	} else {
		t.c.F32Const(float32(v))
	}
}

// absLess pushes whether |l| < v, false for a NaN.
func (t *wtr) absLess(k wfp, l uint32, v float64) {
	t.c.LocalGet(l)
	t.c.Op(k.op(w.F32Abs))
	t.fconst(k, v)
	t.c.Op(k.cmp(w.F32Lt))
}

// notFinite pushes whether l is an infinity or a NaN.
func (t *wtr) notFinite(k wfp, l uint32) {
	t.absLess(k, l, math.Inf(1))
	t.c.Op(w.I32Eqz)
}

// isNaN pushes whether l is a NaN.
func (t *wtr) isNaN(k wfp, l uint32) {
	t.c.LocalGet(l)
	t.c.LocalGet(l)
	t.c.Op(k.cmp(w.F32Ne))
}

// Bounds of the doubles for which Dekker's product is exact: none of its
// parts overflows or loses bits below the smallest normal number.
const (
	dekkerBig  = 0x1p995
	dekkerTiny = 0x1p-960
)

// twoProduct leaves in e the error of the product p of the doubles in a
// and b, p = a*b rounded: a*b = p + e exactly, if a, b and p are within
// Dekker's bounds.
func (t *wtr) twoProduct(a, b, p, e uint32) {
	c := &t.c
	split := func(x uint32) (hi, lo uint32) {
		m := t.ftmp(wDouble)
		hi, lo = t.ftmp(wDouble), t.ftmp(wDouble)
		c.F64Const(0x1p27 + 1)
		c.LocalGet(x)
		c.Op(w.F32Mul + w.F64Delta)
		c.LocalTee(m)
		c.LocalGet(m)
		c.LocalGet(x)
		c.Op(w.F32Sub+w.F64Delta, w.F32Sub+w.F64Delta)
		c.LocalTee(hi)
		c.LocalGet(x)
		c.Op(w.F32Sub + w.F64Delta)
		c.F64Const(-1)
		c.Op(w.F32Mul + w.F64Delta)
		c.LocalSet(lo)
		return hi, lo
	}
	ah, al := split(a)
	bh, bl := ah, al
	if b != a {
		bh, bl = split(b)
	}
	mul, add, sub := byte(w.F32Mul+w.F64Delta), byte(w.F32Add+w.F64Delta), byte(w.F32Sub+w.F64Delta)
	c.LocalGet(ah)
	c.LocalGet(bh)
	c.Op(mul)
	c.LocalGet(p)
	c.Op(sub)
	c.LocalGet(ah)
	c.LocalGet(bl)
	c.Op(mul, add)
	c.LocalGet(al)
	c.LocalGet(bh)
	c.Op(mul, add)
	c.LocalGet(al)
	c.LocalGet(bl)
	c.Op(mul, add)
	c.LocalSet(e)
}

// fpScalar translates the scalar floating point that it takes, as scalarFP
// decodes it.
func (t *wtr) fpScalar(inst uint32) bool {
	switch {
	case inst>>29&1 != 0:
		return false
	case inst>>24&1 != 0:
		return t.fp3(inst)
	case inst>>21&1 == 0:
		return t.fpFixed(inst)
	}
	switch inst >> 10 & 3 {
	case 1:
		return t.fccmp(inst)
	case 2:
		return t.fp2(inst)
	case 3:
		return t.fcsel(inst)
	}
	switch {
	case inst>>10&63 == 0:
		return t.fpInt(inst)
	case inst>>10&31 == 16:
		return t.fp1(inst)
	case inst>>10&15 == 8:
		return t.fcmp(inst)
	case inst>>10&7 == 4:
		return t.fimm(inst)
	}
	return false
}

// fp2 translates FMUL, FDIV, FADD, FSUB, FMAX, FMIN, FMAXNM, FMINNM and
// FNMUL.
func (t *wtr) fp2(inst uint32) bool {
	c := &t.c
	k, ok := fkind(inst)
	op := inst >> 12 & 15
	if !ok || inst>>31 != 0 || op > 8 {
		return false
	}
	t.fbegin()
	a, b := t.fload(k, rn(inst)), t.fload(k, rm(inst))
	r := t.ftmp(k)
	switch op {
	case 0, 8: // FMUL, FNMUL
		t.fmul(k, a, b, r)
		if op == 8 {
			c.LocalGet(r)
			c.Op(k.op(w.F32Neg))
			c.LocalSet(r)
		}
	case 1:
		t.fdiv(k, a, b, r)
	case 2, 3: // FADD, FSUB
		if op == 3 {
			c.LocalGet(b)
			c.Op(k.op(w.F32Neg))
			c.LocalSet(b)
		}
		t.fadd(k, a, b, r)
	default: // FMAX, FMIN, FMAXNM, FMINNM: of numbers, as WebAssembly's
		t.isNaN(k, a)
		t.isNaN(k, b)
		c.Op(w.I32Or)
		t.bail()
		c.LocalGet(a)
		c.LocalGet(b)
		c.Op(k.op([2]byte{w.F32Max, w.F32Min}[op&1]))
		c.LocalSet(r)
	}
	t.fput(k, rd(inst), r)
	return true
}

// fadd leaves a + b in r.
func (t *wtr) fadd(k wfp, a, b, r uint32) {
	c := &t.c
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(k.op(w.F32Add))
	c.LocalSet(r)
	// TwoSum: e = (a - (r - bb)) + (b - bb), bb = r - a.
	bb, e := t.ftmp(k), t.ftmp(k)
	sub := k.op(w.F32Sub)
	c.LocalGet(r)
	c.LocalGet(a)
	c.Op(sub)
	c.LocalSet(bb)
	c.LocalGet(a)
	c.LocalGet(r)
	c.LocalGet(bb)
	c.Op(sub, sub)
	c.LocalGet(b)
	c.LocalGet(bb)
	c.Op(sub, k.op(w.F32Add))
	c.LocalSet(e)
	t.notFinite(k, r)
	t.notFinite(k, e)
	c.Op(w.I32Or)
	t.bail()
	c.LocalGet(e)
	t.fconst(k, 0)
	c.Op(k.cmp(w.F32Ne))
	t.inexact()
}

// fmul leaves a * b in r.
func (t *wtr) fmul(k wfp, a, b, r uint32) {
	c := &t.c
	if !k.dbl {
		// The product of singles is exact as a double.
		p := t.ftmp(wDouble)
		c.LocalGet(a)
		c.Op(w.F64PromoteF32)
		c.LocalGet(b)
		c.Op(w.F64PromoteF32, w.F32Mul+w.F64Delta)
		c.LocalTee(p)
		c.Op(w.F32DemoteF64)
		c.LocalSet(r)
		t.notFinite(k, r)
		t.absLess(wDouble, p, 0x1p-126)
		c.LocalGet(p)
		c.F64Const(0)
		c.Op(w.F32Ne+w.F64CmpDelta, w.I32And, w.I32Or)
		t.bail()
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		c.LocalGet(p)
		c.Op(w.F32Ne + w.F64CmpDelta)
		t.inexact()
		return
	}
	z := t.itmp()
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(w.F32Mul + w.F64Delta)
	c.LocalSet(r)
	// z: a factor is zero, and so is the product, exactly.
	c.LocalGet(a)
	c.F64Const(0)
	c.Op(w.F32Eq + w.F64CmpDelta)
	c.LocalGet(b)
	c.F64Const(0)
	c.Op(w.F32Eq+w.F64CmpDelta, w.I32Or)
	c.LocalSet(z)
	t.notFinite(k, r)
	t.absLess(k, r, dekkerTiny)
	t.absLess(k, a, dekkerBig)
	t.absLess(k, b, dekkerBig)
	c.Op(w.I32And, w.I32Eqz, w.I32Or)
	c.LocalGet(z)
	c.Op(w.I32Eqz, w.I32And, w.I32Or)
	t.bail()
	e := t.ftmp(k)
	t.twoProduct(a, b, r, e)
	c.LocalGet(e)
	c.F64Const(0)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalGet(z)
	c.Op(w.I32Eqz, w.I32And)
	t.inexact()
}

// fdiv leaves a / b in r.
func (t *wtr) fdiv(k wfp, a, b, r uint32) {
	c := &t.c
	nz := t.itmp()
	if !k.dbl {
		// Rounded twice, to double and to single, the quotient is rounded
		// right; and the product of two singles is exact as a double.
		c.LocalGet(a)
		c.Op(w.F64PromoteF32)
		c.LocalGet(b)
		c.Op(w.F64PromoteF32, w.F32Div+w.F64Delta, w.F32DemoteF64)
		c.LocalSet(r)
		t.notFinite(k, r)
		t.notFinite(k, b)
		c.Op(w.I32Or)
		c.LocalGet(a)
		t.fconst(k, 0)
		c.Op(k.cmp(w.F32Ne))
		c.LocalTee(nz)
		t.absLess(k, r, 0x1p-126)
		c.Op(w.I32And, w.I32Or)
		t.bail()
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		c.LocalGet(b)
		c.Op(w.F64PromoteF32, w.F32Mul+w.F64Delta)
		c.LocalGet(a)
		c.Op(w.F64PromoteF32, w.F32Ne+w.F64CmpDelta)
		c.LocalGet(nz)
		c.Op(w.I32And)
		t.inexact()
		return
	}
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(w.F32Div + w.F64Delta)
	c.LocalSet(r)
	t.notFinite(k, r)
	t.absLess(k, b, dekkerBig)
	c.Op(w.I32Eqz, w.I32Or)
	c.LocalGet(a)
	c.F64Const(0)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalTee(nz)
	t.absLess(k, r, dekkerTiny)
	t.absLess(k, r, dekkerBig)
	c.Op(w.I32Eqz, w.I32Or)
	t.absLess(k, a, dekkerTiny)
	c.Op(w.I32Or, w.I32And, w.I32Or)
	t.bail()
	// Exact if r*b is a.
	p, e := t.ftmp(k), t.ftmp(k)
	c.LocalGet(r)
	c.LocalGet(b)
	c.Op(w.F32Mul + w.F64Delta)
	c.LocalSet(p)
	t.twoProduct(r, b, p, e)
	c.LocalGet(p)
	c.LocalGet(a)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalGet(e)
	c.F64Const(0)
	c.Op(w.F32Ne+w.F64CmpDelta, w.I32Or)
	c.LocalGet(nz)
	c.Op(w.I32And)
	t.inexact()
}

// fsqrt leaves the square root of a in r.
func (t *wtr) fsqrt(k wfp, a, r uint32) {
	c := &t.c
	// Not a negative number, a NaN or an infinity.
	c.LocalGet(a)
	t.fconst(k, 0)
	c.Op(k.cmp(w.F32Ge), w.I32Eqz)
	t.notFinite(k, a)
	c.Op(w.I32Or)
	if !k.dbl {
		t.bail()
		c.LocalGet(a)
		c.Op(w.F64PromoteF32, w.F32Sqrt+w.F64Delta, w.F32DemoteF64)
		c.LocalTee(r)
		c.Op(w.F64PromoteF32)
		c.LocalGet(r)
		c.Op(w.F64PromoteF32, w.F32Mul+w.F64Delta)
		c.LocalGet(a)
		c.Op(w.F64PromoteF32, w.F32Ne+w.F64CmpDelta)
		t.inexact()
		return
	}
	nz := t.itmp()
	c.LocalGet(a)
	c.F64Const(0)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalTee(nz)
	t.absLess(k, a, dekkerTiny)
	c.Op(w.I32And, w.I32Or)
	t.bail()
	c.LocalGet(a)
	c.Op(w.F32Sqrt + w.F64Delta)
	c.LocalTee(r)
	c.LocalGet(r)
	c.Op(w.F32Mul + w.F64Delta)
	p, e := t.ftmp(k), t.ftmp(k)
	c.LocalSet(p)
	t.twoProduct(r, r, p, e)
	c.LocalGet(p)
	c.LocalGet(a)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalGet(e)
	c.F64Const(0)
	c.Op(w.F32Ne+w.F64CmpDelta, w.I32Or)
	c.LocalGet(nz)
	c.Op(w.I32And)
	t.inexact()
}

// fp1 translates FABS, FNEG, FSQRT, FCVT between single and double, and
// FRINTN, FRINTP, FRINTM, FRINTZ, FRINTX and FRINTI. FMOV is fmov's.
func (t *wtr) fp1(inst uint32) bool {
	c := &t.c
	op := inst >> 15 & 63
	k, ok := fkind(inst)
	if !ok || inst>>31 != 0 {
		return false
	}
	d, n := rd(inst), rn(inst)
	switch {
	case op == 1, op == 2: // FABS, FNEG: of the bits
		t.fbegin()
		sign := int64(math.MinInt64)
		load := func() { t.vHalf(n, 0) }
		if !k.dbl {
			sign = 1 << 31
			load = func() { c.LocalGet(lRegs); c.Mem(w.I64Load32U, 0, 2, vOff(n)) }
		}
		t.putV(d, 0, func() {
			load()
			if op == 1 {
				c.I64Const(^sign)
				c.Op(w.I64And)
			} else {
				c.I64Const(sign)
				c.Op(w.I64Xor)
			}
		}, nil)
	case op == 3:
		t.fbegin()
		a := t.fload(k, n)
		r := t.ftmp(k)
		t.fsqrt(k, a, r)
		t.fput(k, d, r)
	case op == 4 && k.dbl: // FCVT to single
		t.fbegin()
		a := t.fload(k, n)
		r := t.ftmp(wSingle)
		c.LocalGet(a)
		c.Op(w.F32DemoteF64)
		c.LocalSet(r)
		// A NaN, an infinity, what overflows and what may be tiny.
		t.notFinite(wSingle, r)
		t.absLess(k, a, 0x1p-126)
		c.LocalGet(a)
		c.F64Const(0)
		c.Op(w.F32Ne+w.F64CmpDelta, w.I32And, w.I32Or)
		t.bail()
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		c.LocalGet(a)
		c.Op(w.F32Ne + w.F64CmpDelta)
		t.inexact()
		t.fput(wSingle, d, r)
	case op == 5 && !k.dbl: // FCVT to double: exact
		t.fbegin()
		a := t.fload(k, n)
		t.isNaN(k, a)
		t.bail()
		r := t.ftmp(wDouble)
		c.LocalGet(a)
		c.Op(w.F64PromoteF32)
		c.LocalSet(r)
		t.fput(wDouble, d, r)
	case op >= 8 && op <= 15 && op != 13:
		t.fbegin()
		a := t.fload(k, n)
		t.isNaN(k, a)
		t.bail()
		r := t.ftmp(k)
		if op == 12 { // FRINTA, in double
			xd := a
			if !k.dbl {
				xd = t.ftmp(wDouble)
				c.LocalGet(a)
				c.Op(w.F64PromoteF32)
				c.LocalSet(xd)
			}
			t.fround(xd, fmA)
			if !k.dbl {
				c.Op(w.F32DemoteF64)
			}
			c.LocalSet(r)
			t.fput(k, d, r)
			return true
		}
		c.LocalGet(a)
		switch op {
		case 9:
			c.Op(k.op(w.F32Ceil))
		case 10:
			c.Op(k.op(w.F32Floor))
		case 11:
			c.Op(k.op(w.F32Trunc))
		default: // FRINTN; FRINTX and FRINTI in FPCR's mode, to nearest
			c.Op(k.op(w.F32Nearest))
		}
		c.LocalSet(r)
		if op == 14 {
			c.LocalGet(r)
			c.LocalGet(a)
			c.Op(k.cmp(w.F32Ne))
			t.inexact()
		}
		t.fput(k, d, r)
	default:
		return false
	}
	return true
}

// fcompare pushes the NZCV of comparing a with b, which are numbers.
func (t *wtr) fcompare(k wfp, a, b uint32) {
	c := &t.c
	c.I32Const(-1 << 31) // less: N
	c.I32Const(6 << 28)  // equal: Z, C
	c.I32Const(2 << 28)  // greater: C
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(k.cmp(w.F32Eq))
	c.Select()
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(k.cmp(w.F32Lt))
	c.Select()
}

// fcmp translates FCMP and FCMPE, of a register or zero.
func (t *wtr) fcmp(inst uint32) bool {
	c := &t.c
	k, ok := fkind(inst)
	if !ok || inst>>31 != 0 || inst>>14&3 != 0 || inst&7 != 0 {
		return false
	}
	t.fbegin()
	a := t.fload(k, rn(inst))
	b := t.ftmp(k)
	if inst&8 == 0 {
		c.LocalGet(lRegs)
		if k.dbl {
			c.Mem(w.F64Load, 0, 3, vOff(rm(inst)))
		} else {
			c.Mem(w.F32Load, 0, 2, vOff(rm(inst)))
		}
	} else {
		t.fconst(k, 0)
	}
	c.LocalSet(b)
	t.isNaN(k, a)
	t.isNaN(k, b)
	c.Op(w.I32Or)
	t.bail()
	t.fcompare(k, a, b)
	t.setFlags()
	return true
}

// fccmp translates FCCMP and FCCMPE.
func (t *wtr) fccmp(inst uint32) bool {
	c := &t.c
	k, ok := fkind(inst)
	if !ok || inst>>31 != 0 {
		return false
	}
	t.fbegin()
	a, b := t.fload(k, rn(inst)), t.fload(k, rm(inst))
	t.cond(inst >> 12 & 15)
	c.If(w.I32)
	t.isNaN(k, a)
	t.isNaN(k, b)
	c.Op(w.I32Or)
	t.bail()
	t.fcompare(k, a, b)
	c.Else()
	c.I32Const(int32(inst & 15 << 28))
	c.End()
	t.setFlags()
	return true
}

// fcsel translates FCSEL.
func (t *wtr) fcsel(inst uint32) bool {
	c := &t.c
	k, ok := fkind(inst)
	if !ok || inst>>31 != 0 {
		return false
	}
	load := func(n uint32) {
		c.LocalGet(lRegs)
		if k.dbl {
			c.Mem(w.I64Load, 0, 3, vOff(n))
		} else {
			c.Mem(w.I64Load32U, 0, 2, vOff(n))
		}
	}
	t.putV(rd(inst), 0, func() {
		load(rn(inst))
		load(rm(inst))
		t.cond(inst >> 12 & 15)
		c.Select()
	}, nil)
	return true
}

// fimm translates FMOV of a constant.
func (t *wtr) fimm(inst uint32) bool {
	k, ok := fkind(inst)
	if !ok || inst>>31 != 0 || inst>>5&31 != 0 {
		return false
	}
	f := fpSingle
	if k.dbl {
		f = fpDouble
	}
	t.putVConst(rd(inst), 0, expandFP(inst>>13&0xff, f))
	return true
}

// fpInt translates the conversions between floating point and integers:
// FCVTNS, FCVTPS, FCVTMS, FCVTZS and the unsigned ones, SCVTF and UCVTF.
func (t *wtr) fpInt(inst uint32) bool {
	c := &t.c
	sf, rmode, op := inst>>31, inst>>19&3, inst>>16&7
	k, ok := fkind(inst)
	if !ok || op >= 6 || op >= 2 && rmode != 0 {
		return false
	}
	d, n := rd(inst), rn(inst)
	unsigned := op&1 != 0
	if op >= 4 { // FCVTAS, FCVTAU
		t.fbegin()
		t.ftoInt(k, t.fload(k, n), 32<<sf, unsigned, fmA)
		t.sx(d)
		return true
	}
	u := uint32(0)
	if unsigned {
		u = 1
	}
	bits := 32 << sf
	if op < 2 {
		t.fbegin()
		x := t.fload(k, n)
		if !k.dbl {
			// A single is exactly a double.
			xd := t.ftmp(wDouble)
			c.LocalGet(x)
			c.Op(w.F64PromoteF32)
			c.LocalSet(xd)
			x = xd
		}
		r := t.ftmp(wDouble)
		c.LocalGet(x)
		c.Op([4]byte{w.F32Nearest, w.F32Ceil, w.F32Floor, w.F32Trunc}[rmode] + w.F64Delta)
		c.LocalSet(r)
		// Out of range, or a NaN.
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
		c.TruncSat(w.I64TruncSatF32S + 2 + u)
		if sf == 0 {
			c.Op(w.I32WrapI64, w.I64ExtendI32U)
		}
		t.sx(d)
		return true
	}
	// SCVTF, UCVTF.
	t.fbegin()
	x := func() {
		t.gx(n)
		if sf == 0 {
			c.Op(w.I32WrapI64)
		}
	}
	r := t.ftmp(k)
	convert := func(to wfp) {
		switch {
		case to.dbl && sf == 0:
			c.Op(w.F64ConvertI32S + byte(u))
		case to.dbl:
			c.Op(w.F64ConvertI64S + byte(u))
		case sf == 0:
			c.Op(w.F32ConvertI32S + byte(u))
		default:
			c.Op(w.F32ConvertI64S + byte(u))
		}
	}
	x()
	convert(k)
	c.LocalSet(r)
	switch {
	case k.dbl && sf == 0: // exact
	case sf == 0:
		// A double has all of an int32.
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		x()
		convert(wDouble)
		c.Op(w.F32Ne + w.F64CmpDelta)
		t.inexact()
	default:
		// Exact if converting back gives x, and r is not 2^63 (2^64),
		// to which the conversion back saturates.
		c.LocalGet(r)
		if k.dbl {
			c.TruncSat(w.I64TruncSatF32S + 2 + u)
		} else {
			c.TruncSat(w.I64TruncSatF32S + u)
		}
		x()
		c.Op(w.I64Ne)
		c.LocalGet(r)
		t.fconst(k, math.Ldexp(1, 63+int(u)))
		c.Op(k.cmp(w.F32Ge), w.I32Or)
		t.inexact()
	}
	t.fput(k, d, r)
	return true
}

// fpFixed translates SCVTF, UCVTF, FCVTZS and FCVTZU of fixed point: the
// integer conversions and a scaling by a power of two, which is exact but
// for what is tiny (fpFixed's rules).
func (t *wtr) fpFixed(inst uint32) bool {
	c := &t.c
	sf, scale, op := inst>>31, inst>>10&63, inst>>16&31
	k, ok := fkind(inst)
	if !ok || sf == 0 && scale < 32 {
		return false
	}
	fbits := int(64 - scale)
	bits := 32 << sf
	d, n := rd(inst), rn(inst)
	switch op {
	case 2, 3: // SCVTF, UCVTF: the integer, then divided
		t.fbegin()
		r := t.ftmp(k)
		t.fromInt(k, func() {
			t.gx(n)
			if sf == 0 {
				c.Op(w.I32WrapI64)
			}
		}, bits, op == 3, r)
		c.LocalGet(r)
		t.fconst(k, math.Ldexp(1, -fbits))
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
		t.fput(k, d, r)
	case 24, 25: // FCVTZS, FCVTZU: multiplied, then the integer
		t.fbegin()
		x := t.fload(k, n)
		xd := t.ftmp(wDouble)
		c.LocalGet(x)
		if !k.dbl {
			c.Op(w.F64PromoteF32)
		}
		c.F64Const(math.Ldexp(1, fbits))
		c.Op(w.F32Mul + w.F64Delta)
		c.LocalSet(xd)
		// Exact unless it overflows, which the range check sees.
		t.ftoInt(wDouble, xd, bits, op == 25, fmZ)
		t.sx(d)
	default:
		return false
	}
	return true
}
