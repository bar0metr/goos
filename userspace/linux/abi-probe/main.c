/*
 * Linux ABI conformance probe. One static musl program that checks what a
 * GoOS Linux process gets, result by result, and prints a line for each
 * group. The same binary runs on a Linux kernel, where it must print the
 * same lines: that run is the reference the GoOS results are held to.
 *
 * With two ordinary arguments it checks, in order: arguments and
 * environment, TLS, the heaps, the VFS session, path resolution, and then in
 * a scratch directory under /tmp file I/O, file status in both forms,
 * positioned I/O, stdio, directory listing, vectors, descriptors, and
 * naming. Last come the devices, identity, the system name, the clocks, a
 * limit, a sleep, the signal state, and random bytes.
 *
 * GoOS starts it as /system/linux/abi-probe with /system/linux as the
 * working directory. GOOS_LINUX_LONG, when set, names an existing file whose
 * path is too long for one request message. A few results differ on GoOS by
 * design; the program tells GoOS from Linux by the version field of uname.
 *
 * A Linux run under user-mode emulation answers a few hostile calls in its
 * own way, so the program accepts those answers there. ABI_PROBE_STRICT in
 * the environment says the kernel underneath is a real one and must give
 * the exact Linux result, which GoOS is always held to.
 *
 * A first argument selects another mode:
 *
 *   hostile          bad pointers, lengths, and descriptors for every call
 *   exhaust          descriptor table and page quota run out and recover
 *   isolation        the native GoOS call gate refuses a Linux process
 *   port-io          an I/O port access ends the process
 *   pair NAME [drain] two instances keep separate state in one pipeline
 *   block            wait on standard input until it ends
 *   sleep            sleep for a minute
 *   bench            time four calls and print nanoseconds per call
 *   session-loss     report whether the VFS session survives a VFS restart
 *   session-timeout  open a name the validation VFS answers late
 *   stack-overflow   recurse until the stack guard ends the process
 *   random           say whether the kernel has a random source
 *   exec              replace this image and verify the retained state
 *   fork              create a child and check what it shares and copies
 *   vfork             suspend in vfork until the child exits; clone a child
 *   orphan            a grandchild whose parent exits is reparented to PID 1
 *   wait              reap children by PID and by any, with and without WNOHANG
 *   pipe              pipe and pipe2: direction, EOF, EPIPE, lifetime, PIPE_BUF
 *   signal            SIGPIPE and SIGCHLD delivery, handlers, masks, rt_sigreturn
 *   kill              kill, tkill, tgkill, and SA_NOCLDWAIT on the process tree
 *   eintr             signals interrupt read, wait4, nanosleep, and poll; SA_RESTART
 *   poll              poll readiness, HUP, ERR, NVAL, timeouts, and wake-ups
 *   ppoll             ppoll and rt_sigsuspend with a temporary signal mask
 *   select            select and pselect6 over pipes: sets, timeouts, the time
 *                     left, EBADF, EINVAL, EFAULT, and a temporary signal mask
 *   family            leave a child asleep and wait on standard input
 *   path              print the PATH the program started with
 *   run PATH ARGS...  replace this image with PATH and ARGS
 *   hardening         failed exec, fork memory, descriptors, pipes, signal frames
 *   limits            fork until the family budget refuses, with zombies too
 *   fork-fault        a validation kernel fails a fork mid-copy; another succeeds
 *   fpstate           x87 and SSE state survives calls, sleeps, fork, and handlers
 *   open-vfs-loss     VFS dies after accepting open, before replying
 *   exec-vfs-loss     the validation VFS dies while execve prepares its image
 *   libc              what glibc asks at startup: RELRO mprotect, robust list,
 *                     umask, readlink, futex, gettimeofday, time, sysinfo
 *   threads           pthreads: a mutex and a condition shared by three threads,
 *                     join values, TIDs, TLS, and exit_group from a thread
 *   smp               workers on every online processor at once, a contended
 *                     mutex, remaps and faults beside readers, fork and exec
 *                     beside running threads
 *   kernel            threads and processes making calls that share no lock,
 *                     so several processors run kernel code at once
 *   domains [tag]     files, a pipe, and fork in four threads, the lock
 *                     profile's workload; copies run with different tags
 *   xattr DIR        extended attributes on a writable ext4 directory
 *   xattr-ref DIR    print observed errno for xattr reference cases
 *
 * exhaust, isolation, and port-io make sense on GoOS only.
 */
#define _GNU_SOURCE
#include <dirent.h>
#include <elf.h>
#include <errno.h>
#include <fcntl.h>
#include <poll.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sched.h>
#include <signal.h>
#include <sys/auxv.h>
#include <sys/ioctl.h>
#include <sys/mman.h>
#include <sys/random.h>
#include <sys/resource.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/sysinfo.h>
#include <sys/time.h>
#include <sys/sysmacros.h>
#include <sys/uio.h>
#include <sys/utsname.h>
#include <sys/wait.h>
#include <time.h>
#include <ucontext.h>
#include <unistd.h>

#define IMAGE "/system/linux/abi-probe"

/* GoOS names itself in the version field of uname. A few results differ
 * there by design, and the checks that expect them ask this first. */
static int on_goos(void)
{
	struct utsname name;

	return uname(&name) == 0 && !strncmp(name.version, "GoOS ", 5);
}

/* A kernel whose answers must be the exact Linux ones: GoOS, or a Linux
 * kernel the caller vouched for. */
static int strict_kernel(void)
{
	return on_goos() || getenv("ABI_PROBE_STRICT") != NULL;
}

/* The scratch directory of this instance; enter_scratch names it. */
static char scratch[48];

static _Thread_local int tls_data = 40;
static _Thread_local int tls_zero;

static int heap_ok(void)
{
	size_t large_size = 1 << 20;
	char *small = malloc(64);
	char *large = malloc(large_size);
	int ok = small && large;

	if (ok) {
		memset(small, 0x5a, 64);
		memset(large, 0xa5, large_size);
		ok = small[63] == 0x5a && (unsigned char)large[large_size - 1] == 0xa5;
	}
	free(large);
	free(small);
	return ok;
}

static int session_ok(const char *self)
{
	for (int round = 0; round < 2; round++) {
		int fd = openat(AT_FDCWD, self, O_RDONLY | O_CLOEXEC);

		/* Descriptors 0 to 2 are the standard streams; 3 is free again
		 * after each close. */
		if (fd != 3 || close(fd) != 0)
			return 0;
		errno = 0;
		if (close(fd) != -1 || errno != EBADF)
			return 0;
	}
	errno = 0;
	return openat(AT_FDCWD, "/system/linux/absent", O_RDONLY) == -1 && errno == ENOENT;
}

static int opens(int dirfd, const char *path)
{
	int fd = openat(dirfd, path, O_RDONLY);

	return fd == 3 && close(fd) == 0;
}

static int refuses(int dirfd, const char *path, int reason)
{
	errno = 0;
	return openat(dirfd, path, O_RDONLY) == -1 && errno == reason;
}

static int paths_ok(void)
{
	static char name[1200];
	const char *existing = getenv("GOOS_LINUX_LONG");
	/* musl's open() is the legacy open call on x86_64, not openat. */
	int fd = open("abi-probe", O_RDONLY);

	if (fd != 3 || close(fd) != 0)
		return 0;
	if (!opens(AT_FDCWD, "./abi-probe") ||
	    !opens(AT_FDCWD, "..//linux/./abi-probe") ||
	    !opens(AT_FDCWD, "../../../system/linux/abi-probe") ||
	    !opens(1, IMAGE))
		return 0;
	if (!refuses(AT_FDCWD, "", ENOENT) ||
	    !refuses(1, "abi-probe", ENOTDIR) ||
	    !refuses(42, "abi-probe", EBADF))
		return 0;
	if (existing && !opens(AT_FDCWD, existing))
		return 0;
	/* A 250-byte name is legal on Linux and on GoOS, and with its
	 * directory it is too long for one request message. 1100 bytes are
	 * over both name limits. */
	memset(name, 'n', sizeof name - 1);
	name[250] = 0;
	if (!refuses(AT_FDCWD, name, ENOENT))
		return 0;
	name[250] = 'n';
	name[1100] = 0;
	return refuses(AT_FDCWD, name, ENAMETOOLONG);
}

/* The bundled musl has no stat directory, which is where mkdir lives. */
static int make_directory(int dirfd, const char *path)
{
	return syscall(SYS_mkdirat, dirfd, path, 0755);
}

static int fails(long result, int reason)
{
	int failed = result == -1 && errno == reason;

	errno = 0;
	return failed;
}

static int position_ok(int fd, off_t offset, int whence, off_t want)
{
	return lseek(fd, offset, whence) == want;
}

static int data_ok(void)
{
	static char pattern[8192];
	char back[300];
	struct iovec pieces[2] = {{"ab", 2}, {"cde", 3}};
	int fd = open("data", O_RDWR | O_CREAT | O_EXCL, 0644);

	if (fd != 3 || !fails(open("data", O_WRONLY | O_CREAT | O_EXCL, 0644), EEXIST))
		return 0;
	for (size_t index = 0; index < sizeof pattern; index++)
		pattern[index] = (char)(index * 7 + 3);
	if (write(fd, pattern, sizeof pattern) != sizeof pattern ||
	    !position_ok(fd, 0, SEEK_CUR, 8192) ||
	    !position_ok(fd, -4096, SEEK_END, 4096) ||
	    !position_ok(fd, 100, SEEK_SET, 100) ||
	    !fails(lseek(fd, -1, SEEK_SET), EINVAL) ||
	    !fails(lseek(1, 0, SEEK_CUR), ESPIPE))
		return 0;
	if (read(fd, back, sizeof back) != sizeof back ||
	    memcmp(back, pattern + 100, sizeof back) ||
	    !position_ok(fd, 0, SEEK_CUR, 400) ||
	    !position_ok(fd, 8000, SEEK_SET, 8000) ||
	    read(fd, back, sizeof back) != 192 ||
	    memcmp(back, pattern + 8000, 192) ||
	    read(fd, back, sizeof back) != 0 || close(fd) != 0)
		return 0;

	fd = open("data", O_WRONLY | O_APPEND);
	if (fd != 3 || !fails(read(fd, back, 1), EBADF) ||
	    write(fd, "tail", 4) != 4 || !position_ok(fd, 0, SEEK_CUR, 8196) ||
	    close(fd) != 0)
		return 0;
	fd = open("data", O_RDONLY);
	if (fd != 3 || !position_ok(fd, -4, SEEK_END, 8192) ||
	    read(fd, back, sizeof back) != 4 || memcmp(back, "tail", 4) ||
	    !fails(write(fd, "x", 1), EBADF) || close(fd) != 0)
		return 0;

	fd = open("data", O_WRONLY | O_TRUNC);
	if (fd != 3 || !position_ok(fd, 0, SEEK_END, 0) ||
	    writev(fd, pieces, 2) != 5 || close(fd) != 0)
		return 0;
	fd = open("data", O_RDONLY);
	return fd == 3 && read(fd, back, sizeof back) == 5 &&
	       !memcmp(back, "abcde", 5) && close(fd) == 0;
}

/* The bundled musl has no stat wrappers either; the calls below are the ones
 * its stat(), lstat(), fstat(), and fstatat() make on x86_64. */
static int status_ok(const char *self, int read_only_image)
{
	struct stat by_path, by_fd, other, directory, image;
	int dirfd, fd = open("data", O_RDONLY);

	if (fd != 3 || syscall(SYS_stat, "data", &by_path) != 0 ||
	    syscall(SYS_fstat, fd, &by_fd) != 0 || close(fd) != 0)
		return 0;
	/* One file has one identity, by name and by descriptor. */
	if (!S_ISREG(by_path.st_mode) || (by_path.st_mode & 0777) != 0644 ||
	    by_path.st_size != 5 || by_fd.st_size != 5 ||
	    by_path.st_nlink != 1 || by_path.st_blksize <= 0 ||
	    by_path.st_ino == 0 || by_path.st_ino != by_fd.st_ino ||
	    by_path.st_dev != by_fd.st_dev)
		return 0;
	if (syscall(SYS_lstat, "data", &other) != 0 ||
	    other.st_ino != by_path.st_ino ||
	    syscall(SYS_newfstatat, AT_FDCWD, "./data", &other, AT_SYMLINK_NOFOLLOW) != 0 ||
	    other.st_ino != by_path.st_ino || other.st_size != 5)
		return 0;
	/* The directory is another node of the same filesystem. */
	dirfd = open(".", O_RDONLY | O_DIRECTORY);
	if (dirfd != 3 || syscall(SYS_stat, ".", &directory) != 0 ||
	    !S_ISDIR(directory.st_mode) || directory.st_nlink < 1 ||
	    directory.st_dev != by_path.st_dev ||
	    directory.st_ino == by_path.st_ino ||
	    syscall(SYS_newfstatat, dirfd, "", &other, AT_EMPTY_PATH) != 0 ||
	    !S_ISDIR(other.st_mode) || other.st_ino != directory.st_ino ||
	    syscall(SYS_fstat, dirfd, &other) != 0 ||
	    other.st_ino != directory.st_ino ||
	    syscall(SYS_newfstatat, dirfd, "data", &other, 0) != 0 ||
	    other.st_ino != by_path.st_ino || close(dirfd) != 0)
		return 0;
	/* The program image is a different file. Standard output is a pipe
	 * here and may be a terminal elsewhere. */
	if (syscall(SYS_stat, self, &image) != 0 || !S_ISREG(image.st_mode) ||
	    image.st_size <= 0 ||
	    (image.st_dev == by_path.st_dev && image.st_ino == by_path.st_ino) ||
	    (read_only_image && (image.st_mode & 0222)) ||
	    syscall(SYS_fstat, 1, &other) != 0 ||
	    (!S_ISFIFO(other.st_mode) && !S_ISCHR(other.st_mode)))
		return 0;
	/* access answers from the same mode. */
	if (access("data", F_OK) != 0 || access("data", R_OK | W_OK) != 0 ||
	    access(".", R_OK | X_OK) != 0 || !fails(access("missing", F_OK), ENOENT) ||
	    !fails(access("data/", F_OK), ENOTDIR) ||
	    (read_only_image && !fails(access(self, W_OK), EACCES)))
		return 0;
	errno = 0;
	return fails(syscall(SYS_stat, "missing", &other), ENOENT) &&
	       fails(syscall(SYS_stat, "data/", &other), ENOTDIR) &&
	       fails(syscall(SYS_fstat, 42, &other), EBADF) &&
	       fails(syscall(SYS_fstat, AT_FDCWD, &other), EBADF) &&
	       fails(syscall(SYS_newfstatat, AT_FDCWD, "data", &other, 0x10000000), EINVAL) &&
	       fails(syscall(SYS_stat, "data", (void *)8), EFAULT);
}

/* struct statx as the kernel defines it. The bundled musl predates it. */
struct extended_time {
	long long seconds;
	unsigned int nanoseconds;
	int unused;
};

struct extended_status {
	unsigned int mask, block_size;
	unsigned long long attributes;
	unsigned int links, uid, gid;
	unsigned short mode, padding;
	unsigned long long inode, size, blocks, attributes_mask;
	struct extended_time accessed, born, changed, modified;
	unsigned int rdev_major, rdev_minor, dev_major, dev_minor;
	unsigned long long spare[14];
};

#define EXTENDED_BASIC 0x7ffU
#define EXTENDED_BORN 0x800U

static long extended(int dirfd, const char *path, int flags, unsigned int mask, void *status)
{
	return syscall(SYS_statx, dirfd, path, flags, mask, status);
}

/* statx reports what stat reports, in its own layout. */
static int extended_status_ok(int strict)
{
	struct extended_status by_path, by_fd;
	struct stat plain;
	int fd = open("data", O_RDONLY);

	if (sizeof by_path != 256 || fd != 3 || syscall(SYS_stat, "data", &plain) != 0)
		return 0;
	memset(&by_path, 0xff, sizeof by_path);
	if (extended(AT_FDCWD, "data", 0, EXTENDED_BASIC, &by_path) != 0 ||
	    (by_path.mask & EXTENDED_BASIC) != EXTENDED_BASIC ||
	    by_path.size != 5 || by_path.mode != (S_IFREG | 0644) ||
	    by_path.links != 1 || by_path.block_size == 0 ||
	    by_path.inode != plain.st_ino || by_path.uid != plain.st_uid ||
	    by_path.gid != plain.st_gid || by_path.blocks != (unsigned long long)plain.st_blocks ||
	    makedev(by_path.dev_major, by_path.dev_minor) != plain.st_dev ||
	    by_path.rdev_major != 0 || by_path.rdev_minor != 0 ||
	    by_path.modified.seconds != plain.st_mtim.tv_sec ||
	    by_path.modified.nanoseconds != (unsigned int)plain.st_mtim.tv_nsec ||
	    ((by_path.mask & EXTENDED_BORN) && by_path.born.seconds <= 0))
		return 0;
	/* An empty path with AT_EMPTY_PATH names the descriptor; so does a
	 * null one on Linux 6.11 and later. The sync flags change nothing. */
	if (extended(fd, "", AT_EMPTY_PATH, EXTENDED_BASIC | EXTENDED_BORN, &by_fd) != 0 ||
	    by_fd.inode != by_path.inode || by_fd.size != 5 ||
	    (strict && (extended(fd, NULL, AT_EMPTY_PATH, 0, &by_fd) != 0 ||
			by_fd.inode != by_path.inode)) ||
	    extended(AT_FDCWD, "data", 0x2000, 0, &by_fd) != 0 ||
	    extended(AT_FDCWD, ".", 0x4000 | AT_SYMLINK_NOFOLLOW, EXTENDED_BASIC, &by_fd) != 0 ||
	    !S_ISDIR(by_fd.mode) || by_fd.inode == by_path.inode ||
	    makedev(by_fd.dev_major, by_fd.dev_minor) != plain.st_dev ||
	    close(fd) != 0)
		return 0;
	errno = 0;
	return fails(extended(AT_FDCWD, "missing", 0, EXTENDED_BASIC, &by_fd), ENOENT) &&
	       fails(extended(AT_FDCWD, "data/", 0, EXTENDED_BASIC, &by_fd), ENOTDIR) &&
	       fails(extended(AT_FDCWD, "data", 0x6000, EXTENDED_BASIC, &by_fd), EINVAL) &&
	       fails(extended(AT_FDCWD, "data", 0, 0x80000000U, &by_fd), EINVAL) &&
	       fails(extended(AT_FDCWD, "data", 0x10000000, EXTENDED_BASIC, &by_fd), EINVAL) &&
	       fails(extended(42, "data", 0, EXTENDED_BASIC, &by_fd), EBADF) &&
	       fails(extended(AT_FDCWD, "data", 0, EXTENDED_BASIC, (void *)8), EFAULT);
}

/* pread and pwrite move bytes at an offset and leave the file position
 * where it was. */
static int positions_ok(void)
{
	char back[16];
	int dirfd, fd = open("placed", O_RDWR | O_CREAT | O_TRUNC, 0644);

	if (fd != 3 || write(fd, "0123456789", 10) != 10 ||
	    pread(fd, back, 4, 3) != 4 || memcmp(back, "3456", 4) ||
	    !position_ok(fd, 0, SEEK_CUR, 10) ||
	    pwrite(fd, "XY", 2, 1) != 2 || !position_ok(fd, 0, SEEK_CUR, 10) ||
	    pread(fd, back, sizeof back, 0) != 10 || memcmp(back, "0XY3456789", 10) ||
	    pread(fd, back, sizeof back, 10) != 0 || pread(fd, back, sizeof back, 1000) != 0 ||
	    pread(fd, back, 0, 0) != 0 || pwrite(fd, back, 0, 0) != 0)
		return 0;
	/* A write at the end extends the file, and the position still holds:
	 * the next plain write lands at 10, over what pwrite put there. */
	if (pwrite(fd, "ab", 2, 10) != 2 || !position_ok(fd, 0, SEEK_CUR, 10) ||
	    write(fd, "c", 1) != 1 || !position_ok(fd, 0, SEEK_CUR, 11) ||
	    pread(fd, back, sizeof back, 8) != 4 || memcmp(back, "89cb", 4) ||
	    close(fd) != 0)
		return 0;
	/* Access modes hold for the positioned calls too. */
	fd = open("placed", O_RDONLY);
	if (fd != 3 || !fails(pwrite(fd, "x", 1, 0), EBADF) || pread(fd, back, 1, 11) != 1 ||
	    back[0] != 'b' || close(fd) != 0)
		return 0;
	fd = open("placed", O_WRONLY);
	if (fd != 3 || !fails(pread(fd, back, 1, 0), EBADF) || close(fd) != 0)
		return 0;
	/* O_APPEND wins over the offset, as Linux documents. */
	fd = open("placed", O_RDWR | O_APPEND);
	if (fd != 3 || pwrite(fd, "z", 1, 0) != 1 || !position_ok(fd, 0, SEEK_CUR, 0) ||
	    pread(fd, back, sizeof back, 0) != 13 || memcmp(back, "0XY345678", 9) ||
	    back[12] != 'z' || close(fd) != 0)
		return 0;
	dirfd = open(".", O_RDONLY | O_DIRECTORY);
	errno = 0;
	return dirfd == 3 && fails(pread(dirfd, back, 1, 0), EISDIR) &&
	       fails(pwrite(dirfd, back, 1, 0), EBADF) && close(dirfd) == 0 &&
	       fails(pread(1, back, 1, 0), ESPIPE) && fails(pwrite(1, back, 1, 0), ESPIPE) &&
	       fails(pread(42, back, 1, 0), EBADF) && fails(pwrite(42, back, 1, 0), EBADF) &&
	       /* Linux refuses a negative offset before it looks at the
		* descriptor. */
	       fails(syscall(SYS_pread64, 42, back, 1, -1L), EINVAL) &&
	       fails(syscall(SYS_pwrite64, 1, back, 1, -1L), EINVAL) &&
	       unlink("placed") == 0;
}

/* musl stdio writes with writev. It fills its buffer with read, and reads a
 * larger request with readv: the caller's memory first, its buffer second. */
static int stdio_ok(void)
{
	static const char text[] = "first\nsecond 2\n";
	char line[32];
	FILE *file = fopen("lines", "w");

	if (!file || fprintf(file, "first\nsecond %d\n", 2) < 0 || fclose(file) != 0)
		return 0;
	file = fopen("lines", "r");
	if (!file || !fgets(line, sizeof line, file) || strcmp(line, "first\n") ||
	    !fgets(line, sizeof line, file) || strcmp(line, "second 2\n") ||
	    fgets(line, sizeof line, file) || !feof(file))
		return 0;
	rewind(file);
	if (fread(line, 1, sizeof line, file) != sizeof text - 1 ||
	    memcmp(line, text, sizeof text - 1) || fclose(file) != 0)
		return 0;
	/* Standard input is at its end in every run of this mode. */
	return fread(line, 1, sizeof line, stdin) == 0 && feof(stdin) &&
	       unlink("lines") == 0;
}

/* The record getdents64 fills. The bundled musl has no readdir. */
struct listed {
	unsigned long long inode;
	long long next;
	unsigned short length;
	unsigned char type;
	char name[];
};

static int touch(const char *path)
{
	int fd = open(path, O_WRONLY | O_CREAT, 0644);

	return fd == 3 && close(fd) == 0;
}

static int listing_ok(void)
{
	static char long_name[201], buffer[512];
	struct stat first;
	int fd, dirfd, ok = 1;
	long got;

	/* 200 bytes fit a Linux name and no VFS reply message. */
	memset(long_name, 'L', sizeof long_name - 1);
	if (make_directory(AT_FDCWD, "list") != 0 || chdir("list") != 0 ||
	    !touch("a") || !touch("b") || !touch(long_name) ||
	    make_directory(AT_FDCWD, "d") != 0 ||
	    syscall(SYS_stat, "a", &first) != 0)
		return 0;
	dirfd = open(".", O_RDONLY | O_DIRECTORY);
	if (dirfd != 3)
		return 0;
	/* A 256-byte buffer holds the long name and little else, so one
	 * listing takes several calls. The second pass follows a rewind. */
	for (int pass = 0; pass < 2 && ok; pass++) {
		int count = 0, found = 0;

		while ((got = syscall(SYS_getdents64, dirfd, buffer, 256)) > 0) {
			for (long at = 0; at < got;) {
				struct listed *entry = (void *)(buffer + at);

				if (entry->length < 24 || entry->length % 8 ||
				    at + entry->length > got || entry->inode == 0)
					return 0;
				at += entry->length;
				if (!strcmp(entry->name, ".") || !strcmp(entry->name, ".."))
					continue;
				count++;
				if (!strcmp(entry->name, "a"))
					found |= entry->type == DT_REG && entry->inode == first.st_ino;
				else if (!strcmp(entry->name, "b"))
					found |= (entry->type == DT_REG) << 1;
				else if (!strcmp(entry->name, "d"))
					found |= (entry->type == DT_DIR) << 2;
				else if (!strcmp(entry->name, long_name))
					found |= (entry->type == DT_REG) << 3;
			}
		}
		ok = got == 0 && count == 4 && found == 15 &&
		     lseek(dirfd, 0, SEEK_SET) == 0;
	}
	errno = 0;
	fd = open("a", O_RDONLY);
	ok = ok && fd == 4 &&
	     fails(syscall(SYS_getdents64, dirfd, buffer, 16), EINVAL) &&
	     fails(syscall(SYS_getdents64, dirfd, (void *)8, 256), EFAULT) &&
	     fails(syscall(SYS_getdents64, fd, buffer, 256), ENOTDIR) &&
	     fails(syscall(SYS_getdents64, 42, buffer, 256), EBADF) &&
	     close(fd) == 0 && close(dirfd) == 0;
	return unlink("a") == 0 && unlink("b") == 0 && unlink(long_name) == 0 &&
	       rmdir("d") == 0 && chdir("..") == 0 && rmdir("list") == 0 && ok;
}

static int vectors_ok(int goos)
{
	static struct iovec many[17];
	char first[4], second[8];
	struct iovec out[3] = {{"vec", 3}, {"", 0}, {"tors!", 5}};
	struct iovec in[2] = {{first, sizeof first}, {second, sizeof second}};
	int fd = open("vector", O_RDWR | O_CREAT | O_TRUNC, 0644);

	if (fd != 3 || writev(fd, out, 3) != 8 || lseek(fd, 0, SEEK_SET) != 0 ||
	    readv(fd, in, 2) != 8 || memcmp(first, "vect", 4) ||
	    memcmp(second, "ors!", 4) || readv(fd, in, 2) != 0)
		return 0;
	errno = 0;
	if (!fails(readv(fd, in, -1), EINVAL) ||
	    !fails(writev(fd, (void *)8, 1), EFAULT) ||
	    !fails(readv(42, in, 2), EBADF))
		return 0;
	/* Linux takes 1024 elements; GoOS bounds a vector at 16. */
	if (goos && !fails(writev(fd, many, 17), EINVAL))
		return 0;
	return close(fd) == 0 && unlink("vector") == 0;
}

static int system_ok(void)
{
	struct timespec wall, before, after, nap = {0, 20000000}, bad = {0, 1000000000};
	struct utsname name;
	struct rlimit files;
	long long elapsed;
	pid_t pid = getpid();

	if (pid <= 0 || syscall(SYS_gettid) != pid || getppid() <= 0 ||
	    getuid() != geteuid() || getgid() != getegid() ||
	    setuid(getuid()) != 0 || setgid(getgid()) != 0 ||
	    getgroups(0, NULL) < 0)
		return 0;
	if (uname(&name) != 0 || strcmp(name.sysname, "Linux") ||
	    strcmp(name.machine, "x86_64") || !name.release[0] || !name.nodename[0])
		return 0;
	/* The sleep may run long; it must not end early. */
	if (clock_gettime(CLOCK_REALTIME, &wall) != 0 || wall.tv_sec < 1000000000 ||
	    time(NULL) < wall.tv_sec ||
	    clock_gettime(CLOCK_MONOTONIC, &before) != 0 ||
	    nanosleep(&nap, NULL) != 0 ||
	    clock_gettime(CLOCK_MONOTONIC, &after) != 0)
		return 0;
	elapsed = (after.tv_sec - before.tv_sec) * 1000000000LL + after.tv_nsec - before.tv_nsec;
	if (elapsed < nap.tv_nsec || elapsed > 5000000000LL)
		return 0;
	errno = 0;
	return fails(clock_gettime(99, &wall), EINVAL) &&
	       fails(nanosleep(&bad, NULL), EINVAL) &&
	       getrlimit(RLIMIT_NOFILE, &files) == 0 && files.rlim_cur > 0 &&
	       files.rlim_cur <= files.rlim_max;
}

static int names_ok(int read_only_image)
{
	char back[1];
	int fd, dirfd = open(".", O_RDONLY | O_DIRECTORY);

	if (dirfd != 3 || !fails(open("data", O_RDONLY | O_DIRECTORY), ENOTDIR) ||
	    !fails(open(".", O_WRONLY), EISDIR) ||
	    !fails(read(dirfd, back, 1), EISDIR))
		return 0;
	fd = openat(dirfd, "data", O_RDONLY);
	if (fd != 4 || close(fd) != 0)
		return 0;
	if (rename("data", "moved") != 0 || !fails(open("data", O_RDONLY), ENOENT) ||
	    make_directory(dirfd, "sub") != 0 || rename("sub", "sub2") != 0 ||
	    !fails(unlink("sub2"), EISDIR) || !fails(rmdir("moved"), ENOTDIR) ||
	    unlinkat(dirfd, "sub2", AT_REMOVEDIR) != 0 ||
	    !fails(rmdir(scratch), ENOTEMPTY) ||
	    unlink("moved") != 0 || close(dirfd) != 0)
		return 0;
	return !read_only_image || fails(make_directory(AT_FDCWD, IMAGE "-dir"), EROFS);
}

/* /dev/null and /dev/zero are character devices the kernel serves; /dev/tty
 * has a status, and opens only for a process with a controlling terminal,
 * which on GoOS is one whose standard input is its terminal. */
static int devices_ok(int goos, int strict)
{
	struct extended_status wide;
	struct stat status;
	char zeros[64], first[3], second[5];
	struct iovec in[2] = {{first, sizeof first}, {second, sizeof second}};
	struct iovec out[2] = {{"dis", 3}, {"carded", 6}};
	struct winsize window;
	int tty, fd = open("/dev/null", O_RDWR);

	if (fd != 3 || write(fd, "gone", 4) != 4 || read(fd, zeros, sizeof zeros) != 0 ||
	    writev(fd, out, 2) != 9 || readv(fd, in, 2) != 0 ||
	    pwrite(fd, "gone", 4, 100) != 4 || pread(fd, zeros, sizeof zeros, 100) != 0 ||
	    lseek(fd, 5, SEEK_SET) != 0 || lseek(fd, 0, SEEK_END) != 0 ||
	    /* The device never looks at the memory it is handed. An
	     * emulator that checks the buffer itself refuses it. */
	    (strict && (write(fd, NULL, 16) != 16 || read(fd, NULL, 16) != 0)) ||
	    syscall(SYS_fstat, fd, &status) != 0 || !S_ISCHR(status.st_mode) ||
	    status.st_rdev != makedev(1, 3) || status.st_size != 0 ||
	    !fails(ioctl(fd, TIOCGWINSZ, &window), ENOTTY) || isatty(fd) ||
	    (fcntl(fd, F_GETFL) & O_ACCMODE) != O_RDWR || dup2(fd, 9) != 9 ||
	    write(9, "x", 1) != 1 || close(9) != 0 || close(fd) != 0)
		return 0;
	errno = 0;
	if (syscall(SYS_stat, "/dev/null", &status) != 0 || !S_ISCHR(status.st_mode) ||
	    status.st_rdev != makedev(1, 3) ||
	    extended(AT_FDCWD, "/dev/null", 0, EXTENDED_BASIC, &wide) != 0 ||
	    !S_ISCHR(wide.mode) || wide.rdev_major != 1 || wide.rdev_minor != 3 ||
	    access("/dev/null", R_OK | W_OK) != 0 || !fails(access("/dev/null", X_OK), EACCES))
		return 0;

	memset(zeros, 0xff, sizeof zeros);
	memset(first, 0xff, sizeof first);
	memset(second, 0xff, sizeof second);
	fd = open("/dev/zero", O_RDONLY);
	if (fd != 3 || read(fd, zeros, sizeof zeros) != sizeof zeros ||
	    readv(fd, in, 2) != 8 || pread(fd, zeros, 8, 1 << 20) != 8 ||
	    !fails(write(fd, "x", 1), EBADF) ||
	    syscall(SYS_fstat, fd, &status) != 0 || !S_ISCHR(status.st_mode) ||
	    status.st_rdev != makedev(1, 5) || close(fd) != 0)
		return 0;
	for (size_t index = 0; index < sizeof zeros; index++)
		if (zeros[index])
			return 0;
	if (first[0] || first[2] || second[0] || second[4])
		return 0;
	fd = open("/dev/zero", O_WRONLY);
	if (fd != 3 || write(fd, "gone", 4) != 4 || !fails(read(fd, zeros, 1), EBADF) ||
	    close(fd) != 0)
		return 0;

	/* A run with a controlling terminal may open it. On GoOS a process
	 * has one exactly when its standard input is that terminal. */
	errno = 0;
	tty = open("/dev/tty", O_RDWR | O_NOCTTY);
	if (tty >= 0 ? (goos && !isatty(0)) || !isatty(tty) || close(tty) != 0 : errno != ENXIO || (goos && isatty(0)))
		return 0;
	errno = 0;
	return syscall(SYS_stat, "/dev/tty", &status) == 0 && S_ISCHR(status.st_mode) &&
	       status.st_rdev == makedev(5, 0) &&
	       fails(open("/dev/null/below", O_RDONLY), ENOTDIR) &&
	       fails(open("/dev/null", O_RDONLY | O_DIRECTORY), ENOTDIR) &&
	       fails(open("/dev/zero", O_WRONLY | O_CREAT | O_EXCL, 0644), EEXIST) &&
	       fails(chdir("/dev/null"), ENOTDIR) &&
	       fails(make_directory(AT_FDCWD, "/dev/null"), EEXIST) &&
	       /* Removing the names is tried on GoOS only: a Linux run as root
		* would succeed and take the device away. */
	       (!goos || (fails(unlink("/dev/null"), EACCES) &&
			  fails(rmdir("/dev/zero"), ENOTDIR) &&
			  fails(rename("/dev/null", "/tmp/null"), EACCES) &&
			  open("/dev/null", O_WRONLY) == 3 && close(3) == 0));
}

/* struct sigaction as the kernel takes it, which is not the C library's. */
struct kernel_action {
	void (*handler)(int);
	unsigned long flags;
	void (*restorer)(void);
	unsigned long mask;
};

#define SET_SIZE 8
#define ACTION_RESTORER 0x04000000UL
#define ACTION_RESTART 0x10000000UL
#define BIT(signal) (1UL << ((signal) - 1))

static void never_called(int signal)
{
	(void)signal;
}

static void never_returned(void)
{
}

/* The kernel records dispositions and the blocked mask and reports them
 * back. No check here raises a signal; the signal mode delivers them. An
 * emulator that keeps the signal table itself leaves SIGKILL and SIGSTOP in
 * a handler's mask, so only a strict run requires them gone. */
static int signals_ok(int strict)
{
	struct kernel_action fresh = {never_called, ACTION_RESTORER | ACTION_RESTART, never_returned,
				      BIT(12) | BIT(9) | BIT(19)};
	struct kernel_action old, back;
	unsigned long set, before;

	memset(&old, 0xff, sizeof old);
	if (syscall(SYS_rt_sigaction, 10, &fresh, &old, SET_SIZE) != 0 || old.handler != NULL ||
	    syscall(SYS_rt_sigaction, 10, NULL, &back, SET_SIZE) != 0 ||
	    back.handler != never_called || back.flags != fresh.flags ||
	    back.restorer != never_returned ||
	    /* SIGKILL and SIGSTOP leave a handler's mask. */
	    (back.mask & BIT(12)) == 0 || (strict && back.mask != BIT(12)) ||
	    syscall(SYS_rt_sigaction, 12, NULL, &back, SET_SIZE) != 0 || back.handler != NULL ||
	    syscall(SYS_rt_sigaction, 64, &fresh, NULL, SET_SIZE) != 0 ||
	    syscall(SYS_rt_sigaction, 9, NULL, &back, SET_SIZE) != 0 || back.handler != NULL)
		return 0;
	errno = 0;
	if (!fails(syscall(SYS_rt_sigaction, 9, &fresh, NULL, SET_SIZE), EINVAL) ||
	    !fails(syscall(SYS_rt_sigaction, 19, &fresh, NULL, SET_SIZE), EINVAL) ||
	    !fails(syscall(SYS_rt_sigaction, 0, NULL, &back, SET_SIZE), EINVAL) ||
	    !fails(syscall(SYS_rt_sigaction, 65, NULL, &back, SET_SIZE), EINVAL) ||
	    !fails(syscall(SYS_rt_sigaction, 10, NULL, &back, 4), EINVAL) ||
	    !fails(syscall(SYS_rt_sigaction, 10, (void *)8, NULL, SET_SIZE), EFAULT) ||
	    !fails(syscall(SYS_rt_sigaction, 10, NULL, (void *)8, SET_SIZE), EFAULT))
		return 0;
	/* Put the default back, so the process leaves as it arrived. */
	memset(&fresh, 0, sizeof fresh);
	if (syscall(SYS_rt_sigaction, 10, &fresh, NULL, SET_SIZE) != 0 ||
	    syscall(SYS_rt_sigaction, 64, &fresh, NULL, SET_SIZE) != 0)
		return 0;

	if (syscall(SYS_rt_sigprocmask, SIG_SETMASK, NULL, &before, SET_SIZE) != 0)
		return 0;
	set = BIT(10) | BIT(12) | BIT(9) | BIT(19);
	if (syscall(SYS_rt_sigprocmask, SIG_BLOCK, &set, NULL, SET_SIZE) != 0 ||
	    /* A call with no new set reports the mask whatever "how" says. */
	    syscall(SYS_rt_sigprocmask, 99, NULL, &back.mask, SET_SIZE) != 0 ||
	    back.mask != (before | BIT(10) | BIT(12)))
		return 0;
	set = BIT(12);
	if (syscall(SYS_rt_sigprocmask, SIG_UNBLOCK, &set, &back.mask, SET_SIZE) != 0 ||
	    back.mask != (before | BIT(10) | BIT(12)) ||
	    syscall(SYS_rt_sigprocmask, SIG_SETMASK, &before, &back.mask, SET_SIZE) != 0 ||
	    back.mask != (before | BIT(10)) ||
	    syscall(SYS_rt_sigprocmask, SIG_SETMASK, NULL, &back.mask, SET_SIZE) != 0 ||
	    back.mask != before)
		return 0;
	errno = 0;
	return fails(syscall(SYS_rt_sigprocmask, 99, &set, NULL, SET_SIZE), EINVAL) &&
	       fails(syscall(SYS_rt_sigprocmask, SIG_BLOCK, &set, NULL, 4), EINVAL) &&
	       fails(syscall(SYS_rt_sigprocmask, SIG_BLOCK, (void *)8, NULL, SET_SIZE), EFAULT) &&
	       fails(syscall(SYS_rt_sigprocmask, SIG_BLOCK, NULL, (void *)8, SET_SIZE), EFAULT);
}

/* 1 when the kernel hands out random bytes in both places a program looks,
 * 0 when it has none in either, -1 when the two disagree. */
static int random_source(void)
{
	unsigned char byte;
	long got;

	errno = 0;
	got = getrandom(&byte, 1, 0);
	if (got == 1 && getauxval(AT_RANDOM) != 0)
		return 1;
	if (got == -1 && errno == ENOSYS && getauxval(AT_RANDOM) == 0)
		return 0;
	return -1;
}

/* Linux and GoOS always have a source: static glibc takes its stack canary
 * from AT_RANDOM before main and faults when the entry is missing. */
static int random_ok(int goos)
{
	static unsigned char large[300];
	unsigned char first[32], second[32], *start;
	int source = random_source(), zero = 0;
	long got;

	errno = 0;
	if (source != 1)
		return 0;
	memset(first, 0, sizeof first);
	memset(second, 0, sizeof second);
	if (getrandom(first, sizeof first, 0) != sizeof first ||
	    getrandom(second, sizeof second, GRND_NONBLOCK) != sizeof second ||
	    !memcmp(first, second, sizeof first) || getrandom(first, 0, 0) != 0)
		return 0;
	for (size_t index = 0; index < sizeof first; index++)
		zero += first[index] == 0;
	/* Sixteen bytes at AT_RANDOM, and not the bytes a call returns. */
	start = (unsigned char *)getauxval(AT_RANDOM);
	if (zero == sizeof first || !memcmp(start, first, 16) || !memcmp(start, second, 16))
		return 0;
	/* Up to 256 bytes come whole; GoOS returns no more than that. */
	got = getrandom(large, sizeof large, 0);
	if (got != (goos ? 256 : (long)sizeof large))
		return 0;
	errno = 0;
	return fails(getrandom(first, sizeof first, 0x100), EINVAL) &&
	       fails(getrandom(first, sizeof first, GRND_RANDOM | 4), EINVAL) &&
	       fails(getrandom((void *)8, sizeof first, 0), EFAULT);
}

static int report(const char *what, int ok)
{
	printf("%s %s\n", what, ok ? "ok" : "failed");
	return !ok;
}

/* Returns how many of its checks failed. */
/* dup, dup2, dup3, fcntl, and ioctl. Duplicates share one file position;
 * the close-on-exec flag belongs to each descriptor. */
static int descriptors_ok(void)
{
	struct winsize window;
	int flags, other, fd = open("dup", O_RDWR | O_CREAT | O_TRUNC, 0644);

	if (fd != 3 || dup(fd) != 4 || write(fd, "abc", 3) != 3 ||
	    !position_ok(4, 0, SEEK_CUR, 3))
		return 0;
	if (dup2(fd, 10) != 10 || dup2(fd, fd) != fd ||
	    dup3(fd, 11, O_CLOEXEC) != 11 ||
	    fcntl(11, F_GETFD) != FD_CLOEXEC || fcntl(10, F_GETFD) != 0 ||
	    fcntl(10, F_SETFD, FD_CLOEXEC) != 0 || fcntl(10, F_GETFD) != FD_CLOEXEC ||
	    fcntl(fd, F_GETFD) != 0)
		return 0;
	if (fcntl(fd, F_DUPFD, 20) != 20 || fcntl(fd, F_DUPFD_CLOEXEC, 20) != 21 ||
	    fcntl(21, F_GETFD) != FD_CLOEXEC || fcntl(20, F_GETFD) != 0)
		return 0;
	flags = fcntl(fd, F_GETFL);
	if (flags < 0 || (flags & O_ACCMODE) != O_RDWR || (flags & O_APPEND) ||
	    fcntl(fd, F_SETFL, flags | O_APPEND) != 0 ||
	    !(fcntl(10, F_GETFL) & O_APPEND) ||
	    lseek(fd, 0, SEEK_SET) != 0 || write(fd, "de", 2) != 2 ||
	    !position_ok(20, 0, SEEK_CUR, 5) ||
	    fcntl(fd, F_SETFL, flags) != 0 || (fcntl(fd, F_GETFL) & O_APPEND))
		return 0;
	/* dup2 onto an open file closes that file first. */
	other = open("other", O_RDWR | O_CREAT, 0644);
	if (other != 5 || dup2(fd, other) != other ||
	    !position_ok(other, 0, SEEK_CUR, 5))
		return 0;
	errno = 0;
	if (!fails(dup(42), EBADF) || !fails(dup2(42, 6), EBADF) ||
	    !fails(dup2(fd, 1 << 30), EBADF) || !fails(dup3(fd, fd, 0), EINVAL) ||
	    !fails(syscall(SYS_dup3, fd, 12, 1), EINVAL) ||
	    !fails(fcntl(42, F_GETFD), EBADF) ||
	    !fails(fcntl(fd, F_DUPFD, 1 << 30), EINVAL) ||
	    !fails(ioctl(fd, TIOCGWINSZ, &window), ENOTTY) ||
	    !fails(ioctl(42, TIOCGWINSZ, &window), EBADF) ||
	    isatty(fd))
		return 0;
	for (int index = 3; index <= 21; index++)
		close(index);
	errno = 0;
	return fails(close(fd), EBADF) && unlink("dup") == 0 && unlink("other") == 0;
}

/* Every instance works in a directory of its own, named by its PID. */
static int enter_scratch(void)
{
	snprintf(scratch, sizeof scratch, "/tmp/abi-%d", (int)getpid());
	return make_directory(AT_FDCWD, scratch) == 0 && chdir(scratch) == 0;
}

static int leave_scratch(void)
{
	return chdir("/system/linux") == 0 && rmdir(scratch) == 0;
}

/* The libc this probe links has no stat wrappers; these make the calls. */
static int probe_stat(const char *path, struct stat *status)
{
	return (int)syscall(SYS_stat, path, status);
}

static int probe_lstat(const char *path, struct stat *status)
{
	return (int)syscall(SYS_lstat, path, status);
}

/* Returns 1 when the directory listing of path shows name with type. The
 * listing is read with getdents64 itself; the libc this probe links has no
 * directory stream. */
static int listed_as(const char *path, const char *name, unsigned char type)
{
	static char records[4096];
	int fd = open(path, O_RDONLY | O_DIRECTORY), found = 0;
	long size;

	if (fd < 0)
		return 0;
	while (!found && (size = syscall(SYS_getdents64, fd, records, sizeof records)) > 0) {
		for (long offset = 0; offset < size;) {
			unsigned short length;

			memcpy(&length, records + offset + 16, sizeof length);
			if (!strcmp(records + offset + 19, name)) {
				found = (unsigned char)records[offset + 18] == type ? 1 : -1;
				break;
			}
			offset += length;
		}
	}
	close(fd);
	return found == 1;
}

/* Returns the d_ino getdents64 reports for name in path, or 0. */
static unsigned long long listed_inode(const char *path, const char *name)
{
	static char records[4096];
	unsigned long long inode = 0;
	int fd = open(path, O_RDONLY | O_DIRECTORY);
	long size;

	if (fd < 0)
		return 0;
	while (!inode && (size = syscall(SYS_getdents64, fd, records, sizeof records)) > 0) {
		for (long offset = 0; offset < size;) {
			unsigned short length;

			memcpy(&length, records + offset + 16, sizeof length);
			if (!strcmp(records + offset + 19, name)) {
				memcpy(&inode, records + offset, sizeof inode);
				break;
			}
			offset += length;
		}
	}
	close(fd);
	return inode;
}

/* Sets the modification time of path to seconds and omits the access time.
 * FAT32/RAMFS keep modification time but cannot store access time, so a
 * request that explicitly supplied one must instead be refused. */
static int set_times(const char *path, long seconds, int flags)
{
	struct timespec times[2] = {{0, UTIME_OMIT}, {seconds, 0}};

	return (int)syscall(SYS_utimensat, AT_FDCWD, path, times, flags);
}

/* links checks the symbolic-link calls in a scratch directory: symlink and
 * symlinkat, readlink with a short buffer, lstat beside stat, O_NOFOLLOW, a
 * loop, a dangling link, O_CREAT|O_EXCL over a link, d_type, and rename and
 * unlink acting on the link. link makes a second name on Linux; GoOS's RAMFS
 * keeps no hard links and refuses it with EPERM. */
static int links_test(void)
{
	int failed_line = 0;
	char target[64];
	struct stat followed, itself, hard;
	int fd, ok = enter_scratch();

	ok = ok && (fd = open("file", O_CREAT | O_WRONLY, 0644)) >= 0 && write(fd, "data", 4) == 4 && close(fd) == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && symlink("file", "rel") == 0 && symlinkat("missing", AT_FDCWD, "dangling") == 0 && symlink("loop", "loop") == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && readlink("rel", target, sizeof target) == 4 && !memcmp(target, "file", 4) &&
	     readlink("rel", target, 2) == 2 && !memcmp(target, "fi", 2) &&
	     syscall(SYS_readlinkat, AT_FDCWD, "dangling", target, sizeof target) == 7 &&
	     fails(readlink("file", target, sizeof target), EINVAL) && fails(readlink("rel/", target, sizeof target), ENOTDIR);
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && probe_stat("rel", &followed) == 0 && S_ISREG(followed.st_mode) && followed.st_size == 4 &&
	     probe_lstat("rel", &itself) == 0 && S_ISLNK(itself.st_mode) && itself.st_size == 4 && itself.st_ino != followed.st_ino &&
	     syscall(SYS_newfstatat, AT_FDCWD, "rel", &itself, AT_SYMLINK_NOFOLLOW) == 0 && S_ISLNK(itself.st_mode);
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && fails(open("rel", O_RDONLY | O_NOFOLLOW), ELOOP) && fails(open("loop", O_RDONLY), ELOOP) &&
	     fails(probe_stat("loop", &itself), ELOOP) && fails(open("dangling", O_RDONLY), ENOENT) &&
	     fails(symlink("other", "rel"), EEXIST) && fails(open("rel", O_CREAT | O_EXCL | O_WRONLY, 0644), EEXIST) &&
	     fails(symlink("", "empty"), ENOENT);
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && (fd = open("rel", O_RDONLY)) >= 0 && read(fd, target, sizeof target) == 4 && close(fd) == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && listed_as(".", "rel", DT_LNK) && listed_as(".", "file", DT_REG);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	if (ok && link("file", "hard") == 0) {
		ok = !on_goos() && probe_stat("hard", &hard) == 0 && hard.st_ino == followed.st_ino && hard.st_nlink == 2 && unlink("hard") == 0;
		if (!ok && !failed_line)
			failed_line = __LINE__;
	} else if (ok) {
		ok = on_goos() && errno == EPERM;
		if (!ok && !failed_line)
			failed_line = __LINE__;
		errno = 0;
	}
	ok = ok && fails(syscall(SYS_linkat, AT_FDCWD, "file", AT_FDCWD, "x", 0x8000), EINVAL);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	/* linkat follows a source link only with AT_SYMLINK_FOLLOW. */
	if (ok && syscall(SYS_linkat, AT_FDCWD, "rel", AT_FDCWD, "followed", AT_SYMLINK_FOLLOW) == 0) {
		ok = !on_goos() && probe_stat("followed", &hard) == 0 && hard.st_ino == followed.st_ino &&
		     syscall(SYS_linkat, AT_FDCWD, "rel", AT_FDCWD, "itself", 0) == 0 &&
		     probe_lstat("itself", &hard) == 0 && S_ISLNK(hard.st_mode) && unlink("followed") == 0 && unlink("itself") == 0;
		     if (!ok && !failed_line)
		     	failed_line = __LINE__;
	} else if (ok) {
		ok = on_goos() && errno == EPERM && fails(syscall(SYS_linkat, AT_FDCWD, "rel", AT_FDCWD, "itself", 0), EPERM);
		if (!ok && !failed_line)
			failed_line = __LINE__;
		errno = 0;
	}
	/* open(O_CREAT) through a dangling link makes its target; O_EXCL and
	 * O_NOFOLLOW stop at the link. */
	ok = ok && symlink("made", "toward") == 0 && fails(open("toward", O_CREAT | O_EXCL | O_WRONLY, 0644), EEXIST) &&
	     fails(open("toward", O_CREAT | O_NOFOLLOW | O_WRONLY, 0644), ELOOP) && fails(open("toward", O_NOFOLLOW | O_RDONLY), ELOOP) &&
	     fails(probe_stat("made", &hard), ENOENT) && (fd = open("toward", O_CREAT | O_WRONLY, 0644)) >= 0 && close(fd) == 0 &&
	     probe_stat("made", &hard) == 0 && S_ISREG(hard.st_mode) && probe_lstat("toward", &hard) == 0 && S_ISLNK(hard.st_mode);
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	/* utimensat with AT_SYMLINK_NOFOLLOW changes the link, without it the
	 * target, and a dangling link still has times of its own. */
	ok = ok && set_times("file", 1000, 0) == 0 && set_times("rel", 2000, AT_SYMLINK_NOFOLLOW) == 0 &&
	     probe_stat("file", &followed) == 0 && followed.st_mtime == 1000 && probe_lstat("rel", &itself) == 0 &&
	     itself.st_mtime == 2000 && set_times("rel", 3000, 0) == 0 && probe_stat("file", &followed) == 0 &&
	     followed.st_mtime == 3000 && probe_lstat("rel", &itself) == 0 && itself.st_mtime == 2000 &&
	     set_times("dangling", 4000, AT_SYMLINK_NOFOLLOW) == 0 && fails(set_times("dangling", 4000, 0), ENOENT);
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && unlink("toward") == 0 && unlink("made") == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && rename("rel", "moved") == 0 && probe_lstat("moved", &itself) == 0 && S_ISLNK(itself.st_mode) &&
	     unlink("moved") == 0 && probe_stat("file", &followed) == 0;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && unlink("dangling") == 0 && unlink("loop") == 0 && unlink("file") == 0 && leave_scratch();
	if (!ok && !failed_line)
		failed_line = __LINE__;
	if (failed_line)
		printf("%s failed at line %d\n", "links", failed_line);
	return report("links", ok);
}

/* open_intent checks the externally visible result of the one-request VFS
 * open path and identifies successful results through fstat, not a later
 * pathname lookup. */
static int open_intent_test(void)
{
	int failed_line = 0, fd, ok = enter_scratch();
	struct stat created, opened, path;
	char data[7];

	ok = ok && (fd = open("atomic", O_CREAT | O_EXCL | O_RDWR, 0644)) >= 0 &&
	     syscall(SYS_fstat, fd, &created) == 0 && created.st_size == 0 &&
	     write(fd, "payload", 7) == 7 && close(fd) == 0 &&
	     fails(open("atomic", O_CREAT | O_EXCL | O_WRONLY, 0644), EEXIST);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && (fd = open("atomic", O_RDONLY | O_CREAT, 0644)) >= 0 &&
	     syscall(SYS_fstat, fd, &opened) == 0 && opened.st_ino == created.st_ino && opened.st_size == 7 &&
	     read(fd, data, sizeof data) == sizeof data && !memcmp(data, "payload", sizeof data) && close(fd) == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && (fd = open("readonly-created", O_RDONLY | O_CREAT, 0644)) >= 0 &&
	     syscall(SYS_fstat, fd, &opened) == 0 && opened.st_size == 0 &&
	     fails(write(fd, "x", 1), EBADF) && close(fd) == 0 &&
	     probe_stat("readonly-created", &path) == 0 && path.st_ino == opened.st_ino && path.st_size == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && (fd = open("atomic", O_WRONLY | O_TRUNC)) >= 0 &&
	     syscall(SYS_fstat, fd, &opened) == 0 && opened.st_ino == created.st_ino && opened.st_size == 0 &&
	     close(fd) == 0 && probe_stat("atomic", &path) == 0 &&
	     path.st_ino == opened.st_ino && path.st_size == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && symlink("made", "dangling") == 0 &&
	     fails(open("dangling", O_CREAT | O_NOFOLLOW | O_WRONLY, 0644), ELOOP) &&
	     fails(probe_stat("made", &path), ENOENT) &&
	     (fd = open("dangling", O_CREAT | O_RDWR, 0644)) >= 0 &&
	     syscall(SYS_fstat, fd, &opened) == 0 && close(fd) == 0 &&
	     probe_stat("made", &path) == 0 && opened.st_ino == path.st_ino;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && unlink("dangling") == 0 && unlink("made") == 0 &&
	     unlink("readonly-created") == 0 && unlink("atomic") == 0 && leave_scratch();
	if (!ok && !failed_line)
		failed_line = __LINE__;
	if (failed_line)
		printf("%s failed at line %d\n", "open intent", failed_line);
	return report("open intent", ok);
}

/* hold opens path, reads it, and keeps the descriptor while the test
 * replaces the filesystem instance behind it. After seconds it reads the
 * descriptor again, which must fail, and opens path afresh, which must work.
 * Each step prints one line. */
static int hold_test(const char *path, int seconds)
{
	struct timespec pause = {seconds, 0};
	char data[16];
	int fd = open(path, O_RDONLY), fresh;

	if (fd < 0 || pread(fd, data, sizeof data, 0) <= 0) {
		puts("hold failed");
		return 1;
	}
	puts("hold opened");
	fflush(stdout);
	nanosleep(&pause, NULL);
	if (pread(fd, data, sizeof data, 0) >= 0) {
		puts("hold stale accepted");
		return 1;
	}
	puts("hold stale rejected");
	fresh = open(path, O_RDONLY);
	if (fresh < 0 || pread(fresh, data, sizeof data, 0) <= 0) {
		puts("hold reopen failed");
		return 1;
	}
	puts("hold reopened");
	close(fresh);
	close(fd);
	return 0;
}

#include "ext4-restart.h"

/* ext4_rw checks a read-write ext4 volume mounted at base as a Linux program
 * uses it: a file written and synced, a rename onto another hard link of the
 * same inode that changes nothing, a rename to a free name, a file written
 * and read after its last name went, and a synced directory. */
static int ext4_rw_test(const char *base)
{
	int failed_line = 0;
	char data[16];
	struct stat first, second;
	int fd, dir, ok = chdir(base) == 0;

	ok = ok && (fd = open("abi-a", O_CREAT | O_WRONLY | O_TRUNC, 0644)) >= 0 && write(fd, "abi", 3) == 3 &&
	     fsync(fd) == 0 && fdatasync(fd) == 0 && close(fd) == 0 && link("abi-a", "abi-b") == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	/* Two names of one inode: rename leaves both. */
	ok = ok && rename("abi-a", "abi-b") == 0 && probe_stat("abi-a", &first) == 0 && probe_stat("abi-b", &second) == 0 &&
	     first.st_ino == second.st_ino && first.st_nlink == 2;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && rename("abi-b", "abi-c") == 0 && fails(probe_stat("abi-b", &second), ENOENT) &&
	     probe_stat("abi-c", &second) == 0 && second.st_ino == first.st_ino && unlink("abi-a") == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	/* The open file keeps its data after its last name goes. */
	ok = ok && (fd = open("abi-c", O_RDWR)) >= 0 && unlink("abi-c") == 0 && fails(probe_stat("abi-c", &second), ENOENT) &&
	     pwrite(fd, "-x", 2, 3) == 2 && pread(fd, data, sizeof data, 0) == 5 && !memcmp(data, "abi-x", 5) &&
	     close(fd) == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && (dir = open(".", O_RDONLY | O_DIRECTORY)) >= 0 && fsync(dir) == 0 && close(dir) == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	if (failed_line)
		printf("%s failed at line %d\n", "ext4 rw", failed_line);
	return report("ext4 rw", ok);
}

/* dirfd_rename holds a directory descriptor while a separate native process
 * moves the directory and puts a replacement at its old path. Once the
 * renamed directory contains the sentinel written by that other process,
 * relative metadata calls through the original dirfd must change its child. */
static int dirfd_rename(const char *original, const char *renamed)
{
	static const struct timespec exact[2] = {{1000, 123456789}, {2000, 987654321}};
	char sentinel[400], originalChild[400], renamedChild[400], staleParent[400];
	const char *base = strrchr(original, '/');
	struct timespec pause = {0, 10000000};
	struct stat after;
	int dirfd, i;

	if (base == NULL ||
	    snprintf(sentinel, sizeof sentinel, "%s/go", renamed) >= (int)sizeof sentinel ||
	    snprintf(originalChild, sizeof originalChild, "%s/child", original) >= (int)sizeof originalChild ||
	    snprintf(renamedChild, sizeof renamedChild, "%s/child", renamed) >= (int)sizeof renamedChild ||
	    snprintf(staleParent, sizeof staleParent, "../%s/child", base + 1) >= (int)sizeof staleParent)
		return 1;
	dirfd = open(original, O_RDONLY | O_DIRECTORY);
	if (dirfd < 0) {
		printf("dirfd rename open: errno=%d\n", errno);
		return 1;
	}
	puts("dirfd ready");
	fflush(stdout);
	for (i = 0; i < 3000; i++) {
		if (access(sentinel, F_OK) == 0)
			break;
		nanosleep(&pause, NULL);
	}
	if (i == 3000) {
		puts("dirfd rename: sentinel timeout");
		return 1;
	}
	if (syscall(SYS_fchmodat, dirfd, "child", 0640, 0) != 0 ||
	    syscall(SYS_utimensat, dirfd, "child", exact, 0) != 0) {
		printf("dirfd rename metadata: errno=%d\n", errno);
		return 1;
	}
	if (probe_stat(renamedChild, &after) != 0 || after.st_mode != (S_IFREG | 0640) ||
	    after.st_atim.tv_sec != 1000 || after.st_atim.tv_nsec != 123456789 ||
	    after.st_mtim.tv_sec != 2000 || after.st_mtim.tv_nsec != 987654321) {
		puts("dirfd rename: original child not changed");
		return 1;
	}
	if (probe_stat(originalChild, &after) != 0 || after.st_mode != (S_IFREG | 0666) ||
	    after.st_mtim.tv_sec == 2000) {
		puts("dirfd rename: replacement child changed");
		return 1;
	}
	errno = 0;
	if (syscall(SYS_fchmodat, dirfd, staleParent, 0600, 0) != -1 || errno != EOPNOTSUPP ||
	    probe_stat(originalChild, &after) != 0 || after.st_mode != (S_IFREG | 0666)) {
		puts("dirfd rename: unsupported relative path fell back to stale name");
		return 1;
	}
	close(dirfd);
	puts("dirfd independent ok");
	return 0;
}

/* handle_bit4 opens enough VFS objects for some handle indices to contain
 * bit 4. Handle-only fchmod must still carry the complete handle in Note and
 * never interpret those bits as a relative-path marker. */
static int handle_bit4(const char *path)
{
	int fds[48], i;

	for (i = 0; i < (int)(sizeof fds / sizeof fds[0]); i++) {
		fds[i] = open(path, O_RDONLY);
		if (fds[i] < 0) {
			printf("handle bit4 open %d: errno=%d\n", i, errno);
			return 1;
		}
	}
	for (i = 0; i < (int)(sizeof fds / sizeof fds[0]); i++) {
		if (syscall(SYS_fchmod, fds[i], 0640) != 0) {
			printf("handle bit4 fchmod %d: errno=%d\n", i, errno);
			return 1;
		}
	}
	puts("handle bit4: 48 handle-only metadata changes ok");
	return 0;
}

/* metadata_test exercises Unix metadata mutation on a writable ext4 directory
 * as a Linux program: exact mode bits, distinct nanosecond timestamps, omit
 * and now intents, invalid values, live descriptors across rename, and the
 * ownership denial of a process without the separate metadata-admin right.
 * Unix UID zero has no privilege here. */
static int metadata_test(const char *base)
{
	int failed_line = 0;
	struct stat before, after;
	struct timespec exact[2] = {{1000, 123456789}, {2000, 987654321}};
	struct timespec epoch[2] = {{0, 0}, {0, 0}};
	struct timespec omit_atime[2] = {{0, UTIME_OMIT}, {3000, 1}};
	struct timespec omit_mtime[2] = {{4000, 2}, {0, UTIME_OMIT}};
	struct timespec omit_both[2] = {{0, UTIME_OMIT}, {0, UTIME_OMIT}};
	struct timespec now_times[2] = {{0, UTIME_NOW}, {0, UTIME_NOW}};
	struct timespec link_times[2] = {{5000, 7}, {6000, 8}};
	struct timespec dir_times[2] = {{7000, 9}, {8000, 10}};
	struct timespec bad_time[2] = {{1, 1000000000}, {2, 0}};
	int fd = -1, live = -1, dir = -1, liveDir = -1, replacement = -1, ok = chdir(base) == 0;

	unlink("meta-file");
	unlink("meta-live-old");
	unlink("meta-live-new");
	unlink("meta-link");
	unlink("meta-dir/inside");
	unlink("meta-kept");
	rmdir("meta-dir");
	rmdir("meta-dirfd-old");
	rmdir("meta-dirfd-new");

	ok = ok && (fd = open("meta-file", O_CREAT | O_RDWR | O_TRUNC, 0640)) >= 0 &&
	     write(fd, "meta", 4) == 4 && probe_stat("meta-file", &before) == 0 &&
	     S_ISREG(before.st_mode) && (before.st_mode & 07777) == 0640;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_chmod, "meta-file", 04755) == 0 && probe_stat("meta-file", &after) == 0 &&
	     after.st_mode == (S_IFREG | 04755);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_fchmod, fd, 0600) == 0 && probe_stat("meta-file", &after) == 0 &&
	     after.st_mode == (S_IFREG | 0600);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_fchmodat, AT_FDCWD, "meta-file", 0640, 0) == 0 &&
	     probe_stat("meta-file", &after) == 0 && after.st_mode == (S_IFREG | 0640);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_mkdir, "meta-dir", 0755) == 0 &&
	     (dir = open("meta-dir", O_RDONLY | O_DIRECTORY)) >= 0 &&
	     (replacement = open("meta-dir/inside", O_CREAT | O_WRONLY, 0644)) >= 0 &&
	     close(replacement) == 0 && (replacement = -1) &&
	     syscall(SYS_fchmodat, dir, "inside", 0640, 0) == 0 &&
	     probe_stat("meta-dir/inside", &after) == 0 && after.st_mode == (S_IFREG | 0640) &&
	     syscall(SYS_fchmod, dir, 0750) == 0 && probe_stat("meta-dir", &after) == 0 && after.st_mode == (S_IFDIR | 0750);
	if (!ok && !failed_line)
		failed_line = __LINE__;

	/* Stored timestamps keep nanoseconds, epoch zero, omitted fields and
	 * UTIME_NOW independently. */
	ok = ok && syscall(SYS_utimensat, AT_FDCWD, "meta-file", exact, 0) == 0 &&
	     probe_stat("meta-file", &after) == 0 && after.st_atim.tv_sec == 1000 &&
	     after.st_atim.tv_nsec == 123456789 && after.st_mtim.tv_sec == 2000 &&
	     after.st_mtim.tv_nsec == 987654321;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_utimensat, AT_FDCWD, "meta-file", epoch, 0) == 0 &&
	     probe_stat("meta-file", &after) == 0 && after.st_atim.tv_sec == 0 &&
	     after.st_atim.tv_nsec == 0 && after.st_mtim.tv_sec == 0 && after.st_mtim.tv_nsec == 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_utimensat, AT_FDCWD, "meta-file", omit_atime, 0) == 0 &&
	     probe_stat("meta-file", &after) == 0 && after.st_atim.tv_sec == 0 &&
	     after.st_mtim.tv_sec == 3000 && after.st_mtim.tv_nsec == 1;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_utimensat, AT_FDCWD, "meta-file", omit_mtime, 0) == 0 &&
	     probe_stat("meta-file", &after) == 0 && after.st_atim.tv_sec == 4000 &&
	     after.st_atim.tv_nsec == 2 && after.st_mtim.tv_sec == 3000 && after.st_mtim.tv_nsec == 1;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	before = after;
	ok = ok && syscall(SYS_utimensat, AT_FDCWD, "meta-file", omit_both, 0) == 0 &&
	     probe_stat("meta-file", &after) == 0 && after.st_atim.tv_sec == before.st_atim.tv_sec &&
	     after.st_atim.tv_nsec == before.st_atim.tv_nsec && after.st_mtim.tv_sec == before.st_mtim.tv_sec &&
	     after.st_mtim.tv_nsec == before.st_mtim.tv_nsec && after.st_ctim.tv_sec == before.st_ctim.tv_sec &&
	     after.st_ctim.tv_nsec == before.st_ctim.tv_nsec;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && fails(syscall(SYS_utimensat, AT_FDCWD, "meta-file", bad_time, 0), EINVAL) &&
	     fails(syscall(SYS_utimensat, AT_FDCWD, "meta-file", (void *)1, 0), EFAULT) &&
	     probe_stat("meta-file", &after) == 0 && after.st_atim.tv_sec == before.st_atim.tv_sec &&
	     after.st_mtim.tv_sec == before.st_mtim.tv_sec;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	if (on_goos()) {
		struct timespec huge[2] = {{1LL << 40, 0}, {3000, 1}};
		ok = ok && fails(syscall(SYS_utimensat, AT_FDCWD, "meta-file", huge, 0), EINVAL) &&
		     probe_stat("meta-file", &after) == 0 && after.st_atim.tv_sec == before.st_atim.tv_sec &&
		     after.st_mtim.tv_sec == before.st_mtim.tv_sec;
		if (!ok && !failed_line)
			failed_line = __LINE__;
	}
	ok = ok && syscall(SYS_utimensat, AT_FDCWD, "meta-file", now_times, 0) == 0 &&
	     probe_stat("meta-file", &after) == 0 && after.st_atim.tv_sec >= 1000000000 &&
	     after.st_mtim.tv_sec >= 1000000000;
	if (!ok && !failed_line)
		failed_line = __LINE__;

	/* A final symlink is followed by chmod but not by utimensat with
	 * AT_SYMLINK_NOFOLLOW; a trailing slash on a file is ENOTDIR and mutates
	 * nothing. */
	ok = ok && symlink("meta-file", "meta-link") == 0 &&
	     syscall(SYS_utimensat, AT_FDCWD, "meta-link", link_times, AT_SYMLINK_NOFOLLOW) == 0 &&
	     probe_lstat("meta-link", &after) == 0 && S_ISLNK(after.st_mode) &&
	     after.st_atim.tv_sec == 5000 && after.st_atim.tv_nsec == 7 &&
	     after.st_mtim.tv_sec == 6000 && after.st_mtim.tv_nsec == 8;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_chmod, "meta-link", 0660) == 0 && probe_stat("meta-file", &after) == 0 &&
	     after.st_mode == (S_IFREG | 0660);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	before = after;
	ok = ok && fails(syscall(SYS_utimensat, AT_FDCWD, "meta-file/", omit_atime, 0), ENOTDIR) &&
	     fails(syscall(SYS_chmod, "meta-file/", 0600), ENOTDIR) &&
	     probe_stat("meta-file", &after) == 0 && after.st_mode == before.st_mode &&
	     after.st_mtim.tv_sec == before.st_mtim.tv_sec;
	if (!ok && !failed_line)
		failed_line = __LINE__;

	/* A directory descriptor names the original live directory. After rename
	 * and a replacement at the old path, descriptor and dirfd-relative
	 * metadata calls change only the original object. */
	ok = ok && syscall(SYS_mkdir, "meta-dirfd-old", 0750) == 0 &&
	     (liveDir = open("meta-dirfd-old", O_RDONLY | O_DIRECTORY)) >= 0 &&
	     rename("meta-dirfd-old", "meta-dirfd-new") == 0 &&
	     syscall(SYS_mkdir, "meta-dirfd-old", 0755) == 0 &&
	     (replacement = open("meta-dirfd-new/child", O_CREAT | O_WRONLY, 0644)) >= 0 &&
	     close(replacement) == 0 && (replacement = -1) &&
	     (replacement = open("meta-dirfd-old/child", O_CREAT | O_WRONLY, 0600)) >= 0 &&
	     close(replacement) == 0 && (replacement = -1) &&
	     syscall(SYS_fchmod, liveDir, 0701) == 0 &&
	     syscall(SYS_utimensat, liveDir, NULL, dir_times, 0) == 0 &&
	     probe_stat("meta-dirfd-new", &after) == 0 && after.st_mode == (S_IFDIR | 0701) &&
	     after.st_atim.tv_sec == 7000 && after.st_atim.tv_nsec == 9 &&
	     after.st_mtim.tv_sec == 8000 && after.st_mtim.tv_nsec == 10 &&
	     probe_stat("meta-dirfd-old", &after) == 0 && after.st_mode == (S_IFDIR | 0755) &&
	     after.st_mtim.tv_sec != 8000 &&
	     syscall(SYS_fchmodat, liveDir, "child", 0640, 0) == 0 &&
	     syscall(SYS_utimensat, liveDir, "child", exact, 0) == 0 &&
	     probe_stat("meta-dirfd-new/child", &before) == 0 &&
	     before.st_mode == (S_IFREG | 0640) && before.st_atim.tv_sec == 1000 &&
	     before.st_atim.tv_nsec == 123456789 && before.st_mtim.tv_sec == 2000 &&
	     before.st_mtim.tv_nsec == 987654321 &&
	     probe_stat("meta-dirfd-old/child", &after) == 0 &&
	     after.st_mode == (S_IFREG | 0600) && after.st_mtim.tv_sec != 2000;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	if (on_goos()) {
		ok = ok && fails(syscall(SYS_fchownat, liveDir, "child", 4000000000,
					 4000000001, 0), EPERM) &&
		     probe_stat("meta-dirfd-new/child", &after) == 0 &&
		     after.st_uid == before.st_uid && after.st_gid == before.st_gid &&
		     after.st_mode == before.st_mode &&
		     after.st_atim.tv_sec == before.st_atim.tv_sec &&
		     after.st_mtim.tv_sec == before.st_mtim.tv_sec;
	}
	if (!ok && !failed_line)
		failed_line = __LINE__;

	/* A live file descriptor follows the inode through rename; a new file at
	 * the old name is not changed. Descriptor-form utimensat uses the same
	 * handle. */
	ok = ok && (live = open("meta-live-old", O_CREAT | O_RDWR | O_TRUNC, 0644)) >= 0 &&
	     write(live, "live", 4) == 4 && rename("meta-live-old", "meta-live-new") == 0 &&
	     (replacement = open("meta-live-old", O_CREAT | O_WRONLY, 0644)) >= 0 &&
	     close(replacement) == 0 && (replacement = -1) &&
	     syscall(SYS_fchmod, live, 0601) == 0 && probe_stat("meta-live-new", &after) == 0 &&
	     after.st_mode == (S_IFREG | 0601) && probe_stat("meta-live-old", &after) == 0 &&
	     after.st_mode == (S_IFREG | 0644) &&
	     syscall(SYS_utimensat, AT_FDCWD, "meta-live-old", omit_atime, 0) == 0 &&
	     syscall(SYS_utimensat, live, NULL, epoch, 0) == 0 &&
	     probe_stat("meta-live-new", &after) == 0 && after.st_atim.tv_sec == 0 &&
	     after.st_mtim.tv_sec == 0 && probe_stat("meta-live-old", &after) == 0 &&
	     after.st_mtim.tv_sec != 0;
	if (!ok && !failed_line)
		failed_line = __LINE__;

	/* Content changes clear set-id bits. */
	if (on_goos()) {
		ok = ok && syscall(SYS_chmod, "meta-live-new", 06755) == 0 && pwrite(live, "X", 1, 0) == 1 &&
		     probe_stat("meta-live-new", &after) == 0 && after.st_mode == (S_IFREG | 0755);
		if (!ok && !failed_line)
			failed_line = __LINE__;
	}

	/* Ownership values are descriptive and need metadata-admin authority,
	 * which a Linux launch does not receive. The sentinel means omitted, not
	 * a stored ID, so both omitted is an authorized no-op. */
	ok = ok && syscall(SYS_chmod, "meta-file", 06755) == 0 && probe_stat("meta-file", &before) == 0 &&
	     before.st_mode == (S_IFREG | 06755);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	if (on_goos()) {
		ok = ok && fails(syscall(SYS_chown, "meta-file", 1234, (uint32_t)-1), EPERM) &&
		     fails(syscall(SYS_fchown, fd, (uint32_t)-1, 5678), EPERM) &&
		     fails(syscall(SYS_lchown, "meta-link", 1234, 5678), EPERM) &&
		     fails(syscall(SYS_fchownat, dir, "../meta-file", 1234, (uint32_t)-1, 0), EOPNOTSUPP) &&
		     fails(syscall(SYS_fchownat, fd, "", (uint32_t)-1, 5678, AT_EMPTY_PATH), EPERM) &&
		     fails(syscall(SYS_chown, "meta-file", 0, 0), EPERM);
		if (!ok && !failed_line)
			failed_line = __LINE__;
	}
	ok = ok && probe_stat("meta-file", &after) == 0 && after.st_uid == before.st_uid &&
	     after.st_gid == before.st_gid && after.st_mode == before.st_mode &&
	     after.st_ctim.tv_sec == before.st_ctim.tv_sec && after.st_ctim.tv_nsec == before.st_ctim.tv_nsec;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_chown, "meta-file", (uint32_t)-1, (uint32_t)-1) == 0 &&
	     probe_stat("meta-file", &after) == 0 && after.st_uid == before.st_uid &&
	     after.st_gid == before.st_gid &&
	     (!on_goos() || after.st_mode == before.st_mode &&
	     after.st_ctim.tv_sec == before.st_ctim.tv_sec && after.st_ctim.tv_nsec == before.st_ctim.tv_nsec);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && fails(syscall(SYS_fchownat, AT_FDCWD, "meta-file", 1234, 0, 0x4000), EINVAL) &&
	     fails(syscall(SYS_utimensat, AT_FDCWD, "meta-file", exact, 0x4000), EINVAL);
	if (!ok && !failed_line)
		failed_line = __LINE__;

	if (replacement >= 0)
		close(replacement);
	if (liveDir >= 0)
		close(liveDir);
	if (dir >= 0)
		close(dir);
	if (live >= 0)
		close(live);
	if (fd >= 0)
		close(fd);
	unlink("meta-link");
	unlink("meta-file");
	unlink("meta-dir/inside");
	unlink("meta-dirfd-new/child");
	unlink("meta-dirfd-old/child");
	rmdir("meta-dir");
	rmdir("meta-dirfd-old");
	rmdir("meta-dirfd-new");
	unlink("meta-live-old");
	unlink("meta-live-new");
	/* Leave one deterministic file for the host's independent debugfs and
	 * e2fsck check. It is created by the identity-free local Linux launch
	 * (stored ownership 0:0), mode 0640, with known nanosecond times. */
	{
		struct timespec kept[2] = {{111111111, 222222222}, {222222222, 333333333}};
		int kept_fd = open("meta-kept", O_CREAT | O_RDWR | O_TRUNC, 0640);
		ok = ok && kept_fd >= 0 && write(kept_fd, "kept", 4) == 4 &&
		     syscall(SYS_fchmod, kept_fd, 0640) == 0 &&
		     syscall(SYS_utimensat, AT_FDCWD, "meta-kept", kept, 0) == 0 &&
		     probe_stat("meta-kept", &after) == 0 && after.st_mode == (S_IFREG | 0640) &&
		     after.st_uid == 0 && after.st_gid == 0 &&
		     after.st_atim.tv_sec == 111111111 && after.st_atim.tv_nsec == 222222222 &&
		     after.st_mtim.tv_sec == 222222222 && after.st_mtim.tv_nsec == 333333333;
		if (!ok && !failed_line)
			failed_line = __LINE__;
		if (kept_fd >= 0)
			close(kept_fd);
	}
	if (failed_line)
		printf("%s failed at line %d\n", "metadata", failed_line);
	return report("metadata", ok);
}

/* ext4_links checks what Linux made in the links fixture as a Linux program
 * sees it: modes, owners, link counts and device numbers from the inodes,
 * hard links sharing an inode, the 40-link bound, O_NOFOLLOW, d_type, and the
 * read-only and cross-filesystem refusals. base is where the volume is
 * mounted read-only. */
static int ext4_links_test(const char *base, unsigned long long want_inode)
{
	int failed_line = 0;
	char target[64], moved[96];
	struct stat file, other, link_stat;
	int fd, ok = chdir(base) == 0;

	ok = ok && probe_stat("file.txt", &file) == 0 && file.st_mode == (S_IFREG | 0640) && file.st_uid == 1234 &&
	     file.st_gid == 5678 && file.st_nlink == 3 && file.st_size == 11 && file.st_atime == 1767225600 &&
	     file.st_mtime == 1767225600;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	/* st_ino is the ext4 inode number, which getdents64 reports too; the
	 * inode's generation stays out of it. */
	ok = ok && file.st_ino == want_inode && listed_inode(".", "file.txt") == want_inode &&
	     probe_stat("sparse", &other) == 0 && other.st_size == 1048577 && other.st_blocks == 8 &&
	     probe_stat("dir", &other) == 0 && other.st_size == 4096 && listed_inode(".", "dir") == other.st_ino;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && probe_stat("hard-a", &other) == 0 && other.st_ino == file.st_ino && other.st_dev == file.st_dev &&
	     probe_stat("rel", &other) == 0 && other.st_ino == file.st_ino;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && probe_lstat("rel", &link_stat) == 0 && link_stat.st_mode == (S_IFLNK | 0777) && link_stat.st_uid == 42 &&
	     link_stat.st_gid == 43 && link_stat.st_size == 8 && link_stat.st_ino != file.st_ino;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && probe_stat("dir", &other) == 0 && other.st_mode == (S_IFDIR | 0750) && other.st_uid == 7 && other.st_gid == 8 &&
	     other.st_nlink == 3 && probe_stat("setuid", &other) == 0 && other.st_mode == (S_IFREG | 04755);
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && probe_lstat("fifo", &other) == 0 && S_ISFIFO(other.st_mode) && probe_lstat("char", &other) == 0 && S_ISCHR(other.st_mode) &&
	     major(other.st_rdev) == 1 && minor(other.st_rdev) == 3 && probe_lstat("block", &other) == 0 && S_ISBLK(other.st_mode) &&
	     major(other.st_rdev) == 8 && minor(other.st_rdev) == 1 && probe_lstat("wide", &other) == 0 &&
	     major(other.st_rdev) == 259 && minor(other.st_rdev) == 300;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && readlink("abs", target, sizeof target) == 9 && !memcmp(target, "/file.txt", 9) &&
	     readlink("bad-target", target, sizeof target) == 5 && !memcmp(target, "bad-\377", 5) &&
	     readlink("dir/sub/up", target, sizeof target) == 14;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && fails(open("deep-0", O_RDONLY), ELOOP) && (fd = open("deep-1", O_RDONLY)) >= 0 && close(fd) == 0 &&
	     fails(open("loop-a", O_RDONLY), ELOOP) && fails(open("self", O_RDONLY), ELOOP) &&
	     fails(open("rel", O_RDONLY | O_NOFOLLOW), ELOOP) && fails(open("dangling", O_RDONLY), ENOENT) &&
	     fails(open("abs", O_RDONLY), ENOENT);
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && (fd = open("sub-dir/inner.txt", O_RDONLY)) >= 0 && read(fd, target, sizeof target) == 11 &&
	     !memcmp(target, "inner file\n", 11) && close(fd) == 0;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && listed_as(".", "rel", DT_LNK) && listed_as(".", "dir", DT_DIR) && listed_as(".", "file.txt", DT_REG) &&
	     (listed_as(".", "fifo", DT_FIFO) || on_goos() && listed_as(".", "fifo", DT_UNKNOWN));
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	ok = ok && fails(symlink("file.txt", "new"), EROFS) && fails(link("file.txt", "new"), EROFS) &&
	     fails(link("file.txt", "/tmp/ext4-links"), EXDEV) && fails(unlink("rel"), EROFS) &&
	     fails(set_times("rel", 5000, AT_SYMLINK_NOFOLLOW), EROFS) && probe_stat("file.txt", &other) == 0 &&
	     other.st_mtime == 1767225600;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	/* A rename between two filesystems is EXDEV, either way round. */
	snprintf(moved, sizeof moved, "%s/moved", base);
	ok = ok && (fd = open("/tmp/ext4-links-file", O_CREAT | O_WRONLY, 0644)) >= 0 && close(fd) == 0 &&
	     fails(rename("/tmp/ext4-links-file", moved), EXDEV) && fails(rename("file.txt", "/tmp/moved"), EXDEV) &&
	     fails(syscall(SYS_renameat, AT_FDCWD, "/tmp/ext4-links-file", AT_FDCWD, "file.txt"), EXDEV) &&
	     unlink("/tmp/ext4-links-file") == 0;
	     if (!ok && !failed_line)
	     	failed_line = __LINE__;
	if (failed_line)
		printf("%s failed at line %d\n", "ext4 links", failed_line);
	return report("ext4 links", ok);
}

/* Returns how many of its checks failed. */
static int scratch_checks(const char *self)
{
	int read_only_image = on_goos();
	char cwd[64];
	int failed;

	errno = 0;
	if (!enter_scratch() ||
	    !fails(make_directory(AT_FDCWD, scratch), EEXIST) ||
	    !fails(chdir(self), ENOTDIR) ||
	    !getcwd(cwd, sizeof cwd) || strcmp(cwd, scratch) ||
	    getcwd(cwd, 4) || !fails(-1, ERANGE))
		return report("scratch directory", 0);
	failed = report("files", data_ok());
	failed += report("status", status_ok(self, read_only_image));
	failed += report("statx", extended_status_ok(strict_kernel()));
	failed += report("positions", positions_ok());
	failed += report("stdio", stdio_ok());
	failed += report("listing", listing_ok());
	failed += report("vectors", vectors_ok(read_only_image));
	failed += report("descriptors", descriptors_ok());
	failed += report("names", names_ok(read_only_image));
	if (!leave_scratch())
		failed += report("scratch cleanup", 0);
	return failed;
}

/* Pointers no process can use: null, a noncanonical address, and an address
 * in the kernel half. */
static void *const unusable[] = {
	NULL, (void *)0x8000000000000000ULL, (void *)0xffff800000000000ULL,
};

/* A reference run under user-mode emulation leaves out nanosleep: the
 * emulator sleeps on whatever the bad pointer holds instead of refusing it. */
static int bad_pointers(int fd, int dirfd, int goos)
{
	struct extended_status wide;
	struct stat status;
	struct rlimit limit;
	int random = random_source();

	for (int index = 0; index < 3; index++) {
		void *bad = unusable[index];

		errno = 0;
		if (!fails(read(fd, bad, 16), EFAULT) ||
		    !fails(write(fd, bad, 16), EFAULT) ||
		    !fails(readv(fd, bad, 1), EFAULT) ||
		    !fails(writev(fd, bad, 1), EFAULT) ||
		    !fails(open(bad, O_RDONLY), EFAULT) ||
		    !fails(syscall(SYS_stat, bad, &status), EFAULT) ||
		    !fails(syscall(SYS_stat, "/", bad), EFAULT) ||
		    !fails(syscall(SYS_fstat, fd, bad), EFAULT) ||
		    !fails(syscall(SYS_getcwd, bad, 64), EFAULT) ||
		    !fails(syscall(SYS_uname, bad), EFAULT) ||
		    !fails(syscall(SYS_clock_gettime, CLOCK_MONOTONIC, bad), EFAULT) ||
		    (goos && !fails(syscall(SYS_nanosleep, bad, 0), EFAULT)) ||
		    !fails(syscall(SYS_arch_prctl, 0x1003, bad), EFAULT) ||
		    lseek(dirfd, 0, SEEK_SET) != 0 ||
		    !fails(syscall(SYS_getdents64, dirfd, bad, 256), EFAULT) ||
		    !fails(chdir(bad), EFAULT) || !fails(unlink(bad), EFAULT) ||
		    !fails(rename(bad, "x"), EFAULT) || !fails(rename("data", bad), EFAULT) ||
		    !fails(make_directory(AT_FDCWD, bad), EFAULT) ||
		    !fails(pread(fd, bad, 16, 0), EFAULT) ||
		    !fails(pwrite(fd, bad, 16, 0), EFAULT) ||
		    !fails(extended(AT_FDCWD, bad, 0, EXTENDED_BASIC, &wide), EFAULT) ||
		    !fails(extended(AT_FDCWD, "/", 0, EXTENDED_BASIC, bad), EFAULT) ||
		    (random == 1 && !fails(getrandom(bad, 16, 0), EFAULT)))
			return 0;
		/* A null action or set means "leave it", so only the other two
		 * pointers are bad for the signal calls. */
		if (bad && (!fails(syscall(SYS_rt_sigaction, 10, bad, NULL, SET_SIZE), EFAULT) ||
			    !fails(syscall(SYS_rt_sigaction, 10, NULL, bad, SET_SIZE), EFAULT) ||
			    !fails(syscall(SYS_rt_sigprocmask, SIG_BLOCK, bad, NULL, SET_SIZE), EFAULT) ||
			    !fails(syscall(SYS_rt_sigprocmask, SIG_BLOCK, NULL, bad, SET_SIZE), EFAULT)))
			return 0;
		/* A null old-limit pointer means "do not report", so only the
		 * other two are bad here. */
		if (bad && !fails(syscall(SYS_prlimit64, 0, RLIMIT_NOFILE, 0, bad), EFAULT))
			return 0;
	}
	(void)limit;
	return 1;
}

/* A buffer that runs off the end of a mapping. Linux moves the bytes before
 * the fault and reports them; an emulator that checks the whole range first
 * reports EFAULT, and a run that is not strict accepts that too. */
static int short_or_fault(long result, long moved, int strict)
{
	int fault = result == -1 && errno == EFAULT;

	errno = 0;
	return result == moved || (!strict && fault);
}

static int mapping_edges(int fd, int strict)
{
	struct stat *straddling;
	char *region = mmap(NULL, 8192, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	char *edge;

	if (region == MAP_FAILED || munmap(region + 4096, 4096) != 0)
		return 0;
	edge = region + 4096 - 8;
	memset(edge, 'e', 8);
	errno = 0;
	if (lseek(fd, 0, SEEK_SET) != 0 || !short_or_fault(write(fd, edge, 16), 8, strict) ||
	    lseek(fd, 0, SEEK_SET) != 0 || !short_or_fault(read(fd, edge, 16), 8, strict) ||
	    !short_or_fault(pwrite(fd, edge, 16, 0), 8, strict) ||
	    !short_or_fault(pread(fd, edge, 16, 0), 8, strict))
		return 0;
	/* The longest possible lengths. A length that carries the address past
	 * the user half is refused before a byte moves. A run under user-mode
	 * emulation skips these: the emulator walks the whole range before it
	 * answers. */
	if (strict && (!fails(write(fd, edge, (size_t)-1), EFAULT) ||
		       !fails(read(fd, edge, (size_t)-1), EFAULT) ||
		       !fails(pwrite(fd, edge, (size_t)-1, 0), EFAULT) ||
		       mmap(NULL, (size_t)-1, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) != MAP_FAILED ||
		       !fails(-1, ENOMEM)))
		return 0;
	/* A path with no terminator before the mapping ends, and a stat
	 * buffer that straddles the end. */
	memset(edge, 'p', 8);
	straddling = (struct stat *)(region + 4096 - 64);
	if (!fails(open(edge, O_RDONLY), EFAULT) ||
	    !fails(syscall(SYS_stat, "/", straddling), EFAULT))
		return 0;
	/* Lengths and addresses no mapping call can take. */
	if (mmap(NULL, 0, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) != MAP_FAILED ||
	    !fails(-1, EINVAL) ||
	    !fails(munmap(region, 0), EINVAL) ||
	    !fails(munmap(region + 1, 4096), EINVAL) ||
	    !fails(syscall(SYS_mprotect, region + 1, 4096, PROT_READ), EINVAL) ||
	    !fails(mprotect(region, 8192, PROT_READ), ENOMEM))
		return 0;
	return munmap(region, 4096) == 0;
}

/* Transfers longer than one call moves. The program loops, as POSIX asks. */
static int long_transfers(int fd)
{
	static unsigned char sent[100000], received[100000];
	size_t done = 0;
	long moved;

	for (size_t index = 0; index < sizeof sent; index++)
		sent[index] = (unsigned char)(index * 31 + 7);
	if (lseek(fd, 0, SEEK_SET) != 0)
		return 0;
	while (done < sizeof sent && (moved = write(fd, sent + done, sizeof sent - done)) > 0)
		done += moved;
	if (done != sizeof sent || lseek(fd, 0, SEEK_SET) != 0)
		return 0;
	done = 0;
	while (done < sizeof received && (moved = read(fd, received + done, sizeof received - done)) > 0)
		done += moved;
	return done == sizeof received && !memcmp(sent, received, sizeof sent) &&
	       read(fd, received, 1) == 0;
}

static int stale_descriptors(int fd, int dirfd)
{
	struct extended_status wide;
	struct winsize window;
	struct stat status;
	char byte;

	if (close(fd) != 0 || close(dirfd) != 0)
		return 0;
	errno = 0;
	return fails(read(fd, &byte, 1), EBADF) && fails(write(fd, &byte, 1), EBADF) &&
	       fails(lseek(fd, 0, SEEK_SET), EBADF) &&
	       fails(syscall(SYS_fstat, fd, &status), EBADF) &&
	       fails(syscall(SYS_getdents64, dirfd, &status, sizeof status), EBADF) &&
	       fails(dup(fd), EBADF) && fails(fcntl(fd, F_GETFL), EBADF) &&
	       fails(ioctl(fd, TIOCGWINSZ, &window), EBADF) &&
	       fails(syscall(SYS_newfstatat, dirfd, "data", &status, 0), EBADF) &&
	       fails(pread(fd, &byte, 1, 0), EBADF) && fails(pwrite(fd, &byte, 1, 0), EBADF) &&
	       fails(extended(fd, "", AT_EMPTY_PATH, EXTENDED_BASIC, &wide), EBADF) &&
	       fails(openat(dirfd, "data", O_RDONLY), EBADF);
}

/* GoOS only. Anonymous memory is never executable: a mapping cannot ask for
 * it and an existing mapping cannot gain it. Linux allows both. */
static int no_executable_memory(void)
{
	char *page = mmap(NULL, 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	int ok = page != MAP_FAILED &&
		 mmap(NULL, 4096, PROT_READ | PROT_EXEC, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) == MAP_FAILED &&
		 mmap(NULL, 4096, PROT_READ | PROT_WRITE | PROT_EXEC, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) == MAP_FAILED &&
		 mprotect(page, 4096, PROT_READ | PROT_EXEC) == -1 &&
		 mprotect(page, 4096, PROT_READ | PROT_WRITE | PROT_EXEC) == -1;

	errno = 0;
	return ok && munmap(page, 4096) == 0;
}

/* O_NONBLOCK changes nothing for a regular file, as on Linux, and F_GETFL
 * reports it. */
static int nonblocking_open(void)
{
	int fd = open("data", O_RDONLY | O_NONBLOCK);
	int flags = fd < 0 ? -1 : fcntl(fd, F_GETFL);
	char byte;
	int ok = fd >= 0 && flags >= 0 && (flags & O_NONBLOCK) && read(fd, &byte, 1) == 1 &&
		 fcntl(fd, F_SETFL, 0) == 0 && !(fcntl(fd, F_GETFL) & O_NONBLOCK);

	if (fd >= 0)
		close(fd);
	return ok;
}

static int hostile(void)
{
	int goos = on_goos(), strict = strict_kernel();
	int failed, fd, dirfd;
	char byte;

	if (!enter_scratch())
		return report("scratch directory", 0);
	fd = open("data", O_RDWR | O_CREAT | O_TRUNC, 0644);
	dirfd = open(".", O_RDONLY | O_DIRECTORY);
	if (fd != 3 || dirfd != 4 || write(fd, "0123456789abcdef", 16) != 16 ||
	    lseek(fd, 0, SEEK_SET) != 0)
		return report("scratch file", 0);
	failed = report("bad pointers", bad_pointers(fd, dirfd, strict));
	failed += report("mapping edges", mapping_edges(fd, strict));
	failed += report("long transfers", long_transfers(fd));
	errno = 0;
	failed += report("arguments",
			 read(fd, NULL, 0) == 0 && write(fd, NULL, 0) == 0 &&
			 fails(lseek(fd, 0, 99), EINVAL) &&
			 fails(syscall(9999), ENOSYS) &&
			 fails(syscall(SYS_getdents64, fd, &byte, 256), ENOTDIR) &&
			 fails(lseek(1, 0, SEEK_SET), ESPIPE) &&
			 (!goos || fails(open("data", O_RDONLY | O_DIRECT), EOPNOTSUPP)) &&
			 nonblocking_open() &&
			 (!goos || no_executable_memory()));
	failed += report("stale descriptors", stale_descriptors(fd, dirfd));
	if (unlink("data") != 0 || !leave_scratch())
		failed += report("scratch cleanup", 0);
	if (!failed)
		puts("hostile ok");
	return failed;
}

/* GoOS only. RLIMIT_NOFILE starts at 1024 soft and 4096 hard. The probe
 * lowers the soft limit to 64, fills the table to it, and raises it again;
 * the page quota holds a fixed number of pages. Both must refuse the call
 * that overruns them, and both must work again once something is
 * released. */
static int exhaust(void)
{
	enum { chunk = 1 << 20, most = 128 };
	static char *mapped[most];
	struct rlimit files, narrow, raised;
	int count = 0, chunks = 0, fd;
	char *small;

	if (getrlimit(RLIMIT_NOFILE, &files) != 0 || files.rlim_cur != 1024 || files.rlim_max != 4096)
		return report("descriptor limits", 0);
	narrow = files;
	narrow.rlim_cur = 64;
	raised = files;
	raised.rlim_max = files.rlim_max + 1;
	if (!fails(syscall(SYS_prlimit64, 0, RLIMIT_NOFILE, &raised, NULL), EPERM) ||
	    syscall(SYS_prlimit64, 0, RLIMIT_NOFILE, &narrow, NULL) != 0)
		return report("descriptor limits", 0);
	errno = 0;
	while ((fd = open(IMAGE, O_RDONLY)) >= 0)
		count++;
	if (errno != EMFILE || count != 61 || !fails(dup(0), EMFILE) ||
	    !fails(open("/tmp", O_RDONLY | O_DIRECTORY), EMFILE) || !fails(dup2(0, 1000), EBADF))
		return report("descriptor table", 0);
	for (fd = 3; fd < 64; fd++)
		if (close(fd) != 0)
			return report("descriptor table", 0);
	if (open(IMAGE, O_RDONLY) != 3 || close(3) != 0)
		return report("descriptor table", 0);
	/* Back at the default, a descriptor far past the first page works. */
	if (syscall(SYS_prlimit64, 0, RLIMIT_NOFILE, &files, NULL) != 0 ||
	    dup2(0, 1000) != 1000 || fcntl(1000, F_DUPFD, 1000) != 1001 ||
	    close(1001) != 0 || close(1000) != 0)
		return report("descriptor table", 0);
	puts("descriptor table ok");

	/* Every mapped page is touched, so the quota is what runs out. */
	while (chunks < most) {
		char *memory = mmap(NULL, chunk, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);

		if (memory == MAP_FAILED)
			break;
		memset(memory, 0x77, chunk);
		mapped[chunks++] = memory;
	}
	if (chunks == most || chunks < 8 || errno != ENOMEM || malloc(chunk) != NULL)
		return report("page quota", 0);
	for (int index = 0; index < chunks; index++)
		if (munmap(mapped[index], chunk) != 0)
			return report("page quota", 0);
	small = malloc(chunk);
	if (!small)
		return report("page quota", 0);
	memset(small, 1, chunk);
	free(small);
	printf("page quota ok: %d MiB mapped before ENOMEM\n", chunks);
	puts("exhaust ok");
	return 0;
}

/* GoOS only. A native GoOS program enters the kernel with int $0x80. A
 * Linux process that tries it must get the same refusal for every call
 * number and must not have run any of them: several of those numbers would
 * end the process or write to the console if the gate were open. */
static int isolation(void)
{
	long refusal = 0;
	char byte;

	for (long number = 0; number < 128; number++) {
		long result;

		__asm__ volatile("int $0x80"
				 : "=a"(result)
				 : "a"(number), "D"(1L), "S"(0L), "d"(0L)
				 : "rcx", "r11", "memory");
		if (number == 0)
			refusal = result;
		if (result != refusal || result == 0)
			return report("native gate", 0);
	}
	puts("native gate ok");
	/* A native handle is a generation and an index. No such number is a
	 * Linux descriptor. */
	errno = 0;
	if (!fails(syscall(SYS_read, 0x100000001UL, &byte, 1), EBADF) ||
	    !fails(syscall(SYS_write, 0x100000002UL, &byte, 1), EBADF) ||
	    !fails(syscall(SYS_close, 0x100000003UL), EBADF))
		return report("handle guesses", 0);
	puts("handle guesses ok");
	puts("isolation ok");
	return 0;
}

/* GoOS only. A Linux process holds no port authority, so the instruction
 * faults and the kernel ends the process before the line below. */
static int port_io(void)
{
	puts("port-io: writing to an I/O port");
	fflush(stdout);
	__asm__ volatile("outb %%al, $0x80" : : "a"(0));
	puts("port-io survived");
	return 1;
}

/* Two instances run at once in one pipeline. Each keeps a working
 * directory, an open file, a TLS value, and heap data of its own, sleeps so
 * that the other runs in between, and checks that nothing changed. */
static int pair(const char *name, int drain)
{
	char cwd[64], back[16], line[128];
	size_t length = strlen(name);
	char *heap = malloc(4096);
	int fd, ok;

	if (!heap || length == 0 || length >= sizeof back || !enter_scratch())
		return report("pair setup", 0);
	fd = open("mine", O_RDWR | O_CREAT | O_TRUNC, 0644);
	tls_data = (int)getpid();
	memset(heap, name[0], 4096);
	ok = fd == 3 && write(fd, name, length) == (ssize_t)length;
	for (int round = 0; round < 5 && ok; round++) {
		struct timespec nap = {0, 30000000};

		nanosleep(&nap, NULL);
		ok = getcwd(cwd, sizeof cwd) && !strcmp(cwd, scratch) &&
		     lseek(fd, 0, SEEK_SET) == 0 &&
		     read(fd, back, sizeof back) == (ssize_t)length &&
		     !memcmp(back, name, length) &&
		     tls_data == (int)getpid() && heap[4095] == name[0];
	}
	ok = ok && close(fd) == 0 && unlink("mine") == 0 && leave_scratch();
	printf("pair %s %s pid %d\n", name, ok ? "ok" : "failed", (int)getpid());
	fflush(stdout);
	/* The last stage passes on what the stage before it printed. */
	while (drain && fgets(line, sizeof line, stdin))
		fputs(line, stdout);
	return !ok;
}

/* Each call keeps a page of stack and hands its address on, so no compiler
 * can turn the recursion into a loop. The stack reservation is 8 MiB with a
 * guard below it; the touch that reaches the guard ends the process. */
__attribute__((noinline)) static int descend(volatile char *above)
{
	volatile char frame[4096];

	frame[0] = above ? above[0] + 1 : 1;
	return descend(frame) + frame[0];
}

static int stack_overflow(void)
{
	puts("stack-overflow: recursing");
	fflush(stdout);
	printf("stack-overflow survived: %d\n", descend(NULL));
	return 1;
}

static long long monotonic(void)
{
	struct timespec now;

	clock_gettime(CLOCK_MONOTONIC, &now);
	return now.tv_sec * 1000000000LL + now.tv_nsec;
}

/* Times four calls and prints nanoseconds per call on standard error, so
 * standard output is free to be the stream under test. */
static int bench(void)
{
	enum { calls = 20000, writes = 2000, reads = 2000 };
	static char block[4096];
	struct timespec sample;
	long long began;
	int fd;

	began = monotonic();
	for (int index = 0; index < calls; index++)
		syscall(SYS_getpid);
	fprintf(stderr, "linux-bench getpid %lld ns/call\n", (monotonic() - began) / calls);

	began = monotonic();
	for (int index = 0; index < calls; index++)
		syscall(SYS_clock_gettime, CLOCK_MONOTONIC, &sample);
	fprintf(stderr, "linux-bench clock_gettime %lld ns/call\n", (monotonic() - began) / calls);

	memset(block, '.', 63);
	block[63] = '\n';
	began = monotonic();
	for (int index = 0; index < writes; index++)
		if (write(1, block, 64) != 64)
			return 1;
	fprintf(stderr, "linux-bench stdout-write-64 %lld ns/call\n", (monotonic() - began) / writes);

	fd = open(IMAGE, O_RDONLY);
	if (fd < 0)
		return 1;
	began = monotonic();
	for (int index = 0; index < reads; index++)
		if (read(fd, block, sizeof block) <= 0 && lseek(fd, 0, SEEK_SET) != 0)
			return 1;
	fprintf(stderr, "linux-bench vfs-read-4k %lld ns/call\n", (monotonic() - began) / reads);
	return close(fd) != 0;
}

static int session_loss(void)
{
	char byte;
	int fd;

	while (read(0, &byte, 1) > 0)
		;
	errno = 0;
	fd = open(IMAGE, O_RDONLY);
	if (fd == -1 && errno == EIO)
		puts("session lost: EIO");
	else
		printf("session kept: fd=%d errno=%d\n", fd, errno);
	return 0;
}

static int session_timeout(void)
{
	int fd;

	errno = 0;
	fd = open("/tmp/.validation-vfs-stall", O_RDONLY);
	if (fd != -1 || errno != ETIMEDOUT) {
		printf("stalled open: fd=%d errno=%d\n", fd, errno);
		return 1;
	}
	errno = 0;
	fd = open(IMAGE, O_RDONLY);
	if (fd != -1 || errno != EIO) {
		printf("open after timeout: fd=%d errno=%d\n", fd, errno);
		return 1;
	}
	puts("session timeout: ETIMEDOUT, then EIO");
	return 0;
}

static int late_allocate(void)
{
	const char *path = "/home/demo/.validation-late-allocate";
	int fd, expected, i;

	unlink(path);
	expected = open("/dev/null", O_RDONLY);
	if (expected < 0 || close(expected) != 0)
		return 1;
	for (i = 0; i < 3; i++) {
		errno = 0;
		fd = open(path, O_CREAT | O_RDWR, 0600);
		if (fd != -1 || errno != EMFILE) {
			printf("late allocate %d: fd=%d errno=%d\n", i, fd, errno);
			if (fd >= 0) close(fd);
			return 1;
		}
		fd = open("/dev/null", O_RDONLY);
		if (fd != expected || close(fd) != 0) {
			printf("late allocate fd reuse: fd=%d expected=%d errno=%d\n", fd, expected, errno);
			return 1;
		}
	}
	if (unlink(path) != 0)
		return 1;
	puts("late allocate: EMFILE and fd reuse 3 times");
	return 0;
}

/* dir-cleanup fills the bounded directory table, then repeats directory
 * opens that fail after the VFS already returned a live handle. Every failed
 * open must close that handle; a fresh open and the caller's later unmount
 * then work instead of meeting an exhausted table or a held mount. */
static int dir_cleanup(const char *base)
{
	int held[32], fd, i;
	char path[400];

	if (snprintf(path, sizeof path, "%s/after", base) >= (int)sizeof path)
		return 1;
	for (i = 0; i < (int)(sizeof held / sizeof held[0]); i++) {
		held[i] = open(base, O_RDONLY | O_DIRECTORY);
		if (held[i] < 0) {
			printf("dir cleanup open %d: errno=%d\n", i, errno);
			return 1;
		}
	}
	for (i = 0; i < 260; i++) {
		errno = 0;
		fd = open(base, O_RDONLY | O_DIRECTORY);
		if (fd != -1 || errno != ENFILE) {
			printf("dir cleanup exhausted %d: fd=%d errno=%d\n", i, fd, errno);
			if (fd >= 0)
				close(fd);
			return 1;
		}
	}
	for (i = 0; i < (int)(sizeof held / sizeof held[0]); i++) {
		if (close(held[i]) != 0)
			return 1;
	}
	fd = open(base, O_RDONLY | O_DIRECTORY);
	if (fd < 0 || close(fd) != 0) {
		printf("dir cleanup reopen: fd=%d errno=%d\n", fd, errno);
		return 1;
	}
	fd = open(path, O_CREAT | O_RDWR, 0644);
	if (fd < 0 || close(fd) != 0 || unlink(path) != 0) {
		printf("dir cleanup file: fd=%d errno=%d\n", fd, errno);
		return 1;
	}
	puts("dir cleanup: ENFILE released handles, reopened and unmountable");
	return 0;
}

static int open_timeout(int create)
{
	const char *path = create ? "/home/demo/.validation-open-create" : "/home/demo/.validation-open-existing";
	const char *kind = create ? "created" : "existing";
	char byte;
	int fd;

	unlink(path);
	if (!create) {
		fd = open(path, O_WRONLY | O_CREAT | O_EXCL, 0600);
		if (fd < 0 || close(fd) != 0) {
			printf("open timeout %s setup failed: errno=%d\n", kind, errno);
			return 1;
		}
	}
	errno = 0;
	fd = open(path, create ? O_RDWR | O_CREAT | O_EXCL : O_RDONLY, 0600);
	if (fd != -1 || errno != ETIMEDOUT) {
		printf("open timeout %s: fd=%d errno=%d\n", kind, fd, errno);
		return 1;
	}
	errno = 0;
	fd = open(IMAGE, O_RDONLY);
	if (fd != -1 || errno != EIO) {
		printf("open timeout %s retry: fd=%d errno=%d\n", kind, fd, errno);
		return 1;
	}
	printf("open timeout %s: ETIMEDOUT then EIO, waiting\n", kind);
	fflush(stdout);
	if (read(0, &byte, 1) != 1)
		return 1;
	printf("open timeout %s: done\n", kind);
	return 0;
}

/*
 * open-kill: a child's open reaches the validation VFS, which withholds the
 * reply. After the boot test sees that, a newline lets this process kill the
 * child. The parent stays alive in the same family: the kernel must fail and
 * close the family session when it delivers the child's exit, and the VFS
 * must release the child's open object while the parent still runs.
 */
static int open_kill(void)
{
	const char *path = "/home/demo/.validation-open-kill";
	char byte;
	int fd, status = 0;
	pid_t child;

	unlink(path);
	fd = open(path, O_WRONLY | O_CREAT | O_EXCL, 0600);
	if (fd < 0 || close(fd) != 0) {
		printf("open kill setup failed: errno=%d\n", errno);
		return 1;
	}
	fflush(stdout);
	child = fork();
	if (child < 0)
		return 1;
	if (child == 0) {
		fd = open(path, O_RDONLY);
		printf("open kill child returned: fd=%d errno=%d\n", fd, errno);
		_exit(1);
	}
	if (read(0, &byte, 1) != 1 || kill(child, SIGKILL) != 0 || waitpid(child, &status, 0) != child ||
	    !WIFSIGNALED(status) || WTERMSIG(status) != SIGKILL) {
		printf("open kill: child status=%#x errno=%d\n", status, errno);
		return 1;
	}
	errno = 0;
	fd = open(IMAGE, O_RDONLY);
	if (fd != -1 || errno != EIO) {
		printf("open kill retry: fd=%d errno=%d\n", fd, errno);
		return 1;
	}
	puts("open kill: SIGKILL, then EIO, waiting");
	fflush(stdout);
	if (read(0, &byte, 1) != 1)
		return 1;
	puts("open kill: done");
	return 0;
}

static void exec_handler(int signal)
{
	(void)signal;
}

static int after_exec(int argc, char **argv)
{
	struct sigaction action;
	sigset_t mask;
	char cwd[32];
	char byte;
	int kept, closed;

	if (argc != 5 || strcmp(argv[1], "after-exec"))
		return 1;
	kept = atoi(argv[3]);
	closed = atoi(argv[4]);
	memset(&action, 0, sizeof action);
	if (getpid() != atoi(argv[2]) || !getcwd(cwd, sizeof cwd) || strcmp(cwd, "/tmp") ||
		!getenv("EXEC_VALUE") || strcmp(getenv("EXEC_VALUE"), "raw") ||
		read(kept, &byte, 1) != 1 || byte != 'E' ||
		fcntl(closed, F_GETFD) != -1 || errno != EBADF ||
		sigaction(SIGUSR1, NULL, &action) || action.sa_handler != SIG_DFL)
		return 1;
	if (sigaction(SIGUSR2, NULL, &action) || action.sa_handler != SIG_IGN ||
		sigprocmask(SIG_SETMASK, NULL, &mask) || !sigismember(&mask, SIGTERM))
		return 1;
	/* The new image starts from the initial x87 and SSE state. */
	{
		unsigned int mxcsr;
		unsigned short fcw;

		__asm__ volatile("stmxcsr %0\n\tfnstcw %1" : "=m"(mxcsr), "=m"(fcw));
		if (mxcsr != 0x1f80 || fcw != 0x037f)
			return 1;
	}
	printf("exec ok pid %d\n", getpid());
	return 0;
}

static int exec_test(void)
{
	struct sigaction action;
	sigset_t mask;
	char pid[24], kept_text[24], closed_text[24];
	char byte;
	int kept, closed;
	char *arguments[] = {IMAGE, "after-exec", pid, kept_text, closed_text, NULL};
	char *environment[] = {"EXEC_VALUE=raw", "without-equals", NULL};

	kept = open(IMAGE, O_RDONLY);
	closed = open(IMAGE, O_RDONLY);
	if (kept < 0 || closed < 0 || read(kept, &byte, 1) != 1 || byte != 0x7f ||
		fcntl(closed, F_SETFD, FD_CLOEXEC) != 0 || chdir("/tmp") != 0)
		return 1;
	memset(&action, 0, sizeof action);
	action.sa_handler = exec_handler;
	sigemptyset(&action.sa_mask);
	if (sigaction(SIGUSR1, &action, NULL) != 0)
		return 1;
	action.sa_handler = SIG_IGN;
	if (sigaction(SIGUSR2, &action, NULL) != 0)
		return 1;
	sigemptyset(&mask);
	sigaddset(&mask, SIGTERM);
	if (sigprocmask(SIG_BLOCK, &mask, NULL) != 0)
		return 1;
	snprintf(pid, sizeof pid, "%d", getpid());
	snprintf(kept_text, sizeof kept_text, "%d", kept);
	snprintf(closed_text, sizeof closed_text, "%d", closed);
	/* A changed MXCSR and x87 control word must not reach the new image. */
	{
		unsigned int mxcsr = 0xbf80;
		unsigned short fcw = 0x007f;

		__asm__ volatile("ldmxcsr %0\n\tfldcw %1" : : "m"(mxcsr), "m"(fcw));
	}
	execve(IMAGE, arguments, environment);
	printf("exec failed: errno=%d\n", errno);
	return 1;
}

static int fork_global = 1;

/* The child changes a global, a heap block, and a stack variable, then reads
 * one byte through an inherited descriptor. The parent must still see its own
 * values and must find the shared file position moved. Nothing reaps the
 * child yet, so the parent watches the position instead of waiting. */
static int fork_test(void)
{
	struct timespec nap = {0, 10 * 1000 * 1000};
	volatile int local = 1;
	char *heap = malloc(16);
	pid_t parent = getpid(), child;
	char byte;
	int fd, tries;

	fd = open(IMAGE, O_RDONLY);
	if (fd < 0 || !heap)
		return 1;
	strcpy(heap, "parent");
	fflush(stdout);
	child = fork();
	if (child < 0) {
		printf("fork failed: errno=%d\n", errno);
		return 1;
	}
	if (child == 0) {
		fork_global = 2;
		local = 2;
		strcpy(heap, "child");
		if (getpid() == parent || getppid() != parent || fork_global != 2 || local != 2)
			_exit(1);
		printf("fork child ok\n");
		fflush(stdout);
		if (read(fd, &byte, 1) != 1 || byte != 0x7f)
			_exit(1);
		_exit(0);
	}
	for (tries = 0; tries < 500 && lseek(fd, 0, SEEK_CUR) != 1; tries++)
		nanosleep(&nap, NULL);
	if (child == parent || fork_global != 1 || local != 1 || strcmp(heap, "parent") ||
	    read(fd, &byte, 1) != 1 || byte != 'E') {
		printf("fork parent failed\n");
		return 1;
	}
	printf("fork parent ok\n");
	return 0;
}

/* A vfork child reads one byte through the shared descriptor and exits. The
 * parent resumes only after that exit, so the position has already moved
 * when vfork returns. A clone with SIGCHLD alone is a fork; the parent
 * watches the position as fork_test does. GoOS refuses a thread with no
 * stack of its own; Linux would create one on the caller's stack, so that
 * check runs on GoOS only. */
static int vfork_test(void)
{
	struct timespec nap = {0, 10 * 1000 * 1000};
	char byte;
	long child;
	int fd, tries;

	fd = open(IMAGE, O_RDONLY);
	if (fd < 0)
		return 1;
	fflush(stdout);
	child = vfork();
	if (child == 0) {
		if (read(fd, &byte, 1) != 1)
			_exit(1);
		_exit(0);
	}
	if (child < 0 || lseek(fd, 0, SEEK_CUR) != 1) {
		printf("vfork failed: child=%ld errno=%d\n", child, errno);
		return 1;
	}
	printf("vfork ok\n");
	fflush(stdout);
	child = syscall(SYS_clone, SIGCHLD, 0, 0, 0, 0);
	if (child == 0) {
		if (getppid() == getpid() || read(fd, &byte, 1) != 1)
			_exit(1);
		_exit(0);
	}
	for (tries = 0; child > 0 && tries < 500 && lseek(fd, 0, SEEK_CUR) != 2; tries++)
		nanosleep(&nap, NULL);
	if (child < 0 || lseek(fd, 0, SEEK_CUR) != 2) {
		printf("clone failed: child=%ld errno=%d\n", child, errno);
		return 1;
	}
	if (on_goos() && !fails(syscall(SYS_clone, CLONE_VM | CLONE_FS | CLONE_FILES | CLONE_SIGHAND | CLONE_THREAD, 0, 0, 0, 0), EINVAL)) {
		printf("clone accepted a thread\n");
		return 1;
	}
	printf("clone ok\n");
	return 0;
}

/* The child forks a grandchild and exits at once. The grandchild waits until
 * PID 1 is its parent, says so, and moves the shared file position. The
 * probe watches that position, as fork_test does. */
static int orphan_test(void)
{
	struct timespec nap = {0, 10 * 1000 * 1000};
	char byte;
	pid_t child;
	int fd, tries;

	fd = open(IMAGE, O_RDONLY);
	if (fd < 0)
		return 1;
	fflush(stdout);
	child = fork();
	if (child == 0) {
		pid_t middle = getpid();

		if (fork() != 0)
			_exit(0);
		for (tries = 0; tries < 500 && getppid() == middle; tries++)
			nanosleep(&nap, NULL);
		if (getppid() != 1)
			printf("orphan failed: ppid=%d\n", getppid());
		else
			printf("orphan ok\n");
		fflush(stdout);
		if (read(fd, &byte, 1) != 1)
			_exit(1);
		_exit(0);
	}
	for (tries = 0; child > 0 && tries < 700 && lseek(fd, 0, SEEK_CUR) != 1; tries++)
		nanosleep(&nap, NULL);
	return child > 0 && lseek(fd, 0, SEEK_CUR) == 1 ? 0 : 1;
}

static int wait_fail(const char *step)
{
	printf("wait failed: %s errno=%d\n", step, errno);
	return 1;
}

/* wait4 on no child, on a running child with WNOHANG, on an exact PID that is
 * still running, on a child already reaped, on a process that is no child,
 * and on any child for one normal exit and one SIGSEGV. */
static int wait_test(void)
{
	struct timespec nap = {0, 50 * 1000 * 1000};
	struct rusage usage;
	pid_t first, second, crashed, got;
	int status, index, seen = 0;

	fflush(stdout);
	if (!fails(wait4(-1, &status, 0, NULL), ECHILD) || !fails(wait4(-1, &status, WNOHANG, NULL), ECHILD))
		return wait_fail("no children");
	if (!fails(wait4(-1, &status, 4, NULL), EINVAL))
		return wait_fail("options");
	first = fork();
	if (first == 0) {
		nanosleep(&nap, NULL);
		_exit(7);
	}
	if (first < 0 || wait4(first, &status, WNOHANG, NULL) != 0)
		return wait_fail("WNOHANG on a running child");
	memset(&usage, 0xff, sizeof usage);
	if (wait4(first, &status, 0, &usage) != first || !WIFEXITED(status) || WEXITSTATUS(status) != 7 ||
	    usage.ru_utime.tv_usec < 0 || usage.ru_utime.tv_usec >= 1000000)
		return wait_fail("exact child");
	if (!fails(wait4(first, &status, 0, NULL), ECHILD))
		return wait_fail("second wait");
	if (!fails(wait4(getppid(), &status, WNOHANG, NULL), ECHILD))
		return wait_fail("parent is no child");
	second = fork();
	if (second == 0)
		_exit(3);
	crashed = fork();
	if (crashed == 0) {
		*(volatile int *)0 = 1;
		_exit(0);
	}
	if (second < 0 || crashed < 0)
		return wait_fail("fork");
	for (index = 0; index < 2; index++) {
		got = wait4(-1, &status, 0, NULL);
		if (got == second && WIFEXITED(status) && WEXITSTATUS(status) == 3)
			seen |= 1;
		else if (got == crashed && WIFSIGNALED(status) && WTERMSIG(status) == SIGSEGV)
			seen |= 2;
	}
	if (seen != 3 || !fails(wait4(-1, &status, WNOHANG, NULL), ECHILD))
		return wait_fail("any child");
	second = fork();
	if (second == 0)
		_exit(0);
	if (second < 0 || waitpid(second, NULL, 0) != second)
		return wait_fail("null status");
	printf("wait ok\n");
	return 0;
}

static int pipe_fail(const char *step)
{
	printf("pipe failed: %s errno=%d\n", step, errno);
	return 1;
}

/* Reads until EOF and returns the byte count, or -1 on an error. */
static long drain(int fd, char *buffer, long size)
{
	long total = 0, count;

	while ((count = read(fd, buffer + total, size - total > 4096 ? 4096 : size - total)) > 0) {
		total += count;
		if (total == size)
			break;
	}
	return count < 0 ? -1 : total;
}

#define PIPE_RECORDS 16
static char pipe_data[2 * PIPE_RECORDS * 4096];

/* Two children write sixteen 4096-byte records each, one letter per child,
 * into one pipe. Every 4096-byte block the parent reads must hold one
 * letter: PIPE_BUF writes do not interleave. */
static int pipe_atomic(void)
{
	char record[4096];
	int fds[2], child, index, status;
	long total;

	if (pipe(fds) != 0)
		return pipe_fail("atomic pipe");
	for (child = 0; child < 2; child++) {
		pid_t pid = fork();

		if (pid == 0) {
			close(fds[0]);
			memset(record, 'a' + child, sizeof record);
			for (index = 0; index < PIPE_RECORDS; index++)
				if (write(fds[1], record, sizeof record) != sizeof record)
					_exit(1);
			_exit(0);
		}
		if (pid < 0)
			return pipe_fail("atomic fork");
	}
	close(fds[1]);
	total = drain(fds[0], pipe_data, sizeof pipe_data);
	close(fds[0]);
	for (child = 0; child < 2; child++)
		if (wait4(-1, &status, 0, NULL) < 0 || !WIFEXITED(status) || WEXITSTATUS(status) != 0)
			return pipe_fail("atomic writer");
	if (total != sizeof pipe_data)
		return pipe_fail("atomic total");
	for (total = 0; total < (long)sizeof pipe_data; total += 4096)
		for (index = 1; index < 4096; index++)
			if (pipe_data[total + index] != pipe_data[total])
				return pipe_fail("interleaved record");
	return 0;
}

static int pipe_test(void)
{
	struct timespec nap = {0, 50 * 1000 * 1000};
	struct stat reader, writer;
	char buffer[16];
	int fds[2], spare, status;
	pid_t child;
	long total;

	signal(SIGPIPE, SIG_IGN);
	fflush(stdout);
	if (!fails(pipe((int *)8), EFAULT) || !fails(pipe2(fds, O_DIRECT << 4), EINVAL))
		return pipe_fail("arguments");
	if (on_goos() && !fails(pipe2(fds, O_NONBLOCK), EINVAL))
		return pipe_fail("O_NONBLOCK");
	if (pipe2(fds, O_CLOEXEC) != 0 || fcntl(fds[0], F_GETFD) != FD_CLOEXEC || fcntl(fds[1], F_GETFD) != FD_CLOEXEC)
		return pipe_fail("pipe2 O_CLOEXEC");
	close(fds[0]);
	close(fds[1]);
	if (pipe(fds) != 0 || fcntl(fds[0], F_GETFD) != 0 ||
	    (fcntl(fds[0], F_GETFL) & O_ACCMODE) != O_RDONLY || (fcntl(fds[1], F_GETFL) & O_ACCMODE) != O_WRONLY)
		return pipe_fail("pipe");
	if (syscall(SYS_fstat, fds[0], &reader) != 0 || syscall(SYS_fstat, fds[1], &writer) != 0 || !S_ISFIFO(reader.st_mode) ||
	    reader.st_ino != writer.st_ino || reader.st_dev != writer.st_dev)
		return pipe_fail("fstat");
	if (!fails(lseek(fds[0], 0, SEEK_CUR), ESPIPE) || !fails(ioctl(fds[0], TIOCGWINSZ, buffer), ENOTTY) ||
	    !fails(write(fds[0], "x", 1), EBADF) || !fails(read(fds[1], buffer, 1), EBADF))
		return pipe_fail("direction");
	if (write(fds[1], "hello", 5) != 5 || read(fds[0], buffer, sizeof buffer) != 5 || memcmp(buffer, "hello", 5))
		return pipe_fail("round trip");
	spare = dup(fds[1]);
	close(fds[1]);
	if (spare < 0 || write(spare, "dup", 3) != 3 || close(spare) != 0 ||
	    read(fds[0], buffer, sizeof buffer) != 3 || read(fds[0], buffer, sizeof buffer) != 0)
		return pipe_fail("duplicate writer and EOF");
	close(fds[0]);
	if (pipe(fds) != 0 || close(fds[0]) != 0 || !fails(write(fds[1], "x", 1), EPIPE))
		return pipe_fail("broken pipe");
	close(fds[1]);

	/* A forked writer: the parent blocks in read until the child writes, and
	 * sees EOF once the child, the last writer, exits. */
	if (pipe(fds) != 0)
		return pipe_fail("fork pipe");
	child = fork();
	if (child == 0) {
		close(fds[0]);
		nanosleep(&nap, NULL);
		_exit(write(fds[1], "child", 5) == 5 ? 0 : 1);
	}
	close(fds[1]);
	if (child < 0 || read(fds[0], buffer, sizeof buffer) != 5 || memcmp(buffer, "child", 5) ||
	    read(fds[0], buffer, sizeof buffer) != 0 || wait4(child, &status, 0, NULL) != child || status != 0)
		return pipe_fail("forked writer");
	close(fds[0]);

	/* A writer larger than any pipe blocks until the reader drains it. */
	if (pipe(fds) != 0)
		return pipe_fail("large pipe");
	child = fork();
	if (child == 0) {
		close(fds[1]);
		total = drain(fds[0], pipe_data, sizeof pipe_data);
		_exit(total == sizeof pipe_data ? 0 : 1);
	}
	close(fds[0]);
	memset(pipe_data, 'z', sizeof pipe_data);
	for (total = 0; total < (long)sizeof pipe_data;) {
		long count = write(fds[1], pipe_data + total, sizeof pipe_data - total);

		if (count <= 0)
			return pipe_fail("large write");
		total += count;
	}
	close(fds[1]);
	if (child < 0 || wait4(child, &status, 0, NULL) != child || status != 0)
		return pipe_fail("large reader");
	if (pipe_atomic() != 0)
		return 1;
	printf("pipe ok\n");
	return 0;
}

static volatile int signal_count;
static volatile int signal_blocked_inside;
static volatile siginfo_t signal_info;

static void count_signal(int number, siginfo_t *info, void *context)
{
	sigset_t mask;

	(void)context;
	signal_count++;
	signal_info = *info;
	sigprocmask(SIG_SETMASK, NULL, &mask);
	signal_blocked_inside = sigismember(&mask, number);
}

/* Changes the result the interrupted write returns. */
static void rewrite_result(int number, siginfo_t *info, void *context)
{
	(void)number;
	(void)info;
	((ucontext_t *)context)->uc_mcontext.gregs[REG_RAX] = 1234;
}

/* Points the interrupted context at kernel memory. */
static void forge_return(int number, siginfo_t *info, void *context)
{
	(void)number;
	(void)info;
	((ucontext_t *)context)->uc_mcontext.gregs[REG_RIP] = (greg_t)0xffff800000001000ULL;
}

static int signal_fail(const char *step)
{
	printf("signal failed: %s errno=%d count=%d\n", step, errno, signal_count);
	return 1;
}

static int set_action(int number, void (*handler)(int, siginfo_t *, void *), int flags)
{
	struct sigaction action;

	memset(&action, 0, sizeof action);
	action.sa_sigaction = handler;
	action.sa_flags = SA_SIGINFO | flags;
	sigemptyset(&action.sa_mask);
	return sigaction(number, &action, NULL);
}

/* Forks a child that writes to a pipe with no reader after installing
 * handler, or none, and returns its wait status. */
static int broken_pipe_child(void (*handler)(int, siginfo_t *, void *))
{
	int fds[2], status = -1;
	pid_t child;

	/* The read end closes before the fork, so no reader exists when the
	 * child writes. */
	if (pipe(fds) != 0 || close(fds[0]) != 0)
		return -1;
	child = fork();
	if (child == 0) {
		long result;

		if (handler)
			set_action(SIGPIPE, handler, 0);
		else
			signal(SIGPIPE, SIG_DFL);
		result = write(fds[1], "x", 1);
		_exit(result == -1 ? 0 : 1);
	}
	close(fds[1]);
	if (child < 0 || wait4(child, &status, 0, NULL) != child)
		return -1;
	return status;
}

static int signal_test(void)
{
	struct sigaction query;
	sigset_t mask;
	int fds[2], status;
	long result;
	pid_t child;

	fflush(stdout);
	status = broken_pipe_child(NULL);
	if (!WIFSIGNALED(status) || WTERMSIG(status) != SIGPIPE)
		return signal_fail("default SIGPIPE");
	status = broken_pipe_child(forge_return);
	if (!WIFSIGNALED(status) || WTERMSIG(status) != SIGSEGV)
		return signal_fail("forged return address");
	if (!fails(sigaction(SIGKILL, &query, NULL), EINVAL))
		return signal_fail("SIGKILL handler");

	/* A handler runs before the failing write returns, with the signal
	 * blocked, and the mask comes back after it. */
	if (pipe(fds) != 0 || close(fds[0]) != 0 || set_action(SIGPIPE, count_signal, 0) != 0)
		return signal_fail("setup");
	result = write(fds[1], "x", 1);
	if (result != -1 || errno != EPIPE || signal_count != 1 || !signal_blocked_inside ||
	    signal_info.si_signo != SIGPIPE || signal_info.si_pid != getpid())
		return signal_fail("SIGPIPE handler");
	sigprocmask(SIG_SETMASK, NULL, &mask);
	if (sigismember(&mask, SIGPIPE))
		return signal_fail("mask after handler");

	/* A blocked signal stays pending and arrives when it is unblocked. */
	sigemptyset(&mask);
	sigaddset(&mask, SIGPIPE);
	sigprocmask(SIG_BLOCK, &mask, NULL);
	if (write(fds[1], "x", 1) != -1 || signal_count != 1)
		return signal_fail("blocked SIGPIPE");
	sigprocmask(SIG_UNBLOCK, &mask, NULL);
	if (signal_count != 2)
		return signal_fail("unblocked SIGPIPE");

	/* The handler's changes to the saved context take effect. */
	set_action(SIGPIPE, rewrite_result, 0);
	if (syscall(SYS_write, fds[1], "x", 1) != 1234)
		return signal_fail("context restore");

	/* SA_RESETHAND restores the default after one delivery. */
	set_action(SIGPIPE, count_signal, SA_RESETHAND);
	write(fds[1], "x", 1);
	if (signal_count != 3 || sigaction(SIGPIPE, NULL, &query) != 0 || query.sa_handler != SIG_DFL)
		return signal_fail("SA_RESETHAND");
	signal(SIGPIPE, SIG_IGN);
	if (!fails(write(fds[1], "x", 1), EPIPE) || signal_count != 3)
		return signal_fail("ignored SIGPIPE");
	close(fds[1]);

	/* SIGCHLD reports the child that ended and its status. */
	set_action(SIGCHLD, count_signal, 0);
	child = fork();
	if (child == 0)
		_exit(5);
	if (child < 0 || wait4(child, &status, 0, NULL) != child || signal_count != 4 ||
	    signal_info.si_signo != SIGCHLD || signal_info.si_pid != child ||
	    signal_info.si_code != CLD_EXITED || signal_info.si_status != 5)
		return signal_fail("SIGCHLD");
	signal(SIGCHLD, SIG_DFL);
	printf("signal ok\n");
	return 0;
}

static volatile int kill_seen;

static void note_kill(int number)
{
	kill_seen = number;
}

static int kill_fail(const char *step)
{
	printf("kill failed: %s errno=%d\n", step, errno);
	return 1;
}

/* Forks a child that runs body after it says it is ready, and returns its
 * PID once it has said so. */
static pid_t ready_child(int (*body)(int))
{
	int ready[2];
	char byte;
	pid_t child;

	if (pipe(ready) != 0)
		return -1;
	child = fork();
	if (child == 0) {
		close(ready[0]);
		_exit(body(ready[1]));
	}
	close(ready[1]);
	if (child < 0 || read(ready[0], &byte, 1) != 1)
		child = -1;
	close(ready[0]);
	return child;
}

/* Says ready, then sleeps in read on a pipe nobody writes. */
static int blocked_reader(int ready)
{
	int idle[2];
	char byte;

	if (pipe(idle) != 0 || write(ready, "r", 1) != 1)
		return 2;
	read(idle[0], &byte, 1);
	return 3;
}

/* Handles SIGUSR1, says ready, and naps until the handler has run. */
static int handled_user1(int ready)
{
	struct timespec nap = {0, 10 * 1000 * 1000};
	int tries;

	signal(SIGUSR1, note_kill);
	if (write(ready, "r", 1) != 1)
		return 2;
	for (tries = 0; tries < 500 && kill_seen != SIGUSR1; tries++)
		nanosleep(&nap, NULL);
	return kill_seen == SIGUSR1 ? 0 : 1;
}

static int blocker_go = -1;

/* Blocks SIGTERM, says ready, waits for the go byte, then unblocks it. */
static int blocked_term(int ready)
{
	sigset_t mask;
	char byte;

	sigemptyset(&mask);
	sigaddset(&mask, SIGTERM);
	sigprocmask(SIG_BLOCK, &mask, NULL);
	if (write(ready, "r", 1) != 1 || read(blocker_go, &byte, 1) != 1)
		return 2;
	sigprocmask(SIG_UNBLOCK, &mask, NULL);
	return 4;
}

static int asks_parent(int ready)
{
	if (write(ready, "r", 1) != 1)
		return 2;
	return kill(getppid(), 0) == 0 ? 0 : 1;
}

static int kill_test(void)
{
	struct sigaction action;
	int status, go[2];
	pid_t child;

	fflush(stdout);
	if (kill(getpid(), 0) != 0 || !fails(kill(getpid(), 65), EINVAL) || !fails(kill(30000, 0), ESRCH))
		return kill_fail("probes");
	/* Signal 0 to the caller's own group reaches at least the caller. */
	if (kill(0, 0) != 0 || kill(-getpgrp(), 0) != 0)
		return kill_fail("own process group");
	if (on_goos() && (!fails(kill(-1, SIGTERM), EINVAL) ||
	    !fails(kill(getppid(), 0), ESRCH) || !fails(kill(1, SIGKILL), ESRCH)))
		return kill_fail("targets outside the tree");

	/* A fatal signal ends a child asleep in a system call. */
	child = ready_child(blocked_reader);
	if (child < 0 || kill(child, 0) != 0 || kill(child, SIGTERM) != 0 ||
	    wait4(child, &status, 0, NULL) != child || !WIFSIGNALED(status) || WTERMSIG(status) != SIGTERM)
		return kill_fail("SIGTERM");
	child = ready_child(blocked_reader);
	if (child < 0 || kill(child, SIGKILL) != 0 || wait4(child, &status, 0, NULL) != child ||
	    !WIFSIGNALED(status) || WTERMSIG(status) != SIGKILL)
		return kill_fail("SIGKILL");

	/* A handled signal runs the child's handler. */
	child = ready_child(handled_user1);
	if (child < 0 || kill(child, SIGUSR1) != 0 || wait4(child, &status, 0, NULL) != child || status != 0)
		return kill_fail("SIGUSR1 handler");

	/* A blocked fatal signal waits until the child unblocks it. */
	if (pipe(go) != 0)
		return kill_fail("go pipe");
	blocker_go = go[0];
	child = ready_child(blocked_term);
	if (child < 0 || kill(child, SIGTERM) != 0 || write(go[1], "g", 1) != 1 ||
	    wait4(child, &status, 0, NULL) != child || !WIFSIGNALED(status) || WTERMSIG(status) != SIGTERM)
		return kill_fail("blocked SIGTERM");
	close(go[0]);
	close(go[1]);

	/* A child may signal its parent, as on Linux: both are one family. */
	child = ready_child(asks_parent);
	if (child < 0 || wait4(child, &status, 0, NULL) != child || status != 0)
		return kill_fail("child signals its parent");

	/* raise uses tkill and runs the handler before it returns. */
	signal(SIGUSR2, note_kill);
	if (raise(SIGUSR2) != 0 || kill_seen != SIGUSR2 ||
	    syscall(SYS_tgkill, getpid(), getpid(), SIGUSR2) != 0 || !fails(syscall(SYS_tgkill, getpid(), getpid() + 1, SIGUSR2), ESRCH))
		return kill_fail("tkill and tgkill");
	signal(SIGUSR2, SIG_DFL);

	/* With SA_NOCLDWAIT a child leaves no zombie: wait4 sleeps until it
	 * ends and then has nothing to report. */
	memset(&action, 0, sizeof action);
	action.sa_handler = SIG_DFL;
	action.sa_flags = SA_NOCLDWAIT;
	sigemptyset(&action.sa_mask);
	if (sigaction(SIGCHLD, &action, NULL) != 0)
		return kill_fail("SA_NOCLDWAIT");
	child = fork();
	if (child == 0)
		_exit(0);
	if (child < 0 || !fails(wait4(-1, &status, 0, NULL), ECHILD))
		return kill_fail("no zombie");
	signal(SIGCHLD, SIG_DFL);
	if (on_goos()) {
		action.sa_flags = 0x20;
		if (!fails(sigaction(SIGUSR1, &action, NULL), EINVAL))
			return kill_fail("unknown sigaction flag");
	}
	printf("kill ok\n");
	return 0;
}

/* The fixture links only the musl objects the probe needs, and poll is not
 * among them. */
static int probe_poll(struct pollfd *entries, unsigned long count, int timeout)
{
	return syscall(SYS_poll, entries, count, timeout);
}

static volatile int eintr_seen;
static int eintr_pipe[2] = {-1, -1};

static void note_eintr(int number)
{
	(void)number;
	eintr_seen++;
}

static int eintr_handler(int number, int flags)
{
	struct sigaction action;

	memset(&action, 0, sizeof action);
	action.sa_handler = note_eintr;
	action.sa_flags = flags;
	sigemptyset(&action.sa_mask);
	return sigaction(number, &action, NULL);
}

static int eintr_read(int ready)
{
	char byte;

	if (eintr_handler(SIGUSR1, 0) != 0 || write(ready, "r", 1) != 1)
		return 2;
	return read(eintr_pipe[0], &byte, 1) == -1 && errno == EINTR && eintr_seen == 1 ? 0 : 1;
}

static int restart_read(int ready)
{
	char byte;

	if (eintr_handler(SIGUSR1, SA_RESTART) != 0 || write(ready, "r", 1) != 1)
		return 2;
	return read(eintr_pipe[0], &byte, 1) == 1 && byte == 'x' && eintr_seen == 1 ? 0 : 1;
}

static int eintr_sleep(int ready)
{
	struct timespec nap = {10, 0}, rem = {0, 0};

	if (eintr_handler(SIGUSR1, SA_RESTART) != 0 || write(ready, "r", 1) != 1)
		return 2;
	if (nanosleep(&nap, &rem) != -1 || errno != EINTR || eintr_seen != 1)
		return 1;
	return rem.tv_sec < 10 && (rem.tv_sec > 0 || rem.tv_nsec > 0) ? 0 : 3;
}

static int eintr_poll(int ready)
{
	struct pollfd entry = {eintr_pipe[0], POLLIN, 0};

	if (eintr_handler(SIGUSR1, SA_RESTART) != 0 || write(ready, "r", 1) != 1)
		return 2;
	return probe_poll(&entry, 1, -1) == -1 && errno == EINTR && eintr_seen == 1 ? 0 : 1;
}

static int eintr_wait(int ready)
{
	int status;
	pid_t sleeper = fork();

	if (sleeper == 0) {
		char byte;

		read(eintr_pipe[0], &byte, 1);
		_exit(0);
	}
	if (sleeper < 0 || eintr_handler(SIGUSR1, 0) != 0 || write(ready, "r", 1) != 1)
		return 2;
	if (wait4(-1, &status, 0, NULL) != -1 || errno != EINTR || eintr_seen != 1)
		return 1;
	kill(sleeper, SIGKILL);
	return wait4(sleeper, &status, 0, NULL) == sleeper ? 0 : 3;
}

/* Starts body in a child, waits until it is about to block, signals it, and
 * returns its exit status. A restarted child gets a byte to read after the
 * signal. */
static int interrupt_child(int (*body)(int), int feed)
{
	struct timespec settle = {0, 100 * 1000 * 1000};
	int status;
	pid_t child = ready_child(body);

	if (child < 0)
		return -1;
	nanosleep(&settle, NULL);
	if (kill(child, SIGUSR1) != 0)
		return -1;
	if (feed) {
		nanosleep(&settle, NULL);
		if (write(eintr_pipe[1], "x", 1) != 1)
			return -1;
	}
	if (wait4(child, &status, 0, NULL) != child || !WIFEXITED(status))
		return -1;
	return WEXITSTATUS(status);
}

static int eintr_test(void)
{
	struct timespec nap = {0, 100 * 1000 * 1000};
	char byte;
	pid_t child;
	int status;

	fflush(stdout);
	if (pipe(eintr_pipe) != 0)
		return 1;
	if ((status = interrupt_child(eintr_read, 0)) != 0) {
		printf("eintr failed: read %d\n", status);
		return 1;
	}
	if ((status = interrupt_child(restart_read, 1)) != 0) {
		printf("eintr failed: SA_RESTART read %d\n", status);
		return 1;
	}
	if ((status = interrupt_child(eintr_sleep, 0)) != 0) {
		printf("eintr failed: nanosleep %d\n", status);
		return 1;
	}
	if ((status = interrupt_child(eintr_poll, 0)) != 0) {
		printf("eintr failed: poll %d\n", status);
		return 1;
	}
	if ((status = interrupt_child(eintr_wait, 0)) != 0) {
		printf("eintr failed: wait4 %d\n", status);
		return 1;
	}
	/* SIGCHLD with a handler interrupts the parent's own read. */
	eintr_handler(SIGCHLD, 0);
	child = fork();
	if (child == 0) {
		nanosleep(&nap, NULL);
		_exit(0);
	}
	if (child < 0 || read(eintr_pipe[0], &byte, 1) != -1 || errno != EINTR || eintr_seen != 1 ||
	    wait4(child, &status, 0, NULL) != child) {
		printf("eintr failed: SIGCHLD read errno=%d\n", errno);
		return 1;
	}
	signal(SIGCHLD, SIG_DFL);
	printf("eintr ok\n");
	return 0;
}

static int poll_fail(const char *step)
{
	printf("poll failed: %s errno=%d\n", step, errno);
	return 1;
}

static long elapsed_ms(const struct timespec *start)
{
	struct timespec now;

	clock_gettime(CLOCK_MONOTONIC, &now);
	return (now.tv_sec - start->tv_sec) * 1000 + (now.tv_nsec - start->tv_nsec) / 1000000;
}

static int poll_test(void)
{
	struct timespec nap = {0, 50 * 1000 * 1000}, start;
	struct rlimit files;
	struct pollfd entries[4];
	char byte;
	int fds[2], file, status;
	pid_t child;

	signal(SIGPIPE, SIG_IGN);
	fflush(stdout);
	if (probe_poll(NULL, 0, 0) != 0 || pipe(fds) != 0)
		return poll_fail("empty");
	/* More descriptors than the soft RLIMIT_NOFILE is EINVAL, before the
	 * array is read. */
	if (getrlimit(RLIMIT_NOFILE, &files) != 0 || !fails(probe_poll(entries, files.rlim_cur + 1, 0), EINVAL))
		return poll_fail("too many");
	entries[0] = (struct pollfd){fds[0], POLLIN, 0};
	entries[1] = (struct pollfd){fds[1], POLLOUT, 0};
	entries[2] = (struct pollfd){-1, POLLIN, 7};
	entries[3] = (struct pollfd){60, POLLIN, 0};
	if (probe_poll(entries, 4, 0) != 2 || entries[0].revents != 0 || entries[1].revents != POLLOUT ||
	    entries[2].revents != 0 || entries[3].revents != POLLNVAL)
		return poll_fail("idle pipe");
	if (write(fds[1], "x", 1) != 1 || probe_poll(entries, 1, 0) != 1 || entries[0].revents != POLLIN)
		return poll_fail("readable");
	read(fds[0], &byte, 1);
	clock_gettime(CLOCK_MONOTONIC, &start);
	if (probe_poll(entries, 1, 60) != 0 || elapsed_ms(&start) < 55)
		return poll_fail("timeout");
	child = fork();
	if (child == 0) {
		nanosleep(&nap, NULL);
		_exit(write(fds[1], "y", 1) == 1 ? 0 : 1);
	}
	if (child < 0 || probe_poll(entries, 1, -1) != 1 || entries[0].revents != POLLIN ||
	    wait4(child, &status, 0, NULL) != child || status != 0)
		return poll_fail("wake");
	read(fds[0], &byte, 1);
	close(fds[1]);
	if (probe_poll(entries, 1, -1) != 1 || entries[0].revents != POLLHUP)
		return poll_fail("hangup");
	close(fds[0]);
	if (pipe(fds) != 0 || close(fds[0]) != 0)
		return poll_fail("broken pipe");
	entries[1] = (struct pollfd){fds[1], POLLOUT, 0};
	if (probe_poll(&entries[1], 1, 0) != 1 || !(entries[1].revents & POLLERR))
		return poll_fail("error");
	close(fds[1]);
	file = open(IMAGE, O_RDONLY);
	entries[0] = (struct pollfd){file, POLLIN | POLLOUT, 0};
	if (file < 0 || probe_poll(entries, 1, -1) != 1 || entries[0].revents != (POLLIN | POLLOUT))
		return poll_fail("regular file");
	close(file);
	printf("poll ok\n");
	return 0;
}

static int probe_ppoll(struct pollfd *entries, unsigned long count, struct timespec *timeout, const sigset_t *mask, unsigned long size)
{
	return syscall(SYS_ppoll, entries, count, timeout, mask, size);
}

static volatile int ppoll_seen;

static void note_ppoll(int number)
{
	(void)number;
	ppoll_seen++;
}

static int ppoll_fail(const char *step)
{
	printf("ppoll failed: %s errno=%d seen=%d\n", step, errno, ppoll_seen);
	return 1;
}

static int user1_blocked(void)
{
	sigset_t mask;

	sigprocmask(SIG_SETMASK, NULL, &mask);
	return sigismember(&mask, SIGUSR1);
}

/* Sleeps in ppoll with SIGUSR1 let through, after saying ready. */
static int ppoll_sleeper(int ready)
{
	struct pollfd entry = {eintr_pipe[0], POLLIN, 0};
	sigset_t open;

	sigemptyset(&open);
	if (write(ready, "r", 1) != 1)
		return 2;
	if (probe_ppoll(&entry, 1, NULL, &open, 8) != -1 || errno != EINTR || ppoll_seen != 1)
		return 1;
	return user1_blocked() ? 0 : 3;
}

static int ppoll_test(void)
{
	struct timespec timeout = {0, 60 * 1000 * 1000}, bad = {0, 2000000000}, start;
	struct pollfd entry;
	sigset_t block, open;
	int fds[2], status;

	fflush(stdout);
	if (pipe(fds) != 0 || pipe(eintr_pipe) != 0)
		return ppoll_fail("pipe");
	entry = (struct pollfd){fds[0], POLLIN, 0};
	clock_gettime(CLOCK_MONOTONIC, &start);
	if (probe_ppoll(&entry, 1, &timeout, NULL, 0) != 0 || elapsed_ms(&start) < 55 ||
	    timeout.tv_sec != 0 || timeout.tv_nsec != 0)
		return ppoll_fail("timeout");
	if (!fails(probe_ppoll(&entry, 1, &bad, NULL, 0), EINVAL) || !fails(probe_ppoll(&entry, 1, NULL, &open, 4), EINVAL))
		return ppoll_fail("arguments");

	/* A signal the temporary mask lets through interrupts the call, and the
	 * handler's return gives the old mask back. */
	signal(SIGUSR1, note_ppoll);
	sigemptyset(&block);
	sigaddset(&block, SIGUSR1);
	sigemptyset(&open);
	sigprocmask(SIG_BLOCK, &block, NULL);
	raise(SIGUSR1);
	if (ppoll_seen != 0 || probe_ppoll(&entry, 1, NULL, &open, 8) != -1 || errno != EINTR ||
	    ppoll_seen != 1 || !user1_blocked())
		return ppoll_fail("pending signal");

	/* A ready descriptor wins: the old mask is back before any delivery. */
	raise(SIGUSR1);
	if (write(fds[1], "x", 1) != 1 || probe_ppoll(&entry, 1, NULL, &open, 8) != 1 || ppoll_seen != 1)
		return ppoll_fail("ready with a pending signal");
	sigprocmask(SIG_UNBLOCK, &block, NULL);
	if (ppoll_seen != 2)
		return ppoll_fail("unblock");
	sigprocmask(SIG_BLOCK, &block, NULL);

	/* rt_sigsuspend lets a pending signal through and restores the mask. */
	raise(SIGUSR1);
	if (syscall(SYS_rt_sigsuspend, &open, 8) != -1 || errno != EINTR || ppoll_seen != 3 || !user1_blocked())
		return ppoll_fail("sigsuspend");

	/* A signal sent while the call sleeps interrupts it. */
	ppoll_seen = 0;
	if ((status = interrupt_child(ppoll_sleeper, 0)) != 0) {
		printf("ppoll failed: sleeper %d\n", status);
		return 1;
	}
	sigprocmask(SIG_UNBLOCK, &block, NULL);
	signal(SIGUSR1, SIG_DFL);
	printf("ppoll ok\n");
	return 0;
}

/* select and pselect6 go to the kernel directly: musl's pselect copies the
 * timeout, so the kernel's write-back of the time left would not show. Sets
 * are one 64-bit word; every descriptor the probe uses is below 64. */
static long probe_select(int count, uint64_t *read, uint64_t *write, uint64_t *except, struct timeval *timeout)
{
	return syscall(SYS_select, count, read, write, except, timeout);
}

static long probe_pselect(int count, uint64_t *read, uint64_t *write, uint64_t *except, struct timespec *timeout,
			  const sigset_t *mask, unsigned long size)
{
	struct {
		const sigset_t *set;
		unsigned long size;
	} argument = {mask, size};

	return syscall(SYS_pselect6, count, read, write, except, timeout, &argument);
}

static volatile int select_seen;

static void note_select(int number)
{
	(void)number;
	select_seen++;
}

static int select_fail(const char *step)
{
	printf("select failed: %s errno=%d seen=%d\n", step, errno, select_seen);
	return 1;
}

static uint64_t bit(int fd)
{
	return (uint64_t)1 << fd;
}

/* Time left in microseconds, or -1 when the timeval is not a valid one. */
static long long timeval_left(const struct timeval *value)
{
	if (value->tv_sec < 0 || value->tv_usec < 0 || value->tv_usec >= 1000000)
		return -1;
	return (long long)value->tv_sec * 1000000 + value->tv_usec;
}

/* Sleeps in pselect6 with SIGUSR1 let through, after saying ready. */
static int pselect_sleeper(int ready)
{
	uint64_t read = bit(eintr_pipe[0]);
	sigset_t unblocked;

	sigemptyset(&unblocked);
	if (write(ready, "r", 1) != 1)
		return 2;
	if (probe_pselect(eintr_pipe[0] + 1, &read, NULL, NULL, NULL, &unblocked, 8) != -1 || errno != EINTR ||
	    select_seen != 1)
		return 1;
	return user1_blocked() ? 0 : 3;
}

/* Sleeps in select with SIGUSR1 unblocked: the call ends with EINTR, the
 * set as it was, and the time left in the timeval. */
static int select_sleeper(int ready)
{
	struct timeval timeout = {5, 0};
	uint64_t read = bit(eintr_pipe[0]);
	sigset_t block;
	long long left;

	sigemptyset(&block);
	sigaddset(&block, SIGUSR1);
	sigprocmask(SIG_UNBLOCK, &block, NULL);
	if (write(ready, "r", 1) != 1)
		return 2;
	if (probe_select(eintr_pipe[0] + 1, &read, NULL, NULL, &timeout) != -1 || errno != EINTR || select_seen != 1)
		return 1;
	left = timeval_left(&timeout);
	if (read != bit(eintr_pipe[0]) || left <= 3000000 || left >= 5000000)
		return 3;
	return 0;
}

static int select_test(void)
{
	struct timespec nap = {0, 50 * 1000 * 1000}, start, spec;
	struct timeval timeout;
	uint64_t read, write_set, except, wide[16];
	void *bad = (void *)0x8000000000000000ULL;
	sigset_t block, unblocked;
	char byte;
	int fds[2], top, file, status;
	pid_t child;
	long long left;

	signal(SIGPIPE, SIG_IGN);
	fflush(stdout);
	if (pipe(fds) != 0 || pipe(eintr_pipe) != 0)
		return select_fail("pipe");
	top = (fds[0] > fds[1] ? fds[0] : fds[1]) + 1;
	timeout = (struct timeval){0, 0};
	if (probe_select(0, NULL, NULL, NULL, &timeout) != 0)
		return select_fail("empty");

	/* An idle pipe: the write end is writable, the read end is not ready. */
	read = bit(fds[0]) | bit(fds[1]);
	write_set = bit(fds[0]) | bit(fds[1]);
	except = bit(fds[0]) | bit(fds[1]);
	if (probe_select(top, &read, &write_set, &except, &timeout) != 1 || read != 0 || write_set != bit(fds[1]) ||
	    except != 0 || timeout.tv_sec != 0 || timeout.tv_usec != 0)
		return select_fail("idle pipe");

	/* Each set counts on its own, and a pipe has no exceptional state. */
	if (write(fds[1], "x", 1) != 1)
		return select_fail("write");
	read = bit(fds[0]);
	write_set = bit(fds[1]);
	except = bit(fds[0]);
	if (probe_select(top, &read, &write_set, &except, &timeout) != 2 || read != bit(fds[0]) ||
	    write_set != bit(fds[1]) || except != 0)
		return select_fail("readable");

	/* A descriptor at or above the count is not looked at, open or not. */
	read = bit(fds[0]) | bit(60);
	if (probe_select(fds[0] + 1, &read, NULL, NULL, &timeout) != 1 || read != bit(fds[0]))
		return select_fail("count");
	/* A count above the table is cut to it. */
	memset(wide, 0, sizeof wide);
	wide[0] = bit(fds[0]);
	if (probe_select(1024, wide, NULL, NULL, &timeout) != 1 || wide[0] != bit(fds[0]))
		return select_fail("wide count");

	/* A ready return writes back the time left. */
	timeout = (struct timeval){5, 0};
	read = bit(fds[0]);
	left = probe_select(top, &read, NULL, NULL, &timeout) == 1 ? timeval_left(&timeout) : -1;
	if (left < 4500000 || left >= 5000000)
		return select_fail("time left");
	/* Linux carries whole seconds out of tv_usec. */
	timeout = (struct timeval){0, 1500000};
	read = bit(fds[0]);
	left = probe_select(top, &read, NULL, NULL, &timeout) == 1 ? timeval_left(&timeout) : -1;
	if (left < 1000000 || left >= 1500000)
		return select_fail("carried microseconds");
	/* One second less a million microseconds is a zero timeout, which
	 * leaves the timeval alone. */
	timeout = (struct timeval){1, -1000000};
	read = bit(fds[0]);
	if (probe_select(top, &read, NULL, NULL, &timeout) != 1 || timeout.tv_sec != 1 || timeout.tv_usec != -1000000)
		return select_fail("borrowed second");
	read = bit(fds[0]);
	spec = (struct timespec){5, 0};
	if (probe_pselect(top, &read, NULL, NULL, &spec, NULL, 0) != 1 || spec.tv_sec != 4 || spec.tv_nsec < 500000000)
		return select_fail("pselect6 time left");
	if (syscall(SYS_read, fds[0], &byte, 1) != 1)
		return select_fail("drain");

	/* A timeout clears the sets and leaves no time. */
	timeout = (struct timeval){0, 60 * 1000};
	read = bit(fds[0]);
	clock_gettime(CLOCK_MONOTONIC, &start);
	if (probe_select(top, &read, NULL, NULL, &timeout) != 0 || elapsed_ms(&start) < 55 || read != 0 ||
	    timeout.tv_sec != 0 || timeout.tv_usec != 0)
		return select_fail("timeout");
	spec = (struct timespec){0, 60 * 1000 * 1000};
	read = bit(fds[0]);
	clock_gettime(CLOCK_MONOTONIC, &start);
	if (probe_pselect(top, &read, NULL, NULL, &spec, NULL, 0) != 0 || elapsed_ms(&start) < 55 || read != 0 ||
	    spec.tv_sec != 0 || spec.tv_nsec != 0)
		return select_fail("pselect6 timeout");
	/* With no descriptors select is a sleep. */
	timeout = (struct timeval){0, 60 * 1000};
	clock_gettime(CLOCK_MONOTONIC, &start);
	if (probe_select(0, NULL, NULL, NULL, &timeout) != 0 || elapsed_ms(&start) < 55)
		return select_fail("sleep");

	/* Arguments: the count, the timeout, the mask size. */
	timeout = (struct timeval){0, 0};
	read = bit(fds[0]);
	if (!fails(probe_select(-1, &read, NULL, NULL, &timeout), EINVAL) || read != bit(fds[0]))
		return select_fail("negative count");
	timeout = (struct timeval){-1, 0};
	if (!fails(probe_select(top, &read, NULL, NULL, &timeout), EINVAL))
		return select_fail("negative seconds");
	timeout = (struct timeval){0, -1};
	if (!fails(probe_select(top, &read, NULL, NULL, &timeout), EINVAL))
		return select_fail("negative microseconds");
	spec = (struct timespec){0, 1000000000};
	if (!fails(probe_pselect(top, &read, NULL, NULL, &spec, NULL, 0), EINVAL))
		return select_fail("whole-second nanoseconds");
	spec = (struct timespec){-1, 0};
	if (!fails(probe_pselect(top, &read, NULL, NULL, &spec, NULL, 0), EINVAL))
		return select_fail("pselect6 negative seconds");
	sigemptyset(&unblocked);
	spec = (struct timespec){0, 0};
	if (!fails(probe_pselect(top, &read, NULL, NULL, &spec, &unblocked, 4), EINVAL) ||
	    probe_pselect(top, &read, NULL, NULL, &spec, NULL, 4) != 0)
		return select_fail("mask size");

	/* A descriptor that is not open fails the call in any set. The sets
	 * stay as they were, and the time left is written back. */
	read = bit(60);
	timeout = (struct timeval){0, 0};
	if (!fails(probe_select(61, &read, NULL, NULL, &timeout), EBADF) || read != bit(60))
		return select_fail("closed in read set");
	except = bit(60);
	if (!fails(probe_select(61, NULL, NULL, &except, &timeout), EBADF))
		return select_fail("closed in exceptional set");
	write_set = bit(fds[1]) | bit(60);
	timeout = (struct timeval){5, 0};
	if (!fails(probe_select(61, NULL, &write_set, NULL, &timeout), EBADF) || write_set != (bit(fds[1]) | bit(60)))
		return select_fail("closed in write set");
	left = timeval_left(&timeout);
	if (left < 4500000 || left >= 5000000)
		return select_fail("time left after EBADF");

	/* Bad pointers. With a count of zero no set is copied. */
	timeout = (struct timeval){0, 0};
	read = bit(fds[0]);
	if (!fails(probe_select(top, bad, NULL, NULL, &timeout), EFAULT) ||
	    !fails(probe_select(top, NULL, bad, NULL, &timeout), EFAULT) ||
	    !fails(probe_select(top, NULL, NULL, bad, &timeout), EFAULT) ||
	    !fails(probe_select(top, &read, NULL, NULL, bad), EFAULT) ||
	    !fails(probe_pselect(top, &read, NULL, NULL, bad, NULL, 0), EFAULT) ||
	    !fails(probe_pselect(top, &read, NULL, NULL, &spec, bad, 8), EFAULT) ||
	    !fails(syscall(SYS_pselect6, top, &read, NULL, NULL, &spec, bad), EFAULT))
		return select_fail("bad pointer");
	if (probe_select(0, bad, bad, bad, &timeout) != 0)
		return select_fail("bad pointer at count zero");

	/* A wake-up from another process. */
	read = bit(fds[0]);
	child = fork();
	if (child == 0) {
		nanosleep(&nap, NULL);
		_exit(write(fds[1], "y", 1) == 1 ? 0 : 1);
	}
	if (child < 0 || probe_select(top, &read, NULL, NULL, NULL) != 1 || read != bit(fds[0]) ||
	    wait4(child, &status, 0, NULL) != child || status != 0)
		return select_fail("wake");
	syscall(SYS_read, fds[0], &byte, 1);

	/* The read end of a pipe with no writer is readable. The write end of
	 * one with no reader has an error, which select reports in both sets. */
	close(fds[1]);
	read = bit(fds[0]);
	if (probe_select(fds[0] + 1, &read, NULL, NULL, NULL) != 1 || read != bit(fds[0]))
		return select_fail("hangup");
	close(fds[0]);
	if (pipe(fds) != 0 || close(fds[0]) != 0)
		return select_fail("broken pipe");
	read = write_set = bit(fds[1]);
	timeout = (struct timeval){0, 0};
	if (probe_select(fds[1] + 1, &read, &write_set, NULL, &timeout) != 2 || read != bit(fds[1]) ||
	    write_set != bit(fds[1]))
		return select_fail("broken pipe");
	close(fds[1]);
	file = open(IMAGE, O_RDONLY);
	read = write_set = except = bit(file);
	if (file < 0 || probe_select(file + 1, &read, &write_set, &except, NULL) != 2 || read != bit(file) ||
	    write_set != bit(file) || except != 0)
		return select_fail("regular file");
	close(file);

	/* pselect6 lets a pending signal through and gives the mask back. */
	if (pipe(fds) != 0)
		return select_fail("pipe");
	top = (fds[0] > fds[1] ? fds[0] : fds[1]) + 1;
	signal(SIGUSR1, note_select);
	sigemptyset(&block);
	sigaddset(&block, SIGUSR1);
	sigprocmask(SIG_BLOCK, &block, NULL);
	raise(SIGUSR1);
	read = bit(fds[0]);
	if (select_seen != 0 || probe_pselect(top, &read, NULL, NULL, NULL, &unblocked, 8) != -1 || errno != EINTR ||
	    select_seen != 1 || !user1_blocked() || read != bit(fds[0]))
		return select_fail("pending signal");
	/* So it does with a zero timeout and nothing ready. */
	raise(SIGUSR1);
	spec = (struct timespec){0, 0};
	if (probe_pselect(top, &read, NULL, NULL, &spec, &unblocked, 8) != -1 || errno != EINTR || select_seen != 2 ||
	    !user1_blocked())
		return select_fail("pending signal at zero timeout");
	/* A ready descriptor wins, and the old mask is back before delivery. */
	raise(SIGUSR1);
	if (write(fds[1], "x", 1) != 1 || probe_pselect(top, &read, NULL, NULL, NULL, &unblocked, 8) != 1 ||
	    read != bit(fds[0]) || select_seen != 2)
		return select_fail("ready with a pending signal");
	sigprocmask(SIG_UNBLOCK, &block, NULL);
	if (select_seen != 3)
		return select_fail("unblock");
	sigprocmask(SIG_BLOCK, &block, NULL);
	close(fds[0]);
	close(fds[1]);

	/* A signal sent while the call sleeps interrupts it. */
	select_seen = 0;
	if ((status = interrupt_child(pselect_sleeper, 0)) != 0) {
		printf("select failed: pselect6 sleeper %d\n", status);
		return 1;
	}
	select_seen = 0;
	if ((status = interrupt_child(select_sleeper, 0)) != 0) {
		printf("select failed: select sleeper %d\n", status);
		return 1;
	}
	sigprocmask(SIG_UNBLOCK, &block, NULL);
	signal(SIGUSR1, SIG_DFL);
	printf("select ok\n");
	return 0;
}

/* The child sleeps on a pipe nobody writes; the parent says so and reads
 * standard input. Ctrl-C on the parent must end both. */
static int family_test(void)
{
	int idle[2];
	char byte;
	pid_t child;

	if (pipe(idle) != 0)
		return 1;
	child = fork();
	if (child == 0) {
		read(idle[0], &byte, 1);
		_exit(0);
	}
	printf("family blocking with child %d\n", child);
	fflush(stdout);
	read(0, &byte, 1);
	return 0;
}

static int hard_fail(const char *step)
{
	printf("hardening failed: %s errno=%d\n", step, errno);
	return 1;
}

/* Runs body in a child and returns its wait status. */
static int child_status(int (*body)(void))
{
	int status = -1;
	pid_t child;

	fflush(stdout);
	child = fork();
	if (child == 0)
		_exit(body());
	if (child < 0 || wait4(child, &status, 0, NULL) != child)
		return -1;
	return status;
}

static char *fork_area;
static char *fork_heap;
static long fork_page;

/* The child sees the parent's pages, touched and untouched, and its writes
 * stay its own. */
static int fork_memory_child(void)
{
	if (fork_area[0] != 'p' || fork_area[fork_page] != 0 || fork_area[2 * fork_page] != 'r' ||
	    fork_heap[0] != 'h')
		return 1;
	fork_area[0] = 'c';
	fork_area[fork_page] = 'c';
	fork_heap[0] = 'c';
	return 0;
}

static int sigsegv_status(int status)
{
	return WIFSIGNALED(status) && WTERMSIG(status) == SIGSEGV;
}

static void spin_handler(int number)
{
	char byte;
	int idle[2];

	(void)number;
	if (pipe(idle) == 0)
		read(idle[0], &byte, 1);
}

static unsigned long bad_handler, bad_restorer;

/* Installs a raw action whose handler or restorer the process cannot run,
 * and signals itself. */
static int raw_handler_child(void)
{
	struct kernel_action action = {(void (*)(int))bad_handler, ACTION_RESTORER, (void (*)(void))bad_restorer, 0};

	if (syscall(SYS_rt_sigaction, SIGUSR1, &action, NULL, 8) != 0)
		return 2;
	syscall(SYS_tkill, getpid(), SIGUSR1);
	return 3;
}

static void plain_handler(int number)
{
	(void)number;
}

static int native_gate_child(void)
{
	return isolation() == 0 ? 0 : 1;
}

static int hardening_test(void)
{
	char *arguments[] = {IMAGE, NULL};
	static char big[70000];
	char *large[] = {big, NULL};
	char byte;
	int fds[2], shared, status, index, count;
	pid_t child;

	signal(SIGPIPE, SIG_IGN);
	/* Every failed exec leaves this image running. */
	if (!fails(execve((char *)8, arguments, NULL), EFAULT) || !fails(execve(IMAGE, (char **)8, NULL), EFAULT) ||
	    !fails(execve("/tmp/no-such-image", arguments, NULL), ENOENT) ||
	    !fails(execve("/tmp", arguments, NULL), EACCES))
		return hard_fail("failed exec");
	if (on_goos()) {
		memset(big, 'e', sizeof big - 1);
		if (!fails(execve("/system/bin/echo", arguments, NULL), ENOEXEC) ||
		    !fails(execve(IMAGE, arguments, large), E2BIG))
			return hard_fail("refused exec");
		/* A forked child cannot reach the native gate either. */
		if (child_status(native_gate_child) != 0)
			return hard_fail("native gate in a child");
	}
	printf("exec failures ok\n");

	/* Fork copies touched, untouched, read-only, and brk pages, and maps
	 * a PROT_NONE region without touching it. */
	fork_page = sysconf(_SC_PAGESIZE);
	fork_area = mmap(NULL, 3 * fork_page, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	/* musl's sbrk refuses to grow the break, so the probe asks brk. */
	fork_heap = (char *)syscall(SYS_brk, 0);
	if (syscall(SYS_brk, fork_heap + fork_page) != (long)(fork_heap + fork_page))
		fork_heap = (void *)-1;
	if (fork_area == MAP_FAILED || fork_heap == (void *)-1 ||
	    mmap(NULL, fork_page, PROT_NONE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) == MAP_FAILED)
		return hard_fail("fork memory setup");
	fork_area[0] = 'p';
	fork_area[2 * fork_page] = 'r';
	fork_heap[0] = 'h';
	if (mprotect(fork_area + 2 * fork_page, fork_page, PROT_READ) != 0)
		return hard_fail("mprotect");
	status = child_status(fork_memory_child);
	if (status != 0 || fork_area[0] != 'p' || fork_area[fork_page] != 0 || fork_heap[0] != 'h')
		return hard_fail("fork memory");
	printf("fork memory ok\n");

	/* Descriptors: dup and fork share one description, status flags
	 * included, and close-on-exec bits copy but stay per descriptor. */
	if (pipe(fds) != 0 || fcntl(fds[1], F_SETFD, FD_CLOEXEC) != 0)
		return hard_fail("descriptor setup");
	shared = open(IMAGE, O_RDONLY);
	child = fork();
	if (child == 0) {
		int copy = dup(shared);

		_exit(fcntl(fds[1], F_GETFD) == FD_CLOEXEC && fcntl(fds[0], F_GETFD) == 0 && copy >= 0 &&
		      read(copy, &byte, 1) == 1 && close(fds[0]) == 0 && fcntl(shared, F_SETFL, O_APPEND) == 0 ? 0 : 1);
	}
	if (child < 0 || wait4(child, &status, 0, NULL) != child || status != 0 ||
	    lseek(shared, 0, SEEK_CUR) != 1 || fcntl(fds[0], F_GETFD) != 0 || !(fcntl(shared, F_GETFL) & O_APPEND))
		return hard_fail("shared descriptions");
	close(shared);
	printf("descriptors ok\n");

	/* A writer asleep on a full pipe dies of SIGKILL, and the read end then
	 * sees EOF. Pipes run out with EMFILE and come back. */
	child = fork();
	if (child == 0) {
		static char fill[65536];

		close(fds[0]);
		for (;;)
			write(fds[1], fill, sizeof fill);
	}
	close(fds[1]);
	{
		struct timespec settle = {0, 100 * 1000 * 1000};

		nanosleep(&settle, NULL);
	}
	if (child < 0 || kill(child, SIGKILL) != 0 || wait4(child, &status, 0, NULL) != child ||
	    !WIFSIGNALED(status) || WTERMSIG(status) != SIGKILL)
		return hard_fail("killed writer");
	while ((count = read(fds[0], big, sizeof big)) > 0)
		;
	if (count != 0)
		return hard_fail("EOF after the writer died");
	close(fds[0]);
	for (count = 0; count < 4096 && pipe(fds) == 0; count++)
		;
	if (errno != EMFILE && errno != ENFILE)
		return hard_fail("pipe exhaustion");
	for (index = 3; index < 4096 + 3; index++)
		close(index);
	if (pipe(fds) != 0)
		return hard_fail("pipes after exhaustion");
	close(fds[0]);
	close(fds[1]);
	printf("pipes ok\n");

	/* Signal frames that return to bad places end the process, and SIGKILL
	 * ends one that sleeps in its handler. */
	bad_handler = 0x1000;
	bad_restorer = (unsigned long)plain_handler;
	if (!sigsegv_status(child_status(raw_handler_child)))
		return hard_fail("unmapped handler");
	bad_handler = 0xffff800000001000UL;
	if (!sigsegv_status(child_status(raw_handler_child)))
		return hard_fail("kernel handler");
	bad_handler = (unsigned long)plain_handler;
	bad_restorer = 0x10;
	if (!sigsegv_status(child_status(raw_handler_child)))
		return hard_fail("bad restorer");
	if (pipe(fds) != 0)
		return hard_fail("handler pipe");
	child = fork();
	if (child == 0) {
		signal(SIGUSR1, spin_handler);
		write(fds[1], "r", 1);
		for (;;)
			pause();
	}
	if (child < 0 || read(fds[0], &byte, 1) != 1 || kill(child, SIGUSR1) != 0)
		return hard_fail("handler child");
	{
		struct timespec settle = {0, 100 * 1000 * 1000};

		nanosleep(&settle, NULL);
	}
	if (kill(child, SIGKILL) != 0 || wait4(child, &status, 0, NULL) != child || !WIFSIGNALED(status) ||
	    WTERMSIG(status) != SIGKILL)
		return hard_fail("kill in a handler");
	close(fds[0]);
	close(fds[1]);
	printf("signal frames ok\n");
	printf("hardening ok\n");
	return 0;
}

/* GoOS only. The family budget ends a fork bomb with EAGAIN, zombies count
 * against it, and reaping returns the slots. A family holds 64 processes
 * (LinuxFamilyMaxProcesses), so the probe gets 63 children. */
#define FAMILY_CHILDREN 63

static int limits_test(void)
{
	pid_t children[FAMILY_CHILDREN + 1];
	int idle[2], count, index, status;
	char byte;

	if (!on_goos() || pipe(idle) != 0)
		return 1;
	fflush(stdout);
	for (count = 0; count <= FAMILY_CHILDREN; count++) {
		children[count] = fork();
		if (children[count] == 0) {
			read(idle[0], &byte, 1);
			_exit(0);
		}
		if (children[count] < 0)
			break;
	}
	if (errno != EAGAIN || count != FAMILY_CHILDREN) {
		printf("limits failed: %d children, errno=%d\n", count, errno);
		return 1;
	}
	for (index = 0; index < count; index++)
		kill(children[index], SIGKILL);
	for (index = 0; index < count; index++)
		if (wait4(children[index], &status, 0, NULL) != children[index])
			return 1;
	printf("fork bomb bounded at %d\n", count);
	for (count = 0; count <= FAMILY_CHILDREN; count++) {
		children[count] = fork();
		if (children[count] == 0)
			_exit(0);
		if (children[count] < 0)
			break;
	}
	if (count != FAMILY_CHILDREN || errno != EAGAIN || wait4(children[0], &status, 0, NULL) != children[0]) {
		printf("limits failed: %d zombies, errno=%d\n", count, errno);
		return 1;
	}
	children[0] = fork();
	if (children[0] == 0)
		_exit(0);
	if (children[0] < 0)
		return 1;
	for (index = 0; index < count; index++)
		if (wait4(-1, &status, 0, NULL) < 0)
			return 1;
	if (!fails(wait4(-1, &status, WNOHANG, NULL), ECHILD))
		return 1;
	printf("limits ok\n");
	return 0;
}

/* GoOS validation builds only. Under this working directory the kernel
 * fails fork after a few pages of its copy and checks its rollback. */
#define FORK_FAULT_DIRECTORY "/tmp/.validation-fork-fault"

static int fork_fault_test(void)
{
	int fds[2], status;
	char byte;
	pid_t child;

	if (!on_goos() || pipe(fds) != 0 || (syscall(SYS_mkdir, FORK_FAULT_DIRECTORY, 0755) != 0 && errno != EEXIST) ||
	    chdir(FORK_FAULT_DIRECTORY) != 0)
		return 1;
	fflush(stdout);
	child = fork();
	if (child == 0)
		_exit(9);
	if (child != -1 || errno != ENOMEM) {
		printf("fork fault failed: fork returned %d errno=%d\n", child, errno);
		return 1;
	}
	/* No child exists to wait for, and none holds the write end: closing
	 * the only one ends the pipe. */
	if (chdir("/") != 0 || !fails(wait4(-1, &status, WNOHANG, NULL), ECHILD) || close(fds[1]) != 0 ||
	    read(fds[0], &byte, 1) != 0) {
		printf("fork fault failed: a child survived errno=%d\n", errno);
		return 1;
	}
	child = fork();
	if (child == 0)
		_exit(7);
	if (child < 0 || wait4(child, &status, 0, NULL) != child || !WIFEXITED(status) || WEXITSTATUS(status) != 7) {
		printf("fork fault failed: the next fork errno=%d\n", errno);
		return 1;
	}
	printf("fork fault ok\n");
	return 0;
}

/* GoOS validation builds only. The VFS dies when it is asked to prepare
 * this file as an executable, in the middle of execve. */
#define EXEC_CRASH_PATH "/tmp/.validation-vfs-exec-crash"

/* touch_image reads one byte of every page of every PT_LOAD segment. The
 * segments need not be contiguous: the linker leaves an unmapped page
 * between them when a section asks for page alignment. */
static void touch_image(void)
{
	const Elf64_Phdr *headers = (const Elf64_Phdr *)getauxval(AT_PHDR);
	unsigned long count = getauxval(AT_PHNUM), index;
	volatile char sink = 0;

	for (index = 0; headers && index < count; index++) {
		uintptr_t page, last;

		if (headers[index].p_type != PT_LOAD || headers[index].p_memsz == 0)
			continue;
		page = headers[index].p_vaddr & ~(uintptr_t)4095;
		last = headers[index].p_vaddr + headers[index].p_memsz - 1;
		for (; page <= last; page += 4096)
			sink += *(volatile char *)page;
	}
	(void)sink;
}
static int exec_loss_canary = 0x5a;

/* GoOS validation builds only. The VFS completes this persistent open and
 * dies before sending its reply. The failed call must release its reserved
 * descriptor, while the dead VFS session must never become usable again. */
#define OPEN_CRASH_PATH "/home/demo/.validation-vfs-open-crash"

static int open_vfs_loss_test(void)
{
	int fd, fds[2] = {-1, -1};

	if (!on_goos())
		return 1;
	/* The VFS death must not make the result depend on another image page. */
	touch_image();
	fflush(stdout);
	errno = 0;
	fd = open(OPEN_CRASH_PATH, O_RDWR | O_CREAT | O_EXCL, 0600);
	if (fd != -1 || errno != EIO) {
		printf("open vfs loss failed: fd=%d errno=%d\n", fd, errno);
		return 1;
	}
	/* open reserved the lowest free descriptor before issuing OperationOpen.
	 * Peer death must cancel that reservation before the syscall returns. */
	if (!fails(fcntl(3, F_GETFD), EBADF) || pipe(fds) != 0 || fds[0] != 3 || fds[1] != 4 ||
	    close(fds[0]) != 0 || close(fds[1]) != 0) {
		printf("open vfs loss failed: fd cleanup %d,%d errno=%d\n", fds[0], fds[1], errno);
		return 1;
	}
	errno = 0;
	fd = open(IMAGE, O_RDONLY);
	if (fd != -1 || errno != EIO) {
		printf("open vfs loss failed: reused session fd=%d errno=%d\n", fd, errno);
		return 1;
	}
	puts("open vfs loss: EIO, fd cleanup, session EIO");
	return 0;
}

static int exec_vfs_loss_test(void)
{
	char *arguments[] = {EXEC_CRASH_PATH, NULL};
	char cwd[16], *heap = malloc(32);
	pid_t pid = getpid();
	int kept, file;

	if (!on_goos() || !heap)
		return 1;
	strcpy(heap, "heap");
	/* The image pages in from the VFS on first touch. Every page is read
	 * now, while the VFS still answers. */
	touch_image();
	kept = open(IMAGE, O_RDONLY);
	file = open(EXEC_CRASH_PATH, O_CREAT | O_TRUNC | O_WRONLY, 0755);
	if (kept < 0 || file < 0 || write(file, "\177ELF", 4) != 4 || close(file) != 0 || chdir("/tmp") != 0)
		return 1;
	fflush(stdout);
	if (execve(EXEC_CRASH_PATH, arguments, NULL) != -1 || errno != EIO) {
		printf("exec vfs loss failed: errno=%d\n", errno);
		return 1;
	}
	/* The old image still runs: same PID, memory, descriptors, and cwd. */
	if (getpid() != pid || exec_loss_canary != 0x5a || strcmp(heap, "heap") || fcntl(kept, F_GETFD) != 0 ||
	    fcntl(1, F_GETFD) != 0 || !getcwd(cwd, sizeof cwd) || strcmp(cwd, "/tmp")) {
		printf("exec vfs loss failed: state changed\n");
		return 1;
	}
	printf("exec vfs loss ok errno=%d\n", EIO);
	return 0;
}

/* XMM0, XMM1, XMM7, and XMM15 carry one 16-byte pattern each, MXCSR rounds
 * toward zero, and the x87 control word selects 53-bit precision. */
static unsigned char fp_in[64], fp_out[64];
static volatile int fp_nested_ok, fp_seen;

#define FP_MXCSR 0x7f80u
#define FP_FCW 0x027fu

/* Loads XMM0, XMM1, XMM7, XMM15 from fp_in, MXCSR, and the x87 control
 * word, makes one system call inside the same asm block, and stores the state
 * the return gives back in fp_out, *mxcsr, and *fcw. */
static long fp_syscall(long number, long first, long second, unsigned int mxcsr_in, unsigned short fcw_in,
		       unsigned int *mxcsr, unsigned short *fcw)
{
	unsigned int mx = mxcsr_in;
	unsigned short cw = fcw_in;
	long result;

	__asm__ volatile("ldmxcsr %[mx]\n\tfldcw %[cw]\n\t"
			 "movdqu 0(%[in]), %%xmm0\n\tmovdqu 16(%[in]), %%xmm1\n\t"
			 "movdqu 32(%[in]), %%xmm7\n\tmovdqu 48(%[in]), %%xmm15\n\t"
			 "syscall\n\t"
			 "movdqu %%xmm0, 0(%[out])\n\tmovdqu %%xmm1, 16(%[out])\n\t"
			 "movdqu %%xmm7, 32(%[out])\n\tmovdqu %%xmm15, 48(%[out])\n\t"
			 "stmxcsr %[mx]\n\tfnstcw %[cw]"
			 : "=a"(result), [mx] "+m"(mx), [cw] "+m"(cw)
			 : "a"(number), "D"(first), "S"(second), [in] "r"(fp_in), [out] "r"(fp_out)
			 : "rcx", "r11", "memory", "xmm0", "xmm1", "xmm7", "xmm15");
	*mxcsr = mx;
	*fcw = cw;
	return result;
}

/* Signals the calling thread with the state loaded. */
static long fp_signal(long signal, unsigned int *mxcsr, unsigned short *fcw)
{
	return fp_syscall(SYS_tkill, getpid(), signal, FP_MXCSR, FP_FCW, mxcsr, fcw);
}

static void fp_clobber(void)
{
	unsigned int mx = 0x1f80;
	unsigned short cw = 0x037f;

	__asm__ volatile("pcmpeqb %%xmm0, %%xmm0\n\tpxor %%xmm1, %%xmm1\n\t"
			 "pcmpeqb %%xmm7, %%xmm7\n\tpxor %%xmm15, %%xmm15\n\t"
			 "ldmxcsr %[mx]\n\tfldcw %[cw]"
			 :
			 : [mx] "m"(mx), [cw] "m"(cw)
			 : "xmm0", "xmm1", "xmm7", "xmm15");
}

static void fp_clobber_handler(int number)
{
	(void)number;
	fp_seen++;
	fp_clobber();
}

/* Runs a second signal inside the first handler and checks that its own
 * state comes back, then clobbers everything before it returns. */
static void fp_outer_handler(int number)
{
	unsigned char saved[64];
	unsigned int mxcsr;
	unsigned short fcw;

	(void)number;
	memcpy(saved, fp_in, sizeof saved);
	for (int index = 0; index < 64; index++)
		fp_in[index] = (unsigned char)(0xa0 + index);
	fp_signal(SIGUSR2, &mxcsr, &fcw);
	fp_nested_ok = !memcmp(fp_out, fp_in, sizeof fp_out) && mxcsr == FP_MXCSR && fcw == FP_FCW;
	memcpy(fp_in, saved, sizeof saved);
	fp_clobber();
}

/* Rewrites the saved XMM1 image: offset 160 holds XMM0, 176 XMM1. */
static void fp_edit_handler(int number, siginfo_t *info, void *context)
{
	unsigned char *image = (unsigned char *)((ucontext_t *)context)->uc_mcontext.fpregs;

	(void)number;
	(void)info;
	memset(image + 176, 0x3c, 16);
	fp_clobber();
}

static void fp_null_handler(int number, siginfo_t *info, void *context)
{
	(void)number;
	(void)info;
	((ucontext_t *)context)->uc_mcontext.fpregs = NULL;
}

static unsigned long fp_bad_address;

static void fp_bad_pointer_handler(int number, siginfo_t *info, void *context)
{
	(void)number;
	(void)info;
	((ucontext_t *)context)->uc_mcontext.fpregs = (void *)fp_bad_address;
}

static void fp_bad_mxcsr_handler(int number, siginfo_t *info, void *context)
{
	unsigned char *image = (unsigned char *)((ucontext_t *)context)->uc_mcontext.fpregs;

	(void)number;
	(void)info;
	memset(image + 24, 0xff, 4);
}

static int fp_bad_child(void)
{
	unsigned int mxcsr;
	unsigned short fcw;

	if (set_action(SIGUSR1, fp_bad_mxcsr_handler, 0) != 0 ||
	    (fp_bad_address != 0 && set_action(SIGUSR1, fp_bad_pointer_handler, 0) != 0))
		return 2;
	fp_signal(SIGUSR1, &mxcsr, &fcw);
	/* Reserved MXCSR bits are cleared, as Linux clears them. */
	return mxcsr >> 16 == 0 ? 3 : 4;
}

/* State unlike both the initial state and the signal tests' state: MXCSR
 * rounds down with flush-to-zero and every exception masked, and the x87
 * control word selects 24-bit precision. */
#define FP_PLAIN_MXCSR 0xbf80u
#define FP_PLAIN_FCW 0x007fu

/* Loads the plain state, makes one call, and checks that the state came back
 * as loaded. A forked child checks its own copy and exits with the verdict. */
static int fp_call_keeps_state(const char *name, long number, long first, long second)
{
	unsigned int mxcsr;
	unsigned short fcw;
	int status;
	long result;

	for (int index = 0; index < 64; index++)
		fp_in[index] = (unsigned char)(0xe1 ^ (index * 13));
	fflush(stdout);
	result = fp_syscall(number, first, second, FP_PLAIN_MXCSR, FP_PLAIN_FCW, &mxcsr, &fcw);
	int kept = !memcmp(fp_out, fp_in, sizeof fp_out) && mxcsr == FP_PLAIN_MXCSR && fcw == FP_PLAIN_FCW;
	if (number == SYS_fork && result == 0)
		_exit(kept ? 0 : 1);
	if (number == SYS_fork && (result < 0 || wait4(result, &status, 0, NULL) != result || status != 0))
		kept = 0;
	if (!kept)
		printf("fpstate failed: %s mxcsr=%#x fcw=%#x result=%ld\n", name, mxcsr, fcw, result);
	return kept;
}

static int fpstate_test(void)
{
	struct timespec nap = {0, 30 * 1000 * 1000};
	unsigned int mxcsr;
	unsigned short fcw;
	char *pages;
	int status;

	fflush(stdout);
	/* A call that returns at once, one that sleeps in the scheduler, and a
	 * fork child all see the caller's state. */
	if (!fp_call_keeps_state("getpid", SYS_getpid, 0, 0) ||
	    !fp_call_keeps_state("nanosleep", SYS_nanosleep, (long)&nap, 0) ||
	    !fp_call_keeps_state("fork", SYS_fork, 0, 0))
		return 1;
	for (int index = 0; index < 64; index++)
		fp_in[index] = (unsigned char)(index * 7 + 1);

	/* A handler that clobbers every register gives nothing back. */
	signal(SIGUSR1, fp_clobber_handler);
	if (fp_signal(SIGUSR1, &mxcsr, &fcw) != 0 || fp_seen != 1 || memcmp(fp_out, fp_in, sizeof fp_out) ||
	    mxcsr != FP_MXCSR || fcw != FP_FCW) {
		printf("fpstate failed: clobbered mxcsr=%#x fcw=%#x seen=%d\n", mxcsr, fcw, fp_seen);
		return 1;
	}

	/* A signal inside a handler restores the handler's own state. */
	signal(SIGUSR1, fp_outer_handler);
	signal(SIGUSR2, fp_clobber_handler);
	if (fp_signal(SIGUSR1, &mxcsr, &fcw) != 0 || !fp_nested_ok || memcmp(fp_out, fp_in, sizeof fp_out) ||
	    mxcsr != FP_MXCSR || fcw != FP_FCW) {
		printf("fpstate failed: nested\n");
		return 1;
	}

	/* An edited image is what comes back. */
	set_action(SIGUSR1, fp_edit_handler, 0);
	fp_signal(SIGUSR1, &mxcsr, &fcw);
	for (int index = 0; index < 16; index++)
		if (fp_out[16 + index] != 0x3c || fp_out[index] != fp_in[index]) {
			printf("fpstate failed: edited image\n");
			return 1;
		}

	/* A null fpstate returns to the initial state. */
	set_action(SIGUSR1, fp_null_handler, 0);
	fp_signal(SIGUSR1, &mxcsr, &fcw);
	if (mxcsr != 0x1f80 || fcw != 0x037f) {
		printf("fpstate failed: null image mxcsr=%#x fcw=%#x\n", mxcsr, fcw);
		return 1;
	}

	/* An image the process cannot read, one in the kernel half, and one
	 * that runs off a mapping end the process with SIGSEGV. */
	pages = mmap(NULL, 8192, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	if (pages == MAP_FAILED || munmap(pages + 4096, 4096) != 0)
		return 1;
	unsigned long bad[] = {0x1000, 0xffff800000001000UL, (unsigned long)pages + 4096 - 256};
	for (int index = 0; index < 3; index++) {
		fp_bad_address = bad[index];
		if (!sigsegv_status(status = child_status(fp_bad_child))) {
			printf("fpstate failed: bad image %d status=%#x\n", index, status);
			return 1;
		}
	}
	/* What a Linux kernel does with them depends on the CPU, which may fault
	 * on the load; an emulated one may not. GoOS clears them on any CPU. */
	fp_bad_address = 0;
	if (on_goos() && (status = child_status(fp_bad_child)) != 3 << 8) {
		printf("fpstate failed: reserved MXCSR status=%#x\n", status);
		return 1;
	}
	signal(SIGUSR1, SIG_DFL);
	signal(SIGUSR2, SIG_DFL);
	printf("fpstate ok\n");
	return 0;
}

/* Two pages of initialized data. The first is made read-only the way glibc
 * protects its relocated data (PT_GNU_RELRO) before main; the second stays
 * writable. */
static char libc_relro[2 * 4096] __attribute__((aligned(4096))) = {1};

struct probe_robust_list_head {
	void *list;
	long offset;
	void *pending;
};

#define PROBE_FUTEX_WAIT_PRIVATE 128
#define PROBE_FUTEX_WAKE_PRIVATE 129

static int libc_test(void)
{
	struct probe_robust_list_head head = {&head, 0, NULL};
	unsigned int words[2] = {1, 1};
	struct timeval tv;
	struct sysinfo info;
	long now, stored = 0;
	mode_t previous;
	char link[16];

	libc_relro[4096] = 2;
	if (mprotect(libc_relro, 4096, PROT_READ) != 0 || libc_relro[0] != 1) {
		printf("libc failed: mprotect of the image errno=%d\n", errno);
		return 1;
	}
	libc_relro[4096] = 3;
	if (libc_relro[4096] != 3) {
		printf("libc failed: the page after the read-only one\n");
		return 1;
	}
	errno = 0;
	if ((syscall(SYS_set_robust_list, &head, sizeof head) != 0 && errno != ENOSYS) ||
	    !fails(syscall(SYS_set_robust_list, &head, sizeof head - 1), EINVAL)) {
		printf("libc failed: set_robust_list\n");
		return 1;
	}
	previous = syscall(SYS_umask, 027);
	if (syscall(SYS_umask, previous) != 027 || syscall(SYS_umask, previous) != previous) {
		printf("libc failed: umask\n");
		return 1;
	}
	if (!fails(syscall(SYS_readlink, "/", link, sizeof link), EINVAL) ||
	    !fails(syscall(SYS_readlink, "/no-such-link", link, sizeof link), ENOENT) ||
	    !fails(syscall(SYS_readlink, "/", link, 0), EINVAL) ||
	    !fails(syscall(SYS_readlinkat, AT_FDCWD, "/no-such-link", link, sizeof link), ENOENT)) {
		printf("libc failed: readlink\n");
		return 1;
	}
	if (syscall(SYS_futex, &words[0], PROBE_FUTEX_WAKE_PRIVATE, 1, NULL, NULL, 0) != 0 ||
	    !fails(syscall(SYS_futex, &words[0], PROBE_FUTEX_WAIT_PRIVATE, 2, NULL, NULL, 0), EAGAIN) ||
	    !fails(syscall(SYS_futex, (char *)&words[0] + 1, PROBE_FUTEX_WAKE_PRIVATE, 1, NULL, NULL, 0), EINVAL)) {
		printf("libc failed: futex\n");
		return 1;
	}
	if (syscall(SYS_gettimeofday, &tv, NULL) != 0 || tv.tv_usec < 0 || tv.tv_usec >= 1000000 ||
	    syscall(SYS_gettimeofday, NULL, NULL) != 0) {
		printf("libc failed: gettimeofday\n");
		return 1;
	}
	now = syscall(SYS_time, &stored);
	if (now <= 0 || stored != now || now < tv.tv_sec || now > tv.tv_sec + 2) {
		printf("libc failed: time %ld stored %ld timeval %ld\n", now, stored, (long)tv.tv_sec);
		return 1;
	}
	if (syscall(SYS_sysinfo, &info) != 0 || info.mem_unit < 1 || info.totalram == 0 ||
	    info.freeram > info.totalram || info.procs < 1) {
		printf("libc failed: sysinfo\n");
		return 1;
	}
	printf("libc ok\n");
	return 0;
}

/* Three threads add to one counter under a mutex and report through a
 * condition; the main thread waits for all three, then joins them. Each
 * thread has its own TID and its own copy of a thread-local variable. */
#define PROBE_THREADS 3
#define PROBE_ROUNDS 2000

static pthread_mutex_t probe_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t probe_done = PTHREAD_COND_INITIALIZER;
static long probe_counter;
static int probe_finished;
static pid_t probe_tids[PROBE_THREADS];
static __thread long probe_local = 7;

static void *probe_worker(void *argument)
{
	long index = (long)argument, round;

	probe_local = 100 + index;
	probe_tids[index] = syscall(SYS_gettid);
	for (round = 0; round < PROBE_ROUNDS; round++) {
		pthread_mutex_lock(&probe_lock);
		probe_counter++;
		pthread_mutex_unlock(&probe_lock);
		if (round % 256 == 0)
			sched_yield();
	}
	pthread_mutex_lock(&probe_lock);
	probe_finished++;
	pthread_cond_signal(&probe_done);
	pthread_mutex_unlock(&probe_lock);
	return (void *)(probe_local * 2);
}

static void *probe_exit_group(void *argument)
{
	(void)argument;
	syscall(SYS_exit_group, 42);
	return NULL;
}

/* Two threads checksum their own stack buffers for a few seconds, long
 * enough for the timer to switch between them many times, and compare
 * every round with the first. A register, SSE, or stack value lost across
 * a switch shows as a different sum. */
static void *probe_grind(void *argument)
{
	unsigned char buffer[64 * 1024];
	unsigned long seed = (unsigned long)argument, first = 0, sum, round, index;
	struct timespec start, now;

	clock_gettime(CLOCK_MONOTONIC, &start);
	for (round = 0;; round++) {
		for (index = 0; index < sizeof buffer; index++)
			buffer[index] = (unsigned char)(index * 31 + seed);
		memmove(buffer + 1, buffer, sizeof buffer - 1);
		sum = 0;
		for (index = 0; index < sizeof buffer; index++)
			sum = sum * 131 + buffer[index] + (double)index * 0.5;
		if (round == 0)
			first = sum;
		else if (sum != first)
			return (void *)1;
		clock_gettime(CLOCK_MONOTONIC, &now);
		if (now.tv_sec - start.tv_sec >= 3)
			return round > 1 ? NULL : (void *)2;
	}
}

/* A thread writes a file while another reads a different one, many times
 * over. Every byte read must be the reader's file and every byte written
 * the writer's: the two calls may not share a buffer in the kernel. */
static void *probe_writer(void *argument)
{
	char block[4096];
	int fd = open((const char *)argument, O_CREAT | O_TRUNC | O_WRONLY, 0644), round;

	if (fd < 0)
		return (void *)1;
	memset(block, 'w', sizeof block);
	for (round = 0; round < 64; round++)
		if (write(fd, block, sizeof block) != sizeof block)
			return (void *)2;
	return close(fd) == 0 ? NULL : (void *)3;
}

static int probe_file_io(void)
{
	char block[4096], *dir = getcwd(NULL, 0);
	static char reader_path[64], writer_path[64];
	pthread_t writer;
	void *result;
	int fd, round, index;

	snprintf(reader_path, sizeof reader_path, "%s/threads-read", dir ? dir : "/tmp");
	snprintf(writer_path, sizeof writer_path, "%s/threads-write", dir ? dir : "/tmp");
	free(dir);
	fd = open(reader_path, O_CREAT | O_TRUNC | O_RDWR, 0644);
	memset(block, 'r', sizeof block);
	for (round = 0; fd >= 0 && round < 64; round++)
		if (write(fd, block, sizeof block) != sizeof block)
			return 1;
	if (fd < 0 || pthread_create(&writer, NULL, probe_writer, writer_path) != 0)
		return 1;
	for (round = 0; round < 64; round++) {
		if (pread(fd, block, sizeof block, (off_t)round * sizeof block) != sizeof block)
			return 1;
		for (index = 0; index < (int)sizeof block; index++)
			if (block[index] != 'r')
				return 1;
	}
	if (pthread_join(writer, &result) != 0 || result != NULL || close(fd) != 0)
		return 1;
	fd = open(writer_path, O_RDONLY);
	for (round = 0; fd >= 0 && round < 64; round++) {
		if (read(fd, block, sizeof block) != sizeof block)
			return 1;
		for (index = 0; index < (int)sizeof block; index++)
			if (block[index] != 'w')
				return 1;
	}
	unlink(reader_path);
	unlink(writer_path);
	return fd < 0 || close(fd) != 0;
}

static volatile sig_atomic_t probe_raised;

static void probe_on_usr1(int signal)
{
	(void)signal;
	probe_raised = 1;
}

/* raise in a thread is tgkill(PID, TID): the signal reaches the process. */
static void *probe_raiser(void *argument)
{
	(void)argument;
	return raise(SIGUSR1) == 0 ? NULL : (void *)1;
}

static int threads_test(void)
{
	pthread_t workers[PROBE_THREADS];
	pid_t pid = getpid(), tid = syscall(SYS_gettid), child;
	void *result;
	long index;
	int status;

	if (tid != pid) {
		printf("threads failed: main TID %d is not the PID %d\n", tid, pid);
		return 1;
	}
	for (index = 0; index < PROBE_THREADS; index++)
		if (pthread_create(&workers[index], NULL, probe_worker, (void *)index) != 0) {
			printf("threads failed: create %ld\n", index);
			return 1;
		}
	pthread_mutex_lock(&probe_lock);
	while (probe_finished < PROBE_THREADS)
		pthread_cond_wait(&probe_done, &probe_lock);
	pthread_mutex_unlock(&probe_lock);
	for (index = 0; index < PROBE_THREADS; index++) {
		if (pthread_join(workers[index], &result) != 0 || (long)result != 2 * (100 + index)) {
			printf("threads failed: join %ld\n", index);
			return 1;
		}
		if (probe_tids[index] == pid || probe_tids[index] <= 0 ||
		    (index > 0 && probe_tids[index] == probe_tids[index - 1])) {
			printf("threads failed: TIDs %d %d %d\n", probe_tids[0], probe_tids[1], probe_tids[2]);
			return 1;
		}
	}
	if (probe_counter != PROBE_THREADS * PROBE_ROUNDS || probe_local != 7 || getpid() != pid) {
		printf("threads failed: counter %ld local %ld\n", probe_counter, probe_local);
		return 1;
	}
	printf("threads joined: %d threads %d rounds\n", PROBE_THREADS, PROBE_ROUNDS);
	{
		pthread_t grinders[2];

		for (index = 0; index < 2; index++)
			if ((status = pthread_create(&grinders[index], NULL, probe_grind, (void *)(index + 3))) != 0) {
				printf("threads failed: create grinder %ld: %d\n", index, status);
				return 1;
			}
		probe_grind((void *)9);
		for (index = 0; index < 2; index++)
			if (pthread_join(grinders[index], &result) != 0 || result != NULL) {
				printf("threads failed: grinder %ld result %ld\n", index, (long)result);
				return 1;
			}
		printf("threads preempted: state kept\n");
	}
	if (probe_file_io() != 0) {
		printf("threads failed: concurrent file I/O\n");
		return 1;
	}
	printf("threads file I/O: kept apart\n");
	{
		pthread_t raiser;
		struct sigaction action = {0};

		action.sa_handler = probe_on_usr1;
		if (sigaction(SIGUSR1, &action, NULL) != 0 || pthread_create(&raiser, NULL, probe_raiser, NULL) != 0 ||
		    pthread_join(raiser, &result) != 0 || result != NULL) {
			printf("threads failed: raise in a thread\n");
			return 1;
		}
		while (!probe_raised)
			sched_yield();
		printf("threads signal: delivered\n");
	}
	/* exit_group from a thread ends the whole process with its status. */
	fflush(stdout);
	child = fork();
	if (child == 0) {
		pthread_t ender;

		pthread_create(&ender, NULL, probe_exit_group, NULL);
		for (;;)
			pause();
	}
	if (child < 0 || wait4(child, &status, 0, NULL) != child || !WIFEXITED(status) || WEXITSTATUS(status) != 42) {
		printf("threads failed: exit_group from a thread, status %#x\n", status);
		return 1;
	}
	printf("threads ok\n");
	return 0;
}

/* smp runs on every online processor at once. Workers record the
 * processors getcpu reports and whether another worker computed on another
 * processor at the same moment, so the result proves parallel execution
 * rather than threads that merely completed. */
#define SMP_WORKERS 16
#define SMP_SECONDS 3
/* A Linux process has eight tasks on GoOS: the main thread and seven more. */
#define SMP_THREADS 7

static int smp_count;
static volatile int smp_go, smp_stop;
static volatile int smp_inside[SMP_WORKERS];
static volatile int smp_where[SMP_WORKERS];
static unsigned long smp_seen[SMP_WORKERS];
static int smp_overlap[SMP_WORKERS];
static int smp_fpu_bad;

static int smp_cpu(void)
{
	unsigned cpu = 0;

	if (syscall(SYS_getcpu, &cpu, NULL, NULL) != 0)
		return -1;
	return (int)cpu;
}

static long smp_elapsed_ms(const struct timespec *start)
{
	struct timespec now;

	clock_gettime(CLOCK_MONOTONIC, &now);
	return (now.tv_sec - start->tv_sec) * 1000 + (now.tv_nsec - start->tv_nsec) / 1000000;
}

/* One slice of SSE work with a known answer. A state lost across a
 * preemption or a move to another processor shows as a different sum. The
 * worker's progress counter advances while it computes. */
static volatile unsigned long smp_progress[SMP_WORKERS];

static double smp_slice(int seed)
{
	volatile double sum = 0;
	int index;

	for (index = 1; index < 20000; index++) {
		sum += (double)(index ^ seed) / (double)index;
		if (index % 512 == 0 && seed < SMP_WORKERS)
			smp_progress[seed]++;
	}
	return sum;
}

static long smp_now_us(void)
{
	struct timespec now;

	clock_gettime(CLOCK_MONOTONIC, &now);
	return now.tv_sec * 1000000 + now.tv_nsec / 1000;
}

/* smp_watch reports whether worker other computed on another processor
 * during a window shorter than half a scheduler tick in which this thread
 * stayed on cpu. A thread that lost its processor to another task would be
 * away for a whole tick, so both ran at the same moment. */
static int smp_watch(int other, int cpu)
{
	unsigned long before, after;
	long start = smp_now_us(), spin;

	if (!__atomic_load_n(&smp_inside[other], __ATOMIC_SEQ_CST) || smp_where[other] == cpu)
		return 0;
	before = smp_progress[other];
	for (spin = 0; spin < 2000; spin++)
		__asm__ volatile("pause");
	after = smp_progress[other];
	return after != before && smp_now_us() - start < 5000 && smp_where[other] != cpu && smp_cpu() == cpu;
}

static void *smp_worker(void *argument)
{
	long self = (long)argument;
	double expected = smp_slice((int)self + SMP_WORKERS);
	struct timespec start, nap = {0, 2000000};
	int cpu, other, round = 0;

	while (!smp_go)
		sched_yield();
	clock_gettime(CLOCK_MONOTONIC, &start);
	while (!smp_stop && smp_elapsed_ms(&start) < SMP_SECONDS * 1000) {
		cpu = smp_cpu();
		if (cpu < 0 || cpu >= 64)
			return (void *)1;
		smp_seen[self] |= 1ul << cpu;
		smp_where[self] = cpu;
		__atomic_store_n(&smp_inside[self], 1, __ATOMIC_SEQ_CST);
		if (smp_slice((int)self) != smp_slice((int)self) || smp_slice((int)self + SMP_WORKERS) != expected)
			__atomic_store_n(&smp_fpu_bad, 1, __ATOMIC_SEQ_CST);
		for (other = 0; other < smp_count; other++)
			if (other != self && smp_watch(other, cpu))
				smp_overlap[self]++;
		__atomic_store_n(&smp_inside[self], 0, __ATOMIC_SEQ_CST);
		/* A short sleep now and then lets the scheduler place the worker
		 * again, on whichever processor is free. */
		if (++round % 16 == 0)
			nanosleep(&nap, NULL);
	}
	return NULL;
}

/* Threads take one mutex and pass one condition back and forth. */
#define SMP_LOCK_ROUNDS 20000
static pthread_mutex_t smp_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t smp_turn = PTHREAD_COND_INITIALIZER;
static long smp_counter;
static int smp_token;

static void *smp_contender(void *argument)
{
	long self = (long)argument, round;

	for (round = 0; round < SMP_LOCK_ROUNDS; round++) {
		pthread_mutex_lock(&smp_lock);
		smp_counter++;
		pthread_mutex_unlock(&smp_lock);
	}
	for (round = 0; round < 200; round++) {
		pthread_mutex_lock(&smp_lock);
		while (smp_token != self % 2)
			pthread_cond_wait(&smp_turn, &smp_lock);
		smp_token = !smp_token;
		pthread_cond_broadcast(&smp_turn);
		pthread_mutex_unlock(&smp_lock);
	}
	return NULL;
}

/* A page is discarded and written again at one address while another
 * thread reads it on another processor. Each discard frees the physical
 * page and the next write faults in a fresh one, so after a new value is
 * published the reader must see it, or zero: an old translation would show
 * an older value, or the bytes of whoever has the freed page now. */
#define SMP_REMAPS 400
static volatile unsigned long *smp_page;
static volatile int smp_generation, smp_reader_bad, smp_reader_done;

static void *smp_reader(void *argument)
{
	int seen;
	unsigned long value;

	(void)argument;
	while (!__atomic_load_n(&smp_reader_done, __ATOMIC_ACQUIRE)) {
		seen = __atomic_load_n(&smp_generation, __ATOMIC_ACQUIRE);
		if (seen <= 0)
			continue;
		value = smp_page[0];
		if (value < (unsigned long)seen && value != 0)
			smp_reader_bad = 1;
	}
	return NULL;
}

static int smp_remap(void)
{
	void *address = mmap(NULL, 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	pthread_t reader;
	int round;

	if (address == MAP_FAILED)
		return 2;
	smp_page = address;
	smp_page[0] = 1;
	__atomic_store_n(&smp_generation, 1, __ATOMIC_RELEASE);
	if (pthread_create(&reader, NULL, smp_reader, NULL) != 0)
		return 2;
	for (round = 2; round < SMP_REMAPS; round++) {
		if (madvise(address, 4096, MADV_DONTNEED) != 0)
			return 2;
		smp_page[0] = (unsigned long)round;
		__atomic_store_n(&smp_generation, round, __ATOMIC_RELEASE);
		if (round % 4 == 0 && (mprotect(address, 4096, PROT_READ) != 0 || mprotect(address, 4096, PROT_READ | PROT_WRITE) != 0))
			return 2;
	}
	__atomic_store_n(&smp_reader_done, 1, __ATOMIC_RELEASE);
	pthread_join(reader, NULL);
	munmap(address, 4096);
	return smp_reader_bad;
}

/* Several threads touch the same untouched pages of one mapping at once:
 * every fault but the first finds the page already there. */
#define SMP_FAULT_PAGES 64
static volatile unsigned char *smp_lazy;
static volatile int smp_fault_go;

static void *smp_toucher(void *argument)
{
	long self = (long)argument;
	int page;

	while (!smp_fault_go)
		;
	for (page = 0; page < SMP_FAULT_PAGES; page++)
		smp_lazy[page * 4096 + self] = (unsigned char)(self + 1);
	return NULL;
}

/* A child creates spinning threads and calls execve: every thread must be
 * gone before the new image runs, and the new image must start. */
static void *smp_spinner(void *argument)
{
	(void)argument;
	for (;;)
		smp_slice(SMP_WORKERS);
	return NULL;
}

static int smp_exec_with_threads(void)
{
	char *arguments[] = {"/system/linux/hello", NULL};
	pid_t child;
	int status, index;

	fflush(stdout);
	child = fork();
	if (child == 0) {
		pthread_t spinner;

		for (index = 0; index < 3; index++)
			pthread_create(&spinner, NULL, smp_spinner, NULL);
		execv(arguments[0], arguments);
		_exit(9);
	}
	return child < 0 || wait4(child, &status, 0, NULL) != child || !WIFEXITED(status) || WEXITSTATUS(status) != 0;
}

/* smp_speedup times a fixed amount of SSE work done by one thread, then the
 * same work split over threads threads, and returns the ratio in tenths. It
 * is a coarse sanity figure, not a pass mark: host load moves it. */
#define SMP_UNITS 96

static void *smp_units(void *argument)
{
	long units = (long)argument, index;

	for (index = 0; index < units; index++)
		smp_slice(SMP_WORKERS);
	return NULL;
}

static long smp_speedup(int threads)
{
	pthread_t helpers[SMP_WORKERS];
	long start, single, parallel;
	int index;

	start = smp_now_us();
	smp_units((void *)(long)SMP_UNITS);
	single = smp_now_us() - start;
	start = smp_now_us();
	for (index = 0; index < threads; index++)
		if (pthread_create(&helpers[index], NULL, smp_units, (void *)(long)(SMP_UNITS / threads)) != 0)
			return 0;
	for (index = 0; index < threads; index++)
		pthread_join(helpers[index], NULL);
	parallel = smp_now_us() - start;
	return parallel > 0 ? single * 10 / parallel : 0;
}

/* smp_affinity limits the calling thread to one processor and checks that
 * it runs nowhere else, that a thread made before keeps its own mask, and
 * that an empty mask is refused. Widened to two processors while a thread
 * pinned to the first keeps it busy, the caller moves to the second. The
 * kernel need not move it at once, so the check runs until a deadline. */
static volatile int affinity_stop, affinity_tid;

/* The bystander sleeps between looks, so the processors it may use go idle
 * and the widened caller has somewhere to go. */
static void *affinity_bystander(void *argument)
{
	struct timespec nap = {0, 2000000};

	(void)argument;
	__atomic_store_n(&affinity_tid, (int)syscall(SYS_gettid), __ATOMIC_SEQ_CST);
	while (!__atomic_load_n(&affinity_stop, __ATOMIC_SEQ_CST))
		nanosleep(&nap, NULL);
	return NULL;
}

static void *affinity_hog(void *argument)
{
	unsigned long mask = (unsigned long)argument;

	if (syscall(SYS_sched_setaffinity, 0, sizeof mask, &mask) != 0)
		return (void *)1;
	while (!__atomic_load_n(&affinity_stop, __ATOMIC_SEQ_CST))
		smp_slice(SMP_WORKERS);
	return NULL;
}

static int smp_affinity_fail(const char *step)
{
	printf("smp failed: affinity %s\n", step);
	__atomic_store_n(&affinity_stop, 1, __ATOMIC_SEQ_CST);
	return 1;
}

static int smp_affinity(unsigned long online)
{
	unsigned long mask = 0, one, pair, empty = 0;
	struct timespec nap = {0, 1000000};
	pthread_t bystander, hog;
	int target, second, round, moved = 0;
	long start;

	if (syscall(SYS_sched_getaffinity, 0, sizeof mask, &mask) != sizeof mask || mask != online)
		return smp_affinity_fail("read");
	if ((online & (online - 1)) == 0) {
		printf("smp affinity: one processor\n");
		return 0;
	}
	target = 63 - __builtin_clzl(online);
	second = __builtin_ctzl(online);
	one = 1ul << target;
	pair = one | 1ul << second;
	if (pthread_create(&bystander, NULL, affinity_bystander, NULL) != 0)
		return smp_affinity_fail("bystander");
	while (!__atomic_load_n(&affinity_tid, __ATOMIC_SEQ_CST))
		sched_yield();
	if (syscall(SYS_sched_setaffinity, 0, sizeof one, &one) != 0)
		return smp_affinity_fail("restrict");
	for (round = 0; round < 2000; round++) {
		if (smp_cpu() != target)
			return smp_affinity_fail("ran outside its mask");
		if (round % 64 == 0)
			sched_yield();
		if (round % 400 == 0)
			nanosleep(&nap, NULL);
	}
	mask = 0;
	if (syscall(SYS_sched_getaffinity, 0, sizeof mask, &mask) != sizeof mask || mask != one)
		return smp_affinity_fail("read back");
	mask = 0;
	if (syscall(SYS_sched_getaffinity, affinity_tid, sizeof mask, &mask) != sizeof mask || mask != online)
		return smp_affinity_fail("bystander mask");
	if (syscall(SYS_sched_setaffinity, 0, sizeof empty, &empty) != -1 || errno != EINVAL)
		return smp_affinity_fail("empty mask");
	if (pthread_create(&hog, NULL, affinity_hog, (void *)one) != 0)
		return smp_affinity_fail("hog");
	if (syscall(SYS_sched_setaffinity, 0, sizeof pair, &pair) != 0)
		return smp_affinity_fail("widen");
	start = smp_now_us();
	while (!moved && smp_now_us() - start < 3000000) {
		smp_slice(SMP_WORKERS);
		sched_yield();
		moved = smp_cpu() == second;
	}
	__atomic_store_n(&affinity_stop, 1, __ATOMIC_SEQ_CST);
	pthread_join(hog, NULL);
	pthread_join(bystander, NULL);
	if (!moved)
		return smp_affinity_fail("never moved after widening");
	if (syscall(SYS_sched_setaffinity, 0, sizeof online, &online) != 0)
		return smp_affinity_fail("restore");
	printf("smp affinity: held to cpu %d for %d checks, moved to cpu %d after widening\n", target, round, second);
	return 0;
}

/* smp_pinned runs one CPU-bound worker pinned to each processor, up to
 * four: each must make progress and run only on its own processor. */
#define PINNED_WORKERS 4

static volatile int pinned_go;
static volatile unsigned long pinned_progress[PINNED_WORKERS];
static volatile int pinned_strayed[PINNED_WORKERS];

static void *pinned_worker(void *argument)
{
	long index = (long)argument & 0xff, cpu = (long)argument >> 8;
	unsigned long mask = 1ul << cpu;
	long start;

	if (syscall(SYS_sched_setaffinity, 0, sizeof mask, &mask) != 0)
		return (void *)1;
	while (!__atomic_load_n(&pinned_go, __ATOMIC_SEQ_CST))
		sched_yield();
	start = smp_now_us();
	while (smp_now_us() - start < 300000) {
		smp_slice(SMP_WORKERS);
		pinned_progress[index]++;
		if (smp_cpu() != cpu)
			pinned_strayed[index] = 1;
	}
	return NULL;
}

static int smp_pinned(unsigned long online)
{
	pthread_t workers[PINNED_WORKERS];
	unsigned long left = online;
	long index, count = 0;
	void *result;

	while (left != 0 && count < PINNED_WORKERS) {
		long cpu = __builtin_ctzl(left);

		left &= left - 1;
		if (pthread_create(&workers[count], NULL, pinned_worker, (void *)(cpu << 8 | count)) != 0) {
			printf("smp failed: pinned worker\n");
			return 1;
		}
		count++;
	}
	__atomic_store_n(&pinned_go, 1, __ATOMIC_SEQ_CST);
	for (index = 0; index < count; index++)
		if (pthread_join(workers[index], &result) != 0 || result != NULL || pinned_strayed[index] || pinned_progress[index] == 0) {
			printf("smp failed: pinned worker %ld strayed %d, progress %lu\n", index, pinned_strayed[index], pinned_progress[index]);
			return 1;
		}
	printf("smp pinned: %ld workers, one per processor, each stayed and ran\n", count);
	return 0;
}

/* smp_deadlines checks the timeouts of waits: a short one fires, readiness
 * beats a long one, a timeout beats readiness that comes later, a timeout
 * readiness ended never fires into a later sleep, and many timeouts on many
 * threads all expire. The scheduler tick is 10 ms, so a timeout may fire up
 * to one tick early by the monotonic clock. */
#define DEADLINE_THREADS 6
#define DEADLINE_SLACK_US 10000

static int deadline_ends[2];

static void *deadline_writer(void *argument)
{
	struct timespec pause_for = {0, 20000000};

	(void)argument;
	nanosleep(&pause_for, NULL);
	return write(deadline_ends[1], "x", 1) == 1 ? NULL : (void *)1;
}

static void *deadline_timer(void *argument)
{
	long index = (long)argument, timeout = 10 * (index + 1), start;
	int ends[2], ready;
	struct pollfd poller;

	if (pipe(ends) != 0)
		return (void *)1;
	poller.fd = ends[0];
	poller.events = POLLIN;
	start = smp_now_us();
	ready = probe_poll(&poller, 1, (int)timeout);
	close(ends[0]);
	close(ends[1]);
	return ready == 0 && smp_now_us() - start >= timeout * 1000 - DEADLINE_SLACK_US ? NULL : (void *)1;
}

static int smp_deadline_fail(const char *step)
{
	printf("smp failed: deadline %s\n", step);
	return 1;
}

static int smp_deadlines(void)
{
	struct pollfd poller;
	struct timespec sleep_for = {0, 300000000};
	pthread_t threads[DEADLINE_THREADS];
	char byte;
	long start, index;
	void *result;

	if (pipe(deadline_ends) != 0)
		return smp_deadline_fail("pipe");
	poller.fd = deadline_ends[0];
	poller.events = POLLIN;
	start = smp_now_us();
	if (probe_poll(&poller, 1, 30) != 0 || smp_now_us() - start < 30000 - DEADLINE_SLACK_US)
		return smp_deadline_fail("short timeout");
	if (write(deadline_ends[1], "x", 1) != 1)
		return smp_deadline_fail("write");
	start = smp_now_us();
	if (probe_poll(&poller, 1, 2000) != 1 || smp_now_us() - start > 1000000 || read(deadline_ends[0], &byte, 1) != 1)
		return smp_deadline_fail("readiness before a timeout");
	start = smp_now_us();
	if (pthread_create(&threads[0], NULL, deadline_writer, NULL) != 0 || probe_poll(&poller, 1, 200) != 1 ||
	    pthread_join(threads[0], &result) != 0 || result != NULL || read(deadline_ends[0], &byte, 1) != 1)
		return smp_deadline_fail("readiness during a timeout");
	/* The poll's timeout would have fired 200 ms after it began; a sleep
	 * that spans that moment must last its whole length. */
	start = smp_now_us();
	if (nanosleep(&sleep_for, NULL) != 0 || smp_now_us() - start < 300000 - DEADLINE_SLACK_US)
		return smp_deadline_fail("a finished wait's timeout fired later");
	if (probe_poll(&poller, 1, 30) != 0 || write(deadline_ends[1], "x", 1) != 1 || probe_poll(&poller, 1, 0) != 1 ||
	    read(deadline_ends[0], &byte, 1) != 1)
		return smp_deadline_fail("readiness after a timeout");
	for (index = 0; index < DEADLINE_THREADS; index++)
		if (pthread_create(&threads[index], NULL, deadline_timer, (void *)index) != 0)
			return smp_deadline_fail("timer thread");
	for (index = 0; index < DEADLINE_THREADS; index++)
		if (pthread_join(threads[index], &result) != 0 || result != NULL)
			return smp_deadline_fail("concurrent timeouts");
	close(deadline_ends[0]);
	close(deadline_ends[1]);
	printf("smp deadlines: timeouts, wakes, and %d concurrent timeouts\n", DEADLINE_THREADS);
	return 0;
}

/* kernel mode: threads and processes that stay inside the kernel, with
 * calls that take no lock in common, so several processors run kernel code
 * at once. The kernel reports the most processors it saw inside system calls
 * at the same time; the boot test reads that after this mode. */
#define KERNEL_THREADS 4
#define KERNEL_PROCESSES 2
#define KERNEL_ROUNDS 4000

static volatile int kernel_go;
static int kernel_words[KERNEL_THREADS + 1];

static void *kernel_grind(void *argument)
{
	long index = (long)argument;
	struct timespec now;
	unsigned char bytes[16];
	unsigned long mask;
	int round;

	while (!kernel_go)
		;
	for (round = 0; round < KERNEL_ROUNDS; round++)
		if (syscall(SYS_futex, &kernel_words[index], PROBE_FUTEX_WAKE_PRIVATE, 1, NULL, NULL, 0) != 0 ||
		    syscall(SYS_getpid) <= 0 || syscall(SYS_gettid) <= 0 ||
		    syscall(SYS_clock_gettime, CLOCK_MONOTONIC, &now) != 0 ||
		    syscall(SYS_getrandom, bytes, sizeof bytes, 0) != sizeof bytes ||
		    syscall(SYS_sched_getaffinity, 0, sizeof mask, &mask) != sizeof mask)
			return (void *)1;
	return NULL;
}

static int kernel_test(void)
{
	pthread_t workers[KERNEL_THREADS];
	pid_t children[KERNEL_PROCESSES];
	long index;
	int status, failed = 0;
	void *result;

	fflush(stdout);
	for (index = 0; index < KERNEL_PROCESSES; index++) {
		children[index] = fork();
		if (children[index] == 0) {
			kernel_go = 1;
			_exit(kernel_grind((void *)KERNEL_THREADS) == NULL ? 0 : 1);
		}
		if (children[index] < 0) {
			printf("kernel failed: fork\n");
			return 1;
		}
	}
	for (index = 0; index < KERNEL_THREADS; index++)
		if (pthread_create(&workers[index], NULL, kernel_grind, (void *)index) != 0) {
			printf("kernel failed: thread %ld\n", index);
			return 1;
		}
	kernel_go = 1;
	for (index = 0; index < KERNEL_THREADS; index++)
		if (pthread_join(workers[index], &result) != 0 || result != NULL)
			failed = 1;
	for (index = 0; index < KERNEL_PROCESSES; index++)
		if (wait4(children[index], &status, 0, NULL) != children[index] || !WIFEXITED(status) || WEXITSTATUS(status) != 0)
			failed = 1;
	if (failed) {
		printf("kernel failed: a worker's call failed\n");
		return 1;
	}
	printf("kernel workers: %d threads and %d processes, %d rounds of 6 calls each\n", KERNEL_THREADS, KERNEL_PROCESSES, KERNEL_ROUNDS);
	printf("kernel ok\n");
	return 0;
}

/* domains mode: the work of one program spread over the kernel's wide lock
 * domains. Two threads read and write files of their own through the VFS,
 * a third moves bytes through a pipe, and a fourth forks and reaps children.
 * Several copies with different tags, started at once, are the lock profile's
 * workload: unrelated programs doing unrelated work. */
#define DOMAINS_ROUNDS 200

static const char *domains_tag;
static volatile int domains_go;

static void *domains_files(void *argument)
{
	char path[64], block[512], back[512];
	long index = (long)argument;
	int round, fd;

	snprintf(path, sizeof path, "/tmp/domains-%s-%ld", domains_tag, index);
	memset(block, 'a' + (int)index, sizeof block);
	while (!domains_go)
		;
	for (round = 0; round < DOMAINS_ROUNDS; round++) {
		fd = open(path, O_RDWR | O_CREAT | O_TRUNC, 0644);
		if (fd < 0 || write(fd, block, sizeof block) != sizeof block || lseek(fd, 0, SEEK_SET) != 0 ||
		    read(fd, back, sizeof back) != sizeof back || memcmp(block, back, sizeof block) != 0 ||
		    lseek(fd, 0, SEEK_END) != sizeof block || close(fd) != 0)
			return (void *)1;
	}
	return unlink(path) == 0 ? NULL : (void *)1;
}

static void *domains_pipe(void *argument)
{
	int ends[2], round;
	char byte = 'p', back;

	(void)argument;
	if (pipe(ends) != 0)
		return (void *)1;
	while (!domains_go)
		;
	for (round = 0; round < DOMAINS_ROUNDS * 4; round++)
		if (write(ends[1], &byte, 1) != 1 || read(ends[0], &back, 1) != 1 || back != byte)
			return (void *)1;
	close(ends[0]);
	close(ends[1]);
	return NULL;
}

static void *domains_processes(void *argument)
{
	int round, status;

	(void)argument;
	while (!domains_go)
		;
	for (round = 0; round < DOMAINS_ROUNDS / 10; round++) {
		pid_t child = fork();

		if (child == 0)
			_exit(7);
		if (child < 0 || wait4(child, &status, 0, NULL) != child || !WIFEXITED(status) || WEXITSTATUS(status) != 7)
			return (void *)1;
	}
	return NULL;
}

static int domains_test(const char *tag)
{
	pthread_t workers[4];
	void *(*bodies[4])(void *) = {domains_files, domains_files, domains_pipe, domains_processes};
	long index;
	int failed = 0;
	void *result;

	domains_tag = tag;
	fflush(stdout);
	for (index = 0; index < 4; index++)
		if (pthread_create(&workers[index], NULL, bodies[index], (void *)index) != 0) {
			printf("domains %s failed: thread %ld\n", tag, index);
			return 1;
		}
	domains_go = 1;
	for (index = 0; index < 4; index++)
		if (pthread_join(workers[index], &result) != 0 || result != NULL)
			failed = 1;
	printf(failed ? "domains %s failed\n" : "domains %s ok\n", tag);
	return failed;
}

static int smp_test(void)
{
	pthread_t workers[SMP_WORKERS];
	unsigned long mask = 0, seen = 0;
	long index;
	int migrated = 0, overlaps = 0, status;
	void *result;

	if (syscall(SYS_sched_getaffinity, 0, sizeof mask, &mask) != sizeof mask || mask == 0) {
		printf("smp failed: sched_getaffinity\n");
		return 1;
	}
	smp_count = __builtin_popcountl(mask) + 1;
	if (smp_count > SMP_THREADS)
		smp_count = SMP_THREADS;
	printf("smp cpus: %d online\n", __builtin_popcountl(mask));
	for (index = 0; index < smp_count; index++)
		if (pthread_create(&workers[index], NULL, smp_worker, (void *)index) != 0) {
			printf("smp failed: create worker %ld\n", index);
			return 1;
		}
	smp_go = 1;
	for (index = 0; index < smp_count; index++) {
		if (pthread_join(workers[index], &result) != 0 || result != NULL) {
			printf("smp failed: worker %ld\n", index);
			return 1;
		}
		seen |= smp_seen[index];
		overlaps += smp_overlap[index];
		if (__builtin_popcountl(smp_seen[index]) > 1)
			migrated++;
	}
	printf("smp workers: %d on cpus %#lx, %d moved, %d parallel samples\n", smp_count, seen, migrated, overlaps);
	/* With fewer workers than processors, each worker must find one of its
	 * own; with more, every processor must have run one. */
	if (__builtin_popcountl(seen) < (smp_count < __builtin_popcountl(mask) ? smp_count : __builtin_popcountl(mask)) ||
	    (seen & ~mask) != 0 || (mask & (mask - 1)) != 0 && (overlaps == 0 || migrated == 0) || smp_fpu_bad) {
		printf("smp failed: cpus %#lx of %#lx, overlaps %d, moved %d, fpu %d\n", seen, mask, overlaps, migrated, smp_fpu_bad);
		return 1;
	}
	for (index = 0; index < 4; index++)
		if (pthread_create(&workers[index], NULL, smp_contender, (void *)index) != 0)
			return 1;
	for (index = 0; index < 4; index++)
		pthread_join(workers[index], NULL);
	if (smp_counter != 4 * SMP_LOCK_ROUNDS) {
		printf("smp failed: mutex counter %ld\n", smp_counter);
		return 1;
	}
	printf("smp futex: %ld locked increments\n", smp_counter);
	if ((status = smp_remap()) != 0) {
		printf("smp failed: %s\n", status == 1 ? "a reader saw a discarded page" : "discard and write");
		return 1;
	}
	smp_lazy = mmap(NULL, SMP_FAULT_PAGES * 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	if (smp_lazy == MAP_FAILED)
		return 1;
	for (index = 0; index < 4; index++)
		pthread_create(&workers[index], NULL, smp_toucher, (void *)index);
	smp_fault_go = 1;
	for (index = 0; index < 4; index++)
		pthread_join(workers[index], NULL);
	for (index = 0; index < SMP_FAULT_PAGES * 4; index++)
		if (smp_lazy[(index / 4) * 4096 + index % 4] != index % 4 + 1) {
			printf("smp failed: concurrent fault lost a write\n");
			return 1;
		}
	printf("smp vm: discards and concurrent faults kept\n");
	if (smp_affinity(mask) != 0 || smp_pinned(mask) != 0 || smp_deadlines() != 0)
		return 1;
	/* Measured before the spinners below start: they never stop. */
	{
		int threads = __builtin_popcountl(mask) > SMP_THREADS ? SMP_THREADS : __builtin_popcountl(mask);
		long tenths = smp_speedup(threads);

		printf("smp speedup: %ld.%ld with %d threads\n", tenths / 10, tenths % 10, threads);
	}
	/* fork from a process whose other threads run */
	for (index = 0; index < 4; index++)
		pthread_create(&workers[index], NULL, smp_spinner, NULL);
	for (index = 0; index < 20; index++) {
		pid_t child;

		fflush(stdout);
		child = fork();
		if (child == 0)
			_exit(smp_lazy[0] == 1 ? 3 : 4);
		if (child < 0 || wait4(child, &status, 0, NULL) != child || !WIFEXITED(status) || WEXITSTATUS(status) != 3) {
			printf("smp failed: fork from a running process\n");
			return 1;
		}
	}
	printf("smp lifecycle: 20 forks beside running threads\n");
	if (smp_exec_with_threads() != 0) {
		printf("smp failed: exec with running threads\n");
		return 1;
	}
	printf("smp exec: threads stopped\n");
	printf("smp ok\n");
	fflush(stdout);
	/* The spinners end with the process. */
	_exit(0);
}

struct credential_case {
	const char *name, *home;
	uid_t uid;
	gid_t gid, groups[2];
	int count;
};

static const struct credential_case credential_cases[] = {
	{"alice", "/home/alice", 70000, 80000, {80002}, 1},
	{"alice", "/home/alice", 70000, 80000, {80001, 80002}, 2},
	{"bob", "/home/bob", 70001, 80001, {0}, 0},
	{"user", "/home/user", 1000, 1000, {0}, 0},
};

static int credential_state(const struct credential_case *want, mode_t mask)
{
	gid_t groups[2];
	long observed = syscall(SYS_umask, mask);
	const char *home = getenv("HOME"), *user = getenv("USER"), *name = getenv("LOGNAME");
	return observed == mask && getuid() == want->uid && geteuid() == want->uid &&
	       getgid() == want->gid && getegid() == want->gid &&
	       getauxval(AT_UID) == want->uid && getauxval(AT_EUID) == want->uid &&
	       getauxval(AT_GID) == want->gid && getauxval(AT_EGID) == want->gid &&
	       getauxval(AT_SECURE) == 0 && home && user && name &&
	       !strcmp(home, want->home) && !strcmp(user, want->name) && !strcmp(name, want->name) &&
	       getgroups(0, NULL) == want->count && getgroups(2, groups) == want->count &&
	       !memcmp(groups, want->groups, (size_t)want->count * sizeof(gid_t));
}

static void *credential_thread(void *argument)
{
	return credential_state(argument, 0027) ? argument : NULL;
}

static int credentials(char *profile, int exec_child)
{
	int index = profile[0] - '0';
	if (index < 0 || index >= (int)(sizeof(credential_cases) / sizeof(credential_cases[0])) || profile[1])
		return 1;
	const struct credential_case *want = &credential_cases[index];
	if (exec_child)
		return report("credentials exec", credential_state(want, 0027));
	if (!credential_state(want, 0022) || syscall(SYS_umask, 0027) != 0022)
		return report("credentials initial", 0);
	gid_t sentinel = (gid_t)-1;
	gid_t *bad = (gid_t *)-1;
	int ok = fails(getgroups(-1, &sentinel), EINVAL) && sentinel == (gid_t)-1 &&
	         getgroups(0, bad) == want->count;
	if (want->count == 0)
		ok = ok && getgroups(1, &sentinel) == 0 && sentinel == (gid_t)-1 && getgroups(1, bad) == 0;
	if (want->count == 1)
		ok = ok && getgroups(1, &sentinel) == 1 && sentinel == want->groups[0] && fails(getgroups(1, bad), EFAULT);
	if (want->count == 2)
		ok = ok && fails(getgroups(1, &sentinel), EINVAL) && sentinel == (gid_t)-1 &&
		     fails(getgroups(1, bad), EINVAL) && fails(getgroups(2, bad), EFAULT);
	ok = ok && setuid(want->uid) == 0 && setgid(want->gid) == 0 &&
	     fails(setuid(want->uid + 1), EPERM) && fails(setgid(want->gid + 1), EPERM) &&
	     fails(setuid(0), EPERM) && fails(setgid(0), EPERM) &&
	     fails(syscall(SYS_setresuid, -1, 0, -1), ENOSYS) &&
	     fails(syscall(SYS_setresgid, -1, 0, -1), ENOSYS) && credential_state(want, 0027);
	if (!ok)
		return report("credentials syscall", 0);
	pid_t child = fork();
	if (child == 0) {
		char *args[] = {IMAGE, "credentials-exec", profile, NULL};
		if (credential_state(want, 0027))
			execv(IMAGE, args);
		_exit(1);
	}
	int status = 0;
	if (child < 0 || waitpid(child, &status, 0) != child || !WIFEXITED(status) || WEXITSTATUS(status) != 0)
		return report("credentials fork/exec", 0);
	pthread_t thread;
	void *returned = NULL;
	if (pthread_create(&thread, NULL, credential_thread, (void *)want) != 0 ||
	    pthread_join(thread, &returned) != 0 || returned != want)
		return report("credentials pthread", 0);
	return report("credentials", syscall(SYS_umask, 0022) == 0027);
}

static int same_owner_mode_inode(const struct stat *a, const struct stat *b)
{
	return a->st_dev == b->st_dev && a->st_ino == b->st_ino &&
	       a->st_uid == b->st_uid && a->st_gid == b->st_gid && a->st_mode == b->st_mode;
}

/* granted exercises the Linux creation calls on the account's granted ext4
 * directory and reports the exact stored mode/owner, which the identity-session
 * gate checks again independently with debugfs. */
static int granted(const char *base)
{
	int failed_line = 0;
	struct stat entry, sub, link_entry, original;
	int fd, dir, ok = chdir(base) == 0 && syscall(SYS_umask, 0027) == 0022;

	ok = ok && syscall(SYS_mkdir, "made-linux", 0777) == 0 &&
	     probe_stat("made-linux", &entry) == 0 && entry.st_mode == (S_IFDIR | 0750) &&
	     entry.st_uid == 70000 && entry.st_gid == 80000;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	dir = open("made-linux", O_RDONLY | O_DIRECTORY);
	ok = ok && dir >= 0 && (fd = openat(dir, "f", O_CREAT | O_EXCL | O_WRONLY | O_CLOEXEC, 0666)) >= 0 &&
	     write(fd, "linux", 5) == 5 && close(fd) == 0 &&
	     probe_stat("made-linux/f", &original) == 0 && original.st_mode == (S_IFREG | 0640) &&
	     original.st_uid == 70000 && original.st_gid == 80000;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && syscall(SYS_mkdirat, dir, "zero-dir", 0000) == 0 &&
	     probe_stat("made-linux/zero-dir", &entry) == 0 && entry.st_mode == S_IFDIR &&
	     entry.st_uid == 70000 && entry.st_gid == 80000 &&
	     (fd = open("made-linux/zero-file", O_CREAT | O_EXCL | O_WRONLY, 0000)) >= 0 && close(fd) == 0 &&
	     probe_stat("made-linux/zero-file", &entry) == 0 && entry.st_mode == S_IFREG &&
	     entry.st_uid == 70000 && entry.st_gid == 80000;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	/* Reopen with a different requested mode; only truncation changes size. */
	ok = ok && (fd = openat(dir, "f", O_CREAT | O_WRONLY, 0777)) >= 0 && close(fd) == 0 &&
	     fails(openat(dir, "f", O_CREAT | O_EXCL | O_TRUNC | O_WRONLY, 0777), EEXIST) &&
	     probe_stat("made-linux/f", &entry) == 0 && entry.st_size == 5 && same_owner_mode_inode(&entry, &original);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && (fd = openat(dir, "f", O_CREAT | O_WRONLY | O_TRUNC, 0000)) >= 0 && close(fd) == 0 &&
	     probe_stat("made-linux/f", &entry) == 0 && entry.st_size == 0 && same_owner_mode_inode(&entry, &original);
	if (!ok && !failed_line)
		failed_line = __LINE__;
	ok = ok && symlinkat("renamed", dir, "link") == 0 && probe_lstat("made-linux/link", &link_entry) == 0 &&
	     link_entry.st_mode == (S_IFLNK | 0777) && link_entry.st_uid == 70000 && link_entry.st_gid == 80000 &&
	     link("made-linux/f", "made-linux/hard") == 0 &&
	     probe_stat("made-linux/hard", &entry) == 0 && entry.st_nlink == 2 && same_owner_mode_inode(&entry, &original) &&
	     rename("made-linux/f", "made-linux/renamed") == 0 &&
	     probe_stat("made-linux/renamed", &entry) == 0 && entry.st_nlink == 2 && same_owner_mode_inode(&entry, &original) &&
	     fails(probe_stat("made-linux/f", &sub), ENOENT) && close(dir) == 0;
	ok = syscall(SYS_umask, 0022) == 0027 && ok;
	if (!ok && !failed_line)
		failed_line = __LINE__;
	/* An SGID parent prebuilt in the per-run fixture (02775, GID 80002) with a
	 * group other than the account's primary GID 80000: a child directory, a
	 * file and a symlink made inside it inherit the parent's group, proving
	 * the inheritance is not the creator's own primary GID. The precondition
	 * is required, never skipped, and no credential change is made (M5
	 * permits only self/no-op setuid/setgid). */
	{
		const uid_t account = 70000;
		const gid_t primary = 80000, parent = 80002;
		/* TinyGo's musl ships no umask wrapper; use the raw syscall. */
		mode_t previous = (mode_t)syscall(SYS_umask, 0022);
		ok = ok && getuid() == account && geteuid() == account &&
		     getgid() == primary && getegid() == primary;
		if (!ok && !failed_line)
			failed_line = __LINE__;
		ok = ok && probe_stat("sg", &entry) == 0 &&
		     entry.st_mode == (S_IFDIR | 02775) && entry.st_gid == parent;
		if (!ok && !failed_line)
			failed_line = __LINE__;
		/* Child directory: requested 0755 under umask 0022 plus inherited SGID. */
		ok = ok && syscall(SYS_mkdirat, AT_FDCWD, "sg/sub", 0755) == 0 &&
		     probe_stat("sg/sub", &sub) == 0 && sub.st_mode == (S_IFDIR | 02755) &&
		     sub.st_uid == account && sub.st_gid == parent;
		if (!ok && !failed_line)
			failed_line = __LINE__;
		/* File: requested 0644 under umask 0022; group from the parent. */
		ok = ok && (fd = open("sg/f", O_CREAT | O_EXCL | O_WRONLY | O_CLOEXEC, 0644)) >= 0 && close(fd) == 0 &&
		     probe_stat("sg/f", &sub) == 0 && sub.st_mode == (S_IFREG | 0644) &&
		     sub.st_uid == account && sub.st_gid == parent;
		if (!ok && !failed_line)
			failed_line = __LINE__;
		/* Symlink: mode 0777 regardless of umask; group from the parent. */
		ok = ok && symlinkat("f", AT_FDCWD, "sg/link") == 0 &&
		     probe_lstat("sg/link", &link_entry) == 0 && link_entry.st_mode == (S_IFLNK | 0777) &&
		     link_entry.st_uid == account && link_entry.st_gid == parent;
		if (!ok && !failed_line)
			failed_line = __LINE__;
		ok = (mode_t)syscall(SYS_umask, previous) == 0022 && ok;
		if (!ok && !failed_line)
			failed_line = __LINE__;
	}
	if (failed_line)
		printf("granted failed at line %d\n", failed_line);
	return report("granted", ok);
}

/* Extended attributes go through the raw syscalls so the probe sees the
 * kernel's exact errors: x86_64 numbers 188..199, the same calls a libc
 * makes. */
#define XA_SETXATTR 188
#define XA_LSETXATTR 189
#define XA_FSETXATTR 190
#define XA_GETXATTR 191
#define XA_LGETXATTR 192
#define XA_FGETXATTR 193
#define XA_LISTXATTR 194
#define XA_LLISTXATTR 195
#define XA_FLISTXATTR 196
#define XA_REMOVEXATTR 197
#define XA_LREMOVEXATTR 198
#define XA_FREMOVEXATTR 199
#define XA_CREATE 1
#define XA_REPLACE 2

static long xa_set(const char *path, const char *name, const void *value, size_t size, int flags)
{
	errno = 0;
	return syscall(XA_SETXATTR, path, name, value, size, flags);
}
static long xa_lset(const char *path, const char *name, const void *value, size_t size, int flags)
{
	errno = 0;
	return syscall(XA_LSETXATTR, path, name, value, size, flags);
}
static long xa_fset(int fd, const char *name, const void *value, size_t size, int flags)
{
	errno = 0;
	return syscall(XA_FSETXATTR, fd, name, value, size, flags);
}
static long xa_get(const char *path, const char *name, void *value, size_t size)
{
	errno = 0;
	return syscall(XA_GETXATTR, path, name, value, size);
}
static long xa_lget(const char *path, const char *name, void *value, size_t size)
{
	errno = 0;
	return syscall(XA_LGETXATTR, path, name, value, size);
}
static long xa_fget(int fd, const char *name, void *value, size_t size)
{
	errno = 0;
	return syscall(XA_FGETXATTR, fd, name, value, size);
}
static long xa_list(const char *path, void *list, size_t size)
{
	errno = 0;
	return syscall(XA_LISTXATTR, path, list, size);
}
static long xa_llist(const char *path, void *list, size_t size)
{
	errno = 0;
	return syscall(XA_LLISTXATTR, path, list, size);
}
static long xa_flist(int fd, void *list, size_t size)
{
	errno = 0;
	return syscall(XA_FLISTXATTR, fd, list, size);
}
static long xa_remove(const char *path, const char *name)
{
	errno = 0;
	return syscall(XA_REMOVEXATTR, path, name);
}
static long xa_lremove(const char *path, const char *name)
{
	errno = 0;
	return syscall(XA_LREMOVEXATTR, path, name);
}
static long xa_fremove(int fd, const char *name)
{
	errno = 0;
	return syscall(XA_FREMOVEXATTR, fd, name);
}

static int xa_list_has(const char *list, long len, const char *name)
{
	size_t want = strlen(name);
	long at = 0;

	if (len <= 0)
		return 0;
	while (at < len) {
		size_t here = 0;
		while (at + (long)here < len && list[at + (long)here] != '\0')
			here++;
		if (here == want && !memcmp(list + at, name, want))
			return 1;
		if (here == 0)
			break;
		at += (long)here + 1;
	}
	return 0;
}

/* xattr_test exercises the Linux extended-attribute calls on a writable
 * ext4 directory: path, no-follow and fd forms; create/replace flags;
 * missing, empty, binary, large and short-buffer results; invalid flags,
 * oversize values, bad pointers and bad descriptors; a live fd across rename
 * and replacement; symlink following rules; and (on GoOS) the privileged
 * namespace denial of a process without xattr-admin. It leaves xa-kept and
 * the symlink xa-link for the independent debugfs/e2fsck checker. */
static int xattr_test(const char *base)
{
	int failed_line = 0;
	int ok = 1;
	int fd = -1, live = -1, made = -1, kept = -1;
	static char huge[65537];
	static char list[1024];
	static char got[700];
	char large[600];
	char buf[64];
	static const unsigned char binary[11] = {
		0x00, 0x01, 0x02, 0x7f, 0x80, 0xfe, 0xff, 0x10, 0x20, 0x30, 0x40};
	long n, required;

#define XA_OK(cond) do { \
	if (!(cond)) { \
		if (!failed_line) failed_line = __LINE__; \
		ok = 0; \
	} \
} while (0)

	if (geteuid() == 0 && (setgid(1000) != 0 || setuid(1000) != 0))
		return 1;
	if (chdir(base) != 0)
		return 1;
	unlink("xa-file");
	unlink("xa-link");
	unlink("xa-kept");
	unlink("xa-live-old");
	unlink("xa-live-new");
	memset(large, 'L', sizeof large);
	memset(huge, 'H', sizeof huge);

	fd = open("xa-file", O_CREAT | O_RDWR | O_TRUNC, 0644);
	XA_OK(fd >= 0);
	if (fd < 0)
		goto out;
	XA_OK(xa_list("xa-file", list, sizeof list) == 0);

	/* create/replace, missing versus empty, size-only and short buffers */
	XA_OK(xa_set("xa-file", "user.one", "first", 5, 0) == 0);
	XA_OK(xa_get("xa-file", "user.one", NULL, 0) == 5);
	memset(buf, 0x5a, sizeof buf);
	XA_OK(xa_get("xa-file", "user.one", buf, 4) == -1 && errno == ERANGE);
	XA_OK((unsigned char)buf[4] == 0x5a);
	n = xa_get("xa-file", "user.one", buf, sizeof buf);
	XA_OK(n == 5 && !memcmp(buf, "first", 5));
	XA_OK(xa_set("xa-file", "user.one", "again", 5, XA_CREATE) == -1 && errno == EEXIST);
	XA_OK(xa_get("xa-file", "user.one", buf, sizeof buf) == 5 && !memcmp(buf, "first", 5));
	XA_OK(xa_set("xa-file", "user.absent", "x", 1, XA_REPLACE) == -1 && errno == ENODATA);
	XA_OK(xa_set("xa-file", "user.created", "made", 4, XA_CREATE) == 0);
	XA_OK(xa_set("xa-file", "user.created", "replaced", 8, XA_REPLACE) == 0);
	XA_OK(xa_get("xa-file", "user.created", buf, sizeof buf) == 8 && !memcmp(buf, "replaced", 8));
	/* Linux passes both bits to the filesystem: an existing attribute wins
	 * the XATTR_CREATE check (EEXIST), a missing one the XATTR_REPLACE check
	 * (ENODATA). Only unknown flag bits are EINVAL in the VFS. */
	XA_OK(xa_set("xa-file", "user.both", "x", 1, XA_CREATE | XA_REPLACE) == -1 && errno == ENODATA);
	XA_OK(xa_set("xa-file", "user.created", "x", 1, XA_CREATE | XA_REPLACE) == -1 && errno == EEXIST);
	XA_OK(xa_get("xa-file", "user.created", buf, sizeof buf) == 8 && !memcmp(buf, "replaced", 8));
	XA_OK(xa_set("xa-file", "user.badflag", "x", 1, 0x100) == -1 && errno == EINVAL);
	XA_OK(xa_get("xa-file", "user.none", buf, sizeof buf) == -1 && errno == ENODATA);
	XA_OK(xa_remove("xa-file", "user.none") == -1 && errno == ENODATA);

	XA_OK(xa_set("xa-file", "user.empty", "", 0, 0) == 0);
	XA_OK(xa_get("xa-file", "user.empty", NULL, 0) == 0);
	XA_OK(xa_get("xa-file", "user.empty", buf, 1) == 0);
	XA_OK(xa_set("xa-file", "user.binary", binary, sizeof binary, 0) == 0);
	XA_OK(xa_get("xa-file", "user.binary", NULL, 0) == (long)sizeof binary);
	XA_OK(xa_get("xa-file", "user.binary", got, sizeof got) == (long)sizeof binary &&
	      !memcmp(got, binary, sizeof binary));
	XA_OK(xa_set("xa-file", "user.large", large, sizeof large, 0) == 0);
	XA_OK(xa_get("xa-file", "user.large", NULL, 0) == (long)sizeof large);
	XA_OK(xa_get("xa-file", "user.large", buf, sizeof buf) == -1 && errno == ERANGE);
	XA_OK(xa_get("xa-file", "user.large", got, sizeof got) == (long)sizeof large &&
	      !memcmp(got, large, sizeof large));

	required = xa_list("xa-file", NULL, 0);
	XA_OK(required > 0 && required < (long)sizeof list);
	if (required > 0) {
		XA_OK(xa_list("xa-file", list, (size_t)required - 1) == -1 && errno == ERANGE);
		n = xa_list("xa-file", list, (size_t)required);
		XA_OK(n == required && list[n - 1] == '\0');
		XA_OK(xa_list_has(list, n, "user.created") && xa_list_has(list, n, "user.empty") &&
		      xa_list_has(list, n, "user.binary") && xa_list_has(list, n, "user.large") &&
		      xa_list_has(list, n, "user.one"));
	}
	XA_OK(xa_remove("xa-file", "user.one") == 0);
	XA_OK(xa_get("xa-file", "user.one", buf, sizeof buf) == -1 && errno == ENODATA);
	n = xa_list("xa-file", list, sizeof list);
	XA_OK(n > 0 && list[n - 1] == '\0' && !xa_list_has(list, n, "user.one"));

	/* bad pointers and oversized values fail before anything changes */
	XA_OK(xa_get("xa-file", "user.created", (void *)1, 8) == -1 && errno == EFAULT);
	XA_OK(xa_set("xa-file", "user.fault", (void *)1, 1, 0) == -1 && errno == EFAULT);
	XA_OK(xa_get("xa-file", "user.fault", buf, sizeof buf) == -1 && errno == ENODATA);
	XA_OK(xa_set("xa-file", "user.huge", huge, sizeof huge, 0) == -1 && errno == E2BIG);
	XA_OK(xa_get("xa-file", "user.huge", buf, sizeof buf) == -1 && errno == ENODATA);

	/* fd forms follow the live object across rename and replacement */
	live = open("xa-live-old", O_CREAT | O_RDWR | O_TRUNC, 0644);
	XA_OK(live >= 0);
	if (live >= 0) {
		XA_OK(xa_fset(live, "user.fd", "old", 3, 0) == 0);
		XA_OK(xa_fget(live, "user.fd", buf, sizeof buf) == 3 && !memcmp(buf, "old", 3));
		XA_OK(xa_flist(live, NULL, 0) > 0);
		XA_OK(rename("xa-live-old", "xa-live-new") == 0);
		made = open("xa-live-old", O_CREAT | O_EXCL | O_RDWR, 0644);
		XA_OK(made >= 0);
		XA_OK(xa_set("xa-live-old", "user.fd", "new", 3, 0) == 0);
		XA_OK(xa_fget(live, "user.fd", buf, sizeof buf) == 3 && !memcmp(buf, "old", 3));
		XA_OK(xa_fset(live, "user.fd2", "live", 4, 0) == 0);
		XA_OK(xa_get("xa-live-new", "user.fd2", buf, sizeof buf) == 4 && !memcmp(buf, "live", 4));
		XA_OK(xa_get("xa-live-old", "user.fd2", buf, sizeof buf) == -1 && errno == ENODATA);
		XA_OK(xa_fremove(live, "user.fd2") == 0);
		XA_OK(xa_get("xa-live-new", "user.fd2", buf, sizeof buf) == -1 && errno == ENODATA);
		XA_OK(xa_get("xa-live-new", "user.fd", buf, sizeof buf) == 3 && !memcmp(buf, "old", 3));
		XA_OK(xa_get("xa-live-old", "user.fd", buf, sizeof buf) == 3 && !memcmp(buf, "new", 3));
		close(live);
		live = -1;
	}
	if (made >= 0) {
		close(made);
		made = -1;
	}
	XA_OK(xa_fget(42, "user.fd", buf, sizeof buf) == -1 && errno == EBADF);
	XA_OK(xa_fset(42, "user.fd", "x", 1, 0) == -1 && errno == EBADF);
	XA_OK(xa_fremove(42, "user.fd") == -1 && errno == EBADF);

	/* path forms follow a symlink; l* forms address the link itself.
	 * Linux and GoOS agree: user.* on a symlink is unavailable for get
	 * and list (ENODATA / empty) and refused for set/remove (EPERM). */
	XA_OK(symlink("xa-file", "xa-link") == 0);
	XA_OK(xa_set("xa-link", "user.through", "value", 5, 0) == 0);
	XA_OK(xa_get("xa-link", "user.through", buf, sizeof buf) == 5 && !memcmp(buf, "value", 5));
	XA_OK(xa_get("xa-file", "user.through", buf, sizeof buf) == 5 && !memcmp(buf, "value", 5));
	XA_OK(xa_lget("xa-link", "user.through", buf, sizeof buf) == -1 && errno == ENODATA);
	XA_OK(xa_llist("xa-link", buf, sizeof buf) == 0);
	XA_OK(xa_lset("xa-link", "user.sym", "x", 1, 0) == -1 && errno == EPERM);
	XA_OK(xa_lget("xa-link", "user.sym", buf, sizeof buf) == -1 && errno == ENODATA);
	XA_OK(xa_lremove("xa-link", "user.sym") == -1 && errno == EPERM);
	XA_OK(xa_get("xa-file", "user.sym", buf, sizeof buf) == -1 && errno == ENODATA);

	/* Privileged namespaces need xattr-admin on GoOS. On a real Linux
	 * kernel the VFS reports ENODATA for some unprivileged reads and
	 * EOPNOTSUPP for unregistered namespaces; xattr-ref records those
	 * differences, while GoOS must refuse every privileged access with
	 * EPERM. */
	if (on_goos()) {
		static const char *const privileged[] = {
			"trusted.t", "security.s", "system.s",
			"system.posix_acl_access", "system.posix_acl_default",
			"system.richacl"};
		for (size_t index = 0; index < sizeof privileged / sizeof privileged[0]; index++) {
			const char *name = privileged[index];
			XA_OK(xa_set("xa-file", name, "v", 1, 0) == -1 && errno == EPERM);
			XA_OK(xa_get("xa-file", name, buf, sizeof buf) == -1 && errno == EPERM);
			XA_OK(xa_remove("xa-file", name) == -1 && errno == EPERM);
		}
	}

	/* Leave deterministic attributes and a symlink for debugfs/e2fsck. */
	close(fd);
	fd = -1;
	unlink("xa-file");
	unlink("xa-live-old");
	unlink("xa-live-new");
	unlink("xa-link");
	kept = open("xa-kept", O_CREAT | O_RDWR | O_TRUNC, 0644);
	XA_OK(kept >= 0);
	if (kept >= 0) {
		XA_OK(write(kept, "kept\n", 5) == 5);
		close(kept);
		kept = -1;
	}
	XA_OK(xa_set("xa-kept", "user.keep", "kept-inline", 11, 0) == 0);
	XA_OK(xa_set("xa-kept", "user.empty", "", 0, 0) == 0);
	XA_OK(xa_set("xa-kept", "user.binary", binary, sizeof binary, 0) == 0);
	XA_OK(xa_set("xa-kept", "user.large", large, sizeof large, 0) == 0);
	XA_OK(xa_set("xa-kept", "user.link", "follow-target", 13, 0) == 0);
	XA_OK(symlink("xa-kept", "xa-link") == 0);

out:
	if (kept >= 0)
		close(kept);
	if (made >= 0)
		close(made);
	if (live >= 0)
		close(live);
	if (fd >= 0)
		close(fd);
	if (failed_line)
		printf("%s failed at line %d\n", "xattr", failed_line);
	return report("xattr", ok);
#undef XA_OK
}

/* xattr_ref runs the boundary and namespace cases and prints the exact
 * result or errno each call returns. Run it on a real Linux kernel to pin
 * expectations; it asserts nothing and leaves no files behind. */
static int xattr_ref(const char *base)
{
	static char buf[64];
	static char huge[65537];
	char longname[257];
	int fd = -1;

#define REF(label, call) do { \
	long ref_result = (call); \
	int ref_errno = errno; \
	if (ref_result == -1) \
		printf("ref %s result=-1 errno=%d\n", label, ref_errno); \
	else \
		printf("ref %s result=%ld errno=%d\n", label, ref_result, ref_errno); \
} while (0)

	if (geteuid() == 0 && (setgid(1000) != 0 || setuid(1000) != 0))
		return 1;
	if (chdir(base) != 0)
		return 1;
	unlink("xa-ref-file");
	unlink("xa-ref-link");
	memset(huge, 'H', sizeof huge);
	memset(longname, 'a', sizeof longname);
	memcpy(longname, "user.", 5);
	longname[256] = '\0';
	fd = open("xa-ref-file", O_CREAT | O_RDWR | O_TRUNC, 0644);
	if (fd < 0)
		return 1;
	if (symlink("xa-ref-file", "xa-ref-link") != 0)
		return 1;
	(void)xa_set("xa-ref-file", "user.present", "present", 7, 0);
	(void)xa_set("xa-ref-link", "user.followed", "through", 7, 0);

	REF("get_present_size0", xa_get("xa-ref-file", "user.present", NULL, 0));
	REF("get_present_short", xa_get("xa-ref-file", "user.present", buf, 6));
	REF("get_present", xa_get("xa-ref-file", "user.present", buf, sizeof buf));
	REF("get_missing", xa_get("xa-ref-file", "user.missing", buf, sizeof buf));
	REF("remove_missing", xa_remove("xa-ref-file", "user.missing"));
	REF("create_existing", xa_set("xa-ref-file", "user.present", "x", 1, XA_CREATE));
	REF("replace_missing", xa_set("xa-ref-file", "user.missing", "x", 1, XA_REPLACE));
	REF("flags_both", xa_set("xa-ref-file", "user.present", "x", 1, XA_CREATE | XA_REPLACE));
	REF("flags_both_missing", xa_set("xa-ref-file", "user.missing", "x", 1, XA_CREATE | XA_REPLACE));
	REF("flags_unknown", xa_set("xa-ref-file", "user.present", "x", 1, 0x80));
	REF("set_value_65537", xa_set("xa-ref-file", "user.huge", huge, 65537, 0));
	REF("get_name_empty", xa_get("xa-ref-file", "", buf, sizeof buf));
	REF("set_name_empty", xa_set("xa-ref-file", "", "x", 1, 0));
	REF("remove_name_empty", xa_remove("xa-ref-file", ""));
	REF("get_name_256", xa_get("xa-ref-file", longname, buf, sizeof buf));
	REF("set_name_256", xa_set("xa-ref-file", longname, "x", 1, 0));
	REF("remove_name_256", xa_remove("xa-ref-file", longname));
	REF("get_name_bad_prefix", xa_get("xa-ref-file", "bogus.x", buf, sizeof buf));
	REF("set_name_bad_prefix", xa_set("xa-ref-file", "bogus.x", "x", 1, 0));
	REF("remove_name_bad_prefix", xa_remove("xa-ref-file", "bogus.x"));
	REF("get_name_user_dot", xa_get("xa-ref-file", "user.", buf, sizeof buf));
	REF("set_name_user_dot", xa_set("xa-ref-file", "user.", "x", 1, 0));
	REF("remove_name_user_dot", xa_remove("xa-ref-file", "user."));
	REF("symlink_lget", xa_lget("xa-ref-link", "user.followed", buf, sizeof buf));
	REF("symlink_llist", xa_llist("xa-ref-link", buf, sizeof buf));
	REF("symlink_lset", xa_lset("xa-ref-link", "user.sym", "v", 1, 0));
	REF("symlink_lremove", xa_lremove("xa-ref-link", "user.sym"));
	REF("symlink_path_get", xa_get("xa-ref-link", "user.followed", buf, sizeof buf));
	REF("trusted_get", xa_get("xa-ref-file", "trusted.t", buf, sizeof buf));
	REF("trusted_set", xa_set("xa-ref-file", "trusted.t", "v", 1, 0));
	REF("trusted_remove", xa_remove("xa-ref-file", "trusted.t"));
	REF("security_get", xa_get("xa-ref-file", "security.goostest", buf, sizeof buf));
	REF("security_set", xa_set("xa-ref-file", "security.goostest", "v", 1, 0));
	REF("security_remove", xa_remove("xa-ref-file", "security.goostest"));
	REF("system_get", xa_get("xa-ref-file", "system.goostest", buf, sizeof buf));
	REF("system_set", xa_set("xa-ref-file", "system.goostest", "v", 1, 0));
	REF("system_remove", xa_remove("xa-ref-file", "system.goostest"));
	REF("acl_get", xa_get("xa-ref-file", "system.posix_acl_access", buf, sizeof buf));
	REF("acl_set", xa_set("xa-ref-file", "system.posix_acl_access", "v", 1, 0));
	REF("acl_remove", xa_remove("xa-ref-file", "system.posix_acl_access"));

	close(fd);
	unlink("xa-ref-link");
	unlink("xa-ref-file");
#undef REF
	return 0;
}

int main(int argc, char **argv)
{
	const char *mode = getenv("GOOS_LINUX_PROBE");
	int failed = 0;

	if (argc >= 2) {
		struct timespec minute = {60, 0};
		char byte;

		if (!strcmp(argv[1], "hostile"))
			return hostile();
		if (!strcmp(argv[1], "exhaust"))
			return exhaust();
		if (!strcmp(argv[1], "isolation"))
			return isolation();
		if (!strcmp(argv[1], "port-io"))
			return port_io();
		if (!strcmp(argv[1], "pair") && argc >= 3)
			return pair(argv[2], argc > 3);
		if (!strcmp(argv[1], "bench"))
			return bench();
		if (!strcmp(argv[1], "session-loss"))
			return session_loss();
		if (!strcmp(argv[1], "late-allocate"))
			return late_allocate();
		if (!strcmp(argv[1], "dir-cleanup") && argc >= 3)
			return dir_cleanup(argv[2]);
		if (!strcmp(argv[1], "dirfd-rename") && argc >= 4)
			return dirfd_rename(argv[2], argv[3]);
		if (!strcmp(argv[1], "handle-bit4") && argc >= 3)
			return handle_bit4(argv[2]);
		if (!strcmp(argv[1], "session-timeout"))
			return session_timeout();
		if (!strcmp(argv[1], "open-timeout-existing"))
			return open_timeout(0);
		if (!strcmp(argv[1], "open-timeout-created"))
			return open_timeout(1);
		if (!strcmp(argv[1], "open-kill"))
			return open_kill();
		if (!strcmp(argv[1], "exec"))
			return exec_test();
		if (!strcmp(argv[1], "fork"))
			return fork_test();
		if (!strcmp(argv[1], "vfork"))
			return vfork_test();
		if (!strcmp(argv[1], "orphan"))
			return orphan_test();
		if (!strcmp(argv[1], "wait"))
			return wait_test();
		if (!strcmp(argv[1], "pipe"))
			return pipe_test();
		if (!strcmp(argv[1], "signal"))
			return signal_test();
		if (!strcmp(argv[1], "kill"))
			return kill_test();
		if (!strcmp(argv[1], "eintr"))
			return eintr_test();
		if (!strcmp(argv[1], "poll"))
			return poll_test();
		if (!strcmp(argv[1], "ppoll"))
			return ppoll_test();
		if (!strcmp(argv[1], "select"))
			return select_test();
		if (!strcmp(argv[1], "family"))
			return family_test();
		if (!strcmp(argv[1], "run") && argc >= 3) {
			execv(argv[2], argv + 2);
			printf("run failed: errno=%d\n", errno);
			return 1;
		}
		if (!strcmp(argv[1], "hardening"))
			return hardening_test();
		if (!strcmp(argv[1], "links"))
			return links_test();
		if (!strcmp(argv[1], "open-intent"))
			return open_intent_test();
		if (!strcmp(argv[1], "ext4-read-restart") && argc >= 4)
			return ext4_restart_test(argv[2], argv[3]);
		if (!strcmp(argv[1], "hold") && argc >= 4)
			return hold_test(argv[2], atoi(argv[3]));
		if (!strcmp(argv[1], "ext4-rw") && argc >= 3)
			return ext4_rw_test(argv[2]);
		if (!strcmp(argv[1], "metadata") && argc >= 3)
			return metadata_test(argv[2]);
		if (!strcmp(argv[1], "xattr") && argc >= 3)
			return xattr_test(argv[2]);
		if (!strcmp(argv[1], "xattr-ref") && argc >= 3)
			return xattr_ref(argv[2]);
		if (!strcmp(argv[1], "ext4-links") && argc >= 4)
			return ext4_links_test(argv[2], strtoull(argv[3], NULL, 10));
		if (argc == 3 && !strcmp(argv[1], "credentials"))
			return credentials(argv[2], 0);
		if (argc == 3 && !strcmp(argv[1], "credentials-exec"))
			return credentials(argv[2], 1);
		if (!strcmp(argv[1], "granted") && argc >= 3)
			return granted(argv[2]);
		if (!strcmp(argv[1], "limits"))
			return limits_test();
		if (!strcmp(argv[1], "fork-fault"))
			return fork_fault_test();
		if (!strcmp(argv[1], "libc"))
			return libc_test();
		if (!strcmp(argv[1], "threads"))
			return threads_test();
		if (!strcmp(argv[1], "smp"))
			return smp_test();
		if (!strcmp(argv[1], "kernel"))
			return kernel_test();
		if (!strcmp(argv[1], "domains"))
			return domains_test(argc > 2 ? argv[2] : "a");
		if (!strcmp(argv[1], "fpstate"))
			return fpstate_test();
		if (!strcmp(argv[1], "open-vfs-loss"))
			return open_vfs_loss_test();
		if (!strcmp(argv[1], "exec-vfs-loss"))
			return exec_vfs_loss_test();
		if (!strcmp(argv[1], "path")) {
			printf("path %s\n", getenv("PATH") ? getenv("PATH") : "(none)");
			return 0;
		}
		if (!strcmp(argv[1], "after-exec"))
			return after_exec(argc, argv);
		if (!strcmp(argv[1], "stack-overflow"))
			return stack_overflow();
		if (!strcmp(argv[1], "random")) {
			int source = random_source();

			printf("random: %s\n", source == 1 ? "available" : source == 0 ? "none" : "inconsistent");
			return source != 1;
		}
		if (!strcmp(argv[1], "block")) {
			puts("blocking on standard input");
			fflush(stdout);
			while (read(0, &byte, 1) > 0)
				;
			puts("standard input ended");
			return 0;
		}
		if (!strcmp(argv[1], "sleep")) {
			puts("sleeping");
			fflush(stdout);
			nanosleep(&minute, NULL);
			puts("sleep ended");
			return 0;
		}
	}
	printf("argc=%d\n", argc);
	for (int index = 1; index < argc; index++)
		printf("argv[%d]=%s\n", index, argv[index]);
	if (argv[argc] != NULL || !mode || strcmp(mode, "musl")) {
		puts("env failed");
		failed = 1;
	}

	tls_data += 2;
	tls_zero += 7;
	errno = ENOENT;
	if (tls_data != 42 || tls_zero != 7 || errno != ENOENT) {
		puts("tls failed");
		failed = 1;
	}
	if (!heap_ok()) {
		puts("heap failed");
		failed = 1;
	}
	if (session_ok(argv[0])) {
		puts("vfs session ok");
	} else {
		puts("vfs session failed");
		failed = 1;
	}
	if (paths_ok()) {
		puts("paths ok");
	} else {
		puts("paths failed");
		failed = 1;
	}
	failed += scratch_checks(argv[0]);
	failed += report("devices", devices_ok(on_goos(), strict_kernel()));
	failed += report("system", system_ok());
	failed += report("signals", signals_ok(strict_kernel()));
	failed += report("random", random_ok(on_goos()));
	if (!failed)
		puts("abi-probe ok");
	return failed;
}
