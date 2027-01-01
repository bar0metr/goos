#!/bin/sh
# M8d pinned fixture/interoperability corpus check.
#
# 1. Verifies the committed Linux/e2fsprogs-built testdata checksums and
#    the existing signed hash/deep fixture corpus with pinned e2fsprogs.
# 2. Builds fresh explicit-feature large_dir and unsigned-hash fixtures
#    inside the pinned Alpine e2fsprogs 1.47.2 image (mke2fs with an
#    explicit -O none,<features> list, e2fsck -fyD index rebuild, e2fsck
#    -fn clean, debugfs htree_dump/dx_hash, dumpe2fs feature echo) for
#    unsigned legacy, half_md4 and tea hash algorithms with high-byte names
#    and records their SHA-256 in the gate log.
#    records their SHA-256 in the gate log. No distribution defaults or
#    existing committed bytes are silently replaced.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
for tool in docker gzip tar shasum; do
	command -v "$tool" >/dev/null || { echo "check-large-dir-fixture: missing $tool; gate cannot be skipped" >&2; exit 1; }
done
dest=$repo/userspace/ext4/testdata
(cd "$dest" && shasum -a 256 -c SHA256SUMS >/dev/null) || {
	echo "check-large-dir-fixture: testdata SHA256SUMS mismatch" >&2
	exit 1
}
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-large-dir-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT
for name in canonical legacy hash-tea hash-legacy many; do
	gzip -dc "$dest/$name.img.gz" >"$work/$name.img"
done
cp "$dest/manifest.tsv" "$dest/hash.manifest.tsv" "$dest/many.manifest.tsv" "$work/"
tar -C "$work" -cf - . | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" sh -c '
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { echo "apk add e2fsprogs failed 3 times:" >&2; cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2; exit 1; }
mkdir /w && cd /w && tar xf -
clean() {
	if ! e2fsck -fn "$1" >"$1.fsck" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1.fsck"; then
		echo "e2fsck -fn reported problems in $1:" >&2; cat "$1.fsck" >&2; exit 1
	fi
}
control() {
	img=$1 keyword=$2
	clean "$img"
	dumpe2fs -h "$img" >/dev/null 2>&1
	dumpe2fs -h "$img" 2>/dev/null | grep -q "$keyword" || {
		echo "$img: feature/property $keyword missing" >&2; exit 1; }
}
# Existing pinned corpus: signed TEA, signed legacy and half_md4 with
# metadata_csum, GDT_CSUM legacy and 10k names.
control canonical.img "metadata_csum"
control legacy.img "uninit_bg"
control hash-tea.img "Default directory hash:   tea"
control hash-legacy.img "Default directory hash:   legacy"
control many.img "Default directory hash:   half_md4"
debugfs -R "htree_dump /big" canonical.img >canonical.htree 2>/dev/null
grep -qi "hash" canonical.htree || { echo "canonical /big htree_dump lacked hash tree" >&2; exit 1; }
debugfs -R "htree_dump /many" many.img >many.htree 2>/dev/null
grep -qi "hash" many.htree || { echo "many /many htree_dump lacked hash tree" >&2; exit 1; }
dx=$(debugfs -R "dx_hash -h tea -s 6f6f7367-6578-7434-0000-0000000000aa name-7" hash-tea.img 2>/dev/null | tr -d "\r")
printf "%s\n" "$dx" | grep -Eq "[0-9a-fA-F]" || {
	echo "debugfs dx_hash produced no hash for the pinned tea fixture" >&2; exit 1; }

# Fresh pinned large_dir fixture with explicit features and index rebuild.
mkdir -p /src/names
i=0
while [ $i -lt 800 ]; do
	printf "name-%d\n" "$i" >"/src/names/name-$i"
	i=$((i+1))
done
mkdir -p /src/unsigned/unsigned
i=0
while [ $i -lt 300 ]; do
	name=$(printf "h\351\377-%d" "$i")
	printf "high %d\n" "$i" >"/src/unsigned/unsigned/$name"
	i=$((i+1))
done
features=has_journal,ext_attr,resize_inode,dir_index,filetype,extent,flex_bg,sparse_super,large_file,huge_file,dir_nlink,extra_isize,metadata_csum,64bit,large_dir
mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 4096 \
	-O "none,$features" -U 6f6f7367-6578-7434-0000-0000000000bb \
	-L ld-fresh -J size=4 \
	-E lazy_itable_init=0,lazy_journal_init=0,root_owner=0:0 \
	-d /src /tmp/large-dir-fresh.img 8192
e2fsck -fyD /tmp/large-dir-fresh.img >/dev/null 2>&1 || [ $? -le 1 ]
clean /tmp/large-dir-fresh.img
dumpe2fs -h /tmp/large-dir-fresh.img 2>/dev/null | grep -q "large_dir" || {
	echo "fresh large_dir fixture lost its feature" >&2; exit 1; }
debugfs -R "htree_dump /names" /tmp/large-dir-fresh.img >/tmp/fresh.htree 2>/dev/null
grep -qi "hash" /tmp/fresh.htree || { echo "fresh large_dir tree not indexed" >&2; exit 1; }
sha256sum /tmp/large-dir-fresh.img

# Fresh pinned unsigned-hash fixtures for all three supported hash
# algorithms, built over names carrying bytes above 0x7f so signed and
# unsigned hashes differ: mke2fs -d, unsigned directory flag, optional
# hash algorithm selection, then e2fsck -fyD rebuilds the index with the
# unsigned hash and e2fsck -fn must accept it. dumpe2fs must echo
# unsigned_directory_hash and the selected algorithm.
base=has_journal,ext_attr,resize_inode,dir_index,filetype,extent,flex_bg,sparse_super,large_file,huge_file,dir_nlink,extra_isize,metadata_csum,64bit
for alg in legacy half_md4 tea; do
	img=/tmp/unsigned-$alg.img
	mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 2048 \
		-O "none,$base" -U 6f6f7367-6578-7434-0000-0000000000bc \
		-L ld-unsigned -J size=4 \
		-E lazy_itable_init=0,lazy_journal_init=0,root_owner=0:0 \
		-d /src/unsigned "$img" 4096
	debugfs -w -R "ssv flags 2" "$img" >/dev/null 2>&1 || {
		echo "debugfs could not set unsigned_directory_hash ($alg)" >&2; exit 1; }
	case "$alg" in
		legacy|tea)
			tune2fs -E hash_alg="$alg" "$img" >/dev/null 2>&1 || {
				echo "tune2fs could not select hash_alg=$alg" >&2; exit 1; }
			;;
	esac
	e2fsck -fyD "$img" >/dev/null 2>&1 || [ $? -le 1 ]
	clean "$img"
	dumpe2fs -h "$img" 2>/dev/null | grep -q "unsigned_directory_hash" || {
		echo "fresh unsigned ($alg) fixture lacks unsigned_directory_hash" >&2; exit 1; }
	dumpe2fs -h "$img" 2>/dev/null | grep -q "Default directory hash:   $alg" || {
		echo "fresh unsigned ($alg) fixture has wrong default hash" >&2; exit 1; }
	debugfs -R "htree_dump /unsigned" "$img" >/tmp/unsigned.htree 2>/dev/null
	grep -qi "hash" /tmp/unsigned.htree || {
		echo "fresh unsigned ($alg) /unsigned is not indexed" >&2; exit 1; }
	sha256sum "$img"
done
echo "fresh pinned large_dir and unsigned legacy/half_md4/tea fixtures pass e2fsck/debugfs"
'
echo "PASS check-large-dir-fixtures (pinned testdata sums, existing hash corpus, fresh large_dir/unsigned fixtures)"
