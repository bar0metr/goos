package commands

// QA acceptance tests for M7 X04/X10: XattrAdmin is an independent grant bit
// and is never in the remote ceiling.

import "testing"

func TestAcceptanceCommandsXattrGrant(t *testing.T) {
	if GrantXattrAdmin == 0 {
		t.Fatal("GrantXattrAdmin is zero")
	}
	if GrantXattrAdmin&GrantMetadataAdmin != 0 || GrantXattrAdmin&GrantVFS != 0 || GrantXattrAdmin&GrantIdentityAdmin != 0 {
		t.Fatal("XattrAdmin shares a bit with another grant")
	}
	if knownGrants&GrantXattrAdmin == 0 || knownGrants&GrantMetadataAdmin == 0 {
		t.Fatal("knownGrants lacks an administrative grant bit")
	}
	for _, privileged := range []Grant{GrantXattrAdmin, GrantMetadataAdmin, GrantIdentityAdmin, GrantIdentityLookup} {
		if RemoteGrantAllowlist&privileged != 0 {
			t.Fatalf("RemoteGrantAllowlist includes privileged grant %#x", privileged)
		}
	}
	if RemoteGrantAllowlist&GrantVFS == 0 || RemoteGrantAllowlist&GrantTerminal == 0 {
		t.Fatal("RemoteGrantAllowlist lost an ordinary grant")
	}
	manifest := Manifest{Usage: "xattr get|list|set|remove ...", Summary: "read and write extended attributes",
		MinArgs: 2, MaxArgs: Unbounded, Grants: GrantVFS | GrantXattrAdmin}
	if !manifest.Accepts(2) || !manifest.Accepts(64) || manifest.Accepts(1) {
		t.Fatal("xattr manifest argument bounds")
	}
	remote := manifest.Grants & RemoteGrantAllowlist
	if remote != GrantVFS {
		t.Fatalf("remote ceiling keeps %#x of xattr command grants, want only GrantVFS", remote)
	}
}
