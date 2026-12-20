//go:build goos_userspace

package utility

import (
	"goos/internal/capability"
	"goos/kernel/handle"
	"goos/kernel/kcall"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"goos/userspace/runtime/lock"
	"goos/userspace/runtime/sys"
)

// xattrPages is the size of the shared extended attribute object: one 64 KiB
// value or name list.
const xattrPages = ramfs.MaxXattrValue / 4096

// xattrPageState carries extended attribute values between this command and
// the VFS service. Like pathpage it retires the object after an exchange
// whose send outcome is unknown, so a late server mapping cannot reach a
// later request.
type xattrPageState struct {
	mu     lock.Mutex
	object handle.ID
	base   uint64
	memory []byte
}

var xattrPage xattrPageState

func (p *xattrPageState) ensure() bool {
	if p.object != 0 {
		return true
	}
	object, status := sys.MemoryCreate(xattrPages)
	if status != kcall.StatusOK {
		return false
	}
	base, size, status := sys.MemoryMapAnywhere(object, true)
	if status != kcall.StatusOK {
		sys.HandleClose(object)
		return false
	}
	if size < ramfs.MaxXattrValue {
		sys.VMUnmap(base, size)
		sys.HandleClose(object)
		return false
	}
	p.object, p.base, p.memory = object, base, sys.Window(base, size)
	return true
}

// prepare lends a handle to the object for one request. For get and list the
// VFS receives write access to fill the buffer; for set it receives read-only
// access to the value copied here. The caller holds p.mu.
func (p *xattrPageState) prepare(request *vfs.Request, value []byte) (handle.ID, bool) {
	if !p.ensure() {
		return 0, false
	}
	rights := capability.Read | capability.Transfer
	switch request.Operation {
	case vfs.OperationGetXattr, vfs.OperationListXattr:
		rights |= capability.Write
	case vfs.OperationSetXattr:
		if len(value) != int(request.Size) || len(value) > len(p.memory) {
			return 0, false
		}
		copy(p.memory, value)
	default:
		return 0, false
	}
	attached, status := sys.HandleDuplicate(p.object, rights)
	return attached, status == kcall.StatusOK
}

// abandon retires the object and its mapping. Called under p.mu.
func (p *xattrPageState) abandon() {
	object, base, size := p.object, p.base, uint64(len(p.memory))
	p.object, p.base, p.memory = 0, 0, nil
	if object != 0 {
		sys.VMUnmap(base, size)
		sys.HandleClose(object)
	}
}

// callXattr runs one extended attribute exchange. value is the value bytes of
// a set; target receives the value or name list of get or list when it fits.
// The copied bytes are returned while the page is still held, so another
// caller cannot overwrite them.
func (s *vfsSession[T, P]) callXattr(request vfs.Request, value []byte, target []byte) (vfs.Reply, bool) {
	s.hold()
	defer s.end()
	s.paths.Hold()
	defer s.paths.Release()
	xattrPage.mu.Lock()
	defer xattrPage.mu.Unlock()
	var attachments vfsAttachments
	if request.Size != 0 {
		handle, ok := xattrPage.prepare(&request, value)
		if !ok {
			return vfs.Reply{}, false
		}
		attachments.data = handle
		attachments.releaseData = xattrPage.abandon
	}
	reply, ok := s.exchangeAttachments(request, attachments, vfsReplyDeadline, vfsReplyAttempts, 0, nil, nil)
	if ok && reply.Status == vfs.StatusOK && (request.Operation == vfs.OperationGetXattr || request.Operation == vfs.OperationListXattr) {
		required := reply.Size
		if required > ramfs.MaxXattrValue {
			return vfs.Reply{}, false
		}
		if required <= uint64(len(target)) {
			copy(target[:required], xattrPage.memory[:required])
		}
	}
	return reply, ok
}

func xattrRequest(operation vfs.Operation, path []byte, handle vfs.Handle, name []byte, flags ramfs.XattrFlags, size uint32, noFollow bool) vfs.Request {
	request := vfs.Request{Operation: operation, Path: path, Handle: handle, Target: name, XattrFlags: flags, Size: size}
	if noFollow {
		request.Rights = vfs.NoFollow
	}
	return request
}

// GetXattr reads the named extended attribute of path into target. The
// result is the value's full length; when target is shorter than the value
// no bytes are copied, as with the backend contract. The name list and value
// bounds are those of the VFS protocol.
func GetXattr(path []byte, noFollow bool, name []byte, target []byte) (int, vfs.Status) {
	if !ramfs.ValidXattrName(name) {
		return 0, vfs.StatusInvalidArgument
	}
	capacity := len(target)
	if capacity > ramfs.MaxXattrValue {
		capacity = ramfs.MaxXattrValue
	}
	reply, ok := files.callXattr(xattrRequest(vfs.OperationGetXattr, path, 0, name, 0, uint32(capacity), noFollow), nil, target[:capacity])
	if !ok {
		return 0, vfs.StatusPeerDied
	}
	if reply.Status != vfs.StatusOK {
		return 0, reply.Status
	}
	if reply.Size > ramfs.MaxXattrValue {
		return 0, vfs.StatusBackendError
	}
	return int(reply.Size), vfs.StatusOK
}

// ListXattr lists the NUL-terminated extended attribute names of path into
// target. The result is the list's full length; a short target receives no
// bytes.
func ListXattr(path []byte, noFollow bool, target []byte) (int, vfs.Status) {
	capacity := len(target)
	if capacity > ramfs.MaxXattrList {
		capacity = ramfs.MaxXattrList
	}
	reply, ok := files.callXattr(xattrRequest(vfs.OperationListXattr, path, 0, nil, 0, uint32(capacity), noFollow), nil, target[:capacity])
	if !ok {
		return 0, vfs.StatusPeerDied
	}
	if reply.Status != vfs.StatusOK {
		return 0, reply.Status
	}
	if reply.Size > ramfs.MaxXattrList {
		return 0, vfs.StatusBackendError
	}
	return int(reply.Size), vfs.StatusOK
}

// SetXattr sets the named extended attribute of path to value under flags.
func SetXattr(path []byte, noFollow bool, name []byte, value []byte, flags ramfs.XattrFlags) vfs.Status {
	if !ramfs.ValidXattrName(name) || !flags.Valid() || len(value) > ramfs.MaxXattrValue {
		return vfs.StatusInvalidArgument
	}
	reply, ok := files.callXattr(xattrRequest(vfs.OperationSetXattr, path, 0, name, flags, uint32(len(value)), noFollow), value, nil)
	if !ok {
		return vfs.StatusPeerDied
	}
	return reply.Status
}

// RemoveXattr removes the named extended attribute of path.
func RemoveXattr(path []byte, noFollow bool, name []byte) vfs.Status {
	if !ramfs.ValidXattrName(name) {
		return vfs.StatusInvalidArgument
	}
	reply, ok := files.callXattr(xattrRequest(vfs.OperationRemoveXattr, path, 0, name, 0, 0, noFollow), nil, nil)
	if !ok {
		return vfs.StatusPeerDied
	}
	return reply.Status
}
