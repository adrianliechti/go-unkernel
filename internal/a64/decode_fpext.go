//go:build amd64 || arm64

package a64

// The floating-point extensions of ARMv8.2 to ARMv8.6 that x/arch does not
// decode: half precision, the widening multiplications of half precision,
// complex numbers, BFloat16, the JavaScript conversion and the rounding to
// 32-bit and 64-bit integers. decodeExtension gives them the same form as
// decodeVector gives the rest, together with the guest features they need.

// fpcrFZ16 is FPCR.FZ16: denormal numbers of half precision are zero.
const fpcrFZ16 = 1 << 19

// scalarV is a V register as a scalar of size bytes.
func scalarV(r uint32, size int) operand {
	return operand{kind: 'v', reg: r, size: size, count: 1}
}

// lanesV is a V register as a vector of 64 bits (q 0) or 128 bits (q 1)
// with elements of size bytes.
func lanesV(r uint32, size int, q uint32) operand {
	return operand{kind: 'v', reg: r, size: size, count: int(8 << q / uint32(size))}
}

// elemV is one element of a V register.
func elemV(r uint32, size, index int) operand {
	return operand{kind: 'l', reg: r, size: size, count: 1, index: index}
}

// generalReg is W (sf 0) or X (sf 1).
func generalReg(r, sf uint32) operand {
	return operand{kind: 'x', reg: r, size: 4 << sf, count: 1}
}

func immediate(v uint64) operand { return operand{kind: 'i', imm: v, count: 1} }

// halfImm expands the 8-bit immediate of FMOV to half precision.
func halfImm(imm8 uint32) uint64 {
	sign, b6, low := uint64(imm8>>7), uint64(imm8>>6&1), uint64(imm8&0x3f)
	return sign<<15 | (b6^1)<<14 | b6*3<<12 | low<<6
}

// The names of the forms that decodeExtension picks by a field. They are
// tables of the package, not of the function, and pick takes the place of
// an array of two: Go 1.26 on arm64 can give a local array's stack slot to
// a temporary of the call that reads an element of it, before the read
// (its merging of stack slots, cmd/compile -d=mergelocals).
var (
	fp16OneSource   = [16]string{0: "FMOV", 1: "FABS", 2: "FNEG", 3: "FSQRT", 8: "FRINTN", 9: "FRINTP", 10: "FRINTM", 11: "FRINTZ", 12: "FRINTA", 14: "FRINTX", 15: "FRINTI"}
	fp16TwoSource   = [...]string{"FMUL", "FDIV", "FADD", "FSUB", "FMAX", "FMIN", "FMAXNM", "FMINNM", "FNMUL"}
	fp16ThreeSource = [...]string{"FMADD", "FMSUB", "FNMADD", "FNMSUB"}
	frintScalar     = [...]string{"FRINT32Z", "FRINT32X", "FRINT64Z", "FRINT64X"}
	frintVector     = [...]string{"FRINT32Z", "FRINT64Z", "FRINT32X", "FRINT64X"}
)

// pick is a when k is 0 and b when it is 1.
func pick(k uint32, a, b string) string {
	if k == 0 {
		return a
	}
	return b
}

// decodeExtension decodes an instruction of the extensions, and gives one
// without a name for any other word, allocated or not.
func decodeExtension(i uint32) (v vectorOp) {
	v.word = i
	rd, rn, rm := i&31, i>>5&31, i>>16&31
	q, u := i>>30&1, i>>29&1
	op := func(need uint64, name string, args ...operand) vectorOp {
		v.name, v.need = name, need
		copy(v.args[:], args)
		return v
	}
	h := func(r uint32) operand { return scalarV(r, 2) }
	hv := func(r uint32) operand { return lanesV(r, 2, q) }
	// The halves that FMLAL and its kin read: half of a vector.
	hh := func(r uint32) operand { return operand{kind: 'v', reg: r, size: 2, count: 2 << q} }
	// The index of an element of 16 bits: H:L:M, with M the top bit of
	// a register field of four bits.
	hlm := int(i>>11&1<<2 | i>>21&1<<1 | i>>20&1)
	switch {
	// Scalar floating point of half precision: ftype 11.
	case i&0xffe07c00 == 0x1ee04000: // one source
		if c := i >> 15 & 0x3f; c < 16 && fp16OneSource[c] != "" {
			return op(isaFP16, fp16OneSource[c], h(rd), h(rn))
		}
	case i&0xffe0fc07 == 0x1ee02000: // fcmp, fcmpe
		name := "FCMP"
		if i&16 != 0 {
			name = "FCMPE"
		}
		if i&8 == 0 {
			return op(isaFP16, name, h(rn), h(rm))
		}
		if rm == 0 {
			return op(isaFP16, name, h(rn), immediate(0))
		}
	case i&0xffe01fe0 == 0x1ee01000: // fmov of a constant
		return op(isaFP16, "FMOV", h(rd), immediate(halfImm(i>>13&0xff)))
	case i&0xffe00c00 == 0x1ee00400: // fccmp, fccmpe
		name := "FCCMP"
		if i&16 != 0 {
			name = "FCCMPE"
		}
		return op(isaFP16, name, h(rn), h(rm))
	case i&0xffe00c00 == 0x1ee00800: // two sources
		if c := i >> 12 & 15; c < uint32(len(fp16TwoSource)) {
			return op(isaFP16, fp16TwoSource[c], h(rd), h(rn), h(rm))
		}
	case i&0xffe00c00 == 0x1ee00c00:
		return op(isaFP16, "FCSEL", h(rd), h(rn), h(rm))
	case i&0xffc00000 == 0x1fc00000: // three sources
		return op(isaFP16, fp16ThreeSource[i>>20&2|i>>15&1], h(rd), h(rn), h(rm), h(i>>10&31))
	case i&0x7fe0fc00 == 0x1ee00000: // between half precision and a general register
		sf := i >> 31
		rmode, c := i>>19&3, i>>16&7
		switch {
		case c < 2:
			return op(isaFP16, "FCVT"+"NPMZ"[rmode:rmode+1]+"SU"[c:c+1], generalReg(rd, sf), h(rn))
		case rmode != 0:
		case c == 2:
			return op(isaFP16, "SCVTF", h(rd), generalReg(rn, sf))
		case c == 3:
			return op(isaFP16, "UCVTF", h(rd), generalReg(rn, sf))
		case c < 6:
			return op(isaFP16, "FCVTA"+"SU"[c&1:c&1+1], generalReg(rd, sf), h(rn))
		case c == 6:
			return op(isaFP16, "FMOV", generalReg(rd, sf), h(rn))
		default:
			return op(isaFP16, "FMOV", h(rd), generalReg(rn, sf))
		}
	case i&0x7fe00000 == 0x1ec00000: // between half precision and fixed point
		sf, scale := i>>31, i>>10&63
		if sf == 0 && scale < 32 {
			break
		}
		fbits := immediate(uint64(64 - scale))
		switch i >> 16 & 31 { // rmode and opcode
		case 2:
			return op(isaFP16, "SCVTF", h(rd), generalReg(rn, sf), fbits)
		case 3:
			return op(isaFP16, "UCVTF", h(rd), generalReg(rn, sf), fbits)
		case 24:
			return op(isaFP16, "FCVTZS", generalReg(rd, sf), h(rn), fbits)
		case 25:
			return op(isaFP16, "FCVTZU", generalReg(rd, sf), h(rn), fbits)
		}
	case i&0xfffffc00 == 0x1e7e0000:
		return op(isaJSCVT, "FJCVTZS", generalReg(rd, 0), scalarV(rn, 8))
	case i&0xffbe7c00 == 0x1e284000: // frint32z, frint32x, frint64z, frint64x
		size := 4 << (i >> 22 & 1)
		return op(isaFRINTTS, frintScalar[i>>15&3], scalarV(rd, size), scalarV(rn, size))
	case i&0xfffffc00 == 0x1e634000:
		return op(isaBF16, "BFCVT", h(rd), scalarV(rn, 4))

	// AdvSIMD of half precision.
	case i&0x9f60c400 == 0x0e400400: // three registers of one kind
		names := [4][8]string{
			{"FMAXNM", "FMLA", "FADD", "FMULX", "FCMEQ", "", "FMAX", "FRECPS"},
			{"FMINNM", "FMLS", "FSUB", "", "", "", "FMIN", "FRSQRTS"},
			{"FMAXNMP", "", "FADDP", "FMUL", "FCMGE", "FACGE", "FMAXP", "FDIV"},
			{"FMINNMP", "", "FABD", "", "FCMGT", "FACGT", "FMINP", ""},
		}
		if name := names[u<<1|i>>23&1][i>>11&7]; name != "" {
			return op(isaFP16, name, hv(rd), hv(rn), hv(rm))
		}
	case i&0xdf60c400 == 0x5e400400: // three scalar registers
		names := [4][8]string{
			{3: "FMULX", 4: "FCMEQ", 7: "FRECPS"},
			{7: "FRSQRTS"},
			{4: "FCMGE", 5: "FACGE"},
			{2: "FABD", 4: "FCMGT", 5: "FACGT"},
		}
		if name := names[u<<1|i>>23&1][i>>11&7]; name != "" {
			return op(isaFP16, name, h(rd), h(rn), h(rm))
		}
	case i&0x9f7e0c00 == 0x0e780800, i&0xdf7e0c00 == 0x5e780800: // two registers
		scalar := i>>28&1 != 0
		names := [4][32]string{
			{24: "FRINTN", 25: "FRINTM", 26: "FCVTNS", 27: "FCVTMS", 28: "FCVTAS", 29: "SCVTF"},
			{12: "FCMGT", 13: "FCMEQ", 14: "FCMLT", 15: "FABS", 24: "FRINTP", 25: "FRINTZ", 26: "FCVTPS", 27: "FCVTZS", 29: "FRECPE", 31: "FRECPX"},
			{24: "FRINTA", 25: "FRINTX", 26: "FCVTNU", 27: "FCVTMU", 28: "FCVTAU", 29: "UCVTF"},
			{12: "FCMGE", 13: "FCMLE", 15: "FNEG", 25: "FRINTI", 26: "FCVTPU", 27: "FCVTZU", 29: "FRSQRTE", 31: "FSQRT"},
		}
		c := i >> 12 & 31
		name := names[u<<1|i>>23&1][c]
		switch {
		case name == "":
		case scalar && (c == 15 || c == 24 || c == 25 || c == 31 && u == 1): // no scalar fabs, fneg, frint, fsqrt
		case !scalar && c == 31 && u == 0: // no vector frecpx
		case scalar && c >= 12 && c <= 14:
			return op(isaFP16, name, h(rd), h(rn), immediate(0))
		case scalar:
			return op(isaFP16, name, h(rd), h(rn))
		case c >= 12 && c <= 14:
			return op(isaFP16, name, hv(rd), hv(rn), immediate(0))
		default:
			return op(isaFP16, name, hv(rd), hv(rn))
		}
	case i&0xff7e0c00 == 0x5e300800: // pairs of a scalar
		pair := operand{kind: 'v', reg: rn, size: 2, count: 2}
		switch c, a := i>>12&31, i>>23&1; {
		case c == 12:
			return op(isaFP16, pick(a, "FMAXNMP", "FMINNMP"), h(rd), pair)
		case c == 13 && a == 0:
			return op(isaFP16, "FADDP", h(rd), pair)
		case c == 15:
			return op(isaFP16, pick(a, "FMAXP", "FMINP"), h(rd), pair)
		}
	case i&0xbf7e0c00 == 0x0e300800: // across the elements
		switch c, a := i>>12&31, i>>23&1; c {
		case 12:
			return op(isaFP16, pick(a, "FMAXNMV", "FMINNMV"), h(rd), hv(rn))
		case 15:
			return op(isaFP16, pick(a, "FMAXV", "FMINV"), h(rd), hv(rn))
		}
	case i&0xdf000400 == 0x5f000000 && i>>22&3 == 0: // by an element, scalar
		switch c := i >> 12 & 15; {
		case c == 1 && u == 0, c == 5 && u == 0, c == 9:
			name := map[uint32]string{1: "FMLA", 5: "FMLS", 9: "FMUL", 25: "FMULX"}[u<<4|c]
			return op(isaFP16, name, h(rd), h(rn), elemV(rm&15, 2, hlm))
		}
	case i&0x9f000400 == 0x0f000000: // by an element
		size, c := i>>22&3, i>>12&15
		hb, l := int(i>>11&1), int(i>>21&1)
		switch {
		case size == 0 && (c == 1 && u == 0 || c == 5 && u == 0 || c == 9):
			name := map[uint32]string{1: "FMLA", 5: "FMLS", 9: "FMUL", 25: "FMULX"}[u<<4|c]
			return op(isaFP16, name, hv(rd), hv(rn), elemV(rm&15, 2, hlm))
		case size == 2 && (u == 0 && (c == 0 || c == 4) || u == 1 && (c == 8 || c == 12)):
			name := map[uint32]string{0: "FMLAL", 4: "FMLSL", 8: "FMLAL2", 12: "FMLSL2"}[c]
			return op(isaFHM|isaFP16, name, lanesV(rd, 4, q), hh(rn), elemV(rm&15, 2, hlm))
		case u == 1 && c&9 == 1 && size == 1 && !(hb == 1 && q == 0): // fcmla of halves
			return op(isaFCMA|isaFP16, "FCMLA", hv(rd), hv(rn), elemV(rm, 2, hb<<1|l), immediate(uint64(c>>1&3)))
		case u == 1 && c&9 == 1 && size == 2 && l == 0 && q == 1:
			return op(isaFCMA, "FCMLA", lanesV(rd, 4, q), lanesV(rn, 4, q), elemV(rm, 4, hb), immediate(uint64(c>>1&3)))
		case u == 0 && c == 15 && size == 1: // the index is that of a pair
			return op(isaBF16, "BFDOT", lanesV(rd, 4, q), hv(rn), elemV(rm, 4, hb<<1|l))
		case u == 0 && c == 15 && size == 3:
			return op(isaBF16, pick(q, "BFMLALB", "BFMLALT"), lanesV(rd, 4, 1), lanesV(rn, 2, 1), elemV(rm&15, 2, hlm))
		}
	case i&0xbff8fc00 == 0x0f00fc00: // fmov of a constant to every element
		return op(isaFP16, "FMOV", hv(rd), immediate(halfImm(i>>16&7<<5|i>>5&31)))
	case i&0x9f800400 == 0x0f000400 && i>>20&7 == 1, i&0xdf800400 == 0x5f000400 && i>>20&7 == 1:
		// between half precision and fixed point, by an immediate
		d, n := hv(rd), hv(rn)
		if i>>28&1 != 0 {
			d, n = h(rd), h(rn)
		}
		fbits := immediate(uint64(16 - i>>16&15))
		switch i >> 11 & 31 {
		case 0x1c:
			return op(isaFP16, pick(u, "SCVTF", "UCVTF"), d, n, fbits)
		case 0x1f:
			return op(isaFP16, pick(u, "FCVTZS", "FCVTZU"), d, n, fbits)
		}

	// The other extensions of AdvSIMD.
	case i&0x9f208400 == 0x0e008400: // three registers, extension
		size, c := i>>22&3, i>>11&15
		need := uint64(isaFCMA)
		if size == 1 {
			need |= isaFP16
		}
		esize := 1 << size
		switch {
		case u == 1 && c&12 == 8 && size != 0 && !(size == 3 && q == 0):
			return op(need, "FCMLA", lanesV(rd, esize, q), lanesV(rn, esize, q), lanesV(rm, esize, q), immediate(uint64(c&3)))
		case u == 1 && c&13 == 12 && size != 0 && !(size == 3 && q == 0):
			return op(need, "FCADD", lanesV(rd, esize, q), lanesV(rn, esize, q), lanesV(rm, esize, q), immediate(uint64(c>>1&1)))
		case u == 1 && size == 1 && c == 15:
			return op(isaBF16, "BFDOT", lanesV(rd, 4, q), hv(rn), hv(rm))
		case u == 1 && size == 1 && c == 13 && q == 1:
			return op(isaBF16, "BFMMLA", lanesV(rd, 4, 1), hv(rn), hv(rm))
		case u == 1 && size == 3 && c == 15:
			return op(isaBF16, pick(q, "BFMLALB", "BFMLALT"), lanesV(rd, 4, 1), lanesV(rn, 2, 1), lanesV(rm, 2, 1))
		}
	case i&0xbf60fc00 == 0x0e20ec00: // fmlal, fmlsl
		return op(isaFHM|isaFP16, pick(i>>23&1, "FMLAL", "FMLSL"), lanesV(rd, 4, q), hh(rn), hh(rm))
	case i&0xbf60fc00 == 0x2e20cc00: // fmlal2, fmlsl2
		return op(isaFHM|isaFP16, pick(i>>23&1, "FMLAL2", "FMLSL2"), lanesV(rd, 4, q), hh(rn), hh(rm))
	case i&0xbffffc00 == 0x0ea16800:
		return op(isaBF16, pick(q, "BFCVTN", "BFCVTN2"), lanesV(rd, 2, q), lanesV(rn, 4, 1))
	case i&0x9fbfec00 == 0x0e21e800 && !(i>>22&1 == 1 && q == 0): // frint32z and its kin
		size := 4 << (i >> 22 & 1)
		return op(isaFRINTTS, frintVector[u<<1|i>>12&1], lanesV(rd, size, q), lanesV(rn, size, q))
	}
	return vectorOp{word: i}
}
