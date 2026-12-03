//go:build amd64 || arm64

package a64

// Optional features beyond ARMv8.0 with FP and AdvSIMD: the KW_ISA_* bits of
// kw_emu.h, which the kernel turns into AT_HWCAP and AT_HWCAP2.
const (
	isaAES     = 1 << 0  // AESE, AESD, AESMC, AESIMC
	isaPMULL   = 1 << 1  // PMULL and PMULL2 of 64-bit elements: needs AES
	isaSHA1    = 1 << 2  // SHA1C and the others
	isaSHA2    = 1 << 3  // SHA256H and the others
	isaCRC32   = 1 << 4  // CRC32B to CRC32CX
	isaLSE     = 1 << 5  // CAS, CASP, SWP and the atomic memory operations
	isaSHA512  = 1 << 6  // SHA512H and the others: needs SHA2
	isaSHA3    = 1 << 7  // EOR3, BCAX, RAX1, XAR
	isaRDM     = 1 << 8  // SQRDMLAH, SQRDMLSH
	isaFP16    = 1 << 9  // half precision arithmetic, FPCR.FZ16
	isaDotProd = 1 << 10 // SDOT, UDOT
	isaFHM     = 1 << 11 // FMLAL, FMLSL: needs FP16
	isaJSCVT   = 1 << 12 // FJCVTZS
	isaFCMA    = 1 << 13 // FCMLA, FCADD
	isaLRCPC   = 1 << 14 // LDAPR
	isaLRCPC2  = 1 << 15 // LDAPUR, STLUR: needs LRCPC
	isaDPB     = 1 << 16 // DC CVAP
	isaDPB2    = 1 << 17 // DC CVADP: needs DPB
	isaFlagM   = 1 << 18 // CFINV, RMIF, SETF8, SETF16
	isaFlagM2  = 1 << 19 // AXFLAG, XAFLAG: needs FlagM
	isaFRINTTS = 1 << 20 // FRINT32Z, FRINT32X, FRINT64Z, FRINT64X
	isaLSE2    = 1 << 21 // unaligned single-copy atomic accesses within 16 bytes
	isaDIT     = 1 << 22 // PSTATE.DIT
	isaSB      = 1 << 23 // SB
	isaPAuth   = 1 << 26 // pointer authentication, with a code that is always zero
	isaBF16    = 1 << 27 // BFCVT, BFDOT, BFMMLA, BFMLALB, BFMLALT
	isaAFP     = 1 << 30 // FPCR.FIZ, AH and NEP
)

// isaV86 are the extensions of ARMv8.1 to ARMv8.6 whose instructions
// translated code checks the guest's features for itself.
const isaV86 = isaRDM | isaDotProd | isaLRCPC | isaLRCPC2 | isaDPB | isaDPB2 | isaFlagM | isaFlagM2 | isaLSE2 | isaDIT | isaSB | isaPAuth

// isaV86FP are the extensions of floating point among them.
const isaV86FP = isaFP16 | isaFHM | isaJSCVT | isaFCMA | isaFRINTTS | isaBF16 | isaAFP

// SupportedISA is every feature that the interpreter implements.
const SupportedISA uint64 = isaAES | isaPMULL | isaSHA1 | isaSHA2 | isaCRC32 | isaLSE | isaSHA512 | isaSHA3 | isaV86 | isaV86FP

// isaRequires pairs each feature with the one it cannot be had without.
var isaRequires = [...][2]uint64{
	{isaPMULL, isaAES},
	{isaSHA512, isaSHA2},
	{isaFHM, isaFP16},
	{isaLRCPC2, isaLRCPC},
	{isaDPB2, isaDPB},
	{isaFlagM2, isaFlagM},
}

// isaConsistent drops from mask the features that it lacks the base of.
func isaConsistent(mask uint64) uint64 {
	for _, r := range isaRequires {
		if mask&r[1] == 0 {
			mask &^= r[0]
		}
	}
	return mask
}

// Translates says whether translated code may run for a guest with the
// features in mask: it has to have all those that the translators take for
// granted, and asks about the others itself.
func Translates(mask uint64) bool {
	need := SupportedISA &^ isaV86
	return mask&need == need
}

// pstateDIT is PSTATE.DIT where struct kw_regs keeps it. It changes nothing
// else.
const pstateDIT = 1 << 24

// FPCR fields.
const (
	fpcrFIZ   = 1 << 0 // FEAT_AFP: flush denormal inputs to zero
	fpcrAH    = 1 << 1 // FEAT_AFP: alternate handling
	fpcrNEP   = 1 << 2 // FEAT_AFP: scalar results keep the other elements
	fpcrFZ    = 1 << 24
	fpcrDN    = 1 << 25
	fpcrAHP   = 1 << 26
	fpcrRMode = 3 << 22
)

// FPSR cumulative exception flags.
const (
	fpInvalid   = 1 << 0
	fpDivZero   = 1 << 1
	fpOverflow  = 1 << 2
	fpUnderflow = 1 << 3
	fpInexact   = 1 << 4
	fpDenormal  = 1 << 7
	fpsrQC      = 1 << 27
	fpsrMask    = 0x0800009f
)

// Helpers for encodings that the translators share with the interpreter.

// mask is the w lowest bits.
func mask(w uint32) uint64 { return uint64(1)<<w - 1 }

// signed is the low w bits of v as a signed number.
func signed(v uint64, w uint32) int64 { return int64(v<<(64-w)) >> (64 - w) }

// isLDAPR says whether i is LDAPR, LDAPRH or LDAPRB.
func isLDAPR(i uint32) bool { return i&0x3ffffc00 == 0x38bfc000 }

// ldaprWord is the LDAR of the same size, base and register as LDAPR i: on
// one CPU they differ only in the order they promise.
func ldaprWord(i uint32) uint32 { return 0x08dffc00 | i&(3<<30|31<<5|31) }

// rcpcWord is the LDUR or STUR that does what LDAPUR or STLUR i does, but
// for ordering and alignment; ok is false where i is not one of them.
func rcpcWord(i uint32) (w uint32, ok bool) {
	if i&0x3f200c00 != 0x19000000 {
		return 0, false
	}
	switch size, opc := i>>30, i>>22&3; {
	case size == 3 && opc >= 2, size == 2 && opc == 3:
		return 0, false
	}
	return i&^0x3f000000 | 0x38000000, true
}

// isRDMDot says whether i is SQRDMLAH, SQRDMLSH, SDOT or UDOT, vector,
// scalar or by element: words that ARMv8.0 left unallocated.
func isRDMDot(i uint32) bool {
	u := i>>29&1 != 0
	switch {
	case i&0x9f208400 == 0x0e008400: // three registers of the same type, extension
		op := i >> 11 & 15
		return op == 2 || op < 2 && u
	case i&0xdf208400 == 0x5e008400: // scalar
		return i>>11&14 == 0 && u
	case i&0x9f000400 == 0x0f000000: // vector by element
		op := i >> 12 & 15
		return op == 14 || (op == 13 || op == 15) && u
	case i&0xdf000400 == 0x5f000000: // scalar by element
		op := i >> 12 & 15
		return (op == 13 || op == 15) && u
	}
	return false
}

// ldraOffset is the byte offset of LDRAA or LDRAB: S:imm9 in doublewords.
func ldraOffset(i uint32) int64 { return int64(int32((i>>22&1<<9|i>>12&0x1ff)<<22)>>22) * 8 }

// ldraWord is the LDR that loads what LDRAA or LDRAB i does once its base
// is authenticated, with the same writeback; ok is false for an offset
// that no LDR encodes.
func ldraWord(i uint32) (w uint32, ok bool) {
	off, regs := ldraOffset(i), i&(31<<5|31)
	switch {
	case i>>11&1 != 0: // pre-indexed
		if off < -256 || off > 255 {
			return 0, false
		}
		return 0xf8400c00 | uint32(off)&0x1ff<<12 | regs, true
	case off >= 0:
		return 0xf9400000 | uint32(off/8)<<10 | regs, true
	case off >= -256:
		return 0xf8400000 | uint32(off)&0x1ff<<12 | regs, true
	}
	return 0, false
}

// pacHint says whether hint i is one of pointer authentication: XPACLRI,
// PACIA1716 to AUTIB1716, and PACIAZ to AUTIBSP. Other hints are NOPs.
func pacHint(i uint32) bool {
	op := i >> 5 & 0x7f
	return op == 7 || op == 8 || op == 10 || op == 12 || op == 14 || op >= 24 && op <= 31
}

// hintReg is the register that hint i of pointer authentication changes:
// X17 for the 1716 forms, X30 for the others.
func hintReg(i uint32) uint32 {
	if op := i >> 5 & 0x7f; op >= 8 && op < 16 {
		return 17
	}
	return 30
}
