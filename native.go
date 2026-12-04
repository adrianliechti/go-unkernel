//go:build arm64 || amd64

package roomette

import (
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"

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
}

func nativeAvailable() bool { return a64.Available() }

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

func (n *native) runX64(cpu, regs uint32) uint64 {
	if !n.timed {
		return n.x86.Run(cpu, regs)
	}
	start := time.Now()
	b := n.ram[uint64(cpu)+24:]
	budget := binary.LittleEndian.Uint64(b)
	before := n.x86.NativeInstructions
	ev := n.x86.Run(cpu, regs)
	n.steps += budget - binary.LittleEndian.Uint64(b) - (n.x86.NativeInstructions - before)
	n.guest += time.Since(start)
	return ev
}

// flush tells both guests' translators that the kernel changed mappings.
func (n *native) flush(start, end uint64) {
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
	mask = n.ref.SetISA(mask)
	n.fullISA = a64.Translates(mask)
	return mask
}

func (n *native) run(cpu, regs uint32) uint64 {
	if n.timed {
		start := time.Now()
		defer func() { n.guest += time.Since(start) }()
	}
	c := n.ram[uint64(cpu):][:64]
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
