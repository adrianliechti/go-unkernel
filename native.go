//go:build arm64 || amd64

package roomette

import (
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/adrianliechti/roomette/internal/a64"
	"github.com/adrianliechti/roomette/internal/x64"
)

// Both execution paths use the register frame and event record owned by Linux.
type native struct {
	ram     []byte
	fast    *a64.Engine
	ref     *a64.Interpreter
	x86     *x64.CPU
	fullISA bool
	steps   uint64
	timed   bool
	guest   time.Duration
	began   time.Time

	// For a guest with several CPUs: the others, and what keeps the
	// kernel's calls for this CPU's translators and the other CPUs' calls
	// apart.
	others *siblings
	mu     sync.Mutex
}

func nativeAvailable() bool { return a64.Available() }

// siblings are the CPUs of one guest, each with translators of its own. A
// translator keeps code from a page of the guest's memory for as long as
// it hears of every store into the page, and a CPU's translated code
// stores into pages without anyone's hearing of it. So a page takes such
// stores of a CPU only while no other CPU has code from it:
//
//   - A CPU that starts to keep code from a page has the others store into
//     it through their translators again (noted).
//   - A CPU that is to store into a page through its translators asks the
//     others whether they have code from it (elsewhere). They look at that
//     code again before they run it, and the store is the interpreter's to
//     make: the others hear of each one.
//
// Guest code runs on one CPU at a time, and only that CPU calls another's
// translators. The kernel calls a CPU's translators too, from its own
// goroutine and at any time: each CPU has a lock for the two.
type siblings struct {
	base uintptr                   // where the host has the guest's memory
	cpus atomic.Pointer[[]*native] // all of them
	code pageSet                   // pages that a CPU has code from, or had
	open pageSet                   // pages that a CPU's translated code may store into
}

// A pageSet has pages of the guest's memory, by where they are in it.
type pageSet []uint64

func (p pageSet) has(i uintptr) bool { return p[i>>6]&(1<<(i&63)) != 0 }
func (p pageSet) add(i uintptr)      { p[i>>6] |= 1 << (i & 63) }
func (p pageSet) remove(i uintptr)   { p[i>>6] &^= 1 << (i & 63) }

func newSiblings(ram []byte) *siblings {
	words := (len(ram)>>12 + 63) >> 6
	s := &siblings{base: uintptr(unsafe.Pointer(&ram[0])), code: make(pageSet, words), open: make(pageSet, words)}
	s.cpus.Store(&[]*native{})
	return s
}

func (s *siblings) index(page []byte) uintptr {
	return (uintptr(unsafe.Pointer(&page[0])) - s.base) >> 12
}

// join makes n one of the CPUs. One CPU at a time joins.
func (s *siblings) join(n *native) {
	if n.fast == nil {
		return // no translators, and so none anywhere
	}
	n.others = s
	n.fast.Watch(n.noted, n.said)
	n.x86.Watch(n.elsewhere, n.noted)
	n.ref.SetForeign(func(page []byte) bool {
		here := n.x86.Stored(page)
		return n.elsewhere(page) || here
	})
	cpus := append(slices.Clone(*s.cpus.Load()), n)
	s.cpus.Store(&cpus)
}

// elsewhere tells the other CPUs of a store into a page, and reports
// whether one of them has code from the page.
func (n *native) elsewhere(page []byte) bool {
	s := n.others
	i := s.index(page)
	has := false
	if s.code.has(i) {
		for _, o := range *s.cpus.Load() {
			if o != n && o.stored(page) {
				has = true
			}
		}
	}
	if !has {
		s.open.add(i)
	}
	return has
}

// noted is for a page that one of the CPU's translators starts to keep
// code from.
func (n *native) noted(page []byte) {
	s := n.others
	i := s.index(page)
	s.code.add(i)
	if !s.open.has(i) {
		return
	}
	s.open.remove(i)
	for _, o := range *s.cpus.Load() {
		if o != n {
			o.mu.Lock()
			o.fast.Shut(page)
			o.x86.Shut(page)
			o.mu.Unlock()
		}
	}
}

// said is for a page that the guest says has new code, on this CPU: the
// others have to know as well.
func (n *native) said(page []byte) {
	s := n.others
	if !s.code.has(s.index(page)) {
		return
	}
	for _, o := range *s.cpus.Load() {
		if o != n {
			o.stored(page)
		}
	}
}

// stored tells the CPU's translators of a store into a page on another
// CPU, or of new code there, and reports whether they have code from it.
func (n *native) stored(page []byte) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	arm := n.fast.Stored(page)
	return n.x86.Stored(page) || arm
}

// own begins a call of the kernel for the CPU's translators, and returns
// what ends it.
func (n *native) own() func() {
	if n.others == nil {
		return func() {}
	}
	n.mu.Lock()
	return n.mu.Unlock
}

func newTier(ram []byte) (*native, error) {
	n := &native{ram: ram, fullISA: true, timed: os.Getenv("ROOMETTE_NATIVE_STATS") != "", began: time.Now()}
	if os.Getenv("ROOMETTE_NATIVE") != "0" && nativeAvailable() {
		size := a64.CodeSize
		if mib, err := strconv.Atoi(os.Getenv("ROOMETTE_NATIVE_CODE")); err == nil {
			size = mib << 20
		}
		var err error
		n.fast, err = a64.New(ram, size)
		if err != nil {
			return nil, err
		}
		n.fast.Timed = n.timed
		if os.Getenv("ROOMETTE_NATIVE_STATS") == "2" {
			n.fast.Stats.StepWords = map[uint32]uint64{}
		}
	}
	n.ref = a64.NewInterpreter(ram, n.fast)
	n.x86 = x64.New(ram, n.ref.Space())
	if n.fast != nil {
		n.x86.EnableNative()
		n.x86.Timed(n.timed, os.Getenv("ROOMETTE_NATIVE_STATS") == "2")
		n.ref.SetForeign(n.x86.Stored)
	}
	return n, nil
}

func (n *native) close() {
	if n.timed {
		reportX64(n.x86.Translated())
	}
	n.x86.Close()
	if n.fast != nil {
		if n.timed {
			reportNative(n.fast)
		}
		n.fast.Close()
	}
	if n.timed {
		if n.x86.NativeInstructions != 0 {
			fmt.Fprintf(os.Stderr, "native: %d x86-64 instructions in translated blocks\n", n.x86.NativeInstructions)
		}
		fmt.Fprintf(os.Stderr, "native: %d interpreted instructions, %.2f s in guest execution, %.2f s in kernel and host\n", n.steps, n.guest.Seconds(), (time.Since(n.began) - n.guest).Seconds())
	}
}

func (n *native) runX64(cpu, regs uint64) uint64 {
	if !n.timed {
		return n.x86.Run(cpu, regs)
	}
	start := time.Now()
	b := n.ram[cpu+24:]
	budget := binary.LittleEndian.Uint64(b)
	before := n.x86.NativeInstructions
	ev := n.x86.Run(cpu, regs)
	n.steps += budget - binary.LittleEndian.Uint64(b) - (n.x86.NativeInstructions - before)
	n.guest += time.Since(start)
	return ev
}

// irqWord is where the kernel keeps the interrupts that are pending for the
// CPU whose state is at cpu, or 0.
func (n *native) irqWord(cpu uint64) uint64 {
	return binary.LittleEndian.Uint64(n.ram[cpu+16:])
}

// pending says whether the word at an address has an interrupt, as the
// guest CPUs look at it before they run an instruction.
func (n *native) pending(word uint64) bool {
	return word != 0 && atomic.LoadUint32((*uint32)(unsafe.Pointer(&n.ram[word:][:4][0]))) != 0
}

// interrupted is what a guest CPU reports that found an interrupt pending
// before it ran an instruction: the event, in the CPU's state too.
func (n *native) interrupted(cpu uint64) uint64 {
	const interrupt = 6
	event := n.ram[cpu+40:][:24]
	clear(event)
	binary.LittleEndian.PutUint32(event, interrupt)
	return interrupt
}

// flush tells both guests' translators that the kernel changed mappings.
func (n *native) flush(start, end uint64) {
	defer n.own()()
	n.ref.Flush(start, end)
	n.x86.Flush(start, end)
}

// reportX64 prints what the translator of x86-64 guests counted.
func reportX64(s *x64.Stats) {
	if s == nil || s.Blocks == 0 && s.Untranslated == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "native: x86-64: %d blocks of %d instructions in %d bytes, %d not translated; %d entries, %d misses (%d filled), %d links, %d resets\n",
		s.Blocks, s.Insts, s.Bytes, s.Untranslated, s.Enters, s.Misses, s.Fills, s.Links, s.Resets-1)
	fmt.Fprintf(os.Stderr, "native: x86-64: interpreter exits: %d at a block's start, %d budget, %d inside a block, %d for an access (%d of them for two pages with one place in the table); %d flushes (%d full), %d finds, %d pages compared, %d loosened, %d changed, %d blocks dropped, %d unlinked\n",
		s.Why[0], s.Why[1], s.Why[2], s.Why[3], s.Turns, s.Flushes, s.FullFlushes, s.Finds, s.Compares, s.Loosened, s.Changed, s.Drops, s.Unlinks)
	fmt.Fprintf(os.Stderr, "native: x86-64: %.2f s in and around translated code, %.2f s of it making blocks\n", s.Code.Seconds(), s.Translating.Seconds())
	type step struct {
		name string
		n    uint64
	}
	var steps []step
	for name, n := range s.Steps {
		steps = append(steps, step{name, n})
	}
	sort.Slice(steps, func(i, j int) bool { return steps[i].n > steps[j].n })
	for _, st := range steps[:min(len(steps), 40)] {
		fmt.Fprintf(os.Stderr, "native: x86-64: %10d times to the interpreter for %s\n", st.n, st.name)
	}
}

func (n *native) setISA(mask uint64) uint64 {
	defer n.own()()
	mask = n.ref.SetISA(mask)
	n.fullISA = a64.Translates(mask)
	return mask
}

func (n *native) run(cpu, regs uint64) uint64 {
	if n.timed {
		start := time.Now()
		defer func() { n.guest += time.Since(start) }()
	}
	c := n.ram[cpu:][:64]
	budget := func() uint64 { return binary.LittleEndian.Uint64(c[24:]) }
	irq := binary.LittleEndian.Uint64(c[16:])
	for {
		limit := budget()
		if n.fast != nil && n.fullISA && limit != 0 && limit <= 1<<63-1 && (irq == 0 || binary.LittleEndian.Uint32(n.ram[irq:]) == 0) {
			steps, event := n.fast.Run(cpu, regs, false)
			if event >= 0 {
				return uint64(event)
			}
			limit = steps
		}
		before := budget()
		event := n.ref.Run(cpu, regs, limit)
		n.steps += before - budget()
		if event != 0 || budget() == 0 {
			return uint64(event)
		}
	}
}
