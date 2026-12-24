#!/bin/sh
# Runs inside the pinned Alpine container (see check-orphan-mutations.sh).
# Checks exported orphan_file images with e2fsprogs 1.47.2: clean handoffs
# pass e2fsck -fn and match the GoOS tree; dirty crash cuts preserve their
# bytes, recover with only journal replay/orphan cleanup, match the GoOS
# recovered tree and clean image, and replay idempotently.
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
	echo "check-orphan-mutations: $*" >&2
	exit 1
}
clean_pass_only() {
	! grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1"
}
clean_fsck() { # image log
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
verify_tree() { # image manifest
	rm -rf /tmp/tree && mkdir /tmp/tree
	debugfs -R "rdump / /tmp/tree" "$1" >/dev/null 2>/tmp/rdump.err || {
		cat /tmp/rdump.err >&2
		fail "rdump $1 failed"
	}
	if grep -qi 'error' /tmp/rdump.err; then
		cat /tmp/rdump.err >&2
		fail "rdump $1 reported an error"
	fi
	rm -rf /tmp/tree/lost+found
	tree_manifest /tmp/tree >/tmp/linux.tree.tsv
	if ! cmp -s /tmp/linux.tree.tsv "$2"; then
		echo "debugfs tree differs from GoOS manifest for $1:" >&2
		diff -u "$2" /tmp/linux.tree.tsv >&2 || true
		fail "tree mismatch $1"
	fi
}
u32_at() {
	dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'
}
has_bit() { [ $(( $1 & $2 )) -ne 0 ]; }
raw_orphan_empty() { # image
	img=$1
	compat=$(u32_at "$img" $((1024 + 0x5C)))
	incompat=$(u32_at "$img" $((1024 + 0x60)))
	ro=$(u32_at "$img" $((1024 + 0x64)))
	last=$(u32_at "$img" $((1024 + 0xE8)))
	inum=$(u32_at "$img" $((1024 + 0x280)))
	has_bit "$compat" 0x1000 || fail "$img: orphan_file clear after recovery"
	[ "$inum" -ge 11 ] || fail "$img: invalid orphan inode $inum"
	! has_bit "$ro" 0x10000 || fail "$img: orphan_present still set after clean recovery"
	! has_bit "$incompat" 0x4 || fail "$img: needs_recovery still set after clean recovery"
	[ "$last" -eq 0 ] || fail "$img: s_last_orphan=$last after clean recovery"
	rm -f /tmp/orphan.bin
	debugfs -R "dump <$inum> /tmp/orphan.bin" "$img" >/dev/null 2>/tmp/df.err || {
		cat /tmp/df.err >&2
		fail "$img: cannot dump orphan inode $inum"
	}
	if grep -qi 'error\|not found\|invalid' /tmp/df.err; then
		cat /tmp/df.err >&2
		fail "$img: dump orphan inode $inum reported an error"
	fi
	size=$(wc -c </tmp/orphan.bin | tr -d ' ')
	[ "$size" -gt 0 ] && [ $((size % 4096)) -eq 0 ] || fail "$img: invalid orphan file size $size"
	blocks=$((size / 4096))
	[ "$blocks" -le 512 ] || fail "$img: orphan file has $blocks blocks"
	b=0
	while [ "$b" -lt "$blocks" ]; do
		magic=$(dd if=/tmp/orphan.bin bs=1 skip=$((b * 4096 + 4088)) count=4 2>/dev/null |
			od -An -tx4 | tr -d ' \n')
		[ "$magic" = "0b10ca04" ] || fail "$img: orphan block $b magic $magic"
		count=$(od -An -tu4 -v -j $((b * 4096)) -N 4088 /tmp/orphan.bin |
			tr -s ' \n' '\n' | sed '/^$/d;/^0$/d' | wc -l | tr -d ' ')
		[ "$count" -eq 0 ] || fail "$img: orphan block $b still holds $count inodes"
		b=$((b + 1))
	done
}
raw_orphan_nonempty() { # image
	img=$1
	inum=$(u32_at "$img" $((1024 + 0x280)))
	[ "$inum" -ge 11 ] || fail "$img: invalid raw orphan inode $inum"
	rm -f /tmp/orphan.bin
	# A raw cut can have an unflushed bitmap checksum; catastrophic mode reads
	# the on-disk orphan inode without demanding a replay first.
	debugfs -c -R "dump <$inum> /tmp/orphan.bin" "$img" >/dev/null 2>/tmp/df.err || {
		cat /tmp/df.err >&2
		fail "$img: cannot dump raw orphan inode $inum"
	}
	if grep -qi 'error\|not found\|invalid' /tmp/df.err; then
		cat /tmp/df.err >&2
		fail "$img: raw orphan dump reported an error"
	fi
	size=$(wc -c </tmp/orphan.bin | tr -d ' ')
	blocks=$((size / 4096))
	total=0 b=0
	while [ "$b" -lt "$blocks" ]; do
		count=$(od -An -tu4 -v -j $((b * 4096)) -N 4088 /tmp/orphan.bin |
			tr -s ' \n' '\n' | sed '/^$/d;/^0$/d' | wc -l | tr -d ' ')
		total=$((total + count))
		b=$((b + 1))
	done
	[ "$total" -gt 0 ] || fail "$img: dirty crash image has no orphan entry to recover"
}

clean_count=0
for img in /w/clean/*.img; do
	[ -f "$img" ] || continue
	base=${img%.img}
	label=$(basename "${img%.img}")
	clean_fsck "$img" /tmp/clean.fsck
	verify_tree "$img" "$base.tree.tsv"
	raw_orphan_empty "$img"
	clean_count=$((clean_count + 1))
	echo "clean $label: e2fsck -fn clean, debugfs tree matches, orphan file empty and clean"
done
[ "$clean_count" -ge 2 ] || fail "expected at least 2 clean orphan images, checked $clean_count"

crash_count=0
sync_count=0
batch_count=0
truncate_count=0
for img in /w/crash/*.img; do
	[ -f "$img" ] || continue
	base=${img%.img}
	label=$(basename "${img%.img}")
	[ -f "$base.recovered" ] || fail "$label: missing GoOS recovered clean image"
	[ -f "$base.tree.tsv" ] || fail "$label: missing tree manifest"
	[ -f "$base.raw.sha256" ] || fail "$label: missing raw hash manifest"
	(cd /w/crash && sha256sum -c "$label.raw.sha256") >/dev/null ||
		fail "$label: preserved dirty image bytes changed"
	case "$label" in
	sync-*) sync_count=$((sync_count + 1)) ;;
	batch-*) batch_count=$((batch_count + 1)) ;;
	truncate-*) truncate_count=$((truncate_count + 1)) ;;
	*) fail "$label: unknown crash prefix" ;;
	esac
	# The raw cut must remain recovery-required and contain orphan work.
	rc=0
	e2fsck -fn "$img" >/tmp/raw.fsck 2>&1 || rc=$?
	if [ "$rc" -eq 0 ] && clean_pass_only /tmp/raw.fsck; then
		fail "$label: raw dirty image passes e2fsck -fn"
	fi
	raw_orphan_nonempty "$img"

	# The clean image GoOS produced from the same cut ends clean.
	clean_fsck "$base.recovered" /tmp/recovered.fsck
	verify_tree "$base.recovered" "$base.tree.tsv"
	raw_orphan_empty "$base.recovered"

	# Pinned e2fsck recovers a copy of the raw cut independently.
	cp "$img" /tmp/replay-a.img
	rc=0
	e2fsck -fy /tmp/replay-a.img >/tmp/replay.log 2>&1 || rc=$?
	if [ "$rc" -gt 1 ] || recovery_allowed /tmp/replay.log; then
		cat /tmp/replay.log >&2
		fail "$label: e2fsck -fy did more than journal/orphan recovery"
	fi
	clean_fsck /tmp/replay-a.img /tmp/replay-a.fsck
	verify_tree /tmp/replay-a.img "$base.tree.tsv"
	raw_orphan_empty /tmp/replay-a.img

	# A second -fy on the recovered copy must not change anything.
	rc=0
	e2fsck -fy /tmp/replay-a.img >/tmp/replay-again.log 2>&1 || rc=$?
	[ "$rc" -le 1 ] || {
		cat /tmp/replay-again.log >&2
		fail "$label: repeated e2fsck -fy rc=$rc"
	}
	if ! clean_pass_only /tmp/replay-again.log; then
		cat /tmp/replay-again.log >&2
		fail "$label: repeated e2fsck -fy modified the clean image"
	fi

	# A second independent replay from the original bytes reaches the same state.
	cp "$img" /tmp/replay-b.img
	rc=0
	e2fsck -fy /tmp/replay-b.img >/tmp/replay-b.log 2>&1 || rc=$?
	if [ "$rc" -gt 1 ] || recovery_allowed /tmp/replay-b.log; then
		cat /tmp/replay-b.log >&2
		fail "$label: second independent e2fsck replay did more than recovery"
	fi
	clean_fsck /tmp/replay-b.img /tmp/replay-b.fsck
	verify_tree /tmp/replay-b.img "$base.tree.tsv"
	raw_orphan_empty /tmp/replay-b.img

	crash_count=$((crash_count + 1))
	echo "crash $label: raw dirty preserved, GoOS/e2fsck trees match, clean -fn, repeated replay idempotent"
done
[ "$crash_count" -ge 4 ] || fail "expected at least 4 crash images, checked $crash_count"
[ "$sync_count" -ge 2 ] || fail "expected at least 2 sync crash images, got $sync_count"
[ "$batch_count" -ge 2 ] || fail "expected at least 2 batch crash images, got $batch_count"
[ "$truncate_count" -ge 1 ] || fail "expected at least 1 truncated linked-file crash image, got $truncate_count"
echo "orphan mutations: $clean_count clean images and $crash_count crash cuts verified independently"
