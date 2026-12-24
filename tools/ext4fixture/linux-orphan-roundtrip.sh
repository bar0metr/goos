#!/bin/sh
# Real Linux 6.12.115-0-virt handoff for orphan_file. Boots the pinned Linux
# kernel on two GoOS-clean orphan_file images, reads GoOS-created files,
# creates/renames/removes files and holds an open-unlinked file while sync
# commits its orphan_file state, closes it, then unmounts cleanly. No GoOS
# code runs in this guest. usage: linux-orphan-roundtrip.sh ORPHAN.img SMALL.img OUT
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
orphan=${1:?orphan.img required}
small=${2:?small.img required}
out=${3:?output directory required}
cache=${ORPHAN_ASSET_CACHE:-${XATTR_ASSET_CACHE:-$repo/build/cache/xattr-linux}}
QEMU=${QEMU:-qemu-system-x86_64}
QEMU_TIMEOUT=${QEMU_TIMEOUT:-300}
BUSYBOX=${BUSYBOX:-/Volumes/Data/linux_static/busybox}
KERNEL_SHA256=8ce908a8cb28d55adcacacf8a16609fa400e07a8826f0084ae5b13b8cb91b9ab
MODLOOP_SHA256=34e9118b3932de15962a35d3b9adc59982a577d74d25418575e1ec596f4ef969
BUSYBOX_SHA256=9209cc9efa5840f06e0e61f78c1ca4b9a374eb6508ac0bd831cf53181a86f2db
die() {
	echo "linux-orphan-roundtrip: $*" >&2
	exit 1
}
sha256() { shasum -a 256 "$1" | awk '{print $1}'; }
[ -r "$orphan" ] && [ -r "$small" ] || die "input images not readable"
for tool in "$QEMU" cpio gzip perl shasum; do
	command -v "$tool" >/dev/null || die "$tool not found"
done
[ "$(sha256 "$cache/vmlinuz-virt")" = "$KERNEL_SHA256" ] || die "cached vmlinuz-virt hash mismatch"
[ "$(sha256 "$BUSYBOX")" = "$BUSYBOX_SHA256" ] || die "busybox hash mismatch"
for module in crc32c_generic crc16 mbcache jbd2 ext4 virtio_blk loop; do
	[ -s "$cache/modules/$module.ko" ] ||
		die "missing $cache/modules/$module.ko (run make-orphan-fixtures.sh or make-xattr-fixtures.sh first)"
done
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-linux-orphan-roundtrip.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/initrd/bin" "$work/initrd/modules" "$work/initrd/dev" \
	"$work/initrd/proc" "$work/initrd/sys" "$work/initrd/mnt/orphan" "$work/initrd/mnt/small"
cp "$BUSYBOX" "$work/initrd/bin/busybox"
chmod 755 "$work/initrd/bin/busybox"
cp "$cache/modules"/*.ko "$work/initrd/modules/"
cat >"$work/initrd/init" <<'INIT'
#!/bin/busybox sh
bb=/bin/busybox
export PATH=/bin:/sbin
$bb mount -t devtmpfs devtmpfs /dev
$bb mount -t proc proc /proc
$bb mount -t sysfs sysfs /sys
for m in crc32c_generic crc16 mbcache jbd2 virtio virtio_ring virtio_pci virtio_pci_legacy_dev virtio_pci_modern_dev virtio_blk ext4 loop; do
	[ -f /modules/$m.ko ] && $bb insmod /modules/$m.ko 2>/dev/null
done
read -r kernel < /proc/sys/kernel/osrelease
echo "guest_kernel=$kernel"
fail() {
	echo "LINUX_ORPHAN_ROUNDTRIP_FAILED: $1"
	$bb poweroff -f
	exit 1
}
i=0
while [ $i -lt 200 ]; do
	[ -b /dev/vda ] && [ -b /dev/vdb ] && break
	$bb sleep 0.1
	i=$((i + 1))
done
[ -b /dev/vda ] || fail "no /dev/vda"
[ -b /dev/vdb ] || fail "no /dev/vdb"
$bb mount -t ext4 -o rw /dev/vda /mnt/orphan || fail "mount orphan"
$bb mount -t ext4 -o rw /dev/vdb /mnt/small || fail "mount small"
[ "$($bb cat /mnt/orphan/keep.txt)" = "linked sentinel" ] || fail "GoOS keep.txt not visible"
[ "$($bb cat /mnt/orphan/moved.txt)" = "kept-by-goos" ] || fail "GoOS moved.txt not visible"
[ "$($bb cat /mnt/orphan/linux-clean.txt)" = "clean from linux" ] || fail "orphan linux-clean.txt changed"
[ -d /mnt/orphan/dir2 ] || fail "GoOS dir2 is not a directory"
if [ -f /mnt/orphan/abi-a ] || [ -f /mnt/orphan/abi-b ] || [ -f /mnt/orphan/abi-c ]; then
	fail "GoOS abi-probe files survived"
fi
[ "$($bb cat /mnt/small/small.txt)" = "small-payload" ] || fail "GoOS small.txt not visible"
[ "$($bb cat /mnt/small/keep.txt)" = "linked sentinel" ] || fail "small keep.txt not visible"
# GoOS -> Linux changes: create, replace, rename and an open-unlinked file.
printf 'created by linux\n' >/mnt/orphan/linux-added.txt || fail "create linux-added.txt"
printf 'linux replaced clean file\n' >/mnt/orphan/linux-clean.txt || fail "replace linux-clean.txt"
printf 'linux moved\n' >/mnt/orphan/linux-move-src.txt || fail "create linux move source"
$bb mv /mnt/orphan/linux-move-src.txt /mnt/orphan/linux-moved.txt || fail "rename linux file"
printf 'small from linux\n' >/mnt/small/linux-small.txt || fail "create linux-small.txt"
# Hold an unlinked inode open across a sync, then close it and sync the
# orphan removal so the handoff is clean and completely checkpointed.
exec 3>/mnt/orphan/linux-live.txt || fail "open linux-live.txt"
printf 'linux live payload\n' >&3 || fail "write linux-live.txt"
$bb rm /mnt/orphan/linux-live.txt || fail "unlink linux-live.txt"
$bb sync
$bb sleep 1
exec 3>&-
$bb sync
[ "$($bb cat /mnt/orphan/linux-added.txt)" = "created by linux" ] || fail "readback linux-added.txt"
[ "$($bb cat /mnt/orphan/linux-moved.txt)" = "linux moved" ] || fail "readback linux-moved.txt"
if [ -e /mnt/orphan/linux-live.txt ]; then fail "linux-live.txt survives"; fi
$bb umount /mnt/orphan || fail "umount orphan"
$bb umount /mnt/small || fail "umount small"
echo "LINUX_ORPHAN_ROUNDTRIP_OK"
$bb poweroff -f
INIT
chmod 755 "$work/initrd/init"
(cd "$work/initrd" && find . | LC_ALL=C sort | cpio -o -H newc 2>/dev/null | gzip -9n) >"$work/initramfs.gz"
attempt=1
while :; do
	cp "$orphan" "$work/orphan-drive.img"
	cp "$small" "$work/small-drive.img"
	rc=0
	perl -e 'alarm shift; exec @ARGV' "$QEMU_TIMEOUT" "$QEMU" \
		-machine q35 -accel tcg,thread=multi -cpu max -m 512 -smp 2 \
		-kernel "$cache/vmlinuz-virt" -initrd "$work/initramfs.gz" \
		-append "console=ttyS0 panic=-1 no_timer_check" \
		-display none -serial stdio -monitor none -no-reboot \
		-drive "file=$work/orphan-drive.img,if=virtio,format=raw,cache=none" \
		-drive "file=$work/small-drive.img,if=virtio,format=raw,cache=none" \
		>"$work/linux.raw.log" 2>&1 || rc=$?
	tr -d '\r' <"$work/linux.raw.log" >"$work/linux.log"
	grep -q '^LINUX_ORPHAN_ROUNDTRIP_OK$' "$work/linux.log" && break
	if [ "$attempt" -lt 3 ] && grep -q 'Kernel panic' "$work/linux.log"; then
		echo "Linux orphan roundtrip guest panicked at boot, retrying ($attempt/3)" >&2
		attempt=$((attempt + 1))
		continue
	fi
	cat "$work/linux.log" >&2
	die "Linux 6.12 orphan roundtrip guest did not finish (qemu rc=$rc)"
done
if grep -q 'LINUX_ORPHAN_ROUNDTRIP_FAILED' "$work/linux.log"; then
	cat "$work/linux.log" >&2
	die "Linux orphan roundtrip guest reported a failure"
fi
grep -q '^guest_kernel=6\.12\.115-0-virt$' "$work/linux.log" || die "guest kernel is not 6.12.115-0-virt"
mkdir -p "$out"
cp "$work/orphan-drive.img" "$out/orphan.img"
cp "$work/small-drive.img" "$out/small.img"
cp "$work/linux.log" "$out/linux.log"
printf 'orphan.img sha256: %s\nsmall.img sha256: %s\n' "$(sha256 "$out/orphan.img")" "$(sha256 "$out/small.img")" >"$out/images.sha256"
echo "Linux 6.12 orphan roundtrip guest: LINUX_ORPHAN_ROUNDTRIP_OK (kernel 6.12.115-0-virt)"
