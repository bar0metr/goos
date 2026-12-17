package vfsservice

import (
	"testing"

	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"goos/userspace/ext4"
	"goos/userspace/ext4vol"
	"goos/userspace/fsproto"
)

type writableMemoryDevice struct{ memoryDevice }

func (device *writableMemoryDevice) WriteAt(offset uint64, data []byte) bool {
	if offset+uint64(len(data)) > uint64(len(device.data)) {
		return false
	}
	copy(device.data[offset:], data)
	return true
}

func attachWritableExt4(t *testing.T, service *Service, slot uint8, path string) (*ext4Service, *writableMemoryDevice) {
	t.Helper()
	device := &writableMemoryDevice{memoryDevice: *ext4Image(t, "canonical")}
	instance := &ext4Service{cache: make([]byte, fsproto.CacheSize)}
	stamp := uint32(0)
	clock := func() ext4.Timestamp { stamp++; return ext4.Timestamp{Seconds: 1800000000, Nanos: stamp} }
	if !instance.volume.MountWritable(device, clock) {
		t.Fatalf("writable mount: %s", instance.volume.Refusal())
	}
	if status := service.AttachVolume(slot, instance, instance.cache, []byte(path)); status != vfs.StatusOK {
		t.Fatalf("attach: %v", status)
	}
	return instance, device
}

func TestAccountPositiveGrantRejectsSymlinkEscape(t *testing.T) {
	service := startedService(t, installedDevice(t))
	attachWritableExt4(t, service, 1, "/mnt/w")
	for _, dir := range []string{"/home/alice", "/mnt/w/alice", "/mnt/w/bob"} {
		dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(dir)})
	}
	writePersistent(t, service, "/mnt/w/alice/own", "alice")
	writePersistent(t, service, "/mnt/w/bob/private", "bob")
	for _, link := range []struct{ path, target string }{
		{"/mnt/w/alice/inside", "own"},
		{"/mnt/w/alice/outside", "../bob/private"},
	} {
		dispatchOK(t, service, vfs.Request{Operation: vfs.OperationSymlink, Path: []byte(link.path), Target: []byte(link.target)})
	}
	const owner vfs.Owner = 71
	authority, ok := vfs.RootedAuthority([]byte("/home/alice"))
	authority.PositiveCount = 1
	authority.Positives[0].Size = uint8(copy(authority.Positives[0].Path[:], "/mnt/w/alice"))
	authority.Positives[0].Rights = vfs.Read | vfs.Write
	if !ok || service.SetAuthority(owner, authority) != vfs.StatusOK ||
		service.SetIdentity(owner, vfs.SessionIdentity{AccountID: 1, UID: 70000, PrimaryGID: 80000, Epoch: [16]byte{1}}) != vfs.StatusOK {
		t.Fatal("install account authority")
	}
	if link := statPath(service, owner, "/mnt/w/alice/outside", vfs.NoFollow); link.Status != vfs.StatusOK || link.Kind != ramfs.KindSymlink {
		t.Fatalf("account cannot stat the link itself: %+v", link)
	}
	if got := statPath(service, owner, "/mnt/w/alice/inside", 0); got.Status != vfs.StatusOK || got.Kind != ramfs.KindFile {
		t.Fatalf("account cannot follow its own link: %+v", got)
	}
	deny(t, service, owner,
		vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/mnt/w/alice/outside"), Rights: vfs.Read},
		vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/mnt/w/alice/outside"), Rights: vfs.Write, OpenFlags: vfs.OpenTruncate},
	)
	if got, status := readPath(t, service, "/mnt/w/bob/private"); status != vfs.StatusOK || got != "bob" {
		t.Fatalf("other account's file changed: %q, %v", got, status)
	}
}

// Through the VFS, a writable ext4 volume creates, links, renames the name
// the path gives, replaces, and is left clean by the unmount.
func TestWritableExt4VolumeThroughTheVFS(t *testing.T) {
	service := startedService(t, testFAT32Device())
	_, device := attachWritableExt4(t, service, 1, "/mnt/w")
	info := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationFilesystemInfo, Path: []byte("/mnt/w")})
	if info.Status != vfs.StatusOK || info.Filesystem.ReadOnly {
		t.Fatalf("info %+v", info)
	}
	writePersistent(t, service, "/mnt/w/a", "alpha")
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationLink, Path: []byte("/mnt/w/a"), Target: []byte("/mnt/w/b")})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationRename, Path: []byte("/mnt/w/b"), Target: []byte("/mnt/w/c")})
	for path, want := range map[string]vfs.Status{"/mnt/w/a": vfs.StatusOK, "/mnt/w/b": vfs.StatusNotFound, "/mnt/w/c": vfs.StatusOK} {
		if _, status := readPath(t, service, path); status != want {
			t.Fatalf("%s: %v, want %v", path, status, want)
		}
	}
	writePersistent(t, service, "/mnt/w/new", "beta")
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationReplace, Path: []byte("/mnt/w/new"), Target: []byte("/mnt/w/c")})
	if text, status := readPath(t, service, "/mnt/w/c"); status != vfs.StatusOK || text != "beta" {
		t.Fatalf("replaced: %q %v", text, status)
	}
	if text, _ := readPath(t, service, "/mnt/w/a"); text != "alpha" {
		t.Fatalf("other link: %q", text)
	}
	// A rename moves a symbolic link itself, not what it points at.
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationSymlink, Path: []byte("/mnt/w/link"), Target: []byte("a")})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationRename, Path: []byte("/mnt/w/link"), Target: []byte("/mnt/w/link2")})
	if text, status := readPath(t, service, "/mnt/w/link2"); status != vfs.StatusOK || text != "alpha" {
		t.Fatalf("moved link: %q %v", text, status)
	}
	if text, _ := readPath(t, service, "/mnt/w/a"); text != "alpha" {
		t.Fatal("rename of a link moved its target")
	}
	// Replacing one hard link of a file with another changes nothing.
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationLink, Path: []byte("/mnt/w/a"), Target: []byte("/mnt/w/twin")})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationReplace, Path: []byte("/mnt/w/a"), Target: []byte("/mnt/w/twin")})
	for _, path := range []string{"/mnt/w/a", "/mnt/w/twin"} {
		if text, status := readPath(t, service, path); status != vfs.StatusOK || text != "alpha" {
			t.Fatalf("%s after a same-inode replace: %q %v", path, text, status)
		}
	}
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/mnt/w/fresh-dir")})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationRename, Path: []byte("/mnt/w/fresh-dir"), Target: []byte("/mnt/w/moved")})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationUnlink, Path: []byte("/mnt/w/moved")})

	opened := dispatchOK(t, service, vfs.Request{Operation: vfs.OperationOpen, Rights: vfs.Read, Path: []byte("/mnt/w/a")})
	if status := service.DetachVolume(1); status != vfs.StatusBusy {
		t.Fatalf("detach with an open file: %v", status)
	}
	service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationClose, Handle: opened.Handle})
	if status := service.DetachVolume(1); status != vfs.StatusOK {
		t.Fatalf("detach: %v", status)
	}
	var reread ext4vol.Volume
	if !reread.Mount(&device.memoryDevice) {
		t.Fatalf("volume not clean after detach: %s", reread.Refusal())
	}
}

func TestNativeAccountCreationMetadata(t *testing.T) {
	service := startedService(t, testFAT32Device())
	attachWritableExt4(t, service, 1, "/mnt/w")
	const account vfs.Owner = 71
	if status := service.SetIdentity(account, vfs.SessionIdentity{AccountID: 1, UID: 70000, PrimaryGID: 80000, Epoch: [16]byte{1}}); status != vfs.StatusOK {
		t.Fatal(status)
	}
	call := func(request vfs.Request) vfs.Reply {
		t.Helper()
		reply := service.Dispatch(account, request)
		if reply.Status != vfs.StatusOK {
			t.Fatalf("%+v: %v", request, reply.Status)
		}
		return reply
	}
	for _, tc := range []struct {
		path string
		op   vfs.Operation
		mode uint16
		zero bool
	}{
		{"/mnt/w/file", vfs.OperationCreate, 0o100644, false},
		{"/mnt/w/native-account-dir", vfs.OperationMkdir, 0o040755, false},
		{"/mnt/w/zero", vfs.OperationCreate, 0o100000, true},
		{"/mnt/w/staged", vfs.OperationCreate, 0o100000, true},
	} {
		path := []byte(tc.path)
		call(vfs.Request{Operation: tc.op, Path: path, ModeSet: tc.zero})
		reply := call(vfs.Request{Operation: vfs.OperationStat, Path: path})
		if got := reply.Unix; !got.Available || got.UID != 70000 || got.GID != 80000 || got.Mode != tc.mode {
			t.Fatalf("%s: %+v", tc.path, got)
		}
	}
	staged := statPath(service, account, "/mnt/w/staged", 0)
	opened := call(vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/mnt/w/staged"), Rights: vfs.Write})
	call(vfs.Request{Operation: vfs.OperationWrite, Handle: opened.Handle, Data: []byte("replacement")})
	call(vfs.Request{Operation: vfs.OperationClose, Handle: opened.Handle})
	call(vfs.Request{Operation: vfs.OperationReplace, Path: []byte("/mnt/w/staged"), Target: []byte("/mnt/w/file")})
	file := statPath(service, account, "/mnt/w/file", 0)
	if file.Status != vfs.StatusOK || file.Node != staged.Node || file.Unix.Mode != staged.Unix.Mode || file.Unix.UID != 70000 || file.Unix.GID != 80000 {
		t.Fatalf("replace lost the staged inode or its metadata: %+v", file)
	}
	if got := statPath(service, account, "/mnt/w/staged", 0); got.Status != vfs.StatusNotFound {
		t.Fatalf("staging name survived replacement: %+v", got)
	}
	if text, status := readPath(t, service, "/mnt/w/file"); status != vfs.StatusOK || text != "replacement" {
		t.Fatalf("replacement: %q %v", text, status)
	}
	for _, name := range []string{"/tmp/owned", "/persist/owned"} {
		path := []byte(name)
		call(vfs.Request{Operation: vfs.OperationCreate, Path: path, ModeSet: true})
		if got := call(vfs.Request{Operation: vfs.OperationStat, Path: path}); got.Unix.Available {
			t.Fatalf("%s claimed persisted Unix metadata: %+v", name, got.Unix)
		}
	}
}

// A service that cannot leave its volume clean keeps the mount, offline;
// the next detach removes it.
func TestFailedCleanUnmountLeavesTheMountOffline(t *testing.T) {
	service := startedService(t, testFAT32Device())
	_, device := attachWritableExt4(t, service, 1, "/mnt/w")
	writePersistent(t, service, "/mnt/w/a", "alpha")
	device.data = device.data[:0:0]
	if status := service.DetachVolume(1); status != vfs.StatusBackendError {
		t.Fatalf("detach of a failing volume: %v", status)
	}
	if !service.VolumeMounted(1) {
		t.Fatal("failed unmount removed the mount")
	}
	if _, status := readPath(t, service, "/mnt/w/a"); status == vfs.StatusOK {
		t.Fatal("offline volume still serves")
	}
	if status := service.DetachVolume(1); status != vfs.StatusOK {
		t.Fatalf("second detach: %v", status)
	}
}

// A storage sync commits what an ext4 volume holds in memory, so a copy of
// the disk taken after it recovers the file.
func TestSyncVolumesCommitsExt4(t *testing.T) {
	service := startedService(t, testFAT32Device())
	instance, device := attachWritableExt4(t, service, 1, "/mnt/w")
	writePersistent(t, service, "/mnt/w/kept", "alpha")
	if !instance.volume.Pending() {
		t.Fatal("the write committed before any sync")
	}
	if failed := service.SyncVolumes(); failed != 0 {
		t.Fatalf("%d volumes refused the sync", failed)
	}
	if instance.volume.Pending() {
		t.Fatal("sync left the write in memory")
	}
	copied := &writableMemoryDevice{memoryDevice: memoryDevice{data: append([]byte(nil), device.data...)}}
	var recovered ext4vol.Volume
	stamp := func() ext4.Timestamp { return ext4.Timestamp{Seconds: 1800000000} }
	if !recovered.MountWritable(copied, stamp) {
		t.Fatalf("recovery: %s", recovered.Refusal())
	}
	root, _ := recovered.Root()
	kept, _ := ramfs.MakeName([]byte("kept"))
	if _, status := recovered.OpenName(root, kept); status != ramfs.StatusOK {
		t.Fatalf("synced file lost: %v", status)
	}
}
