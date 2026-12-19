package abi

import "testing"

func TestCanonicalX8664SyscallNumbers(t *testing.T) {
	cases := []struct {
		number Syscall
		want   uint64
	}{
		{SysRead, 0}, {SysWrite, 1}, {SysOpen, 2}, {SysClose, 3}, {SysStat, 4}, {SysFstat, 5}, {SysLstat, 6}, {SysReadv, 19}, {SysNewfstatat, 262}, {SysMmap, 9},
		{SysMprotect, 10}, {SysMunmap, 11}, {SysBrk, 12}, {SysMadvise, 28},
		{SysClone, 56}, {SysFork, 57}, {SysVfork, 58}, {SysExecve, 59}, {SysExit, 60}, {SysWait4, 61}, {SysKill, 62}, {SysTkill, 200}, {SysTgkill, 234}, {SysArchPrctl, 158},
		{SysWritev, 20}, {SysGetdents64, 217}, {SysSetTidAddress, 218}, {SysClockGettime, 228}, {SysExitGroup, 231},
		{SysLseek, 8}, {SysGetcwd, 79}, {SysChdir, 80}, {SysRename, 82}, {SysMkdir, 83}, {SysRmdir, 84}, {SysUnlink, 87},
		{SysRtSigaction, 13}, {SysRtSigprocmask, 14}, {SysRtSigreturn, 15}, {SysRtSigsuspend, 130}, {SysPause, 34}, {SysIoctl, 16}, {SysPread64, 17}, {SysPwrite64, 18}, {SysAccess, 21}, {SysSetuid, 105}, {SysSetgid, 106}, {SysGetgroups, 115}, {SysFaccessat, 269}, {SysDup, 32}, {SysDup2, 33}, {SysFcntl, 72}, {SysDup3, 292}, {SysNanosleep, 35}, {SysGetpid, 39}, {SysUname, 63}, {SysGetuid, 102}, {SysGetgid, 104}, {SysGeteuid, 107},
		{SysGetegid, 108}, {SysGetppid, 110}, {SysGettid, 186},
		{SysOpenat, 257}, {SysMkdirat, 258}, {SysUnlinkat, 263}, {SysRenameat, 264}, {SysRenameat2, 316}, {SysSelect, 23}, {SysPselect6, 270}, {SysPpoll, 271}, {SysPipe2, 293},
		{SysPrlimit64, 302}, {SysGetrandom, 318}, {SysStatx, 332},
		{SysChmod, 90}, {SysFchmod, 91}, {SysChown, 92}, {SysFchown, 93}, {SysLchown, 94},
		{SysFchownat, 260}, {SysFchmodat, 268}, {SysUtimensat, 280},
	}
	if AtEmptyPath != 0x1000 || AtSymlinkNoFollow != 0x100 || OwnerUnchanged != uint32(0xffffffff) {
		t.Fatal("metadata flag or ownership sentinel does not match Linux x86_64 UAPI")
	}
	if ArchSetGS != 0x1001 || ArchSetFS != 0x1002 || ArchGetFS != 0x1003 || ArchGetGS != 0x1004 {
		t.Fatal("arch_prctl constants do not match Linux x86_64 UAPI")
	}
	for _, test := range cases {
		if uint64(test.number) != test.want || !test.number.Known() {
			t.Fatalf("syscall %d: value=%d known=%v", test.want, test.number, test.number.Known())
		}
	}
	for _, number := range []Syscall{25, 333, 512, ^Syscall(0)} {
		if number.Known() {
			t.Fatalf("out-of-contract syscall %d is known", number)
		}
	}
}
