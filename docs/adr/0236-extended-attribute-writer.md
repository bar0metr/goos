# ADR 0236: Extended attribute writer

## Status

Accepted for M7.

## Context

ext4 stores extended attributes in the inode body and in an external block
whose header carries a reference count, a block count, hashes and a
checksum. Linux shares one external block between inodes with identical
attribute sets. GoOS could read both layouts and release an attribute
block when it removed an inode, but it had no write path, no xattr operations
in the filesystem protocols and no Linux xattr syscalls. M7 adds bounded
get, list, set and remove through native tooling and the Linux path,
no-follow and descriptor families. Attribute names and values stay
descriptive metadata and never grant authority.

## Decision

### One normalized planner

`userspace/ext4/xattr.go` and `xattrw.go` expose `XattrIndex`, `XattrName`,
`ParseXattrName`, `XattrFlags` (`XattrCreate`, `XattrReplace`),
`XattrList`, `XattrGet`, `XattrSet` and `XattrRemove`, and add `KindNoAttr`.
The old `Xattrs` reader keeps its behavior for existing callers.

One decoder reads the inode body at `128 + ExtraIsize` and the external
block. It validates magic, `h_blocks == 1`, `h_refcount >= 1`, the metadata
checksum, terminators, entry and value bounds, padding, overlaps,
duplicates across both stores, name lengths, NUL bytes and the 256-entry
limit. External entries must be in strict canonical order; body entries
need no order. For entries without an inode value, a body hash must be zero,
while an external hash must be zero only when the computed hash is zero, or
match the unsigned or legacy signed-char hash. `ea_inode` entries skip hash
comparison. A zero header `h_hash` is valid; a nonzero one must equal the
block hash over the stored entry hashes. Both Linux 6.12 and e2fsprogs 1.47.2
accept unaligned non-empty value offsets, so the decoder checks bounds but
does not reject them; the writer still repacks values aligned. Empty suffixes
are valid only for the POSIX ACL and rich ACL indexes. Entries with an
unknown valid index survive every rewrite; `ea_inode` entries fail closed
for value reads and every mutation. `dropXattrBlock` applies the same body
and external validation before it releases or decrements a block. `KindNoAttr`
distinguishes a missing name; `ea_inode` remains read-only.

The planner applies existence and flag rules like Linux: an existing name
with `XattrCreate` returns `KindExists`; a missing name with `XattrReplace`
returns `KindNoAttr`; both flags together follow the same existence order;
unknown bits return `KindInvalid`. An identical value set returns success
without changing ctime or the pending transaction. An empty value is a
stored entry with length zero.

Entries keep the Linux block order: index, suffix length, suffix bytes.
The planner uses an exact bounded suffix-bitset DP over the inode body
budget: each entry costs 16 bytes plus its suffix rounded to four, each
value costs its length rounded to four, and the terminator costs four. It
chooses the largest reachable body cost that leaves the remaining entries
fitting one external block of `blockSize - 36` usable bytes, preferring
earlier canonical entries on equal costs. The DP stores at most
`(n + 1) * ceil((U / 4 + 1) / 64)` words, with `n <= 512` and
`U <= 4096` bytes; it never uses exponential search. Value offsets count
from the inode attribute area for the body and from the block start for the
external store. Every entry and header hash uses the Linux algorithm; the
block checksum uses the existing `xattrBlockChecksum`. The inode checksum is
resealed by the existing inode writer. There are no hard-coded 4096-byte
layouts: the planner reads `blockSize`, inode size and extra inode size.
Writable mounts remain 4 KiB only; 1 and 2 KiB volumes stay read-only.

### Shared blocks and transactions

The operation runs as one owner-serialized `FS.mutate` step and reserves at
most four credits. The worst case is shared-block copy-on-write: bitmap and
descriptor blocks, a staged new block and a staged old block. Planning
failures and allocator `ENOSPC` abort the transaction layer before any
home block changes; a previously pending batch stays intact. The inode's
ctime, `FileACL`, `Blocks512` and dirty flag change only after staging
succeeds.

Block lifetime:

- A body-only change leaves the external block and its reference count
  alone.
- An external change on an exclusive block (`h_refcount == 1`) stages the
  block, rewrites its entries and values, and reseals hashes and checksum.
- An external change on a shared block (`h_refcount > 1`) allocates a new
  block with reference count one and points the inode at it. The old block
  changes only its reference count and checksum; its entries and values
  stay byte-identical for the peers that still reference it.
- When the last external entry leaves, an exclusive block is freed through
  the transaction's free path, which revokes a reused block until commit;
  a shared block only decrements its reference count.
- A reference count of zero in an on-disk block header is corruption;
  `dropXattrBlock` no longer frees it.

### Namespace policy and authority

`user.*` follows ordinary scoped read and write access: read scope for
get and list, write scope for set and remove. On a symbolic link or special
inode, `user.*` reads as missing, is omitted from listing, and mutation is
denied, matching Linux.

The `trusted.`, `security.`, `system.`, POSIX ACL and rich ACL namespaces
are privileged. They require a separate `vfs.Authority.XattrAdmin` bit in
addition to ordinary scope. Without it, listing hides those entries and
direct get, set and remove return `StatusPermissionDenied`, which Linux maps
to `EPERM` for every UID. A process UID of zero, ownership, mode bits, group
membership, ACLs and other attributes never grant this bit. ACL values
round-trip as opaque bytes without enforcement or inheritance. Unknown valid
namespaces stay on disk across every rewrite, are hidden from listing and
are not addressable by name. Protected paths and executable-pinned inodes
reject mutation after scope checks. A backend without xattr support answers
`StatusUnsupported`. An ext4 volume without the `ext_attr` feature returns
missing or empty reads and refuses mutation; GoOS never enables that feature
bit implicitly.

PID 1 installs `XattrAdmin` only through the trusted `GVFSCTL1` version 15
`AddSession` control request. `commands.GrantXattrAdmin` is the next grant bit
after `MetadataAdmin`; the command index format is 14. Local launched commands
may request it, and account shells, remote descendants, nested programs and
SFTP workers never receive it because it is excluded from
`RemoteGrantAllowlist`. The native `xattr` command requests VFS and
xattr-admin rights for `get`, `list`, `set` and `remove`, with `-h` for
no-follow, `-c` and `-r` for create and replace, and `-e` for hex output.

### Protocols

`GFSPRT01` version 17 appends get, list, set and remove operations. The
request carries the full xattr name (up to 255 bytes, no NUL), the value
length or buffer capacity (up to 65536 bytes), flags in the reserved request
byte and the value through the existing page-cache slot transfer. Replies
report the required total length even when the caller buffer is short; no
bytes are copied then. The base `Volume` interface is unchanged, so FAT32,
RAMFS and other services answer unsupported through the optional
`xattrVolume` interface. All four operations remain owner-serialized in the
ext4 service and never enter the M3 read-only admission set.

`GVF1` version 20 appends the same four operations. The request carries the
name, capacity or value length, flags in a reserved header byte, and the
existing path/handle/no-follow forms. Values up to 64 KiB travel in a
second attached memory object flagged as xattr data, after the optional path
object; the kernel client, VFS service and native utility open, validate,
bound and close both attachments on every success and error path. Previous
protocol versions and nonzero reserved bytes fail decoding. `ramfs.Status`
appends `StatusNoAttr`; VFS, ext4vol, remote backends and Linux errno
mapping carry it end to end.

### Linux ABI

x86-64 syscalls 188 through 199 are routed through the VFS with the same
path, no-follow and live descriptor rules as metadata: `f*` calls use the
live open file, directory descriptors resolve relative names against the
live directory, and a rename or replacement cannot redirect a held
descriptor. The Linux handler validates names, flags, lengths and user
pointers before any side effect and copies values through the bounded
16-page I/O buffer. Value lengths above 65536 return `E2BIG`. Missing
names return `ENODATA`, create conflicts `EEXIST`, short buffers `ERANGE`
with no partial write, `EFAULT` for bad pointers, `EOPNOTSUPP` for an
unsupported backend or prefix, `ENOSPC` for storage exhaustion, `EROFS` for
read-only or protected user mutations and `EPERM` for missing authority.
Privileged namespaces without `XattrAdmin` return `EPERM` for get, set and
remove and are hidden from list; this is stricter than Linux's
namespace-specific `ENODATA` or `EOPNOTSUPP` replies and follows the
documented authority policy instead of Linux DAC. SFTP extended attributes
remain explicitly unsupported.

### Fixtures and verification

`xattr-mixed` is built by pinned e2fsprogs 1.47.2 with inline and external
attributes, an empty value, binary and 600-byte values, trusted, security,
system and POSIX ACL entries, a directory attribute and an unknown valid
index. `xattr-shared` is written by a real Linux 6.12.115-0-virt guest
(Alpine 3.22.8 pinned kernel, modloop and BusyBox under QEMU TCG): two inodes
carry identical large `user.*` attributes and share one external block with
`h_refcount == 2`. The checker verifies both images independently with
pinned `debugfs` and `e2fsck -fn`, raw block headers and exact values before
any GoOS mutation. The xattr VM gate runs native commands and the Linux
`abi-probe xattr` workload on real ext4 partitions, checks shared
copy-on-write, peer preservation, reference decrement and final free, and
inspects the extracted images with the pinned checker.
`TestXattrCrashCuts` cuts recovery at every durable event class of an
xattr-only workload in sync-each and batched modes and checks allowed
states, `verifyVolume` and repeated recovery.
`make test-ext4-xattr-mutations` exports five clean mutated images and eleven
deterministic crash cuts and checks them with pinned `e2fsck` and `debugfs`,
GoOS recovered images and repeated replay. `make test-ext4-xattr-roundtrip`
runs GoOS, a real Linux 6.12 guest and GoOS again on the mixed and shared
partitions, with pinned `e2fsck -fn` and `debugfs` at each clean handoff.
ADR 0236's VM, mutation and roundtrip gates all pass on final candidate
`5fc4211c`; `docs/development/ext4-validation.md` lists the runs and the
transfer analysis for gates that predate the final xattr-only review fixes.

## Consequences

GoOS writes inode-body and external ext4 attributes, preserves unknown and
privileged entries, and copies shared blocks instead of editing them in
place. Linux and native callers use one VFS policy and one transactional
ext4 planner. `ea_inode` writes, ACL enforcement and inheritance, SFTP
attribute operations, POSIX DAC and writable 1/2 KiB profiles remain out of
scope. Attribute writes add a small number of staged metadata blocks per
operation; no read-path parallelism is introduced. Privileged namespace
access intentionally diverges from Linux errno behavior for callers without
the trusted xattr-admin right.
