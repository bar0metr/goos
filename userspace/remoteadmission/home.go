package remoteadmission

import (
	"bytes"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"goos/userspace/remotepolicy"
	"strings"
)

// MaxHomeDirectoryEntries bounds total directory replies checked per admission.
const MaxHomeDirectoryEntries = 256

// ConflictingHome reports whether a candidate overlaps a different account's
// issued home, including an old home retained across an account edit.
func ConflictingHome(candidate, issued Principal) bool {
	if candidate.AccountID == issued.AccountID && candidate.Epoch == issued.Epoch {
		return false
	}
	a := string(candidate.Home[:candidate.HomeLen])
	b := string(issued.Home[:issued.HomeLen])
	if len(a) > len(b) {
		a, b = b, a
	}
	return len(a) != 0 && strings.EqualFold(a, b[:len(a)]) && (len(a) == len(b) || b[len(a)] == '/')
}

// CanonicalHome requires each component below /home to match a directory entry
// by both name and object. A successful lookup alone also accepts FAT aliases.
func CanonicalHome(home []byte, call func(vfs.Request) (vfs.Reply, bool)) bool {
	if !remotepolicy.ValidSFTPRoot(string(home)) {
		return false
	}
	base := len("/home")
	root, ok := call(vfs.Request{Operation: vfs.OperationStat, Rights: vfs.NoFollow, Path: home[:base]})
	if !ok || root.Status != vfs.StatusOK || root.Kind != ramfs.KindDirectory || root.MountID == 0 {
		return false
	}
	budget := MaxHomeDirectoryEntries
	for end := base + 1; end <= len(home); end++ {
		if end != len(home) && home[end] != '/' {
			continue
		}
		stat, ok := call(vfs.Request{Operation: vfs.OperationStat, Rights: vfs.NoFollow, Path: home[:end]})
		if !ok || stat.Status != vfs.StatusOK || stat.Kind != ramfs.KindDirectory || stat.MountID != root.MountID || stat.Node == 0 {
			return false
		}
		var cursor uint32
		for {
			if budget == 0 {
				return false
			}
			budget--
			entry, ok := call(vfs.Request{Operation: vfs.OperationReadDir, Path: home[:base], Offset: uint64(cursor)})
			if !ok || entry.Status != vfs.StatusOK || entry.Cursor <= cursor {
				return false
			}
			if bytes.Equal(entry.Name, home[base+1:end]) {
				if entry.Kind != ramfs.KindDirectory || entry.Node != stat.Node || entry.MountID != stat.MountID {
					return false
				}
				break
			}
			cursor = entry.Cursor
		}
		base = end
	}
	return true
}
