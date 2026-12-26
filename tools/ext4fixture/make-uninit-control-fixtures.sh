#!/bin/sh
# Regenerates only the M8b control fixtures in userspace/ext4/testdata:
#   sparse-super2      read-only metadata_csum control with s_backup_bgs 1,7
#   sparse-super2-gdt  read-only GDT_CSUM control with s_backup_bgs 1,7
#   uninit-nonflex     writable GDT_CSUM control without flex_bg
# Existing fixture bytes and existing SHA256SUMS entries for other images stay
# untouched. Uses the pinned Alpine/e2fsprogs 1.47.2 build.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
dest=${1:-$here/../../userspace/ext4/testdata}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
docker run --rm -i --platform linux/amd64 "$IMAGE" sh -s <"$here/uninit-control-fixtures-build.sh" >"$work/out.tar"
tar xf "$work/out.tar" -C "$work"
[ -s "$work/uninit-control-fixtures.txt" ] || {
	echo "uninit control fixture build failed" >&2
	exit 1
}
awk '$1 == "sparse-super2" { found=1 } END { exit !found }' "$work/uninit-control-fixtures.tsv" || {
	echo "uninit control fixture build produced no sparse_super2 facts" >&2
	exit 1
}
grep -q '^tool: mke2fs 1\.47\.2 ' "$work/uninit-control-fixtures.txt" || {
	echo "unexpected e2fsprogs: $(grep '^tool:' "$work/uninit-control-fixtures.txt" || true)" >&2
	exit 1
}
for report in "$work"/sparse-super2*.fsck "$work"/uninit-nonflex.fsck; do
	[ -f "$report" ] || continue
	if grep -qv -e '^e2fsck ' -e '^Pass [1-5]:' -e ': [0-9]*/[0-9]* files' "$report"; then
		echo "e2fsck reported problems in $report:" >&2
		cat "$report" >&2
		exit 1
	fi
done
mkdir -p "$dest"
cp "$work"/sparse-super2*.img.gz "$work"/sparse-super2*.dumpe2fs \
	"$work"/uninit-nonflex.img.gz "$work"/uninit-nonflex.dumpe2fs \
	"$work"/uninit-nonflex.groups.dumpe2fs \
	"$work/uninit-control-fixtures.tsv" "$work/uninit-control-fixtures.txt" "$dest"/
for name in sparse-super2 sparse-super2-gdt uninit-nonflex; do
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
echo "uninit control fixtures written to $dest"
