package vfs

import (
	"bytes"
	"goos/kernel/ramfs"
	"testing"
)

type xattrTestBackend struct {
	*ramfs.FileSystem
	entries map[ramfs.NodeID]map[string][]byte
	mutated int
}

func newXattrTestBackend() *xattrTestBackend {
	fs := &ramfs.FileSystem{}
	fs.Init()
	return &xattrTestBackend{FileSystem: fs, entries: make(map[ramfs.NodeID]map[string][]byte)}
}

func (backend *xattrTestBackend) GetXattr(id ramfs.NodeID, name []byte, target []byte) (int, ramfs.Status) {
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

func (backend *xattrTestBackend) ListXattr(id ramfs.NodeID, target []byte) (int, ramfs.Status) {
	total := 0
	for name := range backend.entries[id] {
		total += len(name) + 1
	}
	if total > len(target) {
		return total, ramfs.StatusOK
	}
	used := 0
	for name := range backend.entries[id] {
		used += copy(target[used:], name)
		target[used] = 0
		used++
	}
	return used, ramfs.StatusOK
}

func (backend *xattrTestBackend) SetXattr(id ramfs.NodeID, name []byte, value []byte, flags ramfs.XattrFlags) ramfs.Status {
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
	backend.mutated++
	return ramfs.StatusOK
}

func (backend *xattrTestBackend) RemoveXattr(id ramfs.NodeID, name []byte) ramfs.Status {
	if _, ok := backend.entries[id][string(name)]; !ok {
		return ramfs.StatusNoAttr
	}
	delete(backend.entries[id], string(name))
	backend.mutated++
	return ramfs.StatusOK
}

func xattrNamespaceForTest(t *testing.T) (*Namespace, *xattrTestBackend) {
	t.Helper()
	backend := newXattrTestBackend()
	namespace := &Namespace{}
	if status := namespace.Mount([]byte("/"), backend, backend.Root()); status != StatusOK {
		t.Fatalf("mount: %d", status)
	}
	return namespace, backend
}

func TestXattrAuthorityControlRoundTrip(t *testing.T) {
	authority := Authority{Confined: true, MetadataAdmin: true, XattrAdmin: true}
	authority.Grants[0] = Read | Write
	message, ok := AddSessionWithAuthorityRequest(7, authority, 9)
	if !ok {
		t.Fatal("encode")
	}
	if message.Version != 15 {
		t.Fatalf("GVFSCTL1 version = %d", message.Version)
	}
	endpoint, decoded, _, ok := DecodeAddSessionAuthority(message)
	if !ok || endpoint != 7 || decoded != authority {
		t.Fatalf("decode = %+v", decoded)
	}
	old := message
	old.Version = 14
	if _, _, _, ok := DecodeAddSessionAuthority(old); ok {
		t.Fatal("version 14 accepted")
	}
	for _, bit := range []byte{1 << 5, 1 << 6, 1 << 7} {
		reserved := message
		reserved.Payload[1] |= bit
		if _, _, _, ok := DecodeAddSessionAuthority(reserved); ok {
			t.Fatalf("reserved flag %#x accepted", bit)
		}
	}
	// XattrAdmin and MetadataAdmin are independent bits.
	onlyXattr := Authority{XattrAdmin: true}
	message, ok = AddSessionWithAuthorityRequest(7, onlyXattr, 9)
	if !ok {
		t.Fatal("encode xattr only")
	}
	if _, decoded, _, ok := DecodeAddSessionAuthority(message); !ok || decoded != onlyXattr || decoded.MetadataAdmin || !decoded.XattrAdmin {
		t.Fatalf("xattr only = %+v ok=%v", decoded, ok)
	}
}

func TestXattrRequestRoundTrip(t *testing.T) {
	cases := []Request{
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.test"), Size: 5, XattrData: true},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.test"), Rights: NoFollow},
		{Operation: OperationListXattr, Path: []byte("/f"), Size: 64, XattrData: true},
		{Operation: OperationSetXattr, Path: []byte("/f"), Target: []byte("user.test"), Size: 3, XattrData: true, XattrFlags: ramfs.XattrCreate},
		{Operation: OperationSetXattr, Path: []byte("/f"), Target: []byte("user.both"), Size: 2, XattrData: true, XattrFlags: ramfs.XattrCreate | ramfs.XattrReplace},
		{Operation: OperationRemoveXattr, Path: []byte("/f"), Target: []byte("user.test")},
		{Operation: OperationSetXattr, Handle: 9, Target: []byte("trusted.test"), XattrData: true, Size: 4, XattrFlags: ramfs.XattrReplace},
	}
	for _, original := range cases {
		message, ok := EncodeRequest(original, 1)
		if !ok {
			t.Fatalf("%+v: encode refused", original)
		}
		decoded, ok := DecodeRequest(message)
		if !ok {
			t.Fatalf("%+v: decode refused", original)
		}
		if decoded.Operation != original.Operation || decoded.Size != original.Size || decoded.XattrFlags != original.XattrFlags ||
			decoded.XattrData != original.XattrData || decoded.Handle != original.Handle || !bytes.Equal(decoded.Path, original.Path) || !bytes.Equal(decoded.Target, original.Target) {
			t.Fatalf("decoded %+v from %+v", decoded, original)
		}
	}
	// A long name cannot fit an inline handle-form request: it travels in the
	// path object as the target, with the value object second.
	name := make([]byte, ramfs.MaxXattrName)
	for index := range name {
		name[index] = 'a'
	}
	copy(name, "user.")
	long := Request{Operation: OperationGetXattr, Handle: 4, Target: name, Size: 4, XattrData: true, PathsAttached: true}
	if long.AttachedCount() != 2 {
		t.Fatalf("attached count %d", long.AttachedCount())
	}
	message, ok := EncodeRequest(long, 1)
	if !ok {
		t.Fatal("attached encode refused")
	}
	decoded, ok := DecodeRequest(message)
	if !ok || !decoded.PathsAttached || len(decoded.Target) != 0 || decoded.AttachedCount() != 2 {
		t.Fatalf("attached decode %+v ok=%v", decoded, ok)
	}
	object := append(append([]byte(nil), name...), make([]byte, 64)...)
	var path, target [MaxPath]byte
	if !decoded.TakePaths(object, &path, &target) || len(decoded.Path) != 0 || !bytes.Equal(decoded.Target, name) {
		t.Fatal("take attached target")
	}
	if !decoded.Valid() {
		t.Fatal("attached request invalid after taking its target")
	}
	// A target taken from the attached object is validated again before use.
	badObject := append([]byte(nil), name...)
	badObject[0] = 0
	decoded.TakePaths(append(badObject, make([]byte, 64)...), &path, &target)
	if decoded.Valid() {
		t.Fatal("attached NUL name accepted after taking it")
	}
	// The previous version is refused.
	old := message
	old.Version = 19
	if _, ok := DecodeRequest(old); ok {
		t.Fatal("GVF1 v19 accepted")
	}
	// Reserved header bytes must be zero.
	reserved := message
	reserved.Payload[43] = 1
	if _, ok := DecodeRequest(reserved); ok {
		t.Fatal("nonzero reserved header byte accepted")
	}
}

func TestXattrRequestValidation(t *testing.T) {
	bad := []Request{
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.x"), XattrData: true},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.x"), Size: 1},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.x"), Size: ramfs.MaxXattrValue + 1, XattrData: true},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.x"), Size: 1, XattrData: true, XattrFlags: ramfs.XattrCreate},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: make([]byte, ramfs.MaxXattrName+1), XattrData: true, Size: 1},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.a\x00b"), XattrData: true, Size: 1},
		{Operation: OperationListXattr, Path: []byte("/f"), Target: []byte("user.x")},
		{Operation: OperationSetXattr, Path: []byte("/f"), Target: []byte("user.x"), XattrFlags: 4},
		{Operation: OperationRemoveXattr, Path: []byte("/f"), Target: []byte("user.x"), XattrFlags: ramfs.XattrCreate},
		{Operation: OperationRemoveXattr, Path: []byte("/f"), Target: []byte("user.x"), Size: 1, XattrData: true},
		{Operation: OperationGetXattr, Target: []byte("user.x")},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.x"), Size: 2, XattrData: true, Offset: 1},
		{Operation: OperationGetXattr, Path: []byte("/f"), Target: []byte("user.x"), XattrFlags: ramfs.XattrCreate},
		{Operation: OperationStat, Path: []byte("/f"), XattrFlags: ramfs.XattrCreate},
		{Operation: OperationStat, Path: []byte("/f"), XattrData: true},
	}
	for index, request := range bad {
		if _, ok := EncodeRequest(request, 1); ok {
			t.Fatalf("bad request %d encoded: %+v", index, request)
		}
	}
	// Hand-crafted malformed messages: XattrData flag on a non-xattr request,
	// old version, nonzero flags on List.
	message, _ := EncodeRequest(Request{Operation: OperationStat, Path: []byte("/f")}, 1)
	message.Payload[28] |= byte(flagXattrData)
	if _, ok := DecodeRequest(message); ok {
		t.Fatal("xattr data flag on stat accepted")
	}
}

func TestXattrNamespacePolicy(t *testing.T) {
	namespace, backend := xattrNamespaceForTest(t)
	owner := Owner(1)
	for _, path := range []string{"/f", "/dir"} {
		directory := path == "/dir"
		if status := namespace.CreateAs(owner, []byte(path), directory, 0o644); status != StatusOK {
			t.Fatalf("create %s: %d", path, status)
		}
	}
	// Ordinary user namespace lifecycle, including empty values and short
	// buffers.
	if _, status := namespace.GetXattr(owner, []byte("/f"), []byte("user.missing"), nil); status != StatusNoAttr {
		t.Fatalf("missing get = %d", status)
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("user.a"), []byte("value"), 0); status != StatusOK {
		t.Fatalf("set = %d", status)
	}
	var small [2]byte
	required, status := namespace.GetXattr(owner, []byte("/f"), []byte("user.a"), small[:])
	if status != StatusOK || required != 5 || small[0] != 0 || small[1] != 0 {
		t.Fatalf("short get = %d %d %v", required, status, small)
	}
	var full [8]byte
	required, status = namespace.GetXattr(owner, []byte("/f"), []byte("user.a"), full[:])
	if status != StatusOK || required != 5 || string(full[:5]) != "value" {
		t.Fatalf("get = %d %d %q", required, status, full[:5])
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("user.a"), []byte("value"), ramfs.XattrCreate); status != StatusAlreadyExists {
		t.Fatalf("create existing = %d", status)
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("user.b"), []byte("value"), ramfs.XattrReplace); status != StatusNoAttr {
		t.Fatalf("replace missing = %d", status)
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("user.a"), []byte("value"), ramfs.XattrCreate|ramfs.XattrReplace); status != StatusAlreadyExists {
		t.Fatalf("create+replace existing = %d", status)
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("user.both"), []byte("value"), ramfs.XattrCreate|ramfs.XattrReplace); status != StatusNoAttr {
		t.Fatalf("create+replace missing = %d", status)
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("user.empty"), []byte{}, ramfs.XattrCreate); status != StatusOK {
		t.Fatalf("set empty = %d", status)
	}
	required, status = namespace.GetXattr(owner, []byte("/f"), []byte("user.empty"), nil)
	if status != StatusOK || required != 0 {
		t.Fatalf("empty value = %d %d", required, status)
	}
	// Privileged namespaces need XattrAdmin and are hidden without it.
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("trusted.k"), []byte("v"), 0); status != StatusPermissionDenied {
		t.Fatalf("trusted without admin = %d", status)
	}
	if status := namespace.SetAuthority(owner, Authority{MetadataAdmin: true}); status != StatusOK {
		t.Fatal("metadata authority")
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("trusted.k"), []byte("v"), 0); status != StatusPermissionDenied {
		t.Fatalf("trusted with metadata admin only = %d", status)
	}
	if status := namespace.SetAuthority(owner, Authority{XattrAdmin: true}); status != StatusOK {
		t.Fatal("xattr authority")
	}
	for _, name := range []string{"trusted.k", "security.k", "system.k", "system.posix_acl_access", "system.richacl"} {
		if status := namespace.SetXattr(owner, []byte("/f"), []byte(name), []byte("acl-bytes"), 0); status != StatusOK {
			t.Fatalf("privileged set %s = %d", name, status)
		}
	}
	var list [512]byte
	required, status = namespace.ListXattr(owner, []byte("/f"), list[:])
	if status != StatusOK || required <= 0 || list[required-1] != 0 {
		t.Fatalf("list admin = %d %d %q", required, status, list[:required])
	}
	if !bytes.Contains(list[:required], []byte("trusted.k\x00")) || !bytes.Contains(list[:required], []byte("system.richacl\x00")) {
		t.Fatalf("privileged list missing: %q", list[:required])
	}
	// Back to an ordinary session: privileged names hidden and refused, but
	// still stored for the administrator.
	if status := namespace.SetAuthority(owner, Authority{}); status != StatusOK {
		t.Fatal("ordinary authority")
	}
	required, status = namespace.ListXattr(owner, []byte("/f"), list[:])
	if status != StatusOK || bytes.Contains(list[:required], []byte("trusted.k")) || bytes.Contains(list[:required], []byte("security.k")) {
		t.Fatalf("ordinary list = %d %d %q", required, status, list[:required])
	}
	if !bytes.Contains(list[:required], []byte("user.a\x00")) {
		t.Fatalf("ordinary list missing user attr: %q", list[:required])
	}
	if _, status := namespace.GetXattr(owner, []byte("/f"), []byte("trusted.k"), full[:]); status != StatusPermissionDenied {
		t.Fatalf("trusted get without admin = %d", status)
	}
	if status := namespace.RemoveXattr(owner, []byte("/f"), []byte("security.k")); status != StatusPermissionDenied {
		t.Fatalf("security remove without admin = %d", status)
	}
	// Unknown, malformed and too-long names are refused without mutation.
	before := backend.mutated
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("other.x"), []byte("v"), 0); status != StatusUnsupported {
		t.Fatalf("unknown namespace = %d", status)
	}
	if status := namespace.SetXattr(owner, []byte("/f"), []byte("user."), []byte("v"), 0); status != StatusInvalidArgument {
		t.Fatalf("empty suffix = %d", status)
	}
	long := make([]byte, ramfs.MaxXattrName+1)
	copy(long, "user.")
	if status := namespace.SetXattr(owner, []byte("/f"), long, []byte("v"), 0); status != StatusNameTooLong {
		t.Fatalf("long name = %d", status)
	}
	if backend.mutated != before {
		t.Fatal("refused mutation reached the backend")
	}
	if status := namespace.RemoveXattr(owner, []byte("/f"), []byte("user.missing")); status != StatusNoAttr {
		t.Fatalf("remove missing = %d", status)
	}
	if status := namespace.RemoveXattr(owner, []byte("/f"), []byte("user.a")); status != StatusOK {
		t.Fatalf("remove = %d", status)
	}
}

func TestXattrUserNamespaceOnLinksAndProtection(t *testing.T) {
	namespace, backend := xattrNamespaceForTest(t)
	owner := Owner(1)
	if status := namespace.CreateAs(owner, []byte("/target"), false, 0o644); status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.SymlinkAs(owner, []byte("/link"), []byte("/target")); status != StatusOK {
		t.Fatalf("symlink = %d", status)
	}
	if status := namespace.SetXattr(owner, []byte("/target"), []byte("user.a"), []byte("v"), 0); status != StatusOK {
		t.Fatal(status)
	}
	_, linkNode, status := namespace.Resolve([]byte("/link"))
	if status != StatusOK {
		t.Fatal(status)
	}
	backend.entries[linkNode] = map[string][]byte{"user.a": []byte("hidden")}
	// The symlink itself, without expansion, follows Linux's user namespace
	// handler rules.
	if _, status := namespace.GetXattr(owner, []byte("/link"), []byte("user.a"), nil); status != StatusNoAttr {
		t.Fatalf("link get = %d", status)
	}
	var list [64]byte
	if required, status := namespace.ListXattr(owner, []byte("/link"), list[:]); status != StatusOK || required != 0 {
		t.Fatalf("link list = %d %d", required, status)
	}
	if status := namespace.SetXattr(owner, []byte("/link"), []byte("user.a"), []byte("v"), 0); status != StatusPermissionDenied {
		t.Fatalf("link set = %d", status)
	}
	if status := namespace.RemoveXattr(owner, []byte("/link"), []byte("user.a")); status != StatusPermissionDenied {
		t.Fatalf("link remove = %d", status)
	}
	// Protected nodes still allow reads, never mutations.
	_, node, status := namespace.Resolve([]byte("/target"))
	if status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.Protect(backend, node); status != StatusOK {
		t.Fatalf("protect = %d", status)
	}
	var value [8]byte
	if required, status := namespace.GetXattr(owner, []byte("/target"), []byte("user.a"), value[:]); status != StatusOK || required != 1 {
		t.Fatalf("protected get = %d %d", required, status)
	}
	before := backend.mutated
	if status := namespace.SetXattr(owner, []byte("/target"), []byte("user.a"), []byte("x"), 0); status != StatusPermissionDenied {
		t.Fatalf("protected set = %d", status)
	}
	if status := namespace.RemoveXattr(owner, []byte("/target"), []byte("user.a")); status != StatusPermissionDenied {
		t.Fatalf("protected remove = %d", status)
	}
	if backend.mutated != before {
		t.Fatal("protected mutation reached backend")
	}
	namespace.Unprotect()
	// A pinned executable allows reads and refuses mutations as well.
	if status := namespace.SetXattr(owner, []byte("/target"), []byte("user.a"), []byte("x"), 0); status != StatusOK {
		t.Fatalf("unprotected set = %d", status)
	}
	file, status := namespace.Open(owner, []byte("/target"), Read)
	if status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.PrepareExecutable(owner, file); status != StatusOK {
		t.Fatalf("prepare = %d", status)
	}
	if required, status := namespace.GetXattr(owner, []byte("/target"), []byte("user.a"), value[:]); status != StatusOK || required != 1 {
		t.Fatalf("pinned get = %d %d", required, status)
	}
	if status := namespace.SetXattr(owner, []byte("/target"), []byte("user.a"), []byte("y"), 0); status != StatusPermissionDenied {
		t.Fatalf("pinned set = %d", status)
	}
	if status := namespace.RemoveXattr(owner, []byte("/target"), []byte("user.a")); status != StatusPermissionDenied {
		t.Fatalf("pinned remove = %d", status)
	}
	namespace.Close(owner, file)
}

func TestXattrOpenAndAtAndScopes(t *testing.T) {
	namespace, _ := xattrNamespaceForTest(t)
	owner := Owner(1)
	for _, path := range []string{"/dir", "/dir/f", "/dir/g"} {
		directory := path == "/dir"
		if status := namespace.CreateAs(owner, []byte(path), directory, 0o644); status != StatusOK {
			t.Fatalf("create %s: %d", path, status)
		}
	}
	if status := namespace.SetXattr(owner, []byte("/dir/f"), []byte("user.a"), []byte("one"), 0); status != StatusOK {
		t.Fatal(status)
	}
	// A live handle follows the object across a rename and refuses after close.
	file, status := namespace.Open(owner, []byte("/dir/f"), Read|Write)
	if status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.Rename([]byte("/dir/f"), []byte("/dir/renamed")); status != StatusOK {
		t.Fatal(status)
	}
	var value [8]byte
	required, status := namespace.GetXattrOpen(owner, file, []byte("user.a"), value[:])
	if status != StatusOK || required != 3 || string(value[:3]) != "one" {
		t.Fatalf("open get = %d %d %q", required, status, value[:3])
	}
	if status := namespace.SetXattrOpen(owner, file, []byte("user.a"), []byte("two"), ramfs.XattrReplace); status != StatusOK {
		t.Fatalf("open set = %d", status)
	}
	if status := namespace.RemoveXattrOpen(owner, file, []byte("user.missing")); status != StatusNoAttr {
		t.Fatalf("open remove missing = %d", status)
	}
	// Relative dirfd-style form walks from the live directory handle.
	dir, _, status := namespace.OpenIntentMode(owner, []byte("/dir"), Read, OpenDirectoryHandle, 0)
	if status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.SetXattrAt(owner, dir, []byte("renamed"), []byte("user.b"), []byte("v"), 0, false); status != StatusOK {
		t.Fatalf("at set = %d", status)
	}
	if required, status := namespace.GetXattrAt(owner, dir, []byte("renamed"), []byte("user.b"), value[:], false); status != StatusOK || required != 1 {
		t.Fatalf("at get = %d %d", required, status)
	}
	if status := namespace.SetXattrAt(owner, dir, []byte("../renamed"), []byte("user.b"), []byte("v"), 0, false); status != StatusInvalidArgument {
		t.Fatalf("at parent = %d", status)
	}
	if status := namespace.SetXattrAt(owner, dir, []byte("/dir/renamed"), []byte("user.b"), []byte("v"), 0, false); status != StatusInvalidArgument {
		t.Fatalf("at absolute = %d", status)
	}
	if status := namespace.RemoveXattrOpen(owner, file, []byte("user.a")); status != StatusOK {
		t.Fatalf("open remove = %d", status)
	}
	namespace.Close(owner, file)
	if _, status := namespace.GetXattrOpen(owner, file, []byte("user.b"), value[:]); status != StatusNotFound {
		t.Fatalf("closed handle = %d", status)
	}
	namespace.Close(owner, dir)
	// Scopes: a confined session gets only the slot rights it was granted.
	if status := namespace.InstallScope(0, []byte("/dir"), true, Read|Write); status != StatusOK {
		t.Fatal("scope")
	}
	confined := Authority{Confined: true}
	confined.Grants[0] = Read | Write
	if status := namespace.SetAuthority(Owner(2), confined); status != StatusOK {
		t.Fatal("authority")
	}
	confined.Grants[0] = Read
	if status := namespace.SetAuthority(Owner(3), confined); status != StatusOK {
		t.Fatal("read authority")
	}
	if status := namespace.SetAuthority(Owner(4), Authority{Confined: true}); status != StatusOK {
		t.Fatal("empty confined authority")
	}
	if required, status := namespace.GetXattr(Owner(2), []byte("/dir/renamed"), []byte("user.b"), value[:]); status != StatusOK || required != 1 {
		t.Fatalf("scoped get = %d %d", required, status)
	}
	if status := namespace.SetXattr(Owner(3), []byte("/dir/renamed"), []byte("user.b"), []byte("x"), 0); status != StatusPermissionDenied {
		t.Fatalf("read-only set = %d", status)
	}
	if _, status := namespace.GetXattr(Owner(4), []byte("/dir/renamed"), []byte("user.b"), value[:]); status != StatusPermissionDenied {
		t.Fatalf("ungranted get = %d", status)
	}
}

func TestXattrUnsupportedBackend(t *testing.T) {
	namespace, fs := mountedNamespace(t)
	owner := Owner(1)
	if status := namespace.CreateAs(owner, []byte("/d"), true, 0o755); status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.CreateAs(owner, []byte("/d/f"), false, 0o644); status != StatusOK {
		t.Fatal(status)
	}
	path := []byte("/d/f")
	// A backend without XattrBackend answers Unsupported for user.* and for
	// every privileged name, before authority, scope or protection is asked.
	for _, name := range []string{"user.a", "trusted.a", "security.a", "system.a", "system.posix_acl_access", "system.richacl"} {
		if _, status := namespace.GetXattr(owner, path, []byte(name), nil); status != StatusUnsupported {
			t.Fatalf("%s get = %d", name, status)
		}
		if status := namespace.SetXattr(owner, path, []byte(name), []byte("v"), 0); status != StatusUnsupported {
			t.Fatalf("%s set = %d", name, status)
		}
		if status := namespace.RemoveXattr(owner, path, []byte(name)); status != StatusUnsupported {
			t.Fatalf("%s remove = %d", name, status)
		}
	}
	if _, status := namespace.ListXattr(owner, path, nil); status != StatusUnsupported {
		t.Fatalf("list = %d", status)
	}
	// Name validation runs first, even on a backend with no xattr support.
	if status := namespace.SetXattr(owner, path, []byte("user."), []byte("v"), 0); status != StatusInvalidArgument {
		t.Fatalf("malformed name = %d", status)
	}
	long := make([]byte, ramfs.MaxXattrName+1)
	copy(long, "user.")
	if status := namespace.SetXattr(owner, path, long, []byte("v"), 0); status != StatusNameTooLong {
		t.Fatalf("long name = %d", status)
	}
	// A pinned executable is refused for mutations on a supporting backend;
	// on an unsupported backend the method is still Unsupported first. Open
	// before installing the scope, whose denied mask limits later opens.
	file, status := namespace.Open(owner, path, Read)
	if status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.PrepareExecutable(owner, file); status != StatusOK {
		t.Fatalf("prepare = %d", status)
	}
	if status := namespace.SetXattr(owner, path, []byte("user.a"), []byte("v"), 0); status != StatusUnsupported {
		t.Fatalf("pinned set = %d", status)
	}
	namespace.Close(owner, file)
	// Backend support is checked before scope denial: a confined owner with no
	// scope grant still learns that the method is unsupported, not denied.
	if status := namespace.InstallScope(0, []byte("/d"), true, Read|Write); status != StatusOK {
		t.Fatalf("scope = %d", status)
	}
	if status := namespace.SetAuthority(Owner(2), Authority{Confined: true}); status != StatusOK {
		t.Fatalf("authority = %d", status)
	}
	if _, status := namespace.GetXattr(Owner(2), path, []byte("user.a"), nil); status != StatusUnsupported {
		t.Fatalf("ungranted get = %d", status)
	}
	if status := namespace.SetXattr(Owner(2), path, []byte("trusted.a"), []byte("v"), 0); status != StatusUnsupported {
		t.Fatalf("ungranted privileged set = %d", status)
	}
	// Backend support is checked before protection too: a protected node on
	// a backend that cannot hold xattrs reports Unsupported.
	_, node, status := namespace.Resolve(path)
	if status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.Protect(fs, node); status != StatusOK {
		t.Fatalf("protect = %d", status)
	}
	if status := namespace.SetXattr(owner, path, []byte("user.a"), []byte("v"), 0); status != StatusUnsupported {
		t.Fatalf("protected set = %d", status)
	}
	if status := namespace.RemoveXattr(owner, path, []byte("trusted.a")); status != StatusUnsupported {
		t.Fatalf("protected remove = %d", status)
	}
	namespace.Unprotect()
	// Map status completeness: every sentinel status has its VFS value.
	if mapStatus(ramfs.StatusNoAttr) != StatusNoAttr || mapStatus(ramfs.StatusNoSpace) != StatusNoSpace ||
		mapStatus(ramfs.StatusAlreadyExists) != StatusAlreadyExists || mapStatus(ramfs.StatusCorrupt) != StatusCorrupt {
		t.Fatal("mapStatus incomplete")
	}
}
