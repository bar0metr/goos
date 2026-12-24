#!/bin/sh
# Checks the partitions extracted by tests/boot/ext4-uninit.sh with pinned
# e2fsprogs 1.47.2. usage: check-uninit.sh DIR (with uninit-32.img, uninit-wide.img, uninit-control.img)
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
dir=${1:?directory with uninit-32.img, uninit-wide.img, uninit-control.img required}
for name in uninit-32.img uninit-wide.img uninit-control.img; do
	[ -f "$dir/$name" ] || { echo "check-uninit: $dir lacks $name" >&2; exit 1; }
done
command -v docker >/dev/null || { echo "check-uninit: docker not found; this gate cannot be skipped" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/uninit-32.img" "$dir/uninit-wide.img" "$dir/uninit-control.img" "$work/in/"
cp "$here/check-uninit-inner.sh" "$work/in/check.sh"
tar -C "$work/in" -cf "$work/in.tar" .
# shellcheck disable=SC2086
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w && tar xf - -C /w && cp /w/check.sh /tmp/check.sh && sh /tmp/check.sh' <"$work/in.tar" >"$work/out.log" 2>&1; then
	cat "$work/out.log" >&2
	exit 1
fi
cat "$work/out.log"
