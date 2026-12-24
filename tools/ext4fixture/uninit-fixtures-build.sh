#!/bin/sh
# Runs inside the pinned Alpine container (see make-uninit-fixtures.sh).
# Builds M8b GDT_CSUM-only, metadata_csum control, combined orphan_file and
# stored-seed fixtures with pinned e2fsprogs 1.47.2. All images use an
# explicit feature list, fixed UUID/hash seed/time and lazy inode tables so
# they contain real BLOCK_UNINIT/INODE_UNINIT groups without an e2fsck repair
# pass that could clear those flags. Standard output is a tar on stdout.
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
out=/out
mkdir -p "$out"

# A small tree shared by every image. It deliberately leaves most groups with
# no allocated data, so flex_bg packing plus the 30000-block/4096-block-group
# geometry produces real BLOCK_UNINIT groups and a partial last group.
mkdir -p /src/uninit/dir/sub
printf 'uninit sentinel\n' >/src/uninit/keep.txt
printf 'child sentinel\n' >/src/uninit/dir/child.txt
printf 'nested payload\n' >/src/uninit/dir/sub/leaf.txt
i=0
while [ "$i" -lt 8 ]; do
	printf 'small file %d\n' "$i" >"/src/uninit/file-$i.txt"
	i=$((i + 1))
done
find /src/uninit -exec touch -h -t "$STAMP" {} +

BASE=has_journal,ext_attr,resize_inode,dir_index,filetype,extent,flex_bg,sparse_super,large_file,huge_file,dir_nlink,extra_isize
BLOCKS=30000
GROUPS=8

# build NAME UUID SEED FEATURES DESC_SIZE ORPHAN_SIZE
build() {
	name=$1 uuid=$2 seed=$3 features=$4 desc_size=$5 orphan=$6
	opts=$BASE,$features
	ext="lazy_itable_init=1,lazy_journal_init=0,hash_seed=$seed,root_owner=0:0"
	# mke2fs 1.47.2 rejects desc_size unless -O 64bit is present. The
	# default 32-byte descriptor needs no desc_size option; only the wide
	# (64bit) fixtures pass an explicit power-of-two size > 32.
	if [ "$desc_size" -gt 32 ]; then
		ext="$ext,desc_size=$desc_size"
	fi
	[ -z "$orphan" ] || ext="$ext,orphan_file_size=$orphan"
	img="$out/$name.img"
	rm -f "$img"
	cmd="mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 8192 -O none,$opts -U $uuid -L $name -J size=4 -E $ext -d /src/uninit $img $BLOCKS"
	printf '%s\t%s\n' "$name" "$cmd" >>"$out/uninit-commands.txt"
	mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 8192 \
		-O "none,$opts" -U "$uuid" -L "$name" -J size=4 \
		-E "$ext" -d /src/uninit "$img" "$BLOCKS"
	e2fsck -fn "$img" >"$out/$name.fsck" 2>&1
	dumpe2fs -h "$img" >"$out/$name.dumpe2fs" 2>/dev/null
	dumpe2fs "$img" >"$out/$name.groups.dumpe2fs" 2>/dev/null
	gzip -9n <"$img" >"$out/$name.img.gz"
	rm -f "$img"
}

# Geometry: 4096-byte blocks, 8 groups (last group 1328 blocks), 8192 inodes,
# 1024 inodes/group, 256-byte inodes, 4 MiB journal.
build uninit-32      6f6f7367-6578-7434-0000-000000000031 6f6f7367-6578-7434-0000-0000000000e1 uninit_bg 32 ""
build uninit-wide    6f6f7367-6578-7434-0000-000000000032 6f6f7367-6578-7434-0000-0000000000e2 uninit_bg,64bit 128 ""
build uninit-control 6f6f7367-6578-7434-0000-000000000033 6f6f7367-6578-7434-0000-0000000000e3 metadata_csum,64bit 128 ""
build uninit-orphan  6f6f7367-6578-7434-0000-000000000034 6f6f7367-6578-7434-0000-0000000000e4 uninit_bg,orphan_file,64bit 64 4
build uninit-seed    6f6f7367-6578-7434-0000-000000000035 6f6f7367-6578-7434-0000-0000000000e5 metadata_csum,metadata_csum_seed,64bit 64 ""

u16_at() {
	dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d ' \n'
}
u32_at() {
	dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'
}

# Raw descriptor facts for the independent checker and for the provenance
# record. The images are gzip-recompressed after this, but the raw facts are
# unchanged by gzip.
for spec in \
	"uninit-32 32 6f6f7367-6578-7434-0000-000000000031" \
	"uninit-wide 128 6f6f7367-6578-7434-0000-000000000032" \
	"uninit-control 128 6f6f7367-6578-7434-0000-000000000033" \
	"uninit-orphan 64 6f6f7367-6578-7434-0000-000000000034" \
	"uninit-seed 64 6f6f7367-6578-7434-0000-000000000035"; do
	set -- $spec
	name=$1 desc=$2 uuid=$3
	gzip -dc "$out/$name.img.gz" >"$out/$name.raw.img"
	g=0
	while [ "$g" -lt "$GROUPS" ]; do
		off=$((4096 + g * desc))
		printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
			"$name" "$g" "$(u16_at "$out/$name.raw.img" $((off + 0x12)))" \
			"$(u16_at "$out/$name.raw.img" $((off + 0xC)))" \
			"$(u16_at "$out/$name.raw.img" $((off + 0xE)))" \
			"$(u16_at "$out/$name.raw.img" $((off + 0x10)))" \
			"$(u16_at "$out/$name.raw.img" $((off + 0x1C)))" \
			"$(u16_at "$out/$name.raw.img" $((off + 0x1E)))"
		g=$((g + 1))
	done
	rm -f "$out/$name.raw.img"
done >"$out/uninit-fixtures.tsv"

{
	printf 'tool: '
	mke2fs -V 2>&1 | head -1
	printf 'e2fsck: '
	e2fsck -V 2>&1 | head -1
	printf 'alpine: '
	cat /etc/alpine-release
	printf 'alpine-image: alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8\n'
	printf 'linux-format-pin: v6.12 adc218676eef25575469234709c2d87185ca223a\n'
	printf 'e2fsprogs-format-pin: v1.47.2 c3cce4a07efefc62bc7fc57a678cb870af27d0f2\n'
	printf 'geometry: 4096-byte blocks, blocks=%s, blocks-per-group=4096, groups=%s, inodes=8192, inode-size=256, journal=4 MiB\n' "$BLOCKS" "$GROUPS"
	printf 'generation: lazy_itable_init=1,lazy_journal_init=0, hash_seed fixed, E2FSPROGS_FAKE_TIME=1767225600, gzip -9n\n'
	printf 'reproducibility: fixed UUID/seed/time/geometry; mke2fs -d copies container source ctime into inode fields, so raw bytes may differ between builds; SHA256SUMS pins the committed images\n'
	while IFS="$(printf '\t')" read -r name command; do
		printf 'generation-command %s: %s\n' "$name" "$command"
	done <"$out/uninit-commands.txt"
	printf 'features-base: %s\n' "$BASE"
	printf 'journal: internal 4 MiB; initial journal features (none) in every image, recorded in each dumpe2fs header\n'
	printf 'uninit-32: uuid=6f6f7367-6578-7434-0000-000000000031 features=uninit_bg descriptor-size=32\n'
	printf 'uninit-wide: uuid=6f6f7367-6578-7434-0000-000000000032 features=uninit_bg,64bit descriptor-size=128\n'
	printf 'uninit-control: uuid=6f6f7367-6578-7434-0000-000000000033 features=metadata_csum,64bit descriptor-size=128\n'
	printf 'uninit-orphan: uuid=6f6f7367-6578-7434-0000-000000000034 features=uninit_bg,orphan_file,64bit descriptor-size=64 orphan-file-size=4\n'
	printf 'uninit-seed: uuid=6f6f7367-6578-7434-0000-000000000035 features=metadata_csum,metadata_csum_seed,64bit descriptor-size=64\n'
	for name in uninit-32 uninit-wide uninit-control uninit-orphan uninit-seed; do
		printf '%s.img.gz sha256: %s\n' "$name" "$(sha256sum "$out/$name.img.gz" | cut -d" " -f1)"
	done
} >"$out/uninit-fixtures.txt"

tar -C "$out" -cf - .
