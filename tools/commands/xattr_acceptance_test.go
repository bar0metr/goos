package main

// QA acceptance test for M7 X04/X10: the command index parses the xattr
// command's GrantVFS|GrantXattrAdmin manifest, and XattrAdmin is outside the
// remote ceiling.

import (
	"goos/userspace/commands"
	"testing"
)

func TestAcceptanceCommandsXattrIndexGrant(t *testing.T) {
	root := t.TempDir()
	writeCommand(t, root, "xattr", `package main
var manifest = commands.Manifest{Usage: "xattr get|list|set|remove ...", Summary: "read and write extended attributes", MinArgs: 2, MaxArgs: commands.Unbounded, Grants: commands.GrantVFS | commands.GrantXattrAdmin}`)
	index, err := build(root)
	if err != nil {
		t.Fatal(err)
	}
	entry, found := commands.Lookup(index, []byte("xattr"))
	if !found || entry.Grants != commands.GrantVFS|commands.GrantXattrAdmin || entry.MinArgs != 2 || entry.MaxArgs != commands.Unbounded {
		t.Fatalf("xattr index entry = %+v found=%v", entry, found)
	}
	if entry.Grants&^commands.RemoteGrantAllowlist != commands.GrantXattrAdmin {
		t.Fatalf("privileged part of xattr grants = %#x, want only GrantXattrAdmin", entry.Grants&^commands.RemoteGrantAllowlist)
	}
	if entry.Grants&commands.RemoteGrantAllowlist != commands.GrantVFS {
		t.Fatalf("remote-allowed part of xattr grants = %#x, want GrantVFS", entry.Grants&commands.RemoteGrantAllowlist)
	}
}
