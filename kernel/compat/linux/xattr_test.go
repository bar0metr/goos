package linux

import (
	"goos/kernel/compat/linux/abi"
	"goos/kernel/vfs"
	"testing"
)

func TestXattrSyscallsRouteToFilesystem(t *testing.T) {
	handler := &testHandler{}
	for _, number := range []abi.Syscall{
		abi.SysSetxattr, abi.SysLsetxattr, abi.SysFsetxattr,
		abi.SysGetxattr, abi.SysLgetxattr, abi.SysFgetxattr,
		abi.SysListxattr, abi.SysLlistxattr, abi.SysFlistxattr,
		abi.SysRemovexattr, abi.SysLremovexattr, abi.SysFremovexattr,
	} {
		handler.called = 0
		Dispatch(&abi.Frame{Number: uint64(number)}, handler)
		if handler.called != number {
			t.Fatalf("syscall %d routed as %d", number, handler.called)
		}
	}
}

func TestVFSErrnoNoAttr(t *testing.T) {
	if got := VFSErrno(vfs.StatusNoAttr, VFSPermissionAccess, 0); got != abi.ENODATA {
		t.Fatalf("NoAttr = errno %d", got)
	}
}
