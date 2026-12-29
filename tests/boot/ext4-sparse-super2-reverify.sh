#!/bin/sh
# GoOS handoff for M8c sparse_super2. usage:
#   ext4-sparse-super2-reverify.sh ISO OVMF OUT STAGE D1 D2
# D1 is sparse2-two-diff (CRC32C), D2 sparse2-two-diff-gdt (GDT_CSUM).
# STAGE: goos1 (after linux1), goos2 (after linux2), dirty (leave mounted and
# kill the guest), recover (mount dirty copies, verify, write recovered.txt,
# cleanly unmount), remount (separate clean RW remount of the recovered pair).
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
stage=${4:?goos1, goos2, dirty, recover or remount required}
img1=${5:?d1.img required}
img2=${6:?d2.img required}
case "$stage" in goos1|goos2|dirty|recover|remount) ;; *) echo "ext4-sparse-super2-reverify: unknown stage $stage" >&2; exit 2 ;; esac
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do command -v "$tool" >/dev/null || { echo "missing $tool" >&2; exit 2; }; done
[ -r "$iso" ] && [ -r "$firmware" ] && [ -r "$img1" ] && [ -r "$img2" ] || { echo 'ext4-sparse-super2-reverify: input not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'ext4-sparse-super2-reverify.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/ext4-sparse-super2-reverify.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$out"/*.img
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-ext4-sparse-super2-reverify.XXXXXX")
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
fail() { printf 'FAIL %s: %s\n' "$log" "$1" >&2; sed -n '1,160p' "$work/output" >&2 2>/dev/null || true; exit 1; }
printf 'system.mount.1 text ext4 name:goos-sparse-diff /mnt/d1 rw\nsystem.mount.2 text ext4 name:goos-sparse-diffg /mnt/d2 rw\n' >"$work/config"
go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$work/config:/state/config" "$work/system.img" >/dev/null
go run ./tools/diskcompose \
	-part "goos-system:data:$work/system.img" \
	-part "goos-sparse-diff:linux:$img1" \
	-part "goos-sparse-diffg:linux:$img2" \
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
expect '/mnt/d1.*ext4.*rw' 'writable d1 volume'
expect '/mnt/d2.*ext4.*rw' 'writable d2 volume'
for m in d1 d2; do
	run "cat /mnt/$m/keep.txt"
	expect '^control sentinel$' "keep.txt on $m"
	run "cat /mnt/$m/linux1.txt"
	expect '^created by linux1$' "linux1.txt on $m"
	run "cat /mnt/$m/linux-dir/child.txt"
	expect '^linux child$' "linux-dir child on $m"
done
if [ "$stage" = goos1 ]; then
	for m in d1 d2; do
		run "mkdir /mnt/$m/goos-dir"
		ok "mkdir goos-dir on $m"
		run "echo \"goos1 child\" > /mnt/$m/goos-dir/child.txt"
		ok "write goos-dir child on $m"
		run "cat /mnt/$m/goos-dir/child.txt"
		expect '^goos1 child$' "goos-dir child readback on $m"
	done
fi
if [ "$stage" = goos2 ] || [ "$stage" = dirty ] || [ "$stage" = recover ] || [ "$stage" = remount ]; then
	for m in d1 d2; do
		run "cat /mnt/$m/goos1.txt"
		expect '^created by goos1$' "goos1.txt survives on $m"
		run "cat /mnt/$m/goos-dir/child.txt"
		expect '^goos1 child$' "goos-dir child survives on $m"
	done
fi
if [ "$stage" = goos2 ] || [ "$stage" = dirty ] || [ "$stage" = recover ] || [ "$stage" = remount ]; then
	for m in d1 d2; do
		run "cat /mnt/$m/linux2.txt"
		expect '^created by linux2$' "linux2.txt survives on $m"
	done
fi
if [ "$stage" = goos1 ] || [ "$stage" = goos2 ]; then
	for m in d1 d2; do
		run "echo \"created by goos1\" > /mnt/$m/goos1.txt"
		ok "write goos1.txt on $m"
	done
fi
if [ "$stage" = goos2 ]; then
	for m in d1 d2; do
		run "echo \"created by goos2\" > /mnt/$m/goos2.txt"
		ok "write goos2.txt on $m"
		run "cat /mnt/$m/goos2.txt"
		expect '^created by goos2$' "goos2.txt readback on $m"
	done
fi
if [ "$stage" = dirty ]; then
	for m in d1 d2; do
		run "cat /mnt/$m/goos2.txt"
		expect '^created by goos2$' "goos2.txt survives on $m"
		run "echo dirty-cut > /mnt/$m/dirty.txt"
		ok "write dirty.txt on $m"
	done
	run 'sync'
	ok 'sync before dirty cut'
	# Leave both volumes mounted and cut the guest without unmount.
	kill "$pid"
	wait "$pid" 2>/dev/null || true
	pid=
	go run ./tools/diskcompose -extract goos-sparse-diff "$work/disk.img" "$out/d1.img"
	go run ./tools/diskcompose -extract goos-sparse-diffg "$work/disk.img" "$out/d2.img"
	printf 'PASS ext4-sparse-super2-reverify dirty (GoOS killed with both sparse_super2 volumes mounted; raw images extracted)\n'
	exit 0
fi
if [ "$stage" = recover ]; then
	for m in d1 d2; do
		run "cat /mnt/$m/dirty.txt"
		expect '^dirty-cut$' "dirty.txt after GoOS recovery replay on $m"
		run "echo recovered > /mnt/$m/recovered.txt"
		ok "write recovered.txt on $m"
		run "cat /mnt/$m/recovered.txt"
		expect '^recovered$' "recovered.txt readback on $m"
	done
fi
if [ "$stage" = remount ]; then
	for m in d1 d2; do
		run "cat /mnt/$m/recovered.txt"
		expect '^recovered$' "recovered.txt after separate clean remount on $m"
		run "echo clean-remount > /mnt/$m/remount.txt"
		ok "write remount.txt on $m"
		run "cat /mnt/$m/remount.txt"
		expect '^clean-remount$' "remount.txt readback on $m"
	done
fi
run 'sync'
ok 'sync before unmount'
for m in d1 d2; do
	run "umount /mnt/$m"
	expect '^VOLUME_UNMOUNT_OK$' "clean unmount of $m"
	refuse '^umount:' "umount $m reported no error"
done
kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-sparse-diff "$work/disk.img" "$out/d1.img"
go run ./tools/diskcompose -extract goos-sparse-diffg "$work/disk.img" "$out/d2.img"
printf 'PASS ext4-sparse-super2-reverify %s (GoOS handoff and clean unmount)\n' "$stage"
