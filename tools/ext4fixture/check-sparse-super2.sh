#!/bin/sh
# Checks the six partitions extracted by tests/boot/ext4-sparse-super2.sh
# with pinned e2fsprogs 1.47.2. usage: check-sparse-super2.sh DIR
# DIR must contain s2.img s2g.img diff.img diffg.img zero.img zerog.img
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
dir=${1:?directory with s2.img, s2g.img, diff.img, diffg.img, zero.img, zerog.img required}
for name in s2 s2g diff diffg zero zerog; do
	[ -f "$dir/$name.img" ] || { echo "check-sparse-super2: $dir lacks $name.img" >&2; exit 1; }
done
command -v docker >/dev/null || { echo "check-sparse-super2: docker not found; this gate cannot be skipped" >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-check-sparse-super2.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/s2.img" "$dir/s2g.img" "$dir/diff.img" "$dir/diffg.img" "$dir/zero.img" "$dir/zerog.img" "$work/in/"
cp "$here/check-sparse-super2-inner.sh" "$work/in/check.sh"
# shellcheck disable=SC2086
tar -C "$work/in" -cf - . | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w && tar xf - -C /w && sh /w/check.sh' >"$work/out.log" 2>&1 || {
	cat "$work/out.log" >&2
	exit 1
}
cat "$work/out.log"
