package x64

import (
	"math/bits"

	x "golang.org/x/arch/x86/x86asm"
)

// x86asm does not currently decode the VEX-encoded integer BMI operations.
const (
	opANDN x.Op = 1<<24 + iota
	opBEXTR
	opBLSI
	opBLSMSK
	opBLSR
	opBZHI
	opMULX
	opPDEP
	opPEXT
	opRORX
	opSARX
	opSHLX
	opSHRX
)

// BMI uses the ordinary 32/64-bit GPR ModRM addressing rules. Decode the
// same register and memory operands through x86asm's MOV decoder, retaining
// segment, address size, SIB and displacement. No synthetic bytes execute.
func decodeBMI(b []byte, p int) (x.Inst, bool, error) {
	if len(b) < p+4 || b[p] != 0xc4 {
		return x.Inst{}, false, nil
	}
	m, vex, opcode := b[p+1]&31, b[p+2], b[p+3]
	pp := vex & 3
	var op x.Op
	switch {
	case m == 2 && opcode == 0xf2 && pp == 0:
		op = opANDN
	case m == 2 && opcode == 0xf3 && pp == 0:
		if len(b) <= p+4 {
			return x.Inst{}, true, x.ErrTruncated
		}
		switch (b[p+4] >> 3) & 7 {
		case 1:
			op = opBLSR
		case 2:
			op = opBLSMSK
		case 3:
			op = opBLSI
		default:
			return x.Inst{}, false, nil
		}
	case m == 2 && opcode == 0xf5:
		switch pp {
		case 0:
			op = opBZHI
		case 2:
			op = opPEXT
		case 3:
			op = opPDEP
		default:
			return x.Inst{}, false, nil
		}
	case m == 2 && opcode == 0xf6 && pp == 3:
		op = opMULX
	case m == 2 && opcode == 0xf7:
		op = [...]x.Op{opBEXTR, opSHLX, opSARX, opSHRX}[pp]
	case m == 3 && opcode == 0xf0 && pp == 3 && vex&0x78 == 0x78:
		op = opRORX
	default:
		return x.Inst{}, false, nil
	}
	if vex&4 != 0 {
		return x.Inst{}, true, x.ErrUnrecognized
	}
	rex := 0x40 | (^b[p+1]>>5)&7 | (vex>>4)&8
	var buf [15]byte
	raw, delta := vexModRMBytes(buf[:], b, p, p+4, rex)
	i, err := x.Decode(raw, 64)
	if err != nil || i.Op != x.MOV {
		return x.Inst{}, true, x.ErrTruncated
	}
	i.Len += delta
	if i.PCRel != 0 {
		i.PCRelOff += delta
	}
	reg, rm := i.Args[0], i.Args[1]
	base := x.EAX
	if vex&0x80 != 0 {
		base = x.RAX
	}
	vreg := base + x.Reg((^vex>>3)&15)
	i.Op = op
	switch op {
	case opANDN, opPEXT, opPDEP, opMULX:
		i.Args = x.Args{reg, vreg, rm}
	case opBLSI, opBLSMSK, opBLSR:
		i.Args = x.Args{vreg, rm}
	case opRORX:
		if i.Len >= len(b) {
			return x.Inst{}, true, x.ErrTruncated
		}
		i.Args = x.Args{reg, rm, x.Imm(b[i.Len])}
		i.Len++
	default:
		i.Args = x.Args{reg, rm, vreg}
	}
	if i.Len > 15 {
		return x.Inst{}, true, x.ErrUnrecognized
	}
	return i, true, nil
}

func (c *CPU) bmi() bool {
	i := c.inst
	a, b, d := i.Args[0], i.Args[1], i.Args[2]
	n := c.width(a)
	width := uint64(8 * n)
	feature := isaBMI2
	if i.Op >= opANDN && i.Op <= opBLSR {
		feature = isaBMI1
	}
	if c.isa&feature == 0 {
		return false
	}
	l, r := c.read(b, n)&mask(n), c.read(d, n)&mask(n)
	if c.event != running {
		return true
	}
	var out, flags uint64
	updateFlags := true
	switch i.Op {
	case opANDN:
		out = ^l & r
	case opBEXTR:
		start, length := r&255, (r>>8)&255
		out = l >> start & (uint64(1)<<length - 1)
	case opBLSI:
		out = l & -l
		flags = flag(l != 0, cf)
	case opBLSMSK:
		out = l ^ (l - 1)
		flags = flag(l == 0, cf)
	case opBLSR:
		out = l & (l - 1)
		flags = flag(l == 0, cf)
	case opBZHI:
		k := r & 255
		out = l & (uint64(1)<<k - 1)
		flags = flag(k >= width, cf)
	case opMULX:
		hi, lo := bits.Mul64(c.r.gpr[2], r)
		if n == 4 {
			lo = uint64(uint32(c.r.gpr[2])) * uint64(uint32(r))
			hi = lo >> 32
		}
		c.write(b, n, lo)
		return c.write(a, n, hi)
	case opPDEP, opPEXT:
		for bit := uint64(1); r != 0; bit <<= 1 {
			next := r & -r
			if i.Op == opPDEP {
				if l&bit != 0 {
					out |= next
				}
			} else if l&next != 0 {
				out |= bit
			}
			r &^= next
		}
		updateFlags = false
	case opRORX, opSARX, opSHLX, opSHRX:
		k := r & (width - 1)
		switch i.Op {
		case opSARX:
			out = uint64(signed(l, n) >> k)
		case opSHLX:
			out = l << k
		case opSHRX:
			out = l >> k
		case opRORX:
			out = l>>k | l<<(width-k)
		}
		updateFlags = false
	}
	if updateFlags {
		flags |= resultFlags(out, n) & (sf | zf)
		c.r.flags = c.r.flags&^arithmeticFlags | flags
	}
	return c.write(a, n, out)
}
