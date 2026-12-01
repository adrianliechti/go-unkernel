// SPDX-License-Identifier: GPL-2.0-or-later
//go:build amd64 || arm64

package a64

import (
	"math"
	"math/big"
)

// bfFormat is BFloat16: the exponent of single precision and 7 bits of
// fraction, the upper half of a single.
var bfFormat = fpFormat{7, 127, 1 << 15, 0x7f80}

// convertBF is FPConvertBF: a single rounded to BFloat16 as FPCR says,
// with the exceptions of a conversion.
func (s *Interpreter) convertBF(x uint64) uint64 {
	if s.r.fpcr&fpcrAH != 0 {
		defer s.quietFP()()
	}
	f := format(4)
	x = s.flushFP(f, x)
	switch {
	case f.nan(x):
		return s.processNaN(f, x) >> 16
	case x&^f.sign == f.inf, x&^f.sign == 0:
		return x >> 16
	}
	mode := s.r.fpcr >> 22 & 3
	return s.roundFP(bfFormat, new(big.Rat).SetFloat64(f.number(x, false)), mode, x&f.sign != 0)
}

// bfcvt is BFCVT, BFCVTN and BFCVTN2: singles to BFloat16, into the low
// half of Vd with the rest cleared or, for BFCVTN2, into its high half.
func (s *Interpreter) bfcvt(v *vectorOp, d, n operand) {
	var out [16]byte
	if src, ok := s.mergeSource(v); ok {
		out = s.r.v[src]
	}
	start := 0
	if v.name == "BFCVTN2" {
		out, start = s.r.v[d.reg], 4
	}
	for e := range n.count {
		writeLane(out[2*(start+e):][:2], s.convertBF(s.lane(n.reg, e, 4)))
	}
	s.r.v[d.reg] = out
}

// The arithmetic of BFDOT and BFMMLA is not IEEE 754's and does not depend
// on FPCR. A denormal number, operand or result, is zero; every NaN is
// the default NaN; a result rounds to odd, and overflows to infinity. It
// raises no exception.

const (
	bfZero = iota
	bfNumber
	bfInf
	bfNaN
)

// bfUnpack is BFUnpack of a single, or of a BFloat16 number in the upper
// half of one.
func bfUnpack(x uint32) (kind int, neg bool, v float64) {
	neg = x>>31 != 0
	switch exp := x >> 23 & 0xff; {
	case exp == 0:
		return bfZero, neg, 0
	case exp == 0xff && x&0x7fffff == 0:
		return bfInf, neg, 0
	case exp == 0xff:
		return bfNaN, neg, 0
	}
	return bfNumber, neg, float64(math.Float32frombits(x))
}

func bfSigned(neg bool, v uint32) uint32 { return uint32(bool64(neg))<<31 | v }

// bfRound is BFRound: r, which is not zero, as a single rounded to odd.
func bfRound(r *big.Rat) uint32 {
	var f big.Float
	f.SetPrec(24).SetMode(big.ToZero).SetRat(r)
	inexact := f.Acc() != big.Exact
	neg := f.Signbit()
	switch e := f.MantExp(nil) - 1; {
	case e < -126:
		return bfSigned(neg, 0)
	case e > 127:
		return bfSigned(neg, 0x7f800000)
	}
	v, _ := f.Float32() // exact: 24 bits of a normal number
	bits := math.Float32bits(v)
	if inexact {
		bits |= 1
	}
	return bits
}

// bfAdd is BFAdd: the sum of two singles. nan is the default NaN.
func bfAdd(x, y, nan uint32) uint32 {
	kx, nx, vx := bfUnpack(x)
	ky, ny, vy := bfUnpack(y)
	switch {
	case kx == bfNaN || ky == bfNaN, kx == bfInf && ky == bfInf && nx != ny:
		return nan
	case kx == bfInf:
		return bfSigned(nx, 0x7f800000)
	case ky == bfInf:
		return bfSigned(ny, 0x7f800000)
	case kx == bfZero && ky == bfZero && nx == ny:
		return bfSigned(nx, 0)
	}
	r := new(big.Rat).SetFloat64(vx)
	r.Add(r, new(big.Rat).SetFloat64(vy))
	if r.Sign() == 0 {
		return 0
	}
	return bfRound(r)
}

// bfMul is BFMul: the product of two BFloat16 numbers as a single.
func bfMul(x, y uint64, nan uint32) uint32 {
	kx, nx, vx := bfUnpack(uint32(x) << 16)
	ky, ny, vy := bfUnpack(uint32(y) << 16)
	switch {
	case kx == bfNaN || ky == bfNaN, kx == bfInf && ky == bfZero, kx == bfZero && ky == bfInf:
		return nan
	case kx == bfInf || ky == bfInf:
		return bfSigned(nx != ny, 0x7f800000)
	case kx == bfZero || ky == bfZero:
		return bfSigned(nx != ny, 0)
	}
	return bfRound(new(big.Rat).SetFloat64(vx * vy)) // exact: 16 bits
}

// bfDotAdd is BFDotAdd: a single plus the sum of two products. Its
// default NaN is FPCR's, negative while AH is set.
func (s *Interpreter) bfDotAdd(acc uint32, a1, b1, a2, b2 uint64) uint32 {
	nan := uint32(s.defaultNaN(format(4)))
	return bfAdd(acc, bfAdd(bfMul(a1, a2, nan), bfMul(b1, b2, nan), nan), nan)
}

// bfdot is BFDOT: each single of Vd plus the products of the two BFloat16
// numbers in its place in Vn with those of Vm, or with one pair of Vm.
func (s *Interpreter) bfdot(d, n, m operand) {
	var out [16]byte
	for e := range d.count {
		pair := e
		if m.kind == 'l' {
			pair = m.index
		}
		acc := uint32(s.lane(d.reg, e, 4))
		v := s.bfDotAdd(acc, s.lane(n.reg, 2*e, 2), s.lane(n.reg, 2*e+1, 2), s.lane(m.reg, 2*pair, 2), s.lane(m.reg, 2*pair+1, 2))
		writeLane(out[4*e:][:4], uint64(v))
	}
	s.r.v[d.reg] = out
}

// bfmmla is BFMMLA: Vd as a matrix of 2 by 2 singles plus the product of
// Vn, 2 by 4 BFloat16 numbers in rows, with Vm, 4 by 2 in columns.
func (s *Interpreter) bfmmla(d, n, m operand) {
	var out [16]byte
	for i := range 2 {
		for j := range 2 {
			sum := uint32(s.lane(d.reg, 2*i+j, 4))
			for k := range 2 {
				sum = s.bfDotAdd(sum, s.lane(n.reg, 4*i+2*k, 2), s.lane(n.reg, 4*i+2*k+1, 2), s.lane(m.reg, 4*j+2*k, 2), s.lane(m.reg, 4*j+2*k+1, 2))
			}
			writeLane(out[4*(2*i+j):][:4], uint64(sum))
		}
	}
	s.r.v[d.reg] = out
}

// bfmlal is BFMLALB and BFMLALT: each single of Vd plus the product of the
// even (B) or odd (T) BFloat16 numbers of Vn and Vm, or of Vn's with one
// element of Vm. This is single precision's fused multiply and add, as FPCR
// says.
func (s *Interpreter) bfmlal(name string, d, n, m operand) {
	if s.r.fpcr&fpcrAH != 0 {
		defer s.quietFP()()
	}
	sel := 0
	if name == "BFMLALT" {
		sel = 1
	}
	single := scalarV(0, 4)
	var out [16]byte
	for e := range 4 {
		x := s.lane(n.reg, 2*e+sel, 2) << 16
		y := s.lane(m.reg, 2*e+sel, 2) << 16
		if m.kind == 'l' {
			y = s.lane(m.reg, m.index, 2) << 16
		}
		v, _ := s.fpLane("FMADD", single, single, single, x, y, s.lane(d.reg, e, 4), 0, 0)
		writeLane(out[4*e:][:4], v)
	}
	s.r.v[d.reg] = out
}

// fjcvtzs is FJCVTZS: a double to a 32-bit integer as JavaScript converts
// it, toward zero and modulo 2^32, with Z set if the conversion is exact.
func (s *Interpreter) fjcvtzs(d, n operand) {
	f := format(8)
	op := s.lane(n.reg, 0, 8)
	x := s.flushFP(f, op)
	z := true
	var result uint64
	switch {
	case f.nan(x) || x&^f.sign == f.inf:
		s.r.fpsr |= fpInvalid
		z = false
	default:
		v := f.number(x, false)
		t := math.Trunc(v)
		result = uint64(uint32(int64(math.Mod(t, 1<<32))))
		switch {
		case t < -(1<<31) || t > 1<<31-1:
			s.r.fpsr |= fpInvalid
			z = false
		case t != v:
			s.r.fpsr |= fpInexact
			z = false
		case v == 0 && (x&f.sign != 0 || op&mask(52) != 0):
			z = false
		}
	}
	s.put(d.reg, result)
	s.r.flags = uint32(bool64(z)) << 30
}

// frintInt is FRINT32Z, FRINT32X, FRINT64Z and FRINT64X: each element
// rounded to an integer, toward zero or as FPCR says, that a 32-bit or
// 64-bit integer holds. Any other, a NaN or an infinity is the most
// negative such integer, and invalid.
func (s *Interpreter) frintInt(v *vectorOp, d, n operand) {
	name := v.name
	f := format(n.size)
	bits := 32
	if name[5] == '6' {
		bits = 64
	}
	mode := uint32(3)
	if name[7] == 'X' {
		mode = s.r.fpcr >> 22 & 3
	}
	invalid := f.sign | uint64(f.bias-1+bits)<<f.frac
	var out [16]byte
	if src, ok := s.mergeSource(v); ok {
		out = s.r.v[src]
	}
	for e := range n.count {
		x := s.flushFP(f, s.lane(n.reg, e, n.size))
		v := x
		switch {
		case f.nan(x) || x&^f.sign == f.inf:
			s.r.fpsr |= fpInvalid
			v = invalid
		case x&^f.sign != 0:
			a := f.number(x, false)
			r := new(big.Rat).SetFloat64(math.Abs(a))
			q, inexact := roundQuotient(r.Num(), r.Denom(), a < 0, mode)
			limit := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
			if a >= 0 {
				limit.Sub(limit, big.NewInt(1))
			}
			switch {
			case q.Cmp(limit) > 0: // and not inexact
				s.r.fpsr |= fpInvalid
				v = invalid
			case q.Sign() == 0:
				v = x & f.sign
			default:
				if a < 0 {
					q.Neg(q)
				}
				v = s.roundFP(f, r.SetInt(q), 3, false)
			}
			if inexact && q.CmpAbs(limit) <= 0 {
				s.r.fpsr |= fpInexact
			}
		}
		writeLane(out[e*n.size:][:n.size], v)
	}
	s.r.v[d.reg] = out
}
