package x64

import "math/big"

// Exact results rounded as SSE rounds them, for the instructions whose
// result float64 arithmetic cannot round once: the fused multiply-adds of
// FMA, and the conversions to half precision of F16C. The rules are those
// of float.go: a result is tiny if, rounded with no bound on its exponent,
// it is less than the least normal number; masked, underflow is flagged
// only for a tiny result that is inexact, and a tiny result is a zero
// where MXCSR flushes; not masked, overflow and underflow are flagged with
// precision where the result rounded with no bound on its exponent is
// inexact.

// An fpFormat is a binary floating-point format: its bits, the bits of its
// significand with the one that is implied, and the exponents of its least
// and largest normal numbers.
type fpFormat struct {
	bits, prec, emin, emax int
}

var (
	halfFormat   = fpFormat{16, 11, -14, 15}
	singleFormat = fpFormat{32, 24, -126, 127}
	doubleFormat = fpFormat{64, 53, -1022, 1023}
)

func formatOf(n int) fpFormat {
	if n == 4 {
		return singleFormat
	}
	return doubleFormat
}

func (f fpFormat) sign() uint64     { return 1 << (f.bits - 1) }
func (f fpFormat) exponent() uint64 { return (1<<(f.bits-f.prec) - 1) << (f.prec - 1) }
func (f fpFormat) quiet() uint64    { return 1 << (f.prec - 2) }

// nan reports whether bits is a NaN of the format, and isZero, isInf and
// denormal the others.
func (f fpFormat) nan(bits uint64) bool { return bits&^f.sign() > f.exponent() }
func (f fpFormat) inf(bits uint64) bool { return bits&^f.sign() == f.exponent() }
func (f fpFormat) zero(bits uint64) bool {
	return bits&^f.sign() == 0
}
func (f fpFormat) denormal(bits uint64) bool {
	return bits&f.exponent() == 0 && bits&^f.sign() != 0
}

// indefinite is the NaN of an invalid operation.
func (f fpFormat) indefinite() uint64 { return f.sign() | f.exponent() | f.quiet() }

// value is the finite number that bits stand for, exactly.
func (f fpFormat) value(bits uint64) *big.Float {
	frac := bits & (f.quiet()<<1 - 1)
	e := int(bits&f.exponent()>>(f.prec-1)) - f.emax
	z := new(big.Float)
	if bits&f.exponent() == 0 {
		z.SetMantExp(new(big.Float).SetUint64(frac), f.emin-f.prec+1)
	} else {
		z.SetMantExp(new(big.Float).SetUint64(frac|f.quiet()<<1), e-f.prec+1)
	}
	if bits&f.sign() != 0 {
		z.Neg(z)
	}
	return z
}

// encode is the bits of z, which the format has exactly, normal or not.
func (f fpFormat) encode(z *big.Float) uint64 {
	var sign uint64
	if z.Signbit() {
		sign = f.sign()
	}
	if z.Sign() == 0 {
		return sign
	}
	a := new(big.Float).Abs(z)
	if exp := a.MantExp(nil) - 1; exp >= f.emin {
		m, _ := new(big.Float).SetMantExp(a, f.prec-1-exp).Uint64()
		return sign | uint64(exp+f.emax)<<(f.prec-1) | m&^(f.quiet()<<1)
	}
	m, _ := new(big.Float).SetMantExp(a, f.prec-1-f.emin).Uint64()
	return sign | m
}

// largest is the largest finite number of the format, with sign.
func (f fpFormat) largest(negative bool) uint64 {
	bits := f.exponent() - 1
	if negative {
		bits |= f.sign()
	}
	return bits
}

// bigModes are SSE's rounding controls as big.Float's modes.
var bigModes = [4]big.RoundingMode{big.ToNearestEven, big.ToNegativeInf, big.ToPositiveInf, big.ToZero}

// roundInteger rounds z to an integer as mode says.
func roundInteger(z *big.Float, mode uint32) *big.Float {
	t, acc := z.Int(nil) // toward zero
	if acc == big.Exact {
		return new(big.Float).SetInt(t)
	}
	away := false
	switch mode {
	case 0:
		frac := new(big.Float).Sub(z, new(big.Float).SetInt(t))
		switch frac.Abs(frac).Cmp(big.NewFloat(0.5)) {
		case 1:
			away = true
		case 0:
			away = t.Bit(0) == 1
		}
	case 1:
		away = z.Sign() < 0
	case 2:
		away = z.Sign() > 0
	}
	if away {
		t.Add(t, big.NewInt(int64(z.Sign())))
	}
	r := new(big.Float).SetInt(t)
	if r.Sign() == 0 && z.Signbit() {
		r.Neg(r)
	}
	return r
}

// roundExact is the exact, finite result z as a number of format f rounded
// as mode says, and the exceptions that it raises: masks are MXCSR's, and
// ftz says that a tiny result is flushed while underflow is masked.
func roundExact(z *big.Float, f fpFormat, mode uint32, masks uint32, ftz bool) (uint64, uint32) {
	if z.Sign() == 0 {
		return f.encode(z), 0
	}
	r := new(big.Float).SetMode(bigModes[mode]).SetPrec(uint(f.prec)).Set(z)
	lossy := r.Cmp(z) != 0
	coarse := uint32(0)
	if lossy {
		coarse = precisionFlag
	}
	negative := z.Signbit()
	switch exp := r.MantExp(nil) - 1; {
	case exp > f.emax:
		if masks&overflowFlag == 0 {
			return 0, overflowFlag | coarse
		}
		toLargest := mode == 3 || mode == 1 && !negative || mode == 2 && negative
		if toLargest {
			return f.largest(negative), overflowFlag | precisionFlag
		}
		return f.exponent() | signOf(f, negative), overflowFlag | precisionFlag
	case exp < f.emin:
		if masks&underflowFlag == 0 {
			return 0, underflowFlag | coarse
		}
		// The nearest multiple of the least denormal.
		q := f.emin - f.prec + 1
		d := roundInteger(new(big.Float).SetMantExp(z, -q), mode)
		d.SetMantExp(d, q)
		if ftz {
			return signOf(f, negative), underflowFlag | precisionFlag
		}
		if d.Cmp(z) != 0 {
			// A zero keeps the sign of z: roundInteger gives it.
			return f.encode(d), underflowFlag | precisionFlag
		}
		return f.encode(d), 0
	}
	return f.encode(r), coarse
}

func signOf(f fpFormat, negative bool) uint64 {
	if negative {
		return f.sign()
	}
	return 0
}
