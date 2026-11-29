//go:build arm64 || amd64

package a64

import (
	"bytes"
	"encoding/binary"
	"errors"
	"sync"
	"time"
	"unsafe"

	"github.com/adrianliechti/go-unkernel/internal/jitmem"
)

// Offsets in struct kw_cpu and struct kw_regs (kw_emu.h).
const (
	cpuPhysBase = 0
	cpuPGD      = 8
	cpuBudget   = 24
	cpuICount   = 32

	regSP    = 248
	regPC    = 256
	regNZCV  = 264
	regFPCR  = 268
	regFPSR  = 272
	regTPIDR = 280
	regV     = 288
)

// fpcrMask is what of the guest's FPCR reaches the host's: the rounding
// mode, flush to zero, default NaN and the alternative half precision. No
// trap is ever enabled.
const fpcrMask = 0x07c00000

const (
	tlbBits = 18 // 1 GiB of the guest's pages at once
	tlbSize = 1 << tlbBits
	jcBits  = 18
	jcSize  = 1 << jcBits // sets of two
	xSize   = 1 << 14
)

// maxBlock is the most guest instructions in one block.
const maxBlock = 64

// CodeSize is how much host code an engine keeps by default. When it is
// full the engine forgets every block and starts again. A direct branch
// reaches 128 MiB, which is the limit.
const CodeSize = 96 << 20

// Available reports whether this host lets a process map memory that it can
// write code to and run.
var Available = sync.OnceValue(func() bool {
	if !hostOK() {
		return false
	}
	code, err := jitmem.Map(1 << 16)
	if err == nil {
		jitmem.Unmap(code)
	}
	return err == nil
})

// Slots of state.pre. Slot s is 8*(32-s) bytes below state.tlb, where
// translated code has its pointer to the state.
const (
	slotBudget = 31 // instructions left, signed: while code runs, in a register
	slotTPIDR  = 30
	slotInfo   = 13 // which exit was taken
	slotAux    = 21 // the guest pc an exit continues at
	slotHostLR = 20
	slotRegs   = 19 // host address of the task's struct kw_regs
	slotResume = 18 // host address the entry stub jumps to
	slotFPCR   = 17 // the host's FPCR while guest code runs
	slotExcl   = 16 // the exclusive monitor: address and size, or all ones
	slotFlags  = 15 // amd64: the guest's flags as LAHF and SETO leave them
	slotPage   = 14 // the guest address of the page whose code is running
)

func slotOff(slot int) int64 { return -8 * int64(32-slot) }

// A tlbEntry translates the guest page tag for reads and for writes: the
// host address is the guest address plus add. An empty half has tag noPage.
type tlbEntry struct{ rtag, radd, wtag, wadd uint64 }

const noPage = ^uint64(0)

// noTag says whether tag, in the table entry that guest page vpn has, is
// that of no page: noPage, or the zero of an entry that nothing was put in
// yet, which is a page's tag only in the entry of page 0.
func noTag(tag, vpn uint64) bool {
	return tag == noPage || tag == 0 && vpn&(tlbSize-1) != 0
}

// A jcEntry is a set of the jump cache: where the blocks of two guest pcs
// start, the one found last first.
type jcEntry struct{ pc, host, pc2, host2 uint64 }

// state is what translated code reaches through rSt, which points at tlb.
type state struct {
	pre [32]uint64
	tlb [tlbSize]tlbEntry
	jc  [jcSize]jcEntry
}

// jcIndex is the set of the jump cache for a pc: its low bits as they are,
// so that translated code has the set after two instructions.
func jcIndex(pc uint64) uint64 { return pc >> 2 & (jcSize - 1) }

// noPC is what an empty place in set i of the jump cache has for a pc. No
// block starts at an odd address, and neither value is looked for in the
// set that has it.
func noPC(i uint64) uint64 {
	if i == 0 {
		return 5
	}
	return 1
}

// A set that nothing was put in yet is all zero, which is as good as empty
// in every set but the first: address 0 is looked for there, and so the
// first set is made empty when the engine starts.

func emptySet(i uint64) jcEntry { return jcEntry{pc: noPC(i), pc2: noPC(i)} }

// A block is the code of one place in physical memory, whatever address the
// guest has it at: an address space maps a program anywhere, and another one
// the same program somewhere else. Code that needs its own address finds
// the address of its page in slotPage, which everything that enters a block
// from another page sets.
type blockKey uint64

type block struct {
	key   blockKey
	entry uintptr // 0: its first instruction is not translated
	n     int
	steps int    // without an entry: how many instructions in a row are not
	span  uint16 // the bytes of the page, from where it starts, that it was made from
	page  *page
}

// A page is a physical page that blocks were made from, with the contents
// it had then. Its blocks are in the order of where they start.
//
// A page is tight or loose. Nothing writes to a tight page without the
// engine's hearing of it, and its blocks run as they are. A loose page may
// have other contents than its blocks were made from: the guest stored
// into it, and may go on doing so without being stopped, or said that it
// has new code there. Nothing leads to a loose page's blocks but find,
// which compares, drops the blocks that the difference touches and makes
// the page tight again. So a guest that writes code next to code that it
// runs, as one that compiles while it runs does all the time, loses the
// translations of what it changed and of nothing else.
type page struct {
	ppn    uint64
	was    []byte
	blocks []*block
	// The guest pages that its blocks were found at: where the jump cache
	// and xtab may still have them. With many, more than are listed.
	seen []uint64
	many bool

	loose    bool
	writable []uint64 // a loose page: the guest pages with an entry to store through
	links    []uint64 // the exits whose branches go straight to a block of the page
}

// note records that the page's blocks are known at guest page vpn.
func (pg *page) note(vpn uint64) {
	for _, v := range pg.seen {
		if v == vpn {
			return
		}
	}
	if len(pg.seen) == 8 {
		pg.many = true
		return
	}
	pg.seen = append(pg.seen, vpn)
}

// at returns where in blocks the block that starts at offset off is, or
// would be.
func (pg *page) at(off uint64) int {
	i, j := 0, len(pg.blocks)
	for i < j {
		if h := (i + j) / 2; uint64(pg.blocks[h].key)&0xfff < off {
			i = h + 1
		} else {
			j = h
		}
	}
	return i
}

// block returns the block that starts at offset off of the page, or nil.
func (pg *page) block(off uint64) *block {
	if i := pg.at(off); i < len(pg.blocks) && uint64(pg.blocks[i].key)&0xfff == off {
		return pg.blocks[i]
	}
	return nil
}

func (pg *page) insert(b *block) {
	i := pg.at(uint64(b.key) & 0xfff)
	pg.blocks = append(pg.blocks, nil)
	copy(pg.blocks[i+1:], pg.blocks[i:])
	pg.blocks[i] = b
}

// An exitTable holds the exits of every block. It grows by whole chunks, so
// that nothing in it ever moves.
type exitTable struct {
	chunks [][]exitDesc
	n      int
}

const exitChunk = 1 << 12

func (x *exitTable) add(d exitDesc) int {
	if x.n/exitChunk == len(x.chunks) {
		x.chunks = append(x.chunks, make([]exitDesc, exitChunk))
	}
	x.chunks[x.n/exitChunk][x.n%exitChunk] = d
	x.n++
	return x.n - 1
}

func (x *exitTable) at(id uint64) *exitDesc { return &x.chunks[id/exitChunk][id%exitChunk] }

// An xEntry says that guest page vpn is physical page ppn and may be run:
// the mapping was read, and the page's blocks compared with its contents,
// after everything the kernel flushed that covers the page.
type xEntry struct{ vpn, ppn uint64 }

const (
	xGoto   = iota // continue at pc
	xChain         // continue at pc, and make site branch there
	xJump          // continue at the pc in slotAux
	xMiss          // the instruction at pc reached an address not in the table
	xBudget        // the budget does not cover the block at pc
	xStep          // the instruction at pc is the reference's
	xEvent         // the kernel gets event inst, with pc as the guest's
	xICache        // the guest invalidated the instruction cache at the address in slotAux; continue at pc
)

// Events of kw_run (enum kw_event_kind) that the engine reports itself, and
// where struct kw_cpu keeps the last event's details.
const (
	evBudget  = 0
	evSyscall = 1
	evFault   = 2
	cpuEvent  = 40

	accessRead  = 0
	accessWrite = 1

	// A budget of this much or more is a time slice, which may end a few
	// instructions early; a smaller one counts instructions, as a
	// debugger's single step does, and ends exactly.
	sliceBudget = 4096
)

type exitDesc struct {
	kind   uint8
	k      int    // instructions of the block retired before the exit
	refund uint64 // instructions charged and not retired
	pc     uint64 // from the start of the block's page
	inst   uint32
	site   uintptr // xChain: the branch to redirect
	stub   uintptr // xChain: where the branch goes while it leads to no block
	resume uintptr // xMiss: the instruction's code
	after  uintptr // xMiss: the code of what follows it
	steps  int     // xStep: instructions for the reference, if more than one
}

// Stats counts what the engine did.
type Stats struct {
	Blocks, Insts, Words uint64 // translated
	Untranslated         uint64 // blocks whose first instruction is the reference's
	Enters, Events       uint64
	Faults, Slices       uint64 // page faults and ends of a time slice that went to the kernel without the reference
	Misses, Fills        uint64
	Straddles            uint64
	Links                uint64
	Resets, Drops        uint64 // Drops: blocks whose code the guest changed
	Loosened, Changed    uint64 // pages that may have changed, and that had
	Unlinks              uint64
	Steps                map[uint32]uint64 // by instruction class
	Why                  [4]uint64         // returns to the reference: not translated, budget, misaligned, page not filled
	Flushes, FullFlushes uint64
	CodeFlushes          uint64 // flushes of pages that code may have run from
	Finds, Sums          uint64
	// Entries of the jump cache and of the page table that made room for
	// another while they were still good.
	JumpEvictions, PageEvictions uint64
	// With Timed: how long translated code ran, how long Run took
	// besides, and how much of that went into making blocks.
	Code, Host, Translating time.Duration
	// StepWords counts the same by instruction without its first two
	// register fields, if the map is not nil.
	StepWords map[uint32]uint64
	// Registers counts, with StepWords, how often translated code names
	// each general register of the guest.
	Registers [31]uint64
}

// An Engine runs the user code of one guest CPU.
type Engine struct {
	ram        []byte
	ramBase    uintptr
	st         *state
	code       []byte
	codeBase   uintptr
	pos        int
	stubs      int // where the blocks start
	entry      uintptr
	exitCommon uintptr

	pages map[uint64]*page
	exits exitTable
	hostState
	resets uint64

	physBase, pgd uint64
	exclRef       uint64        // page whose exclusives are the reference's, or noPage
	jcUsed        []uint32      // entries of jc that may hold something
	tlbUsed       []uint32      // and of tlb
	xtab          [xSize]xEntry // executable pages of the current mappings
	xUsed         []uint32      // entries of xtab that may hold something
	ran           [1 << 10]uint64
	ranUsed       []uint16 // words of ran that are not zero

	// fault is the page fault that fill found the access of an exit to
	// be, if faulted is set: the kernel gets it as the reference would
	// report it, without the reference's running the instruction.
	faulted     bool
	faultAccess uint32
	faultAddr   uint64

	// KwemuStale says that code changed, or that the guest said so,
	// without the reference's hearing of it: before it next runs an
	// instruction it has to be told to look at its decoded code again.
	KwemuStale bool

	Stats Stats
	Timed bool // measure the durations of Stats, which itself takes time
}

// New makes an engine for a guest whose memory is ram, with room for
// codeSize bytes of host code.
func New(ram []byte, codeSize int) (*Engine, error) {
	if len(ram) == 0 || codeSize < 1<<20 || codeSize > 128<<20 {
		return nil, errors.New("a64: no guest memory, or a code size out of range")
	}
	code, err := jitmem.Map(codeSize)
	if err != nil {
		return nil, err
	}
	e := &Engine{ram: ram, ramBase: uintptr(unsafe.Pointer(&ram[0])), st: new(state), code: code, codeBase: uintptr(unsafe.Pointer(&code[0]))}
	e.Stats.Steps = map[uint32]uint64{}
	e.pgd, e.exclRef = noPage, noPage
	// The tables are large, so that a guest with much memory in use and
	// much code finds what it looks for, and most of them is never
	// touched: memory that is still zero is empty everywhere but in the
	// first entry of each, where zero is the guest's page 0 and the code
	// at address 0.
	e.st.tlb[0] = tlbEntry{rtag: noPage, wtag: noPage}
	e.st.jc[0] = emptySet(0)
	for i := range e.xtab {
		e.xtab[i].vpn = noPage
	}
	e.emitStubs()
	e.reset()
	return e, nil
}

func (e *Engine) Close() { jitmem.Unmap(e.code) }

// reset forgets every block.
func (e *Engine) reset() {
	e.pos = e.stubs
	e.pages = map[uint64]*page{}
	e.exits.n = 0
	e.resets++
	e.Stats.Resets++
	e.forget()
}

// ran is a set of guest pages, by a hash of their number: a page that code
// ran from since the tables were last emptied is in it, so one that is not
// has nothing in xtab or in the jump cache.
func ranBit(vpn uint64) (word, bit uint64) {
	h := (vpn ^ vpn>>16) & (1<<16 - 1)
	return h >> 6, 1 << (h & 63)
}

// forgetCode empties what says where code is: the jump cache and the
// executable pages. Most of the time few entries are in use, and only those
// are written.
func (e *Engine) forgetCode() {
	for _, i := range e.jcUsed {
		e.st.jc[i] = emptySet(uint64(i))
	}
	e.jcUsed = e.jcUsed[:0]
	for _, i := range e.xUsed {
		e.xtab[i].vpn = noPage
	}
	e.xUsed = e.xUsed[:0]
	for _, w := range e.ranUsed {
		e.ran[w] = 0
	}
	e.ranUsed = e.ranUsed[:0]
}

// forget empties every table of the current mappings. Only the entries in
// use are written, so that a large table costs a small address space
// nothing.
func (e *Engine) forget() {
	e.forgetCode()
	for _, i := range e.tlbUsed {
		e.st.tlb[i] = tlbEntry{rtag: noPage, wtag: noPage}
	}
	e.tlbUsed = e.tlbUsed[:0]
}

// SetPGD switches to another address space.
func (e *Engine) SetPGD(pgd uint64) {
	e.Stats.FullFlushes++
	e.pgd = pgd
	e.forget()
}

// Flush drops what is known of the mappings in [start, end), or of all if
// end is 0. Code that ran from a flushed page is looked at again before it
// runs from there again, which is also all that the reference promises: a
// flush of a page is how the kernel says that it changed the code in it.
func (e *Engine) Flush(start, end uint64) {
	e.Stats.Flushes++
	first, last := start>>12, (end-1)>>12
	if end == 0 || end <= start || last-first >= 1<<12 {
		e.Stats.FullFlushes++
		e.forget()
		return
	}
	in := func(vpn uint64) bool { return vpn-first <= last-first }
	if last-first < 16 {
		code := false
		for vpn := first; vpn <= last; vpn++ {
			if t := &e.st.tlb[vpn&(tlbSize-1)]; t.rtag == vpn || t.wtag == vpn {
				*t = tlbEntry{rtag: noPage, wtag: noPage}
			}
			word, bit := ranBit(vpn)
			code = code || e.ran[word]&bit != 0
		}
		if code {
			e.Stats.CodeFlushes++
			for vpn := first; vpn <= last; vpn++ {
				e.unmap(vpn)
			}
		}
		return
	} else {
		for _, i := range e.tlbUsed {
			if t := &e.st.tlb[i]; in(t.rtag) || in(t.wtag) {
				*t = tlbEntry{rtag: noPage, wtag: noPage}
			}
		}
	}
	e.Stats.CodeFlushes++
	for _, i := range e.xUsed {
		if x := &e.xtab[i]; in(x.vpn) {
			x.vpn = noPage
		}
	}
	for _, i := range e.jcUsed {
		j, none := &e.st.jc[i], noPC(uint64(i))
		if j.host2 != 0 && in(j.pc2>>12) {
			j.pc2, j.host2 = none, 0
		}
		if j.host != 0 && in(j.pc>>12) {
			j.pc, j.host, j.pc2, j.host2 = j.pc2, j.host2, none, 0
		}
	}
}

func (e *Engine) u64(addr uint64) uint64 { return binary.LittleEndian.Uint64(e.ram[addr:]) }

const (
	pteV = 1 << iota
	pteR
	pteW
	pteX
	pteU
	pteG
	pteA
	pteD
)

// walk translates a guest address for an access that the page tables allow
// as they are. Whatever it refuses, the reference decides.
func (e *Engine) walk(va uint64, need uint64) (ppn uint64, ok bool) {
	ppn, how := e.walkHow(va, need)
	return ppn, how == walkOK
}

// How a walk ended.
const (
	walkOK    = iota
	walkFault // no page, or one that does not allow the access: a page fault, plainly
	walkOdd   // anything else, which the reference judges
)

// walkHow is walk, and says of an address that it does not translate
// whether that is the page fault that the kernel expects to mend: an entry
// that is not valid, or a page without what the access needs.
func (e *Engine) walkHow(va uint64, need uint64) (ppn uint64, how int) {
	if va>>48 != 0 {
		return 0, walkOdd
	}
	table := e.pgd
	for level := 3; ; level-- {
		at := e.physBase + table + (va>>(12+9*uint(level))&511)*8
		if at+8 > uint64(len(e.ram)) || at < e.physBase {
			return 0, walkOdd
		}
		pte := e.u64(at)
		if pte&pteV == 0 {
			return 0, walkFault
		}
		ppn = pte >> 10 & (1<<44 - 1)
		if level == 0 {
			switch {
			case e.physBase+ppn<<12+1<<12 > uint64(len(e.ram)):
				return 0, walkOdd
			case pte&need != need:
				return 0, walkFault
			}
			return ppn, walkOK
		}
		if pte&(pteR|pteW|pteX) != 0 {
			return 0, walkOdd
		}
		table = ppn << 12
	}
}

// exec translates the page of a guest pc. fresh says that the mapping was
// read now, so that the page's blocks have to be compared with its contents
// before they run.
func (e *Engine) exec(pc uint64) (ppn uint64, fresh, ok bool) {
	vpn := pc >> 12
	i := vpn & (xSize - 1)
	x := &e.xtab[i]
	if x.vpn == vpn {
		return x.ppn, false, true
	}
	if ppn, ok = e.walk(pc, pteV|pteX|pteU|pteA); ok {
		e.xput(vpn, ppn)
	}
	return ppn, true, ok
}

// xput records that guest page vpn is physical page ppn and may be run.
func (e *Engine) xput(vpn, ppn uint64) {
	i := vpn & (xSize - 1)
	x := &e.xtab[i]
	if x.vpn == noPage {
		e.xUsed = append(e.xUsed, uint32(i))
	}
	x.vpn, x.ppn = vpn, ppn
	word, bit := ranBit(vpn)
	if e.ran[word] == 0 {
		e.ranUsed = append(e.ranUsed, uint16(word))
	}
	e.ran[word] |= bit
}

func (e *Engine) pageBytes(ppn uint64) []byte {
	return e.ram[e.physBase+ppn<<12:][:1<<12]
}

// notePage starts to track a physical page as code. Guest stores must not
// reach it unseen, so no write entry may stay.
func (e *Engine) notePage(ppn uint64) *page {
	pg := &page{ppn: ppn, was: bytes.Clone(e.pageBytes(ppn))}
	e.pages[ppn] = pg
	host := uint64(e.ramBase) + e.physBase + ppn<<12
	for _, i := range e.tlbUsed {
		if t := &e.st.tlb[i]; t.wtag != noPage && t.wadd != 0 && t.wtag<<12+t.wadd == host {
			t.wtag = noPage
		}
	}
	return pg
}

// unseen takes the page out of what says where code is, at every guest
// page that it was found at.
func (e *Engine) unseen(pg *page) {
	if pg.many {
		e.forgetCode()
	} else {
		for _, vpn := range pg.seen {
			e.unmap(vpn)
		}
	}
	pg.seen, pg.many = pg.seen[:0], false
}

// unlink makes the branches that go straight to a block of the page go to
// the engine again.
func (e *Engine) unlink(pg *page) {
	for _, id := range pg.links {
		d := e.exits.at(id)
		e.patch(d.site, d.stub)
		e.Stats.Unlinks++
	}
	pg.links = pg.links[:0]
}

// loosen is for a page whose contents may change, or may have changed,
// without the engine's seeing how: nothing leads to its blocks any more but
// find.
func (e *Engine) loosen(pg *page) {
	if pg.loose {
		return
	}
	pg.loose = true
	e.Stats.Loosened++
	e.unlink(pg)
	e.unseen(pg)
}

// tighten ends what loosen began: the guest stores into the page through
// the engine again.
func (e *Engine) tighten(pg *page) {
	for _, vpn := range pg.writable {
		if t := &e.st.tlb[vpn&(tlbSize-1)]; t.wtag == vpn {
			t.wtag = noPage
		}
	}
	pg.writable, pg.loose = pg.writable[:0], false
}

// revalidate is for a page that has other contents, now, than its blocks
// were made from: the blocks that the difference touches go and the others
// stay.
func (e *Engine) revalidate(pg *page, now []byte) {
	e.Stats.Changed++
	e.unlink(pg)
	e.unseen(pg)
	kept := pg.blocks[:0]
	for _, b := range pg.blocks {
		from := uint64(b.key) & 0xfff
		to := min(from+uint64(b.span), 1<<12)
		if bytes.Equal(now[from:to], pg.was[from:to]) {
			kept = append(kept, b)
		} else {
			e.Stats.Drops++
		}
	}
	clear(pg.blocks[len(kept):])
	pg.blocks = kept
	copy(pg.was, now)
	e.KwemuStale = true
}

// icache is IC IVAU of va: the guest says that there is new code at va,
// which need not have got there by a store that came by here. The kernel
// may have written it, and counts on the guest to say so.
func (e *Engine) icache(va uint64) {
	e.KwemuStale = true
	if ppn, ok := e.walk(va, pteV|pteU); ok {
		if pg := e.pages[ppn]; pg != nil {
			e.loosen(pg)
		}
	}
}

// extent sets the part of its page that block b was made from: its n
// translated instructions and the ahead after them that it leaves to the
// reference by name, which are worth another look when they change.
func (e *Engine) extent(b *block, n, ahead int) {
	b.span = uint16(min(4*uint64(n+ahead), 1<<12-uint64(b.key)&0xfff))
}

// unmap takes guest page vpn out of what says where code is, so that code
// which goes there next is looked at first.
func (e *Engine) unmap(vpn uint64) {
	if x := &e.xtab[vpn&(xSize-1)]; x.vpn == vpn {
		x.vpn = noPage
	}
	// Each of the page's thousand places for an instruction has one set
	// of the jump cache.
	for pc := vpn << 12; pc < (vpn+1)<<12; pc += 4 {
		i := jcIndex(pc)
		j, none := &e.st.jc[i], noPC(i)
		if j.pc2 == pc {
			j.pc2, j.host2 = none, 0
		}
		if j.pc == pc {
			j.pc, j.host, j.pc2, j.host2 = j.pc2, j.host2, none, 0
		}
	}
}

// find returns the block that starts at pc, or nil if the reference has to
// say what happens there.
func (e *Engine) find(pc uint64) *block {
	e.Stats.Finds++
	if pc&3 != 0 {
		return nil
	}
	ppn, fresh, ok := e.exec(pc)
	if !ok {
		return nil
	}
	pg := e.pages[ppn]
	if pg != nil && fresh {
		e.Stats.Sums++
		// The kernel may have given the page other contents since, or
		// the guest, if the page is loose.
		if now := e.pageBytes(ppn); !bytes.Equal(now, pg.was) {
			e.revalidate(pg, now)
			e.xput(pc>>12, ppn) // read a moment ago
		}
		if pg.loose {
			e.tighten(pg)
		}
		// Code gets to the page's other blocks next: they are good
		// too, and it need not come here for each. They take no place
		// that another block has.
		for _, b := range pg.blocks {
			at := pc&^0xfff | uint64(b.key)&0xfff
			if j := &e.st.jc[jcIndex(at)]; b.entry != 0 && j.host2 == 0 {
				e.jump(at, b.entry)
			}
		}
	}
	var b *block
	if pg != nil {
		b = pg.block(pc & 0xfff)
	}
	if b == nil {
		var began time.Time
		if e.Timed {
			began = time.Now()
		}
		b = e.translate(pc, ppn, pg)
		if e.Timed {
			e.Stats.Translating += time.Since(began)
		}
	}
	b.page.note(pc >> 12)
	return b
}

// address computes the address that a load or store at pc reaches.
func (e *Engine) address(regs []byte, m memOp, pc uint64) uint64 {
	if m.kind == mLiteral {
		return pc + uint64(m.lit)
	}
	base := e.reg(regs, m.base)
	if m.zva {
		return base &^ 63
	}
	if !m.regoff {
		return base + uint64(m.disp)
	}
	var index uint64
	if m.rm != 31 {
		index = e.reg(regs, m.rm)
	}
	switch m.option {
	case 2:
		index = uint64(uint32(index))
	case 6:
		index = uint64(int64(int32(index)))
	}
	return base + index<<m.shift
}

// fill makes the table hold the page that the access of d missed and
// returns where translated code goes on, or 0 if the access is the
// reference's to make.
func (e *Engine) fill(regs []byte, d *exitDesc) uintptr {
	m, _ := access(d.inst)
	va := e.address(regs, m, e.pcOf(d))
	if va>>12 == (va+uint64(m.total)-1)>>12 {
		if e.fillPage(m, va, d.inst) {
			return d.resume
		}
		return 0
	}
	// No entry covers two pages: the access is made here.
	if d.after != 0 && e.straddle(regs, m, d.inst, va) {
		e.Stats.Straddles++
		return d.after
	}
	return 0
}

func (e *Engine) fillPage(m memOp, va uint64, inst uint32) bool {
	vpn := va >> 12
	t := &e.st.tlb[vpn&(tlbSize-1)]
	if noTag(t.rtag, vpn) && noTag(t.wtag, vpn) {
		e.tlbUsed = append(e.tlbUsed, uint32(vpn&(tlbSize-1)))
	}
	need := uint64(pteV | pteR | pteU | pteA)
	if !m.store {
		if e.exclRef == vpn {
			// The reference has to see the load exclusive that the
			// guest runs next (below); it sets its monitor, and
			// this sets the one that translated code looks at.
			if m.excl {
				e.st.pre[slotExcl] = exclKey(va, m.total)
			}
			return false
		}
		ppn, how := e.walkHow(va, need)
		switch {
		case how == walkOK:
			if !noTag(t.rtag, vpn) && t.rtag != vpn {
				e.Stats.PageEvictions++
			}
			t.rtag, t.radd = vpn, uint64(e.ramBase)+e.physBase+ppn<<12-vpn<<12
		case how == walkFault && !dcClean(inst):
			// Whether cleaning a cache faults is the reference's to
			// say; a load from no page does.
			e.faulted, e.faultAccess, e.faultAddr = true, accessRead, va
		}
		return how == walkOK
	}
	ppn, how := e.walkHow(va, need|pteW|pteD)
	if how == walkFault {
		// A store to a page that is not there, not writable or not
		// written to yet: the kernel mends that. A store exclusive gets
		// here only with the monitor, so it is a store like any other.
		e.faulted, e.faultAccess, e.faultAddr = true, accessWrite, va
		return false
	}
	if how != walkOK {
		if !m.excl || e.exclRef == vpn {
			return false
		}
		// A store exclusive whose monitor holds needs the kernel to
		// make the page writable. Only the reference can ask for
		// that, and its monitor is not set, because the load ran
		// here. So the store fails, and the load that the guest tries
		// next is the reference's.
		e.exclRef = vpn
		e.st.pre[slotExcl] = noPage
		if t.rtag == vpn {
			t.rtag = noPage
		}
		return true
	}
	if pg := e.pages[ppn]; pg != nil {
		// A store into a page with code: from here on the guest
		// stores into it as it likes, and what it did is looked at
		// when code next runs from the page. The reference makes
		// this first store, so that it sees it too; its own code
		// never has an exclusive or atomic one's place in a sequence.
		tight := !pg.loose
		e.loosen(pg)
		if tight && !m.excl && inst&0x3f200c00 != 0x38200000 && inst&0x3f000000 != 0x08000000 {
			return false
		}
		if tight {
			e.KwemuStale = true // the store that the reference does not make
		}
		known := false
		for _, v := range pg.writable {
			known = known || v == vpn
		}
		if !known {
			pg.writable = append(pg.writable, vpn)
		}
	}
	if !noTag(t.wtag, vpn) && t.wtag != vpn {
		e.Stats.PageEvictions++
	}
	t.wtag, t.wadd = vpn, uint64(e.ramBase)+e.physBase+ppn<<12-vpn<<12
	return true
}

// exclKey is what the monitor holds for size bytes at va.
func exclKey(va uint64, size uint8) uint64 {
	switch size {
	case 2:
		return va | 1<<60
	case 4:
		return va | 1<<61
	case 8:
		return va | 3<<60
	}
	return va
}

// Run executes guest code from regs until an instruction is the reference's
// to run, and returns how many it should run before Run is called again. It
// keeps struct kw_cpu's budget and count. fresh says that the kernel ran
// since the last call. If the guest made a system call instead, event is
// that event of kw_run, already in struct kw_cpu; otherwise it is negative.
func (e *Engine) Run(cpu, regsAt uint32, fresh bool) (steps uint64, event int) {
	st := e.st
	regs := e.ram[regsAt:][:regV+32*16]
	e.physBase = e.u64(uint64(cpu) + cpuPhysBase)
	if pgd := e.u64(uint64(cpu) + cpuPGD); pgd != e.pgd {
		e.SetPGD(pgd)
	}
	budget := e.u64(uint64(cpu) + cpuBudget)
	st.pre[slotBudget] = budget
	e.syncIn(regs)
	if fresh {
		// Every return from the kernel clears the monitor.
		st.pre[slotExcl], e.exclRef = noPage, noPage
	}
	st.pre[slotRegs] = uint64(e.ramBase) + uint64(regsAt)
	pc := binary.LittleEndian.Uint64(regs[regPC:])
	rst := uintptr(unsafe.Pointer(&st.tlb[0]))
	steps, event = 1, -1
	var began time.Time
	var inside time.Duration
	if e.Timed {
		began = time.Now()
		defer func() {
			e.Stats.Code += inside
			e.Stats.Host += time.Since(began) - inside
		}()
	}

run:
	for {
		var entry uintptr
		i := jcIndex(pc)
		switch j := &st.jc[i]; pc {
		case j.pc:
			entry = uintptr(j.host)
		case j.pc2:
			entry = uintptr(j.host2)
		default:
			b := e.find(pc)
			if b == nil || b.entry == 0 {
				e.Stats.Why[0]++
				if b != nil && b.steps > 1 {
					steps = uint64(b.steps)
				}
				break run
			}
			e.jump(pc, b.entry)
			entry = b.entry
		}
		st.pre[slotPage] = pc &^ 0xfff
		for {
			st.pre[slotResume] = uint64(entry)
			e.Stats.Enters++
			if e.Timed {
				t := time.Now()
				enter(e.entry, rst)
				inside += time.Since(t)
			} else {
				enter(e.entry, rst)
			}
			d := e.exits.at(st.pre[slotInfo])
			if d.kind != xMiss {
				switch pc = e.pcOf(d); d.kind {
				case xJump:
					pc = st.pre[slotAux]
				case xChain:
					e.link(st.pre[slotInfo])
				case xICache:
					e.icache(st.pre[slotAux])
				case xBudget:
					if budget >= sliceBudget {
						// The slice ends here, a block short: the
						// kernel looks at its timers and interrupts,
						// and the block runs with the next one.
						e.Stats.Slices++
						event = evBudget
						break run
					}
					e.Stats.Why[1]++
					steps = st.pre[slotBudget]
					break run
				case xStep:
					e.Stats.Why[2]++
					st.pre[slotBudget] += d.refund
					if d.steps > 1 {
						steps = uint64(d.steps)
					}
					break run
				case xEvent:
					event = int(d.inst)
					break run
				}
				break
			}
			e.Stats.Misses++
			e.faulted = false
			if entry = e.fill(regs, d); entry == 0 {
				st.pre[slotBudget] += d.refund
				pc = e.pcOf(d)
				if e.faulted {
					e.Stats.Faults++
					event = evFault
				} else {
					e.Stats.Why[3]++
				}
				break run
			}
			e.Stats.Fills++
		}
	}

	e.syncOut(regs)
	binary.LittleEndian.PutUint64(regs[regPC:], pc)
	left := st.pre[slotBudget]
	spent := budget - left
	if event == evBudget {
		left = 0 // what the kernel finds after this event
	}
	binary.LittleEndian.PutUint64(e.ram[uint64(cpu)+cpuBudget:], left)
	binary.LittleEndian.PutUint64(e.ram[uint64(cpu)+cpuICount:], e.u64(uint64(cpu)+cpuICount)+spent)
	if event >= 0 {
		// As the reference fills struct kw_event: the kind, and for a
		// page fault how the page was reached for and an address in it.
		ev := e.ram[uint64(cpu)+cpuEvent:][:24]
		clear(ev)
		binary.LittleEndian.PutUint32(ev, uint32(event))
		switch event {
		case evFault:
			binary.LittleEndian.PutUint32(ev[4:], e.faultAccess)
			binary.LittleEndian.PutUint64(ev[8:], e.faultAddr)
		case evSyscall:
			e.Stats.Events++
		}
		return 0, event
	}
	// Of several instructions only the first can be a store: translate.
	e.noteStep(pc, regs)
	return steps, -1
}

// jump puts the block at pc, whose code is at entry, first in its set of the
// jump cache.
func (e *Engine) jump(pc uint64, entry uintptr) {
	i := jcIndex(pc)
	j := &e.st.jc[i]
	switch {
	case j.pc == pc:
		j.host = uint64(entry)
		return
	case j.pc2 == pc:
		j.pc2, j.host2 = j.pc, j.host
	case j.host == 0 && j.host2 == 0:
		e.jcUsed = append(e.jcUsed, uint32(i))
		j.pc2, j.host2 = j.pc, j.host
	default:
		if j.host2 != 0 {
			e.Stats.JumpEvictions++
		}
		j.pc2, j.host2 = j.pc, j.host
	}
	j.pc, j.host = pc, uint64(entry)
}

// pcOf is the guest pc of exit d, which the code that is running took.
func (e *Engine) pcOf(d *exitDesc) uint64 { return e.st.pre[slotPage] + d.pc }

// link makes the branch of exit id go straight to the block at its target,
// which is in the page of the branch.
func (e *Engine) link(id uint64) {
	d := e.exits.at(id)
	site, pc, resets := d.site, e.pcOf(d), e.resets
	b := e.find(pc)
	if b == nil || b.entry == 0 || resets != e.resets {
		return
	}
	e.patch(site, b.entry)
	b.page.links = append(b.page.links, id)
	e.Stats.Links++
}

// noteStep prepares for the reference running the instruction at pc.
func (e *Engine) noteStep(pc uint64, regs []byte) {
	if pc&3 != 0 {
		return
	}
	// Not exec: nothing here compares the page's blocks with its contents.
	ppn, ok := e.walk(pc, pteV|pteX|pteU|pteA)
	if !ok {
		return
	}
	inst := binary.LittleEndian.Uint32(e.pageBytes(ppn)[pc&0xfff:])
	if pg := e.pages[ppn]; pg != nil && pg.loose {
		// The guest stores into this page as it likes, and the
		// reference, which runs code from it now, saw none of it.
		e.KwemuStale = true
	}
	e.Stats.Steps[stepClass(inst)]++
	if e.Stats.StepWords != nil && len(e.Stats.StepWords) < 1<<16 {
		e.Stats.StepWords[inst&^0x3ff]++
	}
	// Its stores are not seen here, so a page it may write to is loose
	// from now on. Only the load and store group and DC ZVA write memory.
	var va, size uint64
	switch {
	case inst&0xffffffe0 == 0xd50b7520: // ic ivau: the guest changed code there
		va, size = e.reg(regs, uint8(inst&31)), 1
	case inst>>25&5 == 4 || inst&0xffffffe0 == 0xd50b7420:
		if m, ok := access(inst); ok {
			if !m.store {
				return
			}
			va, size = e.address(regs, m, pc), uint64(m.total)
		} else {
			// Exclusive pairs and AdvSIMD structures reach at most
			// 64 bytes from their base register.
			va, size = e.reg(regs, uint8(inst>>5&31)), 64
		}
	default:
		return
	}
	for _, a := range [...]uint64{va, va + size - 1} {
		if ppn, ok := e.walk(a, pteV|pteU); ok {
			if pg := e.pages[ppn]; pg != nil {
				e.loosen(pg)
			}
		}
	}
}

// stepClass names the kind of an instruction left to the reference.
func stepClass(inst uint32) uint32 {
	switch inst >> 25 & 0xf {
	case 10, 11:
		return inst & 0xffe00000 // branches, exceptions, system
	case 4, 6, 12, 14:
		return inst & 0x3f200c00 // loads and stores
	}
	return inst & 0x7f200000
}

// countRegisters adds the general registers that inst names to the count.
func (e *Engine) countRegisters(inst uint32) {
	count := func(g uint32) {
		if g &= 31; g != 31 {
			e.Stats.Registers[g]++
		}
	}
	switch inst >> 25 & 0xf {
	case 10, 11:
		switch {
		case inst&0x7e000000 == 0x34000000, inst&0x7e000000 == 0x36000000: // cbz, tbz
			count(inst)
		case inst&0xfe1ffc1f == 0xd61f0000: // br, blr, ret
			count(inst >> 5)
		}
	case 4, 6, 12, 14:
		if m, ok := access(inst); ok {
			count(uint32(m.base))
			if !m.vec && !m.structs {
				count(uint32(m.rt))
				if m.kind == mPair {
					count(uint32(m.rt2))
				}
			}
			if m.regoff {
				count(uint32(m.rm))
			}
		}
	default:
		if uses, ok := regOnly(inst); ok {
			for _, u := range uses {
				count(inst >> u.pos)
			}
		}
	}
}
