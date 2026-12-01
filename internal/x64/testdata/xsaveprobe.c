// Probes XSAVE, XSAVEOPT, XSAVEC and XRSTOR on the host: what each saves
// from states in which each component is in use or not, what XRSTOR of
// both forms restores, and which headers make it fault. xsave_epyc.txt is
// what it printed on an AMD EPYC (Zen 4), and TestXSaveAgainstEPYC runs
// the same on the interpreter. Build it as vexprobe.c says, without a C
// library, and run it with no arguments.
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

static char out[1 << 16];
static int on;
static void puts_(const char *s) { while (*s) out[on++] = *s++; }
static void hex(u64 v, int n) {
	for (int i = n - 1; i >= 0; i--) out[on++] = "0123456789abcdef"[(v >> (4 * i)) & 15];
}
static void flush(void) { sys(1, 1, (long)out, on, 0, 0, 0); on = 0; }

static u8 setup[1024] __attribute__((aligned(64)));
static u8 area[2048] __attribute__((aligned(64)));
static u8 dump[1024] __attribute__((aligned(64)));

static void xrstor(u8 *a, u64 rfbm) {
	__asm__ volatile("xrstor64 (%0)" ::"r"(a), "a"((u32)rfbm), "d"((u32)(rfbm >> 32)) : "memory");
}
static void xsave(int kind, u8 *a, u64 rfbm) {
	switch (kind) {
	case 0: __asm__ volatile("xsave64 (%0)" ::"r"(a), "a"((u32)rfbm), "d"((u32)(rfbm >> 32)) : "memory"); break;
	case 1: __asm__ volatile("xsaveopt64 (%0)" ::"r"(a), "a"((u32)rfbm), "d"((u32)(rfbm >> 32)) : "memory"); break;
	case 2: __asm__ volatile("xsavec64 (%0)" ::"r"(a), "a"((u32)rfbm), "d"((u32)(rfbm >> 32)) : "memory"); break;
	}
}
static void fill(u8 *a, int n, u8 v) { for (int i = 0; i < n; i++) a[i] = v; }
static u64 rd64(u8 *a) { u64 v = 0; for (int i = 7; i >= 0; i--) v = v << 8 | a[i]; return v; }
static void wr64(u8 *a, u64 v) { for (int i = 0; i < 8; i++) a[i] = v >> (8 * i); }
static void wr32(u8 *a, u32 v) { for (int i = 0; i < 4; i++) a[i] = v >> (8 * i); }

// prepare puts the host into a state through a standard XRSTOR of RFBM 7:
// bv says which components are loaded (others initialized), mxcsr is in
// memory, x87 nonzero sets FCW 0x27f and loads one register, xmm and ymm
// put a value in XMM0 and the upper half of YMM0.
static void prepare(u64 bv, u32 mxcsr, int x87, int xmm, int ymm) {
	fill(setup, sizeof setup, 0);
	setup[0] = 0x7f; setup[1] = 0x03; // FCW
	if (x87) { setup[0] = 0x7f; setup[1] = 0x02; setup[4] = 0x80; setup[32 + 7] = 0x80; setup[32 + 8] = 0xff; setup[32 + 9] = 0x3f; }
	wr32(setup + 24, mxcsr);
	wr32(setup + 28, 0xffff);
	if (xmm) setup[160] = 0x11;
	if (ymm) setup[576] = 0x22;
	wr64(setup + 512, bv);
	xrstor(setup, 7);
}

static void show(const char *name, u8 *a) {
	puts_(name);
	puts_(" bv="); hex(rd64(a + 512), 16);
	puts_(" comp="); hex(rd64(a + 520), 16);
	puts_(" h16="); hex(rd64(a + 528), 16);
	puts_(" fcw="); hex(a[1] << 8 | a[0], 4);
	puts_(" ftw="); hex(a[4], 2);
	puts_(" mxcsr="); hex(rd64(a + 24) & 0xffffffff, 8);
	puts_(" mask="); hex(rd64(a + 24) >> 32, 8);
	puts_(" st0="); hex(rd64(a + 32), 16);
	puts_(" xmm0="); hex(a[160], 2);
	puts_(" b464="); hex(a[464], 2);
	puts_(" y576="); hex(a[576], 2);
	puts_(" y577="); hex(a[577], 2);
	puts_("\n");
}

static u32 getmxcsr(void) { u32 v; __asm__ volatile("stmxcsr %0" : "=m"(v)); return v; }
static u32 getfcw(void) { unsigned short v; __asm__ volatile("fnstcw %0" : "=m"(v)); return v; }
static u64 getx0(void) { u64 v; __asm__ volatile("movq %%xmm0, %0" : "=r"(v)); return v; }
static u64 gety0(void) {
	u64 v[4] __attribute__((aligned(32)));
	__asm__ volatile("vmovdqu %%ymm0, (%0)" ::"r"(v) : "memory");
	return v[2];
}

static void state(const char *name) {
	puts_(name);
	puts_(" mxcsr="); hex(getmxcsr(), 8);
	puts_(" fcw="); hex(getfcw(), 4);
	puts_(" xmm0="); hex(getx0(), 16);
	puts_(" ymm0h="); hex(gety0(), 16);
	puts_("\n");
}

// child runs f in a child process and reports how it ended.
static void child(const char *name, void (*f)(void)) {
	long pid = sys(57, 0, 0, 0, 0, 0, 0);
	if (pid == 0) {
		f();
		sys(60, 0, 0, 0, 0, 0, 0);
	}
	int status = 0;
	sys(61, pid, (long)&status, 0, 0, 0, 0);
	puts_(name);
	puts_(" status="); hex(status, 4);
	puts_("\n");
}

static void gp_std_comp(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); wr64(dump + 520, 1); xrstor(dump, 7); }
static void gp_std_16(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); dump[528] = 1; xrstor(dump, 7); }
static void gp_std_24(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); dump[536] = 1; xrstor(dump, 7); }
static void gp_std_63(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); dump[575] = 1; xrstor(dump, 7); }
static void gp_std_bv8(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); wr64(dump + 512, 8); xrstor(dump, 7); }
static void gp_std_mx(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x10000); xrstor(dump, 7); }
static void gp_std_mx_x87(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x10000); xrstor(dump, 1); }
static void gp_c_16(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); wr64(dump + 520, 1UL << 63 | 7); dump[528] = 1; xrstor(dump, 7); }
static void gp_c_63(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); wr64(dump + 520, 1UL << 63 | 7); dump[575] = 1; xrstor(dump, 7); }
static void gp_c_bv(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); wr64(dump + 520, 1UL << 63 | 3); wr64(dump + 512, 4); xrstor(dump, 7); }
static void gp_c_comp8(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); wr64(dump + 520, 1UL << 63 | 15); xrstor(dump, 7); }
static void gp_c_mx(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x10000); wr64(dump + 520, 1UL << 63 | 7); xrstor(dump, 7); }
static void gp_c_mx_bv(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x10000); wr64(dump + 520, 1UL << 63 | 7); wr64(dump + 512, 2); xrstor(dump, 7); }
static void gp_align(void) { xsave(0, area + 16, 7); }
static void gp_alignc(void) { xsave(2, area + 16, 7); }
static void gp_alignr(void) { fill(dump, 1024, 0); wr32(dump + 24, 0x1f80); xrstor(area + 32, 7); }

void _start_c(void) {
	static const char *names[] = {"xsave", "xsaveopt", "xsavec"};
	struct { u64 bv; u32 mx; int x87, xmm, ymm; const char *n; } st[] = {
		{0, 0x1f80, 0, 0, 0, "init"},
		{0, 0x1fa0, 0, 0, 0, "init+mxcsr"},
		{7, 0x1f80, 0, 0, 0, "loaded-zeros"},
		{7, 0x1f80, 1, 1, 1, "all"},
		{2, 0x1f80, 0, 1, 0, "xmm"},
		{4, 0x1f80, 0, 0, 1, "ymm"},
		{1, 0x1f80, 1, 0, 0, "x87"},
	};
	for (int s = 0; s < 7; s++) {
		for (int k = 0; k < 3; k++) {
			for (u64 rfbm = 1; rfbm <= 7; rfbm++) {
				prepare(st[s].bv, st[s].mx, st[s].x87, st[s].xmm, st[s].ymm);
				fill(area, 1024, 0xaa);
				fill(area + 512, 64, 0);
				wr64(area + 512, 0xf0 | 8); // bits outside RFBM: kept?
				xsave(k, area, rfbm);
				puts_(st[s].n); puts_(" "); puts_(names[k]); puts_(" rfbm="); hex(rfbm, 1); puts_(" ");
				show("", area);
			}
		}
	}
	flush();
	// XRSTOR of SSE in its initial state with an MXCSR in memory.
	for (int form = 0; form < 2; form++) {
		for (u64 rfbm = 1; rfbm <= 7; rfbm++) {
			for (u64 bv = 0; bv <= 7; bv++) {
				prepare(7, 0x1fc0, 1, 1, 1);
				fill(dump, 1024, 0);
				dump[0] = 0x7f; dump[1] = 0x00;
				wr32(dump + 24, 0x1fa0);
				dump[160] = 0x33;
				dump[576] = 0x44;
				wr64(dump + 512, bv);
				if (form) wr64(dump + 520, 1UL << 63 | 7);
				xrstor(dump, rfbm);
				puts_(form ? "compacted" : "standard"); puts_(" rfbm="); hex(rfbm, 1); puts_(" bv="); hex(bv, 1);
				state("");
			}
		}
	}
	// XSAVEC: where AVX goes without SSE in RFBM.
	prepare(7, 0x1f80, 1, 1, 1);
	fill(area, 1024, 0xaa); fill(area + 512, 64, 0);
	xsave(2, area, 5);
	show("xsavec rfbm=5 full", area);
	puts_("xsavec rfbm=5 a512+64="); hex(area[576], 2); hex(area[577], 2); puts_("\n");
	flush();
	child("gp std xcomp_bv", gp_std_comp);
	child("gp std byte16", gp_std_16);
	child("gp std byte24", gp_std_24);
	child("gp std byte63", gp_std_63);
	child("gp std bv bit3", gp_std_bv8);
	child("gp std mxcsr", gp_std_mx);
	child("gp std mxcsr rfbm1", gp_std_mx_x87);
	child("gp c byte16", gp_c_16);
	child("gp c byte63", gp_c_63);
	child("gp c bv not in comp", gp_c_bv);
	child("gp c comp bit3", gp_c_comp8);
	child("gp c mxcsr bv0", gp_c_mx);
	child("gp c mxcsr bv2", gp_c_mx_bv);
	child("gp xsave align16", gp_align);
	child("gp xsavec align16", gp_alignc);
	child("gp xrstor align32", gp_alignr);
	flush();
	sys(60, 0, 0, 0, 0, 0, 0);
}

__asm__(".globl _start\n_start:\n and $-16, %rsp\n call _start_c\n");
