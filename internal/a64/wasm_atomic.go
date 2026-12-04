package a64

import w "github.com/adrianliechti/roomette/internal/wasmgen"

// aligned leaves the block for the interpreter, which judges, if the address
// in va is not aligned to bytes.
func (t *wtr) aligned(bytes int) {
	if bytes == 1 {
		return
	}
	c := &t.c
	c.LocalGet(t.va)
	c.Op(w.I32WrapI64)
	c.I32Const(int32(bytes - 1))
	c.Op(w.I32And)
	c.If(w.Void)
	t.exitAt(t.i, wbHost)
	c.End()
}

// atomic translates the atomic memory operations of FEAT_LSE (LDADD, LDCLR,
// LDEOR, LDSET, the maxima and minima, and SWP) and LDAPR. The guest has
// one processor here, so an operation is a load and a store.
func (t *wtr) atomic(inst uint32) bool {
	c := &t.c
	bytes := 1 << (inst >> 30)
	o3, opc := inst>>15&1, inst>>12&7
	n, rs, rt := rn(inst), rm(inst), rd(inst)
	ldapr := o3 == 1 && opc == 4
	switch {
	case ldapr:
		if inst>>22&3 != 2 || rs != 31 || t.isa&isaLRCPC == 0 {
			return false
		}
	case t.isa&isaLSE == 0, o3 == 1 && opc != 0:
		return false
	}
	t.gsp(n)
	c.LocalSet(t.va)
	t.aligned(bytes)
	t.host(bytes, !ldapr)
	if ldapr {
		c.Mem(loadOp(bytes, extZero), 0, 0, 0)
		t.sx(rt)
		return true
	}
	c.LocalSet(t.h)
	c.LocalGet(t.h)
	c.Mem(loadOp(bytes, extZero), 0, 0, 0)
	c.LocalSet(t.t0)
	t.gx(rs)
	if bytes < 8 {
		c.I64Const(int64(1)<<(8*bytes) - 1)
		c.Op(w.I64And)
	}
	c.LocalSet(t.t1)
	c.LocalGet(t.h)
	// What goes to memory: Rs is t1, the old value t0.
	minMax := func(less byte, signed bool) {
		ext := func(l uint32) {
			c.LocalGet(l)
			if signed {
				switch bytes {
				case 1:
					c.Op(w.I64Extend8S)
				case 2:
					c.Op(w.I64Extend16S)
				case 4:
					c.Op(w.I64Extend32S)
				}
			}
		}
		// The greater (or the lesser) of the two.
		c.LocalGet(t.t1)
		c.LocalGet(t.t0)
		ext(t.t1)
		ext(t.t0)
		c.Op(less)
		c.Select()
	}
	switch {
	case o3 == 1: // SWP
		c.LocalGet(t.t1)
	case opc == 0: // LDADD
		c.LocalGet(t.t0)
		c.LocalGet(t.t1)
		c.Op(w.I64Add)
	case opc == 1: // LDCLR
		c.LocalGet(t.t0)
		c.LocalGet(t.t1)
		c.I64Const(-1)
		c.Op(w.I64Xor, w.I64And)
	case opc == 2: // LDEOR
		c.LocalGet(t.t0)
		c.LocalGet(t.t1)
		c.Op(w.I64Xor)
	case opc == 3: // LDSET
		c.LocalGet(t.t0)
		c.LocalGet(t.t1)
		c.Op(w.I64Or)
	case opc == 4: // LDSMAX
		minMax(w.I64GtS, true)
	case opc == 5: // LDSMIN
		minMax(w.I64LtS, true)
	case opc == 6: // LDUMAX
		minMax(w.I64GtU, false)
	default: // LDUMIN
		minMax(w.I64LtU, false)
	}
	c.Mem(storeOp(bytes), 0, 0, 0)
	c.LocalGet(t.t0)
	t.sx(rt)
	return true
}

// compareSwap translates CAS: if the bytes at the address in va equal Rs, Rt
// goes there; Rs gets what was there. The page has to allow a write either
// way.
func (t *wtr) compareSwap(bytes int, rs, rt uint32) {
	c := &t.c
	t.aligned(bytes)
	// Rt is read first: a register is loaded the first time it is read,
	// which must not be on only one of the paths.
	t.gx(rt)
	c.LocalSet(t.t1)
	t.host(bytes, true)
	c.LocalSet(t.h)
	c.LocalGet(t.h)
	c.Mem(loadOp(bytes, extZero), 0, 0, 0)
	c.LocalTee(t.t0)
	t.gx(rs)
	if bytes < 8 {
		c.I64Const(int64(1)<<(8*bytes) - 1)
		c.Op(w.I64And)
	}
	c.Op(w.I64Eq)
	c.If(w.Void)
	c.LocalGet(t.h)
	c.LocalGet(t.t1)
	c.Mem(storeOp(bytes), 0, 0, 0)
	c.End()
	c.LocalGet(t.t0)
	t.sx(rs)
}
