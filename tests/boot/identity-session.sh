#!/bin/sh
# Identity/session/creation gate: boots one guest with the installed FAT32
# system and one Linux-built ext4 partition, provisions an account with a high
# UID and GID, admits it over SSH, creates a directory and a file on the ext4
# volume through the account shell, and verifies the stored UID/GID both in
# the guest (a Linux stat) and on the host (debugfs) after the volume is
# extracted. Identity is data, never authority: the gate also proves a UID-0
# denial at admission.
set -eu

iso=${1:?ISO path required}
firmware=${2:?OVMF path required}
out=${3:?output directory required}
memory=${MEMORY:-512M}
smp=${SMP:-1}
command_timeout=${COMMAND_TIMEOUT:-60}
for tool in go qemu-system-x86_64 ssh ssh-keygen sftp docker; do
	command -v "$tool" >/dev/null || { printf 'identity-session: missing %s\n' "$tool" >&2; exit 2; }
done
[ -r "$iso" ] && [ -r "$firmware" ] || { echo 'identity-session: ISO or firmware not readable' >&2; exit 2; }
read -r _hz _diag validation _opt variant <build/config/build
[ "$validation" = 1 ] || { echo 'identity-session.sh needs a VALIDATION=1 build' >&2; exit 2; }
tree=build/variants/$variant/system
log=build/logs/identity-session.log
fatal='PANIC\|OUT_OF_MEMORY\|exec: no reply\|INIT_EXEC_.*FAILED\|VFS_.*FAILED\|BLOCK_.*FAILED'

mkdir -p build/logs "$out"
rm -f "$log" "$out"/*.img
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-identity-session.XXXXXX")
fifo=$work/in
mkfifo "$fifo"
pid=
held_ssh=

cleanup() {
	if [ -n "$held_ssh" ]; then
		kill "$held_ssh" 2>/dev/null || true
		wait "$held_ssh" 2>/dev/null || true
	fi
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
	sed -n '1,80p' "$work/output" >&2 2>/dev/null || true
	exit 1
}

printf 'system.mount.1 text ext4 name:goos-rw /mnt/w rw\n' >"$work/config"
go run ./tools/mkfat32 -new -size auto -tree "$tree" -put "$work/config:/state/config" "$work/system.img" >/dev/null
# A per-run copy of the canonical ext4 fixture with the account grant
# directories and the SGID parent /alice/sg (02775, GID 80002), verified with
# debugfs and e2fsck -fn before boot. The committed fixture is never changed.
tools/ext4fixture/prepare-identity-session.sh userspace/ext4/testdata/canonical.img.gz "$work/rw.img.gz" ||
	{ echo 'identity-session.sh: per-run ext4 fixture preparation failed' >&2; exit 1; }
go run ./tools/diskcompose \
	-part "goos-system:data:$work/system.img" \
	-part "goos-rw:linux:$work/rw.img.gz" \
	"$work/disk.img"
rm -f "$work/system.img"

prompts() { grep -c '^goos> ' "$log" 2>/dev/null || true; }

# A prompt redraw is not a command completion. Wait for the shell to
# acknowledge this foreground sequence before sending another command.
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

# The disk is a throwaway copy written in place; the host checks read what the
# guest left on it.
qemu-system-x86_64 -machine q35 -m "$memory" -smp "cpus=$smp,sockets=1,cores=$smp,threads=1" -accel tcg,thread=multi \
	-drive "if=pflash,format=raw,readonly=on,file=$firmware" \
	-drive "if=none,id=goosdisk,format=raw,file=$work/disk.img" \
	-device virtio-blk-pci,drive=goosdisk,disable-modern=on \
	-netdev "user,id=net0,hostfwd=tcp:127.0.0.1:22022-:22" \
	-device virtio-net-pci,netdev=net0,disable-modern=on,mac=52:54:00:12:34:56,addr=0x4 \
	-cdrom "$iso" -display none -serial stdio -no-reboot -no-shutdown <"$fifo" >"$log" 2>&1 &
pid=$!
exec 3>"$fifo"

elapsed=0
until [ "$(prompts)" -ge 1 ] && grep -q 'BLOCK_DRIVER_REPLACED_OK' "$log" && grep -q 'NETD_READY 10\.0\.2\.' "$log"; do
	grep -q "$fatal" "$log" 2>/dev/null && fail 'fatal marker during boot'
	kill -0 "$pid" 2>/dev/null || fail 'guest exited during boot'
	[ "$elapsed" -lt 2400 ] || fail 'boot timeout waiting for shell, storage driver and DHCP'
	sleep 0.1
	elapsed=$((elapsed + 1))
done

# Provision the database and create the account with a high UID (2000) and its
# auto-allocated private group.
run 'user provision'
run 'user add alice'
run 'user uid alice 70000'
run 'user uid alice 0'
expect '^user: invalid$' 'UID 0 assignment refused by identityd'
expect 'exit status: 2' 'UID 0 assignment returns failure'
run 'group add staff'
run 'group gid staff 80000'
run 'user gid alice 80000'
# A distinct supplementary group the Linux credential probe must report.
run 'group add devel'
run 'group gid devel 80002'
run 'user groups alice 80002'
run 'user home alice /home/alice'
run 'user show alice'
expect 'alice 70000 80000 /home/alice' 'account alice with high UID 70000 GID 80000'
# Home provisioning is explicit: create the directory the shell is rooted at.
run 'mkdir /home/alice'
# A second account with a distinct UID, GID, home and key proves admission is
# per-account, not a single shared identity.
run 'group add ops'
run 'group gid ops 80001'
run 'user add bob'
run 'user uid bob 70001'
run 'user gid bob 80001'
run 'user home bob /home/bob'
run 'user show bob'
expect 'bob 70001 80001 /home/bob' 'account bob with UID 70001 GID 80001'
run 'mkdir /home/bob'
# A file bob owns; alice's rooted session must not reach it.
run 'echo bob-secret > /home/bob/secret'

# Generate a disposable Ed25519 client key and authorize it for the account
# directly. The legacy authorized_keys file is deliberately never created:
# the account database is the sole key authority and the listener must start
# and admit accounts without that file.
ssh-keygen -q -t ed25519 -N '' -C identity-session -f "$work/client"
client_pub=$(cat "$work/client.pub")
run "user key add alice \"$client_pub\""
ssh-keygen -q -t ed25519 -N '' -C identity-session-bob -f "$work/bob"
bob_pub=$(cat "$work/bob.pub")
run "user key add bob \"$bob_pub\""
run 'user show alice'
expect 'yes 1' 'authorized key committed'
run 'user show bob'
expect 'yes 1' 'second account key committed'
# An SSH helper used for the admission assertions below.
ssh_as() ( # key user command
	exec ssh -F /dev/null -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
		-o BatchMode=yes -o ConnectTimeout=30 -p 22022 -i "$1" \
		-o KexAlgorithms=curve25519-sha256 -o HostKeyAlgorithms=ssh-ed25519 -o PubkeyAcceptedAlgorithms=ssh-ed25519 \
		"$2"@127.0.0.1 "$3"
)
# A transport failure can arrive after the guest ran a mutating command.
# Report that failure rather than replaying the command.
ssh_ok() { ssh_as "$@" 2>&1; }

run 'config set system.remote.enabled true'
expect '^CONFIG_SET_OK$' 'enable the remote listener'
run 'config set system.remote.port 22'
expect '^CONFIG_SET_OK$' 'configure the guest SSH port'
run 'config set system.remote.sftp-enabled true'
expect '^CONFIG_SET_OK$' 'enable SFTP for both test accounts'
refuse() { ! grep -q "$1" "$work/output" || fail "$2"; }
reload_listener() {
	run 'remote reload'
	expect '^SHELL_EXEC_OK$' 'remote reload command completed'
	refuse 'exit status:' 'remote reload failed without the legacy key file'
	run 'remote status'
	expect '^service=running .*listener=listening' 'account listener is active after reload'
}
reload_listener

# The ext4 volume is configured to mount read-write at /mnt/w at boot.
run 'mount'
expect '/mnt/w.*ext4.*rw' 'configured ext4 volume mounted read-write'

# Each account's additional storage grant is its own /mnt/w/<name> directory,
# prepared in the per-run fixture. No shared writable default is granted.
run 'stat /mnt/w/alice'
expect 'directory' 'prepared grant directory /mnt/w/alice present'
run 'stat /mnt/w/bob'
expect 'directory' 'prepared grant directory /mnt/w/bob present'

# Create as the account over SSH, then verify the stored ownership in the
# guest with the native stat command (mode, uid, gid).
result=$(ssh_ok "$work/client" alice 'mkdir /mnt/w/alice/made; touch /mnt/w/alice/made/f.txt; stat /mnt/w/alice/made/f.txt') || fail "SSH exec as alice: $result"
printf 'guest stat: %s\n' "$result"
printf '%s' "$result" | grep -q 'uid=70000 gid=80000' || fail "guest stat does not report the account ownership: $result"

expect_volume_denied() {
	if result=$(ssh_as "$work/client" alice "$1" 2>&1); then
		fail "remote volume mutation succeeded: $result"
	else
		code=$?
	fi
	[ "$code" -eq 1 ] && printf '%s\n' "$result" | grep -q "^$2: .*permission denied" ||
		fail "remote volume command did not return a permission denial: $result"
}
expect_volume_denied 'umount /mnt/w' umount
expect_volume_denied 'mount name:goos-rw /mnt/remote-copy' mount
run 'mount'
expect '/mnt/w.*ext4.*rw' 'denied unmount leaves the ext4 volume mounted read-write'
refuse '/mnt/remote-copy' 'denied mount leaves no new mount point'

check_credentials() { # key user profile
	result=$(ssh_ok "$1" "$2" "/system/linux/abi-probe credentials $3") || fail "credentials probe as $2 (profile $3): $result"
	printf '%s\n' "$result" | grep -qx 'credentials exec ok' || fail "exec credentials as $2: $result"
	printf '%s\n' "$result" | grep -qx 'credentials ok' || fail "credentials as $2: $result"
}
check_credentials "$work/client" alice 0
run 'user groups alice 80001 80002'
check_credentials "$work/client" alice 1
run '/system/linux/abi-probe credentials 3'
expect '^credentials ok$' 'local Linux credentials and inheritance'
expect '^credentials exec ok$' 'local Linux exec credentials'

# The Linux creation calls on the granted ext4 directory must store the
# account's owner and mode, which the host debugfs check verifies again.
result=$(ssh_ok "$work/client" alice '/system/linux/abi-probe granted /mnt/w/alice') || fail "granted ext4 probe as alice: $result"
printf 'granted probe: %s\n' "$result"
printf '%s' "$result" | grep -q 'granted ok' || fail "granted ext4 probe failed: $result"

# The account database is the sole key authority after cutover: reload and
# admit the same account again while the legacy key file stays absent.
reload_listener
result=$(ssh_ok "$work/client" alice 'stat /mnt/w/alice/made') || fail "SSH exec without the legacy key file: $result"
printf 'fileless stat: %s\n' "$result"
printf '%s' "$result" | grep -q 'uid=70000' || fail "fileless admission did not run: $result"

# The second account admits with its own identity and creates its own files.
result=$(ssh_ok "$work/bob" bob 'mkdir /mnt/w/bob/made; touch /mnt/w/bob/made/f.txt; stat /mnt/w/bob/made/f.txt') || fail "SSH exec as bob: $result"
printf 'bob stat: %s\n' "$result"
printf '%s' "$result" | grep -q 'uid=70001 gid=80001' || fail "bob stat does not report bob's ownership: $result"

# The second admitted identity carries its own Linux credentials.
check_credentials "$work/bob" bob 2

# A valid executable copied into Bob's grant must open only for Bob.
run 'cp /system/bin/uname /mnt/w/bob/account-uname'
refuse 'exit status:' 'local copy of test executable failed'
result=$(ssh_ok "$work/bob" bob '/mnt/w/bob/account-uname') || fail "Bob could not run his executable: $result"
printf '%s\n' "$result" | grep -q '^GoOS ' || fail "Bob's executable did not run: $result"
if result=$(ssh_as "$work/client" alice '/mnt/w/bob/account-uname' 2>&1); then
	fail "Alice ran Bob's executable: $result"
else
	code=$?
fi
[ "$code" -eq 126 ] && printf '%s\n' "$result" | grep -q 'account-uname.*permission denied' ||
	fail "Alice did not receive an executable permission denial: $result"

expect_create_denied() { # key user path
	if result=$(ssh_as "$1" "$2" "touch $3" 2>&1); then
		fail "$2 created a file outside the assigned grant: $result"
	else
		code=$?
	fi
	[ "$code" -eq 2 ] && printf '%s\n' "$result" | grep -Fqx "touch: $3: read-only filesystem" ||
		fail "$2 did not receive a VFS write denial for $3: $result"
}
expect_create_denied "$work/client" alice /mnt/w/bob/intruder
expect_create_denied "$work/bob" bob /mnt/w/alice/intruder
expect_create_denied "$work/client" alice /system/bin/m5-alice-intruder
expect_create_denied "$work/bob" bob /system/bin/m5-bob-intruder
run 'ls /system/bin'
refuse 'm5-.*-intruder' 'program tree unchanged after denied writes'

# Cross-account home isolation: alice's rooted session cannot name bob's home.
result=$(ssh_ok "$work/bob" bob 'cat /home/bob/secret') || fail "Bob could not read his own file: $result"
printf '%s\n' "$result" | grep -qx 'bob-secret' || fail "Bob's secret fixture is missing: $result"
if result=$(ssh_as "$work/client" alice 'cat /home/bob/secret' 2>&1); then
	fail "alice read another account's home: $result"
else
	code=$?
fi
[ "$code" -eq 2 ] && printf '%s\n' "$result" | grep -q '^cat: /home/bob/secret: permission denied' ||
	fail "Alice did not receive a cross-account read denial: $result"

expect_auth_denied() {
	if result=$(ssh_as "$1" "$2" 'uname' 2>&1); then
		fail "$3: unexpectedly admitted: $result"
	else
		code=$?
	fi
	[ "$code" -eq 255 ] && printf '%s\n' "$result" | grep -q 'Permission denied (publickey)' ||
		fail "$3: not a public-key refusal: $result"
}

sftp_as() { # key user batch
	sftp -F /dev/null -P 22022 -b "$3" -i "$1" \
		-o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
		-o BatchMode=yes -o ConnectTimeout=30 -o KexAlgorithms=curve25519-sha256 \
		-o HostKeyAlgorithms=ssh-ed25519 -o PubkeyAcceptedAlgorithms=ssh-ed25519 "$2"@127.0.0.1
}
printf 'alice-sftp\n' >"$work/alice-upload"
printf 'put "%s" /own\nget /own "%s"\n' "$work/alice-upload" "$work/alice-download" >"$work/alice.batch"
sftp_as "$work/client" alice "$work/alice.batch" >"$work/output" 2>&1 || fail 'Alice SFTP upload and download'
cmp -s "$work/alice-upload" "$work/alice-download" || fail 'Alice SFTP payload changed'
printf 'get /secret "%s"\n' "$work/bob-download" >"$work/bob.batch"
sftp_as "$work/bob" bob "$work/bob.batch" >"$work/output" 2>&1 || fail 'Bob SFTP read of own file'
grep -qx 'bob-secret' "$work/bob-download" || fail 'Bob SFTP fixture contents'
expect_sftp_missing() { # key user attempted-path
	printf 'get %s "%s"\n' "$3" "$work/escaped-$2" >"$work/escape.batch"
	if sftp_as "$1" "$2" "$work/escape.batch" >"$work/output" 2>&1; then
		fail "$2 SFTP reached outside the assigned home"
	fi
	expect 'No such file\|not found' "SFTP resolves parent traversal within the $2 root"
	[ ! -s "$work/escaped-$2" ] || fail "$2 SFTP escape downloaded data"
}
expect_sftp_missing "$work/client" alice /../bob/secret
expect_sftp_missing "$work/bob" bob /../alice/own

# Both keys have already admitted their own accounts.
expect_auth_denied "$work/bob" alice 'Bob key for Alice'
run 'user disable bob'
refuse 'exit status:' 'local account disable failed'
expect_auth_denied "$work/bob" bob 'disabled Bob account'
run 'user enable bob'
refuse 'exit status:' 'local account enable failed'
result=$(ssh_ok "$work/bob" bob 'stat /mnt/w/bob/made') || fail "re-enabled account admission: $result"
printf '%s' "$result" | grep -q 'uid=70001' || fail "re-enabled admission did not run: $result"

# Commit prior writes, then restart the only additional volume while an
# authenticated account command is still using the validation grant.
run 'sync'
refuse '^sync:' 'sync before validation volume restart failed'
ssh_as "$work/client" alice 'stat /mnt/w/alice/made; echo M5_VOLUME_SESSION_READY; sleep 600; echo M5_VOLUME_SESSION_SURVIVED' >"$work/held-ssh" 2>&1 &
held_ssh=$!
elapsed=0
until grep -qx 'M5_VOLUME_SESSION_READY' "$work/held-ssh"; do
	kill -0 "$held_ssh" 2>/dev/null || fail 'SSH session exited before volume fault'
	[ "$elapsed" -lt "$command_timeout" ] || fail 'SSH session not ready before volume fault'
	sleep 1
	elapsed=$((elapsed + 1))
done
grep -q 'uid=70000 gid=80000' "$work/held-ssh" || fail 'held SSH session did not reach its ext4 grant'
kill -0 "$held_ssh" 2>/dev/null || fail 'SSH session not live at volume fault'
fault_offset=$(wc -c <"$log")
run 'fault volume'
elapsed=0
while :; do
	tail -c "+$((fault_offset + 1))" "$log" | tr -d '\r' >"$work/restart-output"
	grep -q "$fatal" "$log" && fail 'fatal marker during validation volume restart'
	kill -0 "$pid" 2>/dev/null || fail 'guest exited during validation volume restart'
	if awk '/^VOLUME_FAULT_INJECTED$/ { fault = 1 } fault && /^VOLUME_MOUNT_OK$/ { mounted = 1 } END { exit !mounted }' "$work/restart-output" &&
		! kill -0 "$held_ssh" 2>/dev/null; then
		break
	fi
	[ "$elapsed" -lt "$command_timeout" ] || fail 'validation volume did not replace its service and close the old SSH session'
	sleep 1
	elapsed=$((elapsed + 1))
done
wait "$held_ssh" || :
held_ssh=
! grep -qx 'M5_VOLUME_SESSION_SURVIVED' "$work/held-ssh" || fail 'old SSH command survived the volume restart'
result=$(ssh_ok "$work/client" alice 'stat /mnt/w/alice/made/f.txt') || fail "fresh SSH session after volume restart: $result"
printf '%s\n' "$result" | grep -q 'uid=70000 gid=80000' || fail "fresh session lost its scoped grant or identity: $result"
expect_create_denied "$work/client" alice /mnt/w/bob/intruder

# Unmount before extracting the partition for the independent disk check.
run 'sync'
refuse '^sync:' 'sync failed'
run 'umount /mnt/w'
expect '^VOLUME_UNMOUNT_OK$' 'PID 1 confirmed ext4 unmount'
refuse '^umount:' 'unmount of the writable ext4 grant failed'
run 'mount'
refuse '/mnt/w.*ext4' 'ext4 grant still mounted before extraction'
kill "$pid"
wait "$pid" 2>/dev/null || true
pid=
go run ./tools/diskcompose -extract goos-rw "$work/disk.img" "$out/alice.img"

printf 'PASS identity-session (account creation, SSH admission, guest ownership)\n'
