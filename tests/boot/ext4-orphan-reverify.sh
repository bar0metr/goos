#!/bin/sh
# M8a second GoOS boot: mounts the orphan_file images modified by the real
# Linux 6.12 guest, verifies Linux-created/replaced/renamed/unlinked results,
# makes one more GoOS mutation, unmounts cleanly and extracts both partitions.
# usage: tests/boot/ext4-orphan-reverify.sh ISO OVMF OUT ORPHAN.img SMALL.img
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
orphan=${4:?Linux-modified orphan.img required}
small=${5:?Linux-modified small.img required}
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do
	command -v "$tool" >/dev/null || { printf 'ext4-orphan-reverify: missing %s\n' "$tool" >&2; exit 2; }
done
[ -r "$iso" ] && [ -r "$firmware" ] && [ -r "$orphan" ] && [ -r "$small" ] ||
	{ echo 'ext4-orphan-reverify: ISO, firmware or images not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'ext4-orphan-reverify.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/ext4-orphan-reverify.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$log" "$out"/*.img
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-ext4-orphan-reverify.XXXXXX")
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
printf 'system.mount.1 text ext4 name:goos-orphan /mnt/o rw\nsystem.mount.2 text ext4 name:goos-orphan-small /mnt/s rw\n' >"$work/config"
go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$work/config:/state/config" "$work/system.img" >/dev/null
go run ./tools/diskcompose \
	-part "goos-system:data:$work/system.img" \
	-part "goos-orphan:linux:$orphan" \
	-part "goos-orphan-small:linux:$small" \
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
expect '/mnt/o.*ext4.*rw' 'writable Linux-modified orphan volume'
expect '/mnt/s.*ext4.*rw' 'writable Linux-modified small volume'

# Verify the Linux handoff exactly.
run 'cat /mnt/o/keep.txt'
expect '^linked sentinel$' 'keep.txt preserved through Linux'
run 'cat /mnt/o/moved.txt'
expect '^kept-by-goos$' 'GoOS renamed file survived Linux'
run 'cat /mnt/o/linux-clean.txt'
expect '^linux replaced clean file$' 'GoOS reads Linux-replaced file'
run 'cat /mnt/o/linux-added.txt'
expect '^created by linux$' 'GoOS reads Linux-created file'
run 'cat /mnt/o/linux-moved.txt'
expect '^linux moved$' 'GoOS reads Linux-renamed file'
run 'ls /mnt/o'
refuse 'linux-live.txt' 'Linux open-unlinked name is gone after close'
run 'cat /mnt/s/small.txt'
expect '^small-payload$' 'small.txt survived Linux'
run 'cat /mnt/s/linux-small.txt'
expect '^small from linux$' 'GoOS reads Linux-created small file'
run 'cat /mnt/s/linux-clean.txt'
expect '^clean from linux$' 'small Linux-clean.txt preserved'

# One more native mutation for the final clean handoff.
run 'echo goos-after-linux > /mnt/o/goos2.txt'
ok 'second GoOS mutation on orphan-clean'
run 'cat /mnt/o/goos2.txt'
expect '^goos-after-linux$' 'second GoOS mutation content'
run 'sync'
ok 'sync before unmount'
run 'umount /mnt/o'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of orphan after second GoOS boot'
refuse '^umount:' 'umount orphan reported no error'
run 'umount /mnt/s'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of small after second GoOS boot'
refuse '^umount:' 'umount small reported no error'
run 'mount'
refuse '/mnt/o.*ext4' 'orphan no longer mounted'
refuse '/mnt/s.*ext4' 'small no longer mounted'
kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-orphan "$work/disk.img" "$out/orphan.img"
go run ./tools/diskcompose -extract goos-orphan-small "$work/disk.img" "$out/small.img"
printf 'PASS ext4-orphan-reverify (GoOS reads Linux orphan_file handoff changes, mutates, clean unmount)\n'
