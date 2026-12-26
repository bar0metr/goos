#!/bin/sh
# Runs inside the pinned Alpine container (see check-sparse-super2.sh).
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs" >&2; exit 1; }
fail() { echo "check-sparse-super2: $*" >&2; exit 1; }
u16() { dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d ' \n'; }
u32() { dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'; }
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
expect_absent() {
	out=$(debugfs -R "stat $2" "$1" 2>&1 || true)
	printf '%s\n' "$out" | grep -qi 'File not found\|No such file' || fail "$1: $2 unexpectedly exists"
}
# check_image LABEL PROFILE S0 S1 BPG
check_image() {
	label=$1 want=$2 s0=$3 s1=$4 bpg=$5
	img="/w/$label.img"
	blocks=$(u32 "$img" $((1024 + 0x04)))
	guessed_bpg=$(u32 "$img" $((1024 + 0x20)))
	[ "$guessed_bpg" = "$bpg" ] || fail "$img: bpg $guessed_bpg, want $bpg"
	compat=$(u32 "$img" $((1024 + 0x5C)))
	incompat=$(u32 "$img" $((1024 + 0x60)))
	ro=$(u32 "$img" $((1024 + 0x64)))
	state=$(u16 "$img" $((1024 + 0x3A)))
	has "$compat" 0x200 || fail "$img: sparse_super2 missing"
	! has "$ro" 0x1 || fail "$img: sparse_super classic unexpectedly set"
	[ "$(u32 "$img" $((1024 + 0x24C)))" = "$s0" ] || fail "$img: backup_bgs[0] not $s0"
	[ "$(u32 "$img" $((1024 + 0x250)))" = "$s1" ] || fail "$img: backup_bgs[1] not $s1"
	if [ "$want" = gdt ]; then
		has "$ro" 0x10 || fail "$img: uninit_bg missing"
		! has "$ro" 0x400 || fail "$img: metadata_csum appeared on GDT_CSUM image"
		! has "$incompat" 0x80 || fail "$img: 64bit appeared on GDT_CSUM image"
	else
		has "$ro" 0x400 || fail "$img: metadata_csum missing"
		! has "$ro" 0x10 || fail "$img: uninit_bg unexpected"
		has "$incompat" 0x80 || fail "$img: 64bit missing"
	fi
	has "$state" 0x1 || fail "$img: valid state bit clear after clean unmount"
	! has "$incompat" 0x4 || fail "$img: needs_recovery remains set after clean unmount"
	[ "$(u32 "$img" $((1024 + 0xE8)))" = 0 ] || fail "$img: s_last_orphan not zero"
	# Actual backup copies must still exist at the slot groups and carry the
	# same sparse_super2 slots/group identity (backups intentionally lag the
	# primary counters, so only identity/placement is asserted here).
	for g in "$s0" "$s1"; do
		[ "$g" != 0 ] || continue
		off=$((g * bpg * 4096))
		[ "$(u16 "$img" $((off + 0x38)))" = 61267 ] || fail "$img: backup magic missing at group $g"
		[ "$(u16 "$img" $((off + 0x5A)))" = "$g" ] || fail "$img: backup group $g block_group_nr wrong"
		[ "$(u32 "$img" $((off + 0x24C)))" = "$s0" ] || fail "$img: backup group $g slot0 wrong"
		[ "$(u32 "$img" $((off + 0x250)))" = "$s1" ] || fail "$img: backup group $g slot1 wrong"
		[ "$(u16 "$img" $((off + 0x38)))" != 0 ] || fail "$img: backup magic zero at group $g"
	done
	expect_file "$img" /keep.txt 'control sentinel'
	expect_file "$img" /dir/child.txt 'control child'
	expect_file "$img" /qa-dir/renamed.txt 'sparse2-goos'
	expect_file "$img" /truncated.txt 'tiny'
	expect_dir "$img" /qa-dir
	expect_absent "$img" /qa-dir/child.txt
	expect_absent "$img" /unlinked.txt
	[ "$blocks" -gt 0 ] || fail "$img: zero block count"
	echo "sparse2 VM image $label ($want, slots $s0,$s1): profile, slots, clean state, backup identity and expected tree verified"
}
for img in s2 s2g diff diffg zero zerog; do [ -s "/w/$img.img" ] || fail "missing /w/$img.img"; done
clean /w/s2.img; clean /w/s2g.img; clean /w/diff.img; clean /w/diffg.img; clean /w/zero.img; clean /w/zerog.img
check_image s2 csum 1 7 4096
check_image s2g gdt 1 7 4096
check_image diff csum 1 10 1024
check_image diffg gdt 1 10 1024
check_image zero csum 0 0 2048
check_image zerog gdt 0 0 2048
echo "sparse_super2 VM images: e2fsck -fn clean; both profiles, explicit outside-classic and zero-backup controls, GoOS operation tree verified"
