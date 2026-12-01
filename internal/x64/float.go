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

// The exception flags of MXCSR, each with its mask seven bits above it.
// An invalid operation, a denormal operand and a division by zero are found
// before an operation computes; overflow, underflow and precision after.
const (
	invalidFlag   = 1 << 0
	denormalFlag  = 1 << 1
	divideFlag    = 1 << 2
	overflowFlag  = 1 << 3
	underflowFlag = 1 << 4
	precisionFlag = 1 << 5
	earlyFlags    = invalidFlag | denormalFlag | divideFlag
)

// rounding is the rounding control of MXCSR: to nearest (0), down (1), up
// (2) or toward zero (3).
func (c *CPU) rounding() uint32 { return c.r.mxcsr >> 13 & 3 }

// raise flags in MXCSR the exceptions in status, which the operations of
// one instruction found, and reports whether one of them is not masked: the
// processor then raises #XM, and the instruction writes nothing else. One
// that is found before the operations compute stops them all, and then only
// such ones are flagged, from every operation.
func (c *CPU) raise(status uint32) bool {
	unmasked := status &^ (c.r.mxcsr >> 7)
	if unmasked == 0 {
		c.r.mxcsr |= status
		return false
	}
	if unmasked&earlyFlags != 0 {
		status &= earlyFlags
	}
	c.r.mxcsr |= status
	// Linux tells the handler of the signal which exception it was from
	// all the flags that are not masked, also from before: the first of
	// these.
	pending := c.r.mxcsr &^ (c.r.mxcsr >> 7)
	code := uint64(6) // FPE_FLTRES
	switch {
	case pending&invalidFlag != 0:
		code = 7 // FPE_FLTINV
	case pending&divideFlag != 0:
		code = 3 // FPE_FLTDIV
	case pending&overflowFlag != 0:
		code = 4 // FPE_FLTOVF
	case pending&(denormalFlag|underflowFlag) != 0:
		code = 5 // FPE_FLTUND
	}
	c.event, c.addr, c.detail = fpe, c.r.rip, 19<<32|code
	return true
}

// layout is the bits of a number of n bytes: its sign, its exponent, which
// are infinity's bits too, the one that makes a NaN quiet, and the least
// normal number's. Without its sign, a NaN is more than infinity, and a
// denormal is less than the least normal number and not zero.
func layout(n int) (sign, exponent, quiet, normal uint64) {
	if n == 4 {
		return 1 << 31, 0xff << 23, 1 << 22, 1 << 23
	}
	return 1 << 63, 0x7ff << 52, 1 << 51, 1 << 52
}

// comparison is the exceptions that comparing the numbers of n bytes at l
// and r raises: an invalid operation for a NaN that signals, or for any NaN
// if anyNaN, or else a denormal operand.
func (c *CPU) comparison(l, r []byte, n int, anyNaN bool) uint32 {
	sign, exponent, quiet, normal := layout(n)
	lb, rb := lane(l, n), lane(r, n)
	la, ra := lb&^sign, rb&^sign
	if la > exponent || ra > exponent {
		if anyNaN || la > exponent && lb&quiet == 0 || ra > exponent && rb&quiet == 0 {
			return invalidFlag
		}
		return 0
	}
	if c.r.mxcsr&mxcsrDAZ == 0 && (la != 0 && la < normal || ra != 0 && ra < normal) {
		return denormalFlag
	}
	return 0
}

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
		i := c.read(b, w)
		if c.event != running {
			return true
		}
		v, status := fromInteger(signed(i, w), n, c.rounding())
		if c.raise(status) {
			return true
		}
		var out vector
		setFloat(out[:], n, v)
		return c.putVector(a, out, n)
	case x.CVTSS2SD, x.CVTSD2SS:
		src, ok := c.getVector(b, n)
		if !ok {
			return false
		}
		var out vector
		var status uint32
		if op == x.CVTSS2SD {
			status = c.widened(out[:], src[:])
		} else {
			status = c.narrow(out[:], src[:])
		}
		if c.raise(status) {
			return true
		}
		return c.putVector(a, out, 12-n)
	case x.CVTSD2SI, x.CVTTSD2SI, x.CVTSS2SI, x.CVTTSS2SI:
		src, ok := c.getVector(b, n)
		if !ok {
			return false
		}
		w := c.width(a)
		v, status := c.integer(src[:], n, w, op == x.CVTTSD2SI || op == x.CVTTSS2SI)
		if c.raise(status) {
			return true
		}
		return c.write(a, w, v)
	}
	src, ok := c.getVector(b, n)
	if !ok {
		return false
	}
	dst, ok := c.getVector(a, n)
	if !ok {
		return false
	}
	if c.raise(c.arithmetic(op, dst[:], src[:], n)) {
		return true
	}
	return c.putVector(a, dst, n)
}

// arithmetic computes one number of n bytes from the ones at d and s, as an
// instruction of SSE does, leaves it at d, and returns the exceptions that
// it found. A NaN operand, an invalid operation and a division by zero
// leave no room for others; a denormal operand does.
func (c *CPU) arithmetic(op x.Op, d, s []byte, n int) uint32 {
	if c.r.mxcsr&mxcsrDAZ != 0 {
		// Denormal operands are zeros of their sign, also the one that
		// MIN or MAX gives back, and no exception.
		var t [8]byte
		copy(t[:n], s)
		s = t[:n]
		denormalZero(d, n)
		denormalZero(s, n)
	}
	l, r := floating(d, n), floating(s, n)
	least := 0x1p-1022
	if n == 4 {
		least = 0x1p-126
	}
	var v float64
	switch op {
	case x.ADDSD, x.ADDSS, x.ADDPD, x.ADDPS:
		v = l + r
	case x.SUBSD, x.SUBSS, x.SUBPD, x.SUBPS:
		v = l - r
	case x.MULSD, x.MULSS, x.MULPD, x.MULPS:
		v = l * r
	case x.DIVSD, x.DIVSS, x.DIVPD, x.DIVPS:
		v = l / r
		if r == 0 && v == v && !math.IsInf(l, 0) {
			setFloat(d, n, v)
			return divideFlag
		}
	case x.SQRTSD, x.SQRTSS, x.SQRTPD, x.SQRTPS:
		v, l = math.Sqrt(r), 0 // a root has one operand
	default: // MIN or MAX
		if l != l || r != r {
			return nan(op, d, s, n)
		}
		status := uint32(0)
		if l != 0 && math.Abs(l) < least || r != 0 && math.Abs(r) < least {
			status = denormalFlag
		}
		// The second operand as it is, unless the first is less (more):
		// also if both are zero.
		first := l < r
		switch op {
		case x.MAXSD, x.MAXSS, x.MAXPD, x.MAXPS:
			first = l > r
		}
		if !first {
			copy(d[:n], s[:n])
		}
		return status
	}
	if v != v {
		return nan(op, d, s, n)
	}
	status := uint32(0)
	if l != 0 && math.Abs(l) < least || r != 0 && math.Abs(r) < least {
		status = denormalFlag
	}
	w, post := c.float(op, l, r, v, n)
	setFloat(d, n, w)
	return status | post
}

// nan leaves at d the NaN that op gives from the numbers of n bytes at d
// and s, a NaN one of them or an invalid operation op on them, and returns
// the exceptions that it raises. Which NaN is the result is the processor's
// rule, not IEEE 754's, and the host's differs: the first operand that is
// one, made quiet, or else the negative one that stands for an invalid
// operation; MIN and MAX give the second operand as it is. To them any NaN
// is an invalid operand, to the others one that signals.
func nan(op x.Op, d, s []byte, n int) uint32 {
	sign, exponent, quiet, _ := layout(n)
	lb, rb := lane(d, n), lane(s, n)
	left, right := lb&^sign > exponent, rb&^sign > exponent
	minmax := false
	switch op {
	case x.SQRTSD, x.SQRTSS, x.SQRTPD, x.SQRTPS:
		left = false
	case x.MINSD, x.MINSS, x.MINPD, x.MINPS, x.MAXSD, x.MAXSS, x.MAXPD, x.MAXPS:
		minmax = true
	}
	switch {
	case minmax:
		copy(d[:n], s[:n])
		return invalidFlag
	case left:
		setLane(d, n, lb|quiet)
	case right:
		setLane(d, n, rb|quiet)
	default:
		setLane(d, n, sign|exponent|quiet)
		return invalidFlag
	}
	if left && lb&quiet == 0 || right && rb&quiet == 0 {
		return invalidFlag
	}
	return 0
}

// float is the result of op on l and r as a number of n bytes, v being the
// nearest float64 to it, and the exceptions that it raises once computed:
// overflow, underflow and precision. It is rounded as MXCSR says, and a
// zero of its sign where it is a denormal and MXCSR says to flush those, as
// it does only while underflow is masked.
//
// A result is a denormal, and underflows, as x86-64 sees it if it is not
// zero and, rounded as if its exponent had no bound, less than the least
// normal number. Masked, underflow is flagged only where the result is
// also inexact, or flushed, and overflow always with precision. Not
// masked, either is flagged with precision only where the result rounded
// as if its exponent had no bound is inexact.
func (c *CPU) float(op x.Op, l, r, v float64, n int) (float64, uint32) {
	mx := c.r.mxcsr
	least, most := 0x1p-1022, math.MaxFloat64
	if n == 4 {
		least, most = 0x1p-126, math.MaxFloat32
	}
	if mx&(mxcsrRounding|mxcsrFTZ) == 0 {
		// Rounded to nearest, as Go rounds, a normal number raises no
		// exception but precision, which there is no need to look for
		// once it is flagged and masked. A float64 that is a product,
		// quotient or root of float32s is exact if the float32 is.
		w := v
		if n == 4 {
			w = float64(float32(v))
		}
		switch a := math.Abs(w); {
		case a > least && a <= most:
			const flagged = precisionFlag<<7 | precisionFlag
			if mx&flagged == flagged {
				return w, 0
			}
			if w != v {
				return w, precisionFlag
			}
			if n == 8 || op == x.ADDSS || op == x.ADDPS || op == x.SUBSS || op == x.SUBPS {
				if inexact(op, l, r, v) != 0 {
					return w, precisionFlag
				}
			}
			return w, 0
		case v == 0 && inexact(op, l, r, v) == 0:
			return w, 0
		}
	}
	mode := mx >> 13 & 3
	err := inexact(op, l, r, v)
	w := rounded(op, l, r, v, err, n, mode)
	lossy := err != 0 || n == 4 && float64(float32(v)) != v
	switch a := math.Abs(w); {
	case lossy && (a > most || a == most && mode != 0 && huge(op, l, r, v, err, n)):
		if mx&(overflowFlag<<7) == 0 {
			return w, overflowFlag | coarse(op, l, r, n)
		}
		return w, overflowFlag | precisionFlag
	case a < least && (a != 0 || lossy) || a == least && lossy && tiny(op, l, r, n, mode):
		switch {
		case mx&mxcsrUnderflow == 0:
			return w, underflowFlag | coarse(op, l, r, n)
		case mx&mxcsrFTZ != 0:
			return math.Copysign(0, w), underflowFlag | precisionFlag
		case lossy:
			return w, underflowFlag | precisionFlag
		}
	case lossy:
		return w, precisionFlag
	}
	return w, 0
}

// narrow leaves the float64 at s as a float32 at d, as CVTSD2SS makes it,
// and returns the exceptions that it raises. A NaN keeps its sign and the
// high bits of its payload, made quiet.
func (c *CPU) narrow(d, s []byte) uint32 {
	u := lane(s, 8)
	status := uint32(0)
	switch a := u &^ (1 << 63); {
	case a > 0x7ff<<52:
		setLane(d, 4, u>>32&(1<<31)|0x7fc00000|u>>29&0x3fffff)
		if u&(1<<51) == 0 {
			return invalidFlag
		}
		return 0
	case a != 0 && a < 1<<52:
		if c.r.mxcsr&mxcsrDAZ != 0 {
			setLane(d, 4, u>>32&(1<<31))
			return 0
		}
		status = denormalFlag
	}
	v := math.Float64frombits(u)
	w, post := c.float(x.CVTSD2SS, v, v, v, 4)
	setFloat(d, 4, w)
	return status | post
}

// widened leaves the float32 at s as a float64 at d, as CVTSS2SD makes it,
// and returns the exceptions that it raises: it is exact.
func (c *CPU) widened(d, s []byte) uint32 {
	u := lane(s, 4)
	switch a := u &^ (1 << 31); {
	case a > 0xff<<23:
		setLane(d, 8, u>>31<<63|0x7ff8000000000000|(u&0x3fffff)<<29)
		if u&(1<<22) == 0 {
			return invalidFlag
		}
		return 0
	case a != 0 && a < 1<<23:
		if c.r.mxcsr&mxcsrDAZ != 0 {
			setLane(d, 8, u>>31<<63)
			return 0
		}
		setFloat(d, 8, float64(math.Float32frombits(uint32(u))))
		return denormalFlag
	}
	setFloat(d, 8, float64(math.Float32frombits(uint32(u))))
	return 0
}

// integer is the number of n bytes at b as an integer of w bytes, as
// CVTSD2SI and its kin make it, and the exceptions that it raises: rounded
// as MXCSR says or, if truncate, toward zero, and inexact if it was not
// one; or the least integer and an invalid operation for a NaN or a number
// out of range.
func (c *CPU) integer(b []byte, n, w int, truncate bool) (uint64, uint32) {
	v := c.input(b, n)
	i := math.Trunc(v)
	if !truncate {
		i = c.round(v)
	}
	limit := math.Ldexp(1, w*8-1)
	if math.IsNaN(i) || i < -limit || i >= limit {
		return uint64(1) << (w*8 - 1), invalidFlag
	}
	if i != v {
		return uint64(int64(i)), precisionFlag
	}
	return uint64(int64(i)), 0
}

// fromInteger is i as a number of n bytes rounded as mode says, and the
// exceptions that it raises: rounded once, as by way of a float64 a float32
// could be rounded twice.
func fromInteger(i int64, n int, mode uint32) (float64, uint32) {
	v := float64(i)
	if n == 4 {
		v = float64(float32(i))
	}
	// v may be 2^63, more than any i.
	err := -1
	if v < 0x1p63 {
		err = cmp.Compare(i, int64(v))
	}
	if err == 0 {
		return v, 0
	}
	return directed(v, err, n, mode), precisionFlag
}

// rounded is v, the nearest float64 to the result of op on l and r, as a
// number of n bytes rounded as mode says, err being the sign of the exact
// result less v. Go rounds to nearest, also from a float64 to a float32,
// which for a sum, product, quotient or root of float32s is as if rounded
// once, since 53 ≥ 2·24+2. The other modes take that result and the sign
// of its error.
func rounded(op x.Op, l, r, v float64, err int, n int, mode uint32) float64 {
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
	return directed(v, err, n, mode)
}

// coarse is precision if the result of op on l and r, rounded to as many
// bits as a number of n bytes has but with no bound on its exponent, is
// inexact: the processor flags it so with an overflow or an underflow that
// is not masked. Each operand is scaled to [0.5, 1) for it, and a sum to
// half, as one that overflows is of numbers too large to be denormals; one
// that underflows is exact.
func coarse(op x.Op, l, r float64, n int) uint32 {
	v, err := l, 0 // CVTSD2SS of l
	switch op {
	case x.ADDSD, x.ADDSS, x.ADDPD, x.ADDPS, x.SUBSD, x.SUBSS, x.SUBPD, x.SUBPS:
		if math.Abs(l)+math.Abs(r) < 1 {
			return 0
		}
		l, r = l/2, r/2
		switch op {
		case x.SUBSD, x.SUBSS, x.SUBPD, x.SUBPS:
			r = -r
		}
		v = l + r
		err = sumError(l, r, v)
	case x.MULSD, x.MULSS, x.MULPD, x.MULPS:
		l, _ = math.Frexp(l)
		r, _ = math.Frexp(r)
		v = l * r
		err = cmp.Compare(math.FMA(l, r, -v), 0)
	case x.DIVSD, x.DIVSS, x.DIVPD, x.DIVPS:
		l, _ = math.Frexp(l)
		r, _ = math.Frexp(r)
		v = l / r
		err = cmp.Compare(math.FMA(-v, r, l), 0)
	}
	if m, _ := math.Frexp(v); err != 0 || n == 4 && float64(float32(m)) != m {
		return precisionFlag
	}
	return 0
}

// huge reports whether the exact result of op on l and r is too large for
// a number of n bytes however it is rounded: 2^128 or 2^1024 or more in
// magnitude. v is the nearest float64 to it, and err the sign of it less v.
func huge(op x.Op, l, r, v float64, err int, n int) bool {
	bound := 0x1p128
	if n == 8 {
		if !math.IsInf(v, 0) {
			return false
		}
		// Half of the result is as exact as it, and its operands are
		// as exact as these: they are too large for a denormal.
		switch op {
		case x.ADDSD, x.ADDPD:
			l, r = l/2, r/2
			v = l + r
			err = sumError(l, r, v)
		case x.SUBSD, x.SUBPD:
			l, r = l/2, -r/2
			v = l + r
			err = sumError(l, r, v)
		case x.MULSD, x.MULPD:
			if math.Abs(l) < math.Abs(r) {
				l, r = r, l
			}
			l /= 2
			v = l * r
			err = productError(l, r, v)
		case x.DIVSD, x.DIVPD:
			l /= 2
			v = l / r
			err = quotientError(l, r, v)
		default:
			return true
		}
		bound = 0x1p1023
	}
	a := math.Abs(v)
	return a > bound || a == bound && (err == 0 || (err < 0) == math.Signbit(v))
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

// tiny reports whether the result of op on l and r, which is inexact and
// rounds to the least normal number of n bytes as mode says, is a denormal
// as x86-64 sees it: rounded as if its exponent had no bound, it is less
// than that number.
func tiny(op x.Op, l, r float64, n int, mode uint32) bool {
	least := 0x1p-1022
	if n == 4 {
		least = 0x1p-126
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
	return math.Abs(rounded(op, l, r, v, inexact(op, l, r, v), n, mode)) < least*scale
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
