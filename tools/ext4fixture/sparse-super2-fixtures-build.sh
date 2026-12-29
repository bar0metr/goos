#!/bin/sh
# Runs inside the pinned Alpine container (see make-sparse-super2-fixtures.sh).
# Builds the M8c sparse_super2 fixtures with pinned e2fsprogs 1.47.2.
# Existing sparse-super2/sparse-super2-gdt and the classic controls are
# reused untouched; only the sparse2-* and nonsparse-* images are produced.
# Every image is checked with e2fsck -fn and its raw geometry is asserted
# before gzip. Standard output is a tar on stdout.
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || {
		echo "apk add e2fsprogs e2fsprogs-extra failed 3 times:" >&2
		cat /tmp/apk.log >&2
		exit 1
	}
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || {
	echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2
	exit 1
}
e2fsck -V 2>&1 | grep -q "^e2fsck 1.47.2 " || {
	echo "unexpected e2fsck: $(e2fsck -V 2>&1 | head -1)" >&2
	exit 1
}
debugfs -V 2>&1 | grep -q "^debugfs 1.47.2 " || {
	echo "unexpected debugfs: $(debugfs -V 2>&1 | head -1)" >&2
	exit 1
}
export E2FSPROGS_FAKE_TIME=1767225600 # 2026-01-01 00:00:00 UTC
STAMP=202601010000.00
out=/out
mkdir -p "$out" /src/sparse/dir
printf 'control sentinel\n' >/src/sparse/keep.txt
printf 'control child\n' >/src/sparse/dir/child.txt
find /src/sparse -exec touch -h -t "$STAMP" {} +

u16_at() {
	dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d ' \n'
}
u32_at() {
	dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'
}

CSUM_BASE=has_journal,ext_attr,dir_index,filetype,extent,flex_bg,large_file,huge_file,dir_nlink,extra_isize,metadata_csum,64bit
GDT_BASE=has_journal,ext_attr,dir_index,filetype,extent,flex_bg,large_file,huge_file,dir_nlink,extra_isize,uninit_bg

# Geometry decision table (4096-byte blocks, first_data_block=0):
# name              profile blocks bpg  groups desc inodes slots   rsv  extra ext-options
# sparse2-single    csum     4000  4096  1     64   512   {0,0}   0    -
# sparse2-pair      csum     3900  2048  2     64   1024  {0,1}   0    num_backup_sb=1
# sparse2-zero      csum     7500  2048  4     64   1024  {0,0}   0    num_backup_sb=0,packed_meta_blocks
# sparse2-zero-gdt  gdt      7500  2048  4     32   1024  {0,0}   0    num_backup_sb=0,packed_meta_blocks
# sparse2-one       csum     4700  1024  5     64   1024  {0,1}   0    num_backup_sb=1
# sparse2-one-gdt   gdt      4700  1024  5     32   1024  {0,1}   0    num_backup_sb=1
# sparse2-two-diff  csum    10856  1024  11    64   1024  {1,10}  0    -
# sparse2-two-diff-gdt gdt  10856  1024  11    32   1024  {1,10}  0    -
# sparse2-both      csum    11300  2048  6     64   2048  {1,5}   3    resize=400000
# sparse2-both-gdt  gdt     11300  2048  6     32   2048  {1,5}   3    resize=800000
# nonsparse         csum     7300  2048  4     64   1024  {0,0}   0    -
# nonsparse-gdt     gdt      7300  2048  4     32   1024  {0,0}   0    -
# sparse2-flex      csum     3996  512   8     64   8192  {1,7}   0    -
# sparse2-orphan    gdt      7300  2048  4     64   2048  {1,3}   0    orphan_file_size=4

build() {
	name=$1 uuid=$2 seed=$3 features=$4 desc=$5 bpg=$6 blocks=$7 inodes=$8 extra=$9
	want_groups=${10} want_s0=${11} want_s1=${12} want_rsv=${13}
	ext="lazy_itable_init=1,lazy_journal_init=0,hash_seed=$seed,root_owner=0:0"
	if [ "$desc" -gt 32 ]; then
		ext="$ext,desc_size=$desc"
	fi
	[ -z "$extra" ] || ext="$ext,$extra"
	img="$out/$name.img"
	rm -f "$img"
	cmd="mke2fs -q -F -t ext4 -b 4096 -g $bpg -I 256 -N $inodes -O none,$features -U $uuid -L $name -J size=4 -E $ext -d /src/sparse $name.img $blocks"
	printf '%s\t%s\n' "$name" "$cmd" >>"$out/sparse-super2-commands.txt"
	mke2fs -q -F -t ext4 -b 4096 -g "$bpg" -I 256 -N "$inodes" \
		-O "none,$features" -U "$uuid" -L "$name" -J size=4 \
		-E "$ext" -d /src/sparse "$img" "$blocks"
	rc=0
	e2fsck -fn "$img" >"$out/$name.fsck" 2>&1 || rc=$?
	if [ "$rc" -ne 0 ] ||
		grep -qv -e '^e2fsck ' -e '^Pass [1-5]:' -e ': [0-9]*/[0-9]* files' "$out/$name.fsck"; then
		echo "e2fsck -fn reported problems in $name (exit $rc):" >&2
		cat "$out/$name.fsck" >&2
		exit 1
	fi
	dumpe2fs -h "$img" >"$out/$name.dumpe2fs" 2>/dev/null
	dumpe2fs "$img" >"$out/$name.groups.dumpe2fs" 2>/dev/null
	gzip -9n <"$img" >"$out/$name.img.gz"
	rm -f "$img"
	# The raw geometry is asserted before the image is accepted. A mismatch
	# means the pinned mke2fs did not produce the layout this gate declares.
	gzip -dc "$out/$name.img.gz" >"$out/$name.raw"
	got_blocks=$(u32_at "$out/$name.raw" $((1024 + 0x04)))
	got_bpg=$(u32_at "$out/$name.raw" $((1024 + 0x20)))
	raw_desc=$(u16_at "$out/$name.raw" $((1024 + 0xFE)))
	got_s0=$(u32_at "$out/$name.raw" $((1024 + 0x24C)))
	got_s1=$(u32_at "$out/$name.raw" $((1024 + 0x250)))
	got_rsv=$(u16_at "$out/$name.raw" $((1024 + 0xCE)))
	got_groups=$(( (got_blocks + got_bpg - 1) / got_bpg ))
	if [ "$raw_desc" = 0 ]; then eff_desc=32; else eff_desc=$raw_desc; fi
	rm -f "$out/$name.raw"
	if [ "$got_blocks" != "$blocks" ] || [ "$got_bpg" != "$bpg" ] ||
		[ "$got_groups" != "$want_groups" ] || [ "$eff_desc" != "$desc" ] ||
		[ "$got_s0" != "$want_s0" ] || [ "$got_s1" != "$want_s1" ] ||
		[ "$got_rsv" != "$want_rsv" ]; then
		echo "sparse2 geometry mismatch for $name: blocks=$got_blocks(bpf $blocks) bpg=$got_bpg groups=$got_groups(want $want_groups) desc=$eff_desc(want $desc) slots=$got_s0,$got_s1(want $want_s0,$want_s1) rsv=$got_rsv(want $want_rsv)" >&2
		exit 1
	fi
}

# --- new sparse_super2 fixtures ---
build sparse2-single 6f6f7367-6578-7434-0000-000000000051 6f6f7367-6578-7434-0000-000000000101 "$CSUM_BASE,sparse_super2" 64 4096 4000 512 "" 1 0 0 0
build sparse2-pair 6f6f7367-6578-7434-0000-000000000052 6f6f7367-6578-7434-0000-000000000102 "$CSUM_BASE,sparse_super2" 64 2048 3900 1024 "num_backup_sb=1" 2 0 1 0
build sparse2-zero 6f6f7367-6578-7434-0000-000000000053 6f6f7367-6578-7434-0000-000000000103 "$CSUM_BASE,sparse_super2" 64 2048 7500 1024 "num_backup_sb=0,packed_meta_blocks" 4 0 0 0
build sparse2-zero-gdt 6f6f7367-6578-7434-0000-000000000054 6f6f7367-6578-7434-0000-000000000104 "$GDT_BASE,sparse_super2" 32 2048 7500 1024 "num_backup_sb=0,packed_meta_blocks" 4 0 0 0
build sparse2-one 6f6f7367-6578-7434-0000-000000000055 6f6f7367-6578-7434-0000-000000000105 "$CSUM_BASE,sparse_super2" 64 1024 4700 1024 "num_backup_sb=1" 5 0 1 0
build sparse2-one-gdt 6f6f7367-6578-7434-0000-000000000056 6f6f7367-6578-7434-0000-000000000106 "$GDT_BASE,sparse_super2" 32 1024 4700 1024 "num_backup_sb=1" 5 0 1 0
build sparse2-two-diff 6f6f7367-6578-7434-0000-000000000057 6f6f7367-6578-7434-0000-000000000107 "$CSUM_BASE,sparse_super2" 64 1024 10856 1024 "" 11 1 10 0
build sparse2-two-diff-gdt 6f6f7367-6578-7434-0000-000000000058 6f6f7367-6578-7434-0000-000000000108 "$GDT_BASE,sparse_super2" 32 1024 10856 1024 "" 11 1 10 0
build sparse2-both 6f6f7367-6578-7434-0000-000000000059 6f6f7367-6578-7434-0000-000000000109 "$CSUM_BASE,sparse_super,sparse_super2,resize_inode" 64 2048 11300 2048 "resize=400000" 6 1 5 3
build sparse2-both-gdt 6f6f7367-6578-7434-0000-00000000005a 6f6f7367-6578-7434-0000-00000000010a "$GDT_BASE,sparse_super,sparse_super2,resize_inode" 32 2048 11300 2048 "resize=800000" 6 1 5 3
build nonsparse 6f6f7367-6578-7434-0000-00000000005b 6f6f7367-6578-7434-0000-00000000010b "$CSUM_BASE" 64 2048 7300 1024 "" 4 0 0 0
build nonsparse-gdt 6f6f7367-6578-7434-0000-00000000005c 6f6f7367-6578-7434-0000-00000000010c "$GDT_BASE" 32 2048 7300 1024 "" 4 0 0 0
build sparse2-flex 6f6f7367-6578-7434-0000-00000000005d 6f6f7367-6578-7434-0000-00000000010d "$CSUM_BASE,sparse_super2" 64 512 3996 8192 "" 8 1 7 0
build sparse2-orphan 6f6f7367-6578-7434-0000-00000000005e 6f6f7367-6578-7434-0000-00000000010e "$GDT_BASE,orphan_file,64bit,sparse_super2" 64 2048 7300 2048 "orphan_file_size=4" 4 1 3 0

{
	printf 'tool: '
	mke2fs -V 2>&1 | head -1
	printf 'e2fsck: '
	e2fsck -V 2>&1 | head -1
	printf 'debugfs: '
	debugfs -V 2>&1 | head -1
	printf 'alpine: '
	cat /etc/alpine-release
	printf 'alpine-image: alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8\n'
	printf 'linux-format-pin: v6.12 adc218676eef25575469234709c2d87185ca223a\n'
	printf 'e2fsprogs-format-pin: v1.47.2 c3cce4a07efefc62bc7fc57a678cb870af27d0f2\n'
	printf 'generation: 4096-byte blocks, first_data_block=0, inode-size=256, journal=4 MiB (-J size=4), lazy_itable_init=1, lazy_journal_init=0, fixed UUID/hash_seed, E2FSPROGS_FAKE_TIME=1767225600, gzip -9n\n'
	printf 'reproducibility: fixed UUID/seed/time/geometry/features; mke2fs -d copies the container source ctime into inode fields, so raw bytes may differ between rebuilds; SHA256SUMS pins the committed images\n'
} >"$out/sparse-super2-versions.txt"

tar -C "$out" -cf - .
