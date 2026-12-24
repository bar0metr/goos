#!/bin/sh
# M8a orphan_file round trip: GoOS boot 1 mutates pinned orphan_file fixtures,
# clean unmount checked by pinned e2fsck/debugfs; real Linux 6.12 guest reads
# and mutates them, clean unmount checked again; GoOS boot 2 verifies Linux's
# changes, mutates once more, unmounts cleanly, and the final handoff is
# checked by pinned e2fsck/debugfs. SHA-256 hashes and raw logs stay in OUT.
# usage: tests/boot/ext4-orphan-roundtrip.sh ISO OVMF OUT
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

run_step "handoff 1: GoOS boot 1 mutates orphan-clean/orphan-small" \
	tests/boot/ext4-orphan.sh "$iso" "$firmware" "$out/goos1"
cp build/logs/ext4-orphan.log "$out/goos1/guest.log"
run_step "handoff 1 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-orphan.sh "$out/goos1"
record_hashes "$out/goos1/orphan.img" "$out/goos1/small.img"

run_step "handoff 2: real Linux 6.12 guest reads and mutates orphan_file images" \
	tools/ext4fixture/linux-orphan-roundtrip.sh \
	"$out/goos1/orphan.img" "$out/goos1/small.img" "$out/linux"
run_step "handoff 2 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-orphan-roundtrip.sh linux "$out/linux"
record_hashes "$out/linux/orphan.img" "$out/linux/small.img"

run_step "handoff 3: GoOS boot 2 verifies Linux changes and mutates again" \
	tests/boot/ext4-orphan-reverify.sh "$iso" "$firmware" "$out/goos2" \
	"$out/linux/orphan.img" "$out/linux/small.img"
cp build/logs/ext4-orphan-reverify.log "$out/goos2/guest.log"
run_step "handoff 3 checker: pinned e2fsck -fn and debugfs" \
	tools/ext4fixture/check-orphan-roundtrip.sh goos2 "$out/goos2"
record_hashes "$out/goos2/orphan.img" "$out/goos2/small.img"

printf '\nPASS ext4-orphan-roundtrip (GoOS -> Linux 6.12 -> GoOS, pinned e2fsck -fn at each clean handoff)\n' | tee -a "$log"
