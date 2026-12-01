package x64

import x "golang.org/x/arch/x86/x86asm"

// Load a destination that will be written back. Resolve write permissions
// before computing any result or flag. R9 then stays valid through writeBack.
func (a *armAsm) updateOperand(i *x.Inst, n int) bool {
	if m, ok := i.Args[0].(x.Mem); ok {
		if !a.address(m, i.AddrSize, true) {
			return false
		}
		a.lookup(n, true)
		a.load(n, lhs, hostReg, 0)
		return true
	}
	return a.operand(i, i.Args[0], n, lhs)
}
func (a *armAsm) writeBack(dst x.Arg, n int) bool {
	if r, ok := dst.(x.Reg); ok {
		return a.writeReg(r, result)
	}
	a.store(n, result, hostReg, 0)
	return true
}
func (a *armAsm) parity() {
	a.rr(0xca401000, tmp, result, result) // Fold the low byte, then invert odd parity.
	a.rr(0xca400800, tmp, tmp, tmp)
	a.rr(0xca600400, tmp, tmp, tmp)
	a.insert(flagsReg, tmp, 2, 1)
}

func (a *armAsm) shift(i *x.Inst, n int) bool {
	if n != 4 && n != 8 {
		return false
	}
	dst, count := i.Args[0], i.Args[1]
	width := uint32(n * 8)
	sf := uint32(n/8) << 31
	imm, constant := count.(x.Imm)
	k := uint32(imm) & (width - 1)
	_, mem := dst.(x.Mem)
	if mem && (!constant || k == 0) {
		return false
	}
	if constant && k == 0 {
		return true
	}
	if !a.updateOperand(i, n) {
		return false
	}
	skip := -1
	if !constant {
		if !a.operand(i, count, 1, rhs) {
			return false
		}
		a.bits(rhs, rhs, 0, uint32(5+n/8))
		skip = len(a.words)
		a.emit(0x34000000 | rhs) // CBZ Wcount, done
	}
	rotate := i.Op == x.ROL || i.Op == x.ROR
	if constant {
		bitfield := sf | sf>>9 | 0x53000000 // UBFM, including the 64-bit N bit
		switch i.Op {
		case x.SHL:
			a.emit(bitfield | (width-k)<<16 | (width-1-k)<<10 | lhs<<5 | result)
		case x.SAR, x.SHR:
			if i.Op == x.SAR {
				bitfield &^= 1 << 30
			}
			a.emit(bitfield | k<<16 | (width-1)<<10 | lhs<<5 | result)
		default:
			rot := k
			if i.Op == x.ROL {
				rot = width - k
			}
			a.emit(sf | sf>>9 | 0x13800000 | lhs<<16 | rot<<10 | lhs<<5 | result) // EXTR
		}
	} else {
		op := uint32(0x1ac02000)
		switch i.Op {
		case x.SHR:
			op |= 1 << 10
		case x.SAR:
			op |= 2 << 10
		case x.ROL, x.ROR:
			op |= 3 << 10
		}
		amount := uint32(rhs)
		if i.Op == x.ROL {
			a.rr(0xcb000000, aux, 31, rhs)
			amount = aux
		}
		a.rr(sf|op, result, lhs, amount)
	}
	a.writeBack(dst, n)
	a.loadFlags()
	// Carry is the last bit shifted out.
	switch {
	case i.Op == x.ROL:
		a.bits(aux, result, 0, 1)
	case i.Op == x.ROR:
		a.bits(aux, result, width-1, 1)
	case constant && i.Op == x.SHL:
		a.bits(aux, lhs, width-k, 1)
	case constant:
		a.bits(aux, lhs, k-1, 1)
	default:
		if i.Op == x.SHL {
			a.rr(0xcb000000, tmp, 31, rhs)
		} else {
			a.addConst(tmp, rhs, -1)
		}
		a.rr(0x1ac02400|sf, aux, lhs, tmp)
	}
	a.insert(flagsReg, aux, 0, 1)
	if !constant || k == 1 {
		switch i.Op {
		case x.SHL, x.ROL:
			a.bits(tmp, result, width-1, 1)
			a.rr(0xca000000, tmp, tmp, aux)
		case x.SHR:
			a.bits(tmp, lhs, width-1, 1)
		case x.ROR:
			a.bits(tmp, result, width-2, 2)
			a.rr(0xca400400, tmp, tmp, tmp)
		case x.SAR:
			a.imm(tmp, 0)
		}
		if !constant {
			a.emit(0xf100041f | rhs<<5)       // CMP count,#1
			a.emit(0x9a9f0000 | tmp<<5 | tmp) // CSEL tmp,tmp,XZR,EQ
		}
		a.insert(flagsReg, tmp, 11, 1)
	} else {
		a.insert(flagsReg, 31, 11, 1)
	}
	if !rotate {
		a.rr(sf|0x6a000000, 31, result, result)
		a.cset(tmp, 0)
		a.insert(flagsReg, tmp, 6, 1)
		a.cset(tmp, 4)
		a.insert(flagsReg, tmp, 7, 1)
		a.parity()
	}
	a.saveFlags()
	if skip >= 0 {
		a.words[skip] |= uint32(len(a.words)-skip) << 5
	}
	return true
}

func (a *armAsm) multiply(i *x.Inst, n int) bool {
	if n != 4 && n != 8 {
		return false
	}
	dst, src := i.Args[0], i.Args[1]
	one := src == nil
	first, second := dst, src
	if one {
		first, second = acc(n), dst
	} else if i.Args[2] != nil {
		first, second = src, i.Args[2]
	}
	if !a.operand(i, first, n, lhs) || !a.operand(i, second, n, rhs) {
		return false
	}
	signed := i.Op == x.IMUL
	if n == 8 {
		a.emit(0x9b037c44)         // MUL X4,X2,X3
		high := uint32(0x9bc37c46) // UMULH X6,X2,X3
		if signed {
			high = 0x9b437c46
		}
		a.emit(high)
	} else {
		mul := uint32(0x9ba37c44) // UMULL X4,W2,W3
		if signed {
			mul = 0x9b237c44
		}
		a.emit(mul)
		a.bits(tmp, result, 32, 32)
	}
	if one {
		a.writeReg(acc(n), result)
		a.writeReg(high(n), tmp)
	} else if r, ok := dst.(x.Reg); !ok || !a.writeReg(r, result) {
		return false
	}
	sign := uint32(31)
	if signed {
		// All high bits must equal the sign bit of the low product.
		a.emit((uint32(n/8) << 31) | (uint32(n/8) << 22) | 0x13000000 | uint32(n*8-1)<<16 | uint32(n*8-1)<<10 | result<<5 | aux)
		sign = aux
	}
	a.rr(0x6b000000|uint32(n/8)<<31, 31, tmp, sign)
	a.cset(tmp, 1)
	a.loadFlags()
	a.insert(flagsReg, tmp, 0, 1)
	a.insert(flagsReg, tmp, 11, 1)
	a.saveFlags()
	return true
}

// BSF/BSR preserve their destination on zero, as the interpreter does.
// TZCNT/LZCNT reuse those encodings when their feature bit is disabled.
func (a *armAsm) scan(i *x.Inst, n int) bool {
	if n != 4 && n != 8 {
		return false
	}
	r, ok := i.Args[0].(x.Reg)
	if !ok || !a.operand(i, i.Args[1], n, lhs) {
		return false
	}
	sf := uint32(n/8) << 31
	count := i.Op == x.TZCNT && a.isa&isaBMI1 != 0 || i.Op == x.LZCNT && a.isa&isaLZCNT != 0
	reverse := i.Op == x.BSF || i.Op == x.TZCNT
	src := uint32(lhs)
	if reverse {
		a.emit(sf | 0x5ac00000 | lhs<<5 | tmp)
		src = tmp
	}
	a.emit(sf | 0x5ac01000 | src<<5 | result) // CLZ
	a.loadFlags()
	a.rr(sf|0x6a000000, 31, lhs, lhs)
	a.cset(tmp, 0)
	if count {
		a.imm(aux, arithmeticFlags)
		a.rr(0x8a200000, flagsReg, flagsReg, aux)
		a.insert(flagsReg, tmp, 0, 1)
		a.rr(sf|0x6a000000, 31, result, result)
		a.cset(tmp, 0)
		a.insert(flagsReg, tmp, 6, 1)
		a.saveFlags()
		return a.writeReg(r, result)
	}
	a.insert(flagsReg, tmp, 6, 1)
	a.saveFlags()
	skip := len(a.words)
	a.emit(0x54000000) // EQ: preserve the whole destination (also for r32)
	if !reverse {
		a.imm(tmp, uint64(n*8-1))
		a.rr(0xcb000000, result, tmp, result)
	}
	a.writeReg(r, result)
	a.words[skip] |= uint32(len(a.words)-skip) << 5
	return true
}
