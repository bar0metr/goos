#!/bin/sh
# M8d GoOS large_dir/deep-HTree gate.
# usage: ext4-large-dir.sh ISO OVMF OUT IMAGE
# IMAGE is the clean large_dir depth-2 image written by
# TestQALargeDirVMImage (GOOS_EXT4_LARGE_DIR_VM_IMAGE) on the host.
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
image=${4:?large-dir VM image required}
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do
	command -v "$tool" >/dev/null || { printf 'ext4-large-dir: missing %s\n' "$tool" >&2; exit 2; }
done
[ -r "$iso" ] && [ -r "$firmware" ] && [ -r "$image" ] || { echo 'ext4-large-dir: ISO/firmware/image not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'ext4-large-dir.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/ext4-large-dir.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$log" "$out"/*.img "$out"/*.log
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-ext4-large-dir.XXXXXX")
fifo=$work/in
mkfifo "$fifo"
pid=
cleanup() {
	exec 3>&- 2>/dev/null || true
	if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
	rm -rf "$work"
}
trap cleanup EXIT
trap 'cleanup; exit 130' HUP INT TERM
fail() {
	printf 'FAIL %s: %s\n' "$log" "$1" >&2
	sed -n '1,160p' "$work/output" >&2 2>/dev/null || true
	exit 1
}
printf 'system.mount.1 text ext4 name:goos-large-dir /mnt/d rw\n' >"$work/config"
go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$work/config:/state/config" "$work/system.img" >/dev/null
go run ./tools/diskcompose \
	-part "goos-system:data:$work/system.img" \
	-part goos-large-dir:linux:"$image" \
	"$work/disk.img"
rm -f "$work/system.img"
prompts() { grep -c '^goos> ' "$log" 2>/dev/null || true; }
ready_token=0
run() {
	start=$(wc -l <"$log")
	ready_token=$((ready_token + 1))
	printf '%s; __boot_ready %s\n' "$1" "$ready_token" >&3
	elapsed=0
	while :; do
		tail -n "+$((start + 1))" "$log" | tr -d '\r' >"$work/output"
		grep -q "$fatal" "$log" && fail 'fatal marker'
		grep -qx "SHELL_READY token=$ready_token" "$work/output" && return 0
		[ "$elapsed" -lt $((command_timeout * 20)) ] || fail "stall waiting for shell acknowledgement $ready_token"
		sleep 0.05
		elapsed=$((elapsed + 1))
	done
}
expect() { grep -q "$1" "$work/output" || fail "$2"; }
refuse() { ! grep -q "$1" "$work/output" || fail "$2"; }
ok() { refuse '^exit status:' "$1"; }

qemu-system-x86_64 -machine q35 -m "$memory" -smp "cpus=$smp,sockets=1,cores=$smp,threads=1" -accel tcg,thread=multi \
	-drive "if=pflash,format=raw,readonly=on,file=$firmware" \
	-drive "if=none,id=goosdisk,format=raw,file=$work/disk.img" \
	-device virtio-blk-pci,drive=goosdisk,disable-modern=on \
	-cdrom "$iso" -display none -serial stdio -no-reboot -no-shutdown <"$fifo" >"$log" 2>&1 &
pid=$!
exec 3>"$fifo"
elapsed=0
until [ "$(prompts)" -ge 1 ]; do
	grep -q "$fatal" "$log" 2>/dev/null && fail 'fatal marker during boot'
	kill -0 "$pid" 2>/dev/null || fail 'guest exited during boot'
	[ "$elapsed" -lt 2400 ] || fail 'boot timeout'
	sleep 0.1
	elapsed=$((elapsed + 1))
done
grep -q 'VOLUME_MOUNT_OK' "$log" || fail 'configured large-dir volume not mounted at boot'
run 'mount'
expect '/mnt/d.*ext4.*rw' 'writable large_dir volume'
run 'cat /mnt/d/qatree/n0000000'
ok 'deep-tree sentinel n0000000 exists'
run 'echo guest-created > /mnt/d/qatree/guest-created.txt'
ok 'create in deep tree'
run 'cat /mnt/d/qatree/guest-created.txt'
expect '^guest-created$' 'read back deep-tree file'
run 'mkdir /mnt/d/qatree/guest-dir'
ok 'mkdir in deep tree'
run 'echo guest-child > /mnt/d/qatree/guest-dir/child.txt'
ok 'write child in deep tree'
run 'mv /mnt/d/qatree/guest-created.txt /mnt/d/guest-renamed.txt'
ok 'cross-directory rename out of deep tree'
run 'cat /mnt/d/guest-renamed.txt'
expect '^guest-created$' 'renamed file content'
run 'rm /mnt/d/qatree/n0000000'
ok 'delete sentinel from deep tree'
run 'echo guest-created-2 > /mnt/d/qatree/guest2.txt'
ok 'second create in deep tree'
run 'cat /mnt/d/qatree/guest2.txt'
expect '^guest-created-2$' 'cat sees guest2'
run '/system/linux/abi-probe ext4-rw /mnt/d'
expect '^ext4 rw ok$' 'Linux abi-probe ext4-rw on large_dir tree'
ok 'Linux ABI ext4-rw on large_dir tree'
run 'sync'
ok 'sync before unmount'
run 'umount /mnt/d'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of large-dir volume'
refuse '^umount:' 'umount large-dir reported no error'
run 'mount -t ext4 name:goos-large-dir /mnt/d'
refuse '^mount:' 'read-only remount of large-dir volume'
run 'mount'
expect '/mnt/d.*ext4.*ro' 'read-only large-dir mount'
run 'cat /mnt/d/qatree/guest2.txt'
expect '^guest-created-2$' 'read-only remount serves deep-tree file'
run 'rm /mnt/d/qatree/guest2.txt'
expect 'read-only filesystem' 'read-only large-dir mount refuses mutation'
run 'umount /mnt/d'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount after read-only check'
kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-large-dir "$work/disk.img" "$out/large-dir.img"
cp "$log" "$out/guest.log"
printf 'PASS ext4-large-dir (GoOS large_dir deep-tree CRUD, rename, ABI probe, read-only remount, clean unmount)\n'
