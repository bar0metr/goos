#!/bin/sh
# Independent pinned-e2fsprogs check of the committed M8b fixtures. It needs
# Docker; a missing checker or an unmet lazy/wide/profile precondition fails
# the gate rather than silently skipping.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
dest=$here/../../userspace/ext4/testdata
command -v docker >/dev/null || { echo "check-uninit-fixture: docker not found; this gate cannot be skipped" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
CONTROL_NAMES="sparse-super2 sparse-super2-gdt uninit-nonflex"
PRIMARY_NAMES="uninit-32 uninit-wide uninit-control uninit-orphan uninit-seed"
for name in $PRIMARY_NAMES $CONTROL_NAMES; do
	[ -f "$dest/$name.img.gz" ] || { echo "missing $name fixture" >&2; exit 1; }
	gzip -dc "$dest/$name.img.gz" >"$work/$name.img"
done
(cd "$dest" && shasum -a 256 -c SHA256SUMS >/dev/null) || {
	echo "check-uninit-fixture: fixture SHA256SUMS mismatch" >&2
	exit 1
}
for name in $PRIMARY_NAMES $CONTROL_NAMES; do
	sum=$(awk -v f="$name.img.gz" '$2 == f { print $1 }' "$dest/SHA256SUMS")
	[ -n "$sum" ] || { echo "check-uninit-fixture: $name.img.gz absent from SHA256SUMS" >&2; exit 1; }
	provenance=uninit-fixtures.txt
	case " $CONTROL_NAMES " in
		*" $name "*) provenance=uninit-control-fixtures.txt ;;
	esac
	grep -F "$name.img.gz sha256: $sum" "$dest/$provenance" >/dev/null || {
		echo "check-uninit-fixture: provenance lacks $name.img.gz sha256 $sum" >&2
		exit 1
	}
done
cp "$dest/uninit-fixtures.tsv" "$dest/uninit-fixtures.txt" \
	"$dest/uninit-control-fixtures.tsv" "$dest/uninit-control-fixtures.txt" \
	"$dest/SHA256SUMS" "$work"/
# shellcheck disable=SC2086
tar -C "$work" -cf - . | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" sh -c '
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs" >&2; mke2fs -V; exit 1; }
mkdir /w && cd /w && tar xf -
clean() {
	if ! e2fsck -fn "$1" >"$1.fsck" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1.fsck"; then
		echo "e2fsck -fn reported problems in $1:" >&2; cat "$1.fsck" >&2; exit 1
	fi
}
u32() { dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d " \n"; }
u16() { dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d " \n"; }
has() { [ $(( $1 & $2 )) -ne 0 ]; }

require_profile() {
	img=$1 want_ro=$2 want_incompat=$3 want_desc=$4
	compat=$(u32 "$img" $((1024 + 0x5C)))
	incompat=$(u32 "$img" $((1024 + 0x60)))
	ro=$(u32 "$img" $((1024 + 0x64)))
	desc_field=$(u16 "$img" $((1024 + 0xFE)))
	if has "$want_ro" 0x400; then has "$ro" 0x400 || { echo "$img: metadata_csum missing" >&2; exit 1; }; else ! has "$ro" 0x400 || { echo "$img: unexpected metadata_csum" >&2; exit 1; }; fi
	if has "$want_ro" 0x10; then has "$ro" 0x10 || { echo "$img: uninit_bg missing" >&2; exit 1; }; else ! has "$ro" 0x10 || { echo "$img: unexpected uninit_bg" >&2; exit 1; }; fi
	if [ "$want_desc" = 32 ]; then
		! has "$incompat" 0x80 || { echo "$img: 32-byte fixture unexpectedly has 64bit" >&2; exit 1; }
		! has "$incompat" 0x2000 || { echo "$img: unexpected csum_seed" >&2; exit 1; }
		[ "$desc_field" = 0 ] || [ "$desc_field" = 32 ] || { echo "$img: desc field $desc_field" >&2; exit 1; }
	else
		has "$incompat" 0x80 || { echo "$img: 64bit missing" >&2; exit 1; }
		[ "$desc_field" = "$want_desc" ] || { echo "$img: desc field $desc_field, want $want_desc" >&2; exit 1; }
	fi
	if has "$want_incompat" 0x2000; then has "$incompat" 0x2000 || { echo "$img: metadata_csum_seed missing" >&2; exit 1; }; fi
	if has "$want_ro" 0x1000; then has "$compat" 0x1000 || { echo "$img: orphan_file missing" >&2; exit 1; }; fi
}

require_profile uninit-32.img 0x10 0 32
require_profile uninit-wide.img 0x10 0 128
require_profile uninit-control.img 0x400 0 128
require_profile uninit-orphan.img 0x10 0 64
require_profile uninit-seed.img 0x400 0x2000 64
require_profile sparse-super2.img 0x400 0 64
require_profile sparse-super2-gdt.img 0x10 0 32
require_profile uninit-nonflex.img 0x10 0 32

for img in sparse-super2.img sparse-super2-gdt.img; do
	compat=$(u32 "$img" $((1024 + 0x5C)))
	ro=$(u32 "$img" $((1024 + 0x64)))
	has "$compat" 0x200 || { echo "$img: sparse_super2 missing" >&2; exit 1; }
	! has "$ro" 0x1 || { echo "$img: sparse_super classic unexpectedly set" >&2; exit 1; }
	[ "$(u32 "$img" $((1024 + 0x24C)))" = 1 ] || { echo "$img: backup_bgs[0] not 1" >&2; exit 1; }
	[ "$(u32 "$img" $((1024 + 0x250)))" = 7 ] || { echo "$img: backup_bgs[1] not 7" >&2; exit 1; }
done
! has "$(u32 uninit-nonflex.img $((1024 + 0x60)))" 0x200 || {
	echo "uninit-nonflex.img: flex_bg unexpectedly set" >&2
	exit 1
}

for img in uninit-32.img uninit-wide.img uninit-control.img; do
	clean "$img"
	awk -v n="${img%.img}" "\$1 == n && \$2 == 0 { found=1 } END { exit !found }" uninit-fixtures.tsv || { echo "$img: no group facts" >&2; exit 1; }
	# Raw group facts: at least one BLOCK_UNINIT and one INODE_UNINIT group.
	awk -v n="${img%.img}" "\$1 == n { f=\$3+0; if (f % 8 >= 2) b=1; if (f % 2 >= 1) i=1 } END { exit !(b && i) }" uninit-fixtures.tsv || { echo "$img: lacks real BLOCK_UNINIT/INODE_UNINIT groups" >&2; exit 1; }
	first=$(u32 "$img" $((1024 + 0x14)))
	blocks=$(u32 "$img" $((1024 + 0x04)))
	pergroup=$(u32 "$img" $((1024 + 0x20)))
	rem=$(( (blocks - first) % pergroup ))
	[ "$rem" -gt 0 ] && [ "$rem" -lt "$pergroup" ] || {
		echo "$img: last group is not partial (remainder $rem)" >&2
		exit 1
	}
done
clean uninit-orphan.img
clean uninit-seed.img
clean sparse-super2.img
clean sparse-super2-gdt.img
clean uninit-nonflex.img
[ "$(u32 uninit-seed.img $((1024 + 0x270)))" != "0" ] || { echo "uninit-seed has no stored seed" >&2; exit 1; }
echo "uninit fixtures: pinned e2fsprogs, profiles/flags/partial geometry and e2fsck -fn clean"
'
