#include "textflag.h"

// func flushICache(start, n uintptr)
//
// The cache maintenance instructions are allowed in user mode on Linux. 16
// bytes is the smallest line any processor has.
TEXT ·flushICache(SB),NOSPLIT,$0-16
	MOVD	start+0(FP), R0
	MOVD	n+8(FP), R1
	ADD	R0, R1, R1
	AND	$~15, R0, R0
	MOVD	R0, R2
data:
	WORD	$0xd50b7b22 // dc cvau, x2
	ADD	$16, R2
	CMP	R1, R2
	BLO	data
	WORD	$0xd5033b9f // dsb ish
	MOVD	R0, R2
code:
	WORD	$0xd50b7522 // ic ivau, x2
	ADD	$16, R2
	CMP	R1, R2
	BLO	code
	WORD	$0xd5033b9f // dsb ish
	WORD	$0xd5033fdf // isb
	RET
