package vfsservice

import (
	"testing"

	"goos/kernel/ramfs"
	"goos/kernel/vfs"
)

func metadataStamp(seconds int64, nanos uint32) ramfs.Timestamp {
	return ramfs.Timestamp{Seconds: seconds, Nanoseconds: nanos, Available: true}
}

// Metadata uses one authorized path for ordinary mode/time writes and for
// ownership, which needs the separately installed metadata-admin right. The
// same inode is addressed by path and by a live handle across rename.
func TestUnixMetadataAuthorityAndIdentity(t *testing.T) {
	service := startedService(t, installedDevice(t))
	attachWritableExt4(t, service, 1, "/mnt/w")
	writePersistent(t, service, "/mnt/w/meta", "payload")
	const owner, admin vfs.Owner = 91, 92
	ordinary, ok := vfs.RootedAuthority([]byte("/mnt/w"))
	if !ok || service.SetAuthority(owner, ordinary) != vfs.StatusOK {
		t.Fatal("install ordinary metadata session")
	}
	managed := ordinary
	managed.MetadataAdmin = true
	if service.SetAuthority(admin, managed) != vfs.StatusOK {
		t.Fatal("install metadata-admin session")
	}
	path := "/mnt/w/meta"
	before := statPath(service, testSession, path, 0)
	if before.Status != vfs.StatusOK || !before.Unix.Available || before.Unix.UID != 0 || before.Unix.GID != 0 {
		t.Fatalf("initial metadata %+v", before)
	}
	access, modified := metadataStamp(17, 3), metadataStamp(23, 5)
	if reply := service.Dispatch(owner, vfs.MetadataRequest([]byte(path), 0,
		ramfs.MetadataChange{Mask: ramfs.MetadataMode | ramfs.MetadataAccessed | ramfs.MetadataModified,
			Mode: 0o640, Accessed: access, Modified: modified})); reply.Status != vfs.StatusOK {
		t.Fatalf("ordinary mode and times: %v", reply.Status)
	}
	changed := statPath(service, testSession, path, 0)
	if changed.Unix.Mode != ramfs.ModeRegular|0o640 || changed.Unix.Accessed != access || changed.Modified != modified ||
		changed.Unix.Changed == before.Unix.Changed {
		t.Fatalf("stored ordinary metadata %+v", changed)
	}
	opened := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationOpen, Path: []byte(path), Rights: vfs.Write})
	if opened.Status != vfs.StatusOK {
		t.Fatalf("open for handle metadata: %v", opened.Status)
	}
	if reply := service.Dispatch(owner, vfs.MetadataRequest(nil, opened.Handle,
		ramfs.MetadataChange{Mask: ramfs.MetadataMode, Mode: 0o600})); reply.Status != vfs.StatusOK {
		t.Fatalf("ordinary handle mode: %v", reply.Status)
	}
	changed = statPath(service, testSession, path, 0)
	if changed.Unix.Mode != ramfs.ModeRegular|0o600 {
		t.Fatalf("handle mode %o", changed.Unix.Mode)
	}

	owned := ramfs.MetadataChange{Mask: ramfs.MetadataUID | ramfs.MetadataGID, UID: 0x80000001, GID: 0xfffffffe}
	deny(t, service, owner,
		vfs.MetadataRequest([]byte(path), 0, owned),
		vfs.MetadataRequest(nil, opened.Handle, owned),
		vfs.MetadataRequest([]byte(path), 0, ramfs.MetadataChange{Mask: ramfs.MetadataMode | ramfs.MetadataUID, Mode: 0o601, UID: 70000}),
	)
	unchanged := statPath(service, testSession, path, 0)
	if unchanged.Unix.Mode != changed.Unix.Mode || unchanged.Unix.UID != changed.Unix.UID || unchanged.Unix.GID != changed.Unix.GID ||
		unchanged.Unix.Changed != changed.Unix.Changed {
		t.Fatalf("denied ownership or mixed request changed metadata: %+v -> %+v", changed.Unix, unchanged.Unix)
	}

	if reply := service.Dispatch(admin, vfs.MetadataRequest([]byte(path), 0,
		ramfs.MetadataChange{Mask: ramfs.MetadataMode, Mode: 0o6755})); reply.Status != vfs.StatusOK {
		t.Fatalf("admin mode: %v", reply.Status)
	}
	setid := statPath(service, testSession, path, 0)
	if setid.Unix.Mode != ramfs.ModeRegular|0o6755 {
		t.Fatalf("set-id mode %o", setid.Unix.Mode)
	}
	adminPath := service.Dispatch(admin, vfs.MetadataRequest([]byte(path), 0, owned))
	if adminPath.Status != vfs.StatusOK {
		t.Fatalf("admin ownership by path: %v", adminPath.Status)
	}
	afterChown := statPath(service, testSession, path, 0)
	if afterChown.Unix.UID != owned.UID || afterChown.Unix.GID != owned.GID || afterChown.Unix.Mode != ramfs.ModeRegular|0o0755 ||
		afterChown.Unix.Changed == setid.Unix.Changed {
		t.Fatalf("ownership did not store IDs and clear set-id: %+v", afterChown.Unix)
	}

	// A handle names the live object after rename, not the name it used to
	// have. The new file at the old name keeps its own metadata.
	adminOpened := service.Dispatch(admin, vfs.Request{Operation: vfs.OperationOpen, Path: []byte(path), Rights: vfs.Write})
	if adminOpened.Status != vfs.StatusOK {
		t.Fatalf("admin open: %v", adminOpened.Status)
	}
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationRename, Path: []byte(path), Target: []byte("/mnt/w/moved")})
	writePersistent(t, service, "/mnt/w/meta", "replacement")
	if reply := service.Dispatch(admin, vfs.MetadataRequest(nil, adminOpened.Handle,
		ramfs.MetadataChange{Mask: ramfs.MetadataMode, Mode: 0o4750})); reply.Status != vfs.StatusOK {
		t.Fatalf("admin handle mode after rename: %v", reply.Status)
	}
	moved := statPath(service, testSession, "/mnt/w/moved", 0)
	replacement := statPath(service, testSession, "/mnt/w/meta", 0)
	if moved.Unix.Mode != ramfs.ModeRegular|0o4750 || moved.Unix.UID != owned.UID {
		t.Fatalf("live handle changed the wrong inode: %+v", moved.Unix)
	}
	if replacement.Unix.Mode != ramfs.ModeRegular|0o644 || replacement.Unix.UID != 0 {
		t.Fatalf("old name's replacement changed: %+v", replacement.Unix)
	}
	ownedByHandle := ramfs.MetadataChange{Mask: ramfs.MetadataUID | ramfs.MetadataGID, UID: 0xfffffffd, GID: 0x80000002}
	if reply := service.Dispatch(admin, vfs.MetadataRequest(nil, adminOpened.Handle, ownedByHandle)); reply.Status != vfs.StatusOK {
		t.Fatalf("admin handle ownership: %v", reply.Status)
	}
	moved = statPath(service, testSession, "/mnt/w/moved", 0)
	if moved.Unix.UID != ownedByHandle.UID || moved.Unix.GID != ownedByHandle.GID || moved.Unix.Mode != ramfs.ModeRegular|0o0750 {
		t.Fatalf("handle ownership metadata %+v", moved.Unix)
	}
	if replacement = statPath(service, testSession, "/mnt/w/meta", 0); replacement.Unix.UID != 0 || replacement.Unix.GID != 0 {
		t.Fatalf("handle ownership changed old name's replacement: %+v", replacement.Unix)
	}
	// Both omitted fields are a real no-op after resolution and authorization:
	// ctime does not move and the filesystem is not staged for writing.
	beforeNoop := statPath(service, testSession, "/mnt/w/moved", 0)
	if reply := service.Dispatch(admin, vfs.MetadataRequest(nil, adminOpened.Handle, ramfs.MetadataChange{})); reply.Status != vfs.StatusOK {
		t.Fatalf("no-op metadata: %v", reply.Status)
	}
	afterNoop := statPath(service, testSession, "/mnt/w/moved", 0)
	if afterNoop.Unix.Changed != beforeNoop.Unix.Changed || afterNoop.Unix.Mode != beforeNoop.Unix.Mode {
		t.Fatalf("no-op changed metadata: %+v -> %+v", beforeNoop.Unix, afterNoop.Unix)
	}
	if reply := service.Dispatch(admin, vfs.Request{Operation: vfs.OperationClose, Handle: adminOpened.Handle}); reply.Status != vfs.StatusOK {
		t.Fatalf("close admin handle: %v", reply.Status)
	}
}

func TestMetadataAuthorityDoesNotEscapeRootOrProtection(t *testing.T) {
	service := startedService(t, installedDevice(t))
	attachWritableExt4(t, service, 1, "/mnt/w")
	for _, dir := range []string{"/mnt/w/allowed", "/mnt/w/other"} {
		dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(dir)})
	}
	writePersistent(t, service, "/mnt/w/allowed/a", "a")
	writePersistent(t, service, "/mnt/w/other/b", "b")
	const scoped, administrator vfs.Owner = 93, 94
	for _, spec := range []struct {
		owner vfs.Owner
		admin bool
	}{{scoped, false}, {administrator, true}} {
		authority, ok := vfs.RootedAuthority([]byte("/mnt/w/allowed"))
		authority.MetadataAdmin = spec.admin
		if !ok || service.SetAuthority(spec.owner, authority) != vfs.StatusOK {
			t.Fatal("install scoped metadata session")
		}
	}
	owned := ramfs.MetadataChange{Mask: ramfs.MetadataUID, UID: 1001}
	deny(t, service, scoped,
		vfs.MetadataRequest([]byte("/mnt/w/other/b"), 0, owned),
		vfs.MetadataRequest([]byte("/mnt/w/other/b"), 0, ramfs.MetadataChange{Mask: ramfs.MetadataMode, Mode: 0o600}),
	)
	deny(t, service, administrator, vfs.MetadataRequest([]byte("/mnt/w/other/b"), 0, owned))
	// The protection of the installed system is checked before backend
	// support: metadata-admin does not widen it.
	deny(t, service, administrator,
		vfs.MetadataRequest([]byte("/persist/system/bin/ls"), 0, ramfs.MetadataChange{Mask: ramfs.MetadataMode, Mode: 0o644}),
		vfs.MetadataRequest([]byte("/persist/system/bin/ls"), 0, owned),
	)
	if got := statPath(service, testSession, "/mnt/w/other/b", 0); got.Unix.Mode != ramfs.ModeRegular|0o644 || got.Unix.UID != 0 {
		t.Fatalf("scoped or protected denial changed metadata: %+v", got.Unix)
	}
}

func TestDirectoryHandleFollowsRenameAndReplacement(t *testing.T) {
	service := startedService(t, installedDevice(t))
	attachWritableExt4(t, service, 1, "/mnt/w")
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/mnt/w/dirs")})
	const owner vfs.Owner = 97
	authority, ok := vfs.RootedAuthority([]byte("/mnt/w/dirs"))
	if !ok || service.SetAuthority(owner, authority) != vfs.StatusOK ||
		service.SetIdentity(owner, vfs.SessionIdentity{AccountID: 97, UID: 70000, PrimaryGID: 80000, Epoch: [16]byte{97}}) != vfs.StatusOK {
		t.Fatal("install directory metadata session")
	}
	oldPath, newPath := "/mnt/w/dirs/replaced", "/mnt/w/dirs/original"
	if reply := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(oldPath), Mode: 0o750, ModeSet: true}); reply.Status != vfs.StatusOK {
		t.Fatalf("create original directory: %v", reply.Status)
	}
	opened := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationOpen, Path: []byte(oldPath), Rights: vfs.Read,
		OpenFlags: vfs.OpenDirectory | vfs.OpenDirectoryHandle})
	if opened.Status != vfs.StatusOK || opened.Kind != ramfs.KindDirectory || opened.Handle == 0 {
		t.Fatalf("open live directory: %+v", opened)
	}
	renamed := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationRename, Path: []byte(oldPath), Target: []byte(newPath)})
	if renamed.Status != vfs.StatusOK {
		t.Fatalf("rename open directory: %v", renamed.Status)
	}
	if reply := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(oldPath), Mode: 0o755, ModeSet: true}); reply.Status != vfs.StatusOK {
		t.Fatalf("create replacement directory: %v", reply.Status)
	}
	access, modified := metadataStamp(111, 222), metadataStamp(333, 444)
	change := ramfs.MetadataChange{Mask: ramfs.MetadataMode | ramfs.MetadataAccessed | ramfs.MetadataModified,
		Mode: 0o701, Accessed: access, Modified: modified}
	if reply := service.Dispatch(owner, vfs.MetadataRequest(nil, opened.Handle, change)); reply.Status != vfs.StatusOK {
		t.Fatalf("metadata through live directory handle: %v", reply.Status)
	}
	moved := statPath(service, testSession, newPath, 0)
	replacement := statPath(service, testSession, oldPath, 0)
	if moved.Unix.Mode != ramfs.ModeDirectory|0o701 || moved.Unix.Accessed != access || moved.Modified != modified ||
		moved.Unix.UID != 70000 || moved.Unix.GID != 80000 {
		t.Fatalf("moved directory metadata: %+v", moved)
	}
	if replacement.Unix.Mode != ramfs.ModeDirectory|0o755 || replacement.Modified == modified {
		t.Fatalf("directory replacement changed: %+v", replacement)
	}
	openedStat := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationStat, Handle: opened.Handle})
	if openedStat.Status != vfs.StatusOK || openedStat.Node != moved.Node || openedStat.Unix.Mode != ramfs.ModeDirectory|0o701 {
		t.Fatalf("stat through directory handle: %+v", openedStat)
	}
	if reply := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationClose, Handle: opened.Handle}); reply.Status != vfs.StatusOK {
		t.Fatalf("close directory handle: %v", reply.Status)
	}
}

func TestDirectoryHandleWorksOnRemoteFAT32(t *testing.T) {
	service := startedService(t, testFAT32Device())
	root := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/persist"),
		Rights: vfs.Read, OpenFlags: vfs.OpenDirectory | vfs.OpenTrailingSlash | vfs.OpenDirectoryHandle})
	if root.Status != vfs.StatusOK || root.Kind != ramfs.KindDirectory || root.Handle == 0 {
		t.Fatalf("open FAT32 root directory handle: %+v", root)
	}
	if byHandle := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationStat, Handle: root.Handle}); byHandle.Status != vfs.StatusOK || byHandle.Kind != ramfs.KindDirectory {
		t.Fatalf("stat FAT32 root directory handle: %+v", byHandle)
	}
	if reply := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationClose, Handle: root.Handle}); reply.Status != vfs.StatusOK {
		t.Fatalf("close FAT32 root directory handle: %v", reply.Status)
	}
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/persist/fatdir")})
	opened := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/persist/fatdir"),
		Rights: vfs.Read, OpenFlags: vfs.OpenDirectory | vfs.OpenDirectoryHandle})
	if opened.Status != vfs.StatusOK || opened.Kind != ramfs.KindDirectory || opened.Handle == 0 {
		t.Fatalf("open FAT32 directory handle: %+v", opened)
	}
	stamp := metadataStamp(1_000_000_000, 0)
	if reply := service.Dispatch(testSession, vfs.MetadataRequest(nil, opened.Handle,
		ramfs.MetadataChange{Mask: ramfs.MetadataModified, Modified: stamp})); reply.Status != vfs.StatusOK {
		t.Fatalf("FAT32 directory handle metadata: %v", reply.Status)
	}
	if got := statPath(service, testSession, "/persist/fatdir", 0); got.Modified != stamp {
		t.Fatalf("FAT32 directory modified: %+v", got.Modified)
	}
	if byHandle := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationStat, Handle: opened.Handle}); byHandle.Status != vfs.StatusOK || byHandle.Kind != ramfs.KindDirectory {
		t.Fatalf("stat FAT32 directory handle: %+v", byHandle)
	}
	if reply := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationClose, Handle: opened.Handle}); reply.Status != vfs.StatusOK {
		t.Fatalf("close FAT32 directory handle: %v", reply.Status)
	}
}

// A directory handled opened before a native rename resolves relative
// metadata from the live directory node. The replacement at the old path is
// a different inode and keeps its metadata.
func TestRelativeMetadataUsesLiveDirectoryHandleAfterNativeRename(t *testing.T) {
	service := startedService(t, installedDevice(t))
	attachWritableExt4(t, service, 1, "/mnt/w")
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/mnt/w/original")})
	writePersistent(t, service, "/mnt/w/original/child", "original")
	opened := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/mnt/w/original"),
		Rights: vfs.Read, OpenFlags: vfs.OpenDirectory | vfs.OpenDirectoryHandle})
	if opened.Status != vfs.StatusOK || opened.Handle == 0 || opened.Kind != ramfs.KindDirectory {
		t.Fatalf("open live directory: %+v", opened)
	}
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationRename,
		Path: []byte("/mnt/w/original"), Target: []byte("/mnt/w/renamed")})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/mnt/w/original")})
	writePersistent(t, service, "/mnt/w/original/child", "replacement")
	access, modified := metadataStamp(1000, 123456789), metadataStamp(2000, 987654321)
	change := ramfs.MetadataChange{Mask: ramfs.MetadataMode | ramfs.MetadataAccessed | ramfs.MetadataModified,
		Mode: 0o640, Accessed: access, Modified: modified}
	if reply := service.Dispatch(testSession, vfs.MetadataRequest([]byte("child"), opened.Handle, change)); reply.Status != vfs.StatusOK {
		t.Fatalf("relative metadata through live directory: %v", reply.Status)
	}
	original := statPath(service, testSession, "/mnt/w/renamed/child", 0)
	if original.Status != vfs.StatusOK || original.Unix.Mode != ramfs.ModeRegular|0o640 ||
		original.Unix.Accessed != access || original.Modified != modified {
		t.Fatalf("original child metadata: %+v", original)
	}
	replacement := statPath(service, testSession, "/mnt/w/original/child", 0)
	if replacement.Status != vfs.StatusOK || replacement.Unix.Mode != ramfs.ModeRegular|0o644 ||
		replacement.Unix.Accessed == access || replacement.Modified == modified {
		t.Fatalf("replacement child changed: %+v", replacement)
	}
	owned := ramfs.MetadataChange{Mask: ramfs.MetadataUID, UID: 4000000000}
	if reply := service.Dispatch(testSession, vfs.MetadataRequest([]byte("child"), opened.Handle, owned)); reply.Status != vfs.StatusPermissionDenied {
		t.Fatalf("relative ownership without metadata-admin: %v", reply.Status)
	}
	if got := statPath(service, testSession, "/mnt/w/renamed/child", 0); got.Unix.UID != original.Unix.UID {
		t.Fatalf("denied relative ownership changed uid: %+v", got.Unix)
	}
	if reply := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationClose, Handle: opened.Handle}); reply.Status != vfs.StatusOK {
		t.Fatalf("close directory handle: %v", reply.Status)
	}
}
