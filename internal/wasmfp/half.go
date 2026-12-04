package wasmfp

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
)

// Half precision. A number of half precision is exactly a double, which is
// how the translators compute with it: a sum, difference or product of
// halves is a double exactly; a quotient or square root rounded to double
// and then to half is rounded once, as 53 >= 2*11 + 2; and a fused
// multiply-add is rounded to odd as a double first (HalfFMA). What is not
// a normal number of half precision or zero, an infinity or a NaN, is the
// interpreter's.

// HalfLoad is a new local of f64 with the half whose bits (the low 16 of
// an i32) push pushes: an infinity or a NaN leaves for the interpreter.
func (m *Emitter) HalfLoad(push func()) uint32 {
	c := m.C
	h, r := m.Temp(w.I32), m.Temp(w.F64)
	push()
	c.I32Const(0xffff)
	c.Op(w.I32And)
	c.LocalTee(h)
	c.I32Const(0x7c00)
	c.Op(w.I32And)
	c.I32Const(0x7c00)
	c.Op(w.I32Eq)
	m.Bail()
	// A normal number: its sign, exponent and fraction where a double has
	// them; a denormal one: its fraction times 2^-24, of its sign.
	c.LocalGet(h)
	c.I32Const(0x8000)
	c.Op(w.I32And, w.I64ExtendI32U)
	c.I64Const(48)
	c.Op(w.I64Shl)
	c.LocalGet(h)
	c.I32Const(0x7fff)
	c.Op(w.I32And)
	c.I32Const((1023 - 15) << 10)
	c.Op(w.I32Add, w.I64ExtendI32U)
	c.I64Const(42)
	c.Op(w.I64Shl, w.I64Or, w.F64ReinterpretI64)
	c.LocalTee(r)
	c.LocalGet(h)
	c.I32Const(0x3ff)
	c.Op(w.I32And, w.F64ConvertI32U)
	c.F64Const(0x1p-24)
	c.Op(w.F32Mul + w.F64Delta)
	c.LocalGet(r)
	c.Op(w.F32Copysign + w.F64Delta)
	c.LocalGet(h)
	c.I32Const(0x7c00)
	c.Op(w.I32And)
	c.Select()
	c.LocalSet(r)
	return r
}

// HalfStore pushes, as an i64, the bits of the double in local l rounded
// to nearest half precision, and raises Inexact if that is not exact. What
// is not zero or a normal number of half precision then leaves for the
// interpreter.
func (m *Emitter) HalfStore(l uint32) {
	c := m.C
	// |l| < 65520, which rounds to 65504 at most, and 2^-14 <= |l| or l == 0.
	m.AbsLess(Double, l, 65520)
	c.Op(w.I32Eqz)
	m.AbsLess(Double, l, 0x1p-14)
	c.LocalGet(l)
	c.F64Const(0)
	c.Op(w.F32Ne+w.F64CmpDelta, w.I32And, w.I32Or)
	m.Bail()
	mag, rem := m.Temp(w.I64), m.Temp(w.I64)
	c.LocalGet(l)
	c.Op(w.I64ReinterpretF64)
	c.I64Const(0x7fffffffffffffff)
	c.Op(w.I64And)
	c.LocalTee(mag)
	c.I64Const(1<<42 - 1)
	c.Op(w.I64And)
	c.LocalSet(rem)
	c.LocalGet(rem)
	c.I64Const(0)
	c.Op(w.I64Ne)
	m.Inexact()
	// The sign; and the exponent and the top of the fraction, rounded to
	// nearest, ties to even, with the bias of half precision, but of zero.
	c.LocalGet(l)
	c.Op(w.I64ReinterpretF64)
	c.I64Const(48)
	c.Op(w.I64ShrU)
	c.I64Const(0x8000)
	c.Op(w.I64And)
	c.LocalGet(mag)
	c.I64Const(42)
	c.Op(w.I64ShrU)
	c.LocalGet(rem)
	c.I64Const(1 << 41)
	c.Op(w.I64GtU)
	c.LocalGet(rem)
	c.I64Const(1 << 41)
	c.Op(w.I64Eq)
	c.LocalGet(mag)
	c.I64Const(42)
	c.Op(w.I64ShrU, w.I32WrapI64)
	c.I32Const(1)
	c.Op(w.I32And, w.I32And, w.I32Or, w.I64ExtendI32U, w.I64Add)
	c.I64Const((1023 - 15) << 10)
	c.Op(w.I64Sub)
	c.I64Const(0)
	c.LocalGet(mag)
	c.Op(w.I64Eqz, w.I32Eqz)
	c.Select()
	c.Op(w.I64Or)
}

// HalfFMA leaves in r, a double, c0 + a*b of halves rounded to odd: the
// product is exact, and the error of the sum makes the last bit odd.
func (m *Emitter) HalfFMA(c0, a, b, r uint32) {
	c := m.C
	p := m.Temp(w.F64)
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(w.F32Mul + w.F64Delta)
	c.LocalSet(p)
	s, e := m.TwoSum(Double, p, c0)
	m.RoundOdd(s, e)
	c.LocalSet(r)
}
