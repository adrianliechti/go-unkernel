//go:build arm64 || amd64

package kernel

import (
	"bytes"
	"os"
	"runtime"
	"testing"
)

// kernel is the bundled kernel, decoded.
func kernel(t testing.TB) *Module {
	b, err := os.ReadFile("../../bundle/roomette.wasm")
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
	c := newCompiler(m, 3<<30)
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

// BenchmarkKernelCompile times the compiling of the bundled kernel, which
// a start waits for.
func BenchmarkKernelCompile(b *testing.B) {
	m := kernel(b)
	body := 0
	for _, c := range m.Codes {
		body += len(c.Body)
	}
	b.SetBytes(int64(body))
	for b.Loop() {
		c := newCompiler(m, 3<<30)
		if _, err := c.module(); err != nil {
			b.Fatal(err)
		}
	}
}
