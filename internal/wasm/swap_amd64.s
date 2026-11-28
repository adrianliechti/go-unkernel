#include "textflag.h"

// func swap(resume uintptr, ctx unsafe.Pointer)
//
// Runs compiled code until it leaves for the host. The code has its own
// stack and puts the stack pointer back; the frame makes the assembler save
// and restore BP, and Go's own callers reload what they keep in R14 and X15.
TEXT ·swap(SB),NOSPLIT,$8-16
	MOVQ	resume+0(FP), AX
	MOVQ	ctx+8(FP), DI
	CALL	AX
	RET
