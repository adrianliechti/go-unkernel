package x64

import (
	"math/bits"
	"unsafe"

	"github.com/adrianliechti/roomette/internal/jitmem"
)

// What the engine (engine.go) needs of an AArch64 host.
//
// Translated code has the guest's general registers in X0 to X15 and its
// XMM registers in V0 to V15. The guest's flags are the host's: N is SF, Z
// is ZF, V is OF, and C is CF inverted, which is what a comparison leaves
// on AArch64, so that every condition of the guest's is one of the host's.
// Inside a block the translator knows where C is CF as it is instead (after
// an addition, say) and inverts it before anything that needs the other
// sense. PF and AF, which AArch64 does not have, are kept as what they are
// computed from: the last result in hPF, and in hAF a value whose bit 4,
// xored with that of hPF, is the carry out of the low four bits.

// codeSize is how much host code the engine keeps: less than a branch
// reaches, so that every block can jump straight to every other.
const codeSize = 120 << 20

// maxCode is the most that ROOMETTE_NATIVE_CODE may ask for: a branch
// reaches 128 MiB.
const maxCode = 127 << 20

// Slots of state.slot, which translated code reaches through hSt.
const (
	slotBudget = iota // instructions left, signed
	slotPage          // the guest address of the page whose code is running
	slotInfo          // which exit was taken
	slotRegs          // host address of the task's register frame
	slotResume        // host address the entry stub jumps to
	slotNZCV          // the host's flags
	slotPF
	slotAF
	slotHostFP // the host's FPCR while the guest's is in its place
	slotFP     // the guest's rounding, as FPCR has it
	slotFPSR   // what translated code raised of floating-point exceptions
	slotFPOn   // FPCR is the guest's, and FPSR has only the guest's exceptions
	// The page that the guest's stack was last written in, as the number
	// of the guest's page and the host's address of it: what the stack
	// pointer leads to is looked for here first (lookupStack). noStack is
	// the number while there is none, which no page has.
	slotStack
	slotStackHost
	slotFS
	slotGS
	slotA  // hA as an exit left it: a guest pc, or the address of an access
	slotLR // where the entry stub returns to
	slotJC // host address of the jump cache
	// For each group (groups.go) that is open: the host's address of its
	// bytes less the guest's. Translated code has group 0's in hG.
	slotGroup
	nSlots = 32

	tlbOff = nSlots * 8
)

// What the processor has beyond ARMv8.0, which decides how translated code
// does a few things:
//
// hostFlagM: the instructions that set single flags (CFINV, RMIF). Without
// them the flags go through a general register.
//
// hostFlagM2: AXFLAG, which makes of a floating-point comparison's flags
// what x86-64 has for it.
//
// hostAFP: the two bits of FPCR that make floating point behave as it does
// on x86-64. AH gives its NaNs (the default one negative, of two operands
// the first) and its minimum and maximum; NEP makes an instruction on one
// number leave the rest of its destination as it was. Without them a
// result that is a NaN is the interpreter's to compute.
var hostFlagM, hostFlagM2, hostAFP = hostFeatures()

func hostOK() bool { return true }

const noStack = 1 << 52

// unstack forgets the stack's page: something may have changed what it is,
// or it may no longer be written to without the engine's hearing of it.
func (e *engine) unstack() { e.st.slot[slotStack] = noStack }

// emptyTag is the tag of entry i of the table while it has no page: the
// address of a page whose place in the table is another. Translated code
// adds the size of an access to what the tag leaves of its address, without
// a look at whether the sum wraps around to a small number (see lookup).
// With an address that has this entry it cannot: the bits that pick the
// entry would have to differ from the tag's in every place. They are the
// same as the tag's for a page's own tag; and of the empty tags, zero has
// them all different only for the last entry, which is why that one, too,
// has the tag of the second page.
func emptyTag(i uint64) uint64 {
	if i == 0 || i == tlbSize-1 {
		return 1 << 12
	}
	return 0
}

// patch makes the branch at site go to target.
func (e *engine) patch(site, target uintptr) {
	i := int(site - e.codeBase)
	jitmem.BeginWrite()
	le.PutUint32(e.code[i:], 0x14000000|uint32((int64(target)-int64(site))>>2)&0x03ffffff)
	jitmem.EndWrite(unsafe.Pointer(&e.code[i]), 4)
}

// emitStubs makes the code that enters and leaves translated code. On the
// way in the guest's registers come from the frame, and on the way out
// they go back.
func (e *engine) emitStubs() {
	var a asm
	slot := func(s int) int { return 8 * s }
	a.mov(true, hSt, 0)
	a.store(8, 30, hSt, slot(slotLR))
	a.load(8, hB, hSt, slot(slotRegs))
	for i := range uint32(16) {
		a.loadq(i, hB, frameXMM+32*int(i))
	}
	a.load(8, hA, hSt, slot(slotNZCV))
	a.msrNZCV(hA)
	a.load(8, hPF, hSt, slot(slotPF))
	a.load(8, hAF, hSt, slot(slotAF))
	a.load(8, hBud, hSt, slot(slotBudget))
	a.load(8, hPg, hSt, slot(slotPage))
	a.load(8, hG, hSt, slot(slotGroup))
	for g := uint32(0); g < 16; g += 2 {
		a.pair(true, g, g+1, hB, frameGPR+8*int(g))
	}
	a.load(8, hA, hSt, slot(slotA))
	a.load(8, hB, hSt, slot(slotResume))
	a.br(hB)

	// Out: the exit is in hB, and hA has a pc or an address for it.
	exit := a.pos()
	a.store(8, hB, hSt, slot(slotInfo))
	a.store(8, hA, hSt, slot(slotA))
	a.load(8, hB, hSt, slot(slotRegs))
	for g := uint32(0); g < 16; g += 2 {
		a.pair(false, g, g+1, hB, frameGPR+8*int(g))
	}
	for i := range uint32(16) {
		a.storeq(i, hB, frameXMM+32*int(i))
	}
	a.mrsNZCV(hA)
	a.store(8, hA, hSt, slot(slotNZCV))
	a.store(8, hPF, hSt, slot(slotPF))
	a.store(8, hAF, hSt, slot(slotAF))
	a.store(8, hBud, hSt, slot(slotBudget))
	a.store(8, hPg, hSt, slot(slotPage))
	a.store(8, hG, hSt, slot(slotGroup))
	// The host's control of floating point again, if the guest's took its
	// place, and what the guest raised kept for save.
	a.load(8, hA, hSt, slot(slotFPOn))
	off := a.cbz(true, hA)
	a.emit(0xd53b4420 | hA) // MRS hA, FPSR
	a.load(8, hB, hSt, slot(slotFPSR))
	a.rrr(opORR, true, hA, hA, hB)
	a.store(8, hA, hSt, slot(slotFPSR))
	a.load(8, hA, hSt, slot(slotHostFP))
	a.msrFPCR(hA)
	a.store(8, zr, hSt, slot(slotFPOn))
	a.bind(off)
	a.load(8, 30, hSt, slot(slotLR))
	a.emit(0xd65f03c0) // RET

	// The guest's control of floating point in place of the host's: code
	// that computes with floating point calls this where it finds that the
	// host's is still there. Writing FPCR costs as much as everything else
	// on the way in and out together, and most code never needs it.
	fp := a.pos()
	a.mrsFPCR(hA)
	a.store(8, hA, hSt, slot(slotHostFP))
	a.load(8, hA, hSt, slot(slotFP))
	a.msrFPCR(hA)
	a.emit(0xd51b443f) // MSR FPSR, XZR
	a.movImm(hA, 1)
	a.store(8, hA, hSt, slot(slotFPOn))
	a.emit(0xd65f03c0) // RET
	// The stack's page from the table, for an address in hA that is not
	// in the page which the state remembers: the host's address of the
	// page in hB, or zero if the table does not have it. A page that may
	// be written to is the one to remember from now on. These use hC.
	var helpers [2]int
	for write := range 2 {
		helpers[write] = a.pos()
		a.ubfx(true, hB, hA, 12, tlbBits)
		a.rrs(opADD, true, hB, hSt, hB, 5)
		a.load(8, hC, hB, tlbOff+8*write)
		a.rrr(opEOR, true, hC, hC, hA)
		a.lsr(true, hC, hC, 12)
		miss := a.cbnz(true, hC)
		keep := -1
		if write == 0 {
			a.load(8, hC, hB, tlbOff+8)
			a.rrr(opEOR, true, hC, hC, hA)
			a.lsr(true, hC, hC, 12)
		}
		a.load(8, hB, hB, tlbOff+16)
		if write == 0 {
			keep = a.cbnz(true, hC)
		}
		a.lsr(true, hC, hA, 12)
		a.pair(false, hC, hB, hSt, slot(slotStack))
		if keep >= 0 {
			a.bind(keep)
		}
		a.emit(0xd65f03c0) // RET
		a.bind(miss)
		a.movImm(hB, 0)
		a.emit(0xd65f03c0)
	}
	e.entry = e.install(a.bytes(nil))
	e.exitCommon = e.entry + uintptr(4*exit)
	e.fpOn = e.entry + uintptr(4*fp)
	e.stackRead, e.stackWrite = e.entry+uintptr(4*helpers[0]), e.entry+uintptr(4*helpers[1])
	e.st.slot[slotStack] = noStack
	e.stubs = e.pos
	e.st.slot[slotJC] = uint64(uintptr(unsafe.Pointer(&e.st.jc[0])))
}

// missAt says which access exit d left for: its place in the table and the
// guest address, which translated code leaves in hA.
func (e *engine) missAt(d *exitDesc) (i, va uint64, ok bool) {
	va = e.st.slot[slotA]
	return va >> 12 & (tlbSize - 1), va, true
}

// hostUsable reports whether translated code can run with the task's
// control of floating point: not with denormals taken for zero or results
// flushed to it, which AArch64 does otherwise than x86-64.
func hostUsable(r *registers) bool { return r.mxcsr&(1<<15|1<<6) == 0 }

// load gives the state what translated code has there of the task's
// registers, and save gives the task what it left there. last is the exit
// that translated code took last, if it ran.
func (e *engine) load(r *registers) {
	st := e.st
	f := r.flags
	// C is the guest's carry inverted.
	st.slot[slotNZCV] = f&sf<<24 | f&zf<<24 | (^f&cf)<<29 | f&of<<17
	parity := uint64(1)
	if f&pf != 0 {
		parity = 0
	}
	st.slot[slotPF] = parity
	st.slot[slotAF] = parity ^ f&af
	// Rounding: x86-64 has down as 1 and up as 2, AArch64 the other way.
	rc := uint64(r.mxcsr >> 13 & 3)
	st.slot[slotFP] = (rc>>1 | rc&1<<1) << 22
	if hostAFP {
		st.slot[slotFP] |= 1<<1 | 1<<2 // AH and NEP
	}
	st.slot[slotFPSR], st.slot[slotFPOn] = 0, 0
}

func (e *engine) save(r *registers, last *exitDesc) {
	st := e.st
	nzcv := st.slot[slotNZCV]
	carry := ^nzcv >> 29 & 1
	if last != nil && last.carry {
		carry ^= 1
	}
	parity := st.slot[slotPF]
	f := carry | nzcv>>24&(sf|zf) | nzcv>>17&of | (parity^st.slot[slotAF])&af
	if bits.OnesCount8(uint8(parity))&1 == 0 {
		f |= pf
	}
	r.flags = r.flags&^arithmeticFlags | f
	// The exceptions that the host raised, as MXCSR has them: invalid,
	// denormal, division by zero, overflow, underflow, inexact.
	fpsr := uint32(st.slot[slotFPSR])
	r.mxcsr |= fpsr&1 | fpsr>>7&1<<1 | fpsr>>1&1<<2 | fpsr>>2&1<<3 | fpsr>>3&1<<4 | fpsr>>4&1<<5
}
