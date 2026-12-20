#!/bin/sh
# Independent precondition check of the committed xattr fixtures with the
# pinned e2fsprogs 1.47.2 container: e2fsck -fn clean, raw xattr block header
# fields, exact raw values, and the Linux-created shared block with
# h_refcount == 2 on /share-a and /share-b. Run before the VM gate.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
data=$repo/userspace/ext4/testdata
for f in xattr-mixed.img.gz xattr-shared.img.gz; do
	[ -s "$data/$f" ] || {
		echo "check-xattr-fixture: $data/$f missing; run tools/ext4fixture/make-xattr-fixtures.sh" >&2
		exit 1
	}
done
command -v docker >/dev/null || {
	echo "check-xattr-fixture: docker not found; this gate cannot be skipped" >&2
	exit 1
}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
gzip -dc "$data/xattr-mixed.img.gz" >"$work/in/xattr-mixed.img"
gzip -dc "$data/xattr-shared.img.gz" >"$work/in/shared-after.img"
cp "$here/xattr-fixtures-verify.sh" "$work/in/verify.sh"
tar -C "$work/in" -cf "$work/in.tar" .
# shellcheck disable=SC2086
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/verify.sh' \
	<"$work/in.tar" >"$work/out.tar" 2>"$work/err.log"; then
	cat "$work/err.log" >&2
	exit 1
fi
echo "xattr fixtures: e2fsck -fn clean; raw headers and values verified; /share-a and /share-b share one xattr block with refcount 2"
