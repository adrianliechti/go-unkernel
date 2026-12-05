//go:build arm64 || amd64

package roomette

import (
	"fmt"
	"os"
	"sort"

	"github.com/adrianliechti/roomette/internal/a64"
)

func reportNative(e *a64.Engine) {
	s := e.Stats
	fmt.Fprintf(os.Stderr, "native: %d blocks of %d instructions in %d words, %d not translated; %d entries, %d system calls, %d misses (%d filled, %d across pages), %d links, %d resets\n",
		s.Blocks, s.Insts, s.Words, s.Untranslated, s.Enters, s.Events, s.Misses, s.Fills, s.Straddles, s.Links, s.Resets)
	fmt.Fprintf(os.Stderr, "native: %d page faults and %d ends of a time slice returned to Linux\n", s.Faults, s.Slices)
	fmt.Fprintf(os.Stderr, "native: %d pages with code written to or flushed, %d of them changed, %d blocks dropped for it, %d branches unlinked; %d blocks ran after a look at a page that another CPU stored into\n",
		s.Loosened, s.Changed, s.Drops, s.Unlinks, s.Once)
	fmt.Fprintf(os.Stderr, "native: interpreter exits: %d at a block's start, %d budget, %d inside a block, %d unfilled; %d flushes (%d full, %d of code), %d finds, %d pages compared; %d jump and %d page entries displaced\n",
		s.Why[0], s.Why[1], s.Why[2], s.Why[3], s.Flushes, s.FullFlushes, s.CodeFlushes, s.Finds, s.Sums, s.JumpEvictions, s.PageEvictions)
	fmt.Fprintf(os.Stderr, "native: %d switches to another address space, %d of them to one whose tables were kept\n", s.Switches, s.Kept)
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
