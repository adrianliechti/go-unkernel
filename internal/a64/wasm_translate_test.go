package a64

import (
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/adrianliechti/roomette/internal/wasmjit"
	"golang.org/x/arch/arm64/arm64asm"
)

// TestWasmTranslateAnyWord translates blocks of random words: whatever the
// translator takes or leaves, it must leave its blocks closed. The blocks
// run in TestWasm* (GOOS=js).
func TestWasmTranslateAnyWord(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	page := make([]byte, 4096)
	for range 50 {
		for i := range 1024 {
			le.PutUint32(page[4*i:], r.Uint32())
		}
		for off := uint64(0); off < 4096; off += 4 {
			tr := newWtr(page, off, SupportedISA, 0)
			tr.c.Block(0x40)
			inst := le.Uint32(page[off:])
			tr.one(inst)
			if tr.c.Depth() != 1 {
				t.Fatalf("%08x leaves %d blocks open", inst, tr.c.Depth())
			}
			if f, n, _ := translateWasm(page, off, SupportedISA, 0); n > 0 {
				_ = wasmjit.Module([]wasmjit.Func{f}, 4)
			}
		}
	}
}

func BenchmarkTranslateWasm(b *testing.B) {
	r := rand.New(rand.NewSource(1))
	page := make([]byte, 4096)
	words := []uint32{0xd2800001, 0x910003e3, 0x9b027c44, 0xf9000064, 0xf9400065, 0x91000442, 0xeb00005f, 0xa9bf7bfd,
		0xa9bd4ffe, 0xaa0003f3, 0xb9400026, 0x39400026, 0x8b020024, 0x361800e2, 0xf100805f}
	for i := range 1024 {
		w := words[r.Intn(len(words))]
		switch {
		case i%40 == 39:
			w = 0xd65f03c0 // ret
		case i%12 == 11:
			w = 0x54000040 | uint32(r.Intn(14)) // b.cond
		}
		le.PutUint32(page[4*i:], w)
	}
	b.ReportAllocs()
	insts := 0
	for i := 0; b.Loop(); i++ {
		f, n, _ := translateWasm(page, uint64(4*(i%1000)), SupportedISA, 0)
		insts += n
		_ = wasmjit.Module([]wasmjit.Func{f}, 4)
	}
	b.ReportMetric(float64(insts)/float64(b.N), "insts/block")
}

// TestWasmTakesOnlyLegal translates random words: the translator must take
// only what the interpreter takes, else it would run what is undefined.
// Without memory, an access panics in the interpreter, which took it then.
func TestWasmTakesOnlyLegal(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	page := make([]byte, 4096)
	takes := func(w uint32) (ok bool) {
		defer func() {
			if recover() != nil {
				ok = true
			}
		}()
		var regs registers
		s := &Interpreter{isa: SupportedISA, monitor: noPage, r: &regs}
		return s.execute(w)
	}
	bad := 0
	for range 2000000 {
		w := r.Uint32()
		if r.Intn(2) == 0 {
			w = w&0x9fffffff | 0x0e000000 // AdvSIMD, more often
		}
		le.PutUint32(page, w)
		if _, n, _ := translateWasm(page, 0, SupportedISA, 0); n > 0 && !takes(w) {
			if bad++; bad < 20 {
				t.Errorf("%08x: translated, but the interpreter does not take it", w)
			}
		}
	}
}

// BenchmarkWasmTranslate translates a block of integer instructions, one
// with a load and a store, and one of floating point and AdvSIMD.
func BenchmarkWasmTranslate(b *testing.B) {
	for _, c := range []struct {
		name  string
		words []uint32
	}{
		{"integer", []uint32{
			0xaa0103e2, // mov x2, x1
			0x9b017c42, // mul x2, x2, x1
			0x8b020000, // add x0, x0, x2
			0x91000421, // add x1, x1, #1
			0xeb07003f, // cmp x1, x7
			0xf9000660, // str x0, [x19, #8]
			0xf9400a61, // ldr x1, [x19, #16]
			0x91000400, // add x0, x0, #1
			0xca020042, // eor x2, x2, x2
			0xd65f03c0, // ret
		}},
		{"simd", []uint32{
			0x4e21d400, // fadd v0.4s, v0.4s, v1.4s
			0x6e63dc42, // fmul v2.2d, v2.2d, v3.2d
			0x4e010000, // tbl v0.16b, {v0.16b}, v1.16b
			0x4ea18400, // add v0.4s, v0.4s, v1.4s
			0x4ea16c00, // smin v0.4s, v0.4s, v1.4s
			0x1e22c020, // fcvt d0, s1
			0x1e61c020, // fsqrt d0, d1
			0x0e61b400, // sqdmulh v0.4h, v0.4h, v1.4h
			0xd65f03c0, // ret
		}},
	} {
		b.Run(c.name, func(b *testing.B) {
			page := make([]byte, 4096)
			for i, v := range c.words {
				le.PutUint32(page[4*i:], v)
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, n, _ := translateWasm(page, 0, SupportedISA, 0); n == 0 {
					b.Fatal("not translated")
				}
			}
		})
	}
}

// TestWasmCoverage lists the instructions that the interpreter takes and
// the translator leaves to it, among random words, with how many of each
// it left and an example: by the disassembler's name, or the word's top
// bits where it has none. It runs with WT_COVERAGE=1.
func TestWasmCoverage(t *testing.T) {
	if os.Getenv("WT_COVERAGE") == "" {
		t.Skip("WT_COVERAGE=1 lists what the translator leaves to the interpreter")
	}
	// An access of no memory panics, which means the interpreter got that
	// far: it takes the word.
	takes := func(w uint32) (ok bool) {
		defer func() {
			if recover() != nil {
				ok = true
			}
		}()
		var regs registers
		s := NewInterpreter(nil, nil)
		s.r = &regs
		return s.execute(w)
	}
	r := rand.New(rand.NewSource(7))
	type count struct {
		all, took int
		example   uint32
	}
	by := map[string]*count{}
	page := make([]byte, 4096)
	for range 3000000 {
		w := r.Uint32()
		if !takes(w) {
			continue
		}
		name := fmt.Sprintf("?%02x/%x", w>>24, w>>21&7)
		if inst, err := arm64asm.Decode(le.AppendUint32(nil, w)); err == nil {
			name = inst.Op.String()
		}
		c := by[name]
		if c == nil {
			c = &count{}
			by[name] = c
		}
		c.all++
		le.PutUint32(page, w)
		if _, n, _ := translateWasm(page, 0, SupportedISA, 0); n > 0 {
			c.took++
		} else {
			c.example = w
		}
	}
	var names []string
	for name, c := range by {
		if c.took < c.all {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := by[names[i]], by[names[j]]
		if a.all-a.took != b.all-b.took {
			return a.all-a.took > b.all-b.took
		}
		return names[i] < names[j]
	})
	var b strings.Builder
	for _, name := range names {
		c := by[name]
		fmt.Fprintf(&b, "%-12s %6d of %-6d %08x\n", name, c.all-c.took, c.all, c.example)
	}
	t.Logf("%d kinds, %d not all translated:\n%s", len(by), len(names), b.String())
}
