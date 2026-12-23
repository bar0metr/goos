#!/bin/sh
# Pinned e2fsprogs check of one clean handoff of the real-Linux xattr round
# trip. usage: check-xattr-roundtrip.sh linux|goos2 DIR
set -eu
phase=${1:?phase linux or goos2 required}
dir=${2:?directory with mixed.img and shared.img required}
case "$phase" in linux|goos2) ;; *) echo "check-xattr-roundtrip: unknown phase $phase" >&2; exit 1 ;; esac
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
[ -f "$dir/mixed.img" ] && [ -f "$dir/shared.img" ] || {
	echo "check-xattr-roundtrip: $dir lacks mixed.img or shared.img" >&2
	exit 1
}
command -v docker >/dev/null || {
	echo "check-xattr-roundtrip: docker not found; this gate cannot be skipped" >&2
	exit 1
}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/mixed.img" "$work/in/mixed.img"
cp "$dir/shared.img" "$work/in/shared.img"
printf '%s\n' "$phase" >"$work/in/phase"
cp "$here/check-xattr-roundtrip-inner.sh" "$work/in/check.sh"
tar -C "$work/in" -cf "$work/in.tar" .
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/check.sh' \
	<"$work/in.tar" >"$work/out.log" 2>&1; then
	cat "$work/out.log" >&2
	exit 1
fi
cat "$work/out.log"
