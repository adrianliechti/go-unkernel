#include "textflag.h"
#include "go_asm.h"

// Generated code uses R0 for the Linux register frame and R1 for the data
// translation state. R12..R15 hold the TLB, budget, IRQ pointer and
// dispatcher. The result identifies a memory miss, budget or normal exit.
TEXT ·enterARM(SB),NOSPLIT,$16-32
	MOVD entry+0(FP), R16
	MOVD frame+8(FP), R0
	MOVD state+16(FP), R1
	ADD $armState_pages, R1, R12
	MOVD armState_left(R1), R13
	MOVD armState_irq(R1), R14
	MOVD armState_dispatch(R1), R15
	CALL (R16)
	MOVD R13, armState_left(R1)
	MOVD R0, ret+24(FP)
	RET
