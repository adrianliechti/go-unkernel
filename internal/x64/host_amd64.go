package x64

func enter(code, st uintptr)
func cpuid(leaf, sub uint32) (a, b, c, d uint32)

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
