package x64

import (
	"math/rand"
	"testing"

	"github.com/adrianliechti/roomette/internal/wasmjit"
)

// TestWasmTranslateAnyBytes translates blocks at every offset of pages of
// random bytes: whatever it takes or leaves, the translator must not fail.
// The blocks run in TestWasm* (GOOS=js).
func TestWasmTranslateAnyBytes(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	page := make([]byte, 4096)
	cpu := New(nil, nil)
	blocks := 0
	for range 4 {
		r.Read(page)
		for off := range uint64(4096) {
			if f, n, _ := translateWasm(cpu, page, off); n > 0 {
				blocks++
				_ = wasmjit.Module([]wasmjit.Func{f}, 1)
			}
		}
	}
	if blocks == 0 {
		t.Errorf("no block translated")
	}
}
