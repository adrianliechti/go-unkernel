package a64

import (
	"math/bits"

	"golang.org/x/sys/cpu"
)

// AdvSIMD on x86-64, for the integer instructions that C libraries and
// checksums run most. A V register is loaded into XMM0 to XMM3, worked on
// with SSE up to 4.2, and written back whole. None of this depends on the
// guest's FPCR or raises anything.

var (
	hostCLMUL = cpu.X86.HasPCLMULQDQ
	hostAES   = cpu.X86.HasAES
	hostSHA   = hasSHA()
)

// cpuid runs the CPUID instruction.
func cpuid(leaf, sub uint32) (a, b, c, d uint32)

// hasSHA says whether the processor has the SHA extensions.
func hasSHA() bool {
	if most, _, _, _ := cpuid(0, 0); most < 7 {
		return false
	}
	_, b, _, _ := cpuid(7, 0)
	return b>>29&1 != 0
}

// hostOK says whether the processor has what the translations use.
func hostOK() bool { return cpu.X86.HasSSSE3 && cpu.X86.HasSSE41 && cpu.X86.HasSSE42 }

func (t *translator) vload(x, n uint8)      { t.sse(0xf3, false, x, vreg(n, 0), 0x6f) } // movdqu
func (t *translator) p(op byte, d, s uint8) { t.sse(0x66, false, d, xr(s), op) }
func (t *translator) p38(op byte, d, s uint8) {
	t.ins(0x66, false, d, xr(s), 0x0f, 0x38, op)
}

// pshift shifts the elements of x: group 0x71 words, 0x72 doublewords, 0x73
// quadwords; ext 2 right, 4 right with sign, 6 left, 3 the register by bytes.
func (t *translator) pshift(group byte, ext, x, n uint8) {
	t.ins(0x66, false, ext, xr(x), 0x0f, group)
	t.raw(n)
}

func (t *translator) ones(x uint8) { t.p(0x76, x, x) }

// vstore writes XMM0 to V register rd: all of it, or its low half with the
// high one clear.
func (t *translator) vstore(whole bool, rd uint8) {
	if !whole {
		t.sse(0xf3, false, 0, xr(0), 0x7e) // movq xmm0, xmm0
	}
	t.sse(0xf3, false, 0, vreg(rd, 0), 0x7f)
}

// Instructions by element size, where they are not four in a row. A zero
// has none in SSE; 0x100 and up are in the 0F38 map.
var (
	pcmpeq = [4]uint16{0x74, 0x75, 0x76, 0x129}
	pcmpgt = [4]uint16{0x64, 0x65, 0x66, 0x137}
	pmaxu  = [4]uint16{0xde, 0x13e, 0x13f, 0}
	pminu  = [4]uint16{0xda, 0x13a, 0x13b, 0}
	pmaxs  = [4]uint16{0x13c, 0xee, 0x13d, 0}
	pmins  = [4]uint16{0x138, 0xea, 0x139, 0}
	padd   = [4]uint16{0xfc, 0xfd, 0xfe, 0xd4}
	psub   = [4]uint16{0xf8, 0xf9, 0xfa, 0xfb}
	punpkl = [4]uint16{0x60, 0x61, 0x62, 0x6c}
	punpkh = [4]uint16{0x68, 0x69, 0x6a, 0x6d}
)

func (t *translator) px(op uint16, d, s uint8) bool {
	switch {
	case op == 0:
		return false
	case op >= 0x100:
		t.p38(byte(op), d, s)
	default:
		t.p(byte(op), d, s)
	}
	return true
}

// narrow packs the low halves of XMM0's elements, of 16 << size bits, into
// its low 64 bits. It uses XMM2.
func (t *translator) narrow(size uint32) {
	switch size {
	case 0:
		t.ones(2)
		t.pshift(0x71, 2, 2, 8)
		t.p(0xdb, 0, 2) // pand
		t.p(0x67, 0, 0) // packuswb
	case 1:
		t.ones(2)
		t.pshift(0x72, 2, 2, 16)
		t.p(0xdb, 0, 2)
		t.p38(0x2b, 0, 0) // packusdw
	default:
		t.ins(0x66, false, 0, xr(0), 0x0f, 0x70) // pshufd: doublewords 0 and 2
		t.raw(0x08)
	}
}

// spread copies the low bytes of rax over all of it. It uses rcx.
func (t *translator) spread(bytes uint8) {
	switch bytes {
	case 1:
		t.movzx8(rax, xr(rax))
		t.movAbs(rcx, 0x0101010101010101)
		t.imul(true, rax, xr(rcx))
	case 2:
		t.movzx16(rax, xr(rax))
		t.movAbs(rcx, 0x0001000100010001)
		t.imul(true, rax, xr(rcx))
	case 4:
		t.mov(false, rax, xr(rax))
		t.mov(true, rcx, xr(rax))
		t.shift(xShl, true, xr(rcx), 32)
		t.alu(xOr, true, rax, xr(rcx))
	}
}

// long translates the instructions whose elements are twice as wide in the
// result as in an operand, or half as wide: sums, differences and products
// of the low halves of two vectors, or of their high halves.
func (t *translator) long(inst uint32) bool {
	rd, rn, rm := uint8(inst&31), uint8(inst>>5&31), uint8(inst>>16&31)
	q, u, size := inst>>30&1 != 0, inst>>29&1 != 0, inst>>22&3
	wide := size + 1
	// half loads the low or the high half of V register n, widened.
	half := func(x, n uint8) {
		op, at := [...]byte{0x30, 0x33, 0x35}[size], int32(0) // pmovzx
		if !u {
			op -= 0x10 // pmovsx
		}
		if q {
			at = 8
		}
		t.ins(0x66, false, x, vreg(n, at), 0x0f, 0x38, op)
	}
	sum := padd
	switch op := inst >> 12 & 0xf; op {
	case 2, 0: // ssubl, usubl; saddl, uaddl
		if op == 2 {
			sum = psub
		}
		half(0, rn)
		half(1, rm)
		t.px(sum[wide], 0, 1)
	case 3, 1: // ssubw, usubw; saddw, uaddw
		if op == 3 {
			sum = psub
		}
		t.vload(0, rn)
		half(1, rm)
		t.px(sum[wide], 0, 1)
	case 6, 4: // subhn, addhn: the high halves of the sums
		if u {
			return false // rounded
		}
		if op == 6 {
			sum = psub
		}
		t.vload(0, rn)
		t.vload(1, rm)
		t.px(sum[wide], 0, 1)
		t.pshift(0x71+byte(size), 2, 0, 8<<size)
		t.narrow(size)
		if q { // into the high half, and the low one stays
			t.sse(0x66, false, 0, vreg(rd, 8), 0xd6) // movq
			return true
		}
		t.vstore(false, rd)
		return true
	case 8, 10, 12: // mlal, mlsl, mull
		half(0, rn)
		half(1, rm)
		switch {
		case size == 0:
			t.p(0xd5, 0, 1) // pmullw
		case size == 1:
			t.p38(0x40, 0, 1) // pmulld
		case u:
			t.p(0xf4, 0, 1) // pmuludq
		default:
			t.p38(0x28, 0, 1) // pmuldq
		}
		if op != 12 {
			if op == 10 {
				sum = psub
			}
			t.vload(1, rd)
			t.px(sum[wide], 1, 0)
			t.p(0x6f, 0, 1)
		}
	default:
		return false
	}
	t.vstore(true, rd)
	return true
}

// shufps picks two doublewords of d and then two of s, by imm.
func (t *translator) shufps(d, s, imm uint8) {
	t.sse(0, false, d, xr(s), 0xc6)
	t.raw(imm)
}

// crypto translates SHA-256 and AES with the processor's own instructions
// for them, if it has them.
func (t *translator) crypto(inst uint32) bool {
	rd, rn, rm := uint8(inst&31), uint8(inst>>5&31), uint8(inst>>16&31)
	switch {
	case !hostSHA && inst>>24 == 0x5e, !hostAES && inst>>24 == 0x4e:
		return false
	case inst&0xffe0ec00 == 0x5e004000: // sha256h, sha256h2: four rounds
		// The guest has the state as ABCD and EFGH, and each of the two
		// instructions returns one half of it. The host wants ABEF and
		// CDGH, from the top down, and returns both.
		second := inst>>12&1 != 0
		abcd, efgh := rd, rn
		if second {
			abcd, efgh = rn, rd
		}
		t.vload(3, abcd)
		t.vload(1, efgh)
		t.p(0x6f, 2, 1)
		t.shufps(1, 3, 0x11)                        // F E B A
		t.shufps(2, 3, 0xbb)                        // H G D C
		t.vload(0, rm)                              // the next four words, with their constants
		t.ins(0, false, 2, xr(1), 0x0f, 0x38, 0xcb) // sha256rnds2: two rounds
		t.ins(0x66, false, 0, xr(0), 0x0f, 0x70)    // pshufd: the other two words
		t.raw(0x0e)
		t.ins(0, false, 1, xr(2), 0x0f, 0x38, 0xcb)
		if second {
			t.shufps(1, 2, 0x11) // E F G H
		} else {
			t.shufps(1, 2, 0xbb) // A B C D
		}
		t.p(0x6f, 0, 1)
	case inst&0xfffffc00 == 0x5e282800: // sha256su0
		t.vload(0, rd)
		t.vload(1, rn)
		t.ins(0, false, 0, xr(1), 0x0f, 0x38, 0xcc) // sha256msg1
	case inst&0xffe0fc00 == 0x5e006000: // sha256su1
		t.vload(0, rd)
		t.vload(3, rn)
		t.vload(1, rm)
		t.p(0x6f, 2, 1)
		t.ins(0x66, false, 2, xr(3), 0x0f, 0x3a, 0x0f) // palignr: n's last three words and m's first
		t.raw(4)
		t.p(0xfe, 0, 2)                             // paddd
		t.ins(0, false, 0, xr(1), 0x0f, 0x38, 0xcd) // sha256msg2
	case inst&0xfffffc00 == 0x4e284800, inst&0xfffffc00 == 0x4e285800: // aese, aesd
		// The guest adds the key before the round and the host after it.
		t.vload(0, rd)
		t.vload(1, rn)
		t.p(0xef, 0, 1)
		t.p(0xef, 1, 1)
		t.p38(0xdd+byte(inst>>12&1)*2, 0, 1) // aesenclast, aesdeclast
	case inst&0xfffffc00 == 0x4e286800: // aesmc: undo a last round, and do a whole one
		t.vload(0, rn)
		t.p(0xef, 1, 1)
		t.p38(0xdf, 0, 1) // aesdeclast
		t.p38(0xdc, 0, 1) // aesenc
	case inst&0xfffffc00 == 0x4e287800: // aesimc
		t.vload(0, rn)
		t.p38(0xdb, 0, 0)
	default:
		return false
	}
	t.vstore(true, rd)
	return true
}

// crcFold is what CRC-32 needs to take 64 bits at once: x^96 divided by the
// polynomial, without the x^64 of the quotient, the coefficient of x^k being
// bit 63-k as in every value of this checksum.
var crcFold = func() (u uint64) {
	var r uint64
	for i := 96; i >= 0; i-- {
		r <<= 1
		if i == 96 {
			r |= 1
		}
		if r>>32&1 != 0 {
			r ^= 0x104c11db7
			if i < 64 {
				u |= 1 << (63 - uint(i))
			}
		}
	}
	return
}()

// crc32 leaves in rax the CRC-32 of general register rn with the low bits
// bits of rm added to it. The host has an instruction for the other
// polynomial only, so this is two carry-less multiplications: the first
// gives the quotient of the 64 bits by the polynomial, the second what that
// quotient leaves of them. Fewer bits than 64 go in at the top, and what
// they do not reach of the old value is added to the result.
func (t *translator) crc32(bits uint8, rn, rm uint8) {
	t.load(false, rax, rn, false)
	t.load(true, rcx, rm, false)
	switch bits {
	case 8:
		t.movzx8(rcx, xr(rcx))
	case 16:
		t.movzx16(rcx, xr(rcx))
	case 32:
		t.mov(false, rcx, xr(rcx))
	}
	t.alu(xXor, true, rax, xr(rcx))
	if bits < 32 {
		t.mov(true, rdx, xr(rax))
		t.shift(xShr, true, xr(rdx), bits)
	}
	if bits < 64 {
		t.shift(xShl, true, xr(rax), 64-bits)
	}
	t.sse(0x66, true, 0, xr(rax), 0x6e) // movq xmm0, rax
	t.movAbs(rcx, crcFold)
	t.sse(0x66, true, 1, xr(rcx), 0x6e)
	t.ins(0x66, false, 1, xr(0), 0x0f, 0x3a, 0x44) // pclmulqdq
	t.raw(0)
	t.sse(0x66, true, 1, xr(rcx), 0x7e) // movq rcx, xmm1
	t.shift(xShl, true, xr(rcx), 1)
	t.alu(xXor, true, rax, xr(rcx)) // the quotient
	t.shift(xShr, true, xr(rax), 32)
	t.sse(0x66, true, 0, xr(rax), 0x6e)
	t.movAbs(rcx, 0xedb88320<<1)
	t.sse(0x66, true, 1, xr(rcx), 0x6e)
	t.ins(0x66, false, 0, xr(1), 0x0f, 0x3a, 0x44)
	t.raw(0)
	t.sse(0x66, true, 0, xr(rax), 0x7e)
	t.shift(xShr, true, xr(rax), 32)
	if bits < 32 {
		t.alu(xXor, true, rax, xr(rdx))
	}
}

// sha3 translates SHA-512 and the instructions of SHA-3 with general
// registers: a host has neither. Everything is read before anything is
// written, since the result may be one of the operands.
func (t *translator) sha3(inst uint32) bool {
	rd, rn, rm, ra := uint8(inst&31), uint8(inst>>5&31), uint8(inst>>16&31), uint8(inst>>10&31)
	lo, hi := func(r uint8) opnd { return vreg(r, 0) }, func(r uint8) opnd { return vreg(r, 8) }
	// big leaves in dst the three rotations of src that make one of the
	// large sigmas, a < b < c.
	big := func(dst, src, a, b, c uint8) {
		t.mov(true, dst, xr(src))
		t.shift(xRor, true, xr(dst), c-b)
		t.alu(xXor, true, dst, xr(src))
		t.shift(xRor, true, xr(dst), b-a)
		t.alu(xXor, true, dst, xr(src))
		t.shift(xRor, true, xr(dst), a)
	}
	// small leaves in dst one of the small sigmas of src: two rotations
	// and a shift.
	small := func(dst, src, tmp, a, b, by uint8) {
		t.mov(true, dst, xr(src))
		t.shift(xRor, true, xr(dst), a)
		t.mov(true, tmp, xr(src))
		t.shift(xRor, true, xr(tmp), b)
		t.alu(xXor, true, dst, xr(tmp))
		t.mov(true, tmp, xr(src))
		t.shift(xShr, true, xr(tmp), by)
		t.alu(xXor, true, dst, xr(tmp))
	}
	low, high := uint8(rax), uint8(rcx) // where the two halves of the result are
	switch {
	case inst&0xffe0fc00 == 0xce608000: // sha512h: two rounds' worth of E
		t.mov(true, rax, hi(rm))
		t.mov(true, rcx, lo(rn))
		t.mov(true, rdx, hi(rn))
		t.alu(xXor, true, rcx, xr(rdx)) // the choice between n's halves by m's high one
		t.alu(xAnd, true, rcx, xr(rax))
		t.alu(xXor, true, rcx, xr(rdx))
		t.alu(xAdd, true, rcx, hi(rd))
		big(rdx, rax, 14, 18, 41)
		t.alu(xAdd, true, rcx, xr(rdx)) // the high half
		t.mov(true, rdx, xr(rcx))
		t.alu(xAdd, true, rdx, lo(rm))
		t.mov(true, rsi, lo(rn))
		t.alu(xXor, true, rax, xr(rsi)) // the choice between m's high half and n's low one
		t.alu(xAnd, true, rax, xr(rdx))
		t.alu(xXor, true, rax, xr(rsi))
		t.alu(xAdd, true, rax, lo(rd))
		big(rsi, rdx, 14, 18, 41)
		t.alu(xAdd, true, rax, xr(rsi))
	case inst&0xffe0fc00 == 0xce608400: // sha512h2: and of A
		high = rdx
		t.mov(true, rax, lo(rm))
		t.mov(true, rcx, hi(rm))
		t.mov(true, rdx, lo(rn))
		t.mov(true, rsi, xr(rdx)) // the majority of n's low half and m's two
		t.alu(xXor, true, rsi, xr(rcx))
		t.alu(xAnd, true, rsi, xr(rax))
		t.alu(xAnd, true, rdx, xr(rcx))
		t.alu(xXor, true, rdx, xr(rsi))
		t.alu(xAdd, true, rdx, hi(rd))
		big(rsi, rax, 28, 34, 39)
		t.alu(xAdd, true, rdx, xr(rsi)) // the high half
		t.mov(true, rsi, xr(rax))       // the majority of it and m's two
		t.alu(xAnd, true, rsi, xr(rcx))
		t.alu(xXor, true, rax, xr(rcx))
		t.alu(xAnd, true, rax, xr(rdx))
		t.alu(xXor, true, rax, xr(rsi))
		t.alu(xAdd, true, rax, lo(rd))
		big(rsi, rdx, 28, 34, 39)
		t.alu(xAdd, true, rax, xr(rsi))
	case inst&0xffe0fc00 == 0xce608800: // sha512su1
		low, high = rdx, rax
		t.mov(true, rsi, lo(rn))
		small(rdx, rsi, rcx, 19, 61, 6)
		t.alu(xAdd, true, rdx, lo(rd))
		t.alu(xAdd, true, rdx, lo(rm))
		t.mov(true, rsi, hi(rn))
		small(rax, rsi, rcx, 19, 61, 6)
		t.alu(xAdd, true, rax, hi(rd))
		t.alu(xAdd, true, rax, hi(rm))
	case inst&0xfffffc00 == 0xcec08000: // sha512su0
		low, high = rcx, rdx
		t.mov(true, rsi, lo(rn))
		small(rdx, rsi, rcx, 1, 8, 7)
		t.mov(true, rax, hi(rd))
		t.alu(xAdd, true, rdx, xr(rax))
		small(rcx, rax, rsi, 1, 8, 7)
		t.alu(xAdd, true, rcx, lo(rd))
	case inst&0xffe0fc00 == 0xce608c00: // rax1: n with m rotated left by one
		for i, half := range [...]func(uint8) opnd{lo, hi} {
			dst := [...]uint8{rax, rcx}[i]
			t.mov(true, dst, half(rm))
			t.shift(xRol, true, xr(dst), 1)
			t.alu(xXor, true, dst, half(rn))
		}
	case inst&0xffe08000 == 0xce000000: // eor3
		for i, half := range [...]func(uint8) opnd{lo, hi} {
			dst := [...]uint8{rax, rcx}[i]
			t.mov(true, dst, half(rn))
			t.alu(xXor, true, dst, half(rm))
			t.alu(xXor, true, dst, half(ra))
		}
	case inst&0xffe08000 == 0xce200000: // bcax: n with what of m is not in a
		for i, half := range [...]func(uint8) opnd{lo, hi} {
			dst := [...]uint8{rax, rcx}[i]
			t.mov(true, dst, half(ra))
			t.not(true, xr(dst))
			t.alu(xAnd, true, dst, half(rm))
			t.alu(xXor, true, dst, half(rn))
		}
	case inst&0xffe00000 == 0xce800000: // xar: n with m, rotated right
		for i, half := range [...]func(uint8) opnd{lo, hi} {
			dst := [...]uint8{rax, rcx}[i]
			t.mov(true, dst, half(rn))
			t.alu(xXor, true, dst, half(rm))
			if by := uint8(inst >> 10 & 63); by != 0 {
				t.shift(xRor, true, xr(dst), by)
			}
		}
	default:
		return false
	}
	t.movTo(true, lo(rd), low)
	t.movTo(true, hi(rd), high)
	return true
}

// simd translates an AdvSIMD instruction, or reports false.
func (t *translator) simd(inst uint32) bool {
	rd, rn, rm := uint8(inst&31), uint8(inst>>5&31), uint8(inst>>16&31)
	q, u, size := inst>>30&1 != 0, inst>>29&1 != 0, inst>>22&3

	switch {
	case inst&0x9f200c00 == 0x0e200000 && size < 3:
		return t.long(inst)
	case inst&0xff200c00 == 0x5e000000, inst&0xfffe0c00 == 0x5e280800, inst&0xfffe0c00 == 0x4e280800:
		return t.crypto(inst)
	case inst>>24 == 0xce:
		return t.sha3(inst)
	case inst&0x9f200400 == 0x0e200400: // three registers of one kind
		t.vload(0, rn)
		t.vload(1, rm)
		ok := true
		switch op := inst >> 11 & 0x1f; {
		case op == 0x10 && !u:
			ok = t.px(padd[size], 0, 1)
		case op == 0x10:
			ok = t.px(psub[size], 0, 1)
		case op == 0x11 && u:
			ok = t.px(pcmpeq[size], 0, 1)
		case op == 0x11: // cmtst: where n and m share a bit
			t.p(0xdb, 0, 1) // pand
			t.p(0xef, 1, 1)
			ok = t.px(pcmpeq[size], 0, 1)
			t.ones(1)
			t.p(0xef, 0, 1)
		case op == 0x06 && !u: // cmgt
			ok = t.px(pcmpgt[size], 0, 1)
		case op == 0x07 && !u: // cmge: not m > n
			ok = t.px(pcmpgt[size], 1, 0)
			t.ones(0)
			t.p(0xef, 0, 1) // pxor
		case op == 0x07 && u: // cmhs: the larger is n
			t.p(0x6f, 2, 0) // movdqa
			ok = t.px(pmaxu[size], 0, 1) && t.px(pcmpeq[size], 0, 2)
		case op == 0x06 && u: // cmhi: the smaller is not n
			t.p(0x6f, 2, 0)
			ok = t.px(pminu[size], 0, 1) && t.px(pcmpeq[size], 0, 2)
			t.ones(1)
			t.p(0xef, 0, 1)
		case op == 0x13 && !u && size == 1:
			t.p(0xd5, 0, 1) // pmullw
		case op == 0x13 && !u && size == 2:
			t.p38(0x40, 0, 1) // pmulld
		case op == 0x0c && u:
			ok = t.px(pmaxu[size], 0, 1)
		case op == 0x0c:
			ok = t.px(pmaxs[size], 0, 1)
		case op == 0x0d && u:
			ok = t.px(pminu[size], 0, 1)
		case op == 0x0d:
			ok = t.px(pmins[size], 0, 1)
		case (op == 0x14 || op == 0x15) && u && size == 0:
			// umaxp, uminp of bytes: of each word's two, then the
			// words packed, n's first.
			t.ones(2)
			t.pshift(0x71, 2, 2, 8)
			for x := range uint8(2) {
				t.p(0x6f, 3, x)
				t.pshift(0x71, 2, 3, 8)
				t.p(0xdb, x, 2)
				if op == 0x14 {
					t.p(0xde, x, 3)
				} else {
					t.p(0xda, x, 3)
				}
			}
			t.p(0x67, 0, 1)
			ok = t.halves(q)
		case (op == 0x14 || op == 0x15) && size == 2:
			// maxp, minp of doublewords: the even ones with the odd ones
			pick := pmins
			switch {
			case op == 0x14 && u:
				pick = pmaxu
			case op == 0x14:
				pick = pmaxs
			case u:
				pick = pminu
			}
			t.p(0x6f, 2, 0)
			t.shufps(0, 1, 0x88)
			t.shufps(2, 1, 0xdd)
			ok = t.px(pick[size], 0, 2) && t.halves(q)
		case op == 0x17 && !u && (size == 1 || size == 2): // addp
			t.p38(byte(size), 0, 1) // phaddw, phaddd
			ok = t.halves(q)
		case op == 0x17 && !u && size == 0:
			// addp of bytes: each word becomes the sum of its two, and
			// the words are packed, n's first.
			t.ones(2)
			t.p38(0x1c, 2, 2) // pabsb: bytes of one
			t.ones(3)
			t.pshift(0x71, 2, 3, 8)
			for x := range uint8(2) {
				t.p38(0x04, x, 2) // pmaddubsw
				t.p(0xdb, x, 3)
			}
			t.p(0x67, 0, 1)
			ok = t.halves(q)
		case op == 0x17 && !u && q: // addp of quadwords
			t.p(0x6f, 2, 0)
			t.p(0x6c, 0, 1) // punpcklqdq
			t.p(0x6d, 2, 1) // punpckhqdq
			t.p(0xd4, 0, 2)
		default:
			return false
		}
		if !ok {
			return false
		}
		t.vstore(q, rd)

	case inst&0x9f3e0c00 == 0x0e200800: // two registers
		switch op := inst >> 12 & 0x1f; {
		case op == 0x09 && !u: // cmeq with zero
			t.vload(0, rn)
			t.p(0xef, 1, 1)
			if !t.px(pcmpeq[size], 0, 1) {
				return false
			}
		case op == 0x08 && !u: // cmgt with zero
			t.vload(0, rn)
			t.p(0xef, 1, 1)
			if !t.px(pcmpgt[size], 0, 1) {
				return false
			}
		case op == 0x0a && !u: // cmlt with zero
			t.vload(1, rn)
			t.p(0xef, 0, 0)
			if !t.px(pcmpgt[size], 0, 1) {
				return false
			}
		case op == 0x05 && !u && size == 0:
			// cnt: the bits of each byte, counted side by side
			for half := int32(0); half < 16; half += 8 {
				if half != 0 && !q {
					t.movImm(true, vreg(rd, 8), 0)
					break
				}
				t.mov(true, rax, vreg(rn, half))
				t.mov(true, rcx, xr(rax))
				t.shift(xShr, true, xr(rcx), 1)
				t.movAbs(rsi, 0x5555555555555555)
				t.alu(xAnd, true, rcx, xr(rsi))
				t.alu(xSub, true, rax, xr(rcx)) // of each two bits
				t.movAbs(rsi, 0x3333333333333333)
				t.mov(true, rcx, xr(rax))
				t.shift(xShr, true, xr(rcx), 2)
				t.alu(xAnd, true, rcx, xr(rsi))
				t.alu(xAnd, true, rax, xr(rsi))
				t.alu(xAdd, true, rax, xr(rcx)) // of each four
				t.mov(true, rcx, xr(rax))
				t.shift(xShr, true, xr(rcx), 4)
				t.alu(xAdd, true, rax, xr(rcx))
				t.movAbs(rsi, 0x0f0f0f0f0f0f0f0f)
				t.alu(xAnd, true, rax, xr(rsi))
				t.movTo(true, vreg(rd, half), rax)
			}
			return true
		case op == 0x05 && u && size == 0: // not
			t.vload(0, rn)
			t.ones(1)
			t.p(0xef, 0, 1)
		case op == 0x0b && u: // neg
			t.vload(1, rn)
			t.p(0xef, 0, 0)
			t.px(psub[size], 0, 1)
		case op == 0x12 && !u && !q: // xtn
			t.vload(0, rn)
			t.narrow(size)
		case op <= 1: // rev64, rev32, rev16: within each 64 bits
			span := 3 - uint32(op)<<1
			if u {
				span = 2
			}
			if op == 1 && u || span <= size {
				return false
			}
			for half := int32(0); half < 16; half += 8 {
				if half != 0 && !q {
					t.movImm(true, vreg(rd, 8), 0)
					break
				}
				t.mov(true, rax, vreg(rn, half))
				switch span<<4 | size {
				case 0x30: // bytes of 64
					t.bswap(true, rax)
				case 0x32: // doublewords of 64
					t.shift(xRor, true, xr(rax), 32)
				case 0x20: // bytes of 32
					t.bswap(true, rax)
					t.shift(xRor, true, xr(rax), 32)
				case 0x21, 0x10: // words of 32, bytes of 16: neighbours swap
					width, mask := uint8(16), uint64(0x0000ffff0000ffff)
					if span == 1 {
						width, mask = 8, 0x00ff00ff00ff00ff
					}
					t.movAbs(rsi, mask)
					t.mov(true, rcx, xr(rax))
					t.shift(xShr, true, xr(rcx), width)
					t.alu(xAnd, true, rcx, xr(rsi))
					t.alu(xAnd, true, rax, xr(rsi))
					t.shift(xShl, true, xr(rax), width)
					t.alu(xOr, true, rax, xr(rcx))
				default:
					return false
				}
				t.movTo(true, vreg(rd, half), rax)
			}
			return true
		default:
			return false
		}
		t.vstore(q, rd)

	case inst&0x9f800400 == 0x0f000400 && inst>>19&0xf != 0: // shifts by a constant
		hb := inst >> 16 & 0x7f
		size = uint32(bits.Len32(hb>>3)) - 1
		esize := uint32(8) << size
		right, left := uint8(2*esize-hb), uint8(hb-esize)
		t.vload(0, rn)
		switch op := inst >> 11 & 0x1f; {
		case op == 0x10 && !u && !q && size < 3: // shrn
			t.pshift(0x71+byte(size), 2, 0, right)
			t.narrow(size)
		case op == 0x00 && u && size > 0: // ushr
			t.pshift(0x70+byte(size), 2, 0, right)
		case op == 0x00 && !u && (size == 1 || size == 2): // sshr
			t.pshift(0x70+byte(size), 4, 0, right)
		case op == 0x0a && !u && size > 0: // shl
			t.pshift(0x70+byte(size), 6, 0, left)
		case op == 0x14 && size < 3: // sshll, ushll, and of the high half
			if q {
				t.pshift(0x73, 3, 0, 8)
			}
			if u {
				t.p38([...]byte{0x30, 0x33, 0x35}[size], 0, 0) // pmovzx
			} else {
				t.p38([...]byte{0x20, 0x23, 0x25}[size], 0, 0) // pmovsx
			}
			if left != 0 {
				t.pshift(0x71+byte(size), 6, 0, left)
			}
			q = true
		default:
			return false
		}
		t.vstore(q, rd)

	case inst&0xbf208c00 == 0x0e000800: // zip, uzp
		t.vload(0, rn)
		t.vload(1, rm)
		switch op := inst >> 12 & 7; {
		case op == 3: // zip1
			t.px(punpkl[size], 0, 1)
		case op == 7 && q: // zip2
			t.px(punpkh[size], 0, 1)
		case op == 7 && size < 3:
			t.px(punpkl[size], 0, 1)
			t.pshift(0x73, 3, 0, 8)
		case (op == 1 || op == 5) && size < 2: // uzp1, uzp2: the even or the odd elements
			group, width := byte(0x71)+byte(size), uint8(8)<<size
			if op == 5 {
				t.pshift(group, 2, 0, width)
				t.pshift(group, 2, 1, width)
			} else {
				t.ones(2)
				t.pshift(group, 2, 2, width)
				t.p(0xdb, 0, 2)
				t.p(0xdb, 1, 2)
			}
			if size == 0 {
				t.p(0x67, 0, 1)
			} else {
				t.p38(0x2b, 0, 1)
			}
			if !t.halves(q) {
				return false
			}
		case (op == 1 || op == 5) && size == 2: // of doublewords
			if op == 1 {
				t.shufps(0, 1, 0x88)
			} else {
				t.shufps(0, 1, 0xdd)
			}
			t.halves(q)
		case op == 1 && q: // of quadwords, as zip
			t.p(0x6c, 0, 1)
		case op == 5 && q:
			t.p(0x6d, 0, 1)
		default:
			return false
		}
		t.vstore(q, rd)

	case inst&0xbfe08400 == 0x2e000000: // ext: bytes of n from one on, then m's
		from := uint8(inst >> 11 & 0xf)
		if !q {
			if from > 7 {
				return false
			}
			t.mov(true, rax, vreg(rn, 0))
			if from != 0 {
				t.mov(true, rcx, vreg(rm, 0))
				t.shrd(true, xr(rax), rcx, 8*from)
			}
			t.setV(rd)
			return true
		}
		t.vload(0, rm)
		t.vload(1, rn)
		t.ins(0x66, false, 0, xr(1), 0x0f, 0x3a, 0x0f) // palignr
		t.raw(from)
		t.vstore(true, rd)

	case inst&0x9f000400 == 0x0f000000 && (size == 1 || size == 2):
		// mul, mla, mls by one element of m
		op := inst >> 12 & 0xf
		if !(op == 8 && !u || (op == 0 || op == 4) && u) {
			return false
		}
		index, bytes := inst>>11&1<<1|inst>>21&1, uint8(4)
		if size == 1 {
			index, bytes, rm = index<<1|inst>>20&1, 2, rm&15
		}
		t.loadSized(rax, vreg(rm, int32(index)*int32(bytes)), bytes)
		t.sse(0x66, false, 1, xr(rax), 0x6e) // movd xmm1, eax
		if size == 1 {
			t.sse(0xf2, false, 1, xr(1), 0x70) // pshuflw: the word four times
			t.raw(0)
		}
		t.sse(0x66, false, 1, xr(1), 0x70) // pshufd: and in every element
		t.raw(0)
		t.vload(0, rn)
		if size == 1 {
			t.p(0xd5, 0, 1) // pmullw
		} else {
			t.p38(0x40, 0, 1) // pmulld
		}
		if op != 8 {
			sum := padd
			if op == 4 {
				sum = psub
			}
			t.vload(1, rd)
			t.px(sum[size], 1, 0)
			t.p(0x6f, 0, 1)
		}
		t.vstore(q, rd)

	case inst&0xdf20fc00 == 0x5e208400 && size == 3: // add, sub of two 64-bit scalars
		t.mov(true, rax, vreg(rn, 0))
		if u {
			t.alu(xSub, true, rax, vreg(rm, 0))
		} else {
			t.alu(xAdd, true, rax, vreg(rm, 0))
		}
		t.setV(rd)

	case inst&0xfffffc00 == 0x5ef1b800: // addp of the two halves, to a scalar
		t.mov(true, rax, vreg(rn, 0))
		t.alu(xAdd, true, rax, vreg(rn, 8))
		t.setV(rd)

	case inst&0xdfc00400 == 0x5f400400: // shifts of a 64-bit scalar by a constant
		hb := inst >> 16 & 0x7f
		right, left := uint8(128-hb), uint8(hb-64)
		t.mov(true, rax, vreg(rn, 0))
		switch op := inst >> 11 & 0x1f; {
		case op == 0x0a && !u: // shl
			if left != 0 {
				t.shift(xShl, true, xr(rax), left)
			}
		case op == 0 && u && right == 64: // ushr of everything
			t.movAbs(rax, 0)
		case op == 0 && u:
			t.shift(xShr, true, xr(rax), right)
		case op == 0: // sshr
			t.shift(xSar, true, xr(rax), min(right, 63))
		default:
			return false
		}
		t.setV(rd)

	case inst&0x9fe08400 == 0x0e000400: // moves of one element
		imm5, imm4 := inst>>16&31, inst>>11&0xf
		p := uint32(bits.TrailingZeros32(imm5))
		if p > 3 {
			return false
		}
		bytes, at := uint8(1)<<p, int32(imm5>>(p+1))<<p
		switch {
		case u: // ins from an element
			t.loadSized(rcx, vreg(rn, int32(imm4>>p)<<p), bytes)
			t.storeSized(vreg(rd, at), rcx, bytes)
		case imm4 == 0: // dup of an element
			t.loadSized(rax, vreg(rn, at), bytes)
			t.spread(bytes)
			t.vector(inst, rd)
		case imm4 == 3: // ins from a general register
			t.load(true, rcx, rn, false)
			t.storeSized(vreg(rd, at), rcx, bytes)
		case imm4 == 7: // umov
			t.loadSized(rax, vreg(rn, at), bytes)
			t.store(rd, false, rax)
		case imm4 == 5 && bytes < 8: // smov
			switch bytes {
			case 1:
				t.movsx8(q, rax, vreg(rn, at))
			case 2:
				t.movsx16(q, rax, vreg(rn, at))
			default:
				t.movsxd(rax, vreg(rn, at))
			}
			t.store(rd, false, rax)
		default:
			return false
		}

	case inst&0x9f3e0c00 == 0x0e300800 && size < 3: // across the elements
		bytes, count := uint8(1)<<size, int32(8)>>size
		if q {
			count *= 2
		}
		op := inst >> 12 & 0x1f
		signed := !u && op != 0x1b
		elem := func(dst uint8, i int32) {
			switch at := vreg(rn, i*int32(bytes)); {
			case !signed:
				t.loadSized(dst, at, bytes)
			case bytes == 1:
				t.movsx8(true, dst, at)
			case bytes == 2:
				t.movsx16(true, dst, at)
			default:
				t.movsxd(dst, at)
			}
		}
		var pick uint8
		switch {
		case op == 0x1b && !u: // addv
		case op == 0x0a && u:
			pick = ccB // umaxv: take the other while this one is below
		case op == 0x0a:
			pick = ccL
		case op == 0x1a && u:
			pick = ccA
		case op == 0x1a:
			pick = ccG
		default:
			return false
		}
		elem(rax, 0)
		for i := int32(1); i < count; i++ {
			elem(rcx, i)
			if pick == 0 {
				t.alu(xAdd, true, rax, xr(rcx))
			} else {
				t.alu(xCmp, true, rax, xr(rcx))
				t.cmov(pick, true, rax, xr(rcx))
			}
		}
		t.loadSized(rax, xr(rax), bytes)
		t.setV(rd)

	case inst&0x9f20fc00 == 0x0e20e000 && size == 3 && hostCLMUL: // pmull of 64 bits
		t.vload(0, rn)
		t.vload(1, rm)
		t.ins(0x66, false, 0, xr(1), 0x0f, 0x3a, 0x44) // pclmulqdq
		if q {
			t.raw(0x11)
		} else {
			t.raw(0x00)
		}
		t.vstore(true, rd)

	case inst&0xdf20fc00 == 0x5e20e400: // fcmeq, fcmge, fcmgt of two scalars
		double := size&1 != 0
		pre, first, second, how := byte(0xf3), rn, rm, byte(0)
		if double {
			pre = 0xf2
		}
		switch {
		case u && size&2 != 0:
			first, second, how = rm, rn, 1 // m < n
		case u:
			first, second, how = rm, rn, 2 // m <= n
		case size&2 != 0:
			return false
		}
		t.fpDefault()
		t.sse(pre, false, 0, vreg(first, 0), 0x10)
		t.sse(pre, false, 0, vreg(second, 0), 0xc2) // cmpsd, cmpss
		t.raw(how)
		t.sse(0x66, double, 0, xr(rax), 0x7e)
		t.setV(rd)
	default:
		return false
	}
	return true
}

// halves fixes the result of an instruction that packs or adds pairs: for
// 64-bit vectors the two results are in doublewords 0 and 2.
func (t *translator) halves(q bool) bool {
	if !q {
		t.ins(0x66, false, 0, xr(0), 0x0f, 0x70) // pshufd
		t.raw(0x08)
	}
	return true
}

// structs translates ld1 and st1 of whole registers.
func (t *translator) structs(inst uint32, m memOp, resume int) bool {
	regs := [16]int32{0x7: 1, 0xa: 2, 0x6: 3, 0x2: 4}[inst>>12&0xf]
	if inst>>24&1 != 0 || regs == 0 {
		return false // one element, or structures of several
	}
	rm, rn, rt := uint8(inst>>16&31), uint8(inst>>5&31), uint8(inst&31)
	bytes := int32(8) << (inst >> 30 & 1)
	t.load(true, rax, rn, true)
	t.check(int(m.Total), m.Store, inst, resume)
	for i := range regs {
		r := (rt + uint8(i)) & 31
		for half := int32(0); half < 16; half += 8 {
			at := xm(rax, i*bytes+half)
			switch {
			case half < bytes && m.Store:
				t.mov(true, rcx, vreg(r, half))
				t.movTo(true, at, rcx)
			case half < bytes:
				t.mov(true, rcx, at)
				t.movTo(true, vreg(r, half), rcx)
			case !m.Store:
				t.movImm(true, vreg(r, half), 0)
			}
		}
	}
	if inst>>23&1 != 0 { // and the base moves on
		base := gsp
		if rn != 31 {
			base = gx(rn)
		}
		if rm == 31 {
			t.aluImm(xAdd, true, base, int32(m.Total))
		} else {
			t.mov(true, rcx, gx(rm))
			t.aluTo(xAdd, true, base, rcx)
		}
	}
	return true
}
