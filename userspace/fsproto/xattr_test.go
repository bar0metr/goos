package fsproto

import (
	"bytes"
	"goos/kernel/ipc"
	"goos/kernel/ramfs"
	"testing"
)

type xattrVolumeFake struct {
	refusedVolume
	entries   map[ramfs.NodeID]map[string][]byte
	lastFlags ramfs.XattrFlags
	sets      int
	removes   int
}

func newXattrVolumeFake() *xattrVolumeFake {
	return &xattrVolumeFake{entries: make(map[ramfs.NodeID]map[string][]byte)}
}

func (volume *xattrVolumeFake) GetXattr(id ramfs.NodeID, name []byte, target []byte) (int, ramfs.Status) {
	value, ok := volume.entries[id][string(name)]
	if !ok {
		return 0, ramfs.StatusNoAttr
	}
	if len(value) > len(target) {
		return len(value), ramfs.StatusOK
	}
	copy(target, value)
	return len(value), ramfs.StatusOK
}

func (volume *xattrVolumeFake) ListXattr(id ramfs.NodeID, target []byte) (int, ramfs.Status) {
	total := 0
	for name := range volume.entries[id] {
		total += len(name) + 1
	}
	if total > len(target) {
		return total, ramfs.StatusOK
	}
	used := 0
	for name := range volume.entries[id] {
		used += copy(target[used:], name)
		target[used] = 0
		used++
	}
	return used, ramfs.StatusOK
}

func (volume *xattrVolumeFake) SetXattr(id ramfs.NodeID, name []byte, value []byte, flags ramfs.XattrFlags) ramfs.Status {
	if volume.entries[id] == nil {
		volume.entries[id] = make(map[string][]byte)
	}
	_, exists := volume.entries[id][string(name)]
	if flags&ramfs.XattrCreate != 0 && exists {
		return ramfs.StatusAlreadyExists
	}
	if flags&ramfs.XattrReplace != 0 && !exists {
		return ramfs.StatusNoAttr
	}
	volume.entries[id][string(name)] = append([]byte{}, value...)
	volume.lastFlags = flags
	volume.sets++
	return ramfs.StatusOK
}

func (volume *xattrVolumeFake) RemoveXattr(id ramfs.NodeID, name []byte) ramfs.Status {
	if _, ok := volume.entries[id][string(name)]; !ok {
		return ramfs.StatusNoAttr
	}
	delete(volume.entries[id], string(name))
	volume.removes++
	return ramfs.StatusOK
}

func TestXattrRequestRoundTrip(t *testing.T) {
	cache := make([]byte, CacheSize)
	requests := []Request{
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 5, Slot: 3},
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a")},
		{Operation: OperationListXattr, Node: 7, Size: ramfs.MaxXattrList, Slot: 110},
		{Operation: OperationSetXattr, Node: 7, Name: []byte("trusted.b"), Size: 4, Slot: 1, XattrFlags: ramfs.XattrCreate | ramfs.XattrReplace},
		{Operation: OperationSetXattr, Node: 7, Name: []byte("security.x"), XattrFlags: ramfs.XattrReplace},
		{Operation: OperationSetXattr, Node: 7, Name: []byte("user.a/b"), Size: 0},
		{Operation: OperationRemoveXattr, Node: 7, Name: []byte("system.posix_acl_access")},
	}
	// Both flags together is a valid wire value; the backend decides whether
	// the attribute exists.
	for _, request := range requests {
		var message ipc.Message
		if !EncodeRequest(request, 42, &message, cache) || message.Version != 17 {
			t.Fatalf("encode %+v version=%d", request, message.Version)
		}
		decoded, ok := DecodeRequest(&message, cache, new([ramfs.MaxName]byte))
		if !ok || decoded.Operation != request.Operation || decoded.Node != request.Node || decoded.Size != request.Size ||
			decoded.Slot != request.Slot || decoded.XattrFlags != request.XattrFlags || !bytes.Equal(decoded.Name, request.Name) {
			t.Fatalf("round trip %+v = %+v ok=%v", request, decoded, ok)
		}
	}
	long := make([]byte, ramfs.MaxXattrName)
	for index := range long {
		long[index] = 'n'
	}
	copy(long, "user.")
	var message ipc.Message
	if !EncodeRequest(Request{Operation: OperationGetXattr, Node: 7, Name: long, Size: 1, Slot: 0}, 5, &message, cache) {
		t.Fatal("long name encode")
	}
	var name [ramfs.MaxName]byte
	decoded, ok := DecodeRequest(&message, cache, &name)
	if !ok || !bytes.Equal(decoded.Name, long) {
		t.Fatalf("long name round trip ok=%v", ok)
	}
}

func TestXattrRequestRefusesMalformed(t *testing.T) {
	cache := make([]byte, CacheSize)
	both := ramfs.XattrCreate | ramfs.XattrReplace
	for index, request := range []Request{
		{Operation: OperationGetXattr, Node: 7},
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 1, Slot: CachePages},
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 1, Slot: 0, XattrFlags: ramfs.XattrCreate},
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: ramfs.MaxXattrValue + 1, Slot: 0},
		{Operation: OperationGetXattr, Node: 7, Name: make([]byte, ramfs.MaxXattrName+1), Size: 1, Slot: 0},
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a\x00b"), Size: 1, Slot: 0},
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 1, Slot: 0, Parent: 3},
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: PageSize + 1, Slot: CachePages - 1},
		{Operation: OperationListXattr, Node: 7, Name: []byte("user.a")},
		{Operation: OperationSetXattr, Node: 7, Name: []byte("user.a"), XattrFlags: 4},
		{Operation: OperationRemoveXattr, Node: 7, Name: []byte("user.a"), Size: 1, Slot: 0},
		{Operation: OperationRemoveXattr, Node: 7, Name: []byte("user.a"), XattrFlags: ramfs.XattrCreate},
		{Operation: OperationRemoveXattr, Node: 7},
	} {
		var message ipc.Message
		if EncodeRequest(request, 1, &message, cache) {
			t.Fatalf("malformed %d encoded: %+v", index, request)
		}
	}
	// Reserved byte and previous version are refused by the decoder.
	var valid ipc.Message
	if !EncodeRequest(Request{Operation: OperationSetXattr, Node: 7, Name: []byte("user.a"), Size: 4, Slot: 2, XattrFlags: ramfs.XattrCreate}, 9, &valid, cache) {
		t.Fatal("encode")
	}
	for index, mutate := range []func(*ipc.Message){
		func(m *ipc.Message) { m.Version = 16 },
		func(m *ipc.Message) { m.Payload[37] = 1 },
		func(m *ipc.Message) { m.Payload[36] = byte(both) | 4 },
		func(m *ipc.Message) { m.Payload[36] = 4 },
		func(m *ipc.Message) { m.Payload[32] = 0 },
	} {
		damaged := valid
		mutate(&damaged)
		if _, ok := DecodeRequest(&damaged, cache, new([ramfs.MaxName]byte)); ok {
			t.Fatalf("malformed message %d accepted", index)
		}
	}
	// The flags byte belongs to SetXattr only.
	if !EncodeRequest(Request{Operation: OperationStat, Node: 7}, 1, &valid, cache) {
		t.Fatal("stat encode")
	}
	valid.Payload[36] = byte(ramfs.XattrCreate)
	if _, ok := DecodeRequest(&valid, cache, new([ramfs.MaxName]byte)); ok {
		t.Fatal("xattr flags on stat accepted")
	}
}

func TestServeXattr(t *testing.T) {
	cache := make([]byte, CacheSize)
	var name [ramfs.MaxName]byte
	volume := newXattrVolumeFake()
	volume.entries[7] = map[string][]byte{"user.a": []byte("value"), "user.empty": {}}
	// Get full and short buffer; a short buffer gets the required total and no
	// value bytes.
	short := Request{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 2, Slot: 0}
	for index := 0; index < PageSize; index++ {
		cache[index] = 0xaa
	}
	reply := Serve(volume, short, cache, &name)
	if reply.Status != ramfs.StatusOK || reply.Value != 5 || cache[0] != 0 || cache[1] != 0 || cache[2] != 0xaa {
		t.Fatalf("short get = %+v cache=%v", reply, cache[:4])
	}
	full := Request{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 8, Slot: 1}
	reply = Serve(volume, full, cache, &name)
	if reply.Status != ramfs.StatusOK || reply.Value != 5 || string(cache[PageSize:PageSize+5]) != "value" {
		t.Fatalf("get = %+v %q", reply, cache[PageSize:PageSize+5])
	}
	empty := Request{Operation: OperationGetXattr, Node: 7, Name: []byte("user.empty"), Size: 1, Slot: 0}
	if reply := Serve(volume, empty, cache, &name); reply.Status != ramfs.StatusOK || reply.Value != 0 {
		t.Fatalf("empty get = %+v", reply)
	}
	missing := Request{Operation: OperationGetXattr, Node: 7, Name: []byte("user.missing"), Size: 1, Slot: 0}
	if reply := Serve(volume, missing, cache, &name); reply.Status != ramfs.StatusNoAttr || reply.Value != 0 {
		t.Fatalf("missing get = %+v", reply)
	}
	probe := Request{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a")}
	if reply := Serve(volume, probe, cache, &name); reply.Status != ramfs.StatusOK || reply.Value != 5 {
		t.Fatalf("probe get = %+v", reply)
	}
	// List names, short list and empty list.
	volume.entries[8] = map[string][]byte{"user.x": {}, "trusted.k": {}}
	list := Request{Operation: OperationListXattr, Node: 8, Size: 64, Slot: 4}
	reply = Serve(volume, list, cache, &name)
	if reply.Status != ramfs.StatusOK || !bytes.Contains(cache[4*PageSize:4*PageSize+int(reply.Value)], []byte("user.x\x00")) {
		t.Fatalf("list = %+v", reply)
	}
	shortList := Request{Operation: OperationListXattr, Node: 8, Size: 3, Slot: 4}
	reply = Serve(volume, shortList, cache, &name)
	if reply.Status != ramfs.StatusOK || reply.Value != 17 || cache[4*PageSize] != 0 {
		t.Fatalf("short list = %+v", reply)
	}
	emptyList := Request{Operation: OperationListXattr, Node: 9}
	if reply := Serve(volume, emptyList, cache, &name); reply.Status != ramfs.StatusOK || reply.Value != 0 {
		t.Fatalf("empty list = %+v", reply)
	}
	// Set with flags and empty value; remove, including a missing attribute.
	set := Request{Operation: OperationSetXattr, Node: 7, Name: []byte("user.b"), Size: 3, Slot: 2, XattrFlags: ramfs.XattrCreate}
	copy(cache[2*PageSize:], []byte("new"))
	reply = Serve(volume, set, cache, &name)
	if reply.Status != ramfs.StatusOK || string(volume.entries[7]["user.b"]) != "new" || volume.lastFlags != ramfs.XattrCreate {
		t.Fatalf("set = %+v %q flags=%d", reply, volume.entries[7]["user.b"], volume.lastFlags)
	}
	setEmpty := Request{Operation: OperationSetXattr, Node: 7, Name: []byte("user.z"), XattrFlags: ramfs.XattrReplace}
	if reply := Serve(volume, setEmpty, cache, &name); reply.Status != ramfs.StatusNoAttr {
		t.Fatalf("replace missing = %+v", reply)
	}
	if reply := Serve(volume, Request{Operation: OperationSetXattr, Node: 7, Name: []byte("user.z")}, cache, &name); reply.Status != ramfs.StatusOK || volume.entries[7]["user.z"] == nil || len(volume.entries[7]["user.z"]) != 0 {
		t.Fatalf("set empty = %+v", reply)
	}
	remove := Request{Operation: OperationRemoveXattr, Node: 7, Name: []byte("user.b")}
	if reply := Serve(volume, remove, cache, &name); reply.Status != ramfs.StatusOK || volume.removes != 1 {
		t.Fatalf("remove = %+v", reply)
	}
	if reply := Serve(volume, remove, cache, &name); reply.Status != ramfs.StatusNoAttr {
		t.Fatalf("remove missing = %+v", reply)
	}
	// A base volume that does not implement xattrVolume stays unsupported.
	plain := &refusedVolume{}
	for _, request := range []Request{
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a")},
		{Operation: OperationListXattr, Node: 7},
		{Operation: OperationSetXattr, Node: 7, Name: []byte("user.a")},
		{Operation: OperationRemoveXattr, Node: 7, Name: []byte("user.a")},
	} {
		if reply := Serve(plain, request, cache, &name); reply.Status != ramfs.StatusUnsupported {
			t.Fatalf("plain %+v = %+v", request, reply)
		}
	}
}

func TestXattrReplyValidation(t *testing.T) {
	var message ipc.Message
	for _, reply := range []Reply{
		{Operation: OperationGetXattr, Status: ramfs.StatusOK, Value: ramfs.MaxXattrValue},
		{Operation: OperationListXattr, Status: ramfs.StatusOK, Value: 0},
		{Operation: OperationSetXattr, Status: ramfs.StatusOK},
		{Operation: OperationRemoveXattr, Status: ramfs.StatusNoAttr},
	} {
		if !EncodeReply(reply, 1, &message, nil) {
			t.Fatalf("valid reply refused: %+v", reply)
		}
		if _, ok := DecodeReply(&message, nil, new([ramfs.MaxName]byte)); !ok {
			t.Fatalf("valid reply not decoded: %+v", reply)
		}
	}
	for _, reply := range []Reply{
		{Operation: OperationGetXattr, Status: ramfs.StatusOK, Value: ramfs.MaxXattrValue + 1},
		{Operation: OperationGetXattr, Status: ramfs.StatusOK, Name: []byte("user.a")},
		{Operation: OperationSetXattr, Status: ramfs.StatusOK, Value: 1},
		{Operation: OperationRemoveXattr, Status: ramfs.StatusOK, Value: 1},
	} {
		if EncodeReply(reply, 1, &message, nil) {
			t.Fatalf("malformed reply encoded: %+v", reply)
		}
	}
	if !EncodeReply(Reply{Operation: OperationGetXattr, Status: ramfs.StatusOK, Value: 4}, 2, &message, nil) {
		t.Fatal("encode")
	}
	message.Version = 16
	if _, ok := DecodeReply(&message, nil, new([ramfs.MaxName]byte)); ok {
		t.Fatal("version 16 reply accepted")
	}
}
