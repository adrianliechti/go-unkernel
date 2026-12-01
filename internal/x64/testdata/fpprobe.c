// fpprobe runs instructions of floating point on the processor, each from
// the registers and MXCSR that a case gives, and records what they left:
// the signal that ended them (SIGFPE for #XM, else SIGILL from the UD2 that
// follows), MXCSR, the flags, RAX and YMM0 to YMM3 as the signal frame has
// them. TestFPOracle (fp_oracle_test.go) writes the cases and compares the
// interpreter with what this prints.
//
// Build it as vexprobe.c says, and run it as
//
//	./fpprobe cases.bin > results.bin
//
// A case is 160 bytes: the length of the code and 15 bytes of it, YMM0 to
// YMM3, RAX and MXCSR. A result is 152 bytes: the signal, where it came
// from in the code (and the code of SIGFPE above), MXCSR, RFLAGS, RAX and
// YMM0 to YMM3.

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

// The compiler copies structures with it.
void *memcpy(void *d, const void *s, unsigned long n) {
	for (unsigned long i = 0; i < n; i++)
		((char *)d)[i] = ((const char *)s)[i];
	return d;
}

#define CODE 0x40000000UL
#define ALT 0x50000000UL

struct input {
	u8 len, code[15];
	u8 ymm[4][32];
	u64 rax;
	u32 mxcsr, pad;
};
struct output {
	u32 sig, at, mxcsr, flags;
	u64 rax;
	u8 ymm[4][32];
};

u64 saved[8];
struct input *current;
struct output result;

void recover(void);
void enter(void);
void restorer(void);
u64 code_at = CODE;

__asm__(".text\n"
	"enter:\n"
	"	mov %rbx, saved+0(%rip)\n mov %rbp, saved+8(%rip)\n mov %r12, saved+16(%rip)\n"
	"	mov %r13, saved+24(%rip)\n mov %r14, saved+32(%rip)\n mov %r15, saved+40(%rip)\n"
	"	mov %rsp, saved+48(%rip)\n"
	"	mov current(%rip), %rsi\n"
	"	ldmxcsr 152(%rsi)\n"
	"	vmovdqu 16(%rsi), %ymm0\n vmovdqu 48(%rsi), %ymm1\n vmovdqu 80(%rsi), %ymm2\n vmovdqu 112(%rsi), %ymm3\n"
	"	mov 144(%rsi), %rax\n"
	"	push $0x202\n popf\n"
	"	jmp *code_at(%rip)\n"
	"recover:\n"
	"	mov saved+0(%rip), %rbx\n mov saved+8(%rip), %rbp\n mov saved+16(%rip), %r12\n"
	"	mov saved+24(%rip), %r13\n mov saved+32(%rip), %r14\n mov saved+40(%rip), %r15\n"
	"	mov saved+48(%rip), %rsp\n"
	"	vzeroall\n"
	"	ret\n"
	"restorer:\n"
	"	mov $15, %eax\n"
	"	syscall\n");

static void handler(int sig, void *info, void *ucontext) {
	u64 *g = (u64 *)((char *)ucontext + 40);
	u8 *fp = *(u8 **)((char *)ucontext + 224);
	result.sig = sig;
	result.at = g[16] - CODE;
	if (sig == 8)
		result.at |= *(u32 *)((char *)info + 8) << 16; // si_code
	result.flags = g[17];
	result.rax = g[13];
	result.mxcsr = *(u32 *)(fp + 24);
	u64 bv = *(u64 *)(fp + 512);
	for (int i = 0; i < 4; i++) {
		for (int j = 0; j < 16; j++) {
			result.ymm[i][j] = fp[160 + 16 * i + j];
			result.ymm[i][16 + j] = bv & 4 ? fp[576 + 16 * i + j] : 0;
		}
	}
	g[16] = (u64)recover;
	g[15] = saved[6];
	g[17] = 0x202;
	// The handler's own MXCSR goes back too: no exception left pending.
	*(u32 *)(fp + 24) = 0x1f80;
}

static void writeAll(char *b, long n) {
	while (n > 0) {
		long k = sys(1, 1, (long)b, n, 0, 0, 0);
		if (k <= 0)
			sys(60, 4, 0, 0, 0, 0, 0);
		b += k;
		n -= k;
	}
}

void _start_c(u64 *sp) {
	long fd = sys(2, sp[2], 0, 0, 0, 0, 0);
	if (fd < 0)
		sys(60, 1, 0, 0, 0, 0, 0);
	long size = sys(8, fd, 0, 2, 0, 0, 0);
	sys(8, fd, 0, 0, 0, 0, 0);
	char *in = (char *)sys(9, 0, size, 3, 0x22, -1, 0);
	for (long got = 0; got < size;) {
		long n = sys(0, fd, (long)in + got, size - got, 0, 0, 0);
		if (n <= 0)
			sys(60, 2, 0, 0, 0, 0, 0);
		got += n;
	}
	if (sys(9, CODE, 4096, 3, 0x100022, -1, 0) != (long)CODE || sys(9, ALT, 65536, 3, 0x100022, -1, 0) != (long)ALT)
		sys(60, 3, 0, 0, 0, 0, 0);
	u64 ss[3] = {ALT, 0, 65536};
	sys(131, (long)ss, 0, 0, 0, 0, 0);
	u64 act[4] = {(u64)handler, 0x04000004UL | 0x08000000UL | 0x40000000UL, (u64)restorer, 0};
	for (int sig = 4; sig <= 11; sig++)
		if (sig != 9)
			sys(13, sig, (long)act, 0, 8, 0, 0);
	static struct output out[256];
	int n = 0;
	for (long at = 0; at + (long)sizeof(struct input) <= size; at += sizeof(struct input)) {
		current = (struct input *)(in + at);
		u8 *code = (u8 *)CODE;
		sys(10, CODE, 4096, 3, 0, 0, 0);
		for (int i = 0; i < 15; i++)
			code[i] = i < current->len ? current->code[i] : 0x90;
		code[current->len] = 0x0f;
		code[current->len + 1] = 0x0b;
		sys(10, CODE, 4096, 5, 0, 0, 0);
		enter();
		out[n++] = result;
		if (n == 256) {
			writeAll((char *)out, sizeof out);
			n = 0;
		}
	}
	writeAll((char *)out, n * sizeof(struct output));
	sys(60, 0, 0, 0, 0, 0, 0);
}

__asm__(".globl _start\n_start:\n mov %rsp, %rdi\n and $-16, %rsp\n call _start_c\n");
