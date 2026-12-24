#!/bin/sh
# Runs inside the pinned Alpine container (see check-orphan-roundtrip.sh).
set -eu
mode=${1:-?mode required}
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || {
		echo "apk add e2fsprogs e2fsprogs-extra failed 3 times:" >&2
		cat /tmp/apk.log >&2
		exit 1
	}
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || {
	echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2
	exit 1
}
fail() {
	echo "check-orphan-roundtrip: $*" >&2
	exit 1
}
u32_at() {
	dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'
}
has_bit() { [ $(( $1 & $2 )) -ne 0 ]; }
clean_fsck() {
	if ! e2fsck -fn "$1" >"$2" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$2"; then
		echo "e2fsck -fn reported problems in $1:" >&2
		cat "$2" >&2
		fail "e2fsck $1"
	fi
}
cat_file() {
	out=$(debugfs -R "cat $2" "$1" 2>/tmp/cat.err) || {
		cat /tmp/cat.err >&2
		fail "$1: cat $2 failed"
	}
	if grep -qi 'error\|not found\|invalid\|No such file' /tmp/cat.err; then
		cat /tmp/cat.err >&2
		fail "$1: cat $2 reported an error"
	fi
	printf '%s' "$out"
}
expect_file() {
	got=$(cat_file "$1" "$2")
	[ "$got" = "$3" ] || fail "$1: $2 is '$got', want '$3'"
}
expect_gone() {
	got=$(debugfs -R "stat $2" "$1" 2>&1) || true
	if printf '%s\n' "$got" | grep -Eq 'File not found|No such file'; then
		return 0
	fi
	printf '%s\n' "$got" >&2
	fail "$1: $2 survived or debugfs gave no absence diagnostic"
}
expect_dir() {
	debugfs -R "stat $2" "$1" 2>/dev/null | grep -q 'Type: directory' ||
		fail "$1: $2 is not a directory"
}
raw_clean_orphan() {
	img=$1 label=$2 wantblocks=$3
	compat=$(u32_at "$img" $((1024 + 0x5C)))
	incompat=$(u32_at "$img" $((1024 + 0x60)))
	ro=$(u32_at "$img" $((1024 + 0x64)))
	last=$(u32_at "$img" $((1024 + 0xE8)))
	inum=$(u32_at "$img" $((1024 + 0x280)))
	has_bit "$compat" 0x1000 || fail "$label: orphan_file feature missing"
	! has_bit "$ro" 0x10000 || fail "$label: orphan_present still set"
	! has_bit "$incompat" 0x4 || fail "$label: needs_recovery still set"
	[ "$last" -eq 0 ] || fail "$label: s_last_orphan=$last"
	[ "$inum" -ge 11 ] || fail "$label: invalid orphan inode $inum"
	rm -f /tmp/orphan.bin
	debugfs -R "dump <$inum> /tmp/orphan.bin" "$img" >/dev/null 2>/tmp/df.err || {
		cat /tmp/df.err >&2
		fail "$label: dump orphan inode $inum failed"
	}
	if grep -qi 'error\|not found\|invalid' /tmp/df.err; then
		cat /tmp/df.err >&2
		fail "$label: orphan dump reported an error"
	fi
	size=$(wc -c </tmp/orphan.bin | tr -d ' ')
	[ "$size" -eq $((wantblocks * 4096)) ] ||
		fail "$label: orphan file size $size, want $((wantblocks * 4096))"
	b=0
	while [ "$b" -lt "$wantblocks" ]; do
		magic=$(dd if=/tmp/orphan.bin bs=1 skip=$((b * 4096 + 4088)) count=4 2>/dev/null |
			od -An -tx4 | tr -d ' \n')
		[ "$magic" = "0b10ca04" ] || fail "$label: orphan block $b magic $magic"
		count=$(od -An -tu4 -v -j $((b * 4096)) -N 4088 /tmp/orphan.bin |
			tr -s ' \n' '\n' | sed '/^$/d;/^0$/d' | wc -l | tr -d ' ')
		[ "$count" -eq 0 ] || fail "$label: orphan block $b holds $count inodes"
		b=$((b + 1))
	done
}

[ -f /w/orphan.img ] && [ -f /w/small.img ] || fail "missing handoff images"
case "$mode" in
linux|goos2) ;;
*) fail "unknown mode $mode" ;;
esac
clean_fsck /w/orphan.img /tmp/orphan.fsck
clean_fsck /w/small.img /tmp/small.fsck
raw_clean_orphan /w/orphan.img "$mode-orphan" 4
raw_clean_orphan /w/small.img "$mode-small" 1

for img in /w/orphan.img /w/small.img; do
	expect_file "$img" /keep.txt 'linked sentinel'
	expect_file "$img" /dir/child.txt 'child sentinel'
	expect_file "$img" /sibling.txt 'sibling payload 0123456789abcdef'
done
expect_file /w/small.img /linux-clean.txt 'clean from linux'
expect_file /w/small.img /small.txt 'small-payload'
expect_file /w/small.img /linux-small.txt 'small from linux'
expect_gone /w/small.img /abi-a
expect_gone /w/small.img /abi-b
expect_gone /w/small.img /abi-c
expect_file /w/orphan.img /moved.txt 'kept-by-goos'
expect_file /w/orphan.img /linux-clean.txt 'linux replaced clean file'
expect_file /w/orphan.img /linux-added.txt 'created by linux'
expect_file /w/orphan.img /linux-moved.txt 'linux moved'
expect_gone /w/orphan.img /linux-live.txt
expect_gone /w/orphan.img /linux-move-src.txt
expect_gone /w/orphan.img /abi-a
expect_gone /w/orphan.img /abi-b
expect_gone /w/orphan.img /abi-c
expect_dir /w/orphan.img /dir2
if [ "$mode" = goos2 ]; then
	expect_file /w/orphan.img /goos2.txt 'goos-after-linux'
else
	expect_gone /w/orphan.img /goos2.txt
fi
echo "orphan roundtrip $mode: e2fsck -fn clean, orphan_present clear, orphan file empty, expected files and types verified"
