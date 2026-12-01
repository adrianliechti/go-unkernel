package x64

import (
	"math/bits"
	"unsafe"

	x "golang.org/x/arch/x86/x86asm"
)

// R0 points to the register frame and R1 to armState. R2..R7 hold operands,
// results and flags. Memory resolution preserves them all.
const (
	lhs       = 2
	rhs       = 3
	result    = 4
	flagsReg  = 5
	tmp       = 6
	aux       = 7
	vaReg     = 8
	hostReg   = 9
	offsetReg = 10
	pageReg   = 11
)

type armMiss struct {
	access   armAccess
	branches []int
}

type armAsm struct {
	isa      uint64
	words    []uint32
	misses   []armMiss
	start    armAccess
	next     uint64
	terminal bool
}

func (a *armAsm) emit(w uint32)         { a.words = append(a.words, w) }
func (a *armAsm) rr(op, d, n, m uint32) { a.emit(op | m<<16 | n<<5 | d) }
func (a *armAsm) imm(d uint32, v uint64) {
	if int64(v) < 0 && ^v < 65536 {
		a.emit(0x92800000 | uint32(^v)<<5 | d) // MOVN
		return
	}
	a.emit(0xd2800000 | uint32(uint16(v))<<5 | d)
	for shift := uint(16); shift < 64; shift += 16 {
		if part := uint32(uint16(v >> shift)); part != 0 {
			a.emit(0xf2800000 | uint32(shift/16)<<21 | part<<5 | d)
		}
	}
}

func (a *armAsm) addConst(d, n uint32, v int64) {
	switch {
	case v >= 0 && v < 4096:
		a.emit(0x91000000 | uint32(v)<<10 | n<<5 | d)
	case v < 0 && v > -4096:
		a.emit(0xd1000000 | uint32(-v)<<10 | n<<5 | d)
	default:
		a.imm(offsetReg, uint64(v))
		a.rr(0x8b000000, d, n, offsetReg)
	}
}

func (a *armAsm) load(size int, d, base uint32, off int) {
	a.emit(0x39400000 | uint32(bits.TrailingZeros(uint(size)))<<30 | uint32(off/size)<<10 | base<<5 | d)
}
func (a *armAsm) store(size int, d, base uint32, off int) {
	a.emit(0x39000000 | uint32(bits.TrailingZeros(uint(size)))<<30 | uint32(off/size)<<10 | base<<5 | d)
}
func (a *armAsm) bits(d, n, pos, width uint32) {
	a.emit(0xd3400000 | pos<<16 | (pos+width-1)<<10 | n<<5 | d) // UBFX
}
func (a *armAsm) insert(d, n, pos, width uint32) {
	a.emit(0xb3400000 | ((64-pos)&63)<<16 | (width-1)<<10 | n<<5 | d) // BFI
}
func (a *armAsm) cset(d, cond uint32) {
	a.emit(0x1a9f07e0 | (cond^1)<<12 | d)
}
func (a *armAsm) exit(which uint64) {
	a.imm(0, which)
	a.emit(0xd65f03c0)
}
func (a *armAsm) pcReg(d uint32) {
	a.store(8, d, 0, int(unsafe.Offsetof(registers{}.rip)))
}
func (a *armAsm) pcConst(v uint64) {
	a.imm(tmp, v)
	a.pcReg(tmp)
}

func (a *armAsm) address(m x.Mem, addrSize int, segment bool) bool {
	switch m.Base {
	case x.RIP, x.EIP:
		a.imm(vaReg, a.next+uint64(m.Disp))
	case 0:
		a.imm(vaReg, uint64(m.Disp))
	default:
		if !a.readReg(vaReg, m.Base) {
			return false
		}
		if m.Disp != 0 {
			a.addConst(vaReg, vaReg, m.Disp)
		}
	}
	if m.Index != 0 {
		if !a.readReg(pageReg, m.Index) {
			return false
		}
		a.rr(0x8b000000|uint32(bits.TrailingZeros8(m.Scale))<<10, vaReg, vaReg, pageReg)
	}
	if addrSize == 32 {
		a.bits(vaReg, vaReg, 0, 32)
	}
	if segment && (m.Segment == x.FS || m.Segment == x.GS) {
		off := unsafe.Offsetof(registers{}.fsBase)
		if m.Segment == x.GS {
			off = unsafe.Offsetof(registers{}.gsBase)
		}
		a.load(8, pageReg, 0, int(off))
		a.rr(0x8b000000, vaReg, vaReg, pageReg)
	}
	return true
}

// Resolve [R8, R8+size) into R9. On a miss, R8 is still the original VA,
// and this instruction has yet to commit any architectural state.
func (a *armAsm) lookup(size int, write bool) {
	m := armMiss{access: a.start}
	m.access.width, m.access.write = size, write
	if m.access.align {
		a.emit(0xf2400d1f) // TST X8,#15
		m.branches = append(m.branches, len(a.words))
		a.emit(0x54000001)
	}
	a.bits(pageReg, vaReg, 12, armTLBBits)
	a.rr(0x8b001400, pageReg, 12, pageReg) // ADD page, state, page, LSL #5
	off := uint32(0)
	if write {
		off = 2
	} // second pair of words
	a.emit(0xa9400000 | off<<15 | hostReg<<10 | pageReg<<5 | offsetReg) // LDP
	m.branches = append(m.branches, len(a.words))
	a.emit(0xb4000000 | hostReg) // CBZ host, miss
	a.rr(0xcb000000, offsetReg, vaReg, offsetReg)
	a.emit(0xf100001f | uint32(4096-size)<<10 | offsetReg<<5)
	m.branches = append(m.branches, len(a.words))
	a.emit(0x54000008) // B.HI miss (also catches cross-page accesses)
	a.rr(0x8b000000, hostReg, hostReg, offsetReg)
	a.misses = append(a.misses, m)
}

func (a *armAsm) readReg(d uint32, r x.Reg) bool {
	index, w, shift := regInfo(r)
	if index < 0 {
		return false
	}
	a.load(w, d, 0, 8*index+int(shift/8))
	return true
}

func (a *armAsm) writeReg(r x.Reg, d uint32) bool {
	index, w, shift := regInfo(r)
	if index < 0 {
		return false
	}
	if w == 4 {
		// A W-register result zero-extends even when the source was 64-bit.
		a.emit(0x2a0003e0 | d<<16 | d)
		w = 8
	}
	a.store(w, d, 0, 8*index+int(shift/8))
	return true
}

func (a *armAsm) operand(i *x.Inst, arg x.Arg, size int, d uint32) bool {
	switch v := arg.(type) {
	case x.Reg:
		return a.readReg(d, v)
	case x.Imm:
		a.imm(d, uint64(v)&mask(size))
	case x.Rel:
		a.imm(d, a.next+uint64(v))
	case x.Mem:
		if !a.address(v, i.AddrSize, true) {
			return false
		}
		a.lookup(size, false)
		a.load(size, d, hostReg, 0)
	default:
		return false
	}
	return true
}

func (a *armAsm) dest(i *x.Inst, arg x.Arg, size int, d uint32) bool {
	if r, ok := arg.(x.Reg); ok {
		return a.writeReg(r, d)
	}
	m, ok := arg.(x.Mem)
	if !ok || !a.address(m, i.AddrSize, true) {
		return false
	}
	a.lookup(size, true)
	a.store(size, d, hostReg, 0)
	return true
}
