package x64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
)

// VEX instructions for the translator to WebAssembly, as the interpreter's
// avx.go runs them: most are an instruction of SSE on each 128-bit lane of
// their operands (vexSSE), which the translator translates with XMM0, XMM1
// and XMM2 locals that have the lane; and some of their own.

// vexOperand prepares the 128-bit halves of a VEX operand to be pushed: a
// vector register's, or the memory's that the instruction says how much
// of, zeros past it.
func (t *xwtr) vexOperand(a x.Arg) (halves [2]func(), size int, ok bool) {
	c := &t.c
	if n, size, isV := vectorReg(a); isV {
		for k := range 2 {
			off := ymmOff(n) + 16*uint32(k)
			if 16*k < size {
				halves[k] = func() { c.LocalGet(xlRegs); c.V128Load(0, off) }
			} else {
				halves[k] = func() { c.V128Const([16]byte{}) }
			}
		}
		return halves, size, true
	}
	m, isMem := a.(x.Mem)
	n := t.inst.MemBytes
	switch {
	case !isMem:
		return halves, 0, false
	case n != 1 && n != 2 && n != 4 && n != 8 && n != 16 && n != 32:
		return halves, 0, false
	}
	h, ok := t.vmem(m, n, wasmjit.Load, false)
	if !ok {
		return halves, 0, false
	}
	for k := range 2 {
		off := uint32(16 * k)
		switch {
		case n >= 16*(k+1):
			halves[k] = func() { c.LocalGet(h); c.V128Load(0, off) }
		case k == 0:
			halves[k] = func() {
				c.V128Const([16]byte{})
				c.LocalGet(h)
				switch n {
				case 1, 2, 4:
					c.Mem(xload(n), 0, 0, 0)
					c.Op(w.I32WrapI64)
					c.SIMDLane(map[int]uint32{1: sI8Replace, 2: sI16Replace, 4: sI32Replace}[n], 0)
				default:
					c.Mem(w.I64Load, 0, 0, 0)
					c.SIMDLane(sI64Replace, 0)
				}
			}
		default:
			halves[k] = func() { c.V128Const([16]byte{}) }
		}
	}
	return halves, n, true
}

// vexWrite writes the v128 locals lo and hi to a VEX destination: a YMM
// register, an XMM register with zeros above, or memory, as much as the
// instruction says.
func (t *xwtr) vexWrite(a x.Arg, lo, hi uint32) bool {
	c := &t.c
	if n, size, isV := vectorReg(a); isV {
		c.LocalGet(xlRegs)
		c.LocalGet(lo)
		c.V128Store(0, ymmOff(n))
		c.LocalGet(xlRegs)
		if size == 32 {
			c.LocalGet(hi)
		} else {
			c.V128Const([16]byte{})
		}
		c.V128Store(0, ymmOff(n)+16)
		return true
	}
	m, isMem := a.(x.Mem)
	n := t.inst.MemBytes
	if !isMem || n != 4 && n != 8 && n != 16 && n != 32 {
		return false
	}
	h, ok := t.vmem(m, n, wasmjit.Store, false)
	if !ok {
		return false
	}
	for k, l := range [2]uint32{lo, hi} {
		off := uint32(16 * k)
		switch {
		case n >= 16*(k+1):
			c.LocalGet(h)
			c.LocalGet(l)
			c.V128Store(0, off)
		case k == 0:
			c.LocalGet(h)
			c.LocalGet(l)
			if n == 8 {
				c.SIMDLane(sI64Extract, 0)
			} else {
				c.SIMDLane(sI32Extract, 0)
				c.Op(w.I64ExtendI32U)
			}
			c.Mem(xstore(n), 0, 0, 0)
		}
	}
	return true
}

// v128Local is a new v128 local, set to what push pushes.
func (t *xwtr) v128Local(push func()) uint32 {
	l := t.local(w.V128)
	push()
	t.c.LocalSet(l)
	return l
}

// vex translates a VEX instruction that it takes, which the guest may run
// only if its features and XCR0 allow it: otherwise the interpreter says.
func (t *xwtr) vex() bool {
	c := &t.c
	i := &t.inst
	if t.cpu == nil || !isVEX(i) || !t.cpu.vexEnabled(i) {
		return false
	}
	ok := false
	_, sse := vexSSE[i.Op]
	_, fma := fmaShapes[i.Op]
	switch i.Op {
	case x.VZEROALL, x.VMOVSS, x.VMOVSD, x.VMOVD, x.VMOVQ, x.VPBROADCASTB, x.VPBROADCASTW, x.VPBROADCASTD,
		x.VPBROADCASTQ, x.VBROADCASTSS, x.VBROADCASTSD, x.VBROADCASTF128, x.VBROADCASTI128, x.VINSERTF128,
		x.VINSERTI128, x.VEXTRACTF128, x.VEXTRACTI128, x.VPERM2F128, x.VPERM2I128, x.VPERMQ, x.VPERMPD,
		x.VPBLENDD, x.VPMOVMSKB, x.VMOVMSKPS, x.VMOVMSKPD, x.VPTEST, x.VLDMXCSR, x.VSTMXCSR:
		ok = true
	}
	more, isMore := vexMore[i.Op]
	sse = sse || isMore
	ok = ok || vexOther[i.Op]
	if !ok && !sse && !fma {
		return false
	}
	// XCR0.
	c.LocalGet(xlRegs)
	c.Mem(w.I64Load, 0, 3, xrXCR0)
	c.I64Const(6)
	c.Op(w.I64And)
	c.I64Const(6)
	c.Op(w.I64Ne)
	t.bail()
	switch {
	case isMore:
		return t.vexLanes(more)
	case sse:
		return t.vexLanes(vexSSE[i.Op])
	case fma:
		return t.vexFMA(fmaShapes[i.Op])
	case vexOther[i.Op]:
		return t.vexOthers()
	}
	return t.vexOwn()
}

// vexMore is the VEX instructions that are an instruction of SSE on each
// lane as the translator runs it, though not as the interpreter's vexSSE
// has it: the comparisons with 32 predicates, which SSE's of a lane take
// for VEX, and the dot products.
var vexMore = map[x.Op]sseForm{
	x.VCMPPS: {op: x.CMPPS}, x.VCMPPD: {op: x.CMPPD}, x.VCMPSS: {op: x.CMPSS}, x.VCMPSD: {op: x.CMPSD_XMM},
	x.VDPPS: {op: x.DPPS}, x.VDPPD: {op: x.DPPD},
}

// laneOp translates the SSE instruction op with args, X0, X1 and X2 being
// the v128 locals that m, d and s push, and what else args has the
// instruction's own; it returns the local of X1 after.
func (t *xwtr) laneOp(op x.Op, args x.Args, m, d, s func()) (uint32, bool) {
	saved := t.inst
	regs := [3]uint32{t.v128Local(m), t.v128Local(d), t.v128Local(s)}
	inst := saved
	inst.Op, inst.Args = op, args
	t.inst, t.lane = inst, &regs
	ok := t.sse()
	t.inst, t.lane = saved, nil
	return regs[1], ok
}

// vexLanes translates an instruction of vexSSE, with the operands that
// vexLanes gives its lanes.
func (t *xwtr) vexLanes(f sseForm) bool {
	c := &t.c
	saved := t.inst
	a := saved.Args
	_, size, isV := vectorReg(a[0])
	if !isV {
		return false
	}
	lanes := size / 16
	shift, compare := false, false
	switch f.op {
	case x.PSLLW, x.PSLLD, x.PSLLQ, x.PSRLW, x.PSRLD, x.PSRLQ, x.PSRAW, x.PSRAD, x.PSLLDQ, x.PSRLDQ:
		shift = true
	case x.COMISS, x.COMISD, x.UCOMISS, x.UCOMISD:
		compare = true
	}
	_, constant := a[2].(x.Imm)
	zero := func() { c.V128Const([16]byte{}) }
	var d, s, m [2]func()
	for k := range 2 {
		d[k], s[k], m[k] = zero, zero, zero
	}
	last := a[2]
	var ok bool
	switch {
	case compare:
		if d, _, ok = t.vexOperand(a[0]); ok {
			s, _, ok = t.vexOperand(a[1])
		}
	case shift && constant:
		d, _, ok = t.vexOperand(a[1])
	case a[2] == nil || constant:
		s, _, ok = t.vexOperand(a[1])
	default:
		if d, _, ok = t.vexOperand(a[1]); ok {
			var ssize int
			s, ssize, ok = t.vexOperand(a[2])
			if lanes == 2 && ssize == 16 {
				s[1] = s[0] // a count in an XMM register shifts both lanes
			}
		}
		last = a[3]
	}
	if !ok {
		return false
	}
	var imm x.Imm
	hasImm := false
	switch v := last.(type) {
	case x.Imm:
		imm, hasImm = v, true
	case x.Reg:
		if m, _, ok = t.vexOperand(v); !ok {
			return false
		}
	}
	var out [2]uint32
	for k := range lanes {
		regs := [3]uint32{t.v128Local(m[k]), t.v128Local(d[k]), t.v128Local(s[k])}
		inst := x.Inst{Op: f.op, Mode: 64, AddrSize: 64, DataSize: 32, Len: saved.Len, Args: x.Args{x.X1, x.X2}}
		if hasImm {
			v := x.Imm(byte(imm) >> (uint(f.shift) * uint(k)))
			if shift && constant {
				inst.Args[1] = v
			} else {
				inst.Args[2] = v
			}
		}
		t.inst, t.lane = inst, &regs
		ok := t.sse()
		t.inst, t.lane = saved, nil
		if !ok {
			return false
		}
		out[k] = regs[1]
	}
	if compare {
		return true
	}
	if lanes == 1 {
		out[1] = out[0]
	}
	return t.vexWrite(a[0], out[0], out[1])
}

// vexFMA translates an instruction of FMA, element by element with
// wasmfp's fused multiply-add.
func (t *xwtr) vexFMA(sh fmaShape) bool {
	c := &t.c
	a := t.inst.Args
	_, size, isV := vectorReg(a[0])
	if !isV {
		return false
	}
	ops := [3][2]func(){}
	for j := range 3 {
		h, _, ok := t.vexOperand(a[j])
		if !ok {
			return false
		}
		ops[j] = h
	}
	// The halves of the three, in locals.
	var v [3][2]uint32
	for j := range 3 {
		for k := range size / 16 {
			v[j][k] = t.v128Local(ops[j][k])
		}
	}
	k := fpKind(sh.n)
	elems := size / sh.n
	if sh.scalar {
		elems = 1
	}
	perLane := 16 / sh.n
	get := func(j, e int) uint32 {
		return t.flocal(k, func() {
			c.LocalGet(v[j][e/perLane])
			if k.Dbl {
				c.SIMDLane(sF64Extract, byte(e%perLane))
			} else {
				c.SIMDLane(sF32Extract, byte(e%perLane))
			}
		})
	}
	e := t.fp()
	var rs []uint32
	for el := range elems {
		s1, s2, s3 := get(0, el), get(1, el), get(2, el)
		ma, mb, ad := s2, s3, s1 // 231
		switch sh.order {
		case 132:
			ma, mb, ad = s1, s3, s2
		case 213:
			ma, mb, ad = s2, s1, s3
		}
		subtract := sh.negAdd
		switch sh.alternate {
		case 1:
			subtract = el%2 == 0
		case 2:
			subtract = el%2 == 1
		}
		neg := func(l uint32) uint32 {
			return t.flocal(k, func() { c.LocalGet(l); c.Op(k.Op(w.F32Neg)) })
		}
		if sh.negMul {
			ma = neg(ma)
		}
		if subtract {
			ad = neg(ad)
		}
		r := t.local(k.Ty())
		e.FMA(k, ad, ma, mb, r)
		rs = append(rs, r)
	}
	// The destination's elements, the results in place of the first.
	var out [2]uint32
	for h := range 2 {
		out[h] = v[0][0]
		if 16*h < size {
			out[h] = t.v128Local(func() { c.LocalGet(v[0][h]) })
		}
	}
	for el, r := range rs {
		l := out[el/perLane]
		c.LocalGet(l)
		c.LocalGet(r)
		if k.Dbl {
			c.SIMDLane(sF64Replace, byte(el%perLane))
		} else {
			c.SIMDLane(sF32Replace, byte(el%perLane))
		}
		c.LocalSet(l)
	}
	return t.vexWrite(a[0], out[0], out[1])
}

// vexOwn translates the VEX instructions of their own that it takes.
func (t *xwtr) vexOwn() bool {
	c := &t.c
	i := &t.inst
	a, b, d := i.Args[0], i.Args[1], i.Args[2]
	imm := 0
	for _, arg := range i.Args[1:] {
		if v, ok := arg.(x.Imm); ok {
			imm = int(byte(v))
		}
	}
	_, size, _ := vectorReg(a)
	zero := func() { c.V128Const([16]byte{}) }
	switch i.Op {
	case x.VLDMXCSR, x.VSTMXCSR:
		return t.mxcsr(i.Op, a)
	case x.VZEROALL:
		for n := range 16 {
			for k := uint32(0); k < 32; k += 16 {
				c.LocalGet(xlRegs)
				zero()
				c.V128Store(0, ymmOff(n)+k)
			}
		}
		return true
	case x.VMOVSS, x.VMOVSD:
		n := 4
		if i.Op == x.VMOVSD {
			n = 8
		}
		if d == nil {
			src, _, ok := t.vexOperand(b)
			if !ok {
				return false
			}
			lo := t.v128Local(src[0])
			if _, mem := b.(x.Mem); !mem {
				var keep [16]byte
				for k := range n {
					keep[k] = 0xff
				}
				c.LocalGet(lo)
				c.V128Const(keep)
				c.SIMD(w.V128And)
				c.LocalSet(lo)
			}
			hi := t.v128Local(zero)
			return t.vexWrite(a, lo, hi)
		}
		hv, _, ok := t.vexOperand(b)
		if !ok {
			return false
		}
		lv, _, ok := t.vexOperand(d)
		if !ok {
			return false
		}
		var lanes [16]byte
		for k := range lanes {
			lanes[k] = byte(k)
			if k < n {
				lanes[k] = byte(16 + k)
			}
		}
		lo := t.v128Local(func() { hv[0](); lv[0](); c.Shuffle(lanes) })
		return t.vexWrite(a, lo, lo)
	case x.VMOVD, x.VMOVQ:
		n := 4
		if i.Op == x.VMOVQ {
			n = 8
		}
		var value func()
		if _, _, isV := vectorReg(b); isV || isMem(b) {
			src, _, ok := t.vexOperand(b)
			if !ok {
				return false
			}
			l := t.v128Local(src[0])
			value = func() { c.LocalGet(l); c.SIMDLane(sI64Extract, 0) }
		} else if r, isReg := b.(x.Reg); isReg {
			if _, rn, _ := regInfo(r); rn != n {
				return false
			}
			value = func() { t.readReg(r) }
		} else {
			return false
		}
		v := t.local(w.I64)
		value()
		if n == 4 {
			t.mask(4)
		}
		c.LocalSet(v)
		if r, isReg := a.(x.Reg); isReg {
			if _, _, isV := vectorReg(r); !isV {
				return t.writeReg(r, func() { c.LocalGet(v) })
			}
		}
		lo := t.v128Local(func() { zero(); c.LocalGet(v); c.SIMDLane(sI64Replace, 0) })
		return t.vexWrite(a, lo, lo)
	case x.VPBROADCASTB, x.VPBROADCASTW, x.VPBROADCASTD, x.VPBROADCASTQ, x.VBROADCASTSS, x.VBROADCASTSD,
		x.VBROADCASTF128, x.VBROADCASTI128:
		n := map[x.Op]int{x.VBROADCASTSS: 4, x.VBROADCASTSD: 8, x.VPBROADCASTB: 1, x.VPBROADCASTW: 2,
			x.VPBROADCASTD: 4, x.VPBROADCASTQ: 8, x.VBROADCASTF128: 16, x.VBROADCASTI128: 16}[i.Op]
		src, _, ok := t.vexOperand(b)
		if !ok {
			return false
		}
		var lanes [16]byte
		for k := range lanes {
			lanes[k] = byte(k % n)
		}
		l := t.v128Local(func() { src[0](); src[0](); c.Shuffle(lanes) })
		return t.vexWrite(a, l, l)
	case x.VINSERTF128, x.VINSERTI128:
		h, _, ok := t.vexOperand(b)
		if !ok {
			return false
		}
		s, _, ok := t.vexOperand(d)
		if !ok {
			return false
		}
		out := [2]uint32{t.v128Local(h[0]), t.v128Local(h[1])}
		out[imm&1] = t.v128Local(s[0])
		return t.vexWrite(a, out[0], out[1])
	case x.VEXTRACTF128, x.VEXTRACTI128:
		s, _, ok := t.vexOperand(b)
		if !ok {
			return false
		}
		l := t.v128Local(s[imm&1])
		hi := t.v128Local(zero)
		return t.vexWrite(a, l, hi)
	case x.VPERM2F128, x.VPERM2I128:
		h, _, ok := t.vexOperand(b)
		if !ok {
			return false
		}
		s, _, ok := t.vexOperand(d)
		if !ok {
			return false
		}
		from := [4]uint32{t.v128Local(h[0]), t.v128Local(h[1]), t.v128Local(s[0]), t.v128Local(s[1])}
		var out [2]uint32
		for half := range 2 {
			sel := imm >> (4 * half)
			if sel&8 != 0 {
				out[half] = t.v128Local(zero)
			} else {
				out[half] = from[sel&3]
			}
		}
		return t.vexWrite(a, out[0], out[1])
	case x.VPERMQ, x.VPERMPD:
		s, _, ok := t.vexOperand(b)
		if !ok {
			return false
		}
		lo, hi := t.v128Local(s[0]), t.v128Local(s[1])
		var out [2]uint32
		for half := range 2 {
			var lanes [16]byte
			for j := range 2 {
				q := imm >> (2 * (2*half + j)) & 3
				for k := range 8 {
					lanes[8*j+k] = byte(8*q + k)
				}
			}
			out[half] = t.v128Local(func() { c.LocalGet(lo); c.LocalGet(hi); c.Shuffle(lanes) })
		}
		return t.vexWrite(a, out[0], out[1])
	case x.VPBLENDD:
		h, _, ok := t.vexOperand(b)
		if !ok {
			return false
		}
		s, _, ok := t.vexOperand(d)
		if !ok {
			return false
		}
		var out [2]uint32
		for half := range 2 {
			var lanes [16]byte
			for j := range 4 {
				from := 4 * j
				if imm>>(4*half+j)&1 != 0 {
					from += 16
				}
				for k := range 4 {
					lanes[4*j+k] = byte(from + k)
				}
			}
			out[half] = t.v128Local(func() { h[half](); s[half](); c.Shuffle(lanes) })
		}
		return t.vexWrite(a, out[0], out[1])
	case x.VPMOVMSKB, x.VMOVMSKPS, x.VMOVMSKPD:
		r, isReg := a.(x.Reg)
		s, ssize, ok := t.vexOperand(b)
		if !isReg || !ok {
			return false
		}
		mask := map[x.Op]uint32{x.VPMOVMSKB: 0x64, x.VMOVMSKPS: 0xa4, x.VMOVMSKPD: 0xc4}[i.Op]
		per := map[x.Op]int{x.VPMOVMSKB: 16, x.VMOVMSKPS: 4, x.VMOVMSKPD: 2}[i.Op]
		return t.writeReg(r, func() {
			s[0]()
			c.SIMD(mask)
			if ssize == 32 {
				s[1]()
				c.SIMD(mask)
				c.I32Const(int32(per))
				c.Op(w.I32Shl, w.I32Or)
			}
			c.Op(w.I64ExtendI32U)
		})
	case x.VPTEST:
		l, _, ok := t.vexOperand(a)
		if !ok {
			return false
		}
		r, _, ok := t.vexOperand(b)
		if !ok {
			return false
		}
		halves := size / 16
		t.setFlagsTo(^xArith, func() {
			for k := range halves {
				l[k]()
				r[k]()
				c.SIMD(w.V128And)
				if k > 0 {
					c.SIMD(w.V128Or)
				}
			}
			c.SIMD(sAnyTrue)
			c.Op(w.I32Eqz, w.I64ExtendI32U)
			c.I64Const(6)
			c.Op(w.I64Shl)
			for k := range halves {
				r[k]()
				l[k]()
				c.SIMD(w.V128AndNot)
				if k > 0 {
					c.SIMD(w.V128Or)
				}
			}
			c.SIMD(sAnyTrue)
			c.Op(w.I32Eqz, w.I64ExtendI32U, w.I64Or)
		})
		return true
	}
	return false
}

func isMem(a x.Arg) bool {
	_, ok := a.(x.Mem)
	return ok
}
