package a64

import (
	"math/rand"
	"testing"

	"github.com/adrianliechti/roomette/internal/wasmjit"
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
