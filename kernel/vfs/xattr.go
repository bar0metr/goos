package vfs

import "goos/kernel/ramfs"

// XattrBackend reads and writes a node's extended attributes. GetXattr and
// ListXattr copy the value or NUL-terminated name list into target, which the
// caller owns, and return the full required length: when target is shorter
// nothing is copied and the required length is still returned with
// StatusOK. A missing attribute is StatusNoAttr, an unsupported backend or
// namespace is StatusUnsupported, and a read-only or otherwise refused
// mutation is StatusPermissionDenied.
type XattrBackend interface {
	GetXattr(id ramfs.NodeID, name []byte, target []byte) (int, ramfs.Status)
	ListXattr(id ramfs.NodeID, target []byte) (int, ramfs.Status)
	SetXattr(id ramfs.NodeID, name []byte, value []byte, flags ramfs.XattrFlags) ramfs.Status
	RemoveXattr(id ramfs.NodeID, name []byte) ramfs.Status
}

const (
	xattrUserNamespace = iota + 1
	xattrPrivilegedNamespace
)

// xattrNamespace classifies a full extended attribute name by Linux's
// namespace prefixes. user.* is ordinary; trusted.*, security.*, system.* and
// the exact ACL and richacl names are privileged. A known prefix with an
// empty suffix is malformed; any other name belongs to no namespace this VFS
// or ext4 writer addresses.
func xattrNamespace(name []byte) (uint8, Status) {
	if len(name) == 0 {
		return 0, StatusInvalidArgument
	}
	if len(name) > ramfs.MaxXattrName {
		return 0, StatusNameTooLong
	}
	for _, value := range name {
		if value == 0 {
			return 0, StatusInvalidArgument
		}
	}
	switch string(name) {
	case "system.posix_acl_access", "system.posix_acl_default", "system.richacl":
		return xattrPrivilegedNamespace, StatusOK
	}
	switch {
	case hasPrefix(name, "user."):
		if len(name) == len("user.") {
			return 0, StatusInvalidArgument
		}
		return xattrUserNamespace, StatusOK
	case hasPrefix(name, "trusted."):
		if len(name) == len("trusted.") {
			return 0, StatusInvalidArgument
		}
		return xattrPrivilegedNamespace, StatusOK
	case hasPrefix(name, "security."):
		if len(name) == len("security.") {
			return 0, StatusInvalidArgument
		}
		return xattrPrivilegedNamespace, StatusOK
	case hasPrefix(name, "system."):
		if len(name) == len("system.") {
			return 0, StatusInvalidArgument
		}
		return xattrPrivilegedNamespace, StatusOK
	}
	return 0, StatusUnsupported
}

func hasPrefix(value []byte, prefix string) bool {
	if len(value) < len(prefix) {
		return false
	}
	for index := 0; index < len(prefix); index++ {
		if value[index] != prefix[index] {
			return false
		}
	}
	return true
}

// xattrNode validates one named operation on node. It returns the backend to
// use and the node's kind. The name's namespace is checked first; then a
// backend without XattrBackend is Unsupported before any authority,
// protection or scope check, because the operation itself is unavailable
// there. Privileged names require XattrAdmin and the ordinary scope. A
// mutated protected node or pinned executable is refused. user.* on a kind
// other than a regular file or directory is missing for reads and refused for
// mutations, as Linux's user namespace handler behaves.
func (namespace *Namespace) xattrNode(owner Owner, mountIndex uint8, node ramfs.NodeID, protected bool, name []byte, mutate bool) (XattrBackend, ramfs.Kind, Status) {
	mounted := &namespace.mounts[mountIndex]
	backend := mounted.backend
	class, status := xattrNamespace(name)
	if status != StatusOK {
		return nil, 0, status
	}
	xattrs, supported := backend.(XattrBackend)
	if !supported {
		return nil, 0, StatusUnsupported
	}
	if class == xattrPrivilegedNamespace && !namespace.authority(owner).XattrAdmin {
		return nil, 0, StatusPermissionDenied
	}
	if mutate && (protected || namespace.executablePinned(mountIndex, node)) {
		return nil, 0, StatusPermissionDenied
	}
	stat, backendStatus := backend.Stat(node)
	if backendStatus != ramfs.StatusOK {
		return nil, 0, mapStatus(backendStatus)
	}
	right := Read
	if mutate {
		right = Write
	}
	scopes, status := namespace.nodeScopes(backend, node)
	if status != StatusOK || !namespace.permits(owner, scopes, right) {
		return nil, 0, StatusPermissionDenied
	}
	if class == xattrUserNamespace && stat.Kind != ramfs.KindFile && stat.Kind != ramfs.KindDirectory {
		if mutate {
			return nil, 0, StatusPermissionDenied
		}
		return nil, 0, StatusNoAttr
	}
	return xattrs, stat.Kind, StatusOK
}

func (namespace *Namespace) getXattr(owner Owner, mountIndex uint8, node ramfs.NodeID, protected bool, name []byte, target []byte) (int, Status) {
	xattrs, _, status := namespace.xattrNode(owner, mountIndex, node, protected, name, false)
	if status != StatusOK {
		return 0, status
	}
	required, backendStatus := xattrs.GetXattr(node, name, target)
	if backendStatus != ramfs.StatusOK {
		return 0, mapStatus(backendStatus)
	}
	if required < 0 || required > ramfs.MaxXattrValue {
		return 0, StatusBackendError
	}
	return required, StatusOK
}

func (namespace *Namespace) listXattr(owner Owner, mountIndex uint8, node ramfs.NodeID, protected bool, target []byte) (int, Status) {
	mounted := &namespace.mounts[mountIndex]
	backend := mounted.backend
	xattrs, supported := backend.(XattrBackend)
	if !supported {
		return 0, StatusUnsupported
	}
	stat, backendStatus := backend.Stat(node)
	if backendStatus != ramfs.StatusOK {
		return 0, mapStatus(backendStatus)
	}
	scopes, status := namespace.nodeScopes(backend, node)
	if status != StatusOK || !namespace.permits(owner, scopes, Read) {
		return 0, StatusPermissionDenied
	}
	total, backendStatus := xattrs.ListXattr(node, namespace.xattrList[:])
	if backendStatus != ramfs.StatusOK {
		return 0, mapStatus(backendStatus)
	}
	if total < 0 || total > len(namespace.xattrList) {
		return 0, StatusBackendError
	}
	admin := namespace.authority(owner).XattrAdmin
	kept := 0
	for position := 0; position < total; {
		end := position
		for end < total && namespace.xattrList[end] != 0 {
			end++
		}
		if end == total {
			// A backend must terminate every listed name with NUL.
			return 0, StatusBackendError
		}
		name := namespace.xattrList[position:end]
		position = end + 1
		class, nameStatus := xattrNamespace(name)
		if nameStatus != StatusOK {
			// Hidden namespaces stay on disk and never reach a client.
			continue
		}
		if class == xattrPrivilegedNamespace && !admin {
			continue
		}
		if class == xattrUserNamespace && stat.Kind != ramfs.KindFile && stat.Kind != ramfs.KindDirectory {
			continue
		}
		kept += copy(namespace.xattrList[kept:], name)
		namespace.xattrList[kept] = 0
		kept++
	}
	if kept > len(target) {
		return kept, StatusOK
	}
	copy(target, namespace.xattrList[:kept])
	return kept, StatusOK
}

func (namespace *Namespace) setXattr(owner Owner, mountIndex uint8, node ramfs.NodeID, protected bool, name []byte, value []byte, flags ramfs.XattrFlags) Status {
	if !flags.Valid() || len(value) > ramfs.MaxXattrValue {
		return StatusInvalidArgument
	}
	xattrs, _, status := namespace.xattrNode(owner, mountIndex, node, protected, name, true)
	if status != StatusOK {
		return status
	}
	return mapStatus(xattrs.SetXattr(node, name, value, flags))
}

func (namespace *Namespace) removeXattr(owner Owner, mountIndex uint8, node ramfs.NodeID, protected bool, name []byte) Status {
	xattrs, _, status := namespace.xattrNode(owner, mountIndex, node, protected, name, true)
	if status != StatusOK {
		return status
	}
	return mapStatus(xattrs.RemoveXattr(node, name))
}

// GetXattr reads the named extended attribute of the node path names. The
// caller has expanded path with the request's follow rule.
func (namespace *Namespace) GetXattr(owner Owner, path []byte, name []byte, target []byte) (int, Status) {
	mountIndex, node, protected, status := namespace.resolve(path)
	if status != StatusOK {
		return 0, status
	}
	return namespace.getXattr(owner, mountIndex, node, protected, name, target)
}

// GetXattrOpen reads the named extended attribute of the live object handle
// names. Rename and replacement of its name do not redirect the operation.
func (namespace *Namespace) GetXattrOpen(owner Owner, handle Handle, name []byte, target []byte) (int, Status) {
	entry, status := namespace.file(owner, handle, 0)
	if status != StatusOK {
		return 0, status
	}
	return namespace.getXattr(owner, entry.mount, entry.node, entry.protected, name, target)
}

// GetXattrAt reads the named extended attribute of a path resolved below the
// live directory handle. Parent components are refused and a final symlink
// is changed only with noFollow, like SetMetadataAt.
func (namespace *Namespace) GetXattrAt(owner Owner, handle Handle, path []byte, name []byte, target []byte, noFollow bool) (int, Status) {
	mountIndex, node, protected, status := namespace.xattrAt(owner, handle, path, noFollow)
	if status != StatusOK {
		return 0, status
	}
	return namespace.getXattr(owner, mountIndex, node, protected, name, target)
}

// ListXattr lists the NUL-terminated extended attribute names of path under
// the session's namespace policy.
func (namespace *Namespace) ListXattr(owner Owner, path []byte, target []byte) (int, Status) {
	mountIndex, node, protected, status := namespace.resolve(path)
	if status != StatusOK {
		return 0, status
	}
	return namespace.listXattr(owner, mountIndex, node, protected, target)
}

// ListXattrOpen lists the names of the live object handle names.
func (namespace *Namespace) ListXattrOpen(owner Owner, handle Handle, target []byte) (int, Status) {
	entry, status := namespace.file(owner, handle, 0)
	if status != StatusOK {
		return 0, status
	}
	return namespace.listXattr(owner, entry.mount, entry.node, entry.protected, target)
}

// ListXattrAt lists the names of a relative path below a live directory.
func (namespace *Namespace) ListXattrAt(owner Owner, handle Handle, path []byte, target []byte, noFollow bool) (int, Status) {
	mountIndex, node, protected, status := namespace.xattrAt(owner, handle, path, noFollow)
	if status != StatusOK {
		return 0, status
	}
	return namespace.listXattr(owner, mountIndex, node, protected, target)
}

// SetXattr sets the named extended attribute of path.
func (namespace *Namespace) SetXattr(owner Owner, path []byte, name []byte, value []byte, flags ramfs.XattrFlags) Status {
	if !flags.Valid() || len(value) > ramfs.MaxXattrValue {
		return StatusInvalidArgument
	}
	mountIndex, node, protected, status := namespace.resolve(path)
	if status != StatusOK {
		return status
	}
	return namespace.setXattr(owner, mountIndex, node, protected, name, value, flags)
}

// SetXattrOpen sets the named extended attribute of the live object handle
// names.
func (namespace *Namespace) SetXattrOpen(owner Owner, handle Handle, name []byte, value []byte, flags ramfs.XattrFlags) Status {
	if !flags.Valid() || len(value) > ramfs.MaxXattrValue {
		return StatusInvalidArgument
	}
	entry, status := namespace.file(owner, handle, 0)
	if status != StatusOK {
		return status
	}
	return namespace.setXattr(owner, entry.mount, entry.node, entry.protected, name, value, flags)
}

// SetXattrAt sets the named extended attribute of a relative path below a
// live directory.
func (namespace *Namespace) SetXattrAt(owner Owner, handle Handle, path []byte, name []byte, value []byte, flags ramfs.XattrFlags, noFollow bool) Status {
	if !flags.Valid() || len(value) > ramfs.MaxXattrValue {
		return StatusInvalidArgument
	}
	mountIndex, node, protected, status := namespace.xattrAt(owner, handle, path, noFollow)
	if status != StatusOK {
		return status
	}
	return namespace.setXattr(owner, mountIndex, node, protected, name, value, flags)
}

// RemoveXattr removes the named extended attribute of path.
func (namespace *Namespace) RemoveXattr(owner Owner, path []byte, name []byte) Status {
	mountIndex, node, protected, status := namespace.resolve(path)
	if status != StatusOK {
		return status
	}
	return namespace.removeXattr(owner, mountIndex, node, protected, name)
}

// RemoveXattrOpen removes the named extended attribute of the live object
// handle names.
func (namespace *Namespace) RemoveXattrOpen(owner Owner, handle Handle, name []byte) Status {
	entry, status := namespace.file(owner, handle, 0)
	if status != StatusOK {
		return status
	}
	return namespace.removeXattr(owner, entry.mount, entry.node, entry.protected, name)
}

// RemoveXattrAt removes the named extended attribute of a relative path
// below a live directory.
func (namespace *Namespace) RemoveXattrAt(owner Owner, handle Handle, path []byte, name []byte, noFollow bool) Status {
	mountIndex, node, protected, status := namespace.xattrAt(owner, handle, path, noFollow)
	if status != StatusOK {
		return status
	}
	return namespace.removeXattr(owner, mountIndex, node, protected, name)
}

// xattrAt resolves path below the live directory handle for the xattr
// operations. It mirrors SetMetadataAt: the directory's current location
// anchors traversal, ".." is refused, intermediate links are refused and a
// final link is named only with noFollow.
func (namespace *Namespace) xattrAt(owner Owner, handle Handle, path []byte, noFollow bool) (uint8, ramfs.NodeID, bool, Status) {
	if len(path) == 0 || path[0] == '/' {
		return 0, 0, false, StatusInvalidArgument
	}
	entry, status := namespace.file(owner, handle, 0)
	if status != StatusOK {
		return 0, 0, false, status
	}
	mounted := &namespace.mounts[entry.mount]
	backend := mounted.backend
	stat, backendStatus := backend.Stat(entry.node)
	if backendStatus != ramfs.StatusOK {
		return 0, 0, false, mapStatus(backendStatus)
	}
	if stat.Kind != ramfs.KindDirectory {
		return 0, 0, false, StatusNotDirectory
	}
	node, protected := entry.node, entry.protected
	for offset := 0; offset < len(path); {
		for offset < len(path) && path[offset] == '/' {
			offset++
		}
		if offset == len(path) {
			break
		}
		start := offset
		for offset < len(path) && path[offset] != '/' {
			offset++
		}
		component := path[start:offset]
		if string(component) == "." {
			continue
		}
		if string(component) == ".." {
			return 0, 0, false, StatusInvalidArgument
		}
		name, valid := ramfs.MakeName(component)
		if !valid {
			return 0, 0, false, StatusInvalidArgument
		}
		child, backendStatus := backend.OpenName(node, name)
		if backendStatus != ramfs.StatusOK {
			return 0, 0, false, mapStatus(backendStatus)
		}
		childStat, backendStatus := backend.Stat(child)
		if backendStatus != ramfs.StatusOK {
			return 0, 0, false, mapStatus(backendStatus)
		}
		if childStat.Kind == ramfs.KindSymlink && (offset < len(path) || !noFollow) {
			return 0, 0, false, StatusLoop
		}
		node = child
		protected = protected || namespace.guards(mounted, node)
	}
	return entry.mount, node, protected, StatusOK
}
