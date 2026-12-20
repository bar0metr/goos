package abi

import "testing"

func TestXattrSyscallNumbersAndConstants(t *testing.T) {
	for _, test := range []struct {
		number Syscall
		want   uint64
	}{
		{SysSetxattr, 188}, {SysLsetxattr, 189}, {SysFsetxattr, 190},
		{SysGetxattr, 191}, {SysLgetxattr, 192}, {SysFgetxattr, 193},
		{SysListxattr, 194}, {SysLlistxattr, 195}, {SysFlistxattr, 196},
		{SysRemovexattr, 197}, {SysLremovexattr, 198}, {SysFremovexattr, 199},
	} {
		if uint64(test.number) != test.want || !test.number.Known() {
			t.Fatalf("syscall %d: value=%d known=%v", test.number, uint64(test.number), test.number.Known())
		}
	}
	if ENODATA != 61 || uint64(ENODATA) != 61 {
		t.Fatalf("ENODATA = %d", ENODATA)
	}
	if XattrCreate != 1 || XattrReplace != 2 {
		t.Fatalf("xattr flags = %d %d", XattrCreate, XattrReplace)
	}
}
