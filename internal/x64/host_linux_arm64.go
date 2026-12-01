package x64

import (
	"encoding/binary"
	"os"
)

// hostFeatures reads the kernel's words of processor features: the flag
// instructions of ARMv8.4 (CFINV, RMIF) and ARMv8.5 (AXFLAG), and the
// floating point that behaves as x86-64's does (ARMv8.7).
func hostFeatures() (flagM, flagM2, afp bool) {
	auxv, err := os.ReadFile("/proc/self/auxv")
	if err != nil {
		return
	}
	const atHWCAP, atHWCAP2 = 16, 26
	for ; len(auxv) >= 16; auxv = auxv[16:] {
		v := binary.LittleEndian.Uint64(auxv[8:])
		switch binary.LittleEndian.Uint64(auxv) {
		case atHWCAP:
			flagM = v&(1<<27) != 0
		case atHWCAP2:
			flagM2, afp = v&(1<<7) != 0, v&(1<<20) != 0
		}
	}
	return
}
