#include "textflag.h"

TEXT libc_pthread_jit_write_protect_np_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_pthread_jit_write_protect_np(SB)
GLOBL	·jitWriteProtectAddr(SB), RODATA, $8
DATA	·jitWriteProtectAddr(SB)/8, $libc_pthread_jit_write_protect_np_trampoline<>(SB)

TEXT libc_sys_icache_invalidate_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_sys_icache_invalidate(SB)
GLOBL	·icacheInvalidateAddr(SB), RODATA, $8
DATA	·icacheInvalidateAddr(SB)/8, $libc_sys_icache_invalidate_trampoline<>(SB)
