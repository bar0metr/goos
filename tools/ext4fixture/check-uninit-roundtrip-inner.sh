#!/bin/sh
# Runs inside the pinned Alpine container (see check-uninit-roundtrip.sh).
set -eu
mode=${1:-?mode required}
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs" >&2; exit 1; }
fail() { echo "check-uninit-roundtrip: $*" >&2; exit 1; }
u32() { dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d " \n"; }
has() { [ $(( $1 & $2 )) -ne 0 ]; }
clean() {
	if ! e2fsck -fn "$1" >"$1.fsck" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1.fsck"; then
		echo "e2fsck -fn reported problems in $1:" >&2; cat "$1.fsck" >&2; fail "$1"
	fi
}
cat_file() {
	out=$(debugfs -R "cat $2" "$1" 2>/tmp/cat.err) || { cat /tmp/cat.err >&2; fail "$1: cat $2 failed"; }
	if grep -qi 'error\|not found\|invalid\|No such file' /tmp/cat.err; then cat /tmp/cat.err >&2; fail "$1: $2 error"; fi
	printf '%s' "$out"
}
expect_file() { got=$(cat_file "$1" "$2"); [ "$got" = "$3" ] || fail "$1: $2 is '$got', want '$3'"; }
expect_dir() { debugfs -R "stat $2" "$1" 2>/dev/null | grep -q 'Type: directory' || fail "$1: $2 is not a directory"; }
profile() {
	img=$1
	ro=$(u32 "$img" $((1024 + 0x64)))
	has "$ro" 0x10 || fail "$img: uninit_bg missing"
	! has "$ro" 0x400 || fail "$img: metadata_csum appeared on GDT_CSUM handoff"
	[ "$(u32 "$img" $((1024 + 0xE8)))" = 0 ] || fail "$img: s_last_orphan not zero"
}
[ -f /w/uninit-32.img ] && [ -f /w/uninit-wide.img ] || fail "missing handoff images"
profile /w/uninit-32.img
profile /w/uninit-wide.img
if [ "$mode" = dirty ]; then
	# Raw cut: the primary must still advertise recovery; no e2fsck -fn here.
	has "$(u32 /w/uninit-32.img $((1024 + 0x60)))" 0x4 || fail "dirty u32 lacks needs_recovery"
	has "$(u32 /w/uninit-wide.img $((1024 + 0x60)))" 0x4 || fail "dirty uw lacks needs_recovery"
	# The journal may hold the newest metadata. Do not read files through
	# debugfs on the raw cut; the recovered image below proves the tree.
	echo "uninit roundtrip dirty: raw needs_recovery preserved; replay checked after recovery"
	exit 0
fi
clean /w/uninit-32.img
clean /w/uninit-wide.img
for img in /w/uninit-32.img /w/uninit-wide.img; do
	! has "$(u32 "$img" $((1024 + 0x60)))" 0x4 || fail "$img: needs_recovery remains set after clean unmount"
done
for img in /w/uninit-32.img /w/uninit-wide.img; do
	expect_file "$img" /keep.txt 'uninit sentinel'
	if [ "$mode" != linux1 ]; then
		expect_file "$img" /linux1.txt 'created by linux1'
		expect_file "$img" /goos1.txt 'created by goos1'
	fi
	if [ "$mode" = goos1 ] || [ "$mode" = linux2 ] || [ "$mode" = goos2 ] || [ "$mode" = recover ]; then
		expect_file "$img" /goos-dir/child.txt 'goos1 child'
	fi
	if [ "$mode" = linux2 ] || [ "$mode" = goos2 ] || [ "$mode" = recover ]; then
		expect_file "$img" /linux2.txt 'created by linux2'
	fi
	if [ "$mode" = goos2 ]; then
		expect_file "$img" /goos2.txt 'created by goos2'
	fi
	if [ "$mode" = dirty ] || [ "$mode" = recover ]; then
		expect_file "$img" /goos2.txt 'created by goos2'
		expect_file "$img" /dirty.txt 'dirty-cut'
	fi
	if [ "$mode" = recover ]; then
		expect_file "$img" /recovered.txt 'recovered'
	fi
done
expect_dir /w/uninit-32.img /linux-dir
expect_file /w/uninit-32.img /linux-dir/child.txt 'linux child'
echo "uninit roundtrip $mode: e2fsck -fn clean, profile and expected files verified"
