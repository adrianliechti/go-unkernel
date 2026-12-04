package x64

import (
	"math/bits"

	x "golang.org/x/arch/x86/x86asm"
)

// x86asm does not currently decode the VEX-encoded integer BMI operations.
const (
	OpANDN x.Op = 1<<24 + iota
	OpBEXTR
	OpBLSI
	OpBLSMSK
	OpBLSR
	OpBZHI
	OpMULX
	OpPDEP
	OpPEXT
	OpRORX
	OpSARX
	OpSHLX
	OpSHRX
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
		op = OpANDN
	case m == 2 && opcode == 0xf3 && pp == 0:
		if len(b) <= p+4 {
			return x.Inst{}, true, x.ErrTruncated
		}
		switch (b[p+4] >> 3) & 7 {
		case 1:
			op = OpBLSR
		case 2:
			op = OpBLSMSK
		case 3:
			op = OpBLSI
		default:
			return x.Inst{}, false, nil
		}
	case m == 2 && opcode == 0xf5:
		switch pp {
		case 0:
			op = OpBZHI
		case 2:
			op = OpPEXT
		case 3:
			op = OpPDEP
		default:
			return x.Inst{}, false, nil
		}
	case m == 2 && opcode == 0xf6 && pp == 3:
		op = OpMULX
	case m == 2 && opcode == 0xf7:
		op = [...]x.Op{OpBEXTR, OpSHLX, OpSARX, OpSHRX}[pp]
	case m == 3 && opcode == 0xf0 && pp == 3 && vex&0x78 == 0x78:
		op = OpRORX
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
	case OpANDN, OpPEXT, OpPDEP, OpMULX:
		i.Args = x.Args{reg, vreg, rm}
	case OpBLSI, OpBLSMSK, OpBLSR:
		i.Args = x.Args{vreg, rm}
	case OpRORX:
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
	feature := IsaBMI2
	if i.Op >= OpANDN && i.Op <= OpBLSR {
		feature = IsaBMI1
	}
	if c.isa&feature == 0 {
		return false
	}
	l, r := c.read(b, n)&Mask(n), c.read(d, n)&Mask(n)
	if c.event != running {
		return true
	}
	var out, flags uint64
	updateFlags := true
	switch i.Op {
	case OpANDN:
		out = ^l & r
	case OpBEXTR:
		start, length := r&255, (r>>8)&255
		out = l >> start & (uint64(1)<<length - 1)
	case OpBLSI:
		out = l & -l
		flags = flag(l != 0, CF)
	case OpBLSMSK:
		out = l ^ (l - 1)
		flags = flag(l == 0, CF)
	case OpBLSR:
		out = l & (l - 1)
		flags = flag(l == 0, CF)
	case OpBZHI:
		k := r & 255
		out = l & (uint64(1)<<k - 1)
		flags = flag(k >= width, CF)
	case OpMULX:
		hi, lo := bits.Mul64(c.r.gpr[2], r)
		if n == 4 {
			lo = uint64(uint32(c.r.gpr[2])) * uint64(uint32(r))
			hi = lo >> 32
		}
		c.write(b, n, lo)
		return c.write(a, n, hi)
	case OpPDEP, OpPEXT:
		for bit := uint64(1); r != 0; bit <<= 1 {
			next := r & -r
			if i.Op == OpPDEP {
				if l&bit != 0 {
					out |= next
				}
			} else if l&next != 0 {
				out |= bit
			}
			r &^= next
		}
		updateFlags = false
	case OpRORX, OpSARX, OpSHLX, OpSHRX:
		k := r & (width - 1)
		switch i.Op {
		case OpSARX:
			out = uint64(signed(l, n) >> k)
		case OpSHLX:
			out = l << k
		case OpSHRX:
			out = l >> k
		case OpRORX:
			out = l>>k | l<<(width-k)
		}
		updateFlags = false
	}
	if updateFlags {
		flags |= resultFlags(out, n) & (SF | ZF)
		c.r.flags = c.r.flags&^ArithmeticFlags | flags
	}
	return c.write(a, n, out)
}
