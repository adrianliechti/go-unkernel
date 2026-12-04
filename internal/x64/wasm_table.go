package x64

import (
	x "golang.org/x/arch/x86/x86asm"
)

// The instructions that the translator to WebAssembly takes, by their op:
// xHandlers has the handlers of each, in the order to try them. Most have
// one; an op of SSE that is several instructions, a shift by a constant or
// by a register, has one for each.

// An xHandler translates the instruction t.inst, of an op that it is
// registered for: ok is false if it does not take that one, of whose code
// it may have left some, which the caller forgets. end says that the
// block ends with the instruction.
type xHandler func(t *xwtr) (ok, end bool)

var (
	xDense  [][]xHandler            // by op, of x86asm's
	xSparse = map[x.Op][]xHandler{} // of the package's own ops (opANDN and its kin)
)

// xHandlers are the handlers of op.
func xHandlers(op x.Op) []xHandler {
	if int(op) < len(xDense) {
		return xDense[op]
	}
	return xSparse[op]
}

// on registers h for ops, after the handlers that they have.
func on(h xHandler, ops ...x.Op) {
	for _, op := range ops {
		if op >= opANDN {
			xSparse[op] = append(xSparse[op], h)
			continue
		}
		for int(op) >= len(xDense) {
			xDense = append(xDense, nil)
		}
		xDense[op] = append(xDense[op], h)
	}
}

// plain is the handler of f, which translates instructions that end no
// block.
func plain(f func(t *xwtr) bool) xHandler {
	return func(t *xwtr) (bool, bool) { return f(t), false }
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
	on(plain((*xwtr).bswap), x.BSWAP)
	on(plain((*xwtr).bitScan), x.BSF, x.BSR)
	on(plain((*xwtr).bitTest), x.BT, x.BTS, x.BTR, x.BTC)
	on(plain((*xwtr).carryArith), x.ADC, x.SBB)
	on((*xwtr).widenA, x.CBW, x.CWDE, x.CDQE)
	on((*xwtr).widenAD, x.CWD, x.CDQ, x.CQO)
	on(plain((*xwtr).div), x.DIV, x.IDIV)
	on((*xwtr).rotate, x.ROL, x.ROR, x.RCL, x.RCR)
	on((*xwtr).shiftDouble, x.SHLD, x.SHRD)
	on(plain((*xwtr).bitCount), x.POPCNT, x.LZCNT, x.TZCNT)
	on(plain((*xwtr).movbe), x.MOVBE)
	on(plain((*xwtr).flagOp), x.CLC, x.STC, x.CMC, x.CLD, x.STD, x.LAHF, x.SAHF)
	on(plain((*xwtr).bmi),
		opANDN, opBEXTR, opBLSI, opBLSMSK, opBLSR, opBZHI, opMULX, opPDEP, opPEXT, opRORX, opSARX, opSHLX, opSHRX)
	on(plain((*xwtr).crc32), x.CRC32)
	on(plain((*xwtr).cmpxchg16b), x.CMPXCHG16B)
	on(plain((*xwtr).cmpxchg8b), x.CMPXCHG8B)
	on(plain((*xwtr).mxcsr), x.LDMXCSR, x.STMXCSR)
	on(plain((*xwtr).pushPopFlags), x.PUSHFQ, x.POPFQ)
	on(plain((*xwtr).stringOp),
		x.STOSB, x.STOSW, x.STOSD, x.STOSQ, x.MOVSB, x.MOVSW, x.MOVSD, x.MOVSQ, x.LODSB, x.LODSW, x.LODSD, x.LODSQ,
		x.SCASB, x.SCASW, x.SCASD, x.SCASQ, x.CMPSB, x.CMPSW, x.CMPSD, x.CMPSQ)
	on(plain((*xwtr).xadd), x.XADD)
	on(plain((*xwtr).cmpxchg), x.CMPXCHG)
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
	on(plain((*xwtr).sseBasic),
		x.ANDNPD, x.ANDNPS, x.ANDPD, x.ANDPS, x.COMISD, x.COMISS, x.LDDQU, x.MOVAPD, x.MOVAPS, x.MOVD, x.MOVDQA, x.MOVDQU,
		x.MOVMSKPD, x.MOVMSKPS, x.MOVNTDQ, x.MOVNTDQA, x.MOVNTPD, x.MOVNTPS, x.MOVQ, x.MOVSD_XMM, x.MOVSS, x.MOVUPD,
		x.MOVUPS, x.ORPD, x.ORPS, x.PAND, x.PANDN, x.PCMPEQB, x.PCMPEQD, x.PCMPEQW, x.PMOVMSKB, x.POR, x.PSHUFB, x.PXOR,
		x.UCOMISD, x.UCOMISS, x.XORPD, x.XORPS)
	on(plain((*xwtr).packed),
		x.PACKSSDW, x.PACKSSWB, x.PACKUSWB, x.PADDB, x.PADDD, x.PADDQ, x.PADDSB, x.PADDSW, x.PADDUSB, x.PADDUSW, x.PADDW,
		x.PAVGB, x.PAVGW, x.PCMPGTB, x.PCMPGTD, x.PCMPGTW, x.PMADDWD, x.PMAXSW, x.PMAXUB, x.PMINSW, x.PMINUB, x.PMULLW,
		x.PMULUDQ, x.PSHUFD, x.PSHUFHW, x.PSHUFLW, x.PSLLD, x.PSLLDQ, x.PSLLQ, x.PSLLW, x.PSRAD, x.PSRAW, x.PSRLD,
		x.PSRLDQ, x.PSRLQ, x.PSRLW, x.PSUBB, x.PSUBD, x.PSUBQ, x.PSUBSB, x.PSUBSW, x.PSUBUSB, x.PSUBUSW, x.PSUBW,
		x.PUNPCKHBW, x.PUNPCKHDQ, x.PUNPCKHQDQ, x.PUNPCKHWD, x.PUNPCKLBW, x.PUNPCKLDQ, x.PUNPCKLQDQ, x.PUNPCKLWD)
	on(plain((*xwtr).sseFloat),
		x.ADDPD, x.ADDPS, x.ADDSD, x.ADDSS, x.ADDSUBPD, x.ADDSUBPS, x.CMPPD, x.CMPPS, x.CMPSD_XMM, x.CMPSS, x.DIVPD,
		x.DIVPS, x.DIVSD, x.DIVSS, x.HADDPD, x.HADDPS, x.HSUBPD, x.HSUBPS, x.MAXPD, x.MAXPS, x.MAXSD, x.MAXSS, x.MINPD,
		x.MINPS, x.MINSD, x.MINSS, x.MULPD, x.MULPS, x.MULSD, x.MULSS, x.SQRTPD, x.SQRTPS, x.SQRTSD, x.SQRTSS, x.SUBPD,
		x.SUBPS, x.SUBSD, x.SUBSS)
	on(plain((*xwtr).sseReciprocal),
		x.RCPSS, x.RCPPS, x.RSQRTSS, x.RSQRTPS)
	on(plain((*xwtr).sseDot),
		x.DPPS, x.DPPD)
	on(plain((*xwtr).sseConvert),
		x.CVTDQ2PD, x.CVTDQ2PS, x.CVTPD2DQ, x.CVTPD2PS, x.CVTPS2DQ, x.CVTPS2PD, x.CVTSD2SI, x.CVTSD2SS, x.CVTSI2SD,
		x.CVTSI2SS, x.CVTSS2SD, x.CVTSS2SI, x.CVTTPD2DQ, x.CVTTPS2DQ, x.CVTTSD2SI, x.CVTTSS2SI)
	on(plain((*xwtr).sseRound),
		x.ROUNDSS, x.ROUNDSD, x.ROUNDPS, x.ROUNDPD)
	on(plain((*xwtr).sseShuffleFP),
		x.BLENDPD, x.BLENDPS, x.BLENDVPD, x.BLENDVPS, x.MOVDDUP, x.MOVHLPS, x.MOVHPD, x.MOVHPS, x.MOVLHPS, x.MOVLPD,
		x.MOVLPS, x.MOVNTI, x.MOVSHDUP, x.MOVSLDUP, x.SHUFPD, x.SHUFPS, x.UNPCKHPD, x.UNPCKHPS, x.UNPCKLPD, x.UNPCKLPS)
	on(plain((*xwtr).sseInt),
		x.BLENDPD, x.BLENDPS, x.BLENDVPD, x.BLENDVPS, x.EXTRACTPS, x.INSERTPS, x.MOVDDUP, x.MOVHLPS, x.MOVHPD, x.MOVHPS,
		x.MOVLHPS, x.MOVLPD, x.MOVLPS, x.MOVNTI, x.MOVSHDUP, x.MOVSLDUP, x.MPSADBW, x.PABSB, x.PABSD, x.PABSW, x.PACKUSDW,
		x.PALIGNR, x.PBLENDVB, x.PBLENDW, x.PCMPEQQ, x.PCMPGTQ, x.PEXTRB, x.PEXTRD, x.PEXTRQ, x.PEXTRW, x.PHADDD,
		x.PHADDSW, x.PHADDW, x.PHMINPOSUW, x.PHSUBD, x.PHSUBSW, x.PHSUBW, x.PINSRB, x.PINSRD, x.PINSRQ, x.PINSRW,
		x.PMADDUBSW, x.PMAXSB, x.PMAXSD, x.PMAXUD, x.PMAXUW, x.PMINSB, x.PMINSD, x.PMINUD, x.PMINUW, x.PMOVSXBD,
		x.PMOVSXBQ, x.PMOVSXBW, x.PMOVSXDQ, x.PMOVSXWD, x.PMOVSXWQ, x.PMOVZXBD, x.PMOVZXBQ, x.PMOVZXBW, x.PMOVZXDQ,
		x.PMOVZXWD, x.PMOVZXWQ, x.PMULDQ, x.PMULHRSW, x.PMULHUW, x.PMULHW, x.PMULLD, x.PSADBW, x.PSIGNB, x.PSIGND,
		x.PSIGNW, x.PSLLD, x.PSLLQ, x.PSLLW, x.PSRAD, x.PSRAW, x.PSRLD, x.PSRLQ, x.PSRLW, x.PTEST, x.SHUFPD, x.SHUFPS,
		x.UNPCKHPD, x.UNPCKHPS, x.UNPCKLPD, x.UNPCKLPS)

	// AVX: the moves and VZEROUPPER, and the others (wasm_vex.go).
	on(plain((*xwtr).avx),
		x.VLDDQU, x.VMOVAPD, x.VMOVAPS, x.VMOVDQA, x.VMOVDQU, x.VMOVNTDQ, x.VMOVNTDQA, x.VMOVNTPD, x.VMOVNTPS, x.VMOVUPD,
		x.VMOVUPS, x.VZEROUPPER)
	for _, m := range []map[x.Op]sseForm{vexSSE, vexMore} {
		for op := range m {
			on(plain((*xwtr).vex), op)
		}
	}
	for op := range vexOther {
		on(plain((*xwtr).vex), op)
	}
	for op := range fmaShapes {
		on(plain((*xwtr).vex), op)
	}
	on(plain((*xwtr).vex), vexOwnOps...)
}
