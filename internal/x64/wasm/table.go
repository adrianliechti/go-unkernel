package wasm

import (
	"github.com/adrianliechti/roomette/internal/x64"

	x "golang.org/x/arch/x86/x86asm"
)

// The instructions that the translator to WebAssembly takes, by their op:
// xHandlers has the handlers of each, in the order to try them. Most have
// one; an op of SSE that is several instructions, a shift by a constant or
// by a register, has one for each.

// An xHandler translates the instruction t.inst, of an op that it is
// registered for: ok is false if it does not take that one, of whose code
// it may have left some, which the caller forgets. It is plain, for
// instructions that end no block, or ends, which says whether the block
// ends with the instruction.
type xHandler struct {
	plain func(t *xwtr) bool
	ends  func(t *xwtr) (ok, end bool)
}

func (h xHandler) translate(t *xwtr) (ok, end bool) {
	if h.plain != nil {
		return h.plain(t), false
	}
	return h.ends(t)
}

var (
	xDense  [][]xHandler            // by op, of x86asm's
	xSparse = map[x.Op][]xHandler{} // of the package's own ops (OpANDN and its kin)
)

// xHandlers are the handlers of op.
func xHandlers(op x.Op) []xHandler {
	if int(op) < len(xDense) {
		return xDense[op]
	}
	return xSparse[op]
}

// on registers a handler for ops, after the handlers that they have: one
// of instructions that end no block (func(*xwtr) bool), or one that says
// whether its instruction ends the block.
func on[H func(*xwtr) bool | func(*xwtr) (bool, bool)](f H, ops ...x.Op) {
	var h xHandler
	switch f := any(f).(type) {
	case func(*xwtr) bool:
		h.plain = f
	case func(*xwtr) (bool, bool):
		h.ends = f
	}
	for _, op := range ops {
		if op >= x64.OpANDN {
			xSparse[op] = append(xSparse[op], h)
			continue
		}
		for int(op) >= len(xDense) {
			xDense = append(xDense, nil)
		}
		xDense[op] = append(xDense[op], h)
	}
}

func init() {
	// Integers and control.
	on((*xwtr).nop,
		x.NOP, x.PAUSE, x.LFENCE, x.MFENCE, x.SFENCE, x.PREFETCHT0, x.PREFETCHT1, x.PREFETCHT2, x.PREFETCHNTA, x.PREFETCHW)
	on((*xwtr).mov, x.MOV)
	on((*xwtr).movExtend, x.MOVZX, x.MOVSX, x.MOVSXD)
	on((*xwtr).lea, x.LEA)
	on((*xwtr).alu, x.ADD, x.SUB, x.CMP, x.AND, x.OR, x.XOR, x.TEST)
	on((*xwtr).unary, x.INC, x.DEC, x.NEG, x.NOT)
	on((*xwtr).shifts, x.SHL, x.SHR, x.SAR)
	on((*xwtr).imulAny, x.IMUL)
	on((*xwtr).mulOne, x.MUL)
	on((*xwtr).bswap, x.BSWAP)
	on((*xwtr).bitScan, x.BSF, x.BSR)
	on((*xwtr).bitTest, x.BT, x.BTS, x.BTR, x.BTC)
	on((*xwtr).carryArith, x.ADC, x.SBB)
	on((*xwtr).widenA, x.CBW, x.CWDE, x.CDQE)
	on((*xwtr).widenAD, x.CWD, x.CDQ, x.CQO)
	on((*xwtr).div, x.DIV, x.IDIV)
	on((*xwtr).rotate, x.ROL, x.ROR, x.RCL, x.RCR)
	on((*xwtr).shiftDouble, x.SHLD, x.SHRD)
	on((*xwtr).bitCount, x.POPCNT, x.LZCNT, x.TZCNT)
	on((*xwtr).movbe, x.MOVBE)
	on((*xwtr).flagOp, x.CLC, x.STC, x.CMC, x.CLD, x.STD, x.LAHF, x.SAHF)
	on((*xwtr).bmi,
		x64.OpANDN, x64.OpBEXTR, x64.OpBLSI, x64.OpBLSMSK, x64.OpBLSR, x64.OpBZHI, x64.OpMULX, x64.OpPDEP, x64.OpPEXT, x64.OpRORX, x64.OpSARX, x64.OpSHLX, x64.OpSHRX)
	on((*xwtr).crc32, x.CRC32)
	on((*xwtr).cmpxchg16b, x.CMPXCHG16B)
	on((*xwtr).cmpxchg8b, x.CMPXCHG8B)
	on((*xwtr).mxcsr, x.LDMXCSR, x.STMXCSR)
	on((*xwtr).pushPopFlags, x.PUSHFQ, x.POPFQ)
	on((*xwtr).stringOp,
		x.STOSB, x.STOSW, x.STOSD, x.STOSQ, x.MOVSB, x.MOVSW, x.MOVSD, x.MOVSQ, x.LODSB, x.LODSW, x.LODSD, x.LODSQ,
		x.SCASB, x.SCASW, x.SCASD, x.SCASQ, x.CMPSB, x.CMPSW, x.CMPSD, x.CMPSQ)
	on((*xwtr).xadd, x.XADD)
	on((*xwtr).cmpxchg, x.CMPXCHG)
	on((*xwtr).xchg, x.XCHG)
	on((*xwtr).push, x.PUSH)
	on((*xwtr).pop, x.POP)
	on((*xwtr).leaveFrame, x.LEAVE)
	on((*xwtr).call, x.CALL)
	on((*xwtr).ret, x.RET)
	on((*xwtr).jmp, x.JMP)
	on((*xwtr).syscall, x.SYSCALL)
	for op := x.CMOVA; op <= x.CMOVS; op++ {
		on((*xwtr).cmov, op)
	}
	for op := x.SETA; op <= x.SETS; op++ {
		on((*xwtr).setcc, op)
	}
	on((*xwtr).jcc, x.LOOP, x.LOOPE, x.LOOPNE, x.JRCXZ, x.JECXZ)
	for op := x.JA; op <= x.JS; op++ {
		on((*xwtr).jcc, op)
	}

	// SSE: the moves, logic and comparisons; the packed integers; floating
	// point; conversions; shuffles; and the rest of the integers.
	on((*xwtr).sseBasic,
		x.ANDNPD, x.ANDNPS, x.ANDPD, x.ANDPS, x.COMISD, x.COMISS, x.LDDQU, x.MOVAPD, x.MOVAPS, x.MOVD, x.MOVDQA, x.MOVDQU,
		x.MOVMSKPD, x.MOVMSKPS, x.MOVNTDQ, x.MOVNTDQA, x.MOVNTPD, x.MOVNTPS, x.MOVQ, x.MOVSD_XMM, x.MOVSS, x.MOVUPD,
		x.MOVUPS, x.ORPD, x.ORPS, x.PAND, x.PANDN, x.PCMPEQB, x.PCMPEQD, x.PCMPEQW, x.PMOVMSKB, x.POR, x.PSHUFB, x.PXOR,
		x.UCOMISD, x.UCOMISS, x.XORPD, x.XORPS)
	on((*xwtr).packed,
		x.PACKSSDW, x.PACKSSWB, x.PACKUSWB, x.PADDB, x.PADDD, x.PADDQ, x.PADDSB, x.PADDSW, x.PADDUSB, x.PADDUSW, x.PADDW,
		x.PAVGB, x.PAVGW, x.PCMPGTB, x.PCMPGTD, x.PCMPGTW, x.PMADDWD, x.PMAXSW, x.PMAXUB, x.PMINSW, x.PMINUB, x.PMULLW,
		x.PMULUDQ, x.PSHUFD, x.PSHUFHW, x.PSHUFLW, x.PSLLD, x.PSLLDQ, x.PSLLQ, x.PSLLW, x.PSRAD, x.PSRAW, x.PSRLD,
		x.PSRLDQ, x.PSRLQ, x.PSRLW, x.PSUBB, x.PSUBD, x.PSUBQ, x.PSUBSB, x.PSUBSW, x.PSUBUSB, x.PSUBUSW, x.PSUBW,
		x.PUNPCKHBW, x.PUNPCKHDQ, x.PUNPCKHQDQ, x.PUNPCKHWD, x.PUNPCKLBW, x.PUNPCKLDQ, x.PUNPCKLQDQ, x.PUNPCKLWD)
	on((*xwtr).sseFloat,
		x.ADDPD, x.ADDPS, x.ADDSD, x.ADDSS, x.ADDSUBPD, x.ADDSUBPS, x.CMPPD, x.CMPPS, x.CMPSD_XMM, x.CMPSS, x.DIVPD,
		x.DIVPS, x.DIVSD, x.DIVSS, x.HADDPD, x.HADDPS, x.HSUBPD, x.HSUBPS, x.MAXPD, x.MAXPS, x.MAXSD, x.MAXSS, x.MINPD,
		x.MINPS, x.MINSD, x.MINSS, x.MULPD, x.MULPS, x.MULSD, x.MULSS, x.SQRTPD, x.SQRTPS, x.SQRTSD, x.SQRTSS, x.SUBPD,
		x.SUBPS, x.SUBSD, x.SUBSS)
	on((*xwtr).sseReciprocal,
		x.RCPSS, x.RCPPS, x.RSQRTSS, x.RSQRTPS)
	on((*xwtr).sseDot,
		x.DPPS, x.DPPD)
	on((*xwtr).sseConvert,
		x.CVTDQ2PD, x.CVTDQ2PS, x.CVTPD2DQ, x.CVTPD2PS, x.CVTPS2DQ, x.CVTPS2PD, x.CVTSD2SI, x.CVTSD2SS, x.CVTSI2SD,
		x.CVTSI2SS, x.CVTSS2SD, x.CVTSS2SI, x.CVTTPD2DQ, x.CVTTPS2DQ, x.CVTTSD2SI, x.CVTTSS2SI)
	on((*xwtr).sseRound,
		x.ROUNDSS, x.ROUNDSD, x.ROUNDPS, x.ROUNDPD)
	on((*xwtr).sseShuffleFP,
		x.BLENDPD, x.BLENDPS, x.BLENDVPD, x.BLENDVPS, x.MOVDDUP, x.MOVHLPS, x.MOVHPD, x.MOVHPS, x.MOVLHPS, x.MOVLPD,
		x.MOVLPS, x.MOVNTI, x.MOVSHDUP, x.MOVSLDUP, x.SHUFPD, x.SHUFPS, x.UNPCKHPD, x.UNPCKHPS, x.UNPCKLPD, x.UNPCKLPS)
	on((*xwtr).sseInt,
		x.BLENDPD, x.BLENDPS, x.BLENDVPD, x.BLENDVPS, x.EXTRACTPS, x.INSERTPS, x.MOVDDUP, x.MOVHLPS, x.MOVHPD, x.MOVHPS,
		x.MOVLHPS, x.MOVLPD, x.MOVLPS, x.MOVNTI, x.MOVSHDUP, x.MOVSLDUP, x.MPSADBW, x.PABSB, x.PABSD, x.PABSW, x.PACKUSDW,
		x.PALIGNR, x.PBLENDVB, x.PBLENDW, x.PCMPEQQ, x.PCMPGTQ, x.PEXTRB, x.PEXTRD, x.PEXTRQ, x.PEXTRW, x.PHADDD,
		x.PHADDSW, x.PHADDW, x.PHMINPOSUW, x.PHSUBD, x.PHSUBSW, x.PHSUBW, x.PINSRB, x.PINSRD, x.PINSRQ, x.PINSRW,
		x.PMADDUBSW, x.PMAXSB, x.PMAXSD, x.PMAXUD, x.PMAXUW, x.PMINSB, x.PMINSD, x.PMINUD, x.PMINUW, x.PMOVSXBD,
		x.PMOVSXBQ, x.PMOVSXBW, x.PMOVSXDQ, x.PMOVSXWD, x.PMOVSXWQ, x.PMOVZXBD, x.PMOVZXBQ, x.PMOVZXBW, x.PMOVZXDQ,
		x.PMOVZXWD, x.PMOVZXWQ, x.PMULDQ, x.PMULHRSW, x.PMULHUW, x.PMULHW, x.PMULLD, x.PSADBW, x.PSIGNB, x.PSIGND,
		x.PSIGNW, x.PSLLD, x.PSLLQ, x.PSLLW, x.PSRAD, x.PSRAW, x.PSRLD, x.PSRLQ, x.PSRLW, x.PTEST, x.SHUFPD, x.SHUFPS,
		x.UNPCKHPD, x.UNPCKHPS, x.UNPCKLPD, x.UNPCKLPS)

	// AVX: the moves and VZEROUPPER, and the others (vex.go).
	on((*xwtr).avx,
		x.VLDDQU, x.VMOVAPD, x.VMOVAPS, x.VMOVDQA, x.VMOVDQU, x.VMOVNTDQ, x.VMOVNTDQA, x.VMOVNTPD, x.VMOVNTPS, x.VMOVUPD,
		x.VMOVUPS, x.VZEROUPPER)
	for _, m := range []map[x.Op]x64.SSEForm{x64.VEXSSE, vexMore} {
		for op := range m {
			on((*xwtr).vex, op)
		}
	}
	for op := range vexOther {
		on((*xwtr).vex, op)
	}
	for op := range x64.FMAShapes {
		on((*xwtr).vex, op)
	}
	on((*xwtr).vex, vexOwnOps...)
}
