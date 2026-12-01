package a64

// hostExtension says whether an instruction of the floating-point
// extensions of decodeExtension may be copied into a block: it is
// allocated, and both the guest and the processor have its features. FPCR,
// FZ16 among it, is the guest's while it runs.
func hostExtension(i uint32) bool {
	v := decodeExtension(i)
	return v.name != "" && v.need&^(hostHas.fp&SupportedISA) == 0
}

// hostRunsFPCR says whether translated code runs with the guest's FPCR:
// one with FIZ, AH or NEP set needs a processor with FEAT_AFP, and without
// it the reference runs the guest.
func hostRunsFPCR(fpcr uint32) bool {
	return hostHas.fp&isaAFP != 0 || fpcr&(fpcrFIZ|fpcrAH|fpcrNEP) == 0
}

// fpGuard makes the reference run FRECPE and FRSQRTE of singles while
// FPCR.AH is set, on a processor with FEAT_RPRES: it has 12 bits of the
// estimate then, and the guest's processor has 8.
func (t *translator) fpGuard(inst uint32) {
	if w := inst &^ (1<<30 | 1<<29 | 0x3ff); !hostHas.rpres || w != 0x0ea1d800 && w != 0x1ea1d800 {
		return
	}
	t.emit(0xd53b4400 | rT0) // mrs x16, fpcr
	t.late = append(t.late, late{kind: lateStep, branch: t.pos(), k: t.n, pc: t.pc})
	t.emit(0x37080000 | rT0) // tbnz w16, #1 (AH)
}
