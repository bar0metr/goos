#!/bin/sh
# Runs inside the pinned Alpine container (see make-uninit-control-fixtures.sh).
# Builds read-only sparse_super2 placement controls and a writable non-flex_bg
# GDT_CSUM control without rebuilding the five primary M8b images.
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
export E2FSPROGS_FAKE_TIME=1767225600
STAMP=202601010000.00
out=/out
mkdir -p "$out" /src/control/dir
printf 'control sentinel\n' >/src/control/keep.txt
printf 'control child\n' >/src/control/dir/child.txt
find /src/control -exec touch -h -t "$STAMP" {} +

BLOCKS=30000
GROUPS=8
build() {
	name=$1 uuid=$2 seed=$3 features=$4 desc_size=$5
	opts=$features
	ext="lazy_itable_init=1,lazy_journal_init=0,hash_seed=$seed,root_owner=0:0"
	if [ "$desc_size" != 0 ]; then
		ext="$ext,desc_size=$desc_size"
	fi
	img="$out/$name.img"
	cmd="mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 8192 -O none,$opts -U $uuid -L $name -J size=4 -E $ext -d /src/control $img $BLOCKS"
	printf '%s\t%s\n' "$name" "$cmd" >>"$out/uninit-control-commands.txt"
	mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 8192 \
		-O "none,$opts" -U "$uuid" -L "$name" -J size=4 \
		-E "$ext" -d /src/control "$img" "$BLOCKS"
	e2fsck -fn "$img" >"$out/$name.fsck" 2>&1
	dumpe2fs -h "$img" >"$out/$name.dumpe2fs" 2>/dev/null
	dumpe2fs "$img" >"$out/$name.groups.dumpe2fs" 2>/dev/null
	gzip -9n <"$img" >"$out/$name.img.gz"
	rm -f "$img"
}

build sparse-super2 \
	6f6f7367-6578-7434-0000-000000000041 \
	6f6f7367-6578-7434-0000-0000000000f1 \
	has_journal,ext_attr,dir_index,filetype,extent,flex_bg,sparse_super2,large_file,huge_file,dir_nlink,extra_isize,metadata_csum,64bit 64
build sparse-super2-gdt \
	6f6f7367-6578-7434-0000-000000000042 \
	6f6f7367-6578-7434-0000-0000000000f2 \
	has_journal,ext_attr,dir_index,filetype,extent,flex_bg,sparse_super2,large_file,huge_file,dir_nlink,extra_isize,uninit_bg 0
build uninit-nonflex \
	6f6f7367-6578-7434-0000-000000000043 \
	6f6f7367-6578-7434-0000-0000000000f3 \
	has_journal,ext_attr,resize_inode,dir_index,filetype,extent,sparse_super,large_file,huge_file,uninit_bg,dir_nlink,extra_isize 0

u16_at() {
	dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d ' \n'
}
for spec in \
	"sparse-super2 64" \
	"sparse-super2-gdt 32" \
	"uninit-nonflex 32"; do
	set -- $spec
	name=$1 desc=$2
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
done >"$out/uninit-control-fixtures.tsv"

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
	done <"$out/uninit-control-commands.txt"
	printf 'journal: internal 4 MiB; initial journal features (none) in every image, recorded in each dumpe2fs header\n'
	printf 'sparse-super2: uuid=6f6f7367-6578-7434-0000-000000000041 features=sparse_super2,metadata_csum,64bit descriptor-size=64 backup-groups=1,7\n'
	printf 'sparse-super2-gdt: uuid=6f6f7367-6578-7434-0000-000000000042 features=sparse_super2,uninit_bg descriptor-size=32 backup-groups=1,7\n'
	printf 'uninit-nonflex: uuid=6f6f7367-6578-7434-0000-000000000043 features=uninit_bg,sparse_super no-flex_bg descriptor-size=32\n'
	for name in sparse-super2 sparse-super2-gdt uninit-nonflex; do
		printf '%s.img.gz sha256: %s\n' "$name" "$(sha256sum "$out/$name.img.gz" | cut -d" " -f1)"
	done
} >"$out/uninit-control-fixtures.txt"

tar -C "$out" -cf - .
