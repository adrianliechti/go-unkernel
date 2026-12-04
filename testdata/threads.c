// A program of several threads for a guest with several CPUs: counters that
// the threads add to with atomic instructions, locks made of them, a lock
// that sleeps in the kernel, an algorithm that is only right if a store is
// seen before the load after it, and code that one thread writes while the
// others run code beside it. It prints "threads ok", or what went wrong.
//
// It needs no C library:
//
//	clang -O2 -ffreestanding -fno-builtin -fno-stack-protector -nostdlib -static -fuse-ld=lld \
//	    --target=aarch64-linux-gnu -mno-outline-atomics -o threads-arm64.elf threads.c
//	... --target=aarch64-linux-gnu -march=armv8.1-a -o threads-arm64-lse.elf threads.c
//	... --target=x86_64-linux-gnu -o threads-amd64.elf threads.c
//
// With an argument it is the number of threads (4 if there is none), and
// with a second one the parts to run: 1 for the counters, 2 for the locks,
// 4 for the algorithm and 8 for the code, added up.

typedef unsigned long u64;
typedef unsigned int u32;
typedef unsigned char u8;

#if defined(__aarch64__)
#define SYS_write 64
#define SYS_exit 93
#define SYS_exit_group 94
#define SYS_futex 98
#define SYS_sched_yield 124
#define SYS_mmap 222
#define SYS_clone 220
static long syscall6(long n, long a, long b, long c, long d, long e, long f) {
	register long x8 __asm__("x8") = n, x0 __asm__("x0") = a, x1 __asm__("x1") = b, x2 __asm__("x2") = c,
		      x3 __asm__("x3") = d, x4 __asm__("x4") = e, x5 __asm__("x5") = f;
	__asm__ volatile("svc 0" : "+r"(x0) : "r"(x8), "r"(x1), "r"(x2), "r"(x3), "r"(x4), "r"(x5) : "memory");
	return x0;
}
// start_thread(flags, stack, ctid): the child takes its function and
// argument from its stack.
__asm__(".text\n.global start_thread\nstart_thread:\n"
	"mov x4, x2\nmov x2, #0\nmov x3, #0\nmov x8, #220\nsvc 0\ncbz x0, 1f\nret\n"
	"1: ldp x1, x0, [sp], #16\nblr x1\nmov x0, #0\nmov x8, #93\nsvc 0\n"
	".global _start\n_start:\nmov x0, sp\nbl start\n");
static void flush(void *from, void *to) {
	for (u64 p = (u64)from & ~63UL; p < (u64)to; p += 64)
		__asm__ volatile("dc cvau, %0" : : "r"(p));
	__asm__ volatile("dsb ish");
	for (u64 p = (u64)from & ~63UL; p < (u64)to; p += 64)
		__asm__ volatile("ic ivau, %0" : : "r"(p));
	__asm__ volatile("dsb ish\nisb");
}
// mov w0, #v; ret
static void emit(u8 *at, u32 v) {
	u32 code[2] = {0x52800000 | (v & 0xffff) << 5, 0xd65f03c0};
	for (int i = 0; i < 8; i++)
		at[i] = ((u8 *)code)[i];
	flush(at, at + 8);
}
#define FN_BYTES 8
#else
#define SYS_write 1
#define SYS_exit 60
#define SYS_exit_group 231
#define SYS_futex 202
#define SYS_sched_yield 24
#define SYS_mmap 9
#define SYS_clone 56
static long syscall6(long n, long a, long b, long c, long d, long e, long f) {
	register long r10 __asm__("r10") = d, r8 __asm__("r8") = e, r9 __asm__("r9") = f;
	long r;
	__asm__ volatile("syscall" : "=a"(r) : "a"(n), "D"(a), "S"(b), "d"(c), "r"(r10), "r"(r8), "r"(r9) : "rcx", "r11", "memory");
	return r;
}
__asm__(".text\n.global start_thread\nstart_thread:\n"
	"mov %rdx, %r10\nxor %edx, %edx\nxor %r8d, %r8d\nmov $56, %eax\nsyscall\ntest %rax, %rax\njz 1f\nret\n"
	"1: pop %rax\npop %rdi\ncall *%rax\nxor %edi, %edi\nmov $60, %eax\nsyscall\n"
	".global _start\n_start:\nmov %rsp, %rdi\nand $-16, %rsp\ncall start\n");
// mov eax, v; ret: the constant is stored in one piece, as a program does
// that changes code which other threads run.
static void emit(u8 *at, u32 v) {
	at[0] = 0xb8;
	at[5] = 0xc3;
	__atomic_store_n((u32 *)(at + 1), v, __ATOMIC_RELAXED);
}
#define FN_BYTES 8
#endif

long start_thread(long flags, void *stack, int *ctid);

static void print(const char *s) {
	long n = 0;
	while (s[n])
		n++;
	syscall6(SYS_write, 1, (long)s, n, 0, 0, 0);
}
static void number(u64 v) {
	char b[24];
	int i = 23;
	b[i] = 0;
	do
		b[--i] = '0' + v % 10;
	while (v /= 10);
	print(b + i);
}
static void fail(const char *what, u64 got, u64 want) {
	print("FAIL ");
	print(what);
	print(": ");
	number(got);
	print(", not ");
	number(want);
	print("\n");
	syscall6(SYS_exit_group, 1, 0, 0, 0, 0, 0);
}

// A thread that waits for another spins, and after a while lets the other
// run: on one CPU it would wait until its time is up.
static void wait(int *spins) {
	if (++*spins % 256 == 0)
		syscall6(SYS_sched_yield, 0, 0, 0, 0, 0, 0);
}

#define MAX 16
static int threads = 4;
static int tids[MAX];

static void run(void (*f)(void *)) {
	for (long i = 0; i < threads; i++) {
		u64 *stack = (u64 *)syscall6(SYS_mmap, 0, 1 << 16, 3, 0x22, -1, 0) + (1 << 13);
		*--stack = i;
		*--stack = (u64)f;
		__atomic_store_n(&tids[i], 1, __ATOMIC_SEQ_CST);
		// CLONE_VM, FS, FILES, SIGHAND, THREAD, SYSVSEM, CHILD_CLEARTID
		if (start_thread(0x100 | 0x200 | 0x400 | 0x800 | 0x10000 | 0x40000 | 0x200000, stack, &tids[i]) < 0)
			fail("clone", i, 0);
	}
	for (int i = 0; i < threads; i++) {
		int t;
		while ((t = __atomic_load_n(&tids[i], __ATOMIC_SEQ_CST)) != 0)
			syscall6(SYS_futex, (long)&tids[i], 0, t, 0, 0, 0);
	}
}

#define ROUNDS 20000

// Counters of every size, side by side, that all threads add to.
static struct {
	u8 b[2];
	unsigned short h;
	u32 w;
	u64 x;
} counters;
static u64 exchanged;
static void count(void *arg) {
	for (int i = 0; i < ROUNDS; i++) {
		__atomic_fetch_add(&counters.b[0], 1, __ATOMIC_SEQ_CST);
		__atomic_fetch_sub(&counters.b[1], 1, __ATOMIC_RELAXED);
		__atomic_fetch_add(&counters.h, 3, __ATOMIC_SEQ_CST);
		__atomic_add_fetch(&counters.w, 5, __ATOMIC_ACQ_REL);
		__atomic_fetch_xor(&counters.x, 1UL << (8 + (long)arg), __ATOMIC_SEQ_CST);
		__atomic_fetch_or(&counters.x, 1, __ATOMIC_SEQ_CST);
		__atomic_fetch_and(&counters.x, ~2UL, __ATOMIC_SEQ_CST);
		// Each thread leaves what it got in turn: the sum stays.
		u64 mine = __atomic_exchange_n(&exchanged, 0, __ATOMIC_SEQ_CST);
		u64 seen;
		do
			seen = __atomic_load_n(&exchanged, __ATOMIC_RELAXED);
		while (!__atomic_compare_exchange_n(&exchanged, &seen, seen + mine + 1, 1, __ATOMIC_SEQ_CST, __ATOMIC_RELAXED));
	}
}

// A lock that spins, and one that sleeps in the kernel.
static u8 spin;
static int sleeper;
static volatile u64 spun, slept;
static void lock(void *arg) {
	for (int i = 0; i < ROUNDS; i++) {
		int spins = 0;
		while (__atomic_exchange_n(&spin, 1, __ATOMIC_ACQUIRE))
			wait(&spins);
		spun = spun + 1;
		__atomic_store_n(&spin, 0, __ATOMIC_RELEASE);

		int c = 0;
		if (!__atomic_compare_exchange_n(&sleeper, &c, 1, 0, __ATOMIC_SEQ_CST, __ATOMIC_SEQ_CST)) {
			if (c != 2)
				c = __atomic_exchange_n(&sleeper, 2, __ATOMIC_SEQ_CST);
			while (c != 0) {
				syscall6(SYS_futex, (long)&sleeper, 0, 2, 0, 0, 0);
				c = __atomic_exchange_n(&sleeper, 2, __ATOMIC_SEQ_CST);
			}
		}
		slept = slept + 1;
		if (__atomic_fetch_sub(&sleeper, 1, __ATOMIC_SEQ_CST) != 1) {
			__atomic_store_n(&sleeper, 0, __ATOMIC_SEQ_CST);
			syscall6(SYS_futex, (long)&sleeper, 1, 1, 0, 0, 0);
		}
	}
}

// Two threads at a time, with a lock that holds only if each sees the
// other's store before its own load: Peterson's. The compiler must not see
// that the load after a store is of the same place, or it takes what was
// stored for what is loaded, and there is no lock: so each access is
// through a pointer that it reads again.
static int want[2], turn;
static int *volatile turns = &turn;
static u8 seat[2];
static volatile u64 paired;
static void peterson(void *arg) {
	for (int i = 0; i < ROUNDS; i++) {
		int me = 0, spins = 0;
		while (__atomic_exchange_n(&seat[me], 1, __ATOMIC_SEQ_CST)) {
			me ^= 1;
			wait(&spins);
		}
		__atomic_store_n(&want[me], 1, __ATOMIC_SEQ_CST);
		__atomic_store_n(turns, 1 - me, __ATOMIC_SEQ_CST);
		while (__atomic_load_n(&want[1 - me], __ATOMIC_SEQ_CST) && __atomic_load_n(turns, __ATOMIC_SEQ_CST) == 1 - me)
			wait(&spins);
		paired = paired + 1;
		__atomic_store_n(&want[me], 0, __ATOMIC_SEQ_CST);
		__atomic_store_n(&seat[me], 0, __ATOMIC_SEQ_CST);
	}
}

// Code that changes: each thread has a function in one page, writes it
// again and again and calls it, and calls the first thread's too, which
// has to be one of those that this thread wrote there... the first thread
// says which with a counter that it raises before and after.
static u8 *code;
static u32 version;
static void jit(void *arg) {
	long me = (long)arg;
	u8 *mine = code + 64 * me;
	for (u32 i = 1; i <= ROUNDS / 4; i++) {
		u32 v = (u32)(me << 12) | (i & 0xfff);
		if (me == 0)
			__atomic_add_fetch(&version, 1, __ATOMIC_SEQ_CST);
		emit(mine, v);
		if (me == 0)
			__atomic_add_fetch(&version, 1, __ATOMIC_SEQ_CST);
		u32 got = ((u32(*)(void))mine)();
		if (got != v)
			fail("the code a thread wrote", got, v);
		// The first thread's function: if it was not being written, it
		// is the one that its counter says.
		u32 before = __atomic_load_n(&version, __ATOMIC_SEQ_CST);
		got = ((u32(*)(void))code)();
		u32 after = __atomic_load_n(&version, __ATOMIC_SEQ_CST);
		if (me != 0 && before == after && !(before & 1) && got != ((before / 2) & 0xfff))
			fail("the code another thread wrote", got, (before / 2) & 0xfff);
	}
}

static int argument(const char *a) {
	int n = 0;
	while (*a)
		n = 10 * n + *a++ - '0';
	return n;
}

void start(u64 *sp) {
	int parts = 15;
	if (sp[0] > 1) {
		threads = argument((char *)sp[2]);
		if (threads < 1 || threads > MAX)
			fail("threads", threads, MAX);
	}
	if (sp[0] > 2)
		parts = argument((char *)sp[3]);
	u64 n = (u64)threads * ROUNDS;

	if (parts & 1) {
		run(count);
		if (counters.b[0] != (u8)n || counters.b[1] != (u8)-n || counters.h != (unsigned short)(3 * n) || counters.w != (u32)(5 * n))
			fail("small counters", counters.b[0] | counters.b[1] << 8 | (u64)counters.h << 16 | (u64)counters.w << 32, n);
		if (counters.x != 1)
			fail("bits", counters.x, 1);
		if (exchanged != n)
			fail("exchanged", exchanged, n);
	}
	if (parts & 2) {
		run(lock);
		if (spun != n)
			fail("a lock that spins", spun, n);
		if (slept != n)
			fail("a lock that sleeps", slept, n);
	}
	if (parts & 4) {
		run(peterson);
		if (paired != n)
			fail("a lock of two stores and loads", paired, n);
	}
	if (parts & 8) {
		code = (u8 *)syscall6(SYS_mmap, 0, 4096, 7, 0x22, -1, 0);
		for (int i = 0; i < threads; i++)
			emit(code + 64 * i, 0);
		run(jit);
	}
	print("threads ok\n");
	syscall6(SYS_exit_group, 0, 0, 0, 0, 0, 0);
}
