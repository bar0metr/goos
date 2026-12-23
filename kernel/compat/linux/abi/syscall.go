package abi

// Syscall is a Linux x86_64 syscall number. It is intentionally distinct from
// the native kcall.Operation namespace.
type Syscall uint64

// Numbers are from Linux arch/x86/entry/syscalls/syscall_64.tbl. This bounded
// planning namespace includes measured release candidates and later fallbacks;
// membership is not a claim of implementation or a release commitment.
const (
	SysRead          Syscall = 0
	SysWrite         Syscall = 1
	SysOpen          Syscall = 2
	SysClose         Syscall = 3
	SysStat          Syscall = 4
	SysFstat         Syscall = 5
	SysLstat         Syscall = 6
	SysPoll          Syscall = 7
	SysLseek         Syscall = 8
	SysMmap          Syscall = 9
	SysMprotect      Syscall = 10
	SysMunmap        Syscall = 11
	SysBrk           Syscall = 12
	SysRtSigaction   Syscall = 13
	SysRtSigprocmask Syscall = 14
	SysRtSigreturn   Syscall = 15
	SysRtSigpending  Syscall = 127
	SysEventfd       Syscall = 284
	SysEventfd2      Syscall = 290
	SysIoctl         Syscall = 16
	SysPread64       Syscall = 17
	SysPwrite64      Syscall = 18
	SysAccess        Syscall = 21
	SysReadv         Syscall = 19
	SysWritev        Syscall = 20
	SysPipe          Syscall = 22
	SysSelect        Syscall = 23
	SysSchedYield    Syscall = 24
	SysMadvise       Syscall = 28
	SysDup           Syscall = 32
	SysDup2          Syscall = 33
	SysPause         Syscall = 34
	SysNanosleep     Syscall = 35
	SysGetpid        Syscall = 39
	SysClone         Syscall = 56
	SysFork          Syscall = 57
	SysVfork         Syscall = 58
	SysExecve        Syscall = 59
	SysExit          Syscall = 60
	SysWait4         Syscall = 61
	SysKill          Syscall = 62
	SysUname         Syscall = 63
	SysFcntl         Syscall = 72
	SysFsync         Syscall = 74
	SysFdatasync     Syscall = 75
	SysGetcwd        Syscall = 79
	SysChdir         Syscall = 80
	SysRename        Syscall = 82
	SysMkdir         Syscall = 83
	SysRmdir         Syscall = 84
	SysLink          Syscall = 86
	SysUnlink        Syscall = 87
	SysSymlink       Syscall = 88
	SysReadlink      Syscall = 89
	SysUmask         Syscall = 95
	SysGettimeofday  Syscall = 96
	SysSysinfo       Syscall = 99
	SysGetuid        Syscall = 102
	SysGetgid        Syscall = 104
	SysSetuid        Syscall = 105
	SysSetgid        Syscall = 106
	SysGeteuid       Syscall = 107
	SysGetegid       Syscall = 108
	SysSetpgid       Syscall = 109
	SysGetppid       Syscall = 110
	SysGetpgrp       Syscall = 111
	SysSetsid        Syscall = 112
	SysGetpgid       Syscall = 121
	SysGetsid        Syscall = 124
	SysChmod         Syscall = 90
	SysFchmod        Syscall = 91
	SysChown         Syscall = 92
	SysFchown        Syscall = 93
	SysLchown        Syscall = 94
	SysGetgroups     Syscall = 115
	SysArchPrctl     Syscall = 158
	SysRtSigsuspend  Syscall = 130
	SysGettid        Syscall = 186
	// The extended attribute calls: path and l* (no-follow) forms, then the
	// descriptor forms.
	SysSetxattr     Syscall = 188
	SysLsetxattr    Syscall = 189
	SysFsetxattr    Syscall = 190
	SysGetxattr     Syscall = 191
	SysLgetxattr    Syscall = 192
	SysFgetxattr    Syscall = 193
	SysListxattr    Syscall = 194
	SysLlistxattr   Syscall = 195
	SysFlistxattr   Syscall = 196
	SysRemovexattr  Syscall = 197
	SysLremovexattr Syscall = 198
	SysFremovexattr Syscall = 199
	// SysSchedSetaffinity and SysSchedGetaffinity set and report the
	// processors a thread may run on.
	SysSchedSetaffinity Syscall = 203
	SysSchedGetaffinity Syscall = 204
	SysTkill            Syscall = 200
	SysTime             Syscall = 201
	SysFutex            Syscall = 202
	SysGetdents64       Syscall = 217
	SysSetTidAddress    Syscall = 218
	SysClockGettime     Syscall = 228
	SysExitGroup        Syscall = 231
	SysTgkill           Syscall = 234
	SysOpenat           Syscall = 257
	SysMkdirat          Syscall = 258
	SysNewfstatat       Syscall = 262
	SysFchownat         Syscall = 260
	SysUnlinkat         Syscall = 263
	SysRenameat         Syscall = 264
	SysLinkat           Syscall = 265
	SysSymlinkat        Syscall = 266
	SysReadlinkat       Syscall = 267
	SysFchmodat         Syscall = 268
	SysFaccessat        Syscall = 269
	SysUtimensat        Syscall = 280
	SysPselect6         Syscall = 270
	SysPpoll            Syscall = 271
	SysSetRobustList    Syscall = 273
	SysDup3             Syscall = 292
	SysPipe2            Syscall = 293
	SysPrlimit64        Syscall = 302
	SysGetcpu           Syscall = 309
	SysRenameat2        Syscall = 316
	SysGetrandom        Syscall = 318
	SysStatx            Syscall = 332
)

const (
	ProtNone  = uint64(0)
	ProtRead  = uint64(1)
	ProtWrite = uint64(2)
	ProtExec  = uint64(4)

	MapPrivate   = uint64(0x02)
	MapAnonymous = uint64(0x20)
	// MapNoreserve and MapStack are hints a private anonymous mapping may
	// carry. GoOS reserves nothing ahead and treats every mapping alike, so
	// both change nothing.
	MapNoreserve = uint64(0x4000)
	MapStack     = uint64(0x20000)

	MadvDontNeed = uint64(4)

	ArchSetGS = uint64(0x1001)
	ArchSetFS = uint64(0x1002)
	ArchGetFS = uint64(0x1003)
	ArchGetGS = uint64(0x1004)

	// AtFDCWD is the dirfd that names the working directory.
	AtFDCWD = int32(-100)

	OpenReadOnly  = uint32(0)
	OpenWriteOnly = uint32(1)
	OpenReadWrite = uint32(2)
	OpenAccess    = uint32(3)
	OpenCreate    = uint32(0o100)
	OpenExclusive = uint32(0o200)
	OpenNoCTTY    = uint32(0o400)
	OpenTruncate  = uint32(0o1000)
	OpenAppend    = uint32(0o2000)
	OpenLargeFile = uint32(0o100000)
	OpenDirectory = uint32(0o200000)
	OpenNoFollow  = uint32(0o400000)
	OpenCloseExec = uint32(0o2000000)

	// AtRemoveDir makes unlinkat remove a directory.
	AtRemoveDir = uint64(0x200)

	// XattrCreate and XattrReplace constrain a set: the attribute must be
	// absent or present. Both together follows ext4's existing/missing
	// refusal; any other bit is invalid.
	XattrCreate  = uint64(1)
	XattrReplace = uint64(2)

	// Flags of newfstatat.
	AtSymlinkNoFollow = uint64(0x100)
	// AtSymlinkFollow makes linkat follow a link its source names.
	AtSymlinkFollow = uint64(0x400)
	AtNoAutomount   = uint64(0x800)
	AtEmptyPath     = uint64(0x1000)
	// OwnerUnchanged is the chown-family sentinel for an omitted uid or gid.
	// It belongs to the syscall ABI only: stored ownership accepts every uint32.
	OwnerUnchanged = ^uint32(0)
	// UtimeNow and UtimeOmit are the tv_nsec values utimensat reads as "the
	// current time" and "leave this time alone".
	UtimeNow  = uint64(1<<30 - 1)
	UtimeOmit = uint64(1<<30 - 2)

	// Commands of fcntl and the one descriptor flag.
	FcntlDupFD        = uint64(0)
	FcntlGetFD        = uint64(1)
	FcntlSetFD        = uint64(2)
	FcntlGetFL        = uint64(3)
	FcntlSetFL        = uint64(4)
	FcntlDupFDCloExec = uint64(1030)
	DescriptorCloExec = uint64(1)

	// Status flags F_SETFL can change on Linux besides O_APPEND. GoOS has
	// no behavior behind any of them.
	OpenNonBlock = uint32(0o4000)
	OpenAsync    = uint32(0o20000)
	OpenDirect   = uint32(0o40000)
	OpenNoATime  = uint32(0o1000000)

	// d_type values of a directory entry.
	DirentUnknown   = uint8(0)
	DirentDirectory = uint8(4)
	DirentRegular   = uint8(8)
	DirentSymlink   = uint8(10)

	// Clock identifiers of clock_gettime.
	ClockRealtime        = uint64(0)
	ClockMonotonic       = uint64(1)
	ClockMonotonicRaw    = uint64(4)
	ClockRealtimeCoarse  = uint64(5)
	ClockMonotonicCoarse = uint64(6)
	ClockBoottime        = uint64(7)

	// Resources of prlimit64 and the value that means no limit.
	ResourceCPU       = uint64(0)
	ResourceFileSize  = uint64(1)
	ResourceData      = uint64(2)
	ResourceStack     = uint64(3)
	ResourceCore      = uint64(4)
	ResourceOpenFiles = uint64(7)
	ResourceCount     = uint64(16)
	ResourceInfinity  = ^uint64(0)

	// Flags and field masks of statx.
	AtStatxSyncType   = uint64(0x6000)
	StatxBasicStats   = uint32(0x7ff)
	StatxBirthTime    = uint32(0x800)
	StatxReservedMask = uint64(0x80000000)

	// Flags of getrandom. None changes what GoOS returns.
	RandomNonBlock = uint64(1)
	RandomRandom   = uint64(2)
	RandomInsecure = uint64(4)

	// Operations of rt_sigprocmask, and the signals no mask or handler
	// may claim.
	SignalBlock     = uint64(0)
	SignalUnblock   = uint64(1)
	SignalSetMask   = uint64(2)
	SignalHangup    = uint64(1)
	SignalInterrupt = uint64(2)
	SignalQuit      = uint64(3)
	SignalAbort     = uint64(6)
	SignalKill      = uint64(9)
	SignalUser1     = uint64(10)
	SignalSegv      = uint64(11)
	SignalUser2     = uint64(12)
	SignalPipe      = uint64(13)
	SignalAlarm     = uint64(14)
	SignalTerm      = uint64(15)
	SignalChild     = uint64(17)
	SignalContinue  = uint64(18)
	SignalStop      = uint64(19)
	SignalTermStop  = uint64(20)
	SignalTTYIn     = uint64(21)
	SignalTTYOut    = uint64(22)
	SignalWinch     = uint64(28)
	SignalCount     = uint64(64)

	// sigaction flags and the special handler values.
	SignalActionNoChildStop = uint64(1)
	SignalActionNoChildWait = uint64(2)
	SignalActionInfo        = uint64(4)
	SignalActionOnStack     = uint64(0x08000000)
	SignalActionRestart     = uint64(0x10000000)
	SignalActionRestorer    = uint64(0x04000000)
	SignalActionNoDefer     = uint64(0x40000000)
	SignalActionResetHand   = uint64(0x80000000)
	SignalHandlerDefault    = uint64(0)
	SignalHandlerIgnore     = uint64(1)

	// si_code values: sent by kill, sent by tkill or tgkill, and the two
	// ways a child ends.
	SignalCodeUser       = int32(0)
	SignalCodeThreadKill = int32(-6)
	SignalCodeChildExit  = int32(1)
	SignalCodeChildKill  = int32(2)
	// SignalCodeKernel is SI_KERNEL, the code of a signal the terminal
	// generates; SignalCodeChildStopped and SignalCodeChildContinued are
	// CLD_STOPPED and CLD_CONTINUED.
	SignalCodeKernel         = int32(0x80)
	SignalCodeChildStopped   = int32(5)
	SignalCodeChildContinued = int32(6)

	// clone flags a process-creating call may carry. The low byte of the
	// flags is the signal the parent receives when the child ends.
	CloneVM            = uint64(0x100)
	CloneFS            = uint64(0x200)
	CloneFiles         = uint64(0x400)
	CloneSighand       = uint64(0x800)
	CloneVfork         = uint64(0x4000)
	CloneThread        = uint64(0x10000)
	CloneSysvsem       = uint64(0x40000)
	CloneSettls        = uint64(0x80000)
	CloneParentSettid  = uint64(0x100000)
	CloneChildCleartid = uint64(0x200000)
	CloneDetached      = uint64(0x400000)
	CloneChildSettid   = uint64(0x1000000)
	CloneSignalMask    = uint64(0xff)

	// wait4 options. WaitAll and WaitNoThread change nothing for a
	// single-task process that creates children only with SIGCHLD.
	WaitNoHang = uint64(1)
	// WaitUntraced and WaitContinued also report a child that stopped or
	// continued.
	WaitUntraced  = uint64(2)
	WaitContinued = uint64(8)
	WaitNoThread  = uint64(0x20000000)
	WaitAll       = uint64(0x40000000)
	// RusageSize is the size of struct rusage on x86_64.
	RusageSize = 144

	// File type and permission bits of st_mode.
	ModeFIFO      = uint32(0o010000)
	ModeCharacter = uint32(0o020000)
	ModeDirectory = uint32(0o040000)
	ModeRegular   = uint32(0o100000)
	ModeSymlink   = uint32(0o120000)

	SeekSet = uint64(0)
	SeekCur = uint64(1)
	SeekEnd = uint64(2)

	// PathMax is Linux PATH_MAX: the longest path in bytes, terminator
	// included.
	PathMax = 4096

	// IOVecSize is the wire size of one struct iovec.
	IOVecSize = 16
)

// Known reports whether number belongs to the bounded planning namespace.
// Known does not mean implemented or release-scoped: an absent handler still
// returns ENOSYS.
func (number Syscall) Known() bool {
	switch number {
	case SysRead, SysWrite, SysOpen, SysClose, SysStat, SysFstat, SysLstat, SysPoll, SysLseek, SysMmap,
		SysMprotect, SysMunmap, SysBrk, SysRtSigaction, SysRtSigprocmask, SysRtSigpending, SysEventfd, SysEventfd2, SysRtSigreturn, SysRtSigsuspend, SysPause,
		SysIoctl, SysReadv, SysWritev, SysPipe, SysSchedYield, SysMadvise,
		SysDup, SysDup2, SysFcntl, SysFsync, SysFdatasync, SysDup3, SysPread64, SysPwrite64, SysAccess, SysSetuid, SysSetgid,
		SysGetgroups, SysFaccessat,
		SysNanosleep, SysGetpid, SysClone, SysFork, SysVfork, SysExecve, SysExit, SysWait4, SysKill, SysTkill, SysTgkill, SysUname, SysGetcwd, SysChdir,
		SysRename, SysMkdir, SysRmdir, SysUnlink, SysMkdirat, SysRenameat,
		SysRenameat2,
		SysReadlink, SysUmask, SysGettimeofday, SysSysinfo, SysGetuid, SysGetgid, SysGeteuid, SysGetegid, SysGetppid, SysSetpgid, SysGetpgrp, SysSetsid, SysGetpgid, SysGetsid,
		SysArchPrctl, SysGettid, SysTime, SysFutex, SysGetdents64, SysSetTidAddress,
		SysClockGettime,
		SysExitGroup, SysOpenat, SysNewfstatat, SysUnlinkat, SysReadlinkat, SysLink, SysSymlink, SysLinkat, SysSymlinkat,
		SysSelect, SysPselect6, SysPpoll, SysSetRobustList, SysPipe2, SysPrlimit64, SysGetrandom,
		SysStatx, SysChmod, SysFchmod, SysFchmodat, SysChown, SysFchown, SysLchown, SysFchownat, SysUtimensat, SysSchedGetaffinity, SysSchedSetaffinity, SysGetcpu:
		return true
	case SysSetxattr, SysLsetxattr, SysFsetxattr, SysGetxattr, SysLgetxattr, SysFgetxattr,
		SysListxattr, SysLlistxattr, SysFlistxattr, SysRemovexattr, SysLremovexattr, SysFremovexattr:
		return true
	case SysSocket, SysConnect, SysAccept, SysSendto, SysRecvfrom, SysSendmsg, SysRecvmsg, SysShutdown, SysBind,
		SysListen, SysGetsockname, SysGetpeername, SysSetsockopt, SysGetsockopt, SysAccept4:
		return true
	default:
		return false
	}
}
