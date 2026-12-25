#!/bin/sh
# M8b corrective R1 checker. It exports the fixed inventory of clean and
# deterministic first-use crash cuts from the Go tests and verifies every
# case with pinned e2fsprogs 1.47.2 inside Docker:
#
#   clean-uninit.img                 cleanly unmounted uninit-32 clean control
#   old-uninit-32.img                uninit-32 cut at F1+1 (incomplete, old tree)
#   old-uninit-wide.img              uninit-wide cut at F1+1 (incomplete, old tree)
#   committed-uninit-32.img          uninit-32 cut at F2+1 (commit durable, no home write)
#   committed-uninit-wide.img        uninit-wide cut at F2+1 (commit durable, no home write)
#
# Each case has <name>.manifest.tsv (the independently predeclared expected
# tree) and <name>.meta (target sequence, journal tag width/checksum mode,
# target window, F1/commit/F2/first-home event indices, physical target
# descriptor/commit blocks and their SHA-256, pre/post group and superblock
# counts, inode and block placement).
#
# For every case the checker records raw SHA-256 before and after, requires
# raw inputs to stay unchanged, validates the raw profile (descriptor size,
# feature bits, journal features/start) from bytes, verifies the raw target
# descriptor/commit blocks and the raw old home state, runs e2fsck -fy on a
# copy of each dirty case (with a strict recovery-only diagnostic allowlist),
# requires e2fsck -fn clean and a full debugfs tree equal to the
# predeclared manifest, checks exact payload/sentinel bytes, inode numbers,
# extents/block placement, lazy group post-state and allocation bits.
# Committed cases must show a raw pre-state and a post-recovery new tree
# (actual journal replay), not merely needs_recovery.
#
# usage:
#   check-uninit-mutations.sh [EVIDENCE_DIR]     export fresh and verify;
#                                               EVIDENCE_DIR is kept when given
#   check-uninit-mutations.sh --verify-export DIR verify a prepared export
#                                               (used on disposable copies by
#                                               check-uninit-mutations-negative.sh)
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
usage() {
	echo "usage: check-uninit-mutations.sh [EVIDENCE_DIR] | check-uninit-mutations.sh --verify-export EXPORT_DIR" >&2
	exit 2
}
mode=export
work=
case "${1:-}" in
--verify-export)
	[ $# -eq 2 ] || usage
	mode=verify
	work=$2
	[ -d "$work" ] || {
		echo "check-uninit-mutations: export directory missing: $work" >&2
		exit 1
	}
	;;
"")
	[ $# -eq 0 ] || usage
	work=$(mktemp -d "${TMPDIR:-/tmp}/goos-uninit-mutations.XXXXXX")
	trap 'rm -rf "$work"' EXIT
	;;
*)
	[ $# -eq 1 ] || usage
	work=$1
	mkdir -p "$work" || {
		echo "check-uninit-mutations: cannot create $work" >&2
		exit 1
	}
	;;
esac
# Go test runs with the package directory as its working directory, so the
# export directory must be absolute before it is passed through the
# environment. Canonicalize every mode (relative evidence dir, --verify-export
# relative dir, or the temporary default) from the caller's directory here.
work=$(cd "$work" && pwd)
command -v docker >/dev/null || {
	echo "check-uninit-mutations: docker not found; this gate cannot be skipped" >&2
	exit 1
}
CASES="clean-uninit old-uninit-32 old-uninit-wide committed-uninit-32 committed-uninit-wide"

if [ "$mode" = export ]; then
	(cd "$repo" && GOOS_EXT4_UNINIT_EXPORT="$work" go test -count=1 -run '^TestQAUninitExportImages$' ./userspace/ext4)
fi

# Fixed inventory: every required case, manifest and metadata file must exist.
for name in $CASES; do
	for ext in img manifest.tsv meta; do
		if [ ! -s "$work/$name.$ext" ]; then
			echo "check-uninit-mutations: inventory missing: $name.$ext" >&2
			exit 1
		fi
	done
done

hash_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	else
		shasum -a 256 "$1" | awk '{print $1}'
	fi
}
host_before="$work/.raw-before.sha256"
host_after="$work/.raw-after.sha256"
: >"$host_before"
for name in $CASES; do
	printf '%s  %s.img\n' "$(hash_file "$work/$name.img")" "$name" >>"$host_before"
done

inner=$(sed -n '/^# --- M8B UNINIT MUTATIONS INNER SCRIPT BEGIN ---$/,/^# --- M8B UNINIT MUTATIONS INNER SCRIPT END ---$/p' "$0" | sed '1d;$d')


files=
for name in $CASES; do
	files="$files $name.img $name.manifest.tsv $name.meta"
done
verify_status=0
(
	# shellcheck disable=SC2086
	tar -C "$work" -cf - $files |
		gzip -c |
		docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
			sh -c "$inner" sh $CASES
) || verify_status=$?
if [ "$verify_status" -ne 0 ]; then
	echo "check-uninit-mutations: verification failed (status $verify_status)" >&2
	exit "$verify_status"
fi

: >"$host_after"
for name in $CASES; do
	printf '%s  %s.img\n' "$(hash_file "$work/$name.img")" "$name" >>"$host_after"
done
if ! cmp -s "$host_before" "$host_after"; then
	echo "check-uninit-mutations: raw images changed on the host during verification:" >&2
	diff "$host_before" "$host_after" >&2 || true
	exit 1
fi
echo "check-uninit-mutations: host raw SHA-256 before/after equal ($host_before)"
cat "$host_after"

exit 0

# --- M8B UNINIT MUTATIONS INNER SCRIPT BEGIN ---
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2; exit 1; }
mkdir -p /w && cd /w && gzip -dc | tar xf -
CASES="$*"
fail() { echo "check-uninit-mutations: $*" >&2; exit 1; }
u16le() { dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d ' \n'; }
u32le() { dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'; }
hex2() { dd if="$1" bs=1 skip="$2" count="$3" 2>/dev/null | od -An -tx1 | tr -d ' \n'; }
sha() { sha256sum "$1" | awk '{print $1}'; }
block_sha() { dd if="$1" bs=4096 skip="$2" count=1 2>/dev/null | sha256sum | awk '{print $1}'; }
gfield() { dd if="$1" bs=1 skip=$((4096 + $3 * $2 + $4)) count=2 2>/dev/null | od -An -tu2 | tr -d ' \n'; }
bitmap_first_byte() { dd if="$1" bs=4096 skip="$2" count=1 2>/dev/null | od -An -tu1 -N 1 | tr -d ' \n'; }

meta() {
	n=$(grep -c "^$2=" "$1" || true)
	[ "$n" = 1 ] || fail "inventory: $1 has $n values for $2, want exactly 1"
	sed -n "s/^$2=//p" "$1"
}
expect_meta() {
	got=$(meta "$1" "$2")
	[ "$got" = "$3" ] || fail "$4: $1 meta $2=$got, want $3"
}
hex64() { printf '%s' "$1" | grep -Eq '^[0-9a-f]{64}$'; }

expect_group() {
	img=$1 ds=$2 grp=$3 label=$4 wantfl=$5 wantfb=$6 wantfi=$7 wantud=$8 wantiu=$9
	gotfl=$(gfield "$img" "$ds" "$grp" 0x12)
	gotfb=$(gfield "$img" "$ds" "$grp" 0x0C)
	gotfi=$(gfield "$img" "$ds" "$grp" 0x0E)
	gotud=$(gfield "$img" "$ds" "$grp" 0x10)
	gotiu=$(gfield "$img" "$ds" "$grp" 0x1C)
	if [ "$gotfl" != "$wantfl" ] || [ "$gotfb" != "$wantfb" ] || [ "$gotfi" != "$wantfi" ] ||
		[ "$gotud" != "$wantud" ] || [ "$gotiu" != "$wantiu" ]; then
		fail "$label: group $grp is flags=$gotfl freeBlocks=$gotfb freeInodes=$gotfi usedDirs=$gotud itableUnused=$gotiu, want flags=$wantfl freeBlocks=$wantfb freeInodes=$wantfi usedDirs=$wantud itableUnused=$wantiu"
	fi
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
ds_sha() {
	err=$1.cat.err
	debugfs -R "cat $2" "$1" 2>"$err" | sha256sum | awk '{print $1}'
	if grep -qi 'error\|not found\|No such file\|invalid' "$err"; then
		cat "$err" >&2
		fail "debugfs cat $2 failed in $1"
	fi
}
expect_cat_sha() {
	got=$(ds_sha "$1" "$2")
	[ "$got" = "$3" ] || fail "$4: debugfs cat $2 sha256=$got, want $3"
}
ds_absent() {
	out=$(debugfs -R "stat $2" "$1" 2>&1 || true)
	if ! printf '%s\n' "$out" | grep -qi 'File not found\|No such file'; then
		printf '%s\n' "$out" >&2
		fail "$3: tree unexpectedly contains $2"
	fi
}
ds_expect() {
	out=$(debugfs -R "stat $2" "$1" 2>"$1.stat.err" || true)
	if ! printf '%s\n' "$out" | grep -q "$3"; then
		printf '%s\n' "$out" >&2
		cat "$1.stat.err" >&2
		fail "$4: debugfs stat $2 does not match '$3'"
	fi
}
bmap_expect() {
	out=$(debugfs -R "bmap <$2> 0" "$1" 2>"$1.bmap.err" | tail -n 1 | tr -d ' \r\n')
	if [ "$out" != "$3" ]; then
		cat "$1.bmap.err" >&2
		fail "$4: inode $2 logical block 0 maps to '$out', want $3"
	fi
}

baseline_manifest() {
	printf 'dir\t./dir\n'
	printf 'file\t./dir/child.txt\t15\t53d77591f91c3f4da3e9655bb3a449c2c21e34783bbf7f79d8b26fed3217d476\n'
	printf 'dir\t./dir/sub\n'
	printf 'file\t./dir/sub/leaf.txt\t15\t4e7267fd5c54130fe83e69920d63e38117957e56f9172965b8db27c75a3c1a96\n'
	printf 'file\t./file-0.txt\t13\t866149b0dc2a426431dfd2a347e17e637e11bdcbcca7e5bccb47af7f28d0d708\n'
	printf 'file\t./file-1.txt\t13\t2840e3e634545b9fadac2b0c8438deee7c621cec19d9806cb75bfa89336fb4bf\n'
	printf 'file\t./file-2.txt\t13\te6a1e06ca25c2d97f9b30875d8c9f0fcfe802a3e0aae1d947d8edf9a977ea976\n'
	printf 'file\t./file-3.txt\t13\t191e492c5f7b5ff65e5f9793c2e3142863536ff642653f43772e4966b23d3014\n'
	printf 'file\t./file-4.txt\t13\tb29934614a195cd46db55241f42dafa61fea9998eb277a99a9284062b3c6c81a\n'
	printf 'file\t./file-5.txt\t13\t2a292f43fa37e82bb763f7417e18f111e2eb292007983242260b8ce166b42cbb\n'
	printf 'file\t./file-6.txt\t13\t4a7e80f73b729fcd4a3509ec55081081dbc22dd3665b1252673e4aca3c3408bc\n'
	printf 'file\t./file-7.txt\t13\t73686657a1e65eaaad8f7291975a1337f275f389d81a2bf8d1f4b200640a7cc0\n'
	printf 'file\t./keep.txt\t16\t89a301d6cb2e471139480ddabebc33708273075691b5d53b5fe2f8429efeb030\n'
}
expected_manifest() {
	baseline_manifest
	case "$1" in
	clean)
		printf 'dir\t./qa-export-dir\n'
		printf 'file\t./qa-export-dir/payload\t24\t6fcb51a3b36b674c46131b29e5800d47eed8c93a31124e075326899d6f249cfb\n'
		;;
	committed)
		printf 'dir\t./qa-crash-export\n'
		printf 'file\t./qa-crash-export/payload\t21\t894912b8ae2bfb62d102027322b88d06a4038161b0d390c4ac54fc6414447029\n'
		;;
	incomplete) : ;;
	*) fail "unknown manifest kind $1" ;;
	esac
}
sentinels() {
	label=$1
	expect_cat_sha "$IMG" /keep.txt 89a301d6cb2e471139480ddabebc33708273075691b5d53b5fe2f8429efeb030 "$label sentinel /keep.txt"
	expect_cat_sha "$IMG" /dir/child.txt 53d77591f91c3f4da3e9655bb3a449c2c21e34783bbf7f79d8b26fed3217d476 "$label sentinel /dir/child.txt"
	expect_cat_sha "$IMG" /dir/sub/leaf.txt 4e7267fd5c54130fe83e69920d63e38117957e56f9172965b8db27c75a3c1a96 "$label sentinel /dir/sub/leaf.txt"
	expect_cat_sha "$IMG" /file-0.txt 866149b0dc2a426431dfd2a347e17e637e11bdcbcca7e5bccb47af7f28d0d708 "$label sentinel /file-0.txt"
	expect_cat_sha "$IMG" /file-1.txt 2840e3e634545b9fadac2b0c8438deee7c621cec19d9806cb75bfa89336fb4bf "$label sentinel /file-1.txt"
	expect_cat_sha "$IMG" /file-2.txt e6a1e06ca25c2d97f9b30875d8c9f0fcfe802a3e0aae1d947d8edf9a977ea976 "$label sentinel /file-2.txt"
	expect_cat_sha "$IMG" /file-3.txt 191e492c5f7b5ff65e5f9793c2e3142863536ff642653f43772e4966b23d3014 "$label sentinel /file-3.txt"
	expect_cat_sha "$IMG" /file-4.txt b29934614a195cd46db55241f42dafa61fea9998eb277a99a9284062b3c6c81a "$label sentinel /file-4.txt"
	expect_cat_sha "$IMG" /file-5.txt 2a292f43fa37e82bb763f7417e18f111e2eb292007983242260b8ce166b42cbb "$label sentinel /file-5.txt"
	expect_cat_sha "$IMG" /file-6.txt 4a7e80f73b729fcd4a3509ec55081081dbc22dd3665b1252673e4aca3c3408bc "$label sentinel /file-6.txt"
	expect_cat_sha "$IMG" /file-7.txt 73686657a1e65eaaad8f7291975a1337f275f389d81a2bf8d1f4b200640a7cc0 "$label sentinel /file-7.txt"
}
post_group_state() {
	# IMG, NAME, DS, BB, IB, POST_SB already set.
	expect_group "$IMG" "$DS" 4 "$NAME post-recovery group4" 0 4094 1022 1 1022
	expect_group "$IMG" "$DS" 6 "$NAME post-recovery group6" 3 4096 1024 0 1024
	[ "$(u32le "$IMG" $((1024 + 0x0C)))" = "$POST_SB" ] || fail "$NAME: post-recovery superblock freeBlocks=$(u32le "$IMG" $((1024 + 0x0C))), want $POST_SB"
	[ "$(u32le "$IMG" $((1024 + 0x10)))" = 8166 ] || fail "$NAME: post-recovery superblock freeInodes=$(u32le "$IMG" $((1024 + 0x10))), want 8166"
	[ $(( $(bitmap_first_byte "$IMG" "$BB") & 3 )) -eq 3 ] || fail "$NAME: post-recovery group 4 block bitmap does not mark blocks 16384/16385 allocated"
	[ $(( $(bitmap_first_byte "$IMG" "$IB") & 3 )) -eq 3 ] || fail "$NAME: post-recovery group 4 inode bitmap does not mark inodes 4097/4098 allocated"
}
pre_group_state() {
	# raw old home state or post-fy incomplete state; IMG, NAME, DS set.
	expect_group "$IMG" "$DS" 4 "$NAME pre-state group4" 3 4096 1024 0 1024
	expect_group "$IMG" "$DS" 6 "$NAME pre-state group6" 3 4096 1024 0 1024
	[ "$(u32le "$IMG" $((1024 + 0x0C)))" = "$PRE_SB" ] || fail "$NAME: pre-state superblock freeBlocks=$(u32le "$IMG" $((1024 + 0x0C))), want $PRE_SB"
	[ "$(u32le "$IMG" $((1024 + 0x10)))" = 8168 ] || fail "$NAME: pre-state superblock freeInodes=$(u32le "$IMG" $((1024 + 0x10))), want 8168"
	[ $(( $(bitmap_first_byte "$IMG" "$BB") & 3 )) -eq 0 ] || fail "$NAME: pre-state block bitmap marks target blocks 16384/16385 allocated"
	[ $(( $(bitmap_first_byte "$IMG" "$IB") & 3 )) -eq 0 ] || fail "$NAME: pre-state inode bitmap marks target inodes 4097/4098 allocated"
}
placement_state() {
	# Post-recovery new tree: exact inode numbers, types, modes, links, sizes,
	# block placement, payload bytes and absence of the other qa directory.
	ds_expect "$IMG" "/$DIRNAME" "^Inode: 4097 " "$NAME directory inode"
	ds_expect "$IMG" "/$DIRNAME" "Type: directory" "$NAME directory type"
	ds_expect "$IMG" "/$DIRNAME" "Mode: *0755" "$NAME directory mode"
	ds_expect "$IMG" "/$DIRNAME" "Links: 2 " "$NAME directory links"
	ds_expect "$IMG" "/$DIRNAME" "User: *0 " "$NAME directory uid"
	ds_expect "$IMG" "/$DIRNAME" "Group: *0 " "$NAME directory gid"
	ds_expect "$IMG" "/$DIRNAME/payload" "^Inode: 4098 " "$NAME payload inode"
	ds_expect "$IMG" "/$DIRNAME/payload" "Type: regular" "$NAME payload type"
	ds_expect "$IMG" "/$DIRNAME/payload" "Mode: *0644" "$NAME payload mode"
	ds_expect "$IMG" "/$DIRNAME/payload" "Links: 1 " "$NAME payload links"
	ds_expect "$IMG" "/$DIRNAME/payload" "User: *0 " "$NAME payload uid"
	ds_expect "$IMG" "/$DIRNAME/payload" "Group: *0 " "$NAME payload gid"
	ds_expect "$IMG" "/$DIRNAME/payload" "Size: $PAYLOAD_SIZE" "$NAME payload size"
	expect_cat_sha "$IMG" "/$DIRNAME/payload" "$PAYLOAD_SHA" "$NAME payload"
	bmap_expect "$IMG" 4097 16384 "$NAME directory block placement"
	bmap_expect "$IMG" 4098 16385 "$NAME payload block placement"
	sentinels "$NAME"
}
expect_group_raw() {
	label=$1
	expect_group "$IMG" "$DS" 4 "$label group4" 3 4096 1024 0 1024
	expect_group "$IMG" "$DS" 6 "$label group6" 3 4096 1024 0 1024
}

: >raw.before
for name in $CASES; do
	case "$name" in
	clean-uninit) kind=clean; profile=uninit-32 ;;
	old-uninit-32) kind=incomplete; profile=uninit-32 ;;
	old-uninit-wide) kind=incomplete; profile=uninit-wide ;;
	committed-uninit-32) kind=committed; profile=uninit-32 ;;
	committed-uninit-wide) kind=committed; profile=uninit-wide ;;
	*) fail "unknown required case $name" ;;
	esac
	case "$profile" in
	uninit-32)
		DS=32; TAG=8; JINC=1; BB=64; IB=72; IT=332
		TARGET_BLOCKS=0,1,64,72,76,332,588,16384
		PRE_SB=28129; POST_SB=28127
		;;
	uninit-wide)
		DS=128; TAG=12; JINC=3; BB=240; IB=248; IT=508
		TARGET_BLOCKS=0,1,240,248,252,508,764,16384
		PRE_SB=27249; POST_SB=27247
		;;
	*) fail "unknown profile $profile" ;;
	esac
	IMG="$name.img"; MAN="$name.manifest.tsv"; META="$name.meta"; NAME="$name"
	echo "check-uninit-mutations: verifying $name ($kind, $profile)"
	[ -s "$IMG" ] && [ -s "$MAN" ] && [ -s "$META" ] || fail "inventory missing for $name"

	# --- exported metadata must agree with the frozen case table ---
	expect_meta "$META" case "$name" "$name"
	expect_meta "$META" kind "$kind" "$name"
	expect_meta "$META" profile "$profile" "$name"
	expect_meta "$META" descriptor_size "$DS" "$name"
	expect_meta "$META" tag_width "$TAG" "$name"
	expect_meta "$META" journal_incompat "$JINC" "$name"
	expect_meta "$META" journal_csum 0 "$name"
	expect_meta "$META" group 4 "$name"
	expect_meta "$META" group6 6 "$name"
	expect_meta "$META" group6_flags 3 "$name"
	expect_meta "$META" group6_free_blocks 4096 "$name"
	expect_meta "$META" group6_free_inodes 1024 "$name"
	expect_meta "$META" group6_used_dirs 0 "$name"
	expect_meta "$META" group6_itable_unused 1024 "$name"
	expect_meta "$META" block_bitmap_block "$BB" "$name"
	expect_meta "$META" inode_bitmap_block "$IB" "$name"
	expect_meta "$META" inode_table_block "$IT" "$name"
	expect_meta "$META" dir_inode 4097 "$name"
	expect_meta "$META" file_inode 4098 "$name"
	expect_meta "$META" dir_block 16384 "$name"
	expect_meta "$META" file_block 16385 "$name"
	if [ "$kind" = clean ]; then
		expect_meta "$META" group4_post_flags 0 "$name"
		expect_meta "$META" group4_post_free_blocks 4094 "$name"
		expect_meta "$META" group4_post_free_inodes 1022 "$name"
		expect_meta "$META" group4_post_used_dirs 1 "$name"
		expect_meta "$META" group4_post_itable_unused 1022 "$name"
		expect_meta "$META" sb_post_free_blocks "$POST_SB" "$name"
		expect_meta "$META" sb_post_free_inodes 8166 "$name"
		expect_meta "$META" payload_path /qa-export-dir/payload "$name"
		expect_meta "$META" payload_size 24 "$name"
		expect_meta "$META" payload_sha256 6fcb51a3b36b674c46131b29e5800d47eed8c93a31124e075326899d6f249cfb "$name"
		DIRNAME=qa-export-dir; PAYLOAD_SIZE=24
		PAYLOAD_SHA=6fcb51a3b36b674c46131b29e5800d47eed8c93a31124e075326899d6f249cfb
	else
		expect_meta "$META" group4_pre_flags 3 "$name"
		expect_meta "$META" group4_pre_free_blocks 4096 "$name"
		expect_meta "$META" group4_pre_free_inodes 1024 "$name"
		expect_meta "$META" group4_pre_used_dirs 0 "$name"
		expect_meta "$META" group4_pre_itable_unused 1024 "$name"
		expect_meta "$META" group4_post_flags 0 "$name"
		expect_meta "$META" group4_post_free_blocks 4094 "$name"
		expect_meta "$META" group4_post_free_inodes 1022 "$name"
		expect_meta "$META" group4_post_used_dirs 1 "$name"
		expect_meta "$META" group4_post_itable_unused 1022 "$name"
		expect_meta "$META" sb_pre_free_blocks "$PRE_SB" "$name"
		expect_meta "$META" sb_post_free_blocks "$POST_SB" "$name"
		expect_meta "$META" sb_pre_free_inodes 8168 "$name"
		expect_meta "$META" sb_post_free_inodes 8166 "$name"
		expect_meta "$META" target_seq 2 "$name"
		expect_meta "$META" data_block 16385 "$name"
		expect_meta "$META" target_blocks "$TARGET_BLOCKS" "$name"
		expect_meta "$META" payload_path /qa-crash-export/payload "$name"
		expect_meta "$META" payload_size 21 "$name"
		expect_meta "$META" payload_sha256 894912b8ae2bfb62d102027322b88d06a4038161b0d390c4ac54fc6414447029 "$name"
		DIRNAME=qa-crash-export; PAYLOAD_SIZE=21
		PAYLOAD_SHA=894912b8ae2bfb62d102027322b88d06a4038161b0d390c4ac54fc6414447029
	fi
	JSB=$(meta "$META" journal_super_block)
	case "$JSB" in '' | *[!0-9]*) fail "$name: meta journal_super_block is not numeric: '$JSB'" ;; esac
	[ "$JSB" -gt 0 ] && [ "$JSB" -lt 30000 ] || fail "$name: journal superblock $JSB outside the volume"

	# --- raw profile from bytes: geometry, gdt_csum, no metadata_csum, desc size ---
	LOGBS=$(u32le "$IMG" $((1024 + 0x18)))
	[ $((1024 << LOGBS)) -eq 4096 ] || fail "profile mismatch: $name s_log_block_size=$LOGBS gives block size $((1024 << LOGBS)), want 4096"
	[ "$(u32le "$IMG" $((1024 + 0x04)))" = 30000 ] || fail "profile mismatch: $name block count=$(u32le "$IMG" $((1024 + 0x04))), want 30000"
	[ "$(u32le "$IMG" $((1024 + 0x14)))" = 0 ] || fail "profile mismatch: $name first_data_block is not 0"
	[ "$(u32le "$IMG" $((1024 + 0x20)))" = 4096 ] || fail "profile mismatch: $name blocks_per_group=$(u32le "$IMG" $((1024 + 0x20))), want 4096"
	[ "$(u32le "$IMG" $((1024 + 0x28)))" = 1024 ] || fail "profile mismatch: $name inodes_per_group=$(u32le "$IMG" $((1024 + 0x28))), want 1024"
	[ "$(u32le "$IMG" $((1024 + 0x00)))" = 8192 ] || fail "profile mismatch: $name inode count=$(u32le "$IMG" $((1024 + 0x00))), want 8192"
	INCOMPAT=$(u32le "$IMG" $((1024 + 0x60)))
	ROCOMPAT=$(u32le "$IMG" $((1024 + 0x64)))
	STATE=$(u16le "$IMG" $((1024 + 0x3A)))
	[ $((ROCOMPAT & 0x10)) -ne 0 ] || fail "profile mismatch: $name lacks gdt_csum (ro_compat=$ROCOMPAT)"
	[ $((ROCOMPAT & 0x400)) -eq 0 ] || fail "profile mismatch: $name has metadata_csum (ro_compat=$ROCOMPAT)"
	if [ "$DS" = 32 ]; then
		[ $((INCOMPAT & 0x80)) -eq 0 ] || fail "profile mismatch: $name has 64bit incompat, want 32-byte descriptors"
	else
		[ $((INCOMPAT & 0x80)) -ne 0 ] || fail "profile mismatch: $name lacks 64bit incompat for 128-byte descriptors"
		[ "$(u16le "$IMG" $((1024 + 0xFE)))" = 128 ] || fail "profile mismatch: $name raw s_desc_size=$(u16le "$IMG" $((1024 + 0xFE))), want 128"
	fi
	if [ "$kind" = clean ]; then
		[ $((INCOMPAT & 0x4)) -eq 0 ] || fail "clean control $name has needs_recovery set"
		[ $((STATE & 0x1)) -ne 0 ] || fail "clean control $name lacks the valid state bit"
	else
		[ $((INCOMPAT & 0x4)) -ne 0 ] || fail "$kind raw $name lacks needs_recovery in the home superblock"
	fi

	# --- raw journal superblock must show the frozen feature profile, checksum mode and dirty/clean start ---
	JOFF=$((JSB * 4096))
	[ "$(hex2 "$IMG" "$JOFF" 4)" = c03b3998 ] || fail "profile mismatch: $name journal superblock at block $JSB has bad magic"
	[ "$(hex2 "$IMG" $((JOFF + 4)) 4)" = 00000004 ] || fail "$name journal superblock is not V2"
	[ "$(hex2 "$IMG" $((JOFF + 0x28)) 4)" = "$(printf '%08x' "$JINC")" ] || fail "profile mismatch: $name raw journal incompat=0x$(hex2 "$IMG" $((JOFF + 0x28)) 4), want 0x$(printf '%08x' "$JINC") (tag width $TAG, checksum mode 0)"
	JSTART_HEX=$(hex2 "$IMG" $((JOFF + 0x1C)) 4)
	if [ "$kind" = clean ]; then
		[ "$JSTART_HEX" = 00000000 ] || fail "clean control $name journal s_start=0x$JSTART_HEX, want 0"
	else
		[ "$JSTART_HEX" != 00000000 ] || fail "$kind raw $name: journal superblock is clean (s_start=0), want the dirty committed/uncommitted target log"
		[ "$JSTART_HEX" = "$(printf '%08x' "$(meta "$META" journal_start)")" ] || fail "$name: raw journal s_start=0x$JSTART_HEX does not match exported journal_start"
	fi

	if [ "$kind" = clean ]; then
		expect_group "$IMG" "$DS" 4 "$name raw group4 post-state" 0 4094 1022 1 1022
		expect_group "$IMG" "$DS" 6 "$name raw group6 pre-state" 3 4096 1024 0 1024
		[ "$(u32le "$IMG" $((1024 + 0x0C)))" = "$POST_SB" ] || fail "$name raw superblock freeBlocks=$(u32le "$IMG" $((1024 + 0x0C))), want $POST_SB"
		[ "$(u32le "$IMG" $((1024 + 0x10)))" = 8166 ] || fail "$name raw superblock freeInodes=$(u32le "$IMG" $((1024 + 0x10))), want 8166"
	else
		# Raw home state must still be the old baseline on both dirty cuts.
		expect_group "$IMG" "$DS" 4 "$kind raw $name group4 pre-state" 3 4096 1024 0 1024
		expect_group "$IMG" "$DS" 6 "$kind raw $name group6 pre-state" 3 4096 1024 0 1024
		[ "$(u32le "$IMG" $((1024 + 0x0C)))" = "$PRE_SB" ] || fail "$name raw superblock freeBlocks=$(u32le "$IMG" $((1024 + 0x0C))), want $PRE_SB"
		[ "$(u32le "$IMG" $((1024 + 0x10)))" = 8168 ] || fail "$name raw superblock freeInodes=$(u32le "$IMG" $((1024 + 0x10))), want 8168"
		ds_absent "$IMG" "/qa-crash-export" "$kind raw $name home tree"
		ds_absent "$IMG" "/qa-export-dir" "$kind raw $name home tree"
		# Target descriptor present and intact; target commit present only at the committed cut.
		DESC_BLOCK=$(meta "$META" descriptor_physical)
		COMMIT_BLOCK=$(meta "$META" commit_physical)
		SEQ=$(meta "$META" target_seq)
		case "$DESC_BLOCK" in '' | *[!0-9]*) fail "$name: meta descriptor_physical not numeric" ;; esac
		case "$COMMIT_BLOCK" in '' | *[!0-9]*) fail "$name: meta commit_physical not numeric" ;; esac
		[ "$(meta "$META" descriptor_sha256)" = "$(block_sha "$IMG" "$DESC_BLOCK")" ] && hex64 "$(meta "$META" descriptor_sha256)" || fail "$kind raw $name: target descriptor block $DESC_BLOCK sha256 does not match exported metadata"
		[ "$(hex2 "$IMG" "$((DESC_BLOCK * 4096))" 12)" = "c03b399800000001$(printf '%08x' "$SEQ")" ] || fail "$kind raw $name: target descriptor block $DESC_BLOCK has header $(hex2 "$IMG" "$((DESC_BLOCK * 4096))" 12), want descriptor seq $SEQ"
		WANT_COMMIT_HEADER="c03b399800000002$(printf '%08x' "$SEQ")"
		GOT_COMMIT_HEADER=$(hex2 "$IMG" "$((COMMIT_BLOCK * 4096))" 12)
		if [ "$kind" = committed ]; then
			[ "$GOT_COMMIT_HEADER" = "$WANT_COMMIT_HEADER" ] || fail "committed raw $name: target commit block $COMMIT_BLOCK is absent or invalid (header $GOT_COMMIT_HEADER, want $WANT_COMMIT_HEADER); lost committed update after the declared second fence"
			[ "$(meta "$META" commit_sha256)" = "$(block_sha "$IMG" "$COMMIT_BLOCK")" ] && hex64 "$(meta "$META" commit_sha256)" || fail "committed raw $name: target commit block $COMMIT_BLOCK sha256 does not match exported metadata"
		else
			[ "$GOT_COMMIT_HEADER" != "$WANT_COMMIT_HEADER" ] || fail "incomplete raw $name: target commit block $COMMIT_BLOCK unexpectedly present at the declared pre-commit cut"
		fi
		# Declared event boundaries must describe the exact writer order.
		F1=$(meta "$META" first_flush_index)
		CI=$(meta "$META" commit_index)
		F2=$(meta "$META" second_flush_index)
		FH=$(meta "$META" first_home_index)
		CUT=$(meta "$META" cut_index)
		WS=$(meta "$META" window_start)
		WE=$(meta "$META" window_end)
		for v in "$F1" "$CI" "$F2" "$FH" "$CUT" "$WS" "$WE"; do
			case "$v" in '' | *[!0-9]*) fail "$name: non-numeric event boundary '$v' in meta" ;; esac
		done
		[ "$CI" -eq $((F1 + 1)) ] || fail "$name: meta commit_index $CI != first_flush_index+1"
		[ "$F2" -eq $((CI + 1)) ] || fail "$name: meta second_flush_index $F2 != commit_index+1"
		[ "$FH" -eq $((F2 + 1)) ] || fail "$name: meta first_home_index $FH != second_flush_index+1"
		[ $((WE - WS)) -eq 21 ] || fail "$name: target window [$WS,$WE) has $((WE - WS)) events, want 21 (data, descriptor, 8 copies, F1, commit, F2, 8 home writes)"
		if [ "$kind" = committed ]; then
			[ "$CUT" -eq "$FH" ] || fail "committed $name: cut_index $CUT != first_home_index $FH (F2+1)"
		else
			[ "$CUT" -eq "$CI" ] || fail "incomplete $name: cut_index $CUT != commit_index $CI (F1+1)"
		fi
	fi

	# --- expected manifest must equal the checker's independent literal, and the tree must match it ---
	expected_manifest "$kind" >"expected-$name.tsv"
	if ! cmp -s "$MAN" "expected-$name.tsv"; then
		echo "exported manifest differs from the checker's predeclared $kind manifest for $name:" >&2
		diff "expected-$name.tsv" "$MAN" | head -30 >&2
		fail "$name: exported expected manifest mismatch"
	fi
	raw_before=$(sha "$IMG")
	printf '%s  %s\n' "$raw_before" "$name.img" >>raw.before

	if [ "$kind" = clean ]; then
		clean "$IMG"
		same "$IMG" "expected-$name.tsv"
		post_group_state
		placement_state
		ds_absent "$IMG" "/qa-crash-export" "clean control $name"
		raw_after=$(sha "$IMG")
		[ "$raw_before" = "$raw_after" ] || fail "$name: raw image was modified during verification"
		echo "check-uninit-mutations: PASS $name: raw sha256=$raw_before unchanged; e2fsck -fn clean; debugfs tree equals the predeclared clean manifest; payload/sentinels/inodes/blocks and post group4 verified"
	else
		cp "$IMG" "recovered-$name.img"
		rc=0
		e2fsck -fy "recovered-$name.img" >"$name.replay" 2>&1 || rc=$?
		[ "$rc" -le 1 ] || { cat "$name.replay" >&2; fail "$name: e2fsck -fy exit $rc"; }
		# Recovery-only diagnostic allowlist. It keeps the previous fault case's
		# allowlist (journal recovery, needs_recovery prompt, orphan cleanup,
		# modified/clean summary) and adds nothing that hides structural repair.
		if grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" -e ": recovering journal" \
			-e "^Superblock needs_recovery flag is clear, but journal has data\.$" \
			-e "^Run journal anyway\? yes$" \
			-e "^$" -e ": \*\*\*\*\* FILE SYSTEM WAS MODIFIED \*\*\*\*\*$" \
			-e "^Clearing orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" \
			-e "^Truncating orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" "$name.replay"; then
			echo "e2fsck -fy diagnostics outside the recovery-only allowlist for $name:" >&2
			cat "$name.replay" >&2
			fail "$name: unexpected e2fsck -fy diagnostic"
		fi
		grep -q ': recovering journal' "$name.replay" || fail "$name: e2fsck -fy did not report 'recovering journal'"
		clean "recovered-$name.img"
		same "recovered-$name.img" "expected-$name.tsv"
		IMG="recovered-$name.img"
		if [ "$kind" = committed ]; then
			# Actual replay: raw home was old pre-state above; the recovered
			# image must now carry the new tree, post group4 and allocation.
			post_group_state
			placement_state
			ds_absent "$IMG" "/qa-export-dir" "$name post-recovery"
			echo "check-uninit-mutations: PASS $name: raw sha256=$raw_before unchanged; target seq $SEQ descriptor/commit verified raw at blocks $DESC_BLOCK/$COMMIT_BLOCK; e2fsck -fy replayed journal; pre-state group4 flags=3/counts=4096/1024 -> post group4 flags=0/counts=4094/1022; debugfs tree equals the predeclared new manifest; payload/sentinels/inodes/blocks verified; e2fsck -fn clean"
		else
			pre_group_state
			ds_absent "$IMG" "/qa-crash-export" "$name post-recovery"
			ds_absent "$IMG" "/qa-export-dir" "$name post-recovery"
			sentinels "$name post-recovery"
			echo "check-uninit-mutations: PASS $name: raw sha256=$raw_before unchanged; target descriptor verified raw at block $DESC_BLOCK and target commit absent at block $COMMIT_BLOCK; e2fsck -fy replayed the committed mount transaction only; pre-state group4 flags=3/counts=4096/1024 and old tree retained; debugfs tree equals the predeclared baseline manifest; e2fsck -fn clean"
		fi
		IMG="$name.img"
		raw_after=$(sha "$IMG")
		[ "$raw_before" = "$raw_after" ] || fail "$name: raw image was modified during verification"
	fi
done

# Same-profile old and committed cuts must share every home target block: the
# committed cut differs from the incomplete cut only by the durable target
# commit block in the journal. A committed raw image that already applied
# its home metadata is not the declared F2+1 cut.
for prof in 32 wide; do
	if [ "$prof" = 32 ]; then
		HOME_BLOCKS="0 1 64 72 76 332 588 16384 16385"
	else
		HOME_BLOCKS="0 1 240 248 252 508 764 16384 16385"
	fi
	for block in $HOME_BLOCKS; do
		[ "$(block_sha "old-uninit-$prof.img" "$block")" = "$(block_sha "committed-uninit-$prof.img" "$block")" ] ||
			fail "committed raw uninit-$prof home block $block differs from the incomplete raw block: the committed cut must not apply home metadata (and the old cut must not contain it)"
	done
done

echo "check-uninit-mutations: all five cases verified; raw hashes before:"
cat raw.before
echo "check-uninit-mutations: PASS inventory clean-uninit old-uninit-32 old-uninit-wide committed-uninit-32 committed-uninit-wide"
# --- M8B UNINIT MUTATIONS INNER SCRIPT END ---
