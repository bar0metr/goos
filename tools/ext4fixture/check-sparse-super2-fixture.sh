#!/bin/sh
# Independent M8c fixture gate. Verifies SHA256SUMS and raw provenance on the
# host, checks every raw byte invariant with check-sparse-super2-raw.py
# (geometry, placement, copies, checksums, lazy flags, guard blocks, journal),
# then runs pinned e2fsck -fn on all fixtures inside the pinned Alpine image.
# Missing tools or a missing fixture fail the gate; nothing is skipped.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
dest=${1:-$here/../../userspace/ext4/testdata}
[ -d "$dest" ] || { echo "check-sparse-super2-fixture: missing testdata directory $dest" >&2; exit 1; }
dest=$(cd "$dest" && pwd)
ALL_NAMES="sparse2-single sparse2-pair sparse2-zero sparse2-zero-gdt sparse2-one sparse2-one-gdt sparse2-two-diff sparse2-two-diff-gdt sparse2-both sparse2-both-gdt nonsparse nonsparse-gdt sparse2-flex sparse2-orphan sparse-super2 sparse-super2-gdt uninit-32 uninit-control uninit-nonflex"
NEW_NAMES="sparse2-single sparse2-pair sparse2-zero sparse2-zero-gdt sparse2-one sparse2-one-gdt sparse2-two-diff sparse2-two-diff-gdt sparse2-both sparse2-both-gdt nonsparse nonsparse-gdt sparse2-flex sparse2-orphan"
for tool in docker python3 gzip tar shasum; do
	command -v "$tool" >/dev/null || { echo "check-sparse-super2-fixture: missing $tool; this gate cannot be skipped" >&2; exit 1; }
done
(cd "$dest" && shasum -a 256 -c SHA256SUMS >/dev/null) || {
	echo "check-sparse-super2-fixture: fixture SHA256SUMS mismatch" >&2
	exit 1
}
for name in $NEW_NAMES; do
	for suffix in img.gz dumpe2fs groups.dumpe2fs; do
		[ -s "$dest/$name.$suffix" ] || { echo "check-sparse-super2-fixture: missing $dest/$name.$suffix" >&2; exit 1; }
	done
done
[ -s "$dest/sparse-super2-fixtures.tsv" ] && [ -s "$dest/sparse-super2-fixtures.txt" ] || {
	echo "check-sparse-super2-fixture: missing sparse-super2-fixtures provenance" >&2
	exit 1
}
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-check-sparse2-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/raw"
for name in $ALL_NAMES; do
	[ -s "$dest/$name.img.gz" ] || { echo "check-sparse-super2-fixture: missing $dest/$name.img.gz" >&2; exit 1; }
	gzip -dc "$dest/$name.img.gz" >"$work/raw/$name.img"
	[ -s "$work/raw/$name.img" ] || { echo "check-sparse-super2-fixture: empty raw image $name" >&2; exit 1; }
done
python3 "$here/check-sparse-super2-raw.py" "$work/raw" "$dest"

# shellcheck disable=SC2016
inner='
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs" >&2; mke2fs -V; exit 1; }
e2fsck -V 2>&1 | grep -q "^e2fsck 1.47.2 " || { echo "unexpected e2fsck" >&2; e2fsck -V; exit 1; }
fail() { echo "check-sparse-super2-fixture: $*" >&2; exit 1; }
clean() {
	if ! e2fsck -fn "$1" >"$1.fsck" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1.fsck"; then
		echo "e2fsck -fn reported problems in $1:" >&2
		cat "$1.fsck" >&2
		fail "$1"
	fi
}
mkdir -p /w && cd /w && tar xf -
for name in "$@"; do
	[ -s "/w/$name.img" ] || fail "missing /w/$name.img"
	clean "/w/$name.img"
	echo "e2fsck-fn-clean $name"
done
echo "sparse_super2 fixtures: pinned e2fsprogs 1.47.2, raw placement/checksums/lazy flags and e2fsck -fn clean for $# fixtures"
'
# shellcheck disable=SC2086
if ! tar -C "$work/raw" -cf - . | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c "$inner" sh $ALL_NAMES >"$work/out.log" 2>&1; then
	cat "$work/out.log" >&2
	exit 1
fi
cat "$work/out.log"
echo "check-sparse-super2-fixture: PASS raw independent checks and pinned e2fsck -fn for all 19 fixtures"
