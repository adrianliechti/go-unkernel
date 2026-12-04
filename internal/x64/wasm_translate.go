package x64

import (
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
	"slices"
	"sync"
)

// The translator to WebAssembly makes a function of each block of x86-64
// code (wasmjit.Func), as the AArch64 one does: it keeps the general
// registers in locals, and the flags of the last instruction that set them
// as its operands, so that a compare and the jump after it are one
// comparison. It takes the integer instructions that compiled code uses
// most; the interpreter runs the others.

// Where struct kw_x64_regs has what the translator uses.
const (
	xrRIP    = 128
	xrFlags  = 136
	xrFS     = 152
	xrGS     = 160
	xrCompat = 180
)

// How the translator has the flags.
const (
	xfMem   = iota // in the registers
	xfLocal        // the arithmetic flags in the local fl, as RFLAGS has them
	xfAdd          // those of fa + fb, of fn bytes
	xfSub          // fa - fb
	xfLogic        // of the result fr: CF, OF and AF clear
	xfInc          // fa + 1, with CF in fc
	xfDec          // fa - 1, with CF in fc
)

const (
	xlRegs = 0
	xlPage = 1
)

// xMaxBlock is the most instructions in a block.
const xMaxBlock = 64

type xwtr struct {
	// lane, when not nil, has the v128 locals that are XMM0, XMM1 and
	// XMM2 while a VEX instruction runs as one of SSE on a lane of its
	// operands (wasm_avx.go).
	lane *[3]uint32

	c      w.Code
	locals []byte
	g      [16]uint32 // 1 + the local of a general register, 0 if none
	dirty  uint16
	fk     uint8
	fn     int // bytes of the operation that set the flags
	fdirty bool

	fa, fb, fr, fc, fl, fz, va, t0, t1, t2, t3 uint32 // i64
	e, h, u0                                   uint32 // i32
	xpc, xrefund                               uint32 // i64
	xcode, xfk                                 uint32 // i32
	fkinds                                     uint32

	cpu     *CPU
	page    []byte
	off     uint64   // where the block starts in its page
	at      []uint64 // where its instructions start, and the end of the last
	k       int      // the instruction being translated
	fill    uint32
	targets []uint64
	refunds []xrefund
	inst    x.Inst

	// As in the AArch64 translator: a block that branches back to its
	// start is a loop of WebAssembly (selfLoop), translated as one (loop)
	// with the registers it reads (used) loaded first, and n's places in
	// the loop's start (nAt).
	selfLoop, loop bool
	used           uint16
	nAt            []int
	n              int // the instructions of the block, for its last code

	// A jump ahead in the page goes on at its target (follow), in the same
	// block; end is the end of the bytes that the block was made from.
	follow int64
	end    uint64
}

type xrefund struct{ at, done int }

// xwtrs are translators to use again: their buffers are most of what
// translating allocates, which the collector of Go in WebAssembly feels.
var xwtrs = sync.Pool{New: func() any { return new(xwtr) }}

func newXwtr(cpu *CPU, page []byte, off uint64) *xwtr {
	t := xwtrs.Get().(*xwtr)
	*t = xwtr{c: t.c, locals: t.locals[:0], at: t.at[:0], refunds: t.refunds[:0], nAt: t.nAt[:0], cpu: cpu, page: page, off: off}
	t.c.Truncate(0, 0)
	t.c.Grow(4096)
	for _, l := range []*uint32{&t.fa, &t.fb, &t.fr, &t.fc, &t.fl, &t.fz, &t.va, &t.t0, &t.t1, &t.t2, &t.t3, &t.xpc, &t.xrefund} {
		*l = t.local(w.I64)
	}
	for _, l := range []*uint32{&t.e, &t.h, &t.u0, &t.xcode, &t.xfk} {
		*l = t.local(w.I32)
	}
	return t
}

// free gives the translator back, for another block.
func (t *xwtr) free() {
	t.cpu, t.page = nil, nil
	xwtrs.Put(t)
}

func (t *xwtr) local(ty byte) uint32 {
	t.locals = append(t.locals, ty)
	return 2 + uint32(len(t.locals)) - 1
}

type xsnap struct {
	g                [16]uint32
	dirty            uint16
	fk               uint8
	fn               int
	fdirty           bool
	code, depth      int
	targets, refunds int
	fkinds           uint32
	used             uint16
}

func (t *xwtr) save() xsnap {
	return xsnap{t.g, t.dirty, t.fk, t.fn, t.fdirty, t.c.Len(), t.c.Depth(), len(t.targets), len(t.refunds), t.fkinds, t.used}
}

func (t *xwtr) restore(s xsnap) {
	t.g, t.dirty, t.fk, t.fn, t.fdirty, t.fkinds, t.used = s.g, s.dirty, s.fk, s.fn, s.fdirty, s.fkinds, s.used
	t.c.Truncate(s.code, s.depth)
	t.targets, t.refunds = t.targets[:s.targets], t.refunds[:s.refunds]
}

// Registers.

func (t *xwtr) get(i int) {
	c := &t.c
	if t.loop {
		// The block's start loads it.
		if t.g[i] == 0 {
			t.g[i] = t.local(w.I64) + 1
		}
		t.used |= 1 << i
		c.LocalGet(t.g[i] - 1)
		return
	}
	if t.g[i] == 0 {
		l := t.local(w.I64)
		t.g[i] = l + 1
		c.LocalGet(xlRegs)
		c.Mem(w.I64Load, 0, 3, uint32(8*i))
		c.LocalTee(l)
		return
	}
	c.LocalGet(t.g[i] - 1)
}

func (t *xwtr) set(i int) {
	if t.g[i] == 0 {
		t.g[i] = t.local(w.I64) + 1
	}
	t.c.LocalSet(t.g[i] - 1)
	t.dirty |= 1 << i
}

func (t *xwtr) mask(n int) {
	if n < 8 {
		t.c.I64Const(int64(mask(n)))
		t.c.Op(w.I64And)
	}
}

// sext sign-extends the value of n bytes on the stack to 64 bits.
func (t *xwtr) sext(n int) {
	switch n {
	case 1:
		t.c.Op(w.I64Extend8S)
	case 2:
		t.c.Op(w.I64Extend16S)
	case 4:
		t.c.Op(w.I64Extend32S)
	}
}

// readReg pushes register r, of its own width, zero-extended.
func (t *xwtr) readReg(r x.Reg) bool {
	i, n, shift := regInfo(r)
	if i < 0 {
		return false
	}
	t.get(i)
	if shift != 0 {
		t.c.I64Const(int64(shift))
		t.c.Op(w.I64ShrU)
	}
	t.mask(n)
	return true
}

// writeReg writes the value that v pushes to register r, as the processor
// does: four bytes clear the upper half, one or two leave the rest.
func (t *xwtr) writeReg(r x.Reg, v func()) bool {
	c := &t.c
	i, n, shift := regInfo(r)
	if i < 0 {
		return false
	}
	switch {
	case n == 8:
		v()
	case n == 4:
		v()
		c.Op(w.I32WrapI64, w.I64ExtendI32U)
	default:
		t.get(i)
		c.I64Const(bitsOf(^(mask(n) << shift)))
		c.Op(w.I64And)
		v()
		t.mask(n)
		if shift != 0 {
			c.I64Const(int64(shift))
			c.Op(w.I64Shl)
		}
		c.Op(w.I64Or)
	}
	t.set(i)
	return true
}

func (t *xwtr) pushPC(at uint64) {
	t.c.LocalGet(xlPage)
	t.c.I64Const(int64(at))
	t.c.Op(w.I64Add)
}

// next is the offset in the page of the instruction after this one.
func (t *xwtr) next() uint64 { return t.at[t.k+1] }

// Flags.

const xArith = cf | pf | af | zf | sf | of

// bitsOf is v as an immediate of i64.const.
func bitsOf(v uint64) int64 { return int64(v) }

// flags pushes the arithmetic flags of the lazy kinds, as RFLAGS has them.
func (t *xwtr) flags() {
	c := &t.c
	bits := int64(8 * t.fn)
	get := func(l uint32) func() { return func() { c.LocalGet(l) } }
	bit := func(v func(), shift int64, at int64) { // (v >> shift & 1) << at
		v()
		if shift != 0 {
			c.I64Const(shift)
			c.Op(w.I64ShrU)
		}
		c.I64Const(1)
		c.Op(w.I64And)
		if at != 0 {
			c.I64Const(at)
			c.Op(w.I64Shl)
		}
	}
	// PF, ZF, SF of fr.
	c.LocalGet(t.fr)
	c.I64Const(0xff)
	c.Op(w.I64And, w.I64Popc)
	c.I64Const(1)
	c.Op(w.I64And, w.I64Eqz, w.I64ExtendI32U)
	c.I64Const(2)
	c.Op(w.I64Shl)
	c.LocalGet(t.fr)
	c.Op(w.I64Eqz, w.I64ExtendI32U)
	c.I64Const(6)
	c.Op(w.I64Shl, w.I64Or)
	bit(get(t.fr), bits-1, 7)
	c.Op(w.I64Or)
	if t.fk == xfLogic {
		return
	}
	// AF.
	c.LocalGet(t.fa)
	c.LocalGet(t.fb)
	c.Op(w.I64Xor)
	c.LocalGet(t.fr)
	c.Op(w.I64Xor)
	c.I64Const(0x10)
	c.Op(w.I64And, w.I64Or)
	// CF.
	switch t.fk {
	case xfAdd:
		c.LocalGet(t.fr)
		c.LocalGet(t.fa)
		c.Op(w.I64LtU, w.I64ExtendI32U)
	case xfSub:
		c.LocalGet(t.fa)
		c.LocalGet(t.fb)
		c.Op(w.I64LtU, w.I64ExtendI32U)
	default:
		c.LocalGet(t.fc)
	}
	c.Op(w.I64Or)
	// OF: add (a^r)&(b^r), sub (a^b)&(a^r).
	if t.fk == xfAdd || t.fk == xfInc {
		c.LocalGet(t.fa)
		c.LocalGet(t.fr)
		c.Op(w.I64Xor)
		c.LocalGet(t.fb)
		c.LocalGet(t.fr)
		c.Op(w.I64Xor, w.I64And)
	} else {
		c.LocalGet(t.fa)
		c.LocalGet(t.fb)
		c.Op(w.I64Xor)
		c.LocalGet(t.fa)
		c.LocalGet(t.fr)
		c.Op(w.I64Xor, w.I64And)
	}
	c.I64Const(bits - 1)
	c.Op(w.I64ShrU)
	c.I64Const(1)
	c.Op(w.I64And)
	c.I64Const(11)
	c.Op(w.I64Shl, w.I64Or)
}

// materialize makes the translator have the arithmetic flags in fl.
func (t *xwtr) materialize() {
	c := &t.c
	switch t.fk {
	case xfLocal:
		return
	case xfMem:
		c.LocalGet(xlRegs)
		c.Mem(w.I64Load, 0, 3, xrFlags)
		c.I64Const(int64(xArith))
		c.Op(w.I64And)
		c.LocalSet(t.fl)
		t.fk, t.fdirty = xfLocal, false
	default:
		t.flags()
		c.LocalSet(t.fl)
		t.fk, t.fdirty = xfLocal, true
	}
}

// setFlag sets the lazy flags to kind k of n bytes.
func (t *xwtr) setFlags(k uint8, n int) { t.fk, t.fn = k, n }

// cond pushes an i32 that is not zero if condition cc holds (ccOf).
func (t *xwtr) cond(cc uint32) {
	c := &t.c
	neg := cc&1 != 0
	not := func() {
		if neg {
			c.Op(w.I32Eqz)
		}
	}
	signed := func(l uint32) {
		c.LocalGet(l)
		t.sext(t.fn)
	}
	switch t.fk {
	case xfSub:
		switch cc >> 1 {
		case 1, 2, 3, 6, 7: // B, E, BE, L, LE and their negations
			ops := map[uint32][2]byte{
				2: {w.I64LtU, w.I64GeU}, 3: {w.I64GeU, w.I64LtU},
				4: {w.I64Eq, w.I64Ne}, 5: {w.I64Ne, w.I64Eq},
				6: {w.I64LeU, w.I64GtU}, 7: {w.I64GtU, w.I64LeU},
				12: {w.I64LtS, w.I64GeS}, 13: {w.I64GeS, w.I64LtS},
				14: {w.I64LeS, w.I64GtS}, 15: {w.I64GtS, w.I64LeS},
			}[cc]
			if cc>>1 >= 6 {
				signed(t.fa)
				signed(t.fb)
			} else {
				c.LocalGet(t.fa)
				c.LocalGet(t.fb)
			}
			c.Op(ops[0])
			return
		case 4: // S
			signed(t.fr)
			c.I64Const(0)
			c.Op(w.I64LtS)
			not()
			return
		}
	case xfLogic, xfInc, xfDec, xfAdd:
		switch cc >> 1 {
		case 2: // E
			c.LocalGet(t.fr)
			c.Op(w.I64Eqz)
			not()
			return
		case 4: // S
			signed(t.fr)
			c.I64Const(0)
			c.Op(w.I64LtS)
			not()
			return
		}
		if t.fk == xfLogic {
			switch cc >> 1 {
			case 0, 1: // O, B: clear
				c.I32Const(0)
				not()
				return
			case 3: // BE: ZF
				c.LocalGet(t.fr)
				c.Op(w.I64Eqz)
				not()
				return
			case 6: // L: SF
				signed(t.fr)
				c.I64Const(0)
				c.Op(w.I64LtS)
				not()
				return
			case 7: // LE: ZF or SF
				signed(t.fr)
				c.I64Const(0)
				c.Op(w.I64LeS)
				not()
				return
			}
		}
	}
	// From the flags themselves.
	f := t.fl
	if t.fk == xfMem || t.fk == xfLocal {
		t.materialize()
	} else {
		t.flags()
		c.LocalSet(t.fz)
		f = t.fz
	}
	bit := func(at int64) {
		c.LocalGet(f)
		c.I64Const(at)
		c.Op(w.I64ShrU)
	}
	switch cc >> 1 {
	case 0:
		bit(11)
	case 1:
		bit(0)
	case 2:
		bit(6)
	case 3:
		c.LocalGet(f)
		c.I64Const(int64(cf | zf))
		c.Op(w.I64And)
		c.I64Const(0)
		c.Op(w.I64Ne, w.I64ExtendI32U)
	case 4:
		bit(7)
	case 5:
		bit(2)
	case 6:
		bit(7)
		bit(11)
		c.Op(w.I64Xor)
	case 7:
		bit(7)
		bit(11)
		c.Op(w.I64Xor)
		bit(6)
		c.Op(w.I64Or)
	}
	c.I64Const(1)
	c.Op(w.I64And, w.I64Eqz, w.I32Eqz)
	not()
}

// carry pushes CF as an i64 of 0 or 1.
func (t *xwtr) carry() {
	t.cond(2)
	t.c.I32Const(0)
	t.c.Op(w.I32Ne, w.I64ExtendI32U)
}

// Exits, as in the AArch64 translator: every exit branches to the block's
// last code, which writes back what the block changed.

func (t *xwtr) flagKind() uint32 {
	switch {
	case t.fk == xfMem || t.fk == xfLocal && !t.fdirty:
		return 0
	case t.fk == xfLocal:
		return 1
	}
	log := map[int]uint32{1: 0, 2: 1, 4: 2, 8: 3}[t.fn]
	return uint32(t.fk)<<2 | log
}

func (t *xwtr) leave(pc func(), code int32, refund func()) {
	c := &t.c
	pc()
	c.LocalSet(t.xpc)
	c.I32Const(code)
	c.LocalSet(t.xcode)
	refund()
	c.LocalSet(t.xrefund)
	k := t.flagKind()
	t.fkinds |= 1 << k
	c.I32Const(int32(k))
	c.LocalSet(t.xfk)
	c.Br(uint32(c.Depth() - 1))
}

// exit leaves before the block's end, with done of its instructions run.
func (t *xwtr) exit(done int, pc func(), code int32) {
	t.leave(pc, code, func() { t.refunds = append(t.refunds, xrefund{t.c.I64ConstFixed(0), done}) })
}

func (t *xwtr) exitEnd(pc func(), code int32) { t.leave(pc, code, func() { t.c.I64Const(0) }) }

// exitHere leaves for the host to run the instruction being translated.
func (t *xwtr) exitHere() {
	at := t.at[t.k]
	t.exit(t.k, func() { t.pushPC(at) }, wasmjit.ResultHost)
}

func (t *xwtr) tail() {
	c := &t.c
	for i := range 16 {
		if t.dirty&(1<<i) != 0 {
			c.LocalGet(xlRegs)
			c.LocalGet(t.g[i] - 1)
			c.Mem(w.I64Store, 0, 3, uint32(8*i))
		}
	}
	for k := uint32(1); k < 32; k++ {
		if t.fkinds&(1<<k) == 0 {
			continue
		}
		c.LocalGet(t.xfk)
		c.I32Const(int32(k))
		c.Op(w.I32Eq)
		c.If(w.Void)
		c.LocalGet(xlRegs)
		c.LocalGet(xlRegs)
		c.Mem(w.I64Load, 0, 3, xrFlags)
		c.I64Const(bitsOf(^xArith))
		c.Op(w.I64And)
		if k == 1 {
			c.LocalGet(t.fl)
		} else {
			t.fk, t.fn = uint8(k>>2), 1<<(k&3)
			t.flags()
		}
		c.Op(w.I64Or)
		c.Mem(w.I64Store, 0, 3, xrFlags)
		c.End()
	}
	c.LocalGet(xlRegs)
	c.LocalGet(t.xpc)
	c.Mem(w.I64Store, 0, 3, xrRIP)
	// The budget: a loop charged it at its start, each time round; a
	// block that is not one charges what ran of it here.
	c.I32Const(0)
	c.I32Const(0)
	c.Mem(w.I64Load, 1, 3, wasmjit.BudgetAt)
	c.LocalGet(t.xrefund)
	if !t.loop {
		c.I64Const(-int64(t.n))
		c.Op(w.I64Add)
	}
	c.Op(w.I64Add)
	c.Mem(w.I64Store, 1, 3, wasmjit.BudgetAt)
	wasmjit.Chain(c, xlRegs, t.xpc, t.xcode, t.e, 1)
}

// target notes a branch to offset at of the page.
func (t *xwtr) target(at uint64) {
	if at < 4096 {
		t.targets = append(t.targets, at)
	}
}

// Memory.

// address pushes the address of m (with its segment's base if seg).
func (t *xwtr) address(m x.Mem, seg bool) bool {
	c := &t.c
	c.I64Const(m.Disp)
	if m.Base != 0 {
		if m.Base == x.RIP || m.Base == x.EIP {
			t.pushPC(t.next())
		} else if !t.readReg(m.Base) {
			return false
		}
		c.Op(w.I64Add)
	}
	if m.Index != 0 {
		if !t.readReg(m.Index) {
			return false
		}
		if m.Scale > 1 {
			c.I64Const(int64(m.Scale))
			c.Op(w.I64Mul)
		}
		c.Op(w.I64Add)
	}
	if t.inst.AddrSize == 32 {
		c.Op(w.I32WrapI64, w.I64ExtendI32U)
	}
	if seg {
		switch m.Segment {
		case x.FS:
			c.LocalGet(xlRegs)
			c.Mem(w.I64Load, 0, 3, xrFS)
			c.Op(w.I64Add)
		case x.GS:
			c.LocalGet(xlRegs)
			c.Mem(w.I64Load, 0, 3, xrGS)
			c.Op(w.I64Add)
		case 0, x.CS, x.DS, x.ES, x.SS:
		default:
			return false
		}
	}
	return true
}

// lookup leaves in h the kernel's address of n bytes at the guest address
// on the stack, or leaves the block for the interpreter.
func (t *xwtr) lookup(n int, access int) {
	t.c.LocalSet(t.va)
	wasmjit.Lookup(&t.c, t.va, t.e, n, access, t.fill, t.exitHere)
	t.c.LocalSet(t.h)
}

func xload(n int) byte {
	return map[int]byte{1: w.I64Load8U, 2: w.I64Load16U, 4: w.I64Load32U, 8: w.I64Load}[n]
}

func xstore(n int) byte {
	return map[int]byte{1: w.I64Store8, 2: w.I64Store16, 4: w.I64Store32, 8: w.I64Store}[n]
}

// loadH pushes the n bytes at h.
func (t *xwtr) loadH(n int) {
	t.c.LocalGet(t.h)
	t.c.Mem(xload(n), 0, 0, 0)
}

// storeH stores the value that v pushes, n bytes, at h.
func (t *xwtr) storeH(n int, v func()) {
	t.c.LocalGet(t.h)
	v()
	t.c.Mem(xstore(n), 0, 0, 0)
}

// width is c.width of the instruction being translated.
func (t *xwtr) width(a x.Arg) int {
	if r, ok := a.(x.Reg); ok {
		if _, n, _ := regInfo(r); n != 0 {
			return n
		}
		if r >= x.ES && r <= x.GS {
			return 2
		}
	}
	if _, ok := a.(x.Mem); ok && t.inst.MemBytes > 0 {
		return t.inst.MemBytes
	}
	return t.inst.DataSize / 8
}

// An operand of an instruction, made ready: its value is pushed by get,
// and set writes it (after any memory it reaches was looked up for a
// write).
type xopnd struct {
	get func()
	set func(v func())
}

// operand prepares a, n bytes wide, to be read (access wasmjit.Load),
// written (Store) or both (Modify). A memory operand is looked up once, for
// both.
func (t *xwtr) operand(a x.Arg, n int, access int) (o xopnd, ok bool) {
	write := access != wasmjit.Load
	c := &t.c
	switch v := a.(type) {
	case x.Reg:
		if i, rn, _ := regInfo(v); i < 0 || rn != n {
			return o, false
		}
		return xopnd{get: func() { t.readReg(v) }, set: func(f func()) { t.writeReg(v, f) }}, true
	case x.Imm:
		if write {
			return o, false
		}
		return xopnd{get: func() { c.I64Const(int64(uint64(v) & mask(n))) }}, true
	case x.Mem:
		if !t.address(v, true) {
			return o, false
		}
		t.lookup(n, access)
		h := t.local(w.I32)
		c.LocalGet(t.h)
		c.LocalSet(h)
		return xopnd{
			get: func() { c.LocalGet(h); c.Mem(xload(n), 0, 0, 0) },
			set: func(f func()) { c.LocalGet(h); f(); c.Mem(xstore(n), 0, 0, 0) },
		}, true
	}
	return o, false
}

// Instructions.

// body translates the block's instructions and returns how many it has.
// again branches to the block's start, for a branch to offset to that goes
// there, if the block is translated as a loop.
func (t *xwtr) again(to int64) bool {
	if to != int64(t.off) {
		return false
	}
	t.selfLoop = true
	if !t.loop {
		return false
	}
	// The loop starts with the flags in fl.
	if t.fk != xfLocal {
		t.flags()
		t.c.LocalSet(t.fl)
	}
	t.c.Br(uint32(t.c.Depth() - 2))
	return true
}

func (t *xwtr) body() int {
	t.c.Block(w.Void)
	if t.loop {
		// Each time round, the budget for all of the block first. The
		// flags are in fl, and written back wherever the block leaves.
		t.fk, t.fdirty = xfLocal, true
		c := &t.c
		c.Loop(w.Void)
		c.I32Const(0)
		c.Mem(w.I64Load, 1, 3, wasmjit.BudgetAt)
		c.LocalTee(t.t0)
		t.nAt = append(t.nAt, c.I64ConstFixed(0))
		c.Op(w.I64LtS)
		c.If(w.Void)
		start := t.off
		t.k = 0
		t.exitEnd(func() { t.pushPC(start) }, wasmjit.ResultShort)
		c.End()
		c.I32Const(0)
		c.LocalGet(t.t0)
		t.nAt = append(t.nAt, c.I64ConstFixed(0))
		c.Op(w.I64Sub)
		c.Mem(w.I64Store, 1, 3, wasmjit.BudgetAt)
	}
	at := t.off
	for k := 0; ; k++ {
		t.k = k
		t.at = append(t.at[:k], at)
		if at >= 4096 || k == xMaxBlock {
			t.exitEnd(func() { t.pushPC(at) }, wasmjit.ResultContinue)
			return k
		}
		inst, ok := t.decode(at)
		if ok {
			t.inst = inst
			t.at = append(t.at[:k+1], at+uint64(inst.Len))
		}
		s := t.save()
		end := false
		t.follow = -1
		if ok {
			ok, end = t.one()
		}
		if !ok {
			t.restore(s)
			here := at
			t.exitEnd(func() { t.pushPC(here) }, wasmjit.ResultHost)
			return k
		}
		t.end = max(t.end, at+uint64(inst.Len))
		if end {
			return k + 1
		}
		if at += uint64(inst.Len); t.follow >= 0 {
			at = uint64(t.follow)
		}
	}
}

// decode decodes the instruction at offset at, if it is all in the page and
// one that the interpreter would run.
func (t *xwtr) decode(at uint64) (x.Inst, bool) {
	data := t.page[at:]
	var inst x.Inst
	var err error
	if len(data) >= 15 && t.cpu != nil {
		var p *x.Inst
		p, err = t.cpu.decodeBytes(data)
		inst = *p
	} else {
		inst, err = decode(data)
	}
	if err != nil || inst.Op == 0 || inst.Len <= 0 || inst.Len > len(data) {
		return inst, false
	}
	for _, p := range inst.Prefix {
		if p&x.PrefixInvalid != 0 {
			return inst, false
		}
	}
	return inst, true
}

// one translates the instruction t.inst.
func (t *xwtr) one() (ok, end bool) {
	c := &t.c
	i := &t.inst
	a, b := i.Args[0], i.Args[1]
	n := t.width(a)
	switch op := i.Op; op {
	case x.NOP, x.PAUSE, x.LFENCE, x.MFENCE, x.SFENCE, x.PREFETCHT0, x.PREFETCHT1, x.PREFETCHT2, x.PREFETCHNTA, x.PREFETCHW:
		return true, false
	case x.MOV:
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
	case x.MOVZX, x.MOVSX, x.MOVSXD:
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
	case x.LEA:
		m, ok := b.(x.Mem)
		if !ok || !t.address(m, false) {
			return false, false
		}
		c.LocalSet(t.t0)
		return t.writeReg(a.(x.Reg), func() { c.LocalGet(t.t0); t.mask(n) }), false
	case x.ADD, x.SUB, x.CMP, x.AND, x.OR, x.XOR, x.TEST:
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
	case x.INC, x.DEC, x.NEG, x.NOT:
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
	case x.SHL, x.SHR, x.SAR:
		if b == x.CL {
			return t.shiftCL(op, a, n), false
		}
		return t.shift(op, a, b, n), false
	case x.IMUL:
		if i.Args[1] == nil {
			return t.mul1(op, a, n), false
		}
		return t.imul(n), false
	case x.MUL:
		return t.mul1(op, a, n), false
	case x.BSWAP:
		return t.bswap(a), false
	case x.BSF, x.BSR:
		return t.bitScan(op, a, b, n), false
	case x.BT, x.BTS, x.BTR, x.BTC:
		return t.bitTest(op, a, b, n), false
	case x.ADC, x.SBB:
		return t.carryArith(op, a, b, n), false
	case x.CBW, x.CWDE, x.CDQE:
		regs := map[x.Op][2]x.Reg{x.CBW: {x.AL, x.AX}, x.CWDE: {x.AX, x.EAX}, x.CDQE: {x.EAX, x.RAX}}[op]
		_, from, _ := regInfo(regs[0])
		_, to, _ := regInfo(regs[1])
		return t.writeReg(regs[1], func() { t.readReg(regs[0]); t.sext(from); t.mask(to) }), false
	case x.CWD, x.CDQ, x.CQO:
		regs := map[x.Op][2]x.Reg{x.CWD: {x.AX, x.DX}, x.CDQ: {x.EAX, x.EDX}, x.CQO: {x.RAX, x.RDX}}[op]
		_, w2, _ := regInfo(regs[0])
		return t.writeReg(regs[1], func() {
			t.readReg(regs[0])
			t.sext(w2)
			c.I64Const(63)
			c.Op(w.I64ShrS)
			t.mask(w2)
		}), false
	case x.DIV, x.IDIV:
		return t.div(op, a, n), false
	case x.ROL, x.ROR, x.RCL, x.RCR:
		return t.rotShift(op, a, nil, b, n), false
	case x.SHLD, x.SHRD:
		return t.rotShift(op, a, b, i.Args[2], n), false
	case x.POPCNT, x.LZCNT, x.TZCNT:
		return t.bitCount(op, a, b, n), false
	case x.MOVBE:
		return t.movbe(a, b, n), false
	case x.CLC, x.STC, x.CMC, x.CLD, x.STD, x.LAHF, x.SAHF:
		return t.flagOp(op), false
	case opANDN, opBEXTR, opBLSI, opBLSMSK, opBLSR, opBZHI, opMULX, opPDEP, opPEXT, opRORX, opSARX, opSHLX, opSHRX:
		return t.bmi(op), false
	case x.CRC32:
		return t.crc32(a, b), false
	case x.CMPXCHG16B:
		return t.cmpxchg16b(a), false
	case x.CMPXCHG8B:
		return t.cmpxchg8b(a), false
	case x.LDMXCSR, x.STMXCSR:
		return t.mxcsr(op, a), false
	case x.PUSHFQ, x.POPFQ:
		return t.pushPopFlags(op), false
	case x.STOSB, x.STOSW, x.STOSD, x.STOSQ, x.MOVSB, x.MOVSW, x.MOVSD, x.MOVSQ, x.LODSB, x.LODSW, x.LODSD, x.LODSQ,
		x.SCASB, x.SCASW, x.SCASD, x.SCASQ, x.CMPSB, x.CMPSW, x.CMPSD, x.CMPSQ:
		return t.stringOp(op), false
	case x.XADD:
		return t.xadd(a, b, n), false
	case x.CMPXCHG:
		return t.cmpxchg(a, b, n), false
	case x.XCHG:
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
	case x.PUSH:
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
	case x.POP:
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
	case x.LEAVE:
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
	case x.CALL:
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
	case x.RET:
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
	case x.JMP:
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
	case x.SYSCALL:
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
	if t.sse() || t.avx() || t.try(t.vex) {
		return true, false
	}
	switch op := i.Op; {
	case op >= x.CMOVA && op <= x.CMOVS:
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
	case op >= x.SETA && op <= x.SETS:
		cc, _ := ccOf(op)
		dst, ok := t.operand(a, 1, wasmjit.Store)
		if !ok {
			return false, false
		}
		dst.set(func() { t.cond(cc); c.Op(w.I64ExtendI32U) })
		return true, false
	case op == x.LOOP || op == x.LOOPE || op == x.LOOPNE || op == x.JRCXZ || op == x.JECXZ ||
		op >= x.JA && op <= x.JS:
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
	return false, false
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

// translateWasm translates the block at offset off of page.
func translateWasm(cpu *CPU, page []byte, off uint64) (f wasmjit.Func, n int, targets []uint64) {
	t := newXwtr(cpu, page, off)
	defer func() { t.free() }()
	n = t.body()
	if n == 0 {
		return f, 0, nil
	}
	if t.selfLoop && wasmLoops {
		t.free()
		t = newXwtr(cpu, page, off)
		t.loop = true
		if t.body() != n {
			panic("x64: a block translates to another length as a loop")
		}
		for _, at := range t.nAt {
			t.c.PatchFixed(at, int64(n))
		}
		t.c.End()
	}
	for _, r := range t.refunds {
		t.c.PatchFixed(r.at, int64(n-r.done))
	}
	t.c.End()
	t.n = n
	t.tail()
	t.c.End()
	c := new(w.Code)
	c.Grow(64 + 8*16 + t.c.Len())
	if !t.loop {
		c.I32Const(0)
		c.Mem(w.I64Load, 1, 3, wasmjit.BudgetAt)
		c.I64Const(int64(n))
		c.Op(w.I64LtS)
		c.If(w.Void)
		c.I32Const(wasmjit.ResultShort)
		c.Return()
		c.End()
	} else {
		c.LocalGet(xlRegs)
		c.Mem(w.I64Load, 0, 3, xrFlags)
		c.I64Const(int64(xArith))
		c.Op(w.I64And)
		c.LocalSet(t.fl)
	}
	for r := range 16 {
		if (t.dirty|t.used)&(1<<r) != 0 {
			c.LocalGet(xlRegs)
			c.Mem(w.I64Load, 0, 3, uint32(8*r))
			c.LocalSet(t.g[r] - 1)
		}
	}
	c.Append(&t.c)
	return wasmjit.Func{Locals: slices.Clone(t.locals), Code: c, Span: int(t.end - off)}, n, t.targets
}

// wasmLoops has blocks that branch back to their start translated as
// loops, and wasmFollow blocks go on at the target of a branch ahead in
// their page: switches, for the tests and for measuring (SetWasmOptions).
var wasmLoops, wasmFollow = true, true

// SetWasmOptions turns the translator's loops and its following branches
// on or off.
func SetWasmOptions(loops, follow bool) { wasmLoops, wasmFollow = loops, follow }
