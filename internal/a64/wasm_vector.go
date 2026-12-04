package a64

import (
	"math/bits"

	w "github.com/adrianliechti/roomette/internal/wasmgen"
)

// The AdvSIMD instructions of integers, with WebAssembly's SIMD: Go's
// bytealg (IndexByte, Count) and the C library's string functions compare,
// mask and reduce bytes so. Those that saturate set FPSR.QC, which
// WebAssembly does not tell, and are left to the interpreter.

// WebAssembly's SIMD instructions, by the size of their lanes (8, 16, 32
// and 64 bits); 0 where there is none.
var (
	sAdd  = [4]uint32{0x6e, 0x8e, 0xae, 0xce}
	sSub  = [4]uint32{0x71, 0x91, 0xb1, 0xd1}
	sMul  = [4]uint32{0, 0x95, 0xb5, 0xd5}
	sEq   = [4]uint32{0x23, 0x2d, 0x37, 0xd6}
	sGtS  = [4]uint32{0x27, 0x31, 0x3b, 0xd9}
	sGeS  = [4]uint32{0x2b, 0x35, 0x3f, 0xdb}
	sLtS  = [4]uint32{0x25, 0x2f, 0x39, 0xd8}
	sLeS  = [4]uint32{0x29, 0x33, 0x3d, 0xda}
	sGtU  = [4]uint32{0x28, 0x32, 0x3c, 0}
	sGeU  = [4]uint32{0x2c, 0x36, 0x40, 0}
	sMinS = [4]uint32{0x76, 0x96, 0xb6, 0}
	sMinU = [4]uint32{0x77, 0x97, 0xb7, 0}
	sMaxS = [4]uint32{0x78, 0x98, 0xb8, 0}
	sMaxU = [4]uint32{0x79, 0x99, 0xb9, 0}
	sAbs  = [4]uint32{0x60, 0x80, 0xa0, 0xc0}
	sNeg  = [4]uint32{0x61, 0x81, 0xa1, 0xc1}
	sShl  = [4]uint32{0x6b, 0x8b, 0xab, 0xcb}
	sShrS = [4]uint32{0x6c, 0x8c, 0xac, 0xcc}
	sShrU = [4]uint32{0x6d, 0x8d, 0xad, 0xcd}
	// To lanes of this size from the low half's of half the size, signed;
	// +1 from the high half, +2 unsigned.
	sExtend = [4]uint32{0, 0x87, 0xa7, 0xc7}
	// The sums of pairs of lanes of half the size: signed, +1 unsigned.
	sPairs = [4]uint32{0, 0x7c, 0x7e, 0}
	// extract_lane, unsigned.
	sLane = [4]uint32{0x16, 0x19, 0x1b, 0x1d}
)

const (
	sSwizzle   = 0x0e
	sBitselect = 0x52
	sPopcnt    = 0x62
	sLtU8      = 0x26
)

// lowHalf masks the low 64 bits of a vector.
var lowHalf = [16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}

// bytes16 is a vector of the byte b.
func bytes16(b byte) (v [16]byte) {
	for k := range v {
		v[k] = b
	}
	return v
}

// vtmp is v128 scratch local k; vput has the last.
func (t *wtr) vtmp(k int) uint32 {
	if t.vl[k] == 0 {
		t.vl[k] = t.local(w.V128) + 1
	}
	return t.vl[k] - 1
}

// itmp is an i32 scratch local, another each time in one instruction.
func (t *wtr) itmp() uint32 {
	if t.iln == len(t.il) {
		t.il = append(t.il, t.local(w.I32))
	}
	t.iln++
	return t.il[t.iln-1]
}

// vget pushes Vn as a v128.
func (t *wtr) vget(n uint32) {
	t.c.LocalGet(lRegs)
	t.c.V128Load(0, vOff(n))
}

// vput writes the v128 on the stack to Vd, with zeros above the low 64
// bits if q is 0.
func (t *wtr) vput(d, q uint32) {
	c := &t.c
	r := t.vtmp(3)
	c.LocalSet(r)
	c.LocalGet(lRegs)
	c.LocalGet(r)
	if q == 0 {
		c.V128Const(lowHalf)
		c.SIMD(w.V128And)
	}
	c.V128Store(0, vOff(d))
}

// vshuffle pushes the bytes of Va and Vb that lanes names, as i8x16.shuffle.
func (t *wtr) vshuffle(a, b uint32, lanes [16]byte) {
	t.vget(a)
	t.vget(b)
	t.c.Shuffle(lanes)
}

// vint translates the AdvSIMD instructions of integers on vectors that it
// takes, in the classes of bits 24 to 10 as advSIMD decodes them.
func (t *wtr) vint(inst uint32) bool {
	switch {
	case inst>>24&1 != 0:
		switch {
		case inst>>10&1 == 0:
			return t.vbyElem(inst, false) || t.fpByElem(inst, false)
		case inst>>23&1 != 0 || inst>>19&15 == 0:
			return false
		}
		return t.vshift(inst) || t.vshiftLanes(inst, false)
	case inst>>21&1 != 0:
		switch inst >> 10 & 3 {
		case 0:
			return t.vdiff(inst, false)
		case 1, 3:
			return t.vsame(inst) || t.vsameLanes(inst, false) || t.fpSame(inst, false)
		case 2:
			switch inst >> 17 & 15 {
			case 0:
				return t.vmisc(inst) || t.vmiscLanes(inst, false) || t.fpMisc(inst, false)
			case 8:
				return t.vacross(inst) || t.fpReduce(inst)
			case 12:
				return t.fpMiscHalf(inst, false)
			}
		}
		return false
	case inst>>10&1 != 0:
		switch {
		case inst>>15&1 != 0:
			return t.vextension(inst, false)
		case inst>>21&3 == 2 && inst>>14&3 == 0:
			return t.fpSameHalf(inst, false)
		case inst>>21&7 == 0 && inst>>29&1 == 1:
			return t.insElement(inst)
		}
		return false
	case inst>>15&1 != 0:
		return false
	case inst>>29&1 != 0:
		return t.vext(inst)
	case inst>>11&1 != 0:
		return t.vpermute(inst)
	}
	return t.vtable(inst)
}

// vcmp compares the two vectors on the stack, lanes of 8<<size bits: greater
// than, or greater or equal; signed or not.
func (t *wtr) vcmp(size uint32, unsigned, gt bool) {
	c := &t.c
	if unsigned && size == 3 {
		// With the sign bits flipped, a signed comparison is an unsigned one.
		b := t.vtmp(2)
		sign := [16]byte{7: 0x80, 15: 0x80}
		c.LocalSet(b)
		c.V128Const(sign)
		c.SIMD(w.V128Xor)
		c.LocalGet(b)
		c.V128Const(sign)
		c.SIMD(w.V128Xor)
		unsigned = false
	}
	switch {
	case unsigned && gt:
		c.SIMD(sGtU[size])
	case unsigned:
		c.SIMD(sGeU[size])
	case gt:
		c.SIMD(sGtS[size])
	default:
		c.SIMD(sGeS[size])
	}
}

// vsame translates the AdvSIMD instructions of three registers of the same
// size that it takes (threeSame).
func (t *wtr) vsame(inst uint32) bool {
	c := &t.c
	q, u, size, op := inst>>30&1, inst>>29&1 != 0, inst>>22&3, inst>>11&31
	n, m, d := rn(inst), rm(inst), rd(inst)
	switch op {
	case 0x06, 0x07, 0x10, 0x11: // CMGT, CMHI, CMGE, CMHS, ADD, SUB, CMTST, CMEQ
		if size == 3 && q == 0 {
			return false
		}
	case 0x0c, 0x0d, 0x0e, 0x14, 0x15: // max, min, ABD, max and min of pairs
		if size == 3 {
			return false
		}
	case 0x12, 0x13: // MLA, MLS, MUL
		if size == 0 || size == 3 || op == 0x13 && u {
			return false
		}
	case 0x17: // ADDP
		if u || size == 3 && q == 0 {
			return false
		}
	default:
		return false
	}
	if op == 0x14 || op == 0x15 || op == 0x17 {
		// The first and the second of each pair of m:n.
		eb := 1 << size
		elems := 8 << q / eb
		var lanes [2][16]byte
		for part := range 2 {
			for e := range elems {
				k, src := 2*e+part, 0
				if k >= elems {
					k, src = k-elems, 16
				}
				for b := range eb {
					lanes[part][e*eb+b] = byte(src + k*eb + b)
				}
			}
		}
		t.vshuffle(n, m, lanes[0])
		t.vshuffle(n, m, lanes[1])
	} else {
		t.vget(n)
		t.vget(m)
	}
	switch op {
	case 0x06:
		t.vcmp(size, u, true)
	case 0x07:
		t.vcmp(size, u, false)
	case 0x10:
		if u {
			c.SIMD(sSub[size])
		} else {
			c.SIMD(sAdd[size])
		}
	case 0x11:
		if u {
			c.SIMD(sEq[size])
		} else {
			// CMTST: all ones where n & m is not zero.
			c.SIMD(w.V128And)
			c.V128Const([16]byte{})
			c.SIMD(sEq[size])
			c.SIMD(w.V128Not)
		}
	case 0x0c, 0x14:
		if u {
			c.SIMD(sMaxU[size])
		} else {
			c.SIMD(sMaxS[size])
		}
	case 0x0d, 0x15:
		if u {
			c.SIMD(sMinU[size])
		} else {
			c.SIMD(sMinS[size])
		}
	case 0x0e: // SABD, UABD: the greater less the lesser
		a, b := t.vtmp(0), t.vtmp(1)
		c.LocalSet(b)
		c.LocalTee(a)
		c.LocalGet(b)
		if u {
			c.SIMD(sMaxU[size])
		} else {
			c.SIMD(sMaxS[size])
		}
		c.LocalGet(a)
		c.LocalGet(b)
		if u {
			c.SIMD(sMinU[size])
		} else {
			c.SIMD(sMinS[size])
		}
		c.SIMD(sSub[size])
	case 0x12: // MLA, MLS
		c.SIMD(sMul[size])
		p := t.vtmp(0)
		c.LocalSet(p)
		t.vget(d)
		c.LocalGet(p)
		if u {
			c.SIMD(sSub[size])
		} else {
			c.SIMD(sAdd[size])
		}
	case 0x13:
		c.SIMD(sMul[size])
	case 0x17:
		c.SIMD(sAdd[size])
	}
	t.vput(d, q)
	return true
}

// vmisc translates the AdvSIMD instructions of two registers that it takes
// (twoMisc).
func (t *wtr) vmisc(inst uint32) bool {
	c := &t.c
	q, u, size, op := inst>>30&1, inst>>29&1, inst>>22&3, inst>>12&31
	n, d := rn(inst), rd(inst)
	eb := 1 << size
	switch op {
	case 0x00, 0x01: // REV64, REV32, REV16
		container := 8 >> (op<<1 | u)
		if op == 1 && u == 1 || eb >= container {
			return false
		}
		k := container/eb - 1
		var lanes [16]byte
		for e := range 16 / eb {
			for b := range eb {
				lanes[e*eb+b] = byte((e^k)*eb + b)
			}
		}
		t.vshuffle(n, n, lanes)
	case 0x02: // SADDLP, UADDLP
		if size == 2 || size == 3 {
			return false
		}
		t.vget(n)
		c.SIMD(sPairs[size+1] + u)
	case 0x05: // CNT, NOT
		switch {
		case u == 0 && size == 0:
			t.vget(n)
			c.SIMD(sPopcnt)
		case u == 1 && size == 0:
			t.vget(n)
			c.SIMD(w.V128Not)
		case u == 1 && size == 1: // RBIT: each nibble reversed, from a table
			var rev [16]byte
			for k := range rev {
				rev[k] = byte(bits.Reverse8(uint8(k)) >> 4)
			}
			x := t.vtmp(0)
			t.vget(n)
			c.LocalSet(x)
			c.V128Const(rev)
			c.LocalGet(x)
			c.V128Const(bytes16(15))
			c.SIMD(w.V128And)
			c.SIMD(sSwizzle)
			c.I32Const(4)
			c.SIMD(sShl[0])
			c.V128Const(rev)
			c.LocalGet(x)
			c.I32Const(4)
			c.SIMD(sShrU[0])
			c.SIMD(sSwizzle)
			c.SIMD(w.V128Or)
		default:
			return false
		}
	case 0x13: // SHLL: widened, shifted by the size
		if u == 0 || size == 3 {
			return false
		}
		t.vget(n)
		c.SIMD(sExtend[size+1] + q + 2)
		c.I32Const(int32(eb * 8))
		c.SIMD(sShl[size+1])
		t.vput(d, 1)
		return true
	case 0x08, 0x09, 0x0a, 0x0b: // the comparisons with zero, ABS, NEG
		if size == 3 && q == 0 || op == 0x0a && u == 1 {
			return false
		}
		t.vget(n)
		if op == 0x0b {
			c.SIMD([2][4]uint32{sAbs, sNeg}[u][size])
			break
		}
		c.V128Const([16]byte{})
		c.SIMD([3][2][4]uint32{{sGtS, sGeS}, {sEq, sLeS}, {sLtS}}[op-8][u][size])
	case 0x12: // XTN
		if u == 1 || size == 3 {
			return false
		}
		t.vget(n)
		t.narrow(d, q, size)
		return true
	default:
		return false
	}
	t.vput(d, q)
	return true
}

// narrow writes the low halves of the lanes of 16<<size bits of the vector
// on the stack to half q of Vd: the low half, with zeros above, or the
// high half, which keeps the low one.
func (t *wtr) narrow(d, q, size uint32) {
	c := &t.c
	eb := 1 << size
	var lanes [16]byte
	for e := range 8 / eb {
		for b := range eb {
			lanes[8*q+uint32(e*eb+b)] = byte(16 + 2*e*eb + b)
		}
	}
	v := t.vtmp(0)
	c.LocalSet(v)
	if q == 0 {
		// The high half from the zeros of the first vector.
		c.V128Const([16]byte{})
		for k := 8; k < 16; k++ {
			lanes[k] = 0
		}
	} else {
		t.vget(d)
		for k := range 8 {
			lanes[k] = byte(k)
		}
	}
	c.LocalGet(v)
	c.Shuffle(lanes)
	t.vput(d, 1)
}

// vacross translates ADDV, SADDLV, UADDLV and the maxima and minima of the
// lanes of a vector.
func (t *wtr) vacross(inst uint32) bool {
	c := &t.c
	q, u, size, op := inst>>30&1, inst>>29&1, inst>>22&3, inst>>12&31
	n, d := rn(inst), rd(inst)
	switch op {
	case 0x03: // SADDLV, UADDLV
		if size == 2 {
			// Of four words: their sum of 64 bits.
			if q == 0 {
				return false
			}
			t.putV(d, 0, func() {
				for e := range 4 {
					t.elem(n, e, 32, u == 0)
					if e > 0 {
						c.Op(w.I64Add)
					}
				}
			}, nil)
			return true
		}
	case 0x0a, 0x1a: // SMAXV, SMINV, UMAXV, UMINV
	case 0x1b: // ADDV
		if u == 1 {
			return false
		}
	default:
		return false
	}
	if size == 3 || size == 2 && q == 0 {
		return false
	}
	v := t.vtmp(0)
	t.vget(n)
	if op == 0x03 {
		// Sums of pairs to 32 bits, then the four of them.
		if q == 0 {
			c.V128Const(lowHalf)
			c.SIMD(w.V128And)
		}
		for s := size + 1; s <= 2; s++ {
			c.SIMD(sPairs[s] + u)
		}
		for _, by := range []int{8, 4} {
			c.LocalTee(v)
			c.LocalGet(v)
			c.LocalGet(v)
			c.Shuffle(down(by))
			c.SIMD(sAdd[2])
		}
		c.SIMDLane(sLane[2], 0)
		if size == 0 {
			c.I32Const(0xffff)
			c.Op(w.I32And)
		}
	} else {
		eb := 1 << size
		for by := 4 << q; by >= eb; by /= 2 {
			c.LocalTee(v)
			c.LocalGet(v)
			c.LocalGet(v)
			c.Shuffle(down(by))
			switch {
			case op == 0x1b:
				c.SIMD(sAdd[size])
			case op == 0x0a && u == 1:
				c.SIMD(sMaxU[size])
			case op == 0x0a:
				c.SIMD(sMaxS[size])
			case u == 1:
				c.SIMD(sMinU[size])
			default:
				c.SIMD(sMinS[size])
			}
		}
		c.SIMDLane(sLane[size], 0)
	}
	c.Op(w.I64ExtendI32U)
	c.LocalSet(t.t0)
	t.putV(d, 0, func() { c.LocalGet(t.t0) }, nil)
	return true
}

// down are the lanes of a shuffle that moves the bytes of a vector down by
// by bytes.
func down(by int) (lanes [16]byte) {
	for k := range lanes {
		lanes[k] = byte((k + by) % 16)
	}
	return lanes
}

// vshift translates the shifts of vectors by an immediate that it takes
// (shiftImmediate): SSHR, USHR, SSRA, USRA, SHL, SHRN, SSHLL and USHLL.
func (t *wtr) vshift(inst uint32) bool {
	c := &t.c
	q, u, immh, op := inst>>30&1, inst>>29&1, inst>>19&15, inst>>11&31
	immhb := inst >> 16 & 127
	size := uint32(31 - bits.LeadingZeros32(immh))
	eb := uint32(8) << size
	right, left := 2*eb-immhb, immhb-eb
	n, d := rn(inst), rd(inst)
	switch op {
	case 0x00, 0x02: // SSHR, USHR, SSRA, USRA
		if eb == 64 && q == 0 {
			return false
		}
		t.vget(n)
		switch {
		case right < eb:
			c.I32Const(int32(right))
			c.SIMD([2][4]uint32{sShrS, sShrU}[u][size])
		case u == 1: // all of the bits out
			c.Drop()
			c.V128Const([16]byte{})
		default: // all but the sign
			c.I32Const(int32(eb - 1))
			c.SIMD(sShrS[size])
		}
		if op == 0x02 {
			r := t.vtmp(0)
			c.LocalSet(r)
			t.vget(d)
			c.LocalGet(r)
			c.SIMD(sAdd[size])
		}
		t.vput(d, q)
	case 0x0a: // SHL
		if u == 1 || eb == 64 && q == 0 {
			return false
		}
		t.vget(n)
		c.I32Const(int32(left))
		c.SIMD(sShl[size])
		t.vput(d, q)
	case 0x10: // SHRN
		if u == 1 || eb == 64 {
			return false
		}
		t.vget(n)
		c.I32Const(int32(right))
		c.SIMD(sShrU[size+1])
		t.narrow(d, q, size)
	case 0x14: // SSHLL, USHLL
		if eb == 64 {
			return false
		}
		t.vget(n)
		c.SIMD(sExtend[size+1] + q + 2*u)
		if left != 0 {
			c.I32Const(int32(left))
			c.SIMD(sShl[size+1])
		}
		t.vput(d, 1)
	default:
		return false
	}
	return true
}

// vpermute translates UZP1, UZP2, TRN1, TRN2, ZIP1 and ZIP2: a shuffle.
func (t *wtr) vpermute(inst uint32) bool {
	q, size, op := inst>>30&1, inst>>22&3, inst>>12&7
	if op&3 == 0 || size == 3 && q == 0 {
		return false
	}
	eb := 1 << size
	elems := 8 << q / eb
	part := int(op >> 2)
	var lanes [16]byte
	put := func(e, src, k int) {
		for b := range eb {
			lanes[e*eb+b] = byte(16*src + k*eb + b)
		}
	}
	switch op & 3 {
	case 1: // UZP
		for e := range elems {
			if k := 2*e + part; k < elems {
				put(e, 0, k)
			} else {
				put(e, 1, k-elems)
			}
		}
	case 2: // TRN
		for p := 0; p < elems; p += 2 {
			put(p, 0, p+part)
			put(p+1, 1, p+part)
		}
	case 3: // ZIP
		base := part * elems / 2
		for p := range elems / 2 {
			put(2*p, 0, base+p)
			put(2*p+1, 1, base+p)
		}
	}
	t.vshuffle(rn(inst), rm(inst), lanes)
	t.vput(rd(inst), q)
	return true
}

// vext translates EXT: the bytes of m:n from the imm4th.
func (t *wtr) vext(inst uint32) bool {
	q, imm4 := inst>>30&1, int(inst>>11&15)
	if inst>>22&3 != 0 || q == 0 && imm4 >= 8 {
		return false
	}
	size := 8 << q
	var lanes [16]byte
	for j := range size {
		if k := imm4 + j; k < size {
			lanes[j] = byte(k)
		} else {
			lanes[j] = byte(16 + k - size)
		}
	}
	t.vshuffle(rn(inst), rm(inst), lanes)
	t.vput(rd(inst), q)
	return true
}

// vtable translates TBL and TBX: a swizzle of each register of the table,
// which gives zero where the index is not in it.
func (t *wtr) vtable(inst uint32) bool {
	c := &t.c
	if inst>>22&3 != 0 {
		return false
	}
	q, regs, tbx := inst>>30&1, uint32(inst>>13&3)+1, inst>>12&1 != 0
	n, d := rn(inst), rd(inst)
	ix := t.vtmp(0)
	t.vget(rm(inst))
	c.LocalSet(ix)
	for k := range regs {
		t.vget((n + k) % 32)
		c.LocalGet(ix)
		if k > 0 {
			c.V128Const(bytes16(byte(16 * k)))
			c.SIMD(sSub[0])
		}
		c.SIMD(sSwizzle)
		if k > 0 {
			c.SIMD(w.V128Or)
		}
	}
	if tbx {
		// Vd where the index is not in the table.
		t.vget(d)
		c.LocalGet(ix)
		c.V128Const(bytes16(byte(16 * regs)))
		c.SIMD(sLtU8)
		c.SIMD(sBitselect)
	}
	t.vput(d, q)
	return true
}

// vpair translates ADDP of a scalar: the sum of the two halves of Vn.
func (t *wtr) vpair(inst uint32) bool {
	if inst&0xfffffc00 != 0x5ef1b800 {
		return false
	}
	c := &t.c
	t.putV(rd(inst), 0, func() {
		t.vHalf(rn(inst), 0)
		t.vHalf(rn(inst), 1)
		c.Op(w.I64Add)
	}, nil)
	return true
}
