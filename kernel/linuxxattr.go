//go:build uefi

package main

// Extended attributes on Linux path, no-follow path and descriptor forms. A
// descriptor names the live VFS object it holds; a path follows the request's
// no-follow flag. Names, flags, sizes and user pointers are validated before
// the VFS is asked to change anything. Values move only through the bounded
// per-thread I/O buffer.

import (
	linuxcompat "goos/kernel/compat/linux"
	linuxabi "goos/kernel/compat/linux/abi"
	"goos/kernel/mm/vm"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
)

const (
	xattrStageRequest = uint8(1)
	// xattrStageKind stats the target after a user.* mutation was denied, to
	// tell the kind-based EPERM from the read-only or protected EROFS.
	xattrStageKind = uint8(2)
)

// Filesystem is the Linux filesystem entry point. The extended attribute
// calls take their own small stack frame through xattr; every other call is
// delegated to the shared path and position decoder.
func (handler *linuxCallHandler) Filesystem(request linuxcompat.Request) linuxcompat.Result {
	switch request.Number {
	case linuxabi.SysSetxattr, linuxabi.SysLsetxattr, linuxabi.SysFsetxattr,
		linuxabi.SysGetxattr, linuxabi.SysLgetxattr, linuxabi.SysFgetxattr,
		linuxabi.SysListxattr, linuxabi.SysLlistxattr, linuxabi.SysFlistxattr,
		linuxabi.SysRemovexattr, linuxabi.SysLremovexattr, linuxabi.SysFremovexattr:
		return handler.xattr(request)
	}
	return handler.filesystem(request)
}

type xattrCall uint8

const (
	xattrGet xattrCall = iota + 1
	xattrList
	xattrSet
	xattrRemove
)

type xattrForm uint8

const (
	xattrPath xattrForm = iota + 1
	xattrNoFollow
	xattrFD
)

func xattrCallOf(number linuxabi.Syscall) (xattrCall, xattrForm, bool) {
	switch number {
	case linuxabi.SysSetxattr:
		return xattrSet, xattrPath, true
	case linuxabi.SysLsetxattr:
		return xattrSet, xattrNoFollow, true
	case linuxabi.SysFsetxattr:
		return xattrSet, xattrFD, true
	case linuxabi.SysGetxattr:
		return xattrGet, xattrPath, true
	case linuxabi.SysLgetxattr:
		return xattrGet, xattrNoFollow, true
	case linuxabi.SysFgetxattr:
		return xattrGet, xattrFD, true
	case linuxabi.SysListxattr:
		return xattrList, xattrPath, true
	case linuxabi.SysLlistxattr:
		return xattrList, xattrNoFollow, true
	case linuxabi.SysFlistxattr:
		return xattrList, xattrFD, true
	case linuxabi.SysRemovexattr:
		return xattrRemove, xattrPath, true
	case linuxabi.SysLremovexattr:
		return xattrRemove, xattrNoFollow, true
	case linuxabi.SysFremovexattr:
		return xattrRemove, xattrFD, true
	}
	return 0, 0, false
}

// copyXattrName copies a NUL-terminated extended attribute name into this
// CPU's path scratch. Linux holds a name to XATTR_NAME_MAX bytes; an empty
// name or one with no terminator within XATTR_NAME_MAX+1 bytes is ERANGE.
func (handler *linuxCallHandler) copyXattrName(address uint64) (int, linuxabi.Errno) {
	local := thisCPU()
	limit := ramfs.MaxXattrName + 1
	length := 0
	for length < limit {
		chunk := int(vm.PageSize - (address+uint64(length))%vm.PageSize)
		if chunk > limit-length {
			chunk = limit - length
		}
		if !vm.CopyIn(handler.root, address+uint64(length), local.linuxPath[length:length+chunk]) {
			return 0, linuxabi.EFAULT
		}
		for index := length; index < length+chunk; index++ {
			if local.linuxPath[index] == 0 {
				if index == 0 || index > ramfs.MaxXattrName {
					return 0, linuxabi.ERANGE
				}
				return index, 0
			}
		}
		length += chunk
	}
	return 0, linuxabi.ERANGE
}

func isUserXattrName(name []byte) bool {
	return len(name) >= len("user.") && string(name[:len("user.")]) == "user."
}

func xattrReadErrno(name []byte, status vfs.Status) linuxabi.Errno {
	switch status {
	case vfs.StatusNoAttr:
		return linuxabi.ENODATA
	case vfs.StatusCorrupt:
		return linuxabi.EUCLEAN
	case vfs.StatusUnsupported:
		return linuxabi.EOPNOTSUPP
	case vfs.StatusPermissionDenied:
		if isUserXattrName(name) {
			return linuxabi.EACCES
		}
		return linuxabi.EPERM
	case vfs.StatusInvalidArgument:
		return linuxabi.EINVAL
	case vfs.StatusNameTooLong:
		return linuxabi.ERANGE
	case vfs.StatusNoSpace:
		return linuxabi.ENOSPC
	case vfs.StatusAlreadyExists:
		return linuxabi.EEXIST
	}
	return linuxcompat.VFSErrno(status, linuxcompat.VFSPermissionAccess, 0)
}

func xattrMutationErrno(name []byte, status vfs.Status) linuxabi.Errno {
	switch status {
	case vfs.StatusNoAttr:
		return linuxabi.ENODATA
	case vfs.StatusAlreadyExists:
		return linuxabi.EEXIST
	case vfs.StatusNoSpace:
		return linuxabi.ENOSPC
	case vfs.StatusUnsupported:
		return linuxabi.EOPNOTSUPP
	case vfs.StatusCorrupt:
		return linuxabi.EUCLEAN
	case vfs.StatusInvalidArgument:
		return linuxabi.EINVAL
	case vfs.StatusNameTooLong:
		return linuxabi.ERANGE
	case vfs.StatusPermissionDenied:
		if isUserXattrName(name) {
			return linuxabi.EROFS
		}
		return linuxabi.EPERM
	}
	return linuxcompat.MutationErrno(status)
}

// xattr serves all twelve extended attribute calls through one bounded state
// machine. The full attribute name travels in the continuation's target
// slot, so a blocked exchange never rereads user memory.
//
//go:noinline
func (handler *linuxCallHandler) xattr(request linuxcompat.Request) linuxcompat.Result {
	local := thisCPU()
	call, form, ok := xattrCallOf(request.Number)
	if !ok {
		return linuxErrno(linuxabi.ENOSYS)
	}
	arguments := &request.Arguments
	_, active, errno := handler.vfsStage(request)
	state, found := linuxcompat.FindProcess(handler.root)
	if errno == 0 && !found {
		errno = linuxabi.EIO
	}
	if errno != 0 {
		return linuxErrno(errno)
	}
	var pathAddress, nameAddress, valueAddress, size, flags uint64
	var fd int32
	switch call {
	case xattrSet:
		if form == xattrFD {
			fd, nameAddress, valueAddress, size, flags = int32(arguments[0]), arguments[1], arguments[2], arguments[3], arguments[4]
		} else {
			pathAddress, nameAddress, valueAddress, size, flags = arguments[0], arguments[1], arguments[2], arguments[3], arguments[4]
		}
	case xattrGet:
		if form == xattrFD {
			fd, nameAddress, valueAddress, size = int32(arguments[0]), arguments[1], arguments[2], arguments[3]
		} else {
			pathAddress, nameAddress, valueAddress, size = arguments[0], arguments[1], arguments[2], arguments[3]
		}
	case xattrList:
		if form == xattrFD {
			fd, valueAddress, size = int32(arguments[0]), arguments[1], arguments[2]
		} else {
			pathAddress, valueAddress, size = arguments[0], arguments[1], arguments[2]
		}
	case xattrRemove:
		if form == xattrFD {
			fd, nameAddress = int32(arguments[0]), arguments[1]
		} else {
			pathAddress, nameAddress = arguments[0], arguments[1]
		}
	}

	if !active {
		var path []byte
		var note uint64
		if form == xattrFD {
			description, open := state.FDs.Lookup(int(fd))
			if !open {
				return linuxErrno(linuxabi.EBADF)
			}
			switch description.Kind {
			case linuxcompat.FDVFSFile:
				if description.Object == 0 {
					return linuxErrno(linuxabi.EBADF)
				}
				note = description.Object
			case linuxcompat.FDVFSDirectory:
				if object, found := linuxcompat.DirectoryObject(state.FamilyID, description.Object); found && object != 0 {
					note = object
				} else {
					named, ok := linuxcompat.DirectoryPath(state.FamilyID, description.Object)
					if !ok || len(named) == 0 || len(named) > len(local.linuxResolved) {
						return linuxErrno(linuxabi.EBADF)
					}
					size := copy(local.linuxResolved[:], named)
					path = local.linuxResolved[:size]
				}
			default:
				return linuxErrno(linuxabi.EOPNOTSUPP)
			}
		}
		if call == xattrSet {
			if size > ramfs.MaxXattrValue {
				return linuxErrno(linuxabi.E2BIG)
			}
			if flags&^(linuxabi.XattrCreate|linuxabi.XattrReplace) != 0 {
				return linuxErrno(linuxabi.EINVAL)
			}
		}
		nameLength := 0
		if call != xattrList {
			nameLength, errno = handler.copyXattrName(nameAddress)
			if errno != 0 {
				return linuxErrno(errno)
			}
		}
		if call == xattrSet && size != 0 {
			if !userRange(valueAddress, size) {
				return linuxErrno(linuxabi.EFAULT)
			}
			owner, owned := handler.self()
			if !owned {
				return linuxErrno(linuxabi.ENOMEM)
			}
			object, ready := ioBuffer(handler.task, state, owner)
			if !ready {
				return linuxErrno(linuxabi.ENOMEM)
			}
			if handler.accessible(valueAddress, size, false) != size || !handler.ioTransfer(object, 0, valueAddress, size, false) {
				return linuxErrno(linuxabi.EFAULT)
			}
		}
		if form != xattrFD {
			path, _, errno = handler.resolvePath(state, linuxabi.AtFDCWD, pathAddress, &local.linuxResolved)
			if errno != 0 {
				return linuxErrno(errno)
			}
			device, deviceErrno := linuxcompat.LookupDevice(path)
			if deviceErrno != 0 {
				return linuxErrno(deviceErrno)
			}
			if device != linuxcompat.DeviceNone {
				return linuxErrno(linuxabi.EOPNOTSUPP)
			}
			if form == xattrNoFollow {
				note = noteNoFollow
			}
			if call != xattrList {
				// resolvePath used this CPU's path scratch; copy the name
				// again so the continuation owns its checked copy.
				nameLength, errno = handler.copyXattrName(nameAddress)
				if errno != 0 {
					return linuxErrno(errno)
				}
			}
		}
		var name []byte
		if call != xattrList {
			name = local.linuxPath[:nameLength]
		}
		if errno := handler.vfsBegin(request, path, name, note); errno != 0 {
			return linuxErrno(errno)
		}
	}

	for {
		pending, path, name, snapshotOK := handler.vfsSnapshot()
		if !snapshotOK {
			return linuxErrno(linuxabi.EIO)
		}
		handle := vfs.Handle(0)
		if len(path) == 0 {
			handle = vfs.Handle(pending.Note)
		}
		switch pending.Stage {
		case xattrStageRequest:
			var operation vfs.Request
			var attachment vfsAttachment
			switch call {
			case xattrSet:
				operation = vfs.Request{Operation: vfs.OperationSetXattr, Target: name, Size: uint32(size), XattrFlags: ramfs.XattrFlags(flags)}
				attachment = attachXattrSource
			case xattrGet:
				capacity := size
				if capacity > ramfs.MaxXattrValue {
					capacity = ramfs.MaxXattrValue
				}
				operation = vfs.Request{Operation: vfs.OperationGetXattr, Target: name, Size: uint32(capacity)}
				attachment = attachXattrSink
			case xattrList:
				capacity := size
				if capacity > ramfs.MaxXattrList {
					capacity = ramfs.MaxXattrList
				}
				operation = vfs.Request{Operation: vfs.OperationListXattr, Size: uint32(capacity)}
				attachment = attachXattrSink
			case xattrRemove:
				operation = vfs.Request{Operation: vfs.OperationRemoveXattr, Target: name}
				attachment = attachXattrSource
			}
			if len(path) == 0 {
				operation.Handle = handle
			} else {
				operation.Path = path
				if form == xattrNoFollow {
					operation.Rights = vfs.NoFollow
				}
			}
			reply, errno, blocked := handler.vfsExchange(operation, attachment)
			if blocked {
				return linuxBlocked
			}
			if errno != 0 {
				return linuxErrno(errno)
			}
			if call == xattrGet || call == xattrList {
				if reply.Status == vfs.StatusOK {
					required := reply.Size
					if required > ramfs.MaxXattrValue {
						handler.vfsFinish()
						return linuxErrno(linuxabi.EIO)
					}
					capacity := size
					if capacity > ramfs.MaxXattrValue {
						capacity = ramfs.MaxXattrValue
					}
					if capacity != 0 && required > capacity {
						handler.vfsFinish()
						return linuxErrno(linuxabi.ERANGE)
					}
					if capacity != 0 && required != 0 {
						if !userRange(valueAddress, required) {
							handler.vfsFinish()
							return linuxErrno(linuxabi.EFAULT)
						}
						owner, owned := handler.self()
						if !owned {
							handler.vfsFinish()
							return linuxErrno(linuxabi.EFAULT)
						}
						object, ready := ioBuffer(handler.task, state, owner)
						if !ready || !handler.ioTransfer(object, 0, valueAddress, required, true) {
							handler.vfsFinish()
							return linuxErrno(linuxabi.EFAULT)
						}
					}
					handler.vfsFinish()
					return linuxcompat.Result{Value: required}
				}
				handler.vfsFinish()
				return linuxErrno(xattrReadErrno(name, reply.Status))
			}
			if reply.Status == vfs.StatusPermissionDenied && isUserXattrName(name) {
				if errno := handler.vfsNext(xattrStageRequest, xattrStageKind, 0); errno != 0 {
					return linuxErrno(errno)
				}
				continue
			}
			handler.vfsFinish()
			if reply.Status != vfs.StatusOK {
				return linuxErrno(xattrMutationErrno(name, reply.Status))
			}
			return linuxcompat.Result{}
		case xattrStageKind:
			operation := vfs.Request{Operation: vfs.OperationStat}
			if len(path) == 0 {
				operation.Handle = handle
			} else {
				operation.Path = path
				if form == xattrNoFollow {
					operation.Rights = vfs.NoFollow
				}
			}
			reply, errno, blocked := handler.vfsExchange(operation, attachPaths)
			if blocked {
				return linuxBlocked
			}
			if errno != 0 {
				return linuxErrno(errno)
			}
			handler.vfsFinish()
			if reply.Status == vfs.StatusOK && reply.Kind != ramfs.KindFile && reply.Kind != ramfs.KindDirectory {
				return linuxErrno(linuxabi.EPERM)
			}
			return linuxErrno(linuxabi.EROFS)
		default:
			handler.vfsFinish()
			return linuxErrno(linuxabi.EIO)
		}
	}
}
