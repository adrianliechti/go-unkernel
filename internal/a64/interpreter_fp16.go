// SPDX-License-Identifier: GPL-2.0-or-later
//go:build amd64 || arm64

package a64

import (
	"math"
	"math/big"
	"strings"
)

// Half precision runs on fpLane like the other sizes. What differs is the
// FPCR that it sees (halfFPCR) and the flushing of denormal numbers, which
// FZ16 controls instead of FZ (flushes). The extensions whose instructions
// are not one operation for each lane are here and in interpreter_bf16.go.

// flushes says whether FPCR flushes the denormal numbers of format f to
// zero: FZ16 for half precision, FZ for the others.
func (s *Interpreter) flushes(f fpFormat) bool {
	if f.frac == 10 {
		return s.r.fpcr&fpcrFZ16 != 0
	}
	return s.r.fpcr&(1<<24) != 0
}

// halfFPCR makes FPCR what an instruction with an operand of half precision
// sees, until the function it returns puts it back. A conversion between
// precisions (FPUnpackCV, FPRoundCV) follows AHP and not FZ16; every other
// one follows FZ16, and AHP does not apply to it (FPUnpack, FPRound).
func (s *Interpreter) halfFPCR(op string) func() {
	saved := s.r.fpcr
	switch op {
	case "FCVT", "FCVTL", "FCVTN":
		s.r.fpcr &^= fpcrFZ16
	default:
		s.r.fpcr &^= 1 << 26
	}
	return func() { s.r.fpcr = saved }
}

// halfNearest rounds a finite number to the nearest of half precision,
// ties to even, without any exception.
func halfNearest(v float64) uint64 {
	sign := uint64(0)
	if math.Signbit(v) {
		sign, v = 0x8000, -v
	}
	if v == 0 {
		return sign
	}
	_, exp := math.Frexp(v) // v is in [2^(exp-1), 2^exp)
	e := max(exp-1, -14)    // the exponent of the result, or of the smallest normal one
	q := uint64(math.RoundToEven(math.Ldexp(v, 10-e)))
	if q >= 1<<11 { // rounded up into the next binade
		q >>= 1
		e++
	}
	switch {
	case e > 15:
		return sign | 0x7c00
	case q < 1<<10: // denormal
		return sign | q
	}
	return sign | uint64(e+15)<<10 | q&0x3ff
}

// lane reads element index of size bytes of V register r.
func (s *Interpreter) lane(r uint32, index, size int) uint64 {
	return readLane(s.r.v[r][index*size:][:size])
}

// fpReduce is the Reduce of the pseudocode for the elements lo up to
// lo+count of n: the operation of the reductions of the two halves, down
// to single elements.
func (s *Interpreter) fpReduce(op string, d, n operand, lo, count int, word uint32) uint64 {
	if count == 1 {
		return s.value(n, lo)
	}
	x := s.fpReduce(op, d, n, lo, count/2, word)
	y := s.fpReduce(op, d, n, lo+count/2, count/2, word)
	v, _ := s.fpLane(op, d, n, n, x, y, 0, 0, word)
	return v
}

// extension runs the instructions of the extensions that are not one
// operation for each lane. done is false for the rest, which vector runs.
func (s *Interpreter) extension(v *vectorOp) (done, ok bool) {
	d, n, m, a := v.args[0], v.args[1], v.args[2], v.args[3]
	switch v.name {
	case "FMLAL", "FMLSL", "FMLAL2", "FMLSL2":
		s.fmlal(v.name, d, n, m)
	case "FCMLA":
		s.fcmla(d, n, m, a.imm)
	case "FCADD":
		s.fcadd(d, n, m, a.imm)
	case "BFCVT", "BFCVTN", "BFCVTN2":
		s.bfcvt(v, d, n)
	case "BFDOT":
		s.bfdot(d, n, m)
	case "BFMMLA":
		s.bfmmla(d, n, m)
	case "BFMLALB", "BFMLALT":
		s.bfmlal(v.name, d, n, m)
	case "FJCVTZS":
		s.fjcvtzs(d, n)
	case "FRINT32Z", "FRINT32X", "FRINT64Z", "FRINT64X":
		s.frintInt(v, d, n)
	default:
		return false, false
	}
	return true, true
}

// fmlal is FMLAL, FMLSL, FMLAL2 and FMLSL2: each single of Vd plus (or
// minus) the product of two halves, which are the low halves of Vn and Vm,
// or the high ones for the forms with a 2, or with Vm one element of it.
func (s *Interpreter) fmlal(name string, d, n, m operand) {
	part := 0
	if strings.HasSuffix(name, "2") {
		part = d.count
	}
	var out [16]byte
	for e := range d.count {
		x := s.lane(n.reg, part+e, 2)
		y := s.lane(m.reg, part+e, 2)
		if m.kind == 'l' {
			y = s.lane(m.reg, m.index, 2)
		}
		if name[3] == 'S' {
			x = s.fpNeg(format(2), x)
		}
		writeLane(out[4*e:][:4], s.mulAddHalf(s.lane(d.reg, e, 4), x, y))
	}
	s.r.v[d.reg] = out
}

// mulAddHalf is FPMulAddH: a single plus the product of two halves,
// rounded once.
func (s *Interpreter) mulAddHalf(addend, x, y uint64) uint64 {
	sf, hf := format(4), format(2)
	addend = s.flushFP(sf, addend)
	x, y = s.flushFP(hf, x), s.flushFP(hf, y)
	infX, infY := x&^hf.sign == hf.inf, y&^hf.sign == hf.inf
	zeroX, zeroY := x&^hf.sign == 0, y&^hf.sign == 0
	infZero := infX && zeroY || zeroX && infY
	nan, done := s.nans3H(addend, x, y)
	if sf.nan(addend) && addend&sf.quiet() != 0 && infZero && s.r.fpcr&fpcrAH == 0 {
		s.r.fpsr |= fpInvalid
		return s.defaultNaN(sf)
	}
	if done {
		return nan
	}
	signA, signP := addend&sf.sign != 0, (x^y)&hf.sign != 0
	infA, infP := addend&^sf.sign == sf.inf, infX || infY
	switch {
	case infZero || infA && infP && signA != signP:
		s.r.fpsr |= fpInvalid
		return s.defaultNaN(sf)
	default:
		s.processDenorms(sf, addend)
	}
	switch {
	case infA:
		return addend
	case infP:
		return bool64(signP)*sf.sign | sf.inf
	case addend&^sf.sign == 0 && (zeroX || zeroY) && signA == signP:
		return addend
	}
	mode := s.r.fpcr >> 22 & 3
	r := new(big.Rat).SetFloat64(hf.number(x, false) * hf.number(y, false)) // exact
	r.Add(r, new(big.Rat).SetFloat64(sf.number(addend, false)))
	return s.roundFP(sf, r, mode, mode == 2)
}

// nans3H is FPProcessNaNs3H: the NaN of a single and two halves that comes
// out, made a single. With AH set, of two or three NaNs that of Vn comes
// out, else that of Vm.
func (s *Interpreter) nans3H(addend, x, y uint64) (uint64, bool) {
	sf, hf := format(4), format(2)
	signaling := func(f fpFormat, v uint64) bool { return f.nan(v) && v&f.quiet() == 0 }
	widen := func(v uint64) uint64 {
		if s.r.fpcr&(1<<25) != 0 {
			return s.defaultNaN(sf)
		}
		return v>>15<<31 | sf.inf | sf.quiet() | v&0x1ff<<13
	}
	if s.r.fpcr&fpcrAH != 0 && bool64(sf.nan(addend))+bool64(hf.nan(x))+bool64(hf.nan(y)) > 1 {
		if signaling(sf, addend) || signaling(hf, x) || signaling(hf, y) {
			s.r.fpsr |= fpInvalid
		}
		if hf.nan(x) {
			return widen(x | hf.quiet()), true
		}
		return widen(y | hf.quiet()), true
	}
	switch {
	case signaling(sf, addend):
		return s.processNaN(sf, addend), true
	case signaling(hf, x):
		return widen(s.processNaN(hf, x)), true
	case signaling(hf, y):
		return widen(s.processNaN(hf, y)), true
	case sf.nan(addend):
		return s.processNaN(sf, addend), true
	case hf.nan(x):
		return widen(s.processNaN(hf, x)), true
	case hf.nan(y):
		return widen(s.processNaN(hf, y)), true
	}
	return 0, false
}

// complexPair gives the real and the imaginary part of pair e of a vector,
// or the pair of an operand that is one element.
func (s *Interpreter) complexPair(m operand, e int) (re, im uint64) {
	if m.kind == 'l' {
		e = m.index
	}
	return s.lane(m.reg, 2*e, m.size), s.lane(m.reg, 2*e+1, m.size)
}

// fcmla is FCMLA: Vd plus the product of the complex numbers of Vn with
// those of Vm rotated by rot times 90 degrees, of which it takes the parts
// that the real part of Vn's multiplies (rot 0 and 2) or its imaginary
// part does (1 and 3).
func (s *Interpreter) fcmla(d, n, m operand, rot uint64) {
	f := format(d.size)
	var out [16]byte
	for e := range d.count / 2 {
		mr, mi := s.complexPair(m, e)
		nr, ni := s.complexPair(n, e)
		var e1, e2, e3, e4 uint64
		switch rot {
		case 0:
			e1, e2, e3, e4 = mr, nr, mi, nr
		case 1:
			e1, e2, e3, e4 = s.fpNeg(f, mi), ni, mr, ni
		case 2:
			e1, e2, e3, e4 = s.fpNeg(f, mr), nr, s.fpNeg(f, mi), nr
		default:
			e1, e2, e3, e4 = mi, ni, s.fpNeg(f, mr), ni
		}
		re, _ := s.fpLane("FMADD", d, n, n, e2, e1, s.lane(d.reg, 2*e, d.size), 0, 0)
		im, _ := s.fpLane("FMADD", d, n, n, e4, e3, s.lane(d.reg, 2*e+1, d.size), 0, 0)
		writeLane(out[2*e*d.size:][:d.size], re)
		writeLane(out[(2*e+1)*d.size:][:d.size], im)
	}
	s.r.v[d.reg] = out
}

// fcadd is FCADD: the complex numbers of Vn plus those of Vm rotated by 90
// degrees (rot 0) or 270 degrees (rot 1).
func (s *Interpreter) fcadd(d, n, m operand, rot uint64) {
	f := format(d.size)
	var out [16]byte
	for e := range d.count / 2 {
		nr, ni := s.complexPair(n, e)
		mr, mi := s.complexPair(m, e)
		e2, e4 := s.fpNeg(f, mi), mr
		if rot != 0 {
			e2, e4 = mi, s.fpNeg(f, mr)
		}
		re, _ := s.fpLane("FADD", d, n, n, nr, e2, 0, 0, 0)
		im, _ := s.fpLane("FADD", d, n, n, ni, e4, 0, 0, 0)
		writeLane(out[2*e*d.size:][:d.size], re)
		writeLane(out[(2*e+1)*d.size:][:d.size], im)
	}
	s.r.v[d.reg] = out
}
