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

// BenchmarkWasmTranslate translates a block of integer instructions, one
// with a load and a store, and one of SSE.
func BenchmarkWasmTranslate(b *testing.B) {
	for _, c := range []struct {
		name string
		code []byte
	}{
		{"integer", []byte{
			0x48, 0x89, 0xca, // mov rdx, rcx
			0x48, 0x0f, 0xaf, 0xd1, // imul rdx, rcx
			0x48, 0x01, 0xd0, // add rax, rdx
			0x48, 0xff, 0xc1, // inc rcx
			0x48, 0x39, 0xf9, // cmp rcx, rdi
			0x48, 0x89, 0x43, 0x08, // mov [rbx+8], rax
			0x48, 0x8b, 0x4b, 0x10, // mov rcx, [rbx+16]
			0x48, 0x83, 0xc0, 0x01, // add rax, 1
			0x48, 0x31, 0xd2, // xor rdx, rdx
			0xc3, // ret
		}},
		{"sse", []byte{
			0x0f, 0x58, 0xc1, // addps xmm0, xmm1
			0x66, 0x0f, 0x59, 0xd3, // mulpd xmm2, xmm3
			0x66, 0x0f, 0x38, 0x00, 0xc1, // pshufb xmm0, xmm1
			0x66, 0x0f, 0xfe, 0xc1, // paddd xmm0, xmm1
			0x66, 0x0f, 0x38, 0x39, 0xc1, // pminsd xmm0, xmm1
			0xf3, 0x0f, 0x5a, 0xc1, // cvtss2sd xmm0, xmm1
			0xf2, 0x0f, 0x51, 0xc1, // sqrtsd xmm0, xmm1
			0x66, 0x0f, 0xe5, 0xc1, // pmulhw xmm0, xmm1
			0xc3, // ret
		}},
	} {
		b.Run(c.name, func(b *testing.B) {
			cpu := New(nil, nil)
			page := make([]byte, 4096)
			copy(page, c.code)
			translateWasm(cpu, page, 0) // the decoder's memo
			b.ReportAllocs()
			for b.Loop() {
				if _, n, _ := translateWasm(cpu, page, 0); n == 0 {
					b.Fatal("not translated")
				}
			}
		})
	}
}
