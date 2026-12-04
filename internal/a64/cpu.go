package a64

import (
	"encoding/binary"
	"unsafe"
)

var le = binary.LittleEndian

// registers is struct kw_regs: the A64 state of a task, which Linux keeps in
// guest memory.
type registers struct {
	x                         [31]uint64
	sp, pc                    uint64
	flags, fpcr, fpsr, pstate uint32
	tpidr                     uint64
	v                         [32]vec
}

// What an instruction ends with: retired, or an event of kw_run that the
// interpreter reports (engine.go has the others).
const (
	retired      = -1
	evIllegal    = 3
	evBreakpoint = 4
	evMisaligned = 5
	evInterrupt  = 6
)

// Accesses to a page, as struct kw_event has them.
const (
	accRead  = 0
	accWrite = 1
	accExec  = 2
)

// An Interpreter runs AArch64 user code one instruction at a time. It
// shares the page tables, the exclusive monitor and the knowledge of which
// pages hold translated code with an Engine, if it has one.
type Interpreter struct {
	mmu  pageTables
	fast *Engine
	tlb  [256]tlbLine
	isa  uint64
	// monitor is the exclusive monitor without an Engine: exclKey of the
	// last load exclusive, or noPage.
	monitor uint64
	foreign func(page []byte) bool
	// stop, if set, is asked at each branch taken whether Run should stop
	// at its target.
	stop func(pc uint64) bool

	// The instruction that is running.
	r     *registers
	word  uint32
	pc    uint64
	next  uint64 // where the next one is, if this one retires
	count uint64 // instructions retired, for CNTVCT_EL0
	event int
	addr  uint64 // the address of a fault
	acc   uint32 // and its access
}

// A tlbLine is a guest page that the page tables allow some accesses to.
type tlbLine struct{ vpn, ppn, perms uint64 }

func NewInterpreter(ram []byte, fast *Engine) *Interpreter {
	return &Interpreter{mmu: pageTables{ram: ram}, fast: fast, isa: SupportedISA, monitor: noPage}
}

// SetMirror makes ram a copy of memory elsewhere that m keeps current
// (Mirror): in a browser, where the guest's memory is not Go's.
func (s *Interpreter) SetMirror(m *Mirror) { s.mmu.mirror = m }

// SetForeign names the function that hears of stores into pages which
// another translator, of another instruction set, may have code from. Such a
// page takes no store of translated AArch64 code that the function does not
// hear of.
func (s *Interpreter) SetForeign(f func(page []byte) bool) {
	s.foreign = f
	if s.fast != nil {
		s.fast.foreign = f
	}
}

// HasCode reports whether the AArch64 translator has code from the page,
// which is one that UserPage returned.
func (s *Interpreter) HasCode(page []byte) bool {
	if s.fast == nil || len(page) == 0 {
		return false
	}
	at := uint64(uintptr(unsafe.Pointer(&page[0])) - s.fast.ramBase)
	return at >= s.mmu.physBase && s.fast.pages[(at-s.mmu.physBase)>>12] != nil
}

// ClearReservation clears the exclusive monitor, as every entry into the
// kernel and return from it does.
func (s *Interpreter) ClearReservation() { *s.exclusive() = noPage }

// exclusive is where the monitor is: the Engine's, which translated code
// uses too, or the interpreter's own.
func (s *Interpreter) exclusive() *uint64 {
	if s.fast != nil {
		return &s.fast.st.pre[slotExcl]
	}
	return &s.monitor
}

// Flush forgets the mappings in [start, end), or all of them if end is 0.
func (s *Interpreter) Flush(start, end uint64) {
	clear(s.tlb[:])
	if s.fast != nil {
		s.fast.Flush(start, end)
	}
}

// SetISA enables the implemented features of mask and disables the others,
// and returns those it enabled.
func (s *Interpreter) SetISA(mask uint64) uint64 {
	s.isa = isaConsistent(mask & SupportedISA)
	if s.fast != nil {
		s.fast.isa = s.isa
		s.fast.reset()
	}
	return s.isa
}

func (s *Interpreter) has(feature uint64) bool { return s.isa&feature == feature }

// Offsets in struct kw_cpu.
const (
	cpuIRQ     = 16
	cpuEvKind  = 40
	cpuEvAcc   = 44
	cpuEvAddr  = 48
	cpuEvInsn  = 56
	regsFrame  = regV + 32*16
	cpuEvBytes = 24
)

// Run executes the task whose struct kw_regs is at frame, on the CPU whose
// struct kw_cpu is at cpu, until an event, or until it has retired limit
// instructions (or the budget, if that is less). It keeps the budget and the
// count, fills in the event and returns its kind.
func (s *Interpreter) Run(cpu, frame uint32, limit uint64) int {
	ram := s.mmu.ram
	if m := s.mmu.mirror; m != nil {
		m.Touch(uint64(cpu), 64, true)
		m.Touch(uint64(frame), regsFrame, true)
	}
	c := ram[cpu:][:64]
	s.r = (*registers)(unsafe.Pointer(&ram[frame:][:regsFrame][0]))
	s.SetAddressSpace(le.Uint64(c[cpuPhysBase:]), le.Uint64(c[cpuPGD:]))
	budget := le.Uint64(c[cpuBudget:])
	s.count = le.Uint64(c[cpuICount:])
	irq := le.Uint64(c[cpuIRQ:])
	if irq != 0 && s.mmu.mirror != nil {
		s.mmu.mirror.Touch(irq, 4, false)
	}
	left := min(budget, limit)
	var n uint64
	for {
		s.event, s.addr, s.acc = retired, 0, 0
		if irq != 0 && le.Uint32(ram[irq:]) != 0 {
			s.event = evInterrupt
			break
		}
		if n == left {
			s.event = evBudget
			break
		}
		s.pc = s.r.pc
		if s.pc&3 != 0 {
			s.event, s.addr = evMisaligned, s.pc
			break
		}
		page := s.page(s.pc, accExec)
		if page == nil {
			break
		}
		s.word = le.Uint32(page[s.pc&0xfff:])
		s.next = s.pc + 4
		if !s.execute(s.word) {
			s.event, s.addr = evIllegal, s.pc
		}
		if s.event != retired && s.event != evSyscall {
			break
		}
		s.r.pc = s.next
		s.count++
		n++
		if s.event == evSyscall {
			break
		}
		if s.stop != nil && s.next != s.pc+4 && s.stop(s.next) {
			s.event = evBudget // as at the limit
			break
		}
	}
	le.PutUint64(c[cpuBudget:], budget-n)
	le.PutUint64(c[cpuICount:], s.count)
	ev := c[cpuEvKind:][:cpuEvBytes]
	clear(ev)
	le.PutUint32(ev, uint32(s.event))
	le.PutUint32(c[cpuEvAcc:], s.acc)
	le.PutUint64(c[cpuEvAddr:], s.addr)
	if s.event == evIllegal || s.event == evBreakpoint {
		le.PutUint64(c[cpuEvInsn:], uint64(s.word))
	}
	return s.event
}

// SetAddressSpace selects the page tables at pgd, in the physical memory
// that starts at base.
func (s *Interpreter) SetAddressSpace(base, pgd uint64) {
	if s.mmu.physBase != base || s.mmu.pgd != pgd {
		clear(s.tlb[:])
		s.mmu.physBase, s.mmu.pgd = base, pgd
	}
}

// accessPerms are the bits of a page table entry that an access needs.
var accessPerms = [3]uint64{
	accRead:  pteV | pteU | pteA | pteR,
	accWrite: pteV | pteU | pteA | pteR | pteW | pteD,
	accExec:  pteV | pteU | pteA | pteX,
}

// UserPage returns the page of va for a read, a write or a fetch, or nil if
// the page tables do not allow it. A write makes the translators look at
// the page again before they run code from it.
func (s *Interpreter) UserPage(va uint64, access uint32) []byte {
	need := accessPerms[access]
	vpn := va >> 12
	line := &s.tlb[vpn%uint64(len(s.tlb))]
	if line.vpn != vpn || line.perms&need != need {
		ppn, ok := s.mmu.walk(va, need)
		if !ok {
			return nil
		}
		if line.vpn != vpn || line.ppn != ppn {
			*line = tlbLine{vpn: vpn, ppn: ppn}
		}
		line.perms |= need
	}
	page := s.mmu.pageBytes(line.ppn)
	if access == accWrite {
		if m := s.mmu.mirror; m != nil {
			m.touch(s.mmu.physBase>>12+line.ppn, true)
		}
		if s.fast != nil {
			if pg := s.fast.pages[line.ppn]; pg != nil {
				s.fast.loosen(pg)
			}
		}
		if s.foreign != nil {
			s.foreign(page)
		}
	}
	return page
}

// page is UserPage that records a fault.
func (s *Interpreter) page(va uint64, access uint32) []byte {
	p := s.UserPage(va, access)
	if p == nil {
		s.fault(va, access)
	}
	return p
}

func (s *Interpreter) fault(va uint64, access uint32) {
	s.event, s.addr, s.acc = evFault, va, access
}

// misalign reports that the access at va is not aligned as it has to be.
func (s *Interpreter) misalign(va uint64) {
	s.event, s.addr = evMisaligned, va
}

// span returns the bytes [va, va+n) as one or two pieces of guest memory,
// after it made sure that both pages allow the access; n is at most 4096.
// It returns false, with the fault recorded, if either page does not.
func (s *Interpreter) span(va uint64, n int, access uint32) (first, second []byte, ok bool) {
	p := s.page(va, access)
	if p == nil {
		return nil, nil, false
	}
	first = p[va&0xfff:]
	if len(first) >= n {
		return first[:n], nil, true
	}
	q := s.page(va+uint64(len(first)), access)
	if q == nil {
		return nil, nil, false
	}
	return first, q[:n-len(first)], true
}

// read copies the bytes at va into buf.
func (s *Interpreter) read(va uint64, buf []byte) bool {
	a, b, ok := s.span(va, len(buf), accRead)
	if ok {
		copy(buf[copy(buf, a):], b)
	}
	return ok
}

// write copies buf to va. Nothing is written unless all of it can be.
func (s *Interpreter) write(va uint64, buf []byte) bool {
	a, b, ok := s.span(va, len(buf), accWrite)
	if ok {
		copy(b, buf[copy(a, buf):])
	}
	return ok
}

// load reads an element of size bytes (1 to 8) at va.
func (s *Interpreter) load(va uint64, size int) (uint64, bool) {
	var buf [8]byte
	if !s.read(va, buf[:size]) {
		return 0, false
	}
	return le.Uint64(buf[:]), true
}

// store writes the low size bytes of v at va.
func (s *Interpreter) store(va uint64, size int, v uint64) bool {
	var buf [8]byte
	le.PutUint64(buf[:], v)
	return s.write(va, buf[:size])
}

// misaligned says whether a single-copy atomic access of n bytes at va
// takes an alignment fault: one that is not aligned to its size, and with
// FEAT_LSE2 only one that leaves the 16 aligned bytes it starts in (Linux
// leaves SCTLR_EL1.nAA clear).
func (s *Interpreter) misaligned(va uint64, n int) bool {
	if va&uint64(n-1) == 0 {
		return false
	}
	return !s.has(isaLSE2) || va&15+uint64(n) > 16
}

// General registers. Register 31 is XZR to x and setX, and SP to xsp and
// setXSP.

func (s *Interpreter) x(n uint32) uint64 {
	if n == 31 {
		return 0
	}
	return s.r.x[n]
}

func (s *Interpreter) w(n uint32) uint64 { return uint64(uint32(s.x(n))) }

func (s *Interpreter) setX(n uint32, v uint64) {
	if n != 31 {
		s.r.x[n] = v
	}
}

func (s *Interpreter) setW(n uint32, v uint64) { s.setX(n, uint64(uint32(v))) }

func (s *Interpreter) xsp(n uint32) uint64 {
	if n == 31 {
		return s.r.sp
	}
	return s.r.x[n]
}

func (s *Interpreter) setXSP(n uint32, v uint64) {
	if n == 31 {
		s.r.sp = v
	} else {
		s.r.x[n] = v
	}
}

// reg reads register n with sf choosing X (1) or W (0).
func (s *Interpreter) reg(n, sf uint32) uint64 {
	if sf == 0 {
		return s.w(n)
	}
	return s.x(n)
}

// setReg writes register n as X (sf 1) or as W, which clears the top half.
func (s *Interpreter) setReg(n, sf uint32, v uint64) {
	if sf == 0 {
		v = uint64(uint32(v))
	}
	s.setX(n, v)
}

// NZCV, as kw_regs keeps them in bits 31 to 28.
const (
	flagN = 1 << 31
	flagZ = 1 << 30
	flagC = 1 << 29
	flagV = 1 << 28
)

// holds evaluates condition code cond against NZCV.
func (s *Interpreter) holds(cond uint32) bool {
	f := s.r.flags
	n, z, c, v := f&flagN != 0, f&flagZ != 0, f&flagC != 0, f&flagV != 0
	var r bool
	switch cond >> 1 {
	case 0:
		r = z
	case 1:
		r = c
	case 2:
		r = n
	case 3:
		r = v
	case 4:
		r = c && !z
	case 5:
		r = n == v
	case 6:
		r = n == v && !z
	default:
		return true // AL and NV
	}
	return r != (cond&1 != 0)
}

// bit is b as 0 or 1.
func bit(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}
