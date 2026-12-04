package x64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
)

// The string instructions for the translator to WebAssembly, as
// execute.go's stringOp runs them.

// stringOp translates MOVS, STOS, LODS, SCAS and CMPS, with REP, REPE and
// REPNE, as stringOp runs them: one element, or with REP and DF clear, as
// much of a MOVS or STOS as stays in the pages it starts in (repeat). A
// repeated one that is not done leaves the block at itself, to run again.
func (t *xwtr) stringOp() bool {
	op := t.inst.Op
	c := &t.c
	i := &t.inst
	if i.AddrSize != 64 {
		return false
	}
	n := 1
	switch op {
	case x.MOVSW, x.LODSW, x.CMPSW, x.SCASW, x.STOSW:
		n = 2
	case x.MOVSD, x.LODSD, x.CMPSD, x.SCASD, x.STOSD:
		n = 4
	case x.MOVSQ, x.LODSQ, x.CMPSQ, x.SCASQ, x.STOSQ:
		n = 8
	}
	rep := byte(0)
	for _, p := range i.Prefix {
		if p&x.PrefixIgnored == 0 && (byte(p) == 0xf2 || byte(p) == 0xf3) {
			rep = byte(p)
		}
	}
	kind := map[x.Op]int{x.MOVSB: 0, x.MOVSW: 0, x.MOVSD: 0, x.MOVSQ: 0, x.STOSB: 1, x.STOSW: 1, x.STOSD: 1, x.STOSQ: 1,
		x.LODSB: 2, x.LODSW: 2, x.LODSD: 2, x.LODSQ: 2}
	k, ok := kind[op]
	if !ok {
		k = 3 // SCAS, CMPS
	}
	cmps := op == x.CMPSB || op == x.CMPSW || op == x.CMPSD || op == x.CMPSQ
	at := t.at[t.k]
	rsi, rdi, rcx, rax := t.newI64(), t.newI64(), t.newI64(), t.newI64()
	for j, r := range [4]x.Reg{x.RSI, x.RDI, x.RCX, x.RAX} {
		t.readReg(r)
		c.LocalSet([4]uint32{rsi, rdi, rcx, rax}[j])
	}
	t.materialize()
	// The outer block: the instruction done, with the registers in their
	// locals written back at its end.
	c.Block(w.Void)
	if rep != 0 {
		c.LocalGet(rcx)
		c.Op(w.I64Eqz)
		c.BrIf(0)
	}
	dfl := t.newI64()
	c.LocalGet(xlRegs)
	c.Mem(w.I64Load, 0, 3, xrFlags)
	c.I64Const(int64(df))
	c.Op(w.I64And)
	c.LocalSet(dfl)
	if rep != 0 && (k == 0 || k == 1) {
		srcSeg := x.Reg(0)
		if m, ok := i.Args[1].(x.Mem); ok {
			srcSeg = m.Segment
		}
		if k == 1 || srcSeg != x.FS && srcSeg != x.GS {
			t.repeat(k, n, rsi, rdi, rcx, rax, dfl)
		}
	}
	// One element.
	step := t.newI64()
	c.I64Const(int64(-n))
	c.I64Const(int64(n))
	c.LocalGet(dfl)
	c.Op(w.I64Eqz, w.I32Eqz)
	c.Select()
	c.LocalSet(step)
	elem := func(arg x.Arg, access int) (uint32, bool) {
		m, ok := arg.(x.Mem)
		if !ok || !t.address(m, true) {
			return 0, false
		}
		t.lookup(n, access)
		h := t.local(w.I32)
		c.LocalGet(t.h)
		c.LocalSet(h)
		return h, true
	}
	switch k {
	case 0: // MOVS
		s, ok := elem(i.Args[1], wasmjit.Load)
		if !ok {
			return false
		}
		d, ok := elem(i.Args[0], wasmjit.Store)
		if !ok {
			return false
		}
		c.LocalGet(d)
		c.LocalGet(s)
		c.Mem(xload(n), 0, 0, 0)
		c.Mem(xstore(n), 0, 0, 0)
	case 1: // STOS
		d, ok := elem(i.Args[0], wasmjit.Store)
		if !ok {
			return false
		}
		c.LocalGet(d)
		c.LocalGet(rax)
		c.Mem(xstore(n), 0, 0, 0)
	case 2: // LODS
		s, ok := elem(i.Args[1], wasmjit.Load)
		if !ok {
			return false
		}
		c.LocalGet(s)
		c.Mem(xload(n), 0, 0, 0)
		c.LocalSet(t.t0)
		t.writeReg(acc(n), func() { c.LocalGet(t.t0) })
	default: // SCAS, CMPS: the flags of a - b
		var ha, hb uint32
		if cmps {
			if ha, ok = elem(i.Args[0], wasmjit.Load); !ok {
				return false
			}
			if hb, ok = elem(i.Args[1], wasmjit.Load); !ok {
				return false
			}
		} else if hb, ok = elem(i.Args[1], wasmjit.Load); !ok {
			return false
		}
		if cmps {
			c.LocalGet(ha)
			c.Mem(xload(n), 0, 0, 0)
		} else {
			c.LocalGet(rax)
			t.mask(n)
		}
		c.LocalSet(t.fa)
		c.LocalGet(hb)
		c.Mem(xload(n), 0, 0, 0)
		c.LocalSet(t.fb)
		c.LocalGet(t.fa)
		c.LocalGet(t.fb)
		c.Op(w.I64Sub)
		t.mask(n)
		c.LocalSet(t.fr)
		t.setFlags(xfSub, n)
		t.materialize()
	}
	if k == 0 || k == 2 || cmps {
		c.LocalGet(rsi)
		c.LocalGet(step)
		c.Op(w.I64Add)
		c.LocalSet(rsi)
	}
	if k != 2 {
		c.LocalGet(rdi)
		c.LocalGet(step)
		c.Op(w.I64Add)
		c.LocalSet(rdi)
	}
	if rep != 0 {
		c.LocalGet(rcx)
		c.I64Const(1)
		c.Op(w.I64Sub)
		c.LocalSet(rcx)
	}
	c.End()
	t.writeReg(x.RSI, func() { c.LocalGet(rsi) })
	t.writeReg(x.RDI, func() { c.LocalGet(rdi) })
	t.writeReg(x.RCX, func() { c.LocalGet(rcx) })
	if rep != 0 {
		// Again, at this instruction, unless done.
		c.LocalGet(rcx)
		c.Op(w.I64Eqz, w.I32Eqz)
		if k == 3 {
			c.LocalGet(t.fl)
			c.I64Const(int64(zf))
			c.Op(w.I64And, w.I64Eqz)
			if rep == 0xf3 {
				c.Op(w.I32Eqz)
			}
			c.Op(w.I32And)
		}
		c.If(w.Void)
		t.exit(t.k+1, func() { t.pushPC(at) }, wasmjit.ResultContinue)
		c.End()
	}
	return true
}

// repeat emits the interpreter's repeat: with DF clear, the elements of a
// MOVS (k 0) or STOS (k 1) that stay in the pages they start in, in one
// go, and the end of the instruction, branching out of the block that
// stringOp opened. If an element spans two pages, it goes on to one
// element at a time.
func (t *xwtr) repeat(k, n int, rsi, rdi, rcx, rax, dfl uint32) {
	c := &t.c
	size := int64(n)
	room, cnt, bytes := t.newI64(), t.newI64(), t.newI64()
	room4 := func(l uint32) { // (4096 - l&4095) / size
		c.I64Const(4096)
		c.LocalGet(l)
		c.I64Const(4095)
		c.Op(w.I64And, w.I64Sub)
		c.I64Const(size)
		c.Op(w.I64DivU)
	}
	c.LocalGet(dfl)
	c.Op(w.I64Eqz)
	c.If(w.Void)
	room4(rdi)
	if k == 0 {
		room4(rsi)
		c.LocalSet(room)
		c.LocalTee(cnt) // scratch
		c.LocalGet(room)
		c.LocalGet(cnt)
		c.LocalGet(room)
		c.Op(w.I64LtU)
		c.Select()
	}
	c.LocalSet(room)
	c.LocalGet(room)
	c.Op(w.I64Eqz, w.I32Eqz)
	c.If(w.Void)
	// k elements: min(count, room).
	c.LocalGet(rcx)
	c.LocalGet(room)
	c.LocalGet(rcx)
	c.LocalGet(room)
	c.Op(w.I64LtU)
	c.Select()
	c.LocalTee(cnt)
	c.I64Const(size)
	c.Op(w.I64Mul)
	c.LocalSet(bytes)
	var hs uint32
	if k == 0 {
		c.LocalGet(rsi)
		t.lookup(1, wasmjit.Load)
		hs = t.local(w.I32)
		c.LocalGet(t.h)
		c.LocalSet(hs)
	}
	c.LocalGet(rdi)
	t.lookup(1, wasmjit.Store)
	hd := t.local(w.I32)
	c.LocalGet(t.h)
	c.LocalSet(hd)
	if k == 1 {
		if n == 1 {
			c.LocalGet(hd)
			c.LocalGet(rax)
			c.Op(w.I32WrapI64)
			c.LocalGet(bytes)
			c.Op(w.I32WrapI64)
			c.MemoryFill(0)
		} else {
			// Element by element.
			p := t.local(w.I32)
			c.LocalGet(hd)
			c.LocalSet(p)
			c.Loop(w.Void)
			c.LocalGet(p)
			c.LocalGet(rax)
			c.Mem(xstore(n), 0, 0, 0)
			c.LocalGet(p)
			c.I32Const(int32(n))
			c.Op(w.I32Add)
			c.LocalTee(p)
			c.LocalGet(hd)
			c.LocalGet(bytes)
			c.Op(w.I32WrapI64, w.I32Add, w.I32LtU)
			c.BrIf(0)
			c.End()
		}
	} else {
		// A copy, but where the elements written are read again further
		// on: then element by element, as the interpreter.
		c.LocalGet(hd)
		c.LocalGet(hs)
		c.Op(w.I32GtU)
		c.LocalGet(hd)
		c.LocalGet(hs)
		c.Op(w.I32Sub)
		c.LocalGet(bytes)
		c.Op(w.I32WrapI64, w.I32LtU, w.I32And)
		c.If(w.Void)
		off := t.local(w.I32)
		c.I32Const(0)
		c.LocalSet(off)
		c.Loop(w.Void)
		c.LocalGet(hd)
		c.LocalGet(off)
		c.Op(w.I32Add)
		c.LocalGet(hs)
		c.LocalGet(off)
		c.Op(w.I32Add)
		c.Mem(xload(n), 0, 0, 0)
		c.Mem(xstore(n), 0, 0, 0)
		c.LocalGet(off)
		c.I32Const(int32(n))
		c.Op(w.I32Add)
		c.LocalTee(off)
		c.LocalGet(bytes)
		c.Op(w.I32WrapI64, w.I32LtU)
		c.BrIf(0)
		c.End()
		c.Else()
		c.LocalGet(hd)
		c.LocalGet(hs)
		c.LocalGet(bytes)
		c.Op(w.I32WrapI64)
		c.MemoryCopy(0, 0)
		c.End()
		c.LocalGet(rsi)
		c.LocalGet(bytes)
		c.Op(w.I64Add)
		c.LocalSet(rsi)
	}
	c.LocalGet(rdi)
	c.LocalGet(bytes)
	c.Op(w.I64Add)
	c.LocalSet(rdi)
	c.LocalGet(rcx)
	c.LocalGet(cnt)
	c.Op(w.I64Sub)
	c.LocalSet(rcx)
	c.Br(2) // out of stringOp's block: the instruction is done
	c.End()
	c.End()
}
