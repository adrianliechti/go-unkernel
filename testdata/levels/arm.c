// arm exercises the AArch64 features that Roomette's guest offers beyond
// ARMv8.0 and prints one hash per area, to compare real hardware with
// Roomette's guests on different hosts. Build:
//   gcc -O3 -march=armv8.5-a+fp16+fp16fml+bf16 -mbranch-protection=pac-ret -static
#include <arm_acle.h>
#include <arm_neon.h>
#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <setjmp.h>
#include <signal.h>
#include <sys/auxv.h>

static uint64_t h;
static void mix(const void *p, size_t n) {
	const unsigned char *b = p;
	for (size_t i = 0; i < n; i++) h = (h ^ b[i]) * 0x100000001b3ULL;
}
static void begin(void) { h = 0xcbf29ce484222325ULL; }
static void end(const char *name) { printf("%-10s %016llx\n", name, (unsigned long long)h); }

static uint64_t rng = 88172645463325252ULL;
static uint64_t next(void) { rng ^= rng << 13; rng ^= rng >> 7; rng ^= rng << 17; return rng; }

static float specialf(void) {
	static const float s[] = {0.0f, -0.0f, 1.0f, -1.0f, INFINITY, -INFINITY, NAN, 1e-40f, -1e-40f, 3.4e38f, 1e-7f, 65504.0f, 65520.0f, 6e-8f, 0.5f, 2.5f};
	uint64_t r = next();
	if (r % 4 == 0) return s[r / 4 % 16];
	return (float)((int64_t)(r >> 11) % 2000000) / 997.0f;
}
static double speciald(void) {
	static const double s[] = {0.0, -0.0, 1.0, -1.0, INFINITY, -INFINITY, NAN, 1e-310, 2147483647.5, 9.3e18, -9.3e18, 0.5, 2.5, -2.5, 4294967296.0, -2147483648.5};
	uint64_t r = next();
	if (r % 4 == 0) return s[r / 4 % 16];
	return (double)((int64_t)(r >> 11)) / 12345.678;
}

// The features of the agreed set, as AT_HWCAP and AT_HWCAP2 have them.
static void cpu(void) {
	begin();
	unsigned long hw = getauxval(AT_HWCAP), hw2 = getauxval(AT_HWCAP2);
	unsigned long want = 1ul << 0 | 1ul << 1 | 1ul << 3 | 1ul << 4 | 1ul << 5 | 1ul << 6 | 1ul << 7 | 1ul << 8 | 1ul << 9 | 1ul << 10 |
		1ul << 12 | 1ul << 13 | 1ul << 14 | 1ul << 15 | 1ul << 16 | 1ul << 17 | 1ul << 20 | 1ul << 21 | 1ul << 23 | 1ul << 24 |
		1ul << 25 | 1ul << 26 | 1ul << 27 | 1ul << 29 | 1ul << 30 | 1ul << 31;
	unsigned long want2 = 1ul << 0 | 1ul << 7 | 1ul << 8 | 1ul << 14;
	printf("hwcap %08lx hwcap2 %08lx\n", hw & want, hw2 & want2);
	hw &= want, hw2 &= want2;
	mix(&hw, 8), mix(&hw2, 8);
	end("cpu");
}

static void fp16(void) {
	begin();
	static __fp16 a[4096], b[4096], c[4096];
	for (int i = 0; i < 4096; i++) a[i] = (__fp16)specialf(), b[i] = (__fp16)(specialf() / 64), c[i] = (__fp16)specialf();
	for (int i = 0; i < 4096; i++) c[i] = a[i] * b[i] + c[i] / (__fp16)3.0f;
	mix(c, sizeof c);
	for (int r = 0; r < 2000; r++) {
		float16x8_t x = vld1q_f16(a + (r % 4000)), y = vld1q_f16(b + (r * 7 % 4000)), z = vld1q_f16(c + (r * 13 % 4000));
		float16x8_t o[] = {vfmaq_f16(z, x, y), vfmsq_f16(z, x, y), vdivq_f16(x, y), vsqrtq_f16(vabsq_f16(x)), vmaxnmq_f16(x, y), vminq_f16(x, y),
			vrndnq_f16(x), vrndmq_f16(y), vrndxq_f16(z), vrecpeq_f16(x), vrsqrteq_f16(vabsq_f16(y)), vrecpsq_f16(x, y), vpaddq_f16(x, y),
			vmulxq_f16(x, y), vabdq_f16(x, y), vreinterpretq_f16_u16(vcgtq_f16(x, y)), vreinterpretq_f16_u16(vcageq_f16(x, y)),
			vcvtq_f16_s16(vcvtq_s16_f16(x)), vcvtq_f16_u16(vcvtaq_u16_f16(y)), vfmaq_laneq_f16(z, x, y, 3), vcvtq_n_f16_s16(vcvtq_n_s16_f16(x, 4), 4)};
		mix(o, sizeof o);
		__fp16 v[] = {vmaxvq_f16(x), vminnmvq_f16(y), vaddh_f16(a[r], b[r]), vsqrth_f16(vabsh_f16(a[r])), vfmah_f16(c[r], a[r], b[r])};
		mix(v, sizeof v);
		float32x4_t f = vcvt_f32_f16(vget_low_f16(x)), g = vdupq_n_f32(1.5f);
		float32x4_t l[] = {vfmlalq_low_f16(g, x, y), vfmlslq_high_f16(f, x, y), vfmlalq_laneq_high_f16(g, x, y, 5)};
		mix(l, sizeof l);
	}
	unsigned long fpsr;
	__asm__ volatile("mrs %0, fpsr" : "=r"(fpsr));
	mix(&fpsr, 8);
	end("fp16");
}

static void dot(void) {
	begin();
	for (int r = 0; r < 5000; r++) {
		uint64_t w[6] = {next(), next(), next(), next(), next(), next()};
		int8x16_t a = vreinterpretq_s8_u64(vld1q_u64(w)), b = vreinterpretq_s8_u64(vld1q_u64(w + 2));
		int32x4_t acc = vreinterpretq_s32_u64(vld1q_u64(w + 4));
		int32x4_t o[] = {vdotq_s32(acc, a, b), vreinterpretq_s32_u32(vdotq_u32(vreinterpretq_u32_s32(acc), vreinterpretq_u8_s8(a), vreinterpretq_u8_s8(b))),
			vdotq_laneq_s32(acc, a, b, 2)};
		mix(o, sizeof o);
		int16x8_t s = vreinterpretq_s16_s8(a), t = vreinterpretq_s16_s8(b), u = vreinterpretq_s16_s32(acc);
		int16x8_t q[] = {vqrdmlahq_s16(u, s, t), vqrdmlshq_s16(u, s, t), vqrdmlahq_laneq_s16(u, s, t, 6)};
		int32x4_t q2[] = {vqrdmlahq_s32(acc, vreinterpretq_s32_s8(a), vreinterpretq_s32_s8(b)), vqrdmlshq_laneq_s32(acc, vreinterpretq_s32_s8(a), vreinterpretq_s32_s8(b), 1)};
		int32_t sq = vqrdmlahs_s32((int32_t)w[0], (int32_t)w[1], (int32_t)w[2]);
		mix(q, sizeof q), mix(q2, sizeof q2), mix(&sq, 4);
	}
	unsigned long fpsr;
	__asm__ volatile("mrs %0, fpsr" : "=r"(fpsr));
	mix(&fpsr, 8);
	end("dot-rdm");
}

static void bf16(void) {
	begin();
	for (int r = 0; r < 3000; r++) {
		float f[12];
		for (int i = 0; i < 12; i++) f[i] = specialf() * (r % 3 ? 1.0f : 1e-38f);
		float32x4_t a = vld1q_f32(f), b = vld1q_f32(f + 4), acc = vld1q_f32(f + 8);
		bfloat16x8_t x = vcvtq_high_bf16_f32(vcvtq_low_bf16_f32(a), b), y = vcvtq_high_bf16_f32(vcvtq_low_bf16_f32(b), acc);
		float32x4_t o[] = {vbfdotq_f32(acc, x, y), vbfmmlaq_f32(acc, x, y), vbfmlalbq_f32(acc, x, y), vbfmlaltq_f32(acc, x, y), vbfdotq_laneq_f32(acc, x, y, 3),
			vbfmlalbq_laneq_f32(acc, x, y, 6)};
		mix(&x, 16), mix(&y, 16), mix(o, sizeof o);
		bfloat16_t s = vcvth_bf16_f32(f[r % 12]);
		mix(&s, 2);
	}
	end("bf16");
}

static void complex(void) {
	begin();
	for (int r = 0; r < 3000; r++) {
		float f[12];
		for (int i = 0; i < 12; i++) f[i] = specialf();
		float32x4_t a = vld1q_f32(f), b = vld1q_f32(f + 4), c = vld1q_f32(f + 8);
		float32x4_t o[] = {vcmlaq_f32(c, a, b), vcmlaq_rot90_f32(c, a, b), vcmlaq_rot180_f32(c, a, b), vcmlaq_rot270_f32(c, a, b),
			vcaddq_rot90_f32(a, b), vcaddq_rot270_f32(a, b), vcmlaq_laneq_f32(c, a, b, 1)};
		mix(o, sizeof o);
		float64x2_t d = vld1q_f64((double[]){speciald(), speciald()}), e = vld1q_f64((double[]){speciald(), speciald()});
		float64x2_t p[] = {vcmlaq_f64(d, d, e), vcmlaq_rot270_f64(d, e, d), vcaddq_rot90_f64(d, e)};
		mix(p, sizeof p);
		float16x8_t g = vcvt_high_f16_f32(vcvt_f16_f32(a), b), k = vcvt_high_f16_f32(vcvt_f16_f32(c), a);
		float16x8_t q[] = {vcmlaq_rot90_f16(g, k, g), vcaddq_rot270_f16(g, k)};
		mix(q, sizeof q);
	}
	end("fcma");
}

static void conversions(void) {
	begin();
	for (int r = 0; r < 20000; r++) {
		double d = speciald() * (r % 5 ? 1 : 1e9);
		int32_t j = __jcvt(d);
		mix(&j, 4);
		unsigned long nzcv;
		__asm__ volatile("fjcvtzs %w0, %d1\n mrs %0, nzcv" : "=r"(nzcv) : "w"(d));
		mix(&nzcv, 8);
		float32x4_t f = vld1q_f32((float[]){specialf() * 1e5f, specialf() * 1e9f, specialf(), (float)d});
		float64x2_t g = vld1q_f64((double[]){d, speciald() * 1e17});
		float32x4_t o[] = {vrnd32zq_f32(f), vrnd32xq_f32(f), vrnd64zq_f32(f), vrnd64xq_f32(f)};
		float64x2_t p[] = {vrnd32zq_f64(g), vrnd64xq_f64(g)};
		mix(o, sizeof o), mix(p, sizeof p);
	}
	unsigned long fpsr;
	__asm__ volatile("mrs %0, fpsr" : "=r"(fpsr));
	mix(&fpsr, 8);
	end("jscvt-frnt");
}

static void flags(void) {
	begin();
	for (int r = 0; r < 4000; r++) {
		uint64_t x = next(), in = (next() & 15) << 28;
		unsigned long o[6];
		__asm__ volatile("msr nzcv, %1\n cfinv\n mrs %0, nzcv" : "=r"(o[0]) : "r"(in));
		__asm__ volatile("msr nzcv, %1\n rmif %2, #13, #0xb\n mrs %0, nzcv" : "=r"(o[1]) : "r"(in), "r"(x));
		__asm__ volatile("msr nzcv, %1\n setf8 %w2\n mrs %0, nzcv" : "=r"(o[2]) : "r"(in), "r"(x));
		__asm__ volatile("msr nzcv, %1\n setf16 %w2\n mrs %0, nzcv" : "=r"(o[3]) : "r"(in), "r"(x));
		__asm__ volatile("msr nzcv, %1\n axflag\n mrs %0, nzcv" : "=r"(o[4]) : "r"(in));
		__asm__ volatile("msr nzcv, %1\n xaflag\n mrs %0, nzcv" : "=r"(o[5]) : "r"(in));
		mix(o, sizeof o);
	}
	unsigned long dit;
	__asm__ volatile("msr dit, #1\n mrs %0, dit\n msr dit, #0\n sb" : "=r"(dit));
	mix(&dit, 8);
	end("flagm");
}

static uint64_t shared[64] __attribute__((aligned(16)));
static sigjmp_buf jump;
static volatile int faults;
static void bus(int sig) { faults++; siglongjmp(jump, 1); }
static void rcpc(void) {
	begin();
	for (int i = 0; i < 64; i++) shared[i] = next();
	for (int r = 0; r < 20000; r++) {
		int i = (int)(next() % 30) * 2; // 16-byte aligned: the unaligned forms stay inside 16 bytes
		uint64_t a = __atomic_load_n(&shared[i], __ATOMIC_ACQUIRE);
		uint64_t v[5];
		unsigned char *p = (unsigned char *)&shared[i];
		__asm__ volatile("ldapr %0, [%1]" : "=r"(v[0]) : "r"(&shared[i]) : "memory");
		__asm__ volatile("ldapur %0, [%1, #3]" : "=r"(v[1]) : "r"(p) : "memory");
		__asm__ volatile("ldapursh %0, [%1, #-1]" : "=r"(v[2]) : "r"(p + 8) : "memory");
		__asm__ volatile("ldapurb %w0, [%1, #5]" : "=r"(v[3]) : "r"(p) : "memory");
		__asm__ volatile("stlur %1, [%2, #2]\n ldapr %0, [%3]" : "=r"(v[4]) : "r"(a ^ 0x55), "r"(p), "r"(&shared[i]) : "memory");
		mix(v, sizeof v);
	}
	// One that crosses 16 bytes is an alignment fault even with LSE2.
	signal(SIGBUS, bus);
	for (int r = 0; r < 4; r++) {
		uint64_t v = 0;
		if (sigsetjmp(jump, 1) == 0)
			__asm__ volatile("ldapur %0, [%1, #13]" : "=r"(v) : "r"(&shared[2 * r]) : "memory");
		mix(&v, 8);
	}
	signal(SIGBUS, SIG_DFL);
	mix((int *)&faults, 4);
	end("rcpc");
}

static __attribute__((noinline)) uint64_t leaf(uint64_t x) { return x * 3 + 1; }
static __attribute__((noinline)) uint64_t middle(uint64_t x) { return leaf(x) ^ leaf(x + 7); }
static void pauth(void) {
	begin();
	uint64_t s = 0;
	for (int r = 0; r < 100000; r++) s += middle((uint64_t)r);
	mix(&s, 8);
	for (int r = 0; r < 2000; r++) {
		uint64_t p = (uint64_t)&shared[r % 64], m = next(), o[6];
		__asm__ volatile("mov %0, %1\n pacda %0, %2" : "=&r"(o[0]) : "r"(p), "r"(m));
		__asm__ volatile("mov %0, %1\n autda %0, %2" : "=&r"(o[1]) : "r"(o[0]), "r"(m));
		__asm__ volatile("mov %0, %1\n xpacd %0" : "=&r"(o[2]) : "r"(o[0]));
		__asm__ volatile("pacga %0, %1, %2" : "=r"(o[4]) : "r"(p), "r"(m));
		// What a PAC looks like is the processor's, and so is what a failed
		// authentication does (a trap with FPAC, a pointer that faults
		// without): only that a signed pointer authenticates and strips
		// back to itself is compared.
		uint64_t c[] = {o[1] == p, o[2] == p};
		mix(c, sizeof c);
	}
	end("pauth");
}

static char buf1[1 << 16], buf2[1 << 16];
static void strings(void) {
	begin();
	for (size_t i = 0; i < sizeof buf1; i++) buf1[i] = "abcdefghij\0klmnopq"[next() % 18];
	for (int r = 0; r < 20000; r++) {
		size_t off = next() % 4096, off2 = next() % 4096, n = next() % 3000;
		memcpy(buf2 + off2, buf1 + off, n);
		memmove(buf2 + off2 + (next() % 64), buf2 + off2, n);
		memset(buf2 + (next() % 60000), (int)next(), next() % 2000);
		size_t res[] = {strlen(buf1 + off), strnlen(buf2 + off2, 500), (size_t)(strchr(buf1 + off, 'q') ? strchr(buf1 + off, 'q') - buf1 : 0),
			(size_t)(memchr(buf1 + off, 'j', n) ? (char *)memchr(buf1 + off, 'j', n) - buf1 : 0), (size_t)(memcmp(buf1 + off, buf2 + off2, n) > 0),
			(size_t)(strcmp(buf1 + off, buf1 + off2) > 0), (size_t)(strstr(buf1 + off, "ab") ? strstr(buf1 + off, "ab") - buf1 : 0), strspn(buf1 + off, "abcde")};
		mix(res, sizeof res);
	}
	mix(buf2, sizeof buf2);
	end("strings");
}

int main(void) {
	cpu();
	fp16();
	dot();
	bf16();
	complex();
	conversions();
	flags();
	rcpc();
	pauth();
	strings();
	return 0;
}
