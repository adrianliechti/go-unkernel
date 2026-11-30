// SPDX-License-Identifier: GPL-2.0-or-later
// SHA instruction semantics adapted from unkernel, Copyright (C) 2026 Pooya Parsa.
//go:build amd64 || arm64

package a64

import "math/bits"

func gfMul(a, b byte) byte {
	var v byte
	for range 8 {
		v ^= a & (0 - (b & 1))
		a = a<<1 ^ (0-(a>>7))&0x1b
		b >>= 1
	}
	return v
}

// Invert in GF(2^8) with a fixed addition chain, including 0 -> 0.
func gfInverse(a byte) byte {
	x := a
	for range 6 {
		x = gfMul(gfMul(x, x), a)
	}
	return gfMul(x, x)
}
func aesRound(d, n [16]byte, op uint32) (out [16]byte) {
	if op < 2 {
		for r := range 4 {
			for c := range 4 {
				col := c + r
				if op == 1 {
					col = c - r
				}
				k := 4*(col&3) + r
				x := d[k] ^ n[k]
				if op == 0 {
					x = gfInverse(x)
					x ^= bits.RotateLeft8(x, 1) ^ bits.RotateLeft8(x, 2) ^ bits.RotateLeft8(x, 3) ^ bits.RotateLeft8(x, 4) ^ 0x63
				} else {
					x = gfInverse(bits.RotateLeft8(x, 1) ^ bits.RotateLeft8(x, 3) ^ bits.RotateLeft8(x, 6) ^ 5)
				}
				out[4*c+r] = x
			}
		}
		return
	}
	for k := 0; k < 16; k += 4 {
		col := [4]byte(n[k : k+4])
		if op == 3 {
			a, b := gfMul(col[0]^col[2], 4), gfMul(col[1]^col[3], 4)
			col[0] ^= a
			col[2] ^= a
			col[1] ^= b
			col[3] ^= b
		}
		all := col[0] ^ col[1] ^ col[2] ^ col[3]
		for j := range 4 {
			out[k+j] = all ^ col[j] ^ gfMul(col[j]^col[(j+1)&3], 2)
		}
	}
	return
}

func (s *Interpreter) crypto(i uint32) bool {
	d, n, m := i&31, i>>5&31, i>>16&31
	if i>>24 == 0xce {
		return s.sha512(i, d, n, m)
	}
	if i>>22&3 != 0 {
		return false
	}
	if i&0xff3e0c00 == 0x4e280800 {
		op := i >> 12 & 31
		if s.isa&1 == 0 || op < 4 || op > 7 {
			return false
		}
		s.r.v[d] = aesRound(s.r.v[d], s.r.v[n], op-4)
		return true
	}
	words := func(r uint32) (a [4]uint32) {
		for j := range a {
			a[j] = le.Uint32(s.r.v[r][j*4:])
		}
		return
	}
	x, y, w := words(d), words(n), words(m)
	var z [4]uint32
	rot := bits.RotateLeft32
	sigma0 := func(x uint32) uint32 { return rot(x, -7) ^ rot(x, -18) ^ x>>3 }
	sigma1 := func(x uint32) uint32 { return rot(x, -17) ^ rot(x, -19) ^ x>>10 }
	if i&0xff3e0c00 == 0x5e280800 {
		switch i >> 12 & 31 {
		case 0:
			if s.isa&4 == 0 {
				return false
			}
			z[0] = rot(y[0], 30)
		case 1:
			if s.isa&4 == 0 {
				return false
			}
			for j := range 3 {
				z[j] = rot(x[j]^y[j+1], 1)
			}
			z[3] = rot(x[3]^z[0], 1)
		case 2:
			if s.isa&8 == 0 {
				return false
			}
			t := [4]uint32{x[1], x[2], x[3], y[0]}
			for j := range 4 {
				z[j] = x[j] + sigma0(t[j])
			}
		default:
			return false
		}
	} else {
		op := i >> 12 & 7
		if op < 4 && s.isa&4 == 0 || op >= 4 && s.isa&8 == 0 {
			return false
		}
		switch op {
		case 0, 1, 2:
			e := y[0]
			for _, word := range w {
				v := x[1] ^ x[2] ^ x[3]
				switch op {
				case 0:
					v = x[3] ^ x[1]&(x[2]^x[3])
				case 2:
					v = x[1]&x[2] | x[3]&(x[1]|x[2])
				}
				x, e = [4]uint32{e + rot(x[0], 5) + v + word, x[0], rot(x[1], 30), x[2]}, x[3]
			}
			z = x
		case 3:
			t := [4]uint32{x[2], x[3], y[0], y[1]}
			for j := range 4 {
				z[j] = t[j] ^ x[j] ^ w[j]
			}
		case 4, 5:
			if op == 5 {
				x, y = y, x
			}
			for _, word := range w {
				t := y[3] + (rot(y[0], -6) ^ rot(y[0], -11) ^ rot(y[0], -25)) + (y[2] ^ y[0]&(y[1]^y[2])) + word
				mj := x[0]&x[1] | x[2]&(x[0]|x[1])
				v := t + (rot(x[0], -2) ^ rot(x[0], -13) ^ rot(x[0], -22)) + mj
				x, y = [4]uint32{v, x[0], x[1], x[2]}, [4]uint32{x[3] + t, y[0], y[1], y[2]}
			}
			z = x
			if op == 5 {
				z = y
			}
		case 6:
			t := [4]uint32{y[1], y[2], y[3], w[0]}
			for j := range 4 {
				a := w[(j+2)&3]
				if j >= 2 {
					a = z[j-2]
				}
				z[j] = x[j] + t[j] + sigma1(a)
			}
		default:
			return false
		}
	}
	for j, v := range z {
		le.PutUint32(s.r.v[d][j*4:], v)
	}
	return true
}

func (s *Interpreter) sha512(i, d, n, m uint32) bool {
	halves := func(r uint32) [2]uint64 { return [2]uint64{le.Uint64(s.r.v[r][:]), le.Uint64(s.r.v[r][8:])} }
	w, x, y := halves(d), halves(n), halves(m)
	var z [2]uint64
	r := bits.RotateLeft64
	switch {
	case i&0xffe0f000 == 0xce608000:
		op := i >> 10 & 3
		if op == 3 && s.isa&128 == 0 || op < 3 && s.isa&64 == 0 {
			return false
		}
		switch op {
		case 0:
			sum := func(a, b, c uint64) uint64 { return (c ^ a&(b^c)) + (r(a, -14) ^ r(a, -18) ^ r(a, -41)) }
			z[1] = sum(y[1], x[0], x[1]) + w[1]
			z[0] = sum(z[1]+y[0], y[1], x[0]) + w[0]
		case 1:
			sum := func(a, b, c uint64) uint64 { return (a&b | c&(a|b)) + (r(a, -28) ^ r(a, -34) ^ r(a, -39)) }
			z[1] = sum(y[0], x[0], y[1]) + w[1]
			z[0] = sum(z[1], y[0], y[1]) + w[0]
		case 2:
			for j := range z {
				a := x[j]
				z[j] = w[j] + (r(a, -19) ^ r(a, -61) ^ a>>6) + y[j]
			}
		case 3:
			for j := range z {
				z[j] = x[j] ^ r(y[j], 1)
			}
		}
	case i&0xfffffc00 == 0xcec08000:
		if s.isa&64 == 0 {
			return false
		}
		for j, a := range [2]uint64{w[1], x[0]} {
			z[j] = w[j] + (r(a, -1) ^ r(a, -8) ^ a>>7)
		}
	case i&0xffc08000 == 0xce000000:
		if s.isa&128 == 0 {
			return false
		}
		a := halves(i >> 10 & 31)
		for j := range z {
			if i>>21&1 == 0 {
				z[j] = x[j] ^ y[j] ^ a[j]
			} else {
				z[j] = x[j] ^ (y[j] &^ a[j])
			}
		}
	case i&0xffe00000 == 0xce800000:
		if s.isa&128 == 0 {
			return false
		}
		for j := range z {
			z[j] = r(x[j]^y[j], -int(i>>10&63))
		}
	default:
		return false
	}
	le.PutUint64(s.r.v[d][:], z[0])
	le.PutUint64(s.r.v[d][8:], z[1])
	return true
}
