package ext4vol

import (
	"goos/kernel/ramfs"
	"goos/userspace/ext4"
)

// Extended attribute indexes stored by ext4. Indexes outside this set are
// unknown valid namespaces: they stay on disk but are never listed or
// addressable through this adapter.
const (
	xattrIndexUser       = 1
	xattrIndexACLAccess  = 2
	xattrIndexACLDefault = 3
	xattrIndexTrusted    = 4
	xattrIndexSecurity   = 6
	xattrIndexSystem     = 7
	xattrIndexRichACL    = 8
)

// xattrFullName builds the full name of one decoded on-disk entry in target.
// It reports false for an unknown index, which the caller hides, and false
// for a malformed known entry, which the caller fails closed on. The two are
// distinguished by the second result: hidden or corrupt.
func xattrFullName(name ext4.XattrName, target []byte) (int, bool, bool) {
	var prefix string
	var suffixRequired bool
	exact := false
	switch name.Index {
	case xattrIndexUser:
		prefix, suffixRequired = "user.", true
	case xattrIndexACLAccess:
		prefix, exact = "system.posix_acl_access", true
	case xattrIndexACLDefault:
		prefix, exact = "system.posix_acl_default", true
	case xattrIndexTrusted:
		prefix, suffixRequired = "trusted.", true
	case xattrIndexSecurity:
		prefix, suffixRequired = "security.", true
	case xattrIndexSystem:
		prefix, suffixRequired = "system.", true
	case xattrIndexRichACL:
		prefix, exact = "system.richacl", true
	default:
		return 0, false, false
	}
	if suffixRequired && len(name.Suffix) == 0 || exact && len(name.Suffix) != 0 || len(prefix)+len(name.Suffix) > ramfs.MaxXattrName {
		return 0, false, true
	}
	for _, value := range name.Suffix {
		if value == 0 {
			return 0, false, true
		}
	}
	if len(prefix)+len(name.Suffix) > len(target) {
		return 0, false, true
	}
	size := copy(target, prefix)
	size += copy(target[size:], name.Suffix)
	return size, true, false
}

// GetXattr returns the value of name on id. A target shorter than the value
// receives the required length and no bytes.
func (volume *Volume) GetXattr(id ramfs.NodeID, name []byte, target []byte) (int, ramfs.Status) {
	if volume.fs == nil {
		return 0, ramfs.StatusIOError
	}
	parsed, err := ext4.ParseXattrName(name)
	if err != nil {
		return 0, statusOf(err)
	}
	inode, status := volume.inode(id)
	if status != ramfs.StatusOK {
		return 0, status
	}
	value, err := volume.fs.XattrGet(inode, parsed)
	if err != nil {
		return 0, statusOf(err)
	}
	if len(value) > ramfs.MaxXattrValue {
		return 0, ramfs.StatusCorrupt
	}
	if len(value) > len(target) {
		return len(value), ramfs.StatusOK
	}
	copy(target, value)
	return len(value), ramfs.StatusOK
}

// ListXattr writes the NUL-terminated full names of id's extended attributes.
// Unknown indexes are hidden. A target shorter than the list receives the
// required length and no bytes.
func (volume *Volume) ListXattr(id ramfs.NodeID, target []byte) (int, ramfs.Status) {
	if volume.fs == nil {
		return 0, ramfs.StatusIOError
	}
	inode, status := volume.inode(id)
	if status != ramfs.StatusOK {
		return 0, status
	}
	names, err := volume.fs.XattrList(inode)
	if err != nil {
		return 0, statusOf(err)
	}
	total := 0
	for _, name := range names {
		if len(name.Suffix) > ramfs.MaxXattrName || total+len(name.Suffix)+1 > len(volume.xattrList) {
			return 0, ramfs.StatusCorrupt
		}
		size, visible, corrupt := xattrFullName(name, volume.xattrList[total:ramfs.MaxXattrList])
		if corrupt {
			return 0, ramfs.StatusCorrupt
		}
		if !visible {
			continue
		}
		total += size
		if total >= len(volume.xattrList) {
			return 0, ramfs.StatusCorrupt
		}
		volume.xattrList[total] = 0
		total++
	}
	if total > len(target) {
		return total, ramfs.StatusOK
	}
	copy(target, volume.xattrList[:total])
	return total, ramfs.StatusOK
}

// SetXattr sets name on id to value. A read-only volume refuses every
// mutation with PermissionDenied.
func (volume *Volume) SetXattr(id ramfs.NodeID, name []byte, value []byte, flags ramfs.XattrFlags) ramfs.Status {
	if volume.fs == nil {
		return ramfs.StatusIOError
	}
	if !volume.writable {
		return ramfs.StatusPermissionDenied
	}
	if !flags.Valid() || len(value) > ramfs.MaxXattrValue {
		return ramfs.StatusInvalidArgument
	}
	parsed, err := ext4.ParseXattrName(name)
	if err != nil {
		return statusOf(err)
	}
	inode, status := volume.inode(id)
	if status != ramfs.StatusOK {
		return status
	}
	return statusOf(volume.fs.XattrSet(inode, parsed, value, ext4.XattrFlags(flags)))
}

// RemoveXattr removes name from id. A read-only volume refuses the mutation
// with PermissionDenied; a missing attribute is StatusNoAttr.
func (volume *Volume) RemoveXattr(id ramfs.NodeID, name []byte) ramfs.Status {
	if volume.fs == nil {
		return ramfs.StatusIOError
	}
	if !volume.writable {
		return ramfs.StatusPermissionDenied
	}
	parsed, err := ext4.ParseXattrName(name)
	if err != nil {
		return statusOf(err)
	}
	inode, status := volume.inode(id)
	if status != ramfs.StatusOK {
		return status
	}
	return statusOf(volume.fs.XattrRemove(inode, parsed))
}
