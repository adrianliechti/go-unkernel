package x64

import (
	"bytes"
	"fmt"
	"math/bits"
	"os"
	"slices"
	"strconv"
	"time"
	"unsafe"

	"github.com/adrianliechti/roomette/internal/jitmem"
	x "golang.org/x/arch/x86/x86asm"
	"golang.org/x/sys/cpu"
)

// The engine translates the guest's x86-64 user code to the host's, which is
// x86-64 too: most instructions run as the guest wrote them, with the
// registers that the host has for the guest's and with every address looked
// up in a table of the guest's pages first. What it does not translate, the
// interpreter runs one instruction at a time.
//
// It is built like the engine for AArch64 guests (internal/a64): blocks of
// one physical page each, found again wherever a process maps the page; a
// table of the pages that loads and stores reach; a cache of where blocks
// start; and pages that are compared with what their blocks were made from
// when something may have written to them.

const (
	tlbBits = 18 // 1 GiB of the guest's pages at once
	tlbSize = 1 << tlbBits
	jcBits  = 20
	jcSize  = 1 << jcBits
	xSize   = 1 << 12

	// maxBlock is the most guest instructions in one block.
	maxBlock = 64

	// codeSize is how much host code the engine keeps. When it is full the
	// engine forgets every block and starts again. Only what is used of it
	// takes memory.
	codeSize = 256 << 20
)

// Slots of state.slot, which translated code reaches through hSt.
const (
	slotBudget = iota // instructions left, signed
	slotIRQ           // host address of the pending-interrupt word (or of a zero)
	slotPage          // the guest address of the page whose code is running
	slotInfo          // which exit was taken
	slotRegs          // host address of the task's register frame
	slotResume        // host address the entry stub jumps to
	slotFlags         // the guest's flags as LAHF and SETO leave them
	slotHostMX        // the host's MXCSR while guest code runs
	slotMX            // the guest's
	slotFS
	slotGS
	slotA    // hA as an exit left it: a guest pc, or what remains of an address
	slotB    // hB
	slotAux  // the target of a call while its return address is pushed
	slotZero // stays zero
	slotHome // the guest registers that have no host register, in order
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

// A tlbEntry translates one guest page: an address in it, xored with the tag
// for reads or for writes, is what is left of it in the page, and host is
// where the page starts. A tag is the page's address; an empty one is the
// address of a page that has another entry.
type tlbEntry struct{ rtag, wtag, host, _ uint64 }

func emptyTag(i uint64) uint64 {
	if i == 0 {
		return 1 << 12
	}
	return 0
}

// A jcEntry says where the block of one guest pc starts: neg is the pc
// negated, so that code finds a match by adding and reads no flag for it.
type jcEntry struct{ neg, host uint64 }

// jcIndex is the place in the jump cache of the block at pc: its low bits
// and the ones above them, added, so that code which is far apart, as a
// program's is from what it compiled while it ran, shares few places.
func jcIndex(pc uint64) uint64 { return (pc + bits.RotateLeft64(pc, 64-jcBits)) & (jcSize - 1) }

// emptyNeg is the neg of an empty entry: no pc with this index adds to zero.
func emptyNeg(i uint64) uint64 {
	if i == 0 {
		return 1 // minus the last address, whose place is not this one
	}
	return 0
}

type state struct {
	slot [nSlots]uint64
	tlb  [tlbSize]tlbEntry
	jc   [jcSize]jcEntry
}

// A block is the code of one place in a physical page, whatever address the
// guest has it at. Code that needs its own address finds the address of its
// page in slotPage, which everything that enters a block from another page
// sets: entry does, from the pc in hA, and direct is past that.
type block struct {
	off    uint16
	entry  uintptr // 0: its first instruction is not translated
	direct uintptr
	n      int
	steps  int    // without an entry: how many instructions in a row are not
	span   uint16 // the bytes of the page, from where it starts, that it was made from
	// What the block's last instruction has of the page after: the block
	// is good only where the guest has these bytes there.
	tail []byte
	page *page
}

// A page is a physical page that blocks were made from, with the contents it
// had then. It is tight or loose: nothing writes to a tight page without the
// engine's hearing of it. A loose one may have other contents than its
// blocks were made from, and nothing leads to its blocks but find, which
// compares, drops the blocks that the difference touches and makes the page
// tight again.
type page struct {
	mem    []byte
	was    []byte
	blocks []*block
	seen   []uint64 // the guest pages that its blocks were found at
	many   bool     // more than seen lists

	loose    bool
	writable []uint64 // a loose page: the guest pages with an entry to store through
	links    []uint64 // the exits whose branches go straight to a block of the page

	tails int     // its blocks that end in the page after
	heads []*page // the pages with a block that ends in this one
}

func (pg *page) note(vpn uint64) {
	if slices.Contains(pg.seen, vpn) {
		return
	}
	if len(pg.seen) == 8 {
		pg.many = true
		return
	}
	pg.seen = append(pg.seen, vpn)
}

func (pg *page) at(off uint16) int {
	i, _ := slices.BinarySearchFunc(pg.blocks, off, func(b *block, off uint16) int { return int(b.off) - int(off) })
	return i
}

func (pg *page) block(off uint16) *block {
	if i := pg.at(off); i < len(pg.blocks) && pg.blocks[i].off == off {
		return pg.blocks[i]
	}
	return nil
}

func (pg *page) insert(b *block) { pg.blocks = slices.Insert(pg.blocks, pg.at(b.off), b) }

func key(mem []byte) uintptr { return uintptr(unsafe.Pointer(&mem[0])) }

const (
	xChain  = iota // continue at pc, and make site branch there
	xJump          // continue at the pc in slotA
	xMiss          // a load or store reached an address that is not in the table
	xBudget        // the budget does not cover the block at pc
	xStep          // the instruction at pc is the interpreter's
	xIRQ           // an interrupt is pending before the block at pc
)

type exitDesc struct {
	kind   uint8
	k      int     // instructions of the block retired before the exit
	refund uint64  // instructions charged and not retired
	pc     int64   // from the start of the block's page
	site   uintptr // xChain: the branch to redirect
	stub   uintptr // xChain: where the branch goes while it leads to no block
	resume uintptr // xMiss: the instruction's code
	steps  int     // xStep: instructions for the interpreter
	size   uint8   // xMiss: of the access
	write  bool
	align  bool
}

// An exitTable holds the exits of every block. It grows by whole chunks, so
// that nothing in it ever moves.
type exitTable struct {
	chunks [][]exitDesc
	n      int
}

const exitChunk = 1 << 12

func (t *exitTable) add(d exitDesc) int {
	if t.n/exitChunk == len(t.chunks) {
		t.chunks = append(t.chunks, make([]exitDesc, exitChunk))
	}
	t.chunks[t.n/exitChunk][t.n%exitChunk] = d
	t.n++
	return t.n - 1
}

func (t *exitTable) at(id uint64) *exitDesc { return &t.chunks[id/exitChunk][id%exitChunk] }

// An xEntry says that guest page vpn is the physical page mem and may be
// run: the mapping was read, and the page's blocks compared with its
// contents, after everything the kernel flushed that covers the page.
type xEntry struct {
	vpn uint64
	mem []byte
}

const noPage = ^uint64(0)

type engine struct {
	c          *CPU
	st         *state
	code       []byte
	codeBase   uintptr
	pos, stubs int
	entry      uintptr
	exitCommon uintptr

	pages  map[uintptr]*page
	exits  exitTable
	resets uint64
	bytes  []byte
	insts  []tinst

	jcUsed  []uint32
	tlbUsed []uint32
	xtab    [xSize]xEntry
	xUsed   []uint32
	ran     [1 << 10]uint64
	ranUsed []uint16
	// The guest pages, by the same hash, whose blocks may end in the page
	// after: a flush of that page is one of theirs too.
	tailed     [1 << 10]uint64
	tailedUsed []uint16

	named     [16]uint64
	displaced uint64 // entries of the jump cache that made room for another
	missed    uint64 // jumps that the cache had no block for
	base, pgd uint64 // the address space that the tables describe
	failed    bool   // the host gave no memory for code

	stats Stats
	timed bool
}

// hostOK reports whether the host runs every instruction that the guest is
// told it may use, and what the translator itself emits.
func hostOK() bool {
	return cpu.X86.HasSSE3 && cpu.X86.HasSSSE3 && cpu.X86.HasSSE41 && cpu.X86.HasSSE42 && cpu.X86.HasPOPCNT &&
		cpu.X86.HasBMI1 && cpu.X86.HasBMI2 && cpu.X86.HasCX16 && hostExtended()
}

func newEngine(c *CPU) *engine {
	if !hostOK() || os.Getenv("ROOMETTE_X64_NATIVE") == "0" {
		return nil
	}
	return &engine{c: c}
}

// ready maps the engine's memory when the first x86-64 program runs: a
// guest that has none pays nothing for the translator. It reports whether
// the host gave the memory.
func (e *engine) ready() bool {
	if e.st != nil || e.failed {
		return e.st != nil
	}
	size := codeSize
	if mib, err := strconv.Atoi(os.Getenv("ROOMETTE_NATIVE_CODE")); err == nil && mib >= 1 && mib <= 1024 {
		size = mib << 20
	}
	code, err := jitmem.Map(size)
	if err != nil {
		e.failed = true
		return false
	}
	e.st, e.code, e.codeBase = new(state), code, uintptr(unsafe.Pointer(&code[0]))
	e.st.tlb[0] = tlbEntry{rtag: emptyTag(0), wtag: emptyTag(0)}
	e.st.jc[0].neg = emptyNeg(0)
	for i := range e.xtab {
		e.xtab[i].vpn = noPage
	}
	e.base, e.pgd = noPage, noPage
	e.emitStubs()
	e.reset()
	return true
}

func (e *engine) close() {
	if e.code != nil {
		jitmem.Unmap(e.code)
	}
	if e.stats.Steps != nil && e.stats.Insts != 0 {
		// How often translated code names each general register of the
		// guest: what the choice of the ones without a host register
		// rests on.
		var total uint64
		for _, n := range e.named {
			total += n
		}
		fmt.Fprintf(os.Stderr, "native: x86-64: %d jumps without an entry in the cache, %d entries displaced\n", e.missed, e.displaced)
		fmt.Fprintf(os.Stderr, "native: x86-64: of %d register names in translated code, per thousand:", total)
		for g, n := range e.named {
			fmt.Fprintf(os.Stderr, " %s %d", x.Reg(int(x.RAX)+g), n*1000/max(total, 1))
		}
		fmt.Fprintln(os.Stderr)
	}
}

// name counts the general registers that an instruction names.
func (e *engine) name(i *x.Inst) {
	count := func(r x.Reg) {
		if g, _, _ := regInfo(r); g >= 0 {
			e.named[g]++
		}
	}
	for _, a := range i.Args {
		switch a := a.(type) {
		case x.Reg:
			count(a)
		case x.Mem:
			count(a.Base)
			count(a.Index)
		}
	}
}

// space says which address space the task that runs next has: the tables
// describe one at a time.
func (e *engine) space(base, pgd uint64) {
	if !e.ready() {
		return
	}
	if e.base != base || e.pgd != pgd {
		e.base, e.pgd = base, pgd
		e.forget()
	}
}

// install copies host code to the arena and returns its address.
func (e *engine) install(b []byte) uintptr {
	p := e.code[e.pos : e.pos+len(b)]
	jitmem.BeginWrite()
	copy(p, b)
	jitmem.EndWrite(unsafe.Pointer(&p[0]), len(p))
	e.pos += len(p)
	return uintptr(unsafe.Pointer(&p[0]))
}

// patch makes the jump at site go to target.
func (e *engine) patch(site, target uintptr) {
	i := int(site - e.codeBase)
	jitmem.BeginWrite()
	le.PutUint32(e.code[i+1:], uint32(int64(target)-int64(site)-5))
	jitmem.EndWrite(unsafe.Pointer(&e.code[i]), 5)
}

// Where the register frame has the general registers and the XMM registers.
const (
	frameGPR = 0
	frameXMM = 448
)

// emitStubs makes the code that enters and leaves translated code. On the
// way in the guest's registers come from the frame, but for the few that
// translated code has in the state; on the way out they go back.
func (e *engine) emitStubs() {
	var a asm
	a.mov(true, hSt, xr(hRDI))
	a.mxcsr(3, slot(slotHostMX))
	a.mxcsr(2, slot(slotMX))
	if cpu.X86.HasAVX {
		a.raw(0xc5, 0xf8, 0x77) // vzeroupper: the guest's code is SSE
	}
	a.mov(true, hA, slot(slotRegs))
	for i := range uint8(16) {
		a.movdq(0x6f, i, xm(hA, frameXMM+32*int32(i)))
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
		a.movdq(0x7f, i, xm(hA, frameXMM+32*int32(i)))
	}
	a.mxcsr(3, slot(slotMX))
	a.mxcsr(2, slot(slotHostMX))
	a.raw(0xc3)
	e.entry = e.install(a.b)
	e.exitCommon = e.entry + uintptr(exit)
	e.stubs = e.pos
}

// reset forgets every block.
func (e *engine) reset() {
	e.pos = e.stubs
	e.pages = map[uintptr]*page{}
	e.exits.n = 0
	e.resets++
	e.stats.Resets++
	e.forget()
}

func ranBit(vpn uint64) (word, bit uint64) {
	h := (vpn ^ vpn>>16) & (1<<16 - 1)
	return h >> 6, 1 << (h & 63)
}

// forgetCode empties what says where code is: the jump cache and the
// executable pages. Only the entries in use are written.
func (e *engine) forgetCode() {
	for _, i := range e.jcUsed {
		e.st.jc[i] = jcEntry{neg: emptyNeg(uint64(i))}
	}
	e.jcUsed = e.jcUsed[:0]
	for _, i := range e.xUsed {
		e.xtab[i] = xEntry{vpn: noPage}
	}
	e.xUsed = e.xUsed[:0]
	for _, w := range e.ranUsed {
		e.ran[w] = 0
	}
	e.ranUsed = e.ranUsed[:0]
	for _, w := range e.tailedUsed {
		e.tailed[w] = 0
	}
	e.tailedUsed = e.tailedUsed[:0]
}

// forget empties every table of the current mappings.
func (e *engine) forget() {
	e.forgetCode()
	for _, i := range e.tlbUsed {
		tag := emptyTag(uint64(i))
		e.st.tlb[i] = tlbEntry{rtag: tag, wtag: tag}
	}
	e.tlbUsed = e.tlbUsed[:0]
}

func (e *engine) dropTLB(i uint64) {
	tag := emptyTag(i)
	e.st.tlb[i] = tlbEntry{rtag: tag, wtag: tag}
}

// flush drops what is known of the mappings in [start, end), or of all if
// end is 0. Code that ran from a flushed page is looked at again before it
// runs from there again.
func (e *engine) flush(start, end uint64) {
	if e.st == nil {
		return
	}
	e.stats.Flushes++
	first, last := start>>12, (end-1)>>12
	if end == 0 || end <= start || last-first >= 1<<12 {
		e.stats.FullFlushes++
		e.forget()
		return
	}
	in := func(vpn uint64) bool { return vpn-first <= last-first }
	if last-first < 16 {
		code := false
		for vpn := first; vpn <= last; vpn++ {
			i := vpn & (tlbSize - 1)
			if t := &e.st.tlb[i]; t.rtag == vpn<<12 || t.wtag == vpn<<12 {
				e.dropTLB(i)
			}
			word, bit := ranBit(vpn)
			code = code || e.ran[word]&bit != 0
		}
		// The page before the first one may have blocks that end in it.
		if word, bit := ranBit(first - 1); e.tailed[word]&bit != 0 {
			e.unmap(first - 1)
		}
		if code {
			for vpn := first; vpn <= last; vpn++ {
				e.unmap(vpn)
			}
		}
		return
	}
	first--
	for _, i := range e.tlbUsed {
		if t := &e.st.tlb[i]; in(t.rtag>>12) || in(t.wtag>>12) {
			e.dropTLB(uint64(i))
		}
	}
	for _, i := range e.xUsed {
		if x := &e.xtab[i]; in(x.vpn) {
			*x = xEntry{vpn: noPage}
		}
	}
	for _, i := range e.jcUsed {
		if j := &e.st.jc[i]; j.host != 0 && in(-j.neg>>12) {
			*j = jcEntry{neg: emptyNeg(uint64(i))}
		}
	}
}

// exec translates the page of a guest pc. fresh says that the mapping was
// read now, so that the page's blocks have to be compared with its contents
// before they run.
func (e *engine) exec(pc uint64) (mem []byte, fresh bool) {
	vpn := pc >> 12
	if x := &e.xtab[vpn&(xSize-1)]; x.vpn == vpn {
		return x.mem, false
	}
	if pc>>47 != 0 {
		return nil, true
	}
	if mem = e.c.mem.UserPage(pc, 2); mem != nil {
		e.xput(vpn, mem)
	}
	return mem, true
}

func (e *engine) xput(vpn uint64, mem []byte) {
	i := vpn & (xSize - 1)
	x := &e.xtab[i]
	if x.vpn == noPage {
		e.xUsed = append(e.xUsed, uint32(i))
	}
	x.vpn, x.mem = vpn, mem
	word, bit := ranBit(vpn)
	if e.ran[word] == 0 {
		e.ranUsed = append(e.ranUsed, uint16(word))
	}
	e.ran[word] |= bit
}

// notePage starts to track a physical page as code. Guest stores must not
// reach it unseen, so no write entry may stay.
func (e *engine) notePage(mem []byte) *page {
	pg := &page{mem: mem, was: bytes.Clone(mem)}
	host := key(mem)
	e.pages[host] = pg
	for _, i := range e.tlbUsed {
		if t := &e.st.tlb[i]; uintptr(t.host) == host {
			t.wtag = emptyTag(uint64(i))
		}
	}
	return pg
}

// unseen takes the page out of what says where code is, at every guest page
// that it was found at.
func (e *engine) unseen(pg *page) {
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
func (e *engine) unlink(pg *page) {
	for _, id := range pg.links {
		d := e.exits.at(id)
		e.patch(d.site, d.stub)
		e.stats.Unlinks++
	}
	pg.links = pg.links[:0]
}

// loosen is for a page whose contents may change, or may have changed,
// without the engine's seeing how.
func (e *engine) loosen(pg *page) {
	if pg.loose {
		return
	}
	pg.loose = true
	e.stats.Loosened++
	e.unlink(pg)
	e.unseen(pg)
	e.behead(pg)
}

// behead is for a page whose first bytes may change: the blocks of other
// pages that end in it are looked at before they run again.
func (e *engine) behead(pg *page) {
	for _, h := range pg.heads {
		e.unlink(h)
		e.unseen(h)
	}
}

// depend records that block b ends with tail, the first bytes of the page
// that the guest has at next. That page is tracked like one with blocks of
// its own: a store into it has to be seen.
func (e *engine) depend(b *block, tail []byte, next uint64) {
	b.tail = bytes.Clone(tail)
	b.page.tails++
	after := e.pages[key(tail[:1])]
	if after == nil {
		after = e.notePage(tail[: 1<<12 : 1<<12])
	}
	if !slices.Contains(after.heads, b.page) {
		after.heads = append(after.heads, b.page)
	}
	e.settle(after)
}

// settle makes a loose page tight, so that the next store into it is seen.
func (e *engine) settle(pg *page) {
	if !pg.loose {
		return
	}
	if !bytes.Equal(pg.mem, pg.was) {
		e.revalidate(pg)
	}
	e.tighten(pg)
}

// checkTails drops the blocks of pg that end in the page after, which the
// guest has at next, unless that page starts with what they were made from.
// It reports whether it dropped one: the page is then out of what says
// where code is.
func (e *engine) checkTails(pg *page, next uint64) (dropped bool) {
	var after []byte
	if next>>47 == 0 {
		after = e.c.mem.UserPage(next, 2)
	}
	kept := pg.blocks[:0]
	for _, b := range pg.blocks {
		if b.tail == nil || after != nil && bytes.Equal(after[:len(b.tail)], b.tail) {
			kept = append(kept, b)
			continue
		}
		pg.tails--
		e.stats.Drops++
		dropped = true
	}
	if dropped {
		clear(pg.blocks[len(kept):])
		pg.blocks = kept
		e.unlink(pg)
		e.unseen(pg)
	}
	if after != nil {
		if p := e.pages[key(after)]; p != nil {
			e.settle(p)
		}
	}
	return dropped
}

// tighten ends what loosen began: the guest stores into the page through
// the engine again.
func (e *engine) tighten(pg *page) {
	for _, vpn := range pg.writable {
		i := vpn & (tlbSize - 1)
		if t := &e.st.tlb[i]; t.wtag == vpn<<12 {
			t.wtag = emptyTag(i)
		}
	}
	pg.writable, pg.loose = pg.writable[:0], false
}

// revalidate is for a page that has other contents than its blocks were
// made from: the blocks that the difference touches go and the others stay.
func (e *engine) revalidate(pg *page) {
	e.stats.Changed++
	e.unlink(pg)
	e.unseen(pg)
	kept := pg.blocks[:0]
	for _, b := range pg.blocks {
		from := int(b.off)
		to := min(from+int(b.span), 1<<12)
		if bytes.Equal(pg.mem[from:to], pg.was[from:to]) {
			kept = append(kept, b)
		} else {
			e.stats.Drops++
		}
	}
	clear(pg.blocks[len(kept):])
	pg.blocks = kept
	pg.tails = 0
	for _, b := range kept {
		if b.tail != nil {
			pg.tails++
		}
	}
	copy(pg.was, pg.mem)
	e.behead(pg)
}

// stored is told of a store that did not go through the engine's table: the
// interpreter's.
func (e *engine) stored(mem []byte) bool {
	pg := e.pages[key(mem)]
	if pg != nil {
		e.loosen(pg)
	}
	return pg != nil
}

// unmap takes guest page vpn out of what says where code is, so that code
// which goes there next is looked at first.
func (e *engine) unmap(vpn uint64) {
	if x := &e.xtab[vpn&(xSize-1)]; x.vpn == vpn {
		*x = xEntry{vpn: noPage}
	}
	// Each of the page's places for an instruction has one entry of the
	// jump cache.
	for off := range uint64(1 << 12) {
		i := jcIndex(vpn<<12 | off)
		if j := &e.st.jc[i]; j.host != 0 && -j.neg == vpn<<12|off {
			*j = jcEntry{neg: emptyNeg(i)}
		}
	}
}

// jump records that the block at pc starts at entry.
func (e *engine) jump(pc uint64, entry uintptr) {
	i := jcIndex(pc)
	j := &e.st.jc[i]
	if j.host == 0 {
		e.jcUsed = append(e.jcUsed, uint32(i))
	} else if -j.neg != pc {
		e.displaced++
	}
	j.neg, j.host = -pc, uint64(entry)
}

// find returns the block that starts at pc, or nil if the interpreter has
// to say what happens there.
func (e *engine) find(pc uint64) *block {
	e.stats.Finds++
	mem, fresh := e.exec(pc)
	if mem == nil {
		return nil
	}
	pg := e.pages[key(mem)]
	if pg != nil && fresh {
		e.stats.Compares++
		// The kernel may have given the page other contents since, or
		// the guest, if the page is loose.
		if !bytes.Equal(pg.mem, pg.was) {
			e.revalidate(pg)
			e.xput(pc>>12, mem)
		}
		if pg.loose {
			e.tighten(pg)
		}
		if pg.tails > 0 && e.checkTails(pg, pc&^0xfff+1<<12) {
			e.xput(pc>>12, mem)
		}
		// Code gets to the page's other blocks next: they are good too,
		// and take no place that another block has.
		for _, b := range pg.blocks {
			at := pc&^0xfff | uint64(b.off)
			if j := &e.st.jc[jcIndex(at)]; b.entry != 0 && j.host == 0 {
				e.jump(at, b.entry)
			}
		}
	}
	var b *block
	if pg != nil {
		b = pg.block(uint16(pc & 0xfff))
	}
	if b == nil {
		var began time.Time
		if e.timed {
			began = time.Now()
		}
		b = e.translate(pc, mem, pg)
		if e.timed {
			e.stats.Translating += time.Since(began)
		}
	}
	b.page.note(pc >> 12)
	if b.page.tails > 0 {
		word, bit := ranBit(pc >> 12)
		if e.tailed[word] == 0 {
			e.tailedUsed = append(e.tailedUsed, uint16(word))
		}
		e.tailed[word] |= bit
	}
	return b
}

// link makes the branch of exit id go straight to the block at its target,
// which is in the page of the branch.
func (e *engine) link(id uint64) {
	d := e.exits.at(id)
	site, resets := d.site, e.resets
	b := e.find(e.pcOf(d))
	if b == nil || b.entry == 0 || resets != e.resets {
		return
	}
	e.patch(site, b.direct)
	b.page.links = append(b.page.links, id)
	e.stats.Links++
}

// pcOf is the guest pc of exit d, which the code that is running took.
func (e *engine) pcOf(d *exitDesc) uint64 { return e.st.slot[slotPage] + uint64(d.pc) }

// codeOwner is a memory that knows of code which another translator made
// from a page: a store to such a page is the interpreter's to make.
type codeOwner interface{ HasCode(page []byte) bool }

// fill makes the table hold the page that the access of d missed and
// returns where translated code goes on, or 0 if the access is the
// interpreter's to make: it may fault, span two pages or be misaligned.
func (e *engine) fill(d *exitDesc) uintptr {
	st := e.st
	i := st.slot[slotB] >> 5
	if i >= tlbSize {
		return 0
	}
	t := &st.tlb[i]
	tag := t.rtag
	if d.write {
		tag = t.wtag
	}
	va := st.slot[slotA] ^ tag
	vpn := va >> 12
	if va>>47 != 0 || vpn&(tlbSize-1) != i || vpn != (va+uint64(d.size)-1)>>12 || d.align && va&15 != 0 {
		return 0
	}
	var access uint32
	if d.write {
		access = 1
	}
	mem := e.c.mem.UserPage(va, access)
	if mem == nil {
		return 0
	}
	if d.write {
		if pg := e.pages[key(mem)]; pg != nil {
			// Leave the current block before a first store into
			// translated code.
			if !pg.loose {
				e.loosen(pg)
				return 0
			}
			if !slices.Contains(pg.writable, vpn) {
				pg.writable = append(pg.writable, vpn)
			}
		}
		if o, ok := e.c.mem.(codeOwner); ok && o.HasCode(mem) {
			return 0
		}
	}
	host, page := uint64(key(mem)), vpn<<12
	empty := emptyTag(i)
	if t.rtag == empty && t.wtag == empty {
		e.tlbUsed = append(e.tlbUsed, uint32(i))
	}
	if t.host != host || t.rtag != page {
		t.rtag, t.wtag, t.host = page, empty, host
	}
	if d.write {
		t.wtag = page
	}
	return d.resume
}

// usable reports whether translated code may run the task whose frame is r.
func (e *engine) usable(r *registers) bool {
	// Every exception of SSE masked, as translated code runs with, no
	// single stepping, and strings that go forwards.
	return e.c.isa == SupportedISA && e.st != nil && r.compat == 0 && r.mxcsr&0x1f80 == 0x1f80 && r.flags&(0x100|df) == 0
}

// run executes guest code from the frame's rip until an instruction is the
// interpreter's, and returns how many it should run before run is called
// again: none if the caller has to look at the budget and at the pending
// interrupts first. It keeps left and the count of retired instructions.
func (e *engine) run(left *uint64, irq *uint32) (steps uint64) {
	c, st := e.c, e.st
	r := c.r
	st.slot[slotBudget] = *left
	st.slot[slotIRQ] = uint64(uintptr(unsafe.Pointer(&st.slot[slotZero])))
	if irq != nil {
		st.slot[slotIRQ] = uint64(uintptr(unsafe.Pointer(irq)))
	}
	st.slot[slotRegs] = uint64(uintptr(unsafe.Pointer(r)))
	st.slot[slotFlags] = (r.flags&0xd5|2)<<8 | r.flags>>11&1
	st.slot[slotMX] = uint64(r.mxcsr&0xffff | 0x1f80)
	st.slot[slotFS], st.slot[slotGS] = r.fsBase, r.gsBase
	n := slotHome
	for g, h := range home {
		if h == homed {
			st.slot[n] = r.gpr[g]
			n++
		}
	}
	pc := r.rip
	rst := uintptr(unsafe.Pointer(&st.slot[0]))
	steps = 1
	var began time.Time
	if e.timed {
		began = time.Now()
	}

run:
	for {
		var entry uintptr
		if j := &st.jc[jcIndex(pc)]; j.host != 0 && -j.neg == pc {
			entry = uintptr(j.host)
		} else {
			b := e.find(pc)
			if b == nil || b.entry == 0 {
				e.stats.Why[0]++
				if b != nil && b.steps > 1 {
					steps = uint64(b.steps)
				}
				break run
			}
			e.jump(pc, b.entry)
			entry = b.entry
		}
		st.slot[slotA] = pc
		for {
			st.slot[slotResume] = uint64(entry)
			e.stats.Enters++
			enter(e.entry, rst)
			d := e.exits.at(st.slot[slotInfo])
			if d.kind != xMiss {
				switch pc = e.pcOf(d); d.kind {
				case xJump:
					e.missed++
					pc = st.slot[slotA]
				case xChain:
					e.link(st.slot[slotInfo])
				case xBudget:
					e.stats.Why[1]++
					steps = st.slot[slotBudget]
					break run
				case xStep:
					e.stats.Why[2]++
					st.slot[slotBudget] += d.refund
					steps = uint64(max(d.steps, 1))
					break run
				case xIRQ:
					steps = 0
					break run
				}
				break
			}
			e.stats.Misses++
			if entry = e.fill(d); entry == 0 {
				e.stats.Why[3]++
				st.slot[slotBudget] += d.refund
				pc = e.pcOf(d)
				break run
			}
			e.stats.Fills++
		}
	}

	if e.timed {
		e.stats.Code += time.Since(began)
	}
	r.rip = pc
	f := st.slot[slotFlags]
	r.flags = r.flags&^arithmeticFlags | f>>8&0xd5 | f&1<<11
	r.mxcsr = r.mxcsr&^0xffff | uint32(st.slot[slotMX])&0xffff
	n = slotHome
	for g, h := range home {
		if h == homed {
			r.gpr[g] = st.slot[n]
			n++
		}
	}
	spent := *left - st.slot[slotBudget]
	*left -= spent
	c.count += spent
	c.NativeInstructions += spent
	if e.stats.Steps != nil && steps != 0 {
		e.noteStep(pc)
	}
	return steps
}

// noteStep counts the instruction that left translated code, by name and
// by its bytes.
func (e *engine) noteStep(pc uint64) {
	// Not exec: nothing here compares the page's blocks with its contents.
	if pc>>47 != 0 {
		return
	}
	mem := e.c.mem.UserPage(pc, 2)
	if mem == nil {
		return
	}
	name := "page end"
	if inst, err := decode(mem[pc&0xfff:]); err == nil && inst.Op != 0 && int(pc&0xfff)+inst.Len <= 1<<12 {
		name = fmt.Sprintf("%-24x %v", mem[pc&0xfff:][:inst.Len], inst)
	}
	if len(e.stats.Steps) < 1<<14 {
		e.stats.Steps[name]++
	}
}
