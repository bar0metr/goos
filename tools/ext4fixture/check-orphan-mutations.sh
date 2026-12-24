#!/bin/sh
# Exports orphan_file mutation/crash images through the QA export tests and
# checks them independently with the pinned Alpine e2fsprogs 1.47.2
# container: clean images with e2fsck -fn + debugfs; dirty cuts with
# e2fsck -fy (journal replay and orphan cleanup only), clean -fn, debugfs
# tree, raw orphan state and idempotent repeated replay. Dirty raw images
# stay preserved and hash-checked.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
command -v docker >/dev/null || {
	echo "check-orphan-mutations: docker not found; this gate cannot be skipped" >&2
	exit 1
}
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-check-orphan-mutations.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/out" "$work/in"
rc=0
(cd "$repo" && GOOS_EXT4_ORPHAN_EXPORT="$work/out" go test -count=1 \
	-run '^TestQAExportOrphan' ./userspace/ext4) >"$work/export.log" 2>&1 || rc=$?
if [ "$rc" -ne 0 ]; then
	cat "$work/export.log" >&2
	echo "check-orphan-mutations: orphan export tests failed (rc=$rc)" >&2
	exit 1
fi
clean_count=$(find "$work/out/clean" -maxdepth 1 -name '*.img' 2>/dev/null | wc -l | tr -d ' ')
crash_count=$(find "$work/out/crash" -maxdepth 1 -name '*.img' 2>/dev/null | wc -l | tr -d ' ')
sync_count=$(find "$work/out/crash" -maxdepth 1 -name 'sync-*.img' 2>/dev/null | wc -l | tr -d ' ')
batch_count=$(find "$work/out/crash" -maxdepth 1 -name 'batch-*.img' 2>/dev/null | wc -l | tr -d ' ')
truncate_count=$(find "$work/out/crash" -maxdepth 1 -name 'truncate-*.img' 2>/dev/null | wc -l | tr -d ' ')
[ "$clean_count" -ge 2 ] || {
	echo "check-orphan-mutations: expected at least 2 clean images, found $clean_count" >&2
	exit 1
}
[ "$crash_count" -ge 4 ] || {
	echo "check-orphan-mutations: expected at least 4 crash images, found $crash_count" >&2
	exit 1
}
[ "$sync_count" -ge 2 ] && [ "$batch_count" -ge 2 ] && [ "$truncate_count" -ge 1 ] || {
	echo "check-orphan-mutations: expected at least 2 sync, 2 batch and 1 truncate cuts, found $sync_count, $batch_count and $truncate_count" >&2
	exit 1
}
cp -R "$work/out/clean" "$work/in/clean"
cp -R "$work/out/crash" "$work/in/crash"
cp "$here/check-orphan-mutations-inner.sh" "$work/in/check.sh"
tar -C "$work/in" -cf "$work/in.tar" .
# shellcheck disable=SC2086
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/check.sh' \
	<"$work/in.tar" >"$work/out.log" 2>&1; then
	cat "$work/out.log" >&2
	exit 1
fi
cat "$work/out.log"
