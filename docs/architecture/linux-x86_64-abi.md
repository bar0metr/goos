# Linux x86_64 ABI matrix

This document is the Linux compatibility contract of the current source: what
a static Linux x86_64 program can call, what each call does, and where the
answer differs from Linux. Release-specific contracts remain in
`docs/releases`. [linux-compat.md](linux-compat.md) describes how the layer is
built. The [application catalog](../development/linux-application-compatibility.md)
records scoped results for external static binaries.

## Entry contract

- Process ABI must be `LinuxX8664`.
- Entry instruction is `SYSCALL`; native `int 0x80` is rejected.
- Arguments are `RDI`, `RSI`, `RDX`, `R10`, `R8`, and `R9`; RAX is the number.
- Success is non-negative RAX; failure is `-errno`.
- RCX and R11 are clobbered by the architectural entry.
- The user stack is never used as a kernel stack.
- Return uses IRETQ, not SYSRETQ.
- User GS is zero; `ARCH_SET_GS` is unsupported.

## Syscall status

"Partial" means the call works for the uses listed and refuses the rest with
an errno; nothing is accepted and ignored.

| Syscall | Status | Notes |
| --- | --- | --- |
| `read(0)` | implemented | streams block without polling; a handled signal interrupts the wait with `EINTR` or restarts it under `SA_RESTART`; files read at their position, at most 64 KiB per call; a directory is `EISDIR`; a socket reads as `recv` with no flags |
| `write(1)` | implemented | streams: at most 4096 bytes land whole, larger writes move in bounded chunks with partial writes; files at their position or at the end for `O_APPEND`, at most 64 KiB per call; a socket writes as `send` with no flags and raises `SIGPIPE` on `EPIPE` |
| `open(2)` | implemented | `openat` from the working directory; musl's `open()` uses it |
| `close(3)` | implemented | frees the descriptor, then releases the stream handle, the VFS file, or the directory record |
| `stat(4)`, `fstat(5)`, `lstat(6)`, `newfstatat(262)` | implemented | synthetic mode, owner, and link count; `lstat` is `stat`; `newfstatat` takes `AT_EMPTY_PATH` |
| `poll(7)`, `ppoll(271)` | implemented | at most the soft `RLIMIT_NOFILE` entries, more is `EINVAL`; streams sleep on native readiness; sockets read the session's readiness page and sleep on its channel, with `POLLRDHUP`; files and devices always ready; `POLLHUP`, `POLLERR`, `POLLNVAL`; a handled signal ends it with `EINTR` |
| `select(23)`, `pselect6(270)` | implemented | the readiness of `poll` over three sets of descriptors below the table's capacity; a descriptor in a set that is not open is `EBADF`; the exceptional set stays empty; the time left is written back; a handled signal ends it with `EINTR` |
| `rt_sigpending(127)` | implemented | the signals pending while blocked; a set size over 8 bytes is `EINVAL` |
| `eventfd(284)`, `eventfd2(290)` | implemented | a 64-bit counter with `EFD_SEMAPHORE`, `EFD_NONBLOCK` and `EFD_CLOEXEC`; `read` takes the value or one of it, `write` adds; an empty read or a full write waits, or is `EAGAIN` when nonblocking; `poll` and `select` see both directions; 64 counters for all families; vectored I/O is `EINVAL` |
| `socket(41)` | implemented | `AF_INET` with `SOCK_STREAM` (TCP) or `SOCK_DGRAM` (UDP), protocol 0 or the matching one, `SOCK_NONBLOCK` and `SOCK_CLOEXEC`; other families `EAFNOSUPPORT`, raw and sequenced-packet sockets `ESOCKTNOSUPPORT`, a wrong protocol `EPROTONOSUPPORT`; a family without a network session `ENETDOWN`; served by `linuxsockd` over the family's GLNXSOCK3 session (ADR 0210); a socket past the family's 512 is `EMFILE`, past the service's 1024 `ENFILE` |
| `bind(49)`, `listen(50)`, `getsockname(51)`, `getpeername(52)`, `shutdown(48)` | implemented | `sockaddr_in` of at least 16 bytes, longer than 128 `EINVAL`; `SO_REUSEADDR` goes with the bind; a nonzero port below 1024 is `EACCES`, since a Linux program runs as uid 1000 without `CAP_NET_BIND_SERVICE`; the backlog is cut at 4096; a returned address is cut to the caller's length and its full length reported; after `SHUT_RD` buffered bytes are still read, then end of file |
| `connect(42)` | implemented | a blocking connect waits until the socket is writable and reports the outcome; a nonblocking one is `EINPROGRESS`, the next one `EALREADY` until it finished, then its outcome once, then `EISCONN`; `SO_SNDTIMEO` bounds the wait; `AF_UNSPEC` is `EOPNOTSUPP` |
| `accept(43)`, `accept4(288)` | implemented | `SOCK_NONBLOCK` and `SOCK_CLOEXEC`, other flags `EINVAL`; a full descriptor table is `EMFILE` before a connection is taken; `SO_RCVTIMEO` bounds the wait |
| `sendto(44)`, `sendmsg(46)`, `recvfrom(45)`, `recvmsg(47)` | implemented | at most 16 vector elements, more `EMSGSIZE`; 4096 bytes per exchange and 64 KiB per call; a datagram of more than 4096 bytes `EMSGSIZE`; `MSG_PEEK`, `MSG_WAITALL`, `MSG_TRUNC`, `MSG_DONTWAIT`, `MSG_NOSIGNAL`; `MSG_OOB` and `MSG_DONTROUTE` `EOPNOTSUPP`; a control message to send `EOPNOTSUPP`, none received; `EPIPE` raises `SIGPIPE` without `MSG_NOSIGNAL` |
| `setsockopt(54)`, `getsockopt(55)` | implemented | the kernel answers `SO_TYPE`, `SO_DOMAIN`, `SO_PROTOCOL`, `SO_ACCEPTCONN`, `SO_REUSEADDR`, `SO_RCVTIMEO`, `SO_SNDTIMEO`, and reads `SO_KEEPALIVE`, `SO_LINGER`, `SO_BROADCAST` as off and accepts only off; `SO_ERROR` reads and clears the pending error; `SO_SNDBUF`, `SO_RCVBUF`, `TCP_NODELAY`, `TCP_MAXSEG`, `IP_TTL` go to `linuxsockd`; an unknown level `EOPNOTSUPP`, an unknown name `ENOPROTOOPT` |
| `lseek(8)` | implemented | files by `SEEK_SET`, `SEEK_CUR`, `SEEK_END`; streams are `ESPIPE`; a device stays at 0; no `SEEK_DATA` or `SEEK_HOLE` |
| `mmap(9)` | partial | anonymous private mappings at a kernel-chosen address, with `MAP_STACK` and `MAP_NORESERVE` as hints; the descriptor is ignored; no fixed, file-backed, or executable mappings |
| `mprotect(10)` | partial | anonymous `PROT_NONE`, read-only, or read-write; on the program's own image segments only rights taken away (glibc's `PT_GNU_RELRO`), never given back; executable protection refused |
| `munmap(11)` | implemented | page-aligned anonymous ranges; owned pages and quota are released |
| `brk(12)` | implemented | 64 MiB bounded heap after the highest load segment |
| `rt_sigaction(13)`, `rt_sigprocmask(14)` | partial | dispositions per process and the blocked mask per thread; handlers run at system call returns; unblocking delivers what is pending; flags GoOS cannot honor `EINVAL` |
| `rt_sigreturn(15)` | implemented | restores registers and mask from the handler's frame; a frame returning outside the user half ends the process with `SIGSEGV` |
| `ioctl(16)` | partial | a terminal takes `TCGETS`, `TCSETS`, `TCSETSW`, `TCSETSF`, `TIOCGWINSZ`, `TIOCSWINSZ`, `TIOCGPGRP`, `TIOCSPGRP`, `TIOCGSID`, `FIONREAD`, `TCFLSH`, and `TCSBRK` (ADR 0206); a socket takes `FIONREAD`, `FIONBIO`, and `SIOCATMARK`, a device request (`0x89xx`) on it is `EOPNOTSUPP`; any other request, and every request on a pipe, file, or device, is `ENOTTY` |
| `pread64(17)`, `pwrite64(18)` | implemented | files at an offset, position unchanged; three VFS exchanges; streams are `ESPIPE` |
| `readv(19)`, `writev(20)` | implemented | streams and files; at most 16 elements and 64 KiB per call; a stream vector of at most 4096 bytes lands whole |
| `pipe(22)`, `pipe2(293)` | partial | a native stream with an 8176-byte ring; `pipe2` takes `O_CLOEXEC`, other flags `EINVAL`; `EPIPE` and `SIGPIPE` with no reader |
| `access(21)`, `faccessat(269)` | partial | capability-scoped calls succeed or report `EACCES`/`EROFS` from the VFS session; stored owner, group, and mode bits do not add DAC checks (ADR 0235) |
| `madvise(28)` | partial | `MADV_DONTNEED` on anonymous ranges |
| `sched_yield(24)` | implemented | the return is a scheduling point: other runnable tasks on the processor run first |
| `sched_setaffinity(203)` | implemented | TID 0, the caller's TID, or another thread of its thread group (ADR 0188); reads the first 64 bits and drops offline processors; `EINVAL` for a set under 8 bytes or a mask with no online processor, `EFAULT` for a bad pointer, `ESRCH` for another ID; threads and forked children inherit the mask |
| `sched_getaffinity(204)` | implemented | the same targets: the thread's mask of online processors, 8 bytes; `ESRCH` for another ID, `EINVAL` for a buffer under 8 bytes or not a multiple of 8 |
| `getcpu(309)` | implemented | the processor the caller runs on, and node 0 |
| `dup(32)`, `dup2(33)`, `dup3(292)` | implemented | duplicates share position and status flags |
| `pause(34)` | implemented | sleeps until a handled signal, then `EINTR` |
| `nanosleep(35)` | implemented | a timer deadline checked against the monotonic clock, never early; a handled signal ends it with `EINTR` and the time left |
| `getpid(39)`, `getppid(110)`, `gettid(186)` | implemented | `getpid` is the process's compatibility PID; `gettid` is the calling thread's TID, which equals the PID for the first thread; the parent is the forking process, or 1 for a launched or orphaned one |
| `clone(56)` | partial | `SIGCHLD` and `CLONE_VM\|CLONE_VFORK\|SIGCHLD` create a new Process and private address space; the five thread-sharing flags with a stack create a Task in the caller's Process and address space, with `CLONE_SETTLS`, `CLONE_PARENT_SETTID`, `CLONE_CHILD_SETTID`, `CLONE_CHILD_CLEARTID`, `CLONE_SYSVSEM`, and `CLONE_DETACHED` optional (ADR 0177, ADR 0179); 8 tasks per process and a 16-slot native task reserve, `EAGAIN` past either bound; namespace flags `EINVAL` |
| `fork(57)` | implemented | a private copy of every touched page; descriptors share open-file descriptions; family and global process budgets give `EAGAIN` |
| `vfork(58)` | partial | a private copy as `fork`; the parent waits until the child replaces its image or exits |
| `execve(59)` | implemented | replaces the current image with a static Linux `ET_EXEC` or supported static PIE; no interpreter, shebang, PATH search, or native GoOS image |
| `wait4(61)` | partial | a child by PID, any child, or the children of a process group; `WNOHANG`, `WUNTRACED`, and `WCONTINUED` (ADR 0206); `rusage` holds user time only |
| `kill(62)`, `tkill(200)`, `tgkill(234)` | partial | a PID names any process of the caller's family; `0` and `-pgid` name a group in the caller's family and session; `-1` is `EINVAL`; a fatal signal ends a sleeping target at once, a stop signal stops it |
| `fsync(74)`, `fdatasync(75)` | implemented | a regular file flushes the whole persistent volume through the VFS and succeeds only when the flush did; a directory succeeds; a pipe, terminal, or device is `EINVAL` |
| `setpgid(109)`, `getpgrp(111)`, `setsid(112)`, `getpgid(121)`, `getsid(124)` | implemented | sessions and groups within the caller's family (ADR 0206); another family's process is `ESRCH` |
| `exit(60)`, `exit_group(231)` | implemented | end the task, or every task of the process |
| `uname(63)` | implemented | `Linux`, `goos`, `6.0.0-goos`, the GoOS release, `x86_64` |
| `fcntl(72)` | partial | `F_DUPFD`, `F_DUPFD_CLOEXEC`, `F_GETFD`, `F_SETFD`, `F_GETFL`, `F_SETFL` for `O_APPEND` and `O_NONBLOCK`; others `EINVAL` |
| `chmod(90)`, `fchmod(91)`, `fchmodat(268)` | implemented | stores the low 12 mode bits on ext4; FAT32 and RAMFS have no Unix mode and return `EOPNOTSUPP` (ADR 0235) |
| `chown(92)`, `fchown(93)`, `lchown(94)`, `fchownat(260)` | implemented | uint32 ownership with `UINT32_MAX` meaning omitted at the syscall boundary; requires the VFS metadata-admin authority inside the session scope, otherwise `EPERM`; no-change is an authorized no-op (ADR 0235) |
| `setxattr(188)`, `lsetxattr(189)`, `fsetxattr(190)`, `getxattr(191)`, `lgetxattr(192)`, `fgetxattr(193)`, `listxattr(194)`, `llistxattr(195)`, `flistxattr(196)`, `removexattr(197)`, `lremovexattr(198)`, `fremovexattr(199)` | implemented | ext4 inode-body and external attributes with Linux create/replace flags, size queries, short-buffer `ERANGE`, missing `ENODATA`, `E2BIG` above 64 KiB values, no-follow and live descriptor forms; `user.*` follows scope, privileged namespaces need the trusted xattr-admin right, otherwise `EPERM` and hidden from list (ADR 0236) |
| `getcwd(79)`, `chdir(80)` | implemented | the working directory; `chdir` requires an existing directory |
| `rename(82)`, `renameat(264)`, `renameat2(316)` | partial | files replace an existing target, directories need a free name; `renameat2` takes no flags |
| `mkdir(83)`, `mkdirat(258)` | implemented | the mode is ignored |
| `rmdir(84)`, `unlink(87)`, `unlinkat(263)` | implemented | a name some session holds open is `EBUSY` |
| `readlink(89)`, `readlinkat(267)` | implemented | GoOS has no symbolic links: a name that exists is `EINVAL`, a missing one `ENOENT`; `/proc/self/exe` is `ENOENT` as on a Linux without `/proc` |
| `umask(95)` | implemented | a mask per process, 022 at launch, kept across `fork` and `execve`; FAT32 stores no mode, so it changes no file |
| `gettimeofday(96)` | implemented | the realtime clock in microseconds; the timezone is UTC |
| `sysinfo(99)` | partial | uptime, the managed RAM, free pages, and the process count; no swap, load, shared, or buffer figures |
| `getuid(102)`, `getgid(104)`, `geteuid(107)`, `getegid(108)` | implemented | 1000 |
| `setuid(105)`, `setgid(106)` | partial | succeed for 1000, `EPERM` otherwise |
| `getgroups(115)` | implemented | no supplementary groups |
| `time(201)` | implemented | the realtime clock in seconds |
| `futex(202)` | partial | `FUTEX_WAIT`, `FUTEX_WAKE`, and their bitset forms, private or shared, with relative or absolute timeouts; `FUTEX_REQUEUE` and `FUTEX_CMP_REQUEUE`, which musl's condition variables use; a handled signal ends a wait with `EINTR`; priority inheritance, wake-op, and multi-word waits `ENOSYS` |
| `rt_sigsuspend(130)` | implemented | a temporary mask until a handled signal, then `EINTR`; the handler's return restores the mask |
| `arch_prctl(158)` | partial | `ARCH_SET_FS` and `ARCH_GET_FS`; GS operations refused |
| `getdents64(217)` | implemented | one VFS exchange per directory batch; whole records only; no `.` or `..` |
| `set_tid_address(218)` | implemented | stores the address per thread and returns the TID; when a thread ends while its process lives, the word is zeroed and one waiter woken |
| `clock_gettime(228)` | implemented | realtime and monotonic clocks and their variants; CPU-time clocks `EINVAL` |
| `openat(257)` | implemented | files, directories, `/dev/null`, and `/dev/zero`; `O_CREAT`, `O_EXCL`, `O_TRUNC`, `O_APPEND`, `O_DIRECTORY`, `O_CLOEXEC`; other flags `EOPNOTSUPP` |
| `prlimit64(302)` | partial | reports fixed limits of the caller; a new limit is `EPERM` |
| `set_robust_list(273)` | unsupported | `ENOSYS` for the 24-byte structure because thread exit lacks robust-futex owner-death handling; other lengths `EINVAL` (ADR 0179) |
| `getrandom(318)` | partial | bytes from the kernel's ChaCha20 generator, seeded from RDRAND when present and from timing jitter (ADR 0185); at most 256 per call; never blocks |
| `utimensat(280)` | implemented | access and modification times independently, `UTIME_NOW`, `UTIME_OMIT`, nanosecond precision where the inode stores it, a null path and `AT_EMPTY_PATH` descriptor forms; stored on ext4, while FAT32 and RAMFS accept only modification time and reject access time with `EOPNOTSUPP` (ADR 0235) |
| `statx(332)` | implemented | the status `stat` reports, as `struct statx`; `STATX_BTIME` when the filesystem has a creation time |
| every other number | `ENOSYS` | counted and recorded; nothing is faked |

Calls programs commonly make that still return `ENOSYS`, with what musl or
BusyBox does about it:

| Syscall | Effect of `ENOSYS` |
| --- | --- |
| `sigaltstack(131)` | no alternate signal stack |
| `sendfile(40)` | BusyBox `cat` and `cp` fall back to `read` and `write` |
| `utimes(235)`, `futimesat(261)` | a program that uses them in place of `utimensat` cannot set a time |
| `ftruncate(77)`, `statfs(137)`, `preadv(295)`, `pwritev(296)` | not implemented |

Wrong-ABI Linux entry returns `-EPERM`. A noncanonical or non-user return RIP
or RSP retires the task rather than attempting an unsafe IRETQ.

The declared planning namespace uses canonical x86_64 Linux numbers and is
separate from native kernel-call operations. It is bounded through `statx(332)`
and includes later candidates; membership claims neither implementation nor
0.2.0 release scope. The decoder snapshots RDI, RSI, RDX, R10, R8, and R9 as
scalars. Pointer interpretation remains the responsibility of a syscall handler
using checked copyin/copyout.

A blocking handler may persist one continuation per generation-safe Task ID.
Continuation storage has one record per scheduler slot, 256 of them, taken
from the page allocator on the slot's first blocking call and kept for the
slot's later tasks. It rejects a second
active call, stale task generations, correlation mismatches, repeated issue or
advance, embedded NUL in copied path data, and paths above `PathMax`. Blocking
clears the runnable bit and switches tasks; wake resumes the exact stage without
busy-waiting. Lifecycle and kill paths remove the continuation before a task
slot can be reused.

`writev` copies the vector, then checks every element before it writes: a
length negative as `ssize_t` is `EINVAL`, and a non-empty element outside user
memory is `EFAULT`. An element that stalls after earlier bytes went out ends
the call with the count so far.

Each Linux process has a compatibility PID between 2 and 32767, allocated at
launch and distinct among live Linux processes. Each thread other than the
first has a TID from the same range, distinct from every live PID and TID; the
first thread's TID is the PID (ADR 0177). These are the only process and
thread identities a Linux program sees.

## VFS session

File calls translate to requests on the one VFS channel PID 1 granted. The
bridge numbers requests per session, blocks the task through its continuation,
and wakes it on a reply, on peer death, or after eight seconds.

| Event | Result |
| --- | --- |
| reply with the pending correlation and operation | the call completes with the translated VFS status |
| reply to an earlier, abandoned call | dropped; the wait continues |
| any other message on the session | `EIO`; attached handles are closed |
| VFS peer death | `EIO`; the session stays failed |
| deadline | `ETIMEDOUT` |
| process without the session handle or its rights | `EIO` |

## Paths

A path resolves in the GoOS VFS namespace from the process's working
directory, which the launch supplies. The resolver removes empty, `.`, and
`..` components in one bounded pass and produces an absolute path of at most
4096 bytes with components of at most 1024.

| Input | Result |
| --- | --- |
| unreadable path pointer | `EFAULT` |
| empty path | `ENOENT` |
| no terminator within 4096 bytes | `ENAMETOOLONG` |
| component over 1024 bytes, or result over 4096 bytes | `ENAMETOOLONG` |
| relative path, `dirfd` open but not a directory | `ENOTDIR` |
| relative path, `dirfd` not open | `EBADF` |
| path ending in `/`, `.`, or `..` that names a regular file | `ENOTDIR` |

A resolved path over 216 bytes reaches the VFS in a memory object attached to
the request.

## Process creation

`fork()` returns the child PID to the parent and zero to the child. Both
resume after the call with the same general-purpose registers, stack, and FS
base. The child owns a copy of every page the parent had touched; untouched
anonymous and brk pages stay demand-zero in both. The region map, protections,
stack guard, brk range, cwd, signal dispositions, and blocked mask are copied.
Every descriptor refers to the parent's open-file description, so both
processes move one file position and see one set of status flags. Close-on-exec
bits are copied and stay per descriptor.

The child does not inherit pending signals, a syscall in progress, or the
address `set_tid_address` recorded. A full family or global process budget is
`EAGAIN`. A copy the child quota or physical memory cannot hold is `ENOMEM`,
and no child exists afterwards (ADR 0158).

`vfork()` and `clone(CLONE_VM|CLONE_VFORK|SIGCHLD, stack)` create the same
private child and suspend the caller until the child's `execve` succeeds or
the child exits. The child never shares the parent's memory, so its writes
stay its own. `clone(SIGCHLD, stack)` is `fork`. A nonzero stack becomes the
child's stack pointer; one outside the user range is `EINVAL`. The thread
form, `CLONE_VM|CLONE_FS|CLONE_FILES|CLONE_SIGHAND|CLONE_THREAD` with a stack,
creates a thread in the caller's process (ADR 0177). Any other flag set,
including a thread with no stack of its own, is `EINVAL`.

## Pipes

`pipe(fds)` and `pipe2(fds, flags)` return a read end and a write end on the
two lowest free descriptors. `pipe2` accepts `O_CLOEXEC`; `O_NONBLOCK`,
`O_DIRECT`, and unknown flags are `EINVAL`. An unwritable `fds` is `EFAULT`,
a full stream quota `EMFILE`, and a full stream registry `ENFILE`.

The read end refuses writes and the write end reads, both with `EBADF`.
`lseek` is `ESPIPE`, `ioctl` is `ENOTTY`, and `fstat` reports a FIFO with the
same device and inode for both ends. `F_GETFL` reports `O_RDONLY` or
`O_WRONLY`. A read waits for data and returns 0 once every write end is
closed, in whichever process held it. A `write` or `writev` to a pipe with
no reader fails with `EPIPE` and raises `SIGPIPE` in the writer. By default
`SIGPIPE` ends the writer; ignored, the call just fails; blocked, it stays
pending; handled, the handler runs before the call returns `EPIPE`.

`PIPE_BUF` is 4096. A write or a readable vector of at most that many bytes
waits for room for all of it and lands whole, so two writers never interleave
inside such a write. A larger write moves what fits and returns the count
(ADR 0162).

## Waiting for children

`wait4(pid, status, options, rusage)` reaps a child of the caller: the one
`pid` names, or any child for -1. A zombie is consumed at once and its PID is
returned with the wait status: the exit status in bits 8 to 15, or the
terminating signal in the low seven bits. With only running matches, `WNOHANG`
returns 0 and a plain call sleeps until a child exits. No matching child is
`ECHILD`, including after the last one was reaped.

Process-group targets, 0 and below -1, are `EINVAL`, and so are `WUNTRACED`,
`WCONTINUED`, and unknown options. `__WALL` and `__WNOTHREAD` are accepted.
An unwritable `status` or `rusage` is `EFAULT` and leaves the child waitable.
`rusage` reports the child's CPU time as user time with every other field zero
(ADR 0161).

## Image replacement

`execve(path, argv, envp)` resolves `path` from the stored cwd and accepts only
static x86_64 ELF classes supported at launch. Empty paths are `ENOENT`.
Missing files preserve the VFS error; native images, interpreters, malformed
ELF, and rejected layouts are `ENOEXEC`.

The pointer vectors may be null, which supplies an empty vector. Otherwise the
kernel reads each 64-bit pointer through the old root until a null pointer. The
limits are 256 arguments, 256 environment entries, 32 KiB for one string, and
64 KiB for all copied strings and terminators. An unreadable vector, pointer, or
string is `EFAULT`. A vector, string, aggregate, or final stack above its bound
is `E2BIG`. Raw environment entries need no equals sign.

Success keeps PID, parentage, cwd, process handles, quotas, and every descriptor
without `FD_CLOEXEC`. Retained descriptors keep their shared description and
position. Final VFS descriptions selected by `FD_CLOEXEC` are closed through
the family VFS context; a close failure does not roll back the replacement.
The call discards the old image, stack, brk, anonymous mappings, and FS base.

Caught signal dispositions reset to default. Ignored dispositions, the
blocked mask, and pending signals remain. The process name becomes the path's
basename. `AT_EXECFN` contains the requested path.

## Files

A file call is one or more exchanges on the VFS session (ADR 0141). An open
stats the path, creates or truncates when the flags ask, and opens:

| Flags and target | Result |
| --- | --- |
| missing, no `O_CREAT` | `ENOENT` |
| missing, `O_CREAT` | the file is created and opened |
| existing, `O_CREAT\|O_EXCL` | `EEXIST` |
| regular file, `O_TRUNC` | the file is emptied and opened |
| regular file, `O_DIRECTORY` or a trailing slash | `ENOTDIR` |
| directory, read-only | a directory descriptor |
| directory with write access, `O_CREAT`, or `O_TRUNC` | `EISDIR` |
| `O_DIRECTORY\|O_CREAT`, or access mode 3 | `EINVAL` |
| any flag outside the accepted set | `EOPNOTSUPP` |

`O_LARGEFILE`, `O_NOCTTY`, and `O_NOFOLLOW` are accepted and change nothing.
A full descriptor table is `EMFILE`; a full VFS open-file table or directory
record table is `ENFILE`; a refused write open is `EROFS`.

A descriptor names a stream, a VFS file, or a directory. Duplicated
descriptors share one description with its position and status flags. A
directory description keeps its canonical path for `*at` relative resolution
and the live VFS handle for `fstat` and metadata or truncation; 32 directory
descriptions exist system-wide. A fourth kind of descriptor names a device;
see [Devices](#devices).

File bytes move through a 64 KiB memory object of the calling thread,
charged to the process and released when the thread ends (ADR 0177). A read or write of more is a short transfer. Reading a write-only
descriptor or writing a read-only one is `EBADF`. A write through `O_APPEND`
asks the VFS for the file length, seeks there, and writes; it is not atomic
against another writer.

| Call | Errors beyond path resolution |
| --- | --- |
| `lseek` | `EINVAL` for a negative result or an unknown whence, `ESPIPE` for a stream |
| `pread64`, `pwrite64` | `EINVAL` for a negative offset, checked before the descriptor; `ESPIPE` for a stream; `EISDIR` reading and `EBADF` writing a directory |
| `getcwd` | `ERANGE` for a buffer shorter than the path and its terminator |
| `chdir` | `ENOENT`, `ENOTDIR` |
| `mkdir` | `EEXIST`, `ENOENT`, `ENOTDIR`, `EROFS`, `ENOSPC` |
| `unlink` | `EISDIR` for a directory, `EBUSY` for an open file or a mount point |
| `rmdir` | `ENOTDIR` for a file, `ENOTEMPTY`, `EBUSY` for a mount point |
| `rename` | `EISDIR` for a file onto a directory, `EEXIST` for a directory onto an existing name, `EBUSY` for an open target, `EXDEV` across mounts |

`pread64` and `pwrite64` move the VFS position to the offset, transfer, and
move it back to where the description has it, so the position a program sees
never changes (ADR 0150). A transfer that fails still restores it. A
descriptor opened with `O_APPEND` writes at the end of the file whatever
offset `pwrite64` names, which is the Linux behavior.

`ftruncate` returns `ENOSYS`.

## Devices

The kernel serves three device names itself, with no VFS exchange
(ADR 0150). It recognizes them after path resolution, so `/dev/../dev/null`
and a relative path that resolves there name the same device.

| Path | `open` | `read` | `write` | Device number |
| --- | --- | --- | --- | --- |
| `/dev/null` | a descriptor | 0, end of file | the count, bytes discarded | 1, 3 |
| `/dev/zero` | a descriptor | zero bytes, at most 64 KiB per call | the count, bytes discarded | 1, 5 |
| `/dev/tty` | a new description of the controlling terminal; `ENXIO` without one | as the terminal | as the terminal | 5, 0 |

`stat`, `fstat`, and `statx` report `S_IFCHR\|0666` with the device number in
`st_rdev`, and `access` answers from that mode. `readv`, `writev`, `pread64`,
and `pwrite64` work as `read` and `write` do; a write never reads the memory
it is given, so the buffer need not be mapped. `lseek` returns 0 and `ioctl`
`ENOTTY`.

| Call on a device name | Result |
| --- | --- |
| `open` with `O_DIRECTORY` or a trailing slash, a path beneath the name | `ENOTDIR` |
| `open` with `O_CREAT\|O_EXCL` | `EEXIST` |
| `unlink`, `rename` from or onto it | `EACCES` |
| `mkdir` | `EEXIST` |
| `rmdir`, `chdir` | `ENOTDIR` |

`/dev` is no directory: `stat("/dev")` is `ENOENT` and no listing shows the
three names. Native programs do not see them.

Two more names hold text, for programs that count processors from sysfs as
older glibc's `get_nprocs` does:

| Path | Contents |
| --- | --- |
| `/sys/devices/system/cpu/online` | the online processors as a Linux CPU list, such as `0-3` |
| `/sys/devices/system/cpu/possible` | every processor the firmware lists, in the same form |

They read and `pread` as regular files of mode 0444 and size 4096; `lseek`
moves the offset. Opening one for writing or with `O_CREAT` is `EACCES`.

## Metadata changes

`chmod`, `fchmod`, `fchmodat`, `chown`, `fchown`, `lchown`, `fchownat`, and
`utimensat` send one mask-based VFS `OperationSetMetadata` request
(ADR 0235). `stat` reports the stored mode, ownership, and nanosecond times.
Mode writes require the existing scoped VFS write policy. Ownership writes
also require the separate metadata-admin authority, which a local Linux
launch does not receive: changing or explicitly naming UID or GID fails
`EPERM`, including UID zero. Both ownership sentinels form a no-op that still
resolves the target and checks write authority. The sentinel exists only in
the ABI; `0xffffffff` is a valid stored ID.

Timestamps distinguish explicit values including epoch zero from omitted
fields and `UTIME_NOW`. One realtime sample serves both `NOW` fields; an
unavailable clock returns `EIO`. Both `UTIME_OMIT` values authorize and resolve
without changing ctime. Unknown flags, invalid nanoseconds, bad user pointers,
and values ext4 cannot represent fail before mutation.

Regular-file and directory descriptors address the live VFS handle across
rename and replacement. `fchmod`, `fchown`, descriptor `utimensat`, and
`fstat` follow the original directory even after another directory takes its
old name. For ordinary relative names, `fchmodat`, `fchownat`, and
`utimensat` carry the live directory handle and the relative path to VFS
version 19, which walks from the directory node. The result follows the
original directory even when another Linux family or a native process moves
it and puts a replacement at the old path. Parent components and trailing
slashes return `EOPNOTSUPP` from a live directory descriptor, so unsupported
forms never read the stale recorded name; a followed link returns `ELOOP`
from live traversal. Handle-only metadata keeps the complete VFS handle and
does not confuse any of its index bits with the relative request marker. A failed
directory open closes the VFS handle it
already received before returning the allocation errno. A device, stream, or
unsupported filesystem field returns an explicit error instead of pretending
success.

## Extended attributes

The twelve xattr calls (`setxattr`, `lsetxattr`, `fsetxattr`, `getxattr`,
`lgetxattr`, `fgetxattr`, `listxattr`, `llistxattr`, `flistxattr`,
`removexattr`, `lremovexattr`, `fremovexattr`) use `GVF1` version 20
(ADR 0236). Path calls resolve through the session like other file calls;
the `l*` forms set `NoFollow`, and the `f*` forms address the live open
file or directory descriptor. A rename or replacement cannot redirect a
held file descriptor, and relative directory descriptors walk from the live
directory node. Values and buffers up to 64 KiB travel in a second
attached memory object that the handler opens bounded by the requested
size and closes after the exchange.

The syscall boundary validates the name (1 to 255 bytes, no NUL), flags
(only `XATTR_CREATE` and `XATTR_REPLACE`; unknown bits `EINVAL`), value
length (at most 65536 bytes, otherwise `E2BIG`) and user pointers before
any mutation. Both flags follow the Linux existence order: an existing name
with create returns `EEXIST`, a missing name with replace returns `ENODATA`.
A size-only get or list returns the required length; a short buffer returns
`ERANGE` without writing past its size; an empty value is distinct from a
missing attribute. Listing returns NUL-terminated names with a final NUL.

`user.*` reads and writes within ordinary scope on regular files and
directories; on a symbolic link or special file it reads as missing, is
hidden from listing and refuses mutation with `EPERM`. `trusted.*`,
`security.*`, `system.*` and POSIX or rich ACL entries require the separate
xattr-admin right; without it list hides them and get, set and remove
return `EPERM` for every process UID. This policy is stricter than the
namespace-specific errors a Linux kernel returns for a process without
`CAP_SYS_ADMIN`; GoOS never infers authority from UID, mode, ownership or
attributes and never silently drops an entry it cannot address. Read-only
or protected `user.*` mutations return `EROFS`; a backend without xattr
support returns `EOPNOTSUPP`; on-disk corruption returns `EUCLEAN`; a bad
descriptor returns `EBADF`. SFTP extended attributes remain unsupported.

## Directory listing

`getdents64` fills the buffer with whole `linux_dirent64` records, one VFS
exchange per directory batch (ADR 0143, ADR 0208). `d_ino` is the identity `st_ino` reports,
`d_off` the position after the entry, `d_type` `DT_REG` or `DT_DIR`. The
position lives in the directory's description: `lseek` to 0 rewinds and to a
`d_off` resumes. Each batch comes back through the calling thread's I/O memory
object. GoOS directories have no `.` and `..`, and the listing has
none.

A buffer too small for the next record is `EINVAL` when nothing was written
and ends the call otherwise. A descriptor that is not a directory is
`ENOTDIR`. One call runs at most 128 exchanges and may return fewer records
than the buffer holds.

## File status

`stat`, `lstat`, `fstat`, and `newfstatat` fill a 144-byte `struct stat`
written out from the Linux x86_64 header (ADR 0142). `statx` fills the
256-byte `struct statx` from the same answer (ADR 0150).

| Field | Value |
| --- | --- |
| `st_mode` | `S_IFREG\|0644` or `S_IFDIR\|0755`; no write bits for a read-only file or mount; `S_IFIFO\|0600` for a stream; `S_IFCHR\|0666` for a device |
| `st_rdev` | the device number of a device, zero otherwise |
| `st_uid`, `st_gid` | 1000 |
| `st_nlink` | 1 |
| `st_dev`, `st_ino` | the VFS mount identity and node identity; equal for two names of one file |
| `st_size`, `st_blocks`, `st_blksize` | the VFS size, that size in 512-byte units rounded up, 4096 |
| `st_atime`, `st_mtime`, `st_ctime` | one time: modification, else creation, else zero |

A file or directory descriptor is stat-ed through its live VFS handle; a
stream or a device is described without the VFS. `fstat` of a closed
descriptor is `EBADF`. A path that names a file and ends in a slash is
`ENOTDIR`. An unwritable buffer is `EFAULT`, reported after the path errors
as on Linux. An unknown `newfstatat` flag is `EINVAL`.

`statx` differs in three ways. `stx_mask` is `STATX_BASIC_STATS`, with
`STATX_BTIME` and `stx_btime` when the filesystem recorded a creation time;
the requested mask changes nothing. `stx_dev_major` and `stx_dev_minor` are
the halves `major()` and `minor()` give for `st_dev`. `AT_STATX_FORCE_SYNC`
and `AT_STATX_DONT_SYNC` are accepted; both at once, a reserved mask bit, or
an unknown flag is `EINVAL`. `statx` takes a null path with `AT_EMPTY_PATH`,
and `newfstatat` does when that is its only flag, as Linux 6.11 and later do.

## Vector I/O

`readv` and `writev` take at most 16 elements and move at most 64 KiB per
call (ADR 0144). The kernel copies the element array into fixed storage and
checks every element before a byte moves: a count over 16 or a negative
length is `EINVAL`, an element outside user memory `EFAULT`. Elements are
used in order and empty ones skipped.

A stream `readv` or `read` delivers what the stream holds, up to the request,
and blocks only while it has nothing. A stream `writev` or `write` returns
the count so far when the stream fills. On a file each is one VFS read or
write through the calling thread's I/O memory object. musl stdio uses both
calls.

## Identity, time, and limits

These calls answer from kernel state and ask no service (ADR 0145).

| Call | Answer |
| --- | --- |
| `getpid` | the process's compatibility PID, 2 to 32767 |
| `gettid` | the calling thread's TID, from the same range; the PID for the first thread |
| `getppid` | 1 for a launch root and an orphan; the forking parent's compatibility PID for a child |
| `getuid`, `geteuid`, `getgid`, `getegid` | 1000 |
| `setuid`, `setgid` | succeed for 1000, `EPERM` for any other value |
| `getgroups` | no supplementary groups |
| `uname` | `Linux`, `goos`, `6.0.0-goos`, `GoOS <release> Linux ABI`, `x86_64`, `(none)` |
| `clock_gettime` | clocks 0 and 5 read realtime; 1, 4, 6, and 7 read monotonic; others `EINVAL` |
| `nanosleep` | sleeps whole ticks, rounded up plus one, and again while the monotonic clock has not advanced by the request; returns 0; bad fields `EINVAL` |
| `prlimit64` | `RLIMIT_NOFILE` 1024 soft and 4096 hard, settable within the hard limit; `RLIMIT_STACK` 8 MiB, `RLIMIT_DATA` 64 MiB, `RLIMIT_CORE` 0, others unlimited |

`prlimit64` refuses a new limit with `EPERM`, another PID with `ESRCH`, and a
resource over 15 with `EINVAL`. A handled signal ends a sleep with `EINTR`.

## Signals

`rt_sigaction` and `rt_sigprocmask` keep what a program registers and report
it back (ADR 0151). The kernel generates `SIGCHLD` for a Linux parent when a
child ends and `SIGPIPE` for a writer whose `write` or `writev` fails with
`EPIPE`. An ignored signal that is not blocked is discarded; `SIGCHLD` is
ignored by default. A blocked signal stays pending, one instance per signal.

Pending signals the mask allows act when a system call returns: `SIGKILL`
first, then the lowest number. A default action ends the process with that
signal as its status. A handler starts on an x86_64 `rt_sigframe` below the
stack's red zone, with the signal, `siginfo`, and `ucontext` in RDI, RSI, and
RDX, and runs before the interrupted call returns to the program. The
interrupted x87 and SSE state lies above the frame as a 512-byte FXSAVE
image that `uc_mcontext.fpstate` points to, and the handler starts from the
initial state. `SA_NODEFER` and `SA_RESETHAND` take effect.
`rt_sigreturn` restores the saved registers, mask, and FXSAVE image; a
handler that edits the context changes what the interrupted call returns.
An `fpstate` the process cannot read, or one outside the user half, ends the
process with `SIGSEGV`; reserved MXCSR bits are cleared; a null `fpstate`
restores the initial state. XMM0 to XMM15, MXCSR, and the x87 state survive;
AVX state does not exist under GoOS (ADR 0163, ADR 0164, ADR 0174).

`kill`, `tkill`, and `tgkill` send `SIGHUP`, `SIGINT`, `SIGQUIT`, `SIGABRT`,
`SIGKILL`, `SIGUSR1`, `SIGUSR2`, `SIGPIPE`, `SIGALRM`, `SIGTERM`, or
`SIGCHLD` to any process of the caller's family, its parent included, as a
Linux process signals any process of its own user. A target outside the
family, a native process included, is `ESRCH`. A PID of 0
or below is `EINVAL`, and so is a signal outside the set. Signal 0 checks the
target. A signal the target would die of ends it at once, even asleep in a
call. Others wait for its next system call return (ADR 0166).

`rt_sigaction` accepts `SA_SIGINFO`, `SA_RESTORER`, `SA_NODEFER`,
`SA_RESETHAND`, `SA_NOCLDWAIT`, `SA_NOCLDSTOP`, `SA_ONSTACK`, and
`SA_RESTART`; any other flag is `EINVAL`. `SA_NOCLDWAIT` or `SIG_IGN` on
`SIGCHLD` leaves no zombie, and `wait4` then sleeps until the children end and
returns `ECHILD` (ADR 0165).

A handled signal interrupts a stream `read` or `write` that moved nothing,
`wait4`, `nanosleep`, `poll`, and `select`. A stream call or `wait4` restarts
after the handler under `SA_RESTART`, and fails with `EINTR` without it.
`nanosleep`, `poll`, and `select` always fail with `EINTR`; `nanosleep` and
`select` report the time left.
`wait4` returns a child that has already ended rather than `EINTR`. A file
operation waiting for the VFS is not interrupted, as Linux does not interrupt
regular-file I/O (ADR 0167).

| Call | Behavior |
| --- | --- |
| `rt_sigaction` | stores the 32-byte kernel `sigaction` for signals 1 to 64 and returns the previous one; `SIGKILL` and `SIGSTOP` are removed from the stored mask |
| `rt_sigprocmask` | `SIG_BLOCK`, `SIG_UNBLOCK`, `SIG_SETMASK` on a 64-bit mask; `SIGKILL` and `SIGSTOP` never enter it; a call with no new set reports the mask whatever the operation |
| either, set size other than 8 | `EINVAL` |
| `rt_sigaction` for signal 0 or above 64, or a new disposition for `SIGKILL` or `SIGSTOP` | `EINVAL` |
| `rt_sigprocmask` with an unknown operation and a new set | `EINVAL` |
| an unreadable or unwritable pointer | `EFAULT` |

Ctrl-C ends the process through the native kill path whatever it registered
for `SIGINT`. On a launch root it also ends every descendant with `SIGKILL`
(ADR 0170). A handler without
`SA_RESTORER`, or one whose frame does not fit or cannot be written, ends the
process with `SIGSEGV`.

## Polling

`poll` takes at most as many entries as the soft `RLIMIT_NOFILE`, read and
written 64 at a time (ADR 0212). A stream read end is ready with bytes in it
and reports `POLLHUP` when its writers are gone and it is empty; a write end
is ready while 4096 bytes fit and reports `POLLERR` when its readers are gone.
Files, directories, and devices are always ready. A closed descriptor reports
`POLLNVAL` and a negative one is skipped. A timeout of 0 returns at once, a
positive one never returns early, and any negative one waits without limit.
The wait uses native stream readiness and a timer, never a loop (ADR 0168).

`ppoll` takes a `timespec` timeout, a null one waiting without limit, and
writes the time left back. A non-null mask of size 8 replaces the signal mask
for the call. A handled signal the mask lets through ends the call with
`EINTR` unless a descriptor is ready, and its handler's return restores the
old mask. Any other return restores the old mask first (ADR 0169).

`select` and `pselect6` evaluate each descriptor of their read, write, and
exceptional sets as `poll` does and sleep the same way. A descriptor goes in
the read set for `POLLIN`, `POLLHUP`, or `POLLERR`, in the write set for
`POLLOUT` or `POLLERR`, and in the exceptional set for `POLLPRI`. No GoOS
descriptor has priority data, so the exceptional set comes back empty;
the write end of a pipe with no reader is in both other sets. The return
value counts set bits, so one descriptor can count twice.

| Case | Result |
| --- | --- |
| `nfds` negative | `EINVAL` |
| `nfds` above the table's capacity | cut to the capacity, 64 plus 1024 for each page the table holds, as Linux cuts it to `max_fds` |
| a set | only the 64-bit words `nfds` needs are copied in and back, 512 descriptors at a time; a null set is skipped |
| a descriptor below `nfds` in a set that is not open | `EBADF` for the call, the sets untouched |
| timeval | `tv_usec` carries whole seconds into `tv_sec` first, as on Linux; then negative seconds or microseconds are `EINVAL` |
| timespec | negative fields or `tv_nsec` of a second or more are `EINVAL` |
| a null timeout | no limit; a zero one returns at once |
| ready or timed out | the sets hold the ready descriptors, all clear after a timeout |
| any return after the timeout was read | the time left goes back to a nonzero timeout, a `timeval` for `select` and a `timespec` for `pselect6`, as the Linux system calls do; a C library `pselect` copies its argument, so its caller sees no change; a timeout that cannot be written does not fail the call |
| nothing ready and a handled signal the mask lets through | `EINTR`, also with a zero timeout |
| an unreadable set, timeout, or sixth `pselect6` argument | `EFAULT` |

The sixth `pselect6` argument points at a signal set address and its size.
A null set leaves the mask alone whatever the size; a non-null one needs size
8 (`EINVAL` otherwise) and is installed for the call as `ppoll` installs its
mask. The checks run in the Linux order: the sixth argument, the timeout,
the mask, then `nfds`, the sets, and the descriptors.

## Random bytes

`getrandom` and `AT_RANDOM` come from the kernel's generator (ADR 0185): a
ChaCha20 stream whose key comes from an entropy pool and is replaced after
every request. Boot fills the pool before the first process starts, from
RDRAND when the CPU has it and from the cycle counter read around work of
varying length in every case, as Linux does on a CPU without a hardware
generator. Housekeeping and every `getrandom` stir more cycle counts in.

`getrandom` fills up to 256 bytes per call, and a longer request returns
256. `AT_RANDOM` points at 16 bytes drawn at launch.

`GRND_NONBLOCK`, `GRND_RANDOM`, and `GRND_INSECURE` are accepted and change
nothing. An unknown flag, or `GRND_RANDOM` with `GRND_INSECURE`, is `EINVAL`.
A buffer that runs off a mapping gets the bytes that fit; one that starts
outside any is `EFAULT`. The kernel keeps no copy of bytes it handed out.

## ELF status

The pure parser accepts ELF64 little-endian x86_64 images of two types:
`ET_EXEC`, at the addresses the file names, and `ET_DYN` with no interpreter,
a static position-independent executable (ADR 0149). It bounds program
headers at 64 and `PT_LOAD` segments at 16, produces page-rounded load
metadata, and validates source ranges, user ranges, configured reserved pages,
alignment/congruence, overlap, protections, and the executable entry.

`PT_PHDR`, `PT_TLS`, `PT_GNU_STACK`, and `PT_GNU_RELRO` are recorded and checked
against their containing loads. `PT_NOTE`, `PT_GNU_EH_FRAME`, and
`PT_GNU_PROPERTY` must name a range inside the file and are otherwise ignored.
`PT_INTERP`, executable stack, W+X, every other program-header kind, and
malformed arithmetic are rejected. Parsing itself does not map or execute
images.

A static PIE (`ET_DYN` without `PT_INTERP`) loads at a random base
(ADR 0219). The base is a multiple of the image's largest alignment: the
page size, every `PT_LOAD` `p_align`, and the alignments of `PT_PHDR`,
`PT_TLS`, `PT_GNU_RELRO` and `PT_DYNAMIC`. It lies at or above `0x40000000`,
and the relocated image end plus the 64 MiB brk reserve stays at or below
`0x80000000`. The kernel parses the image once at `0x40000000` to learn its
span and alignment, `linuxelf.PlacePIE` lists the legal bases as an
arithmetic sequence, one 64-bit draw from the kernel generator (ADR 0185)
picks one, and the parser runs again at that base. The parser adds the base
to the entry and to every address a header names, then applies the checks
above to the moved addresses. Every PID 1 launch and successful `execve`
picks a fresh base; `fork` and threads keep the current one. When the
generator refuses output, the launch fails; there is no fallback to a fixed
base. No auxv entry names the base. `PT_DYNAMIC` is accepted in such an
image, once and inside a load segment, and refused in an `ET_EXEC` image.
The kernel applies no relocation: the program's own startup code does, from
`AT_PHDR`. An `ET_EXEC` image loads at its linked addresses, and the stack,
anonymous maps and every other region keep a fixed layout.

## Mapping status

Validated loads become pinned image regions backed by the existing stable
executable source. Each region retains the page-aligned virtual range, aligned
file offset, file-backed byte count, final protection, and source identity.
The shared page-fault path reads file bytes on first touch and supplies zeroes
after `p_filesz`; its existing quota accounting and W^X checks remain in force.

The mapping boundary rechecks source length, range arithmetic, overlap, entry
placement, and protections. Linux `ET_EXEC` may start at `0x400000` and a
static PIE starts at its chosen base in `[0x40000000, 0x80000000)`; load pages
must remain below 2 GiB, away from fixed GoOS user windows. The Linux stack is
reserved as 8 MiB RW/NX demand-zero memory below `vm.UserStackTop`, with a
64 KiB guard. PID 1 launch uses this mapping directly.

## Initial stack

The bounded builder emits the Linux x86_64 entry layout:

```text
argc
argv pointers, NULL
envp pointers, NULL
auxv type/value pairs, AT_NULL
NUL-terminated strings
```

Initial RSP is 16-byte aligned. The complete occupied image is limited to
64 KiB, with at most 256 arguments and 256 environment entries. It contains
`AT_PHDR`, `AT_PHENT`, `AT_PHNUM`, `AT_PAGESZ`, `AT_ENTRY`, `AT_EXECFN`,
`AT_UID`, `AT_EUID`, `AT_GID`, `AT_EGID`, `AT_SECURE`, `AT_CLKTCK`,
`AT_PLATFORM="x86_64"`, and `AT_NULL`. UID/GID are 1000 and `AT_CLKTCK` is
100. `AT_PHDR` and `AT_ENTRY` are the loaded addresses, base included.
`AT_RANDOM` points at 16 bytes from the kernel's generator.

The installer maps only pages occupied by this image as user RW/NX owned
pages. Normal launch accounting will charge them before the task becomes
runnable. The remaining 8 MiB reservation stays absent and demand-zero. The
builder and installer are used for every accepted Linux launch.

The compatibility record also owns a 64 MiB `brk` interval beginning at the
first page after the highest load segment. Anonymous `mmap` uses deterministic
first-fit addresses in the ordinary kernel-selected mapping window. Both paths
reuse the native region table, demand-zero faults, physical-page quota, unmap,
discard, and protection machinery. Anonymous executable mappings, W+X,
file-backed mappings, fixed mappings, and unsupported flags fail explicitly.

FS base is saved per generation-safe scheduler slot and restored with the FPU
and address-space context on every switch. `ARCH_SET_FS` accepts only lower-half
user addresses; `ARCH_GET_FS` copies the saved value through checked user
memory. Task installation and slot reclamation clear the saved base. GS remains
owned by the syscall entry mechanism.

## Launch status

PID 1 classifies `GOOSNAT\0` and ELF magic and carries that candidate in
lifecycle protocol version 10. The kernel re-reads the stable executable source
and refuses a mismatch before selecting the native or Linux loader. A validated
Linux ELF creates a `LinuxX8664` Process through the common accounting,
executable-lifetime, task, wait, and teardown path.

The only accepted grants are `in` with Read/Wait, `stdout` and `stderr` with
Write/Wait, and one fresh `vfs` channel with Read/Write/Wait. The profile must
be `large`; extra grants, device authority, launch authority, and weaker
profiles are refused. Handle IDs and cwd stay in a bounded kernel-side
compatibility record. Linux user memory receives only the System V stack.

## Descriptors

`dup`, `dup2`, `dup3`, and the two `fcntl` duplication commands add a
descriptor for an existing description (ADR 0146). Duplicates share the file
position and status flags and keep separate close-on-exec flags. `dup2` onto
an open descriptor closes it first. A process starts with `RLIMIT_NOFILE` at
1024 soft and 4096 hard and may lower both or raise the soft limit to the hard
one. A new descriptor at the soft limit is `EMFILE`, a `dup2` target at it is
`EBADF`, and an `F_DUPFD` minimum at it is `EINVAL`. The table keeps 64
descriptors inline and grows by pages of 1024 charged to the process's page
quota; a page it cannot get is `ENOMEM` (ADR 0212).

`fcntl(F_GETFL)` reports the access mode, `O_APPEND`, `O_NONBLOCK`, and
`O_LARGEFILE` for a file, adds `O_DIRECTORY` for a directory, and reports the
direction alone for a stream. `F_SETFL` changes `O_APPEND` on a file and
`O_NONBLOCK` on a file, a directory, or a device; a stream refuses
`O_NONBLOCK`, and every description refuses `O_ASYNC`, `O_DIRECT`, and
`O_NOATIME` with `EINVAL`. `open` accepts `O_NONBLOCK` and changes nothing:
Linux ignores it for files and directories, and the devices never block.

`ioctl` returns `EBADF` on a closed descriptor and `ENOTTY` on anything but
a terminal. The standard streams of a pipeline stage, a background job, or a
redirected job are FIFOs to `fstat` and no terminal to `ioctl`; musl's
`isatty` is false there and its stdio buffers output until the buffer fills
or the program exits.

## Terminals

A Linux program that is the only stage of a foreground job gets a terminal
(ADR 0206). Descriptors 0, 1, and 2 share one read-write description of it;
`fstat` reports a character device, major 136, mode `0620`. The program
leads a session and a process group, and the terminal is its controlling
terminal with that group in the foreground. `/dev/tty` opens another
description of it.

| Aspect | Behavior |
| --- | --- |
| initial termios | `ICRNL\|IUTF8`, `OPOST\|ONLCR`, `B38400\|CS8\|CREAD`, `ISIG\|ICANON\|ECHO\|ECHOE\|ECHOK\|ECHOCTL\|ECHOKE\|IEXTEN`; `VINTR` ^C, `VQUIT` ^\\, `VERASE` DEL, `VKILL` ^U, `VEOF` ^D, `VSUSP` ^Z, `VMIN` 1, `VTIME` 0 |
| canonical input | erase, word erase, kill, end of file, `VEOL`, `VEOL2`; one line per read; a 4095-byte line and 4 KiB waiting |
| non-canonical input | a read completes with `VMIN` bytes, or at once with `VMIN` 0; `VTIME` is kept and not acted on |
| signals | `VINTR`, `VQUIT`, and `VSUSP` under `ISIG` send `SIGINT`, `SIGQUIT`, and `SIGTSTP` to the foreground group and flush input unless `NOFLSH` |
| output | `OPOST\|ONLCR` turns LF into CR LF; nothing else is rewritten |
| geometry | `TIOCGWINSZ` returns the native session's size with zero pixel fields; a change sends `SIGWINCH` to the foreground group |
| background read | `SIGTTIN` to the reader's group, then the read restarts; `EIO` when the reader ignores or blocks it or its group is orphaned |
| hangup | the native session's input closing gives end of file and `SIGHUP` to the foreground group |
| `TCSETSW`, `TCSETSF` | apply at once; GoOS keeps no output queue to drain |
| `O_NONBLOCK` | a read with no input is `EAGAIN` |
| `fsync` | `EINVAL` |

## Memory and pointers

`mmap` and `brk` refuse, with `ENOMEM` and an unchanged break, a request
larger than the page quota has left (ADR 0147). The quota of a Linux process
is 16384 pages, 64 MiB. Anonymous memory is never executable: `PROT_EXEC` is
`EINVAL` at `mmap` and at `mprotect`.

Every pointer argument is copied through the checked user-memory helpers. A
null, noncanonical, kernel-half, or unmapped pointer is `EFAULT`. A read or
write whose buffer runs off the end of a mapping moves the bytes before the
end and reports them; one whose buffer starts outside any mapping is
`EFAULT`. So is one whose length carries the range past the user half,
before any byte moves: Linux checks the range a call names first. A zero
length succeeds without touching the pointer. A call whose
argument lies in a page of the program's own image that is still loading from
its file waits for the page and runs again.

## Differences from Linux

Results a correct Linux program can observe to differ:

| Area | GoOS 0.2.9 | Linux |
| --- | --- | --- |
| terminal | a foreground job's only stage has one; no PTY pairs, flow control, `VTIME`, or `TOSTOP` | PTYs and the full termios set |
| signals | delivered at system call returns; `kill` reaches any process and group of its family; file I/O is never interrupted; a launch root never stops | sent by UID, delivered at any return to user mode |
| devices | `/dev/null`, `/dev/zero`, and `/dev/tty` only; `/dev` is no directory | a populated `/dev` |
| random bytes | 256 bytes per call; seeded from jitter alone on a CPU without RDRAND | 32 MiB per call |
| positioned I/O | three VFS exchanges per call | one atomic operation |
| load address | a static PIE loads at a random aligned base in a 1 GiB window; the stack and anonymous maps are fixed | stack, mappings and PIE base randomized |
| users | account launches carry trusted credentials; identity-free launches report 1000:1000; stored ext4 ownership and mode are descriptive and grant no authority | enforced ownership and permissions |
| directory listing | no `.` and `..`; a directory removed while open lists as empty | both entries; `ENOENT` |
| link count | 1 for files and directories | directories count their subdirectories |
| times | ext4 stores nanosecond access, modification, and generated change time; FAT32 and RAMFS keep supported modification time only; birth time is immutable | three times |
| open files | removing or replacing a file some session holds open is `EBUSY` | allowed; the file lives until closed |
| rename | a directory moves only onto a free name | an empty directory may be replaced |
| append | three exchanges; two writers can interleave | atomic |
| path text | `missing/../file` opens `file` | `ENOENT` |
| vectors | at most 16 elements | 1024 |
| transfers | at most 64 KiB per call, then a short count | 2 GiB |
| memory | no executable anonymous memory, no fixed or file-backed mappings | all three |
| limits | descriptors up to a 4096 hard limit, 64 MiB of pages, fixed | adjustable |
| open flags | `O_DSYNC`, `O_DIRECT`, `O_PATH`, `O_TMPFILE`, and the others outside the accepted set are `EOPNOTSUPP` | accepted |
| name length | 1024 bytes per component | 255 |

## Release limits

GoOS 0.2.9 runs x86_64, statically linked ELF programs, position-independent
or not, musl or glibc (ADR 0176), with threads (ADR 0177) that have their own
signal masks and share the process's pending signals. It has no `PT_INTERP` or dynamic
linker; no copy-on-write and no shared-memory
`vfork`; no `epoll` or alternate signal stack; no nonblocking pipes;
IPv4 TCP and UDP sockets through `linuxsockd` but no IPv6, `AF_UNIX`, raw
or netlink sockets; no `/proc` or `/sys`, and of `/dev` three names; no
file-backed `mmap`; no address-space randomization beyond the static PIE
base; no ownership or
permission enforcement; no root. A Linux program alone in the foreground has
a terminal with termios, sessions, process groups, and job control
(ADR 0206): BusyBox `sh` runs interactively with job control, and GNU nano
9.2 edits and saves files.

## Bounds

| Resource | Bound |
| --- | ---: |
| ELF program headers | 64 |
| `PT_LOAD` segments | 16 |
| descriptors per process | 1024 soft, 4096 hard |
| open-file descriptions, all processes | 4096 |
| directory descriptions, all processes | 32 |
| path | 4096 bytes |
| path component | 1024 bytes |
| initial stack image | 64 KiB, 256 arguments, 256 environment entries |
| one `execve` string | 32 KiB |
| copied `execve` strings | 64 KiB including terminators |
| concurrent `execve` preparation | 4 system-wide |
| Linux processes per family | 64, zombies included |
| Linux processes, all families | 224, so 32 of 256 process slots stay native |
| `poll` and `ppoll` entries | the soft `RLIMIT_NOFILE` |
| `select` and `pselect6` descriptors | the table's capacity, at most 4096 |
| sockets per family, TCP and UDP together | 512, and 1024 across families |
| socket requests in flight per family | 8 |
| pending signals | one per standard signal, 31 |
| VFS requests queued per family | 15 |
| `execve` arguments and environment entries | 256 each |
| stack reservation | 8 MiB, 64 KiB guard |
| static PIE load window | `[0x40000000, 0x80000000)`, image and 64 MiB brk inside |
| `brk` heap | 64 MiB |
| page quota | 16384 pages |
| continuations | 1 per task |
| VFS exchanges per `getdents64` | 128 |
| vector elements | 16 |
| bytes per read or write | 64 KiB |
| bytes per `getrandom` | 256 |
| signal dispositions per process | 64 |
| wait for a VFS reply | 8 seconds |
| compatibility PIDs | 2 to 32767 |
| refused-call record | 8 recent numbers and a 512-bit set |

## Diagnostics

The kernel counts Linux call entries, refused calls, calls that ended in
`EFAULT` with the number of the latest, and VFS bridge requests, failures,
and dropped late replies. It keeps the eight most recently refused call
numbers and the set of every number ever refused. A diagnostic build prints them as the `DIAG linux` line
of the `diag` dump. A normal build logs no Linux call.

## Validation

**Kernel self-test.** A synthetic `LinuxX8664` task runs two entry and return
cycles and checks `-ENOSYS`, IF restoration, DF clearing, and native-gate
refusal; an invalid return RSP must retire the task; a native task must be
refused at the Linux gate. Markers: `LINUX_SYSCALL_OK`,
`LINUX_ABI_ISOLATION_OK`, `LINUX_RETURN_FRAME_GUARD_OK`.

**PID 1 probes.** `/system/linux/raw-probe` is an ELF assembled byte by byte.
PID 1 proves that a false format hint, a smaller profile, and an extra grant
are refused, then runs two instances at once. Each moves `brk`, maps,
reprotects, discards, and unmaps memory, and installs its own FS base; both
block, resume, and check FS-relative memory. Markers: `LINUX_PID1_LAUNCH_OK`,
`LINUX_RAW_SYSCALL_OK`, `LINUX_MEMORY_TLS_OK`.

PID 1 then runs `/system/linux/abi-probe one two` in `/system/linux`. The
probe checks every result itself and prints one line per group: arguments
and environment, TLS and heaps, the VFS session, path resolution, file I/O,
file status, `statx`, positioned I/O, stdio, directory listing, vectors,
descriptors, naming, the devices, identity, clocks, limits, and sleep, the
signal state, and random bytes. PID 1 requires the whole output and exit
status zero, and prints the output it got between `LINUX_PROBE_OUTPUT_BEGIN`
and `LINUX_PROBE_OUTPUT_END` when it differs. Markers: `LINUX_MUSL_OK`, `LINUX_VFS_SESSION_OK`,
`LINUX_PATH_OK`, `LINUX_FILE_IO_OK`, `LINUX_STAT_OK`, `LINUX_DIRENT_OK`,
`LINUX_SYSTEM_OK`.

**Reference.** The same `abi-probe` binary prints the same lines on a Linux
kernel. `make test-linux-reference` runs it in an amd64 container, under
user-mode emulation on an arm64 host. `make test-linux-kernel-reference
KERNEL=path BUSYBOX=path`, also `make test-linux-process-reference`, boots a
real Linux kernel in QEMU and runs the default, hostile, and process modes
strict: every check must give the exact Linux
result, which GoOS is always held to (ADR 0152). Both modes pass on Linux
6.12. `userspace/linux/README.md` holds the recorded call trace and the
results that differ.

**Linux boot.** `make test-linux-boot` runs from the shell of one validation
boot:

| Step | Requires |
| --- | --- |
| `hello` | `hello from Linux ABI`, status 0 |
| `hello-pie` | `hello from a static PIE`, printed only when `AT_PHDR` and `AT_ENTRY` match the address the program runs at |
| `musl-hello alpha beta` | `argc=3`, `hello from musl` |
| `fsprobe` on `/tmp` and on `/persist` | `write ok`, `read ok`, `stat ok`; native `cat` reads the file |
| `dirprobe` on `/tmp` and on `/persist` | every name, directories marked, the count |
| `musl-hello` and `abi-probe hostile` copied to `/persist` and run from there | the same results from an image paged in from FAT32 |
| Linux program on each side of a native pipeline | the bytes arrive |
| two `abi-probe pair` instances in one pipeline | both keep their own descriptors, working directory, TLS, heap, and files; different PIDs |
| `abi-probe hostile` | `EFAULT` for bad pointers in every call, short transfers at a mapping's end, 100000-byte transfers, stale descriptors |
| `abi-probe exhaust` | `RLIMIT_NOFILE` 1024/4096, `EPERM` past the hard limit, `EMFILE` at a soft limit lowered to 64, `dup2` to 1000 once raised, `ENOMEM` at the page quota, and recovery from both |
| `abi-probe isolation` | the native call gate refuses all 128 call numbers; native handle values are `EBADF` |
| `abi-probe random` | `random: available`: `getrandom` and `AT_RANDOM` both work |
| `abi-probe stack-overflow` | recursion reaches the guard below the stack; the kernel logs `user fault: guard page`, the process ends, the shell continues |
| `abi-probe port-io` | the process ends with a fault status and the shell continues |
| Ctrl-C on a blocked read, a sleep, and a VFS wait | the process ends, the shell reads the next line, later runs pass |
| `abi-probe exec` and `abi-probe run musl-hello alpha beta` | the image is replaced in place: same PID, cwd, kept descriptor and position, `CLOEXEC` closed, signal state and x87 and SSE state reset; `argc=3` |
| `abi-probe fork`, `vfork`, `orphan` | private memory, shared file position, a suspended `vfork` parent, `clone(SIGCHLD)`, reparenting to PID 1 |
| `abi-probe wait`, `pipe`, `signal`, `kill` | `wait4` by PID and any with `WNOHANG` and `ECHILD`; pipe direction, EOF, `EPIPE`, lifetime, `PIPE_BUF`; `SIGPIPE` and `SIGCHLD` handlers, masks, `rt_sigreturn`, forged frames; `kill` on the tree, `SA_NOCLDWAIT` |
| `abi-probe eintr`, `poll`, `ppoll` | `EINTR` and `SA_RESTART` on blocked calls; `poll` readiness, `POLLHUP`, `POLLERR`, `POLLNVAL`, timeouts; `ppoll` and `rt_sigsuspend` with a temporary mask |
| `abi-probe select` | `select` and `pselect6` over pipes and a file: ready sets, zero and short timeouts, the time left written back, `nfds` cut to the table, `EBADF`, `EINVAL`, `EFAULT`, a temporary mask, and a wake-up and a signal while asleep |
| `abi-probe hardening` | failed `execve` keeps the image; fork copies touched, untouched, read-only, and brk pages; shared descriptions; a killed writer; pipe exhaustion; bad handler and restorer addresses; `SIGKILL` in a handler; the native gate refused in a child |
| `abi-probe fpstate` | XMM0, XMM1, XMM7, XMM15, MXCSR, and the x87 control word survive `getpid`, a sleeping `nanosleep`, `fork` into the child, a handler that clobbers them and a nested signal; an edited image comes back; a null `fpstate` gives the initial state; an unreadable, kernel-half, or truncated `fpstate` ends the process with `SIGSEGV`; reserved MXCSR bits are cleared |
| `abi-probe limits` | a fork bomb stops at 15 children with `EAGAIN`; zombies count; reaping frees the budget |
| Ctrl-C on `abi-probe family` | the root and its forked child are gone from `ps` |
| `abi-probe path` | `PATH=/system/linux` |
| `abi-probe fork-fault` | a validation kernel fails a fork after four copied pages: `ENOMEM`, `LINUX_FORK_ROLLBACK_OK`, no child, the pipe write end released, and the next fork succeeds (ADR 0173) |
| `abi-probe exec-vfs-loss`, last | the validation VFS dies while `execve` prepares the image: `EIO`, the same PID, memory, descriptors, and cwd; after PID 1 restarts the VFS a new Linux program runs |

**General boot test.** `make test-boot` also restarts the VFS under a Linux
process, which must then get `EIO` and no new session, and makes the VFS
answer one request late, which must end in `ETIMEDOUT` with the session still
usable. Its guest CPU has no RDRAND, so its `abi-probe random` checks that
`getrandom` and `AT_RANDOM` work from the jitter-seeded generator.

**Static PIE placement.** `make test-linux-aslr` runs
`tests/boot/linux-aslr.sh` on the default `qemu64` CPU, which has no RDRAND.
It launches `pie-probe` 32 times from the shell and requires every base
inside the window and aligned, at least two distinct bases, a fork child at
its parent's base, an `exec` chain that sees more than one base, a brk
allocation, `AT_RANDOM`, and a successful `getrandom`. It needs no external
binaries.

**BusyBox.** `make test-linux-busybox BUSYBOX=path`, also named
`make test-linux-shell`, requires `echo`, `pwd`, `cat`, `ls`, `mkdir`, and
`rm` of a static BusyBox the caller supplies (ADR 0148). It also requires
`sh` to run a program by path and through `PATH`, report `$?` and its own
status, connect two- and three-stage pipelines, redirect into a file a child
reads, run a script by name, and collect `sleep 1 &` with `wait` (ADR 0172). With BusyBox 1.35.0 built against musl these also run: `uname`,
`date`, `sleep`, `cp`, `mv`, `head`, `tail`, `wc`, `stat`, `ls -l`, `rmdir`,
`true`, `basename`, `env`, `id`, `md5sum`, `dd if=/dev/zero`, `sh -c true`,
and `sh -c "echo x > /dev/null"`. The test also requires `touch -d` and
`chmod` on an existing file to show in `stat` (ADR 0186). `df` fails on the
missing `/proc/mounts`. Alpine 3.22's static BusyBox 1.37,
which carries `PT_NOTE` and `PT_GNU_PROPERTY` headers, runs the same set.

**Host tests.** `make test-linux-elf` parses hostile and real images and
checks every fixture against its checksum and the kernel ELF parser.
`make test-linux-abi` covers the pure translation code: reply
classification, session state, open planning, seek arithmetic, path
resolution, the `struct stat`, `struct statx`, and `linux_dirent64` layouts,
vectors, status flags, clocks, sleep rounding, limits, PIDs, the descriptor
table, the device names, the signal state, and the random flags. Fuzz targets
cover the ELF parser for both image types, the initial stack, path
resolution, and both record encoders.

## Timing baseline

`make test-linux-bench` writes `build/reports/linux-abi-<variant>.md`.
`QEMU_ACCEL` names the accelerator, `tcg` by default; an x86_64 host can pass
`kvm` and time the guest on its own CPU. The development host is an arm64
machine, which can only translate an x86_64 guest. There, under QEMU TCG at
100 Hz and `-opt=2`, the lowest averages of three runs were:

| Linux call | ns per call |
| --- | ---: |
| `getpid` | 25661 |
| `clock_gettime` | 32715 |
| `write` of 64 bytes to a pipe | 173662 |
| `read` of 4 KiB from a file | 749878 |

In the same boot a native VFS round trip took 212903 ns and a native
64-byte stream call 62757 ns. Under TCG every entry pays two address-space
switches in translated code, which is most of the `getpid` time. The numbers
are a baseline for comparing changes on one host.
