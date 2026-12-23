#!/bin/sh
# Runs inside the pinned Alpine container; extracts the kernel modules the
# Linux 6.12 xattr guest needs from modloop-virt and emits them as a tar.
set -eu
for try in 1 2 3; do
	apk add -q squashfs-tools >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || {
		echo "apk add squashfs-tools failed 3 times:" >&2
		cat /tmp/apk.log >&2
		exit 1
	}
	sleep 5
done
unsquashfs -d /tmp/modloop /w/modloop-virt >/tmp/unsquash.log 2>&1 || {
	echo "unsquashfs of modloop-virt failed:" >&2
	cat /tmp/unsquash.log >&2
	exit 1
}
out=/out
mkdir -p "$out/modules"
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
tar -C "$out" -cf - .
