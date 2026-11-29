//go:build arm64 || amd64

package unkernel

import (
	"fmt"
	"os"
	"sort"
	"strconv"

	"github.com/adrianliechti/go-unkernel/internal/a64"
)

// On AArch64 and x86-64 hosts the guest's user code is translated to host
// code (internal/a64).
type a64Engine struct{ e *a64.Engine }

func nativeAvailable() bool { return a64.Available() }

func newNativeEngine(n *native) nativeEngine {
	// UNKERNEL_NATIVE_CODE sets the size of the code arena in MiB, to
	// test what happens when it fills.
	size := a64.CodeSize
	if mib, err := strconv.Atoi(os.Getenv("UNKERNEL_NATIVE_CODE")); err == nil {
		size = mib << 20
	}
	e, err := a64.New(n.ram, size)
	if err != nil {
		return nil
	}
	e.Timed = os.Getenv("UNKERNEL_NATIVE_STATS") != ""
	if os.Getenv("UNKERNEL_NATIVE_STATS") == "2" {
		e.Stats.StepWords = map[uint32]uint64{}
	}
	return a64Engine{e}
}

func (x a64Engine) run(cpu, regs uint32, fresh bool) nativeExit {
	steps, event := x.e.Run(cpu, regs, fresh)
	if event >= 0 {
		return nativeExit{kind: exitEvent, event: uint32(event)}
	}
	return nativeExit{kind: exitStep, steps: steps}
}
func (x a64Engine) stale() bool {
	s := x.e.KwemuStale
	x.e.KwemuStale = false
	return s
}
func (x a64Engine) setPGD(pgd uint64)       { x.e.SetPGD(pgd) }
func (x a64Engine) flush(start, end uint64) { x.e.Flush(start, end) }

func (x a64Engine) close() {
	if os.Getenv("UNKERNEL_NATIVE_STATS") != "" {
		s := x.e.Stats
		fmt.Fprintf(os.Stderr, "native: %d blocks of %d instructions in %d words, %d not translated; %d entries, %d system calls, %d misses (%d filled, %d across pages), %d links, %d resets\n",
			s.Blocks, s.Insts, s.Words, s.Untranslated, s.Enters, s.Events, s.Misses, s.Fills, s.Straddles, s.Links, s.Resets)
		fmt.Fprintf(os.Stderr, "native: %d page faults and %d ends of a time slice went to the kernel without kwemu\n", s.Faults, s.Slices)
		fmt.Fprintf(os.Stderr, "native: %d pages with code written to or flushed, %d of them changed, %d blocks dropped for it, %d branches unlinked\n",
			s.Loosened, s.Changed, s.Drops, s.Unlinks)
		fmt.Fprintf(os.Stderr, "native: back to kwemu: %d at a block's start, %d budget, %d inside a block, %d unfilled; %d flushes (%d full, %d of code), %d finds, %d pages compared; %d jump and %d page entries displaced\n",
			s.Why[0], s.Why[1], s.Why[2], s.Why[3], s.Flushes, s.FullFlushes, s.CodeFlushes, s.Finds, s.Sums, s.JumpEvictions, s.PageEvictions)
		fmt.Fprintf(os.Stderr, "native: %.2f s in translated code, %.2f s making blocks, %.2f s otherwise in the translator\n",
			s.Code.Seconds(), s.Translating.Seconds(), (s.Host - s.Translating).Seconds())
		type kv struct {
			k uint32
			v uint64
		}
		var top []kv
		for k, v := range s.Steps {
			top = append(top, kv{k, v})
		}
		sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v })
		for _, t := range top[:min(len(top), 16)] {
			fmt.Fprintf(os.Stderr, "native: %10d steps at class %08x\n", t.v, t.k)
		}
		if s.StepWords != nil {
			total := uint64(0)
			for _, n := range s.Registers {
				total += n
			}
			fmt.Fprintf(os.Stderr, "native: of %d register names in translated code, per thousand:", total)
			for g, n := range s.Registers {
				fmt.Fprintf(os.Stderr, " x%d %d", g, n*1000/max(total, 1))
			}
			fmt.Fprintln(os.Stderr)
		}
		top = top[:0]
		for k, v := range s.StepWords {
			top = append(top, kv{k, v})
		}
		sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v })
		for _, t := range top[:min(len(top), 48)] {
			fmt.Fprintf(os.Stderr, "native: %10d steps of %08x\n", t.v, t.k)
		}
	}
	x.e.Close()
}
