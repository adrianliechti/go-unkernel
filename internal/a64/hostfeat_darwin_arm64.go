package a64

import "golang.org/x/sys/unix"

// hostV86 says which of the instructions of ARMv8.1 to ARMv8.5 that
// translated code copies the processor has, as macOS reports them.
func hostV86() (h hostExt) {
	has := func(name string) bool {
		v, err := unix.SysctlUint32("hw.optional.arm." + name)
		return err == nil && v != 0
	}
	h = hostExt{rdm: has("FEAT_RDM"), dotProd: has("FEAT_DotProd"), flagM: has("FEAT_FlagM"), flagM2: has("FEAT_FlagM2"), rpres: has("FEAT_RPRES")}
	for name, bit := range map[string]uint64{
		"FEAT_FP16": isaFP16, "FEAT_FHM": isaFHM, "FEAT_JSCVT": isaJSCVT, "FEAT_FCMA": isaFCMA,
		"FEAT_FRINTTS": isaFRINTTS, "FEAT_BF16": isaBF16, "FEAT_AFP": isaAFP,
	} {
		if has(name) {
			h.fp |= bit
		}
	}
	return h
}
