package a64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
)

// Half precision (FEAT_FP16) for the translator to WebAssembly. A number of
// half precision is exactly a double, which is where the translator keeps
// it: in the half mode of an instruction (t.half), felem, fload and their
// kin load halves into locals of f64 and fbits and fput round doubles to
// half precision. A sum, difference or product of halves is a double
// exactly; a quotient or square root rounded to double and then to half
// is rounded once, as 53 >= 2*11 + 2; and a fused multiply-add is rounded
// to odd as a double first (ffmaHalf). What is not a normal number of half
// precision or zero, an infinity or a NaN, is the interpreter's.

// jtmp is a scratch local of i64, another each time in one instruction.
func (t *wtr) jtmp() uint32 {
	if t.jln == len(t.jl) {
		t.jl = append(t.jl, t.local(w.I64))
	}
	t.jln++
	return t.jl[t.jln-1]
}

// halfLoad is a new local of f64 with the half whose bits (the low 16 of
// an i32) push pushes: an infinity or a NaN leaves for the interpreter.
func (t *wtr) halfLoad(push func()) uint32 {
	c := &t.c
	h, r := t.itmp(), t.ftmp(wDouble)
	push()
	c.I32Const(0xffff)
	c.Op(w.I32And)
	c.LocalTee(h)
	c.I32Const(0x7c00)
	c.Op(w.I32And)
	c.I32Const(0x7c00)
	c.Op(w.I32Eq)
	t.bail()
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

// halfElem is halfLoad of element e of Vn.
func (t *wtr) halfElem(n uint32, e int) uint32 {
	return t.halfLoad(func() {
		t.c.LocalGet(lRegs)
		t.c.Mem(w.I32Load16U, 0, 1, vOff(n)+2*uint32(e))
	})
}

// halfStore pushes, as an i64, the bits of the double in local l rounded
// to nearest half precision, and raises Inexact if that is not exact. What
// is not zero or a normal number of half precision then leaves for the
// interpreter.
func (t *wtr) halfStore(l uint32) {
	c := &t.c
	// |l| < 65520, which rounds to 65504 at most, and 2^-14 <= |l| or l == 0.
	t.absLess(wDouble, l, 65520)
	c.Op(w.I32Eqz)
	t.absLess(wDouble, l, 0x1p-14)
	c.LocalGet(l)
	c.F64Const(0)
	c.Op(w.F32Ne+w.F64CmpDelta, w.I32And, w.I32Or)
	t.bail()
	mag, rem := t.jtmp(), t.jtmp()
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
	t.inexact()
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

// ffmaHalf leaves in r, a double, c0 + a*b of halves rounded to odd: the
// product is exact, and the error of the sum makes the last bit odd.
func (t *wtr) ffmaHalf(c0, a, b, r uint32) {
	c := &t.c
	p := t.ftmp(wDouble)
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(w.F32Mul + w.F64Delta)
	c.LocalSet(p)
	s, e := t.twoSum(wDouble, p, c0)
	t.roundOdd(s, e)
	c.LocalSet(r)
}

// fcvtHalf translates FCVT from or to half precision, which needs no FP16
// (fp1's rules): what FPCR.AHP makes the alternative format is the
// interpreter's.
func (t *wtr) fcvtHalf(inst uint32) bool {
	c := &t.c
	op, from := inst>>15&63, inst>>22&3
	to := map[uint32]uint32{4: 0, 5: 1, 7: 3}[op]
	if from == 2 || from == to {
		return false
	}
	d, n := rd(inst), rn(inst)
	t.fbeginWith(fpcrFZ16 | fpcrAHP)
	var x uint32 // a double
	switch from {
	case 3:
		x = t.halfElem(n, 0)
	case 1:
		x = t.fload(wDouble, n)
	default:
		s := t.fload(wSingle, n)
		x = t.ftmp(wDouble)
		c.LocalGet(s)
		c.Op(w.F64PromoteF32)
		c.LocalSet(x)
	}
	switch to {
	case 3:
		v := t.jtmp()
		t.halfStore(x)
		c.LocalSet(v)
		t.putV(d, 0, func() { c.LocalGet(v) }, nil)
	case 1:
		t.fput(wDouble, d, x)
	default: // a half is a single exactly
		r := t.ftmp(wSingle)
		c.LocalGet(x)
		c.Op(w.F32DemoteF64)
		c.LocalSet(r)
		t.fput(wSingle, d, r)
	}
	return true
}

// fpConvertHalf translates FCVTN of singles to halves, to half q of Vd, and
// FCVTL of the halves of half q of Vn to singles (convertVector's rules).
func (t *wtr) fpConvertHalf(inst uint32, scalar bool, key uint32) bool {
	c := &t.c
	q, n, d := inst>>30&1, rn(inst), rd(inst)
	if scalar {
		return false
	}
	switch key {
	case 0x16: // FCVTN
		start := t.zeros
		if q == 1 {
			start = func() { t.vget(d) }
		}
		t.fbeginWith(fpcrFZ16 | fpcrAHP)
		t.lanes(16, 4*int(q), 4, start, func(e int) {
			s := t.felem(wSingle, n, e)
			x := t.ftmp(wDouble)
			c.LocalGet(s)
			c.Op(w.F64PromoteF32)
			c.LocalSet(x)
			t.halfStore(x)
		})
		t.vput(d, 1)
	case 0x36: // BFCVTN
		if t.isa&isaBF16 == 0 {
			return false
		}
		start := t.zeros
		if q == 1 {
			start = func() { t.vget(d) }
		}
		t.fbegin()
		t.lanes(16, 4*int(q), 4, start, func(e int) {
			b := t.itmp()
			c.LocalGet(lRegs)
			c.Mem(w.I32Load, 0, 2, vOff(n)+4*uint32(e))
			c.LocalSet(b)
			t.bfRound(b)
		})
		t.vput(d, 1)
	case 0x17: // FCVTL
		t.fbeginWith(fpcrFZ16 | fpcrAHP)
		t.lanes(32, 0, 4, t.zeros, func(e int) {
			x := t.halfElem(n, 4*int(q)+e)
			c.LocalGet(x)
			c.Op(w.F32DemoteF64, w.I32ReinterpretF32, w.I64ExtendI32U)
		})
		t.vput(d, 1)
	default:
		return false
	}
	return true
}

// fpReduceHalf translates FMAXV, FMINV, FMAXNMV and FMINNMV of halves
// (reduceFP's rules): of numbers, which the result is one of, exactly.
func (t *wtr) fpReduceHalf(inst uint32) bool {
	c := &t.c
	q, a := inst>>30&1, inst>>23&1
	if t.isa&isaFP16 == 0 {
		return false
	}
	n := rn(inst)
	t.half = true
	t.fbegin()
	t.lanes(16, 0, 1, t.zeros, func(int) {
		v := make([]uint32, 4<<q)
		for e := range v {
			v[e] = t.halfElem(n, e)
		}
		var reduce func(v []uint32) uint32
		reduce = func(v []uint32) uint32 {
			if len(v) == 1 {
				return v[0]
			}
			h := len(v) / 2
			x, y := reduce(v[:h]), reduce(v[h:])
			r := t.ftmp(wDouble)
			c.LocalGet(x)
			c.LocalGet(y)
			c.Op([2]byte{w.F32Max, w.F32Min}[a] + w.F64Delta)
			c.LocalSet(r)
			return r
		}
		t.halfStore(reduce(v))
	})
	t.vput(rd(inst), 1)
	return true
}

// bfRound pushes, as an i64, the single whose bits are in local b rounded
// to nearest BFloat16, and raises Inexact if that is not exact. An
// infinity, a NaN, a denormal number and what overflows are the
// interpreter's.
func (t *wtr) bfRound(b uint32) {
	c := &t.c
	c.LocalGet(b)
	c.I32Const(0x7f800000)
	c.Op(w.I32And)
	c.I32Const(0x7f800000)
	c.Op(w.I32Eq)
	c.LocalGet(b)
	c.I32Const(0x7f800000)
	c.Op(w.I32And, w.I32Eqz)
	c.LocalGet(b)
	c.I32Const(0x7fffff)
	c.Op(w.I32And)
	c.I32Const(0)
	c.Op(w.I32Ne, w.I32And, w.I32Or)
	t.bail()
	r := t.itmp()
	c.LocalGet(b)
	c.I32Const(0x7fff)
	c.Op(w.I32Add)
	c.LocalGet(b)
	c.I32Const(16)
	c.Op(w.I32ShrU)
	c.I32Const(1)
	c.Op(w.I32And, w.I32Add)
	c.I32Const(16)
	c.Op(w.I32ShrU)
	c.LocalTee(r)
	c.I32Const(0x7f80)
	c.Op(w.I32And)
	c.I32Const(0x7f80)
	c.Op(w.I32Eq)
	t.bail()
	c.LocalGet(b)
	c.I32Const(0xffff)
	c.Op(w.I32And)
	c.I32Const(0)
	c.Op(w.I32Ne)
	t.inexact()
	c.LocalGet(r)
	c.Op(w.I64ExtendI32U)
}

// bfcvt translates BFCVT, a single to BFloat16.
func (t *wtr) bfcvt(inst uint32) bool {
	c := &t.c
	if inst>>22&3 != 1 || inst>>31 != 0 || t.isa&isaBF16 == 0 {
		return false
	}
	t.fbegin()
	b, v := t.itmp(), t.jtmp()
	c.LocalGet(lRegs)
	c.Mem(w.I32Load, 0, 2, vOff(rn(inst)))
	c.LocalSet(b)
	t.bfRound(b)
	c.LocalSet(v)
	t.putV(rd(inst), 0, func() { c.LocalGet(v) }, nil)
	return true
}

// fmlal translates FMLAL, FMLSL, FMLAL2 and FMLSL2, of vectors or by
// element: singles plus products of halves, which a single has exactly,
// rounded once.
func (t *wtr) fmlal(inst uint32, byElem bool) bool {
	c := &t.c
	if t.isa&isaFHM == 0 || inst>>22&1 != 0 {
		return false
	}
	q, part := inst>>30&1, int(inst>>29&1)
	sub := inst>>23&1 != 0
	elems := 2 << q
	n, m, d := rn(inst), rm(inst), rd(inst)
	index := -1
	if byElem {
		sub = inst>>14&1 != 0
		index = int(inst>>11&1<<2 | inst>>21&1<<1 | inst>>20&1)
		m &= 15
	}
	t.fbeginWith(fpcrFZ16)
	t.lanes(32, 0, elems, t.zeros, func(e int) {
		acc := t.felem(wSingle, d, e)
		x := t.halfElem(n, part*elems+e)
		j := index
		if j < 0 {
			j = part*elems + e
		}
		y := t.halfElem(m, j)
		p := t.ftmp(wSingle)
		c.LocalGet(x)
		c.LocalGet(y)
		c.Op(w.F32Mul+w.F64Delta, w.F32DemoteF64)
		if sub {
			c.Op(w.F32Neg)
		}
		c.LocalSet(p)
		r := t.ftmp(wSingle)
		t.fadd(wSingle, acc, p, r)
		t.fbits(wSingle, r)
	})
	t.vput(d, q)
	return true
}
