#!/bin/sh
# Prepares the per-run ext4 partition for tests/boot/identity-session.sh from
# the committed canonical fixture, which is never modified. With the pinned
# e2fsprogs build it creates the account grant directories /alice and /bob
# and the SGID parent /alice/sg (directory mode 02775, GID 80002, distinct
# from alice's primary GID 80000). GoOS implements no chown or set-id
# transition, so the parent's group cannot be produced in the guest. The
# result is verified with debugfs and a clean e2fsck -fn before boot; any
# failure fails the gate.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
src=${1:?canonical image (.img.gz) required}
dst=${2:?output image (.img.gz) required}
[ -f "$src" ] || { echo "prepare-identity-session: $src not found" >&2; exit 1; }
command -v docker >/dev/null || { echo "prepare-identity-session: docker not found; this gate cannot be skipped" >&2; exit 1; }
tmp=$(mktemp -d "${TMPDIR:-/tmp}/goos-identity-fixture.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/in" "$tmp/out"
gzip -dc "$src" >"$tmp/in/rw.img"
# The container cannot see this checkout through a bind mount on every host:
# the image goes in as a tar on standard input and comes back the same way.
# Diagnostics go to standard error only.
tar -C "$tmp/in" -cf "$tmp/input.tar" rw.img
docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" sh -c '
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { echo "apk add e2fsprogs e2fsprogs-extra failed 3 times:" >&2; cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2; exit 1; }
mkdir /w && cd /w && tar xf -
for name in alice bob; do
	if debugfs -R "stat /$name" rw.img 2>&1 | grep -q "Type: "; then
		echo "canonical fixture already contains /$name; refusing to reuse it" >&2
		exit 1
	fi
done
debugfs -w -f - rw.img >/w/debugfs.log 2>&1 <<EOF
mkdir alice
mkdir bob
mkdir alice/sg
set_inode_field alice/sg mode 042775
set_inode_field alice/sg gid 80002
EOF
grep -qi "error\|invalid\|not found" /w/debugfs.log && { echo "debugfs reported a problem:" >&2; cat /w/debugfs.log >&2; exit 1; }
for name in alice bob; do
	debugfs -R "stat /$name" rw.img 2>&1 | grep -q "Type: directory" || { echo "/$name is not a directory" >&2; exit 1; }
done
sg=$(debugfs -R "stat /alice/sg" rw.img 2>&1)
printf "%s\n" "$sg" | grep -q "Type: directory" || { echo "/alice/sg is not a directory:" >&2; printf "%s\n" "$sg" >&2; exit 1; }
printf "%s\n" "$sg" | grep -qE "Mode: +0?2775([[:space:]]|$)" || { echo "/alice/sg mode is not 02775:" >&2; printf "%s\n" "$sg" >&2; exit 1; }
printf "%s\n" "$sg" | grep -qE "Group: +80002" || { echo "/alice/sg GID is not 80002:" >&2; printf "%s\n" "$sg" >&2; exit 1; }
if ! e2fsck -fn rw.img >/w/fsck.log 2>&1; then
	echo "e2fsck -fn failed on the prepared image:" >&2; cat /w/fsck.log >&2; exit 1
fi
if grep -qv -e "^e2fsck " -e "^Pass [1-5]" -e ": [0-9]*/[0-9]* files" /w/fsck.log; then
	echo "e2fsck -fn reported problems on the prepared image:" >&2; cat /w/fsck.log >&2; exit 1
fi
echo "prepared: /alice /bob, /alice/sg 02775 gid 80002, e2fsck -fn clean" >&2
tar -cf - rw.img
' <"$tmp/input.tar" >"$tmp/output.tar"
tar -C "$tmp/out" -xf "$tmp/output.tar"
[ -s "$tmp/out/rw.img" ] || { echo "prepare-identity-session: no prepared image returned" >&2; exit 1; }
gzip -n -c "$tmp/out/rw.img" >"$dst"
