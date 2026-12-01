package x64

import (
	"math"

	x "golang.org/x/arch/x86/x86asm"
)

// RCP and RSQRT allow implementation-dependent approximation. A rounded
// reciprocal satisfies their error bound. Both treat subnormal inputs as
// signed zero and preserve MXCSR, independent of its rounding mode.
func reciprocal(v uint32, sqrt bool) uint32 {
	sign, mag := v&0x80000000, v&0x7fffffff
	switch {
	case mag > 0x7f800000:
		return v | 0x400000
	case mag < 0x00800000:
		return sign | 0x7f800000
	case sqrt && sign != 0:
		return 0xffc00000
	}
	f := float64(math.Float32frombits(v))
	if sqrt {
		f = math.Sqrt(f)
	}
	out := math.Float32bits(float32(1 / f))
	if out&0x7f800000 == 0 {
		return sign
	}
	return out
}

func (c *CPU) packed() bool {
	i := c.inst
	a, b := i.Args[0], i.Args[1]
	size := vectorSize(a)
	if i.Op == x.RCPSS || i.Op == x.RSQRTSS {
		size = 4
	}
	s, ok := c.alignedVector(b, size)
	if !ok {
		return false
	}
	d, _ := c.getVector(a, size)
	var out vector
	switch i.Op {
	case x.RCPSS, x.RCPPS, x.RSQRTSS, x.RSQRTPS:
		for j := 0; j < size; j += 4 {
			le.PutUint32(out[j:], reciprocal(le.Uint32(s[j:]), i.Op == x.RSQRTSS || i.Op == x.RSQRTPS))
		}
	case x.PMULUDQ:
		for j := 0; j < size; j += 8 {
			le.PutUint64(out[j:], uint64(le.Uint32(d[j:]))*uint64(le.Uint32(s[j:])))
		}
	case x.PMULHW, x.PMULHUW:
		for j := 0; j < size; j += 2 {
			l, r := lane(d[j:], 2), lane(s[j:], 2)
			v := l * r
			if i.Op == x.PMULHW {
				v = uint64(signed(l, 2) * signed(r, 2))
			}
			setLane(out[j:], 2, v>>16)
		}
	case x.PMADDWD:
		for j := 0; j < size; j += 4 {
			lo := signed(lane(d[j:], 2), 2) * signed(lane(s[j:], 2), 2)
			hi := signed(lane(d[j+2:], 2), 2) * signed(lane(s[j+2:], 2), 2)
			le.PutUint32(out[j:], uint32(lo+hi))
		}
	case x.PSADBW:
		for j := 0; j < size; j++ {
			k := j &^ 7
			diff := max(d[j], s[j]) - min(d[j], s[j])
			le.PutUint16(out[k:], le.Uint16(out[k:])+uint16(diff))
		}
	case x.PACKUSWB, x.PACKSSWB, x.PACKSSDW:
		n := 1
		if i.Op == x.PACKSSDW {
			n = 2
		}
		lower, upper := -int64(1<<(8*n-1)), int64(1<<(8*n-1))-1
		if i.Op == x.PACKUSWB {
			lower, upper = 0, 255
		}
		for j := 0; j < size; j += n {
			src := d
			if j >= size/2 {
				src = s
			}
			pos := 2 * (j % (size / 2))
			v := signed(lane(src[pos:], 2*n), 2*n)
			setLane(out[j:], n, uint64(max(lower, min(upper, v))))
		}
	case x.PXOR, x.XORPD, x.XORPS, x.PAND, x.ANDPD, x.ANDPS, x.POR, x.ORPD, x.ORPS, x.PANDN, x.ANDNPD, x.ANDNPS:
		for j := range size {
			switch i.Op {
			case x.PXOR, x.XORPD, x.XORPS:
				out[j] = d[j] ^ s[j]
			case x.PAND, x.ANDPD, x.ANDPS:
				out[j] = d[j] & s[j]
			case x.POR, x.ORPD, x.ORPS:
				out[j] = d[j] | s[j]
			default:
				out[j] = ^d[j] & s[j]
			}
		}
	case x.PUNPCKLBW, x.PUNPCKHBW, x.PUNPCKLWD, x.PUNPCKHWD, x.PUNPCKLDQ, x.PUNPCKHDQ, x.PUNPCKLQDQ, x.PUNPCKHQDQ, x.UNPCKLPD, x.UNPCKHPD, x.UNPCKLPS, x.UNPCKHPS:
		n, off := 1, 0
		switch i.Op {
		case x.PUNPCKLWD, x.PUNPCKHWD:
			n = 2
		case x.PUNPCKLDQ, x.PUNPCKHDQ, x.UNPCKLPS, x.UNPCKHPS:
			n = 4
		case x.PUNPCKLQDQ, x.PUNPCKHQDQ, x.UNPCKLPD, x.UNPCKHPD:
			n = 8
		}
		switch i.Op {
		case x.PUNPCKHBW, x.PUNPCKHWD, x.PUNPCKHDQ, x.PUNPCKHQDQ, x.UNPCKHPD, x.UNPCKHPS:
			off = size / 2
		}
		for j := 0; j < size/2; j += n {
			copy(out[2*j:2*j+n], d[off+j:])
			copy(out[2*j+n:2*j+2*n], s[off+j:])
		}
	case x.PADDB, x.PADDW, x.PADDD, x.PADDQ, x.PSUBB, x.PSUBW, x.PSUBD, x.PSUBQ, x.PCMPEQB, x.PCMPEQW, x.PCMPEQD, x.PCMPGTB, x.PCMPGTW, x.PCMPGTD, x.PMINUB, x.PMAXUB, x.PMINSW, x.PMAXSW, x.PMULLW:
		n := 1
		switch i.Op {
		case x.PADDW, x.PSUBW, x.PCMPEQW, x.PCMPGTW, x.PMINSW, x.PMAXSW, x.PMULLW:
			n = 2
		case x.PADDD, x.PSUBD, x.PCMPEQD, x.PCMPGTD:
			n = 4
		case x.PADDQ, x.PSUBQ:
			n = 8
		}
		for j := 0; j < size; j += n {
			l, r := lane(d[j:], n), lane(s[j:], n)
			var z uint64
			switch i.Op {
			case x.PADDB, x.PADDW, x.PADDD, x.PADDQ:
				z = l + r
			case x.PSUBB, x.PSUBW, x.PSUBD, x.PSUBQ:
				z = l - r
			case x.PCMPEQB, x.PCMPEQW, x.PCMPEQD:
				z = flag(l == r, mask(n))
			case x.PCMPGTB, x.PCMPGTW, x.PCMPGTD:
				z = flag(signed(l, n) > signed(r, n), mask(n))
			case x.PMINUB:
				z = min(l, r)
			case x.PMAXUB:
				z = max(l, r)
			case x.PMINSW:
				z = uint64(min(signed(l, n), signed(r, n)))
			case x.PMAXSW:
				z = uint64(max(signed(l, n), signed(r, n)))
			case x.PMULLW:
				z = l * r
			}
			setLane(out[j:], n, z)
		}
	default: // unsigned average and signed/unsigned saturating add/subtract
		n := 1
		switch i.Op {
		case x.PAVGW, x.PADDSW, x.PADDUSW, x.PSUBSW, x.PSUBUSW:
			n = 2
		}
		for j := 0; j < size; j += n {
			l, r := lane(d[j:], n), lane(s[j:], n)
			var v uint64
			switch i.Op {
			case x.PAVGB, x.PAVGW:
				v = (l + r + 1) >> 1
			case x.PADDUSB, x.PADDUSW:
				v = min(l+r, mask(n))
			case x.PSUBUSB, x.PSUBUSW:
				v = max(l, r) - r
			default:
				z := signed(l, n) + signed(r, n)
				if i.Op == x.PSUBSB || i.Op == x.PSUBSW {
					z = signed(l, n) - signed(r, n)
				}
				limit := int64(1 << (8*n - 1))
				v = uint64(max(-limit, min(limit-1, z)))
			}
			setLane(out[j:], n, v)
		}
	}
	return c.putVector(a, out, size)
}
