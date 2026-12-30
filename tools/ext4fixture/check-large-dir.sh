#!/bin/sh
# Checks the partition extracted by tests/boot/ext4-large-dir.sh with pinned
# e2fsprogs 1.47.2. usage: check-large-dir.sh DIR (contains large-dir.img)
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
dir=${1:?directory with large-dir.img required}
[ -f "$dir/large-dir.img" ] || { echo "check-large-dir: $dir lacks large-dir.img" >&2; exit 1; }
command -v docker >/dev/null || { echo "check-large-dir: docker not found; this gate cannot be skipped" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/large-dir.img" "$work/in/"
tar -C "$work/in" -cf - . | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" sh -c '
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { echo "apk add e2fsprogs failed 3 times:" >&2; cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2; exit 1; }
mkdir /w && cd /w && tar xf -
fail() { echo "check-large-dir: $*" >&2; exit 1; }
if ! e2fsck -fn large-dir.img >large-dir.fsck 2>&1 ||
	grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" large-dir.fsck; then
	cat large-dir.fsck >&2; fail "e2fsck -fn not clean"
fi
dumpe2fs -h large-dir.img 2>/dev/null | grep -q "large_dir" || fail "large_dir bit missing after GoOS mutations"
dumpe2fs -h large-dir.img 2>/dev/null | grep -q "metadata_csum" || fail "metadata_csum missing"
debugfs -R "htree_dump /qatree" large-dir.img >qatree.htree 2>/dev/null
grep -Eq "Indirect levels: *2" qatree.htree || fail "qatree indirect levels not 2 after mutations"
for spec in "cat /qatree/guest2.txt|guest-created-2" "cat /guest-renamed.txt|guest-created" "cat /qatree/guest-dir/child.txt|guest-child"; do
	cmd=${spec%%|*}
	want=${spec#*|}
	out=$(debugfs -R "$cmd" large-dir.img 2>/dev/null) || fail "debugfs $cmd failed"
	[ "$out" = "$want" ] || fail "debugfs $cmd = $out, want $want"
done
mkdir tree
debugfs -R "rdump / tree" large-dir.img >/dev/null 2>debugfs.err
[ ! -e tree/qatree/n0000000 ] || fail "deleted deep-tree sentinel still present"
[ -f tree/qatree/guest2.txt ] || fail "guest2.txt missing"
[ -f tree/guest-renamed.txt ] || fail "guest-renamed.txt missing"
[ -f tree/qatree/guest-dir/child.txt ] || fail "guest-dir child missing"
count=$(find tree/qatree -mindepth 1 | wc -l | tr -d " ")
[ "$count" -eq 1273 ] || fail "qatree entry count $count, want 1273"
echo "large-dir: e2fsck -fn clean, depth 2 preserved, guest files and 1273 qatree entries verified"
'
echo "PASS check-large-dir (extracted GoOS guest partition checked by pinned e2fsprogs)"
