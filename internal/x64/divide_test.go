//go:build amd64 || arm64

package x64

import (
	"math"
	"math/rand/v2"
	"runtime"
	"testing"
)

// A 64-bit DIV of RDX:RAX whose upper half is not zero agrees with the
// interpreter: the quotient and the remainder, the fault of one that does
// not fit, and on an ARM64 host the flags, which a division leaves alone.
func TestDivide128(t *testing.T) {
	code := []byte{
		0xf9,             // stc
		0x48, 0xf7, 0xf1, // div rcx
		0x0f, 0x92, 0xc3, // setc bl
	}
	var cpus [2]*CPU
	var regs [2]*registers
	for k := range 2 {
		cpus[k], _, regs[k] = snippetCPU(t, k == 1, 0, code, false, 1)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	type tc struct{ hi, lo, d uint64 }
	cases := []tc{
		{1, 0, 2}, {1, 0, math.MaxUint64}, {math.MaxUint64 - 1, math.MaxUint64, math.MaxUint64},
		{0x7fffffff, math.MaxUint64, 0x80000000}, {1 << 32, 0, 1<<32 + 1}, {5, 7, 5}, {6, 0, 5},
		{0, 9, 3}, {1, 1, 1 << 63}, {12345, 67890, 1 << 40},
	}
	for range 20000 {
		d := rng.Uint64() >> rng.IntN(64)
		if d == 0 {
			d = 1
		}
		hi := rng.Uint64() % d
		if rng.IntN(16) == 0 {
			hi = d - 1
		}
		cases = append(cases, tc{hi, rng.Uint64(), d})
	}
	for _, c := range cases {
		for k := range 2 {
			r := regs[k]
			snippetRegisters(r, 0, 1)
			r.gpr[0], r.gpr[2], r.gpr[1] = c.lo, c.hi, c.d
			run(cpus[k], 1000)
		}
		ri, rn := regs[0], regs[1]
		if runtime.GOARCH != "arm64" {
			// A division leaves the flags undefined, and the processor's
			// are another's than the interpreter's.
			ri.flags &^= ArithmeticFlags
			rn.flags &^= ArithmeticFlags
			ri.gpr[3], rn.gpr[3] = 0, 0
		}
		if *ri != *rn || string(cpus[0].ram[24:64]) != string(cpus[1].ram[24:64]) {
			t.Fatalf("%#x:%#x / %#x: rax %#x rdx %#x rbx %#x rip %#x, the interpreter's %#x %#x %#x %#x",
				c.hi, c.lo, c.d, rn.gpr[0], rn.gpr[2], rn.gpr[3], rn.rip, ri.gpr[0], ri.gpr[2], ri.gpr[3], ri.rip)
		}
	}
	if cpus[1].NativeInstructions == 0 {
		t.Fatal("nothing ran translated")
	}
}
