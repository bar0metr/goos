package vfsservice

import (
	"bytes"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"testing"
)

func xattrSet(service *Service, owner vfs.Owner, path []byte, handle vfs.Handle, name []byte, value []byte, flags ramfs.XattrFlags, noFollow bool) vfs.Reply {
	request := vfs.Request{Operation: vfs.OperationSetXattr, Path: path, Handle: handle, Target: name,
		Size: uint32(len(value)), XattrFlags: flags}
	if noFollow {
		request.Rights = vfs.NoFollow
	}
	if len(value) == 0 {
		return service.DispatchData(owner, request, nil)
	}
	return service.DispatchData(owner, request, value)
}

func xattrGet(service *Service, owner vfs.Owner, path []byte, handle vfs.Handle, name []byte, target []byte, noFollow bool) (vfs.Reply, []byte) {
	request := vfs.Request{Operation: vfs.OperationGetXattr, Path: path, Handle: handle, Target: name, Size: uint32(len(target))}
	if noFollow {
		request.Rights = vfs.NoFollow
	}
	reply := service.DispatchData(owner, request, target)
	if reply.Status == vfs.StatusOK && reply.Size <= uint64(len(target)) {
		return reply, target[:reply.Size]
	}
	return reply, nil
}

func xattrList(service *Service, owner vfs.Owner, path []byte, handle vfs.Handle, target []byte, noFollow bool) (vfs.Reply, []byte) {
	request := vfs.Request{Operation: vfs.OperationListXattr, Path: path, Handle: handle, Size: uint32(len(target))}
	if noFollow {
		request.Rights = vfs.NoFollow
	}
	reply := service.DispatchData(owner, request, target)
	if reply.Status == vfs.StatusOK && reply.Size <= uint64(len(target)) {
		return reply, target[:reply.Size]
	}
	return reply, nil
}

func xattrRemove(service *Service, owner vfs.Owner, path []byte, handle vfs.Handle, name []byte, noFollow bool) vfs.Reply {
	request := vfs.Request{Operation: vfs.OperationRemoveXattr, Path: path, Handle: handle, Target: name}
	if noFollow {
		request.Rights = vfs.NoFollow
	}
	return service.DispatchData(owner, request, nil)
}

func TestXattrThroughExt4Service(t *testing.T) {
	service := startedService(t, testFAT32Device())
	attachWritableExt4(t, service, 1, "/mnt/w")
	writePersistent(t, service, "/mnt/w/f", "data")
	const owner vfs.Owner = 61
	authority, ok := vfs.RootedAuthority([]byte("/mnt/w"))
	if !ok || service.SetAuthority(owner, authority) != vfs.StatusOK {
		t.Fatal("install xattr session")
	}
	path := []byte("/mnt/w/f")
	if reply, _ := xattrGet(service, owner, path, 0, []byte("user.a"), nil, false); reply.Status != vfs.StatusNoAttr || reply.Size != 0 {
		t.Fatalf("missing get = %+v", reply)
	}
	if reply := xattrSet(service, owner, path, 0, []byte("user.a"), []byte("value"), ramfs.XattrCreate, false); reply.Status != vfs.StatusOK || reply.Size != 0 {
		t.Fatalf("set = %+v", reply)
	}
	var small [2]byte
	reply, got := xattrGet(service, owner, path, 0, []byte("user.a"), small[:], false)
	if reply.Status != vfs.StatusOK || reply.Size != 5 || got != nil {
		t.Fatalf("short get = %+v %q", reply, got)
	}
	var full [16]byte
	reply, got = xattrGet(service, owner, path, 0, []byte("user.a"), full[:], false)
	if reply.Status != vfs.StatusOK || string(got) != "value" {
		t.Fatalf("get = %+v %q", reply, got)
	}
	if reply := xattrSet(service, owner, path, 0, []byte("user.a"), []byte("new"), ramfs.XattrCreate, false); reply.Status != vfs.StatusAlreadyExists {
		t.Fatalf("create existing = %+v", reply)
	}
	if reply := xattrSet(service, owner, path, 0, []byte("user.b"), []byte("x"), ramfs.XattrReplace, false); reply.Status != vfs.StatusNoAttr {
		t.Fatalf("replace missing = %+v", reply)
	}
	if reply := xattrSet(service, owner, path, 0, []byte("user.a"), []byte("new"), ramfs.XattrReplace, false); reply.Status != vfs.StatusOK {
		t.Fatalf("replace = %+v", reply)
	}
	reply, got = xattrGet(service, owner, path, 0, []byte("user.a"), full[:], false)
	if reply.Status != vfs.StatusOK || string(got) != "new" {
		t.Fatalf("replaced get = %+v %q", reply, got)
	}
	// Empty value is present and distinct from missing.
	if reply := xattrSet(service, owner, path, 0, []byte("user.empty"), nil, 0, false); reply.Status != vfs.StatusOK {
		t.Fatalf("set empty = %+v", reply)
	}
	reply, got = xattrGet(service, owner, path, 0, []byte("user.empty"), full[:], false)
	if reply.Status != vfs.StatusOK || reply.Size != 0 || len(got) != 0 {
		t.Fatalf("empty get = %+v %q", reply, got)
	}
	// List, including a short buffer that receives only the required length.
	var list [128]byte
	reply, names := xattrList(service, owner, path, 0, list[:], false)
	if reply.Status != vfs.StatusOK || !bytes.Contains(names, []byte("user.a\x00")) || !bytes.Contains(names, []byte("user.empty\x00")) {
		t.Fatalf("list = %+v %q", reply, names)
	}
	required := reply.Size
	var short [3]byte
	reply, names = xattrList(service, owner, path, 0, short[:], false)
	if reply.Status != vfs.StatusOK || reply.Size != required || names != nil || short[0] != 0 {
		t.Fatalf("short list = %+v %q", reply, names)
	}
	// Privileged namespaces need XattrAdmin, independent of ordinary scope.
	if reply := xattrSet(service, owner, path, 0, []byte("trusted.k"), []byte("v"), 0, false); reply.Status != vfs.StatusPermissionDenied {
		t.Fatalf("trusted without admin = %+v", reply)
	}
	if reply, names := xattrList(service, owner, path, 0, list[:], false); reply.Status != vfs.StatusOK || bytes.Contains(names, []byte("trusted.k")) {
		t.Fatalf("privileged name visible without admin: %q", names)
	}
	admin := authority
	admin.XattrAdmin = true
	const adminOwner vfs.Owner = 62
	if service.SetAuthority(adminOwner, admin) != vfs.StatusOK {
		t.Fatal("install xattr-admin session")
	}
	if reply := xattrSet(service, adminOwner, path, 0, []byte("trusted.k"), []byte("v"), 0, false); reply.Status != vfs.StatusOK {
		t.Fatalf("trusted with admin = %+v", reply)
	}
	if reply, names := xattrList(service, adminOwner, path, 0, list[:], false); reply.Status != vfs.StatusOK || !bytes.Contains(names, []byte("trusted.k\x00")) {
		t.Fatalf("admin list = %+v %q", reply, names)
	}
	if reply, got := xattrGet(service, owner, path, 0, []byte("trusted.k"), full[:], false); reply.Status != vfs.StatusPermissionDenied || got != nil {
		t.Fatalf("trusted get without admin = %+v", reply)
	}
	// A live handle names the same object after its name moves.
	opened := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationOpen, Path: path, Rights: vfs.Read | vfs.Write})
	if opened.Status != vfs.StatusOK {
		t.Fatalf("open = %+v", opened)
	}
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationRename, Path: path, Target: []byte("/mnt/w/moved")})
	if reply := xattrSet(service, owner, nil, opened.Handle, []byte("user.handle"), []byte("h"), 0, false); reply.Status != vfs.StatusOK {
		t.Fatalf("handle set = %+v", reply)
	}
	reply, got = xattrGet(service, owner, nil, opened.Handle, []byte("user.a"), full[:], false)
	if reply.Status != vfs.StatusOK || string(got) != "new" {
		t.Fatalf("handle get after rename = %+v %q", reply, got)
	}
	if reply, names := xattrList(service, owner, []byte("/mnt/w/moved"), 0, list[:], false); reply.Status != vfs.StatusOK || !bytes.Contains(names, []byte("user.handle\x00")) {
		t.Fatalf("list after rename = %+v %q", reply, names)
	}
	if reply := xattrRemove(service, owner, nil, opened.Handle, []byte("user.a"), false); reply.Status != vfs.StatusOK {
		t.Fatalf("handle remove = %+v", reply)
	}
	if reply, _ := xattrGet(service, owner, []byte("/mnt/w/moved"), 0, []byte("user.a"), full[:], false); reply.Status != vfs.StatusNoAttr {
		t.Fatalf("removed get = %+v", reply)
	}
	if reply := xattrRemove(service, owner, []byte("/mnt/w/moved"), 0, []byte("user.missing"), false); reply.Status != vfs.StatusNoAttr {
		t.Fatalf("remove missing = %+v", reply)
	}
	service.Dispatch(owner, vfs.Request{Operation: vfs.OperationClose, Handle: opened.Handle})
}

func TestXattrOnUnsupportedAndProtectedPaths(t *testing.T) {
	service := startedService(t, installedDevice(t))
	// RAMFS has no XattrBackend.
	if reply := xattrSet(service, testSession, []byte("/tmp"), 0, []byte("user.a"), []byte("v"), 0, false); reply.Status != vfs.StatusUnsupported {
		t.Fatalf("ramfs set = %+v", reply)
	}
	var small [8]byte
	if reply, _ := xattrGet(service, testSession, []byte("/tmp"), 0, []byte("user.a"), small[:], false); reply.Status != vfs.StatusUnsupported {
		t.Fatalf("ramfs get = %+v", reply)
	}
	if reply, _ := xattrList(service, testSession, []byte("/tmp"), 0, small[:], false); reply.Status != vfs.StatusUnsupported {
		t.Fatalf("ramfs list = %+v", reply)
	}
	// The FAT32 service wrapper (Remote) implements XattrBackend for every
	// volume, so the VFS checks protection before calling it and refuses with
	// PermissionDenied; the remote then reports Unsupported only for an
	// xattr-capable interface whose volume lacks the on-disk feature.
	// Unsupported-before-policy is exercised on a backend without the
	// interface (RAMFS here and kernel/vfs xattr tests).
	if reply := xattrSet(service, testSession, []byte("/persist/system/bin/ls"), 0, []byte("user.a"), []byte("v"), 0, false); reply.Status != vfs.StatusPermissionDenied {
		t.Fatalf("protected set = %+v", reply)
	}
	// A denied request does not occupy page-cache slots or disturb the file.
	attachWritableExt4(t, service, 1, "/mnt/w")
	writePersistent(t, service, "/mnt/w/f", "payload")
	remote := &service.volumes[0].remote
	before := remote.pages.Resident()
	for index := 0; index < 2; index++ {
		if reply := xattrSet(service, testSession, []byte("/mnt/w/f"), 0, []byte("user.a"), []byte("v"), ramfs.XattrCreate, false); reply.Status != vfs.StatusOK && reply.Status != vfs.StatusAlreadyExists {
			t.Fatalf("set %d = %+v", index, reply)
		}
		var value [8]byte
		reply, got := xattrGet(service, testSession, []byte("/mnt/w/f"), 0, []byte("user.a"), value[:], false)
		if reply.Status != vfs.StatusOK || string(got) != "v" {
			t.Fatalf("get %d = %+v %q", index, reply, got)
		}
		if reply, _ := xattrGet(service, testSession, []byte("/mnt/w/f"), 0, []byte("user.missing"), value[:], false); reply.Status != vfs.StatusNoAttr {
			t.Fatalf("missing get %d = %+v", index, reply)
		}
	}
	if after := remote.pages.Resident(); after != before {
		t.Fatalf("xattr exchanges left %d cached pages, had %d", after, before)
	}
	// Every error status maps across the service boundary.
	if vfsStatus(ramfs.StatusNoAttr) != vfs.StatusNoAttr || vfsStatus(ramfs.StatusNoSpace) != vfs.StatusNoSpace ||
		vfsStatus(ramfs.StatusAlreadyExists) != vfs.StatusAlreadyExists || vfsStatus(ramfs.StatusCorrupt) != vfs.StatusCorrupt {
		t.Fatal("vfsStatus incomplete")
	}
}
