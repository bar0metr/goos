package vfs

import (
	"bytes"
	"goos/internal/limits"
	"goos/kernel/ipc"
	"goos/kernel/ramfs"
	"testing"
)

func TestRenameTargetTravelsInItsOwnField(t *testing.T) {
	message, ok := EncodeRequest(Request{Operation: OperationRename, Path: []byte("/tmp/a"), Target: []byte("/tmp/a-much-longer-target-than-thirty-two-bytes")}, 3)
	if !ok {
		t.Fatal("encode")
	}
	request, ok := DecodeRequest(message)
	if !ok || string(request.Path) != "/tmp/a" || string(request.Target) != "/tmp/a-much-longer-target-than-thirty-two-bytes" || len(request.Data) != 0 {
		t.Fatalf("decoded %q -> %q", request.Path, request.Target)
	}
}

// TestLongPathsTravelAttached covers paths too long for a message: the
// request says how long they are, and the receiver copies them out of the
// attached object.
func TestLongPathsTravelAttached(t *testing.T) {
	path := append([]byte("/"), bytes.Repeat([]byte{'p'}, limits.PathMax-1)...)
	target := append([]byte("/"), bytes.Repeat([]byte{'t'}, 300)...)
	request := Request{Operation: OperationRename, Path: path, Target: target}
	if FitsInline(request) {
		t.Fatal("a PathMax path fits a message")
	}
	if _, ok := EncodeRequest(request, 1); ok {
		t.Fatal("long paths encoded without an attachment")
	}
	request.PathsAttached = true
	message, ok := EncodeRequest(request, 1)
	if !ok || message.PayloadSize != protocolHeader {
		t.Fatalf("attached encode: %v, %d", ok, message.PayloadSize)
	}
	decoded, ok := DecodeRequest(message)
	if !ok || !decoded.PathsAttached || decoded.Path != nil || !decoded.Attaches() {
		t.Fatal("attached request not decoded as such")
	}
	if pathSize, targetSize := decoded.AttachedPaths(); pathSize != len(path) || targetSize != len(target) {
		t.Fatalf("sizes %d %d", pathSize, targetSize)
	}
	object := append(append([]byte(nil), path...), target...)
	var pathCopy, targetCopy [limits.PathMax]byte
	if decoded.TakePaths(object[:len(object)-1], &pathCopy, &targetCopy) {
		t.Fatal("paths taken from an object too short for them")
	}
	if !decoded.TakePaths(object, &pathCopy, &targetCopy) || !bytes.Equal(decoded.Path, path) || !bytes.Equal(decoded.Target, target) {
		t.Fatal("paths not taken")
	}
	object[1] = 'x'
	if decoded.Path[1] != 'p' {
		t.Fatal("taken path aliases the shared object")
	}
	// Paths that fit may not claim an attachment.
	short := Request{Operation: OperationStat, Path: []byte("/tmp"), PathsAttached: true}
	message, _ = EncodeRequest(short, 1)
	if _, ok := DecodeRequest(message); ok {
		t.Fatal("a short path claimed an attachment")
	}
	if _, ok := EncodeRequest(Request{Operation: OperationReadInto, PathsAttached: true, Path: path}, 1); ok {
		t.Fatal("a bulk request with attached paths encoded")
	}
	if _, ok := EncodeRequest(Request{Operation: OperationStat, Path: path[:limits.PathMax], Target: nil, PathsAttached: true}, 1); !ok {
		t.Fatal("a PathMax path refused")
	}
	if _, ok := EncodeRequest(Request{Operation: OperationStat, Path: append(path, 'x'), PathsAttached: true}, 1); ok {
		t.Fatal("a path past PathMax encoded")
	}
}

func TestAtomicOpenIntentProtocol(t *testing.T) {
	validFlags := []OpenFlags{
		0,
		OpenCreate,
		OpenCreate | OpenExclusive,
		OpenTruncate,
		OpenDirectory,
		OpenDirectory | OpenDirectoryHandle,
		OpenDirectory | OpenTrailingSlash | OpenDirectoryHandle,
		OpenTrailingSlash,
		OpenCreate | OpenTruncate | OpenTrailingSlash,
	}
	for _, flags := range validFlags {
		request := Request{Operation: OperationOpen, Rights: Read | NoFollow, OpenFlags: flags, Path: []byte("/tmp/x")}
		message, ok := EncodeRequest(request, 7)
		decoded, valid := DecodeRequest(message)
		if !ok || !valid || decoded.OpenFlags != flags || decoded.Rights != request.Rights {
			t.Fatalf("flags %#x: encoded=%v decoded=%v request=%+v", flags, ok, valid, decoded)
		}
	}
	for _, request := range []Request{
		{Operation: OperationOpen, Rights: Read, OpenFlags: OpenExclusive, Path: []byte("/tmp/x")},
		{Operation: OperationOpen, Rights: Read, OpenFlags: OpenCreate | OpenDirectory, Path: []byte("/tmp/x")},
		{Operation: OperationStat, Rights: Read, OpenFlags: OpenCreate, Path: []byte("/tmp/x")},
		{Operation: OperationOpen, Rights: Read, OpenFlags: OpenFlags(1 << 7), Path: []byte("/tmp/x")},
	} {
		if _, ok := EncodeRequest(request, 7); ok {
			t.Fatalf("encoded invalid open intent %+v", request)
		}
	}
	message, _ := EncodeRequest(Request{Operation: OperationOpen, Rights: Read, Path: []byte("/tmp/x")}, 7)
	old := message
	old.Version = ProtocolVersion - 1
	if _, ok := DecodeRequest(old); ok {
		t.Fatal("old GVF1 peer decoded")
	}
	message.Payload[29] |= 1 << 7
	if _, ok := DecodeRequest(message); ok {
		t.Fatal("decoded an unknown open flag")
	}
	message, _ = EncodeRequest(Request{Operation: OperationStat, Rights: Read, Path: []byte("/tmp/x")}, 7)
	message.Payload[29] |= 1
	if _, ok := DecodeRequest(message); ok {
		t.Fatal("decoded open flags on stat")
	}
	long := append([]byte("/"), bytes.Repeat([]byte{'x'}, limits.PathMax-1)...)
	message, ok := EncodeRequest(Request{Operation: OperationOpen, Rights: Read | NoFollow, OpenFlags: OpenCreate, Path: long, PathsAttached: true}, 8)
	decoded, decodedOK := DecodeRequest(message)
	if !ok || !decodedOK || decoded.OpenFlags != OpenCreate || !decoded.PathsAttached {
		t.Fatal("attached atomic open intent did not round trip")
	}
}

func TestDirectoryOpenReplyCarriesLiveHandle(t *testing.T) {
	message, ok := EncodeReply(Reply{Operation: OperationOpen, Status: StatusOK, Kind: ramfs.KindDirectory, Handle: 0x1234}, 7)
	if !ok {
		t.Fatal("encode directory open reply")
	}
	reply, valid := DecodeReply(message)
	if !valid || reply.Kind != ramfs.KindDirectory || reply.Handle != 0x1234 {
		t.Fatalf("decode directory open reply: %+v valid=%v", reply, valid)
	}
}

func TestCreationModeFlagProtocol(t *testing.T) {
	// A caller-set mode round-trips for open, create, and mkdir.
	for _, op := range []Operation{OperationOpen, OperationCreate, OperationMkdir} {
		request := Request{Operation: op, Rights: Read | Write, Mode: 0o600, ModeSet: true, Path: []byte("/tmp/x")}
		if op == OperationOpen {
			request.OpenFlags = OpenCreate
		}
		message, ok := EncodeRequest(request, 7)
		decoded, valid := DecodeRequest(message)
		if !ok || !valid || decoded.Mode != 0o600 || !decoded.ModeSet {
			t.Fatalf("op %v: encoded=%v valid=%v decoded=%+v", op, ok, valid, decoded)
		}
	}
	// A mode without the authoritative flag, a mode on a non-creating
	// operation, and invalid permission bits are rejected.
	for _, request := range []Request{
		{Operation: OperationCreate, Rights: Write, Mode: 0o600, ModeSet: false, Path: []byte("/tmp/x")},
		{Operation: OperationStat, Rights: Read, Mode: 0o600, ModeSet: true, Path: []byte("/tmp/x")},
		{Operation: OperationCreate, Rights: Write, Mode: 0o10000, ModeSet: true, Path: []byte("/tmp/x")},
	} {
		if _, ok := EncodeRequest(request, 7); ok {
			t.Fatalf("encoded invalid creation mode %+v", request)
		}
	}
}

func TestLongListedNamesComeAttached(t *testing.T) {
	message, ok := EncodeRequest(Request{Operation: OperationReadDir, Path: []byte("/tmp"), NameReturn: true}, 2)
	if !ok {
		t.Fatal("encode")
	}
	if request, ok := DecodeRequest(message); !ok || !request.NameReturn || !request.Attaches() {
		t.Fatal("name return lost")
	}
	if _, ok := EncodeRequest(Request{Operation: OperationStat, Path: []byte("/tmp"), NameReturn: true}, 2); ok {
		t.Fatal("name return on a stat encoded")
	}
	reply, ok := EncodeReply(Reply{Operation: OperationReadDir, AttachedName: limits.NameMax, Cursor: 4}, 2)
	if !ok || reply.PayloadSize != replyHeader {
		t.Fatal("attached name reply")
	}
	decoded, ok := DecodeReply(reply)
	if !ok || decoded.AttachedName != limits.NameMax || len(decoded.Name) != 0 || decoded.Cursor != 4 {
		t.Fatalf("decoded %+v", decoded)
	}
	if _, ok := EncodeReply(Reply{Operation: OperationReadDir, AttachedName: 10}, 2); ok {
		t.Fatal("a short name claimed an attachment")
	}
	long := bytes.Repeat([]byte{'n'}, MaxInlineName)
	if _, ok := EncodeReply(Reply{Operation: OperationReadDir, Name: long}, 2); !ok {
		t.Fatal("a name that fits was refused")
	}
	if _, ok := EncodeReply(Reply{Operation: OperationReadDir, Name: append(long, 'n')}, 2); ok {
		t.Fatal("a name past the message encoded inline")
	}
	for _, damage := range []func(*ipc.Message){
		func(m *ipc.Message) { m.Payload[7] = 2 },
		func(m *ipc.Message) { m.Payload[3], m.Payload[4] = 10, 0 },
	} {
		corrupt := reply
		damage(&corrupt)
		if _, ok := DecodeReply(corrupt); ok {
			t.Fatal("damaged reply accepted")
		}
	}
	request, _ := EncodeRequest(Request{Operation: OperationStat, Path: []byte("/tmp")}, 2)
	request.Payload[28] = 4
	if _, ok := DecodeRequest(request); ok {
		t.Fatal("unknown request flag accepted")
	}
}

func TestFilesystemInfoProtocolRoundTrip(t *testing.T) {
	requestMessage, ok := EncodeRequest(Request{Operation: OperationFilesystemInfo, MountID: MountID(7)<<32 | 2}, 9)
	request, decoded := DecodeRequest(requestMessage)
	if !ok || !decoded || request.MountID != MountID(7)<<32|2 {
		t.Fatalf("request=%+v encoded=%v decoded=%v", request, ok, decoded)
	}
	info := ramfs.FilesystemInfo{Type: ramfs.FilesystemFAT32, TotalBytes: 9 << 30, FreeBytes: 5 << 30, AvailableBytes: 4 << 30, ReadOnly: true, CapacityAvailable: true}
	info.SetVolumeName([]byte("DATA"))
	replyMessage, ok := EncodeReply(Reply{Operation: OperationFilesystemInfo, Status: StatusOK, MountID: request.MountID, Filesystem: info, Name: info.Name()}, 9)
	reply, decoded := DecodeReply(replyMessage)
	if !ok || !decoded || reply.MountID != request.MountID || reply.Filesystem != info || string(reply.Name) != "DATA" {
		t.Fatalf("reply=%+v encoded=%v decoded=%v", reply, ok, decoded)
	}
	replyMessage.Payload[97] |= 4
	if _, ok := DecodeReply(replyMessage); ok {
		t.Fatal("unknown filesystem flag accepted")
	}
}

func TestDirectoryBatchProtocol(t *testing.T) {
	message, ok := EncodeRequest(Request{Operation: OperationReadDirBatch, Path: []byte("/tmp"), Offset: 9, NameReturn: true}, 2)
	if !ok {
		t.Fatal("encode request")
	}
	if request, ok := DecodeRequest(message); !ok || request.Offset != 9 || !request.Attaches() {
		t.Fatalf("decoded %+v, %v", request, ok)
	}
	// A batch has nowhere else to go, so a request without an object is refused.
	if _, ok := EncodeRequest(Request{Operation: OperationReadDirBatch, Path: []byte("/tmp")}, 2); ok {
		t.Fatal("encoded a batch with no object")
	}
	message.Payload[28] = 0
	if _, ok := DecodeRequest(message); ok {
		t.Fatal("decoded a batch with no object")
	}
	reply, ok := EncodeReply(Reply{Operation: OperationReadDirBatch, Size: MaxDirBatch, Cursor: 12, BatchCount: 50, BatchEnd: true}, 2)
	if !ok {
		t.Fatal("encode reply")
	}
	decoded, ok := DecodeReply(reply)
	if !ok || decoded.Size != MaxDirBatch || decoded.Cursor != 12 || decoded.BatchCount != 50 || !decoded.BatchEnd {
		t.Fatalf("decoded %+v, %v", decoded, ok)
	}
	if _, ok := EncodeReply(Reply{Operation: OperationReadDirBatch, Size: MaxDirBatch + 1}, 2); ok {
		t.Fatal("encoded an oversized batch")
	}
	if _, ok := EncodeReply(Reply{Operation: OperationStat, BatchCount: 1}, 2); ok {
		t.Fatal("encoded batch fields on a stat")
	}
	stat, ok := EncodeReply(Reply{Operation: OperationStat}, 2)
	if !ok {
		t.Fatal("encode stat")
	}
	stat.Payload[57] |= replyBatchEnd
	if _, ok := DecodeReply(stat); ok {
		t.Fatal("decoded a batch end on a stat")
	}
}
