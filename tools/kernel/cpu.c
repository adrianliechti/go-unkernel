/* SPDX-License-Identifier: GPL-2.0-or-later */
/* arch/wasm owns the register frames and Sv48 page tables. The Go host
 * executes user instructions and owns the translation caches and monitor. */
#include "kw_emu.h"
#include <stddef.h>

/* Stop the build if the Linux register frame or CPU ABI changes. */
_Static_assert(KW_ABI_VERSION == 4 && sizeof(struct kw_regs) == 800 &&
               offsetof(struct kw_regs, pc) == 256 &&
               offsetof(struct kw_regs, v) == 288 &&
               offsetof(struct kw_cpu, ev) == 40 &&
               sizeof(struct kw_cpu) <= KW_CPU_SIZE, "incompatible host CPU ABI");

#define IMPORT(name) __attribute__((import_module("unkernel"), import_name(#name)))
IMPORT(cpu_run) uint32_t cpu_run(struct kw_cpu *, struct kw_regs *);
IMPORT(cpu_flush) void cpu_flush(struct kw_cpu *, uint64_t, uint64_t);
IMPORT(cpu_clear) void cpu_clear(struct kw_cpu *);
IMPORT(cpu_set_isa) uint64_t cpu_set_isa(struct kw_cpu *, uint64_t);

void kw_cpu_init(struct kw_cpu *cpu)
{
	*cpu = (struct kw_cpu){0};
	kw_host_reset(cpu);
	kw_set_isa(cpu, kw_isa_supported());
}

uint32_t kw_abi_version(void) { return KW_ABI_VERSION; }
uint64_t kw_isa_supported(void)
{
	return KW_ISA_AES | KW_ISA_PMULL | KW_ISA_SHA1 | KW_ISA_SHA2 |
	       KW_ISA_CRC32 | KW_ISA_LSE | KW_ISA_SHA512 | KW_ISA_SHA3;
}
uint64_t kw_set_isa(struct kw_cpu *cpu, uint64_t isa)
{
	return cpu_set_isa(cpu, isa & kw_isa_supported());
}
uint32_t kw_run(struct kw_cpu *cpu, struct kw_regs *regs)
{
	return cpu_run(cpu, regs);
}
void kw_clear_reservation(struct kw_cpu *cpu) { cpu_clear(cpu); }
void kw_flush_tlb_all(struct kw_cpu *cpu) { cpu_flush(cpu, 0, 0); }
void kw_flush_tlb_range(struct kw_cpu *cpu, uint64_t start, uint64_t end)
{
	cpu_flush(cpu, start, end);
}
void kw_set_pgd(struct kw_cpu *cpu, uint64_t pgd)
{
	cpu->pgd = pgd;
	kw_host_reset(cpu);
}
void kw_host_reset(struct kw_cpu *cpu)
{
	kw_clear_reservation(cpu);
	kw_flush_tlb_all(cpu);
}
uint32_t kw_debug_last_stop(struct kw_cpu *cpu, uint64_t *block)
{
	(void)cpu;
	*block = 0;
	return 0;
}
