#!/bin/sh
# Exports xattr mutation/crash images through the QA export tests and checks
# them independently with the pinned Alpine e2fsprogs 1.47.2 container:
# clean images with e2fsck -fn + debugfs, dirty cuts with e2fsck -fy (journal
# replay only), clean -fn, debugfs against the GoOS recovered manifest and an
# idempotent second replay.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
command -v docker >/dev/null || {
	echo "check-xattr-mutations: docker not found; this gate cannot be skipped" >&2
	exit 1
}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/out" "$work/in"
rc=0
(cd "$repo" && GOOS_EXT4_XATTR_EXPORT="$work/out" go test -count=1 \
	-run '^(TestExportXattrMutatedImages|TestExportXattrCrashImages)$' ./userspace/ext4) \
	>"$work/export.log" 2>&1 || rc=$?
if [ "$rc" -ne 0 ]; then
	cat "$work/export.log" >&2
	echo "check-xattr-mutations: export tests failed (rc=$rc)" >&2
	exit 1
fi
clean_count=$(find "$work/out/clean" -maxdepth 1 -name '*.img' 2>/dev/null | wc -l | tr -d ' ')
crash_sync=$(find "$work/out/crash" -maxdepth 1 -name 'sync-*.img' 2>/dev/null | wc -l | tr -d ' ')
crash_batch=$(find "$work/out/crash" -maxdepth 1 -name 'batch-*.img' 2>/dev/null | wc -l | tr -d ' ')
[ "$clean_count" -ge 4 ] || {
	echo "check-xattr-mutations: expected at least 4 clean images, found $clean_count" >&2
	exit 1
}
[ "$crash_sync" -ge 3 ] && [ "$crash_batch" -ge 3 ] || {
	echo "check-xattr-mutations: expected at least 3 sync and 3 batch cuts, found $crash_sync and $crash_batch" >&2
	exit 1
}
mkdir -p "$work/in/clean" "$work/in/crash"
cp "$work/out/clean"/* "$work/in/clean/"
cp "$work/out/crash"/* "$work/in/crash/"
cp "$here/check-xattr-mutations-inner.sh" "$work/in/check.sh"
tar -C "$work/in" -cf "$work/in.tar" .
# shellcheck disable=SC2086
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/check.sh' \
	<"$work/in.tar" >"$work/out.log" 2>&1; then
	cat "$work/out.log" >&2
	exit 1
fi
cat "$work/out.log"
