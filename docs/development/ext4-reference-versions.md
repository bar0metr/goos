# ext4 reference versions

The ext4 reader follows the on-disk format as one Linux release and one
e2fsprogs release define it. Features Linux added after these commits are
unsupported until someone moves the pins and reviews the difference.

| Reference | Version | Commit |
|---|---|---|
| Linux kernel (`fs/ext4`, `fs/jbd2`, `Documentation/filesystems/ext4`) | v6.12 | `adc218676eef25575469234709c2d87185ca223a` |
| e2fsprogs (`mke2fs`, `e2fsck`, `debugfs`, `dumpe2fs`, `tune2fs`) | v1.47.2 | `c3cce4a07efefc62bc7fc57a678cb870af27d0f2` |
| Alpine package that runs the e2fsprogs tools | e2fsprogs 1.47.2 on Alpine 3.22.6 | image `alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8` |

The Linux 6.12 pin matches the kernel `make test-linux-kernel-reference`
boots, so format questions and behaviour comparisons use the same release.

## How the code uses the references

`userspace/ext4` is an independent implementation. It takes on-disk
constants, field offsets and checksum coverage from the kernel documentation
and checks them against the pinned source. It copies no Linux or e2fsprogs
code. Linux ext4 and JBD2 are GPL-2.0-only and GoOS is GPL-3.0-only; adapting
nontrivial source from either project needs a provenance and license review
first.

## Fixtures

`tools/ext4fixture/make-fixtures.sh` runs the pinned Alpine image and builds
every test image with an explicit `mke2fs -O none,<features>` list, so a
change in distribution defaults (`orphan_file`, for example) cannot reach a
fixture. The script refuses to write images when `e2fsck -fn` reports
anything or when the e2fsprogs version differs from the pin.

`mke2fs -d` stamps inode change times and the superblock write time with the
real clock, so two runs produce images that differ in those fields. The
committed images are the reference; `userspace/ext4/testdata/SHA256SUMS`
pins them and the tests refuse an image that does not match.
`IMAGES=links tools/ext4fixture/make-fixtures.sh` builds and checks every
image but copies only the ones named, so adding a fixture leaves the
committed bytes of the others alone.

| Image | Profile | Contents |
|---|---|---|
| `links` | writable profile, 4 KiB blocks | symbolic links (relative, absolute, dangling, looping, a 41-link chain, a `..` escape, non-UTF-8 names and targets), three names of one inode, a FIFO and three device nodes, owners and modes; `links.metadata.tsv` lists each inode's mode, owner and link count |
| `canonical` | writable profile, 4 KiB blocks, `metadata_csum`, `64bit` | files, a 2000-entry indexed directory, hard and symbolic links, a sparse file past 5 GiB, a 400-extent file, extended attributes, an unwritten extent, a non-UTF-8 name |
| `legacy` | `uninit_bg` instead of `metadata_csum`, 32-byte descriptors | the canonical tree |
| `hash-tea`, `hash-legacy` | writable profile, directory hash changed with `tune2fs -E hash_alg` | 1200 names, half with bytes above 0x7f |
| `many` | writable profile, 4 KiB blocks, `metadata_csum`, `64bit` | one indexed directory of 10000 files with 16384 inodes, for the readdir prefetch regressions (ADR 0231) |
| `blockmap-1k` | ext3-style: no extents, no `flex_bg`, 1 KiB blocks | a file reaching triple-indirect blocks, a 300-entry indexed directory |
| `xattr-mixed` | writable profile, 4 KiB blocks, `metadata_csum`, `64bit` | inode-body and external attributes: empty, binary, large, trusted, security, system, POSIX ACL and an unknown valid `gnu.*` index; built by pinned e2fsprogs 1.47.2 `debugfs ea_set` |
| `xattr-shared` | writable profile, 4 KiB blocks, `metadata_csum`, `64bit` | two inodes with identical large `user.*` attributes sharing one external attribute block with `h_refcount == 2`; written by Linux 6.12.115-0-virt (Alpine 3.22.8 netboot kernel and modloop, BusyBox 1.38.0) under QEMU TCG |
| `orphan-clean` | writable profile plus `orphan_file`, 4 KiB blocks, `orphan_file_size=4` | clean Linux 6.12.115-0-virt handoff with an empty 4-block orphan file and sentinel tree |
| `orphan-dirty` | same as `orphan-clean` | Linux leaves an open-unlinked inode in one orphan-file slot and sets `orphan_present`; `e2fsck -fn` fails before recovery |
| `orphan-classic` | same profile without `orphan_file` | the same open-unlinked workload on the classic `s_last_orphan` chain |
| `orphan-small` | same as `orphan-clean` with `orphan_file_size=1` | one-block orphan file with 1022 slots for exhaustion and classic fallback |
| `uninit-32` | GDT_CSUM (`uninit_bg`), no `metadata_csum`, 32-byte descriptors, 4 KiB blocks, 8 groups | small tree, lazy inode tables, real `BLOCK_UNINIT` and `INODE_UNINIT` groups, partial last group |
| `uninit-wide` | same as `uninit-32` plus `64bit` and 128-byte descriptors | same tree and lazy group layout |
| `uninit-control` | `metadata_csum` + `64bit`, 128-byte descriptors, same geometry | matching CRC32C control for the lazy group layout |
| `uninit-orphan` | `uninit_bg` + `orphan_file` + `64bit`, 64-byte descriptors | valid combined CRC16 profile with a four-block orphan file |
| `uninit-seed` | `metadata_csum` + `metadata_csum_seed` + `64bit`, 64-byte descriptors | stored checksum seed control |
| `sparse-super2` | `sparse_super2` + `metadata_csum` + `64bit`, 64-byte descriptors, backup groups 1 and 7 | read-only placement control with `BLOCK_UNINIT` groups that have no classic backup |
| `sparse-super2-gdt` | `sparse_super2` + `uninit_bg`, 32-byte descriptors, backup groups 1 and 7 | read-only CRC16 placement control |
| `uninit-nonflex` | `uninit_bg` + `sparse_super`, no `flex_bg`, 32-byte descriptors | writable non-flex GDT_CSUM control |

`tools/ext4fixture/make-xattr-fixtures.sh` rebuilds the two xattr images.
It pins and verifies the Alpine 3.22.8 `vmlinuz-virt` (sha256
`8ce908a8cb28d55adcacacf8a16609fa400e07a8826f0084ae5b13b8cb91b9ab`),
`modloop-virt` (sha256
`34e9118b3932de15962a35d3b9adc59982a577d74d25418575e1ec596f4ef969`) and the
static BusyBox (sha256
`9209cc9efa5840f06e0e61f78c1ca4b9a374eb6508ac0bd831cf53181a86f2db`). The
generated `xattr-fixtures.txt` records the provenance and image hashes. The
script leaves canonical and legacy bytes unchanged.

`tools/ext4fixture/make-orphan-fixtures.sh` rebuilds the four orphan images
with the same pinned container, kernel, modloop and BusyBox. It records raw
orphan-block geometry, slot counts, magic, e2fsck results and recovery in
`orphan-fixtures.txt` and `orphan-fixtures.tsv`; `SHA256SUMS` pins the
committed images.

`tools/ext4fixture/make-uninit-fixtures.sh` rebuilds the five M8b images
with the pinned e2fsprogs container. It records raw group flags, free
counts, directory counts, `itable_unused`, descriptor checksums and tool or
geometry provenance in `uninit-fixtures.tsv` and `uninit-fixtures.txt`;
`SHA256SUMS` pins all committed images. `check-uninit-fixture.sh` rechecks
the raw profiles and every image with `e2fsck -fn`.
As with the other `mke2fs -d` images, the source inode change time comes
from the container build clock, so rebuilt raw bytes can differ in inode
timestamps even with fixed UUIDs, seeds, geometry and `E2FSPROGS_FAKE_TIME`.
The committed gzip hashes are the reference.

`tools/ext4fixture/make-uninit-control-fixtures.sh` rebuilds the three
read-only sparse_super2 and non-flex controls separately, leaving the five
primary images untouched. `uninit-control-fixtures.txt` records their UUIDs,
seeds, backup groups, actual commands and gzip hashes;
`uninit-control-fixtures.tsv` records raw group flags and counts.
`check-uninit-fixture.sh` checks these controls with the primary images.
