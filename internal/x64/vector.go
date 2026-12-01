package x64

import (
	"math"

	x "golang.org/x/arch/x86/x86asm"
)

type vector [16]byte

func (c *CPU) getVector(a x.Arg, n int) (v vector, ok bool) {
	switch t := a.(type) {
	case x.Reg:
		if t >= x.X0 && t <= x.X15 {
			copy(v[:], c.r.ymm[t-x.X0][:n])
			return v, true
		}
		if t >= x.M0 && t <= x.M7 {
			copy(v[:], c.r.st[t-x.M0][:min(8, n)])
			return v, true
		}
		if _, w, _ := regInfo(t); w != 0 && n <= 8 {
			le.PutUint64(v[:], c.reg(t))
			return v, true
		}
	case x.Mem:
		return v, c.transfer(c.address(t, true), v[:n], false)
	}
	return v, false
}

// Legacy packed arithmetic with a 128-bit memory operand requires natural
// alignment. Scalar, MMX and explicitly unaligned instructions differ.
func (c *CPU) alignedVector(a x.Arg, n int) (vector, bool) {
	if m, ok := a.(x.Mem); ok && n == 16 && c.address(m, true)&15 != 0 {
		c.event, c.addr = gpf, c.r.rip
		return vector{}, false
	}
	return c.getVector(a, n)
}

func (c *CPU) putVector(a x.Arg, v vector, n int) bool {
	if c.event != running {
		return true
	}
	switch t := a.(type) {
	case x.Reg:
		if t >= x.X0 && t <= x.X15 {
			copy(c.r.ymm[t-x.X0][:n], v[:n])
			return true
		}
		if t >= x.M0 && t <= x.M7 {
			slot := &c.r.st[t-x.M0]
			copy(slot[:8], v[:8])
			le.PutUint16(slot[8:], 0xffff)
			c.r.fpuTW = 0
			return true
		}
		return c.write(t, n, le.Uint64(v[:8]))
	case x.Mem:
		c.transfer(c.address(t, true), v[:n], true)
		return true
	}
	return false
}

func lane(v []byte, n int) uint64 {
	switch n {
	case 1:
		return uint64(v[0])
	case 2:
		return uint64(le.Uint16(v))
	case 4:
		return uint64(le.Uint32(v))
	default:
		return le.Uint64(v)
	}
}

func setLane(v []byte, n int, z uint64) {
	switch n {
	case 1:
		v[0] = byte(z)
	case 2:
		le.PutUint16(v, uint16(z))
	case 4:
		le.PutUint32(v, uint32(z))
	case 8:
		le.PutUint64(v, z)
	}
}

func (c *CPU) vector() bool {
	op := c.inst.Op
	a, b := c.inst.Args[0], c.inst.Args[1]
	switch op {
	case x.PMULUDQ, x.PMULHW, x.PMULHUW, x.PMADDWD, x.PSADBW, x.PAVGB, x.PAVGW,
		x.PACKUSWB, x.PACKSSWB, x.PACKSSDW, x.PADDSB, x.PADDSW, x.PADDUSB, x.PADDUSW,
		x.PSUBSB, x.PSUBSW, x.PSUBUSB, x.PSUBUSW, x.RCPPS, x.RCPSS, x.RSQRTPS, x.RSQRTSS:
		return c.packed()
	case x.FXSAVE, x.FXSAVE64, x.FXRSTOR, x.FXRSTOR64:
		c.fxstate(op, a.(x.Mem))
		return true
	case x.ADDSD, x.ADDSS, x.SUBSD, x.SUBSS, x.MULSD, x.MULSS, x.DIVSD, x.DIVSS, x.MINSD, x.MINSS, x.MAXSD, x.MAXSS, x.SQRTSD, x.SQRTSS, x.CVTSI2SD, x.CVTSI2SS, x.CVTSS2SD, x.CVTSD2SS, x.CVTSD2SI, x.CVTTSD2SI, x.CVTSS2SI, x.CVTTSS2SI:
		return c.scalarFloat(op)
	case x.EMMS:
		c.r.fpuTW = 0xffff
		return true
	case x.LDMXCSR:
		v := c.read(a, 4)
		if c.event == running {
			if v>>16 != 0 {
				c.event, c.addr = gpf, c.r.rip
			} else {
				c.r.mxcsr = uint32(v)
			}
		}
		return true
	case x.STMXCSR:
		c.write(a, 4, uint64(c.r.mxcsr))
		return true
	case x.MOVAPS, x.MOVAPD, x.MOVDQA:
		for _, arg := range []x.Arg{a, b} {
			if m, ok := arg.(x.Mem); ok && c.address(m, true)&15 != 0 {
				c.event, c.addr = gpf, c.r.rip
				return true
			}
		}
		fallthrough
	case x.MOVUPS, x.MOVUPD, x.MOVDQU, x.MOVNTDQ, x.MOVNTPS, x.MOVNTPD:
		v, ok := c.getVector(b, 16)
		return (ok && c.putVector(a, v, 16)) || c.event != running
	case x.MOVD, x.MOVQ, x.MOVSS, x.MOVSD_XMM:
		n := 8
		if op == x.MOVD || op == x.MOVSS {
			n = 4
		}
		v, ok := c.getVector(b, n)
		if !ok {
			return c.event != running
		}
		if r, ok := a.(x.Reg); ok && r >= x.X0 && r <= x.X15 {
			_, mem := b.(x.Mem)
			if op == x.MOVD || op == x.MOVQ || mem {
				return c.putVector(a, v, 16)
			}
		}
		return c.putVector(a, v, n)
	case x.MOVLPS, x.MOVLPD, x.MOVHPS, x.MOVHPD, x.MOVHLPS, x.MOVLHPS:
		o := 0
		if op == x.MOVHPD || op == x.MOVHPS || op == x.MOVLHPS {
			o = 8
		}
		if m, ok := a.(x.Mem); ok {
			v, ok := c.getVector(b, 16)
			if !ok {
				return false
			}
			c.transfer(c.address(m, true), v[o:o+8], true)
			return true
		}
		d, ok := c.getVector(a, 16)
		if !ok {
			return false
		}
		s, size := 0, 8
		if op == x.MOVHLPS {
			s, size = 8, 16
		}
		v, ok := c.getVector(b, size)
		if !ok {
			return c.event != running
		}
		copy(d[o:o+8], v[s:s+8])
		return c.putVector(a, d, 16)
	case x.ADDPD, x.ADDPS, x.SUBPD, x.SUBPS, x.MULPD, x.MULPS, x.DIVPD, x.DIVPS, x.MINPD, x.MINPS, x.MAXPD, x.MAXPS, x.SQRTPD, x.SQRTPS:
		d, ok := c.getVector(a, 16)
		if !ok {
			return false
		}
		v, ok := c.getVector(b, 16)
		if !ok {
			return c.event != running
		}
		n := 8
		switch op {
		case x.ADDPS, x.SUBPS, x.MULPS, x.DIVPS, x.MINPS, x.MAXPS, x.SQRTPS:
			n = 4
		}
		for j := 0; j < 16; j += n {
			l, r := floating(d[j:], n), floating(v[j:], n)
			var z float64
			switch op {
			case x.ADDPD, x.ADDPS:
				z = l + r
			case x.SUBPD, x.SUBPS:
				z = l - r
			case x.MULPD, x.MULPS:
				z = l * r
			case x.DIVPD, x.DIVPS:
				z = l / r
			case x.SQRTPD, x.SQRTPS:
				z = math.Sqrt(r)
			case x.MINPD, x.MINPS:
				z = r
				if l < r {
					z = l
				}
			case x.MAXPD, x.MAXPS:
				z = r
				if l > r {
					z = l
				}
			}
			setFloat(d[j:], n, z)
		}
		return c.putVector(a, d, 16)
	case x.CVTDQ2PS, x.CVTDQ2PD, x.CVTPS2DQ, x.CVTTPS2DQ, x.CVTPD2DQ, x.CVTTPD2DQ, x.CVTPS2PD, x.CVTPD2PS:
		n, count := 4, 4
		switch op {
		case x.CVTDQ2PD, x.CVTPS2PD:
			count = 2
		case x.CVTPD2DQ, x.CVTTPD2DQ, x.CVTPD2PS:
			n, count = 8, 2
		}
		v, ok := c.getVector(b, n*count)
		if !ok {
			return c.event != running
		}
		var out vector
		for j := range count {
			switch op {
			case x.CVTDQ2PD:
				setFloat(out[j*8:], 8, float64(int32(lane(v[j*4:], 4))))
			case x.CVTDQ2PS:
				setFloat(out[j*4:], 4, float64(int32(lane(v[j*4:], 4))))
			case x.CVTPD2PS:
				setFloat(out[j*4:], 4, floating(v[j*8:], 8))
			case x.CVTPS2PD:
				setFloat(out[j*8:], 8, floating(v[j*4:], 4))
			default:
				f := floating(v[j*n:], n)
				if op == x.CVTTPS2DQ || op == x.CVTTPD2DQ {
					f = math.Trunc(f)
				} else {
					f = c.round(f)
				}
				if math.IsNaN(f) || f < -2147483648 || f >= 2147483648 {
					f = -2147483648
					c.r.mxcsr |= 1
				}
				setLane(out[j*4:], 4, uint64(int32(f)))
			}
		}
		return c.putVector(a, out, 16)
	case x.PINSRW:
		d, ok := c.getVector(a, 16)
		if !ok {
			return false
		}
		index := int(c.read(c.inst.Args[2], 1)) & 7
		if r, ok := a.(x.Reg); ok && r >= x.M0 && r <= x.M7 {
			index &= 3
		}
		le.PutUint16(d[2*index:], uint16(c.read(b, 2)))
		return c.putVector(a, d, 16)
	case x.PEXTRW:
		if c.inst.Opcode>>16 == 0x0f3a && c.isa&isaSSE41 == 0 {
			return false
		}
		v, ok := c.getVector(b, 16)
		if !ok {
			return c.event != running
		}
		index := int(c.read(c.inst.Args[2], 1)) & 7
		if r, ok := b.(x.Reg); ok && r >= x.M0 && r <= x.M7 {
			index &= 3
		}
		c.write(a, c.width(a), uint64(le.Uint16(v[2*index:])))
		return true
	case x.PMOVMSKB, x.MOVMSKPD, x.MOVMSKPS:
		v, ok := c.getVector(b, 16)
		if !ok {
			return c.event != running
		}
		n := 1
		if op == x.MOVMSKPD {
			n = 8
		} else if op == x.MOVMSKPS {
			n = 4
		}
		var z uint64
		for j := 0; j < 16/n; j++ {
			z |= uint64(v[j*n+n-1]>>7) << j
		}
		return c.write(a, 4, z)
	case x.SHUFPD, x.SHUFPS:
		d, ok := c.getVector(a, 16)
		if !ok {
			return false
		}
		v, ok := c.getVector(b, 16)
		if !ok {
			return c.event != running
		}
		var out vector
		imm := int(c.read(c.inst.Args[2], 1))
		if op == x.SHUFPD {
			copy(out[:8], d[(imm&1)*8:])
			copy(out[8:], v[((imm>>1)&1)*8:])
		} else {
			for j := range 4 {
				source := d
				if j >= 2 {
					source = v
				}
				copy(out[4*j:4*j+4], source[4*((imm>>(2*j))&3):])
			}
		}
		return c.putVector(a, out, 16)
	case x.PSHUFD, x.PSHUFLW, x.PSHUFHW:
		v, ok := c.getVector(b, 16)
		if !ok {
			return c.event != running
		}
		result := v
		n, off := 4, 0
		if op != x.PSHUFD {
			n = 2
		}
		if op == x.PSHUFHW {
			off = 8
		}
		imm := c.read(c.inst.Args[2], 1)
		for j := range 4 {
			src := off + n*int((imm>>(2*j))&3)
			copy(result[off+j*n:off+(j+1)*n], v[src:src+n])
		}
		return c.putVector(a, result, 16)
	case x.PSLLW, x.PSLLD, x.PSLLQ, x.PSRLW, x.PSRLD, x.PSRLQ, x.PSRAW, x.PSRAD:
		d, ok := c.getVector(a, 16)
		if !ok {
			return false
		}
		var count uint64
		if imm, ok := b.(x.Imm); ok {
			count = uint64(imm)
		} else {
			v, ok := c.getVector(b, 16)
			if !ok {
				return c.event != running
			}
			count = le.Uint64(v[:])
		}
		n := 2
		switch op {
		case x.PSLLD, x.PSRLD, x.PSRAD:
			n = 4
		case x.PSLLQ, x.PSRLQ:
			n = 8
		}
		for j := 0; j < 16; j += n {
			v := lane(d[j:], n)
			switch op {
			case x.PSLLW, x.PSLLD, x.PSLLQ:
				v <<= count
			case x.PSRLW, x.PSRLD, x.PSRLQ:
				v >>= count
			default:
				v = uint64(signed(v, n) >> count)
			}
			setLane(d[j:], n, v)
		}
		return c.putVector(a, d, 16)
	case x.PSLLDQ, x.PSRLDQ:
		d, ok := c.getVector(a, 16)
		if !ok {
			return false
		}
		k := min(16, int(c.read(b, 1)))
		var v vector
		if op == x.PSLLDQ {
			copy(v[k:], d[:16-k])
		} else {
			copy(v[:16-k], d[k:])
		}
		return c.putVector(a, v, 16)
	case x.PXOR, x.XORPD, x.XORPS, x.PAND, x.ANDPD, x.ANDPS, x.POR, x.ORPD, x.ORPS, x.PANDN, x.ANDNPD, x.ANDNPS:
		d, ok := c.getVector(a, 16)
		if !ok {
			return false
		}
		v, ok := c.getVector(b, 16)
		if !ok {
			return c.event != running
		}
		for j := range d {
			switch op {
			case x.PXOR, x.XORPD, x.XORPS:
				d[j] ^= v[j]
			case x.PAND, x.ANDPD, x.ANDPS:
				d[j] &= v[j]
			case x.POR, x.ORPD, x.ORPS:
				d[j] |= v[j]
			default:
				d[j] = ^d[j] & v[j]
			}
		}
		return c.putVector(a, d, 16)
	case x.PUNPCKLBW, x.PUNPCKHBW, x.PUNPCKLWD, x.PUNPCKHWD, x.PUNPCKLDQ, x.PUNPCKHDQ, x.PUNPCKLQDQ, x.PUNPCKHQDQ, x.UNPCKLPD, x.UNPCKHPD, x.UNPCKLPS, x.UNPCKHPS:
		d, ok := c.getVector(a, 16)
		if !ok {
			return false
		}
		v, ok := c.getVector(b, 16)
		if !ok {
			return c.event != running
		}
		n, off := 1, 0
		switch op {
		case x.PUNPCKLWD, x.PUNPCKHWD:
			n = 2
		case x.PUNPCKLDQ, x.PUNPCKHDQ, x.UNPCKLPS, x.UNPCKHPS:
			n = 4
		case x.PUNPCKLQDQ, x.PUNPCKHQDQ, x.UNPCKLPD, x.UNPCKHPD:
			n = 8
		}
		switch op {
		case x.PUNPCKHBW, x.PUNPCKHWD, x.PUNPCKHDQ, x.PUNPCKHQDQ, x.UNPCKHPD, x.UNPCKHPS:
			off = 8
		}
		var out vector
		for j := 0; j < 8; j += n {
			copy(out[2*j:2*j+n], d[off+j:])
			copy(out[2*j+n:2*j+2*n], v[off+j:])
		}
		return c.putVector(a, out, 16)
	case x.PADDB, x.PADDW, x.PADDD, x.PADDQ, x.PSUBB, x.PSUBW, x.PSUBD, x.PSUBQ, x.PCMPEQB, x.PCMPEQW, x.PCMPEQD, x.PCMPGTB, x.PCMPGTW, x.PCMPGTD, x.PMINUB, x.PMAXUB, x.PMINSW, x.PMAXSW, x.PMULLW:
		d, ok := c.getVector(a, 16)
		if !ok {
			return false
		}
		v, ok := c.getVector(b, 16)
		if !ok {
			return c.event != running
		}
		n := 1
		switch op {
		case x.PADDW, x.PSUBW, x.PCMPEQW, x.PCMPGTW, x.PMINSW, x.PMAXSW, x.PMULLW:
			n = 2
		case x.PADDD, x.PSUBD, x.PCMPEQD, x.PCMPGTD:
			n = 4
		case x.PADDQ, x.PSUBQ:
			n = 8
		}
		for j := 0; j < 16; j += n {
			l, r := lane(d[j:], n), lane(v[j:], n)
			var z uint64
			switch op {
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
			setLane(d[j:], n, z)
		}
		return c.putVector(a, d, 16)
	case x.CMPSS, x.CMPSD_XMM, x.CMPPS, x.CMPPD:
		n, total := 4, 16
		if op == x.CMPPD || op == x.CMPSD_XMM {
			n = 8
		}
		if op == x.CMPSS || op == x.CMPSD_XMM {
			total = n
		}
		d, ok := c.getVector(a, total)
		if !ok {
			return false
		}
		v, ok := c.getVector(b, total)
		if !ok {
			return c.event != running
		}
		predicate := c.read(c.inst.Args[2], 1) & 7
		for i := 0; i < total; i += n {
			l, r := floating(d[i:], n), floating(v[i:], n)
			condition := false
			switch predicate {
			case 0:
				condition = l == r
			case 1:
				condition = l < r
			case 2:
				condition = l <= r
			case 3:
				condition = math.IsNaN(l) || math.IsNaN(r)
			case 4:
				condition = l != r
			case 5:
				condition = !(l < r)
			case 6:
				condition = !(l <= r)
			case 7:
				condition = !math.IsNaN(l) && !math.IsNaN(r)
			}
			setLane(d[i:], n, flag(condition, mask(n)))
		}
		return c.putVector(a, d, total)
	case x.UCOMISD, x.COMISD, x.UCOMISS, x.COMISS:
		n := 8
		if op == x.UCOMISS || op == x.COMISS {
			n = 4
		}
		d, ok := c.getVector(a, n)
		if !ok {
			return false
		}
		v, ok := c.getVector(b, n)
		if !ok {
			return c.event != running
		}
		l, r := floating(d[:], n), floating(v[:], n)
		f := flag(l < r, cf) | flag(l == r, zf)
		if math.IsNaN(l) || math.IsNaN(r) {
			f = zf | pf | cf
		}
		c.r.flags = c.r.flags&^arithmeticFlags | f
		return true
	}
	return c.extension()
}

func floating(b []byte, n int) float64 {
	if n == 4 {
		return float64(math.Float32frombits(le.Uint32(b)))
	}
	return math.Float64frombits(le.Uint64(b))
}
