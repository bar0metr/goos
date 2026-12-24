#!/bin/sh
# Runs inside the pinned Alpine container (see make-orphan-fixtures.sh).
# Builds the four raw orphan_file fixture bases with pinned e2fsprogs 1.47.2.
# The Linux 6.12 guest adds the orphan state; this stage alone only formats
# explicit profiles and checked sentinel trees. Standard output is a tar.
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
export E2FSPROGS_FAKE_TIME=1767225600 # 2026-01-01 00:00:00 UTC
STAMP=202601010000.00
FULL=has_journal,ext_attr,resize_inode,dir_index,filetype,extent,flex_bg,sparse_super,large_file,huge_file,dir_nlink,extra_isize,metadata_csum,64bit
out=/out
mkdir -p "$out"

# One small tree, identical in every fixture. Its bytes are independent of
# the filesystem under test and are verified by the fixture checker.
for name in orphan-clean orphan-dirty orphan-classic orphan-small; do
	mkdir -p "/src/$name/dir"
	printf 'linked sentinel\n' >"/src/$name/keep.txt"
	printf 'child sentinel\n' >"/src/$name/dir/child.txt"
	printf 'sibling payload 0123456789abcdef\n' >"/src/$name/sibling.txt"
	find "/src/$name" -exec touch -h -t "$STAMP" {} +
done

# build NAME UUID SEED EXTRA ORPHAN_SIZE
# EXTRA is empty for the classic control; ORPHAN_SIZE is empty there too.
build() {
	name=$1 uuid=$2 seed=$3 extra=$4 orphan=$5
	opts=$FULL
	[ -z "$extra" ] || opts="$opts,$extra"
	extopts="lazy_itable_init=0,lazy_journal_init=0,hash_seed=$seed,root_owner=0:0"
	[ -z "$orphan" ] || extopts="$extopts,orphan_file_size=$orphan"
	mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 4096 \
		-O "none,$opts" -U "$uuid" -L "$name" -J size=4 \
		-E "$extopts" -d "/src/$name" "/out/$name-base.img" 16384
	e2fsck -fn "/out/$name-base.img" >"/out/$name-base.fsck" 2>&1
}

build orphan-clean 6f6f7367-6578-7434-0000-000000000021 6f6f7367-6578-7434-0000-0000000000d1 orphan_file 4
build orphan-dirty 6f6f7367-6578-7434-0000-000000000022 6f6f7367-6578-7434-0000-0000000000d2 orphan_file 4
build orphan-classic 6f6f7367-6578-7434-0000-000000000023 6f6f7367-6578-7434-0000-0000000000d3 "" ""
build orphan-small 6f6f7367-6578-7434-0000-000000000024 6f6f7367-6578-7434-0000-0000000000d4 orphan_file 1

{
	printf 'e2fsprogs: '
	mke2fs -V 2>&1 | head -1
	printf 'features-common: %s\n' "$FULL"
	printf 'blocksize: 4096 blocks: 16384 blocks-per-group: 4096 inodes: 4096 inode-size: 256 journal-mib: 4\n'
	printf 'uuid-clean: 6f6f7367-6578-7434-0000-000000000021\n'
	printf 'uuid-dirty: 6f6f7367-6578-7434-0000-000000000022\n'
	printf 'uuid-classic: 6f6f7367-6578-7434-0000-000000000023\n'
	printf 'uuid-small: 6f6f7367-6578-7434-0000-000000000024\n'
	printf 'features-clean: orphan_file,orphan_file_size=4\n'
	printf 'features-dirty: orphan_file,orphan_file_size=4\n'
	printf 'features-classic: no orphan_file\n'
	printf 'features-small: orphan_file,orphan_file_size=1\n'
} >"$out/build-info.txt"

tar -C "$out" -cf - .
