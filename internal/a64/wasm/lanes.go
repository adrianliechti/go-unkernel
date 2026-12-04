package wasm

import (
	"math"
	"math/bits"

	"github.com/adrianliechti/roomette/internal/a64"
	w "github.com/adrianliechti/roomette/internal/wasm"
)

// The AdvSIMD instructions of integers that the translator to WebAssembly
// makes element by element, with i64 code as the interpreter's sameInt and
// its kin compute them: the saturating ones, which set FPSR.QC, the shifts
// by a register, the halving ones, those of a scalar, and the rest that
// WebAssembly's SIMD has nothing for. The result is made in a v128 local,
// lane by lane, and written at the end, as an element of a source may be
// in the destination.

// elem pushes element e of eb bits of Vn as an i64, sign-extended if
// signed.
func (t *wtr) elem(n uint32, e int, eb uint32, signed bool) {
	ext := extZero
	if signed {
		ext = extSign64
	}
	t.C.LocalGet(lRegs)
	t.C.Mem(loadOp(int(eb/8), ext), 0, 0, vOff(n)+uint32(e)*eb/8)
}

// lanes pushes a vector that start pushes with lanes at to at+elems-1 of
// eb bits replaced: f pushes lane at+e, an i64 of which the low eb bits
// count.
func (t *wtr) lanes(eb uint32, at, elems int, start func(), f func(e int)) {
	c := &t.C
	r := t.TmpV(1)
	start()
	c.LocalSet(r)
	for e := range elems {
		c.LocalGet(r)
		f(e)
		if eb < 64 {
			c.Op(w.I32WrapI64)
		}
		c.SIMDLane(w.VReplace[bits.TrailingZeros32(eb)-3], byte(at+e))
		c.LocalSet(r)
	}
	c.LocalGet(r)
}

func (t *wtr) zeros() { t.C.V128Const([16]byte{}) }

// qcStart is an i32 local of whether an element saturated; qcEnd adds it
// to FPSR as QC.
func (t *wtr) qcStart() uint32 {
	q := t.TmpI32()
	t.C.I32Const(0)
	t.C.LocalSet(q)
	return q
}

func (t *wtr) qcEnd(q uint32) {
	c := &t.C
	c.LocalGet(lRegs)
	c.LocalGet(lRegs)
	c.Mem(w.I32Load, 0, 2, a64.RegFPSR)
	c.LocalGet(q)
	c.I32Const(27)
	c.Op(w.I32Shl, w.I32Or)
	c.Mem(w.I32Store, 0, 2, a64.RegFPSR)
}

// qcOr ORs the i32 on the stack into q.
func (t *wtr) qcOr(q uint32) {
	t.C.LocalGet(q)
	t.C.Op(w.I32Or)
	t.C.LocalSet(q)
}

// clamp pushes the i64 in local x clamped to [lo, hi], signed, and ORs
// into q whether it had to be.
func (t *wtr) clamp(x uint32, lo, hi int64, q uint32) {
	c := &t.C
	c.LocalGet(x)
	c.I64Const(lo)
	c.Op(w.I64LtS)
	c.LocalGet(x)
	c.I64Const(hi)
	c.Op(w.I64GtS, w.I32Or)
	t.qcOr(q)
	c.I64Const(hi)
	c.I64Const(lo)
	c.LocalGet(x)
	c.LocalGet(x)
	c.I64Const(lo)
	c.Op(w.I64LtS)
	c.Select()
	c.LocalGet(x)
	c.I64Const(hi)
	c.Op(w.I64GtS)
	c.Select()
}

// satS and satU push the exact value in local x saturated to eb bits,
// less than 64, signed or not.
func (t *wtr) satS(x uint32, eb uint32, q uint32) {
	t.clamp(x, -1<<(eb-1), 1<<(eb-1)-1, q)
}

func (t *wtr) satU(x uint32, eb uint32, q uint32) { t.clamp(x, 0, 1<<eb-1, q) }

// sat pushes the exact value in local x saturated as signed says.
func (t *wtr) sat(x uint32, eb uint32, signed bool, q uint32) {
	if signed {
		t.satS(x, eb, q)
	} else {
		t.satU(x, eb, q)
	}
}

// mask pushes the i64 on the stack masked to eb bits.
func (t *wtr) maskTo(eb uint32) {
	if eb < 64 {
		t.C.I64Const(int64(a64.Ones(eb)))
		t.C.Op(w.I64And)
	}
}

// qadd64 pushes the saturating sum or difference of the 64-bit elements in
// locals a and b.
func (t *wtr) qadd64(a, b uint32, signed, sub bool, q uint32) {
	c := &t.C
	r, o := t.t3, t.TmpI32()
	c.LocalGet(a)
	c.LocalGet(b)
	if sub {
		c.Op(w.I64Sub)
	} else {
		c.Op(w.I64Add)
	}
	c.LocalSet(r)
	switch {
	case signed && !sub: // ((a ^ r) & (b ^ r)) < 0
		c.LocalGet(a)
		c.LocalGet(r)
		c.Op(w.I64Xor)
		c.LocalGet(b)
		c.LocalGet(r)
		c.Op(w.I64Xor, w.I64And)
		c.I64Const(0)
		c.Op(w.I64LtS)
	case signed: // ((a ^ b) & (a ^ r)) < 0
		c.LocalGet(a)
		c.LocalGet(b)
		c.Op(w.I64Xor)
		c.LocalGet(a)
		c.LocalGet(r)
		c.Op(w.I64Xor, w.I64And)
		c.I64Const(0)
		c.Op(w.I64LtS)
	case !sub:
		c.LocalGet(r)
		c.LocalGet(a)
		c.Op(w.I64LtU)
	default:
		c.LocalGet(a)
		c.LocalGet(b)
		c.Op(w.I64LtU)
	}
	c.LocalTee(o)
	t.qcOr(q)
	// The saturated value: by the sign of a, or all ones, or zero.
	switch {
	case signed:
		c.LocalGet(a)
		c.I64Const(63)
		c.Op(w.I64ShrS)
		c.I64Const(1<<63 - 1)
		c.Op(w.I64Xor)
	case !sub:
		c.I64Const(-1)
	default:
		c.I64Const(0)
	}
	c.LocalGet(r)
	c.LocalGet(o)
	c.Select()
}

// shiftRightBy pushes the element in local x (eb bits, raw) shifted right
// by the i64 in local k, 1 or more: arithmetically if signed, rounded if
// round, as shiftRight.
func (t *wtr) shiftRightBy(x, k uint32, eb uint32, signed, round bool) {
	c := &t.C
	v := t.t3
	c.LocalGet(x)
	if signed {
		t.sextTo(eb)
	}
	c.LocalSet(v)
	// v >> min(k, 63), or for an unsigned shift of 64 or more, zero.
	shr := func(by func()) {
		if signed {
			c.LocalGet(v)
			by()
			c.I64Const(63)
			by()
			c.I64Const(63)
			c.Op(w.I64LtU)
			c.Select()
			c.Op(w.I64ShrS)
			return
		}
		c.LocalGet(v)
		by()
		c.Op(w.I64ShrU)
		c.I64Const(0)
		by()
		c.I64Const(64)
		c.Op(w.I64LtU)
		c.Select()
	}
	shr(func() { c.LocalGet(k) })
	if round {
		shr(func() { c.LocalGet(k); c.I64Const(1); c.Op(w.I64Sub) })
		c.I64Const(1)
		c.Op(w.I64And, w.I64Add)
	}
}

// sextTo sign-extends the low eb bits of the i64 on the stack.
func (t *wtr) sextTo(eb uint32) {
	switch eb {
	case 8:
		t.C.Op(w.I64Extend8S)
	case 16:
		t.C.Op(w.I64Extend16S)
	case 32:
		t.C.Op(w.I64Extend32S)
	}
}

// shiftBy pushes the element in local x (eb bits, raw) shifted by the
// signed byte at the bottom of the i64 in local s, as shiftBy: left if it
// is positive, saturated if saturate.
func (t *wtr) shiftBy(x, s uint32, eb uint32, signed, round, saturate bool, q uint32) {
	c := &t.C
	n := t.t2
	c.LocalGet(s)
	c.Op(w.I64Extend8S)
	c.LocalSet(n)
	// Left.
	if saturate {
		t.shiftLeftSat(x, n, eb, signed, signed, q, func() {
			c.LocalGet(n)
			c.I64Const(0)
			c.Op(w.I64GeS)
		})
	} else {
		c.LocalGet(x)
		c.LocalGet(n)
		c.Op(w.I64Shl)
		t.maskTo(eb)
		c.I64Const(0)
		c.LocalGet(n)
		c.I64Const(int64(eb))
		c.Op(w.I64LtS)
		c.Select()
	}
	// Right, by -n.
	c.I64Const(0)
	c.LocalGet(n)
	c.Op(w.I64Sub)
	c.LocalSet(n)
	t.shiftRightBy(x, n, eb, signed, round)
	t.maskTo(eb)
	// n is now -(the shift): right if it is more than zero.
	c.LocalGet(n)
	c.I64Const(0)
	c.Op(w.I64LeS)
	c.Select()
}

// shiftLeftSat pushes the element in local x (eb bits, raw) shifted left by
// the i64 in local n, 0 or more, saturated: x signed (in) or not, the
// result signed (out) or not, as shiftLeftSat. Saturation counts only where
// when pushes a non-zero i32 (for shiftBy, whose shift may be right).
func (t *wtr) shiftLeftSat(x, n uint32, eb uint32, in, out bool, q uint32, when func()) {
	c := &t.C
	v, o := t.t3, t.TmpI32()
	c.LocalGet(x)
	if in {
		t.sextTo(eb)
	}
	c.LocalSet(v)
	// o: whether all of the bits go out.
	c.LocalGet(n)
	c.I64Const(int64(eb))
	c.Op(w.I64GeU)
	c.LocalSet(o)
	// sv: v << n, which fits if shifting it back gives v.
	sv := t.t2
	if n == t.t2 {
		sv = t.base
	}
	c.LocalGet(v)
	c.LocalGet(n)
	c.Op(w.I64Shl)
	c.LocalSet(sv)
	// Overflow: shifting back does not give v, or the result is out of
	// eb bits as out says.
	c.LocalGet(o)
	c.LocalGet(sv)
	c.LocalGet(n)
	if out {
		c.Op(w.I64ShrS)
	} else {
		c.Op(w.I64ShrU)
	}
	c.LocalGet(v)
	c.Op(w.I64Ne, w.I32Or)
	if eb < 64 {
		// The result as an eb-bit value: within range?
		c.LocalGet(sv)
		if out {
			c.I64Const(-1 << (eb - 1))
			c.Op(w.I64LtS)
			c.LocalGet(sv)
			c.I64Const(1<<(eb-1) - 1)
			c.Op(w.I64GtS, w.I32Or)
		} else {
			c.I64Const(int64(a64.Ones(eb)))
			c.Op(w.I64GtU)
			// A negative in, to unsigned out, saturates to zero.
			c.LocalGet(v)
			c.I64Const(0)
			c.Op(w.I64LtS, w.I32Or)
		}
		c.Op(w.I32Or)
	} else if in && !out {
		// A negative in, to unsigned out, saturates to zero.
		c.LocalGet(v)
		c.I64Const(0)
		c.Op(w.I64LtS, w.I32Or)
	}
	// Zero never saturates.
	c.LocalGet(v)
	c.I64Const(0)
	c.Op(w.I64Ne, w.I32And)
	c.LocalTee(o)
	when()
	c.Op(w.I32And)
	t.qcOr(q)
	// The saturated value: by the sign of v, if it has one.
	switch {
	case out:
		c.LocalGet(v)
		c.I64Const(63)
		c.Op(w.I64ShrS)
		c.I64Const(int64(a64.Ones(eb) >> 1))
		c.Op(w.I64Xor)
	case in:
		c.I64Const(int64(a64.Ones(eb)))
		c.I64Const(0)
		c.LocalGet(v)
		c.I64Const(0)
		c.Op(w.I64GeS)
		c.Select()
	default:
		c.I64Const(int64(a64.Ones(eb)))
	}
	t.maskTo(eb)
	c.LocalGet(sv)
	t.maskTo(eb)
	c.LocalGet(o)
	c.Select()
}

// sameLane pushes element e of the integer three same instructions that
// are made element by element (sameInt), of eb bits, with a and b in t0
// and t1.
func (t *wtr) sameLane(op uint32, u bool, eb uint32, n, m, d uint32, e int, q uint32) bool {
	c := &t.C
	sg := !u
	a, b := t.t0, t.t1
	load := func(signed bool) {
		t.elem(n, e, eb, signed)
		c.LocalSet(a)
		t.elem(m, e, eb, signed)
		c.LocalSet(b)
	}
	switch op {
	case 0x00, 0x02, 0x04: // SHADD, SRHADD, SHSUB and the unsigned
		load(sg)
		c.LocalGet(a)
		c.LocalGet(b)
		if op == 0x04 {
			c.Op(w.I64Sub)
		} else {
			c.Op(w.I64Add)
		}
		if op == 0x02 {
			c.I64Const(1)
			c.Op(w.I64Add)
		}
		c.I64Const(1)
		c.Op(w.I64ShrS)
	case 0x01, 0x05: // SQADD, SQSUB and the unsigned
		if eb == 64 {
			load(false)
			t.qadd64(a, b, sg, op == 0x05, q)
			return true
		}
		load(sg)
		c.LocalGet(a)
		c.LocalGet(b)
		if op == 0x05 {
			c.Op(w.I64Sub)
		} else {
			c.Op(w.I64Add)
		}
		c.LocalSet(a)
		t.sat(a, eb, sg, q)
	case 0x06, 0x07, 0x11: // CMGT, CMGE, CMTST and their kin, of scalars
		load(sg)
		c.LocalGet(a)
		c.LocalGet(b)
		switch {
		case op == 0x11 && u:
			c.Op(w.I64Eq)
		case op == 0x11:
			c.Op(w.I64And)
			c.I64Const(0)
			c.Op(w.I64Ne)
		case op == 0x06 && sg:
			c.Op(w.I64GtS)
		case op == 0x06:
			c.Op(w.I64GtU)
		case sg:
			c.Op(w.I64GeS)
		default:
			c.Op(w.I64GeU)
		}
		c.Op(w.I64ExtendI32U)
		c.I64Const(-1)
		c.Op(w.I64Mul)
		t.maskTo(eb)
	case 0x08, 0x09, 0x0a, 0x0b: // SSHL, SQSHL, SRSHL, SQRSHL and the unsigned
		load(false)
		t.shiftBy(a, b, eb, sg, op&2 != 0, op&1 != 0, q)
	case 0x0f: // SABA, UABA
		load(sg)
		t.elem(d, e, eb, false)
		t.absDiff(a, b, sg)
		c.Op(w.I64Add)
	case 0x10: // ADD, SUB of scalars
		load(false)
		c.LocalGet(a)
		c.LocalGet(b)
		if u {
			c.Op(w.I64Sub)
		} else {
			c.Op(w.I64Add)
		}
	case 0x12: // MLA, MLS
		load(false)
		t.elem(d, e, eb, false)
		c.LocalGet(a)
		c.LocalGet(b)
		c.Op(w.I64Mul)
		if u {
			c.Op(w.I64Sub)
		} else {
			c.Op(w.I64Add)
		}
	case 0x13: // MUL
		load(false)
		c.LocalGet(a)
		c.LocalGet(b)
		c.Op(w.I64Mul)
	case 0x16: // SQDMULH, SQRDMULH
		load(true)
		t.doublingHigh(a, b, eb, u, q)
	default:
		return false
	}
	return true
}

// absDiff pushes |a - b| of the extended elements in locals a and b.
func (t *wtr) absDiff(a, b uint32, signed bool) {
	c := &t.C
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(w.I64Sub)
	c.LocalGet(b)
	c.LocalGet(a)
	c.Op(w.I64Sub)
	c.LocalGet(a)
	c.LocalGet(b)
	if signed {
		c.Op(w.I64GtS)
	} else {
		c.Op(w.I64GtU)
	}
	c.Select()
}

// doublingHigh pushes the high half of 2*a*b of the sign-extended elements
// in locals a and b, of 16 or 32 bits, rounded if round, saturated.
func (t *wtr) doublingHigh(a, b uint32, eb uint32, round bool, q uint32) {
	c := &t.C
	c.LocalGet(a)
	c.LocalGet(b)
	c.Op(w.I64Mul)
	if round {
		c.I64Const(1 << (eb - 2))
		c.Op(w.I64Add)
	}
	c.I64Const(int64(eb - 1))
	c.Op(w.I64ShrS)
	c.LocalSet(a)
	t.satS(a, eb, q)
}

// vsameLanes translates the integer three same instructions that lanes
// makes: of vectors, and of scalars (sameInt's rules of threeSame).
func (t *wtr) vsameLanes(inst uint32, scalar bool) bool {
	q, u, size, op := inst>>30&1, inst>>29&1 != 0, inst>>22&3, inst>>11&31
	switch op {
	case 0x00, 0x02, 0x04, 0x0f, 0x12:
		if scalar || size == 3 {
			return false
		}
	case 0x13:
		if scalar || size == 3 || u && size != 0 {
			return false
		}
		if u { // PMUL
			a, b := t.TmpV(0), t.TmpV(2)
			t.vget(a64.Rn(inst))
			t.C.LocalSet(a)
			t.vget(a64.Rm(inst))
			t.C.LocalSet(b)
			t.clmul8(a, b, 0)
			t.vput(a64.Rd(inst), q)
			return true
		}
	case 0x16:
		if size == 0 || size == 3 {
			return false
		}
	case 0x01, 0x05, 0x09, 0x0b:
		if !scalar && size == 3 && q == 0 {
			return false
		}
	case 0x06, 0x07, 0x08, 0x0a, 0x10, 0x11:
		if scalar && size != 3 || !scalar && size == 3 && q == 0 {
			return false
		}
	default:
		return false
	}
	eb := uint32(8) << size
	elems := int(64 << q / eb)
	if scalar {
		elems = 1
	}
	t.ResetI32()
	qc := t.qcStart()
	n, m, d := a64.Rn(inst), a64.Rm(inst), a64.Rd(inst)
	t.lanes(eb, 0, elems, t.zeros, func(e int) { t.sameLane(op, u, eb, n, m, d, e, qc) })
	if scalar {
		t.vput(d, 1)
	} else {
		t.vput(d, q)
	}
	if op == 0x01 || op == 0x05 || op == 0x09 || op == 0x0b || op == 0x16 {
		t.qcEnd(qc)
	}
	return true
}

// vmiscLanes translates the two-register instructions that lanes makes:
// CLS, CLZ, SADDLP and its kin of words, SADALP, UADALP, SUQADD, USQADD,
// SQABS, SQNEG, SQXTN, UQXTN, SQXTUN, and the comparisons with zero, ABS
// and NEG of scalars (twoMisc's rules).
func (t *wtr) vmiscLanes(inst uint32, scalar bool) bool {
	c := &t.C
	q, u, size, op := inst>>30&1, inst>>29&1 != 0, inst>>22&3, inst>>12&31
	eb := uint32(8) << size
	n, d := a64.Rn(inst), a64.Rd(inst)
	switch {
	case op == 0x12 || op == 0x14: // XTN, SQXTUN, SQXTN, UQXTN
		if size == 3 || op == 0x12 && !u {
			return false
		}
		t.ResetI32()
		qc := t.qcStart()
		elems, at := 64/int(eb), int(q)*64/int(eb)
		start := t.zeros
		if scalar {
			elems, at = 1, 0
		} else if q == 1 {
			start = func() { t.vget(d) }
		}
		t.lanes(eb, at, elems, start, func(e int) {
			signedIn := op == 0x12 || !u
			x := t.t0
			if eb == 32 && !signedIn {
				// The unsigned 64 bits, which i64 compares do not take
				// as they are.
				t.elem(n, e, 64, false)
				c.LocalTee(x)
				c.I64Const(int64(a64.Ones(32)))
				c.Op(w.I64GtU)
				t.qcOr(qc)
				c.I64Const(int64(a64.Ones(32)))
				c.LocalGet(x)
				c.LocalGet(x)
				c.I64Const(int64(a64.Ones(32)))
				c.Op(w.I64GtU)
				c.Select()
				return
			}
			t.elem(n, e, 2*eb, signedIn)
			c.LocalSet(x)
			switch {
			case eb == 32 && op == 0x12: // SQXTUN of 64 bits
				t.clamp(x, 0, int64(a64.Ones(32)), qc)
			default:
				t.sat(x, eb, op != 0x12 && !u, qc)
			}
		})
		t.vput(d, 1)
		t.qcEnd(qc)
		return true
	case scalar:
		switch op {
		case 0x03, 0x07:
		case 0x08, 0x09, 0x0b:
			if size != 3 {
				return false
			}
		case 0x0a:
			if size != 3 || u {
				return false
			}
		default:
			return false
		}
	case op == 0x04: // CLS, CLZ
		if size == 3 {
			return false
		}
	case op == 0x02 || op == 0x06: // SADDLP, SADALP and the unsigned
		if size == 3 || op == 0x02 && size != 2 {
			return false // the others are vmisc's
		}
	case op == 0x03 || op == 0x07:
		if size == 3 && q == 0 {
			return false
		}
	default:
		return false
	}
	elems := int(64 << q / eb)
	if scalar {
		elems = 1
	}
	t.ResetI32()
	qc := t.qcStart()
	x := t.t0
	if op == 0x03 && eb == 64 {
		// SUQADD, USQADD of 64 bits: the sum, or the bound of the range it
		// leaves.
		t.lanes(64, 0, elems, t.zeros, func(e int) {
			dl, nl, sat := t.t1, t.t2, t.TmpI32()
			t.elem(d, e, 64, false)
			c.LocalSet(dl)
			t.elem(n, e, 64, false)
			c.LocalSet(nl)
			if !u { // signed d, unsigned n: over the most
				c.LocalGet(nl)
				c.I64Const(math.MaxInt64)
				c.LocalGet(dl)
				c.Op(w.I64Sub, w.I64GtU)
				c.LocalSet(sat)
				c.I64Const(math.MaxInt64)
			} else { // unsigned d, signed n: over the most, or under zero
				c.LocalGet(nl)
				c.I64Const(0)
				c.Op(w.I64GeS)
				c.LocalGet(nl)
				c.LocalGet(dl)
				c.I64Const(-1)
				c.Op(w.I64Xor, w.I64GtU, w.I32And)
				c.LocalGet(nl)
				c.I64Const(0)
				c.Op(w.I64LtS)
				c.LocalGet(dl)
				c.I64Const(0)
				c.LocalGet(nl)
				c.Op(w.I64Sub, w.I64LtU, w.I32And, w.I32Or)
				c.LocalSet(sat)
				c.I64Const(0)
				c.I64Const(-1)
				c.LocalGet(nl)
				c.I64Const(0)
				c.Op(w.I64LtS)
				c.Select()
			}
			c.LocalGet(dl)
			c.LocalGet(nl)
			c.Op(w.I64Add)
			c.LocalGet(sat)
			c.Select()
			c.LocalGet(sat)
			t.qcOr(qc)
		})
		if scalar {
			t.vput(d, 1)
		} else {
			t.vput(d, q)
		}
		t.qcEnd(qc)
		return true
	}
	if op == 0x02 || op == 0x06 {
		t.lanes(2*eb, 0, elems/2, t.zeros, func(e int) {
			t.elem(n, 2*e, eb, !u)
			t.elem(n, 2*e+1, eb, !u)
			c.Op(w.I64Add)
			if op == 0x06 {
				t.elem(d, e, 2*eb, false)
				c.Op(w.I64Add)
			}
		})
		t.vput(d, q)
		return true
	}
	t.lanes(eb, 0, elems, t.zeros, func(e int) {
		switch op {
		case 0x04: // CLS, CLZ
			t.elem(n, e, eb, false)
			if !u {
				// The bits after the sign that equal it.
				c.LocalTee(x)
				c.I64Const(1)
				c.Op(w.I64ShrU)
				c.LocalGet(x)
				c.Op(w.I64Xor)
				c.I64Const(int64(a64.Ones(eb - 1)))
				c.Op(w.I64And)
				c.Op(w.I64Clz)
				c.I64Const(int64(64 - eb + 1))
				c.Op(w.I64Sub)
				return
			}
			c.Op(w.I64Clz)
			c.I64Const(int64(64 - eb))
			c.Op(w.I64Sub)
		case 0x03: // SUQADD, USQADD
			t.elem(d, e, eb, !u)
			t.elem(n, e, eb, u)
			c.Op(w.I64Add)
			c.LocalSet(x)
			t.sat(x, eb, !u, qc)
		case 0x07: // SQABS, SQNEG
			t.elem(n, e, eb, true)
			c.LocalSet(x)
			if !u {
				c.I64Const(0)
				c.LocalGet(x)
				c.Op(w.I64Sub)
				c.LocalGet(x)
				c.LocalGet(x)
				c.I64Const(0)
				c.Op(w.I64LtS)
				c.Select()
			} else {
				c.I64Const(0)
				c.LocalGet(x)
				c.Op(w.I64Sub)
			}
			if eb == 64 {
				// Only the least number does not fit: its negation is it.
				c.LocalSet(x)
				c.LocalGet(x)
				c.I64Const(-1 << 63)
				c.Op(w.I64Eq)
				t.qcOr(qc)
				c.I64Const(1<<63 - 1)
				c.LocalGet(x)
				c.LocalGet(x)
				c.I64Const(-1 << 63)
				c.Op(w.I64Eq)
				c.Select()
				return
			}
			c.LocalSet(x)
			t.satS(x, eb, qc)
		case 0x08, 0x09, 0x0a: // the comparisons with zero
			t.elem(n, e, eb, true)
			c.I64Const(0)
			switch {
			case op == 0x08 && u:
				c.Op(w.I64GeS)
			case op == 0x08:
				c.Op(w.I64GtS)
			case op == 0x09 && u:
				c.Op(w.I64LeS)
			case op == 0x09:
				c.Op(w.I64Eq)
			default:
				c.Op(w.I64LtS)
			}
			c.Op(w.I64ExtendI32U)
			c.I64Const(-1)
			c.Op(w.I64Mul)
		case 0x0b: // ABS, NEG
			t.elem(n, e, eb, true)
			c.LocalSet(x)
			c.I64Const(0)
			c.LocalGet(x)
			c.Op(w.I64Sub)
			if !u {
				c.LocalGet(x)
				c.LocalGet(x)
				c.I64Const(0)
				c.Op(w.I64LtS)
				c.Select()
			}
		}
	})
	if scalar {
		t.vput(d, 1)
	} else {
		t.vput(d, q)
	}
	if op == 0x03 || op == 0x07 {
		t.qcEnd(qc)
	}
	return true
}

// vdiff translates the AdvSIMD instructions of three registers of
// different sizes (threeDifferent) but PMULL: with WebAssembly's extending
// arithmetic, and the saturating ones element by element.
func (t *wtr) vdiff(inst uint32, scalar bool) bool {
	c := &t.C
	q, u, size, op := inst>>30&1, inst>>29&1, inst>>22&3, inst>>12&15
	saturating := op == 9 || op == 11 || op == 13
	switch {
	case scalar || saturating:
		if !saturating || u == 1 || size == 0 || size == 3 {
			return false
		}
	case op == 14: // PMULL
		if u == 1 || size == 1 || size == 2 || size == 3 && t.isa&a64.IsaPMULL == 0 {
			return false
		}
		t.pmull(a64.Rn(inst), a64.Rm(inst), a64.Rd(inst), q, size)
		return true
	case op == 15, size == 3:
		return false
	}
	n, m, d := a64.Rn(inst), a64.Rm(inst), a64.Rd(inst)
	eb := uint32(8) << size
	if saturating {
		// SQDMLAL, SQDMLSL, SQDMULL: 2*a*b, saturated, and the sum.
		elems, half := 64/int(eb), int(q)*64/int(eb)
		if scalar {
			elems, half = 1, 0
		}
		t.ResetI32()
		qc := t.qcStart()
		t.lanes(2*eb, 0, elems, t.zeros, func(e int) {
			t.doublingLong(n, m, half+e, half+e, eb, qc)
			if op != 13 {
				t.accumulateSat(d, e, 2*eb, op == 11, qc)
			}
		})
		t.vput(d, 1)
		t.qcEnd(qc)
		return true
	}
	wide := func(r uint32, signed bool) {
		t.vget(r)
		c.SIMD(w.VExtend[size+1] + q + 2*boolU32(!signed))
	}
	switch op {
	case 4, 6: // ADDHN, SUBHN, RADDHN, RSUBHN: the high halves of the sums
		t.vget(n)
		t.vget(m)
		if op == 4 {
			c.SIMD(w.VAdd[size+1])
		} else {
			c.SIMD(w.VSub[size+1])
		}
		if u == 1 {
			c.V128Const(splatBytes(1<<(eb-1), 2*eb))
			c.SIMD(w.VAdd[size+1])
		}
		c.I32Const(int32(eb))
		c.SIMD(w.VShrU[size+1])
		t.narrow(d, q, size)
		return true
	case 5, 7: // SABAL, SABDL and the unsigned: |a - b| < 2^eb
		t.vget(n)
		t.vget(m)
		a, b := t.TmpV(0), t.TmpV(2)
		c.LocalSet(b)
		c.LocalTee(a)
		c.LocalGet(b)
		c.SIMD([2][4]uint32{w.VMaxS, w.VMaxU}[u][size])
		c.LocalGet(a)
		c.LocalGet(b)
		c.SIMD([2][4]uint32{w.VMinS, w.VMinU}[u][size])
		c.SIMD(w.VSub[size])
		c.SIMD(w.VExtend[size+1] + q + 2) // unsigned
		if op == 5 {
			t.vget(d)
			c.SIMD(w.VAdd[size+1])
		}
	case 8, 10, 12: // SMLAL, SMLSL, SMULL and the unsigned
		t.vget(n)
		t.vget(m)
		c.SIMD(w.VExtMul[size+1] + q + 2*u)
		if op != 12 {
			p := t.TmpV(0)
			c.LocalSet(p)
			t.vget(d)
			c.LocalGet(p)
			if op == 8 {
				c.SIMD(w.VAdd[size+1])
			} else {
				c.SIMD(w.VSub[size+1])
			}
		}
	default: // SADDL, SADDW, SSUBL, SSUBW and the unsigned
		if op == 1 || op == 3 {
			t.vget(n)
		} else {
			wide(n, u == 0)
		}
		wide(m, u == 0)
		if op < 2 {
			c.SIMD(w.VAdd[size+1])
		} else {
			c.SIMD(w.VSub[size+1])
		}
	}
	t.vput(d, 1)
	return true
}

func boolU32(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// splatBytes is the vector of the element v of eb bits.
func splatBytes(v uint64, eb uint32) (b [16]byte) {
	for k := 0; k < 16; k += int(eb / 8) {
		for j := range int(eb / 8) {
			b[k+j] = byte(v >> (8 * j))
		}
	}
	return b
}

// doublingLong pushes 2*a*b of element ea of Vn and eb of Vm, of eb bits,
// saturated to 2*eb (only the least number squared does not fit).
func (t *wtr) doublingLong(n, m uint32, ea, emb int, eb uint32, q uint32) {
	c := &t.C
	x := t.t0
	t.elem(n, ea, eb, true)
	t.elem(m, emb, eb, true)
	c.Op(w.I64Mul)
	c.LocalSet(x)
	if eb == 16 {
		c.LocalGet(x)
		c.I64Const(1)
		c.Op(w.I64Shl)
		c.LocalSet(x)
		t.satS(x, 32, q)
		return
	}
	// 2*x overflows 64 bits only for x = 2^62.
	c.LocalGet(x)
	c.I64Const(1 << 62)
	c.Op(w.I64Eq)
	t.qcOr(q)
	c.I64Const(1<<63 - 1)
	c.LocalGet(x)
	c.I64Const(1)
	c.Op(w.I64Shl)
	c.LocalGet(x)
	c.I64Const(1 << 62)
	c.Op(w.I64Eq)
	c.Select()
}

// accumulateSat pushes element e of wb bits of Vd plus (or less, if sub)
// the i64 on the stack, saturated signed.
func (t *wtr) accumulateSat(d uint32, e int, wb uint32, sub bool, q uint32) {
	c := &t.C
	p, acc := t.t1, t.t2
	c.LocalSet(p)
	t.elem(d, e, wb, true)
	c.LocalSet(acc)
	if wb == 64 {
		t.qadd64(acc, p, true, sub, q)
		return
	}
	c.LocalGet(acc)
	c.LocalGet(p)
	if sub {
		c.Op(w.I64Sub)
	} else {
		c.Op(w.I64Add)
	}
	c.LocalSet(acc)
	t.satS(acc, wb, q)
}

// vbyElem translates the AdvSIMD integer instructions of a vector and an
// element (byElement): MUL, MLA, MLS and the long ones with WebAssembly's
// SIMD, the saturating ones element by element.
func (t *wtr) vbyElem(inst uint32, scalar bool) bool {
	c := &t.C
	q, u, size, op := inst>>30&1, inst>>29&1, inst>>22&3, inst>>12&15
	l, m1, h := inst>>21&1, inst>>20&1, inst>>11&1
	key := u<<4 | op
	switch key {
	case 0x10, 0x14, 0x08, 0x02, 0x12, 0x06, 0x16, 0x0a, 0x1a:
		if scalar {
			return false
		}
	case 0x03, 0x07, 0x0b, 0x0c, 0x0d:
	case 0x1d, 0x1f:
		if t.isa&a64.IsaRDM == 0 {
			return false
		}
	case 0x0e, 0x1e: // SDOT, UDOT
		if scalar || size != 2 || t.isa&a64.IsaDotProd == 0 {
			return false
		}
		var lanes [16]byte
		for k := range lanes {
			lanes[k] = byte(4*(h<<1|l) + uint32(k%4))
		}
		mr := a64.Rm(inst)
		t.dot(a64.Rn(inst), func() { t.vshuffle(mr, mr, lanes) }, a64.Rd(inst), q, u)
		return true
	default:
		return false
	}
	var index uint32
	mreg := a64.Rm(inst)
	switch size {
	case 1:
		index, mreg = h<<2|l<<1|m1, mreg&15
	case 2:
		index = h<<1 | l
	default:
		return false
	}
	eb := uint32(8) << size
	n, d := a64.Rn(inst), a64.Rd(inst)
	// The element of Vm, in every lane.
	spl := func() {
		var lanes [16]byte
		bytes := int(eb / 8)
		for k := range lanes {
			lanes[k] = byte(int(index)*bytes + k%bytes)
		}
		t.vshuffle(mreg, mreg, lanes)
	}
	switch op {
	case 0, 4, 8: // MLA, MLS, MUL
		t.vget(n)
		spl()
		c.SIMD(w.VMul[size])
		if op != 8 {
			p := t.TmpV(0)
			c.LocalSet(p)
			t.vget(d)
			c.LocalGet(p)
			if op == 0 {
				c.SIMD(w.VAdd[size])
			} else {
				c.SIMD(w.VSub[size])
			}
		}
		t.vput(d, q)
		return true
	case 2, 6, 10: // SMLAL, SMLSL, SMULL and the unsigned
		t.vget(n)
		spl()
		c.SIMD(w.VExtMul[size+1] + q + 2*u)
		if op != 10 {
			p := t.TmpV(0)
			c.LocalSet(p)
			t.vget(d)
			c.LocalGet(p)
			if op == 2 {
				c.SIMD(w.VAdd[size+1])
			} else {
				c.SIMD(w.VSub[size+1])
			}
		}
		t.vput(d, 1)
		return true
	}
	t.ResetI32()
	qc := t.qcStart()
	switch op {
	case 12, 13, 15: // SQDMULH, SQRDMULH, SQRDMLAH, SQRDMLSH
		elems := int(64 << q / eb)
		if scalar {
			elems = 1
		}
		t.lanes(eb, 0, elems, t.zeros, func(e int) {
			a, b := t.t0, t.t1
			t.elem(n, e, eb, true)
			c.LocalSet(a)
			t.elem(mreg, int(index), eb, true)
			c.LocalSet(b)
			if op == 12 || op == 13 && u == 0 {
				t.doublingHigh(a, b, eb, op == 13, qc)
				return
			}
			c.LocalGet(a)
			c.LocalGet(b)
			c.Op(w.I64Mul)
			t.rdmlah(d, e, eb, op == 15, qc)
		})
		if scalar {
			t.vput(d, 1)
		} else {
			t.vput(d, q)
		}
	default: // SQDMLAL, SQDMLSL, SQDMULL
		elems, half := 64/int(eb), int(q)*64/int(eb)
		if scalar {
			elems, half = 1, 0
		}
		t.lanes(2*eb, 0, elems, t.zeros, func(e int) {
			t.doublingLong(n, mreg, half+e, int(index), eb, qc)
			if op != 11 {
				t.accumulateSat(d, e, 2*eb, op == 7, qc)
			}
		})
		t.vput(d, 1)
	}
	t.qcEnd(qc)
	return true
}

// vshiftLanes translates the shifts by an immediate that vshift leaves:
// SRSHR, URSHR, SRSRA, URSRA, SRI, SLI with WebAssembly's SIMD, and the
// saturating ones, those that narrow, and those of scalars element by
// element (shiftImmediate's rules).
func (t *wtr) vshiftLanes(inst uint32, scalar bool) bool {
	c := &t.C
	q, u, immh, op := inst>>30&1, inst>>29&1, inst>>19&15, inst>>11&31
	immhb := inst >> 16 & 127
	size := uint32(31 - bits.LeadingZeros32(immh))
	eb := uint32(8) << size
	right, left := 2*eb-immhb, immhb-eb
	n, d := a64.Rn(inst), a64.Rd(inst)
	elems := int(64 << q / eb)
	if scalar {
		elems = 1
	}
	switch op {
	case 0x00, 0x02, 0x04, 0x06, 0x08, 0x0a, 0x0c, 0x0e:
		switch {
		case scalar && eb != 64 && op < 0x0c, !scalar && eb == 64 && q == 0:
			return false
		case (op == 0x08 || op == 0x0c) && u == 0:
			return false
		}
	case 0x10, 0x11, 0x12, 0x13:
		if eb == 64 || scalar && op < 0x12 && u == 0 {
			return false
		}
	case 0x1c, 0x1f:
		return t.fixedVec(inst, scalar, eb, right)
	default:
		return false
	}
	t.ResetI32()
	qc := t.qcStart()
	x, k := t.t0, t.t1
	switch op {
	case 0x10, 0x11, 0x12, 0x13: // the narrowing ones: of 2*eb bits
		at := int(q) * 64 / int(eb)
		elems = 64 / int(eb)
		start := t.zeros
		if scalar {
			elems, at = 1, 0
		} else if q == 1 {
			start = func() { t.vget(d) }
		}
		round := op&1 != 0
		t.lanes(eb, at, elems, start, func(e int) {
			signed := op >= 0x12 && u == 0 || op < 0x12 && u == 1
			t.elem(n, e, 2*eb, false)
			c.LocalSet(x)
			c.I64Const(int64(right))
			c.LocalSet(k)
			t.shiftRightBy(x, k, 2*eb, signed, round)
			c.LocalSet(x)
			switch {
			case op < 0x12 && u == 0: // SHRN, RSHRN
				c.LocalGet(x)
			case op < 0x12: // SQSHRUN, SQRSHRUN
				t.satU(x, eb, qc)
			case u == 1: // UQSHRN, UQRSHRN: of an unsigned value
				if 2*eb == 64 {
					c.LocalGet(x)
					c.I64Const(int64(a64.Ones(eb)))
					c.Op(w.I64GtU)
					t.qcOr(qc)
					c.I64Const(int64(a64.Ones(eb)))
					c.LocalGet(x)
					c.LocalGet(x)
					c.I64Const(int64(a64.Ones(eb)))
					c.Op(w.I64GtU)
					c.Select()
				} else {
					t.satU(x, eb, qc)
				}
			default: // SQSHRN, SQRSHRN
				t.satS(x, eb, qc)
			}
		})
		t.vput(d, 1)
		t.qcEnd(qc)
		return true
	}
	t.lanes(eb, 0, elems, t.zeros, func(e int) {
		t.elem(n, e, eb, false)
		c.LocalSet(x)
		switch op {
		case 0x08: // SRI
			keep := a64.Ones(eb) &^ (a64.Ones(eb) >> right)
			t.elem(d, e, eb, false)
			c.I64Const(int64(keep))
			c.Op(w.I64And)
			c.I64Const(int64(right))
			c.LocalSet(k)
			t.shiftRightBy(x, k, eb, false, false)
			c.Op(w.I64Or)
		case 0x0a: // SHL, SLI
			c.LocalGet(x)
			c.I64Const(int64(left))
			c.Op(w.I64Shl)
			if u == 1 {
				t.elem(d, e, eb, false)
				c.I64Const(int64(a64.Ones(left)))
				c.Op(w.I64And, w.I64Or)
			}
		case 0x0c, 0x0e: // SQSHLU, SQSHL, UQSHL
			c.I64Const(int64(left))
			c.LocalSet(k)
			in, out := op == 0x0c || u == 0, op == 0x0e && u == 0
			t.shiftLeftSat(x, k, eb, in, out, qc, func() { c.I32Const(1) })
		default: // SSHR, SSRA, SRSHR, SRSRA and the unsigned
			c.I64Const(int64(right))
			c.LocalSet(k)
			t.shiftRightBy(x, k, eb, u == 0, op&4 != 0)
			if op&2 != 0 {
				t.elem(d, e, eb, false)
				c.Op(w.I64Add)
			}
		}
		t.maskTo(eb)
	})
	if scalar {
		t.vput(d, 1)
	} else {
		t.vput(d, q)
	}
	if op >= 0x0c {
		t.qcEnd(qc)
	}
	return true
}

// insElement translates INS (element): element imm4>>size of Vn to element
// index of Vd.
func (t *wtr) insElement(inst uint32) bool {
	c := &t.C
	imm5, imm4 := inst>>16&31, inst>>11&15
	size := uint32(bits.TrailingZeros32(imm5))
	if size > 3 || inst>>30&1 == 0 {
		return false
	}
	bytes := uint32(1) << size
	c.LocalGet(lRegs)
	c.LocalGet(lRegs)
	c.Mem(loadOp(int(bytes), extZero), 0, 0, vOff(a64.Rn(inst))+(imm4>>size)*bytes)
	c.Mem(storeOp(int(bytes)), 0, 0, vOff(a64.Rd(inst))+(imm5>>(size+1))*bytes)
	return true
}

// scalarCopy translates DUP (element) to a scalar: element index of Vn,
// with zeros above.
func (t *wtr) scalarCopy(inst uint32) bool {
	c := &t.C
	imm5 := inst >> 16 & 31
	size := uint32(bits.TrailingZeros32(imm5))
	if size > 3 || inst>>29&1 != 0 || inst>>11&15 != 0 {
		return false
	}
	bytes := uint32(1) << size
	t.putV(a64.Rd(inst), 0, func() {
		c.LocalGet(lRegs)
		c.Mem(loadOp(int(bytes), extZero), 0, 0, vOff(a64.Rn(inst))+(imm5>>(size+1))*bytes)
	}, nil)
	return true
}

// vscalar translates the AdvSIMD instructions of scalars that it takes,
// as advSIMDScalar decodes them.
func (t *wtr) vscalar(inst uint32) bool {
	switch {
	case inst>>24&1 != 0:
		switch {
		case inst>>10&1 == 0:
			return t.vbyElem(inst, true) || t.fpByElem(inst, true)
		case inst>>23&1 != 0, inst>>19&15 == 0:
			return false
		}
		return t.vshiftLanes(inst, true)
	case inst>>21&1 != 0:
		switch inst >> 10 & 3 {
		case 0:
			return t.vdiff(inst, true)
		case 1, 3:
			return t.vsameLanes(inst, true) || t.fpSame(inst, true)
		}
		switch inst >> 17 & 15 {
		case 0:
			return t.vmiscLanes(inst, true) || t.fpMisc(inst, true)
		case 8:
			return t.fpPairScalar(inst)
		case 12:
			return t.fpMiscHalf(inst, true)
		}
		return false
	case inst>>10&1 != 0 && inst>>15&1 != 0:
		return t.vextension(inst, true)
	case inst>>10&1 != 0 && inst>>21&3 == 2 && inst>>14&3 == 0:
		return t.fpSameHalf(inst, true)
	case inst>>10&1 != 0 && inst>>21&7 == 0:
		return t.scalarCopy(inst)
	}
	return false
}

// vextension translates SQRDMLAH and SQRDMLSH, of vectors and scalars,
// and SDOT and UDOT (threeExtension).
func (t *wtr) vextension(inst uint32, scalar bool) bool {
	c := &t.C
	q, u, size, op := inst>>30&1, inst>>29&1, inst>>22&3, inst>>11&15
	n, m, d := a64.Rn(inst), a64.Rm(inst), a64.Rd(inst)
	switch {
	case u == 1 && op < 2: // SQRDMLAH, SQRDMLSH
		if t.isa&a64.IsaRDM == 0 || size == 0 || size == 3 {
			return false
		}
		eb := uint32(8) << size
		elems := int(64 << q / eb)
		if scalar {
			elems = 1
		}
		t.ResetI32()
		qc := t.qcStart()
		t.lanes(eb, 0, elems, t.zeros, func(e int) {
			t.elem(n, e, eb, true)
			t.elem(m, e, eb, true)
			c.Op(w.I64Mul)
			t.rdmlah(d, e, eb, op == 1, qc)
		})
		if scalar {
			t.vput(d, 1)
		} else {
			t.vput(d, q)
		}
		t.qcEnd(qc)
		return true
	case scalar:
		return false
	case op == 2: // SDOT, UDOT
		if t.isa&a64.IsaDotProd == 0 || size != 2 {
			return false
		}
		t.dot(n, func() { t.vget(m) }, d, q, u)
		return true
	case u == 1 && (op&12 == 8 || op&13 == 12): // FCMLA, FCADD
		return t.complexFP(inst, false)
	}
	return false
}

// rdmlah pushes element e of eb bits of Vd plus (or less, if sub) the high
// half of twice the product on the stack, rounded and saturated: of the
// interpreter's doublingHigh with an accumulator.
func (t *wtr) rdmlah(d uint32, e int, eb uint32, sub bool, q uint32) {
	c := &t.C
	x := t.t0
	if sub {
		c.I64Const(-1)
		c.Op(w.I64Mul)
	}
	c.I64Const(1 << (eb - 2))
	c.Op(w.I64Add)
	c.I64Const(int64(eb - 1))
	c.Op(w.I64ShrS)
	t.elem(d, e, eb, true)
	c.Op(w.I64Add)
	c.LocalSet(x)
	t.satS(x, eb, q)
}

// dot writes to Vd the sums of the products of the bytes of Vn and of the
// vector that mv pushes, four to a 32-bit lane, added to Vd's: SDOT, UDOT.
func (t *wtr) dot(n uint32, mv func(), d, q, u uint32) {
	c := &t.C
	a, b := t.TmpV(0), t.TmpV(2)
	t.vget(n)
	c.LocalSet(a)
	mv()
	c.LocalSet(b)
	// The products as 16-bit lanes, low and high halves, and their sums
	// in pairs as 32-bit lanes.
	for half := range uint32(2) {
		c.LocalGet(a)
		c.LocalGet(b)
		c.SIMD(w.VExtMul[1] + half + 2*u)
		c.SIMD(w.VPairs[2] + u)
	}
	l := t.TmpV(4)
	h := t.TmpV(5)
	c.LocalSet(h)
	c.LocalSet(l)
	var evens, odds [16]byte
	for k := range 4 {
		for j := range 4 {
			evens[4*k+j] = byte(8*k + j)
			odds[4*k+j] = byte(8*k + 4 + j)
		}
	}
	c.LocalGet(l)
	c.LocalGet(h)
	c.Shuffle(evens)
	c.LocalGet(l)
	c.LocalGet(h)
	c.Shuffle(odds)
	c.SIMD(w.VAdd[2])
	t.vget(d)
	c.SIMD(w.VAdd[2])
	t.vput(d, q)
}

// clmul8 pushes the carry-less products of the lanes of eb bits (8 or 16)
// of the vectors in locals a and b, whose factors are of 8 bits: for each
// bit k of b, a shifted by k where the bit is set.
func (t *wtr) clmul8(a, b uint32, size uint32) {
	c := &t.C
	eb := int32(8) << size
	c.V128Const([16]byte{})
	for k := range int32(8) {
		c.LocalGet(a)
		c.I32Const(k)
		c.SIMD(w.VShl[size])
		// All ones where bit k of b is set.
		c.LocalGet(b)
		c.I32Const(eb - 1 - k)
		c.SIMD(w.VShl[size])
		c.I32Const(eb - 1)
		c.SIMD(w.VShrS[size])
		c.SIMD(w.V128And)
		c.SIMD(w.V128Xor)
	}
}

// pmull translates PMULL and PMULL2: of bytes, or of the 64-bit halves q.
func (t *wtr) pmull(n, m, d, q, size uint32) {
	c := &t.C
	if size == 0 {
		a, b := t.TmpV(0), t.TmpV(2)
		for k, r := range [2]uint32{n, m} {
			t.vget(r)
			c.SIMD(w.VExtend[1] + q + 2)
			c.LocalSet([2]uint32{a, b}[k])
		}
		t.clmul8(a, b, 1)
		t.vput(d, 1)
		return
	}
	// A loop of the 64 bits of b: lo and hi of the product.
	a, b, lo, hi, k := t.t0, t.t1, t.t2, t.t3, t.base
	t.vHalf(n, q)
	c.LocalSet(a)
	t.vHalf(m, q)
	c.LocalSet(b)
	for _, l := range []uint32{lo, hi, k} {
		c.I64Const(0)
		c.LocalSet(l)
	}
	mask := t.va
	c.Loop(w.Void)
	c.I64Const(0)
	c.LocalGet(b)
	c.LocalGet(k)
	c.Op(w.I64ShrU)
	c.I64Const(1)
	c.Op(w.I64And, w.I64Sub)
	c.LocalSet(mask)
	c.LocalGet(lo)
	c.LocalGet(a)
	c.LocalGet(k)
	c.Op(w.I64Shl)
	c.LocalGet(mask)
	c.Op(w.I64And, w.I64Xor)
	c.LocalSet(lo)
	// a >> (64-k), as (a >> 1) >> (63-k), which is 0 for k 0.
	c.LocalGet(hi)
	c.LocalGet(a)
	c.I64Const(1)
	c.Op(w.I64ShrU)
	c.I64Const(63)
	c.LocalGet(k)
	c.Op(w.I64Sub, w.I64ShrU)
	c.LocalGet(mask)
	c.Op(w.I64And, w.I64Xor)
	c.LocalSet(hi)
	c.LocalGet(k)
	c.I64Const(1)
	c.Op(w.I64Add)
	c.LocalTee(k)
	c.I64Const(64)
	c.Op(w.I64LtU)
	c.BrIf(0)
	c.End()
	t.putV(d, 1, func() { c.LocalGet(lo) }, func() { c.LocalGet(hi) })
}
