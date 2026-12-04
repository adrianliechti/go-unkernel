package a64

import (
	"bytes"
	"slices"
	"strconv"
	"time"
	"unsafe"

	w "github.com/adrianliechti/roomette/internal/wasmgen"
)

// WasmHost is what a WasmJIT needs of the WebAssembly host that runs its
// blocks: a browser, which runs the runtime (WasmRuntime) beside the
// kernel.
type WasmHost interface {
	// Load compiles module, whose exports b0, b1, ... are the functions of
	// blocks, and puts them in the table from index base on.
	Load(module []byte, base, n int)
	// Call calls a function of the runtime.
	Call(name string, args ...uint32)
	// Monitor and SetMonitor read and write the exclusive monitor that
	// translated code keeps in the runtime's memory.
	Monitor() uint64
	SetMonitor(uint64)
}

// A WasmJIT translates the guest's AArch64 code to WebAssembly, a block at
// a time, for the host to compile and run (wasm_translate.go). The host
// runs the runtime's run until it returns -1, and then Miss: which finds or
// makes the block at the pc and puts it in the jump cache, or has the
// interpreter run what the translator does not take.
//
// Blocks are made from physical pages, as the native translator's are, and
// are good wherever the guest has the page. Translated code cannot store
// to such a page: the interpreter does that, which tells the JIT, and the
// page's blocks are compared with the page before they run again. Whatever
// else may have written to the page, the kernel or the guest's own
// address space, comes with a flush; the blocks of a page are compared with
// its contents the first time that they are reached after one.
type WasmJIT struct {
	mmu   pageTables
	ref   *Interpreter
	host  WasmHost
	pages map[uint64]*wpage // by the page's number in the kernel's memory
	// epoch counts flushes and changes of address space: a page that was
	// compared in another epoch is compared again.
	epoch         uint64
	physBase, pgd uint64
	isa           uint64
	next          int // the next free index of the table
	hashed        int // places of the runtime's block hash in use
	// visits counts how often code that is not translated was reached at
	// a place, by hp<<12 | offset: it is translated the Hot'th time.
	visits map[uint64]uint32
	// Hot is how often a block runs in the interpreter before it is
	// translated (hotVisits).
	Hot uint32
	// Timed has the JIT measure the times in Stats, which takes time.
	Timed bool

	Stats WasmStats
}

// WasmStats counts what a WasmJIT did.
type WasmStats struct {
	Misses, Blocks, Insts, Modules, Interpreted, Steps, Compares, Changed, Loosened uint64
	Why                                                                             [5]uint64 // Misses by why: miss, step, short
	Flushes, FullFlushes, Spaces                                                    uint64
	// With Timed, milliseconds in Miss; in it in making modules and
	// having the host compile them, in the interpreter, and in looking at
	// pages.
	MissMS, TranslateMS, LoadMS, InterpMS, PageMS float64
	// Untranslated counts the interpreter's runs by the instruction it
	// started at, where that is one the translator does not take.
	Untranslated map[uint32]uint64
}

type wpage struct {
	was    []byte // the contents that the blocks were made from
	blocks map[uint16]*wblock
	// checked is the epoch the page was last compared in; stale says that
	// it has to be compared whatever the epoch.
	checked uint64
	stale   bool
	code    bool // translated blocks were made from the page: it is protected
	loose   bool // the interpreter stored into it: it is not
}

type wblock struct {
	n     int // instructions translated: zero if not even the first
	steps int // for none: how many the interpreter runs
	idx   int // the function's index in the table
}

// NewWasmJIT makes a translator for a guest whose memory is ram, which
// mirror keeps if it is a copy. ref is the interpreter that runs what the
// translator does not take: the JIT hears of its stores.
func NewWasmJIT(ram []byte, mirror *Mirror, ref *Interpreter, host WasmHost) *WasmJIT {
	j := &WasmJIT{mmu: pageTables{ram: ram, mirror: mirror}, ref: ref, host: host, isa: ref.isa, Hot: hotVisits}
	j.Stats.Untranslated = map[uint32]uint64{}
	ref.SetForeign(j.written)
	j.reset()
	return j
}

// hotVisits is how often a block runs in the interpreter before it is
// translated: most code that runs once or twice, as when a program starts,
// costs less to interpret than to translate.
const hotVisits = 3

// coldRun is the most instructions the interpreter runs at once for code
// that is not translated yet.
const coldRun = 4096

func (j *WasmJIT) reset() {
	j.pages = map[uint64]*wpage{}
	j.visits = map[uint64]uint32{}
	j.next, j.hashed = 0, 0
	j.host.Call("reset")
}

// bkey is the runtime's key of the block at offset off of page hp.
func bkey(hp, off uint64) uint32 { return uint32(hp<<10 | off>>2) }

// forgetCode makes code go to Miss before it runs from any page again.
func (j *WasmJIT) forgetCode() {
	j.host.Call("jcclear")
	j.host.Call("xclear")
}

// SetISA follows the interpreter's features: the blocks are made again.
func (j *WasmJIT) SetISA(isa uint64) {
	if isa != j.isa {
		j.isa = isa
		j.reset()
	}
}

// Flush forgets the mappings of [start, end), or all if end is 0.
func (j *WasmJIT) Flush(start, end uint64) {
	j.epoch++
	j.Stats.Flushes++
	if end == 0 || end <= start || (end-1)>>12-start>>12 >= 16 {
		j.Stats.FullFlushes++
	}
	j.host.Call("flush", uint32(start), uint32(start>>32), uint32(end), uint32(end>>32))
}

// written hears of the interpreter's stores to page.
func (j *WasmJIT) written(page []byte) bool {
	hp := uint64(uintptr(unsafe.Pointer(&page[0]))-uintptr(unsafe.Pointer(&j.mmu.ram[0]))) >> 12
	pg := j.pages[hp]
	if pg == nil || pg.loose {
		return false
	}
	j.Stats.Loosened++
	pg.loose, pg.stale = true, true
	if pg.code {
		j.host.Call("unprotect", uint32(hp))
	}
	j.forgetCode()
	return false
}

func (j *WasmJIT) u64(at uint64) uint64 {
	if m := j.mmu.mirror; m != nil {
		m.Touch(at, 8, false)
	}
	return le.Uint64(j.mmu.ram[at:])
}

// Miss runs, for cpu_run, what the runtime's run could not, which says
// why: it puts the block at the pc in the jump cache, or has the
// interpreter run from the pc. It returns an event of kw_run, or -1 for run
// to go on.
// since adds the milliseconds since began to *ms, if the JIT is timed.
func (j *WasmJIT) since(began time.Time, ms *float64) {
	if j.Timed {
		*ms += float64(time.Since(began).Microseconds()) / 1000
	}
}

func (j *WasmJIT) now() time.Time {
	if j.Timed {
		return time.Now()
	}
	return time.Time{}
}

func (j *WasmJIT) Miss(cpu, regs uint32, why int) int {
	defer j.since(j.now(), &j.Stats.MissMS)
	j.Stats.Misses++
	j.Stats.Why[min(-why, 4)]++
	phys, pgd := j.u64(uint64(cpu)+cpuPhysBase), j.u64(uint64(cpu)+cpuPGD)
	if phys != j.physBase || pgd != j.pgd {
		j.physBase, j.pgd = phys, pgd
		j.epoch++
		j.Stats.Spaces++
	}
	j.mmu.physBase, j.mmu.pgd = phys, pgd
	budget := j.u64(uint64(cpu) + cpuBudget)
	pc := j.u64(uint64(regs) + regPC)
	interp := func(limit uint64, inst uint32) int {
		j.Stats.Interpreted++
		if inst != 0 {
			j.Stats.Untranslated[inst]++
		}
		before := budget
		began := j.now()
		j.ref.monitor = j.host.Monitor()
		ev := j.ref.Run(cpu, regs, max(limit, 1))
		j.host.SetMonitor(j.ref.monitor)
		j.since(began, &j.Stats.InterpMS)
		left := j.u64(uint64(cpu) + cpuBudget)
		j.Stats.Steps += before - left
		if ev != 0 || left == 0 {
			return ev
		}
		return -1
	}
	if budget == 0 || pc&3 != 0 {
		return interp(1, 0)
	}
	ppn, ok := j.mmu.walk(pc, pteV|pteX|pteU|pteA)
	if !ok {
		return interp(1, 0)
	}
	hp := phys>>12 + ppn
	began := j.now()
	pg := j.page(hp, ppn)
	j.since(began, &j.Stats.PageMS)
	j.host.Call("xput", uint32(pc), uint32(pc>>32), uint32(hp))
	off := pc & 0xfff
	switch why {
	case runShort:
		return interp(budget, 0)
	case runStep:
		return interp(1, 0)
	}
	b := pg.blocks[uint16(off)]
	if b == nil {
		if j.visits[hp<<12|off]++; j.visits[hp<<12|off] < j.Hot {
			// Cold: the interpreter runs on until it reaches code that
			// is translated or about to be.
			j.ref.stop = j.stopAt
			defer func() { j.ref.stop = nil }()
			return interp(min(budget, coldRun), 0)
		}
		j.translate(pg, hp, off)
		b = pg.blocks[uint16(off)]
	}
	if b.n == 0 {
		return interp(min(uint64(b.steps), budget), le.Uint32(pg.was[off:]))
	}
	if budget < uint64(b.n) {
		return interp(budget, 0)
	}
	j.host.Call("jcput", uint32(pc), uint32(pc>>32), uint32(b.idx))
	return -1
}

// stopAt says whether the interpreter, running cold code, should stop at
// pc: a block is translated there, or is now to be.
func (j *WasmJIT) stopAt(pc uint64) bool {
	page := j.ref.UserPage(pc, accExec)
	if page == nil {
		return false
	}
	hp := uint64(uintptr(unsafe.Pointer(&page[0]))-uintptr(unsafe.Pointer(&j.mmu.ram[0]))) >> 12
	if pg := j.pages[hp]; pg != nil {
		if b := pg.blocks[uint16(pc&0xfff)]; b != nil {
			return b.n > 0
		}
	}
	key := hp<<12 | pc&0xfff
	j.visits[key]++
	return j.visits[key] >= j.Hot
}

// page returns what is known of page hp, which the guest has at ppn, with
// its blocks compared with its contents if they may differ.
func (j *WasmJIT) page(hp, ppn uint64) *wpage {
	pg := j.pages[hp]
	if pg == nil {
		pg = &wpage{was: bytes.Clone(j.mmu.pageBytes(ppn)), blocks: map[uint16]*wblock{}, checked: j.epoch}
		j.pages[hp] = pg
		return pg
	}
	if pg.checked != j.epoch || pg.stale {
		j.Stats.Compares++
		if now := j.mmu.pageBytes(ppn); !bytes.Equal(now, pg.was) {
			j.revalidate(pg, hp, now)
		}
		pg.checked, pg.stale = j.epoch, false
	}
	if pg.loose {
		pg.loose = false
		if pg.code {
			j.host.Call("protect", uint32(hp))
		}
	}
	return pg
}

// revalidate drops the blocks that the page's new contents change.
func (j *WasmJIT) revalidate(pg *wpage, hp uint64, now []byte) {
	j.Stats.Changed++
	for off, b := range pg.blocks {
		from := int(off)
		to := min(from+4*max(b.n, b.steps, 1), 4096)
		if !bytes.Equal(now[from:to], pg.was[from:to]) {
			delete(pg.blocks, off)
			if b.n > 0 {
				j.host.Call("bput", bkey(hp, uint64(off)), ^uint32(0))
			}
		}
	}
	copy(pg.was, now)
	j.forgetCode()
}

// maxTable is how many functions the table holds before the JIT starts
// again.
const maxTable = 1 << 20

// translate makes the block at offset start of page hp, and those of the
// page that it branches to, as one module.
func (j *WasmJIT) translate(pg *wpage, hp, start uint64) {
	defer j.since(j.now(), &j.Stats.TranslateMS)
	queue := []uint64{start}
	var funcs []wasmFunc
	var made []*wblock
	for len(queue) > 0 && len(funcs) < 32 {
		off := queue[0]
		queue = queue[1:]
		if pg.blocks[uint16(off)] != nil {
			continue
		}
		f, n, targets := translateWasm(pg.was, off, j.isa, 0)
		b := &wblock{n: n}
		pg.blocks[uint16(off)] = b
		if n == 0 {
			b.steps = untranslated(pg.was, off, j.isa)
			continue
		}
		funcs = append(funcs, f)
		made = append(made, b)
		j.Stats.Insts += uint64(n)
		queue = append(queue, targets...)
	}
	if len(funcs) == 0 {
		return
	}
	if j.next+len(funcs) > maxTable || j.hashed+len(funcs) > wjBHN*3/4 {
		// Start again, with what was just made.
		old := pg.blocks
		j.reset()
		pg.blocks, pg.code = map[uint16]*wblock{}, false
		for off, b := range old {
			if b.n == 0 || slices.Contains(made, b) {
				pg.blocks[off] = b
			}
		}
		j.pages[hp] = pg
	}
	base := j.next
	j.next += len(funcs)
	mod := wasmModule(funcs)
	loading := j.now()
	j.host.Load(mod, base, len(funcs))
	j.since(loading, &j.Stats.LoadMS)
	j.Stats.Modules++
	j.Stats.Blocks += uint64(len(funcs))
	for k, b := range made {
		b.idx = base + k
	}
	for off, b := range pg.blocks {
		if b.n > 0 && b.idx >= base {
			j.host.Call("bput", bkey(hp, uint64(off)), uint32(b.idx))
			j.hashed++
		}
	}
	if !pg.code {
		pg.code = true
		j.host.Call("protect", uint32(hp))
	}
}

// untranslated counts the instructions from offset off of the page that the
// translator does not take, up to 32.
func untranslated(page []byte, off uint64, isa uint64) int {
	n := 0
	for at := off; at < 4096 && n < 32; at += 4 {
		if n > 0 && wasmTranslates(page, at, isa) {
			break
		}
		n++
	}
	return n
}

// wasmModule makes a module of blocks' functions, exported as b0, b1, ...
func wasmModule(funcs []wasmFunc) []byte {
	var m w.Module
	tBlock := m.Type([]byte{w.I32, w.I64}, []byte{w.I32})
	tFill := m.Type([]byte{w.I64, w.I32, w.I32}, []byte{w.I32})
	m.ImportMemory("env", "memory", 0)
	m.ImportMemory("env", "jit", WasmJITPages)
	m.ImportFunc("rt", "fill", tFill)
	for k, f := range funcs {
		m.Export("b"+strconv.Itoa(k), w.KindFunc, m.Func(tBlock, f.locals, f.code))
	}
	return m.Bytes()
}
