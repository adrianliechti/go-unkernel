//go:build amd64 || arm64

package x64

import "testing"

// benchLoad times a loop of mov rax, [rdi] at off in page 2, with page 3
// readable too: a load that reaches into both pages is the interpreter's.
func benchLoad(b *testing.B, off uint64) {
	c, m, r := testCPU(b)
	c.EnableNative()
	if c.eng == nil || !c.eng.ready() {
		b.Skip("executable memory unavailable")
	}
	m.access[3] = 3
	// loop: mov rax, [rdi]; dec ecx; jnz loop; hlt
	copy(m.page[0][:], []byte{0x48, 0x8b, 0x07, 0xff, 0xc9, 0x75, 0xf9, 0xf4})
	const n = 1 << 14
	for b.Loop() {
		r.rip, r.gpr[1], r.gpr[7] = 0, n, 2*4096+off
		for r.rip != 7 {
			run(c, 1<<30)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/load")
}

func BenchmarkLoad(b *testing.B)         { benchLoad(b, 0x800) }
func BenchmarkLoadStraddle(b *testing.B) { benchLoad(b, 0xffc) }
