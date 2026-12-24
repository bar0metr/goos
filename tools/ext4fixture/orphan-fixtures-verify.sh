#!/bin/sh
# Runs inside the pinned Alpine container (see make-orphan-fixtures.sh and
# check-orphan-fixture.sh). Validates the four raw orphan fixtures with
# pinned e2fsprogs 1.47.2 and independent raw-byte checks, writes reports and
# gzipped images, and emits a tar on standard output.
set -eu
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
out=/out
mkdir -p "$out"
fail() {
	echo "orphan-fixtures-verify: $*" >&2
	exit 1
}
u32_at() { # image byte-offset
	dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'
}
u16_at() { # image byte-offset
	dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d ' \n'
}
clean_pass_only() {
	! grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1"
}
clean_fsck() { # image report
	if ! e2fsck -fn "$1" >"$2" 2>&1 || ! clean_pass_only "$2"; then
		echo "e2fsck -fn reported problems in $1:" >&2
		cat "$2" >&2
		fail "e2fsck $1"
	fi
}
recovery_allowed() {
	grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" \
		-e ": recovering journal" -e "^$" \
		-e "^Superblock needs_recovery flag is clear, but journal has data\.$" \
		-e "^Run journal anyway? yes$" \
		-e ": \*\*\*\*\* FILE SYSTEM WAS MODIFIED \*\*\*\*\*$" \
		-e "^Clearing orphaned inode [0-9][0-9]* (uid=[0-9][0-9]*, gid=[0-9][0-9]*, mode[=-]0[0-7]*, size=[0-9][0-9]*)$" \
		-e "^Truncating orphaned inode [0-9][0-9]* (uid=[0-9][0-9]*, gid=[0-9][0-9]*, mode[=-]0[0-7]*, size=[0-9][0-9]*)$" \
		-e "^Free blocks count wrong ([0-9][0-9]*, counted=[0-9][0-9]*)\. Fix? yes$" \
		-e "^Free inodes count wrong ([0-9][0-9]*, counted=[0-9][0-9]*)\. Fix? yes$" \
		-e "^Free blocks count wrong ([0-9][0-9]*, counted=[0-9][0-9]*)\.$" \
		-e "^Free inodes count wrong ([0-9][0-9]*, counted=[0-9][0-9]*)\.$" \
		-e "^Fix? yes$" "$1"
}
has_bit() { [ $(( $1 & $2 )) -ne 0 ]; }
has_feature() {
	dumpe2fs -h "$1" 2>/dev/null | sed -n 's/^Filesystem features:[[:space:]]*//p' |
		tr ' ' '\n' | grep -qx "$2"
}
cat_file() { # image path
	debugfs -R "cat $2" "$1" 2>/tmp/cat.err || fail "debugfs cat $2 failed"
	if grep -qi 'error\|not found\|invalid' /tmp/cat.err; then
		cat /tmp/cat.err >&2
		fail "debugfs cat $2 reported an error"
	fi
}
expect_sentinels() {
	[ "$(cat_file "$1" /keep.txt)" = "linked sentinel" ] || fail "$1 /keep.txt content differs"
	[ "$(cat_file "$1" /dir/child.txt)" = "child sentinel" ] || fail "$1 /dir/child.txt content differs"
	[ "$(cat_file "$1" /sibling.txt)" = "sibling payload 0123456789abcdef" ] || fail "$1 /sibling.txt content differs"
}
expect_gone() { # image path
	gone=$(debugfs -R "stat $2" "$1" 2>&1) || true
	if printf '%s\n' "$gone" | grep -Eq 'File not found|No such file'; then
		return 0
	fi
	printf '%s\n' "$gone" >&2
	fail "$1: $2 survived unlink or debugfs gave no explicit absence diagnostic"
}

# orphan_dump IMAGE INODE: dump the logical orphan file independently and
# set ORPHAN_SIZE, ORPHAN_BLOCKS, ORPHAN_NONZERO and ORPHAN_MAGIC.
orphan_dump() {
	img=$1 inum=$2
	[ "$inum" -ge 11 ] || fail "$img: orphan inode $inum is not a dynamic inode"
	stat=$(debugfs -R "stat <$inum>" "$img" 2>/tmp/df.err) || fail "$img: stat orphan inode $inum failed"
	if grep -qi 'error\|not found\|invalid' /tmp/df.err; then
		cat /tmp/df.err >&2
		fail "$img: stat orphan inode $inum reported an error"
	fi
	printf '%s\n' "$stat" | grep -q 'Type: regular' || fail "$img: orphan inode $inum is not regular"
	size=$(printf '%s\n' "$stat" | sed -n 's/.*Size: *\([0-9][0-9]*\).*/\1/p' | head -n 1)
	[ -n "$size" ] && [ "$size" -gt 0 ] || fail "$img: orphan inode has no size"
	[ $((size % 4096)) -eq 0 ] || fail "$img: orphan file size $size is not a multiple of 4096"
	blocks=$((size / 4096))
	[ "$blocks" -ge 1 ] && [ "$blocks" -le 512 ] || fail "$img: orphan file has $blocks blocks, outside 1..512"
	rm -f /tmp/orphan.bin
	debugfs -R "dump <$inum> /tmp/orphan.bin" "$img" >/tmp/df.out 2>/tmp/df.err ||
		fail "$img: dump orphan inode $inum failed"
	if grep -qi 'error\|not found\|invalid' /tmp/df.err; then
		cat /tmp/df.err >&2
		fail "$img: dump orphan inode $inum reported an error"
	fi
	[ -f /tmp/orphan.bin ] || fail "$img: debugfs dump wrote no orphan file"
	[ "$(wc -c </tmp/orphan.bin | tr -d ' ')" = "$size" ] ||
		fail "$img: dumped orphan file size differs from inode size"
	nonzero=0
	magic_seen=
	b=0
	while [ "$b" -lt "$blocks" ]; do
		magic=$(dd if=/tmp/orphan.bin bs=1 skip=$((b * 4096 + 4088)) count=4 2>/dev/null |
			od -An -tx4 | tr -d ' \n')
		[ "$magic" = "0b10ca04" ] || fail "$img: orphan block $b has tail magic $magic"
		magic_seen=$magic
		# Each block has 1022 little-endian slot words before its tail.
		od -An -tu4 -v -j $((b * 4096)) -N 4088 /tmp/orphan.bin |
			tr -s ' \n' '\n' | sed '/^$/d;/^0$/d' >/tmp/slots
		block_nonzero=$(wc -l </tmp/slots | tr -d ' ')
		nonzero=$((nonzero + block_nonzero))
		while IFS= read -r entry; do
			[ -n "$entry" ] || continue
			ins=$(u32_at "$img" $((1024 + 0x0)))
			[ "$entry" -ge 11 ] && [ "$entry" -le "$ins" ] ||
				fail "$img: orphan slot names inode $entry outside 11..$ins"
			estat=$(debugfs -R "stat <$entry>" "$img" 2>/tmp/df.err) ||
				fail "$img: orphan slot names inode $entry that cannot be read"
			if printf '%s\n' "$estat" | grep -q 'Links: 0'; then
				:
			elif printf '%s\n' "$estat" | grep -q 'Links: [1-9]'; then
				# Truncate or stale-linked entries are still inodes whose
				# headers must be readable; no claim about their links here.
				:
			else
				fail "$img: orphan slot inode $entry has no readable link count"
			fi
		done </tmp/slots
		b=$((b + 1))
	done
	ORPHAN_SIZE=$size
	ORPHAN_BLOCKS=$blocks
	ORPHAN_NONZERO=$nonzero
	ORPHAN_MAGIC=$magic_seen
}

header='image	inode	size	blocks	slots	nonzero	tail_magic	raw_state	raw_fsck'
printf '%s\n' "$header" >"$out/orphan-fixtures.tsv"

check_image_profiles() {
	clean=$1
	dirty=$2
	classic=$3
	small=$4
	for img in "$clean" "$dirty" "$classic" "$small"; do
		[ -f "$img" ] || fail "missing $img"
	done
	expect_sentinels "$clean"
	[ "$(cat_file "$clean" /linux-clean.txt)" = "clean from linux" ] ||
		fail "$clean: missing Linux clean file"
	expect_sentinels "$small"
	[ "$(cat_file "$small" /linux-clean.txt)" = "clean from linux" ] ||
		fail "$small: missing Linux clean file"
	for d in "$dirty" "$classic"; do
		expect_sentinels "$d"
		expect_gone "$d" /live
	done

	c_compat=$(u32_at "$clean" $((1024 + 0x5C)))
	c_incompat=$(u32_at "$clean" $((1024 + 0x60)))
	c_ro=$(u32_at "$clean" $((1024 + 0x64)))
	c_state=$(u16_at "$clean" $((1024 + 0x3A)))
	c_last=$(u32_at "$clean" $((1024 + 0xE8)))
	c_inum=$(u32_at "$clean" $((1024 + 0x280)))
	has_bit "$c_compat" 0x1000 || fail "$clean: orphan_file feature is clear"
	has_bit "$c_compat" 0x4 || fail "$clean: has_journal is clear"
	has_bit "$c_compat" 0x8 || fail "$clean: ext_attr is clear"
	! has_bit "$c_ro" 0x10000 || fail "$clean: clean image still has orphan_present"
	! has_bit "$c_incompat" 0x4 || fail "$clean: clean image has needs_recovery"
	has_bit "$c_state" 0x1 || fail "$clean: clean image lacks valid state"
	[ "$c_last" -eq 0 ] || fail "$clean: clean image has s_last_orphan=$c_last"
	has_feature "$clean" orphan_file || fail "$clean: dumpe2fs does not list orphan_file"
	orphan_dump "$clean" "$c_inum"
	[ "$ORPHAN_BLOCKS" -eq 4 ] || fail "$clean: orphan file has $ORPHAN_BLOCKS blocks, want 4"
	[ "$ORPHAN_NONZERO" -eq 0 ] || fail "$clean: orphan file has $ORPHAN_NONZERO occupied slots"
	clean_fsck "$clean" "$out/orphan-clean.fsck"
	dumpe2fs -h "$clean" >"$out/orphan-clean.dumpe2fs" 2>/dev/null
	printf 'orphan-clean\t%s\t%s\t%s\t%s\t%s\t%s\tclean\tclean\n' \
		"$c_inum" "$ORPHAN_SIZE" "$ORPHAN_BLOCKS" $((ORPHAN_BLOCKS * 1022)) "$ORPHAN_NONZERO" "$ORPHAN_MAGIC" >>"$out/orphan-fixtures.tsv"

	s_compat=$(u32_at "$small" $((1024 + 0x5C)))
	s_ro=$(u32_at "$small" $((1024 + 0x64)))
	s_state=$(u16_at "$small" $((1024 + 0x3A)))
	s_inum=$(u32_at "$small" $((1024 + 0x280)))
	has_bit "$s_compat" 0x1000 || fail "$small: orphan_file feature is clear"
	! has_bit "$s_ro" 0x10000 || fail "$small: small clean image has orphan_present"
	has_bit "$s_state" 0x1 || fail "$small: small clean image is not clean"
	orphan_dump "$small" "$s_inum"
	[ "$ORPHAN_BLOCKS" -eq 1 ] || fail "$small: orphan file has $ORPHAN_BLOCKS blocks, want 1"
	[ "$ORPHAN_NONZERO" -eq 0 ] || fail "$small: small orphan file is not empty"
	expect_sentinels "$small"
	[ "$(cat_file "$small" /linux-clean.txt)" = "clean from linux" ] || fail "$small: missing Linux clean file"
	clean_fsck "$small" "$out/orphan-small.fsck"
	dumpe2fs -h "$small" >"$out/orphan-small.dumpe2fs" 2>/dev/null
	printf 'orphan-small\t%s\t%s\t%s\t%s\t%s\t%s\tclean\tclean\n' \
		"$s_inum" "$ORPHAN_SIZE" "$ORPHAN_BLOCKS" $((ORPHAN_BLOCKS * 1022)) "$ORPHAN_NONZERO" "$ORPHAN_MAGIC" >>"$out/orphan-fixtures.tsv"

	d_compat=$(u32_at "$dirty" $((1024 + 0x5C)))
	d_incompat=$(u32_at "$dirty" $((1024 + 0x60)))
	d_ro=$(u32_at "$dirty" $((1024 + 0x64)))
	d_state=$(u16_at "$dirty" $((1024 + 0x3A)))
	d_last=$(u32_at "$dirty" $((1024 + 0xE8)))
	d_inum=$(u32_at "$dirty" $((1024 + 0x280)))
	has_bit "$d_compat" 0x1000 || fail "$dirty: orphan_file feature is clear"
	has_bit "$d_ro" 0x10000 || fail "$dirty: dirty image lacks orphan_present"
	has_bit "$d_incompat" 0x4 || has_bit "$d_state" 0x1 ||
		fail "$dirty: dirty image looks clean (incompat=$d_incompat state=$d_state)"
	[ "$d_last" -eq 0 ] || fail "$dirty: orphan_file image also has classic s_last_orphan=$d_last"
	has_feature "$dirty" orphan_present || fail "$dirty: dumpe2fs does not list orphan_present"
	orphan_dump "$dirty" "$d_inum"
	[ "$ORPHAN_BLOCKS" -eq 4 ] || fail "$dirty: orphan file has $ORPHAN_BLOCKS blocks, want 4"
	[ "$ORPHAN_NONZERO" -ge 1 ] || fail "$dirty: dirty orphan file has no occupied slot"
	d_size=$ORPHAN_SIZE d_blocks=$ORPHAN_BLOCKS d_nonzero=$ORPHAN_NONZERO d_magic=$ORPHAN_MAGIC

	cl_compat=$(u32_at "$classic" $((1024 + 0x5C)))
	cl_incompat=$(u32_at "$classic" $((1024 + 0x60)))
	cl_ro=$(u32_at "$classic" $((1024 + 0x64)))
	cl_state=$(u16_at "$classic" $((1024 + 0x3A)))
	cl_last=$(u32_at "$classic" $((1024 + 0xE8)))
	cl_inum=$(u32_at "$classic" $((1024 + 0x280)))
	! has_bit "$cl_compat" 0x1000 || fail "$classic: classic control has orphan_file feature"
	has_bit "$cl_compat" 0x4 || fail "$classic: classic control has no journal"
	! has_bit "$cl_ro" 0x10000 || fail "$classic: classic control has orphan_present"
	if ! has_bit "$cl_incompat" 0x4 && has_bit "$cl_state" 0x1; then
		fail "$classic: classic dirty control looks clean"
	fi
	[ "$cl_last" -ne 0 ] || fail "$classic: classic chain head is zero"
	[ "$cl_inum" -eq 0 ] || fail "$classic: classic s_orphan_file_inum is $cl_inum, want 0"
	! has_feature "$classic" orphan_file || fail "$classic: dumpe2fs lists orphan_file"
	clstat=$(debugfs -R "stat <$cl_last>" "$classic" 2>/tmp/df.err) ||
		fail "$classic: cannot stat s_last_orphan inode $cl_last"
	printf '%s\n' "$clstat" | grep -q 'Links: 0' || fail "$classic: classic orphan $cl_last has links"
	expect_gone "$classic" /live

	# The raw recovery-required images must fail e2fsck -fn before recovery.
	rc=0
	e2fsck -fn "$dirty" >"$out/orphan-dirty.fsck" 2>&1 || rc=$?
	[ "$rc" -ne 0 ] || fail "$dirty: e2fsck -fn accepted the dirty image as clean"
	rc=0
	e2fsck -fn "$classic" >"$out/orphan-classic.fsck" 2>&1 || rc=$?
	[ "$rc" -ne 0 ] || fail "$classic: e2fsck -fn accepted the classic dirty control"
	dumpe2fs -h "$dirty" >"$out/orphan-dirty.dumpe2fs" 2>/dev/null
	dumpe2fs -h "$classic" >"$out/orphan-classic.dumpe2fs" 2>/dev/null
	printf 'orphan-dirty\t%s\t%s\t%s\t%s\t%s\t%s\trecovery-required\tfail\n' \
		"$d_inum" "$d_size" "$d_blocks" $((d_blocks * 1022)) "$d_nonzero" "$d_magic" >>"$out/orphan-fixtures.tsv"
	printf 'orphan-classic\t%s\t0\t0\t0\t0\tn/a\trecovery-required\tfail\n' \
		"$cl_last" >>"$out/orphan-fixtures.tsv"

	# Recover copies with pinned e2fsck -fy. Only journal replay and orphan
	# cleanup are allowed; the recovered image must pass -fn and have an empty
	# orphan structure and a clean superblock.
	for spec in "dirty:$dirty" "classic:$classic"; do
		name=${spec%%:*}
		src=${spec#*:}
		cp "$src" /tmp/recover.img
		rc=0
		e2fsck -fy /tmp/recover.img >"$out/orphan-$name.recovery" 2>&1 || rc=$?
		if [ "$rc" -gt 1 ] || recovery_allowed "$out/orphan-$name.recovery"; then
			cat "$out/orphan-$name.recovery" >&2
			fail "$name: e2fsck -fy did more than journal replay/orphan cleanup"
		fi
		clean_fsck /tmp/recover.img "$out/orphan-$name.recovered.fsck"
		expect_sentinels /tmp/recover.img
		expect_gone /tmp/recover.img /live
		r_incompat=$(u32_at /tmp/recover.img $((1024 + 0x60)))
		r_ro=$(u32_at /tmp/recover.img $((1024 + 0x64)))
		r_state=$(u16_at /tmp/recover.img $((1024 + 0x3A)))
		r_last=$(u32_at /tmp/recover.img $((1024 + 0xE8)))
		! has_bit "$r_incompat" 0x4 || fail "$name: recovered image still needs_recovery"
		! has_bit "$r_ro" 0x10000 || fail "$name: recovered image still has orphan_present"
		has_bit "$r_state" 0x1 || fail "$name: recovered image lacks clean state"
		[ "$r_last" -eq 0 ] || fail "$name: recovered image still has s_last_orphan=$r_last"
		if [ "$name" = dirty ]; then
			r_inum=$(u32_at /tmp/recover.img $((1024 + 0x280)))
			orphan_dump /tmp/recover.img "$r_inum"
			[ "$ORPHAN_NONZERO" -eq 0 ] || fail "$name: recovered orphan file still has $ORPHAN_NONZERO entries"
		fi
	done
	printf 'orphan-dirty-recovered\t%s\t%s\t%s\t%s\t0\t%s\tclean\tclean\n' \
		"$d_inum" "$d_size" "$d_blocks" $((d_blocks * 1022)) "$d_magic" >>"$out/orphan-fixtures.tsv"
}

check_image_profiles /w/orphan-clean.img /w/orphan-dirty.img /w/orphan-classic.img /w/orphan-small.img

for name in orphan-clean orphan-dirty orphan-classic orphan-small; do
	gzip -9n -c "/w/$name.img" >"$out/$name.img.gz"
done
[ -f /w/linux.log ] && cp /w/linux.log "$out/linux-orphan.log"
tar -C "$out" -cf - .
