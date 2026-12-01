package x64

import (
	"cmp"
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

// The bits of MXCSR besides the exceptions that change what SSE computes:
// denormal operands taken for zeros, the rounding control, and denormal
// results flushed to zero while underflow is masked.
const (
	mxcsrDAZ       = 1 << 6
	mxcsrUnderflow = 1 << 11
	mxcsrRounding  = 3 << 13
	mxcsrFTZ       = 1 << 15
)

// rounding is the rounding control of MXCSR: to nearest (0), down (1), up
// (2) or toward zero (3).
func (c *CPU) rounding() uint32 { return c.r.mxcsr >> 13 & 3 }

// input is the number of n bytes at b as SSE takes it: a denormal as a zero
// of its sign if MXCSR says so.
func (c *CPU) input(b []byte, n int) float64 {
	if c.r.mxcsr&mxcsrDAZ == 0 {
		return floating(b, n)
	}
	var t [8]byte
	copy(t[:n], b)
	denormalZero(t[:], n)
	return floating(t[:], n)
}

// denormalZero makes the number of n bytes at b a zero of its sign if it is
// a denormal.
func denormalZero(b []byte, n int) {
	u, exponent, sign := lane(b, n), uint64(0x7ff)<<52, uint64(1)<<63
	if n == 4 {
		exponent, sign = 0xff<<23, 1<<31
	}
	if u&exponent == 0 {
		setLane(b, n, u&sign)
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
		var out vector
		setFloat(out[:], n, fromInteger(signed(c.read(b, w), w), n, c.rounding()))
		return c.putVector(a, out, n)
	case x.CVTSS2SD, x.CVTSD2SS:
		src, ok := c.getVector(b, n)
		if !ok {
			return false
		}
		var out vector
		setFloat(out[:], 12-n, c.narrow(c.input(src[:], n), 12-n))
		return c.putVector(a, out, 12-n)
	case x.CVTSD2SI, x.CVTTSD2SI, x.CVTSS2SI, x.CVTTSS2SI:
		src, ok := c.getVector(b, n)
		if !ok {
			return false
		}
		v := c.input(src[:], n)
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
		return false
	}
	dst, ok := c.getVector(a, n)
	if !ok {
		return false
	}
	if !c.arithmetic(op, dst[:], src[:], n) {
		return false
	}
	return c.putVector(a, dst, n)
}

// arithmetic computes one number of n bytes from the ones at d and s, as an
// instruction of SSE does, and leaves it at d.
func (c *CPU) arithmetic(op x.Op, d, s []byte, n int) bool {
	if c.r.mxcsr&mxcsrDAZ != 0 {
		// Denormal operands are zeros of their sign, also the one that
		// MIN or MAX gives back.
		var t [8]byte
		copy(t[:n], s)
		s = t[:n]
		denormalZero(d, n)
		denormalZero(s, n)
	}
	l, r := floating(d, n), floating(s, n)
	var v float64
	both := true
	switch op {
	case x.ADDSD, x.ADDSS, x.ADDPD, x.ADDPS:
		v = l + r
	case x.SUBSD, x.SUBSS, x.SUBPD, x.SUBPS:
		v = l - r
	case x.MULSD, x.MULSS, x.MULPD, x.MULPS:
		v = l * r
	case x.DIVSD, x.DIVSS, x.DIVPD, x.DIVPS:
		v = l / r
	case x.SQRTSD, x.SQRTSS, x.SQRTPD, x.SQRTPS:
		v, both = math.Sqrt(r), false
	case x.MINSD, x.MINSS, x.MINPD, x.MINPS:
		// The second operand as it is, unless the first is less: also
		// if one of them is a NaN, or both are zero.
		if !(l < r) {
			copy(d[:n], s[:n])
		}
		return true
	case x.MAXSD, x.MAXSS, x.MAXPD, x.MAXPS:
		if !(l > r) {
			copy(d[:n], s[:n])
		}
		return true
	default:
		return false
	}
	if c.r.mxcsr&(mxcsrRounding|mxcsrFTZ) != 0 {
		v = c.float(op, l, r, v, n)
	}
	// Which NaN is the result is the processor's rule, not IEEE 754's, and
	// the host's differs: the first operand that is one, made quiet, or
	// the negative one that stands for an invalid operation.
	quiet, invalid := uint64(1)<<51, uint64(0xfff8000000000000)
	nan := func(u uint64) bool { return u<<1 > 0xffe0000000000000 }
	if n == 4 {
		quiet, invalid = 1<<22, 0xffc00000
		nan = func(u uint64) bool { return uint32(u)<<1 > 0xff000000 }
	}
	switch lb, rb := lane(d, n), lane(s, n); {
	case both && nan(lb):
		setLane(d, n, lb|quiet)
	case nan(rb):
		setLane(d, n, rb|quiet)
	case math.IsNaN(v):
		setLane(d, n, invalid)
	default:
		setFloat(d, n, v)
	}
	return true
}

// float is the result of op on l and r as a number of n bytes, v being the
// nearest float64 to it: rounded as MXCSR says, and a zero of its sign
// where it is a denormal and MXCSR says to flush those, as it does only
// while underflow is masked.
func (c *CPU) float(op x.Op, l, r, v float64, n int) float64 {
	mode := c.rounding()
	w := rounded(op, l, r, v, n, mode)
	if c.r.mxcsr&(mxcsrFTZ|mxcsrUnderflow) == mxcsrFTZ|mxcsrUnderflow && tiny(op, l, r, w, n, mode) {
		c.r.mxcsr |= 1<<4 | 1<<5 // underflow and precision
		return math.Copysign(0, w)
	}
	return w
}

// narrow is v as a number of n bytes: a float64 as it is, a float32 rounded
// and flushed to zero as MXCSR says.
func (c *CPU) narrow(v float64, n int) float64 {
	if n == 8 || c.r.mxcsr&(mxcsrRounding|mxcsrFTZ) == 0 {
		return v
	}
	return c.float(x.CVTSD2SS, v, v, v, 4)
}

// fromInteger is i as a number of n bytes rounded as mode says: once, as by
// way of a float64 a float32 could be rounded twice.
func fromInteger(i int64, n int, mode uint32) float64 {
	v := float64(i)
	if n == 4 {
		v = float64(float32(i))
	}
	if mode == 0 {
		return v
	}
	// v may be 2^63, more than any i.
	err := -1
	if v < 0x1p63 {
		err = cmp.Compare(i, int64(v))
	}
	return directed(v, err, n, mode)
}

// rounded is v, the nearest float64 to the result of op on l and r, as a
// number of n bytes rounded as mode says. Go rounds to nearest, also from a
// float64 to a float32, which for a sum, product, quotient or root of
// float32s is as if rounded once, since 53 ≥ 2·24+2. The other modes take
// that result and the sign of its error.
func rounded(op x.Op, l, r, v float64, n int, mode uint32) float64 {
	if v != v {
		return v
	}
	if v == 0 && mode == 1 {
		switch op {
		case x.SUBSD, x.SUBSS, x.SUBPD, x.SUBPS:
			r = -r
			fallthrough
		case x.ADDSD, x.ADDSS, x.ADDPD, x.ADDPS:
			// A sum is zero only if it is exact, and rounding down
			// makes it -0 unless both numbers are +0.
			if math.Signbit(l) || math.Signbit(r) {
				return math.Copysign(0, -1)
			}
		}
	}
	err := 0
	if mode != 0 {
		err = inexact(op, l, r, v)
	}
	return directed(v, err, n, mode)
}

// directed is v, the nearest float64 to an exact result, as a number of n
// bytes rounded as mode says; err is the sign of the exact result less v.
// Where the nearest number lies beyond the exact result, the next one
// toward it is the result.
func directed(v float64, err int, n int, mode uint32) float64 {
	if n == 4 {
		f := float32(v)
		if float64(f) != v {
			// The exact result is nearer v than f is: on v's side of f.
			err = cmp.Compare(v, float64(f))
		}
		if beyond(float64(f), err, mode) {
			f = math.Nextafter32(f, float32(math.Inf(err)))
		}
		return float64(f)
	}
	if beyond(v, err, mode) {
		v = math.Nextafter(v, math.Inf(err))
	}
	return v
}

// beyond reports whether v lies beyond an exact result as mode rounds, err
// being the sign of the exact result less v: above it when rounding down,
// below it when rounding up, and further from zero when rounding toward
// zero.
func beyond(v float64, err int, mode uint32) bool {
	switch mode {
	case 1:
		return err < 0
	case 2:
		return err > 0
	case 3:
		return v > 0 && err < 0 || v < 0 && err > 0
	}
	return false
}

// inexact is the sign of the exact result of op on l and r less v, the
// nearest float64 to it. A float64 that becomes a float32 is exact.
//
// The error of a product, quotient or root has the sign of the residual
// that a fused multiply-add computes. That residual is a multiple of a unit
// no less than about 2^-107 of the number it is computed from, and so a
// float64 that is not zero, unless that number is near the denormals:
// there the numbers are scaled first.
func inexact(op x.Op, l, r, v float64) int {
	switch op {
	case x.ADDSD, x.ADDSS, x.ADDPD, x.ADDPS:
		return sumError(l, r, v)
	case x.SUBSD, x.SUBSS, x.SUBPD, x.SUBPS:
		return sumError(l, -r, v)
	case x.MULSD, x.MULSS, x.MULPD, x.MULPS:
		return productError(l, r, v)
	case x.DIVSD, x.DIVSS, x.DIVPD, x.DIVPS:
		return quotientError(l, r, v)
	case x.SQRTSD, x.SQRTSS, x.SQRTPD, x.SQRTPS:
		return rootError(r, v)
	}
	return 0
}

// sumError is the sign of l + r less v. With |l| ≥ |r|, the error is
// r - (v - l) exactly, also among denormals (Fast2Sum).
func sumError(l, r, v float64) int {
	if math.IsInf(v, 0) {
		if math.IsInf(l, 0) || math.IsInf(r, 0) {
			return 0
		}
		return cmp.Compare(0, v) // overflow
	}
	if math.Abs(l) < math.Abs(r) {
		l, r = r, l
	}
	return cmp.Compare(r-(v-l), 0)
}

// productError is the sign of l·r less v.
func productError(l, r, v float64) int {
	switch {
	case math.IsInf(v, 0):
		if math.IsInf(l, 0) || math.IsInf(r, 0) {
			return 0
		}
		return cmp.Compare(0, v)
	case v == 0:
		if l == 0 || r == 0 {
			return 0
		}
		return underflow(v)
	case math.Abs(v) < 0x1p-900:
		if math.Abs(l) < math.Abs(r) {
			l, r = r, l
		}
		r, v = r*0x1p600, v*0x1p600
	}
	return cmp.Compare(math.FMA(l, r, -v), 0)
}

// quotientError is the sign of l/r less v, which is that of (l - v·r)·r.
func quotientError(l, r, v float64) int {
	switch {
	case math.IsInf(v, 0):
		if math.IsInf(l, 0) || r == 0 {
			return 0
		}
		return cmp.Compare(0, v)
	case v == 0:
		if l == 0 || math.IsInf(r, 0) {
			return 0
		}
		return underflow(v)
	case math.Abs(l) < 0x1p-900:
		l, v = l*0x1p600, v*0x1p600
	}
	if r < 0 {
		return cmp.Compare(0, math.FMA(-v, r, l))
	}
	return cmp.Compare(math.FMA(-v, r, l), 0)
}

// rootError is the sign of √r less v, which is that of r - v².
func rootError(r, v float64) int {
	if v == 0 || math.IsInf(v, 0) {
		return 0
	}
	if r < 0x1p-900 {
		r, v = r*0x1p600, v*0x1p300
	}
	return cmp.Compare(math.FMA(-v, v, r), 0)
}

// underflow is the sign of a result too small for a float64 less v, the
// zero of its sign that it rounds to.
func underflow(v float64) int {
	if math.Signbit(v) {
		return -1
	}
	return 1
}

// tiny reports whether w, the result of op on l and r as a number of n bytes
// rounded as mode says, is a denormal as x86-64 sees it: rounded as if its
// exponent had no bound, it is not zero and less than the least normal
// number. A result that rounds up to that number may be.
func tiny(op x.Op, l, r, w float64, n int, mode uint32) bool {
	least := 0x1p-1022
	if n == 4 {
		least = 0x1p-126
	}
	switch a := math.Abs(w); {
	case a < least:
		return a != 0
	case a != least:
		return false
	}
	// Scaled, the result is far from the denormals. Sums near the least
	// normal number are exact, and roots are never near it.
	const scale = 0x1p128
	var v float64
	switch op {
	case x.MULSD, x.MULSS, x.MULPD, x.MULPS:
		if math.Abs(l) > math.Abs(r) {
			l, r = r, l
		}
		l *= scale
		v = l * r
	case x.DIVSD, x.DIVSS, x.DIVPD, x.DIVPS:
		l *= scale
		v = l / r
	case x.CVTSD2SS:
		l *= scale
		v = l
	default:
		return false
	}
	return math.Abs(rounded(op, l, r, v, n, mode)) < least*scale
}

func (c *CPU) round(v float64) float64 {
	return roundMode(v, c.rounding())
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
