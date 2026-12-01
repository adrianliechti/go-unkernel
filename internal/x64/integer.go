package x64

import (
	"math/bits"

	x "golang.org/x/arch/x86/x86asm"
)

const (
	cf              uint64 = 1
	pf                     = 1 << 2
	af                     = 1 << 4
	zf                     = 1 << 6
	sf                     = 1 << 7
	df                     = 1 << 10
	of                     = 1 << 11
	arithmeticFlags        = cf | pf | af | zf | sf | of
)

func flag(on bool, bit uint64) uint64 {
	if on {
		return bit
	}
	return 0
}

func resultFlags(v uint64, n int) uint64 {
	v &= mask(n)
	return flag(v == 0, zf) | flag(v>>(8*n-1) != 0, sf) | flag(bits.OnesCount8(uint8(v))&1 == 0, pf)
}

func addFlags(a, b, carry uint64, n int, sub bool) (uint64, uint64) {
	m := mask(n)
	a, b = a&m, b&m
	sign := uint64(1) << (8*n - 1)
	var v, f uint64
	if sub {
		v = (a - b - carry) & m
		f = flag(a < b || a == b && carry != 0, cf) | flag((a^b)&(a^v)&sign != 0, of)
	} else {
		v = (a + b + carry) & m
		f = flag(v < a || v == a && carry != 0, cf) | flag(^(a^b)&(a^v)&sign != 0, of)
	}
	return v, f | resultFlags(v, n) | ((a ^ b ^ v) & af)
}

func (c *CPU) condition(op x.Op) bool {
	f := c.r.flags
	switch op {
	case x.JE, x.CMOVE, x.SETE:
		return f&zf != 0
	case x.JNE, x.CMOVNE, x.SETNE:
		return f&zf == 0
	case x.JS, x.CMOVS, x.SETS:
		return f&sf != 0
	case x.JNS, x.CMOVNS, x.SETNS:
		return f&sf == 0
	case x.JB, x.CMOVB, x.SETB:
		return f&cf != 0
	case x.JAE, x.CMOVAE, x.SETAE:
		return f&cf == 0
	case x.JBE, x.CMOVBE, x.SETBE:
		return f&(cf|zf) != 0
	case x.JA, x.CMOVA, x.SETA:
		return f&(cf|zf) == 0
	case x.JL, x.CMOVL, x.SETL:
		return (f&sf != 0) != (f&of != 0)
	case x.JGE, x.CMOVGE, x.SETGE:
		return (f&sf != 0) == (f&of != 0)
	case x.JLE, x.CMOVLE, x.SETLE:
		return f&zf != 0 || (f&sf != 0) != (f&of != 0)
	case x.JG, x.CMOVG, x.SETG:
		return f&zf == 0 && (f&sf != 0) == (f&of != 0)
	case x.JP, x.CMOVP, x.SETP:
		return f&pf != 0
	case x.JNP, x.CMOVNP, x.SETNP:
		return f&pf == 0
	case x.JO, x.CMOVO, x.SETO:
		return f&of != 0
	case x.JNO, x.CMOVNO, x.SETNO:
		return f&of == 0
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
		v, f = addFlags(a, b, old&cf, n, false)
	case x.SUB, x.CMP:
		v, f = addFlags(a, b, 0, n, true)
	case x.SBB:
		v, f = addFlags(a, b, old&cf, n, true)
	case x.NEG:
		v, f = addFlags(0, a, 0, n, true)
	case x.INC:
		v, f = addFlags(a, 1, 0, n, false)
		f = f&^cf | old&cf
	case x.DEC:
		v, f = addFlags(a, 1, 0, n, true)
		f = f&^cf | old&cf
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
	c.r.flags = old&^arithmeticFlags | f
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
	m := mask(n)
	var v, f uint64
	rotate := false
	switch op {
	case x.SHL:
		v = a << k
		f = flag(k <= width && a&(1<<(width-k)) != 0, cf)
	case x.SHR:
		v = a >> k
		f = flag(a&(1<<(k-1)) != 0, cf)
	case x.SAR:
		v = uint64(signed(a, n) >> k)
		f = flag(uint64(signed(a, n)>>(k-1))&1 != 0, cf)
	case x.SHLD:
		v = a<<k | b>>(width-k)
		f = flag(a&(1<<(width-k)) != 0, cf)
	case x.SHRD:
		v = a>>k | b<<(width-k)
		f = flag(a&(1<<(k-1)) != 0, cf)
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
		f = c.r.flags & cf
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
	flags := c.r.flags&^(cf|of) | f
	if !rotate {
		flags = flags&^(sf|zf|pf) | resultFlags(v, n)
	}
	if k == 1 {
		sign := (v >> (width - 1)) & 1
		switch op {
		case x.SHL, x.SHLD, x.ROL, x.RCL:
			flags |= flag(sign != f, of)
		case x.SHR:
			flags |= flag(a>>(width-1) != 0, of)
		case x.SHRD:
			flags |= flag((a^v)>>(width-1)&1 != 0, of)
		case x.ROR, x.RCR:
			flags |= flag(sign != (v>>(width-2))&1, of)
		}
	}
	c.r.flags = flags
}

func (c *CPU) product(op x.Op, n int) {
	a := c.inst.Args
	var l, r uint64
	if a[1] == nil {
		l = c.r.gpr[0] & mask(n)
		r = c.read(a[0], n) & mask(n)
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
		hi = lo >> (8 * n) & mask(n)
		lo &= mask(n)
	}
	overflow := hi != 0
	if op == x.IMUL {
		overflow = hi != uint64(signed(lo, n)>>63)&mask(n)
	}
	if a[1] != nil {
		c.write(a[0], n, lo)
	} else if n == 1 {
		c.write(x.AX, 2, lo|hi<<8)
	} else {
		c.write(acc(n), n, lo)
		c.write(high(n), n, hi)
	}
	c.r.flags = c.r.flags&^(cf|of) | flag(overflow, cf|of)
}

func acc(n int) x.Reg {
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
func high(n int) x.Reg {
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
	m := mask(n)
	d := c.read(c.inst.Args[0], n) & m
	if c.event != running {
		return
	}
	lo, hi := c.reg(acc(n)), c.reg(high(n))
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
	c.write(acc(n), n, q)
	c.write(high(n), n, r)
}
