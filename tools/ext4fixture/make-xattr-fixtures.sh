#!/bin/sh
# Regenerates the pinned extended-attribute fixtures in
# userspace/ext4/testdata:
#
#   xattr-mixed   inode-body and external attributes, empty, binary, large,
#                 trusted/security/system/valid ACL and a gnu.* entry (prefix
#                 index 10, unknown to GoOS), all written by pinned
#                 e2fsprogs 1.47.2 debugfs.
#   xattr-shared  two inodes with identical large user.* attributes, written
#                 by a Linux 6.12.115-0-virt guest under QEMU TCG, sharing one
#                 physical xattr block with h_refcount == 2. The sharing is
#                 produced by the Linux kernel, never constructed with
#                 debugfs.
#
# Fixed inputs (downloads are cached under build/cache/xattr-linux unless
# XATTR_ASSET_CACHE names another directory; every use checks size and
# SHA-256 and aborts on a mismatch):
#
#   vmlinuz-virt    11838464 bytes  sha256 8ce908a8cb28d55adcacacf8a16609fa400e07a8826f0084ae5b13b8cb91b9ab
#   modloop-virt    21164032 bytes  sha256 34e9118b3932de15962a35d3b9adc59982a577d74d25418575e1ec596f4ef969
#   BusyBox 1.38.0  1214352 bytes   sha256 9209cc9efa5840f06e0e61f78c1ca4b9a374eb6508ac0bd831cf53181a86f2db
#
# Sources:
#   https://dl-cdn.alpinelinux.org/alpine/v3.22/releases/x86_64/netboot-3.22.8/
#   BUSYBOX defaults to /Volumes/Data/linux_static/busybox.
#
# Usage: tools/ext4fixture/make-xattr-fixtures.sh [dest]
#   IMAGES="xattr-mixed xattr-shared"  choose which generated files are copied
#   XATTR_PROBE=path  optional abi-probe binary to run on the Linux guest
#                     (off by default; use off to disable explicitly)
#   PROBE_ONLY=1      do not build or touch fixtures: boot the pinned Linux
#                     6.12 guest on a scratch copy of xattr-mixed and run
#                     abi-probe xattr/xattr-ref, writing the log to
#                     build/logs/linux-xattr-probe.log (or XATTR_PROBE_LOG)
#   QEMU=...          qemu-system-x86_64 (default)
#   DOCKER_FLAGS=...  extra docker run flags
#
# Needs Docker (Colima), qemu-system-x86_64, cpio, gzip, perl, shasum and
# either cached assets or curl. It does not touch canonical or legacy bytes;
# it only adds xattr-* files and updates SHA256SUMS.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
dest=${1:-$repo/userspace/ext4/testdata}
IMAGES=${IMAGES:-"xattr-mixed xattr-shared"}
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
cache=${XATTR_ASSET_CACHE:-$repo/build/cache/xattr-linux}
mkdir -p "$cache"
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-xattr-fixtures.XXXXXX")
trap 'rm -rf "$work"' EXIT
die() {
	echo "make-xattr-fixtures: $*" >&2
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

if [ "${PROBE_ONLY:-0}" = 1 ]; then
	probe=${XATTR_PROBE:-$repo/userspace/linux/prebuilt/abi-probe}
	[ -s "$probe" ] || die "PROBE_ONLY needs XATTR_PROBE=path or a built prebuilt/abi-probe"
	mkdir -p "$cache/modules" "$work/initrd/bin" "$work/initrd/modules" "$work/initrd/probe" \
		"$work/initrd/dev" "$work/initrd/proc" "$work/initrd/sys" "$work/initrd/mnt/probe"
	if [ ! -s "$cache/modules/ext4.ko" ]; then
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
		cp "$work/modout/modules"/*.ko "$cache/modules/"
	fi
	cp "$cache/modules"/*.ko "$work/initrd/modules/"
	cp "$BUSYBOX" "$work/initrd/bin/busybox"
	chmod 755 "$work/initrd/bin/busybox"
	cp "$probe" "$work/initrd/probe/abi-probe"
	chmod 755 "$work/initrd/probe/abi-probe"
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
i=0
while [ $i -lt 200 ]; do
	[ -b /dev/vda ] && break
	$bb sleep 0.1
	i=$((i + 1))
done
if [ ! -b /dev/vda ]; then
	echo "XATTR_PROBE_FAILED: no /dev/vda"
	$bb poweroff -f
fi
$bb mkdir -p /mnt/probe
if ! $bb mount -t ext4 -o rw /dev/vda /mnt/probe; then
	echo "XATTR_PROBE_FAILED: mount probe"
	$bb poweroff -f
fi
rc=0
/probe/abi-probe xattr /mnt/probe/xattr-linux
rc=$?
echo "probe_xattr_exit=$rc"
rc=0
/probe/abi-probe xattr-ref /mnt/probe/xattr-linux
rc=$?
echo "probe_xattr_ref_exit=$rc"
$bb sync
$bb umount /mnt/probe
echo "XATTR_PROBE_DONE"
$bb poweroff -f
INIT
	chmod 755 "$work/initrd/init"
	(cd "$work/initrd" && find . | LC_ALL=C sort | cpio -o -H newc 2>/dev/null | gzip -9n) >"$work/initramfs.gz"
	gzip -dc "$repo/userspace/ext4/testdata/xattr-mixed.img.gz" >"$work/probe-drive.img"
	[ -s "$work/probe-drive.img" ] || die "xattr-mixed.img.gz missing for PROBE_ONLY"
	attempt=1
	while :; do
		rc=0
		perl -e 'alarm shift; exec @ARGV' "$QEMU_TIMEOUT" "$QEMU" \
			-machine q35 -accel tcg,thread=multi -cpu max -m 512 -smp 2 \
			-kernel "$cache/vmlinuz-virt" -initrd "$work/initramfs.gz" \
			-append "console=ttyS0 panic=-1 no_timer_check" \
			-display none -serial stdio -monitor none -no-reboot \
			-drive "file=$work/probe-drive.img,if=virtio,format=raw,cache=none" \
			>"$work/probe.raw.log" 2>&1 || rc=$?
		tr -d '\r' <"$work/probe.raw.log" >"$work/probe.log"
		grep -q '^XATTR_PROBE_DONE$' "$work/probe.log" && break
		if [ "$attempt" -lt 3 ] && grep -q 'Kernel panic' "$work/probe.log"; then
			echo "Linux probe guest panicked at boot, retrying ($attempt/3)" >&2
			attempt=$((attempt + 1))
			continue
		fi
		cat "$work/probe.log" >&2
		die "Linux probe guest did not finish (qemu rc=$rc)"
	done
	probe_log=${XATTR_PROBE_LOG:-$repo/build/logs/linux-xattr-probe.log}
	mkdir -p "$(dirname "$probe_log")"
	cp "$work/probe.log" "$probe_log"
	cat "$work/probe.log"
	echo "linux xattr probe log: $probe_log" >&2
	echo "fixtures untouched (probe ran on a scratch copy of xattr-mixed)" >&2
	exit 0
fi

echo "stage 1/3: pinned e2fsprogs builds xattr-mixed and the shared base" >&2
mkdir -p "$work/buildin" "$work/build"
cp "$here/xattr-fixtures-build.sh" "$work/buildin/build.sh"
cp "$cache/modloop-virt" "$work/buildin/modloop-virt"
tar -C "$work/buildin" -cf "$work/buildin.tar" .
# shellcheck disable=SC2086
docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$ALPINE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/build.sh' \
	<"$work/buildin.tar" >"$work/build.tar" 2>"$work/build.stderr" ||
	{ cat "$work/build.stderr" >&2; die "e2fsprogs container stage failed"; }
tar -xf "$work/build.tar" -C "$work/build"
for f in xattr-mixed.img shared-base.img probe-base.img modules/ext4.ko modules/jbd2.ko modules/mbcache.ko modules/crc16.ko; do
	[ -s "$work/build/$f" ] || die "build stage produced no $f"
done
mkdir -p "$cache/modules"
cp "$work/build/modules"/*.ko "$cache/modules/"

echo "stage 2/3: Linux 6.12.115-0-virt guest creates the shared xattr block" >&2
root=$work/initrd
mkdir -p "$root/bin" "$root/modules" "$root/probe" "$root/dev" "$root/proc" "$root/sys" "$root/mnt/shared" "$root/mnt/probe"
cp "$BUSYBOX" "$root/bin/busybox"
chmod 755 "$root/bin/busybox"
cp "$work/build/modules"/*.ko "$root/modules/"
perl -e 'print "S" x 700, "\n"' >"$root/shared-value"
printf 'shared-two\n' >"$root/shared2-value"
probe=${XATTR_PROBE:-off}
if [ "$probe" != "off" ] && [ -s "$probe" ]; then
	cp "$probe" "$root/probe/abi-probe"
	chmod 755 "$root/probe/abi-probe"
else
	probe=""
fi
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
	[ -b /dev/vda ] && [ -b /dev/vdb ] && break
	$bb sleep 0.1
	i=$((i + 1))
done
fail() {
	echo "XATTR_SHARED_FAILED: $1"
	$bb poweroff -f
}
[ -b /dev/vda ] || fail "no /dev/vda"
[ -b /dev/vdb ] || fail "no /dev/vdb"
$bb mkdir -p /mnt/shared /mnt/probe
$bb mount -t ext4 -o rw /dev/vda /mnt/shared || fail "mount shared"
[ -f /mnt/shared/share-a ] && [ -f /mnt/shared/share-b ] || fail "share files missing"
read -r shared_value < /shared-value
read -r shared2_value < /shared2-value
$bb setfattr -n user.shared -v "$shared_value" /mnt/shared/share-a || fail "set share-a user.shared"
$bb setfattr -n user.shared -v "$shared_value" /mnt/shared/share-b || fail "set share-b user.shared"
$bb setfattr -n user.shared2 -v "$shared2_value" /mnt/shared/share-a || fail "set share-a user.shared2"
$bb setfattr -n user.shared2 -v "$shared2_value" /mnt/shared/share-b || fail "set share-b user.shared2"
$bb sync
$bb umount /mnt/shared || fail "umount shared"
if [ -x /probe/abi-probe ]; then
	$bb mount -t ext4 -o rw /dev/vdb /mnt/probe || fail "mount probe"
	echo "== abi-probe xattr"
	/probe/abi-probe xattr /mnt/probe/xattr-linux
	echo "probe_xattr_exit=$?"
	echo "== abi-probe xattr-ref"
	/probe/abi-probe xattr-ref /mnt/probe/xattr-linux
	echo "probe_xattr_ref_exit=$?"
	$bb sync
	$bb umount /mnt/probe || echo "XATTR_PROBE_UMOUNT_FAILED"
fi
echo "XATTR_SHARED_OK"
$bb poweroff -f
INIT
chmod 755 "$root/init"
(cd "$root" && find . | LC_ALL=C sort | cpio -o -H newc 2>/dev/null | gzip -9n) >"$work/initramfs.gz"
cp "$work/build/shared-base.img" "$work/shared-drive.img"
cp "$work/build/probe-base.img" "$work/probe-drive.img"
attempt=1
while :; do
	cp "$work/build/shared-base.img" "$work/shared-drive.img"
	cp "$work/build/probe-base.img" "$work/probe-drive.img"
	rc=0
	perl -e 'alarm shift; exec @ARGV' "$QEMU_TIMEOUT" "$QEMU" \
		-machine q35 -accel tcg,thread=multi -cpu max -m 512 -smp 2 \
		-kernel "$cache/vmlinuz-virt" -initrd "$work/initramfs.gz" \
		-append "console=ttyS0 panic=-1 no_timer_check" \
		-display none -serial stdio -monitor none -no-reboot \
		-drive "file=$work/shared-drive.img,if=virtio,format=raw,cache=none" \
		-drive "file=$work/probe-drive.img,if=virtio,format=raw,cache=none" \
		>"$work/linux-share.raw.log" 2>&1 || rc=$?
	tr -d '\r' <"$work/linux-share.raw.log" >"$work/linux-share.log"
	grep -q '^XATTR_SHARED_OK$' "$work/linux-share.log" && break
	if [ "$attempt" -lt 3 ] && grep -q 'Kernel panic' "$work/linux-share.log"; then
		echo "Linux 6.12 guest panicked at boot, retrying ($attempt/3)" >&2
		attempt=$((attempt + 1))
		continue
	fi
	cat "$work/linux-share.log" >&2
	die "Linux 6.12 guest did not finish (qemu rc=$rc)"
done
if grep -q 'XATTR_SHARED_FAILED\|XATTR_PROBE_UMOUNT_FAILED' "$work/linux-share.log"; then
	cat "$work/linux-share.log" >&2
	die "Linux 6.12 guest reported a failure"
fi
grep -q '^guest_kernel=6\.12\.115-0-virt$' "$work/linux-share.log" ||
	{ grep '^guest_' "$work/linux-share.log" >&2; die "guest kernel is not 6.12.115-0-virt"; }
cp "$work/shared-drive.img" "$work/shared-after.img"

echo "stage 3/3: pinned e2fsprogs verifies raw headers, values and e2fsck" >&2
mkdir -p "$work/finalin" "$work/final"
cp "$here/xattr-fixtures-verify.sh" "$work/finalin/verify.sh"
cp "$work/build/xattr-mixed.img" "$work/finalin/xattr-mixed.img"
cp "$work/shared-after.img" "$work/finalin/shared-after.img"
cp "$work/linux-share.log" "$work/finalin/linux-share.log"
tar -C "$work/finalin" -cf "$work/finalin.tar" .
# shellcheck disable=SC2086
docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$ALPINE" \
	sh -c 'mkdir -p /w /out && tar xf - -C /w && sh /w/verify.sh' \
	<"$work/finalin.tar" >"$work/final.tar" 2>"$work/final.stderr" ||
	{ cat "$work/final.stderr" >&2; die "verify container stage failed"; }
tar -xf "$work/final.tar" -C "$work/final"
for f in xattr-mixed.img.gz xattr-shared.img.gz xattr-mixed.dumpe2fs xattr-shared.dumpe2fs \
	xattr-mixed.stat xattr-mixed.ea-list xattr-shared.stat xattr-shared.ea-list \
	xattr-mixed.header xattr-shared.header; do
	[ -s "$work/final/$f" ] || die "verify stage produced no $f"
done

mkdir -p "$dest"
old_canonical=$(sha256 "$dest/canonical.img.gz" 2>/dev/null || true)
old_legacy=$(sha256 "$dest/legacy.img.gz" 2>/dev/null || true)
case " $IMAGES " in
*" xattr-mixed "*)
	for f in xattr-mixed.img.gz xattr-mixed.dumpe2fs xattr-mixed.fsck xattr-mixed.stat \
		xattr-mixed.ea-list xattr-mixed.header; do
		[ -f "$work/final/$f" ] && cp "$work/final/$f" "$dest/$f"
	done
	;;
esac
case " $IMAGES " in
*" xattr-shared "*)
	for f in xattr-shared.img.gz xattr-shared.dumpe2fs xattr-shared.fsck xattr-shared.stat \
		xattr-shared.ea-list xattr-shared.header; do
		[ -f "$work/final/$f" ] && cp "$work/final/$f" "$dest/$f"
	done
	;;
esac
hash_hex() { perl -e 'print $ARGV[0]' "$1" | shasum -a 256 | awk '{print $1}'; }
hash_repeat() { perl -e 'print $ARGV[0] x $ARGV[1]' "$1" "$2" | shasum -a 256 | awk '{print $1}'; }
hex_of() { perl -e 'print unpack("H*", $ARGV[0])' "$1"; }
cat >"$dest/xattr-mixed.tsv" <<EOF
# expected raw on-disk xattrs of xattr-mixed; sha256: for values >= 40 bytes
path	attr	storage	size	value
/mixed	user.inline	body	5	$(hex_of alpha)
/mixed	user.empty	body	0	$(hex_of "")
/mixed	user.binary	block	11	0001027f80feff10203040
/mixed	user.large	block	600	sha256:$(hash_repeat L 600)
/mixed	trusted.trusted1	block	13	$(hex_of trusted-value)
/mixed	security.goostest	block	14	$(hex_of security-value)
/mixed	system.goostest	block	12	$(hex_of system-value)
/mixed	system.posix_acl_access	body	16	01000000010006000400040020000400
/mixed	gnu.unknown	block	13	$(hex_of unknown-valid)
/external	user.external	block	700	sha256:$(hash_repeat E 700)
/dir	user.dir	body	9	$(hex_of dir-value)
/symlink-target	user.target	body	12	$(hex_of target-value)
EOF
cat >"$dest/xattr-shared.tsv" <<EOF
# expected raw on-disk xattrs of xattr-shared; Linux-created shared block
path	attr	storage	size	value
/share-a	user.shared	block	700	sha256:$(hash_repeat S 700)
/share-a	user.shared2	body	10	$(hex_of shared-two)
/share-b	user.shared	block	700	sha256:$(hash_repeat S 700)
/share-b	user.shared2	body	10	$(hex_of shared-two)
EOF

# SHA256SUMS lists every committed image, byte-for-byte as before for the
# images this run did not change.
(cd "$dest" && shasum -a 256 *.img.gz >SHA256SUMS)
[ "$(sha256 "$dest/canonical.img.gz")" = "$old_canonical" ] || die "canonical.img.gz changed"
[ "$(sha256 "$dest/legacy.img.gz")" = "$old_legacy" ] || die "legacy.img.gz changed"

guest_kernel=$(sed -n 's/^guest_kernel=//p' "$work/linux-share.log" | head -n 1)
{
	printf 'xattr fixtures provenance\n'
	printf 'generated: %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	printf 'host: %s\n' "$(uname -srm)"
	printf 'alpine image: %s (e2fsprogs 1.47.2, mke2fs -V checked in every stage)\n' "$ALPINE"
	printf 'linux kernel: %s, size %s, sha256 %s\n' "$(basename "$ASSET_BASE")/vmlinuz-virt" "$KERNEL_SIZE" "$KERNEL_SHA256"
	printf 'modloop-virt: size %s, sha256 %s\n' "$MODLOOP_SIZE" "$MODLOOP_SHA256"
	printf 'busybox: %s, size %s, sha256 %s\n' "$BUSYBOX" "$(size "$BUSYBOX")" "$BUSYBOX_SHA256"
	printf 'guest kernel: %s\n' "$guest_kernel"
	printf 'guest version: %s\n' "$(sed -n 's/^guest_version=//p' "$work/linux-share.log" | head -n 1)"
	printf 'xattr-mixed.img.gz sha256: %s\n' "$(sha256 "$work/final/xattr-mixed.img.gz")"
	printf 'xattr-shared.img.gz sha256: %s\n' "$(sha256 "$work/final/xattr-shared.img.gz")"
	printf 'shared xattr block: %s\n' "$(cat "$work/final/xattr-shared.header" | tr '\n' '; ')"
	printf 'mixed xattr block: %s\n' "$(cat "$work/final/xattr-mixed.header" | tr '\n' '; ')"
	printf 'commands: tools/ext4fixture/make-xattr-fixtures.sh; stage scripts xattr-fixtures-build.sh, xattr-fixtures-verify.sh\n'
} >"$dest/xattr-fixtures.txt"
cp "$work/final/linux-share.log" "$dest/xattr-linux-share.log"

echo "xattr fixtures written to $dest"
echo "  xattr-mixed.img.gz  $(sha256 "$work/final/xattr-mixed.img.gz")"
echo "  xattr-shared.img.gz $(sha256 "$work/final/xattr-shared.img.gz")"
echo "  guest kernel: $guest_kernel"
echo "  shared block header: $(sed -n 's/^shared_header=//p' "$work/final/xattr-shared.header")"
if grep -q '^probe_xattr_exit=\|^probe_xattr_ref_exit=' "$work/linux-share.log"; then
	grep '^probe_xattr' "$work/linux-share.log" >&2
fi
