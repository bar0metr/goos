#!/bin/sh
# Checks the ext4 partitions tests/boot/ext4-orphan.sh extracted after clean
# GoOS unmounts with pinned e2fsprogs 1.47.2: e2fsck -fn must report nothing,
# orphan_present must be clear, the orphan file empty, and debugfs must see
# the expected GoOS operations and unchanged sentinel files.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
dir=${1:?directory with orphan.img and small.img required}
[ -f "$dir/orphan.img" ] && [ -f "$dir/small.img" ] || {
	echo "check-orphan: $dir lacks orphan.img or small.img" >&2
	exit 1
}
command -v docker >/dev/null || {
	echo "check-orphan: docker not found; this gate cannot be skipped" >&2
	exit 1
}
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-check-orphan.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/orphan.img" "$dir/small.img" "$work/in/"
cp "$here/check-orphan-inner.sh" "$work/in/check.sh"
tar -C "$work/in" -cf "$work/in.tar" .
# shellcheck disable=SC2086
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w && tar xf - -C /w && sh /w/check.sh' \
	<"$work/in.tar" >"$work/out.log" 2>&1; then
	cat "$work/out.log" >&2
	exit 1
fi
cat "$work/out.log"
