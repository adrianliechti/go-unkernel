package x64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
)

// The packed integers of SSE2, with WebAssembly's SIMD, which has most of
// them as they are: x86 sets no flags for them, not even when they
// saturate. And UCOMISD and its kin.

// packedOps are the instructions of a destination and a source that are
// one of WebAssembly's.
var packedOps = map[x.Op]uint32{
	x.PADDB: 0x6e, x.PADDW: 0x8e, x.PADDD: 0xae, x.PADDQ: 0xce,
	x.PSUBB: 0x71, x.PSUBW: 0x91, x.PSUBD: 0xb1, x.PSUBQ: 0xd1,
	x.PADDSB: 0x6f, x.PADDSW: 0x8f, x.PADDUSB: 0x70, x.PADDUSW: 0x90,
	x.PSUBSB: 0x72, x.PSUBSW: 0x92, x.PSUBUSB: 0x73, x.PSUBUSW: 0x93,
	x.PMINUB: 0x77, x.PMAXUB: 0x79, x.PMINSW: 0x96, x.PMAXSW: 0x98,
	x.PAVGB: 0x7b, x.PAVGW: 0x9b, x.PMULLW: 0x95, x.PMADDWD: 0xba,
	x.PCMPGTB: 0x27, x.PCMPGTW: 0x31, x.PCMPGTD: 0x3b,
	x.PACKSSWB: 0x65, x.PACKUSWB: 0x66, x.PACKSSDW: 0x85,
}

// unpacks are the unpacking instructions: the size of their elements, and
// whether they take the high halves.
var unpacks = map[x.Op][2]int{
	x.PUNPCKLBW: {1, 0}, x.PUNPCKLWD: {2, 0}, x.PUNPCKLDQ: {4, 0}, x.PUNPCKLQDQ: {8, 0},
	x.PUNPCKHBW: {1, 1}, x.PUNPCKHWD: {2, 1}, x.PUNPCKHDQ: {4, 1}, x.PUNPCKHQDQ: {8, 1},
}

// shifts are the shifts of lanes by a constant: the size of the lanes, and
// WebAssembly's shift.
var shifts = map[x.Op][2]uint32{
	x.PSLLW: {2, 0x8b}, x.PSLLD: {4, 0xab}, x.PSLLQ: {8, 0xcb},
	x.PSRLW: {2, 0x8d}, x.PSRLD: {4, 0xad}, x.PSRLQ: {8, 0xcd},
	x.PSRAW: {2, 0x8c}, x.PSRAD: {4, 0xac},
}

// packed translates the SSE2 instructions of packed integers that it
// takes.
func (t *xwtr) packed() bool {
	c := &t.c
	i := &t.inst
	op := i.Op
	d, isX := xmmOf(i.Args[0])
	if !isX {
		return false
	}
	dst := func() { c.LocalGet(xlRegs); c.V128Load(0, ymmOff(d)) }
	if sh, ok := shifts[op]; ok {
		// Of a constant: by the lane's size or more leaves zeros, or the
		// sign.
		k, isImm := i.Args[1].(x.Imm)
		if !isImm {
			return false
		}
		bits := uint64(8 * sh[0])
		arith := op == x.PSRAW || op == x.PSRAD
		t.putXMM(d, func() {
			switch {
			case uint64(k) < bits:
				dst()
				c.I32Const(int32(k))
				c.SIMD(sh[1])
			case arith:
				dst()
				c.I32Const(int32(bits - 1))
				c.SIMD(sh[1])
			default:
				c.V128Const([16]byte{})
			}
		})
		return true
	}
	switch op {
	case x.PSLLDQ, x.PSRLDQ:
		k, isImm := i.Args[1].(x.Imm)
		if !isImm {
			return false
		}
		// Bytes of the register, or of zeros (16 on).
		var lanes [16]byte
		for j := range lanes {
			from := j + int(k)
			if op == x.PSLLDQ {
				from = j - int(k)
			}
			if from >= 0 && from < 16 && k < 16 {
				lanes[j] = byte(from)
			} else {
				lanes[j] = 16
			}
		}
		t.putXMM(d, func() {
			dst()
			c.V128Const([16]byte{})
			c.Shuffle(lanes)
		})
		return true
	case x.PSHUFD, x.PSHUFLW, x.PSHUFHW:
		k, isImm := i.Args[2].(x.Imm)
		if !isImm {
			return false
		}
		src, ok := t.v128(i.Args[1], true)
		if !ok {
			return false
		}
		var lanes [16]byte
		for j := range lanes {
			lanes[j] = byte(j)
		}
		pick := func(at, size int) {
			for e := range 4 {
				sel := int(k) >> (2 * e) & 3
				for b := range size {
					lanes[at+e*size+b] = byte(at + sel*size + b)
				}
			}
		}
		switch op {
		case x.PSHUFD:
			pick(0, 4)
		case x.PSHUFLW:
			pick(0, 2)
		default:
			pick(8, 2)
		}
		t.putXMM(d, func() {
			src()
			src()
			c.Shuffle(lanes)
		})
		return true
	}
	if u, ok := unpacks[op]; ok {
		src, ok := t.v128(i.Args[1], true)
		if !ok {
			return false
		}
		size, half := u[0], u[1]
		var lanes [16]byte
		for e := range 8 / size {
			for b := range size {
				from := 8*half + e*size + b
				lanes[2*e*size+b] = byte(from)
				lanes[(2*e+1)*size+b] = byte(16 + from)
			}
		}
		t.putXMM(d, func() {
			dst()
			src()
			c.Shuffle(lanes)
		})
		return true
	}
	code, ok := packedOps[op]
	if op == x.PMULUDQ {
		code, ok = 0xd5, true // i64x2.mul of the low halves
	}
	if !ok {
		return false
	}
	src, ok := t.v128(i.Args[1], true)
	if !ok {
		return false
	}
	t.putXMM(d, func() {
		dst()
		if op == x.PMULUDQ {
			low := [16]byte{0xff, 0xff, 0xff, 0xff, 8: 0xff, 0xff, 0xff, 0xff}
			c.V128Const(low)
			c.SIMD(w.V128And)
			src()
			c.V128Const(low)
			c.SIMD(w.V128And)
		} else {
			src()
		}
		c.SIMD(code)
	})
	return true
}

// comis translates UCOMISD, COMISD, UCOMISS and COMISS: ZF and CF of the
// comparison, the other arithmetic flags clear. A NaN or a denormal
// operand, which may raise an exception, is the interpreter's.
func (t *xwtr) comis(op x.Op, a, b x.Arg) bool {
	c := &t.c
	n := 8
	if op == x.UCOMISS || op == x.COMISS {
		n = 4
	}
	da, isX := xmmOf(a)
	if !isX {
		return false
	}
	ty, load, cmp, abs := w.F64, byte(w.F64Load), byte(w.F64CmpDelta), byte(w.F32Abs+w.F64Delta)
	if n == 4 {
		ty, load, cmp, abs = w.F32, w.F32Load, 0, w.F32Abs
	}
	l, r := t.local(ty), t.local(ty)
	c.LocalGet(xlRegs)
	c.Mem(load, 0, 0, ymmOff(da))
	c.LocalSet(l)
	switch v := b.(type) {
	case x.Mem:
		h, ok := t.vmem(v, n, wasmjit.Load, false)
		if !ok {
			return false
		}
		c.LocalGet(h)
		c.Mem(load, 0, 0, 0)
	case x.Reg:
		s, isX := xmmOf(v)
		if !isX {
			return false
		}
		c.LocalGet(xlRegs)
		c.Mem(load, 0, 0, ymmOff(s))
	default:
		return false
	}
	c.LocalSet(r)
	// Not a NaN, and zero or at least the least normal number: |v| is
	// not less than it unless it is zero.
	least := func(v uint32) {
		c.LocalGet(v)
		c.LocalGet(v)
		c.Op(w.F32Ne + cmp)
		c.LocalGet(v)
		c.Op(abs)
		if n == 8 {
			c.F64Const(0x1p-1022)
		} else {
			c.F32Const(0x1p-126)
		}
		c.Op(w.F32Lt + cmp)
		c.LocalGet(v)
		if n == 8 {
			c.F64Const(0)
		} else {
			c.F32Const(0)
		}
		c.Op(w.F32Ne+cmp, w.I32And, w.I32Or)
	}
	least(l)
	least(r)
	c.Op(w.I32Or)
	c.If(w.Void)
	t.exitHere()
	c.End()
	t.materialize()
	c.LocalGet(t.fl)
	c.I64Const(bitsOf(^arithmeticFlags))
	c.Op(w.I64And)
	c.LocalGet(l)
	c.LocalGet(r)
	c.Op(w.F32Lt+cmp, w.I64ExtendI32U)
	c.LocalGet(l)
	c.LocalGet(r)
	c.Op(w.F32Eq+cmp, w.I64ExtendI32U)
	c.I64Const(6) // ZF
	c.Op(w.I64Shl, w.I64Or, w.I64Or)
	c.LocalSet(t.fl)
	t.fdirty = true
	return true
}
