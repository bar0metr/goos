#!/bin/sh
# M7 xattr gate: boots the installed system with two writable ext4
# partitions built from the pinned fixtures. xattr-mixed carries inode-body
# and external attributes, empty/binary/large values, privileged namespaces
# and an unknown-valid gnu.* entry; xattr-shared has a Linux-created shared
# xattr block (refcount 2). The guest runs native xattr CLI scenarios and
# abi-probe xattr as a Linux process, then unmounts cleanly. The extracted
# partitions are checked independently by pinned debugfs and e2fsck -fn.
set -eu
iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64; do
	command -v "$tool" >/dev/null || { printf 'ext4-xattr: missing %s\n' "$tool" >&2; exit 2; }
done
[ -r "$iso" ] && [ -r "$firmware" ] || { echo 'ext4-xattr: ISO or firmware not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'ext4-xattr.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/ext4-xattr.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'
mkdir -p build/logs "$out"
rm -f "$log" "$out"/*.img
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-ext4-xattr.XXXXXX")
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

# Prove independently that the committed Linux-created shared block really
# has refcount 2 before GoOS touches it.
tools/ext4fixture/check-xattr-fixture.sh >&2

printf 'system.mount.1 text ext4 name:goos-xa /mnt/w rw\nsystem.mount.2 text ext4 name:goos-xas /mnt/s rw\n' >"$work/config"
go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$work/config:/state/config" "$work/system.img" >/dev/null
go run ./tools/diskcompose \
	-part "goos-system:data:$work/system.img" \
	-part goos-xa:linux:userspace/ext4/testdata/xattr-mixed.img.gz \
	-part goos-xas:linux:userspace/ext4/testdata/xattr-shared.img.gz \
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
expect '/mnt/w.*ext4.*rw' 'writable xattr-mixed volume at /mnt/w'
expect '/mnt/s.*ext4.*rw' 'writable xattr-shared volume at /mnt/s'

# --- initial fixture observable through the native xattr command
run 'xattr list /mnt/w/mixed; echo'
expect 'user.inline' 'mixed fixture lists user.inline'
expect 'user.large' 'mixed fixture lists user.large'
expect 'trusted.trusted1' 'native xattr-admin lists trusted namespace'
expect 'security.goostest' 'native xattr-admin lists security namespace'
expect 'system.goostest' 'native xattr-admin lists system namespace'
expect 'system.posix_acl_access' 'native xattr-admin lists ACL entry'
refuse 'gnu.unknown' 'unknown-valid prefix is hidden from list'
refuse 'user.missing' 'absent attribute is not listed'
run 'xattr list /mnt/w/plain; echo'
ok 'list of attribute-free file'
refuse '^user\.' 'plain file lists no attributes'

run 'xattr get -e user.inline /mnt/w/mixed'
expect '^616c706861$' 'user.inline value'
run 'xattr get -e user.binary /mnt/w/mixed'
expect '^0001027f80feff10203040$' 'binary value with NUL and high bytes survives'
run 'xattr get -e user.large /mnt/w/mixed'
expect '^4c4c4c4c' 'large value is read back'
run 'xattr get -e user.empty /mnt/w/mixed'
ok 'empty value get succeeds'
run 'xattr get -e trusted.trusted1 /mnt/w/mixed'
expect '^747275737465642d76616c7565$' 'trusted value'
run 'xattr get -e security.goostest /mnt/w/mixed'
expect '^73656375726974792d76616c7565$' 'security value'
run 'xattr get -e system.goostest /mnt/w/mixed'
expect '^73797374656d2d76616c7565$' 'system value'
run 'xattr get -e user.dir /mnt/w/dir'
expect '^6469722d76616c7565$' 'directory attribute'
run 'xattr get -e user.external /mnt/w/external'
expect '^45454545' 'external-only large value'

# --- symlink follow and no-follow forms
run 'xattr get -e user.target /mnt/w/sym'
expect '^7461726765742d76616c7565$' 'path get follows the symlink to its target'
run 'xattr get -e user.target /mnt/w/symlink-target'
expect '^7461726765742d76616c7565$' 'target has the attribute directly'
run 'xattr get -h user.target /mnt/w/sym'
expect '^xattr: /mnt/w/sym: no such attribute$' 'no-follow get reads the link itself'
fails 'no-follow get on symlink fails'
run 'xattr list -h /mnt/w/sym; echo'
ok 'no-follow list of symlink succeeds'
refuse 'user.target' 'no-follow list omits target attributes'

# --- invalid names, flags and missing attributes
run 'xattr get -e user. /mnt/w/mixed'
expect '^xattr: /mnt/w/mixed: invalid path or argument$' 'empty suffix is malformed'
fails 'empty suffix fails'
run 'xattr get -e bogus.x /mnt/w/mixed'
expect '^xattr: /mnt/w/mixed: operation not supported$' 'unknown namespace is refused'
fails 'unknown namespace fails'
run 'xattr set -c -r user.conflict x /mnt/w/mixed'
expect '^usage: xattr ' 'conflicting create/replace flags are a usage error'
fails 'conflicting flags fail'
run 'xattr get -e user.conflict /mnt/w/mixed'
expect '^xattr: /mnt/w/mixed: no such attribute$' 'conflicting flags created nothing'
fails 'missing attribute after refused set'

# --- create/replace, empty removal, hex value
run 'xattr set -c user.created created /mnt/w/mixed'
ok 'create a new attribute'
run 'xattr get -e user.created /mnt/w/mixed'
expect '^63726561746564$' 'created value'
run 'xattr set -c user.created again /mnt/w/mixed'
expect '^xattr: /mnt/w/mixed: already exists$' 'create on existing attribute is EEXIST'
fails 'create existing fails'
run 'xattr get -e user.created /mnt/w/mixed'
expect '^63726561746564$' 'failed create left the value unchanged'
run 'xattr set -r user.created replaced /mnt/w/mixed'
ok 'replace an existing attribute'
run 'xattr get -e user.created /mnt/w/mixed'
expect '^7265706c61636564$' 'replaced value'
run 'xattr set -r user.missing x /mnt/w/mixed'
expect '^xattr: /mnt/w/mixed: no such attribute$' 'replace missing attribute is ENOATTR'
fails 'replace missing fails'
run 'xattr set -e user.hex 00ff10 /mnt/w/mixed'
ok 'set binary value from hex'
run 'xattr get -e user.hex /mnt/w/mixed'
expect '^00ff10$' 'binary hex value round-trips'
run 'xattr remove user.empty /mnt/w/mixed'
ok 'remove the empty-value attribute'
run 'xattr get -e user.empty /mnt/w/mixed'
expect '^xattr: /mnt/w/mixed: no such attribute$' 'removed attribute is missing'
fails 'get removed attribute fails'
run 'xattr remove user.missing /mnt/w/mixed'
expect '^xattr: /mnt/w/mixed: no such attribute$' 'remove missing attribute fails'
fails 'remove missing fails'

# --- privileged mutation through the local xattr-admin command
run 'xattr set trusted.added trustedv /mnt/w/mixed'
ok 'native xattr-admin may add a trusted attribute'
run 'xattr get -e trusted.added /mnt/w/mixed'
expect '^7472757374656476$' 'trusted added value'

# --- plain file lifecycle, directory and external-to-inline migration
run 'xattr set user.a v /mnt/w/plain'
ok 'set on plain file'
run 'xattr get -e user.a /mnt/w/plain'
expect '^76$' 'plain file value'
run 'xattr remove user.a /mnt/w/plain'
ok 'remove on plain file'
run 'xattr list /mnt/w/plain; echo'
ok 'plain file list after remove'
refuse '^user\.' 'plain file has no attributes again'
run 'xattr set user.added added /mnt/w/dir'
ok 'set attribute on directory'
run 'xattr remove user.external /mnt/w/external'
ok 'remove the only external attribute'
run 'xattr get -e user.external /mnt/w/external'
expect '^xattr: /mnt/w/external: no such attribute$' 'external attribute gone'
fails 'get removed external attribute fails'
run 'xattr set user.small s /mnt/w/external'
ok 'set an inline attribute after freeing the block'
run 'xattr get -e user.small /mnt/w/external'
expect '^73$' 'inline replacement value'

# --- protected system path refuses mutation even with xattr-admin
run 'xattr set user.bad v /system/bin/uname'
expect '^xattr: /system/bin/uname: read-only filesystem$' 'protected path refuses xattr mutation'
fails 'protected path mutation fails'

# --- Linux process without xattr-admin, syscall families, live fd, symlink
run '/system/linux/abi-probe xattr /mnt/w/xattr-linux'
expect '^xattr ok$' 'Linux abi-probe xattr scenario'
ok 'Linux abi-probe xattr passes'

# --- Linux-created shared xattr block: precondition, COW, peer, final free
run 'xattr list /mnt/s/share-a; echo'
expect 'user.shared' 'share-a lists user.shared'
expect 'user.shared2' 'share-a lists user.shared2'
run 'xattr get -e user.shared2 /mnt/s/share-a'
expect '^7368617265642d74776f$' 'share-a shared-two value'
run 'xattr get -e user.shared2 /mnt/s/share-b'
expect '^7368617265642d74776f$' 'share-b shared-two value'
# The 30-byte value does not fit the remaining inode body beside
# user.shared2, so the external block's entries change and the shared block
# must be copied rather than edited in place.
run 'xattr set user.extra cow-extra-0123456789abcdefghij /mnt/s/share-a'
ok 'adding an external attribute to share-a COWs the shared block'
run 'xattr get -e user.extra /mnt/s/share-a'
expect '^636f772d65787472612d303132333435363738396162636465666768696a$' 'share-a private added value'
run 'xattr get -e user.shared2 /mnt/s/share-b'
expect '^7368617265642d74776f$' 'share-b peer value survives share-a COW'
run 'xattr remove user.extra /mnt/s/share-a'
ok 'remove share-a extra attribute'
run 'xattr remove user.shared2 /mnt/s/share-a'
ok 'remove share-a shared2'
run 'xattr remove user.shared /mnt/s/share-a'
ok 'remove share-a shared'
run 'xattr list /mnt/s/share-a; echo'
ok 'share-a list after removing all attributes'
refuse '^user\.' 'share-a has no attributes'
run 'xattr get -e user.shared2 /mnt/s/share-b'
expect '^7368617265642d74776f$' 'share-b peer value survives share-a release'
run 'xattr remove user.shared2 /mnt/s/share-b'
ok 'remove share-b shared2'
run 'xattr remove user.shared /mnt/s/share-b'
ok 'remove share-b shared'
run 'xattr list /mnt/s/share-b; echo'
ok 'share-b list after removing all attributes'
refuse '^user\.' 'share-b has no attributes'

# --- clean unmount, read-only remount refusals and extraction
run 'sync'
ok 'sync before unmount'
run 'umount /mnt/w'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of xattr-mixed'
refuse '^umount:' 'umount xattr-mixed reported no error'
run 'umount /mnt/s'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount of xattr-shared'
refuse '^umount:' 'umount xattr-shared reported no error'
run 'mount'
refuse '/mnt/w.*ext4' 'xattr-mixed no longer mounted'
refuse '/mnt/s.*ext4' 'xattr-shared no longer mounted'

# A read-only mount still serves reads and refuses mutations as EROFS.
run 'mount -t ext4 name:goos-xa /mnt/w'
refuse '^mount:' 'read-only remount of xattr-mixed'
run 'mount'
expect '/mnt/w.*ext4.*ro' 'read-only mount mode after remount'
run 'xattr get -e user.inline /mnt/w/mixed'
expect '^616c706861$' 'read-only mount serves attribute values'
run 'xattr set user.ro x /mnt/w/mixed'
expect '^xattr: /mnt/w/mixed: read-only filesystem$' 'read-only mount refuses xattr mutation'
fails 'xattr set on read-only mount fails'
run 'umount /mnt/w'
expect '^VOLUME_UNMOUNT_OK$' 'clean unmount after read-only check'
refuse '^umount:' 'umount after read-only check reported no error'

kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-xa "$work/disk.img" "$out/mixed.img"
go run ./tools/diskcompose -extract goos-xas "$work/disk.img" "$out/shared.img"
printf 'PASS ext4-xattr (native and Linux xattr, shared COW/free, clean unmount)\n'
