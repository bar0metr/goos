#!/bin/sh
# Runs inside the pinned Alpine container (see check-uninit.sh).
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs" >&2; exit 1; }
fail() { echo "check-uninit: $*" >&2; exit 1; }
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
	if grep -qi 'error\|not found\|invalid\|No such file' /tmp/cat.err; then cat /tmp/cat.err >&2; fail "$1: cat $2 error"; fi
	printf '%s' "$out"
}
expect_file() { got=$(cat_file "$1" "$2"); [ "$got" = "$3" ] || fail "$1: $2 is '$got', want '$3'"; }
expect_dir() { debugfs -R "stat $2" "$1" 2>/dev/null | grep -q 'Type: directory' || fail "$1: $2 is not a directory"; }
profile() {
	img=$1 want=$2
	compat=$(u32 "$img" $((1024 + 0x5C)))
	ro=$(u32 "$img" $((1024 + 0x64)))
	if [ "$want" = gdt ]; then
		has "$ro" 0x10 || fail "$img: uninit_bg missing"; ! has "$ro" 0x400 || fail "$img: metadata_csum on GDT_CSUM image"
		! has "$compat" 0x1000 || fail "$img: orphan_file unexpected"
	else
		has "$ro" 0x400 || fail "$img: metadata_csum missing"; ! has "$ro" 0x10 || fail "$img: uninit_bg unexpected"
	fi
	[ "$(u32 "$img" $((1024 + 0xE8)))" = 0 ] || fail "$img: s_last_orphan not zero"
	! has "$(u32 "$img" $((1024 + 0x60)))" 0x4 || fail "$img: needs_recovery remains set"
}
for img in uninit-32.img uninit-wide.img uninit-control.img; do clean "/w/$img"; done
profile /w/uninit-32.img gdt
profile /w/uninit-wide.img gdt
profile /w/uninit-control.img meta
for img in /w/uninit-32.img /w/uninit-wide.img; do
	expect_file "$img" /keep.txt 'uninit sentinel'
	expect_file "$img" /dir/child.txt 'child sentinel'
	expect_file "$img" /qa-dir/child.txt 'gdt-goos'
	expect_dir "$img" /qa-dir
done
expect_file /w/uninit-control.img /keep.txt 'uninit sentinel'
expect_file /w/uninit-control.img /qa-control.txt 'gdt-control'
echo "uninit VM images: e2fsck -fn clean; profiles, first-use files and metadata control verified"
