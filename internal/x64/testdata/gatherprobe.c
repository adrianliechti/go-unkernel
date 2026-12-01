// Probes what a gather and a masked store leave when one of their
// elements faults: the YMM registers from the signal frame, and memory.
// TestGatherFaultsAgainstEPYC has what it printed on an AMD EPYC (Zen 4).
// Build it as vexprobe.c says, and run it with no arguments.
typedef unsigned long u64;
typedef unsigned int u32;
typedef unsigned char u8;

static long sys(long n, long a, long b, long c, long d, long e, long f) {
	long ret;
	register long r10 __asm__("r10") = d;
	register long r8 __asm__("r8") = e;
	register long r9 __asm__("r9") = f;
	__asm__ volatile("syscall" : "=a"(ret) : "a"(n), "D"(a), "S"(b), "d"(c), "r"(r10), "r"(r8), "r"(r9) : "rcx", "r11", "memory");
	return ret;
}
static char out[1 << 14];
static int on;
static void puts_(const char *s) { while (*s) out[on++] = *s++; }
static void hex(u64 v, int n) { for (int i = n - 1; i >= 0; i--) out[on++] = "0123456789abcdef"[(v >> (4 * i)) & 15]; }
static void flush(void) { sys(1, 1, (long)out, on, 0, 0, 0); on = 0; }

#define BUF 0x10000000UL
static u8 regs[16][32];
u64 faultaddr, saved_rsp;
void recover(void);
void restorer(void);
__asm__(".text\nrestorer:\n mov $15, %eax\n syscall\n");

static void handler(int sig, void *info, void *uc) {
	u64 *g = (u64 *)((char *)uc + 40);
	u8 *fp = *(u8 **)((char *)uc + 224);
	for (int i = 0; i < 16; i++) {
		for (int j = 0; j < 16; j++) regs[i][j] = fp[160 + 16 * i + j];
		for (int j = 0; j < 16; j++) regs[i][16 + j] = fp[576 + 16 * i + j];
	}
	faultaddr = *(u64 *)((char *)info + 16);
	g[16] = (u64)recover;
	g[15] = saved_rsp;
	(void)sig;
}

static void showreg(const char *name, int r) {
	puts_(name); puts_(" ");
	for (int k = 3; k >= 0; k--) { u64 v = 0; for (int j = 7; j >= 0; j--) v = v << 8 | regs[r][8 * k + j]; hex(v, 16); puts_(k ? "_" : "\n"); }
}

// Each test: run the code in t, which faults, with RDI = BUF + 0xfe0 (the
// page after BUF + 0x1000 is protected).
extern void t_gather256(void), t_gather128(void), t_gatherdd(void), t_maskstore(void), t_pmaskstore(void), t_maskload(void);
__asm__(".text\n"
	"run:\n"
	"	mov %rsp, saved_rsp(%rip)\n"
	"	push %rbx\n push %rbp\n push %r12\n push %r13\n push %r14\n push %r15\n"
	"	mov %rsp, saved_rsp(%rip)\n"
	"	jmp *%rsi\n"
	"recover:\n"
	"	pop %r15\n pop %r14\n pop %r13\n pop %r12\n pop %rbp\n pop %rbx\n"
	"	ret\n"
	"t_gather256:\n"
	"	vpcmpeqd %ymm0, %ymm0, %ymm0\n vpsrlq $8, %ymm0, %ymm0\n" // dest: 00ffffff..
	"	vpcmpeqd %ymm1, %ymm1, %ymm1\n"
	"	vpsllq $63, %ymm1, %ymm1\n" // mask: only the sign bits
	"	lea idx(%rip), %rax\n vmovdqu (%rax), %ymm2\n"
	"	vpgatherqq %ymm1, (%rdi,%ymm2,1), %ymm0\n"
	"	ud2\n"
	"t_gather128:\n"
	"	vpcmpeqd %ymm0, %ymm0, %ymm0\n vpsrlq $8, %ymm0, %ymm0\n"
	"	vpcmpeqd %ymm1, %ymm1, %ymm1\n vpsllq $63, %ymm1, %ymm1\n"
	"	lea idx(%rip), %rax\n vmovdqu 16(%rax), %ymm2\n" // indices 0x20, 0x30: the first faults
	"	vpgatherqq %xmm1, (%rdi,%xmm2,1), %xmm0\n"
	"	ud2\n"
	"t_gatherdd:\n"
	"	vpcmpeqd %ymm0, %ymm0, %ymm0\n vpsrld $8, %ymm0, %ymm0\n"
	"	vpcmpeqd %ymm1, %ymm1, %ymm1\n vpslld $31, %ymm1, %ymm1\n"
	"	lea idx4(%rip), %rax\n vmovdqu (%rax), %ymm2\n"
	"	vpgatherdd %ymm1, (%rdi,%ymm2,4), %ymm0\n"
	"	ud2\n"
	"t_maskstore:\n"
	"	lea maskt(%rip), %rax\n vmovdqu (%rax), %ymm3\n"
	"	vpcmpeqd %ymm6, %ymm6, %ymm6\n"
	"	vmaskmovps %ymm6, %ymm3, 0x10(%rdi)\n"
	"	ud2\n"
	"t_pmaskstore:\n"
	"	lea maskt(%rip), %rax\n vmovdqu (%rax), %ymm3\n"
	"	vpcmpeqd %ymm6, %ymm6, %ymm6\n"
	"	vpmaskmovd %ymm6, %ymm3, 0x10(%rdi)\n"
	"	ud2\n"
	"t_maskload:\n"
	"	lea maskt(%rip), %rax\n vmovdqu (%rax), %ymm3\n"
	"	vpcmpeqd %ymm6, %ymm6, %ymm6\n"
	"	vmaskmovps 0x10(%rdi), %ymm3, %ymm6\n"
	"	ud2\n"
	".p2align 5\n"
	"idx: .quad 0, 0x10, 0x20, 0x30, 0x40, 0x50\n"
	"idx4: .long 0, 1, 2, 3, 8, 9, 10, 11\n"
	"maskt: .long -1, 0, 0, 0, 0, 0, 0, -1\n");
void run(u64 rdi, void (*f)(void));

void _start_c(void) {
	if (sys(9, BUF, 0x2000, 3, 0x100022, -1, 0) != (long)BUF) sys(60, 3, 0, 0, 0, 0, 0);
	u8 *b = (u8 *)BUF;
	for (int i = 0; i < 0x1000; i++) b[i] = (u8)i;
	sys(10, BUF + 0x1000, 0x1000, 1, 0, 0, 0); // the second page read-only
	u64 act[4] = {(u64)handler, 0x04000004UL, (u64)restorer, 0};
	sys(13, 11, (long)act, 0, 8, 0, 0);
	sys(13, 4, (long)act, 0, 8, 0, 0);
	struct { const char *n; void (*f)(void); } ts[] = {
		{"gather256", t_gather256}, {"gather128", t_gather128}, {"gatherdd", t_gatherdd},
		{"maskstore", t_maskstore}, {"pmaskstore", t_pmaskstore}, {"maskload", t_maskload}};
	for (int k = 0; k < 6; k++) {
		for (int i = 0xfe0; i < 0x1000; i++) b[i] = (u8)i;
		// The gathers fault on reading the protected page: make it none.
		sys(10, BUF + 0x1000, 0x1000, (k < 3 || k == 5) ? 0 : 1, 0, 0, 0);
		faultaddr = 0;
		run(BUF + 0xfe0, ts[k].f);
		puts_(ts[k].n); puts_(" fault="); hex(faultaddr, 16); puts_("\n");
		showreg(" ymm0", 0); showreg(" ymm1", 1); showreg(" ymm6", 6);
		puts_(" mem ");
		for (int i = 0xfe0; i < 0x1000; i++) hex(b[i], 2);
		puts_("\n");
	}
	flush();
	sys(60, 0, 0, 0, 0, 0, 0);
}
__asm__(".globl _start\n_start:\n and $-16, %rsp\n call _start_c\n");
