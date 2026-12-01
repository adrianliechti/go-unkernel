package x64

import (
	"math/bits"

	x "golang.org/x/arch/x86/x86asm"
	"golang.org/x/sys/cpu"
)

// The guest's XMM registers are the host's V0 to V15 while translated code
// runs. An instruction of SSE leaves the upper half of a YMM register as it
// is, and that half stays in the frame.

// xmm returns the vector register of an XMM operand. The guest's are X0
// to X15; X24 to X31 are the scratch vectors of VEX instructions
// (vex_arm64.go), which run the translations here on them.
func xmm(a x.Arg) (uint32, bool) {
	r, ok := a.(x.Reg)
	if !ok || r < x.X0 || r > x.X15 && (r < x.X24 || r > x.X31) {
		return 0, false
	}
	return uint32(r - x.X0), true
}

// vsrc returns a vector register with the 16 bytes of operand a: the
// guest's own, or tmp with what memory has. An operand in memory has to be
// aligned if align says so.
func (t *translator) vsrc(a x.Arg, tmp uint32, align bool) (uint32, bool) {
	if v, ok := xmm(a); ok {
		return v, true
	}
	m, ok := a.(x.Mem)
	if !ok {
		return 0, false
	}
	va, ok := t.ea(m)
	if !ok {
		return 0, false
	}
	t.lookup(va, 16, false, align)
	t.loadqx(tmp, t.page, hOff)
	return tmp, true
}

// v3 emits a vector instruction of three registers.
func (t *translator) v3(op, d, n, m uint32) { t.emit(op | m<<16 | n<<5 | d) }

// vmov copies all of a vector register.
func (t *translator) vmov(d, s uint32) {
	if d != s {
		t.v3(0x4ea01c00, d, s, s)
	}
}

// ins puts one element of 1<<size bytes of vector s into vector d.
func (t *translator) ins(size, d, di, s, si uint32) {
	t.emit(0x6e000400 | (di<<1|1)<<size<<16 | si<<size<<11 | s<<5 | d)
}

// A packedOp is the host's instruction for one of the guest's on packed
// integers: with the guest's destination as its first operand, or as its
// second if swap says so.
type packedOp struct {
	word uint32
	swap bool
}

var packedOps = map[x.Op]packedOp{
	x.PUNPCKLBW:  {word: 0x4e003800},
	x.PUNPCKLWD:  {word: 0x4e403800},
	x.PUNPCKLDQ:  {word: 0x4e803800},
	x.PUNPCKLQDQ: {word: 0x4ec03800},
	x.PUNPCKHBW:  {word: 0x4e007800},
	x.PUNPCKHWD:  {word: 0x4e407800},
	x.PUNPCKHDQ:  {word: 0x4e807800},
	x.PUNPCKHQDQ: {word: 0x4ec07800},
	x.UNPCKLPS:   {word: 0x4e803800},
	x.UNPCKHPS:   {word: 0x4e807800},
	x.UNPCKLPD:   {word: 0x4ec03800},
	x.UNPCKHPD:   {word: 0x4ec07800},
	x.PAND:       {word: 0x4e201c00},
	x.ANDPS:      {word: 0x4e201c00},
	x.ANDPD:      {word: 0x4e201c00},
	x.POR:        {word: 0x4ea01c00},
	x.ORPS:       {word: 0x4ea01c00},
	x.ORPD:       {word: 0x4ea01c00},
	x.PXOR:       {word: 0x6e201c00},
	x.XORPS:      {word: 0x6e201c00},
	x.XORPD:      {word: 0x6e201c00},
	x.PANDN:      {word: 0x4e601c00, swap: true},
	x.ANDNPS:     {word: 0x4e601c00, swap: true},
	x.ANDNPD:     {word: 0x4e601c00, swap: true},
	x.PADDB:      {word: 0x4e208400},
	x.PADDW:      {word: 0x4e608400},
	x.PADDD:      {word: 0x4ea08400},
	x.PADDQ:      {word: 0x4ee08400},
	x.PSUBB:      {word: 0x6e208400},
	x.PSUBW:      {word: 0x6e608400},
	x.PSUBD:      {word: 0x6ea08400},
	x.PSUBQ:      {word: 0x6ee08400},
	x.PADDSB:     {word: 0x4e200c00},
	x.PADDSW:     {word: 0x4e600c00},
	x.PADDUSB:    {word: 0x6e200c00},
	x.PADDUSW:    {word: 0x6e600c00},
	x.PSUBSB:     {word: 0x4e202c00},
	x.PSUBSW:     {word: 0x4e602c00},
	x.PSUBUSB:    {word: 0x6e202c00},
	x.PSUBUSW:    {word: 0x6e602c00},
	x.PAVGB:      {word: 0x6e201400},
	x.PAVGW:      {word: 0x6e601400},
	x.PCMPEQB:    {word: 0x6e208c00},
	x.PCMPEQW:    {word: 0x6e608c00},
	x.PCMPEQD:    {word: 0x6ea08c00},
	x.PCMPEQQ:    {word: 0x6ee08c00},
	x.PCMPGTB:    {word: 0x4e203400},
	x.PCMPGTW:    {word: 0x4e603400},
	x.PCMPGTD:    {word: 0x4ea03400},
	x.PCMPGTQ:    {word: 0x4ee03400},
	x.PMULLW:     {word: 0x4e609c00},
	x.PMULLD:     {word: 0x4ea09c00},
	x.PMAXUB:     {word: 0x6e206400},
	x.PMAXUW:     {word: 0x6e606400},
	x.PMAXUD:     {word: 0x6ea06400},
	x.PMINUB:     {word: 0x6e206c00},
	x.PMINUW:     {word: 0x6e606c00},
	x.PMINUD:     {word: 0x6ea06c00},
	x.PMAXSB:     {word: 0x4e206400},
	x.PMAXSW:     {word: 0x4e606400},
	x.PMAXSD:     {word: 0x4ea06400},
	x.PMINSB:     {word: 0x4e206c00},
	x.PMINSW:     {word: 0x4e606c00},
	x.PMINSD:     {word: 0x4ea06c00},
}

// mmx reports whether an operand is one of the registers of MMX, which
// share the names of some instructions of SSE and are the interpreter's.
func mmx(i *x.Inst) bool {
	for _, a := range i.Args {
		if r, ok := a.(x.Reg); ok && r >= x.M0 && r <= x.M7 {
			return true
		}
	}
	return false
}

// vector translates the instructions of SSE that the host has an
// instruction or a few for.
func (t *translator) vector(i *x.Inst) bool {
	if mmx(i) {
		return false
	}
	dst, src := i.Args[0], i.Args[1]
	switch i.Op {
	case x.MOVD, x.MOVQ, x.MOVSD_XMM, x.MOVSS:
		return t.scalarMove(i)
	case x.PCMPISTRI, x.PCMPISTRM, x.PCMPESTRI, x.PCMPESTRM:
		return t.pcmpstr(i)
	case x.MOVDQA, x.MOVAPS, x.MOVAPD, x.MOVDQU, x.MOVUPS, x.MOVUPD, x.LDDQU:
		align := i.Op == x.MOVDQA || i.Op == x.MOVAPS || i.Op == x.MOVAPD
		if d, ok := xmm(dst); ok {
			if m, isMem := src.(x.Mem); isMem {
				va, ok := t.ea(m)
				if !ok {
					return false
				}
				t.lookup(va, 16, false, align)
				t.loadqx(d, t.page, hOff)
				return true
			}
			s, ok := xmm(src)
			if ok {
				t.vmov(d, s)
			}
			return ok
		}
		s, ok := xmm(src)
		m, isMem := dst.(x.Mem)
		if !ok || !isMem {
			return false
		}
		va, ok := t.ea(m)
		if !ok {
			return false
		}
		t.lookup(va, 16, true, align)
		t.storeqx(s, t.page, hOff)
		return true
	case x.MOVLPS, x.MOVLPD, x.MOVHPS, x.MOVHPD:
		high := uint32(0)
		if i.Op == x.MOVHPS || i.Op == x.MOVHPD {
			high = 1
		}
		if m, isMem := dst.(x.Mem); isMem {
			s, ok := xmm(src)
			if !ok {
				return false
			}
			va, ok := t.ea(m)
			if !ok {
				return false
			}
			t.lookup(va, 8, true, false)
			if high == 0 {
				t.storefx(8, s, t.page, hOff)
			} else {
				t.emit(0x4e183c00 | s<<5 | hT0) // the upper eight bytes
				t.storex(8, hT0, t.page, hOff)
			}
			return true
		}
		d, ok := xmm(dst)
		m, isMem := src.(x.Mem)
		if !ok || !isMem {
			return false
		}
		va, ok := t.ea(m)
		if !ok {
			return false
		}
		t.lookup(va, 8, false, false)
		t.loadfx(8, vT0, t.page, hOff)
		t.ins(3, d, high, vT0, 0)
		return true
	case x.MOVHLPS, x.MOVLHPS:
		d, ok := xmm(dst)
		s, ok2 := xmm(src)
		if !ok || !ok2 {
			return false
		}
		if i.Op == x.MOVHLPS {
			t.ins(3, d, 0, s, 1)
		} else {
			t.ins(3, d, 1, s, 0)
		}
		return true
	case x.PMOVMSKB:
		g, w, _, ok := gpr(dst.(x.Reg))
		s, ok2 := xmm(src)
		if !ok || !ok2 || w < 4 {
			return false
		}
		// Each byte's sign to its lowest bit, then the bits of two, four
		// and eight bytes gathered.
		t.emit(0x6f090400 | s<<5 | vT0)
		t.emit(0x6f191400 | vT0<<5 | vT0)
		t.emit(0x6f321400 | vT0<<5 | vT0)
		t.emit(0x6f641400 | vT0<<5 | vT0)
		t.emit(0x0e013c00 | vT0<<5 | g)   // the lower eight
		t.emit(0x0e113c00 | vT0<<5 | hT0) // the upper
		t.rrs(opORR, false, g, g, hT0, 8)
		return true
	case x.PSLLW, x.PSLLD, x.PSLLQ, x.PSRLW, x.PSRLD, x.PSRLQ, x.PSRAW, x.PSRAD:
		imm, constant := src.(x.Imm)
		d, ok := xmm(dst)
		if !constant || !ok {
			return false
		}
		width := uint32(16)
		switch i.Op {
		case x.PSLLD, x.PSRLD, x.PSRAD:
			width = 32
		case x.PSLLQ, x.PSRLQ:
			width = 64
		}
		k := uint32(uint8(imm))
		switch {
		case k == 0:
		case i.Op == x.PSRAW || i.Op == x.PSRAD:
			t.emit(0x4f000400 | (2*width-min(k, width))<<16 | d<<5 | d)
		case k >= width:
			t.v3(0x6e201c00, d, d, d)
		case i.Op == x.PSLLW || i.Op == x.PSLLD || i.Op == x.PSLLQ:
			t.emit(0x4f005400 | (width+k)<<16 | d<<5 | d)
		default:
			t.emit(0x6f000400 | (2*width-k)<<16 | d<<5 | d)
		}
		return true
	case x.PSRLDQ, x.PSLLDQ:
		imm, constant := src.(x.Imm)
		d, ok := xmm(dst)
		if !constant || !ok {
			return false
		}
		k := min(uint32(uint8(imm)), 16)
		switch {
		case k == 16:
			t.v3(0x6e201c00, d, d, d)
		case k == 0:
		case i.Op == x.PSLLDQ:
			t.v3(0x6e201c00, vT0, vT0, vT0)
			t.emit(0x6e000000 | d<<16 | (16-k)<<11 | vT0<<5 | d)
		default:
			t.v3(0x6e201c00, vT0, vT0, vT0)
			t.emit(0x6e000000 | vT0<<16 | k<<11 | d<<5 | d)
		}
		return true
	case x.PSHUFD:
		imm, constant := i.Args[2].(x.Imm)
		d, ok := xmm(dst)
		if !constant || !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		order := uint32(uint8(imm))
		switch order {
		case 0xe4:
			t.vmov(d, s)
		case 0x00:
			t.emit(0x4e040400 | s<<5 | d) // one element, four times
		case 0x44:
			t.emit(0x4e080400 | s<<5 | d) // the lower half, twice
		case 0xee:
			t.emit(0x4e180400 | s<<5 | d) // the upper half, twice
		case 0x4e:
			t.emit(0x6e004000 | s<<16 | s<<5 | d) // the halves exchanged
		default:
			for lane := range uint32(4) {
				t.ins(2, vT1, lane, s, order>>(2*lane)&3)
			}
			t.vmov(d, vT1)
		}
		return true
	case x.PALIGNR:
		imm, constant := i.Args[2].(x.Imm)
		d, ok := xmm(dst)
		if !constant || !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		// The bytes of the source and, above them, the destination's,
		// from byte k on.
		k := uint32(uint8(imm))
		switch {
		case k >= 32:
			t.v3(0x6e201c00, d, d, d)
		case k >= 16:
			t.v3(0x6e201c00, vT1, vT1, vT1)
			t.emit(0x6e000000 | vT1<<16 | (k-16)<<11 | d<<5 | d)
		default:
			t.emit(0x6e000000 | d<<16 | k<<11 | s<<5 | d)
		}
		return true
	case x.PSHUFB:
		d, ok := xmm(dst)
		if !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		// A selector with its top bit set gives zero, and its bits 4 to
		// 6 do not count: the host gives zero for any that is 16 or more.
		t.emit(0x4f04e5e0 | vT1) // MOVI: 0x8f in each byte
		t.v3(0x4e201c00, vT1, s, vT1)
		t.emit(0x4e000000 | vT1<<16 | d<<5 | d) // TBL
		return true
	case x.PTEST:
		d, ok := xmm(dst)
		if !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		// Zero says that the two have no bit in common, the carry that
		// the source has none outside the destination. Every other flag
		// is clear.
		t.movImm(hPF, 1)
		t.movImm(hAF, 1)
		t.v3(0x4e201c00, vT1, d, s)
		t.emit(0x6e30a800 | vT1<<5 | vT1) // the largest byte
		t.emit(0x1e260000 | vT1<<5 | hA)
		if d == s {
			// Nothing of a register is outside itself.
			t.rrr(opANDS, false, zr, hA, hA)
			t.carry = false
			return true
		}
		t.v3(0x4e601c00, vT2, s, d)
		t.emit(0x6e30a800 | vT2<<5 | vT2)
		t.emit(0x1e260000 | vT2<<5 | hC)
		// A sum that is zero for no common bit, and carries if the source
		// has a bit outside: the carry is the guest's inverted.
		t.rrr(opSUBS, false, zr, hC, zr)
		t.csetm(hT0, cNE)
		t.cset(hT1, cNE)
		t.rrr(opSUBS, false, zr, hA, zr)
		t.emit(0x1a800400 | hT1<<16 | cEQ<<12 | hT1<<5 | hT1) // one more if not zero
		t.rrr(opADDS, false, zr, hT0, hT1)
		t.carry = false
		return true
	case x.PMOVZXBW, x.PMOVZXBD, x.PMOVZXBQ, x.PMOVZXWD, x.PMOVZXWQ, x.PMOVZXDQ,
		x.PMOVSXBW, x.PMOVSXBD, x.PMOVSXBQ, x.PMOVSXWD, x.PMOVSXWQ, x.PMOVSXDQ:
		return t.widen(i)
	case x.PEXTRB, x.PEXTRW, x.PEXTRD, x.PEXTRQ:
		return t.extract(i)
	case x.PINSRB, x.PINSRW, x.PINSRD, x.PINSRQ:
		return t.insert(i)
	case x.PSHUFLW, x.PSHUFHW:
		imm, constant := i.Args[2].(x.Imm)
		d, ok := xmm(dst)
		if !constant || !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		// Four words of one half in another order, and the other half.
		base := uint32(0)
		if i.Op == x.PSHUFHW {
			base = 4
		}
		t.vmov(vT1, s)
		for lane := range uint32(4) {
			if from := uint32(imm) >> (2 * lane) & 3; from != lane {
				t.ins(1, vT1, base+lane, s, base+from)
			}
		}
		t.vmov(d, vT1)
		return true
	case x.SHUFPS, x.SHUFPD:
		imm, constant := i.Args[2].(x.Imm)
		d, ok := xmm(dst)
		if !constant || !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		// The lower half of the result is of the destination's numbers,
		// the upper of the source's.
		if i.Op == x.SHUFPD {
			t.ins(3, vT1, 0, d, uint32(imm)&1)
			t.ins(3, vT1, 1, s, uint32(imm)>>1&1)
		} else {
			for lane := range uint32(4) {
				from := d
				if lane >= 2 {
					from = s
				}
				t.ins(2, vT1, lane, from, uint32(imm)>>(2*lane)&3)
			}
		}
		t.vmov(d, vT1)
		return true
	case x.MOVMSKPD, x.MOVMSKPS:
		g, w, _, ok := gpr(dst.(x.Reg))
		s, ok2 := xmm(src)
		if !ok || !ok2 || w < 4 {
			return false
		}
		if i.Op == x.MOVMSKPD {
			t.emit(0x4e083c00 | s<<5 | hT0)
			t.emit(0x4e183c00 | s<<5 | hA)
			t.lsr(true, hT0, hT0, 63)
			t.lsr(true, hA, hA, 63)
			t.rrs(opORR, false, g, hT0, hA, 1)
			return true
		}
		// Each sign to the lowest bit of its number, then two of them
		// side by side.
		t.emit(0x6f000400 | 33<<16 | s<<5 | vT0)
		t.emit(0x6f001400 | 97<<16 | vT0<<5 | vT0)
		t.emit(0x0e013c00 | vT0<<5 | g)
		t.emit(0x0e113c00 | vT0<<5 | hT0)
		t.rrs(opORR, false, g, g, hT0, 2)
		return true
	case x.PACKSSWB, x.PACKUSWB, x.PACKSSDW, x.PACKUSDW:
		d, ok := xmm(dst)
		if !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		// Each operand narrowed to half the result, with the limits of
		// what the halves hold.
		narrow := uint32(0x0e214800)
		switch i.Op {
		case x.PACKUSWB:
			narrow = 0x2e212800
		case x.PACKSSDW:
			narrow = 0x0e614800
		case x.PACKUSDW:
			narrow = 0x2e612800
		}
		t.emit(narrow | d<<5 | vT1)
		t.emit(narrow | 1<<30 | s<<5 | vT1)
		t.vmov(d, vT1)
		return true
	case x.PMULUDQ, x.PMULDQ, x.PMULHW, x.PMULHUW, x.PMADDWD:
		d, ok := xmm(dst)
		if !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		if i.Op == x.PMULUDQ || i.Op == x.PMULDQ {
			// The lower halves of the two numbers of each operand.
			long := uint32(0x2ea0c000)
			if i.Op == x.PMULDQ {
				long = 0x0ea0c000
			}
			t.emit(0x0ea12800 | d<<5 | vT1)
			t.emit(0x0ea12800 | s<<5 | vT2)
			t.v3(long, d, vT1, vT2)
			return true
		}
		// All of each product, of the lower and of the upper four words.
		long := uint32(0x0e60c000)
		if i.Op == x.PMULHUW {
			long = 0x2e60c000
		}
		t.v3(long, vT1, d, s)
		t.v3(long|1<<30, vT2, d, s)
		if i.Op == x.PMADDWD {
			t.v3(0x4ea0bc00, d, vT1, vT2) // the sums of two products each
		} else {
			t.v3(0x4e405800, d, vT1, vT2) // their upper halves
		}
		return true
	case x.PSADBW:
		d, ok := xmm(dst)
		if !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		t.v3(0x6e207400, vT1, d, s)       // the differences
		t.emit(0x6e202800 | vT1<<5 | vT1) // and their sums by two, four and eight
		t.emit(0x6e602800 | vT1<<5 | vT1)
		t.emit(0x6ea02800 | vT1<<5 | d)
		return true
	case x.MOVDDUP:
		d, ok := xmm(dst)
		if !ok {
			return false
		}
		s, isReg := xmm(src)
		if !isReg {
			m, isMem := src.(x.Mem)
			if !isMem {
				return false
			}
			va, ok := t.ea(m)
			if !ok {
				return false
			}
			t.lookup(va, 8, false, false)
			t.loadfx(8, vT0, t.page, hOff)
			s = vT0
		}
		t.emit(0x4e080400 | s<<5 | d)
		return true
	case x.MOVSLDUP, x.MOVSHDUP:
		d, ok := xmm(dst)
		if !ok {
			return false
		}
		s, ok := t.vsrc(src, vT0, true)
		if !ok {
			return false
		}
		if i.Op == x.MOVSLDUP {
			t.v3(0x4e802800, d, s, s)
		} else {
			t.v3(0x4e806800, d, s, s)
		}
		return true
	case x.CRC32:
		g, w, _, ok := gpr(dst.(x.Reg))
		n := widthOf(i, src)
		if !ok || w < 4 || !cpu.ARM64.HasCRC32 {
			return false
		}
		v, ok := t.value(src, n, hT1)
		if !ok {
			return false
		}
		word := uint32(0x1ac05000) | uint32(bits.TrailingZeros(uint(n)))<<10
		if n == 8 {
			word |= 1 << 31
		}
		t.emit(word | v<<16 | g<<5 | g)
		return true
	}
	if f, isFloat := floatOps[i.Op]; isFloat {
		return t.float(i, f)
	}
	p, packed := packedOps[i.Op]
	if !packed {
		return false
	}
	d, ok := xmm(dst)
	if !ok {
		return false
	}
	s, ok := t.vsrc(src, vT0, true)
	if !ok {
		return false
	}
	if p.swap {
		t.v3(p.word, d, s, d)
	} else {
		t.v3(p.word, d, d, s)
	}
	return true
}

// scalarMove translates MOVD, MOVQ, MOVSS and MOVSD. Between two XMM
// registers MOVSS and MOVSD leave the rest of the destination as it is;
// every other move to a register clears it.
func (t *translator) scalarMove(i *x.Inst) bool {
	dst, src := i.Args[0], i.Args[1]
	n := 8
	if i.Op == x.MOVD || i.Op == x.MOVSS {
		n = 4
	}
	size := uint32(bits.TrailingZeros(uint(n)))
	if d, ok := xmm(dst); ok {
		switch s := src.(type) {
		case x.Mem:
			va, ok := t.ea(s)
			if !ok {
				return false
			}
			t.lookup(va, n, false, false)
			t.loadfx(n, d, t.page, hOff)
		case x.Reg:
			if v, isXMM := xmm(s); isXMM {
				if i.Op == x.MOVSS || i.Op == x.MOVSD_XMM {
					t.ins(size, d, 0, v, 0)
				} else {
					t.emit(0x1e604000 | v<<5 | d) // FMOV D, D clears the rest
				}
				return true
			}
			g, w, _, ok := gpr(s)
			if !ok || w != n {
				return false
			}
			if n == 8 {
				t.emit(0x9e670000 | g<<5 | d)
			} else {
				t.emit(0x1e270000 | g<<5 | d)
			}
		default:
			return false
		}
		return true
	}
	s, ok := xmm(src)
	if !ok {
		return false
	}
	switch d := dst.(type) {
	case x.Mem:
		va, ok := t.ea(d)
		if !ok {
			return false
		}
		t.lookup(va, n, true, false)
		t.storefx(n, s, t.page, hOff)
	case x.Reg:
		g, w, _, ok := gpr(d)
		if !ok || w != n {
			return false
		}
		if n == 8 {
			t.emit(0x9e660000 | s<<5 | g)
		} else {
			t.emit(0x1e260000 | s<<5 | g)
		}
	default:
		return false
	}
	return true
}

// A floatOp says how an instruction of SSE on floating-point numbers is
// translated: the host's instruction for it, how many bytes a number has,
// and whether the instruction is on all the numbers of its operands.
type floatOp struct {
	kind   uint8
	word   uint32
	n      int
	packed bool
}

const (
	fArith   = iota // two operands, and a result that may be a NaN
	fSelect         // the smaller or the larger of two
	fRoot           // the square root
	fFromInt        // a number from a general register or memory
	fToInt          // an integer to a general register, rounded
	fTrunc          // an integer to a general register, cut off
	fWidth          // a number of the other width
	fCompare        // flags from two numbers
)

var floatOps = map[x.Op]floatOp{
	x.ADDSD: {fArith, 0x1e602800, 8, false}, x.ADDSS: {fArith, 0x1e202800, 4, false},
	x.SUBSD: {fArith, 0x1e603800, 8, false}, x.SUBSS: {fArith, 0x1e203800, 4, false},
	x.MULSD: {fArith, 0x1e600800, 8, false}, x.MULSS: {fArith, 0x1e200800, 4, false},
	x.DIVSD: {fArith, 0x1e601800, 8, false}, x.DIVSS: {fArith, 0x1e201800, 4, false},
	x.MINSD: {fSelect, 0x1e605800, 8, false}, x.MINSS: {fSelect, 0x1e205800, 4, false},
	x.MAXSD: {fSelect, 0x1e604800, 8, false}, x.MAXSS: {fSelect, 0x1e204800, 4, false},
	x.SQRTSD: {fRoot, 0x1e61c000, 8, false}, x.SQRTSS: {fRoot, 0x1e21c000, 4, false},
	x.ADDPD: {fArith, 0x4e60d400, 8, true}, x.ADDPS: {fArith, 0x4e20d400, 4, true},
	x.SUBPD: {fArith, 0x4ee0d400, 8, true}, x.SUBPS: {fArith, 0x4ea0d400, 4, true},
	x.MULPD: {fArith, 0x6e60dc00, 8, true}, x.MULPS: {fArith, 0x6e20dc00, 4, true},
	x.DIVPD: {fArith, 0x6e60fc00, 8, true}, x.DIVPS: {fArith, 0x6e20fc00, 4, true},
	x.MINPD: {fSelect, 0x4ee0f400, 8, true}, x.MINPS: {fSelect, 0x4ea0f400, 4, true},
	x.MAXPD: {fSelect, 0x4e60f400, 8, true}, x.MAXPS: {fSelect, 0x4e20f400, 4, true},
	x.SQRTPD: {fRoot, 0x6ee1f800, 8, true}, x.SQRTPS: {fRoot, 0x6ea1f800, 4, true},
	x.CVTSI2SD: {fFromInt, 0x1e620000, 8, false}, x.CVTSI2SS: {fFromInt, 0x1e220000, 4, false},
	x.CVTSD2SI: {fToInt, 0x9e780000, 8, false}, x.CVTSS2SI: {fToInt, 0x9e380000, 4, false},
	x.CVTTSD2SI: {fTrunc, 0x9e780000, 8, false}, x.CVTTSS2SI: {fTrunc, 0x9e380000, 4, false},
	x.CVTSD2SS: {fWidth, 0x1e624000, 8, false}, x.CVTSS2SD: {fWidth, 0x1e22c000, 4, false},
	x.UCOMISD: {fCompare, 0x1e602000, 8, false}, x.UCOMISS: {fCompare, 0x1e202000, 4, false},
	x.COMISD: {fCompare, 0x1e602010, 8, false}, x.COMISS: {fCompare, 0x1e202010, 4, false},
}

// fsrc returns a vector register with operand a, a number of n bytes or 16
// bytes of them: the guest's register or tmp with what memory has.
func (t *translator) fsrc(a x.Arg, f floatOp, tmp uint32) (uint32, bool) {
	if f.packed {
		return t.vsrc(a, tmp, true)
	}
	if v, ok := xmm(a); ok {
		return v, true
	}
	m, ok := a.(x.Mem)
	if !ok {
		return 0, false
	}
	va, ok := t.ea(m)
	if !ok {
		return 0, false
	}
	t.lookup(va, f.n, false, false)
	t.loadfx(f.n, tmp, t.page, hOff)
	return tmp, true
}

// keep puts the result in vT1 into d: all of it, or the one number of an
// instruction that leaves the rest of its destination alone.
func (t *translator) keep(d uint32, f floatOp) {
	if f.packed {
		t.vmov(d, vT1)
	} else {
		t.ins(uint32(bits.TrailingZeros(uint(f.n))), d, 0, vT1, 0)
	}
}

// ordered leaves in hA all ones if no number of v is a NaN: of the one
// number, or of all of them. It uses vT2 and hC.
func (t *translator) ordered(v uint32, f floatOp) {
	double := uint32(0)
	if f.n == 8 {
		double = 1 << 22
	}
	if !f.packed {
		t.emit(0x5e20e400 | double | v<<16 | v<<5 | vT2) // FCMEQ, one number
		if f.n == 8 {
			t.emit(0x9e660000 | vT2<<5 | hA)
		} else {
			t.emit(0x1e260000 | vT2<<5 | hA)
			t.sbfx(true, hA, hA, 0, 32)
		}
		return
	}
	t.emit(0x4e20e400 | double | v<<16 | v<<5 | vT2) // FCMEQ, all of them
	t.emit(0x4e083c00 | vT2<<5 | hA)                 // the lower half
	t.emit(0x4e183c00 | vT2<<5 | hC)                 // the upper
	t.rrr(opAND, true, hA, hA, hC)
}

// float translates an instruction of SSE on floating-point numbers. With
// the processor's alternate handling the host's instruction is the
// guest's. Without it the host's NaNs are others than the guest's: an
// instruction whose result is one starts again on the interpreter, and one
// that picks an operand does so by a comparison.
func (t *translator) float(i *x.Inst, f floatOp) bool {
	dst, src := i.Args[0], i.Args[1]
	step := func(at int) {
		t.late = append(t.late, late{kind: lateStep, at: at, k: t.n, off: t.ti.off, carry: t.carry})
	}
	size := uint32(bits.TrailingZeros(uint(f.n)))
	if _, mem := src.(x.Mem); mem {
		// It may start again after a look at the table, from Go.
		t.fpOn = false
	}
	t.fp()
	switch f.kind {
	case fArith, fSelect, fRoot:
		d, ok := xmm(dst)
		if !ok {
			return false
		}
		s, ok := t.fsrc(src, f, vT0)
		if !ok {
			return false
		}
		one := f.kind == fRoot
		if hostAFP {
			if one {
				t.emit(f.word | s<<5 | d)
			} else {
				t.v3(f.word, d, d, s)
			}
			return true
		}
		if f.kind == fSelect {
			// The first operand if it is less (or more), else the
			// second: also for a NaN and for two zeros.
			greater := uint32(0x7ea0e400) // FCMGT, one number
			if f.packed {
				greater = 0x6ea0e400
			}
			if f.n == 8 {
				greater |= 1 << 22
			}
			if i.Op == x.MINSD || i.Op == x.MINSS || i.Op == x.MINPD || i.Op == x.MINPS {
				t.v3(greater, vT1, s, d)
			} else {
				t.v3(greater, vT1, d, s)
			}
			t.v3(0x6e601c00, vT1, d, s) // BSL
			t.keep(d, f)
			return true
		}
		if one {
			t.emit(f.word | s<<5 | vT1)
		} else {
			t.v3(f.word, vT1, d, s)
		}
		t.ordered(vT1, f)
		t.addImm(true, hA, hA, 1, hA)
		step(t.cbnz(true, hA))
		t.keep(d, f)
		return true
	case fFromInt:
		d, ok := xmm(dst)
		w := widthOf(i, src)
		if !ok || w != 4 && w != 8 {
			return false
		}
		v, ok := t.value(src, w, hT0)
		if !ok {
			return false
		}
		word := f.word
		if w == 8 {
			word |= 1 << 31
		}
		if hostAFP {
			t.emit(word | v<<5 | d)
			return true
		}
		t.emit(word | v<<5 | vT1)
		t.keep(d, f)
		return true
	case fWidth:
		d, ok := xmm(dst)
		if !ok {
			return false
		}
		s, ok := t.fsrc(src, f, vT0)
		if !ok {
			return false
		}
		if hostAFP {
			t.emit(f.word | s<<5 | d)
			return true
		}
		t.emit(f.word | s<<5 | vT1)
		t.ins(size^1, d, 0, vT1, 0)
		return true
	case fToInt, fTrunc:
		g, w, _, ok := gpr(dst.(x.Reg))
		if !ok || w != 4 && w != 8 {
			return false
		}
		s, ok := t.fsrc(src, f, vT0)
		if !ok {
			return false
		}
		if s == vT0 {
			// The comparisons of its bits below take vT0.
			t.vmov(vT1, s)
			s = vT1
		}
		if f.kind == fToInt {
			if w == 4 && f.n == 8 {
				// A double that may not fit in 32 bits is the
				// interpreter's: rounded first, it would be flagged
				// inexact as well as invalid.
				t.vexBeyond([]uint32{s}, 8, true, 0x41dfffffffc00000) // 2^31-1
				step(t.cbnz(true, hA))
			}
			// To an integer as FPCR rounds, which is as the guest's
			// MXCSR says, and inexact if the number is not one.
			frintx := uint32(0x1e274000)
			if f.n == 8 {
				frintx = 0x1e674000
			}
			t.emit(frintx | s<<5 | vT1)
			s = vT1
		}
		// To as many bits as the register has: the host then raises
		// the invalid operation for a number that does not fit, as the
		// guest's processor does, and not also the inexact result.
		word := f.word
		if w == 4 {
			word &^= 1 << 31
		}
		t.emit(word | s<<5 | hT2)
		t.vexNaN(s, s, false, f.n, true)
		// The guest's processor has one integer for all that does not
		// fit, the most negative one. The host gives zero for a NaN and
		// the nearest integer for a number that is too large: the
		// largest. A double or float that converts to the largest of 64
		// bits is too large; for 32 bits, its bits say whether it is.
		t.logic(opEORi, opEOR, w == 8, hC, hT2, 1<<(8*w-1)-1, hC)
		nan := t.cbnz(true, hA)
		fits := t.cbnz(true, hC)
		largest := -1
		if w == 4 {
			if f.n == 8 {
				t.emit(0x9e660000 | s<<5 | hC) // FMOV, the bits of the double
				t.movImm(hB, 0x41e0000000000000)
			} else {
				t.emit(0x1e260000 | s<<5 | hC)
				t.movImm(hB, 0x4f000000)
			}
			t.rrr(opSUB, true, hC, hC, hB)
			largest = t.tbnz(hC, 63) // below 2^31
		}
		t.bind(nan)
		t.movImm(hT2, 1<<(8*w-1))
		t.bind(fits)
		if largest >= 0 {
			t.bind(largest)
		}
		t.mov(w == 8, g, hT2)
		return true
	case fCompare:
		a, ok := xmm(dst)
		if !ok {
			return false
		}
		s, ok := t.fsrc(src, f, vT0)
		if !ok {
			return false
		}
		t.emit(f.word | s<<16 | a<<5)
		// Parity says that one of them is a NaN; no auxiliary carry.
		t.cset(hPF, cVC)
		t.mov(true, hAF, hPF)
		if hostFlagM2 {
			t.emit(0xd500405f) // AXFLAG
		} else {
			// Zero also for a NaN, and no carry for one; nothing else.
			t.mrsNZCV(hB)
			t.lsl(true, hA, hB, 2)
			t.rrr(opORR, true, hA, hA, hB)
			t.logic(opANDi, opAND, true, hA, hA, 1<<30, hC)
			t.rrs(opBIC, true, hC, hB, hB, 1)
			t.logic(opANDi, opAND, true, hC, hC, 1<<29, hB)
			t.rrr(opORR, true, hA, hA, hC)
			t.msrNZCV(hA)
		}
		t.carry = false
		return true
	}
	return false
}

// laneOf returns the size of the element that a PEXTR or PINSR moves, as
// the power of two of its bytes, and how many of them a register has.
func laneOf(op x.Op) (size, count uint32) {
	switch op {
	case x.PEXTRB, x.PINSRB:
		return 0, 16
	case x.PEXTRW, x.PINSRW:
		return 1, 8
	case x.PEXTRD, x.PINSRD:
		return 2, 4
	}
	return 3, 2
}

// extract translates PEXTRB, PEXTRW, PEXTRD and PEXTRQ: one element of an
// XMM register, to a general register with nothing above it, or to memory.
func (t *translator) extract(i *x.Inst) bool {
	size, count := laneOf(i.Op)
	s, ok := xmm(i.Args[1])
	imm, constant := i.Args[2].(x.Imm)
	if !ok || !constant {
		return false
	}
	index := uint32(imm) & (count - 1)
	word := 0x0e003c00 | (index<<1|1)<<size<<16 | s<<5
	if size == 3 {
		word |= 1 << 30
	}
	switch d := i.Args[0].(type) {
	case x.Reg:
		g, w, _, ok := gpr(d)
		if !ok || w < 4 {
			return false
		}
		t.emit(word | g)
	case x.Mem:
		va, ok := t.ea(d)
		if !ok {
			return false
		}
		t.lookup(va, 1<<size, true, false)
		t.emit(word | hT0)
		t.storex(1<<size, hT0, t.page, hOff)
	default:
		return false
	}
	return true
}

// insert translates PINSRB, PINSRW, PINSRD and PINSRQ.
func (t *translator) insert(i *x.Inst) bool {
	size, count := laneOf(i.Op)
	d, ok := xmm(i.Args[0])
	imm, constant := i.Args[2].(x.Imm)
	if !ok || !constant {
		return false
	}
	var v uint32
	switch a := i.Args[1].(type) {
	case x.Reg:
		g, w, _, ok := gpr(a)
		if !ok || w < 4 {
			return false
		}
		v = g
	case x.Mem:
		va, ok := t.ea(a)
		if !ok {
			return false
		}
		t.lookup(va, 1<<size, false, false)
		t.loadx(1<<size, hT0, t.page, hOff)
		v = hT0
	default:
		return false
	}
	index := uint32(imm) & (count - 1)
	t.emit(0x4e001c00 | (index<<1|1)<<size<<16 | v<<5 | d)
	return true
}

// widen translates PMOVZX and PMOVSX: the lower elements of the source,
// each in an element of twice, four or eight times its size.
func (t *translator) widen(i *x.Inst) bool {
	var from, steps uint32 // the power of two of an element's bytes, and how often it doubles
	signed := false
	switch i.Op {
	case x.PMOVSXBW, x.PMOVSXBD, x.PMOVSXBQ, x.PMOVSXWD, x.PMOVSXWQ, x.PMOVSXDQ:
		signed = true
	}
	switch i.Op {
	case x.PMOVZXBW, x.PMOVSXBW:
		from, steps = 0, 1
	case x.PMOVZXBD, x.PMOVSXBD:
		from, steps = 0, 2
	case x.PMOVZXBQ, x.PMOVSXBQ:
		from, steps = 0, 3
	case x.PMOVZXWD, x.PMOVSXWD:
		from, steps = 1, 1
	case x.PMOVZXWQ, x.PMOVSXWQ:
		from, steps = 1, 2
	default:
		from, steps = 2, 1
	}
	d, ok := xmm(i.Args[0])
	if !ok {
		return false
	}
	s, isReg := xmm(i.Args[1])
	if !isReg {
		// As many bytes as the result has elements of the source.
		m, isMem := i.Args[1].(x.Mem)
		if !isMem {
			return false
		}
		va, ok := t.ea(m)
		if !ok {
			return false
		}
		n := 8 >> (steps - 1)
		t.lookup(va, n, false, false)
		t.loadfx(n, vT0, t.page, hOff)
		s = vT0
	}
	long := uint32(0x2f00a400) // USHLL by nothing
	if signed {
		long = 0x0f00a400
	}
	for k := range steps {
		t.emit(long | 8<<(from+k)<<16 | s<<5 | d)
		s = d
	}
	return true
}
