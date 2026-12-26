#!/bin/sh
# M8b GoOS gate: boots two GDT_CSUM-only fixtures (32-byte and 128-byte wide
# descriptors) plus a metadata_csum control, reads sentinels, creates files/
# directories to trigger real first-use allocation, runs Linux abi-probe,
# unmounts cleanly, remounts read-only once, and extracts the three partitions
# for pinned e2fsprogs/debugfs checks. usage: ext4-uninit.sh ISO OVMF OUT
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do
	command -v "$tool" >/dev/null || { printf 'ext4-uninit: missing %s\n' "$tool" >&2; exit 2; }
done
[ -r "$iso" ] && [ -r "$firmware" ] || { echo 'ext4-uninit: ISO or firmware not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'ext4-uninit.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/ext4-uninit.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$log" "$out"/*.img
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-ext4-uninit.XXXXXX")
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

tools/ext4fixture/check-uninit-fixture.sh >&2
printf 'system.mount.1 text ext4 name:goos-uninit-32 /mnt/u32 rw\nsystem.mount.2 text ext4 name:goos-uninit-wide /mnt/uw rw\nsystem.mount.3 text ext4 name:goos-uninit-control /mnt/uc rw\n' >"$work/config"
go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$work/config:/state/config" "$work/system.img" >/dev/null
go run ./tools/diskcompose \
	-part "goos-system:data:$work/system.img" \
	-part goos-uninit-32:linux:userspace/ext4/testdata/uninit-32.img.gz \
	-part goos-uninit-wide:linux:userspace/ext4/testdata/uninit-wide.img.gz \
	-part goos-uninit-control:linux:userspace/ext4/testdata/uninit-control.img.gz \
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
grep -q 'VOLUME_MOUNT_OK' "$log" || fail 'configured ext4 volumes not mounted at boot'
run 'mount'
expect '/mnt/u32.*ext4.*rw' 'writable uninit-32 volume'
expect '/mnt/uw.*ext4.*rw' 'writable uninit-wide volume'
expect '/mnt/uc.*ext4.*rw' 'writable metadata control volume'
run 'cat /mnt/u32/keep.txt'
expect '^uninit sentinel$' 'uninit-32 keep.txt'
run 'cat /mnt/u32/dir/child.txt'
expect '^child sentinel$' 'uninit-32 dir/child.txt'
run 'cat /mnt/uw/keep.txt'
expect '^uninit sentinel$' 'uninit-wide keep.txt'
run 'cat /mnt/uc/keep.txt'
expect '^uninit sentinel$' 'uninit-control keep.txt'
for mount in u32 uw; do
	run "mkdir /mnt/$mount/qa-dir"
	ok "mkdir qa-dir on $mount"
	run "echo gdt-goos > /mnt/$mount/qa-dir/child.txt"
	ok "write qa-dir/child.txt on $mount"
	run "cat /mnt/$mount/qa-dir/child.txt"
	expect '^gdt-goos$' "readback on $mount"
done
run 'echo gdt-control > /mnt/uc/qa-control.txt'
ok 'write on metadata control'
run '/system/linux/abi-probe ext4-rw /mnt/u32'
expect '^ext4 rw ok$' 'Linux abi-probe on GDT_CSUM 32-byte profile'
ok 'Linux abi-probe on GDT_CSUM 32-byte profile'
run '/system/linux/abi-probe ext4-rw /mnt/uw'
expect '^ext4 rw ok$' 'Linux abi-probe on GDT_CSUM wide profile'
ok 'Linux abi-probe on GDT_CSUM wide profile'
run 'sync'
ok 'sync before unmount'
for mount in u32 uw uc; do
	run "umount /mnt/$mount"
	expect '^VOLUME_UNMOUNT_OK$' "clean unmount of $mount"
	refuse '^umount:' "umount $mount reported no error"
done
run 'mount'
refuse '/mnt/u32.*ext4' 'u32 no longer mounted'
refuse '/mnt/uw.*ext4' 'uw no longer mounted'
refuse '/mnt/uc.*ext4' 'uc no longer mounted'
run 'mount -t ext4 name:goos-uninit-32 /mnt/u32'
refuse '^mount:' 'read-only remount of u32'
run 'mount'
expect '/mnt/u32.*ext4.*ro' 'read-only u32 mount'
run 'cat /mnt/u32/qa-dir/child.txt'
expect '^gdt-goos$' 'read-only mount serves GDT_CSUM file'
run 'rm /mnt/u32/qa-dir/child.txt'
expect 'read-only filesystem' 'read-only GDT_CSUM mount refuses mutation'
run 'umount /mnt/u32'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount after read-only check'
kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-uninit-32 "$work/disk.img" "$out/uninit-32.img"
go run ./tools/diskcompose -extract goos-uninit-wide "$work/disk.img" "$out/uninit-wide.img"
go run ./tools/diskcompose -extract goos-uninit-control "$work/disk.img" "$out/uninit-control.img"
cp "$log" "$out/guest.log"
printf 'PASS ext4-uninit (GoOS GDT_CSUM first-use, wide control, abi-probe, read-only check, clean unmount)\n'
