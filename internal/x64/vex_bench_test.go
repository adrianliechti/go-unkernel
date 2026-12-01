//go:build amd64 || arm64

package x64

import (
	"encoding/hex"
	"testing"
	"time"
)

// What a scan of memory as glibc's strlen makes it costs with SSE2, 16
// bytes at a time, and with AVX2, 32 at a time: the same four kilobytes a
// thousand times, translated where the host can.
func BenchmarkScan(b *testing.B) {
	for _, bc := range []struct{ name, code string }{
		// pxor; mov ecx, 1000; 1: mov rdi, rdx; mov r8d, 256; 2: movdqu xmm1, [rdi];
		// pcmpeqb xmm1, xmm0; por xmm1, xmm2; pmovmskb eax, xmm1; or r9d, eax;
		// add rdi, 16; dec r8d; jnz 2b; dec ecx; jnz 1b
		{"SSE2", "660fefc0b9e80300004889d741b800010000f30f6f0f660f74c8660febca660fd7c14109c14883c71041ffc875e4ffc975d7"},
		// the same with ymm registers, and vzeroupper
		{"AVX2", "c5f9efc0b9e80300004889d741b880000000c5fe6f0fc5f574c8c5f5ebcac5fdd7c14109c14883c72041ffc875e4ffc975d7c5f877"},
	} {
		b.Run(bc.name, func(b *testing.B) {
			withV3(b)
			code, _ := hex.DecodeString(bc.code)
			c, m, r := bareCPU()
			defer c.Close()
			c.EnableNative()
			copy(m.page[0][:], append(code, 0xf4))
			for i := range m.page[2] {
				m.page[2][i] = byte(i%255 + 1)
			}
			// Once before, which translates the code.
			snippetRegisters(r, 0, 1)
			if ev := run(c, 1<<40); ev != gpf || r.rip != uint64(len(code)) || r.gpr[7] != 0x3000 {
				b.Fatalf("incomplete scan: event %d, RIP %#x, RDI %#x", ev, r.rip, r.gpr[7])
			}
			var total time.Duration
			var insts uint64
			for b.Loop() {
				snippetRegisters(r, 0, 1)
				start := time.Now()
				le.PutUint64(c.ram[32:], 0)
				run(c, 1<<40)
				total += time.Since(start)
				insts += le.Uint64(c.ram[32:])
			}
			b.ReportMetric(float64(total.Nanoseconds())/float64(insts), "ns/inst")
			b.ReportMetric(float64(total.Nanoseconds())/float64(uint64(b.N)*4096*1000), "ns/byte")
		})
	}
}
