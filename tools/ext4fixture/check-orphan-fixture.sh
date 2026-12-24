#!/bin/sh
# Independent precondition check of the committed orphan_file fixtures with
# the pinned Alpine e2fsprogs 1.47.2 container. Re-runs the raw-byte checks,
# e2fsck -fn on clean images, e2fsck -fy recovery on copies of recovery-
# required images, and e2fsck -fn after recovery. It also proves that the
# committed gzips match SHA256SUMS, appear in provenance, and rebuild byte
# identically from the decompressed committed fixtures.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
data=$repo/userspace/ext4/testdata
for name in orphan-clean orphan-dirty orphan-classic orphan-small; do
	[ -s "$data/$name.img.gz" ] || {
		echo "check-orphan-fixture: $data/$name.img.gz missing; run tools/ext4fixture/make-orphan-fixtures.sh" >&2
		exit 1
	}
done
for extra in orphan-fixtures.tsv orphan-fixtures.txt; do
	[ -s "$data/$extra" ] || {
		echo "check-orphan-fixture: $data/$extra missing" >&2
		exit 1
	}
done
command -v docker >/dev/null || {
	echo "check-orphan-fixture: docker not found; this gate cannot be skipped" >&2
	exit 1
}
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-check-orphan-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in" "$work/out"
awk '$2 ~ /^orphan-.*\.img\.gz$/ { print }' "$data/SHA256SUMS" >"$work/orphan.sha256"
[ "$(wc -l <"$work/orphan.sha256" | tr -d ' ')" -eq 4 ] || {
	echo "check-orphan-fixture: SHA256SUMS does not pin exactly four orphan images" >&2
	exit 1
}
(cd "$data" && shasum -a 256 -c "$work/orphan.sha256")
for name in orphan-clean orphan-dirty orphan-classic orphan-small; do
	sum=$(awk -v f="$name.img.gz" '$2 == f { print $1 }' "$data/SHA256SUMS")
	[ -n "$sum" ] || {
		echo "check-orphan-fixture: $name.img.gz absent from SHA256SUMS" >&2
		exit 1
	}
	grep -F "$name.img.gz sha256: $sum" "$data/orphan-fixtures.txt" >/dev/null || {
		echo "check-orphan-fixture: provenance lacks $name.img.gz sha256 $sum" >&2
		exit 1
	}
	gzip -dc "$data/$name.img.gz" >"$work/in/$name.img"
done
cp "$here/orphan-fixtures-verify.sh" "$work/in/verify.sh"
cp "$data/linux-orphan.log" "$work/in/linux.log"
tar -C "$work/in" -cf "$work/in.tar" .
# shellcheck disable=SC2086
if ! docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/verify.sh' \
	<"$work/in.tar" >"$work/out.tar" 2>"$work/err.log"; then
	cat "$work/err.log" >&2
	exit 1
fi
tar -xf "$work/out.tar" -C "$work/out"
cmp -s "$work/out/orphan-fixtures.tsv" "$data/orphan-fixtures.tsv" || {
	echo "check-orphan-fixture: raw orphan summary differs from committed orphan-fixtures.tsv" >&2
	diff -u "$data/orphan-fixtures.tsv" "$work/out/orphan-fixtures.tsv" >&2 || true
	exit 1
}
for name in orphan-clean orphan-dirty orphan-classic orphan-small; do
	cmp -s "$work/out/$name.img.gz" "$data/$name.img.gz" || {
		echo "check-orphan-fixture: rebuilt $name.img.gz differs from committed bytes" >&2
		exit 1
	}
done
echo "orphan fixtures: hashes/provenance match; e2fsck -fn clean; raw orphan inode, tails, magic, slots and recovery verified; rebuilt bytes identical"
