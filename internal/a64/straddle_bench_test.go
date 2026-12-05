//go:build arm64 || amd64

package a64

import "testing"

// benchAccess times a loop of one access whose address is at off in a data
// page, with the page after it mapped too: one that reaches into both pages
// leaves translated code each time, for the engine to make (straddle).
func benchAccess(b *testing.B, off uint64, access uint32) {
	m := newMachine(b)
	m.e.PGD = testPGD
	m.mapPage(dataVA+0x1000, pteR|pteW|pteD)
	m.setReg(9, dataVA+off)
	const n = 1 << 16
	loop := []uint32{
		0xd2a00021, // mov x1, #n
		access,     // the access, of x2 and x3 at [x9]
		0xf1000421, // subs x1, x1, #1
		0x54ffffc1, // b.ne the access
		svc}
	b.ResetTimer()
	for b.Loop() {
		m.run(loop...)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/access")
}

func BenchmarkLoadPair(b *testing.B)          { benchAccess(b, 0x800, 0xa9400d22) } // ldp x2, x3, [x9]
func BenchmarkLoadPairStraddle(b *testing.B)  { benchAccess(b, 0xff8, 0xa9400d22) }
func BenchmarkStorePair(b *testing.B)         { benchAccess(b, 0x800, 0xa9000d22) } // stp x2, x3, [x9]
func BenchmarkStorePairStraddle(b *testing.B) { benchAccess(b, 0xff8, 0xa9000d22) }
