//go:build !goos_userspace

package main

import (
	"goos/kernel/vfs"
	"testing"
)

func scopeFixture(path string, denied vfs.Rights, stage bool) remoteScope {
	var s remoteScope
	s.size = uint8(copy(s.path[:], path))
	s.denied, s.staging, s.installed = denied, stage, true
	return s
}

// TestRemoteControllerAuthorityScopes: the listener controller authority grants
// only installed, non-staging scopes; a scope denying only writes is read-only,
// and no legacy key-specific grant exists (M5-F03).
func TestRemoteControllerAuthorityScopes(t *testing.T) {
	keys := "/home/user/.ssh/authorized_keys"
	scopes := []remoteScope{scopeFixture("/state/security/ssh", vfs.Read|vfs.Write, false), scopeFixture(keys, vfs.Write, false), scopeFixture(keys+".key-new", vfs.Read|vfs.Write, true), scopeFixture(keys+".key-old", vfs.Read|vfs.Write, true), scopeFixture("/home/user/.ssh/previous", vfs.Write, false), scopeFixture(keys, vfs.Read|vfs.Write, false), scopeFixture("/state/previous-host", vfs.Read|vfs.Write, false)}
	scopes[0].subtree = true
	got := remoteControllerAuthority(scopes, true)
	if !got.Confined {
		t.Fatal("unconfined controller authority")
	}
	for i, rights := range got.Grants {
		want := vfs.Rights(0)
		switch i {
		case 0, 5, 6:
			want = vfs.Read | vfs.Write
		case 1, 4:
			want = vfs.Read
		}
		if rights != want {
			t.Fatal("controller authority changed", i, rights, want)
		}
	}
	scopes[5].installed = false
	if remoteControllerAuthority(scopes, true).Grants[5] != 0 {
		t.Fatal("uninstalled scope granted")
	}
}

func TestIdentityScopeSlotContract(t *testing.T) {
	if identityScopeSlot != vfs.MaxScopes-1 {
		t.Fatalf("identity slot %d, want %d", identityScopeSlot, vfs.MaxScopes-1)
	}
	if remoteScopeMax != identityScopeSlot {
		t.Fatal("remote prefix not bounded to the slots before identity")
	}
}

func TestRemoteScopeSlotBound(t *testing.T) {
	if remoteScopeAtLimit(remoteScopeMax - 1) {
		t.Fatal("last remote slot refused")
	}
	if !remoteScopeAtLimit(remoteScopeMax) {
		t.Fatal("identity slot not protected from remote allocation")
	}
}

func TestIdentityAuthorityGrantsRootAndScope(t *testing.T) {
	authority, ok := identityAuthority([]byte("/state/identity"))
	if !ok {
		t.Fatal("identity authority refused")
	}
	if !authority.Confined {
		t.Fatal("identity authority not confined")
	}
	if !authority.Valid() {
		t.Fatal("identity authority invalid")
	}
	if string(authority.Root[:authority.RootSize]) != "/state/identity" {
		t.Fatalf("root %q", authority.Root[:authority.RootSize])
	}
	for slot := 0; slot < vfs.MaxScopes; slot++ {
		want := vfs.Rights(0)
		if slot == int(identityScopeSlot) {
			want = vfs.Read | vfs.Write
		}
		if authority.Grants[slot] != want {
			t.Fatalf("grant %d = %v, want %v", slot, authority.Grants[slot], want)
		}
	}
	if _, ok := identityAuthority([]byte("relative")); ok {
		t.Fatal("non-canonical root accepted")
	}
}
