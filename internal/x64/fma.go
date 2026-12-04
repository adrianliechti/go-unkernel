package x64

import (
	"math/big"
	"strings"

	x "golang.org/x/arch/x86/x86asm"
)

// The fused multiply-adds of FMA3: a product and a sum rounded once. Their
// three operands are the destination (the first), VEX.vvvv (the second)
// and ModRM.rm (the third); the digits of the name say which of them are
// multiplied and which is added: 132 multiplies the first by the third
// and adds the second, 213 multiplies the second by the first and adds the
// third, 231 multiplies the second by the third and adds the first.

// An FMAShape says what an instruction of FMA computes.
type FMAShape struct {
	Order          int  // 132, 213 or 231
	NegMul, NegAdd bool // the product, the addend negated
	Alternate      int  // 1: ADDSUB, which subtracts in even elements; 2: SUBADD, in odd ones
	N              int  // the bytes of a number
	Scalar         bool
}

// fmaOps is the instructions of FMA.
var fmaOps = []x.Op{
	x.VFMADD132PS, x.VFMADD132PD, x.VFMADD132SS, x.VFMADD132SD, x.VFMADD213PS, x.VFMADD213PD, x.VFMADD213SS, x.VFMADD213SD,
	x.VFMADD231PS, x.VFMADD231PD, x.VFMADD231SS, x.VFMADD231SD,
	x.VFMSUB132PS, x.VFMSUB132PD, x.VFMSUB132SS, x.VFMSUB132SD, x.VFMSUB213PS, x.VFMSUB213PD, x.VFMSUB213SS, x.VFMSUB213SD,
	x.VFMSUB231PS, x.VFMSUB231PD, x.VFMSUB231SS, x.VFMSUB231SD,
	x.VFNMADD132PS, x.VFNMADD132PD, x.VFNMADD132SS, x.VFNMADD132SD, x.VFNMADD213PS, x.VFNMADD213PD, x.VFNMADD213SS, x.VFNMADD213SD,
	x.VFNMADD231PS, x.VFNMADD231PD, x.VFNMADD231SS, x.VFNMADD231SD,
	x.VFNMSUB132PS, x.VFNMSUB132PD, x.VFNMSUB132SS, x.VFNMSUB132SD, x.VFNMSUB213PS, x.VFNMSUB213PD, x.VFNMSUB213SS, x.VFNMSUB213SD,
	x.VFNMSUB231PS, x.VFNMSUB231PD, x.VFNMSUB231SS, x.VFNMSUB231SD,
	x.VFMADDSUB132PS, x.VFMADDSUB132PD, x.VFMADDSUB213PS, x.VFMADDSUB213PD, x.VFMADDSUB231PS, x.VFMADDSUB231PD,
	x.VFMSUBADD132PS, x.VFMSUBADD132PD, x.VFMSUBADD213PS, x.VFMSUBADD213PD, x.VFMSUBADD231PS, x.VFMSUBADD231PD,
}

// FMAShapes has the shape of each instruction of FMA, from its name.
var FMAShapes = func() map[x.Op]FMAShape {
	m := map[x.Op]FMAShape{}
	for _, op := range fmaOps {
		name := op.String()[2:] // without VF
		var s FMAShape
		switch {
		case strings.HasPrefix(name, "MADDSUB"):
			s.Alternate = 1
		case strings.HasPrefix(name, "MSUBADD"):
			s.Alternate = 2
		case strings.HasPrefix(name, "NMADD"):
			s.NegMul = true
		case strings.HasPrefix(name, "NMSUB"):
			s.NegMul, s.NegAdd = true, true
		case strings.HasPrefix(name, "MSUB"):
			s.NegAdd = true
		}
		k := strings.IndexAny(name, "123")
		s.Order = int(name[k]-'0')*100 + int(name[k+1]-'0')*10 + int(name[k+2]-'0')
		s.N = 4
		if strings.HasSuffix(name, "D") {
			s.N = 8
		}
		s.Scalar = name[len(name)-2] == 'S'
		m[op] = s
	}
	return m
}()

// fma runs an instruction of FMA.
func (c *CPU) fma() bool {
	i := c.inst
	a := i.Args
	sh, ok := FMAShapes[i.Op]
	if !ok {
		return false
	}
	s1, ok := c.vread(a[0])
	s2, ok2 := c.vread(a[1])
	s3, ok3 := c.vread(a[2])
	if !ok || !ok2 || !ok3 {
		return false
	}
	n := sh.N
	_, size, _ := VectorReg(a[0])
	if sh.Scalar {
		size = n
	}
	out := s1
	var status uint32
	for j := 0; j < size; j += n {
		subtract := sh.NegAdd
		switch sh.Alternate {
		case 1:
			subtract = j/n%2 == 0
		case 2:
			subtract = j/n%2 == 1
		}
		bits, s := c.fused(sh, n, lane(s1[j:], n), lane(s2[j:], n), lane(s3[j:], n), subtract)
		setLane(out[j:], n, bits)
		status |= s
	}
	if c.raise(status) {
		return true
	}
	return c.vwrite(a[0], out)
}

// fused is one element of an instruction of FMA, from the numbers of its
// three operands, and the exceptions that it raises. A NaN operand makes
// the result that NaN, quiet: of several, the first of the multiplied,
// then the second, then the added, as AMD's processors choose (a NaN that
// signals has no precedence); an infinity times zero, or infinities of
// opposite signs added, are invalid.
func (c *CPU) fused(sh FMAShape, n int, s1, s2, s3 uint64, subtract bool) (uint64, uint32) {
	f := formatOf(n)
	var a, b, d uint64 // multiplied, and added
	switch sh.Order {
	case 132:
		a, b, d = s1, s3, s2
	case 213:
		a, b, d = s2, s1, s3
	default:
		a, b, d = s2, s3, s1
	}
	var status uint32
	for _, v := range [3]uint64{s1, s2, s3} {
		if f.nan(v) && v&f.quiet() == 0 {
			status = invalidFlag
		}
	}
	for _, v := range [3]uint64{a, b, d} {
		if f.nan(v) {
			return v | f.quiet(), status
		}
	}
	mx := c.r.mxcsr
	if mx&mxcsrDAZ != 0 {
		for _, v := range []*uint64{&a, &b, &d} {
			if f.denormal(*v) {
				*v &= f.sign()
			}
		}
	}
	productNegative := (a^b)&f.sign() != 0 != sh.NegMul
	addNegative := d&f.sign() != 0 != subtract
	switch {
	case f.inf(a) && f.zero(b), f.zero(a) && f.inf(b):
		return f.indefinite(), invalidFlag
	case (f.inf(a) || f.inf(b)) && f.inf(d) && productNegative != addNegative:
		return f.indefinite(), invalidFlag
	}
	for _, v := range [3]uint64{a, b, d} {
		if f.denormal(v) {
			status |= denormalFlag
		}
	}
	switch {
	case f.inf(a) || f.inf(b):
		return f.exponent() | signOf(f, productNegative), status
	case f.inf(d):
		return f.exponent() | signOf(f, addNegative), status
	}
	const exact = 4400 // bits enough for any sum of a product and a number
	p := new(big.Float).SetPrec(exact).Mul(f.value(a), f.value(b))
	if sh.NegMul {
		p.Neg(p)
	}
	q := f.value(d)
	if subtract {
		q.Neg(q)
	}
	z := new(big.Float).SetPrec(exact).Add(p, q)
	if z.Sign() == 0 {
		// A zero of the sign of both, if they have one, and else +0 but
		// when rounding down.
		negative := c.rounding() == 1
		if p.Sign() == 0 && q.Sign() == 0 && productNegative == addNegative {
			negative = productNegative
		}
		return signOf(f, negative), status
	}
	bits, s := roundExact(z, f, c.rounding(), mx>>7&0x3f, mx&mxcsrFTZ != 0)
	return bits, status | s
}
