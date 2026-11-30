/* SPDX-License-Identifier: GPL-2.0-or-later */
/*
 * Roomette's Linux/Go CPU ABI. Linux owns the register frames and Sv48
 * page tables in linear memory. The Go host owns its TLB, exclusive
 * monitor and translated code outside that memory.
 */
#ifndef KW_EMU_H
#define KW_EMU_H

#ifdef __KERNEL__
#include <linux/types.h>
#else
#include <stdint.h>
#endif

#ifdef __cplusplus
extern "C" {
#endif

#define KW_ABI_VERSION 4

/*
 * A64 register state of one task. Fixed layout (offsets in bytes): x[0..30]
 * at 0, sp 248, pc 256, nzcv 264, fpcr 268, fpsr 272, tpidr_el0 280, and
 * the 32 128-bit V registers at 288 (16-byte aligned; each is two
 * little-endian 64-bit halves, low half first, i.e. the memory image of a
 * little-endian __uint128_t). Register number 31 is SP or XZR depending on
 * the instruction, as in the architecture; there is no x[31].
 */
struct kw_regs {
	uint64_t x[31];
	uint64_t sp;       /* SP_EL0 */
	uint64_t pc;
	uint32_t nzcv;     /* PSTATE.{N,Z,C,V} in bits 31..28 (as MRS NZCV
			      reads them); the other bits are zero */
	uint32_t fpcr;     /* FPCR as MSR/MRS see it */
	uint32_t fpsr;     /* FPSR (cumulative exception flags, QC) */
	uint32_t _pad;
	uint64_t tpidr_el0;
	uint64_t v[32][2] __attribute__((aligned(16)));
} __attribute__((aligned(16)));

enum kw_event_kind {
	KW_EV_BUDGET = 0,      /* instruction budget used up (timer tick point) */
	KW_EV_SYSCALL = 1,     /* SVC #imm (any imm); pc already past it; the
				  number is in x8, the arguments in x0..x5 */
	KW_EV_FAULT = 2,       /* page fault; pc at the faulting instruction */
	KW_EV_ILLEGAL = 3,     /* unallocated or unimplemented encoding, UDF,
				  HLT, HVC, SMC, a system register EL0 may not
				  access; pc at it, ev.insn = the raw word */
	KW_EV_BREAKPOINT = 4,  /* BRK #imm; pc at it, ev.insn = the raw word */
	KW_EV_MISALIGNED = 5,  /* pc not 4-byte aligned (ev.addr = pc), or an
				  exclusive or acquire/release access that is
				  not naturally aligned (ev.addr = the
				  address); pc at the instruction */
	KW_EV_INTERRUPT = 6,   /* *cpu->irq_pending became non-zero */
};

enum kw_access {
	KW_ACCESS_READ = 0,
	KW_ACCESS_WRITE = 1,
	KW_ACCESS_EXEC = 2,
};

struct kw_event {
	uint32_t kind;    /* enum kw_event_kind */
	uint32_t access;  /* enum kw_access, for KW_EV_FAULT */
	uint64_t addr;    /* faulting guest virtual address (FAULT: any byte of
			     the faulting page; MISALIGNED: the address;
			     ILLEGAL/BREAKPOINT: the pc) */
	uint64_t insn;    /* raw instruction, for KW_EV_ILLEGAL and
			     KW_EV_BREAKPOINT */
};

/* Linux reserves an aligned block for the fields below. */
#define KW_CPU_SIZE 128

struct kw_cpu {
	uint64_t phys_base;            /* linear address of physical address 0 */
	uint64_t pgd;                  /* physical address of the root table */
	const volatile uint32_t *irq_pending; /* polled at least every 64
						 instructions; may be NULL */
	uint64_t budget;               /* instructions kw_run may execute */
	uint64_t icount;               /* total instructions executed (stats) */
	struct kw_event ev;            /* details of the last event */
	/* Reserved by the Linux port for SMP. */
	uint32_t jit_busy;
	uint32_t flush_all;
};

/* Zero and initialise the whole KW_CPU_SIZE block. */
void kw_cpu_init(struct kw_cpu *cpu);

/*
 * Run guest code from regs until an event. Returns enum kw_event_kind and
 * fills cpu->ev. Never blocks, never re-enters the kernel.
 * cpu->budget is decremented per retired instruction (SVC retires;
 * faulting/illegal instructions do not) and cpu->icount advanced by the
 * same amount; KW_EV_BUDGET when it reaches exactly 0 (returns at once if
 * 0 on entry). *irq_pending is checked on entry and at the end of every
 * decoded block, which is at least every 64 instructions and at every
 * taken branch out of a block (a branch the decoder followed
 * inside a page is not a check point). Every event leaves regs (incl. pc)
 * exactly at an instruction boundary. Data accesses may be unaligned
 * (SCTLR_EL1.A = 0); SP alignment is not checked.
 */
uint32_t kw_run(struct kw_cpu *cpu, struct kw_regs *regs);

/* Switch address space: sets cpu->pgd, drops the TLB and the exclusive monitor. */
void kw_set_pgd(struct kw_cpu *cpu, uint64_t pgd);

void kw_flush_tlb_all(struct kw_cpu *cpu);
void kw_flush_tlb_range(struct kw_cpu *cpu, uint64_t start, uint64_t end);

/*
 * Clear the exclusive monitor (LDXR/STXR; call on every context switch /
 * trap return, as exception entry and return clear it on hardware).
 */
void kw_clear_reservation(struct kw_cpu *cpu);

uint32_t kw_abi_version(void);

/*
 * Optional ISA features beyond ARMv8.0-A with FP and AdvSIMD, one bit each
 * (they map to the AT_HWCAP bits the kernel reports). Bits 8..63 are
 * reserved. An instruction of a feature that is not implemented, or not
 * enabled, raises KW_EV_ILLEGAL like any other unknown encoding.
 * kw_isa_supported() says which ones this build implements.
 */
#define KW_ISA_AES	(1ULL << 0)	/* AESE, AESD, AESMC, AESIMC (HWCAP_AES) */
#define KW_ISA_PMULL	(1ULL << 1)	/* PMULL/PMULL2 with 64-bit elements (HWCAP_PMULL) */
#define KW_ISA_SHA1	(1ULL << 2)	/* SHA1C, SHA1P, SHA1M, SHA1H, SHA1SU0/1 (HWCAP_SHA1) */
#define KW_ISA_SHA2	(1ULL << 3)	/* SHA256H, SHA256H2, SHA256SU0/1 (HWCAP_SHA2) */
#define KW_ISA_CRC32	(1ULL << 4)	/* CRC32B/H/W/X, CRC32CB/H/W/X (HWCAP_CRC32) */
#define KW_ISA_LSE	(1ULL << 5)	/* LSE atomics: CAS, CASP, SWP, LDADD, LDCLR,
					   LDEOR, LDSET, LD{S,U}{MAX,MIN} (HWCAP_ATOMICS) */
#define KW_ISA_SHA512	(1ULL << 6)	/* SHA512H, SHA512H2, SHA512SU0/1 (HWCAP_SHA512);
					   needs KW_ISA_SHA2: kw_set_isa drops it without */
#define KW_ISA_SHA3	(1ULL << 7)	/* EOR3, BCAX, RAX1, XAR (HWCAP_SHA3) */

/* The KW_ISA_* features the host CPU implements. */
uint64_t kw_isa_supported(void);

/*
 * Enable the features in `isa` that are implemented (isa &
 * kw_isa_supported()) and disable all others; returns the enabled set.
 * kw_cpu_init enables every implemented feature. Call it once at boot,
 * after kw_cpu_init and before the first kw_run. The kernel advertises
 * exactly the returned set to user space (AT_HWCAP).
 */
uint64_t kw_set_isa(struct kw_cpu *cpu, uint64_t isa);

/*
 * The host changed under a live struct kw_cpu: the kernel's memory was
 * restored into a new module instance (a snapshot). Drop everything that
 * belongs to the old instance (compiled code, if a JIT is built in) and
 * all decoded code. Call it before the first kw_run on the new instance.
 */
void kw_host_reset(struct kw_cpu *cpu);

#ifdef __cplusplus
}
#endif

#endif /* KW_EMU_H */
