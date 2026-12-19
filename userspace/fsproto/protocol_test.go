package fsproto

import (
	"bytes"
	"encoding/binary"
	"goos/kernel/ipc"
	"goos/kernel/ramfs"
	"testing"
)

func TestRequestRoundTrip(t *testing.T) {
	requests := []Request{
		{Operation: OperationMount},
		{Operation: OperationOpen, Parent: 7, Name: []byte("notes.txt")},
		{Operation: OperationRead, Node: 9, Offset: 1 << 20, Size: PageSize, Slot: CachePages - 1},
		{Operation: OperationWrite, Node: 9, Offset: 4, Size: PageSize - 4, Slot: 3},
		{Operation: OperationRename, Node: 9, Parent: 3, Name: []byte("renamed")},
		{Operation: OperationReplace, Node: 9, Parent: 3, Name: []byte("replaced")},
		{Operation: OperationReadDir, Parent: 1, Size: 12},
		{Operation: OperationFlush},
	}
	for _, request := range requests {
		var message ipc.Message
		if !EncodeRequest(request, 42, &message, nil) {
			t.Fatalf("encode %#v", request)
		}
		decoded, ok := DecodeRequest(&message, nil, nil)
		if !ok || decoded.Operation != request.Operation || decoded.Node != request.Node || decoded.Parent != request.Parent ||
			decoded.Offset != request.Offset || decoded.Size != request.Size || decoded.Slot != request.Slot || string(decoded.Name) != string(request.Name) {
			t.Fatalf("round trip %#v = %#v, %v", request, decoded, ok)
		}
	}
}

func TestReplyRoundTrip(t *testing.T) {
	reply := Reply{Operation: OperationReadDir, Status: ramfs.StatusOK, Kind: ramfs.KindDirectory, Node: 0x1_0000_0002, Value: 4096, Cursor: 3, Name: []byte("home"),
		Created: ramfs.Timestamp{Seconds: 11, Nanoseconds: 12, Available: true}, Modified: ramfs.Timestamp{Seconds: 13, Nanoseconds: 14, Available: true},
		Attributes: ramfs.AttrDirectory | ramfs.AttrHidden, AttributesAvailable: true}
	var message ipc.Message
	if !EncodeReply(reply, 5, &message, nil) {
		t.Fatal("encode")
	}
	decoded, ok := DecodeReply(&message, nil, nil)
	if !ok || decoded.Node != reply.Node || decoded.Kind != reply.Kind || decoded.Value != reply.Value || decoded.Cursor != reply.Cursor || string(decoded.Name) != "home" ||
		decoded.Created != reply.Created || decoded.Modified != reply.Modified || decoded.Attributes != reply.Attributes || !decoded.AttributesAvailable {
		t.Fatalf("round trip = %#v, %v", decoded, ok)
	}
}

func TestEncodeRefusesWhatCannotBeSent(t *testing.T) {
	var message ipc.Message
	for _, request := range []Request{
		{},
		{Operation: OperationReadDirBatch + 1},
		{Operation: OperationOpen, Name: []byte("a/b")},
		{Operation: OperationOpen, Name: []byte("..")},
		{Operation: OperationRead, Size: CacheSize + 1},
		{Operation: OperationRead, Size: 0},
		{Operation: OperationRead, Offset: 1, Size: PageSize, Slot: CachePages - 1},      // past the cache
		{Operation: OperationWrite, Offset: PageSize - 1, Size: 2, Slot: CachePages - 1}, // past the cache
		{Operation: OperationWrite, Size: 1, Slot: CachePages},                           // no such slot
		{Operation: OperationStat, Slot: 1},                                              // a slot where none is used
	} {
		if EncodeRequest(request, 1, &message, nil) {
			t.Fatalf("encoded %#v", request)
		}
	}
	if EncodeRequest(Request{Operation: OperationMount}, 0, &message, nil) {
		t.Fatal("encoded an uncorrelated request")
	}
	if EncodeReply(Reply{Operation: OperationStat, Status: ramfs.LastStatus + 1}, 1, &message, nil) {
		t.Fatal("encoded an unknown status")
	}
}

// Every field an attacker controls is checked: a service or a VFS that
// receives a damaged message refuses it instead of acting on it.
func TestDecodeRefusesMalformedMessages(t *testing.T) {
	var valid ipc.Message
	if !EncodeRequest(Request{Operation: OperationOpen, Parent: 1, Name: []byte("name")}, 3, &valid, nil) {
		t.Fatal("encode")
	}
	damage := []func(*ipc.Message){
		func(m *ipc.Message) { m.ProtocolID++ },
		func(m *ipc.Message) { m.Version++ },
		func(m *ipc.Message) { m.Kind = ipc.KindReply },
		func(m *ipc.Message) { m.Correlation = 0 },
		func(m *ipc.Message) { m.HandleCount = 1 },
		func(m *ipc.Message) { m.Payload[0] = 0 },
		func(m *ipc.Message) { m.Payload[0] = byte(OperationLink + 1) },
		func(m *ipc.Message) { m.Payload[1] = 200 },
		func(m *ipc.Message) { m.Payload[3] = 1 },
		func(m *ipc.Message) { m.Payload[2] = 1 }, // a name in the page, with no page
		func(m *ipc.Message) { m.Payload[2] = 2 },
		func(m *ipc.Message) { m.Payload[4] = 1 }, // a slot on an open
		func(m *ipc.Message) { m.Payload[37] = 1 },
		func(m *ipc.Message) { m.PayloadSize++ },
		func(m *ipc.Message) { m.PayloadSize = requestHeader - 1 },
		func(m *ipc.Message) { m.Payload[requestHeader] = '/' },
	}
	for index, apply := range damage {
		message := valid
		apply(&message)
		if _, ok := DecodeRequest(&message, nil, nil); ok {
			t.Fatalf("damage %d accepted", index)
		}
	}
	var reply ipc.Message
	if !EncodeReply(Reply{Operation: OperationStat, Kind: ramfs.KindFile, Value: 1}, 3, &reply, nil) {
		t.Fatal("encode reply")
	}
	for index, apply := range []func(*ipc.Message){
		func(m *ipc.Message) { m.Payload[1] = byte(ramfs.LastStatus + 1) },
		func(m *ipc.Message) { m.Payload[2] = byte(ramfs.LastKind + 1) },
		func(m *ipc.Message) { m.Payload[unixOffset+2] = 1 }, // Unix metadata whose mode is no file
		func(m *ipc.Message) { m.Payload[unixOffset+2] = 8 },
		func(m *ipc.Message) { m.Payload[unixOffset+4] = 1 }, // an owner with no metadata
		func(m *ipc.Message) { m.Payload[5] = 1 },
		func(m *ipc.Message) { m.Payload[30] = 1 },
		func(m *ipc.Message) { m.Payload[52], m.Payload[53], m.Payload[54], m.Payload[55] = 0, 202, 154, 59 },
		func(m *ipc.Message) { m.Kind = ipc.KindRequest },
		func(m *ipc.Message) { m.PayloadSize-- },
	} {
		message := reply
		apply(&message)
		if _, ok := DecodeReply(&message, nil, nil); ok {
			t.Fatalf("reply damage %d accepted", index)
		}
	}
}

func TestFilesystemInfoRoundTripAndValidation(t *testing.T) {
	info := ramfs.FilesystemInfo{Type: ramfs.FilesystemFAT32, TotalBytes: 12 << 30, FreeBytes: 7 << 30, AvailableBytes: 6 << 30, CapacityAvailable: true}
	info.SetVolumeName([]byte("PERSIST"))
	var message ipc.Message
	if !EncodeReply(Reply{Operation: OperationFilesystemInfo, Status: ramfs.StatusOK, Filesystem: info, Name: info.Name()}, 8, &message, nil) {
		t.Fatal("encode")
	}
	decoded, ok := DecodeReply(&message, nil, new([ramfs.MaxName]byte))
	if !ok || decoded.Filesystem != info || string(decoded.Name) != "PERSIST" {
		t.Fatalf("decoded=%+v ok=%v", decoded, ok)
	}
	bad := message
	binary.LittleEndian.PutUint64(bad.Payload[64:], info.TotalBytes+1)
	if _, ok := DecodeReply(&bad, nil, new([ramfs.MaxName]byte)); ok {
		t.Fatal("invalid capacity accepted")
	}
	bad = message
	bad.Payload[82] = 1
	if _, ok := DecodeReply(&bad, nil, new([ramfs.MaxName]byte)); ok {
		t.Fatal("nonzero reserved byte accepted")
	}
}

// refusedVolume is a volume whose filesystem was not accepted.
type refusedVolume struct{ flushed bool }

func (*refusedVolume) Root() (ramfs.NodeID, ramfs.Status) { return 0, ramfs.StatusIOError }
func (*refusedVolume) OpenName(ramfs.NodeID, ramfs.Name) (ramfs.NodeID, ramfs.Status) {
	return 0, ramfs.StatusIOError
}
func (*refusedVolume) CreateName(ramfs.NodeID, ramfs.Name) (ramfs.NodeID, ramfs.Status) {
	return 0, ramfs.StatusIOError
}
func (*refusedVolume) MkdirName(ramfs.NodeID, ramfs.Name) (ramfs.NodeID, ramfs.Status) {
	return 0, ramfs.StatusIOError
}
func (*refusedVolume) Read(ramfs.NodeID, uint64, []byte) (int, ramfs.Status) {
	return 1 << 20, ramfs.StatusOK // a backend reporting more than it could have read
}
func (*refusedVolume) Write(ramfs.NodeID, uint64, []byte) (int, ramfs.Status) {
	return 0, ramfs.StatusIOError
}
func (*refusedVolume) Truncate(ramfs.NodeID, uint64) ramfs.Status { return ramfs.StatusIOError }
func (*refusedVolume) Stat(ramfs.NodeID) (ramfs.Stat, ramfs.Status) {
	return ramfs.Stat{}, ramfs.StatusIOError
}
func (*refusedVolume) ReadDir(ramfs.NodeID, int) (ramfs.Entry, int, ramfs.Status) {
	return ramfs.Entry{}, -1, ramfs.StatusOK // a cursor that cannot be sent
}
func (*refusedVolume) RenameName(ramfs.NodeID, ramfs.NodeID, ramfs.Name) ramfs.Status {
	return ramfs.StatusIOError
}
func (*refusedVolume) ReplaceName(ramfs.NodeID, ramfs.NodeID, ramfs.Name) ramfs.Status {
	return ramfs.StatusPermissionDenied
}
func (*refusedVolume) UnlinkName(ramfs.NodeID, ramfs.Name) ramfs.Status { return ramfs.StatusIOError }
func (volume *refusedVolume) Flush() bool                               { volume.flushed = true; return true }

func TestServeReportsWhatTheVolumeCannotDo(t *testing.T) {
	var name [ramfs.MaxName]byte
	cache := make([]byte, CacheSize)
	volume := &refusedVolume{}
	if reply := Serve(volume, Request{Operation: OperationMount}, cache, &name); reply.Status != ramfs.StatusIOError {
		t.Fatalf("mount of a refused volume = %d", reply.Status)
	}
	if reply := Serve(volume, Request{Operation: OperationRead, Size: 8}, cache, &name); reply.Status != ramfs.StatusIOError || reply.Value != 0 {
		t.Fatalf("overlong read = %d, %d bytes", reply.Status, reply.Value)
	}
	if reply := Serve(volume, Request{Operation: OperationRead, Size: 8}, nil, &name); reply.Status != ramfs.StatusIOError {
		t.Fatalf("read without a cache = %d", reply.Status)
	}
	if reply := Serve(volume, Request{Operation: OperationReadDir}, cache, &name); reply.Status != ramfs.StatusIOError {
		t.Fatalf("unsendable cursor = %d", reply.Status)
	}
	if reply := Serve(volume, Request{Operation: OperationOpen}, cache, &name); reply.Status != ramfs.StatusInvalidArgument {
		t.Fatalf("open without a name = %d", reply.Status)
	}
	if reply := Serve(volume, Request{Operation: OperationReplace, Node: 5, Parent: 1, Name: []byte("doc")}, cache, &name); reply.Status != ramfs.StatusPermissionDenied {
		t.Fatalf("replace did not reach the volume: %d", reply.Status)
	}
	if reply := Serve(volume, Request{Operation: OperationFlush}, cache, &name); reply.Status != ramfs.StatusOK || !volume.flushed {
		t.Fatal("flush did not reach the device")
	}
}

// A transfer moves exactly the bytes at its offset's place in its slot and
// the slots after it, and never past the cache.
func TestSlotBytesStayInTheCache(t *testing.T) {
	cache := make([]byte, CacheSize)
	bytes, ok := SlotBytes(cache, Request{Operation: OperationWrite, Offset: 3*PageSize + 100, Size: 50, Slot: 2})
	if !ok || len(bytes) != 50 || &bytes[0] != &cache[2*PageSize+100] {
		t.Fatal("write bytes not at the offset within slot 2")
	}
	for _, request := range []Request{
		{Operation: OperationRead, Size: PageSize, Slot: CachePages},
		{Operation: OperationRead, Offset: PageSize - 1, Size: 2, Slot: CachePages - 1},
		{Operation: OperationRead, Size: CacheSize + 1},
		{Operation: OperationStat},
	} {
		if _, ok := SlotBytes(cache, request); ok {
			t.Fatalf("accepted %#v", request)
		}
	}
	spanning, ok := SlotBytes(cache, Request{Operation: OperationRead, Offset: 7 * PageSize, Size: 4 * PageSize, Slot: 5})
	if !ok || len(spanning) != 4*PageSize || &spanning[0] != &cache[5*PageSize] {
		t.Fatal("a read spanning four slots")
	}
	if _, ok := SlotBytes(cache[:PageSize], Request{Operation: OperationRead, Size: 1}); ok {
		t.Fatal("accepted a cache of the wrong size")
	}
}

// TestLongNamesTravelThroughTheNamePage covers names past what a message
// holds: they go through the page after the slots, and the receiver works on
// its own copy.
func TestLongNamesTravelThroughTheNamePage(t *testing.T) {
	cache := make([]byte, CacheSize)
	var name, copied [ramfs.MaxName]byte
	long := bytes.Repeat([]byte{'n'}, ramfs.MaxName)
	var message ipc.Message
	if !EncodeRequest(Request{Operation: OperationCreate, Parent: 1, Name: long}, 9, &message, cache) {
		t.Fatal("a native maximum name was not encoded")
	}
	if message.PayloadSize != requestHeader || !bytes.Equal(cache[NamePage*PageSize:NamePage*PageSize+len(long)], long) {
		t.Fatalf("payload %d; the name is not in the name page", message.PayloadSize)
	}
	if EncodeRequest(Request{Operation: OperationCreate, Parent: 1, Name: long}, 9, &message, nil) {
		t.Fatal("a long name encoded without a cache")
	}
	EncodeRequest(Request{Operation: OperationCreate, Parent: 1, Name: long}, 9, &message, cache)
	request, ok := DecodeRequest(&message, cache, &name)
	if !ok || !bytes.Equal(request.Name, long) {
		t.Fatal("long name did not round trip")
	}
	// The copy is the receiver's: changing the page afterwards changes nothing.
	cache[NamePage*PageSize] = 'x'
	if request.Name[0] != 'n' {
		t.Fatal("the decoded name aliases the shared page")
	}
	cache[NamePage*PageSize] = '/'
	if _, ok := DecodeRequest(&message, cache, &name); ok {
		t.Fatal("a name with a slash in the page accepted")
	}
	if _, ok := DecodeRequest(&message, nil, &name); ok {
		t.Fatal("a name in the page decoded without the page")
	}
	short := bytes.Repeat([]byte{'s'}, maxRequestName)
	if !EncodeRequest(Request{Operation: OperationOpen, Parent: 1, Name: short}, 9, &message, nil) || message.PayloadSize != ipc.MaxPayload {
		t.Fatal("a name that fits the message did not stay in it")
	}
	listed := bytes.Repeat([]byte{'l'}, maxReplyName+1)
	if !EncodeReply(Reply{Operation: OperationReadDir, Kind: ramfs.KindFile, Name: listed}, 4, &message, cache) {
		t.Fatal("a long listed name was not encoded")
	}
	reply, ok := DecodeReply(&message, cache, &copied)
	if !ok || !bytes.Equal(reply.Name, listed) {
		t.Fatal("long listed name did not round trip")
	}
	message.Payload[3] = maxReplyName // claims the page for a name that fits
	if _, ok := DecodeReply(&message, cache, &copied); ok {
		t.Fatal("a short name in the page accepted")
	}
}

// Every metadata change reaches the service as it was sent.
func TestMetadataRequestRoundTrip(t *testing.T) {
	modified := ramfs.Timestamp{Seconds: 1_600_000_000, Nanoseconds: 9, Available: true}
	accessed := ramfs.Timestamp{Seconds: 0, Nanoseconds: 4, Available: true}
	for _, change := range []ramfs.MetadataChange{
		{Mask: ramfs.MetadataModified | ramfs.MetadataReadOnly, Modified: modified, ReadOnly: true},
		{Mask: ramfs.MetadataReadOnly},
		{Mask: ramfs.MetadataMode | ramfs.MetadataUID | ramfs.MetadataGID | ramfs.MetadataAccessed | ramfs.MetadataModified,
			Mode: 0o6754, UID: ^uint32(0), GID: 0x80000000, Accessed: accessed, Modified: modified},
		{},
	} {
		var message ipc.Message
		if !EncodeRequest(MetadataRequest(7, change), 1, &message, nil) {
			t.Fatalf("%+v: encode refused", change)
		}
		request, ok := DecodeRequest(&message, nil, nil)
		if !ok {
			t.Fatalf("%+v: decode refused", change)
		}
		if decoded, valid := MetadataChangeOf(request); !valid || decoded != change || request.Node != 7 {
			t.Fatalf("%+v: decoded %+v %v", change, decoded, valid)
		}
	}
	var message ipc.Message
	if !EncodeRequest(MetadataRequest(7, ramfs.MetadataChange{}), 1, &message, nil) {
		t.Fatal("encode no-op")
	}
	message.Payload[86] = 8
	if _, ok := DecodeRequest(&message, nil, nil); ok {
		t.Fatal("unknown metadata flags accepted")
	}
}

func TestDirectoryBatchReplyRoundTrip(t *testing.T) {
	var message ipc.Message
	reply := Reply{Operation: OperationReadDirBatch, Value: 4000, Cursor: 77, Count: 50, End: true}
	if !EncodeReply(reply, 3, &message, nil) {
		t.Fatal("encode")
	}
	decoded, ok := DecodeReply(&message, nil, nil)
	if !ok || decoded.Value != 4000 || decoded.Cursor != 77 || decoded.Count != 50 || !decoded.End {
		t.Fatalf("decoded %+v", decoded)
	}
	if EncodeReply(Reply{Operation: OperationStat, Count: 1}, 3, &message, nil) || EncodeReply(Reply{Operation: OperationStat, End: true}, 3, &message, nil) {
		t.Fatal("encoded batch fields on another operation")
	}
	if !EncodeReply(Reply{Operation: OperationStat}, 3, &message, nil) {
		t.Fatal("encode stat")
	}
	for _, offset := range []int{6, 30} {
		damaged := message
		damaged.Payload[offset] = 1
		if _, ok := DecodeReply(&damaged, nil, nil); ok {
			t.Fatalf("batch field at %d accepted on a stat", offset)
		}
	}
	if !EncodeReply(reply, 3, &message, nil) {
		t.Fatal("encode")
	}
	message.Payload[30] = 2
	if _, ok := DecodeReply(&message, nil, nil); ok {
		t.Fatal("unknown end flag accepted")
	}
}
