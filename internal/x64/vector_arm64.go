package x64

import (
	"math/bits"
	"unsafe"

	x "golang.org/x/arch/x86/x86asm"
	"golang.org/x/sys/cpu"
)

// Vector results use the low half of the YMM slot, preserving the upper
// half as required for legacy SSE. V0 and V1 are the two operands.
func (a *armAsm) vectorArg(i *x.Inst, arg x.Arg, v uint32, store bool) bool {
	base, off := uint32(0), 0
	switch op := arg.(type) {
	case x.Reg:
		if op < x.X0 || op > x.X15 {
			return false
		}
		off = int(unsafe.Offsetof(registers{}.ymm)) + int(op-x.X0)*32
	case x.Mem:
		if !a.address(op, i.AddrSize, true) {
			return false
		}
		a.lookup(16, store)
		base = hostReg
	default:
		return false
	}
	word := uint32(0x3dc00000) // LDR Qv
	if store {
		word = 0x3d800000
	}
	a.emit(word | uint32(off/16)<<10 | base<<5 | v)
	return true
}

type armPackedOp struct {
	word    uint32
	feature uint64
}

// NEON three-register instructions with V0 as the destination and first
// source and V1 as the second source. The element size is in bits 23:22.
var armPacked = map[x.Op]armPackedOp{
	x.PUNPCKLBW:  {0x4e013800, 0},
	x.PUNPCKLWD:  {0x4e413800, 0},
	x.PUNPCKLDQ:  {0x4e813800, 0},
	x.PUNPCKLQDQ: {0x4ec13800, 0},
	x.PUNPCKHBW:  {0x4e017800, 0},
	x.PUNPCKHWD:  {0x4e417800, 0},
	x.PUNPCKHDQ:  {0x4e817800, 0},
	x.PUNPCKHQDQ: {0x4ec17800, 0},
	x.PAND:       {0x4e211c00, 0},
	x.ANDPS:      {0x4e211c00, 0},
	x.ANDPD:      {0x4e211c00, 0},
	x.POR:        {0x4ea11c00, 0},
	x.ORPS:       {0x4ea11c00, 0},
	x.ORPD:       {0x4ea11c00, 0},
	x.PXOR:       {0x6e211c00, 0},
	x.XORPS:      {0x6e211c00, 0},
	x.XORPD:      {0x6e211c00, 0},
	x.PANDN:      {0x4e601c20, 0},
	x.ANDNPS:     {0x4e601c20, 0},
	x.ANDNPD:     {0x4e601c20, 0},
	x.PADDB:      {0x4e218400, 0},
	x.PADDW:      {0x4e618400, 0},
	x.PADDD:      {0x4ea18400, 0},
	x.PADDQ:      {0x4ee18400, 0},
	x.PSUBB:      {0x6e218400, 0},
	x.PSUBW:      {0x6e618400, 0},
	x.PSUBD:      {0x6ea18400, 0},
	x.PSUBQ:      {0x6ee18400, 0},
	x.PCMPEQB:    {0x6e218c00, 0},
	x.PCMPEQW:    {0x6e618c00, 0},
	x.PCMPEQD:    {0x6ea18c00, 0},
	x.PCMPEQQ:    {0x6ee18c00, isaSSE41},
	x.PCMPGTB:    {0x4e213400, 0},
	x.PCMPGTW:    {0x4e613400, 0},
	x.PCMPGTD:    {0x4ea13400, 0},
	x.PCMPGTQ:    {0x4ee13400, isaSSE42},
	x.PMULLW:     {0x4e619c00, 0},
	x.PMULLD:     {0x4ea19c00, isaSSE41},
	x.PMAXUB:     {0x6e216400, 0},
	x.PMAXUW:     {0x6e616400, isaSSE41},
	x.PMAXUD:     {0x6ea16400, isaSSE41},
	x.PMINUB:     {0x6e216c00, 0},
	x.PMINUW:     {0x6e616c00, isaSSE41},
	x.PMINUD:     {0x6ea16c00, isaSSE41},
	x.PMAXSB:     {0x4e216400, isaSSE41},
	x.PMAXSW:     {0x4e616400, 0},
	x.PMAXSD:     {0x4ea16400, isaSSE41},
	x.PMINSB:     {0x4e216c00, isaSSE41},
	x.PMINSW:     {0x4e616c00, 0},
	x.PMINSD:     {0x4ea16c00, isaSSE41},
}

func (a *armAsm) vector(i *x.Inst) bool {
	dst, src := i.Args[0], i.Args[1]
	switch i.Op {
	case x.MOVD, x.MOVQ, x.MOVSD_XMM, x.MOVSS:
		return a.scalarMove(i)
	case x.PMOVMSKB:
		r, ok := dst.(x.Reg)
		if !ok || !a.vectorArg(i, src, 0, false) {
			return false
		}
		// Shift each byte's sign bit to bit zero, then gather pairs,
		// groups of four, and groups of eight with USRA.
		a.emit(0x6f090400)
		a.emit(0x6f191400)
		a.emit(0x6f321400)
		a.emit(0x6f641400)
		a.emit(0x0e013c04) // UMOV W4,V0.B[0]
		a.emit(0x0e113c06) // UMOV W6,V0.B[8]
		a.rr(0xaa002000, result, result, tmp)
		return a.writeReg(r, result)
	case x.PSLLW, x.PSLLD, x.PSLLQ, x.PSRLW, x.PSRLD, x.PSRLQ, x.PSRAW, x.PSRAD:
		imm, ok := src.(x.Imm)
		if !ok || !a.vectorArg(i, dst, 0, false) {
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
			a.emit(0x4f000400 | (2*width-min(k, width))<<16)
		case k >= width:
			a.emit(0x6e201c00) // EOR V0,V0,V0
		case i.Op == x.PSLLW || i.Op == x.PSLLD || i.Op == x.PSLLQ:
			a.emit(0x4f005400 | (width+k)<<16)
		default:
			a.emit(0x6f000400 | (2*width-k)<<16)
		}
		return a.vectorArg(i, dst, 0, true)
	case x.PSRLDQ, x.PSLLDQ:
		imm, ok := src.(x.Imm)
		if !ok || !a.vectorArg(i, dst, 0, false) {
			return false
		}
		k := min(uint32(uint8(imm)), 16)
		if k == 16 {
			a.emit(0x6e201c00)
		} else if k != 0 {
			a.emit(0x6e211c21)
			if i.Op == x.PSLLDQ {
				a.emit(0x6e000020 | (16-k)<<11)
			} else {
				a.emit(0x6e010000 | k<<11)
			}
		}
		return a.vectorArg(i, dst, 0, true)
	case x.PSHUFD:
		imm, ok := i.Args[2].(x.Imm)
		a.start.align = true
		if !ok || !a.vectorArg(i, src, 0, false) {
			return false
		}
		for lane := uint32(0); lane < 4; lane++ {
			from := uint32(imm) >> (2 * lane) & 3
			// INS V1.S[lane],V0.S[from]
			a.emit(0x6e040401 | lane<<19 | from<<13)
		}
		return a.vectorArg(i, dst, 1, true)

	case x.PALIGNR:
		if a.isa&isaSSSE3 == 0 {
			return false
		}
		a.start.align = true
		if !a.vectorArg(i, dst, 0, false) || !a.vectorArg(i, src, 1, false) {
			return false
		}
		k := uint32(uint8(i.Args[2].(x.Imm)))
		switch {
		case k >= 32:
			a.emit(0x6e201c00)
		case k >= 16:
			a.emit(0x6e211c21)
			a.emit(0x6e010000 | (k-16)<<11)
		default:
			a.emit(0x6e000020 | k<<11)
		}
		return a.vectorArg(i, dst, 0, true)

	case x.CRC32:
		if a.isa&isaSSE42 == 0 || !cpu.ARM64.HasCRC32 {
			return false
		}
		r, ok := dst.(x.Reg)
		n := armWidth(i, src)
		if !ok || !a.readReg(lhs, r) || !a.operand(i, src, n, rhs) {
			return false
		}
		word := uint32(0x1ac35044) | uint32(bits.TrailingZeros(uint(n)))<<10
		if n == 8 {
			word |= 1 << 31
		}
		a.emit(word)
		return a.writeReg(r, result)
	case x.MOVDQA, x.MOVAPS, x.MOVAPD, x.MOVDQU, x.MOVUPS, x.MOVUPD, x.LDDQU:
		if i.Op == x.LDDQU && a.isa&isaSSE3 == 0 {
			return false
		}
		a.start.align = i.Op == x.MOVDQA || i.Op == x.MOVAPS || i.Op == x.MOVAPD
		return a.vectorArg(i, src, 0, false) && a.vectorArg(i, dst, 0, true)
	}
	p, packed := armPacked[i.Op]
	shuffle := i.Op == x.PSHUFB && a.isa&isaSSSE3 != 0
	if !shuffle && (!packed || p.feature&^a.isa != 0) {
		return false
	}
	a.start.align = true
	if !a.vectorArg(i, dst, 0, false) || !a.vectorArg(i, src, 1, false) {
		return false
	}
	if shuffle {
		a.emit(0x4f04e5e2) // MOVI V2.16B,#0x8f: ignore selector bits 6:4
		a.emit(0x4e221c21) // AND V1,V1,V2
		a.emit(0x4e010000) // TBL V0.16B,{V0.16B},V1.16B
	} else {
		a.emit(p.word)
	}
	return a.vectorArg(i, dst, 0, true)
}

// Legacy scalar MOVSS/MOVSD preserve the rest of an XMM register for
// register-to-register moves and zero it for loads. MOVD/MOVQ zero it
// for both sources. Write just 4 or 8 bytes on stores to guest memory.
func (a *armAsm) scalarMove(i *x.Inst) bool {
	dst, src := i.Args[0], i.Args[1]
	n := 8
	if i.Op == x.MOVD || i.Op == x.MOVSS {
		n = 4
	}
	r, reg := src.(x.Reg)
	xmmSrc := reg && r >= x.X0 && r <= x.X15
	if xmmSrc {
		off := int(unsafe.Offsetof(registers{}.ymm)) + int(r-x.X0)*32
		a.load(n, result, 0, off)
	} else if !a.operand(i, src, n, result) {
		return false
	}
	if to, ok := dst.(x.Reg); ok && to >= x.X0 && to <= x.X15 {
		if xmmSrc && (i.Op == x.MOVSS || i.Op == x.MOVSD_XMM) {
			off := int(unsafe.Offsetof(registers{}.ymm)) + int(to-x.X0)*32
			a.store(n, result, 0, off)
			return true
		}
		a.emit(0x9e670080) // FMOV D0,X4 clears the upper half of Q0
		return a.vectorArg(i, dst, 0, true)
	}
	return xmmSrc && a.dest(i, dst, n, result)
}
