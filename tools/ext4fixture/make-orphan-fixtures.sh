#!/bin/sh
# Regenerates the pinned orphan_file fixtures in userspace/ext4/testdata:
#
#   orphan-clean    clean Linux 6.12 handoff, orphan_file enabled and empty.
#   orphan-dirty    Linux 6.12 guest left an open-unlinked file in orphan_file,
#                   sync'd, and was cut with poweroff -f before close/unmount.
#   orphan-classic same open-unlinked crash using the classic s_last_orphan
#                   chain, on a profile without orphan_file.
#   orphan-small    clean orphan_file of exactly one block (1022 slots), for
#                   exhaustion/fallback tests.
#
# The e2fsprogs stage uses pinned Alpine e2fsprogs 1.47.2. The guest stage
# uses the pinned Alpine 3.22.8 Linux 6.12.115-0-virt kernel, modloop and
# BusyBox from tools/ext4fixture/make-xattr-fixtures.sh. No other build
# inputs, and no distribution mke2fs defaults, can reach a fixture.
#
# Usage: tools/ext4fixture/make-orphan-fixtures.sh [dest]
# Environment: QEMU, BUSYBOX, XATTR_ASSET_CACHE/ORPHAN_ASSET_CACHE,
# DOCKER_FLAGS, QEMU_TIMEOUT. Needs Docker (Colima), qemu-system-x86_64,
# cpio, gzip, perl, shasum and tar. Writes only orphan-* files and refreshes
# SHA256SUMS from all committed *.img.gz files.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
dest=${1:-$repo/userspace/ext4/testdata}
ALPINE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
ASSET_BASE=https://dl-cdn.alpinelinux.org/alpine/v3.22/releases/x86_64/netboot-3.22.8
KERNEL_SHA256=8ce908a8cb28d55adcacacf8a16609fa400e07a8826f0084ae5b13b8cb91b9ab
KERNEL_SIZE=11838464
MODLOOP_SHA256=34e9118b3932de15962a35d3b9adc59982a577d74d25418575e1ec596f4ef969
MODLOOP_SIZE=21164032
BUSYBOX_SHA256=9209cc9efa5840f06e0e61f78c1ca4b9a374eb6508ac0bd831cf53181a86f2db
BUSYBOX=${BUSYBOX:-/Volumes/Data/linux_static/busybox}
QEMU=${QEMU:-qemu-system-x86_64}
QEMU_TIMEOUT=${QEMU_TIMEOUT:-300}
cache=${ORPHAN_ASSET_CACHE:-${XATTR_ASSET_CACHE:-$repo/build/cache/xattr-linux}}
mkdir -p "$cache"
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-orphan-fixtures.XXXXXX")
trap 'rm -rf "$work"' EXIT
die() {
	echo "make-orphan-fixtures: $*" >&2
	exit 1
}
for tool in docker shasum cpio gzip perl tar; do
	command -v "$tool" >/dev/null || die "$tool not found"
done
command -v "$QEMU" >/dev/null || die "$QEMU not found"

sha256() { shasum -a 256 "$1" | awk '{print $1}'; }
size() { wc -c <"$1" | tr -d ' '; }
check_file() { # path expected-sha256 expected-size
	[ -s "$1" ] || die "$1 missing or empty"
	[ "$(size "$1")" = "$3" ] || die "$1 has size $(size "$1"), want $3"
	[ "$(sha256 "$1")" = "$2" ] || die "$1 sha256 $(sha256 "$1"), want $2"
}
asset() { # name sha256 size
	path=$cache/$1
	if [ ! -s "$path" ]; then
		command -v curl >/dev/null || die "curl not found and $path missing"
		curl -fsSL --retry 3 -o "$path.tmp" "$ASSET_BASE/$1" ||
			die "download $ASSET_BASE/$1 failed"
		mv "$path.tmp" "$path"
	fi
	check_file "$path" "$2" "$3"
}
asset vmlinuz-virt "$KERNEL_SHA256" "$KERNEL_SIZE"
asset modloop-virt "$MODLOOP_SHA256" "$MODLOOP_SIZE"
check_file "$BUSYBOX" "$BUSYBOX_SHA256" "$(size "$BUSYBOX")"

ensure_modules() {
	if [ -s "$cache/modules/ext4.ko" ]; then
		return
	fi
	echo "extracting kernel modules from cached modloop-virt" >&2
	mkdir -p "$work/modin" "$work/modout"
	cp "$cache/modloop-virt" "$work/modin/modloop-virt"
	cp "$here/xattr-modules.sh" "$work/modin/extract.sh"
	tar -C "$work/modin" -cf "$work/modin.tar" .
	# shellcheck disable=SC2086
	docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$ALPINE" \
		sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/extract.sh' \
		<"$work/modin.tar" >"$work/mods.tar" 2>"$work/mods.stderr" ||
		{ cat "$work/mods.stderr" >&2; die "module extraction failed"; }
	tar -xf "$work/mods.tar" -C "$work/modout"
	mkdir -p "$cache/modules"
	cp "$work/modout/modules"/*.ko "$cache/modules/"
}

echo "stage 1/3: pinned e2fsprogs builds the raw orphan fixture bases" >&2
mkdir -p "$work/buildin" "$work/build"
cp "$here/orphan-fixtures-build.sh" "$work/buildin/build.sh"
tar -C "$work/buildin" -cf "$work/buildin.tar" .
# shellcheck disable=SC2086
docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$ALPINE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/build.sh' \
	<"$work/buildin.tar" >"$work/build.tar" 2>"$work/build.stderr" ||
	{ cat "$work/build.stderr" >&2; die "e2fsprogs build stage failed"; }
tar -xf "$work/build.tar" -C "$work/build"
for f in orphan-clean-base.img orphan-dirty-base.img orphan-classic-base.img orphan-small-base.img build-info.txt; do
	[ -s "$work/build/$f" ] || die "build stage produced no $f"
done
ensure_modules
for module in ext4 jbd2 mbcache crc32c_generic crc16 virtio_blk; do
	[ -s "$cache/modules/$module.ko" ] || die "missing module $module.ko"
done

echo "stage 2/3: Linux 6.12.115-0-virt creates clean and recovery-required states" >&2
root=$work/initrd
mkdir -p "$root/bin" "$root/modules" "$root/dev" "$root/proc" "$root/sys" \
	"$root/mnt/clean" "$root/mnt/dirty" "$root/mnt/classic" "$root/mnt/small"
cp "$BUSYBOX" "$root/bin/busybox"
chmod 755 "$root/bin/busybox"
cp "$cache/modules"/*.ko "$root/modules/"
cat >"$root/init" <<'INIT'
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
read -r version < /proc/version
echo "guest_version=$version"
i=0
while [ $i -lt 200 ]; do
	[ -b /dev/vda ] && [ -b /dev/vdb ] && [ -b /dev/vdc ] && [ -b /dev/vdd ] && break
	$bb sleep 0.1
	i=$((i + 1))
done
fail() {
	echo "ORPHAN_LINUX_FAILED: $1"
	$bb poweroff -f
	exit 1
}
for dev in vda vdb vdc vdd; do
	[ -b /dev/$dev ] || fail "no /dev/$dev"
done
$bb mount -t ext4 -o rw /dev/vda /mnt/clean || fail "mount clean"
$bb mount -t ext4 -o rw /dev/vdb /mnt/dirty || fail "mount dirty"
$bb mount -t ext4 -o rw /dev/vdc /mnt/classic || fail "mount classic"
$bb mount -t ext4 -o rw /dev/vdd /mnt/small || fail "mount small"
for pair in "clean:/mnt/clean" "dirty:/mnt/dirty" "classic:/mnt/classic" "small:/mnt/small"; do
	name=${pair%%:*}
	dir=${pair#*:}
	[ -f "$dir/keep.txt" ] || fail "$name lacks keep.txt"
	[ "$($bb cat "$dir/keep.txt")" = "linked sentinel" ] || fail "$name keep.txt content"
	[ -f "$dir/dir/child.txt" ] || fail "$name lacks dir/child.txt"
	[ -f "$dir/sibling.txt" ] || fail "$name lacks sibling.txt"
done
printf 'clean from linux\n' >/mnt/clean/linux-clean.txt || fail "write clean file"
printf 'clean from linux\n' >/mnt/small/linux-clean.txt || fail "write small file"
$bb sync
$bb umount /mnt/clean || fail "umount clean"
$bb umount /mnt/small || fail "umount small"
# Keep these descriptors open in this shell; it does not exit, and the
# reboot syscall neither unmounts nor runs ->release() for the unlinked
# inodes. sync commits data, orphan entries/chain and orphan_present.
exec 3>/mnt/dirty/live || fail "open dirty live"
printf 'pinned orphan payload\n' >&3 || fail "write dirty live"
$bb rm /mnt/dirty/live || fail "unlink dirty live"
exec 4>/mnt/classic/live || fail "open classic live"
printf 'pinned orphan payload\n' >&4 || fail "write classic live"
$bb rm /mnt/classic/live || fail "unlink classic live"
$bb sync
$bb sleep 8
$bb sync
$bb sleep 2
$bb sync
echo "orphan_dirty_expected=unlinked,inode-held-open,orphan_file"
echo "orphan_classic_expected=unlinked,inode-held-open,classic-chain"
echo "ORPHAN_LINUX_OK"
$bb poweroff -f
INIT
chmod 755 "$root/init"
(cd "$root" && find . | LC_ALL=C sort | cpio -o -H newc 2>/dev/null | gzip -9n) >"$work/initramfs.gz"
cp "$work/build/orphan-clean-base.img" "$work/clean-drive.img"
cp "$work/build/orphan-dirty-base.img" "$work/dirty-drive.img"
cp "$work/build/orphan-classic-base.img" "$work/classic-drive.img"
cp "$work/build/orphan-small-base.img" "$work/small-drive.img"
attempt=1
while :; do
	cp "$work/build/orphan-clean-base.img" "$work/clean-drive.img"
	cp "$work/build/orphan-dirty-base.img" "$work/dirty-drive.img"
	cp "$work/build/orphan-classic-base.img" "$work/classic-drive.img"
	cp "$work/build/orphan-small-base.img" "$work/small-drive.img"
	rc=0
	perl -e 'alarm shift; exec @ARGV' "$QEMU_TIMEOUT" "$QEMU" \
		-machine q35 -accel tcg,thread=multi -cpu max -m 512 -smp 2 \
		-kernel "$cache/vmlinuz-virt" -initrd "$work/initramfs.gz" \
		-append "console=ttyS0 panic=-1 no_timer_check" \
		-display none -serial stdio -monitor none -no-reboot \
		-drive "file=$work/clean-drive.img,if=virtio,format=raw,cache=none" \
		-drive "file=$work/dirty-drive.img,if=virtio,format=raw,cache=none" \
		-drive "file=$work/classic-drive.img,if=virtio,format=raw,cache=none" \
		-drive "file=$work/small-drive.img,if=virtio,format=raw,cache=none" \
		>"$work/linux.raw.log" 2>&1 || rc=$?
	tr -d '\r' <"$work/linux.raw.log" >"$work/linux.log"
	grep -q '^ORPHAN_LINUX_OK$' "$work/linux.log" && break
	if [ "$attempt" -lt 3 ] && grep -q 'Kernel panic' "$work/linux.log"; then
		echo "Linux orphan guest panicked at boot, retrying ($attempt/3)" >&2
		attempt=$((attempt + 1))
		continue
	fi
	cat "$work/linux.log" >&2
	die "Linux orphan guest did not finish (qemu rc=$rc)"
done
if grep -q 'ORPHAN_LINUX_FAILED' "$work/linux.log"; then
	cat "$work/linux.log" >&2
	die "Linux orphan guest reported a failure"
fi
grep -q '^guest_kernel=6\.12\.115-0-virt$' "$work/linux.log" ||
	{ grep '^guest_' "$work/linux.log" >&2; die "guest kernel is not 6.12.115-0-virt"; }

echo "stage 3/3: pinned e2fsprogs verifies raw orphan state and recovery" >&2
mkdir -p "$work/finalin" "$work/final"
cp "$here/orphan-fixtures-verify.sh" "$work/finalin/verify.sh"
cp "$work/clean-drive.img" "$work/finalin/orphan-clean.img"
cp "$work/dirty-drive.img" "$work/finalin/orphan-dirty.img"
cp "$work/classic-drive.img" "$work/finalin/orphan-classic.img"
cp "$work/small-drive.img" "$work/finalin/orphan-small.img"
cp "$work/linux.log" "$work/finalin/linux.log"
tar -C "$work/finalin" -cf "$work/finalin.tar" .
# shellcheck disable=SC2086
docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$ALPINE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/verify.sh' \
	<"$work/finalin.tar" >"$work/final.tar" 2>"$work/final.stderr" ||
	{ cat "$work/final.stderr" >&2; die "verify container stage failed"; }
tar -xf "$work/final.tar" -C "$work/final"
for name in orphan-clean orphan-dirty orphan-classic orphan-small; do
	for ext in img.gz dumpe2fs fsck; do
		[ -s "$work/final/$name.$ext" ] || die "verify stage produced no $name.$ext"
	done
done
for extra in orphan-dirty.recovery orphan-dirty.recovered.fsck \
	orphan-classic.recovery orphan-classic.recovered.fsck orphan-fixtures.tsv linux-orphan.log; do
	[ -s "$work/final/$extra" ] || die "verify stage produced no $extra"
done

mkdir -p "$dest"
for name in orphan-clean orphan-dirty orphan-classic orphan-small; do
	for ext in img.gz dumpe2fs fsck; do
		cp "$work/final/$name.$ext" "$dest/$name.$ext"
	done
done
for extra in orphan-dirty.recovery orphan-dirty.recovered.fsck \
	orphan-classic.recovery orphan-classic.recovered.fsck orphan-fixtures.tsv; do
	cp "$work/final/$extra" "$dest/$extra"
done
cp "$work/build/build-info.txt" "$dest/orphan-build-info.txt"
cp "$work/linux.log" "$dest/linux-orphan.log"
(cd "$dest" && shasum -a 256 *.img.gz >SHA256SUMS)

guest_kernel=$(sed -n 's/^guest_kernel=//p' "$work/linux.log" | head -n 1)
{
	printf 'orphan fixtures provenance\n'
	printf 'generated: %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	printf 'host: %s\n' "$(uname -srm)"
	printf 'alpine image: %s (e2fsprogs 1.47.2, mke2fs -V checked in every stage)\n' "$ALPINE"
	printf 'linux kernel: %s, size %s, sha256 %s\n' "$(basename "$ASSET_BASE")/vmlinuz-virt" "$KERNEL_SIZE" "$KERNEL_SHA256"
	printf 'modloop-virt: size %s, sha256 %s\n' "$MODLOOP_SIZE" "$MODLOOP_SHA256"
	printf 'busybox: %s, size %s, sha256 %s\n' "$BUSYBOX" "$(size "$BUSYBOX")" "$BUSYBOX_SHA256"
	printf 'guest kernel: %s\n' "$guest_kernel"
	printf 'guest version: %s\n' "$(sed -n 's/^guest_version=//p' "$work/linux.log" | head -n 1)"
	printf 'filesystem: ext4 4 KiB blocks, 16384 blocks, 4096 blocks/group, 4096 inodes, 256-byte inodes, 4 MiB journal\n'
	printf 'features-clean-dirty: has_journal ext_attr resize_inode dir_index filetype extent flex_bg sparse_super large_file huge_file dir_nlink extra_isize metadata_csum 64bit orphan_file\n'
	printf 'features-classic: same without orphan_file\n'
	printf 'features-small: orphan_file with orphan_file_size=1 (one 4096-byte block, 1022 slots)\n'
	printf 'geometry-command: mke2fs -q -F -t ext4 -b 4096 -g 4096 -I 256 -N 4096 -J size=4 -E lazy_itable_init=0,lazy_journal_init=0,root_owner=0:0[,orphan_file_size=N] -O none,<features> -U <uuid> -L <name> -d <sentinel-tree> IMAGE 16384\n'
	printf 'orphan-clean.img.gz sha256: %s\n' "$(sha256 "$work/final/orphan-clean.img.gz")"
	printf 'orphan-dirty.img.gz sha256: %s\n' "$(sha256 "$work/final/orphan-dirty.img.gz")"
	printf 'orphan-classic.img.gz sha256: %s\n' "$(sha256 "$work/final/orphan-classic.img.gz")"
	printf 'orphan-small.img.gz sha256: %s\n' "$(sha256 "$work/final/orphan-small.img.gz")"
	printf 'fixture-summary: orphan-fixtures.tsv\n'
	printf 'commands: tools/ext4fixture/make-orphan-fixtures.sh; stage scripts orphan-fixtures-build.sh, orphan-fixtures-verify.sh\n'
} >"$dest/orphan-fixtures.txt"

echo "orphan fixtures written to $dest"
for name in orphan-clean orphan-dirty orphan-classic orphan-small; do
	echo "  $name.img.gz  $(sha256 "$work/final/$name.img.gz")"
done
echo "  guest kernel: $guest_kernel"
