// SPDX-License-Identifier: GPL-2.0-or-later
// AArch64 semantics adapted from unkernel, Copyright (C) 2026 Pooya Parsa.
//go:build amd64 || arm64

package a64

import (
	"hash/crc32"
	"math/bits"
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func (s *Interpreter) immediate(i uint32) bool {
	w := uint32(32) << (i >> 31)
	d, n := i&31, i>>5&31
	op := i >> 29 & 3
	r := i >> 16 & 63
	end := i >> 10 & 63
	var v uint64
	switch i >> 23 & 7 {
	case 0, 1: // ADR, ADRP
		w = 64
		disp := signOffset((i>>5&0x7ffff)<<2|i>>29&3, 21)
		v = s.r.pc + disp
		if i>>31 != 0 {
			v = s.r.pc&^4095 + disp<<12
		}
	case 2: // ADD/SUB (immediate)
		b := uint64(i>>10&4095) << (12 * (i >> 22 & 1))
		sub := op>>1 != 0
		if sub {
			b = ^b
		}
		v = s.add(s.base(n), b, bool64(sub), w, op&1 != 0)
		if op&1 == 0 {
			s.putBase(d, v)
			return true
		}
	case 4: // logical immediate
		nb := i >> 22 & 1
		if !validBitmask(i>>31, nb, end) {
			return false
		}
		width := uint32(1) << (bits.Len32(nb<<6|^end&63) - 1)
		elem := rotate(mask((end&(width-1))+1), r, width)
		for pos := uint32(0); pos < w; pos += width {
			v |= elem << pos
		}
		v = s.logical(op, s.x(n), v, w)
		if op != 3 {
			s.putBase(d, v)
			return true
		}
	case 5: // MOVN/MOVZ/MOVK
		sh := i >> 21 & 3
		if op == 1 || sh*16 >= w {
			return false
		}
		sh *= 16
		v = uint64(i>>5&65535) << sh
		switch op {
		case 0:
			v = ^v
		case 3:
			v |= s.x(d) &^ (uint64(65535) << sh)
		}
	case 6: // SBFM/BFM/UBFM
		if op == 3 || i>>31 != i>>22&1 || r >= w || end >= w {
			return false
		}
		var field uint64
		if end >= r {
			field = mask(end - r + 1)
			v = s.x(n) >> r & field
		} else {
			field = mask(end+1) << (w - r)
			v = s.x(n) << (w - r) & field
		}
		if op == 0 && s.x(n)>>end&1 != 0 {
			v |= ^mask(((end - r) & (w - 1)) + 1)
		}
		if op == 1 {
			v |= s.x(d) &^ field
		}
	case 7: // EXTR
		if op != 0 || i>>21&1 != 0 || i>>31 != i>>22&1 || end >= w {
			return false
		}
		v = s.x(i>>16&31)&mask(w)>>end | s.x(n)<<(w-end)
	default:
		return false
	}
	s.put(d, v&mask(w))
	return true
}

func (s *Interpreter) logical(op uint32, a, b uint64, w uint32) uint64 {
	var v uint64
	switch op {
	case 0, 3:
		v = a & b
	case 1:
		v = a | b
	case 2:
		v = a ^ b
	}
	v &= mask(w)
	if op == 3 {
		s.r.flags = uint32(v>>(w-1))<<31 | uint32(bool64(v == 0))<<30
	}
	return v
}

func shiftReg(v uint64, op, amount, w uint32) uint64 {
	v &= mask(w)
	switch op {
	case 0:
		return v << amount
	case 1:
		return v >> amount
	case 2:
		return uint64(signed(v, w) >> amount)
	default:
		return rotate(v, amount, w)
	}
}

func (s *Interpreter) integer(i uint32) bool {
	w := uint32(32) << (i >> 31)
	d, n, m := i&31, i>>5&31, i>>16&31
	op := i >> 29 & 3
	kind := i >> 10 & 63
	a, b := s.x(n), s.x(m)
	var v uint64
	// The same allocation checks protect both the native and interpreted forms.
	if _, ok := regOnly(i); !ok {
		return s.integerV86(i)
	}
	switch {
	case i>>28&1 == 0 && i>>24&1 == 0:
		b = shiftReg(b, i>>22&3, kind, w)
		if i>>21&1 != 0 {
			b = ^b
		}
		v = s.logical(op, a, b, w)
	case i>>28&1 == 0:
		ext := i>>21&1 != 0
		if ext {
			o := i >> 13 & 7
			size := uint32(8) << (o & 3)
			b &= mask(size)
			if o&4 != 0 {
				b = uint64(signed(b, size))
			}
			b <<= i >> 10 & 7
			a = s.base(n)
		} else {
			b = shiftReg(b, i>>22&3, kind, w)
		}
		sub := op>>1 != 0
		if sub {
			b = ^b
		}
		v = s.add(a, b, bool64(sub), w, op&1 != 0)
		if ext && op&1 == 0 {
			s.putBase(d, v)
			return true
		}
	case i>>24&1 != 0:
		acc := s.x(i >> 10 & 31)
		switch i >> 21 & 7 {
		case 0:
			v = a * b
		case 1:
			v = uint64(int64(int32(a)) * int64(int32(b)))
		case 5:
			v = uint64(uint32(a)) * uint64(uint32(b))
		case 2, 6:
			v, _ = bits.Mul64(a, b)
			if i>>21&7 == 2 {
				if int64(a) < 0 {
					v -= b
				}
				if int64(b) < 0 {
					v -= a
				}
			}
			s.put(d, v)
			return true
		default:
			return false
		}
		if i>>15&1 != 0 {
			v = acc - v
		} else {
			v += acc
		}
	case i>>21&7 == 0:
		if op>>1 != 0 {
			b = ^b
		}
		v = s.add(a, b, uint64(s.r.flags>>29&1), w, op&1 != 0)
	case i>>21&7 == 2:
		if !s.cond(i >> 12 & 15) {
			s.r.flags = (i & 15) << 28
			return true
		}
		if i>>11&1 != 0 {
			b = uint64(m)
		}
		sub := op>>1 != 0
		if sub {
			b = ^b
		}
		s.add(a, b, bool64(sub), w, true)
		return true
	case i>>21&7 == 4:
		v = a
		if !s.cond(i >> 12 & 15) {
			v = b
			if op>>1 != 0 {
				v = ^v
			}
			if i>>10&1 != 0 {
				v++
			}
		}
	case i>>30&1 != 0:
		switch kind {
		case 0:
			v = bits.Reverse64(a) >> (64 - w)
		case 1:
			v = (a&0xff00ff00ff00ff00)>>8 | (a&0x00ff00ff00ff00ff)<<8
		case 2:
			v = uint64(bits.ReverseBytes32(uint32(a))) | uint64(bits.ReverseBytes32(uint32(a>>32)))<<32
		case 3:
			v = bits.ReverseBytes64(a)
		case 4, 5:
			a &= mask(w)
			if kind == 5 {
				if a>>(w-1) != 0 {
					a = ^a
				}
				a = a<<1&mask(w) | 1
			}
			v = uint64(bits.LeadingZeros64(a) - int(64-w))
		}
	default:
		switch {
		case kind == 2:
			if b&mask(w) != 0 {
				v = (a & mask(w)) / (b & mask(w))
			}
		case kind == 3:
			if signed(b, w) != 0 {
				v = uint64(signed(a, w) / signed(b, w))
			}
		case kind >= 8 && kind <= 11:
			v = shiftReg(a, kind-8, uint32(b)&(w-1), w)
		case kind >= 16 && kind <= 23:
			if s.isa&16 == 0 {
				return false
			}
			var buf [8]byte
			le.PutUint64(buf[:], b)
			table := crc32.IEEETable
			if kind >= 20 {
				table = castagnoli
			}
			v = uint64(^crc32.Update(^uint32(a), table, buf[:1<<(kind&3)]))
		default:
			return false
		}
	}
	s.put(d, v&mask(w))
	return true
}
