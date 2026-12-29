# ADR 0239: ext4 sparse_super2 writable profile

## Status

Accepted for M8c. Extends ADR 0220 (feature contract), ADR 0224
(mutation staging), ADR 0225 (JBD2 journal and recovery), ADR 0227
(ordered commit and reclaim), ADR 0236 (xattr writes), ADR 0237
(orphan_file) and ADR 0238 (uninit_bg CRC16 profile).

## Context

`sparse_super2` (COMPAT `0x0200`) replaces the classic sparse backup rule
with two explicit block-group slots, `s_backup_bgs[2]`. M8b already decoded
the slots and used them for read-only placement validation, but the feature
table kept the volume read-only and the writer did not validate the slots
themselves. A malformed slot could silently reserve nothing, a duplicate
nonzero slot relied on permissive membership tests, and the reserved span
was added without checked arithmetic.

M8c admits the feature for otherwise eligible 4 KiB volumes on both writable
checksum profiles: CRC32C (`metadata_csum`) and CRC16 (`uninit_bg` alone).
The card excludes MMP, large_dir, smaller blocks, resize, meta_bg, persistent
root storage and unrelated cleanups. Pinned references are Linux v6.12
`adc218676eef25575469234709c2d87185ca223a` and e2fsprogs v1.47.2
`c3cce4a07efefc62bc7fc57a678cb870af27d0f2`.

## Decision

### Placement precedence

One rule, `FS.groupHasSuper`, decides whether a block group carries a
superblock copy and descriptor table. Group 0 always carries the primary
superblock. When `sparse_super2` is set, only the groups named by the two
explicit slots carry a backup, and the classic `sparse_super` bit is
ignored. Without `sparse_super2`, classic sparse reserves groups 0, 1 and
powers of 3, 5 and 7; without either sparse feature every group carries a
copy. Both sparse bits set is valid: `sparse_super2` wins with no union and
no fallback.

This matches Linux v6.12 `fs/ext4/balloc.c:ext4_bg_has_super` and e2fsprogs
v1.47.2 `lib/ext2fs/closefs.c:ext2fs_bg_has_super`. Admission, group
validation, reserved-span arithmetic, lazy block-bitmap initialization,
protected-bit verification, allocation and free checks all call the same
placement decision. No second sparse-rule helper exists.

### On-disk slot values

`mke2fs 1.47.2` initializes the creation parameters to `{0,0}`,
`{1,0}` or `{1,~0}` for `num_backup_sb` 0, 1 and 2. `ext2fs_initialize`
clamps each nonnegative slot to `group_count-1`, collapses an equal pair by
clearing the second slot, and sorts the pair ascending. `~0` therefore
never survives to the written image.

| Groups | `num_backup_sb` | On-disk slots | Physical backup groups |
|---:|---:|---|---|
| 1 | 0, 1, 2 | `{0,0}` | none |
| 2 | 0 | `{0,0}` | none |
| 2 | 1, 2 | `{0,1}` | 1 |
| 3 | 0, 1, 2 | `{0,0}`, `{0,1}`, `{1,2}` | none, 1, 1 and 2 |
| 8 | 0, 1, 2 | `{0,0}`, `{0,1}`, `{1,7}` | none, 1, 1 and 7 |
| 11 | 2 | `{1,10}` | 1 and 10 (10 is outside classic sparse) |

A zero slot is an unused placeholder naming the primary group, not a second
primary and not a backup. Either or both slots may be zero; `{0,0}` is a
legal volume with no secondary backup and never falls back to classic
placement. A nonzero slot is an on-disk group index. Reversed pairs such as
`{7,1}` and `{1,0}` are accepted as the same unordered set because Linux
and e2fsck evaluate slot membership; GoOS does not rewrite them. A raw
`0xFFFFFFFF`, any nonzero value at or above the group count, and two equal
nonzero slots are corrupt. Duplicate nonzero rejection is intentionally
stricter than Linux's permissive membership test and matches the canonical
creation rule that never writes a duplicate pair. Slots are ignored when
`sparse_super2` is clear, so stale bytes there do not constrain admission.

### Reservation and span validation

For a group `g` with `start = s_first_data_block + g * s_blocks_per_group`
and `span = 1 + ceil(group_count * descriptor_size / block_size) +
s_reserved_gdt_blocks`, the reserved interval is `[start, start + span)`.
Group 0 reserves `[0, span)` at 4 KiB because its boot block precedes the
primary superblock at byte 1024; the same interval covers the primary
descriptor table and the `resize_inode` guard blocks. A backup reserves
its superblock at `start`, the descriptor table copy at `[start+1, ...)`,
and the guard blocks after it. Guard blocks remain reserved even though GoOS
never resizes the volume.

`baseMetaBounds` computes the end with checked addition. Any overflow, span
that exceeds its own group, including a final partial backup group, or
overlap with any group's block bitmap, inode bitmap or inode table is
corrupt. Flex metadata owned by another group is found by the existing
sorted range sweep; it may legally sit inside a backup group only when it
does not overlap the reserved interval. The initializer marks the complete
span before allocation, and the pre-mutation bitmap verifier requires every
span bit to be set. Allocation then starts at the first block after the
span. The allocator returns only clear bits outside the reserved span, and
the pre-mutation bitmap verifier rejects initialized bitmaps whose
protected metadata bits are clear. Positive-path tests free only blocks returned by the allocator. Before any
free run is staged, `freeBlocks` validates the whole `[start, end)` against
the same protected geometry: each target group's base span (superblock,
descriptor table and reserved GDT) according to `groupHasSuper`, and every
group's block bitmap, inode bitmap and inode table range. Without `flex_bg`
validation confines each group's metadata to that group, so only target
group descriptors are read; with `flex_bg` every descriptor is scanned,
regardless of uninitialized flags, because placement may be anywhere in the
volume. After the existing basic checks, any intersection returns `KindCorrupt`
with the reason "freeing protected metadata block" before any bitmap,
descriptor, counter, freed-run record or journal state is staged; a run
starting at or below `FirstDataBlock` keeps the earlier "freeing a
reserved block" refusal. The guard allocates no slice or other
state, reserves no credits, adds no lock and retains no index; its cost is
O(target groups), or O(groups) with `flex_bg`. This invariant covers the
static metadata set validated at mount; cross-inode data ownership remains
governed by mount checks, checksums and checkers.

### Primary and backup field maintenance

Ordinary GoOS writes maintain the primary superblock and the primary group
descriptor table only, matching Linux's normal mount path. Each journaled
transaction stages the primary descriptor changes, bitmap checksums where
the profile has them, and the primary superblock with free counts, orphan
head, mount state and the profile checksum. All of these changes travel
through the existing JBD2 ordered data, log body, flush, commit, flush, home
metadata and reclaim order.

Backup superblocks and backup descriptor tables remain byte-identical to the
image `mke2fs` wrote. They legitimately lag mutable free counters, group
flags, `itable_unused`, bitmap checksum fields, orphan head and mount state;
none of those fields is mirrored. A CRC32C backup superblock keeps its own
creation-time checksum and `s_block_group_nr`; a GDT_CSUM-only backup has no
superblock checksum. Backup descriptor copies keep their original CRC16 or
CRC32C checksum. GoOS does not read, reseal or rewrite backups during normal
writes, so M8c adds no backup-maintenance transaction, credit, buffer or
recovery boundary. The feature's identity fields (`s_backup_bgs`, feature
bits, geometry and UUID) stay unchanged on the primary; changing them is an
offline administration operation outside this card.

### Recovery and external repair

The writable bootstrap stays unchanged: it reads geometry leniently only to
find the journal, replays a committed log, then reloads the primary with its
checksum and runs `validateGroups`, including the new slot and span checks,
before enabling features or any ordinary mutation. A torn CRC32C primary
whose committed journal copy restores the superblock therefore recovers and
revalidates its slots. If the journal is missing, invalid or contains no
copy that repairs the primary, GoOS refuses the mount. On a GDT_CSUM-only
volume the primary has no checksum, so structural slot or span corruption
is detectable before writes, while a self-consistent altered primary,
bitmap or journal record may be undetectable; GoOS does not claim CRC32C
protection for that profile.

A clean image with invalid slots or a truncated span fails in
`validateGroups` before any device write. A dirty image may first replay
its committed log, which writes only replayed home blocks and the journal
retirement superblock, then fail reload validation without feature changes
or ordinary mutations; that bounded recovery write is recorded separately
in tests. Backups are not an automatic journal substitute. On a damaged
disposable copy, an operator may run pinned
`e2fsck -f -y -b <backup-block> -B 4096`, using the physical backup block
computed from the explicit slot and the actual geometry, then verify the
repaired copy with `e2fsck -fn` and `debugfs`. A volume with no backup has
no such recovery location; GoOS recovery from a torn primary uses the
journal, not a backup.

### Diagnostics and limits

Invalid indices report a specific corrupt reason: slot out of range
(including the raw sentinel), duplicate nonzero slot, or a backup/descriptor/
reserved-GDT span outside its physical group. Overlap with bitmap or inode
table ranges keeps the existing metadata overlap reason. Unsupported
features keep their existing rejection or read-only reasons; the both-bit
`metadata_csum` plus `uninit_bg` rule, journal checksum refusals, 4 KiB and
internal journal requirements are unchanged. No new persistent state,
table, allocation or concurrency path is introduced: the two decoded slots
already live in `Superblock`, and validation uses the existing transient
metadata range list. M3 read barriers and the single mutation owner are
untouched. No wire, syscall, command or authority interface changes.

## Fixtures and verification

The existing pinned `sparse-super2` (CRC32C, 64-byte descriptors) and
`sparse-super2-gdt` (GDT_CSUM, 32-byte descriptors) images at 30000 blocks
cover backup groups 1 and 7 and lazy `BLOCK_UNINIT` groups 3 to 6. The new
pinned corpus adds zero, one and two backup slots, one- and two-group
collapse cases, an explicit backup outside the classic sparse set with a
terminal partial backup group, both sparse bits with reserved-GDT guard
blocks, non-sparse controls, a small-block-group flex layout whose foreign
inode table sits inside backup group 1, and an orphan_file combination.
`tools/ext4fixture/make-sparse-super2-fixtures.sh` regenerates them with the
pinned Alpine e2fsprogs 1.47.2 image and records actual commands, versions,
flags, geometry, slots, physical backup blocks, spans and gzip hashes.
`check-sparse-super2-fixture.sh` reads raw bytes and verifies placement,
backup copies, profile checksums, lazy flags and the expected spans without
GoOS helpers.

Host tests in `userspace/ext4/qa_sparse_super2_*_test.go` derive layouts
from raw fields, cover both profiles, reversed and one-backup encodings,
rejections with zero writes, recovery-then-refusal separation, allocation
and free pressure in backup and non-backup groups, lazy first use, flex
metadata protection, primary/backup field policy, rollback and deterministic
crash cuts with interrupted replay. The mutations checker exports the fixed
inventory and verifies every clean and cut image with pinned e2fsck and
debugfs, preserves raw hashes, proves wrong-location and no-backup negative
controls, and demonstrates explicit backup recovery on a disposable copy.
VM gates boot both profiles for real GoOS mutations and inspect the
extracted images; the roundtrip gate runs Linux 6.12, GoOS, Linux and GoOS,
checks clean boundaries with `e2fsck -fn`, preserves a raw dirty cut and
recovers it with both GoOS and e2fsck. Observed commands, results, limits
and evidence paths belong in `docs/development/ext4-validation.md`.
