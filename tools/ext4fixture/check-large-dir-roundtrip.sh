#!/bin/sh
# Checks a Linux 6.12 -> GoOS -> Linux -> GoOS large_dir handoff image
# with pinned e2fsprogs. usage: check-large-dir-roundtrip.sh MODE DIR
# MODE: linux1|goos1|linux2|goos2|dirty|recover
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
mode=${1:?linux1, goos1, linux2, goos2, dirty or recover required}
dir=${2:?directory with large-dir.img required}
case "$mode" in linux1|goos1|linux2|goos2|dirty|recover) ;; *) echo "check-large-dir-roundtrip: unknown mode $mode" >&2; exit 1 ;; esac
[ -f "$dir/large-dir.img" ] || { echo "check-large-dir-roundtrip: $dir lacks large-dir.img" >&2; exit 1; }
command -v docker >/dev/null || { echo "check-large-dir-roundtrip: docker not found; cannot skip" >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-check-large-dir-roundtrip.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in"
cp "$dir/large-dir.img" "$work/in/"
tar -C "$work/in" -cf - . | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c '
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { echo "apk add e2fsprogs failed 3 times:" >&2; cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs" >&2; exit 1; }
mkdir /w && cd /w && tar xf -
mode=$1
fail() { echo "check-large-dir-roundtrip [$mode]: $*" >&2; exit 1; }
clean() {
	if ! e2fsck -fn large-dir.img >large-dir.fsck 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" large-dir.fsck; then
		cat large-dir.fsck >&2; fail "e2fsck -fn not clean"; fi
}
cat_file() {
	out=$(debugfs -R "cat $1" large-dir.img 2>/dev/null) || fail "debugfs cat $1 failed"
	[ "$out" = "$2" ] || fail "$1 = \"$out\", want \"$2\""
}
expect() {
	debugfs -R "stat $1" large-dir.img >/dev/null 2>&1 || fail "$1 missing"
}
if [ "$mode" = dirty ]; then
	dumpe2fs -h large-dir.img 2>/dev/null | grep -q needs_recovery || fail "dirty raw cut lacks needs_recovery"
	dumpe2fs -h large-dir.img 2>/dev/null | grep -q large_dir || fail "dirty raw cut lacks large_dir"
	echo "large-dir-roundtrip dirty: raw needs_recovery preserved; replay checked after recovery"
	exit 0
fi
clean
dumpe2fs -h large-dir.img 2>/dev/null | grep -q large_dir || fail "large_dir bit lost"
dumpe2fs -h large-dir.img 2>/dev/null | grep -q metadata_csum || fail "metadata_csum lost"
debugfs -R "htree_dump /qatree" large-dir.img >qatree.htree 2>/dev/null
grep -Eq "Indirect levels: *2" qatree.htree || fail "qatree depth is not 2"
cat_file /qatree/linux1.txt "created by linux1"
cat_file /qatree/linux-dir/child.txt "linux child"
expect /qatree/n0000000
if [ "$mode" = goos1 ] || [ "$mode" = linux2 ] || [ "$mode" = goos2 ] || [ "$mode" = recover ]; then
	cat_file /qatree/goos1.txt "created by goos1"
	cat_file /qatree/goos-dir/child.txt "goos1 child"
fi
if [ "$mode" = goos2 ] || [ "$mode" = recover ]; then
	cat_file /qatree/linux2.txt "created by linux2"
	cat_file /linux2-top.txt "linux2 top"
fi
if [ "$mode" = goos2 ]; then
	cat_file /qatree/goos2.txt "created by goos2"
fi
if [ "$mode" = recover ]; then
	cat_file /qatree/goos2.txt "created by goos2"
	cat_file /qatree/dirty.txt "dirty-cut"
	cat_file /qatree/recovered.txt "recovered"
fi
echo "large-dir-roundtrip $mode: e2fsck -fn clean, large_dir depth 2 and expected files verified"
' _ "$mode" >"$work/out.log" 2>&1 || {
	cat "$work/out.log" >&2
	exit 1
}
cat "$work/out.log"
