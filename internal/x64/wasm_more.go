package x64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
)

// More of the integer instructions for the translator to WebAssembly, as
// the interpreter runs them (integer.go's shift, bmi.go, execute.go's
// string instructions).

// newI64 is a fresh i64 local.
func (t *xwtr) newI64() uint32 { return t.local(w.I64) }

// setFlagsTo sets the arithmetic flags to (fl & keep) | the i64 that f
// pushes.
func (t *xwtr) setFlagsTo(keep uint64, f func()) {
	c := &t.c
	t.materialize()
	c.LocalGet(t.fl)
	c.I64Const(bitsOf(keep))
	c.Op(w.I64And)
	f()
	c.Op(w.I64Or)
	c.LocalSet(t.fl)
	t.fdirty = true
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
func (t *xwtr) bitCount(op x.Op, a, b x.Arg, n int) bool {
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
func (t *xwtr) movbe(a, b x.Arg, n int) bool {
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
func (t *xwtr) flagOp(op x.Op) bool {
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
func (t *xwtr) bmi(op x.Op) bool {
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
func (t *xwtr) crc32(a, b x.Arg) bool {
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
func (t *xwtr) cmpxchg16b(a x.Arg) bool {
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

// stringOp translates MOVS, STOS, LODS, SCAS and CMPS, with REP, REPE and
// REPNE, as stringOp runs them: one element, or with REP and DF clear, as
// much of a MOVS or STOS as stays in the pages it starts in (repeat). A
// repeated one that is not done leaves the block at itself, to run again.
func (t *xwtr) stringOp(op x.Op) bool {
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

// cmpxchg8b translates CMPXCHG8B as the interpreter runs it: the quadword
// is written in any case, with ECX:EBX if it is EDX:EAX, or with itself,
// which then goes to EDX:EAX.
func (t *xwtr) cmpxchg8b(a x.Arg) bool {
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

// mxcsr translates LDMXCSR and STMXCSR, and their VEX forms: a value with
// a reserved bit set is the interpreter's to fault on.
func (t *xwtr) mxcsr(op x.Op, a x.Arg) bool {
	c := &t.c
	m, isMem := a.(x.Mem)
	if !isMem || !t.address(m, true) {
		return false
	}
	if op == x.STMXCSR || op == x.VSTMXCSR {
		t.lookup(4, wasmjit.Store)
		c.LocalGet(t.h)
		c.LocalGet(xlRegs)
		c.Mem(w.I32Load, 0, 2, xrMXCSR)
		c.Mem(w.I32Store, 0, 0, 0)
		return true
	}
	t.lookup(4, wasmjit.Load)
	v := t.local(w.I32)
	c.LocalGet(t.h)
	c.Mem(w.I32Load, 0, 0, 0)
	c.LocalTee(v)
	c.I32Const(16)
	c.Op(w.I32ShrU)
	t.bail()
	c.LocalGet(xlRegs)
	c.LocalGet(v)
	c.Mem(w.I32Store, 0, 2, xrMXCSR)
	return true
}

// pushPopFlags translates PUSHFQ and POPFQ. POPFQ changes the flags that
// the interpreter lets a program change, but for TF, which it leaves the
// interpreter to set.
func (t *xwtr) pushPopFlags(op x.Op) bool {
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
