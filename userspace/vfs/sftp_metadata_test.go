package vfsservice

import (
	"encoding/binary"
	"testing"

	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"goos/userspace/sftp"
)

type sftpMetadataFiles struct {
	service *Service
	owner   vfs.Owner
}

func sftpAttrs(reply vfs.Reply) sftp.Attrs {
	return sftp.Attrs{Kind: reply.Kind, Size: reply.Size, Modified: reply.Modified, Node: reply.Node, Unix: reply.Unix}
}

func (files *sftpMetadataFiles) Stat(path []byte) (sftp.Attrs, vfs.Status) {
	reply := files.service.Dispatch(files.owner, vfs.Request{Operation: vfs.OperationStat, Path: path})
	return sftpAttrs(reply), reply.Status
}
func (files *sftpMetadataFiles) StatOpen(handle vfs.Handle) (sftp.Attrs, vfs.Status) {
	reply := files.service.Dispatch(files.owner, vfs.Request{Operation: vfs.OperationStat, Handle: handle})
	return sftpAttrs(reply), reply.Status
}
func (files *sftpMetadataFiles) Open(path []byte, rights vfs.Rights) (vfs.Handle, vfs.Status) {
	reply := files.service.Dispatch(files.owner, vfs.Request{Operation: vfs.OperationOpen, Path: path, Rights: rights})
	return reply.Handle, reply.Status
}
func (files *sftpMetadataFiles) OpenDirectory(path []byte) (vfs.Handle, vfs.Status) {
	reply := files.service.Dispatch(files.owner, vfs.Request{Operation: vfs.OperationOpen, Path: path, Rights: vfs.Read,
		OpenFlags: vfs.OpenDirectory | vfs.OpenDirectoryHandle})
	return reply.Handle, reply.Status
}
func (files *sftpMetadataFiles) Close(handle vfs.Handle) vfs.Status {
	return files.service.Dispatch(files.owner, vfs.Request{Operation: vfs.OperationClose, Handle: handle}).Status
}
func (files *sftpMetadataFiles) Seek(vfs.Handle, uint64) vfs.Status { return vfs.StatusUnsupported }
func (files *sftpMetadataFiles) Read(vfs.Handle, []byte) (int, vfs.Status) {
	return 0, vfs.StatusUnsupported
}
func (files *sftpMetadataFiles) Write(vfs.Handle, []byte) (int, vfs.Status) {
	return 0, vfs.StatusUnsupported
}
func (files *sftpMetadataFiles) Create([]byte) vfs.Status { return vfs.StatusUnsupported }
func (files *sftpMetadataFiles) Mkdir([]byte) vfs.Status  { return vfs.StatusUnsupported }
func (files *sftpMetadataFiles) Unlink([]byte) vfs.Status { return vfs.StatusUnsupported }
func (files *sftpMetadataFiles) Rename([]byte, []byte) vfs.Status {
	return vfs.StatusUnsupported
}
func (files *sftpMetadataFiles) Truncate([]byte, uint64) vfs.Status { return vfs.StatusUnsupported }
func (files *sftpMetadataFiles) TruncateOpen(handle vfs.Handle, size uint64) vfs.Status {
	return files.service.Dispatch(files.owner, vfs.Request{Operation: vfs.OperationTruncate, Handle: handle, Offset: size}).Status
}
func (files *sftpMetadataFiles) SetMetadata(path []byte, handle vfs.Handle, change ramfs.MetadataChange) vfs.Status {
	return files.service.Dispatch(files.owner, vfs.MetadataRequest(path, handle, change)).Status
}
func (files *sftpMetadataFiles) ReadDir([]byte, uint32, []byte) (sftp.DirBatch, vfs.Status) {
	return sftp.DirBatch{}, vfs.StatusUnsupported
}

func sftpWireString(target []byte, value string) []byte {
	target = binary.BigEndian.AppendUint32(target, uint32(len(value)))
	return append(target, value...)
}
func sftpWireBytes(target []byte, value []byte) []byte {
	target = binary.BigEndian.AppendUint32(target, uint32(len(value)))
	return append(target, value...)
}

func sftpWirePacket(kind byte, id uint32, body func([]byte) []byte) []byte {
	payload := []byte{kind}
	if id != 0 {
		payload = binary.BigEndian.AppendUint32(payload, id)
	}
	if body != nil {
		payload = body(payload)
	}
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(payload))), payload...)
}

func sftpWireExchange(t *testing.T, server *sftp.Server, request []byte) []byte {
	t.Helper()
	for len(request) != 0 {
		count := copy(server.Space(), request)
		if count == 0 || server.Commit(count) != nil {
			t.Fatal("SFTP input commit failed")
		}
		request = request[count:]
	}
	var reply []byte
	for {
		wire, err := server.Step()
		if err != nil {
			t.Fatalf("SFTP step: %v", err)
		}
		if wire == nil {
			break
		}
		reply = append(reply[:0], wire[4:]...)
	}
	if len(reply) < 5 {
		t.Fatalf("SFTP reply too short: %x", reply)
	}
	return reply
}

func sftpStatus(reply []byte) uint32 {
	if len(reply) < 9 || reply[0] != 101 {
		return ^uint32(0)
	}
	return binary.BigEndian.Uint32(reply[5:])
}

// SFTP v3 SETSTAT/FSETSTAT reaches a real writable ext4 volume through the
// common VFS metadata path. It reports stored high IDs and nanosecond-backed
// timestamps at protocol precision, refuses ownership without metadata-admin
// and refuses mixed size+metadata without side effects. The old handle still
// names the moved inode after rename.
func TestSFTPMetadataOnExt4UsesCommonPath(t *testing.T) {
	service := startedService(t, installedDevice(t))
	attachWritableExt4(t, service, 1, "/mnt/w")
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/mnt/w/sftp-home")})
	const owner vfs.Owner = 96
	authority, ok := vfs.RootedAuthority([]byte("/mnt/w/sftp-home"))
	if !ok || service.SetAuthority(owner, authority) != vfs.StatusOK ||
		service.SetIdentity(owner, vfs.SessionIdentity{AccountID: 96, UID: 70000, PrimaryGID: 80000, Epoch: [16]byte{96}}) != vfs.StatusOK {
		t.Fatal("install SFTP-scoped VFS session")
	}
	created := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationCreate,
		Path: []byte("/mnt/w/sftp-home/file"), Mode: 0o640, ModeSet: true})
	if created.Status != vfs.StatusOK {
		t.Fatalf("create SFTP fixture: %v", created.Status)
	}
	openedForWrite := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/mnt/w/sftp-home/file"), Rights: vfs.Write})
	if openedForWrite.Status != vfs.StatusOK {
		t.Fatalf("open SFTP fixture: %v", openedForWrite.Status)
	}
	if count, status := service.WriteFile(owner, openedForWrite.Handle, []byte("abc")); status != vfs.StatusOK || count != 3 {
		t.Fatalf("write SFTP fixture: %d %v", count, status)
	}
	if reply := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationClose, Handle: openedForWrite.Handle}); reply.Status != vfs.StatusOK {
		t.Fatalf("close SFTP fixture: %v", reply.Status)
	}
	server, valid := sftp.NewServer(&sftpMetadataFiles{service: service, owner: owner}, []byte("/mnt/w/sftp-home"), 9)
	if !valid {
		t.Fatal("SFTP server refused root")
	}
	handshake := sftpWirePacket(1, 0, func(p []byte) []byte { return binary.BigEndian.AppendUint32(p, 3) })
	if reply := sftpWireExchange(t, server, handshake); reply[0] != 2 {
		t.Fatalf("SFTP handshake %x", reply)
	}
	id := uint32(1)
	stat := sftpWireExchange(t, server, sftpWirePacket(17, id, func(p []byte) []byte { return sftpWireString(p, "/file") }))
	id++
	if stat[0] != 105 {
		t.Fatalf("SFTP STAT status %d", sftpStatus(stat))
	}
	flags := binary.BigEndian.Uint32(stat[5:])
	if flags != 0x0f {
		t.Fatalf("SFTP stored attributes flags %#x", flags)
	}
	if uid, gid := binary.BigEndian.Uint32(stat[17:]), binary.BigEndian.Uint32(stat[21:]); uid != 70000 || gid != 80000 {
		t.Fatalf("SFTP stored owner %d:%d", uid, gid)
	}
	if mode := binary.BigEndian.Uint32(stat[25:]); mode != ramfs.ModeRegular|0o640 {
		t.Fatalf("SFTP stored mode %o", mode)
	}
	// SETSTAT mode and both timestamps (unsigned 32-bit seconds).
	set := sftpWireExchange(t, server, sftpWirePacket(9, id, func(p []byte) []byte {
		p = sftpWireString(p, "/file")
		p = binary.BigEndian.AppendUint32(p, 0x04|0x08)
		p = binary.BigEndian.AppendUint32(p, 0o10600)
		p = binary.BigEndian.AppendUint32(p, 100)
		return binary.BigEndian.AppendUint32(p, 200)
	}))
	id++
	if sftpStatus(set) != 0 {
		t.Fatalf("SFTP SETSTAT mode/times status %d", sftpStatus(set))
	}
	stored := statPath(service, testSession, "/mnt/w/sftp-home/file", 0)
	if stored.Unix.Mode != ramfs.ModeRegular|0o600 || stored.Unix.UID != 70000 || stored.Unix.GID != 80000 ||
		stored.Unix.Accessed.Seconds != 100 || stored.Modified.Seconds != 200 {
		t.Fatalf("ext4 after SFTP SETSTAT: %+v", stored.Unix)
	}
	// Ownership goes to the common path and fails there without metadata-admin.
	denied := sftpWireExchange(t, server, sftpWirePacket(9, id, func(p []byte) []byte {
		p = sftpWireString(p, "/file")
		p = binary.BigEndian.AppendUint32(p, 0x02)
		p = binary.BigEndian.AppendUint32(p, 0x80000001)
		return binary.BigEndian.AppendUint32(p, 0xfffffffe)
	}))
	id++
	if sftpStatus(denied) != 3 {
		t.Fatalf("SFTP ownership denial status %d", sftpStatus(denied))
	}
	unchanged := statPath(service, testSession, "/mnt/w/sftp-home/file", 0)
	if unchanged.Size != 3 || unchanged.Unix.UID != 70000 || unchanged.Unix.GID != 80000 || unchanged.Unix.Mode != ramfs.ModeRegular|0o600 {
		t.Fatalf("denied SFTP mixed ownership changed ext4: %+v", unchanged)
	}
	// Open the live file, move it, and put a replacement at the old name.
	opened := sftpWireExchange(t, server, sftpWirePacket(3, id, func(p []byte) []byte {
		p = sftpWireString(p, "/file")
		p = binary.BigEndian.AppendUint32(p, 1|2)  // FXF_READ | FXF_WRITE for live truncate
		return binary.BigEndian.AppendUint32(p, 0) // empty flags in open attrs
	}))
	id++
	if opened[0] != 102 {
		t.Fatalf("SFTP open status %d", sftpStatus(opened))
	}
	handle := opened[9:]
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationRename,
		Path: []byte("/mnt/w/sftp-home/file"), Target: []byte("/mnt/w/sftp-home/moved")})
	replacement := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationCreate,
		Path: []byte("/mnt/w/sftp-home/file"), Mode: 0o644, ModeSet: true})
	if replacement.Status != vfs.StatusOK {
		t.Fatalf("create replacement: %v", replacement.Status)
	}
	replacementOpen := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationOpen,
		Path: []byte("/mnt/w/sftp-home/file"), Rights: vfs.Write})
	if replacementOpen.Status != vfs.StatusOK {
		t.Fatalf("open replacement: %v", replacementOpen.Status)
	}
	if n, status := service.WriteFile(owner, replacementOpen.Handle, []byte("replacement")); status != vfs.StatusOK || n != 11 {
		t.Fatalf("write replacement: %d %v", n, status)
	}
	if reply := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationClose, Handle: replacementOpen.Handle}); reply.Status != vfs.StatusOK {
		t.Fatalf("close replacement: %v", reply.Status)
	}
	// Size-only FSETSTAT uses the same live handle after rename.
	truncate := sftpWireExchange(t, server, sftpWirePacket(10, id, func(p []byte) []byte {
		p = sftpWireBytes(p, handle)
		p = binary.BigEndian.AppendUint32(p, 0x01)
		return binary.BigEndian.AppendUint64(p, 1)
	}))
	id++
	if sftpStatus(truncate) != 0 {
		t.Fatalf("SFTP live handle truncate status %d", sftpStatus(truncate))
	}
	if got := statPath(service, testSession, "/mnt/w/sftp-home/moved", 0); got.Size != 1 {
		t.Fatalf("moved size %d want 1", got.Size)
	}
	if got := statPath(service, testSession, "/mnt/w/sftp-home/file", 0); got.Size != 11 {
		t.Fatalf("replacement size %d want 11", got.Size)
	}
	fset := sftpWireExchange(t, server, sftpWirePacket(10, id, func(p []byte) []byte {
		p = sftpWireBytes(p, handle)
		p = binary.BigEndian.AppendUint32(p, 0x04)
		return binary.BigEndian.AppendUint32(p, 0o4750)
	}))
	id++
	if sftpStatus(fset) != 0 {
		t.Fatalf("SFTP FSETSTAT status %d", sftpStatus(fset))
	}
	moved := statPath(service, testSession, "/mnt/w/sftp-home/moved", 0)
	other := statPath(service, testSession, "/mnt/w/sftp-home/file", 0)
	if moved.Unix.Mode != ramfs.ModeRegular|0o4750 || other.Unix.Mode != ramfs.ModeRegular|0o644 {
		t.Fatalf("live handle changed wrong inode: moved %o replacement %o", moved.Unix.Mode, other.Unix.Mode)
	}
	// SIZE plus PERMISSIONS is refused before truncation or mode change.
	mixed := sftpWireExchange(t, server, sftpWirePacket(10, id, func(p []byte) []byte {
		p = sftpWireBytes(p, handle)
		p = binary.BigEndian.AppendUint32(p, 0x01|0x04)
		p = binary.BigEndian.AppendUint64(p, 0)
		return binary.BigEndian.AppendUint32(p, 0o100644)
	}))
	id++
	if sftpStatus(mixed) != 8 {
		t.Fatalf("SFTP mixed size+metadata status %d", sftpStatus(mixed))
	}
	if got := statPath(service, testSession, "/mnt/w/sftp-home/moved", 0); got.Unix.Mode != ramfs.ModeRegular|0o4750 || got.Size != 1 {
		t.Fatalf("mixed SFTP request had partial effect: %+v", got)
	}
	extended := sftpWireExchange(t, server, sftpWirePacket(9, id, func(p []byte) []byte {
		p = sftpWireString(p, "/file")
		p = binary.BigEndian.AppendUint32(p, 0x80000000)
		return binary.BigEndian.AppendUint32(p, 0)
	}))
	if sftpStatus(extended) != 8 {
		t.Fatalf("SFTP extended attribute status %d", sftpStatus(extended))
	}
	// A directory handle is also live: after rename and replacement at the
	// original path, FSETSTAT changes the original inode, not its old name.
	oldDir, newDir := "/mnt/w/sftp-home/dir", "/mnt/w/sftp-home/moved-dir"
	if reply := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(oldDir), Mode: 0o750, ModeSet: true}); reply.Status != vfs.StatusOK {
		t.Fatalf("create SFTP directory: %v", reply.Status)
	}
	dirOpened := sftpWireExchange(t, server, sftpWirePacket(11, id, func(p []byte) []byte { return sftpWireString(p, "/dir") }))
	id++
	if dirOpened[0] != 102 {
		t.Fatalf("SFTP opendir status %d", sftpStatus(dirOpened))
	}
	dirHandle := dirOpened[9:]
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationRename, Path: []byte(oldDir), Target: []byte(newDir)})
	if reply := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(oldDir), Mode: 0o755, ModeSet: true}); reply.Status != vfs.StatusOK {
		t.Fatalf("create replacement directory: %v", reply.Status)
	}
	dirSet := sftpWireExchange(t, server, sftpWirePacket(10, id, func(p []byte) []byte {
		p = sftpWireBytes(p, dirHandle)
		p = binary.BigEndian.AppendUint32(p, 0x04)
		return binary.BigEndian.AppendUint32(p, ramfs.ModeDirectory|0o701)
	}))
	id++
	if sftpStatus(dirSet) != 0 {
		t.Fatalf("SFTP directory FSETSTAT status %d", sftpStatus(dirSet))
	}
	movedDir := statPath(service, testSession, newDir, 0)
	replacementDir := statPath(service, testSession, oldDir, 0)
	if movedDir.Unix.Mode != ramfs.ModeDirectory|0o701 || movedDir.Unix.UID != 70000 || movedDir.Unix.GID != 80000 {
		t.Fatalf("moved directory metadata: %+v", movedDir.Unix)
	}
	if replacementDir.Unix.Mode != ramfs.ModeDirectory|0o755 || replacementDir.Node == movedDir.Node {
		t.Fatalf("directory replacement metadata: %+v", replacementDir.Unix)
	}
	dirStat := sftpWireExchange(t, server, sftpWirePacket(10, id, func(p []byte) []byte {
		p = sftpWireBytes(p, dirHandle)
		return binary.BigEndian.AppendUint32(p, 0)
	}))
	// FSETSTAT with no attributes is a no-op on the live directory handle.
	id++
	if sftpStatus(dirStat) != 0 {
		t.Fatalf("SFTP directory no-op FSETSTAT status %d", sftpStatus(dirStat))
	}
	dirClose := sftpWireExchange(t, server, sftpWirePacket(4, id, func(p []byte) []byte { return sftpWireBytes(p, dirHandle) }))
	if sftpStatus(dirClose) != 0 {
		t.Fatalf("SFTP directory close status %d", sftpStatus(dirClose))
	}
	closeReply := sftpWireExchange(t, server, sftpWirePacket(4, id+1, func(p []byte) []byte { return sftpWireBytes(p, handle) }))
	if sftpStatus(closeReply) != 0 {
		t.Fatalf("SFTP close status %d", sftpStatus(closeReply))
	}
}
