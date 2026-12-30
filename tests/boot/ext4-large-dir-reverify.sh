#!/bin/sh
# GoOS handoff for M8d large_dir.
# usage: ext4-large-dir-reverify.sh ISO OVMF OUT STAGE IMAGE
# STAGE: goos1, goos2, dirty (leave mounted and kill), recover.
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
stage=${4:?goos1, goos2, dirty or recover required}
image=${5:?large-dir image required}
case "$stage" in goos1|goos2|dirty|recover) ;; *) echo "ext4-large-dir-reverify: unknown stage $stage" >&2; exit 2 ;; esac
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do command -v "$tool" >/dev/null || { echo "missing $tool" >&2; exit 2; }; done
[ -r "$iso" ] && [ -r "$firmware" ] && [ -r "$image" ] || { echo 'ext4-large-dir-reverify: input not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'ext4-large-dir-reverify.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/ext4-large-dir-reverify.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$out"/*.img
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-ext4-large-dir-reverify.XXXXXX")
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
expect '/mnt/d.*ext4.*rw' 'writable large-dir volume'
run 'cat /mnt/d/qatree/n0000000'
ok 'deep sentinel survives in every stage'
run 'cat /mnt/d/qatree/linux1.txt'
expect '^created by linux1$' 'linux1 deep file'
run 'cat /mnt/d/qatree/linux-dir/child.txt'
expect '^linux child$' 'linux deep directory child'
if [ "$stage" = goos1 ]; then
	run 'echo "created by goos1" > /mnt/d/qatree/goos1.txt'
	ok 'write goos1 deep file'
	run 'mkdir /mnt/d/qatree/goos-dir'
	ok 'mkdir goos-dir in deep tree'
	run 'echo "goos1 child" > /mnt/d/qatree/goos-dir/child.txt'
	ok 'write goos-dir child deep'
fi
if [ "$stage" = goos2 ] || [ "$stage" = dirty ] || [ "$stage" = recover ]; then
	run 'cat /mnt/d/qatree/goos1.txt'
	expect '^created by goos1$' 'goos1.txt survives'
	run 'cat /mnt/d/qatree/goos-dir/child.txt'
	expect '^goos1 child$' 'goos-dir child survives'
	run 'cat /mnt/d/qatree/linux2.txt'
	expect '^created by linux2$' 'linux2 deep file'
fi
if [ "$stage" = goos2 ]; then
	run 'echo "created by goos2" > /mnt/d/qatree/goos2.txt'
	ok 'write goos2 deep file'
fi
if [ "$stage" = dirty ]; then
	run 'echo dirty-cut > /mnt/d/qatree/dirty.txt'
	ok 'write dirty.txt in deep tree'
	run 'sync'
	ok 'sync before dirty cut'
	kill "$pid"
	wait "$pid" 2>/dev/null || true
	pid=
	go run ./tools/diskcompose -extract goos-large-dir "$work/disk.img" "$out/large-dir.img"
	printf 'PASS ext4-large-dir-reverify dirty (GoOS killed with mounted deep large_dir tree; raw image extracted)\n'
	exit 0
fi
if [ "$stage" = recover ]; then
	run 'cat /mnt/d/qatree/dirty.txt'
	expect '^dirty-cut$' 'dirty.txt replayed in deep tree'
	run 'echo recovered > /mnt/d/qatree/recovered.txt'
	ok 'write recovered.txt in deep tree'
fi
run 'sync'
ok 'sync before unmount'
run 'umount /mnt/d'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of large-dir volume'
refuse '^umount:' 'umount large-dir reported no error'
kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-large-dir "$work/disk.img" "$out/large-dir.img"
printf 'PASS ext4-large-dir-reverify %s (GoOS handoff and clean unmount)\n' "$stage"
