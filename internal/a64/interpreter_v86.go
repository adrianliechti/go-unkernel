//go:build amd64 || arm64

package a64

// The extensions of ARMv8.1 to ARMv8.7 that an Apple M2 has and Linux shows
// its user code, but for SVE, SME, MTE, I8MM, BTI, SSBS and ECV. Their bits
// are KW_ISA_* of kw_emu.h.
const (
	isaRDM     = 1 << 8  // SQRDMLAH, SQRDMLSH
	isaFP16    = 1 << 9  // half precision floating point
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
	isaFRINTTS = 1 << 20 // FRINT32Z and the others
	isaLSE2    = 1 << 21 // unaligned atomics within 16 bytes
	isaDIT     = 1 << 22 // PSTATE.DIT
	isaSB      = 1 << 23 // SB
	isaPAuth   = 1 << 26 // pointer authentication
	isaBF16    = 1 << 27 // BFDOT and the others
	isaAFP     = 1 << 30 // FPCR.FIZ, AH and NEP
)

// isaV86 are the extensions above that the interpreter runs here, and that
// translated code asks the guest's features about itself.
const isaV86 = isaRDM | isaDotProd | isaLRCPC | isaLRCPC2 | isaDPB | isaDPB2 | isaFlagM | isaFlagM2 | isaLSE2 | isaDIT | isaSB | isaPAuth

// isaV86FP are the extensions of floating point above (decode_fpext.go,
// interpreter_fp16.go, interpreter_bf16.go and interpreter_afp.go).
const isaV86FP = isaFP16 | isaFHM | isaJSCVT | isaFCMA | isaFRINTTS | isaBF16 | isaAFP

// v86Needs drops an extension whose base extension is not there, as the
// kernel does: PMULL needs AES too, which is how ID_AA64ISAR0 shows it.
func v86Needs(mask uint64) uint64 {
	const pmull, aes = 2, 1
	for _, d := range [...][2]uint64{{pmull, aes}, {isaFHM, isaFP16}, {isaLRCPC2, isaLRCPC}, {isaDPB2, isaDPB}, {isaFlagM2, isaFlagM}} {
		if mask&d[1] == 0 {
			mask &^= d[0]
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

// pstateDIT is PSTATE.DIT in struct kw_regs's pstate, as MRS and SPSR have
// it. It has no effect.
const pstateDIT = 1 << 24

// idRegister is what MRS reads from ID_AA64PFR0_EL1, ID_AA64ISAR0_EL1,
// ID_AA64ISAR1_EL1, ID_AA64MMFR1_EL1 or ID_AA64MMFR2_EL1 (reg without its
// Rt and L bits), as Linux shows them to user code: the fields of the
// enabled extensions, and the values it gives the fields that it hides.
// With every extension enabled, each is what an Apple M4 has under Linux,
// but for the algorithm of pointer authentication.
func (s *Interpreter) idRegister(reg uint32) uint64 {
	m := s.isa
	has := func(bit uint64) uint64 {
		if m&bit != 0 {
			return 1
		}
		return 0
	}
	switch reg {
	case 0xd5180400: // PFR0: AArch64 only at EL0 and EL1; FP and AdvSIMD with half precision; DIT
		return 0x11 | has(isaFP16)<<16 | has(isaFP16)<<20 | has(isaDIT)<<48
	case 0xd5180600: // ISAR0
		return (m&1)*(1+(m>>1&1))<<4 | (m>>2&1)<<8 | (m>>3&1)*(1+(m>>6&1))<<12 | (m>>4&1)<<16 | (m>>5&1)<<21 | (m>>7&1)<<32 |
			has(isaRDM)<<28 | has(isaDotProd)<<44 | has(isaFHM)<<48 | has(isaFlagM)*(1+has(isaFlagM2))<<52
	case 0xd5180620: // ISAR1: API and GPI, an algorithm of the implementation's
		return has(isaDPB)*(1+has(isaDPB2)) | has(isaPAuth)<<8 | has(isaJSCVT)<<12 | has(isaFCMA)<<16 |
			has(isaLRCPC)*(1+has(isaLRCPC2))<<20 | has(isaPAuth)<<28 | has(isaFRINTTS)<<32 | has(isaSB)<<36 | has(isaBF16)<<44
	case 0xd5180720: // MMFR1: AFP
		return has(isaAFP) << 44
	case 0xd5180740: // MMFR2: AT
		return has(isaLSE2) << 32
	}
	return 0
}

// misaligned says whether an access of n bytes at va that is single-copy
// atomic takes an alignment fault: one that is not aligned to its size,
// and with LSE2 only one that leaves the 16 aligned bytes it starts in (the
// processor's SCTLR_EL1.nAA is 0, as Linux has it).
func (s *Interpreter) misaligned(va uint64, n int) bool {
	if va&uint64(n-1) == 0 {
		return false
	}
	return s.isa&isaLSE2 == 0 || va&15+uint64(n) > 16
}

// systemV86 runs the system instructions of the extensions. done says that
// i is one of them.
func (s *Interpreter) systemV86(i uint32) (ok, done bool) {
	f := &s.r.flags
	switch {
	case i&0xfffff01f == 0xd503201f: // hints: those of pointer authentication
		if s.isa&isaPAuth == 0 || !pacHint(i) {
			return false, false
		}
		s.pacHint(i)
	case i == 0xd50330ff: // sb
		return s.isa&isaSB != 0, true
	case i == 0xd500401f: // cfinv
		if s.isa&isaFlagM == 0 {
			return false, true
		}
		*f ^= 1 << 29
	case i == 0xd500403f, i == 0xd500405f: // xaflag, axflag
		if s.isa&isaFlagM2 == 0 {
			return false, true
		}
		*f = flagsV86(i, *f)
	case i&^0x100 == 0xd503405f: // msr dit, #imm
		if s.isa&isaDIT == 0 {
			return false, true
		}
		s.r.pstate = i >> 8 & 1 << 24
	case i&^0x20001f == 0xd51b42a0: // msr dit, xt; mrs xt, dit
		if s.isa&isaDIT == 0 {
			return false, true
		}
		if i>>21&1 != 0 {
			s.put(i&31, uint64(s.r.pstate&pstateDIT))
		} else {
			s.r.pstate = uint32(s.x(i&31)) & pstateDIT
		}
	case i&^31 == 0xd50b7c20, i&^31 == 0xd50b7d20: // dc cvap, dc cvadp: as dc cvac
		if s.isa&isaDPB == 0 || i&^31 == 0xd50b7d20 && s.isa&isaDPB2 == 0 {
			return false, true
		}
		s.page(s.x(i&31), 0)
	default:
		return false, false
	}
	return true, true
}

// flagsV86 is NZCV after XAFLAG or AXFLAG, which convert the flags of a
// floating-point comparison between Arm's form and another.
func flagsV86(i uint32, f uint32) uint32 {
	n, z, c, v := f>>31&1, f>>30&1, f>>29&1, f>>28&1
	if i == 0xd500403f { // xaflag
		n, z, c, v = (c^1)&(z^1), z&c, c|z, (c^1)&z
	} else { // axflag
		n, z, c, v = 0, z|v, c&(v^1), 0
	}
	return n<<31 | z<<30 | c<<29 | v<<28 | f&0x0fffffff
}

// integerV86 runs the data processing of the extensions on general
// registers, which regOnly does not accept.
func (s *Interpreter) integerV86(i uint32) bool {
	switch {
	case i&0xffe07c10 == 0xba000400: // rmif xn, #shift, #mask
		if s.isa&isaFlagM == 0 {
			return false
		}
		tmp := uint32(rotate(s.x(i>>5&31), i>>15&63, 64)) & 15
		keep := ^(i & 15 << 28)
		s.r.flags = s.r.flags&keep | tmp<<28&^keep
	case i&0xffffbc1f == 0x3a00080d: // setf8, setf16 wn
		if s.isa&isaFlagM == 0 {
			return false
		}
		msb := 7 + 8*(i>>14&1)
		x := s.x(i >> 5 & 31)
		n := uint32(x>>msb) & 1
		z := uint32(bool64(x&mask(msb+1) == 0))
		v := uint32(x>>(msb+1)^x>>msb) & 1
		s.r.flags = n<<31 | z<<30 | s.r.flags&(1<<29) | v<<28
	case i&0xffff0000 == 0xdac10000, i&0xffe0fc00 == 0x9ac03000:
		return s.pacData(i)
	default:
		return false
	}
	return true
}

// ldaprWord is the LDAR of the same register, size and base as an LDAPR:
// with one CPU, ordering is all that they differ in.
func ldaprWord(i uint32) uint32 { return 0x08dffc00 | i&(3<<30|31<<5|31) }

// isLDAPR says whether i is LDAPR, LDAPRH or LDAPRB.
func isLDAPR(i uint32) bool { return i&0x3ffffc00 == 0x38bfc000 }

// rcpcWord is the LDUR or STUR that does what an LDAPUR or STLUR does, but
// for ordering and alignment; ok is false for an encoding that is not
// allocated.
func rcpcWord(i uint32) (w uint32, ok bool) {
	if i&0x3f200c00 != 0x19000000 || i>>26&1 != 0 {
		return 0, false
	}
	if size, opc := i>>30, i>>22&3; size == 3 && opc >= 2 || size == 2 && opc == 3 {
		return 0, false
	}
	return i&^0x3f000000 | 0x38000000, true
}

// ldapr runs LDAPR as LDAR.
func (s *Interpreter) ldapr(i uint32) bool {
	return s.isa&isaLRCPC != 0 && s.atomic(ldaprWord(i))
}

// memoryV86 runs the loads and stores of the extensions that decodeMem does
// not accept: LDAPUR, STLUR, LDRAA and LDRAB.
func (s *Interpreter) memoryV86(i uint32) bool {
	if w, ok := rcpcWord(i); ok {
		if s.isa&isaLRCPC2 == 0 {
			return false
		}
		va := s.base(i>>5&31) + uint64(sext(i>>12&0x1ff, 9))
		if s.misaligned(va, 1<<(i>>30)) {
			s.stop, s.addr = evMisaligned, va
			return true
		}
		return s.memory(w)
	}
	if i&0xff200400 == 0xf8200400 {
		return s.ldra(i)
	}
	return false
}

// isRDMDot says whether i is an instruction of RDM or of DotProd, whose
// words ARMv8.0 has not allocated: SQRDMLAH, SQRDMLSH, SDOT or UDOT.
func isRDMDot(i uint32) bool {
	switch {
	case i&0x9f208400 == 0x0e008400: // three registers, vector
		op := i >> 11 & 15
		return op == 2 || op < 2 && i>>29&1 != 0
	case i&0xdf208400 == 0x5e008400: // three registers, scalar
		return i>>12&7 == 0 && i>>29&1 != 0
	case i&0x9f000400 == 0x0f000000: // by element, vector
		op := i >> 12 & 15
		return op == 14 || (op == 13 || op == 15) && i>>29&1 != 0
	case i&0xdf000400 == 0x5f000000: // by element, scalar
		op := i >> 12 & 15
		return (op == 13 || op == 15) && i>>29&1 != 0
	}
	return false
}

// rdmDot runs one of isRDMDot's instructions.
func (s *Interpreter) rdmDot(i uint32) bool {
	size := i >> 22 & 3
	rd, rn, rm := i&31, i>>5&31, i>>16&31
	scalar := i>>28&1 != 0
	index := -1
	dot := false
	if i>>24&1 == 0 { // three registers
		dot = i>>11&15 == 2
	} else {
		dot = i>>12&15 == 14
		switch size {
		case 1:
			index, rm = int(i>>11&1<<2|i>>20&3), rm&15
		case 2:
			index = int(i>>11&1<<1 | i>>21&1)
		}
	}
	if dot && (size != 2 || s.isa&isaDotProd == 0) || !dot && (size == 0 || size == 3 || s.isa&isaRDM == 0) {
		return false
	}
	n, m, d := s.r.v[rn], s.r.v[rm], s.r.v[rd]
	var out [16]byte
	width := 8 << (i >> 30 & 1)
	if dot {
		unsigned := i>>29&1 != 0
		for e := 0; e < width/4; e++ {
			acc := le.Uint32(d[4*e:])
			j := e
			if index >= 0 {
				j = index
			}
			for k := range 4 {
				x, y := n[4*e+k], m[4*j+k]
				if unsigned {
					acc += uint32(x) * uint32(y)
				} else {
					acc += uint32(int32(int8(x)) * int32(int8(y)))
				}
			}
			le.PutUint32(out[4*e:], acc)
		}
		s.r.v[rd] = out
		return true
	}
	// SQRDMLAH and SQRDMLSH: the doubled product, rounded, added to or
	// taken from the destination's element shifted up, and the high half
	// of that saturated. The low half is zero, so the sum is the element
	// plus the rounded product shifted down.
	sub := i>>24&1 == 0 && i>>11&1 != 0 || i>>24&1 != 0 && i>>13&1 != 0
	bytes := 1 << size
	w := uint32(8 * bytes)
	if scalar {
		width = bytes
	}
	for e := 0; e < width/bytes; e++ {
		j := e
		if index >= 0 {
			j = index
		}
		a := signed(readLane(n[e*bytes:][:bytes]), w)
		b := signed(readLane(m[j*bytes:][:bytes]), w)
		c := signed(readLane(d[e*bytes:][:bytes]), w)
		p := a * b
		if sub {
			p = -p
		}
		writeLane(out[e*bytes:][:bytes], s.satSigned(c+(p+1<<(w-2))>>(w-1), w))
	}
	s.r.v[rd] = out
	return true
}
