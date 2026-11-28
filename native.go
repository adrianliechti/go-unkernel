package unkernel

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"time"
)

// Run translates guest user code straight to the host's machine code
// (internal/a64). kwemu, the emulator in the kernel, stays as the exact
// reference: it gets every instruction that has no translation and every
// access that the translated code cannot complete, one instruction at a time.
//
// The kernel reaches kwemu through a few exported functions (kw_emu.h). Run
// has them ask the host first (wasm.Options.Hooks): kw_run, which runs user
// code until it has an event for the kernel, and the functions that change
// what translated code may assume about an address space.

// declined is what kw_run's hook answers when kwemu is to run.
const declined = ^uint64(0)

// The fields of struct kw_cpu and the events of kw_run (kw_emu.h, ABI 3 and 4).
const (
	cpuPhysBase = 0
	cpuPGD      = 8
	cpuIRQ      = 16
	cpuBudget   = 24
	cpuICount   = 32

	evBudget = 0
)

// nativeWanted says whether Run translates guest code itself, which it does
// wherever it has a translator for the host. UNKERNEL_NATIVE=0 leaves all of
// it to kwemu's interpreter instead: many times slower, and the reference
// that the tests compare the translators with.
func nativeWanted() bool {
	return os.Getenv("UNKERNEL_NATIVE") != "0" && nativeAvailable()
}

// native is the host's side of kw_run.
type native struct {
	m      *machine
	ram    []byte // the guest's memory
	nested bool   // kwemu is running: its kw_run does not ask again
	engine nativeEngine

	steps, declined uint64
	timed           bool          // UNKERNEL_NATIVE_STATS: measure the two below
	began           time.Time     // when the tier was set up
	guest           time.Duration // spent in kw_run: translated code and kwemu
}

// A nativeEngine runs guest code. It is nil where the host has none.
type nativeEngine interface {
	// run executes user code and reports what to do next. fresh says
	// that the kernel called kw_run for it.
	run(cpu, regs uint32, fresh bool) nativeExit
	setPGD(pgd uint64)
	flush(start, end uint64) // end 0: everything
	// stale says, once, that guest code changed without kwemu's
	// hearing of it: kwemu has to look at what it decoded again before
	// it runs anything.
	stale() bool
	close()
}

type nativeExit struct {
	kind  uint32 // exitEvent, exitStep, exitDecline
	event uint32
	steps uint64 // exitStep: instructions for kwemu to run from regs.pc
}

const (
	exitEvent   = iota // return event to the kernel
	exitStep           // let kwemu run `steps` instructions, then go on
	exitDecline        // let kwemu take over this call of kw_run
)

// newTier makes the host's side of kw_run for a guest with memory ram.
func newTier(m *machine, ram []byte) (*native, error) {
	n := &native{m: m, ram: ram, timed: os.Getenv("UNKERNEL_NATIVE_STATS") != "", began: time.Now()}
	if n.engine = newNativeEngine(n); n.engine == nil {
		return nil, errors.New("no engine for this host")
	}
	return n, nil
}

func (n *native) close() {
	if n == nil {
		return
	}
	if n.engine != nil {
		n.engine.close()
	}
	if n.timed {
		total := time.Since(n.began)
		fmt.Fprintf(os.Stderr, "native: %d instructions stepped by kwemu, %d calls declined\n", n.steps, n.declined)
		fmt.Fprintf(os.Stderr, "native: %.2f s in guest user code, %.2f s in the kernel and the host\n", n.guest.Seconds(), (total - n.guest).Seconds())
	}
}

func (n *native) u64(addr uint32) uint64      { return binary.LittleEndian.Uint64(n.ram[addr:]) }
func (n *native) put64(addr uint32, v uint64) { binary.LittleEndian.PutUint64(n.ram[addr:], v) }

// user is kw_run: the event for the kernel, or declined if kwemu is to run
// instead, which it is whenever the host itself called kw_run for kwemu.
func (n *native) user(cpu, regs uint32, kwemu func(cpu, regs uint32) uint32) uint64 {
	if n.nested {
		return declined
	}
	if !n.timed {
		return n.run(cpu, regs, kwemu)
	}
	start := time.Now()
	v := n.run(cpu, regs, kwemu)
	n.guest += time.Since(start)
	return v
}

// run alternates between the engine and kwemu until one of them has an
// event for the kernel.
func (n *native) run(cpu, regs uint32, kwemu func(cpu, regs uint32) uint32) uint64 {
	// kwemu reports a pending interrupt and a spent budget itself.
	if irq := uint32(n.u64(cpu + cpuIRQ)); n.u64(cpu+cpuBudget) == 0 || irq != 0 && binary.LittleEndian.Uint32(n.ram[irq:]) != 0 {
		n.declined++
		return declined
	}
	for fresh := true; ; fresh = false {
		exit := n.engine.run(cpu, regs, fresh)
		switch exit.kind {
		case exitEvent:
			return uint64(exit.event)
		case exitDecline:
			n.declined++
			return declined
		}
		// kwemu runs exactly the instructions asked for, or fewer if one
		// of them has an event. Its budget is what stops it.
		budget := n.u64(cpu + cpuBudget)
		steps := min(exit.steps, budget)
		n.put64(cpu+cpuBudget, steps)
		n.nested = true
		event := kwemu(cpu, regs)
		n.nested = false
		left := n.u64(cpu + cpuBudget)
		n.steps += steps - left
		budget -= steps - left
		n.put64(cpu+cpuBudget, budget)
		if event != evBudget || budget == 0 {
			return uint64(event)
		}
	}
}
