// A guest that makes code while it runs, the way a compiler in a program
// does: functions written into one page that is writable and executable,
// called, rewritten and called again. It prints what they return; a guest
// on translated code must print what one on the reference prints.
//
// TestNativeInstructions runs it with unkernel's instruction tests if it is
// in their directory (ROOMETTE_A64_TESTS), built like them:
//
//	aarch64-linux-gnu-gcc -std=gnu11 -O2 -static -o jittest jittest.c
#define _GNU_SOURCE
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/mman.h>

typedef uint64_t (*fn)(uint64_t *, uint64_t *, uint64_t);

enum { F0 = 0, F1 = 16, F2 = 32, F3 = 96, DATA = 1000 };

static uint32_t *buf;

static void emit(int at, const uint32_t *code, int n)
{
	memcpy(buf + at, code, 4 * n);
	__builtin___clear_cache((char *)(buf + at), (char *)(buf + at + n));
}

static uint64_t call(int at, uint64_t *a, uint64_t *b, uint64_t n)
{
	return ((fn)(buf + at))(a, b, n);
}

int main(void)
{
	uint64_t a[2] = {11, 12}, b[2] = {21, 22}, d = 1000, sum;
	// f0: add x0, x2, #1; ret
	uint32_t f0[] = {0x91000040 | 1 << 10, 0xd65f03c0};
	// f1: ldxp x3, x4, [x0]; clrex; add x0, x3, x4; ret. The pair is an
	// instruction that the emulator in the kernel runs itself.
	uint32_t f1[] = {0xc87f1003, 0xd503305f, 0x8b040060, 0xd65f03c0};
	// f2: the sum of 1 to x2, by a loop inside the page.
	uint32_t f2[] = {0xd2800003, 0x8b020063, 0xf1000442, 0x54ffffc1, 0xaa0303e0, 0xd65f03c0};
	// f3: ldr x0, DATA; ret. The data is in the page of the code.
	uint32_t f3[] = {0x58000000 | (DATA - F3) << 5, 0xd65f03c0};

	buf = mmap(0, 1 << 16, PROT_READ | PROT_WRITE | PROT_EXEC, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	if (buf == MAP_FAILED) {
		perror("mmap");
		return 1;
	}
	emit(F0, f0, 2);
	emit(F1, f1, 4);
	emit(F2, f2, 6);
	emit(F3, f3, 2);
	memcpy(buf + DATA, &d, 8);
	for (int i = 0; i < 3; i++)
		printf("as written: %lu %lu %lu %lu\n", call(F0, a, b, 5), call(F1, a, b, 0), call(F2, a, b, 100), call(F3, a, b, 0));

	// One function gets other code. Its neighbours stay.
	f0[0] = 0x91000040 | 2 << 10;
	emit(F0, f0, 2);
	printf("f0 rewritten: %lu, the others %lu %lu %lu\n", call(F0, a, b, 5), call(F1, a, b, 0), call(F2, a, b, 100), call(F3, a, b, 0));

	// The instruction that the kernel's emulator runs gets another base.
	f1[0] = 0xc87f1023;
	emit(F1, f1, 1);
	printf("f1 rewritten: %lu %lu\n", call(F1, a, b, 0), call(F1, a, b, 0));
	f1[0] = 0xc87f1003;
	emit(F1, f1, 1);
	printf("f1 as it was: %lu\n", call(F1, a, b, 0));

	// Data in the page of the code changes, with no word to the caches.
	sum = 0;
	for (uint64_t i = 0; i < 300; i++) {
		d = i * 3;
		memcpy(buf + DATA, &d, 8);
		sum += call(F3, a, b, 0) + call(F2, a, b, 10);
	}
	printf("data: %lu\n", sum);

	// A function is patched again and again, as a call site is whose
	// target changes, between calls of it and of its neighbours.
	sum = 0;
	for (uint32_t i = 0; i < 300; i++) {
		f0[0] = 0x91000040 | (i & 0xfff) << 10;
		emit(F0, f0, 1);
		sum += call(F0, a, b, i) + call(F2, a, b, 7) + call(F1, a, b, 0);
		if (i % 50 == 0) {
			f1[0] ^= 0x20; // the other base
			emit(F1, f1, 1);
		}
	}
	printf("patched: %lu\n", sum);

	// New code by plain stores, with no word to the instruction cache.
	// The reference sees every store of the guest's; so does the
	// translator, when code next runs from the page.
	sum = 0;
	for (uint32_t i = 0; i < 100; i++) {
		volatile uint32_t *w = buf + F0;
		*w = 0x91000040 | (i + 7) << 10;
		sum += call(F0, a, b, 1);
	}
	printf("unflushed: %lu\n", sum);

	// The store that rewrites an instruction is not the first into the
	// page since code last ran from it: a store of data comes before. A
	// translator hands the kernel's emulator only that first one, so
	// nothing but the word to the instruction cache tells the emulator
	// that the instruction it runs itself is another now.
	for (int i = 0; i < 6; i++) {
		d = 2000 + i;
		memcpy(buf + DATA, &d, 8);
		f1[0] ^= 0x20;
		emit(F1, f1, 1);
		printf("f1 after data: %lu %lu\n", call(F1, a, b, 0), call(F3, a, b, 0));
	}
	return 0;
}
