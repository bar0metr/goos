# ADR 0235: Full Unix metadata mutation

## Status

Accepted for M6.

## Context

ext4 stores mode, ownership, and nanosecond access and modification times, but
GoOS exposed only a native read-only bit and one modification time. Linux
metadata calls pretended to work on filesystems that kept no such fields, and
SFTP discarded ownership, permissions, and access time. The M6 contract makes
those operations explicit, authorized through one VFS path, and transactional
on ext4. A numeric UID, GID, or mode bit remains descriptive metadata and never
grants authority.

## Decision

### One metadata model

`ramfs.MetadataChange` has a field mask and typed values:

| Mask bit | Value |
| --- | --- |
| `MetadataMode` | low 12 permission and special bits |
| `MetadataUID`, `MetadataGID` | uint32 ownership |
| `MetadataAccessed`, `MetadataModified` | available timestamp with nanoseconds |
| `MetadataReadOnly` | retained native read-only attribute |

A zero mask is an explicit no-op. Selected zero values (mode 0000, UID or GID
zero, epoch zero) differ from omitted fields. `Valid` rejects unknown mask
bits, mode outside 007777, unavailable or out-of-range timestamps, nonzero
unselected fields, and the contradictory mode plus native read-only
combination. Callers validate the whole request before any mutation.

The client `GVF1` version 19 carries a fixed 40-byte metadata record in the
request data area. The backend `GFSPRT01` version 16 carries a fixed metadata
record in its header. Both codecs validate flags, reserved bytes, timestamp
availability, and canonical values; previous protocol versions fail decoding.
The metadata record no longer overloads offset, size, or rights.

### Authority

`kernel/vfs.Authority` has a separate `MetadataAdmin` boolean. PID 1 installs
it only through the trusted `GVFSCTL1` version 14 `AddSession` control
request. Ordinary requests, the Unix identity table, a UID or GID value,
root ownership, and an open write handle cannot set it.

VFS still requires the existing scoped write policy for mode, timestamps, and
the native read-only bit. A change that selects UID or GID additionally
requires `MetadataAdmin`, for both path and open-handle requests, and never
escapes the session root, scopes, protected system directory, or executable
pinning. A mixed request failing either check changes no field.

Local indexed commands can declare `commands.GrantMetadataAdmin`; PID 1 opens
their VFS session with the trusted right. The command index format is 13. The
grant is excluded from `RemoteGrantAllowlist`, so account shells, remote
descendants, and SFTP workers never receive it, including after restart.
`GrantIdentityAdmin` and `GrantMetadataAdmin` are independent. Numeric ownership
works without the identity database; name resolution occurs only in the
user-facing commands. `GIDNTY1` version 4 adds `LookupGetGroup` to the
read-only lookup endpoint.

The local `chmod`, `chown`, and `chgrp` commands use strict numeric or name
arguments. `chmod` needs only the ordinary VFS write scope. `chown` and `chgrp`
request both identity lookup and metadata-admin; numeric IDs bypass lookup.
No command grants recursive ownership changes or creates accounts.

### ext4 transaction

`ext4.AttributeChange` and `FS.SetAttributes` apply the whole change in one
owner-serialized transaction. Mode keeps the inode type. Ownership accepts
every uint32, including values absent from identityd and `0xffffffff`.
Changing ownership clears setuid and setgid, as content writes and truncation
already do. ctime is generated for a real change; birth time stays immutable.

An inode without extra timestamp space stores whole seconds in the signed
32-bit field. An inode with extra space stores the signed seconds, two epoch
bits, and nanoseconds. Validation uses the inode's actual extra size: a
nanosecond timestamp or extended second outside that representation fails
with invalid argument. A selected value equal to the stored value ends the
operation without a staged block, new ctime, or pending transaction.

`ext4vol.Volume.SetMetadata` maps the shared change to one ext4 transaction.
The existing owner barrier and transaction/checksum/cache invalidation remain
the only mutation path. FAT32 and RAMFS keep native modification time and
read-only behavior and return `StatusUnsupported` for mode, ownership, or
access time instead of claiming storage. A zero mask resolves the object and
passes authorization, then returns success without dirtying the backend.

### Linux ABI

x86-64 `chmod`, `fchmod`, and `fchmodat` send the low 12 mode bits.
`chown`, `fchown`, `lchown`, and `fchownat` are routed to the same metadata
operation. Only the syscall boundary interprets `UINT32_MAX` as an omitted
owner or group; stored values retain the full uint32 range. `lchown` and
`fchownat` with `AT_SYMLINK_NOFOLLOW` act on a link; trailing slash demands a
directory before mutation. `fchownat` and `utimensat` accept
`AT_SYMLINK_NOFOLLOW` and `AT_EMPTY_PATH`; an empty pathname with
`AT_EMPTY_PATH` or a null utimensat path acts on the descriptor.

`utimensat` decodes access and modification times independently, including
explicit epoch zero, `UTIME_NOW`, and `UTIME_OMIT`. One trusted realtime sample
serves both `NOW` fields; an unavailable clock fails with EIO. Both omitted is
an authorized no-op that does not change ctime. Invalid nanoseconds, bad user
pointers, unknown flags, and unrepresentable stored timestamps fail before
mutation.

A regular file or directory descriptor addresses the live VFS handle across
rename and replacement. Linux open requests `vfs.OpenDirectoryHandle`; VFS
returns a handle for an existing directory, retained by the bounded
32-record directory-description table. `fchmod`, `fchown`, descriptor
`utimensat`, and `fstat` use that handle. Relative `fchmodat`, `fchownat`,
and `utimensat` calls send the relative name with that live directory handle
on `OperationSetMetadata`. The VFS walks names from the directory node, not
from the path recorded at open, so a rename by another process family or a
native `mv` cannot redirect the call to a replacement at the original path.
GVF1 version 19 defines this path-plus-handle form. The VFS checks write scope
on the reached child and protection inherited from the opened directory;
ownership still requires `MetadataAdmin`. The relative marker in a pending
call is interpreted only when a nonempty relative path was stored, so an
ordinary handle-only request remains handle-only even when its VFS handle
index contains bit 4. Linux refuses parent components and trailing slashes
for a live directory descriptor with `EOPNOTSUPP`; they never fall back to
the recorded pathname, which may now name a replacement. Live traversal
refuses a followed symbolic link with `StatusLoop`. Normal close, `dup2`,
and close-on-exec release the VFS directory handle.

Directory installation can fail after VFS has already returned a live
handle, when the bounded directory table or descriptor table is full. The
open handler then advances the existing continuation to `OpenStageCleanup`
and sends `OperationClose` for that handle before reporting the errno. A
failed open retains no VFS handle, so later opens and unmounts proceed.

Two behavioral regressions exercise these paths on a real ext4 volume. The
`dirfd-rename` probe holds a directory descriptor while a separate native
`mv` moves the directory and creates a replacement with a same-named child;
descriptor-relative mode and nanosecond time mutations change only the
original child. The `dir-cleanup` probe repeats exhausted directory opens,
reopens the directory and file, and leaves the volume cleanly unmountable.
The metadata VM gate also checks the extracted volume with independent
`debugfs` and `e2fsck -fn`.

Linux maps a missing metadata-admin right on an ownership request to EPERM.
Mode and timestamp refusals retain mutation errno mapping: a read-only or
protected target is EROFS, an unsupported backend field is EOPNOTSUPP, and a
broken object or invalid value maps to its specific errno. Linux UID zero has
no exemption. Unix permission bits never enforce DAC or execute set-id bits.

### SFTP v3

SFTP reports real ext4 mode, uint32 UID and GID (including high values), and
the modification time when the backend provides Unix metadata. SFTP v3 has no
separate modification-time attribute: access and modification times travel as
a pair of unsigned 32-bit seconds. The server reports the pair only when both
stored times exist and fall in 1970-01-01 through 2106-02-07 06:28:15 UTC;
nanoseconds are truncated by the protocol. A backend without Unix metadata
keeps synthetic type and permission presentation and does not fabricate an
access time.

SETSTAT uses the path. FSETSTAT metadata uses the live file or directory
handle. Both
retain UID, GID, permissions, and access/modification seconds, validate all
attributes before mutation, and call the common VFS metadata path. Ownership
therefore fails closed without metadata-admin. Unknown attribute bits are a
bad message; EXTENDED attributes are explicitly unsupported. A combined SIZE
plus metadata or other attribute request is rejected as unsupported before
either truncate or metadata applies. Size-only FSETSTAT requires a writable
file handle and sends `OperationTruncate` with that handle. VFS
`Namespace.TruncateOpen` checks the live handle's write right, scope,
protection and executable pin, then truncates its inode; the result follows a
rename instead of resolving an old name. SFTP directory handles carry the
live VFS handle too, so metadata FSETSTAT after directory rename or
replacement changes the original directory. Size FSETSTAT on a directory is
refused as it is not a regular file.

## Consequences

ext4 stores full mode, high uint32 ownership, nanosecond times, and generated
ctime in one journaled mutation; FAT32 and RAMFS report unsupported fields.
Linux metadata calls address ext4 through VFS authority; a local Linux process
without metadata-admin fails chown/chgrp with EPERM, while native local
commands declared in the trusted index succeed. SFTP round-trips actual
supported metadata and refuses operations its authority or wire format cannot
honor. DAC enforcement, ACL evaluation, xattr writing, set-id execution, and
clock redesign remain out of scope.
