#!/bin/sh
# M8d round trip: Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS on a depth-2
# large_dir tree, then a dirty GoOS cut preserved before recovery. Every
# clean boundary is checked by pinned e2fsck -fn/debugfs.
# usage: ext4-large-dir-roundtrip.sh ISO OVMF OUT BASE_IMAGE
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
base_image=${4:?fresh large-dir base image required}
mkdir -p "$out"
rm -rf "$out/base" "$out/linux1" "$out/goos1" "$out/linux2" "$out/goos2" "$out/dirty-run" "$out/dirty" "$out/recover-in" "$out/recover"
rm -f "$out/sha256sums" "$out/roundtrip.log"
mkdir -p "$out/base" "$out/dirty" "$out/recover-in"
log=$out/roundtrip.log
step_log=$out/.step.log
run_step() {
	label=$1
	shift
	printf '\n== %s\n' "$label" | tee -a "$log"
	rc=0
	"$@" >"$step_log" 2>&1 || rc=$?
	cat "$step_log" | tee -a "$log"
	if [ "$rc" -ne 0 ]; then
		printf 'FAIL roundtrip step (%s): rc=%s; see %s\n' "$label" "$rc" "$log" >&2
		tail -n 80 "$step_log" >&2 || true
		exit "$rc"
	fi
}
record_hash() { shasum -a 256 "$1" >>"$out/sha256sums"; }
cp "$base_image" "$out/base/large-dir.img"
shasum -a 256 "$out/base/large-dir.img" >"$out/base/raw.sha256"
run_step "handoff 1: Linux 6.12 verifies and mutates the deep large_dir tree" \
	tools/ext4fixture/linux-large-dir-roundtrip.sh linux1 "$out/linux1" "$out/base/large-dir.img"
run_step "handoff 1 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-large-dir-roundtrip.sh linux1 "$out/linux1"
record_hash "$out/linux1/large-dir.img"

run_step "handoff 2: GoOS verifies Linux and mutates" \
	tests/boot/ext4-large-dir-reverify.sh "$iso" "$firmware" "$out/goos1" goos1 \
	"$out/linux1/large-dir.img"
cp build/logs/ext4-large-dir-reverify.log "$out/goos1/guest.log"
run_step "handoff 2 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-large-dir-roundtrip.sh goos1 "$out/goos1"
record_hash "$out/goos1/large-dir.img"

run_step "handoff 3: Linux 6.12 verifies GoOS and mutates" \
	tools/ext4fixture/linux-large-dir-roundtrip.sh linux2 "$out/linux2" \
	"$out/goos1/large-dir.img"
run_step "handoff 3 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-large-dir-roundtrip.sh linux2 "$out/linux2"
record_hash "$out/linux2/large-dir.img"

run_step "handoff 4: GoOS verifies Linux and mutates" \
	tests/boot/ext4-large-dir-reverify.sh "$iso" "$firmware" "$out/goos2" goos2 \
	"$out/linux2/large-dir.img"
cp build/logs/ext4-large-dir-reverify.log "$out/goos2/guest.log"
run_step "handoff 4 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-large-dir-roundtrip.sh goos2 "$out/goos2"
record_hash "$out/goos2/large-dir.img"

run_step "dirty cut: GoOS killed with the depth-2 large_dir tree mounted" \
	tests/boot/ext4-large-dir-reverify.sh "$iso" "$firmware" "$out/dirty-run" dirty \
	"$out/goos2/large-dir.img"
cp build/logs/ext4-large-dir-reverify.log "$out/dirty-run/guest.log"
cp "$out/dirty-run/large-dir.img" "$out/dirty/large-dir.img"
shasum -a 256 "$out/dirty/large-dir.img" >"$out/dirty/raw.sha256"
run_step "dirty raw checker: needs_recovery and large_dir preserved" \
	tools/ext4fixture/check-large-dir-roundtrip.sh dirty "$out/dirty"

cp "$out/dirty/large-dir.img" "$out/recover-in/large-dir.img"
run_step "recovery: GoOS replays the dirty image and mutates" \
	tests/boot/ext4-large-dir-reverify.sh "$iso" "$firmware" "$out/recover" recover \
	"$out/recover-in/large-dir.img"
cp build/logs/ext4-large-dir-reverify.log "$out/recover/guest.log"
run_step "recovery checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-large-dir-roundtrip.sh recover "$out/recover"
record_hash "$out/recover/large-dir.img"

printf '\nPASS ext4-large-dir-roundtrip (Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS, dirty cut raw preserved and recovered)\n' | tee -a "$log"
