# ADR 0238: ext4 uninit_bg CRC16 writable profile

## Status

Accepted for M8b. Extends ADR 0220 (feature contract), ADR 0224
(mutation staging), ADR 0225 (JBD2 journal and recovery), ADR 0236
(xattr writes) and ADR 0237 (orphan_file).

## Context

Linux creates 4 KiB ext4 volumes with `uninit_bg` (RO_COMPAT `0x10`,
GDT_CSUM) and no `metadata_csum`. `mke2fs` marks empty groups with
`BLOCK_UNINIT`, `INODE_UNINIT` and `INODE_ZEROED`, computes CRC16 over each
group descriptor, and leaves CRC32C metadata fields absent. The existing
GoOS writer required `metadata_csum` for every writable mount, so it refused
these volumes read-write even though it already verified their descriptor
checksums and could interpret their bitmaps.

M8b admits this profile without changing the CRC32C writer, M3 read
ownership, JBD2 commit order, transaction credits or protocol layouts.
Pinned references are Linux v6.12 `adc218676eef25575469234709c2d87185ca223a`
and e2fsprogs v1.47.2 `c3cce4a07efefc62bc7fc57a678cb870af27d0f2`.

## Decision

### Feature profiles and negotiation

`uninit_bg` belongs to the writable feature matrix. `Negotiate` still
requires `has_journal`, `extent` and `filetype`; it replaces the
unconditional `metadata_csum` requirement with a group-descriptor checksum
decision.

| `metadata_csum` | `uninit_bg` | `metadata_csum_seed` | Result |
|---:|---:|---:|---|
| 0 | 0 | any | read-only: no group-descriptor checksum profile |
| 0 | 1 | 0 | read-write: CRC16 profile |
| 0 | 1 | 1 | read-only: `metadata_csum_seed` requires `metadata_csum` |
| 1 | 0 | 0 | read-write: existing CRC32C profile with UUID-derived seed |
| 1 | 0 | 1 | read-write: existing CRC32C profile with stored seed |
| 1 | 1 | any | read-only: `metadata_csum` supersedes `uninit_bg`; GoOS never clears a feature bit |

The both-bit and seed-without-`metadata_csum` rules keep the read-only
behavior those volumes had before M8b. e2fsck treats the both-bit pair and
a seed without `metadata_csum` as repair-worthy inconsistencies. Linux
warns on the pair and uses the `metadata_csum` checksum branch; GoOS reads
those volumes read-only and does not normalize them.

The CRC16 choice follows the presence of `uninit_bg`, not the absence of
`metadata_csum` alone. All other feature restrictions, 4 KiB block size and
internal journal requirements remain unchanged. Unknown group flag bits and
uninitialized flags without a group-checksum feature fail as corrupt.
`sparse_super2` remained read-only and outside the M8b write scope. Read-only
validation reads `s_backup_bgs[2]` for its backup placement instead of the
classic `sparse_super` rule, so existing read-only sparse_super2 volumes
keep their pinned geometry and `BLOCK_UNINIT` free counts. GoOS does not
maintain sparse_super2 backups. ADR 0239 admits the feature for writable
mounts on both checksum profiles and supersedes this read-only limit.

### Descriptor checksum

The existing `descriptorChecksum` already matches both pinned formulas and
keeps the `metadata_csum` branch first:

- CRC16 starts at `0xFFFF`, covers the 16-byte UUID, the LE32 group number,
  descriptor bytes `[0, 0x1E)`, skips the checksum field at `0x1E..0x20`,
  and covers bytes `[0x20, descriptorSize)` when the descriptor is wide.
  `uninit_bg` alone writes this value.
- CRC32C continues from the filesystem seed (`s_checksum_seed` when present,
  otherwise CRC32C of the UUID), covers the LE32 group number, descriptor
  bytes `[0, 0x1E)`, two zero bytes for the checksum field and
  `[0x20, descriptorSize)`, and stores the low 16 bits. `metadata_csum`
  uses this branch, including when `uninit_bg` is also set.

A 64-bit volume accepts descriptor sizes 64, 128, 256, 512 and 1024 bytes,
at most the block size; e2fsprogs caps the size at 1024 bytes. A volume
without `64bit` uses 32-byte descriptors.

The CRC16 profile writes no CRC32C bitmap, inode, extent, directory,
hash-tree, xattr, orphan-file or superblock checksum. `sealGroup` keeps the
descriptor bitmap-checksum fields unchanged on that profile. `sealSuperblock`
already limits the superblock checksum to `metadata_csum`. Orphan blocks
still carry their tail magic; their checksum field stays unchanged when
`metadata_csum` is absent.

### Group validation before mutation

`validateGroups` runs for read-only mounts and again after replay on
writable mounts. It checks descriptor checksums, legal group flags and
counts, and the exact placement of metadata:

- The primary or backup superblock, descriptor table copy and
  `s_reserved_gdt_blocks` area must fit in the group that owns it. Backup
  groups follow `s_backup_bgs` when `sparse_super2` is set, otherwise the
  classic `sparse_super` placement.
- Every group's block bitmap, inode bitmap and inode table must lie inside
  the volume. Without `flex_bg`, each range must lie in its own group.
- Metadata ranges must not overlap each other across groups, including
  backup areas. `validateGroups` packs each range as a start block plus a
  kind and sorts them with the existing non-reflective `sortBlocks`.
- Group 0 and the last partial group cannot mark their block bitmap
  uninitialized. Group 0 cannot mark its inode bitmap uninitialized.
  `INODE_UNINIT` requires `FreeInodes == InodesPerGroup` and `UsedDirs == 0`.
  `ItableUnused` cannot exceed `FreeInodes` or `InodesPerGroup`, and it must
  be zero when no group checksum profile exists.
- A `BLOCK_UNINIT` descriptor must already record the free count its
  geometry produces after initialization: group blocks minus the base
  superblock, descriptor, reserved GDT and every group metadata range that
  falls inside the group. A mismatch is corrupt before any write.

`mountWritable` then calls `verifyGroupCounts` before it enables journal
features or starts the mounted-state transaction. For every initialized
block bitmap it checks the descriptor free count, padding bits and that all
reserved metadata bits inside the group are set, including flex metadata
owned by another group. It checks group 0 reserved inode bits against the
initialized inode bitmap. Both checksum profiles use this protected-bit
check. On CRC16 volumes the descriptors seal counts and flag transitions,
but bitmap bytes lack their own checksum, so a free-count-preserving bitmap
that clears a protected metadata bit is refused here.

Validation reads at most three metadata ranges per group into a transient
slice: 24 MiB at the 1 MiB group ceiling, released after validation. The
range sweep walks groups in block order. `initBlockBitmap` computes overhead
for its single group directly and allocates no range slice.

### First-use transitions

`initBlockBitmap` stages a zero bitmap for the target group, sets every
reserved metadata bit located in that group and all padding bits, checks
the resulting clear count against the validated descriptor count, then
clears only `BLOCK_UNINIT`. `allocBlocks` fails the operation if a freshly
initialized group produces no run, so a bitmap cannot commit without the
matching flag change. Allocation then marks the run, decrements
`FreeBlocks`, updates the descriptor and its CRC16, and subtracts the run
from the transaction's free-block delta. The existing credits cover one
bitmap block and one descriptor block.

`initInodeBitmap` stages a zero inode bitmap, sets padding bits, clears only
`INODE_UNINIT` and resets `ItableUnused` to `InodesPerGroup`. The allocator
then sets the chosen inode bit, decrements `FreeInodes`, increments
`UsedDirs` for directories and computes the new unused-tail high-water
mark. It does not trust an incoming high-water value from an
uninitialized group. `INODE_ZEROED` remains unchanged: clearing
`INODE_UNINIT` initializes a bitmap, not an inode table.

`newInode` builds a fresh zeroed inode buffer and `putInode` writes the whole
inode slot. Old mode, ownership, extent pointers, xattrs or padding in a
non-zeroed table cannot leak into the new object. The generation advances
from the slot's previous value, so a handle from an earlier life no longer
matches. GoOS leaves `INODE_ZEROED` clear unless it has zeroed the entire
table, which it does not do here. Existing transaction headroom covers the
inode-table block write; the allocator credit remains three metadata
blocks.

### Journal, replay and durability

The CRC32C profile keeps JBD2 checksum v3, 16-byte tags, block tails,
commit checksum and journal-superblock CRC32C. The CRC16 profile matches
Linux with default mount options: revoke records enabled, 64-bit tags when
`64bit` is set, and no journal checksum. Tags are then 8 bytes (12 with
64-bit block numbers), and descriptor, revoke, commit and journal
superblock checksum fields are not generated or checked.

`loadLog` keeps its existing refusals: version 1 journal superblock, compat
CRC32 checksum v1 (Linux `journal_checksum`), any journal `ro_compat`
feature, async commit, fast commit, unknown incompat bits, non-zero
`s_errno`, checksum v2 and v3 together, and an unknown checksum type. It
also refuses a checksummed v2 or v3 journal when the filesystem lacks
`metadata_csum`, before replay or any feature write. GoOS does not silently
downgrade an incoming checksummed log. A clean such volume can still mount
read-only under the existing read-only journal checks. A legal dirty log
with the advertised CRC16-compatible format replays before `enableFeatures`;
the writer then clears v2/v3 only where the profile permits it, writes the
journal superblock and flushes before the mounted-state transaction.

ADR 0227 ordering remains unchanged: data at home, log body, flush, commit,
flush, home metadata without flush; reclaim flushes home, advances the log
start in the journal superblock and flushes before reusing log blocks.
Repeated replay remains idempotent, and replay still refuses a damaged
committed transaction when the scan finds proof that it committed.

The CRC16 profile has explicit detection limits. CRC16 covers group
descriptors only. It does not protect journal records, bitmaps, inodes,
directories, extents, xattrs, orphan blocks or the primary superblock. An
unchecksummed journal relies on commit ordering and structural sequence and
tag checks; a corrupted tag with valid structure can pass into replay.
Without `metadata_csum` the primary superblock has no checksum, so the
`sbSuspect` torn-superblock bootstrap cannot distinguish a torn primary by
digest; a damaged primary that fails geometry validation is refused, while
a self-consistent altered primary is not detectable. Writers must not claim
CRC32C integrity for this profile. External `e2fsck -fn` on every clean
handoff and e2fsck recovery of preserved dirty images remain acceptance
checks.

### Ownership, interfaces and scope

The existing single mutation owner, read admission/drain barrier, lockless
worker contract, transaction staging, rollback, revoke set and mount state
machine stay in place. Validation, first-use bitmap staging and checksum
sealing run on the owner path before mutation admission. Read workers never
write group descriptors, bitmaps or journal state.

No wire, syscall, command or authority interface changes. The changes stay
in `userspace/ext4` product code, tests and fixtures. M8c `sparse_super2`,
deeper HTree or `large_dir`, MMP, `meta_bg`, smaller writable blocks,
persistent storage and DAC remain outside this decision.

## Fixtures and verification

`tools/ext4fixture/make-uninit-fixtures.sh` builds five primary pinned images with
e2fsprogs 1.47.2 inside the pinned Alpine 3.22.6 container: `uninit-32`
(GDT_CSUM, 32-byte descriptors), `uninit-wide` (GDT_CSUM + 64bit, 128-byte
descriptors), `uninit-control` (`metadata_csum` + 64bit, 128-byte
descriptors), `uninit-orphan` (`uninit_bg` + `orphan_file`, 64-byte
descriptors) and `uninit-seed` (`metadata_csum_seed`, 64-byte descriptors).
They share fixed geometry, UUIDs, hash seeds, timestamps and tree. The first
three carry real `BLOCK_UNINIT` and `INODE_UNINIT` groups without
`INODE_ZEROED`, and a partial last group. `check-uninit-fixture.sh` verifies
raw flags, profiles, geometry, pinned tool versions and clean `e2fsck -fn`.

`tools/ext4fixture/make-uninit-control-fixtures.sh` builds three separate
controls with the same pin: `sparse-super2` (`sparse_super2` +
`metadata_csum` + `64bit`, backup groups 1 and 7), `sparse-super2-gdt`
(`sparse_super2` + `uninit_bg`, backup groups 1 and 7) and `uninit-nonflex`
(writable `uninit_bg` without `flex_bg`). The sparse_super2 controls carry
`BLOCK_UNINIT` groups 3 through 6, where the classic sparse rule would
misplace a backup; M8b read-only mount checks preserved their placement and
refused writable `sparse_super2`. ADR 0239 later admits writable mounts on
both profiles. The non-flex control exercises writable first use and
rejects a metadata pointer moved into another group.

Host tests cover the negotiation table, independent CRC16 and CRC32C
vectors, descriptor sizes and field coverage, mount refusals with zero
writes, sealed-invalid group metadata, protected metadata bits and reserved
inodes, first block, last partial group and inode use, stale inode slots,
ENOSPC, credit exhaustion and pending-batch rollback with a writable remount
and subsequent allocation in the same formerly lazy group, journal modes
and deterministic crash cuts with repeated replay. Target-window cuts are
selected by operation phase: old state before the target commit, only
commit-header-justified states in the uncertain fence interval, and new
state after the second fence. Actual GoOS replay is interrupted after a
target home write and before journal retirement, then recovered and
checked for idempotence.

`check-uninit-mutations.sh` exports a fixed five-case inventory and
requires pinned e2fsck replay, clean `-fn`, debugfs tree equality and raw
hash preservation. For both GDT_CSUM tag widths, an incomplete cut at
`F1+1` must recover the independently declared pre-operation baseline,
and a committed cut at `F2+1` must recover the known successful operation
with the new directory, payload, lazy flags, counts and placement.
`check-uninit-mutations-negative.sh` proves that missing cases, old-tree
or clean substitution, wrong tag width and a lost target commit all fail.
`check-uninit-handoff-transitions.sh` proves the real first-use transitions
on saved Linux and GoOS handoff images by raw descriptors and placement.
VM gates run GoOS first-use allocation and
a Linux 6.12 to GoOS to Linux to GoOS handoff on real partitions, then
preserve a raw dirty GoOS cut and recover it through GoOS and e2fsck.
Observed results belong in `docs/development/ext4-validation.md`.
