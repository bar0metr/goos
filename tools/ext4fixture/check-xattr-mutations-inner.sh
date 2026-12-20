#!/bin/sh
# Runs inside the pinned Alpine container (see check-xattr-mutations.sh).
# Checks exported xattr images with e2fsprogs 1.47.2: clean images must pass
# e2fsck -fn and match the GoOS manifest through debugfs; dirty crash cuts
# must be recovered by e2fsck -fy with no repair beyond journal replay
# (a torn primary superblock is opened through an explicit backup with only
# the whitelisted stale-summary/padding messages it implies), match both the
# GoOS production recovered image and the recovery manifest, and be
# idempotent on a repeated replay.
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
fail() {
	echo "check-xattr-mutations: $*" >&2
	exit 1
}

clean_fsck() {
	if ! e2fsck -fn "$1" >"$2" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$2"; then
		echo "e2fsck -fn reported problems in $1:" >&2
		cat "$2" >&2
		fail "e2fsck $1"
	fi
}

tree_manifest() {
	(cd "$1" && find . -mindepth 1 | LC_ALL=C sort | while IFS= read -r p; do
		if [ -L "$p" ]; then
			printf "symlink\t%s\t%s\n" "$p" "$(readlink "$p")"
		elif [ -d "$p" ]; then
			printf "dir\t%s\n" "$p"
		else
			printf "file\t%s\t%s\t%s\n" "$p" "$(stat -c %s "$p")" "$(sha256sum <"$p" | cut -d" " -f1)"
		fi
	done)
}

# ALT_OPTS/DUMP_OPTS let verify_state use an explicit backup superblock when
# e2fsck's replay left a torn primary superblock in place. They are empty for
# every normal clean image and every crash cut that is readable through the
# primary superblock.
ALT_OPTS=
DUMP_OPTS=

ea_list_count() { # image path -> prints count, fails on error
	debugfs $ALT_OPTS -R "ea_list $2" "$1" >/tmp/ea.list 2>/tmp/ea.err ||
		fail "ea_list $2 failed"
	if grep -qi "while listing\|error" /tmp/ea.err; then
		cat /tmp/ea.err >&2
		fail "ea_list $2 reported an error"
	fi
	grep -c '^  ' /tmp/ea.list 2>/dev/null || true
}

verify_state() { # image manifest-prefix
	img=$1 base=$2
	# Tree through debugfs rdump.
	rm -rf /tmp/tree && mkdir /tmp/tree
	debugfs $ALT_OPTS -R "rdump / /tmp/tree" "$img" >/dev/null 2>/tmp/rdump.err ||
		fail "rdump $img failed"
	if grep -qi "error" /tmp/rdump.err; then
		cat /tmp/rdump.err >&2
		fail "rdump $img reported an error"
	fi
	rm -rf /tmp/tree/lost+found
	tree_manifest /tmp/tree >/tmp/linux.tree.tsv
	if ! cmp -s /tmp/linux.tree.tsv "$base.tree.tsv"; then
		echo "debugfs tree differs from GoOS manifest for $img:" >&2
		diff "$base.tree.tsv" /tmp/linux.tree.tsv | head -30 >&2
		fail "tree mismatch $img"
	fi
	# Xattr rows.
	tab=$(printf '\t')
	while IFS="$tab" read -r kind f1 f2 f3 f4 f5 f6; do
		case "$kind" in
		inode)
			path=$f1
			stat=$(debugfs $ALT_OPTS -R "stat $path" "$img" 2>/dev/null)
			acl=$(printf '%s\n' "$stat" | sed -n 's/.*File ACL: *\([0-9][0-9]*\).*/\1/p' | head -n 1)
			[ -n "$acl" ] || acl=0
			blocks=$(printf '%s\n' "$stat" | sed -n 's/.*Blockcount: *\([0-9][0-9]*\).*/\1/p' | head -n 1)
			size=$(printf '%s\n' "$stat" | sed -n 's/.*Size: *\([0-9][0-9]*\).*/\1/p' | head -n 1)
			count=$(ea_list_count "$img" "$path")
			[ "$acl" = "$f2" ] || fail "$img $path File ACL $acl, manifest $f2"
			[ "$blocks" = "$f3" ] || fail "$img $path Blockcount $blocks, manifest $f3"
			[ "$size" = "$f4" ] || fail "$img $path Size $size, manifest $f4"
			[ "$count" = "$f5" ] || fail "$img $path ea_list count $count, manifest $f5"
			;;
		attr)
			path=$f1 name=$f2 want_size=$f3 enc=$f4
			rm -f /tmp/value
			debugfs $ALT_OPTS -R "ea_get -f /tmp/value -r $path $name" "$img" >/dev/null 2>/tmp/ea.err ||
				fail "ea_get $img $path $name failed"
			if grep -qi "while getting\|not found\|error" /tmp/ea.err; then
				cat /tmp/ea.err >&2
				fail "ea_get $img $path $name reported an error"
			fi
			[ -f /tmp/value ] || fail "ea_get $img $path $name wrote nothing"
			got_size=$(wc -c </tmp/value | tr -d ' ')
			[ "$got_size" = "$want_size" ] || fail "$img $path $name size $got_size, manifest $want_size"
			case "$enc" in
			hex:*)
				want=${enc#hex:}
				got=$(od -An -tx1 -v /tmp/value | tr -d ' \n')
				[ "$got" = "$want" ] || fail "$img $path $name raw $got, manifest $want"
				;;
			sha256:*)
				want=${enc#sha256:}
				got=$(sha256sum /tmp/value | cut -d' ' -f1)
				[ "$got" = "$want" ] || fail "$img $path $name sha256 $got, manifest $want"
				;;
			*) fail "unknown manifest encoding $enc" ;;
			esac
			;;
		block)
			block=$f1
			words=$(dd if="$img" bs=4096 skip="$block" count=1 2>/dev/null |
				od -An -tx4 -N20 | tr 'A-F' 'a-f' | tr -s ' \n' ' ' | sed 's/^ //;s/ $//')
			set -- $words
			[ "${1:-}" = "$f2" ] || fail "$img block $block magic ${1:-missing}, manifest $f2"
			[ "${2:-}" = "$f3" ] || fail "$img block $block refcount ${2:-missing}, manifest $f3"
			[ "${3:-}" = "$f4" ] || fail "$img block $block count ${3:-missing}, manifest $f4"
			[ "${4:-}" = "$f5" ] || fail "$img block $block hash ${4:-missing}, manifest $f5"
			[ "${5:-}" = "$f6" ] || fail "$img block $block checksum ${5:-missing}, manifest $f6"
			;;
		freeblocks)
			got=$(dumpe2fs -h $DUMP_OPTS "$img" 2>/dev/null | sed -n 's/^Free blocks: *//p')
			[ "$got" = "$f1" ] || fail "$img free blocks $got, manifest $f1"
			;;
		freeinodes)
			got=$(dumpe2fs -h $DUMP_OPTS "$img" 2>/dev/null | sed -n 's/^Free inodes: *//p')
			[ "$got" = "$f1" ] || fail "$img free inodes $got, manifest $f1"
			;;
		*) fail "unknown manifest row: $kind" ;;
		esac
	done <"$base.xattr.tsv"
}

replay_allowed() {
	grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" \
		-e ": recovering journal" -e "^$" \
		-e "^Superblock needs_recovery flag is clear, but journal has data\.$" \
		-e "^Run journal anyway? yes$" \
		-e ": \*\*\*\*\* FILE SYSTEM WAS MODIFIED \*\*\*\*\*$" \
		-e "^Clearing orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" \
		-e "^Truncating orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" "$1"
}

backup_replay_allowed() {
	grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" \
		-e ": recovering journal" -e "^$" \
		-e "^Superblock needs_recovery flag is clear, but journal has data\.$" \
		-e "^Run journal anyway? yes$" \
		-e ": \*\*\*\*\* FILE SYSTEM WAS MODIFIED \*\*\*\*\*$" \
		-e "^Clearing orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" \
		-e "^Truncating orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" \
		-e "^Recovery flag not set in backup superblock, so running journal anyway\.$" \
		-e "^Padding at end of inode bitmap is not set\. Fix? yes$" \
		-e "^Free blocks count wrong for group #[0-9][0-9]* \([0-9][0-9]*, counted=[0-9][0-9]*\)\. Fix? yes$" \
		-e "^Free blocks count wrong for group #[0-9][0-9]* \([0-9][0-9]*, counted=[0-9][0-9]*\)\.$" \
		-e "^Free blocks count wrong \([0-9][0-9]*, counted=[0-9][0-9]*\)\. Fix? yes$" \
		-e "^Free blocks count wrong \([0-9][0-9]*, counted=[0-9][0-9]*\)\.$" \
		-e "^Fix? yes$" -e "^IGNORED\.$" \
		-e "^Inode bitmap differences:.*IGNORED\.$" \
		-e "^Block bitmap differences:.*IGNORED\.$" "$1"
}

clean_pass_only() {
	! grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1"
}

u32_at() { # image byte-offset
	dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'
}

backup_candidates() { # image -> backup superblock block numbers, best first
	img=$1
	shift_value=$(u32_at "$img" $((1024 + 0x18)))
	bpg=$(u32_at "$img" $((1024 + 0x20)))
	blocks=$(u32_at "$img" 1028)
	list=
	if [ -n "$shift_value" ] && [ "$shift_value" -le 2 ] &&
		[ -n "$bpg" ] && [ "$bpg" -gt 0 ] &&
		[ -n "$blocks" ] && [ "$blocks" -gt "$bpg" ]; then
		bs=$((1024 << shift_value))
		# With sparse_super, every group numbered 1, 3^a, 5^a or 7^a has
		# a backup superblock. 4K filesystems put it at the group's first
		# block; 1K filesystems skip the boot block.
		for g in 1 3 5 7 9 25 27 49; do
			b=$((g * bpg))
			[ "$bs" -eq 1024 ] && b=$((b + 1))
			[ "$b" -lt "$blocks" ] && list="$list $b"
		done
	fi
	# Fallbacks for a torn copy of the geometry fields themselves.
	list="$list 4096 12288 32768 8193 24577 16385 98304"
	seen=
	for b in $list; do
		case " $seen " in
		*" $b "*) continue ;;
		esac
		seen="$seen $b"
		printf '%s\n' "$b"
	done
}

clean_count=0
for img in /w/clean/*.img; do
	[ -f "$img" ] || continue
	base=${img%.img}
	label=$(basename "${img%.img}")
	clean_fsck "$img" /tmp/fsck.log
	verify_state "$img" "$base"
	clean_count=$((clean_count + 1))
	echo "clean $label: e2fsck -fn clean, debugfs tree/xattr/free state matches manifest"
done
[ "$clean_count" -ge 4 ] || fail "expected at least 4 clean exported images, checked $clean_count"

crash_count=0
for img in /w/crash/*.img; do
	[ -f "$img" ] || continue
	base=${img%.img}
	label=$(basename "${img%.img}")
	ALT_OPTS=
	DUMP_OPTS=
	backup=
	[ -f "$base.recovered" ] || fail "$label: missing GoOS recovered image $base.recovered"
	clean_fsck "$base.recovered" /tmp/recovered.fsck
	verify_state "$base.recovered" "$base"
	echo "$label: GoOS recovered image e2fsck -fn clean; debugfs state matches manifest"
	cp "$img" /tmp/replay-a.img
	rc=0
	e2fsck -fy /tmp/replay-a.img >/tmp/replay.log 2>&1 || rc=$?
	if [ "$rc" -le 1 ]; then
		if replay_allowed /tmp/replay.log; then
			cat /tmp/replay.log >&2
			fail "$label: e2fsck replay did more than journal recovery"
		fi
	else
		# Only a torn primary superblock permits opening the filesystem
		# through an explicit backup superblock.
		if ! grep -q -e "Superblock checksum does not match superblock" \
			-e "Superblock invalid" -e "superblock could not be read" /tmp/replay.log; then
			cat /tmp/replay.log >&2
			fail "$label: e2fsck -fy rc=$rc"
		fi
		cp /tmp/replay.log /tmp/replay-primary-fail.log
		for candidate in $(backup_candidates "$img"); do
			cp "$img" /tmp/replay-a.img
			rc=0
			e2fsck -fy -b "$candidate" /tmp/replay-a.img >/tmp/replay.log 2>&1 || rc=$?
			if [ "$rc" -le 1 ] && ! backup_replay_allowed /tmp/replay.log; then
				backup=$candidate
				break
			fi
			if [ "$rc" -le 1 ]; then
				echo "$label: backup $candidate produced non-replay output:" >&2
				cat /tmp/replay.log >&2
			fi
		done
		if [ -z "$backup" ]; then
			echo "$label: primary superblock could not be opened:" >&2
			cat /tmp/replay-primary-fail.log >&2
			cat /tmp/replay.log >&2
			fail "$label: e2fsck could not recover through an explicit backup superblock"
		fi
		echo "$label: torn primary superblock; e2fsck -fy -b $backup replayed the journal"
	fi
	primary_clean=0
	rc=0
	e2fsck -fn /tmp/replay-a.img >/tmp/a.fsck 2>&1 || rc=$?
	if [ "$rc" -eq 0 ] && clean_pass_only /tmp/a.fsck; then
		primary_clean=1
	fi
	if [ "$primary_clean" -eq 0 ]; then
		[ -n "$backup" ] || {
			cat /tmp/a.fsck >&2
			fail "$label: recovered image is not clean"
		}
		rc=0
		e2fsck -fn -b "$backup" /tmp/replay-a.img >/tmp/a.fsck 2>&1 || rc=$?
		if [ "$rc" -ne 0 ] || ! clean_pass_only /tmp/a.fsck; then
			cat /tmp/a.fsck >&2
			fail "$label: recovered image is not clean through backup $backup"
		fi
		ALT_OPTS="-s $backup"
		DUMP_OPTS="-o superblock=$backup"
		echo "$label: primary superblock still torn after replay; debugfs uses backup $backup"
	fi
	# A second -fy on the already recovered image must change nothing.
	rc=0
	if [ "$primary_clean" -eq 1 ]; then
		e2fsck -fy /tmp/replay-a.img >/tmp/replay-again.log 2>&1 || rc=$?
	else
		e2fsck -fy -b "$backup" /tmp/replay-a.img >/tmp/replay-again.log 2>&1 || rc=$?
	fi
	[ "$rc" -le 1 ] || {
		cat /tmp/replay-again.log >&2
		fail "$label: repeated e2fsck -fy rc=$rc"
	}
	if grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" /tmp/replay-again.log; then
		cat /tmp/replay-again.log >&2
		fail "$label: repeated e2fsck -fy modified the clean image"
	fi
	# The same cut replayed independently from the original bytes reaches the
	# same state.
	cp "$img" /tmp/replay-b.img
	rc=0
	if [ -n "$backup" ]; then
		e2fsck -fy -b "$backup" /tmp/replay-b.img >/tmp/replay-b.log 2>&1 || rc=$?
	else
		e2fsck -fy /tmp/replay-b.img >/tmp/replay-b.log 2>&1 || rc=$?
	fi
	[ "$rc" -le 1 ] || {
		cat /tmp/replay-b.log >&2
		fail "$label: second replay rc=$rc"
	}
	if [ -n "$backup" ]; then
		backup_replay_allowed /tmp/replay-b.log && {
			cat /tmp/replay-b.log >&2
			fail "$label: second backup replay did more than journal recovery and summary repair"
		}
	elif replay_allowed /tmp/replay-b.log; then
		cat /tmp/replay-b.log >&2
		fail "$label: second replay did more than journal recovery"
	fi
	rc=0
	if [ "$primary_clean" -eq 1 ]; then
		e2fsck -fn /tmp/replay-b.img >/tmp/b.fsck 2>&1 || rc=$?
	else
		e2fsck -fn -b "$backup" /tmp/replay-b.img >/tmp/b.fsck 2>&1 || rc=$?
	fi
	if [ "$rc" -ne 0 ] || ! clean_pass_only /tmp/b.fsck; then
		cat /tmp/b.fsck >&2
		fail "$label: second replay is not clean"
	fi
	verify_state /tmp/replay-a.img "$base"
	verify_state /tmp/replay-b.img "$base"
	ALT_OPTS=
	DUMP_OPTS=
	crash_count=$((crash_count + 1))
	echo "crash $label: e2fsck -fy replay only, clean -fn, debugfs state matches, replay idempotent"
done
[ "$crash_count" -ge 6 ] || fail "expected at least 6 exported crash images, checked $crash_count"
sync_count=$(find /w/crash -maxdepth 1 -name 'sync-*.img' | wc -l | tr -d ' ')
batch_count=$(find /w/crash -maxdepth 1 -name 'batch-*.img' | wc -l | tr -d ' ')
[ "$sync_count" -ge 3 ] && [ "$batch_count" -ge 3 ] || fail "expected at least 3 sync and 3 batch cuts, got $sync_count and $batch_count"
echo "xattr mutations: $clean_count clean images and $crash_count crash cuts verified independently"
