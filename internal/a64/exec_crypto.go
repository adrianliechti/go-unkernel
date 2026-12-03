//go:build amd64 || arm64

package a64

import "math/bits"

// The cryptographic extensions: AES, SHA1, SHA256, SHA512 and SHA3.

// The AES S-box and its inverse, computed from the field that defines
// them: the multiplicative inverse in GF(2^8), then an affine map.
var aesSbox, aesInvSbox [256]byte

func init() {
	// p runs through the field's elements as powers of 3, and q through
	// their inverses.
	p, q := byte(1), byte(1)
	for {
		t := p << 1
		if p&0x80 != 0 {
			t ^= 0x1b
		}
		p ^= t
		q ^= q << 1
		q ^= q << 2
		q ^= q << 4
		if q&0x80 != 0 {
			q ^= 0x09
		}
		aesSbox[p] = q ^ bits.RotateLeft8(q, 1) ^ bits.RotateLeft8(q, 2) ^ bits.RotateLeft8(q, 3) ^ bits.RotateLeft8(q, 4) ^ 0x63
		if p == 1 {
			break
		}
	}
	aesSbox[0] = 0x63
	for k, v := range aesSbox {
		aesInvSbox[v] = byte(k)
	}
}

// gmul multiplies in AES's GF(2^8).
func gmul(a, b byte) byte {
	var r byte
	for b != 0 {
		if b&1 != 0 {
			r ^= a
		}
		hi := a & 0x80
		a <<= 1
		if hi != 0 {
			a ^= 0x1b
		}
		b >>= 1
	}
	return r
}

// mixColumns is MixColumns, with the matrix's first row c.
func mixColumns(v vec, c [4]byte) (r vec) {
	for col := 0; col < 16; col += 4 {
		for row := range 4 {
			var x byte
			for k := range 4 {
				x ^= gmul(v[col+k], c[(k-row+4)%4])
			}
			r[col+row] = x
		}
	}
	return r
}

// aes runs AESE, AESD, AESMC and AESIMC.
func (s *Interpreter) aes(i uint32) bool {
	if !s.has(isaAES) || i>>22&3 != 0 {
		return false
	}
	d, n := rd(i), rn(i)
	src := s.r.v[n]
	var r vec
	switch i >> 12 & 31 {
	case 4, 5: // AESE, AESD: AddRoundKey, (Inv)ShiftRows and (Inv)SubBytes
		state := s.r.v[d]
		for k := range state {
			state[k] ^= src[k]
		}
		for col := range 4 {
			for row := range 4 {
				if i>>12&1 == 0 {
					r[4*col+row] = aesSbox[state[4*((col+row)%4)+row]]
				} else {
					r[4*col+row] = aesInvSbox[state[4*((col-row+4)%4)+row]]
				}
			}
		}
	case 6: // AESMC
		r = mixColumns(src, [4]byte{2, 3, 1, 1})
	case 7: // AESIMC
		r = mixColumns(src, [4]byte{14, 11, 13, 9})
	default:
		return false
	}
	s.r.v[d] = r
	return true
}

// The functions of SHA1 and SHA256.
func shaChoose(x, y, z uint32) uint32   { return (y^z)&x ^ z }
func shaParity(x, y, z uint32) uint32   { return x ^ y ^ z }
func shaMajority(x, y, z uint32) uint32 { return x&y | (x|y)&z }

// lanes32 are the four 32-bit elements of a vector.
func lanes32(v vec) [4]uint32 {
	return [4]uint32{uint32(v.get(0, 32)), uint32(v.get(1, 32)), uint32(v.get(2, 32)), uint32(v.get(3, 32))}
}

func vecWords(w [4]uint32) (v vec) {
	for k, x := range w {
		v.put(k, 32, uint64(x))
	}
	return v
}

// sha3Reg runs the SHA1 and SHA256 instructions of three registers.
func (s *Interpreter) sha3Reg(i uint32) bool {
	op := i >> 12 & 7
	switch {
	case i>>22&3 != 0, op <= 3 && !s.has(isaSHA1), op >= 4 && op <= 6 && !s.has(isaSHA2), op == 7:
		return false
	}
	d := rd(i)
	x, y, w := lanes32(s.r.v[d]), lanes32(s.r.v[rn(i)]), lanes32(s.r.v[rm(i)])
	switch op {
	case 0, 1, 2: // SHA1C, SHA1P, SHA1M
		f := [3]func(x, y, z uint32) uint32{shaChoose, shaParity, shaMajority}[op]
		e := y[0]
		for k := range 4 {
			t := f(x[1], x[2], x[3])
			e += bits.RotateLeft32(x[0], 5) + t + w[k]
			x[1] = bits.RotateLeft32(x[1], 30)
			x, e = [4]uint32{e, x[0], x[1], x[2]}, x[3]
		}
	case 3: // SHA1SU0
		x = [4]uint32{x[2] ^ x[0] ^ w[0], x[3] ^ x[1] ^ w[1], y[0] ^ x[2] ^ w[2], y[1] ^ x[3] ^ w[3]}
	case 4, 5: // SHA256H, SHA256H2
		if op == 5 {
			x, y = y, x
		}
		for k := range 4 {
			ch := shaChoose(y[0], y[1], y[2])
			maj := shaMajority(x[0], x[1], x[2])
			sigma1 := bits.RotateLeft32(y[0], -6) ^ bits.RotateLeft32(y[0], -11) ^ bits.RotateLeft32(y[0], -25)
			sigma0 := bits.RotateLeft32(x[0], -2) ^ bits.RotateLeft32(x[0], -13) ^ bits.RotateLeft32(x[0], -22)
			t := y[3] + sigma1 + ch + w[k]
			x[3] += t
			y[3] = t + sigma0 + maj
			// Y:X rotated left by 32 bits.
			x, y = [4]uint32{y[3], x[0], x[1], x[2]}, [4]uint32{x[3], y[0], y[1], y[2]}
		}
		if op == 5 {
			x = y
		}
	case 6: // SHA256SU1
		t0 := [4]uint32{y[1], y[2], y[3], w[0]}
		var r [4]uint32
		for k := range 4 {
			e := w[k%2+2]
			if k >= 2 {
				e = r[k-2]
			}
			e = bits.RotateLeft32(e, -17) ^ bits.RotateLeft32(e, -19) ^ e>>10
			r[k] = e + x[k] + t0[k]
		}
		x = r
	}
	s.r.v[d] = vecWords(x)
	return true
}

// sha2Reg runs SHA1H, SHA1SU1 and SHA256SU0.
func (s *Interpreter) sha2Reg(i uint32) bool {
	op := i >> 12 & 31
	switch {
	case i>>22&3 != 0, op <= 1 && !s.has(isaSHA1), op == 2 && !s.has(isaSHA2), op > 2:
		return false
	}
	d := rd(i)
	x, y := lanes32(s.r.v[d]), lanes32(s.r.v[rn(i)])
	switch op {
	case 0: // SHA1H
		x = [4]uint32{bits.RotateLeft32(y[0], 30)}
	case 1: // SHA1SU1
		t := [4]uint32{x[0] ^ y[1], x[1] ^ y[2], x[2] ^ y[3], x[3]}
		for k := range 4 {
			x[k] = bits.RotateLeft32(t[k], 1)
		}
		x[3] ^= bits.RotateLeft32(t[0], 2)
	case 2: // SHA256SU0
		t := [4]uint32{x[1], x[2], x[3], y[0]}
		for k := range 4 {
			e := t[k]
			x[k] += bits.RotateLeft32(e, -7) ^ bits.RotateLeft32(e, -18) ^ e>>3
		}
	}
	s.r.v[d] = vecWords(x)
	return true
}

// cryptoWide runs SHA512H, SHA512H2, SHA512SU0, SHA512SU1, RAX1, EOR3,
// BCAX and XAR.
func (s *Interpreter) cryptoWide(i uint32) bool {
	d, n, m := rd(i), rn(i), rm(i)
	vn, vm, vd := s.r.v[n], s.r.v[m], s.r.v[d]
	sha512, sha3 := s.has(isaSHA512), s.has(isaSHA3)
	ror := func(x uint64, k int) uint64 { return bits.RotateLeft64(x, -k) }
	var lo, hi uint64
	switch {
	case i&0xffe0f000 == 0xce608000: // SHA512 of three registers, and RAX1
		x, y, w := [2]uint64{vn.lo(), vn.hi()}, [2]uint64{vm.lo(), vm.hi()}, [2]uint64{vd.lo(), vd.hi()}
		switch i >> 10 & 3 {
		case 0: // SHA512H
			if !sha512 {
				return false
			}
			sigma1 := ror(y[1], 14) ^ ror(y[1], 18) ^ ror(y[1], 41)
			hi = y[1]&x[0] ^ ^y[1]&x[1]
			hi += sigma1 + w[1]
			t := hi + y[0]
			sigma1 = ror(t, 14) ^ ror(t, 18) ^ ror(t, 41)
			lo = t&y[1] ^ ^t&x[0]
			lo += sigma1 + w[0]
		case 1: // SHA512H2
			if !sha512 {
				return false
			}
			sigma0 := ror(y[0], 28) ^ ror(y[0], 34) ^ ror(y[0], 39)
			hi = x[0]&y[1] ^ x[0]&y[0] ^ y[1]&y[0]
			hi += sigma0 + w[1]
			sigma0 = ror(hi, 28) ^ ror(hi, 34) ^ ror(hi, 39)
			lo = hi&y[0] ^ hi&y[1] ^ y[1]&y[0]
			lo += sigma0 + w[0]
		case 2: // SHA512SU1
			if !sha512 {
				return false
			}
			sig1 := func(v uint64) uint64 { return ror(v, 19) ^ ror(v, 61) ^ v>>6 }
			hi = w[1] + sig1(x[1]) + y[1]
			lo = w[0] + sig1(x[0]) + y[0]
		default: // RAX1
			if !sha3 {
				return false
			}
			lo, hi = x[0]^bits.RotateLeft64(y[0], 1), x[1]^bits.RotateLeft64(y[1], 1)
		}
	case i&0xfffff000 == 0xcec08000: // SHA512SU0
		if !sha512 || i>>10&3 != 0 {
			return false
		}
		sig0 := func(v uint64) uint64 { return ror(v, 1) ^ ror(v, 8) ^ v>>7 }
		hi = vd.hi() + sig0(vn.lo())
		lo = vd.lo() + sig0(vd.hi())
	case i&0xff808000 == 0xce000000: // EOR3, BCAX
		va := s.r.v[ra(i)]
		switch {
		case !sha3:
			return false
		case i>>21&3 == 0:
			lo, hi = vn.lo()^vm.lo()^va.lo(), vn.hi()^vm.hi()^va.hi()
		case i>>21&3 == 1:
			lo, hi = vn.lo()^vm.lo()&^va.lo(), vn.hi()^vm.hi()&^va.hi()
		default:
			return false
		}
	case i&0xffe00000 == 0xce800000: // XAR
		if !sha3 {
			return false
		}
		k := int(i >> 10 & 63)
		lo, hi = ror(vn.lo()^vm.lo(), k), ror(vn.hi()^vm.hi(), k)
	default:
		return false
	}
	s.r.v[d] = vecOf(lo, hi)
	return true
}
