package wasm

import (
	w "github.com/adrianliechti/roomette/internal/wasm"
	"github.com/adrianliechti/roomette/internal/x64"
	x "golang.org/x/arch/x86/x86asm"
)

// The packed integers of SSE2, SSSE3 and SSE4 for the translator to
// WebAssembly, whose SIMD has most of them as they are: x86 sets no flags
// for them, not even when they saturate.

// ssePacked are the instructions of a destination and a source that are
// one of WebAssembly's.
var ssePacked = map[x.Op]uint32{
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
	c := &t.C
	i := &t.inst
	op := i.Op
	d, isX := xmmOf(i.Args[0])
	if !isX {
		return false
	}
	dst := func() { t.xget(d) }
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
	code, ok := ssePacked[op]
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

// sseNeeds is the feature that an instruction of SSSE3, SSE4.1 or SSE4.2
// that sseInt takes needs.
var sseNeeds = map[x.Op]uint64{
	x.PABSB: x64.IsaSSSE3, x.PABSW: x64.IsaSSSE3, x.PABSD: x64.IsaSSSE3, x.PSIGNB: x64.IsaSSSE3, x.PSIGNW: x64.IsaSSSE3, x.PSIGND: x64.IsaSSSE3,
	x.PHADDW: x64.IsaSSSE3, x.PHADDD: x64.IsaSSSE3, x.PHSUBW: x64.IsaSSSE3, x.PHSUBD: x64.IsaSSSE3, x.PHADDSW: x64.IsaSSSE3, x.PHSUBSW: x64.IsaSSSE3,
	x.PMADDUBSW: x64.IsaSSSE3, x.PMULHRSW: x64.IsaSSSE3, x.PALIGNR: x64.IsaSSSE3,
	x.PMINSB: x64.IsaSSE41, x.PMINSD: x64.IsaSSE41, x.PMINUW: x64.IsaSSE41, x.PMINUD: x64.IsaSSE41,
	x.PMAXSB: x64.IsaSSE41, x.PMAXSD: x64.IsaSSE41, x.PMAXUW: x64.IsaSSE41, x.PMAXUD: x64.IsaSSE41,
	x.PMULLD: x64.IsaSSE41, x.PMULDQ: x64.IsaSSE41, x.PCMPEQQ: x64.IsaSSE41, x.PCMPGTQ: x64.IsaSSE42, x.PACKUSDW: x64.IsaSSE41,
	x.PBLENDW: x64.IsaSSE41, x.PBLENDVB: x64.IsaSSE41, x.MPSADBW: x64.IsaSSE41, x.PHMINPOSUW: x64.IsaSSE41,
	x.PMOVSXBW: x64.IsaSSE41, x.PMOVSXBD: x64.IsaSSE41, x.PMOVSXBQ: x64.IsaSSE41, x.PMOVSXWD: x64.IsaSSE41, x.PMOVSXWQ: x64.IsaSSE41, x.PMOVSXDQ: x64.IsaSSE41,
	x.PMOVZXBW: x64.IsaSSE41, x.PMOVZXBD: x64.IsaSSE41, x.PMOVZXBQ: x64.IsaSSE41, x.PMOVZXWD: x64.IsaSSE41, x.PMOVZXWQ: x64.IsaSSE41, x.PMOVZXDQ: x64.IsaSSE41,
}

// An sseWiden is a PMOVSX or PMOVZX: of the low bytes of its source.
type sseWiden struct {
	times  int  // extends
	from   int  // bytes of the source
	size   int  // of an element of the source, as w.VExtend has it
	signed bool // or zero
}

var sseWidens = map[x.Op]sseWiden{
	x.PMOVSXBW: {1, 8, 0, true}, x.PMOVSXBD: {2, 4, 0, true}, x.PMOVSXBQ: {3, 2, 0, true},
	x.PMOVSXWD: {1, 8, 1, true}, x.PMOVSXWQ: {2, 4, 1, true}, x.PMOVSXDQ: {1, 8, 2, true},
	x.PMOVZXBW: {1, 8, 0, false}, x.PMOVZXBD: {2, 4, 0, false}, x.PMOVZXBQ: {3, 2, 0, false},
	x.PMOVZXWD: {1, 8, 1, false}, x.PMOVZXWQ: {2, 4, 1, false}, x.PMOVZXDQ: {1, 8, 2, false},
}

// sseShiftOps are the shifts by the count in a register: the bytes of an
// element, and the instruction of WebAssembly.
var sseShiftOps = map[x.Op][2]uint32{
	x.PSLLW: {2, 0x8b}, x.PSLLD: {4, 0xab}, x.PSLLQ: {8, 0xcb},
	x.PSRLW: {2, 0x8d}, x.PSRLD: {4, 0xad}, x.PSRLQ: {8, 0xcd},
	x.PSRAW: {2, 0x8c}, x.PSRAD: {4, 0xac},
}

// sseTwo are the instructions of WebAssembly that are one of SSE4.1 of two
// vectors.
var sseTwo = map[x.Op]uint32{
	x.PMINSB: 0x76, x.PMINSD: 0xb6, x.PMINUW: 0x97, x.PMINUD: 0xb7,
	x.PMAXSB: 0x78, x.PMAXSD: 0xb8, x.PMAXUW: 0x99, x.PMAXUD: 0xb9,
	x.PMULLD: 0xb5, x.PCMPEQQ: 0xd6, x.PCMPGTQ: 0xd9, x.PACKUSDW: 0x86,
}

// sseInt translates the integers of SSE that packed leaves: the shifts by
// a register, the high halves of products, PSADBW, the inserts and
// extracts of elements, and those of SSSE3 and SSE4.1.
func (t *xwtr) sseInt() bool {
	c := &t.C
	i := &t.inst
	op := i.Op
	a, b := i.Args[0], i.Args[1]
	imm := 0
	if v, ok := i.Args[2].(x.Imm); ok {
		imm = int(v)
	}
	// Extracts and inserts of an element.
	switch op {
	case x.PEXTRW, x.PEXTRB, x.PEXTRD, x.PEXTRQ, x.EXTRACTPS:
		s, isX := xmmOf(b)
		if !isX || op != x.PEXTRW && !t.has(x64.IsaSSE41) {
			return false
		}
		size := map[x.Op]int{x.PEXTRW: 2, x.PEXTRB: 1, x.PEXTRD: 4, x.PEXTRQ: 8, x.EXTRACTPS: 4}[op]
		e := imm & (16/size - 1)
		v := t.Tmp(w.I64)
		t.xget(s)
		switch size {
		case 1:
			c.SIMDLane(w.I8x16Extract, byte(e))
			c.Op(w.I64ExtendI32U)
		case 2:
			c.SIMDLane(w.I16x8Extract, byte(e))
			c.Op(w.I64ExtendI32U)
		case 4:
			c.SIMDLane(w.I32x4Extract, byte(e))
			c.Op(w.I64ExtendI32U)
		default:
			c.SIMDLane(w.I64x2Extract, byte(e))
		}
		c.LocalSet(v)
		switch dst := a.(type) {
		case x.Reg:
			return t.writeReg(dst, func() { c.LocalGet(v) })
		case x.Mem:
			h, ok := t.vmem(dst, size, w.Store, false)
			if !ok {
				return false
			}
			c.LocalGet(h)
			c.LocalGet(v)
			c.Mem(xstore(size), 0, 0, 0)
			return true
		}
		return false
	case x.PINSRW, x.PINSRB, x.PINSRD, x.PINSRQ, x.INSERTPS:
		d, isX := xmmOf(a)
		if !isX || op != x.PINSRW && !t.has(x64.IsaSSE41) {
			return false
		}
		size := map[x.Op]int{x.PINSRW: 2, x.PINSRB: 1, x.PINSRD: 4, x.PINSRQ: 8, x.INSERTPS: 4}[op]
		v := t.Tmp(w.I64)
		e := imm & (16/size - 1)
		if op == x.INSERTPS {
			e = imm >> 4 & 3
			if s, isX := xmmOf(b); isX {
				t.xget(s)
				c.SIMDLane(w.I32x4Extract, byte(imm>>6&3))
				c.Op(w.I64ExtendI32U)
			} else if m, isMem := b.(x.Mem); isMem && t.lane == nil {
				h, ok := t.vmem(m, 4, w.Load, false)
				if !ok {
					return false
				}
				c.LocalGet(h)
				c.Mem(w.I64Load32U, 0, 0, 0)
			} else {
				return false
			}
		} else {
			bytes := size
			if op == x.PINSRW || op == x.PINSRB {
				bytes = 4 // of a register, its low bytes
			}
			if m, isMem := b.(x.Mem); isMem {
				bytes = size
				h, ok := t.vmem(m, size, w.Load, false)
				if !ok {
					return false
				}
				c.LocalGet(h)
				c.Mem(xload(size), 0, 0, 0)
			} else if src, ok := t.operand(b, t.width(b), w.Load); ok {
				src.get()
			} else {
				return false
			}
			_ = bytes
		}
		c.LocalSet(v)
		t.putXMM(d, func() {
			t.xget(d)
			c.LocalGet(v)
			switch size {
			case 1:
				c.Op(w.I32WrapI64)
				c.SIMDLane(w.I8x16Replace, byte(e))
			case 2:
				c.Op(w.I32WrapI64)
				c.SIMDLane(w.I16x8Replace, byte(e))
			case 4:
				c.Op(w.I32WrapI64)
				c.SIMDLane(w.I32x4Replace, byte(e))
			default:
				c.SIMDLane(w.I64x2Replace, byte(e))
			}
			if op == x.INSERTPS && imm&15 != 0 {
				var keep [16]byte
				for k := range 4 {
					if imm>>k&1 == 0 {
						for j := range 4 {
							keep[4*k+j] = 0xff
						}
					}
				}
				c.V128Const(keep)
				c.SIMD(w.V128And)
			}
		})
		return true
	case x.PTEST:
		d, isX := xmmOf(a)
		if !isX || !t.has(x64.IsaSSE41) {
			return false
		}
		src, ok := t.v128(b, t.lane == nil)
		if !ok {
			return false
		}
		t.setFlagsTo(^xArith, func() {
			t.xget(d)
			src()
			c.SIMD(w.V128And)
			c.SIMD(w.V128AnyTrue)
			c.Op(w.I32Eqz, w.I64ExtendI32U)
			c.I64Const(6)
			c.Op(w.I64Shl)
			src()
			t.xget(d)
			c.SIMD(w.V128AndNot)
			c.SIMD(w.V128AnyTrue)
			c.Op(w.I32Eqz, w.I64ExtendI32U, w.I64Or)
		})
		return true
	}
	d, isX := xmmOf(a)
	if !isX {
		return false
	}
	// The SSSE3 and SSE4.1 ones of two vectors.
	if f, ok := sseNeeds[op]; ok && !t.has(f) {
		return false
	}
	// PMOVSX and PMOVZX: of the low bytes of the source.
	if wd, ok := sseWidens[op]; ok {
		var src func()
		if s, isX := xmmOf(b); isX {
			src = func() { t.xget(s) }
		} else if m, isMem := b.(x.Mem); isMem && t.lane == nil {
			h, ok := t.vmem(m, wd.from, w.Load, false)
			if !ok {
				return false
			}
			src = func() { c.LocalGet(h); c.Mem(xload(wd.from), 0, 0, 0); c.SIMD(w.I64x2Splat) }
		} else {
			return false
		}
		t.putXMM(d, func() {
			src()
			for k := range wd.times {
				c.SIMD(w.VExtend[wd.size+k+1] + 2*boolU32(!wd.signed))
			}
		})
		return true
	}
	// Shifts by the count in a register: all of the bits out at the
	// width or more, or the sign.
	if sh, ok := sseShiftOps[op]; ok {
		if _, isImm := b.(x.Imm); isImm {
			return false // packed's
		}
		src, ok := t.v128(b, t.lane == nil)
		if !ok {
			return false
		}
		bits := int64(8 * sh[0])
		cnt := t.Tmp(w.I64)
		src()
		c.SIMDLane(w.I64x2Extract, 0)
		c.LocalSet(cnt)
		arith := op == x.PSRAW || op == x.PSRAD
		t.putXMM(d, func() {
			t.xget(d)
			if arith {
				c.LocalGet(cnt)
				c.I64Const(bits - 1)
				c.LocalGet(cnt)
				c.I64Const(bits)
				c.Op(w.I64LtU)
				c.Select()
				c.Op(w.I32WrapI64)
				c.SIMD(sh[1])
				return
			}
			c.LocalGet(cnt)
			c.Op(w.I32WrapI64)
			c.SIMD(sh[1])
			c.V128Const([16]byte{})
			c.LocalGet(cnt)
			c.I64Const(bits)
			c.Op(w.I64LtU)
			c.Select()
		})
		return true
	}
	switch op {
	case x.PABSB, x.PABSW, x.PABSD, x.PSIGNB, x.PSIGNW, x.PSIGND, x.PHADDW, x.PHADDD, x.PHSUBW, x.PHSUBD,
		x.PHADDSW, x.PHSUBSW, x.PMADDUBSW, x.PMULHW, x.PMULHUW, x.PMULHRSW, x.PSADBW, x.PALIGNR,
		x.PMINSB, x.PMINSD, x.PMINUW, x.PMINUD, x.PMAXSB, x.PMAXSD, x.PMAXUW, x.PMAXUD,
		x.PMULLD, x.PCMPEQQ, x.PCMPGTQ, x.PACKUSDW, x.PMULDQ, x.PBLENDW, x.PBLENDVB, x.MPSADBW, x.PHMINPOSUW:
	default:
		return false
	}
	src, ok := t.v128(b, t.lane == nil)
	if !ok {
		return false
	}
	t.putXMM(d, func() {
		switch op {
		case x.PABSB, x.PABSW, x.PABSD:
			src()
			c.SIMD(map[x.Op]uint32{x.PABSB: 0x60, x.PABSW: 0x80, x.PABSD: 0xa0}[op])
		case x.PSIGNB, x.PSIGNW, x.PSIGND:
			size := map[x.Op]int{x.PSIGNB: 0, x.PSIGNW: 1, x.PSIGND: 2}[op]
			// -d where s < 0, zero where s is, else d.
			t.xget(d)
			c.SIMD(w.VNeg[size])
			t.xget(d)
			src()
			c.V128Const([16]byte{})
			c.SIMD(w.VLtS[size])
			c.SIMD(w.V128Bitselect)
			src()
			c.V128Const([16]byte{})
			c.SIMD(w.VEq[size])
			c.SIMD(w.V128AndNot)
		case x.PHADDW, x.PHADDD, x.PHSUBW, x.PHSUBD, x.PHADDSW, x.PHSUBSW:
			size := 2
			if op == x.PHADDD || op == x.PHSUBD {
				size = 4
			}
			var evens, odds [16]byte
			for k := range 16 / size {
				for j := range size {
					evens[k*size+j] = byte(2*k*size + j)
					odds[k*size+j] = byte((2*k+1)*size + j)
				}
			}
			t.xget(d)
			src()
			c.Shuffle(evens)
			t.xget(d)
			src()
			c.Shuffle(odds)
			lsize := map[int]int{2: 1, 4: 2}[size]
			switch op {
			case x.PHADDW, x.PHADDD:
				c.SIMD(w.VAdd[lsize])
			case x.PHSUBW, x.PHSUBD:
				c.SIMD(w.VSub[lsize])
			case x.PHADDSW:
				c.SIMD(0x8f)
			default:
				c.SIMD(0x92)
			}
		case x.PMADDUBSW:
			// Unsigned bytes of d times signed bytes of s, as words, and
			// the sums of pairs, saturated.
			lo, hi := t.Tmp(w.V128), t.Tmp(w.V128)
			for k, l := range [2]uint32{lo, hi} {
				t.xget(d)
				c.SIMD(w.VExtend[1] + uint32(k) + 2)
				src()
				c.SIMD(w.VExtend[1] + uint32(k))
				c.SIMD(w.VMul[1])
				c.LocalSet(l)
			}
			var evens, odds [16]byte
			for k := range 8 {
				evens[2*k], evens[2*k+1] = byte(4*k), byte(4*k+1)
				odds[2*k], odds[2*k+1] = byte(4*k+2), byte(4*k+3)
			}
			c.LocalGet(lo)
			c.LocalGet(hi)
			c.Shuffle(evens)
			c.LocalGet(lo)
			c.LocalGet(hi)
			c.Shuffle(odds)
			c.SIMD(0x8f) // i16x8.add_sat_s
		case x.PMULHW, x.PMULHUW, x.PMULHRSW:
			// The products of words as doublewords, and their high
			// halves, or for PMULHRSW (p >> 14) + 1 >> 1.
			u := uint32(0)
			if op == x.PMULHUW {
				u = 2
			}
			lo, hi := t.Tmp(w.V128), t.Tmp(w.V128)
			for k, l := range [2]uint32{lo, hi} {
				t.xget(d)
				src()
				c.SIMD(w.VExtMul[2] + uint32(k) + u)
				if op == x.PMULHRSW {
					c.V128Const(splatBytes(0x4000, 32))
					c.SIMD(w.VAdd[2])
					c.I32Const(15)
					c.SIMD(w.VShrS[2])
				}
				c.LocalSet(l)
			}
			var lanes [16]byte
			for k := range 8 {
				at := 2
				if op == x.PMULHRSW {
					at = 0
				}
				lanes[2*k], lanes[2*k+1] = byte(4*k+at), byte(4*k+at+1)
			}
			c.LocalGet(lo)
			c.LocalGet(hi)
			c.Shuffle(lanes)
		case x.PSADBW:
			// |d - s| of the bytes, summed in each half.
			ad := t.Tmp(w.V128)
			t.xget(d)
			src()
			c.SIMD(w.VMaxU[0])
			t.xget(d)
			src()
			c.SIMD(w.VMinU[0])
			c.SIMD(w.VSub[0])
			c.SIMD(w.VPairs[1] + 1)
			c.SIMD(w.VPairs[2] + 1)
			c.LocalSet(ad)
			var ev, od [16]byte
			for k := range 4 {
				ev[k], od[k] = byte(k), byte(4+k)
				ev[8+k], od[8+k] = byte(8+k), byte(12+k)
				ev[4+k], od[4+k], ev[12+k], od[12+k] = 16, 16, 16, 16
			}
			c.LocalGet(ad)
			c.V128Const([16]byte{})
			c.Shuffle(ev)
			c.LocalGet(ad)
			c.V128Const([16]byte{})
			c.Shuffle(od)
			c.SIMD(w.VAdd[3])
		case x.PALIGNR:
			// The bytes of s:d from the constant's on; zeros past them.
			var lanes, keep [16]byte
			for j := range lanes {
				switch at := imm + j; {
				case at < 16:
					lanes[j], keep[j] = byte(at+16), 0xff
				case at < 32:
					lanes[j], keep[j] = byte(at-16), 0xff
				}
			}
			t.xget(d)
			src()
			c.Shuffle(lanes)
			c.V128Const(keep)
			c.SIMD(w.V128And)
		case x.PMINSB, x.PMINSD, x.PMINUW, x.PMINUD, x.PMAXSB, x.PMAXSD, x.PMAXUW, x.PMAXUD,
			x.PMULLD, x.PCMPEQQ, x.PCMPGTQ, x.PACKUSDW:
			t.xget(d)
			src()
			c.SIMD(sseTwo[op])
		case x.PMULDQ:
			// The low doublewords of each quadword, signed.
			for _, f := range []func(){func() { t.xget(d) }, src} {
				f()
				c.I32Const(32)
				c.SIMD(w.VShl[3])
				c.I32Const(32)
				c.SIMD(w.VShrS[3])
			}
			c.SIMD(w.VMul[3])
		case x.PBLENDW:
			var lanes [16]byte
			for k := range 8 {
				from := 2 * k
				if imm>>k&1 != 0 {
					from += 16
				}
				lanes[2*k], lanes[2*k+1] = byte(from), byte(from+1)
			}
			t.xget(d)
			src()
			c.Shuffle(lanes)
		case x.PBLENDVB:
			src()
			t.xget(d)
			t.xget(0)
			c.I32Const(7)
			c.SIMD(w.VShrS[0])
			c.SIMD(w.V128Bitselect)
		case x.MPSADBW:
			// Eight sums of |d - s| of four bytes: d's from each of eight
			// on, s's four that the constant chooses.
			from, at := imm&4, imm&3*4
			for k := range 4 {
				var dl, sl [16]byte
				for j := range 16 {
					dl[j], sl[j] = byte(from+k+j%8), byte(at+k)
				}
				dk, sk := t.Tmp(w.V128), t.Tmp(w.V128)
				t.xget(d)
				t.xget(d)
				c.Shuffle(dl)
				c.LocalSet(dk)
				src()
				src()
				c.Shuffle(sl)
				c.LocalSet(sk)
				c.LocalGet(dk)
				c.LocalGet(sk)
				c.SIMD(w.VMaxU[0])
				c.LocalGet(dk)
				c.LocalGet(sk)
				c.SIMD(w.VMinU[0])
				c.SIMD(w.VSub[0])
				c.SIMD(w.VExtend[1] + 2) // i16x8.extend_low_i8x16_u
				if k > 0 {
					c.SIMD(w.VAdd[1])
				}
			}
		case x.PHMINPOSUW:
			// The least word, and the index of the first such.
			v, least := t.Tmp(w.V128), t.Tmp(w.V128)
			src()
			c.LocalTee(v)
			c.LocalSet(least)
			for _, span := range []int{8, 4, 2} {
				var lanes [16]byte
				for j := range lanes {
					lanes[j] = byte(j&^(2*span-1) | (j+span)&(2*span-1))
				}
				c.LocalGet(least)
				c.LocalGet(least)
				c.Shuffle(lanes)
				c.LocalGet(least)
				c.SIMD(w.VMinU[1])
				c.LocalSet(least)
			}
			c.V128Const([16]byte{})
			c.LocalGet(least)
			c.SIMDLane(w.I16x8Extract, 0)
			c.LocalGet(v)
			c.LocalGet(least)
			c.SIMD(w.VEq[1])
			c.SIMD(0x84) // i16x8.bitmask
			c.Op(w.I32Ctz)
			c.I32Const(16)
			c.Op(w.I32Shl, w.I32Or, w.I64ExtendI32U)
			c.SIMDLane(w.I64x2Replace, 0)
		}
	})
	return true
}
