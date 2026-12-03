//go:build amd64 || arm64

package a64

import "math/bits"

// A vec is the 128 bits of a V register, element 0 at the lowest address.
type vec [16]byte

// get is element e of eb bits.
func (v *vec) get(e int, eb uint32) uint64 {
	switch eb {
	case 8:
		return uint64(v[e])
	case 16:
		return uint64(le.Uint16(v[2*e:]))
	case 32:
		return uint64(le.Uint32(v[4*e:]))
	}
	return le.Uint64(v[8*e:])
}

// put sets element e of eb bits to the low bits of x.
func (v *vec) put(e int, eb uint32, x uint64) {
	switch eb {
	case 8:
		v[e] = byte(x)
	case 16:
		le.PutUint16(v[2*e:], uint16(x))
	case 32:
		le.PutUint32(v[4*e:], uint32(x))
	default:
		le.PutUint64(v[8*e:], x)
	}
}

func (v *vec) lo() uint64 { return le.Uint64(v[:]) }
func (v *vec) hi() uint64 { return le.Uint64(v[8:]) }

// vecOf is the vector of the halves lo and hi.
func vecOf(lo, hi uint64) (v vec) {
	le.PutUint64(v[:], lo)
	le.PutUint64(v[8:], hi)
	return v
}

// setV writes Vd: with q 0 only the low 64 bits of v, and zeros above.
func (s *Interpreter) setV(d uint32, v vec, q uint32) {
	if q == 0 {
		clear(v[8:])
	}
	s.r.v[d] = v
}

// setScalar writes an element of eb bits to Vd, with zeros above it.
func (s *Interpreter) setScalar(d, eb uint32, x uint64) {
	var v vec
	v.put(0, eb, x)
	s.r.v[d] = v
}

// setHalf writes 64 bits to half q of Vd: the low half, with zeros above,
// or the high half, which keeps the low one. Narrowing instructions write
// their results so.
func (s *Interpreter) setHalf(d, q uint32, x uint64) {
	v := s.r.v[d]
	if q == 0 {
		v = vecOf(x, 0)
	} else {
		le.PutUint64(v[8:], x)
	}
	s.r.v[d] = v
}

// saturated sets FPSR.QC.
func (s *Interpreter) saturated() { s.r.fpsr |= fpsrQC }

// simdFP runs the instructions of floating point, AdvSIMD and cryptography.
func (s *Interpreter) simdFP(i uint32) bool {
	switch {
	case i>>28&1 == 0:
		switch i >> 28 {
		case 0, 2, 4, 6: // 0xx0
			return s.advSIMD(i)
		case 12:
			return s.cryptoWide(i)
		}
		return false
	case i>>30&1 == 0: // x0x1
		return s.scalarFP(i)
	case i>>31 == 0: // 01x1
		return s.advSIMDScalar(i)
	}
	return false
}

// advSIMD decodes AdvSIMD on vectors.
func (s *Interpreter) advSIMD(i uint32) bool {
	switch {
	case i&0xff3e0c00 == 0x4e280800:
		return s.aes(i)
	case i>>24&1 != 0:
		switch {
		case i>>10&1 == 0:
			return s.byElement(i, false)
		case i>>23&1 != 0:
			return false
		case i>>19&15 == 0:
			return s.modifiedImmediate(i)
		}
		return s.shiftImmediate(i, false)
	case i>>21&1 != 0:
		switch i >> 10 & 3 {
		case 0:
			return s.threeDifferent(i, false)
		case 1, 3:
			return s.threeSame(i, false)
		}
		switch i >> 17 & 15 {
		case 0:
			return s.twoMisc(i, false)
		case 8:
			return s.acrossLanes(i)
		case 12:
			return i>>22&1 != 0 && s.twoMiscFP(i, false, true)
		}
		return false
	case i>>10&1 != 0:
		switch {
		case i>>15&1 != 0:
			return s.threeExtension(i, false)
		case i>>22&1 != 0 && i>>14&1 == 0:
			return s.threeSameFP(i, false, true)
		case i>>21&7 == 0 && i>>15&1 == 0:
			return s.copyElement(i)
		}
		return false
	case i>>15&1 != 0:
		return false
	case i>>29&1 != 0:
		return s.extract(i)
	case i>>11&1 != 0:
		return s.permute(i)
	}
	return s.table(i)
}

// advSIMDScalar decodes AdvSIMD on scalars, and the cryptography of SHA1
// and SHA256.
func (s *Interpreter) advSIMDScalar(i uint32) bool {
	switch {
	case i&0xff208c00 == 0x5e000000:
		return s.sha3Reg(i)
	case i&0xff3e0c00 == 0x5e280800:
		return s.sha2Reg(i)
	case i>>24&1 != 0:
		switch {
		case i>>10&1 == 0:
			return s.byElement(i, true)
		case i>>23&1 != 0, i>>19&15 == 0:
			return false
		}
		return s.shiftImmediate(i, true)
	case i>>21&1 != 0:
		switch i >> 10 & 3 {
		case 0:
			return s.threeDifferent(i, true)
		case 1, 3:
			return s.threeSame(i, true)
		}
		switch i >> 17 & 15 {
		case 0:
			return s.twoMisc(i, true)
		case 8:
			return s.scalarPairwise(i)
		case 12:
			return i>>22&1 != 0 && s.twoMiscFP(i, true, true)
		}
		return false
	case i>>10&1 != 0:
		switch {
		case i>>15&1 != 0:
			return s.threeExtension(i, true)
		case i>>22&1 != 0 && i>>14&1 == 0:
			return s.threeSameFP(i, true, true)
		case i>>21&7 == 0 && i>>15&1 == 0:
			return s.scalarCopy(i)
		}
	}
	return false
}

// Copies, permutations and tables.

// copyIndex decodes imm5: the element size and the index.
func copyIndex(imm5 uint32) (size uint32, index int, ok bool) {
	size = uint32(bits.TrailingZeros32(imm5))
	return size, int(imm5 >> (size + 1)), size <= 3
}

// splat is a vector of x in every element of eb bits.
func splat(x uint64, eb uint32) vec {
	v := replicate(x, eb, 64)
	return vecOf(v, v)
}

// copyElement runs DUP, SMOV, UMOV and INS.
func (s *Interpreter) copyElement(i uint32) bool {
	q, op, imm4 := i>>30&1, i>>29&1, i>>11&15
	size, index, ok := copyIndex(i >> 16 & 31)
	if !ok {
		return false
	}
	eb := uint32(8) << size
	n, d := rn(i), rd(i)
	src := s.r.v[n]
	if op == 1 { // INS (element)
		if q == 0 {
			return false
		}
		v := s.r.v[d]
		v.put(index, eb, src.get(int(imm4>>size), eb))
		s.r.v[d] = v
		return true
	}
	switch imm4 {
	case 0, 1: // DUP (element), DUP (general)
		if size == 3 && q == 0 {
			return false
		}
		x := src.get(index, eb)
		if imm4 == 1 {
			x = s.x(n)
		}
		s.setV(d, splat(x, eb), q)
	case 3: // INS (general)
		if q == 0 {
			return false
		}
		v := s.r.v[d]
		v.put(index, eb, s.x(n))
		s.r.v[d] = v
	case 5: // SMOV
		if size >= 2+q {
			return false
		}
		s.setReg(d, q, sextend(src.get(index, eb), uint(eb)))
	case 7: // UMOV
		if size != 3*q && !(q == 0 && size < 3) {
			return false
		}
		s.setX(d, src.get(index, eb))
	default:
		return false
	}
	return true
}

// scalarCopy runs DUP (element) to a scalar.
func (s *Interpreter) scalarCopy(i uint32) bool {
	size, index, ok := copyIndex(i >> 16 & 31)
	if !ok || i>>29&1 != 0 || i>>11&15 != 0 {
		return false
	}
	eb := uint32(8) << size
	src := s.r.v[rn(i)]
	s.setScalar(rd(i), eb, src.get(index, eb))
	return true
}

// permute runs UZP1, UZP2, TRN1, TRN2, ZIP1 and ZIP2.
func (s *Interpreter) permute(i uint32) bool {
	q, size, op := i>>30&1, i>>22&3, i>>12&7
	if op&3 == 0 || size == 3 && q == 0 {
		return false
	}
	eb := uint32(8) << size
	elems := int(64 << q / eb)
	part := int(op >> 2)
	n, m := s.r.v[rn(i)], s.r.v[rm(i)]
	var r vec
	switch op & 3 {
	case 1: // UZP: the even or odd elements of m:n
		for e := range elems {
			k := 2*e + part
			if k < elems {
				r.put(e, eb, n.get(k, eb))
			} else {
				r.put(e, eb, m.get(k-elems, eb))
			}
		}
	case 2: // TRN
		for p := 0; p < elems; p += 2 {
			r.put(p, eb, n.get(p+part, eb))
			r.put(p+1, eb, m.get(p+part, eb))
		}
	case 3: // ZIP
		base := part * elems / 2
		for p := 0; p < elems/2; p++ {
			r.put(2*p, eb, n.get(base+p, eb))
			r.put(2*p+1, eb, m.get(base+p, eb))
		}
	}
	s.setV(rd(i), r, q)
	return true
}

// extract runs EXT.
func (s *Interpreter) extract(i uint32) bool {
	q, imm4 := i>>30&1, int(i>>11&15)
	if i>>22&3 != 0 || q == 0 && imm4 >= 8 {
		return false
	}
	n, m := s.r.v[rn(i)], s.r.v[rm(i)]
	size := 8 << q
	var cat [32]byte
	copy(cat[copy(cat[:], n[:size]):], m[:size])
	var r vec
	copy(r[:size], cat[imm4:])
	s.setV(rd(i), r, q)
	return true
}

// table runs TBL and TBX.
func (s *Interpreter) table(i uint32) bool {
	if i>>22&3 != 0 {
		return false
	}
	q, regs, tbx := i>>30&1, int(i>>13&3)+1, i>>12&1 != 0
	var tab [64]byte
	for k := range regs {
		copy(tab[16*k:], s.r.v[(rn(i)+uint32(k))%32][:])
	}
	idx := s.r.v[rm(i)]
	r := s.r.v[rd(i)]
	for e := 0; e < 8<<q; e++ {
		switch j := int(idx[e]); {
		case j < 16*regs:
			r[e] = tab[j]
		case !tbx:
			r[e] = 0
		}
	}
	s.setV(rd(i), r, q)
	return true
}

// Immediates.

// expandImm is AdvSIMDExpandImm but for the floating-point constants of
// cmode 1111.
func expandImm(op, cmode, imm8 uint32) uint64 {
	v := uint64(imm8)
	switch cmode >> 1 {
	case 0, 1, 2, 3:
		return replicate(v<<(8*(cmode>>1)), 32, 64)
	case 4, 5:
		return replicate(v<<(8*(cmode>>1&1)), 16, 64)
	case 6:
		if cmode&1 == 0 {
			return replicate(v<<8|0xff, 32, 64)
		}
		return replicate(v<<16|0xffff, 32, 64)
	}
	if op == 0 {
		return replicate(v, 8, 64)
	}
	var r uint64
	for b := range 8 {
		if imm8>>b&1 != 0 {
			r |= 0xff << (8 * b)
		}
	}
	return r
}

// expandFP is VFPExpandImm: the 8-bit constant of FMOV in format f.
func expandFP(imm8 uint32, f fpFormat) uint64 {
	b6 := uint64(imm8 >> 6 & 1)
	exp := (b6^1)<<(f.exp-1) | replicate(b6, 1, f.exp-3)<<2 | uint64(imm8>>4&3)
	return uint64(imm8>>7)<<(f.exp+f.frac) | exp<<f.frac | uint64(imm8&15)<<(f.frac-4)
}

// modifiedImmediate runs MOVI, MVNI, ORR, BIC and FMOV of a constant.
func (s *Interpreter) modifiedImmediate(i uint32) bool {
	q, op, cmode, o2 := i>>30&1, i>>29&1, i>>12&15, i>>11&1
	imm8 := i>>16&7<<5 | i>>5&31
	d := rd(i)
	switch {
	case o2 == 1:
		if cmode != 15 || op != 0 || !s.has(isaFP16) {
			return false
		}
		s.setV(d, splat(expandFP(imm8, fpHalf), 16), q)
		return true
	case cmode == 15:
		if op == 0 {
			s.setV(d, splat(expandFP(imm8, fpSingle), 32), q)
			return true
		}
		if q == 0 {
			return false
		}
		s.setV(d, splat(expandFP(imm8, fpDouble), 64), q)
		return true
	}
	imm := expandImm(op, cmode, imm8)
	cur := s.r.v[d]
	lo, hi := cur.lo(), cur.hi()
	switch {
	case cmode&9 == 1 || cmode&13 == 9: // ORR, BIC
		if op == 0 {
			lo, hi = lo|imm, hi|imm
		} else {
			lo, hi = lo&^imm, hi&^imm
		}
	case op == 1 && cmode < 14: // MVNI
		lo, hi = ^imm, ^imm
	default:
		lo, hi = imm, imm
	}
	s.setV(d, vecOf(lo, hi), q)
	return true
}

// Arithmetic of integers.

// A wide is a signed integer of 128 bits, which the results of saturating
// arithmetic fit before they are saturated.
type wide struct {
	hi int64
	lo uint64
}

func wideS(v int64) wide  { return wide{v >> 63, uint64(v)} }
func wideU(v uint64) wide { return wide{0, v} }

// wideOf is the eb-bit element x as a signed or unsigned number.
func wideOf(x uint64, eb uint32, signed bool) wide {
	if signed {
		return wideS(int64(sextend(x, uint(eb))))
	}
	return wideU(x)
}

func (a wide) add(b wide) wide {
	lo, c := bits.Add64(a.lo, b.lo, 0)
	return wide{a.hi + b.hi + int64(c), lo}
}

func (a wide) sub(b wide) wide {
	lo, c := bits.Sub64(a.lo, b.lo, 0)
	return wide{a.hi - b.hi - int64(c), lo}
}

// shl shifts a left by n, less than 64.
func (a wide) shl(n uint32) wide {
	if n == 0 {
		return a
	}
	return wide{a.hi<<n | int64(a.lo>>(64-n)), a.lo << n}
}

// sat is a saturated to eb bits, signed or not, and whether it had to be.
func (a wide) sat(eb uint32, signed bool) (uint64, bool) {
	if !signed {
		switch {
		case a.hi < 0:
			return 0, true
		case a.hi > 0 || a.lo > ones(eb):
			return ones(eb), true
		}
		return a.lo, false
	}
	max := uint64(1)<<(eb-1) - 1
	switch {
	case a.hi > 0 || a.hi == 0 && a.lo > max:
		return max, true
	case a.hi < -1 || a.hi == -1 && a.lo < ^max:
		return ^max & ones(eb), true
	}
	return a.lo & ones(eb), false
}

// ext is the eb-bit element x sign- or zero-extended to 64 bits.
func ext(x uint64, eb uint32, signed bool) uint64 {
	if signed {
		return sextend(x, uint(eb))
	}
	return x
}

// all is an element of eb bits, all ones if b.
func all(b bool, eb uint32) uint64 {
	if b {
		return ones(eb)
	}
	return 0
}

// less compares elements of eb bits.
func less(a, b uint64, eb uint32, signed bool) bool {
	if signed {
		return signed64(a, eb) < signed64(b, eb)
	}
	return a < b
}

func signed64(x uint64, eb uint32) int64 { return int64(sextend(x, uint(eb))) }

// absDiff is |a - b| of two elements of eb bits.
func absDiff(a, b uint64, eb uint32, signed bool) uint64 {
	if less(a, b, eb, signed) {
		a, b = b, a
	}
	return a - b
}

// qadd is the saturating sum, or difference, of two elements.
func qadd(a, b uint64, eb uint32, signed, sub bool) (uint64, bool) {
	x, y := wideOf(a, eb, signed), wideOf(b, eb, signed)
	if sub {
		return x.sub(y).sat(eb, signed)
	}
	return x.add(y).sat(eb, signed)
}

// shiftLeftSat is x << n saturated: x signed (in) or not, the result signed
// (out) or not.
func shiftLeftSat(x uint64, n, eb uint32, in, out bool) (uint64, bool) {
	v := wideOf(x, eb, in)
	if v.hi == 0 && v.lo == 0 {
		return 0, false
	}
	if n >= eb { // every bit goes out
		switch {
		case v.hi < 0 && out:
			return ^(ones(eb) >> 1) & ones(eb), true
		case v.hi < 0:
			return 0, true
		case out:
			return ones(eb) >> 1, true
		}
		return ones(eb), true
	}
	return v.shl(n).sat(eb, out)
}

// shiftRight shifts the eb-bit element x right by n, 1 or more:
// arithmetically if signed, rounded to nearest with ties up if round.
func shiftRight(x uint64, n, eb uint32, signed, round bool) uint64 {
	if signed {
		v := signed64(x, eb)
		r := v >> n
		if round {
			r += v >> (n - 1) & 1
		}
		return uint64(r)
	}
	r := x >> n
	if round {
		r += x >> (n - 1) & 1
	}
	return r
}

// shiftBy shifts the eb-bit element x by the signed byte at the bottom of
// sh, left if it is positive: SSHL and the others of a register.
func shiftBy(x, sh uint64, eb uint32, signed, round, saturate bool) (uint64, bool) {
	n := int(int8(sh))
	if n >= 0 {
		if saturate {
			return shiftLeftSat(x, uint32(n), eb, signed, signed)
		}
		if n >= int(eb) {
			return 0, false
		}
		return x << n & ones(eb), false
	}
	return shiftRight(x, uint32(-n), eb, signed, round) & ones(eb), false
}

// doublingHigh is SQDMULH or, if round, SQRDMULH of two elements of eb
// bits, 16 or 32: the high half of 2*a*b. sub negates the product and acc,
// shifted up by eb, is added to it, for SQRDMLAH and SQRDMLSH.
func doublingHigh(acc, a, b uint64, eb uint32, round, sub bool) (uint64, bool) {
	p := signed64(a, eb) * signed64(b, eb)
	if sub {
		p = -p
	}
	if round {
		p += 1 << (eb - 2)
	}
	return wideS(signed64(acc, eb)+p>>(eb-1)).sat(eb, true)
}

// doublingLong is 2*a*b of elements of eb bits, saturated to 2*eb.
func doublingLong(a, b uint64, eb uint32) (wide, bool) {
	p := wideS(signed64(a, eb) * signed64(b, eb))
	v, sat := p.add(p).sat(2*eb, true)
	return wideOf(v, 2*eb, true), sat
}

// clmul is the carry-less product of a and b.
func clmul(a, b uint64) (hi, lo uint64) {
	for k := range uint(64) {
		if b>>k&1 != 0 {
			lo ^= a << k
			if k != 0 {
				hi ^= a >> (64 - k)
			}
		}
	}
	return hi, lo
}

// sameInt is element e of the integer three same instructions but the
// logical and pairwise ones: of a, b and the old element d.
func sameInt(op uint32, u bool, eb uint32, a, b, d uint64) (uint64, bool) {
	sg := !u
	switch op {
	case 0x00: // SHADD, UHADD
		return uint64(int64(ext(a, eb, sg)+ext(b, eb, sg)) >> 1), false
	case 0x01: // SQADD, UQADD
		return qadd(a, b, eb, sg, false)
	case 0x02: // SRHADD, URHADD
		return uint64(int64(ext(a, eb, sg)+ext(b, eb, sg)+1) >> 1), false
	case 0x04: // SHSUB, UHSUB
		return uint64(int64(ext(a, eb, sg)-ext(b, eb, sg)) >> 1), false
	case 0x05: // SQSUB, UQSUB
		return qadd(a, b, eb, sg, true)
	case 0x06: // CMGT, CMHI
		return all(less(b, a, eb, sg), eb), false
	case 0x07: // CMGE, CMHS
		return all(!less(a, b, eb, sg), eb), false
	case 0x08: // SSHL, USHL
		return shiftBy(a, b, eb, sg, false, false)
	case 0x09: // SQSHL, UQSHL
		return shiftBy(a, b, eb, sg, false, true)
	case 0x0a: // SRSHL, URSHL
		return shiftBy(a, b, eb, sg, true, false)
	case 0x0b: // SQRSHL, UQRSHL
		return shiftBy(a, b, eb, sg, true, true)
	case 0x0c: // SMAX, UMAX
		if less(a, b, eb, sg) {
			return b, false
		}
		return a, false
	case 0x0d: // SMIN, UMIN
		if less(b, a, eb, sg) {
			return b, false
		}
		return a, false
	case 0x0e: // SABD, UABD
		return absDiff(a, b, eb, sg), false
	case 0x0f: // SABA, UABA
		return d + absDiff(a, b, eb, sg), false
	case 0x10: // ADD, SUB
		if u {
			return a - b, false
		}
		return a + b, false
	case 0x11: // CMTST, CMEQ
		if u {
			return all(a == b, eb), false
		}
		return all(a&b != 0, eb), false
	case 0x12: // MLA, MLS
		if u {
			return d - a*b, false
		}
		return d + a*b, false
	case 0x13: // MUL, PMUL
		if u {
			_, lo := clmul(a, b)
			return lo, false
		}
		return a * b, false
	}
	// SQDMULH, SQRDMULH
	return doublingHigh(0, a, b, eb, u, false)
}

// threeSame runs the three same instructions of integers, and leaves those
// of floating point to threeSameFP.
func (s *Interpreter) threeSame(i uint32, scalar bool) bool {
	q, u, size, op := i>>30&1, i>>29&1 != 0, i>>22&3, i>>11&31
	switch op {
	case 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f:
		return s.threeSameFP(i, scalar, false)
	case 0x03:
		return !scalar && s.bitwise(i)
	case 0x00, 0x02, 0x04, 0x0c, 0x0d, 0x0e, 0x0f, 0x12, 0x14, 0x15:
		if scalar || size == 3 {
			return false
		}
	case 0x13:
		if scalar || size == 3 || u && size != 0 {
			return false
		}
	case 0x16:
		if size == 0 || size == 3 {
			return false
		}
	case 0x17:
		if scalar || u || size == 3 && q == 0 {
			return false
		}
	case 0x01, 0x05, 0x09, 0x0b:
		if !scalar && size == 3 && q == 0 {
			return false
		}
	default: // 0x06, 0x07, 0x08, 0x0a, 0x10, 0x11
		if scalar && size != 3 || !scalar && size == 3 && q == 0 {
			return false
		}
	}
	eb := uint32(8) << size
	elems := 1
	if !scalar {
		elems = int(64 << q / eb)
	}
	n, m, d := s.r.v[rn(i)], s.r.v[rm(i)], s.r.v[rd(i)]
	var r vec
	if op == 0x14 || op == 0x15 || op == 0x17 { // SMAXP, SMINP, ADDP and the unsigned
		for e := range elems {
			src, k := &n, 2*e
			if k >= elems {
				src, k = &m, k-elems
			}
			a, b := src.get(k, eb), src.get(k+1, eb)
			switch {
			case op == 0x17:
				a += b
			case less(a, b, eb, !u) == (op == 0x14):
				a = b
			}
			r.put(e, eb, a)
		}
	} else {
		qc := false
		for e := range elems {
			v, sat := sameInt(op, u, eb, n.get(e, eb), m.get(e, eb), d.get(e, eb))
			qc = qc || sat
			r.put(e, eb, v)
		}
		if qc {
			s.saturated()
		}
	}
	s.setV(rd(i), r, q&^bit32(scalar))
	return true
}

func bit32(b bool) uint32 { return uint32(bit(b)) }

// bitwise runs AND, BIC, ORR, ORN, EOR, BSL, BIT and BIF of vectors.
func (s *Interpreter) bitwise(i uint32) bool {
	q := i >> 30 & 1
	n, m, d := s.r.v[rn(i)], s.r.v[rm(i)], s.r.v[rd(i)]
	f := func(a, b, c uint64) uint64 {
		switch i>>29&1<<2 | i>>22&3 {
		case 0:
			return a & b
		case 1:
			return a &^ b
		case 2:
			return a | b
		case 3:
			return a | ^b
		case 4:
			return a ^ b
		case 5: // BSL
			return c&a | ^c&b
		case 6: // BIT
			return a&b | c&^b
		}
		return a&^b | c&b // BIF
	}
	s.setV(rd(i), vecOf(f(n.lo(), m.lo(), d.lo()), f(n.hi(), m.hi(), d.hi())), q)
	return true
}

// threeDifferent runs the instructions of three registers whose elements
// differ in size: long, wide and narrowing ones.
func (s *Interpreter) threeDifferent(i uint32, scalar bool) bool {
	q, u, size, op := i>>30&1, i>>29&1 != 0, i>>22&3, i>>12&15
	saturating := op == 9 || op == 11 || op == 13
	switch {
	case scalar:
		if !saturating || u || size == 0 || size == 3 {
			return false
		}
	case op == 15:
		return false
	case op == 14: // PMULL
		if u || size == 1 || size == 2 || size == 3 && !s.has(isaPMULL) {
			return false
		}
	case saturating:
		if u || size == 0 || size == 3 {
			return false
		}
	case size == 3:
		return false
	}
	eb := uint32(8) << size
	n, m, d := s.r.v[rn(i)], s.r.v[rm(i)], s.r.v[rd(i)]
	elems, half := 64/int(eb), int(q)*64/int(eb)
	if scalar {
		elems, half = 1, 0
	}
	var r vec
	switch op {
	case 4, 6: // ADDHN, SUBHN, RADDHN, RSUBHN
		for e := range elems {
			v := n.get(e, 2*eb)
			if op == 4 {
				v += m.get(e, 2*eb)
			} else {
				v -= m.get(e, 2*eb)
			}
			if u {
				v += 1 << (eb - 1)
			}
			r.put(e, eb, v&ones(2*eb)>>eb)
		}
		s.setHalf(rd(i), q, r.lo())
		return true
	case 14:
		if size == 3 {
			hi, lo := clmul(le.Uint64(n[8*q:]), le.Uint64(m[8*q:]))
			r = vecOf(lo, hi)
		} else {
			for e := range 8 {
				_, lo := clmul(n.get(half+e, 8), m.get(half+e, 8))
				r.put(e, 16, lo)
			}
		}
		s.setV(rd(i), r, 1)
		return true
	}
	sg, qc := !u, false
	for e := range elems {
		var a uint64
		if op == 1 || op == 3 { // wide
			a = n.get(e, 2*eb)
		} else {
			a = ext(n.get(half+e, eb), eb, sg)
		}
		b := ext(m.get(half+e, eb), eb, sg)
		acc := d.get(e, 2*eb)
		var v uint64
		switch op {
		case 0, 1:
			v = a + b
		case 2, 3:
			v = a - b
		case 5:
			v = acc + absDiff(a, b, 64, true)
		case 7:
			v = absDiff(a, b, 64, true)
		case 8:
			v = acc + a*b
		case 10:
			v = acc - a*b
		case 12:
			v = a * b
		default: // SQDMLAL, SQDMLSL, SQDMULL
			p, sat := doublingLong(a, b, eb)
			v = p.lo
			if op != 13 {
				var sat2 bool
				w := wideOf(acc, 2*eb, true)
				if op == 9 {
					v, sat2 = w.add(p).sat(2*eb, true)
				} else {
					v, sat2 = w.sub(p).sat(2*eb, true)
				}
				sat = sat || sat2
			}
			qc = qc || sat
		}
		r.put(e, 2*eb, v)
	}
	if qc {
		s.saturated()
	}
	if scalar {
		s.setScalar(rd(i), 2*eb, r.get(0, 2*eb))
	} else {
		s.setV(rd(i), r, 1)
	}
	return true
}

// twoMisc runs the integer instructions of two registers, and leaves those
// of floating point to twoMiscFP.
func (s *Interpreter) twoMisc(i uint32, scalar bool) bool {
	q, u, size, op := i>>30&1, i>>29&1 != 0, i>>22&3, i>>12&31
	switch {
	case op >= 0x0c && op < 0x12 || op >= 0x15:
		return s.twoMiscFP(i, scalar, false)
	case op == 0x12 || op == 0x14: // XTN, SQXTUN, SQXTN, UQXTN
		if size == 3 || scalar && op == 0x12 && !u {
			return false
		}
		return s.narrow(i, scalar)
	case scalar:
		switch op {
		case 0x03, 0x07:
		case 0x08, 0x09, 0x0b:
			if size != 3 {
				return false
			}
		case 0x0a:
			if size != 3 || u {
				return false
			}
		default:
			return false
		}
	}
	eb := uint32(8) << size
	elems := int(64 << q / eb)
	if scalar {
		elems = 1
	}
	n, d := s.r.v[rn(i)], s.r.v[rd(i)]
	var r vec
	switch op {
	case 0x00, 0x01: // REV64, REV32, REV16
		container := uint32(64) >> (op<<1 | bit32(u))
		if op == 1 && u || eb >= container {
			return false
		}
		k := int(container/eb) - 1
		for e := range elems {
			r.put(e, eb, n.get(e^k, eb))
		}
	case 0x02, 0x06: // SADDLP, UADDLP, SADALP, UADALP
		if size == 3 {
			return false
		}
		for e := range elems / 2 {
			v := ext(n.get(2*e, eb), eb, !u) + ext(n.get(2*e+1, eb), eb, !u)
			if op == 6 {
				v += d.get(e, 2*eb)
			}
			r.put(e, 2*eb, v)
		}
	case 0x04: // CLS, CLZ
		if size == 3 {
			return false
		}
		for e := range elems {
			x := n.get(e, eb)
			if u {
				r.put(e, eb, uint64(int(eb)-bits.Len64(x)))
			} else {
				r.put(e, eb, uint64(int(eb)-1-bits.Len64((x>>1^x)&ones(eb-1))))
			}
		}
	case 0x05: // CNT, NOT, RBIT
		switch {
		case !u && size == 0:
			for e := range elems {
				r[e] = byte(bits.OnesCount8(n[e]))
			}
		case u && size == 0:
			r = vecOf(^n.lo(), ^n.hi())
		case u && size == 1:
			for e := range 8 << q {
				r[e] = bits.Reverse8(n[e])
			}
		default:
			return false
		}
	case 0x13: // SHLL
		if !u || size == 3 {
			return false
		}
		half := int(q) * 64 / int(eb)
		for e := range 64 / int(eb) {
			r.put(e, 2*eb, n.get(half+e, eb)<<eb)
		}
		s.setV(rd(i), r, 1)
		return true
	default: // 0x03, 0x07, 0x08 to 0x0b
		if !scalar && size == 3 && q == 0 || op == 0x0a && u {
			return false
		}
		qc := false
		for e := range elems {
			x := n.get(e, eb)
			var v uint64
			var sat bool
			switch op {
			case 0x03: // SUQADD, USQADD
				acc := d.get(e, eb)
				v, sat = wideOf(acc, eb, !u).add(wideOf(x, eb, u)).sat(eb, !u)
			case 0x07: // SQABS, SQNEG
				w := wideOf(x, eb, true)
				if u || w.hi < 0 {
					w = wideS(0).sub(w)
				}
				v, sat = w.sat(eb, true)
			case 0x08: // CMGT, CMGE zero
				v = all(signed64(x, eb) > 0 || u && x == 0, eb)
			case 0x09: // CMEQ, CMLE zero
				v = all(x == 0 || u && signed64(x, eb) < 0, eb)
			case 0x0a: // CMLT zero
				v = all(signed64(x, eb) < 0, eb)
			case 0x0b: // ABS, NEG
				if u || signed64(x, eb) < 0 {
					v = -x
				} else {
					v = x
				}
			}
			qc = qc || sat
			r.put(e, eb, v)
		}
		if qc {
			s.saturated()
		}
	}
	if scalar {
		s.setScalar(rd(i), eb, r.get(0, eb))
	} else {
		s.setV(rd(i), r, q)
	}
	return true
}

// narrow runs XTN, SQXTUN, SQXTN and UQXTN.
func (s *Interpreter) narrow(i uint32, scalar bool) bool {
	q, u, op := i>>30&1, i>>29&1 != 0, i>>12&31
	eb := uint32(8) << (i >> 22 & 3)
	elems := 64 / int(eb)
	if scalar {
		elems = 1
	}
	n := s.r.v[rn(i)]
	var r vec
	qc := false
	for e := range elems {
		x := n.get(e, 2*eb)
		var v uint64
		var sat bool
		switch {
		case op == 0x12 && !u: // XTN
			v = x
		case op == 0x12: // SQXTUN
			v, sat = wideOf(x, 2*eb, true).sat(eb, false)
		default: // SQXTN, UQXTN
			v, sat = wideOf(x, 2*eb, !u).sat(eb, !u)
		}
		qc = qc || sat
		r.put(e, eb, v)
	}
	if qc {
		s.saturated()
	}
	if scalar {
		s.setScalar(rd(i), eb, r.get(0, eb))
	} else {
		s.setHalf(rd(i), q, r.lo())
	}
	return true
}

// acrossLanes runs the reductions of a vector to a scalar.
func (s *Interpreter) acrossLanes(i uint32) bool {
	q, u, size, op := i>>30&1, i>>29&1 != 0, i>>22&3, i>>12&31
	switch op {
	case 0x0c, 0x0f:
		return s.reduceFP(i)
	case 0x03, 0x0a, 0x1a: // SADDLV, SMAXV, SMINV and the unsigned
	case 0x1b: // ADDV
		if u {
			return false
		}
	default:
		return false
	}
	if size == 3 || size == 2 && q == 0 {
		return false
	}
	eb := uint32(8) << size
	elems := int(64 << q / eb)
	n := s.r.v[rn(i)]
	v := ext(n.get(0, eb), eb, !u)
	for e := 1; e < elems; e++ {
		x := ext(n.get(e, eb), eb, !u)
		switch op {
		case 0x03, 0x1b:
			v += x
		case 0x0a:
			if less(v, x, 64, !u) {
				v = x
			}
		default:
			if less(x, v, 64, !u) {
				v = x
			}
		}
	}
	if op == 0x03 {
		s.setScalar(rd(i), 2*eb, v)
	} else {
		s.setScalar(rd(i), eb, v)
	}
	return true
}

// scalarPairwise runs ADDP of a scalar, and leaves the pairs of floating
// point to pairwiseFP.
func (s *Interpreter) scalarPairwise(i uint32) bool {
	if i>>12&31 != 0x1b {
		return s.pairwiseFP(i)
	}
	if i>>29&1 != 0 || i>>22&3 != 3 {
		return false
	}
	n := s.r.v[rn(i)]
	s.setScalar(rd(i), 64, n.lo()+n.hi())
	return true
}

// shiftImmediate runs the shifts by an immediate, of vectors and scalars,
// and the conversions of fixed point.
func (s *Interpreter) shiftImmediate(i uint32, scalar bool) bool {
	q, u, immh, op := i>>30&1, i>>29&1 != 0, i>>19&15, i>>11&31
	immhb := i >> 16 & 127
	eb := uint32(8) << (31 - bits.LeadingZeros32(immh))
	right, left := 2*eb-immhb, immhb-eb
	elems := int(64 << q / eb)
	if scalar {
		elems = 1
	}
	n, d := s.r.v[rn(i)], s.r.v[rd(i)]
	var r vec
	qc := false
	switch op {
	case 0x00, 0x02, 0x04, 0x06, 0x08, 0x0a, 0x0c, 0x0e:
		switch {
		case scalar && eb != 64 && op < 0x0c, !scalar && eb == 64 && q == 0:
			return false
		case (op == 0x08 || op == 0x0c) && !u:
			return false
		}
		for e := range elems {
			x := n.get(e, eb)
			var v uint64
			var sat bool
			switch op {
			case 0x08: // SRI
				keep := ones(eb) &^ (ones(eb) >> right)
				v = d.get(e, eb)&keep | x>>right
			case 0x0a: // SHL, SLI
				v = x << left
				if u {
					v |= d.get(e, eb) & ones(left)
				}
			case 0x0c: // SQSHLU
				v, sat = shiftLeftSat(x, left, eb, true, false)
			case 0x0e: // SQSHL, UQSHL
				v, sat = shiftLeftSat(x, left, eb, !u, !u)
			default: // SSHR, SSRA, SRSHR, SRSRA and the unsigned
				v = shiftRight(x, right, eb, !u, op&4 != 0)
				if op&2 != 0 {
					v += d.get(e, eb)
				}
			}
			qc = qc || sat
			r.put(e, eb, v)
		}
	case 0x10, 0x11, 0x12, 0x13:
		// SHRN, RSHRN, SQSHRUN, SQRSHRUN, SQSHRN, SQRSHRN and UQ
		if eb == 64 || scalar && op < 0x12 && !u {
			return false
		}
		if !scalar {
			elems = 64 / int(eb)
		}
		round := op&1 != 0
		for e := range elems {
			x := n.get(e, 2*eb)
			var v uint64
			var sat bool
			switch {
			case op < 0x12 && !u:
				v = shiftRight(x, right, 2*eb, false, round)
			case op < 0x12:
				v, sat = wideS(int64(shiftRight(x, right, 2*eb, true, round))).sat(eb, false)
			case u:
				v, sat = wideU(shiftRight(x, right, 2*eb, false, round)).sat(eb, false)
			default:
				v, sat = wideS(int64(shiftRight(x, right, 2*eb, true, round))).sat(eb, true)
			}
			qc = qc || sat
			r.put(e, eb, v)
		}
		if qc {
			s.saturated()
		}
		if scalar {
			s.setScalar(rd(i), eb, r.get(0, eb))
		} else {
			s.setHalf(rd(i), q, r.lo())
		}
		return true
	case 0x14: // SSHLL, USHLL
		if eb == 64 || scalar {
			return false
		}
		half := int(q) * 64 / int(eb)
		for e := range 64 / int(eb) {
			r.put(e, 2*eb, ext(n.get(half+e, eb), eb, !u)<<left)
		}
		s.setV(rd(i), r, 1)
		return true
	case 0x1c, 0x1f:
		return s.fixedVector(i, scalar, eb, right)
	default:
		return false
	}
	if qc {
		s.saturated()
	}
	if scalar {
		s.setScalar(rd(i), eb, r.get(0, eb))
	} else {
		s.setV(rd(i), r, q)
	}
	return true
}

// byElement runs the instructions of a vector or scalar and an element:
// those of integers here, of floating point in byElementFP.
func (s *Interpreter) byElement(i uint32, scalar bool) bool {
	q, u, size, op := i>>30&1, i>>29&1 != 0, i>>22&3, i>>12&15
	l, m1, h := i>>21&1, i>>20&1, i>>11&1
	switch bit32(u)<<4 | op {
	case 0x10, 0x14, 0x08: // MLA, MLS, MUL
		if scalar {
			return false
		}
	case 0x02, 0x12, 0x06, 0x16, 0x0a, 0x1a: // SMLAL, SMLSL, SMULL and the unsigned
		if scalar {
			return false
		}
	case 0x0e, 0x1e: // SDOT, UDOT
		if scalar || size != 2 || !s.has(isaDotProd) {
			return false
		}
	case 0x03, 0x07, 0x0b, 0x0c, 0x0d: // SQDMLAL, SQDMLSL, SQDMULL, SQDMULH, SQRDMULH
	case 0x1d, 0x1f: // SQRDMLAH, SQRDMLSH
		if !s.has(isaRDM) {
			return false
		}
	case 0x1b:
		return false
	default:
		return s.byElementFP(i, scalar)
	}
	var index int
	mreg := rm(i)
	switch size {
	case 1:
		index, mreg = int(h<<2|l<<1|m1), mreg&15
	case 2:
		index = int(h<<1 | l)
	default:
		return false
	}
	eb := uint32(8) << size
	n, m, d := s.r.v[rn(i)], s.r.v[mreg], s.r.v[rd(i)]
	b := m.get(index, eb)
	var r vec
	if op == 14 { // SDOT, UDOT
		for e := range 2 << q {
			acc := d.get(e, 32)
			for k := range 4 {
				acc += ext(n.get(4*e+k, 8), 8, !u) * ext(m.get(4*index+k, 8), 8, !u)
			}
			r.put(e, 32, acc)
		}
		s.setV(rd(i), r, q)
		return true
	}
	elems := int(64 << q / eb)
	if scalar {
		elems = 1
	}
	qc := false
	switch op {
	case 0, 4, 8, 12, 13, 15: // same size
		for e := range elems {
			a := n.get(e, eb)
			var v uint64
			var sat bool
			switch op {
			case 0:
				v = d.get(e, eb) + a*b
			case 4:
				v = d.get(e, eb) - a*b
			case 8:
				v = a * b
			case 12:
				v, sat = doublingHigh(0, a, b, eb, false, false)
			case 13:
				if u { // SQRDMLAH
					v, sat = doublingHigh(d.get(e, eb), a, b, eb, true, false)
				} else {
					v, sat = doublingHigh(0, a, b, eb, true, false)
				}
			case 15: // SQRDMLSH
				v, sat = doublingHigh(d.get(e, eb), a, b, eb, true, true)
			}
			qc = qc || sat
			r.put(e, eb, v)
		}
		if qc {
			s.saturated()
		}
		if scalar {
			s.setScalar(rd(i), eb, r.get(0, eb))
		} else {
			s.setV(rd(i), r, q)
		}
		return true
	}
	// Long: SMLAL, SMLSL, SMULL, SQDMLAL, SQDMLSL, SQDMULL and UMLAL to UMULL
	half := int(q) * 64 / int(eb)
	elems = 64 / int(eb)
	if scalar {
		elems, half = 1, 0
	}
	sg := !u
	bx := ext(b, eb, sg)
	for e := range elems {
		a := ext(n.get(half+e, eb), eb, sg)
		acc := d.get(e, 2*eb)
		var v uint64
		switch op {
		case 2:
			v = acc + a*bx
		case 6:
			v = acc - a*bx
		case 10:
			v = a * bx
		default:
			p, sat := doublingLong(a, b, eb)
			v = p.lo
			if op != 11 {
				var sat2 bool
				w := wideOf(acc, 2*eb, true)
				if op == 3 {
					v, sat2 = w.add(p).sat(2*eb, true)
				} else {
					v, sat2 = w.sub(p).sat(2*eb, true)
				}
				sat = sat || sat2
			}
			qc = qc || sat
		}
		r.put(e, 2*eb, v)
	}
	if qc {
		s.saturated()
	}
	if scalar {
		s.setScalar(rd(i), 2*eb, r.get(0, 2*eb))
	} else {
		s.setV(rd(i), r, 1)
	}
	return true
}

// threeExtension runs SQRDMLAH, SQRDMLSH, SDOT and UDOT of three registers,
// and leaves the others of the encoding group to complexBF16.
func (s *Interpreter) threeExtension(i uint32, scalar bool) bool {
	q, u, size, op := i>>30&1, i>>29&1 != 0, i>>22&3, i>>11&15
	eb := uint32(8) << size
	n, m, d := s.r.v[rn(i)], s.r.v[rm(i)], s.r.v[rd(i)]
	var r vec
	switch {
	case u && op < 2: // SQRDMLAH, SQRDMLSH
		if !s.has(isaRDM) || size == 0 || size == 3 {
			return false
		}
		elems := int(64 << q / eb)
		if scalar {
			elems = 1
		}
		qc := false
		for e := range elems {
			v, sat := doublingHigh(d.get(e, eb), n.get(e, eb), m.get(e, eb), eb, true, op == 1)
			qc = qc || sat
			r.put(e, eb, v)
		}
		if qc {
			s.saturated()
		}
		if scalar {
			s.setScalar(rd(i), eb, r.get(0, eb))
		} else {
			s.setV(rd(i), r, q)
		}
		return true
	case scalar:
		return false
	case op == 2: // SDOT, UDOT
		if !s.has(isaDotProd) || size != 2 {
			return false
		}
		for e := range 2 << q {
			acc := d.get(e, 32)
			for k := range 4 {
				acc += ext(n.get(4*e+k, 8), 8, !u) * ext(m.get(4*e+k, 8), 8, !u)
			}
			r.put(e, 32, acc)
		}
		s.setV(rd(i), r, q)
		return true
	case u && op >= 8:
		return s.complexBF16(i)
	}
	return false
}
