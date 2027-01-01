# ext4

GoOS reads and writes Linux ext4 volumes in userspace. The format code
lives in `userspace/ext4` (ADR 0220), `userspace/ext4vol` serves it through
the node-ID backend contract the VFS uses for FAT32 (ADR 0221), and
`/bootstrap/ext4` runs it as one process per mounted volume (ADR 0222).
Writes go through the volume's JBD2 journal (ADR 0225). The persistent
volume stays FAT32; an ext4 partition mounts below `/mnt`, read-only unless
you ask for `rw` (ADR 0226):

```text
goos> mount -t ext4 name:linux-data /mnt/linux
goos> mount -t ext4 -o rw name:linux-data /mnt/linux
```

docs/userspace/storage.md describes mounting, detection, and what happens
when an instance fails.

## What the reader accepts

The CRC32C writable profile is the one `mke2fs` builds with:

```sh
mke2fs -t ext4 -b 4096 -I 256 \
  -O none,has_journal,ext_attr,resize_inode,dir_index,orphan_file,filetype,extent,flex_bg,sparse_super,large_file,huge_file,dir_nlink,extra_isize,metadata_csum,64bit \
  IMAGE
```

Spell out the feature list. Recent e2fsprogs defaults include `orphan_file`;
GoOS writes that orphan file and falls back to the classic `s_last_orphan`
chain when it is full. Check the result with `dumpe2fs -h IMAGE` before you
rely on it.

M8b also writes 4 KiB volumes with `uninit_bg` (GDT_CSUM) and no
`metadata_csum` (ADR 0238). Build that profile with the same feature list
minus `metadata_csum`: `uninit_bg` supplies CRC16 descriptor checksums and
the lazy `BLOCK_UNINIT`, `INODE_UNINIT` and `INODE_ZEROED` group flags. On
this profile GoOS writes CRC16 descriptors only, uses the default
unchecksummed JBD2 log, and leaves the CRC32C metadata fields absent.
`metadata_csum_seed` requires `metadata_csum`. A volume with both
`metadata_csum` and `uninit_bg`, or with neither, mounts read-only; GoOS
does not remove a feature bit to make it writable. Linux default mount
options work with the CRC16 profile. A journal written with Linux
`journal_checksum` uses the compat CRC32 v1 format, which GoOS refuses; a
checksummed v2 or v3 journal on a `uninit_bg`-only volume is also refused
read-write before any write.

M8c also writes 4 KiB volumes with `sparse_super2` on either checksum
profile (ADR 0239). The two `s_backup_bgs` slots place backup superblocks
and descriptor tables instead of the classic sparse rule; a zero slot is
an unused placeholder, so one-backup and zero-backup volumes are legal.
GoOS validates the slot values and the complete reserved span before
writing. Ordinary GoOS writes maintain the primary superblock and group
descriptor table; backup copies stay at their `mke2fs` snapshot and may
show older free counts or state bits. They are not an automatic journal
substitute. To repair a damaged disposable copy with a verified backup
block number, use `e2fsck -f -y -b <backup-block> -B 4096` with the pinned
e2fsprogs, then verify with `e2fsck -fn` and `debugfs`. Resizing is not
supported.

M8d extends the existing hash-indexed directory writer (ADR 0240). An
ordinary indexed directory may hold a root plus one index-node level;
`large_dir` adds a second node level and three index levels total. The
writer splits full leaves and index nodes and grows the root in the same
transaction. It never sets `large_dir` on a volume: an existing bit is
kept, and an ordinary volume that fills its depth limit returns `ENOSPC`.
Directories stay below 2 GiB without `large_dir` and below 4 GiB with it.
The supported hashes are legacy, half-MD4 and TEA, signed or unsigned as
selected by the volume flags; SipHash remains unsupported. CRC16
volumes have no directory-block checksums, so structurally valid but
altered entries there cannot be detected by checksum.

docs/development/ext4-feature-matrix.md lists every feature bit and what
the reader does with it. Block-mapped ext3-style files and 1 or 2 KiB
blocks mount read-only.

## What it refuses

The reader refuses volumes it cannot interpret: unknown incompat or
ro_compat bits, encryption, casefold, `inline_data`, `bigalloc`,
`meta_bg`, external journals, multi-mount protection, and checksum
mismatches in the superblock, group descriptors or bitmaps. Group flags,
reserved metadata placement, initialization counts and protected bitmap
bits are validated before a writable mount changes the volume. A volume Linux
did not unmount cleanly, or one whose journal holds transactions, is
refused read-only as needing recovery. Mount it with `-o rw` once, which
replays the journal, or mount it on Linux or run `e2fsck -fy`, then try
again.

A read-write mount also needs 4 KiB blocks, an internal journal and a
device whose flush succeeds; 1 and 2 KiB block volumes stay read-only. An
`orphan_file` volume must have a valid orphan-file inode, mapping, tails and
slots; a file larger than 512 blocks is refused. `orphan_present` is recovery
state, not a standalone feature: a read-only mount refuses pending orphan
work without writing, and a writable mount validates and finishes it. An
orphan entry naming the orphan-file inode itself is corrupt and is rejected
before cleanup.

Damage found after the mount, in an inode, extent block, directory block or
hash-tree node, fails the operation that read it with a corrupt-metadata
error.

## What a client sees

- Regular files and directories, with sizes, modification times and
  creation times.
- The mode, owner, link count, inode number, allocated blocks, device
  number and access and change times each inode stores (ADR 0223). A Linux program sees them in `stat`; GoOS
  grants nothing from them.
- Names exactly as Linux stored them: up to 255 bytes, case-sensitive, not
  necessarily UTF-8.
- Hard links as one object under several names, with their link count.
- Sparse files and preallocated (unwritten) ranges read as zeros.
- Symbolic links, followed by the VFS under the caller's root and scopes,
  at most 40 in one lookup (ADR 0223). `stat` in the shell and `lstat` in a
  Linux program describe the link itself; `readlink` returns its target.
- Device nodes, FIFOs and sockets in listings and `stat`. A listing gives
  their type as unknown (`DT_UNKNOWN`); `stat` gives the exact one.
  Opening one fails: GoOS has nothing behind them.
- On a read-only mount every mutation fails with permission denied, the
  read-only backend status, including new symbolic and hard links.

## Writing

On a read-write mount you can create, write, truncate, rename, replace and
remove files and directories, and make symbolic and hard links. New files
get mode 0644 and new directories 0755, owned by user and group 0; GoOS
grants nothing from those bits (ADR 0223). Marking a file read-only clears
its write bits. The local `chmod`, `chown`, and `chgrp` commands store low
12 mode bits and uint32 ownership, and Linux calls store mode, ownership, and
nanosecond access and modification times through the same VFS metadata path
(ADR 0235). Ownership changes need the metadata-admin right: local indexed
commands receive it, account shells and SFTP workers do not. Content writes
and ownership changes clear set-id bits. Changing a value to what it already
holds leaves ctime and the pending transaction alone; unrepresentable
timestamps and unsupported fields fail without partial change.

Extended attributes are readable and writable through the native `xattr`
command (`xattr get`, `xattr list`, `xattr set`, `xattr remove`, with
`-h` for no-follow, `-c`/`-r` for create/replace and `-e` for hex values)
and through Linux `getxattr`, `lgetxattr`, `fgetxattr`, `listxattr`,
`llistxattr`, `flistxattr`, `setxattr`, `lsetxattr`, `fsetxattr`,
`removexattr`, `lremovexattr` and `fremovexattr` (ADR 0236). `user.*`
attributes follow ordinary scoped read and write access. `trusted.*`,
`security.*`, `system.*` and POSIX or rich ACL attributes need the separate
xattr-admin right, which only local indexed commands receive; without it a
listing hides those entries and direct calls fail with permission denied.
Linux UID zero has no exemption. Unknown valid attribute namespaces and
values remain on disk across every rewrite, but GoOS hides them and does not
address them by name. ACL values round-trip without enforcement or
inheritance. Shared attribute blocks are copied on write, and an attribute
block is freed only when its last reference goes. Permissions, ownership,
ACLs and attributes are descriptive and never grant GoOS authority or
enforce DAC.

Operations commit through the journal in ordered-data mode, in batches
(ADR 0227). An operation that returned is durable once `fsync`, the shell's
`sync`, `umount`, `reboot` or `poweroff` returns, or after the service's
one-second commit interval; a crash before that loses it, as on Linux. An
`fsync` that returned is never lost. A file you remove while it is open keeps its data until you close
it. `umount` empties the journal and marks the volume clean, so Linux and
the read-only mount accept it. If the service or the machine dies first,
the next read-write mount, Linux, or `e2fsck -fy` replays the journal.
Do not mount one partition in GoOS and Linux at the same time.

On an `orphan_file` volume, the writable mount records its open-unlinked
and shrinking-truncate inodes in the orphan file and clears each entry when
the work finishes. It sets `orphan_present` while mounted and clears that bit
after a clean unmount leaves both orphan structures empty. A full orphan file
uses the classic chain without growing the file (ADR 0237).

## Tests

`make test-ext4-unit` runs the reader and adapter tests against images that
e2fsprogs 1.47.2 built (docs/development/ext4-reference-versions.md).
`make test-ext4-stress` repeats the random-damage walk 3000 times and
cuts power before and after every event of the crash workload, once with a
sync after each operation and once batched; `test-all` and
`release-check` run it.
`make test-volumes` boots a disk with the installed system and three Linux
ext4 partitions and checks mounting, the refusals, symbolic links, the
metadata a Linux program sees (`abi-probe ext4-links`), and a replaced
instance.
`make test-ext4-rw` mounts two of them read-write, writes through the
shell, kills one instance, unmounts the other, cuts the guest off, and
checks both partitions with the GoOS reader and with the pinned `e2fsck`
and `debugfs`.
`tools/ext4fixture/make-fixtures.sh` rebuilds the images; it needs Docker.
`make test-ext4-mutations` writes images through the mutation code and
checks each one with the pinned `e2fsck -fn` and `debugfs`, has `e2fsck`
replay journals GoOS left after a simulated power cut, and has GoOS replay
journals `debugfs` wrote; it needs Docker too, and `DOCKER_FLAGS` passes extra `docker run` options such as
`--dns`.
`make test-ext4-xattr-unit` runs the xattr planner, namespace, codec,
Linux ABI and native command host tests.
`make test-ext4-xattr-vm` boots two real ext4 partitions from the pinned
`xattr-mixed` and `xattr-shared` fixtures, runs the native `xattr` command
and the Linux `abi-probe xattr` workload, checks shared-block copy-on-write
and final free, and inspects the extracted partitions with pinned `debugfs`
and `e2fsck -fn`. `xattr-shared` is written by a pinned Linux 6.12 guest so
the shared block and its reference count come from the Linux kernel.
`make test-ext4-xattr-mutations` exports five clean xattr-mutated images
and eleven deterministic crash cuts and checks them with pinned `e2fsck` and
`debugfs`, including GoOS recovered images and repeated replay.
`make test-ext4-xattr-roundtrip` runs GoOS, a real Linux 6.12 guest and GoOS
again on the mixed and shared partitions, checking `e2fsck -fn` and `debugfs`
at every clean handoff. `tools/ext4fixture/check-xattr-fixture.sh` checks the
committed fixtures independently. All five `test-ext4-xattr-*` targets are
wired into `test-all` and `release-check`.

`make test-ext4-large-dir-unit` runs the synthetic legal-depth, split,
root-growth, hash/collision, rollback, crash-cut, corruption, lifecycle
and host 10k/100k workload tests for M8d. `test-ext4-large-dir-fixtures`
builds fresh explicit-feature `large_dir` and unsigned-hash images in the
pinned e2fsprogs container and checks them with `e2fsck -fn`, `debugfs`
and raw geometry. `test-ext4-large-dir-mutations` exports six clean
depth-0/1/2 metadata_csum and CRC16/GDT_CSUM images plus deterministic commit/checkpoint cuts
and checks them independently. `test-ext4-large-dir-vm` and
`test-ext4-large-dir-roundtrip` exercise a depth-2 large_dir tree through
QEMU, Linux 6.12 handoffs and clean remounts. The `large_dir` gates are
wired into `test-all` and `release-check`; `make bench-ext4-large-dir`
records host 10k/100k timings with `tools/ext4dirbench`.

`make test-ext4-orphan-unit` runs the orphan-file format, mount, pin,
truncate, exhaustion, corruption, crash-cut, replay and ext4vol host tests.
`make test-ext4-orphan-fixtures` checks the pinned `orphan-clean`,
`orphan-dirty`, `orphan-classic` and `orphan-small` images independently.
`make test-ext4-orphan-mutations` exports GoOS clean and crash-cut images and
checks them with pinned `e2fsck` and `debugfs`. `make test-ext4-orphan-vm`
boots real orphan_file partitions and checks the results. `make
test-ext4-orphan-roundtrip` runs GoOS, Linux 6.12 and GoOS with independent
clean handoff inspection. These targets are wired into `test-all` and
`release-check`.

`make test-ext4-uninit-unit` runs the CRC16 profile, descriptor vector,
group-flag and bitmap, first-use allocation, stale inode, journal mode,
rollback and crash-cut host tests. `make test-ext4-uninit-fixtures` checks
the pinned `uninit-32`, `uninit-wide`, `uninit-control`, `uninit-orphan`
and `uninit-seed` images. `make test-ext4-uninit-mutations` exports clean
and crash-cut images and checks them with pinned `e2fsck` and `debugfs`.
`make test-ext4-uninit-vm` boots real GDT_CSUM partitions, triggers first
use and validates the clean extracted images. `make
test-ext4-uninit-roundtrip` runs Linux 6.12, GoOS, Linux and GoOS again,
then preserves a raw dirty cut and recovers it. These targets are wired
into `test-all` and `release-check`.

`make test-ext4-sparse-super2-unit` runs the sparse_super2 placement,
slot-validation, allocation, backup-policy, rollback and crash-cut host
tests. `make test-ext4-sparse-super2-fixtures` checks the pinned zero-,
one- and two-backup, non-classic backup, both-bits, non-sparse, flex and
orphan_file combination images independently. `make
test-ext4-sparse-super2-mutations` exports clean and crash-cut images and
checks them with pinned e2fsck and debugfs, including explicit backup
recovery and negative controls. `make test-ext4-sparse-super2-vm` boots
real GoOS mutations on both checksum profiles, and `make
test-ext4-sparse-super2-roundtrip` runs the Linux 6.12 to GoOS to Linux to
GoOS handoff and dirty recovery. These targets are wired into `test-all`
and `release-check`.
