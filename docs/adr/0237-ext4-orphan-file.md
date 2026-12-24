# ADR 0237: ext4 orphan_file

## Status

Accepted for M8a.

## Context

Modern `mke2fs` builds ext4 with `orphan_file`. Linux stores inodes whose
cleanup spans transactions in a regular file named by
`s_orphan_file_inum`, then falls back to the classic `s_last_orphan` and
`i_dtime` chain when that file is full. `orphan_file` marks the layout;
`orphan_present` reports that the file may hold work to clean up.

GoOS mounted `orphan_file` volumes read-only and rejected `orphan_present`.
It could leave an open, unlinked file or a partial truncate only on the
classic chain. A writable mount that opens such a volume must preserve
inode lifetime, transaction atomicity and the single JBD2 owner while it
maintains the reference layout.

## Decision

### On-disk validation

`userspace/ext4/orphanfile.go` decodes the orphan file when `orphan_file` is
set. The superblock inode number must name an allocated regular inode with
one link and no unsupported layout. Its size must be a positive multiple of
the block size. The file holds at most 512 blocks; a larger file is corrupt
for this profile because the engine never grows or shrinks it.

Every logical block must map to a distinct allocated physical block inside
the volume. The decoder rejects holes, unwritten extents and duplicate
physical blocks. Each 4 KiB block carries `(4096 - 8) / 4 = 1022`
little-endian inode slots and an 8-byte tail: magic `0x0b10ca04` at
`blockSize - 8`, checksum at `blockSize - 4`.

The checksum uses the orphan inode's checksum seed, then the physical block
number as LE64, then the slot bytes. That matches Linux v6.12 and e2fsprogs
1.47.2. A volume with `metadata_csum` verifies and maintains the checksum.
Without `metadata_csum` a read-only mount checks the magic and skips the
checksum; writable mounts still require `metadata_csum` through the existing
feature negotiation.

A writable mount validates every nonzero slot before any cleanup write. An
entry must name an allocated in-range dynamic inode, appear once in the
orphan file and not also on the classic chain. A linked non-regular inode is
corrupt. A linked regular inode must be mutable and recovers by trimming to
its current size; an unlinked inode must be releasable and recovers by
freeing. Linux stores only inode numbers, so a stale entry that now names a
reused linked regular inode is indistinguishable from an interrupted
truncate; it follows the Linux trim rule. Code comments record that limit.
GoOS treats an entry naming the orphan file inode itself as corrupt, whether
the entry comes from an orphan-file slot or the classic chain. Linux
`ext4_orphan_get` calls `ext4_iget` without `EXT4_IGET_SPECIAL`, so
`__ext4_iget` rejects the orphan-file inode as illegal; e2fsck tolerates a
linked regular self-reference and normalizes it. Here the orphan file inode
is cleanup metadata, so accepting it as a target would let recovery mutate
the orphan file or its own slot. Validation rejects the self-reference before
any cleanup transaction, aligned with Linux and stricter than e2fsck.

### Feature and recovery state

`orphan_file` belongs to the writable profile. `orphan_present` is mount
state, like `needs_recovery`: `Negotiate` strips it before matching feature
rows when `orphan_file` is set, and rejects it without `orphan_file`. The
feature matrix row stays read-only to describe its own permission, while the
negotiation exception is explicit.

A read-only mount accepts a clean volume with a valid, empty orphan file. It
refuses pending recovery, `orphan_present`, an unclean superblock, a non-empty
log, a classic head or a non-empty orphan file with `KindNeedsRecovery` and
does not write the device. A writable mount replays the journal, reloads the
volume, validates both orphan structures and only then runs `markMounted`.
That mount transaction sets `needs_recovery`, clears the valid state bit and
sets `orphan_present`. Clean unmount removes pins, releases unlinked pins,
syncs, reclaims the log and clears `orphan_present` only after both structures
are empty. `orphan_file` itself is never cleared or promoted.

### Recording, credits and recovery

When the file has space, recording an inode writes its number into the
lowest free linear slot. Remove clears that slot. Both update the staged
metadata block and its tail checksum. The file entries never change `i_dtime`
and never change `s_last_orphan`. A full orphan file records the inode at
the head of the classic chain as Linux does; I/O, checksum and credit errors
fail closed instead of falling back.

The mutation path reserves one extra metadata block credit before an inode
loses its last link or changes its size downward. That covers the orphan
file block while `reserve` may commit older layers. Final release and the
last step of a linked truncate keep the same credit. `txn` and `pending`
carry slot edits over the committed cache; an aborted operation drops its
edits, a fold moves them to the pending batch and only a successful JBD2
commit publishes them to the in-memory table. Removing an entry commits in
the same transaction as the final inode free or truncate completion. A crash
before that commit leaves the entry and the work intact for the next mount.

Recovery finishes the classic chain head first, then scans orphan file slots
in increasing linear order. Each inode completes in its own transaction
sequence. Removing an entry updates the effective table, so interrupted or
repeated recovery resumes at the remaining entries. Classic behavior and
order remain unchanged on volumes without `orphan_file`.

### Ownership and bounds

The orphan file layout, slot table and staged edits belong to the existing
mutation owner and its transaction layers. Pins, unlinks, truncates, commit
and recovery stay owner-serialized under the M3 read barrier. Read workers
never stage orphan blocks, checksum them or change slot state.

The file is limited to 512 blocks, 523,264 slots and about 2 MiB of slot
state per mounted volume. Mount validation, slot search and cleanup are
bounded by that count and by `maxOrphanWalk` on the classic list. The engine
never allocates from an on-disk count beyond these limits.

### Interfaces

No wire protocol, syscall table, command or authority changes. Existing
unlink, truncate, open-handle and recovery paths use the new store; callers
still see the same VFS and Linux behavior.

## Fixtures and verification

`tools/ext4fixture/make-orphan-fixtures.sh` builds four pinned fixtures with
e2fsprogs 1.47.2 and Linux 6.12.115-0-virt: clean and dirty `orphan_file`
volumes, a classic dirty control and a one-block orphan file for the
1022-slot exhaustion case. Provenance and hashes live beside the images.
`check-orphan-fixture.sh` verifies them with pinned `e2fsck` and raw slot,
tail, checksum and recovery checks.

Host tests cover negotiation, refusal without writes, pin and open-unlinked
lifetime, multi-transaction truncate recovery, exhaustion and classic
fallback, slot reuse, malformed inode/mapping/tail/checksum/references,
deterministic power cuts and repeated replay. The mutation gate exports
GoOS clean and crash images, including a deterministic commit-fence cut in
the middle of a multi-transaction linked truncate, for independent e2fsck
checks. The VM and
round-trip gates exercise real partitions with debugfs, e2fsck and Linux.
Observed results belong in `docs/development/ext4-validation.md`.

## Consequences

Volumes built by recent `mke2fs` with `orphan_file` can mount read-write
without first removing the feature. GoOS maintains the file and falls back to
the classic chain when it fills. It refuses corrupt or oversized orphan files
instead of guessing. `uninit_bg`, `sparse_super2`, `large_dir`, MMP and other
features remain outside this decision, and the on-disk format retains its
stale inode-number limitation.
