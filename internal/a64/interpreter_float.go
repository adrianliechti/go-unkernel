// SPDX-License-Identifier: GPL-2.0-or-later
// AArch64 semantics adapted from unkernel, Copyright (C) 2026 Pooya Parsa.
//go:build amd64 || arm64

package a64

import (
	"math"
	"math/big"
	"strings"
)

const (
	fpInvalid   = 1
	fpDivZero   = 2
	fpOverflow  = 4
	fpUnderflow = 8
	fpInexact   = 16
	fpDenormal  = 128
)

type fpFormat struct {
	frac      uint32
	bias      int
	sign, inf uint64
}

func format(size int) fpFormat {
	switch size {
	case 2:
		return fpFormat{10, 15, 1 << 15, 0x7c00}
	case 4:
		return fpFormat{23, 127, 1 << 31, 0x7f800000}
	default:
		return fpFormat{52, 1023, 1 << 63, 0x7ff0000000000000}
	}
}
func (f fpFormat) nan(x uint64) bool { return x&^f.sign > f.inf }
func (f fpFormat) quiet() uint64     { return 1 << (f.frac - 1) }
func (f fpFormat) number(x uint64, ahp bool) float64 {
	if f.frac == 52 {
		return math.Float64frombits(x)
	}
	if f.frac == 23 {
		return float64(math.Float32frombits(uint32(x)))
	}
	if x&^f.sign >= f.inf && !ahp {
		if f.nan(x) {
			return math.NaN()
		}
		return math.Copysign(math.Inf(1), float64(1-2*int(x>>15)))
	}
	e := int(x>>10) & 31
	frac := x & 1023
	if e == 0 {
		e = 1
	} else {
		frac |= 1024
	}
	v := math.Ldexp(float64(frac), e-25)
	if x&f.sign != 0 {
		v = -v
	}
	return v
}

// Rounding a binary float to an integer leaves a value exactly
// representable in its original format. NaNs keep their payload here so
// the instruction can apply its own exception rules.
func (f fpFormat) roundIntegral(x uint64, mode uint32) uint64 {
	if x&^f.sign >= f.inf {
		return x
	}
	v := f.number(x, false)
	var rounded float64
	switch mode {
	case 1:
		rounded = math.Ceil(v)
	case 2:
		rounded = math.Floor(v)
	case 3:
		rounded = math.Trunc(v)
	case 4:
		rounded = math.Round(v)
	default:
		rounded = math.RoundToEven(v)
	}
	if rounded == v {
		return x
	}
	switch f.frac {
	case 10:
		return halfNearest(rounded)
	case 23:
		return uint64(math.Float32bits(float32(rounded)))
	default:
		return math.Float64bits(rounded)
	}
}

// flushFP is the flushing of FPUnpack: a denormal number of half precision
// is zero with FZ16; one of the other sizes with FIZ, or with FZ while AH is
// clear, which alone raises IDC.
func (s *Interpreter) flushFP(f fpFormat, x uint64) uint64 {
	if x&f.inf != 0 || x&^f.sign == 0 {
		return x
	}
	switch fz := s.r.fpcr&(1<<24|fpcrAH) == 1<<24; {
	case f.frac == 10:
		if s.r.fpcr&fpcrFZ16 != 0 {
			return x & f.sign
		}
	case fz:
		s.r.fpsr |= fpDenormal
		return x & f.sign
	case s.r.fpcr&fpcrFIZ != 0:
		return x & f.sign
	}
	return x
}

// processNaN is FPProcessNaNs of one, two or three operands (the addend
// first): the NaN that comes out of them, or 0. A signaling NaN goes before
// a quiet one, except while AH is set: then of two NaNs the first comes out,
// and of three operands the second, the third and the first in this order,
// and any signaling NaN among them is invalid.
func (s *Interpreter) processNaN(f fpFormat, xs ...uint64) uint64 {
	var first uint64
	nans, signaling := 0, false
	for _, x := range xs {
		if f.nan(x) {
			nans++
			if x&f.quiet() == 0 && !signaling {
				signaling = true
				first = x
			}
			if first == 0 {
				first = x
			}
		}
	}
	if first == 0 {
		return 0
	}
	if nans > 1 && s.r.fpcr&fpcrAH != 0 {
		first = xs[0]
		if len(xs) == 3 && f.nan(xs[1]) {
			first = xs[1]
		} else if len(xs) == 3 {
			first = xs[2]
		}
	}
	if signaling {
		s.r.fpsr |= fpInvalid
	}
	if s.r.fpcr&(1<<25) != 0 {
		return s.defaultNaN(f)
	}
	return first | f.quiet()
}

func roundQuotient(num, den *big.Int, negative bool, mode uint32) (q *big.Int, inexact bool) {
	q = new(big.Int)
	var rem big.Int
	q.QuoRem(num, den, &rem)
	if rem.Sign() == 0 {
		return q, false
	}
	switch mode {
	case 0, 4:
		rem.Lsh(&rem, 1)
		cmp := rem.Cmp(den)
		if cmp > 0 || cmp == 0 && (mode == 4 || q.Bit(0) != 0) {
			q.Add(q, big.NewInt(1))
		}
	case 1, 2:
		if (mode == 2) == negative {
			q.Add(q, big.NewInt(1))
		}
	case 5:
		q.SetBit(q, 0, 1) // round to odd
	}
	return q, true
}

func (s *Interpreter) overflow(f fpFormat, neg bool, mode uint32) uint64 {
	sign := f.sign * (bool64(neg))
	if f.frac == 10 && s.r.fpcr&(1<<26) != 0 {
		s.r.fpsr |= fpInvalid
		return sign | (f.sign - 1)
	}
	s.r.fpsr |= fpOverflow | fpInexact
	if mode == 0 || mode == 4 || mode == 1 && !neg || mode == 2 && neg {
		return sign | f.inf
	}
	return sign | (f.inf - 1)
}

// roundFP rounds an exact rational once, including subnormals. ARM tests
// tininess before rounding, and suppresses IXC when flushing a tiny result.
func (s *Interpreter) roundFP(f fpFormat, r *big.Rat, mode uint32, negativeZero bool) uint64 {
	negative := r.Sign() < 0 || r.Sign() == 0 && negativeZero
	sign := bool64(negative) * f.sign
	if r.Sign() == 0 {
		return sign
	}
	var num, den, cmp big.Int
	num.Abs(r.Num())
	den.Set(r.Denom())
	e := num.BitLen() - den.BitLen()
	if e >= 0 {
		cmp.Lsh(&den, uint(e))
		if num.Cmp(&cmp) < 0 {
			e--
		}
	} else {
		cmp.Lsh(&num, uint(-e))
		if cmp.Cmp(&den) < 0 {
			e--
		}
	}
	tiny := e < 1-f.bias // the result has the precision of a denormal number
	under := tiny        // and underflows if it is inexact
	if tiny && s.r.fpcr&fpcrAH != 0 {
		// AH tests tininess after rounding, as if the exponent had no
		// limit, and flushes to zero after rounding.
		under = tinyAfterRounding(f, &num, &den, e, negative, mode)
		if under && s.flushes(f) {
			s.r.fpsr |= fpUnderflow | fpInexact
			return sign
		}
	} else if tiny && s.flushes(f) {
		s.r.fpsr |= fpUnderflow
		return sign
	}
	shift := int(f.frac) - max(e, 1-f.bias)
	if shift >= 0 {
		num.Lsh(&num, uint(shift))
	} else {
		den.Lsh(&den, uint(-shift))
	}
	m, inexact := roundQuotient(&num, &den, negative, mode)
	v := m.Uint64()
	if tiny {
		if inexact {
			s.r.fpsr |= fpInexact
			if under {
				s.r.fpsr |= fpUnderflow
			}
		}
		return sign | v
	}
	if v>>(f.frac+1) != 0 {
		v >>= 1
		e++
	}
	maxExp := f.bias
	if f.frac == 10 && s.r.fpcr&(1<<26) != 0 {
		maxExp++
	}
	if e > maxExp {
		return s.overflow(f, negative, mode)
	}
	if inexact {
		s.r.fpsr |= fpInexact
	}
	return sign | uint64(e+f.bias)<<f.frac | v&mask(f.frac)
}

func (s *Interpreter) fpLane(op string, d, n, m operand, x, y, z, old uint64, word uint32) (uint64, bool) {
	f := format(n.size)
	to := format(d.size)
	if n.size == 2 || d.size == 2 {
		defer s.halfFPCR(op)()
	}
	ah := s.r.fpcr&fpcrAH != 0
	if ah && (op == "FRECPE" || op == "FRSQRTE" || op == "FRECPX" || op == "FRECPS" || op == "FRSQRTS") {
		defer s.quietFP()()
	}
	mode := s.r.fpcr >> 22 & 3
	ahp := s.r.fpcr&(1<<26) != 0
	if op == "FCSEL" {
		if s.cond(word >> 12 & 15) {
			return x, true
		}
		return y, true
	}
	if op == "FABS" {
		return s.fpAbs(f, x), true
	}
	if op == "FNEG" {
		return s.fpNeg(f, x), true
	}
	if strings.HasPrefix(op, "FCCMP") && !s.cond(word>>12&15) {
		s.r.flags = (word & 15) << 28
		return 0, true
	}
	if op == "FCMP" || op == "FCMPE" || strings.HasPrefix(op, "FCCMP") {
		f = format(d.size)
		x, y = old, x
	}
	if op == "SCVTF" || op == "UCVTF" {
		var a big.Int
		if op == "SCVTF" {
			a.SetInt64(signed(x, uint32(n.size*8)))
		} else {
			a.SetUint64(x)
		}
		r := new(big.Rat).SetFrac(&a, new(big.Int).Lsh(big.NewInt(1), uint(y)))
		return s.roundFP(to, r, mode, false), true
	}
	x = s.flushFP(f, x)
	if m.kind == 'v' || m.kind == 'l' || op == "FCMP" || op == "FCMPE" || strings.HasPrefix(op, "FCCMP") {
		y = s.flushFP(f, y)
	}
	if strings.HasPrefix(op, "FAC") {
		x &^= f.sign
		y &^= f.sign
	}
	if op == "FCMP" || op == "FCMPE" || strings.HasPrefix(op, "FCCMP") || strings.HasPrefix(op, "FCM") || strings.HasPrefix(op, "FAC") {
		isNaN := f.nan(x) || f.nan(y)
		a, b := f.number(x, false), f.number(y, false)
		if !isNaN {
			s.processDenorms(f, x, y)
		}
		if isNaN {
			if op != "FCMEQ" && op != "FCMP" && op != "FCCMP" || f.nan(x) && x&f.quiet() == 0 || f.nan(y) && y&f.quiet() == 0 {
				s.r.fpsr |= fpInvalid
			}
		}
		switch op {
		case "FCMP", "FCMPE", "FCCMP", "FCCMPE":
			switch {
			case isNaN:
				s.r.flags = 0x30000000
			case a < b:
				s.r.flags = 0x80000000
			case a == b:
				s.r.flags = 0x60000000
			default:
				s.r.flags = 0x20000000
			}
			return 0, true
		case "FCMEQ":
			return 0 - bool64(a == b), true
		case "FCMGT", "FACGT":
			return 0 - bool64(a > b), true
		case "FCMGE", "FACGE":
			return 0 - bool64(a >= b), true
		case "FCMLT":
			return 0 - bool64(a < b), true
		case "FCMLE":
			return 0 - bool64(a <= b), true
		}
	}
	if strings.HasPrefix(op, "FCVT") {
		if op == "FCVT" || op == "FCVTL" || op == "FCVTN" || op == "FCVTXN" {
			if op == "FCVTXN" {
				mode = 5
			}
			if !(ahp && n.size == 2) && f.nan(x) {
				v := s.processNaN(f, x)
				if ahp && d.size == 2 {
					s.r.fpsr |= fpInvalid
					return (x & f.sign) / f.sign * to.sign, true
				}
				mant := v & mask(f.frac)
				if f.frac > to.frac {
					mant >>= f.frac - to.frac
				} else {
					mant <<= to.frac - f.frac
				}
				return (v/f.sign)*to.sign | to.inf | mant, true
			}
			if !(ahp && n.size == 2) && x&^f.sign == f.inf {
				if ahp && d.size == 2 {
					s.r.fpsr |= fpInvalid
					return x/f.sign*to.sign | (to.sign - 1), true
				}
				return x/f.sign*to.sign | to.inf, true
			}
			s.processDenorms(f, x)
			return s.roundFP(to, new(big.Rat).SetFloat64(f.number(x, ahp)), mode, x&f.sign != 0), true
		}
		mode = roundMode(op[4], mode)
		width := uint32(d.size * 8)
		uns := strings.HasSuffix(op, "U")
		if f.nan(x) {
			s.r.fpsr |= fpInvalid
			return 0, true
		}
		num := f.number(x, false)
		negative := math.Signbit(num)
		var q *big.Int
		var inexact bool
		if !math.IsInf(num, 0) {
			r := new(big.Rat).SetFloat64(math.Abs(num))
			r.Mul(r, new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), uint(y))))
			q, inexact = roundQuotient(r.Num(), r.Denom(), negative, mode)
		} else {
			q = new(big.Int).Lsh(big.NewInt(1), 128)
		}
		bound := mask(width)
		if !uns {
			bound = mask(width-1) + bool64(negative)
		}
		if negative && uns && q.Sign() != 0 {
			s.r.fpsr |= fpInvalid
			return 0, true
		}
		if !q.IsUint64() || q.Uint64() > bound {
			s.r.fpsr |= fpInvalid
			if negative {
				return 0 - bound, true
			}
			return bound, true
		}
		if inexact {
			s.r.fpsr |= fpInexact
		}
		val := q.Uint64()
		if negative {
			val = -val
		}
		return val, true
	}
	if strings.HasPrefix(op, "FRINT") {
		if v := s.processNaN(f, x); v != 0 {
			return v, true
		}
		rounded := f.roundIntegral(x, roundMode(op[5], mode))
		if op == "FRINTX" && rounded != x {
			s.r.fpsr |= fpInexact
		}
		return rounded, true
	}
	if op == "FRECPE" || op == "FRSQRTE" || op == "FRECPX" {
		return s.estimateFP(f, op, x, mode), true
	}
	if strings.HasSuffix(op, "P") && (strings.HasPrefix(op, "FMAX") || strings.HasPrefix(op, "FMIN") || op == "FADDP") {
		op = strings.TrimSuffix(op, "P")
	}
	fma := false
	halve := false
	abs := op == "FABD"
	switch op {
	case "FMLA", "FMLS":
		z = old
		fma = true
		if op == "FMLS" {
			x = s.fpNeg(f, x)
		}
	case "FMADD", "FMSUB", "FNMADD", "FNMSUB":
		fma = true
		if op == "FMSUB" || op == "FNMADD" {
			x = s.fpNeg(f, x)
		}
		if op == "FNMADD" || op == "FNMSUB" {
			z = s.fpNeg(f, z)
		}
	case "FRECPS", "FRSQRTS":
		fma = true
		halve = op == "FRSQRTS"
		x = s.fpNeg(f, x)
		z = uint64(f.bias+1) << f.frac
		if halve {
			z |= f.quiet()
		}
	}
	z = s.flushFP(f, z)
	infZero := x&^f.sign == f.inf && y&^f.sign == 0 || y&^f.sign == f.inf && x&^f.sign == 0
	if infZero && (op == "FMULX" || op == "FRECPS" || op == "FRSQRTS") {
		if op == "FMULX" {
			return (x^y)&f.sign | uint64(f.bias+1)<<f.frac, true
		}
		if halve {
			return uint64(f.bias)<<f.frac | f.quiet(), true
		}
		return z, true
	}
	if fma && infZero && f.nan(z) && z&f.quiet() != 0 && !ah {
		s.r.fpsr |= fpInvalid
		return s.defaultNaN(f), true
	}
	if strings.HasPrefix(op, "FMIN") || strings.HasPrefix(op, "FMAX") {
		return s.fpMinMax(op, f, x, y), true
	}
	var nan uint64
	if fma {
		nan = s.processNaN(f, z, x, y)
	} else {
		nan = s.processNaN(f, x, y)
	}
	if nan != 0 {
		if abs {
			nan = s.fpAbs(f, nan)
		}
		if op == "FNMUL" {
			nan = s.fpNeg(f, nan)
		}
		return nan, true
	}
	a, b, c := f.number(x, false), f.number(y, false), f.number(z, false)
	var val float64
	switch {
	case fma:
		val = math.FMA(a, b, c)
	case op == "FADD":
		val = a + b
	case op == "FSUB" || abs:
		val = a - b
	case op == "FMUL" || op == "FMULX" || op == "FNMUL":
		val = a * b
	case op == "FDIV":
		val = a / b
	case op == "FSQRT":
		if a < 0 {
			s.r.fpsr |= fpInvalid
			return s.defaultNaN(f), true
		}
		s.processDenorms(f, x)
		if a == 0 || math.IsInf(a, 1) {
			return x, true
		}
		// A binary64 sqrt begins at the correctly rounded nearest value.
		val = math.Sqrt(a)
		near := math.Float64bits(val)
		if n.size == 4 {
			near = uint64(math.Float32bits(float32(val)))
		}
		if n.size == 2 {
			near = halfNearest(val)
		}
		r := new(big.Rat).SetFloat64(f.number(near, false))
		cmp := r.Mul(r, r).Cmp(new(big.Rat).SetFloat64(a))
		if cmp != 0 {
			s.r.fpsr |= fpInexact
			if mode == 1 && cmp < 0 {
				near++
			} else if (mode == 2 || mode == 3) && cmp > 0 {
				near--
			}
		}
		return near, true
	default:
		return 0, false
	}
	if math.IsNaN(val) {
		s.r.fpsr |= fpInvalid
		v := s.defaultNaN(f)
		if op == "FNMUL" {
			v = s.fpNeg(f, v)
		}
		return v, true
	}
	switch {
	case fma:
		s.processDenorms(f, x, y, z)
	case op != "FDIV" || y&^f.sign != 0:
		s.processDenorms(f, x, y)
	}
	if op == "FDIV" && b == 0 && !math.IsInf(a, 0) {
		s.r.fpsr |= fpDivZero
	}
	negative := math.Signbit(val)
	var v uint64
	if math.IsInf(a, 0) || math.IsInf(b, 0) || fma && math.IsInf(c, 0) || op == "FDIV" && b == 0 {
		v = bool64(negative) * f.sign
		if math.IsInf(val, 0) {
			v |= f.inf
		}
	} else {
		var rx, ry big.Rat
		rx.SetFloat64(a)
		ry.SetFloat64(b)
		switch {
		case fma:
			rx.Mul(&rx, &ry)
			ry.SetFloat64(c)
			rx.Add(&rx, &ry)
			if halve {
				rx.Quo(&rx, big.NewRat(2, 1))
			}
		case op == "FADD":
			rx.Add(&rx, &ry)
		case op == "FSUB" || abs:
			rx.Sub(&rx, &ry)
		case op == "FDIV":
			rx.Quo(&rx, &ry)
		default:
			rx.Mul(&rx, &ry)
		}
		if rx.Sign() == 0 && mode == 2 {
			switch {
			case fma:
				negative = negative || (x^y^z)&f.sign != 0
			case op == "FADD":
				negative = negative || (x^y)&f.sign != 0
			case op == "FSUB" || abs:
				negative = negative || (x^y)&f.sign == 0
			}
		}
		v = s.roundFP(f, &rx, mode, negative)
	}
	if abs {
		v &^= f.sign
	}
	if op == "FNMUL" {
		v ^= f.sign
	}
	return v, true
}

func roundMode(code byte, mode uint32) uint32 {
	switch code {
	case 'N':
		return 0
	case 'P':
		return 1
	case 'M':
		return 2
	case 'Z':
		return 3
	case 'A':
		return 4
	}
	return mode
}

func (s *Interpreter) estimateFP(f fpFormat, op string, x uint64, mode uint32) uint64 {
	if n := s.processNaN(f, x); n != 0 {
		return n
	}
	sign := x & f.sign
	exp := int(x & f.inf >> f.frac)
	frac := x & mask(f.frac) << (52 - f.frac)
	if op == "FRECPX" {
		if exp == 0 {
			exp = 1
		}
		return sign | (f.inf ^ uint64(exp)<<f.frac)
	}
	if x&^f.sign == 0 {
		s.r.fpsr |= fpDivZero
		return sign | f.inf
	}
	if op == "FRSQRTE" && sign != 0 {
		s.r.fpsr |= fpInvalid
		return s.defaultNaN(f)
	}
	if x&^f.sign == f.inf {
		return sign
	}
	if op == "FRECPE" && exp == 0 && frac>>50 == 0 {
		return s.overflow(f, sign != 0, mode)
	}
	if exp == 0 {
		for frac>>51 == 0 {
			frac <<= 1
			exp--
		}
		frac = frac << 1 & mask(52)
	}
	if op == "FRSQRTE" {
		scaled := int(128 | frac>>45)
		if exp&1 == 0 {
			scaled = int(256 | frac>>44)
		}
		return uint64((3*f.bias-1-exp)/2)<<f.frac | uint64(rsqrtEstimate(scaled)&255)<<(f.frac-8)
	}
	rexp := 2*f.bias - 1 - exp
	mant := uint64(recipEstimate(int(256|frac>>44))) << (f.frac - 8)
	if rexp <= 0 {
		if s.flushes(f) {
			s.r.fpsr |= fpUnderflow
			return sign
		}
		return sign | mant>>(1-rexp)
	}
	return sign | uint64(rexp)<<f.frac | mant&mask(f.frac)
}
