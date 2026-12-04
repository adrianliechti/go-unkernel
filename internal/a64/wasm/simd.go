package wasm

import (
	"math/bits"

	"github.com/adrianliechti/roomette/internal/a64"
	w "github.com/adrianliechti/roomette/internal/wasm"
)

// The AdvSIMD and floating-point instructions that the translator to
// WebAssembly takes: those that only move bits, which compiled code and
// the C library's memset and memcpy use for plain data. They work on the V
// registers where kw_regs has them.

// vOff is where V register n is in struct kw_regs.
func vOff(n uint32) uint32 { return a64.RegV + 16*n }

// vHalf pushes the low (0) or high (1) 64 bits of Vn.
func (t *wtr) vHalf(n, half uint32) {
	t.C.LocalGet(lRegs)
	t.C.Mem(w.I64Load, 0, 3, vOff(n)+8*half)
}

// putV writes Vd from the halves that lo and hi push; with q 0 the high
// half is zero.
func (t *wtr) putV(d, q uint32, lo, hi func()) {
	c := &t.C
	c.LocalGet(lRegs)
	lo()
	c.Mem(w.I64Store, 0, 3, vOff(d))
	c.LocalGet(lRegs)
	if q == 0 {
		c.I64Const(0)
	} else {
		hi()
	}
	c.Mem(w.I64Store, 0, 3, vOff(d)+8)
}

func (t *wtr) putVConst(d, q uint32, v uint64) {
	k := func() { t.C.I64Const(int64(v)) }
	t.putV(d, q, k, k)
}

// splat replicates the element of 8<<size bits in the i64 on the stack
// across 64 bits.
func (t *wtr) splat(size uint32) {
	c := &t.C
	if size == 3 {
		return
	}
	c.I64Const(int64(a64.Ones(8 << size)))
	c.Op(w.I64And)
	c.I64Const(int64(a64.Replicate(1, 8<<size, 64)))
	c.Op(w.I64Mul)
}

func (t *wtr) simd(inst uint32) bool {
	t.half = false
	switch {
	case inst&0xff3e0c00 == 0x4e280800:
		return t.aes(inst)
	case inst&0xbfe08400 == 0x0e000400:
		return t.copyElement(inst)
	case inst&0x9ff80400 == 0x0f000400:
		return t.modifiedImmediate(inst)
	case inst&0x9f20fc00 == 0x0e201c00:
		return t.vectorLogic(inst)
	case inst&0xff208c00 == 0x5e000000, inst&0xff3e0c00 == 0x5e280800:
		return t.sha(inst)
	case inst&0xfffffc00 == 0x5ef1b800:
		return t.vpair(inst)
	case inst>>31 == 0 && inst>>28&1 == 0:
		return t.vint(inst)
	case inst>>28 == 5 || inst>>28 == 7:
		return t.vscalar(inst)
	case inst>>28 == 0xc:
		return t.cryptoWide(inst)
	}
	return t.fmov(inst) || inst>>28&1 == 1 && inst>>30&1 == 0 && t.fpScalar(inst)
}

// copyElement translates DUP, INS (general), SMOV and UMOV.
func (t *wtr) copyElement(inst uint32) bool {
	c := &t.C
	q, imm4, imm5 := inst>>30&1, inst>>11&15, inst>>16&31
	size := uint32(bits.TrailingZeros32(imm5))
	if size > 3 {
		return false
	}
	bytes := uint32(1) << size
	at := vOff(a64.Rn(inst)) + (imm5>>(size+1))*bytes
	switch imm4 {
	case 0, 1: // DUP (element), DUP (general)
		if size == 3 && q == 0 {
			return false
		}
		if imm4 == 1 {
			t.gx(a64.Rn(inst))
		} else {
			c.LocalGet(lRegs)
			c.Mem(loadOp(int(bytes), extZero), 0, 0, at)
		}
		t.splat(size)
		c.LocalSet(t.t0)
		v := func() { c.LocalGet(t.t0) }
		t.putV(a64.Rd(inst), q, v, v)
	case 3: // INS (general)
		if q == 0 {
			return false
		}
		c.LocalGet(lRegs)
		t.gx(a64.Rn(inst))
		c.Mem(storeOp(int(bytes)), 0, 0, vOff(a64.Rd(inst))+(imm5>>(size+1))*bytes)
	case 5: // SMOV
		if size >= 2+q {
			return false
		}
		c.LocalGet(lRegs)
		c.Mem(loadOp(int(bytes), extSign64), 0, 0, at)
		t.trunc(q)
		t.sx(a64.Rd(inst))
	case 7: // UMOV
		if size != 3*q && !(q == 0 && size < 3) {
			return false
		}
		c.LocalGet(lRegs)
		c.Mem(loadOp(int(bytes), extZero), 0, 0, at)
		t.sx(a64.Rd(inst))
	default:
		return false
	}
	return true
}

// modifiedImmediate translates MOVI, MVNI, ORR, BIC and FMOV of a
// constant.
func (t *wtr) modifiedImmediate(inst uint32) bool {
	q, op, cmode, o2 := inst>>30&1, inst>>29&1, inst>>12&15, inst>>11&1
	imm8 := inst>>16&7<<5 | inst>>5&31
	d := a64.Rd(inst)
	switch {
	case o2 == 1:
		if cmode != 15 || op != 0 || t.isa&a64.IsaFP16 == 0 {
			return false
		}
		t.putVConst(d, q, a64.Replicate(a64.ExpandFP(imm8, a64.FpHalf), 16, 64))
		return true
	case cmode == 15:
		if op == 0 {
			t.putVConst(d, q, a64.Replicate(a64.ExpandFP(imm8, a64.FpSingle), 32, 64))
			return true
		}
		if q == 0 {
			return false
		}
		t.putVConst(d, q, a64.ExpandFP(imm8, a64.FpDouble))
		return true
	}
	imm := a64.ExpandImm(op, cmode, imm8)
	switch {
	case cmode&9 == 1 || cmode&13 == 9: // ORR, BIC
		half := func(h uint32) func() {
			return func() {
				t.vHalf(d, h)
				if op == 0 {
					t.C.I64Const(int64(imm))
					t.C.Op(w.I64Or)
				} else {
					t.C.I64Const(int64(^imm))
					t.C.Op(w.I64And)
				}
			}
		}
		t.putV(d, q, half(0), half(1))
	case op == 1 && cmode < 14: // MVNI
		t.putVConst(d, q, ^imm)
	default:
		t.putVConst(d, q, imm)
	}
	return true
}

// vectorLogic translates AND, BIC, ORR, ORN, EOR, BSL, BIT and BIF.
func (t *wtr) vectorLogic(inst uint32) bool {
	c := &t.C
	q, u, opc := inst>>30&1, inst>>29&1, inst>>22&3
	n, m, d := a64.Rn(inst), a64.Rm(inst), a64.Rd(inst)
	for h := range uint32(2) {
		if h == 1 && q == 0 {
			break
		}
		switch u<<2 | opc {
		case 0, 1, 2, 3, 4: // AND, BIC, ORR, ORN, EOR
			t.vHalf(n, h)
			t.vHalf(m, h)
			if opc&1 != 0 && u == 0 {
				c.I64Const(-1)
				c.Op(w.I64Xor)
			}
			c.Op([5]byte{w.I64And, w.I64And, w.I64Or, w.I64Or, w.I64Xor}[u<<2|opc])
		case 5: // BSL: m ^ ((m ^ n) & d)
			t.vHalf(m, h)
			t.vHalf(m, h)
			t.vHalf(n, h)
			c.Op(w.I64Xor)
			t.vHalf(d, h)
			c.Op(w.I64And, w.I64Xor)
		case 6, 7: // BIT: d ^ ((d ^ n) & m), BIF: with ^m
			t.vHalf(d, h)
			t.vHalf(d, h)
			t.vHalf(n, h)
			c.Op(w.I64Xor)
			t.vHalf(m, h)
			if opc == 3 {
				c.I64Const(-1)
				c.Op(w.I64Xor)
			}
			c.Op(w.I64And, w.I64Xor)
		}
		c.LocalSet([2]uint32{t.t0, t.t1}[h])
	}
	t.putV(d, q, func() { c.LocalGet(t.t0) }, func() { c.LocalGet(t.t1) })
	return true
}

// fmov translates FMOV between general and floating-point registers, and
// between floating-point registers.
func (t *wtr) fmov(inst uint32) bool {
	c := &t.C
	n, d := a64.Rn(inst), a64.Rd(inst)
	switch inst & 0xfffffc00 {
	case 0x1e260000: // FMOV Wd, Sn
		c.LocalGet(lRegs)
		c.Mem(w.I64Load32U, 0, 2, vOff(n))
		t.sx(d)
	case 0x9e660000: // FMOV Xd, Dn
		t.vHalf(n, 0)
		t.sx(d)
	case 0x9eae0000: // FMOV Xd, Vn.D[1]
		t.vHalf(n, 1)
		t.sx(d)
	case 0x1e270000: // FMOV Sd, Wn
		t.putV(d, 0, func() { t.gx(n); t.trunc(0) }, nil)
	case 0x9e670000: // FMOV Dd, Xn
		t.putV(d, 0, func() { t.gx(n) }, nil)
	case 0x9eaf0000: // FMOV Vd.D[1], Xn
		c.LocalGet(lRegs)
		t.gx(n)
		c.Mem(w.I64Store, 0, 3, vOff(d)+8)
	case 0x1e204000: // FMOV Sd, Sn
		t.putV(d, 0, func() { c.LocalGet(lRegs); c.Mem(w.I64Load32U, 0, 2, vOff(n)) }, nil)
	case 0x1e604000: // FMOV Dd, Dn
		t.putV(d, 0, func() { t.vHalf(n, 0) }, nil)
	case 0x1ee60000, 0x9ee60000: // FMOV Wd, Hn; FMOV Xd, Hn
		if t.isa&a64.IsaFP16 == 0 {
			return false
		}
		c.LocalGet(lRegs)
		c.Mem(w.I64Load16U, 0, 1, vOff(n))
		t.sx(d)
	case 0x1ee70000, 0x9ee70000: // FMOV Hd, Wn; FMOV Hd, Xn
		if t.isa&a64.IsaFP16 == 0 {
			return false
		}
		t.putV(d, 0, func() { t.gx(n); c.I64Const(0xffff); c.Op(w.I64And) }, nil)
	case 0x1ee04000: // FMOV Hd, Hn
		if t.isa&a64.IsaFP16 == 0 {
			return false
		}
		t.putV(d, 0, func() { c.LocalGet(lRegs); c.Mem(w.I64Load16U, 0, 1, vOff(n)) }, nil)
	default:
		return false
	}
	return true
}
