package x64

import (
	"testing"

	x "golang.org/x/arch/x86/x86asm"
	"golang.org/x/sys/cpu"
)

// A host without AVX2 runs the guest's instructions of AVX and leaves
// those of AVX2 to the interpreter; one without AVX leaves them all, and
// keeps the guest's YMM registers in the frame.
func TestRandomVEXOnLesserHosts(t *testing.T) {
	if !cpu.X86.HasAVX2 {
		t.Skip("the host has no AVX2")
	}
	defer func(avx, avx2 bool) { cpu.X86.HasAVX, cpu.X86.HasAVX2 = avx, avx2 }(cpu.X86.HasAVX, cpu.X86.HasAVX2)
	withV3(t)
	for _, host := range []struct {
		name      string
		avx, avx2 bool
	}{{"without AVX2", true, false}, {"without AVX", false, false}} {
		t.Run(host.name, func(t *testing.T) {
			cpu.X86.HasAVX, cpu.X86.HasAVX2 = host.avx, host.avx2
			randomProgramsOf(t, 3000, randomVEXCode)
		})
	}
}

// The masked loads and stores are the interpreter's in translated code, so
// that the random programs compare the interpreter with itself for them.
// Here the translator runs them on the host, after a look at the table for
// all of their bytes, as it does for any other access: the interpreter is
// compared with the processor. A guest could not tell the difference
// unless it relied on a masked access that faults nowhere when it spans
// two pages.
func TestRandomVEXMaskedOnHost(t *testing.T) {
	masked := []x.Op{x.VMASKMOVPS, x.VMASKMOVPD, x.VPMASKMOVD, x.VPMASKMOVQ}
	for _, op := range masked {
		ops[op] = opInfo{kind: kAVX}
	}
	defer func() {
		for _, op := range masked {
			delete(ops, op)
		}
		vexCases = nil
	}()
	// Programs of masked accesses mostly.
	vexCases = nil
	for _, vc := range listVEXCases() {
		n := 1
		for _, op := range masked {
			if vc.f.op == op {
				n = 12
			}
		}
		for range n {
			vexCases = append(vexCases, vc)
		}
	}
	withV3(t)
	randomProgramsOf(t, 3000, randomVEXCode)
}
