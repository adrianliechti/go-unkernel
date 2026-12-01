//go:build amd64 || arm64

package a64

// Pointer authentication (FEAT_PAuth, without EPAC, PAuth2 or FPAC) with an
// algorithm of the implementation's whose code is always zero: AddPAC, Auth
// and Strip of the Arm ARM where ComputePAC returns 0, for any key and
// modifier. A pointer whose bits 55 to 48 are zero is what every PAC*, AUT*
// and XPAC* leaves as it is; translated code relies on that, and runs the
// interpreter for the others.
//
// The address space is Linux's for user code: 48 bits of virtual address
// in each half (TCR_EL1.T0SZ and T1SZ are 16), so that the code is in bits
// 54 to 48, and below 64 where the top byte is part of the address. Linux
// sets TCR_EL1.TBI0, TBI1 and TBID1: the top byte is ignored in every data
// pointer, and in a code pointer of the lower half, whose bit 55 is 0.

// pacTBI says whether ptr has its top byte ignored, so that the code does
// not take it.
func pacTBI(ptr uint64, data bool) bool { return data || ptr>>55&1 == 0 }

const pacLow = 1<<48 - 1

// addPAC is AddPAC: a pointer with a good extension (bits 55 to 48, or 63
// to 48 without TBI, all equal) gets the code, zero, in bits 54 to 48 (and
// 63 to 56). One with a bad extension gets the code with its bit 54 (62)
// inverted, which makes it bad for Auth.
func addPAC(ptr uint64, data bool) uint64 {
	sel := ptr >> 55 & 1
	if pacTBI(ptr, data) {
		var pac uint64
		if ext := ptr >> 48 & 0xff; ext != 0 && ext != 0xff {
			pac = 1 << 54
		}
		return ptr&(0xff<<56) | sel<<55 | pac | ptr&pacLow
	}
	var pac uint64
	if ext := ptr >> 48; ext != 0 && ext != 0xffff {
		pac = 1 << 62
	}
	return pac | sel<<55 | ptr&pacLow
}

// auth is Auth: a pointer whose code matches gets its extension back. One
// that does not gets the error code of its key in bits 54 and 53 (62 and 61
// without TBI): 01 for key A, 10 for key B. Such a pointer is not canonical
// and faults when it is used.
func auth(ptr uint64, data, keyB bool) uint64 {
	ext := -(ptr >> 55 & 1)
	code := uint64(1)
	if keyB {
		code = 2
	}
	if pacTBI(ptr, data) {
		orig := ptr&(0xff<<56) | ext&(0xff<<48) | ptr&pacLow
		if ptr>>48&0x7f == 0 {
			return orig
		}
		return orig&^(3<<53) | code<<53
	}
	orig := ext&^pacLow | ptr&pacLow
	if ptr>>48&0x7f == 0 && ptr>>56 == 0 {
		return orig
	}
	return orig&^(3<<61) | code<<61
}

// strip is Strip: the pointer with the extension in place of its code.
func strip(ptr uint64, data bool) uint64 {
	ext := -(ptr >> 55 & 1)
	if pacTBI(ptr, data) {
		return ptr&(0xff<<56) | ext&(0xff<<48) | ptr&pacLow
	}
	return ext&^pacLow | ptr&pacLow
}

// pacHint says whether a hint is one of pointer authentication: XPACLRI,
// PACIA1716 to AUTIB1716 and PACIAZ to AUTIBSP. The other hints of the
// space stay NOPs.
func pacHint(i uint32) bool {
	switch op := i >> 5 & 0x7f; {
	case op == 7, op == 8, op == 10, op == 12, op == 14:
		return true
	case op >= 24 && op <= 31:
		return true
	}
	return false
}

// hintReg is the register a hint of pointer authentication changes.
func hintReg(i uint32) uint32 {
	if op := i >> 5 & 0x7f; op >= 8 && op < 16 {
		return 17
	}
	return 30
}

// pacHint runs one: PAC* and AUT* of X17 (modifier X16) or of X30
// (modifier zero or SP), with the instruction keys, and XPACLRI.
func (s *Interpreter) pacHint(i uint32) {
	op := i >> 5 & 0x7f
	r := hintReg(i)
	v := s.r.x[r]
	switch {
	case op == 7:
		v = strip(v, false)
	case op&4 == 0:
		v = addPAC(v, false)
	default:
		v = auth(v, false, op&2 != 0)
	}
	s.r.x[r] = v
}

// pacData runs PACIA to AUTDB, their Z forms, XPACI, XPACD and PACGA.
func (s *Interpreter) pacData(i uint32) bool {
	if s.isa&isaPAuth == 0 {
		return false
	}
	rd := i & 31
	if i&0xffe0fc00 == 0x9ac03000 { // pacga: the code in the upper half
		s.put(rd, 0)
		return true
	}
	op := i >> 10 & 0x3f
	if op >= 18 || op >= 8 && i>>5&31 != 31 {
		return false
	}
	v := s.x(rd)
	switch {
	case op >= 16:
		v = strip(v, op == 17)
	case op&4 == 0:
		v = addPAC(v, op&2 != 0)
	default:
		v = auth(v, op&2 != 0, op&1 != 0)
	}
	s.put(rd, v)
	return true
}

// pacBranch runs BRAA, BRAB, BLRAA, BLRAB, their Z forms, RETAA and RETAB:
// a branch to the authenticated target.
func (s *Interpreter) pacBranch(i uint32) bool {
	if s.isa&isaPAuth == 0 {
		return false
	}
	rn := i >> 5 & 31
	switch {
	case i&0xfffff800 == 0xd71f0800, i&0xfffff800 == 0xd73f0800: // braa, blraa: modifier xm|sp
	case i&0xfffff81f == 0xd61f081f, i&0xfffff81f == 0xd63f081f: // braaz, blraaz
	case i&0xfffffbff == 0xd65f0bff: // retaa
		rn = 30
	default:
		return false
	}
	s.next = auth(s.x(rn), false, i>>10&1 != 0)
	if i>>21&1 != 0 {
		s.r.x[30] = s.r.pc + 4
	}
	return true
}

// ldraOffset is the offset of LDRAA and LDRAB: S:imm9, in doublewords.
func ldraOffset(i uint32) int64 { return sext(i>>22&1<<9|i>>12&0x1ff, 10) << 3 }

// ldra runs LDRAA and LDRAB: a load from the authenticated base (with the
// data keys and modifier zero) plus the offset, which the pre-indexed form
// writes back. A loaded base stays as it was loaded.
func (s *Interpreter) ldra(i uint32) bool {
	if s.isa&isaPAuth == 0 {
		return false
	}
	rn, rt := i>>5&31, i&31
	va := auth(s.base(rn), true, i>>23&1 != 0) + uint64(ldraOffset(i))
	var buf [8]byte
	if !s.transfer(va, buf[:], false) {
		return true
	}
	s.put(rt, le.Uint64(buf[:]))
	if i>>11&1 != 0 && (rn != rt || rn == 31) {
		s.putBase(rn, va)
	}
	return true
}

// ldraWord is the LDR that loads what LDRAA or LDRAB does from a base
// whose code is right, with the same writeback; ok is false for an offset
// that no LDR has.
func ldraWord(i uint32) (w uint32, ok bool) {
	off, base := ldraOffset(i), i&(31<<5|31)
	switch {
	case i>>11&1 != 0: // pre-indexed
		if off < -256 || off > 255 {
			return 0, false
		}
		return 0xf8400c00 | uint32(off)&0x1ff<<12 | base, true
	case off >= 0:
		return 0xf9400000 | uint32(off/8)<<10 | base, true
	case off >= -256:
		return 0xf8400000 | uint32(off)&0x1ff<<12 | base, true
	}
	return 0, false
}
