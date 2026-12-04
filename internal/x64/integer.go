package x64

import (
	"math/bits"

	x "golang.org/x/arch/x86/x86asm"
)

const (
	CF              uint64 = 1
	PF                     = 1 << 2
	AF                     = 1 << 4
	ZF                     = 1 << 6
	SF                     = 1 << 7
	DF                     = 1 << 10
	OF                     = 1 << 11
	ArithmeticFlags        = CF | PF | AF | ZF | SF | OF
)

func flag(on bool, bit uint64) uint64 {
	if on {
		return bit
	}
	return 0
}

func resultFlags(v uint64, n int) uint64 {
	v &= Mask(n)
	return flag(v == 0, ZF) | flag(v>>(8*n-1) != 0, SF) | flag(bits.OnesCount8(uint8(v))&1 == 0, PF)
}

func addFlags(a, b, carry uint64, n int, sub bool) (uint64, uint64) {
	m := Mask(n)
	a, b = a&m, b&m
	sign := uint64(1) << (8*n - 1)
	var v, f uint64
	if sub {
		v = (a - b - carry) & m
		f = flag(a < b || a == b && carry != 0, CF) | flag((a^b)&(a^v)&sign != 0, OF)
	} else {
		v = (a + b + carry) & m
		f = flag(v < a || v == a && carry != 0, CF) | flag(^(a^b)&(a^v)&sign != 0, OF)
	}
	return v, f | resultFlags(v, n) | ((a ^ b ^ v) & AF)
}

func (c *CPU) condition(op x.Op) bool {
	f := c.r.flags
	switch op {
	case x.JE, x.CMOVE, x.SETE:
		return f&ZF != 0
	case x.JNE, x.CMOVNE, x.SETNE:
		return f&ZF == 0
	case x.JS, x.CMOVS, x.SETS:
		return f&SF != 0
	case x.JNS, x.CMOVNS, x.SETNS:
		return f&SF == 0
	case x.JB, x.CMOVB, x.SETB:
		return f&CF != 0
	case x.JAE, x.CMOVAE, x.SETAE:
		return f&CF == 0
	case x.JBE, x.CMOVBE, x.SETBE:
		return f&(CF|ZF) != 0
	case x.JA, x.CMOVA, x.SETA:
		return f&(CF|ZF) == 0
	case x.JL, x.CMOVL, x.SETL:
		return (f&SF != 0) != (f&OF != 0)
	case x.JGE, x.CMOVGE, x.SETGE:
		return (f&SF != 0) == (f&OF != 0)
	case x.JLE, x.CMOVLE, x.SETLE:
		return f&ZF != 0 || (f&SF != 0) != (f&OF != 0)
	case x.JG, x.CMOVG, x.SETG:
		return f&ZF == 0 && (f&SF != 0) == (f&OF != 0)
	case x.JP, x.CMOVP, x.SETP:
		return f&PF != 0
	case x.JNP, x.CMOVNP, x.SETNP:
		return f&PF == 0
	case x.JO, x.CMOVO, x.SETO:
		return f&OF != 0
	case x.JNO, x.CMOVNO, x.SETNO:
		return f&OF == 0
	}
	return false
}

func (c *CPU) alu(op x.Op, dst, src x.Arg, n int) {
	a := c.read(dst, n)
	b := c.read(src, n)
	if c.event != running {
		return
	}
	var v, f uint64
	old := c.r.flags
	switch op {
	case x.ADD, x.XADD:
		v, f = addFlags(a, b, 0, n, false)
	case x.ADC:
		v, f = addFlags(a, b, old&CF, n, false)
	case x.SUB, x.CMP:
		v, f = addFlags(a, b, 0, n, true)
	case x.SBB:
		v, f = addFlags(a, b, old&CF, n, true)
	case x.NEG:
		v, f = addFlags(0, a, 0, n, true)
	case x.INC:
		v, f = addFlags(a, 1, 0, n, false)
		f = f&^CF | old&CF
	case x.DEC:
		v, f = addFlags(a, 1, 0, n, true)
		f = f&^CF | old&CF
	case x.OR:
		v = a | b
		f = resultFlags(v, n)
	case x.AND, x.TEST:
		v = a & b
		f = resultFlags(v, n)
	case x.XOR:
		v = a ^ b
		f = resultFlags(v, n)
	case x.NOT:
		c.write(dst, n, ^a)
		return
	}
	if op != x.CMP && op != x.TEST && !c.write(dst, n, v) {
		return
	}
	if op == x.XADD && dst != src {
		c.write(src, n, a)
	}
	c.r.flags = old&^ArithmeticFlags | f
}

func (c *CPU) shift(op x.Op, dst, src, count x.Arg, n int) {
	a := c.read(dst, n)
	var b uint64
	if src != nil {
		b = c.read(src, n)
	}
	k := uint(c.read(count, 1)) & 31
	if n == 8 {
		k = uint(c.read(count, 1)) & 63
	}
	if c.event != running {
		return
	}
	if k == 0 {
		// No flag changes, but the destination is written like any
		// other: that clears the upper half of a register of four
		// bytes, and needs memory that may be written.
		c.write(dst, n, a)
		return
	}
	width := uint(8 * n)
	m := Mask(n)
	var v, f uint64
	rotate := false
	switch op {
	case x.SHL:
		v = a << k
		f = flag(k <= width && a&(1<<(width-k)) != 0, CF)
	case x.SHR:
		v = a >> k
		f = flag(a&(1<<(k-1)) != 0, CF)
	case x.SAR:
		v = uint64(signed(a, n) >> k)
		f = flag(uint64(signed(a, n)>>(k-1))&1 != 0, CF)
	case x.SHLD:
		v = a<<k | b>>(width-k)
		f = flag(a&(1<<(width-k)) != 0, CF)
	case x.SHRD:
		v = a>>k | b<<(width-k)
		f = flag(a&(1<<(k-1)) != 0, CF)
	case x.ROL:
		rotate = true
		k %= width
		v = (a<<k | a>>(width-k)) & m
		f = v & 1
	case x.ROR:
		rotate = true
		k %= width
		v = (a>>k | a<<(width-k)) & m
		f = v >> (width - 1)
	case x.RCL, x.RCR:
		rotate = true
		k %= width + 1
		f = c.r.flags & CF
		v = a
		for range k {
			if op == x.RCL {
				v, f = (v<<1|f)&m, v>>(width-1)
			} else {
				v, f = v>>1|f<<(width-1), v&1
			}
		}
	}
	if !c.write(dst, n, v) {
		return
	}
	flags := c.r.flags&^(CF|OF) | f
	if !rotate {
		flags = flags&^(SF|ZF|PF) | resultFlags(v, n)
	}
	if k == 1 {
		sign := (v >> (width - 1)) & 1
		switch op {
		case x.SHL, x.SHLD, x.ROL, x.RCL:
			flags |= flag(sign != f, OF)
		case x.SHR:
			flags |= flag(a>>(width-1) != 0, OF)
		case x.SHRD:
			flags |= flag((a^v)>>(width-1)&1 != 0, OF)
		case x.ROR, x.RCR:
			flags |= flag(sign != (v>>(width-2))&1, OF)
		}
	}
	c.r.flags = flags
}

func (c *CPU) product(op x.Op, n int) {
	a := c.inst.Args
	var l, r uint64
	if a[1] == nil {
		l = c.r.gpr[0] & Mask(n)
		r = c.read(a[0], n) & Mask(n)
	} else if a[2] != nil {
		l = c.read(a[1], n)
		r = c.read(a[2], n)
	} else {
		l = c.read(a[0], n)
		r = c.read(a[1], n)
	}
	if c.event != running {
		return
	}
	hi, lo := bits.Mul64(l, r)
	if op == x.IMUL {
		l, r = uint64(signed(l, n)), uint64(signed(r, n))
		hi, lo = bits.Mul64(l, r)
		if int64(l) < 0 {
			hi -= r
		}
		if int64(r) < 0 {
			hi -= l
		}
	}
	if n < 8 {
		hi = lo >> (8 * n) & Mask(n)
		lo &= Mask(n)
	}
	overflow := hi != 0
	if op == x.IMUL {
		overflow = hi != uint64(signed(lo, n)>>63)&Mask(n)
	}
	if a[1] != nil {
		c.write(a[0], n, lo)
	} else if n == 1 {
		c.write(x.AX, 2, lo|hi<<8)
	} else {
		c.write(Acc(n), n, lo)
		c.write(High(n), n, hi)
	}
	c.r.flags = c.r.flags&^(CF|OF) | flag(overflow, CF|OF)
}

func Acc(n int) x.Reg {
	switch n {
	case 1:
		return x.AL
	case 2:
		return x.AX
	case 4:
		return x.EAX
	}
	return x.RAX
}
func High(n int) x.Reg {
	switch n {
	case 1:
		return x.AH
	case 2:
		return x.DX
	case 4:
		return x.EDX
	}
	return x.RDX
}

func (c *CPU) divide(op x.Op, n int) {
	m := Mask(n)
	d := c.read(c.inst.Args[0], n) & m
	if c.event != running {
		return
	}
	lo, hi := c.reg(Acc(n)), c.reg(High(n))
	negNum, negDiv := false, false
	if op == x.IDIV {
		negNum, negDiv = signed(hi, n) < 0, signed(d, n) < 0
		if negNum {
			lo = (-lo) & m
			hi = (^hi + flag(lo == 0, 1)) & m
		}
		if negDiv {
			d = (-d) & m
		}
	}
	var q, r uint64
	if d == 0 || hi >= d {
		c.event, c.detail, c.addr = fpe, 1, c.r.rip
		return
	}
	if n == 8 {
		q, r = bits.Div64(hi, lo, d)
	} else {
		v := hi<<(8*n) | lo
		q, r = v/d, v%d
	}
	if op == x.IDIV {
		negative := negNum != negDiv
		if q > (m>>1)+flag(negative, 1) {
			c.event, c.detail, c.addr = fpe, 1, c.r.rip
			return
		}
		if negative {
			q = -q
		}
		if negNum {
			r = -r
		}
	}
	c.write(Acc(n), n, q)
	c.write(High(n), n, r)
}
