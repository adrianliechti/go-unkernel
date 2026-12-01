// SPDX-License-Identifier: GPL-2.0-or-later
// AArch64 semantics adapted from unkernel, Copyright (C) 2026 Pooya Parsa.
//go:build amd64 || arm64

package a64

import (
	"encoding/binary"
	"math/bits"
	"unsafe"
)

// registers is the little-endian register frame in arch/wasm's pt_regs.
type registers struct {
	x                         [31]uint64
	sp, pc                    uint64
	flags, fpcr, fpsr, pstate uint32
	tpidr                     uint64
	v                         [32][16]byte
}

var le = binary.LittleEndian

const (
	retired      = -1
	evIllegal    = 3
	evBreakpoint = 4
	evMisaligned = 5
	evInterrupt  = 6
)

type mapping struct{ vpn, ppn, need uint64 }

// Interpreter executes one guest instruction at a time. It shares page-table
// semantics with the translators, and always fetches instruction words from RAM.
type Interpreter struct {
	mmu               pageTables
	fast              *Engine
	tlb               [256]mapping
	isa               uint64
	exclusive         uint64
	r                 *registers
	word              uint32
	next, count, addr uint64
	access            uint32
	stop              int
	decoded           [4096]vectorOp
	// foreign is told of every store that goes through UserPage, and
	// reports whether another translator has code from the page.
	foreign func(page []byte) bool
}

// SupportedISA contains the eight optional extensions in CPU ABI 4 and
// those of ARMv8.1 to ARMv8.6 (interpreter_v86.go).
const SupportedISA uint64 = 0xff | isaV86 | isaV86FP

func NewInterpreter(ram []byte, fast *Engine) *Interpreter {
	return &Interpreter{mmu: pageTables{ram: ram}, fast: fast, isa: SupportedISA, exclusive: noPage}
}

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

func (s *Interpreter) ClearReservation() {
	s.exclusive = noPage
	if s.fast != nil {
		s.fast.st.pre[slotExcl] = noPage
	}
}

func (s *Interpreter) Flush(start, end uint64) {
	clear(s.tlb[:])
	if s.fast != nil {
		s.fast.Flush(start, end)
	}
}

func (s *Interpreter) SetISA(mask uint64) uint64 {
	s.isa = mask & SupportedISA
	if s.isa&8 == 0 {
		s.isa &^= 64
	}
	s.isa = v86Needs(s.isa)
	if s.fast != nil {
		s.fast.isa = s.isa
		s.fast.reset()
	}
	return s.isa
}

// Run can be limited to the untranslated part of a block. On return it
// accounts for exactly the instructions retired and fills the kernel event.
func (s *Interpreter) Run(cpu, frame uint32, limit uint64) int {
	ram := s.mmu.ram
	c := ram[uint64(cpu):][:64]
	regs := ram[uint64(frame):][:800]
	s.r = (*registers)(unsafe.Pointer(&regs[0]))
	s.SetAddressSpace(le.Uint64(c), le.Uint64(c[8:]))
	start := le.Uint64(c[24:])
	s.count = le.Uint64(c[32:])
	left := min(start, limit)
	irq := le.Uint64(c[16:])
	var n uint64
	s.stop, s.addr, s.access = evBudget, 0, 0
	for {
		if irq != 0 && le.Uint32(ram[irq:]) != 0 {
			s.stop = evInterrupt
			break
		}
		if n == left {
			s.stop = evBudget
			break
		}
		pc := s.r.pc
		if pc&3 != 0 {
			s.stop, s.addr = evMisaligned, pc
			break
		}
		s.stop = retired
		page := s.page(pc, 2)
		if page == nil {
			break
		}
		s.word = le.Uint32(page[pc&4095:])
		s.next = pc + 4
		if !s.step(s.word) {
			s.stop, s.addr = evIllegal, pc
		}
		if s.stop != retired && s.stop != evSyscall {
			break
		}
		s.r.pc = s.next
		s.count++
		n++
		if s.stop == evSyscall {
			break
		}
	}
	le.PutUint64(c[24:], start-n)
	le.PutUint64(c[32:], s.count)
	clear(c[40:64])
	le.PutUint32(c[40:], uint32(s.stop))
	le.PutUint32(c[44:], s.access)
	le.PutUint64(c[48:], s.addr)
	if s.stop == evIllegal || s.stop == evBreakpoint {
		le.PutUint64(c[56:], uint64(s.word))
	}
	return s.stop
}

// SetAddressSpace selects the Linux user page tables shared by both guest ISAs.
func (s *Interpreter) SetAddressSpace(base, pgd uint64) {
	if s.mmu.physBase != base || s.mmu.pgd != pgd {
		clear(s.tlb[:])
		s.mmu.physBase, s.mmu.pgd = base, pgd
	}
}

// UserPage resolves one user read (0), write (1) or fetch (2). Writes
// also invalidate ARM translations of the same physical page.
func (s *Interpreter) UserPage(va uint64, access uint32) []byte {
	need := uint64(pteV|pteU|pteA) | [...]uint64{pteR, pteR | pteW | pteD, pteX}[access]
	vpn := va >> 12
	m := &s.tlb[vpn%uint64(len(s.tlb))]
	if m.vpn != vpn || m.need&need != need {
		ppn, ok := s.mmu.walk(va, need)
		if !ok {
			return nil
		}
		*m = mapping{vpn, ppn, need}
	}
	if access == 1 && s.fast != nil {
		if pg := s.fast.pages[m.ppn]; pg != nil {
			s.fast.loosen(pg)
		}
	}
	page := s.mmu.pageBytes(m.ppn)
	if access == 1 && s.foreign != nil {
		s.foreign(page)
	}
	return page
}

func (s *Interpreter) page(va uint64, access uint32) []byte {
	p := s.UserPage(va, access)
	if p == nil {
		s.stop, s.addr, s.access = evFault, va, access
	}
	return p
}

// transfer preflights both pages before changing either one.
func (s *Interpreter) transfer(va uint64, buf []byte, store bool) bool {
	access := uint32(0)
	if store {
		access = 1
	}
	p := s.page(va, access)
	if p == nil {
		return false
	}
	first := p[va&4095:]
	n := min(len(buf), len(first))
	var second []byte
	if n < len(buf) {
		second = s.page(va+uint64(n), access)
		if second == nil {
			return false
		}
	}
	if store {
		copy(first, buf[:n])
		copy(second, buf[n:])
	} else {
		copy(buf[:n], first)
		copy(buf[n:], second)
	}
	return true
}

func (s *Interpreter) x(i uint32) uint64 {
	if i == 31 {
		return 0
	}
	return s.r.x[i]
}
func (s *Interpreter) base(i uint32) uint64 {
	if i == 31 {
		return s.r.sp
	}
	return s.r.x[i]
}
func (s *Interpreter) put(i uint32, v uint64) {
	if i != 31 {
		s.r.x[i] = v
	}
}
func (s *Interpreter) putBase(i uint32, v uint64) {
	if i == 31 {
		s.r.sp = v
	} else {
		s.r.x[i] = v
	}
}
func mask(w uint32) uint64                { return uint64(1)<<w - 1 }
func signed(v uint64, w uint32) int64     { return int64(v<<(64-w)) >> (64 - w) }
func rotate(v uint64, n, w uint32) uint64 { n &= w - 1; return (v>>n | v<<(w-n)) & mask(w) }
func signOffset(v uint32, w uint) uint64  { return uint64(sext(v, w)) }
func (s *Interpreter) cond(c uint32) bool {
	f := s.r.flags
	n, z, carry, v := f>>31 != 0, f>>30&1 != 0, f>>29&1 != 0, f>>28&1 != 0
	ok := [...]bool{z, carry, n, v, carry && !z, n == v, !z && n == v, true}[c>>1]
	return ok != (c&1 != 0 && c != 15)
}

func (s *Interpreter) step(i uint32) bool {
	switch i >> 25 & 15 {
	case 8, 9:
		return s.immediate(i)
	case 5, 13:
		return s.integer(i)
	case 10, 11:
		return s.branch(i)
	case 4, 6, 12, 14:
		return s.memory(i)
	case 7, 15:
		return s.vector(i)
	}
	return false
}

func (s *Interpreter) branch(i uint32) bool {
	pc := s.r.pc
	rt := i & 31
	switch {
	case i&0x7c000000 == 0x14000000:
		if i>>31 != 0 {
			s.r.x[30] = pc + 4
		}
		s.next = pc + (signOffset(i&0x3ffffff, 26) << 2)
	case i&0x7e000000 == 0x34000000:
		val := s.x(rt)
		if i>>31 == 0 {
			val = uint64(uint32(val))
		}
		if (val != 0) == (i>>24&1 != 0) {
			s.next = pc + (signOffset(i>>5&0x7ffff, 19) << 2)
		}
	case i&0x7e000000 == 0x36000000:
		b := i>>26&32 | i>>19&31
		if s.x(rt)>>b&1 == uint64(i>>24&1) {
			s.next = pc + (signOffset(i>>5&0x3fff, 14) << 2)
		}
	case i&0xff000010 == 0x54000000:
		if s.cond(i & 15) {
			s.next = pc + (signOffset(i>>5&0x7ffff, 19) << 2)
		}
	case i&0xfffffc1f == 0xd61f0000 || i&0xfffffc1f == 0xd63f0000 || i&0xfffffc1f == 0xd65f0000:
		s.next = s.x(i >> 5 & 31)
		if i>>21&3 == 1 {
			s.r.x[30] = pc + 4
		}
	case i&0xffe0001f == 0xd4000001:
		s.stop = evSyscall
	case i&0xffe0001f == 0xd4200000:
		s.stop, s.addr = evBreakpoint, pc
	case i&0xffc00000 == 0xd5000000:
		return s.system(i)
	case i&0xfe1f0800 == 0xd61f0800: // the branches of pointer authentication
		return s.pacBranch(i)
	default:
		return false
	}
	return true
}

func (s *Interpreter) system(i uint32) bool {
	rt := i & 31
	val := s.x(rt)
	if ok, done := s.systemV86(i); done {
		return ok
	}
	switch {
	case i&0xfffff01f == 0xd503201f:
		return true // hints
	case i&0xfffff01f == 0xd503301f:
		switch i >> 5 & 7 {
		case 2:
			s.ClearReservation()
		case 4, 5, 6:
		default:
			return false
		}
		return true
	case i&0xfffff0e0 == 0xd50b7020:
		switch i >> 8 & 15 {
		case 4:
			var zeros [64]byte
			s.transfer(val&^63, zeros[:], true)
		case 5:
			if s.fast != nil {
				s.fast.icache(val)
			}
		case 10, 11, 14:
			s.page(val, 0)
		default:
			return false
		}
		return true
	}
	read := i>>21&1 != 0
	switch reg := i & 0xffdfffe0; reg {
	case 0xd51bd040:
		if read {
			val = s.r.tpidr
		} else {
			s.r.tpidr = val
		}
	case 0xd51b4200:
		if read {
			val = uint64(s.r.flags)
		} else {
			s.r.flags = uint32(val) & 0xf0000000
		}
	case 0xd51b4400:
		if read {
			val = uint64(s.r.fpcr)
		} else {
			s.r.fpcr = uint32(val) & fpcrMask
			if s.isa&isaFP16 == 0 {
				s.r.fpcr &^= fpcrFZ16
			}
			if s.isa&isaAFP == 0 {
				s.r.fpcr &^= fpcrFIZ | fpcrAH | fpcrNEP
			}
		}
	case 0xd51b4420:
		if read {
			val = uint64(s.r.fpsr)
		} else {
			s.r.fpsr = uint32(val) & 0x0800009f
		}
	default:
		if !read {
			return false
		}
		switch reg {
		case 0xd51bd060, 0xd51800c0:
			val = 0
		case 0xd51b00e0:
			val = 4
		case 0xd51b0020:
			val = 0x8444c004
		case 0xd51be000:
			val = 1_000_000_000
		case 0xd51be040:
			val = s.count
		case 0xd5180000:
			val = 0xf0000
		case 0xd51800a0:
			val = 0x80000000
		case 0xd5180400, 0xd5180600, 0xd5180620, 0xd5180720, 0xd5180740:
			val = s.idRegister(reg)
		case 0xd5180500:
			val = 6
		case 0xd5180700:
			val = 0x111ff000000
		default:
			if reg < 0xd5180200 || reg >= 0xd5180800 {
				return false
			}
			val = 0
		}
	}
	if read {
		s.put(rt, val)
	}
	return true
}

func bool64(v bool) uint64 {
	if v {
		return 1
	}
	return 0
}
func (s *Interpreter) add(a, b, carry uint64, w uint32, flags bool) uint64 {
	shift := 64 - w
	x := a << shift
	y := b << shift
	v, c := bits.Add64(x, y, 0)
	if carry != 0 {
		var c2 uint64
		v, c2 = bits.Add64(v, uint64(1)<<shift, 0)
		c |= c2
	}
	if flags {
		s.r.flags = uint32(v>>63)<<31 | uint32(bool64(v == 0))<<30 | uint32(c)<<29 | uint32((^(x^y)&(x^v))>>63)<<28
	}
	return v >> shift
}
