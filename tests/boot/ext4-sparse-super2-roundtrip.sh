#!/bin/sh
# M8c round trip: Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS on both
# sparse_super2 checksum profiles, then a dirty GoOS cut with raw images
# preserved before recovery and a separate clean remount. The pair is
# sparse2-two-diff (CRC32C) / sparse2-two-diff-gdt (GDT_CSUM): slots [1,10],
# backup group 1, non-backup lazy groups and terminal partial backup group 10.
# Every clean handoff is checked by pinned e2fsck -fn/debugfs; the dirty raw
# pair is checked for needs_recovery/live journal and the recovered pair is
# checked clean, including explicit external backup recovery controls.
# usage: tests/boot/ext4-sparse-super2-roundtrip.sh ISO OVMF OUT
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
mkdir -p "$out"
rm -rf "$out/base" "$out/linux1" "$out/goos1" "$out/linux2" "$out/goos2" "$out/dirty-run" "$out/dirty" "$out/recover-in" "$out/recover" "$out/remount"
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
record_hashes() {
	shasum -a 256 "$1/d1.img" "$1/d2.img" >>"$out/sha256sums"
}
gzip -dc userspace/ext4/testdata/sparse2-two-diff.img.gz >"$out/base/d1.img"
gzip -dc userspace/ext4/testdata/sparse2-two-diff-gdt.img.gz >"$out/base/d2.img"
tools/ext4fixture/check-sparse-super2-fixture.sh >&2

run_step "handoff 1: Linux 6.12 creates on fresh sparse_super2 images" \
	tools/ext4fixture/linux-sparse-super2-roundtrip.sh linux1 "$out/linux1" \
	"$out/base/d1.img" "$out/base/d2.img"
run_step "handoff 1 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-sparse-super2-roundtrip.sh linux1 "$out/linux1"
record_hashes "$out/linux1"

run_step "handoff 2: GoOS verifies Linux and mutates" \
	tests/boot/ext4-sparse-super2-reverify.sh "$iso" "$firmware" "$out/goos1" goos1 \
	"$out/linux1/d1.img" "$out/linux1/d2.img"
cp build/logs/ext4-sparse-super2-reverify.log "$out/goos1/guest.log"
run_step "handoff 2 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-sparse-super2-roundtrip.sh goos1 "$out/goos1"
record_hashes "$out/goos1"

run_step "handoff 3: Linux 6.12 verifies GoOS and mutates" \
	tools/ext4fixture/linux-sparse-super2-roundtrip.sh linux2 "$out/linux2" \
	"$out/goos1/d1.img" "$out/goos1/d2.img"
run_step "handoff 3 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-sparse-super2-roundtrip.sh linux2 "$out/linux2"
record_hashes "$out/linux2"

run_step "handoff 4: GoOS verifies Linux and mutates" \
	tests/boot/ext4-sparse-super2-reverify.sh "$iso" "$firmware" "$out/goos2" goos2 \
	"$out/linux2/d1.img" "$out/linux2/d2.img"
cp build/logs/ext4-sparse-super2-reverify.log "$out/goos2/guest.log"
run_step "handoff 4 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-sparse-super2-roundtrip.sh goos2 "$out/goos2"
record_hashes "$out/goos2"

run_step "dirty cut: GoOS killed with both sparse_super2 volumes mounted" \
	tests/boot/ext4-sparse-super2-reverify.sh "$iso" "$firmware" "$out/dirty-run" dirty \
	"$out/goos2/d1.img" "$out/goos2/d2.img"
cp build/logs/ext4-sparse-super2-reverify.log "$out/dirty-run/guest.log"
cp "$out/dirty-run/d1.img" "$out/dirty/d1.img"
cp "$out/dirty-run/d2.img" "$out/dirty/d2.img"
shasum -a 256 "$out/dirty/d1.img" "$out/dirty/d2.img" >"$out/dirty/raw.sha256"
run_step "dirty raw checker: needs_recovery and live journal preserved" \
	tools/ext4fixture/check-sparse-super2-roundtrip.sh dirty "$out/dirty"

cp "$out/dirty/d1.img" "$out/recover-in/d1.img"
cp "$out/dirty/d2.img" "$out/recover-in/d2.img"
run_step "recovery: GoOS replays dirty images and mutates" \
	tests/boot/ext4-sparse-super2-reverify.sh "$iso" "$firmware" "$out/recover" recover \
	"$out/recover-in/d1.img" "$out/recover-in/d2.img"
cp build/logs/ext4-sparse-super2-reverify.log "$out/recover/guest.log"
run_step "recovery checker: pinned e2fsck -fn/debugfs and explicit backup recovery" \
	tools/ext4fixture/check-sparse-super2-roundtrip.sh recover "$out/recover"
record_hashes "$out/recover"

run_step "separate clean remount: GoOS mounts recovered images RW and unmounts clean" \
	tests/boot/ext4-sparse-super2-reverify.sh "$iso" "$firmware" "$out/remount" remount \
	"$out/recover/d1.img" "$out/recover/d2.img"
cp build/logs/ext4-sparse-super2-reverify.log "$out/remount/guest.log"
run_step "remount checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-sparse-super2-roundtrip.sh remount "$out/remount"
record_hashes "$out/remount"

printf '\nPASS ext4-sparse-super2-roundtrip (Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS, dirty cut raw preserved, recovered and cleanly remounted)\n' | tee -a "$log"
