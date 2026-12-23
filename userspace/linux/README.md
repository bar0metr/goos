# Static Linux fixtures

This directory holds the Linux x86_64 programs the system image carries under
`/system/linux`. They are ordinary static ELF executables. Nothing converts
them to the native image format.

| Fixture | Source | Shows |
| --- | --- | --- |
| `hello` | [hello/hello.S](hello/hello.S) | a program with no libc: `write` and `exit_group` |
| `hello-pie` | [hello-pie/hello.S](hello-pie/hello.S) | a static position-independent image: it checks `AT_PHDR` and `AT_ENTRY` against where it runs |
| `musl-hello` | [musl-hello/main.c](musl-hello/main.c) | libc startup: `argv`, `envp`, TLS, heap, stdio |
| `fsprobe` | [fsprobe/main.c](fsprobe/main.c) | create, write, read, and stat a file |
| `dirprobe` | [dirprobe/main.c](dirprobe/main.c) | list a directory with `getdents64` |
| `abi-probe` | [abi-probe/main.c](abi-probe/main.c) | the conformance suite: every group of calls, checked result by result |
| `netprobe` | [netprobe/main.c](netprobe/main.c) | IPv4 sockets: loopback groups checked against Linux, and the clients and servers of the network gate |
| `fsbench` | [fsbench/main.c](fsbench/main.c) | file system timings to compare with Linux; see [File system benchmark](#file-system-benchmark) |
| `pie-probe` | [pie-probe/main.c](pie-probe/main.c) | a musl static PIE that reports its load base for `make test-linux-aslr`; see [Static PIE probe](#static-pie-probe) |

`abi-probe` with two ordinary arguments runs the conformance checks and
prints one line per group. A first argument selects another mode: `hostile`
passes bad pointers, lengths, and descriptors to every call; `exhaust` fills
the descriptor table and the page quota; `isolation` tries the native call
gate; `port-io` touches an I/O port; `pair NAME` runs beside another
instance in a pipeline; `block` and `sleep` wait to be interrupted; `bench`
times four calls; `session-loss` and `session-timeout` serve the VFS restart
and late-answer checks of the boot test; `stack-overflow` recurses into the
guard below the stack; `random` checks that `getrandom` and `AT_RANDOM`
both work;
`metadata BASE` exercises Unix metadata mutation in a writable ext4 directory:
exact mode and nanosecond times, `UTIME_NOW`/`UTIME_OMIT`, live descriptors,
ownership denial without metadata-admin, and leaves one checked file;
`xattr BASE` exercises extended attribute get, list, set and remove through
path, no-follow and descriptor forms, create/replace flags, empty values,
size queries, short buffers, live descriptors, namespace denial and leaves
checked files for the xattr VM checker; `xattr-ref BASE` prints the result and
errno of boundary and namespace calls on the running kernel for pinning Linux
expectations;
`exec` replaces the probe image and checks preserved identity, cwd, descriptor
position, `CLOEXEC`, and signal state, and the initial x87 and SSE state; `fork` creates a child and checks that
memory is private and the file position is shared; `vfork` checks that
`vfork` returns only after the child exits, that `clone(SIGCHLD)` forks, and,
on GoOS, that `clone` refuses a thread with no stack of its own; `orphan`
checks that a process whose
parent exits reports PID 1 as its parent; `wait` reaps children by PID and by
any, with and without `WNOHANG`, and reads a normal exit and a `SIGSEGV`;
`pipe` checks `pipe` and `pipe2`: direction, EOF, `EPIPE`, writer lifetime
across `dup` and `fork`, a writer larger than the pipe, and `PIPE_BUF`
atomicity with two writers; `signal` checks `SIGPIPE` and `SIGCHLD`: default
termination, handlers with their mask and siginfo, a blocked signal arriving
on unblock, `SA_RESETHAND`, a handler rewriting the saved context, and a
forged return address; `kill` sends `SIGTERM` and `SIGKILL` to children asleep
in `read`, `SIGUSR1` to a handler, and `SIGTERM` to a child that blocks it,
checks `raise` and `tgkill`, and checks that `SA_NOCLDWAIT` leaves no zombie;
`eintr` interrupts `read`, `wait4`, `nanosleep`, and `poll` with a handled
signal and restarts a `read` under `SA_RESTART`; `poll` checks readiness,
`POLLHUP`, `POLLERR`, `POLLNVAL`, a timeout, and a wake-up from a child;
`ppoll` checks a timespec timeout and the remaining time it writes back, and
a temporary mask that lets a pending or a sent signal interrupt the call and
comes back after the handler or a ready return; `select` makes raw `select` and
`pselect6` calls over pipes and a file and checks the ready sets, zero and
short timeouts, the time left both calls write back, `nfds` above the table,
`EBADF`, `EINVAL`, `EFAULT`, and a `pselect6` mask; `family` leaves a child asleep
for the Ctrl-C check of the boot test; `path` prints the `PATH` it got;
`links` makes, reads, follows and removes symbolic links in a scratch
directory under `/tmp`, including `open(O_CREAT)` through a dangling link,
`linkat` with `AT_SYMLINK_FOLLOW` and `utimensat` with
`AT_SYMLINK_NOFOLLOW`; `ext4-links DIR INODE` checks the links fixture Linux built,
mounted read-only at `DIR`: modes, owners, link counts and device numbers as
the inodes store them, the 40-link bound, `O_NOFOLLOW`, `d_type`, and the
`EROFS` and `EXDEV` refusals, given the inode number `stat` must report for
`file.txt`; `hold PATH SECONDS` keeps a descriptor open while the test
replaces the filesystem instance behind it and checks that the old
descriptor fails and a new open works;
`ext4-read-restart PATH EXPECTED` starts four reader processes against private
sparse files beside `PATH`. Each reader checks its own payload and `fstat`, then
blocks on a cold page that the dedicated ext4 restart fixture holds, rejects its descriptor after
the fault and verifies a fresh open. The host injects the fault after the service
confirms an active read; the VFS persistent lane queues the other readers.
Revocation permits `EIO`, `EBADF` and `ENOENT`; recovery also permits `EAGAIN` and
`EINTR`. Timeouts and incorrect data fail the workload.
`fork-fault`, `open-vfs-loss`, and `exec-vfs-loss` serve the validation kernel
and VFS, which fail a fork mid-copy, die after an accepted `OperationOpen`
before its reply, and die during an `execve`; `fpstate` checks that XMM
registers, MXCSR, and the x87 control word survive `getpid`, a `nanosleep`
that sleeps, `fork` into the child, a handler that clobbers them, a nested
signal, an edited and a null `fpstate`, and that a bad
`fpstate` ends the process; `libc` checks the calls a static glibc program
makes before `main`: `mprotect` of its own relocated data, `set_robust_list`,
`umask`, `readlink`, a `futex` nobody waits on, `gettimeofday`, `time`, and
`sysinfo`; `threads` runs three pthreads under a mutex and a condition and
joins them with their values and distinct TIDs and TLS, keeps two threads'
registers and SSE state across seconds of preemption, has two threads read
and write files at once, raises a signal in a thread, and ends the process
with `exit_group` from a thread. `smp` starts one worker more than there are
online processors (`sched_getaffinity`), at most the seven threads a GoOS
process may add, and requires, from `getcpu`, that
the workers ran on as many processors as there are workers, that some moved, and
that two of them computed on distinct processors within one window shorter
than half a tick; it then contends for one mutex from four threads, discards a page
under a reader on another processor, faults the same untouched pages from
four threads, prints how much faster its processors do a fixed amount of
work together than one does alone, forks beside running threads, and calls
`execve` from a child whose other threads spin.

`/system/linux/raw-probe` is a seventh program with no libc. `tools/initramfs`
assembles it byte by byte, so it has no entry here.

## Pinned inputs

| Input | Version |
| --- | --- |
| Toolchain | TinyGo 0.42.0, with Go 1.25.5 and LLVM 22.1.4 |
| Compiler | the clang inside TinyGo (`tinygo clang`) |
| Linker | the lld inside TinyGo (`tinygo ld.lld`), LLD 22.1.4 |
| libc | musl 1.2.3, the sources TinyGo ships under `lib/musl` |
| Target | `x86_64-unknown-linux-musl`, static, non-PIE; `hello-pie` and `pie-probe` are linked `-pie` with no dynamic linker |

TinyGo 0.42.0 pins `lib/musl` at commit
`7a43f6fea9081bdd53d8a11cef9e9fab0348c53d` of `tinygo-org/musl-libc`, the
upstream commit "release 1.2.3". The installed tree has no `VERSION` file, so
the sources are also pinned by content. This command prints
`7db2c261d8040935b9ad57e914874560ce76e3cb4759127bef1667daef9c0588` for the
tree the committed binary came from:

```sh
cd "$(tinygo env TINYGOROOT)/lib/musl"
find . -type f | LC_ALL=C sort | xargs shasum -a 256 | shasum -a 256
```

## Build

```sh
make linux-fixtures
```

The target runs `userspace/linux/build.sh`, which needs only TinyGo on `PATH`
and no network. It generates
`bits/alltypes.h` and `bits/syscall.h` the way musl's own build does, compiles
every musl source TinyGo ships plus `crt1.c`, and links the fixture with the
musl objects as a lazy library. Two builds in different directories produce the
same bytes.

Compiler flags:

```text
--target=x86_64-unknown-linux-musl -std=c99 -nostdinc -ffreestanding
-fexcess-precision=standard -frounding-math -fno-strict-aliasing
-fno-pic -fno-pie -fno-stack-protector -fomit-frame-pointer
-fno-unwind-tables -fno-asynchronous-unwind-tables
-ffunction-sections -fdata-sections -O2 -w -Qunused-arguments
-D_XOPEN_SOURCE=700
```

Linker flags:

```text
-static -nostdlib --no-pie --gc-sections --strip-all --build-id=none
-z noexecstack -z max-page-size=4096
```

## Checksums

| File | SHA-256 |
| --- | --- |
| `prebuilt/hello` | `9c83f5b9fd8af078d35eff4b2fd852eefff421c25e2cb3eddc14ebea9d37a708` |
| `prebuilt/hello-pie` | `81d29ff66f43da7eb92f9be2509930b1758fda0e97410e63d0881e29c6a5b150` |
| `prebuilt/musl-hello` | `0219392433258d1b91944fdaf4d8ee5b1bad7d6eb9ad7871bc8cc4efd7efbf5f` |
| `prebuilt/fsprobe` | `7e1b34187f159cbf673d3a95c2ae366aba88f0aae6ad88fd284f51d1e24b3cc6` |
| `prebuilt/dirprobe` | `4a068a52296fca685abc2a6236f66006b6040f80335b7a3e67deadb849e9f0e6` |
| `prebuilt/abi-probe` | `c148af56067b060cad0a37a61881863a4aedf24fdfee5d5fd58ca12510125a8f` |
| `prebuilt/tty-probe` | `5f4db52e6f3a1fb82d45271c6165420198557b520e5fdfbc5f8140d1e693c957` |
| `prebuilt/netprobe` | `dca2339b9c61ea9f190613aa58b6289e6166a58463e1a4441bfd8ba661d742cb` |
| `prebuilt/pie-probe` | `4e1822fc5fd6c174726c8751cabb0c298e67adfa46e7a82c9b425732b00c7144` |
| `prebuilt/fsbench` | `6968aec1df8b69188bfbe804a3660e3695bd16173b4db1b7189c72b2e56e9280` |

`fixtures.go` embeds the binaries and repeats the checksums. `go test
./userspace/linux` fails when a pair disagrees, and when the kernel ELF
parser refuses a binary. A rebuild that changes bytes updates the binary, the
constant, and this table in one commit.

The musl programs have `PT_PHDR`, `R`, `R-X`, and `RW-` load segments, and a
non-executable `PT_GNU_STACK`; the two with thread-local variables also have
`PT_TLS` and `PT_GNU_RELRO`. `hello` has one `R` and one `R-X` segment.
`hello-pie` is an `ET_DYN` file whose addresses start at zero, with a
`PT_DYNAMIC` header and no `PT_INTERP`; the kernel loads it at a random
base between `0x40000000` and `0x80000000` (ADR 0219).

The bundled musl has no `rcrt1` startup file. `pie-probe` brings its own
self-relocating start code and links against a second copy of musl compiled
position-independent; see [Static PIE probe](#static-pie-probe). A copy of
`abi-probe` built with Alpine's `gcc -static-pie` against musl 1.2.5
relocates itself and passes its hostile mode on GoOS; the boot image takes
such a program through `LINUX_EXTRA=path`.

## Syscall trace

[abi-probe/linux.trace](abi-probe/linux.trace) is the sequence `abi-probe one
two` makes on Linux 6.8, from `arch_prctl` to `exit_group`, 392 calls. To
record it again:

```sh
TRACE=1 userspace/linux/run-on-linux.sh
```

`run-on-linux.sh` runs a fixture in an amd64 Alpine container and prints its
output and exit status; `make test-linux-reference` requires status zero. The build host is arm64, so the container runs under
QEMU user-mode emulation. `ptrace` does not work there and `strace` cannot
attach; the trace is QEMU's own call log (`QEMU_STRACE`). Most calls reach
the Linux kernel, which produces the results shown; the emulator answers a
few itself.

## Strict reference

`run-on-linux-kernel.sh KERNEL BUSYBOX` boots a real Linux kernel in
`qemu-system-x86_64` with the probe in an initramfs, so nothing stands
between the program and the kernel:

```sh
make test-linux-kernel-reference KERNEL=/path/to/vmlinuz-virt BUSYBOX=/path/to/busybox
```

The kernel and the static BusyBox that serves as `/init` come from the
caller. The run sets `ABI_PROBE_STRICT`, under which the probe accepts only
the exact Linux result in every check. GoOS is always held to that. The
default and the hostile mode pass strict on Linux 6.12.110, the Alpine 3.22
`virt` kernel, in about three seconds.

Under the container's emulator these answers differ from the kernel's, and
the probe is lenient there only:

| Check | Linux kernel and GoOS | Under user-mode emulation |
| --- | --- | --- |
| transfer across the end of a mapping | the bytes before the end | `EFAULT` |
| `read` or `write` with a length that leaves the user half | `EFAULT` at once | walks the range |
| `nanosleep` with a bad pointer | `EFAULT` | sleeps |
| null buffer to `/dev/null` | the count, or end of file | `EFAULT` |
| handler mask with `SIGKILL` and `SIGSTOP` set | both removed | both kept |
| `statx` with a null path and `AT_EMPTY_PATH` | the descriptor, on Linux from 6.11 | `EFAULT` on the 6.8 host kernel |

The program checks each result itself and prints the same lines on
Linux and on GoOS. Two calls it does not check differ:

| Call | Linux | GoOS |
| --- | --- | --- |
| `mmap(MAP_FIXED, PROT_NONE)` | maps malloc's guard page | `-EINVAL`; musl ignores the result |
| `set_tid_address` | the thread ID | the compatibility PID |

On GoOS, which the program recognizes from the version field of `uname`, a
few more results are checked: a `mkdirat` on the read-only system image must
fail with `EROFS`, a `writev` of 17 elements with `EINVAL`, an `access`
for writing on the image with `EACCES`, and `unlink`, `rmdir`, and `rename`
of a device name with their refusals, which a Linux run as root would carry
out. PID 1 also sets `GOOS_LINUX_LONG` to a 235-byte path, which the program
must open.

`getrandom` and `AT_RANDOM` come from the kernel generator of ADR 0185 on
every CPU, with or without RDRAND, and the program requires both. GoOS
answers one random check in a way Linux never does: a `getrandom` of 300
bytes returns 256 on GoOS and 300 on Linux.

The `hostile` mode runs on Linux too (`userspace/linux/run-on-linux.sh
abi-probe hostile`, and the strict run above). Two of its checks are left to
GoOS by design: `O_NONBLOCK` at `open` is `EOPNOTSUPP`, and anonymous memory
is never executable.

Results the program reads without comparing also differ: Linux lists `.` and
`..` in a directory and GoOS does not; the identity calls return the
container's values on Linux and the compatibility PID, parent 1, and user 1000
on GoOS; `RLIMIT_NOFILE` is 64 on GoOS.

What the startup calls are for:

| Call | Made by |
| --- | --- |
| `arch_prctl(ARCH_SET_FS)`, `set_tid_address` | `__init_tp`, installing the thread pointer |
| `ioctl(1, TIOCGWINSZ)` | the first stdout write, asking whether fd 1 is a terminal |
| first `writev(1)` | the first line; stdout is fully buffered afterwards |
| `brk(0)`, `brk(+2 pages)`, fixed `mmap` | malloc's metadata area and its guard page |
| two `mmap`, two `munmap` | the 64-byte and the 1 MiB allocation, and `free` |
| last `writev(1)`, `exit_group` | the stdio flush in `exit`, then `_Exit` |

musl reaches the kernel through the legacy numbers where x86_64 has them:
`open`, `stat`, `lstat`, `rename`, `rmdir`, `unlink`, `chdir`, and `getcwd`.
The musl sources TinyGo ships leave out the directories that hold `mkdir`,
the stat wrappers, and `readdir`, so the fixture makes those calls through
`syscall()` with the numbers musl's wrappers use.

Fields of `struct stat` differ between the two systems where the fixture does
not compare them: GoOS reports owner 1000, link count 1 for a directory, and
`st_blocks` from the size alone. `ioctl(TIOCGWINSZ)` fails with `ENOTTY` on
both.

## Socket probe

`netprobe` with no argument runs sixteen groups over 127.0.0.1 and prints
`<group> ok` for each, then `netprobe ok`; a group name runs one group.
The groups cover `socket` errors and flags, `sockaddr` lengths, `bind`,
`listen` and `accept4`, `connect`, stream reads and writes, `shutdown`,
`SIGPIPE`, `poll`, `select` and `pselect6`, UDP, `dup` and `fork`,
close-on-exec across `execve`, `EINTR` and `SA_RESTART`, options, and the
file calls on a socket. The source header lists what each group checks.
The other modes (`resolve`, `fetch`, `connect`, `reset`, `silent`,
`udp-echo`, `inherit`, `serve`, `hold`) serve `make test-linux-network`.
`bench`, `bench-stream`, `bench-rr`, `bench-connect`, `bench-udp`, `remote` and
`remote-serve` print `bench NAME key=value` lines for
`make bench-pve-linux-network`.

The bundled musl has no `network`, `select` or `stat` sources, so the probe
makes those calls through `syscall()`. For the same reason it has no
`getaddrinfo`: `netprobe resolve` reads `/etc/hosts`, sends an A query over
UDP to the first `nameserver` in `/etc/resolv.conf`, and repeats it over TCP
when the answer comes back truncated, as musl's resolver does. The gate
covers musl's own `getaddrinfo` through curl and BusyBox `wget`.

`run-on-linux-kernel.sh KERNEL BUSYBOX netprobe` boots Linux with loopback
up, runs every group, then `serve` and `fetch` against each other, `inherit`
and `hold` against BusyBox `nc -e cat`, and BusyBox `httpd`, `wget` and
`nc` over loopback; `CURL=path` adds curl. Every group passes on Linux
6.12.114, the Alpine 3.22 `virt` kernel, with BusyBox 1.38.0
(`9209cc9efa5840f06e0e61f78c1ca4b9a374eb6508ac0bd831cf53181a86f2db`, with
the `nc`, `wget`, `httpd` and `sha256sum` applets) and curl 8.22.0 for
`x86_64-pc-linux-musl`
(`5f8fa1c76781b051939f808bee042bdfb3998fff9dbee060a27d8c4613c8c692`).

The probe checks the shape both systems give where GoOS documents another
bound or another choice:

| Check | Linux | GoOS | The probe requires |
| --- | --- | --- | --- |
| largest UDP datagram | 65507 bytes | 4096 bytes | 4096 bytes arrive whole, 65508 fail with `EMSGSIZE` and nothing arrives, 65000 arrive whole or fail the same way |
| `SO_RCVBUF`, `SO_SNDBUF` | twice the request, up to a sysctl | the bounded capacity | positive, at least 4096 after a request for 4096, positive after a request for 1 GiB |
| ephemeral ports | 32768 to 60999 | 49152 to 65535 | a nonzero port |
| backlog | clamped to `somaxconn` | clamped to the native maximum | `listen` with 1000 succeeds |
| `TCP_MAXSEG`, `IP_TTL` | 65483 on loopback, 64 | the native MSS and TTL | 1 to 65535, 1 to 255 |
| `TCP_NODELAY` 0, `IP_TTL` set, `SO_REUSEPORT` | accepted | refused | not checked |
| `pselect6` timespec after a timeout | the time left, zero | unchanged | zero or unchanged |
| `select` with `nfds` past the table | clamped | `EINVAL` past 64 | not checked |
| `SHUT_RD` with unread bytes | returns them, then end of file | drops them | `SHUT_RD` on an empty socket: end of file, write side open |
| `AF_INET6`, `AF_UNIX`, `AF_NETLINK`, `AF_PACKET`, `SOCK_RAW`, `SOCK_SEQPACKET` | supported | refused | refused, on GoOS only |
| a second `connect` after a nonblocking connect finished | 0, then `EISCONN` | | 0 or `EISCONN`, then `EISCONN` |
| close with unread bytes | sends a reset | | not checked; the gate checks a reset from the peer |

## Static PIE probe

`pie-probe` is a musl static PIE: an `ET_DYN` file with `PT_DYNAMIC` and no
`PT_INTERP`. `build.sh` compiles a second copy of musl
position-independent and links the probe against it as a static PIE. The
probe's own start code takes its base from the run-time address of its ELF
header, applies the image's `R_X86_64_RELATIVE` relocations, and then
enters musl's `__libc_start_main`. Each run prints
`pie base=... end=... brk=...` and checks `AT_PHDR`, `AT_PHENT`,
`AT_PHNUM`, `AT_ENTRY`, `AT_RANDOM`, the initial stack, its relocated data
and RELRO pointers, TLS, `getrandom`, and that brk starts on the page after
the image and grows. `pie-probe fork` checks that a child keeps the
parent's base; `pie-probe exec N` re-executes itself N times, and each image
prints its own base. `make test-linux-aslr` runs it (ADR 0219).

## File system benchmark

`fsbench DIR [SCALE [DATA_MIB]]` times file system calls in
`DIR/fsbench.PID` and removes that directory when it finishes. Run the same
binary on GoOS, with an ext4 volume mounted read-write, and on Linux with
ext4 on a virtio disk in the same KVM node. SCALE runs from 1 to 16 and
multiplies the file counts. DATA_MIB, 1 to 1024, sets the data file, 64
MiB times SCALE by default; a small file system such as GoOS's `/tmp`
takes a smaller one.

Each workload prints one `bench NAME key=value` line. `us_per_op` and
`mib_s` carry one decimal. Times come from `CLOCK_MONOTONIC` and include
the `fsync` that ends a workload.

| Line | Workload |
| --- | --- |
| `create` | `2000*SCALE` empty files in one directory, then `fsync` of the directory |
| `stat` | `stat` of each file |
| `readdir` | `getdents64` to the end of that directory; `entries=` must equal the file count |
| `unlink` | `unlink` of each file, then `fsync` of the directory |
| `deep` | 100 nested directories, a file at the bottom created, `stat`-ed by its full path and removed, then the directories removed |
| `seq-write` | DATA_MIB in 1 MiB writes, then `fsync` |
| `seq-read` | that file in 1 MiB reads |
| `rand-write` | 2000 aligned 4 KiB `pwrite` calls at offsets from a seeded LCG, then one `fsync` |
| `rand-read` | 2000 aligned 4 KiB `pread` calls at seeded offsets |
| `fsync-4k` | 200 rounds of a 4 KiB `pwrite` at offset 0 and `fsync`: the commit latency |
| `replace` | 200 rounds of `open(O_CREAT\|O_TRUNC)`, 4 KiB write, `fsync`, `close`, and `rename` over a fixed name |
| `sparse` | one byte at 5 GiB in a new file, `fstat`, and a `pread` of that byte |
| `parallel` | for 1, 2, 4 and 8 forked processes, each in its own directory, `200*SCALE` rounds of create, 4 KiB write, close and unlink; `us_per_op` and `ops_s` cover all processes |

`fsbench DIR readonly` runs only the read-only workload: for 1, 2, 4 and 8
forked processes, each looping `READONLY_ROUNDS` rounds of `open`, a 4 KiB
`read`, `fstat` and `close` over `READONLY_FILES` files; `ops_s` is the
aggregate lookup/stat/read rate per client count.

`fsbench DIR fill` fills the file system instead: it writes 1 MiB pieces
into one file until a write fails with `ENOSPC`, prints `bench fill
mib=N`, checks that a further write fails with `ENOSPC` and nothing else,
removes the file, syncs the directory, writes 8 MiB again and prints
`bench refill ok=1`. Run it only on a volume you mean to fill.

The run ends with `bench ok`. A failed call prints `fsbench: STEP: errno N`
on stderr and exits with status 1, leaving its files in place. `sparse`
prints `skipped=EFBIG` or `skipped=ENOSPC` when the file system refuses the
offset; a wrong size or byte prints `ok=0`, and the run then ends with
`bench failed`. A `fork` refused with `ENOSYS` or `EAGAIN` turns that
`parallel` line into `skipped=`. The bundled musl has no stat, mkdir or
directory sources, so the program makes those calls through `syscall()`.

## License

The fixture sources in this directory are part of GoOS and carry its license.
`prebuilt/musl-hello` and the other C fixtures also contain musl code. musl is MIT licensed;
[COPYRIGHT.musl](COPYRIGHT.musl) is the notice from the sources TinyGo ships.
