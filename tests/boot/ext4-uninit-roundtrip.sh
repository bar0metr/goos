#!/bin/sh
# M8b round trip: Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS, then a dirty GoOS
# cut with raw images preserved before recovery. Every clean handoff is
# checked by pinned e2fsck -fn/debugfs; the dirty raw pair is checked for
# needs_recovery and the recovered pair is checked clean.
# usage: tests/boot/ext4-uninit-roundtrip.sh ISO OVMF OUT
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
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
record_hashes() {
	shasum -a 256 "$1" "$2" >>"$out/sha256sums"
}
gzip -dc userspace/ext4/testdata/uninit-32.img.gz >"$out/base/uninit-32.img"
gzip -dc userspace/ext4/testdata/uninit-wide.img.gz >"$out/base/uninit-wide.img"
tools/ext4fixture/check-uninit-fixture.sh >&2

run_step "handoff 1: Linux 6.12 creates on fresh GDT_CSUM images" \
	tools/ext4fixture/linux-uninit-roundtrip.sh linux1 "$out/linux1" \
	"$out/base/uninit-32.img" "$out/base/uninit-wide.img"
run_step "handoff 1 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-uninit-roundtrip.sh linux1 "$out/linux1"
record_hashes "$out/linux1/uninit-32.img" "$out/linux1/uninit-wide.img"

run_step "handoff 2: GoOS verifies Linux and mutates" \
	tests/boot/ext4-uninit-reverify.sh "$iso" "$firmware" "$out/goos1" goos1 \
	"$out/linux1/uninit-32.img" "$out/linux1/uninit-wide.img"
cp build/logs/ext4-uninit-reverify.log "$out/goos1/guest.log"
run_step "handoff 2 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-uninit-roundtrip.sh goos1 "$out/goos1"
record_hashes "$out/goos1/uninit-32.img" "$out/goos1/uninit-wide.img"

run_step "handoff 3: Linux 6.12 verifies GoOS and mutates" \
	tools/ext4fixture/linux-uninit-roundtrip.sh linux2 "$out/linux2" \
	"$out/goos1/uninit-32.img" "$out/goos1/uninit-wide.img"
run_step "handoff 3 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-uninit-roundtrip.sh linux2 "$out/linux2"
record_hashes "$out/linux2/uninit-32.img" "$out/linux2/uninit-wide.img"

run_step "handoff 4: GoOS verifies Linux and mutates" \
	tests/boot/ext4-uninit-reverify.sh "$iso" "$firmware" "$out/goos2" goos2 \
	"$out/linux2/uninit-32.img" "$out/linux2/uninit-wide.img"
cp build/logs/ext4-uninit-reverify.log "$out/goos2/guest.log"
run_step "handoff 4 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-uninit-roundtrip.sh goos2 "$out/goos2"
record_hashes "$out/goos2/uninit-32.img" "$out/goos2/uninit-wide.img"

run_step "dirty cut: GoOS killed with both GDT_CSUM volumes mounted" \
	tests/boot/ext4-uninit-reverify.sh "$iso" "$firmware" "$out/dirty-run" dirty \
	"$out/goos2/uninit-32.img" "$out/goos2/uninit-wide.img"
cp build/logs/ext4-uninit-reverify.log "$out/dirty-run/guest.log"
cp "$out/dirty-run/uninit-32.img" "$out/dirty/uninit-32.img"
cp "$out/dirty-run/uninit-wide.img" "$out/dirty/uninit-wide.img"
shasum -a 256 "$out/dirty/uninit-32.img" "$out/dirty/uninit-wide.img" >"$out/dirty/raw.sha256"
run_step "dirty raw checker: needs_recovery and pre-cut files preserved" \
	tools/ext4fixture/check-uninit-roundtrip.sh dirty "$out/dirty"

cp "$out/dirty/uninit-32.img" "$out/recover-in/uninit-32.img"
cp "$out/dirty/uninit-wide.img" "$out/recover-in/uninit-wide.img"
run_step "recovery: GoOS replays dirty images and mutates" \
	tests/boot/ext4-uninit-reverify.sh "$iso" "$firmware" "$out/recover" recover \
	"$out/recover-in/uninit-32.img" "$out/recover-in/uninit-wide.img"
cp build/logs/ext4-uninit-reverify.log "$out/recover/guest.log"
run_step "recovery checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-uninit-roundtrip.sh recover "$out/recover"
record_hashes "$out/recover/uninit-32.img" "$out/recover/uninit-wide.img"

printf '\nPASS ext4-uninit-roundtrip (Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS, dirty cut raw preserved and recovered)\n' | tee -a "$log"
