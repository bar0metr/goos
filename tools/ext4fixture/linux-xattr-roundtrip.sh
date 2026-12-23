#!/bin/sh
# X08 real-Linux half of the xattr round trip. Boots the pinned Linux
# 6.12.115-0-virt QEMU guest on two ext4 images produced by GoOS, lets the
# Linux kernel independently read and then modify their user.* attributes
# with BusyBox getfattr/setfattr, and writes the cleanly unmounted images to
# OUT. No GoOS code runs in this guest.
#
# usage: tools/ext4fixture/linux-xattr-roundtrip.sh MIXED.img SHARED.img OUT
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
mixed=${1:?mixed.img required}
shared=${2:?shared.img required}
out=${3:?output directory required}
cache=${XATTR_ASSET_CACHE:-$repo/build/cache/xattr-linux}
QEMU=${QEMU:-qemu-system-x86_64}
QEMU_TIMEOUT=${QEMU_TIMEOUT:-300}
BUSYBOX=${BUSYBOX:-/Volumes/Data/linux_static/busybox}
KERNEL_SHA256=8ce908a8cb28d55adcacacf8a16609fa400e07a8826f0084ae5b13b8cb91b9ab
MODLOOP_SHA256=34e9118b3932de15962a35d3b9adc59982a577d74d25418575e1ec596f4ef969
BUSYBOX_SHA256=9209cc9efa5840f06e0e61f78c1ca4b9a374eb6508ac0bd831cf53181a86f2db
die() {
	echo "linux-xattr-roundtrip: $*" >&2
	exit 1
}
sha256() { shasum -a 256 "$1" | awk '{print $1}'; }
[ -r "$mixed" ] && [ -r "$shared" ] || die "input images not readable"
for tool in "$QEMU" cpio gzip perl shasum; do
	command -v "$tool" >/dev/null || die "$tool not found"
done
[ "$(sha256 "$cache/vmlinuz-virt")" = "$KERNEL_SHA256" ] || die "cached vmlinuz-virt hash mismatch"
[ "$(sha256 "$BUSYBOX")" = "$BUSYBOX_SHA256" ] || die "busybox hash mismatch"
for module in crc32c_generic crc16 mbcache jbd2 ext4 virtio_blk loop; do
	[ -s "$cache/modules/$module.ko" ] ||
		die "missing $cache/modules/$module.ko (run make-xattr-fixtures.sh or PROBE_ONLY once)"
done
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-linux-xattr-roundtrip.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/initrd/bin" "$work/initrd/modules" "$work/initrd/dev" \
	"$work/initrd/proc" "$work/initrd/sys" "$work/initrd/tmp" "$work/initrd/mnt/mixed" "$work/initrd/mnt/shared"
cp "$BUSYBOX" "$work/initrd/bin/busybox"
chmod 755 "$work/initrd/bin/busybox"
cp "$cache/modules"/*.ko "$work/initrd/modules/"
perl -e 'print "S" x 700, "\n"' >"$work/initrd/shared-value"
cat >"$work/initrd/init" <<'INIT'
#!/bin/busybox sh
bb=/bin/busybox
export PATH=/bin:/sbin
$bb mount -t devtmpfs devtmpfs /dev
$bb mount -t proc proc /proc
$bb mount -t sysfs sysfs /sys
$bb mkdir -p /tmp
for m in crc32c_generic crc16 mbcache jbd2 virtio virtio_ring virtio_pci virtio_pci_legacy_dev virtio_pci_modern_dev virtio_blk ext4 loop; do
	[ -f /modules/$m.ko ] && $bb insmod /modules/$m.ko 2>/dev/null
done
read -r kernel < /proc/sys/kernel/osrelease
echo "guest_kernel=$kernel"
fail() {
	echo "LINUX_ROUNDTRIP_FAILED: $1"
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
$bb mkdir -p /mnt/mixed /mnt/shared
$bb mount -t ext4 -o rw /dev/vda /mnt/mixed || fail "mount mixed"
$bb mount -t ext4 -o rw /dev/vdb /mnt/shared || fail "mount shared"
# Independent Linux observations of what GoOS wrote.
$bb getfattr -n user.created /mnt/mixed/mixed >/tmp/g || fail "linux read user.created"
$bb grep -q 'user.created="replaced"' /tmp/g || fail "user.created value"
echo "linux_observed user.created=replaced"
$bb getfattr -n user.inline /mnt/mixed/mixed >/tmp/g || fail "linux read user.inline"
$bb grep -q 'user.inline="alpha"' /tmp/g || fail "user.inline value"
echo "linux_observed user.inline=alpha"
$bb getfattr -n trusted.added /mnt/mixed/mixed >/tmp/g || fail "linux read trusted.added"
$bb grep -q 'trusted.added="trustedv"' /tmp/g || fail "trusted.added value"
echo "linux_observed trusted.added=trustedv"
$bb getfattr -n user.hex /mnt/mixed/mixed >/tmp/g || fail "linux read GoOS-created user.hex"
echo "linux_observed user.hex=present"
if $bb getfattr -n user.empty /mnt/mixed/mixed >/tmp/g 2>/dev/null; then fail "user.empty should be absent after GoOS removal"; fi
echo "linux_observed user.empty=absent"
$bb getfattr -d /mnt/shared/share-a >/tmp/g 2>/dev/null || fail "list shared-a"
if $bb grep -q 'user\.' /tmp/g; then fail "shared-a should have no attributes after GoOS release"; fi
echo "linux_observed shared-a=no-user-attrs"
# Linux modifies the GoOS-created state.
$bb setfattr -n user.linux -v linux-created /mnt/mixed/mixed || fail "set user.linux"
$bb setfattr -n user.created -v linux-replaced /mnt/mixed/mixed || fail "replace user.created"
$bb setfattr -x user.hex /mnt/mixed/mixed || fail "remove user.hex"
$bb getfattr -n user.linux /mnt/mixed/mixed >/tmp/g || fail "readback user.linux"
$bb grep -q 'user.linux="linux-created"' /tmp/g || fail "readback user.linux value"
if $bb getfattr -n user.hex /mnt/mixed/mixed >/tmp/g 2>/dev/null; then fail "user.hex still present after Linux removal"; fi
echo "linux_changed user.linux=linux-created user.created=linux-replaced user.hex=removed"
# Linux creates identical user.* attributes on both share files (its kernel
# forms the shared attribute block again).
read -r shared_value < /shared-value
$bb setfattr -n user.shared -v "$shared_value" /mnt/shared/share-a || fail "set shared-a user.shared"
$bb setfattr -n user.shared -v "$shared_value" /mnt/shared/share-b || fail "set shared-b user.shared"
$bb setfattr -n user.shared2 -v shared-two /mnt/shared/share-a || fail "set shared-a user.shared2"
$bb setfattr -n user.shared2 -v shared-two /mnt/shared/share-b || fail "set shared-b user.shared2"
for path in /mnt/shared/share-a /mnt/shared/share-b; do
	$bb getfattr -n user.shared2 "$path" >/tmp/g || fail "readback $path user.shared2"
	$bb grep -q 'user.shared2="shared-two"' /tmp/g || fail "readback $path user.shared2 value"
done
echo "linux_created user.shared/user.shared2 on share-a and share-b"
$bb sync
$bb umount /mnt/mixed || fail "umount mixed"
$bb umount /mnt/shared || fail "umount shared"
echo "LINUX_ROUNDTRIP_OK"
$bb poweroff -f
INIT
chmod 755 "$work/initrd/init"
(cd "$work/initrd" && find . | LC_ALL=C sort | cpio -o -H newc 2>/dev/null | gzip -9n) >"$work/initramfs.gz"
cp "$mixed" "$work/mixed-drive.img"
cp "$shared" "$work/shared-drive.img"
attempt=1
while :; do
	cp "$mixed" "$work/mixed-drive.img"
	cp "$shared" "$work/shared-drive.img"
	rc=0
	perl -e 'alarm shift; exec @ARGV' "$QEMU_TIMEOUT" "$QEMU" \
		-machine q35 -accel tcg,thread=multi -cpu max -m 512 -smp 2 \
		-kernel "$cache/vmlinuz-virt" -initrd "$work/initramfs.gz" \
		-append "console=ttyS0 panic=-1 no_timer_check" \
		-display none -serial stdio -monitor none -no-reboot \
		-drive "file=$work/mixed-drive.img,if=virtio,format=raw,cache=none" \
		-drive "file=$work/shared-drive.img,if=virtio,format=raw,cache=none" \
		>"$work/linux.raw.log" 2>&1 || rc=$?
	tr -d '\r' <"$work/linux.raw.log" >"$work/linux.log"
	grep -q '^LINUX_ROUNDTRIP_OK$' "$work/linux.log" && break
	if [ "$attempt" -lt 3 ] && grep -q 'Kernel panic' "$work/linux.log"; then
		echo "Linux roundtrip guest panicked at boot, retrying ($attempt/3)" >&2
		attempt=$((attempt + 1))
		continue
	fi
	cat "$work/linux.log" >&2
	die "Linux 6.12 roundtrip guest did not finish (qemu rc=$rc)"
done
if grep -q 'LINUX_ROUNDTRIP_FAILED' "$work/linux.log"; then
	cat "$work/linux.log" >&2
	die "Linux roundtrip guest reported a failure"
fi
grep -q '^guest_kernel=6\.12\.115-0-virt$' "$work/linux.log" || die "guest kernel is not 6.12.115-0-virt"
mkdir -p "$out"
cp "$work/mixed-drive.img" "$out/mixed.img"
cp "$work/shared-drive.img" "$out/shared.img"
cp "$work/linux.log" "$out/linux.log"
printf 'mixed.img  %s\nshared.img %s\n' "$(sha256 "$out/mixed.img")" "$(sha256 "$out/shared.img")" >"$out/images.sha256"
echo "Linux 6.12 roundtrip guest: LINUX_ROUNDTRIP_OK (kernel 6.12.115-0-virt)"
echo "  mixed.img  $(sha256 "$out/mixed.img")"
echo "  shared.img $(sha256 "$out/shared.img")"
