//go:build arm64 || amd64

package kernel

import (
	"bytes"
	"os"
	"runtime"
	"testing"
)

// kernel is the bundled kernel, decoded.
func kernel(t testing.TB) *Module { return bundled(t, "roomette.wasm") }

// bundled is one of the bundle's kernels, decoded.
func bundled(t testing.TB, name string) *Module {
	b, err := os.ReadFile("../../bundle/" + name)
	if err != nil {
		t.Fatal(err)
	}
	m, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// compiled is the code of the module, compiled by as many at a time as
// procs says.
func compiled(t testing.TB, m *Module, procs int) []byte {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
	c := newCompiler(m, 3<<30, false)
	if _, err := c.module(); err != nil {
		t.Fatal(err)
	}
	code, _ := c.bytes()
	return code
}

// TestKernelCodeInPieces compiles the bundled kernel one piece at a time
// and several at a time: the code has to be the same, whoever made which
// piece and when.
func TestKernelCodeInPieces(t *testing.T) {
	m := kernel(t)
	one := compiled(t, m, 1)
	for _, procs := range []int{2, 3, 8} {
		for range 2 {
			if got := compiled(t, m, procs); !bytes.Equal(got, one) {
				t.Fatalf("%d at a time: %d bytes of code that differ from the %d of one at a time", procs, len(got), len(one))
			}
		}
	}
}

// BenchmarkKernelCompile times the compiling of the bundled kernels, which
// a start waits for: the one with 64-bit addresses for a memory of up to
// 4 GiB and for a larger one, whose accesses are masked, and the one with
// 32-bit addresses.
func BenchmarkKernelCompile(b *testing.B) {
	for _, k := range []struct {
		name, file string
		size       uint64
	}{{"64", "roomette.wasm", 3 << 30}, {"64-above-4GiB", "roomette.wasm", 6 << 30}, {"32", "roomette32.wasm", 3 << 30}} {
		b.Run(k.name, func(b *testing.B) {
			m := bundled(b, k.file)
			body := 0
			for _, c := range m.Codes {
				body += len(c.Body)
			}
			b.SetBytes(int64(body))
			size := 0
			for b.Loop() {
				c := newCompiler(m, k.size, false)
				if _, err := c.module(); err != nil {
					b.Fatal(err)
				}
				code, unit := c.bytes()
				size = len(code) * unit
			}
			b.ReportMetric(float64(size), "code-bytes")
		})
	}
}
