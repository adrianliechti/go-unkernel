package x64

import (
	"hash/crc32"
	"math/bits"
	"os"

	x "golang.org/x/arch/x86/x86asm"
)

// These bits are the kernel's kw_x64_set_isa ABI. Linux queries SupportedISA
// at boot, then applies kw.x86isa before exporting the features to user space.
const (
	isaSSE3     uint64 = 1 << 0
	isaSSSE3    uint64 = 1 << 2
	isaFMA      uint64 = 1 << 3
	isaCX16     uint64 = 1 << 4
	isaSSE41    uint64 = 1 << 5
	isaSSE42    uint64 = 1 << 6
	isaMOVBE    uint64 = 1 << 7
	isaPOPCNT   uint64 = 1 << 8
	isaXSAVE    uint64 = 1 << 10
	isaAVX      uint64 = 1 << 11
	isaF16C     uint64 = 1 << 12
	isaBMI1     uint64 = 1 << 14
	isaAVX2     uint64 = 1 << 15
	isaBMI2     uint64 = 1 << 16
	isaLZCNT    uint64 = 1 << 19
	isaLAHF     uint64 = 1 << 20
	isaXSAVEOPT uint64 = 1 << 21
	isaXSAVEC   uint64 = 1 << 22

	baseISA = isaSSE3 | isaSSSE3 | isaCX16 | isaSSE41 | isaSSE42 | isaPOPCNT | isaLAHF |
		isaMOVBE | isaBMI1 | isaBMI2 | isaLZCNT

	// V3ISA is what x86-64-v3 adds to the features above: XSAVE and its
	// kin, AVX, AVX2, FMA and F16C.
	V3ISA = isaFMA | isaXSAVE | isaAVX | isaF16C | isaAVX2 | isaXSAVEOPT | isaXSAVEC
)

// SupportedISA is the features that this build implements and offers: all
// of x86-64-v3, or with ROOMETTE_X64_V3=0 none of what V3ISA adds.
var SupportedISA = func() uint64 {
	if os.Getenv("ROOMETTE_X64_V3") == "0" {
		return baseISA
	}
	return baseISA | V3ISA
}()

// isaClosure drops the features of mask whose prerequisites it lacks, as
// the kernel does: AVX, XSAVEOPT and XSAVEC need XSAVE, and FMA, F16C and
// AVX2 need AVX.
func isaClosure(mask uint64) uint64 {
	if mask&isaXSAVE == 0 {
		mask &^= isaAVX | isaXSAVEOPT | isaXSAVEC
	}
	if mask&isaAVX == 0 {
		mask &^= isaFMA | isaF16C | isaAVX2
	}
	return mask
}

func (c *CPU) featureECX() uint32 {
	return uint32(flag(c.isa&isaSSE3 != 0, 1) | flag(c.isa&isaSSSE3 != 0, 1<<9) |
		flag(c.isa&isaCX16 != 0, 1<<13) | flag(c.isa&isaSSE41 != 0, 1<<19) |
		flag(c.isa&isaSSE42 != 0, 1<<20) | flag(c.isa&isaPOPCNT != 0, 1<<23) | flag(c.isa&isaMOVBE != 0, 1<<22) |
		flag(c.isa&isaFMA != 0, 1<<12) | flag(c.isa&isaAVX != 0, 1<<28) | flag(c.isa&isaF16C != 0, 1<<29) |
		// OSXSAVE: the kernel enables XSAVE whenever it offers it.
		flag(c.isa&isaXSAVE != 0, 1<<26|1<<27))
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func (c *CPU) extension() bool {
	i := c.inst
	a, b := i.Args[0], i.Args[1]
	switch i.Op {
	case opANDN, opBEXTR, opBLSI, opBLSMSK, opBLSR, opBZHI, opMULX, opPDEP, opPEXT, opRORX, opSARX, opSHLX, opSHRX:
		return c.bmi()
	case x.MOVBE:
		if c.isa&isaMOVBE == 0 {
			return false
		}
		n := c.width(a)
		v := bits.ReverseBytes64(c.read(b, n)) >> (64 - 8*n)
		c.write(a, n, v)
	case x.POPCNT:
		if c.isa&isaPOPCNT == 0 {
			return false
		}
		n := c.width(a)
		v := c.read(b, n) & mask(n)
		if c.write(a, n, uint64(bits.OnesCount64(v))) {
			c.r.flags = c.r.flags&^arithmeticFlags | flag(v == 0, zf)
		}
	case x.CMPXCHG16B:
		if c.isa&isaCX16 == 0 {
			return false
		}
		va := c.address(a.(x.Mem), true)
		if va&15 != 0 {
			c.event, c.addr = gpf, c.r.rip
			return true
		}
		// The aligned operand fits on one page. Even a failed compare is a
		// write cycle. No other guest task can run during this instruction.
		page := c.page(va, 1)
		if page == nil {
			return true
		}
		p := page[va&4095:]
		lo, hi := le.Uint64(p), le.Uint64(p[8:])
		match := lo == c.r.gpr[0] && hi == c.r.gpr[2]
		if match {
			le.PutUint64(p, c.r.gpr[3])
			le.PutUint64(p[8:], c.r.gpr[1])
		} else {
			c.r.gpr[0], c.r.gpr[2] = lo, hi
		}
		c.r.flags = c.r.flags&^zf | flag(match, zf)
	case x.CRC32:
		if c.isa&isaSSE42 == 0 {
			return false
		}
		n := c.width(b)
		var in [8]byte
		le.PutUint64(in[:], c.read(b, n))
		sum := ^crc32.Update(^uint32(c.read(a, 4)), castagnoli, in[:n])
		c.write(a, c.width(a), uint64(sum))
	case x.ADDSUBPD, x.ADDSUBPS, x.HADDPD, x.HADDPS, x.HSUBPD, x.HSUBPS,
		x.MOVDDUP, x.MOVSHDUP, x.MOVSLDUP, x.LDDQU:
		return c.isa&isaSSE3 != 0 && c.sse3()
	case x.FISTTP:
		return c.isa&isaSSE3 != 0 && c.fisttp()
	case x.PABSB, x.PABSW, x.PABSD, x.PALIGNR, x.PHADDW, x.PHADDD, x.PHADDSW,
		x.PHSUBW, x.PHSUBD, x.PHSUBSW, x.PMADDUBSW, x.PMULHRSW, x.PSHUFB,
		x.PSIGNB, x.PSIGNW, x.PSIGND:
		return c.isa&isaSSSE3 != 0 && c.ssse3()
	case x.BLENDPD, x.BLENDPS, x.BLENDVPD, x.BLENDVPS, x.PBLENDW, x.PBLENDVB,
		x.DPPD, x.DPPS, x.EXTRACTPS, x.INSERTPS, x.MPSADBW, x.MOVNTDQA, x.PACKUSDW,
		x.PCMPEQQ, x.PEXTRB, x.PEXTRD, x.PEXTRQ, x.PHMINPOSUW, x.PINSRB, x.PINSRD,
		x.PINSRQ, x.PMAXSB, x.PMAXSD, x.PMAXUW, x.PMAXUD, x.PMINSB, x.PMINSD, x.PMINUW,
		x.PMINUD, x.PMOVSXBW, x.PMOVSXBD, x.PMOVSXBQ, x.PMOVSXWD, x.PMOVSXWQ,
		x.PMOVSXDQ, x.PMOVZXBW, x.PMOVZXBD, x.PMOVZXBQ, x.PMOVZXWD, x.PMOVZXWQ,
		x.PMOVZXDQ, x.PMULDQ, x.PMULLD, x.PTEST, x.ROUNDPD, x.ROUNDPS, x.ROUNDSD, x.ROUNDSS:
		return c.isa&isaSSE41 != 0 && c.sse41()
	case x.PCMPGTQ:
		return c.isa&isaSSE42 != 0 && c.sse41()
	case x.PCMPESTRI, x.PCMPESTRM, x.PCMPISTRI, x.PCMPISTRM:
		return c.isa&isaSSE42 != 0 && c.pcmpstr()
	case x.XGETBV, x.XSAVE, x.XSAVE64, x.XSAVEOPT, x.XSAVEOPT64, x.XSAVEC, x.XSAVEC64, x.XRSTOR, x.XRSTOR64:
		return c.xstate()
	default:
		if isVEX(i) {
			return c.avx()
		}
		return c.x87()
	}
	return true
}
