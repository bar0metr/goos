package fsproto

// QA acceptance tests for M7 X05/X01 at the VFS filesystem-service wire
// boundary: malformed xattr requests, previous-version refusal, reserved
// bytes, attachment capacity bounds and exact slot transfer.

import (
	"bytes"
	"goos/kernel/ipc"
	"goos/kernel/ramfs"
	"testing"
)

func TestAcceptanceFSProtoXattrVersionAndReserved(t *testing.T) {
	cache := make([]byte, CacheSize)
	var message ipc.Message
	request := Request{Operation: OperationSetXattr, Node: 7, Name: []byte("user.a"), Size: 5, Slot: 2, XattrFlags: ramfs.XattrCreate}
	if !EncodeRequest(request, 9, &message, cache) || message.Version != 17 {
		t.Fatalf("valid set encode: version=%d", message.Version)
	}
	var name [ramfs.MaxName]byte
	decoded, ok := DecodeRequest(&message, cache, &name)
	if !ok || decoded.Operation != request.Operation || decoded.Size != 5 || decoded.Slot != 2 ||
		decoded.XattrFlags != ramfs.XattrCreate || !bytes.Equal(decoded.Name, request.Name) {
		t.Fatalf("round trip = %+v ok=%v", decoded, ok)
	}
	// Previous fsproto version 16 must be refused in both directions.
	old := message
	old.Version = 16
	if _, ok := DecodeRequest(&old, cache, &name); ok {
		t.Fatal("fsproto version 16 xattr request accepted")
	}
	if !EncodeReply(Reply{Operation: OperationGetXattr, Status: ramfs.StatusOK, Value: 5}, 2, &message, nil) {
		t.Fatal("get reply encode")
	}
	old = message
	old.Version = 16
	if _, ok := DecodeReply(&old, nil, &name); ok {
		t.Fatal("fsproto version 16 xattr reply accepted")
	}
	// Every reserved/independent field of the xattr header must be zero or
	// the right shape. Payload byte 37 is reserved and 36 is the flags byte
	// on SetXattr only.
	if !EncodeRequest(request, 9, &message, cache) {
		t.Fatal("re-encode set")
	}
	for _, mutate := range []func(*ipc.Message){
		func(m *ipc.Message) { m.Payload[37] = 1 },
		func(m *ipc.Message) { m.Payload[36] = 4 },
		func(m *ipc.Message) { m.Payload[36] = byte(ramfs.XattrCreate) | 0x80 },
	} {
		damaged := message
		mutate(&damaged)
		if _, ok := DecodeRequest(&damaged, cache, &name); ok {
			t.Fatal("reserved/unknown xattr header byte accepted")
		}
	}
	if !EncodeRequest(Request{Operation: OperationStat, Node: 7}, 1, &message, cache) {
		t.Fatal("base stat request encode")
	}
	damaged := message
	damaged.Payload[36] = byte(ramfs.XattrCreate)
	if _, ok := DecodeRequest(&damaged, cache, &name); ok {
		t.Fatal("xattr flags byte accepted on operation Stat")
	}
}

func TestAcceptanceFSProtoXattrShapeAndAttachmentBounds(t *testing.T) {
	cache := make([]byte, CacheSize)
	bad := []Request{
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 1, Slot: CachePages},                        // slot outside cache
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: ramfs.MaxXattrValue, Slot: CachePages - 15}, // 65536 > 15 pages
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 1, Slot: 1, Offset: 1},                      // xattr offset must be zero
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: ramfs.MaxXattrValue + 1},                    // above XATTR_SIZE_MAX
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 1, Parent: 3},                               // parent is not an xattr field
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: 1, XattrFlags: ramfs.XattrCreate},
		{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a\x00b"), Size: 1},
		{Operation: OperationGetXattr, Node: 7, Name: make([]byte, ramfs.MaxXattrName+1), Size: 1},
		{Operation: OperationListXattr, Node: 7, Name: []byte("user.a")},
		{Operation: OperationListXattr, Node: 7, Size: 1, XattrFlags: ramfs.XattrCreate},
		{Operation: OperationSetXattr, Node: 7, Name: []byte("user.a"), XattrFlags: 4},
		{Operation: OperationSetXattr, Node: 7, Name: nil, Size: 1},
		{Operation: OperationRemoveXattr, Node: 7, Name: []byte("user.a"), Size: 1},
		{Operation: OperationRemoveXattr, Node: 7, Name: []byte("user.a"), XattrFlags: ramfs.XattrCreate},
		{Operation: OperationRemoveXattr, Node: 7, Name: []byte("user.a"), Slot: 1},
		{Operation: OperationRemoveXattr, Node: 7},
	}
	for index, request := range bad {
		var message ipc.Message
		if EncodeRequest(request, 1, &message, cache) {
			t.Fatalf("malformed xattr request %d encoded: %+v", index, request)
		}
	}
	// The largest legal value/list capacity fits exactly from the last 16
	// pages of the shared cache; one more page is outside the cache.
	var message ipc.Message
	edge := Request{Operation: OperationGetXattr, Node: 7, Name: []byte("user.a"), Size: ramfs.MaxXattrValue, Slot: CachePages - 16}
	if !EncodeRequest(edge, 1, &message, cache) {
		t.Fatal("maximum xattr capacity at the cache end refused")
	}
	var name [ramfs.MaxName]byte
	if decoded, ok := DecodeRequest(&message, cache, &name); !ok || decoded.Size != ramfs.MaxXattrValue || decoded.Slot != CachePages-16 {
		t.Fatalf("maximum request decode = %+v ok=%v", decoded, ok)
	}
	// Zero-capacity probes name no slot; a nonzero slot with zero capacity
	// is not a valid request.
	for _, operation := range []Operation{OperationGetXattr, OperationListXattr} {
		request := Request{Operation: operation, Node: 7, Size: 0, Slot: 1}
		if operation == OperationGetXattr {
			request.Name = []byte("user.a")
		}
		if EncodeRequest(request, 1, &message, cache) {
			t.Fatalf("zero-capacity %d with slot 1 encoded", operation)
		}
		request.Slot = 0
		if !EncodeRequest(request, 1, &message, cache) {
			t.Fatalf("zero-capacity probe %d refused", operation)
		}
	}
	// Both flags together are a valid wire value now: the backend decides
	// existing (AlreadyExists) versus missing (NoAttr).
	both := Request{Operation: OperationSetXattr, Node: 7, Name: []byte("user.both"), Size: 1, Slot: 0, XattrFlags: ramfs.XattrCreate | ramfs.XattrReplace}
	if !EncodeRequest(both, 1, &message, cache) {
		t.Fatal("both xattr flags refused by wire")
	}
	if decoded, ok := DecodeRequest(&message, cache, &name); !ok || decoded.XattrFlags != both.XattrFlags {
		t.Fatalf("both flags decode = %+v ok=%v", decoded, ok)
	}
	// SlotBytes exposes exactly the named cache bytes for a valid transfer.
	transfer := Request{Operation: OperationSetXattr, Node: 7, Name: []byte("user.a"), Size: 5, Slot: 3}
	copy(cache[3*PageSize:], []byte("value"))
	if !EncodeRequest(transfer, 1, &message, cache) {
		t.Fatal("transfer encode")
	}
	bytes5, ok := SlotBytes(cache, transfer)
	if !ok || len(bytes5) != 5 || string(bytes5) != "value" {
		t.Fatalf("SlotBytes = %q ok=%v", bytes5, ok)
	}
}
