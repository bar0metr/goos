#!/bin/sh
# Real Linux 6.12.115-0-virt handoff for M8c sparse_super2 images.
# usage: linux-sparse-super2-roundtrip.sh linux1|linux2 OUT d1.img d2.img
# d1 is sparse2-two-diff (CRC32C), d2 is sparse2-two-diff-gdt (GDT_CSUM):
# both have slots [1,10] with the terminal partial group 10 as backup.
# linux1 starts from fresh fixtures; linux2 verifies GoOS/linux1 files.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
mode=${1:?linux1 or linux2 required}
out=${2:?output directory required}
imgcsum=${3:?d1 (CRC32C) image required}
imggdt=${4:?d2 (GDT_CSUM) image required}
case "$mode" in linux1|linux2) ;; *) echo "linux-sparse-super2-roundtrip: unknown mode $mode" >&2; exit 2 ;; esac
cache=${SPARSE2_ASSET_CACHE:-${UNINIT_ASSET_CACHE:-${XATTR_ASSET_CACHE:-$repo/build/cache/xattr-linux}}}
QEMU=${QEMU:-qemu-system-x86_64}
QEMU_TIMEOUT=${QEMU_TIMEOUT:-300}
BUSYBOX=${BUSYBOX:-/Volumes/Data/linux_static/busybox}
KERNEL_SHA256=8ce908a8cb28d55adcacacf8a16609fa400e07a8826f0084ae5b13b8cb91b9ab
MODLOOP_SHA256=34e9118b3932de15962a35d3b9adc59982a577d74d25418575e1ec596f4ef969
BUSYBOX_SHA256=9209cc9efa5840f06e0e61f78c1ca4b9a374eb6508ac0bd831cf53181a86f2db
sha256() { shasum -a 256 "$1" | awk '{print $1}'; }
die() { echo "linux-sparse-super2-roundtrip: $*" >&2; exit 1; }
[ -r "$imgcsum" ] && [ -r "$imggdt" ] || die "input images not readable"
for tool in "$QEMU" cpio gzip perl shasum; do command -v "$tool" >/dev/null || die "$tool not found"; done
[ "$(sha256 "$cache/vmlinuz-virt")" = "$KERNEL_SHA256" ] || die "cached vmlinuz-virt hash mismatch"
[ "$(sha256 "$cache/modloop-virt")" = "$MODLOOP_SHA256" ] || die "cached modloop-virt hash mismatch"
[ "$(sha256 "$BUSYBOX")" = "$BUSYBOX_SHA256" ] || die "busybox hash mismatch"
for module in crc32c_generic crc16 mbcache jbd2 ext4 virtio_blk loop; do
	[ -s "$cache/modules/$module.ko" ] || die "missing $cache/modules/$module.ko"
done
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-linux-sparse2-roundtrip.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/initrd/bin" "$work/initrd/modules" "$work/initrd/dev" \
	"$work/initrd/proc" "$work/initrd/sys" "$work/initrd/mnt/d1" "$work/initrd/mnt/d2"
cp "$BUSYBOX" "$work/initrd/bin/busybox"
chmod 755 "$work/initrd/bin/busybox"
cp "$cache/modules"/*.ko "$work/initrd/modules/"
cat >"$work/initrd/init" <<INIT
#!/bin/busybox sh
bb=/bin/busybox
export PATH=/bin:/sbin
\$bb mount -t devtmpfs devtmpfs /dev
\$bb mount -t proc proc /proc
\$bb mount -t sysfs sysfs /sys
for m in crc32c_generic crc16 mbcache jbd2 virtio virtio_ring virtio_pci virtio_pci_legacy_dev virtio_pci_modern_dev virtio_blk ext4 loop; do
	[ -f /modules/\$m.ko ] && \$bb insmod /modules/\$m.ko 2>/dev/null
done
read -r kernel < /proc/sys/kernel/osrelease
echo "guest_kernel=\$kernel"
fail() { echo "LINUX_SPARSE2_ROUNDTRIP_FAILED: \$1"; \$bb poweroff -f; exit 1; }
i=0
while [ \$i -lt 200 ]; do
	[ -b /dev/vda ] && [ -b /dev/vdb ] && break
	\$bb sleep 0.1
	i=\$((i + 1))
done
[ -b /dev/vda ] || fail "no /dev/vda"
[ -b /dev/vdb ] || fail "no /dev/vdb"
\$bb mount -t ext4 -o rw /dev/vda /mnt/d1 || fail "mount d1"
\$bb mount -t ext4 -o rw /dev/vdb /mnt/d2 || fail "mount d2"
[ "\$(\$bb cat /mnt/d1/keep.txt)" = "control sentinel" ] || fail "d1 keep.txt"
[ "\$(\$bb cat /mnt/d1/dir/child.txt)" = "control child" ] || fail "d1 child"
[ "\$(\$bb cat /mnt/d2/keep.txt)" = "control sentinel" ] || fail "d2 keep.txt"
[ "\$(\$bb cat /mnt/d2/dir/child.txt)" = "control child" ] || fail "d2 child"
if [ "$mode" = linux2 ]; then
	[ "\$(\$bb cat /mnt/d1/linux1.txt)" = "created by linux1" ] || fail "d1 linux1.txt"
	[ "\$(\$bb cat /mnt/d1/goos1.txt)" = "created by goos1" ] || fail "d1 goos1.txt"
	[ "\$(\$bb cat /mnt/d1/goos-dir/child.txt)" = "goos1 child" ] || fail "d1 goos dir"
	[ "\$(\$bb cat /mnt/d2/linux1.txt)" = "created by linux1" ] || fail "d2 linux1.txt"
	[ "\$(\$bb cat /mnt/d2/goos1.txt)" = "created by goos1" ] || fail "d2 goos1.txt"
	[ "\$(\$bb cat /mnt/d2/goos-dir/child.txt)" = "goos1 child" ] || fail "d2 goos dir"
	[ "\$(\$bb cat /mnt/d1/linux-dir/child.txt)" = "linux child" ] || fail "d1 linux dir"
fi
printf 'created by linux1\n' >/mnt/d1/linux1.txt || fail "write linux1 d1"
printf 'created by linux1\n' >/mnt/d2/linux1.txt || fail "write linux1 d2"
if [ "$mode" = linux1 ]; then
	\$bb mkdir /mnt/d1/linux-dir || fail "mkdir d1 linux-dir"
	\$bb mkdir /mnt/d2/linux-dir || fail "mkdir d2 linux-dir"
	\$bb dd if=/dev/zero of=/mnt/d1/linux1-fill.bin bs=1048576 count=12 2>/dev/null || fail "write d1 linux1-fill"
	\$bb dd if=/dev/zero of=/mnt/d2/linux1-fill.bin bs=1048576 count=12 2>/dev/null || fail "write d2 linux1-fill"
fi
printf 'linux child\n' >/mnt/d1/linux-dir/child.txt || fail "write d1 linux child"
printf 'linux child\n' >/mnt/d2/linux-dir/child.txt || fail "write d2 linux child"
if [ "$mode" = linux2 ]; then
	printf 'created by linux2\n' >/mnt/d1/linux2.txt || fail "write linux2 d1"
	printf 'created by linux2\n' >/mnt/d2/linux2.txt || fail "write linux2 d2"
	\$bb dd if=/dev/zero of=/mnt/d1/linux2-fill.bin bs=1048576 count=8 2>/dev/null || fail "write d1 linux2-fill"
	\$bb dd if=/dev/zero of=/mnt/d2/linux2-fill.bin bs=1048576 count=8 2>/dev/null || fail "write d2 linux2-fill"
fi
\$bb sync
\$bb sleep 1
\$bb umount /mnt/d1 || fail "umount d1"
\$bb umount /mnt/d2 || fail "umount d2"
echo "LINUX_SPARSE2_ROUNDTRIP_OK"
\$bb poweroff -f
INIT
chmod 755 "$work/initrd/init"
(cd "$work/initrd" && find . | LC_ALL=C sort | cpio -o -H newc 2>/dev/null | gzip -9n) >"$work/initramfs.gz"
attempt=1
while :; do
	cp "$imgcsum" "$work/d1-drive.img"
	cp "$imggdt" "$work/d2-drive.img"
	rc=0
	perl -e 'alarm shift; exec @ARGV' "$QEMU_TIMEOUT" "$QEMU" \
		-machine q35 -accel tcg,thread=multi -cpu max -m 512 -smp 2 \
		-kernel "$cache/vmlinuz-virt" -initrd "$work/initramfs.gz" \
		-append "console=ttyS0 panic=-1 no_timer_check" \
		-display none -serial stdio -monitor none -no-reboot \
		-drive "file=$work/d1-drive.img,if=virtio,format=raw,cache=none" \
		-drive "file=$work/d2-drive.img,if=virtio,format=raw,cache=none" \
		>"$work/linux.raw.log" 2>&1 || rc=$?
	tr -d '\r' <"$work/linux.raw.log" >"$work/linux.log"
	grep -q '^LINUX_SPARSE2_ROUNDTRIP_OK$' "$work/linux.log" && break
	if [ "$attempt" -lt 3 ] && grep -q 'Kernel panic' "$work/linux.log"; then
		echo "Linux sparse2 roundtrip panicked at boot, retrying ($attempt/3)" >&2
		attempt=$((attempt + 1))
		continue
	fi
	cat "$work/linux.log" >&2
	die "Linux 6.12 sparse2 roundtrip guest did not finish (qemu rc=$rc)"
done
if grep -q 'LINUX_SPARSE2_ROUNDTRIP_FAILED' "$work/linux.log"; then
	cat "$work/linux.log" >&2
	die "Linux sparse2 roundtrip guest reported a failure"
fi
grep -q '^guest_kernel=6\.12\.115-0-virt$' "$work/linux.log" || die "guest kernel is not 6.12.115-0-virt"
mkdir -p "$out"
cp "$work/d1-drive.img" "$out/d1.img"
cp "$work/d2-drive.img" "$out/d2.img"
cp "$work/linux.log" "$out/linux.log"
printf 'd1.img sha256: %s\nd2.img sha256: %s\n' "$(sha256 "$out/d1.img")" "$(sha256 "$out/d2.img")" >"$out/images.sha256"
echo "Linux 6.12 sparse2 roundtrip $mode: LINUX_SPARSE2_ROUNDTRIP_OK (kernel 6.12.115-0-virt)"
