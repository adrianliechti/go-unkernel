package x64

import (
	"unsafe"

	x "golang.org/x/arch/x86/x86asm"
)

func armWidth(i *x.Inst, arg x.Arg) int {
	if r, ok := arg.(x.Reg); ok {
		_, n, _ := regInfo(r)
		return n
	}
	return i.MemBytes
}

func (a *armAsm) instruction(i *x.Inst) bool {
	for _, p := range i.Prefix {
		if p == 0 {
			break
		}
		if p&x.PrefixInvalid != 0 || byte(p) == 0xf0 || p.IsVEX() || p.IsEVEX() {
			return false
		}
	}
	dst, src := i.Args[0], i.Args[1]
	n := armWidth(i, dst)
	switch i.Op {
	case x.NOP, x.PAUSE:
		return true
	case x.MOV:
		return (n == 1 || n == 2 || n == 4 || n == 8) && a.operand(i, src, n, result) && a.dest(i, dst, n, result)
	case x.MOVZX, x.MOVSX, x.MOVSXD:
		r, ok := dst.(x.Reg)
		w := armWidth(i, src)
		if !ok || w < 1 || w > 8 || !a.operand(i, src, w, result) {
			return false
		}
		if i.Op != x.MOVZX {
			a.emit(0x93400000 | uint32(w*8-1)<<10 | result<<5 | result)
		}
		return a.writeReg(r, result)
	case x.LEA:
		m, ok := src.(x.Mem)
		r, reg := dst.(x.Reg)
		return ok && reg && a.address(m, i.AddrSize, false) && a.writeReg(r, vaReg)
	case x.ADC, x.SBB, x.ADD, x.SUB, x.NEG, x.CMP, x.INC, x.DEC, x.AND, x.TEST, x.OR, x.XOR:
		return a.alu(i, n)
	case x.SHL, x.SHR, x.SAR, x.ROL, x.ROR:
		return a.shift(i, n)
	case x.MUL, x.IMUL:
		return a.multiply(i, n)
	case x.BSF, x.BSR, x.TZCNT, x.LZCNT:
		return a.scan(i, n)
	case x.BSWAP:
		r, ok := dst.(x.Reg)
		if !ok || (n != 4 && n != 8) || !a.readReg(lhs, r) {
			return false
		}
		word := uint32(0x5ac00844)
		if n == 8 {
			word = 0xdac00c44
		}
		a.emit(word)
		return a.writeReg(r, result)
	case x.BT:
		r, ok := dst.(x.Reg)
		if !ok || !a.readReg(lhs, r) || !a.operand(i, src, n, rhs) {
			return false
		}
		a.bits(rhs, rhs, 0, uint32(4+n/4)) // low log2(width) bits
		a.rr(0x9ac02400, result, lhs, rhs)
		a.loadFlags()
		a.insert(flagsReg, result, 0, 1)
		a.saveFlags()
		return true
	case x.XCHG:
		// Use the memory operand as the destination on either encoding.
		if _, mem := src.(x.Mem); mem {
			dst, src = src, dst
		}
		r, ok := src.(x.Reg)
		if !ok || n < 1 || !a.readReg(rhs, r) {
			return false
		}
		if m, mem := dst.(x.Mem); mem {
			if !a.address(m, i.AddrSize, true) {
				return false
			}
			a.lookup(n, true)
			a.load(n, lhs, hostReg, 0)
			a.store(n, rhs, hostReg, 0)
		} else {
			d, ok := dst.(x.Reg)
			if !ok || !a.readReg(lhs, d) || !a.writeReg(d, rhs) {
				return false
			}
		}
		return a.writeReg(r, lhs)
	case x.NOT:
		if !a.updateOperand(i, n) {
			return false
		}
		a.emit(0xaa2003e0 | lhs<<16 | result)
		return a.writeBack(dst, n)
	case x.CDQE, x.CDQ, x.CQO:
		a.load(8, lhs, 0, 0)
		bit := uint32(31)
		if i.Op == x.CQO {
			bit = 63
		}
		destination := x.RAX
		lo := uint32(0)
		if i.Op != x.CDQE {
			lo = bit
			destination = high(int((bit + 1) / 8))
		}
		a.emit(0x93400000 | lo<<16 | bit<<10 | lhs<<5 | result)
		return a.writeReg(destination, result)
	case x.LEAVE:
		if i.DataSize == 16 {
			return false
		}
		a.load(8, vaReg, 0, 5*8)
		a.lookup(8, false)
		a.load(8, result, hostReg, 0)
		a.store(8, result, 0, 5*8)
		a.addConst(vaReg, vaReg, 8)
		a.store(8, vaReg, 0, 4*8)
		return true
	case x.POPCNT:
		if a.isa&isaPOPCNT == 0 || n < 2 || !a.operand(i, src, n, lhs) {
			return false
		}
		a.emit(0x9e670000 | lhs<<5) // FMOV D0, Xlhs
		a.emit(0x0e205800)          // CNT V0.8B, V0.8B
		a.emit(0x0e31b800)          // ADDV B0, V0.8B
		a.emit(0x0e013c00 | result) // UMOV Wresult, V0.B[0]
		a.loadFlags()
		a.imm(tmp, arithmeticFlags)
		a.rr(0x8a200000, flagsReg, flagsReg, tmp) // BIC
		a.rr(0xeb000000, 31, lhs, 31)
		a.cset(tmp, 0)
		a.insert(flagsReg, tmp, 6, 1)
		a.saveFlags()
		r, ok := dst.(x.Reg)
		return ok && a.writeReg(r, result)
	case x.PUSH, x.POP, x.CALL, x.RET:
		return a.stack(i)
	case x.JMP:
		if !a.operand(i, dst, 8, result) {
			return false
		}
		a.pcReg(result)
		a.terminal = true
		return true
	}
	if i.Op >= x.JA && i.Op <= x.JS {
		rel, ok := dst.(x.Rel)
		if !ok {
			return false
		}
		a.condition(i)
		a.imm(lhs, a.next)
		a.imm(rhs, a.next+uint64(rel))
		a.emit(0x9a800000 | lhs<<16 | 1<<12 | rhs<<5 | result) // CSEL taken,fallthrough,NE
		a.pcReg(result)
		a.terminal = true
		return true
	}
	if i.Op >= x.SETA && i.Op <= x.SETS {
		a.condition(i)
		a.cset(result, 1)
		return a.dest(i, dst, 1, result)
	}
	if i.Op >= x.CMOVA && i.Op <= x.CMOVS {
		r, ok := dst.(x.Reg)
		if !ok || !a.operand(i, src, n, rhs) || !a.readReg(lhs, r) {
			return false
		}
		a.condition(i)
		a.emit(0x9a800000 | lhs<<16 | 1<<12 | rhs<<5 | result)
		return a.writeReg(r, result)
	}
	return a.vector(i)
}

func (a *armAsm) loadFlags() { a.load(8, flagsReg, 0, int(unsafe.Offsetof(registers{}.flags))) }
func (a *armAsm) saveFlags() { a.store(8, flagsReg, 0, int(unsafe.Offsetof(registers{}.flags))) }

// Set NZCV so NE means the x86 condition holds. The low opcode nibble
// encodes the same sixteen conditions for Jcc, CMOVcc and SETcc.
func (a *armAsm) condition(i *x.Inst) {
	cc := i.Opcode >> 24
	if cc == 0x0f {
		cc = i.Opcode >> 16
	}
	a.loadFlags()
	switch (cc >> 1) & 7 {
	case 0:
		a.bits(tmp, flagsReg, 11, 1) // O
	case 1:
		a.bits(tmp, flagsReg, 0, 1) // B
	case 2:
		a.bits(tmp, flagsReg, 6, 1) // E
	case 3: // BE
		a.bits(tmp, flagsReg, 6, 1)
		a.bits(aux, flagsReg, 0, 1)
		a.rr(0xaa000000, tmp, tmp, aux)
	case 4:
		a.bits(tmp, flagsReg, 7, 1) // S
	case 5:
		a.bits(tmp, flagsReg, 2, 1) // P
	case 6, 7: // L and LE
		a.bits(tmp, flagsReg, 7, 1)
		a.bits(aux, flagsReg, 11, 1)
		a.rr(0xca000000, tmp, tmp, aux)
		if (cc>>1)&7 == 7 {
			a.bits(aux, flagsReg, 6, 1)
			a.rr(0xaa000000, tmp, tmp, aux)
		}
	}
	a.emit(0xf100001f | (cc&1)<<10 | tmp<<5) // CMP tmp, inverted
}

func (a *armAsm) alu(i *x.Inst, n int) bool {
	if n != 1 && n != 2 && n != 4 && n != 8 {
		return false
	}
	dst, src := i.Args[0], i.Args[1]
	mem, memDst := dst.(x.Mem)
	writes := i.Op != x.CMP && i.Op != x.TEST
	if memDst && writes {
		if !a.address(mem, i.AddrSize, true) {
			return false
		}
		a.lookup(n, true)
		a.load(n, lhs, hostReg, 0)
	} else if !a.operand(i, dst, n, lhs) {
		return false
	}
	incDec := i.Op == x.INC || i.Op == x.DEC
	if i.Op == x.NEG {
		a.rr(0xaa000000, rhs, 31, lhs)
		a.imm(lhs, 0)
	} else if incDec {
		a.imm(rhs, 1)
	} else if !a.operand(i, src, n, rhs) {
		return false
	}
	sf := uint32(n/8) << 31
	// Align narrow operands to bit 31 so ARM carry, sign and overflow
	// describe the guest width. Keep the originals for auxiliary carry.
	l, r := uint32(lhs), uint32(rhs)
	shift := uint32(0)
	if n < 4 {
		shift = uint32(32 - 8*n)
		lsl := uint32(0x53000000) | (32-shift)<<16 | (31-shift)<<10
		a.emit(lsl | lhs<<5 | tmp)
		a.emit(lsl | rhs<<5 | aux)
		l, r = tmp, aux
	}
	sub := i.Op == x.SBB || i.Op == x.NEG || i.Op == x.SUB || i.Op == x.CMP || i.Op == x.DEC
	logical := false
	switch i.Op {
	case x.ADC, x.SBB:
		if n < 4 {
			return false
		}
		a.loadFlags()
		a.bits(tmp, flagsReg, 0, 1)
		if sub {
			a.rr(0xeb000000, 31, 31, tmp) // CMP XZR,CF: ARM C is !borrow
			a.rr(sf|0x7a000000, result, lhs, rhs)
		} else {
			a.emit(0xf100041f | tmp<<5) // CMP CF,#1
			a.rr(sf|0x3a000000, result, lhs, rhs)
		}
	case x.ADD, x.INC:
		a.rr(sf|0x2b000000, result, l, r) // ADDS
	case x.SUB, x.DEC, x.CMP, x.NEG:
		a.rr(sf|0x6b000000, result, l, r) // SUBS
	default:
		logical = true
		op := uint32(0x0a000000)
		switch i.Op {
		case x.OR:
			op = 0x2a000000
		case x.XOR:
			op = 0x4a000000
		}
		a.rr(sf|op, result, l, r)
		a.rr(sf|0x6a000000, 31, result, result) // TST
	}
	if shift != 0 {
		a.bits(result, result, shift, uint32(n*8))
	}
	if writes {
		if memDst {
			a.store(n, result, hostReg, 0)
		} else if r, ok := dst.(x.Reg); !ok || !a.writeReg(r, result) {
			return false
		}
	}
	a.loadFlags()
	if !incDec {
		cc := uint32(2) // CS
		if sub {
			cc = 3
		} // CC: x86 CF is a borrow on subtraction
		a.cset(tmp, cc)
		a.insert(flagsReg, tmp, 0, 1)
	}
	a.cset(tmp, 0)
	a.insert(flagsReg, tmp, 6, 1)
	a.cset(tmp, 4)
	a.insert(flagsReg, tmp, 7, 1)
	a.cset(tmp, 6)
	a.insert(flagsReg, tmp, 11, 1)
	if logical {
		a.insert(flagsReg, 31, 4, 1)
	} else {
		a.rr(0xca000000, tmp, lhs, rhs)
		a.rr(0xca000000, tmp, tmp, result)
		a.bits(tmp, tmp, 4, 1)
		a.insert(flagsReg, tmp, 4, 1)
	}
	a.parity()
	a.saveFlags()
	return true
}

func (a *armAsm) stack(i *x.Inst) bool {
	if i.DataSize == 16 {
		return false
	}
	push := i.Op == x.PUSH || i.Op == x.CALL
	if push && !a.operand(i, i.Args[0], 8, lhs) {
		return false
	}
	a.load(8, vaReg, 0, 4*8)
	if push {
		a.addConst(vaReg, vaReg, -8)
		a.lookup(8, true)
		value := uint32(lhs)
		if i.Op == x.CALL {
			a.imm(rhs, a.next)
			value = rhs
		}
		a.store(8, value, hostReg, 0)
		a.store(8, vaReg, 0, 4*8)
		if i.Op == x.CALL {
			a.pcReg(lhs)
			a.terminal = true
		}
		return true
	}
	if i.Op == x.POP {
		r, ok := i.Args[0].(x.Reg)
		if !ok || armWidth(i, r) != 8 {
			return false
		}
	}
	a.lookup(8, false)
	a.load(8, lhs, hostReg, 0)
	adjust := int64(8)
	if imm, ok := i.Args[0].(x.Imm); ok {
		adjust += int64(uint16(imm))
	}
	a.addConst(vaReg, vaReg, adjust)
	a.store(8, vaReg, 0, 4*8)
	if i.Op == x.RET {
		a.pcReg(lhs)
		a.terminal = true
		return true
	}
	return a.writeReg(i.Args[0].(x.Reg), lhs)
}
