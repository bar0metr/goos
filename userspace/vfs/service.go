// Package vfsservice implements the bounded userspace VFS request dispatcher.
package vfsservice

import (
	"goos/internal/limits"
	"goos/kernel/initramfs"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
)

type Service struct {
	fs        ramfs.FileSystem
	namespace vfs.Namespace
	readData  [vfs.MaxReplyData]byte
	image     initramfs.Archive
	// imageMounts has a bit for each mount slot of the archive: /bootstrap
	// and /etc, which are never unmounted.
	imageMounts uint16
	// persistent is the volume the FAT32 filesystem service serves (ADR
	// 0096). The VFS holds no filesystem code and no block endpoint for it.
	persistent Remote
	// persistentRoot is the root the volume was mounted with, so a restarted
	// service can be checked to serve the same one.
	persistentRoot    ramfs.NodeID
	persistentMounted bool
	// systemNode is the volume's system directory, protected from the moment
	// the volume is mounted, or zero for a volume without one (ADR 0175).
	systemNode ramfs.NodeID
	// published records that /system and /apps are mounted.
	published bool
	// volumes are the additional volumes, slot 1 at index 0 (ADR 0222).
	volumes [vfs.MaxVolumes]volumeBackend
	// copyFault, when set, checks read-path copies (SetCopyFault).
	copyFault CopyFaultHandler
	// expandedPath and expandedTarget hold a request's paths once symbolic
	// links are followed (ADR 0223).
	expandedPath   [vfs.MaxPath]byte
	expandedTarget [vfs.MaxPath]byte
}

// MountBootstrap mounts the boot archive read-only at /bootstrap, the
// programs the system starts from before storage is up and recovery runs
// from without it (ADR 0175). The archive is untrusted input, so a malformed
// image is refused here rather than at a later lookup.
func (service *Service) MountBootstrap(archive []byte) bool {
	if !service.image.Init(archive) {
		return false
	}
	// The kernel finds PID 1 as the member system/init, so the archive keeps
	// its members under system/. The mount root is that directory: the
	// member system/bin/ls is /bootstrap/bin/ls.
	name, valid := ramfs.MakeName([]byte(archiveDirectory))
	if !valid {
		return false
	}
	root, status := service.image.OpenName(service.image.Root(), name)
	if status != ramfs.StatusOK {
		return false
	}
	if service.namespace.Mount([]byte(BootstrapPath), &service.image, root) != vfs.StatusOK {
		return false
	}
	service.imageMounts = 1 << service.mountIndex(BootstrapPath)
	return service.mountEtc(root)
}

func (service *Service) mountIndex(path string) uint8 {
	index, _, _ := service.namespace.Resolve([]byte(path))
	return index
}

// onImage reports a path on a mount of the boot archive. The archive takes
// no write, so a write open there is refused at once, as one below the
// protected system directory is, rather than with the first write.
func (service *Service) onImage(path []byte) bool {
	index, _, status := service.namespace.Resolve(path)
	return status == vfs.StatusOK && service.imageMounts&(1<<index) != 0
}

// mountEtc mounts the archive's etc directory at /etc, when it has one: the
// static configuration a C library reads, such as resolv.conf and hosts.
// The archive refuses every change, so /etc is read-only under both its
// names, and it is there with or without a volume.
func (service *Service) mountEtc(root ramfs.NodeID) bool {
	name, _ := ramfs.MakeName([]byte(etcDirectory))
	etc, status := service.image.OpenName(root, name)
	if status == ramfs.StatusNotFound {
		return true
	}
	if status != ramfs.StatusOK {
		return false
	}
	if stat, status := service.image.Stat(etc); status != ramfs.StatusOK || stat.Kind != ramfs.KindDirectory {
		return false
	}
	if service.namespace.Mount([]byte(EtcPath), &service.image, etc) != vfs.StatusOK {
		return false
	}
	service.imageMounts |= 1 << service.mountIndex(EtcPath)
	return true
}

const (
	// archiveDirectory is the archive directory mounted at BootstrapPath,
	// and etcDirectory the directory inside it mounted at EtcPath.
	archiveDirectory = "system"
	BootstrapPath    = "/bootstrap"
	etcDirectory     = "etc"
	EtcPath          = "/etc"
	// systemDirectory and appsDirectory are the volume directories
	// published at SystemPath and AppsPath.
	systemDirectory = "system"
	appsDirectory   = "apps"
	SystemPath      = "/system"
	AppsPath        = "/apps"
)

// persistentMounts names the directories of the persistent volume that get
// their own place in the namespace. User data and mutable system state are
// separate entries so the layout distinguishes them from the immutable system
// image, as the architecture requires, without needing a second device. The
// whole volume stays reachable at /persist; the namespace refuses to remove a
// directory another mount points at, so the two names cannot diverge.
var persistentMounts = [...]struct{ path, directory string }{
	{"/home", "home"},
	{"/state", "state"},
}

// AttachFilesystem connects the filesystem service at the other end of
// transport. The first attach mounts its volume at /persist, /home and /state
// and protects its system directory; a later one, after the service was
// restarted, only checks that the new instance serves the volume those mounts
// name, with the system directory where it was, so open files, mounts, and the
// protection stay valid across the restart. A service that refuses its volume
// leaves the namespace without persistent mounts rather than without a root.
func (service *Service) AttachFilesystem(transport Transport) bool {
	service.persistent.transport = transport
	service.namespace.Invalidate()
	root, status := service.persistent.Root()
	if status != ramfs.StatusOK {
		service.persistent.transport = nil
		return false
	}
	if service.persistentMounted {
		if root != service.persistentRoot || service.lookupSystem(root) != service.systemNode {
			return false
		}
		// Files stay open across the restart: each gets an object from the
		// new instance, found again by where its name is.
		service.namespace.ReacquireObjects(&service.persistent)
		return true
	}
	if !service.mountPersistent(root) {
		// Mounting /persist, /home and /state is one operation. None can have
		// live references before AttachFilesystem returns, so this rollback
		// cannot be busy.
		service.namespace.UnmountBackend(&service.persistent)
		service.persistent.transport = nil
		return false
	}
	// No file of the volume is open yet, so nothing can have been granted
	// write access below the system directory before it is protected.
	service.systemNode = service.lookupSystem(root)
	if service.systemNode != 0 && service.namespace.Protect(&service.persistent, service.systemNode) != vfs.StatusOK {
		service.namespace.UnmountBackend(&service.persistent)
		service.persistent.transport = nil
		service.systemNode = 0
		return false
	}
	service.persistentRoot, service.persistentMounted = root, true
	return true
}

// lookupSystem returns the volume's system directory, or zero when the volume
// has none or the name is not a directory. It never creates one: a volume
// without an installed system is not given an empty one.
func (service *Service) lookupSystem(root ramfs.NodeID) ramfs.NodeID {
	name, _ := ramfs.MakeName([]byte(systemDirectory))
	node, status := service.persistent.OpenName(root, name)
	if status != ramfs.StatusOK {
		return 0
	}
	if stat, status := service.persistent.Stat(node); status != ramfs.StatusOK || stat.Kind != ramfs.KindDirectory {
		return 0
	}
	return node
}

// SystemProtected reports whether the mounted volume has a system directory
// and the namespace protects it.
func (service *Service) SystemProtected() bool {
	node, protected := service.namespace.Protected(&service.persistent)
	return service.persistentMounted && service.systemNode != 0 && protected && node == service.systemNode
}

// Publish mounts the protected system directory at /system and the volume's
// applications at /apps, creating the apps directory if the volume lacks it.
// Both appear or neither does. Publishing what is already published succeeds.
func (service *Service) Publish() vfs.Status {
	if service.published {
		return vfs.StatusOK
	}
	if !service.SystemProtected() {
		return vfs.StatusNotFound
	}
	apps, ok := service.persistentDirectory(service.persistentRoot, appsDirectory)
	if !ok {
		return vfs.StatusBackendError
	}
	if status := service.namespace.Mount([]byte(SystemPath), &service.persistent, service.systemNode); status != vfs.StatusOK {
		return status
	}
	if status := service.namespace.Mount([]byte(AppsPath), &service.persistent, apps); status != vfs.StatusOK {
		// Nothing can have opened a file through /system yet.
		service.namespace.UnmountPath([]byte(SystemPath))
		return status
	}
	service.published = true
	return vfs.StatusOK
}

// Withdraw removes /apps and /system. A file still open through either makes
// it busy, and then neither is removed.
func (service *Service) Withdraw() vfs.Status {
	if !service.published {
		return vfs.StatusOK
	}
	if status := service.namespace.UnmountPath([]byte(AppsPath)); status != vfs.StatusOK && status != vfs.StatusNotFound {
		return status
	}
	if status := service.namespace.UnmountPath([]byte(SystemPath)); status != vfs.StatusOK && status != vfs.StatusNotFound {
		// Put /apps back, so the namespace is as it was.
		if apps, ok := service.persistentDirectory(service.persistentRoot, appsDirectory); ok {
			service.namespace.Mount([]byte(AppsPath), &service.persistent, apps)
		}
		return status
	}
	service.published = false
	return vfs.StatusOK
}

// Published reports whether /system and /apps are mounted.
func (service *Service) Published() bool { return service.published }

// AttachCache gives the persistent backend the file cache it shares with the
// filesystem service (ADR 0098). Without it the volume can be listed but no
// file on it read or written.
func (service *Service) AttachCache(memory []byte) bool {
	return service.persistent.AttachCache(memory)
}

// DetachFilesystem forgets a filesystem service that has gone. Its mounts stay
// in the namespace and answer with I/O errors until a restarted service is
// attached.
func (service *Service) DetachFilesystem() {
	service.persistent.transport = nil
	service.namespace.Invalidate()
}

// UnmountFilesystem flushes and atomically removes every namespace alias of
// the persistent backend. Open files make the operation busy; a flush failure
// leaves the namespace and transport intact.
func (service *Service) UnmountFilesystem() vfs.Status {
	if !service.persistentMounted {
		return vfs.StatusNotFound
	}
	if !service.persistent.Flush() {
		return vfs.StatusBackendError
	}
	if status := service.namespace.UnmountBackend(&service.persistent); status != vfs.StatusOK {
		return status
	}
	service.persistent.transport = nil
	service.persistentRoot = 0
	service.persistentMounted = false
	service.systemNode, service.published = 0, false
	service.persistent.forgetAll()
	return vfs.StatusOK
}

// PersistentMounted reports whether the persistent volume is in the namespace.
func (service *Service) PersistentMounted() bool { return service.persistentMounted }

// Sync makes every completed write to the persistent volume durable. With no
// volume mounted there is nothing to make durable, so a machine without one
// can still be switched off; a mounted volume whose service has gone fails.
func (service *Service) Sync() bool {
	if !service.persistentMounted {
		return true
	}
	return service.persistent.Flush()
}

func (service *Service) mountPersistent(root ramfs.NodeID) bool {
	if service.namespace.Mount([]byte("/persist"), &service.persistent, root) != vfs.StatusOK {
		return false
	}
	for _, mount := range persistentMounts {
		node, ok := service.persistentDirectory(root, mount.directory)
		if !ok || service.namespace.Mount([]byte(mount.path), &service.persistent, node) != vfs.StatusOK {
			return false
		}
	}
	return true
}

// persistentDirectory returns the volume directory of the given name, creating
// it on a volume that does not have one yet. A name already taken by a regular
// file is an error rather than something to overwrite.
func (service *Service) persistentDirectory(root ramfs.NodeID, name string) (ramfs.NodeID, bool) {
	value, valid := ramfs.MakeName([]byte(name))
	if !valid {
		return 0, false
	}
	node, status := service.persistent.OpenName(root, value)
	if status == ramfs.StatusNotFound {
		node, status = service.persistent.MkdirName(root, value)
		service.namespace.Invalidate()
	}
	if status != ramfs.StatusOK {
		return 0, false
	}
	stat, status := service.persistent.Stat(node)
	if status != ramfs.StatusOK || stat.Kind != ramfs.KindDirectory {
		return 0, false
	}
	return node, true
}

// ConfigureRAMFS sets where the volatile root keeps its pages and how much it
// may hold (ADR 0105). It must come before Init; without it the root uses the
// default store and limits.
func (service *Service) ConfigureRAMFS(store ramfs.Store, limits ramfs.Limits) bool {
	return service.fs.Configure(store, limits)
}

// SetRAMFSClock supplies the native realtime clock used for volatile metadata.
func (service *Service) SetRAMFSClock(clock func() (ramfs.Timestamp, bool)) {
	service.fs.SetClock(clock)
}

// RAMFSUsage reports what the volatile root holds against its limits.
func (service *Service) RAMFSUsage() ramfs.Usage { return service.fs.Usage() }

// Init builds the volatile root with its /tmp, /run and /mnt, the directory
// additional volumes are mounted below (ADR 0222). /bootstrap, /etc,
// /system and /apps are not created here: they are mount points, and the namespace
// lists a mount in its parent directory without needing a placeholder to
// stand in for it.
func (service *Service) Init() bool {
	root := service.fs.Init()
	for _, name := range [...]string{"tmp", "run", "mnt"} {
		if _, status := service.fs.Mkdir(root, []byte(name)); status != ramfs.StatusOK {
			return false
		}
	}
	// The mount points of the system are kept free while nothing is mounted
	// there: a /system a client made in the volatile root is never mistaken
	// for the installed one (ADR 0175).
	for _, path := range [...]string{BootstrapPath, SystemPath, AppsPath, EtcPath} {
		if service.namespace.Reserve([]byte(path)) != vfs.StatusOK {
			return false
		}
	}
	return service.namespace.Mount([]byte("/"), &service.fs, root) == vfs.StatusOK
}

// ReadFile reads from an open file at its position into target, which may be
// as large as the caller likes, and advances the position. The bulk
// operations use it with the memory a client attached (ADR 0107).
func (service *Service) ReadFile(owner vfs.Owner, file vfs.Handle, target []byte) (int, vfs.Status) {
	return service.namespace.Read(owner, file, target)
}

// PrepareExecutable pins file against writes and truncation. The pin follows
// the stable open object across rename and ends when its session closes.
func (service *Service) PrepareExecutable(owner vfs.Owner, file vfs.Handle) vfs.Status {
	return service.namespace.PrepareExecutable(owner, file)
}

// ReadFileAt reads source bytes without disturbing the ordinary file cursor.
func (service *Service) ReadFileAt(owner vfs.Owner, file vfs.Handle, offset uint64, target []byte) (int, vfs.Status) {
	return service.namespace.ReadAt(owner, file, offset, target)
}

// WriteFile writes data to an open file at its position and advances it.
func (service *Service) WriteFile(owner vfs.Owner, file vfs.Handle, data []byte) (int, vfs.Status) {
	return service.namespace.Write(owner, file, data)
}

// CloseSession closes the files a session left open when it went.
func (service *Service) CloseSession(owner vfs.Owner) int {
	closed := service.namespace.CloseOwner(owner)
	service.namespace.ForgetAuthority(owner)
	service.namespace.ForgetIdentity(owner)
	return closed
}

// ValidationOpenState observes namespace ownership and successful persistent
// backend reference operations. Counters advance only in validation builds.
func (service *Service) ValidationOpenState(owner vfs.Owner) (int, uint64, uint64) {
	return service.namespace.OpenBy(owner), service.persistent.validationAcquired, service.persistent.validationReleased
}

// Rooted reports whether the session is limited to a root.
func (service *Service) Rooted(owner vfs.Owner) bool { return service.namespace.Rooted(owner) }

// BackendBatchCounters counts the batched listing exchanges with a filesystem
// service and the records they brought back.
type BackendBatchCounters struct {
	Requests uint64
	Entries  uint64
}

// ListingCounters reports the namespace's scope work and the directory
// exchanges the persistent backend has made.
func (service *Service) ListingCounters() (vfs.AuthorityCounters, uint64) {
	return service.namespace.AuthorityCounters(), service.persistent.readDirs
}

// BackendBatchCounters reports the persistent backend's batched exchanges.
func (service *Service) BackendBatchCounters() BackendBatchCounters {
	return service.persistent.batch
}

// ReadDirBatch serves one batched listing, writing records to the start of
// target, the object the client attached. Its limit is the smallest of the two
// sizes, the protocol's, and what the request asks for; a client too small for
// the longest record is refused rather than handed a listing that could never
// advance.
func (service *Service) ReadDirBatch(owner vfs.Owner, request vfs.Request, target []byte) vfs.Reply {
	reply := vfs.Reply{Operation: request.Operation}
	if tooLong(request.Path) {
		reply.Status = vfs.StatusNameTooLong
		return reply
	}
	if request.Offset > uint64(^uint32(0)) {
		reply.Status = vfs.StatusInvalidArgument
		return reply
	}
	if status := service.expand(owner, &request); status != vfs.StatusOK {
		reply.Status = status
		return reply
	}
	if len(target) > vfs.MaxDirBatch {
		target = target[:vfs.MaxDirBatch]
	}
	if request.Size != 0 {
		if limit := max(int(request.Size), ramfs.MaxDirRecord); limit < len(target) {
			target = target[:limit]
		}
	}
	batch, status := service.namespace.ReadDirBatchFor(owner, request.Path, int(request.Offset), target)
	reply.Status = status
	if status == vfs.StatusOK {
		reply.Size, reply.Cursor, reply.BatchCount, reply.BatchEnd = uint64(batch.Used), uint32(batch.Next), uint16(batch.Count), batch.End
	}
	return reply
}

// InstallScope and SetAuthority are PID 1 controls, not session operations.
func (service *Service) InstallScope(slot uint8, path []byte, subtree bool, denied vfs.Rights) vfs.Status {
	return service.namespace.InstallScope(slot, path, subtree, denied)
}

func (service *Service) SetAuthority(owner vfs.Owner, authority vfs.Authority) vfs.Status {
	return service.namespace.SetAuthority(owner, authority)
}

// SetIdentity records the trusted principal of a session. It is a PID 1
// control, not a session operation (ADR 0234).
func (service *Service) SetIdentity(owner vfs.Owner, identity vfs.SessionIdentity) vfs.Status {
	return service.namespace.SetIdentity(owner, identity)
}

// ForgetIdentity drops a session's identity, and ForgetAuthority its
// authority, without closing files. They undo a failed session open.
func (service *Service) ForgetIdentity(owner vfs.Owner) { service.namespace.ForgetIdentity(owner) }

// ForgetAuthority drops a session's authority.
func (service *Service) ForgetAuthority(owner vfs.Owner) { service.namespace.ForgetAuthority(owner) }

// Dispatch serves one request from the session owner. File handles are the
// session's own: another session's handle is not found.
func (service *Service) Dispatch(owner vfs.Owner, request vfs.Request) vfs.Reply {
	return service.DispatchData(owner, request, nil)
}

// DispatchData serves one request with data, the attached value buffer of an
// extended attribute request: the value to set, or the capacity the get and
// list operations may fill. Other operations ignore data.
func (service *Service) DispatchData(owner vfs.Owner, request vfs.Request, data []byte) vfs.Reply {
	reply := vfs.Reply{Operation: request.Operation}
	// A path over the native limits is refused as such, not as a malformed
	// request, so a client can say what is wrong (ADR 0110).
	if tooLong(request.Path) || tooLong(request.Target) {
		reply.Status = vfs.StatusNameTooLong
		return reply
	}
	if status := service.expand(owner, &request); status != vfs.StatusOK {
		reply.Status = status
		return reply
	}
	if status := service.authorize(owner, request); status != vfs.StatusOK {
		reply.Status = status
		return reply
	}
	switch request.Operation {
	case vfs.OperationOpen:
		if (request.Rights&vfs.Write != 0 || request.OpenFlags&vfs.OpenTruncate != 0) && service.onImage(request.Path) {
			reply.Status = vfs.StatusPermissionDenied
			break
		}
		// Open resolves the creation default exactly like Create/Mkdir: only a
		// caller-set mode is used, otherwise the documented file default.
		mode := request.Mode
		if !request.ModeSet {
			mode = vfs.DefaultFileMode
		}
		reply.Handle, reply.Kind, reply.Status = service.namespace.OpenIntentMode(owner, request.Path, request.Rights&^vfs.NoFollow, request.OpenFlags, mode)
	case vfs.OperationClose:
		reply.Status = service.namespace.Close(owner, request.Handle)
	case vfs.OperationRead:
		size := int(request.Size)
		if size > len(service.readData) {
			size = len(service.readData)
		}
		count, status := service.namespace.Read(owner, request.Handle, service.readData[:size])
		reply.Status, reply.Data, reply.Size = status, service.readData[:count], uint64(count)
	case vfs.OperationWrite:
		count, status := service.namespace.Write(owner, request.Handle, request.Data)
		reply.Status, reply.Size = status, uint64(count)
	case vfs.OperationSeek:
		reply.Status = service.namespace.Seek(owner, request.Handle, request.Offset)
	case vfs.OperationCreate, vfs.OperationMkdir:
		directory := request.Operation == vfs.OperationMkdir
		mode := request.Mode
		if !request.ModeSet {
			mode = vfs.DefaultFileMode
			if directory {
				mode = vfs.DefaultDirMode
			}
		}
		reply.Status = service.namespace.CreateAs(owner, request.Path, directory, mode)
	case vfs.OperationReadDir:
		entry, cursor, status := service.namespace.ReadDirFor(owner, request.Path, int(request.Offset))
		reply.Status, reply.Cursor = status, uint32(cursor)
		if status == vfs.StatusOK {
			reply.Kind, reply.Size, reply.Name = entry.Stat.Kind, entry.Stat.Size, entry.Name[:entry.Size]
			reply.Node = uint64(entry.Stat.ID)
			reply.Created, reply.Modified = entry.Stat.Created, entry.Stat.Modified
			reply.Attributes, reply.AttributesAvailable = entry.Stat.Attributes, entry.Stat.AttributesAvailable
			reply.MountID = vfs.MountID(entry.Stat.MountID)
		}
	case vfs.OperationRename:
		reply.Status = service.namespace.Rename(request.Path, request.Target)
	case vfs.OperationReplace:
		reply.Status = service.namespace.Replace(request.Path, request.Target)
	case vfs.OperationUnlink:
		reply.Status = service.namespace.Unlink(request.Path)
	case vfs.OperationStat:
		// A stat with a handle and no path describes that open file.
		var stat ramfs.Stat
		var status vfs.Status
		if len(request.Path) == 0 && request.Handle != 0 {
			stat, status = service.namespace.StatOpen(owner, request.Handle)
		} else {
			stat, status = service.namespace.Stat(request.Path)
		}
		reply.Status, reply.Kind, reply.Size = status, stat.Kind, stat.Size
		reply.Node = uint64(stat.ID)
		reply.Created, reply.Modified = stat.Created, stat.Modified
		reply.Attributes, reply.AttributesAvailable = stat.Attributes, stat.AttributesAvailable
		reply.MountID = vfs.MountID(stat.MountID)
		if status == vfs.StatusOK {
			reply.Unix = stat.Unix
		}
	case vfs.OperationReadLink:
		target, status := service.namespace.ReadLink(owner, request.Path)
		reply.Status, reply.Name = status, target
	case vfs.OperationSymlink:
		if service.onImage(request.Path) {
			reply.Status = vfs.StatusPermissionDenied
			break
		}
		reply.Status = service.namespace.SymlinkAs(owner, request.Path, request.Target)
	case vfs.OperationLink:
		if service.onImage(request.Target) {
			reply.Status = vfs.StatusPermissionDenied
			break
		}
		reply.Status = service.namespace.Link(request.Path, request.Target)
	case vfs.OperationTruncate:
		if len(request.Path) == 0 {
			reply.Status = service.namespace.TruncateOpen(owner, request.Handle, request.Offset)
		} else {
			reply.Status = service.namespace.Truncate(request.Path, request.Offset)
		}
	case vfs.OperationSetMetadata:
		change, valid := vfs.MetadataChangeOf(request)
		switch {
		case !valid:
			reply.Status = vfs.StatusInvalidArgument
		case len(request.Path) != 0 && request.Handle != 0:
			reply.Status = service.namespace.SetMetadataAt(owner, request.Handle, request.Path, change, request.Rights&vfs.NoFollow != 0)
		case len(request.Path) != 0 && service.onImage(request.Path):
			// The archive keeps no times or attributes to change; this is
			// the refusal a write open gets, which reads as read-only.
			reply.Status = vfs.StatusPermissionDenied
		case len(request.Path) == 0 && request.Handle != 0:
			reply.Status = service.namespace.SetMetadataOpen(owner, request.Handle, change)
		default:
			reply.Status = service.namespace.SetMetadata(owner, request.Path, change)
		}
	case vfs.OperationSync:
		// The handle must be one of the owner's open files; a path must be
		// readable by the owner, which authorize checked.
		if len(request.Path) == 0 {
			reply.Status = service.namespace.SyncOpen(owner, request.Handle)
		} else {
			reply.Status = service.namespace.SyncPath(request.Path)
		}
	case vfs.OperationFilesystemInfo:
		info, mountID, status := service.namespace.FilesystemInfo(request.Path, request.MountID)
		reply.Status, reply.MountID, reply.Filesystem = status, mountID, info
		if status == vfs.StatusOK {
			reply.Name = info.Name()
		}
	case vfs.OperationReadMount:
		mount, cursor, status := service.namespace.ReadMount(int(request.Offset))
		reply.Status, reply.Cursor = status, uint32(cursor)
		if status == vfs.StatusOK {
			reply.MountID, reply.Filesystem = mount.ID, mount.Filesystem
			reply.Name = mount.Path[:mount.PathSize]
		}
	case vfs.OperationGetXattr, vfs.OperationListXattr, vfs.OperationSetXattr, vfs.OperationRemoveXattr:
		service.dispatchXattr(owner, request, data, &reply)
	default:
		reply.Status = vfs.StatusInvalidArgument
	}
	return reply
}

// dispatchXattr serves one extended attribute request. data is the attached
// value buffer whose capacity is request.Size; the namespace applies the
// namespace, scope and protection policy. Get and list report the full
// required length in reply.Size.
func (service *Service) dispatchXattr(owner vfs.Owner, request vfs.Request, data []byte, reply *vfs.Reply) {
	capacity := int(request.Size)
	if capacity < 0 || capacity > ramfs.MaxXattrValue {
		reply.Status = vfs.StatusInvalidArgument
		return
	}
	name := request.Target
	noFollow := request.Rights&vfs.NoFollow != 0
	switch request.Operation {
	case vfs.OperationGetXattr, vfs.OperationListXattr:
		if capacity != 0 && len(data) < capacity {
			reply.Status = vfs.StatusInvalidArgument
			return
		}
		var target []byte
		if capacity != 0 {
			target = data[:capacity]
		}
		var required int
		var status vfs.Status
		switch {
		case len(request.Path) == 0:
			if request.Handle == 0 {
				status = vfs.StatusInvalidArgument
			} else if request.Operation == vfs.OperationGetXattr {
				required, status = service.namespace.GetXattrOpen(owner, request.Handle, name, target)
			} else {
				required, status = service.namespace.ListXattrOpen(owner, request.Handle, target)
			}
		case request.Handle != 0:
			if request.Operation == vfs.OperationGetXattr {
				required, status = service.namespace.GetXattrAt(owner, request.Handle, request.Path, name, target, noFollow)
			} else {
				required, status = service.namespace.ListXattrAt(owner, request.Handle, request.Path, target, noFollow)
			}
		default:
			if request.Operation == vfs.OperationGetXattr {
				required, status = service.namespace.GetXattr(owner, request.Path, name, target)
			} else {
				required, status = service.namespace.ListXattr(owner, request.Path, target)
			}
		}
		reply.Status = status
		if status == vfs.StatusOK {
			if required < 0 || required > int(ramfs.MaxXattrValue) {
				reply.Status = vfs.StatusBackendError
				return
			}
			reply.Size = uint64(required)
		}
	case vfs.OperationSetXattr:
		if capacity != 0 && len(data) < capacity {
			reply.Status = vfs.StatusInvalidArgument
			return
		}
		value := data[:capacity]
		switch {
		case len(request.Path) == 0:
			if request.Handle == 0 {
				reply.Status = vfs.StatusInvalidArgument
			} else {
				reply.Status = service.namespace.SetXattrOpen(owner, request.Handle, name, value, request.XattrFlags)
			}
		case request.Handle != 0:
			reply.Status = service.namespace.SetXattrAt(owner, request.Handle, request.Path, name, value, request.XattrFlags, noFollow)
		default:
			reply.Status = service.namespace.SetXattr(owner, request.Path, name, value, request.XattrFlags)
		}
	case vfs.OperationRemoveXattr:
		if capacity != 0 {
			reply.Status = vfs.StatusInvalidArgument
			return
		}
		switch {
		case len(request.Path) == 0:
			if request.Handle == 0 {
				reply.Status = vfs.StatusInvalidArgument
			} else {
				reply.Status = service.namespace.RemoveXattrOpen(owner, request.Handle, name)
			}
		case request.Handle != 0:
			reply.Status = service.namespace.RemoveXattrAt(owner, request.Handle, request.Path, name, noFollow)
		default:
			reply.Status = service.namespace.RemoveXattr(owner, request.Path, name)
		}
	default:
		reply.Status = vfs.StatusInvalidArgument
	}
}

// tooLong reports whether a path is longer than PathMax or has a component
// longer than NameMax.
func tooLong(path []byte) bool {
	if len(path) > limits.PathMax {
		return true
	}
	start := 0
	for index := 0; index <= len(path); index++ {
		if index == len(path) || path[index] == '/' {
			if index-start > limits.NameMax {
				return true
			}
			start = index + 1
		}
	}
	return false
}

// expand replaces the paths of request with what they name once symbolic
// links are followed, before anything authorizes or performs the request
// (ADR 0223). An operation on a name itself leaves its last component alone:
// removing, renaming or reading a link acts on the link, and mkdir or
// symlink over a link finds the name taken. Create follows a last link, as
// Linux open(O_CREAT) does, so a dangling link makes its target, unless the
// request carries NoFollow: then the backend sees the name itself and a link
// that appeared there makes the create fail with StatusAlreadyExists. O_EXCL
// and O_NOFOLLOW send NoFollow on the create itself, since a stat before it
// cannot stop a link made in between. The target faces the caller's root and
// scopes like any other path. A symlink's Target is its content, not a path
// to resolve.
func (service *Service) expand(owner vfs.Owner, request *vfs.Request) vfs.Status {
	followPath, target := false, false
	switch request.Operation {
	case vfs.OperationOpen, vfs.OperationStat, vfs.OperationSetMetadata, vfs.OperationLink, vfs.OperationCreate,
		vfs.OperationGetXattr, vfs.OperationListXattr, vfs.OperationSetXattr, vfs.OperationRemoveXattr:
		followPath = request.Rights&vfs.NoFollow == 0
		if request.Operation == vfs.OperationOpen && request.OpenFlags&(vfs.OpenCreate|vfs.OpenExclusive) == vfs.OpenCreate|vfs.OpenExclusive {
			followPath = false
		}
		target = request.Operation == vfs.OperationLink
	case vfs.OperationReadDir, vfs.OperationReadDirBatch, vfs.OperationTruncate, vfs.OperationFilesystemInfo, vfs.OperationSync:
		followPath = true
	case vfs.OperationRename, vfs.OperationReplace:
		target = true
	case vfs.OperationMkdir, vfs.OperationUnlink, vfs.OperationReadLink, vfs.OperationSymlink:
	default:
		return vfs.StatusOK
	}
	if len(request.Path) != 0 {
		expanded, status := service.namespace.Expand(owner, request.Path, followPath)
		if status != vfs.StatusOK {
			return status
		}
		request.Path = service.expandedPath[:copy(service.expandedPath[:], expanded)]
	}
	if target && len(request.Target) != 0 {
		expanded, status := service.namespace.Expand(owner, request.Target, false)
		if status != vfs.StatusOK {
			return status
		}
		request.Target = service.expandedTarget[:copy(service.expandedTarget[:], expanded)]
	}
	return vfs.StatusOK
}

func (service *Service) authorize(owner vfs.Owner, request vfs.Request) vfs.Status {
	rights := vfs.Rights(0)
	moving := false
	switch request.Operation {
	case vfs.OperationOpen:
		rights = request.Rights &^ vfs.NoFollow
		return service.namespace.AuthorizePath(owner, request.Path, rights, false)
	case vfs.OperationReadDir, vfs.OperationStat, vfs.OperationSync:
		if len(request.Path) == 0 {
			return vfs.StatusOK
		}
		rights = vfs.Read
	case vfs.OperationMkdir:
		return service.namespace.AuthorizeDirectory(owner, request.Path, false)
	case vfs.OperationCreate, vfs.OperationTruncate:
		if request.Operation == vfs.OperationTruncate && len(request.Path) == 0 {
			return vfs.StatusOK
		}
		rights = vfs.Write
	case vfs.OperationSetMetadata:
		if _, valid := vfs.MetadataChangeOf(request); !valid {
			return vfs.StatusInvalidArgument
		}
		if len(request.Path) == 0 || request.Handle != 0 {
			return vfs.StatusOK
		}
		rights = vfs.Write
	case vfs.OperationGetXattr, vfs.OperationListXattr:
		if len(request.Path) == 0 {
			return vfs.StatusOK
		}
		if request.Handle != 0 {
			return vfs.StatusOK
		}
		rights = vfs.Read
	case vfs.OperationSetXattr, vfs.OperationRemoveXattr:
		if len(request.Path) == 0 {
			return vfs.StatusOK
		}
		if request.Handle != 0 {
			return vfs.StatusOK
		}
		rights = vfs.Write
	case vfs.OperationUnlink, vfs.OperationRename, vfs.OperationReplace:
		rights, moving = vfs.Write, true
	case vfs.OperationReadLink:
		rights = vfs.Read
	case vfs.OperationSymlink:
		rights = vfs.Write
	case vfs.OperationLink:
		// The new name reaches the same object, so making it takes the
		// right to change that object as well as the directory it goes in.
		if status := service.namespace.AuthorizePath(owner, request.Path, vfs.Write, false); status != vfs.StatusOK {
			return status
		}
		return service.namespace.AuthorizePath(owner, request.Target, vfs.Write, false)
	case vfs.OperationFilesystemInfo, vfs.OperationReadMount:
		if service.namespace.Rooted(owner) {
			return vfs.StatusPermissionDenied
		}
		return vfs.StatusOK
	default:
		return vfs.StatusOK
	}
	if status := service.namespace.AuthorizePath(owner, request.Path, rights, moving); status != vfs.StatusOK {
		return status
	}
	if request.Operation == vfs.OperationRename || request.Operation == vfs.OperationReplace {
		stat, status := service.namespace.Stat(request.Path)
		if status != vfs.StatusOK {
			return status
		}
		if stat.Kind == ramfs.KindDirectory {
			return service.namespace.AuthorizeDirectory(owner, request.Target, true)
		}
		return service.namespace.AuthorizePath(owner, request.Target, vfs.Write, true)
	}
	return vfs.StatusOK
}
