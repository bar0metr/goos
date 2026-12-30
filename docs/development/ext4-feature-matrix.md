# ext4 feature matrix

`userspace/ext4/features.go` holds this table as `Features`, and
`TestFeatureMatrixDocument` fails when the two differ.
`GOOS_UPDATE_MATRIX=1 go test -run TestFeatureMatrixDocument ./userspace/ext4`
rewrites the table below from the code.

A mount takes the lowest support any present feature allows:

- `reject`: the volume does not mount.
- `read-only`: the volume mounts read-only and never read-write.
- `read-write`: the feature belongs to the writable profile.

Bits the table does not list count as unknown. An unknown `incompat` or
`ro_compat` bit rejects the volume. An unknown `compat` bit allows a
read-only mount only, because compat features such as `fast_commit` can
change what a writer must maintain.

A read-write mount needs `has_journal`, `extent`, `filetype`, 4 KiB blocks,
and a version 2 journal superblock without async commit, fast commit or the
compat CRC32 commit checksum (ADR 0225). It also needs one group-descriptor
checksum profile, either `metadata_csum` or `uninit_bg` (ADR 0238). The ext4
service mounts a volume read-write only for a `rw` mount (ADR 0226).

`metadata_csum` selects the CRC32C profile: CRC32C descriptor, bitmap, inode,
extent, directory, hash-tree, xattr, orphan-file and superblock checksums,
with JBD2 checksum v3. `metadata_csum_seed` supplies the stored seed for that
profile. `uninit_bg` alone selects the CRC16 profile: CRC16 covers group
descriptors, and the volume carries no CRC32C metadata fields. On that
profile the writer uses an unchecksummed JBD2 log with revoke records and
64-bit tags when `64bit` is set, which matches Linux with default mount
options. A journal advertising checksum v2 or v3 on a `uninit_bg`-only
volume is refused read-write before any write; a clean volume remains
readable read-only. Linux `journal_checksum` writes the compat CRC32 v1 log,
which GoOS refuses in both writable profiles. CRC16 does not protect the
journal, primary superblock, bitmaps, inodes, directories, extents, xattrs or
orphan file; those lack a checksum in this profile.

Volumes with both `metadata_csum` and `uninit_bg` mount read-only: e2fsck
reports the pair as redundant, and GoOS never clears a feature bit to enable
writes. `metadata_csum_seed` without `metadata_csum` also mounts read-only.
The two `uninit_bg`-only conditions preserve GoOS's previous read-only
policy for the `uninit_bg` and seed-only fixtures. A volume with neither
group-descriptor checksum feature mounts read-only.

`needs_recovery` describes the mount state, so negotiation ignores it. A
read-only mount refuses a volume that has it, or a non-empty journal, with
a "needs recovery" error; a writable mount replays the journal first.
`orphan_present` is mount state for `orphan_file`: negotiation requires
`orphan_file` and strips the state bit before matching rows. A read-only
mount refuses pending orphan work; a writable mount validates the orphan
file, cleans it and clears the bit on clean unmount only when both orphan
structures are empty.

`sparse_super2` is writable on either checksum profile (ADR 0239). Group 0
holds the primary superblock; other groups carry a backup only when named by
`s_backup_bgs[0]` or `s_backup_bgs[1]`, which takes precedence over the
classic `sparse_super` rule. A zero slot is an unused placeholder, so
`{0,0}` has no secondary backup and `{0,1}` or `{1,0}` has one. Nonzero
slots must be in range; duplicate nonzero slots are rejected as corrupt,
while reversed distinct slots are accepted without rewriting. A backup's
superblock, descriptor table copy and reserved GDT span must fit inside its
physical group. Ordinary writes maintain primary metadata only; backup
copies stay at their creation snapshot and may lag mutable counters and
state.

<!-- matrix:begin -->
| Feature | Word | Bit | Support | Constraint |
|---|---|---|---|---|
| `dir_prealloc` | compat | `0x00000001` | read-write | allocation hint; never acted on |
| `imagic_inodes` | compat | `0x00000002` | read-only | AFS inodes are not maintained |
| `has_journal` | compat | `0x00000004` | read-write | internal journal only; required for read-write |
| `ext_attr` | compat | `0x00000008` | read-write | inode-body and external attributes are written; unknown valid entries are preserved (ADR 0236) |
| `resize_inode` | compat | `0x00000010` | read-write | reserved descriptor blocks are left untouched |
| `dir_index` | compat | `0x00000020` | read-write | hash-indexed directories |
| `lazy_bg` | compat | `0x00000040` | read-only | obsolete lazy group initialization |
| `exclude_inode` | compat | `0x00000080` | reject | snapshot exclusion is not implemented |
| `exclude_bitmap` | compat | `0x00000100` | reject | snapshot exclusion is not implemented |
| `sparse_super2` | compat | `0x00000200` | read-write | explicit s_backup_bgs placement is maintained; primary metadata only, backup copies stay as created |
| `fast_commit` | compat | `0x00000400` | read-only | clean volumes only; fast commits are never replayed |
| `stable_inodes` | compat | `0x00000800` | read-write | inodes are never renumbered |
| `orphan_file` | compat | `0x00001000` | read-write | inodes are tracked in the orphan file, with classic list fallback when it is full |
| `sparse_super` | ro_compat | `0x00000001` | read-write | backup superblocks in groups 0, 1 and powers of 3, 5, 7 |
| `large_file` | ro_compat | `0x00000002` | read-write | 64-bit file sizes |
| `btree_dir` | ro_compat | `0x00000004` | reject | never implemented by Linux |
| `huge_file` | ro_compat | `0x00000008` | read-write | block counts in filesystem-block units when flagged |
| `uninit_bg` | ro_compat | `0x00000010` | read-write | CRC16 descriptor checksums and lazy group initialization |
| `dir_nlink` | ro_compat | `0x00000020` | read-write | directory link counts saturate at 1 |
| `extra_isize` | ro_compat | `0x00000040` | read-write | extended inode fields |
| `snapshot` | ro_compat | `0x00000080` | reject | snapshots are not implemented |
| `quota` | ro_compat | `0x00000100` | read-only | quota files are not updated |
| `bigalloc` | ro_compat | `0x00000200` | reject | cluster allocation is not implemented |
| `metadata_csum` | ro_compat | `0x00000400` | read-write | CRC32C metadata checksums |
| `replica` | ro_compat | `0x00000800` | reject | replicas are not implemented |
| `read-only` | ro_compat | `0x00001000` | read-only | the volume asks to be mounted read-only |
| `project` | ro_compat | `0x00002000` | read-only | project quota is not updated |
| `shared_blocks` | ro_compat | `0x00004000` | read-only | shared blocks cannot be written in place |
| `verity` | ro_compat | `0x00008000` | read-only | file data is read; verity metadata is not checked |
| `orphan_present` | ro_compat | `0x00010000` | read-only | mount state, not a format feature: requires orphan_file, cleared after cleanup |
| `compression` | incompat | `0x00000001` | reject | never implemented by Linux |
| `filetype` | incompat | `0x00000002` | read-write | file type in directory entries; required for read-write |
| `needs_recovery` | incompat | `0x00000004` | read-only | mount state, not a format feature: replay first |
| `journal_dev` | incompat | `0x00000008` | reject | external journal devices are not supported |
| `meta_bg` | incompat | `0x00000010` | reject | meta_bg descriptor placement is not implemented |
| `extent` | incompat | `0x00000040` | read-write | extent-mapped files; required for read-write |
| `64bit` | incompat | `0x00000080` | read-write | 64-bit block numbers and wide descriptors |
| `mmp` | incompat | `0x00000100` | reject | multi-mount protection is not implemented |
| `flex_bg` | incompat | `0x00000200` | read-write | bitmaps and inode tables may sit in other groups |
| `ea_inode` | incompat | `0x00000400` | read-only | large attribute values in inodes are not written |
| `dirdata` | incompat | `0x00001000` | reject | directory entry data is not implemented |
| `metadata_csum_seed` | incompat | `0x00002000` | read-write | checksum seed stored in the superblock |
| `large_dir` | incompat | `0x00004000` | read-write | hash trees up to three index levels (root and two node levels) are written; the bit must already be set and is never enabled automatically; directories stay below 4 GiB |
| `inline_data` | incompat | `0x00008000` | reject | inline data is not implemented |
| `encrypt` | incompat | `0x00010000` | reject | encryption is not implemented |
| `casefold` | incompat | `0x00020000` | reject | case-insensitive names are not implemented |
<!-- matrix:end -->

## Volume conditions outside the feature words

| Condition | Behaviour |
|---|---|
| `uninit_bg` only | read-write with CRC16 descriptors; no CRC32C metadata field and no JBD2 log checksum |
| `metadata_csum`, with or without `metadata_csum_seed` | read-write with CRC32C metadata and JBD2 checksum v3 |
| Both `uninit_bg` and `metadata_csum` | read-only: the features are redundant and GoOS does not clear one |
| `metadata_csum_seed` without `metadata_csum` | read-only: the stored seed has no meaning for CRC16 |
| Neither `uninit_bg` nor `metadata_csum` | read-only |
| Descriptor size | 32 bytes without `64bit`; 64, 128, 256, 512 or 1024 bytes with `64bit` and at most the block size |
| Group flags other than `INODE_UNINIT`, `BLOCK_UNINIT`, `INODE_ZEROED` | reject as corrupt |
| `INODE_UNINIT` or `BLOCK_UNINIT` without a group-checksum feature | reject as corrupt |
| `BLOCK_UNINIT` on group 0 or the last partial group | reject as corrupt |
| `INODE_UNINIT` on group 0 | reject as corrupt |
| `INODE_UNINIT` with used inodes or directories | reject as corrupt |
| `BLOCK_UNINIT` free count different from geometry-derived post-init free blocks | reject as corrupt before writing |
| `sparse_super2` with both sparse bits set | writable: explicit `s_backup_bgs` placement wins over classic `sparse_super` |
| Neither `sparse_super` nor `sparse_super2` | writable: every group carries a primary copy or backup |
| Nonzero `s_backup_bgs` slot at or above the group count, including `0xFFFFFFFF` | reject as corrupt before writing |
| Equal nonzero `s_backup_bgs` slots | reject as corrupt; stricter than Linux's membership test |
| Reversed distinct `s_backup_bgs` slots or zero in either slot | accepted as an unordered set; image bytes are not rewritten |
| Backup superblock, descriptor copy or reserved GDT span outside its physical group, including the final partial group | reject as corrupt before writing |
| Metadata pointers outside the volume, outside their group without `flex_bg`, overlapping each other, a backup superblock, descriptor table or reserved GDT area | reject as corrupt |
| Initialized block bitmap marks a reserved metadata block free | reject as corrupt before writing |
| A free run intersects a superblock, descriptor table, reserved GDT guard or any group's block bitmap, inode bitmap or inode table | reject as corrupt before staging any free mutation, across checksum profiles and sparse placement modes; with `flex_bg` metadata is checked in every group |
| Reserved inodes in group 0 marked free | reject as corrupt before writing |
| Block size other than 1, 2 or 4 KiB | reject |
| More than 2^20 block groups | reject |
| `s_state` without the clean bit | read-only: refuse as needing recovery; writable: recover |
| `s_state` with the error bit | writable: refuse as needing recovery |
| `needs_recovery` set, or a journal whose `s_start` is not zero | read-only: refuse as needing recovery; writable: replay the journal |
| `s_last_orphan` not zero | read-only: refuse as needing recovery; writable: finish the orphan list |
| `orphan_present` without `orphan_file` | reject: orphan state requires its file layout |
| `orphan_present` set, or a non-empty orphan file | read-only: refuse as needing recovery without writes; writable: validate every entry and clean both orphan structures |
| Orphan entry names the orphan-file inode itself, in a slot or the classic chain | reject as corrupt before cleanup mutations |
| Invalid orphan file inode, size, mapping, tail magic, checksum, duplicate or invalid slot | refuse the mount or fail the operation before cleanup; never free an unrelated inode |
| Orphan file larger than 512 blocks | reject as corrupt; the writer never grows or shrinks it |
| Orphan file full | record new orphans on the classic `s_last_orphan` chain |
| Journal `s_errno` not zero | writable: refuse as needing recovery |
| External journal (`s_journal_dev` or `journal_dev`) | reject |
| Superblock, descriptor, bitmap, inode, extent, directory, hash-tree or attribute checksum mismatch | refuse the volume at mount, or fail the operation that read the structure |
| Inode with `inline_data`, encryption or casefold flags | the operation on that inode fails as unsupported |
| Block-mapped (non-extent) file | readable; the writable profile requires extents |
