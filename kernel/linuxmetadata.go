//go:build uefi

package main

// Unix metadata changes use the same mask-based VFS operation as native and
// SFTP callers. Ownership is descriptive and still needs the VFS session's
// separate metadata-admin authority; UID zero has no special treatment.

import (
	"encoding/binary"

	"goos/internal/timekeeping"
	"goos/kernel/arch/amd64"
	linuxcompat "goos/kernel/compat/linux"
	linuxabi "goos/kernel/compat/linux/abi"
	"goos/kernel/mm/vm"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
)

const noteRelativeMetadata = 1 << 4

// liveMetadataPath reports whether raw can stay relative to a live directory
// handle. Parent components and trailing slashes are unsupported.
func liveMetadataPath(raw []byte) bool {
	if len(raw) == 0 || raw[0] == '/' || raw[len(raw)-1] == '/' {
		return false
	}
	for start := 0; start < len(raw); {
		end := start
		for end < len(raw) && raw[end] != '/' {
			end++
		}
		if end-start == 2 && raw[start] == '.' && raw[start+1] == '.' {
			return false
		}
		start = end + 1
	}
	return true
}

// metadataChange decodes what the call asks to change. A change with nothing
// left in it, an access time alone or two omitted times, still checks that
// the file exists.
func (handler *linuxCallHandler) metadataChange(request linuxcompat.Request) (ramfs.MetadataChange, linuxabi.Errno) {
	local := thisCPU()
	arguments := &request.Arguments
	var change ramfs.MetadataChange
	switch request.Number {
	case linuxabi.SysChmod, linuxabi.SysFchmod:
		change.Mask, change.Mode = ramfs.MetadataMode, uint16(arguments[1]&uint64(ramfs.ModePermissions))
		return change, 0
	case linuxabi.SysFchmodat:
		change.Mask, change.Mode = ramfs.MetadataMode, uint16(arguments[2]&uint64(ramfs.ModePermissions))
		return change, 0
	case linuxabi.SysChown, linuxabi.SysLchown, linuxabi.SysFchown:
		return ownershipChange(uint32(arguments[1]), uint32(arguments[2])), 0
	case linuxabi.SysFchownat:
		return ownershipChange(uint32(arguments[2]), uint32(arguments[3])), 0
	}
	if arguments[2] == 0 {
		stamp, errno := handler.nowTimestamp()
		if errno != 0 {
			return change, errno
		}
		change.Mask = ramfs.MetadataAccessed | ramfs.MetadataModified
		change.Accessed, change.Modified = stamp, stamp
		return change, 0
	}
	if !vm.CopyIn(handler.root, arguments[2], local.linuxTimes[:]) {
		return change, linuxabi.EFAULT
	}
	accessSeconds, accessNanos := int64(binary.LittleEndian.Uint64(local.linuxTimes[0:8])), binary.LittleEndian.Uint64(local.linuxTimes[8:16])
	modifySeconds, modifyNanos := int64(binary.LittleEndian.Uint64(local.linuxTimes[16:24])), binary.LittleEndian.Uint64(local.linuxTimes[24:32])
	for _, value := range [...]uint64{accessNanos, modifyNanos} {
		if value != linuxabi.UtimeNow && value != linuxabi.UtimeOmit && value >= uint64(timekeeping.NanosPerSecond) {
			return change, linuxabi.EINVAL
		}
	}
	var now ramfs.Timestamp
	if accessNanos == linuxabi.UtimeNow || modifyNanos == linuxabi.UtimeNow {
		var errno linuxabi.Errno
		now, errno = handler.nowTimestamp()
		if errno != 0 {
			return change, errno
		}
	}
	if accessNanos != linuxabi.UtimeOmit {
		change.Mask |= ramfs.MetadataAccessed
		change.Accessed = ramfs.Timestamp{Seconds: accessSeconds, Nanoseconds: uint32(accessNanos), Available: true}
		if accessNanos == linuxabi.UtimeNow {
			change.Accessed = now
		}
	}
	if modifyNanos != linuxabi.UtimeOmit {
		change.Mask |= ramfs.MetadataModified
		change.Modified = ramfs.Timestamp{Seconds: modifySeconds, Nanoseconds: uint32(modifyNanos), Available: true}
		if modifyNanos == linuxabi.UtimeNow {
			change.Modified = now
		}
	}
	return change, 0
}

func ownershipChange(uid, gid uint32) ramfs.MetadataChange {
	var change ramfs.MetadataChange
	if uid != linuxabi.OwnerUnchanged {
		change.Mask |= ramfs.MetadataUID
		change.UID = uid
	}
	if gid != linuxabi.OwnerUnchanged {
		change.Mask |= ramfs.MetadataGID
		change.GID = gid
	}
	return change
}

func (handler *linuxCallHandler) nowTimestamp() (ramfs.Timestamp, linuxabi.Errno) {
	now, set := realtimeClock.Now(&monotonicClock, amd64.ReadTSC())
	if !set {
		return ramfs.Timestamp{}, linuxabi.EIO
	}
	return ramfs.Timestamp{Seconds: now.Seconds, Nanoseconds: now.Nanoseconds, Available: true}, 0
}

// changeMetadata serves the four calls through the VFS, as status serves
// stat: by path, or by the descriptor's open file when descriptor is set.
func (handler *linuxCallHandler) changeMetadata(request linuxcompat.Request, dirfd int32, pathAddress uint64, descriptor bool) linuxcompat.Result {
	local := thisCPU()
	_, active, errno := handler.vfsStage(request)
	state, found := linuxcompat.FindProcess(handler.root)
	if errno == 0 && !found {
		errno = linuxabi.EIO
	}
	if errno != 0 {
		return linuxErrno(errno)
	}
	change, errno := handler.metadataChange(request)
	if errno != 0 {
		return linuxErrno(errno)
	}
	if !active {
		if descriptor {
			if result, done := handler.beginDescriptorMetadata(request, state, dirfd); done {
				return result
			}
		} else {
			emptyPath := false
			switch request.Number {
			case linuxabi.SysFchownat:
				emptyPath = request.Arguments[4]&linuxabi.AtEmptyPath != 0
			case linuxabi.SysUtimensat:
				emptyPath = request.Arguments[3]&linuxabi.AtEmptyPath != 0
			}
			if emptyPath && pathAddress != 0 {
				raw, errno := handler.copyPath(pathAddress)
				if errno != 0 {
					return linuxErrno(errno)
				}
				descriptor = len(raw) == 0
			}
			if descriptor {
				if result, done := handler.beginDescriptorMetadata(request, state, dirfd); done {
					return result
				}
			} else {
				path, trailing, errno := handler.resolvePath(state, dirfd, pathAddress, &local.linuxResolved)
				live := false
				if errno == 0 && dirfd != linuxabi.AtFDCWD {
					if description, open := state.FDs.Lookup(int(dirfd)); open && description.Kind == linuxcompat.FDVFSDirectory {
						if object, found := linuxcompat.DirectoryObject(state.FamilyID, description.Object); found && object != 0 {
							raw, copyErrno := handler.copyPath(pathAddress)
							if copyErrno != 0 {
								return linuxErrno(copyErrno)
							}
							if len(raw) != 0 && raw[0] != '/' {
								if !liveMetadataPath(raw) {
									return linuxErrno(linuxabi.EOPNOTSUPP)
								}
								note := uint64(noteRelativeMetadata) | object<<8
								if metadataNoFollow(request) {
									note |= noteNoFollow
								}
								if errno := handler.vfsBegin(request, raw, nil, note); errno != 0 {
									return linuxErrno(errno)
								}
								live = true
							}
						}
					}
				}
				if !live {
					device := linuxcompat.DeviceNone
					if errno == 0 {
						device, errno = linuxcompat.LookupDevice(path)
					}
					if errno != 0 {
						return linuxErrno(errno)
					}
					if device != linuxcompat.DeviceNone {
						// Device nodes have no stored Unix metadata to mutate.
						return linuxErrno(linuxabi.EOPNOTSUPP)
					}
					// no-follow metadata calls change a link the path ends
					// in, not its target (ADR 0223). A trailing slash asks for the
					// directory behind the link.
					note := uint64(0)
					if trailing {
						note = noteTrailing
					} else if metadataNoFollow(request) {
						note = noteNoFollow
					}
					if errno == 0 {
						errno = handler.vfsBegin(request, path, nil, note)
					}
					if errno != 0 {
						return linuxErrno(errno)
					}
				}
			}
		}
	}
	pending, path, _, snapshotOK := handler.vfsSnapshot()
	if !snapshotOK {
		return linuxErrno(linuxabi.EIO)
	}
	handle := vfs.Handle(0)
	liveRelative := len(path) != 0 && pending.Note&noteRelativeMetadata != 0
	if liveRelative {
		handle = vfs.Handle(pending.Note >> 8)
	} else if len(path) == 0 {
		handle = vfs.Handle(pending.Note)
	}
	// A trailing slash demands a directory even though the canonical VFS
	// path has no slash. Check it before mutation so a regular file cannot be
	// changed and then reported as ENOTDIR.
	if !liveRelative && len(path) != 0 && pending.Note&noteTrailing != 0 && pending.Stage == 1 {
		probe, errno, blocked := handler.vfsExchange(vfs.Request{Operation: vfs.OperationStat, Path: path}, attachPaths)
		if blocked {
			return linuxBlocked
		}
		if errno != 0 {
			return linuxErrno(errno)
		}
		if probe.Status != vfs.StatusOK {
			handler.vfsFinish()
			return linuxErrno(linuxcompat.VFSErrno(probe.Status, linuxcompat.VFSPermissionAccess, linuxabi.ENOMEM))
		}
		if probe.Kind != ramfs.KindDirectory {
			handler.vfsFinish()
			return linuxErrno(linuxabi.ENOTDIR)
		}
		if errno := handler.vfsNext(1, 2, 0); errno != 0 {
			return linuxErrno(errno)
		}
		pending, path, _, snapshotOK = handler.vfsSnapshot()
		if !snapshotOK || len(path) == 0 || pending.Stage != 2 {
			return linuxErrno(linuxabi.EIO)
		}
	}
	operation := vfs.MetadataRequest(path, handle, change)
	if len(path) != 0 && pending.Note&noteNoFollow != 0 {
		operation.Rights |= vfs.NoFollow
	}
	reply, errno, blocked := handler.vfsExchange(operation, attachPaths)
	if blocked {
		return linuxBlocked
	}
	if errno != 0 {
		return linuxErrno(errno)
	}
	handler.vfsFinish()
	if reply.Status != vfs.StatusOK {
		if reply.Status == vfs.StatusPermissionDenied && change.Mask&(ramfs.MetadataUID|ramfs.MetadataGID) != 0 {
			// The session lacks the separate metadata-admin authority. This is
			// an administrative denial, not a read-only filesystem.
			return linuxErrno(linuxabi.EPERM)
		}
		return linuxErrno(linuxcompat.MutationErrno(reply.Status))
	}
	return linuxcompat.Result{}
}

func metadataNoFollow(request linuxcompat.Request) bool {
	switch request.Number {
	case linuxabi.SysLchown:
		return true
	case linuxabi.SysFchownat:
		return request.Arguments[4]&linuxabi.AtSymlinkNoFollow != 0
	case linuxabi.SysUtimensat:
		return request.Arguments[3]&linuxabi.AtSymlinkNoFollow != 0
	}
	return false
}

// beginDescriptorMetadata starts a change of what descriptor fd holds. A
// pipe or a device keeps nothing to change, and the call succeeds there.
func (handler *linuxCallHandler) beginDescriptorMetadata(request linuxcompat.Request, state *linuxcompat.ProcessState, fd int32) (linuxcompat.Result, bool) {
	description, open := state.FDs.Lookup(int(fd))
	if !open {
		return linuxErrno(linuxabi.EBADF), true
	}
	errno := linuxabi.Errno(0)
	switch description.Kind {
	case linuxcompat.FDVFSFile:
		errno = handler.vfsBegin(request, nil, nil, description.Object)
	case linuxcompat.FDVFSDirectory:
		if object, found := linuxcompat.DirectoryObject(state.FamilyID, description.Object); found && object != 0 {
			errno = handler.vfsBegin(request, nil, nil, object)
			break
		}
		path, named := linuxcompat.DirectoryPath(state.FamilyID, description.Object)
		if !named {
			return linuxErrno(linuxabi.EBADF), true
		}
		errno = handler.vfsBegin(request, path, nil, 0)
	default:
		return linuxErrno(linuxabi.EOPNOTSUPP), true
	}
	return linuxErrno(errno), errno != 0
}
