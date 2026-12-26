#!/bin/sh
# Runs inside the pinned Alpine container (see check-sparse-super2-roundtrip.sh).
set -eu
mode=${1:-?mode required}
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs" >&2; exit 1; }
fail() { echo "check-sparse-super2-roundtrip: $*" >&2; exit 1; }
u16() { dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d " \n"; }
u32() { dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d " \n"; }
hex4() { dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tx1 | tr -d " \n"; }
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
ds_sha() {
	err=$1.cat.err
	debugfs -R "cat $2" "$1" 2>"$err" | sha256sum | awk '{print $1}'
	if grep -qi 'error\|not found\|No such file\|invalid' "$err"; then cat "$err" >&2; fail "debugfs cat $2 failed in $1"; fi
}
expect_fill() { # img path size sha
	st=$(debugfs -R "stat $2" "$1" 2>/dev/null || true)
	printf '%s\n' "$st" | grep -q "Size: $3" || { printf '%s\n' "$st" >&2; fail "$1: $2 size is not $3"; }
	got=$(ds_sha "$1" "$2")
	[ "$got" = "$4" ] || fail "$1: $2 sha256=$got, want $4"
}
profile() { # img want csum|gdt
	img=$1 want=$2
	blocks=$(u32 "$img" $((1024 + 0x04)))
	bpg=$(u32 "$img" $((1024 + 0x20)))
	desc=$(u16 "$img" $((1024 + 0xFE)))
	if [ "$desc" = 0 ]; then desc=32; fi
	[ "$blocks" = 10856 ] && [ "$bpg" = 1024 ] || fail "$img: geometry changed ($blocks/$bpg)"
	[ "$desc" = "$([ "$want" = csum ] && echo 64 || echo 32)" ] || fail "$img: descriptor size $desc for $want"
	compat=$(u32 "$img" $((1024 + 0x5C)))
	incompat=$(u32 "$img" $((1024 + 0x60)))
	ro=$(u32 "$img" $((1024 + 0x64)))
	has "$compat" 0x200 || fail "$img: sparse_super2 missing"
	! has "$ro" 0x1 || fail "$img: sparse_super classic unexpectedly set"
	[ "$(u32 "$img" $((1024 + 0x24C)))" = 1 ] || fail "$img: backup_bgs[0] not 1"
	[ "$(u32 "$img" $((1024 + 0x250)))" = 10 ] || fail "$img: backup_bgs[1] not 10"
	if [ "$want" = gdt ]; then
		has "$ro" 0x10 || fail "$img: uninit_bg missing"
		! has "$ro" 0x400 || fail "$img: metadata_csum on GDT_CSUM image"
		! has "$incompat" 0x80 || fail "$img: 64bit on GDT_CSUM image"
	else
		has "$ro" 0x400 || fail "$img: metadata_csum missing"
		! has "$ro" 0x10 || fail "$img: uninit_bg unexpected"
		has "$incompat" 0x80 || fail "$img: 64bit missing"
	fi
	# Backup copies at groups 1 and 10 remain identifiable across Linux/GoOS.
	for g in 1 10; do
		off=$((g * bpg * 4096))
		[ "$(u16 "$img" $((off + 0x38)))" = 61267 ] || fail "$img: backup magic missing in group $g"
		[ "$(u16 "$img" $((off + 0x5A)))" = "$g" ] || fail "$img: backup group $g block_group_nr wrong"
		[ "$(u32 "$img" $((off + 0x24C)))" = 1 ] || fail "$img: backup group $g slot0 wrong"
		[ "$(u32 "$img" $((off + 0x250)))" = 10 ] || fail "$img: backup group $g slot1 wrong"
	done
}
expect_stage_files() { # mode img
	m=$1; img=$2
	expect_dir "$img" /dir
	expect_file "$img" /keep.txt 'control sentinel'
	expect_file "$img" /dir/child.txt 'control child'
	expect_file "$img" /linux1.txt 'created by linux1'
	expect_file "$img" /linux-dir/child.txt 'linux child'
	expect_fill "$img" /linux1-fill.bin 12582912 cfadd44a103cbd6d5726fa07b27d7aad2f67ed3930ff96901c486a5beaf7e723
	if [ "$m" != linux1 ]; then
		expect_file "$img" /goos1.txt 'created by goos1'
		expect_file "$img" /goos-dir/child.txt 'goos1 child'
	fi
	if [ "$m" = linux2 ] || [ "$m" = goos2 ] || [ "$m" = recover ] || [ "$m" = remount ]; then
		expect_file "$img" /linux2.txt 'created by linux2'
		expect_fill "$img" /linux2-fill.bin 8388608 2daeb1f36095b44b318410b3f4e8b5d989dcc7bb023d1426c492dab0a3053e74
	fi
	if [ "$m" = goos2 ] || [ "$m" = recover ] || [ "$m" = remount ]; then
		expect_file "$img" /goos2.txt 'created by goos2'
	fi
	if [ "$m" = recover ] || [ "$m" = remount ]; then
		expect_file "$img" /dirty.txt 'dirty-cut'
		expect_file "$img" /recovered.txt 'recovered'
	fi
	if [ "$m" = remount ]; then
		expect_file "$img" /remount.txt 'clean-remount'
	fi
}
[ -f /w/d1.img ] && [ -f /w/d2.img ] || fail "missing handoff images"
profile /w/d1.img csum
profile /w/d2.img gdt
if [ "$mode" = dirty ]; then
	for img in /w/d1.img /w/d2.img; do
		has "$(u32 "$img" $((1024 + 0x60)))" 0x4 || fail "dirty $img lacks needs_recovery"
	done
	# The journal superblock must still be live in the raw cut. Locate it from
	# the journal inode's first extent through debugfs bmap.
	j1=$(debugfs -R 'bmap <8> 0' /w/d1.img 2>/dev/null | tail -n 1 | tr -d ' \r\n')
	j2=$(debugfs -R 'bmap <8> 0' /w/d2.img 2>/dev/null | tail -n 1 | tr -d ' \r\n')
	case "$j1" in ''|*[!0-9]*) fail "dirty d1 journal block not numeric: '$j1'" ;; esac
	case "$j2" in ''|*[!0-9]*) fail "dirty d2 journal block not numeric: '$j2'" ;; esac
	for pair in "d1.img:$j1" "d2.img:$j2"; do
		img="/w/${pair%%:*}"; jb=${pair##*:}
		[ "$(hex4 "$img" $((jb * 4096)))" = c03b3998 ] || fail "dirty $img lacks journal magic at $jb"
		start=$(hex4 "$img" $((jb * 4096 + 0x1C)))
		[ "$start" != 00000000 ] || fail "dirty $img journal s_start is zero"
	done
	echo "sparse2 roundtrip dirty: raw needs_recovery and live journal preserved; recovery checked separately"
	exit 0
fi
clean /w/d1.img
clean /w/d2.img
for img in /w/d1.img /w/d2.img; do
	! has "$(u32 "$img" $((1024 + 0x60)))" 0x4 || fail "$img: needs_recovery remains after clean unmount"
	has "$(u16 "$img" $((1024 + 0x3A)))" 0x1 || fail "$img: valid state bit clear"
done
expect_stage_files "$mode" /w/d1.img
expect_stage_files "$mode" /w/d2.img
if [ "$mode" = recover ]; then
	# Explicit external backup recovery on disposable copies: damage the
	# primary superblock and repair with verified backup block 1024 -B 4096.
	for prof in d1 d2; do
		cp "/w/$prof.img" "/w/external-$prof-repair.img"
		dd if=/dev/zero of="/w/external-$prof-repair.img" bs=1 seek=1024 count=1024 conv=notrunc 2>/dev/null
		rc=0
		e2fsck -f -y -b 1024 -B 4096 "/w/external-$prof-repair.img" >"/w/external-$prof.log" 2>&1 || rc=$?
		case "$rc" in 0|1|2) ;; *) cat "/w/external-$prof.log" >&2; fail "external backup recovery $prof exit $rc" ;; esac
		clean "/w/external-$prof-repair.img"
		expect_stage_files recover "/w/external-$prof-repair.img"
		echo "sparse2 roundtrip external backup $prof: -b 1024 -B 4096 exit=$rc, e2fsck -fn clean and expected recover-stage tree verified"
	done
fi
echo "sparse2 roundtrip $mode: e2fsck -fn clean, profile slots [1,10], backup identity and expected per-stage files verified"
