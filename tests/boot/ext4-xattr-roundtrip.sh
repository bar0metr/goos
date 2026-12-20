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
# usage: tests/boot/ext4-xattr-roundtrip.sh ISO OVMF OUT
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
mkdir -p "$out"
rm -rf "$out/goos1" "$out/linux" "$out/goos2"
rm -f "$out/sha256sums" "$out/roundtrip.log"
log=$out/roundtrip.log
step() {
	printf '\n== %s\n' "$1" | tee -a "$log"
}
step "handoff 1: GoOS boot 1 mutates mixed/shared xattrs"
tests/boot/ext4-xattr.sh "$iso" "$firmware" "$out/goos1" 2>&1 | tee -a "$log"
cp build/logs/ext4-xattr.log "$out/goos1/guest.log"
step "handoff 1 checker: pinned e2fsck -fn and debugfs"
tools/ext4fixture/check-xattr.sh "$out/goos1" 2>&1 | tee -a "$log"
shasum -a 256 "$out/goos1/mixed.img" "$out/goos1/shared.img" | tee -a "$out/sha256sums" >>"$log"

step "handoff 2: real Linux 6.12 guest reads GoOS attrs and modifies them"
tools/ext4fixture/linux-xattr-roundtrip.sh \
	"$out/goos1/mixed.img" "$out/goos1/shared.img" "$out/linux" 2>&1 | tee -a "$log"
step "handoff 2 checker: pinned e2fsck -fn and debugfs"
tools/ext4fixture/check-xattr-roundtrip.sh linux "$out/linux" 2>&1 | tee -a "$log"
shasum -a 256 "$out/linux/mixed.img" "$out/linux/shared.img" | tee -a "$out/sha256sums" >>"$log"

step "handoff 3: GoOS boot 2 verifies Linux changes, mutates and COWs"
tests/boot/ext4-xattr-reverify.sh "$iso" "$firmware" "$out/goos2" \
	"$out/linux/mixed.img" "$out/linux/shared.img" 2>&1 | tee -a "$log"
cp build/logs/ext4-xattr-reverify.log "$out/goos2/guest.log"
step "handoff 3 checker: pinned e2fsck -fn and debugfs"
tools/ext4fixture/check-xattr-roundtrip.sh goos2 "$out/goos2" 2>&1 | tee -a "$log"
shasum -a 256 "$out/goos2/mixed.img" "$out/goos2/shared.img" | tee -a "$out/sha256sums" >>"$log"

printf '\nPASS ext4-xattr-roundtrip (GoOS -> Linux 6.12 -> GoOS, pinned e2fsck -fn at each clean handoff)\n' | tee -a "$log"
