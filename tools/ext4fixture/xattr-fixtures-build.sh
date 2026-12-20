#!/bin/sh
# Runs inside the pinned Alpine container (see make-xattr-fixtures.sh).
# Builds the three raw base images with pinned e2fsprogs 1.47.2 and extracts
# the kernel modules the Linux guest needs from modloop-virt. Standard output
# is a tar of the results; diagnostics go to standard error only.
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra squashfs-tools >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || {
		echo "apk add e2fsprogs e2fsprogs-extra squashfs-tools failed 3 times:" >&2
		cat /tmp/apk.log >&2
		exit 1
	}
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || {
	echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2
	exit 1
}
export E2FSPROGS_FAKE_TIME=1767225600 # 2026-01-01 00:00:00 UTC
FULL=has_journal,ext_attr,resize_inode,dir_index,filetype,extent,flex_bg,sparse_super,large_file,huge_file,dir_nlink,extra_isize,metadata_csum,64bit
STAMP=202601010000.00
out=/out
mkdir -p "$out/modules"

# The Linux 6.12 guest looks for the ext4 dependencies; the kernel has the
# virtio core and the block driver as modules too, so include everything
# that exists and let the init script insmod what it finds.
unsquashfs -d /tmp/modloop /w/modloop-virt >/tmp/unsquash.log 2>&1 || {
	echo "unsquashfs of modloop-virt failed:" >&2
	cat /tmp/unsquash.log >&2
	exit 1
}
for name in crc32c_generic crc16 mbcache jbd2 ext4 virtio virtio_ring virtio_pci \
	virtio_pci_legacy_dev virtio_pci_modern_dev virtio_blk loop; do
	file=$(find /tmp/modloop -type f \( -name "$name.ko" -o -name "$name.ko.gz" \) | head -n 1)
	[ -n "$file" ] || continue
	case "$file" in
	*.gz) gzip -dc "$file" >"$out/modules/$name.ko" ;;
	*) cp "$file" "$out/modules/$name.ko" ;;
	esac
done
for need in crc32c_generic crc16 mbcache jbd2 ext4 virtio_blk loop; do
	[ -s "$out/modules/$need.ko" ] || {
		echo "modloop-virt lacks $need.ko" >&2
		exit 1
	}
done

# xattr-mixed source tree: regular files, a directory, a symlink and a
# world-writable xattr-linux directory for the Linux probe.
mkdir -p /src/xa-mixed/dir /src/xa-mixed/xattr-linux
cd /src/xa-mixed
: >plain
printf 'mixed\n' >mixed
printf 'external\n' >external
printf 'target\n' >symlink-target
ln -s mixed sym
chmod 0777 xattr-linux
find . -exec touch -h -t $STAMP {} +

# xattr-shared base: the Linux 6.12 guest sets the attributes.
mkdir -p /src/xa-shared/xattr-linux
cd /src/xa-shared
printf 'shared-a\n' >share-a
printf 'shared-b\n' >share-b
printf 'plain\n' >plain
chmod 0777 xattr-linux
find . -exec touch -h -t $STAMP {} +

# probe base: only a world-writable directory for abi-probe xattr.
mkdir -p /src/xa-probe/xattr-linux
cd /src/xa-probe
chmod 0777 xattr-linux
find . -exec touch -h -t $STAMP {} +

build() {
	name=$1 source=$2 uuid=$3 label=$4 seed=$5
	mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 4096 \
		-O "none,$FULL" -U "$uuid" -L "$label" -J size=4 \
		-E "lazy_itable_init=0,lazy_journal_init=0,hash_seed=$seed,root_owner=0:0" \
		-d "$source" "/tmp/$name.img" 16384
}
build xattr-mixed /src/xa-mixed 6f6f7367-6578-7434-0000-000000000011 xattr-mixed 6f6f7367-6578-7434-0000-0000000000b1
build shared-base /src/xa-shared 6f6f7367-6578-7434-0000-000000000012 xattr-shared 6f6f7367-6578-7434-0000-0000000000b2
build probe-base /src/xa-probe 6f6f7367-6578-7434-0000-000000000013 xattr-probe 6f6f7367-6578-7434-0000-0000000000b3

# Values for xattr-mixed. They are written to files so the binary and
# zero-filled values survive shell processing unchanged.
: >/tmp/xa-empty
printf '\000\001\002\177\200\376\377\020\040\060\100' >/tmp/xa-binary
printf 'L%.0s' $(seq 1 600) >/tmp/xa-large
printf 'E%.0s' $(seq 1 700) >/tmp/xa-external
# POSIX ACL xattr format (version 2) for mode 0644: user_obj rw-, group_obj
# r--, other r--. e2fsprogs stores it in the compact ext4 disk format.
printf '\002\000\000\000\001\000\006\000\377\377\377\377\004\000\004\000\377\377\377\377\040\000\004\000\377\377\377\377' >/tmp/xa-acl

img=/tmp/xattr-mixed.img
ea() {
	if ! debugfs -w -R "$1" "$img" >/tmp/ea.log 2>&1; then
		echo "debugfs failed: $1" >&2
		cat /tmp/ea.log >&2
		exit 1
	fi
	if grep -qiE 'error|invalid|could not|cannot|failed|not found' /tmp/ea.log; then
		echo "debugfs reported a problem: $1" >&2
		cat /tmp/ea.log >&2
		exit 1
	fi
}
# user.inline and user.empty go to the inode body; the rest overflow to one
# external block. gnu.unknown is index 10, known to e2fsprogs and unknown to
# the GoOS xattr table, so it exercises raw unknown-entry preservation.
ea "ea_set /mixed user.inline alpha"
ea "ea_set -f /tmp/xa-empty /mixed user.empty"
ea "ea_set -f /tmp/xa-binary /mixed user.binary"
ea "ea_set -f /tmp/xa-large /mixed user.large"
ea "ea_set /mixed trusted.trusted1 trusted-value"
ea "ea_set /mixed security.goostest security-value"
ea "ea_set /mixed system.goostest system-value"
ea "ea_set -f /tmp/xa-acl /mixed system.posix_acl_access"
ea "ea_set /mixed gnu.unknown unknown-valid"
ea "ea_set -f /tmp/xa-external /external user.external"
ea "ea_set /dir user.dir dir-value"
ea "ea_set /symlink-target user.target target-value"

cp /tmp/xattr-mixed.img "$out/xattr-mixed.img"
cp /tmp/shared-base.img "$out/shared-base.img"
cp /tmp/probe-base.img "$out/probe-base.img"
{
	printf 'e2fsprogs: '
	mke2fs -V 2>&1 | head -1
	printf 'features: %s\n' "$FULL"
	printf 'blocksize: 4096 inode_size: 256 inodes: 4096 blocks: 16384\n'
	printf 'xattr-mixed SHA256: %s\n' "$(sha256sum "$out/xattr-mixed.img" | cut -d' ' -f1)"
	printf 'shared-base SHA256: %s\n' "$(sha256sum "$out/shared-base.img" | cut -d' ' -f1)"
	printf 'probe-base SHA256: %s\n' "$(sha256sum "$out/probe-base.img" | cut -d' ' -f1)"
} >"$out/build-info.txt"
tar -C "$out" -cf - .
