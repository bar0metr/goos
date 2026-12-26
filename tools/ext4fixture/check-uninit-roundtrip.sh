#!/bin/sh
# Checks a clean or raw-dirty M8b handoff image pair with pinned e2fsprogs.
# usage: check-uninit-roundtrip.sh linux1|goos1|linux2|goos2|dirty|recover DIR
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
mode=${1:?linux1, goos1, linux2, goos2, dirty or recover required}
dir=${2:?directory with uninit-32.img and uninit-wide.img required}
case "$mode" in linux1|goos1|linux2|goos2|dirty|recover) ;; *) echo "check-uninit-roundtrip: unknown mode $mode" >&2; exit 1 ;; esac
[ -f "$dir/uninit-32.img" ] && [ -f "$dir/uninit-wide.img" ] || { echo "check-uninit-roundtrip: $dir lacks handoff images" >&2; exit 1; }
command -v docker >/dev/null || { echo "check-uninit-roundtrip: docker not found; this gate cannot be skipped" >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-check-uninit-roundtrip.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/uninit-32.img" "$dir/uninit-wide.img" "$work/in/"
cp "$here/check-uninit-roundtrip-inner.sh" "$work/in/check.sh"
tar -C "$work/in" -cf - . | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w && tar xf - -C /w && sh /w/check.sh "$1"' _ "$mode" >"$work/out.log" 2>&1 || {
	cat "$work/out.log" >&2
	exit 1
}
cat "$work/out.log"
