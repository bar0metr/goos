#!/bin/sh
# X08 second GoOS boot: mounts the images Linux modified, verifies the exact
# Linux changes through the native xattr command, makes one more native
# mutation plus a shared-block COW, then unmounts cleanly and extracts both
# partitions for the pinned debugfs/e2fsck checker.
# usage: tests/boot/ext4-xattr-reverify.sh ISO OVMF OUT MIXED.img SHARED.img
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
mixed=${4:?Linux-modified mixed.img required}
shared=${5:?Linux-modified shared.img required}
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do
	command -v "$tool" >/dev/null || { printf 'ext4-xattr-reverify: missing %s\n' "$tool" >&2; exit 2; }
done
[ -r "$iso" ] && [ -r "$firmware" ] && [ -r "$mixed" ] && [ -r "$shared" ] ||
	{ echo 'ext4-xattr-reverify: ISO, firmware or images not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'ext4-xattr-reverify.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/ext4-xattr-reverify.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$log" "$out"/*.img
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-ext4-xattr-reverify.XXXXXX")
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
printf 'system.mount.1 text ext4 name:goos-xa /mnt/w rw\nsystem.mount.2 text ext4 name:goos-xas /mnt/s rw\n' >"$work/config"
go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$work/config:/state/config" "$work/system.img" >/dev/null
go run ./tools/diskcompose \
	-part "goos-system:data:$work/system.img" \
	-part "goos-xa:linux:$mixed" \
	-part "goos-xas:linux:$shared" \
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
fails() { expect '^exit status: [1-9]' "$1"; }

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
expect '/mnt/w.*ext4.*rw' 'writable Linux-modified mixed volume'
expect '/mnt/s.*ext4.*rw' 'writable Linux-modified shared volume'

# Mixed: exact Linux changes (linux-created, linux-replaced, user.hex gone)
# and the GoOS-written state around them.
run 'xattr list /mnt/w/mixed; echo'
expect 'user.linux' 'Linux-created attr listed by GoOS'
expect 'user.created' 'replaced attr listed by GoOS'
expect 'user.inline' 'original inline attr still listed'
expect 'trusted.added' 'GoOS native trusted attr still listed'
refuse 'user.hex' 'Linux-removed user.hex is gone'
run 'xattr get -e user.linux /mnt/w/mixed'
expect '^6c696e75782d63726561746564$' 'GoOS reads Linux-created value'
run 'xattr get -e user.created /mnt/w/mixed'
expect '^6c696e75782d7265706c61636564$' 'GoOS reads Linux-replaced value'
run 'xattr get -e user.inline /mnt/w/mixed'
expect '^616c706861$' 'GoOS original inline value preserved through Linux'
run 'xattr get -e trusted.added /mnt/w/mixed'
expect '^7472757374656476$' 'GoOS native trusted attr survives Linux'
run 'xattr get -e user.hex /mnt/w/mixed'
expect '^xattr: /mnt/w/mixed: no such attribute$' 'Linux-removed attr is missing'
fails 'get Linux-removed attr fails'
run 'xattr get -e user.small /mnt/w/external'
expect '^73$' 'GoOS inline migration survived Linux'
run 'xattr get -e user.dir /mnt/w/dir'
expect '^6469722d76616c7565$' 'GoOS directory attr survives Linux'

# Shared: Linux recreated identical user.* attributes on both files. GoOS
# reads them and COWs the external block on share-a.
run 'xattr list /mnt/s/share-a; echo'
expect 'user.shared' 'share-a lists Linux user.shared'
expect 'user.shared2' 'share-a lists Linux user.shared2'
run 'xattr list /mnt/s/share-b; echo'
expect 'user.shared' 'share-b lists Linux user.shared'
expect 'user.shared2' 'share-b lists Linux user.shared2'
run 'xattr get -e user.shared2 /mnt/s/share-a'
expect '^7368617265642d74776f$' 'share-a reads Linux shared-two'
run 'xattr get -e user.shared2 /mnt/s/share-b'
expect '^7368617265642d74776f$' 'share-b reads Linux shared-two'
run 'xattr get -e user.shared /mnt/s/share-a'
expect '^5353535353535353' 'share-a reads Linux 700 S value'
run 'xattr get -e user.shared /mnt/s/share-b'
expect '^5353535353535353' 'share-b reads Linux 700 S value'
run 'xattr set user.extra cow-extra-0123456789abcdefghij /mnt/s/share-a'
ok 'GoOS COW on Linux-created shared block'
run 'xattr get -e user.extra /mnt/s/share-a'
expect '^636f772d65787472612d303132333435363738396162636465666768696a$' 'share-a private added value'
run 'xattr get -e user.shared2 /mnt/s/share-b'
expect '^7368617265642d74776f$' 'share-b peer survives GoOS COW'

# One more native mutation on mixed for the final handoff.
run 'xattr set user.goos2 goos2 /mnt/w/mixed'
ok 'second GoOS mutation on mixed'
run 'xattr get -e user.goos2 /mnt/w/mixed'
expect '^676f6f7332$' 'second GoOS mutation value'

run 'sync'
ok 'sync before unmount'
run 'umount /mnt/w'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of mixed after second GoOS boot'
refuse '^umount:' 'umount mixed reported no error'
run 'umount /mnt/s'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of shared after second GoOS boot'
refuse '^umount:' 'umount shared reported no error'
run 'mount'
refuse '/mnt/w.*ext4' 'mixed no longer mounted'
refuse '/mnt/s.*ext4' 'shared no longer mounted'
kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-xa "$work/disk.img" "$out/mixed.img"
go run ./tools/diskcompose -extract goos-xas "$work/disk.img" "$out/shared.img"
printf 'PASS ext4-xattr-reverify (GoOS reads Linux changes, COW, clean unmount)\n'
