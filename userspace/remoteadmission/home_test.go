package remoteadmission

import (
	"testing"

	"goos/kernel/ramfs"
	"goos/kernel/vfs"
)

func TestConflictingHomeAcrossAccountEdits(t *testing.T) {
	principal := func(id uint64, epoch byte, home string) Principal {
		p := Principal{AccountID: id, Epoch: [16]byte{epoch}}
		p.HomeLen = uint8(copy(p.Home[:], home))
		return p
	}
	issued := principal(1, 1, "/home/Alice")
	for _, tc := range []struct {
		candidate Principal
		conflict  bool
	}{
		{principal(2, 1, "/home/alice"), true},
		{principal(2, 1, "/home/alice/new"), true},
		{principal(1, 2, "/home/Alice"), true},
		{principal(1, 1, "/home/Alice"), false},
		{principal(2, 1, "/home/Alice2"), false},
	} {
		if got := ConflictingHome(tc.candidate, issued); got != tc.conflict || ConflictingHome(issued, tc.candidate) != tc.conflict {
			t.Errorf("home %q account %d epoch %d: conflict = %v, want %v", tc.candidate.Home[:tc.candidate.HomeLen], tc.candidate.AccountID, tc.candidate.Epoch[0], got, tc.conflict)
		}
	}
}

func TestCanonicalHomeRejectsUncertainDirectoryEntries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		entry    func(vfs.Request) vfs.Reply
		requests int
	}{
		{"different object", func(r vfs.Request) vfs.Reply {
			return vfs.Reply{Status: vfs.StatusOK, Name: []byte("alice"), Kind: ramfs.KindDirectory, Node: 3, MountID: 1, Cursor: 1}
		}, 1},
		{"stalled cursor", func(r vfs.Request) vfs.Reply {
			return vfs.Reply{Status: vfs.StatusOK, Name: []byte("other"), Cursor: uint32(r.Offset)}
		}, 1},
		{"budget exhausted", func(r vfs.Request) vfs.Reply {
			return vfs.Reply{Status: vfs.StatusOK, Name: []byte("other"), Cursor: uint32(r.Offset + 1)}
		}, MaxHomeDirectoryEntries},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			if CanonicalHome([]byte("/home/alice"), func(r vfs.Request) (vfs.Reply, bool) {
				if r.Operation == vfs.OperationStat {
					if r.Rights != vfs.NoFollow {
						t.Fatal("stat followed a link")
					}
					return vfs.Reply{Status: vfs.StatusOK, Kind: ramfs.KindDirectory, Node: 2, MountID: 1}, true
				}
				if r.Operation != vfs.OperationReadDir || string(r.Path) != "/home" {
					t.Fatalf("unexpected request: %+v", r)
				}
				requests++
				if requests > tc.requests {
					t.Fatal("directory scan exceeded its expected bound")
				}
				return tc.entry(r), true
			}) || requests != tc.requests {
				t.Fatalf("home validation did not reject after %d requests (got %d)", tc.requests, requests)
			}
		})
	}
}
