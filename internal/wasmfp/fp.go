package wasmfp

import (
	"math"

	w "github.com/adrianliechti/roomette/internal/wasmgen"
)

// Package wasmfp emits floating point for the translators to WebAssembly:
// WebAssembly's arithmetic is IEEE 754's, rounded to nearest, as the
// guests' is in their default modes, but the guests collect the exceptions
// that operations raise, and WebAssembly tells none. An Emitter works out
// the one that ordinary operations raise, Inexact: a sum with Knuth's
// TwoSum, a product with Dekker's (Veltkamp's splitting), a quotient or a
// root by multiplying back, a fused multiply-add with Boldo and Melquiond's
// rounding to odd. Whatever might raise another exception (a NaN, an
// infinity, a result that overflows or may be tiny, and on x86-64 a
// denormal operand) leaves the block for the interpreter, through Bail.

// K is a format: single or double precision.
type K struct{ Dbl bool }

var (
	Single = K{false}
	Double = K{true}
)

// Ty is the type of the format's values in WebAssembly.
func (k K) Ty() byte {
	if k.Dbl {
		return w.F64
	}
	return w.F32
}

// Op is the operation of the format whose f32 one is op.
func (k K) Op(op byte) byte {
	if k.Dbl {
		return op + w.F64Delta
	}
	return op
}

// Cmp is the comparison of the format whose f32 one is op.
func (k K) Cmp(op byte) byte {
	if k.Dbl {
		return op + w.F64CmpDelta
	}
	return op
}

// An Emitter emits floating point into C.
type Emitter struct {
	C *w.Code
	// Temp is a fresh local of a type: F32, F64 or I32.
	Temp func(ty byte) uint32
	// Bail pops an i32 and leaves the block for the interpreter to run the
	// instruction if it is not zero.
	Bail func()
	// Inexact pops an i32 that is 0 or 1 and raises Inexact (Precision)
	// if it is 1.
	Inexact func()
	// Denormal has a denormal operand of the arithmetic leave for the
	// interpreter: on x86-64 it raises an exception of its own.
	Denormal bool
}

// Bounds of the doubles for which Dekker's product is exact: none of its
// parts overflows or loses bits below the smallest normal number.
const (
	dekkerBig  = 0x1p995
	dekkerTiny = 0x1p-960
)

// Rounding modes of Round and ToInt.
const (
	RoundNearest = iota
	RoundPlus
	RoundMinus
	RoundZero
	RoundAway
)

// Operands leaves for the interpreter, if Denormal, where a local of
// format k is a denormal.
func (m *Emitter) Operands(k K, ls ...uint32) {
	if !m.Denormal {
		return
	}
	c := m.C
	least := 0x1p-1022
	if !k.Dbl {
		least = 0x1p-126
	}
	for i, l := range ls {
		m.AbsLess(k, l, least)
		c.LocalGet(l)
		m.Const(k, 0)
		c.Op(k.Cmp(w.F32Ne), w.I32And)
		if i > 0 {
			c.Op(w.I32Or)
		}
	}
	m.Bail()
}

func (m *Emitter) Const(k K, v float64) {
	if k.Dbl {
		m.C.F64Const(v)
	} else {
		m.C.F32Const(float32(v))
	}
}

// absLess pushes whether |l| < v, false for a NaN.
func (m *Emitter) AbsLess(k K, l uint32, v float64) {
	m.C.LocalGet(l)
	m.C.Op(k.Op(w.F32Abs))
	m.Const(k, v)
	m.C.Op(k.Cmp(w.F32Lt))
}

// notFinite pushes whether l is an infinity or a NaN.
func (m *Emitter) NotFinite(k K, l uint32) {
	m.AbsLess(k, l, math.Inf(1))
	m.C.Op(w.I32Eqz)
}

// isNaN pushes whether l is a NaN.
func (m *Emitter) IsNaN(k K, l uint32) {
	m.C.LocalGet(l)
	m.C.LocalGet(l)
	m.C.Op(k.Cmp(w.F32Ne))
}

// twoProduct leaves in e the error of the product p of the doubles in a
// and b, p = a*b rounded: a*b = p + e exactly, if a, b and p are within
// Dekker's bounds.
func (m *Emitter) TwoProduct(a, b, p, e uint32) {
	c := m.C
	split := func(x uint32) (hi, lo uint32) {
		big := m.Temp(w.F64)
		hi, lo = m.Temp(w.F64), m.Temp(w.F64)
		c.F64Const(0x1p27 + 1)
		c.LocalGet(x)
		c.Op(w.F32Mul + w.F64Delta)
		c.LocalTee(big)
		c.LocalGet(big)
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

// fadd leaves a + b in r.
func (m *Emitter) Add(k K, a, b, r uint32) {
	c := m.C
	m.Operands(k, a, b)
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(k.Op(w.F32Add))
	c.LocalSet(r)
	// TwoSum: e = (a - (r - bb)) + (b - bb), bb = r - a.
	bb, e := m.Temp(k.Ty()), m.Temp(k.Ty())
	sub := k.Op(w.F32Sub)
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
	c.Op(sub, k.Op(w.F32Add))
	c.LocalSet(e)
	m.NotFinite(k, r)
	m.NotFinite(k, e)
	c.Op(w.I32Or)
	m.Bail()
	c.LocalGet(e)
	m.Const(k, 0)
	c.Op(k.Cmp(w.F32Ne))
	m.Inexact()
}

// fmul leaves a * b in r.
func (m *Emitter) Mul(k K, a, b, r uint32) {
	c := m.C
	m.Operands(k, a, b)
	if !k.Dbl {
		// The product of singles is exact as a double.
		p := m.Temp(w.F64)
		c.LocalGet(a)
		c.Op(w.F64PromoteF32)
		c.LocalGet(b)
		c.Op(w.F64PromoteF32, w.F32Mul+w.F64Delta)
		c.LocalTee(p)
		c.Op(w.F32DemoteF64)
		c.LocalSet(r)
		m.NotFinite(k, r)
		m.AbsLess(Double, p, 0x1p-126)
		c.LocalGet(p)
		c.F64Const(0)
		c.Op(w.F32Ne+w.F64CmpDelta, w.I32And, w.I32Or)
		m.Bail()
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		c.LocalGet(p)
		c.Op(w.F32Ne + w.F64CmpDelta)
		m.Inexact()
		return
	}
	z := m.Temp(w.I32)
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
	m.NotFinite(k, r)
	m.AbsLess(k, r, dekkerTiny)
	m.AbsLess(k, a, dekkerBig)
	m.AbsLess(k, b, dekkerBig)
	c.Op(w.I32And, w.I32Eqz, w.I32Or)
	c.LocalGet(z)
	c.Op(w.I32Eqz, w.I32And, w.I32Or)
	m.Bail()
	e := m.Temp(k.Ty())
	m.TwoProduct(a, b, r, e)
	c.LocalGet(e)
	c.F64Const(0)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalGet(z)
	c.Op(w.I32Eqz, w.I32And)
	m.Inexact()
}

// fdiv leaves a / b in r.
func (m *Emitter) Div(k K, a, b, r uint32) {
	c := m.C
	m.Operands(k, a, b)
	nz := m.Temp(w.I32)
	if !k.Dbl {
		// Rounded twice, to double and to single, the quotient is rounded
		// right; and the product of two singles is exact as a double.
		c.LocalGet(a)
		c.Op(w.F64PromoteF32)
		c.LocalGet(b)
		c.Op(w.F64PromoteF32, w.F32Div+w.F64Delta, w.F32DemoteF64)
		c.LocalSet(r)
		m.NotFinite(k, r)
		m.NotFinite(k, b)
		c.Op(w.I32Or)
		c.LocalGet(a)
		m.Const(k, 0)
		c.Op(k.Cmp(w.F32Ne))
		c.LocalTee(nz)
		m.AbsLess(k, r, 0x1p-126)
		c.Op(w.I32And, w.I32Or)
		m.Bail()
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		c.LocalGet(b)
		c.Op(w.F64PromoteF32, w.F32Mul+w.F64Delta)
		c.LocalGet(a)
		c.Op(w.F64PromoteF32, w.F32Ne+w.F64CmpDelta)
		c.LocalGet(nz)
		c.Op(w.I32And)
		m.Inexact()
		return
	}
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(w.F32Div + w.F64Delta)
	c.LocalSet(r)
	m.NotFinite(k, r)
	m.AbsLess(k, b, dekkerBig)
	c.Op(w.I32Eqz, w.I32Or)
	c.LocalGet(a)
	c.F64Const(0)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalTee(nz)
	m.AbsLess(k, r, dekkerTiny)
	m.AbsLess(k, r, dekkerBig)
	c.Op(w.I32Eqz, w.I32Or)
	m.AbsLess(k, a, dekkerTiny)
	c.Op(w.I32Or, w.I32And, w.I32Or)
	m.Bail()
	// Exact if r*b is a.
	p, e := m.Temp(k.Ty()), m.Temp(k.Ty())
	c.LocalGet(r)
	c.LocalGet(b)
	c.Op(w.F32Mul + w.F64Delta)
	c.LocalSet(p)
	m.TwoProduct(r, b, p, e)
	c.LocalGet(p)
	c.LocalGet(a)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalGet(e)
	c.F64Const(0)
	c.Op(w.F32Ne+w.F64CmpDelta, w.I32Or)
	c.LocalGet(nz)
	c.Op(w.I32And)
	m.Inexact()
}

// fsqrt leaves the square root of a in r.
func (m *Emitter) Sqrt(k K, a, r uint32) {
	c := m.C
	m.Operands(k, a)
	// Not a negative number, a NaN or an infinity.
	c.LocalGet(a)
	m.Const(k, 0)
	c.Op(k.Cmp(w.F32Ge), w.I32Eqz)
	m.NotFinite(k, a)
	c.Op(w.I32Or)
	if !k.Dbl {
		m.Bail()
		c.LocalGet(a)
		c.Op(w.F64PromoteF32, w.F32Sqrt+w.F64Delta, w.F32DemoteF64)
		c.LocalTee(r)
		c.Op(w.F64PromoteF32)
		c.LocalGet(r)
		c.Op(w.F64PromoteF32, w.F32Mul+w.F64Delta)
		c.LocalGet(a)
		c.Op(w.F64PromoteF32, w.F32Ne+w.F64CmpDelta)
		m.Inexact()
		return
	}
	nz := m.Temp(w.I32)
	c.LocalGet(a)
	c.F64Const(0)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalTee(nz)
	m.AbsLess(k, a, dekkerTiny)
	c.Op(w.I32And, w.I32Or)
	m.Bail()
	c.LocalGet(a)
	c.Op(w.F32Sqrt + w.F64Delta)
	c.LocalTee(r)
	c.LocalGet(r)
	c.Op(w.F32Mul + w.F64Delta)
	p, e := m.Temp(k.Ty()), m.Temp(k.Ty())
	c.LocalSet(p)
	m.TwoProduct(r, r, p, e)
	c.LocalGet(p)
	c.LocalGet(a)
	c.Op(w.F32Ne + w.F64CmpDelta)
	c.LocalGet(e)
	c.F64Const(0)
	c.Op(w.F32Ne+w.F64CmpDelta, w.I32Or)
	c.LocalGet(nz)
	c.Op(w.I32And)
	m.Inexact()
}

// twoSum leaves a + b in s and its error in e, exactly: Knuth's TwoSum.
func (m *Emitter) TwoSum(k K, a, b uint32) (s, e uint32) {
	c := m.C
	s, e = m.Temp(k.Ty()), m.Temp(k.Ty())
	bb := m.Temp(k.Ty())
	add, sub := k.Op(w.F32Add), k.Op(w.F32Sub)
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
func (m *Emitter) RoundOdd(s, e uint32) {
	c := m.C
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
func (m *Emitter) FMA(k K, c0, a, b, r uint32) {
	c := m.C
	m.Operands(k, c0, a, b)
	D := Double
	if !k.Dbl {
		a64, b64, c64 := m.Temp(w.F64), m.Temp(w.F64), m.Temp(w.F64)
		for i, l := range [3]uint32{a, b, c0} {
			c.LocalGet(l)
			c.Op(w.F64PromoteF32)
			c.LocalSet([3]uint32{a64, b64, c64}[i])
		}
		m.NotFinite(k, a)
		m.NotFinite(k, b)
		m.NotFinite(k, c0)
		c.Op(w.I32Or, w.I32Or)
		m.Bail()
		p := m.Temp(w.F64)
		c.LocalGet(a64)
		c.LocalGet(b64)
		c.Op(w.F32Mul + w.F64Delta)
		c.LocalSet(p)
		s, e := m.TwoSum(D, p, c64)
		so := m.Temp(w.F64)
		m.RoundOdd(s, e)
		c.LocalTee(so)
		c.Op(w.F32DemoteF64)
		c.LocalSet(r)
		m.NotFinite(k, r)
		m.AbsLess(D, so, 0x1p-126)
		c.LocalGet(so)
		c.F64Const(0)
		c.Op(w.F32Ne+w.F64CmpDelta, w.I32And, w.I32Or)
		m.Bail()
		c.LocalGet(e)
		c.F64Const(0)
		c.Op(w.F32Ne + w.F64CmpDelta)
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		c.LocalGet(so)
		c.Op(w.F32Ne+w.F64CmpDelta, w.I32Or)
		m.Inexact()
		return
	}
	ne, eq := byte(w.F32Ne+w.F64CmpDelta), byte(w.F32Eq+w.F64CmpDelta)
	// zp: a factor is zero, and so the product, exactly; one that
	// underflows to zero is not.
	ph, zp := m.Temp(w.F64), m.Temp(w.I32)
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
	m.AbsLess(D, a, dekkerBig)
	m.AbsLess(D, b, dekkerBig)
	m.AbsLess(D, c0, 0x1p1000)
	c.Op(w.I32And, w.I32And, w.I32Eqz)
	m.AbsLess(D, ph, dekkerTiny)
	m.AbsLess(D, ph, 0x1p1000)
	c.Op(w.I32Eqz, w.I32Or)
	c.LocalGet(zp)
	c.Op(w.I32Eqz, w.I32And, w.I32Or)
	m.AbsLess(D, c0, 0x1p-900)
	c.LocalGet(c0)
	c.F64Const(0)
	c.Op(ne, w.I32And, w.I32Or)
	m.Bail()
	pl := m.Temp(w.F64)
	m.TwoProduct(a, b, ph, pl)
	sh, sl := m.TwoSum(D, ph, c0)
	vh, vl := m.TwoSum(D, sl, pl)
	v := m.Temp(w.F64)
	m.RoundOdd(vh, vl)
	c.LocalSet(v)
	z, e2 := m.TwoSum(D, sh, v)
	// A product of zero: the sum, which is exact.
	c.LocalGet(ph)
	c.LocalGet(c0)
	c.Op(w.F32Add + w.F64Delta)
	c.LocalGet(z)
	c.LocalGet(zp)
	c.Select()
	c.LocalSet(r)
	m.NotFinite(D, r)
	m.AbsLess(D, r, 0x1p-900)
	c.LocalGet(r)
	c.F64Const(0)
	c.Op(ne, w.I32And, w.I32Or)
	m.Bail()
	c.LocalGet(vl)
	c.F64Const(0)
	c.Op(ne)
	c.LocalGet(e2)
	c.F64Const(0)
	c.Op(ne, w.I32Or)
	c.LocalGet(zp)
	c.Op(w.I32Eqz, w.I32And)
	m.Inexact()
}

// fround pushes x, a double, rounded to an integral value in mode.
func (m *Emitter) Round(x uint32, mode int) {
	c := m.C
	if mode != RoundAway {
		c.LocalGet(x)
		c.Op([4]byte{w.F32Nearest, w.F32Ceil, w.F32Floor, w.F32Trunc}[mode] + w.F64Delta)
		return
	}
	// trunc(x), and one away from zero if what it cut is a half or more:
	// x - trunc(x) is exact.
	tr := m.Temp(w.F64)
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
func (m *Emitter) ToInt(k K, x uint32, bits int, unsigned bool, mode int) {
	c := m.C
	if !k.Dbl {
		xd := m.Temp(w.F64)
		c.LocalGet(x)
		c.Op(w.F64PromoteF32)
		c.LocalSet(xd)
		x = xd
	}
	r := m.Temp(w.F64)
	m.Round(x, mode)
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
	m.Bail()
	c.LocalGet(r)
	c.LocalGet(x)
	c.Op(w.F32Ne + w.F64CmpDelta)
	m.Inexact()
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
func (m *Emitter) FromInt(k K, push func(), bits int, unsigned bool, r uint32) {
	c := m.C
	u := byte(0)
	if unsigned {
		u = 1
	}
	convert := func(to K) {
		switch {
		case to.Dbl && bits == 32:
			c.Op(w.F64ConvertI32S + u)
		case to.Dbl:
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
	case k.Dbl && bits == 32: // exact
	case bits == 32:
		c.LocalGet(r)
		c.Op(w.F64PromoteF32)
		push()
		convert(Double)
		c.Op(w.F32Ne + w.F64CmpDelta)
		m.Inexact()
	default:
		c.LocalGet(r)
		if k.Dbl {
			c.TruncSat(w.I64TruncSatF32S + 2 + uint32(u))
		} else {
			c.TruncSat(w.I64TruncSatF32S + uint32(u))
		}
		push()
		c.Op(w.I64Ne)
		c.LocalGet(r)
		m.Const(k, math.Ldexp(1, 63+int(u)))
		c.Op(k.Cmp(w.F32Ge), w.I32Or)
		m.Inexact()
	}
}
