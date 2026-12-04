package x64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
)

// The SSE and AVX instructions that the translator to WebAssembly takes:
// the moves, the bitwise operations, and the byte comparisons and masks
// that string functions use. XMM and YMM registers are where struct
// kw_x64_regs has them; the moves and logic of 16 bytes are WebAssembly's
// SIMD.

const (
	xrXCR0 = 288
	xrYMM  = 448
)

func ymmOff(n int) uint32 { return xrYMM + 32*uint32(n) }

// xmmOf says which XMM register a is.
func xmmOf(a x.Arg) (int, bool) {
	r, ok := a.(x.Reg)
	if !ok || r < x.X0 || r > x.X15 {
		return 0, false
	}
	return int(r - x.X0), true
}

// vmem looks up the memory of operand m, size bytes, for access, leaving
// the kernel's address in a local of its own that it returns. aligned
// leaves a misaligned address to the interpreter, which faults (#GP).
func (t *xwtr) vmem(m x.Mem, size int, access int, aligned bool) (uint32, bool) {
	c := &t.c
	if !t.address(m, true) {
		return 0, false
	}
	if aligned {
		c.LocalTee(t.va)
		c.Op(w.I32WrapI64)
		c.I32Const(int32(size - 1))
		c.Op(w.I32And)
		c.If(w.Void)
		t.exitHere()
		c.End()
		c.LocalGet(t.va)
	}
	t.lookup(size, access)
	h := t.local(w.I32)
	c.LocalGet(t.h)
	c.LocalSet(h)
	return h, true
}

// v128 prepares the 16 bytes of operand a, an XMM register or memory, to
// be pushed.
func (t *xwtr) v128(a x.Arg, aligned bool) (func(), bool) {
	c := &t.c
	if n, ok := xmmOf(a); ok {
		return func() { t.xget(n) }, true
	}
	m, ok := a.(x.Mem)
	if !ok {
		return nil, false
	}
	h, ok := t.vmem(m, 16, wasmjit.Load, aligned)
	if !ok {
		return nil, false
	}
	return func() { c.LocalGet(h); c.V128Load(0, 0) }, true
}

// putXMM stores the 16 bytes that v pushes to the low half of YMM n.
func (t *xwtr) putXMM(n int, v func()) {
	if t.lane != nil {
		v()
		t.c.LocalSet(t.lane[n])
		return
	}
	t.c.LocalGet(xlRegs)
	v()
	t.c.V128Store(0, ymmOff(n))
}

// sse translates the SSE instructions that it takes.
func (t *xwtr) sse() (ok bool) {
	c := &t.c
	i := &t.inst
	a, b := i.Args[0], i.Args[1]
	for _, arg := range i.Args[:2] {
		if r, isReg := arg.(x.Reg); isReg && r >= x.M0 && r <= x.M7 {
			return false // MMX
		}
	}
	switch op := i.Op; op {
	case x.MOVNTDQA, x.LDDQU:
		d, isX := xmmOf(a)
		_, isMem := b.(x.Mem)
		if !isX || !isMem || !t.has(map[x.Op]uint64{x.MOVNTDQA: isaSSE41, x.LDDQU: isaSSE3}[op]) {
			return false
		}
		v, ok := t.v128(b, op == x.MOVNTDQA)
		if !ok {
			return false
		}
		t.putXMM(d, v)
		return true
	case x.MOVAPS, x.MOVAPD, x.MOVDQA, x.MOVNTDQ, x.MOVNTPS, x.MOVNTPD, x.MOVUPS, x.MOVUPD, x.MOVDQU:
		aligned := op != x.MOVUPS && op != x.MOVUPD && op != x.MOVDQU
		if d, isX := xmmOf(a); isX {
			v, ok := t.v128(b, aligned)
			if !ok {
				return false
			}
			t.putXMM(d, v)
			return true
		}
		m, isMem := a.(x.Mem)
		s, isX := xmmOf(b)
		if !isMem || !isX {
			return false
		}
		h, ok := t.vmem(m, 16, wasmjit.Store, aligned)
		if !ok {
			return false
		}
		c.LocalGet(h)
		c.LocalGet(xlRegs)
		c.V128Load(0, ymmOff(s))
		c.V128Store(0, 0)
		return true
	case x.MOVD, x.MOVQ, x.MOVSS, x.MOVSD_XMM:
		n := 8
		if op == x.MOVD || op == x.MOVSS {
			n = 4
		}
		// The value, n bytes, in t0.
		_, fromMem := b.(x.Mem)
		switch v := b.(type) {
		case x.Mem:
			h, ok := t.vmem(v, n, wasmjit.Load, false)
			if !ok {
				return false
			}
			c.LocalGet(h)
			c.Mem(xload(n), 0, 0, 0)
		case x.Reg:
			if s, isX := xmmOf(v); isX {
				c.LocalGet(xlRegs)
				c.Mem(xload(n), 0, 0, ymmOff(s))
			} else if t.readReg(v) {
				t.mask(n)
			} else {
				return false
			}
		default:
			return false
		}
		c.LocalSet(t.t0)
		switch v := a.(type) {
		case x.Reg:
			if d, isX := xmmOf(v); isX {
				if op == x.MOVD || op == x.MOVQ || fromMem {
					// The rest of the low 128 bits are zeros.
					c.LocalGet(xlRegs)
					c.LocalGet(t.t0)
					c.Mem(w.I64Store, 0, 3, ymmOff(d))
					c.LocalGet(xlRegs)
					c.I64Const(0)
					c.Mem(w.I64Store, 0, 3, ymmOff(d)+8)
				} else {
					c.LocalGet(xlRegs)
					c.LocalGet(t.t0)
					c.Mem(xstore(n), 0, 0, ymmOff(d))
				}
				return true
			}
			return t.writeReg(v, func() { c.LocalGet(t.t0) })
		case x.Mem:
			h, ok := t.vmem(v, n, wasmjit.Store, false)
			if !ok {
				return false
			}
			c.LocalGet(h)
			c.LocalGet(t.t0)
			c.Mem(xstore(n), 0, 0, 0)
			return true
		}
		return false
	case x.PXOR, x.XORPD, x.XORPS, x.PAND, x.ANDPD, x.ANDPS, x.POR, x.ORPD, x.ORPS, x.PANDN, x.ANDNPD, x.ANDNPS,
		x.PCMPEQB, x.PCMPEQW, x.PCMPEQD, x.PSHUFB:
		d, isX := xmmOf(a)
		if !isX || op == x.PSHUFB && !t.has(isaSSSE3) {
			return false
		}
		s, ok := t.v128(b, true)
		if !ok {
			return false
		}
		t.putXMM(d, func() {
			dst := func() { t.xget(d) }
			switch op {
			case x.PANDN, x.ANDNPD, x.ANDNPS: // ^d & s
				s()
				dst()
				c.SIMD(w.V128AndNot)
			case x.PSHUFB: // d's bytes that s names, or zero where s's top bit is set
				dst()
				s()
				var m [16]byte
				for k := range m {
					m[k] = 0x8f
				}
				c.V128Const(m)
				c.SIMD(w.V128And)
				c.SIMD(w.I8x16Swizzle)
			default:
				dst()
				s()
				c.SIMD(map[x.Op]uint32{
					x.PXOR: w.V128Xor, x.XORPD: w.V128Xor, x.XORPS: w.V128Xor,
					x.PAND: w.V128And, x.ANDPD: w.V128And, x.ANDPS: w.V128And,
					x.POR: w.V128Or, x.ORPD: w.V128Or, x.ORPS: w.V128Or,
					x.PCMPEQB: w.I8x16Eq, x.PCMPEQW: w.I16x8Eq, x.PCMPEQD: w.I32x4Eq,
				}[op])
			}
		})
		return true
	case x.UCOMISD, x.COMISD, x.UCOMISS, x.COMISS:
		return t.comis(op, a, b)
	case x.MOVMSKPS, x.MOVMSKPD:
		r, isReg := a.(x.Reg)
		s, isX := xmmOf(b)
		if !isReg || !isX {
			return false
		}
		return t.writeReg(r, func() {
			c.LocalGet(xlRegs)
			c.V128Load(0, ymmOff(s))
			if op == x.MOVMSKPS {
				c.SIMD(0xa4) // i32x4.bitmask
			} else {
				c.SIMD(0xc4) // i64x2.bitmask
			}
			c.Op(w.I64ExtendI32U)
		})
	case x.PMOVMSKB:
		r, isReg := a.(x.Reg)
		s, isX := xmmOf(b)
		if !isReg || !isX {
			return false
		}
		return t.writeReg(r, func() {
			t.xget(s)
			c.SIMD(w.I8x16Bitmask)
			c.Op(w.I64ExtendI32U)
		})
	}
	return t.try(t.packed) || t.try(t.sseFloat)
}

// avx translates the AVX moves and VZEROUPPER, which the guest may run
// only if XCR0 enables the YMM registers: otherwise the interpreter says.
func (t *xwtr) avx() bool {
	c := &t.c
	i := &t.inst
	if t.cpu == nil || !isVEX(i) || !t.cpu.vexEnabled(i) {
		return false
	}
	a, b := i.Args[0], i.Args[1]
	switch op := i.Op; op {
	case x.VZEROUPPER, x.VMOVAPS, x.VMOVAPD, x.VMOVDQA, x.VMOVUPS, x.VMOVUPD, x.VMOVDQU, x.VLDDQU,
		x.VMOVNTPS, x.VMOVNTPD, x.VMOVNTDQ, x.VMOVNTDQA:
	default:
		return false
	}
	// XCR0.
	c.LocalGet(xlRegs)
	c.Mem(w.I64Load, 0, 3, xrXCR0)
	c.I64Const(6)
	c.Op(w.I64And)
	c.I64Const(6)
	c.Op(w.I64Ne)
	c.If(w.Void)
	t.exitHere()
	c.End()
	var zero [16]byte
	if i.Op == x.VZEROUPPER {
		for n := range 16 {
			c.LocalGet(xlRegs)
			c.V128Const(zero)
			c.V128Store(0, ymmOff(n)+16)
		}
		return true
	}
	aligned := i.Op != x.VMOVUPS && i.Op != x.VMOVUPD && i.Op != x.VMOVDQU && i.Op != x.VLDDQU
	if d, size, isV := vectorReg(a); isV {
		// From a register or memory, to all of a YMM register or to an
		// XMM register with zeros above.
		var halves [2]func()
		if s, ssize, isV := vectorReg(b); isV {
			if ssize != size {
				return false
			}
			for k := range 2 {
				off := ymmOff(s) + 16*uint32(k)
				halves[k] = func() { c.LocalGet(xlRegs); c.V128Load(0, off) }
			}
		} else if m, isMem := b.(x.Mem); isMem && i.MemBytes == size {
			h, ok := t.vmem(m, size, wasmjit.Load, aligned)
			if !ok {
				return false
			}
			for k := range 2 {
				off := 16 * uint32(k)
				halves[k] = func() { c.LocalGet(h); c.V128Load(0, off) }
			}
		} else {
			return false
		}
		// Both halves are read before either is written.
		lo, hi := t.local(w.V128), t.local(w.V128)
		halves[0]()
		c.LocalSet(lo)
		if size == 32 {
			halves[1]()
			c.LocalSet(hi)
		}
		t.putXMM(d, func() { c.LocalGet(lo) })
		c.LocalGet(xlRegs)
		if size == 32 {
			c.LocalGet(hi)
		} else {
			c.V128Const(zero)
		}
		c.V128Store(0, ymmOff(d)+16)
		return true
	}
	m, isMem := a.(x.Mem)
	s, size, isV := vectorReg(b)
	if !isMem || !isV || i.MemBytes != size {
		return false
	}
	h, ok := t.vmem(m, size, wasmjit.Store, aligned)
	if !ok {
		return false
	}
	for k := uint32(0); k < uint32(size); k += 16 {
		c.LocalGet(h)
		c.LocalGet(xlRegs)
		c.V128Load(0, ymmOff(s)+k)
		c.V128Store(0, k)
	}
	return true
}
