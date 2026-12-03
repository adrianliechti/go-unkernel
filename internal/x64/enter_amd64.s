#include "textflag.h"

// func enter(code, st uintptr)
//
// Calls translated code with st in DI. The code keeps the stack pointer and
// may change every other register: the frame makes the assembler save and
// restore BP, and Go's own callers reload what they keep in R14 and X15.
TEXT ·enter(SB),NOSPLIT,$8-16
	MOVQ	code+0(FP), AX
	MOVQ	st+8(FP), DI
	CALL	AX
	RET

// func cpuid(leaf, sub uint32) (a, b, c, d uint32)
TEXT ·cpuid(SB),NOSPLIT,$0-24
	MOVL	leaf+0(FP), AX
	MOVL	sub+4(FP), CX
	CPUID
	MOVL	AX, a+8(FP)
	MOVL	BX, b+12(FP)
	MOVL	CX, c+16(FP)
	MOVL	DX, d+20(FP)
	RET

// func dotProbe(ps *[8]uint32, pd *[4]uint64)
//
// DPPS of ps[0:4] and ps[4:8] with every element (0xff), and DPPD of
// pd[0:2] and pd[2:4] (0x33), each result over its first operand.
TEXT ·dotProbe(SB),NOSPLIT,$0-16
	MOVQ	ps+0(FP), AX
	MOVOU	(AX), X0
	MOVOU	16(AX), X1
	DPPS	$0xff, X1, X0
	MOVOU	X0, (AX)
	MOVQ	pd+8(FP), AX
	MOVOU	(AX), X0
	MOVOU	16(AX), X1
	DPPD	$0x33, X1, X0
	MOVOU	X0, (AX)
	RET
