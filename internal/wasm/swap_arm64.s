#include "textflag.h"

// func swap(resume uintptr, ctx unsafe.Pointer)
//
// Runs compiled code until it leaves for the host. The code has its own
// stack; it keeps R18 and R28 (g) as they are and puts the stack pointer
// back, and nothing else here lives in a register across the call.
TEXT ·swap(SB),NOSPLIT,$16-16
	MOVD	resume+0(FP), R16
	MOVD	ctx+8(FP), R0
	CALL	(R16)
	RET
