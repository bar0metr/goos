# ADR 0240: ext4 deeper HTree writer and large_dir

## Status

Accepted for M8d. Extends ADR 0220 (feature contract), ADR 0224
(mutation staging), ADR 0227 (ordered commits and transaction bounds),
ADR 0229 (indexed directories) and ADR 0231 (readdir prefetch).

## Context

ADR 0229 made new directories hash-indexed and implemented leaf splits,
but the writer refused to split a full index node. A 4 KiB directory
could hold one index level and at most 507 leaves with metadata_csum.
The reader already accepted ordinary trees with indirect_levels 0 or 1
and, with large_dir, 0, 1 or 2. The feature table kept large_dir
read-only, so the writer and the admitted profile did not match.

The pinned contracts are Linux v6.12
`adc218676eef25575469234709c2d87185ca223a` and e2fsprogs v1.47.2
`c3cce4a07efefc62bc7fc57a678cb870af27d0f2`. Linux defines two index
levels for an ordinary tree and three with large_dir
(`EXT4_HTREE_LEVEL_COMPAT=2`, `EXT4_HTREE_LEVEL=3`). Its dx_probe rejects
`indirect_levels >= ext4_dir_htree_level`. e2fsck validates the same
limit and treats a directory of 2 GiB or more, or depth above two index
levels, as requiring large_dir.

## Decision

### Legal depths and limits

The writer and reader share `maxIndexLevels`: 2 without large_dir and 3
with it. The count includes the root, so indirect_levels may be 0 or 1
ordinarily and 0, 1 or 2 with large_dir. A deeper tree is corrupt; a
write that would exceed the permitted depth returns ENOSPC before it
stages anything. The writer never sets or clears the superblock's
large_dir bit. Depth comes only from the bit already present.

At 4 KiB the root holds 507 entries with metadata_csum and 508 without;
an interior node holds 510 and 511. The metadata_csum cases subtract the
8-byte dx tail. The ordinary no-csum profile uses CRC16 group
descriptors and has no directory-block checksums, matching the format.

`maxDirBlocks` gives the writer a stricter size cap. An ordinary
directory stays strictly below 2 GiB, and a large_dir directory strictly
below 4 GiB. The format's third index level allows far more, but a
4 GiB directory would set i_size_high and approach the uint32 readdir
cursor/protocol boundary. M8d does not change that protocol. The cap is
documented as a GoOS limit, not as a claim that ext4 stops at 4 GiB.

### Bounded insertion loop

`addIndexed` keeps one path of at most three frames and restarts its
descent after a structural change. It does not allocate an array or
stack proportional to the directory.

1. A leaf with room receives the name directly.
2. A full leaf with a parent that has room splits once. The split uses
   Linux's half-full-by-bytes rule over the records, falling back to
   count/2. The new name goes to the new leaf when its raw hash is at
   least the raw hash of the new leaf's first entry. The parent separator
   is `hash2 + continued`, where continued is one when the first hash of
   the new leaf equals the last hash of the old leaf. The low bit marks a
   collision continuation.
3. When the leaf's parent is full, the loop climbs to the highest full
   index node below the first ancestor with room. It appends one node,
   moves the upper half of the entries to it, sets the node limit, keeps
   both halves sealed, and inserts the first moved hash into the parent.
4. When every index block from the leaf's parent to the root is full,
   the root grows by one level. The writer moves all root entries into a
   new node, makes that node the root's only child, increments
   `indirect_levels`, and lets the restart continue the original insert.
   At the legal maximum depth this step returns ENOSPC unchanged.

Every appended index node or leaf passes through `growDir`, so its
logical block, extent mapping, directory size and inode block count
change together. The root keeps its dot entries; splits never change
links or inode generation. Root, node and leaf checksums are resealed
after every change. A failed allocation or read aborts the operation's
transaction layer, leaving earlier pending work untouched.

### Credits and transaction boundary

One insert may append two index nodes and one leaf, allocate their
extent nodes, stage the root, nodes and old leaf, and then finish a
rename or conversion tail. `creditsDirInsert` is 112 metadata blocks;
`creditsCreate` is 115, `creditsMkdir` and `creditsSymlink` are 118,
`creditsLink` is 112 and `creditsRename` is 116. All are below
`maxTxnCredits - txnHeadroom` (248).

`reserveDirStep` may commit the pending batch of earlier operations.
It cannot fold or commit the running operation: `reservePendingOnly`
commits only `fs.pending` and reports an internal error if the running
layer still does not fit. An ENOSPC or allocation failure therefore
rolls back the whole structural edit, and a legal maximum-depth cascade
never splits its operation across transactions. The multi-step data
write and truncate paths keep the existing `reserve` rules.

### Reader validation

`dxRoot` rejects nonzero root unused flags in addition to its existing
reserved/info checks. Descent and collision lookup reject zero,
out-of-range and ancestor references, self references and cycles.
Intermediate blocks must be index nodes; a leaf that looks like an
index block is corrupt. Existing checks for limits, count, ordering,
dx-tail/leaf-tail checksums, block alignment and the large_dir depth
requirement stay in force. The hashes and collision continuation rule
do not change.

CRC16/GDT_CSUM directories need one exception for a valid Linux leaf.
Deleting all names of a one-entry leaf in reverse order lets Linux leave
an all-unused block whose first eight bytes are inode 0, a block-length
record, name_len 0 and file_type 0, with zero bytes after the header.
Those bytes equal an all-zero index node. Lookup, find and descent accept
this canonical shape only at a leaf position; an actual index node or a
metadata_csum leaf still fails. ReadDir distinguishes the two cases by
tree role without allocating memory proportional to the directory.
All state lives in the calling ReadDir: a `[3][]byte` of lazily
allocated, reusable block buffers (root, depth 1 and depth 2, at most
three blocks: 12 KiB at 4 KiB blocks), a `[3]uint64` ancestor path and
two counters. No FS field or shared scratch cache is added.

The first T canonical blocks, where T is the no-checksum dx node entry
limit (511 at 4 KiB), are classified on demand. The root is read into
buffer 0 and validated once. A depth-1 candidate is an index node if it
matches a root entry; a depth-2 candidate is an index node if it matches
a root entry or an entry of a root child index node. The depth-1 parents
are parsed with `parseDxEntries`, their buffers are reused, and all
child bounds and self references are checked. A candidate that matches
an index position falls through to the existing `isIndexNode` and
`parseDxEntries` path, which rejects a zeroed node as corrupt. Any other
canonical block is an empty leaf and is skipped.

After T canonical blocks, one bounded depth-first pass validates every
reachable index position at depths 1 through `levels`. It requires each
node to be a noncanonical index block satisfying `parseDxEntries`, checks
every child bound and rejects any child equal to an ancestor on the
`[3]uint64` path. At the deepest index level it validates leaf pointers
without reading leaves. On success, the remaining canonical blocks in
that ReadDir call are skipped without another walk.

Let R be the root entry count and N the node entry limit. An on-demand
depth-2 check reads at most R parent blocks and performs at most R*N
entry checks; at most T such checks precede one full validation. The
full depth-2 pass is bounded by the same index fanout (at 4 KiB CRC16,
R is at most 508 and N is 511). Let E be the number of canonical blocks
met, Q one on-demand check and V one full pass. The per-call
index-check work is `E*Q` when E<=T and `T*Q + V` when E>T. Since
`T*Q` is about V at the format limit, the worst case is about twice one
full index walk, while a single emptied leaf pays only one parent scan.
Buffers are reused per depth, die when ReadDir returns, and retain
nothing across calls.

The canonical branch keeps the `blocks > maxDirBlocks()+1` corrupt
guard. Linear, metadata_csum and indexed directories without a canonical
block do not allocate these buffers or enter the helpers. Ancestor and
self cycles are rejected. Global detection of duplicate index references
across siblings or cousins was dropped with the bitmap: proving global
uniqueness needs storage proportional to the index count or quadratic
cross-parent scans. A duplicated zeroed node is still invalid at every
reachable index position, and Lookup/descent retain their existing cycle
checks.

## Consequences

Directories with metadata_csum can now hold up to 507 leaves at depth 0,
or 507 nodes of 510 leaves at indirect_levels 1; large_dir adds a third
index level and lifts the size cap to 4 GiB. The reader, cursor order,
prefetch bounds, M3 read barriers and owner serialisation stay as they
were. Every new index or leaf is listed as a skipped index node or leaf
block by the existing walk. ReadDir adds only the bounded call-local
check above for a canonical all-unused CRC16 leaf; it does not change
listing order or the protocol cursor. No index-validation temporary
allocation depends on the directory's block count; the existing
per-block ReadDir copies are unchanged.

CRC16/GDT_CSUM volumes have no directory checksum. A logically valid
but altered hash, separator or entry in such a directory can therefore
remain undetectable by checksum; structural and ordering checks still
apply. large_dir remains an existing on-disk feature bit: GoOS does not
enable it on a volume, and an ordinary volume that fills its depth limit
returns ENOSPC.

## Evidence

The M8d gates and raw evidence paths are recorded in
`docs/development/ext4-validation.md`. The durable checks are
`make test-ext4-large-dir-unit`, `-fixtures`, `-mutations`, `-vm` and
`-roundtrip`; the existing ext4 unit, mutation, RW, stress, concurrency,
xattr, orphan, uninit_bg and sparse_super2 gates remain mandatory where
their paths are affected.
