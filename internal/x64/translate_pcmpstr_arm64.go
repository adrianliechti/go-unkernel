package x64

import x "golang.org/x/arch/x86/x86asm"

// The packed string comparisons of SSE4.2 (PCMPISTRI, PCMPISTRM, PCMPESTRI
// and PCMPESTRM) for the host's AdvSIMD. C libraries take them for strcmp,
// strspn and their kind on a processor without AVX2, which the guest's is,
// so they are among what a shell or a database runs most.
//
// An element of either operand is valid below its operand's length: the
// first element that is zero, or a length in RAX and RDX. Each aggregation
// is a mask with all ones in the elements of the second operand that it
// matches (pcmpstr.go has what each does with invalid elements); polarity
// may invert it, and it becomes an index in ECX or a mask in XMM0.

// More scratch vectors, which nothing else uses.
const (
	vT3 = 19 + iota
	vT4
	vT5
	vT6
	vT7
)

// AdvSIMD instructions of three vector registers, on 16 bytes; size adds
// to them for elements of two bytes.
const (
	vCMEQ = 0x6e208c00
	vCMHI = 0x6e203400 // unsigned >
	vCMHS = 0x6e203c00 // unsigned >=
	vCMGE = 0x4e203c00 // signed >=
	vAND  = 0x4e201c00
	vORR  = 0x4ea01c00
	vEOR  = 0x6e201c00
	vBIC  = 0x4e601c00
)

// The constants that the comparisons need are in the state from this
// slot on: the number of each element, for bytes and for halfwords, and
// the bit that each element has in a mask of them.
const (
	slotStrConst = 24
	strIndex8    = 8 * slotStrConst
	strIndex16   = strIndex8 + 16
	strBit8      = strIndex16 + 16
	strBit16     = strBit8 + 16
)

// strConsts puts the constants of the comparisons in the state.
func (e *engine) strConsts() {
	s := e.st.slot[slotStrConst:]
	s[0], s[1] = 0x0706050403020100, 0x0f0e0d0c0b0a0908
	s[2], s[3] = 0x0003000200010000, 0x0007000600050004
	s[4], s[5] = 0x8040201008040201, 0x8040201008040201
	s[6], s[7] = 0x0008000400020001, 0x0080004000200010
}

// pcmpstr translates the four comparisons.
func (t *translator) pcmpstr(i *x.Inst) bool {
	a, ok := xmm(i.Args[0])
	imm, isImm := i.Args[2].(x.Imm)
	if !ok || !isImm {
		return false
	}
	control := uint32(imm) & 0x7f
	b, ok := t.vsrc(i.Args[1], vT0, false)
	if !ok {
		return false
	}
	explicit := i.Op == x.PCMPESTRI || i.Op == x.PCMPESTRM
	words := control&1 != 0
	n := uint32(16) // elements
	size := uint32(0)
	shift := uint32(2) // of a mask with four bits for each element, or eight
	if words {
		n, size, shift = 8, 1<<22, 3
	}
	esize := 16 / n // bytes of an element

	// The lengths in hT0 and hT1, and the masks of valid elements in vT3
	// and vT4.
	if explicit {
		t.length(hT0, 0, i.DataSize == 64, n)
		t.length(hT1, 2, i.DataSize == 64, n)
	} else {
		t.emit(0x4e209800 | size | a<<5 | vT1) // CMEQ, zero
		t.emit(0x4e209800 | size | b<<5 | vT2)
		t.firstSet(hT0, vT1, words)
		t.firstSet(hT1, vT2, words)
	}
	index := strIndex8
	if words {
		index = strIndex16
	}
	t.loadq(vT7, hSt, index)
	for k, r := range [2]uint32{hT0, hT1} {
		v := uint32(vT3 + k)
		t.emit(0x4e000c00 | (1+size>>22)<<16 | r<<5 | v) // DUP, of a register
		t.v3(vCMHI|size, v, v, vT7)
	}

	// The aggregation in vT5.
	dup := func(d, s, k uint32) { // element k of s in every element of d
		imm5 := k<<1 | 1
		if words {
			imm5 = k<<2 | 2
		}
		t.emit(0x4e000400 | imm5<<16 | s<<5 | d)
	}
	switch control >> 2 & 3 {
	case 0: // equal any
		if !explicit {
			// The elements of a after its end are zero, and match
			// only elements of b that are not valid either.
			t.v3(vAND, vT6, a, vT3)
			a = vT6
		}
		for k := range n {
			dup(vT1, a, k)
			t.v3(vCMEQ|size, vT1, b, vT1)
			if explicit {
				dup(vT2, vT3, k)
				t.v3(vAND, vT1, vT1, vT2)
			}
			if k == 0 {
				t.vmov(vT5, vT1)
			} else {
				t.v3(vORR, vT5, vT5, vT1)
			}
		}
		t.v3(vAND, vT5, vT5, vT4)
	case 1: // ranges
		ge := uint32(vCMHS)
		if control&2 != 0 {
			ge = vCMGE
		}
		for k := uint32(0); k < n; k += 2 {
			dup(vT1, a, k)
			dup(vT2, a, k+1)
			t.v3(ge|size, vT1, b, vT1) // b >= low
			t.v3(ge|size, vT2, vT2, b) // high >= b
			t.v3(vAND, vT1, vT1, vT2)
			dup(vT2, vT3, k+1) // a pair is valid if its upper end is
			t.v3(vAND, vT1, vT1, vT2)
			if k == 0 {
				t.vmov(vT5, vT1)
			} else {
				t.v3(vORR, vT5, vT5, vT1)
			}
		}
		t.v3(vAND, vT5, vT5, vT4)
	case 2: // equal each: both valid and the same, or neither valid
		t.v3(vCMEQ|size, vT5, a, b)
		t.v3(vAND, vT5, vT5, vT3)
		t.v3(vAND, vT5, vT5, vT4)
		t.v3(vORR, vT1, vT3, vT4)
		t.emit(0x6e205800 | vT1<<5 | vT1) // NOT
		t.v3(vORR, vT5, vT5, vT1)
	default: // equal ordered
		t.emit(0x6f07e7e0 | vT7)          // all ones
		t.emit(0x6e205800 | vT3<<5 | vT6) // NOT: the invalid elements of a
		for k := range n {
			// Element j of b+k against element k of a: past the
			// end of b's register a match, and past the end of a
			// all of them.
			dup(vT1, a, k)
			t.emit(0x6e000000 | vT1<<16 | k*esize<<11 | b<<5 | vT2) // EXT
			t.v3(vCMEQ|size, vT2, vT2, vT1)
			t.emit(0x6e000000 | vT7<<16 | k*esize<<11 | vT4<<5 | vT1)
			t.v3(vAND, vT2, vT2, vT1)
			dup(vT1, vT6, k)
			t.v3(vORR, vT2, vT2, vT1)
			if k == 0 {
				t.vmov(vT5, vT2)
			} else {
				t.v3(vAND, vT5, vT5, vT2)
			}
		}
	}
	switch control >> 4 & 3 {
	case 1:
		t.emit(0x6e205800 | vT5<<5 | vT5)
	case 3:
		t.v3(vEOR, vT5, vT5, vT4)
	}

	// The result as a mask of four or eight bits for each element.
	t.maskOf(hT2, vT5, words)
	if i.Op == x.PCMPISTRI || i.Op == x.PCMPESTRI {
		if control&64 == 0 {
			// The lowest element that matched: none gives 64, which
			// is n elements.
			t.emit(0xdac00000 | hT2<<5 | hA) // RBIT
			t.emit(0xdac01000 | hA<<5 | hA)  // CLZ
			t.lsr(true, hA, hA, shift)
		} else {
			t.emit(0xdac01000 | hT2<<5 | hA)
			t.movImm(hB, 63)
			t.rrr(opSUB, true, hA, hB, hA)
			t.lsr(true, hA, hA, shift)
			t.movImm(hB, uint64(n))
			t.addsImm(true, true, zr, hT2, 0)
			t.csel(true, hA, hA, hB, cNE)
		}
		t.mov(false, 1, hA) // ECX, and nothing in the upper half
	} else if control&64 == 0 {
		// One bit for each element.
		bit := strBit8
		if words {
			bit = strBit16
		}
		t.loadq(vT7, hSt, bit)
		t.v3(vAND, vT1, vT5, vT7)
		if words {
			t.emit(0x4e71b800 | vT1<<5 | vT1) // ADDV, halfwords
		} else {
			for range 3 {
				t.emit(0x4e20bc00 | vT1<<16 | vT1<<5 | vT1) // ADDP
			}
		}
		t.emit(0x0e023c00 | vT1<<5 | hA) // UMOV, the lowest halfword
		t.emit(0x1e270000 | hA<<5 | 0)   // FMOV to XMM0, which clears the rest
	} else {
		t.vmov(0, vT5)
	}

	if t.need != 0 {
		// CF: anything matched. ZF and SF: b and a end in the
		// register. OF: the first element matched. AF and PF clear.
		t.addsImm(true, true, zr, hT1, n)
		t.cset(hA, cLO)
		t.addsImm(true, true, zr, hT0, n)
		t.cset(hB, cLO)
		t.rrs(opORR, true, hA, zr, hA, 30)
		t.rrs(opORR, true, hA, hA, hB, 31)
		t.logic(opANDi, opAND, true, hB, hT2, 1, hB)
		t.rrs(opORR, true, hA, hA, hB, 28)
		t.addsImm(true, true, zr, hT2, 0)
		t.cset(hB, cNE)
		t.rrs(opORR, true, hA, hA, hB, 29)
		t.msrNZCV(hA)
		t.carry = true
		if t.parity {
			t.movImm(hPF, 1)
			t.movImm(hAF, 1)
		}
	}
	return true
}

// length puts in d the length that guest register g gives an operand of
// PCMPESTRI or PCMPESTRM: its magnitude, at most n, of 32 or 64 bits.
func (t *translator) length(d, g uint32, wide bool, n uint32) {
	if wide {
		t.mov(true, d, g)
	} else {
		t.sbfx(true, d, g, 0, 32)
	}
	t.addsImm(true, true, zr, d, 0)
	t.emit(0xda800400 | d<<16 | cGE<<12 | d<<5 | d) // CNEG d, d, LT
	t.movImm(hA, uint64(n))
	t.addsImm(true, true, zr, d, n)
	t.csel(true, d, hA, d, cHS)
}

// maskOf makes of the elements of v, each all ones or none, a mask in d
// with four bits of ones for each byte that is, or eight for each halfword.
func (t *translator) maskOf(d, v uint32, words bool) {
	if words {
		t.emit(0x0e212800 | v<<5 | vT1) // XTN, a byte for each
	} else {
		t.emit(0x0f0c8400 | v<<5 | vT1) // SHRN by four, a nibble for each
	}
	t.emit(0x9e660000 | vT1<<5 | d) // FMOV
}

// firstSet puts in d the number of the first element of v that has its
// bits set, or the number of elements if none has.
func (t *translator) firstSet(d, v uint32, words bool) {
	t.maskOf(d, v, words)
	t.emit(0xdac00000 | d<<5 | d) // RBIT
	t.emit(0xdac01000 | d<<5 | d) // CLZ: 64 for none
	if words {
		t.lsr(true, d, d, 3)
	} else {
		t.lsr(true, d, d, 2)
	}
}
