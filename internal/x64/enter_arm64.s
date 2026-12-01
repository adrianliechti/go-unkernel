#include "textflag.h"

// func enter(code, st uintptr)
//
// Calls translated code with st in R0. The code keeps the stack pointer, R18
// and R28 (g) as they are and may change every other register, so nothing
// here lives in one across the call: the frame makes the assembler save and
// restore the frame pointer and the link register.
TEXT ·enter(SB),NOSPLIT,$16-16
	MOVD	code+0(FP), R16
	MOVD	st+8(FP), R0
	CALL	(R16)
	RET
