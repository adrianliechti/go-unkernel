package x64

import (
	"math/bits"

	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
)

// The integer instructions for the translator to WebAssembly: moves,
// arithmetic and logic, shifts and rotations, multiplication and division,
// the bit instructions and BMI, exchanges and compare-and-exchange. Each
// changes the flags as the interpreter does (integer.go, execute.go,
// bmi.go).

func (t *xwtr) nop() (ok, end bool) {
	return true, false
}

// mov translates MOV between general registers, memory and constants.
func (t *xwtr) mov() (ok, end bool) {
	c := &t.c
	i := &t.inst
	_, a, b, n := t.args()
	for _, arg := range i.Args[:2] {
		if r, ok := arg.(x.Reg); ok && (r >= x.CR0 && r <= x.TR7 || r >= x.ES && r <= x.GS) {
			return false, false
		}
	}
	src, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false, false
	}
	if _, mem := a.(x.Mem); mem {
		src.get()
		c.LocalSet(t.t0)
		dst, ok := t.operand(a, n, wasmjit.Store)
		if !ok {
			return false, false
		}
		dst.set(func() { c.LocalGet(t.t0) })
		return true, false
	}
	dst, ok := t.operand(a, n, wasmjit.Store)
	if !ok {
		return false, false
	}
	dst.set(src.get)
	return true, false
}

// movExtend translates MOVZX, MOVSX and MOVSXD.
func (t *xwtr) movExtend() (ok, end bool) {
	op, a, b, n := t.args()
	sw := t.width(b)
	src, ok := t.operand(b, sw, wasmjit.Load)
	if !ok {
		return false, false
	}
	dst, ok := t.operand(a, n, wasmjit.Store)
	if !ok {
		return false, false
	}
	dst.set(func() {
		src.get()
		if op != x.MOVZX {
			t.sext(sw)
		}
		t.mask(n)
	})
	return true, false
}

// lea translates LEA.
func (t *xwtr) lea() (ok, end bool) {
	c := &t.c
	_, a, b, n := t.args()
	m, ok := b.(x.Mem)
	if !ok || !t.address(m, false) {
		return false, false
	}
	c.LocalSet(t.t0)
	return t.writeReg(a.(x.Reg), func() { c.LocalGet(t.t0); t.mask(n) }), false
}

// alu translates ADD, SUB, CMP, AND, OR, XOR and TEST, whose flags are
// kept as their operands.
func (t *xwtr) alu() (ok, end bool) {
	c := &t.c
	op, a, b, n := t.args()
	write := op != x.CMP && op != x.TEST
	access := wasmjit.Load
	if write {
		access = wasmjit.Modify
	}
	dst, ok := t.operand(a, n, access)
	if !ok {
		return false, false
	}
	src, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false, false
	}
	dst.get()
	c.LocalSet(t.fa)
	src.get()
	c.LocalSet(t.fb)
	c.LocalGet(t.fa)
	c.LocalGet(t.fb)
	k := uint8(xfLogic)
	switch op {
	case x.ADD:
		c.Op(w.I64Add)
		k = xfAdd
	case x.SUB, x.CMP:
		c.Op(w.I64Sub)
		k = xfSub
	case x.AND, x.TEST:
		c.Op(w.I64And)
	case x.OR:
		c.Op(w.I64Or)
	case x.XOR:
		c.Op(w.I64Xor)
	}
	t.mask(n)
	c.LocalSet(t.fr)
	t.setFlags(k, n)
	if write {
		dst.set(func() { c.LocalGet(t.fr) })
	}
	return true, false
}

// unary translates INC, DEC, NEG and NOT.
func (t *xwtr) unary() (ok, end bool) {
	c := &t.c
	op, a, _, n := t.args()
	dst, ok := t.operand(a, n, wasmjit.Modify)
	if !ok {
		return false, false
	}
	if op == x.NOT {
		dst.set(func() { dst.get(); c.I64Const(-1); c.Op(w.I64Xor); t.mask(n) })
		return true, false
	}
	if op != x.NEG {
		t.carry()
		c.LocalSet(t.fc)
	}
	dst.get()
	c.LocalSet(t.fa)
	c.I64Const(1)
	c.LocalSet(t.fb)
	k := uint8(xfInc)
	switch op {
	case x.INC:
		c.LocalGet(t.fa)
		c.I64Const(1)
		c.Op(w.I64Add)
	case x.DEC:
		c.LocalGet(t.fa)
		c.I64Const(1)
		c.Op(w.I64Sub)
		k = xfDec
	case x.NEG:
		c.LocalGet(t.fa)
		c.LocalSet(t.fb)
		c.I64Const(0)
		c.LocalSet(t.fa)
		c.I64Const(0)
		c.LocalGet(t.fb)
		c.Op(w.I64Sub)
		k = xfSub
	}
	t.mask(n)
	c.LocalSet(t.fr)
	t.setFlags(k, n)
	dst.set(func() { c.LocalGet(t.fr) })
	return true, false
}

// shifts translates SHL, SHR and SAR, by a constant or by CL.
func (t *xwtr) shifts() (ok, end bool) {
	op, a, b, n := t.args()
	if b == x.CL {
		return t.shiftCL(op, a, n), false
	}
	return t.shift(op, a, b, n), false
}

// imulAny translates IMUL, of one operand or more.
func (t *xwtr) imulAny() (ok, end bool) {
	i := &t.inst
	op, a, _, n := t.args()
	if i.Args[1] == nil {
		return t.mul1(op, a, n), false
	}
	return t.imul(n), false
}

// mulOne translates MUL.
func (t *xwtr) mulOne() (ok, end bool) {
	op, a, _, n := t.args()
	return t.mul1(op, a, n), false
}

// widenA translates CBW, CWDE and CDQE.
func (t *xwtr) widenA() (ok, end bool) {
	op, _, _, _ := t.args()
	regs := map[x.Op][2]x.Reg{x.CBW: {x.AL, x.AX}, x.CWDE: {x.AX, x.EAX}, x.CDQE: {x.EAX, x.RAX}}[op]
	_, from, _ := regInfo(regs[0])
	_, to, _ := regInfo(regs[1])
	return t.writeReg(regs[1], func() { t.readReg(regs[0]); t.sext(from); t.mask(to) }), false
}

// widenAD translates CWD, CDQ and CQO.
func (t *xwtr) widenAD() (ok, end bool) {
	c := &t.c
	op, _, _, _ := t.args()
	regs := map[x.Op][2]x.Reg{x.CWD: {x.AX, x.DX}, x.CDQ: {x.EAX, x.EDX}, x.CQO: {x.RAX, x.RDX}}[op]
	_, w2, _ := regInfo(regs[0])
	return t.writeReg(regs[1], func() {
		t.readReg(regs[0])
		t.sext(w2)
		c.I64Const(63)
		c.Op(w.I64ShrS)
		t.mask(w2)
	}), false
}

// rotate translates ROL, ROR, RCL and RCR.
func (t *xwtr) rotate() (ok, end bool) {
	op, a, b, n := t.args()
	return t.rotShift(op, a, nil, b, n), false
}

// shiftDouble translates SHLD and SHRD.
func (t *xwtr) shiftDouble() (ok, end bool) {
	i := &t.inst
	op, a, b, n := t.args()
	return t.rotShift(op, a, b, i.Args[2], n), false
}

// xchg translates XCHG, of registers or with memory.
func (t *xwtr) xchg() (ok, end bool) {
	c := &t.c
	_, a, b, n := t.args()
	ra, oka := a.(x.Reg)
	rb, okb := b.(x.Reg)
	if oka != okb {
		return t.xchgMem(a, b, n), false
	}
	if !oka || !okb {
		return false, false
	}
	if !t.readReg(ra) {
		return false, false
	}
	c.LocalSet(t.t0)
	if !t.readReg(rb) {
		return false, false
	}
	c.LocalSet(t.t1)
	t.writeReg(ra, func() { c.LocalGet(t.t1) })
	t.writeReg(rb, func() { c.LocalGet(t.t0) })
	return true, false
}

// cmov translates CMOVcc.
func (t *xwtr) cmov() (ok, end bool) {
	c := &t.c
	op, a, b, n := t.args()
	cc, _ := ccOf(op)
	src, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false, false
	}
	r, isReg := a.(x.Reg)
	if !isReg {
		return false, false
	}
	src.get()
	c.LocalSet(t.t0)
	return t.writeReg(r, func() {
		c.LocalGet(t.t0)
		t.readReg(r)
		t.cond(cc)
		c.Select()
	}), false
}

// setcc translates SETcc.
func (t *xwtr) setcc() (ok, end bool) {
	c := &t.c
	op, a, _, _ := t.args()
	cc, _ := ccOf(op)
	dst, ok := t.operand(a, 1, wasmjit.Store)
	if !ok {
		return false, false
	}
	dst.set(func() { t.cond(cc); c.Op(w.I64ExtendI32U) })
	return true, false
}

// shift translates SHL, SHR and SAR by a constant less than the operand's
// width.
func (t *xwtr) shift(op x.Op, a, b x.Arg, n int) bool {
	c := &t.c
	imm, ok := b.(x.Imm)
	if !ok {
		return false
	}
	k := int64(uint64(imm) & 31)
	if n == 8 {
		k = int64(uint64(imm) & 63)
	}
	bits := int64(8 * n)
	if k >= bits {
		return false
	}
	dst, ok := t.operand(a, n, wasmjit.Modify)
	if !ok {
		return false
	}
	if k == 0 {
		dst.set(dst.get)
		return true
	}
	t.materialize()
	dst.get()
	c.LocalSet(t.t0)
	// The result in t1, the carry in t2.
	switch op {
	case x.SHL:
		c.LocalGet(t.t0)
		c.I64Const(k)
		c.Op(w.I64Shl)
		t.mask(n)
		c.LocalSet(t.t1)
		c.LocalGet(t.t0)
		c.I64Const(bits - k)
		c.Op(w.I64ShrU)
	case x.SHR:
		c.LocalGet(t.t0)
		c.I64Const(k)
		c.Op(w.I64ShrU)
		c.LocalSet(t.t1)
		c.LocalGet(t.t0)
		c.I64Const(k - 1)
		c.Op(w.I64ShrU)
	case x.SAR:
		c.LocalGet(t.t0)
		t.sext(n)
		c.I64Const(k)
		c.Op(w.I64ShrS)
		t.mask(n)
		c.LocalSet(t.t1)
		c.LocalGet(t.t0)
		t.sext(n)
		c.I64Const(k - 1)
		c.Op(w.I64ShrS)
	}
	c.I64Const(1)
	c.Op(w.I64And)
	c.LocalSet(t.t2)
	// The flags: CF, OF for a shift by one, SF, ZF and PF of the result,
	// AF as it was.
	c.LocalGet(t.fl)
	c.I64Const(bitsOf(^(cf | of | sf | zf | pf)))
	c.Op(w.I64And)
	c.LocalGet(t.t2)
	c.Op(w.I64Or)
	if k == 1 {
		switch op {
		case x.SHL: // the sign of the result is not the carry
			c.LocalGet(t.t1)
			c.I64Const(bits - 1)
			c.Op(w.I64ShrU)
			c.LocalGet(t.t2)
			c.Op(w.I64Xor)
		case x.SHR: // the sign of the operand
			c.LocalGet(t.t0)
			c.I64Const(bits - 1)
			c.Op(w.I64ShrU)
		default:
			c.I64Const(0)
		}
		c.I64Const(1)
		c.Op(w.I64And)
		c.I64Const(11)
		c.Op(w.I64Shl, w.I64Or)
	}
	// SF, ZF, PF as the logical kinds have them.
	c.LocalGet(t.t1)
	c.LocalSet(t.fr)
	saved := [2]uint8{t.fk, uint8(t.fn)}
	t.fk, t.fn = xfLogic, n
	t.flags()
	t.fk, t.fn = saved[0], int(saved[1])
	c.Op(w.I64Or)
	c.LocalSet(t.fl)
	t.fdirty = true
	dst.set(func() { c.LocalGet(t.t1) })
	return true
}

// imul translates IMUL of two and three operands: only CF and OF change.
func (t *xwtr) imul(n int) bool {
	c := &t.c
	args := t.inst.Args
	if args[1] == nil {
		return false
	}
	l, r := args[0], args[1]
	if args[2] != nil {
		l, r = args[1], args[2]
	}
	dst, isReg := args[0].(x.Reg)
	if !isReg {
		return false
	}
	lo, ok := t.operand(l, n, wasmjit.Load)
	if !ok {
		return false
	}
	ro, ok := t.operand(r, n, wasmjit.Load)
	if !ok {
		return false
	}
	t.materialize()
	lo.get()
	t.sext(n)
	c.LocalSet(t.t0)
	ro.get()
	t.sext(n)
	c.LocalSet(t.t1)
	c.LocalGet(t.t0)
	c.LocalGet(t.t1)
	c.Op(w.I64Mul)
	c.LocalSet(t.t2) // the product's low 64 bits
	// Whether it overflows n bytes, in t3.
	if n < 8 {
		c.LocalGet(t.t2)
		t.mask(n)
		t.sext(n)
		c.LocalGet(t.t2)
		c.Op(w.I64Ne, w.I64ExtendI32U)
	} else {
		// The signed high half: of the unsigned product, less the
		// corrections for negative operands.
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
		half(t.t0, true)
		half(t.t1, false)
		c.Op(w.I64Mul)
		half(t.t0, false)
		half(t.t1, false)
		c.Op(w.I64Mul)
		c.I64Const(32)
		c.Op(w.I64ShrU, w.I64Add)
		c.LocalSet(t.t3)
		half(t.t0, false)
		half(t.t1, true)
		c.Op(w.I64Mul)
		half(t.t3, false)
		c.Op(w.I64Add)
		c.LocalSet(t.fz)
		half(t.t0, true)
		half(t.t1, true)
		c.Op(w.I64Mul)
		half(t.t3, true)
		c.Op(w.I64Add)
		half(t.fz, true)
		c.Op(w.I64Add)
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
		c.LocalGet(t.t2)
		c.I64Const(63)
		c.Op(w.I64ShrS)
		c.Op(w.I64Ne, w.I64ExtendI32U)
	}
	c.LocalSet(t.t3)
	c.LocalGet(t.fl)
	c.I64Const(bitsOf(^(cf | of)))
	c.Op(w.I64And)
	c.LocalGet(t.t3)
	c.I64Const(int64(cf | of))
	c.Op(w.I64Mul, w.I64Or)
	c.LocalSet(t.fl)
	t.fdirty = true
	return t.writeReg(dst, func() { c.LocalGet(t.t2); t.mask(n) })
}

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
func (t *xwtr) bswap() bool {
	_, a, _, _ := t.args()
	c := &t.c
	r, isReg := a.(x.Reg)
	if !isReg {
		return false
	}
	_, n, _ := regInfo(r)
	if n == 2 { // undefined, but as the interpreter has it
		t.readReg(r)
		c.LocalSet(t.t0)
		return t.writeReg(r, func() { t.byteSwap(t.t0, 2) })
	}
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
func (t *xwtr) bitScan() bool {
	op, a, b, n := t.args()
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
func (t *xwtr) bitTest() bool {
	op, a, b, n := t.args()
	c := &t.c
	access := wasmjit.Modify
	if op == x.BT {
		access = wasmjit.Load
	}
	if m, mem := a.(x.Mem); mem {
		if r, isReg := b.(x.Reg); isReg {
			return t.bitTestMem(op, m, r, n, access)
		}
		if _, imm := b.(x.Imm); !imm {
			return false
		}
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
func (t *xwtr) carryArith() bool {
	op, a, b, n := t.args()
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

// div translates DIV and IDIV. A divide error, and a dividend of 128 bits
// that RAX alone does not have, are the interpreter's.
func (t *xwtr) div() bool {
	op, a, _, n := t.args()
	c := &t.c
	src, ok := t.operand(a, n, wasmjit.Load)
	if !ok {
		return false
	}
	signed := op == x.IDIV
	// All registers are read before the branches below.
	src.get()
	if signed {
		t.sext(n)
	}
	c.LocalSet(t.t1)
	switch {
	case n == 1:
		if !t.readReg(x.AX) {
			return false
		}
		if signed {
			t.sext(2)
		}
	case n < 8:
		t.readReg(high(n))
		c.I64Const(int64(8 * n))
		c.Op(w.I64Shl)
		t.readReg(acc(n))
		c.Op(w.I64Or)
		if signed && n == 2 {
			t.sext(4)
		}
	default:
		t.readReg(x.RAX)
	}
	c.LocalSet(t.t0)
	if n == 8 {
		// RDX has to be what extends RAX.
		t.readReg(x.RDX)
		if signed {
			c.LocalGet(t.t0)
			c.I64Const(63)
			c.Op(w.I64ShrS)
		} else {
			c.I64Const(0)
		}
		c.Op(w.I64Ne)
	} else {
		c.I32Const(0)
	}
	c.LocalGet(t.t1)
	c.Op(w.I64Eqz, w.I32Or)
	if signed {
		// A divisor of -1 may overflow WebAssembly's division.
		c.LocalGet(t.t1)
		c.I64Const(-1)
		c.Op(w.I64Eq, w.I32Or)
	}
	c.If(w.Void)
	t.exitHere()
	c.End()
	divOp, remOp := byte(w.I64DivU), byte(w.I64RemU)
	if signed {
		divOp, remOp = w.I64DivS, w.I64RemS
	}
	c.LocalGet(t.t0)
	c.LocalGet(t.t1)
	c.Op(divOp)
	c.LocalSet(t.t2)
	c.LocalGet(t.t0)
	c.LocalGet(t.t1)
	c.Op(remOp)
	c.LocalSet(t.t3)
	if n < 8 {
		// A quotient too big for the register is a divide error.
		c.LocalGet(t.t2)
		if signed {
			c.LocalGet(t.t2)
			t.mask(n)
			t.sext(n)
			c.Op(w.I64Ne)
		} else {
			c.I64Const(int64(mask(n)))
			c.Op(w.I64GtU)
		}
		c.If(w.Void)
		t.exitHere()
		c.End()
	}
	if n == 1 {
		return t.writeReg(x.AX, func() {
			c.LocalGet(t.t3)
			c.I64Const(0xff)
			c.Op(w.I64And)
			c.I64Const(8)
			c.Op(w.I64Shl)
			c.LocalGet(t.t2)
			c.I64Const(0xff)
			c.Op(w.I64And, w.I64Or)
		})
	}
	return t.writeReg(acc(n), func() { c.LocalGet(t.t2); t.mask(n) }) && t.writeReg(high(n), func() { c.LocalGet(t.t3); t.mask(n) })
}

// xchgMem translates XCHG of a register and memory. The guest has one
// processor, so the lock it implies is nothing here.
func (t *xwtr) xchgMem(a, b x.Arg, n int) bool {
	c := &t.c
	r, ok := b.(x.Reg)
	m := a
	if !ok {
		r, m = a.(x.Reg), b
	}
	dst, ok := t.operand(m, n, wasmjit.Modify)
	if !ok {
		return false
	}
	reg, ok := t.operand(r, n, wasmjit.Store)
	if !ok {
		return false
	}
	dst.get()
	c.LocalSet(t.t0)
	reg.get()
	c.LocalSet(t.t1)
	dst.set(func() { c.LocalGet(t.t1) })
	reg.set(func() { c.LocalGet(t.t0) })
	return true
}

// xadd translates XADD: the sum to the destination, which the source gets
// what was in before; the flags of the sum.
func (t *xwtr) xadd() bool {
	_, a, b, n := t.args()
	c := &t.c
	dst, ok := t.operand(a, n, wasmjit.Modify)
	if !ok {
		return false
	}
	src, ok := t.operand(b, n, wasmjit.Store)
	if !ok {
		return false
	}
	dst.get()
	c.LocalSet(t.fa)
	src.get()
	c.LocalSet(t.fb)
	c.LocalGet(t.fa)
	c.LocalGet(t.fb)
	c.Op(w.I64Add)
	t.mask(n)
	c.LocalSet(t.fr)
	t.setFlags(xfAdd, n)
	dst.set(func() { c.LocalGet(t.fr) })
	if a != b {
		src.set(func() { c.LocalGet(t.fa) })
	}
	return true
}

// cmpxchg translates CMPXCHG: the flags of comparing the accumulator with
// the destination; if they are equal the destination gets the source,
// else the accumulator gets the destination, which memory is written
// with either way.
func (t *xwtr) cmpxchg() bool {
	_, a, b, n := t.args()
	c := &t.c
	dst, ok := t.operand(a, n, wasmjit.Modify)
	if !ok {
		return false
	}
	src, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false
	}
	// All registers are read before the branches below.
	if !t.readReg(acc(n)) {
		return false
	}
	c.LocalSet(t.fa)
	dst.get()
	c.LocalSet(t.fb)
	src.get()
	c.LocalSet(t.t0)
	c.LocalGet(t.fa)
	c.LocalGet(t.fb)
	c.Op(w.I64Sub)
	t.mask(n)
	c.LocalSet(t.fr)
	t.setFlags(xfSub, n)
	if _, mem := a.(x.Mem); mem {
		dst.set(func() {
			c.LocalGet(t.t0)
			c.LocalGet(t.fb)
			c.LocalGet(t.fa)
			c.LocalGet(t.fb)
			c.Op(w.I64Eq)
			c.Select()
		})
		c.LocalGet(t.fa)
		c.LocalGet(t.fb)
		c.Op(w.I64Ne)
		c.If(w.Void)
		t.writeReg(acc(n), func() { c.LocalGet(t.fb) })
		c.End()
		return true
	}
	c.LocalGet(t.fa)
	c.LocalGet(t.fb)
	c.Op(w.I64Eq)
	c.If(w.Void)
	dst.set(func() { c.LocalGet(t.t0) })
	c.Else()
	t.writeReg(acc(n), func() { c.LocalGet(t.fb) })
	c.End()
	return true
}

// bitTestMem translates BT, BTS, BTR and BTC of memory by a register: the
// bit may be in an operand before or after the one the address names.
func (t *xwtr) bitTestMem(op x.Op, m x.Mem, r x.Reg, n int, access int) bool {
	c := &t.c
	if _, rn, _ := regInfo(r); rn != n {
		return false
	}
	t.materialize()
	bit := t.t1
	if !t.readReg(r) {
		return false
	}
	t.sext(n)
	c.LocalSet(bit)
	if !t.address(m, true) {
		return false
	}
	c.LocalGet(bit)
	c.I64Const(int64(bits.TrailingZeros(uint(8 * n))))
	c.Op(w.I64ShrS)
	c.I64Const(int64(n))
	c.Op(w.I64Mul, w.I64Add)
	t.lookup(n, access)
	c.LocalGet(bit)
	c.I64Const(int64(8*n - 1))
	c.Op(w.I64And)
	c.LocalSet(bit)
	t.loadH(n)
	c.LocalSet(t.t0)
	c.LocalGet(t.fl)
	c.I64Const(bitsOf(^cf))
	c.Op(w.I64And)
	c.LocalGet(t.t0)
	c.LocalGet(bit)
	c.Op(w.I64ShrU)
	c.I64Const(1)
	c.Op(w.I64And, w.I64Or)
	c.LocalSet(t.fl)
	t.fdirty = true
	if op == x.BT {
		return true
	}
	t.storeH(n, func() {
		c.LocalGet(t.t0)
		c.I64Const(1)
		c.LocalGet(bit)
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

// count pushes the count of a shift: a constant, or CL, masked.
func (t *xwtr) count(a x.Arg, n int) (int64, bool, bool) {
	m := int64(31)
	if n == 8 {
		m = 63
	}
	switch v := a.(type) {
	case x.Imm:
		return int64(v) & m, true, true
	case x.Reg:
		if v != x.CL {
			return 0, false, false
		}
		t.readReg(x.CL)
		t.c.I64Const(m)
		t.c.Op(w.I64And)
		return 0, false, true
	}
	return 0, false, false
}

// rotShift translates ROL, ROR, RCL, RCR, SHLD and SHRD.
func (t *xwtr) rotShift(op x.Op, dstA, srcA, cntA x.Arg, n int) bool {
	c := &t.c
	dst, ok := t.operand(dstA, n, wasmjit.Modify)
	if !ok {
		return false
	}
	double := op == x.SHLD || op == x.SHRD
	var src xopnd
	if double {
		if src, ok = t.operand(srcA, n, wasmjit.Load); !ok {
			return false
		}
	}
	W, m := int64(8*n), int64(mask(n))
	a, b, v, k, f := t.t0, t.t1, t.t2, t.t3, t.newI64()
	t.materialize()
	dst.get()
	c.LocalSet(a)
	if double {
		src.get()
		c.LocalSet(b)
	}
	kc, constant, ok := t.count(cntA, n)
	if !ok {
		return false
	}
	if constant {
		if kc == 0 {
			// No flag changes, but the destination is written.
			dst.set(func() { c.LocalGet(a) })
			return true
		}
		c.I64Const(kc)
	}
	c.LocalSet(k)
	if !constant {
		c.LocalGet(k)
		c.Op(w.I64Eqz)
		c.If(w.Void)
		dst.set(func() { c.LocalGet(a) })
		c.Else()
	}
	rotate := !double
	sub := func() { c.Op(w.I64Sub) }
	switch op {
	case x.ROL, x.ROR:
		c.LocalGet(k)
		c.I64Const(W - 1)
		c.Op(w.I64And)
		c.LocalSet(k)
		// (a << k | a >> (W-k)) & m, and the other way.
		first, second := byte(w.I64Shl), byte(w.I64ShrU)
		if op == x.ROR {
			first, second = second, first
		}
		c.LocalGet(a)
		c.LocalGet(k)
		c.Op(first)
		c.LocalGet(a)
		c.I64Const(W)
		c.LocalGet(k)
		sub()
		c.Op(second, w.I64Or)
		c.I64Const(m)
		c.Op(w.I64And)
		c.LocalTee(v)
		if op == x.ROR {
			c.I64Const(W - 1)
			c.Op(w.I64ShrU)
		}
		c.I64Const(1)
		c.Op(w.I64And)
		c.LocalSet(f)
	case x.RCL, x.RCR:
		c.LocalGet(k)
		c.I64Const(W + 1)
		c.Op(w.I64RemU)
		c.LocalSet(k)
		c.LocalGet(t.fl)
		c.I64Const(1)
		c.Op(w.I64And)
		c.LocalSet(f)
		c.LocalGet(a)
		c.LocalSet(v)
		i := t.newI64()
		c.LocalGet(k)
		c.LocalSet(i)
		c.Block(w.Void)
		c.Loop(w.Void)
		c.LocalGet(i)
		c.Op(w.I64Eqz)
		c.BrIf(1)
		old := t.newI64()
		c.LocalGet(v)
		c.LocalSet(old)
		if op == x.RCL { // v, f = (v<<1|f)&m, v>>(W-1)
			c.LocalGet(v)
			c.I64Const(1)
			c.Op(w.I64Shl)
			c.LocalGet(f)
			c.Op(w.I64Or)
			c.I64Const(m)
			c.Op(w.I64And)
			c.LocalSet(v)
			c.LocalGet(old)
			c.I64Const(W - 1)
			c.Op(w.I64ShrU)
		} else { // v, f = v>>1|f<<(W-1), v&1
			c.LocalGet(v)
			c.I64Const(1)
			c.Op(w.I64ShrU)
			c.LocalGet(f)
			c.I64Const(W - 1)
			c.Op(w.I64Shl, w.I64Or)
			c.LocalSet(v)
			c.LocalGet(old)
		}
		c.I64Const(1)
		c.Op(w.I64And)
		c.LocalSet(f)
		c.LocalGet(i)
		c.I64Const(1)
		sub()
		c.LocalSet(i)
		c.Br(0)
		c.End()
		c.End()
	case x.SHLD, x.SHRD:
		// What comes in from b, none if k is beyond the width.
		in := func(shift byte) {
			c.LocalGet(b)
			c.I64Const(W)
			c.LocalGet(k)
			sub()
			c.Op(shift)
			c.I64Const(0)
			c.LocalGet(k)
			c.I64Const(W)
			c.Op(w.I64LeU)
			c.Select()
		}
		if op == x.SHLD {
			c.LocalGet(a)
			c.LocalGet(k)
			c.Op(w.I64Shl)
			in(w.I64ShrU)
			// CF: bit W-k of a.
			c.LocalGet(a)
			c.I64Const(W)
			c.LocalGet(k)
			sub()
			c.Op(w.I64ShrU)
			c.I64Const(1)
			c.Op(w.I64And)
			c.I64Const(0)
			c.LocalGet(k)
			c.I64Const(W)
			c.Op(w.I64LeU)
			c.Select()
			c.LocalSet(f)
		} else {
			c.LocalGet(a)
			c.LocalGet(k)
			c.Op(w.I64ShrU)
			in(w.I64Shl)
			c.LocalGet(a)
			c.LocalGet(k)
			c.I64Const(1)
			sub()
			c.Op(w.I64ShrU)
			c.I64Const(1)
			c.Op(w.I64And)
			c.LocalSet(f)
		}
		c.Op(w.I64Or)
		c.I64Const(m)
		c.Op(w.I64And)
		c.LocalSet(v)
	}
	// The flags: CF, and OF for a count of one; SF, ZF and PF of the
	// result but for the rotations.
	keep := ^(cf | of)
	if !rotate {
		keep &^= sf | zf | pf
	}
	t.setFlagsTo(keep, func() {
		c.LocalGet(f)
		top := func(l uint32, bit int64) {
			c.LocalGet(l)
			c.I64Const(bit)
			c.Op(w.I64ShrU)
		}
		switch op {
		case x.SHLD, x.ROL, x.RCL:
			top(v, W-1)
			c.LocalGet(f)
			c.Op(w.I64Xor)
		case x.SHRD:
			c.LocalGet(a)
			c.LocalGet(v)
			c.Op(w.I64Xor)
			c.I64Const(W - 1)
			c.Op(w.I64ShrU)
		default: // ROR, RCR
			top(v, W-1)
			top(v, W-2)
			c.Op(w.I64Xor)
		}
		c.I64Const(1)
		c.Op(w.I64And)
		c.LocalGet(k)
		c.I64Const(1)
		c.Op(w.I64Eq, w.I64ExtendI32U, w.I64And)
		c.I64Const(11)
		c.Op(w.I64Shl, w.I64Or)
		if !rotate {
			t.logicFlags(v, n)
			c.Op(w.I64Or)
		}
	})
	dst.set(func() { c.LocalGet(v) })
	if !constant {
		c.End()
	}
	return true
}

// bitCount translates POPCNT, LZCNT and TZCNT.
func (t *xwtr) bitCount() bool {
	op, a, b, n := t.args()
	c := &t.c
	need := map[x.Op]uint64{x.POPCNT: isaPOPCNT, x.LZCNT: isaLZCNT, x.TZCNT: isaBMI1}[op]
	if t.cpu == nil || t.cpu.isa&need == 0 || n == 1 {
		return false
	}
	src, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false
	}
	v, r := t.t0, t.t1
	W := int64(8 * n)
	src.get()
	t.mask(n)
	c.LocalSet(v)
	c.LocalGet(v)
	switch op {
	case x.POPCNT:
		c.Op(w.I64Popc)
	case x.LZCNT:
		c.Op(w.I64Clz)
		c.I64Const(64 - W)
		c.Op(w.I64Sub)
	default: // TZCNT: no more than the width
		if W < 64 {
			c.I64Const(1 << W)
			c.Op(w.I64Or)
		}
		c.Op(w.I64Ctz)
	}
	c.LocalSet(r)
	t.setFlagsTo(^xArith, func() {
		if op == x.POPCNT {
			c.LocalGet(v)
			c.Op(w.I64Eqz, w.I64ExtendI32U)
			c.I64Const(6)
			c.Op(w.I64Shl)
			return
		}
		c.LocalGet(v)
		c.Op(w.I64Eqz, w.I64ExtendI32U)
		c.LocalGet(r)
		c.Op(w.I64Eqz, w.I64ExtendI32U)
		c.I64Const(6)
		c.Op(w.I64Shl, w.I64Or)
	})
	return t.writeReg(a.(x.Reg), func() { c.LocalGet(r) })
}

// byteSwap pushes the low n bytes of the i64 in local l, reversed.
func (t *xwtr) byteSwap(l uint32, n int) {
	c := &t.c
	switch n {
	case 2:
		c.LocalGet(l)
		c.I64Const(8)
		c.Op(w.I64ShrU)
		c.I64Const(0xff)
		c.Op(w.I64And)
		c.LocalGet(l)
		c.I64Const(0xff)
		c.Op(w.I64And)
		c.I64Const(8)
		c.Op(w.I64Shl, w.I64Or)
		return
	}
	// The bytes of 64 bits reversed: halves, words, bytes.
	c.LocalGet(l)
	c.I64Const(32)
	c.Op(w.I64Rotr)
	c.LocalSet(l)
	for _, s := range []struct {
		k int64
		m uint64
	}{{16, 0x0000ffff0000ffff}, {8, 0x00ff00ff00ff00ff}} {
		c.LocalGet(l)
		c.I64Const(s.k)
		c.Op(w.I64ShrU)
		c.I64Const(int64(s.m))
		c.Op(w.I64And)
		c.LocalGet(l)
		c.I64Const(int64(s.m))
		c.Op(w.I64And)
		c.I64Const(s.k)
		c.Op(w.I64Shl, w.I64Or)
		c.LocalSet(l)
	}
	c.LocalGet(l)
	if n == 4 {
		c.I64Const(32)
		c.Op(w.I64ShrU)
	}
}

// movbe translates MOVBE.
func (t *xwtr) movbe() bool {
	_, a, b, n := t.args()
	c := &t.c
	if t.cpu == nil || t.cpu.isa&isaMOVBE == 0 || n == 1 {
		return false
	}
	src, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false
	}
	access := wasmjit.Store
	dst, ok := t.operand(a, n, access)
	if !ok {
		return false
	}
	src.get()
	c.LocalSet(t.t0)
	dst.set(func() { t.byteSwap(t.t0, n) })
	return true
}

// flagOp translates CLC, STC, CMC, CLD, STD, LAHF and SAHF.
func (t *xwtr) flagOp() bool {
	op := t.inst.Op
	c := &t.c
	switch op {
	case x.CLC, x.STC:
		t.setFlagsTo(^uint64(cf), func() { c.I64Const(int64(map[x.Op]uint64{x.CLC: 0, x.STC: cf}[op])) })
	case x.CMC:
		t.materialize()
		c.LocalGet(t.fl)
		c.I64Const(int64(cf))
		c.Op(w.I64Xor)
		c.LocalSet(t.fl)
		t.fdirty = true
	case x.CLD, x.STD: // DF is not one of the flags the block keeps
		c.LocalGet(xlRegs)
		c.LocalGet(xlRegs)
		c.Mem(w.I64Load, 0, 3, xrFlags)
		c.I64Const(bitsOf(^uint64(df)))
		c.Op(w.I64And)
		if op == x.STD {
			c.I64Const(int64(df))
			c.Op(w.I64Or)
		}
		c.Mem(w.I64Store, 0, 3, xrFlags)
	case x.LAHF, x.SAHF:
		if t.cpu == nil || t.cpu.isa&isaLAHF == 0 {
			return false
		}
		t.materialize()
		if op == x.LAHF {
			return t.writeReg(x.AH, func() {
				c.LocalGet(t.fl)
				c.I64Const(0xd5)
				c.Op(w.I64And)
				c.I64Const(2)
				c.Op(w.I64Or)
			})
		}
		t.readReg(x.AH)
		c.LocalSet(t.t0)
		t.setFlagsTo(^uint64(0xd5), func() {
			c.LocalGet(t.t0)
			c.I64Const(0xd5)
			c.Op(w.I64And)
		})
	default:
		return false
	}
	return true
}

// bmi translates the instructions of BMI1 and BMI2 (bmi.go).
func (t *xwtr) bmi() bool {
	op := t.inst.Op
	c := &t.c
	i := &t.inst
	a, b, d := i.Args[0], i.Args[1], i.Args[2]
	n := t.width(a)
	if n != 4 && n != 8 {
		return false
	}
	need := isaBMI2
	if op >= opANDN && op <= opBLSR {
		need = isaBMI1
	}
	if t.cpu == nil || t.cpu.isa&need == 0 {
		return false
	}
	W := int64(8 * n)
	l, r, out, cflag := t.t0, t.t1, t.t2, t.t3
	lop, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false
	}
	lop.get()
	t.mask(n)
	c.LocalSet(l)
	c.I64Const(0)
	c.LocalSet(r)
	if d != nil {
		rop, ok := t.operand(d, n, wasmjit.Load)
		if !ok {
			return false
		}
		rop.get()
		t.mask(n)
		c.LocalSet(r)
	}
	c.I64Const(0)
	c.LocalSet(cflag)
	updateFlags := true
	setC := func() { c.Op(w.I64ExtendI32U); c.LocalSet(cflag) }
	switch op {
	case opANDN:
		c.LocalGet(l)
		c.I64Const(-1)
		c.Op(w.I64Xor)
		c.LocalGet(r)
		c.Op(w.I64And)
	case opBEXTR:
		// l >> start & (1<<length - 1), with Go's shifts of 64 or more.
		start, length := t.newI64(), t.newI64()
		c.LocalGet(r)
		c.I64Const(255)
		c.Op(w.I64And)
		c.LocalSet(start)
		c.LocalGet(r)
		c.I64Const(8)
		c.Op(w.I64ShrU)
		c.I64Const(255)
		c.Op(w.I64And)
		c.LocalSet(length)
		c.LocalGet(l)
		c.LocalGet(start)
		c.Op(w.I64ShrU)
		c.I64Const(0)
		c.LocalGet(start)
		c.I64Const(64)
		c.Op(w.I64LtU)
		c.Select()
		c.I64Const(1)
		c.LocalGet(length)
		c.Op(w.I64Shl)
		c.I64Const(1)
		c.Op(w.I64Sub)
		c.I64Const(-1)
		c.LocalGet(length)
		c.I64Const(64)
		c.Op(w.I64LtU)
		c.Select()
		c.Op(w.I64And)
	case opBLSI:
		c.LocalGet(l)
		c.Op(w.I64Eqz, w.I32Eqz)
		setC()
		c.LocalGet(l)
		c.I64Const(0)
		c.LocalGet(l)
		c.Op(w.I64Sub, w.I64And)
	case opBLSMSK, opBLSR:
		c.LocalGet(l)
		c.Op(w.I64Eqz)
		setC()
		c.LocalGet(l)
		c.LocalGet(l)
		c.I64Const(1)
		c.Op(w.I64Sub)
		if op == opBLSMSK {
			c.Op(w.I64Xor)
		} else {
			c.Op(w.I64And)
		}
	case opBZHI:
		k := t.newI64()
		c.LocalGet(r)
		c.I64Const(255)
		c.Op(w.I64And)
		c.LocalTee(k)
		c.I64Const(W)
		c.Op(w.I64GeU)
		setC()
		c.LocalGet(l)
		c.I64Const(1)
		c.LocalGet(k)
		c.Op(w.I64Shl)
		c.I64Const(1)
		c.Op(w.I64Sub)
		c.I64Const(-1)
		c.LocalGet(k)
		c.I64Const(64)
		c.Op(w.I64LtU)
		c.Select()
		c.Op(w.I64And)
	case opMULX:
		rdx := t.newI64()
		t.readReg(x.RDX)
		c.LocalSet(rdx)
		lo, hi := t.newI64(), t.newI64()
		if n == 4 {
			c.LocalGet(rdx)
			t.mask(4)
			c.LocalGet(r)
			c.Op(w.I64Mul)
			c.LocalTee(lo)
			c.I64Const(32)
			c.Op(w.I64ShrU)
			c.LocalSet(hi)
		} else {
			c.LocalGet(rdx)
			c.LocalGet(r)
			c.Op(w.I64Mul)
			c.LocalSet(lo)
			t.umulh(rdx, r)
			c.LocalSet(hi)
		}
		ok := t.writeReg(b.(x.Reg), func() { c.LocalGet(lo); t.mask(n) })
		return ok && t.writeReg(a.(x.Reg), func() { c.LocalGet(hi); t.mask(n) })
	case opPDEP, opPEXT:
		// For each set bit of the mask r, lowest first: PDEP puts the
		// next bit of l there, PEXT takes the bit there to the next.
		bit, next := t.newI64(), t.newI64()
		c.I64Const(0)
		c.LocalSet(out)
		c.I64Const(1)
		c.LocalSet(bit)
		c.Block(w.Void)
		c.Loop(w.Void)
		c.LocalGet(r)
		c.Op(w.I64Eqz)
		c.BrIf(1)
		c.LocalGet(r)
		c.I64Const(0)
		c.LocalGet(r)
		c.Op(w.I64Sub, w.I64And)
		c.LocalSet(next)
		c.LocalGet(out)
		if op == opPDEP {
			c.LocalGet(next)
			c.I64Const(0)
			c.LocalGet(l)
			c.LocalGet(bit)
			c.Op(w.I64And, w.I64Eqz, w.I32Eqz)
			c.Select()
		} else {
			c.LocalGet(bit)
			c.I64Const(0)
			c.LocalGet(l)
			c.LocalGet(next)
			c.Op(w.I64And, w.I64Eqz, w.I32Eqz)
			c.Select()
		}
		c.Op(w.I64Or)
		c.LocalSet(out)
		c.LocalGet(r)
		c.LocalGet(next)
		c.I64Const(-1)
		c.Op(w.I64Xor, w.I64And)
		c.LocalSet(r)
		c.LocalGet(bit)
		c.I64Const(1)
		c.Op(w.I64Shl)
		c.LocalSet(bit)
		c.Br(0)
		c.End()
		c.End()
		c.LocalGet(out)
		updateFlags = false
	case opRORX, opSARX, opSHLX, opSHRX:
		c.LocalGet(l)
		if op == opSARX {
			t.sext(n)
		}
		c.LocalGet(r)
		c.I64Const(W - 1)
		c.Op(w.I64And)
		if op == opRORX && n == 4 {
			c.Op(w.I32WrapI64)
			c.LocalSet(t.e)
			c.Op(w.I32WrapI64)
			c.LocalGet(t.e)
			c.Op(w.I32Rotr, w.I64ExtendI32U)
		} else {
			c.Op(map[x.Op]byte{opRORX: w.I64Rotr, opSARX: w.I64ShrS, opSHLX: w.I64Shl, opSHRX: w.I64ShrU}[op])
		}
		updateFlags = false
	default:
		return false
	}
	t.mask(n)
	c.LocalSet(out)
	if updateFlags {
		t.setFlagsTo(^xArith, func() {
			t.logicFlags(out, n)
			c.I64Const(int64(sf | zf))
			c.Op(w.I64And)
			c.LocalGet(cflag)
			c.Op(w.I64Or)
		})
	}
	return t.writeReg(a.(x.Reg), func() { c.LocalGet(out) })
}

// crc32 translates CRC32 (CRC-32C), bit by bit.
func (t *xwtr) crc32() bool {
	_, a, b, _ := t.args()
	c := &t.c
	if t.cpu == nil || t.cpu.isa&isaSSE42 == 0 {
		return false
	}
	n := t.width(b)
	src, ok := t.operand(b, n, wasmjit.Load)
	if !ok {
		return false
	}
	ra, isReg := a.(x.Reg)
	if !isReg {
		return false
	}
	_, an, _ := regInfo(ra)
	acc := map[int]x.Reg{4: ra, 8: ra - x.RAX + x.EAX}[an]
	if acc == 0 {
		return false
	}
	crc, v, i := t.t0, t.t1, t.t2
	t.readReg(acc)
	c.LocalSet(crc)
	src.get()
	t.mask(n)
	c.LocalSet(v)
	// 32 bits at a time: crc ^= them, and a step for each.
	for half := 0; half < n; half += 4 {
		bits := int64(8 * min(4, n-half))
		c.LocalGet(crc)
		c.LocalGet(v)
		if half > 0 {
			c.I64Const(32)
			c.Op(w.I64ShrU)
		}
		c.I64Const(0xffffffff)
		c.Op(w.I64And, w.I64Xor)
		c.LocalSet(crc)
		c.I64Const(bits)
		c.LocalSet(i)
		c.Loop(w.Void)
		c.LocalGet(crc)
		c.I64Const(1)
		c.Op(w.I64ShrU)
		c.I64Const(0x82f63b78)
		c.I64Const(0)
		c.LocalGet(crc)
		c.I64Const(1)
		c.Op(w.I64And, w.I64Sub, w.I64And, w.I64Xor)
		c.LocalSet(crc)
		c.LocalGet(i)
		c.I64Const(1)
		c.Op(w.I64Sub)
		c.LocalTee(i)
		c.Op(w.I64Eqz, w.I32Eqz)
		c.BrIf(0)
		c.End()
	}
	return t.writeReg(ra, func() { c.LocalGet(crc) })
}

// cmpxchg16b translates CMPXCHG16B, whose operand is aligned: else the
// interpreter raises #GP.
func (t *xwtr) cmpxchg16b() bool {
	a := t.inst.Args[0]
	c := &t.c
	m, isMem := a.(x.Mem)
	if !isMem || t.cpu == nil || t.cpu.isa&isaCX16 == 0 || !t.address(m, true) {
		return false
	}
	c.LocalSet(t.va)
	c.LocalGet(t.va)
	c.I64Const(15)
	c.Op(w.I64And, w.I64Eqz, w.I32Eqz)
	c.If(w.Void)
	t.exitHere()
	c.End()
	regs := [4]uint32{t.newI64(), t.newI64(), t.newI64(), t.newI64()} // rax, rdx, rbx, rcx
	for k, r := range [4]x.Reg{x.RAX, x.RDX, x.RBX, x.RCX} {
		t.readReg(r)
		c.LocalSet(regs[k])
	}
	c.LocalGet(t.va)
	t.lookup(16, wasmjit.Modify)
	h := t.local(w.I32)
	c.LocalGet(t.h)
	c.LocalSet(h)
	lo, hi, match := t.t0, t.t1, t.newI64()
	for k, l := range [2]uint32{lo, hi} {
		c.LocalGet(h)
		c.Mem(w.I64Load, 0, 0, uint32(8*k))
		c.LocalSet(l)
	}
	c.LocalGet(lo)
	c.LocalGet(regs[0])
	c.Op(w.I64Eq)
	c.LocalGet(hi)
	c.LocalGet(regs[1])
	c.Op(w.I64Eq, w.I32And, w.I64ExtendI32U)
	c.LocalSet(match)
	c.LocalGet(match)
	c.Op(w.I32WrapI64)
	c.If(w.Void)
	for k, l := range [2]uint32{regs[2], regs[3]} {
		c.LocalGet(h)
		c.LocalGet(l)
		c.Mem(w.I64Store, 0, 0, uint32(8*k))
	}
	c.Else()
	t.writeReg(x.RAX, func() { c.LocalGet(lo) })
	t.writeReg(x.RDX, func() { c.LocalGet(hi) })
	c.End()
	t.setFlagsTo(^uint64(zf), func() {
		c.LocalGet(match)
		c.I64Const(6)
		c.Op(w.I64Shl)
	})
	return true
}

// cmpxchg8b translates CMPXCHG8B as the interpreter runs it: the quadword
// is written in any case, with ECX:EBX if it is EDX:EAX, or with itself,
// which then goes to EDX:EAX.
func (t *xwtr) cmpxchg8b() bool {
	a := t.inst.Args[0]
	c := &t.c
	m, isMem := a.(x.Mem)
	if !isMem || !t.address(m, true) {
		return false
	}
	c.LocalSet(t.va)
	regs := [4]uint32{t.newI64(), t.newI64(), t.newI64(), t.newI64()} // rax, rdx, rbx, rcx
	for k, r := range [4]x.Reg{x.RAX, x.RDX, x.RBX, x.RCX} {
		t.readReg(r)
		c.LocalSet(regs[k])
	}
	c.LocalGet(t.va)
	t.lookup(8, wasmjit.Modify)
	v, match := t.t0, t.newI64()
	t.loadH(8)
	c.LocalSet(v)
	pair := func(hi, lo uint32) {
		c.LocalGet(hi)
		c.I64Const(32)
		c.Op(w.I64Shl)
		c.LocalGet(lo)
		c.I64Const(0xffffffff)
		c.Op(w.I64And, w.I64Or)
	}
	c.LocalGet(v)
	pair(regs[1], regs[0])
	c.Op(w.I64Eq, w.I64ExtendI32U)
	c.LocalSet(match)
	t.storeH(8, func() {
		pair(regs[3], regs[2])
		c.LocalGet(v)
		c.LocalGet(match)
		c.Op(w.I32WrapI64)
		c.Select()
	})
	for k, r := range [2]x.Reg{x.RAX, x.RDX} {
		t.writeReg(r, func() {
			c.LocalGet(regs[k])
			c.LocalGet(v)
			if k == 1 {
				c.I64Const(32)
				c.Op(w.I64ShrU)
			} else {
				c.I64Const(0xffffffff)
				c.Op(w.I64And)
			}
			c.LocalGet(match)
			c.Op(w.I32WrapI64)
			c.Select()
		})
	}
	t.setFlagsTo(^uint64(zf), func() {
		c.LocalGet(match)
		c.I64Const(6)
		c.Op(w.I64Shl)
	})
	return true
}
