package x64

import (
	"math"

	x "golang.org/x/arch/x86/x86asm"
)

// FXSAVE stores ST registers in stack order, while the compressed tag byte
// uses physical register numbers. All sixteen XMM registers are visible in long mode.
func (c *CPU) fxstate(op x.Op, m x.Mem) {
	va := c.address(m, true)
	if va&15 != 0 {
		c.event, c.addr = gpf, c.r.rip
		return
	}
	r := c.r
	var image [512]byte
	save := op == x.FXSAVE || op == x.FXSAVE64
	wide := op == x.FXSAVE64 || op == x.FXRSTOR64
	if save {
		le.PutUint16(image[:], r.fpuCW)
		le.PutUint16(image[2:], r.fpuSW)
		le.PutUint16(image[6:], r.fpuOp)
		le.PutUint32(image[24:], r.mxcsr)
		le.PutUint32(image[28:], 0xffff)
		if wide {
			le.PutUint64(image[8:], r.fpuIP)
			le.PutUint64(image[16:], r.fpuDP)
		} else {
			le.PutUint32(image[8:], uint32(r.fpuIP))
			le.PutUint32(image[16:], uint32(r.fpuDP))
		}
		for i := range 8 {
			if (r.fpuTW>>(2*i))&3 != 3 {
				image[4] |= 1 << i
			}
			physical := (int(r.fpuSW>>11) + i) & 7
			copy(image[32+16*i:], r.st[physical][:10])
		}
		for i := range 16 {
			copy(image[160+16*i:], r.ymm[i][:16])
		}
		c.transfer(va, image[:], true)
		return
	}
	if !c.transfer(va, image[:], false) {
		return
	}
	mxcsr := le.Uint32(image[24:])
	if mxcsr>>16 != 0 {
		c.event, c.addr = gpf, c.r.rip
		return
	}
	r.mxcsr = mxcsr
	r.fpuCW, r.fpuSW, r.fpuOp = le.Uint16(image[:]), le.Uint16(image[2:]), le.Uint16(image[6:])&0x7ff
	r.fpuIP, r.fpuDP = le.Uint64(image[8:]), le.Uint64(image[16:])
	if !wide {
		r.fpuIP = uint64(uint32(r.fpuIP))
		r.fpuDP = uint64(uint32(r.fpuDP))
	}
	r.fpuTW = 0xffff
	for i := range 8 {
		p := (int(r.fpuSW>>11) + i) & 7
		copy(r.st[p][:10], image[32+16*i:])
		if image[4]&(1<<p) == 0 {
			continue
		}
		sig, exp := le.Uint64(r.st[p][:]), le.Uint16(r.st[p][8:])&0x7fff
		tag := uint16(0)
		if exp == 0 && sig == 0 {
			tag = 1
		} else if exp == 0 || exp == 0x7fff || sig>>63 == 0 {
			tag = 2
		}
		r.fpuTW = r.fpuTW&^(3<<(2*p)) | tag<<(2*p)
	}
	for i := range 16 {
		copy(r.ymm[i][:16], image[160+16*i:])
	}
}

func setFloat(b []byte, n int, v float64) {
	if n == 4 {
		le.PutUint32(b, math.Float32bits(float32(v)))
	} else {
		le.PutUint64(b, math.Float64bits(v))
	}
}

func (c *CPU) scalarFloat(op x.Op) bool {
	a, b := c.inst.Args[0], c.inst.Args[1]
	n := 8
	switch op {
	case x.ADDSS, x.SUBSS, x.MULSS, x.DIVSS, x.MINSS, x.MAXSS, x.SQRTSS, x.CVTSI2SS, x.CVTSS2SD, x.CVTSS2SI, x.CVTTSS2SI:
		n = 4
	}
	switch op {
	case x.CVTSI2SD, x.CVTSI2SS:
		w := c.width(b)
		v := float64(signed(c.read(b, w), w))
		var out vector
		setFloat(out[:], n, v)
		return c.putVector(a, out, n)
	case x.CVTSS2SD, x.CVTSD2SS:
		src, ok := c.getVector(b, n)
		if !ok {
			return c.event != running
		}
		var out vector
		setFloat(out[:], 12-n, floating(src[:], n))
		return c.putVector(a, out, 12-n)
	case x.CVTSD2SI, x.CVTTSD2SI, x.CVTSS2SI, x.CVTTSS2SI:
		src, ok := c.getVector(b, n)
		if !ok {
			return c.event != running
		}
		v := floating(src[:], n)
		if op == x.CVTTSD2SI || op == x.CVTTSS2SI {
			v = math.Trunc(v)
		} else {
			v = c.round(v)
		}
		w := c.width(a)
		limit := math.Ldexp(1, w*8-1)
		var result int64
		if math.IsNaN(v) || v < -limit || v >= limit {
			result = -1 << (w*8 - 1)
			c.r.mxcsr |= 1
		} else {
			result = int64(v)
		}
		return c.write(a, w, uint64(result))
	}
	src, ok := c.getVector(b, n)
	if !ok {
		return c.event != running
	}
	dst, ok := c.getVector(a, n)
	if !ok {
		return false
	}
	l, r := floating(dst[:], n), floating(src[:], n)
	var v float64
	switch op {
	case x.ADDSD, x.ADDSS:
		v = l + r
	case x.SUBSD, x.SUBSS:
		v = l - r
	case x.MULSD, x.MULSS:
		v = l * r
	case x.DIVSD, x.DIVSS:
		v = l / r
	case x.SQRTSD, x.SQRTSS:
		v = math.Sqrt(r)
	case x.MINSD, x.MINSS:
		v = r
		if l < r {
			v = l
		}
	case x.MAXSD, x.MAXSS:
		v = r
		if l > r {
			v = l
		}
	default:
		return false
	}
	setFloat(dst[:], n, v)
	return c.putVector(a, dst, n)
}

func (c *CPU) round(v float64) float64 {
	return roundMode(v, (c.r.mxcsr>>13)&3)
}

func roundMode(v float64, mode uint32) float64 {
	switch mode {
	case 1:
		return math.Floor(v)
	case 2:
		return math.Ceil(v)
	case 3:
		return math.Trunc(v)
	default:
		return math.RoundToEven(v)
	}
}
