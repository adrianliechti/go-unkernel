//go:build arm64 || amd64

package a64

import "testing"

// TestFPExtensionGates checks that every form is an illegal instruction
// without one of the features it needs, and that MSR FPCR keeps FZ16 only
// with FP16 and FIZ, AH and NEP only with AFP.
func TestFPExtensionGates(t *testing.T) {
	m := newMachine(t)
	m.e.SetPGD(testPGD)
	ref := NewInterpreter(m.ram, nil)
	c := m.ram[testCPU:]
	run := func(code ...uint32) int {
		m.code(codeVA, append(code, svc)...)
		le.PutUint64(m.ram[testRegs+RegPC:], codeVA)
		le.PutUint64(c[CPUBudget:], uint64(len(code)+1))
		return ref.Run(testCPU, testRegs, uint64(len(code)+1))
	}
	for _, w := range fpExtensionForms() {
		v := decodeExtension(w)
		for bit := uint64(1); bit != 0; bit <<= 1 {
			if v.need&bit == 0 {
				continue
			}
			ref.SetISA(SupportedISA &^ bit)
			if ev := run(w); ev != evIllegal {
				t.Errorf("%#08x %s without %#x: event %d", w, v.name, bit, ev)
			}
		}
		ref.SetISA(SupportedISA)
		if ev := run(w); ev != EvSyscall {
			t.Errorf("%#08x %s: event %d", w, v.name, ev)
		}
	}
	const all = FpcrFIZ | FpcrAH | FpcrNEP | FpcrFZ16 | 0x07c00000
	for _, tc := range []struct {
		without uint64
		want    uint64
	}{{0, all}, {IsaFP16, all &^ FpcrFZ16}, {IsaAFP, all &^ (FpcrFIZ | FpcrAH | FpcrNEP)}} {
		ref.SetISA(SupportedISA &^ tc.without)
		m.setReg(0, ^uint64(0))
		if ev := run(0xd51b4400, 0xd53b4401); ev != EvSyscall || m.reg(1) != tc.want { // msr fpcr, x0; mrs x1, fpcr
			t.Errorf("without %#x: FPCR %#x, want %#x", tc.without, m.reg(1), tc.want)
		}
	}
}
