#!/bin/sh
# Checks a clean orphan_file handoff image pair with pinned e2fsprogs 1.47.2.
# usage: check-orphan-roundtrip.sh linux|goos2 DIR
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
mode=${1:?linux or goos2 required}
dir=${2:?directory with orphan.img and small.img required}
case "$mode" in linux|goos2) ;; *) echo "check-orphan-roundtrip: unknown mode $mode" >&2; exit 1 ;; esac
[ -f "$dir/orphan.img" ] && [ -f "$dir/small.img" ] || {
	echo "check-orphan-roundtrip: $dir lacks orphan.img or small.img" >&2
	exit 1
}
command -v docker >/dev/null || {
	echo "check-orphan-roundtrip: docker not found; this gate cannot be skipped" >&2
	exit 1
}
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-check-orphan-roundtrip.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/orphan.img" "$dir/small.img" "$work/in/"
cp "$here/check-orphan-roundtrip-inner.sh" "$work/in/check.sh"
tar -C "$work/in" -cf "$work/in.tar" .
# shellcheck disable=SC2086
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w && tar xf - -C /w && sh /w/check.sh "$1"' _ "$mode" \
	<"$work/in.tar" >"$work/out.log" 2>&1; then
	cat "$work/out.log" >&2
	exit 1
fi
cat "$work/out.log"
