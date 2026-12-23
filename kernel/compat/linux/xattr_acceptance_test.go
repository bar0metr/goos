package linux

// QA acceptance tests for M7 X01 at the Linux ABI boundary available to the
// compat package: the twelve xattr syscall numbers are pinned and dispatched
// to the filesystem handler, the ABI constants have their Linux values, and
// the VFS status -> errno fallback used by the xattr wrappers keeps the
// pinned meanings (ENODATA, EUCLEAN, EOPNOTSUPP, ENOSPC, EEXIST, EINVAL,
// EACCES/EROFS). The xattr-specific overrides (ERANGE, EPERM on privileged
// names, EROFS for user.* mutations) live in the UEFI kernel main package
// (kernel/linuxxattr.go) and are exercised by the native VM gate and the
// real-Linux abi-probe; they are not reachable from this package's host
// tests without building the kernel.

import (
	"goos/kernel/compat/linux/abi"
	"goos/kernel/vfs"
	"testing"
)

func TestAcceptanceLinuxXattrSyscallTable(t *testing.T) {
	want := []abi.Syscall{
		abi.SysSetxattr, abi.SysLsetxattr, abi.SysFsetxattr,
		abi.SysGetxattr, abi.SysLgetxattr, abi.SysFgetxattr,
		abi.SysListxattr, abi.SysLlistxattr, abi.SysFlistxattr,
		abi.SysRemovexattr, abi.SysLremovexattr, abi.SysFremovexattr,
	}
	handler := &testHandler{}
	for index, number := range want {
		if uint64(number) != 188+uint64(index) || !number.Known() {
			t.Fatalf("xattr syscall %d = %d known=%v, want %d", index, uint64(number), number.Known(), 188+index)
		}
		handler.called = 0
		result := Dispatch(&abi.Frame{Number: uint64(number)}, handler)
		if handler.called != number || result.Errno != 0 {
			t.Fatalf("syscall %d routed as %d errno %d", number, handler.called, result.Errno)
		}
	}
	if abi.XattrCreate != 1 || abi.XattrReplace != 2 {
		t.Fatalf("xattr flags = %d %d, want 1 2", abi.XattrCreate, abi.XattrReplace)
	}
}

func TestAcceptanceLinuxXattrErrnoMapping(t *testing.T) {
	for _, tc := range []struct {
		status vfs.Status
		want   abi.Errno
	}{
		{vfs.StatusNoAttr, abi.ENODATA},
		{vfs.StatusCorrupt, abi.EUCLEAN},
		{vfs.StatusUnsupported, abi.EOPNOTSUPP},
		{vfs.StatusNoSpace, abi.ENOSPC},
		{vfs.StatusAlreadyExists, abi.EEXIST},
		{vfs.StatusInvalidArgument, abi.EINVAL},
	} {
		if got := VFSErrno(tc.status, VFSPermissionAccess, 0); got != tc.want {
			t.Fatalf("VFSErrno(%v) = %d, want %d", tc.status, got, tc.want)
		}
	}
	// A plain denial is EACCES; the read-only context is EROFS. The xattr
	// wrapper chooses EPERM for privileged names and EROFS for user.*
	// mutations before it falls back here.
	if got := VFSErrno(vfs.StatusPermissionDenied, VFSPermissionAccess, 0); got != abi.EACCES {
		t.Fatalf("access denial errno = %d, want EACCES", got)
	}
	if got := VFSErrno(vfs.StatusPermissionDenied, VFSPermissionReadOnly, 0); got != abi.EROFS {
		t.Fatalf("read-only denial errno = %d, want EROFS", got)
	}
	// Pinned errno values of the Linux ABI contract, including the ones the
	// kernel xattr wrapper maps directly (ERANGE, ERANGE, E2BIG, EPERM).
	for _, tc := range []struct {
		got  abi.Errno
		want int
	}{
		{abi.ENODATA, 61}, {abi.ERANGE, 34}, {abi.E2BIG, 7}, {abi.EOPNOTSUPP, 95},
		{abi.EEXIST, 17}, {abi.EINVAL, 22}, {abi.EPERM, 1}, {abi.EROFS, 30},
		{abi.EACCES, 13}, {abi.EUCLEAN, 117}, {abi.ENOSPC, 28}, {abi.ENAMETOOLONG, 36},
	} {
		if int(tc.got) != tc.want {
			t.Fatalf("errno %d, want %d", int(tc.got), tc.want)
		}
	}
}
