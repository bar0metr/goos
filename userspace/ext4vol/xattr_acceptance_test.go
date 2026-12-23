package ext4vol

// QA acceptance tests for M7 X01/X04 at the ext4 volume adapter: full
// user.* lifecycle, short-buffer/size-only semantics, create/replace flags
// including both bits, read-only refusal, and the visibility rules for
// privileged and unknown-valid on-disk names.

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"testing"

	"goos/kernel/ramfs"
)

func acceptanceFixtureDevice(t *testing.T, name string) *memDevice {
	t.Helper()
	compressed, err := os.ReadFile("../ext4/testdata/" + name + ".img.gz")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return &memDevice{data: data}
}

func TestAcceptanceExt4volXattrLifecycle(t *testing.T) {
	volume, _ := writable(t)
	root, status := volume.Root()
	must(t, status)
	node, status := volume.CreateName(root, name(t, "qa-xattr"))
	must(t, status)
	var target [16]byte
	if required, status := volume.GetXattr(node, []byte("user.a"), target[:]); required != 0 || status != ramfs.StatusNoAttr {
		t.Fatalf("missing get = %d %d", required, status)
	}
	if status := volume.SetXattr(node, []byte("user.a"), []byte("value"), 0); status != ramfs.StatusOK {
		t.Fatalf("set = %d", status)
	}
	if required, status := volume.GetXattr(node, []byte("user.a"), target[:]); required != 5 || status != ramfs.StatusOK || string(target[:5]) != "value" {
		t.Fatalf("get = %d %d %q", required, status, target[:5])
	}
	const guard = 0x5a
	for index := range target {
		target[index] = guard
	}
	if required, status := volume.GetXattr(node, []byte("user.a"), target[:2]); required != 5 || status != ramfs.StatusOK {
		t.Fatalf("short get = %d %d", required, status)
	}
	for index, value := range target {
		if value != guard {
			t.Fatalf("short get wrote byte %d: %#x", index, value)
		}
	}
	var list [128]byte
	required, status := volume.ListXattr(node, list[:])
	if status != ramfs.StatusOK || !bytes.Contains(list[:required], []byte("user.a\x00")) {
		t.Fatalf("list = %q status=%d", list[:required], status)
	}
	short := []byte{guard, guard}
	if need, status := volume.ListXattr(node, short); status != ramfs.StatusOK || need != required || short[0] != guard || short[1] != guard {
		t.Fatalf("short list = %d %d %x", need, status, short)
	}
	if status := volume.SetXattr(node, []byte("user.a"), []byte("x"), ramfs.XattrCreate); status != ramfs.StatusAlreadyExists {
		t.Fatalf("create existing = %d", status)
	}
	if status := volume.SetXattr(node, []byte("user.missing"), []byte("x"), ramfs.XattrReplace); status != ramfs.StatusNoAttr {
		t.Fatalf("replace missing = %d", status)
	}
	if status := volume.SetXattr(node, []byte("user.a"), []byte("x"), ramfs.XattrCreate|ramfs.XattrReplace); status != ramfs.StatusAlreadyExists {
		t.Fatalf("both flags existing = %d, want already exists", status)
	}
	if status := volume.SetXattr(node, []byte("user.missing"), []byte("x"), ramfs.XattrCreate|ramfs.XattrReplace); status != ramfs.StatusNoAttr {
		t.Fatalf("both flags missing = %d, want no attribute", status)
	}
	if status := volume.SetXattr(node, []byte("user.a"), []byte("x"), 4); status != ramfs.StatusInvalidArgument {
		t.Fatalf("unknown flag = %d", status)
	}
	if required, status := volume.GetXattr(node, []byte("user.a"), target[:]); status != ramfs.StatusOK || required != 5 || string(target[:5]) != "value" {
		t.Fatalf("value changed by refused sets: %d %d", required, status)
	}
	if status := volume.SetXattr(node, []byte("user.empty"), nil, 0); status != ramfs.StatusOK {
		t.Fatalf("empty set = %d", status)
	}
	if required, status := volume.GetXattr(node, []byte("user.empty"), target[:]); required != 0 || status != ramfs.StatusOK {
		t.Fatalf("empty get = %d %d", required, status)
	}
	// The adapter passes addressable privileged names to the backend; the
	// VFS session layer enforces XattrAdmin.
	for _, full := range []string{"trusted.t", "security.s", "system.s", "system.posix_acl_access"} {
		if status := volume.SetXattr(node, []byte(full), []byte("v"), 0); status != ramfs.StatusOK {
			t.Fatalf("set %s = %d", full, status)
		}
	}
	required, status = volume.ListXattr(node, list[:])
	if status != ramfs.StatusOK {
		t.Fatalf("list privileged = %d", status)
	}
	for _, full := range []string{"user.a", "user.empty", "trusted.t", "security.s", "system.s", "system.posix_acl_access"} {
		if !bytes.Contains(list[:required], []byte(full+"\x00")) {
			t.Fatalf("list %q lacks %s", list[:required], full)
		}
	}
	if status := volume.RemoveXattr(node, []byte("user.missing")); status != ramfs.StatusNoAttr {
		t.Fatalf("remove missing = %d", status)
	}
	if status := volume.RemoveXattr(node, []byte("user.a")); status != ramfs.StatusOK {
		t.Fatalf("remove = %d", status)
	}
	if _, status := volume.GetXattr(node, []byte("user.a"), target[:]); status != ramfs.StatusNoAttr {
		t.Fatalf("get removed = %d", status)
	}
	for _, bad := range []struct {
		name []byte
		want ramfs.Status
	}{
		{[]byte("user."), ramfs.StatusInvalidArgument},
		{[]byte("user.a\x00b"), ramfs.StatusInvalidArgument},
		{make([]byte, ramfs.MaxXattrName+1), ramfs.StatusInvalidArgument},
		{[]byte("gnu.unknown"), ramfs.StatusUnsupported},
	} {
		if status := volume.SetXattr(node, bad.name, []byte("v"), 0); status != bad.want {
			t.Fatalf("invalid name %q = %d, want %d", bad.name, status, bad.want)
		}
	}
}

func TestAcceptanceExt4volXattrReadOnlyAndUnknownHidden(t *testing.T) {
	volume := mounted(t)
	root, status := volume.Root()
	must(t, status)
	hello, status := volume.OpenName(root, name(t, "hello.txt"))
	must(t, status)
	var value [700]byte
	if required, status := volume.GetXattr(hello, []byte("user.small"), value[:]); status != ramfs.StatusOK || required != 12 || string(value[:12]) != "inline-value" {
		t.Fatalf("read-only small get = %d %d %q", required, status, value[:12])
	}
	if required, status := volume.GetXattr(hello, []byte("user.large"), value[:]); status != ramfs.StatusOK || required != 600 || !bytes.Equal(value[:600], bytes.Repeat([]byte{'x'}, 600)) {
		t.Fatalf("read-only large get = %d %d", required, status)
	}
	if status := volume.SetXattr(hello, []byte("user.x"), []byte("v"), 0); status != ramfs.StatusPermissionDenied {
		t.Fatalf("read-only set = %d", status)
	}
	if status := volume.RemoveXattr(hello, []byte("user.small")); status != ramfs.StatusPermissionDenied {
		t.Fatalf("read-only remove = %d", status)
	}

	var mixed Volume
	if !mixed.Mount(acceptanceFixtureDevice(t, "xattr-mixed")) {
		t.Fatalf("xattr-mixed mount refused: %s", mixed.Refusal())
	}
	root, status = mixed.Root()
	must(t, status)
	inode, status := mixed.OpenName(root, name(t, "mixed"))
	must(t, status)
	var names [512]byte
	required, status := mixed.ListXattr(inode, names[:])
	if status != ramfs.StatusOK {
		t.Fatalf("mixed list = %d", status)
	}
	for _, full := range []string{"user.inline", "user.binary", "user.large", "trusted.trusted1", "security.goostest", "system.goostest", "system.posix_acl_access"} {
		if !bytes.Contains(names[:required], []byte(full+"\x00")) {
			t.Fatalf("mixed list lacks %s: %q", full, names[:required])
		}
	}
	if bytes.Contains(names[:required], []byte("gnu.unknown")) {
		t.Fatalf("unknown valid name leaked into list: %q", names[:required])
	}
	if _, status := mixed.GetXattr(inode, []byte("gnu.unknown"), value[:]); status != ramfs.StatusUnsupported {
		t.Fatalf("unknown valid name get = %d, want unsupported", status)
	}
	if required, status := mixed.GetXattr(inode, []byte("user.binary"), value[:]); status != ramfs.StatusOK || required != 11 ||
		!bytes.Equal(value[:11], []byte{0x00, 0x01, 0x02, 0x7f, 0x80, 0xfe, 0xff, 0x10, 0x20, 0x30, 0x40}) {
		t.Fatalf("binary value = %x (%d) status=%d", value[:11], required, status)
	}
}
