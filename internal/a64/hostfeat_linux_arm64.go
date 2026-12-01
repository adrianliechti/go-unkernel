package a64

import (
	"encoding/binary"
	"os"
)

// hostV86 says which of the instructions of ARMv8.1 to ARMv8.5 that
// translated code copies the processor has, from the kernel's words of
// features in the auxiliary vector: HWCAP_ASIMDRDM, HWCAP_ASIMDDP,
// HWCAP_FLAGM and HWCAP2_FLAGM2, and of the extensions of isaV86FP.
func hostV86() (h hostExt) {
	auxv, err := os.ReadFile("/proc/self/auxv")
	if err != nil {
		return
	}
	const atHWCAP, atHWCAP2 = 16, 26
	for ; len(auxv) >= 16; auxv = auxv[16:] {
		v := binary.LittleEndian.Uint64(auxv[8:])
		switch binary.LittleEndian.Uint64(auxv) {
		case atHWCAP:
			h.rdm, h.dotProd, h.flagM = v&(1<<12) != 0, v&(1<<20) != 0, v&(1<<27) != 0
			// fphp and asimdhp, asimdfhm, jscvt, fcma
			for _, f := range [...][2]uint64{{1<<9 | 1<<10, isaFP16}, {1 << 23, isaFHM}, {1 << 13, isaJSCVT}, {1 << 14, isaFCMA}} {
				if v&f[0] == f[0] {
					h.fp |= f[1]
				}
			}
		case atHWCAP2:
			h.flagM2, h.rpres = v&(1<<7) != 0, v&(1<<21) != 0
			// frint, bf16, afp
			for _, f := range [...][2]uint64{{1 << 8, isaFRINTTS}, {1 << 14, isaBF16}, {1 << 20, isaAFP}} {
				if v&f[0] != 0 {
					h.fp |= f[1]
				}
			}
		}
	}
	return
}
