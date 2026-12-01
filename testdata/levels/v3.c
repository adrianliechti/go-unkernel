// v3 exercises what x86-64-v3 adds and prints one hash per area, so that the
// same binary can be compared across real hardware and Roomette's guests on
// different hosts. Build: x86_64-linux-gnu-gcc -O3 -march=x86-64-v3 -static.
#include <cpuid.h>
#include <immintrin.h>
#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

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
	static const double s[] = {0.0, -0.0, 1.0, -1.0, INFINITY, -INFINITY, NAN, 1e-310, -1e-310, 1.7e308, 1e-17, 0.5, 2.5, -2.5, 1e16, 3.0};
	uint64_t r = next();
	if (r % 4 == 0) return s[r / 4 % 16];
	return (double)((int64_t)(r >> 11)) / 12345.678;
}

static void cpu(void) {
	unsigned a, b, c, d;
	begin();
	__cpuid(1, a, b, c, d);
	unsigned v1 = c & (1u << 12 | 1u << 26 | 1u << 27 | 1u << 28 | 1u << 29 | 1u << 22 | 1u << 23 | 1u << 20 | 1u << 19 | 1u << 9 | 1u << 0 | 1u << 13);
	__cpuid_count(7, 0, a, b, c, d);
	unsigned v7 = b & (1u << 3 | 1u << 5 | 1u << 8);
	__cpuid(0x80000001, a, b, c, d);
	unsigned v8 = c & (1u << 5 | 1u << 0);
	unsigned xcr0 = (unsigned)_xgetbv(0) & 7;
	printf("cpuid1.ecx %08x cpuid7.ebx %08x ext.ecx %08x xcr0 %x\n", v1, v7, v8, xcr0);
	mix(&v1, 4), mix(&v7, 4), mix(&v8, 4), mix(&xcr0, 4);
	end("cpu");
}

#define N 96
static float A[N][N], B[N][N], C[N][N];
static void matmul(void) {
	begin();
	for (int i = 0; i < N; i++)
		for (int j = 0; j < N; j++) A[i][j] = (float)(next() % 1000) / 37.0f, B[i][j] = (float)(next() % 1000) / 41.0f;
	for (int i = 0; i < N; i++)
		for (int j = 0; j < N; j++) {
			float s = 0;
			for (int k = 0; k < N; k++) s += A[i][k] * B[k][j];
			C[i][j] = s;
		}
	mix(C, sizeof C);
	double x[1024], y[1024], z = 0;
	for (int i = 0; i < 1024; i++) x[i] = speciald(), y[i] = speciald();
	for (int i = 0; i < 1024; i++) if (isfinite(x[i]) && isfinite(y[i])) z = fma(x[i], y[i], z * 0.5);
	mix(&z, 8);
	end("matmul");
}

static void fp(void) {
	begin();
	for (int r = 0; r < 2000; r++) {
		float af[8], bf[8], cf[8];
		double ad[4], bd[4], cd[4];
		for (int i = 0; i < 8; i++) af[i] = specialf(), bf[i] = specialf(), cf[i] = specialf();
		for (int i = 0; i < 4; i++) ad[i] = speciald(), bd[i] = speciald(), cd[i] = speciald();
		__m256 a = _mm256_loadu_ps(af), b = _mm256_loadu_ps(bf), c = _mm256_loadu_ps(cf);
		__m256d e = _mm256_loadu_pd(ad), f = _mm256_loadu_pd(bd), g = _mm256_loadu_pd(cd);
		__m256 o[] = {_mm256_fmadd_ps(a, b, c), _mm256_fmsub_ps(a, b, c), _mm256_fnmadd_ps(a, b, c), _mm256_fnmsub_ps(a, b, c),
			_mm256_fmaddsub_ps(a, b, c), _mm256_fmsubadd_ps(a, b, c), _mm256_add_ps(a, b), _mm256_mul_ps(a, b), _mm256_div_ps(a, b),
			_mm256_sqrt_ps(a), _mm256_min_ps(a, b), _mm256_max_ps(a, b), _mm256_round_ps(a, _MM_FROUND_TO_NEAREST_INT | _MM_FROUND_NO_EXC),
			_mm256_round_ps(a, _MM_FROUND_TO_NEG_INF | _MM_FROUND_NO_EXC), _mm256_hadd_ps(a, b), _mm256_addsub_ps(a, b), _mm256_andnot_ps(a, b),
			_mm256_cmp_ps(a, b, _CMP_LT_OQ), _mm256_cmp_ps(a, b, _CMP_UNORD_Q), _mm256_cmp_ps(a, b, _CMP_NGE_UQ), _mm256_blendv_ps(a, b, c),
			_mm256_dp_ps(a, b, 0xf1), _mm256_cvtepi32_ps(_mm256_cvttps_epi32(a)), _mm256_permutevar_ps(a, _mm256_castps_si256(b)),
			_mm256_permute2f128_ps(a, b, 0x21), _mm256_moveldup_ps(a), _mm256_unpackhi_ps(a, b), _mm256_shuffle_ps(a, b, 0x9c)};
		__m256d p[] = {_mm256_fmadd_pd(e, f, g), _mm256_fnmsub_pd(e, f, g), _mm256_fmaddsub_pd(e, f, g), _mm256_sqrt_pd(e), _mm256_div_pd(e, f),
			_mm256_max_pd(e, f), _mm256_round_pd(e, _MM_FROUND_TO_ZERO | _MM_FROUND_NO_EXC), _mm256_cvtps_pd(_mm256_cvtpd_ps(e)),
			_mm256_permute4x64_pd(e, 0x1b), _mm256_hsub_pd(e, f), _mm256_cmp_pd(e, f, _CMP_GE_OS)};
		__m128 s = _mm_fmadd_ss(_mm256_castps256_ps128(a), _mm256_castps256_ps128(b), _mm256_castps256_ps128(c));
		__m128d t = _mm_fmsub_sd(_mm256_castpd256_pd128(e), _mm256_castpd256_pd128(f), _mm256_castpd256_pd128(g));
		for (unsigned i = 0; i < sizeof o / sizeof o[0]; i++) {
			float v[8];
			_mm256_storeu_ps(v, o[i]);
			for (int k = 0; k < 8; k++) if (isnan(v[k])) v[k] = NAN * (signbit(v[k]) ? -1 : 1); // keep NaN payloads
			mix(v, sizeof v);
		}
		mix(p, sizeof p), mix(&s, 16), mix(&t, 16);
		int m = _mm256_movemask_ps(o[17]) | _mm256_movemask_pd(p[10]) << 8 | _mm256_testz_ps(a, b) << 12 | _mm256_testc_pd(e, f) << 13;
		mix(&m, 4);
	}
	mix((unsigned[]){_mm_getcsr() & 0x3f}, 4);
	end("fp");
}

static void integer(void) {
	begin();
	int32_t table[4096];
	for (int i = 0; i < 4096; i++) table[i] = (int32_t)next();
	for (int r = 0; r < 3000; r++) {
		uint64_t w[8];
		for (int i = 0; i < 8; i++) w[i] = next();
		__m256i a = _mm256_loadu_si256((void *)w), b = _mm256_loadu_si256((void *)(w + 4));
		__m256i idx = _mm256_and_si256(a, _mm256_set1_epi32(4095));
		__m256i o[] = {_mm256_add_epi8(a, b), _mm256_adds_epi16(a, b), _mm256_subs_epu8(a, b), _mm256_mullo_epi32(a, b), _mm256_mulhi_epi16(a, b),
			_mm256_mul_epu32(a, b), _mm256_madd_epi16(a, b), _mm256_maddubs_epi16(a, b), _mm256_sad_epu8(a, b), _mm256_shuffle_epi8(a, b),
			_mm256_permutevar8x32_epi32(a, b), _mm256_permute4x64_epi64(a, 0x4e), _mm256_permute2x128_si256(a, b, 0x31), _mm256_alignr_epi8(a, b, 5),
			_mm256_blendv_epi8(a, b, _mm256_xor_si256(a, b)), _mm256_blend_epi32(a, b, 0xa5), _mm256_unpacklo_epi16(a, b), _mm256_packs_epi32(a, b),
			_mm256_packus_epi16(a, b), _mm256_slli_epi32(a, 7), _mm256_srai_epi16(a, 3), _mm256_sllv_epi64(a, _mm256_and_si256(b, _mm256_set1_epi64x(127))),
			_mm256_srlv_epi32(a, _mm256_and_si256(b, _mm256_set1_epi32(63))), _mm256_srav_epi32(a, _mm256_and_si256(b, _mm256_set1_epi32(63))),
			_mm256_cmpgt_epi64(a, b), _mm256_cmpeq_epi8(a, b), _mm256_max_epu16(a, b), _mm256_min_epi8(a, b), _mm256_abs_epi16(a), _mm256_sign_epi32(a, b),
			_mm256_hadd_epi16(a, b), _mm256_avg_epu8(a, b), _mm256_broadcastb_epi8(_mm256_castsi256_si128(a)), _mm256_broadcastq_epi64(_mm256_castsi256_si128(b)),
			_mm256_inserti128_si256(a, _mm256_extracti128_si256(b, 1), 0), _mm256_i32gather_epi32(table, idx, 4),
			_mm256_mask_i32gather_epi32(a, table, idx, b, 4), _mm256_cvtepu8_epi32(_mm256_castsi256_si128(a)), _mm256_cvtepi16_epi64(_mm256_castsi256_si128(b)),
			_mm256_bslli_epi128(a, 3), _mm256_srli_si256(b, 9), _mm256_andnot_si256(a, b), _mm256_mpsadbw_epu8(a, b, 0x2d)};
		mix(o, sizeof o);
		int32_t store[8] = {0};
		_mm256_maskstore_epi32(store, b, a);
		__m256i ml = _mm256_maskload_epi64((long long *)w, a);
		mix(store, sizeof store), mix(&ml, 32);
		int m = _mm256_movemask_epi8(o[25]) ^ _mm256_testz_si256(a, b) ^ _mm256_testnzc_si256(a, b) << 1;
		mix(&m, 4);
		uint64_t x = w[0], y = w[1];
		unsigned long long hi;
		uint64_t bm[] = {_pdep_u64(x, y), _pext_u64(x, y), _bzhi_u64(x, (unsigned)y & 127), _andn_u64(x, y), _blsr_u64(x), _blsi_u64(x), _blsmsk_u64(x),
			_tzcnt_u64(x & (y | 1)), _lzcnt_u64(x >> (y & 63)), _mulx_u64(x, y, &hi), hi, (uint64_t)((int64_t)x >> (y & 63)), x << (y & 63),
			(x >> (y & 63)) | (x << ((64 - (y & 63)) & 63)), _bextr_u64(x, (unsigned)y & 63, (unsigned)(y >> 8) & 63), __builtin_bswap64(x)};
		mix(bm, sizeof bm);
	}
	end("integer");
}

static void f16c(void) {
	begin();
	for (int r = 0; r < 4000; r++) {
		float v[8];
		for (int i = 0; i < 8; i++) v[i] = specialf() * (float)(r % 7 + 1) / 3.0f;
		__m256 a = _mm256_loadu_ps(v);
		__m128i hs[] = {_mm256_cvtps_ph(a, _MM_FROUND_TO_NEAREST_INT), _mm256_cvtps_ph(a, _MM_FROUND_TO_NEG_INF), _mm256_cvtps_ph(a, _MM_FROUND_TO_POS_INF),
			_mm256_cvtps_ph(a, _MM_FROUND_TO_ZERO), _mm256_cvtps_ph(a, _MM_FROUND_CUR_DIRECTION)};
		mix(hs, sizeof hs);
		__m256 back = _mm256_cvtph_ps(hs[0]);
		mix(&back, 32);
	}
	end("f16c");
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
			(size_t)(strrchr(buf1 + off, 'a') ? strrchr(buf1 + off, 'a') - buf1 : 0), (size_t)(memchr(buf1 + off, 'j', n) ? (char *)memchr(buf1 + off, 'j', n) - buf1 : 0),
			(size_t)(memcmp(buf1 + off, buf2 + off2, n) > 0), (size_t)(strcmp(buf1 + off, buf1 + off2) > 0), (size_t)(strncmp(buf1 + off, buf2 + off2, 40) < 0),
			(size_t)(strstr(buf1 + off, "ab") ? strstr(buf1 + off, "ab") - buf1 : 0), strspn(buf1 + off, "abcde"), strcspn(buf1 + off, "jkq"),
			(size_t)(strcasecmp(buf1 + off, buf2 + off2) > 0)};
		mix(res, sizeof res);
	}
	mix(buf2, sizeof buf2);
	end("strings");
}

static int cmp(const void *a, const void *b) { int64_t x = *(int64_t *)a, y = *(int64_t *)b; return (x > y) - (x < y); }
static void sorting(void) {
	begin();
	static int64_t v[200000];
	for (int i = 0; i < 200000; i++) v[i] = (int64_t)next();
	qsort(v, 200000, 8, cmp);
	mix(v, sizeof v);
	end("sort");
}

static void xsave(void) {
	begin();
	static unsigned char area[1024] __attribute__((aligned(64)));
	unsigned a, b, c, d;
	// Only what every v3 processor has: the AVX component's size and
	// place, and XSAVEOPT and XSAVEC. The total sizes and XGETBV with ECX=1
	// depend on what else the processor has.
	__cpuid_count(0xd, 1, a, b, c, d);
	unsigned sub1 = a & 3;
	mix(&sub1, 4);
	__cpuid_count(0xd, 2, a, b, c, d);
	mix(&a, 4), mix(&b, 4);
	memset(area, 0, sizeof area);
	__m256 keep = _mm256_set_ps(1, 2, 3, 4, 5, 6, 7, 8);
	__asm__ volatile("vmovups %0, %%ymm5" ::"m"(keep) : "xmm5");
	_xsave(area, 7);
	__asm__ volatile("vxorps %%ymm5, %%ymm5, %%ymm5" ::: "xmm5");
	_xrstor(area, 7);
	__m256 got;
	__asm__ volatile("vmovups %%ymm5, %0" : "=m"(got));
	mix(&got, 32);
	mix(area + 576 + 5 * 16, 16); // the upper half of ymm5
	memset(area, 0, sizeof area);
	_xsavec(area, 7);
	// XCOMP_BV says compacted, and the AVX component follows the legacy
	// area and the header: which components XSTATE_BV marks as in use is
	// the processor's to decide.
	mix((unsigned char[]){area[512 + 15] >> 7}, 1);
	end("xsave");
}

int main(void) {
	cpu();
	matmul();
	fp();
	integer();
	f16c();
	strings();
	sorting();
	xsave();
	return 0;
}
