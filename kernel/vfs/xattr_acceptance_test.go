package vfs

// QA acceptance tests for M7 X04 at the VFS authority boundary:
// privileged namespaces need XattrAdmin independent of MetadataAdmin and of
// any identity data, the admin bit never bypasses protection, unknown valid
// names never leak through list/get, and confined scopes still gate reads
// and writes.

import (
	"bytes"
	"goos/kernel/ramfs"
	"testing"
)

type acceptanceXattrBackend struct {
	*ramfs.FileSystem
	entries map[ramfs.NodeID]map[string][]byte
	writes  int
}

func newAcceptanceXattrBackend() *acceptanceXattrBackend {
	fs := &ramfs.FileSystem{}
	fs.Init()
	return &acceptanceXattrBackend{FileSystem: fs, entries: make(map[ramfs.NodeID]map[string][]byte)}
}

func (backend *acceptanceXattrBackend) GetXattr(id ramfs.NodeID, name []byte, target []byte) (int, ramfs.Status) {
	value, ok := backend.entries[id][string(name)]
	if !ok {
		return 0, ramfs.StatusNoAttr
	}
	if len(value) > len(target) {
		return len(value), ramfs.StatusOK
	}
	copy(target, value)
	return len(value), ramfs.StatusOK
}

func (backend *acceptanceXattrBackend) ListXattr(id ramfs.NodeID, target []byte) (int, ramfs.Status) {
	total, used := 0, 0
	for name := range backend.entries[id] {
		total += len(name) + 1
	}
	if total > len(target) {
		return total, ramfs.StatusOK
	}
	for name := range backend.entries[id] {
		used += copy(target[used:], name)
		target[used] = 0
		used++
	}
	return used, ramfs.StatusOK
}

func (backend *acceptanceXattrBackend) SetXattr(id ramfs.NodeID, name []byte, value []byte, flags ramfs.XattrFlags) ramfs.Status {
	if !flags.Valid() {
		return ramfs.StatusInvalidArgument
	}
	entries := backend.entries[id]
	_, exists := entries[string(name)]
	if flags&ramfs.XattrCreate != 0 && exists {
		return ramfs.StatusAlreadyExists
	}
	if flags&ramfs.XattrReplace != 0 && !exists {
		return ramfs.StatusNoAttr
	}
	if entries == nil {
		entries = make(map[string][]byte)
		backend.entries[id] = entries
	}
	entries[string(name)] = append([]byte(nil), value...)
	backend.writes++
	return ramfs.StatusOK
}

func (backend *acceptanceXattrBackend) RemoveXattr(id ramfs.NodeID, name []byte) ramfs.Status {
	if _, ok := backend.entries[id][string(name)]; !ok {
		return ramfs.StatusNoAttr
	}
	delete(backend.entries[id], string(name))
	backend.writes++
	return ramfs.StatusOK
}

func acceptanceNamespace(t *testing.T) (*Namespace, *acceptanceXattrBackend) {
	t.Helper()
	backend := newAcceptanceXattrBackend()
	namespace := &Namespace{}
	if status := namespace.Mount([]byte("/"), backend, backend.Root()); status != StatusOK {
		t.Fatalf("mount = %d", status)
	}
	return namespace, backend
}

func TestAcceptanceVFSXattrAuthorityIndependence(t *testing.T) {
	namespace, backend := acceptanceNamespace(t)
	owner := Owner(1)
	if status := namespace.CreateAs(owner, []byte("/f"), false, 0o644); status != StatusOK {
		t.Fatal(status)
	}
	_, node, status := namespace.Resolve([]byte("/f"))
	if status != StatusOK {
		t.Fatal(status)
	}
	// The backend stores privileged and unknown-valid names alongside user.*
	// as Linux would on disk.
	backend.entries[node] = map[string][]byte{
		"user.a":                  []byte("u"),
		"trusted.t":               []byte("t"),
		"security.s":              []byte("s"),
		"system.s":                []byte("y"),
		"system.posix_acl_access": []byte("a"),
		"gnu.unknown":             []byte("g"),
	}
	var value [8]byte
	var list [128]byte
	if required, status := namespace.GetXattr(owner, []byte("/f"), []byte("user.a"), value[:]); status != StatusOK || required != 1 || value[0] != 'u' {
		t.Fatalf("ordinary user get = %d %d", required, status)
	}
	for _, name := range []string{"trusted.t", "security.s", "system.s", "system.posix_acl_access"} {
		if _, status := namespace.GetXattr(owner, []byte("/f"), []byte(name), value[:]); status != StatusPermissionDenied {
			t.Fatalf("ordinary get %s = %d, want permission denied", name, status)
		}
		if status := namespace.SetXattr(owner, []byte("/f"), []byte(name), []byte("v"), 0); status != StatusPermissionDenied {
			t.Fatalf("ordinary set %s = %d", name, status)
		}
		if status := namespace.RemoveXattr(owner, []byte("/f"), []byte(name)); status != StatusPermissionDenied {
			t.Fatalf("ordinary remove %s = %d", name, status)
		}
	}
	if _, status := namespace.GetXattr(owner, []byte("/f"), []byte("gnu.unknown"), value[:]); status != StatusUnsupported {
		t.Fatalf("unknown valid name get = %d, want unsupported", status)
	}
	required, status := namespace.ListXattr(owner, []byte("/f"), list[:])
	if status != StatusOK || !bytes.Equal(list[:required], []byte("user.a\x00")) {
		t.Fatalf("ordinary list = %q (%d) status=%d", list[:required], required, status)
	}
	before := backend.writes
	// Metadata administration and a numeric owner id of zero are not xattr
	// authority: no identity-derived grant exists in this model.
	if status := namespace.SetAuthority(owner, Authority{MetadataAdmin: true}); status != StatusOK {
		t.Fatal(status)
	}
	if _, status := namespace.GetXattr(owner, []byte("/f"), []byte("trusted.t"), value[:]); status != StatusPermissionDenied {
		t.Fatalf("metadata-admin get trusted = %d", status)
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("trusted.t"), []byte("v"), 0); status != StatusPermissionDenied {
		t.Fatalf("metadata-admin set trusted = %d", status)
	}
	if backend.writes != before {
		t.Fatal("denied privileged mutation reached the backend")
	}
	// XattrAdmin alone (no MetadataAdmin) grants the privileged namespaces.
	if status := namespace.SetAuthority(owner, Authority{XattrAdmin: true}); status != StatusOK {
		t.Fatal(status)
	}
	if required, status := namespace.GetXattr(owner, []byte("/f"), []byte("trusted.t"), value[:]); status != StatusOK || required != 1 || value[0] != 't' {
		t.Fatalf("admin get trusted = %d %d", required, status)
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("trusted.new"), []byte("v"), 0); status != StatusOK {
		t.Fatalf("admin set trusted = %d", status)
	}
	required, status = namespace.ListXattr(owner, []byte("/f"), list[:])
	if status != StatusOK {
		t.Fatalf("admin list = %d", status)
	}
	for _, name := range []string{"user.a", "trusted.t", "security.s", "system.s", "system.posix_acl_access", "trusted.new"} {
		if !bytes.Contains(list[:required], []byte(name+"\x00")) {
			t.Fatalf("admin list %q lacks %s", list[:required], name)
		}
	}
	// The unknown valid index (gnu.*) stays hidden even with XattrAdmin.
	if bytes.Contains(list[:required], []byte("gnu.unknown")) {
		t.Fatal("unknown valid name leaked through admin list")
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("system.posix_acl_access"), []byte("v"), 0); status != StatusOK {
		t.Fatalf("admin ACL set = %d", status)
	}
	if status := namespace.RemoveXattr(owner, []byte("/f"), []byte("security.s")); status != StatusOK {
		t.Fatalf("admin security remove = %d", status)
	}
	// The unchanged gnu.unknown entry is still in the backend (never stripped).
	if got := backend.entries[node]["gnu.unknown"]; string(got) != "g" {
		t.Fatalf("unknown entry changed: %q", got)
	}
}

func TestAcceptanceVFSXattrScopeAndProtection(t *testing.T) {
	namespace, backend := acceptanceNamespace(t)
	owner := Owner(2)
	for _, path := range []string{"/dir", "/dir/f"} {
		if status := namespace.CreateAs(owner, []byte(path), path == "/dir", 0o644); status != StatusOK {
			t.Fatalf("create %s = %d", path, status)
		}
	}
	if status := namespace.SetXattr(owner, []byte("/dir/f"), []byte("user.a"), []byte("one"), 0); status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.InstallScope(0, []byte("/dir"), true, Read|Write); status != StatusOK {
		t.Fatal(status)
	}
	readWrite := Authority{Confined: true}
	readWrite.Grants[0] = Read | Write
	if status := namespace.SetAuthority(owner, readWrite); status != StatusOK {
		t.Fatal(status)
	}
	readOnly := Authority{Confined: true}
	readOnly.Grants[0] = Read
	if status := namespace.SetAuthority(Owner(3), readOnly); status != StatusOK {
		t.Fatal(status)
	}
	var value [8]byte
	if required, status := namespace.GetXattr(owner, []byte("/dir/f"), []byte("user.a"), value[:]); status != StatusOK || required != 3 || string(value[:3]) != "one" {
		t.Fatalf("scoped get = %d %d", required, status)
	}
	if status := namespace.SetXattr(Owner(3), []byte("/dir/f"), []byte("user.a"), []byte("x"), 0); status != StatusPermissionDenied {
		t.Fatalf("read-only set = %d", status)
	}
	// Even with XattrAdmin, a confined read-only session cannot mutate, and
	// an ungranted owner cannot read anything.
	adminReadOnly := readOnly
	adminReadOnly.XattrAdmin = true
	if status := namespace.SetAuthority(Owner(4), adminReadOnly); status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.SetXattr(Owner(4), []byte("/dir/f"), []byte("user.a"), []byte("x"), 0); status != StatusPermissionDenied {
		t.Fatalf("xattr-admin read-only set = %d", status)
	}
	if status := namespace.SetXattr(Owner(4), []byte("/dir/f"), []byte("trusted.t"), []byte("v"), 0); status != StatusPermissionDenied {
		t.Fatalf("xattr-admin read-only trusted set = %d", status)
	}
	// Protection blocks mutation even for an XattrAdmin owner that has the
	// ordinary Read|Write scope to this subtree (scope denial still applies
	// to every owner, so the admin must be granted that scope explicitly).
	admin := Owner(1)
	adminAuthority := readWrite
	adminAuthority.XattrAdmin = true
	if status := namespace.SetAuthority(admin, adminAuthority); status != StatusOK {
		t.Fatal(status)
	}
	_, node, status := namespace.Resolve([]byte("/dir/f"))
	if status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.Protect(backend, node); status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.SetXattr(admin, []byte("/dir/f"), []byte("user.a"), []byte("x"), 0); status != StatusPermissionDenied {
		t.Fatalf("protected user set = %d", status)
	}
	if status := namespace.SetXattr(admin, []byte("/dir/f"), []byte("trusted.t"), []byte("x"), 0); status != StatusPermissionDenied {
		t.Fatalf("protected admin trusted set = %d", status)
	}
	if status := namespace.RemoveXattr(admin, []byte("/dir/f"), []byte("user.a")); status != StatusPermissionDenied {
		t.Fatalf("protected remove = %d", status)
	}
	if required, status := namespace.GetXattr(admin, []byte("/dir/f"), []byte("user.a"), value[:]); status != StatusOK || required != 3 {
		t.Fatalf("protected read = %d %d", required, status)
	}
	namespace.Unprotect()
}

func TestAcceptanceVFSXattrWireRejectsOldVersionAndBadShapes(t *testing.T) {
	valid := Request{Operation: OperationSetXattr, Path: []byte("/f"), Target: []byte("user.a"), Size: 3, XattrData: true, XattrFlags: ramfs.XattrCreate}
	message, ok := EncodeRequest(valid, 5)
	if !ok {
		t.Fatal("valid set encode")
	}
	if message.Version != 20 {
		t.Fatalf("GVF1 version = %d, want 20", message.Version)
	}
	old := message
	old.Version = 19
	if _, ok := DecodeRequest(old); ok {
		t.Fatal("GVF1 version 19 xattr request accepted")
	}
	reserved := message
	reserved.Payload[43] = 1
	if _, ok := DecodeRequest(reserved); ok {
		t.Fatal("nonzero VFS xattr reserved byte accepted")
	}
	bad := []Request{
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.a"), Size: 1},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.a"), Size: 1, XattrData: true, XattrFlags: ramfs.XattrCreate},
		{Operation: OperationListXattr, Path: []byte("/f"), Target: []byte("user.a")},
		{Operation: OperationRemoveXattr, Path: []byte("/f"), Target: []byte("user.a"), Size: 1, XattrData: true},
		{Operation: OperationSetXattr, Path: []byte("/f"), Target: []byte("user.a"), Size: 1, XattrData: true, XattrFlags: 4},
		{Operation: OperationSetXattr, Target: []byte("user.a"), Size: 1, XattrData: true, XattrFlags: ramfs.XattrCreate},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.a\x00b"), Size: 1, XattrData: true},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: make([]byte, ramfs.MaxXattrName+1), Size: 1, XattrData: true},
	}
	for index, request := range bad {
		if _, ok := EncodeRequest(request, 1); ok {
			t.Fatalf("malformed VFS xattr request %d encoded: %+v", index, request)
		}
	}
}
