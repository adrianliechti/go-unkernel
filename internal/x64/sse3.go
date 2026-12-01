package x64

import (
	"math/big"

	x "golang.org/x/arch/x86/x86asm"
)

func (c *CPU) fisttp() bool { return c.fist(3, true) }

// toInteger rounds z, which is finite, to an integer the way the two bits
// of a rounding control say: to the nearest one, and the even one of two;
// down; up; or toward zero. exact says that z was an integer.
func toInteger(z *big.Float, mode uint16) (i *big.Int, exact bool) {
	i, accuracy := z.Int(nil)
	if accuracy == big.Exact {
		return i, true
	}
	// i is z without its fraction.
	away := false
	switch mode & 3 {
	case 0:
		half := new(big.Float).SetPrec(64).Sub(z, new(big.Float).SetInt(i))
		switch half.Abs(half).Cmp(big.NewFloat(0.5)) {
		case 1:
			away = true
		case 0:
			away = i.Bit(0) == 1
		}
	case 1:
		away = z.Sign() < 0
	case 2:
		away = z.Sign() > 0
	}
	if away {
		i.Add(i, big.NewInt(int64(z.Sign())))
	}
	return i, false
}

// fist is FIST, FISTP and FISTTP: ST(0) as an integer in memory, rounded as
// mode says, and popped or not.
func (c *CPU) fist(mode uint16, pop bool) bool {
	n := c.inst.MemBytes
	top := c.st(0)
	e := unpack80(c.r.st[top][:])
	v := uint64(1) << (8*n - 1) // integer indefinite on masked invalid conversion
	var status uint16
	if c.r.fpuTW>>(2*top)&3 == 3 {
		status = 0x41 // stack underflow and invalid operation
	} else if e.exponent&0x7fff == 0x7fff {
		status = 1
	} else {
		i, exact := toInteger(e.number(), mode)
		if !i.IsInt64() || signed(uint64(i.Int64()), n) != i.Int64() {
			status = 1
		} else {
			v = uint64(i.Int64())
			if !exact {
				status = 1 << 5
			}
		}
	}
	if status&0x3f&^c.r.fpuCW != 0 {
		c.r.fpuSW = c.r.fpuSW&^0x200 | status | 0x8080
		return true
	}
	if c.write(c.inst.Args[0], n, v) {
		c.r.fpuSW = c.r.fpuSW&^0x200 | status
		if pop {
			c.popST()
		}
	}
	return true
}

// frndint rounds ST(0) to an integer as the control word says.
func (c *CPU) frndint() bool {
	top := c.st(0)
	if c.r.fpuTW>>(2*top)&3 == 3 {
		c.r.fpuSW = c.r.fpuSW&^0x200 | 0x41
		return true
	}
	e := unpack80(c.r.st[top][:])
	if e.exponent&0x7fff == 0x7fff || e.exponent&0x7fff == 0 && e.significand == 0 {
		return true
	}
	i, exact := toInteger(e.number(), c.r.fpuCW>>10)
	if exact {
		return true
	}
	rounded := fromNumber(new(big.Float).SetPrec(64).SetInt(i))
	rounded.exponent |= e.exponent & 0x8000 // a zero keeps the sign
	c.setST(0, rounded)
	c.r.fpuSW = c.r.fpuSW&^0x200 | 1<<5
	return true
}

func (c *CPU) sse3() bool {
	i := c.inst
	a, b := i.Args[0], i.Args[1]
	if i.Op == x.LDDQU {
		s, ok := c.getVector(b, 16)
		return ok && c.putVector(a, s, 16)
	}
	size := 16
	if i.Op == x.MOVDDUP {
		size = 8
	}
	s, ok := c.alignedVector(b, size)
	if !ok {
		return false
	}
	var out vector
	switch i.Op {
	case x.MOVDDUP:
		copy(out[:8], s[:8])
		copy(out[8:], s[:8])
	case x.MOVSHDUP, x.MOVSLDUP:
		off := 0
		if i.Op == x.MOVSHDUP {
			off = 4
		}
		for j := 0; j < 16; j += 4 {
			copy(out[j:j+4], s[j&8+off:])
		}
	default:
		d, _ := c.getVector(a, 16)
		n := 4
		switch i.Op {
		case x.ADDSUBPD, x.HADDPD, x.HSUBPD:
			n = 8
		}
		add, sub := x.ADDPS, x.SUBPS
		if n == 8 {
			add, sub = x.ADDPD, x.SUBPD
		}
		var status uint32
		for j := 0; j < 16; j += n {
			l, r := d[j:j+n], s[j:j+n]
			if i.Op != x.ADDSUBPS && i.Op != x.ADDSUBPD {
				input := d
				if j >= 8 {
					input = s
				}
				p := 2 * (j & 7)
				l, r = input[p:p+n], input[p+n:p+2*n]
			}
			op := add
			if i.Op == x.HSUBPS || i.Op == x.HSUBPD ||
				(i.Op == x.ADDSUBPS || i.Op == x.ADDSUBPD) && (j/n)%2 == 0 {
				op = sub
			}
			copy(out[j:j+n], l)
			status |= c.arithmetic(op, out[j:], r, n)
		}
		if c.raise(status) {
			return true
		}
	}
	return c.putVector(a, out, 16)
}

func (c *CPU) ssse3() bool {
	i := c.inst
	a, b := i.Args[0], i.Args[1]
	size := vectorSize(a)
	s, ok := c.alignedVector(b, size)
	if !ok {
		return false
	}
	d, _ := c.getVector(a, size)
	var out vector
	switch i.Op {
	case x.PALIGNR:
		var joined [32]byte
		copy(joined[:size], s[:size])
		copy(joined[size:], d[:size])
		off := min(2*size, int(byte(c.read(i.Args[2], 1))))
		copy(out[:size], joined[off:2*size])
	case x.PSHUFB:
		for j, selector := range s[:size] {
			if selector&0x80 == 0 {
				out[j] = d[int(selector)&(size-1)]
			}
		}
	case x.PMADDUBSW:
		for j := 0; j < size; j += 2 {
			v := int64(d[j])*int64(int8(s[j])) + int64(d[j+1])*int64(int8(s[j+1]))
			setLane(out[j:], 2, saturateWord(v))
		}
	case x.PMULHRSW:
		for j := 0; j < size; j += 2 {
			v := signed(lane(d[j:], 2), 2) * signed(lane(s[j:], 2), 2)
			setLane(out[j:], 2, uint64((v+0x4000)>>15))
		}
	case x.PHADDW, x.PHADDD, x.PHADDSW, x.PHSUBW, x.PHSUBD, x.PHSUBSW:
		n := 2
		if i.Op == x.PHADDD || i.Op == x.PHSUBD {
			n = 4
		}
		for j := 0; j < size; j += n {
			input := d
			if j >= size/2 {
				input = s
			}
			p := 2 * (j % (size / 2))
			l, r := signed(lane(input[p:], n), n), signed(lane(input[p+n:], n), n)
			v := l + r
			if i.Op == x.PHSUBW || i.Op == x.PHSUBD || i.Op == x.PHSUBSW {
				v = l - r
			}
			if i.Op == x.PHADDSW || i.Op == x.PHSUBSW {
				v = int64(saturateWord(v))
			}
			setLane(out[j:], n, uint64(v))
		}
	default: // PABS or PSIGN
		n := 1
		switch i.Op {
		case x.PABSW, x.PSIGNW:
			n = 2
		case x.PABSD, x.PSIGND:
			n = 4
		}
		for j := 0; j < size; j += n {
			sign := signed(lane(s[j:], n), n)
			v := signed(lane(d[j:], n), n)
			switch i.Op {
			case x.PABSB, x.PABSW, x.PABSD:
				v = sign
			}
			if sign < 0 {
				v = -v
			} else if sign == 0 {
				v = 0
			}
			setLane(out[j:], n, uint64(v))
		}
	}
	return c.putVector(a, out, size)
}

func saturateWord(v int64) uint64 { return uint64(max(-32768, min(32767, v))) }
