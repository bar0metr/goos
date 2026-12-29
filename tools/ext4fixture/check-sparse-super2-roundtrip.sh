#!/bin/sh
# Checks a clean or raw-dirty M8c sparse_super2 handoff image pair with
# pinned e2fsprogs 1.47.2.
# usage: check-sparse-super2-roundtrip.sh MODE DIR
# MODE: linux1|goos1|linux2|goos2|dirty|recover|remount
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
mode=${1:?linux1, goos1, linux2, goos2, dirty, recover or remount required}
dir=${2:?directory with d1.img and d2.img required}
case "$mode" in linux1|goos1|linux2|goos2|dirty|recover|remount) ;; *) echo "check-sparse-super2-roundtrip: unknown mode $mode" >&2; exit 1 ;; esac
[ -f "$dir/d1.img" ] && [ -f "$dir/d2.img" ] || { echo "check-sparse-super2-roundtrip: $dir lacks handoff images" >&2; exit 1; }
command -v docker >/dev/null || { echo "check-sparse-super2-roundtrip: docker not found; this gate cannot be skipped" >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-check-sparse2-roundtrip.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/d1.img" "$dir/d2.img" "$work/in/"
cp "$here/check-sparse-super2-roundtrip-inner.sh" "$work/in/check.sh"
# shellcheck disable=SC2086
tar -C "$work/in" -cf - . | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w && tar xf - -C /w && sh /w/check.sh "$1"' _ "$mode" >"$work/out.log" 2>&1 || {
	cat "$work/out.log" >&2
	exit 1
}
cat "$work/out.log"
