#!/bin/sh
# M8d independent checker for the GOOS_EXT4_LARGE_DIR_EXPORT inventory.
#
# TestQALargeDirExportImages writes six clean deep/CRC16 images and three
# deterministic crash cuts around commit/checkpoint. This script:
#   1. validates the fixed inventory and raw tree/meta/manifest invariants
#      with the independent Python checker;
#   2. requires pinned e2fsprogs 1.47.2 in the pinned Alpine container:
#      e2fsck -fn clean pass-only on every clean image and on every
#      recovered cut, debugfs tree equality with the predeclared manifest,
#      and e2fsck -fy recovery of every dirty cut limited to journal replay
#      and standard recovery diagnostics;
#   3. requires the raw exported inputs to stay byte-identical.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
for tool in docker python3 gzip tar shasum go; do
	command -v "$tool" >/dev/null || { echo "check-large-dir-mutations: missing $tool; gate cannot be skipped" >&2; exit 1; }
done
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-large-dir-mutations.XXXXXX")
trap 'rm -rf "$work"' EXIT
out=$work/out
mkdir -p "$out"

(cd "$repo" && GOOS_EXT4_LARGE_DIR_EXPORT="$out" go test -count=1 -run '^TestQALargeDirExportImages$' ./userspace/ext4)

echo "check-large-dir-mutations: verifying fixed inventory"
clean_count=$(find "$out/clean" -maxdepth 1 -name '*.img' | wc -l | tr -d ' ')
crash_count=$(find "$out/crash" -maxdepth 1 -name '*.img' | wc -l | tr -d ' ')
[ "$clean_count" -eq 6 ] || { echo "expected 6 clean exports, found $clean_count" >&2; exit 1; }
[ "$crash_count" -eq 3 ] || { echo "expected 3 crash cuts, found $crash_count" >&2; exit 1; }
for name in clean-leaf-d0 clean-node-d1 clean-root-large-d2 clean-crc16-d1 clean-crc16-node-d1 clean-crc16-large-d2; do
	[ -s "$out/clean/$name.img" ] && [ -s "$out/clean/$name.manifest.tsv" ] && [ -s "$out/clean/$name.meta" ] || {
		echo "missing clean export $name" >&2; exit 1; }
done
for name in crash-old-precommit crash-new-committed crash-new-checkpoint; do
	[ -s "$out/crash/$name.img" ] && [ -s "$out/crash/$name.manifest.tsv" ] && [ -s "$out/crash/$name.meta" ] || {
		echo "missing crash export $name" >&2; exit 1; }
done
for name in replay-committed-cut.img replay-interrupted.img replay-interrupted.meta replay-events.tsv; do
	[ -s "$out/replay/$name" ] || { echo "missing interrupted replay evidence $name" >&2; exit 1; }
done

python3 "$here/check-large-dir-mutations-raw.py" "$out"

before=$work/before.sha
after=$work/after.sha
(cd "$out" && find . -name '*.img' -type f | LC_ALL=C sort | while IFS= read -r f; do
	shasum -a 256 "$f"
done) >"$before"

# shellcheck disable=SC2086
tar -C "$work" -cf - out/clean out/crash | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" sh -c '
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { echo "apk add e2fsprogs failed 3 times:" >&2; cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2; exit 1; }
mkdir /w && cd /w && tar xf -
clean() {
	if ! e2fsck -fn "$1" >"$1.fsck" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1.fsck"; then
		echo "e2fsck -fn reported problems in $1:" >&2
		cat "$1.fsck" >&2
		return 1
	fi
}
manifest() {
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
same() {
	rm -rf "$1.tree" && mkdir "$1.tree"
	debugfs -R "rdump / $1.tree" "$1" >/dev/null 2>"$1.debugfs"
	rm -rf "$1.tree/lost+found"
	manifest "$1.tree" >"$1.linux.tsv"
	if ! cmp -s "$1.linux.tsv" "$2"; then
		echo "debugfs sees a different tree in $1:" >&2
		diff "$2" "$1.linux.tsv" | head -20 >&2
		return 1
	fi
}
status=0
checked=0
for img in out/clean/*.img; do
	name=${img%.img}
	clean "$img" && same "$img" "$name.manifest.tsv" || { status=1; continue; }
	echo "$name: e2fsck clean, debugfs tree matches manifest"
	checked=$((checked + 1))
done
replayed=0
for img in out/crash/*.img; do
	name=${img%.img}
	rc=0
	e2fsck -fy "$img" >"$name.replay" 2>&1 || rc=$?
	if [ "$rc" -gt 1 ] ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" -e ": recovering journal" \
			-e "^$" -e ": \*\*\*\*\* FILE SYSTEM WAS MODIFIED \*\*\*\*\*$" \
			-e "^Clearing orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" \
			-e "^Truncating orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" "$name.replay"; then
		echo "e2fsck replay of $img did more than recover:" >&2
		cat "$name.replay" >&2
		status=1
		continue
	fi
	clean "$img" && same "$img" "$name.manifest.tsv" || { status=1; continue; }
	echo "$name: e2fsck replayed, tree matches the predeclared GoOS manifest"
	replayed=$((replayed + 1))
done
[ "$checked" -eq 6 ] && [ "$replayed" -eq 3 ] || status=1
exit $status
'

(cd "$out" && find . -name '*.img' -type f | LC_ALL=C sort | while IFS= read -r f; do
	shasum -a 256 "$f"
done) >"$after"
cmp -s "$before" "$after" || { echo "raw exported images changed during checking" >&2; exit 1; }
echo "PASS check-large-dir-mutations (6 clean, 3 deterministic crash cuts, raw inputs unchanged)"
