//go:build arm64 || amd64

package a64

import "encoding/binary"

// storable reports whether the engine may store into two physical pages
// itself, as translated code would through an entry for each: neither has
// code that a translator of this CPU keeps, and whoever else has to hear of
// such stores has.
func (e *Engine) storable(p1, p2 uint64) bool {
	if e.pages[p1] != nil || e.pages[p2] != nil {
		return false
	}
	return e.foreign == nil || !e.foreign(e.PageBytes(p1)) && !e.foreign(e.PageBytes(p2))
}

// straddle makes a load or store of DecodeMem that spans two pages, which
// translated code cannot: its table translates one page at a time. It
// reports false if the reference has to make the access, because a page is
// missing, may not be accessed so, or holds code.
func (e *Engine) straddle(regs []byte, m memOp, inst uint32, va uint64) bool {
	if m.structs {
		return e.straddleStructs(regs, m, inst, va)
	}
	n := int(m.Total)
	need := uint64(pteV | pteR | pteU | pteA)
	if m.Store {
		need |= pteW | pteD
	}
	p1, ok1 := e.Walk(va, need)
	p2, ok2 := e.Walk(va+uint64(n)-1, need)
	if !ok1 || !ok2 || m.Store && !e.storable(p1, p2) {
		return false
	}
	first := e.PageBytes(p1)[va&0xfff:]
	second := e.PageBytes(p2)
	var buf [32]byte
	elem := int(m.Elem)
	both := [...]uint8{m.Rt, m.Rt2}
	data := both[:n/elem]
	if m.Store {
		for i, r := range data {
			b := buf[i*elem:][:elem]
			switch {
			case m.Vec:
				copy(b, regs[RegV+16*int(r):])
			case r != 31:
				var v [8]byte
				binary.LittleEndian.PutUint64(v[:], e.reg(regs, r))
				copy(b, v[:])
			}
		}
		copy(second, buf[copy(first, buf[:n]):n])
	} else {
		copy(buf[copy(buf[:n], first):n], second)
		// What the instruction does with the bits above the data.
		signed, wide := false, true
		switch {
		case m.Vec:
		case m.Kind == MPair:
			signed = inst>>30 == 1
		case m.Kind == MLiteral:
			signed = inst>>30 == 2
		default:
			signed, wide = inst>>23&1 != 0, inst>>22&1 == 0
		}
		for i, r := range data {
			b := buf[i*elem:][:elem]
			if m.Vec {
				v := regs[RegV+16*int(r):][:16]
				clear(v)
				copy(v, b)
				continue
			}
			var raw [8]byte
			copy(raw[:], b)
			v := binary.LittleEndian.Uint64(raw[:])
			if signed {
				shift := 64 - 8*uint(elem)
				v = uint64(int64(v<<shift) >> shift)
				if !wide {
					v = uint64(uint32(v))
				}
			}
			e.setReg(regs, r, v)
		}
	}
	if m.Wback {
		base := e.reg(regs, m.Base) + uint64(m.Wdisp)
		if m.Base == 31 {
			binary.LittleEndian.PutUint64(regs[RegSP:], base)
		} else {
			e.setReg(regs, m.Base, base)
		}
	}
	return true
}

// straddleStructs is straddle for LD1 and ST1 of one to four whole V
// registers, and for what they add to the base register afterwards. Every
// other load or store of structures is the reference's.
func (e *Engine) straddleStructs(regs []byte, m memOp, inst uint32, va uint64) bool {
	count := [16]int{0x7: 1, 0xa: 2, 0x6: 3, 0x2: 4}[inst>>12&0xf]
	if inst>>24&1 != 0 || count == 0 {
		return false
	}
	size := 8 << (inst >> 30 & 1)
	n := count * size
	need := uint64(pteV | pteR | pteU | pteA)
	if m.Store {
		need |= pteW | pteD
	}
	p1, ok1 := e.Walk(va, need)
	p2, ok2 := e.Walk(va+uint64(n)-1, need)
	if n != int(m.Total) || !ok1 || !ok2 || m.Store && !e.storable(p1, p2) {
		return false
	}
	first := e.PageBytes(p1)[va&0xfff:]
	second := e.PageBytes(p2)
	var buf [64]byte
	v := func(i int) []byte { return regs[RegV+16*((int(inst&31)+i)&31):][:16] }
	if m.Store {
		for i := range count {
			copy(buf[i*size:][:size], v(i))
		}
		copy(second, buf[copy(first, buf[:n]):n])
	} else {
		copy(buf[copy(buf[:n], first):n], second)
		for i := range count {
			clear(v(i))
			copy(v(i), buf[i*size:][:size])
		}
	}
	if inst>>23&1 != 0 { // and the base moves on, by the size or by a register
		rn, rm := uint8(inst>>5&31), uint8(inst>>16&31)
		base := e.reg(regs, rn) + uint64(n)
		if rm != 31 {
			base = e.reg(regs, rn) + e.reg(regs, rm)
		}
		if rn == 31 {
			binary.LittleEndian.PutUint64(regs[RegSP:], base)
		} else {
			e.setReg(regs, rn, base)
		}
	}
	return true
}
