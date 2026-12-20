#!/bin/sh
# Independent check of the ext4 partitions tests/boot/ext4-xattr.sh copied
# out after the guest's clean unmount, with the pinned e2fsprogs 1.47.2
# container. debugfs observes attributes, contents, block headers and free
# counts independently of the GoOS decoders; e2fsck -fn must be clean.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
dir=${1:?directory with mixed.img and shared.img required}
[ -f "$dir/mixed.img" ] && [ -f "$dir/shared.img" ] || {
	echo "check-xattr: $dir lacks mixed.img or shared.img" >&2
	exit 1
}
for f in xattr-mixed.img.gz xattr-shared.img.gz; do
	[ -s "$repo/userspace/ext4/testdata/$f" ] || {
		echo "check-xattr: committed $f missing" >&2
		exit 1
	}
done
command -v docker >/dev/null || {
	echo "check-xattr: docker not found; this gate cannot be skipped" >&2
	exit 1
}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/mixed.img" "$work/in/mixed.img"
cp "$dir/shared.img" "$work/in/shared.img"
gzip -dc "$repo/userspace/ext4/testdata/xattr-shared.img.gz" >"$work/in/shared-original.img"
cp "$here/check-xattr-inner.sh" "$work/in/check.sh"
tar -C "$work/in" -cf "$work/in.tar" .
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/check.sh' \
	<"$work/in.tar" >"$work/out.log" 2>&1; then
	cat "$work/out.log" >&2
	exit 1
fi
cat "$work/out.log"
