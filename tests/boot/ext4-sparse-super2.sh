#!/bin/sh
# M8c GoOS gate: boots six sparse_super2 fixtures (CRC32C and GDT_CSUM-only)
# in two QEMU phases because the configuration schema has four additional
# volume slots and cannot pre-mount all six at once:
#   phase1  s2/s2g       existing sparse-super2 / sparse-super2-gdt, slots [1,7]
#           diff/diffg   sparse2-two-diff / -gdt, explicit backup group 10
#                        outside the classic sparse set, terminal partial backup
#   phase2  zero/zerog   sparse2-zero / -gdt, no backup groups ([0,0]), lazy
#                        groups and partial last group
# Each phase exercises create/write/rename/truncate/unlink/sync, Linux
# abi-probe, clean unmount, read-only remount/refusal and extracts its
# partitions for pinned e2fsprogs/debugfs checks.
# QEMU launches: exactly two (phase1 and phase2), each with at most four
# concurrent mounts. usage: ext4-sparse-super2.sh ISO OVMF OUT
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do
	command -v "$tool" >/dev/null || { printf 'ext4-sparse-super2: missing %s\n' "$tool" >&2; exit 2; }
done
[ -r "$iso" ] && [ -r "$firmware" ] || { echo 'ext4-sparse-super2: ISO or firmware not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'ext4-sparse-super2.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$out"/*.img "$out/guest-phase1.log" "$out/guest-phase2.log"
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-ext4-sparse-super2.XXXXXX")
pid=
log=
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

tools/ext4fixture/check-sparse-super2-fixture.sh >&2

# start_phase PHASE "mounts": one GoOS boot, at most four configured mounts,
# full mutation/abi-probe/unmount/read-only cycle and image extraction.
start_phase() {
	phase=$1
	mounts=$2
	log=build/logs/ext4-sparse-super2-$phase.log
	disk=$work/disk-$phase.img
	system=$work/system-$phase.img
	config=$work/config-$phase
	rm -f "$log" "$disk" "$system"
	: >"$config"
	slot=0
	for m in $mounts; do
		slot=$((slot + 1))
		printf 'system.mount.%d text ext4 name:goos-sparse-%s /mnt/%s rw\n' "$slot" "$m" "$m" >>"$config"
	done
	go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$config:/state/config" "$system" >/dev/null
	case "$phase" in
	phase1)
		go run ./tools/diskcompose \
			-part "goos-system:data:$system" \
			-part goos-sparse-s2:linux:userspace/ext4/testdata/sparse-super2.img.gz \
			-part goos-sparse-s2g:linux:userspace/ext4/testdata/sparse-super2-gdt.img.gz \
			-part goos-sparse-diff:linux:userspace/ext4/testdata/sparse2-two-diff.img.gz \
			-part goos-sparse-diffg:linux:userspace/ext4/testdata/sparse2-two-diff-gdt.img.gz \
			"$disk"
		;;
	phase2)
		go run ./tools/diskcompose \
			-part "goos-system:data:$system" \
			-part goos-sparse-zero:linux:userspace/ext4/testdata/sparse2-zero.img.gz \
			-part goos-sparse-zerog:linux:userspace/ext4/testdata/sparse2-zero-gdt.img.gz \
			"$disk"
		;;
	*) echo "ext4-sparse-super2: unknown phase $phase" >&2; exit 2 ;;
	esac
	rm -f "$system"
	fifo=$work/in-$phase
	rm -f "$fifo"
	mkfifo "$fifo"
	ready_token=0
	echo "ext4-sparse-super2: $phase boot/mounts: $mounts (log $log)" >&2
	qemu-system-x86_64 -machine q35 -m "$memory" -smp "cpus=$smp,sockets=1,cores=$smp,threads=1" -accel tcg,thread=multi \
		-drive "if=pflash,format=raw,readonly=on,file=$firmware" \
		-drive "if=none,id=goosdisk,format=raw,file=$disk" \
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
	for m in $mounts; do
		expect "/mnt/$m.*ext4.*rw" "writable $m volume"
	done
	for m in $mounts; do
		run "cat /mnt/$m/keep.txt"
		expect '^control sentinel$' "keep.txt on $m"
		run "cat /mnt/$m/dir/child.txt"
		expect '^control child$' "dir/child.txt on $m"
		run "mkdir /mnt/$m/qa-dir"
		ok "mkdir qa-dir on $m"
		run "echo sparse2-goos > /mnt/$m/qa-dir/child.txt"
		ok "write qa-dir/child.txt on $m"
		run "cat /mnt/$m/qa-dir/child.txt"
		expect '^sparse2-goos$' "readback qa-dir/child.txt on $m"
		run "mv /mnt/$m/qa-dir/child.txt /mnt/$m/qa-dir/renamed.txt"
		ok "rename qa-dir/child.txt on $m"
		run "cat /mnt/$m/qa-dir/renamed.txt"
		expect '^sparse2-goos$' "readback renamed.txt on $m"
		run "echo long-sparse2-payload > /mnt/$m/truncated.txt"
		ok "write long truncated.txt on $m"
		run "echo tiny > /mnt/$m/truncated.txt"
		ok "truncate by overwrite on $m"
		run "cat /mnt/$m/truncated.txt"
		expect '^tiny$' "readback truncated.txt on $m"
		run "echo remove-me > /mnt/$m/unlinked.txt"
		ok "write unlinked.txt on $m"
		run "rm /mnt/$m/unlinked.txt"
		ok "unlink unlinked.txt on $m"
		run "ls /mnt/$m"
		refuse 'unlinked.txt' "unlinked.txt absent on $m"
	done
	for m in $mounts; do
		run "/system/linux/abi-probe ext4-rw /mnt/$m"
		expect '^ext4 rw ok$' "Linux abi-probe on $m"
		ok "Linux abi-probe on $m"
	done
	run 'sync'
	ok 'sync before unmount'
	for m in $mounts; do
		run "umount /mnt/$m"
		expect '^VOLUME_UNMOUNT_OK$' "clean unmount of $m"
		refuse '^umount:' "umount $m reported no error"
	done
	run 'mount'
	for m in $mounts; do
		refuse "/mnt/$m.*ext4" "$m no longer mounted"
	done
	for m in $mounts; do
		run "mount -t ext4 name:goos-sparse-$m /mnt/$m"
		refuse '^mount:' "read-only remount of $m"
		run 'mount'
		expect "/mnt/$m.*ext4.*ro" "read-only $m mount"
		run "cat /mnt/$m/qa-dir/renamed.txt"
		expect '^sparse2-goos$' "read-only mount serves sparse_super2 file on $m"
		run "rm /mnt/$m/qa-dir/renamed.txt"
		expect 'read-only filesystem' "read-only sparse_super2 mount refuses mutation on $m"
		run "umount /mnt/$m"
		expect '^VOLUME_UNMOUNT_OK$' "clean unmount after read-only check on $m"
	done
	kill "$pid"
	wait "$pid" 2>/dev/null || true
	pid=
	exec 3>&- 2>/dev/null || true
	for m in $mounts; do
		go run ./tools/diskcompose -extract "goos-sparse-$m" "$disk" "$out/$m.img"
	done
	cp "$log" "$out/guest-$phase.log"
	printf 'PASS ext4-sparse-super2 %s (GoOS sparse_super2 mutations, abi-probe, read-only checks, clean unmount, images extracted)\n' "$phase"
}

start_phase phase1 "s2 s2g diff diffg"
start_phase phase2 "zero zerog"
printf 'PASS ext4-sparse-super2 (two GoOS boots: existing CRC32C/GDT, explicit diff backup, zero-backup lazy controls; all six images extracted)\n'
