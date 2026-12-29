#!/bin/sh
# Regenerates only the M8c sparse_super2 fixtures in userspace/ext4/testdata
# with the pinned Alpine/e2fsprogs 1.47.2 image. Existing fixture bytes and
# existing SHA256SUMS entries stay untouched; only the new sparse2-*/nonsparse-*
# images and sparse-super2-fixtures.{tsv,txt} are written.
# The classic controls and existing sparse-super2/sparse-super2-gdt fixtures
# are read for provenance but never modified.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
dest=${1:-$here/../../userspace/ext4/testdata}
mkdir -p "$dest"
dest=$(cd "$dest" && pwd)
for tool in docker python3 shasum gzip tar; do
	command -v "$tool" >/dev/null || { echo "make-sparse-super2-fixtures: missing $tool" >&2; exit 1; }
done
NEW_NAMES="sparse2-single sparse2-pair sparse2-zero sparse2-zero-gdt sparse2-one sparse2-one-gdt sparse2-two-diff sparse2-two-diff-gdt sparse2-both sparse2-both-gdt nonsparse nonsparse-gdt sparse2-flex sparse2-orphan"
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-sparse2-fixtures.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/out"
# shellcheck disable=SC2086
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -s <"$here/sparse-super2-fixtures-build.sh" >"$work/out.tar"; then
	echo "make-sparse-super2-fixtures: container fixture build failed" >&2
	exit 1
fi
tar xf "$work/out.tar" -C "$work/out"
[ -s "$work/out/sparse-super2-versions.txt" ] || {
	echo "sparse2 fixture build produced no version record" >&2
	exit 1
}
grep -q '^tool: mke2fs 1\.47\.2 ' "$work/out/sparse-super2-versions.txt" || {
	echo "unexpected e2fsprogs: $(grep '^tool:' "$work/out/sparse-super2-versions.txt" || true)" >&2
	exit 1
}
grep -q '^e2fsck: e2fsck 1\.47\.2 ' "$work/out/sparse-super2-versions.txt" || {
	echo "unexpected e2fsck: $(grep '^e2fsck:' "$work/out/sparse-super2-versions.txt" || true)" >&2
	exit 1
}
for name in $NEW_NAMES; do
	for suffix in img.gz dumpe2fs groups.dumpe2fs fsck; do
		[ -s "$work/out/$name.$suffix" ] || {
			echo "missing generated sparse2 fixture artifact: $name.$suffix" >&2
			exit 1
		}
	done
	if grep -qv -e '^e2fsck ' -e '^Pass [1-5]:' -e ': [0-9]*/[0-9]* files' "$work/out/$name.fsck"; then
		echo "e2fsck reported problems in $name:" >&2
		cat "$work/out/$name.fsck" >&2
		exit 1
	fi
done
# Existing controls are reused and must be present for the combined provenance.
for name in sparse-super2 sparse-super2-gdt uninit-32 uninit-control uninit-nonflex; do
	[ -s "$dest/$name.img.gz" ] || {
		echo "missing reused fixture $dest/$name.img.gz" >&2
		exit 1
	}
done
python3 "$here/sparse-super2-fixtures-report.py" --built "$work/out" --dest "$dest" --out "$work/out"
[ -s "$work/out/sparse-super2-fixtures.tsv" ] && [ -s "$work/out/sparse-super2-fixtures.txt" ] || {
	echo "sparse2 fixture report missing" >&2
	exit 1
}
for name in $NEW_NAMES sparse-super2 sparse-super2-gdt uninit-32 uninit-control uninit-nonflex; do
	awk -v n="$name" '$1 == n { found=1 } END { exit !found }' "$work/out/sparse-super2-fixtures.tsv" || {
		echo "sparse2 provenance lacks fixture $name" >&2
		exit 1
	}
done
mkdir -p "$dest"
for name in $NEW_NAMES; do
	cp "$work/out/$name.img.gz" "$work/out/$name.dumpe2fs" "$work/out/$name.groups.dumpe2fs" "$dest"/
done
cp "$work/out/sparse-super2-fixtures.tsv" "$work/out/sparse-super2-fixtures.txt" "$dest"/
for name in $NEW_NAMES; do
	[ -f "$dest/$name.img.gz" ] || {
		echo "missing generated fixture $name.img.gz" >&2
		exit 1
	}
	sum=$(shasum -a 256 "$dest/$name.img.gz" | awk '{print $1}')
	tmp=$(mktemp "$dest/SHA256SUMS.tmp.XXXXXX")
	grep -v "  $name.img.gz$" "$dest/SHA256SUMS" >"$tmp" || true
	printf '%s  %s.img.gz\n' "$sum" "$name" >>"$tmp"
	LC_ALL=C sort -k2 "$tmp" >"$dest/SHA256SUMS"
	rm -f "$tmp"
done
echo "sparse_super2 fixtures written to $dest"
