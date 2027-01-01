#!/bin/sh
# Writes fresh empty writable-profile ext4 images for tools/ext4dirbench:
#   OUT/empty-10k.img  64 MiB,  12000 inodes
#   OUT/empty-100k.img 128 MiB, 110000 inodes
# Explicit feature list, pinned Alpine e2fsprogs 1.47.2, no large_dir and
# no distribution defaults. The images come back gzipped on stdout so the
# script does not depend on a bind mount of the checkout.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
out=${1:?output directory required}
command -v docker >/dev/null || { echo "make-large-dir-bench-volumes: docker not found" >&2; exit 1; }
mkdir -p "$out"
out=$(cd "$out" && pwd)
tar_gz=$out/.large-dir-bench.tar.gz
docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" sh -s >"$tar_gz" <<'EOF'
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | head -1 | grep -q '^mke2fs 1.47.2 ' || { echo 'unexpected e2fsprogs' >&2; exit 1; }
FULL=has_journal,ext_attr,resize_inode,dir_index,filetype,extent,flex_bg,sparse_super,large_file,huge_file,dir_nlink,extra_isize,metadata_csum,64bit
mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 12000 \
	-O "none,$FULL" -L goos-ld10k -J size=16 \
	-E lazy_itable_init=0,lazy_journal_init=0,root_owner=0:0 \
	/tmp/empty-10k.img 16384
mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 110000 \
	-O "none,$FULL" -L goos-ld100k -J size=16 \
	-E lazy_itable_init=0,lazy_journal_init=0,root_owner=0:0 \
	/tmp/empty-100k.img 32768
e2fsck -fn /tmp/empty-10k.img >/dev/null
e2fsck -fn /tmp/empty-100k.img >/dev/null
mkdir -p /tmp/out
gzip -1c /tmp/empty-10k.img >/tmp/out/empty-10k.img.gz
gzip -1c /tmp/empty-100k.img >/tmp/out/empty-100k.img.gz
tar -C /tmp/out -cf - empty-10k.img.gz empty-100k.img.gz
EOF
tar -C "$out" -xzf "$tar_gz"
rm -f "$tar_gz"
gzip -df "$out/empty-10k.img.gz" "$out/empty-100k.img.gz"
echo "bench volumes: $out/empty-10k.img $out/empty-100k.img"
