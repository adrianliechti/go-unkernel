package x64

import (
	"math/bits"
	"slices"
	"sync"

	"github.com/adrianliechti/roomette/internal/wasmfp"
	w "github.com/adrianliechti/roomette/internal/wasmgen"
	"github.com/adrianliechti/roomette/internal/wasmjit"
	x "golang.org/x/arch/x86/x86asm"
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
	// operands (wasm_vex.go).
	lane *[3]uint32
	// em emits the floating point, for all the blocks that the translator
	// makes.
	em *wasmfp.Emitter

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
	*t = xwtr{c: t.c, locals: t.locals[:0], at: t.at[:0], refunds: t.refunds[:0], nAt: t.nAt[:0], cpu: cpu, page: page, off: off, em: t.em}
	if t.em == nil {
		t.em = &wasmfp.Emitter{C: &t.c, Temp: t.local, Bail: t.bail, Inexact: t.precision, Denormal: true}
	}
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

// xSubCond is the comparison of the operands of a subtraction that
// condition cc is: of B, E, BE, L, LE and their negations.
var xSubCond = [16]byte{
	2: w.I64LtU, 3: w.I64GeU, 4: w.I64Eq, 5: w.I64Ne, 6: w.I64LeU, 7: w.I64GtU,
	12: w.I64LtS, 13: w.I64GeS, 14: w.I64LeS, 15: w.I64GtS,
}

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
			if cc>>1 >= 6 {
				signed(t.fa)
				signed(t.fb)
			} else {
				c.LocalGet(t.fa)
				c.LocalGet(t.fb)
			}
			c.Op(xSubCond[cc])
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
	return uint32(t.fk)<<2 | uint32(bits.TrailingZeros(uint(t.fn)))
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

// xload and xstore are the instructions that load and store n bytes of an
// i64.
func xload(n int) byte {
	switch n {
	case 1:
		return w.I64Load8U
	case 2:
		return w.I64Load16U
	case 4:
		return w.I64Load32U
	}
	return w.I64Load
}

func xstore(n int) byte {
	switch n {
	case 1:
		return w.I64Store8
	case 2:
		return w.I64Store16
	case 4:
		return w.I64Store32
	}
	return w.I64Store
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

// An operand of an instruction, made ready: get pushes its value, and set
// writes it (after any memory it reaches was looked up for a write).
type xopnd struct {
	t   *xwtr
	n   int    // bytes
	reg x.Reg  // a register, if not zero
	imm int64  // a constant, if mem is not set
	h   uint32 // the local of the kernel's address of memory
	mem bool
}

func (o xopnd) get() {
	c := &o.t.c
	switch {
	case o.reg != 0:
		o.t.readReg(o.reg)
	case o.mem:
		c.LocalGet(o.h)
		c.Mem(xload(o.n), 0, 0, 0)
	default:
		c.I64Const(o.imm)
	}
}

func (o xopnd) set(v func()) {
	c := &o.t.c
	if o.reg != 0 {
		o.t.writeReg(o.reg, v)
		return
	}
	c.LocalGet(o.h)
	v()
	c.Mem(xstore(o.n), 0, 0, 0)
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
		return xopnd{t: t, n: n, reg: v}, true
	case x.Imm:
		if write {
			return o, false
		}
		return xopnd{t: t, n: n, imm: int64(uint64(v) & mask(n))}, true
	case x.Mem:
		if !t.address(v, true) {
			return o, false
		}
		t.lookup(n, access)
		h := t.local(w.I32)
		c.LocalGet(t.h)
		c.LocalSet(h)
		return xopnd{t: t, n: n, h: h, mem: true}, true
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

// one translates the instruction t.inst with the handlers of its op, in
// their order: the first that takes it.
func (t *xwtr) one() (ok, end bool) {
	i := &t.inst
	for _, arg := range i.Args[:2] {
		if r, isReg := arg.(x.Reg); isReg && r >= x.M0 && r <= x.M7 {
			return false, false // MMX
		}
	}
	return t.dispatch()
}

// dispatch has the handlers of t.inst's op translate it, in their order:
// the first that takes it. What the last began of one that it does not
// take is for the caller to forget.
func (t *xwtr) dispatch() (ok, end bool) {
	hs := xHandlers(t.inst.Op)
	for k, h := range hs {
		if k+1 == len(hs) {
			return h(t)
		}
		s := t.save()
		if ok, end = h(t); ok {
			return ok, end
		}
		t.restore(s)
	}
	return false, false
}

// sse translates t.inst, an instruction of SSE on a lane of a VEX one's
// operands (wasm_vex.go).
func (t *xwtr) sse() bool {
	ok, _ := t.dispatch()
	return ok
}

// args are the instruction's op, its first two operands and the width of
// the first.
func (t *xwtr) args() (op x.Op, a, b x.Arg, n int) {
	i := &t.inst
	return i.Op, i.Args[0], i.Args[1], t.width(i.Args[0])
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

// logicFlags pushes PF, ZF and SF of the value in local v, of n bytes.
func (t *xwtr) logicFlags(v uint32, n int) {
	saved := [3]int{int(t.fk), t.fn, 0}
	t.c.LocalGet(v)
	t.c.LocalSet(t.fr)
	t.fk, t.fn = xfLogic, n
	t.flags()
	t.fk, t.fn = uint8(saved[0]), saved[1]
}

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

// bail pops an i32 and leaves the block for the interpreter if it is not
// zero.
func (t *xwtr) bail() {
	t.c.If(w.Void)
	t.exitHere()
	t.c.End()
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
