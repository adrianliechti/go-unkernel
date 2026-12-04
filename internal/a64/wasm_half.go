package a64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
)

// Half precision (FEAT_FP16) for the translator to WebAssembly. A number of
// half precision is exactly a double, which is where the translator keeps
// it (wasmfp's half.go): in the half mode of an instruction (t.half),
// felem, fload and their kin load halves into locals of f64 and fbits and
// fput round doubles to half precision.

// jtmp is a scratch local of i64, another each time in one instruction.
func (t *wtr) jtmp() uint32 {
	if t.jln == len(t.jl) {
		t.jl = append(t.jl, t.local(w.I64))
	}
	t.jln++
	return t.jl[t.jln-1]
}

// halfLoad, halfStore and ffmaHalf are wasmfp's.
func (t *wtr) halfLoad(push func()) uint32 { return t.fpe().HalfLoad(push) }
func (t *wtr) halfStore(l uint32)          { t.fpe().HalfStore(l) }
func (t *wtr) ffmaHalf(c0, a, b, r uint32) { t.fpe().HalfFMA(c0, a, b, r) }

// halfElem is halfLoad of element e of Vn.
func (t *wtr) halfElem(n uint32, e int) uint32 {
	return t.halfLoad(func() {
		t.c.LocalGet(lRegs)
		t.c.Mem(w.I32Load16U, 0, 1, vOff(n)+2*uint32(e))
	})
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
