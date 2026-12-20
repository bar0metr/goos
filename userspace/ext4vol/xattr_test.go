package ext4vol

import (
	"goos/kernel/ramfs"
	"goos/userspace/ext4"
	"testing"
)

func TestStatusOfExtendedAttributes(t *testing.T) {
	if statusOf(nil) != ramfs.StatusOK {
		t.Fatal("nil status")
	}
	for kind, want := range map[ext4.Kind]ramfs.Status{
		ext4.KindNoAttr:      ramfs.StatusNoAttr,
		ext4.KindExists:      ramfs.StatusAlreadyExists,
		ext4.KindNoSpace:     ramfs.StatusNoSpace,
		ext4.KindCorrupt:     ramfs.StatusCorrupt,
		ext4.KindInvalid:     ramfs.StatusInvalidArgument,
		ext4.KindNameTooLong: ramfs.StatusInvalidArgument,
		ext4.KindReadOnly:    ramfs.StatusPermissionDenied,
		ext4.KindUnsupported: ramfs.StatusUnsupported,
	} {
		if got := statusOf(&ext4.Error{Kind: kind}); got != want {
			t.Fatalf("kind %v = %v, want %v", kind, got, want)
		}
	}
}

func TestXattrFullNameVisibility(t *testing.T) {
	buffer := make([]byte, 64)
	for _, test := range []struct {
		index  uint8
		suffix string
		name   string
	}{
		{1, "a", "user.a"},
		{4, "trusted", "trusted.trusted"},
		{6, "selinux", "security.selinux"},
		{7, "x", "system.x"},
		{2, "", "system.posix_acl_access"},
		{3, "", "system.posix_acl_default"},
		{8, "", "system.richacl"},
	} {
		size, visible, corrupt := xattrFullName(ext4.XattrName{Index: test.index, Suffix: []byte(test.suffix)}, buffer)
		if !visible || corrupt || string(buffer[:size]) != test.name {
			t.Fatalf("index %d = %q visible=%v corrupt=%v", test.index, buffer[:size], visible, corrupt)
		}
	}
	// Unknown valid indexes are preserved on disk but hidden from listing.
	for _, index := range []uint8{0, 5, 9, 255} {
		if _, visible, corrupt := xattrFullName(ext4.XattrName{Index: index, Suffix: []byte("suffix")}, buffer); visible || corrupt {
			t.Fatalf("unknown index %d visible=%v corrupt=%v", index, visible, corrupt)
		}
	}
	// Malformed known entries fail closed.
	for _, name := range []ext4.XattrName{
		{Index: 1},
		{Index: 4},
		{Index: 6},
		{Index: 7},
		{Index: 1, Suffix: []byte("a\x00b")},
		{Index: 2, Suffix: []byte("x")},
		{Index: 3, Suffix: []byte("x")},
		{Index: 8, Suffix: []byte("x")},
		{Index: 1, Suffix: make([]byte, ramfs.MaxXattrName)},
	} {
		if _, visible, corrupt := xattrFullName(name, buffer); visible || !corrupt {
			t.Fatalf("malformed %+v visible=%v corrupt=%v", name, visible, corrupt)
		}
	}
}

func TestXattrOnUnmountedVolume(t *testing.T) {
	var volume Volume
	if _, status := volume.GetXattr(1, []byte("user.a"), nil); status != ramfs.StatusIOError {
		t.Fatalf("get = %v", status)
	}
	if _, status := volume.ListXattr(1, nil); status != ramfs.StatusIOError {
		t.Fatalf("list = %v", status)
	}
	if status := volume.SetXattr(1, []byte("user.a"), []byte("v"), 0); status != ramfs.StatusIOError {
		t.Fatalf("set = %v", status)
	}
	if status := volume.RemoveXattr(1, []byte("user.a")); status != ramfs.StatusIOError {
		t.Fatalf("remove = %v", status)
	}
}
