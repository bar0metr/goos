package vfs

import (
	"testing"

	"goos/kernel/ramfs"
)

func TestMetadataRequestRoundTrip(t *testing.T) {
	modified := ramfs.Timestamp{Seconds: 1_600_000_000, Nanoseconds: 9, Available: true}
	for _, change := range []ramfs.MetadataChange{
		{},
		{Mask: ramfs.MetadataModified | ramfs.MetadataReadOnly, Modified: modified, ReadOnly: true},
		{Mask: ramfs.MetadataReadOnly},
		{Mask: ramfs.MetadataModified | ramfs.MetadataReadOnly, Modified: modified},
		{Mask: ramfs.MetadataModified, Modified: modified},
		{Mask: ramfs.MetadataMode | ramfs.MetadataUID | ramfs.MetadataGID | ramfs.MetadataAccessed, Mode: 0o6754, UID: 0xffffffff, GID: 0xfffffffe, Accessed: ramfs.Timestamp{Seconds: 0, Available: true}},
	} {
		message, ok := EncodeRequest(MetadataRequest([]byte("/tmp/f"), 0, change), 1)
		if !ok {
			t.Fatalf("%+v: encode refused", change)
		}
		request, ok := DecodeRequest(message)
		if !ok {
			t.Fatalf("%+v: decode refused", change)
		}
		decoded, valid := MetadataChangeOf(request)
		if !valid || decoded != change || string(request.Path) != "/tmp/f" {
			t.Fatalf("%+v: decoded %+v %v", change, decoded, valid)
		}
	}
	// The metadata flags belong to one operation; elsewhere they are no right.
	message, _ := EncodeRequest(Request{Operation: OperationOpen, Path: []byte("/f"), Rights: Rights(1 << 6)}, 1)
	if _, ok := DecodeRequest(message); ok {
		t.Fatal("an open with a metadata flag decoded")
	}
	if _, valid := MetadataChangeOf(Request{Operation: OperationSetMetadata, Data: make([]byte, metadataChangeSize)}); !valid {
		t.Fatal("explicit no-op rejected")
	}
	request := MetadataRequest(nil, 1, ramfs.MetadataChange{Mask: ramfs.MetadataUID, UID: 7})
	if !MetadataOwnership(request) {
		t.Fatal("ownership mask not recognized")
	}
	for _, corrupt := range []func(*Request){
		func(r *Request) { r.Data = r.Data[:metadataChangeSize-1] },
		func(r *Request) { r.Data[37] = 1 },
		func(r *Request) { r.Data[36] = 2 },
		func(r *Request) { r.Rights = Write },
		func(r *Request) { r.Offset = 1 },
	} {
		bad := request
		bad.Data = append([]byte(nil), request.Data...)
		corrupt(&bad)
		if _, ok := MetadataChangeOf(bad); ok {
			t.Fatalf("accepted corrupt metadata request %+v", bad)
		}
	}
}

func TestNamespaceSetMetadata(t *testing.T) {
	var namespace Namespace
	backend := &ramfs.FileSystem{}
	root := backend.Init()
	if namespace.Mount([]byte("/"), backend, root) != StatusOK {
		t.Fatal("mount refused")
	}
	if status := namespace.Create([]byte("/f"), false); status != StatusOK {
		t.Fatal(status)
	}
	change := ramfs.MetadataChange{Mask: ramfs.MetadataReadOnly, ReadOnly: true}
	if status := namespace.SetMetadata(Owner(1), []byte("/f"), change); status != StatusOK {
		t.Fatal(status)
	}
	if status := namespace.SetMetadata(Owner(1), []byte("/missing"), change); status != StatusNotFound {
		t.Fatalf("missing file: %d", status)
	}
	stat, _ := namespace.Stat([]byte("/f"))
	if stat.Attributes&ramfs.AttrReadOnly == 0 {
		t.Fatal("attribute not kept")
	}
}

func TestMetadataOwnershipRequiresTrustedAuthority(t *testing.T) {
	var namespace Namespace
	backend := &ramfs.FileSystem{}
	root := backend.Init()
	if namespace.Mount([]byte("/"), backend, root) != StatusOK || namespace.Create([]byte("/f"), false) != StatusOK {
		t.Fatal("fixture")
	}
	change := ramfs.MetadataChange{Mask: ramfs.MetadataUID, UID: 7}
	if status := namespace.SetMetadata(Owner(1), []byte("/f"), change); status != StatusPermissionDenied {
		t.Fatalf("ordinary owner = %v", status)
	}
	if status := namespace.SetAuthority(Owner(1), Authority{MetadataAdmin: true}); status != StatusOK {
		t.Fatalf("authority = %v", status)
	}
	// RAMFS cannot persist Unix ownership, but reaching the backend proves the
	// trusted permission passed the VFS check.
	if status := namespace.SetMetadata(Owner(1), []byte("/f"), change); status != StatusUnsupported {
		t.Fatalf("administrator = %v", status)
	}
	invalid := ramfs.MetadataChange{Mask: ramfs.MetadataMode, Mode: 0xffff}
	if status := namespace.SetMetadata(Owner(1), []byte("/missing"), invalid); status != StatusInvalidArgument {
		t.Fatalf("invalid before resolution = %v", status)
	}
}
