package x64

import (
	"github.com/adrianliechti/roomette/internal/wasmfp"
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
)

// The rest of SSE for the translator to WebAssembly: floating point, with
// what MXCSR collects of it worked out by wasmfp, and the integers that
// wasm_packed.go leaves. Registers are reached through xget and its kin,
// which in a VEX instruction's lanes are locals (wasm_avx.go).

const xrMXCSR = 284

// WebAssembly's lane instructions.
const (
	sF32Extract = 0x1f
	sF32Replace = 0x20
	sF64Extract = 0x21
	sF64Replace = 0x22
	sI8Extract  = 0x16
	sI8Replace  = 0x17
	sI16Extract = 0x19
	sI16Replace = 0x1a
	sI32Extract = 0x1b
	sI32Replace = 0x1c
	sI64Extract = 0x1d
	sI64Replace = 0x1e
	sI64Splat   = 0x12
	sAnyTrue    = 0x53
	sBitselect  = 0x52
)

// xget pushes XMM n.
func (t *xwtr) xget(n int) {
	if t.lane != nil {
		t.c.LocalGet(t.lane[n])
		return
	}
	t.c.LocalGet(xlRegs)
	t.c.V128Load(0, ymmOff(n))
}

func fpKind(n int) wasmfp.K { return wasmfp.K{Dbl: n == 8} }

// xfloat pushes element e of format k of XMM n.
func (t *xwtr) xfloat(k wasmfp.K, n, e int) {
	c := &t.c
	if t.lane != nil {
		c.LocalGet(t.lane[n])
		if k.Dbl {
			c.SIMDLane(sF64Extract, byte(e))
		} else {
			c.SIMDLane(sF32Extract, byte(e))
		}
		return
	}
	c.LocalGet(xlRegs)
	if k.Dbl {
		c.Mem(w.F64Load, 0, 0, ymmOff(n)+8*uint32(e))
	} else {
		c.Mem(w.F32Load, 0, 0, ymmOff(n)+4*uint32(e))
	}
}

// xsetFloat writes local l, of format k, to element e of XMM n.
func (t *xwtr) xsetFloat(k wasmfp.K, n, e int, l uint32) {
	c := &t.c
	if t.lane != nil {
		c.LocalGet(t.lane[n])
		c.LocalGet(l)
		if k.Dbl {
			c.SIMDLane(sF64Replace, byte(e))
		} else {
			c.SIMDLane(sF32Replace, byte(e))
		}
		c.LocalSet(t.lane[n])
		return
	}
	c.LocalGet(xlRegs)
	c.LocalGet(l)
	if k.Dbl {
		c.Mem(w.F64Store, 0, 0, ymmOff(n)+8*uint32(e))
	} else {
		c.Mem(w.F32Store, 0, 0, ymmOff(n)+4*uint32(e))
	}
}

// has says whether the guest has the feature: in a VEX instruction's lanes
// it has all of them, as the interpreter runs those.
func (t *xwtr) has(feature uint64) bool {
	return t.lane != nil || t.cpu != nil && t.cpu.isa&feature != 0
}

// bail pops an i32 and leaves the block for the interpreter if it is not
// zero.
func (t *xwtr) bail() {
	t.c.If(w.Void)
	t.exitHere()
	t.c.End()
}

// precision pops an i32 that is 0 or 1 and adds it to MXCSR as PE.
func (t *xwtr) precision() {
	c := &t.c
	v := t.local(w.I32)
	c.LocalSet(v)
	c.LocalGet(xlRegs)
	c.LocalGet(xlRegs)
	c.Mem(w.I32Load, 0, 2, xrMXCSR)
	c.LocalGet(v)
	c.I32Const(5)
	c.Op(w.I32Shl, w.I32Or)
	c.Mem(w.I32Store, 0, 2, xrMXCSR)
}

// fp is the emitter of floating point. It leaves the block for the
// interpreter unless MXCSR masks every exception and rounds to nearest,
// without FTZ or DAZ.
func (t *xwtr) fp() *wasmfp.Emitter {
	c := &t.c
	c.LocalGet(xlRegs)
	c.Mem(w.I32Load, 0, 2, xrMXCSR)
	c.I32Const(0xffc0)
	c.Op(w.I32And)
	c.I32Const(0x1f80)
	c.Op(w.I32Ne)
	t.bail()
	return &wasmfp.Emitter{C: c, Temp: t.local, Bail: t.bail, Inexact: t.precision, Denormal: true}
}

// fsrc is how an instruction's source of floating point is read: element
// e of format k, of a register or of memory (aligned if packed).
func (t *xwtr) fsrc(k wasmfp.K, b x.Arg, size int, aligned bool) (func(e int), bool) {
	c := &t.c
	if s, isX := xmmOf(b); isX {
		return func(e int) { t.xfloat(k, s, e) }, true
	}
	m, isMem := b.(x.Mem)
	if !isMem {
		return nil, false
	}
	h, ok := t.vmem(m, size, wasmjit.Load, aligned)
	if !ok {
		return nil, false
	}
	return func(e int) {
		c.LocalGet(h)
		if k.Dbl {
			c.Mem(w.F64Load, 0, 0, 8*uint32(e))
		} else {
			c.Mem(w.F32Load, 0, 0, 4*uint32(e))
		}
	}, true
}

// local is a new local of the format, set to what push pushes.
func (t *xwtr) flocal(k wasmfp.K, push func()) uint32 {
	l := t.local(k.Ty())
	push()
	t.c.LocalSet(l)
	return l
}

// sseFloat translates the floating point of SSE that it takes.
func (t *xwtr) sseFloat() bool {
	c := &t.c
	i := &t.inst
	op := i.Op
	a, b := i.Args[0], i.Args[1]
	type form struct {
		k      wasmfp.K
		packed bool
		arith  string
	}
	forms := map[x.Op]form{
		x.ADDSS: {wasmfp.Single, false, "add"}, x.ADDSD: {wasmfp.Double, false, "add"},
		x.SUBSS: {wasmfp.Single, false, "sub"}, x.SUBSD: {wasmfp.Double, false, "sub"},
		x.MULSS: {wasmfp.Single, false, "mul"}, x.MULSD: {wasmfp.Double, false, "mul"},
		x.DIVSS: {wasmfp.Single, false, "div"}, x.DIVSD: {wasmfp.Double, false, "div"},
		x.SQRTSS: {wasmfp.Single, false, "sqrt"}, x.SQRTSD: {wasmfp.Double, false, "sqrt"},
		x.MINSS: {wasmfp.Single, false, "min"}, x.MINSD: {wasmfp.Double, false, "min"},
		x.MAXSS: {wasmfp.Single, false, "max"}, x.MAXSD: {wasmfp.Double, false, "max"},
		x.ADDPS: {wasmfp.Single, true, "add"}, x.ADDPD: {wasmfp.Double, true, "add"},
		x.SUBPS: {wasmfp.Single, true, "sub"}, x.SUBPD: {wasmfp.Double, true, "sub"},
		x.MULPS: {wasmfp.Single, true, "mul"}, x.MULPD: {wasmfp.Double, true, "mul"},
		x.DIVPS: {wasmfp.Single, true, "div"}, x.DIVPD: {wasmfp.Double, true, "div"},
		x.SQRTPS: {wasmfp.Single, true, "sqrt"}, x.SQRTPD: {wasmfp.Double, true, "sqrt"},
		x.MINPS: {wasmfp.Single, true, "min"}, x.MINPD: {wasmfp.Double, true, "min"},
		x.MAXPS: {wasmfp.Single, true, "max"}, x.MAXPD: {wasmfp.Double, true, "max"},
		x.CMPSS: {wasmfp.Single, false, "cmp"}, x.CMPSD_XMM: {wasmfp.Double, false, "cmp"},
		x.CMPPS: {wasmfp.Single, true, "cmp"}, x.CMPPD: {wasmfp.Double, true, "cmp"},
		x.ADDSUBPS: {wasmfp.Single, true, "addsub"}, x.ADDSUBPD: {wasmfp.Double, true, "addsub"},
		x.HADDPS: {wasmfp.Single, true, "hadd"}, x.HADDPD: {wasmfp.Double, true, "hadd"},
		x.HSUBPS: {wasmfp.Single, true, "hsub"}, x.HSUBPD: {wasmfp.Double, true, "hsub"},
	}
	switch op {
	case x.RCPSS, x.RCPPS, x.RSQRTSS, x.RSQRTPS:
		return t.sseReciprocal()
	case x.DPPS, x.DPPD:
		return t.sseDot()
	}
	f, ok := forms[op]
	if !ok {
		return t.sseConvert()
	}
	if (f.arith == "addsub" || f.arith == "hadd" || f.arith == "hsub") && !t.has(isaSSE3) {
		return false
	}
	d, isX := xmmOf(a)
	if !isX {
		return false
	}
	size := 4
	if f.k.Dbl {
		size = 8
	}
	elems := 1
	if f.packed {
		elems = 16 / size
	}
	src, ok := t.fsrc(f.k, b, size*elems, f.packed && t.lane == nil)
	if !ok {
		return false
	}
	imm := 0
	if f.arith == "cmp" {
		v, isImm := i.Args[2].(x.Imm)
		if !isImm {
			return false
		}
		imm = int(v) & 7
		if t.lane != nil {
			imm = int(v) & 31 // VCMP's
		}
	}
	e := t.fp()
	k := f.k
	results := make([]uint32, elems)
	for el := range elems {
		var xl, yl uint32
		switch f.arith {
		case "hadd", "hsub":
			// Pairs of the destination, then of the source.
			half := elems / 2
			if el < half {
				xl = t.flocal(k, func() { t.xfloat(k, d, 2*el) })
				yl = t.flocal(k, func() { t.xfloat(k, d, 2*el+1) })
			} else {
				xl = t.flocal(k, func() { src(2 * (el - half)) })
				yl = t.flocal(k, func() { src(2*(el-half) + 1) })
			}
		default:
			xl = t.flocal(k, func() { t.xfloat(k, d, el) })
			yl = t.flocal(k, func() { src(el) })
		}
		r := t.local(k.Ty())
		arith := f.arith
		switch arith {
		case "addsub":
			arith = map[bool]string{true: "sub", false: "add"}[el%2 == 0]
		case "hadd":
			arith = "add"
		case "hsub":
			arith = "sub"
		}
		switch arith {
		case "add":
			e.Add(k, xl, yl, r)
		case "sub":
			ny := t.flocal(k, func() { c.LocalGet(yl); c.Op(k.Op(w.F32Neg)) })
			e.Add(k, xl, ny, r)
		case "mul":
			e.Mul(k, xl, yl, r)
		case "div":
			e.Div(k, xl, yl, r)
		case "sqrt":
			e.Sqrt(k, yl, r)
		case "min", "max", "cmp":
			// A NaN raises Invalid; a denormal, Denormal.
			e.IsNaN(k, xl)
			e.IsNaN(k, yl)
			c.Op(w.I32Or)
			t.bail()
			e.Operands(k, xl, yl)
			if arith == "cmp" {
				// All ones where the predicate holds, of numbers.
				ri := t.local(w.I64)
				// Of numbers, the predicates from 16 on are those below.
				switch p := imm & 15; p {
				case 3, 11: // UNORD, FALSE
					c.I32Const(0)
				case 7, 15: // ORD, TRUE
					c.I32Const(1)
				default:
					c.LocalGet(xl)
					c.LocalGet(yl)
					c.Op(k.Cmp(map[int]byte{0: w.F32Eq, 8: w.F32Eq, 1: w.F32Lt, 9: w.F32Lt, 2: w.F32Le, 10: w.F32Le,
						4: w.F32Ne, 12: w.F32Ne, 5: w.F32Ge, 13: w.F32Ge, 6: w.F32Gt, 14: w.F32Gt}[p]))
				}
				c.Op(w.I64ExtendI32U)
				c.I64Const(-1)
				c.Op(w.I64Mul)
				c.LocalSet(ri)
				results[el] = ri
				continue
			}
			// The second operand, unless the first is less (more): also
			// of two zeros.
			c.LocalGet(xl)
			c.LocalGet(yl)
			c.LocalGet(xl)
			c.LocalGet(yl)
			if arith == "min" {
				c.Op(k.Cmp(w.F32Lt))
			} else {
				c.Op(k.Cmp(w.F32Gt))
			}
			c.Select()
			c.LocalSet(r)
		}
		results[el] = r
	}
	// The results, to the elements of the destination.
	for el, r := range results {
		if f.arith == "cmp" {
			t.xsetBits(d, el, size, r)
			continue
		}
		t.xsetFloat(k, d, el, r)
	}
	return true
}

// xsetBits writes the low size bytes of the i64 in local l to element e
// of XMM n.
func (t *xwtr) xsetBits(n, e, size int, l uint32) {
	c := &t.c
	if t.lane != nil {
		c.LocalGet(t.lane[n])
		c.LocalGet(l)
		if size == 8 {
			c.SIMDLane(sI64Replace, byte(e))
		} else {
			c.Op(w.I32WrapI64)
			c.SIMDLane(sI32Replace, byte(e))
		}
		c.LocalSet(t.lane[n])
		return
	}
	c.LocalGet(xlRegs)
	c.LocalGet(l)
	c.Mem(xstore(size), 0, 0, ymmOff(n)+uint32(e*size))
}

// sseConvert translates the conversions of SSE and its moves and shuffles
// of floating point.
func (t *xwtr) sseConvert() bool {
	c := &t.c
	i := &t.inst
	op := i.Op
	a, b := i.Args[0], i.Args[1]
	switch op {
	case x.CVTSI2SS, x.CVTSI2SD:
		d, isX := xmmOf(a)
		if !isX {
			return false
		}
		k := wasmfp.K{Dbl: op == x.CVTSI2SD}
		bits := t.width(b)
		src, ok := t.operand(b, bits, wasmjit.Load)
		if !ok || bits != 4 && bits != 8 {
			return false
		}
		e := t.fp()
		v := t.local(w.I64)
		src.get()
		c.LocalSet(v)
		r := t.local(k.Ty())
		e.FromInt(k, func() {
			c.LocalGet(v)
			if bits == 4 {
				c.Op(w.I32WrapI64)
			}
		}, 8*bits, false, r)
		t.xsetFloat(k, d, 0, r)
		return true
	case x.CVTTSS2SI, x.CVTTSD2SI, x.CVTSS2SI, x.CVTSD2SI:
		r, isReg := a.(x.Reg)
		if !isReg {
			return false
		}
		k := wasmfp.K{Dbl: op == x.CVTTSD2SI || op == x.CVTSD2SI}
		size := 4
		if k.Dbl {
			size = 8
		}
		src, ok := t.fsrc(k, b, size, false)
		if !ok {
			return false
		}
		_, bytes, _ := regInfo(r)
		e := t.fp()
		xl := t.flocal(k, func() { src(0) })
		mode := wasmfp.RoundNearest
		if op == x.CVTTSS2SI || op == x.CVTTSD2SI {
			mode = wasmfp.RoundZero
		}
		v := t.local(w.I64)
		e.ToInt(k, xl, 8*bytes, false, mode)
		c.LocalSet(v)
		return t.writeReg(r, func() { c.LocalGet(v) })
	case x.CVTSS2SD, x.CVTSD2SS, x.CVTPS2PD, x.CVTPD2PS:
		d, isX := xmmOf(a)
		if !isX {
			return false
		}
		widen := op == x.CVTSS2SD || op == x.CVTPS2PD
		from, to := wasmfp.Double, wasmfp.Single
		if widen {
			from, to = to, from
		}
		elems := 1
		if op == x.CVTPS2PD || op == x.CVTPD2PS {
			elems = 2
		}
		size := 8
		if widen {
			size = 4
		}
		src, ok := t.fsrc(from, b, size*elems, op == x.CVTPD2PS && t.lane == nil)
		if !ok {
			return false
		}
		e := t.fp()
		var rs []uint32
		for el := range elems {
			xl := t.flocal(from, func() { src(el) })
			e.IsNaN(from, xl)
			t.bail()
			e.Operands(from, xl)
			r := t.local(to.Ty())
			c.LocalGet(xl)
			if widen {
				c.Op(w.F64PromoteF32)
				c.LocalSet(r)
			} else {
				c.Op(w.F32DemoteF64)
				c.LocalSet(r)
				// What overflows, and what may be tiny.
				e.NotFinite(to, r)
				e.AbsLess(from, xl, 0x1p-126)
				c.LocalGet(xl)
				c.F64Const(0)
				c.Op(w.F32Ne+w.F64CmpDelta, w.I32And, w.I32Or)
				t.bail()
				c.LocalGet(r)
				c.Op(w.F64PromoteF32)
				c.LocalGet(xl)
				c.Op(w.F32Ne + w.F64CmpDelta)
				t.precision()
			}
			rs = append(rs, r)
		}
		if op == x.CVTPD2PS {
			// Two singles, and zeros above them.
			zero := t.local(w.I64)
			c.I64Const(0)
			c.LocalSet(zero)
			t.xsetBits(d, 1, 8, zero)
		}
		for el, r := range rs {
			t.xsetFloat(to, d, el, r)
		}
		return true
	case x.CVTDQ2PS, x.CVTTPS2DQ, x.CVTPS2DQ, x.CVTDQ2PD, x.CVTTPD2DQ, x.CVTPD2DQ:
		d, isX := xmmOf(a)
		if !isX {
			return false
		}
		toFloat := op == x.CVTDQ2PS || op == x.CVTDQ2PD
		k := wasmfp.K{Dbl: op == x.CVTDQ2PD || op == x.CVTTPD2DQ || op == x.CVTPD2DQ}
		elems := 4
		if k.Dbl {
			elems = 2
		}
		// The integers, or the numbers, of the source.
		var ints func(e int)
		var floats func(e int)
		if toFloat {
			size := 4 * elems
			if s, isX := xmmOf(b); isX {
				ints = func(e int) { t.xget(s); c.SIMDLane(sI32Extract, byte(e)) }
			} else if m, isMem := b.(x.Mem); isMem {
				h, ok := t.vmem(m, size, wasmjit.Load, op == x.CVTDQ2PS && t.lane == nil)
				if !ok {
					return false
				}
				ints = func(e int) { c.LocalGet(h); c.Mem(w.I32Load, 0, 0, 4*uint32(e)) }
			} else {
				return false
			}
		} else {
			var ok bool
			if floats, ok = t.fsrc(k, b, 16, t.lane == nil); !ok {
				return false
			}
		}
		e := t.fp()
		var rs []uint32
		for el := range elems {
			if toFloat {
				r := t.local(k.Ty())
				e.FromInt(k, func() { ints(el) }, 32, false, r)
				rs = append(rs, r)
				continue
			}
			xl := t.flocal(k, func() { floats(el) })
			mode := wasmfp.RoundNearest
			if op == x.CVTTPS2DQ || op == x.CVTTPD2DQ {
				mode = wasmfp.RoundZero
			}
			v := t.local(w.I64)
			e.ToInt(k, xl, 32, false, mode)
			c.LocalSet(v)
			rs = append(rs, v)
		}
		if toFloat {
			for el, r := range rs {
				t.xsetFloat(k, d, el, r)
			}
			return true
		}
		if k.Dbl { // two integers, and zeros above them
			zero := t.local(w.I64)
			c.I64Const(0)
			c.LocalSet(zero)
			t.xsetBits(d, 1, 8, zero)
		}
		for el, r := range rs {
			t.xsetBits(d, el, 4, r)
		}
		return true
	case x.ROUNDSS, x.ROUNDSD, x.ROUNDPS, x.ROUNDPD:
		return t.sseRound(op)
	}
	return t.sseShuffleFP()
}

// sseRound translates ROUNDSS, ROUNDSD, ROUNDPS and ROUNDPD: in the mode
// of the constant or of MXCSR, Precision unless the constant suppresses
// it.
func (t *xwtr) sseRound(op x.Op) bool {
	c := &t.c
	i := &t.inst
	if !t.has(isaSSE41) {
		return false
	}
	d, isX := xmmOf(i.Args[0])
	imm, isImm := i.Args[2].(x.Imm)
	if !isX || !isImm {
		return false
	}
	k := wasmfp.K{Dbl: op == x.ROUNDSD || op == x.ROUNDPD}
	size := 4
	if k.Dbl {
		size = 8
	}
	elems := 1
	if op == x.ROUNDPS || op == x.ROUNDPD {
		elems = 16 / size
	}
	src, ok := t.fsrc(k, i.Args[1], size*elems, elems > 1 && t.lane == nil)
	if !ok {
		return false
	}
	mode := []int{wasmfp.RoundNearest, wasmfp.RoundMinus, wasmfp.RoundPlus, wasmfp.RoundZero}[imm&3]
	if imm&4 != 0 {
		mode = wasmfp.RoundNearest // MXCSR's, which fp checks
	}
	e := t.fp()
	var rs []uint32
	for el := range elems {
		xl := t.flocal(k, func() { src(el) })
		e.IsNaN(k, xl)
		t.bail()
		xd := xl
		if !k.Dbl {
			xd = t.flocal(wasmfp.Double, func() { c.LocalGet(xl); c.Op(w.F64PromoteF32) })
		}
		rd := t.local(w.F64)
		e.Round(xd, mode)
		c.LocalSet(rd)
		if imm&8 == 0 {
			c.LocalGet(rd)
			c.LocalGet(xd)
			c.Op(w.F32Ne + w.F64CmpDelta)
			t.precision()
		}
		r := rd
		if !k.Dbl {
			r = t.flocal(k, func() { c.LocalGet(rd); c.Op(w.F32DemoteF64) })
		}
		rs = append(rs, r)
	}
	for el, r := range rs {
		t.xsetFloat(k, d, el, r)
	}
	return true
}

// sseShuffleFP translates the moves, unpacks, shuffles and blends of
// floating-point data, which compute nothing: shuffles of the destination
// and the source.
func (t *xwtr) sseShuffleFP() bool {
	c := &t.c
	i := &t.inst
	op := i.Op
	a, b := i.Args[0], i.Args[1]
	var lanes [16]byte
	set := func(at, from, n int) {
		for k := range n {
			lanes[at+k] = byte(from + k)
		}
	}
	identity := func() { set(0, 0, 16) }
	imm := 0
	if v, ok := i.Args[2].(x.Imm); ok {
		imm = int(v)
	}
	switch op {
	case x.MOVLPS, x.MOVLPD, x.MOVHPS, x.MOVHPD, x.MOVNTI, x.UNPCKLPS, x.UNPCKHPS, x.UNPCKLPD, x.UNPCKHPD,
		x.SHUFPS, x.SHUFPD, x.MOVHLPS, x.MOVLHPS, x.MOVSLDUP, x.MOVSHDUP, x.MOVDDUP, x.BLENDPS, x.BLENDPD,
		x.BLENDVPS, x.BLENDVPD:
	default:
		return t.sseInt()
	}
	// Moves of 8 bytes between memory and a half of a register.
	switch op {
	case x.MOVLPS, x.MOVLPD, x.MOVHPS, x.MOVHPD:
		half := uint32(0)
		if op == x.MOVHPS || op == x.MOVHPD {
			half = 8
		}
		if d, isX := xmmOf(a); isX {
			m, isMem := b.(x.Mem)
			if !isMem || t.lane != nil {
				return false
			}
			h, ok := t.vmem(m, 8, wasmjit.Load, false)
			if !ok {
				return false
			}
			c.LocalGet(xlRegs)
			c.LocalGet(h)
			c.Mem(w.I64Load, 0, 0, 0)
			c.Mem(w.I64Store, 0, 0, ymmOff(d)+half)
			return true
		}
		m, isMem := a.(x.Mem)
		s, isX := xmmOf(b)
		if !isMem || !isX || t.lane != nil {
			return false
		}
		h, ok := t.vmem(m, 8, wasmjit.Store, false)
		if !ok {
			return false
		}
		c.LocalGet(h)
		c.LocalGet(xlRegs)
		c.Mem(w.I64Load, 0, 0, ymmOff(s)+half)
		c.Mem(w.I64Store, 0, 0, 0)
		return true
	case x.MOVNTI:
		r, isReg := b.(x.Reg)
		m, isMem := a.(x.Mem)
		if !isReg || !isMem {
			return false
		}
		_, n, _ := regInfo(r)
		h, ok := t.vmem(m, n, wasmjit.Store, false)
		if !ok {
			return false
		}
		c.LocalGet(h)
		t.readReg(r)
		c.Mem(xstore(n), 0, 0, 0)
		return true
	}
	d, isX := xmmOf(a)
	if !isX {
		return false
	}
	var src func()
	srcSize := 16
	switch op {
	case x.MOVDDUP:
		srcSize = 8
	}
	if s, isX := xmmOf(b); isX {
		src = func() { t.xget(s) }
	} else if m, isMem := b.(x.Mem); isMem {
		aligned := t.lane == nil && op != x.MOVDDUP && op != x.MOVSLDUP && op != x.MOVSHDUP
		h, ok := t.vmem(m, srcSize, wasmjit.Load, aligned)
		if !ok {
			return false
		}
		if srcSize == 8 {
			src = func() { c.LocalGet(h); c.Mem(w.I64Load, 0, 0, 0); c.SIMD(sI64Splat) }
		} else {
			src = func() { c.LocalGet(h); c.V128Load(0, 0) }
		}
	} else {
		return false
	}
	switch op {
	case x.UNPCKLPS:
		set(0, 0, 4)
		set(4, 16, 4)
		set(8, 4, 4)
		set(12, 20, 4)
	case x.UNPCKHPS:
		set(0, 8, 4)
		set(4, 24, 4)
		set(8, 12, 4)
		set(12, 28, 4)
	case x.UNPCKLPD:
		set(0, 0, 8)
		set(8, 16, 8)
	case x.UNPCKHPD:
		set(0, 8, 8)
		set(8, 24, 8)
	case x.SHUFPS:
		for k := range 4 {
			from := 4 * (imm >> (2 * k) & 3)
			if k >= 2 {
				from += 16
			}
			set(4*k, from, 4)
		}
	case x.SHUFPD:
		set(0, 8*(imm&1), 8)
		set(8, 16+8*(imm>>1&1), 8)
	case x.MOVHLPS:
		identity()
		set(0, 24, 8)
	case x.MOVLHPS:
		identity()
		set(8, 16, 8)
	case x.MOVSLDUP, x.MOVSHDUP, x.MOVDDUP:
		if !t.has(isaSSE3) {
			return false
		}
		switch op {
		case x.MOVSLDUP:
			set(0, 16, 4)
			set(4, 16, 4)
			set(8, 24, 4)
			set(12, 24, 4)
		case x.MOVSHDUP:
			set(0, 20, 4)
			set(4, 20, 4)
			set(8, 28, 4)
			set(12, 28, 4)
		default:
			set(0, 16, 8)
			set(8, 16, 8)
		}
	case x.BLENDPS, x.BLENDPD:
		if !t.has(isaSSE41) {
			return false
		}
		size := 4
		if op == x.BLENDPD {
			size = 8
		}
		for k := range 16 / size {
			from := k * size
			if imm>>k&1 != 0 {
				from += 16
			}
			set(k*size, from, size)
		}
	case x.BLENDVPS, x.BLENDVPD:
		if !t.has(isaSSE41) {
			return false
		}
		// Where the sign of an element of XMM0 is set, the source's.
		t.putXMM(d, func() {
			src()
			t.xget(d)
			t.xget(0)
			if op == x.BLENDVPS {
				c.I32Const(31)
				c.SIMD(0xac) // i32x4.shr_s
			} else {
				c.I32Const(63)
				c.SIMD(0xcc) // i64x2.shr_s
			}
			c.SIMD(sBitselect)
		})
		return true
	default:
		return t.sseInt()
	}
	t.putXMM(d, func() {
		t.xget(d)
		src()
		c.Shuffle(lanes)
	})
	return true
}

// sseInt translates the integers of SSE that packed leaves: the shifts by
// a register, the high halves of products, PSADBW, the inserts and
// extracts of elements, and those of SSSE3 and SSE4.1.
func (t *xwtr) sseInt() bool {
	c := &t.c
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
		if !isX || op != x.PEXTRW && !t.has(isaSSE41) {
			return false
		}
		size := map[x.Op]int{x.PEXTRW: 2, x.PEXTRB: 1, x.PEXTRD: 4, x.PEXTRQ: 8, x.EXTRACTPS: 4}[op]
		e := imm & (16/size - 1)
		v := t.local(w.I64)
		t.xget(s)
		switch size {
		case 1:
			c.SIMDLane(sI8Extract, byte(e))
			c.Op(w.I64ExtendI32U)
		case 2:
			c.SIMDLane(sI16Extract, byte(e))
			c.Op(w.I64ExtendI32U)
		case 4:
			c.SIMDLane(sI32Extract, byte(e))
			c.Op(w.I64ExtendI32U)
		default:
			c.SIMDLane(sI64Extract, byte(e))
		}
		c.LocalSet(v)
		switch dst := a.(type) {
		case x.Reg:
			return t.writeReg(dst, func() { c.LocalGet(v) })
		case x.Mem:
			h, ok := t.vmem(dst, size, wasmjit.Store, false)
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
		if !isX || op != x.PINSRW && !t.has(isaSSE41) {
			return false
		}
		size := map[x.Op]int{x.PINSRW: 2, x.PINSRB: 1, x.PINSRD: 4, x.PINSRQ: 8, x.INSERTPS: 4}[op]
		v := t.local(w.I64)
		e := imm & (16/size - 1)
		if op == x.INSERTPS {
			e = imm >> 4 & 3
			if s, isX := xmmOf(b); isX {
				t.xget(s)
				c.SIMDLane(sI32Extract, byte(imm>>6&3))
				c.Op(w.I64ExtendI32U)
			} else if m, isMem := b.(x.Mem); isMem && t.lane == nil {
				h, ok := t.vmem(m, 4, wasmjit.Load, false)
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
				h, ok := t.vmem(m, size, wasmjit.Load, false)
				if !ok {
					return false
				}
				c.LocalGet(h)
				c.Mem(xload(size), 0, 0, 0)
			} else if src, ok := t.operand(b, t.width(b), wasmjit.Load); ok {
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
				c.SIMDLane(sI8Replace, byte(e))
			case 2:
				c.Op(w.I32WrapI64)
				c.SIMDLane(sI16Replace, byte(e))
			case 4:
				c.Op(w.I32WrapI64)
				c.SIMDLane(sI32Replace, byte(e))
			default:
				c.SIMDLane(sI64Replace, byte(e))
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
		if !isX || !t.has(isaSSE41) {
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
			c.SIMD(sAnyTrue)
			c.Op(w.I32Eqz, w.I64ExtendI32U)
			c.I64Const(6)
			c.Op(w.I64Shl)
			src()
			t.xget(d)
			c.SIMD(w.V128AndNot)
			c.SIMD(sAnyTrue)
			c.Op(w.I32Eqz, w.I64ExtendI32U, w.I64Or)
		})
		return true
	}
	d, isX := xmmOf(a)
	if !isX {
		return false
	}
	// The SSSE3 and SSE4.1 ones of two vectors.
	need := map[x.Op]uint64{
		x.PABSB: isaSSSE3, x.PABSW: isaSSSE3, x.PABSD: isaSSSE3, x.PSIGNB: isaSSSE3, x.PSIGNW: isaSSSE3, x.PSIGND: isaSSSE3,
		x.PHADDW: isaSSSE3, x.PHADDD: isaSSSE3, x.PHSUBW: isaSSSE3, x.PHSUBD: isaSSSE3, x.PHADDSW: isaSSSE3, x.PHSUBSW: isaSSSE3,
		x.PMADDUBSW: isaSSSE3, x.PMULHRSW: isaSSSE3, x.PALIGNR: isaSSSE3,
		x.PMINSB: isaSSE41, x.PMINSD: isaSSE41, x.PMINUW: isaSSE41, x.PMINUD: isaSSE41,
		x.PMAXSB: isaSSE41, x.PMAXSD: isaSSE41, x.PMAXUW: isaSSE41, x.PMAXUD: isaSSE41,
		x.PMULLD: isaSSE41, x.PMULDQ: isaSSE41, x.PCMPEQQ: isaSSE41, x.PCMPGTQ: isaSSE42, x.PACKUSDW: isaSSE41,
		x.PBLENDW: isaSSE41, x.PBLENDVB: isaSSE41, x.MPSADBW: isaSSE41, x.PHMINPOSUW: isaSSE41,
		x.PMOVSXBW: isaSSE41, x.PMOVSXBD: isaSSE41, x.PMOVSXBQ: isaSSE41, x.PMOVSXWD: isaSSE41, x.PMOVSXWQ: isaSSE41, x.PMOVSXDQ: isaSSE41,
		x.PMOVZXBW: isaSSE41, x.PMOVZXBD: isaSSE41, x.PMOVZXBQ: isaSSE41, x.PMOVZXWD: isaSSE41, x.PMOVZXWQ: isaSSE41, x.PMOVZXDQ: isaSSE41,
	}
	if f, ok := need[op]; ok && !t.has(f) {
		return false
	}
	// PMOVSX and PMOVZX: of the low bytes of the source.
	type widen struct {
		times  int  // extends
		from   int  // bytes of the source
		size   int  // of an element of the source, as sExtend has it
		signed bool // or zero
	}
	widens := map[x.Op]widen{
		x.PMOVSXBW: {1, 8, 0, true}, x.PMOVSXBD: {2, 4, 0, true}, x.PMOVSXBQ: {3, 2, 0, true},
		x.PMOVSXWD: {1, 8, 1, true}, x.PMOVSXWQ: {2, 4, 1, true}, x.PMOVSXDQ: {1, 8, 2, true},
		x.PMOVZXBW: {1, 8, 0, false}, x.PMOVZXBD: {2, 4, 0, false}, x.PMOVZXBQ: {3, 2, 0, false},
		x.PMOVZXWD: {1, 8, 1, false}, x.PMOVZXWQ: {2, 4, 1, false}, x.PMOVZXDQ: {1, 8, 2, false},
	}
	if wd, ok := widens[op]; ok {
		var src func()
		if s, isX := xmmOf(b); isX {
			src = func() { t.xget(s) }
		} else if m, isMem := b.(x.Mem); isMem && t.lane == nil {
			h, ok := t.vmem(m, wd.from, wasmjit.Load, false)
			if !ok {
				return false
			}
			src = func() { c.LocalGet(h); c.Mem(xload(wd.from), 0, 0, 0); c.SIMD(sI64Splat) }
		} else {
			return false
		}
		t.putXMM(d, func() {
			src()
			for k := range wd.times {
				c.SIMD(sExtend[wd.size+k+1] + 2*boolU32(!wd.signed))
			}
		})
		return true
	}
	// Shifts by the count in a register: all of the bits out at the
	// width or more, or the sign.
	shiftOps := map[x.Op][2]uint32{
		x.PSLLW: {2, 0x8b}, x.PSLLD: {4, 0xab}, x.PSLLQ: {8, 0xcb},
		x.PSRLW: {2, 0x8d}, x.PSRLD: {4, 0xad}, x.PSRLQ: {8, 0xcd},
		x.PSRAW: {2, 0x8c}, x.PSRAD: {4, 0xac},
	}
	if sh, ok := shiftOps[op]; ok {
		if _, isImm := b.(x.Imm); isImm {
			return false // packed's
		}
		src, ok := t.v128(b, t.lane == nil)
		if !ok {
			return false
		}
		bits := int64(8 * sh[0])
		cnt := t.local(w.I64)
		src()
		c.SIMDLane(sI64Extract, 0)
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
			c.SIMD(sNeg[size])
			t.xget(d)
			src()
			c.V128Const([16]byte{})
			c.SIMD(sLtS[size])
			c.SIMD(sBitselect)
			src()
			c.V128Const([16]byte{})
			c.SIMD(sEq[size])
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
				c.SIMD(sAdd[lsize])
			case x.PHSUBW, x.PHSUBD:
				c.SIMD(sSub[lsize])
			case x.PHADDSW:
				c.SIMD(0x8f)
			default:
				c.SIMD(0x92)
			}
		case x.PMADDUBSW:
			// Unsigned bytes of d times signed bytes of s, as words, and
			// the sums of pairs, saturated.
			lo, hi := t.local(w.V128), t.local(w.V128)
			for k, l := range [2]uint32{lo, hi} {
				t.xget(d)
				c.SIMD(sExtend[1] + uint32(k) + 2)
				src()
				c.SIMD(sExtend[1] + uint32(k))
				c.SIMD(sMul[1])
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
			lo, hi := t.local(w.V128), t.local(w.V128)
			for k, l := range [2]uint32{lo, hi} {
				t.xget(d)
				src()
				c.SIMD(sExtMul[2] + uint32(k) + u)
				if op == x.PMULHRSW {
					c.V128Const(splatBytes(0x4000, 32))
					c.SIMD(sAdd[2])
					c.I32Const(15)
					c.SIMD(sShrS[2])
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
			ad := t.local(w.V128)
			t.xget(d)
			src()
			c.SIMD(sMaxU[0])
			t.xget(d)
			src()
			c.SIMD(sMinU[0])
			c.SIMD(sSub[0])
			c.SIMD(sPairs[1] + 1)
			c.SIMD(sPairs[2] + 1)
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
			c.SIMD(sAdd[3])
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
			c.SIMD(map[x.Op]uint32{
				x.PMINSB: 0x76, x.PMINSD: 0xb6, x.PMINUW: 0x97, x.PMINUD: 0xb7,
				x.PMAXSB: 0x78, x.PMAXSD: 0xb8, x.PMAXUW: 0x99, x.PMAXUD: 0xb9,
				x.PMULLD: 0xb5, x.PCMPEQQ: 0xd6, x.PCMPGTQ: 0xd9, x.PACKUSDW: 0x86,
			}[op])
		case x.PMULDQ:
			// The low doublewords of each quadword, signed.
			for _, f := range []func(){func() { t.xget(d) }, src} {
				f()
				c.I32Const(32)
				c.SIMD(sShl[3])
				c.I32Const(32)
				c.SIMD(sShrS[3])
			}
			c.SIMD(sMul[3])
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
			c.SIMD(sShrS[0])
			c.SIMD(sBitselect)
		case x.MPSADBW:
			// Eight sums of |d - s| of four bytes: d's from each of eight
			// on, s's four that the constant chooses.
			from, at := imm&4, imm&3*4
			for k := range 4 {
				var dl, sl [16]byte
				for j := range 16 {
					dl[j], sl[j] = byte(from+k+j%8), byte(at+k)
				}
				dk, sk := t.local(w.V128), t.local(w.V128)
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
				c.SIMD(sMaxU[0])
				c.LocalGet(dk)
				c.LocalGet(sk)
				c.SIMD(sMinU[0])
				c.SIMD(sSub[0])
				c.SIMD(sExtend[1] + 2) // i16x8.extend_low_i8x16_u
				if k > 0 {
					c.SIMD(sAdd[1])
				}
			}
		case x.PHMINPOSUW:
			// The least word, and the index of the first such.
			v, least := t.local(w.V128), t.local(w.V128)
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
				c.SIMD(sMinU[1])
				c.LocalSet(least)
			}
			c.V128Const([16]byte{})
			c.LocalGet(least)
			c.SIMDLane(sI16Extract, 0)
			c.LocalGet(v)
			c.LocalGet(least)
			c.SIMD(sEq[1])
			c.SIMD(0x84) // i16x8.bitmask
			c.Op(w.I32Ctz)
			c.I32Const(16)
			c.Op(w.I32Shl, w.I32Or, w.I64ExtendI32U)
			c.SIMDLane(sI64Replace, 0)
		}
	})
	return true
}

// sseReciprocal translates RCPSS, RCPPS, RSQRTSS and RSQRTPS as the
// interpreter's reciprocal approximates them: 1/x or 1/sqrt(x) in double
// precision, rounded to single; a denormal is a zero, and a denormal
// result one too. They leave MXCSR as it is.
func (t *xwtr) sseReciprocal() bool {
	c := &t.c
	i := &t.inst
	op := i.Op
	d, isX := xmmOf(i.Args[0])
	if !isX {
		return false
	}
	packed := op == x.RCPPS || op == x.RSQRTPS
	sqrt := op == x.RSQRTSS || op == x.RSQRTPS
	elems := 1
	if packed {
		elems = 4
	}
	src, ok := t.fsrc(wasmfp.Single, i.Args[1], 4*elems, packed && t.lane == nil)
	if !ok {
		return false
	}
	results := make([]uint32, elems)
	for el := range results {
		v, mag, r := t.local(w.I32), t.local(w.I32), t.local(w.I32)
		src(el)
		c.Op(w.I32ReinterpretF32)
		c.LocalTee(v)
		c.I32Const(0x7fffffff)
		c.Op(w.I32And)
		c.LocalSet(mag)
		choose := func(alt func(), cond func()) {
			alt()
			c.LocalGet(r)
			cond()
			c.Select()
			c.LocalSet(r)
		}
		sign := func() {
			c.LocalGet(v)
			c.I32Const(-0x80000000)
			c.Op(w.I32And)
		}
		c.F64Const(1)
		c.LocalGet(v)
		c.Op(w.F32ReinterpretI32, w.F64PromoteF32)
		if sqrt {
			c.Op(w.F32Sqrt + w.F64Delta)
		}
		c.Op(w.F32Div+w.F64Delta, w.F32DemoteF64, w.I32ReinterpretF32)
		c.LocalSet(r)
		choose(sign, func() { // a result too small for a normal number
			c.LocalGet(r)
			c.I32Const(0x7f800000)
			c.Op(w.I32And, w.I32Eqz)
		})
		if sqrt {
			choose(func() { c.I32Const(-0x400000) }, func() { // of a negative number
				c.LocalGet(v)
				c.I32Const(0)
				c.Op(w.I32LtS)
			})
		}
		choose(func() { sign(); c.I32Const(0x7f800000); c.Op(w.I32Or) }, func() { // of a denormal, or zero
			c.LocalGet(mag)
			c.I32Const(0x00800000)
			c.Op(w.I32LtU)
		})
		choose(func() { c.LocalGet(v); c.I32Const(0x400000); c.Op(w.I32Or) }, func() { // of a NaN, quiet
			c.LocalGet(mag)
			c.I32Const(0x7f800000)
			c.Op(w.I32GtU)
		})
		results[el] = t.flocal(wasmfp.Single, func() {
			c.LocalGet(r)
			c.Op(w.F32ReinterpretI32)
		})
	}
	for el, l := range results {
		t.xsetFloat(wasmfp.Single, d, el, l)
	}
	return true
}

// try runs a translation, and forgets what it began if it fails.
func (t *xwtr) try(f func() bool) bool {
	s := t.save()
	if f() {
		return true
	}
	t.restore(s)
	return false
}

// SIMD instructions by the size of their lanes, and the rest, as the
// AArch64 translator names them.
var (
	sAdd    = [4]uint32{0x6e, 0x8e, 0xae, 0xce}
	sSub    = [4]uint32{0x71, 0x91, 0xb1, 0xd1}
	sMul    = [4]uint32{0, 0x95, 0xb5, 0xd5}
	sEq     = [4]uint32{0x23, 0x2d, 0x37, 0xd6}
	sLtS    = [4]uint32{0x25, 0x2f, 0x39, 0xd8}
	sMinU   = [4]uint32{0x77, 0x97, 0xb7, 0}
	sMaxU   = [4]uint32{0x79, 0x99, 0xb9, 0}
	sNeg    = [4]uint32{0x61, 0x81, 0xa1, 0xc1}
	sShl    = [4]uint32{0x6b, 0x8b, 0xab, 0xcb}
	sShrS   = [4]uint32{0x6c, 0x8c, 0xac, 0xcc}
	sExtend = [4]uint32{0, 0x87, 0xa7, 0xc7}
	sPairs  = [4]uint32{0, 0x7c, 0x7e, 0}
	sExtMul = [4]uint32{0, 0x9c, 0xbc, 0xdc}
)

func boolU32(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// splatBytes is the vector of the element v of eb bits.
func splatBytes(v uint64, eb uint32) (b [16]byte) {
	for k := 0; k < 16; k += int(eb / 8) {
		for j := range int(eb / 8) {
			b[k+j] = byte(v >> (8 * j))
		}
	}
	return b
}

// sseDot translates DPPS and DPPD: the products of the elements that the
// constant's high bits choose, their sum, in pairs, and that in the
// elements its low bits choose, zeros in the others.
func (t *xwtr) sseDot() bool {
	i := &t.inst
	k, n := wasmfp.Single, 4
	if i.Op == x.DPPD {
		k, n = wasmfp.Double, 8
	}
	d, isX := xmmOf(i.Args[0])
	v, isImm := i.Args[2].(x.Imm)
	if !isX || !isImm || !t.has(isaSSE41) {
		return false
	}
	imm := int(byte(v))
	src, ok := t.fsrc(k, i.Args[1], 16, t.lane == nil)
	if !ok {
		return false
	}
	e := t.fp()
	zero := t.flocal(k, func() { e.Const(k, 0) })
	terms := make([]uint32, 16/n)
	for j := range terms {
		terms[j] = zero
		if imm&(0x10<<j) != 0 {
			xl := t.flocal(k, func() { t.xfloat(k, d, j) })
			yl := t.flocal(k, func() { src(j) })
			terms[j] = t.local(k.Ty())
			e.Mul(k, xl, yl, terms[j])
		}
	}
	sum := func(a, b uint32) uint32 {
		r := t.local(k.Ty())
		e.Add(k, a, b, r)
		return r
	}
	total := sum(terms[0], terms[1])
	if n == 4 {
		total = sum(total, sum(terms[2], terms[3]))
	}
	for j := range terms {
		r := zero
		if imm&(1<<j) != 0 {
			r = total
		}
		t.xsetFloat(k, d, j, r)
	}
	return true
}
