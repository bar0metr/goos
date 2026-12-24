#!/bin/sh
# M8a orphan_file gate: boots the installed system with two writable ext4
# partitions built from pinned Linux-created orphan_file fixtures. The guest
# mounts both read-write, reads sentinel files, exercises native create/rename/
# unlink and Linux abi-probe open-unlinked handles, then unmounts cleanly,
# remounts read-only and extracts both partitions for pinned e2fsprogs checks.
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do
	command -v "$tool" >/dev/null || { printf 'ext4-orphan: missing %s\n' "$tool" >&2; exit 2; }
done
[ -r "$iso" ] && [ -r "$firmware" ] || { echo 'ext4-orphan: ISO or firmware not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'ext4-orphan.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/ext4-orphan.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$log" "$out"/*.img
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-ext4-orphan.XXXXXX")
fifo=$work/in
mkfifo "$fifo"
pid=
cleanup() {
	exec 3>&- 2>/dev/null || true
	if [ -n "$pid" ]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT
trap 'cleanup; exit 130' HUP INT TERM
fail() {
	printf 'FAIL %s: %s\n' "$log" "$1" >&2
	sed -n '1,160p' "$work/output" >&2 2>/dev/null || true
	exit 1
}

# Check the committed fixture hashes before the guest sees them.
tools/ext4fixture/check-orphan-fixture.sh >&2

printf 'system.mount.1 text ext4 name:goos-orphan /mnt/o rw\nsystem.mount.2 text ext4 name:goos-orphan-small /mnt/s rw\n' >"$work/config"
go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$work/config:/state/config" "$work/system.img" >/dev/null
go run ./tools/diskcompose \
	-part "goos-system:data:$work/system.img" \
	-part goos-orphan:linux:userspace/ext4/testdata/orphan-clean.img.gz \
	-part goos-orphan-small:linux:userspace/ext4/testdata/orphan-small.img.gz \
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
		if grep -qx "SHELL_READY token=$ready_token" "$work/output"; then
			return 0
		fi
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
grep -q 'VOLUME_MOUNT_OK' "$log" || fail 'configured ext4 volumes not mounted at boot'

run 'mount'
expect '/mnt/o.*ext4.*rw' 'writable orphan-clean volume at /mnt/o'
expect '/mnt/s.*ext4.*rw' 'writable orphan-small volume at /mnt/s'
run 'cat /mnt/o/keep.txt'
expect '^linked sentinel$' 'orphan-clean sentinel content'
run 'cat /mnt/o/linux-clean.txt'
expect '^clean from linux$' 'Linux-created file on orphan-clean'
run 'cat /mnt/s/keep.txt'
expect '^linked sentinel$' 'orphan-small sentinel content'
run 'cat /mnt/s/linux-clean.txt'
expect '^clean from linux$' 'Linux-created file on orphan-small'

# Native namespace/data operations on both orphan-file profiles.
run 'echo orphan-payload > /mnt/o/held.txt'
ok 'write held.txt'
run 'cat /mnt/o/held.txt'
expect '^orphan-payload$' 'write/read on orphan-clean'
run 'rm /mnt/o/held.txt'
ok 'unlink held.txt'
run 'ls /mnt/o'
refuse 'held.txt' 'unlinked name is gone'
run 'echo kept-by-goos > /mnt/o/goos.txt'
ok 'write goos.txt'
run 'mv /mnt/o/goos.txt /mnt/o/moved.txt'
ok 'rename on orphan-clean'
run 'cat /mnt/o/moved.txt'
expect '^kept-by-goos$' 'renamed file content'
run 'mkdir /mnt/o/dir2'
ok 'mkdir on orphan-clean'
run 'echo small-payload > /mnt/s/small.txt'
ok 'write small.txt'
run 'cat /mnt/s/small.txt'
expect '^small-payload$' 'write/read on orphan-small'

# Linux process path holds an unlinked file through live handles and writes it.
run '/system/linux/abi-probe ext4-rw /mnt/o'
expect '^ext4 rw ok$' 'Linux abi-probe ext4-rw on orphan-clean'
ok 'Linux ext4-rw on orphan-clean'
run '/system/linux/abi-probe ext4-rw /mnt/s'
expect '^ext4 rw ok$' 'Linux abi-probe ext4-rw on orphan-small'
ok 'Linux ext4-rw on orphan-small'

run 'sync'
ok 'sync before unmount'
run 'umount /mnt/o'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of orphan-clean'
refuse '^umount:' 'umount orphan-clean reported no error'
run 'umount /mnt/s'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of orphan-small'
refuse '^umount:' 'umount orphan-small reported no error'
run 'mount'
refuse '/mnt/o.*ext4' 'orphan-clean no longer mounted'
refuse '/mnt/s.*ext4' 'orphan-small no longer mounted'

# Read-only mounts serve reads and refuse mutation.
run 'mount -t ext4 name:goos-orphan /mnt/o'
refuse '^mount:' 'read-only remount of orphan-clean'
run 'mount'
expect '/mnt/o.*ext4.*ro' 'read-only orphan-clean mount'
run 'cat /mnt/o/moved.txt'
expect '^kept-by-goos$' 'read-only mount serves orphan-clean file'
run 'rm /mnt/o/moved.txt'
expect 'read-only filesystem' 'read-only mount refuses unlink'
run 'umount /mnt/o'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount after read-only check'
refuse '^umount:' 'umount after read-only check reported no error'

kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-orphan "$work/disk.img" "$out/orphan.img"
go run ./tools/diskcompose -extract goos-orphan-small "$work/disk.img" "$out/small.img"
printf 'PASS ext4-orphan (GoOS orphan_file mount, live handles, clean unmount, read-only check)\n'
