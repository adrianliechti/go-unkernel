package x64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
)

// More of the integer instructions for the translator to WebAssembly
// (wasm_translate.go): shifts by CL, BSWAP, BSF and BSR, MUL and IMUL of
// one operand, the bit tests, ADC and SBB. Each changes the flags as the
// interpreter does (integer.go, execute.go).

// umulh pushes the high 64 bits of the unsigned product of locals a and b,
// using t3 and fz.
func (t *xwtr) umulh(a, b uint32) {
	c := &t.c
	const m = 0xffffffff
	half := func(l uint32, hi bool) {
		c.LocalGet(l)
		if hi {
			c.I64Const(32)
			c.Op(w.I64ShrU)
		} else {
			c.I64Const(m)
			c.Op(w.I64And)
		}
	}
	half(a, true)
	half(b, false)
	c.Op(w.I64Mul)
	half(a, false)
	half(b, false)
	c.Op(w.I64Mul)
	c.I64Const(32)
	c.Op(w.I64ShrU, w.I64Add)
	c.LocalSet(t.t3)
	half(a, false)
	half(b, true)
	c.Op(w.I64Mul)
	half(t.t3, false)
	c.Op(w.I64Add)
	c.LocalSet(t.fz)
	half(a, true)
	half(b, true)
	c.Op(w.I64Mul)
	half(t.t3, true)
	c.Op(w.I64Add)
	half(t.fz, true)
	c.Op(w.I64Add)
}

// logicFlags pushes PF, ZF and SF of the value in local v, of n bytes.
func (t *xwtr) logicFlags(v uint32, n int) {
	saved := [3]int{int(t.fk), t.fn, 0}
	t.c.LocalGet(v)
	t.c.LocalSet(t.fr)
	t.fk, t.fn = xfLogic, n
	t.flags()
	t.fk, t.fn = uint8(saved[0]), saved[1]
}

// shiftCL translates SHL, SHR and SAR by CL.
func (t *xwtr) shiftCL(op x.Op, a x.Arg, n int) bool {
	c := &t.c
	dst, ok := t.operand(a, n, wasmjit.Modify)
	if !ok {
		return false
	}
	bits := int64(8 * n)
	t.materialize()
	t.readReg(x.CL)
	c.I64Const(bits - 1 | 31)
	c.Op(w.I64And)
	c.LocalSet(t.t3) // the count
	dst.get()
	c.LocalSet(t.t0)
	c.LocalGet(t.t3)
	c.Op(w.I64Eqz)
	c.If(w.Void)
	// A count of zero changes no flag, but writes the destination.
	dst.set(func() { c.LocalGet(t.t0) })
	c.Else()
	// The result in t1, the carry in t2.
	switch op {
	case x.SHL:
		c.LocalGet(t.t0)
		c.LocalGet(t.t3)
		c.Op(w.I64Shl)
		t.mask(n)
		c.LocalSet(t.t1)
		if n < 8 {
			// The bit shifted out last, which is none beyond the width.
			c.LocalGet(t.t0)
			c.LocalGet(t.t3)
			c.Op(w.I64Shl)
			c.I64Const(bits)
			c.Op(w.I64ShrU)
		} else {
			c.LocalGet(t.t0)
			c.I64Const(64)
			c.LocalGet(t.t3)
			c.Op(w.I64Sub, w.I64ShrU)
		}
	case x.SHR:
		c.LocalGet(t.t0)
		c.LocalGet(t.t3)
		c.Op(w.I64ShrU)
		c.LocalSet(t.t1)
		c.LocalGet(t.t0)
		c.LocalGet(t.t3)
		c.I64Const(1)
		c.Op(w.I64Sub, w.I64ShrU)
	case x.SAR:
		c.LocalGet(t.t0)
		t.sext(n)
		c.LocalGet(t.t3)
		c.Op(w.I64ShrS)
		t.mask(n)
		c.LocalSet(t.t1)
		c.LocalGet(t.t0)
		t.sext(n)
		c.LocalGet(t.t3)
		c.I64Const(1)
		c.Op(w.I64Sub, w.I64ShrS)
	}
	c.I64Const(1)
	c.Op(w.I64And)
	c.LocalSet(t.t2)
	c.LocalGet(t.fl)
	c.I64Const(bitsOf(^(cf | of | sf | zf | pf)))
	c.Op(w.I64And)
	c.LocalGet(t.t2)
	c.Op(w.I64Or)
	// OF, for a count of one.
	switch op {
	case x.SHL:
		c.LocalGet(t.t1)
		c.I64Const(bits - 1)
		c.Op(w.I64ShrU)
		c.LocalGet(t.t2)
		c.Op(w.I64Xor)
	case x.SHR:
		c.LocalGet(t.t0)
		c.I64Const(bits - 1)
		c.Op(w.I64ShrU)
	default:
		c.I64Const(0)
	}
	c.I64Const(1)
	c.Op(w.I64And)
	c.LocalGet(t.t3)
	c.I64Const(1)
	c.Op(w.I64Eq, w.I64ExtendI32U, w.I64And)
	c.I64Const(11)
	c.Op(w.I64Shl, w.I64Or)
	t.logicFlags(t.t1, n)
	c.Op(w.I64Or)
	c.LocalSet(t.fl)
	dst.set(func() { c.LocalGet(t.t1) })
	c.End()
	t.fdirty = true
	return true
}

// bswap translates BSWAP of four and eight bytes.
func (t *xwtr) bswap(a x.Arg) bool {
	c := &t.c
	r, isReg := a.(x.Reg)
	if !isReg {
		return false
	}
	_, n, _ := regInfo(r)
	if n != 4 && n != 8 {
		return false
	}
	t.readReg(r)
	c.LocalSet(t.t0)
	swap := func(s int64, m uint64) { // t0 = (t0 >> s) & m | (t0 & m) << s
		c.LocalGet(t.t0)
		c.I64Const(s)
		c.Op(w.I64ShrU)
		c.I64Const(int64(m))
		c.Op(w.I64And)
		c.LocalGet(t.t0)
		c.I64Const(int64(m))
		c.Op(w.I64And)
		c.I64Const(s)
		c.Op(w.I64Shl, w.I64Or)
		c.LocalSet(t.t0)
	}
	if n == 8 {
		swap(8, 0x00ff00ff00ff00ff)
		swap(16, 0x0000ffff0000ffff)
		return t.writeReg(r, func() { c.LocalGet(t.t0); c.I64Const(32); c.Op(w.I64Rotr) })
	}
	swap(8, 0x00ff00ff)
	return t.writeReg(r, func() {
		c.LocalGet(t.t0)
		c.Op(w.I32WrapI64)
		c.I32Const(16)
		c.Op(w.I32Rotr, w.I64ExtendI32U)
	})
}

// bitScan translates BSF and BSR: ZF says whether the source is zero, and
// only a source that is not changes the destination.
func (t *xwtr) bitScan(op x.Op, a, b x.Arg, n int) bool {
	c := &t.c
	r, isReg := a.(x.Reg)
	if !isReg {
		return false
	}
	src, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false
	}
	// The destination is loaded here, not in the branch that writes it.
	if !t.readReg(r) {
		return false
	}
	c.Drop()
	src.get()
	t.mask(n)
	c.LocalSet(t.t0)
	t.materialize()
	c.LocalGet(t.fl)
	c.I64Const(bitsOf(^uint64(zf)))
	c.Op(w.I64And)
	c.LocalGet(t.t0)
	c.Op(w.I64Eqz, w.I64ExtendI32U)
	c.I64Const(6)
	c.Op(w.I64Shl, w.I64Or)
	c.LocalSet(t.fl)
	t.fdirty = true
	c.LocalGet(t.t0)
	c.I64Const(0)
	c.Op(w.I64Ne)
	c.If(w.Void)
	t.writeReg(r, func() {
		if op == x.BSF {
			c.LocalGet(t.t0)
			c.Op(w.I64Ctz)
		} else {
			c.I64Const(63)
			c.LocalGet(t.t0)
			c.Op(w.I64Clz, w.I64Sub)
		}
	})
	c.End()
	return true
}

// mul1 translates MUL and IMUL of one operand: RDX:RAX (or AX) is RAX
// times it.
func (t *xwtr) mul1(op x.Op, a x.Arg, n int) bool {
	c := &t.c
	src, ok := t.operand(a, n, wasmjit.Load)
	if !ok {
		return false
	}
	signed := op == x.IMUL
	t.materialize()
	t.readReg(acc(n))
	if signed {
		t.sext(n)
	}
	c.LocalSet(t.t0)
	src.get()
	if signed {
		t.sext(n)
	}
	c.LocalSet(t.t1)
	c.LocalGet(t.t0)
	c.LocalGet(t.t1)
	c.Op(w.I64Mul)
	c.LocalSet(t.t2) // the low 64 bits of the product
	// The high part in fb, of n bytes.
	if n < 8 {
		c.LocalGet(t.t2)
		c.I64Const(int64(8 * n))
		c.Op(w.I64ShrU)
		t.mask(n)
	} else {
		t.umulh(t.t0, t.t1)
		if signed {
			c.LocalGet(t.t0)
			c.I64Const(63)
			c.Op(w.I64ShrS)
			c.LocalGet(t.t1)
			c.Op(w.I64And, w.I64Sub)
			c.LocalGet(t.t1)
			c.I64Const(63)
			c.Op(w.I64ShrS)
			c.LocalGet(t.t0)
			c.Op(w.I64And, w.I64Sub)
		}
	}
	c.LocalSet(t.fb)
	// Whether the high part is more than the low part's extension.
	c.LocalGet(t.fb)
	if signed {
		c.LocalGet(t.t2)
		t.mask(n)
		t.sext(n)
		c.I64Const(63)
		c.Op(w.I64ShrS)
		t.mask(n)
	} else {
		c.I64Const(0)
	}
	c.Op(w.I64Ne, w.I64ExtendI32U)
	c.LocalSet(t.t3)
	c.LocalGet(t.fl)
	c.I64Const(bitsOf(^(cf | of)))
	c.Op(w.I64And)
	c.LocalGet(t.t3)
	c.I64Const(int64(cf | of))
	c.Op(w.I64Mul, w.I64Or)
	c.LocalSet(t.fl)
	t.fdirty = true
	if n == 1 {
		return t.writeReg(x.AX, func() {
			c.LocalGet(t.t2)
			c.I64Const(0xff)
			c.Op(w.I64And)
			c.LocalGet(t.fb)
			c.I64Const(8)
			c.Op(w.I64Shl, w.I64Or)
		})
	}
	return t.writeReg(acc(n), func() { c.LocalGet(t.t2); t.mask(n) }) && t.writeReg(high(n), func() { c.LocalGet(t.fb) })
}

// bitTest translates BT, BTS, BTR and BTC of a register, or of memory
// with a constant bit: CF is the bit.
func (t *xwtr) bitTest(op x.Op, a, b x.Arg, n int) bool {
	c := &t.c
	if _, mem := a.(x.Mem); mem {
		if _, imm := b.(x.Imm); !imm {
			return false
		}
	}
	access := wasmjit.Modify
	if op == x.BT {
		access = wasmjit.Load
	}
	dst, ok := t.operand(a, n, access)
	if !ok {
		return false
	}
	bit, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false
	}
	t.materialize()
	bit.get()
	c.I64Const(int64(8*n - 1))
	c.Op(w.I64And)
	c.LocalSet(t.t1)
	dst.get()
	c.LocalSet(t.t0)
	c.LocalGet(t.fl)
	c.I64Const(bitsOf(^cf))
	c.Op(w.I64And)
	c.LocalGet(t.t0)
	c.LocalGet(t.t1)
	c.Op(w.I64ShrU)
	c.I64Const(1)
	c.Op(w.I64And, w.I64Or)
	c.LocalSet(t.fl)
	t.fdirty = true
	if op == x.BT {
		return true
	}
	dst.set(func() {
		c.LocalGet(t.t0)
		c.I64Const(1)
		c.LocalGet(t.t1)
		c.Op(w.I64Shl)
		switch op {
		case x.BTS:
			c.Op(w.I64Or)
		case x.BTR:
			c.I64Const(-1)
			c.Op(w.I64Xor, w.I64And)
		case x.BTC:
			c.Op(w.I64Xor)
		}
	})
	return true
}

// carryArith translates ADC and SBB: their flags are computed here, as
// addFlags does, with the carry in.
func (t *xwtr) carryArith(op x.Op, a, b x.Arg, n int) bool {
	c := &t.c
	dst, ok := t.operand(a, n, wasmjit.Modify)
	if !ok {
		return false
	}
	src, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false
	}
	t.materialize()
	c.LocalGet(t.fl)
	c.I64Const(int64(cf))
	c.Op(w.I64And)
	c.LocalSet(t.fc)
	dst.get()
	c.LocalSet(t.fa)
	src.get()
	c.LocalSet(t.fb)
	sub := op == x.SBB
	c.LocalGet(t.fa)
	c.LocalGet(t.fb)
	if sub {
		c.Op(w.I64Sub)
		c.LocalGet(t.fc)
		c.Op(w.I64Sub)
	} else {
		c.Op(w.I64Add)
		c.LocalGet(t.fc)
		c.Op(w.I64Add)
	}
	t.mask(n)
	c.LocalSet(t.fr)
	// CF: add v < a or v == a with a carry; sub a < b or a == b with one.
	if sub {
		c.LocalGet(t.fa)
		c.LocalGet(t.fb)
		c.Op(w.I64LtU)
		c.LocalGet(t.fa)
		c.LocalGet(t.fb)
	} else {
		c.LocalGet(t.fr)
		c.LocalGet(t.fa)
		c.Op(w.I64LtU)
		c.LocalGet(t.fr)
		c.LocalGet(t.fa)
	}
	c.Op(w.I64Eq)
	c.LocalGet(t.fc)
	c.Op(w.I32WrapI64, w.I32And, w.I32Or, w.I64ExtendI32U)
	// The others as the kinds without a carry have them, with AF from all
	// three.
	saved := t.fk
	t.fk, t.fn = xfAdd, n
	if sub {
		t.fk = xfSub
	}
	t.flags()
	t.fk = saved
	c.I64Const(bitsOf(^cf))
	c.Op(w.I64And, w.I64Or)
	c.LocalSet(t.fl)
	t.fdirty = true
	dst.set(func() { c.LocalGet(t.fr) })
	return true
}
