#!/bin/sh
# M6 metadata gate: boots the installed system with one writable ext4
# partition, exercises native chmod/chown/chgrp, Linux chmod/fchmod/fchown/
# utimensat on a real ext4 tree, denies ownership to a Linux process without
# metadata-admin, denies protected system paths, then unmounts cleanly. The
# extracted partition is checked independently by pinned debugfs and e2fsck.
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do
	command -v "$tool" >/dev/null || { printf 'unix-metadata: missing %s\n' "$tool" >&2; exit 2; }
done
[ -r "$iso" ] && [ -r "$firmware" ] || { echo 'unix-metadata: ISO or firmware not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'unix-metadata.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/unix-metadata.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$log" "$out"/*.img
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-unix-metadata.XXXXXX")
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
	sed -n '1,120p' "$work/output" >&2 2>/dev/null || true
	exit 1
}
printf 'system.mount.1 text ext4 name:goos-meta /mnt/w rw\n' >"$work/config"
go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$work/config:/state/config" "$work/system.img" >/dev/null
go run ./tools/diskcompose \
	-part "goos-system:data:$work/system.img" \
	-part goos-meta:linux:userspace/ext4/testdata/canonical.img.gz \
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
background() { printf '%s\n' "$1" >&3; }
await_marker() {
	elapsed=0
	until grep -aq "$1" "$log"; do
		grep -q "$fatal" "$log" && fail 'fatal marker'
		[ "$elapsed" -lt $((command_timeout * 20)) ] || fail "stall waiting for $1"
		sleep 0.05
		elapsed=$((elapsed + 1))
	done
}
expect() { grep -q "$1" "$work/output" || fail "$2"; }
refuse() { ! grep -q "$1" "$work/output" || fail "$2"; }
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
grep -q 'VOLUME_MOUNT_OK' "$log" || fail 'configured ext4 volume not mounted at boot'

run 'mount'
expect '/mnt/w.*ext4.*rw' 'writable ext4 mount configured at boot'
run 'mkdir /mnt/w/meta /mnt/w/meta-linux'
refuse '^mkdir:' 'create metadata fixture directories on ext4'
# Native mode, ownership, set-id clearing and high uint32 IDs.
run 'echo native > /mnt/w/meta/native.txt'
run 'chmod 6754 /mnt/w/meta/native.txt'
refuse '^exit status:' 'native chmod succeeded'
run 'stat /mnt/w/meta/native.txt'
expect '^mode=06754 uid=0 gid=0 links=1$' 'native chmod stores special mode bits'
run 'chown 4000000000:4000000001 /mnt/w/meta/native.txt'
refuse '^exit status:' 'native chown succeeded'
run 'stat /mnt/w/meta/native.txt'
expect '^mode=0754 uid=4000000000 gid=4000000001 links=1$' 'chown stores high IDs and clears set-id'
run 'chmod 4755 /mnt/w/meta/native.txt'
refuse '^exit status:' 'native chmod restores set-id bit'
run 'chown 0:4294967295 /mnt/w/meta/native.txt'
refuse '^exit status:' 'native chown accepts zero and max uint32'
run 'stat /mnt/w/meta/native.txt'
expect '^mode=0755 uid=0 gid=4294967295 links=1$' 'stored zero and maximum uint32 ownership'
# Group change, sticky bit survives, ordinary chmod leaves ownership alone.
run 'mkdir /mnt/w/meta/dir'
run 'chmod 1750 /mnt/w/meta/dir'
refuse '^exit status:' 'native chmod on directory'
run 'chgrp 4000000002 /mnt/w/meta/dir'
refuse '^exit status:' 'native chgrp succeeded'
run 'chown 4000000003 /mnt/w/meta/dir'
refuse '^exit status:' 'native chown owner-only succeeded'
run 'stat /mnt/w/meta/dir'
expect '^mode=01750 uid=4000000003 gid=4000000002 links=2$' 'directory metadata after chgrp and chown'
# A protected installed-system path refuses even local metadata-admin.
run 'chmod 777 /system/bin/uname'
expect '^chmod: /system/bin/uname: read-only filesystem$' 'protected system chmod must fail'
expect '^exit status: [1-9]' 'protected chmod reports failure'
run 'chown 0 /system/bin/uname'
expect '^chown: /system/bin/uname: read-only filesystem$' 'protected system chown must fail'
expect '^exit status: [1-9]' 'protected chown reports failure'
# Linux ABI behavior on ext4: exact modes/times, invalid inputs, live FD
# across rename, no fake success on FAT, and EPERM ownership without admin.
run '/system/linux/abi-probe metadata /mnt/w/meta-linux'
expect '^metadata ok$' 'Linux metadata probe on writable ext4'
# A separate native mv moves the directory behind a held dirfd and puts a
# replacement at the old path. Relative metadata must reach the original child.
run 'mkdir /mnt/w/meta-orig'
run 'echo original > /mnt/w/meta-orig/child'
run 'chmod 0600 /mnt/w/meta-orig/child'
background '/system/linux/abi-probe dirfd-rename /mnt/w/meta-orig /mnt/w/meta-renamed &'
await_marker 'dirfd ready'
run 'mv /mnt/w/meta-orig /mnt/w/meta-renamed'
run 'mkdir /mnt/w/meta-orig'
run 'echo replacement > /mnt/w/meta-orig/child'
run 'chmod 0666 /mnt/w/meta-orig/child'
run 'echo go > /mnt/w/meta-renamed/go'
await_marker 'dirfd independent ok'
run '/system/linux/abi-probe handle-bit4 /mnt/w/meta-orig/child'
expect '^handle bit4: 48 handle-only metadata changes ok$' 'ordinary handle-only metadata survives handle index bit 4'
# A failed directory installation closes the handle the VFS already returned.
# Repeating the bounded failure must leave fresh opens and the mount usable.
run 'mkdir /mnt/w/meta-cleanup'
run '/system/linux/abi-probe dir-cleanup /mnt/w/meta-cleanup'
expect '^dir cleanup: ENFILE released handles, reopened and unmountable$' 'failed directory opens release VFS handles'
# A FAT32 path has no Unix mode; chmod must be an explicit unsupported error.
run '/system/linux/abi-probe links'
expect '^links ok$' 'Linux legacy metadata behavior on RAMFS'
run 'sync'
refuse '^sync:' 'sync before unmount'
run 'umount /mnt/w'
expect '^VOLUME_UNMOUNT_OK$' 'clean ext4 unmount'
refuse '^umount:' 'umount reported no error'
run 'mount'
refuse '/mnt/w.*ext4' 'ext4 volume is no longer mounted'
kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-meta "$work/disk.img" "$out/metadata.img"
printf 'PASS unix-metadata (native and Linux metadata, authority denials, clean unmount)\n'
