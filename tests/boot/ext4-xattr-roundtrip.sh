#!/bin/sh
# X08 real Linux <-> GoOS extended-attribute round trip:
#   1. GoOS boot 1 (tests/boot/ext4-xattr.sh) mutates pinned mixed/shared
#      partitions, unmounts cleanly; pinned e2fsck -fn/debugfs check.
#   2. The real Linux 6.12.115-0-virt QEMU guest reads GoOS-created values
#      with BusyBox getfattr, modifies user.* attributes, recreates Linux
#      shared user.* attributes; pinned e2fsck -fn/debugfs check.
#   3. GoOS boot 2 verifies the exact Linux changes, performs another native
#      mutation and a COW of the Linux-created shared block; clean unmount;
#      pinned e2fsck -fn/debugfs check.
# SHA-256 of each handoff's images and raw guest logs stay in OUT.
# Every handoff is checked for its own exit status before the next starts;
# full output is appended to OUT/roundtrip.log without using a pipeline for
# status.
# usage: tests/boot/ext4-xattr-roundtrip.sh ISO OVMF OUT
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
mkdir -p "$out"
rm -rf "$out/goos1" "$out/linux" "$out/goos2"
rm -f "$out/sha256sums" "$out/roundtrip.log" "$out/.step.log"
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
		tail -n 80 "$log" >&2 || true
		exit "$rc"
	fi
}
record_hashes() {
	shasum -a 256 "$1" "$2" >"$step_log"
	cat "$step_log" >>"$out/sha256sums"
	cat "$step_log" | tee -a "$log"
}

run_step "handoff 1: GoOS boot 1 mutates mixed/shared xattrs" \
	tests/boot/ext4-xattr.sh "$iso" "$firmware" "$out/goos1"
cp build/logs/ext4-xattr.log "$out/goos1/guest.log"
run_step "handoff 1 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-xattr.sh "$out/goos1"
record_hashes "$out/goos1/mixed.img" "$out/goos1/shared.img"

run_step "handoff 2: real Linux 6.12 guest reads GoOS attrs and modifies them" \
	tools/ext4fixture/linux-xattr-roundtrip.sh \
	"$out/goos1/mixed.img" "$out/goos1/shared.img" "$out/linux"
run_step "handoff 2 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-xattr-roundtrip.sh linux "$out/linux"
record_hashes "$out/linux/mixed.img" "$out/linux/shared.img"

run_step "handoff 3: GoOS boot 2 verifies Linux changes, mutates and COWs" \
	tests/boot/ext4-xattr-reverify.sh "$iso" "$firmware" "$out/goos2" \
	"$out/linux/mixed.img" "$out/linux/shared.img"
cp build/logs/ext4-xattr-reverify.log "$out/goos2/guest.log"
run_step "handoff 3 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-xattr-roundtrip.sh goos2 "$out/goos2"
record_hashes "$out/goos2/mixed.img" "$out/goos2/shared.img"

printf '\nPASS ext4-xattr-roundtrip (GoOS -> Linux 6.12 -> GoOS, pinned e2fsck -fn at each clean handoff)\n' | tee -a "$log"
