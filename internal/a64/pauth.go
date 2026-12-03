//go:build amd64 || arm64

package a64

// Pointer authentication (FEAT_PAuth, without EPAC, PAuth2 or FPAC) with an
// IMPLEMENTATION DEFINED algorithm whose code is always zero: AddPAC, Auth
// and Strip of the Arm ARM where ComputePAC returns 0 for every key and
// modifier. So a pointer whose bits 55 to 48 are all zero or all one is
// left as it is by every PAC*, AUT* and XPAC*, which translated code relies
// on; it leaves the other pointers to the interpreter.
//
// The address space is Linux's for user code: 48-bit virtual addresses in
// each half (TCR_EL1.T0SZ and T1SZ are 16), so the code is in bits 54 to 48,
// and also in 63 to 56 where the top byte is part of the address. Linux sets
// TBI0, TBI1 and TBID1: the top byte is ignored in every data pointer, and
// in a code pointer whose bit 55 is 0.

// pacLow are the bits of a pointer that are its address.
const pacLow = 1<<48 - 1

// pacTBI says whether the top byte of ptr is ignored, so that it is no part
// of the code.
func pacTBI(ptr uint64, data bool) bool { return data || ptr>>55&1 == 0 }

// extension is bit 55 of ptr copied into every bit.
func extension(ptr uint64) uint64 { return -(ptr >> 55 & 1) }

// addPAC inserts the code, zero, into ptr. A pointer whose extension bits
// are not all equal (not canonical) gets the code with its top bit
// inverted, so that it fails authentication.
func addPAC(ptr uint64, data bool) uint64 {
	sel := ptr & (1 << 55)
	if pacTBI(ptr, data) {
		code := uint64(0)
		if ext := ptr >> 48 & 0xff; ext != 0 && ext != 0xff {
			code = 1 << 54
		}
		return ptr&(0xff<<56) | sel | code | ptr&pacLow
	}
	code := uint64(0)
	if ext := ptr >> 48; ext != 0 && ext != 0xffff {
		code = 1 << 62
	}
	return code | sel | ptr&pacLow
}

// auth checks the code in ptr. A good one is replaced with the extension.
// A bad one leaves the error code of the key in the two bits below the
// top of the code (01 for key A, 10 for key B), which makes the pointer
// fault when it is used.
func auth(ptr uint64, data, keyB bool) uint64 {
	errCode := uint64(1)
	if keyB {
		errCode = 2
	}
	plain := strip(ptr, data)
	if pacTBI(ptr, data) {
		if ptr>>48&0x7f == 0 {
			return plain
		}
		return plain&^(3<<53) | errCode<<53
	}
	if ptr>>48&0x7f == 0 && ptr>>56 == 0 {
		return plain
	}
	return plain&^(3<<61) | errCode<<61
}

// strip replaces the code in ptr with the extension.
func strip(ptr uint64, data bool) uint64 {
	ext := extension(ptr)
	if pacTBI(ptr, data) {
		return ptr&(0xff<<56) | ext&(0xff<<48) | ptr&pacLow
	}
	return ext&^pacLow | ptr&pacLow
}
