package x64

import (
	"bytes"
	"os"
	"strconv"
	"time"
	"unsafe"

	"github.com/adrianliechti/roomette/internal/jitmem"
)

const maxBlock = 32
const armTLBBits = 12
const armJumpBits = 18

type armPage struct {
	base uint64
	host *byte
}

type armJump struct {
	pc, epoch uint64
	entry     uintptr
	_         uint64
}

type armState struct {
	miss     uint64
	left     uint64
	irq      *uint32
	zero     uint32
	dispatch uintptr
	epoch    uint64
	jumps    *[1 << armJumpBits]armJump
	pages    [1 << armTLBBits][2]armPage
}

type armAccess struct {
	pc      uint64
	resume  int // offset in host code of the restartable guest instruction
	retired int
	width   int
	write   bool
	align   bool
}

type armBlock struct {
	phys   *byte
	step   string
	raw    []byte
	entry  uintptr
	count  int
	access []armAccess
}

type engine struct {
	usedPages []uint16
	failed    bool
	isa       uint64
	c         *CPU
	code      []byte
	used      int
	blocks    map[uint64]*armBlock
	state     *armState
	timed     bool
	stats     Stats
	stubSize  int
	codePages map[*byte]bool

	// The address space that the page table and the links describe, and
	// the guest pages, by a hash of their number, that a block was linked
	// for in this epoch.
	base, pgd uint64
	ran       [1 << 10]uint64
	pageUsed  [1 << armTLBBits]bool
}

func armRanBit(vpn uint64) (word, bit uint64) {
	h := (vpn ^ vpn>>16) & (1<<16 - 1)
	return h >> 6, 1 << (h & 63)
}

// newEpoch revokes every link: each block is checked again before it runs.
func (e *engine) newEpoch() {
	e.state.epoch++
	clear(e.ran[:])
}

//go:noescape
func enterARM(entry uintptr, frame *registers, state *armState) uint64

func newEngine(c *CPU) *engine {
	if os.Getenv("ROOMETTE_X64_NATIVE") == "0" {
		return nil
	}
	return &engine{c: c}
}

func (e *engine) ready() bool {
	if e.code != nil || e.failed {
		return e.code != nil
	}
	size := 96 << 20
	if mib, err := strconv.Atoi(os.Getenv("ROOMETTE_NATIVE_CODE")); err == nil && mib >= 1 && mib <= 1024 {
		size = mib << 20
	}
	code, err := jitmem.Map(size)
	if err != nil {
		e.failed = true
		return false
	}
	e.code = code
	e.blocks = make(map[uint64]*armBlock)
	e.codePages = make(map[*byte]bool)
	e.stats.Resets = 1
	e.isa = e.c.isa
	e.state = new(armState)
	e.state.jumps = new([1 << armJumpBits]armJump)
	e.dispatcher()
	return true
}

func (e *engine) close() {
	if e.code != nil {
		jitmem.Unmap(e.code)
	}
}
func (e *engine) usable(r *registers) bool {
	return e.code != nil && r.compat == 0 && r.flags&0x100 == 0
}

// Linked blocks have had their bytes checked since the last kernel handoff.
// Revoke links before granting a write to a page with code, through any
// alias. A store into the current block exits to the interpreter first.
func (e *engine) stored(page []byte) bool {
	if len(page) == 0 || !e.codePages[&page[0]] {
		return false
	}
	e.state.epoch++
	delete(e.codePages, &page[0])
	return true
}

func (e *engine) clearPages() {
	for _, index := range e.usedPages {
		e.state.pages[index] = [2]armPage{}
		e.pageUsed[index] = false
	}
	e.usedPages = e.usedPages[:0]
}

// space says which address space the task that runs next has. The tables
// describe one at a time, and stay as they are while it is the same one:
// the kernel flushes what it changes.
func (e *engine) space(base, pgd uint64) {
	if !e.ready() {
		return
	}
	same := e.base == base && e.pgd == pgd && e.state.epoch != 0
	if e.c.isa != e.isa {
		clear(e.blocks)
		clear(e.codePages)
		e.used = e.stubSize
		e.isa = e.c.isa
		e.stats.Resets++
		same = false
	}
	if same {
		return
	}
	e.base, e.pgd = base, pgd
	e.clearPages()
	e.newEpoch()
}

// flush drops what is known of the mappings in [start, end), or of all if
// end is 0. A few pages lose their own entries; links are revoked only if
// code ran from one of them.
func (e *engine) flush(start, end uint64) {
	if e.code == nil {
		return
	}
	e.stats.Flushes++
	first, last := start>>12, (end-1)>>12
	if end == 0 || end <= start || last-first >= 16 {
		e.stats.FullFlushes++
		e.clearPages()
		e.newEpoch()
		return
	}
	code := false
	for vpn := first; vpn <= last; vpn++ {
		slot := &e.state.pages[vpn&(1<<armTLBBits-1)]
		for i := range slot {
			if slot[i].host != nil && slot[i].base == vpn<<12 {
				slot[i] = armPage{}
			}
		}
		word, bit := armRanBit(vpn)
		code = code || e.ran[word]&bit != 0
	}
	if code {
		e.newEpoch()
	}
}

func (e *engine) link(pc uint64, page []byte, b *armBlock) {
	host := &page[0]
	b.phys = host
	if !e.codePages[host] {
		e.codePages[host] = true
		for _, i := range e.usedPages {
			w := &e.state.pages[i][1]
			if w.host == host {
				*w = armPage{}
			}
		}
	}
	word, bit := armRanBit(pc >> 12)
	e.ran[word] |= bit
	e.state.jumps[(pc^(pc>>16))&((1<<armJumpBits)-1)] = armJump{pc: pc, epoch: e.state.epoch, entry: b.entry}
	e.stats.Links++
}

func (e *engine) run(left *uint64, irq *uint32) uint64 {
	if e.timed {
		start := time.Now()
		defer func() { e.stats.Code += time.Since(start) }()
	}
	c := e.c
	pc := c.r.rip
	if pc>>47 != 0 {
		return 1
	}
	page := c.mem.UserPage(pc, 2)
	if page == nil {
		return 1
	}
	data := page[pc&4095:]
	e.stats.Finds++
	b := e.blocks[pc]
	if b != nil {
		e.stats.Compares++
	}
	if b == nil || !bytes.HasPrefix(data, b.raw) {
		if b != nil {
			e.stats.Changed++
			e.stats.Drops++
		}
		b = e.translate(pc, data)
	}
	if b.count == 0 {
		e.stats.Why[0]++
		if e.stats.Steps != nil && b.step != "" {
			e.stats.Steps[b.step]++
		}
		return 1
	}
	e.link(pc, page, b)
	e.state.left = *left
	if irq == nil {
		irq = &e.state.zero
	}
	e.state.irq = irq
	entry := b.entry

	var steps uint64
	for {
		e.stats.Enters++
		t0 := time.Now()
		miss := enterARM(entry, c.r, e.state)
		e.stats.Pure += time.Since(t0)
		if miss == 0 {
			break
		}
		if miss == armBudgetExit {
			steps = e.state.left
			e.stats.Why[1]++
			break
		}
		e.stats.Misses++
		b = e.blocks[c.r.rip]
		a := b.access[miss-1]
		va := e.state.miss
		access := uint32(0)
		if a.write {
			access = 1
		}
		if va>>47 == 0 && int(va&4095)+a.width <= 4096 && (!a.align || va&15 == 0) {
			p := c.mem.UserPage(va, access)
			if a.write && p != nil {
				e.stored(p)
			}
			if p != nil && (!a.write || b.phys != &p[0]) {
				index := va >> 12 & ((1 << armTLBBits) - 1)
				slot := &e.state.pages[index]
				if !e.pageUsed[index] {
					e.pageUsed[index] = true
					e.usedPages = append(e.usedPages, uint16(index))
				}
				slot[access] = armPage{va &^ 4095, &p[0]}
				e.stats.Fills++
				entry = b.entry + uintptr(a.resume)
				continue
			}
		}
		// The interpreter delivers faults and handles cross-page accesses
		// and self-modifying stores from the precise architectural state.
		c.r.rip = a.pc
		e.state.left += uint64(b.count - a.retired)
		steps = 1
		e.stats.Why[3]++
		break
	}
	n := *left - e.state.left
	*left = e.state.left
	c.count += n
	c.NativeInstructions += n
	return steps
}

func (e *engine) translate(pc uint64, data []byte) *armBlock {
	if e.timed {
		start := time.Now()
		defer func() { e.stats.Translating += time.Since(start) }()
	}
	a := armAsm{isa: e.isa}
	b := new(armBlock)
	// Each linked entry charges its block before any guest state changes.
	a.emit(0xf1000000 | 13<<5 | tmp) // SUBS Xtmp, X13, #count
	a.emit(0x54000003)               // B.LO budget
	a.emit(0xaa0003ed | tmp<<16)     // MOV X13, Xtmp
	at := 0
	for b.count < maxBlock && at < len(data) {
		i, err := decode(data[at:])
		if err != nil || i.Op == 0 || i.Len < 1 || at+i.Len > len(data) {
			break
		}
		start, misses := len(a.words), len(a.misses)
		a.next = pc + uint64(at+i.Len)
		a.start = armAccess{pc: pc + uint64(at), resume: start * 4, retired: b.count}
		if !a.instruction(&i) {
			a.words, a.misses = a.words[:start], a.misses[:misses]
			break
		}
		at += i.Len
		b.count++
		if a.terminal {
			break
		}
	}
	if b.count == 0 {
		// This also caches a page-straddling or undecodable first instruction.
		a.words = nil
		if e.stats.Steps != nil {
			i, _ := decode(data)
			b.step = i.Op.String()
		}
		b.raw = bytes.Clone(data[:min(15, len(data))])
		e.stats.Untranslated++
	} else {
		b.raw = bytes.Clone(data[:at])
		if !a.terminal {
			a.pcConst(pc + uint64(at))
		}
		a.emit(0xd61f0000 | 15<<5) // BR dispatcher
		a.words[0] |= uint32(b.count) << 10
		a.words[1] |= uint32(len(a.words)-1) << 5
		a.exit(armBudgetExit)
		for j, m := range a.misses {
			for _, branch := range m.branches {
				a.words[branch] |= uint32(len(a.words)-branch) << 5
			}
			a.store(8, vaReg, 1, int(unsafe.Offsetof(armState{}.miss)))
			a.exit(uint64(j + 1))
			b.access = append(b.access, m.access)
		}
	}
	n := 4 * len(a.words)
	if e.used+n > len(e.code) || len(e.blocks) >= 1<<17 {
		clear(e.blocks)
		clear(e.codePages)
		e.state.epoch++
		e.used = e.stubSize
		e.stats.Resets++
	}
	if n > 0 {
		b.entry = e.install(a.words)
		e.stats.Blocks++
		e.stats.Bytes += uint64(n)
		e.stats.Insts += uint64(b.count)
	}
	e.blocks[pc] = b
	return b
}

const armBudgetExit = 255

func (e *engine) install(words []uint32) uintptr {
	n := 4 * len(words)
	dst := e.code[e.used : e.used+n]
	p := unsafe.Pointer(&dst[0])
	jitmem.BeginWrite()
	copy(unsafe.Slice((*uint32)(p), len(words)), words)
	jitmem.EndWrite(p, n)
	e.used += n
	return uintptr(p)
}

// R13 carries the remaining budget and R14 the IRQ pointer across blocks.
// Each destination was resolved for execute in the current epoch.
func (e *engine) dispatcher() {
	var a armAsm
	a.load(4, tmp, 14, 0)
	a.emit(0x35000000 | tmp) // CBNZ pending, out
	a.load(8, lhs, 0, int(unsafe.Offsetof(registers{}.rip)))
	a.rr(0xca404000, tmp, lhs, lhs) // EOR tmp, pc, pc, LSR #16
	a.bits(tmp, tmp, 0, armJumpBits)
	a.load(8, rhs, 1, int(unsafe.Offsetof(armState{}.jumps)))
	a.rr(0x8b001400, rhs, rhs, tmp) // ADD entry, table, index, LSL #5
	a.load(8, tmp, rhs, 0)
	a.rr(0xeb000000, 31, tmp, lhs)
	pcMiss := len(a.words)
	a.emit(0x54000001)
	a.load(8, tmp, rhs, 8)
	a.load(8, aux, 1, int(unsafe.Offsetof(armState{}.epoch)))
	a.rr(0xeb000000, 31, tmp, aux)
	stale := len(a.words)
	a.emit(0x54000001)
	a.load(8, tmp, rhs, 16)
	a.emit(0xd61f0000 | tmp<<5)
	for _, at := range []int{1, pcMiss, stale} {
		a.words[at] |= uint32(len(a.words)-at) << 5
	}
	a.exit(0)
	e.state.dispatch = e.install(a.words)
	e.stubSize = e.used
}
