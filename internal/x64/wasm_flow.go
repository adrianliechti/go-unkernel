package x64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
)

// The stack and control flow for the translator to WebAssembly: PUSH, POP
// and LEAVE, calls, returns and jumps, which end a block or go on in it,
// SYSCALL, and PUSHFQ and POPFQ.

func (t *xwtr) push() (ok, end bool) {
	c := &t.c
	i := &t.inst
	_, a, _, _ := t.args()
	if stackWidth(i) != 8 {
		return false, false
	}
	var src xopnd
	switch b := a.(type) {
	case x.Reg, x.Imm:
		src, ok = t.operand(b, 8, wasmjit.Load)
		if !ok {
			return false, false
		}
	default:
		return false, false
	}
	src.get()
	c.LocalSet(t.t0)
	t.get(4)
	c.I64Const(8)
	c.Op(w.I64Sub)
	c.LocalTee(t.t1)
	t.lookup(8, wasmjit.Store)
	t.storeH(8, func() { c.LocalGet(t.t0) })
	c.LocalGet(t.t1)
	t.set(4)
	return true, false
}

// pop translates POP to a register.
func (t *xwtr) pop() (ok, end bool) {
	c := &t.c
	i := &t.inst
	_, a, _, _ := t.args()
	r, isReg := a.(x.Reg)
	if !isReg || stackWidth(i) != 8 {
		return false, false
	}
	if _, rn, _ := regInfo(r); rn != 8 {
		return false, false
	}
	t.get(4)
	t.lookup(8, wasmjit.Load)
	t.loadH(8)
	c.LocalSet(t.t0)
	t.get(4)
	c.I64Const(8)
	c.Op(w.I64Add)
	t.set(4)
	t.writeReg(r, func() { c.LocalGet(t.t0) })
	return true, false
}

// leaveFrame translates LEAVE.
func (t *xwtr) leaveFrame() (ok, end bool) {
	c := &t.c
	i := &t.inst
	if stackWidth(i) != 8 {
		return false, false
	}
	t.get(5)
	c.LocalTee(t.t1)
	t.lookup(8, wasmjit.Load)
	t.loadH(8)
	c.LocalSet(t.t0)
	c.LocalGet(t.t1)
	c.I64Const(8)
	c.Op(w.I64Add)
	t.set(4)
	c.LocalGet(t.t0)
	t.set(5)
	return true, false
}

// call translates CALL, which ends the block.
func (t *xwtr) call() (ok, end bool) {
	c := &t.c
	_, a, _, _ := t.args()
	// The target first, then the return address on the stack.
	if !t.branchTarget(a) {
		return false, false
	}
	c.LocalSet(t.t0)
	t.get(4)
	c.I64Const(8)
	c.Op(w.I64Sub)
	c.LocalTee(t.t1)
	t.lookup(8, wasmjit.Store)
	t.storeH(8, func() { t.pushPC(t.next()) })
	c.LocalGet(t.t1)
	t.set(4)
	t.target(t.next())
	t.exitEnd(func() { c.LocalGet(t.t0) }, wasmjit.ResultContinue)
	return true, true
}

// ret translates RET, which ends the block.
func (t *xwtr) ret() (ok, end bool) {
	c := &t.c
	_, a, _, _ := t.args()
	t.get(4)
	c.LocalTee(t.t1)
	t.lookup(8, wasmjit.Load)
	t.loadH(8)
	c.LocalSet(t.t0)
	c.LocalGet(t.t1)
	var pop int64
	if imm, ok := a.(x.Imm); ok {
		pop = int64(uint64(imm) & 0xffff)
	}
	c.I64Const(8 + pop)
	c.Op(w.I64Add)
	t.set(4)
	t.exitEnd(func() { c.LocalGet(t.t0) }, wasmjit.ResultContinue)
	return true, true
}

// jmp translates JMP: back to the block's start, on in the block at a
// target ahead in the page, or out of it.
func (t *xwtr) jmp() (ok, end bool) {
	c := &t.c
	_, a, _, _ := t.args()
	if rel, ok := a.(x.Rel); ok {
		to := int64(t.next()) + int64(rel)
		if t.again(to) {
			return true, true
		}
		// Ahead in the page: the block goes on there.
		if wasmFollow && to > int64(t.at[t.k]) && to < 4096 && t.k+1 < xMaxBlock {
			t.follow = to
			return true, false
		}
	}
	if !t.branchTarget(a) {
		return false, false
	}
	c.LocalSet(t.t0)
	t.exitEnd(func() { c.LocalGet(t.t0) }, wasmjit.ResultContinue)
	return true, true
}

// syscall translates SYSCALL, which ends the block for the kernel.
func (t *xwtr) syscall() (ok, end bool) {
	c := &t.c
	t.materialize()
	t.pushPC(t.next())
	t.set(1)
	c.LocalGet(xlRegs)
	c.Mem(w.I64Load, 0, 3, xrFlags)
	c.I64Const(bitsOf(^xArith))
	c.Op(w.I64And)
	c.LocalGet(t.fl)
	c.Op(w.I64Or)
	t.set(11)
	next := t.next()
	t.target(next)
	t.exitEnd(func() { t.pushPC(next) }, wasmjit.ResultSyscall)
	return true, true
}

// jcc translates Jcc, LOOP, LOOPE, LOOPNE, JRCXZ and JECXZ.
func (t *xwtr) jcc() (ok, end bool) {
	c := &t.c
	i := &t.inst
	op, a, _, _ := t.args()
	rel, ok := a.(x.Rel)
	if !ok {
		return false, false
	}
	to := int64(t.next()) + int64(rel)
	switch op {
	case x.LOOP, x.LOOPE, x.LOOPNE, x.JRCXZ, x.JECXZ:
		// RCX, or ECX, counted down by LOOP, and whether it is zero.
		r := x.RCX
		if i.AddrSize == 32 {
			r = x.ECX
		}
		loop := op != x.JRCXZ && op != x.JECXZ
		t.readReg(r)
		if loop {
			c.I64Const(1)
			c.Op(w.I64Sub)
			c.LocalSet(t.t0)
			t.writeReg(r, func() { c.LocalGet(t.t0) })
			t.readReg(r)
		}
		c.Op(w.I64Eqz)
		if loop {
			c.Op(w.I32Eqz)
		}
		switch op {
		case x.LOOPE, x.LOOPNE:
			cc, _ := ccOf(map[x.Op]x.Op{x.LOOPE: x.JE, x.LOOPNE: x.JNE}[op])
			t.cond(cc)
			c.Op(w.I32And)
		}
	default:
		cc, _ := ccOf(op)
		t.cond(cc)
	}
	c.If(w.Void)
	if !t.again(to) {
		t.exit(t.k+1, func() { t.pushPC(uint64(to)) }, wasmjit.ResultContinue)
	}
	c.End()
	if to >= 0 {
		t.target(uint64(to))
	}
	if to == int64(t.off) {
		// A branch back to the start ends the block, which is then a
		// loop of WebAssembly.
		next := t.next()
		t.exitEnd(func() { t.pushPC(next) }, wasmjit.ResultContinue)
		t.target(next)
		return true, true
	}
	return true, false
}

// branchTarget pushes where a jump or call to a goes.
func (t *xwtr) branchTarget(a x.Arg) bool {
	switch v := a.(type) {
	case x.Rel:
		to := int64(t.next()) + int64(v)
		t.pushPC(uint64(to))
		if to >= 0 {
			t.target(uint64(to))
		}
		return true
	case x.Reg:
		if _, n, _ := regInfo(v); n != 8 {
			return false
		}
		return t.readReg(v)
	case x.Mem:
		if !t.address(v, true) {
			return false
		}
		t.lookup(8, wasmjit.Load)
		t.loadH(8)
		return true
	}
	return false
}

// pushPopFlags translates PUSHFQ and POPFQ. POPFQ changes the flags that
// the interpreter lets a program change, but for TF, which it leaves the
// interpreter to set.
func (t *xwtr) pushPopFlags() bool {
	op := t.inst.Op
	c := &t.c
	if stackWidth(&t.inst) != 8 {
		return false
	}
	const tf, ac, id = 1 << 8, 1 << 18, 1 << 21
	t.materialize()
	if op == x.PUSHFQ {
		c.LocalGet(xlRegs)
		c.Mem(w.I64Load, 0, 3, xrFlags)
		c.I64Const(bitsOf(^uint64(xArith | 1<<16 | 1<<17)))
		c.Op(w.I64And)
		c.LocalGet(t.fl)
		c.Op(w.I64Or)
		c.LocalSet(t.t0)
		t.get(4)
		c.I64Const(8)
		c.Op(w.I64Sub)
		c.LocalTee(t.t1)
		t.lookup(8, wasmjit.Store)
		t.storeH(8, func() { c.LocalGet(t.t0) })
		c.LocalGet(t.t1)
		t.set(4)
		return true
	}
	t.get(4)
	t.lookup(8, wasmjit.Load)
	t.loadH(8)
	c.LocalTee(t.t0)
	c.I64Const(tf)
	c.Op(w.I64And, w.I64Eqz, w.I32Eqz)
	t.bail()
	t.get(4)
	c.I64Const(8)
	c.Op(w.I64Add)
	t.set(4)
	c.LocalGet(xlRegs)
	c.LocalGet(xlRegs)
	c.Mem(w.I64Load, 0, 3, xrFlags)
	c.I64Const(bitsOf(^uint64(df | tf | ac | id)))
	c.Op(w.I64And)
	c.LocalGet(t.t0)
	c.I64Const(int64(df | ac | id))
	c.Op(w.I64And, w.I64Or)
	c.I64Const(2)
	c.Op(w.I64Or)
	c.Mem(w.I64Store, 0, 3, xrFlags)
	t.setFlagsTo(^uint64(xArith), func() {
		c.LocalGet(t.t0)
		c.I64Const(int64(xArith))
		c.Op(w.I64And)
	})
	return true
}
