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
