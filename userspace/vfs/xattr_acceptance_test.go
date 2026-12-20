package vfsservice

// QA acceptance tests for M7 X01/X04 end-to-end through the VFS service:
// both-flags semantics on existing and missing attributes, empty values,
// short list buffers, read-only ext4 refusal and privileged read visibility.

import (
	"bytes"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"testing"
)

func TestAcceptanceVFSXattrFlagsReadOnlyAndEmpty(t *testing.T) {
	service := startedService(t, testFAT32Device())
	attachWritableExt4(t, service, 1, "/mnt/w")
	attachExt4(t, service, 2, "canonical", "/mnt/r")
	writePersistent(t, service, "/mnt/w/f", "data")
	const owner vfs.Owner = 71
	authority, ok := vfs.RootedAuthority([]byte("/mnt/w"))
	if !ok || service.SetAuthority(owner, authority) != vfs.StatusOK {
		t.Fatal("install xattr session")
	}
	path := []byte("/mnt/w/f")
	if reply := xattrSet(service, owner, path, 0, []byte("user.a"), []byte("value"), 0, false); reply.Status != vfs.StatusOK {
		t.Fatalf("set = %+v", reply)
	}
	var full [32]byte
	if reply, got := xattrGet(service, owner, path, 0, []byte("user.a"), full[:], false); reply.Status != vfs.StatusOK || string(got) != "value" {
		t.Fatalf("get = %+v %q", reply, got)
	}
	// Both flag bits are a valid Linux wire value: existing wins EEXIST,
	// missing wins ENODATA; neither changes the stored value.
	if reply := xattrSet(service, owner, path, 0, []byte("user.a"), []byte("other"), ramfs.XattrCreate|ramfs.XattrReplace, false); reply.Status != vfs.StatusAlreadyExists {
		t.Fatalf("both flags existing = %+v, want already exists", reply)
	}
	if reply := xattrSet(service, owner, path, 0, []byte("user.b"), []byte("other"), ramfs.XattrCreate|ramfs.XattrReplace, false); reply.Status != vfs.StatusNoAttr {
		t.Fatalf("both flags missing = %+v, want no attribute", reply)
	}
	if reply, got := xattrGet(service, owner, path, 0, []byte("user.a"), full[:], false); reply.Status != vfs.StatusOK || string(got) != "value" {
		t.Fatalf("value changed by refused both-flags sets: %+v %q", reply, got)
	}
	// Empty value is present and distinct from missing.
	if reply := xattrSet(service, owner, path, 0, []byte("user.empty"), nil, 0, false); reply.Status != vfs.StatusOK {
		t.Fatalf("set empty = %+v", reply)
	}
	if reply, got := xattrGet(service, owner, path, 0, []byte("user.empty"), full[:], false); reply.Status != vfs.StatusOK || reply.Size != 0 || len(got) != 0 {
		t.Fatalf("empty get = %+v %q", reply, got)
	}
	if reply, _ := xattrGet(service, owner, path, 0, []byte("user.missing"), full[:], false); reply.Status != vfs.StatusNoAttr {
		t.Fatalf("missing get = %+v", reply)
	}
	// Short list buffer returns the required size and writes nothing; exact
	// buffer returns NUL-terminated names containing no privileged entry.
	var list [128]byte
	reply, names := xattrList(service, owner, path, 0, list[:], false)
	if reply.Status != vfs.StatusOK || !bytes.Contains(names, []byte("user.a\x00")) || !bytes.Contains(names, []byte("user.empty\x00")) {
		t.Fatalf("list = %+v %q", reply, names)
	}
	if bytes.Contains(names, []byte("trusted.")) || bytes.Contains(names, []byte("security.")) {
		t.Fatalf("privileged name visible without admin: %q", names)
	}
	short := [3]byte{0x5a, 0x5a, 0x5a}
	reply, names = xattrList(service, owner, path, 0, short[:], false)
	if reply.Status != vfs.StatusOK || reply.Size == 0 || names != nil || short != [3]byte{0x5a, 0x5a, 0x5a} {
		t.Fatalf("short list = %+v %q %x", reply, names, short)
	}
	// Privileged mutation and read require XattrAdmin independent of scope.
	if reply := xattrSet(service, owner, path, 0, []byte("trusted.k"), []byte("v"), 0, false); reply.Status != vfs.StatusPermissionDenied {
		t.Fatalf("trusted without admin = %+v", reply)
	}
	if reply, _ := xattrGet(service, owner, path, 0, []byte("trusted.k"), full[:], false); reply.Status != vfs.StatusPermissionDenied {
		t.Fatalf("trusted get without admin = %+v", reply)
	}
	admin := authority
	admin.XattrAdmin = true
	const adminOwner vfs.Owner = 72
	if service.SetAuthority(adminOwner, admin) != vfs.StatusOK {
		t.Fatal("install xattr-admin session")
	}
	if reply := xattrSet(service, adminOwner, path, 0, []byte("trusted.k"), []byte("v"), 0, false); reply.Status != vfs.StatusOK {
		t.Fatalf("trusted with admin = %+v", reply)
	}
	if reply, names := xattrList(service, owner, path, 0, list[:], false); reply.Status != vfs.StatusOK || bytes.Contains(names, []byte("trusted.k")) {
		t.Fatalf("privileged entry visible without admin: %+v %q", reply, names)
	}

	// A read-only ext4 volume serves reads but refuses mutation.
	readOwner := vfs.Owner(73)
	readAuthority, ok := vfs.RootedAuthority([]byte("/mnt/r"))
	if !ok || service.SetAuthority(readOwner, readAuthority) != vfs.StatusOK {
		t.Fatal("install read-only session")
	}
	if reply, got := xattrGet(service, readOwner, []byte("/mnt/r/hello.txt"), 0, []byte("user.small"), full[:], false); reply.Status != vfs.StatusOK || string(got) != "inline-value" {
		t.Fatalf("read-only get = %+v %q", reply, got)
	}
	if reply := xattrSet(service, readOwner, []byte("/mnt/r/hello.txt"), 0, []byte("user.small"), []byte("x"), 0, false); reply.Status != vfs.StatusPermissionDenied {
		t.Fatalf("read-only set = %+v", reply)
	}
	if reply := xattrRemove(service, readOwner, []byte("/mnt/r/hello.txt"), 0, []byte("user.small"), false); reply.Status != vfs.StatusPermissionDenied {
		t.Fatalf("read-only remove = %+v", reply)
	}
}
