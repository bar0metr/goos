#!/bin/sh
# M8c mutations checker. Exports the fixed sparse_super2 inventory from the
# Go tests and verifies it with raw/metadata/manifest checks plus pinned
# e2fsprogs 1.47.2 inside Docker:
#
#   clean-sparse-csum.img       cleanly unmounted sparse-super2 (CRC32C) work
#   clean-sparse-gdt.img        cleanly unmounted sparse-super2-gdt (GDT_CSUM)
#   old-sparse-csum.img         CRC32C cut at F1+1 (incomplete, old tree)
#   committed-sparse-csum.img   CRC32C cut at F2+1 (commit durable, home old)
#   old-sparse-gdt.img          GDT_CSUM cut at F1+1 (incomplete, old tree)
#   committed-sparse-gdt.img    GDT_CSUM cut at F2+1 (commit durable, home old)
#
# Each case has <name>.manifest.tsv (independently predeclared tree) and
# <name>.meta. For every dirty case e2fsck -fy replays a disposable copy, the
# recovery-only diagnostic allowlist applies, e2fsck -fn and a full debugfs
# tree equal the predeclared manifest are required, a second recovery pass is
# clean, and a fresh replay from the untouched raw cut reaches the same tree.
# For both clean profiles an explicit external backup recovery
# (e2fsck -f -y -b 4096 -B 4096 on a damaged disposable copy) is proven,
# together with a wrong-location control (-b 8192) and a no-backup control
# from testdata/sparse2-zero.img.gz.
#
# usage:
#   check-sparse-super2-mutations.sh [EVIDENCE_DIR]     export fresh and verify
#   check-sparse-super2-mutations.sh --verify-export DIR verify a prepared export
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
usage() {
	echo "usage: check-sparse-super2-mutations.sh [EVIDENCE_DIR] | check-sparse-super2-mutations.sh --verify-export EXPORT_DIR" >&2
	exit 2
}
mode="export"
work=
case "${1:-}" in
--verify-export)
	[ $# -eq 2 ] || usage
	mode=verify
	work=$2
	[ -d "$work" ] || { echo "check-sparse-super2-mutations: export directory missing: $work" >&2; exit 1; }
	;;
"")
	[ $# -eq 0 ] || usage
	work=$(mktemp -d "${TMPDIR:-/tmp}/goos-sparse2-mutations.XXXXXX")
	trap 'rm -rf "$work"' EXIT
	;;
*)
	[ $# -eq 1 ] || usage
	work=$1
	mkdir -p "$work" || { echo "check-sparse-super2-mutations: cannot create $work" >&2; exit 1; }
	;;
esac
work=$(cd "$work" && pwd)
for tool in docker python3 gzip tar; do
	command -v "$tool" >/dev/null || { echo "check-sparse-super2-mutations: $tool not found; this gate cannot be skipped" >&2; exit 1; }
done
CASES="clean-sparse-csum clean-sparse-gdt old-sparse-csum old-sparse-gdt committed-sparse-csum committed-sparse-gdt"
stage=$(mktemp -d "${TMPDIR:-/tmp}/goos-sparse2-mutations-stage.XXXXXX")
trap 'rm -rf "$stage" ${work_tmp:-}' EXIT
# Keep a private temporary export from being lost before EXIT cleanup.
case "${1:-}" in
"") work_tmp=$work ;;
esac

if [ "$mode" = export ]; then
	(cd "$repo" && GOOS_EXT4_SPARSE_EXPORT="$work" go test -count=1 -run '^TestQASparseSuper2ExportImages$' ./userspace/ext4)
fi
for name in $CASES; do
	for ext in img manifest.tsv meta; do
		[ -s "$work/$name.$ext" ] || { echo "check-sparse-super2-mutations: inventory missing: $name.$ext" >&2; exit 1; }
	done
done
python3 "$here/check-sparse-super2-mutations-raw.py" "$work" "$repo/userspace/ext4/testdata"
# Hashes are written outside the evidence directory when verifying an export.
before_file="$stage/before.sha256"
after_file="$stage/after.sha256"
: >"$before_file"
for name in $CASES; do
	printf '%s  %s.img\n' "$(python3 -c 'import hashlib,sys;print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest())' "$work/$name.img")" "$name" >>"$before_file"
done
# Stage exactly what verification needs. The no-backup control comes from the
# pinned sparse2-zero fixture; a wrong slot there fails the precondition.
zero_gz="$repo/userspace/ext4/testdata/sparse2-zero.img.gz"
[ -s "$zero_gz" ] || { echo "check-sparse-super2-mutations: missing $zero_gz (run make-sparse-super2-fixtures.sh first)" >&2; exit 1; }
gzip -dc "$zero_gz" >"$stage/no-backup-zero.img"
files=""
for name in $CASES; do
	for ext in img manifest.tsv meta; do
		cp "$work/$name.$ext" "$stage/$name.$ext"
		files="$files $name.$ext"
	done
done
# shellcheck disable=SC2016
inner='
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2; exit 1; }
e2fsck -V 2>&1 | grep -q "^e2fsck 1.47.2 " || { echo "unexpected e2fsck: $(e2fsck -V 2>&1 | head -1)" >&2; exit 1; }
mkdir -p /w && cd /w && gzip -dc | tar xf -
CASES="$*"
fail() { echo "check-sparse-super2-mutations: $*" >&2; exit 1; }
u16le() { dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d " \n"; }
u32le() { dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d " \n"; }
hex2() { dd if="$1" bs=1 skip="$2" count="$3" 2>/dev/null | od -An -tx1 | tr -d " \n"; }
sha() { sha256sum "$1" | awk "{print \$1}"; }
block_sha() { dd if="$1" bs=4096 skip="$2" count=1 2>/dev/null | sha256sum | awk "{print \$1}"; }
meta() {
	n=$(grep -c "^$2=" "$1" || true)
	[ "$n" = 1 ] || fail "inventory: $1 has $n values for $2, want exactly 1"
	sed -n "s/^$2=//p" "$1"
}
expect_meta() {
	got=$(meta "$1" "$2")
	[ "$got" = "$3" ] || fail "$4: $1 meta $2=$got, want $3"
}
clean() {
	if ! e2fsck -fn "$1" >"$1.fsck" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1.fsck"; then
		echo "e2fsck -fn reported problems in $1:" >&2
		cat "$1.fsck" >&2
		fail "clean e2fsck -fn failed for $1"
	fi
}
same() {
	rm -rf "$1.tree" && mkdir "$1.tree"
	debugfs -R "rdump / $1.tree" "$1" >/dev/null 2>"$1.debugfs"
	rm -rf "$1.tree/lost+found"
	(cd "$1.tree" && find . -mindepth 1 | LC_ALL=C sort | while IFS= read -r p; do
		if [ -L "$p" ]; then printf "symlink\t%s\t%s\n" "$p" "$(readlink "$p")";
		elif [ -d "$p" ]; then printf "dir\t%s\n" "$p";
		else printf "file\t%s\t%s\t%s\n" "$p" "$(stat -c %s "$p")" "$(sha256sum <"$p" | cut -d" " -f1)"; fi
	done) >"$1.linux.tsv"
	if ! cmp -s "$1.linux.tsv" "$2"; then
		echo "debugfs tree differs from the predeclared manifest for $1:" >&2
		diff "$2" "$1.linux.tsv" | head -30 >&2
		fail "debugfs tree mismatch for $1"
	fi
}
recovery_allowlist() {
	grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" -e ": recovering journal" \
		-e "^Superblock needs_recovery flag is clear, but journal has data\.$" \
		-e "^Run journal anyway\? yes$" \
		-e "^$" -e ": \*\*\*\*\* FILE SYSTEM WAS MODIFIED \*\*\*\*\*$" \
		-e "^Clearing orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" \
		-e "^Truncating orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" "$1"
}
for name in $CASES; do
	case "$name" in
	clean-sparse-csum|clean-sparse-gdt) kind=clean ;;
	old-sparse-csum|old-sparse-gdt) kind=incomplete ;;
	committed-sparse-csum|committed-sparse-gdt) kind=committed ;;
	*) fail "unknown required case $name" ;;
	esac
	IMG="$name.img"; MAN="$name.manifest.tsv"; META="$name.meta"
	[ -s "$IMG" ] && [ -s "$MAN" ] && [ -s "$META" ] || fail "inventory missing for $name"
	echo "check-sparse-super2-mutations: verifying $name ($kind)"
	expect_meta "$META" case "$name" "$name"
	expect_meta "$META" kind "$kind" "$name"
	raw_before=$(sha "$IMG")
	if [ "$kind" = clean ]; then
		clean "$IMG"
		same "$IMG" "$MAN"
		raw_after=$(sha "$IMG")
		[ "$raw_before" = "$raw_after" ] || fail "$name: raw image was modified during verification"
		echo "check-sparse-super2-mutations: PASS $name: raw sha256=$raw_before unchanged; e2fsck -fn clean; debugfs tree equals predeclared clean manifest"
		continue
	fi
	# First replay from the raw cut.
	cp "$IMG" "recovered-$name.img"
	rc=0
	e2fsck -fy "recovered-$name.img" >"$name.replay" 2>&1 || rc=$?
	[ "$rc" -le 1 ] || { cat "$name.replay" >&2; fail "$name: e2fsck -fy exit $rc"; }
	if recovery_allowlist "$name.replay"; then
		echo "e2fsck -fy diagnostics outside the recovery-only allowlist for $name:" >&2
		cat "$name.replay" >&2
		fail "$name: unexpected e2fsck -fy diagnostic"
	fi
	grep -q ": recovering journal" "$name.replay" || fail "$name: e2fsck -fy did not report recovering journal"
	clean "recovered-$name.img"
	same "recovered-$name.img" "$MAN"
	if [ "$kind" = committed ]; then
		want_b=$(meta "$META" sb_post_free_blocks); want_i=$(meta "$META" sb_post_free_inodes)
	else
		want_b=$(meta "$META" sb_pre_free_blocks); want_i=$(meta "$META" sb_pre_free_inodes)
	fi
	got_b=$(u32le "recovered-$name.img" $((1024 + 0x0C)))
	got_i=$(u32le "recovered-$name.img" $((1024 + 0x10)))
	[ "$got_b" = "$want_b" ] || fail "$name: post-recovery free blocks $got_b, want $want_b"
	[ "$got_i" = "$want_i" ] || fail "$name: post-recovery free inodes $got_i, want $want_i"
	[ $(( $(u32le "recovered-$name.img" $((1024 + 0x60))) & 0x4 )) -eq 0 ] || fail "$name: needs_recovery remains after e2fsck -fy"
	# Second e2fsck pass on the recovered copy must be a clean no-op.
	rc=0
	e2fsck -fy "recovered-$name.img" >"$name.second-pass" 2>&1 || rc=$?
	[ "$rc" -eq 0 ] || { cat "$name.second-pass" >&2; fail "$name: second e2fsck -fy exit $rc"; }
	clean "recovered-$name.img"
	same "recovered-$name.img" "$MAN"
	# A fresh replay from the untouched raw cut must reach the same tree.
	cp "$IMG" "replay2-$name.img"
	rc=0
	e2fsck -fy "replay2-$name.img" >"$name.replay2" 2>&1 || rc=$?
	[ "$rc" -le 1 ] || { cat "$name.replay2" >&2; fail "$name: second raw replay exit $rc"; }
	clean "replay2-$name.img"
	same "replay2-$name.img" "$MAN"
	raw_after=$(sha "$IMG")
	[ "$raw_before" = "$raw_after" ] || fail "$name: raw image was modified during verification"
	echo "check-sparse-super2-mutations: PASS $name: raw sha256=$raw_before unchanged; e2fsck -fy recovered journal; $kind tree equals predeclared manifest; free blocks/inodes=$want_b/$want_i; second pass clean and fresh replay reaches same tree"
done
# Explicit external backup recovery and negative location controls on
# disposable copies of clean exports. Never mutate the original export.
external_backup() {
	profile=$1
	img="clean-sparse-$profile.img"
	man="clean-sparse-$profile.manifest.tsv"
	cp "$img" "external-damaged-$profile.img"
	dd if=/dev/zero of="external-damaged-$profile.img" bs=1 seek=1024 count=1024 conv=notrunc 2>/dev/null
	[ "$(sha "external-damaged-$profile.img")" != "$(sha "$img")" ] || fail "external $profile: primary damage did not change the copy"
	[ "$(u16le "external-damaged-$profile.img" $((1024 + 0x38)))" != 61267 ] || fail "external $profile: damaged copy still has primary magic"
	cp "external-damaged-$profile.img" "external-repair-$profile.img"
	rc=0
	e2fsck -f -y -b 4096 -B 4096 "external-repair-$profile.img" >"external-repair-$profile.log" 2>&1 || rc=$?
	case "$rc" in
	0|1|2) ;;
	*) cat "external-repair-$profile.log" >&2; fail "external $profile: e2fsck -b 4096 -B 4096 exit $rc (bits outside corrected/no-error)" ;;
	esac
	clean "external-repair-$profile.img"
	same "external-repair-$profile.img" "$man"
	[ "$(sha "external-damaged-$profile.img")" != "$(sha "external-repair-$profile.img")" ] || fail "external $profile: repaired copy equals damaged copy"
	echo "check-sparse-super2-mutations: PASS external-backup-$profile: explicit backup block 4096 -B 4096 exit=$rc (corrected bits), e2fsck -fn clean, debugfs tree equals clean manifest; repaired copy differs from preserved damaged copy"
	# Wrong-location control: block 8192 is not a backup superblock.
	cp "external-damaged-$profile.img" "external-wrong-$profile.img"
	rc=0
	e2fsck -f -y -b 8192 -B 4096 "external-wrong-$profile.img" >"external-wrong-$profile.log" 2>&1 || rc=$?
	[ "$rc" -ne 0 ] || { cat "external-wrong-$profile.log" >&2; fail "external $profile: wrong-location -b 8192 unexpectedly exited 0"; }
	if e2fsck -fn "external-wrong-$profile.img" >/dev/null 2>&1; then
		fail "external $profile: wrong-location control unexpectedly left a clean filesystem"
	fi
	echo "check-sparse-super2-mutations: PASS wrong-location-$profile: -b 8192 exit=$rc nonzero and copy remains unclean; diagnostic: $(grep -m1 -E "Bad magic|magic number|not found|Invalid" "external-wrong-$profile.log" || true)"
}
external_backup csum
external_backup gdt
# No-backup fixture control: sparse2-zero has slots [0,0] and no copy in any
# group; explicit backup repair must fail and leave the damaged copy unclean.
[ -s no-backup-zero.img ] || fail "no-backup-zero.img missing"
[ "$(u32le no-backup-zero.img $((1024 + 0x24C)))" = 0 ] && [ "$(u32le no-backup-zero.img $((1024 + 0x250)))" = 0 ] || fail "no-backup-zero positive precondition: slots not [0,0]"
[ "$(u16le no-backup-zero.img $((2048 * 4096 + 0x38)))" != 61267 ] || fail "no-backup-zero positive precondition: group1 unexpectedly has a superblock copy"
cp no-backup-zero.img no-backup-damaged.img
dd if=/dev/zero of=no-backup-damaged.img bs=1 seek=1024 count=1024 conv=notrunc 2>/dev/null
rc=0
e2fsck -f -y -b 2048 -B 4096 no-backup-damaged.img >no-backup.log 2>&1 || rc=$?
[ "$rc" -ne 0 ] || { cat no-backup.log >&2; fail "no-backup control: explicit backup repair unexpectedly exited 0"; }
if e2fsck -fn no-backup-damaged.img >/dev/null 2>&1; then fail "no-backup control unexpectedly left a clean filesystem"; fi
echo "check-sparse-super2-mutations: PASS no-backup-control: sparse2-zero slots [0,0], -b 2048 exit=$rc nonzero and copy remains unclean"
echo "check-sparse-super2-mutations: PASS all six cases, explicit backup recovery for csum/gdt, wrong-location and no-backup controls"
'
# shellcheck disable=SC2086
if ! tar -C "$stage" -cf - $files no-backup-zero.img | gzip -c | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c "$inner" sh $CASES >"$stage/verify.log" 2>&1; then
	cat "$stage/verify.log" >&2
	exit 1
fi
cat "$stage/verify.log"
: >"$after_file"
for name in $CASES; do
	printf '%s  %s.img\n' "$(python3 -c 'import hashlib,sys;print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest())' "$work/$name.img")" "$name" >>"$after_file"
done
if ! cmp -s "$before_file" "$after_file"; then
	echo "check-sparse-super2-mutations: raw images changed on the host during verification:" >&2
	diff "$before_file" "$after_file" >&2 || true
	exit 1
fi
echo "check-sparse-super2-mutations: host raw SHA-256 before/after equal; raw exports preserved in $work"
cat "$after_file"
exit 0
