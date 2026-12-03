//go:build amd64 || arm64

package a64

import (
	"hash/crc32"
	"math/bits"
)

// execute runs instruction word i. It returns false if i is not allocated,
// or is an instruction that user code may not run or that the guest's
// features do not include; then nothing has changed. Otherwise s.event says
// how it ended.
func (s *Interpreter) execute(i uint32) bool {
	switch op0 := i >> 25 & 15; {
	case op0&14 == 8: // 100x
		return s.dpImmediate(i)
	case op0&14 == 10: // 101x
		return s.branchSystem(i)
	case op0&5 == 4: // x1x0
		return s.loadStore(i)
	case op0&7 == 5: // x101
		return s.dpRegister(i)
	case op0&7 == 7: // x111
		return s.simdFP(i)
	}
	// Reserved, SME, SVE and unallocated: UDF among them.
	return false
}

// Fields that many encodings share.
func rd(i uint32) uint32 { return i & 31 }
func rn(i uint32) uint32 { return i >> 5 & 31 }
func rm(i uint32) uint32 { return i >> 16 & 31 }
func ra(i uint32) uint32 { return i >> 10 & 31 }

// sext is the low n bits of v, sign-extended.
func sextend(v uint64, n uint) uint64 { return uint64(int64(v<<(64-n)) >> (64 - n)) }

// width is the register size that sf selects, in bits.
func width(sf uint32) uint32 { return 32 << sf }

// ones is a value of n one bits, n at most 64.
func ones(n uint32) uint64 {
	if n >= 64 {
		return ^uint64(0)
	}
	return 1<<n - 1
}

// ror rotates the low w bits of v right by n.
func ror(v uint64, n, w uint32) uint64 {
	n %= w
	if n == 0 {
		return v & ones(w)
	}
	return (v>>n | v<<(w-n)) & ones(w)
}

// replicate repeats the low e bits of v across w bits.
func replicate(v uint64, e, w uint32) uint64 {
	v &= ones(e)
	for e < w {
		v |= v << e
		e *= 2
	}
	return v & ones(w)
}

// decodeBitMasks is DecodeBitMasks of the Arm ARM: the mask of a logical
// immediate (wmask) and the mask of a bitfield's destination (tmask), for a
// register of w bits. ok is false for a reserved value. A logical
// immediate may not be all ones.
func decodeBitMasks(n, imms, immr uint32, logical bool, w uint32) (wmask, tmask uint64, ok bool) {
	length := 31 - bits.LeadingZeros32(n<<6|^imms&63)
	if length < 1 {
		return 0, 0, false
	}
	levels := uint32(1)<<length - 1
	if logical && imms&levels == levels {
		return 0, 0, false
	}
	esize := uint32(1) << length
	if esize > w {
		return 0, 0, false
	}
	sv, rv := imms&levels, immr&levels
	d := (sv - rv) & levels
	welem := ror(ones(sv+1), rv, esize)
	return replicate(welem, esize, w), replicate(ones(d+1), esize, w), true
}

// addCarry is AddWithCarry for w bits, with NZCV of the result.
func addCarry(x, y, carry uint64, w uint32) (uint64, uint32) {
	var r, c, v uint64
	if w == 64 {
		r, c = bits.Add64(x, y, carry)
		v = ((x ^ r) & (y ^ r)) >> 63
	} else {
		x, y = uint64(uint32(x)), uint64(uint32(y))
		sum := x + y + carry
		r, c = uint64(uint32(sum)), sum>>32
		v = ((x ^ r) & (y ^ r)) >> 31 & 1
	}
	return r, nzcv(r, w) | uint32(c)<<29 | uint32(v)<<28
}

// nzcv is N and Z of a result of w bits, with C and V clear.
func nzcv(r uint64, w uint32) uint32 {
	f := uint32(r>>(w-1)&1) << 31
	if r&ones(w) == 0 {
		f |= flagZ
	}
	return f
}

func (s *Interpreter) carry() uint64 { return uint64(s.r.flags >> 29 & 1) }

// dpImmediate runs data processing with an immediate.
func (s *Interpreter) dpImmediate(i uint32) bool {
	sf := i >> 31
	w := width(sf)
	switch i >> 23 & 7 {
	case 0, 1: // ADR, ADRP
		imm := sextend(uint64(i>>5&0x7ffff<<2|i>>29&3), 21)
		if i>>31 == 0 {
			s.setX(rd(i), s.pc+imm)
		} else {
			s.setX(rd(i), s.pc&^0xfff+imm<<12)
		}
	case 2: // ADD, ADDS, SUB, SUBS (immediate)
		imm := uint64(i >> 10 & 0xfff)
		if i>>22&1 != 0 {
			imm <<= 12
		}
		s.addSub(i, s.xsp(rn(i)), imm, w, true)
	case 4: // AND, ORR, EOR, ANDS (immediate)
		if sf == 0 && i>>22&1 != 0 {
			return false
		}
		imm, _, ok := decodeBitMasks(i>>22&1, i>>10&63, i>>16&63, true, w)
		if !ok {
			return false
		}
		s.logical(i, s.reg(rn(i), sf), imm, w, true)
	case 5: // MOVN, MOVZ, MOVK
		opc, hw := i>>29&3, i>>21&3
		if opc == 1 || sf == 0 && hw >= 2 {
			return false
		}
		shift := 16 * hw
		imm := uint64(i>>5&0xffff) << shift
		switch opc {
		case 0:
			s.setReg(rd(i), sf, ^imm)
		case 2:
			s.setReg(rd(i), sf, imm)
		case 3:
			s.setReg(rd(i), sf, s.x(rd(i))&^(0xffff<<shift)|imm)
		}
	case 6: // SBFM, BFM, UBFM
		opc, n, immr, imms := i>>29&3, i>>22&1, i>>16&63, i>>10&63
		if opc == 3 || n != sf || sf == 0 && (immr|imms)&32 != 0 {
			return false
		}
		wmask, tmask, ok := decodeBitMasks(n, imms, immr, false, w)
		if !ok {
			return false
		}
		src := s.reg(rn(i), sf)
		bot := ror(src, immr, w) & wmask
		var r uint64
		switch opc {
		case 0: // SBFM
			top := -(src >> imms & 1) & ones(w)
			r = top&^tmask | bot&tmask
		case 1: // BFM
			dst := s.reg(rd(i), sf)
			bot = dst&^wmask | bot
			r = dst&^tmask | bot&tmask
		case 2: // UBFM
			r = bot & tmask
		}
		s.setReg(rd(i), sf, r)
	case 7: // EXTR
		if i>>29&3 != 0 || i>>21&1 != 0 || i>>22&1 != sf || sf == 0 && i>>15&1 != 0 {
			return false
		}
		lsb := i >> 10 & 63
		hi, lo := s.reg(rn(i), sf), s.reg(rm(i), sf)
		r := lo >> lsb
		if lsb != 0 {
			r |= hi << (w - lsb)
		}
		s.setReg(rd(i), sf, r)
	default: // with tags, which needs FEAT_MTE
		return false
	}
	return true
}

// addSub adds y to x or subtracts it, as bit 30 of i says, sets the flags
// if bit 29 does, and writes Rd: SP if sp says that it may be and the flags
// are not set.
func (s *Interpreter) addSub(i uint32, x, y uint64, w uint32, sp bool) {
	carry := uint64(0)
	if i>>30&1 != 0 {
		y, carry = ^y, 1
	}
	r, flags := addCarry(x, y, carry, w)
	if i>>29&1 != 0 {
		s.r.flags = flags
		sp = false
	}
	if w == 32 {
		r = uint64(uint32(r))
	}
	if sp {
		s.setXSP(rd(i), r)
	} else {
		s.setX(rd(i), r)
	}
}

// logical runs AND, ORR, EOR or ANDS, as bits 30 and 29 say. With an
// immediate, Rd may be SP but for ANDS.
func (s *Interpreter) logical(i uint32, x, y uint64, w uint32, sp bool) {
	var r uint64
	switch i >> 29 & 3 {
	case 0, 3:
		r = x & y
	case 1:
		r = x | y
	case 2:
		r = x ^ y
	}
	r &= ones(w)
	if i>>29&3 == 3 {
		s.r.flags = nzcv(r, w)
		sp = false
	}
	if sp {
		s.setXSP(rd(i), r)
	} else {
		s.setX(rd(i), r)
	}
}

// shifted is register m shifted as shift (LSL, LSR, ASR, ROR) says, by
// amount, in w bits.
func shifted(v uint64, shift, amount, w uint32) uint64 {
	v &= ones(w)
	switch shift {
	case 0:
		return v << amount & ones(w)
	case 1:
		return v >> amount
	case 2:
		return asr(v, amount, w)
	}
	return ror(v, amount, w)
}

// asr is an arithmetic shift right of a value of w bits.
func asr(v uint64, n, w uint32) uint64 {
	return uint64(int64(sextend(v, uint(w)))>>min(n, 63)) & ones(w)
}

// extended is register m extended as option says (UXTB to SXTX) and shifted
// left by up to four.
func (s *Interpreter) extended(m, option, shift uint32) uint64 {
	v := s.x(m)
	size := uint(8 << (option & 3))
	if size < 64 {
		if option&4 != 0 {
			v = sextend(v, size)
		} else {
			v &= 1<<size - 1
		}
	}
	return v << shift
}

// dpRegister runs data processing on registers.
func (s *Interpreter) dpRegister(i uint32) bool {
	sf := i >> 31
	w := width(sf)
	if i>>28&1 == 0 {
		switch {
		case i>>24&1 == 0: // logical (shifted register)
			amount := i >> 10 & 63
			if sf == 0 && amount >= 32 {
				return false
			}
			y := shifted(s.reg(rm(i), sf), i>>22&3, amount, w)
			if i>>21&1 != 0 { // BIC, ORN, EON, BICS
				y = ^y & ones(w)
			}
			s.logical(i, s.reg(rn(i), sf), y, w, false)
		case i>>21&1 == 0: // add and subtract (shifted register)
			shift, amount := i>>22&3, i>>10&63
			if shift == 3 || sf == 0 && amount >= 32 {
				return false
			}
			s.addSub(i, s.reg(rn(i), sf), shifted(s.reg(rm(i), sf), shift, amount, w), w, false)
		default: // add and subtract (extended register)
			amount := i >> 10 & 7
			if i>>22&3 != 0 || amount > 4 {
				return false
			}
			s.addSub(i, s.xsp(rn(i)), s.extended(rm(i), i>>13&7, amount), w, true)
		}
		return true
	}
	switch op2 := i >> 21 & 15; {
	case op2 == 0:
		return s.carryFlags(i)
	case op2 == 2: // conditional compare
		if i>>10&1 != 0 || i>>4&1 != 0 || i>>29&1 == 0 {
			return false
		}
		if !s.holds(i >> 12 & 15) {
			s.r.flags = (i & 15) << 28
			return true
		}
		y := uint64(i >> 16 & 31) // the immediate
		if i>>11&1 == 0 {
			y = s.reg(rm(i), sf)
		}
		x := s.reg(rn(i), sf)
		if i>>30&1 != 0 { // CCMP
			_, s.r.flags = addCarry(x, ^y, 1, w)
		} else { // CCMN
			_, s.r.flags = addCarry(x, y, 0, w)
		}
	case op2 == 4: // conditional select
		op := i >> 10 & 3
		if i>>29&1 != 0 || op > 1 {
			return false
		}
		var r uint64
		if s.holds(i >> 12 & 15) {
			r = s.reg(rn(i), sf)
		} else {
			r = s.reg(rm(i), sf)
			if i>>30&1 != 0 {
				r = ^r
			}
			r += uint64(op)
		}
		s.setReg(rd(i), sf, r)
	case op2 == 6:
		if i>>30&1 != 0 {
			return s.dpOneSource(i)
		}
		return s.dpTwoSource(i)
	case op2&8 != 0:
		return s.dpThreeSource(i)
	default:
		return false
	}
	return true
}

// carryFlags runs ADC, ADCS, SBC, SBCS, and FEAT_FlagM's RMIF, SETF8 and
// SETF16.
func (s *Interpreter) carryFlags(i uint32) bool {
	sf := i >> 31
	w := width(sf)
	switch op3 := i >> 10 & 63; {
	case op3 == 0: // ADC, ADCS, SBC, SBCS
		y := s.reg(rm(i), sf)
		if i>>30&1 != 0 {
			y = ^y
		}
		r, flags := addCarry(s.reg(rn(i), sf), y, s.carry(), w)
		if i>>29&1 != 0 {
			s.r.flags = flags
		}
		s.setReg(rd(i), sf, r)
	case op3&31 == 1: // RMIF
		if i&0xffe07c10 != 0xba000400 || !s.has(isaFlagM) {
			return false
		}
		v := uint32(ror(s.x(rn(i)), i>>15&63, 64)) & 15
		m := (i & 15) << 28
		s.r.flags = s.r.flags&^m | v<<28&m
	case op3&15 == 2: // SETF8, SETF16
		if i&0xffffbc1f != 0x3a00080d || !s.has(isaFlagM) {
			return false
		}
		top := uint32(7 + 8*(i>>14&1))
		x := s.x(rn(i))
		n := uint32(x >> top & 1)
		z := uint32(bit(x&ones(top+1) == 0))
		v := uint32(x>>(top+1)&1) ^ n
		s.r.flags = n<<31 | z<<30 | s.r.flags&flagC | v<<28
	default:
		return false
	}
	return true
}

var (
	crcIEEE       = crc32.MakeTable(crc32.IEEE)
	crcCastagnoli = crc32.MakeTable(crc32.Castagnoli)
)

// dpTwoSource runs UDIV, SDIV, the variable shifts, CRC32 and PACGA.
func (s *Interpreter) dpTwoSource(i uint32) bool {
	sf := i >> 31
	w := width(sf)
	if i>>29&1 != 0 {
		return false // SUBPS
	}
	x, y := s.reg(rn(i), sf), s.reg(rm(i), sf)
	var r uint64
	switch op := i >> 10 & 63; op {
	case 2: // UDIV
		if y != 0 {
			r = x / y
		}
	case 3: // SDIV
		if y != 0 {
			a, b := int64(sextend(x, uint(w))), int64(sextend(y, uint(w)))
			if b == -1 {
				r = uint64(-a) // the most negative number stays as it is
			} else {
				r = uint64(a / b)
			}
		}
	case 8, 9, 10, 11: // LSLV, LSRV, ASRV, RORV
		r = shifted(x, op&3, uint32(y)%w, w)
	case 16, 17, 18, 19, 20, 21, 22, 23: // CRC32, CRC32C
		size := 1 << (op & 3)
		if !s.has(isaCRC32) || (size == 8) != (sf == 1) {
			return false
		}
		tab := crcIEEE
		if op&4 != 0 {
			tab = crcCastagnoli
		}
		var b [8]byte
		le.PutUint64(b[:], s.x(rm(i)))
		r = uint64(^crc32.Update(^uint32(s.x(rn(i))), tab, b[:size]))
		s.setW(rd(i), r)
		return true
	case 12: // PACGA: the code, zero, in the upper half
		if sf == 0 || !s.has(isaPAuth) {
			return false
		}
		r = 0
	default:
		return false
	}
	s.setReg(rd(i), sf, r)
	return true
}

// dpOneSource runs RBIT, REV16, REV32, REV, CLZ, CLS and the data forms of
// pointer authentication.
func (s *Interpreter) dpOneSource(i uint32) bool {
	sf := i >> 31
	if i>>29&1 != 0 {
		return false
	}
	switch i >> 16 & 31 {
	case 0:
	case 1:
		return s.pauthData(i)
	default:
		return false
	}
	x := s.reg(rn(i), sf)
	var r uint64
	switch op := i >> 10 & 63; {
	case op == 0: // RBIT
		r = bits.Reverse64(x)
		if sf == 0 {
			r >>= 32
		}
	case op == 1: // REV16
		r = (x&0x00ff00ff00ff00ff)<<8 | x>>8&0x00ff00ff00ff00ff
	case op == 2 && sf == 1: // REV32
		r = bits.ReverseBytes64(x)
		r = r<<32 | r>>32
	case op == 2 || op == 3 && sf == 1: // REV
		if sf == 0 {
			r = uint64(bits.ReverseBytes32(uint32(x)))
		} else {
			r = bits.ReverseBytes64(x)
		}
	case op == 4: // CLZ
		r = uint64(bits.LeadingZeros64(x)) - uint64(64-width(sf))
	case op == 5: // CLS
		w := width(sf)
		sign := -(x >> (w - 1) & 1)
		r = uint64(bits.LeadingZeros64((x^sign)&ones(w))) - uint64(64-w) - 1
	default:
		return false
	}
	s.setReg(rd(i), sf, r)
	return true
}

// dpThreeSource runs MADD, MSUB, the long multiplications and SMULH and
// UMULH.
func (s *Interpreter) dpThreeSource(i uint32) bool {
	sf := i >> 31
	op54, op31, o0 := i>>29&3, i>>21&7, i>>15&1
	if op54 != 0 || sf == 0 && op31 != 0 {
		return false
	}
	switch op31 {
	case 0: // MADD, MSUB
		p := s.reg(rn(i), sf) * s.reg(rm(i), sf)
		if o0 != 0 {
			p = -p
		}
		s.setReg(rd(i), sf, s.reg(ra(i), sf)+p)
	case 1, 5: // SMADDL, SMSUBL, UMADDL, UMSUBL
		x, y := s.w(rn(i)), s.w(rm(i))
		if op31 == 1 {
			x, y = sextend(x, 32), sextend(y, 32)
		}
		p := x * y
		if o0 != 0 {
			p = -p
		}
		s.setX(rd(i), s.x(ra(i))+p)
	case 2, 6: // SMULH, UMULH
		if o0 != 0 {
			return false
		}
		x, y := s.x(rn(i)), s.x(rm(i))
		hi, _ := bits.Mul64(x, y)
		if op31 == 2 { // the signed product's high half
			hi -= x>>63*y + y>>63*x
		}
		s.setX(rd(i), hi)
	default:
		return false
	}
	return true
}
