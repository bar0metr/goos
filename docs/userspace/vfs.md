# Userspace VFS

Each VFS namespace owns a bounded mount table, resolver cache, and open-file
table. Mount selection uses the longest complete-component prefix. `/dev` can
therefore override a subtree without capturing `/devx`, and separate namespaces
can expose different mounts over the same underlying filesystem.

A directory listing runs in two phases. Cursors below `1 << 30` belong to the
backend that owns the directory; once it is exhausted the scan continues through
the mount table and reports the mounts whose path names a direct child of that
directory. A mount therefore appears as a directory in its parent's listing
without any placeholder existing in the parent filesystem, and a name the
backend already listed is not reported twice. Removing a path that a mount sits
at or below is refused, and so is removing a node some mount uses as its root,
which is what protects a mount reachable under a second name (ADR 0069).

Paths are absolute and bounded to 4096 bytes, components to 255 (ADR 0110).
Resolution collapses repeated slashes and `.`, applies `..` without escaping
the namespace root, and rejects NUL; a path or component over the limits is
answered with `StatusNameTooLong`. VFS translates the remaining components into
opaque backend node operations. Kernel APIs and RAMFS never parse POSIX paths.

Open-file handles carry generations, backend/mount identity, independent
offsets, and explicit read/write rights. Closing a handle increments its
generation. Reads and writes advance only that open object's offset. A backend
that provides stable open objects replaces the pathname lookup node with an
opaque live-object cookie for the handle lifetime (ADR 0119). FAT32 moves that
object with its directory entry, so an open handle survives rename across
directories. Unlink of an open FAT32 file is refused until its last handle is
closed; delete-while-open is not part of the native 0.1.4 contract.

Every open file belongs to the session that opened it. A handle is valid only
on that session: another session's handle is answered as not found, so one
client can neither use nor probe the files another holds. A session holds at
most 64 of the 256 open files (ADR 0111), and when its channel closes, because the client
exited or crashed, every file it left open is closed with it before its slot
is reused. Until 0.1.2 the table was shared by all sessions and a file left
open by a dead process stayed open for the rest of the boot.

The resolver cache stores resolved components, keyed by the filesystem
backend, the parent node identity and the component bytes, mapping them to the
child node identity (ADR 0230). It is a fixed 64-set × 8-way set-associative
table of 512 entries; a lookup hashes the parent node and component bytes to
one set and probes at most eight ways. Names longer than 64 bytes are not
cached and are resolved each time. On RAMFS and ext4 a namespace mutation drops
only the touched component and the scope decisions it invalidates; FAT32 and
unknown filesystems, whose names are case-insensitive or whose node identities
are location-based, flush the whole cache on a mutation. A mount, unmount,
protection, scope, filesystem-service replacement or restart steps a cache
generation that forgets every entry, so a rename, unlink or service change can
never leave a stale name or a stale link target. Cached and uncached
resolution have separate benchmarks. Path components cross the backend
interface as fixed-size values, so canonicalization remains on the caller
stack and both resolver paths allocate zero bytes per request.

Protocol `GVF1` version 5 carries path, rename target, handle, offset, size,
rights, and inline data fields in typed IPC requests. Replies carry typed
status, metadata, directory entries, open handles, cursors, and at most 224
inline data bytes. Version 2 keeps why a path was refused — not a directory,
is a directory, not empty, or a mount depends on it — instead of folding those
into an invalid argument (ADR 0079). Version 4 moves bulk file data through
an attached memory object (ADR 0107). Version 5 lets paths too long for a
message travel in an attached object the client owns, and returns a listed
name longer than 224 bytes in one when the client attaches it (ADR 0110).
Versions 9 and 10 add file metadata, filesystem capacity and mount enumeration
(ADR 0126, 0127).

Version 11 adds `Replace`, which moves a regular file onto an existing one of
the same filesystem and removes the old one (ADR 0129). Rename still refuses an
existing target. The VFS refuses to replace a file any session holds open, a
directory or a mount root; a missing target makes `Replace` a rename. Editors
save through it: they write the new contents to `.<name>.~save` beside the file
and replace only when that file is complete, so a failed save leaves the
original as it was. On FAT32 the replacement ends in a device flush and never
leaves the target holding part of either version.

Version 12 lets a `Stat` with a handle and no path describe that open file
(ADR 0141). The answer follows the file through a rename, and a client learns
the length of its open file without keeping the path. The Linux compatibility
layer uses it for `lseek` from the end and for appending writes.

Version 13 returns a node's identity with a `Stat` and with a directory entry,
in the reply field an `Open` uses for its handle (ADR 0142). Two answers about
one file of a mount carry the same value. An open file keeps the identity of
its path and takes the new one when it is renamed, so a stat by handle and a
stat by path agree on filesystems that name open files by a cookie.

Version 19 makes `SetMetadata` carry the mask-based Unix metadata record in
ADR 0235: mode, uint32 ownership, access and modification timestamps, and the
retained native read-only bit. The previous overloaded rights/offset/size
encoding is rejected. The VFS checks scoped write policy for ordinary fields
and the trusted `Authority.MetadataAdmin` right for ownership changes on both
path and handle requests. `GVFSCTL1` version 14 carries that right in
`AddSession`; `GFSPRT01` version 16 carries the matching backend record.
`OperationTruncate` with an empty path and a nonzero handle truncates that
open writable inode through `TruncateOpen`; its authority and protected/pinned
checks match the path form, and a rename does not redirect it.
When both `Path` and `Handle` are nonzero, `Path` is relative to that open
directory and the VFS resolves it from the directory node. This preserves the
original object's children across rename, replacement, or native moves by
other processes. Linux rejects parent components and trailing slashes with
`EOPNOTSUPP` rather than using a stale recorded pathname; a followed symbolic
link returns `StatusLoop`. Handle-only metadata stores no relative path, so
bits in a VFS handle index cannot select this form.
`OperationOpen` with `OpenDirectoryHandle` returns a live handle for an
existing directory in addition to the ordinary path-only directory open.
Metadata, stat, truncation, and close through that handle follow the inode,
not its original name. Linux uses it for directory descriptors; SFTP uses it
for directory FSETSTAT and FSTAT. If a directory descriptor cannot be
installed after `OperationOpen` returned a handle, Linux advances the open
continuation to cleanup and closes that handle before returning the errno.

Version 20 adds `GetXattr`, `ListXattr`, `SetXattr` and `RemoveXattr`
(ADR 0236). Each uses the same path, open-handle and relative-directory forms
as metadata, with `NoFollow` selecting the link itself. A value or name list
up to 64 KiB travels in a second attached memory object after the optional
path object; `Size` is the value length or buffer capacity, and the reply
reports the full required length without copying when the buffer is short.
The request validates the name, flags, reserved bytes, handle count and
rights. `Authority.XattrAdmin`, installed only through trusted `GVFSCTL1`
version 15, is required for `trusted.*`, `security.*`, `system.*` and ACL
names; without it listing hides those entries and direct calls return
`StatusPermissionDenied`, while `user.*` follows ordinary scope. Backends
implement the optional `XattrBackend` interface and report a missing name as
`StatusNoAttr`.

The validation build answers one name late: a request for
`/tmp/.validation-vfs-stall` gets its reply only when the same session sends
its next request. The boot test uses it to watch a client's deadline expire.
The normal build has no such name.

PID 1 supervises `/bootstrap/vfs` and starts the shell only after the service is
healthy. The service owns its RAMFS backend and namespace in its own address
space. Its initial namespace contains `/tmp` and `/run` in RAMFS, the
read-only boot archive at `/bootstrap`, and the persistent volume at
`/persist`, `/home` and `/state`; PID 1 later asks it to publish the installed
system at `/system` and `/apps` (ADR 0175). The
persistent volume is served by the FAT32 service, a separate process: VFS
reaches it through a remote backend over the `GFSPRT01` protocol, and mounts it
when PID 1 hands over the channel with the `SetFilesystem` control operation.
File data moves through the file cache the two map (ADR 0098): the VFS indexes
which slot holds which page and serves reads of cached pages itself.

The service restarts on failure, and exits rather than spinning when it cannot
go on (ADR 0099). PID 1 launches the new instance with a new control endpoint
and first session and hands the shell, config and log services new sessions
with a session notice over channels they already hold; the FAT32 service
restarts behind it and is mounted again. `/tmp` starts empty, and files open
in the old instance are gone.
A dead or stalled FAT32 service is an I/O error on those three mounts only; a
restarted one is attached under the same mounts. After an unanswered accepted
request, the VFS quarantines the cache and asks PID 1 to replace the service
over an independent recovery endpoint. PID 1 first uses that endpoint to retire
the old control channel at a drained barrier and install a fresh one; it does
not replay any control whose reply it abandoned. PID 1 kills that instance and waits for the kernel to report its exit before
sending a fenced attach (ADR 0204). In validation builds, the FAT32 service
stalls on a request for `.validation-fat32-stall`; the boot test uses that
name to check recovery. Stable FAT32 object cookies
belong to the service instance that issued them, so callers must reopen old
handles after a FAT32 service restart (ADR 0119). Kernel launch
grants explicitly identify the client or server side of a channel; neither
process infers endpoint identity from handle numbers or launch order.

When it mounts a volume the service looks up the volume's `system` directory
and asks the namespace to protect it (ADR 0175). The namespace records the
directory as a node of the backend, and every walk notes whether it passed
through that node, so the protection holds under every name that reaches it:
`/system`, `/persist/system`, case variants FAT32 resolves to the same entry,
and the mount of the directory itself. Create, writable open, truncate,
unlink, rename, and replace at or below it are refused with
`StatusPermissionDenied`, a rename or replace into or out of it too, and stat
reports its files read-only. The VFS keeps `/bootstrap`, `/system`, and
`/apps` reserved: nothing can be created at or below them, or moved there,
while nothing is mounted there.

Control protocol version 7 adds two PID 1-only operations. `Publish` mounts
the protected system directory at `/system` and the volume's `apps`
directory, made if missing, at `/apps`; both appear or neither does, and a
volume without a protected system directory is refused. `Withdraw` removes
both, and is busy while a file is open through either.

Clean unmount is a distinct PID 1-only control operation (ADR 0116). It flushes
the filesystem first, refuses while any open VFS handle refers to any alias of
the backend, then removes every mount of it, `/system` and `/apps` included, atomically and closes
the service channel. A dead filesystem service is not treated as a clean
unmount: its mounts remain and return peer errors so supervision can reattach a
replacement without invalidating namespace identity.
VFS uses the reclaiming native heap of ADR 0201. Request allocations are
ordinary collected objects; the service no longer rewinds a request arena.
The production VFS is built with the goroutine target of ADR 0204. Its ingress
owner is the only mutator of namespace, session, open-file and control state.
It admits at most eight requests to two read workers, with at most one admitted
request per session. The owner builds canonical read plans, workers execute
RAMFS or image reads without a process-wide VFS lock, and the owner commits
cursor state and retires the request after completion. Mutations, namespace
operations, session close and controls cross ordered barriers so they cannot
overtake an admitted read. `VFS_RUNTIME=serial` keeps the same ownership and
recovery rules while executing requests on one thread, and the full boot gate
runs against that fallback too.

VFS also owns a control endpoint. PID 1 creates a new channel pair for every
external process and moves the server endpoint to VFS in an attached IPC handle.
The client endpoint is consumed by the child's launch manifest. VFS maintains a
bounded table of active sessions. The ingress owner waits on the control route,
session readiness, persistent-backend state and worker-completion hints through
the native readiness mechanisms; completion hints bridge the goroutine workers
back into that owner loop. VFS closes a server endpoint on `PeerDied`, and the
kernel then releases the channel object. Replies therefore cannot be consumed
by another process sharing one queue.

## Rooted sessions

PID 1 can limit a session to a directory with `Authority.Root`, carried by VFS control
protocol version 10. Every path the session names must be that canonical path or lie
below it, and a rename, replacement or removal must lie strictly below it. The session
cannot use the mount table.

A root is path-based confinement. It does not fix a backend or mount, so a mount below
the root stays reachable unless another rule denies it. A subtree scope instead follows
node identity on one backend and walks a bounded number of nodes. Scopes apply inside a
root as usual. An open handle remains a capability to its object if another session
renames the object out of the root; the session cannot reach it by path again. See
[ADR 0209](../adr/0209-native-sftp-service.md).
