#!/bin/sh
# Regenerates only the M8b uninit fixtures in userspace/ext4/testdata using
# the pinned Alpine/e2fsprogs build. Existing fixture bytes and existing
# SHA256SUMS entries for other images are left untouched.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
dest=${1:-$here/../../userspace/ext4/testdata}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
docker run --rm -i --platform linux/amd64 "$IMAGE" sh -s <"$here/uninit-fixtures-build.sh" >"$work/out.tar"
tar xf "$work/out.tar" -C "$work"
[ -s "$work/uninit-fixtures.txt" ] || {
	echo "uninit fixture build failed" >&2
	exit 1
}
awk '$1 == "uninit-32" { found=1 } END { exit !found }' "$work/uninit-fixtures.tsv" || {
	echo "uninit fixture build produced no descriptor facts" >&2
	exit 1
}
grep -q '^tool: mke2fs 1\.47\.2 ' "$work/uninit-fixtures.txt" || {
	echo "unexpected e2fsprogs: $(grep '^tool:' "$work/uninit-fixtures.txt" || true)" >&2
	exit 1
}
for report in "$work"/uninit-*.fsck; do
	[ -f "$report" ] || continue
	if grep -qv -e '^e2fsck ' -e '^Pass [1-5]:' -e ': [0-9]*/[0-9]* files' "$report"; then
		echo "e2fsck reported problems in $report:" >&2
		cat "$report" >&2
		exit 1
	fi
done
mkdir -p "$dest"
cp "$work"/uninit-*.img.gz "$work"/uninit-*.dumpe2fs "$work"/uninit-*.groups.dumpe2fs \
	"$work/uninit-fixtures.tsv" "$work/uninit-fixtures.txt" "$dest"/
for name in uninit-32 uninit-wide uninit-control uninit-orphan uninit-seed; do
	[ -f "$dest/$name.img.gz" ] || {
		echo "missing generated fixture $name.img.gz" >&2
		exit 1
	}
	sum=$(shasum -a 256 "$dest/$name.img.gz" | awk '{print $1}')
	tmp="$dest/SHA256SUMS.tmp"
	if [ -f "$dest/SHA256SUMS" ]; then
		grep -v "  $name.img.gz$" "$dest/SHA256SUMS" >"$tmp" || true
	else
		: >"$tmp"
	fi
	printf '%s  %s.img.gz\n' "$sum" "$name" >>"$tmp"
	LC_ALL=C sort -k2 "$tmp" >"$dest/SHA256SUMS"
	rm -f "$tmp"
done
echo "uninit fixtures written to $dest"
