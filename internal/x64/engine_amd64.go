package x64

import (
	"unsafe"

	"github.com/adrianliechti/roomette/internal/jitmem"
	"golang.org/x/sys/cpu"
)

// What the engine (engine.go) needs of an x86-64 host.

// codeSize is how much host code the engine keeps. When it is full the
// engine forgets every block and starts again. Only what is used of it
// takes memory.
const codeSize = 256 << 20

// maxCode is the most that ROOMETTE_NATIVE_CODE may ask for.
const maxCode = 1024 << 20

// Slots of state.slot, which translated code reaches through hSt.
const (
	slotBudget = iota // instructions left, signed
	slotPage          // the guest address of the page whose code is running
	slotInfo          // which exit was taken
	slotRegs          // host address of the task's register frame
	slotResume        // host address the entry stub jumps to
	slotFlags         // the guest's flags as LAHF and SETO leave them
	slotHostMX        // the host's MXCSR while guest code runs
	slotMX            // the guest's
	slotFS
	slotGS
	slotA   // hA as an exit left it: a guest pc, or what remains of an address
	slotB   // hB
	slotAux // the target of a call while its return address is pushed
	// The guest's flags as PUSHFQ leaves them, while the host's are not
	// all the guest's: translator.fs.
	slotKeep
	// The host's addresses of the bytes of the groups (groups.go) that
	// are open.
	slotGroup
	slotHome = slotGroup + groupSlots // the guest registers that have no host register, in order
	nSlots   = 32

	tlbOff = nSlots * 8
	jcOff  = tlbOff + tlbSize*32
)

func slot(s int) opnd { return xm(hSt, int32(8*s)) }

// homeSlot is where a guest register without a host register is.
var homeSlot = func() (m [16]opnd) {
	n := slotHome
	for g, h := range home {
		if h == homed {
			m[g] = slot(n)
			n++
		}
	}
	return
}()

// emptyTag is the tag of entry i of the table while it has no page: the
// address of a page whose place in the table is another.
func emptyTag(i uint64) uint64 {
	if i == 0 {
		return 1 << 12
	}
	return 0
}

// hostOK reports whether the host runs every instruction that the guest is
// told it may use, and what the translator itself emits.
func hostOK() bool {
	return cpu.X86.HasSSE3 && cpu.X86.HasSSSE3 && cpu.X86.HasSSE41 && cpu.X86.HasSSE42 && cpu.X86.HasPOPCNT &&
		cpu.X86.HasBMI1 && cpu.X86.HasBMI2 && cpu.X86.HasCX16 && hostExtended()
}

// hostYMM reports whether the guest's YMM registers are the host's while
// translated code runs: whether the guest may have AVX and the host has
// it. A host without AVX leaves the guest's VEX instructions to the
// interpreter, and one without AVX2, FMA or F16C those of the extension
// (classifyAVX).
func hostYMM() bool { return SupportedISA&isaAVX != 0 && cpu.X86.HasAVX }

// patch makes the jump at site go to target.
func (e *engine) patch(site, target uintptr) {
	i := int(site - e.codeBase)
	jitmem.BeginWrite()
	le.PutUint32(e.code[i+1:], uint32(int64(target)-int64(site)-5))
	jitmem.EndWrite(unsafe.Pointer(&e.code[i]), 5)
}

// emitStubs makes the code that enters and leaves translated code. On the
// way in the guest's registers come from the frame, but for the few that
// translated code has in the state; on the way out they go back.
func (e *engine) emitStubs() {
	var a asm
	a.mov(true, hSt, xr(hRDI))
	a.mxcsr(3, slot(slotHostMX))
	a.mxcsr(2, slot(slotMX))
	a.mov(true, hA, slot(slotRegs))
	ymm := hostYMM()
	var dirty, done int
	if ymm {
		// The upper halves of the guest's YMM registers are loaded only
		// if one of them is not zero: on Intel's processors an SSE
		// instruction is slower while they are in use.
		a.mov(true, hB, xm(hA, frameXMM+16))
		for i := range int32(32) {
			if i > 0 {
				a.alu(aluOr, true, hB, xm(hA, frameXMM+32*(i/2)+16+8*(i%2)))
			}
		}
		dirty = a.jcc(ccNE)
	}
	if cpu.X86.HasAVX {
		a.raw(0xc5, 0xf8, 0x77) // vzeroupper: the guest's code is SSE
	}
	for i := range uint8(16) {
		a.movdq(0x6f, i, xm(hA, frameXMM+32*int32(i)))
	}
	if ymm {
		done = a.jmp()
		a.bind(dirty)
		for i := range uint8(16) {
			a.movdqy(0x6f, i, xm(hA, frameXMM+32*int32(i)))
		}
		a.bind(done)
	}
	a.mov(false, hRAX, slot(slotFlags))
	a.loadFlags()
	for g, h := range home {
		if h != homed {
			a.mov(true, h, xm(hA, frameGPR+8*int32(g)))
		}
	}
	a.mov(true, hB, slot(slotB))
	a.mov(true, hA, slot(slotA))
	a.jmpMem(slot(slotResume))

	exit := len(a.b)
	a.movTo(true, slot(slotA), hA)
	a.movTo(true, slot(slotB), hB)
	a.mov(true, hA, slot(slotRegs))
	for g, h := range home {
		if h != homed {
			a.movTo(true, xm(hA, frameGPR+8*int32(g)), h)
		}
	}
	a.saveFlags()
	a.movTo(false, slot(slotFlags), hRAX)
	for i := range uint8(16) {
		if ymm {
			a.movdqy(0x7f, i, xm(hA, frameXMM+32*int32(i)))
		} else {
			a.movdq(0x7f, i, xm(hA, frameXMM+32*int32(i)))
		}
	}
	if ymm {
		a.raw(0xc5, 0xf8, 0x77) // vzeroupper, for Go's code
	}
	a.mxcsr(3, slot(slotMX))
	a.mxcsr(2, slot(slotHostMX))
	a.raw(0xc3)
	e.entry = e.install(a.b)
	e.exitCommon = e.entry + uintptr(exit)
	e.stubs = e.pos
}

// unstack is for a host whose translated code remembers a page that it may
// write to besides what the table says: this one does not.
func (e *engine) unstack() {}

// hostUsable reports whether translated code can run with the task's
// control of floating point: it runs with the guest's own MXCSR. A guest
// that is offered AVX runs its VEX instructions on the host: they need the
// kernel to have enabled them in XCR0, as it does.
func hostUsable(r *registers) bool { return SupportedISA&isaAVX == 0 || r.xcr0&6 == 6 }

// missAt says which access exit d left for: its place in the table and the
// guest address. Translated code leaves the place in hB and, in hA, the
// address xored with the tag that did not match.
func (e *engine) missAt(d *exitDesc) (i, va uint64, ok bool) {
	st := e.st
	i = st.slot[slotB] >> 5
	if i >= tlbSize {
		return 0, 0, false
	}
	t := &st.tlb[i]
	tag := t.rtag
	if d.write {
		tag = t.wtag
	}
	return i, st.slot[slotA] ^ tag, true
}

// keptFlags gives the guest the flags that translated code kept in
// slotKeep, for an exit taken while the host's flags were not theirs.
func (e *engine) keptFlags(d *exitDesc) {
	if d.kept {
		f := e.st.slot[slotKeep]
		e.st.slot[slotFlags] = (f&0xd5|2)<<8 | f>>11&1
	}
}

// load gives the state what translated code has there of the task's
// registers, and save gives the task what it left there. last is the exit
// that translated code took last, if it ran.
func (e *engine) load(r *registers) {
	st := e.st
	st.slot[slotFlags] = (r.flags&0xd5|2)<<8 | r.flags>>11&1
	st.slot[slotMX] = uint64(r.mxcsr&0xffff | 0x1f80)
	n := slotHome
	for g, h := range home {
		if h == homed {
			st.slot[n] = r.gpr[g]
			n++
		}
	}
}

func (e *engine) save(r *registers, last *exitDesc) {
	st := e.st
	f := st.slot[slotFlags]
	r.flags = r.flags&^arithmeticFlags | f>>8&0xd5 | f&1<<11
	r.mxcsr = r.mxcsr&^0xffff | uint32(st.slot[slotMX])&0xffff
	n := slotHome
	for g, h := range home {
		if h == homed {
			r.gpr[g] = st.slot[n]
			n++
		}
	}
}
