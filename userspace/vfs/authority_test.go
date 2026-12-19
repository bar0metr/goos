package vfsservice

import (
	"fmt"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"goos/userspace/remoteadmission"
	"testing"
)

const remoteOwner vfs.Owner = 42

func TestAccountRootsDenyCrossAccountMutations(t *testing.T) {
	service, _ := protectedRemote(t)
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/state/identity")})
	writeFile(t, service, "/state/identity/db", "identity fixture")
	scopeOK(t, service, 2, "/state/identity", true, vfs.Read|vfs.Write)
	for _, home := range []string{"/home/alice", "/home/bob"} {
		dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(home)})
	}
	const ownerA, ownerB vfs.Owner = 71, 72
	for _, tc := range []struct {
		owner vfs.Owner
		home  string
	}{
		{ownerA, "/home/alice"}, {ownerB, "/home/bob"},
	} {
		authority, ok := vfs.RootedAuthority([]byte(tc.home))
		if !ok || service.SetAuthority(tc.owner, authority) != vfs.StatusOK ||
			service.SetIdentity(tc.owner, vfs.SessionIdentity{AccountID: uint64(tc.owner), UID: uint32(tc.owner) + 70000, PrimaryGID: 80000, Epoch: [16]byte{1}}) != vfs.StatusOK {
			t.Fatalf("install account authority for %s", tc.home)
		}
		path := []byte(tc.home + "/file")
		if reply := service.Dispatch(tc.owner, vfs.Request{Operation: vfs.OperationCreate, Path: path}); reply.Status != vfs.StatusOK {
			t.Fatalf("account create in %s: %v", tc.home, reply.Status)
		}
		opened := service.Dispatch(tc.owner, vfs.Request{Operation: vfs.OperationOpen, Path: path, Rights: vfs.Write})
		if opened.Status != vfs.StatusOK {
			t.Fatalf("account open in %s: %v", tc.home, opened.Status)
		}
		if n, status := service.WriteFile(tc.owner, opened.Handle, []byte(tc.home)); status != vfs.StatusOK || n != len(tc.home) {
			t.Fatalf("account write in %s: %d, %v", tc.home, n, status)
		}
		if reply := service.Dispatch(tc.owner, vfs.Request{Operation: vfs.OperationClose, Handle: opened.Handle}); reply.Status != vfs.StatusOK {
			t.Fatalf("account close in %s: %v", tc.home, reply.Status)
		}
	}
	alice, bob := []byte("/home/alice/file"), []byte("/home/bob/file")
	for _, path := range []string{"/state/identity/db", "/state/security/ssh/host"} {
		for _, owner := range []vfs.Owner{ownerA, ownerB} {
			deny(t, service, owner, vfs.Request{Operation: vfs.OperationOpen, Path: []byte(path), Rights: vfs.Read})
		}
	}
	deny(t, service, ownerA,
		vfs.Request{Operation: vfs.OperationOpen, Path: bob, Rights: vfs.Write, OpenFlags: vfs.OpenTruncate},
		vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/home/bob/new")},
		vfs.Request{Operation: vfs.OperationLink, Path: bob, Target: []byte("/home/alice/link")},
		vfs.Request{Operation: vfs.OperationRename, Path: alice, Target: []byte("/home/bob/moved")},
		vfs.Request{Operation: vfs.OperationReplace, Path: alice, Target: bob},
		vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/persist/home/bob/file"), Rights: vfs.Read},
	)
	deny(t, service, ownerB, vfs.Request{Operation: vfs.OperationOpen, Path: alice, Rights: vfs.Read})
	for _, name := range []string{"/home/alice", "/home/bob"} {
		if text, status := readPath(t, service, name+"/file"); status != vfs.StatusOK || text != name {
			t.Fatalf("%s changed: %q, %v", name, text, status)
		}
	}
	for _, path := range []string{"/home/bob/new", "/home/alice/link", "/home/bob/moved"} {
		if reply := statPath(service, testSession, path, 0); reply.Status != vfs.StatusNotFound {
			t.Fatalf("denied operation left %s: %v", path, reply.Status)
		}
	}
}

func TestAccountRootCannotMoveThroughPersistentAlias(t *testing.T) {
	service := startedService(t, installedDevice(t))
	const home = "/home/accounts/alice"
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/home/accounts")})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(home)})
	authority, ok := vfs.RootedAuthority([]byte(home))
	if !ok || service.SetAuthority(remoteOwner, authority) != vfs.StatusOK ||
		service.SetIdentity(remoteOwner, vfs.SessionIdentity{AccountID: 1, UID: 70000, PrimaryGID: 80000, Epoch: [16]byte{1}}) != vfs.StatusOK {
		t.Fatal("install account authority")
	}
	alias := []byte("/persist/home/ACCOUNTS/ALICE")
	if reply := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationUnlink, Path: alias}); reply.Status != vfs.StatusBusy {
		t.Fatalf("unlink empty live root via alias: got %v, want busy", reply.Status)
	}
	writeFile(t, service, home+"/marker", "original")
	if reply := statPath(service, remoteOwner, home+"/marker", 0); reply.Status != vfs.StatusOK {
		t.Fatalf("account cannot reach its original home: %v", reply.Status)
	}
	moved := []byte("/persist/home/moved")
	rename := vfs.Request{Operation: vfs.OperationRename, Path: alias, Target: moved}
	if reply := service.Dispatch(testSession, rename); reply.Status != vfs.StatusBusy {
		t.Fatalf("move live root via alias: got %v, want busy", reply.Status)
	}
	ancestor := vfs.Request{Operation: vfs.OperationRename, Path: []byte("/persist/home/ACCOUNTS"), Target: []byte("/persist/home/other-accounts")}
	if reply := service.Dispatch(testSession, ancestor); reply.Status != vfs.StatusBusy {
		t.Fatalf("move live root's ancestor via alias: got %v, want busy", reply.Status)
	}
	if got, status := readPath(t, service, home+"/marker"); status != vfs.StatusOK || got != "original" {
		t.Fatalf("live home changed: %q, %v", got, status)
	}
	if status := service.namespace.UnmountPath([]byte("/home")); status != vfs.StatusBusy {
		t.Fatalf("detach live home mount: got %v, want busy", status)
	}
	if status := service.namespace.Mount([]byte(home), &service.fs, service.fs.Root()); status != vfs.StatusBusy {
		t.Fatalf("shadow live home with a mount: got %v, want busy", status)
	}
	service.CloseSession(remoteOwner)
	dispatchOK(t, service, rename)
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(home)})
	writeFile(t, service, home+"/replacement", "new directory")
	if got, status := readPath(t, service, home+"/replacement"); status != vfs.StatusOK || got != "new directory" {
		t.Fatalf("root maintenance after close: %q, %v", got, status)
	}
}

func TestAccountHomeRejectsFATAliases(t *testing.T) {
	service := startedService(t, installedDevice(t))
	const home = "/home/AliceLongHome"
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(home)})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(home + "/nested")})
	call := func(request vfs.Request) (vfs.Reply, bool) { return service.Dispatch(testSession, request), true }
	canonical := statPath(service, testSession, home, vfs.NoFollow)
	for _, path := range []string{home, home + "/nested"} {
		if !remoteadmission.CanonicalHome([]byte(path), call) {
			t.Fatalf("canonical home rejected: %s (%+v)", path, canonical)
		}
	}
	for _, alias := range []string{"/home/alicelonghome", "/home/ALICEL~1"} {
		stat := statPath(service, testSession, alias, vfs.NoFollow)
		if stat.Status != vfs.StatusOK || stat.Node != canonical.Node || stat.MountID != canonical.MountID {
			t.Fatalf("%s is not an alias of the fixture: %+v", alias, stat)
		}
		if remoteadmission.CanonicalHome([]byte(alias), call) || remoteadmission.CanonicalHome([]byte(alias+"/nested"), call) {
			t.Fatalf("admission accepted alternate spelling %s", alias)
		}
	}
	if status := service.namespace.Mount([]byte(home+"/nested"), &service.persistent, ramfs.NodeID(canonical.Node)); status != vfs.StatusOK {
		t.Fatalf("mount home alias: %v", status)
	}
	mounted := statPath(service, testSession, home+"/nested", vfs.NoFollow)
	if mounted.Status != vfs.StatusOK || mounted.Kind != ramfs.KindDirectory || mounted.MountID == canonical.MountID {
		t.Fatalf("mount fixture: %+v", mounted)
	}
	if remoteadmission.CanonicalHome([]byte(home+"/nested"), call) {
		t.Fatal("admission accepted a home reached through a nested mount")
	}
}

func scopeOK(t *testing.T, service *Service, slot uint8, path string, subtree bool, denied vfs.Rights) {
	t.Helper()
	if status := service.InstallScope(slot, []byte(path), subtree, denied); status != vfs.StatusOK {
		t.Fatalf("scope %s: %d", path, status)
	}
}

func remoteOK(t *testing.T, service *Service, request vfs.Request) vfs.Reply {
	t.Helper()
	reply := service.Dispatch(remoteOwner, request)
	if reply.Status != vfs.StatusOK {
		t.Fatalf("remote operation %d on %s -> %s: %d", request.Operation, request.Path, request.Target, reply.Status)
	}
	return reply
}

func deny(t *testing.T, service *Service, owner vfs.Owner, requests ...vfs.Request) {
	t.Helper()
	for _, request := range requests {
		reply := service.Dispatch(owner, request)
		if reply.Status != vfs.StatusPermissionDenied {
			t.Fatalf("owner %d operation %d on %s -> %s: %d, want denied", owner, request.Operation, request.Path, request.Target, reply.Status)
		}
	}
}

func protectedRemote(t *testing.T) (*Service, *testBlockDevice) {
	t.Helper()
	device := installedDevice(t)
	service := startedService(t, device)
	for _, path := range []string{"/state/security", "/state/security/ssh", "/home/user/keys"} {
		dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(path)})
	}
	writeFile(t, service, "/state/security/ssh/host", "PRIVATE")
	writeFile(t, service, "/home/user/keys/authorized_keys", "PUBLIC")
	writeFile(t, service, "/state/public", "ordinary")
	scopeOK(t, service, 0, "/state/security/ssh", true, vfs.Read|vfs.Write)
	scopeOK(t, service, 1, "/home/user/keys/authorized_keys", false, 0)
	authority := vfs.Authority{Confined: true}
	authority.Grants[0], authority.Grants[1] = vfs.Read|vfs.Write, vfs.Read
	if status := service.SetAuthority(remoteOwner, authority); status != vfs.StatusOK {
		t.Fatal(status)
	}
	return service, device
}

func TestScopedAuthorityDeniesPrivateReadsAndAllMutations(t *testing.T) {
	service, _ := protectedRemote(t)
	for _, root := range []string{"/state/security/ssh", "/persist/state/SECURITY/SSH", "/state/security/../security/ssh"} {
		deny(t, service, testSession,
			vfs.Request{Operation: vfs.OperationOpen, Path: []byte(root + "/host"), Rights: vfs.Read},
			vfs.Request{Operation: vfs.OperationOpen, Path: []byte(root + "/host"), Rights: vfs.Read | vfs.Write},
			vfs.Request{Operation: vfs.OperationOpen, Path: []byte(root + "/host"), Rights: vfs.Write},
			vfs.Request{Operation: vfs.OperationReadDir, Path: []byte(root)},
			vfs.Request{Operation: vfs.OperationCreate, Path: []byte(root + "/new")},
			vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(root + "/new")},
			vfs.Request{Operation: vfs.OperationTruncate, Path: []byte(root + "/host")},
			vfs.Request{Operation: vfs.OperationUnlink, Path: []byte(root + "/host")},
			vfs.Request{Operation: vfs.OperationRename, Path: []byte(root + "/host"), Target: []byte("/state/leaked")},
			vfs.Request{Operation: vfs.OperationRename, Path: []byte("/state/public"), Target: []byte(root + "/incoming")},
			vfs.Request{Operation: vfs.OperationReplace, Path: []byte("/state/public"), Target: []byte(root + "/host")},
			vfs.Request{Operation: vfs.OperationReplace, Path: []byte(root + "/host"), Target: []byte("/state/public")},
		)
	}
	for _, path := range []string{"/state/security", "/persist/state/SECURITY"} {
		deny(t, service, testSession,
			vfs.Request{Operation: vfs.OperationRename, Path: []byte(path), Target: []byte("/state/moved")},
			vfs.Request{Operation: vfs.OperationUnlink, Path: []byte(path)},
		)
	}
	// Copy cannot acquire its source even when its destination is ordinary.
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/tmp/copy")})
	deny(t, service, testSession, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/security/ssh/host"), Rights: vfs.Read})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationTruncate, Path: []byte("/state/public")})
	refusesSystemChanges(t, service, "/persist/system")
}

func TestConfinedSessionCanStageReplaceAndReadOnlyAuthorizedKeys(t *testing.T) {
	service, _ := protectedRemote(t)
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/state/security/ssh/host.new")})
	file := remoteOK(t, service, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/persist/state/SECURITY/SSH/HOST.NEW"), Rights: vfs.Read | vfs.Write}).Handle
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationWrite, Handle: file, Data: []byte("NEW PRIVATE")})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationClose, Handle: file})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationReplace, Path: []byte("/state/security/ssh/host.new"), Target: []byte("/state/security/ssh/host")})
	file = remoteOK(t, service, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/security/ssh/host"), Rights: vfs.Read}).Handle
	var data [64]byte
	if count, status := service.ReadFileAt(remoteOwner, file, 0, data[:]); status != vfs.StatusOK || string(data[:count]) != "NEW PRIVATE" {
		t.Fatalf("readat = %d %q", status, data[:count])
	}
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationClose, Handle: file})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationTruncate, Path: []byte("/state/security/ssh/host"), Offset: 3})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/state/security/ssh/host.pub")})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationUnlink, Path: []byte("/state/security/ssh/host.pub")})
	auth := remoteOK(t, service, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/home/user/keys/authorized_keys"), Rights: vfs.Read}).Handle
	deny(t, service, remoteOwner,
		vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/public"), Rights: vfs.Read},
		vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/tmp/outside")},
		vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/home/user/keys/authorized_keys"), Rights: vfs.Write},
		vfs.Request{Operation: vfs.OperationTruncate, Path: []byte("/home/user/keys/authorized_keys")},
		vfs.MetadataRequest(nil, auth, ramfs.MetadataChange{Mask: ramfs.MetadataReadOnly, ReadOnly: true}),
		vfs.Request{Operation: vfs.OperationRename, Path: []byte("/state/security/ssh/host"), Target: []byte("/tmp/escape")},
		vfs.Request{Operation: vfs.OperationRename, Path: []byte("/state/security/ssh"), Target: []byte("/state/security/ssh/new-root")},
	)
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationClose, Handle: auth})
	service.CloseSession(remoteOwner)
	deny(t, service, remoteOwner, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/security/ssh/host"), Rights: vfs.Read})
}

func TestExactConfiguredStorageProtectsMissingNamesAndAliases(t *testing.T) {
	service := startedService(t, installedDevice(t))
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/home/user/custom")})
	scopeOK(t, service, 0, "/home/user/custom/HostKey", false, vfs.Read|vfs.Write)
	scopeOK(t, service, 1, "/home/user/custom/HostKey.new", false, vfs.Read|vfs.Write)
	authority := vfs.Authority{Confined: true}
	authority.Grants[0], authority.Grants[1] = vfs.Read|vfs.Write, vfs.Read|vfs.Write
	if service.SetAuthority(remoteOwner, authority) != vfs.StatusOK {
		t.Fatal("authority")
	}
	deny(t, service, testSession, vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/persist/home/USER/CUSTOM/HOSTKEY")})
	deny(t, service, remoteOwner,
		vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/home/user/custom/unrelated")},
		vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/home/user/custom/HostKey")},
	)
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/persist/home/user/custom/hostkey.new")})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationReplace, Path: []byte("/home/user/custom/HOSTKEY.NEW"), Target: []byte("/home/user/custom/hostkey")})
	for _, path := range []string{"/home/user/custom/HostKey", "/persist/home/USER/CUSTOM/HOSTKEY"} {
		deny(t, service, testSession, vfs.Request{Operation: vfs.OperationOpen, Path: []byte(path), Rights: vfs.Read}, vfs.Request{Operation: vfs.OperationTruncate, Path: []byte(path)})
	}
	deny(t, service, testSession, vfs.Request{Operation: vfs.OperationRename, Path: []byte("/persist/home/user/custom"), Target: []byte("/persist/home/user/moved")})
	// Exact scopes do not make unrelated siblings private or writable to remoted.
	writeFile(t, service, "/home/user/custom/public", "ordinary")
}

func TestScopedProtectionRevokesOldHandlesButNotUnrelatedOnes(t *testing.T) {
	service := startedService(t, testFAT32Device())
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/state/private")})
	writeFile(t, service, "/state/private/key", "PRIVATE")
	writeFile(t, service, "/state/public", "PUBLIC")
	private := dispatchOK(t, service, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/private/key"), Rights: vfs.Read | vfs.Write}).Handle
	public := dispatchOK(t, service, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/public"), Rights: vfs.Read}).Handle
	scopeOK(t, service, 0, "/state/private", true, vfs.Read|vfs.Write)
	var data [64]byte
	for _, readAt := range []bool{false, true} {
		var status vfs.Status
		if readAt {
			_, status = service.ReadFileAt(testSession, private, 0, data[:])
		} else {
			_, status = service.ReadFile(testSession, private, data[:])
		}
		if status != vfs.StatusNotFound {
			t.Fatalf("revoked read = %d", status)
		}
	}
	if _, status := service.WriteFile(testSession, private, []byte("leak")); status != vfs.StatusNotFound {
		t.Fatalf("revoked write = %d", status)
	}
	if status := service.PrepareExecutable(testSession, private); status != vfs.StatusNotFound {
		t.Fatalf("revoked prepare = %d", status)
	}
	if count, status := service.ReadFileAt(testSession, public, 0, data[:]); status != vfs.StatusOK || string(data[:count]) != "PUBLIC" {
		t.Fatalf("public read = %d", status)
	}
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationClose, Handle: public})
}

func TestScopedProtectionSurvivesFilesystemRestartAndWithdraw(t *testing.T) {
	service, device := protectedRemote(t)
	if service.Publish() != vfs.StatusOK {
		t.Fatal("publish")
	}
	service.DetachFilesystem()
	if reply := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/security/ssh/host"), Rights: vfs.Read}); reply.Status == vfs.StatusOK {
		t.Fatal("detached backend exposed private data")
	}
	if !service.AttachFilesystem(newLoopback(device)) {
		t.Fatal("reattach")
	}
	if service.Withdraw() != vfs.StatusOK {
		t.Fatal("withdraw")
	}
	deny(t, service, testSession, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/persist/state/SECURITY/SSH/HOST"), Rights: vfs.Read})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/security/ssh/host"), Rights: vfs.Read})
	service.CloseSession(remoteOwner)
	if status := service.UnmountFilesystem(); status != vfs.StatusBusy {
		t.Fatalf("scoped backend unmount = %d", status)
	}
}

func TestCreateOpenMissingExactScope(t *testing.T) {
	service := startedService(t, installedDevice(t))
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/home/user/custom")})
	scopeOK(t, service, 0, "/home/user/custom/HostKey", false, vfs.Read|vfs.Write)
	authority := vfs.Authority{Confined: true}
	authority.Grants[0] = vfs.Read
	if service.SetAuthority(remoteOwner, authority) != vfs.StatusOK {
		t.Fatal("authority")
	}
	request := vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/persist/home/USER/CUSTOM/HOSTKEY"), Rights: vfs.Read, OpenFlags: vfs.OpenCreate}
	deny(t, service, remoteOwner, request)
	authority.Grants[0] = vfs.Read | vfs.Write
	if service.SetAuthority(remoteOwner, authority) != vfs.StatusOK {
		t.Fatal("authority")
	}
	file := remoteOK(t, service, request).Handle
	deny(t, service, remoteOwner, vfs.Request{Operation: vfs.OperationWrite, Handle: file, Data: []byte("x")})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationClose, Handle: file})
}

func TestOverlappingHostSubtreeDoesNotWidenAuthorizedKeysGrant(t *testing.T) {
	service, _ := protectedRemote(t)
	// Configuration may put authorized_keys inside the writable host-key tree.
	authority := vfs.Authority{Confined: true}
	authority.Grants[0] = vfs.Read | vfs.Write
	if service.SetAuthority(remoteOwner, authority) != vfs.StatusOK {
		t.Fatal("authority")
	}
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/state/security/ssh/authorized_keys")})
	scopeOK(t, service, 2, "/state/security/ssh/authorized_keys", false, 0)
	authority.Grants[2] = vfs.Read
	if service.SetAuthority(remoteOwner, authority) != vfs.StatusOK {
		t.Fatal("authority")
	}
	file := remoteOK(t, service, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/security/ssh/authorized_keys"), Rights: vfs.Read, OpenFlags: vfs.OpenCreate}).Handle
	deny(t, service, remoteOwner,
		vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/security/ssh/authorized_keys"), Rights: vfs.Write},
		vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/security/ssh/authorized_keys"), Rights: vfs.Read, OpenFlags: vfs.OpenTruncate},
		vfs.Request{Operation: vfs.OperationTruncate, Path: []byte("/state/security/ssh/authorized_keys")},
		vfs.Request{Operation: vfs.OperationUnlink, Path: []byte("/state/security/ssh/authorized_keys")},
		vfs.MetadataRequest(nil, file, ramfs.MetadataChange{Mask: ramfs.MetadataReadOnly, ReadOnly: true}),
	)
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationClose, Handle: file})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationTruncate, Path: []byte("/state/security/ssh/host")})
}

func TestListingsHideScopedFilesAndDirectoriesThroughAliases(t *testing.T) {
	service := startedService(t, testFAT32Device())
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/state/keys")})
	writeFile(t, service, "/state/keys/secret", "PRIVATE")
	writeFile(t, service, "/state/keys/public", "PUBLIC")
	scopeOK(t, service, 0, "/state/keys/secret", false, vfs.Read|vfs.Write)
	for _, path := range []string{"/state/keys", "/persist/state/KEYS"} {
		cursor := uint64(0)
		seen := false
		for {
			reply := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationReadDir, Path: []byte(path), Offset: cursor})
			if reply.Status == vfs.StatusNotFound {
				break
			}
			if reply.Status != vfs.StatusOK || string(reply.Name) != "public" {
				t.Fatalf("listing %s: status=%d name=%q", path, reply.Status, reply.Name)
			}
			seen, cursor = true, uint64(reply.Cursor)
		}
		if !seen {
			t.Fatal("unrelated sibling disappeared")
		}
	}
	// The protected directory itself is also hidden from its ordinary parent.
	scopeOK(t, service, 1, "/state/keys", true, vfs.Read|vfs.Write)
	for cursor := uint64(0); ; {
		reply := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationReadDir, Path: []byte("/state"), Offset: cursor})
		if reply.Status == vfs.StatusNotFound {
			break
		}
		if reply.Status != vfs.StatusOK || string(reply.Name) == "keys" {
			t.Fatalf("parent listing: status=%d name=%q", reply.Status, reply.Name)
		}
		cursor = uint64(reply.Cursor)
	}
}

func TestMissingExactScopeUsesFATUnicodeUpperMapping(t *testing.T) {
	service := startedService(t, testFAT32Device())
	scopeOK(t, service, 0, "/state/IKey", false, vfs.Read|vfs.Write)
	// FAT uppercases dotless i to I; Unicode EqualFold does not equate them.
	deny(t, service, testSession, vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/persist/state/ıkey")})
	authority := vfs.Authority{Confined: true}
	authority.Grants[0] = vfs.Read | vfs.Write
	if service.SetAuthority(remoteOwner, authority) != vfs.StatusOK {
		t.Fatal("authority")
	}
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/state/ıkey")})
	deny(t, service, testSession, vfs.Request{Operation: vfs.OperationOpen, Path: []byte("/state/IKEY"), Rights: vfs.Read})
}

func listNames(t *testing.T, service *Service, owner vfs.Owner, path string) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for cursor := uint64(0); ; {
		reply := service.Dispatch(owner, vfs.Request{Operation: vfs.OperationReadDir, Path: []byte(path), Offset: cursor})
		if reply.Status == vfs.StatusNotFound {
			return names
		}
		if reply.Status != vfs.StatusOK {
			t.Fatalf("list %s: %d", path, reply.Status)
		}
		names[string(reply.Name)] = true
		cursor = uint64(reply.Cursor)
	}
}

// Listing many unrelated FAT32 entries costs one walk of a protected subtree
// elsewhere on the volume, through the same requests a client sends.
func TestFATListingAuthorityWorkIsBounded(t *testing.T) {
	service, _ := protectedRemote(t)
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/home/tools")})
	const entries = 120
	for index := 0; index < entries; index++ {
		dispatchOK(t, service, vfs.Request{Operation: vfs.OperationCreate, Path: []byte(fmt.Sprintf("/home/tools/tool%d", index))})
	}
	before, readsBefore := service.ListingCounters()
	if names := listNames(t, service, testSession, "/home/tools"); len(names) != entries {
		t.Fatalf("listed %d", len(names))
	}
	after, reads := service.ListingCounters()
	if walks := after.ScopeContains - before.ScopeContains; walks != 1 {
		t.Fatalf("subtree walks = %d", walks)
	}
	if hidden := after.ScopeBackendReadDir - before.ScopeBackendReadDir; hidden > 8 {
		t.Fatalf("authority directory reads = %d", hidden)
	}
	if opens := after.ScopeOpenName - before.ScopeOpenName; opens > 2 {
		t.Fatalf("exact lookups = %d", opens)
	}
	if total := reads - readsBefore; total > entries+10 {
		t.Fatalf("directory exchanges = %d for %d entries", total, entries)
	}
}

func TestFATListingKeepsCaseInsensitiveIdentity(t *testing.T) {
	service := startedService(t, testFAT32Device())
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/state/keys")})
	dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte("/state/keys/nested")})
	writeFile(t, service, "/state/keys/secret", "PRIVATE")
	writeFile(t, service, "/state/keys/public", "PUBLIC")
	scopeOK(t, service, 0, "/persist/STATE/KEYS/SECRET", false, vfs.Read|vfs.Write)
	scopeOK(t, service, 1, "/persist/STATE/KEYS/NESTED", true, vfs.Read|vfs.Write)
	for _, path := range []string{"/state/keys", "/persist/state/KEYS", "/persist/STATE/keys"} {
		names := listNames(t, service, testSession, path)
		if len(names) != 1 || !names["public"] {
			t.Fatalf("list %s = %v", path, names)
		}
	}
	// A rename into the exact name takes its protection on the next listing.
	authority := vfs.Authority{}
	authority.Grants[0] = vfs.Read | vfs.Write
	if status := service.SetAuthority(remoteOwner, authority); status != vfs.StatusOK {
		t.Fatal(status)
	}
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationUnlink, Path: []byte("/persist/state/keys/secret")})
	remoteOK(t, service, vfs.Request{Operation: vfs.OperationRename, Path: []byte("/state/keys/public"), Target: []byte("/state/keys/SECRET")})
	if names := listNames(t, service, testSession, "/state/keys"); len(names) != 0 {
		t.Fatalf("renamed into exact scope: %v", names)
	}
}

// A restarted filesystem service answers afresh: no scope decision survives it.
func TestFATListingForgetsScopeWorkAcrossRestart(t *testing.T) {
	service, device := protectedRemote(t)
	listNames(t, service, testSession, "/state")
	service.DetachFilesystem()
	if reply := service.Dispatch(testSession, vfs.Request{Operation: vfs.OperationReadDir, Path: []byte("/state")}); reply.Status == vfs.StatusOK {
		t.Fatal("detached backend listed")
	}
	if !service.AttachFilesystem(newLoopback(device)) {
		t.Fatal("reattach")
	}
	before, _ := service.ListingCounters()
	if names := listNames(t, service, testSession, "/state/security"); names["ssh"] {
		t.Fatalf("restart exposed protected directory: %v", names)
	}
	after, _ := service.ListingCounters()
	if after.ScopeContains == before.ScopeContains {
		t.Fatal("scope decision survived the restart")
	}
}

// shareDirectoryCluster points the directory entry named alias at target's
// cluster, the cross-link a mount does not look for (ADR 0117).
func shareDirectoryCluster(t *testing.T, device *testBlockDevice, alias, target string) {
	t.Helper()
	find := func(name string) []byte {
		short := []byte(name + "           ")[:11]
		for offset := 0; offset+32 <= len(device.data); offset += 32 {
			entry := device.data[offset : offset+32]
			if entry[11] == 0x10 && string(entry[:11]) == string(short) {
				return entry
			}
		}
		t.Fatalf("no directory entry %s", name)
		return nil
	}
	from, to := find(target), find(alias)
	copy(to[20:22], from[20:22])
	copy(to[26:28], from[26:28])
}

// Children of a cross-linked directory have the node IDs of the protected
// directory's children, so its listing hides them although the alias directory
// itself lies outside every scope.
func TestCrossLinkedDirectoryListingHidesScopedChildren(t *testing.T) {
	device := testFAT32Device()
	service := startedService(t, device)
	for _, path := range []string{"/state/keys", "/state/exact", "/home/alias", "/home/other"} {
		dispatchOK(t, service, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(path)})
	}
	writeFile(t, service, "/state/keys/private", "PRIVATE")
	writeFile(t, service, "/state/exact/secret", "PRIVATE")
	writeFile(t, service, "/state/exact/public", "PUBLIC")
	if status := service.UnmountFilesystem(); status != vfs.StatusOK {
		t.Fatalf("unmount = %d", status)
	}
	shareDirectoryCluster(t, device, "ALIAS", "KEYS")
	shareDirectoryCluster(t, device, "OTHER", "EXACT")
	service = startedService(t, device)
	scopeOK(t, service, 0, "/state/keys", true, vfs.Read|vfs.Write)
	scopeOK(t, service, 1, "/state/exact/secret", false, vfs.Read|vfs.Write)
	if names := listNames(t, service, testSession, "/home/alias"); len(names) != 0 {
		t.Fatalf("subtree alias listed %v", names)
	}
	if names := listNames(t, service, testSession, "/home/other"); len(names) != 1 || !names["public"] {
		t.Fatalf("exact alias listed %v", names)
	}
}

func TestRootedSessionThroughDispatch(t *testing.T) {
	service, _ := protectedRemote(t)
	const rooted vfs.Owner = 77
	for _, path := range []string{"/home", "/home/rooted", "/home/elsewhere"} {
		service.Dispatch(1, vfs.Request{Operation: vfs.OperationMkdir, Path: []byte(path)})
	}
	authority, ok := vfs.RootedAuthority([]byte("/home/rooted"))
	if !ok || service.SetAuthority(rooted, authority) != vfs.StatusOK {
		t.Fatal("authority")
	}
	if reply := service.Dispatch(rooted, vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/home/rooted/file")}); reply.Status != vfs.StatusOK {
		t.Fatal(reply.Status)
	}
	opened := service.Dispatch(rooted, vfs.Request{Operation: vfs.OperationOpen, Rights: vfs.Read, Path: []byte("/home/rooted/file")})
	if opened.Status != vfs.StatusOK {
		t.Fatal(opened.Status)
	}
	deny(t, service, rooted,
		vfs.Request{Operation: vfs.OperationStat, Path: []byte("/home/elsewhere")},
		vfs.Request{Operation: vfs.OperationOpen, Rights: vfs.Write, OpenFlags: vfs.OpenCreate, Path: []byte("/home/rooted/../elsewhere/x")},
		vfs.Request{Operation: vfs.OperationCreate, Path: []byte("/home/rooted/../elsewhere/x")},
		vfs.Request{Operation: vfs.OperationRename, Path: []byte("/home/rooted/file"), Target: []byte("/home/elsewhere/file")},
		vfs.Request{Operation: vfs.OperationRename, Path: []byte("/home/rooted"), Target: []byte("/home/moved")},
		vfs.Request{Operation: vfs.OperationUnlink, Path: []byte("/home/rooted")},
		vfs.Request{Operation: vfs.OperationReadMount},
		vfs.Request{Operation: vfs.OperationFilesystemInfo, Path: []byte("/home/rooted")})
	if !service.Rooted(rooted) || service.CloseSession(rooted) != 1 || service.Rooted(rooted) {
		t.Fatal("close did not release the rooted session and its file")
	}
}
