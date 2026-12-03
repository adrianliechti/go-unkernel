package x64

import "golang.org/x/sys/cpu"

func enter(code, st uintptr)
func cpuid(leaf, sub uint32) (a, b, c, d uint32)
func dotProbe(ps *[8]uint32, pd *[4]uint64)

// hostDotAsInterpreter reports whether the host's DPPS and DPPD choose the
// NaN that the interpreter's do (dot): in every lane the first product's,
// of the products that are NaNs. AMD's processors do; Intel's add the
// products in another order in each lane, so a lane can get another NaN.
// The translator leaves DPPS, DPPD, VDPPS and VDPPD to the interpreter on
// a host that differs, so that the guest sees the same either way.
var hostDotAsInterpreter = func() bool {
	if !cpu.X86.HasSSE41 {
		return false
	}
	// NaNs that tell the products apart, each times 1.
	ps := [8]uint32{0x7fc00001, 0x7fc00002, 0x7fc00003, 0x7fc00004, 0x3f800000, 0x3f800000, 0x3f800000, 0x3f800000}
	pd := [4]uint64{0x7ff8000000000001, 0x7ff8000000000002, 0x3ff0000000000000, 0x3ff0000000000000}
	dotProbe(&ps, &pd)
	return ps[0] == 0x7fc00001 && ps[1] == 0x7fc00001 && ps[2] == 0x7fc00001 && ps[3] == 0x7fc00001 &&
		pd[0] == 0x7ff8000000000001 && pd[1] == 0x7ff8000000000001
}()

// hostF16C reports whether the host converts between half and single
// precision, which x/sys/cpu does not say.
func hostF16C() bool {
	_, _, c1, _ := cpuid(1, 0)
	return c1&(1<<29) != 0
}

// hostExtended reports whether the host has the instructions that the guest
// may use and that x/sys/cpu does not name: MOVBE, LZCNT and LAHF in 64-bit
// mode.
func hostExtended() bool {
	_, _, c1, _ := cpuid(1, 0)
	if top, _, _, _ := cpuid(0x80000000, 0); top < 0x80000001 {
		return false
	}
	_, _, c81, _ := cpuid(0x80000001, 0)
	return c1&(1<<22) != 0 && c81&(1<<5) != 0 && c81&1 != 0
}
