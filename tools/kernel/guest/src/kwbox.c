/*
 * kwbox: the guest's small helper, /usr/bin/kwbox in the boot layer. It is
 * freestanding (system calls, no C library), so building it takes only
 * clang and ld.lld:
 *
 *   kwbox growfs DEV DIR  grow the ext4 file system on DEV, mounted at DIR,
 *                         to the size of DEV (EXT4_IOC_RESIZE_FS, online).
 *                         It prints a line when it grew the file system
 *                         and nothing when that already fills DEV. /init
 *                         runs it on /data, whose disk may have been made
 *                         larger since the last boot.
 *   kwbox tty ...         wait until a signal ends it. Roomette's console
 *                         takes no input and there is no vsock, so there is
 *                         no terminal to serve, but the init of an image
 *                         made for unkernel respawns `kwbox tty login` and
 *                         `kwbox tty serve` when they exit.
 */

typedef unsigned char u8;
typedef unsigned int u32;
typedef unsigned long u64;
typedef long i64;

enum {
	SYS_ioctl = 29,
	SYS_openat = 56,
	SYS_close = 57,
	SYS_pread64 = 67,
	SYS_write = 64,
	SYS_ppoll = 73,
	SYS_exit_group = 94,
};

#define AT_FDCWD (-100)
#define O_RDONLY 0
#define O_DIRECTORY 040000 /* AArch64's value */
#define O_CLOEXEC 02000000
#define BLKGETSIZE64 0x80081272u       /* _IOR(0x12, 114, u64) */
#define EXT4_IOC_RESIZE_FS 0x40086610u /* _IOW('f', 16, u64) */

static i64 sys(i64 n, i64 a, i64 b, i64 c, i64 d)
{
	register i64 x8 __asm__("x8") = n;
	register i64 x0 __asm__("x0") = a;
	register i64 x1 __asm__("x1") = b;
	register i64 x2 __asm__("x2") = c;
	register i64 x3 __asm__("x3") = d;
	__asm__ volatile("svc 0" : "+r"(x0) : "r"(x8), "r"(x1), "r"(x2), "r"(x3) : "memory");
	return x0;
}

static i64 pread4(i64 fd, void *buf, u64 n, u64 off)
{
	register i64 x8 __asm__("x8") = SYS_pread64;
	register i64 x0 __asm__("x0") = fd;
	register i64 x1 __asm__("x1") = (i64)buf;
	register i64 x2 __asm__("x2") = (i64)n;
	register i64 x3 __asm__("x3") = (i64)off;
	__asm__ volatile("svc 0" : "+r"(x0) : "r"(x8), "r"(x1), "r"(x2), "r"(x3) : "memory");
	return x0;
}

/* Output: a line built in a buffer, written at once. */
struct line {
	char b[256];
	u32 n;
};

static void put(struct line *l, const char *s)
{
	while (*s && l->n < sizeof(l->b) - 1)
		l->b[l->n++] = *s++;
}

static void putu(struct line *l, u64 v)
{
	char d[20];
	int i = 0;
	do
		d[i++] = (char)('0' + v % 10);
	while ((v /= 10) && i < 20);
	while (i && l->n < sizeof(l->b) - 1)
		l->b[l->n++] = d[--i];
}

static void emit(int fd, struct line *l)
{
	l->b[l->n++] = '\n';
	sys(SYS_write, fd, (i64)l->b, l->n, 0);
}

/* fail prints "growfs: WHAT: the error" on stderr and gives 1. */
static int fail(const char *what, i64 err)
{
	static const struct {
		int n;
		const char *s;
	} names[] = {
		{1, "operation not permitted"}, {2, "no such file or directory"}, {5, "I/O error"},
		{13, "permission denied"}, {16, "device or resource busy"}, {20, "not a directory"},
		{22, "invalid argument"}, {25, "inappropriate ioctl for device"}, {28, "no space left on device"},
		{30, "read-only file system"}, {95, "operation not supported"},
	};
	struct line l;
	l.n = 0;
	put(&l, "growfs: ");
	put(&l, what);
	put(&l, ": ");
	if (err > 0) {
		put(&l, "not an ext4 file system");
	} else {
		u32 i;
		for (i = 0; i < sizeof(names) / sizeof(names[0]) && names[i].n != -err; i++)
			;
		if (i < sizeof(names) / sizeof(names[0])) {
			put(&l, names[i].s);
		} else {
			put(&l, "error ");
			putu(&l, (u64)-err);
		}
	}
	emit(2, &l);
	return 1;
}

static u64 le32(const u8 *p)
{
	return p[0] | p[1] << 8 | p[2] << 16 | (u64)p[3] << 24;
}

/* The superblock, 1024 bytes into DEV, gives the block size and count;
 * BLKGETSIZE64 gives the size of DEV. */
static int growfs(const char *dev, const char *dir)
{
	u8 sb[1024];
	u64 bytes, blocks, size, want;
	i64 fd, r;

	fd = sys(SYS_openat, AT_FDCWD, (i64)dev, O_RDONLY | O_CLOEXEC, 0);
	if (fd < 0)
		return fail(dev, fd);
	r = sys(SYS_ioctl, fd, BLKGETSIZE64, (i64)&bytes, 0);
	if (r == 0)
		r = pread4(fd, sb, sizeof(sb), 1024);
	sys(SYS_close, fd, 0, 0, 0);
	if (r < 0)
		return fail(dev, r);
	if (r != sizeof(sb) || sb[56] != 0x53 || sb[57] != 0xef || le32(sb + 24) > 6)
		return fail(dev, 1);
	size = 1024ul << le32(sb + 24);
	blocks = le32(sb + 4);
	if (le32(sb + 96) & 0x80) /* INCOMPAT_64BIT: the count's upper half */
		blocks |= le32(sb + 0x150) << 32;
	want = bytes / size;
	if (want <= blocks)
		return 0;
	fd = sys(SYS_openat, AT_FDCWD, (i64)dir, O_RDONLY | O_DIRECTORY | O_CLOEXEC, 0);
	if (fd < 0)
		return fail(dir, fd);
	r = sys(SYS_ioctl, fd, EXT4_IOC_RESIZE_FS, (i64)&want, 0);
	sys(SYS_close, fd, 0, 0, 0);
	if (r < 0)
		return fail(dir, r);
	struct line l;
	l.n = 0;
	put(&l, "grew ");
	put(&l, dir);
	put(&l, " from ");
	putu(&l, blocks * size >> 20);
	put(&l, " MiB to ");
	putu(&l, want * size >> 20);
	put(&l, " MiB");
	emit(1, &l);
	return 0;
}

static int same(const char *a, const char *b)
{
	while (*a && *a == *b)
		a++, b++;
	return *a == *b;
}

static int kwbox(int argc, char **argv)
{
	if (argc == 4 && same(argv[1], "growfs"))
		return growfs(argv[2], argv[3]);
	if (argc >= 2 && same(argv[1], "tty"))
		for (;;)
			sys(SYS_ppoll, 0, 0, 0, 0);
	struct line l;
	l.n = 0;
	put(&l, "usage: kwbox growfs DEV DIR");
	emit(2, &l);
	return 2;
}

/* The entry point: argc and then argv at the stack pointer. */
__attribute__((used)) static void start(u64 *sp)
{
	sys(SYS_exit_group, kwbox((int)sp[0], (char **)(sp + 1)), 0, 0, 0);
	__builtin_unreachable();
}

__asm__(".text\n"
	".global _start\n"
	"_start:\n"
	"	mov x0, sp\n"
	"	b start\n");
