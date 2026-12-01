// SPDX-License-Identifier: GPL-2.0-or-later
//go:build amd64 || arm64

package a64

import (
	"math/big"
	"strings"
)

// FEAT_AFP, the alternate floating-point behaviour of ARMv8.7, adds three
// controls to FPCR. FIZ flushes denormal inputs to zero. AH changes what
// comes out at the edges: the NaN of two or three that is chosen, the sign
// of the default NaN, FABS and FNEG of a NaN, FMAX and FMIN of NaNs and of
// zeros, when a result is tiny and when FZ flushes it, and it keeps the
// estimates and Newton's steps from raising anything. NEP keeps the
// elements above a scalar result: they come from a source register.

// FPCR's controls of FEAT_AFP.
const (
	fpcrFIZ = 1 << 0
	fpcrAH  = 1 << 1
	fpcrNEP = 1 << 2
)

// defaultNaN is FPDefaultNaN: negative while AH is set.
func (s *Interpreter) defaultNaN(f fpFormat) uint64 {
	v := f.inf | f.quiet()
	if s.r.fpcr&fpcrAH != 0 {
		v |= f.sign
	}
	return v
}

// fpNeg and fpAbs are FPNeg and FPAbs: with AH set, a NaN keeps its sign.
func (s *Interpreter) fpNeg(f fpFormat, x uint64) uint64 {
	if s.r.fpcr&fpcrAH != 0 && f.nan(x) {
		return x
	}
	return x ^ f.sign
}

func (s *Interpreter) fpAbs(f fpFormat, x uint64) uint64 {
	if s.r.fpcr&fpcrAH != 0 && f.nan(x) {
		return x
	}
	return x &^ f.sign
}

// quietFP makes FPCR and FPSR what the estimates, Newton's steps and the
// conversion to BFloat16 have while AH is set: denormal numbers are zero
// (FIZ and FZ), rounding is to nearest and nothing is raised. The function
// it returns puts both back.
func (s *Interpreter) quietFP() func() {
	fpcr, fpsr := s.r.fpcr, s.r.fpsr
	s.r.fpcr = s.r.fpcr&^(3<<22) | fpcrFIZ | 1<<24
	return func() { s.r.fpcr, s.r.fpsr = fpcr, fpsr }
}

// tinyAfterRounding says whether num/den, which has exponent e below the
// normal range of f, is below it still once rounded to f's precision with
// an exponent of any size.
func tinyAfterRounding(f fpFormat, num, den *big.Int, e int, negative bool, mode uint32) bool {
	if e < -f.bias {
		return true // even rounding up by one place would not reach the normal range
	}
	var n2 big.Int
	n2.Lsh(num, uint(int(f.frac)-e))
	q, _ := roundQuotient(&n2, den, negative, mode)
	return q.BitLen() <= int(f.frac)+1
}

// processDenorms is FPProcessDenorms: with AH set, an operand of single or
// double precision that is a denormal number, which FIZ did not flush, is
// an Input Denormal exception, once an operation that has it as an operand
// gives anything but a NaN of an operand.
func (s *Interpreter) processDenorms(f fpFormat, xs ...uint64) {
	if s.r.fpcr&fpcrAH == 0 || f.frac == 10 {
		return
	}
	for _, x := range xs {
		if x&f.inf == 0 && x&^f.sign != 0 {
			s.r.fpsr |= fpDenormal
		}
	}
}

// fpMinMax is FPMax, FPMin, FPMaxNum and FPMinNum of two operands that
// FPUnpack has flushed. With AH set, FMAX and FMIN of a NaN are invalid and
// give the second operand, and of two zeros the second one; FMAXNM and
// FMINNM of two NaNs give the first.
func (s *Interpreter) fpMinMax(op string, f fpFormat, x, y uint64) uint64 {
	minimum := op[2] == 'I'
	ah := s.r.fpcr&fpcrAH != 0
	alt := ah
	if strings.HasSuffix(op, "NM") {
		alt = false
		quiet := func(v uint64) bool { return f.nan(v) && v&f.quiet() != 0 }
		if !(ah && f.nan(x) && f.nan(y)) {
			// A single quiet NaN is the infinity that the other wins against.
			inf := f.inf | f.sign
			if minimum {
				inf = f.inf
			}
			if quiet(x) && !quiet(y) {
				x = inf
			} else if !quiet(x) && quiet(y) {
				y = inf
			}
		}
	}
	zeros := x&^f.sign == 0 && y&^f.sign == 0
	switch {
	case alt && zeros && (x^y)&f.sign != 0:
		return y
	case alt && (f.nan(x) || f.nan(y)):
		s.r.fpsr |= fpInvalid
		return y
	}
	if nan := s.processNaN(f, x, y); nan != 0 {
		return nan
	}
	s.processDenorms(f, x, y)
	a, b := f.number(x, false), f.number(y, false)
	v := y
	if minimum && a < b || !minimum && a > b {
		v = x
	}
	switch {
	case zeros && minimum:
		return x | y
	case zeros:
		return x & y
	case v&f.inf == 0 && v&^f.sign != 0 && ah && !alt && s.flushes(f):
		// FPRound of a denormal number, which AH flushes after rounding.
		s.r.fpsr |= fpUnderflow | fpInexact
		return v & f.sign
	}
	return v
}

// mergeSource is the register that the elements above the result of a
// scalar floating-point instruction come from while FPCR.NEP is set: Va of
// FMADD and its kin, Vd of FMLA and FMLS by an element and of instructions
// of one operand, Vm of the comparisons of two registers and Vn of the
// others of two. Comparisons with zero, pairs, reductions, FMOV and FCSEL
// clear them as without NEP.
func (s *Interpreter) mergeSource(v *vectorOp) (uint32, bool) {
	d, n, m, a := v.args[0], v.args[1], v.args[2], v.args[3]
	op := v.name
	switch {
	case s.r.fpcr&fpcrNEP == 0 || d.kind != 'v' || d.count != 1 || d.size >= 16:
	case !strings.HasPrefix(op, "F") && !strings.HasSuffix(op, "CVTF") && op != "BFCVT":
	case op == "FMOV" || op == "FCSEL" || n.kind == 'v' && n.count > 1:
	case a.kind == 'v':
		return a.reg, true
	case op == "FMLA" || op == "FMLS":
		return d.reg, true
	case m.kind == 'v' && (strings.HasPrefix(op, "FAC") || strings.HasPrefix(op, "FCM")):
		return m.reg, true
	case m.kind == 'v' || m.kind == 'l':
		return n.reg, true
	case strings.HasPrefix(op, "FCM"): // with zero
	default:
		return d.reg, true
	}
	return 0, false
}
