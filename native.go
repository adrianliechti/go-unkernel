//go:build arm64 || amd64

package roomette

import (
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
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

	// For a guest with several CPUs, whose translators have to hear of
	// each other (siblings).
	others *siblings
	id     int
	// g is held by whoever calls the CPU's translators: the CPU while it
	// runs guest code, the kernel's calls for it, and another CPU that
	// answers for it what it was asked while it does neither.
	g     sync.Mutex
	irq   atomic.Uint64 // where the kernel keeps the CPU's interrupts
	asked atomic.Bool   // asks is not empty
	inbox sync.Mutex
	asks  []ask
	// The pages whose word has a bit of this CPU's that the CPU takes
	// away itself: the pages that its translators got an entry to store
	// through, by translator, and those that its interpreters stored into.
	opened  [2][]uint32
	touched []uint32
	// What the CPU asked of the others: to stop storing, to look at
	// their code again, how often it had one leave the guest's code for
	// it, and how often it had them all wait.
	shuts, looks, kicks, alones uint64
}

func nativeAvailable() bool { return a64.Available() }

// siblings are the CPUs of one guest, each with translators of its own,
// which run the guest's code at the same time. A translator keeps code from
// a page of the guest's memory for as long as it hears of every store into
// the page, and translated code stores into pages without anyone's hearing
// of it. So each page has a word that says what the CPUs do with it, and
// two things that it never says of two CPUs at once:
//
//   - tight: the CPU runs code that it made from the page without a look
//     at what the page has now.
//   - open: the CPU's translated code has an entry to store into the page
//     through, and nobody hears of those stores.
//
// A CPU sets its own bit and then looks at the others', so that of two CPUs
// which set one each at least one sees the other's. A CPU that finds a bit
// in its way asks the other CPU to take it back (ask): to store through its
// translators again, or to compare its code with the page before it runs
// the code again. It goes on when that is done, so a CPU that has one of
// the two never finds the page changing under it for longer than the block
// lasts that it is in.
//
// What a CPU is asked, it does between two blocks of the guest's code: an
// ask raises an interrupt that the kernel ignores, which translated code
// leaves for. A CPU that runs no guest code has the asking CPU do it in its
// place. Either way one goroutine at a time is in a CPU's translators: who
// holds the CPU's lock.
//
// The interpreters store one instruction at a time, and say so before the
// store. They look for tight CPUs after the instruction (settle), which is
// soon enough: a CPU that looked at the page before the store is one that
// was in the middle of a block when the store came.
type siblings struct {
	base  uintptr // where the host has the guest's memory
	ram   []byte
	cpus  atomic.Pointer[[]*native] // all of them
	pages []atomic.Uint64           // by page of the guest's memory
	done  <-chan struct{}           // closed when the guest ends
	// lone is held by the CPU that runs alone (alone), and by one that
	// joins; alone says that one waits to.
	lone  sync.Mutex
	alone atomic.Int32
}

// The bits of a page's word: 16 of each kind, one for each CPU.
const (
	tightBits = 0  // the CPU runs its code from the page as it is
	fastBits  = 16 // the CPU's translated AArch64 code stores into the page
	x86Bits   = 32 // its translated x86-64 code does
	refBits   = 48 // its interpreters stored into the page, and it has not looked yet who has to know
)

// The entries of native.opened.
const (
	openFast = iota
	openX86
)

// kick is the interrupt that has a CPU leave the guest's code for what it
// was asked: one that CPUs of the kernel send each other to wake up, and
// that means nothing else to the kernel (IPI_KICK).
const kick = 1 << 27

// An ask is what one CPU wants of another for a page.
type ask struct {
	page uint32
	shut bool          // no entry to store through; otherwise: look at the code again
	done chan struct{} // closed when it is so
}

func newSiblings(ram []byte, done <-chan struct{}) *siblings {
	s := &siblings{base: uintptr(unsafe.Pointer(&ram[0])), ram: ram, pages: make([]atomic.Uint64, len(ram)>>12), done: done}
	s.cpus.Store(&[]*native{})
	return s
}

func (s *siblings) index(page []byte) uint32 {
	return uint32((uintptr(unsafe.Pointer(&page[0])) - s.base) >> 12)
}

func (s *siblings) page(i uint32) []byte { return s.ram[uint64(i)<<12:][:1<<12] }

// join makes n one of the CPUs.
func (s *siblings) join(n *native) {
	if n.fast == nil {
		return // no translators, and so none anywhere
	}
	s.lone.Lock()
	defer s.lone.Unlock()
	cpus := *s.cpus.Load()
	n.others, n.id = s, len(cpus)
	n.fast.Watch(func(page []byte) {
		n.x86.Shut(page)
		n.keeping(page, x86Bits)
	}, n.said, func() { n.closed(openFast, fastBits) })
	n.x86.Watch(func(page []byte) bool {
		n.storing(page, openX86, x86Bits)
		return false
	}, func(page []byte) {
		n.fast.Shut(page)
		n.keeping(page, fastBits)
	}, func() { n.closed(openX86, x86Bits) }, n.settle)
	// The interpreters of both guests store through one memory, which
	// tells the AArch64 translator itself.
	n.ref.SetForeign(func(page []byte) bool {
		n.x86.Stored(page)
		n.touching(page)
		return false
	})
	n.ref.Settled(n.settle)
	n.fast.SetForeign(func(page []byte) bool {
		if n.x86.Stored(page) {
			return true
		}
		n.storing(page, openFast, fastBits)
		return false
	})
	n.ref.Space().OnAlone(n.alone)
	cpus = append(slices.Clone(cpus), n)
	s.cpus.Store(&cpus)
}

// enter begins a stretch of the guest's code on the CPU whose state is at
// cpu, or a call of the kernel for the CPU's translators (cpu is 0 then).
func (n *native) enter(cpu uint64) {
	s := n.others
	if s == nil {
		return
	}
	if cpu != 0 && n.irq.Load() == 0 {
		n.irq.Store(n.irqWord(cpu))
	}
	// A CPU that waits to run alone has the others out of the guest's
	// code sooner if none begins.
	if s.alone.Load() != 0 {
		s.lone.Lock()
		s.lone.Unlock()
	}
	n.g.Lock()
	n.serve()
}

// leave ends what enter began.
func (n *native) leave() {
	if n.others == nil {
		return
	}
	n.settle()
	n.release()
}

// release gives the CPU's lock up. Whoever holds it does what the CPU was
// asked meanwhile, and so does whoever finds, having given it up, that
// nobody else has taken it since: an ask that found the lock held is not
// left over.
func (n *native) release() {
	for {
		n.g.Unlock()
		if !n.asked.Load() || !n.g.TryLock() {
			return
		}
		n.serve()
	}
}

// serve does what the CPU was asked. Its caller holds the CPU's lock.
func (n *native) serve() {
	s := n.others
	for n.asked.Load() {
		n.inbox.Lock()
		asks := n.asks
		n.asks = nil
		n.asked.Store(false)
		n.inbox.Unlock()
		for _, a := range asks {
			page, word := s.page(a.page), &s.pages[a.page]
			if a.shut {
				n.fast.Shut(page)
				n.x86.Shut(page)
				word.And(^(1<<(fastBits+n.id) | 1<<(x86Bits+n.id)))
			} else {
				n.fast.Stored(page)
				n.x86.Stored(page)
				word.And(^(1 << (tightBits + n.id)))
			}
			close(a.done)
		}
	}
}

// ask has each CPU of a set take back what it does with a page: its
// entries to store through, or its code as it is. It returns when they all
// have. Meanwhile the CPU's own translators are the others' to call, and
// what the CPU does with the page itself may have been taken back: the
// caller looks at the page's word again.
func (n *native) ask(set uint64, page uint32, shut bool) {
	s := n.others
	n.release()
	if shut {
		n.shuts++
	} else {
		n.looks++
	}
	var wait [MaxCPUs]chan struct{}
	waits := wait[:0]
	for _, o := range *s.cpus.Load() {
		if o == n || set&(1<<o.id) == 0 {
			continue
		}
		done := make(chan struct{})
		o.inbox.Lock()
		o.asks = append(o.asks, ask{page: page, shut: shut, done: done})
		o.asked.Store(true)
		o.inbox.Unlock()
		if o.g.TryLock() {
			o.serve()
			o.release()
			continue
		}
		// Whoever holds the lock sees the ask before it lets go; the
		// CPU itself may be far from that.
		o.kick()
		n.kicks++
		waits = append(waits, done)
	}
	for _, done := range waits {
		select {
		case <-done:
		case <-s.done:
			runtime.Goexit()
		}
	}
	n.g.Lock()
	n.serve()
}

// kick has the CPU leave the guest's code soon, if it runs any.
func (n *native) kick() {
	if word := n.irq.Load(); word != 0 && word%4 == 0 && word <= uint64(len(n.ram))-4 {
		atomic.OrUint32((*uint32)(unsafe.Pointer(&n.ram[word])), kick)
	}
}

// besides is the bits of one kind in a page's word, but for the CPU's own.
func (n *native) besides(word uint64, kind int) uint64 {
	return word >> kind & (1<<MaxCPUs - 1) &^ (1 << n.id)
}

// storing is for a page that one of the CPU's translators is about to give
// its code an entry to store through: no other CPU runs code from the page
// as it found it, once storing returns.
func (n *native) storing(page []byte, list, kind int) {
	s := n.others
	i := s.index(page)
	word, mine := &s.pages[i], uint64(1)<<(kind+n.id)
	for {
		old := word.Or(mine)
		if old&mine == 0 {
			n.opened[list] = append(n.opened[list], i)
		}
		tight := n.besides(old, tightBits)
		if tight == 0 {
			return
		}
		n.ask(tight, i, false)
	}
}

// keeping is for a page that one of the CPU's translators is about to keep
// code from as it is, or to compare with the code that it kept: no other
// CPU stores into the page unheard, once keeping returns, and neither does
// this CPU's other translator, whose bits are of the kind that is given.
func (n *native) keeping(page []byte, other int) {
	s := n.others
	i := s.index(page)
	word := &s.pages[i]
	if own := uint64(1) << (other + n.id); word.Load()&own != 0 {
		word.And(^own)
	}
	for {
		old := word.Or(1 << (tightBits + n.id))
		open := n.besides(old, fastBits) | n.besides(old, x86Bits)
		if open == 0 {
			return
		}
		n.ask(open, i, true)
	}
}

// said is for a page that the guest says has new code, on this CPU: the
// others look at theirs again, and so does the translator of the other
// guest.
func (n *native) said(page []byte) {
	s := n.others
	n.x86.Stored(page)
	i := s.index(page)
	if tight := n.besides(s.pages[i].Load(), tightBits); tight != 0 {
		n.ask(tight, i, false)
	}
}

// closed is for a translator that has no entry left to store through.
func (n *native) closed(list, kind int) {
	s := n.others
	mine := ^(uint64(1) << (kind + n.id))
	for _, i := range n.opened[list] {
		s.pages[i].And(mine)
	}
	n.opened[list] = n.opened[list][:0]
}

// touching is for a page that one of the CPU's interpreters is about to
// store into.
func (n *native) touching(page []byte) {
	s := n.others
	i := s.index(page)
	if mine := uint64(1) << (refBits + n.id); s.pages[i].Or(mine)&mine == 0 {
		n.touched = append(n.touched, i)
	}
}

// settle is for the end of an instruction that one of the CPU's
// interpreters ran: the CPUs that run code from a page which it stored into
// look at their code again.
func (n *native) settle() {
	s := n.others
	for len(n.touched) > 0 {
		i := n.touched[len(n.touched)-1]
		n.touched = n.touched[:len(n.touched)-1]
		old := s.pages[i].And(^(uint64(1) << (refBits + n.id)))
		if tight := n.besides(old, tightBits); tight != 0 {
			n.ask(tight, i, false)
		}
	}
}

// alone runs f while no other CPU runs the guest's code: for an
// instruction that is to be atomic and that the host has none for.
func (n *native) alone(f func()) {
	s := n.others
	n.release()
	n.alones++
	s.alone.Add(1)
	s.lone.Lock()
	cpus := *s.cpus.Load()
	for _, o := range cpus {
		if !o.g.TryLock() {
			o.kick()
			o.g.Lock()
		}
	}
	n.serve()
	f()
	s.alone.Add(-1)
	for _, o := range cpus {
		if o != n {
			o.release()
		}
	}
	s.lone.Unlock()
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
		if n.others != nil {
			fmt.Fprintf(os.Stderr, "native: CPU %d asked the others %d times to store through their translators and %d times to look at their code again, which %d times had one leave the guest's code; it ran alone %d times\n",
				n.id, n.shuts, n.looks, n.kicks, n.alones)
		}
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
	n.enter(0)
	n.ref.Flush(start, end)
	n.x86.Flush(start, end)
	n.leave()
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
	n.enter(0)
	mask = n.ref.SetISA(mask)
	n.fullISA = a64.Translates(mask)
	n.leave()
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
