package main

import (
	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"testing"
)

func xattrWireMessage(t *testing.T, request vfs.Request) ipc.Message {
	t.Helper()
	message, ok := vfs.EncodeRequest(request, 1)
	if !ok {
		t.Fatalf("encode xattr request: %+v", request)
	}
	count := request.AttachedCount()
	if count > ipc.MaxAttachedHandles {
		t.Fatalf("too many attachments: %d", count)
	}
	message.HandleCount = uint8(count)
	for index := 0; index < count; index++ {
		message.Handles[index] = handle.ID(7 + index)
	}
	return message
}

// The parallel read driver admits only canonical stat/open/read forms. Every
// xattr request, including the two-attachment value form, stays on the serial
// owner path where mapXattrObject validates and maps the attached object and
// closeAttached retires every handle on success and error alike.
func TestXattrRequestsStayOnSerialAttachmentPath(t *testing.T) {
	requests := []vfs.Request{
		{Operation: vfs.OperationGetXattr, Path: []byte("/f"), Target: []byte("user.a")},
		{Operation: vfs.OperationGetXattr, Path: []byte("/f"), Target: []byte("user.a"), Size: 4, XattrData: true},
		{Operation: vfs.OperationListXattr, Handle: 3, Size: 8, XattrData: true},
		{Operation: vfs.OperationSetXattr, Path: []byte("/f"), Target: []byte("trusted.k"), Size: 3, XattrData: true, XattrFlags: ramfs.XattrCreate},
		{Operation: vfs.OperationRemoveXattr, Handle: 3, Target: []byte("user.a")},
	}
	for _, request := range requests {
		if _, valid := parallelRead(xattrWireMessage(t, request)); valid {
			t.Fatalf("xattr request admitted to parallel read path: %+v", request)
		}
	}
	// The value attachment is the second handle after a long-path object.
	longPath := make([]byte, 230)
	longPath[0] = '/'
	for index := 1; index < len(longPath); index++ {
		longPath[index] = 'p'
	}
	attached := vfs.Request{Operation: vfs.OperationSetXattr, Path: longPath, Target: []byte("user.a"), Size: 3, XattrData: true, PathsAttached: true}
	if attached.AttachedCount() != 2 || vfs.FitsInline(attached) {
		t.Fatalf("fixture must attach path object and value object: count=%d inline=%v", attached.AttachedCount(), vfs.FitsInline(attached))
	}
	message := xattrWireMessage(t, attached)
	if message.HandleCount != 2 || message.Handles[0] == message.Handles[1] {
		t.Fatalf("two-attachment wire form = %+v", message)
	}
	if _, valid := parallelRead(message); valid {
		t.Fatal("two-attachment xattr request admitted to parallel read path")
	}
	// The same request with either attachment missing is malformed and also
	// never reaches the parallel path.
	for _, damage := range []func(*ipc.Message){
		func(m *ipc.Message) { m.HandleCount = 0 },
		func(m *ipc.Message) { m.HandleCount = 1 },
	} {
		damaged := message
		damage(&damaged)
		if _, valid := parallelRead(damaged); valid {
			t.Fatal("xattr request with wrong attachment count admitted")
		}
	}
}
